// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

// pi_bridge_kill_dedupe_test.go — tsk-ember-pelican-supports: the
// bridge's dedupe guard across a stop's kill (drainedAwaitingRestore).
//
// A stop drains pi's queue (clear_queue), then kills the child. The
// fresh child is a new generation with an empty dedupe ledger, so a
// held ledger row's keyed re-drive is no longer caught by the key
// dedupe. If it reached the child ahead of the stop's keyless re-queue,
// the message was queued twice. The guard answers such a re-drive with
// the deduped no-op until the re-queue lands (or the restore grace
// passes), and never swallows a key that was not drained before the
// kill.

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"go.uber.org/zap"

	"github.com/lenaxia/llmsafespaces/pkg/agentd"
)

// killingScriptedPolicy is scriptedPolicy plus the kill: the next
// attach reaches a new child generation.
type killingScriptedPolicy struct {
	scriptedPolicy
	kills int
}

func (p *killingScriptedPolicy) Kill(string) bool {
	p.handle.mu.Lock()
	p.handle.gen++
	p.handle.mu.Unlock()
	p.kills++
	return true
}

type killDedupeRig struct {
	b    *piBridge
	h    *scriptedHandle
	pol  *killingScriptedPolicy
	post func(body string) map[string]any
	kill func()
}

func newKillDedupeRig(t *testing.T) *killDedupeRig {
	t.Helper()
	withTestLogger(t)
	h := &scriptedHandle{gen: 1, reply: map[string]string{
		"prompt":      `{"type":"response","command":"prompt","success":true,"data":{"disposition":"queued"}}`,
		"follow_up":   `{"type":"response","command":"follow_up","success":true,"data":{"disposition":"queued"}}`,
		"clear_queue": `{"type":"response","command":"clear_queue","success":true,"data":{"steering":[],"followUp":["status"]}}`,
	}}
	pol := &killingScriptedPolicy{scriptedPolicy: scriptedPolicy{handle: h}}
	sup := &piSupervisor{log: zap.NewNop(), policy: pol, agg: newPiStateAggregator(), pollEvery: time.Hour}
	b := newPiBridge(sup, "test-bridge-pw")
	handler := b.handler()
	do := func(path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
		req.SetBasicAuth(agentd.AuthUsername, "test-bridge-pw")
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		return rec
	}
	r := &killDedupeRig{b: b, h: h, pol: pol}
	r.post = func(body string) map[string]any {
		rec := do("/v1/pi/sessions/qhold/rpc", body)
		return decodeEnv(t, rec.Body.Bytes())
	}
	r.kill = func() { do("/v1/pi/sessions/qhold/kill", "{}") }
	return r
}

func decodeEnv(t *testing.T, raw []byte) map[string]any {
	t.Helper()
	env := map[string]any{}
	require.NoError(t, json.Unmarshal(raw, &env), string(raw))
	return env
}

// The sequence the guard exists for: drain → kill → a keyed re-drive
// inside the grace is a deduped no-op (the child never sees it) → the
// stop's keyless re-queue reaches the fresh child, re-admits the key
// there and clears the guard → later re-drives dedupe on the ledger.
func TestPiBridgeKillDedupe_ReDriveBeforeRequeueIsNoop(t *testing.T) {
	r := newKillDedupeRig(t)
	r.post(`{"type":"prompt","message":"status","dedupeKey":"msg_ob_s"}`)
	r.post(`{"type":"clear_queue"}`)
	r.kill()
	require.Equal(t, 1, r.pol.kills)
	require.EqualValues(t, 2, r.h.Generation(), "the kill reached a new child generation")

	require.True(t, deduped(r.post(`{"type":"prompt","message":"status","dedupeKey":"msg_ob_s"}`)),
		"a re-drive of the drained key inside the grace is the deduped no-op")
	require.Equal(t, 1, r.h.count("prompt"), "the re-drive never reached the fresh child")
	require.True(t, r.b.drainedAwaitingRestore("qhold", "msg_ob_s"), "the guard holds until the re-queue lands")

	env := r.post(`{"type":"follow_up","message":"status"}`)
	require.False(t, deduped(env), "the stop's keyless re-queue is forwarded")
	require.Equal(t, 1, r.h.count("follow_up"))
	require.False(t, r.b.drainedAwaitingRestore("qhold", "msg_ob_s"), "the re-queue clears the guard")

	require.True(t, deduped(r.post(`{"type":"prompt","message":"status","dedupeKey":"msg_ob_s"}`)),
		"after the re-queue the fresh generation's ledger dedupes the re-drive")
	require.Equal(t, 1, r.h.count("prompt"), "exactly one copy in the fresh child")
}

// False-positive direction 1: a key that was never drained before the
// kill (a new message sent after it) is forwarded.
func TestPiBridgeKillDedupe_UndrainedKeyIsForwarded(t *testing.T) {
	r := newKillDedupeRig(t)
	r.post(`{"type":"prompt","message":"status","dedupeKey":"msg_ob_s"}`)
	r.post(`{"type":"clear_queue"}`)
	r.kill()
	require.False(t, r.b.drainedAwaitingRestore("qhold", "msg_ob_new"))
	require.False(t, deduped(r.post(`{"type":"prompt","message":"fresh","dedupeKey":"msg_ob_new"}`)),
		"a key the stop never drained reaches the fresh child")
	require.Equal(t, 2, r.h.count("prompt"))
}

// False-positive direction 2: past the restore grace (the re-queue
// never came — a pause-mode stop, or a failed restore), the re-drive
// is forwarded, so the message is never lost.
func TestPiBridgeKillDedupe_AfterGraceIsForwarded(t *testing.T) {
	prev := bridgeDrainedRestoreGrace
	bridgeDrainedRestoreGrace = 50 * time.Millisecond
	t.Cleanup(func() { bridgeDrainedRestoreGrace = prev })
	r := newKillDedupeRig(t)
	r.post(`{"type":"prompt","message":"status","dedupeKey":"msg_ob_s"}`)
	r.post(`{"type":"clear_queue"}`)
	r.kill()
	time.Sleep(2 * bridgeDrainedRestoreGrace)
	require.False(t, r.b.drainedAwaitingRestore("qhold", "msg_ob_s"))
	require.False(t, deduped(r.post(`{"type":"prompt","message":"status","dedupeKey":"msg_ob_s"}`)),
		"past the grace the re-drive re-prompts the fresh child")
	require.Equal(t, 2, r.h.count("prompt"))
}

// False-positive direction 3: a drain with no kill (the pause-mode
// hold) is not guarded — a new generation re-prompts it
// (TestPiBridgeDedupe_HeldDrainRePromptsInANewGeneration's contract).
func TestPiBridgeKillDedupe_DrainWithoutKillNotGuarded(t *testing.T) {
	r := newKillDedupeRig(t)
	r.post(`{"type":"prompt","message":"status","dedupeKey":"msg_ob_s"}`)
	r.post(`{"type":"clear_queue"}`)
	require.False(t, r.b.drainedAwaitingRestore("qhold", "msg_ob_s"), "no kill: no guard")
}

// A key drained AFTER the kill (a later stop's drain in the fresh
// generation) is not covered by the earlier kill's guard.
func TestPiBridgeKillDedupe_DrainAfterKillNotGuardedByIt(t *testing.T) {
	r := newKillDedupeRig(t)
	r.kill()
	time.Sleep(5 * time.Millisecond)
	r.post(`{"type":"prompt","message":"status","dedupeKey":"msg_ob_s"}`)
	r.post(`{"type":"clear_queue"}`)
	require.False(t, r.b.drainedAwaitingRestore("qhold", "msg_ob_s"))
}
