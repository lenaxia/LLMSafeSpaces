// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package opencode

import (
	"encoding/json"
	"fmt"

	"github.com/lenaxia/llmsafespaces/pkg/agent"
)

// Dialect is the opencode-specific SSE event classification and event
// parsing for the question/permission/status event shapes. Internal to
// the agent side since #828 batch 4 (the handler-level agent.Dialect
// interface is retired): the ABI event translator (translate_abi.go) is
// the consumer — no platform/handler code. The 2.x route paths and list
// parsers live on DialectV2 (dialect_v2.go).
type Dialect struct{}

// --- SSE event classification ---

func (d *Dialect) IsQuestionAsked(eventType string) bool { return eventType == "question.asked" }
func (d *Dialect) IsQuestionResolved(eventType string) bool {
	return eventType == "question.replied" || eventType == "question.rejected"
}
func (d *Dialect) IsPermissionAsked(eventType string) bool { return eventType == "permission.asked" }
func (d *Dialect) IsPermissionResolved(eventType string) bool {
	return eventType == "permission.replied"
}

// --- Event parsing ---

// opencode event shapes (from live capture, worklog 0069):
//
// question.asked properties:
//   {"id":"que_...","sessionID":"ses_...","questions":[...],"tool":{...}}
//
// permission.asked properties:
//   {"id":"per_...","sessionID":"ses_...","permission":"shell","patterns":[...],"metadata":{...},"always":[...]}
//
// session.status properties:
//   {"sessionID":"ses_...","status":{"type":"idle"|"busy"}}

type ocQuestionEvent struct {
	ID        string           `json:"id"`
	SessionID string           `json:"sessionID"`
	Questions []ocQuestionInfo `json:"questions"`
	Tool      *ocToolRef       `json:"tool,omitempty"`
}

type ocQuestionInfo struct {
	Question string             `json:"question"`
	Header   string             `json:"header"`
	Options  []ocQuestionOption `json:"options"`
	Multiple bool               `json:"multiple"`
	Custom   *bool              `json:"custom,omitempty"`
}

type ocQuestionOption struct {
	Label       string `json:"label"`
	Description string `json:"description"`
}

type ocToolRef struct {
	MessageID string `json:"messageID"`
	CallID    string `json:"callID"`
}

type ocPermissionEvent struct {
	ID         string                 `json:"id"`
	SessionID  string                 `json:"sessionID"`
	Permission string                 `json:"permission"`
	Patterns   []string               `json:"patterns"`
	Metadata   map[string]interface{} `json:"metadata,omitempty"`
	Always     []string               `json:"always,omitempty"`
	Tool       *ocToolRef             `json:"tool,omitempty"`
}

type ocSessionStatusEvent struct {
	SessionID string         `json:"sessionID"`
	Status    ocStatusDetail `json:"status"`
}

type ocStatusDetail struct {
	Type string `json:"type"`
}

func (d *Dialect) ParseQuestionRequest(eventType string, properties json.RawMessage) (*agent.QuestionRequest, error) {
	if !d.IsQuestionAsked(eventType) {
		return nil, fmt.Errorf("not a question.asked event: %s", eventType)
	}
	var oc ocQuestionEvent
	if err := json.Unmarshal(properties, &oc); err != nil {
		return nil, fmt.Errorf("unmarshal question event: %w", err)
	}
	if oc.ID == "" || oc.SessionID == "" {
		return nil, fmt.Errorf("question event missing id or sessionID")
	}

	req := &agent.QuestionRequest{
		ID:        oc.ID,
		SessionID: oc.SessionID,
		Questions: make([]agent.QuestionInfo, len(oc.Questions)),
	}
	for i, q := range oc.Questions {
		custom := true
		if q.Custom != nil {
			custom = *q.Custom
		}
		opts := make([]agent.QuestionOption, len(q.Options))
		for j, o := range q.Options {
			opts[j] = agent.QuestionOption{Label: o.Label, Description: o.Description}
		}
		req.Questions[i] = agent.QuestionInfo{
			Question: q.Question,
			Header:   q.Header,
			Options:  opts,
			Multiple: q.Multiple,
			Custom:   custom,
		}
	}
	if oc.Tool != nil {
		req.Tool = &agent.ToolRef{MessageID: oc.Tool.MessageID, CallID: oc.Tool.CallID}
	}
	return req, nil
}

func (d *Dialect) ParsePermissionRequest(eventType string, properties json.RawMessage) (*agent.PermissionRequest, error) {
	if !d.IsPermissionAsked(eventType) {
		return nil, fmt.Errorf("not a permission.asked event: %s", eventType)
	}
	var oc ocPermissionEvent
	if err := json.Unmarshal(properties, &oc); err != nil {
		return nil, fmt.Errorf("unmarshal permission event: %w", err)
	}
	if oc.ID == "" || oc.SessionID == "" {
		return nil, fmt.Errorf("permission event missing id or sessionID")
	}

	req := &agent.PermissionRequest{
		ID:         oc.ID,
		SessionID:  oc.SessionID,
		Permission: oc.Permission,
		Patterns:   oc.Patterns,
		Metadata:   oc.Metadata,
		Always:     oc.Always,
	}
	if oc.Tool != nil {
		req.Tool = &agent.ToolRef{MessageID: oc.Tool.MessageID, CallID: oc.Tool.CallID}
	}
	return req, nil
}

func (d *Dialect) ParseSessionStatus(properties json.RawMessage) (string, string, error) {
	var oc ocSessionStatusEvent
	if err := json.Unmarshal(properties, &oc); err != nil {
		return "", "", fmt.Errorf("unmarshal session status: %w", err)
	}
	if oc.SessionID == "" || oc.Status.Type == "" {
		return "", "", fmt.Errorf("session status missing sessionID or status.type")
	}
	return oc.SessionID, oc.Status.Type, nil
}
