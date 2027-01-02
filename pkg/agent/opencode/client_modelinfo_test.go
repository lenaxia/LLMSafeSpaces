// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package opencode

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/pkg/agentd"
)

// client_modelinfo_test.go — pins ModelInfo's image-input resolution
// over the opencode 2.x model catalog (GET /api/model): the
// capabilities.input modality list carries the signal.
//
// Capabilities present = KNOWN; "image" among the inputs =
// vision-capable. No capabilities = UNKNOWN (#1307 fail-safe: never
// refuse on unknown).

func modelInfoServer(t *testing.T, body string) *Client {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/model" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		user, pass, ok := r.BasicAuth()
		if !ok || user != agentd.AuthUsername || pass != "pw" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	return NewClient(srv.URL, "pw", nil)
}

// modelCatalogBody renders a one-model /api/model document for p/m
// with the given capabilities JSON ("" = no capabilities key).
func modelCatalogBody(capabilities string) string {
	entry := `{"id":"p/m","modelID":"m","providerID":"p","name":"M","enabled":true`
	if capabilities != "" {
		entry += `,"capabilities":` + capabilities
	}
	return `{"location":{"directory":"/ws"},"data":[` + entry + `}]}`
}

func TestModelInfo_ImageSignalVariants(t *testing.T) {
	cases := []struct {
		name         string
		capabilities string
		// wantKnown/wantInput describe the EXPECTED resolved view.
		wantKnown bool
		wantInput bool
	}{
		{
			name:         "image input",
			capabilities: `{"tools":true,"input":["text","image"],"output":["text"]}`,
			wantKnown:    true,
			wantInput:    true,
		},
		{
			name:         "text-only input",
			capabilities: `{"tools":true,"input":["text"],"output":["text"]}`,
			wantKnown:    true,
			wantInput:    false,
		},
		{
			// A capability block WITHOUT an input list: UNKNOWN, never
			// text-only (#1307) — the pre-fix predicate read it as known.
			name:         "capabilities without input unknown",
			capabilities: `{"tools":true,"output":["text"]}`,
			wantKnown:    false,
			wantInput:    false,
		},
		{
			// No capabilities at all: UNKNOWN, never text-only (#1307).
			name:      "no capabilities unknown",
			wantKnown: false,
			wantInput: false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := modelInfoServer(t, modelCatalogBody(tc.capabilities))
			info, err := c.ModelInfo(context.Background(), "p", "m")
			require.NoError(t, err)
			require.NotNil(t, info)
			assert.Equal(t, tc.wantKnown, info.ImageInputKnown)
			assert.Equal(t, tc.wantInput, info.ImageInput)
		})
	}
}

func TestModelInfo_ModelAbsent_Error(t *testing.T) {
	c := modelInfoServer(t, `{"location":{"directory":"/ws"},"data":[{"id":"p/other","modelID":"other","providerID":"p","name":"Other","enabled":true}]}`)
	_, err := c.ModelInfo(context.Background(), "p", "m")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "not found in the workspace catalog")
}
