// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

// provider429_pi_budget_test.go — the pi leg's admission-budget seam
// pins (the admitter-retry-wait-3min-truncation finding, PR #2314
// review r3, tsk-regal-rodeo-pricks). The pi board path reaches the
// provider-429 retry loop through piAdmitter.Admit → adapter.Send
// (SendWith429Retry) under the DRIVER's ctx, so piAdmitter must report
// the retry waits' worst case (sessionstate.Admission429Budgeter) — the
// driver widens the DEFAULT admission window by it, and the instructed
// "Try again in 300 seconds" wait lands INSIDE the deadline instead of
// dying mid-wait.

import (
	"testing"
	"time"

	"github.com/lenaxia/llmsafespaces/cmd/workspace-agentd/sessionstate"
	"github.com/lenaxia/llmsafespaces/pkg/agent"
	"github.com/lenaxia/llmsafespaces/pkg/agent/pi"
	"github.com/lenaxia/llmsafespaces/pkg/session"
)

// Compile-time: the pi board admitter carries the budget seam (the
// driver's type assertion must hit — a silent miss keeps the plain 3m
// default and re-creates the mid-wait truncation).
var _ sessionstate.Admission429Budgeter = piAdmitter{}

// TestPiAdmitter_Admission429Budget: the budget mirrors the seam
// adapter's policy — nil adapter (degraded/test construction) reports
// zero (no retry loop reachable); a live adapter reports the
// env-resolved default; an explicit policy is authoritative.
func TestPiAdmitter_Admission429Budget(t *testing.T) {
	if got := (piAdmitter{}).Admission429Budget(); got != 0 {
		t.Fatalf("nil seam budget: %v, want 0 (no retry loop reachable)", got)
	}
	if got := (piAdmitter{seam: &piAuthoritySeam{}}).Admission429Budget(); got != 0 {
		t.Fatalf("adapter-less seam budget: %v, want 0", got)
	}
	seam := &piAuthoritySeam{adapter: pi.NewAdapter(nil, nil)}
	if got := (piAdmitter{seam: seam}).Admission429Budget(); got != 40*time.Minute {
		t.Fatalf("default budget: %v, want the env-resolved default 4 × 600s = 40m", got)
	}
	p := &agent.Provider429Policy{MaxAttempts: 3, MaxWait: 50 * time.Second, BackoffCap: 10 * time.Second}
	seam2 := &piAuthoritySeam{adapter: pi.NewAdapter(nil, nil, pi.With429Policy(p))}
	if got := (piAdmitter{seam: seam2}).Admission429Budget(); got != 2*50*time.Second {
		t.Fatalf("explicit policy budget: %v, want 2 × 50s", got)
	}
}

// Compile-time: the pi adapter's notice sink and policy options stay
// additive with the budget seam (the NewAdapter surface the admitter
// relies on).
var _ = pi.With429NoticeSink(func(_ string, _ session.Part) {})
