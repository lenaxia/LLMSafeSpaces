// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package app

// board_2151_lane0_pins_test.go — issue #2151 (design 0073 lane 0,
// flag-independent truth fixes), the D3 HONEST RENDER pins:
//
//	D3  healthEventChannel saturates when no claim in the perimeter has
//	    any recorded fold: Go time.Since(zero-Time) is maxDuration, so
//	    the line rendered last_fold_age_seconds: 9.22e9 (the exact
//	    int64-max mystery value verified in the phase-1 state audit).
//	    The channel's honest answer for a zero-fold perimeter is NULL +
//	    never_folded: true — "no evidence", never a fabricated 292-year
//	    age. The same shape answers the 8192-entry FIFO eviction: an
//	    evicted key is unknown, and unknown renders as never-folded, not
//	    as a saturated number.
//
// The pins ride the PRODUCTION wiring shape (the real board Service,
// the real turn-end consumer as SetTurnEndFoldSource's source) and pin
// the WIRE CONTRACT (the JSON render), so a consumer of board_health
// never has to special-case 9.22e9.

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/pkg/board"
)

// lane0Rig builds the D3 pin rig: one user, one workspace, one project,
// one epic, one claimed task with a seeded assignee session, and the
// REAL turn-end consumer wired as the fold source. No fold is observed
// until the test drives one. The consumer is returned so a pin can
// drive folds (or floods) through it.
func lane0Rig(t *testing.T) (svc *board.Service, consumer *boardTurnEndConsumer, ws, assignee string) {
	t.Helper()
	pool := livenessPool(t)
	ctx := context.Background()
	_, err := pool.Exec(ctx, `
		TRUNCATE TABLE board_events, board_transitions, board_dependencies, board_sweeps, tasks, epics, projects
		CASCADE
	`)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `
		INSERT INTO users (id, username, email, password_hash, active, role)
		VALUES ('pin-2151-user', 'pin-2151-user', 'p2151@example.com', 'hash', true, 'user')
		ON CONFLICT (id) DO NOTHING
	`)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `
		INSERT INTO board_config_defaults (user_id, key, value)
		VALUES ('pin-2151-user', 'stagePersonas', '{}'::jsonb)
		ON CONFLICT (user_id, key) DO NOTHING
	`)
	require.NoError(t, err)

	hub := newBoardLivenessHub(pool)
	cfg := board.EngineConfig{
		AttemptsCap: 3, LeaseDuration: time.Hour, SweepInterval: time.Hour,
		ThrottleBackoff: time.Hour, FailureBackoff: time.Hour, DRRQuantum: 1,
	}
	svc = board.NewService(pool, cfg, board.WithLivenessSource(hub))
	owner := board.Actor{Kind: board.ActorUser, UserID: "pin-2151-user", Surface: board.SurfaceREST}

	ws = uuid.New().String()
	_, err = pool.Exec(ctx, `
		INSERT INTO workspaces (id, user_id, name, namespace, created_at, updated_at)
		VALUES ($1::uuid, 'pin-2151-user', $2, 'default', now(), now())`, ws, "ws-"+ws[:8])
	require.NoError(t, err)
	p, err := svc.CreateProject(ctx, owner, board.ProjectInput{
		Name: "proj-pin-2151", TargetWorkspaceID: ws, WorkerSlots: 2, Tags: []string{},
	}, "")
	require.NoError(t, err)
	e, err := svc.CreateEpic(ctx, owner, p.ID, "", board.EpicInput{Title: "ep", Outcome: "ship"}, "")
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `UPDATE epics SET status='active' WHERE id=$1`, e.ID)
	require.NoError(t, err)
	task, err := svc.CreateTask(ctx, owner, e.ID, "", board.TaskInput{
		Title: "lane0-d3", Description: "charter", Tags: []string{},
		AcceptanceCriteria: []board.AcceptanceCriterion{{Text: "c1"}},
	}, "")
	require.NoError(t, err)
	c, err := svc.ClaimNext(ctx, "worker-pin-2151", ws)
	require.NoError(t, err)
	require.Equal(t, task.ID, c.TaskID)
	assignee = "ses_2151_" + strings.ReplaceAll(task.ShortID, "-", "_")
	_, err = pool.Exec(ctx, `UPDATE tasks SET assignee_session=$2 WHERE id=$1`, task.ID, assignee)
	require.NoError(t, err)
	seedLivenessSession(t, pool, ws, assignee, "", 1, false)

	// The fold source: the REAL consumer (the production wiring's shape,
	// app.go's SetTurnEndFoldSource(boardTurnEnds.lastFoldFor)). No Run:
	// the dispatch queue's overflow-drop posture is irrelevant to the
	// render — the fold STAMPS land in ObserveFrame before the enqueue.
	// (0073 lane 3: the consumer lost the hub param — the due-mark's
	// observation-side effect died with the hub's baselines.)
	consumer = newBoardTurnEndConsumer(func(context.Context, board.TurnEndDueMark) (bool, error) {
		return false, nil
	}, nil)
	svc.SetTurnEndFoldSource(consumer.lastFoldFor)
	return svc, consumer, ws, assignee
}

// eventChannelLine renders one health pass's event_channel line to a
// JSON map — the WIRE CONTRACT view (null vs 9.22e9 is a JSON-shape
// question, not a Go-field question).
func eventChannelLine(t *testing.T, svc *board.Service, ws string) map[string]any {
	t.Helper()
	h, err := svc.BoardHealthInWorkspace(context.Background(), ws)
	require.NoError(t, err)
	require.NotNil(t, h.EventChannel, "the claim-scoped line renders when the source is wired")
	raw, err := json.Marshal(h.EventChannel)
	require.NoError(t, err)
	var line map[string]any
	require.NoError(t, json.Unmarshal(raw, &line))
	return line
}

// TestPin_2151_D3_ZeroFoldsRendersNullNeverFolded — P-D3: a perimeter
// with a live claim and ZERO recorded folds must render
// last_fold_age_seconds: null + never_folded: true. Pre-fix the line
// rendered the saturated time.Since(zero) age (9.22e9 — the audit's
// mystery int64-max); the degraded verdict and the claim-scoped stale
// count are untouched (a never-folded claim is still the #2118 AC4
// honest stale input — visibility, never a verdict change).
func TestPin_2151_D3_ZeroFoldsRendersNullNeverFolded(t *testing.T) {
	svc, _, ws, assignee := lane0Rig(t)
	_ = assignee // the claim's session is seeded and live; its channel simply never folds

	line := eventChannelLine(t, svc, ws)

	if age, ok := line["last_fold_age_seconds"].(float64); ok && age > 1e9 {
		t.Fatalf("P-D3: zero-fold perimeter rendered last_fold_age_seconds=%v (the saturated time.Since(zero) age) — the honest render is null + never_folded, never 9.22e9", age)
	}
	require.Nil(t, line["last_fold_age_seconds"],
		"P-D3: a zero-fold perimeter must render last_fold_age_seconds: null (no fold age exists to report)")
	require.Equal(t, true, line["never_folded"],
		"P-D3: a zero-fold perimeter must render never_folded: true — the distinct state separating 'no evidence' from 'old evidence'")
	assert.Equal(t, float64(1), line["claims_active"], "the live claim still counts")
	assert.Equal(t, float64(1), line["stale_claims"], "the never-folded claim is still the #2118 AC4 honest stale input")
	assert.Equal(t, true, line["degraded"], "one never-folded claim still reads DEGRADED (the verdict is untouched by the render fix)")
}

// TestPin_2151_D3_EvictedFoldKeyRendersNeverFolded — P-D3's eviction
// leg: the fold map is FIFO-capped at 8192 entries (board_due_mark.go's
// boardTurnEndFoldEntries), so a claim whose key aged out answers the
// SAME honest never-folded — not a fabricated age. The claim folds once
// (fresh render first, proving the eviction is what changed the
// answer), then 8192 other-workspace folds evict it.
func TestPin_2151_D3_EvictedFoldKeyRendersNeverFolded(t *testing.T) {
	svc, consumer, ws, assignee := lane0Rig(t)

	// The claim's channel folds once: fresh render (an age exists,
	// never_folded false).
	wsFold, evt := turnEndFrame(ws, assignee, "", 1, false)
	consumer.ObserveFrame(wsFold, evt)

	fresh := eventChannelLine(t, svc, ws)
	age, ok := fresh["last_fold_age_seconds"].(float64)
	require.True(t, ok, "a recorded fold renders an age (pre-state: the eviction leg must prove a real fold existed)")
	require.Less(t, age, 60.0, "the fresh fold's age is small")
	require.Equal(t, false, fresh["never_folded"], "a recorded fold renders never_folded: false")

	// 8192 other-workspace folds: FIFO eviction ages out the claim's
	// key (it is the oldest). The dispatch queue overflows and drops —
	// irrelevant here, the fold stamps land before the enqueue.
	for i := 0; i < 8192; i++ {
		_, flood := turnEndFrame("ws-2151-flood", fmt.Sprintf("ses_flood_%d", i), "", 1, false)
		consumer.ObserveFrame("ws-2151-flood", flood)
	}

	evicted := eventChannelLine(t, svc, ws)
	if age, ok := evicted["last_fold_age_seconds"].(float64); ok && age > 1e9 {
		t.Fatalf("P-D3 eviction: the evicted key rendered last_fold_age_seconds=%v — an evicted (unknown) key must render null + never_folded, never the saturated age", age)
	}
	require.Nil(t, evicted["last_fold_age_seconds"],
		"P-D3 eviction: the evicted key answers 'never folded' — null age, same as a zero-fold perimeter")
	require.Equal(t, true, evicted["never_folded"], "P-D3 eviction: never_folded: true — unknown and never-folded render identically")
	assert.Equal(t, float64(1), evicted["stale_claims"], "the evicted claim reads stale (one gratuitous stale render, visibility only)")
	assert.Equal(t, true, evicted["degraded"])
}
