// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package buildsvc_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/lenaxia/llmsafespaces/api/internal/imagefactory"
	"github.com/lenaxia/llmsafespaces/api/internal/imagefactory/buildsvc"
	"github.com/lenaxia/llmsafespaces/api/internal/imagefactory/provider"
	"github.com/lenaxia/llmsafespaces/api/internal/services/database"
)

func TestStart_PollProviderCommitsProviderColumns(t *testing.T) {
	t.Parallel()
	h := pollHarness(t, 45*time.Minute)
	cfg, err := h.svc.Start(context.Background(), startReq("s-poll"))
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	if cfg.Status != imagefactory.StatusBuilding || cfg.ID == "" {
		t.Fatalf("config = %+v, want committed + building", cfg)
	}
	b := h.store.committed[0]
	if b.Provider != "fake" || b.ProviderRef == "" || b.LogsURL == "" {
		t.Fatalf("provider columns not recorded: provider=%q ref=%q logs=%q", b.Provider, b.ProviderRef, b.LogsURL)
	}
	if b.CallbackToken != "" {
		t.Fatalf("a poll-only provider gets no callback token, got one")
	}
	if b.GHRunID != nil {
		t.Fatalf("a non-numeric ref must not be mirrored into gh_run_id, got %d", *b.GHRunID)
	}
	now := h.clock.Now()
	if b.NextPollAt == nil || !b.NextPollAt.Equal(now.Add(20*time.Second)) {
		t.Fatalf("next_poll_at = %v, want now+PollInterval", b.NextPollAt)
	}
	if b.DeadlineAt == nil || !b.DeadlineAt.Equal(now.Add(45*time.Minute)) {
		t.Fatalf("deadline_at = %v, want now+MaxBuildDuration", b.DeadlineAt)
	}
	req := h.p.reqs[0]
	if req.BuildID != b.ID || req.Callback != nil || !req.Deadline.Equal(*b.DeadlineAt) {
		t.Fatalf("dispatch request = %+v", req)
	}
	if !strings.Contains(req.Dockerfile, "ffmpeg") || req.BaseRef != testBase.Ref() {
		t.Fatalf("dispatch request lacks the rendered Dockerfile / base ref: %+v", req)
	}
	if req.Target != h.p.ImageTarget(provider.BuildKey{Hash: "s-poll", BaseVersion: testBase.Version}) {
		t.Fatalf("dispatch target = %v", req.Target)
	}
}

func TestStart_PushProviderGetsCallbackAndNoPollSchedule(t *testing.T) {
	t.Parallel()
	h := pushHarness(t, 0)
	b := h.start(t, "s-push")
	req := h.p.reqs[0]
	if req.Callback == nil || req.Callback.Token == "" || req.Callback.Token != b.CallbackToken {
		t.Fatalf("push provider must get the build's callback token: req=%+v build token=%q", req.Callback, b.CallbackToken)
	}
	if req.Callback.URL != "https://api.example.invalid/internal/image-factory" {
		t.Fatalf("callback URL must be the configured endpoint verbatim, got %q", req.Callback.URL)
	}
	if b.NextPollAt != nil || b.DeadlineAt != nil || !req.Deadline.IsZero() {
		t.Fatalf("push-only, no deadline: next_poll_at=%v deadline_at=%v req.Deadline=%v", b.NextPollAt, b.DeadlineAt, req.Deadline)
	}
}

// Story S3b (design §3.11): every build targets exactly the contract's
// platforms — the request carries no architectures at all, and a caller
// that mutated the exported RequiredPlatforms slice cannot narrow it.
func TestStart_AlwaysDispatchesRequiredPlatforms(t *testing.T) {
	// Not parallel: it mutates the package-level RequiredPlatforms slice.
	hs := []*harness{pollHarness(t, 0), pushHarness(t, time.Hour)}
	saved := slices.Clone(provider.RequiredPlatforms)
	provider.RequiredPlatforms[1] = "linux/amd64" // a caller "narrowing" the contract
	t.Cleanup(func() { copy(provider.RequiredPlatforms, saved) })
	want := []string{"linux/amd64", "linux/arm64"}
	for _, h := range hs {
		if _, err := h.svc.Start(context.Background(), startReq("s-arch")); err != nil {
			t.Fatalf("Start: %v", err)
		}
		if got := h.p.reqs[0].Architectures; !slices.Equal(got, want) {
			t.Fatalf("dispatch architectures = %v, want %v", got, want)
		}
		if got := h.store.committed[0].Architectures; !slices.Equal(got, want) {
			t.Fatalf("recorded architectures = %v, want %v", got, want)
		}
	}
}

func TestStart_StrictRetriesTransientWithSameBuildID(t *testing.T) {
	t.Parallel()
	h := pollHarness(t, 0)
	h.p.dispatchErrs = []error{
		provider.NewError(provider.ErrTransient, "fake", "Dispatch", errors.New("throttled")),
		provider.NewError(provider.ErrTransient, "fake", "Dispatch", errors.New("throttled")),
	}
	caps := h.p.Capabilities()
	if caps.Idempotency != provider.IdempotencyStrict {
		t.Fatalf("precondition: poll fake is Strict")
	}
	// The poll fake declares DispatchRetries 0; wrap it to declare 2.
	h.svc = buildsvc.New(buildsvc.Options{Provider: &retrying{counting: h.p, retries: 2}, Commits: h.store, Now: h.clock.Now})
	if _, err := h.svc.Start(context.Background(), startReq("s-retry")); err != nil {
		t.Fatalf("Start after 2 transient errors with DispatchRetries=2: %v", err)
	}
	if n := h.p.dispatch.Load(); n != 3 {
		t.Fatalf("Dispatch calls = %d, want 3", n)
	}
	for _, r := range h.p.reqs {
		if r.BuildID != h.p.reqs[0].BuildID {
			t.Fatalf("retry changed the BuildID: %q vs %q", r.BuildID, h.p.reqs[0].BuildID)
		}
	}
}

type retrying struct {
	*counting
	retries int
}

func (r *retrying) Capabilities() provider.Capabilities {
	c := r.counting.Capabilities()
	c.DispatchRetries = r.retries
	return c
}

func TestStart_OutcomeOnlyIsNotRetried(t *testing.T) {
	t.Parallel()
	h := pushHarness(t, 0)
	h.p.dispatchErrs = []error{provider.NewError(provider.ErrTransient, "fake", "Dispatch", errors.New("5xx"))}
	_, err := h.svc.Start(context.Background(), startReq("s-noretry"))
	if buildsvc.StageOf(err) != buildsvc.StageDispatch {
		t.Fatalf("err = %v, want StageDispatch", err)
	}
	if n := h.p.dispatch.Load(); n != 1 {
		t.Fatalf("Dispatch calls = %d, want 1 (OutcomeOnly)", n)
	}
	if len(h.store.committed) != 0 {
		t.Fatalf("a failed dispatch must commit nothing (dispatch-before-commit)")
	}
}

func TestStart_ConflictCancelsTheDispatchedBuild(t *testing.T) {
	t.Parallel()
	h := pollHarness(t, 0)
	h.store.conflictOnCommit = true
	_, err := h.svc.Start(context.Background(), startReq("s-conflict"))
	if buildsvc.StageOf(err) != buildsvc.StageConflict || !errors.Is(err, database.ErrConflict) {
		t.Fatalf("err = %v, want StageConflict wrapping database.ErrConflict", err)
	}
	if len(h.p.cancels) != 1 || h.p.cancels[0].BuildID != h.p.reqs[0].BuildID || h.p.cancels[0].Ref == "" {
		t.Fatalf("the dispatched build must be canceled by its handle: %+v", h.p.cancels)
	}
	if stops := h.backend.Stops(); len(stops) != 1 {
		t.Fatalf("backend stop requests = %v, want 1", stops)
	}
}

func TestStart_MaxContextBytesRejectsBeforeDispatch(t *testing.T) {
	t.Parallel()
	h := pollHarness(t, 0)
	h.svc = buildsvc.New(buildsvc.Options{Provider: &capped{counting: h.p, max: 10}, Commits: h.store})
	_, err := h.svc.Start(context.Background(), startReq("s-big"))
	if buildsvc.StageOf(err) != buildsvc.StageInvalid || !errors.Is(err, provider.ErrInvalidRequest) {
		t.Fatalf("err = %v, want StageInvalid / ErrInvalidRequest", err)
	}
	if h.p.dispatch.Load() != 0 {
		t.Fatalf("an oversized context must not be dispatched")
	}
}

type capped struct {
	*counting
	max int
}

func (c *capped) Capabilities() provider.Capabilities {
	caps := c.counting.Capabilities()
	caps.MaxContextBytes = c.max
	return caps
}

func TestStart_TokenAndCommitFailuresAreStaged(t *testing.T) {
	t.Parallel()
	h := pushHarness(t, 0)
	h.svc = buildsvc.New(buildsvc.Options{Provider: h.p, Commits: h.store,
		NewToken: func() (string, error) { return "", errors.New("entropy") }})
	if _, err := h.svc.Start(context.Background(), startReq("s-tok")); buildsvc.StageOf(err) != buildsvc.StageToken {
		t.Fatalf("err = %v, want StageToken", err)
	}
	h.svc = buildsvc.New(buildsvc.Options{Provider: h.p}) // no commit store
	if _, err := h.svc.Start(context.Background(), startReq("s-nocommit")); buildsvc.StageOf(err) != buildsvc.StageCommit {
		t.Fatalf("err = %v, want StageCommit", err)
	}
}

func TestStart_NumericRefMirrorsLegacyRunID(t *testing.T) {
	t.Parallel()
	h := pushHarness(t, 0)
	h.svc = buildsvc.New(buildsvc.Options{Provider: &numericRef{counting: h.p}, Commits: h.store})
	if _, err := h.svc.Start(context.Background(), startReq("s-num")); err != nil {
		t.Fatalf("Start: %v", err)
	}
	b := h.store.committed[0]
	if b.ProviderRef != "4242" || b.GHRunID == nil || *b.GHRunID != 4242 {
		t.Fatalf("ref=%q gh_run_id=%v, want 4242 mirrored", b.ProviderRef, b.GHRunID)
	}
}

type numericRef struct{ *counting }

func (n *numericRef) Dispatch(ctx context.Context, req provider.DispatchRequest) (provider.DispatchResult, error) {
	if _, err := n.counting.Dispatch(ctx, req); err != nil {
		return provider.DispatchResult{}, err
	}
	return provider.DispatchResult{Ref: "4242"}, nil
}
