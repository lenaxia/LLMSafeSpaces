// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

// pi_fleet_cap_storm_test.go — the REV-2 real-failure lane's B9
// completing arm (the draft B9 row's completing arm): the fleet cap
// ARMED through its DOCUMENTED KNOB (LLMSAFESPACES_PI_CHILD_CAP — the
// workspace's maxActiveSessions riding the pod env) on the in-process
// policy world (the §1.4 pins' own substrate: the REAL per-session
// policy + the REAL supervisor + the REAL bridge over the scripted RPC
// fixture subprocess — real processes, real pipes, real supervision),
// driven through the recorded re-attach STORM and asserting the cap's
// live behavior end to end:
//
//   - THE STORM'S BACKSTOP IS A COUNT: 8 concurrent reconnect-storm
//     attaches (the sidebar reconnect's default-attach shape — every
//     storm stream spawning a child) against cap=3 — the live fleet
//     NEVER exceeds the cap at any sampled instant, the storm drains
//     through the documented eviction (LRU victims release, the
//     arriving attach succeeds — evict-before-refuse), and every storm
//     stream stays open (the #1627 read-only posture: a released child
//     never breaks the subscription);
//   - THE REFUSAL IS TYPED AND RETRYABLE: a fleet of all-busy children
//     refuses the over-cap attach with the typed cap class mapped to
//     429 AT THE LIVE BRIDGE WIRE (attachErrorStatus's mapping, driven
//     through the REAL bridge HTTP surface — the 429 verdict the
//     callers back off on, never a 5xx-shaped mystery);
//   - THE MID-TURN SET IS NEVER EVICTED: the busy children survive the
//     refusal untouched (a mid-turn is never killed for capacity);
//   - THE FLEET COUNT IS OBSERVABLE: the live-vs-cap line rides the
//     bridge status endpoint AND the statusz shape (the operator's
//     fleet-size truth — the incident's other half: the over-budget
//     fleet was INVISIBLE).
//
// The arm rides the fixture subprocess the §1.4 policy pins ride (the
// REAL policy/bridge code, deterministic children) — the tier-2-class
// real-failure lane's pi face, in-process.

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"

	"github.com/lenaxia/llmsafespaces/pkg/agentd"
)

// stormBridgePassword is the bridge's Basic credential for the arm.
const stormBridgePassword = "storm-bridge-pw"

// stormSessions is the reconnect storm's width (the recorded incident's
// shape: the sidebar reconnect re-attaching everything at boot).
const stormSessions = 8

// stormFleetCap is the cap the arm arms through the documented knob.
const stormFleetCap = "3"

// TestPiPolicyFleetCapStorm is the B9 completing arm: the documented
// knob arms the cap, the storm cannot outgrow it, the refusal is typed
// at the wire, and the fleet count is observable throughout.
func TestPiPolicyFleetCapStorm(t *testing.T) {
	if testing.Short() {
		t.Skip("SKIP (typed, loud): the storm arm drives real fixture subprocesses — the -short wall stays the mocked lanes")
	}

	// THE KNOB: the cap arms from LLMSAFESPACES_PI_CHILD_CAP (the
	// workspace's maxActiveSessions riding the pod env) through the
	// env-resolving constructor — the documented knob ON the in-process
	// policy world, never a field write behind the resolution.
	t.Setenv(envPiChildCap, stormFleetCap)
	reap := reapConfigFromEnv(zap.NewNop(), os.Getenv)
	require.Equal(t, 3, reap.childCap, "the documented knob must arm the cap on the in-process policy world")

	// The in-process policy world (the §1.4 pins' substrate): the REAL
	// policy + supervisor over the scripted fixture subprocess.
	f := newReapFixture(t, reap)

	b := newPiBridge(f.sup, stormBridgePassword)
	handler := b.handler()

	// --- PHASE 1: the reconnect storm drains through the cap ------------
	//
	// 8 concurrent storm attaches over the REAL bridge HTTP surface
	// (the create route — the platform session's attach; a real server
	// because the events route streams forever and a real client's
	// context is the only honest teardown). Cap=3: the fleet NEVER
	// exceeds 3; arriving attaches evict the never-commanded LRU
	// victims and SUCCEED (evict-before-refuse).
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	stormClient := &http.Client{Timeout: 30 * time.Second}
	stormAuth := func(req *http.Request) { req.SetBasicAuth(agentd.AuthUsername, stormBridgePassword) }

	var wg sync.WaitGroup
	attachResults := make(chan error, stormSessions)
	for i := 0; i < stormSessions; i++ {
		wg.Add(1)
		go func(n int) {
			defer wg.Done()
			id := fmt.Sprintf("s-storm-%d", n)
			req, err := http.NewRequestWithContext(context.Background(), http.MethodPost,
				srv.URL+fmt.Sprintf("/v1/pi/sessions/%s", id), nil)
			if err != nil {
				attachResults <- err
				return
			}
			stormAuth(req)
			resp, err := stormClient.Do(req)
			if err != nil {
				attachResults <- fmt.Errorf("storm attach %d: %w", n, err)
				return
			}
			defer func() { _ = resp.Body.Close() }()
			// Every attach SUCCEEDS (201): an over-cap arrival evicts the
			// never-commanded LRU victim and lands — evict-before-refuse.
			// (The refusal is the ALL-BUSY shape — phase 2.)
			if resp.StatusCode != http.StatusCreated {
				body, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
				attachResults <- fmt.Errorf("storm attach %d answered %d (%s) — an over-cap attach must evict-and-succeed while victims are evictable", n, resp.StatusCode, body)
				return
			}
			attachResults <- nil
		}(i)
		// Sample the count bound DURING the storm (the cap is a COUNT —
		// the one bound the storm cannot outgrow; the violation is
		// observable mid-storm, not only at rest).
		if live := f.policy.childCount(); live > 3 {
			t.Errorf("THE STORM OUTGREW THE CAP: %d live children against cap 3 — the count bound did not hold mid-storm", live)
		}
		time.Sleep(30 * time.Millisecond)
	}
	wg.Wait()
	close(attachResults)
	for err := range attachResults {
		require.NoError(t, err)
	}
	require.LessOrEqual(t, f.policy.childCount(), 3,
		"the storm must leave the fleet AT the cap — a wider fleet is the recorded incident's shape")

	// THE STREAM STAYS OPEN WITHOUT A CHILD (#1627): a real SSE
	// subscription to an evicted storm session answers and serves its
	// subscription comment — a released child never breaks reads.
	streamCtx, streamCancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer streamCancel()
	streamReq, _ := http.NewRequestWithContext(streamCtx, http.MethodGet,
		srv.URL+"/v1/pi/sessions/s-storm-0/events", nil)
	stormAuth(streamReq)
	streamResp, err := stormClient.Do(streamReq)
	require.NoError(t, err, "the storm session's SSE subscription must answer (the #1627 read-only posture)")
	func() {
		defer func() { _ = streamResp.Body.Close() }()
		buf := make([]byte, 256)
		n, _ := io.ReadAtLeast(streamResp.Body, buf, 1)
		assert.Contains(t, string(buf[:n]), "subscribed",
			"the stream serves its subscription (the hub fans out from the aggregator, which needs no child)")
	}()

	// --- PHASE 2: the typed refusal at the live bridge wire -------------
	//
	// Every live child runs a never-settling turn (the mid-turn shape);
	// the over-cap attach refuses TYPED — 429 at the wire — and the
	// mid-turn set is never touched.
	liveIDs := f.policy.childIDs()
	require.NotEmpty(t, liveIDs, "the storm's fleet must still be live for the refusal phase")
	require.LessOrEqual(t, len(liveIDs), 3)
	scriptDir := filepath.Join(filepath.Dir(f.dir), "script")
	for _, id := range liveIDs {
		piFakeWriteFile(scriptDir, id+".script",
			`{"type":"agent_start"}`+"\n"+
				`{"type":"message_end","message":{"role":"user","text":"storm turn"}}`+"\n"+
				`{"type":"auto_retry_start","attempt":1,"maxAttempts":3,"delayMs":60000,"errorMessage":"provider 429"}`+"\n"+
				`{"type":"agent_end","willRetry":true}`+"\n")
	}
	// Prompt every live child THROUGH the bridge RPC route (the wire the
	// platform drives).
	for _, id := range liveIDs {
		req := httptest.NewRequest(http.MethodPost, fmt.Sprintf("/v1/pi/sessions/%s/rpc", id),
			strings.NewReader(`{"type":"prompt","text":"storm turn"}`))
		req.SetBasicAuth(agentd.AuthUsername, stormBridgePassword)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		require.Equal(t, http.StatusOK, rec.Code, "the busy-turn prompt must admit through the bridge (%s)", id)
	}
	// The aggregator's settle-contract truth: every live child mid-turn.
	require.Eventually(t, func() bool {
		busy := f.policy.agg.busySessions()
		for _, id := range liveIDs {
			if !busy[id] {
				return false
			}
		}
		return true
	}, 15*time.Second, 50*time.Millisecond, "every live child must read BUSY (the settle contract's mid-turn truth)")

	// THE OVER-CAP ATTACH REFUSES TYPED: 429 at the live bridge wire —
	// the retryable saturation verdict (never a 5xx-shaped mystery,
	// never a wedged attach).
	refused := httptest.NewRequest(http.MethodPost, "/v1/pi/sessions/s-storm-refused", nil)
	refused.SetBasicAuth(agentd.AuthUsername, stormBridgePassword)
	refusedRec := httptest.NewRecorder()
	handler.ServeHTTP(refusedRec, refused)
	require.Equal(t, http.StatusTooManyRequests, refusedRec.Code,
		"the over-cap attach must refuse with the typed cap class mapped to 429 at the bridge wire (attachErrorStatus's live behavior)")
	var refusedBody struct {
		Error string `json:"error"`
	}
	require.NoError(t, json.Unmarshal(refusedRec.Body.Bytes(), &refusedBody))
	assert.Contains(t, refusedBody.Error, "fleet cap reached",
		"the refusal body names the cap class (the verbatim reason B0's rule keeps diagnosable)")

	// THE MID-TURN SET IS NEVER TOUCHED: the busy children survive the
	// refusal (no victim killed, no mid-turn interrupted).
	require.Eventually(t, func() bool {
		busy := f.policy.agg.busySessions()
		for _, id := range liveIDs {
			if !busy[id] {
				return false
			}
		}
		return true
	}, 10*time.Second, 50*time.Millisecond,
		"the busy children must STILL read busy after the refusal — a mid-turn is never killed for capacity")
	assert.LessOrEqual(t, f.policy.childCount(), 3, "the refusal leaves the fleet untouched at the cap")

	// --- PHASE 3: the fleet count is observable --------------------------
	//
	// The live-vs-cap line rides the bridge status endpoint (the
	// operator's fleet-size truth). The cap bounds the ATTACH map (the
	// eviction's victims leave the map under the lock; their graceful
	// ladders run detached — the process census lags the map by the
	// ladder's duration by DESIGN), so the observable converges: within
	// the ladder's bound the live census drains to the cap.
	statusReq := httptest.NewRequest(http.MethodGet, "/v1/pi/status", nil)
	statusReq.SetBasicAuth(agentd.AuthUsername, stormBridgePassword)
	statusRec := httptest.NewRecorder()
	handler.ServeHTTP(statusRec, statusReq)
	require.Equal(t, http.StatusOK, statusRec.Code)
	var status struct {
		ChildrenLive int    `json:"childrenLive"`
		ChildCap     int    `json:"childCap"`
		Harness      string `json:"harness"`
	}
	require.NoError(t, json.Unmarshal(statusRec.Body.Bytes(), &status))
	assert.Equal(t, "pi", status.Harness)
	assert.Equal(t, 3, status.ChildCap, "the bridge status carries the declared fleet budget")
	require.Eventually(t, func() bool {
		liveReq := httptest.NewRequest(http.MethodGet, "/v1/pi/status", nil)
		liveReq.SetBasicAuth(agentd.AuthUsername, stormBridgePassword)
		liveRec := httptest.NewRecorder()
		handler.ServeHTTP(liveRec, liveReq)
		if liveRec.Code != http.StatusOK {
			return false
		}
		var live struct {
			ChildrenLive int `json:"childrenLive"`
		}
		if json.Unmarshal(liveRec.Body.Bytes(), &live) != nil {
			return false
		}
		return live.ChildrenLive <= 3
	}, 30*time.Second, 250*time.Millisecond,
		"the live census must converge to the cap once the eviction ladders drain — the storm's fleet cannot rest above the count bound")

	// The statusz shape carries the same line (the sidecar's health
	// surface — the same snapshot, the same answer).
	snap := f.sup.HarnessStatus()
	resp := piStatuszResponse(snap, true, time.Now(), nil, nil, nil)
	require.NotNil(t, resp.PiChildren, "statusz renders the child fleet line")
	assert.Equal(t, 3, resp.PiChildren.Cap)
	assert.LessOrEqual(t, resp.PiChildren.Live, resp.PiChildren.Cap,
		"the statusz fleet line agrees with the bridge status (one census, one cap)")

	require.NoError(t, f.policy.Shutdown(context.Background()))
}
