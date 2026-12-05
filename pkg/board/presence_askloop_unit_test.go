// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package board

import (
	"context"
	"strings"
	"testing"
)

// presence_askloop_unit_test.go — design 0073 §3.3 F2 (lane 1): the
// PG-independent half of the AskEpisodeCap arm's pin set. The
// coupling-side SQL behaviors (stage/resume escalation, eligibility
// guards, stability) are pinned in presence_0073_integration_test.go
// (BoardSuite, CI); this file pins the DECISION semantics every
// degradation of the consult must hold — the arm may only fire on a
// row the publisher actually attested, and never on a zero-cap
// misreading (the failure direction would park healthy rows).

// TestAskEpisodeBudgetExhausted_DegradationsNeverFire — the F2 arm's
// consult: nil seam (the publisher flag off), no row (never
// published), and consult-error all read NOT exhausted — today's
// coupling behavior stands verbatim; the orbit bound only arms on an
// attested count at or past the cap.
func TestAskEpisodeBudgetExhausted_DegradationsNeverFire(t *testing.T) {
	ctx := context.Background()
	seam := func(episodes int, ok bool) func(context.Context, string, string) (int, bool) {
		return func(context.Context, string, string) (int, bool) { return episodes, ok }
	}
	cases := []struct {
		name   string
		seam   func(context.Context, string, string) (int, bool)
		want   bool
		wantEp int
	}{
		{"nil seam (flag off)", nil, false, 0},
		{"no presence row", seam(0, false), false, 0},
		{"consult error shape (ok=false with count)", seam(3, false), false, 3},
		{"row under the cap", seam(2, true), false, 2},
		{"row at the cap", seam(3, true), true, 3},
		{"row past the cap (stays escalated)", seam(7, true), true, 7},
	}
	for _, tc := range cases {
		s := &Service{cfg: EngineConfig{AskEpisodeCap: 3}, askEpisodes: tc.seam}
		got, ep := s.askEpisodeBudgetExhausted(ctx, "ws", "ses_x")
		if got != tc.want || ep != tc.wantEp {
			t.Fatalf("%s: got (%v,%d), want (%v,%d)", tc.name, got, ep, tc.want, tc.wantEp)
		}
	}
}

// TestAskEpisodeBudgetExhausted_ZeroCapIsTheDefaultNeverAlways — the
// raw-construction belt: a Service built without NewService's clamp
// (cfg zero value) reads the DEFAULT cap at the consult, never
// "cap 0 ⇒ every row exhausted" (episodes 0 >= 0 would park a healthy
// worker's first ask as an owner question — the wrong direction).
func TestAskEpisodeBudgetExhausted_ZeroCapIsTheDefaultNeverAlways(t *testing.T) {
	ctx := context.Background()
	s := &Service{askEpisodes: func(context.Context, string, string) (int, bool) { return 0, true }}
	if got, _ := s.askEpisodeBudgetExhausted(ctx, "ws", "ses_x"); got {
		t.Fatalf("zero cfg cap must read as the default (3), not always-exhausted: a fresh row (episodes 0) escalated")
	}
	if s.askLoopCap() != AskEpisodeCapDefault {
		t.Fatalf("askLoopCap belt: got %d, want %d", s.askLoopCap(), AskEpisodeCapDefault)
	}
}

// TestComposeAskLoopWaitReason_NamesTheOrbitClass — the escalation's
// dress is the owner question's visibility: it names the orbit class
// ("ask loop"), the count, and the cap — and it deliberately does NOT
// carry the stage composer's prefix, so the stage arm's refresh
// predicate can never clobber it back into a worker wait.
func TestComposeAskLoopWaitReason_NamesTheOrbitClass(t *testing.T) {
	reason := composeAskLoopWaitReason(3, 3)
	if !strings.Contains(reason, "ask loop") {
		t.Fatalf("the wait_reason must name the orbit class: %q", reason)
	}
	if !strings.Contains(reason, "3") {
		t.Fatalf("the wait_reason must carry the count and the cap: %q", reason)
	}
	if strings.HasPrefix(reason, pendingWaitReasonPrefix) {
		t.Fatalf("the ask_loop dress must not carry the coupling's stage prefix (the clobber key): %q", reason)
	}
}
