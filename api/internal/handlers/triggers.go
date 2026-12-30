// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package handlers

// Epic 64: Trigger CRUD handlers (user | org scope).
//
// One file covers both scopes because the logic differs only in
// (ownerType, ownerID) resolution. For webhook triggers, an accompanying
// webhooks row (with encrypted HMAC secret) is created in the same handler.
// Authz is enforced by the router's middleware chain.

import (
	"bytes"
	"context"
	"crypto/rand"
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
	"github.com/jackc/pgx/v5/pgconn"

	apiwf "github.com/lenaxia/llmsafespaces/api/internal/workflows"
	"github.com/lenaxia/llmsafespaces/pkg/interfaces"
	"github.com/lenaxia/llmsafespaces/pkg/secrets"
	"github.com/lenaxia/llmsafespaces/pkg/shortid"
	"github.com/lenaxia/llmsafespaces/pkg/types"
	wf "github.com/lenaxia/llmsafespaces/pkg/workflows"
)

// triggerStore is the narrow DB interface the trigger handler depends on.
type triggerStore interface {
	CreateTrigger(ctx context.Context, row *wf.TriggerRow) error
	ListTriggers(ctx context.Context, ownerType, ownerID string) ([]*wf.TriggerRow, error)
	GetTrigger(ctx context.Context, ownerType, ownerID, triggerID string) (*wf.TriggerRow, error)
	UpdateTrigger(ctx context.Context, ownerType, ownerID, triggerID string, upd *wf.TriggerUpdate) (*wf.TriggerRow, error)
	DeleteTrigger(ctx context.Context, ownerType, ownerID, triggerID string) error
	CountTriggersByOwner(ctx context.Context, ownerType, ownerID string) (int, error)
	CreateWebhook(ctx context.Context, row *wf.WebhookRow) error
	GetWebhookByTriggerID(ctx context.Context, triggerID string) (*wf.WebhookRow, error)
	UpdateWebhookSecret(ctx context.Context, triggerID string, secretCipher []byte, keyVersion int) error
	ListTriggerFires(ctx context.Context, triggerID string, limit, offset int) ([]*wf.TriggerFireRow, error)
	// GetWorkflow is the owner-scoped workflow lookup the input-mapping
	// rules (0059 V3/V4/V6) validate the target's inputSchema against —
	// the same store method pod automation's gateWorkflowTarget uses.
	GetWorkflow(ctx context.Context, ownerType, ownerID, workflowID string) (*wf.WorkflowRow, error)
}

// triggerEncryptor encrypts/decrypts webhook HMAC secrets using the server KEK.
type triggerEncryptor interface {
	Encrypt(ctx context.Context, plaintext []byte) ([]byte, error)
}

// errTriggerMemoryCaptureConstraint is the create- and update-path
// rejection for memoryMode 'last_result' without captureMode 'full' —
// the invariant guaranteeing every delivered routine result row stores
// the agentd envelope the memory read path expects (#1453, #1467).
// One constant: the two paths must never diverge.
const errTriggerMemoryCaptureConstraint = "memoryMode 'last_result' requires captureMode 'full'"

// creatingWorkspaceCtxKey carries the CREATING pod's workspace id
// through the pod-automation delegation, set by the seam before the
// create call (#1729 audit: a cross-workspace routine trigger's
// creation event records both the creating-session workspace and the
// routine's target workspace).
const creatingWorkspaceCtxKey = "creatingWorkspaceID"

// errTriggerTargetCreateOnly is the update-path rejection for the
// #1729 create-only routine-target key — ONE message shared by the
// automation seam and the REST update surface so the two cannot drift.
const errTriggerTargetCreateOnly = `targetWorkspaceId is create-only: routine retargeting stays scoped to this workspace — delete and recreate the trigger`

// errTriggerSourceImmutable is the update-path rejection for sourceType
// patches (ledger item 3, the 2026-12-12 sweep): UpdateTriggerRequest has
// no field for it, so the decoder silently DROPPED the patch and answered
// 200 with nothing applied — the exact silent-ignore class the ledger
// flags (an error absence). Mirrors errTriggerTargetCreateOnly's shape:
// name the field, say why it cannot move, give the remedy.
const errTriggerSourceImmutable = `sourceType is create-only: a trigger's fire source (cron/webhook) defines its identity — delete and recreate the trigger`

// hasImmutableSourceKey reports whether a trigger UPDATE body carries
// the immutable sourceType key in any spelling the seam folds (case
// variants + the snake alias) — the same raw-body probe shape
// hasCreateOnlyTargetKey uses, for the same reason: the decoder would
// otherwise swallow the key and the update would answer 200 unchanged.
func hasImmutableSourceKey(raw []byte) bool {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil || fields == nil {
		return false
	}
	for k := range fields {
		if strings.EqualFold(k, "sourceType") || k == "source_type" {
			return true
		}
	}
	return false
}

// hasCreateOnlyTargetKey reports whether a trigger UPDATE body carries
// the create-only targetWorkspaceId key in any spelling the seam folds
// (case variants + the snake alias). The REST update surface rejects
// what it cannot apply (r1 review finding: silently ignoring the key
// told the caller a retarget happened that did not — exactly the
// failure mode the automation seam rejects).
func hasCreateOnlyTargetKey(raw []byte) bool {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil || fields == nil {
		return false
	}
	for k := range fields {
		if strings.EqualFold(k, "targetWorkspaceId") || k == "target_workspace_id" {
			return true
		}
	}
	return false
}

// parseTriggerScriptPatch resolves the #1812 script key's
// presence-discrimination on the update DTO's RawMessage field:
// nil (absent key) keeps the stored script — (nil, false); the JSON
// literal null clears it — (zero script, true); a JSON object replaces
// it — (parsed script, true). A present-but-malformed value is an
// error naming the expected shape. An object carrying NEITHER
// recognized field (empty `{}`, or only misspelled keys — the decoder
// ignores unknown keys) is rejected rather than silently erasing the
// stored script (r2 review Finding 2): a patch that binds nothing must
// not answer 200.
func parseTriggerScriptPatch(raw json.RawMessage) (*wf.TriggerScript, bool, error) {
	if raw == nil {
		return nil, false, nil
	}
	if string(raw) == "null" {
		return &wf.TriggerScript{}, true, nil
	}
	var script wf.TriggerScript
	if err := json.Unmarshal(raw, &script); err != nil {
		return nil, true, fmt.Errorf("script must be an object {language: \"python\"|\"node\", handler: <inline source>} or null (clear) — got %s", string(raw))
	}
	if !script.Present() {
		return nil, true, fmt.Errorf(`script object carries neither "language" nor "handler" (unknown keys are ignored by the decoder — check for misspellings); use null to clear the script or provide both fields`)
	}
	return &script, true, nil
}

// TriggersHandler handles trigger CRUD for both user and org scopes.
type TriggersHandler struct {
	store        triggerStore
	quota        workflowQuotaChecker
	audit        workflowAuditLogger
	encrypt      triggerEncryptor
	wsExistencer workspaceExistencer
	// logger surfaces the underlying store error before every generic
	// 500 arm (deferred injection, nil-safe — the pod-bootstrap #407
	// precedent). The 2026-10-30 live-fire (trigger 7df2f7d4: delete
	// "failed to delete trigger" / update "failed to fetch trigger"
	// x5 over 8 minutes while list read the same row) left ZERO
	// diagnostic trace because these arms discarded the error.
	logger interfaces.LoggerInterface
	// wsPhraseResolver backs #1757's phrase form of targetWorkspaceId
	// (FindWorkspaceIDByPhrase; the database service). Nil = phrase
	// targeting not configured — a phrase-shaped target then 404s
	// through the ownership gate's not-found path.
	wsPhraseResolver workspacePhraseResolver
	// wsOwnership backs the #1729 targetWorkspaceId create contract
	// (creator-or-org-admin rights on the target workspace).
	wsOwnership workspaceOwnershipAuthorizer
}

// SetLogger installs the failure-path logger (pod-bootstrap #407
// precedent). Without it the generic 500 arms still respond correctly
// but the underlying store error is dropped — undiagnosable live-fire.
func (h *TriggersHandler) SetLogger(l interfaces.LoggerInterface) { h.logger = l }

// SetWorkspaceExistencer wires the target-workspace existence check for
// the parent-id contract (deferred injection; nil skips).
func (h *TriggersHandler) SetWorkspaceExistencer(w workspaceExistencer) { h.wsExistencer = w }

// workspaceOwnershipAuthorizer is #1729's cross-workspace routine-target
// gate. ResolveWorkspace answers a typed NotFound for ids that do not
// exist (the disclosure policy's 404 half); CheckOwnership answers
// Forbidden unless the user is the workspace creator or an org admin on
// it (the 403 half). Implemented by (*workspace.Service); deferred
// injection mirrors wsExistencer.
// workspacePhraseResolver resolves #1757 workspace phrases to UUIDs
// (satisfied by the database service).
type workspacePhraseResolver interface {
	FindWorkspaceIDByPhrase(ctx context.Context, phrase string) (string, error)
}

// SetWorkspacePhraseResolver wires #1757 phrase-form targetWorkspaceId
// acceptance (deferred injection, the wsOwnership pattern).
func (h *TriggersHandler) SetWorkspacePhraseResolver(r workspacePhraseResolver) {
	h.wsPhraseResolver = r
}

type workspaceOwnershipAuthorizer interface {
	ResolveWorkspace(ctx context.Context, workspaceID string) (*types.WorkspaceMetadata, error)
	CheckOwnership(ctx context.Context, userID string, meta *types.WorkspaceMetadata) error
}

// SetWorkspaceOwnershipAuthorizer wires the #1729 targetWorkspaceId
// gate (deferred injection; a targetWorkspaceId create without it fails
// closed with 500).
func (h *TriggersHandler) SetWorkspaceOwnershipAuthorizer(a workspaceOwnershipAuthorizer) {
	h.wsOwnership = a
}

// NewUserTriggersHandler constructs a handler for user-scope triggers.
func NewUserTriggersHandler(store triggerStore, quota workflowQuotaChecker, encrypt triggerEncryptor) *TriggersHandler {
	return &TriggersHandler{store: store, quota: quota, encrypt: encrypt}
}

// NewOrgTriggersHandler constructs a handler for org-scope triggers.
func NewOrgTriggersHandler(store triggerStore, quota workflowQuotaChecker, encrypt triggerEncryptor) *TriggersHandler {
	return &TriggersHandler{store: store, quota: quota, encrypt: encrypt}
}

// SetAudit wires the audit logger.
func (h *TriggersHandler) SetAudit(a workflowAuditLogger) { h.audit = a }

// --- Store-fault classification, retry, and logging (2026-10-30 live-fire) --
//
// Trigger 7df2f7d4 ("release-v0449-watch", cron */3 with an inline gate
// script) became "undeletable and undisablable" for 8 minutes during the
// v0.44.9 rollout window: DELETE → 500 "failed to delete trigger" (x3),
// PUT {enabled:false} → 500 "failed to fetch trigger" (x2), while LIST
// read the same row fine and both verbs succeeded again after the
// rollout settled. The store-layer fault was transient and
// connection-flavored (the scheduler's own fire cadence shows catch-up
// lag across the exact window); the CODE defects that turned a
// sub-minute blip into an 8-minute incident were (a) these arms
// discarded the underlying error — zero diagnostic trace — and (b) one
// transient fault was surfaced to the agent caller as a hard,
// unexplained 500 with no retry. The helpers below fix both on every
// trigger-surface fetch/update/delete arm.

// statusClientClosedRequest is the de-facto nginx status for a request
// whose client went away mid-flight. A canceled request context is a
// client event, not a server fault: mapping it to 500 (the pre-fix
// behavior) pollutes 5xx dashboards during routine pod churn.
const statusClientClosedRequest = 499

// transientStoreRetryDelay is the single bounded backoff between store
// attempts on a connection-class fault. One retry, ~200ms: enough to
// ride a recycled connection or a sub-second restart blip, cheap enough
// to add invisibly to every request that hits it.
const transientStoreRetryDelay = 200 * time.Millisecond

// isTransientStoreErr reports whether err is a connection-class store
// fault worth one immediate retry: the statement may never have reached
// (or completed on) the server. PG classes 08 (connection_exception),
// 53 (insufficient_resources, incl. 53300 too_many_connections), 57
// (operator_intervention — the 57P01/57P02 admin/crash-shutdown family
// a rolling deploy produces), 58 (system_error), plus any wrapped
// net-layer failure (connect resets, broken pipes). Deterministic SQL
// faults (unique violation, FK, syntax) are deliberately absent —
// retrying those only doubles the load. context.Canceled /
// DeadlineExceeded are absent: the client canceled or the deadline is
// gone, and re-running against the same dead context cannot succeed.
//
// Class 26 (26000 invalid_sql_statement_name) joins the retryable set
// for the 2026-10-30 22:00-22:40 v0.44.11 live-fire (trigger 5da42f34,
// "v04411-release-watch", created post-#1995): when the server-side
// prepared statement vanishes behind pgx's statement cache — a
// statement-pooler recycle or failover-side DEALLOCATE during a rollout
// — the next execution of the cached per-id statement fails ONCE with
// `prepared statement "stmtcache_…" does not exist`, and the immediate
// re-run re-prepares and succeeds (pinned on real PG in
// store_integration_test.go, TestTriggerStatementCacheRotation_Class26IsOneShot).
// It wears a deterministic-looking SQLSTATE, so #1995's classifier let
// it through un-retried: a per-(connection, statement) one-shot blip
// surfaced as the hard "failed to fetch trigger"/"failed to delete
// trigger" 500s while LIST — whose statement had already been
// revalidated on the connections it landed on — kept working. A retry
// is safe: for a genuinely invalid statement name it simply fails the
// same way 200ms later.
func isTransientStoreErr(err error) bool {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		// Structural safety (review r1): a PgError with a sub-2-byte
		// code (no server sends one, but nothing in the type forbids
		// it) must classify, not panic.
		if len(pgErr.Code) >= 2 {
			switch pgErr.Code[:2] {
			case "08", "26", "53", "57", "58":
				return true
			}
		}
		return false
	}
	var netErr net.Error
	return errors.As(err, &netErr)
}

// isTriggerNameCollision reports whether a trigger create/update store
// error is the Postgres unique violation on the trigger's owner-scoped
// name (triggers_owner_name_uniq UNIQUE (owner_type, owner_id, name),
// SQLSTATE 23505) — the collision class the workflow handler's create
// and update arms answer with their descriptive 409s (trigger parity:
// create since PR #2294, update since item 1b of
// tsk-fallow-pamphlet-pearls). The verdict is classified
// FROM the store error itself: the insert already carries it, so no
// pre-check read is added. pgx surfaces the constraint as a
// *pgconn.PgError; any wrapped or legacy shape exposing SQLState()
// classifies the same way (the imagefactory isUniqueViolation
// precedent, which tolerates both driver shapes). Sibling classifier:
// pkg/workflows/store.go's isUniqueViolation (the same 23505 read,
// store-internal for its typed run/dedup errors).
// tsk-mossy-toolbar-recants — the 2026-12-12 live exercise's
// opaque-500 finding (REPORT.md §Bugs 2 / ERROR-MESSAGES.md item 1).
func isTriggerNameCollision(err error) bool {
	var pgErr interface{ SQLState() string }
	if errors.As(err, &pgErr) {
		return pgErr.SQLState() == "23505"
	}
	return false
}

// clientClosedRequest classifies a store error as client-driven: the
// error is the request context's cancellation AND the context is
// actually done (a store wrapping ctx.Canceled for other reasons stays
// a server fault).
func clientClosedRequest(c *gin.Context, err error) bool {
	return errors.Is(err, context.Canceled) && c.Request != nil && c.Request.Context().Err() != nil
}

// logFault5xx surfaces the underlying error the generic 500 arms would
// otherwise swallow, with the identifying fields the live-fire triage
// needed (owner, trigger id, verb). Not only store faults: encrypt and
// workspace-resolution failures ride the same arms, so the message
// names the arm class, not the error class.
func (h *TriggersHandler) logFault5xx(err error, verb string, kv ...any) {
	if h.logger == nil {
		return
	}
	args := append([]any{"verb", verb}, kv...)
	args = append(args, "error_type", fmt.Sprintf("%T", err))
	h.logger.Error("triggers: fault behind a 5xx", err, args...)
}

// respondStoreFault writes the failure response for a non-NotFound
// fault on a 5xx arm and logs the underlying cause: 499 when the client
// went away mid-request (logged as an Info-level CLIENT event — a
// cancel is not a server fault, the review r1 mislabel fix), the arm's
// own 500 message otherwise (wire-compat with every existing caller).
func (h *TriggersHandler) respondStoreFault(c *gin.Context, err error, message, verb string, kv ...any) {
	if clientClosedRequest(c, err) {
		if h.logger != nil {
			args := append([]any{"verb", verb}, kv...)
			h.logger.Info("triggers: client canceled mid-request", args...)
		}
		c.JSON(statusClientClosedRequest, gin.H{"error": "request canceled by client"})
		return
	}
	h.logFault5xx(err, verb, kv...)
	c.JSON(http.StatusInternalServerError, gin.H{"error": message})
}

// retryTransientStoreCall re-runs fn once after transientStoreRetryDelay
// when the first attempt fails with a connection-class fault and the
// request is still live; retried reports whether that happened (so
// callers can layer semantics on top — see deleteTriggerRow). The wait
// itself yields to the request context, so a client leaving
// mid-backoff never waits out the delay.
func retryTransientStoreCall[T any](c *gin.Context, fn func() (T, error)) (v T, err error, retried bool) {
	v, err = fn()
	if err == nil || !isTransientStoreErr(err) {
		return v, err, false
	}
	if c.Request != nil && c.Request.Context().Err() != nil {
		return v, err, false
	}
	t := time.NewTimer(transientStoreRetryDelay)
	defer t.Stop()
	select {
	case <-t.C:
	case <-c.Done():
		return v, err, false
	}
	v, err = fn()
	return v, err, true
}

// fetchTrigger is the store.GetTrigger pre-fetch shared by update, get,
// listFires, and rotateWebhookSecret — one transient retry, so a single
// connection-class blip no longer 500s the verb (the 2026-10-30
// "failed to fetch trigger" arm).
func (h *TriggersHandler) fetchTrigger(c *gin.Context, ownerType, ownerID, triggerID string) (*wf.TriggerRow, error) {
	row, err, _ := retryTransientStoreCall(c, func() (*wf.TriggerRow, error) {
		return h.store.GetTrigger(c.Request.Context(), ownerType, ownerID, triggerID)
	})
	return row, malformedIDAsNotFound(err)
}

// malformedIDAsNotFound maps PostgreSQL 22P02 (invalid_text_representation)
// to wf.ErrNotFound. triggers.id / webhooks.trigger_id are uuid columns,
// so a malformed path id ("null", "abc") can never name a row — yet the
// statement fails with 22P02, a deterministic non-ErrNotFound store
// error every trigger verb answered as a 500 "failed to fetch trigger"
// (#2597: the nightly's #1452 row read a wrapped webhook-create
// response as "null", and /me/triggers/null/rotate-secret 500'd — a
// client error dressed as a server fault, polluting 5xx alerting and
// hiding the harness bug). A malformed id is answered exactly like an
// unknown one. Mapped at the error (not by pre-parsing the id) so the
// store stays the single authority on what an id is.
func malformedIDAsNotFound(err error) error {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "22P02" {
		return wf.ErrNotFound
	}
	return err
}

// fetchWorkflow is the store.GetWorkflow read behind the 0059 input-
// mapping validation — reachable from BOTH the create path and the
// UPDATE verb (every mapping-touching patch), so it gets the same one
// transient retry: a connection-class blip during a mapping patch is
// the same "UPDATE 500s" shape as the 2026-10-30 live-fire.
func (h *TriggersHandler) fetchWorkflow(c *gin.Context, ownerType, ownerID, workflowID string) (*wf.WorkflowRow, error) {
	row, err, _ := retryTransientStoreCall(c, func() (*wf.WorkflowRow, error) {
		return h.store.GetWorkflow(c.Request.Context(), ownerType, ownerID, workflowID)
	})
	return row, malformedIDAsNotFound(err)
}

// updateTriggerRow applies the store update with the same one-retry
// treatment. The UPDATE is a single atomic statement with
// preserve-on-absent patch semantics, so a retry after a
// connection-class fault re-applies the same patch — idempotent.
func (h *TriggersHandler) updateTriggerRow(c *gin.Context, ownerType, ownerID, triggerID string, upd *wf.TriggerUpdate) (*wf.TriggerRow, error) {
	row, err, _ := retryTransientStoreCall(c, func() (*wf.TriggerRow, error) {
		return h.store.UpdateTrigger(c.Request.Context(), ownerType, ownerID, triggerID, upd)
	})
	return row, malformedIDAsNotFound(err)
}

// deleteTriggerRow deletes with the same one-retry treatment and
// idempotent-complete semantics: when the first attempt dies with a
// connection-class fault and the retry finds the row gone, the delete
// either committed on the dead connection or another actor removed the
// row — either way the caller's goal state (row gone) holds, and
// answering 404 after a 500 is exactly the "undeletable" trap of the
// 2026-10-30 live-fire. Only a plain first-attempt miss stays
// ErrNotFound.
func (h *TriggersHandler) deleteTriggerRow(c *gin.Context, ownerType, ownerID, triggerID string) error {
	// The bool payload is a type-inference vehicle: DeleteTrigger
	// returns only error, and Go cannot infer T from func() error.
	_, err, retried := retryTransientStoreCall(c, func() (bool, error) {
		return true, h.store.DeleteTrigger(c.Request.Context(), ownerType, ownerID, triggerID)
	})
	err = malformedIDAsNotFound(err)
	if err != nil && retried && errors.Is(err, wf.ErrNotFound) {
		// The uncertain first attempt resolved as "already deleted".
		if h.logger != nil {
			h.logger.Warn("triggers: delete retry found the row gone — treating the transient first fault as a committed delete",
				"triggerId", triggerID, "ownerType", ownerType, "ownerId", ownerID)
		}
		return nil
	}
	return err
}

// --- User endpoints ---

func (h *TriggersHandler) UserList(c *gin.Context) {
	userID := c.GetString("userID")
	h.list(c, types.WorkflowOwnerUser, userID)
}

func (h *TriggersHandler) UserCreate(c *gin.Context) {
	userID := c.GetString("userID")
	if err := h.checkQuota(c, types.WorkflowOwnerUser, userID); err != nil {
		return
	}
	h.create(c, types.WorkflowOwnerUser, userID)
}

func (h *TriggersHandler) UserGet(c *gin.Context) {
	userID := c.GetString("userID")
	h.get(c, types.WorkflowOwnerUser, userID, c.Param("id"))
}

func (h *TriggersHandler) UserUpdate(c *gin.Context) {
	userID := c.GetString("userID")
	h.update(c, types.WorkflowOwnerUser, userID, c.Param("id"))
}

func (h *TriggersHandler) UserDelete(c *gin.Context) {
	userID := c.GetString("userID")
	h.del(c, types.WorkflowOwnerUser, userID, c.Param("id"))
}

// --- Org endpoints ---

func (h *TriggersHandler) OrgList(c *gin.Context) {
	orgID := c.Param("id")
	h.list(c, types.WorkflowOwnerOrg, orgID)
}

func (h *TriggersHandler) OrgCreate(c *gin.Context) {
	orgID := c.Param("id")
	if err := h.checkQuota(c, types.WorkflowOwnerOrg, orgID); err != nil {
		return
	}
	h.create(c, types.WorkflowOwnerOrg, orgID)
}

func (h *TriggersHandler) OrgGet(c *gin.Context) {
	orgID := c.Param("id")
	h.get(c, types.WorkflowOwnerOrg, orgID, c.Param("triggerId"))
}

func (h *TriggersHandler) OrgUpdate(c *gin.Context) {
	orgID := c.Param("id")
	h.update(c, types.WorkflowOwnerOrg, orgID, c.Param("triggerId"))
}

func (h *TriggersHandler) OrgDelete(c *gin.Context) {
	orgID := c.Param("id")
	h.del(c, types.WorkflowOwnerOrg, orgID, c.Param("triggerId"))
}

// --- shared CRUD ---

func (h *TriggersHandler) list(c *gin.Context, ownerType, ownerID string) {
	rows, err := h.store.ListTriggers(c.Request.Context(), ownerType, ownerID)
	if err != nil {
		h.respondStoreFault(c, err, "failed to list triggers", "list", "ownerType", ownerType, "ownerId", ownerID)
		return
	}
	out := make([]types.TriggerResponse, 0, len(rows))
	for _, r := range rows {
		out = append(out, triggerRowToResponse(r))
	}
	c.JSON(http.StatusOK, gin.H{"triggers": out})
}

func (h *TriggersHandler) create(c *gin.Context, ownerType, ownerID string) {
	var req types.CreateTriggerRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		// Ledger item 1: binding failures answer a platform message —
		// malformed JSON never leaks encoding/json internals or struct
		// paths to the API consumer.
		c.JSON(http.StatusBadRequest, bindingErrorResponse(err, &req))
		return
	}
	if !h.validateTriggerCreateFields(c, &req) {
		return
	}
	if !h.validateCreateRoutinePayloadRules(c, &req) {
		return
	}
	if req.Script != nil && !req.Script.Present() {
		c.JSON(http.StatusBadRequest, gin.H{"error": `script object carries neither "language" nor "handler" (unknown keys are ignored by the decoder — check for misspellings); omit script entirely for a prompt-only trigger or provide both fields`})
		return
	}
	if err := wf.ValidateTriggerScript(req.Script); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	scriptLang, scriptHandler := "", ""
	if req.Script != nil {
		scriptLang, scriptHandler = req.Script.Language, req.Script.Handler
	}

	memoryMode := req.MemoryMode
	if memoryMode == "" {
		memoryMode = types.MemoryNone
	}
	if !types.ValidMemoryMode(memoryMode) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid memoryMode"})
		return
	}

	captureMode := req.CaptureMode
	if captureMode == "" {
		captureMode = types.CaptureErrorsOnly
	}
	if !types.ValidCaptureMode(captureMode) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid captureMode"})
		return
	}

	preserveSession := req.PreserveSession
	if preserveSession == "" {
		preserveSession = types.PreserveNever
	}
	if !types.ValidPreserveSession(preserveSession) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid preserveSession"})
		return
	}

	if req.WorkflowID == "" && req.WorkspaceID == "" && req.TargetWorkspaceID == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "either workflowId or workspaceId is required"})
		return
	}
	if req.WorkflowID != "" && req.WorkspaceID != "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "cannot set both workflowId and workspaceId"})
		return
	}

	// #1729: targetWorkspaceId routes the routine into ANOTHER
	// workspace (that workspace's tool surface and pod identity),
	// authorized against the trigger OWNER's rights on the target —
	// creator or org admin, the CheckOwnership semantics. Nonexistent
	// targets answer 404 (the cross-workspace disclosure policy — no
	// existence signal beyond the not-found every caller already gets),
	// unauthorized ones 403. Mutually exclusive with both other target
	// keys; omitted keeps workspaceId semantics (the automation seam's
	// forced stamp) byte-identical.
	//
	// Ordering (r1 review ruling): the gate runs BEFORE payload
	// validation (cron expr, input mapping) on purpose — a 403/404 must
	// not depend on payload validity, and validation detail must not
	// reach a caller without target rights. Fail-fast, least-privilege.
	//
	// r1: CheckOwnership speaks USER ids. On the org route ownerID is
	// the ORG id — passing it made every org-scope targetWorkspaceId
	// create an unexplained 403 (the gate can never match an org id as
	// a user). The ACTING user is the right subject: the router has
	// already authenticated them, and on the org route verified their
	// admin rights on the trigger's OWNING org; the target-workspace
	// question is about THEIR creator/org-admin rights on the target.
	// The user route and the pod seam have actor == ownerID, so this
	// only changes the org route's answer.
	targetWorkspaceID := req.TargetWorkspaceID
	if req.TargetWorkspaceID != "" {
		// #1757: the phrase form (2 words + 1 digit) resolves to the
		// UUID first — the stored key stays the UUID (internal keys
		// unchanged); a phrase that resolves to nothing is the same
		// 404 every caller already gets.
		if shortid.IsWorkspacePhraseForm(req.TargetWorkspaceID) {
			if h.wsPhraseResolver == nil {
				c.JSON(http.StatusNotFound, gin.H{"error": "target workspace not found"})
				return
			}
			resolved, rerr := h.wsPhraseResolver.FindWorkspaceIDByPhrase(c.Request.Context(), req.TargetWorkspaceID)
			if rerr != nil {
				// Degraded lookup: an infra fault must never answer as a
				// confident miss (5xx-never-suggests, session-lane r2
				// precedent) — the availability 503, not a 404.
				c.JSON(http.StatusServiceUnavailable, gin.H{"error": "target workspace lookup temporarily unavailable"})
				return
			}
			if resolved == "" {
				c.JSON(http.StatusNotFound, gin.H{"error": "target workspace not found"})
				return
			}
			targetWorkspaceID = resolved
		}
		if req.WorkflowID != "" {
			c.JSON(http.StatusBadRequest, gin.H{"error": "cannot set both workflowId and targetWorkspaceId"})
			return
		}
		if req.WorkspaceID != "" {
			c.JSON(http.StatusBadRequest, gin.H{"error": "cannot set both workspaceId and targetWorkspaceId"})
			return
		}
		if h.wsOwnership == nil {
			// Fail closed: the capability exists only with the ownership
			// gate wired (deferred injection like wsExistencer — an
			// unwired handler must never fall back to existence-only).
			c.JSON(http.StatusInternalServerError, gin.H{"error": "cross-workspace targeting is not configured"})
			return
		}
		// r1: the gate must resolve the RESOLVED UUID, never the raw
		// input — resolving the phrase again here made every valid,
		// owned phrase-form target a 404 (the dead path the review
		// caught). The gate is the SHARED target predicate (authz
		// matrix finding, PR #2644): a foreign target answers the same
		// 404 a missing one does, UUID or phrase alike.
		if !h.authorizeTargetWorkspace(c, ownerType, ownerID, targetWorkspaceID) {
			return
		}
		// targetWorkspaceID stays the RESOLVED UUID — the stored key is
		// the UUID; the phrase never persists (r1: this line previously
		// clobbered the resolved UUID back to the raw input).
	}

	// Input mapping (0059): V1–V6 on the create view.
	inputFrom := wf.NormalizeTriggerInputFrom(req.InputFrom)
	if !h.validateTriggerInputMapping(c, ownerType, ownerID, req.SourceType, req.WorkflowID, inputFrom, req.Input) {
		return
	}

	effectiveMemoryMode := req.MemoryMode
	if effectiveMemoryMode == "" {
		effectiveMemoryMode = types.MemoryNone
	}
	effectiveCaptureMode := req.CaptureMode
	if effectiveCaptureMode == "" {
		effectiveCaptureMode = types.CaptureErrorsOnly
	}
	if effectiveMemoryMode == types.MemoryLastResult && effectiveCaptureMode != types.CaptureFull {
		c.JSON(http.StatusBadRequest, gin.H{"error": errTriggerMemoryCaptureConstraint})
		return
	}

	enabled := true
	if req.Enabled != nil {
		enabled = *req.Enabled
	}

	autoDisable := 10
	if req.AutoDisableAfter != nil {
		autoDisable = *req.AutoDisableAfter
	}

	memoryMaxRuns := 1
	if req.MemoryMaxRuns != nil {
		memoryMaxRuns = *req.MemoryMaxRuns
	}

	now := time.Now().UTC()
	triggerID := uuid.New().String()

	var wsID *string
	if targetWorkspaceID != "" {
		wsID = &targetWorkspaceID
	} else if req.WorkspaceID != "" {
		wsID = &req.WorkspaceID
	}
	var wfID *string
	if req.WorkflowID != "" {
		wfID = &req.WorkflowID
	}

	row := &wf.TriggerRow{
		ID: triggerID, OwnerType: ownerType, OwnerID: ownerID,
		Name: req.Name, Description: req.Description, Enabled: enabled,
		SourceType: req.SourceType, SourceConfig: req.SourceConfig,
		WorkspaceID: wsID, WorkflowID: wfID,
		InputFrom: inputFrom, Input: req.Input,
		Prompt: req.Prompt, Agent: req.Agent,
		ScriptPath: req.ScriptPath, ScriptArgs: req.ScriptArgs, ScriptEnv: req.ScriptEnv,
		ScriptLanguage: scriptLang, ScriptHandler: scriptHandler,
		MemoryMode: memoryMode, MemoryMaxRuns: memoryMaxRuns,
		CaptureMode: captureMode, PreserveSession: preserveSession,
		AutoDisableAfter: autoDisable,
		CreatedAt:        now, UpdatedAt: now,
	}

	if req.SourceType == types.TriggerSourceCron {
		// Validate the schedule up front and start at the first real
		// occurrence (#1411): initializing next_fire_at to "now" made
		// every newly created enabled trigger fire immediately, and
		// unparseable exprs fell into the engine's hourly retry loop.
		cronCfg, nextFire, err := wf.NextCronFireFromConfig(req.SourceConfig, now)
		if err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return
		}
		if msg := h.cronFloorViolation(c.Request.Context(), cronCfg, now); msg != "" {
			c.JSON(http.StatusBadRequest, gin.H{"error": msg})
			return
		}
		row.NextFireAt = &nextFire
	}

	// A user-supplied workflowId must resolve at create (the 35597973572
	// contract ruling): un-opted ghost wiring previously fell through to
	// the store insert and surfaced as an opaque 500 (FK shape). The
	// V-matrix pre-fetch above has already answered opted-in ghosts (400)
	// and ANY non-NotFound lookup fault (500) — the only error reachable
	// HERE is NotFound on the un-opted path, so this arm carries just the
	// contract 400 (a hypothetical non-NotFound error falls through to
	// the insert, where the FK answers identically to the pre-fix 500).
	// Ordered AFTER the cron validation so an invalid expr answers the
	// cron error; the FK stays the integrity anchor (ON DELETE SET NULL).
	if req.WorkflowID != "" {
		if _, err := h.store.GetWorkflow(c.Request.Context(), ownerType, ownerID, req.WorkflowID); errors.Is(malformedIDAsNotFound(err), wf.ErrNotFound) {
			c.JSON(http.StatusBadRequest, gin.H{"error": "target workflow not found"})
			return
		}
	}

	// The parent-id audit: a user-supplied workspaceId must EXIST (the
	// triggers.workspace_id FK answered nonexistent targets with the same
	// opaque-500 class) AND be one the owner may target — the shared
	// predicate the fire-time backstop also runs (authz matrix finding,
	// PR #2644: pre-fix this was existence-only and nothing refused a
	// foreign target at fire time either). Missing and foreign answer
	// the same 404. Legacy construction without the ownership seam falls
	// back to the existence check (the engine backstop still refuses).
	if req.WorkspaceID != "" && h.wsOwnership != nil {
		if !h.authorizeTargetWorkspace(c, ownerType, ownerID, req.WorkspaceID) {
			return
		}
	} else if req.WorkspaceID != "" && !h.targetWorkspaceExists(c, ownerType, ownerID, req.WorkspaceID) {
		return
	}

	if err := h.store.CreateTrigger(c.Request.Context(), row); err != nil {
		// Duplicate-name create answers the workflow handler's 409
		// vocabulary (tsk-mossy-toolbar-recants): the owner-scoped
		// unique constraint (triggers_owner_name_uniq) surfaces in the
		// store error's SQLSTATE 23505 — classified above, no pre-check
		// read. Pre-fix every create shape (cron/webhook ×
		// routine/workflow-target) fell through to the opaque
		// 500 "failed to create trigger".
		if isTriggerNameCollision(err) {
			c.JSON(http.StatusConflict, gin.H{"error": "a trigger with this name or slug already exists"})
			return
		}
		h.respondStoreFault(c, err, "failed to create trigger", "create", "triggerId", triggerID, "ownerType", ownerType, "ownerId", ownerID)
		return
	}

	if req.SourceType == types.TriggerSourceWebhook {
		if h.encrypt == nil {
			_ = h.store.DeleteTrigger(c.Request.Context(), ownerType, ownerID, triggerID)
			c.JSON(http.StatusInternalServerError, gin.H{"error": "encryption provider not configured"})
			return
		}
		secret := generateWebhookSecret()
		ciphertext, err := h.encrypt.Encrypt(c.Request.Context(), []byte(secret))
		if err != nil {
			_ = h.store.DeleteTrigger(c.Request.Context(), ownerType, ownerID, triggerID)
			h.respondStoreFault(c, err, "failed to encrypt webhook secret", "encrypt_webhook_secret", "triggerId", triggerID, "ownerType", ownerType, "ownerId", ownerID)
			return
		}
		keyVersion := 1
		if vp, ok := h.encrypt.(secrets.VersionedProvider); ok {
			keyVersion = vp.ActiveVersion()
		}

		idemMode := req.WebhookIdempotencyMode
		if idemMode == "" {
			idemMode = types.WebhookIdempotencyHeader
		}
		if !types.ValidWebhookIdempotencyMode(idemMode) {
			_ = h.store.DeleteTrigger(c.Request.Context(), ownerType, ownerID, triggerID)
			c.JSON(http.StatusBadRequest, gin.H{"error": "invalid idempotency mode"})
			return
		}

		hookRow := &wf.WebhookRow{
			ID: uuid.New().String(), TriggerID: triggerID,
			SecretCipher: ciphertext, KeyVersion: keyVersion,
			AllowedIPs:        req.WebhookAllowedIPs,
			IdempotencyMode:   idemMode,
			IdempotencyHeader: req.WebhookIdempotencyHeader,
			CreatedAt:         now,
		}
		if err := h.store.CreateWebhook(c.Request.Context(), hookRow); err != nil {
			_ = h.store.DeleteTrigger(c.Request.Context(), ownerType, ownerID, triggerID)
			h.respondStoreFault(c, err, "failed to create webhook config", "create_webhook", "triggerId", triggerID, "ownerType", ownerType, "ownerId", ownerID)
			return
		}
	}

	resp := triggerRowToResponse(row)
	h.logCreate(c, ownerType, ownerID, c.GetString("userID"), triggerID, req.Name, wsID)
	if req.SourceType == types.TriggerSourceWebhook {
		c.JSON(http.StatusCreated, gin.H{
			"trigger":    resp,
			"webhookUrl": fmt.Sprintf("/api/v1/hooks/%s", triggerID),
		})
		return
	}
	c.JSON(http.StatusCreated, resp)
}

func (h *TriggersHandler) get(c *gin.Context, ownerType, ownerID, triggerID string) {
	row, err := h.fetchTrigger(c, ownerType, ownerID, triggerID)
	if err != nil {
		if errors.Is(err, wf.ErrNotFound) {
			c.JSON(http.StatusNotFound, gin.H{"error": "trigger not found"})
			return
		}
		h.respondStoreFault(c, err, "failed to get trigger", "fetch", "triggerId", triggerID, "ownerType", ownerType, "ownerId", ownerID)
		return
	}
	c.JSON(http.StatusOK, triggerRowToResponse(row))
}

// validateUpdateScriptConflict enforces the #1812 routine-only rule on
// the POST-PATCH MERGED view: a patch that would leave a gate script on
// a workflow-targeted trigger 400s, in either direction (scripting onto
// a DAG target, or retargeting a scripted routine to a DAG). Extracted
// from update() — the function exceeded the repo's gocyclo ceiling.
func (h *TriggersHandler) validateUpdateScriptConflict(c *gin.Context, existing *wf.TriggerRow, scriptPatch *wf.TriggerScript, scriptKeyPresent bool, mergedWorkflowID string) bool {
	mergedHasScript := existing != nil && (existing.ScriptLanguage != "" || existing.ScriptHandler != "")
	if scriptKeyPresent {
		mergedHasScript = scriptPatch.Present()
	}
	if mergedHasScript && mergedWorkflowID != "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "script requires a routine target — a workflow-mode trigger's DAG carries its own script/condition nodes; clear script (null) or drop the workflowId patch"})
		return false
	}
	return true
}

// needsStoredRow reports whether the update path must fetch the stored
// row before patching: schedule recompute and the re-enable slot fix
// (sourceConfig/enabled), the targetless guard and target retargeting
// (touchesTarget), the #1467 memory-capture cross-constraint, the #1812
// script gate, and the round-1 routine-payload conflict gate
// (tsk-thematic-verdict-wiggles — a payload patch needs the merged view).
// Extracted from update() verbatim (the function exceeded the repo's
// gocyclo ceiling when the payload gate's fetch term joined the chain —
// the validateUpdateScriptConflict extraction precedent).
func needsStoredRow(req *types.UpdateTriggerRequest, touchesTarget, touchesMemoryCapture bool, scriptKeyPresent bool) bool {
	return req.SourceConfig != nil || req.Enabled != nil || touchesTarget ||
		touchesMemoryCapture || scriptKeyPresent ||
		req.Prompt != nil || req.Agent != nil || req.ScriptPath != nil
}

// validateUpdateRoutinePayloadConflict enforces the create-side
// routine-payload gate (tsk-thematic-verdict-wiggles round 1) on the
// POST-PATCH MERGED view: a patch that would leave prompt/agent/
// scriptPath on a workflow-targeted trigger 400s, in either direction —
// payload onto a DAG target, or retargeting a payload-bearing routine to
// a DAG. A patch that CLEARS the payload on a workflow target passes
// (the legacy orphan-with-payload repair path). The gate fires ONLY when
// the patch itself touches the payload or the workflow target: an
// unrelated patch on a legacy orphan-with-payload row never re-validates
// stored state (the #1442/#1467 discipline — the zombie population stays
// editable for mitigation: disable, rename). The
// validateUpdateScriptConflict analog, extracted for the same gocyclo
// reason.
func (h *TriggersHandler) validateUpdateRoutinePayloadConflict(c *gin.Context, existing *wf.TriggerRow, req *types.UpdateTriggerRequest, mergedWorkflowID string) bool {
	if mergedWorkflowID == "" {
		return true
	}
	if req.Prompt == nil && req.Agent == nil && req.ScriptPath == nil && req.WorkflowID == nil {
		// The patch touches neither the payload nor the target — stored
		// state is never re-validated by unrelated patches.
		return true
	}
	mergedPrompt, mergedAgent, mergedScriptPath := "", "", ""
	if existing != nil {
		mergedPrompt, mergedAgent, mergedScriptPath = existing.Prompt, existing.Agent, existing.ScriptPath
	}
	if req.Prompt != nil {
		mergedPrompt = *req.Prompt
	}
	if req.Agent != nil {
		mergedAgent = *req.Agent
	}
	if req.ScriptPath != nil {
		mergedScriptPath = *req.ScriptPath
	}
	if mergedPrompt == "" && mergedAgent == "" && mergedScriptPath == "" {
		return true
	}
	c.JSON(http.StatusBadRequest, gin.H{"error": "prompt/agent/scriptPath require a routine target — a workflow-mode trigger's DAG carries its own nodes and never runs the routine leg; clear them (empty string) or drop the workflowId patch"})
	return false
}

// validateUpdateTargets carries the #1442 targetless guard and the
// #1519/#1522 parent-id audit on the UPDATE view. Extracted verbatim
// from update() — the function exceeded the repo's gocyclo ceiling.
//
// #1442: the post-patch row must keep an execution target. The 0059
// V-matrix already rejected opted-in de-targeting patches (V1, the
// specific message); anything still targetless here is a plain
// de-targeting patch — the user-API route to a zombie tick, now a 400.
//
// #1519/#1522: a PATCHED target must resolve — nonexistent
// workflowId/workspaceId patches previously reached the FK as an
// opaque 500 ("failed to update trigger"). The workflowId half is
// answered by the #1519 merged-view check inside the caller's mapping
// block (every workflowId patch touches mapping, so that check always
// runs first and additionally surfaces stored ghosts on de-opt
// patches); this arm carries the workspaceId half via the existencer.
// STORED targets outside mapping-touching patches stay FK-anchored and
// untouched (a legacy row with a cross-owner workflowId remains
// patchable for mitigation — the #1440 loud-fire zombie tolerates
// enabled:false).
func (h *TriggersHandler) validateUpdateTargets(c *gin.Context, ownerType, ownerID string, req *types.UpdateTriggerRequest, targetlessAfterPatch bool) bool {
	if targetlessAfterPatch {
		c.JSON(http.StatusBadRequest, gin.H{"error": "update would leave the trigger without an execution target — set workflowId or workspaceId"})
		return false
	}
	if req.WorkspaceID != nil && *req.WorkspaceID != "" && h.wsOwnership != nil {
		// The shared target predicate (PR #2644 finding) — a PATCHED
		// workspaceId the owner may not target is refused with the
		// create path's 404, never stored.
		return h.authorizeTargetWorkspace(c, ownerType, ownerID, *req.WorkspaceID)
	}
	if req.WorkspaceID != nil && *req.WorkspaceID != "" {
		return h.targetWorkspaceExists(c, ownerType, ownerID, *req.WorkspaceID)
	}
	return true
}

// targetWorkspaceExists is the parent-id existence audit shared by
// create and update: true when the workspace exists (or no existencer
// is wired — legacy construction skips); otherwise it writes the
// response (400 "target workspace not found", or the logged 500 for a
// genuine store fault) and returns false. A malformed id (22P02) is an
// unknown workspace, never a server fault (#2673).
func (h *TriggersHandler) targetWorkspaceExists(c *gin.Context, ownerType, ownerID, workspaceID string) bool {
	if h.wsExistencer == nil {
		return true
	}
	exists, err := h.wsExistencer.WorkspaceExistsByID(c.Request.Context(), workspaceID)
	if errors.Is(malformedIDAsNotFound(err), wf.ErrNotFound) {
		exists, err = false, nil
	}
	if err != nil {
		h.respondStoreFault(c, err, "failed to check target workspace", "check_target_workspace", "ownerType", ownerType, "ownerId", ownerID)
		return false
	}
	if !exists {
		c.JSON(http.StatusBadRequest, gin.H{"error": "target workspace not found"})
		return false
	}
	return true
}

// authorizeTargetWorkspace is the write-time half of the shared
// workspace-target predicate (apiwf.AuthorizeWorkspaceTarget — the
// scheduler/reconciler run the same function before executing). The
// owner must be allowed to target the workspace; on the org route the
// ACTING user must additionally hold creator/org-admin rights on it
// (the #1729 r1 actor rule — the router already verified their rights
// on the owning org). A missing or foreign target answers ONE
// byte-identical 404 (existence hiding); an infrastructure fault is a
// 5xx, never a denial and never a write. Renders the refusal itself.
func (h *TriggersHandler) authorizeTargetWorkspace(c *gin.Context, ownerType, ownerID, workspaceID string) bool {
	if h.wsOwnership == nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "cross-workspace targeting is not configured"})
		return false
	}
	return renderTargetAuthz(c, h.wsOwnership, ownerType, ownerID, c.GetString("userID"), workspaceID,
		func(err error) {
			h.respondStoreFault(c, err, "failed to authorize target workspace", "authorize_target_workspace", "ownerType", ownerType, "ownerId", ownerID)
		})
}

// renderTargetAuthz runs the shared predicate for the owner (and, on
// org-owned automations, for the acting user) and renders the 404 /
// fault. Shared by the trigger and workflow handlers.
func renderTargetAuthz(c *gin.Context, chk apiwf.WorkspaceOwnershipChecker, ownerType, ownerID, actor, workspaceID string, onFault func(error)) bool {
	err := apiwf.AuthorizeWorkspaceTarget(c.Request.Context(), chk, ownerType, ownerID, workspaceID)
	if err == nil && ownerType == types.WorkflowOwnerOrg && actor != "" {
		err = apiwf.AuthorizeWorkspaceTarget(c.Request.Context(), chk, types.WorkflowOwnerUser, actor, workspaceID)
	}
	if err == nil {
		return true
	}
	// A malformed id (22P02 surfacing through ResolveWorkspace) is an
	// unknown workspace — the same 404, never a 5xx (#2673).
	if apiwf.IsTargetWorkspaceDenied(err) || errors.Is(malformedIDAsNotFound(err), wf.ErrNotFound) {
		c.JSON(http.StatusNotFound, gin.H{"error": "target workspace not found"})
		return false
	}
	onFault(err)
	return false
}

// validateUpdateMapping runs the 0059 V7 wiring/mapping rules for
// patches that touch the mapping surface. Extracted from update() —
// the function exceeded the repo's gocyclo ceiling.
func (h *TriggersHandler) validateUpdateMapping(c *gin.Context, ownerType, ownerID string, existing *wf.TriggerRow, req *types.UpdateTriggerRequest, mergedWorkflowID string) bool {
	mergedInputFrom := wf.NormalizeTriggerInputFrom(existing.InputFrom)
	if req.InputFrom != nil {
		mergedInputFrom = wf.NormalizeTriggerInputFrom(*req.InputFrom)
	}
	mergedInput := existing.Input
	if req.Input != nil {
		// Present key (including JSON null, which clears the static
		// document) replaces; absent key keeps — discriminated here so
		// the store keeps its plain CASE WHEN NULL THEN keep shape.
		mergedInput = req.Input
	}
	return h.validateTriggerInputMapping(c, ownerType, ownerID, existing.SourceType, mergedWorkflowID, mergedInputFrom, mergedInput)
}

// validateTriggerCreateFields is ledger item 1's field-validation arm,
// extracted from create() to stay under the gocyclo ceiling: the DTO
// carries no binding tags, so the required-field checks live here —
// every failure names the field in the platform voice ("trigger name
// is required"), never gin/validator internals. Writes the failure
// response itself; returns true when the request passes.
// validateCreateRoutinePayloadRules carries the two routine-payload gates
// on a workflow target, extracted from create() verbatim (the function
// exceeded the repo's gocyclo ceiling when the round-1 payload gate joined
// the #1812 script gate — same extraction precedent as
// validateUpdateScriptConflict).
//
// #1812: the inline gate script is routine-only — it gates and templates
// a PROMPT leg, and its handler needs the routine's workspace sandbox to
// run in. A workflow target has no prompt and carries its own gating
// nodes (script/condition) in the DAG.
//
// tsk-thematic-verdict-wiggles (round 1, review finding
// orphan-dead-payload-misclassified): the routine PAYLOAD fields are
// routine-only too, enforced at the boundary so the webhook receiver's
// orphan-vs-routine classification premise holds — a workflow-mode
// trigger never carries prompt/agent/scriptPath (the create/update API
// previously stored them unconditionally for workflow targets, and after
// the workflow_id FK (migration 000020) SET NULL'd the reference, such an
// orphan-with-payload row was indistinguishable from a genuine routine
// missing its workspace). Same rule shape as the script gate: name the
// fields, say why, give the remedy.
func (h *TriggersHandler) validateCreateRoutinePayloadRules(c *gin.Context, req *types.CreateTriggerRequest) bool {
	if req.Script.Present() && req.WorkflowID != "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "script requires a routine target — a workflow-mode trigger's DAG carries its own script/condition nodes; drop script or use workspaceId"})
		return false
	}
	if req.WorkflowID != "" && (req.Prompt != "" || req.Agent != "" || req.ScriptPath != "") {
		c.JSON(http.StatusBadRequest, gin.H{"error": "prompt/agent/scriptPath require a routine target — a workflow-mode trigger's DAG carries its own nodes and never runs the routine leg; drop them or use workspaceId"})
		return false
	}
	return true
}

func (h *TriggersHandler) validateTriggerCreateFields(c *gin.Context, req *types.CreateTriggerRequest) bool {
	if req.Name == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "trigger name is required"})
		return false
	}
	if len(req.SourceConfig) == 0 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "sourceConfig is required"})
		return false
	}
	if !types.ValidWorkflowName(req.Name) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid trigger name"})
		return false
	}
	if !types.ValidTriggerSourceType(req.SourceType) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid source type"})
		return false
	}
	return true
}

func (h *TriggersHandler) update(c *gin.Context, ownerType, ownerID, triggerID string) {
	// #1729 r1: peek the raw body for the create-only target key BEFORE
	// the bind consumes it — UpdateTriggerRequest has no field for it,
	// so the decoder would silently drop the patch and answer 200 with
	// nothing applied (the exact silent-ignore the seam rejects).
	raw, rerr := io.ReadAll(c.Request.Body)
	if rerr != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "failed to read request body"})
		return
	}
	c.Request.Body = io.NopCloser(bytes.NewReader(raw))
	c.Request.ContentLength = int64(len(raw))
	if hasCreateOnlyTargetKey(raw) {
		c.JSON(http.StatusBadRequest, gin.H{"error": errTriggerTargetCreateOnly})
		return
	}
	// Ledger item 3: reject sourceType patches instead of silently
	// ignoring them (the docs already call the field immutable — the API
	// now enforces the same contract targetWorkspaceId enforces).
	if hasImmutableSourceKey(raw) {
		c.JSON(http.StatusBadRequest, gin.H{"error": errTriggerSourceImmutable})
		return
	}
	var req types.UpdateTriggerRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		// Ledger item 1: same platform-voice rule on the update path —
		// no encoding/json internals, no struct paths.
		c.JSON(http.StatusBadRequest, bindingErrorResponse(err, &req))
		return
	}

	// #1812: the script patch key is presence-discriminated on its
	// RawMessage DTO field — absent (nil) keeps the stored script, the
	// JSON literal null clears it, an object replaces it.
	scriptPatch, scriptKeyPresent, serr := parseTriggerScriptPatch(req.Script)
	if serr != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": serr.Error()})
		return
	}
	if serr := wf.ValidateTriggerScript(scriptPatch); serr != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": serr.Error()})
		return
	}

	upd := &wf.TriggerUpdate{
		Name: req.Name, Description: req.Description, Enabled: req.Enabled,
		SourceConfig: req.SourceConfig,
		WorkspaceID:  req.WorkspaceID, WorkflowID: req.WorkflowID,
		InputFrom: req.InputFrom, Input: req.Input,
		Prompt: req.Prompt, Agent: req.Agent,
		ScriptPath: req.ScriptPath, ScriptArgs: req.ScriptArgs, ScriptEnv: req.ScriptEnv,
		Script:     scriptPatch,
		MemoryMode: req.MemoryMode, MemoryMaxRuns: req.MemoryMaxRuns,
		CaptureMode: req.CaptureMode, PreserveSession: req.PreserveSession,
		AutoDisableAfter: req.AutoDisableAfter,
	}

	if req.MemoryMode != nil && !types.ValidMemoryMode(*req.MemoryMode) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid memoryMode"})
		return
	}
	if req.CaptureMode != nil && !types.ValidCaptureMode(*req.CaptureMode) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid captureMode"})
		return
	}
	if req.PreserveSession != nil && !types.ValidPreserveSession(*req.PreserveSession) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid preserveSession"})
		return
	}
	if req.AutoDisableAfter != nil && *req.AutoDisableAfter < 1 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "auto_disable_after must be >= 1"})
		return
	}
	if (req.WorkflowID != nil && *req.WorkflowID != "") && (req.WorkspaceID != nil && *req.WorkspaceID != "") {
		c.JSON(http.StatusBadRequest, gin.H{"error": "cannot set both workflowId and workspaceId"})
		return
	}

	// Cron triggers: a changed schedule must take effect immediately, not
	// at the previously stored slot (#1410) — recompute next_fire_at from
	// the new config. Also recompute on re-enable when the stored slot is
	// already in the past, so a long-disabled trigger resumes on the next
	// future occurrence instead of emitting a backdated skip.
	//
	// The same stored row feeds the input-mapping re-validation below
	// (V7 needs the post-patch merged view).
	touchesMapping := req.WorkflowID != nil || req.InputFrom != nil || req.Input != nil
	touchesTarget := touchesMapping || req.WorkspaceID != nil
	// tsk-thematic-verdict-wiggles (round 1): a payload patch needs the
	// stored row for the merged-view conflict gate below (payload onto a
	// workflow target, in either direction).
	// #1467: the last_result ⇒ full cross-constraint below needs the
	// stored row whenever a patch could flip one side without the other.
	touchesMemoryCapture := req.MemoryMode != nil || req.CaptureMode != nil
	targetlessAfterPatch := false
	var existing *wf.TriggerRow
	now := time.Now().UTC()
	if needsStoredRow(&req, touchesTarget, touchesMemoryCapture, scriptKeyPresent) {
		var err error
		existing, err = h.fetchTrigger(c, ownerType, ownerID, triggerID)
		if err != nil {
			if errors.Is(err, wf.ErrNotFound) {
				c.JSON(http.StatusNotFound, gin.H{"error": "trigger not found"})
				return
			}
			h.respondStoreFault(c, err, "failed to fetch trigger", "fetch", "triggerId", triggerID, "ownerType", ownerType, "ownerId", ownerID)
			return
		}
		if req.WorkflowID != nil || req.WorkspaceID != nil {
			// Evaluated after the V-matrix below — a targetless post-patch
			// view that survives V1 (the opted-in case) is a plain
			// de-targeting patch and gets the generic #1442 rejection.
			workflowSet := (req.WorkflowID != nil && *req.WorkflowID != "") || (req.WorkflowID == nil && existing.WorkflowID != nil)
			workspaceSet := (req.WorkspaceID != nil && *req.WorkspaceID != "") || (req.WorkspaceID == nil && existing.WorkspaceID != nil)
			targetlessAfterPatch = !workflowSet && !workspaceSet
		}
		if existing.SourceType == types.TriggerSourceCron {
			cfg := existing.SourceConfig
			if req.SourceConfig != nil {
				cfg = req.SourceConfig
			}
			cronCfg, next, verr := wf.NextCronFireFromConfig(cfg, now)
			switch {
			case req.SourceConfig != nil:
				// An explicitly supplied config must validate — and clear
				// the triggers.cronMinIntervalSec floor. An update that
				// leaves the config alone is not re-checked.
				if verr != nil {
					c.JSON(http.StatusBadRequest, gin.H{"error": verr.Error()})
					return
				}
				if msg := h.cronFloorViolation(c.Request.Context(), cronCfg, now); msg != "" {
					c.JSON(http.StatusBadRequest, gin.H{"error": msg})
					return
				}
				upd.NextFireAt = &next
			case verr == nil && req.Enabled != nil && *req.Enabled && !existing.Enabled &&
				(existing.NextFireAt == nil || existing.NextFireAt.Before(now)):
				// Re-enable (disabled→enabled) with a stale slot; legacy
				// unparseable configs (verr != nil) keep the engine's
				// fallback behavior. The !existing.Enabled guard matters:
				// a no-op enabled:true on an ALREADY-enabled trigger must
				// never touch the slot — an imminent-but-unclaimed fire
				// (the ≤tick-window race) would otherwise be pushed to the
				// next occurrence.
				upd.NextFireAt = &next
			}
		}
	}

	// #1467: create enforces memoryMode 'last_result' ⇒ captureMode
	// 'full' (triggers.go create arm — the invariant guaranteeing every
	// delivered routine result row stores the agentd envelope the memory
	// read path expects, per #1453). The update path enforces the same
	// constraint on the POST-PATCH MERGED view: a patch may flip one
	// side while leaving the other stored. Rows whose stored state is
	// untouched keep whatever they had — legacy-invalid rows stay
	// editable so a repair patch can reach the store.
	if touchesMemoryCapture {
		mergedMemoryMode := existing.MemoryMode
		if req.MemoryMode != nil {
			mergedMemoryMode = *req.MemoryMode
		}
		mergedCaptureMode := existing.CaptureMode
		if req.CaptureMode != nil {
			mergedCaptureMode = *req.CaptureMode
		}
		if mergedMemoryMode == types.MemoryLastResult && mergedCaptureMode != types.CaptureFull {
			c.JSON(http.StatusBadRequest, gin.H{"error": errTriggerMemoryCaptureConstraint})
			return
		}
	}

	// The post-patch MERGED workflow target — feeds the V7 mapping rules
	// below. existing is nil only for patches touching none of
	// sourceConfig/enabled/target/memory-capture (then the merge is
	// empty). The parent-id existence checks further down read the
	// PATCHED req values directly, not this merge.
	mergedWorkflowID := ""
	if existing != nil {
		if existing.WorkflowID != nil {
			mergedWorkflowID = *existing.WorkflowID
		}
		if req.WorkflowID != nil {
			mergedWorkflowID = *req.WorkflowID
		}
	}

	// #1812: the inline gate script is routine-only (create-arm rule,
	// enforced on the POST-PATCH MERGED view) — a patch that would leave
	// a script on a workflow-targeted trigger 400s, in either direction:
	// scripting onto a DAG target, or retargeting a scripted routine to
	// a DAG.
	if !h.validateUpdateScriptConflict(c, existing, scriptPatch, scriptKeyPresent, mergedWorkflowID) {
		return
	}
	// tsk-thematic-verdict-wiggles (round 1, review finding
	// orphan-dead-payload-misclassified): the create-side routine-payload
	// gate, enforced on the POST-PATCH MERGED view — a patch that would
	// leave prompt/agent/scriptPath on a workflow-targeted trigger 400s,
	// in either direction (payload onto a DAG target, or retargeting a
	// payload-bearing routine to a DAG). A payload CLEARING patch on a
	// workflow target is the legacy repair path and passes; an UNRELATED
	// patch (enable flip, rename) on a legacy orphan-with-payload row
	// never re-validates stored state — the #1442/#1467 discipline (the
	// zombie population stays editable for mitigation).
	if !h.validateUpdateRoutinePayloadConflict(c, existing, &req, mergedWorkflowID) {
		return
	}

	// Input mapping (0059 V7): only patches that touch workflowId, input,
	// or inputFrom re-run the wiring/mapping rules — against the POST-PATCH
	// merged view. Patches that remove an opt-in (input → null, inputFrom →
	// envelope) re-expose the wiring and re-trip V6; a rename, enable flip,
	// or schedule change re-runs nothing.
	if touchesMapping {
		if !h.validateUpdateMapping(c, ownerType, ownerID, existing, &req, mergedWorkflowID) {
			return
		}
		// #1519: workflow-existence check on the POST-PATCH MERGED view —
		// create's contract (triggers.go create arm), mirrored. The
		// V-matrix's un-opted NotFound arm deliberately skips (V6's ghost
		// tolerance); this check closes the hole: a retarget to a
		// nonexistent workflow or a stored ghost (legacy cross-owner /
		// pre-#1517 wiring) surfaced by ANY mapping-touching patch answers
		// the named 400 here, never the store FK's opaque 500 or a silent
		// persist that fires trigger_has_no_target at drain. As on the
		// create arm, the V-matrix pre-fetch has already answered
		// non-NotFound lookup faults (500) — the only error reachable
		// HERE is NotFound, so this arm carries just the contract 400 (a
		// hypothetical non-NotFound error falls through to the update,
		// where the FK answers identically to the pre-fix 500).
		if mergedWorkflowID != "" {
			if _, err := h.store.GetWorkflow(c.Request.Context(), ownerType, ownerID, mergedWorkflowID); errors.Is(malformedIDAsNotFound(err), wf.ErrNotFound) {
				c.JSON(http.StatusBadRequest, gin.H{"error": "target workflow not found"})
				return
			}
		}
	}

	if !h.validateUpdateTargets(c, ownerType, ownerID, &req, targetlessAfterPatch) {
		return
	}

	row, err := h.updateTriggerRow(c, ownerType, ownerID, triggerID, upd)
	if err != nil {
		if errors.Is(err, wf.ErrNotFound) {
			c.JSON(http.StatusNotFound, gin.H{"error": "trigger not found"})
			return
		}
		// Item 1b (tsk-fallow-pamphlet-pearls, scope addition from the
		// dup-create-409 predecessor, /exchange/handoff-dup-create-409.md):
		// a rename onto an owner-scoped name another trigger holds answers
		// the same 409 vocabulary the create path (and the workflow
		// handler's update arm, workflows.go) already answer — the
		// SQLSTATE-23505 violation surfaces through updateTriggerRow's
		// transient-retry wrapper verbatim (the retry never fires on a
		// constraint violation). Pre-fix this arm fell through to the
		// opaque 500 "failed to update trigger".
		if isTriggerNameCollision(err) {
			c.JSON(http.StatusConflict, gin.H{"error": "a trigger with this name or slug already exists"})
			return
		}
		h.respondStoreFault(c, err, "failed to update trigger", "update", "triggerId", triggerID, "ownerType", ownerType, "ownerId", ownerID)
		return
	}
	c.JSON(http.StatusOK, triggerRowToResponse(row))
}

func (h *TriggersHandler) del(c *gin.Context, ownerType, ownerID, triggerID string) {
	if err := h.deleteTriggerRow(c, ownerType, ownerID, triggerID); err != nil {
		if errors.Is(err, wf.ErrNotFound) {
			c.JSON(http.StatusNotFound, gin.H{"error": "trigger not found"})
			return
		}
		h.respondStoreFault(c, err, "failed to delete trigger", "delete", "triggerId", triggerID, "ownerType", ownerType, "ownerId", ownerID)
		return
	}
	c.JSON(http.StatusOK, gin.H{"deleted": true})
}

// --- Input mapping validation (design 0059 §3.3, rules V1–V7) ---

// validateTriggerInputMapping enforces the input-mapping rules on ONE
// (sourceType, workflowID, inputFrom, input) view: the create request
// directly, or the post-patch merged view on update (V7). It runs inside
// create/update and therefore also covers the pod-automation delegation,
// which forwards through these handlers. Writes the failure response
// itself; returns true when the view passes.
//
//	V1  input mapping (static input, or inputFrom beyond the envelope
//	    default) requires a workflow target — routine triggers keep the
//	    envelope-fed {{.input}} prompt contract. Body-mode wiring never
//	    reaches V1: V2 answers it first with the combined
//	    webhook+workflow-target message (ledger item 2).
//	V2  inputFrom "body" requires a webhook trigger wired to a workflow
//	    (cron envelopes carry no body key; a routine prompt consumes the
//	    envelope, not a body document).
//	V3  an opted-in wiring must be able to reach its schema — a missing
//	    target workflow cannot be validated (distinct from #1412's
//	    fire-time ghost — still loud only for legacy rows never
//	    re-touched after this check; every create and every
//	    mapping-touching update now 400s at the #1519 existence check
//	    before the store write).
//	V4  inputFrom "mapped": the static document must satisfy the
//	    workflow's inputSchema (absent schema accepts everything).
//	V5  envelope/body + static input: the static document must be a JSON
//	    object (it overlays an object base).
//	V6  un-opted NEW wiring against a schema whose top-level `required`
//	    names properties beyond the source's envelope key set is rejected
//	    with the three remedies — the narrowed O1 guard (D4). Legacy
//	    triggers are never re-scanned; a missing workflow skips the guard
//	    (nothing to require). Cross-owner references no longer reach any
//	    arm: both #1519 checks (create and update) are owner-scoped
//	    against the same view and 400 them before the store write; only
//	    pre-check legacy rows ever persisted a ghost, and the engine
//	    remains loud for those at fire time.
func (h *TriggersHandler) validateTriggerInputMapping(c *gin.Context, ownerType, ownerID, sourceType, workflowID, inputFrom string, input json.RawMessage) bool {
	if !types.ValidTriggerInputFrom(inputFrom) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid inputFrom (want envelope, body, or mapped)"})
		return false
	}
	staticPresent := wf.StaticInputPresent(input)
	if staticPresent && len(input) > types.MaxTriggerStaticInputBytes {
		c.JSON(http.StatusBadRequest, gin.H{"error": fmt.Sprintf("input exceeds the %d-byte static-input cap", types.MaxTriggerStaticInputBytes)})
		return false
	}
	// V5: the overlay merges into an object base, so it must be one.
	if staticPresent && inputFrom != types.TriggerInputFromMapped && !isJSONDocumentObject(input) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "static input must be a JSON object in envelope/body modes"})
		return false
	}
	optedIn := staticPresent || inputFrom != types.TriggerInputFromEnvelope

	// V2 (ledger item 2, ordered BEFORE V1): body mode is webhook-only
	// AND workflow-target-only — one message naming both requirements,
	// so a cron+body or webhook-routine+body create no longer answers
	// V1's generic "input mapping requires a workflow target" (which
	// never says what is actually wrong with body mode).
	if inputFrom == types.TriggerInputFromBody && (sourceType != types.TriggerSourceWebhook || workflowID == "") {
		c.JSON(http.StatusBadRequest, gin.H{"error": `inputFrom "body" requires a webhook trigger with a workflow target (workflowId); it is not valid for cron sources or routine targets`})
		return false
	}
	// V1.
	if optedIn && workflowID == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "input mapping requires a workflow target"})
		return false
	}
	if workflowID == "" {
		return true // routine target — no schema to check against
	}

	// V3/V6: owner-scoped fetch, exactly as pod automation's
	// gateWorkflowTarget does. Opted-in wiring must reach its schema;
	// un-opted wiring only consults it for the V6 guard, so a missing
	// (ghost) workflow skips the guard. fetchWorkflow carries the same
	// one-transient-retry as the trigger fetch (this arm is reachable
	// from the UPDATE verb via every mapping-touching patch).
	wfRow, err := h.fetchWorkflow(c, ownerType, ownerID, workflowID)
	if err != nil {
		if optedIn {
			if errors.Is(err, wf.ErrNotFound) {
				c.JSON(http.StatusBadRequest, gin.H{"error": "target workflow not found"})
				return false
			}
			h.respondStoreFault(c, err, "failed to fetch workflow", "fetch_workflow", "workflowId", workflowID, "ownerType", ownerType, "ownerId", ownerID)
			return false
		}
		if errors.Is(err, wf.ErrNotFound) {
			// V3/V6 guard skipped for un-opted wiring. Both callers now
			// close the hole with their own #1519 existence check on the
			// same merged view (the create arm at the pre-insert check,
			// the update arm inside the touchesMapping block) — a ghost
			// target 400s there before the store write.
			return true
		}
		h.respondStoreFault(c, err, "failed to fetch workflow", "fetch_workflow", "workflowId", workflowID, "ownerType", ownerType, "ownerId", ownerID)
		return false
	}

	// V4: the static document IS the run input in mapped mode — it must
	// satisfy the schema now (fire-time validation is the steady-state
	// backstop for later drift).
	if inputFrom == types.TriggerInputFromMapped {
		validateDoc := input
		if !staticPresent {
			validateDoc = nil
		}
		if verr := wf.ValidateRunInput(wfRow.InputSchema, validateDoc); verr != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": fmt.Sprintf("input does not satisfy the workflow's inputSchema: %v", verr)})
			return false
		}
		return true
	}

	// V6: new un-opted wiring whose schema requires properties the
	// envelope never provides is the #1425 mis-wiring — make it loud at
	// create with the three remedies (D4).
	if !optedIn {
		if missing := wf.RequiredNonEnvelopeProperties(wfRow.InputSchema, sourceType); len(missing) > 0 {
			c.JSON(http.StatusBadRequest, gin.H{"error": fmt.Sprintf(
				"workflow inputSchema requires %s, which the %s envelope never provides: set \"input\", use inputFrom \"body\" (webhook), or relax the workflow's inputSchema",
				strings.Join(missing, ", "), sourceType)})
			return false
		}
	}
	return true
}

// isJSONDocumentObject reports whether raw is a JSON object.
func isJSONDocumentObject(raw json.RawMessage) bool {
	var head map[string]json.RawMessage
	return json.Unmarshal(raw, &head) == nil
}

// --- cron floor (settings audit S6, F12) ---

const (
	settingTriggersCronMinInterval = "triggers.cronMinIntervalSec"
	// defaultCronMinIntervalSec is the schema default, applied when the
	// setting cannot be read (a settings fault neither opens the floor
	// nor fails the write).
	defaultCronMinIntervalSec = 60
)

// cronFloorViolation returns a 400 message when the validated schedule
// fires more often than triggers.cronMinIntervalSec, else "".
func (h *TriggersHandler) cronFloorViolation(ctx context.Context, cfg *types.CronSourceConfig, now time.Time) string {
	floorSec := defaultCronMinIntervalSec
	if h.quota != nil {
		if v, err := h.quota.GetInt(ctx, settingTriggersCronMinInterval); err == nil && v > 0 {
			floorSec = v
		}
	}
	gap, err := wf.MinCronGap(cfg, now)
	if err != nil || gap == 0 {
		return ""
	}
	floor := time.Duration(floorSec) * time.Second
	if gap < floor {
		return fmt.Sprintf("cron schedule %q fires every %s at its most frequent; the minimum interval is %s (instance setting triggers.cronMinIntervalSec)", cfg.Expr, gap, floor)
	}
	return ""
}

// --- quota ---

func (h *TriggersHandler) checkQuota(c *gin.Context, ownerType, ownerID string) error {
	if h.quota == nil {
		return nil
	}
	settingKey := "triggers.maxPerUser"
	if ownerType == types.WorkflowOwnerOrg {
		settingKey = "triggers.maxPerOrg"
	}
	maxCount, err := h.quota.GetInt(c.Request.Context(), settingKey)
	if err != nil {
		h.respondStoreFault(c, err, "failed to check trigger quota", "quota_setting", "ownerType", ownerType, "ownerId", ownerID)
		return err
	}
	if maxCount == 0 {
		return nil
	}
	count, err := h.store.CountTriggersByOwner(c.Request.Context(), ownerType, ownerID)
	if err != nil {
		h.respondStoreFault(c, err, "failed to count triggers", "count_triggers", "ownerType", ownerType, "ownerId", ownerID)
		return err
	}
	if count >= maxCount {
		c.JSON(http.StatusConflict, gin.H{"error": fmt.Sprintf("trigger limit reached (%d/%d)", count, maxCount)})
		return fmt.Errorf("quota exceeded")
	}
	return nil
}

// --- audit ---

func (h *TriggersHandler) logCreate(c *gin.Context, ownerType, ownerID, actorID, triggerID, name string, workspaceID *string) {
	if h.audit == nil {
		return
	}
	meta := map[string]any{"name": name, "ownerType": ownerType}
	// #1729: creation events record BOTH ends of a routine trigger's
	// targeting — the workspace the routine RUNS IN, and (when created
	// through the automation surface) the creating pod's workspace the
	// seam stamps into the gin context.
	if workspaceID != nil {
		meta["targetWorkspaceId"] = *workspaceID
	}
	if creating := c.GetString(creatingWorkspaceCtxKey); creating != "" {
		meta["creatingWorkspaceId"] = creating
	}
	if ownerType == types.WorkflowOwnerOrg {
		_ = h.audit.LogOrgEvent(c.Request.Context(), ownerID, actorID, "trigger.create", triggerID, meta)
	} else {
		_ = h.audit.LogAuditEvent(c.Request.Context(), "triggers", actorID, "trigger.create", triggerID, nil, meta)
	}
}

// logRotateWebhookSecret records a webhook-secret rotation (never the
// secret itself) — the credential-issuance audit counterpart of
// logCreate.
func (h *TriggersHandler) logRotateWebhookSecret(c *gin.Context, ownerType, ownerID, actorID, triggerID string) {
	if h.audit == nil {
		return
	}
	meta := map[string]any{"ownerType": ownerType}
	if ownerType == types.WorkflowOwnerOrg {
		_ = h.audit.LogOrgEvent(c.Request.Context(), ownerID, actorID, "trigger.rotate_webhook_secret", triggerID, meta)
	} else {
		_ = h.audit.LogAuditEvent(c.Request.Context(), "triggers", actorID, "trigger.rotate_webhook_secret", triggerID, nil, meta)
	}
}

// --- helpers ---

// triggerRowToResponse projects a stored row onto the wire shape. The
// workflowDeleted flag is computed HERE, at read time, from the row's
// own shape — the recorded decision (read-time, not a delete-time
// record): the FK ON DELETE SET NULL already IS the delete-time record
// (the NULLed workflow_id), so the projection can derive the state
// with zero extra reads and it is always current — no migration, no
// cached flag to drift, no join (a set workflow_id is FK-anchored to a
// live row and never needs re-resolution).
func triggerRowToResponse(r *wf.TriggerRow) types.TriggerResponse {
	resp := types.TriggerResponse{
		ID: r.ID, OwnerType: r.OwnerType, Name: r.Name, Description: r.Description,
		Enabled: r.Enabled, SourceType: r.SourceType, SourceConfig: r.SourceConfig,
		Prompt: r.Prompt, Agent: r.Agent,
		ScriptPath: r.ScriptPath, ScriptArgs: r.ScriptArgs, ScriptEnv: r.ScriptEnv,
		MemoryMode: r.MemoryMode, MemoryMaxRuns: r.MemoryMaxRuns,
		CaptureMode: r.CaptureMode, PreserveSession: r.PreserveSession,
		ConsecutiveFailures: r.ConsecutiveFailures, AutoDisableAfter: r.AutoDisableAfter,
		LastFiredAt: r.LastFiredAt, NextFireAt: r.NextFireAt,
		CreatedAt: r.CreatedAt, UpdatedAt: r.UpdatedAt,
		DisabledReason: r.DisabledReason,
	}
	if r.ScriptLanguage != "" || r.ScriptHandler != "" {
		resp.Script = &types.TriggerScript{Language: r.ScriptLanguage, Handler: r.ScriptHandler}
	}
	if r.OwnerID != "" && r.OwnerID != "_platform" {
		resp.OwnerID = r.OwnerID
	}
	if r.WorkspaceID != nil {
		resp.WorkspaceID = *r.WorkspaceID
	}
	if r.WorkflowID != nil {
		resp.WorkflowID = *r.WorkflowID
	}
	// Input mapping (0059): always report the effective mode — legacy
	// rows read as envelope via the column default (and pre-migration
	// in-memory rows normalize the same way).
	resp.InputFrom = wf.NormalizeTriggerInputFrom(r.InputFrom)
	resp.Input = r.Input
	// The dangling-workflow signal (PR #2295 follow-up): a targetless
	// row with no routine payload is soundly a workflow-mode trigger
	// whose workflow was deleted.
	if triggerWorkflowDeleted(r) {
		resp.WorkflowDeleted = true
	}
	return resp
}

// triggerWorkflowDeleted classifies the PR #2295 orphaned-workflow
// shape on the READ path — the same sound classification the receiver
// applies at delivery time: workflow_id NULL (the FK ON DELETE SET NULL
// cleared it — the only post-gate way a workflow-mode row loses its
// target), workspace_id NULL (create refuses workflowId+workspaceId
// together, so a workflow-mode row never carried one), and NO routine
// payload (the boundary gates refuse prompt/agent/scriptPath/
// scriptHandler on workflow targets, so post-gate rows cannot carry
// both shapes). A payload-bearing targetless row is the AMBIGUOUS
// union arm (genuine routine whose workspace went missing, or legacy
// pre-gate orphan-with-prompt) and is deliberately NOT flagged — the
// signal is specific to the workflow-target-lost shape (pinned by the
// union-arm contrast test). Healthy rows — a surviving workflow_id or
// a workspace_id — are never flagged.
func triggerWorkflowDeleted(r *wf.TriggerRow) bool {
	return r.WorkflowID == nil && r.WorkspaceID == nil &&
		!triggerCarriesRoutinePayload(r)
}

// generateWebhookSecret produces a random 32-byte HMAC key with a whsec_ prefix.
// Uses crypto/rand — suitable for HMAC signing (not password hashing).
func generateWebhookSecret() string {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		panic(fmt.Sprintf("crypto/rand failed: %v", err))
	}
	return "whsec_" + hex.EncodeToString(b)
}

// --- Delivery log (observability) ---

// UserListFires returns recent trigger fire audit rows for a user-scope trigger.
func (h *TriggersHandler) UserListFires(c *gin.Context) {
	userID := c.GetString("userID")
	h.listFires(c, types.WorkflowOwnerUser, userID, c.Param("id"))
}

// OrgListFires returns recent trigger fire audit rows for an org-scope trigger.
func (h *TriggersHandler) OrgListFires(c *gin.Context) {
	orgID := c.Param("id")
	h.listFires(c, types.WorkflowOwnerOrg, orgID, c.Param("triggerId"))
}

func (h *TriggersHandler) listFires(c *gin.Context, ownerType, ownerID, triggerID string) {

	// Owner-scoped guard, mirroring every sibling (get/update/del/
	// rotate): without it, any authenticated user could read any
	// trigger's fires by UUID — and trigger UUIDs travel in
	// externally-shared webhook URLs. Fire rows carry captured agent
	// outputs (result) and input envelopes; that exposure must be
	// owner-bound (404 on mismatch, same as the siblings).
	if _, err := h.fetchTrigger(c, ownerType, ownerID, triggerID); err != nil {
		if errors.Is(err, wf.ErrNotFound) {
			c.JSON(http.StatusNotFound, gin.H{"error": "trigger not found"})
			return
		}
		h.respondStoreFault(c, err, "failed to fetch trigger", "fetch", "triggerId", triggerID, "ownerType", ownerType, "ownerId", ownerID)
		return
	}

	limit := 50
	offset := 0

	fires, err := h.store.ListTriggerFires(c.Request.Context(), triggerID, limit, offset)
	if err != nil {
		h.respondStoreFault(c, err, "failed to list trigger fires", "list_fires", "triggerId", triggerID, "ownerType", ownerType, "ownerId", ownerID)
		return
	}

	out := make([]types.TriggerFireResponse, 0, len(fires))
	for _, f := range fires {
		out = append(out, triggerFireRowToResponse(f))
	}
	c.JSON(http.StatusOK, gin.H{"fires": out})
}

func triggerFireRowToResponse(f *wf.TriggerFireRow) types.TriggerFireResponse {
	resp := types.TriggerFireResponse{
		ID:            f.ID,
		TriggerID:     f.TriggerID,
		SourceType:    f.SourceType,
		InputEnvelope: f.InputEnvelope,
		ActionType:    f.ActionType,
		ActionResult:  f.ActionResult,
		Result:        f.Result,
		Status:        f.Status,
		FiredAt:       f.FiredAt,
	}
	if f.CompletedAt != nil {
		resp.CompletedAt = f.CompletedAt
	}
	return resp
}

// --- Webhook secret rotation ---

// UserRotateWebhookSecret generates a new HMAC secret for a webhook trigger.
// Returns the plaintext secret ONE TIME — the caller must store it; it cannot be recovered.
func (h *TriggersHandler) UserRotateWebhookSecret(c *gin.Context) {
	userID := c.GetString("userID")
	h.rotateWebhookSecret(c, types.WorkflowOwnerUser, userID, c.Param("id"))
}

// OrgRotateWebhookSecret does the same for org-scope triggers.
func (h *TriggersHandler) OrgRotateWebhookSecret(c *gin.Context) {
	orgID := c.Param("id")
	h.rotateWebhookSecret(c, types.WorkflowOwnerOrg, orgID, c.Param("triggerId"))
}

func (h *TriggersHandler) rotateWebhookSecret(c *gin.Context, ownerType, ownerID, triggerID string) {

	trigger, err := h.fetchTrigger(c, ownerType, ownerID, triggerID)
	if err != nil {
		if errors.Is(err, wf.ErrNotFound) {
			c.JSON(http.StatusNotFound, gin.H{"error": "trigger not found"})
			return
		}
		h.respondStoreFault(c, err, "failed to fetch trigger", "fetch", "triggerId", triggerID, "ownerType", ownerType, "ownerId", ownerID)
		return
	}
	if trigger.SourceType != types.TriggerSourceWebhook {
		c.JSON(http.StatusBadRequest, gin.H{"error": "trigger is not a webhook trigger"})
		return
	}
	if h.encrypt == nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "encryption provider not configured"})
		return
	}

	secret := generateWebhookSecret()
	ciphertext, err := h.encrypt.Encrypt(c.Request.Context(), []byte(secret))
	if err != nil {
		h.respondStoreFault(c, err, "failed to encrypt webhook secret", "encrypt_webhook_secret", "triggerId", triggerID, "ownerType", ownerType, "ownerId", ownerID)
		return
	}
	keyVersion := 1
	if vp, ok := h.encrypt.(secrets.VersionedProvider); ok {
		keyVersion = vp.ActiveVersion()
	}

	if err := h.store.UpdateWebhookSecret(c.Request.Context(), triggerID, ciphertext, keyVersion); err != nil {
		h.respondStoreFault(c, err, "failed to update webhook secret", "update_webhook_secret", "triggerId", triggerID, "ownerType", ownerType, "ownerId", ownerID)
		return
	}

	// Credential issuance is auditable: every rotation leaves an event
	// (actor + target), including rotations driven by the workspace pod
	// via the automation surface. The secret itself is NEVER in the
	// audit row.
	h.logRotateWebhookSecret(c, ownerType, ownerID, c.GetString("userID"), triggerID)

	c.JSON(http.StatusOK, gin.H{
		"webhookSecret": secret,
		"webhookUrl":    fmt.Sprintf("/api/v1/hooks/%s", triggerID),
	})
}
