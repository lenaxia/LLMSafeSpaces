// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package handlers

import (
	"context"
	"errors"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/lenaxia/llmsafespaces/api/internal/services/wsstate"
	"github.com/lenaxia/llmsafespaces/pkg/agent"
)

// Session anti-entropy S3 (root-cause report 01 §4.3, modeling finding
// F1): the reconcile pass's by-ID probes. Before S3 the pass probed its
// reap candidates one at a time in the fixed ListSessionIndex order and
// re-probed permanently indeterminate rows on every pass, so under a slow
// pod the 15 s pass deadline was spent on the same head rows each time
// and the tail was never probed. Now:
//
//   - at most reconcileProbeBudget candidates are probed per pass,
//     reconcileProbeConcurrency at a time, inside reconcileProbePhase;
//   - candidates are probed in rotation order: the row whose last probe
//     (or, if never probed, whose entry into the candidate set) is
//     oldest goes first, so a row that was not reached, or was deferred,
//     moves ahead of rows served after it and no row starves;
//   - the per-row progress (wsstate.ReconcileProbeProgress) persists
//     across passes, so a pass resumes the rotation instead of restarting
//     it;
//   - a candidate still undecided after reconcileDeferAlertPasses
//     consecutive passes counts reap_deferred_overdue on every further
//     pass (the LLMSafeSpacesSessionReconcileDeferredOverdue alert).
//
// Decided rows never reach the probe: kept_for_operator rows are held
// by the guard before candidacy, and a row the probe answers live or
// gone leaves the candidate set (its progress is dropped).
//
// In spec/tla/SessionIndexReconcile.tla this is a refinement of Process:
// the model already picks the next row nondeterministically and bounds
// the probes per pass with ProbeBudget, so a fixed rotation order and a
// per-pass budget are among the behaviors MC_SessionIndexReconcile
// checks. The probes of one pass run in parallel but their verdicts are
// applied by the pass goroutine alone, in rotation order, which is the
// same sequence of Process steps.

const (
	// reconcileProbeBudget is the most by-ID probes one pass makes.
	reconcileProbeBudget = 64
	// reconcileProbeConcurrency bounds the probes in flight at once.
	reconcileProbeConcurrency = 8
	// reconcileProbePhase bounds the probe phase inside the pass's 15 s
	// deadline, leaving the rest for the deletes and the count rebuild.
	reconcileProbePhase = 10 * time.Second
	// reconcileDeferAlertPasses is K: the consecutive passes a reap
	// candidate may stay undecided before it counts as overdue.
	reconcileDeferAlertPasses = 10
)

// reconcileProbeSchedule is the probe scheduler's limits. Zero fields
// take the defaults above.
type reconcileProbeSchedule struct {
	budget      int
	concurrency int
	phase       time.Duration
	alertPasses int
}

func (h *ProxyHandler) probeSchedule() reconcileProbeSchedule {
	s := h.reconcileProbeTuning
	if s.budget <= 0 {
		s.budget = reconcileProbeBudget
	}
	if s.concurrency <= 0 {
		s.concurrency = reconcileProbeConcurrency
	}
	if s.phase <= 0 {
		s.phase = reconcileProbePhase
	}
	if s.alertPasses <= 0 {
		s.alertPasses = reconcileDeferAlertPasses
	}
	return s
}

type probeVerdict uint8

const (
	probeIndeterminate probeVerdict = iota
	probeLive
	probeGone
)

type reapProbeResult struct {
	verdict probeVerdict
	err     error
}

// orderProbeCandidates sorts the reap candidates into rotation order:
// by the time the row was last served (its last probe, or its entry into
// the candidate set if it was never probed), oldest first; on a tie a
// never-probed row goes first; then by id, so the order is total.
func orderProbeCandidates(ids []string, progress map[string]wsstate.ReconcileProbeProgress) []string {
	out := append([]string(nil), ids...)
	served := func(p wsstate.ReconcileProbeProgress) int64 {
		if p.LastProbedAt != 0 {
			return p.LastProbedAt
		}
		return p.QueuedAt
	}
	sort.SliceStable(out, func(i, j int) bool {
		pi, pj := progress[out[i]], progress[out[j]]
		si, sj := served(pi), served(pj)
		if si != sj {
			return si < sj
		}
		if ni, nj := pi.LastProbedAt == 0, pj.LastProbedAt == 0; ni != nj {
			return ni
		}
		return out[i] < out[j]
	})
	return out
}

// probeReapCandidates probes the head of ordered: at most sched.budget
// rows, sched.concurrency at a time, dispatching nothing once ctx is
// done. It returns the verdict of every probed row; a row without a
// verdict was not reached this pass.
func (h *ProxyHandler) probeReapCandidates(ctx context.Context, workspaceID string, ordered []string, sched reconcileProbeSchedule) map[string]reapProbeResult {
	n := len(ordered)
	if n > sched.budget {
		n = sched.budget
	}
	results := make([]reapProbeResult, n)
	dispatched := make([]bool, n)
	sem := make(chan struct{}, sched.concurrency)
	var wg sync.WaitGroup
dispatch:
	for i := 0; i < n; i++ {
		select {
		case <-ctx.Done():
			break dispatch
		case sem <- struct{}{}:
		}
		if ctx.Err() != nil {
			<-sem
			break
		}
		dispatched[i] = true
		wg.Add(1)
		go func(i int, id string) {
			defer wg.Done()
			defer func() { <-sem }()
			alive, perr := h.probeSessionAliveByID(ctx, workspaceID, id)
			switch {
			case perr == nil && alive:
				results[i] = reapProbeResult{verdict: probeLive}
			case perr != nil && errors.Is(perr, agent.ErrSessionNotFound):
				results[i] = reapProbeResult{verdict: probeGone, err: perr}
			default:
				results[i] = reapProbeResult{verdict: probeIndeterminate, err: perr}
			}
		}(i, ordered[i])
	}
	wg.Wait()
	out := make(map[string]reapProbeResult, n)
	for i := 0; i < n; i++ {
		if dispatched[i] {
			out[ordered[i]] = results[i]
		}
	}
	return out
}

// logReconcileProbeBacklog is the probe leg's per-pass log, aggregated
// like the kept-row Warn (the log-storm guard): one line per class with
// a capped id sample. The outcome counters carry the per-row volume.
func (h *ProxyHandler) logReconcileProbeBacklog(workspaceID string, deferred, budget, overdue []string, deferredErr error, alertPasses int) {
	sample := func(ids []string) string {
		s := append([]string(nil), ids...)
		sort.Strings(s)
		if len(s) > reconcileWarnIDSamples {
			s = s[:reconcileWarnIDSamples]
		}
		return strings.Join(s, ",")
	}
	if n := len(deferred); n > 0 {
		h.logger.Warn("session reconcile: reap deferred — by-ID probe indeterminate",
			"workspaceID", workspaceID, "count", n, "sampleIDs", sample(deferred), "sampleError", deferredErr)
	}
	if n := len(budget); n > 0 {
		h.logger.Info("session reconcile: reap candidates not probed this pass (probe budget or deadline); first in line next pass",
			"workspaceID", workspaceID, "count", n, "sampleIDs", sample(budget))
	}
	if n := len(overdue); n > 0 {
		h.logger.Warn("session reconcile: reap candidates undecided past the alert threshold",
			"workspaceID", workspaceID, "count", n, "passes", alertPasses, "sampleIDs", sample(overdue))
	}
}
