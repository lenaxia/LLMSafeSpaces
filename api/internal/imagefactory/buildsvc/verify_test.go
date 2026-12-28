// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package buildsvc_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/lenaxia/llmsafespaces/api/internal/imagefactory"
	"github.com/lenaxia/llmsafespaces/api/internal/imagefactory/buildsvc"
	"github.com/lenaxia/llmsafespaces/api/internal/imagefactory/provider"
	"github.com/lenaxia/llmsafespaces/api/internal/imagefactory/provider/fake"
)

// Story S3b: the multi-arch verify gate (design §3.5 step 2, §3.11) on
// every success path, the model's Observe(succeeded) → verifying → Verify.

const fortyFive = 45 * time.Minute

// assertRejectedInfra is S3b criterion 1's shape: failed/infra, image_ref
// NULL, no known_failure row, no LLM call, no review flag, config rejected.
func assertRejectedInfra(t *testing.T, h *harness, id, wantReason string) {
	t.Helper()
	got := h.store.build(id)
	if got.Status != imagefactory.BuildFailed || got.FailureClass != string(provider.ClassInfra) {
		t.Fatalf("build = %q/%q, want failed/infra", got.Status, got.FailureClass)
	}
	if got.ImageRef != "" || got.Digest != "" {
		t.Fatalf("image_ref = %q digest = %q: an incomplete image must never be published", got.ImageRef, got.Digest)
	}
	if h.store.kfInserts != 0 || len(h.store.knownFailures) != 0 {
		t.Fatalf("known_failure writes = %d: a provider fault must not grey the selection out", h.store.kfInserts)
	}
	if h.explain.calls.Load() != 0 || h.reviewer.count() != 0 {
		t.Fatalf("explainer calls = %d, review flags = %d: infra never reaches the LLM", h.explain.calls.Load(), h.reviewer.count())
	}
	if !strings.Contains(got.FailureReason, wantReason) {
		t.Fatalf("failure_reason = %q, want it to name %q", got.FailureReason, wantReason)
	}
	if h.store.configs[got.ConfigID].Status != imagefactory.StatusRejected {
		t.Fatalf("config = %q, want rejected", h.store.configs[got.ConfigID].Status)
	}
	if h.store.transitions[id] != 1 {
		t.Fatalf("transitions = %d, want exactly 1", h.store.transitions[id])
	}
}

// incompleteScripts are the §3.9 "one arch pushed" variants: the backend
// reports success every time.
var incompleteScripts = []struct {
	name   string
	reason string
	script func(b *fake.Backend, id string)
}{
	{"amd64 only", "missing linux/arm64", func(b *fake.Backend, id string) { b.PushOnly(id, "sha256:one", "linux/amd64") }},
	{"arm64 only", "missing linux/amd64", func(b *fake.Backend, id string) { b.PushOnly(id, "sha256:one", "linux/arm64") }},
	{"single manifest", "is not an image index", func(b *fake.Backend, id string) { b.PushSingleManifest(id, "sha256:one") }},
	{"arm64 child missing", "child manifest missing for linux/arm64", func(b *fake.Backend, id string) {
		b.PushMissingChild(id, "sha256:one", "linux/arm64")
	}},
	{"nothing pushed", "image not found", func(b *fake.Backend, id string) { b.PushOnly(id, "sha256:one") }},
}

// Push path: a "succeeded" callback for a tag whose index lacks a
// required platform leaves the build failed/infra with image_ref NULL.
func TestVerify_PushSuccessWithIncompleteIndexFailsInfra(t *testing.T) {
	t.Parallel()
	for _, tc := range incompleteScripts {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := pushHarness(t, fortyFive)
			b := h.start(t, "s-incomplete")
			tc.script(h.backend, b.ID)
			if err := h.svc.OnCallback(context.Background(), b.ID, h.backend.Callback(b.ID, b.CallbackToken)); err != nil {
				t.Fatalf("OnCallback: %v", err)
			}
			assertRejectedInfra(t, h, b.ID, tc.reason)
		})
	}
}

// Poll path, same contract, through the reconciler with the fake.
func TestVerify_PollSuccessWithIncompleteIndexFailsInfra(t *testing.T) {
	t.Parallel()
	for _, tc := range incompleteScripts {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := pollHarness(t, 0)
			b := h.start(t, "s-incomplete")
			tc.script(h.backend, b.ID)
			h.clock.Advance(time.Minute)
			if err := h.rec.Tick(context.Background()); err != nil {
				t.Fatalf("Tick: %v", err)
			}
			assertRejectedInfra(t, h, b.ID, tc.reason)
			// An incomplete image is never retried by the reconciler.
			reads := h.p.status.Load()
			h.clock.Advance(time.Hour)
			if err := h.rec.Tick(context.Background()); err != nil {
				t.Fatalf("Tick: %v", err)
			}
			if h.p.status.Load() != reads || h.store.transitions[b.ID] != 1 {
				t.Fatalf("a failed build was observed again")
			}
		})
	}
}

// The registry's index digest is authoritative; a runner's differing
// report is only cross-checked. Attestation entries do not count.
func TestVerify_RegistryDigestIsAuthoritative(t *testing.T) {
	t.Parallel()
	h := pushHarness(t, fortyFive)
	b := h.start(t, "s-digest")
	h.backend.CompleteWithAttestations(b.ID, "sha256:registry")
	if err := h.svc.OnCallback(context.Background(), b.ID, fakeCallback(t, b, provider.PhaseSucceeded, "sha256:runner-says")); err != nil {
		t.Fatalf("OnCallback: %v", err)
	}
	got := h.store.build(b.ID)
	if got.Status != imagefactory.BuildSucceeded || got.Digest != "sha256:registry" {
		t.Fatalf("build = %q digest %q, want succeeded with the registry's digest", got.Status, got.Digest)
	}
	target := h.p.ImageTarget(provider.BuildKey{Hash: b.Hash, BaseVersion: b.BaseVersion})
	if want := h.p.PullRef(target, provider.ResolvedImage{Digest: "sha256:registry"}); got.ImageRef != want {
		t.Fatalf("image_ref = %q, want %q (PullRef of the registry's image)", got.ImageRef, want)
	}
}

// pendingAssert checks the model's `verifying`: status dispatched,
// verify_pending_since set, nothing published.
func pendingAssert(t *testing.T, h *harness, id string, since time.Time) {
	t.Helper()
	got := h.store.build(id)
	if got.Status != imagefactory.BuildDispatched || got.VerifyPendingSince == nil {
		t.Fatalf("build = %q pending=%v, want dispatched + verify_pending_since", got.Status, got.VerifyPendingSince)
	}
	if !got.VerifyPendingSince.Equal(since) {
		t.Fatalf("verify_pending_since = %v, want the first observation's %v (never re-stamped)", got.VerifyPendingSince, since)
	}
	if got.ImageRef != "" || h.store.transitions[id] != 0 {
		t.Fatalf("a pending verification published: ref=%q transitions=%d", got.ImageRef, h.store.transitions[id])
	}
}

// S3b criterion 3, push shape (github-runner's: push-only, 45m deadline):
// a registry outage during verify leaves the row dispatched with
// verify_pending_since set; a later reconciler tick succeeds once the
// registry is back.
func TestVerify_RegistryOutageDefersThenSucceedsOnLaterTick_Push(t *testing.T) {
	t.Parallel()
	for _, state := range []fake.RegistryState{fake.RegistryUnavailable5xx, fake.RegistryUnavailableAuth} {
		h := pushHarness(t, fortyFive)
		b := h.start(t, "s-outage")
		h.backend.Complete(b.ID, "sha256:late-ok")
		h.backend.SetRegistry(state)
		observedAt := h.clock.Now()
		if err := h.svc.OnCallback(context.Background(), b.ID, h.backend.Callback(b.ID, b.CallbackToken)); err != nil {
			t.Fatalf("OnCallback: %v", err)
		}
		pendingAssert(t, h, b.ID, observedAt)
		if got := h.store.build(b.ID); got.NextPollAt == nil || !got.NextPollAt.After(observedAt) {
			t.Fatalf("next_poll_at = %v: the retry must be scheduled", got.NextPollAt)
		}
		// A replayed callback while verifying is no new observation.
		if err := h.svc.OnCallback(context.Background(), b.ID, h.backend.Callback(b.ID, b.CallbackToken)); err != nil {
			t.Fatalf("replay: %v", err)
		}
		if h.store.verifyMarks != 1 {
			t.Fatalf("verify marks = %d, want 1", h.store.verifyMarks)
		}
		// Still down: ticks keep it pending (never "absent", never failed).
		for i := 0; i < 3; i++ {
			h.clock.Advance(buildsvc.DeadlineTick)
			if err := h.rec.Tick(context.Background()); err != nil {
				t.Fatalf("Tick: %v", err)
			}
			pendingAssert(t, h, b.ID, observedAt)
		}
		h.backend.SetRegistry(fake.RegistryOK)
		h.clock.Advance(buildsvc.DeadlineTick)
		if err := h.rec.Tick(context.Background()); err != nil {
			t.Fatalf("Tick: %v", err)
		}
		got := h.store.build(b.ID)
		if got.Status != imagefactory.BuildSucceeded || got.Digest != "sha256:late-ok" || got.ImageRef == "" || got.VerifyPendingSince != nil {
			t.Fatalf("after recovery: %+v", got)
		}
		if h.store.transitions[b.ID] != 1 || h.store.kfInserts != 0 || h.p.status.Load() != 0 {
			t.Fatalf("transitions=%d kf=%d Status calls=%d, want 1/0/0 (push-only: no Status)", h.store.transitions[b.ID], h.store.kfInserts, h.p.status.Load())
		}
	}
}

// Criterion 3, poll shape (codebuild-ecr's): the observation comes from
// Status, the retries from later ticks, which stop calling Status once
// the backend reported success.
func TestVerify_RegistryOutageDefersThenSucceedsOnLaterTick_Poll(t *testing.T) {
	t.Parallel()
	h := pollHarness(t, time.Hour)
	b := h.start(t, "s-outage-poll")
	h.backend.Complete(b.ID, "sha256:poll-ok")
	h.backend.SetRegistry(fake.RegistryUnavailable5xx)
	h.clock.Advance(time.Minute)
	observedAt := h.clock.Now()
	if err := h.rec.Tick(context.Background()); err != nil {
		t.Fatalf("Tick: %v", err)
	}
	pendingAssert(t, h, b.ID, observedAt)
	statusCalls := h.p.status.Load()
	for i := 0; i < 3; i++ {
		h.clock.Advance(time.Minute)
		if err := h.rec.Tick(context.Background()); err != nil {
			t.Fatalf("Tick: %v", err)
		}
		pendingAssert(t, h, b.ID, observedAt)
	}
	if h.p.status.Load() != statusCalls {
		t.Fatalf("Status called %d more times while verifying: a verifying row accepts no new observation", h.p.status.Load()-statusCalls)
	}
	h.backend.SetRegistry(fake.RegistryOK)
	h.clock.Advance(time.Minute)
	if err := h.rec.Tick(context.Background()); err != nil {
		t.Fatalf("Tick: %v", err)
	}
	if got := h.store.build(b.ID); got.Status != imagefactory.BuildSucceeded || got.Digest != "sha256:poll-ok" {
		t.Fatalf("after recovery: %q %q", got.Status, got.Digest)
	}
}

// Criterion 3, the bound: a registry that never comes back times the
// build out at the 45m deadline (Cancel once, failed/timeout, nothing
// published) — and not a tick before.
func TestVerify_RegistryNeverReturnsTimesOutAt45m(t *testing.T) {
	t.Parallel()
	h := pushHarness(t, fortyFive)
	start := h.clock.Now()
	b := h.start(t, "s-outage-forever")
	if b.DeadlineAt == nil || !b.DeadlineAt.Equal(start.Add(fortyFive)) {
		t.Fatalf("deadline_at = %v, want started + 45m", b.DeadlineAt)
	}
	h.backend.Complete(b.ID, "sha256:never-verified")
	h.backend.SetRegistry(fake.RegistryUnavailable5xx)
	if err := h.svc.OnCallback(context.Background(), b.ID, h.backend.Callback(b.ID, b.CallbackToken)); err != nil {
		t.Fatalf("OnCallback: %v", err)
	}
	for h.clock.Now().Add(buildsvc.DeadlineTick).Before(start.Add(fortyFive)) {
		h.clock.Advance(buildsvc.DeadlineTick)
		if err := h.rec.Tick(context.Background()); err != nil {
			t.Fatalf("Tick: %v", err)
		}
		pendingAssert(t, h, b.ID, start)
	}
	if h.p.cancel.Load() != 0 {
		t.Fatalf("canceled before the deadline")
	}
	h.clock.Advance(start.Add(fortyFive).Sub(h.clock.Now()))
	if err := h.rec.Tick(context.Background()); err != nil {
		t.Fatalf("Tick: %v", err)
	}
	got := h.store.build(b.ID)
	if got.Status != imagefactory.BuildFailed || got.FailureClass != string(provider.ClassTimeout) || got.ImageRef != "" {
		t.Fatalf("at 45m: %q/%q ref %q, want failed/timeout, nothing published", got.Status, got.FailureClass, got.ImageRef)
	}
	if h.p.cancel.Load() != 1 || h.store.kfInserts != 0 || h.explain.calls.Load() != 0 {
		t.Fatalf("cancels=%d kf=%d explainer=%d, want 1/0/0", h.p.cancel.Load(), h.store.kfInserts, h.explain.calls.Load())
	}
	if got.Explanation != buildsvc.ExplanationTimeout {
		t.Fatalf("explanation = %q", got.Explanation)
	}
}

// A failure callback arriving while verifying is not an observation the
// row accepts (the model's guarded Observe needs core = dispatched): no
// known_failure row, and the verification still decides.
func TestVerify_FailureObservationWhileVerifyingIsIgnored(t *testing.T) {
	t.Parallel()
	h := pushHarness(t, fortyFive)
	b := h.start(t, "s-contradict")
	h.backend.Complete(b.ID, "sha256:ok")
	h.backend.SetRegistry(fake.RegistryUnavailable5xx)
	if err := h.svc.OnCallback(context.Background(), b.ID, h.backend.Callback(b.ID, b.CallbackToken)); err != nil {
		t.Fatalf("OnCallback: %v", err)
	}
	// A stale snapshot (read before the verify mark) loses the SQL guard
	// too: TransitionBuildFailed is guarded on verify_pending_since IS NULL.
	if err := h.svc.Apply(context.Background(), h.store, b, provider.Observation{Phase: provider.PhaseFailed, Class: provider.ClassBuild, LogTail: "late"}); err != nil {
		t.Fatalf("Apply: %v", err)
	}
	if h.store.kfInserts != 0 || h.store.build(b.ID).Status != imagefactory.BuildDispatched {
		t.Fatalf("a verifying row accepted a failure observation")
	}
	h.backend.SetRegistry(fake.RegistryOK)
	h.clock.Advance(buildsvc.DeadlineTick)
	if err := h.rec.Tick(context.Background()); err != nil {
		t.Fatalf("Tick: %v", err)
	}
	if got := h.store.build(b.ID); got.Status != imagefactory.BuildSucceeded {
		t.Fatalf("status = %q", got.Status)
	}
}

// Cancel while verifying wins; a later registry recovery publishes
// nothing (CancelledNeverPublishes).
func TestVerify_CancelWhileVerifyingNeverPublishes(t *testing.T) {
	t.Parallel()
	h := pushHarness(t, fortyFive)
	b := h.start(t, "s-cancel-verifying")
	h.backend.Complete(b.ID, "sha256:ok")
	h.backend.SetRegistry(fake.RegistryUnavailable5xx)
	if err := h.svc.OnCallback(context.Background(), b.ID, h.backend.Callback(b.ID, b.CallbackToken)); err != nil {
		t.Fatalf("OnCallback: %v", err)
	}
	if err := h.svc.Cancel(context.Background(), h.store, b.ID); err != nil {
		t.Fatalf("Cancel: %v", err)
	}
	h.backend.SetRegistry(fake.RegistryOK)
	h.clock.Advance(buildsvc.DeadlineTick)
	if err := h.rec.Tick(context.Background()); err != nil {
		t.Fatalf("Tick: %v", err)
	}
	if got := h.store.build(b.ID); got.Status != imagefactory.BuildFailed || got.FailureClass != string(provider.ClassCancelled) || got.ImageRef != "" {
		t.Fatalf("build = %q/%q ref %q", got.Status, got.FailureClass, got.ImageRef)
	}
}
