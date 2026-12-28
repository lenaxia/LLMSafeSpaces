// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build integration

// #2585 / #2631 review r1: the auth-store-delivered credential class
// (opencode.AuthStoreDelivered: the kind=opencode zen credential, which
// reaches opencode through auth.json and renders NO provider block) must
// carry the provider deadline too. It is the class live workspaces use
// today (the opencode free-tier credential), so leaving it unbounded left
// #2585 open in production.
//
// The pin boots the pinned 2.x binary exactly the way a zen-only pod
// boots: the credential in the pre-boot auth.json and the agent config
// rendered by the platform's writer (armed with short deadlines, no
// provider entries). The zen provider's built-in endpoints are HTTPS on
// opencode.ai, so the black hole is an HTTPS proxy that accepts every
// CONNECT and never answers: the request never gets response headers,
// exactly a provider that accepts the connection and goes silent. The
// writer's render is not modified for the test (no baseURL override),
// so what is proven is the production block on the production path.
//
//	OPENCODE_BINARY=/opencode/usr/local/bin/opencode \
//	  go test -tags integration -run TestV2ProviderDeadline_AuthStore ./pkg/agent/opencode/
//
// RED before the fix: the writer rendered no provider block for this
// class, so the hung request was never bounded and the turn never ended.

package opencode

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/pkg/session"
)

// authStoreProbeKey is the synthetic zen key; it never leaves the box
// (every CONNECT lands in the black hole below).
const authStoreProbeKey = "sk-authstore-deadline-probe"

// startHangProxy is an HTTP(S) proxy black hole: it accepts each
// connection, reads the CONNECT (or plain proxied request) head, records
// the target host and then never answers. It returns the proxy URL and
// the recorded hosts.
func startHangProxy(t *testing.T) (string, func() []string) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	var (
		mu    sync.Mutex
		hosts []string
		conns []net.Conn
	)
	go func() {
		for {
			c, aerr := ln.Accept()
			if aerr != nil {
				return
			}
			mu.Lock()
			conns = append(conns, c)
			mu.Unlock()
			go func(c net.Conn) {
				req, rerr := http.ReadRequest(bufio.NewReader(c))
				if rerr != nil {
					return
				}
				mu.Lock()
				hosts = append(hosts, req.Host)
				mu.Unlock()
				// Never answer: hold the connection until cleanup.
			}(c)
		}
	}()
	t.Cleanup(func() {
		_ = ln.Close()
		mu.Lock()
		for _, c := range conns {
			_ = c.Close()
		}
		mu.Unlock()
	})
	return "http://" + ln.Addr().String(), func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), hosts...)
	}
}

// renderAuthStoreOnlyConfig is the zen-only pod's writer render: deadlines
// armed, no provider entries staged (the zen credential is filtered out
// before the writer, providerInterchangeEntries). The zen model is chosen
// per session (the platform's session-model set, postModel), as a zen-only
// workspace does: the writer has no catalog entry to resolve it against.
func renderAuthStoreOnlyConfig(t *testing.T, armed bool) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "agent-config.json")
	var opts []ConfigWriterOption
	if armed {
		opts = append(opts, WithProviderDeadlines(ProviderDeadlines{
			FirstToken: 3 * time.Second, Stall: 3 * time.Second, Request: time.Minute,
		}))
	}
	w := NewConfigWriter(path, opts...)
	require.NoError(t, w.Rebuild())
	b, err := os.ReadFile(path)
	require.NoError(t, err)
	return string(b)
}

// bootAuthStoreServer boots the pinned 2.x binary with the zen key in the
// pre-boot auth.json and every outbound HTTP(S) request routed into the
// black-hole proxy (loopback excluded, so the test's own client reaches
// the server).
func bootAuthStoreServer(t *testing.T, configJSON, proxyURL string) *Client {
	t.Helper()
	binary := findOrDownloadBinaryV2(t)
	t.Setenv("OPENCODE_BINARY", binary)
	srv := startOpencodeServerWithOptions(t, 0, configJSON, serverBootOptions{
		authJSON: fmt.Sprintf(`{"opencode":{"type":"api","key":%q}}`, authStoreProbeKey),
		extraEnv: map[string]string{
			"HTTPS_PROXY": proxyURL, "https_proxy": proxyURL,
			"HTTP_PROXY": proxyURL, "http_proxy": proxyURL,
			"NO_PROXY": "127.0.0.1,localhost", "no_proxy": "127.0.0.1,localhost",
		},
	})
	c := NewClient(srv.IntegrationBaseURL(), "test-password", nil, WithServerGeneration(true),
		WithHTTPClient(&http.Client{Timeout: 60 * time.Second}))
	caps, err := c.Capabilities(context.Background())
	require.NoError(t, err)
	require.True(t, caps.ServerGenerationV2, "this test requires a 2.x binary")
	return c
}

// awaitTurnError waits up to bound for the session's turn to end with an
// assistant error, returning it (found=false when the turn is still open).
func awaitTurnError(t *testing.T, c *Client, id string, bound time.Duration) (session.Message, bool) {
	t.Helper()
	ctx := context.Background()
	deadline := time.Now().Add(bound)
	for time.Now().Before(deadline) {
		raw, err := c.MessagesV2(ctx, id)
		require.NoError(t, err)
		if len(raw) > 0 && raw[0].Type == "idle" {
			for _, m := range translateV2History(raw) {
				if m.Type == session.MessageAssistant && m.Error != nil {
					return m, true
				}
			}
		}
		time.Sleep(time.Second)
	}
	return session.Message{}, false
}

// authStoreZenModel is a zen model from the pinned binary's catalog,
// served over the OpenAI-compatible package.
const authStoreZenModel = "deepseek-v4.1-flash-free"

// promptZen sets the session model to the zen model (the production
// session-model path) and sends one prompt.
func promptZen(t *testing.T, c *Client) string {
	t.Helper()
	ctx := context.Background()
	id, err := c.SessionCreate(ctx, "")
	require.NoError(t, err)
	require.NoError(t, c.postModel(ctx, id, modelRefID{ID: authStoreZenModel, ProviderID: "opencode"}))
	_, err = c.PromptV2(ctx, id, "hello", V2DeliverySteer)
	require.NoError(t, err)
	return id
}

func TestV2ProviderDeadline_AuthStoreCredentialEndsAsProviderTimeout(t *testing.T) {
	proxyURL, hosts := startHangProxy(t)
	configJSON := renderAuthStoreOnlyConfig(t, true)
	require.Contains(t, configJSON, `"headerTimeout": 3000`,
		"the writer must render the deadline for the auth-store class (no provider entries staged)")
	require.NotContains(t, configJSON, authStoreProbeKey, "the credential stays in the auth store, never the config")

	c := bootAuthStoreServer(t, configJSON, proxyURL)
	ctx := context.Background()

	// The minimal block must not break the auth-store credential: the
	// credential is still the active opencode credential, and the zen
	// catalog still resolves the model.
	creds, err := c.ListCredentialsV2(ctx)
	require.NoError(t, err)
	var active bool
	for _, cr := range creds {
		var v credentialValueV2
		if cr.IntegrationID == "opencode" && cr.Active && json.Unmarshal(cr.Value, &v) == nil && v.Key == authStoreProbeKey {
			active = true
		}
	}
	require.True(t, active, "the auth-store zen credential must stay the active opencode credential (%d entries)", len(creds))

	id := promptZen(t, c)

	last, found := awaitTurnError(t, c, id, 90*time.Second)
	require.Truef(t, found, "the hung zen request's turn never ended within 90s (proxied hosts %v): the auth-store class is unbounded", hosts())
	require.Equal(t, session.ErrCodeProviderTimeout, last.Error.Code,
		"a silent zen provider must reach the user as provider_timeout (message %q)", last.Error.Message)
	require.Contains(t, last.Error.Message, "Timed out waiting for response headers")
	var zen bool
	for _, h := range hosts() {
		if strings.HasPrefix(h, "opencode.ai") {
			zen = true
		}
	}
	require.Truef(t, zen, "the request must have gone to the zen endpoint (proxied hosts %v)", hosts())
}

// TestV2ProviderDeadline_AuthStoreUnarmedStaysHung is the RED twin: the
// same boot without the deadline render is still open well past the
// armed bound. It shows the proxy black hole really hangs the zen request
// (so the armed pin's timeout is the deadline's doing, not the proxy's).
func TestV2ProviderDeadline_AuthStoreUnarmedStaysHung(t *testing.T) {
	proxyURL, hosts := startHangProxy(t)
	configJSON := renderAuthStoreOnlyConfig(t, false)
	require.NotContains(t, configJSON, "headerTimeout")

	c := bootAuthStoreServer(t, configJSON, proxyURL)
	id := promptZen(t, c)

	// The armed pin ends in about 4 × 3s plus backoff; 45s unarmed with
	// no end is the pre-fix hang.
	last, found := awaitTurnError(t, c, id, 45*time.Second)
	require.Falsef(t, found, "without the deadline the zen turn must still be open (got %+v)", last.Error)
	require.NotEmpty(t, hosts(), "the zen request must have reached the black hole")
}

// zenCatalog lists the opencode provider's model ids the booted binary
// serves (GET /api/model), retried over the catalog's boot window.
func zenCatalog(t *testing.T, c *Client) map[string]bool {
	t.Helper()
	ctx := context.Background()
	for i := 0; i < 20; i++ {
		raw, err := c.ListModelsV2(ctx)
		require.NoError(t, err)
		var doc struct {
			Data []struct {
				ID         string `json:"id"`
				ProviderID string `json:"providerID"`
			} `json:"data"`
		}
		require.NoError(t, json.Unmarshal(raw, &doc))
		ids := map[string]bool{}
		for _, m := range doc.Data {
			if m.ProviderID == authStoreProviderID {
				ids[m.ID] = true
			}
		}
		if len(ids) > 0 {
			return ids
		}
		time.Sleep(500 * time.Millisecond)
	}
	return nil
}

// TestV2ProviderDeadline_AuthStoreBlockKeepsTheCredential: the
// deadline-only block must not change what the auth-store credential
// unlocks. The key-gated zen catalog is the observable (measured on
// 2.5.1: 87 opencode models with a key in the auth store, 9 without),
// so the armed and unarmed boots with the same key must serve the same
// catalog, and both must exceed the keyless one.
func TestV2ProviderDeadline_AuthStoreBlockKeepsTheCredential(t *testing.T) {
	proxyURL, _ := startHangProxy(t)
	armed := zenCatalog(t, bootAuthStoreServer(t, renderAuthStoreOnlyConfig(t, true), proxyURL))
	unarmed := zenCatalog(t, bootAuthStoreServer(t, renderAuthStoreOnlyConfig(t, false), proxyURL))
	require.NotEmpty(t, unarmed, "the unarmed boot must serve the zen catalog")
	require.Equal(t, unarmed, armed, "the deadline-only block changed the catalog the auth-store credential unlocks")
	require.True(t, armed[authStoreZenModel], "the zen model %s must be served", authStoreZenModel)

	srv := startOpencodeServerWithOptions(t, 0, renderAuthStoreOnlyConfig(t, true), serverBootOptions{
		extraEnv: map[string]string{"HTTPS_PROXY": proxyURL, "https_proxy": proxyURL, "NO_PROXY": "127.0.0.1,localhost", "no_proxy": "127.0.0.1,localhost"},
	})
	keyless := zenCatalog(t, NewClient(srv.IntegrationBaseURL(), "test-password", nil, WithServerGeneration(true)))
	require.Greaterf(t, len(armed), len(keyless),
		"the auth-store key must still unlock more than the keyless catalog (armed %d, keyless %d)", len(armed), len(keyless))
}
