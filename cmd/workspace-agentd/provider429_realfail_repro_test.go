// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

// provider429_realfail_repro_test.go — the REV-2 real-failure lane's
// IC-1 arm: the 2026-12-13 zero-part-turn incident reproduced for REAL
// at the L2 admission plane, in-process (the newWiringEnv precedent:
// the platform machinery stays in-process — the REAL sessionstate
// authority, the REAL delivery ledger, the REAL opencodeAdmitter and
// opencodeStoreReader — with the REAL spawned opencode harness (the
// tests/harness/localspawn spawn) pointed at the SCRIPTED STUB RELAY
// (tests/harness/stubrelay — the stub IS the provider: no real LLM, no
// LLM_* credentials).
//
// The recorded failure: provider-capacity 429s surfaced as EMPTY turns
// — four completed-empty assistant turns with clean stop reasons while
// the sidecar carried the verbatim 429. The arm drives the REAL wire
// through TWO scripted postures and asserts the documented recovery
// against each:
//
//   posture RECOVERY (the burst within the harness's own retry reach —
//   one 429, then success):
//     - the turn SETTLES with content (the graceful retry's land —
//       B1's settle arm at the real wire);
//     - the stub's call log carries the harness's own re-issue (the
//       429 + the retry — the retried-provider-call evidence);
//     - the delivery ledger row resolves ADMITTED-or-later (B1c: the
//       attempt is ledgered terminal-ish, never unknown-forever);
//     - the prompt rides the transcript EXACTLY ONCE (B1b).
//
//   posture WALL (the burst exceeds every retry — a persistent 429
//   wall):
//     - the harness's own retry loop keeps re-issuing (the stub's call
//       log grows — the recorded sidecar evidence's real face);
//     - the assistant record on the durable store is the incident's
//       EXACT shape — content:[] with the VERBATIM 429 riding the
//       record's retry error (the "verbatim 429 visible only in the
//       sidecar" arm, captured on the real wire) — NEVER a completed-
//       empty turn with a clean stop (B2's never-completed-empty rule
//       at the real wire);
//     - the row stays ADMITTED (B1c: no unknown-forever, no re-drive
//       storm — the ladder's single admission holds);
//     - the prompt rides the transcript EXACTLY ONCE (B1b: no silent
//       re-drive through the retry storm — the #2257 arm);
//     - the documented lever (the #1342 force-path interrupt — the
//       wedged-turn lever) ENDS the harness-side turn, and the truth
//       converges idle within the bounded window (B3: bounded, loud,
//       never a silent eternal busy).
//
// The arm's availability gate is the STUB'S OWN (the in-process stub
// always boots; the gate is the real harness binary —
// localspawn.BinaryAvailable), never LLM_* credentials: the stub mints
// them and sets the local/test.sh pattern explicitly. The
// credential-pattern gates of the real-LLM legs do NOT apply here — the
// distinction is the lane's charter.

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"

	"github.com/lenaxia/llmsafespaces/cmd/workspace-agentd/sessionstate"
	abiv1 "github.com/lenaxia/llmsafespaces/pkg/abi/v1"
	abiconnect "github.com/lenaxia/llmsafespaces/pkg/abi/v1/abiconnect"
	"github.com/lenaxia/llmsafespaces/pkg/agent/opencode"
	"github.com/lenaxia/llmsafespaces/pkg/session"
	"github.com/lenaxia/llmsafespaces/tests/harness/localspawn"
	"github.com/lenaxia/llmsafespaces/tests/harness/stubrelay"
)

// The arm's gates (the delivery markers the stub scripts against).
const (
	real429RecoveryGate = "ic1-429-recovery"
	real429WallGate     = "ic1-429-wall"
)

// real429Verbatim is the incident's verbatim provider text (the
// recorded shape; the bare form — the bounded-backoff class, no
// instructed interval — keeps the arm's wall bounded).
const real429Verbatim = `429 "No deployments available for selected model. Passed model=stub-model"`

// TestAdmissionReal429StubRelay is the IC-1 real arm (the TestAdmission
// prefix rides the tier-1 battery's admission-family selector): the
// REAL harness + the REAL admission stack against the recorded
// provider-429 shapes, both postures, one spawn.
func TestAdmissionReal429StubRelay(t *testing.T) {
	if testing.Short() {
		t.Skip("SKIP (typed, loud): the stub-relay arms spawn a real harness process — the -short wall stays the mocked lanes")
	}
	if !localspawn.BinaryAvailable() {
		t.Skipf("SKIP (typed, loud): the IC-1 stub-relay arm needs the REAL opencode harness binary (OPENCODE_BINARY or an opencode on PATH) — " +
			"the arm's provider IS the in-process stub relay (LLM_* credentials are minted from the stub and set explicitly; " +
			"the credential-pattern gates of the real-LLM legs do NOT apply here), " +
			"so the only environmental prerequisite is the harness binary itself. A SKIP is never a pass (governance rule 5)")
	}

	// The stub: BOTH postures scripted per prompt gate (per-delivery
	// determinism — one server, two deliveries, two scenarios).
	s := stubrelay.Start(t, stubrelay.Script{
		Gate:          real429RecoveryGate,
		FailureCalls:  1,
		FailureStatus: http.StatusTooManyRequests,
		FailureBody:   real429StubErrorBody(real429Verbatim),
	})
	s.SetScript(stubrelay.Script{
		Gate:          real429RecoveryGate,
		FailureCalls:  1,
		FailureStatus: http.StatusTooManyRequests,
		FailureBody:   real429StubErrorBody(real429Verbatim),
	})

	// The REAL harness spawned with its provider at the stub (the
	// credential pattern minted from the stub, never consulted).
	baseURL, apiKey, model := s.Credentials()
	t.Setenv("LLM_BASE_URL", baseURL)
	t.Setenv("LLM_API_KEY", apiKey)
	t.Setenv("LLM_MODEL", model)
	spawn := localspawn.OpenCode(t)
	t.Logf("IC-1 arm: the real harness spawned (gen2=%t version=%s) with its provider at %s",
		spawn.Generation2, spawn.Version, s.URL)

	// The in-process L2 stack (the newWiringEnv precedent — the REAL
	// machinery, the spawned harness as its store/admitter target).
	origAddr := agentAddrAtomic.Load()
	t.Cleanup(func() { agentAddrAtomic.Store(origAddr) })
	agentAddrAtomic.Store(spawn.BaseURL)
	// The process's server-generation latch (server_generation.go — the
	// boot /api/info body-read's verdict the seam constructions read):
	// the resolve2xGen precedent. The spawned harness IS the 2.x server
	// the probes above resolved, so the latch carries the same verdict
	// the documented levers (the interrupter's seam client) dispatch on.
	origGen := agentdServerGeneration.Load()
	t.Cleanup(func() { agentdServerGeneration.Store(origGen) })
	agentdServerGeneration.Store(true)

	oc := &OpenCodeClient{password: spawn.Password, client: &http.Client{Timeout: 15 * time.Second}}
	gen := newOCAskGeneration(oc)
	ctxGen, genCancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer genCancel()
	require.True(t, gen.v2(ctxGen), "the spawned harness's /api/info must resolve the 2.x verdict the store arms dispatch on")

	ad := opencode.NewAdapter(
		func(context.Context, string) (string, error) { return spawn.Password, nil },
		real429PodResolver("127.0.0.1"),
		zap.NewNop(),
		opencode.WithAdapterPort(spawn.Port),
	)

	authority, err := sessionstate.New(sessionstate.Config{
		PlatformDir:     t.TempDir(),
		Parser:          noEventsParser{},
		Passwords:       []string{"pw"},
		Admitter:        opencodeAdmitter{password: spawn.Password, client: oc, gen: gen},
		Store:           opencodeStoreReader{client: oc, gen: gen},
		AdmitterTimeout: 90 * time.Second,
		FastCursor:      true,
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = authority.Close() })
	_, h := authority.Handler()
	ts := httptest.NewServer(h)
	t.Cleanup(ts.Close)
	abi := abiconnect.NewHarnessABIServiceClient(&http.Client{Transport: &real429AuthTransport{password: "pw"}}, ts.URL)

	// The session the deliveries address (the harness's own id minted
	// through the adapter — the ABI Deliver's session target).
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Minute)
	defer cancel()
	sess, err := ad.CreateSession(ctx, "realfail-ic1", "ws-realfail-ic1", "the IC-1 real 429 arm")
	require.NoError(t, err, "the real harness must mint the arm's session")
	sid := sess.ID

	t.Run("recovery", func(t *testing.T) {
		// The burst within the harness's own retry reach: ONE 429, then
		// success. The turn SETTLES — the graceful retry's land at the
		// real wire (B1's settle arm).
		recoveryPrompt := fmt.Sprintf("Reply with exactly one line. marker=%s", real429RecoveryGate)
		ack, derr := abi.Deliver(ctx, connect.NewRequest(&abiv1.DeliveryRequest{
			SessionId: sid,
			EntryId:   fmt.Sprintf("ob_realfail_ic1_recovery_%d", time.Now().UTC().UnixNano()),
			Attempt:   1,
			Parts:     []*abiv1.DeliveryPart{{Part: &abiv1.DeliveryPart_Text{Text: recoveryPrompt}}},
		}))
		require.NoError(t, derr, "the admission must ack (the accept seam accepts)")
		require.NotEmpty(t, ack.Msg.GetEntryId(), "the admission must ledger the delivery")

		// The turn settles with content; the stub's log carries the
		// harness's own re-issue (the 429 + the retry).
		require.Eventually(t, func() bool {
			return s.CallsFor(real429RecoveryGate) >= 2
		}, 60*time.Second, 250*time.Millisecond,
			"the harness must re-issue past the 429 (the retried-provider-call evidence: ONE 429 answered, the SAME request re-issued)")
		require.Eventually(t, func() bool {
			cur, err := ad.GetSession(ctx, "realfail-ic1", "ws-realfail-ic1", sid)
			return err == nil && cur != nil && cur.Status == session.StatusIdle
		}, 60*time.Second, 500*time.Millisecond,
			"the recovery turn must SETTLE (idle truth — the graceful retry's land at the real wire)")

		// B1c: the ledger row resolves ADMITTED-or-later (every attempt
		// ledgered; never unknown-forever).
		assertReal429RowTerminal(t, ctx, abi, ack.Msg.GetEntryId())

		// B1b: the prompt rides the transcript EXACTLY ONCE.
		delivered, definitive, derr := ad.VerifyDelivery(ctx, "realfail-ic1", "ws-realfail-ic1", sid, recoveryPrompt, time.Now().Add(-10*time.Minute))
		require.NoError(t, derr)
		assert.True(t, delivered && definitive,
			"the recovery turn's prompt must ride the transcript EXACTLY ONCE (delivered=%v definitive=%v — B1b)", delivered, definitive)
	})

	t.Run("wall", func(t *testing.T) {
		// The wall: the burst exceeds every retry. The harness re-issues
		// (its own retry loop — the recorded sidecar evidence's real
		// face); the turn never completes against the wall.
		s.SetScript(stubrelay.Script{
			Gate:          real429WallGate,
			FailureCalls:  9999,
			FailureStatus: http.StatusTooManyRequests,
			FailureBody:   real429StubErrorBody(real429Verbatim),
		})
		wallPrompt := fmt.Sprintf("Reply with exactly one line. marker=%s", real429WallGate)
		ack, derr := abi.Deliver(ctx, connect.NewRequest(&abiv1.DeliveryRequest{
			SessionId: sid,
			EntryId:   fmt.Sprintf("ob_realfail_ic1_wall_%d", time.Now().UTC().UnixNano()),
			Attempt:   1,
			Parts:     []*abiv1.DeliveryPart{{Part: &abiv1.DeliveryPart_Text{Text: wallPrompt}}},
		}))
		require.NoError(t, derr, "the admission must ack — the V2 admission is admit-and-queue (the 429 lands mid-execution, never at the admission POST)")
		require.NotEmpty(t, ack.Msg.GetEntryId())

		// The harness's retry storm on the REAL wire (the recorded
		// incident's sidecar evidence, now observable as call counts).
		require.Eventually(t, func() bool {
			return s.CallsFor(real429WallGate) >= 3
		}, 60*time.Second, 250*time.Millisecond,
			"the harness must keep re-issuing against the wall (the recorded retry evidence, real)")

		// THE INCIDENT'S EXACT DURABLE SHAPE, on the real wire: the
		// assistant record is content:[] (zero parts) with the VERBATIM
		// 429 riding the record's retry error — never a completed-empty
		// turn with a clean stop reason. The verbatim surfaces on the
		// durable record (the wire witness), not on the contract's
		// translated surface (the V2 message struct does not parse the
		// retry field — the recorded finding; the canonical zero-part
		// repair covers the translated surface).
		var verbatimSeen, zeroPartSeen bool
		require.Eventually(t, func() bool {
			record := real429RawMessages(ctx, spawn, sid)
			var dump struct {
				Data []struct {
					Type    string          `json:"type"`
					Content json.RawMessage `json:"content"`
					Finish  string          `json:"finish"`
					Retry   *struct {
						Attempt int `json:"attempt"`
						Error   struct {
							Message string `json:"message"`
						} `json:"error"`
					} `json:"retry"`
				} `json:"data"`
			}
			if json.Unmarshal([]byte(record), &dump) != nil {
				return false
			}
			for _, m := range dump.Data {
				if m.Type != "assistant" {
					continue
				}
				if strings.TrimSpace(string(m.Content)) == "[]" {
					zeroPartSeen = true
				}
				if m.Retry != nil && strings.Contains(m.Retry.Error.Message, "No deployments available for selected model") {
					verbatimSeen = true
				}
			}
			return verbatimSeen && zeroPartSeen
		}, 60*time.Second, 500*time.Millisecond,
			"the assistant record must carry the incident's exact durable shape: content [] (zero parts) with the VERBATIM 429 on the record's retry error — the 'verbatim only in the sidecar' arm, captured on the real wire")

		// B1c on the wall: the row is ADMITTED (the admission succeeded —
		// admit-and-queue on 2.x) — no unknown-forever row, and no
		// re-drive storm (the ladder's single admission holds while the
		// harness retries on its own).
		assertReal429RowTerminal(t, ctx, abi, ack.Msg.GetEntryId())

		// B1b through the retry storm: the prompt rides the transcript
		// EXACTLY ONCE (the #2257 arm at the real wire — the harness's
		// own retries are the SAME request, never a re-drive).
		delivered, definitive, derr := ad.VerifyDelivery(ctx, "realfail-ic1", "ws-realfail-ic1", sid, wallPrompt, time.Now().Add(-10*time.Minute))
		require.NoError(t, derr)
		assert.True(t, delivered && definitive,
			"the wall turn's prompt must ride the transcript EXACTLY ONCE through the retry storm (delivered=%v definitive=%v — B1b)", delivered, definitive)

		// THE DOCUMENTED LEVER ENDS THE WEDGE: the #1342 force-path
		// interrupt (the wedged-turn lever the platform's ladder drives)
		// ends the harness-side turn; the truth converges idle within
		// the bounded window — bounded, loud, never a silent eternal
		// busy (B3's rule at the real 429 wedge).
		interrupt := newSessionInterrupter(spawn.Password)
		ictx, icancel := context.WithTimeout(ctx, 30*time.Second)
		defer icancel()
		require.NoError(t, interrupt(ictx, sid), "the documented wedged-turn lever must accept the session")
		require.Eventually(t, func() bool {
			cur, err := ad.GetSession(ctx, "realfail-ic1", "ws-realfail-ic1", sid)
			return err == nil && cur != nil && cur.Status == session.StatusIdle
		}, 45*time.Second, 500*time.Millisecond,
			"after the documented interrupt the truth must converge idle — the 429 wall must never wedge the busy truth forever (B3)")
	})
}

// assertReal429RowTerminal requires the delivery row to resolve
// ADMITTED-or-later (B1c: every attempt ledgered, never unknown-forever;
// LEDGERED is the transient pre-admission state).
func assertReal429RowTerminal(t *testing.T, ctx context.Context, abi abiconnect.HarnessABIServiceClient, entryID string) {
	t.Helper()
	require.Eventually(t, func() bool {
		resp, err := abi.GetDeliveryStatus(ctx, connect.NewRequest(&abiv1.GetDeliveryStatusRequest{
			EntryId: entryID, Attempt: 1,
		}))
		if err != nil || resp.Msg == nil {
			return false
		}
		switch resp.Msg.GetState() {
		case abiv1.LedgerState_LEDGER_STATE_ADMITTED,
			abiv1.LedgerState_LEDGER_STATE_PROMOTED,
			abiv1.LedgerState_LEDGER_STATE_TURN_ENDED,
			abiv1.LedgerState_LEDGER_STATE_FAILED:
			return true
		default:
			return false
		}
	}, 30*time.Second, 250*time.Millisecond,
		"the delivery row must resolve ADMITTED-or-later — a LEDGERED-forever row is the unknown-forever class (B1c)")
}

// real429RawMessages fetches the session's raw 2.x store messages (the
// wire the adapter translates, unfiltered — the fingerprint's source).
// A transport failure returns the empty string: the polling caller
// re-reads, the absence is never evidence.
func real429RawMessages(ctx context.Context, spawn *localspawn.Server, sessionID string) string {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet,
		fmt.Sprintf("http://127.0.0.1:%d/api/session/%s/message", spawn.Port, sessionID), nil)
	if err != nil {
		return ""
	}
	req.SetBasicAuth("opencode", spawn.Password)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return ""
	}
	defer func() { _ = resp.Body.Close() }()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	return string(raw)
}

// real429StubErrorBody renders the verbatim in the provider's error
// envelope (the stub's scripted failure body).
func real429StubErrorBody(verbatim string) string {
	blob, _ := json.Marshal(map[string]any{
		"error": map[string]any{"message": verbatim, "type": "rate_limit_error", "code": "429"},
	})
	return string(blob)
}

type real429PodResolver string

func (r real429PodResolver) GetWorkspacePodIP(context.Context, string, string) (string, error) {
	return string(r), nil
}

type real429AuthTransport struct{ password string }

func (t *real429AuthTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	r.SetBasicAuth("opencode", t.password)
	return http.DefaultTransport.RoundTrip(r)
}
