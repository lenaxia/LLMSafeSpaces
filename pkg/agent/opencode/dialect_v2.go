// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package opencode

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/lenaxia/llmsafespaces/pkg/agent"
)

// DialectV2 is the opencode 2.x vocabulary: the V2 arm of Dialect
// (route paths, SSE event classification, event parsing). Same surface
// shape as the V1 Dialect so consumers port by construction choice,
// never by in-place rewrites (LEG 3: the V1 dialect stays byte-stable).
// The normalized agent.* outputs are IDENTICAL — only the wire shapes
// under them change. Wire evidence: the 2.4.5 spike
// (docs/migration/opencode-2.4.5-port-spike.md, fixtures
// sse_events_2_4_5_asks_live.jsonl) and the spec fixture
// (openapi-2.4.5.json).
//
// Signature deltas from V1 (all forced by the 2.x wire, none optional):
//   - Question reply/reject routes are SESSION-scoped
//     (/api/session/{sid}/form/{formID}/reply) — the ask flow always
//     holds the session; the V1 dialect's sessionless reply path does
//     not exist on 2.x.
//   - Question list path: the global /api/form list (all pending
//     forms), not V1's global /question.
//   - Ask-kind prefix: forms carry frm_ ids (V1 questions were que_).
type DialectV2 struct{}

// --- Session route paths (2.x) ---

func (d *DialectV2) SessionCreatePath() string { return "/api/session" }
func (d *DialectV2) SessionListPath() string   { return "/api/session" }
func (d *DialectV2) SessionMessagePath(sessionID string) string {
	return "/api/session/" + sessionID + "/message"
}
func (d *DialectV2) SessionPromptPath(sessionID string) string {
	return "/api/session/" + sessionID + "/prompt"
}
func (d *DialectV2) SessionInterruptPath(sessionID string) string {
	return "/api/session/" + sessionID + "/interrupt"
}
func (d *DialectV2) SessionCompactPath(sessionID string) string {
	return "/api/session/" + sessionID + "/compact"
}
func (d *DialectV2) SessionModelPath(sessionID string) string {
	return "/api/session/" + sessionID + "/model"
}
func (d *DialectV2) SessionGetPath(sessionID string) string { return "/api/session/" + sessionID }
func (d *DialectV2) SessionActivePath() string              { return "/api/session/active" }
func (d *DialectV2) EventStreamPath() string                { return "/api/event" }
func (d *DialectV2) InfoPath() string                       { return "/api/info" }
func (d *DialectV2) ProviderListPath() string               { return "/api/provider" }
func (d *DialectV2) ModelCatalogPath() string               { return "/api/model" }

// --- Input request route paths (2.x: forms replace questions) ---

func (d *DialectV2) FormListPath() string { return "/api/form" }
func (d *DialectV2) SessionFormListPath(sessionID string) string {
	return "/api/session/" + sessionID + "/form"
}
func (d *DialectV2) FormReplyPath(sessionID, formID string) string {
	return "/api/session/" + sessionID + "/form/" + formID + "/reply"
}
func (d *DialectV2) FormCancelPath(sessionID, formID string) string {
	return "/api/session/" + sessionID + "/form/" + formID
}
func (d *DialectV2) PermissionListPath() string { return "/api/permission/request" }
func (d *DialectV2) SessionPermissionListPath(sessionID string) string {
	return "/api/session/" + sessionID + "/permission"
}
func (d *DialectV2) PermissionReplyPath(sessionID, requestID string) string {
	return "/api/session/" + sessionID + "/permission/" + requestID + "/reply"
}

// KindByPrefix maps a request ID to its input kind by the 2.x ID prefix
// convention (frm_ = form/question, per_ = permission) — same
// discriminators, one renamed (V1 que_ → 2.x frm_).
func (d *DialectV2) KindByPrefix(requestID string) string {
	if strings.HasPrefix(requestID, "frm_") {
		return "question"
	}
	if strings.HasPrefix(requestID, "per_") {
		return "permission"
	}
	return ""
}

// --- SSE event classification (2.x) ---

func (d *DialectV2) IsQuestionAsked(eventType string) bool { return eventType == "form.created" }
func (d *DialectV2) IsQuestionResolved(eventType string) bool {
	return eventType == "form.replied" || eventType == "form.cancelled"
}
func (d *DialectV2) IsPermissionAsked(eventType string) bool { return eventType == "permission.asked" }
func (d *DialectV2) IsPermissionResolved(eventType string) bool {
	return eventType == "permission.replied"
}

// IsSessionIdle matches a 2.x turn END (outcome-typed) — the V1 five-value
// session.status vocabulary collapses to the session.execution.*
// family plus the active map (spike §2). The sanctioned compat names
// session.idle / session.status are NOT relied on: they are in the 2.x
// spec enum but were never observed on the server stream in the spike.
func (d *DialectV2) IsSessionIdle(eventType string, properties json.RawMessage) bool {
	switch eventType {
	case "session.execution.succeeded", "session.execution.failed", "session.execution.interrupted":
		return true
	}
	return false
}

// IsSessionBusy matches a 2.x turn START (execution.started). Mid-turn busy
// re-assertion is the active map's presence, not an event.
func (d *DialectV2) IsSessionBusy(eventType string, properties json.RawMessage) bool {
	return eventType == "session.execution.started"
}

// --- Event parsing (2.x shapes → the normalized agent types) ---

// ocFormEvent is the form.created data payload (and one /api/form list
// entry — same shape, spike-verified: {form: {...}} on the event, the
// bare form object in the list).
type ocFormEvent struct {
	Form *ocFormInfo `json:"form"`
}

// ocFormInfo is the 2.x Form.Info record.
type ocFormInfo struct {
	ID        string          `json:"id"`
	SessionID string          `json:"sessionID"`
	Title     string          `json:"title"`
	Metadata  *ocFormMetadata `json:"metadata,omitempty"`
	Fields    []ocFormField   `json:"fields"`
}

type ocFormMetadata struct {
	Kind string    `json:"kind,omitempty"`
	Tool *ocToolV2 `json:"tool,omitempty"`
}

// ocToolV2 is the 2.x tool reference {messageID, id} (V1's callID is
// the plain id on 2.x).
type ocToolV2 struct {
	MessageID string `json:"messageID"`
	ID        string `json:"id"`
}

type ocFormField struct {
	Key         string         `json:"key"`
	Title       string         `json:"title"`
	Description string         `json:"description"`
	Type        string         `json:"type"`
	Options     []ocFormOption `json:"options,omitempty"`
	Multiple    *bool          `json:"multiple,omitempty"`
	Custom      *bool          `json:"custom,omitempty"`
}

type ocFormOption struct {
	Value       string `json:"value"`
	Label       string `json:"label"`
	Description string `json:"description"`
}

// ParseQuestionListItem parses one entry of GET /api/form into the
// normalized QuestionRequest — the DialectV2 arm of the dialect's
// question-list parse (the 2.x list entries are bare Form.Info
// objects).
func (d *DialectV2) ParseQuestionListItem(raw json.RawMessage) (*agent.QuestionRequest, error) {
	var form ocFormInfo
	if err := json.Unmarshal(raw, &form); err != nil {
		return nil, fmt.Errorf("unmarshal form list entry: %w", err)
	}
	if form.ID == "" {
		return nil, fmt.Errorf("form list entry missing id")
	}
	return formToQuestionRequest(&form)
}

// ParseQuestionRequest parses a form.created event's data payload
// ({form: {...}}) into the normalized QuestionRequest. The field's
// description carries the question text; the title is the header (the
// question tool's schema: {question, header} maps to the form field's
// {description, title} — spike-verified against the live question-tool
// round).
func (d *DialectV2) ParseQuestionRequest(eventType string, properties json.RawMessage) (*agent.QuestionRequest, error) {
	if !d.IsQuestionAsked(eventType) {
		return nil, fmt.Errorf("not a form.created event: %s", eventType)
	}
	var ev ocFormEvent
	if err := json.Unmarshal(properties, &ev); err != nil {
		return nil, fmt.Errorf("unmarshal form event: %w", err)
	}
	if ev.Form == nil || ev.Form.ID == "" || ev.Form.SessionID == "" {
		return nil, fmt.Errorf("form event missing form.id or form.sessionID")
	}
	return formToQuestionRequest(ev.Form)
}

// formToQuestionRequest normalizes one Form.Info into the platform's
// QuestionRequest. Multi-field forms map field-per-question keyed by
// the field key (the reply body is {answer: {key: value}} —
// keyToIndex is preserved in the request so the reply builder can
// address fields).
func formToQuestionRequest(form *ocFormInfo) (*agent.QuestionRequest, error) {
	req := &agent.QuestionRequest{
		ID:        form.ID,
		SessionID: form.SessionID,
		Questions: make([]agent.QuestionInfo, len(form.Fields)),
	}
	for i, f := range form.Fields {
		custom := true
		if f.Custom != nil {
			custom = *f.Custom
		}
		opts := make([]agent.QuestionOption, len(f.Options))
		for j, o := range f.Options {
			// The 2.x option value is the machine value the reply must
			// send back; label/description render.
			opts[j] = agent.QuestionOption{Label: o.Label, Description: o.Description}
		}
		req.Questions[i] = agent.QuestionInfo{
			Question: f.Description,
			Header:   f.Title,
			Options:  opts,
			Multiple: f.Multiple != nil && *f.Multiple,
			Custom:   custom,
		}
	}
	if form.Metadata != nil && form.Metadata.Tool != nil {
		req.Tool = &agent.ToolRef{
			MessageID: form.Metadata.Tool.MessageID,
			CallID:    form.Metadata.Tool.ID,
		}
	}
	return req, nil
}

// ocPermissionEventV2 is the 2.x permission.asked data payload (the
// field renames vs V1: permission→action, patterns→resources,
// always→save; the source carries the tool reference).
type ocPermissionEventV2 struct {
	ID        string                 `json:"id"`
	SessionID string                 `json:"sessionID"`
	Action    string                 `json:"action"`
	Resources []string               `json:"resources"`
	Save      []string               `json:"save,omitempty"`
	Metadata  map[string]interface{} `json:"metadata,omitempty"`
	Source    *ocPermissionSourceV2  `json:"source,omitempty"`
	Message   string                 `json:"message,omitempty"`
}

type ocPermissionSourceV2 struct {
	Type      string `json:"type"`
	MessageID string `json:"messageID"`
	ID        string `json:"id"`
}

// ParsePermissionListItem parses one entry of the 2.x permission
// list (GET /api/session/{sid}/permission or /api/permission/request —
// the entries are bare Permission.Request objects, not {location,
// data} envelopes; callers strip the envelope).
func (d *DialectV2) ParsePermissionListItem(raw json.RawMessage) (*agent.PermissionRequest, error) {
	return d.ParsePermissionRequest("permission.asked", raw)
}

// ParsePermissionRequest parses a permission.asked event's data
// payload into the normalized PermissionRequest. Permission ← action,
// Patterns ← resources, Always ← save (the V1 field names survive
// INTERNALLY; the wire names changed).
func (d *DialectV2) ParsePermissionRequest(eventType string, properties json.RawMessage) (*agent.PermissionRequest, error) {
	if !d.IsPermissionAsked(eventType) {
		return nil, fmt.Errorf("not a permission.asked event: %s", eventType)
	}
	var oc ocPermissionEventV2
	if err := json.Unmarshal(properties, &oc); err != nil {
		return nil, fmt.Errorf("unmarshal permission event: %w", err)
	}
	if oc.ID == "" || oc.SessionID == "" {
		return nil, fmt.Errorf("permission event missing id or sessionID")
	}
	req := &agent.PermissionRequest{
		ID:         oc.ID,
		SessionID:  oc.SessionID,
		Permission: oc.Action,
		Patterns:   oc.Resources,
		Metadata:   oc.Metadata,
		Always:     oc.Save,
	}
	if oc.Source != nil && oc.Source.Type == "tool" {
		req.Tool = &agent.ToolRef{MessageID: oc.Source.MessageID, CallID: oc.Source.ID}
	}
	return req, nil
}

// ParseSessionStatus classifies a 2.x lifecycle event into the V1
// status vocabulary ("busy"/"idle") — the bridge the V1-shaped
// consumers (the status table, the settle gates) use until their full
// port: execution.started → busy; the terminal outcomes → idle.
// Returns ("", "", nil) for non-lifecycle events.
func (d *DialectV2) ParseSessionStatus(eventType string, properties json.RawMessage) (string, string, error) {
	switch eventType {
	case "session.execution.started":
		var p struct {
			SessionID string `json:"sessionID"`
		}
		if err := json.Unmarshal(properties, &p); err != nil {
			return "", "", fmt.Errorf("unmarshal execution event: %w", err)
		}
		if p.SessionID == "" {
			return "", "", fmt.Errorf("execution event missing sessionID")
		}
		return p.SessionID, "busy", nil
	case "session.execution.succeeded", "session.execution.failed", "session.execution.interrupted":
		var p struct {
			SessionID string `json:"sessionID"`
		}
		if err := json.Unmarshal(properties, &p); err != nil {
			return "", "", fmt.Errorf("unmarshal execution event: %w", err)
		}
		if p.SessionID == "" {
			return "", "", fmt.Errorf("execution event missing sessionID")
		}
		return p.SessionID, "idle", nil
	}
	return "", "", nil
}
