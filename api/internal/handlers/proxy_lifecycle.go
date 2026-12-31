// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package handlers

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/lenaxia/llmsafespaces/pkg/agentd"

	"github.com/lenaxia/llmsafespaces/api/internal/services/outbox"

	"github.com/lenaxia/llmsafespaces/api/internal/interfaces"
	"github.com/lenaxia/llmsafespaces/api/internal/services/activity"
	"github.com/lenaxia/llmsafespaces/api/internal/services/eventbroker"
	"github.com/lenaxia/llmsafespaces/api/internal/services/workspace"
	apitypes "github.com/lenaxia/llmsafespaces/api/internal/types"
	"github.com/lenaxia/llmsafespaces/pkg/types"
)

func (h *ProxyHandler) EnableSessionParentResolution() {
	if h.sessionParents != nil {
		return
	}
	h.sessionParents = newSessionParentCache(h.fetchSessionParent)
}

func (h *ProxyHandler) Start() error {
	var startErr error
	h.startOnce.Do(func() {
		h.started = true
		h.stopCh = make(chan struct{})
		h.userBroker = eventbroker.NewUserEventBroker()

		h.activityTracker = activity.NewActivityTracker(h.k8sClient, h.logger, h.namespace)
		if err := h.activityTracker.Start(); err != nil {
			startErr = fmt.Errorf("starting activity tracker: %w", err)
			return
		}

		// #1316: wire the ledger probe BEFORE the watcher starts — an
		// Active event in the seed window must find it armed, and the
		// write must happen-before any goroutine that reads it.
		if h.outbox != nil {
			h.outbox.SetLedgerProbe(h.outboxLedgerProbe)
		}

		watcher, err := workspace.NewWatcher(h.k8sClient, h.logger, h.namespace, h.onPhaseChange)
		if err != nil {
			_ = h.activityTracker.Stop()
			startErr = fmt.Errorf("creating CRD watcher: %w", err)
			return
		}
		watcher.SetUserBroker(h.userBroker)
		if h.versionSyncCb != nil {
			watcher.SetVersionSyncCallback(h.versionSyncCb)
		}
		// #1760: supervisor-restart detection on the same watch stream —
		// an AgentRestarted stamp change publishes the agent_restarted
		// SSE event to the owning user (live toast in open chats).
		watcher.SetRestartCallback(h.onAgentRestart)
		if err := watcher.Start(); err != nil {
			_ = h.activityTracker.Stop()
			startErr = fmt.Errorf("starting CRD watcher: %w", err)
			return
		}
		h.watcher = watcher
		h.phaseSource = watcher
		// #902 semantics live on in the state reconciler: gates that die
		// (pod churn) heal on its tick; usage-gate Open is idempotent.
		go h.stateReconciler(stateReconcileIntervalFromEnv())
		// Session anti-entropy S2: the session-index convergence pass
		// on its own tick, independent of the sidebar.
		go h.sessionIndexTicker(sessionIndexTickInterval)

		// D3 (#907): the outbox delivery worker — detached from any
		// request context; survives client disconnects (the incident's
		// message-loss class). The bridge re-resolves the workspace and
		// re-checks quota per delivery.
		if h.outbox != nil {
			h.outbox.SetOnDelivered(h.outboxOnDelivered)
			h.outbox.SetOnStaged(h.outboxOnStaged)
			wctx, wcancel := context.WithCancel(context.Background())
			h.outboxCancel = wcancel
			h.outboxDone = make(chan struct{})
			go func() {
				<-h.stopCh
				wcancel()
			}()
			go func() {
				defer close(h.outboxDone)
				h.outbox.Run(wctx, h.outboxDeliver, outboxTick)
			}()
		}
	})
	return startErr
}

// stateReconcileInterval is the state reconciler's tick (gate arming,
// D6 sweep, statusz self-heal). Var for tests.
var stateReconcileInterval = 60 * time.Second

// stateReconcileIntervalEnvVar makes the convergence tick
// deploy-configurable (tsk-sober-column-masks scope 2: the periodic
// sync's interval, default 60s). A Go duration string; parse failure
// or a sub-second value falls back to the default — a mis-set knob
// must never turn the pass into a hot loop.
const stateReconcileIntervalEnvVar = "LSS_STATE_RECONCILE_INTERVAL"

// stateReconcileIntervalFromEnv resolves the reconciler tick: the env
// override when it parses to ≥ 1s, else the package default (the
// tests' overridable var).
func stateReconcileIntervalFromEnv() time.Duration {
	raw := os.Getenv(stateReconcileIntervalEnvVar)
	if raw == "" {
		return stateReconcileInterval
	}
	d, err := time.ParseDuration(raw)
	if err != nil || d < time.Second {
		return stateReconcileInterval
	}
	return d
}

func (h *ProxyHandler) Stop() error {
	h.stopOnce.Do(func() {
		if h.stopCh != nil {
			close(h.stopCh)
		}
		if h.watcher != nil {
			h.watcher.Stop()
		}
		if h.activityTracker != nil {
			_ = h.activityTracker.Stop()
		}
		// Bounded join of the outbox Run loop (it joins its own workers;
		// a mid-turn delivery can legitimately hold it for
		// DeliveryTimeout, so the wait is best-effort in production —
		// but deterministic in tests, where no delivery is in flight).
		if h.outboxDone != nil {
			select {
			case <-h.outboxDone:
			case <-time.After(5 * time.Second):
			}
		}
	})
	return nil
}

func (h *ProxyHandler) GetPasswordGetter() interfaces.WorkspacePasswordProvider {
	return h
}

func (h *ProxyHandler) SetAgentStateChecker(c AgentStateChecker) {
	h.agentStateChecker = c
}

func (h *ProxyHandler) SetVersionSyncCallback(cb workspace.VersionSyncCallback) {
	h.versionSyncCb = cb
}

func (h *ProxyHandler) SetMeteringService(svc interfaces.MeteringService) {
	h.meteringSvc = svc
}

func (h *ProxyHandler) GetBroker() BrokerPublisher {
	if h.userBroker == nil {
		return nil
	}
	return h.userBroker
}

func (h *ProxyHandler) GetWorkspaceOwner(workspaceID string) string {
	if h.userBroker == nil {
		return ""
	}
	return h.userBroker.WorkspaceOwner(workspaceID)
}

// publishWorkspaceEvent fans out a workspace-scoped SSE event to subscribers.
func (h *ProxyHandler) publishWorkspaceEvent(workspaceID string, evt apitypes.WorkspaceSSEEvent) {
	if h.userBroker != nil {
		h.userBroker.PublishToWorkspace(workspaceID, evt)
	}
}

// publishWorkspaceAndUserEvent delivers an event to BOTH the workspace stream
// (active-view consumers) and the user stream (cross-workspace, replay-buffered).
// Use for low-frequency events that affect global UI state (agent.question,
// agent.permission). The user-stream copy carries WorkspaceID so the frontend
// can route it; the workspace-stream copy does not (implicit for subscribers).
// If the workspace owner is unrecorded, the user-stream publish is skipped
// silently — the workspace-stream publish still fires.
func (h *ProxyHandler) publishWorkspaceAndUserEvent(workspaceID string, evt apitypes.WorkspaceSSEEvent) {
	if h.userBroker == nil {
		return
	}
	h.userBroker.PublishToWorkspace(workspaceID, evt)
	if userID := h.userBroker.WorkspaceOwner(workspaceID); userID != "" {
		evt.WorkspaceID = workspaceID
		h.userBroker.PublishToUser(userID, evt)
	}
}

// session.status status values for the #1627 archive lifecycle. The
// frontend's SessionActivityProvider keys on these to move sessions
// into/out of the Archived group in every open tab.
const (
	sessionStatusArchived   = "archived"
	sessionStatusUnarchived = "unarchived"
)

// PublishSessionArchived announces an archive/unarchive transition on
// the workspace + user streams (#1627) — the #786 pattern: without the
// user-stream copy, every other tab keeps rendering the session as
// live. Called by the router after the session-index write commits;
// publishing after persistence means subscribers never see a state the
// DB does not hold.
func (h *ProxyHandler) PublishSessionArchived(workspaceID, sessionID string, archived bool) {
	status := sessionStatusArchived
	if !archived {
		status = sessionStatusUnarchived
	}
	// #1817 piece 3: phrase-key the clear so it matches the phrase-keyed
	// busy flip (the archive half of the stuck-busy).
	evt := apitypes.WorkspaceSSEEvent{
		Type:      "session.status",
		SessionID: sessionID,
		Status:    status,
	}
	h.translateSessionIDToPhrase(context.Background(), workspaceID, &evt)
	h.publishWorkspaceAndUserEvent(workspaceID, evt)
}

func (h *ProxyHandler) GetAllKnownPhases() map[string]string {
	if h.watcher == nil {
		return nil
	}
	return h.watcher.GetAllKnownPhases()
}

// outboxTick is the outbox delivery scan interval. Var for tests.
var outboxTick = 1 * time.Second

// SetAgentdEndpointForTest points the whole ABI-surface resolution (pod
// IP, port, password) at a test stub.
func (h *ProxyHandler) SetAgentdEndpointForTest(baseURL, password string) {
	h.agentdEndpointOverride = func(context.Context, string) (string, string, error) {
		return baseURL, password, nil
	}
}

// SetAgentdPortForTest redirects the ABI-surface port at a test stub
// (zero → agentd.AgentdPort). The #1372 sessions Act path resolves the
// same endpoint as the outbox deliverer and the actions route.
func (h *ProxyHandler) SetAgentdPortForTest(port int) {
	h.agentdPortOverride = port
}

// outboxDeliver bridges the outbox worker to the agentd delivery
// ledger (design 0055 M2/M4, US-69.8). Confirmed delivery completes via
// the outbox's OnDelivered hook (wired in Start) — the SINGLE seam for
// the cross-cutting events (SSE queue.update/sent, activity,
// session-index, llm_request usage).
//
// #1627 ruling (b): the archived gate covers EVERY entry — fresh AND
// prior-attempt — BEFORE the ledger path. The terminus deliverer
// re-POSTs when a prior ledger row is failed/not-found
// (outbox_terminus.go), so a prior-attempt entry gated only after the
// terminus return would re-deliver into an archived session.
func (h *ProxyHandler) outboxDeliver(ctx context.Context, workspaceID, sessionID string, e outbox.Entry) error {
	if err := h.archivedDeliveryRefusal(ctx, workspaceID, sessionID); err != nil {
		return err
	}
	return h.agentdTerminusDeliver(ctx, workspaceID, sessionID, e)
}

// agentdTerminusDeliver is the US-69.8 terminus: resolve the pod's ABI
// surface with the proxy's resume-safe semantics, then POST/poll the
// ledger (the deliverer implements the I10 mapping).
func (h *ProxyHandler) agentdTerminusDeliver(ctx context.Context, workspaceID, sessionID string, e outbox.Entry) error {
	d := &agentdDeliverer{
		resolve: func(ctx context.Context, ws, ses string) (string, string, error) {
			return h.agentdEndpoint(ctx, ws)
		},
	}
	return d.deliver(ctx, workspaceID, sessionID, e)
}

// outboxOnDelivered is the single confirmed-delivery seam: cross-cutting
// events (activity, session-index, metering) plus the queue.update/sent
// SSE that clears the frontend pill deterministically (#987 — the
// outbox path previously never emitted it).
func (h *ProxyHandler) outboxOnDelivered(workspaceID, sessionID string, e outbox.Entry) {
	// US-69.11: a confirmed delivery means a turn may start — arm the
	// busy-gated usage stream so billing + the state bridge see it. The
	// gate drops itself after the idle settle window.
	h.UsageStream().Open(workspaceID)
	h.postOutboxDeliverSuccess(workspaceID, sessionID, e)
	h.publishQueueEvent(workspaceID, sessionID, "sent", e.ID, "")
}

// outboxOnStaged publishes the picked-up signal: the entry left the
// visible queue and its delivery POST is in flight. The delivery send
// is synchronous turn-to-completion (the V2 admit-and-schedule path is
// dormant on the pinned opencode, #755), so without this event the pill
// renders "Sending…" for the whole multi-minute turn. Frontends clear
// the pill here — TUI parity: once the agent owns the message it is in
// the conversation, not the queue. The authoritative cleanup remains
// queue.update/sent at confirmed delivery (outboxOnDelivered).
func (h *ProxyHandler) outboxOnStaged(workspaceID, sessionID string, e outbox.Entry) {
	h.publishQueueEvent(workspaceID, sessionID, "delivering", e.ID, "")
}

// postOutboxDeliverSuccess mirrors postAdapterSuccess for the detached
// delivery path (no gin context: the accept-time userID and a synthetic
// request id ride the entry).
func (h *ProxyHandler) postOutboxDeliverSuccess(workspaceID, sessionID string, e outbox.Entry) {
	if h.activityTracker != nil {
		h.activityTracker.Record(workspaceID)
	}
	if h.sessionIndex != nil && sessionID != "" {
		// Design 0066 registration seam (detached delivery path).
		regCtx, regCancel := context.WithTimeout(context.Background(), 5*time.Second)
		h.sessionIndex.Register(regCtx, workspaceID, sessionID, "")
		regCancel()
		h.sessionIndex.RecordMessage(workspaceID, sessionID, "", time.Now())
	}
	if h.meteringSvc != nil && workspaceID != "" {
		if e.UserID != "" {
			h.meteringSvc.Record(types.UsageEvent{
				IdempotencyKey: fmt.Sprintf("llmreq:%s:%d", workspaceID, time.Now().UnixNano()),
				Owner:          types.BillingOwner{ID: e.UserID, Type: types.OwnerTypeUser},
				ActorID:        e.UserID,
				WorkspaceID:    workspaceID,
				EventType:      "llm_request",
				EventSubtype:   "message",
				Quantity:       1,
				Source:         "api",
				EventTime:      time.Now(),
				RequestContext: map[string]any{
					"request_id": "outbox:" + e.ID,
					"session_id": sessionID,
				},
			})
		}
	}
}

// D6 (#998) tunables. BusyOlderThan: a session busy this long is
// escalated (design sketch said 900s; 15 min of continuous busy with no
// idle is the hung-and-alive signature post-watchdog-demotion) — kept as
// a semantic guard. BusyNoProgress (#1685, owner ruling): MESSAGE-LEVEL
// evidence window — the alert additionally requires that no new message
// from either side (LLM-completed or user-sent) has arrived for this
// long; 30 min because the fleet's healthy turns regularly run 30-60+
// min with long tool executions, and busy-age alone fired on them (the
// dogfooded false-positive noise). Stream chunks/tool activity do NOT
// reset the clock. AlertCooldown: minimum spacing between alerts for the
// same workspace — unattended sessions stay busy until a human acts, so
// an alert per tick would be noise. Vars for tests.
var (
	busyAlertOlderThan  = 15 * time.Minute
	busyAlertNoProgress = 30 * time.Minute
	busyAlertCooldown   = 30 * time.Minute
)

// escalateHungs publishes workspace.alert for every watched Active
// workspace whose statusz reports oldest_busy_seconds past the threshold
// (D6/#998: hung-and-alive sessions — suppressed-forever by design D1 —
// are surfaced to the owner instead of executed). Statusz fetch failure
// is silent-to-log: the alert path must not add load when the pod is
// merely slow (the tracker/alerting stack covers hard failures).
//
// Resolution (the D6 follow-up): when a workspace that HAS alerted is
// observed no longer hung, the sweep resolves its persisted alerts
// (resolved_at) and emits workspace.alert_resolved so connected clients
// drop the badge and reloading clients never re-latch it from history.
// Workspaces that have alerted keep being polled through the alert
// cooldown — recovery detection cannot ride the cooldown or a hang
// that ends one minute after an alert stays "live" in the feed for the
// full cooldown window.
func (h *ProxyHandler) escalateHungs(workspaceIDs []string) {
	for _, wid := range workspaceIDs {
		// Cooling implies an entry in busyAlerts implies alerted, so
		// there is no "cooling but not alerted" case to skip here:
		// every workspace is fetched; alerted ones resolve-or-re-alert,
		// the rest alert when first hung.
		alerted := h.busyAlerted(wid)
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		podIP, podErr := h.statuszPodIP(ctx, wid)
		if podErr != nil {
			// Transient (client/Get/timeout): UNKNOWN, not no-pod —
			// a blip must not resolve a live hang. The still-hung
			// cooldown check below stays silent either way.
			cancel()
			continue
		}
		if podIP == "" {
			cancel()
			// Confirmed non-Active (phaseSource lag): resolve here;
			// the onPhaseChange hook covers the normal path.
			if alerted {
				h.resolveHungs(wid)
			}
			continue
		}
		sz, err := h.fetchStatusz(ctx, wid, podIP)
		cancel()
		if err != nil {
			continue
		}
		if !hungEvidence(sz) {
			if alerted {
				h.resolveHungs(wid)
			}
			continue
		}
		if h.busyAlertCooling(wid) {
			// Still hung, inside the re-alert cooldown: no new alert,
			// no resolution — the hang persists.
			continue
		}
		h.publishWorkspaceAndUserEvent(wid, apitypes.WorkspaceSSEEvent{
			Type:      "workspace.alert",
			SessionID: oldestSession(sz.BusyAges),
			Status:    "session_hung",
			Data: map[string]any{
				"alert":                 "session_hung",
				"oldest_busy_seconds":   sz.OldestBusySeconds,
				"last_progress_seconds": sz.LastProgressSeconds,
				"busy_ages":             sz.BusyAges,
				"policy":                "notify_only",
				// Workspace-scoped on purpose (ruling R5): the evidence
				// (last_progress_seconds) is the max silence across the
				// busy set — it must not read as attributed to the
				// oldest-busy session named by SessionID above.
				"guidance": "no new messages in any busy session beyond the evidence window — likely hung-and-alive; stop or resume manually",
			},
		})
		h.markBusyAlerted(wid)
		// #998 finding 4: persist the alert so it lands in session
		// history for workflow surfaces and survives SSE disconnects.
		// Non-blocking (bounded queue + drainer); nil = SSE-only.
		if h.sessionAlerts != nil {
			h.sessionAlerts.RecordAlert(wid, oldestSession(sz.BusyAges), "session_hung", sz.OldestBusySeconds)
		}
		// The manager-facing wake (2026-12-14 incident: seven notify-only
		// log lines, zero wakes — a human reading the log line was the
		// design's missing dependency). The wake rides the subscription/
		// event surface — the claim's story, fanned out to the containing
		// epic's and project's subscribers by the matcher's existing
		// #2311 semantics. Notify-only policy UNCHANGED: the wake is
		// advisory, nothing acts on the hung session here. Best-effort +
		// bounded (a wedged board degrades to the log, never wedges the
		// sweep); unwired seam / no claim = the alert remains the surface.
		h.publishSessionHungWake(wid, oldestSession(sz.BusyAges), sz)
		h.logger.Warn("D6 escalation: session hung (notify-only)",
			"workspaceID", wid, "oldestBusySeconds", sz.OldestBusySeconds, "lastProgressSeconds", sz.LastProgressSeconds)
	}
}

// hungEvidence is the #1685 two-window gate: the 15-min busy floor AND
// the 30-min message-silence window must BOTH be met. Message silence
// (LastProgressSeconds = time since the last LLM-completed or user-sent
// message, workspace-max over the busy set) is the evidence the owner
// ruled on — a long tool execution with a message 20 minutes ago is a
// HEALTHY long turn, not a hang. 0/absent progress means
// evidence-unavailable: no busy session, agentd restarted mid-turn and
// lost the stamp, or a PRE-#1685 agentd that never emits the field
// (the mixed-fleet blackout, disclosed in the CHANGELOG — such
// workspaces never alert until their agentd rolls forward). Fail
// toward silence.
func hungEvidence(sz *agentd.StatuszResponse) bool {
	if sz.OldestBusySeconds < int(busyAlertOlderThan.Seconds()) {
		return false
	}
	if sz.LastProgressSeconds <= 0 {
		return false // evidence unavailable — never alert on busy-age alone
	}
	return sz.LastProgressSeconds >= int(busyAlertNoProgress.Seconds())
}

// resolveHungs closes out a workspace's live hung condition: persisted
// alerts get resolved_at, subscribers get workspace.alert_resolved, and
// the cooldown entry is dropped (a fresh hang re-alerts immediately,
// not after the stale cooldown).
func (h *ProxyHandler) resolveHungs(workspaceID string) {
	h.publishWorkspaceAndUserEvent(workspaceID, apitypes.WorkspaceSSEEvent{
		Type:   "workspace.alert_resolved",
		Status: "session_hung",
		Data: map[string]any{
			"alert":  "session_hung",
			"policy": "notify_only",
		},
	})
	if h.sessionAlerts != nil {
		h.sessionAlerts.ResolveWorkspace(workspaceID)
	}
	h.clearBusyAlerted(workspaceID)
	h.logger.Info("D6 escalation: session recovered (hang resolved)",
		"workspaceID", workspaceID)
}

// fetchStatusz GETs /v1/statusz from the agentd admin port using the
// shared bearer-candidate machinery (workspace secret admin-token, the
// same path reconcileSessionState uses).
func (h *ProxyHandler) fetchStatusz(ctx context.Context, workspaceID, podIP string) (*agentd.StatuszResponse, error) {
	// Production PodIPs carry no port; test fakes listen on ephemeral
	// ports and pass host:port. Append the admin port only for bare hosts.
	host := podIP
	if !strings.Contains(host, ":") {
		host = fmt.Sprintf("%s:%d", host, agentd.AgentdAdminPort)
	}
	url := fmt.Sprintf("http://%s/v1/statusz", host) //nolint:gosec // G107: internal pod
	resp, err := GetWithBearers(ctx, h.httpClient, url, h.adminBearerCandidates(ctx, workspaceID, ""))
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close() //nolint:errcheck // best-effort
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("statusz %d", resp.StatusCode)
	}
	var sz agentd.StatuszResponse
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&sz); err != nil {
		return nil, err
	}
	return &sz, nil
}

// busyAlerts records last-alert time per workspace for the D6 cooldown.
// Guarded by busyAlertsMu; empty map = no cooldowns (fresh boot re-alerts).
func (h *ProxyHandler) busyAlertCooling(workspaceID string) bool {
	h.busyAlertsMu.Lock()
	defer h.busyAlertsMu.Unlock()
	last, ok := h.busyAlerts[workspaceID]
	return ok && time.Since(last) < busyAlertCooldown
}

// busyAlerted reports whether the workspace has an alert on record that
// has not been observed resolved (entry present in the cooldown map).
func (h *ProxyHandler) busyAlerted(workspaceID string) bool {
	h.busyAlertsMu.Lock()
	defer h.busyAlertsMu.Unlock()
	_, ok := h.busyAlerts[workspaceID]
	return ok
}

// clearBusyAlerted drops the cooldown entry at resolution: a subsequent
// hang alerts immediately instead of waiting out a stale cooldown.
func (h *ProxyHandler) clearBusyAlerted(workspaceID string) {
	h.busyAlertsMu.Lock()
	delete(h.busyAlerts, workspaceID)
	h.busyAlertsMu.Unlock()
}

func (h *ProxyHandler) markBusyAlerted(workspaceID string) {
	h.busyAlertsMu.Lock()
	h.busyAlerts[workspaceID] = time.Now()
	h.busyAlertsMu.Unlock()
}

func oldestSession(ages map[string]int) string {
	best, bestAge := "", -1
	for id, age := range ages {
		if age > bestAge {
			best, bestAge = id, age
		}
	}
	return best
}
