// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

// user_message_dup_delivery_test.go — the 2026-12-13 duplicate-delivery
// incident's born-red pins (tsk-sober-roast-tints): ONE user send to a
// BUSY pi session must produce exactly ONE user message in the
// transcript, no matter how many times the retry machinery re-drives
// it.
//
// The incident (live, workspace b7e9c337, session
// c960d98bfa264757a26323b851310f3b, 2026-12-13 06:57–07:09): the
// owner sent "All work should be done in separate work trees." ONCE;
// the transcript gained SIX distinct-id user entries for it (and a
// second message duplicated twice). The chain:
//
//   - pi accepts a prompt mid-turn with the "queued" disposition and
//     persists its user entry only at DELIVERY — the next turn
//     boundary ("Message is delivered only when agent stops",
//     rpc-commands.md). While the target's turn runs, the message is
//     queued-but-unpersisted: genuinely absent from every transcript
//     read.
//   - The admitter's Send then blocks on the settle-wait, which
//     outlives the admission budget and fails — the ack is lost
//     while the prompt is already in the child's stdin.
//   - Every retry layer re-drives: the ledger ladder (5 attempts,
//     200ms..1.6s backoff) and the outbox terminus re-arm (attempt+1
//     rows, the same shape piAuthDeliver drives here). The oracle
//     that gates each re-drive reads the TRANSCRIPT — which lags the
//     prompt by a whole turn — so it cannot see the queued message,
//     and every re-drive WRITES ANOTHER PROMPT into the child.
//   - The child's readLoop processes the accumulated backlog around
//     the turn boundary and pi delivers EVERY copy as its own turn:
//     the six distinct-id entries, one divergent turn each.
//
// The fix under test (three seams, one contract):
//
//   1. piAdmitter.Admit threads the delivery key (harnessMessageID —
//      stable across every attempt of the entry's ladders) into
//      SendOpts.DedupKey — the #2257 boundary seam the bridge's
//      session-message admission consults. A re-drive's repeat of an
//      already-forwarded key no-ops at the BRIDGE with the synthetic
//      "handled" envelope. Exactly one prompt ever reaches the child.
//      (tsk-level-seasoning-seizes: that answer no longer ADMITS the
//      row. The row stays held until pi persists the user entry, so a
//      queued copy that pi loses is re-driven, never acked.)
//   2. The bridge RETAINS the key when a forward's bytes were
//      written but its response never came back (piResponseLostError
//      — the ctx deadline after the write): the child already holds
//      the command; un-admitting there re-opened the duplicate class
//      the #2257 comment had already declared closed.
//   3. The bridge's key retention is GENERATION-SCOPED: pi's prompt
//      queue is in-memory, so a queued prompt dies with its child —
//      a respawn (crash, idle reap, release) bumps the generation,
//      resets the session's ledger, and a re-drive legitimately
//      re-prompts. At-least-once delivery survives; only the
//      duplication dies.
//
// Mutation anchors: remove the admitter's DedupKey thread and the
// instance pin goes red (the re-drive re-prompts — the sibling
// entries appear, the pre-fix shape); remove the response-lost
// retention and the response-lost pin goes red; remove the
// generation scoping and the mid-delivery-restart case goes red (the
// re-drive no-ops into a fresh child and the message is silently
// lost — the LOST-message anti-pattern).

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"go.uber.org/zap"

	"github.com/lenaxia/llmsafespaces/cmd/workspace-agentd/sessionstate"
)

// piAuthDeliverText POSTs one Deliver envelope the way the outbox
// terminus does, with the caller's text (the shared piAuthDeliver
// hardcodes "Hi" — the class pin needs per-message bodies).
func piAuthDeliverText(t *testing.T, base, pw, sessionID, entryID string, attempt int, text string) (int, string) {
	t.Helper()
	payload := map[string]any{
		"sessionId": sessionID,
		"entryId":   entryID,
		"attempt":   attempt,
		"parts":     []map[string]any{{"text": text}},
	}
	body, err := json.Marshal(payload)
	require.NoError(t, err)
	req, err := http.NewRequest(http.MethodPost, base+"/llmsafespaces.abi.v1.HarnessABIService/Deliver", bytes.NewReader(body))
	require.NoError(t, err)
	req.SetBasicAuth("opencode", pw)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	var buf bytes.Buffer
	_, _ = buf.ReadFrom(resp.Body)
	if resp.StatusCode != 200 {
		return resp.StatusCode, buf.String()
	}
	var ack struct {
		State string `json:"state"`
	}
	_ = json.Unmarshal(buf.Bytes(), &ack)
	return resp.StatusCode, ack.State
}

// piAuthUserEntryTexts reads the session's get_entries transcript and
// returns the USER entry texts in order — the exactly-once observable
// (one send ⇒ its text appears exactly once, no siblings).
func piAuthUserEntryTexts(t *testing.T, fixture, sid string) []string {
	t.Helper()
	raw := readFileOrEmpty(filepath.Join(fixture, "entries", sid+".entries.json"))
	if raw == "" {
		return nil
	}
	var doc struct {
		Entries []struct {
			ID      string `json:"id"`
			Message struct {
				Role    string `json:"role"`
				Content []struct {
					Text string `json:"text"`
				} `json:"content"`
			} `json:"message"`
		} `json:"entries"`
	}
	require.NoError(t, json.Unmarshal([]byte(raw), &doc))
	var out []string
	for _, e := range doc.Entries {
		if e.Message.Role != "user" {
			continue
		}
		for _, c := range e.Message.Content {
			if c.Text != "" {
				out = append(out, c.Text)
			}
		}
	}
	return out
}

// readFileOrEmpty is the test-side twin of the fake's piFakeReadFile.
func readFileOrEmpty(path string) string {
	b, err := os.ReadFile(path) //nolint:gosec // test fixture path
	if err != nil {
		return ""
	}
	return string(b)
}

// newBridgeRPCRequest builds one basic-auth'd bridge request.
func newBridgeRPCRequest(t *testing.T, pw, method, path, body string) *http.Request {
	t.Helper()
	req, err := http.NewRequest(method, path, strings.NewReader(body))
	require.NoError(t, err)
	req.SetBasicAuth("opencode", pw)
	req.Header.Set("Content-Type", "application/json")
	return req
}

// bridgePostRPC posts one /rpc command through the bridge handler.
func bridgePostRPC(t *testing.T, handler http.Handler, sid, pw, body string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, newBridgeRPCRequest(t, pw, http.MethodPost, "/v1/pi/sessions/"+sid+"/rpc", body))
	return rec
}

// dupDeliveryArmQueuedWindow opens the busy-turn window for one
// session: the wedged script (no events — the settle-wait can only
// fail on the admitter budget) and the defer marker (prompts answer
// "queued", persist only at the boundary).
func dupDeliveryArmQueuedWindow(t *testing.T, fixture, sid string) {
	t.Helper()
	piFakeWriteFile(filepath.Join(fixture, "script"), sid+".script",
		"# busy turn: no events — the queued window's settle-wait can only fail\n")
	piFakeWriteFile(filepath.Join(fixture, "entries"), sid+".defer", "1")
}

// dupDeliveryCloseQueuedWindow crosses the turn boundary: the release
// marker (the next command flushes every queued prompt as its own
// user entry) plus the window's close (later prompts persist again).
// The boundary is CROSSED with one keyless read command through the
// bridge (get_state — the admitter's ladders have all resolved by
// now, so nothing else will command the child; the flush rides the
// fake's top-of-loop check on this command).
func dupDeliveryCloseQueuedWindow(t *testing.T, fixture, sid string) {
	t.Helper()
	piFakeWriteFile(filepath.Join(fixture, "entries"), sid+".defer-release", "1")
	_ = os.Remove(filepath.Join(fixture, "entries", sid+".defer"))
	bridgeURL, _ := agentAddrAtomic.Load().(string)
	require.NotEmpty(t, bridgeURL, "the fixture's bridge URL must be addressable")
	req, err := http.NewRequest(http.MethodPost, bridgeURL+"/v1/pi/sessions/"+sid+"/rpc", strings.NewReader(`{"type":"get_state"}`))
	require.NoError(t, err)
	req.SetBasicAuth("opencode", "pi-auth-pin-pw")
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	require.Equal(t, http.StatusOK, resp.StatusCode, "the boundary probe must reach the child")
}

// dupDeliveryWaitAdmitted waits for one ledger row to resolve ADMITTED
// (it fails fast on FAILED: a held row must never exhaust the ladder).
func dupDeliveryWaitAdmitted(t *testing.T, base, pw, entryID string, attempt int) {
	t.Helper()
	state := ""
	require.Eventually(t, func() bool {
		_, st := piAuthLedgerStatus(t, base, pw, entryID, attempt)
		state = st
		require.NotEqual(t, "LEDGER_STATE_FAILED", st, "row (%s, %d) failed: a held message must never exhaust the ladder", entryID, attempt)
		return st == "LEDGER_STATE_ADMITTED"
	}, 45*time.Second, 50*time.Millisecond, "row (%s, %d) must resolve ADMITTED once the message persists — last state %q", entryID, attempt, state)
}

// dupDeliveryRequireHeld asserts one row is still LEDGERED (held: not
// admitted, not failed) after the held re-drive has run several
// passes — the queued message has not been persisted, so the outbox
// must keep its entry (tsk-level-seasoning-seizes).
func dupDeliveryRequireHeld(t *testing.T, base, pw, entryID string, attempt int) {
	t.Helper()
	time.Sleep(600 * time.Millisecond) // several held passes at the test backoff
	_, st := piAuthLedgerStatus(t, base, pw, entryID, attempt)
	require.NotEqual(t, "LEDGER_STATE_ADMITTED", st,
		"row (%s, %d) admitted while the message sits only in pi's in-memory queue (the lost-message ack)", entryID, attempt)
	require.NotEqual(t, "LEDGER_STATE_FAILED", st,
		"row (%s, %d) failed while held: the held re-drive must not spend the ladder", entryID, attempt)
}

// dupDeliveryFastHeld collapses the held re-drive interval for the pins.
func dupDeliveryFastHeld(t *testing.T) {
	t.Helper()
	prevMin, prevMax := sessionstate.HeldRetryBackoff, sessionstate.HeldRetryMaxBackoff
	sessionstate.HeldRetryBackoff, sessionstate.HeldRetryMaxBackoff = 50*time.Millisecond, 200*time.Millisecond
	t.Cleanup(func() { sessionstate.HeldRetryBackoff, sessionstate.HeldRetryMaxBackoff = prevMin, prevMax })
}

// TestPiUserMessageRedeliveryQueuedWindowIsExactlyOnce is the
// incident's instance pin: ONE send, FOUR deliveries (the terminus
// re-arm shape — the same entry, attempt+1, a fresh row, a fresh
// ladder each time), the busy-turn queued window open the whole way.
// The pre-fix code re-prompted on every re-drive (the oracle cannot
// see a queued-but-unpersisted message) and the transcript gained a
// distinct-id sibling entry per prompt — the six-arrivals shape at
// test scale. The fixed contract: exactly ONE prompt at the child,
// exactly ONE user entry in the transcript.
//
// tsk-level-seasoning-seizes: while the message sits queued in the
// child the rows stay LEDGERED (held). The 2026-12-13 fix admitted
// them on the bridge's deduped answer — an ack for a message that
// lived only in pi's memory, which an abort's drain or a child exit
// then dropped with nothing left to redeliver it. The rows admit on
// their own once the turn boundary persists the entry.
func TestPiUserMessageRedeliveryQueuedWindowIsExactlyOnce(t *testing.T) {
	// The collapsed admitter budget BEFORE construction (the Config
	// snapshots it): each settle-wait dies fast, the ack never lands
	// on the row while the prompt sits queued in the child — the
	// lost-ack window, at test scale.
	piAdmitterTimeoutBudget = 300 * time.Millisecond
	t.Cleanup(func() { piAdmitterTimeoutBudget = 0 })
	dupDeliveryFastHeld(t)

	authority, _, fixture, _ := piAuthorityFixture(t)
	base := piAuthServe(t, authority, nil)

	sid := "dup1213a"
	entry := "entry-1213a"
	pw := "pi-auth-pin-pw"
	piAuthSessionFile(t, fixture, sid)
	dupDeliveryArmQueuedWindow(t, fixture, sid)

	const text = "All work should be done in separate work trees."
	const deliveries = 4

	// 1. THE SEND + THE THREE RE-DELIVERIES (the terminus re-arm
	// shape: the same entry, attempt+1, a fresh row, a fresh ladder).
	// Every row is HELD while the window is open.
	for attempt := 1; attempt <= deliveries; attempt++ {
		code, state := piAuthDeliverText(t, base, pw, sid, entry, attempt, text)
		require.Equal(t, 200, code, "attempt %d's Deliver must be accepted", attempt)
		require.Equal(t, "LEDGER_STATE_LEDGERED", state, "attempt %d's row must ledger", attempt)
		dupDeliveryRequireHeld(t, base, pw, entry, attempt)
	}
	require.Equal(t, 1, piAuthCountPrompts(t, fixture, sid),
		"the held re-drives must not re-prompt the child that holds the message")

	// 2. THE TURN ENDS: the boundary crosses and the queued prompt
	// flushes as a user entry. No further Deliver is needed: the held
	// rows' own re-drives see the entry and admit.
	dupDeliveryCloseQueuedWindow(t, fixture, sid)
	for attempt := 1; attempt <= deliveries; attempt++ {
		dupDeliveryWaitAdmitted(t, base, pw, entry, attempt)
	}

	// 3. THE CONTRACT: one send → one prompt at the child, one user
	// entry in the transcript.
	prompts := piAuthCountPrompts(t, fixture, sid)
	require.Equal(t, 1, prompts,
		"the dedupe key must bound the child to ONE prompt across every re-drive — got %d (the pre-fix shape: every ladder attempt re-prompts)", prompts)
	texts := piAuthUserEntryTexts(t, fixture, sid)
	siblings := 0
	for _, x := range texts {
		if x == text {
			siblings++
		}
	}
	require.Equal(t, 1, siblings,
		"the transcript must hold exactly ONE user entry for one send — got %d (the incident's sibling-entries shape)", siblings)
	require.Len(t, texts, 1, "no other user entries may exist (the send was the only traffic)")
}

// TestPiUserMessageDeliveryExactlyOnceClass is the CLASS-level
// regression pin (the owner's 2026-12-13 addendum): parametrized over
// the delivery surface — multiple messages, retry storms, concurrent
// duplicate Delivers, a mid-delivery child restart — ONE user send
// still records exactly ONE transcript entry, and no two user entries
// share an id (the incident's distinct-ids signature must stay a
// one-per-message property, not a per-delivery one).
//
// The restart case is the loss half (tsk-level-seasoning-seizes): the
// child dies holding the only copy of the queued prompt. The row was
// never admitted, so its own held re-drive re-prompts the new child —
// no outbox re-arm is needed for the message to land.
func TestPiUserMessageDeliveryExactlyOnceClass(t *testing.T) {
	cases := []struct {
		name     string
		msgs     []string
		delivers int  // Deliver attempts per message (the re-drive storm)
		conc     bool // two racing Delivers of the same (entry, attempt)
		kill     bool // the child dies mid-window holding the queued prompt
	}{
		{
			name:     "one message, four redeliveries",
			msgs:     []string{"class one"},
			delivers: 4,
		},
		{
			name:     "three messages, interleaved redrive storm",
			msgs:     []string{"storm a", "storm b", "storm c"},
			delivers: 2,
		},
		{
			name:     "concurrent duplicate delivers",
			msgs:     []string{"conc one"},
			delivers: 1,
			conc:     true,
		},
		{
			name:     "mid-delivery child restart",
			msgs:     []string{"restart one"},
			delivers: 1,
			kill:     true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// The collapsed budget BEFORE construction (the Config
			// snapshots it) — the #2257 pin's discipline.
			piAdmitterTimeoutBudget = 300 * time.Millisecond
			t.Cleanup(func() { piAdmitterTimeoutBudget = 0 })
			dupDeliveryFastHeld(t)

			authority, _, fixture, _ := piAuthorityFixture(t)
			base := piAuthServe(t, authority, nil)
			sid := "dupclass-" + strings.ReplaceAll(strings.ReplaceAll(tc.name, " ", ""), ",", "")
			pw := "pi-auth-pin-pw"
			piAuthSessionFile(t, fixture, sid)
			dupDeliveryArmQueuedWindow(t, fixture, sid)

			if tc.kill {
				// The scripted one-shot death: the first prompt is
				// answered "queued" and then the child dies holding it
				// (pi's queue is in-memory — the copy dies with the
				// process; the respawn is a NEW generation).
				piFakeWriteFile(filepath.Join(fixture, "script"), sid+".suicide-once", "1")
			}

			killAdmitAttempt := 1
			entries := make([]string, len(tc.msgs))
			for i := range tc.msgs {
				entries[i] = fmt.Sprintf("entry-class-%d", i)
			}

			// Round 1 (the sends; the concurrent case races two
			// Delivers of the same row — the ledger's (entryID,
			// attempt) dedupe must collapse them into one ladder).
			for i, m := range tc.msgs {
				if tc.conc {
					var wg sync.WaitGroup
					for d := 0; d < 2; d++ {
						wg.Add(1)
						go func() {
							defer wg.Done()
							code, _ := piAuthDeliverText(t, base, pw, sid, entries[i], 1, m)
							require.Equal(t, 200, code)
						}()
					}
					wg.Wait()
				} else {
					code, state := piAuthDeliverText(t, base, pw, sid, entries[i], 1, m)
					require.Equal(t, 200, code)
					require.Equal(t, "LEDGER_STATE_LEDGERED", state)
				}
				if tc.kill {
					// The child dies holding the only copy. The held row
					// re-prompts the respawn; if the respawn outlasts the
					// ladder (slow under -race), the row fails and the
					// outbox re-arms it at attempt+1 — that is the
					// production backstop, driven here the way the
					// terminus does. Either way the message is re-prompted.
					rearmed := false
					require.Eventually(t, func() bool {
						if piAuthCountPrompts(t, fixture, sid) >= 2 {
							return true
						}
						if _, st := piAuthLedgerStatus(t, base, pw, entries[i], 1); st == "LEDGER_STATE_FAILED" && !rearmed {
							rearmed = true
							code, _ := piAuthDeliverText(t, base, pw, sid, entries[i], 2, m)
							require.Equal(t, 200, code)
						}
						return false
					}, 60*time.Second, 100*time.Millisecond, "the lost copy must be re-prompted into the respawn")
					if rearmed {
						killAdmitAttempt = 2
					}
					continue
				}
				dupDeliveryRequireHeld(t, base, pw, entries[i], 1)
			}

			// Rounds 2..N (the redrive storm — the terminus re-arm
			// shape per message, interleaved round-robin).
			for attempt := 2; attempt <= tc.delivers; attempt++ {
				for i, m := range tc.msgs {
					code, _ := piAuthDeliverText(t, base, pw, sid, entries[i], attempt, m)
					require.Equal(t, 200, code)
					dupDeliveryRequireHeld(t, base, pw, entries[i], attempt)
				}
			}

			// The turn ends: the held rows' own re-drives see the
			// landed truth and admit.
			dupDeliveryCloseQueuedWindow(t, fixture, sid)
			for i := range tc.msgs {
				if tc.kill {
					dupDeliveryWaitAdmitted(t, base, pw, entries[i], killAdmitAttempt)
					continue
				}
				for attempt := 1; attempt <= tc.delivers; attempt++ {
					dupDeliveryWaitAdmitted(t, base, pw, entries[i], attempt)
				}
			}

			// THE PROPERTY: exactly one transcript entry per message,
			// no strays, no shared ids. The kill case's first queued
			// copy died with its child — the held re-drive's re-prompt
			// into the respawn is the one that lands.
			texts := piAuthUserEntryTexts(t, fixture, sid)
			require.Len(t, texts, len(tc.msgs),
				"exactly one user entry per message — got %v", texts)
			seen := map[string]bool{}
			for _, x := range texts {
				require.False(t, seen[x], "duplicate transcript entry %q — the exactly-once property is violated", x)
				seen[x] = true
			}
			for _, m := range tc.msgs {
				require.True(t, seen[m], "message %q must have landed exactly once — got %v", m, texts)
			}

			// The prompt bound: one forward per message per live
			// generation (the kill case's dead generation re-prompts
			// — at-least-once — but never duplicates).
			prompts := piAuthCountPrompts(t, fixture, sid)
			want := len(tc.msgs)
			if tc.kill {
				want++
			}
			require.Equal(t, want, prompts,
				"one forward per message per live generation — got %d", prompts)
		})
	}
}

// TestPiBridgeDedupe_ResponseLostKeepsKey pins the ack-loss half at
// the bridge seam: a forward whose bytes were WRITTEN but whose
// response never arrived (the ctx deadline after the write — the
// readLoop-lag window the live incident rode) KEEPS the key admitted,
// so the caller's retry no-ops with the synthetic handled envelope
// instead of minting a second prompt in the child. The pre-fix code
// un-admitted unconditionally and every retry re-prompted — the
// duplicate class.
func TestPiBridgeDedupe_ResponseLostKeepsKey(t *testing.T) {
	withTestLogger(t)
	fixture := t.TempDir()
	// The response-delay knob rides the child's spawn env (the
	// supervisor reads the parent env at spawn): the prompt's answer
	// is held open past the shrunk call budget below, so the forward's
	// bytes reach the child while its ack never comes back in time.
	cfg := piFakeBaseConfig(t, fixture, "PI_FAKE_DELAY_CMD=prompt", "PI_FAKE_DELAY_MS=900")
	agg := newPiStateAggregator()
	sup := &piSupervisor{
		log:       zap.NewNop(),
		policy:    newProcessPerSessionPolicy(cfg, zap.NewNop(), agg),
		agg:       agg,
		cfg:       cfg,
		pollEvery: time.Hour,
	}
	b := newPiBridge(sup, "test-bridge-pw")
	handler := b.handler()
	t.Cleanup(func() { _ = sup.policy.Shutdown(context.Background()) })

	// Shrink the per-command budget (the production 30s is the var's
	// default; the incident's window is the deadline landing AFTER
	// the write).
	oldBudget := piCallTimeout
	piCallTimeout = 200 * time.Millisecond
	t.Cleanup(func() { piCallTimeout = oldBudget })

	sid := "responselost1"
	createReq := newBridgeRPCRequest(t, "test-bridge-pw", http.MethodPost, "/v1/pi/sessions/"+sid, "{}")
	createRec := httptest.NewRecorder()
	handler.ServeHTTP(createRec, createReq)
	require.Equal(t, http.StatusCreated, createRec.Code, "session create must spawn the child")

	// FIRST forward: written, unacknowledged — the honest 502 with
	// the typed response-lost error text, and (the fix) the key
	// RETAINED.
	first := bridgePostRPC(t, handler, sid, "test-bridge-pw", `{"type":"prompt","message":"ack lost","dedupeKey":"evt-lost"}`)
	require.Equal(t, http.StatusBadGateway, first.Code, "the response-lost forward answers 502 (outcome unknown)")
	require.Contains(t, first.Body.String(), "context deadline exceeded", "the deadline class is the response-lost signature (the typed class is asserted in-process by pi_rpc's own unit coverage; the wire carries text)")

	// The RETRY (the same key — what the admitter ladder and the
	// terminus re-arm do): it must NO-OP at the ledger, not reach the
	// child a second time.
	second := bridgePostRPC(t, handler, sid, "test-bridge-pw", `{"type":"prompt","message":"ack lost (retry)","dedupeKey":"evt-lost"}`)
	require.Equal(t, http.StatusOK, second.Code, "the retry of a written-but-unacknowledged key no-ops")
	var env struct {
		Type    string `json:"type"`
		Command string `json:"command"`
		Success bool   `json:"success"`
		Data    struct {
			Disposition string `json:"disposition"`
			Deduped     bool   `json:"deduped"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal(second.Body.Bytes(), &env))
	require.True(t, env.Success)
	require.Equal(t, "handled", env.Data.Disposition, "the synthetic handled envelope — no second prompt")
	require.True(t, env.Data.Deduped)

	// Exactly ONE prompt reached the child (the delayed answer
	// drains into the pending channel after the caller is gone —
	// harmless; the count is what the incident was made of).
	// The child logs the written prompt on its own schedule (slow under
	// -race): wait for it, then hold the count at one.
	require.Eventually(t, func() bool { return piAuthCountPrompts(t, fixture, sid) >= 1 },
		10*time.Second, 20*time.Millisecond, "the written prompt reaches the child")
	time.Sleep(300 * time.Millisecond)
	require.Equal(t, 1, piAuthCountPrompts(t, fixture, sid),
		"the child saw exactly one prompt for one logical send")
}

// TestPiBridgeDedupe_GenerationBumpResetsTheLedger pins the loss
// guard: the retained key is scoped to the child GENERATION that
// received the forward. pi's prompt queue is in-memory — a queued
// prompt dies with its child — so a respawn (crash, idle reap,
// release) bumps the generation and the session's ledger resets: a
// re-drive re-prompts into the new generation instead of being
// swallowed by a stale key (a LOST message acked delivered). Mutation
// anchor: remove the generation scoping (dedupeLedgerFor) and this
// pin goes red — the re-drive no-ops and nothing ever lands.
func TestPiBridgeDedupe_GenerationBumpResetsTheLedger(t *testing.T) {
	withTestLogger(t)
	fixture := t.TempDir()
	cfg := piFakeBaseConfig(t, fixture)
	agg := newPiStateAggregator()
	sup := &piSupervisor{
		log:       zap.NewNop(),
		policy:    newProcessPerSessionPolicy(cfg, zap.NewNop(), agg),
		agg:       agg,
		cfg:       cfg,
		pollEvery: time.Hour,
	}
	b := newPiBridge(sup, "test-bridge-pw")
	handler := b.handler()
	t.Cleanup(func() { _ = sup.policy.Shutdown(context.Background()) })

	sid := "genbump1"
	// The queued window: prompts are accepted and NOT persisted — the
	// child's death then genuinely loses the queued copy (pi's queue
	// is in-memory; the fake's boot-clear models it).
	piFakeWriteFile(filepath.Join(fixture, "script"), sid+".script",
		"# queued window: no events\n")
	piFakeWriteFile(filepath.Join(fixture, "entries"), sid+".defer", "1")

	createReq := newBridgeRPCRequest(t, "test-bridge-pw", http.MethodPost, "/v1/pi/sessions/"+sid, "{}")
	createRec := httptest.NewRecorder()
	handler.ServeHTTP(createRec, createReq)
	require.Equal(t, http.StatusCreated, createRec.Code)

	// Forward one key (queued, un-persisted), then a repeat while the
	// SAME generation lives: the no-op contract holds.
	first := bridgePostRPC(t, handler, sid, "test-bridge-pw", `{"type":"prompt","message":"gen one","dedupeKey":"evt-gen"}`)
	require.Equal(t, http.StatusOK, first.Code)
	require.Eventually(t, func() bool {
		return piAuthCountPrompts(t, fixture, sid) == 1
	}, 10*time.Second, 50*time.Millisecond, "the first forward must reach the child")
	sameGen := bridgePostRPC(t, handler, sid, "test-bridge-pw", `{"type":"prompt","message":"gen one (retry)","dedupeKey":"evt-gen"}`)
	require.Equal(t, http.StatusOK, sameGen.Code)
	require.Equal(t, 1, piAuthCountPrompts(t, fixture, sid), "the same-generation retry no-ops")

	// The generation dies (the scripted one-shot suicide) holding the
	// queued prompt; the policy respawns a NEW generation.
	piFakeWriteFile(filepath.Join(fixture, "script"), sid+".suicide-once", "1")
	// Any command against the session triggers the prompt that
	// consumes the marker (the bridge attaches the live child; the
	// keyless probe prompt is the trigger — a fresh key, so it
	// forwards).
	trigger := bridgePostRPC(t, handler, sid, "test-bridge-pw", `{"type":"prompt","message":"trigger","dedupeKey":"evt-trigger"}`)
	require.Equal(t, http.StatusOK, trigger.Code)
	require.Eventually(t, func() bool {
		return piAuthCountPrompts(t, fixture, sid) >= 2
	}, 15*time.Second, 100*time.Millisecond, "the suicide prompt must land (the marker's death)")
	// Wait for the RESPAWN's boot before the re-drive: the exit
	// detection is asynchronous (the supervise loop's wait goroutine),
	// and a re-drive landing in that lag still sees the dying
	// generation — the honest window, but not this pin's timeline.
	require.Eventually(t, func() bool {
		return countFileLines(filepath.Join(fixture, "boot", sid+".boot")) >= 2
	}, 20*time.Second, 100*time.Millisecond, "the respawn must boot (a second .boot line)")

	// The re-drive of the ORIGINAL key after the generation bump: the
	// ledger RESET — the forward goes through (the dead generation's
	// queued copy is gone; only a fresh prompt can land the message).
	regen := bridgePostRPC(t, handler, sid, "test-bridge-pw", `{"type":"prompt","message":"gen one (redrive)","dedupeKey":"evt-gen"}`)
	require.Equal(t, http.StatusOK, regen.Code)
	require.Eventually(t, func() bool {
		return piAuthCountPrompts(t, fixture, sid) >= 3
	}, 15*time.Second, 100*time.Millisecond, "the post-respawn re-drive must re-prompt (the stale key never swallows a re-drive)")
}

// TestPiBridgeDedupe_ReleaseReattachResetsTheLedger pins the
// release→re-attach loss guard (AI review round 1, 2026-12-13): the
// bridge's dedupe ledger OUTLIVES a RELEASED supervised child, and a
// fresh supervisedPiChild re-enters the epoch numbers its released
// predecessor burned (generation re-numbered from 1) — the retained
// key then collided with the replacement's "generation 1" and
// swallowed the re-drive with the synthetic handled envelope WHILE
// the queued prompt it keyed died unlanded with the released child
// (pi's queue is in-memory: the exact LOST-message anti-pattern the
// generation-scoping claim says cannot happen). The policy's
// sessionEpochs seed the replacement past the released child's last
// generation, so the bridge's ledger RESETS on re-attach and the
// re-drive re-prompts — at-least-once, never duplicated, never lost.
func TestPiBridgeDedupe_ReleaseReattachResetsTheLedger(t *testing.T) {
	withTestLogger(t)
	fixture := t.TempDir()
	cfg := piFakeBaseConfig(t, fixture)
	agg := newPiStateAggregator()
	sup := &piSupervisor{
		log:       zap.NewNop(),
		policy:    newProcessPerSessionPolicy(cfg, zap.NewNop(), agg),
		agg:       agg,
		cfg:       cfg,
		pollEvery: time.Hour,
	}
	b := newPiBridge(sup, "test-bridge-pw")
	handler := b.handler()
	t.Cleanup(func() { _ = sup.policy.Shutdown(context.Background()) })

	sid := "relreattach1"
	// The queued window: prompts are accepted and NOT persisted, so
	// the released child genuinely dies holding the un-landed copy.
	piFakeWriteFile(filepath.Join(fixture, "script"), sid+".script",
		"# queued window: no events\n")
	piFakeWriteFile(filepath.Join(fixture, "entries"), sid+".defer", "1")

	createReq := newBridgeRPCRequest(t, "test-bridge-pw", http.MethodPost, "/v1/pi/sessions/"+sid, "{}")
	createRec := httptest.NewRecorder()
	handler.ServeHTTP(createRec, createReq)
	require.Equal(t, http.StatusCreated, createRec.Code)

	// Forward one key under the queued window, then a repeat while
	// the SAME child lives: the no-op contract holds unchanged.
	first := bridgePostRPC(t, handler, sid, "test-bridge-pw", `{"type":"prompt","message":"rel one","dedupeKey":"evt-rel"}`)
	require.Equal(t, http.StatusOK, first.Code)
	require.Eventually(t, func() bool {
		return piAuthCountPrompts(t, fixture, sid) == 1
	}, 10*time.Second, 50*time.Millisecond, "the first forward must reach the child")
	sameChild := bridgePostRPC(t, handler, sid, "test-bridge-pw", `{"type":"prompt","message":"rel one (retry)","dedupeKey":"evt-rel"}`)
	require.Equal(t, http.StatusOK, sameChild.Code)
	require.Contains(t, sameChild.Body.String(), `"deduped"`,
		"the same-child repeat answers the synthetic no-op envelope (the at-most-once-per-key contract)")
	require.Equal(t, 1, piAuthCountPrompts(t, fixture, sid), "the same-child retry no-ops")

	// RELEASE the session's child (the idle-reap sweep / bridge and
	// fleet release paths): the child stops holding the queued copy —
	// it dies unlanded (pi's queue is in-memory; the fake's boot-time
	// .deferred clear models it).
	sup.policy.Release(sid)
	require.Eventually(t, func() bool {
		return countFileLines(filepath.Join(fixture, "boot", sid+".boot")) == 1
	}, 15*time.Second, 100*time.Millisecond, "sanity: exactly one boot before the re-attach")

	// The re-drive of the ORIGINAL key: the bridge attaches FIRST —
	// a NEW supervised child whose generation must seed PAST the
	// released child's epoch — so the ledger RESETS and the re-drive
	// FORWARDS a fresh prompt into the new child (the dead queued
	// copy is gone; only a fresh prompt can land the message).
	redrive := bridgePostRPC(t, handler, sid, "test-bridge-pw", `{"type":"prompt","message":"rel one (redrive)","dedupeKey":"evt-rel"}`)
	require.Equal(t, http.StatusOK, redrive.Code)
	require.NotContains(t, redrive.Body.String(), `"deduped"`,
		"the post-release re-drive must FORWARD — a stale key never swallows a re-drive whose queued copy died with the released child")
	require.Eventually(t, func() bool {
		return piAuthCountPrompts(t, fixture, sid) == 2
	}, 15*time.Second, 100*time.Millisecond, "the post-release re-drive must re-prompt the new child")
	require.Eventually(t, func() bool {
		return countFileLines(filepath.Join(fixture, "boot", sid+".boot")) == 2
	}, 15*time.Second, 100*time.Millisecond, "the replacement child must boot (a second .boot line)")
}
