// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package board

import (
	"fmt"
	"math/rand"
	"testing"
	"time"
)

// Design 0082 S3's pure pins: alloc (§4.4.1), pick (§4.4.2), the
// oversubscribed round-robin (§4.4.3) and the narrow belt's agreement
// with pick (§4.4.4: "pick never chooses an unfair target").

func TestParseAdmissionPolicy_Hierarchical(t *testing.T) {
	for in, want := range map[string]AdmissionPolicy{
		"": AdmissionPolicyLegacy, "legacy": AdmissionPolicyLegacy, "flat": AdmissionPolicyFlat,
		"hierarchical": AdmissionPolicyHierarchical, " hierarchical ": AdmissionPolicyHierarchical, "bogus": AdmissionPolicyLegacy,
	} {
		if got := ParseAdmissionPolicy(in); got != want {
			t.Errorf("ParseAdmissionPolicy(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestAllocShares_IncidentExample(t *testing.T) {
	// §4.4.6: alloc(8, {W1, W2}) with W2's demand 2 → W1 6, W2 2.
	s, ok := allocShares(8, []allocChild{{"w1", 9, 1}, {"w2", 2, 1}})
	if !ok || !near(s["w1"], 6) || !near(s["w2"], 2) {
		t.Fatalf("alloc = %v ok=%v, want w1=6 w2=2", s, ok)
	}
	// Floors oversubscribed: 3 active children, 2 seats.
	if _, ok := allocShares(2, []allocChild{{"a", 1, 1}, {"b", 1, 1}, {"c", 1, 1}}); ok {
		t.Fatal("capacity 2 over 3 active children must be OVERSUBSCRIBED")
	}
	// Weights matter among the unsatisfied only; no child above demand.
	s, _ = allocShares(10, []allocChild{{"a", 1, 5}, {"b", 20, 1}, {"c", 20, 3}, {"idle", 0, 9}})
	if !near(s["a"], 1) || !near(s["b"]+s["c"], 9) || s["c"] <= s["b"] {
		t.Fatalf("alloc = %v: a capped at its demand, the rest by weight", s)
	}
	if _, ok := s["idle"]; ok {
		t.Fatal("a child with no demand gets no floor")
	}
}

func near(a, b float64) bool { return a-b < 1e-6 && b-a < 1e-6 }

func incidentCensus(w1Old, w2, w2Ready int) *ownerCensus {
	k := &ownerCensus{Owner: "o", Fleet: map[string]int{}, Projects: []*projectSeats{
		{ProjectID: "p-old", WorkspaceID: "w1", WorkerSlots: 10, Open: true, InUse: w1Old, Ready: 4},
		{ProjectID: "p-new", WorkspaceID: "w1", WorkerSlots: 1, Open: true, InUse: 0, Ready: 1},
		{ProjectID: "p-w2", WorkspaceID: "w2", WorkerSlots: 4, Open: true, InUse: w2, Ready: w2Ready},
	}}
	for _, p := range k.Projects {
		k.OwnerInUse += p.InUse
	}
	return k
}

func TestShareTree_IncidentHandoff(t *testing.T) {
	// §4.4.6 at owner cap 8: W1 holds 7 (P_new 0 of 1), W2 holds 1 with 1
	// ready. First seat freed in W1 → W2 (1/2 below W1's 6/6).
	tr := newShareTree(incidentCensus(6, 1, 1), 8, (*projectSeats).eligible, nil)
	if got := tr.pick(""); got != "p-w2" {
		t.Fatalf("first freed seat → %s, want p-w2 (W2 furthest below its share)", got)
	}
	// Next seat freed in W1: W1 at 5/6, W2 at 2/2 (its one ready story
	// took the first seat) → W1, and inside W1 the zero-holding P_new
	// (floor 1) is furthest below its share.
	tr = newShareTree(incidentCensus(5, 2, 0), 8, (*projectSeats).eligible, nil)
	if got := tr.pick(""); got != "p-new" {
		t.Fatalf("second freed seat → %s, want p-new (its floor)", got)
	}
}

func TestShareTree_OversubscribedRoundRobin(t *testing.T) {
	// 3 workspaces, owner cap 2: a zero-holding child first, oldest
	// last_admitted_at (never = first), ties by id.
	mk := func(inUse map[string]int) *ownerCensus {
		k := &ownerCensus{Owner: "o", Fleet: map[string]int{}}
		for _, ws := range []string{"wa", "wb", "wc"} {
			k.Projects = append(k.Projects, &projectSeats{ProjectID: "p" + ws, WorkspaceID: ws, WorkerSlots: 3, Open: true, InUse: inUse[ws], Ready: 5})
		}
		return k
	}
	t0 := time.Unix(1_000_000, 0)
	last := map[string]time.Time{"workspace:wa": t0.Add(3 * time.Second), "workspace:wb": t0.Add(2 * time.Second), "workspace:wc": t0.Add(time.Second)}
	// wa and wb hold none, wc holds 1: the zero-holders compete, wb older.
	if got := newShareTree(mk(map[string]int{"wc": 1}), 2, (*projectSeats).eligible, last).pick(""); got != "pwb" {
		t.Fatalf("pick = %s, want pwb (zero-holding, oldest stamp)", got)
	}
	// Never admitted sorts first even against a lower id.
	delete(last, "workspace:wb")
	if got := newShareTree(mk(map[string]int{"wa": 0, "wc": 1}), 2, (*projectSeats).eligible, last).pick(""); got != "pwb" {
		t.Fatalf("pick = %s, want pwb (never admitted = −∞)", got)
	}
	// Every eligible child holds a seat: the oldest stamp among all.
	last = map[string]time.Time{"workspace:wa": t0.Add(3 * time.Second), "workspace:wb": t0.Add(2 * time.Second), "workspace:wc": t0.Add(time.Second)}
	if got := newShareTree(mk(map[string]int{"wa": 1, "wb": 1, "wc": 1}), 2, (*projectSeats).eligible, last).pick(""); got != "pwc" {
		t.Fatalf("pick = %s, want pwc (oldest stamp)", got)
	}
}

// The belt and pick agree: over random censuses, the drive's pick is
// never refused by unfair() under the same eligibility, and pick is ⊥
// only when nothing is eligible.
func TestShareTree_PickNeverUnfair(t *testing.T) {
	rng := rand.New(rand.NewSource(82))
	for i := 0; i < 5000; i++ {
		k := &ownerCensus{Owner: "o", Fleet: map[string]int{}}
		nws := 1 + rng.Intn(4)
		for w := 0; w < nws; w++ {
			for p := 0; p < 1+rng.Intn(3); p++ {
				slots := 1 + rng.Intn(4)
				ps := &projectSeats{ProjectID: fmt.Sprintf("p%d%d", w, p), WorkspaceID: fmt.Sprintf("w%d", w),
					WorkerSlots: slots, Open: rng.Intn(5) > 0, InUse: rng.Intn(slots + 1), Ready: rng.Intn(3)}
				k.OwnerInUse += ps.InUse
				k.Projects = append(k.Projects, ps)
			}
		}
		ownerCap := 1 + rng.Intn(8)
		last := map[string]time.Time{}
		for _, p := range k.Projects {
			if rng.Intn(2) == 0 {
				last["project:"+p.ProjectID] = time.Unix(int64(rng.Intn(100)), 0)
				last["workspace:"+p.WorkspaceID] = time.Unix(int64(rng.Intn(100)), 0)
			}
		}
		tr := newShareTree(k, ownerCap, (*projectSeats).eligible, last)
		got := tr.pick("")
		anyElig := false
		for _, p := range k.Projects {
			anyElig = anyElig || p.eligible()
		}
		if got == "" {
			if anyElig {
				t.Fatalf("case %d: pick ⊥ with an eligible project", i)
			}
			continue
		}
		ps := k.project(got)
		if !ps.eligible() {
			t.Fatalf("case %d: pick chose ineligible %s", i, got)
		}
		if why := tr.unfair(ps); why != "" {
			t.Fatalf("case %d: pick chose %s but the belt refuses it: %s", i, got, why)
		}
	}
}
