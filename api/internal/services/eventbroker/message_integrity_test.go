// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package eventbroker

// message_integrity_test.go — the SSE-replay arm of the
// message-integrity class guard: after a disconnect/reconnect cycle
// (the user stream's Last-Event-ID replay), the message history
// re-delivers in chronological order — the events published during
// the disconnected period arrive after the earlier ones, strictly in
// publish order, never interleaved with events the client already
// saw.
//
// The instance this closes (the class as hit live): SSE
// reconnection replayed messages out of order — the chat timeline
// rendered the disconnected-period messages interleaved with (or
// ahead of) messages the client had already consumed, breaking the
// history renderer's chronological assumption.
//
// GUARD: replayBuffer.sinceLocked — the retained frames replay in
// PUBLISH order (append order == id order), the ID space is
// gapless/monotonic per user, and the gap arms resync (never a
// silent empty replay). Mutation: return the retained frames in any
// order other than ascending (reverse, head-first ring walk) and the
// ordering assertions go red; a replay that re-delivers consumed
// events (id ≤ cursor) goes red on the no-interleave assertion.

import (
	"testing"

	apitypes "github.com/lenaxia/llmsafespaces/api/internal/types"
)

// TestSSEReplayOrdering — the disconnect/reconnect cycle over the
// user stream's replay ring.
func TestSSEReplayOrdering(t *testing.T) {
	b := NewUserEventBroker()
	const uid = "user-integrity"

	// The timeline events (message-shaped: one per chat message, in
	// send order).
	msg := func(i int) apitypes.WorkspaceSSEEvent {
		return apitypes.WorkspaceSSEEvent{
			Type:      "agent.event",
			SessionID: "sess-integrity",
			Data:      map[string]any{"messageIndex": i, "role": "user"},
		}
	}

	// CONNECTED: messages 0..4 flow while the client is attached (the
	// client's cursor advances with each id: line).
	for i := 0; i < 5; i++ {
		b.PublishToUser(uid, msg(i))
	}
	last := b.LastEventID(uid)
	if last == 0 {
		t.Fatal("the connected period must have minted event ids")
	}

	// DISCONNECTED: messages 5..11 are published while nobody is
	// attached (the disconnect window).
	for i := 5; i < 12; i++ {
		b.PublishToUser(uid, msg(i))
	}

	// RECONNECT: the client presents its cursor (Last-Event-ID) — the
	// replay must re-deliver exactly the missed events, in publish
	// order, ascending.
	entries, gap := b.Replay(uid, last)
	if gap {
		t.Fatalf("a cursor inside the ring's window must replay gaplessly (no resync): lastID=%d", last)
	}
	if len(entries) != 7 {
		t.Fatalf("the replay must deliver exactly the 7 disconnected-period events, got %d", len(entries))
	}
	prev := last
	for i, e := range entries {
		if e.ID <= prev {
			t.Fatalf("replay order broke at entry %d: id %d after cursor %d — a message published DURING the disconnected period replayed at or ahead of a consumed id (interleaving)", i, e.ID, prev)
		}
		if e.ID != prev+1 {
			t.Fatalf("replay skipped or duplicated an id: got %d want %d (the ring's ids are gapless per user)", e.ID, prev+1)
		}
		prev = e.ID
		// The disconnected-period messages appear in send order —
		// never reordered among themselves.
		want := i + 5
		data, _ := e.Event.Data.(map[string]any)
		if got := data["messageIndex"]; got != want && got != int64(want) && got != float64(want) {
			t.Fatalf("replay re-ordered the disconnected-period messages: position %d carried messageIndex %v want %d", i, got, want)
		}
	}

	// No event the client already consumed is re-delivered (the
	// no-interleave rule: old events never mix back in).
	for _, e := range entries {
		if e.ID <= last {
			t.Fatalf("a consumed event (id %d ≤ cursor %d) was re-delivered — the timeline would interleave", e.ID, last)
		}
	}

	// A SECOND reconnect at the fresh head replays nothing (the
	// client is current — not a gap, never a silent resync).
	entries2, gap2 := b.Replay(uid, b.LastEventID(uid))
	if gap2 || len(entries2) != 0 {
		t.Fatalf("a current cursor must replay empty without a gap verdict: (%d entries, gap=%v)", len(entries2), gap2)
	}

	// A cursor BELOW the ring's low-water (an overflowed ring) is an
	// honest gap → resync, never a silent empty replay (the client
	// refetches history — the fresh chronological snapshot).
	for i := 0; i < replayBufferSize+2; i++ {
		b.PublishToUser(uid, msg(100+i))
	}
	stale := last // below the ring's new low-water (the ring evicted it)
	entries3, gap3 := b.Replay(uid, stale)
	if !gap3 {
		t.Fatalf("a cursor below the ring's low-water must be a gap (resync — the fresh-snapshot path), got %d entries", len(entries3))
	}
	// And the resync path replays only what the ring still RETAINS —
	// ascending, in publish order, no consumed event interleaved.
	prev3 := stale
	for i, e := range entries3 {
		if e.ID <= prev3 {
			t.Fatalf("overflow replay order broke at %d: id %d after %d", i, e.ID, prev3)
		}
		prev3 = e.ID
	}

	// The id space stays monotonic per user across the whole cycle
	// (publish order IS the replay order).
	lastNow := b.LastEventID(uid)
	if lastNow <= last {
		t.Fatalf("event ids must stay monotonic: %d then %d", last, lastNow)
	}
	_ = lastNow
}
