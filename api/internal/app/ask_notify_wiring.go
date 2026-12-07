// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package app

// ask_notify_wiring.go — #2152's app-assembly adapters: the health
// source (asknotify stats → the board's AskOutboxFacts shape; the
// board package is import-clean of api/internal, so the closure
// adapts), and the owner-config adapter (user settings reads for the
// webhook URL + digest-email toggles — fail-open, never
// delivery-blocking: a settings read failure degrades to "not
// configured").

import (
	"context"
	"time"

	"github.com/lenaxia/llmsafespaces/api/internal/services/asknotify"
	"github.com/lenaxia/llmsafespaces/pkg/board"
	"github.com/lenaxia/llmsafespaces/pkg/settings"
)

// askNotifyHealthSource adapts the asknotify store onto the board's
// source contract (stats per workspace). A stats read failure omits
// the workspace — the health line is best-effort by the same posture
// as every other line (a failed read omits, never zeroes).
func askNotifyHealthSource(store *asknotify.Service) board.AskOutboxQuery {
	return func(workspaceIDs []string) map[string]board.AskOutboxFacts {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		out := make(map[string]board.AskOutboxFacts, len(workspaceIDs))
		for _, ws := range workspaceIDs {
			st, err := store.StatsFor(ctx, ws)
			if err != nil {
				continue
			}
			if st.Pending == 0 && st.Acked == 0 && st.Expired == 0 {
				continue // quiet workspace: no row, no noise
			}
			out[ws] = board.AskOutboxFacts{
				Pending:     st.Pending,
				Oldest:      st.Oldest,
				Expired:     st.Expired,
				LoudExpired: st.LoudExpired,
			}
		}
		return out
	}
}

// askNotifyUserConfig reads the owner-side channel config from user
// settings (Tier 3): notifyAskWebhookURL (the owner-configured
// endpoint) and notifyAskDigest (the digest email toggle). Fail-open:
// a settings-store outage reads as "not configured" — the outbox's
// other arms (browser, expiry escalation) are never blocked by it.
type askNotifyUserConfig struct {
	svc *settings.UserService
}

func (c askNotifyUserConfig) WebhookURL(ctx context.Context, userID string) string {
	if c.svc == nil {
		return ""
	}
	url, err := c.svc.GetString(ctx, userID, "notifyAskWebhookURL")
	if err != nil {
		return ""
	}
	return url
}

func (c askNotifyUserConfig) DigestEmail(ctx context.Context, userID string) bool {
	if c.svc == nil {
		return false
	}
	on, err := c.svc.GetBool(ctx, userID, "notifyAskDigest")
	if err != nil {
		return false
	}
	return on
}
