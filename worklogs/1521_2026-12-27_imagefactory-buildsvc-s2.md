# Worklog: Image factory S2 — `buildsvc` core + migration 000071, no behavior change

**Date:** 2026-12-27
**Session:** Image-factory design §8 story S2: move the build orchestration out of the handlers into a provider-agnostic core (`api/internal/imagefactory/buildsvc`), guard every build transition, add the reconciler, and add migration 000071's provider columns.
**Status:** Complete

---

## Objective

Implement S2 as written in the approved image-factory design (`01-design.md`
§3.5, §3.8, §7, §8 S2; out-of-repo, see `spec/tla/README.md` "Design
source"):

- `buildsvc`: the orchestration from `handlers/imagefactory_create.go`
  (render → dispatch → commit → cancel-on-conflict) and
  `handlers/imagefactory_callback.go` (token check, transitions, explainer),
  the reconciler, and guarded transitions;
- `services/database/imagefactory.go`: guarded `Transition*`, the poll
  queries, the new columns;
- migration `000071_image_factory_provider` (mirrored into `helm/migrations/`);
- thin `handlers/imagefactory_{create,callback}.go`.

Acceptance criteria:
1. All existing `handlers/imagefactory_*_test.go` (including e2e) pass with
   only import/constructor changes.
2. A push and a poll observation racing on one build produce exactly one
   transition and one known_failure row.
3. The reconciler is inert (no `Status` calls) for a push-only provider
   with `MaxBuildDuration=0`.

---

## Work Completed

### `api/internal/imagefactory/buildsvc` (new)

- `Service.Start`: dispatch-before-commit; Strict providers retried on
  `ErrTransient` with the same BuildID; `MaxContextBytes` check; writes
  `provider`, `provider_ref`, `logs_url`, `deadline_at`, `next_poll_at`;
  cancels the dispatched build on a scoped-name conflict. Returns a
  `*buildsvc.Error` with a `Stage`, so the handler keeps today's status codes.
- `Service.OnCallback` → `provider.VerifyCallback` → `apply`. A terminal row
  short-circuits before auth, as today.
- `apply` (design §3.5): non-terminal ignored. Success → `PullRef` → guarded
  succeeded. Class `build` → explainer → guarded failed + known_failure →
  review flag. `infra`/`timeout`/`canceled` → fixed explanation, guarded
  failed, no known_failure, no LLM, no flag. A lost race
  (`imagefactory.ErrBuildNotOpen`) is a no-op with no side effect.
- `Service.Cancel` (the model's `Cancel` action): guarded transition first,
  then the provider call. No route calls it yet.
- `Reconciler`: `Active()` is false for a push-only provider with no
  deadline, and then `Run` returns at once and `Tick` makes no call at all.
  When active it claims due rows (`ClaimDueBuilds`, FOR UPDATE SKIP LOCKED,
  leased by bumping `next_poll_at`), enforces `deadline_at` (Cancel →
  timed_out), polls `Status`, fails after 3× `ErrBuildNotFound`, backs off
  ×4 on other errors, and fails non-active-provider rows after
  2 × max(MaxBuildDuration, 2h).
- `doc.go` maps each function to its TLA+ model action.

### Database

- `000071_image_factory_provider.{up,down}.sql`: the 8 columns from design
  §3.8, a `failure_class` CHECK (`build|infra|timeout|canceled`; US spelling,
  per S1), a back-fill `provider_ref = gh_run_id::text`, and `idx_builds_poll`.
- `TransitionBuildSucceeded` / `TransitionBuildFailed` are now **guarded**
  (`WHERE id=$n AND status='dispatched'`). Zero rows → rollback with no
  config flip and no known_failure insert → `ErrBuildNotOpen`. New:
  `TransitionBuildFailedClass`, `ClaimDueBuilds`, `SetBuildPollState`,
  `ListStaleForeignBuilds`. `buildColumns`/`scanBuild` and the
  `CreateConfigAndBuild` insert carry the new columns.

### Handlers

- `imagefactory_legacy_provider.go`: **transitional** adapter that exposes
  today's GitHub Actions path (dispatcher + image repo + callback wire
  format) as a `provider.ImageFactoryProvider`, so buildsvc drives it with
  no behavior change. Push-only, OutcomeOnly, no deadline. S3 moves it into
  `provider/githubrunner` and deletes this file.
- `ImageFactoryHandler.BuildService()` builds the core from the handler's
  existing fields on each request. Every existing setter and struct-literal
  construction still works.
- `CreateConfig` and `Callback` keep only routing and status codes.

### Wiring and CI

- `app.go` starts `imageBuildReconciler.Run`. With the legacy provider it
  logs "inert" and returns.
- `secrets-integration.yml`: new `-tags=integration` step for `buildsvc`
  (real-PG race and claim tests), and `buildsvc/` added to the path filter.

---

## Key Decisions

- **The existing handler tests need zero changes, not just constructor
  changes.** The handler keeps its fields and setters and composes buildsvc
  per request.
- **The legacy adapter lives in `handlers` until S3.** The dispatcher it
  wraps is still in `handlers`. It is unregistered and confined to one file.
- **S2 keeps today's behavior where S3b changes it:** no verify gate
  (success is applied as reported, `image_ref` = today's tag), and
  `Architectures` is the stored platform config.
- **AdoptExisting is not acted on.** No provider sets it, and adopting needs
  the S3b verify gate.
- **`gh_run_id` is mirrored from a decimal BuildRef** (`legacyRunID`), so the
  build JSON (`ghRunId`) is unchanged. A non-numeric ref (an ARN) leaves it NULL.
- **buildsvc imports `services/database`** only for `ErrConflict`
  (cancel-on-conflict). A dependency test pins that it imports no concrete
  provider, handler, server or app.
- **Non-build failures need a `ClassedFailureStore`.** A store without one
  makes `apply` refuse, so an infra failure can never silently become a
  known failure.
- **The explainer runs before the guarded write.** In a push ∥ poll race
  both observers may call the LLM once, but only the winner writes and
  flags.

---

## Blockers

None.

---

## Tests Run

- `go test -run '<all 121 Test* in handlers/imagefactory_*_test.go>' ./api/internal/handlers/`:
  121/121 pass with **no test-file changes**. The full handlers package and
  the app package also pass (`-short`).
- `go test -race ./api/internal/imagefactory/... ./api/internal/services/database/` pass.
- Real Postgres (local 16.4, fresh DB, the CI step order: database then
  buildsvc in one DB):
  `go test -race -tags integration ./api/internal/services/database/ ./api/internal/imagefactory/buildsvc/` pass.
- Criterion 2: `TestRace_*` (in-memory guarded store) and
  `TestIntegration_Race_*` (real PG). A rendezvous holds both observers until
  each has read the row as `dispatched`, so both really observe it
  (VerifyCallback = 1, Status = 1). Result: exactly 1 committed transition,
  1 lost guard, 1 known_failure row, 1 review flag. Mutation checks: removing
  the guard from the in-memory store, or `AND status='dispatched'` from
  `TransitionBuildFailed`'s SQL, fails them (`won=2 lost=0`).
- Criterion 3: `TestReconciler_InertForPushOnlyWithoutDeadline` uses a row
  whose poll and deadline are both overdue. Result: 0 Status, 0 Cancel,
  0 store calls, and `Run` returns. Its contrast test, a push provider with a
  deadline, enforces the deadline and still never polls.
- Migration 000071: down → up → up applied by hand on PG (idempotent).
  `helm/migrations` is byte-identical.
- `golangci-lint` reports 0 issues (with and without `integration`). `goimports`
  and `misspell -locale US` are clean.

---

## Next Steps

- **S3:** move `imagefactory_legacy_provider.go`, the dispatcher and the
  ghcr resolver into `provider/githubrunner`, register it, and build the
  provider in `app.go` with `provider.New`. The handler then receives the
  provider rather than composing the adapter.
- **S3b:** the verify gate in `apply` (`verify_pending_since`, ResolveImage
  + VerifyMultiArch, reconciler retry of pending verifies), `RequiredPlatforms`
  in `Start`, and AdoptExisting. At that point drive `providertest` through
  `buildsvc` (or prove its transitions match `providertest/core.go`) and
  delete the reference core, as S1's worklog proposed. It cannot pass the
  suite's verify cases before S3b.

---

## Files Modified

- `api/internal/imagefactory/buildsvc/{doc,service,start,apply,reconciler}.go` + tests (`*_test.go`, `race_integration_test.go`)
- `api/internal/imagefactory/types.go` (Build provider fields, `Open`, `ErrBuildNotOpen`)
- `api/internal/services/database/imagefactory.go`, `imagefactory_test.go`
- `api/migrations/000071_image_factory_provider.{up,down}.sql`, `helm/migrations/` mirror
- `api/internal/handlers/imagefactory{,_create,_callback,_explainer}.go`, `imagefactory_legacy_provider{,_test}.go`
- `api/internal/app/app.go`
- `.github/workflows/secrets-integration.yml`
