// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package buildsvc_test

import (
	"context"
	"fmt"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lenaxia/llmsafespaces/api/internal/imagefactory"
	"github.com/lenaxia/llmsafespaces/api/internal/imagefactory/buildsvc"
	"github.com/lenaxia/llmsafespaces/api/internal/imagefactory/provider"
	"github.com/lenaxia/llmsafespaces/api/internal/imagefactory/provider/fake"
)

const backendToken = "fake-backend-credential-0123456789"

// clock is a settable test clock.
type clock struct {
	mu  sync.Mutex
	now time.Time
}

func newClock() *clock { return &clock{now: time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)} }

func (c *clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *clock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

// openFake opens a fake provider of the given shape on backend b.
func openFake(t *testing.T, b *fake.Backend, c *clock, completion string, maxBuild time.Duration) *fake.Provider {
	t.Helper()
	cfg := fake.Config{
		Repository:       "registry.fake.invalid/ws",
		Completion:       completion,
		MaxBuildDuration: maxBuild,
		Token:            backendToken,
	}
	if completion == fake.CompletionPush {
		cfg.Idempotency = fake.IdempotencyOutcomeOnly
	}
	p, err := fake.Open(cfg, b, c.Now)
	if err != nil {
		t.Fatalf("fake.Open: %v", err)
	}
	return p
}

// dual is a provider whose backend reports completion through BOTH
// channels: the poll-shaped fake serves Dispatch/Status/Cancel/registry,
// and a push-shaped fake over the SAME backend authenticates the
// callback. It is the worst case for the guarded transition: one build,
// two independent observers.
type dual struct {
	*fake.Provider
	push *fake.Provider
}

func (d *dual) Capabilities() provider.Capabilities {
	c := d.Provider.Capabilities()
	c.Completion |= provider.CompletionPush
	return c
}

func (d *dual) VerifyCallback(ctx context.Context, h provider.BuildHandle, r *http.Request) (provider.Observation, error) {
	return d.push.VerifyCallback(ctx, h, r)
}

// counting wraps a provider and counts the calls the core makes.
type counting struct {
	provider.ImageFactoryProvider
	status, cancel, dispatch, verify atomic.Int64
	// dispatchErrs, when non-empty, are returned by successive Dispatch
	// calls before delegating.
	mu           sync.Mutex
	dispatchErrs []error
	reqs         []provider.DispatchRequest
	cancels      []provider.BuildHandle
}

func (c *counting) Dispatch(ctx context.Context, req provider.DispatchRequest) (provider.DispatchResult, error) {
	c.dispatch.Add(1)
	c.mu.Lock()
	c.reqs = append(c.reqs, req)
	if len(c.dispatchErrs) > 0 {
		err := c.dispatchErrs[0]
		c.dispatchErrs = c.dispatchErrs[1:]
		c.mu.Unlock()
		return provider.DispatchResult{}, err
	}
	c.mu.Unlock()
	return c.ImageFactoryProvider.Dispatch(ctx, req)
}

func (c *counting) Status(ctx context.Context, h provider.BuildHandle) (provider.Observation, error) {
	c.status.Add(1)
	return c.ImageFactoryProvider.Status(ctx, h)
}

func (c *counting) Cancel(ctx context.Context, h provider.BuildHandle) error {
	c.cancel.Add(1)
	c.mu.Lock()
	c.cancels = append(c.cancels, h)
	c.mu.Unlock()
	return c.ImageFactoryProvider.Cancel(ctx, h)
}

func (c *counting) VerifyCallback(ctx context.Context, h provider.BuildHandle, r *http.Request) (provider.Observation, error) {
	c.verify.Add(1)
	return c.ImageFactoryProvider.VerifyCallback(ctx, h, r)
}

// explainer is a scripted LLM seam that counts calls.
type explainer struct {
	calls      atomic.Int64
	attributed string
}

func (e *explainer) Explain(_ context.Context, logTail string, _ imagefactory.ResolvedValues) (string, string, error) {
	e.calls.Add(1)
	return "explained: " + logTail, e.attributed, nil
}

// reviewer counts review flags.
type reviewer struct {
	mu    sync.Mutex
	flags []string
}

func (r *reviewer) SetExtensionReviewRequested(_ context.Context, id string, _ bool) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.flags = append(r.flags, id)
	return nil
}

func (r *reviewer) count() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.flags)
}

// harness is one wired core.
type harness struct {
	clock    *clock
	backend  *fake.Backend
	p        *counting
	store    *memStore
	svc      *buildsvc.Service
	rec      *buildsvc.Reconciler
	explain  *explainer
	reviewer *reviewer
}

func newHarness(t *testing.T, p provider.ImageFactoryProvider, c *clock, b *fake.Backend) *harness {
	t.Helper()
	h := &harness{clock: c, backend: b, p: &counting{ImageFactoryProvider: p}, store: newMemStore(),
		explain: &explainer{attributed: "ffmpeg"}, reviewer: &reviewer{}}
	seq := 0
	h.svc = buildsvc.New(buildsvc.Options{
		Provider: h.p, Builds: h.store, Commits: h.store,
		Explainer: h.explain, Reviewer: h.reviewer,
		CallbackURL: "https://api.example.invalid/internal/image-factory",
		Now:         c.Now,
		NewID: func() string {
			seq++
			return fmt.Sprintf("00000000-0000-4000-8000-%012d", seq)
		},
	})
	h.rec = h.svc.NewReconciler(h.store)
	return h
}

func pollHarness(t *testing.T, maxBuild time.Duration) *harness {
	c, b := newClock(), fake.NewBackend(backendToken)
	return newHarness(t, openFake(t, b, c, fake.CompletionPoll, maxBuild), c, b)
}

func pushHarness(t *testing.T, maxBuild time.Duration) *harness {
	c, b := newClock(), fake.NewBackend(backendToken)
	return newHarness(t, openFake(t, b, c, fake.CompletionPush, maxBuild), c, b)
}

func dualHarness(t *testing.T) *harness {
	c, b := newClock(), fake.NewBackend(backendToken)
	d := &dual{Provider: openFake(t, b, c, fake.CompletionPoll, 0), push: openFake(t, b, c, fake.CompletionPush, 0)}
	return newHarness(t, d, c, b)
}

var testBase = imagefactory.Base{Name: "bookworm", Version: "0.20.1", Image: "ghcr.io/acme/base", Tag: "0.20.1", IsDefault: true}

func startReq(hash string) buildsvc.StartRequest {
	owner := "user-1"
	return buildsvc.StartRequest{
		Config: imagefactory.Config{
			Hash: hash, Name: "cfg-" + hash, Selection: imagefactory.Selection{"ffmpeg"},
			ResolvedValues: imagefactory.ResolvedValues{"ffmpeg": {Type: imagefactory.ExtensionTypeApt, Value: "ffmpeg"}},
			BaseName:       testBase.Name, BaseVersion: testBase.Version,
			Scope: imagefactory.ScopeMember, OwnerID: &owner,
		},
		Base:          testBase,
		Architectures: []string{"linux/amd64", "linux/arm64"},
	}
}

// start runs Start and returns the committed build row.
func (h *harness) start(t *testing.T, hash string) imagefactory.Build {
	t.Helper()
	if _, err := h.svc.Start(context.Background(), startReq(hash)); err != nil {
		t.Fatalf("Start: %v", err)
	}
	return h.store.committed[len(h.store.committed)-1]
}
