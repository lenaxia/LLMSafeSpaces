// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package workspace

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/tools/record"

	"github.com/lenaxia/llmsafespaces/controller/internal/metrics"
	"github.com/lenaxia/llmsafespaces/pkg/agent/opencode"
	"github.com/lenaxia/llmsafespaces/pkg/agentd"
	v1 "github.com/lenaxia/llmsafespaces/pkg/apis/llmsafespaces/v1"
)

// idle_suspend_veto_test.go — the born-red pin for the idle-suspend BOARD
// VETO (tsk-fuzzy-whistle-recants; 2026-12-15 incident, workspace b7e9c337:
// the workspace suspended with SIX pending board stories because the
// heuristic counted live sessions/leases and the rows sat between claim
// cycles). Pre-fix, every test that asserts NOT-suspended here reddens:
// the idle branch suspended unconditionally once the threshold crossed.
//
// The pin's four arms (the deliverable):
//  1. pending rows + no live sessions at the threshold ⇒ NOT suspended,
//     with the counts on the why-not-suspended surface (condition + event
//     + log inputs);
//  2. the deferral is observable (IdleSuspendDeferred condition carries
//     the pending-work counts);
//  3. an explicit owner suspend (Spec.Suspend=true) overrides the veto;
//  4. the same workspace with an EMPTY board still suspends (pre-fix
//     semantics preserved — the veto is additive, not a blanket).

// stubBoardPendingClient is a canned answer for the veto consult.
type stubBoardPendingClient struct {
	counts *BoardPendingWork
	ok     bool
	calls  int
}

func (s *stubBoardPendingClient) GetBoardPendingWork(context.Context, string) (*BoardPendingWork, bool) {
	s.calls++
	return s.counts, s.ok
}

// incidentCounts is the b7e9c337 board at suspend time: six pending rows
// (four backlog, one re-queued in_progress, one failed terminus) across two
// projects targeting the workspace — and zero live sessions, zero live
// leases (the rows were between claim cycles).
func incidentCounts() *BoardPendingWork {
	return &BoardPendingWork{
		Total:        6,
		Backlog:      4,
		InProgress:   1,
		InReview:     0,
		Failed:       1,
		PendingInput: 0,
		Projects:     2,
	}
}

// idleVetoFixture builds an Active workspace whose idle timer is past its
// threshold: AutoSuspend enabled (60s), last activity ten minutes ago, a
// Running pod, the password secret present, restart generation observed —
// the shape the 2026-12-15 workspace presented to the heuristic.
func idleVetoFixture(t *testing.T, r *WorkspaceReconciler, name string) *v1.Workspace {
	t.Helper()
	r.Recorder = record.NewFakeRecorder(64)
	ws := makeWorkspace(name, "default", v1.WorkspacePhaseActive)
	ws.Spec.AutoSuspend = &v1.WorkspaceAutoSuspend{Enabled: true, IdleTimeoutSeconds: 60}
	if ws.Annotations == nil {
		ws.Annotations = map[string]string{}
	}
	ws.Annotations[v1.AnnotationLastActivityAt] = time.Now().Add(-10 * time.Minute).UTC().Format(time.RFC3339)
	ws.Status.ObservedRestartGeneration = ws.Spec.RestartGeneration
	ws.Status.StartTime = &metav1.Time{}
	require.NoError(t, r.Create(context.Background(), ws))

	pw := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: passwordSecretName(name), Namespace: "default"},
		Data:       map[string][]byte{"password": []byte("test-token")},
	}
	require.NoError(t, r.Create(context.Background(), pw))

	require.NoError(t, r.Create(context.Background(), makeRunningPod(podName(ws.Name, string(ws.UID)), "default", "10.0.0.9")))
	return ws
}

func idleSuspendDeferredCondition(ws *v1.Workspace) *v1.WorkspaceCondition {
	for i := range ws.Status.Conditions {
		if ws.Status.Conditions[i].Type == v1.WorkspaceConditionIdleSuspendDeferred {
			return &ws.Status.Conditions[i]
		}
	}
	return nil
}

func drainEvents(r *WorkspaceReconciler) []string {
	fake, ok := r.Recorder.(*record.FakeRecorder)
	if !ok {
		return nil
	}
	var out []string
	for {
		select {
		case e := <-fake.Events:
			out = append(out, e)
		default:
			return out
		}
	}
}

// TestIdleSuspendDeferredByPendingBoardWork is THE born-red pin (deliverable
// arm 4, first half): pending rows + no live sessions at the idle threshold
// ⇒ NOT suspended. Pre-fix this suspended — the incident.
func TestIdleSuspendDeferredByPendingBoardWork(t *testing.T) {
	r := reconcilerFor(t)
	ws := idleVetoFixture(t, r, "ws-veto-pending")
	stub := &stubBoardPendingClient{counts: incidentCounts(), ok: true}
	r.BoardPendingClient = stub

	res, err := r.handleActive(context.Background(), ws)
	require.NoError(t, err)

	require.Equal(t, v1.WorkspacePhaseActive, ws.Status.Phase,
		"pending board rows must VETO the automatic idle-suspend")
	require.Greater(t, stub.calls, 0, "the idle branch must consult the board before suspending")
	require.Greater(t, res.RequeueAfter, time.Duration(0),
		"the deferred workspace must requeue so the next consult observes grants/settlements")

	// Deliverable arm 2 — the veto is observable: the CRD surface carries
	// the pending-work counts.
	cond := idleSuspendDeferredCondition(ws)
	require.NotNil(t, cond, "IdleSuspendDeferred condition must be set")
	require.Equal(t, "True", cond.Status)
	require.Equal(t, string(v1.ReasonIdleSuspendDeferredByBoardWork), cond.Reason)
	require.Contains(t, cond.Message, "6 pending row(s)")
	require.Contains(t, cond.Message, "4 backlog")
	require.Contains(t, cond.Message, "1 in_progress")
	require.Contains(t, cond.Message, "1 failed")
	require.Contains(t, cond.Message, "2 project(s)")

	events := drainEvents(r)
	require.Len(t, events, 1, "the veto emits one edge-triggered event")
	require.Contains(t, events[0], "IdleSuspendDeferred")
	require.Contains(t, events[0], "6 pending row(s)")
}

// TestIdleSuspendProceedsOnEmptyBoard is the pin's control arm (deliverable
// arm 4, second half): the SAME workspace shape with an EMPTY board still
// suspends — exactly the pre-fix semantics, unchanged.
func TestIdleSuspendProceedsOnEmptyBoard(t *testing.T) {
	r := reconcilerFor(t)
	ws := idleVetoFixture(t, r, "ws-veto-empty")
	r.BoardPendingClient = &stubBoardPendingClient{counts: &BoardPendingWork{}, ok: true}

	_, err := r.handleActive(context.Background(), ws)
	require.NoError(t, err)

	require.Equal(t, v1.WorkspacePhaseSuspending, ws.Status.Phase,
		"an authoritative-empty board must not block the automatic idle-suspend")
	require.Nil(t, idleSuspendDeferredCondition(ws),
		"no lingering IdleSuspendDeferred condition may outlive the proceed")
}

// TestIdleSuspendProceedsWhenClientUnwired pins the inert-seam contract:
// nil BoardPendingClient (feature off) ⇒ today's pre-fix semantics, no
// consult, no condition.
func TestIdleSuspendProceedsWhenClientUnwired(t *testing.T) {
	r := reconcilerFor(t)
	ws := idleVetoFixture(t, r, "ws-veto-unwired")
	require.Nil(t, r.BoardPendingClient, "reconcilerFor must default to the unwired seam")

	_, err := r.handleActive(context.Background(), ws)
	require.NoError(t, err)

	require.Equal(t, v1.WorkspacePhaseSuspending, ws.Status.Phase)
	require.Nil(t, idleSuspendDeferredCondition(ws))
}

// TestIdleSuspendDefersWhenBoardSourceUnavailable pins the fail-toward-defer
// degradation: an unavailable board answer is NOT evidence of an empty board
// (absence of evidence never decodes as empty — the liveness rule), so the
// suspend defers loudly with the SourceUnavailable reason.
func TestIdleSuspendDefersWhenBoardSourceUnavailable(t *testing.T) {
	r := reconcilerFor(t)
	ws := idleVetoFixture(t, r, "ws-veto-unavailable")
	r.BoardPendingClient = &stubBoardPendingClient{counts: nil, ok: false}

	_, err := r.handleActive(context.Background(), ws)
	require.NoError(t, err)

	require.Equal(t, v1.WorkspacePhaseActive, ws.Status.Phase,
		"an unknown board answer must defer the suspend, not suspend blind")
	cond := idleSuspendDeferredCondition(ws)
	require.NotNil(t, cond, "the degradation must be observable too")
	require.Equal(t, "True", cond.Status)
	require.Equal(t, string(v1.ReasonIdleSuspendSourceUnavailable), cond.Reason)
	require.NotContains(t, cond.Message, "pending row(s)",
		"no counts exist when the source is unavailable — the message says why instead")
}

// TestManualSuspendOverridesBoardVeto pins deliverable arm 3: an explicit
// owner suspend overrides the veto. The board NEVER overrides an owner
// instruction — the veto guards the automatic path only.
func TestManualSuspendOverridesBoardVeto(t *testing.T) {
	r := reconcilerFor(t)
	ws := idleVetoFixture(t, r, "ws-veto-manual")
	yes := true
	ws.Spec.Suspend = &yes
	r.BoardPendingClient = &stubBoardPendingClient{counts: incidentCounts(), ok: true}

	_, err := r.handleActive(context.Background(), ws)
	require.NoError(t, err)

	require.Equal(t, v1.WorkspacePhaseSuspending, ws.Status.Phase,
		"Spec.Suspend=true must suspend regardless of pending board work")
}

// TestIdleSuspendDeferralConditionIsEdgeTriggered: the requeue cadence
// re-vetoes every ~15s while work stays pending — the surface must not
// churn (no new event, no condition rewrite) when nothing changed.
func TestIdleSuspendDeferralConditionIsEdgeTriggered(t *testing.T) {
	r := reconcilerFor(t)
	ws := idleVetoFixture(t, r, "ws-veto-edge")
	r.BoardPendingClient = &stubBoardPendingClient{counts: incidentCounts(), ok: true}

	_, err := r.handleActive(context.Background(), ws)
	require.NoError(t, err)
	first := idleSuspendDeferredCondition(ws)
	require.NotNil(t, first)
	require.Len(t, drainEvents(r), 1, "the first veto emits exactly one event")

	_, err = r.handleActive(context.Background(), ws)
	require.NoError(t, err)
	second := idleSuspendDeferredCondition(ws)
	require.NotNil(t, second)

	require.Equal(t, first.LastTransitionTime, second.LastTransitionTime,
		"an unchanged deferral must not rewrite the condition")
	require.Len(t, drainEvents(r), 0, "an unchanged deferral must not re-emit the event")

	// Counts changed (a backlog row got granted) ⇒ re-surface with the new
	// numbers immediately.
	r.BoardPendingClient = &stubBoardPendingClient{counts: &BoardPendingWork{Total: 5, Backlog: 3, InProgress: 1, Failed: 1, Projects: 2}, ok: true}
	_, err = r.handleActive(context.Background(), ws)
	require.NoError(t, err)
	third := idleSuspendDeferredCondition(ws)
	require.NotNil(t, third)
	require.Contains(t, third.Message, "5 pending row(s)",
		"the surface must track the live counts, not the first observation")
	require.Len(t, drainEvents(r), 1, "a changed deferral re-emits exactly one event")
}

// TestIdleSuspendClearsConditionWhenBoardEmpties: a workspace that vetoed
// once and then drained must suspend AND carry no stale True condition into
// Suspending/Suspended.
func TestIdleSuspendClearsConditionWhenBoardEmpties(t *testing.T) {
	r := reconcilerFor(t)
	ws := idleVetoFixture(t, r, "ws-veto-clear")
	stub := &stubBoardPendingClient{counts: incidentCounts(), ok: true}
	r.BoardPendingClient = stub

	_, err := r.handleActive(context.Background(), ws)
	require.NoError(t, err)
	require.NotNil(t, idleSuspendDeferredCondition(ws))

	stub.counts = &BoardPendingWork{} // work settled
	_, err = r.handleActive(context.Background(), ws)
	require.NoError(t, err)

	require.Equal(t, v1.WorkspacePhaseSuspending, ws.Status.Phase)
	require.Nil(t, idleSuspendDeferredCondition(ws),
		"the deferral condition must not outlive the suspend it deferred")
}

// TestIdleSuspendDeferredStillRunsHealthCheckAndAccruesActiveSeconds pins
// the review-r0 robustness contract: the deferred reconcile FALLS THROUGH
// to handleActive's steady-state tail. The veto introduces a new long-lived
// Active state (idle-past-threshold + pending board rows — potentially
// held for hours by a workspace with queued work) and that state must stay
// monitored and metriced: the health probe keeps running (its unreachable-
// pod restart repair downstream), the active-seconds billing counter keeps
// accruing, and the deferral condition rides the tail's existing status
// write. Pre-fix the early return went dark on ALL of these for as long as
// the veto held.
func TestIdleSuspendDeferredStillRunsHealthCheckAndAccruesActiveSeconds(t *testing.T) {
	// The probe target: an httptest server serving an UNHEALTHY canned
	// response (the health_test.go house pattern) — the port override
	// keeps the pin environment-independent (a live agentd on the real
	// admin port must never decide this pin's outcome).
	opencode.Register()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	server := &httptest.Server{
		Listener: listener,
		Config: &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_ = json.NewEncoder(w).Encode(agentd.StatuszResponse{Healthy: false})
		})},
	}
	server.Start()
	t.Cleanup(server.Close)
	_, portStr, _ := net.SplitHostPort(server.Listener.Addr().String())
	agentdPortForTest, _ := strconv.Atoi(portStr)
	origAdminPort := agentdAdminPort
	origAgentdPort := agentdPort
	agentdAdminPort = agentdPortForTest
	agentdPort = agentdPortForTest
	t.Cleanup(func() {
		agentdAdminPort = origAdminPort
		agentdPort = origAgentdPort
	})

	r := reconcilerFor(t)
	ws := idleVetoFixture(t, r, "ws-veto-fallthrough")
	ws.Status.PodIP = "127.0.0.1" // the probe's target — the test server above
	r.BoardPendingClient = &stubBoardPendingClient{counts: incidentCounts(), ok: true}

	activeBefore := testutil.ToFloat64(metrics.WorkspaceActiveSecondsTotal.WithLabelValues(
		ws.Name, ws.Labels["user-id"], ws.Spec.Runtime, string(ws.Spec.SecurityLevel)))

	res, err := r.handleActive(context.Background(), ws)
	require.NoError(t, err)

	// The veto's own contract still holds — deferred, loud, requeueing.
	require.Equal(t, v1.WorkspacePhaseActive, ws.Status.Phase)
	require.NotNil(t, idleSuspendDeferredCondition(ws))
	require.Greater(t, res.RequeueAfter, time.Duration(0))

	// ...AND the steady-state tail ran: the health probe executed against
	// the pod IP and active seconds accrued.
	require.NotNil(t, ws.Status.LastHealthCheckAt,
		"the deferred reconcile must still run the health check — the veto must not blind monitoring")
	require.Equal(t, int32(1), ws.Status.ConsecutiveHealthFailures,
		"the probe ran and recorded its result (the canned unhealthy body — one failure, below the restart threshold)")
	activeAfter := testutil.ToFloat64(metrics.WorkspaceActiveSecondsTotal.WithLabelValues(
		ws.Name, ws.Labels["user-id"], ws.Spec.Runtime, string(ws.Spec.SecurityLevel)))
	require.Greater(t, activeAfter, activeBefore,
		"the deferred reconcile must still accrue active-seconds — the veto must not starve billing metrics")
}
