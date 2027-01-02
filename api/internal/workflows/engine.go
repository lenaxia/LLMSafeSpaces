// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package workflows

// Epic 64: Workflow engine — reconciler + scheduler running in the API server.
//
// The API already has the pgxpool, K8s client, and HTTP connectivity to workspace
// pods. Background goroutines (jwtSessionJanitor, pendingOrgCleaner) are the
// established pattern. FOR UPDATE SKIP LOCKED provides multi-replica safety
// using FOR UPDATE SKIP LOCKED (no leader election needed).

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	goerrors "errors"

	"github.com/google/uuid"
	"k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	k8sapiTypes "k8s.io/apimachinery/pkg/types"

	apiinterfaces "github.com/lenaxia/llmsafespaces/api/internal/interfaces"
	"github.com/lenaxia/llmsafespaces/pkg/agentd"
	k8stypes "github.com/lenaxia/llmsafespaces/pkg/apis/llmsafespaces/v1"
	pkgk8s "github.com/lenaxia/llmsafespaces/pkg/interfaces"
	"github.com/lenaxia/llmsafespaces/pkg/types"
	wf "github.com/lenaxia/llmsafespaces/pkg/workflows"
)

// --- Shared types ---

// ledgerHTTPRequestFailedCode is the node-run error code for http-node
// failures (ledger item 4, the 2026-12-12 sweep): http nodes execute
// through the scriptwrap runtime, so agentd reports them with the
// runtime's generic script_failed — the remap at the run surface keeps
// error-code-keyed alerting from bucketing http failures with script
// failures. The underlying error text is preserved verbatim.
const ledgerHTTPRequestFailedCode = "http_request_failed"

type Logger interface {
	Info(msg string, keysAndValues ...any)
	Error(err error, msg string, keysAndValues ...any)
}

type noopLogger struct{}

func (noopLogger) Info(string, ...any)         {}
func (noopLogger) Error(error, string, ...any) {}

// --- ReconcilerStore interface ---

type ReconcilerStore interface {
	ClaimQueuedRuns(ctx context.Context, limit int) ([]*wf.WorkflowRunRow, error)
	UpdateWorkflowRunStatus(ctx context.Context, runID, status string, errorCode *string, errMsg json.RawMessage, output json.RawMessage) error
	CreateNodeRun(ctx context.Context, row *wf.WorkflowNodeRunRow) error
	UpdateNodeRunStatus(ctx context.Context, nodeRunID, status string, output json.RawMessage, branch *string, errorCode *string, errMsg json.RawMessage) error
	// GetTriggerByID re-checks the owning trigger's state at run
	// execution (#1834): a run claimed before its trigger's
	// auto-disable must not execute the wedged surface the disable
	// disarmed. Satisfied by the same store verb the drain uses.
	GetTriggerByID(ctx context.Context, triggerID string) (*wf.TriggerRow, error)
	UpdateTriggerFireResult(ctx context.Context, fireID string, result json.RawMessage, status string) error
	// UpdateTriggerFireAction is the run-outcome fire mirror's payload
	// verb (tsk-suave-corridor-loses, REPORT.md §C bug 4): failRun lands
	// the typed run error (code + message) in the fire's action_result —
	// the workflow-fire convention for audit payloads (create-time
	// failures already carry theirs there) — just before the terminal
	// status write. Satisfied by the same store verb the scheduler seam
	// carries; both verbs share the terminal-sticky exactly-once guard.
	UpdateTriggerFireAction(ctx context.Context, fireID string, actionResult json.RawMessage) error
	IncrementTriggerFailures(ctx context.Context, triggerID string) (int, error)
	ResetTriggerFailures(ctx context.Context, triggerID string) error
	// DisableTrigger is the run-failure auto-disable's disarm verb
	// (the 2026-12-12 fire-storm fix): failRun's accounting routes
	// through the shared accountTriggerFailure primitive, which trips
	// it at the trigger's autoDisableAfter threshold. Satisfied by the
	// same store verb the scheduler seam already carries.
	DisableTrigger(ctx context.Context, triggerID string) error
	GetWorkflowPolicy(ctx context.Context, workflowID string) (onMissing, ownerType, ownerID string, err error)
	UpdateRunWorkspace(ctx context.Context, runID, workspaceID string) error
	// RecordSessionOrigin/DeleteSessionOrigin are the #1915 origin-mark
	// seam on the reconciler side: every effects-bearing delete the
	// reconciler authorizes or observes (node-retry cleanup, envelope
	// teardowns) marks kind='carrier' BEFORE the effects and cleans
	// after — pre-#1915 these lived only on the Scheduler's store seam,
	// so the DAG legs ran unmarked and a mid-effects failure left a
	// ghost row the #1901 reap net could not admit. The concrete store
	// already implements both (pkg/workflows store.go).
	RecordSessionOrigin(ctx context.Context, row *wf.SessionOriginRow) error
	DeleteSessionOrigin(ctx context.Context, sessionID string) error
	// HeartbeatWorkflowRun / FailStaleRunningRuns are the orphaned-run
	// lease (audit L4): the executing replica refreshes a running run's
	// heartbeat; every tick fails runs whose heartbeat went stale (their
	// replica died) so they cannot wedge the workflow forever.
	HeartbeatWorkflowRun(ctx context.Context, runID string) (bool, error)
	FailStaleRunningRuns(ctx context.Context, staleAfter time.Duration, errMsg json.RawMessage) ([]*wf.WorkflowRunRow, error)
}

// Orphaned-run lease defaults (audit L4). The stale window is ten
// heartbeats, so a replica must miss several consecutive refreshes (or be
// gone) before its run is recovered.
const (
	defaultRunHeartbeatInterval = 30 * time.Second
	defaultRunStaleAfter        = 5 * time.Minute
)

// --- SchedulerStore interface ---

type SchedulerStore interface {
	ClaimDueCronTriggers(ctx context.Context, now time.Time, limit int, nextFireFn func(*wf.TriggerRow) time.Time) ([]*wf.TriggerRow, error)
	ListPendingRoutineFires(ctx context.Context, limit int) ([]*wf.TriggerFireRow, error)
	GetTriggerByID(ctx context.Context, triggerID string) (*wf.TriggerRow, error)
	GetWorkflow(ctx context.Context, ownerType, ownerID, workflowID string) (*wf.WorkflowRow, error)
	CreateWorkflowRunWithFire(ctx context.Context, fire *wf.TriggerFireRow, run *wf.WorkflowRunRow) error
	CreateTriggerFire(ctx context.Context, row *wf.TriggerFireRow) error
	UpdateTriggerFireResult(ctx context.Context, fireID string, result json.RawMessage, status string) error
	UpdateTriggerFireAction(ctx context.Context, fireID string, actionResult json.RawMessage) error
	GetLastRoutineResult(ctx context.Context, triggerID string) (json.RawMessage, error)
	GetRecentRoutineResults(ctx context.Context, triggerID string, limit int) ([]json.RawMessage, error)
	IncrementTriggerFailures(ctx context.Context, triggerID string) (int, error)
	ResetTriggerFailures(ctx context.Context, triggerID string) error
	DisableTrigger(ctx context.Context, triggerID string) error
	// DisableTriggerWithReason disarms a trigger that can never succeed
	// (a gate send's permanent destination failure, a gone workspace),
	// recording the disabledReason the owner sees.
	DisableTriggerWithReason(ctx context.Context, triggerID, reason string) error
	RecordSessionOrigin(ctx context.Context, row *wf.SessionOriginRow) error
	// DeleteSessionOrigin removes a session's origin row (#1882: the
	// ephemeral carrier's mark is written before the delete effects and
	// cleaned after — origins must not accumulate per fire).
	DeleteSessionOrigin(ctx context.Context, sessionID string) error
}

// --- AgentdExecutor interface ---

// AgentdExecutor dispatches a single node execution to the agentd user mux
// on a workspace pod. workspaceID identifies the workspace whose agentd
// Basic-auth password must accompany the dispatch.
type AgentdExecutor interface {
	Execute(ctx context.Context, workspaceID, podIP string, req *NodeExecRequest) (*NodeExecResponse, error)
}

type NodeExecRequest struct {
	NodeID   string          `json:"nodeId"`
	NodeType string          `json:"nodeType"`
	Spec     json.RawMessage `json:"spec"`
	Input    json.RawMessage `json:"input"`
	Timeout  string          `json:"timeout,omitempty"`
	// WorkflowID/RunID carry the logical-execution identity agentd
	// derives its harness dedupe key from (#1327): the run's WorkflowID
	// and ID on the workflow path; the routine's trigger ID (its
	// reusable definition) and fire ID (its logical execution) on the
	// routine path. Stable across a node's retries and a pending fire's
	// re-drives, distinct across runs/fires — the key must upsert retry
	// re-POSTs but never two executions. Non-agent node types ignore
	// them (no harness transcript write); identity-less callers omit
	// them and agentd POSTs keyless exactly as before.
	WorkflowID string `json:"workflowId,omitempty"`
	RunID      string `json:"runId,omitempty"`
}

type NodeExecResponse struct {
	Output    json.RawMessage `json:"output,omitempty"`
	Branch    string          `json:"branch,omitempty"`
	ErrorCode string          `json:"errorCode,omitempty"`
	Detail    string          `json:"detail,omitempty"`
	// SessionID is the first-class session identity (#1470): set by
	// agentd iff a session still exists when the node finished — on
	// failure envelopes too, so the engine can origin-record and index
	// exactly the sessions that survived. Absent on old agentd (the
	// engine falls back to parsing the output payload) and on
	// transport errors (no response object at all).
	SessionID string `json:"sessionId,omitempty"`
	// DeletedSessionID is the #1882 teardown-visibility field: the id
	// of the ephemeral session AGENTD itself deleted during the node's
	// execution (success-path ephemeral cleanup and the failure-path
	// ephemeral cleanup alike). The two fields are disjoint by
	// contract: SessionID names a session that EXISTS when the node
	// finished; DeletedSessionID names one that does NOT. The engine
	// uses it to propagate the delete platform-side (tombstone +
	// session_index row removal + session.status:deleted broadcast) —
	// the row the pod event bridge minted during the carrier's brief
	// life would otherwise persist as a sidebar ghost forever.
	DeletedSessionID string `json:"deletedSessionId,omitempty"`
}

// SessionDeletePropagator is the #1882 four-part post-delete teardown
// every confirmed session delete must run — the user-route delete's
// own tail, converged: (1) wsstate tombstone (late pod events must not
// re-birth the row — every row-creating upsert is phrase-bearing since
// #1881), (2) session_index row removal (the sidebar's only source),
// (3) session.status:deleted broadcast on the workspace + user streams
// (phrase-keyed via the no-mint translate). The pod-side short-id
// replica invalidation rides agentd's own delete legs. Implemented by
// the proxy handler layer; wired into the Scheduler and Reconciler.
// Nil ⇒ propagation skipped (unwired/embedded engines keep the
// pre-#1882 behavior).
//
// S4: the error is the durable-tombstone commit point. On error the
// platform-side delete is NOT done: the carrier origin mark is kept so
// the #1901 reap bypass can still converge the lingering row.
type SessionDeletePropagator interface {
	PropagateSessionDeleted(ctx context.Context, workspaceID, sessionID string) error
}

// SessionOriginStore is the #1915 narrow origin-mark seam the
// authorized-delete core shares with the carrier tail: the kind=
// 'carrier' mark is written BEFORE the delete effects run and cleaned
// after — a mid-effects failure then leaves a re-apable mark (#1901's
// discriminated reap net admits kind='carrier' rows only). Deliberately
// just the two origin verbs (not the full store interfaces) so the
// caller-neutral core's dependency stays minimal; satisfied
// structurally by SchedulerStore, ReconcilerStore, and the concrete
// store alike. Nil ⇒ marking skipped (unwired/embedded engines keep
// the pre-#1915 behavior).
type SessionOriginStore interface {
	RecordSessionOrigin(ctx context.Context, row *wf.SessionOriginRow) error
	DeleteSessionOrigin(ctx context.Context, sessionID string) error
}

// executeWithRetry runs an agentd node-execution with a bounded retry
// on TRANSIENT upstream failures: agentd's "script_failed" wrapping
// "opencode returned 5xx" (provider blips) and agentd transport 5xxs.
// Deterministic failures (4xx-node errors, validation, unsupported
// language) are NOT retried — only shapes that historically recover
// within seconds (#1441: a single provider blip consumed
// consecutiveFailures and could auto-disable a healthy trigger).
//
// cleanupIntermediate, when non-nil, receives the sessionId of a
// DISCARDED retryable response before the next attempt dispatches
// (#1476) and reports whether the session is now GONE. Each attempt
// runs in a fresh session, and a preserved-mode transient failure's
// session would otherwise survive as an unrecorded orphan. It never
// runs for the final attempt — a failed fire keeps its session for
// inspection (#1470) — and best-effort by contract: a failed cleanup
// logs (inside the delete path) and the retry proceeds.
//
// onDeleted, when non-nil, receives the deletedSessionId of EVERY
// response carrying one — final responses AND discarded intermediates
// (#1882): agentd tears each ephemeral attempt down itself, and the
// retry loop is the only place an intermediate's teardown is
// observable. The callback owns the platform-side propagation
// (tombstone + session_index row removal + deleted broadcast).
//
// If the context dies during the post-cleanup backoff, the loop returns
// the cleaned attempt's response as final — with its sessionId SCRUBBED
// when the cleanup confirmed the delete: the #1471 existence contract
// (sessionId ⟺ session exists) must hold on every returned response,
// and the loop itself deleted the session. Returning the stale id would
// make the engine ghost-record a deleted session (the async
// session_index write is ctx-free and always lands). A cleanup whose
// delete was not CONFIRMED keeps the id — the session is presumed to
// exist and deserves recording (a lost delete response may leave it
// gone; presuming existence is the fail-safe direction — the narrow
// accepted mirror of confirmed-gone semantics).
func executeWithRetry(ctx context.Context, ex AgentdExecutor, workspaceID, podIP string, req *NodeExecRequest, cleanupIntermediate func(ctx context.Context, sessionID string) (gone bool), onDeleted func(ctx context.Context, sessionID string)) (*NodeExecResponse, error) {
	const attempts = 3
	var resp *NodeExecResponse
	var err error
	cleanedSession := ""
	for a := 1; a <= attempts; a++ {
		resp, err = ex.Execute(ctx, workspaceID, podIP, req)
		if resp != nil && resp.DeletedSessionID != "" && onDeleted != nil {
			onDeleted(ctx, resp.DeletedSessionID)
		}
		if !retryableAgentdFailure(err, resp) {
			return resp, err
		}
		if a < attempts {
			// #1882: onDeleted (loop top) already propagated this
			// discarded attempt's deletedSessionId — the union keeps ONE
			// propagation point per response; the intermediate-only
			// invocation main carried is folded into it.
			if cleanupIntermediate != nil && resp != nil && resp.SessionID != "" {
				if cleanupIntermediate(ctx, resp.SessionID) {
					cleanedSession = resp.SessionID
				}
			}
			select {
			case <-time.After(time.Duration(a) * 2 * time.Second):
			case <-ctx.Done():
				// Scrub only THIS response's session (a prior attempt's
				// confirmed delete must not scrub a later attempt's
				// live survivor — F1′): the id comparison IS the
				// invariant.
				if resp != nil && cleanedSession != "" && cleanedSession == resp.SessionID {
					resp.SessionID = ""
				}
				return resp, err
			}
		}
	}
	return resp, err
}

// retryableAgentdFailure reports whether the agentd outcome is the
// transient-upstream shape worth retrying: agentd transport errors for
// 500/502/503 ("agentd node execute returned NNN"), agentd's
// script_failed wrapping an opencode 500/502/503 (provider blips), or
// agentd's session_create_failed wrapping an opencode 500/502/503
// (#1457 — the same provider-blip class surfacing one leg earlier, at
// session create; a FAILED CREATE retries safely: no prompt was sent,
// so there is nothing to double-execute). TIMEOUTS (504 / agentd's
// script_timeout) are deliberately OUT: each attempt runs in a fresh
// session, so retrying a timeout risks double execution of a turn
// that may still complete in the background, and a 10m-timeout retry
// would triple the scheduler's worst-case per-fire latency. Also OUT:
// session_create_failed's transport-to-opencode detail (opencode
// down/crash-looping — the message leg never retried that shape
// either) and its deterministic 4xx wraps; and session_not_found
// ALWAYS — a genuinely missing session is permanent, and retrying it
// would triple-burn the auto-disable budget. Deterministic failures
// (validation, unsupported language, 4xx) are never retried.
func retryableAgentdFailure(err error, resp *NodeExecResponse) bool {
	if err != nil {
		return strings.Contains(err.Error(), "returned 500") ||
			strings.Contains(err.Error(), "returned 502") ||
			strings.Contains(err.Error(), "returned 503")
	}
	if resp == nil {
		return false
	}
	switch resp.ErrorCode {
	case "script_failed", "session_create_failed":
		return strings.Contains(resp.Detail, "opencode returned 500") ||
			strings.Contains(resp.Detail, "opencode returned 502") ||
			strings.Contains(resp.Detail, "opencode returned 503")
	}
	return false
}

// --- WorkspaceActivator interface ---

type WorkspaceActivator interface {
	EnsureActive(ctx context.Context, workspaceID string, timeout time.Duration) (podIP string, err error)
}

// --- Live instance settings (settings audit S6, F12) ---

// EngineSettings is the instance-settings read seam the engine consults
// per run / per fire. *settings.InstanceService satisfies it. Nil →
// the historical constants (no run deadline, 120s activation).
type EngineSettings interface {
	GetInt(ctx context.Context, key string) (int, error)
}

const (
	settingWorkflowsActivationTimeout = "workflows.workspaceActivationTimeoutSec"
	settingWorkflowsMaxRunDuration    = "workflows.maxRunDurationSec"

	// defaultWorkspaceActivationTimeout is the schema default and the
	// fallback when the setting cannot be read.
	defaultWorkspaceActivationTimeout = 120 * time.Second
	// defaultMaxRunDuration is the schema default, used when a wired
	// settings source fails to answer (fail toward a bounded run).
	defaultMaxRunDuration = 3600 * time.Second
)

// workspaceActivationTimeout resolves workflows.workspaceActivationTimeoutSec
// live. Unwired, unreadable or non-positive → 120s.
func workspaceActivationTimeout(ctx context.Context, s EngineSettings) time.Duration {
	if s == nil {
		return defaultWorkspaceActivationTimeout
	}
	v, err := s.GetInt(ctx, settingWorkflowsActivationTimeout)
	if err != nil || v <= 0 {
		return defaultWorkspaceActivationTimeout
	}
	return time.Duration(v) * time.Second
}

// maxRunDuration resolves workflows.maxRunDurationSec live. 0 = no
// deadline, returned only when the seam is unwired (embedded/test
// reconcilers keep their pre-S6 behavior) or the value is non-positive.
// A read error falls back to the schema default.
func maxRunDuration(ctx context.Context, s EngineSettings) time.Duration {
	if s == nil {
		return 0
	}
	v, err := s.GetInt(ctx, settingWorkflowsMaxRunDuration)
	if err != nil {
		return defaultMaxRunDuration
	}
	if v <= 0 {
		return 0
	}
	return time.Duration(v) * time.Second
}

// --- WorkspaceCreator interface (on-missing-create policy) ---

type WorkspaceCreator interface {
	CreateWorkspace(ctx context.Context, workflowID, ownerType, ownerID string) (workspaceID string, err error)
}

// --- K8sWorkspaceActivator uses the API's existing K8s client ---

type K8sWorkspaceActivator struct {
	K8sClient pkgk8s.KubernetesClient
	Namespace string
}

func (a *K8sWorkspaceActivator) EnsureActive(ctx context.Context, workspaceID string, timeout time.Duration) (string, error) {
	if a.K8sClient == nil {
		return "", fmt.Errorf("K8sClient is nil — workspace activator not configured")
	}
	v1Client, err := a.K8sClient.LlmsafespacesV1()
	if err != nil {
		return "", fmt.Errorf("get k8s client: %w", err)
	}

	checkCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	for {
		crd, err := v1Client.Workspaces(a.Namespace).Get(checkCtx, workspaceID, metav1.GetOptions{})
		if err != nil {
			if errors.IsNotFound(err) {
				return "", fmt.Errorf("workspace %s not found", workspaceID)
			}
			return "", err
		}

		if crd.Status.Phase == k8stypes.WorkspacePhaseActive && crd.Status.PodIP != "" {
			return crd.Status.PodIP, nil
		}

		if crd.Status.Phase == k8stypes.WorkspacePhaseSuspended || crd.Status.Phase == k8stypes.WorkspacePhaseFailed {
			suspendFalse := false
			// Refresh last-activity-at on activation. The controller's idle
			// check (phase_active.go: time.Since(lastActivity) > idleTimeout)
			// runs on the very next reconcile after the workspace reaches
			// Active; without this refresh, a stale lastActivity causes
			// immediate re-suspend. Mirrors the API service's
			// ActivateWorkspace (workspace_service.go).
			patchBody := map[string]any{
				"spec": map[string]any{"suspend": suspendFalse},
				"metadata": map[string]any{
					"annotations": map[string]any{
						k8stypes.AnnotationLastActivityAt: time.Now().UTC().Format(time.RFC3339),
					},
				},
			}
			patchBytes, _ := json.Marshal(patchBody)
			_, err := v1Client.Workspaces(a.Namespace).Patch(checkCtx, workspaceID, k8sapiTypes.MergePatchType, patchBytes, metav1.PatchOptions{})
			if err != nil {
				return "", fmt.Errorf("failed to activate workspace: %w", err)
			}
		}

		select {
		case <-checkCtx.Done():
			return "", fmt.Errorf("workspace activation timed out after %s (phase: %s)", timeout, crd.Status.Phase)
		case <-time.After(2 * time.Second):
		}
	}
}

// --- Reconciler ---

type Reconciler struct {
	Store            ReconcilerStore
	AgentdClient     AgentdExecutor
	Activator        WorkspaceActivator
	WorkspaceCreator WorkspaceCreator
	Logger           Logger
	MaxConcurrent    int
	TickInterval     time.Duration
	// PasswordProvider resolves the per-workspace agentd Basic-auth
	// password for the node-retry session cleanup (#1476 DAG adoption).
	// Nil → cleanup skipped (unwired/embedded reconcilers keep today's
	// behavior).
	PasswordProvider apiinterfaces.WorkspacePasswordProvider
	// AgentdPort overrides the agentd user-mux port for the cleanup
	// delete. Zero → default (4097); mirrors the Scheduler's field.
	AgentdPort int
	// Settings supplies workflows.workspaceActivationTimeoutSec and
	// workflows.maxRunDurationSec, read once per run. Nil → 120s
	// activation, no run deadline.
	Settings EngineSettings
	// SessionDelete propagates the node-retry cleanup's confirmed
	// deletes platform-side (#1882) — same contract as the Scheduler's
	// field. Nil ⇒ skipped.
	SessionDelete SessionDeletePropagator
	// RunHeartbeatInterval / RunStaleAfter tune the orphaned-run lease
	// (audit L4). Zero → defaults (30s / 5m). RunStaleAfter must stay well
	// above RunHeartbeatInterval.
	RunHeartbeatInterval time.Duration
	RunStaleAfter        time.Duration
	// TargetAuthz is the fire-time ownership backstop (authz matrix
	// finding, PR #2644): a run whose workspace its workflow's owner may
	// not target fails before activation (target_workspace_forbidden) —
	// the SAME predicate the create/update/run handlers enforce
	// (AuthorizeWorkspaceTarget). Nil ⇒ skipped (unwired test engines);
	// production wires the workspace service.
	TargetAuthz WorkspaceOwnershipChecker

	cancelMu     sync.Mutex
	canceledRuns map[string]struct{}
}

func (r *Reconciler) Start(ctx context.Context) error {
	logger := r.Logger
	if logger == nil {
		logger = noopLogger{}
	}
	if r.canceledRuns == nil {
		r.canceledRuns = make(map[string]struct{})

	}

	maxConc := r.MaxConcurrent
	if maxConc <= 0 {
		maxConc = 10
	}
	tick := r.TickInterval
	if tick <= 0 {
		tick = 10 * time.Second
	}

	sem := make(chan struct{}, maxConc)
	ticker := time.NewTicker(tick)
	defer ticker.Stop()

	r.claimAndDispatch(ctx, logger, sem)
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
			r.claimAndDispatch(ctx, logger, sem)
		}
	}
}

func (r *Reconciler) claimAndDispatch(ctx context.Context, logger Logger, sem chan struct{}) {
	r.recoverOrphanedRuns(ctx, logger)
	// Claim only what can start now: a claimed run is `running` with no
	// heartbeat until its goroutine starts, so a run parked behind a full
	// semaphore would look orphaned to a sibling replica's sweep (and the
	// claim itself would sit idle). Only this goroutine fills sem, so the
	// free count can only grow before the sends below.
	free := cap(sem) - len(sem)
	if free <= 0 {
		return
	}
	runs, err := r.Store.ClaimQueuedRuns(ctx, free)
	if err != nil {
		logger.Error(err, "failed to claim queued runs")
		return
	}
	for _, run := range runs {
		select {
		case sem <- struct{}{}:
			go func(run *wf.WorkflowRunRow) {
				defer func() { <-sem }()
				r.executeRun(ctx, logger, run)
			}(run)
		case <-ctx.Done():
			return
		}
	}
}

// recoverOrphanedRuns fails running runs whose heartbeat went stale — their
// replica died mid-run (audit L4) — and mirrors the outcome onto each run's
// fire so the audit row goes terminal too. A platform failure, not the
// trigger's: no auto-disable accounting.
func (r *Reconciler) recoverOrphanedRuns(ctx context.Context, logger Logger) {
	stale := r.RunStaleAfter
	if stale <= 0 {
		stale = defaultRunStaleAfter
	}
	errMsg, _ := json.Marshal(map[string]string{
		"error": fmt.Sprintf("the replica driving this run stopped (no heartbeat for %s); the run was not resumed", stale),
		"code":  types.RunErrorCodeAPIRestart,
	})
	runs, err := r.Store.FailStaleRunningRuns(ctx, stale, errMsg)
	if err != nil {
		logger.Error(err, "workflow: orphaned-run sweep failed")
		return
	}
	for _, run := range runs {
		logger.Info("workflow run recovered as failed: its replica stopped mid-run", "runId", run.ID, "code", types.RunErrorCodeAPIRestart)
		if run.TriggerFireID != nil && *run.TriggerFireID != "" {
			if aerr := r.Store.UpdateTriggerFireAction(ctx, *run.TriggerFireID, errMsg); aerr != nil {
				logger.Error(aerr, "workflow: failed to mirror orphaned-run failure onto fire row", "runId", run.ID, "fireId", *run.TriggerFireID)
			}
			_ = r.Store.UpdateTriggerFireResult(ctx, *run.TriggerFireID, nil, types.TriggerFireFailed)
		}
	}
}

// heartbeatRun holds the run's liveness lease while it executes (audit L4)
// and stops when the returned func is called. A heartbeat that finds the run
// no longer running (canceled via the API, or recovered by a sweep) cancels
// it in-process, so the node loop stops before its next node.
func (r *Reconciler) heartbeatRun(ctx context.Context, logger Logger, runID string) (stop func()) {
	interval := r.RunHeartbeatInterval
	if interval <= 0 {
		interval = defaultRunHeartbeatInterval
	}
	hctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		t := time.NewTicker(interval)
		defer t.Stop()
		for {
			select {
			case <-hctx.Done():
				return
			case <-t.C:
				alive, err := r.Store.HeartbeatWorkflowRun(hctx, runID)
				if err != nil {
					if hctx.Err() == nil {
						logger.Error(err, "workflow: run heartbeat failed", "runId", runID)
					}
					continue
				}
				if !alive {
					r.Cancel(runID)
					return
				}
			}
		}
	}()
	return func() { cancel(); <-done }
}

func (r *Reconciler) executeRun(ctx context.Context, logger Logger, run *wf.WorkflowRunRow) {
	stopHeartbeat := r.heartbeatRun(ctx, logger, run.ID)
	defer func() {
		stopHeartbeat()
		r.clearCanceled(run.ID) // a heartbeat-observed cancel must not outlive the run
	}()
	// #1834: auto-disable must disarm BOTH target shapes. The receiver
	// gate covers post-disable DELIVERIES; the drain belt covers pending
	// ROUTINE fires; this leg covers the workflow shape's residue — a
	// run minted before the disable (a delivery racing the auto-disable,
	// pre-fix backpressure) claims and would execute here. A CONFIRMED
	// disabled trigger cancels the run before workspace activation (the
	// expensive leg) with the named reason in the audit mirrors. Fetch
	// failures are NOT a disable verdict: a transient store error or a
	// gone trigger row keeps today's behavior (the run executes — the
	// #1473 platform-problem-not-the-fire's discipline).
	if run.TriggerID != nil && *run.TriggerID != "" {
		if trigger, terr := r.Store.GetTriggerByID(ctx, *run.TriggerID); terr == nil && trigger != nil && !trigger.Enabled {
			logger.Info("workflow run canceled: owning trigger disabled", "runId", run.ID, "triggerId", *run.TriggerID)
			ec := types.RunErrorCodeCanceled
			errMsg, _ := json.Marshal(map[string]string{
				"reason": "trigger_disabled",
				"hint":   "auto-disabled after consecutive failures or disabled by the owner",
			})
			_ = r.Store.UpdateWorkflowRunStatus(ctx, run.ID, types.RunStatusCanceled, &ec, errMsg, nil)
			if run.TriggerFireID != nil && *run.TriggerFireID != "" {
				_ = r.Store.UpdateTriggerFireResult(ctx, *run.TriggerFireID, errMsg, "skipped")
			}
			return
		}
	}

	if !r.authorizeRunTarget(ctx, logger, run) {
		return
	}

	activationTimeout := workspaceActivationTimeout(ctx, r.Settings)
	podIP, err := r.Activator.EnsureActive(ctx, run.WorkspaceID, activationTimeout)
	if err != nil {
		policy, ownerType, ownerID, policyErr := r.Store.GetWorkflowPolicy(ctx, run.WorkflowID)
		if policyErr == nil && policy == types.OnMissingCreate && r.WorkspaceCreator != nil {
			newWSID, createErr := r.WorkspaceCreator.CreateWorkspace(ctx, run.WorkflowID, ownerType, ownerID)
			if createErr != nil {
				r.failRun(ctx, logger, run, types.RunErrorCodeWorkspaceUnavailable, fmt.Sprintf("workspace creation failed: %v", createErr))
				return
			}
			_ = r.Store.UpdateRunWorkspace(ctx, run.ID, newWSID)
			run.WorkspaceID = newWSID
			podIP, err = r.Activator.EnsureActive(ctx, run.WorkspaceID, activationTimeout)
		}
		if err != nil {
			r.failRun(ctx, logger, run, types.RunErrorCodeWorkspaceUnavailable, fmt.Sprintf("workspace activation failed: %v", err))
			return
		}
	}

	var spec wf.Spec
	if err := json.Unmarshal(run.SpecSnapshot, &spec); err != nil {
		r.failRun(ctx, logger, run, types.RunErrorCodeValidationError, fmt.Sprintf("cannot parse spec: %v", err))
		return
	}

	nodeOrder := topoSort(&spec)
	if len(nodeOrder) == 0 {
		r.failRun(ctx, logger, run, types.RunErrorCodeValidationError, "spec has no valid topological order")
		return
	}

	activeNodes := make(map[int]bool, len(nodeOrder))
	for _, idx := range nodeOrder {
		activeNodes[idx] = true
	}

	// workflows.maxRunDurationSec: the hard deadline bounds node
	// DISPATCH (the agentd calls) from here on — activation has its own
	// timeout. Store writes keep the parent ctx so the terminal
	// bookkeeping still lands after the deadline fires.
	dispatchCtx := ctx
	runDeadline := maxRunDuration(ctx, r.Settings)
	if runDeadline > 0 {
		var cancel context.CancelFunc
		dispatchCtx, cancel = context.WithTimeout(ctx, runDeadline)
		defer cancel()
	}
	deadlineHit := func() bool {
		return runDeadline > 0 && ctx.Err() == nil && dispatchCtx.Err() == context.DeadlineExceeded
	}

	currentInput := run.Input
	for _, idx := range nodeOrder {
		if !activeNodes[idx] {
			continue
		}
		node := &spec.Nodes[idx]

		if r.isCanceled(run.ID) {
			r.cancelRun(ctx, logger, run)
			return
		}
		if deadlineHit() {
			r.timeoutRun(ctx, logger, run, runDeadline)
			return
		}

		output, branch, err := r.executeNode(ctx, dispatchCtx, logger, run, podIP, node, currentInput)
		if err != nil && deadlineHit() {
			r.timeoutRun(ctx, logger, run, runDeadline)
			return
		}
		if err != nil {
			r.failRun(ctx, logger, run, types.RunErrorCodeNodeFailed, fmt.Sprintf("node %s failed: %v", node.ID, err))
			return
		}

		if node.Type != types.NodeTypeCondition {
			currentInput = output
		}

		if node.Type == types.NodeTypeCondition {
			pruneInactiveBranches(&spec, node.ID, branch, activeNodes)
		}
	}

	if err := r.Store.UpdateWorkflowRunStatus(ctx, run.ID, types.RunStatusSucceeded, nil, nil, currentInput); err != nil {
		logger.Error(err, "failed to mark run succeeded", "runId", run.ID)
	}
	// The fire-status mirror's success leg (tsk-suave-corridor-loses):
	// a succeeded run's fire ends at delivered — the routine
	// vocabulary's success status, so trigger_fires reads uniformly
	// across both target shapes. No result payload: the run's output
	// lives on the run row (workflow_runs is the output's audit). The
	// store's terminal-sticky guard keeps the transition exactly-once
	// — a re-driven run cannot flip a failed fire to delivered.
	if run.TriggerFireID != nil && *run.TriggerFireID != "" {
		_ = r.Store.UpdateTriggerFireResult(ctx, *run.TriggerFireID, nil, types.TriggerFireDelivered)
	}
	if run.TriggerID != nil && *run.TriggerID != "" {
		_ = r.Store.ResetTriggerFailures(ctx, *run.TriggerID)
	}
	logger.Info("workflow run succeeded", "runId", run.ID)
}

// executeNode runs one node with its retry policy. dispatchCtx bounds the
// agentd calls and retry waits (the run deadline); ctx carries the store
// writes.
func (r *Reconciler) executeNode(ctx, dispatchCtx context.Context, logger Logger, run *wf.WorkflowRunRow, podIP string, node *wf.SpecNode, input json.RawMessage) (json.RawMessage, string, error) {
	maxAttempts := node.MaxAttempts
	if maxAttempts == 0 {
		maxAttempts = 1
	}

	// #1476 DAG adoption: a superseded attempt's fresh session is an
	// orphan by the node's own retry policy — cleaned via the #1477
	// authorized-delete pattern, with ONE gate the routine path doesn't
	// need: spec-PINNED sessions (data.sessionId) are shared across
	// attempts by authorial intent and are never cleaned. A spec that
	// doesn't parse as agent data pins nothing (script/condition nodes
	// never carry envelope sessions anyway).
	pinnedSession := false
	if node.Type == types.NodeTypeAgent {
		var data wf.AgentNodeData
		pinnedSession = json.Unmarshal(node.Data, &data) == nil && data.SessionID != ""
	}

	var lastErr error
	for attempt := 1; attempt <= maxAttempts; attempt++ {
		nodeRunID := uuid.New().String()
		_ = r.Store.CreateNodeRun(ctx, &wf.WorkflowNodeRunRow{
			ID: nodeRunID, WorkflowRunID: run.ID,
			NodeID: node.ID, NodeType: node.Type,
			Status: types.NodeRunStatusRunning, Attempt: attempt, Input: input,
			StartedAt: time.Now().UTC(),
		})

		req := &NodeExecRequest{
			NodeID: node.ID, NodeType: node.Type,
			// #1327: run identity rides every dispatch (retry-stable —
			// the loop re-sends the same run/node pair); agentd derives
			// the harness dedupe key from it on the agent path.
			WorkflowID: run.WorkflowID, RunID: run.ID,
			Spec: node.Data, Input: input, Timeout: node.Timeout,
		}

		resp, err := r.AgentdClient.Execute(dispatchCtx, run.WorkspaceID, podIP, req)
		// #1882: an agentd-reported ephemeral teardown propagates
		// platform-side the moment it is observed — success and failure
		// legs alike (the failure legs fall through to the retry/classify
		// code below unchanged).
		// #1882: ONE propagation point per attempt response — every leg
		// (transport-err, errorCode, delivered) and intermediates see
		// the same tail; the per-leg calls main carried are folded here.
		r.propagateDeletedSession(ctx, logger, run.WorkspaceID, resp)
		if err != nil {
			errMsg, _ := json.Marshal(map[string]string{"error": err.Error()})
			ec := types.RunErrorCodeNodeFailed
			_ = r.Store.UpdateNodeRunStatus(ctx, nodeRunID, types.NodeRunStatusFailed, nil, nil, &ec, errMsg)
			lastErr = err
		} else if resp.ErrorCode != "" {
			// Ledger item 4 (2026-12-12 sweep): http nodes dispatch through
			// the scriptwrap envelope, so agentd reports their failures with
			// the runtime's generic script_failed code — anything keyed on
			// node error codes bucketed http failures with script failures.
			// The remap is node-type-aware and preserves the underlying
			// error text verbatim; agentd's raw code still drives the
			// transient-retry classification above (script_failed wrapping
			// an opencode 500/502/503 stays retryable either way).
			ec := resp.ErrorCode
			if node.Type == types.NodeTypeHTTP && ec == types.RunErrorCodeScriptFailed {
				ec = ledgerHTTPRequestFailedCode
			}
			errMsg, _ := json.Marshal(map[string]string{"error": resp.Detail, "code": ec})
			_ = r.Store.UpdateNodeRunStatus(ctx, nodeRunID, types.NodeRunStatusFailed, nil, nil, &ec, errMsg)
			lastErr = fmt.Errorf("%s: %s", ec, resp.Detail)
		} else {
			var branchPtr *string
			if resp.Branch != "" {
				branchPtr = &resp.Branch
			}
			_ = r.Store.UpdateNodeRunStatus(ctx, nodeRunID, types.NodeRunStatusSucceeded, resp.Output, branchPtr, nil, nil)
			return resp.Output, resp.Branch, nil
		}

		if attempt < maxAttempts {
			// Node retries are UNCONDITIONAL (author-set maxAttempts),
			// so EVERY non-final failed attempt is superseded — its
			// envelope session (present only when one survived: fresh
			// "new"-mode sessions, or an ephemeral whose teardown
			// failed) is an orphan. Best-effort; failures log inside
			// the delete path and the retry proceeds.
			if resp != nil && resp.SessionID != "" && !pinnedSession && r.PasswordProvider != nil {
				DeleteSessionAuthorized(ctx, logger, r.Store, r.PasswordProvider, r.SessionDelete, r.agentdPort(), run.WorkspaceID, podIP, resp.SessionID, deletePurposeNodeRetry)
			}
			select {
			case <-time.After(time.Duration(attempt) * time.Second):
			case <-dispatchCtx.Done():
				return nil, "", dispatchCtx.Err()
			}
		}
	}
	return nil, "", lastErr
}

// propagateDeletedSession runs the #1882 delete effects for a session
// agentd reports as deleted by an ephemeral teardown (deletedSessionId
// on the node envelope). No-op for nil propagator or an absent field —
// including every response shape older agentd produces. #1915: the
// effects are wrapped in the same mark→effects→clean discipline the
// Scheduler's carrier tail runs (propagateCarrierDelete) — kind=
// 'carrier' origin mark BEFORE the effects (a mid-effects failure then
// leaves a re-apable mark: the #1901 reap bypass admits kind='carrier'
// rows only; unmarked, the history-bearing ghost stays
// kept_for_operator), clean after (origin rows must not accumulate per
// run). Best-effort: a failed mark logs and the effects still run; a
// failed clean logs and the mark survives (fail-safe direction).
func (r *Reconciler) propagateDeletedSession(ctx context.Context, logger Logger, workspaceID string, resp *NodeExecResponse) {
	if resp == nil || resp.DeletedSessionID == "" || r.SessionDelete == nil {
		return
	}
	if r.Store != nil {
		if err := r.Store.RecordSessionOrigin(ctx, &wf.SessionOriginRow{
			SessionID:   resp.DeletedSessionID,
			WorkspaceID: workspaceID,
			Origin:      types.SessionOriginWorkflow,
			Kind:        types.SessionOriginKindCarrier,
			Title:       "workflow ephemeral carrier",
			CreatedAt:   time.Now().UTC(),
		}); err != nil {
			// The mark is belt-and-braces, not a precondition: the
			// effects below still run; only the reconcile self-heal
			// degrades (the pre-#1915 behavior).
			logger.Error(err, "workflow: failed to mark ephemeral carrier origin", "workspaceID", workspaceID, "sessionId", resp.DeletedSessionID)
		}
	}
	logger.Info("workflow: propagating ephemeral carrier delete", "workspaceID", workspaceID, "sessionId", resp.DeletedSessionID)
	if err := r.SessionDelete.PropagateSessionDeleted(ctx, workspaceID, resp.DeletedSessionID); err != nil {
		logger.Error(err, "workflow: ephemeral carrier delete effects failed; carrier mark kept for the reconcile reap", "workspaceID", workspaceID, "sessionId", resp.DeletedSessionID)
		return
	}
	if r.Store != nil {
		if err := r.Store.DeleteSessionOrigin(ctx, resp.DeletedSessionID); err != nil {
			logger.Error(err, "workflow: failed to clean ephemeral carrier origin mark", "workspaceID", workspaceID, "sessionId", resp.DeletedSessionID)
		}
	}
}

// agentdPort returns the reconciler's configured override or the
// production default (mirrors the Scheduler's field).
func (r *Reconciler) agentdPort() int {
	if r.AgentdPort != 0 {
		return r.AgentdPort
	}
	return agentdExecPort()
}

// authorizeRunTarget is the run-pickup backstop: every workflow run —
// manual, cron- or webhook-minted — passes here before its workspace is
// activated. A target the workflow's owner may not reach fails the run
// (no activation, no dispatch). A MISSING workspace falls through only
// when the workflow's on_missing=create policy will provision a fresh
// owner-scoped workspace; otherwise it fails closed
// (target_workspace_not_found). An infrastructure fault fails closed
// (never executes unjudged).
func (r *Reconciler) authorizeRunTarget(ctx context.Context, logger Logger, run *wf.WorkflowRunRow) bool {
	if r.TargetAuthz == nil || run.WorkspaceID == "" {
		return true
	}
	policy, ownerType, ownerID, perr := r.Store.GetWorkflowPolicy(ctx, run.WorkflowID)
	if perr != nil {
		logger.Error(perr, "workflow run: owner lookup for target authorization failed; run not executed", "runId", run.ID)
		r.failRun(ctx, logger, run, types.RunErrorCodeWorkspaceUnavailable, fmt.Sprintf("target workspace authorization unavailable: %v", perr))
		return false
	}
	err := AuthorizeWorkspaceTarget(ctx, r.TargetAuthz, ownerType, ownerID, run.WorkspaceID)
	switch {
	case err == nil:
		return true
	case isTargetNotFound(err):
		// A missing workspace is only executable through the
		// on_missing=create recovery below, which provisions a FRESH
		// workspace for the workflow's own owner (never the stored id).
		// Without that policy, fail closed here with an explicit reason
		// instead of relying on the activation failure.
		if policy == types.OnMissingCreate && r.WorkspaceCreator != nil {
			return true
		}
		logger.Error(err, "workflow run refused: target workspace not found", "runId", run.ID, "workflowId", run.WorkflowID)
		r.failRun(ctx, logger, run, types.RunErrorCodeWorkspaceUnavailable, TargetWorkspaceNotFoundReason+": the run's target workspace does not exist")
		return false
	case isTargetForbidden(err):
		logger.Error(err, "workflow run refused: target workspace not accessible to the workflow owner", "runId", run.ID, "workflowId", run.WorkflowID)
		r.failRun(ctx, logger, run, types.RunErrorCodeWorkspaceUnavailable, TargetWorkspaceForbiddenReason+": the workflow's owner has no access to the target workspace")
		return false
	default:
		logger.Error(err, "workflow run: target authorization failed; run not executed", "runId", run.ID)
		r.failRun(ctx, logger, run, types.RunErrorCodeWorkspaceUnavailable, fmt.Sprintf("target workspace authorization unavailable: %v", err))
		return false
	}
}

// timeoutRun ends a run that outlived workflows.maxRunDurationSec: status
// timed_out, error code timed_out, and the same fire-mirror and trigger
// failure accounting as any failed run.
func (r *Reconciler) timeoutRun(ctx context.Context, logger Logger, run *wf.WorkflowRunRow, deadline time.Duration) {
	logger.Info("workflow run timed out", "runId", run.ID, "maxRunDuration", deadline.String())
	r.endRunUnsuccessfully(ctx, logger, run, types.RunStatusTimedOut, types.RunErrorCodeTimedOut,
		fmt.Sprintf("run exceeded workflows.maxRunDurationSec (%s)", deadline))
}

func (r *Reconciler) failRun(ctx context.Context, logger Logger, run *wf.WorkflowRunRow, errorCode, detail string) {
	r.endRunUnsuccessfully(ctx, logger, run, types.RunStatusFailed, errorCode, detail)
}

func (r *Reconciler) endRunUnsuccessfully(ctx context.Context, logger Logger, run *wf.WorkflowRunRow, status, errorCode, detail string) {
	errMsg, _ := json.Marshal(map[string]string{"error": detail, "code": errorCode})
	ec := errorCode
	_ = r.Store.UpdateWorkflowRunStatus(ctx, run.ID, status, &ec, errMsg, nil)
	// The fire-status mirror (tsk-suave-corridor-loses, REPORT.md §C
	// bug 4): a workflow-target fire's audit row must reach a TERMINAL
	// status when its run does — pre-fix the row stayed "fired" forever
	// (the failure visible only in workflow_runs and the counter). The
	// typed error (code + message, the run's own error envelope)
	// lands in actionResult — the workflow-fire convention, where
	// create-time failures already carry their payloads — and the
	// status flips to failed. Exactly-once: the store's terminal-sticky
	// guard makes node retries and run re-drives no-ops (the first
	// terminal outcome stands), so this write can never double-write
	// or clobber. Best-effort, like every fire-mirror leg.
	if run.TriggerFireID != nil && *run.TriggerFireID != "" {
		if aerr := r.Store.UpdateTriggerFireAction(ctx, *run.TriggerFireID, errMsg); aerr != nil {
			logger.Error(aerr, "workflow: failed to mirror run failure onto fire row", "runId", run.ID, "fireId", *run.TriggerFireID)
		}
		_ = r.Store.UpdateTriggerFireResult(ctx, *run.TriggerFireID, nil, types.TriggerFireFailed)
	}
	if run.TriggerID != nil && *run.TriggerID != "" {
		// The 2026-12-12 fire-storm fix (REPORT.md Bug 1): run failures
		// must drive the SAME increment+disarm-at-threshold semantics as
		// every other failure site — the #1454 consolidation missed this
		// one, so consecutiveFailures climbed while the trigger stayed
		// enabled and kept minting a failing run every fire, and the
		// #1834 residue gate in executeRun could never arm. The threshold
		// rides the trigger row, so resolve it first; a row that cannot
		// be read (transient store error, trigger deleted mid-storm)
		// degrades to the increment-only leg — the breaker needs the
		// row's threshold, and in the real store an increment on a gone
		// row is a zero-row no-op, so that class's accounting is
		// unchanged from the pre-fix shape.
		trigger, terr := r.Store.GetTriggerByID(ctx, *run.TriggerID)
		if terr != nil || trigger == nil {
			logger.Error(terr, "workflow: failed to load trigger for run-failure accounting", "runId", run.ID, "triggerId", *run.TriggerID)
			n, _ := r.Store.IncrementTriggerFailures(ctx, *run.TriggerID)
			logger.Info("incremented trigger failures", "triggerId", *run.TriggerID, "count", n)
			return
		}
		n, tripped := accountTriggerFailure(ctx, r.Store, trigger)
		if tripped {
			logger.Info("auto-disabled trigger after consecutive run failures",
				"triggerId", trigger.ID, "count", n, "threshold", trigger.AutoDisableAfter, "runId", run.ID)
		} else {
			logger.Info("incremented trigger failures", "triggerId", trigger.ID, "count", n)
		}
	}
}

func (r *Reconciler) cancelRun(ctx context.Context, logger Logger, run *wf.WorkflowRunRow) {
	ec := types.RunErrorCodeCanceled
	_ = r.Store.UpdateWorkflowRunStatus(ctx, run.ID, types.RunStatusCanceled, &ec, nil, nil)
	r.clearCanceled(run.ID)
}

func (r *Reconciler) Cancel(runID string) {
	r.cancelMu.Lock()
	defer r.cancelMu.Unlock()
	if r.canceledRuns == nil {
		r.canceledRuns = make(map[string]struct{})
	}
	r.canceledRuns[runID] = struct{}{}
}

func (r *Reconciler) isCanceled(runID string) bool {
	r.cancelMu.Lock()
	defer r.cancelMu.Unlock()
	_, ok := r.canceledRuns[runID]
	return ok
}

func (r *Reconciler) clearCanceled(runID string) {
	r.cancelMu.Lock()
	defer r.cancelMu.Unlock()
	delete(r.canceledRuns, runID)
}

// --- Scheduler ---

type Scheduler struct {
	Store        SchedulerStore
	Activator    WorkspaceActivator
	AgentdClient AgentdExecutor
	Logger       Logger
	TickInterval time.Duration
	// PasswordProvider resolves the per-workspace agentd Basic-auth
	// password for the PreserveOnFailure session-delete call (#762).
	PasswordProvider apiinterfaces.WorkspacePasswordProvider
	// AgentdPort overrides the agentd user-mux port for the
	// PreserveOnFailure session-delete call. Zero → default (4097).
	// Tests inject an httptest server port; mirrors HTTPAgentExecutor.Port.
	AgentdPort int
	// SessionIndex mirrors preserved routine sessions into the sidebar's
	// session_index (#1452): the platform's session list surface serves
	// only that index, and the routine fire path never touches the
	// proxy routes that write it. Nil → indexing skipped (fire result
	// is unaffected).
	SessionIndex SessionIndexWriter
	// SessionDelete propagates the engine's authorized session deletes
	// platform-side (#1882): PreserveOnFailure success cleanup,
	// superseded retry-attempt cleanup, and agentd-reported ephemeral
	// teardowns all converge on the same tombstone + row-removal +
	// deleted-broadcast tail the user-route delete performs. Nil ⇒
	// deletes stay pod-side only (the pre-#1882 ghost-row behavior).
	SessionDelete SessionDeletePropagator
	// RetainPreserved enforces the preserved-routine retention cap
	// (S8 / inventory-A G2) after a fire preserves a session: the
	// workspace's oldest preserved routine sessions past the cap are
	// hard-deleted (keepSessionID — the session just preserved — is
	// never a candidate). Runs detached and best-effort. Nil ⇒ no
	// on-preserve prune (the periodic sweep still converges).
	RetainPreserved func(ctx context.Context, workspaceID, podIP, keepSessionID string)
	// TargetAuthz is the routine fire-time ownership backstop (same
	// predicate and nil semantics as Reconciler.TargetAuthz): a stored
	// routine naming a workspace its owner may not target records a
	// failed fire (target_workspace_forbidden) and never activates or
	// dispatches into that workspace.
	TargetAuthz WorkspaceOwnershipChecker
	// Settings supplies workflows.workspaceActivationTimeoutSec, read
	// per routine fire. Nil → 120s.
	Settings EngineSettings
	// GateSessions/GateMessenger deliver a gate script's send
	// (engine_gate_send.go). Nil ⇒ every send fails temporarily
	// (gate_send_unavailable). GateProbe is the index-lag backstop for a
	// raw session id with no index row; nil ⇒ such a ref is temporary.
	GateSessions  GateSessionDirectory
	GateMessenger GateMessenger
	GateProbe     GateSessionProber
}

// SessionIndexWriter is the session-index surface the routine path
// needs: a display title and one activity record per fire. Satisfied by
// the sessionindex service.
type SessionIndexWriter interface {
	UpsertTitle(ctx context.Context, workspaceID, sessionID, title string) error
	RecordMessage(workspaceID, sessionID, title string, at time.Time)
	// Create is the session registry's one row birth (session
	// anti-entropy ID1): existence-checked, tombstone-gated, idempotent;
	// returns the short id.
	Create(ctx context.Context, workspaceID, sessionID string, birth types.SessionBirth) (string, error)
}

func (s *Scheduler) Start(ctx context.Context) error {
	logger := s.Logger
	if logger == nil {
		logger = noopLogger{}
	}

	interval := s.TickInterval
	if interval <= 0 {
		interval = 30 * time.Second
	}
	limit := 50

	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	s.tick(ctx, logger, limit)
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
			s.tick(ctx, logger, limit)
		}
	}
}

func (s *Scheduler) tick(ctx context.Context, logger Logger, limit int) {
	now := time.Now().UTC()
	triggers, err := s.Store.ClaimDueCronTriggers(ctx, now, limit, func(t *wf.TriggerRow) time.Time {
		return computeNextFire(t, now)
	})
	if err != nil {
		logger.Error(err, "scheduler: failed to claim due cron triggers")
		return
	}
	tickInterval := s.TickInterval
	if tickInterval <= 0 {
		tickInterval = 30 * time.Second
	}
	for _, trigger := range triggers {
		s.fireTrigger(ctx, logger, trigger, now, tickInterval)
	}

	pendingFires, err := s.Store.ListPendingRoutineFires(ctx, limit)
	if err != nil {
		logger.Error(err, "scheduler: failed to list pending routine fires")
		return
	}
	for _, fire := range pendingFires {
		s.processPendingRoutineFire(ctx, logger, fire)
	}
}

func (s *Scheduler) fireTrigger(ctx context.Context, logger Logger, trigger *wf.TriggerRow, now time.Time, tickInterval time.Duration) {
	if trigger.NextFireAt != nil && now.Sub(*trigger.NextFireAt) > tickInterval {
		_ = s.Store.CreateTriggerFire(ctx, &wf.TriggerFireRow{
			ID:        uuid.New().String(),
			TriggerID: trigger.ID, SourceType: "cron",
			ActionType: "routine", Status: "skipped",
			FiredAt: *trigger.NextFireAt, CompletedAt: &now,
		})
		return
	}

	envelope := map[string]any{
		"source":      map[string]any{"type": "cron", "id": trigger.ID},
		"received_at": now.Format(time.RFC3339),
	}
	envelopeJSON, _ := json.Marshal(envelope)

	if trigger.WorkflowID != nil && *trigger.WorkflowID != "" {
		s.fireWorkflowTarget(ctx, logger, trigger, envelopeJSON, now)
	} else {
		s.fireRoutineTarget(ctx, logger, trigger, envelopeJSON, now)
	}
}

func (s *Scheduler) fireWorkflowTarget(ctx context.Context, logger Logger, trigger *wf.TriggerRow, envelopeJSON []byte, now time.Time) {
	if trigger.WorkflowID == nil || *trigger.WorkflowID == "" {
		return
	}
	workflowID := *trigger.WorkflowID

	wfRow, err := s.Store.GetWorkflow(ctx, trigger.OwnerType, trigger.OwnerID, workflowID)
	if err != nil {
		// A TRANSIENT store error (pool exhaustion, canceled context) is
		// the platform's problem, not the trigger's: counting it toward
		// auto-disable would disarm healthy triggers during an outage.
		// Only a genuine missing/deleted workflow records a failed fire.
		if !goerrors.Is(err, wf.ErrNotFound) {
			logger.Error(err, "scheduler: workflow lookup failed", "triggerId", trigger.ID, "workflowId", workflowID)
			return
		}
		// A deleted workflow must surface as a failed fire — not a silent
		// tick (#1412). Without this the trigger spins forever with no
		// audit trail and auto-disable never engages.
		errMsg, _ := json.Marshal(map[string]string{"error": "workflow not found", "workflowId": workflowID})
		completed := now
		_ = s.Store.CreateTriggerFire(ctx, &wf.TriggerFireRow{
			ID: uuid.New().String(), TriggerID: trigger.ID, SourceType: "cron",
			InputEnvelope: envelopeJSON, ActionType: "run_workflow",
			ActionResult: errMsg, Status: "failed", FiredAt: now, CompletedAt: &completed,
		})
		s.accountTriggerFailure(ctx, trigger)
		logger.Error(err, "scheduler: workflow target not found", "triggerId", trigger.ID, "workflowId", workflowID)
		return
	}

	// Input mapping (0059): resolve what the fired run's input is per the
	// trigger's mapping — envelope (legacy default, byte-identical to the
	// pre-0059 behavior), body (webhook payload), mapped (static document),
	// with an optional static overlay. One resolver, shared with the
	// webhook fire path (D6).
	runInput, rerr := wf.ResolveTriggerInput(wf.TriggerInputSpec{InputFrom: trigger.InputFrom, Input: trigger.Input}, envelopeJSON)
	if rerr != nil {
		// Unreachable by construction (the envelope above is marshaled in
		// this function); fail the tick, not the audit trail.
		logger.Error(rerr, "scheduler: input resolution failed", "triggerId", trigger.ID, "workflowId", workflowID)
		return
	}

	// Fire-time validation only for opted-in triggers (D3): the envelope
	// can never satisfy a schema with required non-envelope properties, so
	// validating unconditionally would brick every legacy schema-bearing
	// DAG trigger. A mismatch records a validation_error fire with typed,
	// location-only violations (§3.5) and drives the #1412 accounting —
	// no run is queued, zero node executions burned. A stored schema that
	// no longer compiles is a workflow defect: failed fire with
	// {"code":"invalid_input_schema"}.
	if wf.TriggerOptedIn(trigger.InputFrom, trigger.Input) {
		if verr := wf.ValidateRunInput(wfRow.InputSchema, runInput); verr != nil {
			fireStatus := types.TriggerFireValidationError
			var actionResult json.RawMessage
			if goerrors.Is(verr, wf.ErrInvalidInputSchema) {
				fireStatus = types.TriggerFireFailed
				actionResult = json.RawMessage(`{"code":"invalid_input_schema"}`)
			} else {
				actionResult = wf.SchemaMismatchPayload(trigger.InputFrom, verr)
			}
			completed := now
			_ = s.Store.CreateTriggerFire(ctx, &wf.TriggerFireRow{
				ID: uuid.New().String(), TriggerID: trigger.ID, SourceType: "cron",
				InputEnvelope: envelopeJSON, ActionType: "run_workflow",
				ActionResult: actionResult, Status: fireStatus, FiredAt: now, CompletedAt: &completed,
			})
			s.accountTriggerFailure(ctx, trigger)
			// Log locations only — the raw ValidateRunInput error can embed
			// instance-derived content (the §3.5 sanitization rationale); the
			// sanitized payload on the fire row is the auditable detail.
			logger.Error(fmt.Errorf("fired input failed schema validation (%s)", fireStatus),
				"scheduler: fired input failed schema validation",
				"triggerId", trigger.ID, "workflowId", workflowID, "status", fireStatus)
			return
		}
	}

	fireID := uuid.New().String()
	runID := uuid.New().String()

	workspaceID := ""
	if wfRow.TargetWorkspaceID != nil {
		workspaceID = *wfRow.TargetWorkspaceID
	}

	fire := &wf.TriggerFireRow{
		ID: fireID, TriggerID: trigger.ID, SourceType: "cron",
		InputEnvelope: envelopeJSON, ActionType: "run_workflow",
		Status: "fired", FiredAt: now,
	}
	run := &wf.WorkflowRunRow{
		ID: runID, WorkflowID: workflowID, SpecSnapshot: wfRow.SpecJSON,
		Input: runInput, Status: "queued", TriggerID: &trigger.ID,
		WorkspaceID: workspaceID, CreatedAt: now, UpdatedAt: now,
	}

	err = s.Store.CreateWorkflowRunWithFire(ctx, fire, run)
	if err != nil {
		_ = s.Store.CreateTriggerFire(ctx, &wf.TriggerFireRow{
			ID: uuid.New().String(), TriggerID: trigger.ID, SourceType: "cron",
			InputEnvelope: envelopeJSON, ActionType: "run_workflow",
			ActionResult: json.RawMessage(`{"reason":"already_running"}`),
			Status:       "skipped", FiredAt: now, CompletedAt: &now,
		})
		return
	}
	logger.Info("scheduler: fired cron trigger", "triggerId", trigger.ID, "runId", runID)
}

func (s *Scheduler) fireRoutineTarget(ctx context.Context, logger Logger, trigger *wf.TriggerRow, envelopeJSON []byte, now time.Time) {
	if _, ok := routineTargetWorkspace(trigger); !ok {
		// #1440: a trigger with NO reachable target must never tick
		// silently. The common route here is a workflow-targeted trigger
		// whose workflow was DELETED — the workflow_id FK is ON DELETE
		// SET NULL (migration 000020), so by the time the scheduler sees
		// the row, both targets are nil and the loud missing-workflow
		// path in fireWorkflowTarget is unreachable. Record the failure
		// and honor auto-disable, exactly like a missing workflow.
		errPayload, _ := json.Marshal(map[string]string{"reason": "trigger_has_no_target", "hint": "workflow deleted (FK set null) or routine missing workspace_id"})
		completed := now
		_ = s.Store.CreateTriggerFire(ctx, &wf.TriggerFireRow{
			ID: uuid.New().String(), TriggerID: trigger.ID, SourceType: trigger.SourceType,
			InputEnvelope: envelopeJSON, ActionType: "routine", ActionResult: errPayload,
			Status: "failed", FiredAt: now, CompletedAt: &completed,
		})
		s.accountTriggerFailure(ctx, trigger)
		logger.Error(fmt.Errorf("routine trigger has no workspace"), "trigger has no target (workflow deleted or workspace missing); failed fire recorded", "triggerId", trigger.ID)
		return
	}

	fireID := uuid.New().String()

	fire := &wf.TriggerFireRow{
		ID: fireID, TriggerID: trigger.ID, SourceType: trigger.SourceType,
		InputEnvelope: envelopeJSON, ActionType: "routine",
		Status: "fired", FiredAt: now,
	}
	if err := s.Store.CreateTriggerFire(ctx, fire); err != nil {
		logger.Error(err, "routine: failed to create fire row", "triggerId", trigger.ID)
		return
	}

	s.executeRoutine(ctx, logger, trigger, fire)
}

// authorizeRoutineTarget is the routine fire-time backstop: both routine
// doors (the cron fire and the webhook/pending drain) converge on
// executeRoutine, so one check here covers every stored routine. A
// target the trigger's owner may not reach records a failed fire with
// the target_workspace_forbidden reason and the standard failure
// accounting (auto-disable engages); the workspace is never activated.
// A missing workspace fails the fire closed too
// (target_workspace_not_found — routines have no on_missing recovery)
// and disables the trigger (disabledReason workspace_not_found);
// an infrastructure fault fails the fire closed.
func (s *Scheduler) authorizeRoutineTarget(ctx context.Context, logger Logger, trigger *wf.TriggerRow, fireID, workspaceID string) bool {
	if s.TargetAuthz == nil {
		return true
	}
	err := AuthorizeWorkspaceTarget(ctx, s.TargetAuthz, trigger.OwnerType, trigger.OwnerID, workspaceID)
	if err == nil {
		return true
	}
	var payload []byte
	switch {
	case isTargetNotFound(err):
		// Routines have no on_missing recovery: a missing workspace can
		// never execute, so fail closed with an explicit reason.
		logger.Error(err, "routine refused: target workspace not found", "triggerId", trigger.ID, "fireId", fireID)
		payload, _ = json.Marshal(map[string]string{"reason": TargetWorkspaceNotFoundReason, "hint": "the trigger's workspace no longer exists; retarget or delete the trigger"})
		_ = s.Store.UpdateTriggerFireResult(ctx, fireID, payload, "failed")
		s.accountTriggerFailure(ctx, trigger)
		// Permanent: the workspace never comes back, so the trigger is
		// disarmed at once with the reason the owner sees.
		if derr := s.Store.DisableTriggerWithReason(ctx, trigger.ID, wf.DisabledReasonWorkspaceNotFound); derr != nil {
			logger.Error(derr, "routine: failed to disable trigger whose workspace is gone", "triggerId", trigger.ID)
		}
		return false
	case isTargetForbidden(err):
		logger.Error(err, "routine refused: target workspace not accessible to the trigger owner", "triggerId", trigger.ID, "fireId", fireID)
		payload, _ = json.Marshal(map[string]string{"reason": TargetWorkspaceForbiddenReason, "hint": "the trigger's owner has no access to its workspace; retarget or delete the trigger"})
	default:
		logger.Error(err, "routine: target authorization failed; fire not executed", "triggerId", trigger.ID, "fireId", fireID)
		payload, _ = json.Marshal(map[string]string{"error": fmt.Sprintf("target workspace authorization unavailable: %v", err)})
	}
	_ = s.Store.UpdateTriggerFireResult(ctx, fireID, payload, "failed")
	s.accountTriggerFailure(ctx, trigger)
	return false
}

func (s *Scheduler) executeRoutine(ctx context.Context, logger Logger, trigger *wf.TriggerRow, fire *wf.TriggerFireRow) {
	workspaceID := *trigger.WorkspaceID
	fireID := fire.ID
	envelopeJSON := fire.InputEnvelope
	if envelopeJSON == nil {
		envelopeJSON = json.RawMessage(`{}`)
	}

	var resultData json.RawMessage
	var resultStatus string

	if !s.authorizeRoutineTarget(ctx, logger, trigger, fireID, workspaceID) {
		return
	}

	podIP, err := s.Activator.EnsureActive(ctx, workspaceID, workspaceActivationTimeout(ctx, s.Settings))
	if err != nil {
		errMsg, _ := json.Marshal(map[string]string{"error": fmt.Sprintf("workspace activation failed: %v", err)})
		resultData = errMsg
		resultStatus = "failed"
		_ = s.Store.UpdateTriggerFireResult(ctx, fireID, resultData, resultStatus)
		s.accountTriggerFailure(ctx, trigger)
		return
	}

	// #1812: the inline gate script runs BEFORE every other leg — the
	// memory read, the legacy pre-script, and above all the agent (LLM)
	// leg. proceed=false exits with NO LLM call; any failure is
	// fail-closed; the outcome lands in the fire's action_result so the
	// audit self-explains every gated fire.
	var gateVars map[string]string
	if trigger.ScriptLanguage != "" {
		proceed, vars, gateDone := s.runRoutineGate(ctx, logger, trigger, fire, envelopeJSON, workspaceID, podIP)
		if !gateDone {
			return
		}
		if !proceed {
			return
		}
		gateVars = vars
	}

	prompt := trigger.Prompt
	if trigger.MemoryMode == types.MemoryLastResult {
		maxRuns := trigger.MemoryMaxRuns
		if maxRuns <= 0 {
			maxRuns = 1
		}
		if maxRuns == 1 {
			if prevResult, err := s.Store.GetLastRoutineResult(ctx, trigger.ID); err == nil && len(prevResult) > 0 {
				if injected, ok := routinePrevResultInjection(prevResult); ok {
					prompt = strings.ReplaceAll(prompt, "{{.prevResult}}", injected)
				} else {
					logger.Info("routine: stored prev result is not the expected envelope; leaving {{.prevResult}} unreplaced (#1453)", "triggerId", trigger.ID)
				}
			}
		} else {
			if results, err := s.Store.GetRecentRoutineResults(ctx, trigger.ID, maxRuns); err == nil && len(results) > 0 {
				injected := make([]string, 0, len(results))
				for _, r := range results {
					if inj, ok := routinePrevResultInjection(r); ok {
						injected = append(injected, inj)
					}
				}
				if len(injected) > 0 {
					if len(injected) < len(results) {
						logger.Info("routine: dropped non-envelope prev results from {{.prevResult}} injection (#1453)", "triggerId", trigger.ID, "dropped", len(results)-len(injected))
					}
					prompt = strings.ReplaceAll(prompt, "{{.prevResult}}", strings.Join(injected, "\n---\n"))
				} else {
					logger.Info("routine: no stored prev result is the expected envelope; leaving {{.prevResult}} unreplaced (#1453)", "triggerId", trigger.ID)
				}
			}
		}
	}

	if trigger.ScriptPath != "" {
		scriptReq := &NodeExecRequest{
			NodeID: "routine-script", NodeType: "script",
			Spec: buildRoutineScriptSpec(trigger), Input: envelopeJSON,
			Timeout: "5m",
		}
		// #1458: the pre-script leg rides the same bounded transient
		// retry as the agent leg — a provider-blip-shaped 500/502/503 on
		// this leg must not fail the fire either.
		// #1878 review F1: agentd surfaces script failures as HTTP-200
		// error ENVELOPES (err == nil, ErrorCode set) — the gate and
		// agent legs classify those; this leg was ErrorCode-blind, so a
		// failed pre-script on a script-only trigger fell into the
		// sessionless early-return below as delivered (+ a failure-
		// counter reset) — the silent-delivered class, pre-script
		// edition. A non-empty ErrorCode is a leg failure: fail loud,
		// account it, and carry the cause in the fire audit.
		scriptResp, err := executeWithRetry(ctx, s.AgentdClient, workspaceID, podIP, scriptReq, nil, nil)
		if scriptResp != nil && scriptResp.ErrorCode != "" {
			err = fmt.Errorf("%s: %s", scriptResp.ErrorCode, scriptResp.Detail)
		}
		if err != nil {
			cause := fmt.Sprintf("script failed: %v", err)
			errMsg, _ := json.Marshal(map[string]string{"error": cause})
			resultData = errMsg
			resultStatus = "failed"
			// #1878 review r2 F-C: UpdateTriggerFireAction REPLACES the
			// action payload — a trigger whose gate OPENED (its
			// {gate:{proceed,vars}} already audited at the gate leg)
			// must not have that outcome clobbered by the pre-script's
			// failure, so the failure arm carries BOTH keys.
			action := map[string]any{"script": map[string]string{"error": cause}}
			if trigger.ScriptLanguage != "" {
				// The gate leg only reaches here when it OPENED
				// (closed/failed gates returned above), so the preserved
				// outcome is reconstructible in-place: proceed=true plus
				// its vars.
				inner := map[string]any{"proceed": true}
				if len(gateVars) > 0 {
					inner["vars"] = gateVars
				}
				action["gate"] = inner
			}
			actionPayload, _ := json.Marshal(action)
			if aerr := s.Store.UpdateTriggerFireAction(ctx, fireID, actionPayload); aerr != nil {
				logger.Error(aerr, "routine: failed to record pre-script failure", "triggerId", trigger.ID, "fireId", fireID)
			}
			_ = s.Store.UpdateTriggerFireResult(ctx, fireID, resultData, resultStatus)
			s.accountTriggerFailure(ctx, trigger)
			// #1878 review r2 F-A: the arm is LOUD — a failed pre-script
			// fire must leave a log line (the gate leg's fail-closed
			// discipline, engine_gate.go), not only a DB row.
			logger.Error(fmt.Errorf("%s", cause), "routine: pre-script failed — no LLM call", "triggerId", trigger.ID, "fireId", fireID)
			return
		}
		if scriptResp.Output != nil {
			prompt = strings.ReplaceAll(prompt, "{{.scriptResult}}", string(scriptResp.Output))
		}
	}
	prompt = strings.ReplaceAll(prompt, "{{.input}}", string(envelopeJSON))

	// #1812: script-only triggers (gate script, no prompt) have no LLM
	// leg even when the gate opens — the gate ran for its side effects,
	// which IS the delivery. The prompt-less no-script shape keeps its
	// legacy behavior (an agent leg fires, as before).
	// #1882 gap a: ScriptPath-only + empty prompt is script-only work
	// too — the pre-script ran sessionless for its side effects; the
	// fall-through minted an ephemeral carrier per fire for an EMPTY
	// prompt. Owner framing: "we shouldn't need to create a session to
	// run a script." (#1878 keeps the where-scripts-run lane; this is
	// only the agent-leg gate.)
	if (trigger.ScriptLanguage != "" || trigger.ScriptPath != "") && prompt == "" {
		_ = s.Store.UpdateTriggerFireResult(ctx, fireID, nil, "delivered")
		_ = s.Store.ResetTriggerFailures(ctx, trigger.ID)
		logger.Info("routine executed", "triggerId", trigger.ID, "fireId", fireID, "status", "delivered", "scriptOnly", true)
		return
	}

	// #1812: gate vars substitute LAST and in ONE pass — var values land
	// verbatim (a value containing {{.input}} or another {{key}} is
	// never re-processed), unmatched tokens stay literal, and every var
	// (consumed or not) appends as trailing metadata.
	if len(gateVars) > 0 {
		prompt = wf.SubstitutePromptVars(prompt, gateVars) + wf.PromptVarsMetadata(gateVars)
	}

	// #1327: the routine's logical-execution identity — trigger (the
	// reusable definition, stable across fires) + fire (this execution,
	// stable across processPendingRoutineFire re-drives of the SAME
	// pending fire). Distinct fires key apart; a re-driven fire upserts
	// its own transcript message. The routine-script dispatch above
	// carries no identity: script nodes never write to the harness
	// transcript, so the key has no consumer there.
	agentReq := &NodeExecRequest{
		NodeID: "routine-agent", NodeType: "agent",
		WorkflowID: trigger.ID, RunID: fire.ID,
		Spec: buildRoutineAgentSpec(trigger, prompt), Input: envelopeJSON,
		Timeout: "10m",
	}
	// #1441: transient upstream 5xx (model-provider blips surfacing as
	// "opencode returned 5xx") must not fail a fire or burn
	// auto-disable budget — bounded retry with backoff before giving up.
	// #1476: a superseded attempt's session is cleaned before the next
	// dispatch — each attempt runs in a fresh session, and a
	// preserved-mode transient failure's session would otherwise leak
	// as an unrecorded orphan. Best-effort; failure paths log inside.
	cleanupIntermediate := func(ctx context.Context, sessionID string) bool {
		gone := s.deleteRoutineSessionAuthorized(ctx, logger, workspaceID, podIP, sessionID, deletePurposeRetryIntermediate)
		if gone {
			logger.Info("routine: cleaned superseded retry attempt session", "sessionId", sessionID, "triggerId", trigger.ID)
		}
		return gone
	}
	// #1882: every deletedSessionId the retry loop observes — discarded
	// intermediates AND the final response — rides the same carrier
	// tail (origin mark → effects → mark cleanup); onDeleted fires once
	// per response, so the final legs need no second call.
	carrierDeleted := func(ctx context.Context, deletedSessionID string) {
		s.propagateCarrierDelete(ctx, logger, workspaceID, trigger, fireID, deletedSessionID)
	}
	agentResp, err := executeWithRetry(ctx, s.AgentdClient, workspaceID, podIP, agentReq, cleanupIntermediate, carrierDeleted)
	if err != nil {
		errMsg, _ := json.Marshal(map[string]string{"error": fmt.Sprintf("agent call failed: %v", err)})
		resultData = errMsg
		resultStatus = "failed"
		// #1470 residual: a transport failure carries no response
		// object, so a session agentd created mid-attempt is
		// unreachable here — the error envelope only exists on the
		// 200-with-errorCode leg below.
	} else if agentResp.ErrorCode != "" {
		errMsg, _ := json.Marshal(map[string]string{"error": agentResp.Detail, "code": agentResp.ErrorCode})
		resultData = errMsg
		resultStatus = "failed"
		// #1470: a failed fire whose session SURVIVED (PreserveOnFailure
		// semantics — keep on failure; PreserveAlways likewise; agentd
		// tears ephemerals down and omits the id) is exactly the session
		// an operator wants to inspect, so it gets the same origin +
		// index treatment as a delivered fire's session.
		if agentResp.SessionID != "" {
			s.recordRoutineSessionArtifacts(ctx, logger, workspaceID, podIP, trigger, fireID, agentResp.SessionID)
		}
	} else {
		resultStatus = "delivered"
		if trigger.CaptureMode == types.CaptureFull {
			resultData = agentResp.Output
		}

		// Session identity: the #1470 first-class envelope field first
		// (immune to output drift), the output payload as the old-agentd
		// fallback. For PreserveNever it's "" — agentd deletes the
		// ephemeral session (and reports a teardown failure's leak).
		sessionID := routineSessionID(agentResp)

		// PreserveOnFailure: delete session on success.
		sessionDeleted := false
		if trigger.PreserveSession == types.PreserveOnFailure && sessionID != "" {
			sessionDeleted = s.deleteRoutineSessionAuthorized(ctx, logger, workspaceID, podIP, sessionID, deletePurposePreserveOnFailure)
		}

		// Record session origin so the sidebar can show the "routine"
		// badge and link the session back to its trigger. Only record
		// when the session still exists (not deleted by PreserveOnFailure
		// success or PreserveNever ephemeral cleanup).
		if sessionID != "" && !sessionDeleted {
			s.recordRoutineSessionArtifacts(ctx, logger, workspaceID, podIP, trigger, fireID, sessionID)
		}
	}

	_ = s.Store.UpdateTriggerFireResult(ctx, fireID, resultData, resultStatus)

	if resultStatus == "failed" {
		s.accountTriggerFailure(ctx, trigger)
	} else {
		_ = s.Store.ResetTriggerFailures(ctx, trigger.ID)
	}

	logger.Info("routine executed", "triggerId", trigger.ID, "fireId", fireID, "status", resultStatus)
}

// routineSessionID resolves a routine fire's session identity (#1470):
// the first-class envelope field when agentd set it (immune to output
// drift, present on failure envelopes too), else the output payload's
// session_id (the old-agentd wire, where agentd always stamped it on
// delivery and cleared it for deleted ephemerals).
func routineSessionID(resp *NodeExecResponse) string {
	if resp.SessionID != "" {
		return resp.SessionID
	}
	var agentOutput map[string]any
	if json.Unmarshal(resp.Output, &agentOutput) == nil {
		if id, ok := agentOutput["session_id"].(string); ok {
			return id
		}
	}
	return ""
}

// propagateCarrierDelete is the #1882 ephemeral-carrier tail: for a
// session agentd reports as deleted (deletedSessionId on the node
// envelope — a session whose id never appeared in any earlier field,
// because the carrier lived and died inside one node execution), the
// engine (1) origin-MARKS it first, kind=carrier (#1901: the reap
// discriminator — the only kind the carrier bypass admits) — if the
// effects' index write fails, the #1340 reconcile's carrier bypass
// still reaps the ghost row — then (2) runs the platform delete
// effects (tombstone, index death mark + row delete,
// session.status:deleted SSE), and (3) cleans the mark (carriers are
// deleted sessions; origin rows must not accumulate per fire). No-op
// for an empty id or unwired propagator.
func (s *Scheduler) propagateCarrierDelete(ctx context.Context, logger Logger, workspaceID string, trigger *wf.TriggerRow, fireID, deletedSessionID string) {
	if deletedSessionID == "" || s.SessionDelete == nil {
		return
	}
	if err := s.Store.RecordSessionOrigin(ctx, &wf.SessionOriginRow{
		SessionID:   deletedSessionID,
		WorkspaceID: workspaceID,
		Origin:      types.SessionOriginRoutine,
		Kind:        types.SessionOriginKindCarrier,
		TriggerID:   &trigger.ID,
		FireID:      &fireID,
		Title:       trigger.Name,
		CreatedAt:   time.Now().UTC(),
	}); err != nil {
		// The mark is belt-and-braces, not a precondition: the effects
		// below still run; only the reconcile self-heal degrades.
		logger.Error(err, "routine: failed to mark ephemeral carrier origin", "sessionId", deletedSessionID, "triggerId", trigger.ID)
	}
	if err := s.SessionDelete.PropagateSessionDeleted(ctx, workspaceID, deletedSessionID); err != nil {
		logger.Error(err, "routine: ephemeral carrier delete effects failed; carrier mark kept for the reconcile reap", "sessionId", deletedSessionID, "triggerId", trigger.ID)
		return
	}
	if err := s.Store.DeleteSessionOrigin(ctx, deletedSessionID); err != nil {
		logger.Error(err, "routine: failed to clean ephemeral carrier origin mark", "sessionId", deletedSessionID, "triggerId", trigger.ID)
	}
}

// recordRoutineSessionArtifacts writes the origin row (sidebar badge +
// trigger linkage, kind=session — the #1901 preserved-fate verdict:
// NEVER reap-admitted past the operator-review guard) and the
// session_index row (platform list discoverability, #1452) for a
// routine session that exists after its fire — delivered or failed.
// Both writes are best-effort: the fire's outcome is already decided.
// The preserved set then rides its own retention cap (S8): the
// RetainPreserved hook prunes the workspace's oldest preserved routine
// sessions past the cap, off the fire's goroutine.
func (s *Scheduler) recordRoutineSessionArtifacts(ctx context.Context, logger Logger, workspaceID, podIP string, trigger *wf.TriggerRow, fireID, sessionID string) {
	if err := s.Store.RecordSessionOrigin(ctx, &wf.SessionOriginRow{
		SessionID:   sessionID,
		WorkspaceID: workspaceID,
		Origin:      types.SessionOriginRoutine,
		Kind:        types.SessionOriginKindSession,
		TriggerID:   &trigger.ID,
		FireID:      &fireID,
		Title:       trigger.Name,
		CreatedAt:   time.Now().UTC(),
	}); err != nil {
		logger.Error(err, "routine: failed to record session origin", "sessionId", sessionID, "triggerId", trigger.ID)
	}
	s.indexPreservedSession(ctx, logger, workspaceID, sessionID, fireID, trigger.Name)
	if s.RetainPreserved != nil {
		retain := s.RetainPreserved
		// Detached: the prune must not be canceled with the fire's
		// context; bounded so a wedged pod cannot pin the goroutine.
		rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Minute)
		go func() {
			defer cancel()
			retain(rctx, workspaceID, podIP, sessionID)
		}()
	}
}

// indexPreservedSession writes a preserved routine session into the
// session_index underpinning GET /workspaces/:id/sessions (#1452):
// the trigger name as display title plus one activity record so the
// session sorts by its fire time. Best-effort by design — the fire has
// already succeeded; an index failure is logged and never escalates.
//
// Title semantics: each fire creates its own session (the #1327 harness
// key is trigger+fire), so this runs once per session and a user rename
// is never clobbered by a LATER fire. The one window is a re-driven
// pending fire (processPendingRoutineFire after a mid-fire API death):
// the re-drive re-stamps the trigger title over an in-between rename —
// accepted, same class as the re-drive message_count double-count. The
// has_unread flag reads true until the session is opened, identical to
// any unopened interactive session (MarkSessionSeen clears it).
func (s *Scheduler) indexPreservedSession(ctx context.Context, logger Logger, workspaceID, sessionID, fireID, title string) {
	if s.SessionIndex == nil {
		return
	}
	// ID1: the registry's Create — the fire's own execute response
	// (agentd created the session) is the existence evidence; the
	// title and activity record below are update-only observations.
	if _, err := s.SessionIndex.Create(ctx, workspaceID, sessionID, types.SessionBirth{
		Evidence: types.SessionEvidenceCreated,
		Harness:  "opencode",
		Origin:   types.SessionOriginRoutine,
		FireID:   fireID,
	}); err != nil {
		logger.Error(err, "routine: failed to register session", "sessionId", sessionID, "workspaceID", workspaceID)
		return
	}
	if err := s.SessionIndex.UpsertTitle(ctx, workspaceID, sessionID, title); err != nil {
		logger.Error(err, "routine: failed to index session title", "sessionId", sessionID, "workspaceID", workspaceID)
	}
	s.SessionIndex.RecordMessage(workspaceID, sessionID, "", time.Now().UTC())
}

// triggerFailureAccounter is the minimal store seam the ONE
// failure-accounting primitive needs: the increment and the
// disarm-at-threshold verb. Both the Scheduler's and the Reconciler's
// store interfaces satisfy it structurally, so every caller shares the
// primitive without widening either seam.
type triggerFailureAccounter interface {
	IncrementTriggerFailures(ctx context.Context, triggerID string) (int, error)
	DisableTrigger(ctx context.Context, triggerID string) error
}

// accountTriggerFailure is the single failure-accounting primitive for
// trigger-owned executions: one failed execution increments the
// consecutive count once, and a trigger at its auto-disable threshold
// is disarmed. The four inline copies the #1454 consolidation replaced
// had already drifted twice (#1440's silent zombie, #1441's accounting);
// the consolidation itself then missed Reconciler.failRun — the fifth
// site — which ran increment-only for run failures, so a failing
// workflow behind a trigger fired forever (the 2026-12-12 live
// fire-storm, REPORT.md Bug 1) and the #1834 residue gate could never
// arm. Both engine halves now route through THIS primitive: the next
// semantics change happens in one place, never a sixth divergent copy.
// Returns the new consecutive count and whether the breaker tripped
// (for the callers' structured logs).
func accountTriggerFailure(ctx context.Context, store triggerFailureAccounter, trigger *wf.TriggerRow) (count int, tripped bool) {
	n, _ := store.IncrementTriggerFailures(ctx, trigger.ID)
	if n >= trigger.AutoDisableAfter {
		_ = store.DisableTrigger(ctx, trigger.ID)
		return n, true
	}
	return n, false
}

// accountTriggerFailure keeps the Scheduler's historical call shape
// (its ~ten fire-path sites read as one verb); the body is the shared
// primitive above.
func (s *Scheduler) accountTriggerFailure(ctx context.Context, trigger *wf.TriggerRow) {
	_, _ = accountTriggerFailure(ctx, s.Store, trigger)
}

// routineTargetWorkspace returns the routine's execution target. A
// routine trigger without a workspace ID has no reachable target — the
// #1440 zombie class; both entry routes (cron fire and pending-drain)
// validate through this one predicate so the check cannot drift again.
// executeRoutine's dereference relies on this contract.
func routineTargetWorkspace(trigger *wf.TriggerRow) (string, bool) {
	if trigger.WorkspaceID == nil || *trigger.WorkspaceID == "" {
		return "", false
	}
	return *trigger.WorkspaceID, true
}

// routinePrevResultPayload is the {{.prevResult}} injection payload: the
// previous round's own output, without the envelope fields that compound
// the prompt round over round.
type routinePrevResultPayload struct {
	Response json.RawMessage `json:"response"`
	Tokens   json.RawMessage `json:"tokens,omitempty"`
}

// routinePrevResultInjection renders the {{.prevResult}} replacement for
// one stored routine result (#1453). Under captureMode=full the stored
// result is the agent-node output envelope (cmd/workspace-agentd/
// workflow_execute.go: {response, session_id, tokens, prompt, parts}),
// whose prompt field is the FULL rendered prompt of its round —
// injecting the envelope verbatim made round N's prompt embed round
// N-1's result, which embedded round N-1's prompt, which embedded round
// N-2's result... unbounded recursive growth. Only {response, tokens}
// ride; the injection is their compact JSON encoding (content intact —
// structured-output responses are arbitrary JSON, not strings).
//
// A stored blob that is not the expected envelope (not a JSON object,
// or no response key) yields ok=false and is never injected raw: every
// delivered result since the routine feature landed (#688) carries the
// envelope, so an unrecognized shape means corrupted or foreign data,
// and unverifiable bytes in an LLM prompt are the exact hazard class
// this strips. Callers leave the template placeholder unreplaced, as
// they already do when no stored result exists.
func routinePrevResultInjection(stored json.RawMessage) (string, bool) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(stored, &fields); err != nil {
		return "", false
	}
	resp, ok := fields["response"]
	if !ok || len(resp) == 0 {
		return "", false
	}
	out, err := json.Marshal(routinePrevResultPayload{Response: resp, Tokens: fields["tokens"]})
	if err != nil {
		return "", false
	}
	return string(out), true
}

func buildRoutineScriptSpec(trigger *wf.TriggerRow) json.RawMessage {
	envMap := map[string]string{}
	if len(trigger.ScriptEnv) > 0 {
		_ = json.Unmarshal(trigger.ScriptEnv, &envMap)
	}
	envLines := ""
	for k, v := range envMap {
		envLines += fmt.Sprintf("    os.environ[%q] = %q\n", k, v)
	}
	argsStr := ""
	for _, a := range trigger.ScriptArgs {
		argsStr += fmt.Sprintf("%q, ", a)
	}
	handler := fmt.Sprintf(`import subprocess, json, os
%s
def handler(input):
    result = subprocess.run([%q, %s], capture_output=True, text=True, timeout=300)
    return {"exitCode": result.returncode, "stdout": result.stdout, "stderr": result.stderr}
`, envLines, trigger.ScriptPath, argsStr)
	spec := map[string]any{
		"language": "python",
		"handler":  handler,
	}
	out, _ := json.Marshal(spec)
	return out
}

func buildRoutineAgentSpec(trigger *wf.TriggerRow, prompt string) json.RawMessage {
	spec := map[string]any{
		"prompt": prompt,
	}
	if trigger.PreserveSession == types.PreserveAlways || trigger.PreserveSession == types.PreserveOnFailure {
		spec["session"] = "new"
	} else {
		spec["session"] = "ephemeral"
	}
	if trigger.Agent != "" {
		spec["agent"] = trigger.Agent
	}
	out, _ := json.Marshal(spec)
	return out
}

func agentdExecPort() int { return 4097 }

// Purpose labels for the shared authorized session-delete path — the
// delete is caller-neutral; every log line names its caller so an
// operator debugging one class never chases the other's code path.
const (
	deletePurposePreserveOnFailure = "preserve_on_failure_success"
	deletePurposeRetryIntermediate = "retry_intermediate_cleanup"
	deletePurposeNodeRetry         = "dag_node_retry_cleanup"
	// deletePurposeWorkerRetention prefixes the #1966 retention
	// evictions' purpose labels (the suffix carries the ruling ref)
	// — originForPurpose keys the transient carrier mark's honest
	// origin on it.
	deletePurposeWorkerRetention = "board worker retention"
)

// deleteRoutineSession deletes a finished routine's opencode session via
// agentd's authenticated /v1/workflow/session/delete and reports whether the
// session was deleted. Non-2xx responses are logged — before #762's caller
// fix the 401s were silently swallowed and PreserveOnFailure sessions were
// never deleted.
func deleteRoutineSession(ctx context.Context, logger Logger, password, podIP string, port int, sessionID, purpose string) bool {
	if logger == nil {
		logger = noopLogger{}
	}
	// sessionID comes from the workspace agent's output JSON; a control
	// character makes the URL unparseable. This routine runs in the
	// scheduler outside gin's recovery middleware — Do(nil) would crash
	// the API process, so bail on the unparseable URL instead.
	deleteReq, err := http.NewRequestWithContext(ctx, http.MethodDelete,
		fmt.Sprintf("http://%s:%d/v1/workflow/session/delete?sessionId=%s", podIP, port, sessionID), nil)
	if err != nil {
		logger.Error(err, "session delete: invalid URL", "sessionId", sessionID, "purpose", purpose)
		return false
	}
	deleteReq.Header.Set("Authorization", "Basic "+base64.StdEncoding.EncodeToString([]byte(agentd.AuthUsername+":"+password)))

	resp, err := httpClient().Do(deleteReq)
	if err != nil {
		logger.Error(err, "session delete: request failed", "sessionId", sessionID, "purpose", purpose)
		return false
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode >= 400 {
		logger.Error(fmt.Errorf("agentd returned %d", resp.StatusCode), "session delete: failed", "sessionId", sessionID, "purpose", purpose)
		return false
	}
	return true
}

// deleteRoutineSessionAuthorized resolves the workspace password and calls
// deleteRoutineSession for the Scheduler's session-delete paths
// (PreserveOnFailure success cleanup, superseded retry-attempt cleanup).
// A confirmed delete propagates platform-side (#1882) via the wired
// SessionDeletePropagator — the same teardown the user-route delete runs.
func (s *Scheduler) deleteRoutineSessionAuthorized(ctx context.Context, logger Logger, workspaceID, podIP, sessionID, purpose string) bool {
	return DeleteSessionAuthorized(ctx, logger, s.Store, s.PasswordProvider, s.SessionDelete, s.agentdPort(), workspaceID, podIP, sessionID, purpose)
}

// DeleteSessionAuthorized is the caller-neutral authorized-delete core
// shared by the routine scheduler, the DAG reconciler's retry cleanup
// (#1476 DAG adoption), and the board worker-retention prune (#1966):
// nil provider → skipped; every log line carries the purpose label.
// #1882: a CONFIRMED pod-side delete runs
// the platform-side teardown (prop may be nil — unwired engines keep
// the pre-#1882 pod-side-only behavior) — the carrier's session_index
// row was minted during its life and no other route removes it.
// #1915: the confirmed delete origin-marks kind='carrier' BEFORE the
// effects and cleans the mark after (origins may be nil — unwired
// engines keep the pre-#1915 unmarked behavior): the effects' error
// return is void, so an index-write failure is only observable as the
// ghost row surviving — the pre-effects mark is then the ONLY data
// letting the #1901 reap bypass admit it (kept_for_operator is the
// unmarked fate). Fail-safe best-effort: a failed mark logs and the
// effects still run; a failed clean logs and the mark survives (the
// same DB outage that failed the effects' writes fails the clean too).
func DeleteSessionAuthorized(ctx context.Context, logger Logger, origins SessionOriginStore, pp apiinterfaces.WorkspacePasswordProvider, prop SessionDeletePropagator, port int, workspaceID, podIP, sessionID, purpose string) bool {
	if isProtectedSession(ctx, workspaceID, sessionID) {
		// tsk-junior-henna-wounds: every caller here is an automatic
		// cleanup (retention caps, superseded attempts, node retries);
		// none may delete the workspace orchestrator.
		logger.Info("session delete: skipped — the session is the workspace orchestrator", "sessionId", sessionID, "workspaceID", workspaceID, "purpose", purpose)
		return false
	}
	if pp == nil {
		logger.Error(fmt.Errorf("no PasswordProvider configured"), "session delete: no password provider configured", "sessionId", sessionID, "purpose", purpose)
		return false
	}
	password, err := pp.WorkspacePassword(ctx, workspaceID)
	if err != nil {
		logger.Error(err, "session delete: resolve workspace password failed", "sessionId", sessionID, "workspaceID", workspaceID, "purpose", purpose)
		return false
	}
	if !deleteRoutineSession(ctx, logger, password, podIP, port, sessionID, purpose) {
		return false
	}
	if origins != nil {
		if err := origins.RecordSessionOrigin(ctx, &wf.SessionOriginRow{
			SessionID:   sessionID,
			WorkspaceID: workspaceID,
			Origin:      originForPurpose(purpose),
			Kind:        types.SessionOriginKindCarrier,
			Title:       purpose,
			CreatedAt:   time.Now().UTC(),
		}); err != nil {
			// The mark is belt-and-braces, not a precondition: the
			// effects below still run; only the reconcile self-heal
			// degrades (the pre-#1915 behavior).
			logger.Error(err, "session delete: failed to mark carrier origin", "sessionId", sessionID, "purpose", purpose)
		}
	}
	if prop != nil {
		//nolint:contextcheck // teardown must survive a dying fire context
		if err := prop.PropagateSessionDeleted(context.Background(), workspaceID, sessionID); err != nil {
			logger.Error(err, "session delete: delete effects failed; carrier mark kept for the reconcile reap", "sessionId", sessionID, "purpose", purpose)
			return true
		}
	}
	if origins != nil {
		if err := origins.DeleteSessionOrigin(ctx, sessionID); err != nil {
			logger.Error(err, "session delete: failed to clean carrier origin mark", "sessionId", sessionID, "purpose", purpose)
		}
	}
	return true
}

// originForPurpose maps the authorized-delete's purpose label to the
// honest origin value for the transient carrier mark (#1915): the two
// routine cleanups are routine-sourced; the DAG node-retry cleanup is
// workflow-sourced; the board worker-retention eviction (#1966) is
// worker-sourced.
func originForPurpose(purpose string) string {
	if purpose == deletePurposeNodeRetry {
		return types.SessionOriginWorkflow
	}
	if strings.HasPrefix(purpose, deletePurposeWorkerRetention) {
		return types.SessionOriginWorker
	}
	return types.SessionOriginRoutine
}

// agentdPort returns the configured override or the production default.
func (s *Scheduler) agentdPort() int {
	if s.AgentdPort != 0 {
		return s.AgentdPort
	}
	return agentdExecPort()
}

func httpClient() *http.Client {
	return &http.Client{Timeout: 10 * time.Second}
}

func (s *Scheduler) processPendingRoutineFire(ctx context.Context, logger Logger, fire *wf.TriggerFireRow) {
	trigger, err := s.Store.GetTriggerByID(ctx, fire.TriggerID)
	if err != nil {
		// #1473 (mirroring #1412's fireWorkflowTarget split): a
		// TRANSIENT store error (pool exhaustion, canceled context) is
		// the platform's problem, not the fire's — the webhook already
		// 202'd. Leave the fire PENDING; the next tick's drain re-drives
		// it. Never written, never counted.
		if !goerrors.Is(err, wf.ErrNotFound) {
			logger.Error(err, "routine: trigger fetch failed; fire left pending for re-drive", "fireId", fire.ID, "triggerId", fire.TriggerID)
			return
		}
		// Trigger gone mid-tick (the only reachable window — fires
		// cascade-delete with their trigger, migration 000016): fail the
		// fire best-effort with the cause payload. No accounting: no
		// trigger row exists to hold a counter (and the fire row itself
		// is usually already cascade-gone; the write no-ops).
		logger.Error(err, "routine: trigger deleted while fire pending", "fireId", fire.ID, "triggerId", fire.TriggerID)
		errMsg, _ := json.Marshal(map[string]string{"error": "trigger not found"})
		_ = s.Store.UpdateTriggerFireResult(ctx, fire.ID, errMsg, "failed")
		return
	}
	// #1834: auto-disable must disarm BOTH entry routes. The cron claim
	// filters enabled=false; the webhook receiver now skips disabled
	// triggers at mint — but a fire minted BEFORE the disable (a signed
	// delivery racing the auto-disable, or pre-fix residue) still rides
	// this drain into executeRoutine. A disabled trigger's pending fire
	// is skipped, never executed: the gate-closed discipline (absorbing
	// is not failing — no accounting), the row self-explains, and the
	// wedged-headless hammering of the 2026-10-21 outage class stops at
	// the platform's own circuit breaker instead of outliving it.
	if !trigger.Enabled {
		logger.Info("routine: trigger disabled; skipping pending fire", "triggerId", trigger.ID, "fireId", fire.ID)
		skipPayload, _ := json.Marshal(map[string]string{
			"reason": "trigger_disabled",
			"hint":   "auto-disabled after consecutive failures or disabled by the owner",
		})
		_ = s.Store.UpdateTriggerFireResult(ctx, fire.ID, skipPayload, "skipped")
		return
	}

	if _, ok := routineTargetWorkspace(trigger); !ok {
		// #1473 gap 1 — the drain twin of the cron route's #1440 guard:
		// a targetless trigger must never tick silently through either
		// door. Same payload, same accounting, same auto-disable; only
		// the persistence verb differs (the drain updates the row the
		// webhook fire already minted; the cron route creates one).
		logger.Error(fmt.Errorf("no workspace"), "trigger has no target (workflow deleted or workspace missing); failed fire recorded", "triggerId", trigger.ID)
		errPayload, _ := json.Marshal(map[string]string{"reason": "trigger_has_no_target", "hint": "workflow deleted (FK set null) or routine missing workspace_id"})
		_ = s.Store.UpdateTriggerFireResult(ctx, fire.ID, errPayload, "failed")
		s.accountTriggerFailure(ctx, trigger)
		return
	}

	s.executeRoutine(ctx, logger, trigger, fire)
}

func computeNextFire(trigger *wf.TriggerRow, now time.Time) time.Time {
	var cfg types.CronSourceConfig
	_ = json.Unmarshal(trigger.SourceConfig, &cfg)
	next, err := wf.NextCronFire(&cfg, now)
	if err == nil {
		return next
	}
	// Legacy rows written before write-time validation (#1411): an
	// unloadable tz falls back to UTC (the historical engine behavior —
	// invalid tz was never meant to pause the trigger); an unparseable
	// expr retries in an hour rather than spin every tick.
	if cfg.TZ != "" {
		utcCfg := cfg
		utcCfg.TZ = ""
		if next, err := wf.NextCronFire(&utcCfg, now); err == nil {
			return next
		}
	}
	return now.Add(time.Hour)
}

func topoSort(spec *wf.Spec) []int {
	inDeg := make(map[string]int, len(spec.Nodes))
	idx := make(map[string]int, len(spec.Nodes))
	for i := range spec.Nodes {
		inDeg[spec.Nodes[i].ID] = 0
		idx[spec.Nodes[i].ID] = i
	}
	for _, e := range spec.Edges {
		inDeg[e.Target]++
	}
	var queue []int
	for i := range spec.Nodes {
		if inDeg[spec.Nodes[i].ID] == 0 {
			queue = append(queue, i)
		}
	}
	var order []int
	for len(queue) > 0 {
		n := queue[0]
		queue = queue[1:]
		order = append(order, n)
		for _, e := range spec.Edges {
			if e.Source == spec.Nodes[n].ID {
				inDeg[e.Target]--
				if inDeg[e.Target] == 0 {
					queue = append(queue, idx[e.Target])
				}
			}
		}
	}
	return order
}

func pruneInactiveBranches(spec *wf.Spec, condNodeID, matchedBranch string, active map[int]bool) {
	var matchedTargets, unmatchedTargets []string
	for _, e := range spec.Edges {
		if e.Source != condNodeID {
			continue
		}
		if e.SourceHandle == matchedBranch {
			matchedTargets = append(matchedTargets, e.Target)
		} else {
			unmatchedTargets = append(unmatchedTargets, e.Target)
		}
	}

	matchedReachable := make(map[string]bool)
	for _, t := range matchedTargets {
		for n := range bfsReachableByNodeID(spec, t) {
			matchedReachable[n] = true
		}
	}

	for _, t := range unmatchedTargets {
		for n := range bfsReachableByNodeID(spec, t) {
			if !matchedReachable[n] {
				if i, ok := findNodeIndexByID(spec, n); ok {
					active[i] = false
				}
			}
		}
	}
}

func bfsReachableByNodeID(spec *wf.Spec, startID string) map[string]bool {
	adj := make(map[string][]string)
	for _, e := range spec.Edges {
		adj[e.Source] = append(adj[e.Source], e.Target)
	}
	reachable := map[string]bool{startID: true}
	queue := []string{startID}
	for len(queue) > 0 {
		node := queue[0]
		queue = queue[1:]
		for _, next := range adj[node] {
			if !reachable[next] {
				reachable[next] = true
				queue = append(queue, next)
			}
		}
	}
	return reachable
}

func findNodeIndexByID(spec *wf.Spec, id string) (int, bool) {
	for i := range spec.Nodes {
		if spec.Nodes[i].ID == id {
			return i, true
		}
	}
	return -1, false
}

// --- HTTPAgentExecutor ---

// HTTPAgentExecutor calls agentd on the workspace pod via HTTP.
// Uses context for cancellation and timeout propagation.
type HTTPAgentExecutor struct {
	Port   int
	Client *http.Client
	// PasswordProvider resolves the per-workspace agentd Basic-auth
	// password (US-46.11; *handlers.ProxyHandler satisfies it). Required —
	// agentd rejects unauthenticated node dispatches (#762).
	PasswordProvider apiinterfaces.WorkspacePasswordProvider
}

func (e *HTTPAgentExecutor) Execute(ctx context.Context, workspaceID, podIP string, req *NodeExecRequest) (*NodeExecResponse, error) {
	if e.PasswordProvider == nil {
		return nil, fmt.Errorf("HTTPAgentExecutor: no PasswordProvider configured (workspace %s)", workspaceID)
	}
	password, err := e.PasswordProvider.WorkspacePassword(ctx, workspaceID)
	if err != nil {
		return nil, fmt.Errorf("HTTPAgentExecutor: resolve workspace password for %s: %w", workspaceID, err)
	}

	body, _ := json.Marshal(req)
	port := e.Port
	if port == 0 {
		port = 4097
	}
	url := fmt.Sprintf("http://%s:%d/v1/workflow/node/execute", podIP, port)

	httpReq, err := http.NewRequestWithContext(ctx, "POST", url, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Authorization", "Basic "+base64.StdEncoding.EncodeToString([]byte(agentd.AuthUsername+":"+password)))

	client := e.Client
	if client == nil {
		client = &http.Client{Timeout: 15 * time.Minute}
	}

	resp, err := client.Do(httpReq)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()

	respBody, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		return nil, err
	}

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("agentd node execute returned %d: %s", resp.StatusCode, strings.TrimSpace(string(respBody)))
	}

	var nodeResp NodeExecResponse
	if err := json.Unmarshal(respBody, &nodeResp); err != nil {
		return nil, err
	}
	return &nodeResp, nil
}

// AppEngineLogger adapts an external logger to the engine's Logger interface.
// The concrete type is created by the caller (app.go) — this struct is just
// a type definition that the caller wraps around its own logger.
type AppEngineLogger struct {
	LogFn func(msg string, kv ...any)
	ErrFn func(err error, msg string, kv ...any)
}

func (l *AppEngineLogger) Info(msg string, kv ...any) {
	if l.LogFn != nil {
		l.LogFn(msg, kv...)
	}
}

func (l *AppEngineLogger) Error(err error, msg string, kv ...any) {
	if l.ErrFn != nil {
		l.ErrFn(err, msg, kv...)
	}
}
