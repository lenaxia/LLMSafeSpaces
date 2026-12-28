// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package wire

import (
	"bytes"
	"encoding/json"
	"fmt"
)

// The V2 (opencode 2.x) wire generation. Everything in this file decodes
// the 2.x /api/event SSE surface; the V1 decoders above stay untouched so
// a 1.18.35 fleet keeps working through the port (dual-stack by design —
// see the package doc). Wire evidence: the v2.4.5 release binary, captured
// live in ../testdata/sse_events_2_4_5_live.jsonl (a happy two-round turn)
// and sse_events_2_4_5_asks_live.jsonl (permission + form asks, mid-turn
// interrupt); the taxonomy is pinned against the spec fixture
// ../testdata/openapi-2.4.5.json (TestV2Taxonomy_MatchesSpec).
//
// Envelope (empirical, and where it corrects the upgrade analysis):
//   - Frames are `data: {json}` ONLY. There is no SSE `event:` field; the
//     type rides the body (`"type"`), and `: heartbeat` comments idle the
//     connection. The V1 data:-only parser shape carries over.
//   - Body: {id, created?, metadata?, type, location?, data:{payload},
//     durable?}. The payload moved from V1 `properties` to `data`.
//   - `durable {aggregateID, seq, version}` marks persisted events: seq is
//     per-session strictly monotonic (the event-log ordering; B5's
//     monotonicity contract). Ephemeral events carry no durable.
//   - The type set is the 101-type enum from the spec's /api/event types
//     query parameter, plus `server.connected` (connection-lifecycle,
//     observed on the wire, absent from the filter enum).

// EnvelopeV2 is the 2.x /api/event SSE envelope shared by all event types.
type EnvelopeV2 struct {
	ID       string          `json:"id"`
	Created  int64           `json:"created"`
	Metadata json.RawMessage `json:"metadata"`
	Type     string          `json:"type"`
	Location *LocationRef    `json:"location"`
	Data     json.RawMessage `json:"data"`
	Durable  *Durable        `json:"durable"`
}

// LocationRef names the directory (project) an event belongs to.
type LocationRef struct {
	Directory string `json:"directory"`
}

// Durable is the persisted-event marker: the aggregate (session) that owns
// the event, its per-aggregate sequence number, and the payload version.
type Durable struct {
	AggregateID string `json:"aggregateID"`
	Seq         int64  `json:"seq"`
	Version     int64  `json:"version"`
}

// V2 event-type constants — the Rule-12 seam for consumers (never raw
// strings; repolint's agent-event-literals gate). This is the load-bearing
// rename set from the port analysis; the full 101-type taxonomy is
// knownEventTypesV2 below.
const (
	EventTypeV2ServerConnected = "server.connected"

	EventTypeV2SessionCreated = "session.created"

	EventTypeV2InboxEnqueued  = "session.inbox.enqueued"
	EventTypeV2InboxDelivered = "session.inbox.delivered"

	EventTypeV2ExecutionStarted     = "session.execution.started"
	EventTypeV2ExecutionSucceeded   = "session.execution.succeeded"
	EventTypeV2ExecutionFailed      = "session.execution.failed"
	EventTypeV2ExecutionInterrupted = "session.execution.interrupted"

	EventTypeV2StepStarted = "session.step.started"
	EventTypeV2StepEnded   = "session.step.ended"
	EventTypeV2StepFailed  = "session.step.failed"

	EventTypeV2TextStarted = "session.text.started"
	EventTypeV2TextDelta   = "session.text.delta"
	EventTypeV2TextEnded   = "session.text.ended"

	EventTypeV2ToolInputStarted = "session.tool.input.started"
	EventTypeV2ToolInputDelta   = "session.tool.input.delta"
	EventTypeV2ToolInputEnded   = "session.tool.input.ended"
	EventTypeV2ToolCalled       = "session.tool.called"
	EventTypeV2ToolProgress     = "session.tool.progress"
	EventTypeV2ToolSuccess      = "session.tool.success"
	EventTypeV2ToolFailed       = "session.tool.failed"

	EventTypeV2UsageUpdated = "session.usage.updated"

	EventTypeV2PermissionAsked   = "permission.asked"
	EventTypeV2PermissionReplied = "permission.replied"
	EventTypeV2FormCreated       = "form.created"
	EventTypeV2FormReplied       = "form.replied"
	EventTypeV2FormCancelled     = "form.cancelled"

	EventTypeV2CompactionStarted = "session.compaction.started"
	EventTypeV2CompactionEnded   = "session.compaction.ended"
	EventTypeV2CompactionFailed  = "session.compaction.failed"
)

// knownEventTypesV2 is the 2.x event taxonomy, pinned verbatim from the
// v2.4.5 spec's /api/event `types` query-parameter enum (101 types) plus
// server.connected (wire-observed connection event, not in the filter
// enum). TestV2Taxonomy_MatchesSpec diffs this set against the spec
// fixture, so an upstream taxonomy change fails CI loudly instead of
// drifting (the #739 discipline, extended to the spec).
//
// Unlike the V1 set there is no version-suffix tolerance: 2.x type names
// are unsuffixed on the wire (store versioning rides durable.version).
var knownEventTypesV2 = map[string]bool{
	"location.shutdown":              true,
	"models-dev.refreshed":           true,
	"credential.updated":             true,
	"credential.switched":            true,
	"integration.updated":            true,
	"provider.updated":               true,
	"model.updated":                  true,
	"agent.updated":                  true,
	"session.created":                true,
	"session.agent.selected":         true,
	"session.model.selected":         true,
	"session.moved":                  true,
	"session.renamed":                true,
	"session.metadata.updated":       true,
	"session.permissions":            true,
	"session.viewed":                 true,
	"session.archived":               true,
	"session.unarchived":             true,
	"session.usage.updated":          true,
	"session.deleted":                true,
	"session.forked":                 true,
	"session.inbox.delivered":        true,
	"session.inbox.enqueued":         true,
	"session.inbox.cancelled":        true,
	"session.inbox.delivery.changed": true,
	"session.execution.started":      true,
	"session.execution.succeeded":    true,
	"session.execution.failed":       true,
	"session.execution.interrupted":  true,
	"session.instructions.updated":   true,
	"session.synthetic":              true,
	"session.skill.activated":        true,
	"session.shell.started":          true,
	"session.shell.ended":            true,
	"session.step.started":           true,
	"session.step.first-token":       true,
	"session.step.streamed":          true,
	"session.step.ended":             true,
	"session.step.failed":            true,
	"session.text.started":           true,
	"session.text.delta":             true,
	"session.text.ended":             true,
	"session.reasoning.started":      true,
	"session.reasoning.delta":        true,
	"session.reasoning.ended":        true,
	"session.tool.input.started":     true,
	"session.tool.input.delta":       true,
	"session.tool.input.ended":       true,
	"session.tool.called":            true,
	"session.tool.durable":           true,
	"session.tool.progress":          true,
	"session.tool.success":           true,
	"session.tool.failed":            true,
	"session.retry.scheduled":        true,
	"session.compaction.started":     true,
	"session.compaction.delta":       true,
	"session.compaction.ended":       true,
	"session.compaction.failed":      true,
	"session.revert.staged":          true,
	"session.revert.cleared":         true,
	"session.revert.committed":       true,
	"filesystem.changed":             true,
	"reference.updated":              true,
	"permission.asked":               true,
	"permission.replied":             true,
	"plugin.updated":                 true,
	"project.updated":                true,
	"worktree.updated":               true,
	"worktree.resolved":              true,
	"command.updated":                true,
	"config.updated":                 true,
	"skill.updated":                  true,
	"pty.created":                    true,
	"pty.updated":                    true,
	"pty.exited":                     true,
	"pty.deleted":                    true,
	"persistent-pty.added":           true,
	"persistent-pty.removed":         true,
	"persistent-pty.updated":         true,
	"shell.created":                  true,
	"shell.exited":                   true,
	"shell.deleted":                  true,
	"experimental.job.updated":       true,
	"form.created":                   true,
	"form.replied":                   true,
	"form.cancelled":                 true,
	"websearch.updated":              true,
	"experimental.push.updated":      true,
	"artifact.updated":               true,
	"session.status":                 true,
	"session.idle":                   true,
	"tui.prompt.append":              true,
	"tui.command.execute":            true,
	"tui.toast.show":                 true,
	"tui.session.select":             true,
	"installation.updated":           true,
	"installation.update-available":  true,
	"vcs.branch.updated":             true,
	"mcp.status.changed":             true,
	"mcp.resources.changed":          true,
	"experimental.mcp.event":         true,
	"server.connected":               true,
}

// IsKnownEventTypeV2 reports whether eventType belongs to the pinned 2.x
// taxonomy. Unknown types are the drift signal consumers count and warn
// on — same contract as the V1 IsKnownEventType.
func IsKnownEventTypeV2(eventType string) bool {
	return knownEventTypesV2[eventType]
}

// ParseEnvelopeV2 decodes one raw SSE data payload into the 2.x envelope.
func ParseEnvelopeV2(raw []byte) (EnvelopeV2, error) {
	var env EnvelopeV2
	if err := json.Unmarshal(raw, &env); err != nil {
		return EnvelopeV2{}, fmt.Errorf("v2 event envelope undecodable: %w", err)
	}
	if env.Type == "" {
		return EnvelopeV2{}, fmt.Errorf("v2 event envelope lacks type")
	}
	return env, nil
}

// StepUsageV2 is the per-step usage signal: the 2.x step.ended/step.failed
// events carry the step's token accounting directly in the payload (no
// part indirection).
type StepUsageV2 struct {
	SessionID string
	MessageID string
	Tokens    Tokens
	Finish    string
	Failed    bool
	ErrorType string
	ErrorMsg  string
}

// ParseStepUsageV2 decodes a session.step.ended or session.step.failed
// event. ok=false for every other event type (no usage claimed). err is
// non-nil when the event type claims usage but the payload fails to
// decode — wire drift, must surface (same contract as ParseStepUsage).
func ParseStepUsageV2(eventType string, raw []byte) (StepUsageV2, bool, error) {
	if eventType != EventTypeV2StepEnded && eventType != EventTypeV2StepFailed {
		return StepUsageV2{}, false, nil
	}
	env, err := ParseEnvelopeV2(raw)
	if err != nil {
		return StepUsageV2{}, false, err
	}
	if len(env.Data) == 0 {
		return StepUsageV2{}, false, fmt.Errorf("%s event lacks data payload", eventType)
	}
	var p struct {
		SessionID          string  `json:"sessionID"`
		AssistantMessageID string  `json:"assistantMessageID"`
		Finish             string  `json:"finish"`
		Tokens             *Tokens `json:"tokens"`
		Error              *struct {
			Type    string `json:"type"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(env.Data, &p); err != nil {
		return StepUsageV2{}, false, fmt.Errorf("%s data undecodable: %w", eventType, err)
	}
	if p.SessionID == "" {
		return StepUsageV2{}, false, fmt.Errorf("%s event lacks sessionID", eventType)
	}
	u := StepUsageV2{
		SessionID: p.SessionID,
		MessageID: p.AssistantMessageID,
		Finish:    p.Finish,
		Failed:    eventType == EventTypeV2StepFailed,
	}
	if p.Tokens != nil {
		u.Tokens = *p.Tokens
	}
	if p.Error != nil {
		u.ErrorType = p.Error.Type
		u.ErrorMsg = p.Error.Message
	}
	return u, true, nil
}

// SessionUsageV2 is the 2.x session-level CUMULATIVE usage signal
// (session.usage.updated). Unlike V1 SessionUsage there is no model
// attribution on this event — on 2.x the model rides
// session.step.started's model field (ParseStepModelV2).
type SessionUsageV2 struct {
	SessionID    string
	InputTokens  int64
	OutputTokens int64
	CostUSD      float64
	// CostMalformed mirrors the V1 decoder's drift flag.
	CostMalformed bool
}

// ParseSessionUsageV2 decodes a session.usage.updated event. ok=false for
// every other type; err non-nil on payload drift.
func ParseSessionUsageV2(eventType string, raw []byte) (SessionUsageV2, bool, error) {
	if eventType != EventTypeV2UsageUpdated {
		return SessionUsageV2{}, false, nil
	}
	env, err := ParseEnvelopeV2(raw)
	if err != nil {
		return SessionUsageV2{}, false, err
	}
	if len(env.Data) == 0 {
		return SessionUsageV2{}, false, fmt.Errorf("session.usage.updated lacks data payload")
	}
	var p struct {
		SessionID string          `json:"sessionID"`
		Cost      json.RawMessage `json:"cost"`
		Tokens    *struct {
			Input  int64 `json:"input"`
			Output int64 `json:"output"`
		} `json:"tokens"`
	}
	if err := json.Unmarshal(env.Data, &p); err != nil {
		return SessionUsageV2{}, false, fmt.Errorf("session.usage.updated data undecodable: %w", err)
	}
	if p.SessionID == "" {
		return SessionUsageV2{}, false, fmt.Errorf("session.usage.updated lacks sessionID")
	}
	u := SessionUsageV2{SessionID: p.SessionID}
	if p.Tokens != nil {
		u.InputTokens = p.Tokens.Input
		u.OutputTokens = p.Tokens.Output
	}
	if len(p.Cost) > 0 {
		trimmed := bytes.TrimSpace(p.Cost)
		var costFloat float64
		if json.Unmarshal(trimmed, &costFloat) == nil {
			u.CostUSD = costFloat
		} else {
			var costObj struct {
				Cost float64 `json:"cost"`
			}
			if json.Unmarshal(trimmed, &costObj) == nil {
				u.CostUSD = costObj.Cost
			} else {
				u.CostMalformed = true
			}
		}
	}
	return u, true, nil
}

// StepModelV2 is the model attribution for one assistant step — the 2.x
// replacement for session.updated's info.model (ParseStepStartedV2).
type StepModelV2 struct {
	SessionID  string
	MessageID  string
	ModelID    string
	ProviderID string
	Agent      string
}

// ParseStepModelV2 decodes a session.step.started event's model
// attribution {sessionID, assistantMessageID, agent, model:{id,
// providerID}}.
func ParseStepModelV2(eventType string, raw []byte) (StepModelV2, bool, error) {
	if eventType != EventTypeV2StepStarted {
		return StepModelV2{}, false, nil
	}
	env, err := ParseEnvelopeV2(raw)
	if err != nil {
		return StepModelV2{}, false, err
	}
	var p struct {
		SessionID          string `json:"sessionID"`
		AssistantMessageID string `json:"assistantMessageID"`
		Agent              string `json:"agent"`
		Model              *struct {
			ID         string `json:"id"`
			ProviderID string `json:"providerID"`
		} `json:"model"`
	}
	if err := json.Unmarshal(env.Data, &p); err != nil {
		return StepModelV2{}, false, fmt.Errorf("session.step.started data undecodable: %w", err)
	}
	if p.SessionID == "" {
		return StepModelV2{}, false, fmt.Errorf("session.step.started lacks sessionID")
	}
	m := StepModelV2{
		SessionID: p.SessionID,
		MessageID: p.AssistantMessageID,
		Agent:     p.Agent,
	}
	if p.Model != nil {
		m.ModelID = p.Model.ID
		m.ProviderID = p.Model.ProviderID
	}
	return m, true, nil
}

// ExecutionV2 is the 2.x turn-lifecycle classification: one
// session.execution.{started,succeeded,failed,interrupted} event. The
// four-value outcome vocabulary replaces V1's session.status busy/idle
// five-value enum AND the #1732 abort asymmetry:
// execution.interrupted {reason:"user"} is the first-class user-abort
// marker (V1 needed MessageAbortedError-vs-finish-unknown heuristics).
type ExecutionV2 struct {
	SessionID string
	Outcome   string // "started" | "succeeded" | "failed" | "interrupted"
	Reason    string // observed on interrupted ("user"); empty otherwise
	// ErrorType / ErrorMsg are a failed execution's error record
	// ({type, message} — e.g. provider.invalid-output on a severed stream,
	// provider.invalid-request on a provider policy refusal). Empty when
	// the frame carries none.
	ErrorType string
	ErrorMsg  string
}

// ParseExecutionV2 decodes a session.execution.* lifecycle event.
func ParseExecutionV2(eventType string, raw []byte) (ExecutionV2, bool, error) {
	var outcome string
	switch eventType {
	case EventTypeV2ExecutionStarted:
		outcome = "started"
	case EventTypeV2ExecutionSucceeded:
		outcome = "succeeded"
	case EventTypeV2ExecutionFailed:
		outcome = "failed"
	case EventTypeV2ExecutionInterrupted:
		outcome = "interrupted"
	default:
		return ExecutionV2{}, false, nil
	}
	env, err := ParseEnvelopeV2(raw)
	if err != nil {
		return ExecutionV2{}, false, err
	}
	var p struct {
		SessionID string `json:"sessionID"`
		Reason    string `json:"reason"`
		Error     *struct {
			Type    string `json:"type"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(env.Data, &p); err != nil {
		return ExecutionV2{}, false, fmt.Errorf("%s data undecodable: %w", eventType, err)
	}
	if p.SessionID == "" {
		return ExecutionV2{}, false, fmt.Errorf("%s event lacks sessionID", eventType)
	}
	return executionV2(p.SessionID, outcome, p.Reason, p.Error), true, nil
}

// InboxV2 is the 2.x inbox admission signal — the replacement for V1's
// session.next.prompt.admitted (enqueued) / .prompted (delivered).
type InboxV2 struct {
	SessionID string
	InboxID   string
	Kind      string // "enqueued" | "delivered"
}

// ParseInboxV2 decodes a session.inbox.enqueued or .delivered event.
func ParseInboxV2(eventType string, raw []byte) (InboxV2, bool, error) {
	var kind string
	switch eventType {
	case EventTypeV2InboxEnqueued:
		kind = "enqueued"
	case EventTypeV2InboxDelivered:
		kind = "delivered"
	default:
		return InboxV2{}, false, nil
	}
	env, err := ParseEnvelopeV2(raw)
	if err != nil {
		return InboxV2{}, false, err
	}
	var p struct {
		SessionID string `json:"sessionID"`
		InboxID   string `json:"inboxID"`
	}
	if err := json.Unmarshal(env.Data, &p); err != nil {
		return InboxV2{}, false, fmt.Errorf("%s data undecodable: %w", eventType, err)
	}
	if p.SessionID == "" {
		return InboxV2{}, false, fmt.Errorf("%s event lacks sessionID", eventType)
	}
	return InboxV2{SessionID: p.SessionID, InboxID: p.InboxID, Kind: kind}, true, nil
}

// PermissionAskV2 is the 2.x permission.asked payload — the deny bound's
// input. V1 renames: permission→action, patterns→resources, always→save.
type PermissionAskV2 struct {
	RequestID string
	SessionID string
	Action    string
	Resources []string
}

// --- The 2.x PAYLOAD-form parsers (the turn-resume classifier's feed) ---
//
// The tracker hands its onTurnEvent consumer the frame's PAYLOAD — the
// sseEnvelope.payload() normalization (V1 `properties`, 2.x `data`), not
// the whole envelope. The envelope decoders above serve full-frame
// callers (the tracker's own usage arms, the ABI translator); these
// Props twins serve the payload feed. Same taxonomy, same decoded
// structs, no envelope. The turn-resume port (#2238 consumer 3/4) is
// the first consumer; the shapes are pinned by the same fixtures.

// ParseAssistantTurnEndV2Props decodes the payload of a
// session.step.ended / session.step.failed event. ok=false for every
// other event type. err is non-nil when the event type matches but the
// payload fails to decode — wire drift, must surface (same contract as
// every decoder here).
func ParseAssistantTurnEndV2Props(eventType string, props json.RawMessage) (AssistantTurnEndV2, bool, error) {
	if eventType != EventTypeV2StepEnded && eventType != EventTypeV2StepFailed {
		return AssistantTurnEndV2{}, false, nil
	}
	if len(props) == 0 {
		return AssistantTurnEndV2{}, false, fmt.Errorf("%s payload empty", eventType)
	}
	var p struct {
		SessionID          string `json:"sessionID"`
		AssistantMessageID string `json:"assistantMessageID"`
		Finish             string `json:"finish"`
		Error              *struct {
			Type    string `json:"type"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(props, &p); err != nil {
		return AssistantTurnEndV2{}, false, fmt.Errorf("%s payload undecodable: %w", eventType, err)
	}
	if p.SessionID == "" {
		return AssistantTurnEndV2{}, false, fmt.Errorf("%s payload lacks sessionID", eventType)
	}
	te := AssistantTurnEndV2{
		SessionID: p.SessionID,
		MessageID: p.AssistantMessageID,
		Finish:    p.Finish,
		Failed:    eventType == EventTypeV2StepFailed,
	}
	if p.Error != nil {
		te.ErrorType = p.Error.Type
		te.ErrorMsg = p.Error.Message
	}
	return te, true, nil
}

func executionV2(sid, outcome, reason string, e *struct {
	Type    string `json:"type"`
	Message string `json:"message"`
}) ExecutionV2 {
	ex := ExecutionV2{SessionID: sid, Outcome: outcome, Reason: reason}
	if e != nil {
		ex.ErrorType, ex.ErrorMsg = e.Type, e.Message
	}
	return ex
}

// ParseExecutionV2Props decodes the payload of a
// session.execution.{started,succeeded,failed,interrupted} event.
// ok=false for every other event type; err non-nil on payload drift.
func ParseExecutionV2Props(eventType string, props json.RawMessage) (ExecutionV2, bool, error) {
	var outcome string
	switch eventType {
	case EventTypeV2ExecutionStarted:
		outcome = "started"
	case EventTypeV2ExecutionSucceeded:
		outcome = "succeeded"
	case EventTypeV2ExecutionFailed:
		outcome = "failed"
	case EventTypeV2ExecutionInterrupted:
		outcome = "interrupted"
	default:
		return ExecutionV2{}, false, nil
	}
	if len(props) == 0 {
		return ExecutionV2{}, false, fmt.Errorf("%s payload empty", eventType)
	}
	var p struct {
		SessionID string `json:"sessionID"`
		Reason    string `json:"reason"`
		Error     *struct {
			Type    string `json:"type"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(props, &p); err != nil {
		return ExecutionV2{}, false, fmt.Errorf("%s payload undecodable: %w", eventType, err)
	}
	if p.SessionID == "" {
		return ExecutionV2{}, false, fmt.Errorf("%s payload lacks sessionID", eventType)
	}
	return executionV2(p.SessionID, outcome, p.Reason, p.Error), true, nil
}

// ParseInboxUserPromptV2Props decodes the payload of a
// session.inbox.enqueued event whose inbox item is a USER prompt —
// the user-takeover clock's 2.x definition (V1's user-sent
// message.updated leg maps onto the inbox admission; the turn-resume
// supervisor stamps the clock here). Only ENQUEUED classifies: the
// enqueued frame carries the full item {type, payload, delivery}
// (spike fixtures) while delivered carries only ids — and the
// admission IS the user action. Compaction inbox items (type
// "compaction") do NOT classify: V1's summarize never stamped the
// clock either — compact and resume stay orthogonal. ok=false for
// every other shape.
func ParseInboxUserPromptV2Props(eventType string, props json.RawMessage) (InboxV2, bool, error) {
	if eventType != EventTypeV2InboxEnqueued {
		return InboxV2{}, false, nil
	}
	if len(props) == 0 {
		return InboxV2{}, false, fmt.Errorf("%s payload empty", eventType)
	}
	var p struct {
		SessionID string `json:"sessionID"`
		InboxID   string `json:"inboxID"`
		Item      *struct {
			Type string `json:"type"`
		} `json:"item"`
	}
	if err := json.Unmarshal(props, &p); err != nil {
		return InboxV2{}, false, fmt.Errorf("%s payload undecodable: %w", eventType, err)
	}
	if p.SessionID == "" {
		return InboxV2{}, false, fmt.Errorf("%s payload lacks sessionID", eventType)
	}
	if p.Item == nil || p.Item.Type != "user" {
		// A compaction admission (or an item-less wire drift) — not a
		// user prompt; the caller's clock stays unstamped.
		return InboxV2{}, false, nil
	}
	return InboxV2{SessionID: p.SessionID, InboxID: p.InboxID, Kind: "enqueued"}, true, nil
}

// ParsePermissionAskV2 decodes a permission.asked event.
func ParsePermissionAskV2(eventType string, raw []byte) (PermissionAskV2, bool, error) {
	if eventType != EventTypeV2PermissionAsked {
		return PermissionAskV2{}, false, nil
	}
	env, err := ParseEnvelopeV2(raw)
	if err != nil {
		return PermissionAskV2{}, false, err
	}
	var p struct {
		ID        string   `json:"id"`
		SessionID string   `json:"sessionID"`
		Action    string   `json:"action"`
		Resources []string `json:"resources"`
	}
	if err := json.Unmarshal(env.Data, &p); err != nil {
		return PermissionAskV2{}, false, fmt.Errorf("permission.asked data undecodable: %w", err)
	}
	if p.SessionID == "" || p.ID == "" {
		return PermissionAskV2{}, false, fmt.Errorf("permission.asked lacks id or sessionID")
	}
	return PermissionAskV2{
		RequestID: p.ID,
		SessionID: p.SessionID,
		Action:    p.Action,
		Resources: p.Resources,
	}, true, nil
}

// AssistantTurnEndV2 is the 2.x terminal classification of one assistant
// step: session.step.ended (finish: "stop" | "tool-calls" | …) or
// session.step.failed (error-typed terminal). The owning turn's terminal
// classification composes with ExecutionV2 (the turn outcome).
type AssistantTurnEndV2 struct {
	SessionID string
	MessageID string
	Finish    string
	Failed    bool
	ErrorType string
	ErrorMsg  string
}

// ParseAssistantTurnEndV2 decodes the terminal event of one assistant
// step. ok=false for every other event shape.
func ParseAssistantTurnEndV2(eventType string, raw []byte) (AssistantTurnEndV2, bool, error) {
	u, ok, err := ParseStepUsageV2(eventType, raw)
	if err != nil || !ok {
		return AssistantTurnEndV2{}, ok, err
	}
	return AssistantTurnEndV2{
		SessionID: u.SessionID,
		MessageID: u.MessageID,
		Finish:    u.Finish,
		Failed:    u.Failed,
		ErrorType: u.ErrorType,
		ErrorMsg:  u.ErrorMsg,
	}, true, nil
}

// IsPartDeltaV2 reports whether eventType is the 2.x streaming text delta
// (session.text.delta — ordinal-keyed, carries `delta` chunks).
func IsPartDeltaV2(eventType string) bool {
	return eventType == EventTypeV2TextDelta
}

// IsPartLifecycleV2 reports whether eventType belongs to the 2.x
// part-lifecycle family — the streaming activity events that replaced
// V1's message.part.updated: session.text.*, session.reasoning.*, and
// session.tool.* (V1's text/reasoning/tool parts), PLUS session.step.*
// — INTENTIONAL: V1's message.part.updated also carried the step
// boundary as step-start/step-finish PARTS, and 2.x lifted them to
// step-level events; the fold/presence consumers dispatch step
// activity through the same family. The per-part identity lives on the
// text/reasoning/tool arms only — the step arms are message-scoped
// (no part ID); the family groups them as V1's part-stream successor.
// Not in the family: session lifecycle (created/updated/status/idle/
// error), usage metering, permission/form asks — session-surface, not
// streaming activity. Pinned by TestIsPartLifecycleV2FamilySemantics.
func IsPartLifecycleV2(eventType string) bool {
	for _, prefix := range [...]string{"session.text.", "session.reasoning.", "session.tool.", "session.step."} {
		if len(eventType) > len(prefix) && eventType[:len(prefix)] == prefix {
			return true
		}
	}
	return false
}

// SessionIDFromData extracts the owning session from a 2.x event's data
// payload ("" when the payload carries none — sessionless events).
func SessionIDFromData(env EnvelopeV2) string {
	if len(env.Data) == 0 {
		return ""
	}
	var p struct {
		SessionID string `json:"sessionID"`
	}
	if err := json.Unmarshal(env.Data, &p); err != nil {
		return ""
	}
	return p.SessionID
}
