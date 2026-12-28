// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package opencode

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/lenaxia/llmsafespaces/pkg/agent"
	"github.com/lenaxia/llmsafespaces/pkg/agentd"
)

// V2Delivery is re-exported from pkg/agent (the canonical location).
// Callers should use agent.V2Delivery; this alias exists for backward
// compatibility.
type V2Delivery = agent.V2Delivery

// Re-export V2 delivery constants.
const (
	V2DeliveryQueue = agent.V2DeliveryQueue
	V2DeliverySteer = agent.V2DeliverySteer
)

// V2 prompt/interrupt error sentinels. These are distinct from the V1
// V2 prompt/interrupt error sentinels re-exported from pkg/agent
// (the canonical location). Callers branch on these to decide retry vs.
// surface-to-user.
var (
	ErrV2PromptConflict  = agent.ErrV2PromptConflict
	ErrV2SessionNotFound = agent.ErrV2SessionNotFound
)

// V2ModelRef is the per-prompt model override in opencode's OBJECT wire
// form ({"modelID", "providerID"}), matching the V1 /message schema
// (packages/sdk/openapi.json @v1.18.10: model is an object, both fields
// required, additionalProperties false). The V2 prompt endpoint's route
// group is dormant on 1.18.10 (its OpenAPI exposes no model property at
// all), but the override still uses the object form — it mirrors V1's
// schema so the send does not replay the string-form regression
// (2026-08-17 all-sessions-502, #909) on revival.
type V2ModelRef struct {
	ModelID    string `json:"modelID"`
	ProviderID string `json:"providerID"`
}

type v2PromptBody struct {
	Text string `json:"text"`
	// Model is the per-prompt override in object form; omitted
	// (omitempty on the pointer) when the send carries no override so the
	// session default applies. Callers must never send a bare ID or a
	// "provider/model" string — build it via modelOverride, which applies
	// the Provider-authoritative split rules and rejects unexpressible
	// shapes. The wire shape of the ref is capability-selected at send
	// time (see modelRefWire): opencode >= 1.18.15 requires
	// {"id","providerID"}; <= 1.18.14 used {"modelID","providerID"} and
	// silently rejects the other shape (#1119 stress finding 5).
	Model any `json:"model,omitempty"`
}

// v2PromptRequest is the body for POST /api/session/:sid/prompt.
type v2PromptRequest struct {
	Prompt   v2PromptBody `json:"prompt"`
	Delivery V2Delivery   `json:"delivery"`
}

// V2PromptResponse is re-exported from pkg/agent.
type V2PromptResponse = agent.V2PromptResponse

// PromptV2 sends a prompt to an opencode V2 session endpoint with the given
// delivery mode. It POSTs to /api/session/:sid/prompt using the same Basic
// auth (opencode + password) as every other opencode call.
//
// The response is admit-and-schedule (non-streaming): opencode queues the
// prompt internally and returns immediately. The body is read+discarded on
// non-2xx; on 2xx the data payload is decoded and returned.
//
// F17: the caller MUST NOT supply a message id — this method omits it
// unconditionally. F18: the prompt body is {text:"..."} (plain string),
// not the parts-based contract shape; see the v2PromptRequest doc comment.
func (c *Client) PromptV2(ctx context.Context, sessionID, text string, delivery V2Delivery) (*V2PromptResponse, error) {
	return c.PromptV2WithModel(ctx, sessionID, text, delivery, nil)
}

// PromptV2WithModel is PromptV2 with an optional per-prompt model override
// in object form (nil = session default).
//
// Dual-stack (the 2.4.5 port): the prompt body generation is selected by
// the server-generation capability probe. opencode 1.18.x's revived V2
// route takes the nested {prompt:{text, model?}, delivery} body; opencode
// 2.x's inbox takes the FLAT {text, delivery} body and has NO per-prompt
// model field at all (spike-verified on the 2.4.5 release binary: the
// model override is silently dropped — the #1119 regression class), so a
// non-nil model against a 2.x server is a loud error: set the session
// model first (postModel / SetSessionModel).
func (c *Client) PromptV2WithModel(ctx context.Context, sessionID, text string, delivery V2Delivery, model *V2ModelRef) (*V2PromptResponse, error) {
	caps, err := c.capabilitiesFor(ctx, sessionID)
	if err != nil {
		return nil, fmt.Errorf("probe capabilities for V2 prompt: %w", err)
	}
	if caps.ServerGenerationV2 {
		if model != nil {
			return nil, fmt.Errorf("V2 prompt: per-prompt model override does not exist on the opencode 2.x inbox — set the session model first (POST /api/session/%s/model), then prompt", sessionID)
		}
		return c.promptV2Flat(ctx, sessionID, text, delivery)
	}
	wire, err := c.modelRefWireFor(ctx, sessionID, model)
	if err != nil {
		return nil, err
	}
	body, err := json.Marshal(v2PromptRequest{
		Prompt:   v2PromptBody{Text: text, Model: wire},
		Delivery: delivery,
	})
	if err != nil {
		return nil, fmt.Errorf("marshal V2 prompt body: %w", err)
	}

	url := fmt.Sprintf("%s/api/session/%s/prompt", c.baseURL, sessionID)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("build V2 prompt request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.SetBasicAuth(agentd.AuthUsername, c.password)

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("POST /api/session/%s/prompt: %w", sessionID, err)
	}
	defer func() { _, _ = io.Copy(io.Discard, resp.Body); _ = resp.Body.Close() }()

	if resp.StatusCode == http.StatusConflict {
		// Multi-wrap: ErrHTTPStatus keeps the outbox's definitive-
		// rejection classification (agent PROCESSED the request); the
		// specific sentinel stays addressable for callers that branch
		// on it.
		return nil, fmt.Errorf("%w: %w: session %s: HTTP 409", agent.ErrHTTPStatus, ErrV2PromptConflict, sessionID)
	}
	if resp.StatusCode == http.StatusNotFound {
		return nil, fmt.Errorf("%w: %w: session %s: HTTP 404", agent.ErrHTTPStatus, ErrV2SessionNotFound, sessionID)
	}
	if resp.StatusCode >= 400 {
		errBody, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		if wedgeErr := textOnlyWedgeError("POST /api/session/"+sessionID+"/prompt", resp.StatusCode, string(errBody)); wedgeErr != nil {
			return nil, wedgeErr
		}
		return nil, fmt.Errorf("%w: POST /api/session/%s/prompt returned %d: %s", agent.ErrHTTPStatus, sessionID, resp.StatusCode, string(errBody))
	}

	var envelope struct {
		Data V2PromptResponse `json:"data"`
	}
	if err := decodeStrict(io.LimitReader(resp.Body, 64<<10), &envelope); err != nil {
		return nil, fmt.Errorf("decode V2 prompt response: %w", err)
	}
	return &envelope.Data, nil
}

// promptV2Flat sends the 2.x inbox prompt: POST /api/session/:sid/prompt
// with the FLAT body {text, delivery}. Wire shape pinned by the 2.4.5
// spike (testdata/sse_events_2_4_5_live.jsonl's inbox.enqueued item and
// docs/migration/opencode-2.4.5-port-spike.md §3): 200 with the inbox
// item {data: {id: msg_…, sessionID, time, type: "user", payload: {text},
// delivery}} — no admittedSeq (queue position is unobservable; the
// admission signal is the session.inbox.enqueued SSE event). Delivery
// default on 2.x is steer.
func (c *Client) promptV2Flat(ctx context.Context, sessionID, text string, delivery V2Delivery) (*V2PromptResponse, error) {
	if err := validateSessionID(sessionID); err != nil {
		return nil, err
	}
	if delivery != V2DeliveryQueue && delivery != V2DeliverySteer {
		return nil, fmt.Errorf("V2 prompt: invalid delivery %q (queue|steer)", delivery)
	}
	body, err := json.Marshal(struct {
		Text     string     `json:"text"`
		Delivery V2Delivery `json:"delivery"`
	}{Text: text, Delivery: delivery})
	if err != nil {
		return nil, fmt.Errorf("marshal 2.x prompt body: %w", err)
	}
	url := fmt.Sprintf("%s/api/session/%s/prompt", c.baseURL, sessionID)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("build 2.x prompt request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.SetBasicAuth(agentd.AuthUsername, c.password)

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("POST /api/session/%s/prompt (2.x): %w", sessionID, err)
	}
	defer func() { _, _ = io.Copy(io.Discard, resp.Body); _ = resp.Body.Close() }()

	if resp.StatusCode == http.StatusConflict {
		return nil, fmt.Errorf("%w: %w: session %s: HTTP 409 (inbox id reuse)", agent.ErrHTTPStatus, ErrV2PromptConflict, sessionID)
	}
	if resp.StatusCode == http.StatusNotFound {
		return nil, fmt.Errorf("%w: %w: session %s: HTTP 404", agent.ErrHTTPStatus, ErrV2SessionNotFound, sessionID)
	}
	if resp.StatusCode >= 400 {
		errBody, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		if wedgeErr := textOnlyWedgeError("POST /api/session/"+sessionID+"/prompt", resp.StatusCode, string(errBody)); wedgeErr != nil {
			return nil, wedgeErr
		}
		return nil, fmt.Errorf("%w: POST /api/session/%s/prompt (2.x) returned %d: %s", agent.ErrHTTPStatus, sessionID, resp.StatusCode, string(errBody))
	}

	var envelope struct {
		Data struct {
			ID        string `json:"id"`
			SessionID string `json:"sessionID"`
		} `json:"data"`
	}
	if err := decodeStrict(io.LimitReader(resp.Body, 64<<10), &envelope); err != nil {
		return nil, fmt.Errorf("decode 2.x prompt response: %w", err)
	}
	return &V2PromptResponse{ID: envelope.Data.ID, SessionID: envelope.Data.SessionID}, nil
}

// InterruptV2 sends a non-destructive interrupt to an opencode V2 session.
// It POSTs to /api/session/:sid/interrupt with Basic auth.
//
// Dual-stack wire shapes (both spike-verified on the release binaries):
//   - opencode 2.x answers 200 with a JSON body {"interrupted": bool} —
//     false when the session was idle, true when a turn was cut (the
//     mid-turn outcome is session.execution.interrupted on the event
//     stream). The bool is returned.
//   - opencode 1.18.x answers 204 with no body; the bool is unknowable
//     there and reads as false — callers that need certainty on 1.18.x
//     must consult the event stream, same as before.
//
// Interrupt is non-destructive (F8): admitted-but-unpromoted queue
// entries survive and run on the next execution.wake. This replaces the
// V1 destructive abort that cleared the Redis queue.
func (c *Client) InterruptV2(ctx context.Context, sessionID string) (bool, error) {
	if err := validateSessionID(sessionID); err != nil {
		return false, err
	}
	url := fmt.Sprintf("%s/api/session/%s/interrupt", c.baseURL, sessionID)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader([]byte(`{}`)))
	if err != nil {
		return false, fmt.Errorf("build V2 interrupt request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.SetBasicAuth(agentd.AuthUsername, c.password)

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return false, fmt.Errorf("POST /api/session/%s/interrupt: %w", sessionID, err)
	}
	defer func() { _, _ = io.Copy(io.Discard, resp.Body); _ = resp.Body.Close() }()

	if resp.StatusCode >= 400 {
		errBody, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return false, fmt.Errorf("POST /api/session/%s/interrupt returned %d: %s", sessionID, resp.StatusCode, string(errBody))
	}
	var body struct {
		Interrupted bool `json:"interrupted"`
	}
	if err := decodeStrict(io.LimitReader(resp.Body, 4096), &body); err != nil {
		// 1.18.x's 204 carries no body — not an error, just no signal.
		return false, nil
	}
	return body.Interrupted, nil
}

// V2Message is one message from the V2 store's history view
// (GET /api/session/:sid/message → {data:[...]}). Captured live against
// opencode 1.18.15 (design 0052); differs from the V1 shape in three
// load-bearing ways:
//
//   - role discriminates on top-level `type` (user/assistant/system),
//     not info.role
//   - user prompt text is a top-level `text` string (no parts)
//   - assistant content lives in `content[]` where a tool part carries
//     name/id at the top level and input/output/times inside `state`
//     (closer to the legacy nested shape than 1.18.10's flat V1 shape)
type V2Message struct {
	ID   string `json:"id"`
	Type string `json:"type"` // user | assistant | system | compaction
	Time struct {
		Created   int64 `json:"created"`
		Completed int64 `json:"completed,omitempty"`
	} `json:"time"`

	// user
	Text string `json:"text,omitempty"`

	// assistant
	Agent   string            `json:"agent,omitempty"`
	Model   *V2ModelInMessage `json:"model,omitempty"`
	Content []V2ContentPart   `json:"content,omitempty"`
	Finish  string            `json:"finish,omitempty"`
	Cost    float64           `json:"cost,omitempty"`
	Tokens  *V2Tokens         `json:"tokens,omitempty"`

	// Error is the assistant message's own failure record, when the
	// harness wrote one (live-probed 2026-12-27 on 2.5.1:
	// {"type":"aborted","message":"Step interrupted"} on an aborted step,
	// {"type":"provider.auth","message":"Missing auth credential: value"}
	// on a provider failure). translateV2Message maps it onto the
	// contract error, so an aborted step reads as an abort and a provider
	// failure carries its verbatim reason instead of the canonical
	// zero-part one.
	Error *V2MessageError `json:"error,omitempty"`

	// idle items carry the turn-end outcome ("succeeded" | "failed" |
	// "interrupted"); compaction items carry their own type field.
	Outcome string `json:"outcome,omitempty"`

	// The compaction record's own fields (live-probed 2026-12-18 on
	// 2.4.5: {"type":"compaction","id","time","status":"completed",
	// "reason":"manual","model",...,"summary":"## Objective..."}) —
	// the summary IS the compaction record's content.
	Status  string `json:"status,omitempty"`
	Reason  string `json:"reason,omitempty"`
	Summary string `json:"summary,omitempty"`
}

// V2MessageError is a V2 assistant message's failure record.
type V2MessageError struct {
	Type    string `json:"type"`
	Message string `json:"message"`
}

// V2ErrorTypeAborted is the V2 store's error type for an interrupted
// (aborted) step — a user or client abort, never a provider failure.
const V2ErrorTypeAborted = "aborted"

// V2ErrorTypeProviderTransport is the V2 store's error type for a
// transport-level provider failure (connection, headers, stream). The
// provider deadlines the platform renders (#2585, providerdeadlines.go)
// surface under it with a "Timed out waiting for …" message.
const V2ErrorTypeProviderTransport = "provider.transport"

// v2DeadlineMessagePrefix is the shared prefix of opencode 2.5.1's three
// provider-deadline messages, captured live against a mock upstream
// (testdata/v2_provider_deadline_errors.json):
//
//	headerTimeout → "Timed out waiting for response headers"
//	chunkTimeout  → "Timed out waiting for response data"
//	timeout       → "Timed out waiting for the response to complete"
const v2DeadlineMessagePrefix = "Timed out waiting for "

// isV2ProviderDeadline reports whether a V2 failure record is one of the
// harness's provider-deadline expiries (the request it held went silent
// past a rendered bound), not a provider refusal.
func isV2ProviderDeadline(e *V2MessageError) bool {
	return e != nil && e.Type == V2ErrorTypeProviderTransport &&
		strings.HasPrefix(strings.TrimSpace(e.Message), v2DeadlineMessagePrefix)
}

// V2ModelInMessage is the model attribution on a V2 assistant message.
type V2ModelInMessage struct {
	ID         string `json:"id"`
	ProviderID string `json:"providerID"`
}

// V2Tokens mirrors the opencode token accounting object (same field
// names on the V1 and V2 surfaces).
type V2Tokens struct {
	Input  int64 `json:"input"`
	Output int64 `json:"output"`
	Reason int64 `json:"reasoning"`
	Cache  struct {
		Read  int64 `json:"read"`
		Write int64 `json:"write"`
	} `json:"cache"`
}

// V2ContentPart is one assistant content item. Text and tool are the
// types observed on 1.18.15; unknown types preserve raw JSON for the
// contract's Custom pressure-relief valve.
type V2ContentPart struct {
	Type string `json:"type"`
	ID   string `json:"id,omitempty"`
	Text string `json:"text,omitempty"`

	// tool
	Name  string       `json:"name,omitempty"`
	State *V2ToolState `json:"state,omitempty"`
	// Time is the PART-level time anchor. Both pinned V2-store wires
	// (1.18.15 and 2.4.5 — testdata/v2_messages_1_18_15.json and
	// testdata/history_2_4_5_store_tool.json) carry the tool part's
	// times as a SIBLING of state ({created, ran, completed}), never
	// inside state; the 2.4.5 store schema (openapi-2.4.5.json,
	// Session.Message.Assistant.Tool) pins that placement.
	Time *V2PartTime `json:"time,omitempty"`

	Raw json.RawMessage `json:"-"`
}

// V2PartTime is the part-level time anchor on a V2 content part:
// created (part creation), ran (execution start), completed
// (execution end) — epoch millis, the same anchors the V1 flat
// shape carried as state.time.{start,end}.
type V2PartTime struct {
	Created   int64 `json:"created"`
	Ran       int64 `json:"ran,omitempty"`
	Completed int64 `json:"completed,omitempty"`
}

// V2ToolState is the tool execution state on a V2 content part.
type V2ToolState struct {
	Status  string          `json:"status,omitempty"`
	Input   json.RawMessage `json:"input,omitempty"`
	Content []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	} `json:"content,omitempty"`
	Structured json.RawMessage `json:"structured,omitempty"`
	// Error is the failed tool's own record (live-probed 2026-12-27 on
	// 2.5.1: {"type":"tool.execution","message":"…Command interrupted by
	// the user…"} / {"type":"aborted","message":"Tool execution
	// interrupted"}); carried onto session.ToolState.Error (design 0081
	// §3B field-loss audit — it was dropped).
	Error *V2MessageError `json:"error,omitempty"`
	// Time is the state-level time anchor. NO pinned V2 wire emits it
	// (both pins place time at the part level); it stays readable so
	// a future wire that nests it still maps — with the part-level
	// Time as the fallback anchor, not the primary.
	Time *V2PartTime `json:"time,omitempty"`
}

// UnmarshalJSON captures the raw part for Custom fallback.
func (p *V2ContentPart) UnmarshalJSON(data []byte) error {
	type alias V2ContentPart
	var a alias
	if err := json.Unmarshal(data, &a); err != nil {
		return err
	}
	*p = V2ContentPart(a)
	p.Raw = append(json.RawMessage(nil), data...)
	return nil
}

// MessagesV2 fetches the V2 store's message list for a session
// (descending, newest first — same ordering contract as the V1
// endpoint). Streaming-decoded with a 64MB bound, mirroring
// GetHistory's large-transcript posture.
func (c *Client) MessagesV2(ctx context.Context, sessionID string) ([]V2Message, error) {
	url := fmt.Sprintf("%s/api/session/%s/message", c.baseURL, sessionID)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, fmt.Errorf("build V2 messages request: %w", err)
	}
	req.SetBasicAuth(agentd.AuthUsername, c.password)

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("GET /api/session/%s/message (V2): %w", sessionID, err)
	}
	defer func() { _, _ = io.Copy(io.Discard, resp.Body); _ = resp.Body.Close() }()

	if resp.StatusCode >= 400 {
		errBody, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return nil, fmt.Errorf("GET /api/session/%s/message (V2) returned %d: %s", sessionID, resp.StatusCode, string(errBody))
	}

	var envelope struct {
		Data []V2Message `json:"data"`
	}
	if err := decodeStrict(io.LimitReader(resp.Body, 64<<20), &envelope); err != nil {
		return nil, fmt.Errorf("decode V2 messages: %w", err)
	}
	return envelope.Data, nil
}

// postModel sets the session's default model (POST /api/session/:sid/model,
// body {"model": <Model.Ref>} in the capability-selected wire shape).
func (c *Client) postModel(ctx context.Context, sessionID string, wire any) error {
	payload, err := json.Marshal(map[string]any{"model": wire})
	if err != nil {
		return fmt.Errorf("marshal model-set body: %w", err)
	}
	url := fmt.Sprintf("%s/api/session/%s/model", c.baseURL, sessionID)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(payload))
	if err != nil {
		return fmt.Errorf("build model-set request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.SetBasicAuth(agentd.AuthUsername, c.password)
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("POST /api/session/%s/model: %w", sessionID, err)
	}
	defer func() { _, _ = io.Copy(io.Discard, resp.Body); _ = resp.Body.Close() }()
	if resp.StatusCode >= 400 {
		errBody, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return fmt.Errorf("%w: POST /api/session/%s/model returned %d: %s", agent.ErrHTTPStatus, sessionID, resp.StatusCode, string(errBody))
	}
	return nil
}
