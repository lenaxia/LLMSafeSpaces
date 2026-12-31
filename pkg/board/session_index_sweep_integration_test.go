// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build integration

package board_test

// session_index_sweep_integration_test.go — the #2470 real-PG pins
// (born-red per docs/testing/bug-to-pin-procedure.md, #2416): the
// reconciler sweeps the index gap for EXACTLY the sessions the board
// already claims, and a registered claim RESOLVES where the pre-fix
// tree degraded.
//
// The three issue-named behaviors, pinned here because each one's truth
// lives in the real index row the sweep mints:
//
//  1. A spawned worker's claim resolves to a 3-word name — pre-repair
//     the read edge (which consults session_index) has no name for it
//     and omits the assignee (the #2420/#2446 symptom; full session ids
//     are never emitted).
//  2. The Workers group lists the spawned workers — the sidebar is
//     built from the session index; the pin asserts the repaired claim's
//     session is LISTABLE (a live index row carrying the minted phrase —
//     the exact shape the registry pull and the Workers folder ship).
//  3. The claim-identity chain resolves for registered claims — a live
//     claim whose session the index cannot resolve is the phantom reap's
//     victim (the generation_unhealthy spam / ghost-claim cascade's
//     verdict); post-sweep the SAME shape survives (0 reaps, the claim
//     intact), and a claim whose row is DELETED (not repairable) is
//     still the reap's jurisdiction (no resurrection).
//
// Born-red evidence: against the pre-fix tree the sweep phase did not
// exist — pin 1 RED (the claim renders raw+flagged forever, the index
// row never lands), pin 2 RED (nothing listable), pin 3's survive-leg
// RED (the reap verdicts the live claim a phantom). First-hand A/B in
// the worklog.
//
// The suite's fakeSpawner does NOT register (the pre-fix production
// shape preserved deliberately — the pin must watch the SWEEP do the
// repair, never do it itself). The suite's 200ms lease is renewed
// before every sweep: a lapsed lease is RC1's reclaim, and the pins
// need the claim LIVE through the pass (the phantom arm's
// lease_expires_at >= now() predicate).

import (
	"context"
	"sync"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/lenaxia/llmsafespaces/pkg/board"
	"github.com/lenaxia/llmsafespaces/pkg/shortid"
)

// sweepRegistrar is the pin's stand-in for the production
// sessionindex.Service.Adopt (session anti-entropy ID1) — the SAME wire
// contract: a by-id harness probe (here: the harnessGone set answers
// "gone", every other id "live"), then, only on live, a real 3-word
// phrase row in session_index. The mint discipline's own pins live with
// the database service; this pin watches the SWEEP call the seam and the
// row land (or not).
type sweepRegistrar struct {
	pool        *pgxpool.Pool
	mu          sync.Mutex
	calls       []string
	harnessGone map[string]bool
}

func (r *sweepRegistrar) Adopt(ctx context.Context, workspaceID, sessionID string) string {
	r.mu.Lock()
	r.calls = append(r.calls, sessionID)
	gone := r.harnessGone[sessionID]
	r.mu.Unlock()
	if gone {
		return ""
	}
	phrase, err := shortid.MintPhrase()
	if err != nil {
		return ""
	}
	if _, err := r.pool.Exec(ctx,
		`INSERT INTO session_index (workspace_id, session_id, short_id, message_count, updated_at)
		 VALUES ($1, $2, $3, 0, NOW())
		 ON CONFLICT (workspace_id, session_id) DO NOTHING`,
		workspaceID, sessionID, phrase); err != nil {
		return ""
	}
	return phrase
}

// Observe is the read edges' update-only identity read: the existing
// row's phrase, never a birth.
func (r *sweepRegistrar) Observe(ctx context.Context, workspaceID, sessionID string) string {
	var phrase *string
	if err := r.pool.QueryRow(ctx,
		`SELECT short_id FROM session_index WHERE workspace_id=$1 AND session_id=$2`,
		workspaceID, sessionID).Scan(&phrase); err != nil || phrase == nil {
		return ""
	}
	return *phrase
}

func (r *sweepRegistrar) registeredCalls() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.calls...)
}

// indexPhraseFor reads the minted phrase for one session ("" = no live
// row — the listability verdict the Workers group rides).
func (s *BoardSuite) indexPhraseFor(ws, sessionID string) string {
	var phrase *string
	err := s.pool.QueryRow(context.Background(),
		`SELECT short_id FROM session_index
		 WHERE workspace_id=$1 AND session_id=$2 AND deleted_at IS NULL`,
		ws, sessionID).Scan(&phrase)
	if err != nil || phrase == nil {
		return ""
	}
	return *phrase
}

// clearSessionIndex removes the workspace's index rows (the suite
// truncate does not cover session_index — the board suites never wrote
// it before #2470).
func (s *BoardSuite) clearSessionIndex(ws string) {
	_, err := s.pool.Exec(context.Background(), `DELETE FROM session_index WHERE workspace_id=$1`, ws)
	s.Require().NoError(err)
}

// renewClaimLease keeps the claim LIVE through a sweep pass (the suite
// lease is 200ms; a lapsed lease is RC1's reclaim, which would clear
// the claim the pin is watching).
func (s *BoardSuite) renewClaimLease(taskID string) {
	_, err := s.pool.Exec(context.Background(),
		`UPDATE tasks SET lease_expires_at = now() + interval '30 seconds' WHERE id=$1`, taskID)
	s.Require().NoError(err)
}

// ageClaimPastPhantomGrace puts the claim's mint age outside the
// phantom reap's grace (the clock seam — the reap scans claims older
// than the grace only) so the phantom verdict is IN RANGE for the pin's
// arms.
func (s *BoardSuite) ageClaimPastPhantomGrace(taskID string) {
	_, err := s.pool.Exec(context.Background(),
		`UPDATE tasks SET last_progress_at = now() - interval '11 minutes' WHERE id=$1`, taskID)
	s.Require().NoError(err)
}

// seedClaimedStory seeds workspace/project/epic/story and claims it
// through the engine (the fakeSpawner stamps "sess-<short>" as the
// assignee — the raw harness id, unregistered: the pre-fix production
// shape). Returns the workspace id, the claim, and the stamped raw
// assignee read from the row.
func (s *BoardSuite) seedClaimedStory() (string, *board.Claim, string) {
	ws := s.seedWorkspace()
	p := s.seedProject(ws, 2)
	e := s.seedEpic(p, board.EpicActive)
	s.seedTask(e, "index-sweep-story", nil, false)
	c := s.claimOrFail(ws)
	row := s.rawTask(c.TaskID)
	s.Require().NotNil(row.Assignee, "the spawn stamp landed")
	return ws, c, *row.Assignee
}

// sweepReconWith builds the pin's reconciler with the registrar seam
// (the #2470 option) and no spawn seam (the dispatch drive stays inert
// — the default suite reconciler posture).
func (s *BoardSuite) sweepReconWith(reg *sweepRegistrar) *board.Reconciler {
	return board.NewReconciler(s.pool, s.cfg,
		board.WithWorkerAborter(s.aborter.Abort),
		board.WithSessionIndexRegistrar(reg),
	)
}

// TestPin_IndexSweepRegistersUnindexedBoardClaims — the #2470 sweep's
// core pin: a live board-claimed session absent from the index is
// REGISTERED by the reconciler's pass (exactly-once — the second sweep
// is a no-op), and the minted row is the 3-word phrase the registry
// pull / Workers group ship. Born-red: pre-fix the sweep phase did not
// exist and the gap persisted forever (the accident paths' corpse).
func (s *BoardSuite) TestPin_IndexSweepRegistersUnindexedBoardClaims() {
	ws, c, assignee := s.seedClaimedStory()
	defer s.clearSessionIndex(ws)

	// Pre-state: the claim's session has NO index row (the #2470 gap —
	// the fakeSpawner preserves the pre-fix production shape: no
	// registration at the mint). The row is the unaddressable state the
	// accident paths used to paper over.
	s.Require().Empty(s.indexPhraseFor(ws, assignee),
		"pre-state: the claimed session is unregistered (the #2470 gap)")

	reg := &sweepRegistrar{pool: s.pool}
	recon := s.sweepReconWith(reg)
	s.renewClaimLease(c.TaskID)
	res, err := recon.Sweep(context.Background())
	s.Require().NoError(err)
	s.Require().Equal(1, res.SessionIndexRepairs,
		"the sweep repairs exactly the one board-claimed gap")

	phrase := s.indexPhraseFor(ws, assignee)
	s.Require().NotEmpty(phrase, "the repaired session carries a minted phrase")
	s.Require().True(shortid.IsShortIDForm(phrase),
		"the minted identity is the 3-word phrase form, got %q", phrase)
	s.Require().Equal([]string{assignee}, reg.registeredCalls(),
		"exactly the claimed session was minted for — never a phantom")

	// Idempotent: the second sweep finds no gap (the convergence the
	// accident paths never provided).
	s.renewClaimLease(c.TaskID)
	res2, err := recon.Sweep(context.Background())
	s.Require().NoError(err)
	s.Require().Equal(0, res2.SessionIndexRepairs, "the repaired gap never re-repairs")
}

// TestPin_RegisteredClaimResolvesToThreeWordName — issue pin 1: a
// spawned worker's claim resolves to a 3-word name on the read edge;
// the omitted-assignee shape is the pinned pre-repair contrast.
// Issue pin 2 rides the same truth: the repaired row is LISTABLE (the
// registry pull's shape) — the Workers group lists the spawned workers
// because the index now carries them.
func (s *BoardSuite) TestPin_RegisteredClaimResolvesToThreeWordName() {
	ws, c, assignee := s.seedClaimedStory()
	defer s.clearSessionIndex(ws)

	// The pre-repair shape: with no index row the read edge has no
	// phrase and OMITS the assignee (never the raw harness id).
	t0, err := s.svc.GetTask(context.Background(), c.TaskID, "")
	s.Require().NoError(err)
	s.Require().NotNil(t0)
	s.Require().Empty(t0.AssigneeSession,
		"pre-state: the unregistered claim's assignee is omitted, never raw")

	reg := &sweepRegistrar{pool: s.pool}
	recon := s.sweepReconWith(reg)
	s.renewClaimLease(c.TaskID)
	_, err = recon.Sweep(context.Background())
	s.Require().NoError(err)

	// Post-sweep: the claim resolves to the 3-word name.
	t := s.reloadTask(c.TaskID)
	s.Require().NotEmpty(t.AssigneeSession, "the claim carries its assignee")
	s.Require().True(shortid.IsShortIDForm(t.AssigneeSession),
		"the resolved assignee is the 3-word phrase, got %q", t.AssigneeSession)
	s.Require().NotEqual(assignee, t.AssigneeSession,
		"the rendered identity is the minted phrase, never the raw id")

	// Issue pin 2: the repaired session is LISTABLE from the index —
	// the exact shape the Workers group / registry pull enumerate.
	listed := s.indexPhraseFor(ws, assignee)
	s.Require().NotEmpty(listed, "the spawned worker is listed (index row live with its phrase)")
}

// TestPin_RegisteredClaimSurvivesThePhantomVerdict — issue pin 3: the
// claim-identity chain resolves for registered claims. A live claim
// whose session is unresolvable is the phantom reap's victim (the
// generation_unhealthy spam / ghost-claim cascade's verdict, level-
// triggered every sweep); post-sweep the SAME claim survives with its
// identity intact. The DELETED-row gap is still the reap's: the sweep
// never resurrects (the mint cannot un-delete), the reap converges it.
func (s *BoardSuite) TestPin_RegisteredClaimSurvivesThePhantomVerdict() {
	ws, c, assignee := s.seedClaimedStory()
	defer s.clearSessionIndex(ws)

	// Age the claim past the mint-age grace (the clock seam — the reap
	// scans claims older than the grace only) so the phantom verdict is
	// IN RANGE for both arms.
	s.ageClaimPastPhantomGrace(c.TaskID)

	reg := &sweepRegistrar{pool: s.pool}
	recon := s.sweepReconWith(reg)

	// The FIXED arm: the sweep repairs the gap BEFORE the phantom phase
	// reads it — 0 reaps, the claim survives (pre-fix this reaped: the
	// born-red shape the cascade rode).
	s.renewClaimLease(c.TaskID)
	res, err := recon.Sweep(context.Background())
	s.Require().NoError(err)
	s.Require().Equal(1, res.SessionIndexRepairs, "the gap was repairable and repaired")
	s.Require().Equal(0, res.PhantomReaps,
		"a repairable gap never reaches the phantom verdict (the #2420 cascade's root)")
	row := s.rawTask(c.TaskID)
	s.Require().NotNil(row.ClaimToken, "the live claim survives the sweep")
	s.Require().Equal(c.ClaimToken, *row.ClaimToken)

	// The DELETED-row arm: the same claim shape whose index row is
	// deleted (a real death — pod refresh, operator delete) is NOT
	// repaired by the sweep (no resurrection) and REMAINS the reap's
	// jurisdiction: the next sweep reaps it, converging the row through
	// the ordinary machinery.
	_, err = s.pool.Exec(context.Background(),
		`UPDATE session_index SET deleted_at = now() WHERE workspace_id=$1 AND session_id=$2`, ws, assignee)
	s.Require().NoError(err)
	s.ageClaimPastPhantomGrace(c.TaskID)
	s.renewClaimLease(c.TaskID)
	res2, err := recon.Sweep(context.Background())
	s.Require().NoError(err)
	s.Require().Equal(0, res2.SessionIndexRepairs,
		"a deleted row is never re-registered (no resurrection — the #1817 ghost-row class)")
	s.Require().GreaterOrEqual(res2.PhantomReaps, 1,
		"the genuinely-dead claim is the reap's verdict — the sweep never shields it")
}

// TestPin_PhraseFormRowlessClaimIsNeverMintedFor — the sweep's
// phrase-form guard, pinned (review r0, finding 1): a claim whose
// assignee_session is PHRASE-shaped and has NO index row is never
// minted for — Register(phrase) would create the #1817 phantom-row
// class (a session row keyed by the phrase itself), with the repair
// count even ticking. The rowless phrase-form claim remains the reap's
// jurisdiction (a regression removing the guard reds BOTH assertions:
// repairs would tick to 1 AND a phrase-keyed row would appear).
func (s *BoardSuite) TestPin_PhraseFormRowlessClaimIsNeverMintedFor() {
	ws, c, _ := s.seedClaimedStory()
	defer s.clearSessionIndex(ws)

	// The #1850 durable-identity shape: the stored assignee is the
	// wire PHRASE (the row's identity was rewritten to the durable
	// form), and the index row is GONE (the death the reap's machinery
	// owns). A fixed 3-word phrase — the #1756 shape.
	phraseID := "calm-quartz-hums"
	_, err := s.pool.Exec(context.Background(),
		`UPDATE tasks SET assignee_session=$1 WHERE id=$2`, phraseID, c.TaskID)
	s.Require().NoError(err)
	s.ageClaimPastPhantomGrace(c.TaskID)

	reg := &sweepRegistrar{pool: s.pool}
	recon := s.sweepReconWith(reg)
	s.renewClaimLease(c.TaskID)
	res, err := recon.Sweep(context.Background())
	s.Require().NoError(err)
	s.Require().Equal(0, res.SessionIndexRepairs,
		"a phrase-form rowless claim is NEVER minted for — the #1817 phantom-row class")
	s.Require().Empty(reg.registeredCalls(),
		"the registrar was never called with the phrase id")
	s.Require().Empty(s.indexPhraseFor(ws, phraseID),
		"no index row exists keyed by the phrase — the ghost-row class cannot appear")
	s.Require().GreaterOrEqual(res.PhantomReaps, 1,
		"the rowless phrase-form claim is the reap's jurisdiction — the sweep never shields it")
}

// TestPin_PhraseFormResolvedClaimIsNotAGap — the durable-identity
// arm: a phrase-form assignee whose identity RESOLVES through the
// index's phrase form (the #1850 rewrite with a live row) is not a
// gap — no mint (the dual-form gap predicate matches), and the claim
// survives the phantom verdict (the reap's own resolution shape
// answers the phrase form).
func (s *BoardSuite) TestPin_PhraseFormResolvedClaimIsNotAGap() {
	ws, c, rawAssignee := s.seedClaimedStory()
	defer s.clearSessionIndex(ws)

	// Mint the session under its RAW id, then rewrite the stored
	// assignee to the PHRASE form (the #1850 durable-identity shape
	// with a live resolving row).
	phrase, err := shortid.MintPhrase()
	s.Require().NoError(err)
	_, err = s.pool.Exec(context.Background(),
		`INSERT INTO session_index (workspace_id, session_id, short_id, message_count, updated_at)
		 VALUES ($1, $2, $3, 0, NOW())
		 ON CONFLICT (workspace_id, session_id) DO NOTHING`, ws, rawAssignee, phrase)
	s.Require().NoError(err)
	_, err = s.pool.Exec(context.Background(),
		`UPDATE tasks SET assignee_session=$1 WHERE id=$2`, phrase, c.TaskID)
	s.Require().NoError(err)
	s.ageClaimPastPhantomGrace(c.TaskID)

	reg := &sweepRegistrar{pool: s.pool}
	recon := s.sweepReconWith(reg)
	s.renewClaimLease(c.TaskID)
	res, err := recon.Sweep(context.Background())
	s.Require().NoError(err)
	s.Require().Equal(0, res.SessionIndexRepairs,
		"a phrase-form assignee whose identity resolves through the index is NOT a gap")
	s.Require().Empty(reg.registeredCalls(), "no mint — the dual-form resolution answers")
	s.Require().Equal(0, res.PhantomReaps,
		"the resolving claim survives the phantom verdict (the reap answers the phrase form)")
}

// TestPin_IndexSweepNeverRemintsTombstoned — session anti-entropy S4
// criterion 1, the board-sweep leg: a claim whose session was DELETED
// (the delete tail removed the row and wrote the durable tombstone) is
// not a repairable gap, however late the sweep runs — the registrar is
// never called and no row comes back. The claim stays the phantom
// reap's jurisdiction. Born-red: without the tombstone exclusion the
// gap predicate matched (no row in either form) and the sweep re-minted
// the deleted session's row (inventory-A G3, the resurrection vector).
func (s *BoardSuite) TestPin_IndexSweepNeverRemintsTombstoned() {
	ws, c, assignee := s.seedClaimedStory()
	defer s.clearSessionIndex(ws)
	_, err := s.pool.Exec(context.Background(),
		`INSERT INTO session_tombstones (workspace_id, session_id, deleted_at)
		 VALUES ($1, $2, now() - interval '31 minutes')`, ws, assignee)
	s.Require().NoError(err)
	defer func() {
		_, _ = s.pool.Exec(context.Background(), `DELETE FROM session_tombstones WHERE workspace_id=$1`, ws)
	}()
	s.ageClaimPastPhantomGrace(c.TaskID)

	reg := &sweepRegistrar{pool: s.pool}
	recon := s.sweepReconWith(reg)
	s.renewClaimLease(c.TaskID)
	res, err := recon.Sweep(context.Background())
	s.Require().NoError(err)
	s.Require().Equal(0, res.SessionIndexRepairs, "a tombstoned session is never re-registered")
	s.Require().Empty(reg.registeredCalls(), "the registrar is never called for a deleted session")
	s.Require().Empty(s.indexPhraseFor(ws, assignee), "no index row came back")
	s.Require().GreaterOrEqual(res.PhantomReaps, 1, "the dead claim is the phantom reap's verdict")
}

// TestPin_IndexSweepNeverMintsForASessionTheHarnessLacks — session
// anti-entropy ID1: the #2470 re-mint is gone. A claim whose session the
// harness does not hold (deleted harness-side, never tombstoned here) is
// resolved through the registry's adopter, whose by-id probe answers
// gone — so no row is created, and the claim stays the phantom reap's
// verdict. Pre-ID1 the sweep's Register minted a row for any claimed id.
func (s *BoardSuite) TestPin_IndexSweepNeverMintsForASessionTheHarnessLacks() {
	ws, c, assignee := s.seedClaimedStory()
	defer s.clearSessionIndex(ws)
	s.ageClaimPastPhantomGrace(c.TaskID)

	reg := &sweepRegistrar{pool: s.pool, harnessGone: map[string]bool{assignee: true}}
	recon := s.sweepReconWith(reg)
	s.renewClaimLease(c.TaskID)
	res, err := recon.Sweep(context.Background())
	s.Require().NoError(err)
	s.Require().Equal([]string{assignee}, reg.registeredCalls(), "the gap went to the adopter")
	s.Require().Equal(0, res.SessionIndexRepairs, "a session the harness lacks is never adopted")
	s.Require().Empty(s.indexPhraseFor(ws, assignee), "no index row was minted")
	s.Require().GreaterOrEqual(res.PhantomReaps, 1, "the dead claim is the phantom reap's verdict")
}
