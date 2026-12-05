# Worklog: Fix HarnessRouter nil-Factory panic on non-default harness session create

**Date:** 2026-12-05
**Session:** Diagnosed and fixed the 500s on `POST /api/v1/workspaces/:id/sessions/new` for the first-ever pi-harness workspace
**Status:** Complete

---

## Objective

Every attempt to create a new session in workspace `f6857bbd-aedc-4256-bbba-30ad023f2f63` (the first workspace provisioned with `spec.harness: pi`) returned HTTP 500. Diagnose the root cause and fix it per repo rules (TDD, zero-debt, adversarial review).

---

## Work Completed

### Diagnosis

- Cluster inspection (`kubectl`, context `admin@home-kubernetes`, namespace `llmsafespaces`): workspace pod `f6857bbd...-214faf5c` Running 2/2, CRD `spec.harness: pi`, phase Active — the workspace itself was healthy.
- API logs (`deploy/llmsafespaces-api`, pod `...5zbql`) showed `POST /api/v1/workspaces/f6857bbd.../sessions/new` dying to a Gin recovery-middleware catch:
  `panic: runtime error: invalid memory address or nil pointer dereference` at `pkg/agent/harnessrouter.go:165` (`adapterForType`) ← `adapterFor:127` ← `CreateSession:180` ← `EnsureSession` (`api/internal/services/workspace/workspace_service.go:1837`).

### Root cause

`NewHarnessRouter` normalizes a nil `cfg.Factory` into a **local** variable used only for the eager default-harness construction (`harnessrouter.go:102-107`), but never writes it back — the router stores `cfg` with `Factory` still nil. Every opencode (default) workspace is served from the pre-seeded `adapters` map (early return at line 163), so the nil field was never read. The first non-default harness lazily constructs at `adapterForType:165` via `h.cfg.Factory(t, h.cfg.Deps)` — a nil function call → panic → 500.

- The production wiring (`api/internal/app/app.go:252`) passes no `Factory` (documented to mean "use `NewAdapterForType`") and does register both harness factories (`agentoc.RegisterAdapter()`, `agentpi.RegisterAdapter()`), so the pi adapter would have constructed fine had the nil Factory been normalized.
- Every existing `harnessrouter_test.go` test injects `Factory:` explicitly — the nil-Factory lazy path was untested, which is why the bug shipped.

### Fix

`pkg/agent/harnessrouter.go`: write the normalized factory back (`cfg.Factory = factory`) before constructing the router, so `adapterForType`'s lazy path calls the registry wrapper instead of nil. cfg is a by-value copy; no caller aliasing. Single production caller of `NewHarnessRouter` (app.go) + tests.

### Regression test

`TestHarnessRouter_NilFactoryLazyBuildsNonDefaultHarness` (harnessrouter_test.go): router built with nil `Factory`, a registered non-default harness, and a lookup routing one workspace to it. Verified failing first — it reproduced the exact production panic stack (`adapterForType` harnessrouter.go:165) — then passing after the one-line fix.

---

## Key Decisions

- Fix in the constructor (normalize-then-store) rather than guarding `adapterForType` at the call site: root cause, one mutation point, keeps the lazy path identical to the eager path's factory semantics.
- Test uses the package-local `testFactoryAgentType` (not `AgentTypePi`): `pkg/agent` cannot import `pkg/agent/pi` (import cycle) and the panic is harness-agnostic — any non-default harness with nil Factory triggers it.

## Assumptions (stated and validated)

1. The 500s and the logged panic are the same failure. **Validated:** identical request path in the panic stack and the user-reported symptom; timestamps match the session-create attempts.
2. `spec.harness` is the routing input. **Validated:** `kubectl get workspace f6857bbd -o jsonpath='{.spec.harness}'` → `pi`.
3. The pi adapter factory is registered in the API binary. **Validated:** `api/internal/app/app.go:213` (`agentpi.RegisterAdapter()`).
4. No other consumer reads `cfg.Factory` post-construction. **Validated:** grep — the only read is `adapterForType:166`.

---

## Blockers

None. Note for deploy: the running `llmsafespaces-api` (129m old, predates fix) must be rebuilt/redeployed for the pi workspace to recover; the workspace pod itself needs no action.

---

## Tests Run

- `go test ./pkg/agent/ -run TestHarnessRouter_NilFactoryLazyBuildsNonDefaultHarness -timeout 60s` — FAIL before fix (reproduces the prod panic), PASS after.
- `go test ./pkg/agent/ -timeout 120s` — ok.
- `go build ./...`, `go vet ./pkg/agent/ ./api/...` — clean.
- `golangci-lint run pkg/agent/...` — 0 issues.

---

## Next Steps

- Deploy the rebuilt API image; verify `POST .../sessions/new` on the pi workspace returns 2xx.
- If pi session create then surfaces non-panic adapter errors (transport-level), treat as new work — out of scope here.
