// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build integration

package buildsvc_test

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/lenaxia/llmsafespaces/api/internal/imagefactory"
	"github.com/lenaxia/llmsafespaces/api/internal/imagefactory/buildsvc"
	"github.com/lenaxia/llmsafespaces/api/internal/imagefactory/provider"
	"github.com/lenaxia/llmsafespaces/api/internal/imagefactory/provider/fake"
	"github.com/lenaxia/llmsafespaces/api/internal/services/database"
	"github.com/lenaxia/llmsafespaces/api/internal/testharness"
)

// The acceptance race against REAL PostgreSQL (migration 000071, the
// guarded UPDATEs in services/database/imagefactory.go): a push and a
// poll observation racing on one build produce exactly one transition
// and one known_failure row. The rendezvous holds both observers until
// each has read the row as 'dispatched', so their two transactions
// really contend for the row lock: the loser's UPDATE blocks, then
// re-evaluates its WHERE status = 'dispatched' against the committed
// winner, matches nothing, and rolls back without touching the config
// or the known-failure table.

type pgWorld struct {
	th    *testharness.Harness
	db    *database.Service
	h     *harness
	owner string
}

func newPGWorld(t *testing.T) *pgWorld {
	t.Helper()
	th := testharness.New(t)
	db := &database.Service{DB: th.SQLDB()}
	// Real wall clock (microsecond precision, like timestamptz): the
	// claim query compares the core's clock against stored columns.
	c := &clock{now: time.Now().UTC().Truncate(time.Microsecond)}
	b := fake.NewBackend(backendToken)
	d := &dual{Provider: openFake(t, b, c, fake.CompletionPoll, 0), push: openFake(t, b, c, fake.CompletionPush, 0)}
	h := &harness{clock: c, backend: b, p: &counting{ImageFactoryProvider: d}, explain: &explainer{attributed: "ffmpeg"}, reviewer: &reviewer{}}
	h.svc = buildsvc.New(buildsvc.Options{Provider: h.p, Builds: db, Commits: db, Explainer: h.explain, Reviewer: h.reviewer, Now: c.Now})
	h.rec = h.svc.NewReconciler(db)
	return &pgWorld{th: th, db: db, h: h, owner: buildsvc.NewUUID()}
}

func (w *pgWorld) start(t *testing.T, hash string) imagefactory.Build {
	t.Helper()
	r := startReq(hash)
	r.Config.OwnerID = &w.owner
	if _, err := w.h.svc.Start(context.Background(), r); err != nil {
		t.Fatalf("Start: %v", err)
	}
	var id string
	if err := w.db.DB.QueryRowContext(context.Background(),
		`SELECT id FROM image_factory_builds WHERE hash = $1`, hash).Scan(&id); err != nil {
		t.Fatalf("find build: %v", err)
	}
	b, err := w.db.GetBuild(context.Background(), id)
	if err != nil {
		t.Fatalf("GetBuild: %v", err)
	}
	return b
}

func (w *pgWorld) knownFailureRows(t *testing.T, b imagefactory.Build) int {
	t.Helper()
	var n int
	if err := w.db.DB.QueryRowContext(context.Background(),
		`SELECT count(*) FROM image_factory_known_failures WHERE selection_hash = $1 AND base_name = $2`,
		b.Hash, b.BaseName).Scan(&n); err != nil {
		t.Fatalf("count known failures: %v", err)
	}
	return n
}

func uniqueHash(prefix string) string { return fmt.Sprintf("%s-%s", prefix, buildsvc.NewUUID()[:8]) }

func TestIntegration_Race_PushAndPollOneTransitionOneKnownFailure(t *testing.T) {
	w := newPGWorld(t)
	for i := 0; i < 10; i++ {
		hash := uniqueHash("s-pgrace")
		b := w.start(t, hash)
		if b.Provider != "fake" || b.ProviderRef == "" || b.NextPollAt == nil {
			t.Fatalf("provider columns not persisted: %+v", b)
		}
		w.h.backend.Fail(b.ID, provider.ClassBuild, "E: Unable to locate package ffmpegx")
		w.h.clock.Advance(20 * time.Second) // the poll is due
		flags0 := w.h.reviewer.count()
		raceObservers(t, w.h, newRendezvous(w.db), b, w.h.backend.Callback(b.ID, b.CallbackToken))

		got, err := w.db.GetBuild(context.Background(), b.ID)
		if err != nil {
			t.Fatal(err)
		}
		if got.Status != imagefactory.BuildFailed || got.FailureClass != "build" || got.NextPollAt != nil {
			t.Fatalf("%s: build = %q/%q next=%v", hash, got.Status, got.FailureClass, got.NextPollAt)
		}
		if n := w.knownFailureRows(t, b); n != 1 {
			t.Fatalf("%s: known_failure rows = %d, want 1", hash, n)
		}
		kf, err := w.db.GetKnownFailure(context.Background(), b.Hash, b.BaseName)
		if err != nil || kf.Explanation != got.Explanation {
			t.Fatalf("%s: known failure %+v (%v) must be the winner's (build explanation %q)", hash, kf, err, got.Explanation)
		}
		cfg, err := w.db.GetConfig(context.Background(), got.ConfigID)
		if err != nil || cfg.Status != imagefactory.StatusRejected {
			t.Fatalf("%s: config = %+v (%v), want rejected", hash, cfg, err)
		}
		if w.h.reviewer.count()-flags0 != 1 {
			t.Fatalf("%s: review flags = %d, want 1", hash, w.h.reviewer.count()-flags0)
		}
	}
}

func TestIntegration_Race_ContradictoryObservations(t *testing.T) {
	w := newPGWorld(t)
	for i := 0; i < 10; i++ {
		hash := uniqueHash("s-pgmixed")
		b := w.start(t, hash)
		w.h.backend.Fail(b.ID, provider.ClassBuild, "poll says failed")
		w.h.clock.Advance(20 * time.Second)
		raceObservers(t, w.h, newRendezvous(w.db), b, fakeCallback(t, b, provider.PhaseSucceeded, "sha256:push-says-ok"))
		got, err := w.db.GetBuild(context.Background(), b.ID)
		if err != nil {
			t.Fatal(err)
		}
		kfRows := w.knownFailureRows(t, b)
		switch got.Status {
		case imagefactory.BuildSucceeded:
			if kfRows != 0 || got.ImageRef == "" || got.FailureClass != "" {
				t.Fatalf("%s: succeeded with kf=%d ref=%q class=%q", hash, kfRows, got.ImageRef, got.FailureClass)
			}
		case imagefactory.BuildFailed:
			if kfRows != 1 || got.ImageRef != "" {
				t.Fatalf("%s: failed with kf=%d ref=%q", hash, kfRows, got.ImageRef)
			}
		default:
			t.Fatalf("%s: status %q", hash, got.Status)
		}
	}
}

// Unforced: several callbacks and several replicas' reconcilers on one
// build at once against the real claim query (FOR UPDATE SKIP LOCKED).
func TestIntegration_Race_ManyObserversUnforced(t *testing.T) {
	w := newPGWorld(t)
	b := w.start(t, uniqueHash("s-pgmany"))
	w.h.backend.Fail(b.ID, provider.ClassBuild, "boom")
	w.h.clock.Advance(20 * time.Second)
	counted := newCounter(w.db)
	svc := buildsvc.New(buildsvc.Options{Provider: w.h.p, Builds: counted, Explainer: w.h.explain, Reviewer: w.h.reviewer, Now: w.h.clock.Now})
	var wg sync.WaitGroup
	for i := 0; i < 6; i++ {
		wg.Add(2)
		go func() {
			defer wg.Done()
			_ = svc.OnCallback(context.Background(), b.ID, w.h.backend.Callback(b.ID, b.CallbackToken))
		}()
		go func() {
			defer wg.Done()
			_ = svc.NewReconciler(counted).Tick(context.Background())
		}()
	}
	wg.Wait()
	if wins, _ := counted.counts(); wins != 1 {
		t.Fatalf("committed transitions = %d, want 1", wins)
	}
	if n := w.knownFailureRows(t, b); n != 1 {
		t.Fatalf("known_failure rows = %d, want 1", n)
	}
}

// The real claim query: due rows of the active provider only, leased by
// bumping next_poll_at so a second replica's claim in the lease window
// gets nothing.
func TestIntegration_ClaimDueBuilds_LeaseAndProviderFilter(t *testing.T) {
	w := newPGWorld(t)
	b := w.start(t, uniqueHash("s-pgclaim"))
	ctx := context.Background()
	now := w.h.clock.Now()
	if got, err := w.db.ClaimDueBuilds(ctx, "fake", now, time.Minute, 100); err != nil || containsBuild(got, b.ID) {
		t.Fatalf("not yet due: got %d rows (%v)", len(got), err)
	}
	due := now.Add(20 * time.Second)
	if got, err := w.db.ClaimDueBuilds(ctx, "other-provider", due, time.Minute, 100); err != nil || containsBuild(got, b.ID) {
		t.Fatalf("another provider must not claim this row (%v)", err)
	}
	got, err := w.db.ClaimDueBuilds(ctx, "fake", due, time.Minute, 100)
	if err != nil || !containsBuild(got, b.ID) {
		t.Fatalf("due row not claimed: %d rows (%v)", len(got), err)
	}
	if again, err := w.db.ClaimDueBuilds(ctx, "fake", due, time.Minute, 100); err != nil || containsBuild(again, b.ID) {
		t.Fatalf("a leased row must not be re-claimed inside the lease (%v)", err)
	}
	if after, err := w.db.ClaimDueBuilds(ctx, "fake", due.Add(time.Minute), time.Minute, 100); err != nil || !containsBuild(after, b.ID) {
		t.Fatalf("an expired lease must be re-claimable (%v)", err)
	}
}

func containsBuild(bs []imagefactory.Build, id string) bool {
	for _, b := range bs {
		if b.ID == id {
			return true
		}
	}
	return false
}
