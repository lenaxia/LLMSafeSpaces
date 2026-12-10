# Worklog: the generation pin in resolveWorkspaceClient — dialect routing at the resolve seam

**Date:** 2026-12-09
**Session:** tsk-ivory-tabby-reviews (the opencode-2x-port lane, story 1 of 4 — #2255's API-side completion)
**Status:** Complete (branch `port/generation-pin` from origin/main; the stacked stories — Adapter dual-stack arms, raw-create seam, pin re-advance — build on this base)

---

## Objective

`resolveWorkspaceClient` (pkg/agent/opencode/agent_client.go:142) is the dispatch seam every API-side client resolution flows through (WorkspaceClient.resolve, agent_client.go:135; Adapter.resolve, adapter.go:146). Route it by the workspace's opencode GENERATION: probe the pod's runtime and construct the V1 or V2 dialect client accordingly. 1.18.35-pinned pods keep the V1 client byte-identically; 2.x pods get the V2 route surface. Fail-closed: an unreadable generation refuses loudly, never guesses. Born-red: the 2.x-dispatch pin fails on the pre-change tree.

## The gap (verified, not guessed)

The port (#2234/#2238) landed the dual-stack arms and the generation pin, but the pin had **zero production callers on the API side** — the exact defect class the #2238 review round found on the agentd side ("the dual-stack arms all landed but the pin had ZERO production callers — every real construction resolved the zero value"). The rollback worklog (1356) named this seam in its forward inventory:

> Adapter sessions … dual-stack `Client` methods exist (`SessionCreateV2` etc.) … needs the generation pin wired into `resolveWorkspaceClient` (probe `/api/info`, determinate-only cache).

Every API-side resolution built the zero-value client — `isV2Server` (loopback_v2.go:43) reads the construction-time pin, defaulting false — so against a 2.x pod every dual-stack seam method took the V1 arm into the deleted route group. That is the second half of the 0.44.34 incident (pin_gate_test.go: "the Adapter constructs its clients without the server-generation pin").

## The design

### The probe — the port's discipline, verbatim (generation.go)

The API-side twin of the agentd boot latch (cmd/workspace-agentd/server_generation.go, #2238 — "the ONE boot /api/info read"): ONE bounded `GET /api/info` **body read**, never a status code (every dead V1 GET answers 200 HTML on 2.x — the silent-200 trap; live-probed on both binaries: 1.18.35 → 200 HTML, 2.4.5 → 200 JSON `{"version":…}`):

| Answer | Verdict |
|---|---|
| 200 + JSON body carrying a non-empty `"version"` | **2.x** → the client is pinned `withServerGeneration(true)`; the dual-stack arms take the /api/* route surface |
| any other HTTP answer (404, 5xx, the 1.18.x HTML shell, a versionless body) | **1.x, definitively** (the 2.x HttpApi answers this route with JSON; nothing else in the fleet does) |
| transport failure (no HTTP answer at all) | **unreadable → REFUSE** |

Bounded by the twin's 2s ceiling (a child of the caller's ctx, so an unbounded caller deadline cannot hang a resolve), 4096-byte body cap, Basic auth on the client's own shared transport. Rides the resolved client's credentials and pooled httpClient — the same wire path every subsequent call uses.

### Two deliberate divergences from the agentd twin, both load-bearing

1. **Fail-closed, not degrade-open.** The agentd latch may stay V1-latched through an unreadable boot window (180s of retries, then a loudly-logged degraded posture — the process must not crash-loop). The resolve seam has no retry loop and no boot window: an unreadable generation refuses the resolution with an error naming the workspace and the probe route (`workspace %s: opencode generation unreadable, refusing to guess the wire dialect (GET /api/info): %w`). A guessed dialect here is exactly the silent mis-route this dispatch exists to prevent — a V1 client against a 2.x server fails QUIETLY at the call site (405s, HTML-catch-all parses), never at the resolve.
2. **Always fresh, never latched.** agentd talks to ONE pod for the process's lifetime, so its one boot read can feed every construction. The API process resolves clients for MANY pods, and pod IPs are recycled: a process-latched verdict keyed by baseURL goes stale the moment a recycled IP carries a different generation — the same silent mis-route. So the ONE read happens per resolution (one bounded local GET per resolved client), and the verdict is always the pod's CURRENT truth. The rollback worklog's "determinate-only cache" phrasing is honored in its load-bearing half — only a determinate verdict ever constructs a client (the indeterminate case refuses instead of latching); the cache itself was considered and rejected on the IP-recycling staleness argument above.

### Byte-identity on the 1.x path (LEG 3)

The construction order is construct → probe → (pin only if 2.x) → return. The probe never mutates the client; on the 1.x verdict the returned `*Client` is field-for-field identical to the pre-port construction (`NewClient(baseURL, password, logger, WithHTTPClient(httpClient))`) — pinned by `reflect.DeepEqual` against exactly that construction. The 1.18.35 rollback state keeps working untouched.

## Work completed

- `pkg/agent/opencode/generation.go` (new): `probeWorkspaceGeneration` — the ONE bounded /api/info body-read, the verdict table above, full design documentation.
- `pkg/agent/opencode/agent_client.go`: `resolveWorkspaceClient` wires the dispatch — construct exactly as before, probe, pin on 2.x, refuse on unreadable.
- `pkg/agent/opencode/generation_dispatch_test.go` (new): the pins (below), driven against the port's dual-dialect fixture (`new245TestServer`, client_245_test.go — one fixture, `gen2x` flips the dialect: both shapes live-observed).
- `pkg/agent/opencode/adapter.go`: `SetSessionModel`'s no-op and rejected-ref verdicts now PRECEDE the resolve — a no-op set must not touch the wire at all, and since resolution itself reads the pod, a no-op that resolved first would hit the agent just to decide it had nothing to say. Behavior-preserving; the existing "no-op must not hit the agent" pins hold literally.
- Test-fallout fixes (each preserving the pin's intent, none weakening it):
  - `adapter_count_test.go`: the count-walk fake answers the probe with the 1.18.x HTML shell, unrecorded — `got` stays purely the message-walk traffic, so the walk-boundedness pins ("exactly two page GETs", "no infinite pagination walk") are byte-identical to before.
  - `adapter_test.go` ListSessions: expects the probe + the list call (`GET /api/info`, then `GET /session`) — fakeOpencode's unknown-path 404 is a definitive 1.x answer, so the list call follows on the V1 route exactly as before.
  - `adapter_test.go` V2StoreBranch: the fake models the 1.18.15 pod whose revived V2 store the fixture pins — its live /api/info answer is the HTML shell. The store branch under test is the ADAPTER's explicit choice (#1314), not the seam's generation dispatch.
  - `agent_client_http_test.go` ReusesHTTPClientAcrossCalls: 2 → 4 requests (probe + /provider per call) — the pooling pin (a shared custom transport's counter is never reset) unchanged in intent; the probe rides the same pooled transport.
  - `agent_client_test.go` ListModels_EndToEnd: the e2e models a 1.18.x pod — the handler answers the probe with the HTML shell, keeps asserting `/provider` on the model fetch.
  - `vision_gate_test.go` Repair_NoImagePartsMakesNoRemoteCalls: expected traffic is the probe + the history read — the repair itself adds NOTHING beyond those two (the scan-first discipline this test pins).
  - `api/internal/handlers/adapter_path_test.go` (#971 ×2): the generation probe is resolution traffic, not transcript traffic — uncounted by the full/paged buckets, so "first page must NOT fetch the full transcript" and "back page must fetch the full transcript (only correct back-pagination)" hold exactly as before.

## The pins (generation_dispatch_test.go)

| Pin | What it holds |
|---|---|
| `TestResolveWorkspaceClient_DispatchesByGeneration` | THE dispatch pin, born-red: the 1.x arm keeps the V1 route surface (`GET /session/status`); the 2.x arm resolves the V2 routes (`GET /api/session/active` through the dual-stack arm) — observable on the wire, not just an internal flag |
| `TestResolveWorkspaceClient_ProbeIsTheOneInfoRead` | exactly ONE /api/info read per resolution — no battery, no double read |
| `TestResolveWorkspaceClient_1xResolvesByteIdenticalToToday` | `reflect.DeepEqual` against the pre-port construction on a 1.x pod |
| `TestResolveWorkspaceClient_FailClosedOnUnreadableGeneration` | a closed port (transport refusal) → loud error naming the workspace, the verdict, and the probe route; NO client returned |
| `TestResolveWorkspaceClient_HangingProbeRefusesWithinBound` | an /api/info that never answers refuses within the probe's own ceiling, under a caller ctx with NO deadline |
| `TestResolveWorkspaceClient_Non200IsDefinitive1x` | the port's rule pinned: a 404 answer is the definitive 1.x line, not a refusal and never a 2.x guess |

## TDD / mutation evidence

| Tree | Result |
|---|---|
| Pre-change (impl stashed to origin/main, new pins only) | `DispatchesByGeneration` **FAIL** (the 2.x arm — the seam returns the V1 shape unconditionally), `FailClosedOnUnreadableGeneration` FAIL, `HangingProbeRefusesWithinBound` FAIL, `ProbeIsTheOneInfoRead` FAIL; the 1.x arms PASS by construction (the pre-change seam IS the 1.x-only behavior) |
| HEAD | all six PASS; `go test ./pkg/agent/opencode/...` green; `-race -short` green; `gofmt`/`go vet` (incl. `-tags=integration`)/`golangci-lint` clean on every touched package; `api/internal/handlers` + `api/internal/app` green (the adapter's api-side consumers) |
| `cmd/workspace-agentd` | untouched by this change (its constructions go through the agentd OpenCodeClient and the agentd-side latch, server_generation.go — a different seam, already wired); its pre-existing pi-subprocess failures reproduce identically on the clean origin/main tree (verified by stash) |

Full command output in the evidence gist.

## Adversarial self-review

- **Is the per-resolve probe a regression of the #1119 capsCache lesson?** No. That defect was a three-request capability battery re-fired on every message plus an indeterminate-result cache. This is ONE bounded local GET, never cached, whose indeterminate case refuses rather than latches. The traffic cost is real and documented: one extra round-trip per resolved client, riding the same pooled transport.
- **Does the probe change boot-window behavior?** A pod whose opencode has not bound yet now refuses at resolve ("generation unreadable: … connection refused") instead of failing its first wire call with the same transport error. Both are errors; the refusal is earlier and names the cause. The agentd-side MCP-wait poll (the raw path, not this seam) still gates first-touch.
- **Could the 2.x pin mis-route a 1.x pod?** Only if a 1.18.x binary answered /api/info with 200 JSON carrying a version string — live-probed otherwise (the HTML shell), and the classification is the port's own discriminator, spike-verified on both binaries.
- **Could the fail-closed refusal mask a real out-of-band failure?** The refusal wraps the transport error verbatim (the cause chain survives); callers that previously retried on call-level transport errors retry on resolve-level ones identically (the next resolve re-probes — always fresh).
- **Is the SetSessionModel reorder a behavior change?** Only in error precedence: an unexpressible ref against an unresolvable pod now reports the unexpressible error (the input defect) instead of the resolve error — arguably the more honest verdict for a caller-side bug; both were and are errors.
- **Does this story leave the lane's later work half-done?** Deliberately scoped: the Adapter's raw V1 verbs (create/get/list/rename/delete) and the raw service path still speak V1 — those are the next two stories (dual-stack arms wiring; raw-create behind the seam), then the pin re-advance arms the gate. This story is the dispatch seam they all flow through.

## Evidence

- Evidence gist: https://paste.thekao.cloud/mike/2c6236726e8c4a37acfc5400c8734bc2 (unlisted, created 2026-12-09T06:46:16Z — sections: the born-red run on the pre-change tree (origin/main + pins only), the six pins at HEAD, the full package suite, -race -short, the api-side consumers (api/internal/handlers + api/internal/app), and the gofmt/go vet/golangci-lint gates) — also reported on the board task as the review evidence.
- Born-red → green: sections 1–3 of the gist (the same pin file, pre-change vs HEAD).
- `go test ./pkg/agent/opencode/... -count=1` — green (gist §2).
- `go test ./pkg/agent/opencode/ -count=1 -race -short` — green; `api/internal/handlers`, `api/internal/app` — green (gist §6).
- `gofmt` clean, `go vet` clean (incl. `-tags=integration`), `golangci-lint run ./pkg/agent/opencode/... ./api/internal/handlers/...` — 0 issues (gist §5).
- Branch `port/generation-pin` pushed from origin/main (4bcd7ee6d).
