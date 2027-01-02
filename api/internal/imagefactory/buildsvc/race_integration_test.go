// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build integration

package buildsvc_test

import (
	"context"
	"database/sql"
	"errors"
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
		raceObservers(t, w.h, newRendezvous(w.db, b.ID), b, w.h.backend.Callback(b.ID, b.CallbackToken))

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
		raceObservers(t, w.h, newRendezvous(w.db, b.ID), b, fakeCallback(t, b, provider.PhaseSucceeded, "sha256:push-says-ok"))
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
			// The poll's class-'build' failure won (one known_failure
			// row), or the push's success won the verify mark and the gate
			// found no image (failed/infra, no known_failure row).
			wantKF := map[string]int{"build": 1, "infra": 0}
			if n, ok := wantKF[got.FailureClass]; !ok || kfRows != n || got.ImageRef != "" {
				t.Fatalf("%s: failed/%s with kf=%d ref=%q", hash, got.FailureClass, kfRows, got.ImageRef)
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
	counted := newCounter(w.db, b.ID)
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
	if wins, losses := counted.counts(); wins != 1 || counted.otherErrors() != 0 {
		t.Fatalf("committed transitions = %d (lost %d, other errors %d), want exactly 1 and no other errors",
			wins, losses, counted.otherErrors())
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

// Story S3b against REAL PostgreSQL: the verify gate's guarded mark, the
// claim query picking a pending verification up through next_poll_at,
// recovery on a later tick, and the 45m deadline when the registry never
// returns. Push-only fake with github-runner's shape (45m deadline).
func newPGPushWorld(t *testing.T) *pgWorld {
	t.Helper()
	th := testharness.New(t)
	db := &database.Service{DB: th.SQLDB()}
	c := &clock{now: time.Now().UTC().Truncate(time.Microsecond)}
	b := fake.NewBackend(backendToken)
	h := &harness{clock: c, backend: b, p: &counting{ImageFactoryProvider: openFake(t, b, c, fake.CompletionPush, 45*time.Minute)},
		explain: &explainer{}, reviewer: &reviewer{}}
	h.svc = buildsvc.New(buildsvc.Options{Provider: h.p, Builds: db, Commits: db, Explainer: h.explain, Reviewer: h.reviewer, Now: c.Now})
	h.rec = h.svc.NewReconciler(db)
	return &pgWorld{th: th, db: db, h: h, owner: buildsvc.NewUUID()}
}

func (w *pgWorld) get(t *testing.T, id string) imagefactory.Build {
	t.Helper()
	b, err := w.db.GetBuild(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestIntegration_Verify_RegistryOutagePendingThenLaterTickSucceeds(t *testing.T) {
	w := newPGPushWorld(t)
	ctx := context.Background()
	b := w.start(t, uniqueHash("s-pgverify"))
	if b.DeadlineAt == nil {
		t.Fatal("deadline_at not persisted")
	}
	w.h.backend.Complete(b.ID, "sha256:pg-ok")
	w.h.backend.SetRegistry(fake.RegistryUnavailable5xx)
	if err := w.h.svc.OnCallback(ctx, b.ID, w.h.backend.Callback(b.ID, b.CallbackToken)); err != nil {
		t.Fatalf("OnCallback: %v", err)
	}
	got := w.get(t, b.ID)
	if got.Status != imagefactory.BuildDispatched || got.VerifyPendingSince == nil || got.NextPollAt == nil || got.ImageRef != "" {
		t.Fatalf("after outage: status=%q pending=%v next=%v ref=%q", got.Status, got.VerifyPendingSince, got.NextPollAt, got.ImageRef)
	}
	since := *got.VerifyPendingSince
	// The guard: a second mark (a replayed callback on a stale snapshot)
	// and a class-'build' failure observation both lose on a verifying row.
	if err := w.db.MarkBuildVerifyPending(ctx, b.ID, since.Add(time.Second), since.Add(time.Minute)); !errors.Is(err, imagefactory.ErrBuildNotOpen) {
		t.Fatalf("second verify mark = %v, want ErrBuildNotOpen", err)
	}
	if err := w.db.TransitionBuildFailed(ctx, b.ID, b.ConfigID, imagefactory.KnownFailure{SelectionHash: b.Hash, BaseName: b.BaseName, Selection: imagefactory.Selection{"x"}}); !errors.Is(err, imagefactory.ErrBuildNotOpen) {
		t.Fatalf("class-build failure on a verifying row = %v, want ErrBuildNotOpen", err)
	}
	if n := w.knownFailureRows(t, b); n != 0 {
		t.Fatalf("known_failure rows = %d", n)
	}
	// Ticks while ghcr is down: claimed through next_poll_at, still pending.
	for i := 0; i < 2; i++ {
		w.h.clock.Advance(buildsvc.DeadlineTick + time.Second)
		if err := w.h.rec.Tick(ctx); err != nil {
			t.Fatalf("Tick: %v", err)
		}
		if g := w.get(t, b.ID); g.Status != imagefactory.BuildDispatched || g.VerifyPendingSince == nil || !g.VerifyPendingSince.Equal(since) {
			t.Fatalf("tick %d: status=%q pending=%v", i, g.Status, g.VerifyPendingSince)
		}
	}
	w.h.backend.SetRegistry(fake.RegistryOK)
	w.h.clock.Advance(buildsvc.DeadlineTick + time.Second)
	if err := w.h.rec.Tick(ctx); err != nil {
		t.Fatalf("Tick: %v", err)
	}
	got = w.get(t, b.ID)
	if got.Status != imagefactory.BuildSucceeded || got.Digest != "sha256:pg-ok" || got.ImageRef == "" || got.VerifyPendingSince != nil || got.NextPollAt != nil {
		t.Fatalf("after recovery: %+v", got)
	}
	cfg, err := w.db.GetConfig(ctx, got.ConfigID)
	if err != nil || cfg.Status != imagefactory.StatusReady {
		t.Fatalf("config = %+v (%v), want ready", cfg, err)
	}
}

func TestIntegration_Verify_RegistryNeverReturnsTimesOutAtDeadline(t *testing.T) {
	w := newPGPushWorld(t)
	ctx := context.Background()
	b := w.start(t, uniqueHash("s-pgverify-to"))
	w.h.backend.Complete(b.ID, "sha256:never")
	w.h.backend.SetRegistry(fake.RegistryUnavailable5xx)
	if err := w.h.svc.OnCallback(ctx, b.ID, w.h.backend.Callback(b.ID, b.CallbackToken)); err != nil {
		t.Fatalf("OnCallback: %v", err)
	}
	w.h.clock.Advance(44 * time.Minute)
	if err := w.h.rec.Tick(ctx); err != nil {
		t.Fatalf("Tick: %v", err)
	}
	if g := w.get(t, b.ID); g.Status != imagefactory.BuildDispatched || g.VerifyPendingSince == nil {
		t.Fatalf("at 44m: %q pending=%v", g.Status, g.VerifyPendingSince)
	}
	w.h.clock.Advance(time.Minute + time.Second)
	if err := w.h.rec.Tick(ctx); err != nil {
		t.Fatalf("Tick: %v", err)
	}
	got := w.get(t, b.ID)
	if got.Status != imagefactory.BuildFailed || got.FailureClass != "timeout" || got.ImageRef != "" || got.VerifyPendingSince != nil {
		t.Fatalf("past 45m: %q/%q ref=%q pending=%v", got.Status, got.FailureClass, got.ImageRef, got.VerifyPendingSince)
	}
	if n := w.knownFailureRows(t, b); n != 0 {
		t.Fatalf("known_failure rows = %d", n)
	}
}

// The incomplete-index rejection writes image_ref NULL and no
// known_failure row in the real schema too.
func TestIntegration_Verify_IncompleteIndexFailsInfra(t *testing.T) {
	w := newPGPushWorld(t)
	ctx := context.Background()
	b := w.start(t, uniqueHash("s-pgverify-1arch"))
	w.h.backend.PushOnly(b.ID, "sha256:amd64", "linux/amd64")
	if err := w.h.svc.OnCallback(ctx, b.ID, w.h.backend.Callback(b.ID, b.CallbackToken)); err != nil {
		t.Fatalf("OnCallback: %v", err)
	}
	var imageRef sql.NullString
	if err := w.db.DB.QueryRowContext(ctx, `SELECT image_ref FROM image_factory_builds WHERE id = $1`, b.ID).Scan(&imageRef); err != nil {
		t.Fatal(err)
	}
	got := w.get(t, b.ID)
	if got.Status != imagefactory.BuildFailed || got.FailureClass != "infra" || imageRef.Valid {
		t.Fatalf("build = %q/%q image_ref valid=%v", got.Status, got.FailureClass, imageRef.Valid)
	}
	if n := w.knownFailureRows(t, b); n != 0 {
		t.Fatalf("known_failure rows = %d", n)
	}
}
