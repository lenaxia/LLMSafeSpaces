// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build integration

package board_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"

	"github.com/lenaxia/llmsafespaces/pkg/board"
)

// TestPin_0082S1_WaitingReasons_ListsEveryGateWithHolders is design 0082
// §8.2.13: a draft epic plus a full project plus an owner at cap lists
// all three, with holders named. waiting_on / waiting_detail keep their
// pre-S1 single value byte for byte. Red on main: waiting_reasons does
// not exist and a full project has no waiting code at all (§1.6).
func (s *BoardSuite) TestPin_0082S1_WaitingReasons_ListsEveryGateWithHolders() {
	ctx := context.Background()
	ws1 := s.seedWorkspace()
	ws2 := s.seedWorkspace()
	pFull := s.seedProject(ws1, 1)
	eLive := s.seedEpic(pFull, board.EpicActive)
	holder := s.seedTask(eLive, "holder", nil, false)
	readyFull := s.seedTask(eLive, "ready-in-full-project", nil, false)
	eDraft := s.seedEpic(pFull, board.EpicDraft)
	inDraft := s.seedTask(eDraft, "in-draft", nil, false)
	pOther := s.seedProject(ws1, 2)
	s.seedTask(s.seedEpic(pOther, board.EpicActive), "other", nil, false)
	p2 := s.seedProject(ws2, 2)
	s.seedTask(s.seedEpic(p2, board.EpicActive), "ws2", nil, false)

	capped := s.cfg
	capped.UserClaimCap = 3
	capped.LeaseDuration = time.Hour // the claims must stay live through the reads
	svc := board.NewService(s.pool, capped, board.WithWorkerSpawner(s.spawner.Spawn))
	s.Require().NotNil(s.claimWith(svc, ws1).Task)
	s.Require().NotNil(s.claimWith(svc, ws1).Task)
	s.Require().NotNil(s.claimWith(svc, ws2).Task)
	held, err := svc.GetTask(ctx, holder.ID, "")
	s.Require().NoError(err)
	s.Require().Equal(board.StageInProgress, held.Stage, "FIFO: the full project's first story holds its one slot")

	ownerDetail := "owner at 3/3: " + ws1[:8] + " ×2, " + ws2[:8] + " ×1 (per-user claim cap, counted across all the owner's workspaces)"
	slotsDetail := "project at 1/1: " + holder.ShortID

	// The draft-epic row: all three reasons, holders named.
	row, err := svc.GetTask(ctx, inDraft.ID, "")
	s.Require().NoError(err)
	s.Equal(board.WaitingEpicDraft, row.WaitingOn, "waiting_on keeps the first structural gate")
	s.Equal("the epic is a draft — activate it (or task_start the story) to claim", row.WaitingDetail,
		"waiting_detail is byte-compatible")
	s.Equal([]board.WaitingReason{
		{Code: board.WaitingEpicDraft, Detail: "the epic is a draft — activate it (or task_start the story) to claim"},
		{Code: board.WaitingProjectSlots, Detail: slotsDetail},
		{Code: board.WaitingConcurrencyLimit, Detail: ownerDetail},
	}, row.WaitingReasons)

	// The wire: the legacy keys unchanged, the list additive.
	raw, err := json.Marshal(row)
	s.Require().NoError(err)
	s.Contains(string(raw), `"waiting_on":"epic_draft","waiting_detail":"the epic is a draft — activate it (or task_start the story) to claim","waiting_reasons":[{"code":"epic_draft",`)

	// The claimable row in the full project: waiting_on stays the cap
	// note it read before S1; the list adds the project's own gate.
	row, err = svc.GetTask(ctx, readyFull.ID, "")
	s.Require().NoError(err)
	s.Equal("concurrency_limit", row.WaitingOn)
	s.Equal("per-user claim cap: 3 live claims of cap 3 (counted across all the owner's workspaces)", row.WaitingDetail)
	s.Equal([]board.WaitingReason{
		{Code: board.WaitingProjectSlots, Detail: slotsDetail},
		{Code: board.WaitingConcurrencyLimit, Detail: ownerDetail},
	}, row.WaitingReasons)

	// The list read carries the same per-row reasons.
	list, err := svc.ListTasks(ctx, pFull.ID, "", "")
	s.Require().NoError(err)
	byID := map[string]board.Task{}
	for _, t := range list {
		byID[t.ID] = t
	}
	s.Len(byID[inDraft.ID].WaitingReasons, 3)
	s.Equal(board.WaitingEpicDraft, byID[inDraft.ID].WaitingOn)
	s.Len(byID[readyFull.ID].WaitingReasons, 2)
	s.Empty(byID[holder.ID].WaitingReasons, "a claimed row is not waiting")

	// Under the cap, only the project gate binds: waiting_on reads empty
	// exactly as before S1; waiting_reasons names the project's holder
	// (the §1.6 gap — a full project had no waiting code).
	roomy := capped
	roomy.UserClaimCap = 10
	svc2 := board.NewService(s.pool, roomy, board.WithWorkerSpawner(s.spawner.Spawn))
	row, err = svc2.GetTask(ctx, readyFull.ID, "")
	s.Require().NoError(err)
	s.Empty(row.WaitingOn)
	s.Empty(row.WaitingDetail)
	s.Equal([]board.WaitingReason{{Code: board.WaitingProjectSlots, Detail: slotsDetail}}, row.WaitingReasons)
	raw, err = json.Marshal(row)
	s.Require().NoError(err)
	s.NotContains(string(raw), `"waiting_on"`, "an empty waiting_on stays omitted on the wire")
}

// TestPin_0082S1_IncidentReplay_StarvationAlert replays the 2026-12-29
// incident in PG (design 0082 §1.1, §11 S1 AC): owner cap 8, workspace 1
// holds 7, workspace 2 holds 1; a new 1-slot project in workspace 1
// gets a release-blocking story (0/1 slots in use), and workspace 2's
// second story waits at 1 of 5 slots. Real reconciler sweeps run once
// per replayed minute (the stories' readiness is backdated one minute
// per step); the starvation gauge's series must be 0 until N = 15m and
// 1 from then on, and it must equal the promtool fixture that proves
// the alert fires at N + 5m (helm/tests/alerts_promtool_test.yaml,
// marker 0082-incident-replay). Rows that are NOT the incident's
// signature (a story in a full project, a story in a draft epic) never
// count. No admission changes: the drive still admits nothing.
func (s *BoardSuite) TestPin_0082S1_IncidentReplay_StarvationAlert() {
	ctx := context.Background()
	ws1 := s.seedWorkspace()
	ws2 := s.seedWorkspace()
	pBusy := s.seedProject(ws1, 7)
	eBusy := s.seedEpic(pBusy, board.EpicActive)
	for i := 0; i < 7; i++ {
		s.seedTask(eBusy, "busy-"+strconv.Itoa(i), nil, false)
	}
	inFullProject := s.seedTask(eBusy, "waits-in-full-project", nil, false)
	pB := s.seedProject(ws2, 5)
	eB := s.seedEpic(pB, board.EpicActive)
	s.seedTask(eB, "ws2-running", nil, false)

	capped := s.cfg
	capped.UserClaimCap = 8
	capped.LeaseDuration = time.Hour
	capped.ReadyStarvedAfter = 15 * time.Minute
	svc := board.NewService(s.pool, capped, board.WithWorkerSpawner(s.spawner.Spawn))
	for i := 0; i < 7; i++ {
		s.Require().NotNil(s.claimWith(svc, ws1).Task)
	}
	s.Require().NotNil(s.claimWith(svc, ws2).Task)

	// The incident's victims, created once the owner is at 8/8.
	victim2 := s.seedTask(eB, "tsk-valued-echo-blooms", nil, false)
	pNew := s.seedProject(ws1, 1)
	blocker := s.seedTask(s.seedEpic(pNew, board.EpicActive), "tsk-insular-teapot-tasks", nil, false)
	inDraft := s.seedTask(s.seedEpic(pNew, board.EpicDraft), "in-draft-epic", nil, false)

	recon := board.NewReconciler(s.pool, capped, board.WithWorkerSpawner(s.spawner.Spawn))
	var series1, series2 []float64
	for k := 0; k < 25; k++ {
		_, err := s.pool.Exec(ctx, `UPDATE tasks SET stage_entered_at = now() - make_interval(mins => $2)
			WHERE id = ANY($1::uuid[])`, []string{blocker.ID, victim2.ID, inFullProject.ID, inDraft.ID}, k)
		s.Require().NoError(err)
		_, err = recon.Sweep(ctx)
		s.Require().NoError(err, "minute %d", k)
		series1 = append(series1, gaugeValue(board.ReadyStarvedStoriesGauge(), ws1))
		series2 = append(series2, gaugeValue(board.ReadyStarvedStoriesGauge(), ws2))
	}

	want := promtoolSeries(s, "0082-incident-replay")
	s.Equal(want, series1, "workspace 1 (the release blocker) — the replay must match the promtool fixture")
	s.Equal(want, series2, "workspace 2 (the second victim) — the replay must match the promtool fixture")

	// The census gauge names the seats.
	s.Equal(7.0, gaugeValue(board.ClaimsInFlightGauge(), testUser, ws1, pBusy.ID, board.ClaimClassLegacy))
	s.Equal(1.0, gaugeValue(board.ClaimsInFlightGauge(), testUser, ws2, pB.ID, board.ClaimClassLegacy))

	// No admission change: the blocker still waits, and its read names
	// the holders.
	row, err := svc.GetTask(ctx, blocker.ID, "")
	s.Require().NoError(err)
	s.Equal(board.StageBacklog, row.Stage, "S1 changes no admission decision")
	s.Equal("concurrency_limit", row.WaitingOn)
	s.Equal([]board.WaitingReason{{Code: board.WaitingConcurrencyLimit,
		Detail: "owner at 8/8: " + ws1[:8] + " ×7, " + ws2[:8] + " ×1 (per-user claim cap, counted across all the owner's workspaces)"}},
		row.WaitingReasons)
	s.expectNoCandidateWith(svc, ws1)

	// Freed seats end the starvation: the next sweep's drive admits
	// workspace 1's waiting stories (today's drive, unchanged) and the
	// gauge's series for it disappears.
	_, err = s.pool.Exec(ctx, `UPDATE tasks SET lease_expires_at = now() - interval '1 minute'
		WHERE project_id = $1 AND stage = 'in_progress'`, pBusy.ID)
	s.Require().NoError(err)
	_, err = recon.Sweep(ctx)
	s.Require().NoError(err)
	row, err = svc.GetTask(ctx, blocker.ID, "")
	s.Require().NoError(err)
	s.Equal(board.StageInProgress, row.Stage, "the freed seats admit the blocker")
	s.Equal(0.0, gaugeValue(board.ReadyStarvedStoriesGauge(), ws1), "no starved story: no series")
}

func (s *BoardSuite) expectNoCandidateWith(svc *board.Service, wsID string) {
	_, err := svc.ClaimNext(context.Background(), "worker-"+wsID, wsID)
	s.Require().ErrorIs(err, board.ErrNoCandidate)
}

// gaugeValue reads one series of a GaugeVec without creating it
// (WithLabelValues would mint a zero series); absent reads 0.
func gaugeValue(vec *prometheus.GaugeVec, labels ...string) float64 {
	ch := make(chan prometheus.Metric, 256)
	go func() { vec.Collect(ch); close(ch) }()
	var out float64
	for m := range ch {
		var pb dto.Metric
		if err := m.Write(&pb); err != nil {
			continue
		}
		if sameLabelValues(pb.GetLabel(), labels) {
			out = pb.GetGauge().GetValue()
		}
	}
	return out
}

// sameLabelValues matches by value set (the dto labels are sorted by
// name; the callers pass values in declaration order).
func sameLabelValues(got []*dto.LabelPair, want []string) bool {
	if len(got) != len(want) {
		return false
	}
	seen := map[string]int{}
	for _, lp := range got {
		seen[lp.GetValue()]++
	}
	for _, w := range want {
		if seen[w] == 0 {
			return false
		}
		seen[w]--
	}
	return true
}

// promtoolSeries reads the promtool scenario's input-series values on the
// line carrying marker and expands promtool's "AxN" (N+1 copies) form.
func promtoolSeries(s *BoardSuite, marker string) []float64 {
	b, err := os.ReadFile(filepath.Join("..", "..", "helm", "tests", "alerts_promtool_test.yaml"))
	s.Require().NoError(err)
	re := regexp.MustCompile(`values:\s*'([^']*)'\s*#\s*` + regexp.QuoteMeta(marker))
	m := re.FindSubmatch(b)
	s.Require().NotNil(m, "the promtool fixture must carry the %s marker", marker)
	var out []float64
	for _, tok := range strings.Fields(string(m[1])) {
		v, rep := tok, 0
		if i := strings.Index(tok, "x"); i >= 0 {
			v = tok[:i]
			n, err := strconv.Atoi(tok[i+1:])
			s.Require().NoError(err)
			rep = n
		}
		f, err := strconv.ParseFloat(v, 64)
		s.Require().NoError(err)
		for j := 0; j <= rep; j++ {
			out = append(out, f)
		}
	}
	return out
}
