// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build integration

package board_test

// generation_health_integration_test.go — the empty-turn circuit
// breaker's platform arm (2026-12-13 incident), BoardSuite pins (CI;
// PG suites skip locally). The breaker's DECISION semantics — trip at
// N, reset on parts, re-fire on report failure — are pinned PG-free in
// cmd/workspace-agentd/board_generation_breaker_test.go; the cause-
// CLASS-TO-POLICY map's classifier is pinned PG-free in
// generation_cause_class_test.go; these pins own the SQL behaviors:
// the retryable 429's cooldown requeue (attempts preserved — the
// §4.4 throttle shape), the unknown/unresolvable escalation park, the
// persistence rule (exhaustion recurring across cooldowns escalates),
// the no-candidate no-op, the wire refusals, and the waiting section's
// cause render.

import (
	"context"
	"encoding/json"
	"sync"
	"time"

	"github.com/lenaxia/llmsafespaces/pkg/board"
)

// capacity429 is the incident's verbatim: a capacity 429 WITH the
// provider's own Retry-After window — the retryable class.
const capacity429 = `429 "No deployments available for selected model, Try again in 300 seconds. Passed model=glm-5.3-flash"`

func (s *BoardSuite) generationEventPayload(taskID string) map[string]any {
	var blob []byte
	s.Require().NoError(s.pool.QueryRow(context.Background(),
		`SELECT payload FROM board_events WHERE item_id=$1 AND action=$2 ORDER BY created_at DESC LIMIT 1`,
		taskID, board.ActionGenerationUnhealthy).Scan(&blob))
	var p map[string]any
	s.Require().NoError(json.Unmarshal(blob, &p))
	return p
}

// TestGenerationUnhealthy_Retryable429_CooldownsBacklogAttemptsPreserved:
// the incident's capacity 429 carries the provider's own retry window —
// the map cooldown-requeues (the §4.4 throttle shape: backlog + the
// window on task and project slots, the claim's attempt increment
// rolled back), it does NOT escalate and it does NOT burn the attempt.
func (s *BoardSuite) TestGenerationUnhealthy_Retryable429_CooldownsBacklogAttemptsPreserved() {
	ws, c := s.seedClaimedTask("breaker-cooldown")
	store := board.NewGenerationStore(s.pool)
	before := s.rawTask(c.TaskID)

	out, err := store.RecordGenerationUnhealthy(context.Background(), ws, board.GenerationUnhealthyIn{
		SessionID:             s.rawAssignee(c.TaskID),
		ConsecutiveEmptyTurns: 3,
		LastProviderError:     capacity429,
	})
	s.Require().NoError(err)
	s.Require().True(out.Acted, "a live claimed row is acted on")
	s.Require().Equal(board.GenerationCauseRetryable, out.Class)
	s.Require().Equal(board.GenerationPolicyCooldown, out.Policy)

	row := s.rawTask(c.TaskID)
	s.Equal(board.StageBacklog, row.Stage, "the retryable trip requeues to backlog")
	s.False(row.PendingInput, "a cooldown is NOT an escalation park")
	s.Nil(row.ClaimToken, "the episode's claim is released")
	s.Nil(row.Assignee, "the engine re-claims after the window")
	s.False(row.ClaimIncr, "the claim's attempt increment is rolled back")
	// The §4.4 no-burn shape (the shipped ReportThrottle pin's exact
	// arithmetic): the episode's claim increment is consumed — net
	// attempts return to the PRE-CLAIM level; the breaker episode never
	// burns the ladder.
	s.Equal(before.Attempts-1, row.Attempts, "attempts are PRESERVED across the cooldown — the episode's increment rolls back, no burn")

	var cooldownUntil time.Time
	s.Require().NoError(s.pool.QueryRow(context.Background(),
		`SELECT cooldown_until FROM tasks WHERE id=$1`, c.TaskID).Scan(&cooldownUntil))
	s.Require().NotNil(cooldownUntil)
	s.True(cooldownUntil.After(time.Now().Add(250*time.Second)) && cooldownUntil.Before(time.Now().Add(360*time.Second)),
		"the cooldown rides the provider's own window (~300s): %v", cooldownUntil)

	var slotUntil *time.Time
	s.Require().NoError(s.pool.QueryRow(context.Background(),
		`SELECT slot_cooldown_until FROM projects WHERE id=(SELECT project_id FROM tasks WHERE id=$1)`,
		c.TaskID).Scan(&slotUntil))
	s.Require().NotNil(slotUntil, "the project's worker slots pause for the same window")

	// The attempt ledger records WHY: the audit event carries the
	// class, the policy, the parsed retry window, and the episode count.
	var n int
	s.Require().NoError(s.pool.QueryRow(context.Background(),
		`SELECT count(*) FROM board_events WHERE item_id=$1 AND action=$2`,
		c.TaskID, board.ActionGenerationUnhealthy).Scan(&n))
	s.Require().Equal(1, n)
	p := s.generationEventPayload(c.TaskID)
	s.Require().Equal("retryable", p["class"])
	s.Require().Equal("cooldown", p["policy"])
	s.Require().Equal(float64(300), p["retry_after_seconds"])
	s.Require().Equal(float64(0), p["prior_episodes"])
	s.Require().Equal(capacity429, p["last_provider_error"], "the verbatim rides the ledger")

	// Idempotence: a re-trip on the SAME episode is a no-op (the row no
	// longer matches the claimable predicate — claim released).
	out, err = store.RecordGenerationUnhealthy(context.Background(), ws, board.GenerationUnhealthyIn{
		SessionID:             s.rawAssignee(c.TaskID),
		ConsecutiveEmptyTurns: 4,
		LastProviderError:     capacity429,
	})
	s.Require().NoError(err)
	s.Require().False(out.Acted, "an already-requeued episode is a no-op")

	// The window passes → the engine re-claims, and the re-claim's own
	// increment is the ONLY count — the cooldown episode left no burn
	// (the charter's "attempts preserved" across the cooldown; the same
	// arc the shipped §4.4 pin walks).
	_, err = s.pool.Exec(context.Background(), `UPDATE tasks SET cooldown_until=NULL WHERE id=$1`, c.TaskID)
	s.Require().NoError(err)
	_, err = s.pool.Exec(context.Background(), `UPDATE projects SET slot_cooldown_until=NULL WHERE id=$1`, c.ProjectID)
	s.Require().NoError(err)
	c3 := s.claimOrFail(ws)
	s.Equal(c.TaskID, c3.TaskID, "the re-claim lands back on the cooled task")
	s.Equal(before.Attempts, s.rawTask(c.TaskID).Attempts, "the re-claim re-increments to the pre-episode level")
}

// TestGenerationUnhealthy_PublishesCommittedEvent: the report's audit
// event rides the post-commit publisher chain (the SSE/matcher plane
// sees the committed view, not a private INSERT) — both policies
// publish, the payload carries the story identity (task_id + short_id).
func (s *BoardSuite) TestGenerationUnhealthy_PublishesCommittedEvent() {
	ws, c := s.seedClaimedTask("breaker-publish")
	store := board.NewGenerationStore(s.pool)
	var mu sync.Mutex
	var published []board.Event
	store.SetEventPublisher(func(e board.Event) {
		mu.Lock()
		published = append(published, e)
		mu.Unlock()
	})

	out, err := store.RecordGenerationUnhealthy(context.Background(), ws, board.GenerationUnhealthyIn{
		SessionID:             s.rawAssignee(c.TaskID),
		ConsecutiveEmptyTurns: 3,
		LastProviderError:     capacity429,
	})
	s.Require().NoError(err)
	s.Require().True(out.Acted)

	mu.Lock()
	got := append([]board.Event(nil), published...)
	mu.Unlock()
	s.Require().Len(got, 1, "the cooldown blip publishes (observably); the matcher classifies it unread")
	evt := got[0]
	s.Equal(board.ActionGenerationUnhealthy, evt.Action)
	s.Equal("task", evt.ItemKind)
	s.Equal(c.TaskID, evt.ItemID)
	var p map[string]any
	s.Require().NoError(json.Unmarshal(evt.Payload, &p))
	s.Equal("cooldown", p["policy"])
	s.Equal(c.Task.ShortID, p["short_id"], "the story identity rides the published payload")

	// The escalate policy publishes the same shape (the matcher wakes
	// on it — the story identity is what the subscriber reads). c2 is
	// seeded in its OWN fresh workspace — the record resolves the
	// assignee's claim in THAT workspace, so the report rides ws2.
	ws2, c2 := s.seedClaimedTask("breaker-publish-escalate")
	store2 := board.NewGenerationStore(s.pool)
	var got2 []board.Event
	store2.SetEventPublisher(func(e board.Event) { got2 = append(got2, e) })
	_, err = store2.RecordGenerationUnhealthy(context.Background(), ws2, board.GenerationUnhealthyIn{
		SessionID:             s.rawAssignee(c2.TaskID),
		ConsecutiveEmptyTurns: 3,
		LastProviderError:     "provider 500 — crash",
	})
	s.Require().NoError(err)
	s.Require().Len(got2, 1)
	var p2 map[string]any
	s.Require().NoError(json.Unmarshal(got2[0].Payload, &p2))
	s.Equal("escalate", p2["policy"])

	// Nil publisher (the default): the ledger row lands, nothing fans out,
	// no panic — covered by every other pin's store (constructed bare).
}

// TestGenerationUnhealthy_UnknownCause_ParksPendingInput: a cause
// without a retry signal (a 5xx crash) escalates — the pending_input
// park with the typed condition, the verbatim on the wait reason.
func (s *BoardSuite) TestGenerationUnhealthy_UnknownCause_ParksPendingInput() {
	ws, c := s.seedClaimedTask("breaker-park")
	store := board.NewGenerationStore(s.pool)

	const crash5xx = `500 "upstream connect error, stream reset during generation"`
	out, err := store.RecordGenerationUnhealthy(context.Background(), ws, board.GenerationUnhealthyIn{
		SessionID:             s.rawAssignee(c.TaskID),
		ConsecutiveEmptyTurns: 3,
		LastProviderError:     crash5xx,
	})
	s.Require().NoError(err)
	s.Require().True(out.Acted)
	s.Require().Equal(board.GenerationCauseUnknown, out.Class)
	s.Require().Equal(board.GenerationPolicyEscalate, out.Policy)

	s.parkedPin(c.TaskID, board.StageInProgress, board.PendingOriginProviderUnhealthy)

	var reason string
	s.Require().NoError(s.pool.QueryRow(context.Background(),
		`SELECT wait_reason FROM tasks WHERE id=$1`, c.TaskID).Scan(&reason))
	s.Require().Equal(board.GenerationUnhealthyCausePrefix+crash5xx, reason,
		"the typed condition carries the provider error VERBATIM")

	p := s.generationEventPayload(c.TaskID)
	s.Require().Equal("unknown", p["class"])
	s.Require().Equal("escalate", p["policy"])
}

// TestGenerationUnhealthy_NoClaimedRow_NoOp.
func (s *BoardSuite) TestGenerationUnhealthy_NoClaimedRow_NoOp() {
	ws := s.seedWorkspace()
	store := board.NewGenerationStore(s.pool)
	out, err := store.RecordGenerationUnhealthy(context.Background(), ws, board.GenerationUnhealthyIn{
		SessionID:             "sess-nobody",
		ConsecutiveEmptyTurns: 3,
	})
	s.Require().NoError(err)
	s.Require().False(out.Acted, "user chats and unknown sessions never park anything")
}

// TestGenerationUnhealthy_WireRefusals.
func (s *BoardSuite) TestGenerationUnhealthy_WireRefusals() {
	ws := s.seedWorkspace()
	store := board.NewGenerationStore(s.pool)
	_, err := store.RecordGenerationUnhealthy(context.Background(), ws, board.GenerationUnhealthyIn{ConsecutiveEmptyTurns: 3})
	s.Require().ErrorIs(err, board.ErrGenerationWireDrift, "empty sessionId refused at the writer")
	_, err = store.RecordGenerationUnhealthy(context.Background(), ws, board.GenerationUnhealthyIn{SessionID: "sess-x", ConsecutiveEmptyTurns: 0})
	s.Require().ErrorIs(err, board.ErrGenerationWireDrift, "zero streak refused at the writer")
}

// TestGenerationUnhealthy_CauseFallsBackCanonical: no error text
// observed (the silent empty-completion shape) → unknown class → the
// escalation park with the canonical reason.
func (s *BoardSuite) TestGenerationUnhealthy_CauseFallsBackCanonical() {
	ws, c := s.seedClaimedTask("breaker-canonical")
	store := board.NewGenerationStore(s.pool)
	out, err := store.RecordGenerationUnhealthy(context.Background(), ws, board.GenerationUnhealthyIn{
		SessionID:             s.rawAssignee(c.TaskID),
		ConsecutiveEmptyTurns: 3,
	})
	s.Require().NoError(err)
	s.Require().True(out.Acted)
	s.Require().Equal(board.GenerationPolicyEscalate, out.Policy)
	var reason string
	s.Require().NoError(s.pool.QueryRow(context.Background(),
		`SELECT wait_reason FROM tasks WHERE id=$1`, c.TaskID).Scan(&reason))
	s.Require().Equal(board.GenerationUnhealthyCausePrefix+board.GenerationUnhealthyCauseDefault, reason)
}

// TestGenerationUnhealthy_WaitingSectionRendersCause: the parked row
// renders in Waiting with its cause; pending_input_by_origin counts it.
func (s *BoardSuite) TestGenerationUnhealthy_WaitingSectionRendersCause() {
	ws, c := s.seedClaimedTask("breaker-waiting")
	store := board.NewGenerationStore(s.pool)
	_, err := store.RecordGenerationUnhealthy(context.Background(), ws, board.GenerationUnhealthyIn{
		SessionID:             s.rawAssignee(c.TaskID),
		ConsecutiveEmptyTurns: 3,
		LastProviderError:     "429 FreeUsageLimitError",
	})
	s.Require().NoError(err)

	// The workspace-surface health (the agent surface — the seam the
	// orchestrator reads) renders the parked row in Waiting with its
	// cause; pending_input_by_origin counts the new origin.
	h, err := s.svc.BoardHealthInWorkspace(context.Background(), ws)
	s.Require().NoError(err)
	var found bool
	for _, w := range h.Waiting {
		if w.TaskID == c.TaskID {
			found = true
			s.Require().Equal("user", w.WaitOn)
			s.Require().Equal(board.GenerationUnhealthyCausePrefix+"429 FreeUsageLimitError", w.WaitReason)
		}
	}
	s.Require().True(found, "the breaker-parked row renders in the waiting section")
	s.Require().Equal(1, h.PendingInputByOrigin[board.PendingOriginProviderUnhealthy],
		"pending_input_by_origin counts the breaker's origin")
}

// TestGenerationUnhealthy_RetryableRecurringAcrossCooldowns_Escalates:
// the persistence rule — a retryable capacity 429 that RECURS after a
// cooldown episode is persistent exhaustion; the second trip escalates
// the pending_input park with the cause, and attempts NEVER burned
// across either episode.
func (s *BoardSuite) TestGenerationUnhealthy_RetryableRecurringAcrossCooldowns_Escalates() {
	ws, c := s.seedClaimedTask("breaker-persistent")
	store := board.NewGenerationStore(s.pool)
	attempts0 := s.rawTask(c.TaskID).Attempts

	// Episode 1: retryable → cooldown requeue (no burn).
	out, err := store.RecordGenerationUnhealthy(context.Background(), ws, board.GenerationUnhealthyIn{
		SessionID:             s.rawAssignee(c.TaskID),
		ConsecutiveEmptyTurns: 3,
		LastProviderError:     capacity429,
	})
	s.Require().NoError(err)
	s.Require().Equal(board.GenerationPolicyCooldown, out.Policy)

	// The engine's re-claim after the window: expire the cooldowns and
	// claim again (a NEW claim episode — new claim token).
	_, err = s.pool.Exec(context.Background(),
		`UPDATE tasks SET cooldown_until=now()-interval '1 second' WHERE id=$1`, c.TaskID)
	s.Require().NoError(err)
	_, err = s.pool.Exec(context.Background(),
		`UPDATE projects SET slot_cooldown_until=NULL WHERE id=(SELECT project_id FROM tasks WHERE id=$1)`, c.TaskID)
	s.Require().NoError(err)
	c2 := s.claimOrFail(ws)
	s.Require().Equal(c.TaskID, c2.TaskID, "the same story re-claims after its cooldown")
	row := s.rawTask(c.TaskID)
	s.Equal(attempts0, row.Attempts, "the cooldown episode did NOT burn an attempt")

	// Episode 2: the exhaustion RECURS (same verbatim) — the map
	// escalates: the pending_input park with the cause.
	out, err = store.RecordGenerationUnhealthy(context.Background(), ws, board.GenerationUnhealthyIn{
		SessionID:             s.rawAssignee(c2.TaskID),
		ConsecutiveEmptyTurns: 3,
		LastProviderError:     capacity429,
	})
	s.Require().NoError(err)
	s.Require().True(out.Acted)
	s.Require().Equal(board.GenerationCauseRetryable, out.Class, "the class is still retryable — the PERSISTENCE changed the policy")
	s.Require().Equal(board.GenerationPolicyEscalate, out.Policy)

	s.parkedPin(c.TaskID, board.StageInProgress, board.PendingOriginProviderUnhealthy)
	var reason string
	s.Require().NoError(s.pool.QueryRow(context.Background(),
		`SELECT wait_reason FROM tasks WHERE id=$1`, c.TaskID).Scan(&reason))
	s.Require().Equal(board.GenerationUnhealthyCausePrefix+capacity429, reason)

	// The ledger shows the persistence: prior_episodes=1 on the second
	// event — and the attempt count STILL never burned.
	p := s.generationEventPayload(c.TaskID)
	s.Require().Equal("escalate", p["policy"])
	s.Require().Equal(float64(1), p["prior_episodes"])
	s.Require().Equal(attempts0, s.rawTask(c.TaskID).Attempts,
		"two episodes, zero attempts burned — the incident's burn loop is closed")
}
