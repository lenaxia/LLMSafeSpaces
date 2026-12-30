// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package sessionstate_test

// presence_tail_test.go — the boot re-derivation's one-page tail and the
// timestamp/Lamport ordinals (tsk-windy-magnet-pearls). The 2026-12-29
// defect: the re-derivation recounted the WHOLE history under a
// 50 × 40 = 2000-message page budget, and every session past 2000
// messages published UNKNOWN until agentd restarted — the orchestrator's
// own ~2950-message session held the workspace's recovery banner on for
// a day. Each pin below names the corner case it covers (the story's
// numbered list).

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/lenaxia/llmsafespaces/cmd/workspace-agentd/sessionstate"
	abiv1 "github.com/lenaxia/llmsafespaces/pkg/abi/v1"
)

func tailMsg(kind string, atMs int64, tools ...sessionstate.PresenceTailTool) sessionstate.PresenceTailMessage {
	return sessionstate.PresenceTailMessage{ID: fmt.Sprintf("m-%s-%d", kind, atMs), Kind: kind, AtMs: atMs, Tools: tools}
}

func doneTool(atMs int64) sessionstate.PresenceTailTool {
	return sessionstate.PresenceTailTool{Name: "bash", AtMs: atMs}
}

func presenceRowNow(t *testing.T, h *presenceHarness, sid string) sessionstate.PresenceRow {
	t.Helper()
	for _, r := range h.a.PresenceSnapshot() {
		if r.SessionID == sid {
			return r
		}
	}
	t.Fatalf("no presence row for %s", sid)
	return sessionstate.PresenceRow{}
}

func reseedBoot(t *testing.T, h *presenceHarness) {
	t.Helper()
	if err := h.a.Reseed(context.Background(), sessionstate.ReseedReasonBoot); err != nil {
		t.Fatalf("Reseed: %v", err)
	}
}

// historyTail is a 10k-message session as the store would answer the
// newest-page read: the reader hands back only the newest limit.
func historyTail(n int, baseMs int64) sessionstate.PresenceTail {
	tail := sessionstate.PresenceTail{}
	for i := 0; i < n; i++ {
		ts := baseMs + int64(i)*1000
		if i%2 == 0 {
			tail.Messages = append(tail.Messages, tailMsg("user", ts))
		} else {
			tail.Messages = append(tail.Messages, tailMsg("assistant", ts, doneTool(ts)))
		}
	}
	return tail
}

// The headline: a session with 10,000 messages (5× the old 2000-message
// ceiling) converges on the FIRST pass, in exactly ONE tail read — no
// history walk, no page budget, no permanent unknown. Born-red against
// the count walk (the page budget exhausted at 2000 → unknown forever).
func TestPresenceTail_TenThousandMessageSessionConvergesInOneRead(t *testing.T) {
	h := newPresenceHarness(t)
	h.store.setSeed("big", sessionstate.SessionSeed{Status: abiv1.SessionStatus_SESSION_STATUS_IDLE})
	base := h.clock().Add(-24 * time.Hour).UnixMilli()
	h.store.setTail("big", historyTail(10_000, base))
	reseedBoot(t, h)

	h.presencePass()
	row := presenceRowNow(t, h, "big")
	if row.State != sessionstate.PresenceStateIdle {
		t.Fatalf("10k-message session after one pass: state %q, want idle (converged)", row.State)
	}
	if got := h.store.reads("big"); got != 1 {
		t.Fatalf("tail reads = %d, want exactly 1 (one page, never a history walk)", got)
	}
	newest := base + 9_999*1000
	if row.ReactionSeq != newest {
		t.Fatalf("reaction_seq = %d, want the newest tool part's store timestamp %d", row.ReactionSeq, newest)
	}
	if row.TurnSeq != newest {
		t.Fatalf("turn_seq = %d, want the newest turn's store timestamp %d", row.TurnSeq, newest)
	}
	if m := h.a.Metrics(); m.PresenceBootUnknown != 0 || m.PresenceRederived != 1 {
		t.Fatalf("metrics after convergence: boot_unknown=%d rederived=%d, want 0 and 1", m.PresenceBootUnknown, m.PresenceRederived)
	}
}

// Corner cases 1 + 2 (live events): the Lamport rule on every live
// event. A timestamp in the FUTURE (a skewed-ahead node) lifts the
// ordinal; later real events carrying SMALLER timestamps still step it
// (plain max(prev, ts) would stall there — consumers would read "no
// progress"); a timestamp before the last published value steps it too.
func TestPresenceOrdinal_LiveEventsLamportThroughClockSkew(t *testing.T) {
	h := newPresenceHarness(t)
	now := h.clock()
	toolAt := func(id string, at time.Time) *abiv1.Event {
		e := toolPartEvent("s1", id, abiv1.ToolStatus_TOOL_STATUS_RUNNING)
		e.Timestamp = timestamppb.New(at)
		return e
	}
	h.a.IngestForTest(presenceStatusEvent("s1", abiv1.SessionStatus_SESSION_STATUS_BUSY))

	h.a.IngestForTest(toolAt("p-future", now.Add(time.Hour)))
	ahead := presenceRowNow(t, h, "s1").ReactionSeq
	if ahead != now.Add(time.Hour).UnixMilli() {
		t.Fatalf("a future timestamp lifts the ordinal to it: got %d, want %d", ahead, now.Add(time.Hour).UnixMilli())
	}
	prev := ahead
	for i, at := range []time.Time{now, now.Add(-time.Hour), now.Add(time.Second)} {
		h.a.IngestForTest(toolAt(fmt.Sprintf("p-real-%d", i), at))
		got := presenceRowNow(t, h, "s1").ReactionSeq
		if got <= prev {
			t.Fatalf("event %d (ts %s behind the published ordinal): reaction_seq %d did not increase past %d — the plain-max stall", i, at, got, prev)
		}
		prev = got
	}

	// turn_seq: the busy→idle edge follows the same rule.
	t0 := presenceRowNow(t, h, "s1").TurnSeq
	h.a.IngestForTest(presenceStatusEvent("s1", abiv1.SessionStatus_SESSION_STATUS_IDLE))
	t1 := presenceRowNow(t, h, "s1").TurnSeq
	if t1 <= t0 {
		t.Fatalf("turn end: turn_seq %d did not increase past %d", t1, t0)
	}
}

// Corner case 4: same-millisecond events. Two tool parts stamped in ONE
// millisecond still step the ordinal twice — live, and in the boot tail
// (the in-page position is the tie-break).
func TestPresenceOrdinal_SameMillisecondTiesStillIncrease(t *testing.T) {
	h := newPresenceHarness(t)
	at := h.clock()
	h.a.IngestForTest(presenceStatusEvent("s1", abiv1.SessionStatus_SESSION_STATUS_BUSY))
	for i := 0; i < 2; i++ {
		e := toolPartEvent("s1", fmt.Sprintf("p%d", i), abiv1.ToolStatus_TOOL_STATUS_RUNNING)
		e.Timestamp = timestamppb.New(at)
		h.a.IngestForTest(e)
	}
	if got, want := presenceRowNow(t, h, "s1").ReactionSeq, at.UnixMilli()+1; got != want {
		t.Fatalf("two live tool parts in one ms: reaction_seq %d, want %d (ts, then ts+1)", got, want)
	}

	// The boot tail: two tool parts at one store timestamp.
	h2 := newPresenceHarness(t)
	ts := h2.clock().Add(-time.Minute).UnixMilli()
	h2.store.setSeed("s2", sessionstate.SessionSeed{Status: abiv1.SessionStatus_SESSION_STATUS_IDLE})
	h2.store.setTail("s2", sessionstate.PresenceTail{Messages: []sessionstate.PresenceTailMessage{
		tailMsg("assistant", ts, doneTool(ts), doneTool(ts)),
	}})
	reseedBoot(t, h2)
	h2.presencePass()
	if got := presenceRowNow(t, h2, "s2").ReactionSeq; got != ts+1 {
		t.Fatalf("two tail tool parts in one ms: reaction_seq %d, want %d", got, ts+1)
	}
}

// Corner cases 1, 2, 6 and 10 across a RESTART: the ordinal never
// decreases — the durable high-water mark (presence-ordinals.json in the
// platform dir) floors the boot derivation even when the store's newest
// timestamp is OLDER than the last published value (a clock-behind node
// move, a restored store, a revert that removed the newest messages);
// the boot derivation is an update too (new = max(prev+1, derived)).
// A LOST high-water (new PVC) derives from the store timestamps alone.
func TestPresenceOrdinal_MonotonicAcrossRestart(t *testing.T) {
	dir := t.TempDir()
	withDir := func(cfg *sessionstate.Config) { cfg.PlatformDir = dir }

	// Process 1: live activity published far ahead of the store clock.
	h1 := newPresenceHarness(t, withDir)
	h1.store.setSeed("s1", sessionstate.SessionSeed{Status: abiv1.SessionStatus_SESSION_STATUS_IDLE})
	storeTs := h1.clock().Add(-time.Hour).UnixMilli()
	h1.store.setTail("s1", sessionstate.PresenceTail{Messages: []sessionstate.PresenceTailMessage{
		tailMsg("user", storeTs-10),
		tailMsg("assistant", storeTs, doneTool(storeTs)),
	}})
	reseedBoot(t, h1)
	h1.presencePass()
	h1.a.IngestForTest(presenceStatusEvent("s1", abiv1.SessionStatus_SESSION_STATUS_BUSY))
	ahead := h1.clock().Add(30 * time.Minute) // a skewed-ahead node
	e := toolPartEvent("s1", "p-ahead", abiv1.ToolStatus_TOOL_STATUS_RUNNING)
	e.Timestamp = timestamppb.New(ahead)
	h1.a.IngestForTest(e)
	h1.presencePass() // the mid_turn transition publishes the lifted ordinal
	h1.a.IngestForTest(presenceStatusEvent("s1", abiv1.SessionStatus_SESSION_STATUS_IDLE))
	h1.presencePass()
	published := h1.sink.rowsOf("s1")
	last := published[len(published)-1]
	if last.ReactionSeq != ahead.UnixMilli() {
		t.Fatalf("precondition: published reaction_seq %d, want %d", last.ReactionSeq, ahead.UnixMilli())
	}
	_ = h1.a.Close()

	// Process 2 (same platform dir): the store tail is OLDER than the
	// published value — the revert/restore/skew shape (the newest
	// message removed: the tail's newest is storeTs-10's user turn).
	h2 := newPresenceHarness(t, withDir)
	h2.store.setSeed("s1", sessionstate.SessionSeed{Status: abiv1.SessionStatus_SESSION_STATUS_IDLE})
	h2.store.setTail("s1", sessionstate.PresenceTail{Messages: []sessionstate.PresenceTailMessage{
		tailMsg("assistant", storeTs-20, doneTool(storeTs-20)),
	}})
	reseedBoot(t, h2)
	h2.presencePass()
	row := presenceRowNow(t, h2, "s1")
	if row.ReactionSeq <= last.ReactionSeq {
		t.Fatalf("restart with an older store tail: reaction_seq %d ≤ the published %d — the ordinal went backwards/stalled", row.ReactionSeq, last.ReactionSeq)
	}
	if row.TurnSeq <= last.TurnSeq {
		t.Fatalf("restart with an older store tail: turn_seq %d ≤ the published %d", row.TurnSeq, last.TurnSeq)
	}
	if row.State != sessionstate.PresenceStateIdle {
		t.Fatalf("the state reflects the new tail: %q, want idle", row.State)
	}

	// Process 3 (LOST high-water — a fresh platform dir): prev = 0, the
	// ordinal derives from the store timestamps alone.
	h3 := newPresenceHarness(t)
	h3.store.setSeed("s1", sessionstate.SessionSeed{Status: abiv1.SessionStatus_SESSION_STATUS_IDLE})
	h3.store.setTail("s1", sessionstate.PresenceTail{Messages: []sessionstate.PresenceTailMessage{
		tailMsg("assistant", storeTs, doneTool(storeTs)),
	}})
	reseedBoot(t, h3)
	h3.presencePass()
	if got := presenceRowNow(t, h3, "s1"); got.ReactionSeq != storeTs || got.State != sessionstate.PresenceStateIdle {
		t.Fatalf("lost high-water: reaction_seq %d state %q, want the store timestamp %d and idle", got.ReactionSeq, got.State, storeTs)
	}
}

// An in-process reseed (a harness generation change — no agentd
// restart) carries the record's LIVE ordinals as the floor.
func TestPresenceOrdinal_InProcessReseedCarriesTheLiveFloor(t *testing.T) {
	h := newPresenceHarness(t)
	h.store.setSeed("s1", sessionstate.SessionSeed{Status: abiv1.SessionStatus_SESSION_STATUS_IDLE})
	h.a.IngestForTest(presenceStatusEvent("s1", abiv1.SessionStatus_SESSION_STATUS_BUSY))
	e := toolPartEvent("s1", "p1", abiv1.ToolStatus_TOOL_STATUS_RUNNING)
	ahead := h.clock().Add(time.Hour)
	e.Timestamp = timestamppb.New(ahead)
	h.a.IngestForTest(e)
	if err := h.a.Reseed(context.Background(), sessionstate.ReseedReasonGenerationChange); err != nil {
		t.Fatalf("Reseed: %v", err)
	}
	if got := presenceRowNow(t, h, "s1").ReactionSeq; got != ahead.UnixMilli() {
		t.Fatalf("in-process reseed lost the live floor: reaction_seq %d, want %d", got, ahead.UnixMilli())
	}
}

// Corner case 7: an empty session (0 messages) converges to idle on the
// first pass with the ordinals at their floor (0 — nothing ever
// happened) — never unknown forever, never invented progress.
func TestPresenceTail_EmptySessionIdleOrdinalsAtFloor(t *testing.T) {
	h := newPresenceHarness(t)
	h.store.setSeed("empty", sessionstate.SessionSeed{Status: abiv1.SessionStatus_SESSION_STATUS_IDLE})
	h.store.setTail("empty", sessionstate.PresenceTail{})
	reseedBoot(t, h)
	h.presencePass()
	row := presenceRowNow(t, h, "empty")
	if row.State != sessionstate.PresenceStateIdle || row.ReactionSeq != 0 || row.TurnSeq != 0 {
		t.Fatalf("empty session: state %q reaction %d turn %d, want idle 0 0", row.State, row.ReactionSeq, row.TurnSeq)
	}
}

// Corner case 8: a turn in flight at the restart. (a) The live registry
// still owns it (the seed is BUSY — an agentd-only restart): mid_turn.
// (b) No live owner (the harness restart killed it — the seed is idle,
// the tail's newest is a user message with no reply, or an assistant
// still holding a running tool part): the turn ENDS — idle with the turn
// ordinal stepped and the interruption counted (the history read renders
// it aborted_system, #2596/#2627) — never busy-forever, never a silent
// idle that hides the ended turn.
func TestPresenceTail_InFlightTurnAtRestart(t *testing.T) {
	cases := []struct {
		name  string
		seed  abiv1.SessionStatus
		tail  sessionstate.PresenceTail
		want  sessionstate.PresenceState
		ended bool
	}{
		{"live owner keeps it busy", abiv1.SessionStatus_SESSION_STATUS_BUSY,
			sessionstate.PresenceTail{Open: true, Messages: []sessionstate.PresenceTailMessage{tailMsg("user", 1_000)}},
			sessionstate.PresenceStateMidTurn, false},
		{"user message with no reply, no owner", abiv1.SessionStatus_SESSION_STATUS_IDLE,
			sessionstate.PresenceTail{Open: true, Messages: []sessionstate.PresenceTailMessage{tailMsg("user", 1_000)}},
			sessionstate.PresenceStateIdle, true},
		{"assistant with a running tool, no owner", abiv1.SessionStatus_SESSION_STATUS_IDLE,
			sessionstate.PresenceTail{Open: true, Messages: []sessionstate.PresenceTailMessage{
				tailMsg("user", 1_000),
				tailMsg("assistant", 2_000, sessionstate.PresenceTailTool{Name: "bash", Running: true, AtMs: 2_000}),
			}},
			sessionstate.PresenceStateIdle, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newPresenceHarness(t)
			h.store.setSeed("s1", sessionstate.SessionSeed{Status: tc.seed})
			h.store.setTail("s1", tc.tail)
			reseedBoot(t, h)
			h.presencePass()
			row := presenceRowNow(t, h, "s1")
			if row.State != tc.want {
				t.Fatalf("state %q, want %q", row.State, tc.want)
			}
			interrupted := h.a.Metrics().PresenceInterruptedAtReseed
			if tc.ended && interrupted != 1 {
				t.Fatalf("an open turn with no live owner must END (interrupted=1), got %d", interrupted)
			}
			if !tc.ended && interrupted != 0 {
				t.Fatalf("a live-owned turn must never be ended at the restart (interrupted=%d)", interrupted)
			}
			if tc.ended && row.TurnSeq == 0 {
				t.Fatalf("the interrupted turn's end must step turn_seq (got 0)")
			}
		})
	}
}

// Corner case 12: a parent session whose task tool awaits a child — the
// live registry holds the parent's turn (BUSY), the tail's newest is a
// running `task` tool. The parent stays mid_turn; the tail never demotes
// a busy fold.
func TestPresenceTail_ParentAwaitingChildStaysBusy(t *testing.T) {
	h := newPresenceHarness(t)
	h.store.setSeed("parent", sessionstate.SessionSeed{Status: abiv1.SessionStatus_SESSION_STATUS_BUSY, LiveBusy: true})
	h.store.setTail("parent", sessionstate.PresenceTail{Open: true, Messages: []sessionstate.PresenceTailMessage{
		tailMsg("user", 1_000),
		tailMsg("assistant", 2_000, sessionstate.PresenceTailTool{Name: "task", Running: true, AtMs: 2_000}),
	}})
	reseedBoot(t, h)
	h.presencePass()
	if row := presenceRowNow(t, h, "parent"); row.State != sessionstate.PresenceStateMidTurn {
		t.Fatalf("parent awaiting its child: state %q, want mid_turn", row.State)
	}
	if n := h.a.Metrics().PresenceInterruptedAtReseed; n != 0 {
		t.Fatalf("a live parent turn was ended at the restart (interrupted=%d)", n)
	}
}

// Corner case 11: a compaction is the newest record. It counts as
// activity (the turn ordinal lifts to its timestamp); the state comes
// from the fold/what follows it (a completed compaction closes nothing
// open — idle).
func TestPresenceTail_CompactionNewestIsActivity(t *testing.T) {
	h := newPresenceHarness(t)
	h.store.setSeed("s1", sessionstate.SessionSeed{Status: abiv1.SessionStatus_SESSION_STATUS_IDLE})
	ts := h.clock().Add(-time.Minute).UnixMilli()
	h.store.setTail("s1", sessionstate.PresenceTail{Messages: []sessionstate.PresenceTailMessage{
		tailMsg("assistant", ts-5_000, doneTool(ts-5_000)),
		tailMsg("idle", ts-4_000),
		tailMsg("compaction", ts),
	}})
	reseedBoot(t, h)
	h.presencePass()
	row := presenceRowNow(t, h, "s1")
	if row.State != sessionstate.PresenceStateIdle {
		t.Fatalf("completed compaction newest: state %q, want idle", row.State)
	}
	if row.TurnSeq != ts {
		t.Fatalf("the compaction is activity: turn_seq %d, want its timestamp %d", row.TurnSeq, ts)
	}
}

// Corner case 15: the store read FAILS (harness down at boot, timeout,
// 5xx). The row stays UNKNOWN — never idle on a read error — and retries
// with backoff (no re-read before the backoff elapses); after the bound
// it DEGRADES to the fold's store-attested state with the metric (not a
// permanent unknown).
func TestPresenceTail_ReadFailureNeverIdleThenBoundedDegrade(t *testing.T) {
	h := newPresenceHarness(t)
	h.store.setSeed("s1", sessionstate.SessionSeed{Status: abiv1.SessionStatus_SESSION_STATUS_IDLE})
	h.store.setErr("s1", errors.New("GET /session/s1/message: status 503"))
	reseedBoot(t, h)

	h.presencePass()
	if got := h.store.reads("s1"); got != 1 {
		t.Fatalf("first pass reads = %d, want 1", got)
	}
	h.presencePass() // inside the backoff: no second read
	if got := h.store.reads("s1"); got != 1 {
		t.Fatalf("a failed read retried inside its backoff (reads=%d)", got)
	}
	fails := 1
	for fails < 5 {
		for _, r := range h.sink.rowsOf("s1") {
			if r.State == sessionstate.PresenceStateIdle {
				t.Fatalf("a read error published IDLE (after %d failures) — the never-idle-on-error rule", fails)
			}
		}
		if s := presenceRowNow(t, h, "s1").State; s != sessionstate.PresenceStateUnknown {
			t.Fatalf("after %d failed reads: state %q, want unknown (the bounded window)", fails, s)
		}
		h.advance(3 * time.Minute) // past any backoff
		h.presencePass()
		fails++
		if got := h.store.reads("s1"); got != fails {
			t.Fatalf("reads = %d after the backoff, want %d", got, fails)
		}
	}
	row := presenceRowNow(t, h, "s1")
	if row.State == sessionstate.PresenceStateUnknown {
		t.Fatalf("after %d failed reads the row is still unknown — the bound must degrade it (never a permanent unknown)", fails)
	}
	if row.State != sessionstate.PresenceStateIdle {
		t.Fatalf("degraded state %q, want the fold's store-attested idle", row.State)
	}
	if m := h.a.Metrics(); m.PresenceRederiveDegraded != 1 || m.PresenceBootUnknown != 0 {
		t.Fatalf("degrade metrics: degraded=%d boot_unknown=%d, want 1 and 0", m.PresenceRederiveDegraded, m.PresenceBootUnknown)
	}
	if row.ReactionSeq <= 0 || row.TurnSeq <= 0 {
		t.Fatalf("the degrade's conservative ordinal step is false-high: reaction %d turn %d", row.ReactionSeq, row.TurnSeq)
	}

	// A busy fold degrades to mid_turn (the live registry's own verdict).
	hb := newPresenceHarness(t)
	hb.store.setSeed("s2", sessionstate.SessionSeed{Status: abiv1.SessionStatus_SESSION_STATUS_BUSY, LiveBusy: true})
	hb.store.setErr("s2", errors.New("timeout"))
	reseedBoot(t, hb)
	for i := 0; i < 5; i++ {
		hb.presencePass()
		hb.advance(3 * time.Minute)
	}
	if s := presenceRowNow(t, hb, "s2").State; s != sessionstate.PresenceStateMidTurn {
		t.Fatalf("busy fold degraded to %q, want mid_turn", s)
	}

	// Recovery inside the bound: the next good read converges normally.
	hr := newPresenceHarness(t)
	hr.store.setSeed("s3", sessionstate.SessionSeed{Status: abiv1.SessionStatus_SESSION_STATUS_IDLE})
	hr.store.setErr("s3", errors.New("connection refused"))
	reseedBoot(t, hr)
	hr.presencePass()
	hr.store.setErr("s3", nil)
	hr.store.setTail("s3", sessionstate.PresenceTail{})
	hr.advance(time.Minute)
	hr.presencePass()
	if s := presenceRowNow(t, hr, "s3").State; s != sessionstate.PresenceStateIdle {
		t.Fatalf("a good read after a failure: state %q, want idle", s)
	}
	if m := hr.a.Metrics(); m.PresenceRederiveDegraded != 0 {
		t.Fatalf("a recovered read is not a degrade (degraded=%d)", m.PresenceRederiveDegraded)
	}
}

// Corner case 16: the session disappears between the list and the read
// (404). It drops from the re-derivation — the one-shot dead reap — no
// crash, no permanent unknown, no further reads.
func TestPresenceTail_VanishedSessionIsReapedNotUnknownForever(t *testing.T) {
	h := newPresenceHarness(t)
	h.store.setSeed("gone", sessionstate.SessionSeed{Status: abiv1.SessionStatus_SESSION_STATUS_IDLE})
	h.store.setErr("gone", fmt.Errorf("presence tail GET: %w", sessionstate.ErrPresenceSessionGone))
	reseedBoot(t, h)
	h.presencePass()
	h.presencePass()
	for _, r := range h.a.PresenceSnapshot() {
		if r.SessionID == "gone" {
			t.Fatalf("the vanished session is still in the fold (state %q)", r.State)
		}
	}
	rows := h.sink.rowsOf("gone")
	if len(rows) == 0 || rows[len(rows)-1].State != sessionstate.PresenceStateDead {
		t.Fatalf("the vanished session must publish its one-shot dead row: %v", rows)
	}
	if got := h.store.reads("gone"); got != 1 {
		t.Fatalf("a vanished session was re-read (%d reads)", got)
	}
	if m := h.a.Metrics(); m.PresenceRederiveGone != 1 {
		t.Fatalf("PresenceRederiveGone = %d, want 1", m.PresenceRederiveGone)
	}
}

// Corner case 17: many sessions at boot — the one-page reads run with
// BOUNDED concurrency (8 walkers) and the batch bound per tick.
func TestPresenceTail_BootBacklogBoundedConcurrency(t *testing.T) {
	h := newPresenceHarness(t)
	const n = 64
	for i := 0; i < n; i++ {
		sid := fmt.Sprintf("s-%02d", i)
		h.store.setSeed(sid, sessionstate.SessionSeed{Status: abiv1.SessionStatus_SESSION_STATUS_IDLE})
		h.store.setTail(sid, sessionstate.PresenceTail{})
	}
	h.store.mu.Lock()
	h.store.readDelay = 5 * time.Millisecond
	h.store.mu.Unlock()
	reseedBoot(t, h)
	h.presencePass()
	h.store.mu.Lock()
	peak := h.store.maxInFlight
	h.store.mu.Unlock()
	if peak > 8 {
		t.Fatalf("peak concurrent tail reads = %d, want ≤ 8", peak)
	}
	if peak < 2 {
		t.Fatalf("peak concurrent tail reads = %d — the drain is not parallel", peak)
	}
	if m := h.a.Metrics(); m.PresenceBootUnknown != 0 {
		t.Fatalf("the %d-session backlog did not drain in one pass (boot_unknown=%d)", n, m.PresenceBootUnknown)
	}
}

// No tail reader wired: the boot window is still BOUNDED — the row
// degrades on the failed-read schedule instead of publishing unknown
// for the pod's lifetime.
func TestPresenceTail_NoReaderStillBounded(t *testing.T) {
	h := newPresenceHarness(t, func(cfg *sessionstate.Config) {
		cfg.Store = noTailStore{inner: cfg.Store.(*presenceTestStore)}
	})
	h.store.setSeed("s1", sessionstate.SessionSeed{Status: abiv1.SessionStatus_SESSION_STATUS_IDLE})
	reseedBoot(t, h)
	for i := 0; i < 5; i++ {
		h.presencePass()
		if i < 4 {
			if s := presenceRowNow(t, h, "s1").State; s != sessionstate.PresenceStateUnknown {
				t.Fatalf("pass %d: state %q, want unknown inside the bound", i, s)
			}
		}
		h.advance(3 * time.Minute)
	}
	if s := presenceRowNow(t, h, "s1").State; s == sessionstate.PresenceStateUnknown {
		t.Fatalf("no reader: the row is unknown past the bound")
	}
}

// noTailStore hides the PresenceTailReader arm.
type noTailStore struct{ inner *presenceTestStore }

func (s noTailStore) SessionStates(ctx context.Context) (map[string]sessionstate.SessionSeed, error) {
	return s.inner.SessionStates(ctx)
}
func (s noTailStore) MessagePresence(ctx context.Context, sid string, ids []string) (map[string]bool, error) {
	return s.inner.MessagePresence(ctx, sid, ids)
}
func (s noTailStore) PendingInputs(ctx context.Context) (map[string][]*abiv1.InputRequest, error) {
	return s.inner.PendingInputs(ctx)
}
