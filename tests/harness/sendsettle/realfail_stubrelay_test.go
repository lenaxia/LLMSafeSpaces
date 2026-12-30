// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build integration

package sendsettle

// realfail_stubrelay_test.go — the REV-2 real-failure lane's IC-1b arm:
// the sendsettle born-red's REAL arm. The born-red taxonomy injects the
// completed-empty shape as the SCRIPTED harness's wire shape; this arm
// reproduces it for REAL: the REAL opencode harness (the
// tests/harness/localspawn spawn) pointed at the SCRIPTED STUB RELAY
// (tests/harness/stubrelay — the stub IS the provider: no real LLM, no
// LLM_* credentials) answering 200 with a completion that carries ZERO
// content parts and a CLEAN stop reason — the 2026-12-13 incident's
// exact provider-side shape ("four completed-empty assistant turns
// recorded with clean stop reasons while the sidecar carried the
// verbatim 429", docs/harness-behavior-contract.md §4 IC-1).
//
// The documented recovery asserted against the REAL failure (B2's
// typed-fidelity arm — the rule this suite's born-red cell pins at the
// scripted wire, now pinned at the REAL wire):
//
//   - the send NEVER renders the zero-part turn as a normal completion:
//     the Send returns the structured failed turn
//     (ErrCodeEmptyCompletion, the canonical zero-part reason — the
//     harness recorded no verbatim on the completion, so the canonical
//     reason is B2's honest answer);
//   - the transcript carries the marker too (GetHistory: the assistant
//     message is failed-with-reason on the DURABLE surface, not only in
//     the send's return);
//   - the raw store fingerprint is captured (content:[], finish:"stop"
//     — the incident's exact durable shape, the evidence the repair
//     caught);
//   - the failure is not a wedge: the session truth converges idle
//     after the typed failure (the typed end is the settle's failure
//     arm, never a latched busy);
//   - the prompt rides the transcript EXACTLY ONCE (B1b).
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
	"strings"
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

// emptyCompletionGate is the arm's delivery marker on the stub.
const emptyCompletionGate = "ic1b-empty-completion"

// emptyTurnCanonicalReason is the canonical zero-part reason the ONE
// classifier attaches when the harness recorded no verbatim (B2's
// honest answer for the silent empty-completion shape).
const emptyTurnCanonicalReason = "generation produced no content (empty assistant turn)"

// TestHarnessSendSettleTotality_RealEmptyCompletionStubRelay is the
// IC-1b real arm: the REAL harness's zero-part completion NEVER renders
// as a normal completion — the born-red's real-wire face.
func TestHarnessSendSettleTotality_RealEmptyCompletionStubRelay(t *testing.T) {
	requireStubRelayLane(t, "IC-1b completed-empty")
	if testing.Short() {
		t.Skip("SKIP (typed, loud): the stub-relay arms spawn a real harness process — the -short wall stays the mocked lanes")
	}

	s := stubrelay.Start(t, stubrelay.EmptyCompletion(emptyCompletionGate))
	baseURL, apiKey, model := s.Credentials()
	t.Setenv("LLM_BASE_URL", baseURL)
	t.Setenv("LLM_API_KEY", apiKey)
	t.Setenv("LLM_MODEL", model)
	spawn := localspawn.OpenCode(t)
	t.Logf("IC-1b arm: the real harness spawned (gen2=%t version=%s) with its provider at %s",
		spawn.Generation2, spawn.Version, s.URL)
	ad := opencode.NewAdapter(
		func(context.Context, string) (string, error) { return spawn.Password, nil },
		emptyTurnPodResolver("127.0.0.1"),
		zap.NewNop(),
		opencode.WithAdapterPort(spawn.Port),
	)

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	const (
		userID = "sendsettle-realfail"
		wsID   = "ws-sendsettle-realfail"
	)
	prompt := fmt.Sprintf("Reply with exactly one line. marker=%s", emptyCompletionGate)
	sess, err := ad.CreateSession(ctx, userID, wsID, "the IC-1b real empty-completion arm")
	require.NoError(t, err, "the real harness must mint the arm's session")
	sid := sess.ID

	// THE SEND against the real zero-part completion (the send budget is
	// the contract's bound for every send — the shape resolves fast: the
	// harness accepts the completion and ends the turn).
	sendCtx, sendCancel := context.WithTimeout(ctx, 60*time.Second)
	defer sendCancel()
	msg, sendErr := ad.Send(sendCtx, userID, wsID, sid, prompt,
		session.SendOpts{DedupKey: "ic1b-empty-completion-turn-1"})

	// THE DOCUMENTED RECOVERY: the zero-part turn is a TYPED failure —
	// never a completed-empty normal completion (B2: "an assistant
	// message with no parts is a failed turn", the born-red cell's
	// real-wire face). The harness recorded no verbatim on the
	// completion (the provider answered 200 with a clean stop), so the
	// CANONICAL reason is the typed marker's honest content.
	require.NoError(t, sendErr,
		"the empty-completion send must resolve as a TURN (a harness-level transport error would mean the failure never reached the classifier)")
	require.NotNil(t, msg, "the send must return the failed turn, never silence")
	require.NotNil(t, msg.Error, "the zero-part turn MUST carry the structured failure marker — a nil Error is the completed-empty shape the incident rode")
	assert.Equal(t, session.ErrCodeEmptyCompletion, msg.Error.Code,
		"the zero-part turn with nothing observed is the empty-completion class (design 0081 §3B)")
	assert.Equal(t, emptyTurnCanonicalReason, msg.Error.Message,
		"the marker carries the canonical zero-part reason (no verbatim exists on a 200-with-no-parts completion)")
	assert.Len(t, msg.Parts, 0,
		"the failed turn carries zero renderable parts — the incident's shape, now TYPED instead of silent")

	// The RAW STORE fingerprint (the incident's exact durable shape —
	// the evidence the repair caught): the assistant record holds
	// content:[] with a CLEAN stop finish.
	raw := emptyTurnRawStore(t, spawn, sid)
	var dump struct {
		Data []struct {
			Type    string          `json:"type"`
			Content json.RawMessage `json:"content"`
			Finish  string          `json:"finish"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal([]byte(raw), &dump), "the raw store must parse (the fingerprint's evidence)")
	assistantFound := false
	for _, m := range dump.Data {
		if m.Type != "assistant" {
			continue
		}
		assistantFound = true
		assert.JSONEq(t, `[]`, strings.TrimSpace(string(m.Content)),
			"the incident's durable fingerprint: the assistant record's content is empty (zero parts)")
		assert.Equal(t, "stop", m.Finish,
			"the incident's other half: the empty completion carried a CLEAN stop reason — the repair is what makes it typed")
	}
	require.True(t, assistantFound, "the transcript holds the assistant record (the fingerprint's subject)")

	// The DURABLE surface carries the marker too: GetHistory renders the
	// assistant failed-with-reason — the typed failure is not an
	// artifact of the send's return value.
	hist, herr := ad.GetHistory(ctx, userID, wsID, sid)
	require.NoError(t, herr)
	historyTyped := false
	for _, m := range hist {
		if m.Type == session.MessageAssistant && m.Error != nil &&
			m.Error.Code == session.ErrCodeEmptyCompletion && m.Error.Message == emptyTurnCanonicalReason {
			historyTyped = true
		}
	}
	assert.True(t, historyTyped,
		"the transcript surface carries the typed failure (B2's L3 arm: the API transcript render of a failed turn shows the failure)")

	// The failure is not a wedge: the truth converges idle after the
	// typed failure (the failed turn's settle arm).
	require.Eventually(t, func() bool {
		sctx, scancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer scancel()
		cur, err := ad.GetSession(sctx, userID, wsID, sid)
		return err == nil && cur != nil && cur.Status == session.StatusIdle
	}, 30*time.Second, 500*time.Millisecond,
		"after the typed failure the truth must read idle — a typed failed turn is a settled arm, never a latched busy (IC-4 is not this class)")

	// B1b: the prompt rides the transcript EXACTLY ONCE.
	delivered, definitive, derr := ad.VerifyDelivery(ctx, userID, wsID, sid, prompt, time.Now().Add(-10*time.Minute))
	require.NoError(t, derr)
	assert.True(t, delivered && definitive,
		"the prompt must ride the transcript EXACTLY ONCE through the empty-completion failure (delivered=%v definitive=%v — B1b)", delivered, definitive)
}

// emptyTurnRawStore fetches the session's raw 2.x store messages (the
// wire the adapter translates, unfiltered — the fingerprint's source).
func emptyTurnRawStore(t *testing.T, spawn *localspawn.Server, sessionID string) string {
	t.Helper()
	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet,
		fmt.Sprintf("http://127.0.0.1:%d/api/session/%s/message", spawn.Port, sessionID), nil)
	require.NoError(t, err)
	req.SetBasicAuth("opencode", spawn.Password)
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	return string(raw)
}

type emptyTurnPodResolver string

func (r emptyTurnPodResolver) GetWorkspacePodIP(context.Context, string, string) (string, error) {
	return string(r), nil
}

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
