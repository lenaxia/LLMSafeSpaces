// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

// queued_window_suite_test.go — the QUEUED WINDOW's own behavior suite
// (tsk-insular-kitchen-masks, the harness-behavior-contract epic's
// queued-window story). The 2026-12-13 incident's root cause was the
// WINDOW itself: a prompt sent to a busy pi session queues inside the
// child (rpc-commands.md: "Message is delivered only when agent
// stops" — the user entry persists only at DELIVERY, the next turn
// boundary); #2319 pinned exactly-once at the FORWARD seam (the keyed
// admission), but the window's own behaviors were untested:
//
//   1. RENDER-DURING-GAP — the queued message is VISIBLE in the
//      platform view for the whole window (the delivery ledger row in
//      a QUEUED state: LEDGERED/ADMITTED — harness-agnostic shape, the
//      same ledger + GetDeliveryStatus op both legs serve), and stays
//      distinguishable from the delivered terminal states
//      (PROMOTED/TURN_ENDED). The pre-fix invisibility reddens this
//      pin: before #2319 the admission's settle-wait outlived its
//      budget inside the window and the row went FAILED — the
//      platform view held a dead row, not a queued truth.
//   2. BOUNDARY DELIVERY — the #2319 exactly-once contract exercised
//      THROUGH the window end-to-end (the #2319 pins stop at the
//      admit seam): the boundary crosses, exactly ONE user entry
//      lands, and the row leaves the queued vocabulary for the
//      delivered terminal state (TURN_ENDED — the consuming turn
//      ended over the landed entry).
//   3. SURVIVAL — a torn forward ack (piResponseLostError, the
//      #2319 retained-key class) and a child death mid-window (the
//      generation bump): zero loss, zero duplication, the queued
//      message still delivers exactly-once after recovery.
//   4. ORDER — three messages queued in order against the busy
//      session flush IN ORDER at the boundary (pi's documented
//      semantics: the FIFO queue delivers every queued prompt at the
//      boundary as its own user entry, in queue order — batched at
//      ONE boundary, not one turn each).
//   5. GAP DURATION — a window spanning MULTIPLE turns: each queued
//      message delivers at ITS OWN boundary (the next boundary after
//      it was queued), nothing starves, nothing lands early.

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lenaxia/llmsafespaces/cmd/workspace-agentd/sessionstate"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
)

// queuedWindowWALRows reads the session's delivery-ledger WAL (the
// platform's durable delivery witness) and returns the revisions of
// ONE (entryID, attempt) row in WAL order.
func queuedWindowWALRows(t *testing.T, fixture, entryID string, attempt int) []struct {
	State     int    `json:"state"`
	MessageID string `json:"message_id"`
	Text      string `json:"text"`
} {
	t.Helper()
	raw := readFileOrEmpty(filepath.Join(fixture, "platform", "ledger.wal"))
	var out []struct {
		State     int    `json:"state"`
		MessageID string `json:"message_id"`
		Text      string `json:"text"`
	}
	for _, line := range strings.Split(raw, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.Contains(line, "\"format\"") {
			continue
		}
		var probe struct {
			EntryID string `json:"entry_id"`
			Attempt int    `json:"attempt"`
		}
		if json.Unmarshal([]byte(line), &probe) != nil || probe.EntryID != entryID || probe.Attempt != attempt {
			continue
		}
		var rec struct {
			State     int    `json:"state"`
			MessageID string `json:"message_id"`
			Text      string `json:"text"`
		}
		require.NoError(t, json.Unmarshal([]byte(line), &rec), "the WAL row must decode: %s", line)
		out = append(out, rec)
	}
	return out
}

// queuedWindowABIPost posts one plain-JSON ABI op (Basic auth'd, the
// outbox terminus's transport shape) and decodes the response body.
func queuedWindowABIPost(t *testing.T, base, pw, op, body string) (int, []byte) {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, base+"/llmsafespaces.abi.v1.HarnessABIService/"+op, strings.NewReader(body))
	require.NoError(t, err)
	req.SetBasicAuth("opencode", pw)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	return resp.StatusCode, data
}

// queuedWindowSnapshotQueueDepth reads the platform snapshot's
// admission-internal queue depth (the ledgered ∪ admitted ∪ stalled
// count — the authority's own queued-window signal on the snapshot
// surface; the outbox's queue list remains the user-facing render, D3
// ownership). Decodes both protojson key spellings.
func queuedWindowSnapshotQueueDepth(t *testing.T, base, pw, sid string) int {
	t.Helper()
	code, data := queuedWindowABIPost(t, base, pw, "GetSnapshot", fmt.Sprintf(`{"sessionId":%q}`, sid))
	require.Equal(t, 200, code, "GetSnapshot must answer (the snapshot is a snapshot-frame surface)")
	var doc map[string]any
	require.NoError(t, json.Unmarshal(data, &doc), "snapshot body: %s", data)
	for _, key := range []string{"queueDepth", "queue_depth"} {
		if v, ok := doc[key]; ok {
			if f, ok := v.(float64); ok {
				return int(f)
			}
		}
	}
	return 0
}

// queuedWindowRequireQueuedVisible samples GetDeliveryStatus across a
// window LONGER than the collapsed admission budget and requires the
// row to stay in a QUEUED state (LEDGERED/ADMITTED) at EVERY sample —
// the render-during-gap contract: the platform view holds the queued
// truth for the whole window, never dropping it to a terminal/absent
// shape while the child still holds the prompt. Pre-#2319 the row
// FAILED once the settle-wait outlived the admission budget (the
// invisibility shape) — this is the born-red pin for it.
func queuedWindowRequireQueuedVisible(t *testing.T, base, pw, entryID string, attempt int, sampleFor time.Duration) {
	t.Helper()
	deadline := time.Now().Add(sampleFor)
	samples := 0
	for time.Now().Before(deadline) {
		code, st := piAuthLedgerStatus(t, base, pw, entryID, attempt)
		require.Equal(t, 200, code, "the queued row must stay queryable mid-window (entry %s attempt %d)", entryID, attempt)
		require.Contains(t, []string{"LEDGER_STATE_LEDGERED", "LEDGER_STATE_ADMITTED"}, st,
			"mid-window the platform view must hold the QUEUED state (sample %d, entry %s attempt %d) — got %s (a terminal/failed row mid-window is the pre-fix invisibility shape)", samples, entryID, attempt, st)
		samples++
		time.Sleep(100 * time.Millisecond)
	}
	require.Greater(t, samples, 3, "the visibility sampling must actually span the window")
}

// queuedWindowArm opens the busy-turn window with the FULL busy truth:
// the defer marker (prompts answer "queued", persist at the boundary)
// and the state override (isStreaming — the child is genuinely
// mid-turn; idle evidence mid-window would let a sweep consume the
// queued row, the exact evidence shape the incident's busy child
// contradicted).
func queuedWindowArm(t *testing.T, fixture, sid string) {
	t.Helper()
	dupDeliveryArmQueuedWindow(t, fixture, sid)
	piFakeWriteFile(filepath.Join(fixture, "state"), sid+".state.json",
		`{"sessionId":"`+sid+`","isStreaming":true,"isCompacting":false}`)
}

// queuedWindowCrossBoundary closes the queued window: the turn ENDS
// (the busy state truth drops — idle), the release marker + the probe
// command flush the queue, and the evidence sweep (Reseed — the same
// drive the #2319-era promotion pins use; this fixture's reconcile
// loop is not on a short clock) resolves the rows against the landed
// truth.
func queuedWindowCrossBoundary(t *testing.T, authority *sessionstate.Authority, fixture, sid string) {
	t.Helper()
	_ = os.Remove(filepath.Join(fixture, "state", sid+".state.json"))
	dupDeliveryCloseQueuedWindow(t, fixture, sid)
	require.NoError(t, authority.Reseed(context.Background(), sessionstate.ReseedReasonBoot))
}

// TestPiQueuedWindow_RenderDuringGap pins AC1: a message delivered
// against a BUSY pi session (the queued window open) is VISIBLE in the
// platform view for the whole window — the ledger row resolves into a
// QUEUED state and STAYS there well past the collapsed admission
// budget (the pre-fix invisibility point: the settle-wait died at the
// budget and the row went FAILED) — and at the boundary it leaves the
// queued vocabulary for the delivered terminal state. Queued states
// and delivered states are DISTINCT enum values on the same
// harness-agnostic surface (the delivery ledger + GetDeliveryStatus,
// the one surface both harness legs serve).
func TestPiQueuedWindow_RenderDuringGap(t *testing.T) {
	piAdmitterTimeoutBudget = 300 * time.Millisecond
	t.Cleanup(func() { piAdmitterTimeoutBudget = 0 })

	authority, _, fixture, _ := piAuthorityFixture(t)
	base := piAuthServe(t, authority, nil)
	sid := "qrender1"
	pw := "pi-auth-pin-pw"
	piAuthSessionFile(t, fixture, sid)
	queuedWindowArm(t, fixture, sid)
	// Project the session once (an unknown session is a typed NotFound
	// on the snapshot surface), then deliver.
	require.NoError(t, authority.Reseed(context.Background(), sessionstate.ReseedReasonBoot))

	const text = "queued render probe"
	code, state := piAuthDeliverText(t, base, pw, sid, "entry-qrender", 1, text)
	require.Equal(t, 200, code)
	require.Equal(t, "LEDGER_STATE_LEDGERED", state, "the 202-equivalent ack: the queued row exists at once")

	// The row admits into the child's queue (the queued disposition)
	// and then STAYS VISIBLE-QUEUED past the admission budget — the
	// whole-window render contract.
	require.Eventually(t, func() bool {
		_, st := piAuthLedgerStatus(t, base, pw, "entry-qrender", 1)
		return st == "LEDGER_STATE_ADMITTED"
	}, 30*time.Second, 50*time.Millisecond, "the queued admission must resolve ADMITTED (the prompt is in the child's queue)")
	queuedWindowRequireQueuedVisible(t, base, pw, "entry-qrender", 1, time.Second)
	// The WAL row carries the queued TEXT (the harness-agnostic queued
	// part shape — joined delivery parts): the platform view holds WHAT
	// is queued, not just that something is.
	rows := queuedWindowWALRows(t, fixture, "entry-qrender", 1)
	require.NotEmpty(t, rows, "the WAL must hold the delivery row")
	require.Equal(t, text, rows[len(rows)-1].Text, "the ledger row carries the queued text")
	// Mid-window the snapshot read (NO sweep in between: the busy
	// truth holds the row queued). The outbox's queue list is the
	// user-facing render (D3 ownership); this is the authority's own
	// admission-internal queued-window signal on the snapshot surface.
	require.GreaterOrEqual(t, queuedWindowSnapshotQueueDepth(t, base, pw, sid), 1,
		"the snapshot must report the queued admission mid-window")

	// THE BOUNDARY: the window closes, the prompt delivers, and the
	// row leaves the queued vocabulary for the DELIVERED terminal
	// state — distinguishable from every queued state on the same op.
	queuedWindowCrossBoundary(t, authority, fixture, sid)
	require.Eventually(t, func() bool {
		_, st := piAuthLedgerStatus(t, base, pw, "entry-qrender", 1)
		return st == "LEDGER_STATE_TURN_ENDED" || st == "LEDGER_STATE_PROMOTED"
	}, 30*time.Second, 100*time.Millisecond, "after the boundary the row must resolve delivered (TURN_ENDED/PROMOTED), got a still-queued row")

	// Exactly ONE user entry landed (the delivered truth the queued row
	// pointed at), and the child saw exactly ONE prompt.
	require.Equal(t, 1, piAuthCountPrompts(t, fixture, sid))
	texts := piAuthUserEntryTexts(t, fixture, sid)
	require.Equal(t, []string{text}, texts)
}

// TestPiQueuedWindow_BoundaryDeliveryExactlyOnce extends the #2319
// admit-seam pins to the FULL window end-to-end: queued admission →
// boundary cross → exactly ONE user entry → the row resolves delivered
// with the consuming turn ended over it. The #2319 pins stop at
// ADMITTED; this pin follows the row through the whole window and the
// boundary, and the WAL's durable timeline shows the full queued →
// delivered walk.
func TestPiQueuedWindow_BoundaryDeliveryExactlyOnce(t *testing.T) {
	piAdmitterTimeoutBudget = 300 * time.Millisecond
	t.Cleanup(func() { piAdmitterTimeoutBudget = 0 })

	authority, _, fixture, _ := piAuthorityFixture(t)
	base := piAuthServe(t, authority, nil)
	sid := "qboundary1"
	pw := "pi-auth-pin-pw"
	piAuthSessionFile(t, fixture, sid)
	queuedWindowArm(t, fixture, sid)

	const text = "boundary exactly-once probe"
	code, state := piAuthDeliverText(t, base, pw, sid, "entry-qbound", 1, text)
	require.Equal(t, 200, code)
	require.Equal(t, "LEDGER_STATE_LEDGERED", state)
	require.Eventually(t, func() bool {
		_, st := piAuthLedgerStatus(t, base, pw, "entry-qbound", 1)
		return st == "LEDGER_STATE_ADMITTED"
	}, 30*time.Second, 50*time.Millisecond)

	// THE BOUNDARY DELIVERY, end-to-end:
	queuedWindowCrossBoundary(t, authority, fixture, sid)
	require.Eventually(t, func() bool {
		_, st := piAuthLedgerStatus(t, base, pw, "entry-qbound", 1)
		return st == "LEDGER_STATE_TURN_ENDED" || st == "LEDGER_STATE_PROMOTED"
	}, 30*time.Second, 100*time.Millisecond, "the row must resolve delivered after the boundary")

	// Exactly-once THROUGH the window: one prompt at the child, one
	// user entry in the transcript.
	require.Equal(t, 1, piAuthCountPrompts(t, fixture, sid), "one send must prompt the child exactly once across the whole window")
	require.Equal(t, []string{text}, piAuthUserEntryTexts(t, fixture, sid))

	// The WAL's durable timeline for the row: the queued part (the
	// text) rode every state, and the walk reached the delivered
	// terminal state.
	rows := queuedWindowWALRows(t, fixture, "entry-qbound", 1)
	require.NotEmpty(t, rows)
	states := make([]int, 0, len(rows))
	for _, r := range rows {
		require.Equal(t, text, r.Text, "every WAL revision of the row carries the queued text")
		states = append(states, r.State)
	}
	require.Equal(t, 1, states[0], "the WAL walk starts at LEDGERED")
	require.Contains(t, states, 2, "the WAL walk passes ADMITTED (the queued state)")
	require.Contains(t, states, 4, "the WAL walk reaches TURN_ENDED (delivered — the consuming turn ended)")
	require.Less(t, states[len(states)-1], 6, "the walk must end delivered/terminal — never FAILED (6)")

	// The row has LEFT the queue: the authority's in-flight count (the
	// flip gate's signal) drained to zero.
	require.EqualValues(t, 0, authority.InFlightDeliveries(), "the queued window drained — the delivery is no longer in flight")
}

// TestPiQueuedWindow_AckTearSurvival pins the torn-forward arm of the
// survival contract: the forward's bytes reach the child but its ack
// is torn (piResponseLostError — the response-lost class at test
// scale via the delay knob + the shrunk call budget), the bridge
// KEEPS the key (#2319's retained-key contract), the ladder's
// re-drive no-ops with the synthetic handled envelope, and the queued
// message still delivers EXACTLY-ONCE after the boundary. The #2319
// mutation anchor: remove the response-lost retention and the re-drive
// re-prompts — this pin goes red with duplicate transcript entries.
func TestPiQueuedWindow_AckTearSurvival(t *testing.T) {
	piAdmitterTimeoutBudget = 300 * time.Millisecond
	t.Cleanup(func() { piAdmitterTimeoutBudget = 0 })

	fixture := t.TempDir()
	// The prompt's answer is held open PAST the shrunk call budget:
	// the forward writes, the ack tears — the response-lost window,
	// with the queued window open on top of it.
	cfg := piFakeBaseConfig(t, fixture, "PI_FAKE_DELAY_CMD=prompt", "PI_FAKE_DELAY_MS=900")
	cfg.SessionDir = filepath.Join(fixture, "persist")
	authority, _, _, _ := queuedWindowFixtureWithConfig(t, fixture, cfg)
	base := piAuthServe(t, authority, nil)
	sid := "qtear1"
	pw := "pi-auth-pin-pw"
	piAuthSessionFile(t, fixture, sid)
	queuedWindowArm(t, fixture, sid)

	const text = "ack tear survival probe"
	code, state := piAuthDeliverText(t, base, pw, sid, "entry-qtear", 1, text)
	require.Equal(t, 200, code, "the Deliver is accepted (the admission runs; its forward's ack is what tears)")
	require.Equal(t, "LEDGER_STATE_LEDGERED", state)
	require.Eventually(t, func() bool {
		_, st := piAuthLedgerStatus(t, base, pw, "entry-qtear", 1)
		return st == "LEDGER_STATE_FAILED" || st == "LEDGER_STATE_ADMITTED"
	}, 30*time.Second, 50*time.Millisecond, "the torn-ack attempt must resolve terminal (FAILED re-armable, or ADMITTED via the ladder's retained-key no-op) — the prompt is already queued in the child")

	// Mid-window the re-drive (the terminus's re-arm shape): the
	// retained key no-ops at the bridge — no second prompt.
	code, state = piAuthDeliverText(t, base, pw, sid, "entry-qtear", 2, text)
	require.Equal(t, 200, code)
	require.Equal(t, "LEDGER_STATE_LEDGERED", state)
	require.Eventually(t, func() bool {
		_, st := piAuthLedgerStatus(t, base, pw, "entry-qtear", 2)
		return st == "LEDGER_STATE_ADMITTED"
	}, 30*time.Second, 50*time.Millisecond, "the re-drive must resolve ADMITTED via the retained-key no-op")

	// THE BOUNDARY: exactly ONE prompt was ever forwarded, exactly ONE
	// entry lands — zero loss, zero duplication across the tear.
	queuedWindowCrossBoundary(t, authority, fixture, sid)
	require.Equal(t, 1, piAuthCountPrompts(t, fixture, sid),
		"the retained key must bound the child to ONE prompt across the tear + re-drive")
	require.Equal(t, []string{text}, piAuthUserEntryTexts(t, fixture, sid),
		"the queued message must land exactly once after the torn ack")
	require.Eventually(t, func() bool {
		_, st := piAuthLedgerStatus(t, base, pw, "entry-qtear", 2)
		return st == "LEDGER_STATE_TURN_ENDED" || st == "LEDGER_STATE_PROMOTED"
	}, 30*time.Second, 100*time.Millisecond, "the re-drive's row must resolve delivered")
}

// TestPiQueuedWindow_ChildRestartSurvival pins the generation-bump arm
// of the survival contract: the child DIES mid-window holding the
// queued prompt (pi's queue is in-memory — the copy dies with it), the
// respawn is a NEW generation, the generation-scoped ledger RESETS,
// and the re-drive re-prompts into the new generation — the message
// still lands exactly-once after recovery (no loss, no duplication,
// no stale-key swallow). Mutation anchor: remove the generation
// scoping (pi_bridge_dedupe.go's dedupeLedgerFor) and the re-drive
// no-ops into the fresh child — this pin goes red with a ZERO-entry
// transcript (the LOST-message anti-pattern).
func TestPiQueuedWindow_ChildRestartSurvival(t *testing.T) {
	piAdmitterTimeoutBudget = 300 * time.Millisecond
	t.Cleanup(func() { piAdmitterTimeoutBudget = 0 })

	authority, _, fixture, _ := piAuthorityFixture(t)
	base := piAuthServe(t, authority, nil)
	sid := "qrestart1"
	pw := "pi-auth-pin-pw"
	piAuthSessionFile(t, fixture, sid)
	queuedWindowArm(t, fixture, sid)
	// The scripted one-shot death: the first prompt is answered
	// "queued" and then the child dies holding it.
	piFakeWriteFile(filepath.Join(fixture, "script"), sid+".suicide-once", "1")

	const text = "restart survival probe"
	code, state := piAuthDeliverText(t, base, pw, sid, "entry-qrestart", 1, text)
	require.Equal(t, 200, code)
	require.Equal(t, "LEDGER_STATE_LEDGERED", state)
	// The prompt was queued and the child died with it: attempt 1's
	// row resolves terminal (the ladder's re-armable FAILED, or — if
	// the queued disposition raced the death — ADMITTED against a dead
	// child; either way the copy is GONE and the re-drive must land
	// the text).
	require.Eventually(t, func() bool {
		_, st := piAuthLedgerStatus(t, base, pw, "entry-qrestart", 1)
		return st == "LEDGER_STATE_FAILED" || st == "LEDGER_STATE_ADMITTED" || st == "LEDGER_STATE_STALLED"
	}, 30*time.Second, 50*time.Millisecond)

	// Wait for the respawn's boot (a NEW generation) before the
	// re-drive — the honest window the #2319 restart pin also rides.
	require.Eventually(t, func() bool {
		return countFileLines(filepath.Join(fixture, "boot", sid+".boot")) >= 2
	}, 30*time.Second, 100*time.Millisecond, "the respawn must boot after the mid-window death")

	// THE RE-DRIVE across the generation bump: the ledger RESET, the
	// forward goes through, the message re-queues in the new child.
	code, state = piAuthDeliverText(t, base, pw, sid, "entry-qrestart", 2, text)
	require.Equal(t, 200, code)
	require.Equal(t, "LEDGER_STATE_LEDGERED", state)
	require.Eventually(t, func() bool {
		_, st := piAuthLedgerStatus(t, base, pw, "entry-qrestart", 2)
		return st == "LEDGER_STATE_ADMITTED"
	}, 30*time.Second, 50*time.Millisecond, "the post-respawn re-drive must re-prompt (the stale key never swallows a re-drive)")

	// THE BOUNDARY: the text lands EXACTLY ONCE — zero loss (the dead
	// generation's copy is replaced by the re-drive's), zero
	// duplication.
	queuedWindowCrossBoundary(t, authority, fixture, sid)
	require.Equal(t, []string{text}, piAuthUserEntryTexts(t, fixture, sid),
		"exactly one user entry for the re-driven message — the restart lost nothing and duplicated nothing")
	require.Equal(t, 2, piAuthCountPrompts(t, fixture, sid),
		"one prompt per generation (the dead generation's + the re-drive's) — never two in one live generation")
	require.Eventually(t, func() bool {
		_, st := piAuthLedgerStatus(t, base, pw, "entry-qrestart", 2)
		return st == "LEDGER_STATE_TURN_ENDED" || st == "LEDGER_STATE_PROMOTED"
	}, 30*time.Second, 100*time.Millisecond, "the re-drive's row must resolve delivered")
}

// TestPiQueuedWindow_OrderPreservation pins AC4: THREE messages queued
// in order against the busy session deliver IN ORDER at the boundary.
// pi's documented semantics (rpc-commands.md: "Message is delivered
// only when agent stops"): the FIFO queue holds every queued prompt
// and delivers them all at the turn boundary, each as its OWN user
// entry, in queue order — batched at ONE boundary, not one turn each.
func TestPiQueuedWindow_OrderPreservation(t *testing.T) {
	piAdmitterTimeoutBudget = 300 * time.Millisecond
	t.Cleanup(func() { piAdmitterTimeoutBudget = 0 })

	authority, _, fixture, _ := piAuthorityFixture(t)
	base := piAuthServe(t, authority, nil)
	sid := "qorder1"
	pw := "pi-auth-pin-pw"
	piAuthSessionFile(t, fixture, sid)
	queuedWindowArm(t, fixture, sid)

	texts := []string{"queued first", "queued second", "queued third"}
	entries := []string{"entry-qorder-1", "entry-qorder-2", "entry-qorder-3"}
	for i, text := range texts {
		code, state := piAuthDeliverText(t, base, pw, sid, entries[i], 1, text)
		require.Equal(t, 200, code)
		require.Equal(t, "LEDGER_STATE_LEDGERED", state, "queued %q must ledger", text)
	}
	// All three admit into the child's FIFO queue (in order — the
	// deliveries are sequential here).
	for i := range texts {
		require.Eventually(t, func() bool {
			_, st := piAuthLedgerStatus(t, base, pw, entries[i], 1)
			return st == "LEDGER_STATE_ADMITTED"
		}, 30*time.Second, 50*time.Millisecond, "queued %q must admit", texts[i])
	}

	// THE BOUNDARY: all three flush, IN ORDER, each its own entry.
	queuedWindowCrossBoundary(t, authority, fixture, sid)
	require.Equal(t, texts, piAuthUserEntryTexts(t, fixture, sid),
		"the boundary must deliver the queued messages in queue order (pi's FIFO boundary semantics)")
	require.Equal(t, 3, piAuthCountPrompts(t, fixture, sid), "one prompt per queued message")

	// Every row resolves delivered; none starved, none failed.
	for i := range texts {
		require.Eventually(t, func() bool {
			_, st := piAuthLedgerStatus(t, base, pw, entries[i], 1)
			return st == "LEDGER_STATE_TURN_ENDED" || st == "LEDGER_STATE_PROMOTED"
		}, 30*time.Second, 100*time.Millisecond, "queued %q's row must resolve delivered", texts[i])
	}
	require.EqualValues(t, 0, authority.InFlightDeliveries(), "the whole batch drained")
}

// TestPiQueuedWindow_MultiTurnAccumulation pins AC5: the queued window
// spans MULTIPLE turns — each queued message delivers at ITS OWN
// boundary (the next boundary after it was queued), messages queued
// LATER never jump ahead of earlier ones, and nothing starves across
// the long window.
func TestPiQueuedWindow_MultiTurnAccumulation(t *testing.T) {
	piAdmitterTimeoutBudget = 300 * time.Millisecond
	t.Cleanup(func() { piAdmitterTimeoutBudget = 0 })

	authority, _, fixture, _ := piAuthorityFixture(t)
	base := piAuthServe(t, authority, nil)
	sid := "qaccum1"
	pw := "pi-auth-pin-pw"
	piAuthSessionFile(t, fixture, sid)

	landed := func() []string { return piAuthUserEntryTexts(t, fixture, sid) }
	require.Empty(t, landed(), "the transcript starts empty")

	// TURN 1's window: m1 queues, then boundary 1 delivers m1 (and
	// only m1 — later messages cannot exist yet).
	queuedWindowArm(t, fixture, sid)
	code, state := piAuthDeliverText(t, base, pw, sid, "entry-qaccum-1", 1, "accum m1")
	require.Equal(t, 200, code)
	require.Equal(t, "LEDGER_STATE_LEDGERED", state)
	require.Eventually(t, func() bool {
		_, st := piAuthLedgerStatus(t, base, pw, "entry-qaccum-1", 1)
		return st == "LEDGER_STATE_ADMITTED"
	}, 30*time.Second, 50*time.Millisecond)
	queuedWindowCrossBoundary(t, authority, fixture, sid)
	require.Equal(t, []string{"accum m1"}, landed(), "boundary 1 must deliver exactly m1")
	require.Eventually(t, func() bool {
		_, st := piAuthLedgerStatus(t, base, pw, "entry-qaccum-1", 1)
		return st == "LEDGER_STATE_TURN_ENDED" || st == "LEDGER_STATE_PROMOTED"
	}, 30*time.Second, 100*time.Millisecond, "m1's row must resolve delivered at boundary 1")

	// TURN 2's window: m2 queues against the NEW busy turn, boundary 2
	// delivers m2 after m1 — each message at ITS boundary.
	queuedWindowArm(t, fixture, sid)
	code, state = piAuthDeliverText(t, base, pw, sid, "entry-qaccum-2", 1, "accum m2")
	require.Equal(t, 200, code)
	require.Equal(t, "LEDGER_STATE_LEDGERED", state)
	require.Eventually(t, func() bool {
		_, st := piAuthLedgerStatus(t, base, pw, "entry-qaccum-2", 1)
		return st == "LEDGER_STATE_ADMITTED"
	}, 30*time.Second, 50*time.Millisecond)
	queuedWindowCrossBoundary(t, authority, fixture, sid)
	require.Equal(t, []string{"accum m1", "accum m2"}, landed(),
		"boundary 2 must deliver m2 behind m1 — the accumulated window preserves the cross-turn order")
	require.Eventually(t, func() bool {
		_, st := piAuthLedgerStatus(t, base, pw, "entry-qaccum-2", 1)
		return st == "LEDGER_STATE_TURN_ENDED" || st == "LEDGER_STATE_PROMOTED"
	}, 30*time.Second, 100*time.Millisecond, "m2's row must resolve delivered at boundary 2")

	// TURN 3's window: TWO messages accumulate against one busy turn;
	// boundary 3 flushes the batch in queue order (the documented
	// semantics: one entry per queued prompt, in order, at the stop).
	queuedWindowArm(t, fixture, sid)
	for i, text := range []string{"accum m3", "accum m4"} {
		entry := "entry-qaccum-" + string(rune('3'+i))
		code, state = piAuthDeliverText(t, base, pw, sid, entry, 1, text)
		require.Equal(t, 200, code)
		require.Equal(t, "LEDGER_STATE_LEDGERED", state)
		// Both must be IN the child's queue before the boundary closes:
		// a prompt forwarded after the release marker is consumed would
		// queue against the NEXT window (the honest edge semantics —
		// the documented boundary delivers what the queue held AT the
		// stop), so the deterministic timeline waits for the admission.
		require.Eventually(t, func() bool {
			_, st := piAuthLedgerStatus(t, base, pw, entry, 1)
			return st == "LEDGER_STATE_ADMITTED"
		}, 30*time.Second, 50*time.Millisecond, "%q must admit before the boundary", text)
	}
	queuedWindowCrossBoundary(t, authority, fixture, sid)
	require.Equal(t, []string{"accum m1", "accum m2", "accum m3", "accum m4"}, landed(),
		"nothing starves across the multi-turn window; the final batch delivers in queue order")
	for _, entry := range []string{"entry-qaccum-3", "entry-qaccum-4"} {
		require.Eventually(t, func() bool {
			_, st := piAuthLedgerStatus(t, base, pw, entry, 1)
			return st == "LEDGER_STATE_TURN_ENDED" || st == "LEDGER_STATE_PROMOTED"
		}, 30*time.Second, 100*time.Millisecond, "%s must resolve delivered at boundary 3", entry)
	}
	require.EqualValues(t, 0, authority.InFlightDeliveries(), "the long window drained completely")
}

// queuedWindowFixtureWithConfig is the piAuthorityFixture wiring over
// a CALLER's fixture dir + spawn config (the ack-tear pin's delay
// knobs ride the child's spawn env, which piFakeBaseConfig composes):
// the same production wiring path (wirePiSidecarAuthority), the same
// bridge capture, the same platform-dir env.
func queuedWindowFixtureWithConfig(t *testing.T, fixture string, cfg piSpawnConfig) (*sessionstate.Authority, *piAuthoritySeam, string, *piBridgeCapture) {
	t.Helper()
	withTestLogger(t)

	agg := newPiStateAggregator()
	sup := &piSupervisor{
		log:       zap.NewNop(),
		policy:    newProcessPerSessionPolicy(cfg, zap.NewNop(), agg),
		agg:       agg,
		cfg:       cfg,
		pollEvery: time.Hour,
	}
	b := newPiBridge(sup, "pi-auth-pin-pw")
	bridgeCap := piAuthCaptureBridge(b.handler())
	srv := httptest.NewServer(bridgeCap)
	t.Cleanup(srv.Close)

	// The any-id script: the fake emits start+settle for every
	// non-queued prompt (the settle-gated admission needs it).
	piFakeWriteFile(filepath.Join(fixture, "script"), "_default.script",
		`{"type":"agent_start"}`+"\n"+
			`{"type":"agent_settled"}`+"\n")

	t.Setenv("AGENTD_HARNESS", "pi")
	old := agentAddrAtomic.Load().(string)
	agentAddrAtomic.Store(srv.URL)
	t.Cleanup(func() { agentAddrAtomic.Store(old) })

	// The durable authority state (cursor + ledger) under the shared
	// fixture dir.
	t.Setenv("LLMSAFESPACES_PLATFORM_DIR", filepath.Join(fixture, "platform"))

	poller := newHarnessStatusPoller("127.0.0.1:1", time.Hour) // no live control socket: the busy map reads empty
	pumpCtx, pumpCancel := context.WithCancel(context.Background())
	var pumpWg sync.WaitGroup
	t.Cleanup(func() {
		pumpCancel()
		pumpWg.Wait()
	})
	wireDeps := serverDeps{}
	authority, seam := wirePiSidecarAuthority(pumpCtx, &pumpWg, &wireDeps, "pi-auth-pin-pw", "pin-control-pw", poller)
	require.NotNil(t, authority, "the pi authority must construct (the production wiring)")
	require.NotNil(t, seam, "the wiring returns the seam it built over")
	t.Cleanup(func() { _ = authority.Close() })
	return authority, seam, fixture, bridgeCap
}
