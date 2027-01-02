// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package opencode

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	neturl "net/url"
	"strings"
	"time"

	"github.com/lenaxia/llmsafespaces/pkg/agent"
	"github.com/lenaxia/llmsafespaces/pkg/agentd"
	"github.com/lenaxia/llmsafespaces/pkg/session"
)

// The loopback seam's V2 arms (the 2.4.5 port, #2234). Every seam
// method in loopback.go dispatches here when the server-generation
// probe says 2.x; the V1 bodies are untouched (LEG 3). Wire shapes are
// pinned by the spike fixtures and the spec — see
// docs/migration/opencode-2.4.5-port-spike.md.
//
// The load-bearing semantic translation: V1's synchronous
// POST /session/{id}/message (blocks until the turn completes, returns
// the assistant exchange) becomes prompt + WAIT on 2.x — the inbox
// admits immediately and the turn runs asynchronously. The seam
// contract (a synchronous send returning the completed exchange) is
// PRESERVED by awaiting the turn's terminal message over the message
// store (poll, ctx-bounded), anchored on the inbox item's id.

// isV2Server is the seam dispatch's generation verdict: a constant.
// opencode 1.x is unsupported (owner decision 2026-12-31) — a 1.x
// binary is refused at startup (agentd) and at resolve (the API's
// /api/info read), so every client speaks the 2.x HttpApi.
func (c *Client) isV2Server(context.Context) bool {
	return true
}

// v2TurnResult is the awaited terminal state of one 2.x turn.
type v2TurnResult struct {
	// final is the turn's terminal assistant message (finish set). nil
	// when the turn ended without assistant output (model-resolve
	// failure, interrupt before first token).
	final *V2Message
	// idleOutcome is the idle item's outcome ("succeeded" |
	// "failed" | "interrupted") — the turn-end record.
	idleOutcome string
	// idleError is the idle item's own failure record (a "failed"
	// outcome carries the provider's reason there on 2.5.1).
	idleError *V2MessageError
}

// awaitTurnEndV2 blocks until the turn anchored on anchorID (the inbox
// item's id — the user message of THIS send) reaches its terminal
// state, then returns it. The message list is descending; the anchor
// bounds the walk (everything newer than the anchor belongs to the
// turn). Poll interval 250ms; the caller's context is the only bound
// (the sendAgent charter discipline).
func (c *Client) awaitTurnEndV2(ctx context.Context, sessionID, anchorID string) (*v2TurnResult, error) {
	if anchorID == "" {
		return nil, fmt.Errorf("awaitTurnEndV2: no anchor id")
	}
	for {
		msgs, err := c.MessagesV2(ctx, sessionID)
		if err == nil {
			res := &v2TurnResult{}
			for i := range msgs {
				m := &msgs[i]
				if m.ID == anchorID {
					break // the anchor: everything above is this turn
				}
				switch m.Type {
				case "assistant":
					if m.Finish != "" && m.Finish != "tool-calls" && res.final == nil {
						res.final = m
					}
				case "idle":
					if res.idleOutcome == "" {
						res.idleOutcome = m.Outcome
						res.idleError = m.Error
					}
				case "compaction", "system", "synthetic":
					// turn-scoped records; not terminal signals
				}
				if res.final != nil {
					break
				}
			}
			if res.final != nil {
				return res, nil
			}
			if res.idleOutcome != "" {
				// The turn ended WITHOUT a terminal assistant message:
				// resolve failure or a pre-first-token interrupt. The
				// idle outcome is the verdict.
				return res, nil
			}
		}
		select {
		case <-ctx.Done():
			return nil, fmt.Errorf("session %s: turn did not complete before context end: %w", sessionID, ctx.Err())
		case <-time.After(250 * time.Millisecond):
		}
	}
}

// sendResultFromV2Message renders the seam's SendResult from one 2.x
// assistant message. SessionSend's MCP join semantics: text parts
// joined with "\n" with EMPTY parts dropped; PartTypes in wire order;
// NonTextExcerpt = first non-text part carrying text (bounded), the
// #1598 ask-4 diagnostics.
func sendResultFromV2Message(m *V2Message) *SendResult {
	res := &SendResult{
		MessageID: m.ID,
	}
	if m.Model != nil {
		res.ModelID = m.Model.ID
	}
	var texts []string
	excerpt := ""
	for _, p := range m.Content {
		res.PartTypes = append(res.PartTypes, p.Type)
		if p.Type == "text" {
			if p.Text != "" {
				texts = append(texts, p.Text)
			}
			continue
		}
		if excerpt == "" {
			excerpt = partTextV2(&p)
		}
	}
	res.Text = strings.Join(texts, "\n")
	res.NonTextExcerpt = clipRunes(excerpt, nonTextExcerptMaxRunes)
	return res
}

// partTextV2 extracts the text a non-text part carries (tool parts
// keep their result/error text inside state.content).
func partTextV2(p *V2ContentPart) string {
	if p.State == nil {
		return p.Text
	}
	var b strings.Builder
	for _, c := range p.State.Content {
		b.WriteString(c.Text)
	}
	return b.String()
}

// agentTurnFromV2Message renders the executor's AgentTurn from one
// 2.x assistant message. The executor's join semantics: every TEXT
// part joined, empty parts INCLUDED (the parity rule — deliberately
// different from SessionSend's). Tokens: the 2.x accounting has no
// total; Total is input+output (the V1 provider total's arithmetic).
// Parts: the wire-order {type, text} parity — tool parts surface
// their state.content text.
func agentTurnFromV2Message(m *V2Message) *agent.AgentTurn {
	turn := &agent.AgentTurn{
		MessageID: m.ID,
	}
	if m.Model != nil {
		turn.ModelID = m.Model.ID
	}
	var texts []string
	for _, p := range m.Content {
		if p.Type == "text" {
			texts = append(texts, p.Text)
			turn.Parts = append(turn.Parts, agent.TurnPart{Type: p.Type, Text: p.Text})
			continue
		}
		turn.Parts = append(turn.Parts, agent.TurnPart{Type: p.Type, Text: partTextV2(&p)})
	}
	turn.Text = strings.Join(texts, "\n")
	if m.Tokens != nil {
		turn.Tokens = &agent.TurnTokens{
			Input:  int(m.Tokens.Input),
			Output: int(m.Tokens.Output),
			Total:  int(m.Tokens.Input + m.Tokens.Output),
		}
	}
	return turn
}

// sessionSendV2 is SessionSend's 2.x arm: model override → session
// model route (the ONLY 2.x model-selection mechanism; the per-prompt
// override does not exist), images → the prompt's files[] (data:
// URLs, the FileAttachment contract), prompt with steer delivery,
// then await the turn and render SendResult from the terminal message.
func (c *Client) sessionSendV2(ctx context.Context, sessionID, text, model string, images []ImageAttachment) (*SendResult, error) {
	if model != "" {
		providerID, modelID, err := SplitModelRef(model)
		if err != nil {
			return nil, err
		}
		if err := c.postModel(ctx, sessionID, modelRefID{ID: modelID, ProviderID: providerID}); err != nil {
			return nil, fmt.Errorf("session model set before send (2.x has no per-prompt override): %w", err)
		}
	}
	body := map[string]any{"text": text, "delivery": string(V2DeliverySteer)}
	if len(images) > 0 {
		files := make([]map[string]string, 0, len(images))
		for _, img := range images {
			files = append(files, map[string]string{
				"uri":  "data:" + img.MIME + ";base64," + base64.StdEncoding.EncodeToString(img.Data),
				"name": img.Filename,
			})
		}
		body["files"] = files
	}
	raw, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}
	inbox, err := c.promptRawV2(ctx, sessionID, raw)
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
	return sendResultFromV2Message(res.final), nil
}

// sessionSendAgentV2 is SessionSendAgent's 2.x arm. Two semantic
// deltas, both forced by the wire:
//   - the dedupe key (#1327, msg_-prefixed) maps onto the prompt's
//     idempotency id — the retry-bounding contract is native on 2.x;
//   - the V1 per-message agentID routing does not exist: the prompt's
//     agents[] is only an @-mention. Routing is the session-agent
//     route (POST /api/session/{sid}/agent), which is STICKY — the
//     arm sets it before every agent turn so consecutive node sends
//     each address their agent (the executor's per-node agents).
func (c *Client) sessionSendAgentV2(ctx context.Context, sessionID, text, agentName, dedupeKey string) (*agent.AgentTurn, error) {
	if agentName != "" {
		payload, err := json.Marshal(map[string]string{"agent": agentName})
		if err != nil {
			return nil, err
		}
		if err := c.doV2(ctx, http.MethodPost, c.baseURL+"/api/session/"+sessionID+"/agent", payload, nil); err != nil {
			return nil, fmt.Errorf("session agent set (the 2.x routing mechanism): %w", err)
		}
	}
	body := map[string]any{"text": text, "delivery": string(V2DeliverySteer)}
	if dedupeKey != "" {
		if !strings.HasPrefix(dedupeKey, "msg_") {
			return nil, fmt.Errorf("dedupe key %q is not msg_-prefixed — the 2.x prompt id requires the msg_ form (#1327)", dedupeKey)
		}
		body["id"] = dedupeKey
	}
	raw, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}
	inbox, err := c.promptRawV2(ctx, sessionID, raw)
	if err != nil {
		return nil, err
	}
	res, err := c.awaitTurnEndV2(ctx, sessionID, inbox.ID)
	if err != nil {
		return nil, err
	}
	if res.final == nil {
		return nil, fmt.Errorf("POST /api/session/%s/prompt (2.x): turn ended without assistant output (outcome %s): %w", sessionID, res.idleOutcome, agent.ErrTurnUnparseable)
	}
	return agentTurnFromV2Message(res.final), nil
}

// promptRawV2 POSTs a pre-marshaled 2.x prompt body and returns the
// inbox item (shared by send/sendAgent/summarize arms). The verdicts
// keep the SeamClient.SessionSendAgent contract (the V1 arm's): a 404
// wraps agent.ErrSessionNotFound, any other status verdict is the
// typed agent.HTTPStatusError (the executor renders its frozen
// "opencode returned %d" retry lexicon from the number), and a 200
// the arm cannot strictly decode wraps agent.ErrTurnUnparseable.
func (c *Client) promptRawV2(ctx context.Context, sessionID string, body []byte) (*InboxItemV2, error) {
	op := "POST /api/session/" + sessionID + "/prompt (2.x)"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+"/api/session/"+sessionID+"/prompt", strings.NewReader(string(body)))
	if err != nil {
		return nil, fmt.Errorf("%s: build: %w", op, err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.SetBasicAuth(agentd.AuthUsername, c.password)
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", op, err)
	}
	defer func() { _, _ = io.Copy(io.Discard, resp.Body); _ = resp.Body.Close() }()
	if resp.StatusCode == http.StatusNotFound {
		return nil, fmt.Errorf("%s: %w", op, agent.ErrSessionNotFound)
	}
	if resp.StatusCode == http.StatusConflict {
		return nil, fmt.Errorf("%s: inbox id conflict (409)", op)
	}
	if resp.StatusCode >= 400 {
		errBody, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return nil, &agent.HTTPStatusError{Op: op, Status: resp.StatusCode, Body: strings.TrimSpace(string(errBody))}
	}
	var envelope struct {
		Data InboxItemV2 `json:"data"`
	}
	if err := decodeStrict(io.LimitReader(resp.Body, 64<<10), &envelope); err != nil {
		return nil, fmt.Errorf("decode %s response: %w: %w", op, err, agent.ErrTurnUnparseable)
	}
	if envelope.Data.ID == "" {
		return nil, fmt.Errorf("%s: response carried no inbox id: %w", op, agent.ErrTurnUnparseable)
	}
	return &envelope.Data, nil
}

// sessionSummarizeV2 is SessionSummarize's 2.x arm (compact): the
// summarizer is the session's model — set it via the model route when
// the caller passes one (V1's {providerID, modelID} body is gone),
// then POST /compact (the inbox compaction item) and await the
// compaction turn's end. NOTE: compaction FAILURE detail (the
// session.compaction.failed event) is not observable at the message
// layer — the 2.x compaction turn ends execution.succeeded even when
// compaction itself failed (spike §3) — so the await is paired with a
// session-scoped event-stream watch (watchCompactionFailureV2): the
// failure frame overrides the turn-end verdict and surfaces as this
// method's error (the caller's typed failure surface).
func (c *Client) sessionSummarizeV2(ctx context.Context, sessionID, providerID, modelID string) error {
	if providerID != "" || modelID != "" {
		if providerID == "" || modelID == "" {
			return fmt.Errorf("summarize model needs both providerID and modelID (got %q/%q)", providerID, modelID)
		}
		if err := c.postModel(ctx, sessionID, modelRefID{ID: modelID, ProviderID: providerID}); err != nil {
			return fmt.Errorf("session model set before compact: %w", err)
		}
	}
	item, err := c.CompactV2(ctx, sessionID)
	if err != nil {
		return err
	}
	// PR #2515 review's correctness finding: the await's turn-end is a
	// FALSE success signal — the 2.x compaction turn ends
	// execution.succeeded even when the compaction itself failed
	// (spike §3), and the failure detail rides ONLY
	// session.compaction.failed on the event stream. Watch the stream
	// for the failure frame while awaiting; the failure overrides the
	// turn-end verdict, and the caller's typed failure surface fires
	// instead of the false "Session history compacted.".
	watchCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	failCh := c.watchCompactionFailureV2(watchCtx, sessionID)
	type awaitRes struct {
		err error
	}
	awaitCh := make(chan awaitRes, 1)
	go func() {
		_, err := c.awaitTurnEndV2(watchCtx, sessionID, item.ID)
		awaitCh <- awaitRes{err: err}
	}()
	select {
	case err := <-failCh:
		// The failure frame beat the turn-end poll (or both landed
		// together): the failure is the verdict.
		if err != nil {
			return err
		}
		return nil
	case r := <-awaitCh:
		if r.err != nil {
			return r.err
		}
		// The turn-end beat the failure frame: bounded drain — an
		// in-flight failed frame arriving with the turn end must
		// still win over the false success (the ended and failed
		// frames are mutually exclusive in practice; this window
		// covers arrival-order jitter only).
		if failCh != nil {
			drain, drainCancel := context.WithTimeout(watchCtx, 250*time.Millisecond)
			defer drainCancel()
			select {
			case err := <-failCh:
				if err != nil {
					return err
				}
				return nil
			case <-drain.Done():
				return nil
			}
		}
		return nil
	case <-ctx.Done():
		return fmt.Errorf("session %s: turn did not complete before context end: %w", sessionID, ctx.Err())
	}
}

// sessionExistsV2: GET /api/session/{id} — 2xx exists, 404-typed absent.
func (c *Client) sessionExistsV2(ctx context.Context, sessionID string) (bool, error) {
	_, err := c.SessionGetV2(ctx, sessionID)
	if err == nil {
		return true, nil
	}
	var snf *agent.SessionNotFoundError
	if errors.As(err, &snf) {
		return false, nil
	}
	return false, err
}

// sessionListV2: the first page of the cursored list as seam
// summaries. Fields the 2.x session rows do not carry (agent, version,
// slug — V1 session-row fields) stay zero; Model stays nil per the
// SessionSummary contract ("no cheap truthful read").
func (c *Client) sessionListV2(ctx context.Context) ([]SessionSummary, error) {
	page, err := c.SessionListV2(ctx, "")
	if err != nil {
		return nil, err
	}
	out := make([]SessionSummary, 0, len(page.Sessions))
	for _, s := range page.Sessions {
		var sum SessionSummary
		sum.ID = s.ID
		sum.Title = s.Title
		sum.Time.Created = s.Time.Created
		sum.Time.Updated = s.Time.Updated
		if s.Tokens != nil {
			sum.Tokens = &struct {
				Input     int64 `json:"input"`
				Output    int64 `json:"output"`
				Reasoning int64 `json:"reasoning"`
				Cache     struct {
					Read  int64 `json:"read"`
					Write int64 `json:"write"`
				} `json:"cache"`
			}{Input: s.Tokens.Input, Output: s.Tokens.Output}
		}
		out = append(out, sum)
	}
	return out, nil
}

// sessionListRawV2 returns the raw first-page envelope bytes (the 2.x
// {data, cursor} shape — generation-dependent, documented; the V1 raw
// was the bare array).
func (c *Client) sessionListRawV2(ctx context.Context) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+"/api/session", nil)
	if err != nil {
		return nil, err
	}
	req.SetBasicAuth(agentd.AuthUsername, c.password)
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _, _ = io.Copy(io.Discard, resp.Body); _ = resp.Body.Close() }()
	if resp.StatusCode >= 400 {
		errBody, _ := io.ReadAll(io.LimitReader(resp.Body, 2048))
		return nil, fmt.Errorf("GET /api/session (2.x raw) returned %d: %s", resp.StatusCode, string(errBody))
	}
	return io.ReadAll(io.LimitReader(resp.Body, 32<<20))
}

// v2MessagePageLimitMax is the 2.x message route's hard limit ceiling:
// 2.4.5 validates `limit` ≤ 200 and answers a typed 400
// (InvalidRequestError "Expected a value less than or equal to 200")
// above it — the 0.44.36 count-walk evidence (limit=500 → 400 on
// every page). The seam owns wire legality: callers carry V1-era page
// sizes (500) or caller-supplied limits (the MCP session_read tool),
// and the seam degrades them to the legal maximum rather than letting
// a route-validation 400 fail the call. Never raised without a live
// probe of the pinned binary.
const v2MessagePageLimitMax = 200

// sessionMessagesRawV2: GET /api/session/{id}/message?limit&cursor →
// the raw body (the 2.x typed-union {data, cursor} envelope) plus the
// next cursor from the BODY (V1's X-Next-Cursor header is gone).
func (c *Client) sessionMessagesRawV2(ctx context.Context, sessionID string, limit int, cursor string) ([]byte, string, error) {
	if err := validateSessionID(sessionID); err != nil {
		return nil, "", err
	}
	if limit > v2MessagePageLimitMax {
		limit = v2MessagePageLimitMax
	}
	url := c.baseURL + "/api/session/" + sessionID + "/message"
	params := make([]string, 0, 2)
	if limit > 0 {
		params = append(params, fmt.Sprintf("limit=%d", limit))
	}
	if cursor != "" {
		// The cursor is OPAQUE (the pinned binary's OpenAPI marks it a
		// bare string — no charset guarantee): a token carrying +, &,
		// %, or # must survive the round-trip verbatim or the walk
		// follows a corrupted cursor (the V1 verify seam's own rule —
		// never emit an unvalidated token raw into a query).
		params = append(params, "cursor="+neturl.QueryEscape(cursor))
	}
	if len(params) > 0 {
		url += "?" + strings.Join(params, "&")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, "", err
	}
	req.SetBasicAuth(agentd.AuthUsername, c.password)
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, "", err
	}
	defer func() { _, _ = io.Copy(io.Discard, resp.Body); _ = resp.Body.Close() }()
	if resp.StatusCode >= 400 {
		errBody, _ := io.ReadAll(io.LimitReader(resp.Body, 2048))
		return nil, "", classifyV2Error("GET /api/session/"+sessionID+"/message (2.x raw)", resp.StatusCode, errBody)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 64<<20))
	if err != nil {
		return nil, "", err
	}
	var page struct {
		Cursor struct {
			Next string `json:"next"`
		} `json:"cursor"`
	}
	_ = json.Unmarshal(raw, &page) // best-effort: raw is the contract
	return raw, page.Cursor.Next, nil
}

// sessionMessageCountV2 walks the cursored message list, bounded by
// the V1 parity ceiling (40 pages).
func (c *Client) sessionMessageCountV2(ctx context.Context, sessionID string) (int, error) {
	if err := validateSessionID(sessionID); err != nil {
		return 0, err
	}
	total := 0
	cursor := ""
	for i := 0; i < 40; i++ {
		raw, next, err := c.sessionMessagesRawV2(ctx, sessionID, 100, cursor)
		if err != nil {
			return 0, err
		}
		var page struct {
			Data []json.RawMessage `json:"data"`
		}
		if err := json.Unmarshal(raw, &page); err != nil {
			return 0, fmt.Errorf("decode 2.x message page for count: %w", err)
		}
		total += len(page.Data)
		if next == "" {
			return total, nil
		}
		cursor = next
	}
	return total, fmt.Errorf("session %s: message count walk exceeded the 40-page ceiling", sessionID)
}

// sessionPromptTokensV2 is SessionPromptTokens's 2.x arm: the newest
// assistant message's occupancy (input + cache read/write — the V1
// accounting convention, unchanged on 2.x).
func (c *Client) sessionPromptTokensV2(ctx context.Context, sessionID string) int64 {
	msgs, err := c.MessagesV2(ctx, sessionID)
	if err != nil {
		return 0
	}
	for i := range msgs { // newest first
		m := &msgs[i]
		if m.Type != "assistant" || m.Tokens == nil {
			continue
		}
		if total := m.Tokens.Input + m.Tokens.Cache.Read + m.Tokens.Cache.Write; total > 0 {
			return total
		}
	}
	return 0
}

// sessionModelRefV2 resolves the session's CURRENT model on the 2.x
// dialect, from the FIRST surface that carries it:
//   - the session ROW's model field (GET /api/session/:id — the
//     recorded 2.4.5 spec's Session.Info.model): the apply's own
//     landing place — POST /api/session/:sid/model writes it — so a
//     FRESH session carries the applied ref pre-charter, the
//     empty-transcript shape the spawn-path stamp verification reads
//     (review round 0's finding: the transcript-only fold answered
//     nil pre-charter and refused every fresh modeled spawn on the
//     supported 2.x fleet — the tier-applied stamp structurally
//     unable to flow).
//   - the transcript fold (the newest assistant message's model
//     attribution): the floor — a row that reports no model (the
//     older 2.x row shape the anti-fabrication fixture recorded) or a
//     row READ failure falls through to it; the row arm extends the
//     surfaces, it never masks a transcript answer.
//
// Both silent ⇒ (nil, nil): the honest absence the caller's
// verification refuses. The adapter's row MAPPING is untouched —
// sessionFromInfoV2 still leaves Session.Model nil (the
// anti-fabrication posture governs the LIST/GetSession read; this is
// the DEDICATED model read, design 0077 §2.3).
func (c *Client) sessionModelRefV2(ctx context.Context, sessionID string) (*session.ModelRef, error) {
	if info, err := c.SessionGetV2(ctx, sessionID); err == nil && info != nil && info.Model != nil && info.Model.ID != "" {
		return &session.ModelRef{ID: info.Model.ID, Provider: info.Model.ProviderID}, nil
	}
	msgs, err := c.MessagesV2(ctx, sessionID)
	if err != nil {
		return nil, err
	}
	for i := range msgs {
		m := &msgs[i]
		if m.Type == "assistant" && m.Model != nil && m.Model.ID != "" {
			return &session.ModelRef{ID: m.Model.ID, Provider: m.Model.ProviderID}, nil
		}
	}
	return nil, nil
}

// agentNamesV2: GET /api/agent → the id set (A8 pre-validation parity).
func (c *Client) agentNamesV2(ctx context.Context) (map[string]struct{}, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+"/api/agent", nil)
	if err != nil {
		return nil, fmt.Errorf("GET /api/agent: build: %w", err)
	}
	req.SetBasicAuth(agentd.AuthUsername, c.password)
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("GET /api/agent (2.x): %w", err)
	}
	defer func() { _, _ = io.Copy(io.Discard, resp.Body); _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("GET /api/agent (2.x) returned %d", resp.StatusCode)
	}
	var out struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := decodeStrict(io.LimitReader(resp.Body, 4<<20), &out); err != nil {
		return nil, fmt.Errorf("decode 2.x agent list: %w", err)
	}
	names := make(map[string]struct{}, len(out.Data))
	for _, a := range out.Data {
		names[a.ID] = struct{}{}
	}
	return names, nil
}

// modelCatalogV2: GET /api/model → the per-provider model capability
// map (the /config/providers replacement — the 1.19.5 breakage's
// resolution). ImageInput OR-merges the capabilities.input modalities
// ("image") and stays Known only when the input modality list was
// present.
func (c *Client) modelCatalogV2(ctx context.Context) (map[string]map[string]ModelInfo, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+"/api/model", nil)
	if err != nil {
		return nil, fmt.Errorf("GET /api/model: build: %w", err)
	}
	req.SetBasicAuth(agentd.AuthUsername, c.password)
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("GET /api/model (2.x): %w", err)
	}
	defer func() { _, _ = io.Copy(io.Discard, resp.Body); _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("GET /api/model (2.x) returned %d", resp.StatusCode)
	}
	var out struct {
		Data []struct {
			ID       string `json:"id"`
			ModelID  string `json:"modelID"`
			Provider string `json:"providerID"`
			Limit    *struct {
				Context int64 `json:"context"`
			} `json:"limit"`
			Capabilities *struct {
				Input []string `json:"input"`
			} `json:"capabilities"`
		} `json:"data"`
	}
	if err := decodeStrict(io.LimitReader(resp.Body, providerCatalogReadLimit), &out); err != nil {
		return nil, fmt.Errorf("decode 2.x model catalog: %w", err)
	}
	catalog := make(map[string]map[string]ModelInfo)
	for _, m := range out.Data {
		provider := m.Provider
		model := m.ModelID
		if model == "" {
			model = m.ID
		}
		if provider == "" || model == "" {
			continue
		}
		// Known only when the input modality list is PRESENT: a
		// partial capabilities block (no input list) is UNKNOWN, never
		// flattened to text-only (#1307 fail-safe — the r1 finding-1
		// class: a flattened partial block stripped images from
		// possibly-vision models).
		info := ModelInfo{ImageInputKnown: m.Capabilities != nil && m.Capabilities.Input != nil}
		if m.Limit != nil {
			info.ContextLimit = m.Limit.Context
		}
		if m.Capabilities != nil {
			for _, in := range m.Capabilities.Input {
				if in == "image" {
					info.ImageInput = true
				}
			}
		}
		if catalog[provider] == nil {
			catalog[provider] = make(map[string]ModelInfo)
		}
		catalog[provider][model] = info
	}
	return catalog, nil
}
