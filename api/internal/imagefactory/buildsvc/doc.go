// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

// Package buildsvc is the image factory's provider-agnostic build core
// (image-factory design §3.5, §3.8). It owns the build lifecycle end to
// end — dispatch-before-commit, completion from either path (push
// callback or poll), the guarded terminal transitions, the failure
// explainer seam, deadlines — and talks to a build backend only through
// provider.ImageFactoryProvider. It never imports a concrete provider
// (README-LLM Rule 12); handlers keep only routing and status codes.
//
// # The state machine is the TLA+ model's
//
// spec/tla/ImageBuildLifecycle.tla is the source of truth. Each core
// action maps to one function here, and each DB transition is one guarded
// UPDATE whose WHERE clause is the action's enabling condition:
//
//	model action            buildsvc                          guard
//	StartDispatch→Commit    Service.Start                     dispatch-before-commit: a failed
//	                                                          Dispatch writes no row
//	Deliver (push)          Service.OnCallback → apply        row status = 'dispatched'
//	PollStatus (poll)       Reconciler.Tick → apply           row status = 'dispatched'
//	Observe(succeeded)      apply → MarkBuildVerifyPending    status 'dispatched' AND
//	                                                          verify_pending_since IS NULL
//	Observe(failed/build)   apply → TransitionBuildFailed     same guard (a verifying row
//	                                                          accepts no observation)
//	Verify                  verify (apply, Reconciler.Tick)   registry read + VerifyMultiArch;
//	                                                          guarded → succeeded | failed/infra
//	Timeout                 Reconciler.Tick (deadline_at)     Cancel, then guarded → timed_out
//	(provider switch)       Reconciler.Tick (stale sweep)     guarded → failed/infra
//
// State mapping (design §3.8): `verifying` = status 'dispatched' +
// verify_pending_since; `canceled`/`timed_out` = status 'failed' +
// failure_class. A guarded transition that matches zero rows returns
// imagefactory.ErrBuildNotOpen and has no side effect — a push and a poll
// observation racing on one build produce exactly one transition and at
// most one known_failure row.
//
// # The multi-arch contract (story S3b, design §3.11)
//
//   - Every success path verifies: a provider's "succeeded" is necessary,
//     never sufficient. ResolveImage reads the tag's index with the
//     provider's registry credentials; provider.VerifyMultiArch (the one
//     implementation) requires an index holding every
//     provider.RequiredPlatforms entry with its child manifest. The
//     registry's index digest is the one recorded.
//   - ErrIncompleteImage / ErrImageNotFound → failed / infra with a fixed
//     explanation: image_ref is never written, no known_failure row, no
//     LLM call, no review flag, never retried.
//   - Anything else (ErrRegistryUnavailable above all) defers: the row
//     stays verifying, next_poll_at schedules the retry, the reconciler
//     re-verifies (no Status call) until it succeeds or deadline_at times
//     it out. This is why a push provider needs a deadline (github-runner:
//     45m; NEG_PushNoDeadline).
//   - Start always dispatches exactly provider.Platforms(); StartRequest
//     has no architectures field, and the stored platform config is
//     informational.
//   - One refinement of the model, recorded: a classed (infra, canceled,
//     timed_out) failure written from a stale snapshot can still end a
//     verifying row. Like the model's Cancel and Timeout from `verifying`
//     it never publishes, so every safety property holds; the class-'build'
//     failure, which writes the known_failure row, is guarded in SQL.
//   - AdoptExisting is still not acted on (no registered provider sets
//     it); when it is, it goes through the same verify.
//   - The reconciler is inert only for a push-only provider with
//     MaxBuildDuration = 0, a shape no registered provider has any more.
package buildsvc
