// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package buildsvc_test

import (
	"context"
	"testing"
	"time"

	"github.com/lenaxia/llmsafespaces/api/internal/imagefactory"
	"github.com/lenaxia/llmsafespaces/api/internal/imagefactory/buildsvc"
	"github.com/lenaxia/llmsafespaces/api/internal/imagefactory/provider"
)

// Acceptance (design §8 S2): the reconciler is inert — no Status call —
// for a push-only provider with MaxBuildDuration = 0. The proof uses an
// in-flight row that WOULD be due (next_poll_at and deadline_at in the
// past), so "inert" is not just "nothing to do": the reconciler makes no
// Status call, no Cancel, and no store call at all, and Run returns
// immediately instead of ticking.
func TestReconciler_InertForPushOnlyWithoutDeadline(t *testing.T) {
	t.Parallel()
	h := pushHarness(t, 0)
	b := h.start(t, "s-inert")
	past := h.clock.Now().Add(-time.Hour)
	h.store.mu.Lock()
	h.store.builds[b.ID].NextPollAt = &past
	h.store.builds[b.ID].DeadlineAt = &past
	h.store.mu.Unlock()
	callsBefore := h.store.callCount()

	if h.rec.Active() {
		t.Fatalf("Active() = true for a push-only provider with MaxBuildDuration=0")
	}
	for i := 0; i < 5; i++ {
		h.clock.Advance(time.Hour)
		if err := h.rec.Tick(context.Background()); err != nil {
			t.Fatalf("Tick: %v", err)
		}
	}
	done := make(chan struct{})
	go func() { h.rec.Run(context.Background()); close(done) }() // a live ctx: only inertness returns
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatalf("Run did not return for an inert reconciler")
	}
	if n := h.p.status.Load(); n != 0 {
		t.Fatalf("Status calls = %d, want 0", n)
	}
	if n := h.p.cancel.Load(); n != 0 {
		t.Fatalf("Cancel calls = %d, want 0", n)
	}
	if n := h.store.callCount() - callsBefore; n != 0 {
		t.Fatalf("store calls = %d, want 0", n)
	}
	if h.store.build(b.ID).Status != imagefactory.BuildDispatched {
		t.Fatalf("an inert reconciler must not touch the row")
	}
}

// Contrast: the same push-only provider WITH a deadline is active, but
// still never polls — it only enforces the deadline (Cancel, timed_out).
func TestReconciler_PushWithDeadlineOnlyEnforcesDeadline(t *testing.T) {
	t.Parallel()
	h := pushHarness(t, 45*time.Minute)
	b := h.start(t, "s-pushdl")
	if !h.rec.Active() || h.rec.Interval() != buildsvc.DeadlineTick {
		t.Fatalf("Active=%v Interval=%v", h.rec.Active(), h.rec.Interval())
	}
	h.clock.Advance(44 * time.Minute)
	if err := h.rec.Tick(context.Background()); err != nil {
		t.Fatalf("Tick: %v", err)
	}
	if h.store.build(b.ID).Status != imagefactory.BuildDispatched || h.p.cancel.Load() != 0 {
		t.Fatalf("nothing is due before the deadline")
	}
	h.clock.Advance(2 * time.Minute)
	if err := h.rec.Tick(context.Background()); err != nil {
		t.Fatalf("Tick: %v", err)
	}
	got := h.store.build(b.ID)
	if got.Status != imagefactory.BuildFailed || got.FailureClass != "timeout" {
		t.Fatalf("build = %q/%q, want failed/timeout", got.Status, got.FailureClass)
	}
	if h.p.cancel.Load() != 1 || h.p.status.Load() != 0 {
		t.Fatalf("cancel=%d status=%d, want 1/0", h.p.cancel.Load(), h.p.status.Load())
	}
	if h.store.kfInserts != 0 {
		t.Fatalf("a timeout must not become a known failure")
	}
}

func TestReconciler_PollCompletesBuild(t *testing.T) {
	t.Parallel()
	h := pollHarness(t, 0)
	b := h.start(t, "s-pollok")
	if !h.rec.Active() || h.rec.Interval() != 20*time.Second {
		t.Fatalf("Active=%v Interval=%v", h.rec.Active(), h.rec.Interval())
	}
	// Not yet due: no Status call.
	if err := h.rec.Tick(context.Background()); err != nil {
		t.Fatal(err)
	}
	if h.p.status.Load() != 0 {
		t.Fatalf("polled before next_poll_at")
	}
	// Due, still running: one Status call, next poll rescheduled.
	h.clock.Advance(20 * time.Second)
	if err := h.rec.Tick(context.Background()); err != nil {
		t.Fatal(err)
	}
	got := h.store.build(b.ID)
	if h.p.status.Load() != 1 || got.Status != imagefactory.BuildDispatched || !got.NextPollAt.Equal(h.clock.Now().Add(20*time.Second)) {
		t.Fatalf("status calls=%d build=%q next=%v", h.p.status.Load(), got.Status, got.NextPollAt)
	}
	h.backend.Complete(b.ID, "sha256:polled")
	h.clock.Advance(20 * time.Second)
	if err := h.rec.Tick(context.Background()); err != nil {
		t.Fatal(err)
	}
	got = h.store.build(b.ID)
	if got.Status != imagefactory.BuildSucceeded || got.Digest != "sha256:polled" {
		t.Fatalf("build = %q digest %q, want succeeded", got.Status, got.Digest)
	}
	// Terminal rows are never polled again.
	h.clock.Advance(time.Hour)
	if err := h.rec.Tick(context.Background()); err != nil {
		t.Fatal(err)
	}
	if h.p.status.Load() != 2 {
		t.Fatalf("status calls = %d, want 2", h.p.status.Load())
	}
}

func TestReconciler_PollBuildFailureGoesToExplainer(t *testing.T) {
	t.Parallel()
	h := pollHarness(t, 0)
	b := h.start(t, "s-pollfail")
	h.backend.Fail(b.ID, provider.ClassBuild, "apt 404")
	h.clock.Advance(20 * time.Second)
	if err := h.rec.Tick(context.Background()); err != nil {
		t.Fatal(err)
	}
	got := h.store.build(b.ID)
	if got.Status != imagefactory.BuildFailed || got.FailureClass != "build" || h.store.kfInserts != 1 || h.explain.calls.Load() != 1 {
		t.Fatalf("build=%q/%q kf=%d explain=%d", got.Status, got.FailureClass, h.store.kfInserts, h.explain.calls.Load())
	}
}

func TestReconciler_BuildNotFoundThreeTimesIsInfra(t *testing.T) {
	t.Parallel()
	h := pollHarness(t, 0)
	b := h.start(t, "s-lost")
	h.store.mu.Lock()
	h.store.builds[b.ID].ProviderRef = "fake-run-unknown"
	h.store.mu.Unlock()
	for i := 1; i <= buildsvc.MaxStatusMisses; i++ {
		h.clock.Advance(20 * time.Second)
		if err := h.rec.Tick(context.Background()); err != nil {
			t.Fatal(err)
		}
		got := h.store.build(b.ID)
		if i < buildsvc.MaxStatusMisses && (got.Status != imagefactory.BuildDispatched || got.PollMisses != i) {
			t.Fatalf("miss %d: status=%q misses=%d", i, got.Status, got.PollMisses)
		}
	}
	got := h.store.build(b.ID)
	if got.Status != imagefactory.BuildFailed || got.FailureClass != "infra" || h.store.kfInserts != 0 {
		t.Fatalf("build = %q/%q kf=%d, want failed/infra, no known failure", got.Status, got.FailureClass, h.store.kfInserts)
	}
}

func TestReconciler_PollDeadlineCancelsThenTimesOut(t *testing.T) {
	t.Parallel()
	h := pollHarness(t, 10*time.Minute)
	b := h.start(t, "s-polldl")
	h.backend.Hang(b.ID)
	for i := 0; i < 40 && h.store.build(b.ID).Status == imagefactory.BuildDispatched; i++ {
		h.clock.Advance(20 * time.Second)
		if err := h.rec.Tick(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	got := h.store.build(b.ID)
	if got.Status != imagefactory.BuildFailed || got.FailureClass != "timeout" {
		t.Fatalf("build = %q/%q, want failed/timeout", got.Status, got.FailureClass)
	}
	if stops := h.backend.Stops(); len(stops) != 1 || stops[0] != b.ID {
		t.Fatalf("backend stops = %v, want exactly this build", stops)
	}
}

func TestReconciler_TransientStatusBacksOff(t *testing.T) {
	t.Parallel()
	h := pollHarness(t, 0)
	b := h.start(t, "s-transient")
	h.svc = buildsvc.New(buildsvc.Options{Provider: &flakyStatus{counting: h.p}, Builds: h.store, Now: h.clock.Now})
	rec := h.svc.NewReconciler(h.store)
	h.clock.Advance(20 * time.Second)
	if err := rec.Tick(context.Background()); err != nil {
		t.Fatal(err)
	}
	got := h.store.build(b.ID)
	want := h.clock.Now().Add(buildsvc.TransientBackoff * 20 * time.Second)
	if got.Status != imagefactory.BuildDispatched || got.NextPollAt == nil || !got.NextPollAt.Equal(want) {
		t.Fatalf("status=%q next=%v, want dispatched, next=%v", got.Status, got.NextPollAt, want)
	}
}

type flakyStatus struct{ *counting }

func (f *flakyStatus) Status(context.Context, provider.BuildHandle) (provider.Observation, error) {
	return provider.Observation{}, provider.Errorf(provider.ErrTransient, "fake", "Status", "throttled")
}

// Rows of a provider that is no longer active are left alone for
// 2 × max(MaxBuildDuration, 2h), then failed as infra.
func TestReconciler_ForeignProviderRowsFailAfterGrace(t *testing.T) {
	t.Parallel()
	h := pollHarness(t, 0)
	started := h.clock.Now()
	h.store.insert(imagefactory.Build{ID: "foreign-1", Hash: "s-foreign", BaseName: "bookworm", BaseVersion: "0.20.1",
		Status: imagefactory.BuildDispatched, Provider: "github-runner", StartedAt: started})
	h.clock.Advance(4*time.Hour - time.Minute)
	if err := h.rec.Tick(context.Background()); err != nil {
		t.Fatal(err)
	}
	if h.store.build("foreign-1").Status != imagefactory.BuildDispatched {
		t.Fatalf("a foreign row inside the grace period must be left alone")
	}
	h.clock.Advance(2 * time.Minute)
	if err := h.rec.Tick(context.Background()); err != nil {
		t.Fatal(err)
	}
	got := h.store.build("foreign-1")
	if got.Status != imagefactory.BuildFailed || got.FailureClass != "infra" || got.FailureReason != "provider changed while in flight" {
		t.Fatalf("foreign row = %q/%q/%q", got.Status, got.FailureClass, got.FailureReason)
	}
	if h.p.status.Load() != 0 || h.p.cancel.Load() != 0 {
		t.Fatalf("the active provider must never be asked about a foreign row")
	}
}

func TestReconciler_RunStopsOnContextCancel(t *testing.T) {
	t.Parallel()
	h := pollHarness(t, 0)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { h.rec.Run(ctx); close(done) }()
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatalf("Run did not stop on ctx cancel")
	}
}
