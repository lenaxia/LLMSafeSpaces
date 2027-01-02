// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

// pi_queue_hold_test.go — tsk-level-seasoning-seizes: the bridge's
// dedupe ledger and the idle reap must never drop a message that lives
// only in pi's in-memory queue (or in an abort's drained copy).

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"go.uber.org/zap"

	"github.com/lenaxia/llmsafespaces/pkg/agentd"
)

// scriptedHandle answers each command type with a fixed envelope and
// counts what reached the child. gen is the child generation.
type scriptedHandle struct {
	mu    sync.Mutex
	gen   uint64
	calls map[string]int
	reply map[string]string
}

func (h *scriptedHandle) Call(ctx context.Context, cmd map[string]any) ([]byte, error) {
	return h.CallRaw(ctx, cmd)
}

func (h *scriptedHandle) CallRaw(_ context.Context, cmd map[string]any) ([]byte, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	t := commandTypeOf(cmd)
	if h.calls == nil {
		h.calls = map[string]int{}
	}
	h.calls[t]++
	if r, ok := h.reply[t]; ok {
		return []byte(r), nil
	}
	return []byte(`{"type":"response","command":"` + t + `","success":true}`), nil
}

func (h *scriptedHandle) Generation() uint64 {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.gen
}
func (h *scriptedHandle) Restarts() int { return 0 }

func (h *scriptedHandle) count(t string) int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.calls[t]
}

type scriptedPolicy struct{ handle *scriptedHandle }

func (p *scriptedPolicy) Attach(context.Context, string) (piSessionHandle, error) {
	return p.handle, nil
}
func (p *scriptedPolicy) Release(string)                  {}
func (p *scriptedPolicy) Snapshot() harnessStatusSnapshot { return harnessStatusSnapshot{} }
func (p *scriptedPolicy) ReconcileDir()                   {}
func (p *scriptedPolicy) HealthPoll(context.Context)      {}
func (p *scriptedPolicy) ReapIdle(time.Time) int          { return 0 }
func (p *scriptedPolicy) Shutdown(context.Context) error  { return nil }

func newScriptedBridge(t *testing.T, h *scriptedHandle) func(body string) map[string]any {
	t.Helper()
	withTestLogger(t)
	sup := &piSupervisor{log: zap.NewNop(), policy: &scriptedPolicy{handle: h}, agg: newPiStateAggregator(), pollEvery: time.Hour}
	handler := newPiBridge(sup, "test-bridge-pw").handler()
	return func(body string) map[string]any {
		req := httptest.NewRequest(http.MethodPost, "/v1/pi/sessions/qhold/rpc", strings.NewReader(body))
		req.SetBasicAuth(agentd.AuthUsername, "test-bridge-pw")
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		var env map[string]any
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &env))
		return env
	}
}

func deduped(env map[string]any) bool {
	d, _ := env["data"].(map[string]any)
	v, _ := d["deduped"].(bool)
	return v
}

// pi REFUSED the prompt (success:false — "Cannot submit a prompt while
// compaction is in progress"): the child does not hold it, so the
// key must not dedupe the re-drive. Pre-fix the key stayed admitted
// and every re-drive answered "handled": the message was acked and
// never delivered.
func TestPiBridgeDedupe_RefusedPromptReleasesTheKey(t *testing.T) {
	h := &scriptedHandle{gen: 1, reply: map[string]string{
		"prompt": `{"type":"response","command":"prompt","success":false,"error":"Cannot submit a prompt while compaction is in progress. Wait for compaction to finish and retry."}`,
	}}
	post := newScriptedBridge(t, h)
	first := post(`{"type":"prompt","message":"status","dedupeKey":"msg_ob_1"}`)
	require.Equal(t, false, first["success"])

	h.mu.Lock()
	h.reply["prompt"] = `{"type":"response","command":"prompt","success":true,"data":{"disposition":"queued"}}`
	h.mu.Unlock()
	second := post(`{"type":"prompt","message":"status","dedupeKey":"msg_ob_1"}`)
	require.False(t, deduped(second), "the re-drive must reach the child")
	require.Equal(t, 2, h.count("prompt"))
}

// An abort drains a keyed message and the child restarts before the
// re-queue: the re-queue lands in the new generation, and the bridge
// re-admits the key there, so the delivery ledger's held re-drive
// dedupes against the re-queued copy instead of queueing a duplicate.
func TestPiBridgeDedupe_DrainRestoreKeepsKeyAcrossRestart(t *testing.T) {
	h := &scriptedHandle{gen: 1, reply: map[string]string{
		"prompt":      `{"type":"response","command":"prompt","success":true,"data":{"disposition":"queued"}}`,
		"follow_up":   `{"type":"response","command":"follow_up","success":true,"data":{"disposition":"queued"}}`,
		"clear_queue": `{"type":"response","command":"clear_queue","success":true,"data":{"steering":[],"followUp":["Continue","status"]}}`,
	}}
	post := newScriptedBridge(t, h)
	post(`{"type":"prompt","message":"Continue","dedupeKey":"msg_ob_c"}`)
	post(`{"type":"prompt","message":"status","dedupeKey":"msg_ob_s"}`)
	post(`{"type":"clear_queue"}`)
	post(`{"type":"abort"}`)

	h.mu.Lock()
	h.gen = 2 // the child restarts between the drain and the re-queue
	h.mu.Unlock()
	post(`{"type":"follow_up","message":"Continue"}`)
	post(`{"type":"follow_up","message":"status"}`)

	require.True(t, deduped(post(`{"type":"prompt","message":"Continue","dedupeKey":"msg_ob_c"}`)))
	require.True(t, deduped(post(`{"type":"prompt","message":"status","dedupeKey":"msg_ob_s"}`)))
	require.Equal(t, 2, h.count("prompt"), "no duplicate prompt for a re-queued message")
}

// A held (pause-mode) drain that is never re-queued, with the child
// restarting while it is held: inside the restore grace the new
// generation still dedupes (the bridge cannot tell a pause from an
// ordinary abort whose re-queue is on its way), past the grace the
// re-drive re-prompts it, so it is never lost, and the RESUME re-queue
// that follows is swallowed, so it is not delivered twice.
func TestPiBridgeDedupe_HeldDrainRePromptsInANewGeneration(t *testing.T) {
	h := &scriptedHandle{gen: 1, reply: map[string]string{
		"prompt":      `{"type":"response","command":"prompt","success":true,"data":{"disposition":"queued"}}`,
		"follow_up":   `{"type":"response","command":"follow_up","success":true,"data":{"disposition":"queued"}}`,
		"clear_queue": `{"type":"response","command":"clear_queue","success":true,"data":{"steering":[],"followUp":["status"]}}`,
	}}
	post := newScriptedBridge(t, h)
	post(`{"type":"prompt","message":"status","dedupeKey":"msg_ob_s"}`)
	post(`{"type":"clear_queue"}`)
	require.True(t, deduped(post(`{"type":"prompt","message":"status","dedupeKey":"msg_ob_s"}`)),
		"while held, the same child keeps deduping (the RESUME re-queue delivers it)")

	h.mu.Lock()
	h.gen = 2
	h.mu.Unlock()
	require.True(t, deduped(post(`{"type":"prompt","message":"status","dedupeKey":"msg_ob_s"}`)),
		"inside the grace a new generation still dedupes the drained key")

	prev := bridgeDrainedRestoreGrace
	bridgeDrainedRestoreGrace = 0
	t.Cleanup(func() { bridgeDrainedRestoreGrace = prev })
	require.False(t, deduped(post(`{"type":"prompt","message":"status","dedupeKey":"msg_ob_s"}`)),
		"past the grace the new generation re-prompts the held message")
	post(`{"type":"follow_up","message":"status"}`) // the RESUME re-queue
	require.Equal(t, 0, h.count("follow_up"), "the late RESUME re-queue is swallowed: no second copy")
	require.Equal(t, 2, h.count("prompt"))
}

// The flake behind TestPiAbort_ChildRestartBetweenDrainAndRequeue: the
// delivery ledger's held re-drive runs on its own timer, so it can land
// after the child restarted and before the abort's re-queue reached the
// new child. The new generation's ledger does not hold the key yet;
// pre-fix the re-drive was forwarded and the message was queued twice.
func TestPiBridgeDedupe_RedriveBetweenRestartAndRequeueDedupes(t *testing.T) {
	h := &scriptedHandle{gen: 1, reply: map[string]string{
		"prompt":      `{"type":"response","command":"prompt","success":true,"data":{"disposition":"queued"}}`,
		"follow_up":   `{"type":"response","command":"follow_up","success":true,"data":{"disposition":"queued"}}`,
		"clear_queue": `{"type":"response","command":"clear_queue","success":true,"data":{"steering":[],"followUp":["Continue","status"]}}`,
	}}
	post := newScriptedBridge(t, h)
	post(`{"type":"prompt","message":"Continue","dedupeKey":"msg_ob_c"}`)
	post(`{"type":"prompt","message":"status","dedupeKey":"msg_ob_s"}`)
	post(`{"type":"clear_queue"}`)
	post(`{"type":"abort"}`)

	h.mu.Lock()
	h.gen = 2 // the child restarts between the drain and the re-queue
	h.mu.Unlock()
	require.True(t, deduped(post(`{"type":"prompt","message":"status","dedupeKey":"msg_ob_s"}`)),
		"a re-drive before the re-queue dedupes against the drained copy")
	post(`{"type":"follow_up","message":"Continue"}`)
	require.True(t, deduped(post(`{"type":"prompt","message":"status","dedupeKey":"msg_ob_s"}`)),
		"a re-drive between the re-queued messages dedupes")
	post(`{"type":"follow_up","message":"status"}`)
	require.True(t, deduped(post(`{"type":"prompt","message":"status","dedupeKey":"msg_ob_s"}`)))
	require.True(t, deduped(post(`{"type":"prompt","message":"Continue","dedupeKey":"msg_ob_c"}`)))

	require.Equal(t, 2, h.count("prompt"), "no re-drive reached the child")
	require.Equal(t, 2, h.count("follow_up"), "every drained message re-queued exactly once")
}

// The restore re-admits the key and clears its drained mark in ONE
// lock section. A re-drive landing the instant the restore releases
// b.mu must see the key in the ledger and dedupe as "queued". A restore
// split into remove-then-admit leaves the key in neither place at that
// point, and the re-drive would be forwarded: a duplicate.
func TestPiBridgeDedupe_RedriveAtRestoreUnlockDedupes(t *testing.T) {
	h := &scriptedHandle{gen: 1, reply: map[string]string{
		"prompt":      `{"type":"response","command":"prompt","success":true,"data":{"disposition":"queued"}}`,
		"follow_up":   `{"type":"response","command":"follow_up","success":true,"data":{"disposition":"queued"}}`,
		"clear_queue": `{"type":"response","command":"clear_queue","success":true,"data":{"steering":[],"followUp":["status"]}}`,
	}}
	post := newScriptedBridge(t, h)
	post(`{"type":"prompt","message":"status","dedupeKey":"msg_ob_s"}`)
	post(`{"type":"clear_queue"}`)
	h.mu.Lock()
	h.gen = 2
	h.mu.Unlock()

	var atUnlock map[string]any
	bridgeRestoreUnlockedHook = func(key string) {
		require.Equal(t, "msg_ob_s", key)
		atUnlock = post(`{"type":"prompt","message":"status","dedupeKey":"msg_ob_s"}`)
	}
	t.Cleanup(func() { bridgeRestoreUnlockedHook = nil })
	post(`{"type":"follow_up","message":"status"}`)

	require.NotNil(t, atUnlock, "the hook ran inside the restore")
	require.True(t, deduped(atUnlock), "a re-drive at the restore's unlock dedupes")
	d, _ := atUnlock["data"].(map[string]any)
	require.Equal(t, "queued", d["forwarded"], "the row stays held: pi only queued the re-queued copy")
	require.Equal(t, 1, h.count("prompt"), "no re-drive reached the child")
	require.Equal(t, 1, h.count("follow_up"))
}

// After an abort the child is idle holding the re-queued messages (pi
// does not run them until the next wake). The idle reap must not
// release it: pi's queue is in memory, and releasing the child drops
// the messages.
func TestIdleReap_ChildHoldingQueuedInputNeverReaped(t *testing.T) {
	f := newReapFixture(t, reapConfig{
		idleTTL:          50 * time.Millisecond,
		neverPromptedTTL: 50 * time.Millisecond,
	})
	f.writeTranscript(t, "reap_queued1", time.Hour)
	attachWait(t, f.policy, "reap_queued1")

	raw := []byte(`{"type":"queue_update","steering":[],"followUp":["Continue","status"]}`)
	f.agg.ApplyEvent("reap_queued1", &piRecord{Type: "queue_update"}, raw, time.Now())

	time.Sleep(100 * time.Millisecond)
	require.Equal(t, 0, f.policy.ReapIdle(time.Now()), "a child holding queued input is never reaped")
	require.Equal(t, 1, f.policy.childCount())

	// Delivered (the queue empties): the child is reapable again.
	raw = []byte(`{"type":"queue_update","steering":[],"followUp":[]}`)
	f.agg.ApplyEvent("reap_queued1", &piRecord{Type: "queue_update"}, raw, time.Now())
	require.Equal(t, 1, f.policy.ReapIdle(time.Now()))
}

// get_state's pendingMessageCount refreshes the same truth on the
// health poll (a missed queue_update cannot leave a child reapable).
func TestPiState_PendingMessageCountFromStatePoll(t *testing.T) {
	agg := newPiStateAggregator()
	agg.ApplyStatePoll("s1", json.RawMessage(`{"isStreaming":false,"pendingMessageCount":2}`), time.Now())
	require.True(t, agg.unreleasableSession("s1"))
	agg.ApplyStatePoll("s1", json.RawMessage(`{"isStreaming":false,"pendingMessageCount":0}`), time.Now())
	require.False(t, agg.unreleasableSession("s1"))
	agg.ApplyStatePoll("s1", json.RawMessage(`{"isStreaming":false,"pendingMessageCount":1}`), time.Now())
	agg.GenerationStart("s1", 2)
	require.False(t, agg.unreleasableSession("s1"), "a fresh child starts with an empty queue")
}

// The no-op answer names pi's disposition for the forward it dedupes
// against: a key whose message STARTED a run is durable (the boot
// replay's re-drive admits on it), one pi only queued is not (the
// re-drive stays held), and a re-queued key reads queued again.
func TestPiBridgeDedupe_NoopCarriesForwardedDisposition(t *testing.T) {
	h := &scriptedHandle{gen: 1, reply: map[string]string{
		"prompt":      `{"type":"response","command":"prompt","success":true,"data":{"disposition":"started"}}`,
		"follow_up":   `{"type":"response","command":"follow_up","success":true,"data":{"disposition":"queued"}}`,
		"clear_queue": `{"type":"response","command":"clear_queue","success":true,"data":{"steering":[],"followUp":["second"]}}`,
	}}
	post := newScriptedBridge(t, h)
	forwarded := func(env map[string]any) string {
		d, _ := env["data"].(map[string]any)
		v, _ := d["forwarded"].(string)
		return v
	}
	post(`{"type":"prompt","message":"first","dedupeKey":"k1"}`)
	require.Equal(t, "started", forwarded(post(`{"type":"prompt","message":"first","dedupeKey":"k1"}`)))

	h.mu.Lock()
	h.reply["prompt"] = `{"type":"response","command":"prompt","success":true,"data":{"disposition":"queued"}}`
	h.mu.Unlock()
	post(`{"type":"prompt","message":"second","dedupeKey":"k2"}`)
	require.Equal(t, "queued", forwarded(post(`{"type":"prompt","message":"second","dedupeKey":"k2"}`)))

	post(`{"type":"clear_queue"}`)
	post(`{"type":"follow_up","message":"second"}`)
	require.Equal(t, "queued", forwarded(post(`{"type":"prompt","message":"second","dedupeKey":"k2"}`)))
}

// A drained key nobody re-queues (the pause-mode abort, or a failed
// restore) is released to the re-drive after the grace, and a late
// keyless re-queue of the same message is then swallowed: delivered
// exactly once, never lost.
func TestPiBridgeDedupe_UnrestoredDrainIsRepromptedOnce(t *testing.T) {
	h := &scriptedHandle{gen: 1, reply: map[string]string{
		"prompt":      `{"type":"response","command":"prompt","success":true,"data":{"disposition":"queued"}}`,
		"follow_up":   `{"type":"response","command":"follow_up","success":true,"data":{"disposition":"queued"}}`,
		"clear_queue": `{"type":"response","command":"clear_queue","success":true,"data":{"steering":[],"followUp":["status"]}}`,
	}}
	post := newScriptedBridge(t, h)
	post(`{"type":"prompt","message":"status","dedupeKey":"msg_ob_s"}`)
	post(`{"type":"clear_queue"}`) // the pause-mode abort: no re-queue follows
	require.True(t, deduped(post(`{"type":"prompt","message":"status","dedupeKey":"msg_ob_s"}`)),
		"inside the grace the re-drive still dedupes (an ordinary abort's re-queue is on its way)")

	prev := bridgeDrainedRestoreGrace
	bridgeDrainedRestoreGrace = 0
	t.Cleanup(func() { bridgeDrainedRestoreGrace = prev })
	require.False(t, deduped(post(`{"type":"prompt","message":"status","dedupeKey":"msg_ob_s"}`)),
		"past the grace the re-drive re-prompts the drained message")
	require.Equal(t, 2, h.count("prompt"))
	require.True(t, deduped(post(`{"type":"prompt","message":"status","dedupeKey":"msg_ob_s"}`)),
		"re-prompted once; later re-drives dedupe again")

	post(`{"type":"follow_up","message":"status"}`) // a late re-queue of the same message
	require.Equal(t, 0, h.count("follow_up"), "the late re-queue is swallowed: no second copy")
}
