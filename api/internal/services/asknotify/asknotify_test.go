// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package asknotify

import (
	"context"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/go-redis/redis/v8"
)

func newTestService(t *testing.T) (*Service, *miniredis.Miniredis) {
	t.Helper()
	mr, err := miniredis.Run()
	if err != nil {
		t.Fatalf("miniredis: %v", err)
	}
	t.Cleanup(mr.Close)
	return New(redis.NewClient(&redis.Options{Addr: mr.Addr()})), mr
}

func askRecord(id string) Record {
	return Record{
		ID:        id,
		SessionID: "ses_a",
		Kind:      KindQuestion,
		Status:    StatusPending,
		Summary:   "Deploy now?",
		CreatedAt: time.Now().UTC().Truncate(time.Millisecond),
	}
}

// Pin (d), the duplicate-emission dedup: the same ask ID minting twice
// produces exactly ONE notification record.
func TestMint_DedupSameAskID(t *testing.T) {
	svc, _ := newTestService(t)
	ctx := context.Background()

	created, err := svc.Mint(ctx, "ws1", askRecord("que_1"))
	if err != nil || !created {
		t.Fatalf("first mint: created=%v err=%v", created, err)
	}
	created, err = svc.Mint(ctx, "ws1", askRecord("que_1"))
	if err != nil {
		t.Fatalf("second mint: %v", err)
	}
	if created {
		t.Fatalf("duplicate mint created a second record — dedup pin broken")
	}
	got, err := svc.List(ctx, "ws1")
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(got) != 1 || got[0].ID != "que_1" {
		t.Fatalf("want exactly one que_1 record, got %+v", got)
	}
}

// Pin (b), the resolved-never-re-notified leg: a resolved record blocks
// re-mint — the outbox cannot resurrect a cleared record.
func TestMint_DedupHoldsPastResolution(t *testing.T) {
	svc, _ := newTestService(t)
	ctx := context.Background()

	if _, err := svc.Mint(ctx, "ws1", askRecord("que_1")); err != nil {
		t.Fatalf("mint: %v", err)
	}
	if _, err := svc.Resolve(ctx, "ws1", "que_1"); err != nil {
		t.Fatalf("resolve: %v", err)
	}
	created, err := svc.Mint(ctx, "ws1", askRecord("que_1"))
	if err != nil {
		t.Fatalf("re-mint: %v", err)
	}
	if created {
		t.Fatalf("mint after resolve created a record — resolved asks must never re-notify")
	}
	got, _ := svc.List(ctx, "ws1")
	if len(got) != 1 || got[0].Status != StatusResolved {
		t.Fatalf("want one resolved record, got %+v", got)
	}
}

func TestResolve_TerminalizesPending(t *testing.T) {
	svc, _ := newTestService(t)
	ctx := context.Background()

	_, _ = svc.Mint(ctx, "ws1", askRecord("que_1"))
	cleared, err := svc.Resolve(ctx, "ws1", "que_1")
	if err != nil || !cleared {
		t.Fatalf("resolve: cleared=%v err=%v", cleared, err)
	}
	again, err := svc.Resolve(ctx, "ws1", "que_1")
	if err != nil {
		t.Fatalf("second resolve: %v", err)
	}
	if again {
		t.Fatalf("second resolve transitioned a terminal record")
	}
	missing, err := svc.Resolve(ctx, "ws1", "que_absent")
	if err != nil || missing {
		t.Fatalf("resolve absent: %v %v", missing, err)
	}
}

func TestAck_ClearsWhenAllChannelsAcked(t *testing.T) {
	svc, _ := newTestService(t)
	ctx := context.Background()

	_, _ = svc.Mint(ctx, "ws1", askRecord("que_1"))
	done, err := svc.Ack(ctx, "ws1", "que_1", ChannelBrowser)
	if err != nil {
		t.Fatalf("ack: %v", err)
	}
	if !done {
		t.Fatalf("browser ack (the only channel) must complete the record")
	}
	got, _ := svc.List(ctx, "ws1")
	if got[0].Status != StatusAcked {
		t.Fatalf("status: want acked, got %s", got[0].Status)
	}
	if got[0].Channels[ChannelBrowser] == nil || !got[0].Channels[ChannelBrowser].Acked {
		t.Fatalf("browser channel ack state lost: %+v", got[0].Channels)
	}
}

func TestAck_WaitsForEveryChannel(t *testing.T) {
	svc, _ := newTestService(t)
	ctx := context.Background()

	rec := askRecord("que_1")
	rec.Channels = map[string]*ChannelState{
		ChannelBrowser: {},
		ChannelWebhook: {},
	}
	_, _ = svc.Mint(ctx, "ws1", rec)
	done, err := svc.Ack(ctx, "ws1", "que_1", ChannelBrowser)
	if err != nil {
		t.Fatalf("ack browser: %v", err)
	}
	if done {
		t.Fatalf("record completed with an un-acked webhook channel")
	}
	done, err = svc.Ack(ctx, "ws1", "que_1", ChannelWebhook)
	if err != nil || !done {
		t.Fatalf("ack webhook: done=%v err=%v", done, err)
	}
}

func TestAck_NoOpOnTerminal(t *testing.T) {
	svc, _ := newTestService(t)
	ctx := context.Background()

	_, _ = svc.Mint(ctx, "ws1", askRecord("que_1"))
	_, _ = svc.Resolve(ctx, "ws1", "que_1")
	done, err := svc.Ack(ctx, "ws1", "que_1", ChannelBrowser)
	if err != nil {
		t.Fatalf("ack on resolved: %v", err)
	}
	if done {
		t.Fatalf("ack completed a resolved record — terminal immutability broken")
	}
	got, _ := svc.List(ctx, "ws1")
	if got[0].Status != StatusResolved {
		t.Fatalf("status changed by a late ack: %s", got[0].Status)
	}
}

// Pin (a), the retry leg: a failed delivery attempt books an observable
// ledger (attempt count + error + backoff), and a later success flips
// delivered — at-least-once with attempt tracking.
func TestBook_AttemptLedger(t *testing.T) {
	svc, _ := newTestService(t)
	ctx := context.Background()

	_, _ = svc.Mint(ctx, "ws1", askRecord("que_1"))
	now := time.Now().UTC().Truncate(time.Millisecond)
	if err := svc.Book(ctx, "ws1", "que_1", ChannelWebhook, AttemptResult{
		Attempts:      1,
		LastAttemptAt: now,
		LastError:     "connection refused",
		NextAttemptAt: now.Add(NextBackoff(1)),
	}); err != nil {
		t.Fatalf("book failure: %v", err)
	}
	got, _ := svc.List(ctx, "ws1")
	ch := got[0].Channels[ChannelWebhook]
	if ch == nil || ch.Attempts != 1 || ch.LastError != "connection refused" {
		t.Fatalf("failure ledger not observable: %+v", ch)
	}
	if ch.Delivered {
		t.Fatalf("failed attempt must not mark delivered")
	}
	if err := svc.Book(ctx, "ws1", "que_1", ChannelWebhook, AttemptResult{
		Attempts:    2,
		Delivered:   true,
		DeliveredAt: now,
		Acked:       true,
	}); err != nil {
		t.Fatalf("book success: %v", err)
	}
	got, _ = svc.List(ctx, "ws1")
	ch = got[0].Channels[ChannelWebhook]
	if !ch.Delivered || !ch.Acked || ch.Attempts != 2 {
		t.Fatalf("success not booked: %+v", ch)
	}
}

func TestBook_SeedsChannelLazily(t *testing.T) {
	svc, _ := newTestService(t)
	ctx := context.Background()

	_, _ = svc.Mint(ctx, "ws1", askRecord("que_1"))
	if err := svc.Book(ctx, "ws1", "que_1", ChannelWebhook, AttemptResult{Attempts: 1}); err != nil {
		t.Fatalf("book: %v", err)
	}
	got, _ := svc.List(ctx, "ws1")
	if got[0].Channels[ChannelWebhook] == nil {
		t.Fatalf("lazily seeded channel missing")
	}
}

func TestBook_NoOpOnResolved(t *testing.T) {
	svc, _ := newTestService(t)
	ctx := context.Background()

	_, _ = svc.Mint(ctx, "ws1", askRecord("que_1"))
	_, _ = svc.Resolve(ctx, "ws1", "que_1")
	if err := svc.Book(ctx, "ws1", "que_1", ChannelWebhook, AttemptResult{Attempts: 1}); err != nil {
		t.Fatalf("book on resolved: %v", err)
	}
	got, _ := svc.List(ctx, "ws1")
	if got[0].Channels[ChannelWebhook] != nil {
		t.Fatalf("late delivery result resurrected a resolved record")
	}
}

// The cjson round-trip precision pin: recordedNs (UnixNano, past 2^53)
// survives the mutation scripts byte-exact because it is stored as a
// JSON string.
func TestRecord_CreatedNsSurvivesRoundTrip(t *testing.T) {
	svc, _ := newTestService(t)
	ctx := context.Background()

	rec := askRecord("que_1")
	want := rec.CreatedAt.UnixNano()
	_, _ = svc.Mint(ctx, "ws1", rec)
	_ = svc.Book(ctx, "ws1", "que_1", ChannelWebhook, AttemptResult{Attempts: 1})
	_, _ = svc.Ack(ctx, "ws1", "que_1", ChannelBrowser)
	got, _ := svc.List(ctx, "ws1")
	if got[0].CreatedNs != want {
		t.Fatalf("recordedNs drifted through the scripts: want %d got %d", want, got[0].CreatedNs)
	}
}

// Pin (c), the loud-expiry leg: an undeliverable notification past TTL
// expires LOUDLY (the classification the escalation surfaces ride).
func TestExpireDue_LoudWhenNeverAcked(t *testing.T) {
	svc, _ := newTestService(t)
	ctx := context.Background()

	rec := askRecord("que_1")
	old := time.Now().UTC().Add(-TTL - time.Minute)
	rec.CreatedAt = old
	_, _ = svc.Mint(ctx, "ws1", rec)
	expired, err := svc.ExpireDue(ctx, "ws1", time.Now().UTC())
	if err != nil {
		t.Fatalf("expire: %v", err)
	}
	if len(expired) != 1 || !expired[0].Loud {
		t.Fatalf("undelivered record must expire loudly: %+v", expired)
	}
	got, _ := svc.List(ctx, "ws1")
	if got[0].Status != StatusExpired || !got[0].Loud {
		t.Fatalf("status: want expired+loud, got %+v", got[0])
	}
}

func TestExpireDue_LoudWhenChannelFailed(t *testing.T) {
	svc, _ := newTestService(t)
	ctx := context.Background()

	rec := askRecord("que_1")
	rec.CreatedAt = time.Now().UTC().Add(-TTL - time.Minute)
	_, _ = svc.Mint(ctx, "ws1", rec)
	// The webhook leg was attempted and never got through, and a tab
	// confirmed the browser leg — still loud: the notification never
	// reached the channel the owner configured.
	_ = svc.Book(ctx, "ws1", "que_1", ChannelWebhook, AttemptResult{Attempts: 3, LastError: "500"})
	_, _ = svc.Ack(ctx, "ws1", "que_1", ChannelBrowser)
	expired, _ := svc.ExpireDue(ctx, "ws1", time.Now().UTC())
	if len(expired) != 1 || !expired[0].Loud {
		t.Fatalf("failed-channel record must expire loudly: %+v", expired)
	}
	got, _ := svc.List(ctx, "ws1")
	if !got[0].Loud || !got[0].Escalated {
		t.Fatalf("loud/escalated flags not persisted: %+v", got[0])
	}
}

func TestExpireDue_QuietWhenAllDeliveredAndAcked(t *testing.T) {
	svc, _ := newTestService(t)
	ctx := context.Background()

	rec := askRecord("que_1")
	rec.CreatedAt = time.Now().UTC().Add(-TTL - time.Minute)
	_, _ = svc.Mint(ctx, "ws1", rec)
	// Every channel delivered, the browser leg acked, one channel
	// delivered without a confirmation — the human was demonstrably
	// reached; aging out is quiet (the inbox convention).
	_ = svc.Book(ctx, "ws1", "que_1", ChannelWebhook, AttemptResult{Attempts: 1, Delivered: true})
	_, _ = svc.Ack(ctx, "ws1", "que_1", ChannelBrowser)
	expired, _ := svc.ExpireDue(ctx, "ws1", time.Now().UTC())
	if len(expired) != 1 || expired[0].Loud {
		t.Fatalf("delivered+acked record ages out quietly: %+v", expired)
	}
	got, _ := svc.List(ctx, "ws1")
	if got[0].Loud {
		t.Fatalf("quiet expiry marked loud: %+v", got[0])
	}
}

func TestExpireDue_OnlyOnce(t *testing.T) {
	svc, _ := newTestService(t)
	ctx := context.Background()

	rec := askRecord("que_1")
	rec.CreatedAt = time.Now().UTC().Add(-TTL - time.Minute)
	_, _ = svc.Mint(ctx, "ws1", rec)
	if _, err := svc.ExpireDue(ctx, "ws1", time.Now().UTC()); err != nil {
		t.Fatalf("first expire: %v", err)
	}
	second, err := svc.ExpireDue(ctx, "ws1", time.Now().UTC())
	if err != nil {
		t.Fatalf("second expire: %v", err)
	}
	if len(second) != 0 {
		t.Fatalf("second expiry pass re-escalated: %+v", second)
	}
}

func TestExpireDue_SkipsFreshRecords(t *testing.T) {
	svc, _ := newTestService(t)
	ctx := context.Background()

	_, _ = svc.Mint(ctx, "ws1", askRecord("que_1"))
	expired, err := svc.ExpireDue(ctx, "ws1", time.Now().UTC())
	if err != nil {
		t.Fatalf("expire: %v", err)
	}
	if len(expired) != 0 {
		t.Fatalf("fresh record expired: %+v", expired)
	}
}

func TestNextBackoff(t *testing.T) {
	cases := []struct {
		attempts int
		want     time.Duration
	}{
		{1, BackoffBase},
		{2, 2 * BackoffBase},
		{3, 4 * BackoffBase},
		{5, BackoffCap},
		{50, BackoffCap},
		{0, BackoffBase},
	}
	for _, c := range cases {
		if got := NextBackoff(c.attempts); got != c.want {
			t.Fatalf("NextBackoff(%d): want %v got %v", c.attempts, c.want, got)
		}
	}
}

func TestWorkspaces_ScanSkipsDigestStateKeys(t *testing.T) {
	svc, _ := newTestService(t)
	ctx := context.Background()

	_, _ = svc.Mint(ctx, "ws1", askRecord("que_1"))
	_ = svc.MarkDigestSent(ctx, "ws1", "shape-1")
	ws, err := svc.Workspaces(ctx)
	if err != nil {
		t.Fatalf("workspaces: %v", err)
	}
	if len(ws) != 1 || ws[0] != "ws1" {
		t.Fatalf("digest state key leaked into the store scan: %v", ws)
	}
}

func TestDigestChanged_StateChangeDedup(t *testing.T) {
	svc, _ := newTestService(t)
	ctx := context.Background()

	changed, err := svc.DigestChanged(ctx, "ws1", "shape-1")
	if err != nil || !changed {
		t.Fatalf("never-sent digest must report changed: %v %v", changed, err)
	}
	if err := svc.MarkDigestSent(ctx, "ws1", "shape-1"); err != nil {
		t.Fatalf("mark: %v", err)
	}
	changed, err = svc.DigestChanged(ctx, "ws1", "shape-1")
	if err != nil || changed {
		t.Fatalf("same shape must be a no-op (never per snapshot): %v %v", changed, err)
	}
	changed, err = svc.DigestChanged(ctx, "ws1", "shape-2")
	if err != nil || !changed {
		t.Fatalf("changed shape must fire: %v %v", changed, err)
	}
}

func TestStatsFor(t *testing.T) {
	svc, _ := newTestService(t)
	ctx := context.Background()

	_, _ = svc.Mint(ctx, "ws1", askRecord("que_1"))
	acked := askRecord("que_2")
	_, _ = svc.Mint(ctx, "ws1", acked)
	_, _ = svc.Ack(ctx, "ws1", "que_2", ChannelBrowser)
	st, err := svc.StatsFor(ctx, "ws1")
	if err != nil {
		t.Fatalf("stats: %v", err)
	}
	if st.Pending != 1 || st.Acked != 1 || st.Expired != 0 {
		t.Fatalf("stats: %+v", st)
	}
}

func TestSeparateWorkspacesDoNotLeak(t *testing.T) {
	svc, _ := newTestService(t)
	ctx := context.Background()

	_, _ = svc.Mint(ctx, "ws1", askRecord("que_1"))
	_, _ = svc.Mint(ctx, "ws2", askRecord("que_1"))
	a, _ := svc.List(ctx, "ws1")
	b, _ := svc.List(ctx, "ws2")
	if len(a) != 1 || len(b) != 1 {
		t.Fatalf("workspace leak: %d %d", len(a), len(b))
	}
	if _, err := svc.Resolve(ctx, "ws1", "que_1"); err != nil {
		t.Fatalf("resolve ws1: %v", err)
	}
	b2, _ := svc.List(ctx, "ws2")
	if b2[0].Status != StatusPending {
		t.Fatalf("ws1 resolve leaked into ws2: %s", b2[0].Status)
	}
}
