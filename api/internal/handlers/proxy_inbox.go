// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/lenaxia/llmsafespaces/api/internal/services/inbox"
	"github.com/lenaxia/llmsafespaces/api/internal/services/outbox"
	apitypes "github.com/lenaxia/llmsafespaces/api/internal/types"
	abiv1 "github.com/lenaxia/llmsafespaces/pkg/abi/v1"
	"github.com/lenaxia/llmsafespaces/pkg/session"
)

// Unanswered-question inbox glue (#1313, epic-71 / 3a). The store lives in
// api/internal/services/inbox; this file owns the seams: record at
// ask-projection time, the snapshot union, late answers through the
// outbox, and dismiss as the second exit (S11).

// recordInboxAsk upserts one ask record. Failures never block the primary
// path — the snapshot flight re-records (the recovering write) — but they
// are logged: a silent inbox is a silent #1313 regression.
func (h *ProxyHandler) recordInboxAsk(ctx context.Context, workspaceID string, req *abiv1.InputRequest) {
	if h.inbox == nil || req == nil || req.GetId() == "" || req.GetSessionId() == "" {
		return
	}
	rec := inboxRecordFromABI(req)
	if err := h.inbox.Record(ctx, workspaceID, rec); err != nil {
		h.logger.Warn("inbox record failed", "error", err, "workspace", workspaceID, "ask", req.GetId())
	}
}

func nowUTC() time.Time { return time.Now().UTC() }

// terminalizeAskOnBridgeResolution is the #2155 fix: the harness-side
// ask resolutions (the #2127 deny bound, the turn-end/lease-diff
// cleanup, the agentd-side Act answer) all fold INPUT_RESOLVED frames
// that the usagestream bridge consumes — and the bridge previously
// published the resolved SSE event and NOTHING else. The inbox record
// stayed PENDING for the full 24h TTL and re-presented as a whileAway
// zombie on every browser SSE reconnect (emitInboxOnlyRecords) — the
// live-reported (?) on sessions with nothing pending behind them.
// The bridge event carries no answer-kind distinction, so the record
// terminalizes as answered: the resolution event is the harness's
// authoritative "this ask's lifecycle ended", superseding #1310's
// keep-pending pin (the D4 finding of the state-truth audit).
//
// Idempotent — Resolve is a no-op on absent and already-terminal
// records, so this racing the API edge's own terminalization (late
// answer, dismiss) is safe in both directions.
//
// Id spaces: the record is keyed by the ask's own session id (the
// nested InputRequest's SessionId — the HARNESS id; agentd's wireEvent
// translates only the frame id). The resolution frame carries the
// PHRASE on the wire (refreshed pods, #1817/#1821) with the harness id
// riding additively as internal_session_id, or the harness id itself
// (legacy frames). Resolve BOTH keys — each is a no-op on an absent
// record, and a missed key is exactly the zombie this issue ends.
func (h *ProxyHandler) terminalizeAskOnBridgeResolution(ctx context.Context, workspaceID, wireSessionID, internalSessionID, askID string) {
	if workspaceID == "" || askID == "" {
		return
	}
	for _, ses := range []string{internalSessionID, wireSessionID} {
		if h.inbox == nil || ses == "" {
			continue
		}
		if err := h.inbox.Resolve(ctx, workspaceID, ses, askID, inbox.StatusAnswered); err != nil {
			h.logger.Warn("bridge resolution: inbox terminalize failed",
				"error", err, "workspace", workspaceID, "ask", askID)
		}
	}
	// #2152 (wired as the amendment's first dependency): clear the
	// ask-notification record too — a resolved ask never re-notifies,
	// or the outbox lies. Idempotent both directions: the store-level
	// terminal flips no-op on absent and already-terminal records.
	h.notifyAskResolved(ctx, workspaceID, askID)
}

// recordInboxAskFromSession is the snapshot-path sibling of
// recordInboxAsk — the recovering write under droppable events.
func (h *ProxyHandler) recordInboxAskFromSession(ctx context.Context, workspaceID string, ir session.InputRequest) {
	if h.inbox == nil || ir.ID == "" || ir.SessionID == "" {
		return
	}
	rec := inbox.Record{
		ID:         ir.ID,
		SessionID:  ir.SessionID,
		RecordedAt: nowUTC(),
		Status:     inbox.StatusPending,
	}
	if ir.Tool != nil {
		rec.Tool = &inbox.ToolRef{MessageID: ir.Tool.MessageID, CallID: ir.Tool.CallID}
	}
	if ir.Kind == session.InputPermission {
		rec.Kind = inbox.KindPermission
		rec.Permission = ir.Permission
		rec.Patterns = ir.Patterns
		rec.Always = ir.Always
	} else {
		rec.Kind = inbox.KindQuestion
		rec.Question = ir.Question
		rec.Header = ir.Header
		rec.Multiple = ir.Multiple
		rec.Custom = ir.Custom
		for _, o := range ir.Options {
			rec.Options = append(rec.Options, inbox.Option{Label: o.Label, Description: o.Description})
		}
	}
	if err := h.inbox.Record(ctx, workspaceID, rec); err != nil {
		h.logger.Warn("inbox snapshot record failed", "error", err, "workspace", workspaceID, "ask", ir.ID)
	}
}

func inboxRecordFromABI(req *abiv1.InputRequest) inbox.Record {
	rec := inbox.Record{
		ID:         req.GetId(),
		SessionID:  req.GetSessionId(),
		RecordedAt: nowUTC(),
		Status:     inbox.StatusPending,
	}
	if t := req.GetTool(); t != nil {
		rec.Tool = &inbox.ToolRef{MessageID: t.GetMessageId(), CallID: t.GetCallId()}
	}
	if req.GetKind() == abiv1.InputKind_INPUT_KIND_PERMISSION {
		rec.Kind = inbox.KindPermission
		rec.Permission = req.GetPermission()
		rec.Patterns = req.GetPatterns()
		rec.Always = req.GetAlways()
		return rec
	}
	rec.Kind = inbox.KindQuestion
	rec.Question = req.GetQuestion()
	rec.Header = req.GetHeader()
	rec.Multiple = req.GetMultiple()
	rec.Custom = req.GetCustom()
	for _, o := range req.GetOptions() {
		rec.Options = append(rec.Options, inbox.Option{Label: o.GetLabel(), Description: o.GetDescription()})
	}
	return rec
}

// emitInboxOnlyRecords publishes the inbox's pending records that the
// live pending set does NOT carry — the "while you were away" half of
// the snapshot union (S5 extension). Live IDs win: a record whose ask is
// still live was just emitted from the live set.
func (h *ProxyHandler) emitInboxOnlyRecords(ctx context.Context, workspaceID string, liveIDs map[string]bool) {
	if h.inbox == nil {
		return
	}
	records, err := h.inbox.ListWorkspace(ctx, workspaceID)
	if err != nil {
		h.logger.Warn("inbox list for snapshot union failed", "error", err, "workspace", workspaceID)
		return
	}
	for _, rec := range records {
		if liveIDs[rec.ID] {
			continue
		}
		// #2152: the whileAway re-present is the notification outbox's
		// browser-leg re-delivery — re-mint (a no-op when the live mint
		// landed; the recovering write when it did not).
		h.notifyMintAskFromRecord(ctx, workspaceID, rec)
		root := rec.SessionID
		if h.sessionParents != nil {
			root = h.sessionParents.resolveRoot(ctx, workspaceID, rec.SessionID)
		}
		// D3: the whileAway marker rides the SSE envelope; the Data is
		// the contract InputRequest (one shape, #1302 item 4).
		away := true
		evtType := "agent.question"
		if rec.Kind == inbox.KindPermission {
			evtType = "agent.permission"
		}
		evt := apitypes.WorkspaceSSEEvent{
			Type:      evtType,
			SessionID: rec.SessionID,
			RequestID: rec.ID,
			Data:      inputRequestFromRecord(rec, root),
			WhileAway: &away,
		}
		// #1817 piece 3: phrase-key the inbox re-present so the
		// whileAway prompt joins on the same id space as the live ask
		// (the input half of the stuck-busy).
		h.translateSessionIDToPhrase(ctx, workspaceID, &evt)
		h.publishWorkspaceAndUserEvent(workspaceID, evt)
	}
}

// inputRequestFromRecord renders an inbox record as the contract
// InputRequest (root resolved by the caller).
func inputRequestFromRecord(rec inbox.Record, root string) session.InputRequest {
	ir := session.InputRequest{
		ID:            rec.ID,
		SessionID:     rec.SessionID,
		RootSessionID: root,
	}
	if rec.Tool != nil {
		ir.Tool = &session.ToolRef{MessageID: rec.Tool.MessageID, CallID: rec.Tool.CallID}
	}
	if rec.Kind == inbox.KindPermission {
		ir.Kind = session.InputPermission
		ir.Permission = rec.Permission
		ir.Patterns = rec.Patterns
		ir.Always = rec.Always
		return ir
	}
	ir.Kind = session.InputQuestion
	ir.Question = rec.Question
	ir.Header = rec.Header
	ir.Multiple = rec.Multiple
	ir.Custom = rec.Custom
	for _, o := range rec.Options {
		ir.Options = append(ir.Options, session.InputOption{Label: o.Label, Description: o.Description})
	}
	return ir
}

// askLiveness is the tri-state result of consulting the harness pending
// set. The adapter's contract is explicit (`ListPending` error ⇒ pending
// set UNKNOWN, never authoritative-empty), so the callers' decisions are
// recorded per-path:
//
//   - REPLY path: unknown liveness degrades to the late-answer flow —
//     an answer against a possibly-live ask is safe by construction (the
//     Q&A message lands in history regardless; a still-live ask dies
//     with its turn and the model reads the answer from the transcript).
//   - DISMISS path: unknown liveness FAILS CLOSED (503) — terminalizing
//     a record whose ask may still be ringing reopens the two-exits hole
//     decision 2 closes, and the immutability of terminal records makes
//     it unrepairable. Dismiss requires positive death evidence.
type askLiveness int

const (
	askLive askLiveness = iota
	askDead
	askLivenessUnknown
)

func (h *ProxyHandler) askLivenessOf(ctx context.Context, workspaceID, sessionID, askID string) askLiveness {
	pending, err := h.adapter.ListPending(ctx, "", workspaceID, sessionID)
	if err != nil {
		return askLivenessUnknown
	}
	for _, ir := range pending {
		if ir.ID == askID {
			return askLive
		}
	}
	return askDead
}

// composeQA renders the late-answer user message. Framed from G1
// evidence: the harness's own answer format is plain text
// (`User has answered your questions: "…"="…"`) — the Q&A message rides
// the same register so the model continues without re-asking.
func composeQA(rec inbox.Record, answer string) string {
	var b strings.Builder
	if rec.Kind == inbox.KindPermission {
		b.WriteString("Permission decision on your earlier request")
		if rec.Permission != "" {
			fmt.Fprintf(&b, " (%s", rec.Permission)
			if len(rec.Patterns) > 0 {
				fmt.Fprintf(&b, ": %s", strings.Join(rec.Patterns, ", "))
			}
			b.WriteString(")")
		}
		fmt.Fprintf(&b, ": %s. The original request already ended; treat this as guidance for future turns.", answer)
		return b.String()
	}
	b.WriteString("Answering your earlier question")
	if rec.Question != "" {
		fmt.Fprintf(&b, " — %q", rec.Question)
	}
	fmt.Fprintf(&b, ": %s. Continue with this answer in mind.", answer)
	return b.String()
}

// lateAnswerInboxAsk routes a reply on a non-live ask through the
// standard outbox path: compose the Q&A user message, accept it with the
// ask-scoped dedupe key (S2 via the outbox's cmid marker), terminalize
// the record as answered, and publish the resolved event so OTHER tabs
// clear the prompt (the client lifecycle rides that event — issue change
// sketch item 5; dismiss publishes the same shape). Exactly-once per
// ask: a second click hits the dedupe marker and maps to the original
// entry; the resolve and the publish are idempotent.
//
// The second click answers 200 with status "already_answered"
// (tsk-valiant-papaya-rushes), not 202 "queued": nothing was queued, and
// the client must be able to say so. The body keeps the 202 fields
// (clientMessageID, the ORIGINAL messageID, duplicate:true) so a client
// that only checks for a 2xx still clears the card — the same shape as
// the message send's 200 "duplicate" receipt.
const replyStatusAlreadyAnswered = "already_answered"

func (h *ProxyHandler) lateAnswerInboxAsk(c *gin.Context, workspaceID string, rec inbox.Record, answer string) {
	// #1627 (review round 1 finding 2): the late answer is an outbox
	// accept into the ask's session — gate BEFORE accepting and BEFORE
	// resolving the record. Refusing up front keeps the record pending
	// and tells the caller the truth (the old flow accepted, marked the
	// ask answered, returned a 202, and the entry silently parked as
	// error behind the Attempts==0 delivery refusal).
	if h.rejectIfArchived(c, workspaceID, rec.SessionID) {
		return
	}
	cmid := "inbox-" + rec.ID + "-answer"
	entry, err := h.outbox.Accept(c.Request.Context(), workspaceID, rec.SessionID, "", cmid, composeQA(rec, answer), nil)
	if err != nil {
		var dup *outbox.Duplicate
		if errors.As(err, &dup) {
			h.resolveInboxRecord(c.Request.Context(), workspaceID, rec, inbox.StatusAnswered)
			h.publishInputResolved(c, workspaceID, rec.SessionID, rec.ID, rec.Kind, "answered")
			c.JSON(http.StatusOK, gin.H{
				"status":          replyStatusAlreadyAnswered,
				"clientMessageID": cmid,
				"messageID":       dup.AcceptedID,
				"duplicate":       true,
			})
			return
		}
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "inbox late answer unavailable"})
		return
	}
	h.resolveInboxRecord(c.Request.Context(), workspaceID, rec, inbox.StatusAnswered)
	h.publishInputResolved(c, workspaceID, rec.SessionID, rec.ID, rec.Kind, "answered")
	c.JSON(http.StatusAccepted, gin.H{
		"status":          "queued",
		"clientMessageID": cmid,
		"messageID":       entry.ID,
	})
}

// publishInputResolved is the single publish seam for API-originated
// input resolutions (#1365): live replies, resolve-by-absence
// completions, inbox late answers, typed actions, and dismiss all
// report through here so every connected browser clears its pill — S6's
// completion invariant says a resolution exists only when every browser
// knows it; the event leg is part of the path, not an optional extra.
// Targets the workspace owner AND the authenticated clicker (deduped):
// a stale owner map on a fresh replica must never silently drop the
// event. kind picks the wire type; without a record callers derive it
// from the validated request ID prefix.
func (h *ProxyHandler) publishInputResolved(c *gin.Context, workspaceID, sessionID, requestID string, kind string, reason string) {
	if h.userBroker == nil || workspaceID == "" || requestID == "" {
		return
	}
	// #2152: every API-originated resolution funnels through this seam
	// (live replies, late answers, dismiss, typed actions) — clear the
	// notification record here so a resolved ask is never re-notified
	// on any channel. Fire-and-forget: the bridge leg (#2155 wiring in
	// InputResolvedWithInternal) is the idempotent backstop.
	h.notifyAskResolved(context.Background(), workspaceID, requestID)
	resolvedType := "agent.question.resolved"
	if kind == inbox.KindPermission {
		resolvedType = "agent.permission.resolved"
	}
	evt := apitypes.WorkspaceSSEEvent{
		Type:        resolvedType,
		WorkspaceID: workspaceID,
		SessionID:   sessionID,
		RequestID:   requestID,
		Data: map[string]string{
			"request_id": requestID,
			"session_id": sessionID,
			"reason":     reason,
		},
	}
	// #1817 piece 1 (r4 finding 2): every user-stream session-keyed event
	// (session.status, agent.*, resolved) carries the PHRASE on the wire.
	// This API-originated resolved publish used to skip translation entirely
	// (a mixed-id-space emission) — the frontend removes resolved prompts by
	// request_id so the impact is bounded, but the envelope must still be
	// phrase-keyed to honor the #1821 piece-1 contract and the additive
	// "never dropped" harness id.
	// #1817 piece 1 (r5 finding 3): detached context — the request context
	// is canceled if the browser aborts/navigates mid-reply, which would
	// cancel the Register seam and re-emit this envelope harness-keyed. The
	// other user-stream emitters use a detached context for the same reason.
	h.translateSessionIDToPhrase(context.Background(), workspaceID, &evt)
	targets := make([]string, 0, 2)
	if owner := h.userBroker.WorkspaceOwner(workspaceID); owner != "" {
		targets = append(targets, owner)
	}
	if uid, _ := c.Get("userID"); uid != nil {
		if s, ok := uid.(string); ok && s != "" && (len(targets) == 0 || targets[0] != s) {
			targets = append(targets, s)
		}
	}
	if len(targets) == 0 {
		h.logger.Warn("input resolved event dropped: no publish target",
			"workspaceID", workspaceID, "requestID", requestID)
		return
	}
	for _, uid := range targets {
		h.userBroker.PublishToUser(uid, evt)
	}
	h.logger.Debug("input resolved event published",
		"type", resolvedType, "workspaceID", workspaceID, "requestID", requestID, "reason", reason)
}

func (h *ProxyHandler) resolveInboxRecord(ctx context.Context, workspaceID string, rec inbox.Record, status string) {
	if h.inbox == nil {
		return
	}
	if err := h.inbox.Resolve(ctx, workspaceID, rec.SessionID, rec.ID, status); err != nil {
		h.logger.Warn("inbox resolve failed", "error", err, "workspace", workspaceID, "ask", rec.ID, "status", status)
	}
}

// DismissInboxRecord is the dismiss exit (S11): DELETE
// /workspaces/:id/sessions/:sessionId/inbox/:requestID. A live ask is
// rejected first (the two-exits hole), then the record terminalizes as
// dismissed and a resolved event clears other tabs.
func (h *ProxyHandler) DismissInboxRecord(c *gin.Context) {
	workspaceID := c.Param("id")
	sessionID := c.Param("sessionId")
	askID := c.Param("requestID")
	if workspaceID == "" || sessionID == "" || askID == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "workspace, session, and request IDs required"})
		return
	}
	if h.inbox == nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "inbox not configured"})
		return
	}
	rec, ok, err := h.inbox.LookupPending(c.Request.Context(), workspaceID, askID)
	if err != nil {
		h.logger.Warn("inbox dismiss: lookup failed", "error", err, "workspace", workspaceID, "ask", askID)
		c.JSON(http.StatusInternalServerError, gin.H{"error": "inbox lookup failed"})
		return
	}
	if !ok || rec.SessionID != sessionID {
		c.JSON(http.StatusNotFound, gin.H{"error": "no pending inbox record"})
		return
	}
	switch h.askLivenessOf(c.Request.Context(), workspaceID, sessionID, askID) {
	case askLivenessUnknown:
		// Fail closed: terminalizing a possibly-live ask reopens the
		// two-exits hole (the record is immutable once terminal).
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "harness pending set unknown — retry dismiss"})
		return
	case askLive:
		// #1627 review r-next finding A: the live reject writes into the
		// session's turn — the archived gate applies (the askDead arm
		// below only terminalizes the record: pure cleanup, stays open).
		if h.rejectIfArchived(c, workspaceID, sessionID) {
			return
		}
		// 4a r1: the live reject goes through Act too (S1 — the API
		// makes zero mutating harness calls in the authority regime);
		// D1's reply="reject" is exactly the dismiss vocabulary. The
		// adapter path survives flag-off (D4).
		if h.agentdTerminus.Load() {
			if !h.actAnswerInput(c, workspaceID, sessionID, askID, map[string]any{"reply": "reject"}) {
				return
			}
		} else if err := h.adapter.RejectInput(c.Request.Context(), "", workspaceID, askID); err != nil {
			h.logger.Warn("inbox dismiss: live reject failed", "error", err, "workspace", workspaceID, "ask", askID)
			c.JSON(http.StatusBadGateway, gin.H{"error": "live ask reject failed"})
			return
		}
	case askDead:
		// tsk-granite-diagram-loses: the harness lost the ask, but agentd
		// may still hold it (recovered after a restart). Dismissing only
		// the record would leave agentd's durable copy to come back at the
		// next reseed, so the reject goes to agentd too.
		if sid, held := h.agentdPendingAsk(c.Request.Context(), workspaceID, askID); held {
			if h.rejectIfArchived(c, workspaceID, sid) {
				return
			}
			if !h.actAnswerInput(c, workspaceID, sid, askID, map[string]any{"reply": "reject"}) {
				return
			}
		}
	}
	h.resolveInboxRecord(c.Request.Context(), workspaceID, rec, inbox.StatusDismissed)
	h.publishInputResolved(c, workspaceID, rec.SessionID, rec.ID, rec.Kind, "dismissed")
	c.Status(http.StatusNoContent)
}

// extractQuestionAnswerBody flattens the question reply body into the
// display answer carried by the Q&A message: {"answers":[["Yes","No"]]}
// → `"Yes", "No"`.
func extractQuestionAnswerBody(body []byte) string {
	var payload struct {
		Answers [][]string `json:"answers"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return ""
	}
	var parts []string
	for _, group := range payload.Answers {
		parts = append(parts, group...)
	}
	return quoteJoin(parts)
}

func quoteJoin(parts []string) string {
	quoted := make([]string, len(parts))
	for i, p := range parts {
		quoted[i] = `"` + p + `"`
	}
	return strings.Join(quoted, ", ")
}

// extractPermissionReplyBody pulls the decision out of the permission
// reply body: {"reply":"once"|"always"|"reject", "message"?: string}.
func extractPermissionReplyBody(body []byte) string {
	var payload struct {
		Reply   string `json:"reply"`
		Message string `json:"message"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return ""
	}
	if payload.Message != "" {
		return payload.Reply + " (" + payload.Message + ")"
	}
	return payload.Reply
}
