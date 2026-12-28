// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package workflows

// Latent defect L3 (coverage audit 01-matrix.md §7.1b): ClaimDueCronTriggers
// commits the advance (last_fired_at, next_fire_at) BEFORE the scheduler
// records the tick's fire row (api/internal/workflows/engine.go tick →
// fireTrigger, separate statements after the commit). A replica that stops
// between the two — or a transient GetWorkflow error, which returns without
// any row by design — loses the tick with no trace: the design's promise
// that a tick the platform did not fire is "skipped but logged" (epic-64
// edge case 12) does not hold for it (TLA+ M5 CronTickAccounted).

import (
	"context"
	"encoding/json"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func (s *StoreIntegrationSuite) newDueCronTrigger() string {
	ctx := context.Background()
	now := time.Now()
	past := now.Add(-5 * time.Minute)
	id := uuid.New().String()
	require.NoError(s.T(), s.store.CreateTrigger(ctx, &TriggerRow{
		ID: id, OwnerType: "user", OwnerID: "u1",
		Name: "tick-" + id[:8], Enabled: true, SourceType: "cron",
		SourceConfig: json.RawMessage(`{}`), AutoDisableAfter: 10,
		NextFireAt: &past, CreatedAt: now, UpdatedAt: now,
	}))
	return id
}

// claimAt claims due triggers at t and keeps this trigger due again right
// after (the next tick's claim must see it).
func (s *StoreIntegrationSuite) claimAt(t time.Time, triggerID string) {
	claimed, err := s.store.ClaimDueCronTriggers(context.Background(), t, 50, func(*TriggerRow) time.Time {
		return t.Add(time.Millisecond)
	})
	require.NoError(s.T(), err)
	for _, c := range claimed {
		if c.ID == triggerID {
			return
		}
	}
	s.T().Fatalf("trigger %s not claimed at %s", triggerID, t)
}

func (s *StoreIntegrationSuite) TestCronTick_ClaimedButNeverFired_IsAccounted() {
	ctx := context.Background()
	id := s.newDueCronTrigger()
	t1 := time.Now().UTC()

	s.claimAt(t1, id)
	// ...the replica stops here: no fire row is ever written for t1.
	s.claimAt(t1.Add(time.Second), id) // the next tick (any replica)

	fires, err := s.store.ListTriggerFires(ctx, id, 10, 0)
	require.NoError(s.T(), err)
	require.Len(s.T(), fires, 1, "the claimed-but-unfired tick must leave an audit row")
	f := fires[0]
	assert.Equal(s.T(), "skipped", f.Status)
	assert.Equal(s.T(), "cron", f.SourceType)
	assert.WithinDuration(s.T(), t1, f.FiredAt, time.Millisecond, "the row accounts for the lost tick's time")
	assert.Contains(s.T(), string(f.ActionResult), "tick_not_fired")
	assert.NotNil(s.T(), f.CompletedAt)
}

func (s *StoreIntegrationSuite) TestCronTick_FiredTicksAreNotDoubleAccounted() {
	ctx := context.Background()
	id := s.newDueCronTrigger()
	t1 := time.Now().UTC()

	// Tick 1 fires normally (the scheduler's row: fired_at = the claim time).
	s.claimAt(t1, id)
	require.NoError(s.T(), s.store.CreateTriggerFire(ctx, &TriggerFireRow{
		ID: uuid.New().String(), TriggerID: id, SourceType: "cron",
		ActionType: "routine", Status: "fired", FiredAt: t1,
	}))
	// Tick 2 is a missed tick: the scheduler's skip row carries the
	// SCHEDULED time as fired_at (after tick 1's claim — it was computed
	// from it) and the claim time as completed_at.
	t2 := t1.Add(time.Second)
	s.claimAt(t2, id)
	scheduled := t1.Add(500 * time.Millisecond)
	require.NoError(s.T(), s.store.CreateTriggerFire(ctx, &TriggerFireRow{
		ID: uuid.New().String(), TriggerID: id, SourceType: "cron",
		ActionType: "routine", Status: "skipped", FiredAt: scheduled, CompletedAt: &t2,
	}))
	s.claimAt(t2.Add(time.Second), id)

	fires, err := s.store.ListTriggerFires(ctx, id, 10, 0)
	require.NoError(s.T(), err)
	assert.Len(s.T(), fires, 2, "ticks that recorded their own fire row must not be re-accounted")
}
