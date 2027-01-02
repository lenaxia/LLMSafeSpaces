// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package handlers

import (
	"context"
	"fmt"
	"sort"
	"sync"
	"time"

	"github.com/lenaxia/llmsafespaces/api/internal/services/sessionindex"
)

// Session anti-entropy S2 (root-cause report 01-root-cause.md H4): the
// #1340 convergence pass used to run only from the sidebar's session
// list (router.go's GET /sessions), so a workspace nobody viewed never
// converged and the creation gate refused at a cap that only ghosts
// filled. Two more triggers of the SAME pass (the TLA+ model's
// StartPass under Background = TRUE — no protocol change):
//
//   - the background tick: every reconcileCadence, every Active
//     workspace the phase source knows is offered a pass. The cadence
//     claim is the sidebar's own cross-replica ClaimReconcileTurn, so
//     the sidebar and the tick share one 30 s window per workspace
//     across all replicas (the S5b/L10 harness-list budget unchanged);
//   - the creation gate: at the top-level cap, one bounded synchronous
//     pass, then a recount (gateReconcile).
//
// Every trigger holds the workspace's pass lock (AcquireReconcilePass)
// while it runs, so the miss counters keep a single writer.

// sessionIndexTickInterval is the background tick's period: the
// cadence class of the pass's own claim. A var so tests can shorten it.
var sessionIndexTickInterval = reconcileCadence

// sessionIndexTickConcurrency bounds the passes one tick runs at once
// (each is itself bounded by reconcilePassTimeout).
const sessionIndexTickConcurrency = 4

// sessionIndexTicker is the background tick's loop. The first tick runs
// immediately (the stateReconciler precedent: after an API roll no
// sidebar traffic may arrive for a long time).
func (h *ProxyHandler) sessionIndexTicker(interval time.Duration) {
	h.sessionIndexTick()
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-h.stopCh:
			return
		case <-ticker.C:
			select {
			case <-h.stopCh:
				return
			default:
			}
			h.sessionIndexTick()
		}
	}
}

// sessionIndexTick offers one pass to every Active workspace. A
// workspace whose window another replica (or the sidebar) already
// claimed is skipped; the tick returns after its passes finish, so
// ticks never overlap (a slow tick drops the next ticker beat).
func (h *ProxyHandler) sessionIndexTick() {
	if h.sessionIndex == nil || h.phaseSource == nil {
		return
	}
	phases := h.phaseSource.GetAllKnownPhases()
	active := make([]string, 0, len(phases))
	for id, phase := range phases {
		if phase == string(phaseActive) {
			active = append(active, id)
		}
	}
	sort.Strings(active)

	sem := make(chan struct{}, sessionIndexTickConcurrency)
	var wg sync.WaitGroup
	defer wg.Wait()
	for _, id := range active {
		select {
		case <-h.stopCh:
			return
		case sem <- struct{}{}:
		}
		if !h.state().ClaimReconcileTurn(context.Background(), id, reconcileCadence) {
			<-sem
			continue
		}
		wg.Add(1)
		go func(workspaceID string) {
			defer wg.Done()
			defer func() { <-sem }()
			defer func() {
				if r := recover(); r != nil {
					h.logger.Error("session reconcile tick: pass panicked (isolated; the tick continues)",
						fmt.Errorf("%v", r), "workspaceID", workspaceID)
				}
			}()
			if h.runSessionIndexPass(context.Background(), workspaceID, reconcilePassTimeout) {
				sessionindex.ReconcileOutcome("pass_tick")
			}
		}(id)
	}
}

// gateReconcileTimeout bounds the creation gate's synchronous pass: the
// user's POST waits on it.
const gateReconcileTimeout = 5 * time.Second

// gateReconcileCooldown rate-limits the gate's pass per workspace and
// replica: a client retrying at a cap that real sessions fill must not
// turn every retry into a harness list plus probes.
const gateReconcileCooldown = 5 * time.Second

// gateReconcile runs the creation gate's ONE bounded synchronous pass
// (S2) and reports whether a pass ran. It skips the cadence claim on
// purpose: the tick or the sidebar normally holds the current window,
// and a gate that waited for it would refuse exactly when ghosts are
// about to be reaped. The pass lock still serializes it with any pass
// in flight, and the miss threshold and the by-ID probe are unchanged:
// the gate's pass reaps only what any other pass would.
func (h *ProxyHandler) gateReconcile(ctx context.Context, workspaceID string) bool {
	if h.sessionIndex == nil {
		return false
	}
	now := time.Now()
	h.gateReconcileMu.Lock()
	if h.gateReconcileAt == nil {
		h.gateReconcileAt = map[string]time.Time{}
	}
	if last, ok := h.gateReconcileAt[workspaceID]; ok && now.Sub(last) < gateReconcileCooldown {
		h.gateReconcileMu.Unlock()
		return false
	}
	h.gateReconcileAt[workspaceID] = now
	if len(h.gateReconcileAt) > 256 {
		for id, at := range h.gateReconcileAt {
			if now.Sub(at) >= gateReconcileCooldown {
				delete(h.gateReconcileAt, id)
			}
		}
	}
	h.gateReconcileMu.Unlock()

	if !h.runSessionIndexPass(ctx, workspaceID, gateReconcileTimeout) {
		return false
	}
	sessionindex.ReconcileOutcome("pass_gate")
	return true
}
