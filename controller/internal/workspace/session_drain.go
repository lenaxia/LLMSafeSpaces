// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package workspace

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"time"

	corev1 "k8s.io/api/core/v1"
	"sigs.k8s.io/controller-runtime/pkg/log"

	"github.com/lenaxia/llmsafespaces/controller/internal/metrics"
	"github.com/lenaxia/llmsafespaces/pkg/agentd"
	v1 "github.com/lenaxia/llmsafespaces/pkg/apis/llmsafespaces/v1"
)

// Session-aware drain before controller-initiated pod deletion (#761).
//
// Problem: deletePodByName was a plain r.Delete on every path (suspend,
// restart-generation bump, architecture drift, password-secret heal, health
// restart, terminate). Combined with a 5s terminationGracePeriodSeconds this
// killed in-flight LLM turns mid-stream — the SSE connection the user was
// watching was severed with no chance for agentd to drain or for opencode to
// flush partial output.
//
// Design (resurrecting the never-merged #756/#761 fix, re-verified against
// the #1342/#1374 agentd semantics; progress bound reworked by
// tsk-atomic-lantern-rushes):
//
//   - Before a deferrable deletion, consult agentd's /v1/statusz. Idle →
//     proceed. Busy → defer (requeue) while the sessions are making progress.
//   - BUSY is the rendered statusz Sessions[].Status — agentd computes it
//     AFTER the sessionstate authority overlay (busyTruth) through the
//     lane-6 vocabulary (session_status_vocab.go). MCP session_metadata and
//     the presence row map raw status through the same vocabulary but read
//     the raw harness registry with no authority overlay, so they can
//     briefly disagree with the drain. A session the authority un-busied
//     renders idle and never holds the drain; the controller keeps no busy
//     notion of its own.
//   - PROGRESS is statusz ActivityAges: per busy session, seconds since the
//     harness last carried WORK for it (stream part, tool call/result,
//     message, step usage — presence-ordinal advances ride the same
//     events) or since the turn began, whichever is newer: a just-begun
//     turn has had no chance to work, so its start opens its window and
//     the previous turn's stale work never cuts it. Lifecycle frames
//     (repeated session.status busy/retry, session.execution.*,
//     session.updated) never count — re-marking a busy turn busy does not
//     move its start — so a harness re-marking a wedged turn busy (the
//     d8bed486 class) cannot hold the drain to the cap.
//     The drain ends when NO busy session has shown activity for the
//     no-progress window (default 5m, --session-drain-no-progress-window):
//     the turns are cut by the graceful pod deletion and the replacement
//     pod's boot replay (turn_resume_boot_replay.go — marker arm plus the
//     sweep arm for unmarked cuts) re-drives them. A busy session with no
//     work or turn-start stamp (-1) is not progress. The window opens at the last
//     observed activity, so a session already silent past the window when
//     the restart lands is cut on the first poll.
//   - Progressing turns are waited for up to the wall-clock cap (default
//     60m, --session-drain-max-wait) measured from the first deferral.
//   - Pre-field agentd (no ActivityAges) falls back to the coarse
//     step-level signal (busy-set churn / ContextUsed) bounded by the cap —
//     the pre-change worst case, never worse.
//   - Fail open when statusz is unreachable: a dead agentd must never block
//     deletion (this is what makes the password-secret path safe — with the
//     Secret gone the consult cannot authenticate and deletion proceeds).
//   - The drain logs ONCE why it ended: all_idle, no_progress, timeout, or
//     failed_open.
//
// Not integrated, by design:
//   - terminate (handleTerminating): explicit user destroy — intent trumps
//     in-flight turns.
//   - health-restart (restartAgentPod): by the time agentd has failed the
//     health threshold the drain could at best fail open; consulting it only
//     delays recovery.
//   - suspendFromPreActive: pre-Active workspaces proxy 503 (the API's
//     not-Active path), so no user turns can be in flight.
//
// Controller-restart semantics: the drain window is in-memory (mirrors
// lastDeepStatus). A controller restart mid-drain resets the window — the
// next reconcile re-observes busy state and starts a fresh window. This can
// extend a drain past the cap by at most one controller lifetime;
// acceptable for a best-effort protection layer.

const (
	drainReasonRestartGeneration     = "restart_generation"
	drainReasonArchitectureDrift     = "architecture_drift"
	drainReasonPasswordSecretMissing = "password_secret_missing"
)

// drainPollInterval is the requeue cadence while a deletion is deferred
// behind busy sessions. 10s: fast enough that an idle transition is noticed
// well inside the user's patience, slow enough that a draining controller
// does not hammer statusz (which is expensive on the agentd side — multiple
// opencode calls under a mutex on cache expiry).
var drainPollInterval = 10 * time.Second

// Defaults for SessionDrainBounds (tsk-atomic-lantern-rushes).
const (
	defaultDrainNoProgressWindow = 5 * time.Minute
	defaultDrainMaxWait          = 60 * time.Minute
)

// SessionDrainBounds configures the pre-deletion drain. Zero fields take
// the defaults.
type SessionDrainBounds struct {
	// NoProgressWindow: how long every busy session may show no harness
	// activity before the drain ends and the turns are cut.
	NoProgressWindow time.Duration
	// MaxWait: wall-clock cap on the drain, progressing turns included.
	MaxWait time.Duration
}

func (b SessionDrainBounds) noProgressWindow() time.Duration {
	if b.NoProgressWindow > 0 {
		return b.NoProgressWindow
	}
	return defaultDrainNoProgressWindow
}

func (b SessionDrainBounds) maxWait() time.Duration {
	if b.MaxWait > 0 {
		return b.MaxWait
	}
	return defaultDrainMaxWait
}

// Drain outcomes — the once-logged reason the drain ended.
const (
	drainOutcomeAllIdle    = "all_idle"
	drainOutcomeNoProgress = "no_progress"
	drainOutcomeTimeout    = "timeout"
	drainOutcomeFailedOpen = "failed_open"
)

// drainHTTPClient bounds the drain's statusz consult. Deep-status keeps its
// own 30s client because it enriches many fields; the drain only needs the
// session block, and it runs inline in the reconcile loop.
var drainHTTPClient = &http.Client{Timeout: 10 * time.Second}

// drainSnapshot is one statusz observation of the busy set. busy is the
// coarse comparable fingerprint (which sessions are busy and how much
// context each has consumed) — the legacy progress signal for pre-field
// agentd. activity is the fine signal (statusz ActivityAges, restricted
// to the busy set); hasActivity reports whether the pod emits it at all.
// Busy-age is excluded — it grows with wall-clock by construction and
// would report progress for a dead turn.
type drainSnapshot struct {
	busy        map[string]int64 // busy session ID → ContextUsed
	activity    map[string]int   // busy session ID → seconds since last activity (-1 = none)
	hasActivity bool
}

func snapshotFromStatusz(status *agentd.StatuszResponse) drainSnapshot {
	s := drainSnapshot{busy: map[string]int64{}}
	if status == nil {
		return s
	}
	for _, sess := range status.Sessions {
		if sess.Status == "busy" {
			s.busy[sess.ID] = sess.ContextUsed
		}
	}
	if status.ActivityAges != nil {
		s.hasActivity = true
		s.activity = make(map[string]int, len(s.busy))
		for id := range s.busy {
			age, ok := status.ActivityAges[id]
			if !ok {
				age = -1
			}
			s.activity[id] = age
		}
	}
	return s
}

// lastActivityAt is the most recent harness activity across the busy
// sessions, observed at now. ok=false when no busy session carries an
// activity stamp (none is progressing by the fine signal).
func (s drainSnapshot) lastActivityAt(now time.Time) (time.Time, bool) {
	var latest time.Time
	found := false
	for _, age := range s.activity {
		if age < 0 {
			continue
		}
		at := now.Add(-time.Duration(age) * time.Second)
		if !found || at.After(latest) {
			latest, found = at, true
		}
	}
	return latest, found
}

// activityRoundingSlack absorbs the whole-second truncation of
// ActivityAges: the same event re-observed on a later poll can compute up
// to 1s later than before, which must not read as new activity.
const activityRoundingSlack = time.Second

// differsFrom reports whether this snapshot carries any observable change
// versus the previous one: a session joining/leaving the busy set, or a
// busy session's consumed context moving (a completed model step).
func (s drainSnapshot) differsFrom(prev drainSnapshot) bool {
	if len(s.busy) != len(prev.busy) {
		return true
	}
	for id, used := range s.busy {
		prevUsed, ok := prev.busy[id]
		if !ok || prevUsed != used {
			return true
		}
	}
	return false
}

// podDrainState is the in-memory per-workspace drain window. podIP pins
// the window to one pod incarnation: opencode session IDs survive pod
// recreation (the session DB lives on the PVC), so a same-ID/same-context
// busy set on a NEW pod must not inherit the old pod's progress age — the
// window resets when the pod identity changes.
type podDrainState struct {
	podIP          string
	startedAt      time.Time
	lastProgressAt time.Time
	lastSnapshot   drainSnapshot
	announced      bool // first-defer event + metric emitted
}

// drainKey namespaces the in-memory drain state: workspace NAME alone
// collides across namespaces (two tenants each with workspace "demo").
func drainKey(ws *v1.Workspace) string {
	return ws.Namespace + "/" + ws.Name
}

// drainDecision tells a deletion path what to do with the pod.
type drainDecision int

const (
	// drainProceed: delete now (idle agent, failed open, or stalled beyond
	// the bound — events/metrics already emitted where relevant).
	drainProceed drainDecision = iota
	// drainDefer: keep the pod, requeue at drainPollInterval.
	drainDefer
)

// drainBeforePodDeletion is the session-aware gate for controller-initiated
// pod deletion. Call it immediately before deletePodByName on deferrable
// paths; on drainDefer return RequeueAfter drainPollInterval without
// touching pod or status.
func (r *WorkspaceReconciler) drainBeforePodDeletion(ctx context.Context, ws *v1.Workspace, reason string) drainDecision {
	if ws.Status.PodIP == "" {
		return drainProceed
	}

	status, err := r.fetchAgentStatusz(ctx, drainHTTPClient, ws)
	if err != nil || status == nil || !status.Healthy {
		// Fail open (#761): an unreachable or unhealthy agentd must never
		// block deletion. Its session state is unknown, not known-idle.
		metrics.WorkspaceDrainFailedOpenTotal.WithLabelValues(reason).Inc()
		if r.Recorder != nil {
			r.Recorder.Eventf(ws, corev1.EventTypeNormal, "SessionDrainFailedOpen",
				"agentd statusz unreachable or unhealthy; proceeding with pod deletion (%s)", reason)
		}
		var waited time.Duration
		if st := r.takeDrainState(drainKey(ws)); st != nil {
			waited = time.Since(st.startedAt)
		}
		r.logDrainEnded(ctx, ws, reason, drainOutcomeFailedOpen, waited, 0, 0)
		return drainProceed
	}

	key := drainKey(ws)
	snap := snapshotFromStatusz(status)
	if len(snap.busy) == 0 {
		if st := r.takeDrainState(key); st != nil {
			r.logDrainEnded(ctx, ws, reason, drainOutcomeAllIdle, time.Since(st.startedAt), 0, time.Since(st.lastProgressAt))
		}
		return drainProceed
	}

	bounds := r.SessionDrain
	window, maxWait := bounds.noProgressWindow(), bounds.maxWait()
	now := time.Now()
	r.drainStatesMu.Lock()
	if r.drainStates == nil {
		r.drainStates = make(map[string]*podDrainState)
	}
	state := r.drainStates[key]
	if state == nil || state.podIP != ws.Status.PodIP {
		// The window opens at the last observed activity, never later
		// than now: a session already silent when the restart lands has
		// already spent that silence.
		lastProgress := now
		if at, ok := snap.lastActivityAt(now); ok && at.Before(now) {
			lastProgress = at
		}
		state = &podDrainState{podIP: ws.Status.PodIP, startedAt: now, lastProgressAt: lastProgress, lastSnapshot: snap}
		r.drainStates[key] = state
	} else if snap.hasActivity {
		if at, ok := snap.lastActivityAt(now); ok && at.After(state.lastProgressAt.Add(activityRoundingSlack)) {
			state.lastProgressAt = at
		}
	} else if snap.differsFrom(state.lastSnapshot) {
		state.lastProgressAt = now
	}
	state.lastSnapshot = snap
	progressAge := now.Sub(state.lastProgressAt)
	elapsed := now.Sub(state.startedAt)
	announced := state.announced
	state.announced = true
	r.drainStatesMu.Unlock()

	if !announced {
		metrics.WorkspaceDrainDeferredTotal.WithLabelValues(reason).Inc()
		if r.Recorder != nil {
			r.Recorder.Eventf(ws, corev1.EventTypeNormal, "SessionDrainDeferred",
				"pod deletion deferred (%s): %d busy session(s), polling until idle, no progress for %s, or %s elapsed",
				reason, len(snap.busy), window, maxWait)
		}
	}

	// Legacy pods (no ActivityAges) have only the coarse step-level
	// signal, which cannot see a long silent tool call: their
	// no-progress bound is the cap (the pre-change behavior).
	stallBound := window
	if !snap.hasActivity {
		stallBound = maxWait
	}
	outcome := ""
	switch {
	case elapsed >= maxWait:
		outcome = drainOutcomeTimeout
	case progressAge >= stallBound:
		outcome = drainOutcomeNoProgress
	}
	if outcome != "" {
		r.clearDrainState(key)
		metrics.WorkspaceDrainForcedTotal.WithLabelValues(reason).Inc()
		if r.Recorder != nil {
			r.Recorder.Eventf(ws, corev1.EventTypeWarning, "SessionDrainForced",
				"pod deletion forced (%s, %s): %d busy session(s) cut after %s (no progress for %s; window %s, cap %s); boot replay re-drives the interrupted turns",
				reason, outcome, len(snap.busy), elapsed.Round(time.Second), progressAge.Round(time.Second), stallBound, maxWait)
		}
		r.logDrainEnded(ctx, ws, reason, outcome, elapsed, len(snap.busy), progressAge)
		return drainProceed
	}

	log.FromContext(ctx).V(1).Info("deferring pod deletion behind busy sessions",
		"workspace", ws.Name, "reason", reason, "busySessions", len(snap.busy),
		"progressAge", progressAge.Round(time.Second), "elapsed", elapsed.Round(time.Second),
		"fineProgressSignal", snap.hasActivity)
	return drainDefer
}

// logDrainEnded is the once-per-drain record of why the drain ended
// (tsk-atomic-lantern-rushes).
func (r *WorkspaceReconciler) logDrainEnded(ctx context.Context, ws *v1.Workspace, reason, outcome string, waited time.Duration, busy int, progressAge time.Duration) {
	log.FromContext(ctx).Info("session drain ended; proceeding with pod deletion",
		"workspace", ws.Name, "namespace", ws.Namespace, "reason", reason, "outcome", outcome,
		"waited", waited.Round(time.Second), "busySessions", busy,
		"progressAge", progressAge.Round(time.Second))
}

// takeDrainState removes and returns the workspace's drain window (nil
// when none was open).
func (r *WorkspaceReconciler) takeDrainState(key string) *podDrainState {
	r.drainStatesMu.Lock()
	defer r.drainStatesMu.Unlock()
	st := r.drainStates[key]
	delete(r.drainStates, key)
	return st
}

func (r *WorkspaceReconciler) clearDrainState(workspaceName string) {
	r.drainStatesMu.Lock()
	delete(r.drainStates, workspaceName)
	r.drainStatesMu.Unlock()
}

// fetchAgentStatusz GETs agentd's /v1/statusz on the admin mux, trying each
// Bearer credential in order (#887 D5.1 mixed fleet: distinct admin token
// first, workspace password fallback for legacy pods; a missing Secret
// degrades to one unauthenticated attempt). Shared by the deep-status
// enrichment (enrichAgentStatus, 30s client) and the pre-deletion drain
// (10s client — it runs inline in the reconcile loop).
func (r *WorkspaceReconciler) fetchAgentStatusz(ctx context.Context, client *http.Client, ws *v1.Workspace) (*agentd.StatuszResponse, error) {
	endpoint := fmt.Sprintf("http://%s:%d/v1/statusz", ws.Status.PodIP, agentdAdminPort)
	resp, err := statuszWithBearers(ctx, client, endpoint, r.agentStatuszBearers(ctx, ws))
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	var status agentd.StatuszResponse
	if err := json.NewDecoder(resp.Body).Decode(&status); err != nil {
		return nil, err
	}
	return &status, nil
}
