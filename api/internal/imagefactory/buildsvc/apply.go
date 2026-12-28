// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package buildsvc

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"

	"github.com/lenaxia/llmsafespaces/api/internal/imagefactory"
	"github.com/lenaxia/llmsafespaces/api/internal/imagefactory/provider"
)

// OnCallback is the PUSH completion path (moved from
// handlers/imagefactory_callback.go): load the row, short-circuit a
// terminal one, let the provider authenticate and decode the request
// (provider.VerifyCallback), then apply the observation.
//
// A callback for an already-terminal build returns nil without touching
// the request (an idempotent replay — no second transition, no second
// known_failure row). The returned *Error's Stage tells the HTTP layer
// which status to send.
func (s *Service) OnCallback(ctx context.Context, buildID string, r *http.Request) error {
	if s.builds == nil {
		return stageErr(StageLoad, errors.New("no build store wired"))
	}
	b, err := s.builds.GetBuild(ctx, buildID)
	if err != nil {
		return stageErr(StageLoad, err)
	}
	if !b.Open() {
		return nil
	}
	if !s.p.Capabilities().Completion.Has(provider.CompletionPush) {
		return stageErr(StageUnsupported, provider.Errorf(provider.ErrUnsupported, s.p.Name(), "VerifyCallback", "provider has no push completion"))
	}
	obs, err := s.p.VerifyCallback(ctx, s.Handle(b), r)
	if err != nil {
		return stageErr(StageCallback, err)
	}
	return s.apply(ctx, s.builds, b, obs)
}

// Apply is buildsvc.apply exported for the reconciler and tests: it
// applies one observation to one build row through st.
func (s *Service) Apply(ctx context.Context, st TransitionStore, b imagefactory.Build, obs provider.Observation) error {
	return s.apply(ctx, st, b, obs)
}

// apply converges both completion paths (design §3.5):
//
//  1. a non-terminal observation is ignored, and so is any observation of
//     a row that is not plainly 'dispatched' — a row already `verifying`
//     (verify_pending_since set) accepts no further observation, exactly
//     the model's guarded Observe (core[b] = "dispatched");
//  2. success → the multi-arch verify gate (story S3b, §3.11): the guarded
//     Observe(succeeded) moves the row to `verifying`, then verify reads
//     the registry (ResolveImage + provider.VerifyMultiArch). The
//     provider's self-reported success is necessary, never sufficient;
//     the registry's index digest is authoritative;
//  3. failure of class 'build' → explainer → guarded failed transition
//     that also records the known_failure row → extension review flag;
//  4. any other terminal class (infra, timeout, canceled) → a fixed
//     explanation, guarded failed transition, NO known_failure row, no
//     LLM, no review flag.
//
// A guarded write that loses the race (imagefactory.ErrBuildNotOpen) is a
// no-op: apply returns nil and skips every side effect.
func (s *Service) apply(ctx context.Context, st TransitionStore, b imagefactory.Build, obs provider.Observation) error {
	if !obs.Terminal() || !b.Open() || b.VerifyPendingSince != nil {
		return nil
	}
	switch obs.Phase {
	case provider.PhaseSucceeded:
		return s.observeSuccess(ctx, st, b, obs)
	case provider.PhaseFailed:
		if obs.Class == provider.ClassBuild {
			return s.applyBuildFailure(ctx, st, b, obs)
		}
		class := obs.Class
		if class == "" {
			class = provider.ClassInfra
		}
		return s.applyClassedFailure(ctx, st, b, class, obs.LogTail)
	case provider.PhaseCancelled:
		return s.applyClassedFailure(ctx, st, b, provider.ClassCancelled, obs.LogTail)
	case provider.PhaseTimedOut:
		return s.applyClassedFailure(ctx, st, b, provider.ClassTimeout, obs.LogTail)
	}
	return nil
}

func (s *Service) applyBuildFailure(ctx context.Context, st TransitionStore, b imagefactory.Build, obs provider.Observation) error {
	explanation, attributed := s.explain(ctx, obs.LogTail, b.ResolvedValues)
	kf := imagefactory.KnownFailure{
		SelectionHash: b.Hash,
		Selection:     b.ResolvedValues.Selection(),
		BaseName:      b.BaseName,
		Explanation:   explanation,
		FailureReason: obs.LogTail,
		Retriable:     true,
	}
	err := st.TransitionBuildFailed(ctx, b.ID, b.ConfigID, kf)
	if errors.Is(err, imagefactory.ErrBuildNotOpen) {
		return nil
	}
	if err != nil {
		return stageErr(StageFailed, err)
	}
	// If the explainer attributed the failure to one extension, flag it
	// for admin review (design/0046 attribution). Non-fatal: the
	// transition already committed, and the known_failure row is the
	// source of truth; an admin can set the flag by hand.
	if attributed != "" && s.reviewer != nil {
		if err := s.reviewer.SetExtensionReviewRequested(ctx, attributed, true); err != nil {
			s.warn(fmt.Sprintf("imagefactory: non-fatal — flag extension %s for review: %v", attributed, err))
		}
	}
	return nil
}

func (s *Service) applyClassedFailure(ctx context.Context, st ClassedFailureStore, b imagefactory.Build, class provider.FailureClass, logTail string) error {
	return s.failClassed(ctx, st, b, class, logTail, fixedExplanation(class))
}

func (s *Service) failClassed(ctx context.Context, st ClassedFailureStore, b imagefactory.Build, class provider.FailureClass, logTail, explanation string) error {
	err := st.TransitionBuildFailedClass(ctx, b.ID, b.ConfigID, string(class), logTail, explanation)
	if errors.Is(err, imagefactory.ErrBuildNotOpen) {
		return nil
	}
	if err != nil {
		return stageErr(StageFailed, err)
	}
	return nil
}

func fixedExplanation(class provider.FailureClass) string {
	switch class {
	case provider.ClassTimeout:
		return ExplanationTimeout
	case provider.ClassCancelled:
		return ExplanationCanceled
	default:
		return ExplanationInfra
	}
}

// explain calls the explainer (if wired) for a plain-language explanation
// and an optional extension attribution; it degrades to
// FallbackExplanation with no attribution.
func (s *Service) explain(ctx context.Context, logTail string, rv imagefactory.ResolvedValues) (string, string) {
	if s.explainer != nil {
		explanation, attributed, err := s.explainer.Explain(ctx, logTail, rv)
		if err == nil && explanation != "" {
			return explanation, attributed
		}
	}
	return FallbackExplanation, ""
}

func (s *Service) warn(msg string) {
	if s.logger != nil {
		s.logger.Warn(msg)
		return
	}
	log.Print(msg)
}

// Cancel is the core's user/admin cancel (the model's Cancel action): the
// guarded transition to failed/canceled FIRST, then the best-effort
// provider call, so a backend success that lands after Cancel returns can
// never publish the build (the model's Cancel ∥ Deliver/PollStatus
// traces). Canceling a
// terminal build is a no-op. No route calls it yet.
func (s *Service) Cancel(ctx context.Context, st TransitionStore, buildID string) error {
	b, err := st.GetBuild(ctx, buildID)
	if err != nil {
		return stageErr(StageLoad, err)
	}
	if !b.Open() {
		return nil
	}
	if err := s.applyClassedFailure(ctx, st, b, provider.ClassCancelled, ""); err != nil {
		return err
	}
	if err := s.p.Cancel(ctx, s.Handle(b)); err != nil && s.logger != nil {
		s.logger.Warn("image-factory: provider cancel failed (best-effort; the build is already canceled)", "build", b.ID, "error", err.Error())
	}
	return nil
}
