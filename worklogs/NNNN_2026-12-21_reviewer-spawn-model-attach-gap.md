# Worklog: Reviewer spawn model attach gap (spawnFor)

**Date:** 2026-12-21
**Session:** Live sprint-board exercise root-caused to the persona lane's missing §5.1 model attach; fix + born-red pins
**Status:** Complete (local fix + pins; red→green verification rides CI)

---

## Objective

Root-cause the live board incident observed during the 2026-12-21 sprint-board exercise — reviewer sessions repeatedly born onto `opencode-relay/big-pickle`, dying on `429 FreeUsageLimitError`, reclaimed ×3, attempts burned into the `failed` terminus + escalated row — and fix the platform defect it exposed.

## Work Completed

### Root cause (evidence chain, file:line)

- `pkg/board/engine.go` — `claimModelFor` had one call site on the SPAWN application lane: `spawnAfter` (the worker lane, line 802). (Its second production call site, `ReentryModelFor` — `model.go:627`, wired at `app.go:2064` — is the §5.2 re-entry seam, not a spawn attach point; reworded per review round 0's docs-truth finding.) `spawnFor` — the persona lane serving the in_review reviewer entry (`stage.go` nudge → `nudge.fire` → `spawnFor`), the reconciler's persona re-arm (`reconciler.go` spawns loop), and the wrap-up reviewer — built its claim **without the attach**.
- `api/internal/app/board_spawner.go` (§5.1 step 2) — `if c.Model != nil { spec["model"] = ... }`; nil model ⇒ NO key ("absent model ⇒ no key", byte-identical discipline).
- `cmd/workspace-agentd/model_preflight.go` — the stamped-ref check runs only when non-empty; a model-less dispatch on a healthy writer leg PASSES the gate. The gate structurally cannot catch this class (matches CHANGELOG's scoping: "the 429-capacity case … is runtime territory — the sibling story").
- Pod render manifest (`.llmsafespaces-render.json`): `"settings.json": "absent"` — pi's writer rendered no default-model settings; a model-less session therefore fell to pi's default-selection rule over the platform-rendered `models.json`: first provider (`opencode-relay`) × first model (`big-pickle`, first entry of the free catalog).
- Role-swap red herring explained: `persona.go`'s role-only ruling says the role's model/tools/system-prompt are the source of truth, but only the system-prompt/tools half rides the persona path; the model leg is claimed-model-only and `spawnFor` never consulted it — swapping `in_review` to the implementer role changed nothing (confirmed live).
- Why the ladder churned instead of tripping the empty-turn breaker: each reclaim mints a FRESH session, so the per-session consecutive-zero-part counter reset every episode — one dead turn per session, never N in one.

### The fix

`pkg/board/engine.go` `spawnFor`: attach `c.Model, c.ModelSource = s.claimModelFor(ctx, c)` after the salvage attach — the same §5.1 contract as `spawnAfter`. Best-effort semantics preserved verbatim: stale ref degrades nil + WARN (never a failed spawn), empty chain dispatches model-less (honest absence, byte-identical).

### The pins (born-red)

- `pkg/board/persona_integration_test.go` — `TestPersona_ReviewerSpawnCarriesResolvedModel` (suite harness): ONE flow over two tasks. Task 1 (model_ref stamped): worker grant attaches (existing behavior, kept green) AND the reviewer spawn attaches (the born-red leg). Task 2 (no model anywhere): both lanes dispatch model-less (honest-absence back-compat).
- `pkg/board/spawn_persona_model_attach_internal_test.go` (new) — the in-package primitive, mirroring `spawn_after_model_heal_internal_test.go`: direct `spawnFor` on seeded in_review rows carrying live claim tokens; attach arm + honest-absence arm.

## Key Decisions

- **Attach in `spawnFor`, not moved into `spawnSync`:** minimal diff mirroring the documented §5.1 step-1 attach site; `spawnAfter`'s heal+attach pairing stays intact (the existing heal pin holds it). No double-attach (spawnSync attaches nothing; its only claim builders are the two lanes).
- **No gate change for the absent-key case:** the pre-flight gate's job is the model leg's ROUTING health; a model-less dispatch is a legitimate design shape (honest absence). The correct fix is the attach, not widening the gate. The residual gap (harness-default health when a dispatch is model-less) remains the CHANGELOG's "runtime territory" sibling — `modelProbe` (default OFF) is the surfacing lever, not a new gate.
- **Pins ride CI for red→green:** this pod has no PG harness (5433 closed, no postgres binary, no docker); both pins compile under `-tags integration` and skip via the DSN guard, per the suite's own convention.

## Blockers

- None for the fix. CI must run the two new PG pins (born-red verification: reviewer-lane assert fails on main, green on this branch).

## Tests Run

- `go build ./pkg/board/ ./api/... ./cmd/...` — OK (GOPROXY=direct; restricted-network convention per README-LLM).
- `go vet -tags integration ./pkg/board/` — OK.
- `go test -count=1 ./pkg/board/` — ok (4.4s, non-tagged suite green).
- `go test -tags integration -count=1 ./pkg/board/` — ok (PG pins compiled + skipped, DSN guard).
- `gofmt -l` on all touched files — clean. `golangci-lint` not installed in this pod (rides CI).
- NOT run (no PG in pod): the two new pins' red→green execution; CI owns it.

## Next Steps

- CI: confirm both pins red on main / green on this branch (run the posture of `go test -tags integration ./pkg/board/ -run 'TestSpawnFor_PersonaAttach|TestPersona_ReviewerSpawn'`).
- Open PR from `fix/reviewer-spawn-model-attach` (this pod holds only the local branch; push + PR + the review-iterate-approve cycle belong to the operator).
- Consider the follow-ups this incident surfaced, each its own story: (a) render pi `settings.json` with the workspace default so ANY model-less session inherits the workspace model instead of the catalog-order fallback; (b) enable-by-default or document `modelProbe` so `board_health.default_model` shows a 429 surface before spawns; (c) the reclaim loop burning attempts across fresh sessions defeats the per-session empty-turn breaker — a per-episode breaker keyed on the task (not the session) would park the row as `pending_input` instead of churning attempts.

## Files Modified

- `pkg/board/engine.go` — the fix (spawnFor model attach + comment).
- `pkg/board/persona_integration_test.go` — `TestPersona_ReviewerSpawnCarriesResolvedModel` (e2e pin, both lanes both arms).
- `pkg/board/spawn_persona_model_attach_internal_test.go` — new; `TestSpawnFor_PersonaAttachRidesResolvedModel` (primitive pin).

---

*Context note: worker artifacts from the same live exercise (`docs/hygiene.md`, `README.md` hygiene section, the paused `docs` story's claim) are deliberately left UNCOMMITTED in the shared checkout — they belong to the board's claims, not this fix.*
