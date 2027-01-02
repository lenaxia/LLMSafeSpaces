// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package opencode

// loopback.go — the in-pod tool seam: session/message surface methods on
// the contained Client. This is the ONLY place the agentd MCP tools'
// opencode wire knowledge lives (Rule 12: one seam, no scatter). The
// wire contract below is empirically validated against opencode 1.18.15
// on a live pod (2026-09-13) and pinned by loopback_test.go +
// loopback_integration_test.go; see docs/testing/agentd-mcp-tools-test-plan.md §2.
//
// Validated shapes:
//   - POST /session                     {title?}              → session JSON (id, ...)
//   - POST /session/{id}                {"title": t}          → 2xx
//   - DELETE /session/{id}                                    → 2xx
//   - POST /session/{id}/message        {messageID?, parts, model?} → {info, parts}
//     · parts: TextPartInput {type:"text", text} and FilePartInput
//       {type:"file", mime, filename, url:"data:<mime>;base64,..."} —
//       image bytes DO reach the model as attachments (live-proven).
//     · model: the OBJECT {modelID, providerID} — the string form 400s
//       (#909). Overrides the session default for THIS prompt only.
//     · Synchronous: returns the completed assistant message. A BUSY
//       session BLOCKS the call until its turn ends, then the message
//       delivers as the next turn (no 409; queue-at-boundary — proven
//       by TestLoopbackL2_BusyMessageDeliversAtBoundary). Callers must
//       never AWAIT a call to a session whose turn is waiting on them
//       (deadlock by construction); detached delivery is safe and is
//       how send_message works.
//   - POST /session/{id}/summarize      {providerID, modelID} → 200 "true"
//     · The working compact on 1.18.x (the V2 /api/.../compact is 503
//       "not available yet"). On a BUSY session it queues server-side
//       and completes at the turn boundary (live-proven: 200 after the
//       generation finished).
//   - GET  /session/status              → {sesID: {type:"busy"|"idle"|"retry"|"error"|"compacting"}} (retry/error/compacting = live turn activity per the lane-6 vocabulary, cmd/workspace-agentd/session_status_vocab.go; treat as busy)
//   - GET  /session/{id}/message?limit= → page + X-Next-Cursor header
//   - GET  /api/session/{id}/context    → {data: [{id,time,text,type}]}
//   - GET  /config/providers            → per-model limit.context +
//     capabilities.input.image (catalog)

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/lenaxia/llmsafespaces/pkg/agent"
	"github.com/lenaxia/llmsafespaces/pkg/agentd"
	"github.com/lenaxia/llmsafespaces/pkg/session"
	"github.com/lenaxia/llmsafespaces/pkg/types"
)

// SessionSummary is the canonical seam type (pkg/agent/seamclient.go)
// re-exported as an alias: the seam interface's types cannot live in
// either arm's package, and existing consumers of this package see
// zero churn.
type SessionSummary = agent.SessionSummary

// ImageAttachment is the canonical seam type, aliased (see
// SessionSummary).
type ImageAttachment = agent.ImageAttachment

// SendResult is the canonical seam type, aliased (see
// SessionSummary).
type SendResult = agent.SendResult

// ModelInfo is the canonical seam type, aliased (see
// SessionSummary).
type ModelInfo = agent.ModelInfo

// The opencode arm satisfies the harness seam interface — asserted
// HERE, at the arm, so signature drift breaks the build at the
// contained implementation, never at a call site.
var _ agent.SeamClient = (*Client)(nil)

// Compile-time observability assertion (#2192 Am. 10): the arm names
// itself for the statusz seam-routing block's mcp:seam-routed leg.
var _ agent.SeamArmReporter = (*Client)(nil)

// SeamArm reports this client's harness arm — the opencode arm (the
// #2192 mcp:seam-routed leg type-asserts it off the client the ONE
// selection point constructed; read-only, no I/O).
func (c *Client) SeamArm() string {
	return string(agent.AgentTypeOpenCode)
}

// ContractSessionList is the seam's lineage-facts read: the raw V1
// body parsed through the contract translator (the ONLY surface
// carrying ParentID, translate.go) — the parse lives inside the arm,
// not at the caller.
func (c *Client) ContractSessionList(ctx context.Context, workspaceID string) ([]session.Session, error) {
	raw, err := c.SessionListRaw(ctx)
	if err != nil {
		return nil, err
	}
	return ParseSessionListWire(raw, workspaceID)
}

// nonTextExcerptMaxRunes bounds SendResult.NonTextExcerpt: enough to
// recognize what the model emitted instead of text, never enough to
// leak a full completion into an error string.
const nonTextExcerptMaxRunes = 256

// sessionIDPattern pins what may be interpolated into a seam URL path:
// the agent's opaque IDs. Anything else (control chars, slashes, "..")
// is rejected before any request is built — a sessionID containing a
// control character otherwise makes the URL unparseable or path-injects
// (review finding, PR #1364 — the pre-existing pattern this seam
// widened).
var sessionIDPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,128}$`)

// validateSessionID guards every seam method that interpolates an ID
// into a path.
func validateSessionID(sessionID string) error {
	if !sessionIDPattern.MatchString(sessionID) {
		return fmt.Errorf("invalid session id %q", sessionID)
	}
	return nil
}

// SessionExists is the by-ID existence probe: GET /session/{id} — 2xx
// means the session exists, 404 means it does not (live-proven on the
// pinned 1.18.15: GET /session/{unknown} → 404 {"name":"NotFoundError"}),
// anything else is an error (indeterminate, never a silent false).
// Status-only by design: no body is parsed, so a corrupted 200 cannot
// turn existence into a phantom result. Used by send_message's origin
// validation (#1465) — by-ID beats session-LIST membership there: the
// #1452 bug class leaves routine sessions live and readable by ID
// while never appearing in the list.
func (c *Client) SessionExists(ctx context.Context, sessionID string) (bool, error) {
	if err := validateSessionID(sessionID); err != nil {
		return false, err
	}
	if c.isV2Server(ctx) {
		return c.sessionExistsV2(ctx, sessionID)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+"/session/"+sessionID, nil)
	if err != nil {
		return false, err
	}
	resp, err := c.do(req)
	if err != nil {
		return false, err
	}
	defer resp.Body.Close() //nolint:errcheck // best-effort drain
	switch {
	case resp.StatusCode < 300:
		return true, nil
	case resp.StatusCode == http.StatusNotFound:
		return false, nil
	default:
		return false, c.statusError("GET /session/"+sessionID, resp)
	}
}

// SessionCreate creates a session; title may be empty (omitted — the
// agent auto-titles).
func (c *Client) SessionCreate(ctx context.Context, title string) (string, error) {
	if c.isV2Server(ctx) {
		info, err := c.SessionCreateV2(ctx, title)
		if err != nil {
			return "", err
		}
		return info.ID, nil
	}
	body := map[string]any{}
	if title != "" {
		body["title"] = title
	}
	raw, err := json.Marshal(body)
	if err != nil {
		return "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+"/session", bytes.NewReader(raw))
	if err != nil {
		return "", err
	}
	resp, err := c.do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close() //nolint:errcheck // best-effort drain
	if resp.StatusCode >= 400 {
		return "", c.statusError("POST /session", resp)
	}
	var out struct {
		ID string `json:"id"`
	}
	if err := decodeStrict(io.LimitReader(resp.Body, 1<<20), &out); err != nil {
		return "", fmt.Errorf("cannot parse created session: decode: %w", err)
	}
	if out.ID == "" {
		return "", errors.New("cannot parse created session: response carried no id")
	}
	return out.ID, nil
}

// SessionRename sets a session's title. The verb is PATCH — POST is
// silently accepted and IGNORED by pinned opencode (live-proven
// 2026-09-13: POST /session/{id} returned 200 with the title unchanged;
// PATCH updates it immediately; the SDK's sessionUpdate is PATCH).
func (c *Client) SessionRename(ctx context.Context, sessionID, title string) error {
	if err := validateSessionID(sessionID); err != nil {
		return err
	}
	if c.isV2Server(ctx) {
		return c.SessionRenameV2(ctx, sessionID, title)
	}

	raw, err := json.Marshal(map[string]string{"title": title})
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPatch,
		fmt.Sprintf("%s/session/%s", c.baseURL, sessionID), bytes.NewReader(raw))
	if err != nil {
		return fmt.Errorf("PATCH /session/%s: build: %w", sessionID, err)
	}
	resp, err := c.do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close() //nolint:errcheck // best-effort drain
	if resp.StatusCode >= 400 {
		return c.sessionStatusError("PATCH /session/"+sessionID, resp)
	}
	return nil
}

// SessionDelete removes a session and its message history.
// Idempotent per the seam contract: a 404 (the session already gone)
// is success, not an error — the caller cannot distinguish "deleted
// just now" from "was already absent", and the #1470/#1882 existence
// contracts want exactly that verdict (#2176: the workflow executor's
// gone-mapping reads err == nil as gone).
func (c *Client) SessionDelete(ctx context.Context, sessionID string) error {
	if err := validateSessionID(sessionID); err != nil {
		return err
	}
	if c.isV2Server(ctx) {
		return c.SessionDeleteV2(ctx, sessionID)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodDelete,
		fmt.Sprintf("%s/session/%s", c.baseURL, sessionID), nil)
	if err != nil {
		return fmt.Errorf("DELETE /session/%s: build: %w", sessionID, err)
	}
	resp, err := c.do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close() //nolint:errcheck // best-effort drain
	if resp.StatusCode == http.StatusNotFound {
		// Already gone: the idempotent success verdict.
		return nil
	}
	if resp.StatusCode >= 400 {
		return c.statusError("DELETE /session/"+sessionID, resp)
	}
	return nil
}

// SplitModelRef splits a "provider/model" reference into the V1 override
// pair. First-segment routing (opencode's own rule — the adapter's
// modelOverride): "a/b/c" routes via "a" with model "b/c". A bare flat
// ID is unexpressible (opencode parses it as provider-with-empty-model)
// and is rejected before any wire call.
func SplitModelRef(model string) (providerID, modelID string, err error) {
	model = strings.TrimSpace(model)
	prov, id, ok := strings.Cut(model, "/")
	degenerate := !ok || prov == "" || id == "" ||
		strings.HasPrefix(id, "/") || strings.HasSuffix(id, "/") || strings.Contains(id, "//")
	if degenerate {
		// No concrete provider/model example here: this error is served
		// inside workspaces whose configured providers vary, and a
		// hardcoded example steers agents into names that 500 (#1598
		// ask 1). The caller's surface (agentd) points at list_models.
		return "", "", fmt.Errorf("model must be qualified as provider/model (e.g. \"provider-id/model-id\"), got %q", model)
	}
	return prov, id, nil
}

// SessionSend delivers one synchronous prompt (V1 POST /session/{id}/message)
// with an optional per-prompt model override ("provider/model", "" = session
// default) and optional image attachments rendered as file-part data URLs.
// Returns the completed assistant exchange.
//
// The caller MUST NOT target a session whose turn is waiting on this call
// (busy sessions block — see the file contract).
func (c *Client) SessionSend(ctx context.Context, sessionID, text, model string, images []ImageAttachment) (*SendResult, error) {
	if err := validateSessionID(sessionID); err != nil {
		return nil, err
	}
	if c.isV2Server(ctx) {
		return c.sessionSendV2(ctx, sessionID, text, model, images)
	}

	parts := make([]map[string]any, 0, len(images)+1)
	parts = append(parts, map[string]any{"type": "text", "text": text})
	for _, img := range images {
		parts = append(parts, map[string]any{
			"type":     "file",
			"mime":     img.MIME,
			"filename": img.Filename,
			"url":      "data:" + img.MIME + ";base64," + base64.StdEncoding.EncodeToString(img.Data),
		})
	}
	body := map[string]any{"parts": parts}
	if model != "" {
		providerID, modelID, err := SplitModelRef(model)
		if err != nil {
			return nil, err
		}
		// Object form only — the string form 400s on pinned opencode (#909).
		body["model"] = map[string]string{"modelID": modelID, "providerID": providerID}
	}
	raw, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost,
		fmt.Sprintf("%s/session/%s/message", c.baseURL, sessionID), bytes.NewReader(raw))
	if err != nil {
		return nil, fmt.Errorf("POST /session/%s/message: build: %w", sessionID, err)
	}
	resp, err := c.do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close() //nolint:errcheck // best-effort drain
	if resp.StatusCode >= 400 {
		return nil, c.sessionStatusError("POST /session/"+sessionID+"/message", resp)
	}
	var out struct {
		Info struct {
			ID      string `json:"id"`
			ModelID string `json:"modelID"`
		} `json:"info"`
		Parts []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"parts"`
	}
	if err := decodeStrict(io.LimitReader(resp.Body, 64<<20), &out); err != nil {
		return nil, fmt.Errorf("POST /session/%s/message: decode: %w", sessionID, err)
	}
	var texts []string
	var partTypes []string
	excerpt := ""
	for _, p := range out.Parts {
		partTypes = append(partTypes, p.Type)
		if p.Type == "text" {
			if p.Text != "" {
				texts = append(texts, p.Text)
			}
			continue
		}
		// First non-text part that carried text becomes the bounded
		// excerpt (reasoning-only completions are the #1598 ask-4
		// case: the model answered, just not in text parts).
		if excerpt == "" && p.Text != "" {
			excerpt = p.Text
		}
	}
	res := &SendResult{
		MessageID:      out.Info.ID,
		ModelID:        out.Info.ModelID,
		Text:           strings.Join(texts, "\n"),
		PartTypes:      partTypes,
		NonTextExcerpt: clipRunes(excerpt, nonTextExcerptMaxRunes),
	}
	return res, nil
}

// clipRunes returns s truncated to at most max runes (an ellipsis marks
// the cut), rune-safe for multi-byte content.
func clipRunes(s string, max int) string {
	if max <= 0 {
		return ""
	}
	runes := []rune(s)
	if len(runes) <= max {
		return s
	}
	return string(runes[:max]) + "…"
}

// SessionSendAgent delivers one workflow agent-node turn (#2176, the
// executor's synchronous send): the V1 POST /session/{id}/message with
// the dispatch's agentID and the execution-derived messageID dedupe key
// (#1327 — the pinned harness UPSERTS on a repeated msg_-prefixed id,
// bounding the transcript to one message per logical execution across
// the engine's retries). The wire body is BYTE-IDENTICAL to the
// pre-seam executor's fmt.Sprintf construction (field order and %q
// escaping included) — the workflow_dedupe pins assert those exact
// shapes.
//
// Text joining is the EXECUTOR's semantics (every text part joined
// with "\n", empty text parts included) — deliberately different from
// SessionSend's MCP semantics (empty text parts dropped); both pins
// hold because the join lives in the arm that owns its caller's
// contract.
//
// A 404 fails with agent.ErrSessionNotFound (the typed definitive
// verdict); any other status verdict is the typed HTTPStatusError. The
// CALLER's context is the only bound — see sendAgentTurn.
func (c *Client) SessionSendAgent(ctx context.Context, sessionID, text, agentName, dedupeKey string) (*agent.AgentTurn, error) {
	if err := validateSessionID(sessionID); err != nil {
		return nil, err
	}
	if c.isV2Server(ctx) {
		return c.sessionSendAgentV2(ctx, sessionID, text, agentName, dedupeKey)
	}

	var body string
	if dedupeKey != "" {
		body = fmt.Sprintf(`{"messageID":%q,"agentID":%q,"parts":[{"type":"text","text":%q}]}`, dedupeKey, agentName, text)
	} else {
		body = fmt.Sprintf(`{"agentID":%q,"parts":[{"type":"text","text":%q}]}`, agentName, text)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost,
		fmt.Sprintf("%s/session/%s/message", c.baseURL, sessionID),
		strings.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("POST /session/%s/message: build: %w", sessionID, err)
	}
	resp, err := c.sendAgentTurn(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close() //nolint:errcheck // best-effort drain

	if resp.StatusCode == http.StatusNotFound {
		// The session the executor addressed is GONE: the typed
		// definitive verdict (agent.ErrSessionNotFound), never a
		// generic status error the caller would misread.
		return nil, fmt.Errorf("POST /session/%s/message: %w", sessionID, agent.ErrSessionNotFound)
	}
	if resp.StatusCode >= 400 {
		return nil, c.statusError("POST /session/"+sessionID+"/message", resp)
	}

	// The executor's V1 parse (info.id/agent/tokens + parts), strictly
	// decoded — a drifted 200 must fail the node, never emit phantom
	// output (leg-10). TurnPart/TurnTokens keep the wire tags so the
	// executor's result map marshals byte-identically to the pre-seam
	// shape.
	var out struct {
		Info struct {
			ID     string           `json:"id"`
			Tokens agent.TurnTokens `json:"tokens"`
		} `json:"info"`
		Parts []agent.TurnPart `json:"parts"`
	}
	if err := decodeStrict(io.LimitReader(resp.Body, 64<<20), &out); err != nil {
		return nil, fmt.Errorf("cannot parse opencode response: decode: %w: %w", err, agent.ErrTurnUnparseable)
	}

	var texts []string
	for _, p := range out.Parts {
		if p.Type == "text" {
			texts = append(texts, p.Text)
		}
	}
	return &agent.AgentTurn{
		MessageID: out.Info.ID,
		Text:      strings.Join(texts, "\n"),
		Tokens:    &out.Info.Tokens,
		Parts:     out.Parts,
	}, nil
}

// sendAgentTurn stamps the shared credential and issues the request
// with the CALLER's context as the only bound: the loopback client's
// 10m default timeout would preempt the board-worker charter delivery
// (a 2h bound whose first turn legitimately outlives any default send
// cap) and agent nodes whose configured timeout exceeds the cap. The
// transport is the client's own (the keep-alives-off posture is a
// correctness finding, not a cap); a fresh http.Client per call
// carries no state beyond it.
func (c *Client) sendAgentTurn(req *http.Request) (*http.Response, error) {
	req.SetBasicAuth(agentd.AuthUsername, c.password)
	req.Header.Set("Content-Type", "application/json")
	tr := http.DefaultTransport
	if c.httpClient != nil && c.httpClient.Transport != nil {
		tr = c.httpClient.Transport
	}
	return (&http.Client{Transport: tr}).Do(req)
}

// AgentNames resolves opencode's live agent registry (GET /agent) —
// the A8 pre-validation source. An EMPTY set from a 200 is returned
// as-is: the pod-side caller (the agentd gate wrapper) is the one
// holding the "an empty registry is not a usable answer" ruling
// (agent_list_failed), because that ruling is about opencode's live
// answer, not the seam's shape.
func (c *Client) AgentNames(ctx context.Context) (map[string]struct{}, error) {
	if c.isV2Server(ctx) {
		return c.agentNamesV2(ctx)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+"/agent", nil)
	if err != nil {
		return nil, fmt.Errorf("GET /agent: build: %w", err)
	}
	resp, err := c.do(req)
	if err != nil {
		return nil, fmt.Errorf("opencode agent list: %w", err)
	}
	defer resp.Body.Close() //nolint:errcheck // best-effort drain
	if resp.StatusCode != http.StatusOK {
		return nil, &agent.HTTPStatusError{Op: "GET /agent", Status: resp.StatusCode}
	}
	var listing []struct {
		Name string `json:"name"`
	}
	if err := decodeStrict(io.LimitReader(resp.Body, 1<<20), &listing); err != nil {
		return nil, fmt.Errorf("cannot parse opencode agent list: %w", err)
	}
	names := make(map[string]struct{}, len(listing))
	for _, a := range listing {
		if a.Name != "" {
			names[a.Name] = struct{}{}
		}
	}
	return names, nil
}

// SessionCompactionCapable reports the arm's compaction verb: the V1
// summarize route exists (below) — compaction is supported.
func (c *Client) SessionCompactionCapable() bool { return true }

// SessionSummarize compacts a session's history via the working V1 route
// (POST /session/{id}/summarize). providerID/modelID select the
// summarizing model. On a busy session the request queues server-side
// and completes at the turn boundary (live-proven) — callers that must
// not block run this from a detached context.
func (c *Client) SessionSummarize(ctx context.Context, sessionID, providerID, modelID string) error {
	if err := validateSessionID(sessionID); err != nil {
		return err
	}
	if c.isV2Server(ctx) {
		return c.sessionSummarizeV2(ctx, sessionID, providerID, modelID)
	}

	raw, err := json.Marshal(map[string]string{"providerID": providerID, "modelID": modelID})
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost,
		fmt.Sprintf("%s/session/%s/summarize", c.baseURL, sessionID), bytes.NewReader(raw))
	if err != nil {
		return fmt.Errorf("POST /session/%s/summarize: build: %w", sessionID, err)
	}
	resp, err := c.do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close() //nolint:errcheck // best-effort drain
	if resp.StatusCode >= 400 {
		return c.sessionStatusError("POST /session/"+sessionID+"/summarize", resp)
	}
	return nil
}

// SessionList returns the typed session inventory (GET /session).
func (c *Client) SessionList(ctx context.Context) ([]SessionSummary, error) {
	if c.isV2Server(ctx) {
		return c.sessionListV2(ctx)
	}

	raw, err := c.SessionListRaw(ctx)
	if err != nil {
		return nil, err
	}
	var out []SessionSummary
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, fmt.Errorf("GET /session: decode: %w", err)
	}
	return out, nil
}

// SessionListRaw returns the unparsed GET /session body (the
// session_list tool passes it through verbatim — the raw shape is
// richer than the typed subset and is part of that tool's output
// contract).
func (c *Client) SessionListRaw(ctx context.Context) ([]byte, error) {
	if c.isV2Server(ctx) {
		return c.sessionListRawV2(ctx)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+"/session", nil)
	if err != nil {
		return nil, err
	}
	resp, err := c.do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close() //nolint:errcheck // best-effort drain
	if resp.StatusCode >= 400 {
		return nil, c.statusError("GET /session", resp)
	}
	return io.ReadAll(io.LimitReader(resp.Body, 4<<20))
}

// SessionMessagesRaw returns one page of the V1 message list plus the
// X-Next-Cursor continuation token ("" when exhausted).
func (c *Client) SessionMessagesRaw(ctx context.Context, sessionID string, limit int, cursor string) ([]byte, string, error) {
	if c.isV2Server(ctx) {
		return c.sessionMessagesRawV2(ctx, sessionID, limit, cursor)
	}

	if err := validateSessionID(sessionID); err != nil {
		return nil, "", err
	}

	url := fmt.Sprintf("%s/session/%s/message?limit=%d", c.baseURL, sessionID, limit)
	if cursor != "" {
		url += "&before=" + cursor
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, "", err
	}
	resp, err := c.do(req)
	if err != nil {
		return nil, "", err
	}
	defer resp.Body.Close() //nolint:errcheck // best-effort drain
	if resp.StatusCode >= 400 {
		return nil, "", c.sessionStatusError("GET /session/"+sessionID+"/message", resp)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		return nil, "", fmt.Errorf("GET /session/%s/message: read: %w", sessionID, err)
	}
	return body, resp.Header.Get("X-Next-Cursor"), nil
}

// SessionMessageCount walks the V1 message pagination (bounded) and
// returns the total message count. The bound keeps a pathological
// session from making the metadata call unbounded.
func (c *Client) SessionMessageCount(ctx context.Context, sessionID string) (int, error) {
	if c.isV2Server(ctx) {
		return c.sessionMessageCountV2(ctx, sessionID)
	}

	if err := validateSessionID(sessionID); err != nil {
		return 0, err
	}

	const pageSize = 500
	const maxPages = 40 // 20k messages ceiling
	total := 0
	cursor := ""
	for page := 0; page < maxPages; page++ {
		body, next, err := c.SessionMessagesRaw(ctx, sessionID, pageSize, cursor)
		if err != nil {
			return total, err
		}
		var msgs []json.RawMessage
		if err := json.Unmarshal(body, &msgs); err != nil {
			return total, fmt.Errorf("message page decode: %w", err)
		}
		total += len(msgs)
		if next == "" || len(msgs) < pageSize {
			return total, nil
		}
		cursor = next
	}
	return total, nil
}

// SessionContextCount returns how many messages are currently inside the
// session's context window (GET /api/session/{id}/context).
func (c *Client) SessionContextCount(ctx context.Context, sessionID string) (int, error) {
	if err := validateSessionID(sessionID); err != nil {
		return 0, err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet,
		fmt.Sprintf("%s/api/session/%s/context", c.baseURL, sessionID), nil)
	if err != nil {
		return 0, err
	}
	resp, err := c.do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close() //nolint:errcheck // best-effort drain
	if resp.StatusCode >= 400 {
		return 0, c.sessionStatusError("GET /api/session/"+sessionID+"/context", resp)
	}
	var out struct {
		Data []json.RawMessage `json:"data"`
	}
	if err := decodeStrict(io.LimitReader(resp.Body, 16<<20), &out); err != nil {
		return 0, fmt.Errorf("GET /api/session/%s/context: decode: %w", sessionID, err)
	}
	return len(out.Data), nil
}

// SessionPromptTokens returns the approximate live context usage in
// tokens: the most recent COMPLETED assistant step's input + cache.read
// + cache.write (the Epic 36 formula — what the next prompt will
// actually cost the window). 0 when no assistant turn exists yet.
//
// Mid-turn, the in-flight assistant message carries a ZEROED token
// stamp (real usage lands at step completion — live-proven 2026-09-14:
// busy sessions reported no context usage because the scan stopped at
// the placeholder). Zero-total stamps are skipped; a real completion
// always carries input > 0, so busy sessions report the last completed
// step — the honest "as of last step" number.
func (c *Client) SessionPromptTokens(ctx context.Context, sessionID string) int64 {
	if c.isV2Server(ctx) {
		return c.sessionPromptTokensV2(ctx, sessionID)
	}

	if validateSessionID(sessionID) != nil {
		return 0
	}

	body, _, err := c.SessionMessagesRaw(ctx, sessionID, 20, "")
	if err != nil {
		return 0
	}
	var msgs []struct {
		Info struct {
			Role   string `json:"role"`
			Tokens *struct {
				Input int64 `json:"input"`
				Cache struct {
					Read  int64 `json:"read"`
					Write int64 `json:"write"`
				} `json:"cache"`
			} `json:"tokens"`
		} `json:"info"`
	}
	if err := json.Unmarshal(body, &msgs); err != nil {
		return 0
	}
	for i := len(msgs) - 1; i >= 0; i-- {
		if msgs[i].Info.Role != "assistant" || msgs[i].Info.Tokens == nil {
			continue
		}
		if total := msgs[i].Info.Tokens.Input + msgs[i].Info.Tokens.Cache.Read + msgs[i].Info.Tokens.Cache.Write; total > 0 {
			return total
		}
	}
	return 0
}

// SessionModelRef resolves a session's current model, generation-
// dispatched: V1 — GET /session/{id} → model{id, providerID} (shape
// pinned by testdata/session_get_1_18_10.json); 2.x — the
// sessionModelRefV2 fold (the session row's model field — the apply's
// landing place — first, the transcript attribution as the floor).
// Returns nil when no surface carries a model (the honest absence the
// caller's verification refuses).
func (c *Client) SessionModelRef(ctx context.Context, sessionID string) (*session.ModelRef, error) {
	if err := validateSessionID(sessionID); err != nil {
		return nil, err
	}
	if c.isV2Server(ctx) {
		return c.sessionModelRefV2(ctx, sessionID)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+"/session/"+sessionID, nil)
	if err != nil {
		return nil, err
	}
	resp, err := c.do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close() //nolint:errcheck // best-effort drain
	if resp.StatusCode >= 400 {
		return nil, c.statusError("GET /session/"+sessionID, resp)
	}
	var s struct {
		Model *struct {
			ID         string `json:"id"`
			ProviderID string `json:"providerID"`
		} `json:"model"`
	}
	if err := decodeStrict(io.LimitReader(resp.Body, 1<<20), &s); err != nil {
		return nil, fmt.Errorf("GET /session/%s: decode: %w", sessionID, err)
	}
	if s.Model == nil || s.Model.ID == "" {
		return nil, nil
	}
	return &session.ModelRef{ID: s.Model.ID, Provider: s.Model.ProviderID}, nil
}

// SessionModelStamp is the seam's stamp read-back (design 0080 class
// 5): the session-model read (the SessionModelRef fold — V1: GET
// /session/{id}'s model object, shape pinned by
// testdata/session_get_1_18_10.json; 2.x: the session row's model
// field + the transcript floor, sessionModelRefV2) rendered in the
// seam's SessionModelRef wire shape. A session whose surfaces all
// answer no model gets (nil, nil) — the caller's stamp verification
// refuses it (the born-model-blind shape is a verdict, never a pass).
// The 2.x row surface is what makes the FRESH modeled spawn verifiable
// there: the apply lands on the row pre-charter, while the transcript
// is empty by construction (review round 0's finding).
func (c *Client) SessionModelStamp(ctx context.Context, sessionID string) (*agent.SessionModelRef, error) {
	m, err := c.SessionModelRef(ctx, sessionID)
	if err != nil || m == nil {
		return nil, err
	}
	return &agent.SessionModelRef{ID: m.ID, ProviderID: m.Provider}, nil
}

// SessionSetModel applies the model through the opencodeActor's pinned
// SwitchModel wire VERBATIM (sessionstate_wiring.go:1184 — the ≥ 1.18.15
// golden): POST /api/session/:id/model with {"model":{"id":…,
// "providerID":…}} — the providerID key, never the legacy "provider"
// key; a bare ref rides {"id":<flat>} (opencode resolves the provider).
// The route serves BOTH generations (the actor dispatches it
// unconditionally). A harness refusal surfaces the typed HTTP status
// verdict the caller renders as model_apply_failed.
func (c *Client) SessionSetModel(ctx context.Context, sessionID string, ref agent.ModelRefWire) error {
	if err := validateSessionID(sessionID); err != nil {
		return err
	}
	if ref.ID == "" {
		return fmt.Errorf("opencode model apply: empty model id")
	}
	wire := map[string]any{"id": ref.ID}
	if ref.Provider != "" {
		wire["providerID"] = ref.Provider
	}
	return c.postModel(ctx, sessionID, wire)
}

// ModelInfo resolves one model's catalog entry (GET /config/providers):
// its context-window limit and whether it accepts image input.
func (c *Client) ModelInfo(ctx context.Context, providerID, modelID string) (*ModelInfo, error) {
	if c.isV2Server(ctx) {
		catalog, err := c.modelCatalogV2(ctx)
		if err != nil {
			return nil, err
		}
		for p, models := range catalog {
			if providerID != "" && p != providerID {
				continue
			}
			if m, ok := models[modelID]; ok {
				mi := m
				return &mi, nil
			}
		}
		return nil, fmt.Errorf("model %q not found in the workspace catalog (provider %q)", modelID, providerID)
	}

	result, err := c.fetchConfigProviders(ctx)
	if err != nil {
		return nil, err
	}
	for _, p := range result.Providers {
		if providerID != "" && p.ID != providerID {
			continue
		}
		if m, ok := p.Models[modelID]; ok {
			return modelInfoFromCapabilities(m), nil
		}
	}
	return nil, fmt.Errorf("model %q not found in the workspace catalog (provider %q)", modelID, providerID)
}

// ModelCapabilities returns the whole capability catalog (GET
// /config/providers) indexed provider → model → ModelInfo in ONE wire
// call. list_models joins this with the /provider name catalog so
// vision capability rides model discovery (#1598 ask 2) without N
// per-model round-trips.
func (c *Client) ModelCapabilities(ctx context.Context) (map[string]map[string]ModelInfo, error) {
	if c.isV2Server(ctx) {
		return c.modelCatalogV2(ctx)
	}

	result, err := c.fetchConfigProviders(ctx)
	if err != nil {
		return nil, err
	}
	out := make(map[string]map[string]ModelInfo, len(result.Providers))
	for _, p := range result.Providers {
		models := make(map[string]ModelInfo, len(p.Models))
		for id, m := range p.Models {
			models[id] = *modelInfoFromCapabilities(m)
		}
		out[p.ID] = models
	}
	return out, nil
}

// fetchConfigProviders performs the GET /config/providers call and
// decodes the typed shape shared by ModelInfo and ModelCapabilities.
func (c *Client) fetchConfigProviders(ctx context.Context) (*configProvidersDoc, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+"/config/providers", nil)
	if err != nil {
		return nil, err
	}
	resp, err := c.do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close() //nolint:errcheck // best-effort drain
	if resp.StatusCode >= 400 {
		return nil, c.statusError("GET /config/providers", resp)
	}
	var result configProvidersDoc
	if err := decodeStrict(io.LimitReader(resp.Body, 32<<20), &result); err != nil {
		return nil, fmt.Errorf("GET /config/providers: decode: %w", err)
	}
	return &result, nil
}

// configProvidersDoc is the typed GET /config/providers response.
type configProvidersDoc struct {
	Providers []configProviderEntry `json:"providers"`
}

// configProviderEntry is one provider block; catalogModelEntry is its
// per-model value.
type configProviderEntry struct {
	ID     string                       `json:"id"`
	Models map[string]catalogModelEntry `json:"models"`
}

type catalogModelEntry struct {
	ID    string `json:"id"`
	Limit struct {
		Context int64 `json:"context"`
	} `json:"limit"`
	Capabilities *struct {
		// Attachment is the models.dev/config-declared attachment
		// capability — the ONLY signal a credential can set for a
		// custom-endpoint model (probe-verified 2026-10-05: config
		// `attachment` lands here; it cannot reach Input.Image).
		Attachment *bool `json:"attachment"`
		Input      *struct {
			Image *bool `json:"image"`
		} `json:"input"`
	} `json:"capabilities"`
}

// modelInfoFromCapabilities builds the tri-state ModelInfo from one
// catalog model entry.
//
// Partial capabilities blocks stay UNKNOWN: pointerized all the way
// down so "capabilities":{}, "input":{}, and "input":{"text":true}
// never flatten into known-false (#1307 review r1 finding 1 — the
// value struct made the repair strip images from possibly-vision
// models).
//
// Two independent signals, OR-merged: Input.Image (opencode's
// models.dev catalog merge — real for known models) and Attachment
// (the credential-declared capability — the only truthful signal for
// custom-endpoint models, whose models.dev entry doesn't exist and
// whose Input.Image is a synthesized false). Either signal present
// makes the capability KNOWN; either true makes it vision-capable.
func modelInfoFromCapabilities(m catalogModelEntry) *ModelInfo {
	info := &ModelInfo{ContextLimit: m.Limit.Context}
	var image, attachment *bool
	if m.Capabilities != nil {
		attachment = m.Capabilities.Attachment
		if m.Capabilities.Input != nil {
			image = m.Capabilities.Input.Image
		}
	}
	if image != nil || attachment != nil {
		info.ImageInputKnown = true
		info.ImageInput = (image != nil && *image) || (attachment != nil && *attachment)
	}
	return info
}

// do stamps the shared Basic credential and content type on every seam
// request — the §D1 gate every opencode endpoint enforces.
func (c *Client) do(req *http.Request) (*http.Response, error) {
	req.SetBasicAuth(agentd.AuthUsername, c.password)
	req.Header.Set("Content-Type", "application/json")
	return c.httpClient.Do(req)
}

// decodeStrict decodes exactly ONE JSON value from r and requires the
// stream to end there. A plain Decode silently accepts trailing bytes
// after the first value — the leg-10 wire-drift class (#1308: drifted
// or proxy-corrupted bytes riding a valid HTTP 200 parsing as a
// phantom success). Trailing whitespace (a final newline) stays
// acceptable.
func decodeStrict(r io.Reader, v any) error {
	dec := json.NewDecoder(r)
	if err := dec.Decode(v); err != nil {
		return err
	}
	if _, err := dec.Token(); err != io.EOF {
		if err != nil {
			return fmt.Errorf("trailing bytes after JSON value: %w", err)
		}
		return errors.New("trailing bytes after JSON value")
	}
	return nil
}

// statusError renders a non-2xx into the typed status verdict
// (agent.HTTPStatusError — wraps ErrHTTPStatus, carries the numeric
// status) with the route, status, and a bounded body excerpt
// (validation messages name the offending field — load-bearing for
// callers diagnosing wire drift).
func (c *Client) statusError(route string, resp *http.Response) error {
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	return &agent.HTTPStatusError{Op: route, Status: resp.StatusCode, Body: strings.TrimSpace(string(body))}
}

// sessionStatusError is statusError narrowed for SESSION-addressed
// routes (#2190): there — and only there — a 404 is the definitive
// not-found verdict, so it wraps agent.ErrSessionNotFound (the typed
// carrier agentd's isSessionNotFoundErr classifies via errors.Is,
// retiring the "status 404:" substring match). Callers' error text is
// byte-identical to the plain statusError verdict (the carrier
// delegates Error()); the V1 status marker survives alongside the
// verdict (ErrSessionNotFound's own contract). The boundary mirrors
// the adapter regime's httpSessionError discipline (#1340's
// 404-class-only rule): a list outage or a non-session route's 404
// (different meaning — pending gone, automation lookup miss) must
// NEVER carry the reap sentinel, so those keep statusError.
func (c *Client) sessionStatusError(route string, resp *http.Response) error {
	if resp.StatusCode == http.StatusNotFound {
		return &agent.SessionNotFoundError{Err: c.statusError(route, resp)}
	}
	return c.statusError(route, resp)
}

// seamDefaultTimeout bounds the seam's own requests when the caller supplies no
// deadline (the synchronous send inherits the caller's budget — a
// long generation is legitimate).
const seamDefaultTimeout = 10 * time.Minute

// NewLoopbackClient constructs a seam client for THIS pod's opencode.
// Keep-alive is deliberately disabled: the pinned opencode's server can
// silently drop idle pooled connections (live-debugged 2026-09-13 — a
// reused POST hangs forever on a ghost socket with no established
// connection and no FIN; fresh connections always complete). Loopback
// does not need reuse; correctness does.
// NewLoopbackClient builds the seam client for the pod's loopback
// opencode serve (keep-alives off — the loopback one-shot pattern).
// The optional opts land AFTER the transport defaults, so the pod
// wiring can pin the server generation (#2238:
// WithServerGeneration from the boot /api/info latch) while every
// existing two-arg caller is unchanged.
func NewLoopbackClient(baseURL, password string, opts ...Option) *Client {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.DisableKeepAlives = true
	args := []Option{WithHTTPClient(&http.Client{
		Timeout:   seamDefaultTimeout,
		Transport: transport,
	})}
	args = append(args, opts...)
	return NewClient(baseURL, password, nil, args...)
}

// AutomationResponse is the raw passthrough of one automation API call:
// status + body verbatim. The trigger/workflow shapes are the platform's
// evolving API contract (types/workflows.go) — the seam deliberately
// does NOT re-model them; agentd tools pass JSON through and surface
// errors verbatim so schema evolution needs no agentd change.
type AutomationResponse struct {
	Status int
	Body   string
}

// automationCall is the shared transport for every /internal/v1/automation
// route: SA-token bearer (the pod-identity surface), JSON body in, status
// + body out. Non-2xx returns the body as an error (the platform's error
// JSON names the invalid field — load-bearing for tool users).
func (c *Client) automationCall(ctx context.Context, method, path, saToken string, body []byte) (*AutomationResponse, error) {
	var rdr io.Reader
	if body != nil {
		rdr = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, rdr)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+saToken)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	out, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode >= 400 {
		// Typed (agent.HTTPStatusError) since #2190: the route keeps its
		// byte-exact text ("automation API %s %s: status %d: %s") — the
		// carrier renders the same string — while callers can classify
		// the definitive-rejection verdict with errors.Is instead of
		// grepping text. The not-found verdict itself is declared ONLY
		// by the session-addressed twins (sessionGoneVerdict below), so
		// a trigger/board lookup 404 stays unclassified.
		return nil, &agent.HTTPStatusError{
			Op:     fmt.Sprintf("automation API %s %s", method, path),
			Status: resp.StatusCode,
			Body:   strings.TrimSpace(string(out)),
		}
	}
	return &AutomationResponse{Status: resp.StatusCode, Body: string(out)}, nil
}

// TriggerList lists the owner's triggers (pod-identity resolved).
func (c *Client) TriggerList(ctx context.Context, saToken, workspaceID string) (*AutomationResponse, error) {
	return c.automationCall(ctx, http.MethodGet,
		fmt.Sprintf("/internal/v1/automation/triggers?workspaceID=%s", workspaceID), saToken, nil)
}

// TriggerCreate creates a trigger. Routine bodies are workspace-stamped
// to this pod's workspace (the automation scoping rule) UNLESS the body
// carries targetWorkspaceId (#1729) — that key passes through verbatim
// for the platform's owner-rights gate on the named target workspace.
func (c *Client) TriggerCreate(ctx context.Context, saToken, workspaceID string, trigger json.RawMessage) (*AutomationResponse, error) {
	body, err := withWorkspaceID(trigger, workspaceID)
	if err != nil {
		return nil, err
	}
	return c.automationCall(ctx, http.MethodPost, "/internal/v1/automation/triggers", saToken, body)
}

// TriggerGet fetches one trigger.
func (c *Client) TriggerGet(ctx context.Context, saToken, workspaceID, id string) (*AutomationResponse, error) {
	if err := validateAutomationID(id); err != nil {
		return nil, err
	}
	return c.automationCall(ctx, http.MethodGet,
		fmt.Sprintf("/internal/v1/automation/triggers/%s?workspaceID=%s", id, workspaceID), saToken, nil)
}

// TriggerUpdate partially updates one trigger (nil = keep existing).
// The workspace rides the query; the patch body stays pure caller
// content — no scoping fields are injected into it.
func (c *Client) TriggerUpdate(ctx context.Context, saToken, workspaceID, id string, patch json.RawMessage) (*AutomationResponse, error) {
	if err := validateAutomationID(id); err != nil {
		return nil, err
	}
	return c.automationCall(ctx, http.MethodPut,
		fmt.Sprintf("/internal/v1/automation/triggers/%s?workspaceID=%s", id, workspaceID), saToken, patch)
}

// TriggerDelete removes one trigger.
func (c *Client) TriggerDelete(ctx context.Context, saToken, workspaceID, id string) (*AutomationResponse, error) {
	if err := validateAutomationID(id); err != nil {
		return nil, err
	}
	return c.automationCall(ctx, http.MethodDelete,
		fmt.Sprintf("/internal/v1/automation/triggers/%s?workspaceID=%s", id, workspaceID), saToken, nil)
}

// --- Task Board worker seam (design 0067 §4.3c, #1701) ----------------------

// boardRefPattern guards board task references interpolated into
// automation URLs: tsk-… short ids (design 0066's charset, case-tolerant
// — resolution is case-insensitive server-side) and UUID task ids.
// Nothing that could shape the path (separators, queries, traversal,
// percent-encoding) survives the charset.
var boardRefPattern = regexp.MustCompile(`^[0-9A-Za-z-]{1,64}$`)

// validateBoardRef refuses a malformed board task reference pre-wire.
func validateBoardRef(ref string) error {
	if !boardRefPattern.MatchString(ref) {
		return fmt.Errorf("invalid board task reference %q (expected tsk-… short id or task UUID)", ref)
	}
	return nil
}

// BoardTaskGet is board_read's item form (#1701): the worker's view of
// one task — charter, criteria, blocked-by, lease — resolved
// WORKSPACE-scoped server-side from the pod identity (r1-S1).
func (c *Client) BoardTaskGet(ctx context.Context, saToken, workspaceID, taskRef string) (*AutomationResponse, error) {
	if err := validateBoardRef(taskRef); err != nil {
		return nil, err
	}
	return c.automationCall(ctx, http.MethodGet,
		fmt.Sprintf("/internal/v1/automation/board/tasks/%s?workspaceID=%s", taskRef, workspaceID), saToken, nil)
}

// BoardPresencePublish is the design-0073 lane-1 publication: agentd's
// presence loop POSTs one batch of session_presence rows plus the
// per-workspace channel heartbeat to /internal/v1/automation/board/presence
// (the pod-identity seam; the platform upserts and stamps published_at —
// the POST itself is the loop's attestation). Machine-to-machine: the
// caller composes the body; the seam stamps workspaceID like every
// board route and passes rows through verbatim.
func (c *Client) BoardPresencePublish(ctx context.Context, saToken, workspaceID string, body json.RawMessage) (*AutomationResponse, error) {
	stamped, err := withWorkspaceID(body, workspaceID)
	if err != nil {
		return nil, err
	}
	return c.automationCall(ctx, http.MethodPost, "/internal/v1/automation/board/presence", saToken, stamped)
}

// BoardGenerationUnhealthy is the empty-turn circuit breaker's report
// (2026-12-13 incident): agentd's breaker POSTs one trip report to
// /internal/v1/automation/board/generation-health when a claim-holder
// session's consecutive zero-part assistant turns cross the threshold
// — the platform parks the claim (pending_input origin
// provider_unhealthy) with the typed condition as the wait reason.
// Machine-to-machine: the caller composes the body; the seam stamps
// workspaceID like every board route.
func (c *Client) BoardGenerationUnhealthy(ctx context.Context, saToken, workspaceID string, body json.RawMessage) (*AutomationResponse, error) {
	stamped, err := withWorkspaceID(body, workspaceID)
	if err != nil {
		return nil, err
	}
	return c.automationCall(ctx, http.MethodPost, "/internal/v1/automation/board/generation-health", saToken, stamped)
}

// boardWorkerPost is the shared transport for the worker seam's three
// POST routes: caller body verbatim + the resolver-spelling workspace
// stamp (the in-body convention the seam's resolve() reads first).
func (c *Client) boardWorkerPost(ctx context.Context, saToken, workspaceID, path string, body json.RawMessage) (*AutomationResponse, error) {
	stamped, err := withWorkspaceID(body, workspaceID)
	if err != nil {
		return nil, err
	}
	return c.automationCall(ctx, http.MethodPost, path, saToken, stamped)
}

// BoardHeartbeat is board_heartbeat: the lease-nudge response channel —
// extends only on a row carrying a live nudge (no periodic discipline).
// Requires the task's live claim token; the platform arbitrates.
func (c *Client) BoardHeartbeat(ctx context.Context, saToken, workspaceID string, body json.RawMessage) (*AutomationResponse, error) {
	return c.boardWorkerPost(ctx, saToken, workspaceID, "/internal/v1/automation/board/tasks/heartbeat", body)
}

// BoardReportThrottle is board_report_throttle: the 429 path — requeue
// without attempt penalty + cooldown on the task and the project's
// slots. Requires the task's live claim token; the platform arbitrates.
func (c *Client) BoardReportThrottle(ctx context.Context, saToken, workspaceID string, body json.RawMessage) (*AutomationResponse, error) {
	return c.boardWorkerPost(ctx, saToken, workspaceID, "/internal/v1/automation/board/tasks/throttle", body)
}

// BoardMoveStage is board_move_stage (worker projection): token-guarded
// stage writes; the pending_input exit is refused on this surface (a
// delegated worker is not the human the exit exists for). The platform
// arbitrates every stage-machine guard.
func (c *Client) BoardMoveStage(ctx context.Context, saToken, workspaceID string, body json.RawMessage) (*AutomationResponse, error) {
	return c.boardWorkerPost(ctx, saToken, workspaceID, "/internal/v1/automation/board/tasks/move-stage", body)
}

// BoardWait is board_wait (claim-wait lifecycle): the typed-wait entry
// verb — waitOn 'user' (today's pending_input flag-op, plus dress) or
// 'event' (the declarative park; grammar validated at the engine's verb
// edge). Token-guarded on every arm; the platform arbitrates.
func (c *Client) BoardWait(ctx context.Context, saToken, workspaceID string, body json.RawMessage) (*AutomationResponse, error) {
	return c.boardWorkerPost(ctx, saToken, workspaceID, "/internal/v1/automation/board/tasks/wait", body)
}

// BoardRecordVerdict is board_record_verdict (#1947 — the verdict
// channel): the spawned reviewer persona's ONE authorized write, keyed
// to the in_review claim its charter carries. The platform arbitrates
// the agent-surface token guard.
func (c *Client) BoardRecordVerdict(ctx context.Context, saToken, workspaceID string, body json.RawMessage) (*AutomationResponse, error) {
	return c.boardWorkerPost(ctx, saToken, workspaceID, "/internal/v1/automation/board/tasks/verdict", body)
}

// BoardRecordWrapUpVerdict is board_record_wrapup_verdict (the epic
// wrap-up review's close): the wrap-up reviewer persona's engine-owned
// verb — pass completes the epic iff still drained, gaps holds it open
// via the ordinary drain predicate. Claim-token-guarded on every
// surface; the platform arbitrates every guard.
func (c *Client) BoardRecordWrapUpVerdict(ctx context.Context, saToken, workspaceID string, body json.RawMessage) (*AutomationResponse, error) {
	return c.boardWorkerPost(ctx, saToken, workspaceID, "/internal/v1/automation/board/tasks/wrapup-verdict", body)
}

// BoardSetCriteriaMet is the #1946 scoped grant's worker call: the
// reviewer persona records one criterion's met flag on its OWN claimed
// row (claim-token-guarded; persona provenance arbitrated at the
// engine — a task worker's identical call refuses there: no persona
// claim, no grant).
func (c *Client) BoardSetCriteriaMet(ctx context.Context, saToken, workspaceID string, body json.RawMessage) (*AutomationResponse, error) {
	return c.boardWorkerPost(ctx, saToken, workspaceID, "/internal/v1/automation/board/tasks/set-criteria-met", body)
}

// --- Task Board manager seam (#1747, design 0067 §4.3c as amended) -------------
//
// The manager half: the same pod-identity seam, the FULL manager set at
// project/epic/task level. Bodies carry caller content verbatim + the
// resolver stamps (workspaceID, sessionId); flags ride queries.

// boardManagerBody stamps the manager resolver fields onto a caller body.
func boardManagerBody(body json.RawMessage, workspaceID, sessionID string) (json.RawMessage, error) {
	stamped, err := withWorkspaceID(body, workspaceID)
	if err != nil {
		return nil, err
	}
	if sessionID == "" {
		return stamped, nil
	}
	var m map[string]any
	if err := json.Unmarshal(stamped, &m); err != nil {
		return nil, err
	}
	m["sessionId"] = sessionID
	return json.Marshal(m)
}

// boardManagerPost issues a stamped POST to the board seam.
func (c *Client) boardManagerPost(ctx context.Context, saToken, workspaceID, sessionID, path string, body json.RawMessage) (*AutomationResponse, error) {
	stamped, err := boardManagerBody(body, workspaceID, sessionID)
	if err != nil {
		return nil, err
	}
	return c.automationCall(ctx, http.MethodPost, path, saToken, stamped)
}

// BoardManagerListTasks is board_list (#1837 P2a): one project's
// tasks + the derived ready set, workspace-scoped (open to any
// in-workspace session — the #1747 §5 manager grant is repealed,
// ruling 2026-10-27 / tsk-copper-refectory-generates).
// Identity rides the query (a body-less GET) as audit attribution.
func (c *Client) BoardManagerListTasks(ctx context.Context, saToken, workspaceID, sessionID, projectID, stage, failed string) (*AutomationResponse, error) {
	if err := validateBoardRef(projectID); err != nil {
		return nil, err
	}
	q := url.Values{}
	q.Set("workspaceID", workspaceID)
	if sessionID != "" {
		q.Set("sessionId", sessionID)
	}
	if stage != "" {
		q.Set("stage", stage)
	}
	if failed != "" {
		q.Set("failed", failed)
	}
	return c.automationCall(ctx, http.MethodGet,
		"/internal/v1/automation/board/projects/"+projectID+"/tasks?"+q.Encode(), saToken, nil)
}

// BoardManagerListProjects is board_list_projects (#2309, design 0078
// §2): the agent seam's project listing — the closed scope enum rides
// the query (the caller's resolved arm; the dispatch stamps "workspace"
// for the default arm when the tool arg is absent). Identity rides the
// query (a body-less GET) as audit attribution — the
// BoardManagerListTasks wire shape.
func (c *Client) BoardManagerListProjects(ctx context.Context, saToken, workspaceID, sessionID, scope string) (*AutomationResponse, error) {
	q := url.Values{}
	q.Set("workspaceID", workspaceID)
	if sessionID != "" {
		q.Set("sessionId", sessionID)
	}
	if scope != "" {
		q.Set("scope", scope)
	}
	return c.automationCall(ctx, http.MethodGet,
		"/internal/v1/automation/board/projects?"+q.Encode(), saToken, nil)
}

// BoardManagerHealth is board_health (#1837 P2a): the workspace's
// board health snapshot, manager-gated.
func (c *Client) BoardManagerHealth(ctx context.Context, saToken, workspaceID, sessionID string) (*AutomationResponse, error) {
	q := url.Values{}
	q.Set("workspaceID", workspaceID)
	if sessionID != "" {
		q.Set("sessionId", sessionID)
	}
	return c.automationCall(ctx, http.MethodGet,
		"/internal/v1/automation/board/health?"+q.Encode(), saToken, nil)
}

// BoardSubscribe is subscribe_board (design 0076 §9): arm one
// board-entity watch edge. The caller's RESOLVED session id is the
// subscriber — stamped onto the wire body (boardManagerPost's
// resolver discipline); {entity (wire kind), entityId, events?} ride
// verbatim; the platform's §4 guards own admission (entity exists,
// not terminal, closed vocabulary, cap 32, idempotent upsert).
func (c *Client) BoardSubscribe(ctx context.Context, saToken, workspaceID, sessionID string, body json.RawMessage) (*AutomationResponse, error) {
	return c.boardManagerPost(ctx, saToken, workspaceID, sessionID,
		"/internal/v1/automation/board/subscriptions", body)
}

// BoardUnsubscribe is unsubscribe_board's wire leg (design 0076 §9):
// the entity-addressed DELETE — the wire kind + entity ref + the
// resolved subscriber ride the QUERY (the BoardRemoveDependency
// shape, one wire call); idempotent (the platform's absent-edge arm
// answers {"status":"not_subscribed"}).
func (c *Client) BoardUnsubscribe(ctx context.Context, saToken, workspaceID, sessionID, entity, entityID string) (*AutomationResponse, error) {
	if err := validateBoardRef(entityID); err != nil {
		return nil, err
	}
	q := url.Values{}
	q.Set("workspaceID", workspaceID)
	if sessionID != "" {
		q.Set("sessionId", sessionID)
	}
	q.Set("entity", entity)
	q.Set("entityId", entityID)
	return c.automationCall(ctx, http.MethodDelete,
		"/internal/v1/automation/board/subscriptions?"+q.Encode(), saToken, nil)
}

// BoardListSubscriptions is the extended list_subscriptions' board
// consult (design 0076 §9): the caller's resolved session id rides
// the query (the BoardManagerListTasks wire shape) — one bounded
// consult, the agentd merges its local session registry with the
// response's board edges.
func (c *Client) BoardListSubscriptions(ctx context.Context, saToken, workspaceID, sessionID string) (*AutomationResponse, error) {
	q := url.Values{}
	q.Set("workspaceID", workspaceID)
	if sessionID != "" {
		q.Set("sessionId", sessionID)
	}
	return c.automationCall(ctx, http.MethodGet,
		"/internal/v1/automation/board/subscriptions?"+q.Encode(), saToken, nil)
}

// BoardGetConfig is board_get_config: the source-annotated config
// view at either tier — no projectId (the user tier's board-wide
// defaults) or one project's merged view. A READ, open to any
// in-workspace session (the #1747 §5 repeal); identity rides the
// query as audit attribution (board_list's body-less GET pattern).
func (c *Client) BoardGetConfig(ctx context.Context, saToken, workspaceID, sessionID, projectID string) (*AutomationResponse, error) {
	if projectID != "" {
		if err := validateBoardRef(projectID); err != nil {
			return nil, err
		}
	}
	q := url.Values{}
	q.Set("workspaceID", workspaceID)
	if sessionID != "" {
		q.Set("sessionId", sessionID)
	}
	if projectID != "" {
		q.Set("projectId", projectID)
	}
	return c.automationCall(ctx, http.MethodGet,
		"/internal/v1/automation/board/config?"+q.Encode(), saToken, nil)
}

// BoardSetConfig is board_set_config: the tier-selected REPLACE write.
// The body carries {tier, projectId?, <config keys verbatim>} — the
// config payload rode a workspace file to the dispatch (design 0070's
// configFile discipline); here it is stamped and passed through. The
// platform validates; agentd re-models nothing.
func (c *Client) BoardSetConfig(ctx context.Context, saToken, workspaceID, sessionID string, body json.RawMessage) (*AutomationResponse, error) {
	stamped, err := boardManagerBody(body, workspaceID, sessionID)
	if err != nil {
		return nil, err
	}
	return c.automationCall(ctx, http.MethodPut, "/internal/v1/automation/board/config", saToken, stamped)
}

// BoardManagerProjectAction serves the project lifecycle verbs
// (archive/unarchive/pause/resume).
func (c *Client) BoardManagerProjectAction(ctx context.Context, saToken, workspaceID, sessionID, projectID, verb string) (*AutomationResponse, error) {
	if err := validateBoardRef(projectID); err != nil {
		return nil, err
	}
	return c.boardManagerPost(ctx, saToken, workspaceID, sessionID,
		fmt.Sprintf("/internal/v1/automation/board/projects/%s/%s", projectID, verb), json.RawMessage(`{}`))
}

// BoardAdoptProject rebinds an orphaned board into THIS pod's own
// workspace — the destination is STAMPED platform-side from the pod
// identity (the BoardCreateProject discipline), so the wire body
// carries only the optional requestId.
func (c *Client) BoardAdoptProject(ctx context.Context, saToken, workspaceID, sessionID, projectID string, body json.RawMessage) (*AutomationResponse, error) {
	if err := validateBoardRef(projectID); err != nil {
		return nil, err
	}
	return c.boardManagerPost(ctx, saToken, workspaceID, sessionID,
		fmt.Sprintf("/internal/v1/automation/board/projects/%s/adopt", projectID), body)
}

// BoardCreateProject creates a board targeting THIS pod's workspace.
func (c *Client) BoardCreateProject(ctx context.Context, saToken, workspaceID, sessionID string, body json.RawMessage) (*AutomationResponse, error) {
	return c.boardManagerPost(ctx, saToken, workspaceID, sessionID, "/internal/v1/automation/board/projects", body)
}

// BoardUpdateProject patches a project.
func (c *Client) BoardUpdateProject(ctx context.Context, saToken, workspaceID, sessionID, projectID string, body json.RawMessage) (*AutomationResponse, error) {
	if err := validateBoardRef(projectID); err != nil {
		return nil, err
	}
	stamped, err := boardManagerBody(body, workspaceID, sessionID)
	if err != nil {
		return nil, err
	}
	return c.automationCall(ctx, http.MethodPatch,
		fmt.Sprintf("/internal/v1/automation/board/projects/%s", projectID), saToken, stamped)
}

// BoardCreateEpic creates a draft epic in a project.
func (c *Client) BoardCreateEpic(ctx context.Context, saToken, workspaceID, sessionID, projectID string, body json.RawMessage) (*AutomationResponse, error) {
	if err := validateBoardRef(projectID); err != nil {
		return nil, err
	}
	return c.boardManagerPost(ctx, saToken, workspaceID, sessionID,
		fmt.Sprintf("/internal/v1/automation/board/projects/%s/epics", projectID), body)
}

// BoardImportPlan materializes (or dry-run validates) a full plan.
func (c *Client) BoardImportPlan(ctx context.Context, saToken, workspaceID, sessionID, projectID string, body json.RawMessage) (*AutomationResponse, error) {
	if err := validateBoardRef(projectID); err != nil {
		return nil, err
	}
	return c.boardManagerPost(ctx, saToken, workspaceID, sessionID,
		fmt.Sprintf("/internal/v1/automation/board/projects/%s/import-plan", projectID), body)
}

// BoardUpdateEpic patches an epic.
func (c *Client) BoardUpdateEpic(ctx context.Context, saToken, workspaceID, sessionID, epicID string, body json.RawMessage) (*AutomationResponse, error) {
	if err := validateBoardRef(epicID); err != nil {
		return nil, err
	}
	stamped, err := boardManagerBody(body, workspaceID, sessionID)
	if err != nil {
		return nil, err
	}
	return c.automationCall(ctx, http.MethodPatch,
		fmt.Sprintf("/internal/v1/automation/board/epics/%s", epicID), saToken, stamped)
}

// BoardManagerEpicAction serves the epic lifecycle verbs
// (activate/pause/archive/unarchive).
func (c *Client) BoardManagerEpicAction(ctx context.Context, saToken, workspaceID, sessionID, epicID, verb string, body json.RawMessage) (*AutomationResponse, error) {
	if err := validateBoardRef(epicID); err != nil {
		return nil, err
	}
	if len(body) == 0 {
		body = json.RawMessage(`{}`)
	}
	return c.boardManagerPost(ctx, saToken, workspaceID, sessionID,
		fmt.Sprintf("/internal/v1/automation/board/epics/%s/%s", epicID, verb), body)
}

// BoardDeleteEpic cascades destructively (force rides the query).
func (c *Client) BoardDeleteEpic(ctx context.Context, saToken, workspaceID, sessionID, epicID string, force bool) (*AutomationResponse, error) {
	if err := validateBoardRef(epicID); err != nil {
		return nil, err
	}
	q := fmt.Sprintf("?workspaceID=%s", workspaceID)
	if force {
		q += "&force=true"
	}
	if sessionID != "" {
		q += "&sessionId=" + url.QueryEscape(sessionID)
	}
	return c.automationCall(ctx, http.MethodDelete,
		fmt.Sprintf("/internal/v1/automation/board/epics/%s%s", epicID, q), saToken, nil)
}

// BoardCreateTask creates a backlog task (inline dependsOn allowed).
func (c *Client) BoardCreateTask(ctx context.Context, saToken, workspaceID, sessionID, epicID string, body json.RawMessage) (*AutomationResponse, error) {
	if err := validateBoardRef(epicID); err != nil {
		return nil, err
	}
	return c.boardManagerPost(ctx, saToken, workspaceID, sessionID,
		fmt.Sprintf("/internal/v1/automation/board/epics/%s/tasks", epicID), body)
}

// BoardUpdateTask patches a task.
func (c *Client) BoardUpdateTask(ctx context.Context, saToken, workspaceID, sessionID, taskID string, body json.RawMessage) (*AutomationResponse, error) {
	if err := validateBoardRef(taskID); err != nil {
		return nil, err
	}
	stamped, err := boardManagerBody(body, workspaceID, sessionID)
	if err != nil {
		return nil, err
	}
	return c.automationCall(ctx, http.MethodPatch,
		fmt.Sprintf("/internal/v1/automation/board/tasks/%s", taskID), saToken, stamped)
}

// BoardManagerTaskAction serves the task pause/resume verbs.
func (c *Client) BoardManagerTaskAction(ctx context.Context, saToken, workspaceID, sessionID, taskID, verb string) (*AutomationResponse, error) {
	if err := validateBoardRef(taskID); err != nil {
		return nil, err
	}
	return c.boardManagerPost(ctx, saToken, workspaceID, sessionID,
		fmt.Sprintf("/internal/v1/automation/board/tasks/%s/%s", taskID, verb), json.RawMessage(`{}`))
}

// BoardResumeTask is the task resume verb with its wire body (the
// requestId and the explicit rerun lever past the merged-PR hold).
func (c *Client) BoardResumeTask(ctx context.Context, saToken, workspaceID, sessionID, taskID string, body json.RawMessage) (*AutomationResponse, error) {
	if err := validateBoardRef(taskID); err != nil {
		return nil, err
	}
	return c.boardManagerPost(ctx, saToken, workspaceID, sessionID,
		fmt.Sprintf("/internal/v1/automation/board/tasks/%s/resume", taskID), body)
}

// BoardRearmTask is the attempts-exhaustion re-pool (#1832 WS3).
func (c *Client) BoardRearmTask(ctx context.Context, saToken, workspaceID, sessionID, taskID string, body json.RawMessage) (*AutomationResponse, error) {
	if err := validateBoardRef(taskID); err != nil {
		return nil, err
	}
	return c.boardManagerPost(ctx, saToken, workspaceID, sessionID,
		fmt.Sprintf("/internal/v1/automation/board/tasks/%s/rearm", taskID), body)
}

// BoardDeposeTask is S5's DEPOSED directive: depose a LAPSED claim,
// recording the salvage pointer (branch/PR/state) on the row.
func (c *Client) BoardDeposeTask(ctx context.Context, saToken, workspaceID, sessionID, taskID string, body json.RawMessage) (*AutomationResponse, error) {
	if err := validateBoardRef(taskID); err != nil {
		return nil, err
	}
	return c.boardManagerPost(ctx, saToken, workspaceID, sessionID,
		fmt.Sprintf("/internal/v1/automation/board/tasks/%s/depose", taskID), body)
}

// BoardManagerMoveStage is the manager-grade stage move (#1832 WS2):
// the manager route's path — any in-workspace session (the #1747 §5
// gate is repealed, ruling 2026-10-27 / tsk-copper-refectory-generates)
// — same canonical MoveStage, manager-grade agent surface,
// session-attributed audit.
func (c *Client) BoardManagerMoveStage(ctx context.Context, saToken, workspaceID, sessionID, taskID string, body json.RawMessage) (*AutomationResponse, error) {
	if err := validateBoardRef(taskID); err != nil {
		return nil, err
	}
	return c.boardManagerPost(ctx, saToken, workspaceID, sessionID,
		fmt.Sprintf("/internal/v1/automation/board/tasks/%s/move-stage", taskID), body)
}

// BoardManagerMoveStageBulk is #1836's bulk complete on the manager
// seam: one shared target stage across a batch, per-item result array
// (the single move's bulk twin; the bulk CLAIM variant deliberately
// does not exist here — task_start is owner-surface only).
func (c *Client) BoardManagerMoveStageBulk(ctx context.Context, saToken, workspaceID, sessionID string, body json.RawMessage) (*AutomationResponse, error) {
	return c.boardManagerPost(ctx, saToken, workspaceID, sessionID,
		"/internal/v1/automation/board/tasks/move-stage-bulk", body)
}

// BoardManagerDeleteTasksBulk is #1836's sibling bulk delete on the
// manager seam: the delete_task(s) batch, ONE shared reconnect flag,
// per-item result array (board_delete_story's batch twin — delete IS a
// manager action; the bulk CLAIM stays owner-surface only).
func (c *Client) BoardManagerDeleteTasksBulk(ctx context.Context, saToken, workspaceID, sessionID string, body json.RawMessage) (*AutomationResponse, error) {
	return c.boardManagerPost(ctx, saToken, workspaceID, sessionID,
		"/internal/v1/automation/board/tasks/delete-bulk", body)
}

// BoardDeleteTask destructively removes a task (reconnect rides the query).
func (c *Client) BoardDeleteTask(ctx context.Context, saToken, workspaceID, sessionID, taskID string, reconnect bool) (*AutomationResponse, error) {
	if err := validateBoardRef(taskID); err != nil {
		return nil, err
	}
	q := fmt.Sprintf("?workspaceID=%s", workspaceID)
	if reconnect {
		q += "&reconnect=true"
	}
	if sessionID != "" {
		q += "&sessionId=" + url.QueryEscape(sessionID)
	}
	return c.automationCall(ctx, http.MethodDelete,
		fmt.Sprintf("/internal/v1/automation/board/tasks/%s%s", taskID, q), saToken, nil)
}

// BoardAddDependency adds one dependency edge.
func (c *Client) BoardAddDependency(ctx context.Context, saToken, workspaceID, sessionID, taskID string, body json.RawMessage) (*AutomationResponse, error) {
	if err := validateBoardRef(taskID); err != nil {
		return nil, err
	}
	return c.boardManagerPost(ctx, saToken, workspaceID, sessionID,
		fmt.Sprintf("/internal/v1/automation/board/tasks/%s/dependencies", taskID), body)
}

// BoardRemoveDependency removes one dependency edge (DELETE; the
// resolver stamps ride the query).
func (c *Client) BoardRemoveDependency(ctx context.Context, saToken, workspaceID, sessionID, taskID, dependsOnID string) (*AutomationResponse, error) {
	if err := validateBoardRef(taskID); err != nil {
		return nil, err
	}
	if err := validateBoardRef(dependsOnID); err != nil {
		return nil, err
	}
	q := fmt.Sprintf("?workspaceID=%s", workspaceID)
	if sessionID != "" {
		q += "&sessionId=" + url.QueryEscape(sessionID)
	}
	return c.automationCall(ctx, http.MethodDelete,
		fmt.Sprintf("/internal/v1/automation/board/tasks/%s/dependencies/%s%s", taskID, dependsOnID, q), saToken, nil)
}

// BoardResourcePressure pushes the pod's resource-pressure sample
// (#1747 round 3 backpressure telemetry).
func (c *Client) BoardResourcePressure(ctx context.Context, saToken, workspaceID string, body json.RawMessage) (*AutomationResponse, error) {
	return c.boardWorkerPost(ctx, saToken, workspaceID, "/internal/v1/automation/board/resource-pressure", body)
}

// sessionGoneVerdict declares the platform-index not-found verdict on
// the session-addressed automation twins (SessionArchive /
// PlatformSessionDelete): their 404 means the platform's index lookup
// missed the id — the id-typo verdict agentd's archive/delete tools
// classify to append the #1663 near-miss clause (#1836: absence ≡
// miss ≡ foreign, all three surface identically). Every other
// automation 404 keeps its untyped verdict (a trigger/board lookup
// miss is not a session verdict).
func sessionGoneVerdict(err error) error {
	var se *agent.HTTPStatusError
	if errors.As(err, &se) && se.Status == http.StatusNotFound {
		return &agent.SessionNotFoundError{Err: err}
	}
	return err
}

// sessionTombstonedVerdict classifies the session-register 410 whose body
// carries reason "tombstoned" as types.ErrSessionTombstoned (the HTTP
// status error stays reachable through errors.As). Every other failure
// is returned unchanged.
func sessionTombstonedVerdict(err error) error {
	var se *agent.HTTPStatusError
	if !errors.As(err, &se) || se.Status != http.StatusGone {
		return err
	}
	var body struct {
		Reason string `json:"reason"`
	}
	if json.Unmarshal([]byte(se.Body), &body) != nil || body.Reason != "tombstoned" {
		return err
	}
	return fmt.Errorf("%w: %w", types.ErrSessionTombstoned, err)
}

// SessionArchive sets the platform-level archived marker on one session
// of this pod's workspace (#1627) via the pod-identity internal API.
func (c *Client) SessionArchive(ctx context.Context, saToken, workspaceID, sessionID string, archived bool) error {
	return c.SessionArchiveWithDecision(ctx, saToken, workspaceID, sessionID, archived, OrchestratorDecision{})
}

// OrchestratorDecision is the delete/archive caller's choice when the
// session is the workspace orchestrator (tsk-junior-henna-wounds): the
// role moves to Successor first, or a fresh orchestrator is provisioned
// first (Replace = "fresh"). Empty for ordinary sessions.
type OrchestratorDecision struct {
	Successor string
	Replace   string
}

func (d OrchestratorDecision) apply(body map[string]any) {
	if d.Successor != "" {
		body["successor"] = d.Successor
	}
	if d.Replace != "" {
		body["replace"] = d.Replace
	}
}

// SessionArchiveWithDecision is SessionArchive carrying the
// orchestrator decision.
func (c *Client) SessionArchiveWithDecision(ctx context.Context, saToken, workspaceID, sessionID string, archived bool, d OrchestratorDecision) error {
	req := map[string]any{
		"workspaceID": workspaceID,
		"sessionID":   sessionID,
		"archived":    archived,
	}
	d.apply(req)
	body, err := json.Marshal(req)
	if err != nil {
		return err
	}
	_, err = c.automationCall(ctx, http.MethodPost, "/internal/v1/session-archive", saToken, body)
	return sessionGoneVerdict(err)
}

// PlatformSessionDelete hard-deletes one session of this pod's
// workspace on BOTH sides (agent store + platform index) via the
// pod-identity internal API — the same flow the REST DELETE rides.
// (Client.SessionDelete is the LOCAL agent-side seam delete.)
func (c *Client) PlatformSessionDelete(ctx context.Context, saToken, workspaceID, sessionID string) error {
	return c.PlatformSessionDeleteWithDecision(ctx, saToken, workspaceID, sessionID, OrchestratorDecision{})
}

// PlatformSessionDeleteWithDecision is PlatformSessionDelete carrying the
// orchestrator decision.
func (c *Client) PlatformSessionDeleteWithDecision(ctx context.Context, saToken, workspaceID, sessionID string, d OrchestratorDecision) error {
	req := map[string]any{
		"workspaceID": workspaceID,
		"sessionID":   sessionID,
	}
	d.apply(req)
	body, err := json.Marshal(req)
	if err != nil {
		return err
	}
	_, err = c.automationCall(ctx, http.MethodPost, "/internal/v1/session-delete", saToken, body)
	return sessionGoneVerdict(err)
}

// SessionOrchestratorGet reads the workspace orchestrator pointer; with
// callerSessionID set the reply's "you" says whether the caller is it.
func (c *Client) SessionOrchestratorGet(ctx context.Context, saToken, workspaceID, callerSessionID string) (*AutomationResponse, error) {
	q := url.Values{}
	q.Set("workspaceID", workspaceID)
	if callerSessionID != "" {
		q.Set("callerSessionID", callerSessionID)
	}
	return c.automationCall(ctx, http.MethodGet, "/internal/v1/session-orchestrator?"+q.Encode(), saToken, nil)
}

// SessionOrchestratorSet moves the workspace orchestrator pointer to
// sessionID (session_set_orchestrator). Only the current orchestrator
// session may move it from inside the pod.
func (c *Client) SessionOrchestratorSet(ctx context.Context, saToken, workspaceID, sessionID, expected, callerSessionID string) (*AutomationResponse, error) {
	body, err := json.Marshal(map[string]string{
		"workspaceID":     workspaceID,
		"sessionID":       sessionID,
		"expected":        expected,
		"callerSessionID": callerSessionID,
	})
	if err != nil {
		return nil, err
	}
	return c.automationCall(ctx, http.MethodPost, "/internal/v1/session-orchestrator", saToken, body)
}

// SessionArchivedSet returns the archived session IDs of this pod's
// workspace (#1627) — the session_metadata annotation source.
func (c *Client) SessionArchivedSet(ctx context.Context, saToken, workspaceID string) ([]string, error) {
	res, err := c.automationCall(ctx, http.MethodGet,
		fmt.Sprintf("/internal/v1/session-archived?workspaceID=%s", workspaceID), saToken, nil)
	if err != nil {
		return nil, err
	}
	var out struct {
		Archived []string `json:"archived"`
	}
	if err := json.Unmarshal([]byte(res.Body), &out); err != nil {
		return nil, err
	}
	return out.Archived, nil
}

// SessionShortIDEntry is one row of the platform's short-id registry
// (design 0066 §4.3): the durable API DB is the only place a short id
// is born; agentd replicates.
type SessionShortIDEntry struct {
	SessionID string `json:"sessionID"`
	ShortID   string `json:"shortID"`
}

// SessionShortIDRegistry pulls the workspace's full short-id registry —
// the agentd replica's boot + on-miss fill (GET /internal/v1/session-
// registry, pod-identity auth).
func (c *Client) SessionShortIDRegistry(ctx context.Context, saToken, workspaceID string) ([]SessionShortIDEntry, error) {
	res, err := c.automationCall(ctx, http.MethodGet,
		fmt.Sprintf("/internal/v1/session-registry?workspaceID=%s", workspaceID), saToken, nil)
	if err != nil {
		return nil, err
	}
	var out struct {
		Sessions []SessionShortIDEntry `json:"sessions"`
	}
	if err := json.Unmarshal([]byte(res.Body), &out); err != nil {
		return nil, err
	}
	return out.Sessions, nil
}

// RegisterSessionShortID asks the control plane to register one session
// (mint-and-persist, idempotent — the single mint owner is the API's
// registration seam) and returns its short id. agentd NEVER mints.
//
// A session the platform deleted answers 410 {"reason":"tombstoned"};
// that verdict is returned wrapping types.ErrSessionTombstoned (the
// refusal is final — callers must drop the id, not retry it).
func (c *Client) RegisterSessionShortID(ctx context.Context, saToken, workspaceID, sessionID string) (string, error) {
	body, err := json.Marshal(map[string]string{
		"workspaceID": workspaceID,
		"sessionID":   sessionID,
	})
	if err != nil {
		return "", err
	}
	res, err := c.automationCall(ctx, http.MethodPost, "/internal/v1/session-register", saToken, body)
	if err != nil {
		return "", sessionTombstonedVerdict(err)
	}
	var out struct {
		ShortID string `json:"shortID"`
	}
	if err := json.Unmarshal([]byte(res.Body), &out); err != nil {
		return "", err
	}
	return out.ShortID, nil
}

// TriggerFires lists a trigger's fire audit rows — the debugging gold:
// per-fire status, error payloads, and the consecutive-failure trail.
func (c *Client) TriggerFires(ctx context.Context, saToken, workspaceID, id string) (*AutomationResponse, error) {
	if err := validateAutomationID(id); err != nil {
		return nil, err
	}
	return c.automationCall(ctx, http.MethodGet,
		fmt.Sprintf("/internal/v1/automation/triggers/%s/fires?workspaceID=%s", id, workspaceID), saToken, nil)
}

// TriggerRotateWebhookSecret rotates a webhook trigger's HMAC secret;
// the response {webhookSecret, webhookUrl} surfaces verbatim — the
// owner's credential delivered to the owner's agent.
func (c *Client) TriggerRotateWebhookSecret(ctx context.Context, saToken, workspaceID, id string) (*AutomationResponse, error) {
	if err := validateAutomationID(id); err != nil {
		return nil, err
	}
	return c.automationCall(ctx, http.MethodPost,
		fmt.Sprintf("/internal/v1/automation/triggers/%s/rotate-secret?workspaceID=%s", id, workspaceID), saToken, nil)
}

// WorkflowList lists the owner's workflows.
func (c *Client) WorkflowList(ctx context.Context, saToken, workspaceID string) (*AutomationResponse, error) {
	return c.automationCall(ctx, http.MethodGet,
		fmt.Sprintf("/internal/v1/automation/workflows?workspaceID=%s", workspaceID), saToken, nil)
}

// WorkflowCreate creates a workflow (spec passed through verbatim).
func (c *Client) WorkflowCreate(ctx context.Context, saToken, workspaceID string, workflow json.RawMessage) (*AutomationResponse, error) {
	body, err := withWorkspaceID(workflow, workspaceID)
	if err != nil {
		return nil, err
	}
	return c.automationCall(ctx, http.MethodPost, "/internal/v1/automation/workflows", saToken, body)
}

// WorkflowGet fetches one workflow.
func (c *Client) WorkflowGet(ctx context.Context, saToken, workspaceID, id string) (*AutomationResponse, error) {
	if err := validateAutomationID(id); err != nil {
		return nil, err
	}
	return c.automationCall(ctx, http.MethodGet,
		fmt.Sprintf("/internal/v1/automation/workflows/%s?workspaceID=%s", id, workspaceID), saToken, nil)
}

// WorkflowUpdate partially updates one workflow. The workspace rides
// the query; the patch body stays pure.
func (c *Client) WorkflowUpdate(ctx context.Context, saToken, workspaceID, id string, patch json.RawMessage) (*AutomationResponse, error) {
	if err := validateAutomationID(id); err != nil {
		return nil, err
	}
	return c.automationCall(ctx, http.MethodPut,
		fmt.Sprintf("/internal/v1/automation/workflows/%s?workspaceID=%s", id, workspaceID), saToken, patch)
}

// WorkflowDelete removes one workflow.
func (c *Client) WorkflowDelete(ctx context.Context, saToken, workspaceID, id string) (*AutomationResponse, error) {
	if err := validateAutomationID(id); err != nil {
		return nil, err
	}
	return c.automationCall(ctx, http.MethodDelete,
		fmt.Sprintf("/internal/v1/automation/workflows/%s?workspaceID=%s", id, workspaceID), saToken, nil)
}

// WorkflowRun starts a manual run (the test loop's fire button). The
// body is CreateWorkflowRunRequest{input} — the run-input object, NOT a
// bare passthrough (the delegated handler binds this shape).
func (c *Client) WorkflowRun(ctx context.Context, saToken, workspaceID, id string, input json.RawMessage) (*AutomationResponse, error) {
	if err := validateAutomationID(id); err != nil {
		return nil, err
	}
	if len(input) == 0 {
		input = json.RawMessage("{}")
	}
	body, err := json.Marshal(map[string]json.RawMessage{"input": input})
	if err != nil {
		return nil, err
	}
	return c.automationCall(ctx, http.MethodPost,
		fmt.Sprintf("/internal/v1/automation/workflows/%s/runs?workspaceID=%s", id, workspaceID), saToken, body)
}

// WorkflowRuns lists a workflow's run history (statuses + error codes).
func (c *Client) WorkflowRuns(ctx context.Context, saToken, workspaceID, id string) (*AutomationResponse, error) {
	if err := validateAutomationID(id); err != nil {
		return nil, err
	}
	return c.automationCall(ctx, http.MethodGet,
		fmt.Sprintf("/internal/v1/automation/workflows/%s/runs?workspaceID=%s", id, workspaceID), saToken, nil)
}

// automationIDPattern guards interpolation into automation URLs: the
// platform's UUID IDs (uuid.New().String() — lowercase hex + dashes).
var automationIDPattern = regexp.MustCompile(`^[a-f0-9][a-f0-9-]{0,63}$`)

func validateAutomationID(id string) error {
	if !automationIDPattern.MatchString(id) {
		return fmt.Errorf("invalid automation id %q", id)
	}
	return nil
}

// withWorkspaceID merges workspaceID into a JSON object body (the
// resolver requires it in-body on every automation call).
func withWorkspaceID(raw json.RawMessage, workspaceID string) ([]byte, error) {
	var body map[string]any
	if err := json.Unmarshal(raw, &body); err != nil {
		return nil, fmt.Errorf("body must be a JSON object: %w", err)
	}
	// Drop any caller-supplied workspace scoping first — the SA-derived
	// workspace is the only truth (the API side re-stamps the DTO
	// spelling for the delegated handler).
	delete(body, "workspaceId")
	body["workspaceID"] = workspaceID
	return json.Marshal(body)
}
