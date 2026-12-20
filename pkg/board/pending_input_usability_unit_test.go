// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package board

// pending_input_usability_unit_test.go — the pending-input self-freeze
// usability pins (tsk-smooth-myriad-remembers, the 2026-12-16 live
// diagnosis): a worker's own flag-op froze its routes and NONE of the
// clear paths was discoverable from the frozen state without reading
// pkg/board/stage.go. The usability contract, pinned at the pure seam
// (unit-speed, no DB — the DB-arbitration shapes ride the integration
// pins in pending_input_self_freeze_integration_test.go, wired into the
// CI board-generation-suite filter):
//
//   1. THE DISCOVERABILITY PIN — the frozen state surfaces the exit:
//      a flagged row's read edge carries pendingInputExit naming both
//      clear paths (the setter's in-place retraction; the manager-grade
//      claim-token-less moves), and every frozen-route refusal names
//      them too. Pre-fix this pin is RED: the field did not exist and
//      the refusals named nothing.
//   2. THE RETAINED RESUME PATH — the setter's retraction predicate:
//      a worker-set flag (pending_origin='worker') with the live claim
//      token and a same-stage move is the setter's own un-freeze route.
//      Pre-fix RED: no retraction existed (the exit denial was
//      unconditional).
//   3. THE ORIGIN PROVENANCE — the flag-op stamps who set it (worker
//      surface → 'worker', every other surface → 'manager'), so the
//      retraction stays scoped to the worker's OWN questions and the
//      manager/human parks keep their manager-only exits. Pre-fix RED:
//      every set stamped 'worker'.

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestPendingInputExitProse_NamesTheClearPaths(t *testing.T) {
	for _, needle := range []string{
		"retraction",       // the setter's in-place clear
		"claim token",      // the live-token requirement on both paths
		"board_move_stage", // the wire verb both paths ride
		StageInProgress,    // the same-stage retraction + the resume re-claim exit
		StageBacklog,       // the re-queue exit
		"pendingInputExit", // the read-edge field the prose renders in (self-naming)
	} {
		assert.Contains(t, pendingInputExitProse, needle,
			"the frozen state's exit prose must name the clear path element %q — the 2026-12-16 freeze cost multiple turns because nothing named them", needle)
	}
}

func TestDecoratePendingInputExit_PopulatesOnlyFlaggedRows(t *testing.T) {
	flagged := &Task{Stage: StageInProgress, PendingInput: true}
	decoratePendingInputExit(flagged)
	assert.NotEmpty(t, flagged.PendingInputExit, "a flagged row's read edge names the exit — the discoverability pin")
	assert.True(t, strings.Contains(flagged.PendingInputExit, StageInProgress) &&
		strings.Contains(flagged.PendingInputExit, StageBacklog),
		"the exit prose names both manager exit targets")

	live := &Task{Stage: StageInProgress, PendingInput: false, PendingInputExit: "stale"}
	decoratePendingInputExit(live)
	assert.Empty(t, live.PendingInputExit, "an unflagged row carries no exit prose (and a stale one is cleared — the read edge is the truth)")
}

func TestPendingInputFrozenRefusal_NamesThePaths(t *testing.T) {
	d := pendingInputFrozenRefusal(StageInReview, StageDone)
	for _, needle := range []string{
		"pending_input",               // names the flag as the freeze's cause
		"retraction",                  // the setter's in-place clear
		StageInProgress, StageBacklog, // the manager exits
		"pendingInputExit",              // the read edge where the full prose lives
		StageInReview + "→" + StageDone, // the refused pair, still named
	} {
		assert.Contains(t, d, needle,
			"the frozen-route refusal must name the clear-path element %q — the pre-fix refusal ('not enumerated in the machine') named nothing and cost the discovery turns", needle)
	}
}

func TestPendingInputWorkerExitRefusal_NamesThePaths(t *testing.T) {
	for _, needle := range []string{
		"retraction",                  // the setter's in-place clear
		StageInProgress, StageBacklog, // the manager exits
		"claim", // the token-less manager move + the live-token retraction
	} {
		assert.Contains(t, pendingInputWorkerExitRefusalDetail, needle,
			"the worker exit refusal must name the clear-path element %q", needle)
	}
}

func TestPendingInputRetractTokenRefusal_NamesThePath(t *testing.T) {
	assert.Contains(t, pendingInputRetractTokenRefusalDetail, "live claim token",
		"the retraction's token refusal names the retained capability")
	assert.Contains(t, pendingInputRetractTokenRefusalDetail, "board_read",
		"the retraction's token refusal names the re-read")
}

func TestPendingFlagOriginForSurface(t *testing.T) {
	assert.Equal(t, PendingOriginWorker, pendingFlagOriginForSurface(SurfaceAgent),
		"the worker surface's own flag-op stamps 'worker' — the setter's retraction is scoped to it")
	assert.Equal(t, PendingOriginManager, pendingFlagOriginForSurface(SurfaceAgentManager),
		"a manager-grade set stamps 'manager' — the manager's park keeps its manager-only exits")
	assert.Equal(t, PendingOriginManager, pendingFlagOriginForSurface(SurfaceREST),
		"a REST/UI (human) set stamps 'manager' — the human's park keeps its manager-only exits")
}

func TestRetractionEligible_ScopedToTheSetter(t *testing.T) {
	workerOrigin := "worker"
	managerOrigin := "manager"
	token := "tok-setter"

	base := &Task{
		ID: "t1", Stage: StageInProgress, PendingInput: true,
		PendingOrigin: &workerOrigin, ClaimToken: token,
	}
	setter := Actor{Surface: SurfaceAgent, ClaimToken: token}

	assert.True(t, retractionEligible(base, setter, StageInProgress),
		"the setter's same-stage move IS the retraction — the retained resume path")

	// The scope walls, each alone must disqualify:
	managerSet := *base
	managerSet.PendingOrigin = &managerOrigin
	assert.False(t, retractionEligible(&managerSet, setter, StageInProgress),
		"a manager-set flag is not the worker's to retract (the manager's park keeps its exits)")

	staleToken := *base
	staleToken.ClaimToken = "tok-other"
	assert.False(t, retractionEligible(&staleToken, setter, StageInProgress),
		"a stale/foreign token is not the setter's retained capability")

	assert.False(t, retractionEligible(base, setter, StageBacklog),
		"the re-queue exit stays a manager decision — never the retraction")

	mgr := Actor{Surface: SurfaceAgentManager, ClaimToken: token}
	assert.False(t, retractionEligible(base, mgr, StageInProgress),
		"the manager surface keeps its enumerated exits — the retraction is the worker surface's route")

	notoken := Actor{Surface: SurfaceAgent, ClaimToken: ""}
	assert.False(t, retractionEligible(base, notoken, StageInProgress),
		"a token-less worker-surface call is the manager-grade move, not a retraction")

	// THE REVIEW-STAGE PARK (the 2026-12-16 incident's own shape): the
	// forward exit cleared the claim BEFORE the flag rode — no token
	// exists to match, so the token requirement dissolves there (the
	// undo is the worker surface's same-stage move, whatever token the
	// caller still holds — the stale charter token or none).
	reviewPark := *base
	reviewPark.Stage = StageInReview
	reviewPark.ClaimToken = ""
	assert.True(t, retractionEligible(&reviewPark, setter, StageInReview),
		"the review-stage park is the incident's own shape — the undo cannot demand a token the row no longer has")
	assert.True(t, retractionEligible(&reviewPark, notoken, StageInReview),
		"the token-less review park retracts with a token-less worker call too — the authority is the surface + the setter class")
	managerSetReview := reviewPark
	managerSetReview.PendingOrigin = &managerOrigin
	assert.False(t, retractionEligible(&managerSetReview, setter, StageInReview),
		"a manager-set review park is still not the worker's to retract")

	// THE AUTHORSHIP WALL (the §4.2 boundary at the retraction edge):
	// the coupling's composed reason — the sweep's pending-permission
	// raise, the composer's stable prefix — is the PLATFORM's wait on
	// the worker's session, never the worker's retractable ask (the
	// sweep's own resume arm is its path back). The worker-authored
	// shapes retract: the flag-op's bare raise (wait_reason NULL — the
	// base) and the worker's declared wait (prose that never carries
	// the prefix).
	couplingRaised := *base
	couplingRaised.WaitReason = pendingWaitReasonPrefix + " 1 pending permission, 0 pending questions"
	assert.False(t, retractionEligible(&couplingRaised, setter, StageInProgress),
		"the sweep-raised wait is the platform's authority — the retraction's authorship wall refuses it (the #1832 self-exit contract holds)")
	declaredWait := *base
	declaredWait.WaitReason = "awaiting the human's scope call"
	assert.True(t, retractionEligible(&declaredWait, setter, StageInProgress),
		"the worker's own declared wait (never composer-prefixed) stays retractable — the wait-op must not freeze its declarer's routes")

	flagless := *base
	flagless.PendingInput = false
	assert.False(t, retractionEligible(&flagless, setter, StageInProgress),
		"no flag, no retraction — the ordinary machine is untouched")
}
