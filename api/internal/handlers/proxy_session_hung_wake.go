// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package handlers

// proxy_session_hung_wake.go — the D6 escalation's manager-facing wake
// seam (the 2026-12-14 incident): the sweep logged "session hung
// (notify-only)" SEVEN times across 2.5h and nothing woke the
// orchestrator — the notify-only design assumed a human watching the
// log line. When the (unchanged, notify-only) workspace.alert fires,
// the sweep also wakes the manager the way story transitions do: the
// board event rides the subscription/event surface (the claim's story),
// the subscription matcher fans it out to the containing epic's and
// project's subscribers (#2311), and the wake worker lands it in the
// manager's session as its next turn.
//
// The board join rides a NARROW seam (the QuietBoardLookup discipline —
// the SetFrameObserver one-function wiring style): the proxy handler
// never holds the board service; app.go passes the wake publisher.
// Nil = inert (board disabled, engine-dark, pre-wiring boot): the
// notify-only alert is the surface, exactly as before. A hung session
// holding no claim (a user chat, a parked row) has no story to ride —
// the wake surface reports that honestly (Published=false) and the
// alert remains the notification.

import (
	"context"
	"time"

	"github.com/lenaxia/llmsafespaces/pkg/agentd"
)

// hungWakeBudget bounds ONE wake publish (the resolve + record +
// post-commit fan-out): a wedged board must not wedge the sweep — the
// budget is spent inside the per-workspace loop, one workspace's
// latency cannot starve the rest. Var for tests.
var hungWakeBudget = 5 * time.Second

// SessionHungWake is the D6 escalation's manager-facing wake request —
// the escalation's evidence, verbatim (the statusz shape).
type SessionHungWake struct {
	// SessionID is the hung session's identity (the oldest-busy
	// session the alert named).
	SessionID string
	// OldestBusySeconds / LastProgressSeconds / BusyAges are the hang
	// metrics (the alert's evidence, carried onto the wake).
	OldestBusySeconds   int
	LastProgressSeconds int
	BusyAges            map[string]int
}

// SessionHungWakeOutcome reports what the wake surface did.
type SessionHungWakeOutcome struct {
	// Published: the wake rode a claimed story (the board event
	// recorded + published on the subscription surface). False when
	// the session holds no claim — no story, no manager subscribed
	// anywhere specific.
	Published bool
	// StoryShortID is the claim's story (the wake's entity context).
	StoryShortID string
}

// SessionHungWaker is the narrow board seam: the D6 escalation's
// manager-facing wake publisher (the subscription/event surface — the
// same publisher chain story transitions ride). Implemented app-side
// over the board pool; the events filter and the hierarchical fan-out
// are the matcher's existing semantics.
type SessionHungWaker interface {
	WakeSessionHung(ctx context.Context, workspaceID string, w SessionHungWake) (SessionHungWakeOutcome, error)
}

// SetSessionHungWaker installs the wake publisher (app.go's board
// wiring; nil = inert). Safe before or after Start: the sweep reads the
// seam per pass (the quietBoardLookup style — mutex-guarded, late-bound).
func (h *ProxyHandler) SetSessionHungWaker(waker SessionHungWaker) {
	h.sessionHungWakerMu.Lock()
	h.sessionHungWaker = waker
	h.sessionHungWakerMu.Unlock()
}

func (h *ProxyHandler) currentSessionHungWaker() SessionHungWaker {
	h.sessionHungWakerMu.RLock()
	defer h.sessionHungWakerMu.RUnlock()
	return h.sessionHungWaker
}

// publishSessionHungWake is the D6 escalation's wake leg: the claim's
// story resolves app-side, the board event records + publishes on the
// subscription surface, and the matcher fans it out (#2311). Best-
// effort and bounded — a wedged board degrades to the notify-only log,
// never blocks the sweep; a session with no claim publishes nothing
// (the SSE alert is that session's surface). Called only where the
// alert itself fired (the sweep's cooldown gates both).
func (h *ProxyHandler) publishSessionHungWake(workspaceID, sessionID string, sz *agentd.StatuszResponse) {
	waker := h.currentSessionHungWaker()
	if waker == nil || sessionID == "" || sz == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), hungWakeBudget)
	defer cancel()
	out, err := waker.WakeSessionHung(ctx, workspaceID, SessionHungWake{
		SessionID:           sessionID,
		OldestBusySeconds:   sz.OldestBusySeconds,
		LastProgressSeconds: sz.LastProgressSeconds,
		BusyAges:            sz.BusyAges,
	})
	if err != nil {
		h.logger.Warn("D6 escalation: manager wake failed (the notify-only alert stands)",
			"workspaceID", workspaceID, "session", sessionID, "error", err.Error())
		return
	}
	if out.Published {
		h.logger.Info("D6 escalation: manager wake published on the subscription surface",
			"workspaceID", workspaceID, "session", sessionID, "story", out.StoryShortID,
			"oldestBusySeconds", sz.OldestBusySeconds, "lastProgressSeconds", sz.LastProgressSeconds)
	}
	// Published=false: the hung session holds no claim — no story to
	// ride, no manager subscribed anywhere specific. Silent here; the
	// workspace.alert above is the notification.
}
