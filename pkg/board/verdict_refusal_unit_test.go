// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package board

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// tsk-salted-hurdle-covers: the refused-verdict surfaces that need no
// database — the reviewer-facing next step per refusal code, the plain
// notice, the slot-gate condition stated over the gated claims, and the
// strike-exempt SQL fragments.

func TestVerdictRefusalNextStep_DoneGuardNamesTheCriteriaAndTheMove(t *testing.T) {
	got := verdictRefusalNextStep(VerdictApprove, GuardDone, []int{2}, false)
	for _, sub := range []string{"did NOT move to done", "criteria 2 (0-based)", "setCriteriaMet", "claimToken", "approve again", "verdict=fail"} {
		assert.Contains(t, got, sub)
	}
	assert.Contains(t, verdictRefusalNextStep(VerdictApprove, GuardDone, nil, true), "evidenceUrl")
	assert.Contains(t, verdictRefusalNextStep(VerdictFail, GuardPaused, nil, false), "PAUSED")
	assert.Contains(t, verdictRefusalNextStep(VerdictFail, GuardStage, nil, false), "board_read")
	for _, code := range []string{GuardDone, GuardPaused, GuardBackpressure, GuardStage, "other"} {
		assert.NotEmpty(t, verdictRefusalNextStep(VerdictFail, code, nil, false), code)
	}
}

func TestVerdictNotice_PlainOnRefusalSilentOnApply(t *testing.T) {
	assert.Empty(t, VerdictNotice(nil))
	assert.Empty(t, VerdictNotice(&Verdict{Verdict: VerdictFail, Applied: true, Transition: StageInProgress}))
	n := VerdictNotice(&Verdict{Verdict: VerdictFail, Applied: false, Transition: "refused:" + GuardPaused,
		TaskStage: StageInReview, RefusalReason: "the task is paused.", NextStep: "end your turn"})
	require.NotEmpty(t, n)
	for _, sub := range []string{"TRANSITION REFUSED", "applied=false", "refused:" + GuardPaused, "stayed in_review", "move to in_progress did not happen", "Reason: the task is paused.", "Next: end your turn"} {
		assert.Contains(t, n, sub)
	}
	assert.False(t, strings.Contains(n, ".."), "the reason's trailing period is not doubled")
}

func TestSlotGateCondition_VerdictBouncesAreTheExemptOvershoot(t *testing.T) {
	ok := slotGateCondition([]HealthProjectSlots{{ProjectID: "p", WorkerSlots: 1, InUse: 2, VerdictBounces: 1}})
	assert.True(t, ok.OK, "in_use 2 / slots 1 with one exempt bounce claim is healthy")
	bad := slotGateCondition([]HealthProjectSlots{{ProjectID: "p", WorkerSlots: 1, InUse: 3, VerdictBounces: 1}})
	require.False(t, bad.OK, "two GATED claims over one slot is the loud regression")
	require.Len(t, bad.Violations, 1)
	assert.Equal(t, 1, bad.Violations[0].VerdictBounces)
}

func TestAnsweredStrikeFragments_ExemptOnlyTheAnsweredClaim(t *testing.T) {
	assert.Equal(t, `failure_count=failure_count + (CASE WHEN $4::bool THEN 0 ELSE 1 END)`, answeredFailureCountSQL("$4"))
	assert.Contains(t, answeredFailureEpisodeCountSQL("$3"), "WHEN $3::bool THEN 0 WHEN "+failureEpisodeFirstFailure+" THEN 1")
	assert.Contains(t, answeredLastAttemptFailedSQL("$3"), "THEN last_attempt_failed ELSE true")
	assert.Contains(t, answeredLastFailureAtSQL("$3"), "THEN last_failure_at ELSE now()")
	assert.Equal(t, ReclaimReasonVerdictAnswered, reclaimReasonFor(true, ReclaimReasonStaleLease))
	assert.Equal(t, ReclaimReasonStaleLease, reclaimReasonFor(false, ReclaimReasonStaleLease))
}
