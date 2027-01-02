# The pi 1.10.0 fixture refresh — the #2351 bump's testdata leg (the drift gates green)

**Lane:** pi-bump fixture-refresh (orchestrator-dispatched) · **Refs:** #2351 · **Branch:** `chore/pi-bump-1.10.0-refresh` (rides the bot's `chore/pi-bump-1.10.0`)

## What happened

#2351 (the pi 1.8.0 → 1.10.0 automated bump) changed `runtimes/pi/Dockerfile`'s
`ARG PI_VERSION` without the `pkg/agent/pi/testdata/` refresh the S6 regime
mandates (`REFRESH.md`): both CI test legs failed at
`driftgate_test.go:108` — `rpc_surface.json piVersion "1.8.0" != overlay pin
"1.10.0"`. This lane executed the documented procedure end to end.

## The capture (REFRESH.md "How to capture", rebuilt)

`/workspace/pi-eval` did not exist here; the harness was reconstructed from
the doc alone:

- **The pinned binary**: `ghcr.io/lenaxia/llmsafespaces/pi` carries only the
  1.8.0-era image (tags `latest`/`dev`/`sha-*`/`ts-*` — no `1.10.0` tag; the
  bump PR was still open). The binary was reproduced through the
  Dockerfile's own provenance instead: the release source archive
  `pi-1.10.0-source.tar.gz` (sha256 verified against the Dockerfile's
  `PI_SOURCE_SHA256` pin: `72f70d8e…` exact match) + the pinned bun 1.4.4 +
  upstream's `./scripts/build-binaries.sh --offline-model-data --platform
  linux-x64`. The tree layout matches the Dockerfile's asserts (binary at
  the root, `package.json` adjacent, `native/` prebuilds);
  `pi --version` → 1.10.0. Binary sha256
  `19c7a758213265374eb8a826849f359b6007c71e52acbc67d194e1766feb972c` (the
  value CI stamps as `dev.llmsafespaces/pi.sha256-amd64`).
- **The fixture OpenAI endpoint** (`fake_openai.py`, :18085): SSE streaming
  with one text + one reasoning + one bash tool-call round; usage objects on
  the chunks reproduce the recorded 100/1 → 111/7 progression; a one-shot
  529 drives pi's auto-retry AND the compaction summarization-retry family;
  a wide-context turn (content above `keepRecentTokens`, usage above
  `reserveTokens`) triggers the threshold auto-compaction.
- **The driver** (`capture.sh`): RPC mode over a fifo, `--session-id` pinned
  to the canonical synthetic id, `--thinking off` (see findings), the
  harness extension at `/tmp/ext.ts` (the recorded `extensionPath`), one
  full turn + the command surface + the queue surface + the fault-injection
  legs, SIGTERM once (rpc.md semantics).

## The findings (the git-log review: 1.8.0 → 1.10.0)

The 1.9.0/1.10.0 upstream changelog and the shipped `rpc-commands.md` /
`json.md` / `session-format.md` were diffed against the platform surface:
**no RPC command was added, removed, or renamed** — all 12 platform-emitted
commands exist verbatim, all 24 recorded event types still emit. The deltas
are shape/semantic, all tolerated by the adapter's defensive decode and now
recorded:

1. `get_session_stats`/`contextUsage.tokens` is the context estimate
   including output tokens (118 for the recorded 111/7 turn), not
   input-only (111) as in the 1.8.0-era capture — `contract_test`'s
   recorded-stats pin updated consciously in the same change.
2. `turn_end` now carries the full assistant message (was a role-only stub);
   `toolResult` message records ride the stream; assistant content blocks
   carry `thinking` blocks with `thinkingSignature` (reasoning replay).
3. `tool_execution_update.partialResult` no longer carries a `details` key.
4. `extension_error` no longer arises from `tool_call` handlers (they now
   propagate into the tool result); generic-event handler errors produce it
   — the capture's record carries `event: "turn_end"`.
5. Auto-retry `errorMessage` renders `<status> <body>` ("529 529
   overloaded").
6. Reasoning-capable models default the thinking level to `medium` (the
   capture passes `--thinking off` to keep the recorded `off` posture), and
   `set_thinking_level` emits `thinking_level_changed` only on an actual
   change (the capture drives high → off).
7. The system prompt's sections gained a `<model>` section.

## The refresh

`rpc_surface.json` hand-maintained from the capture (piVersion 1.10.0,
capturedAt 2026-12-23, commands/responses/events re-verified against the
capture and the 1.10.0 docs — rows unchanged, every `fixturePresent:true`
row now genuinely captured); `events_stream.jsonl`, the three response
envelopes, `fixture_session.jsonl` re-captured with the canonical
id/timestamp redaction (the original synthetic sequence, which the platform
tests pin); `commands_golden.jsonl` regenerated (`REGEN_GOLDEN=1`, zero
diff — our outgoing wire unchanged, as REFRESH.md predicts for a pure bump).

## Gates

`TestDriftGate_*` green (manifest↔fixtures both directions, manifest↔pin,
golden↔manifest, tolerance injections); `go test ./pkg/agent/pi/
./cmd/workspace-agentd/...` green.
