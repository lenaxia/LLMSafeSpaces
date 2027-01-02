// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build integration

// #2585: the live-binary gate for the provider deadline. A provider that
// accepts the chat-completions request and never answers held a turn BUSY
// forever on the pinned 2.x binary (observed: 9+ minutes, one request, no
// error). With the platform's config writer armed with provider deadlines,
// the binary must end the turn itself, and the platform's translation must
// show the user a typed provider_timeout. Run against the pinned binary:
//
//	OPENCODE_BINARY=/opencode/usr/local/bin/opencode \
//	  go test -tags integration -run TestV2ProviderDeadline ./pkg/agent/opencode/
//
// RED before the fix: the writer rendered no deadline (the turn never
// ends within the bound), and the translation labeled the binary's
// "Timed out waiting for response headers" provider_error.

package opencode

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/pkg/agent"
	"github.com/lenaxia/llmsafespaces/pkg/session"
)

// deadlineMockPort is this file's fixed mock-provider port (the pinned
// binary's outbound fetch fails against ephemeral ports — see
// port_lifecycle_integration_test.go's file doc).
const deadlineMockPort = 14187

// startHangMock accepts every chat-completions POST and never answers
// (the load-balancer black hole); it counts the attempts.
func startHangMock(t *testing.T) *atomic.Int32 {
	t.Helper()
	ln, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", deadlineMockPort))
	if err != nil {
		t.Skipf("mock port %d unavailable: %v", deadlineMockPort, err)
	}
	var hits atomic.Int32
	done := make(chan struct{})
	srv := &http.Server{ReadHeaderTimeout: 5 * time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.Contains(r.URL.Path, "completions") {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		hits.Add(1)
		select {
		case <-r.Context().Done():
		case <-done:
		}
	})}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { close(done); _ = srv.Close() })
	return &hits
}

func TestV2ProviderDeadline_HungProviderEndsAsProviderTimeout(t *testing.T) {
	hits := startHangMock(t)
	binary := findOrDownloadBinaryV2(t)
	t.Setenv("OPENCODE_BINARY", binary)

	// The production render: the platform's config writer, armed with
	// short deadlines, renders the provider block the binary reads.
	path := filepath.Join(t.TempDir(), "agent-config.json")
	w := NewConfigWriter(path, WithProviderDeadlines(ProviderDeadlines{
		FirstToken: 3 * time.Second, Stall: 3 * time.Second, Request: time.Minute,
	}))
	require.NoError(t, w.SetProviders([]agent.ProviderEntry{{
		ID: "hang", APIKey: "test", BaseURL: fmt.Sprintf("http://127.0.0.1:%d/v1", deadlineMockPort),
		Models: []agent.ProviderModelEntry{{ID: "hangmodel", Name: "Hang", ContextLimit: 100000, OutputLimit: 4096}},
	}}))
	w.SetModel("hang/hangmodel")
	require.NoError(t, w.Rebuild())
	configJSON, err := os.ReadFile(path)
	require.NoError(t, err)
	require.Contains(t, string(configJSON), `"headerTimeout": 3000`, "the writer must render the first-token deadline")

	srv := StartIntegrationServer(t, 40976, string(configJSON))
	c := NewClient(srv.IntegrationBaseURL(), "test-password", nil, WithServerGeneration(true),
		WithHTTPClient(&http.Client{Timeout: 60 * time.Second}))
	ctx := context.Background()
	caps, err := c.Capabilities(ctx)
	require.NoError(t, err)
	require.True(t, caps.ServerGenerationV2, "this test requires a 2.x binary")

	id, err := c.SessionCreate(ctx, "")
	require.NoError(t, err)
	_, err = c.PromptV2(ctx, id, "hello", V2DeliverySteer)
	require.NoError(t, err)

	// Four attempts × 3s plus the binary's backoff is about 26s; 90s is
	// generous and still far below "no deadline".
	var last session.Message
	var found bool
	deadline := time.Now().Add(90 * time.Second)
	for time.Now().Before(deadline) && !found {
		raw, merr := c.MessagesV2(ctx, id)
		require.NoError(t, merr)
		// The turn is over only at its idle item (newest first); an
		// in-flight zero-part step is not the outcome yet.
		if len(raw) == 0 || raw[0].Type != "idle" {
			time.Sleep(time.Second)
			continue
		}
		for _, m := range translateV2History(raw) {
			if m.Type == session.MessageAssistant && m.Error != nil {
				last, found = m, true
			}
		}
		if !found {
			time.Sleep(time.Second)
		}
	}
	require.Truef(t, found, "the hung provider's turn never ended within 90s (attempts seen=%d): no provider deadline", hits.Load())
	require.Equal(t, session.ErrCodeProviderTimeout, last.Error.Code,
		"a silent provider must reach the user as provider_timeout (message %q)", last.Error.Message)
	require.Contains(t, last.Error.Message, "Timed out waiting for response headers")
	require.GreaterOrEqual(t, hits.Load(), int32(1), "the provider must have been asked")
}
