// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package workspace

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/lenaxia/llmsafespaces/controller/internal/metrics"
	"github.com/lenaxia/llmsafespaces/pkg/agent"
	"github.com/lenaxia/llmsafespaces/pkg/agent/opencode"
	"github.com/lenaxia/llmsafespaces/pkg/agent/systemnotices"
	"github.com/lenaxia/llmsafespaces/pkg/agentd"
	v1 "github.com/lenaxia/llmsafespaces/pkg/apis/llmsafespaces/v1"
	"github.com/lenaxia/llmsafespaces/pkg/session"
)

// === #2291: the frozen disk mirror ===
//
// The controller mirrors DiskUsedBytes/DiskTotalBytes from agentd's
// /v1/statusz ONLY on successful polls. When the poll stops completing
// (the #2291 incident: the pod restarted at 22:15, the
// workspace-pw-<id>/admin-token bearer 401s on every scrape), the CRD
// keeps its LAST value indefinitely — the mirror froze at 92% while the
// live filesystem dropped to 51% after a cleanup, and every subsequent
// user message carried the stale warning (8+ identical notices). These
// pins hold the whole class:
//
//   - the successful read stamps DiskUsedAt (the freshness bound the
//     injector reads);
//   - the failed poll freezes the mirror AND surfaces itself (the
//     consecutive-failure counter, the StatuszPollFailed condition,
//     the poll-failure metrics) instead of failing silently;
//   - the recovery resets the signal;
//   - and the end-to-end pin: a workspace whose poll fails keeps a
//     frozen DiskUsedBytes, but the notice goes silent once the
//     reading crosses the injector's max-age bound.

// setupFreshnessTest wires a statusz test server whose behavior the
// returned toggle controls (true = healthy JSON reporting 92% full —
// the incident's mirror shape; false = 401 on every scrape, the
// admin-token drift). Modeled on setupHealthTest but with a MUTABLE
// handler so one fixture can live through both arms of the incident:
// the last successful read, then the poll dying.
func setupFreshnessTest(t *testing.T, name string) (*WorkspaceReconciler, *v1.Workspace, *bool) {
	t.Helper()
	opencode.Register()

	origPort := agentdPort
	origAdminPort := agentdAdminPort
	agentdAdminPort = 0
	agentdPort = 0
	t.Cleanup(func() {
		agentdPort = origPort
		agentdAdminPort = origAdminPort
	})

	healthy := true
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	server := &httptest.Server{
		Listener: listener,
		Config: &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if !healthy {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			_ = json.NewEncoder(w).Encode(agentd.StatuszResponse{
				Healthy: true, Ready: true, Connected: []string{"opencode"},
				ProvidersConfigured: 1, AgentVersion: "1.2.27",
				Disk: &agentd.DiskUsage{UsedBytes: 92, TotalBytes: 100},
			})
		})},
	}
	server.Start()
	t.Cleanup(server.Close)

	_, portStr, _ := net.SplitHostPort(server.Listener.Addr().String())
	agentdPort, _ = strconv.Atoi(portStr)
	agentdAdminPort, _ = strconv.Atoi(portStr)

	sch := testScheme(t)
	ws := makeWorkspace(name, "default", v1.WorkspacePhaseActive)
	past := metav1.NewTime(time.Now().Add(-10 * time.Minute))
	ws.Status.StartTime = &past
	ws.Status.PodIP = "127.0.0.1"

	fc := fake.NewClientBuilder().
		WithScheme(sch).
		WithRuntimeObjects(ws).
		WithStatusSubresource(&v1.Workspace{}).
		Build()

	r := &WorkspaceReconciler{Client: fc, Scheme: sch}
	return r, ws, &healthy
}

// --- Part 1: the freshness stamp ---

func TestEnrichAgentStatus_StampedDiskMirror(t *testing.T) {
	r, ws, healthy := setupFreshnessTest(t, "ws-2291-stamp")
	_ = healthy

	before := time.Now()
	r.enrichAgentStatus(context.Background(), ws, 60*time.Second)

	assert.Equal(t, int64(92), ws.Status.DiskUsedBytes)
	assert.Equal(t, int64(100), ws.Status.DiskTotalBytes)
	require.NotNil(t, ws.Status.DiskUsedAt, "a successful statusz read must stamp DiskUsedAt")
	assert.WithinDuration(t, before, ws.Status.DiskUsedAt.Time, 5*time.Second,
		"DiskUsedAt is the successful-poll timestamp — it must be 'now', not the pod's start")
}

// The stamp ADVANCES on the next successful read — a live workspace
// never looks stale.
func TestEnrichAgentStatus_DiskUsedAtAdvances(t *testing.T) {
	r, ws, _ := setupFreshnessTest(t, "ws-2291-advance")

	r.enrichAgentStatus(context.Background(), ws, 60*time.Second)
	first := *ws.Status.DiskUsedAt

	// The mirror's previous stamp sits far enough in the past that a
	// frozen value would cross the injector's 10m bound.
	ws.Status.DiskUsedAt = &metav1.Time{Time: time.Now().Add(-25 * time.Minute)}
	r.enrichAgentStatus(context.Background(), ws, 60*time.Second)

	require.NotNil(t, ws.Status.DiskUsedAt)
	assert.WithinDuration(t, first.Time, ws.Status.DiskUsedAt.Time, 10*time.Second,
		"a second successful read must re-stamp the mirror")
}

// --- Part 3: the poll failure is observable, not silent ---

func TestEnrichAgentStatus_PollFailure_FreezesMirrorAndSurfaces(t *testing.T) {
	r, ws, healthy := setupFreshnessTest(t, "ws-2291-freeze")

	// The last successful read: the mirror is populated and stamped.
	r.enrichAgentStatus(context.Background(), ws, 60*time.Second)
	frozenAt := *ws.Status.DiskUsedAt

	// The poll dies (the pod restarted; every bearer 401s).
	*healthy = false
	failuresBefore := testutil.ToFloat64(metrics.WorkspaceStatuszPollFailuresTotal.WithLabelValues("ws-2291-freeze", ""))
	consecutiveBefore := testutil.ToFloat64(metrics.WorkspaceStatuszConsecutiveFailures.WithLabelValues("ws-2291-freeze", ""))
	r.enrichAgentStatus(context.Background(), ws, 60*time.Second)

	// The mirror is FROZEN at its last value — the CRD keeps the
	// numbers; only the stamp stops advancing.
	assert.Equal(t, int64(92), ws.Status.DiskUsedBytes, "a failed poll keeps the last mirrored value")
	assert.Equal(t, int64(100), ws.Status.DiskTotalBytes)
	require.NotNil(t, ws.Status.DiskUsedAt)
	assert.True(t, ws.Status.DiskUsedAt.Equal(&frozenAt),
		"DiskUsedAt must stop advancing on a failed poll — that freeze IS the staleness signal")

	// And the failure is now observable on the CRD.
	assert.Equal(t, int32(1), ws.Status.StatuszConsecutiveFailures)
	cond := conditionOfType2291(ws, v1.WorkspaceConditionStatuszPollFailed)
	require.NotNil(t, cond, "a failing poll must arm the StatuszPollFailed condition")
	assert.Equal(t, "True", cond.Status)
	assert.Equal(t, v1.ReasonStatuszPollFailed, cond.Reason)
	assert.Contains(t, cond.Message, "1 consecutive")
	assert.Contains(t, cond.Message, "401")

	// The metrics record it.
	assert.Equal(t, failuresBefore+1, testutil.ToFloat64(metrics.WorkspaceStatuszPollFailuresTotal.WithLabelValues("ws-2291-freeze", "")))
	assert.Equal(t, consecutiveBefore+1, testutil.ToFloat64(metrics.WorkspaceStatuszConsecutiveFailures.WithLabelValues("ws-2291-freeze", "")))
}

func TestEnrichAgentStatus_PollFailure_ConsecutiveCount(t *testing.T) {
	r, ws, healthy := setupFreshnessTest(t, "ws-2291-consecutive")
	r.enrichAgentStatus(context.Background(), ws, 60*time.Second)

	*healthy = false
	r.enrichAgentStatus(context.Background(), ws, 60*time.Second)
	r.enrichAgentStatus(context.Background(), ws, 60*time.Second)

	assert.Equal(t, int32(2), ws.Status.StatuszConsecutiveFailures)
	cond := conditionOfType2291(ws, v1.WorkspaceConditionStatuszPollFailed)
	require.NotNil(t, cond)
	assert.Contains(t, cond.Message, "2 consecutive")
}

func TestEnrichAgentStatus_PollRecovery_ResetsSignal(t *testing.T) {
	r, ws, healthy := setupFreshnessTest(t, "ws-2291-recover")
	r.enrichAgentStatus(context.Background(), ws, 60*time.Second)

	*healthy = false
	r.enrichAgentStatus(context.Background(), ws, 60*time.Second)
	require.Equal(t, int32(1), ws.Status.StatuszConsecutiveFailures)
	require.NotNil(t, conditionOfType2291(ws, v1.WorkspaceConditionStatuszPollFailed))

	// The auth drift is fixed (secret re-synced / pod re-bound): the
	// poll completes again.
	*healthy = true
	r.enrichAgentStatus(context.Background(), ws, 60*time.Second)

	assert.Equal(t, int32(0), ws.Status.StatuszConsecutiveFailures,
		"a completed poll resets the consecutive-failure counter")
	assert.Nil(t, conditionOfType2291(ws, v1.WorkspaceConditionStatuszPollFailed),
		"the condition auto-clears on recovery (absent = steady state, the DiskPressure shape)")
	assert.Equal(t, 0.0, testutil.ToFloat64(metrics.WorkspaceStatuszConsecutiveFailures.WithLabelValues("ws-2291-recover", "")))
}

// --- Part 4: the live class, end-to-end ---

// sendOnlyAdapter is the minimal agent.Adapter the injector touches on
// the Send leg (the nil-embedded interface covers the rest).
type sendOnlyAdapter struct {
	agent.Adapter
	sent string
}

func (f *sendOnlyAdapter) Send(_ context.Context, _, _, _, text string, _ session.SendOpts) (*session.Message, error) {
	f.sent = text
	return &session.Message{ID: "msg_2291"}, nil
}

// crdMirrorUsage reads the Workspace CRD's disk mirror exactly as the
// wiring-layer source (api's crdDiskUsage) does — the same three
// numbers off Status: the pair and its freshness stamp.
type crdMirrorUsage struct{ ws *v1.Workspace }

func (c *crdMirrorUsage) DiskUsage(_ context.Context, _ string) (int64, int64, time.Time, error) {
	var observedAt time.Time
	if c.ws.Status.DiskUsedAt != nil {
		observedAt = c.ws.Status.DiskUsedAt.Time
	}
	return c.ws.Status.DiskUsedBytes, c.ws.Status.DiskTotalBytes, observedAt, nil
}

// The #2291 incident, replayed end-to-end: the poll dies, the CRD's
// mirror is frozen at 92% (ratio 0.92 ≥ the 0.90 warning threshold),
// and yet the notice goes silent once the reading crosses the injector's
// max-age bound — instead of nagging on every subsequent user message.
func TestEnrichAgentStatus_StaleFrozenMirror_NoticeGoesSilent(t *testing.T) {
	r, ws, healthy := setupFreshnessTest(t, "ws-2291-e2e")

	// The last successful read: 92% full, freshly stamped.
	r.enrichAgentStatus(context.Background(), ws, 60*time.Second)

	// The live filesystem is cleaned up while the poll dies — the
	// filesystem drops to 51%, but the CRD's mirror never learns.
	*healthy = false
	r.enrichAgentStatus(context.Background(), ws, 60*time.Second)

	// Freshness within the bound: the notice still fires (the mirror
	// was just read; the user is genuinely at 92%).
	fresh := &sendOnlyAdapter{}
	decorated := systemnotices.Wrap(fresh, &crdMirrorUsage{ws: ws})
	_, err := decorated.Send(context.Background(), "u1", "ws-2291-e2e", "ses_1", "hello", session.SendOpts{})
	require.NoError(t, err)
	assert.True(t, isNotice(fresh.sent), "a FRESH 92% reading must still warn")

	// ... and the poll keeps failing. The bound crosses; the mirror is
	// unchanged (frozen at 92%) but the notice must go silent.
	*ws.Status.DiskUsedAt = metav1.Time{Time: time.Now().Add(-25 * time.Minute)}
	r.enrichAgentStatus(context.Background(), ws, 60*time.Second)
	assert.Equal(t, int64(92), ws.Status.DiskUsedBytes, "the mirror is still frozen at its last value")
	require.NotNil(t, ws.Status.DiskUsedAt)

	stale := &sendOnlyAdapter{}
	decorated = systemnotices.Wrap(stale, &crdMirrorUsage{ws: ws})
	for i := 0; i < 3; i++ { // every subsequent message, not just the first
		_, err = decorated.Send(context.Background(), "u1", "ws-2291-e2e", "ses_1", "hello again", session.SendOpts{})
		require.NoError(t, err)
		assert.False(t, isNotice(stale.sent),
			"a reading older than the max-age bound must never trip the notice (message %d)", i+1)
		assert.Equal(t, "hello again", stale.sent)
	}
}

func conditionOfType2291(ws *v1.Workspace, condType v1.WorkspaceConditionType) *v1.WorkspaceCondition {
	for i := range ws.Status.Conditions {
		if ws.Status.Conditions[i].Type == condType {
			return &ws.Status.Conditions[i]
		}
	}
	return nil
}

func isNotice(text string) bool {
	return strings.HasPrefix(text, "System notice:")
}

// --- review r1: the alerting gauge must be releasable ---
//
// The consecutive-failure gauge is "nonzero means the disk mirror is
// frozen" — an alert reads it. A workspace deleted (or suspended)
// while its polls were failing must not hold that alert open forever:
// the series dies with the pod, the same RC-A r1 convergence rule
// clearAgentdSkewGauge established.

func TestHandleTerminating_ClearsStatuszConsecutiveFailuresGauge(t *testing.T) {
	ws := wsForTerminate("ws-2291-term")
	pwSecret := makePasswordSecret("ws-2291-term", "default")
	r := reconcilerFor(t, ws, pwSecret)

	// The workspace died while its polls were failing: the frozen-mirror
	// alert is armed.
	metrics.WorkspaceStatuszConsecutiveFailures.WithLabelValues("ws-2291-term", "").Set(3)

	_, err := r.Reconcile(context.Background(), reqFor("ws-2291-term", "default"))
	require.NoError(t, err)

	assert.False(t, metrics.WorkspaceStatuszConsecutiveFailures.DeleteLabelValues("ws-2291-term", ""),
		"termination must have DELETED the series — an alert keyed on the frozen-mirror gauge can never converge for a deleted workspace otherwise (the RC-A r1 convergence rule)")
}

func TestHandleSuspending_ClearsStatuszConsecutiveFailuresGauge(t *testing.T) {
	// A suspended workspace has no pod to poll: the failure signal is
	// meaningless while suspended and must not hold the alert.
	ws := makeWorkspace("ws-2291-susp", "default", v1.WorkspacePhaseSuspending)
	ws.Finalizers = []string{WorkspaceFinalizer}
	ws.Status.PVCName = "workspace-ws-2291-susp"
	pwSecret := makePasswordSecret("ws-2291-susp", "default")
	r := reconcilerFor(t, ws, pwSecret)

	metrics.WorkspaceStatuszConsecutiveFailures.WithLabelValues("ws-2291-susp", "").Set(2)

	_, err := r.Reconcile(context.Background(), reqFor("ws-2291-susp", "default"))
	require.NoError(t, err)

	assert.False(t, metrics.WorkspaceStatuszConsecutiveFailures.DeleteLabelValues("ws-2291-susp", ""),
		"suspension must have DELETED the series — the rebuilt pod's first successful poll re-arms it")
}

func TestRestartAgentPod_ClearsStatuszConsecutiveFailuresGauge(t *testing.T) {
	// A restarted pod gets a fresh statusz bearer path — the old failure
	// run is meaningless and must not keep the frozen-mirror alert armed
	// while the rebuilt pod's first successful poll re-arms it.
	ws := makeWorkspace("ws-2291-restart", "default", v1.WorkspacePhaseActive)
	ws.Status.PodName = podName("ws-2291-restart", string(ws.UID))
	ws.Status.PodIP = "10.0.0.5"
	ws.Status.StatuszConsecutiveFailures = 2
	r := reconcilerFor(t, ws)

	metrics.WorkspaceStatuszConsecutiveFailures.WithLabelValues("ws-2291-restart", "").Set(2)

	r.restartAgentPod(context.Background(), ws)

	assert.Zero(t, ws.Status.StatuszConsecutiveFailures,
		"the counter restarts at zero with the series — the first post-release failure re-arms a fresh series at 1, never stale_count+1 (the ConsecutiveHealthFailures parity)")
	assert.False(t, metrics.WorkspaceStatuszConsecutiveFailures.DeleteLabelValues("ws-2291-restart", ""),
		"the pod restart must have DELETED the series — the rebuilt pod's first successful poll re-arms it")
}

func TestEnterRecovery_ClearsStatuszConsecutiveFailuresGauge(t *testing.T) {
	// enterRecovery is the single funnel for every failure class's
	// Active exit (crashloop, infra, image pull, OOM) — the failed pod
	// is dead or dying, so its frozen-mirror alert dies with it and the
	// CRD counter restarts at zero: a workspace cycling recovery (pod
	// dead, backoff window in Creating with no poll possible) must not
	// carry the previous pod's stale signal through the no-pod window.
	ws := makeWorkspace("ws-2291-recov", "default", v1.WorkspacePhaseActive)
	ws.Status.StatuszConsecutiveFailures = 3
	r := reconcilerFor(t, ws)

	metrics.WorkspaceStatuszConsecutiveFailures.WithLabelValues("ws-2291-recov", "").Set(3)

	_, err := r.enterRecovery(context.Background(), ws, FailureClassProcess)
	require.NoError(t, err)

	assert.Equal(t, v1.WorkspacePhaseCreating, ws.Status.Phase)
	assert.Zero(t, ws.Status.StatuszConsecutiveFailures,
		"the old failure run is meaningless after the pod death — the counter restarts at zero with the series")
	assert.False(t, metrics.WorkspaceStatuszConsecutiveFailures.DeleteLabelValues("ws-2291-recov", ""),
		"enterRecovery must have DELETED the series — a workspace cycling recovery never pages on a previous pod's stale poll-failure run")
}

func TestHandleFailed_NoPod_ClearsStatuszConsecutiveFailuresGauge(t *testing.T) {
	// The Failed-phase self-heal branch with no pod: no poll is
	// possible, so the frozen-mirror alert must not stay armed through
	// the Failed→Creating window, and the counter must not re-arm the
	// deleted series at stale_count+1 on the rebuilt pod's first failure.
	ws := makeWorkspace("ws-2291-failed", "default", v1.WorkspacePhaseFailed)
	ws.Status.StatuszConsecutiveFailures = 2
	r := reconcilerFor(t, ws)

	metrics.WorkspaceStatuszConsecutiveFailures.WithLabelValues("ws-2291-failed", "").Set(2)

	_, err := r.Reconcile(context.Background(), reqFor("ws-2291-failed", "default"))
	require.NoError(t, err)

	updated := &v1.Workspace{}
	require.NoError(t, r.Get(context.Background(),
		types.NamespacedName{Name: "ws-2291-failed", Namespace: "default"}, updated))
	assert.Equal(t, v1.WorkspacePhaseCreating, updated.Status.Phase,
		"sanity: the no-pod self-heal branch must have run")
	assert.Zero(t, updated.Status.StatuszConsecutiveFailures,
		"the persisted counter must have restarted at zero with the released series")
	assert.False(t, metrics.WorkspaceStatuszConsecutiveFailures.DeleteLabelValues("ws-2291-failed", ""),
		"the no-pod self-heal must have DELETED the series — an alert keyed on the frozen-mirror gauge can never converge otherwise")
}

func TestRestartAgentPod_ReleaseRetiresStatuszPollFailedCondition(t *testing.T) {
	// r3: the release retires the whole old run — gauge, counter, AND
	// condition. With the counter zeroed at release but the condition
	// left armed, recordStatuszPollSuccess's counter==0 early return
	// means the stale True condition ("poll failed N consecutive
	// time(s)… frozen since …") never comes off — a workspace that had
	// a failing poll run and then rebuilt healthy would carry a
	// confidently-wrong frozen-mirror signal forever.
	ws := makeWorkspace("ws-2291-cond", "default", v1.WorkspacePhaseActive)
	ws.Status.PodName = podName("ws-2291-cond", string(ws.UID))
	ws.Status.PodIP = "10.0.0.6"
	ws.Status.DiskUsedAt = &metav1.Time{Time: time.Now().Add(-20 * time.Minute)}
	r := reconcilerFor(t, ws)

	// Arm the failure signal the way production does: a failed poll.
	r.recordStatuszPollFailure(context.Background(), ws,
		fmt.Errorf("statusz: 401 Unauthorized"))
	require.NotNil(t, conditionOfType2291(ws, v1.WorkspaceConditionStatuszPollFailed),
		"sanity: the failed poll must have armed the condition")
	require.Equal(t, int32(1), ws.Status.StatuszConsecutiveFailures)

	// The release: the pod dies and the controller restarts it.
	r.restartAgentPod(context.Background(), ws)

	assert.Nil(t, conditionOfType2291(ws, v1.WorkspaceConditionStatuszPollFailed),
		"the release must retire the condition with the gauge and counter — the rebuilt pod's first successful poll re-arms a fresh signal, and it must not page on the old run")
	assert.Zero(t, ws.Status.StatuszConsecutiveFailures)
	assert.False(t, metrics.WorkspaceStatuszConsecutiveFailures.DeleteLabelValues("ws-2291-cond", ""),
		"the release must have DELETED the series")

	// The next successful poll must keep it retired — the early-return
	// path is safe only because the release was a remover too.
	r.recordStatuszPollSuccess(ws)
	assert.Nil(t, conditionOfType2291(ws, v1.WorkspaceConditionStatuszPollFailed),
		"a completed poll after the release must not resurrect the stale condition")
	assert.Zero(t, ws.Status.StatuszConsecutiveFailures)
}
