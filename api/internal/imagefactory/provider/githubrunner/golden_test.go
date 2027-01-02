// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package githubrunner

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/api/internal/imagefactory/provider"
)

// goldenRequest is the fixed request of the golden test. The fixtures
// under testdata/ were captured from the PRE-move dispatcher
// (handlers/imagefactory_dispatcher.go at 9051c978a) for the equivalent
// dispatchRequest, through an httptest server: the body byte for byte, and
// every request header the server received, sorted by name.
var goldenRequest = provider.DispatchRequest{
	BuildID:       "3f9c2a1e-7b4d-4c8e-9a2f-1d6e5b0c4a7f",
	Key:           provider.BuildKey{Hash: "s-0123456789abcdef", BaseVersion: "2026.09.0"},
	BaseName:      "bookworm",
	BaseRef:       "ghcr.io/lenaxia/llmsafespaces/base:2026.09.0",
	Architectures: []string{"linux/amd64", "linux/arm64"},
	Dockerfile:    "FROM ghcr.io/lenaxia/llmsafespaces/base:2026.09.0\nRUN apt-get install -y \"ffmpeg\" <&> 'q'\n",
	Callback:      &provider.CallbackSpec{URL: "https://api.example.com/internal/image-factory", Token: "cbtok-0123456789abcdef"},
}

const goldenInstallToken = "ghs_installation-token-fixture"

// captureDispatch serves the App token flow and records the
// workflow_dispatch request.
type captureDispatch struct {
	mu      sync.Mutex
	body    []byte
	headers []string
}

func (c *captureDispatch) handler(t *testing.T) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/lenaxia/llmsafespaces-images/installation":
			_ = json.NewEncoder(w).Encode(map[string]any{"id": 77})
		case "/app/installations/77/access_tokens":
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{"token": goldenInstallToken})
		case "/repos/lenaxia/llmsafespaces-images/actions/workflows/image-build.yml/dispatches":
			body, err := io.ReadAll(r.Body)
			require.NoError(t, err)
			lines := []string{r.Method + " " + r.URL.RequestURI()}
			names := make([]string, 0, len(r.Header))
			for k := range r.Header {
				names = append(names, k)
			}
			sort.Strings(names)
			for _, k := range names {
				lines = append(lines, k+": "+strings.Join(r.Header[k], ","))
			}
			c.mu.Lock()
			c.body, c.headers = body, lines
			c.mu.Unlock()
			w.WriteHeader(http.StatusNoContent)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}
}

func readGolden(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", name)) //nolint:gosec // fixed test fixture path
	require.NoError(t, err)
	return b
}

// TestGolden_WorkflowDispatchIsByteIdentical is S3's first acceptance
// criterion: after the move, the provider's workflow_dispatch request —
// JSON body and headers — is byte-identical to the pre-move dispatcher's
// for a fixed request.
func TestGolden_WorkflowDispatchIsByteIdentical(t *testing.T) {
	capt := &captureDispatch{}
	srv := httptest.NewTLSServer(capt.handler(t))
	defer srv.Close()

	p, err := provider.New(Name, provider.Deps{
		HTTPClient: srv.Client(),
		Getenv:     func(k string) string { return testEnv()[k] },
	}, map[string]any{
		"owner": "lenaxia", "repo": "llmsafespaces-images", "workflowId": "image-build.yml", "ref": "main",
		"apiBaseURL": srv.URL,
	})
	require.NoError(t, err)
	req := goldenRequest
	req.Target = p.ImageTarget(req.Key)
	res, err := p.Dispatch(context.Background(), req)
	require.NoError(t, err)
	assert.Equal(t, provider.BuildRef("0"), res.Ref, "workflow_dispatch returns no run id: Ref \"0\", mirrored into gh_run_id as before")

	capt.mu.Lock()
	defer capt.mu.Unlock()
	assert.Equal(t, string(readGolden(t, "dispatch_body.golden.json")), string(capt.body), "workflow_dispatch body drifted from the pre-move dispatcher")
	assert.Equal(t, string(readGolden(t, "dispatch_headers.golden.txt")), strings.Join(capt.headers, "\n")+"\n",
		"workflow_dispatch headers drifted from the pre-move dispatcher")
}

// A configured callbackURL overrides the core's (legacy synthesis passes
// imageFactory.callbackURL through it); unset, the core's URL is sent.
func TestDispatch_CallbackURLOverride(t *testing.T) {
	capt := &captureDispatch{}
	srv := httptest.NewTLSServer(capt.handler(t))
	defer srv.Close()
	p, err := provider.New(Name, provider.Deps{HTTPClient: srv.Client(), Getenv: func(k string) string { return testEnv()[k] }},
		map[string]any{
			"owner": "lenaxia", "repo": "llmsafespaces-images", "workflowId": "image-build.yml",
			"apiBaseURL": srv.URL, "callbackURL": "https://override.example/internal/image-factory",
		})
	require.NoError(t, err)
	_, err = p.Dispatch(context.Background(), goldenRequest)
	require.NoError(t, err)
	var payload ghDispatchPayload
	require.NoError(t, json.Unmarshal(capt.body, &payload))
	assert.Equal(t, "https://override.example/internal/image-factory", payload.Inputs["callback_url"])
	assert.Equal(t, "cbtok-0123456789abcdef", payload.Inputs["callback_token"])
}
