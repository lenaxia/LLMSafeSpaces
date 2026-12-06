# Worklog: #2191 — deny-bound knob resolves once at authority construction

**Date:** 2026-12-06
**Session:** consolidate the permission-ask deny-bound knob's resolution from the two wiring sites (the opencode and pi legs of authority construction) into the single site both legs consume — sessionstate.New (round-2 audit deviation #5)
**Status:** Complete

---

## Objective

Issue #2191 (round-2 audit, `/tmp/opencode/round2-audit.md` §5.2 + deviations #5): the #2127 deny-bound knob resolved at TWO wiring sites — `sessionstate_wiring.go` (`newStateAuthority`, the opencode leg) and `sessionstate_pi_wiring.go` (`newPiStateAuthority`, the pi leg), both calling `permissionAskDenyBound()`. One knob function, two callers; a third harness path is where that drifts (a future leg that forgets to resolve falls to the package default and silently ignores the env override — harness-to-harness drift). Also a dual default: the wiring's `def = 600` and the package's `PermissionAskBoundDefault = 10m` were two constants that could drift apart.

Fix: resolve the bound ONCE at the authority construction entry — `sessionstate.New`, the site every harness leg flows through by construction — with both legs consuming it by leaving `Config.PermissionAskBound` unset. Existing deny-bound pins unchanged (explicit config values keep winning verbatim).

---

## Work Completed

### The single resolution site

- `sessionstate/reconcile.go`: `permissionAskDenyBound()` (wiring-layer, deleted) became `permissionAskDenyBoundEnv()` (package-internal, next to `PermissionAskBoundDefault`): env `LLMSAFESPACES_PERMISSION_ASK_DENY_BOUND` (seconds); unset/malformed/non-positive ⇒ `PermissionAskBoundDefault`. ONE default constant now — the wiring's duplicate `def = 600` is gone.
- `sessionstate/authority.go` `New()`: normalization block after the 0073 defaults — `if cfg.PermissionAskBound <= 0 { cfg.PermissionAskBound = permissionAskDenyBoundEnv() }`. Explicit positive values win verbatim (the pins' injection seam); the env is consulted exactly once per authority, at construction — never on the reconcile hot path.
- `sessionstate/authority.go` Config field doc: states the single-site rule and the resolution order.

### Both legs consume the single site

- `sessionstate_wiring.go` (opencode leg): `permissionAskDenyBound()` deleted; the `PermissionAskBound:` field removed from the Config literal; the #2127 comment rewritten to scope-only (worker scope stays a wiring concern — the spawner registry is agentd's knowledge).
- `sessionstate_pi_wiring.go` (pi leg): the `PermissionAskBound:` field removed. The pi harness is permission-less (its actor has no answer_question surface — `errPiActionUnsupported`), so the deny arm is inert on that leg by construction; the scope gate stays wired as the ready posture.

### The accessor stays belt-only

`Authority.permissionAskBound()` (reconcile.go) keeps its zero/negative ⇒ default guard — unreachable through `New` since the normalization, but it holds the never-a-zero-bound rule for any authority shape that skips the constructor. Comment updated to say so.

### Pins (TDD — born red first)

- `sessionstate/permission_ask_bound_resolution_test.go` (package `sessionstate_test`, reuses the #2127 harness):
  - **2191-A** `TestPin_2191_EnvKnobResolvesAtConstruction` — born red against pre-#2191 (verified: the env was read only at the wiring sites; a directly constructed authority with the field unset never saw it): env `=1`, knobless authority, ask past 1s denies, and the deny feedback names the RESOLVED bound ("1s").
  - **2191-B** `TestPin_2191_BrokenKnobFallsToDefault` — unset/garbage/zero/negative env: a 60ms-aged ask survives (the 10m default owns the window; a broken knob never widens into a zero bound).
  - **2191-C** `TestPin_2191_ExplicitConfigWinsOverEnv` — env `=3600`, injected 40ms: the deny fires at 40ms with "40ms" in the feedback (the #2127 pins' injection seam unchanged, env loses).
- `cmd/workspace-agentd/permission_ask_bound_wiring_test.go` (package `main`): **2191-D** `TestPin_2191_OpencodeLegConsumesConstructionResolution` — the opencode leg's PRODUCTION wiring (newStateAuthority, real boot probes, fake 1.18.15 harness serving the permission-reply route + honest ask lists) under env `=1`: the leg-constructed authority denies past the env bound — pins that the env knob reaches the leg's authority through the construction site (guards the drift class: a leg that hardcodes or mis-resolves the bound reddens it).
  - No pi-leg behavioral pin is possible: the pi actor has no answer_question surface (Unimplemented on every answer forward), so a deny can never complete there. The pi leg's consumption is structural — its Config literal carries no `PermissionAskBound` (visible in the diff) and its authority flows through the same `New`.
  - 2191-D is green against BOTH pre- and post-fix shapes (pre-fix the leg resolved the env itself — the refactor is behavior-preserving at the leg by design); its value is the guard against a future leg-local resolution drift.

---

## Key Decisions

- **The resolution site is `sessionstate.New`, not a shared wiring helper.** The two legs are constructed from four different call sites (main.go, sidecar_mode.go, sidecar_pi.go, tests) — there is no shared wiring-layer entry above them to hoist a single call into, and a memoized package-level resolver is hidden global state. `New` is the one place every construction path flows through; a future third harness cannot forget to consume it. Trade-off: the `sessionstate` package now reads one env var at construction time, where the 0073 publisher knobs keep their env overrides at the wiring layer — the #2191 single-site requirement is exactly the reason this knob differs, and the Config field doc says so.
- **Env read at construction, not at reconcile time.** The old wiring resolved once per authority construction; the new site preserves that cardinality — a knob change still requires a restart, no hot-path env reads.
- **The pi leg keeps `BoardWorkers` wired without a bound field.** Removing the scope gate too would change the leg's posture toward the #2127 class; leaving it is the ready posture (documented in the comment).
- **No repolint rule for "the env literal appears only at the resolution site."** Considered and rejected: a bespoke lint rule for one knob is over-engineering for a contained refactor; the pin suite (construction resolution + leg guard) plus the diff's single production occurrence covers the drift class the audit named.

Assumptions stated and validated (Rule 7):

1. Both harness legs' authorities construct through `sessionstate.New` — verified by reading `newStateAuthority` (sessionstate_wiring.go) and `newPiStateAuthority` (sessionstate_pi_wiring.go); both build a `Config` and call `sessionstate.New(cfg)`.
2. No third production path set `Config.PermissionAskBound` — verified by grep at pre-fix HEAD: only the two wiring sites; tests inject explicitly.
3. The env knob is unset in CI — verified by grepping `.github/workflows/` for `LLMSAFESPACES_PERMISSION_ASK_DENY_BOUND` (zero matches), so the construction-time default matches the old wiring-resolved default on every CI leg.
4. No test constructs `BoardWorkers` without an injected `PermissionAskBound` — verified by grep over `cmd/**/*_test.go`: only the permission-ask pin files (always inject) and the new #2191 files; no env-leakage surface into unrelated tests.

---

## Blockers

None.

---

## Tests Run

- `go test -run 'TestPin_2191' ./cmd/workspace-agentd/sessionstate/` — RED at the pre-fix shape on 2191-A (born red verified: `PermissionAskDenied: expected 1, actual 0` — the env was invisible to a directly constructed authority); green after the fix.
- `go test -run 'TestPin_2191_OpencodeLegConsumesConstructionResolution' ./cmd/workspace-agentd/` — green pre-fix (guard semantics) and post-fix.
- `go test -run 'TestPin_2191|TestPin_2127' ./cmd/workspace-agentd/sessionstate/ ./cmd/workspace-agentd/` — ok (all nine #2127 pins unchanged and green + the four #2191 pins).
- `go test ./cmd/workspace-agentd/sessionstate/...` — ok, 28.0s (full package).
- `go test ./cmd/workspace-agentd/` — FAIL on `TestSupervisePiSubprocess_GracefulShutdown` and `TestSupervisePiSubprocess_RepeatSignalExitsAtOnce` (60s timeouts) — **pre-existing at origin/main, reproduced on the pristine checkout** (`/tmp/opencode/pi-audit-wt`, same two tests, same timeouts); the audit's "main is not fully green (pi era)" class, untouched by this diff. Every other test in the package passes.
- `make fmt-check` — clean. `go build ./...` — clean. `go vet ./cmd/workspace-agentd/... ./pkg/...` — clean.

---

## Next Steps

- AI review loop on the PR until APPROVED; orchestrator merges (worker never merges).
- Post-merge: the post-merge worklog-numbering bot assigns this file's real NNNN.
- The audit's other registered deviations (rc1Reclaims v2 arm deletion, isSessionNotFoundErr typed sentinel, relay v4 knob retirement, ladder knob collapse) are separate lanes, not this one.

---

## Files Modified

- `cmd/workspace-agentd/sessionstate/authority.go` — New() gains the single resolution site; Config field doc.
- `cmd/workspace-agentd/sessionstate/reconcile.go` — `permissionAskDenyBoundEnv()` next to `PermissionAskBoundDefault`; accessor comment.
- `cmd/workspace-agentd/sessionstate_wiring.go` — wiring resolution deleted (function + field); scope comment rewritten.
- `cmd/workspace-agentd/sessionstate_pi_wiring.go` — field removed; scope comment.
- `cmd/workspace-agentd/sessionstate/permission_ask_bound_resolution_test.go` — new (2191-A/B/C).
- `cmd/workspace-agentd/permission_ask_bound_wiring_test.go` — new (2191-D).
- `worklogs/NNNN_2026-12-06_2191-deny-bound-single-resolution.md` — this file.
