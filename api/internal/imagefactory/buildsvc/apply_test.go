// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package buildsvc_test

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"testing"

	"github.com/lenaxia/llmsafespaces/api/internal/imagefactory"
	"github.com/lenaxia/llmsafespaces/api/internal/imagefactory/buildsvc"
	"github.com/lenaxia/llmsafespaces/api/internal/imagefactory/provider"
	"github.com/lenaxia/llmsafespaces/api/internal/services/database"
)

func TestOnCallback_SuccessPublishesPullRef(t *testing.T) {
	t.Parallel()
	h := pushHarness(t, 0)
	b := h.start(t, "s-ok")
	h.backend.Complete(b.ID, "sha256:abc")
	if err := h.svc.OnCallback(context.Background(), b.ID, h.backend.Callback(b.ID, b.CallbackToken)); err != nil {
		t.Fatalf("OnCallback: %v", err)
	}
	got := h.store.build(b.ID)
	target := h.p.ImageTarget(provider.BuildKey{Hash: b.Hash, BaseVersion: b.BaseVersion})
	want := h.p.PullRef(target, provider.ResolvedImage{Digest: "sha256:abc"})
	if got.Status != imagefactory.BuildSucceeded || got.ImageRef != want || got.Digest != "sha256:abc" {
		t.Fatalf("build = status %q ref %q digest %q, want succeeded %q", got.Status, got.ImageRef, got.Digest, want)
	}
	if h.store.configs[got.ConfigID].Status != imagefactory.StatusReady {
		t.Fatalf("config not ready")
	}
}

func TestOnCallback_BuildFailureRecordsKnownFailureAndFlags(t *testing.T) {
	t.Parallel()
	h := pushHarness(t, 0)
	b := h.start(t, "s-fail")
	h.backend.Fail(b.ID, provider.ClassBuild, "E: Unable to locate package ffmpegx")
	if err := h.svc.OnCallback(context.Background(), b.ID, h.backend.Callback(b.ID, b.CallbackToken)); err != nil {
		t.Fatalf("OnCallback: %v", err)
	}
	got := h.store.build(b.ID)
	if got.Status != imagefactory.BuildFailed || got.FailureClass != "build" {
		t.Fatalf("build = %q/%q, want failed/build", got.Status, got.FailureClass)
	}
	kf, ok := h.store.knownFailures[b.Hash+"|"+b.BaseName]
	if !ok || kf.Explanation != "explained: E: Unable to locate package ffmpegx" || !kf.Retriable {
		t.Fatalf("known failure = %+v (present %v)", kf, ok)
	}
	if h.reviewer.count() != 1 {
		t.Fatalf("attributed extension must be flagged once, got %d", h.reviewer.count())
	}
}

func TestOnCallback_ReplayAfterTerminalIsIdempotent(t *testing.T) {
	t.Parallel()
	h := pushHarness(t, 0)
	b := h.start(t, "s-replay")
	h.backend.Fail(b.ID, provider.ClassBuild, "boom")
	for i := 0; i < 3; i++ {
		if err := h.svc.OnCallback(context.Background(), b.ID, h.backend.Callback(b.ID, b.CallbackToken)); err != nil {
			t.Fatalf("OnCallback #%d: %v", i, err)
		}
	}
	if h.store.transitions[b.ID] != 1 || h.store.kfInserts != 1 || h.reviewer.count() != 1 {
		t.Fatalf("transitions=%d kfInserts=%d flags=%d, want 1/1/1", h.store.transitions[b.ID], h.store.kfInserts, h.reviewer.count())
	}
	if n := h.p.verify.Load(); n != 1 {
		t.Fatalf("a terminal row must short-circuit before VerifyCallback; calls = %d", n)
	}
}

func TestOnCallback_ErrorsAreStaged(t *testing.T) {
	t.Parallel()
	h := pushHarness(t, 0)
	b := h.start(t, "s-err")
	h.backend.Complete(b.ID, "sha256:abc")

	err := h.svc.OnCallback(context.Background(), "ghost", h.backend.Callback(b.ID, b.CallbackToken))
	if buildsvc.StageOf(err) != buildsvc.StageLoad || !errors.Is(err, database.ErrNotFound) {
		t.Fatalf("unknown build: err = %v", err)
	}
	err = h.svc.OnCallback(context.Background(), b.ID, h.backend.Callback(b.ID, "wrong-token"))
	if buildsvc.StageOf(err) != buildsvc.StageCallback || !errors.Is(err, provider.ErrCallbackRejected) {
		t.Fatalf("wrong token: err = %v", err)
	}
	bad, _ := http.NewRequest(http.MethodPost, "https://x.invalid/cb", bytes.NewReader([]byte("{not json")))
	bad.Header.Set("Authorization", "Bearer "+b.CallbackToken)
	err = h.svc.OnCallback(context.Background(), b.ID, bad)
	if buildsvc.StageOf(err) != buildsvc.StageCallback || !errors.Is(err, provider.ErrInvalidRequest) {
		t.Fatalf("bad body: err = %v", err)
	}
	if h.store.build(b.ID).Status != imagefactory.BuildDispatched {
		t.Fatalf("a rejected callback must not transition the build")
	}
}

func TestOnCallback_PollOnlyProviderIsUnsupported(t *testing.T) {
	t.Parallel()
	h := pollHarness(t, 0)
	b := h.start(t, "s-pollcb")
	req, _ := http.NewRequest(http.MethodPost, "https://x.invalid/cb", bytes.NewReader([]byte("{}")))
	err := h.svc.OnCallback(context.Background(), b.ID, req)
	if buildsvc.StageOf(err) != buildsvc.StageUnsupported {
		t.Fatalf("err = %v, want StageUnsupported", err)
	}
	if h.p.verify.Load() != 0 {
		t.Fatalf("VerifyCallback must not be called on a poll-only provider")
	}
}

func TestApply_NonBuildClassesWriteNoKnownFailure(t *testing.T) {
	t.Parallel()
	cases := []struct {
		obs   provider.Observation
		class string
		expl  string
	}{
		{provider.Observation{Phase: provider.PhaseFailed, Class: provider.ClassInfra, LogTail: "runner lost"}, "infra", buildsvc.ExplanationInfra},
		{provider.Observation{Phase: provider.PhaseFailed}, "infra", buildsvc.ExplanationInfra}, // unclassified → infra
		{provider.Observation{Phase: provider.PhaseCancelled}, "canceled", buildsvc.ExplanationCanceled},
		{provider.Observation{Phase: provider.PhaseTimedOut}, "timeout", buildsvc.ExplanationTimeout},
	}
	for _, tc := range cases {
		h := pollHarness(t, 0)
		b := h.start(t, "s-class-"+tc.class)
		if err := h.svc.Apply(context.Background(), h.store, b, tc.obs); err != nil {
			t.Fatalf("%v: Apply: %v", tc.obs, err)
		}
		got := h.store.build(b.ID)
		if got.Status != imagefactory.BuildFailed || got.FailureClass != tc.class || got.Explanation != tc.expl {
			t.Fatalf("%v: build = %q/%q/%q", tc.obs, got.Status, got.FailureClass, got.Explanation)
		}
		if h.store.kfInserts != 0 || h.explain.calls.Load() != 0 || h.reviewer.count() != 0 {
			t.Fatalf("%v: non-build failure reached the known-failure table / LLM / review flag", tc.obs)
		}
	}
}

func TestApply_NonTerminalObservationIsIgnored(t *testing.T) {
	t.Parallel()
	h := pollHarness(t, 0)
	b := h.start(t, "s-running")
	for _, ph := range []provider.Phase{provider.PhaseQueued, provider.PhaseRunning, provider.PhaseUnknown} {
		if err := h.svc.Apply(context.Background(), h.store, b, provider.Observation{Phase: ph}); err != nil {
			t.Fatalf("Apply(%s): %v", ph, err)
		}
	}
	if h.store.transitions[b.ID] != 0 || h.store.build(b.ID).Status != imagefactory.BuildDispatched {
		t.Fatalf("a non-terminal observation must not transition")
	}
}

// A store without TransitionBuildFailedClass cannot silently record an
// infra failure as a known failure: Apply refuses.
func TestApply_ClassedFailureNeedsClassedStore(t *testing.T) {
	t.Parallel()
	h := pollHarness(t, 0)
	b := h.start(t, "s-noclass")
	err := h.svc.Apply(context.Background(), transitionsOnly{h.store}, b, provider.Observation{Phase: provider.PhaseFailed, Class: provider.ClassInfra})
	if buildsvc.StageOf(err) != buildsvc.StageFailed {
		t.Fatalf("err = %v, want StageFailed", err)
	}
	if h.store.kfInserts != 0 {
		t.Fatalf("an infra failure must never become a known failure")
	}
}

type transitionsOnly struct{ s *memStore }

func (t transitionsOnly) GetBuild(ctx context.Context, id string) (imagefactory.Build, error) {
	return t.s.GetBuild(ctx, id)
}
func (t transitionsOnly) TransitionBuildSucceeded(ctx context.Context, a, b, c, d string) error {
	return t.s.TransitionBuildSucceeded(ctx, a, b, c, d)
}
func (t transitionsOnly) TransitionBuildFailed(ctx context.Context, a, b string, kf imagefactory.KnownFailure) error {
	return t.s.TransitionBuildFailed(ctx, a, b, kf)
}

func TestApply_StoreErrorIsStaged(t *testing.T) {
	t.Parallel()
	h := pollHarness(t, 0)
	b := h.start(t, "s-storeerr")
	st := failingStore{memStore: h.store, err: errors.New("connection lost")}
	if err := h.svc.Apply(context.Background(), st, b, provider.Observation{Phase: provider.PhaseSucceeded, Digest: "sha256:x"}); buildsvc.StageOf(err) != buildsvc.StageSucceeded {
		t.Fatalf("success store error: %v", err)
	}
	if err := h.svc.Apply(context.Background(), st, b, provider.Observation{Phase: provider.PhaseFailed, Class: provider.ClassBuild}); buildsvc.StageOf(err) != buildsvc.StageFailed {
		t.Fatalf("failure store error: %v", err)
	}
}

type failingStore struct {
	*memStore
	err error
}

func (f failingStore) TransitionBuildSucceeded(context.Context, string, string, string, string) error {
	return f.err
}
func (f failingStore) TransitionBuildFailed(context.Context, string, string, imagefactory.KnownFailure) error {
	return f.err
}

// Handle is rebuilt from persisted columns only (API restart mid-build).
func TestHandle_FromPersistedColumns(t *testing.T) {
	t.Parallel()
	h := pollHarness(t, 0)
	b := h.start(t, "s-handle")
	hd := h.svc.Handle(h.store.build(b.ID))
	if hd.BuildID != b.ID || string(hd.Ref) != b.ProviderRef || hd.Key.Hash != b.Hash || hd.Key.BaseVersion != b.BaseVersion {
		t.Fatalf("handle = %+v from row %+v", hd, b)
	}
	if hd.Target != h.p.ImageTarget(hd.Key) {
		t.Fatalf("handle target = %v", hd.Target)
	}
}

// Cancel: guarded transition first, then the provider; a backend success
// arriving after Cancel returned is never published (model trace
// CancelThenLateSuccess).
func TestCancel_ThenLateSuccessIsNotPublished(t *testing.T) {
	t.Parallel()
	h := pollHarness(t, 0)
	b := h.start(t, "s-cancel")
	if err := h.svc.Cancel(context.Background(), h.store, b.ID); err != nil {
		t.Fatalf("Cancel: %v", err)
	}
	got := h.store.build(b.ID)
	if got.Status != imagefactory.BuildFailed || got.FailureClass != "canceled" || h.p.cancel.Load() != 1 {
		t.Fatalf("build = %q/%q, provider cancels = %d", got.Status, got.FailureClass, h.p.cancel.Load())
	}
	h.backend.Complete(b.ID, "sha256:late")
	if err := h.svc.Apply(context.Background(), h.store, got, provider.Observation{Phase: provider.PhaseSucceeded, Digest: "sha256:late"}); err != nil {
		t.Fatal(err)
	}
	// Even a stale snapshot (the row as read before Cancel) loses the guard.
	if err := h.svc.Apply(context.Background(), h.store, b, provider.Observation{Phase: provider.PhaseSucceeded, Digest: "sha256:late"}); err != nil {
		t.Fatal(err)
	}
	if got := h.store.build(b.ID); got.ImageRef != "" || got.Status != imagefactory.BuildFailed || h.store.transitions[b.ID] != 1 {
		t.Fatalf("a canceled build was published: %+v", got)
	}
	if err := h.svc.Cancel(context.Background(), h.store, b.ID); err != nil || h.p.cancel.Load() != 1 {
		t.Fatalf("cancel of a terminal build must be a no-op: err=%v provider cancels=%d", err, h.p.cancel.Load())
	}
}
