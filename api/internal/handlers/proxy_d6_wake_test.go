// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package handlers

// proxy_d6_wake_test.go — the D6 escalation's manager-facing wake (the
// 2026-12-14 incident): notify-only logged SEVEN times across 2.5h and
// NOTHING acted — the orchestrator received zero wakes while its
// workers hung for 2–3h. The escalation must WAKE, not log: when the
// alert fires, the hung session's claim is resolved and the wake rides
// the subscription/event surface (the same surface story transitions
// use), fanned out to the containing epic's and project's subscribers.
//
// The pins here own the HANDLER leg (the wake request's shape, cadence,
// and failure posture); the matcher's fan-out and mint pins live in
// api/internal/app (board_subscription_matcher_test.go), the store's
// SQL pins in pkg/board (BoardSuite, CI).

import (
	"context"
	"encoding/json"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/pkg/agentd"
)

// recordingHungWaker is the wake seam's fake: it records every wake
// request verbatim and replays scripted outcomes.
type recordingHungWaker struct {
	mu       sync.Mutex
	calls    []string // workspace ids, in call order
	wakes    []SessionHungWake
	outcomes []SessionHungWakeOutcome // one per call
	errs     []error                  // one per call (nil = success)
}

func (f *recordingHungWaker) script(out SessionHungWakeOutcome, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.outcomes = append(f.outcomes, out)
	f.errs = append(f.errs, err)
}

func (f *recordingHungWaker) WakeSessionHung(_ context.Context, workspaceID string, w SessionHungWake) (SessionHungWakeOutcome, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, workspaceID)
	f.wakes = append(f.wakes, w)
	i := len(f.calls) - 1
	out := SessionHungWakeOutcome{}
	var err error
	if i < len(f.outcomes) {
		out = f.outcomes[i]
	}
	if i < len(f.errs) {
		err = f.errs[i]
	}
	return out, err
}

func (f *recordingHungWaker) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.calls)
}

func (f *recordingHungWaker) last() (string, SessionHungWake) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.calls) == 0 {
		return "", SessionHungWake{}
	}
	return f.calls[len(f.calls)-1], f.wakes[len(f.wakes)-1]
}

// hungWakeStatusz builds a statusz hung on BOTH #1685 windows with
// DETERMINISTIC metrics — the incident's verbatim shape (busy 7354s,
// message silence 7388s).
func hungWakeStatusz() http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(agentd.StatuszResponse{
			Healthy:             true,
			OldestBusySeconds:   7354,
			BusyAges:            map[string]int{"ses-x": 7354},
			LastProgressSeconds: 7388,
		})
	}
}

// TestEscalateHungs_PublishesManagerWake — THE born-red acceptance pin
// (deliverable 3): an injected hung session fires the D6 escalation AND
// the manager wake rides the narrow board seam (the subscription/event
// surface), carrying the session identity, the hang metrics, and the
// claim's story outcome. Pre-fix (notify-only), only the SSE alert and
// the log line exist — the waker is never invoked and the pin reddens.
func TestEscalateHungs_PublishesManagerWake(t *testing.T) {
	origCooldown := busyAlertCooldown
	busyAlertCooldown = time.Hour // deterministic: cooldown spans the test
	t.Cleanup(func() { busyAlertCooldown = origCooldown })

	env, broker := newD6Env(t, hungWakeStatusz())
	sub, done := mustSubscribeWorkspace(t, broker, "ws-1")
	defer done()

	waker := &recordingHungWaker{}
	waker.script(SessionHungWakeOutcome{Published: true, StoryShortID: "tsk-gusty-henna-remembers"}, nil)
	env.handler.SetSessionHungWaker(waker)

	env.handler.escalateHungs([]string{"ws-1"})

	// The notify-only alert is UNCHANGED — the wake is additive, the
	// workspace feed keeps its badge and the policy stays notify-only.
	data := expectWorkspaceAlertEvt(t, sub)
	assert.Equal(t, "notify_only", data["policy"])
	assert.Equal(t, 7354, data["oldest_busy_seconds"], "the alert's evidence is untouched")

	// The wake request carries the session identity, the hang metrics,
	// and the workspace — the claim's story resolution is the seam's
	// job (the handler never holds the board service).
	require.Equal(t, 1, waker.count(), "one wake per escalation — exactly one board wake per cooldown window")
	ws, wake := waker.last()
	assert.Equal(t, "ws-1", ws)
	assert.Equal(t, "ses-x", wake.SessionID, "the session identity rides the wake")
	assert.Equal(t, 7354, wake.OldestBusySeconds, "the busy-age metric rides the wake")
	assert.Equal(t, 7388, wake.LastProgressSeconds, "the message-silence metric rides the wake")

	// The re-alert cooldown gates the WAKE too — the second sweep is
	// inside the cooldown and mints no second wake.
	env.handler.escalateHungs([]string{"ws-1"})
	assert.Equal(t, 1, waker.count(), "the cooldown gates the wake exactly as it gates the alert")
}

// TestEscalateHungs_ManagerWakeUnwiredIsInert: nil seam (board disabled,
// pre-wiring boot) changes nothing — the notify-only alert fires as
// before, nothing panics. The pre-fix posture is preserved bit-for-bit.
func TestEscalateHungs_ManagerWakeUnwiredIsInert(t *testing.T) {
	origCooldown := busyAlertCooldown
	busyAlertCooldown = time.Hour
	t.Cleanup(func() { busyAlertCooldown = origCooldown })

	env, broker := newD6Env(t, hungWakeStatusz())
	sub, done := mustSubscribeWorkspace(t, broker, "ws-1")
	defer done()

	env.handler.escalateHungs([]string{"ws-1"})
	expectWorkspaceAlertEvt(t, sub)
}

// TestEscalateHungs_ManagerWakeFailureIsNotFatal: the wake surface
// failing (the board event INSERT lost, the publisher down) must never
// break the escalation sweep — the alert is the floor; the wake rides
// best-effort on top of it.
func TestEscalateHungs_ManagerWakeFailureIsNotFatal(t *testing.T) {
	origCooldown := busyAlertCooldown
	busyAlertCooldown = time.Hour
	t.Cleanup(func() { busyAlertCooldown = origCooldown })

	env, broker := newD6Env(t, hungWakeStatusz())
	sub, done := mustSubscribeWorkspace(t, broker, "ws-1")
	defer done()

	waker := &recordingHungWaker{}
	waker.script(SessionHungWakeOutcome{}, assert.AnError)
	env.handler.SetSessionHungWaker(waker)

	env.handler.escalateHungs([]string{"ws-1"})

	// The alert STILL fired (the floor holds), the waker WAS called
	// (the failure is loud, not silent), and the sweep survived.
	expectWorkspaceAlertEvt(t, sub)
	require.Equal(t, 1, waker.count())
}

// TestEscalateHungs_ManagerWakeNoClaimIsQuietOutcome: the seam reports
// Published=false when the hung session holds no board claim (no story
// to ride — the SSE alert is that session's surface). The handler
// neither retries nor treats it as a failure.
func TestEscalateHungs_ManagerWakeNoClaimIsQuietOutcome(t *testing.T) {
	origCooldown := busyAlertCooldown
	busyAlertCooldown = time.Hour
	t.Cleanup(func() { busyAlertCooldown = origCooldown })

	env, broker := newD6Env(t, hungWakeStatusz())
	sub, done := mustSubscribeWorkspace(t, broker, "ws-1")
	defer done()

	waker := &recordingHungWaker{}
	waker.script(SessionHungWakeOutcome{Published: false}, nil)
	env.handler.SetSessionHungWaker(waker)

	env.handler.escalateHungs([]string{"ws-1"})

	expectWorkspaceAlertEvt(t, sub)
	require.Equal(t, 1, waker.count(), "the request fires regardless of the outcome — the resolution is the seam's job")
}
