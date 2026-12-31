// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package sessionstate

// held_admission_test.go — tsk-level-seasoning-seizes: ErrAdmissionHeld
// keeps a row LEDGERED (the outbox keeps its entry) for as long as the
// harness holds the message without persisting it. A held attempt never
// spends the ladder, and the sweep's admission deadline never fails a
// held row.

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// heldAdmitter answers ErrAdmissionHeld for the first `held` calls,
// then admits.
type heldAdmitter struct {
	mu    sync.Mutex
	held  int
	calls int
}

func (a *heldAdmitter) Admit(context.Context, string, string, string, string, time.Time) (string, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.calls++
	if a.calls <= a.held {
		return "", fmt.Errorf("%w (queued in pi)", ErrAdmissionHeld)
	}
	return "entry-user-1", nil
}

func fastHeldRetry(t *testing.T) {
	t.Helper()
	prevMin, prevMax := HeldRetryBackoff, HeldRetryMaxBackoff
	HeldRetryBackoff, HeldRetryMaxBackoff = time.Millisecond, 2*time.Millisecond
	t.Cleanup(func() { HeldRetryBackoff, HeldRetryMaxBackoff = prevMin, prevMax })
}

func TestDriveAdmission_HeldNeverSpendsTheLadder(t *testing.T) {
	fastHeldRetry(t)
	l := openLedgerForTest(t, ledgerPath(t))
	adm := &heldAdmitter{held: 4 * admissionAttempts}
	d := newDeliveryDriver(l, adm, Config{Passwords: []string{"pw"}}, nil)
	_, _, err := l.ledger("s1", "ob_held", 1, []string{"status"}, "")
	require.NoError(t, err)

	d.driveAdmission("s1", "ob_held", 1, "status", "")

	rec, ok := l.status("ob_held", 1)
	require.True(t, ok)
	require.Equal(t, LedgerStateAdmitted, rec.State, "a held row admits once the message persists; it is never failed")
	require.Equal(t, "entry-user-1", rec.MessageID)
	l.mu.Lock()
	require.Empty(t, l.held, "the held mark clears when the driver exits")
	l.mu.Unlock()
}

func TestDriveAdmission_HeldPastHorizonFails(t *testing.T) {
	fastHeldRetry(t)
	prev := HeldMaxAge
	HeldMaxAge = 20 * time.Millisecond
	t.Cleanup(func() { HeldMaxAge = prev })
	l := openLedgerForTest(t, ledgerPath(t))
	d := newDeliveryDriver(l, &heldAdmitter{held: 1 << 30}, Config{Passwords: []string{"pw"}}, nil)
	_, _, err := l.ledger("s1", "ob_old", 1, []string{"status"}, "")
	require.NoError(t, err)

	d.driveAdmission("s1", "ob_old", 1, "status", "")

	rec, _ := l.status("ob_old", 1)
	require.Equal(t, LedgerStateFailed, rec.State, "past the horizon the row fails, and the outbox re-arms it")
}

// After an abort the session is idle (turn ended) while pi still holds
// the message in its queue: the sweep must not fail the held row.
func TestLedgerSweep_HeldRowSurvivesTheAdmissionDeadline(t *testing.T) {
	l := openLedgerForTest(t, ledgerPath(t))
	_, _, err := l.ledger("s1", "ob_held", 1, []string{"status"}, "")
	require.NoError(t, err)
	_, _, err = l.ledger("s1", "ob_lost", 1, []string{"other"}, "")
	require.NoError(t, err)
	l.setHeld("ob_held", 1, true)

	_, _, failed := l.sweepSession("s1", nil, nil, true, time.Now().Add(time.Hour))
	require.Equal(t, 1, failed)
	held, _ := l.status("ob_held", 1)
	require.Equal(t, LedgerStateLedgered, held.State, "a held row is never swept to FAILED")
	lost, _ := l.status("ob_lost", 1)
	require.Equal(t, LedgerStateFailed, lost.State, "a row with no live driver still meets its deadline")
}

// A held driver must not outlive its authority: close stops the
// re-drive and leaves the row LEDGERED for the next boot's replay.
func TestDriveAdmission_CloseStopsHeldDriver(t *testing.T) {
	prevMin, prevMax := HeldRetryBackoff, HeldRetryMaxBackoff
	HeldRetryBackoff, HeldRetryMaxBackoff = time.Hour, time.Hour
	t.Cleanup(func() { HeldRetryBackoff, HeldRetryMaxBackoff = prevMin, prevMax })
	l := openLedgerForTest(t, ledgerPath(t))
	d := newDeliveryDriver(l, &heldAdmitter{held: 1 << 30}, Config{Passwords: []string{"pw"}}, nil)
	_, _, err := l.ledger("s1", "ob_stop", 1, []string{"status"}, "")
	require.NoError(t, err)

	done := make(chan struct{})
	go func() { d.driveAdmission("s1", "ob_stop", 1, "status", ""); close(done) }()
	require.Eventually(t, func() bool {
		l.mu.Lock()
		defer l.mu.Unlock()
		return l.held[ledgerKey{EntryID: "ob_stop", Attempt: 1}]
	}, 5*time.Second, 5*time.Millisecond)
	d.close()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("close must stop the held re-drive")
	}
	rec, _ := l.status("ob_stop", 1)
	require.Equal(t, LedgerStateLedgered, rec.State)
}
