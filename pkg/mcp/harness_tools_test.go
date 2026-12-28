// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/pkg/types"
)

// harness_tools_test.go — tsk-torrid-sapling-kicks: harness_list /
// harness_enabled_set over the REAL HTTPClient against a fake API that
// reproduces the platform's contract: GET /api/v1/harnesses for any
// caller; PUT /api/v1/admin/settings/harness.enabled behind AdminGuard
// (non-admin → 404, the hidden-route posture), unknown ids → 400.

type fakeHarnessAPI struct {
	mu       sync.Mutex
	enabled  []string
	fallback bool
	puts     [][]string
	// piUndeliverable, when set, is the controller's reason pi cannot
	// be delivered (tsk-crimson-tanker-endures): pi drops out of the
	// offer while staying enabled.
	piUndeliverable string
}

func (f *fakeHarnessAPI) handler(t *testing.T) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		admin := r.Header.Get("Authorization") == "Bearer admin-key"
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/harnesses":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(f.buildCatalog())
		case r.Method == http.MethodPut && r.URL.Path == "/api/v1/admin/settings/harness.enabled":
			if !admin {
				w.WriteHeader(http.StatusNotFound) // AdminGuard
				return
			}
			var body struct {
				Value []string `json:"value"`
			}
			require.NoError(t, json.NewDecoder(r.Body).Decode(&body))
			for _, v := range body.Value {
				if v != "opencode" && v != "pi" {
					w.WriteHeader(http.StatusBadRequest)
					_, _ = w.Write([]byte(`{"error":"key \"harness.enabled\": unknown value(s) \"` + v + `\"; valid values: opencode, pi"}`))
					return
				}
			}
			f.puts = append(f.puts, body.Value)
			f.enabled = body.Value
			_, _ = w.Write([]byte(`{"key":"harness.enabled","value":[]}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})
}

func (f *fakeHarnessAPI) buildCatalog() HarnessCatalogResp {
	on := map[string]bool{}
	for _, h := range f.enabled {
		on[h] = true
	}
	cat := HarnessCatalogResp{}
	if f.fallback {
		cat.Fallback = true
		cat.FallbackReason = "failed to load instance settings: db down"
		on = map[string]bool{"opencode": true}
	}
	for _, id := range []string{"opencode", "pi"} {
		reason := ""
		if id == "pi" {
			reason = f.piUndeliverable
		}
		offered := on[id] && reason == ""
		if offered {
			cat.Enabled = append(cat.Enabled, id)
		}
		cat.Harnesses = append(cat.Harnesses, types.HarnessCatalogEntry{
			ID: id, Description: id + " harness", Enabled: offered, Locked: id == "opencode",
			Buildable: reason == "", UnbuildableReason: reason, Withheld: on[id] && reason != "",
		})
	}
	return cat
}

func newHarnessToolHandlers(t *testing.T, apiKey string, api *fakeHarnessAPI) *handlers {
	t.Helper()
	c, ts := newTestHTTPClient(api.handler(t))
	t.Cleanup(ts.Close)
	c.APIKey = apiKey
	return &handlers{client: c}
}

func callHarnessSet(t *testing.T, h *handlers, list []any) (*mcp.CallToolResult, string) {
	t.Helper()
	req := mcp.CallToolRequest{}
	req.Params.Arguments = map[string]any{"harnesses": list}
	res, err := h.harnessEnabledSet(context.Background(), req)
	require.NoError(t, err)
	txt, ok := mcp.AsTextContent(res.Content[0])
	require.True(t, ok)
	return res, txt.Text
}

func decodeHarnessResult(t *testing.T, s string) harnessListResult {
	t.Helper()
	var out harnessListResult
	require.NoError(t, json.Unmarshal([]byte(s), &out), s)
	return out
}

func TestHarnessList_Shape(t *testing.T) {
	api := &fakeHarnessAPI{enabled: []string{"opencode"}}
	h := newHarnessToolHandlers(t, "user-key", api) // any authenticated caller
	res, err := h.harnessList(context.Background(), mcp.CallToolRequest{})
	require.NoError(t, err)
	require.False(t, res.IsError)
	txt, _ := mcp.AsTextContent(res.Content[0])
	out := decodeHarnessResult(t, txt.Text)
	require.Len(t, out.Harnesses, 2)
	assert.Equal(t, "opencode", out.Harnesses[0].ID)
	assert.True(t, out.Harnesses[0].Enabled)
	assert.True(t, out.Harnesses[0].Locked)
	assert.Equal(t, "pi", out.Harnesses[1].ID)
	assert.False(t, out.Harnesses[1].Enabled)
	assert.False(t, out.Harnesses[1].Locked)
	assert.Equal(t, []string{"opencode"}, out.Enabled)
	assert.Empty(t, out.Note, "no note on a healthy read")

	// The raw JSON carries the documented field names.
	for _, k := range []string{`"harnesses"`, `"enabled"`, `"locked"`, `"id"`, `"description"`} {
		assert.Contains(t, txt.Text, k)
	}
}

func TestHarnessList_FallbackIsNoted(t *testing.T) {
	api := &fakeHarnessAPI{enabled: []string{"opencode", "pi"}, fallback: true}
	h := newHarnessToolHandlers(t, "user-key", api)
	res, err := h.harnessList(context.Background(), mcp.CallToolRequest{})
	require.NoError(t, err)
	txt, _ := mcp.AsTextContent(res.Content[0])
	out := decodeHarnessResult(t, txt.Text)
	assert.True(t, out.Fallback)
	assert.Equal(t, []string{"opencode"}, out.Enabled)
	assert.Contains(t, out.Note, "FALLBACK")
	assert.Contains(t, out.Note, "db down")
}

func TestHarnessEnabledSet_AdminRoundTrip(t *testing.T) {
	api := &fakeHarnessAPI{enabled: []string{"opencode"}}
	h := newHarnessToolHandlers(t, "admin-key", api)

	res, txt := callHarnessSet(t, h, []any{"opencode", "pi"})
	require.False(t, res.IsError, txt)
	out := decodeHarnessResult(t, txt)
	assert.Equal(t, []string{"opencode", "pi"}, out.Enabled, "the effective list is returned")
	assert.Contains(t, out.Note, "already bound keep their harness")
	assert.Equal(t, [][]string{{"opencode", "pi"}}, api.puts)

	// harness_list sees it.
	lres, err := h.harnessList(context.Background(), mcp.CallToolRequest{})
	require.NoError(t, err)
	ltxt, _ := mcp.AsTextContent(lres.Content[0])
	assert.Equal(t, []string{"opencode", "pi"}, decodeHarnessResult(t, ltxt.Text).Enabled)

	// Full list, not a delta: [opencode] withdraws pi.
	res, txt = callHarnessSet(t, h, []any{"opencode"})
	require.False(t, res.IsError, txt)
	assert.Equal(t, []string{"opencode"}, decodeHarnessResult(t, txt).Enabled)
}

func TestHarnessEnabledSet_OpencodeCannotBeRemoved(t *testing.T) {
	api := &fakeHarnessAPI{enabled: []string{"opencode"}}
	h := newHarnessToolHandlers(t, "admin-key", api)

	res, txt := callHarnessSet(t, h, []any{"pi"})
	require.False(t, res.IsError, txt)
	out := decodeHarnessResult(t, txt)
	assert.Equal(t, []string{"opencode", "pi"}, out.Enabled)
	assert.Contains(t, out.Note, "opencode kept (locked")
	assert.Equal(t, []string{"opencode", "pi"}, api.puts[0], "the write itself carries opencode")

	res, txt = callHarnessSet(t, h, []any{})
	require.False(t, res.IsError, txt)
	assert.Equal(t, []string{"opencode"}, api.puts[1], "an empty list still keeps opencode")
}

func TestHarnessEnabledSet_NonAdminIs403(t *testing.T) {
	api := &fakeHarnessAPI{enabled: []string{"opencode"}}
	h := newHarnessToolHandlers(t, "user-key", api)
	res, txt := callHarnessSet(t, h, []any{"opencode", "pi"})
	require.True(t, res.IsError)
	assert.Contains(t, txt, "403")
	assert.Contains(t, txt, "platform admin")
	assert.NotContains(t, strings.ToLower(txt), "not found", "AdminGuard's 404 is reported as the authorization failure it is")
	assert.Empty(t, api.puts)
}

func TestHarnessEnabledSet_UnknownIDRejectedNamingValidOnes(t *testing.T) {
	api := &fakeHarnessAPI{enabled: []string{"opencode"}}
	h := newHarnessToolHandlers(t, "admin-key", api)
	res, txt := callHarnessSet(t, h, []any{"opencode", "pii", "claude"})
	require.True(t, res.IsError)
	assert.Contains(t, txt, `"pii"`)
	assert.Contains(t, txt, `"claude"`)
	assert.Contains(t, txt, "valid ids: opencode, pi")
	assert.Empty(t, api.puts, "nothing is written when any id is unknown")
}

func TestHarnessEnabledSet_BadArguments(t *testing.T) {
	api := &fakeHarnessAPI{enabled: []string{"opencode"}}
	h := newHarnessToolHandlers(t, "admin-key", api)

	res, err := h.harnessEnabledSet(context.Background(), mcp.CallToolRequest{})
	require.NoError(t, err)
	assert.True(t, res.IsError, "missing list")

	res, txt := callHarnessSet(t, h, []any{"opencode", 7})
	assert.True(t, res.IsError)
	assert.Contains(t, txt, "array of strings")
	assert.Empty(t, api.puts)
}

func TestHarnessEnabledSet_ServerRejectionSurfaces(t *testing.T) {
	// Defense in depth: if the catalog read and the server's vocabulary
	// ever disagree, the server's self-teaching 400 reaches the caller.
	m := new(MockAPIClient)
	m.On("ListHarnesses", context.Background()).Return(&HarnessCatalogResp{
		Harnesses: []types.HarnessCatalogEntry{{ID: "opencode", Locked: true, Enabled: true}, {ID: "pi"}},
		Enabled:   []string{"opencode"},
	}, nil)
	m.On("SetEnabledHarnesses", context.Background(), []string{"opencode", "pi"}).
		Return(errors.New(`API error 400: {"error":"key \"harness.enabled\": unknown value(s) \"pi\"; valid values: opencode"}`))
	h := &handlers{client: m}
	res, txt := callHarnessSet(t, h, []any{"pi"})
	require.True(t, res.IsError)
	assert.Contains(t, txt, "400")
	assert.Contains(t, txt, "valid values")
	m.AssertExpectations(t)
}

// tsk-crimson-tanker-endures: an enabled harness the controller cannot
// deliver is named in the note on BOTH tools — harness_enabled_set's
// "saved" must never read as "offered".
func TestHarnessTools_UndeliverableIsNoted(t *testing.T) {
	const reason = "pi requires the agentd sidecar topology"
	api := &fakeHarnessAPI{enabled: []string{"opencode"}, piUndeliverable: reason}
	h := newHarnessToolHandlers(t, "admin-key", api)

	res, txt := callHarnessSet(t, h, []any{"opencode", "pi"})
	require.False(t, res.IsError, txt)
	out := decodeHarnessResult(t, txt)
	assert.Equal(t, []string{"opencode"}, out.Enabled, "pi is not offered")
	assert.Contains(t, out.Note, "pi is enabled but NOT offered: "+reason)

	res2, err := h.harnessList(context.Background(), mcp.CallToolRequest{})
	require.NoError(t, err)
	t2, _ := mcp.AsTextContent(res2.Content[0])
	out2 := decodeHarnessResult(t, t2.Text)
	assert.Contains(t, out2.Note, "pi is enabled but NOT offered: "+reason)
	assert.Contains(t, t2.Text, `"buildable":false`)
	assert.Contains(t, t2.Text, `"unbuildableReason"`)
	assert.Contains(t, t2.Text, `"withheld":true`)
}
