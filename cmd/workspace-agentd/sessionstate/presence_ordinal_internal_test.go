// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package sessionstate

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	abiv1 "github.com/lenaxia/llmsafespaces/pkg/abi/v1"
)

// Corner case 1: the Lamport rule new = max(prev+1, ts) — every call
// strictly increases, whatever the timestamp.
func TestLamportOrdinal_Rule(t *testing.T) {
	cases := []struct{ prev, ts, want int64 }{
		{0, 0, 1}, // no clock: a plain step
		{0, 1_800_000_000_000, 1_800_000_000_000},                 // first event: the timestamp
		{1_800_000_000_000, 1_800_000_000_000, 1_800_000_000_001}, // same ms: a tie still steps
		{1_900_000_000_000, 1_800_000_000_000, 1_900_000_000_001}, // ts behind (skew/revert): a step, never a stall
		{1_800_000_000_000, 1_900_000_000_000, 1_900_000_000_000}, // ts ahead: lifts to it
		{1_500, 1_800_000_000_000, 1_800_000_000_000},             // a count-era value upgrades by jumping forward
	}
	for _, c := range cases {
		if got := lamportOrdinal(c.prev, c.ts); got != c.want {
			t.Errorf("lamportOrdinal(%d, %d) = %d, want %d", c.prev, c.ts, got, c.want)
		}
		if got := lamportOrdinal(c.prev, c.ts); got <= c.prev {
			t.Errorf("lamportOrdinal(%d, %d) = %d did not increase", c.prev, c.ts, got)
		}
	}
}

// Corner case 3: every harness's timestamp unit normalizes to epoch ms
// at the reader — opencode V1/2.x epoch ms, epoch seconds (integer and
// fractional), micro/nanoseconds, numeric strings, and pi's RFC3339.
func TestNormalizeStoreTimestamp_Formats(t *testing.T) {
	const ms = int64(1_797_146_542_482) // 2026-12-14T…Z
	rfc := time.UnixMilli(ms).UTC().Format(time.RFC3339Nano)
	cases := []struct {
		name string
		raw  string
		want int64
		ok   bool
	}{
		{"epoch ms (opencode V1 / 2.x)", "1797146542482", ms, true},
		{"epoch seconds", "1797146542", 1_797_146_542_000, true},
		{"fractional seconds", "1797146542.482", ms, true},
		{"epoch microseconds", "1797146542482000", ms, true},
		{"epoch nanoseconds", "1797146542482000000", ms, true},
		{"numeric string ms", `"1797146542482"`, ms, true},
		{"RFC3339Nano string (pi)", `"` + rfc + `"`, ms, true},
		{"RFC3339 with offset", `"2026-12-14T00:00:00-08:00"`, time.Date(2026, 12, 14, 8, 0, 0, 0, time.UTC).UnixMilli(), true},
		{"null", "null", 0, false},
		{"absent", "", 0, false},
		{"zero", "0", 0, false},
		{"garbage", `"yesterday"`, 0, false},
	}
	for _, c := range cases {
		got, ok := NormalizeStoreTimestamp(json.RawMessage(c.raw))
		if ok != c.ok || got != c.want {
			t.Errorf("%s: NormalizeStoreTimestamp(%s) = (%d, %v), want (%d, %v)", c.name, c.raw, got, ok, c.want, c.ok)
		}
	}
}

// The tail's own fold: chronological Lamport over tool parts (reaction)
// and turn records (turn); a tool with no clock inherits its message's.
func TestPresenceTail_OrdinalsFold(t *testing.T) {
	tail := PresenceTail{Messages: []PresenceTailMessage{
		{Kind: "user", AtMs: 100},
		{Kind: "assistant", AtMs: 200, Tools: []PresenceTailTool{{AtMs: 150}, {AtMs: 150}, {AtMs: 0}}},
		{Kind: "idle", AtMs: 210},
	}}
	o := tail.ordinals()
	if !o.hasReaction || o.reaction != 200 { // 150, 151, then the clockless tool inherits 200
		t.Fatalf("reaction fold = %d (has=%v), want 200", o.reaction, o.hasReaction)
	}
	if !o.hasTurn || o.turn != 210 {
		t.Fatalf("turn fold = %d (has=%v), want 210", o.turn, o.hasTurn)
	}
	if (PresenceTail{}).ordinals().hasReaction {
		t.Fatal("an empty tail must carry no reaction evidence")
	}
}

// tailAskStore is the ask rig's store plus a fixed tail.
type tailAskStore struct {
	*askTestStore
	tail PresenceTail
}

func (s *tailAskStore) SessionPresenceTail(context.Context, string, int) (PresenceTail, error) {
	return s.tail, nil
}

// Corner case 9: a pending ask the message tail cannot show. The agentd
// restart lost the harness's in-memory ask (the live registry lists
// none); the durable ask store (pending-asks.json, #2563) re-surfaces
// it, and the re-derived row is suspended_ask — not interrupted, not
// idle — even though the tail's newest is an open assistant turn.
func TestPresenceTail_PendingAskFromTheDurableStore(t *testing.T) {
	r := newAskRig(t)
	store := &tailAskStore{askTestStore: r.store, tail: PresenceTail{Open: true, Messages: []PresenceTailMessage{
		{Kind: "user", AtMs: 1_000},
		{Kind: "assistant", AtMs: 2_000, Tools: []PresenceTailTool{{Name: "question", Running: true, AtMs: 2_000}}},
	}}}
	build := func() *Authority {
		a, err := New(Config{
			PlatformDir:  r.dir,
			Parser:       &reseedTestParser{},
			Passwords:    []string{"pw"},
			Store:        store,
			PresenceSink: &reseedTestSink{},
		})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = a.Close() })
		return a
	}
	ctx := context.Background()
	a := build()
	if err := a.Reseed(ctx, ReseedReasonBoot); err != nil {
		t.Fatal(err)
	}
	_ = a.Close()
	// The restart: the harness lost the ask and lists the session idle.
	r.store.set("ses_a", SessionSeed{Status: abiv1.SessionStatus_SESSION_STATUS_IDLE})
	b := build()
	if err := b.Reseed(ctx, ReseedReasonBoot); err != nil {
		t.Fatal(err)
	}
	b.PresencePassForTest(ctx)
	var state PresenceState
	for _, row := range b.PresenceSnapshot() {
		if row.SessionID == "ses_a" {
			state = row.State
		}
	}
	if state != PresenceStateSuspendedAsk {
		t.Fatalf("durable pending ask after restart: state %q, want suspended_ask", state)
	}
	if n := b.Metrics().PresenceInterruptedAtReseed; n != 0 {
		t.Fatalf("an ask-suspended turn was ended as interrupted (%d)", n)
	}
}
