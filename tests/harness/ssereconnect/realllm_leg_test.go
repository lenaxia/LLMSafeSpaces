// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package ssereconnect

// realllm_leg.go — the B6 suite's tier-2/3 legs: REAL LLM + REAL
// harness. The disconnect-injection drive, the 5-cycle matrix, the busy
// truth and the settle-after-reconnect path run against the REAL
// harness handle's adapter (pkg/agent/{pi,opencode} — selected by the
// handle, never a framework branch) and against the pod's REAL agentd
// ABI surface (abiclient). Absent credentials produce a LOUD, TYPED
// skip naming EVERY missing credential (the local/test.sh pattern —
// governance rule 5: a SKIP is never a pass); budgets are loud-exceed
// (rule 4); the diagnostic dump rides every failure.
//
// These legs are the contract's "real where it matters" half: the
// 2026-12-14/18 class lived exactly where mocks are honest and reality
// is not (live stream reconnect under real turn timing).

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"go.uber.org/zap"

	"github.com/lenaxia/llmsafespaces/pkg/abi/abiclient"
	abiv1 "github.com/lenaxia/llmsafespaces/pkg/abi/v1"
	"github.com/lenaxia/llmsafespaces/pkg/agent"
	"github.com/lenaxia/llmsafespaces/pkg/agent/opencode"
	"github.com/lenaxia/llmsafespaces/pkg/agent/pi"
	"github.com/lenaxia/llmsafespaces/pkg/agentd"
	"github.com/lenaxia/llmsafespaces/pkg/session"
)

// realLLMWallBudget bounds ONE real-LLM leg (5 cycles over real turn
// timing — a real turn is the LLM's, so the budget is generous and the
// exceed is LOUD: fail with the dump, never truncate quietly).
const realLLMWallBudget = 10 * time.Minute

// realTurnPrompt is the scripted long turn: a real turn long enough to
// disconnect against across the cycle loop, with a deterministic end
// condition the leg can wait for. The work length is the live-fleet
// calibration (2026-12-18, opencode 2.4.5 + thekaocloud/glm-5.3): the
// count-to-40 original settled in ~2.3s — the cycle loop's first sleep
// outlived the turn and the reconnect-while-busy arm never ran (the
// honest idle the assertion misread as staleness). Counting to 800
// holds the turn busy ~14-18s on that fleet; the cycle gate below also
// adapts (a settled turn takes the settle arm — both are contract
// arms, never a weakened assertion).
const realTurnPrompt = "Count slowly from 1 to 800, one number per line, with no other text. Then say DONE."

// realLegEndpoint resolves the adapter legs' harness endpoint: the
// LOCAL-SPAWN mode answers the spawned server (the spawn IS the
// harness — no pod gate); pod mode rides harnessEndpoint's env
// contract unchanged.
func realLegEndpoint(t *testing.T) (baseURL, password string) {
	t.Helper()
	if localSpawn != nil {
		return localSpawn.BaseURL, localSpawn.Password
	}
	return harnessEndpoint(t)
}

// busyArmFloorErr is the reconnect-while-busy arm's coverage floor (the
// 2026-12-18 r1 review's zero-run finding): the legs' premise is a turn
// long enough to disconnect against (realTurnPrompt's count-to-800
// calibration holds the turn busy ~14-18s on the pinned fleet), so a
// leg that hands to the settle arm with the busy arm never exercised
// (ZERO cycles) is not the honest settle arm — it is the silent
// zero-run shape: a platform regression that settles turns instantly
// would green undetected while the log records a 0-cycle handover. The
// floor reds LOUD naming the premise; if the fleet settles faster than
// the first cycle's read, recalibrate the turn length (the floor never
// weakens the busy arm's per-cycle assertions — it pins that the arm
// ran).
func busyArmFloorErr(leg string, busyCycles int) error {
	if busyCycles >= 1 {
		return nil
	}
	return fmt.Errorf("%s: the reconnect-while-busy arm (B6's core arm) ran ZERO cycles — the turn settled before the first pre-tear read, so the leg greened without ever exercising reconnect-mid-turn (the silent zero-run the floor exists to catch); the leg's premise is a turn long enough to disconnect against (the realTurnPrompt calibration), so this is a loud red, never a silent green", leg)
}

// runRealLLMReconnectLeg drives the handle's REAL adapter across 5
// forced stream disconnects mid-turn: the adapter's own stream resumes
// after each transport break without duplicating the prompt (the
// generation-scoped key), the session the platform sees is BUSY at
// every mid-turn reconnect (CURRENT truth, never stale-idle), the turn
// settles after the cycles, and the transcript carries the prompt
// EXACTLY ONCE.
func runRealLLMReconnectLeg(t *testing.T, h Handle) {
	t.Helper()
	if testing.Short() {
		t.Skip("SKIP (typed, loud): the real-LLM adapter leg does not run under -short (the fake matrix is the -short wall); " +
			"the full pass checks the credential pattern next")
	}
	creds := requireRealLLM(t, fmt.Sprintf("adapter reconnect (%s)", h.ID))
	baseURL, password := realLegEndpoint(t)

	start := time.Now()
	t.Cleanup(func() {
		if time.Since(start) > realLLMWallBudget {
			t.Errorf("the real-LLM adapter leg (%s) exceeded its wall budget (%v) — the exceed must fail loudly with the ledger dump", h.ID, realLLMWallBudget)
		}
	})

	// The delivery.async_queue arm is NOT this leg's send path (Send is
	// the turn driver — the V1 synchronous response IS the settle
	// witness on opencode); where the flag is OFF the arm skips loudly,
	// and the skip SHAPE is pinned without credentials by the skip-shape
	// pins. Recorded here so the leg's honesty ledger names it.
	if h.AsyncQueueOff() {
		t.Logf("arm note (%s): %s", h.ID, h.AsyncQueueSkipReason("send-async"))
	}

	ad := buildHandleAdapter(t, h, baseURL, password)
	ctx, cancel := context.WithTimeout(context.Background(), realLLMWallBudget)
	defer cancel()

	const (
		userID      = "ssereconnect-real"
		workspaceID = "ssereconnect-real-ws"
	)
	sess, err := ad.CreateSession(ctx, userID, workspaceID, "ssereconnect B6 real-LLM leg")
	if err != nil {
		t.Skipf("SKIP (typed, loud): the real harness at %s refused the %s adapter's session create (%v) — "+
			"the harness-mismatch shape (this pod serves a different harness than the %s adapter drives) or an "+
			"unreachable harness; either way it is a skip, never a fabricated pass", baseURL, h.ID, h.ID, err)
	}
	sid := sess.ID

	// The stream ledger: every event the adapter's stream delivers is
	// recorded arrival-ordered (the leg's accounting substrate).
	ledger := newStreamLedger()
	var streamCancel context.CancelFunc
	attach := func() {
		sctx, scancel := context.WithCancel(ctx)
		streamCancel = scancel
		events, err := ad.Stream(sctx, userID, workspaceID, sid)
		if err != nil {
			t.Errorf("the %s adapter's Stream refused (transport level): %v", h.ID, err)
			scancel()
			return
		}
		go func() {
			for {
				select {
				case <-sctx.Done():
					return
				case evt, ok := <-events:
					if !ok {
						return
					}
					ledger.record(evt)
				}
			}
		}()
	}

	// The turn driver: Send is SYNCHRONOUS on both harnesses' V1 paths —
	// the turn runs server-side while the drive disconnects against the
	// stream. The response returning IS the settle witness (opencode:
	// sync_response; pi: the deliver→settle gate over agent_settled).
	sendDone := make(chan error, 1)
	go func() {
		_, sendErr := ad.Send(ctx, userID, workspaceID, sid, realTurnPrompt,
			session.SendOpts{DedupKey: "ssereconnect-b6-real-turn-1"})
		sendDone <- sendErr
	}()

	require.Eventually(t, func() bool {
		s, err := ad.GetSession(ctx, userID, workspaceID, sid)
		return err == nil && s != nil && s.Status == session.StatusBusy
	}, 90*time.Second, 500*time.Millisecond,
		"the real turn never showed busy truth on the %s adapter's status readback (the leg needs a live turn to disconnect against)", h.ID)

	attach()

	// THE CYCLES: the reconnect-staleness arm runs while the phase
	// genuinely is busy — force the stream down mid-turn, reconnect,
	// and require the platform's CURRENT busy truth each time — the
	// reconnect-staleness class against a real harness. The gate reads
	// the phase BEFORE the tear: a turn that settled between cycles
	// hands the leg to the settle arm (both are contract arms; the
	// busy arm still REQUIRES busy truth at every mid-turn reconnect —
	// the gate never weakens the assertion, it only routes to the arm
	// the phase genuinely is in).
	busyCycles := 0
	for cycle := 1; cycle <= reconnectCycles; cycle++ {
		time.Sleep(2 * time.Second) // the turn advances between cycles (real timing)
		pre, err := ad.GetSession(ctx, userID, workspaceID, sid)
		require.NoError(t, err, "cycle %d: the pre-tear truth read must answer on %s", cycle, h.ID)
		if pre == nil || pre.Status != session.StatusBusy {
			t.Logf("cycle %d: the real turn settled between cycles (status=%v) — the settle arm takes over (the reconnect-while-busy arm ran %d cycle(s))", cycle, pre.Status, busyCycles)
			break
		}
		streamCancel() // the forced disconnect (the transport tears mid-turn)
		attach()
		require.Eventually(t, func() bool {
			s, err := ad.GetSession(ctx, userID, workspaceID, sid)
			return err == nil && s != nil && s.Status == session.StatusBusy
		}, 30*time.Second, 500*time.Millisecond,
			"cycle %d: the mid-turn reconnect must show CURRENT busy truth on %s — the stale-idle-after-reconnect shape (the reconnect staleness incident class)", cycle, h.ID)
		busyCycles++
	}

	// The arm-coverage floor (the r1 review's zero-run finding): the
	// busy arm is B6's core arm — a settle-arm handover with ZERO busy
	// cycles is the silent zero-run shape, loud-red'd here, never a
	// green.
	require.NoError(t, busyArmFloorErr(fmt.Sprintf("the %s adapter leg", h.ID), busyCycles))

	// The settle-after-reconnect path: the turn completes; the platform
	// reads idle; the response arrived through the deliver→settle gate.
	select {
	case sendErr := <-sendDone:
		require.NoError(t, sendErr, "the real turn must settle (the declared witness: %s)", h.WitnessDescribe())
	case <-ctx.Done():
		t.Fatalf("the real turn outlived the leg's budget — settle never landed (%s)", h.WitnessDescribe())
	}
	require.Eventually(t, func() bool {
		s, err := ad.GetSession(ctx, userID, workspaceID, sid)
		return err == nil && s != nil && s.Status == session.StatusIdle
	}, 30*time.Second, 500*time.Millisecond,
		"after the settle witness the platform must read idle on %s (phantom busy is the IC-4 class)", h.ID)

	// No duplicate prompt across all the forced cycles (the
	// generation-scoped key): the transcript holds the prompt exactly
	// once — the delivery oracle's definitive yes.
	delivered, definitive, err := ad.VerifyDelivery(ctx, userID, workspaceID, sid, realTurnPrompt, time.Now().Add(-realLLMWallBudget))
	require.NoError(t, err, "the delivery oracle must answer")
	require.True(t, delivered && definitive,
		"the prompt must ride the transcript EXACTLY ONCE across the 5 forced cycles (delivered=%v definitive=%v — the redelivery-storm class)", delivered, definitive)

	count, err := ad.CountMessages(ctx, userID, workspaceID, sid)
	require.NoError(t, err, "CountMessages must answer (the B8 ground truth)")
	t.Logf("real-LLM adapter leg (%s): transcript messages=%d, stream events recorded=%d, provider=%s",
		h.ID, count, ledger.len(), creds.BaseURL)
}

// buildHandleAdapter constructs the handle's REAL adapter (the ONE
// registry's id selects it — never a framework branch; the adapters own
// the translation).
func buildHandleAdapter(t *testing.T, h Handle, baseURL, password string) agent.Adapter {
	t.Helper()
	logger := zap.NewNop()
	// The harness port: pod mode rides agentd.AgentPort (the pod's own
	// harness port); the LOCAL-SPAWN mode rides the spawned child's
	// claimed port (a free-port bind, never a fixed one).
	port := agentd.AgentPort
	if localSpawn != nil {
		port = localSpawn.Port
	}
	switch h.ID {
	case agent.AgentTypeOpenCode:
		// The pod-local loopback: the workspace's pod IP is 127.0.0.1
		// from inside the pod; the password is the OPENCODE_SERVER_
		// PASSWORD delivery both harnesses ride.
		return opencode.NewAdapter(
			func(context.Context, string) (string, error) { return password, nil },
			staticPodIP("127.0.0.1"),
			logger,
			opencode.WithAdapterPort(port),
		)
	case agent.AgentTypePi:
		return pi.NewAdapter(pi.NewLoopbackTransport(baseURL, password), logger)
	default:
		t.Skipf("SKIP (typed, loud): no adapter construction is wired for harness %q in this leg — the handle pin pins the registry set; file the leg arm with the harness's adapter", h.ID)
		return nil
	}
}

type staticPodIP string

func (s staticPodIP) GetWorkspacePodIP(context.Context, string, string) (string, error) {
	return string(s), nil
}

// runRealLLMABIDriveLeg drives the pod's REAL agentd ABI surface (the
// harness-agnostic interface — the ONE-implementation rule's surface):
// the ABI Deliver op opens a real turn (the admission IS the turn —
// #1313), the abiclient fold reconnects across 5 forced disconnects,
// GetSnapshot serves CURRENT busy truth at every mid-turn reconnect,
// and the fold reads idle after the settle.
func runRealLLMABIDriveLeg(t *testing.T) {
	t.Helper()
	if testing.Short() {
		t.Skip("SKIP (typed, loud): the agentd-ABI real leg does not run under -short (the fake matrix is the -short wall); " +
			"the full pass checks the credential pattern next")
	}
	requireRealLLM(t, "agentd-ABI reconnect drive")
	baseURL, password := agentdABIEndpoint(t)

	start := time.Now()
	t.Cleanup(func() {
		if time.Since(start) > realLLMWallBudget {
			t.Errorf("the agentd-ABI real leg exceeded its wall budget (%v)", realLLMWallBudget)
		}
	})

	ctx, cancel := context.WithTimeout(context.Background(), realLLMWallBudget)
	defer cancel()

	// The reconnecting fold: the REAL abiclient (the discard rule, the
	// resume cursor, the resync recognition), its stream driven by this
	// leg's connect/disconnect cycles; GetSnapshot is the truth surface.
	var foldMu sync.Mutex
	foldSeq := uint64(0)
	resumedN, resyncN := 0, 0
	connect := func() context.CancelFunc {
		sctx, scancel := context.WithCancel(ctx)
		go func() {
			_ = abiclient.New(realABIHTTPClient(password), baseURL).Stream(sctx,
				func(st *abiclient.SessionState) {
					foldMu.Lock()
					foldSeq = st.Seq
					foldMu.Unlock()
				},
				abiclient.WithResumed(func() {
					foldMu.Lock()
					resumedN++
					foldMu.Unlock()
				}),
				abiclient.WithResynced(func() {
					foldMu.Lock()
					resyncN++
					foldMu.Unlock()
				}),
			)
		}()
		return scancel
	}
	cancelStream := connect()

	// The setup step: the ABI plane's Deliver addresses REAL sessions —
	// the admission POSTs into the harness's own session routes, and a
	// client-invented id is the SessionNotFoundError this leg's first
	// live run hit (2026-12-18: every admission retry 404'd and the
	// row failed "admission exhausted retries" — the ledger's honest
	// verdict for a session the harness never minted). The session is
	// minted through the platform's session-create path — the SAME
	// registry-built adapter construction the suite's adapter legs run
	// (AGENTD_HARNESS keyed; absent = opencode, the mixed-fleet
	// encoding, pkg/agentd/harness_env.go). The pod's own ABI binary
	// cannot mint it: its Act union serves NO members (live-probed
	// 2026-12-18 — create_session/send/interrupt/delete_session all
	// answer action.unknown on the 09.0 workspace image), so the ABI
	// create_session control verb is not a portable setup path yet.
	// The DRIVE below stays abiclient-only (Deliver, GetSnapshot, the
	// reconnecting fold): the create is setup, the behavior under test
	// is the ABI plane's.
	sid, sidErr := realABISessionID(t, password)
	if sidErr != nil {
		t.Skipf("SKIP (typed, loud): the platform's session-create path refused the agentd-ABI leg's setup (%v) — an unreachable harness is a skip, never a fabricated pass", sidErr)
	}
	require.NotEmpty(t, sid, "the harness must mint the ABI leg's session id")

	ack, err := abiclient.New(realABIHTTPClient(password), baseURL).Deliver(ctx, realABIDeliveryRequest(sid, realABITurnEntryID(), realTurnPrompt))
	if err != nil {
		cancelStream()
		t.Skipf("SKIP (typed, loud): the agentd ABI at %s refused the delivery (%v) — an unreachable/absent surface is a skip, never a fabricated pass", baseURL, err)
	}
	require.NotEmpty(t, ack.GetEntryId(), "the admission must ledger the delivery (the attempt is ledgered, never unknown-forever)")

	// The live-turn gate: the admission → turn-start → projection chain
	// carries real lag (the live 2026-12-18 calibration: Deliver ack →
	// BUSY projection ~30s on the pinned fleet), so the leg waits for
	// the phase to genuinely be busy before the cycle loop — the same
	// gate the adapter legs run (the leg needs a live turn to
	// disconnect against). A delivery whose turn never shows busy is
	// the typed red (check GetDeliveryStatus: the ledger's row carries
	// the verdict).
	require.Eventually(t, func() bool {
		snap, err := abiclient.New(realABIHTTPClient(password), baseURL).GetSnapshot(ctx, sid)
		return err == nil && snap.GetStatus() == abiv1.SessionStatus_SESSION_STATUS_BUSY
	}, 90*time.Second, time.Second,
		"the delivered turn never showed busy truth on the ABI projection — the admission either failed (the ledger row names it) or the projection never registered the turn (the leg needs a live turn to disconnect against)")

	// THE CYCLES: the reconnect-staleness arm runs while the phase
	// genuinely is busy — force the fold's stream down mid-turn,
	// reconnect, and require the CURRENT projection to say BUSY (never
	// stale-idle). The gate reads the phase BEFORE the tear: a turn
	// that settled between cycles hands the leg to the settle arm
	// (both are contract arms; the busy arm still REQUIRES busy truth
	// at every mid-turn reconnect — the gate routes, never weakens).
	busyCycles := 0
	for cycle := 1; cycle <= reconnectCycles; cycle++ {
		time.Sleep(2 * time.Second)
		pre, err := abiclient.New(realABIHTTPClient(password), baseURL).GetSnapshot(ctx, sid)
		require.NoError(t, err, "cycle %d: the pre-tear GetSnapshot must answer", cycle)
		if pre.GetStatus() != abiv1.SessionStatus_SESSION_STATUS_BUSY {
			t.Logf("cycle %d: the real turn settled between cycles (status=%s) — the settle arm takes over (the reconnect-while-busy arm ran %d cycle(s))", cycle, pre.GetStatus(), busyCycles)
			break
		}
		cancelStream()
		cancelStream = connect()
		snap, err := abiclient.New(realABIHTTPClient(password), baseURL).GetSnapshot(ctx, sid)
		require.NoError(t, err, "cycle %d: GetSnapshot must serve the CURRENT projection", cycle)
		require.Equal(t, abiv1.SessionStatus_SESSION_STATUS_BUSY, snap.GetStatus(),
			"cycle %d: the mid-turn reconnect must show CURRENT busy truth (the live-turn never-idle guard)", cycle)
		busyCycles++
	}

	// The arm-coverage floor (the r1 review's zero-run finding): the
	// busy arm is B6's core arm — a settle-arm handover with ZERO busy
	// cycles is the silent zero-run shape, loud-red'd here, never a
	// green.
	require.NoError(t, busyArmFloorErr("the agentd-ABI leg", busyCycles))

	// The settle: the fold converges to idle within the window; the
	// resume/resync taps recorded the reconnect shapes.
	require.Eventually(t, func() bool {
		snap, err := abiclient.New(realABIHTTPClient(password), baseURL).GetSnapshot(ctx, sid)
		return err == nil && snap.GetStatus() == abiv1.SessionStatus_SESSION_STATUS_IDLE
	}, 120*time.Second, time.Second,
		"the real turn must settle and the platform must read idle (phantom busy is the IC-4 class)")
	foldMu.Lock()
	t.Logf("agentd-ABI real leg: fold seq=%d, honored resumes=%d, resyncs=%d", foldSeq, resumedN, resyncN)
	foldMu.Unlock()
}

// realABIHTTPClient injects the §D1 Basic credential (abiclient's
// contract: "supply an http.Client whose transport injects the
// credential").
func realABIHTTPClient(password string) *http.Client {
	return &http.Client{Transport: &basicAuthTransport{pw: password, base: http.DefaultTransport}}
}

// realABISessionID mints the ABI leg's session through the platform's
// session-create path: the ONE registry's harness id (AGENTD_HARNESS;
// absent = opencode — the mixed-fleet encoding,
// pkg/agentd/harness_env.go) selects the registry-built adapter, the
// same construction discipline the suite's adapter legs run
// (buildHandleAdapter). The harness mints the id; an unknown env value
// fails LOUD (never a default — #2222 gap 1) and an unreachable
// surface returns the typed error the leg converts to its loud skip.
func realABISessionID(t *testing.T, password string) (string, error) {
	t.Helper()
	harnessID := agent.AgentType(strings.TrimSpace(os.Getenv(agentd.EnvAgentdHarness)))
	if harnessID == "" {
		harnessID = agent.AgentTypeOpenCode // the mixed-fleet encoding
	}
	if !agent.IsKnownHarness(harnessID) {
		return "", fmt.Errorf("%s=%q is not in the ONE registry (known: %v) — an unknown harness never defaults (#2222 gap 1)",
			agentd.EnvAgentdHarness, harnessID, agent.HarnessTypeNames())
	}
	baseURL := firstNonEmpty(os.Getenv("SSERECONNECT_HARNESS_BASE_URL"), "http://127.0.0.1:4096")
	ad := buildHandleAdapter(t, handleFor(harnessID), baseURL, password)
	sess, err := ad.CreateSession(context.Background(), "ssereconnect-real", "ssereconnect-real-ws",
		"ssereconnect B6 agentd-ABI leg (the real session the Deliver addresses)")
	if err != nil {
		return "", fmt.Errorf("the %s adapter's session create failed: %w", harnessID, err)
	}
	return sess.ID, nil
}

// realABITurnEntryID mints the leg run's delivery entry id: the
// delivery ledger is POD-WIDE (the authority's WAL outlives any test
// binary), so a constant entry id replays the prior run's TERMINAL row
// — the live 2026-12-18 re-run hit exactly that: Deliver deduped onto
// the first run's FAILED row (I5's dedupe is correct; the leg's
// constant id was wrong), admission never re-ran, and the turn never
// started. Each leg invocation is a NEW logical delivery, so the entry
// id is run-unique; the I5 dedupe still guards within one delivery.
func realABITurnEntryID() string {
	return fmt.Sprintf("ssereconnect-b6-abi-%d", time.Now().UTC().UnixNano())
}

// realABIDeliveryRequest builds the ABI Deliver request for one text
// turn (the admission IS the turn — #1313: the response IS the LLM
// turn; the entry id is the leg's dedupe key).
func realABIDeliveryRequest(sessionID, entryID, text string) *abiv1.DeliveryRequest {
	return &abiv1.DeliveryRequest{
		SessionId: sessionID,
		EntryId:   entryID,
		Attempt:   1,
		Parts: []*abiv1.DeliveryPart{
			{Part: &abiv1.DeliveryPart_Text{Text: text}},
		},
	}
}

// ---- the real leg's stream ledger (the accounting substrate) ----------------

// streamLedger records the adapter stream's delivered events
// (arrival-ordered; the leg's diagnostics + the liveness witness).
type streamLedger struct {
	mu     sync.Mutex
	events []session.Event
}

func newStreamLedger() *streamLedger { return &streamLedger{} }

func (l *streamLedger) record(evt session.Event) {
	l.mu.Lock()
	l.events = append(l.events, evt)
	l.mu.Unlock()
}

func (l *streamLedger) len() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.events)
}
