// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build integration

package board_test

import (
	"context"
	"time"

	"github.com/lenaxia/llmsafespaces/pkg/board"
)

// presence_0073_integration_test.go — design 0073 lane 1's store-side
// pins (the PG half of the born-red suite; the agentd fold's half is
// sessionstate/presence_pins_test.go). Pins, per the story's
// acceptance criteria:
//
//   - FRESHNESS: published_at write-time is the loop's attestation; a
//     row the loop stops re-publishing decays to UNKNOWN within
//     MidTurnFreshness ~5m (the read model's EffectiveState — §3.3).
//   - The CHANNEL heartbeat: staleness is the channel-down signal with
//     the 2h escalation deadline (§8.1, one value — red-team F6).
//   - The ASK-LOOP orbit: a session whose ask-resolution cycles hit
//     AskEpisodeCap escalates origin ask_loop on the coupling's writes
//     — never an unbounded pending_input loop (§3.3 F2).
//   - The wire-vocabulary gate: refusals are loud, never silent
//     half-landings.

// presenceRowsOf reads the raw store rows for a session (state +
// published_at — the read model's own derivation is what the pins
// exercise, so the raw column is the oracle).
func (s *BoardSuite) presenceRaw(sessionID string) (state string, publishedAt time.Time, askEpisodes int) {
	s.Require().NoError(s.pool.QueryRow(context.Background(),
		`SELECT state, published_at, ask_episodes FROM session_presence WHERE session_id=$1`, sessionID).
		Scan(&state, &publishedAt, &askEpisodes))
	return
}

// TestPin_0073_FreshnessDecayToUnknown — the §3.3 semantics: the
// re-publish IS the attestation; a mid_turn row whose publication ages
// past MidTurnFreshness decays to UNKNOWN at read time (the loop
// stopped attesting — a measurement gap, never a verdict), while idle
// is stable under staleness (a settle is terminal until a new turn).
func (s *BoardSuite) TestPin_0073_FreshnessDecayToUnknown() {
	ws := s.seedWorkspace()
	store := board.NewPresenceStore(s.pool)
	ctx := context.Background()
	now := time.Now().UTC()

	err := store.UpsertPresence(ctx, ws, []board.PresenceRowIn{
		{SessionID: "ses_fresh_mid", State: board.PresenceStateMidTurn, StateSince: now.Add(-time.Minute),
			TurnStartedAt: ptrTime(now.Add(-time.Minute)), ReactionSeq: 4, TurnSeq: 2, AskEpisodes: 2, Harness: "opencode"},
		{SessionID: "ses_stale_mid", State: board.PresenceStateMidTurn, StateSince: now.Add(-8 * time.Minute),
			TurnStartedAt: ptrTime(now.Add(-8 * time.Minute)), ReactionSeq: 1, TurnSeq: 1, Harness: "opencode"},
		{SessionID: "ses_stale_idle", State: board.PresenceStateIdle, StateSince: now.Add(-8 * time.Minute), Harness: "opencode"},
	}, board.PresenceChannelIn{AgentdInstance: "agentd-test"})
	s.Require().NoError(err)

	// The server-stamp oracle (criterion 4's write-time semantics): the
	// rows carry NO published_at — PresenceRowIn has no such field to
	// set — so the value read back is the STORE's write-time stamp (the
	// POST is the loop's attestation; the raw column is the oracle).
	rawState, rawPub, rawEps := s.presenceRaw("ses_fresh_mid")
	s.Equal(board.PresenceStateMidTurn, rawState)
	s.Equal(2, rawEps, "ask_episodes round-trips (the column the F2 consult reads)")
	s.WithinDuration(now, rawPub, time.Minute, "published_at is the store's write-time stamp (the publication is the loop's attestation)")

	// Age the stale rows' published_at in place: the store stamps the
	// write clock at upsert time, so a row the loop STOPPED re-publishing
	// is simulated exactly as publisher death manifests — the clock
	// stops moving while the row stands. Relative, server-side aging
	// (the presenceChannelBeatAge idiom, proven in the watchdog pins):
	// subtract from the STORE's stamp, so the pin never depends on the
	// runner clock and the DB clock agreeing.
	_, ageErr := s.pool.Exec(ctx,
		`UPDATE session_presence SET published_at = published_at - make_interval(secs=>$1::float8) WHERE session_id IN ($2, $3)`,
		(10 * time.Minute).Seconds(), "ses_stale_mid", "ses_stale_idle")
	s.Require().NoError(ageErr)
	// The aging's own oracle: the stale row's write clock now reads
	// ~10m old — the input the decay assertion reasons about. If this
	// fails, the AGING write is what broke (not the read model).
	_, agedPub, _ := s.presenceRaw("ses_stale_mid")
	s.WithinDuration(now.Add(-10*time.Minute), agedPub, 90*time.Second,
		"the aging write landed (the stale row's clock now reads ~10m old — the store stamp and the runner clock agree)")

	snap, err := store.Snapshot(ctx, ws, board.PresenceFreshnessDefault, board.PresenceChannelStaleAfterDef, board.ChannelDownEscalationDefault, now)
	s.Require().NoError(err)
	eff := map[string]string{}
	for _, r := range snap.Rows {
		eff[r.SessionID] = r.EffectiveState
	}
	s.Equal(board.PresenceStateMidTurn, eff["ses_fresh_mid"], "a fresh mid_turn row reads mid_turn")
	s.Equal(board.PresenceStateUnknown, eff["ses_stale_mid"], "a mid_turn row the loop stopped re-publishing decays to unknown within MidTurnFreshness")
	s.Equal(board.PresenceStateIdle, eff["ses_stale_idle"], "idle is staleness-stable (a settle is terminal until a new turn)")
	// The authority class derivation rides the rows.
	for _, r := range snap.Rows {
		s.True(r.Authority, "opencode rows are authority-class")
	}
	// The channel is fresh: the beat just landed.
	s.False(snap.Channel.Stale, "a just-landed beat is not channel-down")
}

// TestPin_0073_ChannelHeartbeatStalenessAndEscalationDeadline — the
// §8.1 signal: a channel row 2m old is STALE (the channel-down
// direction) with the escalation deadline at lastBeat + 2h (one value
// everywhere — red-team F6); a workspace with NO row is the feature-off
// shape (not stale, not down).
func (s *BoardSuite) TestPin_0073_ChannelHeartbeatStalenessAndEscalationDeadline() {
	ws := s.seedWorkspace()
	absent := s.seedWorkspace()
	store := board.NewPresenceStore(s.pool)
	ctx := context.Background()
	now := time.Now().UTC()

	err := store.UpsertPresence(ctx, ws, nil, board.PresenceChannelIn{AgentdInstance: "agentd-test"})
	s.Require().NoError(err)
	// Age the beat 2 minutes (two missed 30s beats + poll slack).
	_, err = s.pool.Exec(ctx, `UPDATE presence_channels SET last_beat_at = $2 WHERE workspace_id=$1`, ws, now.Add(-2*time.Minute))
	s.Require().NoError(err)

	ch, err := store.ChannelState(ctx, ws, board.PresenceChannelStaleAfterDef, board.ChannelDownEscalationDefault, now)
	s.Require().NoError(err)
	s.True(ch.Stale, "a 2m-old beat is the channel-down signal")
	s.WithinDuration(now.Add(-2*time.Minute).Add(board.ChannelDownEscalationDefault), ch.DownEscalationAt, time.Second,
		"the escalation deadline is lastBeat + ChannelDownEscalation (the single 2h value)")

	chAbsent, err := store.ChannelState(ctx, absent, board.PresenceChannelStaleAfterDef, board.ChannelDownEscalationDefault, now)
	s.Require().NoError(err)
	s.False(chAbsent.Stale, "no row = the feature-off shape, never a false channel-down")
}

// TestPin_0073_PresenceWireVocabularyRefusedLoudly — the store's writer
// gate: states outside the vocabulary, mid_turn rows without a turn
// anchor, unknown harness classes, and oversized batches are REFUSED
// (never a silent half-landing).
func (s *BoardSuite) TestPin_0073_PresenceWireVocabularyRefusedLoudly() {
	ws := s.seedWorkspace()
	store := board.NewPresenceStore(s.pool)
	ctx := context.Background()

	cases := []struct {
		name string
		row  board.PresenceRowIn
	}{
		{"bad state", board.PresenceRowIn{SessionID: "s", State: "happy", StateSince: time.Now(), TurnStartedAt: ptrTime(time.Now())}},
		{"mid_turn without anchor", board.PresenceRowIn{SessionID: "s", State: board.PresenceStateMidTurn, StateSince: time.Now()}},
		{"bad harness", board.PresenceRowIn{SessionID: "s", State: board.PresenceStateIdle, StateSince: time.Now(), Harness: "vim"}},
		{"negative counter", board.PresenceRowIn{SessionID: "s", State: board.PresenceStateIdle, StateSince: time.Now(), ReactionSeq: -1}},
		{"missing stateSince", board.PresenceRowIn{SessionID: "s", State: board.PresenceStateIdle}},
	}
	for _, tc := range cases {
		err := store.UpsertPresence(ctx, ws, []board.PresenceRowIn{tc.row}, board.PresenceChannelIn{})
		s.Error(err, "wire drift must refuse: "+tc.name)
		var n int
		s.Require().NoError(s.pool.QueryRow(ctx, `SELECT count(*) FROM session_presence`).Scan(&n))
		s.Zero(n, "no row landed for the refused case: "+tc.name)
	}
}

// TestPin_PresenceRowsValidateIndividually — tsk-salted-shanty-stencils
// (the 2026-12-30 aacdc929 restart: one suspended_ask row without
// turnStartedAt refused its whole 50-row chunk). The writer validates
// row by row: the valid rows and the beat land, each refused row is
// reported with its index, session, and refusal; UpsertPresence's
// single-error view still classes the refusal as wire drift.
func (s *BoardSuite) TestPin_PresenceRowsValidateIndividually() {
	ws := s.seedWorkspace()
	store := board.NewPresenceStore(s.pool)
	ctx := context.Background()
	now := time.Now().UTC()

	rows := []board.PresenceRowIn{
		{SessionID: "ses_ok_mid", State: board.PresenceStateMidTurn, StateSince: now, TurnStartedAt: ptrTime(now), Harness: "opencode"},
		{SessionID: "ses_bad_ask", State: board.PresenceStateSuspendedAsk, StateSince: now, Harness: "opencode"},
		{SessionID: "ses_ok_idle", State: board.PresenceStateIdle, StateSince: now, Harness: "opencode"},
		{SessionID: "ses_bad_state", State: "happy", StateSince: now, Harness: "opencode"},
	}
	res, err := store.UpsertPresenceRows(ctx, ws, rows, board.PresenceChannelIn{AgentdInstance: "agentd-perrow"})
	s.Require().NoError(err, "a partially-drifted publication is not a whole refusal")
	s.Equal(2, res.Applied)
	s.Require().Len(res.Rejected, 2)
	s.Equal(1, res.Rejected[0].Index)
	s.Equal("ses_bad_ask", res.Rejected[0].SessionID)
	s.Contains(res.Rejected[0].Error, "turnStartedAt")
	s.Equal(3, res.Rejected[1].Index)
	s.Contains(res.Rejected[1].Error, "state outside vocabulary")

	var landed []string
	q, err := s.pool.Query(ctx, `SELECT session_id FROM session_presence WHERE workspace_id=$1 ORDER BY session_id`, ws)
	s.Require().NoError(err)
	for q.Next() {
		var sid string
		s.Require().NoError(q.Scan(&sid))
		landed = append(landed, sid)
	}
	q.Close()
	s.Equal([]string{"ses_ok_idle", "ses_ok_mid"}, landed, "the valid rows landed; the refused rows did not")
	ch, err := store.ChannelState(ctx, ws, board.PresenceChannelStaleAfterDef, board.ChannelDownEscalationDefault, now)
	s.Require().NoError(err)
	s.False(ch.Stale, "the beat landed with the partial publication")
	s.Equal(2, ch.SessionsPublished, "the beat counts the applied rows")

	// The single-error view: the valid rows still land, the refusal is
	// wire drift.
	err = store.UpsertPresence(ctx, ws, []board.PresenceRowIn{
		{SessionID: "ses_ok_again", State: board.PresenceStateIdle, StateSince: now, Harness: "opencode"},
		{SessionID: "ses_bad_again", State: board.PresenceStateMidTurn, StateSince: now, Harness: "opencode"},
	}, board.PresenceChannelIn{AgentdInstance: "agentd-perrow"})
	s.Require().ErrorIs(err, board.ErrPresenceWireDrift)
	var n int
	s.Require().NoError(s.pool.QueryRow(ctx, `SELECT count(*) FROM session_presence WHERE session_id='ses_ok_again'`).Scan(&n))
	s.Equal(1, n, "UpsertPresence lands the valid rows too")
}

// TestPin_0073_AskLoopEscalatesAtCap_NeverUnbounded — the F2 pin, the
// story's second acceptance criterion: a harness asking permission
// every command escalates origin ask_loop within AskEpisodeCap (3)
// ask-resolution cycles — never an unbounded pending_input loop. Two
// arms: the resume write (the design's exact placement — at the cap the
// coupling escalates INSTEAD of re-arming) and the stage arm (the
// publication-lag race close: the next ask's open escalates too).
func (s *BoardSuite) TestPin_0073_AskLoopEscalatesAtCap_NeverUnbounded() {
	ws := s.seedWorkspace()
	p := s.seedProject(ws, 4)
	e := s.seedEpic(p, board.EpicActive)
	task := s.seedTask(e, "0073-ask-loop", nil, false)

	c := s.claimOrFail(ws)
	assignee := s.reloadTask(task.ID).AssigneeSession
	s.Require().NotEmpty(assignee)

	store := board.NewPresenceStore(s.pool)
	ctx := context.Background()
	upsertEpisodes := func(n int) {
		s.Require().NoError(store.UpsertPresence(ctx, ws, []board.PresenceRowIn{{
			SessionID:     assignee,
			State:         board.PresenceStateSuspendedAsk,
			StateSince:    time.Now(),
			TurnStartedAt: ptrTime(time.Now()),
			AskEpisodes:   n,
			Harness:       "opencode",
		}}, board.PresenceChannelIn{AgentdInstance: "agentd-test"}))
	}

	// The seam the production wiring installs (the presence consult).
	s.recon.SetAskEpisodeSource(func(ctx context.Context, workspaceID, assigneeSession string) (int, bool) {
		row, ok, err := store.RowForAssignee(ctx, workspaceID, assigneeSession, board.PresenceFreshnessDefault, time.Now())
		if err != nil || !ok {
			return 0, false
		}
		return row.AskEpisodes, true
	})

	// Cycles 1-2: the coupling stages and resumes as today (the budget
	// has room — the orbit is BOUNDED, not suppressed).
	upsertEpisodes(1)
	s.pending.setState(assignee, board.PendingInputState{HasPendingInput: true, PendingPermissions: 1})
	res := s.sweep()
	s.Equal(1, res.PendingStaged)
	s.parkedPin(task.ID, board.StageInProgress, board.PendingOriginWorker)

	// Cycle 2's resolution: the resume write re-arms (episodes still
	// under the cap) — the ordinary coupling behavior.
	s.pending.setState(assignee, board.PendingInputState{})
	res = s.sweep()
	s.Equal(1, res.Resumes)
	s.NotEqual("", *s.rawTask(task.ID).ClaimToken, "the resume re-arms in place (the token is kept)")

	// Cycle 3 OPENS ordinarily (one leg of budget room left — the orbit
	// is bounded, not suppressed): the fresh ask stages as today.
	upsertEpisodes(2)
	s.pending.setState(assignee, board.PendingInputState{HasPendingInput: true, PendingPermissions: 1})
	res = s.sweep()
	s.Equal(1, res.PendingStaged)
	s.parkedPin(task.ID, board.StageInProgress, board.PendingOriginWorker)

	// Cycle 3's resolution lands with the budget EXHAUSTED (the fold
	// counted the third ask-resolution cycle) — the resume write
	// escalates origin ask_loop instead of re-arming (the design's
	// exact placement). The orbit terminates HERE.
	upsertEpisodes(3)
	s.pending.setState(assignee, board.PendingInputState{})
	s.sweep()
	s.parkedPin(task.ID, board.StageInProgress, "ask_loop")
	_, waitReason := s.waitDress(task.ID)
	s.Contains(waitReason, "ask loop", "the wait_reason names the orbit class (the owner question reads)")
	s.Equal(c.ClaimToken, *s.rawTask(task.ID).ClaimToken, "the ask_loop escalation keeps the claim (an owner question, never a kill)")

	// The orbit stays terminated: a later sweep with the budget still
	// exhausted and a fresh ask does NOT restage a worker-wait (the
	// ask_loop row is stable — never an unbounded loop).
	s.pending.setState(assignee, board.PendingInputState{HasPendingInput: true, PendingPermissions: 1})
	s.sweep()
	s.parkedPin(task.ID, board.StageInProgress, "ask_loop")
}

// TestPin_0073_StageArmClosesThePublicationLagRace — the F2 arm's race
// close: when the resume write misses the escalation by one publication
// tick (the count landed after the sweep's consult), the NEXT ask's
// open escalates at the stage arm — within the cap either way, never
// an unbounded loop.
func (s *BoardSuite) TestPin_0073_StageArmClosesThePublicationLagRace() {
	ws := s.seedWorkspace()
	p := s.seedProject(ws, 4)
	e := s.seedEpic(p, board.EpicActive)
	task := s.seedTask(e, "0073-ask-loop-stage", nil, false)

	s.claimOrFail(ws)
	assignee := s.reloadTask(task.ID).AssigneeSession
	s.Require().NotEmpty(assignee)

	store := board.NewPresenceStore(s.pool)
	ctx := context.Background()
	s.recon.SetAskEpisodeSource(func(ctx context.Context, workspaceID, assigneeSession string) (int, bool) {
		row, ok, err := store.RowForAssignee(ctx, workspaceID, assigneeSession, board.PresenceFreshnessDefault, time.Now())
		if err != nil || !ok {
			return 0, false
		}
		return row.AskEpisodes, true
	})

	// The budget exhausted and visible; the ask opens NOW — the stage
	// arm escalates instead of staging another worker-wait cycle.
	s.Require().NoError(store.UpsertPresence(ctx, ws, []board.PresenceRowIn{{
		SessionID: assignee, State: board.PresenceStateSuspendedAsk, StateSince: time.Now(),
		TurnStartedAt: ptrTime(time.Now()), AskEpisodes: 3, Harness: "opencode",
	}}, board.PresenceChannelIn{}))
	s.pending.setState(assignee, board.PendingInputState{HasPendingInput: true, PendingPermissions: 1})
	s.sweep()
	s.parkedPin(task.ID, board.StageInProgress, "ask_loop")
}

// TestPin_0073_NoPresenceRow_TodaysBehaviorVerbatim — the flag-off
// shape at the coupling: no presence row (the publisher never ran) ⇒
// the seam consults nothing and the coupling behaves byte-identically
// to pre-0073 (stage + resume, no escalation).
func (s *BoardSuite) TestPin_0073_NoPresenceRow_TodaysBehaviorVerbatim() {
	ws := s.seedWorkspace()
	p := s.seedProject(ws, 4)
	e := s.seedEpic(p, board.EpicActive)
	task := s.seedTask(e, "0073-flag-off-coupling", nil, false)

	s.claimOrFail(ws)
	assignee := s.reloadTask(task.ID).AssigneeSession

	store := board.NewPresenceStore(s.pool)
	s.recon.SetAskEpisodeSource(func(ctx context.Context, workspaceID, assigneeSession string) (int, bool) {
		row, ok, err := store.RowForAssignee(ctx, workspaceID, assigneeSession, board.PresenceFreshnessDefault, time.Now())
		if err != nil || !ok {
			return 0, false
		}
		return row.AskEpisodes, true
	})

	// Stage + resume: the ordinary #2127 coupling, untouched.
	s.pending.setState(assignee, board.PendingInputState{HasPendingInput: true, PendingPermissions: 1})
	res := s.sweep()
	s.Equal(1, res.PendingStaged)
	s.parkedPin(task.ID, board.StageInProgress, board.PendingOriginWorker)
	s.pending.setState(assignee, board.PendingInputState{})
	res = s.sweep()
	s.Equal(1, res.Resumes)
	row := s.rawTask(task.ID)
	s.False(row.PendingInput, "the resume cleared the flag (the pre-0073 behavior verbatim)")
	s.Nil(row.PendingOrigin)
}

func ptrTime(t time.Time) *time.Time { return &t }
