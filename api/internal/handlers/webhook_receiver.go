// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package handlers

// Epic 64: Webhook receiver — public endpoint for inbound webhook deliveries.
//
// POST /api/v1/hooks/:webhookId
//
// The signature IS the credential — no JWT. Verifies HMAC-SHA256, deduplicates
// via webhook_deliveries, enforces IP allowlist + rate limit, then fires the
// trigger's target (run_workflow or run_script) atomically.

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"github.com/lenaxia/llmsafespaces/pkg/types"
	wf "github.com/lenaxia/llmsafespaces/pkg/workflows"
)

// webhookReceiverStore is the narrow store interface for the webhook receiver.
// The public hook URL carries the TRIGGER id (what trigger create/rotate
// advertise: /api/v1/hooks/<triggerID>) — the webhook row is resolved by
// trigger_id, never by its own random UUID.
type webhookReceiverStore interface {
	GetWebhookByTriggerID(ctx context.Context, triggerID string) (*wf.WebhookRow, error)
	GetTriggerByID(ctx context.Context, triggerID string) (*wf.TriggerRow, error)
	GetWorkflow(ctx context.Context, ownerType, ownerID, workflowID string) (*wf.WorkflowRow, error)
	RecordWebhookDelivery(ctx context.Context, webhookID, dedupKey string) error
	CreateWorkflowRunWithFire(ctx context.Context, fire *wf.TriggerFireRow, run *wf.WorkflowRunRow) error
	CreateTriggerFire(ctx context.Context, row *wf.TriggerFireRow) error
	// #1412 accounting, reused for validation_error fires (0059 D3).
	IncrementTriggerFailures(ctx context.Context, triggerID string) (int, error)
	DisableTrigger(ctx context.Context, triggerID string) error
}

// webhookDecryptor decrypts webhook HMAC secrets.
type webhookDecryptor interface {
	Decrypt(ctx context.Context, ciphertext []byte) ([]byte, error)
}

// RateChecker checks whether a request is allowed under the rate limit.
// Matches interfaces.RateLimiterService.Allow — injectable for testing.
type RateChecker interface {
	Allow(key string, rate float64, burst int) bool
}

// WebhookReceiverHandler handles inbound webhook deliveries at POST /api/v1/hooks/:webhookId.
type WebhookReceiverHandler struct {
	store           webhookReceiverStore
	decrypt         webhookDecryptor
	rateChecker     RateChecker
	webhookRateRate float64
	webhookBurst    int
	rateSettings    webhookRateSettings
	maxBody         int64
}

// NewWebhookReceiverHandler constructs the handler. maxBody is the max request body size in bytes.
func NewWebhookReceiverHandler(store webhookReceiverStore, decrypt webhookDecryptor, maxBody int64) *WebhookReceiverHandler {
	if maxBody <= 0 {
		maxBody = 1 << 20
	}
	return &WebhookReceiverHandler{store: store, decrypt: decrypt, maxBody: maxBody, webhookRateRate: 10, webhookBurst: 20}
}

// webhookRateSettings is the live instance-settings seam for the
// per-webhook bucket (*settings.InstanceService satisfies it).
type webhookRateSettings interface {
	GetInt(ctx context.Context, key string) (int, error)
}

const settingTriggersWebhookRate = "triggers.webhookRateLimitPerSec"

// SetRateChecker wires the rate limiter and the settings source for
// triggers.webhookRateLimitPerSec (read per delivery; burst = 2× rate).
// A nil rc skips rate limiting (tests); a nil or failing settings source
// keeps the constructor defaults (10/s, burst 20 — the schema default).
func (h *WebhookReceiverHandler) SetRateChecker(rc RateChecker, rateSettings webhookRateSettings) {
	h.rateChecker = rc
	h.rateSettings = rateSettings
}

// webhookRate resolves the per-webhook bucket for this delivery.
func (h *WebhookReceiverHandler) webhookRate(ctx context.Context) (float64, int) {
	if h.rateSettings != nil {
		if v, err := h.rateSettings.GetInt(ctx, settingTriggersWebhookRate); err == nil && v > 0 {
			return float64(v), 2 * v
		}
	}
	return h.webhookRateRate, h.webhookBurst
}

const (
	webhookTimestampSkew = 5 * time.Minute
	webhookRetryAfter    = "30"
)

// HandleWebhook is the public POST /api/v1/hooks/:webhookId endpoint.
func (h *WebhookReceiverHandler) HandleWebhook(c *gin.Context) {
	// Ledger item 6 (2026-12-12 sweep): the hook URL is POST-only. The
	// route registers for every method (router.Any) and this guard
	// answers non-POST with 405 Method Not Allowed — gin's default for
	// an unregistered method was a 404 "404 page not found", which told
	// a debugging sender nothing about the contract. Checked BEFORE any
	// store access: a method error never costs a database round-trip.
	if c.Request.Method != http.MethodPost {
		c.Header("Allow", http.MethodPost)
		c.JSON(http.StatusMethodNotAllowed, gin.H{
			"error": "method not allowed",
			"hint":  "POST a signed webhook delivery to this URL (X-Hub-Signature-256)",
		})
		return
	}

	webhookID := c.Param("webhookId")

	// The path param is the TRIGGER id (the URL every creator is handed).
	// Resolving by the webhook row's own UUID can never match it — the
	// row id is a fresh uuid.New() at create (triggers.go), never exposed.
	hook, err := h.store.GetWebhookByTriggerID(c.Request.Context(), webhookID)
	if err != nil {
		// A malformed id (trigger_id is a uuid column → 22P02) is an
		// unknown webhook, not a server fault: this PUBLIC endpoint
		// answered 500 "failed to fetch webhook" for garbage ids (#2597).
		if errors.Is(malformedIDAsNotFound(err), wf.ErrNotFound) {
			c.JSON(http.StatusNotFound, gin.H{"error": "webhook not found"})
			return
		}
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to fetch webhook"})
		return
	}

	// 0. Rate limit check (per-webhook token bucket).
	if h.rateChecker != nil {
		rate, burst := h.webhookRate(c.Request.Context())
		if !h.rateChecker.Allow("webhook:"+webhookID, rate, burst) {
			c.Header("Retry-After", webhookRetryAfter)
			c.JSON(http.StatusTooManyRequests, gin.H{"error": "rate_limited"})
			return
		}
	}

	// Resolve the trigger by ID (webhooks → triggers is 1:1; trigger_id is
	// an unguessable UUID, so no owner-scoping needed for the receiver).
	trigger, err := h.store.GetTriggerByID(c.Request.Context(), hook.TriggerID)
	if err != nil {
		// We need to find the trigger by ID without scope. The store's GetTrigger
		// is scoped. For webhooks, the trigger_id is authoritative (unguessable UUID).
		// We use a different approach: query directly.
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to fetch trigger"})
		return
	}

	// 1. IP allowlist check (early reject before HMAC).
	if len(hook.AllowedIPs) > 0 {
		clientIP := c.ClientIP()
		if !ipInAllowlist(clientIP, hook.AllowedIPs) {
			c.JSON(http.StatusForbidden, gin.H{"error": "ip_not_allowed"})
			return
		}
	}

	// 2. Read raw body (needed for HMAC — must be byte-exact).
	rawBody, err := io.ReadAll(io.LimitReader(c.Request.Body, h.maxBody))
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "failed to read body"})
		return
	}

	// 3. HMAC verification.
	signatureHeader := c.GetHeader("X-Hub-Signature-256")
	if signatureHeader == "" {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "missing_signature"})
		return
	}

	secret, err := h.decrypt.Decrypt(c.Request.Context(), hook.SecretCipher)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to decrypt webhook secret"})
		return
	}

	if !verifyHMAC(rawBody, secret, signatureHeader) {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "invalid_signature"})
		return
	}

	// 4. Timestamp skew check (if X-Hub-Signature-Timestamp present).
	if tsHeader := c.GetHeader("X-Hub-Signature-Timestamp"); tsHeader != "" {
		if !checkTimestampSkew(tsHeader) {
			c.JSON(http.StatusUnauthorized, gin.H{"error": "timestamp_skew_exceeded"})
			return
		}
	}

	// 5. Idempotency dedup.
	dedupKey := ""
	switch hook.IdempotencyMode {
	case types.WebhookIdempotencyHeader:
		dedupKey = extractDedupKey(c, hook)
	case types.WebhookIdempotencyHash:
		tsHeader := c.GetHeader("X-Hub-Signature-Timestamp")
		dedupKey = computeHashDedupKey(rawBody, tsHeader)
	}
	if dedupKey != "" {
		if err := h.store.RecordWebhookDelivery(c.Request.Context(), hook.ID, dedupKey); err != nil {
			if errors.Is(err, wf.ErrDedupConflict) {
				c.JSON(http.StatusOK, gin.H{"status": "duplicate"})
				return
			}
			c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to record delivery"})
			return
		}
	}

	// 6. Build the trigger envelope. A non-JSON body is NOT coerced: the
	// epic's {raw, content_type} fallback shape keeps the delivery
	// explainable in the fire audit and in inputFrom:"body" validation
	// failures (0059 D5).
	var bodyJSON any
	if len(rawBody) > 0 {
		if json.Unmarshal(rawBody, &bodyJSON) != nil {
			bodyJSON = map[string]any{"raw": string(rawBody), "content_type": c.ContentType()}
		}
	}

	headersMap := make(map[string]string)
	for k := range c.Request.Header {
		headersMap[k] = c.Request.Header.Get(k)
	}

	envelope := map[string]any{
		"source":      map[string]any{"type": "webhook", "id": webhookID},
		"received_at": time.Now().UTC().Format(time.RFC3339),
		"headers":     headersMap,
		"body":        bodyJSON,
	}
	envelopeJSON, _ := json.Marshal(envelope)

	// 6b. #1834: a DISABLED trigger absorbs the delivery without
	// executing. The cron claim already filters enabled=false, but this
	// receiver minted executing fires for disabled triggers — so
	// auto-disable (the consecutiveFailures circuit) was decorative on
	// the webhook route: during the 2026-10-21 outage an auto-disabled
	// trigger kept dispatching the wedged headless path on every signed
	// delivery. The skip is recorded (self-explaining audit) and the
	// sender still gets 202 — a non-2xx would make GitHub-style senders
	// retry-storm a trigger the platform just disarmed. Auth-first
	// ordering preserved: the check sits AFTER HMAC/skew/dedup, so no
	// unauthenticated oracle for trigger state.
	if !trigger.Enabled {
		skipNow := time.Now().UTC()
		// The skip row mirrors the trigger's target action_type so the
		// audit reads true for either shape (run_workflow vs routine).
		actionType := "routine"
		if trigger.WorkflowID != nil && *trigger.WorkflowID != "" {
			actionType = "run_workflow"
		}
		skipPayload, _ := json.Marshal(map[string]string{
			"reason": "trigger_disabled",
			"hint":   "auto-disabled after consecutive failures or disabled by the owner",
		})
		_ = h.store.CreateTriggerFire(c.Request.Context(), &wf.TriggerFireRow{
			ID: uuid.New().String(), TriggerID: trigger.ID, SourceType: "webhook",
			InputEnvelope: envelopeJSON, ActionType: actionType,
			ActionResult: skipPayload, Status: "skipped", FiredAt: skipNow, CompletedAt: &skipNow,
		})
		c.JSON(http.StatusAccepted, gin.H{"status": "skipped"})
		return
	}

	// 7. Fire the trigger target.
	fireID := uuid.New().String()
	now := time.Now().UTC()

	// Workflow mode: trigger has workflow_id set → create a workflow run.
	if trigger.WorkflowID != nil && *trigger.WorkflowID != "" {
		workflowID := *trigger.WorkflowID
		wfRow, err := h.store.GetWorkflow(c.Request.Context(), trigger.OwnerType, trigger.OwnerID, workflowID)
		if err != nil {
			// A genuine missing/deleted workflow is a permanent
			// sender-side condition (tsk-thematic-verdict-wiggles): a
			// descriptive 410 naming the target + the failed fire row the
			// audit needs — never the bare 500 that left trigger_fires
			// blind to the breakage. A NON-NotFound error is the
			// platform's problem, not the fire's (#1473 discipline): 500,
			// no audit row, no accounting — the same split the scheduler's
			// fireWorkflowTarget applies to this lookup.
			if errors.Is(err, wf.ErrNotFound) {
				h.rejectOrphanedWorkflowDelivery(c, trigger, workflowID, envelopeJSON, now)
				return
			}
			c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to resolve target workflow"})
			return
		}

		// Input mapping (0059): resolve the run's input per the trigger's
		// mapping — the SAME resolver the scheduler's cron path uses (D6)
		// — and, for opted-in triggers, validate it against the workflow's
		// inputSchema BEFORE any run is queued. A mismatch records a
		// validation_error fire with typed, location-only violations
		// (never instance values — the body is an external sender's
		// payload) and drives the #1412 accounting; the sender still gets
		// a 202 (delivery succeeded; a non-2xx would make GitHub-style
		// senders retry a permanently invalid payload into a storm).
		runInput, rerr := wf.ResolveTriggerInput(wf.TriggerInputSpec{InputFrom: trigger.InputFrom, Input: trigger.Input}, envelopeJSON)
		if rerr != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to resolve run input"})
			return
		}
		if wf.TriggerOptedIn(trigger.InputFrom, trigger.Input) {
			if verr := wf.ValidateRunInput(wfRow.InputSchema, runInput); verr != nil {
				fireStatus := types.TriggerFireValidationError
				actionResult := wf.SchemaMismatchPayload(trigger.InputFrom, verr)
				if errors.Is(verr, wf.ErrInvalidInputSchema) {
					fireStatus = types.TriggerFireFailed
					actionResult = json.RawMessage(`{"code":"invalid_input_schema"}`)
				}
				completed := now
				_ = h.store.CreateTriggerFire(c.Request.Context(), &wf.TriggerFireRow{
					ID: uuid.New().String(), TriggerID: trigger.ID, SourceType: "webhook",
					InputEnvelope: envelopeJSON, ActionType: "run_workflow",
					ActionResult: actionResult, Status: fireStatus, FiredAt: now, CompletedAt: &completed,
				})
				// The #1412 accounting shape, identical to the cron path
				// (engine.go fireWorkflowTarget) — the two fire paths share
				// the resolver and now the failure bookkeeping too.
				if n, _ := h.store.IncrementTriggerFailures(c.Request.Context(), trigger.ID); n >= trigger.AutoDisableAfter {
					_ = h.store.DisableTrigger(c.Request.Context(), trigger.ID)
				}
				c.JSON(http.StatusAccepted, gin.H{"status": "fired"})
				return
			}
		}

		fire := &wf.TriggerFireRow{
			ID: fireID, TriggerID: trigger.ID, SourceType: "webhook",
			InputEnvelope: envelopeJSON, ActionType: "run_workflow",
			Status: "fired", FiredAt: now,
		}

		workspaceID := ""
		if wfRow.TargetWorkspaceID != nil {
			workspaceID = *wfRow.TargetWorkspaceID
		}

		run := &wf.WorkflowRunRow{
			ID: uuid.New().String(), WorkflowID: workflowID,
			SpecSnapshot: wfRow.SpecJSON, Input: runInput,
			Status: "queued", TriggerID: &trigger.ID,
			WorkspaceID: workspaceID,
			CreatedAt:   now, UpdatedAt: now,
		}

		err = h.store.CreateWorkflowRunWithFire(c.Request.Context(), fire, run)
		if err != nil {
			if errors.Is(err, wf.ErrConcurrentRun) {
				_ = h.store.CreateTriggerFire(c.Request.Context(), &wf.TriggerFireRow{
					ID: uuid.New().String(), TriggerID: trigger.ID, SourceType: "webhook",
					InputEnvelope: envelopeJSON, ActionType: "run_workflow",
					ActionResult: json.RawMessage(`{"reason":"already_running"}`),
					Status:       "skipped", FiredAt: now, CompletedAt: &now,
				})
				c.Header("Retry-After", webhookRetryAfter)
				c.JSON(http.StatusConflict, gin.H{"error": "already_running"})
				return
			}
			c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to create workflow run"})
			return
		}

		c.JSON(http.StatusAccepted, gin.H{"status": "fired", "runId": run.ID})
		return
	}

	// Routine mode: trigger has no workflow_id → fire + record. The scheduler
	// picks it up on the next tick if cron, or for webhooks the routine executes
	// asynchronously via the scheduler's routine path. For webhook triggers,
	// we create the fire row and return immediately — the scheduler processes it.
	if trigger.WorkspaceID == nil || *trigger.WorkspaceID == "" {
		// The targetless split (tsk-thematic-verdict-wiggles): a row with
		// NO routine payload was never a routine trigger — it is a
		// workflow-mode trigger whose workflow was deleted. The FK
		// (triggers.workflow_id, migration 000020) is ON DELETE SET NULL,
		// so by delivery time workflow_id is already NULL and the loud
		// missing-workflow branch above is unreachable for this class:
		// the delete silently routed the delivery here, where the
		// pre-fix code answered with this branch's routine 500 — the
		// exact misclassification the 2026-12-12 live exercise caught —
		// and minted no fire row. The create/update boundary now refuses
		// prompt/agent/scriptPath on workflow targets (round 1), so a
		// payload-LESS targetless row is soundly the orphaned-workflow
		// class. A row that still CARRIES a payload is the ambiguous
		// class — a genuine routine trigger whose workspace went missing,
		// or a LEGACY pre-gate orphan whose dead prompt survives — and the
		// row itself cannot tell them apart; it takes the union exit
		// below (the engine's own #1440 discipline for this exact row).
		if !triggerCarriesRoutinePayload(trigger) {
			h.rejectOrphanedWorkflowDelivery(c, trigger, "", envelopeJSON, now)
			return
		}
		h.rejectTargetlessTriggerDelivery(c, trigger, envelopeJSON, now)
		return
	}

	routineFire := &wf.TriggerFireRow{
		ID: fireID, TriggerID: trigger.ID, SourceType: "webhook",
		InputEnvelope: envelopeJSON, ActionType: "routine",
		Status: "fired", FiredAt: now,
	}

	if err := h.store.CreateTriggerFire(c.Request.Context(), routineFire); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to create routine fire"})
		return
	}

	c.JSON(http.StatusAccepted, gin.H{"status": "fired", "fireId": fireID})
}

// --- helpers ---

// rejectOrphanedWorkflowDelivery answers a delivery whose trigger lost
// its workflow target (tsk-thematic-verdict-wiggles), minting the failed
// fire row the audit trail needs. Two shapes share this exit:
//
//   - the FK-nulled orphan (workflowID == ""): the workflow was deleted
//     and ON DELETE SET NULL cleared the reference — the id is
//     unrecoverable at delivery time (the run cascade already removed the
//     history), so the row and message name the missing target class;
//   - a dangling reference (workflowID != ""): the store cannot resolve
//     an id the trigger still carries (store lag/residue) — the exact
//     target is named.
//
// The answer is 410 Gone: the workflow existed and was deliberately
// deleted, a permanent condition the sender cannot fix by retrying (404
// would read never-existed and collide with the receiver's own
// hook-not-found). The trigger stays ARMED — the recorded decision: the
// deletion is a platform-state problem, not the trigger's health (the
// platform-problem-not-the-fire discipline, #1473), the failures stay
// visible in trigger_fires, and the 410 already tells the sender to stop,
// so the auto-disable circuit is never fed by this class. The fire row's
// action_type mirrors the trigger's shape at fire time (scheduler parity:
// "routine" for the targetless row — the #1440 cron guard's shape —
// "run_workflow" while the reference survives).
func (h *WebhookReceiverHandler) rejectOrphanedWorkflowDelivery(c *gin.Context, trigger *wf.TriggerRow, workflowID string, envelopeJSON json.RawMessage, now time.Time) {
	payload := map[string]string{
		"reason": "target_workflow_missing",
		"hint":   "the workflow this trigger targeted was deleted; delete or retarget the trigger",
	}
	msg := "target workflow no longer exists; delete or retarget the trigger"
	actionType := "routine"
	if workflowID != "" {
		payload["workflowId"] = workflowID
		payload["hint"] = "the workflow this trigger references no longer resolves; delete or retarget the trigger"
		msg = "target workflow " + workflowID + " no longer exists; delete or retarget the trigger"
		actionType = "run_workflow"
	}
	result, _ := json.Marshal(payload)
	completed := now
	_ = h.store.CreateTriggerFire(c.Request.Context(), &wf.TriggerFireRow{
		ID: uuid.New().String(), TriggerID: trigger.ID, SourceType: "webhook",
		InputEnvelope: envelopeJSON, ActionType: actionType,
		ActionResult: result, Status: "failed", FiredAt: now, CompletedAt: &completed,
	})
	c.JSON(http.StatusGone, gin.H{"error": msg})
}

// triggerCarriesRoutinePayload reports whether a targetless trigger row
// still carries routine-target fields. The create/update boundary refuses
// prompt/agent/scriptPath on workflow targets (round 1 of
// tsk-thematic-verdict-wiggles), so a row with NEITHER target and NO
// routine payload is soundly a workflow-mode trigger whose workflow was
// deleted — the FK cleared workflow_id while workspace_id was never set
// (create refuses workflowId+workspaceId together). A row that still
// carries a payload is the AMBIGUOUS targetless class: either a genuine
// routine trigger whose workspace went missing, or a LEGACY pre-gate
// workflow-mode trigger whose (never-executed) payload survives — the
// row cannot tell them apart, and the caller takes the union exit.
func triggerCarriesRoutinePayload(trigger *wf.TriggerRow) bool {
	return trigger.Prompt != "" || trigger.Agent != "" ||
		trigger.ScriptPath != "" || trigger.ScriptHandler != ""
}

// rejectTargetlessTriggerDelivery answers a delivery to a PAYLOAD-BEARING
// targetless trigger — the ambiguous class the row cannot self-classify:
// a genuine routine trigger whose workspace was deleted (its workspace_id
// FK is ON DELETE SET NULL too), or a legacy pre-gate workflow-mode
// trigger whose dead prompt survived the workflow deletion (round-1
// review finding orphan-dead-payload-misclassified). It mirrors the
// engine's own discipline for this exact row (#1440 / #1473 gap 1 —
// fireRoutineTarget and the drain twin mint the same reason and hint for
// targetless triggers): a failed fire row carrying the engine's typed
// reason and two-possibility hint, and 410 Gone — a target that no longer
// exists is a permanent sender-side condition no retry can fix. The
// trigger stays ARMED (the recorded decision, same rationale as the
// orphaned-workflow class: the deleted target is platform state, the 410
// already tells senders to stop, the failures stay visible in
// trigger_fires — no failure accounting feeds the auto-disable circuit
// on the webhook path).
func (h *WebhookReceiverHandler) rejectTargetlessTriggerDelivery(c *gin.Context, trigger *wf.TriggerRow, envelopeJSON json.RawMessage, now time.Time) {
	result, _ := json.Marshal(map[string]string{
		"reason": "trigger_has_no_target",
		"hint":   "workflow deleted (FK set null) or routine missing workspace_id",
	})
	completed := now
	_ = h.store.CreateTriggerFire(c.Request.Context(), &wf.TriggerFireRow{
		ID: uuid.New().String(), TriggerID: trigger.ID, SourceType: "webhook",
		InputEnvelope: envelopeJSON, ActionType: "routine",
		ActionResult: result, Status: "failed", FiredAt: now, CompletedAt: &completed,
	})
	c.JSON(http.StatusGone, gin.H{"error": "trigger has no target — the workflow it referenced was deleted or its workspace is gone; delete or retarget the trigger"})
}

func verifyHMAC(body, secret []byte, signatureHeader string) bool {
	const prefix = "sha256="
	if !strings.HasPrefix(signatureHeader, prefix) {
		return false
	}
	received, err := hex.DecodeString(signatureHeader[len(prefix):])
	if err != nil {
		return false
	}
	mac := hmac.New(sha256.New, secret)
	mac.Write(body)
	expected := mac.Sum(nil)
	return hmac.Equal(received, expected)
}

func checkTimestampSkew(tsStr string) bool {
	var ts int64
	if _, err := fmt.Sscanf(tsStr, "%d", &ts); err != nil {
		return false
	}
	delivered := time.Unix(ts, 0)
	now := time.Now().UTC()
	return now.Sub(delivered) <= webhookTimestampSkew && delivered.Sub(now) <= webhookTimestampSkew
}

func extractDedupKey(c *gin.Context, hook *wf.WebhookRow) string {
	if hook.IdempotencyMode == types.WebhookIdempotencyDisabled {
		return ""
	}
	if hook.IdempotencyMode == types.WebhookIdempotencyHeader {
		headerName := hook.IdempotencyHeader
		if headerName == "" {
			headerName = "X-Request-ID"
		}
		return c.GetHeader(headerName)
	}
	return ""
}

// computeHashDedupKey derives a dedup key from body + timestamp window.
// Same body within the same window = duplicate. The window is 5 minutes
// (matching the timestamp skew tolerance), so a retried delivery within
// 5 minutes is collapsed.
func computeHashDedupKey(body []byte, tsHeader string) string {
	ts := int64(0)
	if tsHeader != "" {
		_, _ = fmt.Sscanf(tsHeader, "%d", &ts)
	}
	window := ts
	if window == 0 {
		window = time.Now().Unix()
	}
	window = window - (window % int64(webhookTimestampSkew.Seconds()))
	hash := sha256.Sum256(append(body, []byte(fmt.Sprintf("%d", window))...))
	return hex.EncodeToString(hash[:])
}

func ipInAllowlist(ipStr string, allowed []string) bool {
	ip := net.ParseIP(ipStr)
	if ip == nil {
		return false
	}
	for _, cidr := range allowed {
		_, network, err := net.ParseCIDR(cidr)
		if err != nil {
			continue
		}
		if network.Contains(ip) {
			return true
		}
	}
	return false
}
