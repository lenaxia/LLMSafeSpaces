// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package app

// board_session_hung_wake.go — the D6 hang's production SessionHungWaker
// (the 2026-12-14 incident): the proxy sweep's escalation publishes its
// manager-facing wake through the board SessionHungStore — the claim's
// story resolves workspace-scoped, the session_hung audit event records
// + publishes on the SAME post-matcher-wrap publisher chain story
// transitions ride, and the subscription matcher fans it out to the
// containing epic's and project's subscribers (#2311). The store and
// publisher wiring live in app.go (move-together with the presence /
// generation stores); this adapter is the handlers-side seam's one
// implementation — the proxy handler never holds the board service.

import (
	"context"

	"github.com/lenaxia/llmsafespaces/api/internal/handlers"
	"github.com/lenaxia/llmsafespaces/pkg/board"
)

// sessionHungRecorder is the adapter's narrow store seam (test-fakeable
// — the mapping pin exercises the outcome translation without a pool;
// the production implementation is the board.SessionHungStore).
type sessionHungRecorder interface {
	RecordSessionHung(ctx context.Context, workspaceID string, in board.SessionHungIn) (board.SessionHungOutcome, error)
}

// sessionHungWaker is the production seam implementation.
type sessionHungWaker struct {
	store sessionHungRecorder
}

// newSessionHungWaker builds the D6 wake seam over the shared store.
func newSessionHungWaker(store sessionHungRecorder) handlers.SessionHungWaker {
	return &sessionHungWaker{store: store}
}

// WakeSessionHung implements handlers.SessionHungWaker: the store
// resolves the claim, records the event, and publishes it post-commit;
// the outcome maps onto the handler's view. The mapping is the honest
// log line's contract: Published ⇔ the store's Acted ⇔ the event
// LANDED on the subscription surface (the store reports publish truth —
// a dedup re-record is Acted=false, never "published"), and the story
// short id is what the wake names. The handler logs "manager wake
// published" ONLY on Published=true — a false positive here would be
// the exact lying-log class the 2026-12-14 incident exists to fix.
func (w *sessionHungWaker) WakeSessionHung(ctx context.Context, workspaceID string, wake handlers.SessionHungWake) (handlers.SessionHungWakeOutcome, error) {
	out, err := w.store.RecordSessionHung(ctx, workspaceID, board.SessionHungIn{
		SessionID:           wake.SessionID,
		OldestBusySeconds:   wake.OldestBusySeconds,
		LastProgressSeconds: wake.LastProgressSeconds,
		BusyAges:            busyAgesSlice(wake.BusyAges),
	})
	if err != nil {
		return handlers.SessionHungWakeOutcome{}, err
	}
	return handlers.SessionHungWakeOutcome{
		Published:    out.Acted,
		StoryShortID: out.ShortID,
	}, nil
}

// busyAgesSlice normalizes the alert's busy map onto the store's slice
// shape (nil-safe; map iteration order is irrelevant — the evidence is
// the set of busy ages).
func busyAgesSlice(ages map[string]int) []int {
	if len(ages) == 0 {
		return nil
	}
	out := make([]int, 0, len(ages))
	for _, v := range ages {
		out = append(out, v)
	}
	return out
}
