// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package sessionstate

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// --- issue #2194 (pi audit F4): the delivery-WAL compaction sweep ------
//
// compact() always worked; nothing called it. These pins hold the WIRING:
// the sweep compacts on its cadence, drops only terminal-past-retention
// rows, keeps the boot-replay set bounded, and gates on time/row-floor.

// compactAuthority builds an authority with a live ledger (Admitter
// wired) on a fresh platform dir.
func compactAuthority(t *testing.T) *Authority {
	t.Helper()
	a, err := New(Config{
		PlatformDir: t.TempDir(),
		Parser:      &reconcileNopParser{},
		Passwords:   []string{"pw"},
		Admitter:    &fakeAdmitter{},
		FastCursor:  true,
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = a.Close() })
	return a
}

// backdateTerminal moves a row's UpdatedAt into the deep past (past the
// default 24h retention) — the aged-outcome shape a long-lived pod
// accumulates.
func backdateTerminal(t *testing.T, a *Authority, entryID string, age time.Duration) {
	t.Helper()
	a.ledger.mu.Lock()
	defer a.ledger.mu.Unlock()
	rec, ok := a.ledger.rows[ledgerKey{EntryID: entryID, Attempt: 1}]
	require.True(t, ok, "row %s exists", entryID)
	rec.UpdatedAt = rec.UpdatedAt.Add(-age)
}

// walRowLines counts the ledger WAL's non-empty lines (header + records)
// — literally what the next boot's replay reads. "\n"-terminated line
// counting, NOT token counting: a record's text may contain spaces.
func walRowLines(t *testing.T, path string) int {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(path, "ledger.wal"))
	require.NoError(t, err)
	n := 0
	for _, line := range strings.Split(string(data), "\n") {
		if strings.TrimSpace(line) != "" {
			n++
		}
	}
	return n
}

// TestDeliveryCompactSweep_BornRedPin is the #2194 born-red pin: a
// ledger holding terminal rows past retention compacts to the recent
// set on the next sweep — the reopened WAL (the boot replay's input)
// carries only the live + in-retention rows.
func TestDeliveryCompactSweep_BornRedPin(t *testing.T) {
	a := compactAuthority(t)
	now := time.Now()

	seedRow(t, a, "s1", "e-aged", "m1", LedgerStatePromoted)
	require.NoError(t, a.ledger.markTurnEnded("s1"))
	seedRow(t, a, "s1", "e-recent", "m2", LedgerStatePromoted)
	require.NoError(t, a.ledger.markTurnEnded("s1"))
	seedRow(t, a, "s1", "e-live", "m3", LedgerStateAdmitted)
	backdateTerminal(t, a, "e-aged", 48*time.Hour) // terminal 2 days ago

	stats := a.DeliveryCompactSweep(now)
	require.NoError(t, stats.Err)
	assert.True(t, stats.Swept, "the next sweep compacts the aged terminal row")
	assert.Equal(t, 1, stats.Dropped)

	// The boot-replay bound: the file the next boot replays is the
	// recent set — header + recent-terminal + live, not the aged row.
	assert.Equal(t, 3, walRowLines(t, a.PlatformDir()))

	l2, err := openDeliveryLedger(filepath.Join(a.PlatformDir(), "ledger.wal"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = l2.close() })
	_, aged := l2.status("e-aged", 1)
	assert.False(t, aged, "aged terminal row is gone from the replayed WAL")
	for _, keep := range []string{"e-recent", "e-live"} {
		_, ok := l2.status(keep, 1)
		assert.True(t, ok, "%s survives compaction", keep)
	}

	m := a.Metrics()
	assert.Equal(t, int64(1), m.DeliveryCompactRows, "Metrics carries the cumulative drop count")
}

// TestDeliveryCompactSweep_CadenceGate: a completed evaluation sleeps a
// full cadence before the next (the daily arm); an immediate re-sweep
// is not due even with droppable rows.
func TestDeliveryCompactSweep_CadenceGate(t *testing.T) {
	a := compactAuthority(t)
	now := time.Now()

	seedRow(t, a, "s1", "e-aged", "", LedgerStateLedgered)
	require.NoError(t, a.ledger.markFailed("e-aged", 1, "boom"))
	backdateTerminal(t, a, "e-aged", 48*time.Hour)

	first := a.DeliveryCompactSweep(now)
	require.NoError(t, first.Err)
	require.True(t, first.Swept)

	// Same instant's next tick: not due — no rewrite, no probe work.
	again := a.DeliveryCompactSweep(now.Add(time.Second))
	assert.False(t, again.Swept, "inside the cadence window the sweep sleeps")

	// The daily arm re-arms: past the cadence, a re-aged row compacts.
	seedRow(t, a, "s1", "e-aged2", "", LedgerStateLedgered)
	require.NoError(t, a.ledger.markFailed("e-aged2", 1, "boom"))
	backdateTerminal(t, a, "e-aged2", 48*time.Hour)
	nextDay := a.DeliveryCompactSweep(now.Add(DeliveryCompactSweepEvery + time.Minute))
	require.NoError(t, nextDay.Err)
	assert.True(t, nextDay.Swept, "the next day's evaluation compacts")
	assert.Equal(t, 1, nextDay.Dropped)
}

// TestDeliveryCompactSweep_RowFloorArm: the N-rows threshold forces an
// evaluation EVERY pass — a turn flood compacts inside the cadence
// window, not at the next daily sweep.
func TestDeliveryCompactSweep_RowFloorArm(t *testing.T) {
	a := compactAuthority(t)
	a.SetDeliveryCompactionForTest(DeliveryRetention, DeliveryCompactSweepEvery, 2)
	now := time.Now()

	seedRow(t, a, "s1", "e-live", "m1", LedgerStateAdmitted)
	seedRow(t, a, "s1", "e-live2", "m2", LedgerStateAdmitted)
	// First evaluation: due (boot), nothing droppable — stamps the clock.
	idle := a.DeliveryCompactSweep(now)
	require.NoError(t, idle.Err)
	assert.False(t, idle.Swept)

	// Terminal-age one row PAST retention: still 2 rows = at the floor,
	// so the very next tick evaluates despite the fresh stamp.
	seedRow(t, a, "s1", "e-aged", "m3", LedgerStatePromoted)
	require.NoError(t, a.ledger.markTurnEnded("s1"))
	backdateTerminal(t, a, "e-aged", 48*time.Hour)

	flood := a.DeliveryCompactSweep(now.Add(time.Second))
	require.NoError(t, flood.Err)
	assert.True(t, flood.Swept, "the row floor forces an evaluation inside the cadence window")
	assert.Equal(t, 1, flood.Dropped)
}

// TestDeliveryCompactSweep_NoLedgerNoop: the Admitter-less authority
// (sidecar/no-ledger shape) sweeps nothing and never panics.
func TestDeliveryCompactSweep_NoLedgerNoop(t *testing.T) {
	a, err := New(Config{
		PlatformDir: t.TempDir(),
		Parser:      &reconcileNopParser{},
		Passwords:   []string{"pw"},
		FastCursor:  true,
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = a.Close() })

	stats := a.DeliveryCompactSweep(time.Now())
	assert.False(t, stats.Swept)
	assert.Zero(t, stats.Dropped)
	assert.NoError(t, stats.Err)
}

// TestDeliveryCompactSweep_FailureRetriesNextPass (#2194 review r0):
// the failure contract — the error surfaces, the fails counter bumps,
// the daily clock stays UNSTAMPED (the next pass retries in ~15s, not
// tomorrow), and the WAL is untouched (the row survives in memory AND
// on disk until the retry lands).
func TestDeliveryCompactSweep_FailureRetriesNextPass(t *testing.T) {
	a := compactAuthority(t)
	now := time.Now()

	seedRow(t, a, "s1", "e-aged", "m1", LedgerStatePromoted)
	require.NoError(t, a.ledger.markTurnEnded("s1"))
	backdateTerminal(t, a, "e-aged", 48*time.Hour)

	// Fault the rewrite at the tmp open: <wal>.compact pre-exists as a
	// directory, so OpenFile fails before any mutation.
	require.NoError(t, os.Mkdir(filepath.Join(a.PlatformDir(), "ledger.wal.compact"), 0o750))

	failed := a.DeliveryCompactSweep(now)
	require.Error(t, failed.Err)
	assert.False(t, failed.Swept)
	assert.Zero(t, failed.Dropped)
	assert.Equal(t, int64(1), a.Metrics().DeliveryCompactFails, "the fails counter carries the retry signal")
	assert.Equal(t, 5, walRowLines(t, a.PlatformDir()), "the WAL is untouched (header + the row's four appends: ledgered, admitted, promoted, turn-ended)")

	// The failed evaluation never stamped the clock: one second later —
	// deep inside the daily cadence — the sweep is still due and the
	// retry succeeds.
	require.NoError(t, os.Remove(filepath.Join(a.PlatformDir(), "ledger.wal.compact")))
	retry := a.DeliveryCompactSweep(now.Add(time.Second))
	require.NoError(t, retry.Err)
	assert.True(t, retry.Swept, "the retry fires inside the cadence window")
	assert.Equal(t, 1, retry.Dropped)
	assert.Equal(t, int64(1), a.Metrics().DeliveryCompactRows, "the retry's drop counts")
}

// TestDeliveryLedger_CompactAtomicity (#2194 review r0): a mid-rewrite
// failure must not shrink the in-memory set — the rows stay claimed
// (redelivery still dedupes) and the WAL keeps them, so the next sweep
// re-drops them; only a durable swap deletes.
func TestDeliveryLedger_CompactAtomicity(t *testing.T) {
	path := ledgerPath(t)
	l := openLedgerForTest(t, path)
	_, _, _ = l.ledger("s1", "old", 1, []string{"x"}, "")
	require.NoError(t, l.markAdmitted("old", 1, "m"))
	require.NoError(t, l.markPromoted("old", 1, "m"))
	require.NoError(t, l.markTurnEnded("s1"))

	// Fault the rename step (after the rewrite is written+synced):
	// the swap fails, the durable truth is unchanged.
	l.renameFn = func(old, new string) error { return errors.New("injected rename failure") }
	err := l.compact(time.Now().Add(time.Hour), time.Now())
	require.Error(t, err)

	_, ok := l.status("old", 1)
	assert.True(t, ok, "memory keeps the row — the failed rewrite dropped nothing")
	_, created, err := l.ledger("s1", "old", 1, []string{"redelivery"}, "")
	require.NoError(t, err)
	assert.False(t, created, "in-memory dedupe still claims the entry (no re-admission window)")

	// The WAL (the durable truth) keeps the row too.
	l2 := openLedgerForTest(t, path)
	_, walOK := l2.status("old", 1)
	assert.True(t, walOK, "the WAL keeps the row across the failed rewrite")

	// Heal: the next successful compact deletes for real.
	l.renameFn = os.Rename
	require.NoError(t, l.compact(time.Now().Add(time.Hour), time.Now()))
	_, gone := l.status("old", 1)
	assert.False(t, gone, "the durable swap deletes")
	l3 := openLedgerForTest(t, path)
	_, walGone := l3.status("old", 1)
	assert.False(t, walGone, "and the WAL drops it")

	// Post-swap append leg (#2194 review r1): the handle compact()
	// swapped in must BE the durable WAL — an append after the swap
	// replays in a freshly-opened ledger (I9 ack durability; a stale
	// handle on the unlinked old inode would drop the acked entry
	// from the file).
	_, created, aerr := l.ledger("s1", "post-swap", 1, []string{"after"}, "")
	require.NoError(t, aerr)
	require.True(t, created)
	l4 := openLedgerForTest(t, path)
	got, replayed := l4.status("post-swap", 1)
	require.True(t, replayed, "the post-swap append landed in the durable WAL")
	assert.Equal(t, "after", got.Text)
}
