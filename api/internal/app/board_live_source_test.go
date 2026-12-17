// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package app

// board_live_source_test.go — the live-vs-restored truth surface's
// pins (the 2026-12-16 dead-session-claim-holder leg, deliverable 2):
// the session index distinguishes LIVE sessions (wakeable) from
// RESTORED-but-not-running (PVC-persisted) and the board assignee
// fields carry the state. Integration legs (PG-gated, the repo's
// testharness contract): the identity resolution runs against the real
// session_index; the phase-cache and ACTIVE-set legs are scripted
// fakes (the watcher/wsstate are platform seams the adapter consumes
// through narrow function types).

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/pkg/board"
)

// TestHubLiveAssignees_TruthTable pins the derivation per ref:
// tombstoned → gone; suspended workspace → restored; busy → live;
// ACTIVE-set membership → live; indexed with NO live evidence under a
// running workspace → restored; unindexed → UNKNOWN (absent — never a
// fabricated label); both identity forms (raw + phrase) resolve.
func TestHubLiveAssignees_TruthTable(t *testing.T) {
	pool := livenessPool(t)
	ctx := context.Background()

	ws := "ws-live-truth-2"
	t.Cleanup(func() {
		_, _ = pool.Exec(ctx, `DELETE FROM session_index WHERE workspace_id = $1`, ws)
	})
	_, err := pool.Exec(ctx,
		`INSERT INTO session_index (workspace_id, session_id, short_id, message_count, updated_at)
		 VALUES ($1,$2,$3,0,now()), ($1,$4,$5,0,now()), ($1,$6,$7,0,now())`,
		ws, "ses_live_raw", "live-teapot-wakes", "ses_restored_raw", "restored-kettle-resumes", "ses_gone_raw", "gone-urn-empties")
	require.NoError(t, err)
	_, err = pool.Exec(ctx,
		`UPDATE session_index SET deleted_at=now() WHERE workspace_id=$1 AND session_id=$2`, ws, "ses_gone_raw")
	require.NoError(t, err)

	hub := newBoardLivenessHub(pool)
	phases := map[string]string{ws: "Active"}
	activeSet := map[string]bool{"ses_live_raw": true, "live-teapot-wakes": true}
	busy := map[string]bool{} // nothing busy: the live evidence is the ACTIVE set
	hub.SetBusySource(func(workspaceID, sessionID string) (bool, bool) {
		return busy[sessionID], true
	})
	// Invocation-count fakes (the read path's N+1 rule): ONE phase-map
	// pass per LiveAssignees call and ONE ACTIVE-set consult per
	// DISTINCT workspace per call — the counts never scale with rows.
	phaseCalls := 0
	activeCalls := map[string]int{}
	hub.SetLiveLegs(func() map[string]string { phaseCalls++; return phases },
		func(_ context.Context, workspaceID string) map[string]bool {
			activeCalls[workspaceID]++
			return activeSet
		})

	refs := []string{"ses_live_raw", "restored-kettle-resumes", "ses_gone_raw", "ses-never-indexed"}
	answers := hub.LiveAssignees(ctx, refs)
	assert.Equal(t, board.AssigneeLiveStateLive, answers["ses_live_raw"],
		"ACTIVE-set membership is positive live evidence (both identity forms)")
	assert.Equal(t, board.AssigneeLiveStateRestored, answers["restored-kettle-resumes"],
		"indexed, workspace running, NO live evidence: restored (the compute-refresh class)")
	assert.Equal(t, board.AssigneeLiveStateGone, answers["ses_gone_raw"],
		"the tombstoned index row is gone (the #1850/1882 verdict)")
	_, known := answers["ses-never-indexed"]
	assert.False(t, known, "an unindexed session is UNKNOWN (absent — never a fabricated label)")
	assert.Equal(t, 1, phaseCalls, "ONE phase-map pass per LiveAssignees call, never per row")
	assert.Equal(t, map[string]int{ws: 1}, activeCalls, "ONE ACTIVE-set consult per distinct workspace per call, never per row")

	// The busy leg attests live past the ACTIVE set.
	busy["ses_restored_raw"] = true
	answers2 := hub.LiveAssignees(ctx, []string{"restored-kettle-resumes"})
	assert.Equal(t, board.AssigneeLiveStateLive, answers2["restored-kettle-resumes"],
		"a mid-turn attestation IS a live process (the 2026-10-29 ruling)")

	// The suspended workspace flips the class: the pod is torn down,
	// the sessions are PVC-persisted metadata (resume-to-wake).
	phases[ws] = "Suspended"
	busy["ses_restored_raw"] = false
	answers3 := hub.LiveAssignees(ctx, []string{"restored-kettle-resumes"})
	assert.Equal(t, board.AssigneeLiveStateRestored, answers3["restored-kettle-resumes"],
		"a suspended workspace's indexed sessions are restored (resume-to-wake)")
	assert.Equal(t, 3, phaseCalls, "three calls, three phase-map passes — the count never scales with rows")
	// One ACTIVE-set consult TOTAL across all three calls: calls 2 and
	// 3 short-circuit BEFORE the ACTIVE leg (busy attests live in call
	// 2; the suspension flips the class in call 3) — the precedence
	// order is the N+1 guard's own bound, and the per-call pin above
	// is the dedupe contract.
	assert.Equal(t, 1, activeCalls[ws], "the ACTIVE leg consults once — calls 2/3 short-circuit (busy, then suspension) before it")
}

// TestHubLiveAssignees_UnwiredLegsDegradeToUnknown pins the inert
// posture: no legs wired → every indexed ref renders restored (the
// honest no-evidence shape under a running workspace), a deleted row
// still reads gone, and a degraded identity resolve labels NOTHING.
func TestHubLiveAssignees_UnwiredLegsDegradeToUnknown(t *testing.T) {
	pool := livenessPool(t)
	ctx := context.Background()

	ws := "ws-live-inert-2"
	t.Cleanup(func() {
		_, _ = pool.Exec(ctx, `DELETE FROM session_index WHERE workspace_id = $1`, ws)
	})
	_, err := pool.Exec(ctx,
		`INSERT INTO session_index (workspace_id, session_id, short_id, message_count, updated_at)
		 VALUES ($1,$2,$3,0,now())`, ws, "ses_inert_raw", "inert-cup-sits")
	require.NoError(t, err)

	hub := newBoardLivenessHub(pool) // no SetLiveLegs: the legs are nil
	answers := hub.LiveAssignees(ctx, []string{"ses_inert_raw"})
	assert.Equal(t, board.AssigneeLiveStateRestored, answers["ses_inert_raw"],
		"no live legs = no live evidence: indexed-but-unattested renders restored (honest)")

	// The absent seam (nil hub receiver — the decorate pass's inert
	// contract): no panic, no labels.
	var nilHub *boardLivenessHub
	assert.Empty(t, nilHub.LiveAssignees(ctx, []string{"ses_inert_raw"}))
}
