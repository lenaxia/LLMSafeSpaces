// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package sessionstate

import (
	"time"

	"go.uber.org/zap"
)

// compact_loop.go — issue #2194 (pi audit F4): the delivery WAL's
// compaction sweep. compact() (ledger.go) always had correct semantics
// and ZERO production callers — the WAL grew for a pod's lifetime and
// boot replay was O(file). The sweep rides the authority's existing
// background loop set (the reconcile watchdog's tick — no new process,
// no new goroutine): every evaluation is a cheap in-memory probe, due
// daily or whenever the WAL crosses the row floor; the tmp+rename
// rewrite runs only when a terminal row is actually past retention. The
// WAL's steady size is in-flight rows + at most retention+cadence of
// terminal outcomes — the boot-replay bound.

const (
	// DeliveryRetention is how long a TERMINAL delivery outcome
	// (turn-ended/failed) stays in the WAL after its last transition:
	// younger outcomes always survive a sweep. In-flight rows
	// (ledgered/admitted/stalled/promoted) are never retention-bound.
	// With the daily evaluation cadence below, a terminal outcome lives
	// retention .. retention+cadence = 24-48h (the audit's band).
	DeliveryRetention = 24 * time.Hour
	// DeliveryCompactSweepEvery is the compaction evaluation interval —
	// the issue's "daily" arm. Evaluation is an O(rows) probe under the
	// ledger lock (the same cost class as the reconcile pass's own row
	// scan on the same tick); the rewrite only runs when the probe
	// finds a droppable row.
	DeliveryCompactSweepEvery = 24 * time.Hour
	// DeliveryCompactRowFloor is the issue's "N-rows threshold" arm: a
	// WAL at or above this row count is evaluated EVERY pass regardless
	// of the daily cadence, so a flood of completed turns compacts
	// within one reconcile cadence instead of waiting for the next day.
	// An all-in-flight flood (rows the sweep cannot drop) stays put —
	// the probe finds nothing droppable and the rewrite never thrashes.
	DeliveryCompactRowFloor = 8192
)

// DeliveryCompactStats is one compaction evaluation's outcome.
type DeliveryCompactStats struct {
	// Swept: the tmp+rename rewrite ran and dropped terminal rows past
	// retention. False = the evaluation was not due, or was due and
	// found nothing droppable (no rewrite, no I/O).
	Swept bool
	// Dropped is the terminal-row count removed by this sweep's
	// rewrite (0 unless Swept).
	Dropped int
	// Err is the rewrite failure — non-nil only when a rewrite was
	// attempted and failed. The WAL is untouched (compact() only swaps
	// the file after a full sync'd rewrite); the failed evaluation does
	// not count as completed, so the next pass retries.
	Err error
}

// DeliveryCompactSweep runs one compaction evaluation: due daily or at
// the row floor (see the constants), it drops terminal delivery rows
// past retention by rewriting the WAL (tmp+fsync+rename — compact()).
// No-op without a ledger (the Admitter-less authority shape). The
// watchdog calls this from the authority's background loop set; safe
// to call directly (tests, ops).
func (a *Authority) DeliveryCompactSweep(now time.Time) DeliveryCompactStats {
	if a.ledger == nil {
		return DeliveryCompactStats{}
	}
	every := a.compactEvery()
	due := now.Sub(time.Unix(0, a.compactSweepAt.Load())) >= every ||
		a.ledger.rowCount() >= a.compactRowFloor()
	if !due {
		return DeliveryCompactStats{}
	}
	cutoff := now.Add(-a.compactRetention())
	if droppable := a.ledger.compactable(cutoff); droppable == 0 {
		// Completed evaluation, nothing to drop: stamp it so the daily
		// arm sleeps a full cadence (the row-floor arm may still force
		// the next one).
		a.compactSweepAt.Store(now.UnixNano())
		return DeliveryCompactStats{}
	} else if err := a.ledger.compact(cutoff, now); err != nil {
		// Leave compactSweepAt untouched: a failed rewrite retries on
		// the next pass (15s), not tomorrow.
		a.compactFailsCum.Add(1)
		if a.logger != nil {
			a.logger.Warn("sessionstate ledger: compaction rewrite failed — WAL untouched, retrying next pass",
				zap.Error(err))
		}
		return DeliveryCompactStats{Err: err}
	} else {
		a.compactSweepAt.Store(now.UnixNano())
		a.compactRowsCum.Add(int64(droppable))
		return DeliveryCompactStats{Swept: true, Dropped: droppable}
	}
}

// compactRetention is the effective terminal-outcome retention.
func (a *Authority) compactRetention() time.Duration {
	if v := a.compactRetentionVal.Load(); v > 0 {
		return time.Duration(v)
	}
	return DeliveryRetention
}

// compactEvery is the effective evaluation cadence.
func (a *Authority) compactEvery() time.Duration {
	if v := a.compactEveryVal.Load(); v > 0 {
		return time.Duration(v)
	}
	return DeliveryCompactSweepEvery
}

// compactRowFloor is the effective row-count threshold.
func (a *Authority) compactRowFloor() int {
	if v := a.compactFloorVal.Load(); v > 0 {
		return int(v)
	}
	return DeliveryCompactRowFloor
}

// SetDeliveryCompactionForTest swaps the sweep's knobs (zero restores
// that knob's default). The born-red pins shrink retention and the
// cadence to sub-tick values; the row-floor pin sets the threshold low.
func (a *Authority) SetDeliveryCompactionForTest(retention, every time.Duration, rowFloor int) {
	a.compactRetentionVal.Store(int64(retention))
	a.compactEveryVal.Store(int64(every))
	a.compactFloorVal.Store(int64(rowFloor))
}
