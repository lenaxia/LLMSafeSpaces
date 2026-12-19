// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package statusprop

// realfail_stubrelay_test.go — the REV-2 real-failure lane's IC-4 arm
// (the tier-2-class REAL wedged busy): the REAL opencode harness (the
// tests/harness/localspawn spawn) pointed at the SCRIPTED STUB RELAY
// (tests/harness/stubrelay — the stub IS the provider: no real LLM, no
// LLM_* credentials), whose stream STAYS OPEN FOREVER — alive with
// keepalives, never a delta, never a done. The recorded failure class
// (docs/harness-behavior-contract.md §4 IC-4, the wedged busy-state;
// B3's pinned class) reproduced at the REAL provider boundary, and the
// documented recovery asserted against the REAL wedge:
//
//   - the wedge is genuinely busy: the adapter's status readback reads
//     BUSY continuously across the sampled window (the truth plane
//     matches the harness's ACTUAL phase — a real turn in flight, never
//     a phantom, never a false idle; B3's L1 arm at the real wedge);
//   - the caller's bounded budget ends the turn TYPED (never silence,
//     never a settled empty — the drive budget is the bound the
//     contract gives every send: §2 B1 bounds);
//   - the documented lever converges the wedge: the force-path abort
//     (the #1342 interrupt — the wedged-turn lever the platform's
//     ladder drives) ends the harness-side turn, and the truth folds to
//     IDLE within the bounded convergence window — bounded, loud, never
//     a silent eternal busy (B3's interface assertion: "a harness
//     process death mid-turn produces idle-or-error truth ... never
//     latched busy"; the abort is the alive-turn member of that class);
//   - the transcript holds the prompt EXACTLY ONCE (B1b: no silent
//     re-drive through the wedge);
//   - the stub's call log carries the wedge's provider-call pattern:
//     ONE stream call, held open — the harness never re-called.
//
// The arm's availability gate is the STUB'S OWN (the in-process stub
// always boots; the gate is the real harness binary —
// localspawn.BinaryAvailable), never LLM_* credentials: the stub mints
// them and sets the local/test.sh pattern explicitly. The
// credential-pattern gates of the real-LLM legs do NOT apply here — the
// distinction is the lane's charter.

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"

	"github.com/lenaxia/llmsafespaces/pkg/agent/opencode"
	"github.com/lenaxia/llmsafespaces/pkg/session"
	"github.com/lenaxia/llmsafespaces/tests/harness/localspawn"
	"github.com/lenaxia/llmsafespaces/tests/harness/stubrelay"
)

// wedgeGate is the arm's delivery marker on the stub.
const wedgeGate = "ic4-wedged-busy"

// wedgeDriveBudget is the drive's bound: the caller's budget the
// contract gives every send (§2 B1 bounds). The wedge outlives it by
// construction — the typed end is the arm's middle assertion.
const wedgeDriveBudget = 12 * time.Second

// wedgeConvergenceWindow bounds the abort lever's convergence (the
// documented ladder's verdict must land well inside it — V1 measured
// idle-within-3s; the window is spawn-scale generous).
const wedgeConvergenceWindow = 30 * time.Second

// requireStubRelayLane gates the stub-relay arms on their OWN
// availability (the real harness binary — never LLM_* credentials; the
// stub mints them).
func requireStubRelayLane(t *testing.T, arm string) {
	t.Helper()
	if !localspawn.BinaryAvailable() {
		t.Skipf("SKIP (typed, loud): the %s stub-relay arm needs the REAL opencode harness binary (OPENCODE_BINARY, an opencode on PATH, or the pinned-cache binary a prior resolveBinary download left) — "+
			"the arm's provider IS the in-process stub relay (LLM_* credentials are minted from the stub and set explicitly; "+
			"the credential-pattern gates of the real-LLM legs do NOT apply here), "+
			"so the only environmental prerequisite is the harness binary itself. A SKIP is never a pass (governance rule 5)", arm)
	}
}

// spawnStubRelayHarness spawns the REAL opencode binary pointed at the
// scripted stub relay and returns the in-process adapter over it.
func spawnStubRelayHarness(t *testing.T, s *stubrelay.Server) *opencode.Adapter {
	t.Helper()
	baseURL, apiKey, model := s.Credentials()
	t.Setenv("LLM_BASE_URL", baseURL)
	t.Setenv("LLM_API_KEY", apiKey)
	t.Setenv("LLM_MODEL", model)
	spawn := localspawn.OpenCode(t)
	t.Logf("stubrelay arm: the real harness spawned (gen2=%t version=%s) with its provider at %s",
		spawn.Generation2, spawn.Version, s.URL)
	return opencode.NewAdapter(
		func(context.Context, string) (string, error) { return spawn.Password, nil },
		wedgePodResolver("127.0.0.1"),
		zap.NewNop(),
		opencode.WithAdapterPort(spawn.Port),
	)
}

type wedgePodResolver string

func (r wedgePodResolver) GetWorkspacePodIP(context.Context, string, string) (string, error) {
	return string(r), nil
}

// TestHarnessStatusPropagationEdges_RealWedgeStubRelay is the IC-4 real
// wedged-busy arm: a REAL turn whose provider stream never settles —
// the truth plane stays honest (busy during, typed at the budget, idle
// after the documented abort lever) and nothing latches.
func TestHarnessStatusPropagationEdges_RealWedgeStubRelay(t *testing.T) {
	requireStubRelayLane(t, "IC-4 wedged busy")
	if testing.Short() {
		t.Skip("SKIP (typed, loud): the stub-relay arms spawn a real harness process — the -short wall stays the mocked lanes")
	}

	s := stubrelay.Start(t, stubrelay.HoldOpen(wedgeGate))
	ad := spawnStubRelayHarness(t, s)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	const (
		userID = "statusprop-realfail"
		wsID   = "ws-statusprop-realfail"
	)
	sess, err := ad.CreateSession(ctx, userID, wsID, "the IC-4 real wedged-busy arm")
	require.NoError(t, err, "the real harness must mint the arm's session")
	sid := sess.ID

	// The drive: the send that will wedge, bounded by the DRIVE BUDGET
	// (the send carries the bound — the contract's bound for every send;
	// the typed end is the ctx deadline landing on the wedged turn).
	sendCtx, sendCancel := context.WithTimeout(context.Background(), wedgeDriveBudget)
	defer sendCancel()
	sendDone := make(chan error, 1)
	go func() {
		_, sendErr := ad.Send(sendCtx, userID, wsID, sid,
			fmt.Sprintf("Reply with exactly one line. marker=%s", wedgeGate),
			session.SendOpts{DedupKey: "ic4-wedge-turn-1"})
		sendDone <- sendErr
	}()

	// THE WEDGE IS GENUINELY BUSY: the truth plane reads BUSY while the
	// turn is actually in flight (the busy truth lands within the
	// bounded propagation window, then HOLDS across repeated samples —
	// a real turn, never a phantom, never a false idle).
	require.Eventually(t, func() bool {
		sctx, scancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer scancel()
		cur, err := ad.GetSession(sctx, userID, wsID, sid)
		return err == nil && cur != nil && cur.Status == session.StatusBusy
	}, 30*time.Second, 250*time.Millisecond,
		"the wedged turn's busy truth must land on the adapter's readback within the propagation window (B3's L1 arm)")
	busySamples := 0
	sampleDeadline := time.Now().Add(wedgeDriveBudget - 2*time.Second)
	for time.Now().Before(sampleDeadline) {
		sctx, scancel := context.WithTimeout(context.Background(), 10*time.Second)
		cur, err := ad.GetSession(sctx, userID, wsID, sid)
		scancel()
		if err == nil && cur != nil {
			require.Equal(t, session.StatusBusy, cur.Status,
				"the truth plane must read BUSY for the whole wedge — a false idle mid-turn is the D9 divergence class")
			busySamples++
		}
		time.Sleep(500 * time.Millisecond)
	}
	assert.GreaterOrEqual(t, busySamples, 5,
		"the wedge's busy truth must be sampled repeatedly (a single sample could straddle the turn's start)")

	// THE TYPED END: the drive budget ends the wedged turn TYPED —
	// never silence, never a settled empty turn (the wedged busy's
	// documented bound at the drive surface).
	select {
	case sendErr := <-sendDone:
		require.Error(t, sendErr,
			"the wedged turn must end TYPED at the drive budget — a nil error would mean the wedge settled (the failure class was not reproduced)")
		t.Logf("IC-4 arm: the wedged turn ended typed at the budget: %v", sendErr)
	case <-time.After(wedgeDriveBudget + 30*time.Second):
		t.Fatal("the wedged send outlived its budget in silence — the IC-0 class (never a typed end, never a settle)")
	}

	// THE DOCUMENTED LEVER CONVERGES THE WEDGE: the force-path abort
	// (the #1342 interrupt — the wedged-turn lever the platform's
	// ladder drives) ends the harness-side turn, and the truth folds to
	// IDLE within the bounded window — never a latched busy.
	abortCtx, abortCancel := context.WithTimeout(context.Background(), wedgeConvergenceWindow)
	defer abortCancel()
	require.NoError(t, ad.Abort(abortCtx, userID, wsID, sid),
		"the documented wedged-turn lever (the abort/interrupt) must accept the wedged session")
	require.Eventually(t, func() bool {
		sctx, scancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer scancel()
		cur, err := ad.GetSession(sctx, userID, wsID, sid)
		return err == nil && cur != nil && cur.Status == session.StatusIdle
	}, wedgeConvergenceWindow, 500*time.Millisecond,
		"after the documented abort the truth must converge to IDLE within the bounded window — a latched busy is the IC-4 class this arm pins")

	// B1b at the real wedge: the transcript holds the prompt EXACTLY
	// ONCE — the wedge never re-drove the delivery.
	delivered, definitive, derr := ad.VerifyDelivery(ctx, userID, wsID, sid,
		fmt.Sprintf("Reply with exactly one line. marker=%s", wedgeGate), time.Now().Add(-10*time.Minute))
	require.NoError(t, derr, "the delivery oracle must answer")
	assert.True(t, delivered && definitive,
		"the prompt must ride the transcript EXACTLY ONCE through the wedge (delivered=%v definitive=%v — B1b, the #2257 class)", delivered, definitive)

	// The wedge's provider-call pattern: ONE stream call, held open —
	// the harness never re-called (the wedge is a hold, not a retry
	// storm; a second call would be a different failure class).
	assert.Equal(t, 1, s.CallsFor(wedgeGate),
		"the wedged busy's provider pattern is ONE held-open stream call")
}
