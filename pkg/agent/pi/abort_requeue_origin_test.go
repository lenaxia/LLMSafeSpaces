// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package pi

import (
	"context"
	"testing"
	"time"

	"github.com/lenaxia/llmsafespaces/pkg/session/agentmessage"
)

// TestAbort_RequeuePreservesOriginAndQueuedAt (tsk-outland-yoke-covers):
// pi's abort drains the queued input and re-queues it as follow_ups. The
// origin rides IN the text (the v2 envelope — pi carries no metadata), so
// the re-queue must forward each drained text byte-for-byte: a 09:33
// owner "Continue" re-queued at 12:17 still says origin user, its outbox
// id, and queuedAt 09:33 — never a re-stamp with the abort's time or a
// different origin.
func TestAbort_RequeuePreservesOriginAndQueuedAt(t *testing.T) {
	queued := time.Date(2026, 12, 30, 17, 33, 0, 0, time.UTC)
	user, err := agentmessage.Stamp("Continue", agentmessage.Envelope{
		Origin: agentmessage.OriginUser, Component: "api.prompt_async",
		Client: "Firefox/140.0", OutboxID: "ob_1798658859842513560_a192f353", QueuedAt: queued,
	})
	if err != nil {
		t.Fatal(err)
	}
	wake, err := agentmessage.Stamp("BOARD WAKE: story tsk-a moved.", agentmessage.Envelope{
		Origin: agentmessage.OriginBoardWake, Component: "api.board_wake_worker",
		EventID: "evt_1", QueuedAt: queued.Add(time.Minute),
	})
	if err != nil {
		t.Fatal(err)
	}
	originals := []string{user, wake}

	a, ft := newFixtureAdapter(t)
	ft.mu.Lock()
	ft.drainResponse = append([]string(nil), originals...)
	ft.mu.Unlock()
	if err := a.Abort(context.Background(), fUserID, fWorkspaceID, fixtureSessionID); err != nil {
		t.Fatalf("Abort: %v", err)
	}

	ft.mu.Lock()
	var requeued []string
	for _, c := range ft.calls {
		if c.Session == fixtureSessionID && c.Command == "follow_up" {
			msg, _ := c.Cmd["message"].(string)
			requeued = append(requeued, msg)
		}
	}
	ft.mu.Unlock()
	if len(requeued) < len(originals) {
		t.Fatalf("re-queued %d messages, want at least %d: %q", len(requeued), len(originals), requeued)
	}
	for i, want := range originals {
		if requeued[i] != want {
			t.Fatalf("re-queue %d is not byte-identical to the drained text:\n got %q\nwant %q", i, requeued[i], want)
		}
	}
	for i, got := range requeued {
		env, found, _ := agentmessage.ParseEnvelope(got)
		if !found {
			t.Fatalf("re-queue %d lost its envelope: %q", i, got)
		}
		orig, _, _ := agentmessage.ParseEnvelope(originals[i%len(originals)])
		if env.Origin != orig.Origin || env.QueuedAt != orig.QueuedAt || env.OutboxID != orig.OutboxID {
			t.Fatalf("re-queue %d changed the origin: got %+v want %+v", i, env, orig)
		}
	}
}
