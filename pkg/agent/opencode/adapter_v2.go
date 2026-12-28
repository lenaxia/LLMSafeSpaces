// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package opencode

// adapter_v2.go — the V2-path adapter (#1314 refactor) and the shared
// Adapter's generation-dispatched V2 arms (the 0.44.34 port lane,
// story 2).
//
// V2 is the delivery path that persists to the V2 store
// (GET /api/session/:id/message) and uses session.next.* SSE events.
// On opencode 1.18.15, the V2 session runner does NOT include MCP
// tools in the model's function definitions — use AdapterV1 for
// MCP-tooled delivery. This adapter exists for V2-native consumers
// (the outbox terminus path when V2 delivery is explicitly enabled).
//
// The shared Adapter's five interactive verbs (create, by-ID resolve,
// list, history, sync send) now DISPATCH by the resolved client's
// generation pin (story 1's resolveWorkspaceClient probe): a 2.x pod
// deleted the V1 route group — POST /session 405s and every V1 GET
// answers the web-app HTML catch-all (the 0.44.34 incident's exact
// wire shapes) — so those verbs ride the arms below. The V1 bodies in
// adapter.go are the rollback state's wire, byte-identical (LEG 3).
//
// The #2269 story extended the dispatch to the FULL adapter surface:
// the remaining verbs (rename, delete, count, the ask surface, the
// SSE stream, the delivery oracle) ride the arms below too — every
// wire verb in agent.Adapter now dispatches, which is what the
// full-surface pin gate (pin_gate_test.go) enforces.

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"time"

	"go.uber.org/zap"

	"github.com/lenaxia/llmsafespaces/pkg/agent"
	"github.com/lenaxia/llmsafespaces/pkg/agentd"
	"github.com/lenaxia/llmsafespaces/pkg/session"
)

// AdapterV2 is the V2-path adapter. Construct via NewAdapterV2.
type AdapterV2 struct {
	*Adapter
}

// NewAdapterV2 constructs a V2-path adapter from a shared Adapter.
func NewAdapterV2(base *Adapter) *AdapterV2 {
	return &AdapterV2{Adapter: base}
}

// GetHistory returns the full message list from the V2 store.
func (a *AdapterV2) GetHistory(ctx context.Context, userID, workspaceID, sessionID string) ([]session.Message, error) {
	return a.getHistoryV2Store(ctx, userID, workspaceID, sessionID, 0)
}

// GetHistoryPage returns the newest limit messages from the V2 store.
func (a *AdapterV2) GetHistoryPage(ctx context.Context, userID, workspaceID, sessionID string, limit int) ([]session.Message, error) {
	return a.getHistoryV2Store(ctx, userID, workspaceID, sessionID, limit)
}

// VerifyDelivery checks the V2 store for the delivered text.
func (a *AdapterV2) VerifyDelivery(ctx context.Context, userID, workspaceID, sessionID, text string, since time.Time) (delivered, ambiguous bool, err error) {
	return a.verifyDeliveryV2StoreResolved(ctx, userID, workspaceID, sessionID, text, since)
}

// --- The shared Adapter's V2 arms (generation-dispatched) ----------

// sessionListPageCeiling bounds the V2 session-list cursor walk: 40
// pages × the default 50 rows = 2000 sessions — far beyond any real
// per-workspace session set, in the count walk's posture
// (countWalkMaxPages). Exhaustion WITH a continuation cursor is a loud
// error, never a silently truncated sidebar.
const sessionListPageCeiling = 40

// sessionFromInfoV2 maps one 2.x session row to the platform contract.
// Field-by-field truthfulness (the 2.x row is a different shape than
// V1's — every divergence is the row's own honest read, not a guess):
//   - Status: the row carries no status field. The execution time
//     markers are the truthful read (busy = the last execution start,
//     idle = the last execution end): a start newer than the last end
//     is a running turn → busy, else idle. The LIVE busy truth is the
//     presence map (GET /api/session/active) on the event plane, not
//     the row — same lag class as V1's status.type.
//   - Time: started = created; completed = the idle marker (the last
//     execution END — a rename bumps `updated`, not `idle`, so idle is
//     the field that means "last turn finished").
//   - Cost: display-only (the contract's own rule) — the row's cost +
//     input/output tokens when the row carries them.
//   - Model: the row may carry one (SessionInfoV2.Model — the apply
//     POST's own landing place, present on every session an apply
//     landed on, absent only on the fresh row no apply ever reached) —
//     but this mapping deliberately leaves Session.Model nil on EVERY
//     shape: the model surface belongs to the dedicated read
//     (Client.SessionModelRef's row-first fold — design 0077 §2.3);
//     a LIST/row mapping read never fabricates or echoes it (pinned by
//     TestAdapterSessionModelRef_RowReadStaysNil on the model-bearing
//     row).
func sessionFromInfoV2(info *SessionInfoV2, workspaceID string) *session.Session {
	out := &session.Session{
		ID:          info.ID,
		WorkspaceID: workspaceID,
		Title:       info.Title,
		ParentID:    info.ParentID,
	}
	if info.Time.Busy > info.Time.Idle {
		out.Status = session.StatusBusy
	} else {
		out.Status = session.StatusIdle
	}
	if info.Time.Created > 0 {
		started := time.UnixMilli(info.Time.Created).UTC()
		out.Time = &session.TimeRange{StartedAt: started}
		if info.Time.Idle > 0 {
			completed := time.UnixMilli(info.Time.Idle).UTC()
			out.Time.CompletedAt = &completed
		}
	}
	if info.Tokens != nil || info.Cost != 0 {
		c := &session.Cost{CostUSD: info.Cost}
		if info.Tokens != nil {
			c.InputTokens = info.Tokens.Input
			c.OutputTokens = info.Tokens.Output
			c.TotalTokens = info.Tokens.Input + info.Tokens.Output
		}
		out.Cost = c
	}
	return out
}

// createSessionV2 is CreateSession's 2.x arm: POST /api/session (the
// deleted V1 group's 405 is the incident's session_create_failed).
func (a *Adapter) createSessionV2(ctx context.Context, c *Client, workspaceID, title string) (*session.Session, error) {
	info, err := c.SessionCreateV2(ctx, title)
	if err != nil {
		return nil, err
	}
	return sessionFromInfoV2(info, workspaceID), nil
}

// getSessionV2 is GetSession's 2.x arm: GET /api/session/:id — the
// by-ID resolve must not read the HTML catch-all as a failure. A
// well-formed-but-missing ID is the typed not-found verdict
// (classifyV2Error → agent.SessionNotFoundError wraps
// agent.ErrSessionNotFound — the same #1340 verdict the V1 arm's
// httpSessionError produces).
func (a *Adapter) getSessionV2(ctx context.Context, c *Client, workspaceID, sessionID string) (*session.Session, error) {
	info, err := c.SessionGetV2(ctx, sessionID)
	if err != nil {
		return nil, err
	}
	out := sessionFromInfoV2(info, workspaceID)
	settleDeadBusyV2(ctx, c, out)
	return out, nil
}

// settleDeadBusyV2 is the #2596 busy repair for the 2.x row mapping. The
// row's busy verdict (time.busy > time.idle, sessionFromInfoV2) is a
// DURABLE stamp: the harness writes time.busy when a turn starts and
// time.idle when it ends. A process killed mid-turn (an OOM kill of the
// workspace container, a crash, a SIGKILL) never writes time.idle, and
// the revived harness does not repair the row (live-probed on 2.5.1:
// after a SIGKILL and respawn the row keeps busy > idle, POST
// /interrupt answers {"interrupted":false}, GET /api/session/active is
// empty). The row then reads busy forever for a turn no process runs.
// The live registry is the truth: a busy row whose session the registry
// does not list is served idle.
//
// Strict, as repairOrphanedRunningTools is: a registry read that fails
// leaves every row as the record says, because a transport failure must
// never read as "idle". Only rows that read busy cost the registry call
// (one call for the whole set).
func settleDeadBusyV2(ctx context.Context, c *Client, rows ...*session.Session) {
	anyBusy := false
	for _, r := range rows {
		if r != nil && r.Status == session.StatusBusy {
			anyBusy = true
			break
		}
	}
	if !anyBusy {
		return
	}
	active, err := c.SessionActiveV2(ctx)
	if err != nil {
		return
	}
	for _, r := range rows {
		if r != nil && r.Status == session.StatusBusy && !activeV2Live(active, r.ID) {
			r.Status = session.StatusIdle
		}
	}
}

// activeV2Live reports whether the 2.x registry lists the session as
// running. Presence is the live verdict (absence = idle, the route's
// contract); a present entry whose type word is "idle" is not live.
// Any other type word, including one this code does not know, is live,
// so wire drift can never manufacture an idle.
func activeV2Live(active map[string]ActiveSessionV2, sessionID string) bool {
	entry, ok := active[sessionID]
	return ok && entry.Type != "idle"
}

// interruptedTurnV2 reports whether the session's OPEN turn (the
// transcript tail after the newest idle record, v2OpenTurn) was cut by
// the death of the process running it (#2596). The reads are
// BRACKETED: the row, the registry, the row again. The verdict is
// "interrupted" only when both row reads carry the SAME busy stamp
// (time.busy > time.idle: that turn's end stamp never landed) and the
// registry does not list the session between them. Every read must
// succeed; any failure answers false, so a transport error never marks
// a live turn interrupted.
//
// The bracket rests on two orderings of the pinned 2.x harness, read in
// the 2.5.1 bundle's run coordinator and probed on the real binary
// (tests/harness/ssereconnect TestNormalCompletion_NeverMarkedAbortedSystem_2596):
//
//   - start: the session enters the registry BEFORE the Started
//     projection writes time.busy;
//   - end: the Succeeded/Failed/Interrupted projection writes time.idle
//     BEFORE the session leaves the registry.
//
// So a busy stamp B seen in the first row read belongs to a turn that
// was listed when B was written. If the registry then omits the
// session, that turn either ended normally (time.idle already written,
// and the second row read sees it) or its process died. A turn that
// starts between the reads re-stamps time.busy, so the second read's
// stamp differs. Only the dead turn passes both checks. The earlier
// registry-then-row pair was not safe: a turn starting between its two
// reads looked dead (the probe observed it on 2.5.1).
func interruptedTurnV2(ctx context.Context, c *Client, sessionID string) bool {
	before, err := c.SessionGetV2(ctx, sessionID)
	if err != nil || before == nil || before.Time.Busy <= before.Time.Idle {
		return false
	}
	active, err := c.SessionActiveV2(ctx)
	if err != nil || activeV2Live(active, sessionID) {
		return false
	}
	after, err := c.SessionGetV2(ctx, sessionID)
	if err != nil || after == nil {
		return false
	}
	return after.Time.Busy == before.Time.Busy && after.Time.Busy > after.Time.Idle
}

// v2OpenTurn reports whether the newest records of a 2.x transcript
// (newestFirst: the store walk's own order) form an OPEN turn: a user,
// synthetic or assistant record newer than the newest idle record. The
// harness writes exactly one idle record when a turn ends (outcome
// succeeded | failed | interrupted), so every finished turn is closed.
func v2OpenTurn(newestFirst []V2Message) bool {
	for _, m := range newestFirst {
		switch m.Type {
		case "idle":
			return false
		case "user", "synthetic", "assistant":
			return true
		}
	}
	return false
}

// listSessionsV2 is ListSessions's 2.x arm: the cursored GET
// /api/session walk. V1 returned the full array (silently capped at
// 100); 2.x pages at 50 with OBSERVABLE exhaustion (the empty next
// cursor), so the arm walks to exhaustion — the sidebar's full-list
// contract — bounded by sessionListPageCeiling with a loud truncation
// refusal.
func (a *Adapter) listSessionsV2(ctx context.Context, c *Client, workspaceID string) ([]session.Session, error) {
	var out []session.Session
	cursor := ""
	for page := 0; page < sessionListPageCeiling; page++ {
		p, err := c.SessionListV2(ctx, cursor)
		if err != nil {
			return nil, err
		}
		for i := range p.Sessions {
			out = append(out, *sessionFromInfoV2(&p.Sessions[i], workspaceID))
		}
		if p.Cursor.Next == "" {
			rows := make([]*session.Session, len(out))
			for i := range out {
				rows[i] = &out[i]
			}
			settleDeadBusyV2(ctx, c, rows...)
			return out, nil
		}
		cursor = p.Cursor.Next
	}
	return nil, fmt.Errorf("GET /api/session (2.x): session-list walk exceeded the %d-page ceiling — refusing to serve a silently truncated list", sessionListPageCeiling)
}

// sendV2 is Send's 2.x arm — the port's synchronous-send translation
// (the loopback seam's own sessionSendV2 discipline, API-side):
//
//   - model override → the session model route FIRST: 2.x has NO
//     per-prompt override (the prompt schema carries no model field —
//     spike-verified; a dropped override is the #1119 regression
//     class), so the platform applies a message's selection to the
//     SESSION before admission, the SetSessionModel/SPA discipline.
//     The wire shape is modelRefID ({"id","providerID"}) — the port's
//     2.x send arm's identical choice.
//   - delivery: the platform's Admission knob maps exactly as
//     SendAsync's — steer cuts into the running turn; queue (the
//     default) waits behind it, preserving the V1 blocking posture.
//   - the response: the inbox admits immediately, so the arm AWAITS
//     the turn's terminal assistant message (awaitTurnEndV2, anchored
//     on the admitted item's id) and maps it via translateV2Message —
//     the V1 POST's completed-exchange contract, preserved.
func (a *Adapter) sendV2(ctx context.Context, c *Client, sessionID, text string, opts session.SendOpts) (*session.Message, error) {
	if mid, prov, ok := modelOverride(opts.Model); ok {
		if err := c.postModel(ctx, sessionID, modelRefID{ID: mid, ProviderID: prov}); err != nil {
			return nil, fmt.Errorf("session model set before send (2.x has no per-prompt override): %w", err)
		}
	}
	delivery := V2DeliveryQueue
	if opts.Admission == session.AdmissionSteer {
		delivery = V2DeliverySteer
	}
	// attempt performs ONE full request — the identical prompt + await
	// sequence, re-issued verbatim on a retryable provider 429 (the
	// provider call happens inside opencode; the bridge's only honest
	// retry is the same prompt again). The model set above is session
	// state, not the request — it stays outside the attempt loop.
	attempt := func() (*session.Message, error) {
		inbox, err := c.promptV2Flat(ctx, sessionID, text, delivery)
		if err != nil {
			return nil, err
		}
		res, err := c.awaitTurnEndV2(ctx, sessionID, inbox.ID)
		if err != nil {
			return nil, err
		}
		if res.final == nil {
			return nil, fmt.Errorf("session %s: turn ended without assistant output (outcome %s)", sessionID, res.idleOutcome)
		}
		// The partial-stream death contract (design review refinement 2):
		// a "failed" idle outcome folds onto the terminal assistant
		// message — the partial content is PRESERVED alongside the
		// failure marker (never a silent truncation). "interrupted" is
		// the user-interrupt analog — never marked.
		msg := applyV2IdleOutcome(translateV2Message(*res.final), res.idleOutcome, res.idleError)
		return &msg, nil
	}
	// The provider-429 first line of defense (2026-12-13 incident):
	// retryable 429s wait their instructed interval (bounded backoff
	// otherwise) and re-issue the SAME request, up to the policy bound;
	// quota 429s fail fast; exhaustion returns the structured failed
	// turn with the last verbatim error + attempts made. Steer/queue
	// admissions keep their single-attempt semantics byte-identically.
	if opts.Admission != "" {
		return attempt()
	}
	return agent.SendWith429Retry(ctx, a.policy429, sessionID, a.notice429, attempt)
}

// --- The #2269 verbs' generation-dispatched V2 arms ------------------
//
// The remaining adapter verbs (rename, delete, count, the ask surface,
// the SSE stream, the delivery oracle) ported onto the same seam
// discipline as story 2's five: each verb resolves the client (the ONE
// /api/info generation probe), then takes its arm — the V1 bodies in
// adapter.go stay byte-identical below the dispatch lines (LEG 3, the
// rollback state). Route knowledge is the seam dialect's
// (DialectV2 — never a hand-rolled literal); the ask-surface wire
// shapes are ask_v2.go's (the same builders agentd's fold wiring
// rides), so the API-side adapter and the pod-side consumer share ONE
// shape source.

// v2Get issues one GET against a 2.x route and returns the bounded
// raw body (status-classified through classifyV2Error).
func (a *Adapter) v2Get(ctx context.Context, c *Client, path string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+path, nil)
	if err != nil {
		return nil, fmt.Errorf("GET %s: build: %w", path, err)
	}
	req.SetBasicAuth(agentd.AuthUsername, c.password)
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("GET %s: %w", path, err)
	}
	defer resp.Body.Close() //nolint:errcheck // best-effort drain
	if resp.StatusCode >= 400 {
		errBody, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return nil, classifyV2Error("GET "+path, resp.StatusCode, errBody)
	}
	return io.ReadAll(io.LimitReader(resp.Body, 4<<20))
}

// v2Post issues one JSON POST against a 2.x route (the reply verbs'
// 204-no-content posture).
func (a *Adapter) v2Post(ctx context.Context, c *Client, path string, body map[string]any) error {
	payload, err := json.Marshal(body)
	if err != nil {
		return fmt.Errorf("POST %s: marshal: %w", path, err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+path, bytes.NewReader(payload))
	if err != nil {
		return fmt.Errorf("POST %s: build: %w", path, err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.SetBasicAuth(agentd.AuthUsername, c.password)
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("POST %s: %w", path, err)
	}
	defer resp.Body.Close() //nolint:errcheck // best-effort drain
	if resp.StatusCode >= 400 {
		errBody, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return classifyV2Error("POST "+path, resp.StatusCode, errBody)
	}
	return nil
}

// v2Delete issues one DELETE against a 2.x route (the form-cancel
// verb).
func (a *Adapter) v2Delete(ctx context.Context, c *Client, path string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodDelete, c.baseURL+path, nil)
	if err != nil {
		return fmt.Errorf("DELETE %s: build: %w", path, err)
	}
	req.SetBasicAuth(agentd.AuthUsername, c.password)
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("DELETE %s: %w", path, err)
	}
	defer resp.Body.Close() //nolint:errcheck // best-effort drain
	if resp.StatusCode >= 400 {
		errBody, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return classifyV2Error("DELETE "+path, resp.StatusCode, errBody)
	}
	return nil
}

// renameSessionV2 is RenameSession's 2.x arm: PATCH /api/session/:id
// with {title} → 204 (SessionRenameV2). The V1 PATCH against a 2.x pod
// answered the web-app HTML catch-all with 200 — the silently-ignored
// rename (#2269's silent-success class); the 2.x route is real.
func (a *Adapter) renameSessionV2(ctx context.Context, c *Client, sessionID, title string) error {
	return c.SessionRenameV2(ctx, sessionID, title)
}

// deleteSessionV2 is DeleteSession's 2.x arm: DELETE /api/session/:id
// (SessionDeleteV2 — 204 on hit, the typed 404 an idempotent miss per
// the #2176 rule, exactly the verdict the V1 arm's httpSessionError
// produced). The V1 DELETE against a 2.x pod answered the HTML
// catch-all 200 — a phantom success the HardDeleteSession flow then
// treated as gone.
func (a *Adapter) deleteSessionV2(ctx context.Context, c *Client, sessionID string) error {
	return c.SessionDeleteV2(ctx, sessionID)
}

// countMessagesV2 is CountMessages' 2.x arm: the cursored walk over
// GET /api/session/:id/message ({data, cursor.next} — V1's
// X-Next-Cursor header moved into the body), raw-length decode only
// (counting needs lengths, not shapes — the V1 walk's own discipline),
// the same message-coverage ceiling as the V1 walk so the truncation
// contract (#1481: an undercount is a floor, never ground truth) is
// generation-neutral: the V1 walk's 40 pages × 500 = 20k messages;
// the 2.x route validates limit ≤ 200 (0.44.36: every page 400'd),
// so this arm pages 100 × 200 = the same 20k. (The seam clamps any
// larger caller limit to 200 as well — loopback_v2.go.) Exhaustion
// is the CURSOR's alone (the loopback twin's rule —
// sessionMessageCountV2): the 2.x body cursor is the observable end,
// never a page-length heuristic.
func (a *Adapter) countMessagesV2(ctx context.Context, c *Client, sessionID string) (int, error) {
	const pageSize = v2MessagePageLimitMax // 200 — the route's hard max
	const maxPages = 100                   // 100 × 200 = the V1 walk's 20k ceiling
	total := 0
	cursor := ""
	for page := 0; page < maxPages; page++ {
		raw, next, err := c.sessionMessagesRawV2(ctx, sessionID, pageSize, cursor)
		if err != nil {
			return total, err
		}
		var pageBody struct {
			Data []json.RawMessage `json:"data"`
		}
		if err := json.Unmarshal(raw, &pageBody); err != nil {
			return total, fmt.Errorf("GET /api/session/%s/message (2.x count): decode page: %w", sessionID, err)
		}
		total += len(pageBody.Data)
		// Live-probed termination semantics (loopback_v2's walk + the
		// history walk's own comment): the 2.x route emits a non-null
		// cursor at every page boundary — the EMPTY page is the
		// observable end, whatever its cursor says.
		if len(pageBody.Data) == 0 {
			return total, nil
		}
		if next == "" {
			return total, nil
		}
		cursor = next
	}
	// The ceiling exhausted with a continuation cursor in hand: the
	// total is a floor, not ground truth — the same #1481 posture as
	// the V1 walk.
	return total, fmt.Errorf("%d pages: %w", maxPages, agent.ErrMessageCountTruncated)
}

// pendingFormV2 resolves one pending form by id from the global list
// (GET /api/form). The RAW item is returned alongside the parsed
// record: a list entry is a bare Form.Info object, which is exactly
// the record FormReplyBodyV2 addresses (ask_v2.go accepts a bare
// record) — ONE read resolves both the session scope and the field
// keys. A missing id is an error (the ask is not pending — the V1
// reply's 404 analog).
func (a *Adapter) pendingFormV2(ctx context.Context, c *Client, formID string) (json.RawMessage, *ocFormInfo, error) {
	d2 := &DialectV2{}
	body, err := a.v2Get(ctx, c, d2.FormListPath())
	if err != nil {
		return nil, nil, err
	}
	items, perr := ParseAskListV2(body)
	if perr != nil {
		return nil, nil, perr
	}
	for _, item := range items {
		var form ocFormInfo
		if err := json.Unmarshal(item, &form); err != nil {
			return nil, nil, fmt.Errorf("2.x form list: entry undecodable: %w", err)
		}
		if form.ID == formID {
			return item, &form, nil
		}
	}
	return nil, nil, fmt.Errorf("form %s is not pending (GET %s)", formID, d2.FormListPath())
}

// pendingPermissionV2 resolves one pending permission request by id
// from the global list (GET /api/permission/request): the request's
// sessionID scopes the reply route (2.x replies are session-scoped).
func (a *Adapter) pendingPermissionV2(ctx context.Context, c *Client, requestID string) (*agent.PermissionRequest, error) {
	d2 := &DialectV2{}
	body, err := a.v2Get(ctx, c, d2.PermissionListPath())
	if err != nil {
		return nil, err
	}
	items, perr := ParseAskListV2(body)
	if perr != nil {
		return nil, perr
	}
	for _, item := range items {
		req, err := d2.ParsePermissionListItem(item)
		if err != nil {
			return nil, fmt.Errorf("2.x permission list: entry drift: %w", err)
		}
		if req != nil && req.ID == requestID {
			return req, nil
		}
	}
	return nil, fmt.Errorf("permission request %s is not pending (GET %s)", requestID, d2.PermissionListPath())
}

// inputRequestFromQuestionV2 flattens one parsed form into the
// platform's unified InputRequest — the same flattening the V1
// parsePendingQuestions performs (first field's question/header/
// options; the tool reference), field names through DialectV2's
// mapping (description→Question, title→Header).
func inputRequestFromQuestionV2(req *agent.QuestionRequest) session.InputRequest {
	ir := session.InputRequest{
		ID:        req.ID,
		SessionID: req.SessionID,
		Kind:      session.InputQuestion,
	}
	if len(req.Questions) > 0 {
		q := req.Questions[0]
		ir.Question = q.Question
		ir.Header = q.Header
		ir.Multiple = q.Multiple
		ir.Custom = q.Custom
		for _, o := range q.Options {
			ir.Options = append(ir.Options, session.InputOption{
				Label:       o.Label,
				Description: o.Description,
			})
		}
	}
	if req.Tool != nil {
		ir.Tool = &session.ToolRef{
			MessageID: req.Tool.MessageID,
			CallID:    req.Tool.CallID,
		}
	}
	return ir
}

// inputRequestFromPermissionV2 flattens one parsed permission request
// into the unified InputRequest (permission←action, patterns←
// resources, always←save — the internal names survive; the wire names
// changed).
func inputRequestFromPermissionV2(req *agent.PermissionRequest) session.InputRequest {
	ir := session.InputRequest{
		ID:         req.ID,
		SessionID:  req.SessionID,
		Kind:       session.InputPermission,
		Permission: req.Permission,
		Patterns:   req.Patterns,
		Always:     req.Always,
	}
	if req.Tool != nil {
		ir.Tool = &session.ToolRef{
			MessageID: req.Tool.MessageID,
			CallID:    req.Tool.CallID,
		}
	}
	return ir
}

// listPendingV2 is ListPending's 2.x arm: the global pending lists —
// GET /api/form (the question family) + GET /api/permission/request —
// through ParseAskListV2 + DialectV2's item parsers, flattened into
// the same unified InputRequest set the V1 arm answers. The error
// contract is the V1 arm's own: transport/status failure (other than
// 404) wraps ErrPendingUnavailable — the pending set is UNKNOWN,
// never an authoritative empty (PR #852 review C1); a 404 on a list
// route stays the documented authoritative empty (pkg/agent/adapter.go's
// ListPending contract — the V1 arm's 404 skip, carried across
// generations so route drift degrades identically on both).
func (a *Adapter) listPendingV2(ctx context.Context, c *Client, workspaceID, sessionID string) ([]session.InputRequest, error) {
	d2 := &DialectV2{}
	var out []session.InputRequest

	formBody, err := a.v2Get(ctx, c, d2.FormListPath())
	if err != nil {
		if v2StatusIs(err, http.StatusNotFound) {
			// 404 = the form family's route is not implemented on this
			// 2.x build — the documented authoritative empty. The body
			// is an error object and must not reach the array parser
			// (the V1 arm's own 404 posture).
		} else {
			a.logger.Warn("adapter ListPending (2.x): GET /api/form failed",
				zap.Error(err), zap.String("workspaceID", workspaceID), zap.String("sessionID", sessionID))
			return nil, fmt.Errorf("%w: GET /api/form: %v", ErrPendingUnavailable, err)
		}
	} else {
		formItems, ferr := ParseAskListV2(formBody)
		if ferr != nil {
			return nil, fmt.Errorf("%w: GET /api/form: %v", ErrPendingUnavailable, ferr)
		}
		for _, item := range formItems {
			req, perr := d2.ParseQuestionListItem(item)
			if perr != nil {
				return nil, fmt.Errorf("%w: GET /api/form entry drift: %v", ErrPendingUnavailable, perr)
			}
			if req == nil {
				continue
			}
			out = append(out, inputRequestFromQuestionV2(req))
		}
	}

	permBody, err := a.v2Get(ctx, c, d2.PermissionListPath())
	if err != nil {
		if v2StatusIs(err, http.StatusNotFound) {
			// 404 = the permission family's route is not implemented on
			// this 2.x build — the authoritative empty, same as above.
		} else {
			a.logger.Warn("adapter ListPending (2.x): GET /api/permission/request failed",
				zap.Error(err), zap.String("workspaceID", workspaceID), zap.String("sessionID", sessionID))
			return nil, fmt.Errorf("%w: GET /api/permission/request: %v", ErrPendingUnavailable, err)
		}
	} else {
		permItems, perr := ParseAskListV2(permBody)
		if perr != nil {
			return nil, fmt.Errorf("%w: GET /api/permission/request: %v", ErrPendingUnavailable, perr)
		}
		for _, item := range permItems {
			req, derr := d2.ParsePermissionListItem(item)
			if derr != nil {
				return nil, fmt.Errorf("%w: GET /api/permission/request entry drift: %v", ErrPendingUnavailable, derr)
			}
			if req == nil {
				continue
			}
			out = append(out, inputRequestFromPermissionV2(req))
		}
	}
	return out, nil
}

// answerQuestionV2 is AnswerQuestion's 2.x arm: the reply route is
// SESSION-scoped (POST /api/session/{sid}/form/{formID}/reply — V1's
// question surface was sessionless), so the arm resolves the form
// from the global pending list (ONE read gives both the session and
// the field keys), flattens the answer groups (the Act regime's own
// discipline — a silent Answers[1:] drop is data loss), builds the
// body through FormReplyBodyV2 ({answer: {fieldKey: value}} — ask_v2
// shared with agentd's fold wiring), and posts it.
func (a *Adapter) answerQuestionV2(ctx context.Context, c *Client, requestID string, answers [][]string) error {
	rawItem, form, err := a.pendingFormV2(ctx, c, requestID)
	if err != nil {
		return err
	}
	selections := make([]string, 0, len(answers))
	for _, group := range answers {
		selections = append(selections, group...)
	}
	body, berr := FormReplyBodyV2(rawItem, selections)
	if berr != nil {
		return berr
	}
	d2 := &DialectV2{}
	return a.v2Post(ctx, c, d2.FormReplyPath(form.SessionID, form.ID), body)
}

// replyPermissionV2 is ReplyPermission's 2.x arm: resolve the request
// from the global pending list (the reply route is session-scoped),
// then POST /api/session/{sid}/permission/{requestID}/reply with
// PermissionReplyBodyV2 — the `reply` key renamed `decision`, values
// identical ("once"|"always"|"reject"), the optional message on the
// same key (ask_v2's builder, shared with agentd).
func (a *Adapter) replyPermissionV2(ctx context.Context, c *Client, requestID, reply, message string) error {
	req, err := a.pendingPermissionV2(ctx, c, requestID)
	if err != nil {
		return err
	}
	d2 := &DialectV2{}
	return a.v2Post(ctx, c, d2.PermissionReplyPath(req.SessionID, requestID), PermissionReplyBodyV2(reply, message))
}

// rejectInputV2 is RejectInput's 2.x arm, the V1 prefix discipline
// re-based on the 2.x id vocabulary (frm_ = form, per_ = permission):
//   - a frm_ id (or an unprefixed one, probing in the V1 order):
//     resolve the form and DELETE it (DELETE
//     /api/session/{sid}/form/{formID} — the cancel route, the V1
//     question-reject's replacement);
//   - a per_ id: resolve the request and answer it with the reject
//     DECISION on the permission reply route;
//   - an unprefixed id whose form probe misses falls through to the
//     permission reply (the V1 probe order's parity).
func (a *Adapter) rejectInputV2(ctx context.Context, c *Client, requestID string) error {
	d2 := &DialectV2{}
	kind := d2.KindByPrefix(requestID)
	isQ := kind == "question"
	isP := kind == "permission"
	if isQ || !isP {
		_, form, err := a.pendingFormV2(ctx, c, requestID)
		if err == nil {
			return a.v2Delete(ctx, c, d2.FormCancelPath(form.SessionID, form.ID))
		}
		// The form probe missed. For a frm_-prefixed id that IS the
		// absence verdict (the ask is not pending); an unprefixed id
		// keeps probing the permission surface (the V1 order).
		if isQ {
			return fmt.Errorf("reject input %s: %w", requestID, err)
		}
	}
	req, err := a.pendingPermissionV2(ctx, c, requestID)
	if err != nil {
		return err
	}
	return a.v2Post(ctx, c, d2.PermissionReplyPath(req.SessionID, requestID), PermissionReplyBodyV2("reject", ""))
}

// streamV2 is Stream's 2.x arm: GET /api/event (the DialectV2 stream
// path — route knowledge is the dialect's, never a hand-rolled
// literal), the same data:-only framing and scanner bounds as the V1
// arm, the payload envelope translated by translateSSEEventV2 (the
// payload moved properties→data; the event taxonomy moved with it).
// The V1 GET /event against a 2.x pod answered the web-app HTML
// catch-all — a 200 that yields ZERO events, the silent zombie stream
// (the incident's quietest shape).
func (a *Adapter) streamV2(ctx context.Context, c *Client) (<-chan session.Event, error) {
	d2 := &DialectV2{}
	url := c.baseURL + d2.EventStreamPath()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, fmt.Errorf("build %s request: %w", d2.EventStreamPath(), err)
	}
	req.Header.Set("Accept", "text/event-stream")
	req.SetBasicAuth(agentd.AuthUsername, c.password)

	resp, err := c.httpClient.Do(req) //nolint:bodyclose // Body is closed by the goroutine via defer; closing here would break the stream
	if err != nil {
		return nil, fmt.Errorf("connect to %s: %w", d2.EventStreamPath(), err)
	}
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close() //nolint:errcheck,bodyclose // error path, best-effort close
		return nil, fmt.Errorf("%s returned %d", d2.EventStreamPath(), resp.StatusCode)
	}

	ch := make(chan session.Event, 32)
	go func() {
		defer resp.Body.Close() //nolint:errcheck
		defer close(ch)

		scanner := bufio.NewScanner(resp.Body)
		scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)
		// The 2.x compaction pair splits its id across the frames:
		// started carries inputID, ended carries only the summary
		// (live-probed 2026-12-18 on 2.4.5 — the wire's own shape).
		// The platform's contract renders ONE pair sharing the minted
		// id, so the ADAPTER completes the pair in order: the cursor
		// lives at the adapter's lifetime keyed by session (never a
		// subscription's — a mid-pair re-subscribe, the B6 reconnect
		// class, must still stamp the ended frame; the pi translator's
		// process-lifetime seq is the precedent).
		for scanner.Scan() {
			if ctx.Err() != nil {
				return
			}
			line := scanner.Bytes()
			if len(line) == 0 || line[0] != 'd' {
				continue // skip non-data lines (event:, id:, blank)
			}
			data := bytes.TrimPrefix(line, []byte("data: "))
			if len(data) == len(line) {
				continue // not a data line
			}

			evt, ok := translateSSEEventV2(data)
			if !ok {
				continue
			}
			if evt.Message != nil && evt.Message.Type == session.MessageCompaction {
				switch evt.Type {
				case session.EventMessageStart:
					a.rememberCompactionPairID(evt.SessionID, evt.MessageID)
				case session.EventMessageEnd:
					if evt.MessageID == "" {
						evt.MessageID = a.takeCompactionPairID(evt.SessionID)
						evt.Message.ID = evt.MessageID
					} else {
						a.takeCompactionPairID(evt.SessionID)
					}
				}
			}
			select {
			case ch <- evt:
			case <-ctx.Done():
				return
			}
		}
		if err := scanner.Err(); err != nil && ctx.Err() == nil {
			select {
			case ch <- session.Event{Type: session.EventError, Error: &session.Error{Message: err.Error()}}:
			case <-ctx.Done():
			}
		}
	}()

	return ch, nil
}

// rememberCompactionPairID records the started frame's minted id for
// the session's open compaction pair (the #2412 evidence fix — see
// streamV2's cursor comment). A started frame without an id records
// nothing: the pair stays unstampable, exactly as the wire rendered it.
func (a *Adapter) rememberCompactionPairID(sessionID, id string) {
	if id == "" {
		return
	}
	a.compactionMu.Lock()
	defer a.compactionMu.Unlock()
	if a.compactionPairIDs == nil {
		a.compactionPairIDs = make(map[string]string)
	}
	a.compactionPairIDs[sessionID] = id
}

// takeCompactionPairID pops the session's open compaction pair id
// ("" when none). The ended frame closes the pair — either it carried
// its own id and the memo is dropped, or the memo stamps the ended
// frame and the entry is consumed; either way nothing lingers past
// the pair's end.
func (a *Adapter) takeCompactionPairID(sessionID string) string {
	a.compactionMu.Lock()
	defer a.compactionMu.Unlock()
	id := a.compactionPairIDs[sessionID]
	delete(a.compactionPairIDs, sessionID)
	return id
}

// translateSSEEventV2 converts one 2.x SSE frame (the JSON after
// "data: ") to a session.Event. The 2.x envelope carries the payload
// under `data` (V1: `properties`), and the taxonomy renamed the
// load-bearing families:
//
//	session.status {busy/idle}  → session.execution.started | .succeeded | .failed | .interrupted
//	session.next.prompt.admitted/.prompted → session.inbox.enqueued / .delivered
//	message.part.delta          → session.text.delta
//	question.asked              → form.created (the ask family)
//	question.replied/.rejected  → form.replied / form.cancelled
//	permission.asked/.replied   → same names (field renames only)
//
// The mapping preserves the platform contract's outputs — the V1
// translator's event set, re-derived from the 2.x taxonomy — with the
// ask events parsed through DialectV2 (the same parsers agentd's fold
// wiring rides). Unknown types drop silently (the V1 translator's own
// contract).
func translateSSEEventV2(data []byte) (session.Event, bool) {
	var raw struct {
		Type string          `json:"type"`
		Data json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return session.Event{}, false
	}
	if raw.Type == "" {
		return session.Event{}, false
	}

	evt := session.Event{
		Type:      translateEventTypeV2(raw.Type),
		Timestamp: time.Now().UTC(),
	}
	if evt.Type == "" {
		return session.Event{}, false // unknown event type, drop
	}

	// Common fields from the data payload (V1 read them from
	// properties; the names survive).
	var props struct {
		SessionID string `json:"sessionID"`
		MessageID string `json:"messageID"`
		PartID    string `json:"partID"`
		Delta     string `json:"delta"`
		Error     string `json:"error"`
	}
	_ = json.Unmarshal(raw.Data, &props)
	evt.SessionID = props.SessionID
	evt.MessageID = props.MessageID
	evt.PartID = props.PartID
	evt.Delta = props.Delta

	// Turn lifecycle: the status derives from the event TYPE (the 2.x
	// vocabulary moved it off the payload).
	switch raw.Type {
	case "session.execution.started":
		evt.Status = session.StatusBusy
	case "session.execution.succeeded", "session.execution.interrupted":
		evt.Status = session.StatusIdle
	case "session.execution.failed":
		evt.Status = session.StatusError
	}

	// #2495: the session-record family's TITLE — the 2.x shapes' title
	// extraction (the pi's EventSessionUpdated{Title} pattern mirrored
	// on the opencode leg). session.updated carries the record itself
	// (flat — {sessionID, title, …}, the 2.4.5 capture's shape) or an
	// info wrapper, and session.renamed carries the minimal
	// {sessionID, title}. The title rides the contract event's Session
	// so the platform records sync live (the UX's session name — no
	// reload, the #2469 repaired plane).
	if evt.Type == session.EventSessionUpdated &&
		(raw.Type == "session.updated" || raw.Type == "session.renamed") {
		var rec struct {
			ID       string `json:"id"`
			Title    string `json:"title"`
			ParentID string `json:"parentID"`
			Info     *struct {
				ID       string `json:"id"`
				Title    string `json:"title"`
				ParentID string `json:"parentID"`
			} `json:"info"`
		}
		if json.Unmarshal(raw.Data, &rec) == nil {
			id, title, parentID := rec.ID, rec.Title, rec.ParentID
			if rec.Info != nil {
				id, title, parentID = rec.Info.ID, rec.Info.Title, rec.Info.ParentID
			}
			if title != "" {
				if id == "" {
					id = props.SessionID
				}
				if id != "" {
					evt.Session = &session.Session{ID: id, Title: title, ParentID: parentID}
					if evt.SessionID == "" {
						evt.SessionID = id
					}
				}
			}
		}
	}

	// The compaction pair: the 2.x frames ride the compaction record's
	// OWN id (started's inputID — live-probed 2026-12-18 on 2.4.5: the
	// same id the compact route's inbox item, the walked record, and
	// the ended frame share) — the started/completed pair the contract
	// renders (EventMessageStart/End over a MessageCompaction message
	// sharing one minted id; the B5 completion arms' observable pair).
	// The ended frame carries the final summary — the record's text.
	switch raw.Type {
	case "session.compaction.started", "session.compaction.ended":
		var cd struct {
			SessionID string `json:"sessionID"`
			InputID   string `json:"inputID"`
			Text      string `json:"text"`
		}
		if err := json.Unmarshal(raw.Data, &cd); err == nil {
			if cd.SessionID != "" {
				evt.SessionID = cd.SessionID
			}
			evt.MessageID = cd.InputID
			msg := &session.Message{ID: cd.InputID, Type: session.MessageCompaction}
			if raw.Type == "session.compaction.ended" && cd.Text != "" {
				msg.Parts = []session.Part{{Type: session.PartText, Text: cd.Text}}
			}
			evt.Message = msg
		}
	case "session.compaction.delta":
		// The delta's payload carries `text` (not `delta` — the
		// execution-family's field name): the summary's streaming
		// text.
		var cd struct {
			SessionID string `json:"sessionID"`
			Text      string `json:"text"`
		}
		if err := json.Unmarshal(raw.Data, &cd); err == nil {
			if cd.SessionID != "" {
				evt.SessionID = cd.SessionID
			}
			evt.Delta = cd.Text
		}
	}

	// Errors: the execution failure carries the reason.
	if props.Error != "" {
		evt.Error = &session.Error{Message: props.Error}
	}

	// Ask events via DialectV2 (the shared parsers).
	d2 := &DialectV2{}
	if d2.IsQuestionAsked(raw.Type) {
		req, err := d2.ParseQuestionRequest(raw.Type, raw.Data)
		if err == nil && req != nil {
			evt.Input = &session.InputRequest{
				ID:        req.ID,
				SessionID: req.SessionID,
				Kind:      session.InputQuestion,
			}
			if len(req.Questions) > 0 {
				q := req.Questions[0]
				evt.Input.Question = q.Question
				evt.Input.Header = q.Header
				evt.Input.Multiple = q.Multiple
				evt.Input.Custom = q.Custom
				for _, o := range q.Options {
					evt.Input.Options = append(evt.Input.Options, session.InputOption{
						Label:       o.Label,
						Description: o.Description,
					})
				}
			}
		}
	} else if d2.IsPermissionAsked(raw.Type) {
		req, err := d2.ParsePermissionRequest(raw.Type, raw.Data)
		if err == nil && req != nil {
			evt.Input = &session.InputRequest{
				ID:         req.ID,
				SessionID:  req.SessionID,
				Kind:       session.InputPermission,
				Permission: req.Permission,
				Patterns:   req.Patterns,
				Always:     req.Always,
			}
		}
	}

	return evt, true
}

// translateEventTypeV2 maps the 2.x event taxonomy onto the platform's
// session.Event types — the V1 translator's contract outputs,
// re-derived from the renamed families (the portEventPairs table in
// port_regression_test.go is the load-bearing inventory this mapping
// serves). Unknown types map to the empty string (dropped).
func translateEventTypeV2(t string) session.EventType {
	switch t {
	case "session.execution.started", "session.execution.succeeded", "session.execution.failed", "session.execution.interrupted":
		return session.EventSessionStatus
	case "session.usage.updated", "session.updated",
		// #2495: 2.x fires a title change as session.renamed ({sessionID,
		// title} — the 2.4.5 spec's bus taxonomy), never session.updated;
		// the title-bearing event must ride the same contract output or
		// the session names go stale on the 2.x fleet.
		"session.renamed":
		return session.EventSessionUpdated
	case "session.text.delta", "message.part.delta":
		return session.EventPartDelta
	case "session.inbox.enqueued":
		return session.EventMessageStart // admission = message lifecycle start (V1: session.next.prompt.admitted)
	case "session.inbox.delivered":
		return session.EventSessionStatus // promotion triggers a status check (V1: session.next.prompted)
	case "session.step.started", "session.text.started":
		return session.EventPartStart
	case "session.step.ended", "session.step.failed", "session.text.ended":
		return session.EventPartEnd
	case "session.compaction.started":
		// The 2.x compaction rides its OWN event family (live-probed
		// 2026-12-18 on 2.4.5: session.compaction.started → .delta →
		// .ended — NOT message.start/end over the record, the V1
		// shape). The pair maps onto the platform contract's
		// started/completed shape: EventMessageStart/End over a
		// MessageCompaction message sharing the record's minted id
		// (started's inputID — the walked record's id, the pair id the
		// B5 completion arms assert). The unmapped default would drop
		// the frames — the compaction invisible as an observable event
		// is the IC-5 shape the B5 suite exists to catch.
		return session.EventMessageStart
	case "session.compaction.ended":
		return session.EventMessageEnd
	case "session.compaction.delta":
		// The summary's streaming deltas are part activity (a
		// compaction IS a turn — the busy vocabulary's compacting
		// row): the part-delta family, coherent with the V1
		// translator's part-delta outputs.
		return session.EventPartDelta
	case "form.created":
		return session.EventInputRequest
	case "form.replied", "form.cancelled":
		return session.EventInputResolved
	case "permission.asked":
		return session.EventInputRequest
	case "permission.replied":
		return session.EventInputResolved
	case "session.error":
		return session.EventError
	default:
		return ""
	}
}
