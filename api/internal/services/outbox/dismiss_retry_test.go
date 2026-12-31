// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package outbox

// dismiss_retry_test.go — tsk-windy-spectacle-speeds: Dismiss and Retry
// while a delivery is stuck holding the session lock (the #2761 wedge).

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func shortLockWait(t *testing.T) {
	t.Helper()
	oldEvery, oldBudget := sweepLockRetryEvery, sweepLockRetryBudget
	sweepLockRetryEvery, sweepLockRetryBudget = time.Millisecond, 20*time.Millisecond
	t.Cleanup(func() { sweepLockRetryEvery, sweepLockRetryBudget = oldEvery, oldBudget })
}

// stuckDelivery starts a delivery that blocks until release is closed
// and then returns err; it returns once the entry is staged.
func stuckDelivery(t *testing.T, s *Service, ws, ses string, err error) (release func(), done <-chan struct{}, delivering string) {
	t.Helper()
	staged := make(chan string, 1)
	rel := make(chan struct{})
	fin := make(chan struct{})
	go func() {
		defer close(fin)
		s.DeliverOnce(context.Background(), ws, ses, func(_ context.Context, _, _ string, e Entry) error {
			staged <- e.ID
			<-rel
			return err
		})
	}()
	id := <-staged
	var once sync.Once
	return func() { once.Do(func() { close(rel) }) }, fin, id
}

func idsOf(entries []Entry) []string {
	out := make([]string, 0, len(entries))
	for _, e := range entries {
		out = append(out, e.ID)
	}
	return out
}

// Dismissing the entry whose own delivery is stuck: it returns at once
// (marked, handed over), disappears from List, and when the delivery
// fails it is dropped instead of restored for another attempt.
func TestDismiss_EntryOfTheStuckDelivery_PromptNeverRedelivered(t *testing.T) {
	shortLockWait(t)
	s, _ := newTestService(t)
	ctx := context.Background()
	a, _ := s.Accept(ctx, "ws", "ses", "u", "a", "A", nil)
	b, _ := s.Accept(ctx, "ws", "ses", "u", "b", "B", nil)

	release, done, delivering := stuckDelivery(t, s, "ws", "ses", Transient(context.DeadlineExceeded))
	require.Equal(t, a.ID, delivering)

	start := time.Now()
	rep := s.DismissEntry(ctx, "ws", "ses", a.ID)
	require.Less(t, time.Since(start), time.Second, "bounded lock wait")
	assert.Equal(t, DismissMarked, rep.Result)
	assert.True(t, rep.HandedOver, "the agent may hold the staged entry")
	listed, err := s.List(ctx, "ws", "ses")
	require.NoError(t, err)
	assert.Equal(t, []string{b.ID}, idsOf(listed), "the dismissed entry is hidden at once")

	release()
	<-done
	var sent []string
	for i := 0; i < 3; i++ {
		s.DeliverOnce(ctx, "ws", "ses", func(_ context.Context, _, _ string, e Entry) error {
			sent = append(sent, e.ID)
			return nil
		})
	}
	assert.Equal(t, []string{b.ID}, sent, "A never delivers again; B delivers")
	assert.Empty(t, readQueueEntries(t, s, "ws", "ses"))
}

// Dismissing an outbox-only entry waiting behind a stuck delivery:
// returns promptly, never delivers, and the others keep their order.
func TestDismiss_BehindStuckDelivery_NeverDeliversOrderKept(t *testing.T) {
	shortLockWait(t)
	s, _ := newTestService(t)
	ctx := context.Background()
	a, _ := s.Accept(ctx, "ws", "ses", "u", "a", "A", nil)
	b, _ := s.Accept(ctx, "ws", "ses", "u", "b", "B", nil)
	c, _ := s.Accept(ctx, "ws", "ses", "u", "c", "C", nil)

	release, done, _ := stuckDelivery(t, s, "ws", "ses", nil)
	rep := s.DismissEntry(ctx, "ws", "ses", b.ID)
	assert.Equal(t, DismissMarked, rep.Result)
	release()
	<-done

	var sent []string
	for i := 0; i < 3; i++ {
		s.DeliverOnce(ctx, "ws", "ses", func(_ context.Context, _, _ string, e Entry) error {
			sent = append(sent, e.ID)
			return nil
		})
	}
	assert.Equal(t, []string{c.ID}, sent, "B never delivers; C does (A already did)")
	_ = a
}

// An outbox-only entry with the lock free is removed outright and was
// never handed over (no pod leg needed).
func TestDismiss_OutboxOnly_RemovedNotHandedOver(t *testing.T) {
	s, _ := newTestService(t)
	ctx := context.Background()
	a, _ := s.Accept(ctx, "ws", "ses", "u", "a", "A", nil)
	rep := s.DismissEntry(ctx, "ws", "ses", a.ID)
	assert.Equal(t, DismissRemoved, rep.Result)
	assert.False(t, rep.HandedOver)
	assert.Empty(t, readQueueEntries(t, s, "ws", "ses"))
	assert.Equal(t, DismissNotFound, s.Dismiss(ctx, "ws", "ses", a.ID))
}

// An entry an earlier attempt already handed to the agent is reported
// handed over, so the caller withdraws the agent's copy too.
func TestDismiss_AfterAnAttempt_HandedOver(t *testing.T) {
	s, _ := newTestService(t)
	ctx := context.Background()
	a, _ := s.Accept(ctx, "ws", "ses", "u", "a", "A", nil)
	s.DeliverOnce(ctx, "ws", "ses", func(context.Context, string, string, Entry) error {
		return errors.New("ledgered but not admitted")
	})
	rep := s.DismissEntry(ctx, "ws", "ses", a.ID)
	assert.Equal(t, DismissRemoved, rep.Result)
	assert.True(t, rep.HandedOver)
}

// The UI's "failed" entries are pending with a lastError: retry re-arms
// them (attempts, transient count and backoff reset).
func TestRetry_PendingWithLastError_Rearmed(t *testing.T) {
	s, _ := newTestService(t)
	ctx := context.Background()
	a, _ := s.Accept(ctx, "ws", "ses", "u", "a", "A", nil)
	s.DeliverOnce(ctx, "ws", "ses", func(context.Context, string, string, Entry) error {
		return Transient(context.DeadlineExceeded)
	})
	before := readQueueEntries(t, s, "ws", "ses")
	require.Equal(t, StatusPending, before[0].Status)
	require.NotEmpty(t, before[0].LastError)
	require.True(t, before[0].NextAttemptAt.After(time.Now()), "backoff-gated")

	assert.Equal(t, RetryUpdated, s.Retry(ctx, "ws", "ses", a.ID))
	after := readQueueEntries(t, s, "ws", "ses")
	assert.Empty(t, after[0].LastError)
	assert.Zero(t, after[0].TransientFails)
	assert.Zero(t, after[0].Attempts)
	assert.True(t, after[0].NextAttemptAt.IsZero(), "due now")

	delivered := false
	s.DeliverOnce(ctx, "ws", "ses", func(context.Context, string, string, Entry) error {
		delivered = true
		return nil
	})
	assert.True(t, delivered)
}

// Retry behind a delivery that has held the session past StuckAfter
// says the session is stuck (Stop first); a younger hold queues the
// retry; retrying the entry being delivered says so.
func TestRetry_BehindStuckDelivery_States(t *testing.T) {
	shortLockWait(t)
	s, _ := newTestService(t)
	ctx := context.Background()
	a, _ := s.Accept(ctx, "ws", "ses", "u", "a", "A", nil)
	b, _ := s.Accept(ctx, "ws", "ses", "u", "b", "B", nil)
	release, done, _ := stuckDelivery(t, s, "ws", "ses", nil)
	defer func() { release(); <-done }()

	r, _ := s.RetryEntry(ctx, "ws", "ses", a.ID)
	assert.Equal(t, RetryInFlight, r)

	r, _ = s.RetryEntry(ctx, "ws", "ses", b.ID)
	assert.Equal(t, RetryQueued, r, "a young hold queues the retry")

	old := StuckAfter
	StuckAfter = 0
	t.Cleanup(func() { StuckAfter = old })
	r, _ = s.RetryEntry(ctx, "ws", "ses", b.ID)
	assert.Equal(t, RetryBlocked, r, "a long hold is a stuck session")

	r, _ = s.RetryEntry(ctx, "ws", "ses", "ob_missing")
	assert.Equal(t, RetryNotFound, r)
}

// Review r1 (alert-inn-indicates): a delivery racing a dismissal — it
// picks the entry after Dismiss's lock-free read and finishes inside the
// lock wait — must never leave the dismissal reporting "not handed over"
// for a message the agent received (the API would then skip the pod leg
// and answer 204 for a message that runs).
func TestDismiss_ConcurrentWithDelivery_HandedOverWhenDelivered(t *testing.T) {
	for i := 0; i < 300; i++ {
		s, _ := newTestService(t)
		ctx := context.Background()
		a, err := s.Accept(ctx, "ws", "ses", "u", "a", "A", nil)
		require.NoError(t, err)
		var called atomic.Bool
		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			s.DeliverOnce(ctx, "ws", "ses", func(context.Context, string, string, Entry) error {
				called.Store(true)
				return nil
			})
		}()
		var rep DismissReport
		go func() {
			defer wg.Done()
			rep = s.DismissEntry(ctx, "ws", "ses", a.ID)
		}()
		wg.Wait()
		if called.Load() && rep.Result != DismissNotFound {
			require.True(t, rep.HandedOver, "trial %d: delivered to the agent but reported not handed over (%+v)", i, rep)
		}
	}
}
