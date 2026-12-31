// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

// admission_redelivery_2257_test.go — the #2257 born-red pin: a
// delivery retry that arrives after the message's turn completed
// successfully must NO-OP. The incident's chain (the diagnosis
// worklog 1357, experiment D/F shapes): send → the turn runs and is
// answered in the transcript → the ack never lands on the row (ctx
// expiry mid-settle-wait — the lost-ack window) → the retry ladder
// and the terminus re-arm re-drive the delivery → the admitter
// oracle's get_entries is BLIND (pi queues RPC responses behind
// in-flight agent work; the 120 s-capped read fails) → the pre-fix
// oracle failed OPEN and the re-drive PROMPTED — a sibling user
// record minted, then another per re-drive, each answered by its own
// divergent turn.
//
// The pin reproduces that chain at test scale against the production
// wiring (the authority, the ledger ladder, the terminus re-arm
// shape) and the fake pi's read-failure arm (the .entriesfail knob —
// the exact layer the diagnosis identified: the oracle's own read
// failing), then asserts the fixed contract:
//
//   - the session transcript gains ZERO new user records,
//   - exactly ONE dedup-drop is logged,
//   - nothing is re-enqueued (one prompt command at the child, total),
//   - the re-driven row still resolves ADMITTED (on the original
//     entry's id — at-least-once delivery, at-most-once prompting).
//
// Mutation: remove the dedup check (piResolveAdmittedEntry's scan) and
// the re-drive re-prompts — the sibling record appears and this pin
// goes red (the live incident reproduced at test scale).

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"
)

// piAuthAppendAssistantEntry appends one NOW-stamped assistant entry
// to the session's get_entries transcript (parent = the current leaf):
// the fixture's answer-side truth — the turn ran and replied, as pi
// would have persisted it.
func piAuthAppendAssistantEntry(t *testing.T, fixture, sid, text string) {
	t.Helper()
	path := filepath.Join(fixture, "entries", sid+".entries.json")
	// The fake child appends the prompt to the cmds log BEFORE it
	// persists the user entry (two separate writes, cmds first) — the
	// caller's prompts-count poll can observe the cmd line while the
	// entries write is still in flight. Wait for the entry to land
	// (the answer must append to a persisted transcript, never race
	// the write it annotates).
	require.Eventually(t, func() bool {
		_, err := os.Stat(path)
		return err == nil
	}, 10*time.Second, 50*time.Millisecond, "the prompt must have persisted the user entry before the answer lands")
	raw, err := os.ReadFile(path)
	require.NoError(t, err, "the prompt must have persisted the user entry before the answer lands")
	var doc struct {
		Entries []json.RawMessage `json:"entries"`
		LeafID  *string           `json:"leafId"`
	}
	require.NoError(t, json.Unmarshal(raw, &doc))
	parent := "null"
	if doc.LeafID != nil && *doc.LeafID != "" {
		parent = strconv.Quote(*doc.LeafID)
	}
	id := fmt.Sprintf("fa%d", len(doc.Entries)+1)
	entry := fmt.Sprintf(
		`{"type":"message","id":%q,"parentId":%s,"timestamp":%q,"message":{"role":"assistant","content":[{"type":"text","text":%q}]}}`,
		id, parent, time.Now().UTC().Format(time.RFC3339Nano), text)
	doc.Entries = append(doc.Entries, json.RawMessage(entry))
	doc.LeafID = &id
	out, err := json.Marshal(&doc)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(path, append(out, '\n'), 0o644))
}

// piAuthCountUserRecords counts the USER message entries in the
// session's get_entries transcript — the sibling-record observable
// (a re-drive that minted a prompt grows this past the original).
func piAuthCountUserRecords(t *testing.T, fixture, sid string) int {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(fixture, "entries", sid+".entries.json"))
	if os.IsNotExist(err) {
		return 0
	}
	require.NoError(t, err)
	var doc struct {
		Entries []struct {
			Message struct {
				Role string `json:"role"`
			} `json:"message"`
		} `json:"entries"`
	}
	require.NoError(t, json.Unmarshal(raw, &doc))
	n := 0
	for _, e := range doc.Entries {
		if e.Message.Role == "user" {
			n++
		}
	}
	return n
}

// piAuthCountPrompts counts the prompt commands the fake child
// received for one session — the re-enqueue observable.
func piAuthCountPrompts(t *testing.T, fixture, sid string) int {
	t.Helper()
	n := 0
	for _, l := range piFakeLines(filepath.Join(fixture, "cmds", sid+".cmds")) {
		if strings.HasPrefix(l, "prompt") {
			n++
		}
	}
	return n
}

// piAuthArmEntriesFail arms the fake's per-session get_entries failure
// knob for exactly n blind reads (the #2257 read-failure arm at test
// scale — the 120 s-capped read against a mid-limbo child).
func piAuthArmEntriesFail(t *testing.T, fixture, sid string, n int) {
	t.Helper()
	piFakeWriteFile(filepath.Join(fixture, "entries"), sid+".entriesfail", strconv.Itoa(n))
}

func TestPiRedeliveryAfterAnsweredTurnNoOps(t *testing.T) {
	// The observed logger: the dedup-drop line must be countable
	// (exactly ONE over the whole re-drive chain).
	obsCore, logs := observer.New(zapcore.InfoLevel)
	prevLog := log
	log = zap.New(obsCore)
	t.Cleanup(func() { log = prevLog })

	// The collapsed admitter budget (BEFORE construction — the Config
	// snapshots it): attempt 1's settle-wait dies fast, the ack never
	// lands on the row, the ladder cycles — the lost-ack window.
	piAdmitterTimeoutBudget = 600 * time.Millisecond
	t.Cleanup(func() { piAdmitterTimeoutBudget = 0 })

	authority, _, fixture, capture := piAuthorityFixture(t)
	base := piAuthServe(t, authority, nil)

	sid := "pin2257a"
	entry := "entry-2257a"
	pw := "pi-auth-pin-pw"
	piAuthSessionFile(t, fixture, sid)
	// The WEDGED session script: comment-only, so the fake emits NO
	// events for the prompt (the fixture's _default.script would
	// settle every turn immediately) — the settle-wait blocks, the
	// collapsed budget expires, and the ack never lands on the row
	// while the transcript itself holds the delivered-and-answered
	// turn. No entries yet (the transcript starts empty).
	piFakeWriteFile(filepath.Join(fixture, "script"), sid+".script",
		"# wedged: no events — the #2257 lost-ack window\n")

	// 1. THE SEND: one Deliver, attempt 1. The prompt lands and pi
	// persists the user entry (the delivery's bare text — #2273: no
	// keyed marker line, the body is never mutated). Its answer is lost,
	// so the admitter never learns pi took it. (The original incident's
	// lost ack — the settle wait expiring after pi answered "started" —
	// now admits at once: tsk-rested-sodium-pricks,
	// TestPiAdmitOutlivingAdmissionDeadlineIsDeliveredAndSupervised.)
	capture.loseNextPromptAnswer()
	code, state := piAuthDeliver(t, base, pw, sid, entry, 1)
	require.Equal(t, 200, code)
	require.Equal(t, "LEDGER_STATE_LEDGERED", state)
	require.Eventually(t, func() bool {
		return piAuthCountPrompts(t, fixture, sid) == 1
	}, 10*time.Second, 100*time.Millisecond, "attempt 1's prompt must land (the send)")

	// 2. THE TURN COMPLETES (the transcript's truth): the user entry
	// is delivered and answered — the ack never reaches agentd's row.
	piAuthAppendAssistantEntry(t, fixture, sid, "the 2257 answer")

	// 3. THE ARM (the layer the diagnosis identified): the oracle's
	// own read fails while the child sits mid-limbo. Eight blind
	// get_entries — the first ladder's attempts 2-5, two reads each
	// (the store-evidence check + the oracle's scan). The pre-fix
	// contract failed open here and every one of those attempts
	// re-prompted: the sibling mints.
	piAuthArmEntriesFail(t, fixture, sid, 8)

	// 4. The first ladder exhausts against the blind reads and fails
	// the attempt-1 row (agentd owns admission; the terminus re-arms).
	require.Eventually(t, func() bool {
		_, st := piAuthLedgerStatus(t, base, pw, entry, 1)
		return st == "LEDGER_STATE_FAILED"
	}, 30*time.Second, 200*time.Millisecond, "the blinded ladder must fail attempt 1's row")

	// 5. THE RETRY (the lost-ack redelivery — the outbox terminus's
	// re-arm shape: the same entry, attempt+1, a fresh row, a fresh
	// ladder) — armed with the read-failure window the incident rode
	// (two blind reads: the store-evidence check + the oracle), then
	// the read recovers.
	piAuthArmEntriesFail(t, fixture, sid, 2)
	code, _ = piAuthDeliver(t, base, pw, sid, entry, 2)
	require.Equal(t, 200, code, "the re-armed POST must land (a fresh row)")

	// 6. THE CONTRACT: the retry sees the message already
	// delivered-and-answered and NO-OPs. The settle window first — one
	// ladder-cycle's worth of time for any re-drive that WOULD re-prompt
	// to have prompted (a redelivery's siblings all land inside it; the
	// fixed path resolves the row via the dedup-drop and stays quiet) —
	// then the invariant: ZERO new user records in the session
	// transcript (the original prompt's entry is the only one) and
	// nothing re-enqueued at the child (one prompt command, total — the
	// send's own). This is the mutation's red line: with the dedup
	// check removed the re-drive re-prompts — the sibling records
	// appear HERE, the live incident reproduced at test scale.
	time.Sleep(5 * time.Second)
	require.Equal(t, 1, piAuthCountPrompts(t, fixture, sid),
		"#2257: a retry after the answered turn must never re-enqueue a prompt (the sibling mint)")
	require.Equal(t, 1, piAuthCountUserRecords(t, fixture, sid),
		"#2257: the transcript must gain ZERO new user records from the retry (exactly one — the send's own)")

	// 7. At-least-once delivery holds: the re-driven row resolves
	// ADMITTED — on the ORIGINAL entry's durable id (the entry-keyed
	// window scan's correlation), not a sibling's.
	require.Eventually(t, func() bool {
		_, st := piAuthLedgerStatus(t, base, pw, entry, 2)
		return st == "LEDGER_STATE_ADMITTED" || st == "LEDGER_STATE_PROMOTED" || st == "LEDGER_STATE_TURN_ENDED"
	}, 30*time.Second, 200*time.Millisecond, "the re-drive must resolve the row (dropped, not stranded)")

	// 8. Exactly ONE dedup-drop logged — the retry's resolution, once,
	// carrying the stable key and the ORIGINAL entry's durable id (the
	// entry-keyed window scan's correlation, never a sibling's).
	drops := logs.FilterMessage("sessionstate: pi admit dedup — redelivery dropped (already delivered-and-answered)").All()
	require.Len(t, drops, 1,
		"#2257: the redelivery must be dropped and logged exactly once (got %d)", len(drops))
	if len(drops) == 1 {
		require.Equal(t, "msg_"+entry, drops[0].ContextMap()["message"], "the drop carries the stable per-entry key")
		require.Equal(t, "fp1", drops[0].ContextMap()["entry"], "the drop correlates the ORIGINAL user entry (the send's own, not a sibling)")
	}
}
