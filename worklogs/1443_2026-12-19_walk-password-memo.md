# Worklog: The walk-level workspace-password memo (the b7e9c337 phantom-busy cascade)

**Date:** 2026-12-19
**Session:** The release-blocking N+1 fix — the session-state reconcile's phantom-busy heal fired one workspace-password resolution per session in the pi adapter's file walk (791 × wsstate Redis GET under one walk deadline, K8s Secret GET fail-through saturating the client-go rate limiter); the walk skipped rows and the UI pinned every session busy. The fix memoizes the credential walk-level and rides the phase-change invalidation hook.
**Status:** Complete

---

## Objective

Kill the per-session workspace-password resolution in the pi transport's session walk (`pkg/agent/pi/adapter.go` `ListSessions` → `OpenSessionFile` per session → `PodTransport.resolve` → wired resolver → `ResolverHost.GetPassword` → wsstate `GetCachedPassword` Redis GET, K8s Secret GET as fail-through) without breaking the rotation correctness (same-ID secret regeneration on Failed/lost-secret heals) or the §D1 no-credentials-in-logs discipline.

---

## Work Completed

### The walk-level memo (pkg/agent/pi/podtransport.go)

- `pwMemo`: in-process map keyed by workspaceID, TTL-bounded (`pwMemoTTL` = 5m). Only successful resolutions memoize (the catalog-memo posture: a failure retries next walk, once per walk). `resolve` consults it through `workspacePassword`; the pod-IP leg stays per-call BY DESIGN (a memoized IP routes a restarted workspace at a corpse for the TTL window).
- Eviction (round-1 review): expired entries evict on sight in `get` and via an opportunistic sweep in `put` — expired credential bytes leave process memory; `byWS` stays bounded by the live workspace set.
- The invalidation hook (round-0/1 reviews): `PodTransport.InvalidatePassword(workspaceID)` drops the entry; forwarded by `pi.Adapter.InvalidatePassword`, fanned out by `HarnessRouter.InvalidatePassword` (every constructed adapter, per harness TYPE — a workspace's memo may exist on a harness it is no longer bound to), invoked structurally from `ProxyHandler.invalidateCaches` alongside the wsstate `InvalidateAll` DEL, and forwarded EXPLICITLY through `systemnotices.noticingAdapter` (the wrapper embeds the `agent.Adapter` interface — without the forward the structural assertion failed silently in production, the #1127 lesson).

### The pins

- Born-red (commit 1): `TestAdapter_Walk_ResolvesPasswordOnce` — 1 resolution for a 50-session walk; RED on the un-fixed transport at exactly 51 (1 enumeration + 50 file opens). `TestAdapter_Walk_FailedResolutionSurfacesOnce` — one failed resolution per walk, error surfaces (the walk aborts at enumeration; never a per-session retry storm).
- The memo's semantics: TTL expiry re-consults the resolver (the failure-safe backstop), per-workspace key isolation, evict-on-expiry (`len(byWS)` shrinks), the invalidation surfacing the rotated credential ON THE WIRE (the bridge decodes the basic-auth header), the adapter/router/wrapper forwards, and the handlers integration pin driving the EXACT production wiring shape (`systemnotices.Wrap(harnessRouter, …)` — the raw-router pin from round 1 bypassed precisely the wrapper where the chain was dead).
- Live verification (the b7e9c337 pod, bridge forwarded at 127.0.0.1:4096, the §D1 pair from the workspace-pw secret — credential in memory only): the REAL `adapter.ListSessions` walk through the production `PodTransport` — walk-1: 791 rows, 1 resolution (37s incl. 791 file streams); walk-2: 791 rows, 0 additional resolutions. The un-fixed transport would have fired 792.

---

## Key Decisions

- **Memo at the transport, not the adapter or the resolver host.** `PodTransport.resolve` is the per-call seam every walk leg goes through; the adapter delegates and the loopback transport holds a fixed credential (no memo needed). The resolver host is shared by the proxy hot path — a walk-shaped TTL there would change proxy semantics.
- **Password-only memoization.** The pod IP stays per-call: an IP dies with its pod; a memoized one masks the `ErrNoRunningPod` verdict and routes at a dead pod for the TTL window. Its per-session cost (one indexed CRD status read) is not the failing leg of the cascade — recorded as a follow-up.
- **The invalidation rides the EXISTING phase-change hook** rather than a TTL-only rotation story. The round-0 review proved same-ID rotation is real (`controller/internal/workspace/secrets.go` deletes + regenerates on Failed; the lost-secret heal in `phase_active.go` recycles the pod), so the TTL is documented as the FAILURE-SAFE backstop, not the rotation mechanism; `InvalidatePassword` gives the operator lever back.
- **Structural assertion, not an `agent.Adapter` method.** Widening the interface would tax every implementation (loopback, failedAdapter, the board delegates) for one transport layer's cache. The wrapper-forward lesson from #1127 is now pinned in `systemnotices` too.
- **No negative caching.** A failed resolution retries next walk — the fail-through-to-K8s path stays honest and a broken credential surfaces on every walk, once per walk.

---

## Blockers

None.

---

## Tests Run

- `go test ./pkg/agent/pi/ -count=1` — green (all four walk/memo pins + the full package).
- `go test ./pkg/agent/pi/ ./pkg/agent/ ./pkg/agent/systemnotices/ -race` on the new pins — green.
- `go test ./pkg/agent/ -count=1` (300s) — green. `go test ./api/internal/handlers/ -count=1` — green. `go test ./api/internal/services/wsstate/ ./pkg/agent/...` — green.
- `go build ./...`, `go vet` (touched packages), `gofmt -l` — clean.
- Live walk against the b7e9c337 pod (see above) — PASS: 1 resolution per walk, 0 additional on the memoized second walk, all 791 rows enumerated both walks.

---

## Next Steps

1. After the API redeploy carrying this fix: re-check workspace b7e9c337's phantom-busy heal end-to-end (the live unit-level verification here proves the resolution discipline; the heal's UI convergence rides the redeploy).
2. Follow-up (separate design): the pod-IP per-session CRD GET in the same walk — memoizing it has corpse-routing semantics that deserve their own TTL/invalidation shape.
3. The stale `/tmp/opencode/rev2-env.sh` still points at the retired workspace 6636ed00 (`WS_POD`, and `HARNESS_PW` resolves its deleted secret) — refresh it before any future rev2 live session.

---

## Files Modified

- `pkg/agent/pi/podtransport.go` — the `pwMemo` (get/put/invalidate, eviction sweep), `workspacePassword`, `PodTransport.InvalidatePassword`; the resolve() doc carries the design.
- `pkg/agent/pi/adapter.go` — `Adapter.InvalidatePassword` (the transport forward).
- `pkg/agent/pi/podtransport_test.go` — the resolver-swap sub-case resets the memo (the memo would mask the swap).
- `pkg/agent/pi/podtransport_password_memo_test.go` — the born-red walk pins + the memo semantics pins (TTL expiry, isolation, eviction, the wire-level rotated credential, the adapter forward).
- `pkg/agent/harnessrouter.go` — `HarnessRouter.InvalidatePassword` (the per-harness-TYPE fan-out).
- `pkg/agent/harnessrouter_pwinvalidate_pin_test.go` — the router-leg pins (memo reach + fan-out; external test package — `pkg/agent` tests cannot import `pkg/agent/pi` in-package).
- `pkg/agent/systemnotices/systemnotices.go` — the explicit `noticingAdapter.InvalidatePassword` forward.
- `pkg/agent/systemnotices/systemnotices_pwinvalidate_pin_test.go` — the wrapper-leg pin through `Wrap` (the hook visible on the wrapped method set + the re-consult; the hookless no-op).
- `api/internal/handlers/proxy_connections.go` — `invalidateCaches` invokes the hook structurally alongside the wsstate `InvalidateAll`.
- `api/internal/handlers/proxy_pwinvalidate_integration_test.go` — the full-chain integration pin at the production wiring shape (`systemnotices.Wrap`).
