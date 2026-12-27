// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package opencode

// translate_abi.go — the sole opencode-dialect → harness-ABI contract
// translation point (design 0055 M1, Epic 69 US-69.3). Everything the
// sessionstate projection consumes crosses this table; the dialect stays
// pod-internal (I11). Rules encoded here:
//
//   - Store IDs are preserved verbatim (I12 stitch rule): message/part/
//     session identifiers pass through unchanged so history ∪ snapshot ∪
//     events reconcile by entity ID, never timestamps.
//   - Unknown event types pass through the contract's Custom valve (a
//     PART_START carrying a Custom part whose Kind is
//     "opencode.event.<type>" and whose Data is the original payload) —
//     the 14k-unknown lesson relocated, not repeated. Known-but-non-session
//     types (server.*, plugin.*, ...) are deliberately ignored: ok=false
//     without the valve.
//   - Busy/streaming derives from step boundaries and status events; a
//     failed step clears busy.
//   - Billing-relevant fields (tokens/cost on step.ended, message.updated)
//     map to contract Message.Cost (display-only; Epic 33 consumption).
//   - opencode's ascending event IDs are cross-checks only (A6) — carried
//     nowhere in the contract.
//
// Golden coverage: TestTranslateABI_GoldenFixtures replays the pinned live
// captures in testdata/ (REFRESH.md provenance) — the bump-gate pattern.

import (
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"time"

	abiv1 "github.com/lenaxia/llmsafespaces/pkg/abi/v1"
	"github.com/lenaxia/llmsafespaces/pkg/agent/opencode/wire"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// ABITranslator translates raw opencode SSE payloads into ABI contract
// events. It satisfies the sessionstate.EventParser seam structurally
// (cmd/workspace-agentd/sessionstate imports nothing from here; agentd
// wiring injects it). Now is injectable for deterministic goldens.
type ABITranslator struct {
	Now func() time.Time

	// toolCalls remembers the tool-call identity by callID so the
	// terminal tool.success/failed frames — which carry NO name/input on
	// the pinned wires — can emit a COMPLETE part instead of a nameless,
	// input-less one that wipes the running bubble at completion
	// (#1291 review r1). On 2.x the identity is SPLIT across frames
	// (input.started carries the name, called the input), so the memo
	// MERGES per frame rather than replaces (rememberTool). ONE
	// translator instance is process-lifetime in production (the
	// authority's Parser seam), so the memo is purged on
	// step.ended/step.failed (every memo of that session) and on
	// success/failure consumption — a turn aborted before its tools end
	// still frees at its step boundary.
	toolCalls   map[string]toolCallMemo
	toolCallsMu sync.Mutex
}

type toolCallMemo struct {
	SessionID string
	Name      string
	Input     json.RawMessage
}

// rememberTool MERGES the frame's fields into the callID memo — never
// replaces. The 2.x wire splits the tool identity across events
// (session.tool.input.started carries the name, session.tool.called the
// input, the terminal frames neither), so a replace would clobber the
// START's name with the called frame's empty one; the terminal recall
// then treats the nameless memo as a miss and DROPS every PART_END
// (#2238 review: tool-memo-clobber-v2 — the r1 bug class reborn on the
// split wire). Frame fields that are present win; empty ones keep the
// memo's. Returns the merged memo.
func (t *ABITranslator) rememberTool(sessionID, callID, name string, input json.RawMessage) toolCallMemo {
	t.toolCallsMu.Lock()
	defer t.toolCallsMu.Unlock()
	if t.toolCalls == nil {
		t.toolCalls = map[string]toolCallMemo{}
	}
	if m, ok := t.toolCalls[callID]; ok && (m.SessionID == sessionID || sessionID == "") {
		if name == "" {
			name = m.Name
		}
		if len(input) == 0 {
			input = m.Input
		}
		if sessionID == "" {
			sessionID = m.SessionID
		}
	}
	m := toolCallMemo{SessionID: sessionID, Name: name, Input: input}
	t.toolCalls[callID] = m
	return m
}

// purgeSessionMemos frees every tool memo of a session at its step
// boundary — the bound that keeps the process-lifetime instance from
// accumulating aborted-turn state.
func (t *ABITranslator) purgeSessionMemos(sessionID string) {
	t.toolCallsMu.Lock()
	defer t.toolCallsMu.Unlock()
	for callID, m := range t.toolCalls {
		if m.SessionID == sessionID {
			delete(t.toolCalls, callID)
		}
	}
}

func (t *ABITranslator) recallTool(sessionID, callID string) toolCallMemo {
	t.toolCallsMu.Lock()
	defer t.toolCallsMu.Unlock()
	m, ok := t.toolCalls[callID]
	if ok && (m.SessionID == sessionID || sessionID == "") {
		delete(t.toolCalls, callID)
		return m
	}
	return toolCallMemo{} // cross-session or unknown: treat as a miss
}

// Parse implements the EventParser seam: ok=false means "nothing
// projectable" (ignored or empty), err signals a payload that CLAIMED to be
// projectable but failed to decode (wire drift — logged by the authority,
// never fatal).
// Parse must be called on a *ABITranslator when the session.next.tool
// memo is to work across calls (the value-receiver form would copy the
// map header each event; the interface seam holds the pointer).
//
// CONTRACT: (nil, true, err) — a frame claiming projectability whose
// properties fail to decode. Callers MUST treat err as governing over
// ok (the authority's Ingest does); feeding the nil event into a fold
// panics. Wire drift landing here is counted, never fatal.
// sseEnvelope is the wire envelope both generations speak: V1 carries
// the payload in properties, 2.x in data (normalized in Parse).
type sseEnvelope struct {
	ID         string          `json:"id"`
	Type       string          `json:"type"`
	Properties json.RawMessage `json:"properties"`
	Data       json.RawMessage `json:"data"`
}

// Parse decodes one raw SSE frame — either generation's envelope
// (properties or data) — into the V1 ABI event the authority consumes,
// with ok=false for frames that project to nothing. The body is a flat
// event-type dispatch: one case arm per wire type, each arm a straight
// decode-and-emit, inherently sequential like config.Load/app.New.
//
//nolint:gocyclo,funlen // grandfathered; tracked for incremental reduction per .golangci.yml
func (t *ABITranslator) Parse(raw []byte) (*abiv1.Event, bool, error) {
	var env sseEnvelope
	if err := json.Unmarshal(raw, &env); err != nil {
		return nil, false, nil
	}
	// The 2.x generation (#2234) carries the payload in `data` — the
	// properties field is gone (spike §2). Normalizing here lets the
	// generation-shared cases read env.Properties regardless of source;
	// the V2-only cases below decode from it too (the type names are
	// disjoint from the V1 set, the sanctioned overlaps aside).
	if len(env.Properties) == 0 && len(env.Data) > 0 {
		env.Properties = env.Data
	}
	evt := &abiv1.Event{Timestamp: timestamppb.New(t.now())}
	d := &Dialect{}
	d2 := &DialectV2{}

	// The TITLE-BEARING session-record family (#2495 — the title sync's
	// owning seam): the V1 STORE surface version-suffixes the created/
	// updated pair ("session.updated.1" — the wire seam's documented
	// tolerance), so the literal cases below would drop the suffixed
	// frames' titles. Dispatch the suffixed forms ahead of the switch
	// into the SAME arm body the unsuffixed names take (the live planes
	// are unsuffixed on both generations; the suffix lives on the store
	// replay).
	if env.Type != "session.created" && env.Type != "session.updated" && env.Type != "session.renamed" &&
		(wire.IsSessionCreated(env.Type) || wire.IsSessionUpdated(env.Type)) {
		return translateSessionRecordEvent(env.Type, env.Properties, evt)
	}

	switch env.Type {
	case "session.status":
		sid, status, err := d.ParseSessionStatus(env.Properties)
		if err != nil {
			return nil, true, fmt.Errorf("session.status: %w", err)
		}
		evt.Type = abiv1.EventType_EVENT_TYPE_SESSION_STATUS
		evt.SessionId = sid
		evt.Status = mapSessionStatus(status)
		return evt, evt.SessionId != "", nil

	case "session.idle":
		var p struct {
			SessionID string `json:"sessionID"`
		}
		if err := json.Unmarshal(env.Properties, &p); err != nil || p.SessionID == "" {
			return nil, true, fmt.Errorf("session.idle: %v", err)
		}
		evt.Type = abiv1.EventType_EVENT_TYPE_SESSION_STATUS
		evt.SessionId = p.SessionID
		evt.Status = abiv1.SessionStatus_SESSION_STATUS_IDLE
		return evt, true, nil

	case "session.created", "session.updated", "session.renamed":
		return translateSessionRecordEvent(env.Type, env.Properties, evt)

	case "session.error":
		var p struct {
			SessionID string          `json:"sessionID"`
			Error     json.RawMessage `json:"error"`
		}
		_ = json.Unmarshal(env.Properties, &p)
		evt.Type = abiv1.EventType_EVENT_TYPE_ERROR
		evt.SessionId = p.SessionID
		evt.Error = translateErrorPayload(p.Error)
		return evt, evt.Error != nil, nil

	case "session.diff":
		return translateSessionDiff(env, evt)

	case "message.created", "message.updated":
		var p struct {
			SessionID string          `json:"sessionID"`
			Info      json.RawMessage `json:"info"`
		}
		if err := json.Unmarshal(env.Properties, &p); err != nil {
			return nil, true, fmt.Errorf("%s: %w", env.Type, err)
		}
		msg, err := translateMessageABI(p.Info)
		if err != nil {
			return nil, true, fmt.Errorf("%s info: %w", env.Type, err)
		}
		evt.Type = abiv1.EventType_EVENT_TYPE_MESSAGE_START
		if env.Type == "message.updated" && msg.GetCost() != nil {
			// A cost-bearing update is the billing-completion signal for
			// the message; both START and END carry the full store truth
			// (upsert semantics — the projection stitches by ID).
			evt.Type = abiv1.EventType_EVENT_TYPE_MESSAGE_END
		}
		evt.SessionId = firstNonEmpty(p.SessionID, msg.GetSessionId())
		evt.Message = msg
		return evt, msg != nil, nil

	case "message.part.updated":
		var p struct {
			SessionID string          `json:"sessionID"`
			Part      json.RawMessage `json:"part"`
		}
		if err := json.Unmarshal(env.Properties, &p); err != nil {
			return nil, true, fmt.Errorf("message.part.updated: %w", err)
		}
		part, err := translatePartABI(p.Part)
		if err != nil {
			return nil, true, fmt.Errorf("message.part.updated part: %w", err)
		}
		evt.Type = abiv1.EventType_EVENT_TYPE_PART_END
		evt.SessionId = p.SessionID
		evt.Part = part
		bindPartIDs(evt, p.Part)
		return evt, part != nil, nil

	case "message.part.delta":
		var p struct {
			SessionID string `json:"sessionID"`
			MessageID string `json:"messageID"`
			PartID    string `json:"partID"`
			Delta     string `json:"delta"`
			Text      string `json:"text"`
		}
		if err := json.Unmarshal(env.Properties, &p); err != nil {
			return nil, true, fmt.Errorf("message.part.delta: %w", err)
		}
		delta := p.Delta
		if delta == "" {
			delta = p.Text
		}
		evt.Type = abiv1.EventType_EVENT_TYPE_PART_DELTA
		evt.SessionId = p.SessionID
		evt.MessageId = p.MessageID
		evt.PartId = p.PartID
		evt.Delta = delta
		return evt, evt.PartId != "" || evt.Delta != "", nil

	case "session.next.prompt.admitted":
		var p struct {
			SessionID string `json:"sessionID"`
			MessageID string `json:"messageID"`
			Prompt    struct {
				Text string `json:"text"`
			} `json:"prompt"`
		}
		if err := json.Unmarshal(env.Properties, &p); err != nil {
			return nil, true, fmt.Errorf("session.next.prompt.admitted: %w", err)
		}
		evt.Type = abiv1.EventType_EVENT_TYPE_MESSAGE_START
		evt.SessionId = p.SessionID
		evt.MessageId = p.MessageID
		evt.Message = &abiv1.Message{Id: p.MessageID, SessionId: p.SessionID, Type: abiv1.MessageType_MESSAGE_TYPE_USER, Text: p.Prompt.Text}
		return evt, p.SessionID != "" || p.MessageID != "", nil

	case "session.next.prompted":
		var p struct {
			SessionID string `json:"sessionID"`
			MessageID string `json:"messageID"`
		}
		if err := json.Unmarshal(env.Properties, &p); err != nil || p.SessionID == "" {
			return nil, true, fmt.Errorf("session.next.prompted: %v", err)
		}
		evt.Type = abiv1.EventType_EVENT_TYPE_SESSION_STATUS
		evt.SessionId = p.SessionID
		evt.MessageId = p.MessageID
		evt.Status = abiv1.SessionStatus_SESSION_STATUS_BUSY
		return evt, true, nil

	case "session.next.step.started":
		var p struct {
			SessionID          string        `json:"sessionID"`
			AssistantMessageID string        `json:"assistantMessageID"`
			Model              *stepModelRef `json:"model"`
		}
		if err := json.Unmarshal(env.Properties, &p); err != nil || p.SessionID == "" {
			return nil, true, fmt.Errorf("session.next.step.started: %v", err)
		}
		evt.Type = abiv1.EventType_EVENT_TYPE_MESSAGE_START
		evt.SessionId = p.SessionID
		evt.MessageId = p.AssistantMessageID
		evt.Message = &abiv1.Message{
			Id: p.AssistantMessageID, SessionId: p.SessionID,
			Type:  abiv1.MessageType_MESSAGE_TYPE_ASSISTANT,
			Model: translateStepModel(p.Model),
		}
		return evt, true, nil

	case "session.next.step.ended":
		var purge struct {
			SessionID string `json:"sessionID"`
		}
		if json.Unmarshal(env.Properties, &purge) == nil && purge.SessionID != "" {
			t.purgeSessionMemos(purge.SessionID)
		} // garbage properties skip the purge — the next step boundary or
		//   consumption still frees the memo (the bound approximately holds)
		var p struct {
			SessionID          string  `json:"sessionID"`
			AssistantMessageID string  `json:"assistantMessageID"`
			Tokens             *tokens `json:"tokens"`
			Finish             string  `json:"finish"`
		}
		if err := json.Unmarshal(env.Properties, &p); err != nil || p.SessionID == "" {
			return nil, true, fmt.Errorf("session.next.step.ended: %v", err)
		}
		// The live wire never emits session.idle/session.status on this
		// build (#1292a: 240s post-turn capture, zero idle events) — the
		// ONLY mid-turn marker is finish:"tool-calls" (more steps follow).
		// Everything else is TERMINAL: "stop" (happy), "unknown" (live
		// evidence: 741 context-overflow rows, worklog 0218), length-limit
		// and abort shapes that carry no finish key at all. Inverted
		// deliberately (#1293 r1): a whitelist of terminal finishes would
		// re-ship busy-stuck on the next unseen finish value. Map terminal
		// steps to SESSION_STATUS_IDLE so the fold clears busy; the final
		// step's cost rides on evt.Message for consumers that read it.
		if p.Finish != "tool-calls" {
			evt.Type = abiv1.EventType_EVENT_TYPE_SESSION_STATUS
			evt.SessionId = p.SessionID
			evt.MessageId = p.AssistantMessageID
			evt.Status = abiv1.SessionStatus_SESSION_STATUS_IDLE
			msg := &abiv1.Message{Id: p.AssistantMessageID, SessionId: p.SessionID, Type: abiv1.MessageType_MESSAGE_TYPE_ASSISTANT}
			if p.Tokens != nil {
				msg.Cost = p.Tokens.cost()
			}
			evt.Message = msg
			return evt, true, nil
		}
		evt.Type = abiv1.EventType_EVENT_TYPE_MESSAGE_END
		evt.SessionId = p.SessionID
		evt.MessageId = p.AssistantMessageID
		msg := &abiv1.Message{Id: p.AssistantMessageID, SessionId: p.SessionID, Type: abiv1.MessageType_MESSAGE_TYPE_ASSISTANT}
		if p.Tokens != nil {
			msg.Cost = p.Tokens.cost()
		}
		evt.Message = msg
		return evt, true, nil

	case "session.next.step.failed":
		var p struct {
			SessionID          string          `json:"sessionID"`
			AssistantMessageID string          `json:"assistantMessageID"`
			Error              json.RawMessage `json:"error"`
		}
		if err := json.Unmarshal(env.Properties, &p); err != nil || p.SessionID == "" {
			return nil, true, fmt.Errorf("session.next.step.failed: %v", err)
		}
		t.purgeSessionMemos(p.SessionID)
		evt.Type = abiv1.EventType_EVENT_TYPE_ERROR
		evt.SessionId = p.SessionID
		evt.MessageId = p.AssistantMessageID
		evt.Error = translateErrorPayload(p.Error)
		if evt.Error == nil {
			evt.Error = &abiv1.Error{Code: "step.failed", Message: "step failed"}
		}
		return evt, true, nil

	case "session.next.text.started", "session.next.text.delta", "session.next.text.ended":
		return translateNextText(env, evt)
	case "session.next.reasoning.started", "session.next.reasoning.delta", "session.next.reasoning.ended":
		return translateNextReasoning(env, evt)
	case "session.next.tool.called", "session.next.tool.input.started", "session.next.tool.input.delta", "session.next.tool.input.ended", "session.next.tool.success", "session.next.tool.failure":
		return t.translateNextTool(env, evt)

	// --- The 2.x generation arms (#2234): disjoint type names, payloads
	// normalized into env.Properties. Same ABI outputs as the V1 arms —
	// the fold's vocabulary is generation-neutral (the LEG 2 parity
	// table). Deltas vs the V1 heuristics, both forced by the richer 2.x
	// vocabulary: the turn-level BUSY/IDLE truth is the execution.*
	// family (V1 had to infer idle from step finishes — #1292a); the
	// per-step events stay message-scoped.

	case "session.execution.started":
		var p struct {
			SessionID string `json:"sessionID"`
		}
		if err := json.Unmarshal(env.Properties, &p); err != nil || p.SessionID == "" {
			return nil, true, fmt.Errorf("session.execution.started: %v", err)
		}
		evt.Type = abiv1.EventType_EVENT_TYPE_SESSION_STATUS
		evt.SessionId = p.SessionID
		evt.Status = abiv1.SessionStatus_SESSION_STATUS_BUSY
		return evt, true, nil

	case "session.execution.succeeded", "session.execution.failed", "session.execution.interrupted":
		var p struct {
			SessionID string `json:"sessionID"`
		}
		if err := json.Unmarshal(env.Properties, &p); err != nil || p.SessionID == "" {
			return nil, true, fmt.Errorf("%s: %v", env.Type, err)
		}
		evt.Type = abiv1.EventType_EVENT_TYPE_SESSION_STATUS
		evt.SessionId = p.SessionID
		evt.Status = abiv1.SessionStatus_SESSION_STATUS_IDLE
		return evt, true, nil

	case "session.inbox.enqueued":
		var p struct {
			SessionID string `json:"sessionID"`
			InboxID   string `json:"inboxID"`
			Item      struct {
				Payload struct {
					Text string `json:"text"`
				} `json:"payload"`
			} `json:"item"`
		}
		if err := json.Unmarshal(env.Properties, &p); err != nil {
			return nil, true, fmt.Errorf("session.inbox.enqueued: %w", err)
		}
		evt.Type = abiv1.EventType_EVENT_TYPE_MESSAGE_START
		evt.SessionId = p.SessionID
		evt.MessageId = p.InboxID
		evt.Message = &abiv1.Message{Id: p.InboxID, SessionId: p.SessionID, Type: abiv1.MessageType_MESSAGE_TYPE_USER, Text: p.Item.Payload.Text}
		return evt, p.SessionID != "" || p.InboxID != "", nil

	case "session.inbox.delivered":
		var p struct {
			SessionID string `json:"sessionID"`
			InboxID   string `json:"inboxID"`
		}
		if err := json.Unmarshal(env.Properties, &p); err != nil || p.SessionID == "" {
			return nil, true, fmt.Errorf("session.inbox.delivered: %v", err)
		}
		evt.Type = abiv1.EventType_EVENT_TYPE_SESSION_STATUS
		evt.SessionId = p.SessionID
		evt.MessageId = p.InboxID
		evt.Status = abiv1.SessionStatus_SESSION_STATUS_BUSY
		return evt, true, nil

	case "session.step.started":
		var p struct {
			SessionID          string        `json:"sessionID"`
			AssistantMessageID string        `json:"assistantMessageID"`
			Agent              string        `json:"agent"`
			Model              *stepModelRef `json:"model"`
		}
		if err := json.Unmarshal(env.Properties, &p); err != nil || p.SessionID == "" {
			return nil, true, fmt.Errorf("session.step.started: %v", err)
		}
		evt.Type = abiv1.EventType_EVENT_TYPE_MESSAGE_START
		evt.SessionId = p.SessionID
		evt.MessageId = p.AssistantMessageID
		evt.Message = &abiv1.Message{
			Id: p.AssistantMessageID, SessionId: p.SessionID,
			Type:  abiv1.MessageType_MESSAGE_TYPE_ASSISTANT,
			Model: translateStepModel(p.Model),
		}
		return evt, true, nil

	case "session.step.ended":
		var purge struct {
			SessionID string `json:"sessionID"`
		}
		if json.Unmarshal(env.Properties, &purge) == nil && purge.SessionID != "" {
			t.purgeSessionMemos(purge.SessionID)
		}
		var p struct {
			SessionID          string  `json:"sessionID"`
			AssistantMessageID string  `json:"assistantMessageID"`
			Tokens             *tokens `json:"tokens"`
			Finish             string  `json:"finish"`
		}
		if err := json.Unmarshal(env.Properties, &p); err != nil || p.SessionID == "" {
			return nil, true, fmt.Errorf("session.step.ended: %v", err)
		}
		// The turn-level status is execution.* on 2.x — a terminal step
		// finish does NOT imply idle (V1's #1292a heuristic is retired):
		// every step end is the MESSAGE_END upsert with its cost.
		evt.Type = abiv1.EventType_EVENT_TYPE_MESSAGE_END
		evt.SessionId = p.SessionID
		evt.MessageId = p.AssistantMessageID
		msg := &abiv1.Message{Id: p.AssistantMessageID, SessionId: p.SessionID, Type: abiv1.MessageType_MESSAGE_TYPE_ASSISTANT}
		if p.Tokens != nil {
			msg.Cost = p.Tokens.cost()
		}
		evt.Message = msg
		return evt, true, nil

	case "session.step.failed":
		var p struct {
			SessionID          string          `json:"sessionID"`
			AssistantMessageID string          `json:"assistantMessageID"`
			Error              json.RawMessage `json:"error"`
		}
		if err := json.Unmarshal(env.Properties, &p); err != nil || p.SessionID == "" {
			return nil, true, fmt.Errorf("session.step.failed: %v", err)
		}
		t.purgeSessionMemos(p.SessionID)
		evt.Type = abiv1.EventType_EVENT_TYPE_ERROR
		evt.SessionId = p.SessionID
		evt.MessageId = p.AssistantMessageID
		evt.Error = translateErrorPayload(p.Error)
		if evt.Error == nil {
			evt.Error = &abiv1.Error{Code: "step.failed", Message: "step failed"}
		}
		return evt, true, nil

	case "session.text.started", "session.text.delta", "session.text.ended":
		// The 2.x flat text stream — captured VERBATIM on the pinned
		// 2.4.5 AND 2.5.1 binaries (#2469 iteration 2, the runtime trace):
		//
		//   session.text.started {"sessionID","assistantMessageID","ordinal"}
		//   session.text.delta  {"sessionID","assistantMessageID","ordinal","delta"}
		//   session.text.ended  {"sessionID","assistantMessageID","ordinal","text"}
		//
		// The family addresses its events by assistantMessageID + ordinal
		// and carries NO part id — unlike the 2.4.x-shaped
		// session.next.text.* arms below, whose tx_ ids came from the
		// wire. The contract's delta join needs a part id BOTH folds can
		// key: the server projection's PART_DELTA arm (projection.go)
		// appends to an EXISTING part by id, and the frontend fold
		// (fold.ts / abiclient's reference) does the same — an unkeyed
		// delta is dropped at both, and with the part never announced
		// there is nothing to attach to AT ALL. The pre-fix shape
		// (this arm emitting PartId:"" and started/ended untranslated)
		// delivered every delta LIVE through Authority.Events and the
		// /contract-events proxy — first-hand traced — and rendered
		// NOTHING: the #2469 symptom (the response appears only once
		// completed, via MESSAGE_END + the history fetch). Derive the
		// part identity from exactly the wire's stable keys (the same
		// reconstruction the session.next.* arms got for free), announce
		// the part on started, key the deltas, and land the full text on
		// ended — the lifecycle both folds render natively.
		var p struct {
			SessionID          string `json:"sessionID"`
			AssistantMessageID string `json:"assistantMessageID"`
			Ordinal            int    `json:"ordinal"`
			Delta              string `json:"delta"`
			Text               string `json:"text"`
		}
		if err := json.Unmarshal(env.Properties, &p); err != nil {
			return nil, true, fmt.Errorf("%s: %w", env.Type, err)
		}
		partID := derivedTextPartID(p.AssistantMessageID, p.Ordinal)
		switch env.Type {
		case "session.text.started":
			evt.Type = abiv1.EventType_EVENT_TYPE_PART_START
			evt.Part = &abiv1.Part{Id: partID, Type: abiv1.PartType_PART_TYPE_TEXT, Payload: &abiv1.Part_Text{Text: ""}}
		case "session.text.delta":
			evt.Type = abiv1.EventType_EVENT_TYPE_PART_DELTA
			evt.Delta = p.Delta
		case "session.text.ended":
			evt.Type = abiv1.EventType_EVENT_TYPE_PART_END
			evt.Part = &abiv1.Part{Id: partID, Type: abiv1.PartType_PART_TYPE_TEXT, Payload: &abiv1.Part_Text{Text: p.Text}}
		}
		evt.SessionId = p.SessionID
		evt.MessageId = p.AssistantMessageID
		evt.PartId = partID
		// Both keys are the identity's inputs: a frame missing either
		// cannot derive a stable id — dropped (counted), not degenerate.
		return evt, p.SessionID != "" && p.AssistantMessageID != "", nil

	case "session.tool.input.started", "session.tool.called":
		// input.delta/input.ended stay in the known-taxonomy drop below
		// — generation-neutral with V1's translateNextTool (the contract
		// has no tool-input delta event; the input rides the called
		// frame). The name rides input.started alone on this wire.
		var p struct {
			SessionID          string          `json:"sessionID"`
			AssistantMessageID string          `json:"assistantMessageID"`
			ID                 string          `json:"id"`
			Name               string          `json:"name"`
			Input              json.RawMessage `json:"input"`
		}
		if err := json.Unmarshal(env.Properties, &p); err != nil {
			return nil, true, fmt.Errorf("%s: %w", env.Type, err)
		}
		partID := p.ID
		input := p.Input
		name := p.Name
		if partID != "" {
			// Merge into the callID memo and emit the MERGED identity:
			// the called frame carries the input but no name, so the
			// emission without the merge would start a nameless part
			// and clobber the memo for the terminal recall
			// (tool-memo-clobber-v2).
			memo := t.rememberTool(p.SessionID, partID, name, input)
			name = memo.Name
			if len(input) == 0 {
				input = memo.Input
			}
		}
		evt.Type = abiv1.EventType_EVENT_TYPE_PART_START
		evt.SessionId = p.SessionID
		evt.MessageId = p.AssistantMessageID
		evt.PartId = partID
		evt.Part = &abiv1.Part{Id: partID, Type: abiv1.PartType_PART_TYPE_TOOL, Payload: toolPartPayload(name, partID, input, nil, AcpToolStatusInProgress)}
		return evt, partID != "", nil

	case "session.tool.success", "session.tool.failed":
		var p struct {
			SessionID          string           `json:"sessionID"`
			AssistantMessageID string           `json:"assistantMessageID"`
			ID                 string           `json:"id"`
			Content            *[]ocContentItem `json:"content"`
			Metadata           *ocMeta245       `json:"metadata"`
			Error              *ocToolError     `json:"error"`
		}
		if err := json.Unmarshal(env.Properties, &p); err != nil {
			return nil, true, fmt.Errorf("%s: %w", env.Type, err)
		}
		partID := p.ID
		memo := t.recallTool(p.SessionID, partID)
		if memo.Name == "" {
			return nil, false, nil // memo miss: drop rather than wipe (the r1 bug class)
		}
		var structured *ocStructuredResult
		if p.Metadata != nil {
			structured = &ocStructuredResult{Exit: p.Metadata.Exit, Truncated: p.Metadata.Truncated}
		}
		evt.Type = abiv1.EventType_EVENT_TYPE_PART_END
		evt.SessionId = p.SessionID
		evt.MessageId = p.AssistantMessageID
		evt.PartId = partID
		if env.Type == "session.tool.success" {
			evt.Part = &abiv1.Part{Id: partID, Type: abiv1.PartType_PART_TYPE_TOOL,
				Payload: toolPartPayload(memo.Name, partID, memo.Input, toolResultOutput(p.Content, structured), AcpToolStatusCompleted)}
			return evt, true, nil
		}
		var errOut json.RawMessage
		if p.Error != nil {
			errOut = marshalOrEmpty(map[string]any{"error": p.Error.Message})
		}
		failureOut := errOut
		if failureOut == nil {
			failureOut = toolResultOutput(p.Content, structured)
		}
		evt.Part = &abiv1.Part{Id: partID, Type: abiv1.PartType_PART_TYPE_TOOL,
			Payload: toolPartPayload(memo.Name, partID, memo.Input, failureOut, AcpToolStatusFailed)}
		return evt, true, nil

	case "session.usage.updated":
		// The cumulative metering rides the step.ended MESSAGE_END frames
		// (per-step cost, the billing-completion signal). The cumulative
		// session total is the usagestream consumer's own input — it
		// reads this event via wire.ParseSessionUsageV2 directly, not
		// through the projection.
		return nil, false, nil

	case "session.compaction.started", "session.compaction.delta", "session.compaction.ended", "session.compaction.failed":
		// Compaction detail is the compact consumer's gate (the
		// session.compaction.* vocabulary) — not projectable into the
		// session fold.
		return nil, false, nil

	case "form.created":
		req, err := d2.ParseQuestionRequest(env.Type, env.Properties)
		if err != nil {
			return nil, true, err
		}
		evt.Type = abiv1.EventType_EVENT_TYPE_INPUT_REQUEST
		evt.SessionId = req.SessionID
		evt.Input = &abiv1.InputRequest{Id: req.ID, SessionId: req.SessionID, Kind: abiv1.InputKind_INPUT_KIND_QUESTION}
		if len(req.Questions) > 0 {
			q := req.Questions[0]
			evt.Input.Question = q.Question
			evt.Input.Header = q.Header
			evt.Input.Multiple = q.Multiple
			evt.Input.Custom = q.Custom
			for _, o := range q.Options {
				evt.Input.Options = append(evt.Input.Options, &abiv1.InputOption{Label: o.Label, Description: o.Description})
			}
		}
		return evt, true, nil

	case "form.replied", "form.cancelled":
		var p struct {
			ID        string `json:"id"`
			SessionID string `json:"sessionID"`
		}
		if err := json.Unmarshal(env.Properties, &p); err != nil {
			return nil, true, fmt.Errorf("%s: %w", env.Type, err)
		}
		evt.Type = abiv1.EventType_EVENT_TYPE_INPUT_RESOLVED
		evt.SessionId = p.SessionID
		evt.Input = &abiv1.InputRequest{Id: p.ID, SessionId: p.SessionID}
		return evt, p.ID != "", nil

	case "permission.replied":
		var p struct {
			RequestID string `json:"requestID"`
			SessionID string `json:"sessionID"`
		}
		if err := json.Unmarshal(env.Properties, &p); err != nil {
			return nil, true, fmt.Errorf("permission.replied: %w", err)
		}
		evt.Type = abiv1.EventType_EVENT_TYPE_INPUT_RESOLVED
		evt.SessionId = p.SessionID
		evt.Input = &abiv1.InputRequest{Id: p.RequestID, SessionId: p.SessionID}
		return evt, p.RequestID != "", nil

	default:
		if env.Type == "permission.asked" && hasV2PermissionShape(env.Properties) {
			// permission.asked exists on BOTH generations with different
			// payload shapes — the action field discriminates (2.x).
			req, err := d2.ParsePermissionRequest(env.Type, env.Properties)
			if err != nil {
				return nil, true, err
			}
			evt.Type = abiv1.EventType_EVENT_TYPE_INPUT_REQUEST
			evt.SessionId = req.SessionID
			evt.Input = &abiv1.InputRequest{Id: req.ID, SessionId: req.SessionID, Kind: abiv1.InputKind_INPUT_KIND_PERMISSION, Permission: req.Permission}
			return evt, true, nil
		}
		if d.IsQuestionAsked(env.Type) {
			return translateQuestionAsked(d, env, evt)
		}
		if d.IsQuestionResolved(env.Type) {
			return translateInputResolved(env, evt, "id")
		}
		if d.IsPermissionAsked(env.Type) {
			return translatePermissionAsked(d, env, evt)
		}
		if d.IsPermissionResolved(env.Type) {
			return translateInputResolved(env, evt, "id")
		}
		if wire.IsKnownEventType(env.Type) {
			// Known taxonomy, non-session surface (server.*, plugin.*,
			// catalog.*, file.*, reference.*, integration.*) — deliberately
			// ignored by the session projection.
			return nil, false, nil
		}
		// Unknown type — the Custom valve (nothing silently dropped).
		evt.Type = abiv1.EventType_EVENT_TYPE_PART_START
		var ids struct {
			SessionID string `json:"sessionID"`
		}
		_ = json.Unmarshal(env.Properties, &ids)
		evt.SessionId = ids.SessionID
		evt.Part = &abiv1.Part{
			Type:    abiv1.PartType_PART_TYPE_CUSTOM,
			Payload: &abiv1.Part_Custom{Custom: &abiv1.CustomPart{Kind: "opencode.event." + env.Type, Data: env.Properties}},
		}
		return evt, true, nil
	}
}

func (t *ABITranslator) now() time.Time {
	if t.Now != nil {
		return t.Now()
	}
	return time.Now().UTC()
}

// --- shared shape helpers --------------------------------------------------

type tokens struct {
	Input     int64 `json:"input"`
	Output    int64 `json:"output"`
	Reasoning int64 `json:"reasoning"`
	Cache     *struct {
		Read  int64 `json:"read"`
		Write int64 `json:"write"`
	} `json:"cache"`
}

func (t *tokens) cost() *abiv1.Cost {
	if t == nil {
		return nil
	}
	c := &abiv1.Cost{InputTokens: t.Input, OutputTokens: t.Output, ReasoningTokens: t.Reasoning}
	if t.Cache != nil {
		c.CacheReadTokens = t.Cache.Read
		c.CacheWriteTokens = t.Cache.Write
	}
	c.TotalTokens = c.InputTokens + c.OutputTokens + c.ReasoningTokens
	return c
}

// costValue accepts opencode's two cost shapes: a bare number (live SSE
// captures) and {total: n} — the golden fixtures proved both assumptions
// necessary (Rule 7: fixture is truth).
type costValue struct {
	Raw json.RawMessage
}

func (c *costValue) UnmarshalJSON(b []byte) (err error) {
	c.Raw = append(c.Raw[:0], b...)
	return nil
}

func (c *costValue) usd() (float64, bool) {
	if c == nil || len(c.Raw) == 0 {
		return 0, false
	}
	var n float64
	if json.Unmarshal(c.Raw, &n) == nil {
		return n, true
	}
	var obj struct {
		Total float64 `json:"total"`
	}
	if json.Unmarshal(c.Raw, &obj) == nil {
		return obj.Total, true
	}
	return 0, false
}

type sessionInfo struct {
	ID       string     `json:"id"`
	Title    string     `json:"title"`
	ParentID string     `json:"parentID"`
	Cost     *costValue `json:"cost"`
	Tokens   *tokens    `json:"tokens"`
	Time     *struct {
		Created int64 `json:"created"`
		Updated int64 `json:"updated"`
	} `json:"time"`
	Directory string `json:"directory"`
}

// translateSessionRecordEvent is the TITLE-BEARING session-record
// family's shared arm (#2495 — the title sync's owning seam, the pi's
// EventSessionUpdated{Title} pattern mirrored on the opencode leg):
// session.created / session.updated (both generations) and
// session.renamed (2.x's title-change event — the 2.4.5 spec's bus
// taxonomy fires a title change as renamed with {sessionID, title},
// never session.updated) all carry the harness's own session title, and
// all map onto the ONE ABI session-update event whose Session.Title the
// projection records (rec.title) and the API's SessionTitle bridge
// (the session index's UpsertTitle — the platform record's title)
// consume. The payload shapes served verbatim:
//   - V1: {sessionID, info:{id, title, …}} — the live /event stream and
//     the store surface alike
//   - 2.x session.created: the record itself, flat — {sessionID, title, …}
//   - 2.x session.renamed: the minimal {sessionID, title}
func translateSessionRecordEvent(eventType string, props json.RawMessage, evt *abiv1.Event) (*abiv1.Event, bool, error) {
	var p struct {
		SessionID string          `json:"sessionID"`
		Info      json.RawMessage `json:"info"`
		Title     string          `json:"title"`
		ParentID  string          `json:"parentID"`
	}
	if err := json.Unmarshal(props, &p); err != nil {
		return nil, true, fmt.Errorf("%s: %w", eventType, err)
	}
	sess, err := translateSessionABI(p.Info)
	if err != nil {
		return nil, true, fmt.Errorf("%s info: %w", eventType, err)
	}
	if sess == nil && p.SessionID != "" {
		// The 2.x created/renamed payloads carry no info wrapper: the
		// record itself (created) or the minimal pair (renamed) — both
		// read as {sessionID, title}; a subagent child's created record
		// carries parentID (the 2.4.5 spec's session.created data) —
		// the live parent link the sidebar nests by
		// (tsk-spurious-wagon-types).
		sess = &abiv1.Session{Id: p.SessionID, Title: p.Title, ParentId: p.ParentID}
	}
	evt.Type = abiv1.EventType_EVENT_TYPE_SESSION_UPDATED
	evt.SessionId = firstNonEmpty(p.SessionID, sess.GetId())
	evt.Session = sess
	return evt, sess != nil, nil
}

func translateSessionABI(info json.RawMessage) (*abiv1.Session, error) {
	if len(info) == 0 {
		return nil, nil
	}
	var si sessionInfo
	if err := json.Unmarshal(info, &si); err != nil {
		return nil, err
	}
	if si.ID == "" {
		return nil, nil
	}
	sess := &abiv1.Session{Id: si.ID, Title: si.Title, ParentId: si.ParentID}
	if si.Tokens != nil {
		sess.Cost = si.Tokens.cost()
	}
	if si.Time != nil && si.Time.Created > 0 {
		sess.Time = &abiv1.TimeRange{StartedAt: millisToTS(si.Time.Created)}
	}
	return sess, nil
}

type messageInfo struct {
	ID        string `json:"id"`
	SessionID string `json:"sessionID"`
	Role      string `json:"role"`
	Agent     string `json:"agent"`
	Model     *struct {
		ProviderID string `json:"providerID"`
		ModelID    string `json:"modelID"`
		ID         string `json:"id"`
	} `json:"model"`
	Cost   *costValue `json:"cost"`
	Tokens *tokens    `json:"tokens"`
	Time   *struct {
		Created int64 `json:"created"`
		Updated int64 `json:"updated"`
	} `json:"time"`
	Error json.RawMessage `json:"error"`
}

func translateMessageABI(info json.RawMessage) (*abiv1.Message, error) {
	if len(info) == 0 {
		return nil, nil
	}
	var mi messageInfo
	if err := json.Unmarshal(info, &mi); err != nil {
		return nil, err
	}
	if mi.ID == "" {
		return nil, nil
	}
	msg := &abiv1.Message{Id: mi.ID, SessionId: mi.SessionID, Type: translateMessageRole(mi.Role)}
	if mi.Model != nil {
		id := mi.Model.ModelID
		if id == "" {
			id = mi.Model.ID
		}
		msg.Model = &abiv1.ModelRef{Id: id, Provider: mi.Model.ProviderID}
	}
	switch {
	case mi.Tokens != nil:
		msg.Cost = mi.Tokens.cost()
	case mi.Cost != nil:
		msg.Cost = &abiv1.Cost{}
	}
	if usd, ok := mi.Cost.usd(); ok {
		if msg.Cost == nil {
			msg.Cost = &abiv1.Cost{}
		}
		msg.Cost.CostUsd = usd
	}
	if mi.Time != nil && mi.Time.Created > 0 {
		msg.CreatedAt = millisToTS(mi.Time.Created)
	}
	if len(mi.Error) > 0 {
		msg.Error = translateErrorPayload(mi.Error)
	}
	return msg, nil
}

// translatePart maps opencode part shapes onto the closed 5-type contract
// union. Decoding goes through ocPart — the same shape normalizer the
// US-65.8 path uses — so both tool wire shapes (1.18 flat and legacy
// nested) and the state.time.{start,end} epoch anchors translate
// identically on both paths. Unknown part types ride the Custom valve
// (Kind "opencode.part.<type>", original payload preserved).
func translatePartABI(raw json.RawMessage) (*abiv1.Part, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	var p ocPart
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, err
	}
	if p.ID == "" && p.Type == "" {
		return nil, nil
	}
	out := &abiv1.Part{Id: p.ID}
	switch p.Type {
	case "text":
		out.Type = abiv1.PartType_PART_TYPE_TEXT
		out.Payload = &abiv1.Part_Text{Text: p.Text}
	case "reasoning":
		out.Type = abiv1.PartType_PART_TYPE_REASONING
		out.Payload = &abiv1.Part_Reasoning{Reasoning: p.Text}
	case "tool":
		if p.Tool == nil {
			return nil, nil
		}
		out.Type = abiv1.PartType_PART_TYPE_TOOL
		input, output := p.Tool.Input, p.Tool.Output
		if len(input) == 0 || len(output) == 0 {
			// Some flat-shape versions hoist input/output to the part
			// level instead of inside state; fall back to them.
			var hoisted struct {
				Input  json.RawMessage `json:"input"`
				Output json.RawMessage `json:"output"`
			}
			if json.Unmarshal(raw, &hoisted) == nil {
				if len(input) == 0 {
					input = hoisted.Input
				}
				if len(output) == 0 {
					output = hoisted.Output
				}
			}
		}
		tool := &abiv1.ToolPart{CallId: p.Tool.CallID, Name: p.Tool.Name, Input: input, Output: output}
		if p.Tool.State != nil {
			tool.State = &abiv1.ToolState{Status: mapToolStatus(p.Tool.State.Status), Error: p.Tool.State.Error}
			if p.Tool.State.StartedAt != nil {
				tool.State.StartedAt = timestamppb.New(*p.Tool.State.StartedAt)
			}
			if p.Tool.State.CompletedAt != nil {
				tool.State.CompletedAt = timestamppb.New(*p.Tool.State.CompletedAt)
			}
		}
		out.Payload = &abiv1.Part_Tool{Tool: tool}
	default:
		out.Type = abiv1.PartType_PART_TYPE_CUSTOM
		out.Payload = &abiv1.Part_Custom{Custom: &abiv1.CustomPart{Kind: "opencode.part." + p.Type, Data: raw}}
	}
	return out, nil
}

// acpToolStatusToABI is the single ACP-status -> ABI-enum table (the
// Stage A consolidation point: every tool-status translation in this
// file routes through it — mapToolStatus for native history strings,
// toolPartPayload for the typed lifecycle constants — so status
// vocabulary changes land here and in acpvocab.go, not in per-caller
// switches).
func acpToolStatusToABI(st AcpToolStatus) abiv1.ToolStatus {
	switch st {
	case AcpToolStatusPending:
		return abiv1.ToolStatus_TOOL_STATUS_PENDING
	case AcpToolStatusInProgress:
		return abiv1.ToolStatus_TOOL_STATUS_RUNNING
	case AcpToolStatusCompleted:
		return abiv1.ToolStatus_TOOL_STATUS_COMPLETED
	case AcpToolStatusFailed:
		return abiv1.ToolStatus_TOOL_STATUS_ERROR
	default:
		return abiv1.ToolStatus_TOOL_STATUS_UNSPECIFIED
	}
}

// mapToolStatus routes native status strings through the vocabulary's
// strict normalizer; unrecognized strings (including an empty status
// field) keep the historical UNSPECIFIED default — the strict form
// exists so a miss is visible, never silently coerced to pending.
func mapToolStatus(s string) abiv1.ToolStatus {
	if st, ok := AcpToolStatusFromNativeStrict(s); ok {
		return acpToolStatusToABI(st)
	}
	return abiv1.ToolStatus_TOOL_STATUS_UNSPECIFIED
}

func translateMessageRole(role string) abiv1.MessageType {
	switch role {
	case "user":
		return abiv1.MessageType_MESSAGE_TYPE_USER
	case "assistant":
		return abiv1.MessageType_MESSAGE_TYPE_ASSISTANT
	case "system":
		return abiv1.MessageType_MESSAGE_TYPE_SYSTEM
	default:
		return abiv1.MessageType_MESSAGE_TYPE_UNSPECIFIED
	}
}

// stepModelRef is the model attribution shape on step-start events
// (both generations: V1 {id, modelID, providerID}; 2.x {id, providerID}).
type stepModelRef struct {
	ID         string `json:"id"`
	ModelID    string `json:"modelID"`
	ProviderID string `json:"providerID"`
}

func translateStepModel(m *stepModelRef) *abiv1.ModelRef {
	if m == nil {
		return nil
	}
	id := m.ModelID
	if id == "" {
		id = m.ID
	}
	return &abiv1.ModelRef{Id: id, Provider: m.ProviderID}
}

// translateSessionDiff maps session.diff file entries to FileChange part
// events (design 0049 rule 4: patch text authoritative). An empty diff
// carries nothing projectable.
func translateSessionDiff(env sseEnvelope, evt *abiv1.Event) (*abiv1.Event, bool, error) {
	var p struct {
		SessionID string `json:"sessionID"`
		Diff      []struct {
			Path   string `json:"path"`
			Status string `json:"status"`
			Patch  string `json:"patch"`
			Before string `json:"before"`
			After  string `json:"after"`
		} `json:"diff"`
	}
	if err := json.Unmarshal(env.Properties, &p); err != nil {
		return nil, true, fmt.Errorf("session.diff: %w", err)
	}
	if len(p.Diff) == 0 {
		return nil, false, nil
	}
	// One event per file entry; the caller (projection) folds by path.
	first := p.Diff[0]
	evt.Type = abiv1.EventType_EVENT_TYPE_PART_END
	evt.SessionId = p.SessionID
	evt.Part = &abiv1.Part{
		Type: abiv1.PartType_PART_TYPE_FILE_CHANGE,
		Payload: &abiv1.Part_FileChange{FileChange: &abiv1.FileDiff{
			Path:   first.Path,
			Status: mapChangeStatus(first.Status),
			Patch:  first.Patch,
		}},
	}
	return evt, true, nil
}

func mapChangeStatus(s string) abiv1.ChangeStatus {
	switch s {
	case "added":
		return abiv1.ChangeStatus_CHANGE_STATUS_ADDED
	case "modified":
		return abiv1.ChangeStatus_CHANGE_STATUS_MODIFIED
	case "deleted":
		return abiv1.ChangeStatus_CHANGE_STATUS_DELETED
	case "renamed":
		return abiv1.ChangeStatus_CHANGE_STATUS_RENAMED
	default:
		return abiv1.ChangeStatus_CHANGE_STATUS_UNSPECIFIED
	}
}

// nextStreamIDs decodes the id fields of the session.next.* streaming
// families. The pinned opencode's wire format (#1288 fix 2, captured live
// on production): text events carry textID + assistantMessageID; reasoning
// carries reasoningID + assistantMessageID; tool carries callID +
// assistantMessageID. The original decoder read partID/messageID — names
// that appear on NO pinned-version frame — so every live part event
// arrived with empty IDs: the frontend could not key, attribute, or delta
// a single part (its live renderer needs partID to upsert and messageID
// to partition per message). Legacy names stay as fallbacks for older
// builds; firstNonEmpty picks whichever the wire carries.
type nextStreamIDs struct {
	SessionID          string `json:"sessionID"`
	AssistantMessageID string `json:"assistantMessageID"`
	MessageID          string `json:"messageID"`
	PartID             string `json:"partID"`
	TextID             string `json:"textID"`
	ReasoningID        string `json:"reasoningID"`
	CallID             string `json:"callID"`
	Text               string `json:"text"`
	Delta              string `json:"delta"`
}

func (p *nextStreamIDs) messageID() string { return firstNonEmpty(p.AssistantMessageID, p.MessageID) }

// derivedTextPartID reconstructs the text part's contract identity on
// the 2.x flat wire (#2469 iteration 2): the session.text.* family
// carries no part id, only assistantMessageID + ordinal. Deterministic
// across started/delta/ended — all three derive the SAME id from the
// SAME keys, which is the whole join — and unique per text section
// (the ordinal distinguishes sections within one message, so a
// text→tool→text turn yields two distinct parts). The txt_ prefix
// cannot collide with harness-issued tool part ids (call_/part_
// families) or the 2.4.x wire's own tx_/rs_ ids.
func derivedTextPartID(assistantMessageID string, ordinal int) string {
	return fmt.Sprintf("txt_%s_%d", assistantMessageID, ordinal)
}

func translateNextText(env sseEnvelope, evt *abiv1.Event) (*abiv1.Event, bool, error) {
	var p nextStreamIDs
	if err := json.Unmarshal(env.Properties, &p); err != nil {
		return nil, true, fmt.Errorf("%s: %w", env.Type, err)
	}
	partID := firstNonEmpty(p.TextID, p.PartID)
	switch env.Type {
	case "session.next.text.started":
		evt.Type = abiv1.EventType_EVENT_TYPE_PART_START
		evt.Part = &abiv1.Part{Id: partID, Type: abiv1.PartType_PART_TYPE_TEXT, Payload: &abiv1.Part_Text{Text: p.Text}}
	case "session.next.text.delta":
		evt.Type = abiv1.EventType_EVENT_TYPE_PART_DELTA
		evt.Delta = firstNonEmpty(p.Delta, p.Text)
	case "session.next.text.ended":
		evt.Type = abiv1.EventType_EVENT_TYPE_PART_END
		evt.Part = &abiv1.Part{Id: partID, Type: abiv1.PartType_PART_TYPE_TEXT, Payload: &abiv1.Part_Text{Text: p.Text}}
	}
	evt.SessionId = p.SessionID
	evt.MessageId = p.messageID()
	evt.PartId = partID
	return evt, evt.SessionId != "" || evt.MessageId != "", nil
}

// translateNextReasoning maps the pinned opencode's reasoning stream
// (session.next.reasoning.started/ended; a delta family may exist on
// other providers and is translated defensively). Captured wire: rs_…
// reasoningID + assistantMessageID (#1288 fix 2 capture). Previously
// these fell through the Custom valve with no IDs and no message
// attribution — reasoning never rendered live.
func translateNextReasoning(env sseEnvelope, evt *abiv1.Event) (*abiv1.Event, bool, error) {
	var p nextStreamIDs
	if err := json.Unmarshal(env.Properties, &p); err != nil {
		return nil, true, fmt.Errorf("%s: %w", env.Type, err)
	}
	partID := firstNonEmpty(p.ReasoningID, p.PartID)
	switch env.Type {
	case "session.next.reasoning.started":
		evt.Type = abiv1.EventType_EVENT_TYPE_PART_START
		evt.Part = &abiv1.Part{Id: partID, Type: abiv1.PartType_PART_TYPE_REASONING, Payload: &abiv1.Part_Reasoning{Reasoning: p.Text}}
	case "session.next.reasoning.delta":
		// NOTE: semantics differ per consumer — the authority's fold
		// finds the reasoning part by ID and OVERWRITES its payload with
		// the delta text (a transient REASONING-typed part carrying a
		// TEXT payload until reasoning.ended repairs it); the frontend
		// fold appends only to TEXT parts and no-ops the miss. Not
		// reachable on the pinned captures (reasoning arrives as
		// started/ended only); translated for taxonomy completeness.
		evt.Type = abiv1.EventType_EVENT_TYPE_PART_DELTA
		evt.Delta = firstNonEmpty(p.Delta, p.Text)
	case "session.next.reasoning.ended":
		evt.Type = abiv1.EventType_EVENT_TYPE_PART_END
		evt.Part = &abiv1.Part{Id: partID, Type: abiv1.PartType_PART_TYPE_REASONING, Payload: &abiv1.Part_Reasoning{Reasoning: p.Text}}
	}
	evt.SessionId = p.SessionID
	evt.MessageId = p.messageID()
	evt.PartId = partID
	return evt, evt.SessionId != "" || evt.MessageId != "", nil
}

// translateNextTool maps the pinned opencode's tool-call stream to the
// contract tool part lifecycle: tool.called/input.started → PART_START
// (name+input, memoized by callID); tool.input.delta/ended → DROPPED
// (the contract has no tool-input delta event; nothing accumulates);
// tool.success | tool.failure → PART_END carrying the memoized name +
// input plus the decoded result (content[]/structured on success, the
// error text on failure). Captured wire: callID + assistantMessageID +
// tool name + input object (#1288 fix 2 capture).
func (t *ABITranslator) translateNextTool(env sseEnvelope, evt *abiv1.Event) (*abiv1.Event, bool, error) {
	// #1291 r1: the pinned success frame carries the result as content[]
	// (text items) + structured{exit,...} — NOT `output`.
	var p struct {
		nextStreamIDs
		Tool       string              `json:"tool"`
		Name       string              `json:"name"`
		Input      json.RawMessage     `json:"input"`
		Output     json.RawMessage     `json:"output"`
		Content    *[]ocContentItem    `json:"content"`
		Structured *ocStructuredResult `json:"structured"`
		Error      *ocToolError        `json:"error"`
	}
	if err := json.Unmarshal(env.Properties, &p); err != nil {
		return nil, true, fmt.Errorf("%s: %w", env.Type, err)
	}
	partID := firstNonEmpty(p.CallID, p.PartID)
	name := firstNonEmpty(p.Tool, p.Name)
	switch env.Type {
	case "session.next.tool.called", "session.next.tool.input.started":
		if partID != "" {
			t.rememberTool(p.SessionID, partID, name, p.Input)
		}
		evt.Type = abiv1.EventType_EVENT_TYPE_PART_START
		evt.Part = &abiv1.Part{Id: partID, Type: abiv1.PartType_PART_TYPE_TOOL, Payload: toolPartPayload(name, partID, p.Input, nil, AcpToolStatusInProgress)}
	case "session.next.tool.input.delta", "session.next.tool.input.ended":
		// Dropped deliberately: the contract has no tool-input delta
		// event and nothing accumulates here — the part's input is
		// carried by the START frame and the result by the END frame.
		return nil, false, nil
	case "session.next.tool.success":
		// The success frame carries NO name/input (pinned wire) — recall
		// the START's memo so the END emits the COMPLETE part; consumers
		// upsert by callID and would otherwise wipe the bubble. MEMO MISS
		// (translator restart mid-turn, dropped frame): DROP the END — the
		// running bubble survives until the next history reconcile; a
		// nameless END would wipe it (the r1 bug class).
		memo := t.recallTool(p.SessionID, partID)
		if memo.Name == "" && name == "" {
			return nil, false, nil
		}
		evt.Type = abiv1.EventType_EVENT_TYPE_PART_END
		evt.Part = &abiv1.Part{Id: partID, Type: abiv1.PartType_PART_TYPE_TOOL,
			Payload: toolPartPayload(firstNonEmpty(name, memo.Name), partID, rawOr(p.Input, memo.Input), toolResultOutput(p.Content, p.Structured), AcpToolStatusCompleted)}
	case "session.next.tool.failure":
		memo := t.recallTool(p.SessionID, partID)
		if memo.Name == "" && name == "" {
			return nil, false, nil // memo miss: drop rather than wipe
		}
		evt.Type = abiv1.EventType_EVENT_TYPE_PART_END
		var errOut json.RawMessage
		if p.Error != nil {
			errOut = marshalOrEmpty(map[string]any{"error": p.Error.Message})
		}
		// Failure output: the ERROR TEXT wins — a failure frame
		// carrying content[] must not silently drop the error.
		failureOut := errOut
		if failureOut == nil {
			failureOut = toolResultOutput(p.Content, p.Structured)
		}
		evt.Part = &abiv1.Part{Id: partID, Type: abiv1.PartType_PART_TYPE_TOOL,
			Payload: toolPartPayload(firstNonEmpty(name, memo.Name), partID, rawOr(p.Input, memo.Input), failureOut, AcpToolStatusFailed)}
	default:
		return nil, false, nil
	}
	evt.SessionId = p.SessionID
	evt.MessageId = p.messageID()
	evt.PartId = partID
	return evt, evt.SessionId != "" || evt.MessageId != "", nil
}

// ocContentItem and ocStructuredResult are the pinned success frame's
// result fields (named once — the wire shapes recur on both the tool
// success and failure paths).
type ocContentItem struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

type ocStructuredResult struct {
	Exit      int  `json:"exit"`
	Truncated bool `json:"truncated"`
}

type ocToolError struct {
	Type    string `json:"type"`
	Message string `json:"message"`
}

// toolResultOutput flattens the pinned success frame's content[] +
// structured{exit} into the contract ToolPart output JSON — the shape
// the persisted-part path (translateTool) produces for flat-state tool
// parts: {"output":"joined text","exit":0}.
func toolResultOutput(content *[]ocContentItem, structured *ocStructuredResult) json.RawMessage {
	if content == nil && structured == nil {
		return nil
	}
	out := map[string]any{}
	if content != nil {
		texts := make([]string, 0, len(*content))
		for _, c := range *content {
			if c.Text != "" {
				texts = append(texts, c.Text)
			}
		}
		out["output"] = strings.Join(texts, "\n")
	}
	if structured != nil {
		out["exit"] = structured.Exit
	}
	return marshalOrEmpty(out)
}

// toolPartPayload builds the contract ToolPart payload shared by the
// tool lifecycle translations. Status is a vocabulary constant mapped
// by the shared acpToolStatusToABI table.
func toolPartPayload(name, callID string, input, output json.RawMessage, status AcpToolStatus) *abiv1.Part_Tool {
	tp := &abiv1.ToolPart{CallId: callID, Name: name}
	if len(input) > 0 {
		tp.Input = input
	}
	if len(output) > 0 {
		tp.Output = output
	}
	tp.State = &abiv1.ToolState{Status: acpToolStatusToABI(status)}
	return &abiv1.Part_Tool{Tool: tp}
}

func marshalOrEmpty(v any) json.RawMessage {
	b, _ := json.Marshal(v)
	return b
}

func translateQuestionAsked(d *Dialect, env sseEnvelope, evt *abiv1.Event) (*abiv1.Event, bool, error) {
	req, err := d.ParseQuestionRequest(env.Type, env.Properties)
	if err != nil {
		return nil, true, err
	}
	evt.Type = abiv1.EventType_EVENT_TYPE_INPUT_REQUEST
	evt.SessionId = req.SessionID
	evt.Input = &abiv1.InputRequest{Id: req.ID, SessionId: req.SessionID, Kind: abiv1.InputKind_INPUT_KIND_QUESTION}
	if len(req.Questions) > 0 {
		q := req.Questions[0]
		evt.Input.Question = q.Question
		evt.Input.Header = q.Header
		evt.Input.Multiple = q.Multiple
		evt.Input.Custom = q.Custom
		for _, o := range q.Options {
			evt.Input.Options = append(evt.Input.Options, &abiv1.InputOption{Label: o.Label, Description: o.Description})
		}
	}
	return evt, true, nil
}

func translatePermissionAsked(d *Dialect, env sseEnvelope, evt *abiv1.Event) (*abiv1.Event, bool, error) {
	req, err := d.ParsePermissionRequest(env.Type, env.Properties)
	if err != nil {
		return nil, true, err
	}
	evt.Type = abiv1.EventType_EVENT_TYPE_INPUT_REQUEST
	evt.SessionId = req.SessionID
	evt.Input = &abiv1.InputRequest{
		Id: req.ID, SessionId: req.SessionID, Kind: abiv1.InputKind_INPUT_KIND_PERMISSION,
		Permission: req.Permission, Patterns: req.Patterns, Always: req.Always,
	}
	if req.Tool != nil {
		evt.Input.Tool = &abiv1.ToolRef{MessageId: req.Tool.MessageID, CallId: req.Tool.CallID}
	}
	return evt, true, nil
}

func translateInputResolved(env sseEnvelope, evt *abiv1.Event, idField string) (*abiv1.Event, bool, error) {
	var p struct {
		ID        string `json:"id"`
		SessionID string `json:"sessionID"`
	}
	if err := json.Unmarshal(env.Properties, &p); err != nil {
		return nil, true, fmt.Errorf("%s: %w", env.Type, err)
	}
	evt.Type = abiv1.EventType_EVENT_TYPE_INPUT_RESOLVED
	evt.SessionId = p.SessionID
	evt.Input = &abiv1.InputRequest{Id: p.ID, SessionId: p.SessionID}
	return evt, p.ID != "", nil
}

// bindPartIDs lifts the part envelope's IDs onto the event (I12).
func bindPartIDs(evt *abiv1.Event, raw json.RawMessage) {
	var p struct {
		MessageID string `json:"messageID"`
		SessionID string `json:"sessionID"`
	}
	if json.Unmarshal(raw, &p) == nil {
		if evt.MessageId == "" {
			evt.MessageId = p.MessageID
		}
		if evt.SessionId == "" {
			evt.SessionId = p.SessionID
		}
	}
}

func translateErrorPayload(raw json.RawMessage) *abiv1.Error {
	if len(raw) == 0 {
		return nil
	}
	var errStr string
	if json.Unmarshal(raw, &errStr) == nil {
		return &abiv1.Error{Message: errStr}
	}
	var errObj struct {
		Type    string `json:"type"`
		Message string `json:"message"`
	}
	if json.Unmarshal(raw, &errObj) == nil && (errObj.Message != "" || errObj.Type != "") {
		return &abiv1.Error{Code: errObj.Type, Message: errObj.Message}
	}
	return nil
}

func mapSessionStatus(s string) abiv1.SessionStatus {
	switch s {
	case "idle":
		return abiv1.SessionStatus_SESSION_STATUS_IDLE
	case "busy", "retry":
		return abiv1.SessionStatus_SESSION_STATUS_BUSY
	case "error":
		return abiv1.SessionStatus_SESSION_STATUS_ERROR
	case "compacting":
		return abiv1.SessionStatus_SESSION_STATUS_COMPACTING
	default:
		return abiv1.SessionStatus_SESSION_STATUS_UNSPECIFIED
	}
}

// rawOr returns a if non-empty, else b (RawMessage flavor of
// firstNonEmpty for json.RawMessage fields).
func rawOr(a, b json.RawMessage) json.RawMessage {
	if len(a) > 0 {
		return a
	}
	return b
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}

func millisToTS(ms int64) *timestamppb.Timestamp { return timestamppb.New(time.UnixMilli(ms)) }

// ocMeta245 is the 2.x tool terminal frame's metadata block (the
// success frame carries {status, truncated, exit} there — the V1
// structured{} fields moved).
type ocMeta245 struct {
	Status    string `json:"status"`
	Truncated bool   `json:"truncated"`
	Exit      int    `json:"exit"`
}

// hasV2PermissionShape discriminates the generation of a
// permission.asked payload: the 2.x shape carries the action field
// (V1 carried permission). Same type name, different payloads — the
// discriminator is the field, never the event name.
func hasV2PermissionShape(props json.RawMessage) bool {
	if len(props) == 0 {
		return false
	}
	var probe struct {
		Action     string `json:"action"`
		Permission string `json:"permission"`
	}
	if err := json.Unmarshal(props, &probe); err != nil {
		return false
	}
	return probe.Action != "" && probe.Permission == ""
}
