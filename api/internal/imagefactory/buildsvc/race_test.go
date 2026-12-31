// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package buildsvc_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/lenaxia/llmsafespaces/api/internal/imagefactory"
	"github.com/lenaxia/llmsafespaces/api/internal/imagefactory/buildsvc"
	"github.com/lenaxia/llmsafespaces/api/internal/imagefactory/provider"
)

// Acceptance (design §8 S2): a push and a poll observation racing on one
// build produce exactly one transition and one known_failure row. This is
// the TLA+ model's Deliver ∥ PollStatus interleaving (TerminalAbsorbing,
// PublishAtMostOnce; NEG_Unguarded is the counterexample this prevents).
//
// rendezvous forces the worst interleaving: both observers have read the
// row while it was still 'dispatched' and both reach the guarded
// transition before either commits. Without it the second observer would
// usually see a terminal row and short-circuit, which proves nothing.
type rendezvous struct {
	buildsvc.ReconcileStore
	// only scopes the wrapper to one build. The real claim query
	// (ClaimDueBuilds) claims ANY due row of the provider, so against a
	// shared Postgres a stale row left by another test (e.g. an
	// s-pgclaim-* row whose lease lapsed) would be reconciled in the same
	// tick and scored as a second win, a second Status call and a second
	// review flag. ClaimDueBuilds therefore drops every other build from
	// the claimed batch (the real query still runs and still contends),
	// and guarded calls for any other build pass through uncounted.
	only     string
	arrive   chan struct{}
	gate     chan struct{}
	once     sync.Once
	noWait   bool // counter only: no rendezvous, every guarded call counted
	mu       sync.Mutex
	arrivals int
	wins     int // guarded transitions that committed (returned nil)
	losses   int // guarded transitions that lost (ErrBuildNotOpen)
	others   int // guarded transitions that failed any other way
}

func newRendezvous(st buildsvc.ReconcileStore, buildID string) *rendezvous {
	return &rendezvous{ReconcileStore: st, only: buildID, arrive: make(chan struct{}, 2), gate: make(chan struct{})}
}

// newCounter wraps st to count guarded-transition wins and losses only,
// with no rendezvous. It counts EVERY guarded call, not just the first
// two arrivals: with many unforced observers the order in which calls
// reach the wrapper is not the order in which their transactions reach
// the row lock, so the one committed transition is often not among the
// first two arrivals (capping the count there scored 0 wins ~2% of runs
// under -race at low GOMAXPROCS). Because every call is counted, a
// success observation's follow-up write after a won
// MarkBuildVerifyPending would be counted too; use it only with
// failure observations, where each observer makes one guarded call.
func newCounter(st buildsvc.ReconcileStore, buildID string) *rendezvous {
	return &rendezvous{ReconcileStore: st, only: buildID, noWait: true}
}

// wait blocks until both observers have arrived (or 5s pass, which fails
// the "both observed" assertion rather than hanging). Only the first two
// arrivals — the two observers' contended guarded writes — take part and
// are counted; a later write by a winner (the verify gate's own
// transition after MarkBuildVerifyPending) passes through, as does any
// call for a build other than r.only. It reports whether this call is
// counted.
func (r *rendezvous) wait(id string) bool {
	if id != r.only {
		return false
	}
	if r.noWait {
		return true
	}
	r.mu.Lock()
	r.arrivals++
	n := r.arrivals
	r.mu.Unlock()
	if n > 2 {
		return false
	}
	r.arrive <- struct{}{}
	r.once.Do(func() {
		go func() {
			timeout := time.After(5 * time.Second)
			for i := 0; i < 2; i++ {
				select {
				case <-r.arrive:
				case <-timeout:
					close(r.gate)
					return
				}
			}
			close(r.gate)
		}()
	})
	<-r.gate
	return true
}

// ClaimDueBuilds runs the real claim and keeps only the build under
// test, so the reconciler never observes another test's row. A dropped
// row keeps the lease the real query gave it and is simply polled again
// later by whoever owns it.
func (r *rendezvous) ClaimDueBuilds(ctx context.Context, providerName string, now time.Time, lease time.Duration, limit int) ([]imagefactory.Build, error) {
	rows, err := r.ReconcileStore.ClaimDueBuilds(ctx, providerName, now, lease, limit)
	kept := rows[:0]
	for _, b := range rows {
		if b.ID == r.only {
			kept = append(kept, b)
		}
	}
	return kept, err
}

func (r *rendezvous) record(err error) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	switch {
	case err == nil:
		r.wins++
	case errors.Is(err, imagefactory.ErrBuildNotOpen):
		r.losses++
	default:
		r.others++
	}
	return err
}

// MarkBuildVerifyPending is where a success observation contends since
// story S3b (the model's Observe(succeeded) → verifying). Only its winner
// goes on to TransitionBuildSucceeded, which therefore passes through
// uncounted: counting both would score one observation twice.
func (r *rendezvous) MarkBuildVerifyPending(ctx context.Context, id string, at, next time.Time) error {
	contended := r.wait(id)
	err := r.ReconcileStore.MarkBuildVerifyPending(ctx, id, at, next)
	if contended {
		return r.record(err)
	}
	return err
}

func (r *rendezvous) TransitionBuildFailed(ctx context.Context, a, b string, kf imagefactory.KnownFailure) error {
	contended := r.wait(a)
	err := r.ReconcileStore.TransitionBuildFailed(ctx, a, b, kf)
	if contended {
		return r.record(err)
	}
	return err
}

func (r *rendezvous) TransitionBuildFailedClass(ctx context.Context, a, b, c, d, e string) error {
	contended := r.wait(a)
	err := r.ReconcileStore.TransitionBuildFailedClass(ctx, a, b, c, d, e)
	if contended {
		return r.record(err)
	}
	return err
}

func (r *rendezvous) counts() (wins, losses int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.wins, r.losses
}

func (r *rendezvous) otherErrors() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.others
}

// raceObservers runs the push callback and one reconciler tick
// concurrently on build b through rendezvous store rv, and asserts both
// observers really observed the open build.
func raceObservers(t *testing.T, h *harness, rv *rendezvous, b imagefactory.Build, req *http.Request) {
	t.Helper()
	svc := buildsvc.New(buildsvc.Options{Provider: h.p, Builds: rv, Explainer: h.explain, Reviewer: h.reviewer, Now: h.clock.Now})
	rec := svc.NewReconciler(rv)
	verify0, status0 := h.p.verify.Load(), h.p.status.Load()
	var wg sync.WaitGroup
	errs := make([]error, 2)
	start := make(chan struct{})
	wg.Add(2)
	go func() { defer wg.Done(); <-start; errs[0] = svc.OnCallback(context.Background(), b.ID, req) }()
	go func() { defer wg.Done(); <-start; errs[1] = rec.Tick(context.Background()) }()
	close(start)
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Fatalf("%s: observer %d: %v", b.Hash, i, err)
		}
	}
	if h.p.verify.Load()-verify0 != 1 || h.p.status.Load()-status0 != 1 {
		t.Fatalf("%s: both observers must have observed the open build: VerifyCallback=%d Status=%d",
			b.Hash, h.p.verify.Load()-verify0, h.p.status.Load()-status0)
	}
	if wins, losses := rv.counts(); wins != 1 || losses != 1 {
		t.Fatalf("%s: guarded transitions won=%d lost=%d, want exactly 1/1", b.Hash, wins, losses)
	}
}

// raceOnce dispatches one build through a dual (push + poll) provider,
// scripts the backend, and runs the push callback and a reconciler tick
// concurrently through a rendezvous store. callback, when non-nil,
// replaces the backend's own callback request (contradictory reports).
func raceOnce(t *testing.T, hash string, script func(h *harness, b imagefactory.Build), callback func(b imagefactory.Build) *http.Request) (*harness, imagefactory.Build) {
	t.Helper()
	h := dualHarness(t)
	b := h.start(t, hash)
	script(h, b)
	h.clock.Advance(20 * time.Second) // the poll is due
	req := h.backend.Callback(b.ID, b.CallbackToken)
	if callback != nil {
		req = callback(b)
	}
	raceObservers(t, h, newRendezvous(h.store, b.ID), b, req)
	return h, b
}

func TestRace_PushAndPollFailureOneTransitionOneKnownFailure(t *testing.T) {
	t.Parallel()
	for i := 0; i < 50; i++ {
		hash := fmt.Sprintf("s-race-fail-%d", i)
		h, b := raceOnce(t, hash, func(h *harness, b imagefactory.Build) {
			h.backend.Fail(b.ID, provider.ClassBuild, "E: Unable to locate package ffmpegx")
		}, nil)
		got := h.store.build(b.ID)
		if got.Status != imagefactory.BuildFailed || got.FailureClass != "build" {
			t.Fatalf("%s: build = %q/%q", hash, got.Status, got.FailureClass)
		}
		if n := h.store.transitions[b.ID]; n != 1 {
			t.Fatalf("%s: transitions = %d, want exactly 1", hash, n)
		}
		if h.store.kfInserts != 1 || len(h.store.knownFailures) != 1 {
			t.Fatalf("%s: known_failure writes = %d rows = %d, want exactly 1/1", hash, h.store.kfInserts, len(h.store.knownFailures))
		}
		if h.reviewer.count() != 1 {
			t.Fatalf("%s: review flags = %d, want 1 (only the winner flags)", hash, h.reviewer.count())
		}
	}
}

func TestRace_PushAndPollSuccessOneTransition(t *testing.T) {
	t.Parallel()
	for i := 0; i < 50; i++ {
		hash := fmt.Sprintf("s-race-ok-%d", i)
		h, b := raceOnce(t, hash, func(h *harness, b imagefactory.Build) {
			h.backend.Complete(b.ID, "sha256:race")
		}, nil)
		got := h.store.build(b.ID)
		if got.Status != imagefactory.BuildSucceeded || h.store.transitions[b.ID] != 1 || h.store.kfInserts != 0 {
			t.Fatalf("%s: status=%q transitions=%d kf=%d, want succeeded/1/0", hash, got.Status, h.store.transitions[b.ID], h.store.kfInserts)
		}
	}
}

// Contradictory observers: the push says succeeded while the poll says
// failed. Exactly one wins, and the row is self-consistent — never a
// published image with a known_failure row, or a failed build with an
// image_ref.
func TestRace_ContradictoryObservationsOneConsistentOutcome(t *testing.T) {
	t.Parallel()
	for i := 0; i < 50; i++ {
		hash := fmt.Sprintf("s-race-mixed-%d", i)
		h, b := raceOnce(t, hash, func(h *harness, b imagefactory.Build) {
			h.backend.Fail(b.ID, provider.ClassBuild, "poll says failed")
		}, func(b imagefactory.Build) *http.Request {
			return fakeCallback(t, b, provider.PhaseSucceeded, "sha256:push-says-ok")
		})
		got := h.store.build(b.ID)
		if h.store.transitions[b.ID] != 1 {
			t.Fatalf("%s: transitions = %d, want 1", hash, h.store.transitions[b.ID])
		}
		switch got.Status {
		case imagefactory.BuildSucceeded:
			if h.store.kfInserts != 0 || got.ImageRef == "" {
				t.Fatalf("%s: succeeded with kf=%d ref=%q", hash, h.store.kfInserts, got.ImageRef)
			}
		case imagefactory.BuildFailed:
			// The poll's class-'build' failure won (one known_failure
			// row), or the push's success won the verify mark and the
			// gate found no image in the registry (failed/infra, no
			// known_failure row: the backend never pushed one).
			wantKF := map[string]int{"build": 1, "infra": 0}
			if n, ok := wantKF[got.FailureClass]; !ok || h.store.kfInserts != n || got.ImageRef != "" {
				t.Fatalf("%s: failed/%s with kf=%d ref=%q", hash, got.FailureClass, h.store.kfInserts, got.ImageRef)
			}
		default:
			t.Fatalf("%s: status %q", hash, got.Status)
		}
	}
}

// fakeCallback builds the fake backend's wire-format callback by hand.
func fakeCallback(t *testing.T, b imagefactory.Build, phase provider.Phase, digest string) *http.Request {
	t.Helper()
	raw, err := json.Marshal(map[string]any{"buildId": b.ID, "status": phase, "digest": digest})
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequest(http.MethodPost, "https://api.fake.invalid/internal/image-factory/builds/"+b.ID+"/callback", bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+b.CallbackToken)
	return req
}

// Unforced: many concurrent observers (several callbacks, several
// replicas' ticks) on one build, no rendezvous — run under -race.
func TestRace_ManyObserversUnforced(t *testing.T) {
	t.Parallel()
	h := dualHarness(t)
	b := h.start(t, "s-race-many")
	h.backend.Fail(b.ID, provider.ClassBuild, "boom")
	h.clock.Advance(20 * time.Second)
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(2)
		go func() {
			defer wg.Done()
			_ = h.svc.OnCallback(context.Background(), b.ID, h.backend.Callback(b.ID, b.CallbackToken))
		}()
		go func() {
			defer wg.Done()
			_ = h.rec.Tick(context.Background())
		}()
	}
	wg.Wait()
	if h.store.transitions[b.ID] != 1 || h.store.kfInserts != 1 || h.reviewer.count() != 1 {
		t.Fatalf("transitions=%d kf=%d flags=%d, want 1/1/1", h.store.transitions[b.ID], h.store.kfInserts, h.reviewer.count())
	}
}
