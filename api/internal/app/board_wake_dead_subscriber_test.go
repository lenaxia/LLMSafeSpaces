// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package app

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/api/internal/services/boardsubwake"
)

// resolveScriptedSender scripts the wake's ref resolution over the
// production boardResolvingSender (a scripted phrase lookup); the POST
// leg is the matcher harness's fake.
type resolveScriptedSender struct {
	*wakeFakeSender
	resolver *boardResolvingSender
}

func (s *resolveScriptedSender) ResolveSessionRef(ctx context.Context, workspaceID, ref string) (string, error) {
	return s.resolver.ResolveSessionRef(ctx, workspaceID, ref)
}

// TestBoardWake_ResolveOutageIsNotDeadButMissIs pins the resolve leg's
// classification: a phrase that misses the registry is the provably-dead
// verdict (edges dropped, event-waits released), a registry OUTAGE is
// ambiguous (the bounded wait — nothing dropped, nothing released).
func TestBoardWake_ResolveOutageIsNotDeadButMissIs(t *testing.T) {
	const phrase = "amber-falcon-glides"
	for _, tc := range []struct {
		name   string
		lookup boardPhraseLookup
		dead   bool
	}{
		{"registry miss", func(context.Context, string, string) (string, error) { return "", nil }, true},
		{"registry outage", func(context.Context, string, string) (string, error) {
			return "", errors.New("pgx: connection reset by peer")
		}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newMatcherHarness(t)
			sender := &resolveScriptedSender{wakeFakeSender: h.sender, resolver: newBoardResolvingSender(nil, tc.lookup)}
			w := newBoardWakeWorker(boardWakeWorkerDeps{Store: h.outbox, DB: h.db, Sender: sender, Logger: h.lg})
			ctx := context.Background()
			rec := boardsubwake.Record{
				Key: boardsubwake.RecordKey(phrase, "evt-1"), Subscriber: phrase, EventID: "evt-1",
				Event: "question", EntityKind: "task", EntityID: "t-1", WorkspaceID: "ws-1",
				Status: boardsubwake.StatusPending, CreatedAt: time.Now().UTC(),
			}
			_, err := h.outbox.Mint(ctx, "ws-1", rec)
			require.NoError(t, err)
			w.deliver(ctx, "ws-1", rec)

			require.Empty(t, h.sender.posts, "an unresolved ref never POSTs")
			drops := h.db.subscriberDrops[phrase]
			pending, err := h.outbox.ListPending(ctx, "ws-1")
			require.NoError(t, err)
			if tc.dead {
				require.Equal(t, 1, drops, "a registry miss is the provably-dead verdict")
				require.Empty(t, pending)
				return
			}
			require.Equal(t, 0, drops, "a registry outage must not drop the subscriber or release its waits")
			require.Len(t, pending, 1)
			require.Equal(t, 1, pending[0].Channel.Attempts, "the outage takes the bounded wait")
		})
	}
}
