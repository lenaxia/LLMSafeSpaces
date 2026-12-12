# 1382 — trigger update-path rename collisions answer the descriptive 409 (item 1b)

**Story:** tsk-fallow-pamphlet-pearls (error-message ledger sweep) — item 1b, the scope
addition the dup-create-409 predecessor (tsk-mossy-toolbar-recants, PR #2294) handed
over in `/exchange/handoff-dup-create-409.md`: *"the trigger UPDATE path (rename to a
colliding name) still answers the opaque 500 — UpdateTrigger's store error flows to
respondStoreFault untouched, while the workflow handler covers its update path
(workflows.go:488). Extend the 409 classification to the update path, table-driven,
born-red."*

**Worktree:** `/workspace/lls-adis-4`, branch `adis/trigger-update-dup-409` (the
predecessor err-sweep worker had created it for this item when their lease lapsed —
nothing was committed; this work started from main `c2db55a78`).

## The defect

`TriggersHandler.update()` routed `UpdateTrigger`'s store error straight into
`respondStoreFault` → `500 {"error":"failed to update trigger"}` for a rename landing
on another trigger's owner-scoped name (`triggers_owner_name_uniq UNIQUE (owner_type,
owner_id, name)`, migration 000016). The create path had classified the same SQLSTATE
23505 since PR #2294 (`isTriggerNameCollision` → `409 "a trigger with this name or
slug already exists"`), and the workflow handler's update arm does the same
(`workflows.go` `isWorkflowUniqueViolation`). One verb later, same wrong status class
for a client-fixable conflict — the exact class the 2026-12-12 exercise's ledger
existed to sweep.

## The fix

One classification on the update arm, between the existing `ErrNotFound` 404 and the
generic fault 500 — `isTriggerNameCollision(err)` →
`409 {"error":"a trigger with this name or slug already exists"}` (the create path's
vocabulary verbatim). No pre-check read: the UPDATE already carries the verdict.
`updateTriggerRow` wraps the store call in `retryTransientStoreCall`, which returns
non-transient errors verbatim (the retry never fires on a constraint violation), so
the classifier sees the `*pgconn.PgError` exactly as create does — verified in the
code before relying on it. The classifier's doc comment now names both verbs. The pod
automation seam (`PUT /internal/v1/automation/triggers/:id` → `UserUpdate`) delegates
into the same `update()`, so the MCP `trigger_update` tool inherits the fix — pinned.

## Pins (born-red)

`api/internal/handlers/triggers_update_dup_name_409_test.go`:

- **`TestTriggerUpdate_DuplicateName409_AllShapes`** — table-driven over the four
  shapes the create-side story covered (cron/webhook × routine/workflow-target), each
  row creating two fresh names first (the happy path) then renaming one onto the
  other's name. Born-red: every collision row failed at the branch tip with the live
  defect — `expected: 409, actual: 500, body: {"error":"failed to update trigger"}`.
- **`TestTriggerUpdate_NameCollision_NonCollidingRenames`** — the arms the 409 must
  NOT swallow: fresh-name rename → 200 renamed; rename onto the row's OWN current name
  → 200 no-op (the unique index never conflicts a row with itself — the
  `updateCollisionStore` model excludes the updated row, Postgres semantics); case
  variant of a held name → 200; byte-equal repeat → 409. Case-sensitivity pinned as
  documented-not-changed (the create-side pin's update twin).
- **`TestPodAutomation_TriggerUpdateDuplicateName409`** — the automation-delegation
  surface carries the 409 and message through unchanged (mock gains an `updateErr`
  arm, mirroring `createErr`).

The `updateCollisionStore` in the test file models the real constraint on BOTH write
verbs (create + update, self-excluded on update) — not a hand-picked error shape; the
shared `mockTriggerStore` keeps its insert-anything shape (one additive field:
`updateErr`).

## Gates

- `go test ./api/internal/handlers/ -count=1` — green (132.9s).
- Born-red run before the fix commit: all collision rows red (REST + automation).
- `make fmt-check` — exit 0.
- `golangci-lint run ./api/internal/handlers/...` — 0 issues.
- CI carries the rest (full race suite, coverage, lint, review lane); govulncheck
  GO-2026-7052 stays the known fleet-wide red — never chased.

## Review round 0 (folded)

The repo's review lane APPROVED with one advisory (docs-truth): the PR body's
claim that "the spec documents `default` errors for the operation" was false —
the spec carries zero `default:` keys, and both trigger update verbs documented
only 200/400/401(/403)/404 while both create verbs document their 409 with the
`Conflict` ref. Folded spec-only: `"409": $ref Conflict` added to `updateTrigger`
and `updateOrgTrigger` (sdks/openapi.yaml), so generated SDK clients model the
update-path 409 the same way the create-path twin models it; the PR body's false
claim replaced with the actual state. No code change rode the fold.

## Boundary

- Collision semantics stay case-sensitive and name-only (the constraint has no slug
  column; the message keeps "name or slug" for workflow-side vocabulary parity) —
  documented, not changed, pinned.
- The create path, the workflow create/update arms, and the ledger items 1–7 were
  PR #2294/#2295/#2297's scope; this story is only the update arm the handoff added.
