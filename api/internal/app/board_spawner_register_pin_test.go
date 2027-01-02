// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package app

// board_spawner_register_pin_test.go — the #2470 mint-time registration
// pins, born-red per docs/testing/bug-to-pin-procedure.md (#2416).
//
// The defect (#2470): board workers were created inside the workspace
// pod with NOTHING registering them in the platform's session index —
// the index is what mints the 3-word name (EnsureSessionRegistered,
// short_session_ids.go:88), the spawner never called it, and the proxy's
// background cleanup only fixed already-indexed sessions
// (proxy_session_index.go:309-316/:518 — ListByWorkspace can never see a
// session with no row). A worker got a name only BY ACCIDENT, when an
// unrelated path happened to see it (the context-usage updates streamed
// from the pod — proxy_usagestream.go:421 — or a busy snapshot). The
// #2367 lane tears kill that accident path, making the cascade constant:
// raw-ID claims, the missing Workers group, unroutable send_message,
// the generation_unhealthy spam, the undeletable ghost claims.
//
// The fix (leg 1 of the issue's spec): the spawner registers the spawned
// session AT THE MINT — immediately after the session is created, BEFORE
// the claim is recorded (the engine's assignee stamp runs after this
// closure returns) and BEFORE any surface reads it (the origin mark
// included). Best-effort by contract: a failed registration logs and the
// spawn still succeeds — the reconciler's #2470 index-gap sweep
// (session_index_sweep.go) converges what a degraded mint missed.
//
// Born-red: against the pre-fix tree these pins do not compile (the
// registrar seam did not exist — newBoardSpawner took four arguments and
// called no Register); that is the seam-addition fix's honest pre-fix
// shape, recorded first-hand in the worklog. The behavioral pre-fix
// shape (a spawn leaving NO index row, the claim resolving raw+flagged)
// is pinned red-first at the real-PG tier:
// pkg/board/session_index_sweep_integration_test.go.

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	apiwf "github.com/lenaxia/llmsafespaces/api/internal/workflows"
	"github.com/lenaxia/llmsafespaces/pkg/agentd"
	"github.com/lenaxia/llmsafespaces/pkg/board"
	"github.com/lenaxia/llmsafespaces/pkg/types"
	"github.com/lenaxia/llmsafespaces/pkg/workflows"
)

// pinRegEvent records one registrar call in the pin's shared event log
// (ordering across seams — registration must precede the origin mark).
type pinRegEvent struct {
	kind      string // "register" | "origin"
	sessionID string
	phrase    string // register only
	birth     types.SessionBirth
}

type pinRegistrar struct {
	events *[]pinRegEvent
	fail   bool
}

func (r *pinRegistrar) Create(_ context.Context, workspaceID, sessionID string, birth types.SessionBirth) (string, error) {
	*r.events = append(*r.events, pinRegEvent{kind: "register", sessionID: sessionID, phrase: "oc-" + sessionID + "-minted", birth: birth})
	if r.fail {
		return "", errors.New("registry degraded")
	}
	return "oc-" + sessionID + "-minted", nil
}

func registerPinClaim() *board.Claim {
	return &board.Claim{
		TaskID: "7c1e0a44-90b7-4b3e-8d20-1f4e2b3c5a6b", Stage: "",
		ProjectID:   "e2fa7e6a-6216-406f-9ff6-45ef337fb155",
		WorkspaceID: "ws-reg", ClaimToken: "tok-reg", ShortID: "tsk-calm-quartz-waits",
		Task: &board.Task{Description: "probe charter"},
	}
}

// pinDispatcher is the pin's own stub: returns the scripted session id
// (the a8StubDispatcher covers the multi-response arms; this stub owns
// the simple happy path without the runid pin's capture seam).
type pinDispatcher struct {
	session string
}

func (d *pinDispatcher) Execute(ctx context.Context, workspaceID, podIP string, req *apiwf.NodeExecRequest) (*apiwf.NodeExecResponse, error) {
	return &apiwf.NodeExecResponse{SessionID: d.session}, nil
}

// pinOriginRecorder records origin marks into the pin's shared event
// log (the same trace the registrar appends to — the ordering pin rides
// the ONE log).
type pinOriginRecorder struct {
	events *[]pinRegEvent
}

func (r *pinOriginRecorder) RecordSessionOrigin(_ context.Context, row *workflows.SessionOriginRow) error {
	*r.events = append(*r.events, pinRegEvent{kind: "origin", sessionID: row.SessionID})
	return nil
}

func (r *pinOriginRecorder) DeleteSessionOrigin(_ context.Context, _ string) error { return nil }

// TestBoardSpawner_RegistersSpawnedSessionAtTheMint — the core pin: a
// successful spawn registers the returned session id in the session
// index (the 3-word name exists before any surface reads it). Pre-fix
// the spawner left the minted session unregistered — the raw-ID claim
// cascade's root.
func TestBoardSpawner_RegistersSpawnedSessionAtTheMint(t *testing.T) {
	var events []pinRegEvent
	reg := &pinRegistrar{events: &events}
	exe := &pinDispatcher{session: "sess-fresh-2470"}
	spawner := newBoardSpawner(&stubActivator{ip: "10.42.0.7"}, exe, nil, reg, nil)

	id, err := spawner(context.Background(), registerPinClaim())
	require.NoError(t, err)
	require.Equal(t, "sess-fresh-2470", id)

	var regs []pinRegEvent
	for _, e := range events {
		if e.kind == "register" {
			regs = append(regs, e)
		}
	}
	require.Len(t, regs, 1, "the spawn registers the session exactly once")
	assert.Equal(t, "sess-fresh-2470", regs[0].sessionID,
		"the registered id is the session the dispatch minted — the claim's assignee")
	assert.NotEmpty(t, regs[0].phrase, "the mint returns the 3-word name")
	// ID1: the spawner births through the registry's Create with the
	// dispatch's create response as the existence evidence.
	assert.Equal(t, types.SessionEvidenceCreated, regs[0].birth.Evidence)
	assert.Equal(t, types.SessionOriginWorker, regs[0].birth.Origin)
}

// TestBoardSpawner_RegistrationPrecedesTheOriginMark — ordering: the
// index row exists BEFORE the spawner marks the worker origin, so no
// surface reading either (the sidebar's Workers folder reads BOTH) can
// observe a marked-but-nameless worker. This is the issue's "the 3-word
// name exists before any surface reads it".
func TestBoardSpawner_RegistrationPrecedesTheOriginMark(t *testing.T) {
	var events []pinRegEvent
	reg := &pinRegistrar{events: &events}
	rec := &pinOriginRecorder{events: &events}
	exe := &pinDispatcher{session: "sess-ordered-1"}
	spawner := newBoardSpawner(&stubActivator{ip: "10.42.0.7"}, exe, rec, reg, nil)

	id, err := spawner(context.Background(), registerPinClaim())
	require.NoError(t, err)
	require.Equal(t, "sess-ordered-1", id)
	require.Len(t, events, 2, "one register + one origin mark on the happy path")
	assert.Equal(t, "register", events[0].kind, "registration lands first")
	assert.Equal(t, "origin", events[1].kind, "the origin mark follows the registration")
	assert.Equal(t, "sess-ordered-1", events[0].sessionID)
	assert.Equal(t, "sess-ordered-1", events[1].sessionID)
}

// TestBoardSpawner_RegistrationFailureNeverFailsTheSpawn — best-effort
// by contract (the #1915 discipline): a degraded mint ("" returned)
// logs and the spawn still succeeds with the session id — the claim
// records, the worker runs, and the reconciler's #2470 sweep converges
// the index gap within one pass.
func TestBoardSpawner_RegistrationFailureNeverFailsTheSpawn(t *testing.T) {
	var events []pinRegEvent
	reg := &pinRegistrar{events: &events, fail: true}
	rec := &pinOriginRecorder{events: &events}
	exe := &pinDispatcher{session: "sess-degraded-mint"}
	spawner := newBoardSpawner(&stubActivator{ip: "10.42.0.7"}, exe, rec, reg, nil)

	id, err := spawner(context.Background(), registerPinClaim())
	require.NoError(t, err, "a failed registration never fails the spawn")
	require.Equal(t, "sess-degraded-mint", id, "the session id is returned regardless")
	assert.Len(t, events, 2, "the origin mark still lands (the mark feeds display, not the spawn)")
}

// TestBoardSpawner_DegradedEpisodeRegistersTheFinalSession — the A8
// agent_not_found degrade re-dispatches a fresh session; the FINAL
// session id (the one stamped as the claim's assignee) is the one
// registered. The abandoned first mint is never stamped, never claimed.
func TestBoardSpawner_DegradedEpisodeRegistersTheFinalSession(t *testing.T) {
	var events []pinRegEvent
	reg := &pinRegistrar{events: &events}
	exe := &a8StubDispatcher{resps: []*apiwf.NodeExecResponse{
		{SessionID: "", ErrorCode: "agent_not_found", Detail: "role not materialized"},
		{SessionID: "sess-degraded-final"},
	}}
	spawner := newBoardSpawner(&stubActivator{ip: "10.42.0.7"}, exe, nil, reg, nil)

	claim := registerPinClaim()
	claim.Persona = &board.PersonaConfig{RoleID: "reviewer"}
	id, err := spawner(context.Background(), claim)
	require.NoError(t, err)
	require.Equal(t, "sess-degraded-final", id)

	var regs []string
	for _, e := range events {
		if e.kind == "register" {
			regs = append(regs, e.sessionID)
		}
	}
	require.Equal(t, []string{"sess-degraded-final"}, regs,
		"exactly the final episode's session registers — never the abandoned mint")
}

// TestBoardSpawner_NoRegistrationWithoutASession — every session-less
// arm (the model refusal, model_apply_failed, the empty envelope)
// registers NOTHING: there is no session to name, and a phantom index
// row would be the #1817 ghost-row class. The model_apply_failed
// subtest is the #1470 shape: the envelope REPORTS the preserved
// session id, but the refusal — not the id — is the verdict, so a
// preserved id must never reach the registration seam (a registration
// call hoisted above the refusal checks would mint an index row for a
// refused, never-claimed session — this subtest reds that hoist).
func TestBoardSpawner_NoRegistrationWithoutASession(t *testing.T) {
	var events []pinRegEvent
	reg := &pinRegistrar{events: &events}

	t.Run("model_refusal", func(t *testing.T) {
		events = nil
		exe := &a8StubDispatcher{resps: []*apiwf.NodeExecResponse{
			{SessionID: "", ErrorCode: "model_unresolved", Detail: "does not resolve"},
		}}
		spawner := newBoardSpawner(&stubActivator{ip: "10.42.0.9"}, exe, nil, reg, nil)
		_, err := spawner(context.Background(), registerPinClaim())
		require.Error(t, err)
		assert.Empty(t, events, "a refused spawn registers nothing")
	})

	t.Run("model_apply_failed_preserves_session_never_registers", func(t *testing.T) {
		events = nil
		exe := &a8StubDispatcher{resps: []*apiwf.NodeExecResponse{
			{SessionID: "sess-preserved-by-refusal", ErrorCode: agentd.ErrorCodeModelApplyFailed, Detail: "apply refused"},
		}}
		spawner := newBoardSpawner(&stubActivator{ip: "10.42.0.9"}, exe, nil, reg, nil)
		id, err := spawner(context.Background(), registerPinClaim())
		require.Error(t, err, "the model-apply refusal fails the spawn")
		require.Empty(t, id, "the refusal — not the preserved id — is the verdict (#1470)")
		assert.Empty(t, events,
			"the preserved session id NEVER reaches the registration seam — a hoisted register would mint an index row for a refused, never-claimed session")
	})

	t.Run("dispatch_error", func(t *testing.T) {
		events = nil
		exe := &a8StubDispatcher{spawnErr: errors.New("transport down")}
		spawner := newBoardSpawner(&stubActivator{ip: "10.42.0.9"}, exe, nil, reg, nil)
		_, err := spawner(context.Background(), registerPinClaim())
		require.Error(t, err)
		assert.Empty(t, events, "a failed dispatch registers nothing")
	})

	t.Run("empty_envelope", func(t *testing.T) {
		events = nil
		exe := &a8StubDispatcher{resps: []*apiwf.NodeExecResponse{{SessionID: ""}}}
		spawner := newBoardSpawner(&stubActivator{ip: "10.42.0.9"}, exe, nil, reg, nil)
		_, err := spawner(context.Background(), registerPinClaim())
		require.Error(t, err)
		assert.Empty(t, events, "a session-less envelope registers nothing")
	})
}

// TestBoardSpawner_NilRegistrarStillSpawns — the nil-seam tolerance
// (the spawnOriginRecorder convention): a registrar-less spawner (tests,
// pre-wiring boots) spawns byte-identically; the reconciler's sweep is
// the convergence leg.
func TestBoardSpawner_NilRegistrarStillSpawns(t *testing.T) {
	exe := &pinDispatcher{session: "sess-nil-reg"}
	spawner := newBoardSpawner(&stubActivator{ip: "10.42.0.7"}, exe, nil, nil, nil)

	id, err := spawner(context.Background(), registerPinClaim())
	require.NoError(t, err)
	assert.Equal(t, "sess-nil-reg", id)
}
