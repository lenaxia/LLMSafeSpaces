# Worklog: #2164 scope 4 — the harness-lookup staleness race (class fix at the resolver) + the materialize password read's sidecar topology (#2168 + #2169)

**Date:** 2026-12-05
**Session:** tsk-dawning-yoke-greets (epic epc-warped-archer-rockets, PR for #2168 + #2169)
**Status:** Complete (review pending)

---

## Objective

Two validated smalls from worklogs 1317/1318/1319's forensics, re-framed per the adversarial design review (early-tram-mines, ledger on #2164) as [Am. 6] and [Am. 7]:

- **Am. 6 (#2168), the CLASS fix**: `harnessrouter.go:131-158` fail-open-to-default — every adapter-routed route's FIRST TOUCH on a freshly-created workspace could dispatch the wrong (default) harness. Fix at the resolver, not the #2168-named instance (the create path).
- **Am. 7 (#2169), board-blocking**: the materialize password read fails on every sidecar pod (uid 2000 vs the 0600 uid-1000 `/sandbox-cfg/password`), stamping the platform MCP entry disabled — and on pi pods nothing re-stamps it, so the platform MCP surface (the ONLY heartbeat source for board claims on pi, 0073 §3.4) never lands.

---

## Root causes (re-derived from HEAD 39186ec8b, not from the issue text)

### Am. 6 — the incident mechanism, exactly

The #2168 evidence (workspace 08d4585f): session create at +3s dispatched the opencode adapter against the pi bridge (34.15s of `POST /session` 404s); the retry at +61s dispatched the pi adapter. The +61s "convergence" is the router's 60s harness-cache TTL expiring — which dates the defect precisely:

1. The workspace was born UNBOUND (created without a harness param; the chat-page picker binds at first session create).
2. A pre-bind adapter-routed first touch (sidebar ListSessions / SSE watch / models — fired by the fresh chat page) ran a SUCCESSFUL live lookup of the unbound row; the read seam (`GetWorkspaceHarness`) maps empty-harness to `opencode`, and the router cached that **as if bound** for 60s.
3. The first session create (body `{"harness":"pi"}`) performed the bind-once spec write (`""`→`"pi"`, harness_binding.go) and THEN dispatched through the router — which served the cached pre-bind `opencode`: the 34s wrong-harness burn. "The workspace CRD's `spec.harness` was `pi` the whole time" (the issue's post-hoc verification) is true only from the bind onward.
4. Cache expiry at +60s → the +61s attempt read live → pi.

So the file-header invariant "the harness is immutable after create, so the cache never serves a stale SWITCHED value" is FALSE for born-unbound workspaces: the bind-at-first-session IS a create-time transition, and the cache froze the pre-transition value right across it. The lookup itself is a LIVE REST GET (pkg/kubernetes client_crds.go — no informer); the review's "informer miss" framing was the general class; the concrete defect at HEAD is the two fail-open arms (cache-on-unbound + default-dispatch-on-error).

### Am. 7 — the topology, exactly

- `/sandbox-cfg/password` is installed by `init-fs` (the platform-init container, uid 1000) at mode 0600 — owner-read only.
- In sidecar mode (required for pi, `validateWorkspaceHarness`), materialize runs in the SIDECAR's boot phase (`sidecar_boot.go`) as uid 2000 — the file is unreadable cross-uid. The read is harness-blind, so it fails on EVERY sidecar pod (the incident's opencode "no warn" contrast was the legacy topology).
- On opencode pods the failure self-heals: `ensureBootAgentConfig` re-stamps the credentialed MCP entry from the sidecar's ENV password before opencode starts. On pi pods nothing re-stamps — `ensureBootPiConfig` takes no password — so the platform MCP entry never lands: **the board heartbeat's only source on pi is absent** (0073 §3.4: pi claims ride the heartbeat floor; a board claim on a pi pod cannot renew → lease lapse → reclaim loop).

---

## Fixes (both at the seam, per the AgentConfigWriter ruling)

### Am. 6 — `pkg/agent/harnessrouter.go` + `api/internal/handlers/resolver_host.go`

1. **Unbound rows are never cached** (the staleness race): the `HarnessLookup` contract now distinguishes BORN-UNBOUND ("", bind pending — dispatch the default, NEVER cache) from BOUND values (cache 60s as before). `GetWorkspaceHarness` discriminates via the `AnnotationHarnessUnbound` marker (mirroring the service tier's `effectiveBoundHarness` vocabulary); legacy marker-less empty-harness rows read as bound-opencode (cacheable, pre-S5 parity). Every pre-bind touch re-reads live, so the bind transition cannot be masked — ANY adapter-routed route's first post-bind touch resolves the CURRENT harness.
2. **Lookup errors fail CLOSED** with the typed `HarnessUnresolvedError` (pkg/agent/errors.go): fast, retryable, correctly attributed — replacing the fail-open-to-default dispatch that burned the opencode retry chain against pi bridges. The old fail-open rationale ("an apiserver hiccup must not take down the opencode hot path") was illusory: the per-call pod-IP resolution (`GetWorkspacePodIP`) reads the same apiserver, so the hot path was already failing when the harness lookup errored. Failures are never negatively cached (transient blips don't poison the TTL window).
3. **Lazy construction failures fail CLOSED** (the #2150 post-fix arm): `failedAdapter` (harnessrouter.go) carries the typed error through every dispatch method instead of dispatching the default adapter against the wrong harness.

### Am. 7 — `cmd/workspace-agentd/secrets.go`

`resolveMaterializePassword()` (+ the testable core `resolveAgentPasswordFrom(path, getenv)`): **file channel first** (the uid-1000/single-container doctrine — behavior byte-identical there, the env is unset), **sidecar ENV channel on failure** (`AGENTD_SIDECAR_PASSWORD` — the controller-wired credential from the same Secret; the sidecar's documented credential delivery per sidecar_mode.go's file header), the original error when neither resolves (the caller keeps the disabled-stamp + warn arm). Harness-blind by construction: the resolution is keyed on the pod TOPOLOGY, never the harness — pinned.

This is not "relaxing the sidecar's read" (#2169's prohibition): no file mode changes, no widened access — the env channel is the sidecar's already-sanctioned, already-wired credential path (both pod containers hold the same credential via env/Secret today).

---

## Regression pins (all born-red verified)

- `TestHarnessRouter_BindTransitionResolvesCurrentHarness` — RED at HEAD (the post-bind create routed the cached default; 1 lookup where 2 were due): the #2168 incident in miniature, with the transition injected at the Lookup seam.
- `TestHarnessRouter_UnboundNotCached` — RED at HEAD: repeated unbound touches hit the cache.
- `TestHarnessRouter_LookupFailureFailsClosed` / `TestHarnessRouter_LazyConstructionFailureFailsClosed` — RED at HEAD (the replaced fail-open pins; the default adapter absorbed the call, no error).
- `TestResolverHost_GetWorkspaceHarness_LookupContract` — the born-unbound case RED at HEAD (served "opencode"; "" pinned).
- `TestApplyPreBootRelay_SidecarEnvPasswordStampsCredentialedEntry` — RED under the no-fallback mutant (the entry stamped disabled: the exact #2169 log line's effect) — verified via the stripped-fallback mutation, then green.
- `TestResolveAgentPasswordFrom_HarnessBlind` — the Am. 7 parity pin: identical inputs resolve identically under AGENTD_HARNESS pi/opencode/absent.
- `TestApplyPreBootRelay_NoCredentialChannel_StillStampsDisabled`, `TestResolveAgentPasswordFrom_FileChannelWins`, `TestResolveAgentPasswordFrom_NoChannelErrors` — the preserved arms (single-container parity, no-channel degradation).

---

## Key decisions

1. **Fail-closed over fail-open at the resolver** (the review's "consider" resolved to yes): during an apiserver hiccup both arms fail the call anyway (pod-IP resolution dies first); fail-closed just makes the failure fast, typed, and honest instead of a wrong-harness 404 cascade. The two old fail-open pins were REWRITTEN to fail-closed pins with the rationale in place — a deliberate posture change, review-documented.
2. **Unbound dispatches the default (semantics unchanged) but never caches** — the minimal-delta class fix: only the cache behavior changes for unbound rows; pre-S5 legacy rows keep bound-opencode caching.
3. **Env fallback, not a file-mode change**: the controller-side 0640/gid-1000 widening of the password file would be a real G21-class posture change across the controller + init-fs + docs; the env channel is already the sidecar's sanctioned credential path. The sibling #2167 lane's in-flight tree (pi-bootconfig-2167, uncommitted) implements the pi MCP entry routing (`WithPlatformMCPEntry`, `ensureBootPiConfig(password)`) and its own comment defers the read topology to #2169 — their `newPiMaterializeChain` should adopt `resolveMaterializePassword()` at rebase (one line; coordinated in COORDINATE.md).
4. No handler-layer HTTP mapping for the typed error in this scope: the resolver is the class fix; handlers map adapter errors to 502 today and the typed cause rides the log — handler polish can follow.

---

## Assumptions (stated and validated)

1. The +61s convergence = the 60s TTL — validated by mechanism fit (the only 60s constant on the dispatch path; successful lookups are the only cache writes; the pre-bind row reads as a SUCCESSFUL unbound→opencode lookup).
2. `AGENTD_SIDECAR_PASSWORD` is unset in the main container — validated: the controller wires it to the sidecar container only (agentd_sidecar.go); the single-container materialize init's env carries no sidecar password.
3. No other consumer of `GetWorkspaceHarness`'s old empty→opencode mapping — validated by grep: the sole caller is the router's Lookup (app.go:255).
4. The pre-existing `TestSupervisePiSubprocess_GracefulShutdown`/`RepeatSignalExitsAtOnce` failures (60s timeouts) are environmental — validated by running them on the stashed BASE commit (identical failures without my changes).

---

## Blockers

None. Coordination note: #2167's uncommitted worktree overlaps files (`secrets.go` materialize region, `sidecar_pi.go`) — the seams are complementary (their routing / my read), the one-line adoption is noted in COORDINATE.md, and either landing order composes.

---

## Tests Run

- `go test ./pkg/agent/... -count=1` — ok.
- `go test ./api/internal/handlers/ -count=1 -short` — ok (46.6s).
- `go test ./cmd/workspace-agentd/ -run 'Materialize|PreBootRelay|Secrets|Password' -count=1` — ok.
- `go test ./cmd/workspace-agentd/ -count=1 -timeout 900s` — FAIL only on the two PRE-EXISTING pi-subprocess timeouts (identical on the stashed base; not this change's regression).
- `go build ./...`, `go vet` (touched packages) — clean. `make fmt-check` — clean.

---

## Next Steps

- PR review until APPROVED; orchestrator merges; #2168 + #2169 close on the umbrella #2164 scope 4.
- #2167's rebase adopts `resolveMaterializePassword()` in `newPiMaterializeChain` (COORDINATE.md note).
- Handler-layer mapping for `HarnessUnresolvedError` (a retryable 503 / not-found 404 distinction) — candidate follow-up, deliberately out of this scope.
