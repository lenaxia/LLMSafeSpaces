// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

// refresh_workspace.go — tsk-rugged-porcupine-seizes: the self-scoped
// refresh tool. An in-workspace session re-creates ITS OWN pod (the
// refresh-compute path: RestartGeneration++ → the controller rebuilds
// the pod against the same PVC, #1505 user-consented force semantics)
// without bothering the human.
//
// The scoping is STRUCTURAL, not policy: the tool takes NO workspace
// identifier — zero parameters through which another workspace could
// even be addressed. The pod's own identity (WORKSPACE_ID, read from
// pod env exactly like rename_workspace/automationDeps) is the only
// scope the fire request can carry, and the API-side automation
// handler re-derives the workspace from the SA principal and refuses
// any mismatch (403). The strict-args refusal (callMCPTool's
// refresh_workspace case) rejects every workspace-addressing argument
// spelling loudly and unconditionally.
//
// Receipt, then fire: the tool answers IMMEDIATELY with the receipt
// (grace window, fire deadline, resume semantics) and the fire leaves
// only after the bounded grace — the caller's tool result returns
// BEFORE the restart request leaves the pod (the ordering pin), so
// the exchange can never vanish into a pod death. Idempotence: a
// second call while a refresh is pending returns the ORIGINAL receipt
// verbatim — one generation bump per armed cycle, never two.

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/lenaxia/llmsafespaces/pkg/testguard"
	"go.uber.org/zap"
)

const (
	// refreshReasonMinLength is the tool's floor for the required
	// reason: an accidental refresh must be impossible to emit (the
	// story's "no accidental refreshes" bar — one character is a slip,
	// sixteen is a sentence).
	refreshReasonMinLength = 16
	// refreshReasonMaxLength bounds the free text riding the restart
	// marker and the audit log line (the marker stays a small, scannable
	// record, not a transcript).
	refreshReasonMaxLength = 512
	// refreshGraceDefault is the default fire delay: ~45s for the
	// calling agent to finish its thought, write its commit, and see
	// its own tool result — comfortably past a turn's tail, far below
	// any lease/heartbeat cadence that might be tempted to retry.
	refreshGraceDefault = 45 * time.Second
	// refreshGraceEnv overrides the grace (MILLISECONDS) — the
	// test/binary-probe knob; production never sets it.
	refreshGraceEnv = "LLMSAFESPACES_REFRESH_WORKSPACE_GRACE_MS"
	// refreshFireTimeout bounds the fire request itself (the
	// automation-seam family's 30s posture).
	refreshFireTimeout = 30 * time.Second
	// refreshFirePath is the API-side internal automation route
	// (SA-token TokenReview, pod-identity scoped).
	refreshFirePath = "/internal/v1/automation/workspace/refresh"
)

// refreshReceipt is the tool result — stable field order so byte
// equality between the original and a replayed receipt holds by
// construction (json.Marshal of a struct never reorders).
type refreshReceipt struct {
	Status      string `json:"status"`
	WorkspaceID string `json:"workspace_id"`
	Reason      string `json:"reason"`
	GraceSecs   int64  `json:"grace_seconds"`
	FiresAt     string `json:"fires_at"`
	Detail      string `json:"detail"`
	Resume      string `json:"resume"`
	Idempotence string `json:"idempotence"`
}

// pendingRefresh is the armed cycle: the original receipt (replays
// return it verbatim) plus the fire deadline. It lives for the
// process's lifetime — exactly as long as the pod it describes.
type pendingRefresh struct {
	receipt  string
	deadline time.Time
}

// refreshState is the process-wide single armed refresh. agentd is one
// process per pod; a second armed cycle is meaningless (the pod the
// first cycle kills is the one that would have carried the second).
var refreshState struct {
	mu      sync.Mutex
	pending *pendingRefresh
}

// refreshWorkspaceGrace resolves the grace window. Anything but a
// strict positive integer of milliseconds falls back to the default:
// unparsable, PARTIALLY parsable ("1e3", "0x10", "800ms" — Sscanf
// would silently accept all three, shrinking the grace to ~0 and
// voiding the receipt-before-fire ordering pin), zero-or-negative, or
// empty — a bad knob must never shorten the ordering guarantee by
// accident. The knob exists for tests and binary probes (smallest
// legitimate value in use: 100ms).
func refreshWorkspaceGrace() time.Duration {
	raw := strings.TrimSpace(os.Getenv(refreshGraceEnv))
	if raw == "" {
		return refreshGraceDefault
	}
	ms, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || ms <= 0 {
		return refreshGraceDefault
	}
	return time.Duration(ms) * time.Millisecond
}

// writeAgentRefreshRestartMarkers lands the typed refresh reason on
// both marker planes (see the comment above the function's home in
// refresh_workspace.go for the full plane rationale). The typed enum
// member (RestartReasonAgentRefresh) is the machine-readable reason —
// the family's contract — and the agent's free text rides the
// AgentReason field for the surfaces that render it (the nudge's
// composed text, the operator reading the marker). The pending-turn
// hint (#2420 item 6, design 0080 §6.2 step 1) rides the same
// DECISION-time write: the calling session's id + the in-flight
// instruction's transcript identity, the boot-time resume-replay's
// anchor. Nil hint = no pendingTurn field — the legacy shape stays
// byte-identical (every other writer and every hint-less refresh).
func writeAgentRefreshRestartMarkers(agentReason string, hint *PendingTurnHint) {
	m := restartReason{
		Reason:      RestartReasonAgentRefresh,
		Timestamp:   time.Now().UTC().Format(time.RFC3339),
		AgentReason: agentReason,
		PendingTurn: hint,
	}
	if err := writeRestartReasonMarkerValue(markerPathFromEnv(), m); err != nil {
		log.Warn("refresh_workspace: pod-local restart marker unwritable — attribution degrades, refresh proceeds",
			zap.String("path", markerPathFromEnv()), zap.Error(err))
	}
	pvcPath := platformDirFromEnv() + "/last-restart-reason.json"
	if err := writeRestartReasonMarkerValue(pvcPath, m); err != nil {
		log.Warn("refresh_workspace: PVC restart marker unwritable — the resume nudge will not see this reason, refresh proceeds",
			zap.String("path", pvcPath), zap.Error(err))
	}
}

// workspaceAddressingArgKeys are every spelling a model has been
// observed (or plausibly pattern-matched) to emit when it tries to
// aim a self-scoped tool at some other target. The refusal is
// UNCONDITIONAL — unlike the board strict-args lane it is not
// rollout-guarded: the story's core constraint is structural, and a
// flag-off tolerance would make the self-scope a policy instead.
var workspaceAddressingArgKeys = []string{
	"workspaceId", "workspace_id", "workspaceID", "workspace",
	"targetWorkspaceId", "target_workspace_id", "target",
	"sessionId", "session_id", "id",
}

// refuseWorkspaceAddressingArgs is the strict-args lane for
// refresh_workspace: any workspace-addressing argument key is
// refused loudly, unconditionally, with the teaching recovery
// (re-emit without the field — the tool is self-scoped by design).
func refuseWorkspaceAddressingArgs(tool string, args map[string]any) error {
	for _, k := range workspaceAddressingArgKeys {
		if _, present := args[k]; present {
			return fmt.Errorf("%s failed: %q is a workspace-addressing field — this tool is structurally self-scoped (the pod it runs in is the only workspace it can refresh, and no argument can change that); re-emit the call with only the reason field", tool, k)
		}
	}
	return nil
}

//
// Best-effort by construction (the family's M3 posture): a degraded
// PVC must not veto the one recovery action a degraded pod has.
// Failures log loudly; the refresh proceeds.

// mcpRefreshWorkspace implements the refresh_workspace MCP tool.
// The receipt is composed and returned BEFORE the fire leaves — the
// ordering pin — and a replay while a cycle is armed returns the
// original receipt verbatim (the idempotence pin). A failed fire
// clears the armed state so a later call can re-arm honestly.
//
// #2420 item 6 (design 0080 §6.2 step 1): the pending-turn hint is
// captured BEFORE the arm cycle (a bounded, best-effort transcript
// read — a degraded store must never veto or delay the one recovery
// action a degraded pod has) and rides the DECISION-time marker write
// inside the atomic arm cycle: arm+marker(+hint) one critical
// section — the landed ordering pin's extension. A replay observes
// either no cycle or the fully-armed one (hint included), never a
// half, and never a marker rewrite.
func mcpRefreshWorkspace(ctx context.Context, harnessPassword, callerSession, reason string) (string, error) {
	reason = strings.TrimSpace(reason)
	if len(reason) < refreshReasonMinLength {
		return "", fmt.Errorf("reason is required and must be at least %d characters (a refresh terminates this pod — the reason records why, and it must not be emittable by accident)", refreshReasonMinLength)
	}
	if len(reason) > refreshReasonMaxLength {
		return "", fmt.Errorf("reason exceeds maximum length (%d)", refreshReasonMaxLength)
	}

	// Workspace identity comes from pod env, never from tool
	// arguments (the rename_workspace/automationDeps rule). The SA
	// token authenticates the pod to the API's automation surface,
	// which re-derives the workspace from the principal and refuses
	// any mismatch — another workspace is structurally unaddressable.
	saToken, apiURL, workspaceID, err := automationDeps()
	if err != nil {
		return "", err
	}

	// Idempotence fast path: an armed cycle replays the ORIGINAL
	// receipt before any capture, any marker touch, any second arm.
	// (The double-checked arm below re-verifies under the lock after
	// the capture — the capture must never widen into a second arm.)
	refreshState.mu.Lock()
	if refreshState.pending != nil {
		original := refreshState.pending.receipt
		refreshState.mu.Unlock()
		return original, nil
	}
	refreshState.mu.Unlock()

	// The pending-turn hint capture (§6.2 step 1): the calling
	// session's in-flight instruction identity, from the transcript
	// truth. Best-effort by construction — nil hint on any failure,
	// the refresh proceeds (the boot sweep's tail predicate still
	// covers the session; the M3 posture: a degraded store must not
	// veto the one recovery action a degraded pod has).
	hint := capturePendingTurnHint(ctx, harnessPassword, callerSession)

	grace := refreshWorkspaceGrace()
	deadline := time.Now().Add(grace)

	encoded, err := buildRefreshReceipt(workspaceID, reason, grace, deadline)
	if err != nil {
		return "", err
	}

	refreshState.mu.Lock()
	if refreshState.pending != nil {
		// Idempotence-in-grace: the original receipt, verbatim — no
		// second arm, no second bump, no marker rewrite. (Re-verified
		// after the capture: two concurrent calls capture, one arms,
		// the loser replays the original — never a second cycle.)
		original := refreshState.pending.receipt
		refreshState.mu.Unlock()
		return original, nil
	}
	// The restart marker at DECISION time, ONCE per armed cycle (the
	// family's M3 ruling: a marker written at completion time is lost
	// exactly when it is needed most). It lives BELOW the pending
	// check so a replay rewrites NOTHING — the original marker bytes
	// stand. It runs inside the critical section deliberately: arm+
	// marker(+hint) become one atomic cycle (a concurrent replay
	// observes either no cycle or the fully-armed one — never a half).
	// The writes are two small files on an uncontended lock (one cycle
	// per pod). Best-effort: a degraded PVC must not veto the one
	// recovery action a degraded pod has — failures log loudly and the
	// refresh proceeds (the receipt's resume text still tells the next
	// boot what happened).
	writeAgentRefreshRestartMarkers(reason, hint)
	refreshState.pending = &pendingRefresh{receipt: string(encoded), deadline: deadline}
	refreshState.mu.Unlock()

	// Receipt-then-fire: the goroutine waits the grace BEFORE building
	// any request — the receipt below is already in the caller's hands
	// when the restart request leaves the pod (the ordering pin).
	//nolint:contextcheck // the fire must OUTLIVE the tool call's context by design: the request context dies the moment the receipt returns, and the fire leaves ~45s later — threading it would cancel the restart before it fired (the newStateAuthority Background precedent, stated in reverse)
	go armWorkspaceRefreshFire(saToken, apiURL, workspaceID, reason, grace, deadline)

	return string(encoded), nil
}

// refreshPendingTurnCaptureBudget bounds the decision-time hint
// capture: one bounded transcript read on the caller's session (the
// newest-first evidence page — the in-flight instruction is recent by
// definition, one page suffices). The receipt-then-fire ordering pin
// survives the capture by construction: the capture completes before
// the receipt is composed, and the fire leaves a full grace later.
const refreshPendingTurnCaptureBudget = 3 * time.Second

// capturePendingTurnHint reads the calling session's in-flight
// instruction identity off the transcript truth (design 0080 §6.2
// step 1: "the last user message with no assistant turn after it —
// the transcript is PVC-persisted truth"). The evidence walk is
// newest-first (the #1311 paging contract), so the FIRST user row on
// the FIRST page is the in-flight instruction — the calling session
// is busy mid-turn by definition (it is executing this very tool
// call), so its newest user message IS the instruction the cut will
// interrupt. Best-effort: no caller identity, a degraded or slow
// store, or a session with no readable transcript yields nil — the
// refresh proceeds hint-less and the boot sweep's tail predicate
// carries the identification. The walk rides the tool call's own
// context with the bounded budget on top: the capture completes BEFORE
// the receipt returns, so the caller's context is live throughout (a
// caller-canceled walk aborts into the hint-less path below — the
// refresh proceeds either way).
func capturePendingTurnHint(ctx context.Context, harnessPassword, callerSession string) *PendingTurnHint {
	if callerSession == "" || harnessPassword == "" {
		return nil
	}
	// The capture rides the tool call's own ctx (it completes BEFORE the
	// receipt returns — the caller's context is live throughout) with
	// the bounded budget on top; a caller-canceled walk aborts into the
	// hint-less best-effort path below.
	walkCtx, cancel := context.WithTimeout(ctx, refreshPendingTurnCaptureBudget)
	defer cancel()
	instructionID, err := newestUserMessageID(walkCtx, harnessPassword, callerSession)
	if err != nil {
		log.Warn("refresh_workspace: pending-turn capture failed — the refresh proceeds hint-less (the boot sweep's tail predicate still covers the session)",
			zap.String("sessionID", callerSession), zap.Error(err))
		return nil
	}
	if instructionID == "" {
		return nil
	}
	return &PendingTurnHint{SessionID: callerSession, InstructionID: instructionID}
}

// newestUserMessageID walks the session's newest-first evidence page
// and returns the newest USER message's id — the in-flight
// instruction's transcript identity. "" (nil error) when the page
// holds no user row (nothing persisted to replay — nothing to hint).
// The store's error philosophy is the #1311 discipline: a transport
// failure, a non-2xx, or a corrupt body is an ERROR (indeterminate —
// never a false "no instruction").
func newestUserMessageID(ctx context.Context, harnessPassword, sessionID string) (string, error) {
	client := newHarnessEvidenceClient(harnessPassword)
	reader := opencodeStoreReader{client: client, gen: newOCAskGeneration(client)}
	items, _, err := reader.fetchMessageEvidencePage(ctx, sessionID, "")
	if err != nil {
		return "", err
	}
	for _, it := range items {
		if it.Kind == "user" && it.ID != "" {
			return it.ID, nil
		}
	}
	return "", nil
}

// newHarnessEvidenceClient builds the bounded loopback client the
// hint capture reads through (the OpenCodeClient shape the evidence
// walk serves; the 5s transport posture matches main's construction —
// the capture's own ctx is the tighter bound).
func newHarnessEvidenceClient(password string) *OpenCodeClient {
	// The PROCESS-WIDE generation latch (#2238's discipline — the same
	// pin newCredentialStager rides): the capture must take the same
	// arm the pod's other harness-facing constructions take, never a
	// per-call probe. The boot window's zero value (V1) is the
	// mixed-fleet posture; the reader's own ocAskGeneration probe
	// re-resolves when the latch has not landed yet (the capture is
	// not on a hot path).
	return (&OpenCodeClient{password: password, client: &http.Client{Timeout: 5 * time.Second}}).
		withServerGeneration(agentdServerGeneration.Load())
}

// buildRefreshReceipt composes and marshals the receipt. Marshal of a
// struct is deterministic — byte equality between the original and a
// replayed receipt holds by construction (json never reorders fields).
//
// #2420 item 6 (design 0080 §3.6, TestPin_RR_ReceiptResumeText_Kept):
// the Resume text and the actual replay behavior must AGREE — today's
// text promised "#2222's turn-resume re-drives an interrupted turn",
// but the runtime supervisor never sees a refresh cut (the pod dies
// before any turn-end frame lands), so the promise could not fire —
// the over-promise the #2420 evidence caught. The boot-time
// resume-replay makes the promise true, and the text says exactly what
// the code does. The Idempotence line is the receipt's own documented
// contract ("a second call before this pod dies returns this same
// receipt — one restart armed, never two") and stays byte-identical —
// the idempotence pins (TestMCPRefreshWorkspace_IdempotentReplayInGrace)
// hold it untouched.
func buildRefreshReceipt(workspaceID, reason string, grace time.Duration, deadline time.Time) ([]byte, error) {
	receipt := refreshReceipt{
		Status:      "refresh_scheduled",
		WorkspaceID: workspaceID,
		Reason:      reason,
		GraceSecs:   int64(grace / time.Second),
		FiresAt:     deadline.UTC().Format(time.RFC3339),
		Detail:      "TERMINATES THIS POD: at fires_at the platform bumps this workspace's restart generation (the refresh-compute path, #1505 force semantics — in-flight turns are cut by design) and the controller re-creates the pod against the same PVC (~15-20s). Your files persist. Your reason is recorded in the restart marker, and your in-flight turn's instruction is captured at decision time so the next boot can re-drive it.",
		Resume:      "Your session resumes on your next message; the turn the refresh cut is re-driven ONCE at the next boot (the boot-time resume-replay, #2420 — the captured instruction is re-prompted as an auditable [auto-resume] message, bounded by #1732's one-resume budget).",
		Idempotence: "A second call before this pod dies returns this same receipt — one restart is armed, never two.",
	}
	encoded, err := json.Marshal(receipt)
	if err != nil {
		return nil, fmt.Errorf("compose refresh receipt: %w", err)
	}
	return encoded, nil
}

// armWorkspaceRefreshFire waits the grace, then fires the one restart
// request. A failed fire clears the armed state (honesty: the receipt
// promised a fire that did not land — a later call can re-arm); the
// deadline-keyed guard keeps the clear scoped to THIS cycle (a
// concurrent re-arm after a clear cannot exist: re-arm requires the
// pending state to be nil, which only this clear or a process death
// produces).
func armWorkspaceRefreshFire(saToken, apiURL, workspaceID, reason string, grace time.Duration, deadline time.Time) {
	time.Sleep(grace)
	if err := fireWorkspaceRefresh(saToken, apiURL, workspaceID, reason); err != nil {
		log.Error("refresh_workspace: fire failed — armed state cleared, a later call can re-arm",
			zap.String("workspaceID", workspaceID), zap.Error(err))
		refreshState.mu.Lock()
		if refreshState.pending != nil && refreshState.pending.deadline.Equal(deadline) {
			refreshState.pending = nil
		}
		refreshState.mu.Unlock()
		return
	}
	log.Info("refresh_workspace: fired — pod rebuild armed via refresh-compute",
		zap.String("workspaceID", workspaceID),
		zap.String("reason", reason),
		zap.Time("firesAt", deadline))
}

// fireWorkspaceRefresh sends the one restart request: the pod's own
// WORKSPACE_ID and nothing else that could retarget it. Runs on a
// background context — the fire must land even though the tool call
// (and its context) has long returned.
func fireWorkspaceRefresh(saToken, apiURL, workspaceID, reason string) error {
	body, err := json.Marshal(map[string]string{
		"workspaceID": workspaceID,
		"reason":      reason,
	})
	if err != nil {
		return err
	}
	// Test binaries never reach a live platform (testguard).
	if err := testguard.CheckEndpoint(apiURL); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), refreshFireTimeout)
	defer cancel()
	//nolint:gosec // G704: apiURL is controller-set via LLMSAFESPACE_API_URL env, not user/tool-controllable (rename_workspace precedent)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost,
		apiURL+refreshFirePath, bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("build refresh request: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+saToken)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req) //nolint:gosec // controller-set origin (rename_workspace precedent)
	if err != nil {
		return fmt.Errorf("refresh request failed: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	switch resp.StatusCode {
	case http.StatusOK, http.StatusAccepted:
		var res struct {
			RestartGeneration int64 `json:"restartGeneration"`
		}
		out, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		if len(out) > 0 {
			_ = json.Unmarshal(out, &res)
		}
		log.Info("refresh_workspace: platform accepted the refresh",
			zap.Int("status", resp.StatusCode),
			zap.Int64("restartGeneration", res.RestartGeneration))
		return nil
	case http.StatusUnauthorized, http.StatusForbidden:
		return fmt.Errorf("the platform rejected this pod's identity (status %d) — secrets_resync may refresh a stale credential, otherwise retry later", resp.StatusCode)
	default:
		errBody, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return fmt.Errorf("platform returned status %d for workspace refresh: %s", resp.StatusCode, string(errBody))
	}
}
