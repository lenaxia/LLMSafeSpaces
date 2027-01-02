// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package opencode

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// --- #1598 ask 4: no-text responses carry their part detail -----------------

// seamTurnServer is a 2.x fake for one SessionSend: the session model
// route, the inbox prompt (admitting msg_user), and the message store
// whose terminal assistant message carries the given content parts.
func seamTurnServer(t *testing.T, content string) *Client {
	t.Helper()
	return newSeamServer(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/model"):
			w.WriteHeader(http.StatusNoContent)
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/prompt"):
			_, _ = w.Write([]byte(`{"data":{"id":"msg_user","sessionID":"ses_1"}}`))
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/message"):
			_, _ = w.Write([]byte(`{"data":[` +
				`{"id":"msg_9","type":"assistant","time":{"created":2,"completed":3},"model":{"id":"cls","providerID":"p"},"content":[` + content + `],"finish":"stop"},` +
				`{"id":"msg_user","type":"user","time":{"created":1},"text":"t"}` +
				`],"cursor":{"next":null}}`))
		default:
			t.Errorf("unexpected seam request: %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	})
}

// TestSeam_SessionSend_NoTextParts_CapturesPartTypes pins that a
// response with no text parts still exposes every part's type in wire
// order plus the bounded excerpt of the first non-text part that
// carried text (the reasoning-only completion class — the classifier
// failure in the issue was undiagnosable without it).
func TestSeam_SessionSend_NoTextParts_CapturesPartTypes(t *testing.T) {
	c := seamTurnServer(t, `
			{"type":"step-start"},
			{"type":"reasoning","text":"the input is a positive sentiment"},
			{"type":"tool","name":"x"}`)
	res, err := c.SessionSend(context.Background(), "ses_1", "classify", "p/cls", nil)
	require.NoError(t, err)
	assert.Equal(t, "", res.Text)
	assert.Equal(t, []string{"step-start", "reasoning", "tool"}, res.PartTypes, "part types in wire order, text parts included")
	assert.Equal(t, "the input is a positive sentiment", res.NonTextExcerpt, "first non-text part that carried text becomes the excerpt")
}

// TestSeam_SessionSend_ExcerptClippedToBound pins the excerpt bound:
// a 300-rune reasoning block is clipped to nonTextExcerptMaxRunes with
// an ellipsis marker — diagnosable, never a full completion leaked
// into an error string.
func TestSeam_SessionSend_ExcerptClippedToBound(t *testing.T) {
	long := strings.Repeat("r", nonTextExcerptMaxRunes+50)
	c := seamTurnServer(t, `{"type":"reasoning","text":"`+long+`"}`)
	res, err := c.SessionSend(context.Background(), "ses_1", "t", "p/m", nil)
	require.NoError(t, err)
	require.Len(t, []rune(res.NonTextExcerpt), nonTextExcerptMaxRunes+1) // +1 ellipsis
	assert.True(t, strings.HasSuffix(res.NonTextExcerpt, "…"))
}

// TestSeam_SessionSend_EmptyResponse_Distinct pins that a response
// with NO parts at all yields empty PartTypes (zero parts is a
// different failure than wrong-shaped parts — the tool layer renders
// its own message for this shape).
func TestSeam_SessionSend_EmptyResponse_Distinct(t *testing.T) {
	c := seamTurnServer(t, ``)
	res, err := c.SessionSend(context.Background(), "ses_1", "t", "p/m", nil)
	require.NoError(t, err)
	assert.Empty(t, res.PartTypes)
	assert.Empty(t, res.NonTextExcerpt)
}

// TestSeam_SessionSend_TextResponse_DetailHarmless: the part detail
// rides text-bearing responses too (callers ignore it; nothing about
// the success path changes).
func TestSeam_SessionSend_TextResponse_DetailHarmless(t *testing.T) {
	c := seamTurnServer(t, `
			{"type":"step-start"},
			{"type":"text","text":"the answer"}`)
	res, err := c.SessionSend(context.Background(), "ses_1", "t", "p/m", nil)
	require.NoError(t, err)
	assert.Equal(t, "the answer", res.Text)
	assert.Equal(t, []string{"step-start", "text"}, res.PartTypes)
}

// --- #1598 ask 1: no concrete provider example in SplitModelRef ------------

// TestSeam_SplitModelRef_ErrorCarriesNoConcreteProvider pins that the
// degenerate-ref error illustrates the FORM only: a hardcoded provider
// example steers agents in workspaces where that provider is not
// configured straight into the unknown-provider refusal (the issue's
// own reproduction hit exactly this).
func TestSeam_SplitModelRef_ErrorCarriesNoConcreteProvider(t *testing.T) {
	_, _, err := SplitModelRef("classifier")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "provider-id/model-id")
	for _, banned := range []string{"anthropic", "openai", "claude", "gpt", "thekaocloud"} {
		assert.NotContains(t, err.Error(), banned, "no concrete provider/model example may appear")
	}
}

// --- #1598 ask 2: whole-catalog capability index ----------------------------

// TestSeam_ModelCapabilities_Index pins the one-call capability index
// (tri-state preserved: known-true, known-false, unknown-absent) that
// list_models joins for vision discovery — over the 2.x catalog
// (GET /api/model, capabilities.input modalities).
func TestSeam_ModelCapabilities_Index(t *testing.T) {
	c := newSeamServer(t, func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, "/api/model", r.URL.Path)
		_, _ = w.Write([]byte(`{"location":{"directory":"/d"},"data":[` +
			`{"id":"p/vision","modelID":"vision","providerID":"p","limit":{"context":1000},"capabilities":{"input":["text","image"]}},` +
			`{"id":"p/text","modelID":"text","providerID":"p","limit":{"context":2000},"capabilities":{"input":["text"]}},` +
			`{"id":"p/nocaps","modelID":"nocaps","providerID":"p","limit":{"context":4000}}]}`))
	})
	idx, err := c.ModelCapabilities(context.Background())
	require.NoError(t, err)
	require.Contains(t, idx, "p")

	vis := idx["p"]["vision"]
	assert.True(t, vis.ImageInputKnown)
	assert.True(t, vis.ImageInput)
	assert.Equal(t, int64(1000), vis.ContextLimit)

	txt := idx["p"]["text"]
	assert.True(t, txt.ImageInputKnown)
	assert.False(t, txt.ImageInput)

	noc := idx["p"]["nocaps"]
	assert.False(t, noc.ImageInputKnown, "no capabilities block = unknown, never flattened to false")
	assert.False(t, noc.ImageInput)
}

// TestSeam_ModelCapabilities_Non2xx: wire failure is an error, never
// a silently empty index (the caller decides fail-open).
func TestSeam_ModelCapabilities_Non2xx(t *testing.T) {
	c := newSeamServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
	})
	_, err := c.ModelCapabilities(context.Background())
	require.Error(t, err)
}

// TestSeam_ModelCapabilities_SingleWireCall: the whole index is ONE
// GET /api/model — N models must not mean N round-trips.
func TestSeam_ModelCapabilities_SingleWireCall(t *testing.T) {
	calls := 0
	c := newSeamServer(t, func(w http.ResponseWriter, r *http.Request) {
		calls++
		_, _ = w.Write([]byte(`{"data":[{"id":"p/a","modelID":"a","providerID":"p"},{"id":"p/b","modelID":"b","providerID":"p"},{"id":"p/c","modelID":"c","providerID":"p"}]}`))
	})
	_, err := c.ModelCapabilities(context.Background())
	require.NoError(t, err)
	assert.Equal(t, 1, calls)
}

// TestClipRunes bounds-checks the excerpt helper.
func TestClipRunes(t *testing.T) {
	assert.Equal(t, "", clipRunes("", 10))
	assert.Equal(t, "abc", clipRunes("abc", 10))
	assert.Equal(t, "abc…", clipRunes("abcdef", 3), "max runes of content, ellipsis marks the cut")
	assert.Equal(t, "", clipRunes("abc", 0))
}
