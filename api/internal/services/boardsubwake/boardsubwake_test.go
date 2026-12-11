// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package boardsubwake

// boardsubwake_test.go — the outbox store's pins over miniredis:
// the Lua single-insert mint deduped across ALL statuses (a terminal
// record blocks re-mint — the duplicate-event pin's store-side belt),
// the atomic ack/drop/book transitions, the pure backoff schedule, and
// the TTL expiry.

import (
	"context"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/go-redis/redis/v8"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func newTestService(t *testing.T) *Service {
	t.Helper()
	mr := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = client.Close() })
	return New(client)
}

func sampleRecord(subscriber, eventID string) Record {
	return Record{
		Key:           RecordKey(subscriber, eventID),
		Subscriber:    subscriber,
		EventID:       eventID,
		Event:         "stage_changed",
		EntityKind:    "task",
		EntityID:      "task-1",
		EntityShortID: "tsk-one",
		From:          "in_progress",
		To:            "in_review",
		WorkspaceID:   "ws-1",
		ProjectID:     "prj-1",
		OwnerUserID:   "user-1",
		Status:        StatusPending,
		// Relative to the test clock: the fixture's "fresh" record must
		// stay inside the 24h TTL window forever (a fixed date is a time
		// bomb — the record went stale once real time passed it, reddening
		// TestExpireDue on every later run).
		CreatedAt: time.Now().UTC().Truncate(time.Millisecond),
	}
}

// THE DEDUP PIN: a record in ANY status blocks re-mint — pending
// blocks (the redelivered event id), and a TERMINAL record blocks
// (which is what makes "a redelivered event id produces one wake"
// hold past delivery).
func TestMint_DedupAcrossAllStatuses(t *testing.T) {
	s := newTestService(t)
	ctx := context.Background()

	created, err := s.Mint(ctx, "ws-1", sampleRecord("ses-a", "evt-1"))
	require.NoError(t, err)
	assert.True(t, created, "the first emission mints")

	created, err = s.Mint(ctx, "ws-1", sampleRecord("ses-a", "evt-1"))
	require.NoError(t, err)
	assert.False(t, created, "the duplicate emission (pending record) is a single-insert no-op")

	// A different subscriber for the same event mints its own record.
	created, err = s.Mint(ctx, "ws-1", sampleRecord("ses-b", "evt-1"))
	require.NoError(t, err)
	assert.True(t, created)

	// Deliver, then re-mint: the terminal record still blocks.
	done, err := s.Ack(ctx, "ws-1", RecordKey("ses-a", "evt-1"))
	require.NoError(t, err)
	assert.True(t, done)
	created, err = s.Mint(ctx, "ws-1", sampleRecord("ses-a", "evt-1"))
	require.NoError(t, err)
	assert.False(t, created, "a DELIVERED record blocks re-mint — the terminal belt")

	// The dead-subscriber drop terminalizes; re-mint still blocked.
	dropped, err := s.Drop(ctx, "ws-1", RecordKey("ses-b", "evt-1"), DropDeadSubscriber)
	require.NoError(t, err)
	assert.True(t, dropped)
	created, err = s.Mint(ctx, "ws-1", sampleRecord("ses-b", "evt-1"))
	require.NoError(t, err)
	assert.False(t, created, "an EXPIRED record blocks re-mint")

	// Malformed records refuse loudly.
	_, err = s.Mint(ctx, "ws-1", Record{Key: "mismatched", Subscriber: "ses-a", EventID: "evt-x", Status: StatusPending, CreatedAt: time.Now()})
	assert.ErrorIs(t, err, ErrInvalid, "the key must be {subscriber}:{eventID}")
}

func TestAck_OnlyPendingTransitions(t *testing.T) {
	s := newTestService(t)
	ctx := context.Background()
	mustMint(t, s, ctx, "ws-1", sampleRecord("ses-a", "evt-1"))

	done, err := s.Ack(ctx, "ws-1", RecordKey("ses-a", "evt-1"))
	require.NoError(t, err)
	assert.True(t, done)
	recs, err := s.List(ctx, "ws-1")
	require.NoError(t, err)
	require.Len(t, recs, 1)
	assert.Equal(t, StatusDelivered, recs[0].Status)
	assert.True(t, recs[0].Channel.Delivered && recs[0].Channel.Acked)

	// Acking a terminal record is a no-op.
	done, err = s.Ack(ctx, "ws-1", RecordKey("ses-a", "evt-1"))
	require.NoError(t, err)
	assert.False(t, done)

	// Acking an absent record is a no-op.
	done, err = s.Ack(ctx, "ws-1", RecordKey("ses-a", "evt-absent"))
	require.NoError(t, err)
	assert.False(t, done)
}

func TestBook_And_BackoffSchedule(t *testing.T) {
	s := newTestService(t)
	ctx := context.Background()
	mustMint(t, s, ctx, "ws-1", sampleRecord("ses-a", "evt-1"))

	require.NoError(t, s.Book(ctx, "ws-1", RecordKey("ses-a", "evt-1"), AttemptResult{
		Attempts: 1, LastAttemptAt: time.Now(), LastError: "HTTP 503", NextAttemptAt: time.Now().Add(NextBackoff(1)),
	}))
	recs, err := s.ListPending(ctx, "ws-1")
	require.NoError(t, err)
	require.Len(t, recs, 1)
	assert.Equal(t, 1, recs[0].Channel.Attempts)
	assert.Equal(t, "HTTP 503", recs[0].Channel.LastError)
	assert.False(t, recs[0].Channel.NextAttemptAt.IsZero())

	// Booking onto a terminal record is a no-op (a delivered record
	// cannot be resurrected by a late attempt result).
	_, err = s.Ack(ctx, "ws-1", RecordKey("ses-a", "evt-1"))
	require.NoError(t, err)
	require.NoError(t, s.Book(ctx, "ws-1", RecordKey("ses-a", "evt-1"), AttemptResult{Attempts: 2}))
	recs, err = s.List(ctx, "ws-1")
	require.NoError(t, err)
	require.Len(t, recs, 1)
	assert.Equal(t, 1, recs[0].Channel.Attempts, "the late booking did not land")

	// The pure schedule: 1m × 2^(n-1), cap 15m.
	assert.Equal(t, time.Minute, NextBackoff(1))
	assert.Equal(t, 2*time.Minute, NextBackoff(2))
	assert.Equal(t, 4*time.Minute, NextBackoff(3))
	assert.Equal(t, 8*time.Minute, NextBackoff(4))
	assert.Equal(t, 15*time.Minute, NextBackoff(5))
	assert.Equal(t, 15*time.Minute, NextBackoff(10))
	assert.Equal(t, 15*time.Minute, NextBackoff(1000))
	assert.Equal(t, time.Minute, NextBackoff(0))
}

func TestExpireDue_TerminalizesLoudRecords(t *testing.T) {
	s := newTestService(t)
	ctx := context.Background()

	old := sampleRecord("ses-a", "evt-old")
	old.CreatedAt = time.Now().UTC().Add(-25 * time.Hour) // past TTL
	mustMint(t, s, ctx, "ws-1", old)
	fresh := sampleRecord("ses-a", "evt-fresh")
	mustMint(t, s, ctx, "ws-1", fresh)

	expired, err := s.ExpireDue(ctx, "ws-1", time.Now().UTC())
	require.NoError(t, err)
	require.Len(t, expired, 1, "only the past-TTL record expired")
	assert.Equal(t, "evt-old", expired[0].EventID)
	assert.Equal(t, DropTTL, expired[0].Drop)

	// The expiry is idempotent (the flip is atomic).
	expired, err = s.ExpireDue(ctx, "ws-1", time.Now().UTC())
	require.NoError(t, err)
	assert.Empty(t, expired)

	recs, err := s.List(ctx, "ws-1")
	require.NoError(t, err)
	assert.Len(t, recs, 2)
	states := map[string]string{}
	for _, rec := range recs {
		states[rec.EventID] = rec.Status
	}
	assert.Equal(t, StatusExpired, states["evt-old"])
	assert.Equal(t, StatusPending, states["evt-fresh"])

	pending, err := s.ListPending(ctx, "ws-1")
	require.NoError(t, err)
	assert.Len(t, pending, 1, "the fresh record stays pending")
}

func TestWorkspaces_ScanSeesOnlyOutboxKeys(t *testing.T) {
	s := newTestService(t)
	ctx := context.Background()
	mustMint(t, s, ctx, "ws-1", sampleRecord("ses-a", "evt-1"))

	ws, err := s.Workspaces(ctx)
	require.NoError(t, err)
	assert.Equal(t, []string{"ws-1"}, ws)

	// The flip-latch key (boardsub-flip:*) must never surface — the
	// dash-prefix discipline.
	require.NoError(t, s.client.HSet(ctx, "boardsub-flip:ws-1", "drained:epic-1", "1").Err())
	ws, err = s.Workspaces(ctx)
	require.NoError(t, err)
	assert.Equal(t, []string{"ws-1"}, ws, "the SCAN pattern boardsubwake:* never sees the latch hash")
}

func mustMint(t *testing.T, s *Service, ctx context.Context, workspaceID string, rec Record) {
	t.Helper()
	created, err := s.Mint(ctx, workspaceID, rec)
	require.NoError(t, err)
	require.True(t, created, "the first emission mints")
}
