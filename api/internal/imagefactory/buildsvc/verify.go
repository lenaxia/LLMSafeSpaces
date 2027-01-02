// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package buildsvc

import (
	"context"
	"errors"
	"time"

	"github.com/lenaxia/llmsafespaces/api/internal/imagefactory"
	"github.com/lenaxia/llmsafespaces/api/internal/imagefactory/provider"
)

// ExplanationIncompleteImage is the fixed explanation of a build whose
// provider reported success but whose image breaks the multi-arch
// contract (design §3.11). It is class 'infra': the provider's fault, not
// the selection's, so it never reaches the LLM explainer, writes no
// known_failure row and flags no extension.
const ExplanationIncompleteImage = "the image builder did not publish an image for every required platform (linux/amd64 and linux/arm64); this is an infrastructure fault unrelated to this selection — save the config again to retry"

// ExplanationImageMissing is the fixed explanation of a build reported
// successful whose tag the registry confirms absent ("built but not in
// registry", design §3.3 ErrImageNotFound). Class 'infra'.
const ExplanationImageMissing = "the image builder reported success but the image is not in the registry; this is an infrastructure fault unrelated to this selection — save the config again to retry"

// VerifyRetryFloor is the shortest gap between two verification attempts
// of one build while the registry is unreadable.
const VerifyRetryFloor = 10 * time.Second

// verifyRetryInterval is when a deferred verification is retried: the
// reconciler's own tick (the provider's PollInterval, or DeadlineTick for
// a push provider), never faster than VerifyRetryFloor.
func (s *Service) verifyRetryInterval() time.Duration {
	caps := s.p.Capabilities()
	d := DeadlineTick
	if caps.Completion.Has(provider.CompletionPoll) && caps.PollInterval > 0 {
		d = caps.PollInterval
	}
	if d < VerifyRetryFloor {
		d = VerifyRetryFloor
	}
	return d
}

// observeSuccess is the model's guarded Observe(succeeded) followed by an
// immediate Verify attempt. The first write records `verifying`
// (verify_pending_since, and next_poll_at for the reconciler's retry)
// BEFORE the registry is read, so a crash or an outage between the two
// leaves a row the reconciler finishes — never one that silently waits
// for a callback that already came.
func (s *Service) observeSuccess(ctx context.Context, st TransitionStore, b imagefactory.Build, obs provider.Observation) error {
	now := s.now()
	err := st.MarkBuildVerifyPending(ctx, b.ID, now, now.Add(s.verifyRetryInterval()))
	if errors.Is(err, imagefactory.ErrBuildNotOpen) {
		return nil // another observer already moved it (verifying or terminal)
	}
	if err != nil {
		return stageErr(StageSucceeded, err)
	}
	b.VerifyPendingSince = &now
	_, err = s.verify(ctx, st, b, obs.Digest)
	return err
}

// verify is the model's Verify action, the multi-arch gate of design
// §3.11 that every success path goes through: ResolveImage reads the
// tag's index with the provider's registry credentials, and
// provider.VerifyMultiArch — the ONE implementation of the contract —
// judges it.
//
//   - complete index → image_ref = PullRef(target, img), digest = the
//     registry's index digest, guarded succeeded transition;
//   - ErrIncompleteImage (not an index, a required platform or its child
//     manifest missing) or ErrImageNotFound → failed / infra with a fixed
//     explanation: image_ref is never written, no known_failure row;
//   - anything else (ErrRegistryUnavailable above all, which is NEVER
//     "absent") → deferred: the row stays verifying and the reconciler
//     retries until it verifies or deadline_at times it out.
//
// reported is the digest the provider observed ("" when unknown); it is
// only cross-checked against the registry's, never trusted. deferred
// reports whether the row is still verifying.
func (s *Service) verify(ctx context.Context, st TransitionStore, b imagefactory.Build, reported string) (deferred bool, err error) {
	h := s.Handle(b)
	img, err := s.p.ResolveImage(ctx, h.Target)
	if err == nil {
		err = provider.VerifyMultiArch(img)
	}
	switch {
	case err == nil:
		if reported != "" && reported != img.Digest && s.logger != nil {
			s.logger.Warn("image-factory: reported digest differs from the registry's index digest; the registry's is recorded",
				"build", b.ID, "reported", reported, "registry", img.Digest)
		}
		terr := st.TransitionBuildSucceeded(ctx, b.ID, b.ConfigID, s.p.PullRef(h.Target, img), img.Digest)
		if errors.Is(terr, imagefactory.ErrBuildNotOpen) {
			return false, nil
		}
		if terr != nil {
			return false, stageErr(StageSucceeded, terr)
		}
		return false, nil
	case errors.Is(err, provider.ErrIncompleteImage):
		s.warnVerify(b, "image-factory: multi-arch contract violated; build failed (infra), nothing published", err)
		return false, s.failClassed(ctx, st, b, provider.ClassInfra, err.Error(), ExplanationIncompleteImage)
	case errors.Is(err, provider.ErrImageNotFound):
		s.warnVerify(b, "image-factory: provider reported success but the registry has no such tag; build failed (infra)", err)
		return false, s.failClassed(ctx, st, b, provider.ClassInfra, err.Error(), ExplanationImageMissing)
	default:
		s.warnVerify(b, "image-factory: registry unreadable during verify; retrying on a later reconciler tick", err)
		return true, nil
	}
}

func (s *Service) warnVerify(b imagefactory.Build, msg string, err error) {
	if s.logger != nil {
		s.logger.Warn(msg, "build", b.ID, "provider", s.p.Name(), "error", err.Error())
	}
}
