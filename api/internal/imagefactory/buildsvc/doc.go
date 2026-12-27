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
//	Observe                 apply                             only terminal observations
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
// # Scope of this version (story S2: no behavior change)
//
//   - Success is applied as reported: the image ref is the provider's
//     PullRef for the build's target. The multi-arch verify gate
//     (ResolveImage + provider.VerifyMultiArch, verify_pending_since) is
//     story S3b.
//   - DispatchRequest.Architectures is the caller's list (today the
//     stored platform config). S3b makes it provider.RequiredPlatforms.
//   - AdoptExisting is not acted on yet (no registered provider sets it;
//     adopting needs the S3b verify gate).
//   - The reconciler is inert for a push-only provider with
//     MaxBuildDuration = 0 (today's GitHub Actions path): it makes no
//     Status call and no store query.
package buildsvc
