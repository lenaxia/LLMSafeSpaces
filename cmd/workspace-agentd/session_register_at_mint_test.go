// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

// session_register_at_mint_test.go — the #2470 user-session variant's
// born-red pins (per #2416): the creation-path registration the USER-
// created sessions never had. The #2474 fix registered the SPAWNER's
// worker sessions at the mint; the user-created class (the chat's
// session creation riding the agentd's session-creation seam, and the
// harness-native creations the platform never sees at all) stayed
// unregistered — verified first-hand Dec 25 (the owner's session
// gilded-cadet-feels, workspace 22d17882: session_metadata's allSessions
// rendered the raw harness id + id_deprecated because the platform
// index had no row to mint a phrase from). RED pre-fix (the creation
// seams minted harness sessions with no registration — the raw-id +
// deprecated-flag shape), GREEN post-fix (the mint-time registration +
// the first-observation arm converge the phrase).
//
//   - TestOpencodeActor_CreateSession_RegistersAtMint: the Act handler
//     (opencodeActor.Act's CreateSession case — the agentd's session-
//     creation seam in the API's session-create → agentd's session
//     creation flow) asks the control plane to register the fresh
//     session (POST /internal/v1/session-register → EnsureSessionRegistered,
//     short_session_ids.go:88 — the #2474 spawner fix's shape) and the
//     replica learns the phrase before the result leaves the seam.
//   - TestSessionTracker_ObservationEnqueuesUnknownSessionForRegistration:
//     the pod's FIRST observation of a harness-native session (any SSE
//     event carrying its id) enqueues it for the warm worker's #2469
//     register arm — the discovery seam that closes the never-emitted
//     gap class (a session whose phrase-keyed join is broken BECAUSE it
//     never registered can still converge at its first observed event).

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	abiv1 "github.com/lenaxia/llmsafespaces/pkg/abi/v1"
	"github.com/stretchr/testify/require"
)

// registerCapturePlatform is the platform stand-in answering the
// PodSessionRegistryHandler.Register contract (POST /internal/v1/
// session-register → {"shortID": ...}) while recording every register
// body, and serving the registry pull as whatever has been registered
// (the register mints into the index the pull reads — the real
// platform's contract, the pull alone cannot repair an unregistered
// session).
func registerCapturePlatform(t *testing.T) (*httptest.Server, *[]string) {
	t.Helper()
	var mu sync.Mutex
	registered := make([]string, 0, 4)
	rows := map[string]string{} // session_id → short_id (the index)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/internal/v1/session-register" && r.Method == http.MethodPost:
			var req struct {
				WorkspaceID string `json:"workspaceID"`
				SessionID   string `json:"sessionID"`
			}
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.SessionID == "" {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			mu.Lock()
			registered = append(registered, req.SessionID)
			rows[req.SessionID] = "coral-mint-tides"
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"shortID":"coral-mint-tides"}`))
		case r.URL.Path == "/internal/v1/session-registry" && r.Method == http.MethodGet:
			mu.Lock()
			list := make([]map[string]string, 0, len(rows))
			for sid, phrase := range rows {
				list = append(list, map[string]string{"sessionID": sid, "shortID": phrase})
			}
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"sessions": list})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	return srv, &registered
}

// registeredSessions snapshots the capture (test-goroutine safe).
func registeredSessions(list *[]string) []string {
	return append([]string(nil), (*list)...)
}

// TestOpencodeActor_CreateSession_RegistersAtMint pins the agentd's
// session-creation seam: the Act create returns AND the control plane
// has the registration (the mint's POST carried the created harness id)
// AND the replica already resolves the phrase — the created session is
// never phrase-less. RED pre-#2470-user-variant: the handler created the
// session and returned; no register POST left the pod, the replica stayed
// cold, and the first surface read rendered the raw id + id_deprecated.
func TestOpencodeActor_CreateSession_RegistersAtMint(t *testing.T) {
	f := newFake2xAgent(t)
	_, gen := resolve2xGen(t)
	srv, registered := registerCapturePlatform(t)
	setupPodSessionEnv(t, srv)
	t.Setenv("WORKSPACE_ID", "ws-mint")
	store := withShortIDStore(t)

	actor := opencodeActor{password: fake2xPassword, gen: gen}
	res, err := actor.Act(context.Background(), "", &abiv1.ActionRequest{
		Action: &abiv1.ActionRequest_CreateSession{CreateSession: &abiv1.CreateSessionAction{Title: "user chat"}},
	})
	require.NoError(t, err, "the 2.x create route (the V1 POST /session route is deleted)")
	sid := res.GetCreateSession().GetSession().GetId()
	require.NotEmpty(t, sid, "the created session's harness id")
	require.Contains(t, f.recorded("created"), "user chat")

	require.Eventually(t, func() bool {
		return len(registeredSessions(registered)) > 0
	}, 5*time.Second, 10*time.Millisecond,
		"the creation seam must register the fresh session with the control plane (the #2474 mint-time shape)")
	require.Equal(t, []string{sid}, registeredSessions(registered),
		"the register POST carries the created harness session id")
	require.Equal(t, "coral-mint-tides", store.shortIDFor(sid),
		"the replica learned the minted phrase from the register round trip — the first surface read resolves")
}

// TestSessionTracker_ObservationEnqueuesUnknownSessionForRegistration
// pins the harness-observation arm: an SSE event for a session the
// replica doesn't know enqueues it for the warm worker's register arm;
// a session the replica knows costs the lookup alone. RED pre-fix:
// nothing enqueued — a harness-native session that never emitted a
// contract-stream frame (or whose emission was the very thing broken)
// stayed unregistered forever.
func TestSessionTracker_ObservationEnqueuesUnknownSessionForRegistration(t *testing.T) {
	resetShortIDWarmForTest(t)
	old := sessionShortIDsAtomic.Load().(*sessionShortIDStore)
	s := newSessionShortIDStore(t.TempDir() + "/session-shortids.json")
	sessionShortIDsAtomic.Store(s)
	t.Cleanup(func() { sessionShortIDsAtomic.Store(old) })
	// Deliberately NO warm worker: the pin observes the ENQUEUE (the
	// discovery), not the worker's drain.

	tracker := newSessionStatusTracker()

	// The unknown session's first observed event enqueues it.
	tracker.noteActivity("ses_userchat_native")
	warmMu.Lock()
	_, pending := warmPending["ses_userchat_native"]
	warmMu.Unlock()
	require.True(t, pending, "the harness-native session's first observation must enqueue the register arm")

	// A known session's events cost the lookup alone — never re-enqueued.
	s.put("known-otter-paints", "ses_known")
	tracker.noteActivity("ses_known")
	warmMu.Lock()
	_, knownPending := warmPending["ses_known"]
	warmMu.Unlock()
	require.False(t, knownPending, "a session the replica resolves is never enqueued")
}

// TestRegisterFreshSessionAtMint_DegradedPlatformLeavesCreationAlone
// pins the best-effort contract: an unreachable control plane degrades
// the registration (false) without failing the caller, and installs
// nothing into the replica (the warm arms converge later).
func TestRegisterFreshSessionAtMint_DegradedPlatformLeavesCreationAlone(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	t.Cleanup(srv.Close)
	setupPodSessionEnv(t, srv)
	t.Setenv("WORKSPACE_ID", "ws-degraded")
	store := withShortIDStore(t)

	phrase, ok := registerFreshSessionAtMint(context.Background(), "ses_degraded_mint")
	require.False(t, ok, "a failed mint reports degraded, never panics the creation path")
	require.Empty(t, phrase)
	require.Empty(t, store.shortIDFor("ses_degraded_mint"),
		"the replica learns nothing from a degraded mint")
}

// TestRegisterFreshSessionAtMint_TombstonedDropsID pins the at-mint arm
// of tsk-worldly-coach-dines: a 410 {reason:tombstoned} from the platform
// drops the id for good (tombstoned, not pending) and installs nothing
// into the replica.
func TestRegisterFreshSessionAtMint_TombstonedDropsID(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusGone)
		_, _ = w.Write([]byte(`{"code":"session_gone","reason":"tombstoned","error":"session deleted"}`))
	}))
	t.Cleanup(srv.Close)
	setupPodSessionEnv(t, srv)
	store := withShortIDStore(t)

	const id = "ses_tombstoned_mint"
	phrase, ok := registerFreshSessionAtMint(context.Background(), id)
	require.False(t, ok)
	require.Empty(t, phrase)
	require.Empty(t, store.shortIDFor(id), "the replica learns nothing from a tombstoned mint")

	warmSessionShortIDsOnMiss(id) // a later observation of the same id
	warmMu.Lock()
	_, gone := warmTombstoned[id]
	_, pending := warmPending[id]
	warmMu.Unlock()
	require.True(t, gone, "the tombstoned answer marks the id")
	require.False(t, pending, "a tombstoned id is never enqueued again")
}

// TestEmissionWarm_RegisterArmConvergesUnregisteredSession pins the
// #2469 register arm's contract the user-session variant rides: a
// session absent from the registry's pull is REGISTERED by the warm
// worker (the idempotent mint — the row lands in the index the pull
// reads), and the NEXT pull resolves its phrase. RED pre-#2469 —
// retained as the arm's regression pin.
func TestEmissionWarm_RegisterArmConvergesUnregisteredSession(t *testing.T) {
	var pulls, registers int32
	var mu sync.Mutex
	index := map[string]string{} // the session_index the pull reads
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/internal/v1/session-registry" && r.Method == http.MethodGet:
			atomic.AddInt32(&pulls, 1)
			mu.Lock()
			rows := make([]map[string]string, 0, len(index))
			for sid, phrase := range index {
				rows = append(rows, map[string]string{"sessionID": sid, "shortID": phrase})
			}
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"sessions": rows})
		case r.URL.Path == "/internal/v1/session-register" && r.Method == http.MethodPost:
			var req struct {
				SessionID string `json:"sessionID"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			if req.SessionID != "ses_orphan_worker" {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			atomic.AddInt32(&registers, 1)
			mu.Lock()
			index["ses_orphan_worker"] = "lunar-cedar-waits"
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"shortID":"lunar-cedar-waits"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	setupPodSessionEnv(t, srv)
	t.Setenv("WORKSPACE_ID", "ws-arm")
	store := withShortIDStore(t)
	withShortIDWarmPullInterval(t, time.Millisecond)

	// The emission miss (the contract-stream frame's translator) feeds
	// the warm worker; the pull resolves nothing; the register arm mints.
	require.Equal(t, "", emissionIDTranslator("ses_orphan_worker"),
		"an unregistered session stays in the heal window on first emission")
	require.Eventually(t, func() bool {
		return atomic.LoadInt32(&registers) >= 1
	}, 5*time.Second, 10*time.Millisecond, "the register arm never fired for the unregistered session")
	require.Eventually(t, func() bool {
		return store.shortIDFor("ses_orphan_worker") == "lunar-cedar-waits"
	}, 5*time.Second, 10*time.Millisecond, "the next pull never resolved the minted phrase")
	require.Equal(t, "lunar-cedar-waits", emissionIDTranslator("ses_orphan_worker"),
		"the converged replica translates subsequent emissions to the phrase")
}

// TestSessionMetadata_ListingRendersFlaggedRawID pins the RED SHAPE the
// finding verified first-hand (per #2416's born-red contract): a session
// the replica cannot resolve renders the RAW harness id + the
// id_deprecated flag on listing surfaces — never a silent raw id — and
// the registered session renders the phrase unflagged. The resolution
// seam (emitIDFields) is the join the phrase-keyed surfaces ride.
func TestSessionMetadata_ListingRendersFlaggedRawID(t *testing.T) {
	resetShortIDWarmForTest(t)
	old := sessionShortIDsAtomic.Load().(*sessionShortIDStore)
	s := newSessionShortIDStore(t.TempDir() + "/session-shortids.json")
	sessionShortIDsAtomic.Store(s)
	t.Cleanup(func() { sessionShortIDsAtomic.Store(old) })

	// The registered session's phrase resolution — the GREEN shape.
	s.put("quiet-elm-braces", "ses_registered")

	rawID, rawFlag := emitIDFields("ses_unregistered_native")
	require.Equal(t, "ses_unregistered_native", rawID, "the unregistered session's raw harness id")
	require.True(t, rawFlag, "the raw id ships FLAGGED — the never-silent contract (the verified red shape)")

	phrase, flag := emitIDFields("ses_registered")
	require.Equal(t, "quiet-elm-braces", phrase, "the registered session's phrase")
	require.False(t, flag, "the phrase ships unflagged (the green shape)")
}

// TestOpencodeActor_CreateSession_V1RegistersAtMint pins the V1
// GENERATION arm's mint-time registration (review r0 finding
// wiring1526): the bare actor construction (nil gen — the pre-port V1
// arm) rides POST /session, and the created session still reaches the
// control plane (the register POST carries the created harness id) with
// the replica resolving the phrase — a dropped or miswired V1-arm call
// regresses V1-generation pods' user-created sessions to exactly the
// raw-id + id_deprecated defect this seam closes, and this pin reddens
// for it.
func TestOpencodeActor_CreateSession_V1RegistersAtMint(t *testing.T) {
	stub := withStubHarness(t, nil)
	stub.bodyByPrefix = map[string]string{"/session": `{"id":"ses_v1_created"}`}
	srv, registered := registerCapturePlatform(t)
	setupPodSessionEnv(t, srv)
	t.Setenv("WORKSPACE_ID", "ws-mint-v1")
	store := withShortIDStore(t)

	// The bare construction is the V1 arm (the pre-port posture — the
	// same shape TestOpencodeActor_CreateSession_TranslatesFixture pins).
	actor := opencodeActor{password: mcpTestPassword, agentKey: "agentID"}
	res, err := actor.Act(context.Background(), "", &abiv1.ActionRequest{
		Action: &abiv1.ActionRequest_CreateSession{CreateSession: &abiv1.CreateSessionAction{Title: "user chat v1"}},
	})
	require.NoError(t, err, "the V1 POST /session create (the rollback state's wire)")
	sid := res.GetCreateSession().GetSession().GetId()
	require.Equal(t, "ses_v1_created", sid)

	require.Eventually(t, func() bool {
		return len(registeredSessions(registered)) > 0
	}, 5*time.Second, 10*time.Millisecond,
		"the V1 arm must register the fresh session with the control plane (both generations)")
	require.Equal(t, []string{"ses_v1_created"}, registeredSessions(registered),
		"the register POST carries the created harness session id")
	require.Equal(t, "coral-mint-tides", store.shortIDFor("ses_v1_created"),
		"the replica learned the minted phrase from the V1 arm's register round trip")
}

// TestCreateOpencodeSession_SuccessRegistersAtMint pins the engine
// dispatch leg's mint-time registration (review r0 finding workflow1223):
// createOpencodeSession — the dispatch seam the engine's routine/board
// sessions ride — registers the fresh session before the id leaves the
// pod (idempotent with the engine's own API-side registration). RED
// pre-fix: the dispatch created the session and returned; no register
// POST left the pod, and routine sessions silently stayed in the
// unindexed class.
func TestCreateOpencodeSession_SuccessRegistersAtMint(t *testing.T) {
	stub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"id":"ses_created_1"}`))
	}))
	defer stub.Close()
	withStubAgentAddr(t, stub.URL)
	srv, registered := registerCapturePlatform(t)
	setupPodSessionEnv(t, srv)
	t.Setenv("WORKSPACE_ID", "ws-dispatch")
	store := withShortIDStore(t)

	id, code, detail := createOpencodeSession(context.Background(), mcpTestPassword, "")
	require.Equal(t, "ses_created_1", id, "the parsed session ID")
	require.Empty(t, code)
	require.Empty(t, detail)

	require.Eventually(t, func() bool {
		return len(registeredSessions(registered)) > 0
	}, 5*time.Second, 10*time.Millisecond,
		"the dispatch seam must register the fresh session with the control plane")
	require.Equal(t, []string{"ses_created_1"}, registeredSessions(registered),
		"the register POST carries the created harness session id")
	require.Equal(t, "coral-mint-tides", store.shortIDFor("ses_created_1"),
		"the replica learned the minted phrase from the dispatch's register round trip")
}
