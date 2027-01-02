// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package sessionstate_test

// presence_refused_rows_test.go — tsk-salted-shanty-stencils (review
// round 1): the platform validates presence rows individually, and the
// sink reports a 200-with-refusals as a PresencePartialError. The
// publisher must commit ONLY the landed rows: a refused row stays dirty
// and re-sends next tick (an idle settle is never re-sent by the
// cadence arm, so a refusal marked landed would lose it), the metric
// counts only landed rows, and a refused one-shot dead reap re-queues
// (a lost reap is a session the truth plane never buries).

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/lenaxia/llmsafespaces/cmd/workspace-agentd/sessionstate"
	abiv1 "github.com/lenaxia/llmsafespaces/pkg/abi/v1"
)

// refusingSink lands every row except those whose (session, state)
// still has refusals left — the platform's per-row refusal shape.
type refusingSink struct {
	mu     sync.Mutex
	refuse map[string]int // "session/state" → refusals left
	landed []sessionstate.PresenceRow
}

func (s *refusingSink) PublishPresence(_ context.Context, rows []sessionstate.PresenceRow) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	refused := map[int]string{}
	for i, r := range rows {
		key := r.SessionID + "/" + string(r.State)
		if s.refuse[key] > 0 {
			s.refuse[key]--
			refused[i] = "board: presence row refused (injected)"
			continue
		}
		s.landed = append(s.landed, r)
	}
	if len(refused) > 0 {
		return &sessionstate.PresencePartialError{Refused: refused}
	}
	return nil
}

func (s *refusingSink) PublishChannel(context.Context, int) error { return nil }

func (s *refusingSink) landedOf(sid string, state sessionstate.PresenceState) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, r := range s.landed {
		if r.SessionID == sid && r.State == state {
			n++
		}
	}
	return n
}

func TestPublishPass_RefusedRowStaysDirty(t *testing.T) {
	sink := &refusingSink{refuse: map[string]int{"s-bad/idle": 1}}
	h := newPresenceHarness(t, func(cfg *sessionstate.Config) { cfg.PresenceSink = sink })
	for _, sid := range []string{"s-ok", "s-bad"} {
		h.a.IngestForTest(presenceStatusEvent(sid, abiv1.SessionStatus_SESSION_STATUS_BUSY))
		h.a.IngestForTest(presenceStatusEvent(sid, abiv1.SessionStatus_SESSION_STATUS_IDLE))
	}

	h.presencePass()
	if n := sink.landedOf("s-ok", sessionstate.PresenceStateIdle); n != 1 {
		t.Fatalf("the landed sibling: %d idle publications, want 1", n)
	}
	if n := sink.landedOf("s-bad", sessionstate.PresenceStateIdle); n != 0 {
		t.Fatalf("the refused row landed %d times on pass 1", n)
	}
	m := h.a.Metrics()
	if m.PresenceRowsPublished != 1 || m.PresenceRowsRefused != 1 {
		t.Fatalf("metrics: published=%d refused=%d, want 1 and 1 (only landed rows count)", m.PresenceRowsPublished, m.PresenceRowsRefused)
	}
	if m.PresencePublishFails != 0 {
		t.Fatalf("a partial refusal is not a publication failure (fails=%d)", m.PresencePublishFails)
	}

	// Next tick (well inside the re-publish window): the refused idle
	// settle re-sends and lands; the landed sibling is NOT re-sent.
	h.advance(time.Millisecond)
	h.presencePass()
	if n := sink.landedOf("s-bad", sessionstate.PresenceStateIdle); n != 1 {
		t.Fatalf("the refused idle row must stay dirty and land next tick (landed %d)", n)
	}
	if n := sink.landedOf("s-ok", sessionstate.PresenceStateIdle); n != 1 {
		t.Fatalf("the landed idle row re-sent (%d publications) — its bookkeeping was not committed", n)
	}
	if m := h.a.Metrics(); m.PresenceRowsPublished != 2 {
		t.Fatalf("published=%d after the retry, want 2", m.PresenceRowsPublished)
	}
}

func TestPublishPass_RefusedReapReQueues(t *testing.T) {
	sink := &refusingSink{refuse: map[string]int{"s1/dead": 1}}
	h := newPresenceHarness(t, func(cfg *sessionstate.Config) { cfg.PresenceSink = sink })
	h.a.IngestForTest(presenceStatusEvent("s1", abiv1.SessionStatus_SESSION_STATUS_BUSY))
	h.presencePass() // mid_turn lands

	// The store no longer lists s1: the consult-absent settle reaps it;
	// the platform refuses the reap row once.
	h.advance(41 * time.Millisecond)
	h.presencePass()
	if n := sink.landedOf("s1", sessionstate.PresenceStateDead); n != 0 {
		t.Fatalf("the refused reap landed %d times", n)
	}
	if m := h.a.Metrics(); m.PresenceRowsRefused < 1 {
		t.Fatalf("the reap's refusal was not counted (refused=%d) — the injection missed the reap", m.PresenceRowsRefused)
	}

	h.presencePass()
	h.presencePass()
	if n := sink.landedOf("s1", sessionstate.PresenceStateDead); n != 1 {
		t.Fatalf("dead publications for s1 = %d, want exactly 1 (a refused reap re-queues, never lost, never duplicated)", n)
	}
}
