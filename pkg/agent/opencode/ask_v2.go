// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package opencode

// ask_v2.go — the 2.x ask-surface seam for the sessionstate fold wiring
// (#2238, the 2.4.5 port's consumer leg): the pending-ask list envelope,
// the form-detail route + reply-body builder, and the permission reply
// body. The V1 twins of these shapes are the bare-array /question +
// /permission lists and the {answers: string[][]} / {reply: string}
// bodies the wiring has always built inline (dialect.go carries their
// paths and parsers) — the 2.x wire shapes live HERE so the wiring's
// generation dispatch is route and body selection, never shape
// re-implementation (Rule 12). The reply/cancel/list paths themselves
// are DialectV2 path methods (dialect_v2.go); the one-form detail path
// joins them here.
//
// Wire evidence: docs/migration/opencode-2.4.5-port-spike.md §5 and the
// spike's live asks capture (testdata/sse_events_2_4_5_asks_live.jsonl
// — the form.created/replied and permission.asked/replied pairs), held
// against the spec fixture testdata/openapi-2.4.5.json (Form.Reply
// {answer}, Form.Answer {<fieldKey>: Form.Value}, Form.Value = string |
// number | boolean | string[]; the list routes' {data: [items]} and
// {location, data: [items]} envelopes; the 204 reply statuses).

import (
	"encoding/json"
	"fmt"
)

// FormDetailPath is the 2.x one-form read: GET
// /api/session/{sessionID}/form/{formID} → {data: Form.Detail}. The
// form reply's field keys come from this record — the fold's ABI
// InputRequest carries option labels, never the 2.x field keys — so
// the reply builder reads the form before addressing the answer. V1
// has no twin (its question surface is sessionless, with no per-id
// read).
func (d *DialectV2) FormDetailPath(sessionID, formID string) string {
	return "/api/session/" + sessionID + "/form/" + formID
}

// ParseAskListV2 unwraps one 2.x pending-ask list body into its raw
// item records: the session-scoped routes answer {data: [items]}, the
// global ones (/api/form, /api/permission/request) wrap the same array
// in a location envelope. Each item is a bare Form.Info /
// Permission.Request object for the DialectV2 item parsers. A body
// that is not an enveloped list is an ERROR — wire drift, never a
// phantom-empty pending-ask set.
func ParseAskListV2(body []byte) ([]json.RawMessage, error) {
	var env struct {
		Data json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(body, &env); err != nil || len(env.Data) == 0 {
		return nil, fmt.Errorf("2.x ask list: not an enveloped body: %s", truncateForError(string(body)))
	}
	var items []json.RawMessage
	if err := json.Unmarshal(env.Data, &items); err != nil {
		return nil, fmt.Errorf("2.x ask list: data is not an item array: %w", err)
	}
	return items, nil
}

// FormReplyBodyV2 builds the 2.x form-reply request body from one
// form-detail response body and the caller's selections — the fold's
// answer vocabulary (chosen option labels and/or free text; the same
// list V1's {answers: [selections]} carried):
//
//	{"answer": {<firstFieldKey>: <value>}}
//
// The FIRST field is addressed — V1 parity (one answer array for the
// first question; the fold's InputRequest models the first question
// only). Selections map label→value through the field's options (the
// question tool's value==label shape passes verbatim; an unmatched
// selection rides as-is — free text or a value-shaped id); ONE
// selection becomes a string, several an array of strings (Form.Value
// shapes — the captured form.replied event echoes the single-string
// form; multiselect fields take the array).
func FormReplyBodyV2(detailBody []byte, selections []string) (map[string]any, error) {
	form, err := formFromDetailV2(detailBody)
	if err != nil {
		return nil, err
	}
	if len(form.Fields) == 0 {
		return nil, fmt.Errorf("form %s carries no fields — no addressable answer key", form.ID)
	}
	f := form.Fields[0]
	return map[string]any{"answer": map[string]any{f.Key: fieldAnswerValueV2(&f, selections)}}, nil
}

// PermissionReplyBodyV2 builds the 2.x permission-reply request body —
// V1's `reply` key renamed `decision`, values identical
// ("once"|"always"|"reject"); the optional deny feedback rides the
// same `message` key: {"decision": decision} (+ {"message": …} when
// non-empty).
func PermissionReplyBodyV2(decision, message string) map[string]any {
	body := map[string]any{"decision": decision}
	if message != "" {
		body["message"] = message
	}
	return body
}

// formFromDetailV2 decodes one form-detail HTTP body. The route answers
// {data: {…Form.Detail}}; a bare Form.Info/Detail record (a list item)
// is accepted too — the form object carries no `data` key of its own,
// so the envelope is unambiguous.
func formFromDetailV2(body []byte) (*ocFormInfo, error) {
	if len(body) == 0 {
		return nil, fmt.Errorf("2.x form detail: empty body")
	}
	raw := body
	var env struct {
		Data json.RawMessage `json:"data"`
	}
	if json.Unmarshal(body, &env) == nil && len(env.Data) > 0 {
		raw = env.Data
	}
	var form ocFormInfo
	if err := json.Unmarshal(raw, &form); err != nil {
		return nil, fmt.Errorf("2.x form detail: undecodable: %w", err)
	}
	if form.ID == "" {
		return nil, fmt.Errorf("2.x form detail: record carries no id")
	}
	return &form, nil
}

// fieldAnswerValueV2 renders the reply value for one form field from
// the fold's selections: label→value through the field's options, then
// the cardinality shape (string | string[]).
func fieldAnswerValueV2(f *ocFormField, selections []string) any {
	vals := make([]string, len(selections))
	for i, sel := range selections {
		vals[i] = sel
		for _, o := range f.Options {
			if o.Label == sel && o.Value != "" {
				vals[i] = o.Value
				break
			}
		}
	}
	switch len(vals) {
	case 0:
		return "" // the empty answer: harness validation surfaces it loudly
	case 1:
		return vals[0]
	default:
		return vals // multiselect: Form.Value's string[] shape
	}
}
