// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package ssereconnect

// busytruth.go — the busy-truth assertion: B6's current-state-restore
// contract as a typed comparison. Every surface's answer (the
// reconnecting fold, the design-0055 authority projection, a fresh
// GetSnapshot) is compared against the harness's ACTUAL scripted phase;
// any divergence is a typed violation naming the surface, the phase
// truth, and the shape seen.
//
// The violation shapes carry the incident classes:
//
//   - "stale busy after reconnect" — a surface reports busy truth the
//     harness no longer holds (the 2026-12-18 storm shape / the
//     owner-observed opencode staleness);
//   - "idle during live turn" — the live-turn never-idle guard (a
//     mid-turn reconnect must NEVER read idle: the platform seeing
//     idle mid-turn is the wedged-truth class);
//   - "busy after settle" — phantom busy: the settle witness landed,
//     every surface must read idle and STAY idle (no busy
//     resurrection through re-attaches).

import (
	"fmt"

	abiv1 "github.com/lenaxia/llmsafespaces/pkg/abi/v1"
)

// busyTruthViolation is one surface's divergence from the harness's
// actual phase (the born-red pin feeds these directly — see
// ssereconnect_fake_test.go's stale-busy pin).
type busyTruthViolation struct {
	Surface string
	Phase   Phase
	Got     sessionTruth
	Why     string
}

func (v *busyTruthViolation) Error() string {
	return fmt.Sprintf("busy-truth violation on %s: harness phase %s, surface answered status=%s busy=%v streaming=%v inFlight=%d runningTools=%d seq=%d — %s",
		v.Surface, v.Phase, v.Got.status, v.Got.busy, v.Got.streaming, v.Got.inFlight, v.Got.toolRun, v.Got.seq, v.Why)
}

// compareBusyTruth asserts one surface's answer against the harness's
// actual phase. nil == the surface holds CURRENT truth.
func compareBusyTruth(surface string, want Phase, got sessionTruth) *busyTruthViolation {
	if got.seq == 0 {
		return &busyTruthViolation{Surface: surface, Phase: want, Got: got,
			Why: "the surface answered with seq 0 — it never received any truth (a blind surface is a wedge, not an answer)"}
	}
	switch want {
	case PhaseIdle:
		// The settle contract: after the declared witness, idle
		// everywhere — phantom busy is the 2026-08-15 class.
		if got.busy {
			return &busyTruthViolation{Surface: surface, Phase: want, Got: got,
				Why: "busy truth reported after the settle witness landed — phantom busy (no live turn backs it)"}
		}
		if got.status != abiv1.SessionStatus_SESSION_STATUS_IDLE {
			return &busyTruthViolation{Surface: surface, Phase: want, Got: got,
				Why: "status is not idle after the settle witness landed"}
		}
		if got.toolRun > 0 {
			return &busyTruthViolation{Surface: surface, Phase: want, Got: got,
				Why: "a RUNNING tool part survived the settle — the idle fold must clear in-flight parts"}
		}
	case PhaseTurnStream, PhaseToolRunning:
		// The live-turn never-idle guard: a mid-turn reconnect restores
		// CURRENT busy truth, never a stale idle.
		if !got.busy {
			return &busyTruthViolation{Surface: surface, Phase: want, Got: got,
				Why: "the platform reads NOT-busy mid-turn — the stale-idle-after-reconnect shape (the reconnect staleness incident class)"}
		}
		if got.status != abiv1.SessionStatus_SESSION_STATUS_BUSY {
			return &busyTruthViolation{Surface: surface, Phase: want, Got: got,
				Why: "status is not busy mid-turn (busy-from-data must flip the rendered status)"}
		}
		if want == PhaseToolRunning && got.toolRun == 0 {
			return &busyTruthViolation{Surface: surface, Phase: want, Got: got,
				Why: "a tool call is RUNNING mid-turn but no RUNNING tool part is in flight — busy-from-data lost the tool"}
		}
	}
	return nil
}
