// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build integration

package board_test

// flag_publish_integration_test.go — the §4.6 publication pin for the
// flag-set's OWN event (the question wake's silent hole, the e2e pin's
// first CI exposure, run 49303072524): both emitters — the move_stage
// alias and the direct board_wait user declaration — must hand the
// committed pending_input_flag row to the post-commit publisher. The
// pre-fix arms DISCARDED the recordEventTx result: the row committed,
// the event plane (matcher + bus) never heard it, and the subscribed
// question wake never minted — a parked question woke nobody, exactly
// the 2026-12-13 blind spot the ONE wake set exists to close.

import (
	"context"
	"encoding/json"
	"sync"

	"github.com/lenaxia/llmsafespaces/pkg/board"
)

type flagPublishCollector struct {
	mu   sync.Mutex
	seen []board.Event
}

func (f *flagPublishCollector) collect(evt board.Event) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.seen = append(f.seen, evt)
}

func (f *flagPublishCollector) find(action, taskID string) (board.Event, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, evt := range f.seen {
		if evt.Action == action && evt.ItemID == taskID {
			return evt, true
		}
	}
	return board.Event{}, false
}

// TestFlagEventPublishesPostCommit pins both question emitters' §4.6
// publication: the flag row alone is not enough — the event must REACH
// the post-commit publisher, or no subscriber ever wakes.
func (s *BoardSuite) TestFlagEventPublishesPostCommit() {
	ctx := context.Background()
	ws := s.seedWorkspace()
	p := s.seedProject(ws, 2)
	e := s.seedEpic(p, "active")

	col := &flagPublishCollector{}
	s.svc = board.NewService(s.pool, s.cfg, board.WithWorkerSpawner(s.spawner.Spawn))
	s.svc.SetEventPublisher(col.collect)

	// --- The move_stage alias path (worker parks from live work) -----
	t1 := s.seedTask(e, "questionable", nil, false)
	c1 := s.claimWith(s.svc, ws)
	s.Require().Equal(t1.ID, c1.TaskID, "the only claimable story is t1")

	_, err := s.svc.MoveStage(ctx, s.agent("sess-"+c1.ShortID, c1.ClaimToken),
		t1.ID, "", board.StagePendingInput, "", "")
	s.Require().NoError(err, "the alias park must land")

	evt, ok := col.find("pending_input_flag", t1.ID)
	s.Require().True(ok, "the alias park's pending_input_flag row must be PUBLISHED post-commit (the discarded result was the wake's silent hole)")
	var payload struct {
		Flag   bool   `json:"flag"`
		Origin string `json:"origin"`
	}
	s.Require().NoError(json.Unmarshal(evt.Payload, &payload))
	s.True(payload.Flag, "flag=true — the USER-wait question, not the answer")
	s.Equal("worker", payload.Origin)

	// --- The direct board_wait path (the worker's typed question) ----
	// A parked row is never claimable (the RC1 scan's flag exclusion),
	// so the direct path pins on a sibling story.
	t2 := s.seedTask(e, "waitful", nil, false)
	c2 := s.claimWith(s.svc, ws)
	s.Require().Equal(t2.ID, c2.TaskID, "t1 is parked — the claim lands t2")

	_, err = s.svc.DeclareWait(ctx, s.agent("sess-"+c2.ShortID, c2.ClaimToken),
		t2.ID, "", board.WaitOnUser, "need a human decision on the schema", "", "")
	s.Require().NoError(err, "the typed user-wait must land")

	evt, ok = col.find("pending_input_flag", t2.ID)
	s.Require().True(ok, "the direct DeclareWait(user)'s pending_input_flag row must be PUBLISHED post-commit — a question wakes wherever it happens")
	s.Require().NoError(json.Unmarshal(evt.Payload, &payload))
	s.True(payload.Flag, "flag=true — the question exception's carrier")
}
