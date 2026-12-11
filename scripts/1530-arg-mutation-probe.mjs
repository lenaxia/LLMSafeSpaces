// 1530-arg-mutation-probe.mjs — issue #1530 investigation harness.
//
// Question (the orchestrator's hypothesis): does the origin plugin's
// in-place arg mutation (the injectSession stamp — the plugin's
// single shared implementation since the 2.4.5 re-advance, #2255)
// race the MCP serializer and duplicate/corrupt the id fields on the
// wire?
//
// Method: replicate the PINNED opencode dispatch exactly, per
// generation:
//   - opencode 2.4.5 (the pin): the plugin registers through
//     `ctx.tool.hook("execute.before", event => …)`; the ONE mutable
//     event carries the tool call — event.tool (the qualified name),
//     event.sessionID (the calling session), and event.input (the
//     EXACT arguments object the tool will receive, by reference,
//     before the MCP call is made; mutating it reaches the wire).
//     The probe drives the registered hook directly with that shape.
//   - opencode 1.18.x (the mixed-fleet rollback floor): the plugin's
//     V1 `server()` arm returns the 1.x hooks object —
//     "tool.execute.before" invoked with (input, output) where
//     output.args is the arguments object reference that flows hook
//     → execute → (wire) → after-hook/persistence. The probe drives
//     that arm too: every leg runs on BOTH arms (the stamp is one
//     implementation, but the dispatch surface is two).
// The plugin has shipped as a plugin DIRECTORY
// (llmsafespaces-origin/index.js) since the 2.4.5 re-advance —
// opencode 2.x loads directory entries only — and it imports the
// host-provided "@opencode/plugin" module, which the probe supplies
// via a registered resolve hook (1530-plugin-resolve-hook.mjs →
// 1530-plugin-host-stub.mjs: the host's loader interception,
// replicated under plain node).
//
// The wire leg is JSON.stringify(args) inside the MCP client's HTTP
// body — exactly what the SDK does before fetch.
//
// Legs (run against both arms):
//   A1 sequential:   N dual-param calls (model passed BOTH session_id
//                    and a stale lsp_injected_session — the observed
//                    misfire precondition). Assert: wire clean,
//                    injection OVERWRITES the stale value.
//   A2 concurrent:   M calls in flight (separate args objects, as the
//                    harness allocates per tool call). Assert: clean.
//   A3 aliased:      the adversarial worst case the aliasing permits —
//                    TWO dispatches sharing ONE args object,
//                    interleaved at await points. Stringify may see
//                    EITHER origin (snapshot ambiguity) but can NEVER
//                    see torn or duplicated JSON. Assert: every body
//                    parses; keys exactly {session_id,
//                    lsp_injected_session}; each value in the known
//                    set; session_id NEVER contains a JSON fragment.
//   A4 mutating-get: the literal "mutation racing the serializer" —
//                    a Proxy whose reads mutate the object mid-
//                    stringify. V8 stringify is synchronous: still
//                    well-formed JSON, just possibly inconsistent
//                    across snapshots. Assert: parses, no torn values.
//
// The observed corruption (instances 1-13): session_id arriving as
//   ses_TARGET","lsp_injected_session":"ses_ORIGIN"}
// — a value containing ESCAPED-quoted JSON tail. Backslash escapes
// exist only in JSON SOURCE TEXT. If no leg here can produce them,
// the corruption predates serialization: it was in the JSON the
// MODEL emitted (duplicating the tail of a similar call visible in
// context), and the plugin/serializer race is falsified.
//
// Usage: node scripts/1530-arg-mutation-probe.mjs [N]
// Exit 0 = all legs clean on both arms (race NOT reproduced).
// Exit 1 = a leg produced corrupt wire JSON — the race IS real; keep
// the failing leg as the red regression.

import { register } from "node:module"
import { pathToFileURL } from "node:url"
import { argv, exit } from "node:process"

// Supply the host-provided "@opencode/plugin" module BEFORE the
// plugin import (the host's loader interception, replicated).
register("./1530-plugin-resolve-hook.mjs", import.meta.url)

const REPO = new URL("..", import.meta.url).pathname
const plugin = (await import(pathToFileURL(REPO + "runtimes/opencode/plugins/llmsafespaces-origin/index.js"))).default

// The two generation arms, exactly as their hosts dispatch them.
// V2 (the pinned 2.4.5 generation): setup(ctx) registers the hook
// through the context — the probe collects what the host would wire.
const v2Hooks = []
await plugin.setup({
  tool: {
    hook: (name, fn) => {
      if (name === "execute.before") v2Hooks.push(fn)
    },
  },
})
if (v2Hooks.length !== 1) {
  console.error(`unexpected V2 hook count: ${v2Hooks.length} (expected exactly one execute.before hook)`)
  exit(1)
}
// V1 (the mixed-fleet rollback floor): server() returns the 1.x
// hooks object.
const v1Hooks = await plugin.server()
if (typeof v1Hooks["tool.execute.before"] !== "function") {
  console.error("V1 arm is missing its tool.execute.before hook")
  exit(1)
}

const ARMS = [
  {
    label: "V2/2.4.5 (pinned)",
    // 2.x: one mutable event; event.input IS the args object.
    trigger: (args, sessionID) =>
      Promise.all(
        v2Hooks.map((hook) => hook({ tool: "llmsafespaces_send_message", sessionID, input: args })),
      ),
  },
  {
    label: "V1/1.18.x (rollback floor)",
    // 1.x: (input, output) with output.args the args object.
    trigger: (args, sessionID) =>
      v1Hooks["tool.execute.before"](
        { tool: "llmsafespaces_send_message", sessionID, callID: "call_probe" },
        { args },
      ),
  },
]

const N = Number(argv[2] ?? 10000)
const TARGET = "ses_target_0000"
const ORIGIN_A = "ses_origin_AAAA"
const ORIGIN_B = "ses_origin_BBBB"
const FRAGMENT_MARK = '","lsp_injected_session":"'

let failures = 0
const fail = (leg, detail) => {
  failures++
  console.error(`CORRUPT WIRE [${leg}]: ${detail}`)
}

// The wire: what the MCP client serializes into the HTTP body.
const wire = (args) => JSON.stringify({ arguments: args })

for (const arm of ARMS) {
  const { label, trigger } = arm
  console.log(`\n=== arm: ${label} ===`)

  // A1: sequential dual-param calls. Model supplied a stale
  // lsp_injected_session (e.g. copied from a prior visible call);
  // plugin must unconditionally overwrite it.
  {
    let clean = 0
    for (let i = 0; i < N; i++) {
      const args = {
        session_id: TARGET,
        message: "probe",
        lsp_injected_session: "ses_MODEL_FORGED_stale",
      }
      await trigger(args, ORIGIN_A)
      const body = wire(args)
      const parsed = JSON.parse(body)
      const keys = Object.keys(parsed.arguments)
      const a = parsed.arguments
      if (
        keys.length === 3 &&
        keys.filter((k) => k === "session_id").length === 1 &&
        keys.filter((k) => k === "lsp_injected_session").length === 1 &&
        a.session_id === TARGET &&
        a.lsp_injected_session === ORIGIN_A &&
        !a.session_id.includes(FRAGMENT_MARK)
      ) {
        clean++
      } else {
        fail(`A1-sequential/${label}`, body)
      }
    }
    console.log(`A1 sequential dual-param:      ${clean}/${N} clean, injection overwrites stale value`)
  }

  // A2: concurrent in-flight calls, per-call args objects.
  {
    const M = Math.min(N, 500)
    let clean = 0
    const results = await Promise.all(
      Array.from({ length: M }, async (_, i) => {
        const args = { session_id: TARGET, message: `probe-${i}` }
        await trigger(args, i % 2 ? ORIGIN_A : ORIGIN_B)
        return wire(args)
      }),
    )
    for (const body of results) {
      const a = JSON.parse(body).arguments
      if (
        a.session_id === TARGET &&
        (a.lsp_injected_session === ORIGIN_A || a.lsp_injected_session === ORIGIN_B) &&
        !a.session_id.includes(FRAGMENT_MARK)
      ) {
        clean++
      } else {
        fail(`A2-concurrent/${label}`, body)
      }
    }
    console.log(`A2 concurrent per-call args:   ${clean}/${M} clean`)
  }

  // A3: the aliasing worst case — ONE args object shared by TWO
  // interleaved dispatches with different origins. The serializer may
  // observe either origin (snapshot ambiguity is real) but never torn
  // or duplicated JSON.
  {
    const M = Math.min(N, 500)
    let clean = 0
    const shared = { session_id: TARGET, message: "aliased" }
    const dispatches = Promise.all([trigger(shared, ORIGIN_A), trigger(shared, ORIGIN_B)])
    // interleave serializers across the awaits of both dispatches
    const bodies = []
    for (let i = 0; i < M; i++) {
      bodies.push(wire(shared))
      await Promise.resolve() // yield to pending hook microtasks
    }
    await dispatches
    bodies.push(wire(shared))
    for (const body of bodies) {
      const a = JSON.parse(body).arguments
      const keys = Object.keys(a)
      if (
        keys.filter((k) => k === "session_id").length === 1 &&
        keys.filter((k) => k === "lsp_injected_session").length <= 1 &&
        a.session_id === TARGET &&
        (a.lsp_injected_session === undefined ||
          a.lsp_injected_session === ORIGIN_A ||
          a.lsp_injected_session === ORIGIN_B) &&
        !a.session_id.includes(FRAGMENT_MARK)
      ) {
        clean++
      } else {
        fail(`A3-aliased/${label}`, body)
      }
    }
    console.log(`A3 aliased shared args:        ${clean}/${bodies.length} clean (either-origin snapshots accepted)`)
  }

  // A4: mutation DURING stringify — the literal race, forced through a
  // Proxy whose property reads mutate the target. V8's stringify runs
  // synchronously on one thread: reads interleave with reads, never
  // with the plugin's awaited writes. Output must still parse.
  // (Arm-independent by construction — the plugin is not on this
  // leg's code path at all — but it runs per arm anyway so the
  // verdict line stays honest for each arm's full method.)
  {
    let clean = 0
    const M = Math.min(N, 1000)
    for (let i = 0; i < M; i++) {
      const target = { session_id: TARGET, message: "proxy" }
      const adversarial = new Proxy(target, {
        get(t, prop, recv) {
          // mutate mid-flight: a hostile stand-in for the plugin write
          t.lsp_injected_session = i % 2 ? ORIGIN_A : ORIGIN_B
          return Reflect.get(t, prop, recv)
        },
      })
      const body = wire(adversarial)
      const a = JSON.parse(body).arguments
      if (a.session_id === TARGET && !a.session_id.includes(FRAGMENT_MARK)) {
        clean++
      } else {
        fail(`A4-mutating-get/${label}`, body)
      }
    }
    console.log(`A4 mutating-get mid-stringify: ${clean}/${M} clean`)
  }
}

console.log(
  failures === 0
    ? "\nprobe verdict: RACE NOT REPRODUCED on either arm — no leg can emit duplicated keys or embedded escaped fragments; the wire cannot tear this way."
    : `\nprobe verdict: RACE REPRODUCED — ${failures} corrupt bodies; the failing leg is the red regression.`,
)
exit(failures === 0 ? 0 : 1)
