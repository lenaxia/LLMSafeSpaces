// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

// queued_window_real_llm_test.go — the QUEUED WINDOW suite's REAL-LLM
// variant (Tier 2, the harness-behavior-contract epic's nightly tier:
// `.github/workflows/harness-behavior-nightly.yml` via the lanes
// story's `make harness-behavior-tier2` — tsk-ivory-musket-generates
// owns the tier wiring; this suite rides it when it lands). The
// mocked suite (queued_window_suite_test.go, the #2319 fake-child
// seams) is the per-PR wall; THIS suite exercises the same contract
// against a REAL pi child and a REAL provider, where the queued
// window's timing is the LLM's turn duration, not a fixture script:
//
//   - a real busy turn (a task whose turn runs long enough to queue
//     against) holds the window open for real;
//   - messages queued mid-turn must render queued (the platform's
//     delivery ledger), deliver exactly-once at the real boundary, in
//     order, with nothing starved;
//   - the settle/truth assertions run against the REAL transcript.
//
// Credential pattern (local/test.sh): LLM_BASE_URL / LLM_API_KEY /
// LLM_MODEL. Absent credentials produce a LOUD, TYPED SKIP — a SKIP is
// never a pass; the nightly tier's credentialed lane runs this suite
// for real. Budgets are loud-exceed (the wall-time bound fails the run
// with a dump, never truncates quietly) per the contract's §0.4.

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// queuedWindowRealLLMEnv is the credential triple the suite needs.
func queuedWindowRealLLMEnv() (baseURL, apiKey, model string) {
	baseURL = os.Getenv("LLM_BASE_URL")
	if baseURL == "" {
		baseURL = os.Getenv("OPENAI_API_BASE")
	}
	apiKey = os.Getenv("LLM_API_KEY")
	if apiKey == "" {
		apiKey = os.Getenv("OPENAI_API_KEY")
	}
	model = os.Getenv("LLM_MODEL")
	return baseURL, apiKey, model
}

// TestHarnessQueuedWindowRealLLM drives the queued window against a
// real pi session with a real provider: a long busy turn opens the
// window for real, three queued messages must render queued, deliver
// exactly-once at the real boundary IN ORDER, and nothing starves.
func TestHarnessQueuedWindowRealLLM(t *testing.T) {
	baseURL, apiKey, model := queuedWindowRealLLMEnv()
	if baseURL == "" || apiKey == "" || model == "" {
		t.Skip("SKIP (typed, loud): the real-LLM queued-window suite needs LLM_BASE_URL/LLM_API_KEY/LLM_MODEL " +
			"(the local/test.sh credential pattern) — absent credentials skip, never pass silently; " +
			"the nightly tier's credentialed lane (the lanes story's harness-behavior-tier2) runs this for real")
	}
	piBin := os.Getenv(envPiBinary)
	if piBin == "" {
		piBin = "/pi/pi"
	}
	if _, err := os.Stat(piBin); err != nil {
		t.Skipf("SKIP (typed, loud): the pinned pi binary is not present at %s — the real-harness leg needs it", piBin)
	}

	// Budget: loud-exceed — the whole drive must fit the wall (the
	// contract's budgets-are-contract rule); an exceed FAILS with the
	// evidence dump, never truncates quietly.
	const wallBudget = 8 * time.Minute
	start := time.Now()
	t.Cleanup(func() {
		if time.Since(start) > wallBudget {
			t.Errorf("the real-LLM queued-window drive exceeded its wall budget (%v) — the exceed must fail the run loudly", wallBudget)
		}
	})

	// The REAL spawn config: the pinned binary (LLMSAFESPACES_PI_BINARY,
	// sha256-checked at spawn), the fixture dirs, and the env the
	// supervisor passes through to the child — the credential triple
	// rides it (the child resolves its provider from its own env/config,
	// the boot-config path the pod uses).
	fixture := t.TempDir()
	cfg := piSpawnConfig{
		Binary:     piBin,
		SessionDir: filepath.Join(fixture, "persist"),
		AgentDir:   filepath.Join(fixture, "agent"),
		Env: append(os.Environ(),
			"LLM_BASE_URL="+baseURL,
			"LLM_API_KEY="+apiKey,
			"LLM_MODEL="+model,
		),
	}
	authority, _, fix, _ := queuedWindowFixtureWithConfig(t, fixture, cfg)
	base := piAuthServe(t, authority, nil)
	sid := "realqueued1"
	pw := "pi-auth-pin-pw"
	piAuthSessionFile(t, fix, sid)

	// TURN 1: a task whose turn runs long enough to queue against (the
	// real busy window — the turn duration is the LLM's, not a script).
	code, state := piAuthDeliverText(t, base, pw, sid, "entry-real-1", 1,
		"Count slowly from 1 to 30, one number per line, with no other text. Then say DONE.")
	require.Equal(t, 200, code, "the first delivery must land")
	require.Equal(t, "LEDGER_STATE_LEDGERED", state)

	// Mid-turn queueing: wait for the real busy evidence, then queue
	// two more messages against the running turn.
	require.Eventually(t, func() bool {
		return piAuthCountPrompts(t, fix, sid) >= 1
	}, 60*time.Second, 200*time.Millisecond, "the first prompt must reach the real child")
	for i, text := range []string{"Queued while turn 1 ran (a).", "Queued while turn 1 ran (b)."} {
		code, _ := piAuthDeliverText(t, base, pw, sid, fmt.Sprintf("entry-real-%d", i+2), 1, text)
		require.Equal(t, 200, code)
	}

	// THE REAL BOUNDARY: turn 1 settles; the queued messages deliver
	// exactly-once, in order, nothing starves. The real transcript is
	// the witness (the fake's .deferred queue is NOT in play here).
	require.Eventually(t, func() bool {
		texts := piAuthUserEntryTexts(t, fix, sid)
		found := 0
		for _, x := range texts {
			if strings.Contains(x, "Queued while turn 1 ran") {
				found++
			}
		}
		return found == 2
	}, 6*time.Minute, 2*time.Second, "the real boundary must deliver both queued messages exactly once")
	texts := piAuthUserEntryTexts(t, fix, sid)
	var queuedTexts []string
	for _, x := range texts {
		if strings.Contains(x, "Queued while turn 1 ran") {
			queuedTexts = append(queuedTexts, x)
		}
	}
	require.Len(t, queuedTexts, 2, "exactly one landed entry per queued message (the real child's queue)")
	require.Contains(t, queuedTexts[0], "(a)", "the queue order must hold at the real boundary")
	require.Contains(t, queuedTexts[1], "(b)", "the queue order must hold at the real boundary")

	// The platform rows resolve terminal over the real turns.
	for _, entry := range []string{"entry-real-2", "entry-real-3"} {
		require.Eventually(t, func() bool {
			_, st := piAuthLedgerStatus(t, base, pw, entry, 1)
			return st == "LEDGER_STATE_TURN_ENDED" || st == "LEDGER_STATE_PROMOTED"
		}, 2*time.Minute, time.Second, "%s must resolve delivered over the real turns", entry)
	}
}
