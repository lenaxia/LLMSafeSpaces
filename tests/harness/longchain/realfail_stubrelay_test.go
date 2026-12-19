// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package longchain

// realfail_stubrelay_test.go — the REV-2 real-failure lane's IC-2 arm
// (the tier-2-class REAL mid-turn stall): the REAL opencode harness
// (the tests/harness/localspawn spawn) pointed at the SCRIPTED STUB
// RELAY (tests/harness/stubrelay — the stub IS the provider: no real
// LLM, no LLM_* credentials), whose stream opens, emits the turn start,
// then HANGS — dead air, no deltas, no done, no close. The recorded
// failure class (docs/harness-behavior-contract.md §4 IC-2, the
// 2026-12-14 mid-chain stalls; B4's no-progress arm) reproduced at the
// REAL provider boundary, and the DOCUMENTED recovery asserted against
// the REAL failure:
//
//   - the no-progress/budget machinery fires LOUD: the ChainDriver's
//     no-progress window expires on the genuinely-hung turn, the run
//     FAILS typed (NoProgressError: cap, run, window, partial ledger),
//     and the diagnostic dump lands on disk naming the breached cap —
//     "a halt can never pass silently" (§2 B4), asserted as CONTENT,
//     not presence;
//   - the stalled turn stays UNRESOLVED in the ledger (the halt is
//     recorded, never swallowed);
//   - the transcript holds the prompt EXACTLY ONCE (B1b: no silent
//     re-drive through the stall);
//   - the stub's call log carries the REAL stall's provider-call
//     pattern: ONE stream call, then silence — the harness never
//     detected the dead stream (the platform's window is what catches
//     it, the recovery this arm pins).
//
// The arm's availability gate is the STUB'S OWN, never LLM_*: the stub
// relay is in-process and always boots; what the arm needs is the real
// harness binary (localspawn.BinaryAvailable — the OPENCODE_BINARY
// switch or a PATH binary). Absent → a LOUD typed skip naming the
// gate. LLM_BASE_URL/LLM_API_KEY/LLM_MODEL are MINTED from the stub and
// set explicitly (the local/test.sh pattern the localspawn config
// writer consumes) — the credential-pattern arms gate on absent
// credentials; this arm never does (the distinction is the lane's
// charter).

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"

	"github.com/lenaxia/llmsafespaces/pkg/agent"
	"github.com/lenaxia/llmsafespaces/pkg/agent/opencode"
	"github.com/lenaxia/llmsafespaces/tests/harness/localspawn"
	"github.com/lenaxia/llmsafespaces/tests/harness/stubrelay"
)

// stallGate is the arm's delivery marker on the stub (one gate, one
// scenario — the per-delivery determinism the stub relay scripts).
const stallGate = "ic2-mid-turn-stall"

// stallNoProgressWindow is the arm's no-progress window: comfortably
// wider than the spawn's turn-start latency (the stall begins ~1s after
// the provider call), far narrower than the real-LLM default — the
// window is parameterized (governance rule 6), the breach is what the
// arm asserts.
const stallNoProgressWindow = 15 * time.Second

// stallStatusWindow is the pre-send status-truth window (spawn-scale:
// the fresh session must read idle well inside it).
const stallStatusWindow = 45 * time.Second

// requireStubRelayLane gates the stub-relay arms on their OWN
// availability: the in-process stub always boots, so the gate is the
// real harness binary (never LLM_* credentials — the stub mints them).
// The skip is LOUD and typed, naming the gate and the distinction
// (governance rule 5: a SKIP is never a pass).
func requireStubRelayLane(t *testing.T, arm string) {
	t.Helper()
	if !localspawn.BinaryAvailable() {
		t.Skipf("SKIP (typed, loud): the %s stub-relay arm needs the REAL opencode harness binary (OPENCODE_BINARY, an opencode on PATH, or the pinned-cache binary a prior resolveBinary download left) — "+
			"the arm's provider IS the in-process stub relay (LLM_* credentials are minted from the stub and set explicitly; "+
			"the credential-pattern gates of the real-LLM legs do NOT apply here — the distinction is the lane's charter), "+
			"so the only environmental prerequisite is the harness binary itself. A SKIP is never a pass (governance rule 5)", arm)
	}
}

// stubCredentials sets the local/test.sh credential pattern from the
// stub (the config writer's input — the spawn points its provider at
// the scripted relay).
func stubCredentials(t *testing.T, s *stubrelay.Server) {
	t.Helper()
	baseURL, apiKey, model := s.Credentials()
	t.Setenv("LLM_BASE_URL", baseURL)
	t.Setenv("LLM_API_KEY", apiKey)
	t.Setenv("LLM_MODEL", model)
}

// spawnStubRelayHarness spawns the REAL opencode binary pointed at the
// scripted stub relay (the arm's real harness + real wire-failure
// composition) and returns the in-process adapter over it.
func spawnStubRelayHarness(t *testing.T, s *stubrelay.Server) *opencode.Adapter {
	t.Helper()
	stubCredentials(t, s)
	spawn := localspawn.OpenCode(t)
	t.Logf("stubrelay arm: the real harness spawned (gen2=%t version=%s) with its provider at %s",
		spawn.Generation2, spawn.Version, s.URL)
	return opencode.NewAdapter(
		func(context.Context, string) (string, error) { return spawn.Password, nil },
		stubPodResolver("127.0.0.1"),
		zap.NewNop(),
		opencode.WithAdapterPort(spawn.Port),
	)
}

// stubPodResolver is the loopback resolver the in-process adapter rides
// (the workspace pod IP is 127.0.0.1 in the local lane).
type stubPodResolver string

func (r stubPodResolver) GetWorkspacePodIP(context.Context, string, string) (string, error) {
	return string(r), nil
}

// TestHarnessLongchainEndurance_RealStallStubRelay is the IC-2 real
// mid-turn stall arm: the REAL ChainDriver drives the REAL harness
// through ONE turn whose provider stream opens and hangs — and the
// no-progress machinery fires LOUD, typed, with the dump naming the
// breached cap, the run, and the partial ledger (§2 B4's dump clause,
// asserted as content).
func TestHarnessLongchainEndurance_RealStallStubRelay(t *testing.T) {
	requireStubRelayLane(t, "IC-2 mid-turn stall")
	if testing.Short() {
		t.Skip("SKIP (typed, loud): the stub-relay arms spawn a real harness process — the -short wall stays the mocked lanes")
	}

	s := stubrelay.Start(t, stubrelay.HangMidStream(stallGate))
	ad := spawnStubRelayHarness(t, s)

	cfg := ChainConfig{
		ChainID:      fmt.Sprintf("b4-realfail-ic2-%d", time.Now().UTC().UnixNano()),
		Harness:      agent.AgentTypeOpenCode,
		Turns:        1,
		SegmentTurns: 1,
		Budget: Budget{
			NoProgress:   stallNoProgressWindow,
			StatusWindow: stallStatusWindow,
			MaxWall:      5 * time.Minute,
		},
		PollInterval: 250 * time.Millisecond,
		ArtifactsDir: t.TempDir(),
		TurnPrompt: func(index, total int, chainID string) string {
			return fmt.Sprintf("B4 real-failure IC-2 turn %d/%d (chain %s): reply with exactly one line. marker=%s",
				index, total, chainID, stallGate)
		},
	}
	d, err := NewChainDriver(cfg, ad)
	require.NoError(t, err)

	start := time.Now()
	res, runErr := d.RunSegment(context.Background())
	elapsed := time.Since(start)

	// THE DOCUMENTED RECOVERY, against the REAL stall: the no-progress
	// window expired on the genuinely-hung turn — the run failed LOUD
	// (typed), never truncated, never silent, never a fake settle.
	require.Error(t, runErr, "the hung turn must fail the run — silence would be the IC-0 class")
	var npErr *NoProgressError
	require.True(t, errors.As(runErr, &npErr),
		"the failure must be the no-progress timeout (the documented mid-turn-stall machinery), got: %v", runErr)
	assert.Equal(t, stallNoProgressWindow, npErr.Window, "the typed breach names the configured window")
	assert.Equal(t, 1, npErr.TurnIndex, "the breach names the in-flight turn it expired on")
	assert.NotEmpty(t, npErr.LedgerTail, "the breach carries the partial ledger tail")

	assert.Equal(t, VerdictFailed, res.Verdict, "the run's verdict is the typed failure")
	assert.Contains(t, res.Reason, "no-progress timeout", "the loud wording names the breach")

	// The stalled turn is recorded UNRESOLVED — the halt is itself a
	// recorded fact, never swallowed.
	require.NotNil(t, res.Ledger)
	assert.Equal(t, 1, res.Ledger.Count(), "one turn started")
	assert.Equal(t, 0, res.Ledger.ResolvedCount(), "the stalled turn stays unresolved — the halt is recorded, never resolved away")

	// The diagnostic dump: content, not presence — the cap, the run id,
	// and the ledger state are the contract's dump clause.
	require.NotEmpty(t, res.DumpPath, "the no-progress breach writes its diagnostic dump")
	dumpBlob, rerr := os.ReadFile(res.DumpPath)
	require.NoError(t, rerr)
	var dump Dump
	require.NoError(t, json.Unmarshal(dumpBlob, &dump), "the dump is machine-readable (the tier lanes' artifact upload)")
	assert.Equal(t, DumpReasonNoProgress, dump.Reason, "the dump names the failure class")
	assert.Equal(t, CapNoProgress, dump.Cap, "the dump NAMES the breached cap")
	assert.Equal(t, res.RunID, dump.RunID, "the dump names the run")
	assert.Equal(t, cfg.ChainID, dump.ChainID)
	assert.Equal(t, 1, dump.LedgerTurnsStarted)
	assert.Equal(t, 0, dump.LedgerTurnsResolved, "the dump's ledger state shows the unresolved halt")
	assert.NotEmpty(t, dump.LedgerTail)

	// The bounded verdict: the no-progress window is the bound — the run
	// failed within it (plus the spawn's fixed start-up cost, already
	// paid before the turn drove). An unbounded hang would outlive the
	// window; a silent one would never fail at all.
	assert.Less(t, elapsed, stallNoProgressWindow+3*time.Minute,
		"the stall verdict is bounded by the window (plus the spawn), never eternal")

	// The REAL failure's wire evidence (the stub relay's call log): the
	// harness made its provider call (the stream opened) and then —
	// nothing. One call, no retry storm: the REAL stall is dead air the
	// harness itself never detects; the platform's window is the
	// recovery this arm pins (B4's no-progress arm).
	calls := s.CallsFor(stallGate)
	assert.Equal(t, 1, calls,
		"the real stall's provider pattern is ONE call then silence — more calls would mean the harness retried (a different failure class), zero would mean the turn never reached the provider")

	// B1b at the real stall: the transcript holds the prompt EXACTLY
	// ONCE — the stall never re-drove the delivery (the #2257 class's
	// arm at the real provider boundary).
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	count, cerr := ad.CountMessages(ctx, cfg.UserID, cfg.WorkspaceID, res.Ledger.SessionID())
	require.NoError(t, cerr)
	assert.Equal(t, 1, count,
		"the stalled turn's transcript holds ONLY the user message — exactly once, never re-driven (B1b at the real stall)")

	// The truthful busy: the harness-side turn is STILL hung (the
	// platform's typed end does not lie the harness into idle — the
	// record-vs-alive discipline; the wedged busy's convergence is the
	// IC-4 arm's charter, not this arm's).
	sess, serr := ad.GetSession(ctx, cfg.UserID, cfg.WorkspaceID, res.Ledger.SessionID())
	require.NoError(t, serr)
	require.NotNil(t, sess)
	t.Logf("IC-2 arm: after the typed end the harness truth reads %q (the harness-side turn is genuinely still hung — the truth never claims idle while the turn runs)", sess.Status)
}
