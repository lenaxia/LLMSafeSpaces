// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package sessionstate_test

// busy_age_test.go — design 0064 S1 (TDD: authored before the derivation).
//
// I3 (age is derived): a session's busy age is `now − t(its LAST busy
// transition per the projection)` — never an accumulated local clock.
// The incident this pins (design 0064 §2 defect A): the tracker's
// first-mark-wins clock survived every non-SSE clear, so a re-mark after
// an evidence-clear resurrected a multi-hour age (d8bed486:
// 12859 → "recovered" → 12980). Under the single-owner derivation the
// age RESTARTS at every mark; the fiction is unrepresentable.

import (
	"context"
	"fmt"
	"math/rand"
	"sync"
	"testing"
	"time"

	"github.com/lenaxia/llmsafespaces/cmd/workspace-agentd/sessionstate"
	abiv1 "github.com/lenaxia/llmsafespaces/pkg/abi/v1"
)

// stubAdmitter satisfies Config.Admitter so New wires the ledger (the
// reconcile busy-clear runs inside the ledger sweep — a ledger-less
// authority never clears busy from evidence).
type stubAdmitter struct{}

func (stubAdmitter) Admit(_ context.Context, _, _, _, _ string, _ time.Time) (string, error) {
	return "msg_ok", nil
}

func newAgeAuthority(t *testing.T, store sessionstate.StoreReader) *sessionstate.Authority {
	t.Helper()
	a, err := sessionstate.New(sessionstate.Config{
		PlatformDir: t.TempDir(),
		Parser:      &fixtureParser{},
		Store:       store,
		Passwords:   []string{"pw"},
		Admitter:    stubAdmitter{},
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = a.Close() })
	return a
}

// idleStore: permanent "every session ended its turn" evidence — the
// reconcile's clear gate for any busy projection record.
type idleStore struct{}

func (idleStore) SessionStates(_ context.Context) (map[string]sessionstate.SessionSeed, error) {
	return map[string]sessionstate.SessionSeed{}, nil
}

func (idleStore) MessagePresence(_ context.Context, _ string, _ []string) (map[string]bool, error) {
	return map[string]bool{}, nil
}

func (idleStore) PendingInputs(_ context.Context) (map[string][]*abiv1.InputRequest, error) {
	return map[string][]*abiv1.InputRequest{}, nil
}

func busyAgeOf(a *sessionstate.Authority, sid string) (busy bool, age time.Duration) {
	v, ok := a.State().Sessions[sid]
	if !ok {
		return false, 0
	}
	return v.BusyComponents.GetBusy(), v.BusyAge
}

// TestBusyAge_RestartsAfterEvidenceClear is the resurrection
// regression: busy → evidence-clear (idle event LOST, store evidence
// ends the turn) → gap → re-mark. The derived age must count from the
// RE-MARK; the retired tracker clock would have counted from the first
// mark and reported the gap (the d8bed486 12859→12980 signature).
func TestBusyAge_RestartsAfterEvidenceClear(t *testing.T) {
	a := newAgeAuthority(t, idleStore{})

	a.Ingest([]byte("busy s1"))
	busy, _ := busyAgeOf(a, "s1")
	if !busy {
		t.Fatal("busy mark must derive busy")
	}

	// The idle event is LOST; store evidence ends the turn instead.
	if stats := a.Reconcile(context.Background()); stats.BusyCleared != 1 {
		t.Fatalf("evidence pass must clear the stranded busy mark, got %+v", stats)
	}
	busy, age := busyAgeOf(a, "s1")
	if busy || age != 0 {
		t.Fatalf("after evidence-clear: busy=%v age=%v, want idle/0", busy, age)
	}

	const gap = 300 * time.Millisecond
	time.Sleep(gap)

	remark := time.Now()
	a.Ingest([]byte("busy s1")) // the re-mark that resurrected fiction pre-S1
	readAt := time.Now()
	busy, age = busyAgeOf(a, "s1")
	if !busy {
		t.Fatal("re-mark must derive busy")
	}
	// Correctness bound: age ≈ time since the re-mark (never more,
	// beyond scheduler slack).
	if max := readAt.Sub(remark) + 50*time.Millisecond; age > max {
		t.Fatalf("age %v exceeds time-since-remark bound %v", age, max)
	}
	// Resurrection discriminator: the retired first-mark clock would
	// report ≥ gap (it counted through the cleared wedge window).
	if age >= gap {
		t.Fatalf("age %v counts through the cleared window — the resurrection fiction (pre-S1 tracker clock); want < %v", age, gap)
	}
}

// TestBusyAge_ZeroWhenNotBusy: not-busy sessions carry no age on any
// surface (State() views), whatever their history.
func TestBusyAge_ZeroWhenNotBusy(t *testing.T) {
	a := newAgeAuthority(t, idleStore{})
	a.Ingest([]byte("busy s1"))
	a.Ingest([]byte("idle s1")) // SSE idle (the happy path clear)
	if busy, age := busyAgeOf(a, "s1"); busy || age != 0 {
		t.Fatalf("idle session: busy=%v age=%v, want idle/0", busy, age)
	}
}

// TestBusyAgeStress_NoResurrectionUnderChaos is the S1 stress harness:
// N sessions × R rounds of rng-driven marks, happy-path idles, LOST
// idles (evidence-clear via the real Reconcile), and re-marks. The
// invariant (I3): whenever the derived truth is busy, the reported age
// never exceeds time-since-last-mark (+ slack); whenever idle, no age.
//
// The same event history is replayed against an in-test model of the
// RETIRED derivation (first-mark-wins stamp, deleted only by SSE idle,
// exposed whenever truth is busy — exactly session_tracker +
// server.go's per-request filter). The stress proves: new = 0
// violations; legacy = guaranteed violations (the PoC's before/after
// in one binary). A deterministic prelude forces one lost-idle + gap +
// re-mark so the legacy-violation assertion can never rot into
// vacuity.
func TestBusyAgeStress_NoResurrectionUnderChaos(t *testing.T) {
	const (
		sessions = 12
		rounds   = 300
		slack    = 50 * time.Millisecond
	)

	rng := rand.New(rand.NewSource(1632)) // the incident issue number
	store := idleStore{}
	a := newAgeAuthority(t, store)

	lastMark := map[string]time.Time{}    // new model: re-stamped every mark
	legacyStamp := map[string]time.Time{} // retired model: first mark wins
	sawEvent := func(sid string) {
		if _, ok := legacyStamp[sid]; !ok {
			legacyStamp[sid] = time.Now()
		}
	}

	mark := func(sid string) {
		lastMark[sid] = time.Now()
		sawEvent(sid)
		a.Ingest([]byte("busy " + sid))
	}
	ssIdle := func(sid string) { // SSE idle arrives (happy path)
		a.Ingest([]byte("idle " + sid))
		delete(legacyStamp, sid)
	}

	// Deterministic prelude: the incident shape on s00.
	mark("s00")
	if stats := a.Reconcile(context.Background()); stats.BusyCleared != 1 {
		t.Fatalf("prelude evidence pass must clear, got %+v", stats)
	}
	time.Sleep(20 * time.Millisecond)
	mark("s00")

	var newViol, legacyViol int
	check := func(sid string) {
		busy, age := busyAgeOf(a, sid)
		now := time.Now()
		if busy {
			if bound := now.Sub(lastMark[sid]) + slack; age > bound {
				newViol++
				t.Errorf("NEW model violation s=%s: age %v > since-last-mark bound %v", sid, age, bound)
			}
			if ls, ok := legacyStamp[sid]; ok {
				if legacy := now.Sub(ls); legacy > now.Sub(lastMark[sid])+slack {
					legacyViol++
				}
			}
		} else if age != 0 {
			newViol++
			t.Errorf("NEW model violation s=%s: idle with age %v", sid, age)
		}
	}

	for sid := 0; sid < sessions; sid++ {
		check(fmt.Sprintf("s%02d", sid))
	}

	for r := 0; r < rounds; r++ {
		for sid := 0; sid < sessions; sid++ {
			id := fmt.Sprintf("s%02d", sid)
			switch rng.Intn(8) {
			case 0, 1: // start a turn
				mark(id)
			case 2: // happy-path turn end
				ssIdle(id)
			case 3: // LOST idle: turn ends silently; evidence-clear owns it
			case 4: // re-mark after loss (the resurrection trigger)
				mark(id)
			default: // no-op round for this session
			}
		}
		if r%3 == 0 {
			_ = a.Reconcile(context.Background()) // evidence sweep clears stranded marks
		}
		if r%7 == 0 {
			for sid := 0; sid < sessions; sid++ {
				check(fmt.Sprintf("s%02d", sid))
			}
		}
	}
	// Final settle: one full clear + one pass of checks.
	_ = a.Reconcile(context.Background())
	for sid := 0; sid < sessions; sid++ {
		check(fmt.Sprintf("s%02d", sid))
	}

	if newViol != 0 {
		t.Fatalf("stress: %d new-model violations — I3 broken", newViol)
	}
	if legacyViol == 0 {
		t.Fatal("stress: legacy model recorded ZERO violations — the comparator lost its teeth (history too tame to exhibit the incident)")
	}
	t.Logf("stress: %d violations under the retired derivation, 0 under the S1 derivation (rounds=%d sessions=%d)", legacyViol, rounds, sessions)
}

// TestBusyAge_ConcurrentIngestState: -race hammer — parallel Ingest
// writers against State() readers on shared sessions; every read must
// satisfy I3 (busy ⇒ age ≤ since-some-recent-mark bound is not
// assertable without tracking races; here we assert the structural
// half: idle ⇒ age 0, busy ⇒ age ≥ 0 and no torn views/panics).
func TestBusyAge_ConcurrentIngestState(t *testing.T) {
	a := newAgeAuthority(t, idleStore{})
	const goroutines = 8
	var wg sync.WaitGroup
	for g := 0; g < goroutines; g++ {
		wg.Add(2)
		go func(g int) {
			defer wg.Done()
			rng := rand.New(rand.NewSource(int64(g)))
			for i := 0; i < 200; i++ {
				a.Ingest([]byte(fmt.Sprintf("busy s%02d", rng.Intn(6))))
			}
		}(g)
		go func() {
			defer wg.Done()
			for i := 0; i < 200; i++ {
				for sid, v := range a.State().Sessions {
					if !v.BusyComponents.GetBusy() && v.BusyAge != 0 {
						t.Errorf("idle session %s carries age %v", sid, v.BusyAge)
						return
					}
				}
			}
		}()
	}
	wg.Wait()
}
