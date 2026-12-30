// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package app

// routine_session_retention_test.go — S8 (session anti-entropy root
// cause, inventory-A G2): preserved routine sessions get a retention
// cap like the workers. Pins:
//   - over the cap, the OLDEST preserved routine sessions are deleted,
//     only down to the cap, never the just-preserved session;
//   - routine-only eviction: a row without the routine signal (or with
//     a parent) is refused, and every candidate is re-verified with a
//     fresh read before the delete;
//   - archived rows and rows inside the grace floor are never deleted;
//   - an HOURLY PreserveAlways routine running for a week stays bounded
//     at the cap (criterion 2 — before S8 the set grew without bound
//     and, being counted as top-level, filled the user's 75 in ~3 days).
//
// Born RED — the retainer did not exist.

import (
	"context"
	"fmt"
	"sort"
	"testing"
	"time"

	wf "github.com/lenaxia/llmsafespaces/pkg/workflows"
)

type stubRoutineLister struct {
	rows   []wf.RoutineSessionRow
	verify map[string]bool
}

func (s *stubRoutineLister) ListRoutineSessions(ctx context.Context, workspaceID string) ([]wf.RoutineSessionRow, error) {
	return s.rows, nil
}

func (s *stubRoutineLister) IsRoutineSession(ctx context.Context, workspaceID, sessionID string) (bool, error) {
	if v, ok := s.verify[sessionID]; ok {
		return v, nil
	}
	return true, nil
}

func rrow(id string, lastActivity, updated time.Duration) wf.RoutineSessionRow {
	return wf.RoutineSessionRow{SessionID: id, OriginRoutine: true, LastActivity: ago(lastActivity), UpdatedAt: ago(updated)}
}

func newTestRoutineRetainer(lister routineRetentionLister, deleted *[]string, cap int) *routineSessionRetainer {
	return newRoutineSessionRetainer(lister, func(ctx context.Context, workspaceID, podIP, sessionID string) bool {
		*deleted = append(*deleted, sessionID)
		return true
	}, cap, 3600)
}

func TestRoutineRetention_OverCapPrunesOldestFirstDownToCap(t *testing.T) {
	lister := &stubRoutineLister{rows: []wf.RoutineSessionRow{
		rrow("r-mid", 24*time.Hour, 23*time.Hour),
		rrow("r-oldest", 72*time.Hour, 71*time.Hour),
		rrow("r-old", 48*time.Hour, 47*time.Hour),
		rrow("r-new", 2*time.Hour, 2*time.Hour),
	}}
	var deleted []string
	newTestRoutineRetainer(lister, &deleted, 2).prune(context.Background(), "ws", "10.0.0.1", "")
	if fmt.Sprint(deleted) != "[r-oldest r-old]" {
		t.Fatalf("deleted %v, want the two oldest [r-oldest r-old]", deleted)
	}
}

func TestRoutineRetention_AtOrUnderCapDeletesNothing(t *testing.T) {
	lister := &stubRoutineLister{rows: []wf.RoutineSessionRow{rrow("a", 48*time.Hour, 48*time.Hour), rrow("b", 48*time.Hour, 48*time.Hour)}}
	var deleted []string
	newTestRoutineRetainer(lister, &deleted, 2).prune(context.Background(), "ws", "ip", "")
	if len(deleted) != 0 {
		t.Fatalf("deleted %v at the cap", deleted)
	}
}

func TestRoutineRetention_RefusesNonRoutineArchivedGraceKeepAndUnverified(t *testing.T) {
	user := rrow("user", 96*time.Hour, 96*time.Hour)
	user.OriginRoutine = false
	child := rrow("child", 95*time.Hour, 95*time.Hour)
	child.Parented = true
	arch := rrow("archived", 94*time.Hour, 94*time.Hour)
	arch.Archived = true
	keep := rrow("keep", 93*time.Hour, 93*time.Hour)
	fresh := rrow("fresh", 92*time.Hour, 10*time.Minute) // inside the grace floor
	flipped := rrow("flipped", 91*time.Hour, 91*time.Hour)
	ok := rrow("ok", 90*time.Hour, 90*time.Hour)
	lister := &stubRoutineLister{
		rows:   []wf.RoutineSessionRow{user, child, arch, keep, fresh, flipped, ok},
		verify: map[string]bool{"flipped": false},
	}
	var deleted []string
	// cap 1: six over — only "ok" survives every refusal.
	newTestRoutineRetainer(lister, &deleted, 1).prune(context.Background(), "ws", "ip", "keep")
	if fmt.Sprint(deleted) != "[ok]" {
		t.Fatalf("deleted %v, want only [ok]", deleted)
	}
}

func TestRoutineRetention_DefaultsClamp(t *testing.T) {
	r := newRoutineSessionRetainer(&stubRoutineLister{}, nil, 0, -1)
	if r.cap != defaultRoutineSessionCap || r.grace != time.Duration(defaultRoutineSessionGraceSecs)*time.Second {
		t.Fatalf("cap=%d grace=%s, want the defaults", r.cap, r.grace)
	}
}

// simRoutineStore is a clocked fake: each preserved session remembers
// the simulated hour it was fired; List projects ages against the
// current simulated hour (so the retainer's real-clock grace floor
// sees the simulated age).
type simRoutineStore struct {
	fired map[string]int
	hour  int
}

func (s *simRoutineStore) ListRoutineSessions(ctx context.Context, workspaceID string) ([]wf.RoutineSessionRow, error) {
	out := make([]wf.RoutineSessionRow, 0, len(s.fired))
	for id, h := range s.fired {
		age := time.Duration(s.hour-h) * time.Hour
		out = append(out, wf.RoutineSessionRow{SessionID: id, OriginRoutine: true, LastActivity: ago(age), UpdatedAt: ago(age)})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].LastActivity.Before(out[j].LastActivity) })
	return out, nil
}

func (s *simRoutineStore) IsRoutineSession(ctx context.Context, workspaceID, sessionID string) (bool, error) {
	_, ok := s.fired[sessionID]
	return ok, nil
}

// Criterion 2: an hourly PreserveAlways routine cannot exhaust the 75.
// A week of hourly fires (168 preserved sessions, more than double the
// 75) stays at the default cap of 25, which is itself below the 75 —
// and the routine sessions are excluded from the top-level count
// anyway (CountTopLevelSessions, pinned by the database integration
// test).
func TestRoutineRetention_HourlyPreserveAlwaysForAWeekStaysAtTheCap(t *testing.T) {
	store := &simRoutineStore{fired: map[string]int{}}
	r := newRoutineSessionRetainer(store, func(ctx context.Context, workspaceID, podIP, sessionID string) bool {
		delete(store.fired, sessionID)
		return true
	}, 0, 0) // the production defaults
	if r.cap >= 75 {
		t.Fatalf("the routine cap %d must sit below the top-level 75", r.cap)
	}
	peak := 0
	for h := 0; h < 7*24; h++ {
		store.hour = h
		id := fmt.Sprintf("fire-%03d", h)
		store.fired[id] = h
		r.prune(context.Background(), "ws", "ip", id) // the on-preserve hook
		if len(store.fired) > peak {
			peak = len(store.fired)
		}
	}
	if peak > r.cap {
		t.Fatalf("peak preserved routine sessions %d exceeds the cap %d", peak, r.cap)
	}
	if len(store.fired) != r.cap {
		t.Fatalf("after a week: %d preserved, want the cap %d", len(store.fired), r.cap)
	}
	if _, ok := store.fired["fire-167"]; !ok {
		t.Fatal("the newest fire's session must survive")
	}
	if _, ok := store.fired["fire-000"]; ok {
		t.Fatal("the oldest fire's session must be evicted")
	}
}
