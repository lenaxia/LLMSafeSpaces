// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package opencode

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
)

// ask_v2_test.go — the fold wiring's 2.x ask-surface seam pins: the
// list envelope, the form-reply body builder, and the permission reply
// body, held to the verbatim spike captures and the spec's
// Form.Reply/Form.Answer/Form.Value shapes.

func TestFormDetailPath(t *testing.T) {
	d := &DialectV2{}
	require.Equal(t, "/api/session/ses_x/form/frm_y", d.FormDetailPath("ses_x", "frm_y"))
}

func TestParseAskListV2(t *testing.T) {
	// Session-scoped shape: {data: [items]}.
	scoped := []byte(`{"data":[{"id":"frm_1","sessionID":"ses_1","title":"Q","fields":[{"key":"q0"}]},{"id":"per_2","sessionID":"ses_1","action":"read","resources":[".env"]}]}`)
	items, err := ParseAskListV2(scoped)
	require.NoError(t, err)
	require.Len(t, items, 2)
	require.Contains(t, string(items[0]), `"frm_1"`)
	require.Contains(t, string(items[1]), `"per_2"`)

	// Global shape: the location wrapper around the same array.
	global := []byte(`{"location":{"directory":"/tmp/w"},"data":[{"id":"frm_1","sessionID":"ses_1","title":"Q","fields":[{"key":"q0"}]}]}`)
	items, err = ParseAskListV2(global)
	require.NoError(t, err)
	require.Len(t, items, 1)

	// Empty list: a clean enveloped empty, not an error.
	items, err = ParseAskListV2([]byte(`{"data":[]}`))
	require.NoError(t, err)
	require.Empty(t, items)

	// The V1 bare-array body is wire drift on the 2.x arm — an error,
	// never a phantom-empty ask set.
	_, err = ParseAskListV2([]byte(`[{"id":"frm_1"}]`))
	require.Error(t, err)
	// So is garbage and a non-array data payload.
	_, err = ParseAskListV2([]byte(`{"data":{"id":"frm_1"}}`))
	require.Error(t, err)
	_, err = ParseAskListV2([]byte(`not json`))
	require.Error(t, err)
}

func TestFormReplyBodyV2_SingleSelection(t *testing.T) {
	// The detail route answers {data: {…Form.Detail}} — the form record
	// is the form.created EVENT payload's inner form object.
	var ev struct {
		Form json.RawMessage `json:"form"`
	}
	require.NoError(t, json.Unmarshal([]byte(formCreatedData), &ev))
	detail := append(append([]byte(`{"data":`), ev.Form...), '}')

	body, err := FormReplyBodyV2(detail, []string{"Dual-stack first (Recommended)"})
	require.NoError(t, err)
	require.Equal(t, map[string]any{
		"answer": map[string]any{"q0": "Dual-stack first (Recommended)"},
	}, body, "value==label (the question-tool shape) passes verbatim, keyed by the first field")
}

func TestFormReplyBodyV2_LabelToValueAndMulti(t *testing.T) {
	// Synthetic field where value≠label (general forms): the selection's
	// label maps to the option's machine value. Both enveloped and bare
	// record bodies decode.
	form := `{"id":"frm_m","sessionID":"ses_m","title":"M","fields":[{"key":"choice","title":"Pick","type":"multiselect","options":[{"value":"v1","label":"One"},{"value":"v2","label":"Two"}],"custom":true}]}`

	body, err := FormReplyBodyV2([]byte(`{"data":`+form+`}`), []string{"One"})
	require.NoError(t, err)
	require.Equal(t, map[string]any{"answer": map[string]any{"choice": "v1"}}, body)

	body, err = FormReplyBodyV2([]byte(form), []string{"One", "Two"})
	require.NoError(t, err)
	require.Equal(t, map[string]any{"answer": map[string]any{"choice": []string{"v1", "v2"}}}, body,
		"multiselect cardinality: Form.Value's string[] shape")

	// An unmatched selection (free text) rides as-is.
	body, err = FormReplyBodyV2([]byte(`{"data":`+form+`}`), []string{"free text"})
	require.NoError(t, err)
	require.Equal(t, map[string]any{"answer": map[string]any{"choice": "free text"}}, body)

	// No selections: the empty answer — validation surfaces it loudly.
	body, err = FormReplyBodyV2([]byte(`{"data":`+form+`}`), nil)
	require.NoError(t, err)
	require.Equal(t, map[string]any{"answer": map[string]any{"choice": ""}}, body)
}

func TestFormReplyBodyV2_Drift(t *testing.T) {
	// Undecodable body, id-less record, and a field-less form are loud
	// errors — never a phantom reply.
	_, err := FormReplyBodyV2([]byte(`{`), []string{"x"})
	require.Error(t, err)
	_, err = FormReplyBodyV2([]byte(`{"data":{"sessionID":"ses_x"}}`), []string{"x"})
	require.Error(t, err)
	_, err = FormReplyBodyV2([]byte(`{"data":{"id":"frm_nofields","sessionID":"ses_x","title":"T","fields":[]}}`), []string{"x"})
	require.Error(t, err)
	_, err = FormReplyBodyV2(nil, []string{"x"})
	require.Error(t, err)
}

func TestPermissionReplyBodyV2(t *testing.T) {
	require.Equal(t, map[string]any{"decision": "reject"}, PermissionReplyBodyV2("reject", ""))
	require.Equal(t, map[string]any{"decision": "once", "message": "deny feedback"}, PermissionReplyBodyV2("once", "deny feedback"),
		"V1's `reply` key renamed `decision`; the message key survives")
}
