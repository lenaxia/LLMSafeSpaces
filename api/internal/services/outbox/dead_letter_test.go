// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package outbox

import (
	"context"
	"encoding/json"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// #2761: delivery retry visibility. A message blocked behind a wedged
// turn was re-served as "attempts: 1" forever. Every pass that ends
// without completion now ages the entry (BlockedPasses, the first
// attempt's stamp), and a cap dead-letters it: parked as error with the
// marker when the pod's ledger does not hold it, marked in place when
// it does (never re-POSTed, never dropped). The hook fires once.

func transientBlip(ctx context.Context, ws, ses string, e Entry) error {
	return Transient(errors.New("context deadline exceeded"))
}

func TestDeliverOne_BlockedPassesAndFirstAttemptAge(t *testing.T) {
	s, _ := newTestService(t)
	ctx := context.Background()
	_, err := s.Accept(ctx, "ws-1", "ses-1", "u1", "cmid-1", "hello", nil)
	require.NoError(t, err)

	require.True(t, s.DeliverOnce(ctx, "ws-1", "ses-1", transientBlip))
	entries := readQueueEntries(t, s, "ws-1", "ses-1")
	require.Len(t, entries, 1)
	first := entries[0].FirstAttemptAt
	assert.False(t, first.IsZero(), "the first stage-out stamps the blocked-since anchor")
	assert.Equal(t, 1, entries[0].BlockedPasses)
	assert.Equal(t, 1, entries[0].TransientFails)
	assert.False(t, entries[0].DeadLetter)

	// Next pass (backoff lapsed): the counter ages, the anchor holds.
	forceDue(t, s, "ws-1", "ses-1")
	require.True(t, s.DeliverOnce(ctx, "ws-1", "ses-1", transientBlip))
	entries = readQueueEntries(t, s, "ws-1", "ses-1")
	assert.Equal(t, 2, entries[0].BlockedPasses)
	assert.Equal(t, first, entries[0].FirstAttemptAt)
}

func TestDeliverOne_BlockedPastMaxAge_DeadLettersOnce(t *testing.T) {
	s, _ := newTestService(t)
	var fired atomic.Int32
	var got Entry
	s.SetOnDeadLetter(func(ws, ses string, e Entry) { fired.Add(1); got = e })
	seedEntry(t, s, Entry{ID: "e1", ClientMessageID: "cmid-e1", UserID: "u1", Text: "hi",
		AcceptedAt: time.Now().UTC(), Status: StatusPending, Attempts: 1, TransientFails: 3, BlockedPasses: 7,
		FirstAttemptAt: time.Now().UTC().Add(-MaxBlockedAge - time.Minute)})

	require.True(t, s.DeliverOnce(context.Background(), "ws-1", "ses-1", transientBlip))
	entries := readQueueEntries(t, s, "ws-1", "ses-1")
	require.Len(t, entries, 1, "dead-lettered, never dropped")
	assert.Equal(t, StatusError, entries[0].Status)
	assert.True(t, entries[0].DeadLetter)
	assert.Contains(t, entries[0].DeadLetterReason, "since the first delivery attempt")
	assert.Equal(t, 8, entries[0].BlockedPasses)
	assert.Equal(t, int32(1), fired.Load())
	assert.Equal(t, "e1", got.ID)

	// The parked entry is inert: no further pass, no second hook.
	assert.False(t, s.DeliverOnce(context.Background(), "ws-1", "ses-1", transientBlip))
	assert.Equal(t, int32(1), fired.Load())

	// Retry re-arms a fresh window: marker and counters cleared.
	require.Equal(t, RetryUpdated, s.Retry(context.Background(), "ws-1", "ses-1", "e1"))
	entries = readQueueEntries(t, s, "ws-1", "ses-1")
	assert.False(t, entries[0].DeadLetter)
	assert.Zero(t, entries[0].BlockedPasses)
	assert.True(t, entries[0].FirstAttemptAt.IsZero())
}

func TestDeliverOne_AttemptCap_DeadLetterMarker(t *testing.T) {
	s, _ := newTestService(t)
	var fired atomic.Int32
	s.SetOnDeadLetter(func(ws, ses string, e Entry) { fired.Add(1) })
	seedEntry(t, s, Entry{ID: "e1", ClientMessageID: "cmid-e1", UserID: "u1", Text: "hi",
		AcceptedAt: time.Now().UTC(), Status: StatusPending, Attempts: MaxAttempts - 1})
	fail := func(ctx context.Context, ws, ses string, e Entry) error { return errors.New("boom") }
	require.True(t, s.DeliverOnce(context.Background(), "ws-1", "ses-1", fail))
	entries := readQueueEntries(t, s, "ws-1", "ses-1")
	require.Len(t, entries, 1)
	assert.Equal(t, StatusError, entries[0].Status)
	assert.True(t, entries[0].DeadLetter)
	assert.Contains(t, entries[0].DeadLetterReason, "delivery attempts failed")
	assert.Equal(t, int32(1), fired.Load())
}

// The ledger still holds the row (agentd owns admission): the cap marks
// the entry but leaves it with the pod — exactly-once means no re-POST
// and no park.
func TestDeliverOne_CapWhileLedgerHolds_MarkedInPlace(t *testing.T) {
	s, _ := newTestService(t)
	shrinkRePoll(t)
	probe, _ := probeFunc(t, map[string]string{"e1|1": LedgerStateLedgered})
	s.SetLedgerProbe(probe)
	var fired atomic.Int32
	s.SetOnDeadLetter(func(ws, ses string, e Entry) { fired.Add(1) })
	seedEntry(t, s, Entry{ID: "e1", ClientMessageID: "cmid-e1", UserID: "u1", Text: "hi",
		AcceptedAt: time.Now().UTC(), Status: StatusPending, Attempts: 1, TransientFails: MaxTransientFailures - 1})

	require.True(t, s.DeliverOnce(context.Background(), "ws-1", "ses-1", transientBlip))
	entries := readQueueEntries(t, s, "ws-1", "ses-1")
	require.Len(t, entries, 1)
	assert.Equal(t, StatusDelivering, entries[0].Status, "the pod still owns it — held, never parked")
	assert.True(t, entries[0].DeadLetter)
	assert.Contains(t, entries[0].DeadLetterReason, "still holds")
	assert.Equal(t, int32(1), fired.Load())

	// The pod admits it later: it completes normally.
	time.Sleep(20 * time.Millisecond)
	ok := func(ctx context.Context, ws, ses string, e Entry) error { return nil }
	require.True(t, s.DeliverOnce(context.Background(), "ws-1", "ses-1", ok))
	assert.Empty(t, readQueueEntries(t, s, "ws-1", "ses-1"))
	assert.Equal(t, int32(1), fired.Load())
}

func TestList_BlockedSinceIsTheHeadsFirstAttempt(t *testing.T) {
	s, mr := newTestService(t)
	head := time.Now().UTC().Add(-20 * time.Minute).Truncate(time.Second)
	seedEntry(t, s, Entry{ID: "e1", Text: "a", AcceptedAt: head, Status: StatusPending, Attempts: 1, FirstAttemptAt: head})
	seedEntry(t, s, Entry{ID: "e2", Text: "b", AcceptedAt: time.Now().UTC(), Status: StatusPending})
	require.NoError(t, mr.Set(lockKey("ws-1", "ses-1"), "lk_other"))
	mr.SetTTL(lockKey("ws-1", "ses-1"), 7*time.Minute)

	entries, err := s.List(context.Background(), "ws-1", "ses-1")
	require.NoError(t, err)
	require.Len(t, entries, 2)
	for _, e := range entries {
		assert.True(t, e.BlockedByInFlight)
		assert.True(t, head.Equal(e.BlockedSince), "every blocked entry carries the session's blocked-since anchor")
	}
}

func seedEntry(t *testing.T, s *Service, e Entry) {
	t.Helper()
	raw, err := json.Marshal(e)
	require.NoError(t, err)
	require.NoError(t, s.client.RPush(context.Background(), qKey("ws-1", "ses-1"), string(raw)).Err())
}

func forceDue(t *testing.T, s *Service, ws, ses string) {
	t.Helper()
	vals, err := s.client.LRange(context.Background(), qKey(ws, ses), 0, -1).Result()
	require.NoError(t, err)
	for i, v := range vals {
		var e Entry
		require.NoError(t, json.Unmarshal([]byte(v), &e))
		e.NextAttemptAt = time.Time{}
		require.NoError(t, s.client.LSet(context.Background(), qKey(ws, ses), int64(i), string(mustMarshal(e))).Err())
	}
}
