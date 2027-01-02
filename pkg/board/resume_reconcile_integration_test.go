// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build integration

package board_test

// resume_reconcile_integration_test.go — the 2026-12-15 dispatch-starvation
// incident's fix pins (tsk-open-moonlight-strolls). The incident, reproduced
// here instrumented and born-red first:
//
//   A compute refresh killed every worker session but NONE of their
//   claims' leases (24h TTL). Three arms each declined to converge the
//   ghost claims — the ladder is lapse-keyed (a live lease is invisible),
//   the phantom reap's vouch is session-index EXISTENCE (control-plane
//   rows persist across the pod recreation), and the slot gate counted
//   the ghosts (lease >= now) — so the dispatcher minted ZERO claims for
//   ~8 hours while the ready set sat unclaimed. The idle-suspend then
//   entombed the starvation: the drive skips suspended workspaces and the
//   freeze renews the ghost leases forever, so even a FREE slot (the 15:1x
//   observation: 1/2 in use) minted nothing.
//
// The fix is the lease→session→claim-token chain reconcile
// (resume_reconcile.go): a live, grace-aged claim whose owning session
// shows NO live-process evidence (not in the workspace's live session
// set, no fresh working-state presence row) is reaped — depose-or-lapse —
// BEFORE the dispatch drive in the same sweep, and the row converges
// through the ordinary machinery (RC1 reclaim → drive re-claim through
// the gate).
//
// Every pin here keys the DISABLED posture (ResumeReconcileGrace <= 0 —
// the born-red control) or the pre-arm world to the incident's shape.

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/pkg/board"
)

// fakeSessionLiveSource is the live-process leg's test seam: per-workspace
// sets (the wsstate ACTIVE set's shape), an optional DARK error (the
// outage posture), and an optional nil-set posture.
type fakeSessionLiveSource struct {
	mu   sync.Mutex
	sets map[string]map[string]bool
	err  error
}

func (f *fakeSessionLiveSource) LiveSessions(_ context.Context, ws string) (map[string]bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return nil, f.err
	}
	set := f.sets[ws]
	if set == nil {
		return map[string]bool{}, nil
	}
	out := make(map[string]bool, len(set))
	for k := range set {
		out[k] = true
	}
	return out, nil
}

func (f *fakeSessionLiveSource) setLive(ws string, sessions ...string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	set := map[string]bool{}
	for _, s := range sessions {
		set[s] = true
	}
	if f.sets == nil {
		f.sets = map[string]map[string]bool{}
	}
	f.sets[ws] = set
}

func (f *fakeSessionLiveSource) failWith(err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.err = err
}

// resumeRecon builds a reconciler for the chain-reconcile pins: the spawn
// seam (the dispatch drive live), the freeze seam, and the chain arm's
// test-scale grace. grace <= 0 leaves the config's zero — the DISABLED
// posture (the born-red control).
func (s *BoardSuite) resumeRecon(src *fakeSuspendSource, live board.SessionLiveSource, grace time.Duration) *board.Reconciler {
	cfg := s.cfg
	cfg.ResumeReconcileGrace = grace
	cfg.LeaseDuration = 10 * time.Second // the 24h-TTL analog: a lease that will not lapse inside the test
	opts := []board.Option{
		board.WithWorkerSpawner(s.spawner.Spawn),
		board.WithWorkerAborter(s.aborter.Abort),
		board.WithPRDriftSource(s.drift),
		board.WithPendingInputSource(s.pending),
		board.WithFailpoint(s.fps.fp),
	}
	if src != nil {
		opts = append(opts, board.WithSuspendSource(src))
	}
	if live != nil {
		opts = append(opts, board.WithSessionLiveSource(live))
	}
	return board.NewReconciler(s.pool, cfg, opts...)
}

// claimRegistered claims the next task AND registers the spawned
// session as a LIVE index row — the pre-refresh world, faithfully: the
// supervisor's registration rides the spawn's effects, so the registry
// resolves every working session (and — the incident's poison — keeps
// resolving it after the refresh killed the process, which is exactly
// why the chain reconcile cannot ride session-existence).
func (s *BoardSuite) claimRegistered(ws string) *board.Claim {
	c := s.claimOrFail(ws)
	s.registerSession(ws, "sess-"+c.Task.ShortID)
	return c
}

// allTasksDump renders every task row for failure diagnostics (the
// starved-window assertion's evidence dump: the ghost rows, the ready
// row, and each claim's lease liveness, inline in the failure message).
func (s *BoardSuite) allTasksDump() string {
	rows, err := s.pool.Query(context.Background(),
		`SELECT short_id, stage, claim_token IS NOT NULL, lease_expires_at > now() FROM tasks ORDER BY created_at`)
	if err != nil {
		return "dump err: " + err.Error()
	}
	defer rows.Close()
	out := ""
	for rows.Next() {
		var sid, stage string
		var tok, live bool
		_ = rows.Scan(&sid, &stage, &tok, &live)
		out += fmt.Sprintf("[%s %s tok=%v leaseLive=%v] ", sid, stage, tok, live)
	}
	return out
}

// ageMintRefreshLeaseLong ages a claim's mint past any test grace while
// REFRESHING its lease — the ghost shape: a live lease no lapse-keyed arm
// will ever see, a mint the grace window has closed on.
func (s *BoardSuite) ageMintRefreshLeaseLong(taskID string) {
	_, err := s.pool.Exec(context.Background(), `
		UPDATE tasks SET stage_entered_at = now() - interval '1 hour',
			last_progress_at = now() - interval '1 hour',
			lease_expires_at = now() + interval '10 minutes'
		WHERE id=$1`, taskID)
	s.Require().NoError(err)
}

// TestResumeReconcile_RefreshStarvationBornRed_ThenUnstarves — THE INCIDENT
// VERBATIM, born-red first (the disabled posture = the starved window), then
// the fix's ordering assertion (reap, then feed — the starved window never
// re-opens).
func (s *BoardSuite) TestResumeReconcile_RefreshStarvationBornRed_ThenUnstarves() {
	ctx := context.Background()
	ws := s.seedWorkspace()
	p := s.seedProject(ws, 2)
	e := s.seedEpic(p, board.EpicActive)
	holderA := s.seedTask(e, "ghost-a-delivered", nil, false)
	holderB := s.seedTask(e, "ghost-b-holder", nil, false)
	waiter := s.seedTask(e, "ready-waiter", nil, false)

	// Pre-refresh: two workers hold the two slots, their sessions
	// registered LIVE in the index (the registry's verdict: alive).
	liveSrc := &fakeSessionLiveSource{}
	liveSrc.setLive(ws, "sess-"+holderA.ShortID, "sess-"+holderB.ShortID)
	frozenSrc := &fakeSuspendSource{}
	// The claim service rides the INCIDENT's lease arithmetic: a long
	// TTL the window under test never outlives (the 24h analog — the
	// suite's 200ms default would expire the ghosts mid-window and
	// unstarve them through the ordinary lapse path, hiding the
	// mechanism this pin exists to prove).
	svcCfg := s.cfg
	svcCfg.LeaseDuration = 10 * time.Second
	s.svc = board.NewService(s.pool, svcCfg,
		board.WithWorkerSpawner(s.spawner.Spawn),
		board.WithSuspendSource(frozenSrc),
		board.WithSessionLiveSource(liveSrc))
	cA := s.claimRegistered(ws)
	require.Equal(s.T(), holderA.ID, cA.TaskID)
	cB := s.claimRegistered(ws)
	require.Equal(s.T(), holderB.ID, cB.TaskID)
	require.Equal(s.T(), 2, s.inProgressCount(p.ID), "both slots occupied pre-refresh")
	spawnBaseline := s.spawner.count() // the two claims' own spawns — the drive has minted nothing yet

	// THE COMPUTE REFRESH: sessions die. The control-plane truth — the
	// session_index rows PERSIST (nothing deletes them), the claims keep
	// their LIVE leases, and the workers never write again. The live set
	// goes empty (the wsstate boot-epoch converge pass clears a
	// proven-restarted pod's stale entries — the process evidence died
	// with the pod).
	liveSrc.setLive(ws)

	// --- THE STARVED WINDOW (the disabled posture: the born-red control).
	// The arm is OFF (grace 0 — a hand-built config's posture); the drive
	// runs (a spawner is wired); the ghost claims hold both slots.
	disabled := s.resumeRecon(frozenSrc, liveSrc, 0)
	s.ageMintRefreshLeaseLong(holderA.ID)
	s.ageMintRefreshLeaseLong(holderB.ID)
	for i := 0; i < 4; i++ {
		res := func() board.SweepResult {
			r, err := disabled.Sweep(ctx)
			s.Require().NoError(err)
			return r
		}()
		require.Equal(s.T(), 0, res.ResumeReaps, "sweep %d: the disabled arm never reaps", i)
		require.Equal(s.T(), 0, res.Dispatched, "sweep %d: zero mints — the slot gate counts the ghost (the starved window)", i)
	}
	row := s.rawTask(waiter.ID)
	require.Equal(s.T(), board.StageBacklog, row.Stage, "the ready set sat unclaimed the whole window")
	require.Equal(s.T(), spawnBaseline, s.spawner.count(), "the dispatcher minted ZERO claims for the starved window (the incident's headline); spawns=%v rows=%v", s.spawner.callsSlice(), s.allTasksDump())

	// --- THE SUSPEND AMPLIFIER (the 15:1x contradiction): the idle-suspend
	// fires on the induced idleness. Free one slot first (ghost-a's worker
	// DELIVERED its story before the refresh — the row reached in_review
	// claim-less: a fleet member, not a slot member).
	_, err := s.pool.Exec(ctx, `
		UPDATE tasks SET stage='in_review', stage_entered_at=now(),
			claim_token=NULL, lease_expires_at=NULL
		WHERE id=$1`, holderA.ID)
	s.Require().NoError(err)
	// While suspended the drive SKIPS the workspace — the free slot mints
	// nothing — and the freeze RENEWS the ghost's lease forever.
	frozenSrc.setSuspended(ws)
	_, err = disabled.Sweep(ctx)
	s.Require().NoError(err)
	var leaseBefore time.Time
	s.Require().NoError(s.pool.QueryRow(ctx,
		`SELECT lease_expires_at FROM tasks WHERE id=$1`, holderB.ID).Scan(&leaseBefore))
	require.True(s.T(), leaseBefore.After(time.Now()), "the freeze renews the ghost's lease while suspended")
	// Expire the ghost's lease mid-suspension: the freeze renews it again —
	// the ghost NEVER leaves the victim set (the amplifier's mechanism).
	_, err = s.pool.Exec(ctx, `UPDATE tasks SET lease_expires_at = now() - interval '1 millisecond' WHERE id=$1`, holderB.ID)
	s.Require().NoError(err)
	_, err = disabled.Sweep(ctx)
	s.Require().NoError(err)
	var leaseAfter time.Time
	s.Require().NoError(s.pool.QueryRow(ctx,
		`SELECT lease_expires_at FROM tasks WHERE id=$1`, holderB.ID).Scan(&leaseAfter))
	require.True(s.T(), leaseAfter.After(time.Now()), "the freeze renews the lapsed ghost mid-suspension — the lease never lapses while suspended")
	require.Equal(s.T(), spawnBaseline, s.spawner.count(), "still zero mints with a FREE slot — the drive skips a suspended workspace (the 1/2 contradiction)")

	// --- THE RESUME (the fix): the freeze lifts; the chain reconcile runs
	// BEFORE the dispatch in the same sweep. The sessions are dead (the
	// live set is empty; the index rows persist — existence is not
	// evidence); the ghost's lease is live (the freeze renewed it); the
	// arm reaps it and the dispatch re-opens.
	frozenSrc.clear()
	enabled := s.resumeRecon(frozenSrc, liveSrc, 500*time.Millisecond)
	s.ageMintRefreshLeaseLong(holderB.ID) // the mint is long past the grace
	time.Sleep(600 * time.Millisecond)    // the grace window closes

	res := func() board.SweepResult {
		r, err := enabled.Sweep(ctx)
		s.Require().NoError(err)
		return r
	}()
	require.Equal(s.T(), 1, res.ResumeReaps, "the ghost's stale lease was reaped at the resume edge")
	require.Equal(s.T(), 1, res.Dispatched, "THE ORDERING ASSERTION: the dispatch re-opens in the SAME sweep — reap, then feed")
	require.Greater(s.T(), s.spawner.count(), 0, "a fresh worker was spawned the sweep the reap landed")
	row = s.rawTask(waiter.ID)
	require.Equal(s.T(), board.StageInProgress, row.Stage, "the ready-waiter was claimed the sweep the reap landed")
	require.NotNil(s.T(), row.ClaimToken, "a fresh claim minted through the gate")

	// The ghost's row converges through the ordinary machinery: RC1
	// reclaims the tokenless row (next sweep), the drive re-claims it
	// through the gate (the sweep after).
	_, err = enabled.Sweep(ctx)
	s.Require().NoError(err)
	row = s.rawTask(holderB.ID)
	require.Equal(s.T(), board.StageBacklog, row.Stage, "RC1 reclaimed the reaped row")
	s.clearTaskBackoff(holderB.ID)
	_, err = enabled.Sweep(ctx)
	s.Require().NoError(err)
	row = s.rawTask(holderB.ID)
	require.Equal(s.T(), board.StageInProgress, row.Stage, "the reaped row re-claimed through the gate — the backlog converged")
	require.Equal(s.T(), 2, s.inProgressCount(p.ID), "both slots held by FRESH claims")

	// The audit trail names the chain verdict.
	s.hasEventWith(holderB.ID, "reclaim", "stale_lease_owner")
}

// TestResumeReconcile_RestoredLiveSessionVouched — the freeze's clean-resume
// property survives the fix: a session with a LIVE process (in the workspace's
// live set) is NEVER reaped, whatever its mint age; and a fresh working-state
// presence row (mid_turn) vouches a session the live leg cannot see (a turn
// attestation IS a live process).
func (s *BoardSuite) TestResumeReconcile_RestoredLiveSessionVouched() {
	ctx := context.Background()
	ws := s.seedWorkspace()
	p := s.seedProject(ws, 2)
	e := s.seedEpic(p, board.EpicActive)
	held := s.seedTask(e, "live-holder", nil, false)

	liveSrc := &fakeSessionLiveSource{}
	liveSrc.setLive(ws, "sess-"+held.ShortID)
	frozenSrc := &fakeSuspendSource{}
	s.svc = board.NewService(s.pool, s.cfg,
		board.WithWorkerSpawner(s.spawner.Spawn),
		board.WithSuspendSource(frozenSrc),
		board.WithSessionLiveSource(liveSrc))
	c := s.claimRegistered(ws)
	s.ageMintRefreshLeaseLong(c.TaskID)

	enabled := s.resumeRecon(frozenSrc, liveSrc, 500*time.Millisecond)
	time.Sleep(600 * time.Millisecond)
	res := func() board.SweepResult {
		r, err := enabled.Sweep(ctx)
		s.Require().NoError(err)
		return r
	}()
	require.Equal(s.T(), 0, res.ResumeReaps, "a LIVE session's claim is never reaped (the quiet-wake class: the session can continue the claim)")
	row := s.rawTask(held.ID)
	require.Equal(s.T(), board.StageInProgress, row.Stage, "the claim holds")
	require.NotNil(s.T(), row.ClaimToken, "the claim token untouched")

	// The presence leg: a session NOT in the live set but publishing a
	// FRESH working-state row (mid_turn) is provably working this claim.
	other := s.seedTask(e, "presence-holder", nil, false)
	_ = s.claimRegistered(ws)
	s.ageMintRefreshLeaseLong(other.ID)
	_, err := s.pool.Exec(ctx, `
		INSERT INTO session_presence (workspace_id, session_id, state, state_since, published_at)
		VALUES ($1, $2, 'mid_turn', now(), now())`, ws, "sess-"+other.ShortID)
	s.Require().NoError(err)
	_, err = enabled.Sweep(ctx)
	s.Require().NoError(err)
	require.Equal(s.T(), 0, s.rawTask(other.ID).Attempts-1, "no reap: the fresh mid_turn attestation vouches the claim")
	row = s.rawTask(other.ID)
	require.Equal(s.T(), board.StageInProgress, row.Stage, "the presence-vouched claim holds")
}

// TestResumeReconcile_PeriodicChainCheckReapsGhost — the periodic leg: a
// ghost on a workspace that was NEVER suspended (the plain-refresh class).
// The arm runs on the ordinary sweep cadence; the stale lease converges in
// sweeps instead of a lease lifetime.
func (s *BoardSuite) TestResumeReconcile_PeriodicChainCheckReapsGhost() {
	ctx := context.Background()
	ws := s.seedWorkspace()
	p := s.seedProject(ws, 2)
	e := s.seedEpic(p, board.EpicActive)
	ghost := s.seedTask(e, "periodic-ghost", nil, false)

	liveSrc := &fakeSessionLiveSource{}
	frozenSrc := &fakeSuspendSource{}
	// Pre-refresh the session is live; the refresh empties the set (the
	// index rows persist — the reap must NOT be fooled by them).
	liveSrc.setLive(ws, "sess-"+ghost.ShortID)
	s.svc = board.NewService(s.pool, s.cfg,
		board.WithWorkerSpawner(s.spawner.Spawn),
		board.WithSuspendSource(frozenSrc),
		board.WithSessionLiveSource(liveSrc))
	c := s.claimRegistered(ws)
	liveSrc.setLive(ws) // THE REFRESH: the process evidence dies with the pod
	s.ageMintRefreshLeaseLong(c.TaskID)
	time.Sleep(600 * time.Millisecond)

	enabled := s.resumeRecon(frozenSrc, liveSrc, 500*time.Millisecond)
	res := func() board.SweepResult {
		r, err := enabled.Sweep(ctx)
		s.Require().NoError(err)
		return r
	}()
	require.Equal(s.T(), 1, res.ResumeReaps, "the periodic chain check reaps the ghost (no suspension involved)")
	row := s.rawTask(ghost.ID)
	require.Nil(s.T(), row.ClaimToken, "the stale claim cleared")
	require.Nil(s.T(), row.Assignee, "the ghost identity cleared (#1832)")
	s.hasEventWith(ghost.ID, "reclaim", "stale_lease_owner")
}

// TestResumeReconcile_DarkLiveLegSkipsReaps — an outage on the live leg is
// DARK: "cannot ask" must never read as "no session is alive" (the mass-reap
// failure direction). No reap rides a dark leg; the claim holds.
func (s *BoardSuite) TestResumeReconcile_DarkLiveLegSkipsReaps() {
	ctx := context.Background()
	ws := s.seedWorkspace()
	p := s.seedProject(ws, 2)
	e := s.seedEpic(p, board.EpicActive)
	held := s.seedTask(e, "dark-leg-holder", nil, false)

	liveSrc := &fakeSessionLiveSource{}
	liveSrc.setLive(ws, "sess-"+held.ShortID)
	s.svc = board.NewService(s.pool, s.cfg,
		board.WithWorkerSpawner(s.spawner.Spawn),
		board.WithSessionLiveSource(liveSrc))
	c := s.claimRegistered(ws)
	liveSrc.setLive(ws) // the refresh empties the set...
	liveSrc.failWith(errFakeRedisOutage)
	s.ageMintRefreshLeaseLong(c.TaskID)
	time.Sleep(600 * time.Millisecond)

	enabled := s.resumeRecon(nil, liveSrc, 500*time.Millisecond)
	res := func() board.SweepResult {
		r, err := enabled.Sweep(ctx)
		s.Require().NoError(err)
		return r
	}()
	require.Equal(s.T(), 0, res.ResumeReaps, "no reap rides a DARK leg")
	row := s.rawTask(held.ID)
	require.Equal(s.T(), board.StageInProgress, row.Stage, "the claim holds through the outage")
	require.NotNil(s.T(), row.ClaimToken, "the claim untouched")
}

// TestResumeReconcile_ArmedSentinelSkipped — a nudged episode is the
// ladder's: an armed sentinel (nudge_id set) is never reaped by the chain
// reconcile (no second writer on a row the quiet arms are converging).
func (s *BoardSuite) TestResumeReconcile_ArmedSentinelSkipped() {
	ctx := context.Background()
	ws := s.seedWorkspace()
	p := s.seedProject(ws, 2)
	e := s.seedEpic(p, board.EpicActive)
	armed := s.seedTask(e, "sentinel-armed-ghost", nil, false)

	liveSrc := &fakeSessionLiveSource{}
	s.svc = board.NewService(s.pool, s.cfg,
		board.WithWorkerSpawner(s.spawner.Spawn),
		board.WithSessionLiveSource(liveSrc))
	c := s.claimRegistered(ws)
	s.ageMintRefreshLeaseLong(c.TaskID)
	_, err := s.pool.Exec(ctx, `
		UPDATE tasks SET nudge_id='nudge-1', nudged_at=now() WHERE id=$1`, c.TaskID)
	s.Require().NoError(err)
	time.Sleep(600 * time.Millisecond)

	enabled := s.resumeRecon(nil, liveSrc, 500*time.Millisecond)
	res := func() board.SweepResult {
		r, err := enabled.Sweep(ctx)
		s.Require().NoError(err)
		return r
	}()
	require.Equal(s.T(), 0, res.ResumeReaps, "an armed sentinel is the ladder's episode — the chain reconcile never touches it")
	row := s.rawTask(armed.ID)
	require.NotNil(s.T(), row.ClaimToken, "the claim untouched")
}

// TestResumeReconcile_InertPostures — the two inert postures are pinned:
// a nil live leg and a disabled grace (the born-red control) both leave the
// arm at the phantom reap's exact behavior (no chain reaps).
func (s *BoardSuite) TestResumeReconcile_InertPostures() {
	ctx := context.Background()
	ws := s.seedWorkspace()
	p := s.seedProject(ws, 2)
	e := s.seedEpic(p, board.EpicActive)
	held := s.seedTask(e, "inert-holder", nil, false)

	// NO live source installed: the arm is inert (a nil leg must not
	// false-reap live workers in publisher-off deployments).
	s.svc = board.NewService(s.pool, s.cfg, board.WithWorkerSpawner(s.spawner.Spawn))
	c := s.claimRegistered(ws)
	s.ageMintRefreshLeaseLong(c.TaskID)
	time.Sleep(600 * time.Millisecond)
	enabled := s.resumeRecon(nil, nil, 500*time.Millisecond)
	res := func() board.SweepResult {
		r, err := enabled.Sweep(ctx)
		s.Require().NoError(err)
		return r
	}()
	require.Equal(s.T(), 0, res.ResumeReaps, "a nil live leg renders the arm inert")
	row := s.rawTask(held.ID)
	require.NotNil(s.T(), row.ClaimToken, "the claim untouched under the nil leg")

	// The disabled grace (the born-red control): the arm OFF, the ghost
	// survives (the pre-fix world).
	other := s.seedTask(e, "disabled-grace-ghost", nil, false)
	liveSrc := &fakeSessionLiveSource{} // wired but the grace is 0
	s.svc = board.NewService(s.pool, s.cfg,
		board.WithWorkerSpawner(s.spawner.Spawn),
		board.WithSessionLiveSource(liveSrc))
	_ = s.claimRegistered(ws)
	s.ageMintRefreshLeaseLong(other.ID)
	time.Sleep(600 * time.Millisecond)
	disabled := s.resumeRecon(nil, liveSrc, 0)
	res = func() board.SweepResult {
		r, err := disabled.Sweep(ctx)
		s.Require().NoError(err)
		return r
	}()
	require.Equal(s.T(), 0, res.ResumeReaps, "grace <= 0 disables the arm (the born-red control)")
	require.NotNil(s.T(), s.rawTask(other.ID).ClaimToken, "the ghost survives the disabled posture")
}

// TestResumeReconcile_ComposesWithSuspendVeto — the veto composition (the
// TLA model's reachable shape): an EXTERNAL suspension legitimately carries
// pending work; its resume is the resume edge. With the veto lane (which
// keeps the IDLE heuristic from ever firing on pending work) the only
// suspend-with-backlog shapes left are external ones — and the resume edge
// converges them: the ghost leases reap BEFORE the dispatch re-opens, and
// the pending work re-feeds (no starvation, no suspend hangover).
func (s *BoardSuite) TestResumeReconcile_ComposesWithSuspendVeto_ExternalSuspendCarriesPendingWork() {
	ctx := context.Background()
	ws := s.seedWorkspace()
	p := s.seedProject(ws, 2)
	e := s.seedEpic(p, board.EpicActive)
	ghost := s.seedTask(e, "external-ghost", nil, false)
	pending := s.seedTask(e, "external-pending", nil, false)

	liveSrc := &fakeSessionLiveSource{}
	liveSrc.setLive(ws, "sess-"+ghost.ShortID)
	frozenSrc := &fakeSuspendSource{}
	s.svc = board.NewService(s.pool, s.cfg,
		board.WithWorkerSpawner(s.spawner.Spawn),
		board.WithSuspendSource(frozenSrc),
		board.WithSessionLiveSource(liveSrc))
	c := s.claimRegistered(ws)
	require.Equal(s.T(), ghost.ID, c.TaskID)

	// THE EXTERNAL SUSPEND (user/maintenance — the veto's legitimate
	// carry): the pod dies, the sessions die with it, the freeze renews
	// the ghost.
	frozenSrc.setSuspended(ws)
	liveSrc.setLive(ws) // the process evidence died with the pod
	s.ageMintRefreshLeaseLong(ghost.ID)
	for i := 0; i < 2; i++ {
		_, err := s.resumeRecon(frozenSrc, liveSrc, 0).Sweep(ctx)
		s.Require().NoError(err)
	}
	require.NotNil(s.T(), s.rawTask(ghost.ID).ClaimToken, "the freeze holds the ghost mid-suspension")
	row := s.rawTask(pending.ID)
	require.Equal(s.T(), board.StageBacklog, row.Stage, "the pending work waits (the veto's world: suspended WITH backlog)")

	// THE RESUME: reap-then-feed — the ghost clears and the pending work
	// claims the freed slot in the same sweep.
	frozenSrc.clear()
	enabled := s.resumeRecon(frozenSrc, liveSrc, 500*time.Millisecond)
	time.Sleep(600 * time.Millisecond)
	res := func() board.SweepResult {
		r, err := enabled.Sweep(ctx)
		s.Require().NoError(err)
		return r
	}()
	require.Equal(s.T(), 1, res.ResumeReaps, "the resume edge reaps the ghost's stale lease")
	require.Equal(s.T(), 1, res.Dispatched, "the dispatch re-opens the same sweep — the pending work feeds (no starvation)")
	row = s.rawTask(pending.ID)
	require.Equal(s.T(), board.StageInProgress, row.Stage, "the pending work was claimed through the freed slot")
	s.hasEventWith(ghost.ID, "reclaim", "stale_lease_owner")
}

// TestResumeReconcile_ObservabilityLogs — deliverable 3: the reap log names
// session, story, and mint age; the resume edge logs the post-reconcile
// slot state.
func (s *BoardSuite) TestResumeReconcile_ObservabilityLogs() {
	ctx := context.Background()
	ws := s.seedWorkspace()
	p := s.seedProject(ws, 2)
	e := s.seedEpic(p, board.EpicActive)
	ghost := s.seedTask(e, "logged-ghost", nil, false)

	liveSrc := &fakeSessionLiveSource{}
	liveSrc.setLive(ws, "sess-"+ghost.ShortID)
	s.svc = board.NewService(s.pool, s.cfg,
		board.WithWorkerSpawner(s.spawner.Spawn),
		board.WithSessionLiveSource(liveSrc))
	c := s.claimRegistered(ws)
	liveSrc.setLive(ws)
	s.ageMintRefreshLeaseLong(c.TaskID)
	time.Sleep(600 * time.Millisecond)

	// Capture the default slogger for the sweep (the suite is sequential).
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	defer slog.SetDefault(prev)

	enabled := s.resumeRecon(nil, liveSrc, 500*time.Millisecond)
	_, err := enabled.Sweep(ctx)
	s.Require().NoError(err)

	out := buf.String()
	require.Contains(s.T(), out, "stale lease reaped", "the reap is logged")
	require.Contains(s.T(), out, "sess-"+ghost.ShortID, "the reap log names the SESSION")
	require.Contains(s.T(), out, ghost.ShortID, "the reap log names the STORY")
	require.Contains(s.T(), out, "mint_age_seconds", "the reap log carries the mint AGE")
	require.Contains(s.T(), out, "resume reconcile slot state", "the post-reconcile slot state is logged")
	require.True(s.T(), strings.Contains(out, "slot_proj-"+ws[:8]) || strings.Contains(out, "slots_"), "the slot-state line carries the gate arithmetic")
}

// errFakeRedisOutage is the dark leg's error (the outage posture).
var errFakeRedisOutage = errFake("fake redis outage: the live leg cannot answer")

type fakeErr struct{ msg string }

func (e fakeErr) Error() string { return e.msg }
func errFake(msg string) error  { return fakeErr{msg: msg} }

// TestResumeReconcile_ActiveEventWaitHoldsClaim pins the 2026-12-29 P0:
// on 091fa3f6 every worker that declared board_wait{waitOn:event}
// (ci_green / pr_merged) ended its turn, went idle by design, and was
// reaped ~30s later as "no live-process evidence"; the row re-fed and
// burned a strike each time. An active event-wait must hold the claim
// even with an idle session, no working presence, and an empty live set.
func (s *BoardSuite) TestResumeReconcile_ActiveEventWaitHoldsClaim() {
	ctx := context.Background()
	ws := s.seedWorkspace()
	p := s.seedProject(ws, 2)
	e := s.seedEpic(p, board.EpicActive)
	waiter := s.seedTask(e, "event-waiter", nil, false)

	liveSrc := &fakeSessionLiveSource{}
	frozenSrc := &fakeSuspendSource{}
	liveSrc.setLive(ws, "sess-"+waiter.ShortID)
	s.svc = board.NewService(s.pool, s.cfg,
		board.WithWorkerSpawner(s.spawner.Spawn),
		board.WithSuspendSource(frozenSrc),
		board.WithSessionLiveSource(liveSrc))
	c := s.claimRegistered(ws)
	liveSrc.setLive(ws) // the worker's turn ended: no live-process evidence
	s.ageMintRefreshLeaseLong(c.TaskID)
	_, err := s.pool.Exec(ctx, `UPDATE tasks SET wait_on='event', wait_reason='ci_green(2631)' WHERE id=$1`, c.TaskID)
	s.Require().NoError(err)
	time.Sleep(600 * time.Millisecond)

	enabled := s.resumeRecon(frozenSrc, liveSrc, 500*time.Millisecond)
	res, err := enabled.Sweep(ctx)
	s.Require().NoError(err)
	require.Equal(s.T(), 0, res.ResumeReaps, "an active event-wait holds its claim (the idle session is by design)")
	row := s.rawTask(waiter.ID)
	require.NotNil(s.T(), row.ClaimToken, "the event-waiting claim must survive the chain check")

	// Control: the SAME row without the event-wait is reaped (the arm still works).
	_, err = s.pool.Exec(ctx, `UPDATE tasks SET wait_on=NULL, wait_reason=NULL WHERE id=$1`, c.TaskID)
	s.Require().NoError(err)
	res, err = enabled.Sweep(ctx)
	s.Require().NoError(err)
	require.Equal(s.T(), 1, res.ResumeReaps, "without the event-wait the ghost is still reaped")
}

// TestResumeReconcile_EventWaitDeadHolder pins the dead-holder posture
// (review r1 of #2699). An event-waiter whose pod was refreshed is
// indistinguishable from a live idle one by process evidence (neither
// runs a process), so the discriminator is the SESSION: held while the
// assignee session still exists in the session index (the event wake
// resumes it), reaped once that session is gone.
func (s *BoardSuite) TestResumeReconcile_EventWaitDeadHolder() {
	ctx := context.Background()
	ws := s.seedWorkspace()
	p := s.seedProject(ws, 2)
	e := s.seedEpic(p, board.EpicActive)
	waiter := s.seedTask(e, "event-waiter-dead", nil, false)

	liveSrc := &fakeSessionLiveSource{}
	frozenSrc := &fakeSuspendSource{}
	liveSrc.setLive(ws, "sess-"+waiter.ShortID)
	s.svc = board.NewService(s.pool, s.cfg,
		board.WithWorkerSpawner(s.spawner.Spawn),
		board.WithSuspendSource(frozenSrc),
		board.WithSessionLiveSource(liveSrc))
	c := s.claimRegistered(ws)
	liveSrc.setLive(ws) // the pod refresh: no process evidence at all
	s.ageMintRefreshLeaseLong(c.TaskID)
	_, err := s.pool.Exec(ctx, `UPDATE tasks SET wait_on='event', wait_reason='pr_merged(2650)' WHERE id=$1`, c.TaskID)
	s.Require().NoError(err)
	time.Sleep(600 * time.Millisecond)

	enabled := s.resumeRecon(frozenSrc, liveSrc, 500*time.Millisecond)
	res, err := enabled.Sweep(ctx)
	s.Require().NoError(err)
	require.Equal(s.T(), 0, res.ResumeReaps, "the session still exists: the event wake can resume it, so the claim is held")
	require.NotNil(s.T(), s.rawTask(waiter.ID).ClaimToken)

	// The session is deleted (the platform's durable tombstone, #1882):
	// nothing can resume the claim, so it is reaped.
	s.deathMarkSession(ws, "sess-"+waiter.ShortID)
	res, err = enabled.Sweep(ctx)
	s.Require().NoError(err)
	// Arm-agnostic (review r2): the phantom reap runs BEFORE the chain
	// check in the same sweep and owns a death-marked holder (it has no
	// wait_on consult), so it is the arm that reaps here; the posture
	// pinned is "the claim is released", whichever arm lands it.
	require.Nil(s.T(), s.rawTask(waiter.ID).ClaimToken, "an event-waiter whose session is gone is reaped (the documented recovery)")
	require.Equal(s.T(), 1, res.PhantomReaps+res.ResumeReaps, "exactly one arm reaped it")
}

// eventWaitClaim claims the next row for a registered raw session, puts
// it in the chain check's window (old mint, live lease, empty live set)
// and declares an event-wait on it.
func (s *BoardSuite) eventWaitClaim(ws, condition string) *board.Claim {
	c := s.claimRegistered(ws)
	s.ageMintRefreshLeaseLong(c.TaskID)
	_, err := s.pool.Exec(context.Background(),
		`UPDATE tasks SET wait_on='event', wait_reason=$2 WHERE id=$1`, c.TaskID, condition)
	s.Require().NoError(err)
	return c
}

// waitOn reads the row's typed wait ("" when none).
func (s *BoardSuite) waitOn(taskID string) string {
	var w string
	s.Require().NoError(s.pool.QueryRow(context.Background(),
		`SELECT COALESCE(wait_on,'') FROM tasks WHERE id=$1`, taskID).Scan(&w))
	return w
}

// subscriberDeadClears counts the row's wait_cleared{subscriber_dead} audit rows.
func (s *BoardSuite) subscriberDeadClears(taskID string) int {
	var n int
	s.Require().NoError(s.pool.QueryRow(context.Background(),
		`SELECT count(*) FROM board_events WHERE item_id=$1 AND action='wait_cleared'
		   AND payload->>'cleared'=$2`, taskID, board.WaitClearedSubscriberDead).Scan(&n))
	return n
}

// TestDropDeadSubscriber_ReleasesEventWaitThenChainCheckReaps pins the
// #2699 review residual: the session index still holds the waiter's
// session (so the chain check shelters its event-wait), but the wake
// proved the session dead (the harness 404). The wake's dead verdict
// releases the event-wait in the same transaction as the edge drop
// (audited), and the NEXT sweep's chain check reaps the claim through
// its ordinary path — not EventWaitMax 24h later. Only the dead
// session's own claims are touched, in both identity forms (raw id and
// the #1756 phrase the index maps to it).
func (s *BoardSuite) TestDropDeadSubscriber_ReleasesEventWaitThenChainCheckReaps() {
	ctx := context.Background()
	ws := s.seedWorkspace()
	p := s.seedProject(ws, 3)
	e := s.seedEpic(p, board.EpicActive)
	s.seedTask(e, "dead-raw-waiter", nil, false)
	s.seedTask(e, "dead-phrase-waiter", nil, false)
	s.seedTask(e, "live-bystander-waiter", nil, false)

	liveSrc := &fakeSessionLiveSource{}
	frozenSrc := &fakeSuspendSource{}
	s.svc = board.NewService(s.pool, s.cfg,
		board.WithWorkerSpawner(s.spawner.Spawn),
		board.WithSuspendSource(frozenSrc),
		board.WithSessionLiveSource(liveSrc))
	dead := s.eventWaitClaim(ws, "pr_merged(2701)")
	phrased := s.eventWaitClaim(ws, "ci_green(2702)")
	bystander := s.eventWaitClaim(ws, "ci_green(2703)")
	deadSess := "sess-" + dead.Task.ShortID

	// The phrase-form holder: its assignee is the platform phrase, the
	// index maps it to a raw session the harness has lost.
	const phraseRaw, phrase = "ses_dead_phrase_raw", "amber-falcon-vanishes"
	_, err := s.pool.Exec(ctx, `
		INSERT INTO session_index (workspace_id, session_id, short_id, message_count, created_at, updated_at)
		VALUES ($1, $2, $3, 0, now(), now())`, ws, phraseRaw, phrase)
	s.Require().NoError(err)
	_, err = s.pool.Exec(ctx, `UPDATE tasks SET assignee_session=$2 WHERE id=$1`, phrased.TaskID, phrase)
	s.Require().NoError(err)

	// The dead subscriber's wake edge (the drop takes it in the same tx).
	_, err = s.pool.Exec(ctx, `
		INSERT INTO board_subscriptions (project_id, entity_kind, entity_id, subscriber, events)
		VALUES ($1, 'task', $2, $3, '{}')`, p.ID, dead.TaskID, deadSess)
	s.Require().NoError(err)
	time.Sleep(600 * time.Millisecond)

	enabled := s.resumeRecon(frozenSrc, liveSrc, 500*time.Millisecond)
	res, err := enabled.Sweep(ctx)
	s.Require().NoError(err)
	require.Equal(s.T(), 0, res.ResumeReaps+res.PhantomReaps,
		"born-red shape: every session still exists in the index, so the chain check shelters all three event-waits")

	// The wake's provably-dead verdict for the raw-form holder.
	drop, err := s.svc.DropDeadSubscriber(ctx, ws, deadSess)
	s.Require().NoError(err)
	require.Equal(s.T(), int64(1), drop.EdgesDropped, "the subscriber's edge drops in the same transaction")
	require.Equal(s.T(), []string{dead.Task.ShortID}, drop.WaitsCleared, "only the dead session's own event-wait is released")
	require.Equal(s.T(), "", s.waitOn(dead.TaskID))
	require.Equal(s.T(), 1, s.subscriberDeadClears(dead.TaskID), "the release is audited wait_cleared{cleared: subscriber_dead}")
	require.Equal(s.T(), board.WaitOnEvent, s.waitOn(phrased.TaskID))
	require.Equal(s.T(), board.WaitOnEvent, s.waitOn(bystander.TaskID))
	require.NotNil(s.T(), s.rawTask(dead.TaskID).ClaimToken, "the drop clears the hold; it never reaps (the chain check is the one reap writer)")

	// Idempotent: a second verdict for the same subscriber changes nothing.
	again, err := s.svc.DropDeadSubscriber(ctx, ws, deadSess)
	s.Require().NoError(err)
	require.Empty(s.T(), again.WaitsCleared)
	require.Equal(s.T(), 1, s.subscriberDeadClears(dead.TaskID))

	res, err = enabled.Sweep(ctx)
	s.Require().NoError(err)
	require.Equal(s.T(), 1, res.ResumeReaps, "the next sweep's chain check reaps the released claim")
	require.Equal(s.T(), 0, res.PhantomReaps, "the session row still exists: the phantom arm cannot own it")
	require.Nil(s.T(), s.rawTask(dead.TaskID).ClaimToken)
	require.NotNil(s.T(), s.rawTask(phrased.TaskID).ClaimToken)
	require.NotNil(s.T(), s.rawTask(bystander.TaskID).ClaimToken)

	// The phrase-form holder: the verdict names the RAW id, the claim's
	// assignee is the phrase the index maps to it.
	drop, err = s.svc.DropDeadSubscriber(ctx, ws, phraseRaw)
	s.Require().NoError(err)
	require.Equal(s.T(), []string{phrased.Task.ShortID}, drop.WaitsCleared)
	res, err = enabled.Sweep(ctx)
	s.Require().NoError(err)
	require.Equal(s.T(), 1, res.ResumeReaps)
	require.Nil(s.T(), s.rawTask(phrased.TaskID).ClaimToken)

	// The bystander never had a dead verdict: still held.
	require.Equal(s.T(), board.WaitOnEvent, s.waitOn(bystander.TaskID))
	require.NotNil(s.T(), s.rawTask(bystander.TaskID).ClaimToken)
	require.Equal(s.T(), 0, s.subscriberDeadClears(bystander.TaskID))
}

// TestDropDeadSubscriber_WrongWorkspaceAndUserWaitUntouched pins the
// release's scope: a verdict in another workspace, or a user-wait (the
// human's exit, not the wake's), clears nothing.
func (s *BoardSuite) TestDropDeadSubscriber_WrongWorkspaceAndUserWaitUntouched() {
	ctx := context.Background()
	ws := s.seedWorkspace()
	other := s.seedWorkspace()
	p := s.seedProject(ws, 2)
	e := s.seedEpic(p, board.EpicActive)
	s.seedTask(e, "event-waiter", nil, false)
	s.seedTask(e, "user-waiter", nil, false)
	c := s.eventWaitClaim(ws, "pr_merged(2710)")
	u := s.claimRegistered(ws)
	_, err := s.pool.Exec(ctx, `UPDATE tasks SET wait_on='user', wait_reason='which db?', pending_input=true, pending_origin='worker' WHERE id=$1`, u.TaskID)
	s.Require().NoError(err)

	drop, err := s.svc.DropDeadSubscriber(ctx, other, "sess-"+c.Task.ShortID)
	s.Require().NoError(err)
	require.Empty(s.T(), drop.WaitsCleared, "a verdict in another workspace never touches this one's claims")
	require.Equal(s.T(), board.WaitOnEvent, s.waitOn(c.TaskID))

	drop, err = s.svc.DropDeadSubscriber(ctx, ws, "sess-"+u.Task.ShortID)
	s.Require().NoError(err)
	require.Empty(s.T(), drop.WaitsCleared, "a user-wait is the human's exit, never the wake's")
	require.Equal(s.T(), board.WaitOnUser, s.waitOn(u.TaskID))
}

// TestResumeReconcile_TombstonedEventWaiterReapedByChainCheck pins the
// chain check's OWN `si.deleted_at IS NULL` event-wait branch (#2699).
// In a default sweep the phantom reap runs first and owns a
// death-marked holder, so the branch is shadowed; here the phantom
// arm's grace config seam is widened past the row's mint age, so the
// phantom scan cannot match and the chain check is the arm that must
// see the tombstone.
func (s *BoardSuite) TestResumeReconcile_TombstonedEventWaiterReapedByChainCheck() {
	ctx := context.Background()
	saved := s.cfg
	defer func() { s.cfg = saved }()
	s.cfg.PhantomReapGrace = 3 * time.Hour // > ageMintRefreshLeaseLong's 1h mint age

	ws := s.seedWorkspace()
	p := s.seedProject(ws, 2)
	e := s.seedEpic(p, board.EpicActive)
	s.seedTask(e, "tombstoned-event-waiter", nil, false)

	liveSrc := &fakeSessionLiveSource{}
	frozenSrc := &fakeSuspendSource{}
	s.svc = board.NewService(s.pool, s.cfg,
		board.WithWorkerSpawner(s.spawner.Spawn),
		board.WithSuspendSource(frozenSrc),
		board.WithSessionLiveSource(liveSrc))
	c := s.eventWaitClaim(ws, "pr_merged(2720)")
	time.Sleep(600 * time.Millisecond)

	enabled := s.resumeRecon(frozenSrc, liveSrc, 500*time.Millisecond)
	res, err := enabled.Sweep(ctx)
	s.Require().NoError(err)
	require.Equal(s.T(), 0, res.ResumeReaps+res.PhantomReaps, "control: a live index row holds the event-wait")

	s.deathMarkSession(ws, "sess-"+c.Task.ShortID)
	res, err = enabled.Sweep(ctx)
	s.Require().NoError(err)
	require.Equal(s.T(), 0, res.PhantomReaps, "the widened phantom grace keeps the phantom arm out")
	require.Equal(s.T(), 1, res.ResumeReaps, "the chain check's deleted_at branch reaps the tombstoned event-waiter")
	require.Nil(s.T(), s.rawTask(c.TaskID).ClaimToken)
}
