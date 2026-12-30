// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

// pi_reap_test.go — the idle-child reap sweep's pins (tsk-heavy-igloo-speeds,
// the idle-child attach leak). The charter's born-red pin #1: "a pod with N
// attached children where N-1 go idle (no transcript writes): after the TTL,
// the child count drops to the active set (pin the reap sweep directly at
// the policy layer)". Plus the guards that make the sweep sound: busy is
// never reaped, a fresh command is never reaped (the prompt-race guard),
// the unarmed zero-config keeps today's semantics, and the env knobs
// resolve with the boot-on-bad-env posture.

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"go.uber.org/zap"

	"github.com/lenaxia/llmsafespaces/pkg/agentd"
)

// reapFixture is one armed policy over the scripted fake child fixture:
// reapConfig with tiny TTLs, the any-id settle script (a prompted child
// completes its turn), and the fake persist dir AS the session dir (a
// prompt writes the transcript there — the reap's turn-activity truth).
type reapFixture struct {
	policy *processPerSessionPolicy
	agg    *piStateAggregator
	sup    *piSupervisor
	dir    string
}

func newReapFixture(t *testing.T, reap reapConfig, extraEnv ...string) *reapFixture {
	t.Helper()
	withTestLogger(t)
	fixture := t.TempDir()
	cfg := piFakeBaseConfig(t, fixture, extraEnv...)
	cfg.SessionDir = filepath.Join(fixture, "persist")
	agg := newPiStateAggregator()
	policy := newProcessPerSessionPolicy(cfg, zap.NewNop(), agg)
	policy.reap = reap
	sup := &piSupervisor{
		log:       zap.NewNop(),
		policy:    policy,
		agg:       agg,
		cfg:       cfg,
		pollEvery: time.Hour,
		childCap:  reap.childCap,
	}
	// #main-2026-12-24: Shutdown any child still attached at test end.
	// TestIdleReap_UnarmedZeroConfigKeepsSemantics deliberately exercises
	// the unarmed (zero-config) path, where ReapIdle reaps nothing by
	// design — so without this, its attached child outlives the test
	// and keeps writing into t.TempDir()'s directory after the test
	// function returns, racing Go's own TempDir cleanup ("RemoveAll
	// cleanup: ... directory not empty"). Matches the Shutdown-on-
	// cleanup pattern already used by pi_bridge_dedupe_test.go and
	// pi_fleet_cap_test.go; idempotent on a policy with no children.
	t.Cleanup(func() { _ = policy.Shutdown(context.Background()) })
	// The any-id script: prompt emits start+settle (the fake's any-id
	// fallback — a prompted child writes its transcript then settles).
	piFakeWriteFile(filepath.Join(fixture, "script"), "_default.script",
		`{"type":"agent_start"}`+"\n"+
			`{"type":"agent_settled"}`+"\n")
	return &reapFixture{policy: policy, agg: agg, sup: sup, dir: cfg.SessionDir}
}

// writeTranscript seeds one persisted session file (the session-dir truth
// the reap's idle check reads; staleAt backdates mtime when non-zero).
func (f *reapFixture) writeTranscript(t *testing.T, sid string, staleFor time.Duration) {
	t.Helper()
	require.NoError(t, os.MkdirAll(f.dir, 0o755))
	path := filepath.Join(f.dir, "20261211T050000_"+sid+".jsonl")
	require.NoError(t, os.WriteFile(path, []byte(`{"type":"message","role":"user"}`+"\n"), 0o644)) //nolint:gosec // test fixture
	if staleFor > 0 {
		stale := time.Now().Add(-staleFor)
		require.NoError(t, os.Chtimes(path, stale, stale))
	}
}

// TestIdleReap_DropsFleetToActiveSet — the charter's born-red pin #1,
// pinned at the policy layer: N attached children, N-1 idle (never
// prompted or stale transcript), 1 active (prompted this instant) —
// after the TTL the fleet is the active set. Before the TTL nothing
// is released (the sweep is bounded, never eager).
func TestIdleReap_DropsFleetToActiveSet(t *testing.T) {
	f := newReapFixture(t, reapConfig{
		idleTTL:          1200 * time.Millisecond,
		neverPromptedTTL: 500 * time.Millisecond,
		childCap:         16,
	})

	const active = "reap_active1"
	const never1 = "reap_never1"
	const never2 = "reap_never2"
	const stale = "reap_stale1"

	// The stale-transcript session: persisted 700ms ago (past the
	// never-prompted grace by construction at the synthetic pass time;
	// inside the idle TTL at the pre-TTL check — it goes idle as the
	// clock advances), attached now.
	f.writeTranscript(t, stale, 700*time.Millisecond)
	for _, sid := range []string{active, never1, never2, stale} {
		attachWait(t, f.policy, sid)
	}
	require.Equal(t, 4, f.policy.childCount(), "4 children attached (N)")

	// The active child: prompt it — the transcript is written NOW (turn
	// activity) and the handle stamps lastCommandAt (the race guard).
	h := attachWait(t, f.policy, active)
	prompt(t, h)

	// BEFORE the TTL: nothing is released (the sweep is bounded, never eager).
	require.Equal(t, 0, f.policy.ReapIdle(time.Now()), "no release before the TTL/grace")
	require.Equal(t, 4, f.policy.childCount())

	// AFTER the grace (never-prompted) and past the stale transcript's
	// now-too-old mtime: the three idle children release; the active one
	// (fresh transcript, fresh command) survives.
	//
	// CLOCK-DETERMINISTIC (the observed coverage-lane flake, run
	// 48909302701: `time.Sleep(600ms)` + ReapIdle(time.Now()) left the
	// active child's survival hostage to sleep overshoot — a 200ms
	// drift past the 800ms TTL reaped it — exactly what a slow,\t// coverage-instrumented runner produces). The pass time is now
	// anchored to the ACTIVE CHILD'S OWN lastCommandAt and advanced
	// synthetically: 700ms past the stamp, inside the 1200ms idle TTL
	// by 500ms regardless of wall-clock drift, and every idle stamp is
	// BEFORE the anchor so their ages at the pass time exceed their
	// TTLs by ≥200ms by construction. No sleep, no drift window.
	sc, ok := h.(*supervisedPiChild)
	require.True(t, ok, "the per-session policy's handle is the supervised child (the stamp owner)")
	anchor := sc.lastCommandTime()
	require.False(t, anchor.IsZero(), "the handle stamped the prompt's command time")
	require.Equal(t, 3, f.policy.ReapIdle(anchor.Add(700*time.Millisecond)), "the three idle children release (2 never-prompted + 1 stale transcript)")
	require.Equal(t, 1, f.policy.childCount(), "the fleet drops to the active set (charter pin #1)")
	require.Equal(t, 1, f.sup.HarnessStatus().ChildrenLive, "the live-child count (the observability truth) is the active set")

	// #1627 on every path: the transcripts survive the release.
	require.FileExists(t, filepath.Join(f.dir, "20261211T050000_"+stale+".jsonl"), "the transcript survives the reap (never destructive)")
	// The active transcript file exists under its prompt-written name (the
	// fake persists <ts>_<sid>.jsonl on prompt — find by suffix).
	entries, err := os.ReadDir(f.dir)
	require.NoError(t, err)
	found := false
	for _, e := range entries {
		if strings.Contains(e.Name(), active) {
			found = true
		}
	}
	require.True(t, found, "the prompted (active) session's transcript exists")
}

// TestIdleReap_BusyChildNeverReaped — the settle-contract guard: a child
// mid-turn (busy, agent_start folded, no settle) is never reaped however
// idle its transcript reads.
func TestIdleReap_BusyChildNeverReaped(t *testing.T) {
	f := newReapFixture(t, reapConfig{
		idleTTL:          50 * time.Millisecond,
		neverPromptedTTL: 50 * time.Millisecond,
	})
	f.writeTranscript(t, "reap_busy1", time.Hour)
	attachWait(t, f.policy, "reap_busy1")

	// Fold agent_start: the child is mid-turn (the settle contract).
	f.agg.ApplyEvent("reap_busy1", &piRecord{Type: "agent_start"}, []byte(`{"type":"agent_start"}`), time.Now())
	require.Contains(t, f.agg.busySessions(), "reap_busy1", "fixture sanity: the session reads busy")

	time.Sleep(100 * time.Millisecond)
	require.Equal(t, 0, f.policy.ReapIdle(time.Now()), "a busy child is never reaped (in-flight turn)")
	require.Equal(t, 1, f.policy.childCount())
}

// TestIdleReap_TurnStartAtPublishNeverWiped — the #2619 pin (the
// BusyChildNeverReaped flake's root cause, a PRODUCT race): the supervise
// loop published the new child (s.child set — waitLive's fast path and
// every Call read it) BEFORE folding the generation boundary
// (GenerationStart, which voids busy). A turn whose agent_start folded in
// that window — an Attach that returned on the fast path, a prompt that
// reached the just-published child — was wiped back to idle, and the reap
// then killed a mid-turn child. The seam parks the turn start at the
// exact publication instant; deterministic both ways (born red against
// the publish-then-boundary order: GenerationStart ran after the seam).
func TestIdleReap_TurnStartAtPublishNeverWiped(t *testing.T) {
	f := newReapFixture(t, reapConfig{
		idleTTL:          50 * time.Millisecond,
		neverPromptedTTL: 50 * time.Millisecond,
	})
	const sid = "reap_publish1"
	f.writeTranscript(t, sid, time.Hour) // stale: only busy can hold it
	var once sync.Once
	f.policy.base.afterPublish = func() {
		once.Do(func() {
			f.agg.ApplyEvent(sid, &piRecord{Type: "agent_start"}, []byte(`{"type":"agent_start"}`), time.Now())
		})
	}
	attachWait(t, f.policy, sid)

	require.Contains(t, f.agg.busySessions(), sid, "a turn started the instant the child became reachable survives the generation boundary")
	require.Equal(t, 0, f.policy.ReapIdle(time.Now()), "a busy child is never reaped (the turn started at publication)")
	require.Equal(t, 1, f.policy.childCount())
}

// TestIdleReap_FreshCommandGuard — the prompt-race guard: a command that
// arrived through the handle marks the child spoken-for even before its
// first transcript write (the window between prompt arrival and the
// user message hitting the .jsonl).
func TestIdleReap_FreshCommandGuard(t *testing.T) {
	f := newReapFixture(t, reapConfig{
		idleTTL:          2 * time.Second,
		neverPromptedTTL: 50 * time.Millisecond,
	})
	// A never-prompted child PAST its grace window — the reap's target —
	// then one command through the handle: the guard holds it.
	attachWait(t, f.policy, "reap_race1")
	time.Sleep(100 * time.Millisecond)

	h, err := f.policy.Attach(context.Background(), "reap_race1")
	require.NoError(t, err)
	_, err = h.Call(context.Background(), map[string]any{"type": "get_state"})
	require.NoError(t, err)

	require.Equal(t, 0, f.policy.ReapIdle(time.Now()), "a child commanded through the handle within the idle window is spoken-for (the prompt-race guard)")
	require.Equal(t, 1, f.policy.childCount())
	// The guard is a WINDOW, not a pin: past the idle TTL with no turn
	// activity the child still releases.
	require.NoError(t, os.RemoveAll(filepath.Join(f.dir, "20261211T050000_reap_race1.jsonl")))
	time.Sleep(2200 * time.Millisecond)
	require.Equal(t, 1, f.policy.ReapIdle(time.Now()), "past the full idle TTL the commanded-but-idle child releases")
	require.Equal(t, 0, f.policy.childCount())
}

// TestIdleReap_MidPassCommandNotReaped — the #2284 review's mid-pass
// race pin: the sweep's releases are BLOCKING, so a candidate
// commanded DURING the pass — after the snapshot, before its own
// release decision — must still be held. The fixture: the FIRST
// candidate's release blocks (its fake child lingers on stdin EOF,
// PI_FAKE_EOF_DELAY_MS), and while the sweep is parked in that
// release the LATER candidate is commanded through its handle; the
// fresh per-candidate guard re-read holds the later child. Born red
// against the snapshot-only guards: the pass-start lastCommandAt was
// zero, so the pre-fix sweep reaped the just-commanded child.
func TestIdleReap_MidPassCommandNotReaped(t *testing.T) {
	// The slow-to-exit child: on stdin EOF the fake lingers eofDelay
	// before its clean exit, so the first candidate's release BLOCKS
	// the pass inside the ladder's grace window.
	const eofDelayMS = 1500
	f := newReapFixture(t, reapConfig{
		idleTTL:          2 * time.Second,
		neverPromptedTTL: 50 * time.Millisecond,
	}, "PI_FAKE_EOF_DELAY_MS="+strconv.Itoa(eofDelayMS))

	// Sorted drain order (the sweep's deterministic sequence): the
	// blocking candidate evaluates FIRST, the later candidate second.
	const blocker = "reap_mid_first"
	const survivor = "reap_mid_second"
	attachWait(t, f.policy, blocker)
	h := attachWait(t, f.policy, survivor)
	time.Sleep(100 * time.Millisecond) // past the never-prompted grace: both are reap targets
	require.Equal(t, 2, f.policy.childCount(), "fixture sanity: two reap-target candidates at pass start")

	// The pass runs in the background; it parks in blocker's release
	// (Release deletes the map entry, then blocks in the ladder).
	passDone := make(chan int, 1)
	go func() { passDone <- f.policy.ReapIdle(time.Now()) }()

	// Mid-pass signal: blocker is gone from the map while its blocking
	// stop still holds the pass (survivor not yet evaluated).
	require.Eventually(t, func() bool { return f.policy.childCount() == 1 },
		5*time.Second, 2*time.Millisecond, "the pass is parked in the first candidate's blocking release")

	// THE RACE: command the later candidate through its handle while
	// the pass is parked — after the snapshot, before its decision.
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_, err := h.Call(ctx, map[string]any{"type": "get_state"})
	require.NoError(t, err, "the mid-pass command reaches the still-attached child")

	// The pass drains blocker's ladder and reaches survivor's release
	// decision: the fresh guard re-read sees the mid-pass command and
	// holds the child (pre-fix: the zero snapshot stamp reaps it).
	require.Equal(t, 1, <-passDone, "only the blocking first candidate released")
	require.Equal(t, 1, f.policy.childCount(), "the mid-pass-commanded candidate survives the pass (the fresh guard re-read)")
	// The survivor is not merely counted — it is still live through
	// its handle (the #1627 attach-on-demand contract, untouched).
	_, err = h.Call(ctx, map[string]any{"type": "get_state"})
	require.NoError(t, err, "the survivor remains live through its handle")
}

// TestIdleReap_UnarmedZeroConfigKeepsSemantics — the direct-construction
// posture (no reap config) keeps today's behavior byte-identically: an
// idle never-prompted child stays attached forever (the leak this story
// fixes — pinned as the pre-fix semantics the zero value preserves).
func TestIdleReap_UnarmedZeroConfigKeepsSemantics(t *testing.T) {
	f := newReapFixture(t, reapConfig{})
	attachWait(t, f.policy, "reap_unarmed1")
	time.Sleep(100 * time.Millisecond)
	require.Equal(t, 0, f.policy.ReapIdle(time.Now()), "the unarmed (zero) config reaps nothing — today's semantics")
	require.Equal(t, 1, f.policy.childCount())
}

// TestReapConfigFromEnv — the knobs resolve: explicit values honored,
// malformed values fall back to the defaults (boot-on-bad-env), unset
// values arm the defaults (production is armed).
func TestReapConfigFromEnv(t *testing.T) {
	t.Run("defaults arm the sweep", func(t *testing.T) {
		cfg := reapConfigFromEnv(zap.NewNop(), func(string) string { return "" })
		require.True(t, cfg.armed(), "production defaults arm the sweep")
		require.Equal(t, piDefaultIdleReapTTL, cfg.idleTTL)
		require.Equal(t, piDefaultNeverPromptedGrace, cfg.neverPromptedTTL)
		require.Equal(t, piDefaultChildCap, cfg.childCap)
	})
	t.Run("explicit values honored", func(t *testing.T) {
		env := map[string]string{
			envPiIdleReapSeconds:           "7",
			envPiNeverPromptedGraceSeconds: "2.5",
			envPiChildCap:                  "32",
		}
		cfg := reapConfigFromEnv(nil, func(k string) string { return env[k] })
		require.Equal(t, 7*time.Second, cfg.idleTTL)
		require.Equal(t, 2500*time.Millisecond, cfg.neverPromptedTTL)
		require.Equal(t, 32, cfg.childCap)
	})
	t.Run("malformed falls back", func(t *testing.T) {
		env := map[string]string{
			envPiIdleReapSeconds:           "not-a-number",
			envPiNeverPromptedGraceSeconds: "-3",
			envPiChildCap:                  "0",
		}
		cfg := reapConfigFromEnv(zap.NewNop(), func(k string) string { return env[k] })
		require.Equal(t, piDefaultIdleReapTTL, cfg.idleTTL, "malformed idle TTL falls back")
		require.Equal(t, piDefaultNeverPromptedGrace, cfg.neverPromptedTTL, "negative grace falls back")
		require.Equal(t, piDefaultChildCap, cfg.childCap, "zero cap falls back")
	})
}

// TestHealthPassDrivesReap — the wiring pin: the supervisor's health pass
// (the run loop's every-tick call) drives the sweep — an idle
// never-prompted child drains via healthPass, not only by direct calls.
func TestHealthPassDrivesReap(t *testing.T) {
	f := newReapFixture(t, reapConfig{
		idleTTL:          2 * time.Second,
		neverPromptedTTL: 50 * time.Millisecond,
	})
	attachWait(t, f.policy, "reap_wiring1")
	require.Equal(t, 1, f.policy.childCount())
	time.Sleep(100 * time.Millisecond)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	f.sup.healthPass(ctx)
	require.Equal(t, 0, f.policy.childCount(), "healthPass (the run loop's tick) drives the idle reap")
}

// TestReapObservability_BridgeStatusAndStatusz — the child fleet count vs
// cap lands on the bridge's status endpoint and the sidecar's statusz
// shape (the charter's observability criterion: the operator sees the
// fleet size; the memory guard's admission signal becomes debuggable).
func TestReapObservability_BridgeStatusAndStatusz(t *testing.T) {
	f := newReapFixture(t, reapConfig{
		idleTTL:          2 * time.Second,
		neverPromptedTTL: 50 * time.Millisecond,
		childCap:         16,
	})
	attachWait(t, f.policy, "reap_obs1")
	attachWait(t, f.policy, "reap_obs2")

	b := newPiBridge(f.sup, "test-bridge-pw")
	handler := b.handler()

	req := httptest.NewRequest(http.MethodGet, "/v1/pi/status", nil)
	req.SetBasicAuth(agentd.AuthUsername, "test-bridge-pw")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code)
	var status struct {
		ChildrenLive int `json:"childrenLive"`
		ChildCap     int `json:"childCap"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &status))
	require.Equal(t, 2, status.ChildrenLive, "the bridge status carries the live child count")
	require.Equal(t, 16, status.ChildCap, "the bridge status carries the declared fleet budget (count vs cap)")

	// The sidecar's statusz shape: the same snapshot renders the
	// PiChildren line (harness_driver.go's piStatuszResponse).
	snap := f.sup.HarnessStatus()
	resp := piStatuszResponse(snap, true, time.Now(), nil, nil, nil)
	require.NotNil(t, resp.PiChildren, "statusz renders the child fleet line")
	require.Equal(t, 2, resp.PiChildren.Live)
	require.Equal(t, 16, resp.PiChildren.Cap)

	// healthz: the cached-store snapshot serves the same line (no I/O —
	// the US-22.1 contract).
	deps := serverDeps{harnessStatus: &harnessStatusStore{}}
	deps.harnessStatus.store(snap)
	fleet := piChildFleetSnapshotFor(deps)
	require.NotNil(t, fleet)
	require.Equal(t, 2, fleet().Live)
	require.Equal(t, 16, fleet().Cap)
	handlerHz := healthzHandler(time.Now(), "", nil, nil, nil, nil, nil, fleet, nil)
	recHz := httptest.NewRecorder()
	handlerHz(recHz, httptest.NewRequest(http.MethodGet, "/v1/healthz", nil))
	var hz struct {
		PiChildren *agentd.PiChildFleet `json:"piChildren"`
	}
	require.NoError(t, json.Unmarshal(recHz.Body.Bytes(), &hz))
	require.NotNil(t, hz.PiChildren, "healthz renders the child fleet line")
	require.Equal(t, 2, hz.PiChildren.Live)
	require.Equal(t, 16, hz.PiChildren.Cap)

	// Opencode pods serve NO line (nil — the honest no-evidence shape).
	require.Nil(t, piChildFleetSnapshotFor(serverDeps{}))
}
