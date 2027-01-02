// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package opencode

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"go.uber.org/zap/zaptest"

	"github.com/lenaxia/llmsafespaces/pkg/agentd"
	"github.com/lenaxia/llmsafespaces/pkg/secrets"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestPushCredentials_Success(t *testing.T) {
	var gotPayload credentialCreateV2
	var gotRoute string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, pw, ok := r.BasicAuth()
		if !ok || user != agentd.AuthUsername || pw != "test-pw" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		gotRoute = r.Method + " " + r.URL.Path
		_ = json.NewDecoder(r.Body).Decode(&gotPayload)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	c := NewClient(srv.URL, "test-pw", zaptest.NewLogger(t))
	err := c.PushCredentials(context.Background(), []secrets.LLMProviderData{
		{Kind: "openai", Slug: "openai", APIKey: "sk-test"},
	})
	require.NoError(t, err)
	assert.Equal(t, "POST /api/credential", gotRoute)
	assert.Equal(t, "openai", gotPayload.IntegrationID)
	assert.Equal(t, "sk-test", gotPayload.Value.Key)
	assert.Equal(t, "key", gotPayload.Value.Type)
}

func TestPushCredentials_RetriesOn5xx(t *testing.T) {
	var attempts int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := atomic.AddInt32(&attempts, 1)
		if n <= 2 {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	c := NewClient(srv.URL, "test-pw", zaptest.NewLogger(t))
	err := c.PushCredentials(context.Background(), []secrets.LLMProviderData{
		{Kind: "openai", Slug: "openai", APIKey: "sk-test"},
	})
	require.NoError(t, err)
	assert.Equal(t, int32(3), atomic.LoadInt32(&attempts))
}

func TestPushCredentials_NoRetryOn4xx(t *testing.T) {
	var attempts int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&attempts, 1)
		w.WriteHeader(http.StatusBadRequest)
	}))
	defer srv.Close()

	c := NewClient(srv.URL, "test-pw", zaptest.NewLogger(t))
	err := c.PushCredentials(context.Background(), []secrets.LLMProviderData{
		{Kind: "openai", Slug: "openai", APIKey: "sk-test"},
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "returned 400")
	assert.Equal(t, int32(1), atomic.LoadInt32(&attempts))
}

func TestPushCredentials_ContextCancellation(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	c := NewClient(srv.URL, "test-pw", zaptest.NewLogger(t))
	err := c.PushCredentials(ctx, []secrets.LLMProviderData{
		{Kind: "openai", Slug: "openai", APIKey: "sk-test"},
	})
	require.Error(t, err)
}

func TestPushCredentials_MaxRetriesExceeded(t *testing.T) {
	var attempts int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&attempts, 1)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()

	c := NewClient(srv.URL, "test-pw", zaptest.NewLogger(t))
	err := c.PushCredentials(context.Background(), []secrets.LLMProviderData{
		{Kind: "openai", Slug: "openai", APIKey: "sk-test"},
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "returned 500")
	assert.Equal(t, int32(3), atomic.LoadInt32(&attempts))
}

func TestPushCredentials_PartialFailure(t *testing.T) {
	var calledProvider string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body credentialCreateV2
		_ = json.NewDecoder(r.Body).Decode(&body)
		calledProvider = body.IntegrationID
		w.WriteHeader(http.StatusBadRequest)
	}))
	defer srv.Close()

	c := NewClient(srv.URL, "test-pw", zaptest.NewLogger(t))
	err := c.PushCredentials(context.Background(), []secrets.LLMProviderData{
		{Kind: "anthropic", Slug: "anthropic", APIKey: "key-b"},
		{Kind: "openai", Slug: "openai", APIKey: "key-c"},
	})
	require.Error(t, err)
	assert.Equal(t, "anthropic", calledProvider)
	assert.Contains(t, err.Error(), "anthropic")
}

// TestPushCredentials_ZenKindDeliveredToAuthStore pins the #1300 2(a)
func TestPushCredentials_ZenKindDeliveredToAuthStore(t *testing.T) {
	var mu sync.Mutex
	var puts []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/api/credential" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		var body credentialCreateV2
		_ = json.NewDecoder(r.Body).Decode(&body)
		mu.Lock()
		puts = append(puts, body.IntegrationID)
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	c := NewClient(srv.URL, "test-pw", zaptest.NewLogger(t))
	err := c.PushCredentials(context.Background(), []secrets.LLMProviderData{
		{Kind: "opencode", Slug: "opencode-free-tier", APIKey: "public"},
		{Kind: "openai_compatible", Slug: "proxy", APIKey: "sk-1", BaseURL: "https://p/v1",
			Models: []secrets.LLMModelConfig{{ID: "m1"}}},
	})
	require.NoError(t, err)
	mu.Lock()
	defer mu.Unlock()
	assert.ElementsMatch(t, []string{"opencode-free-tier", "proxy"}, puts,
		"zen-kind credentials must reach the auth store on the reload path (their only live delivery — the config render skips them per 2(a))")
}

// TestPushCredentials_IRSABackedNeverPostsCredential is the born-red pin
// for the "Missing auth credential: value" empty-turn bug: an IRSA-backed
// provider (secrets.LLMProviderData.IsIRSABacked == true, APIKey == "" by
// construction — Validate() rejects a non-empty one) must NEVER reach
// POST /api/credential (setAuthV2) or PUT /auth/:providerID (setAuth) —
// pushing it verbatim creates a {"type":"key","key":""} credential that
// pre-empts opencode's own SigV4/IRSA credential path on every later
// Bedrock request (model-resolver.ts's nativeCredentialSettings checks
// credential.type=="key" before the Bedrock sigv4-forcing branch).
//
// Confirmed born-red on the pre-fix code: reverting PushCredentials to
// its unguarded form (looping every provider straight into c.setAuth,
// no IsIRSABacked/empty-key check) makes this test observe exactly one
// POST /api/credential for "amazon-bedrock" with Value.Key == "" — the
// live incident's exact shape.
func TestPushCredentials_IRSABackedNeverPostsCredential(t *testing.T) {
	var mu sync.Mutex
	var posted []credentialCreateV2
	var deleted []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, _, ok := r.BasicAuth(); !ok {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/credential":
			var body credentialCreateV2
			_ = json.NewDecoder(r.Body).Decode(&body)
			mu.Lock()
			posted = append(posted, body)
			mu.Unlock()
			w.WriteHeader(http.StatusOK)
		case r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, "/api/credential/"):
			mu.Lock()
			deleted = append(deleted, r.URL.Path[len("/api/credential/"):])
			mu.Unlock()
			w.WriteHeader(http.StatusNotFound) // no prior credential in this test — 404 counts as success
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	c := NewClient(srv.URL, "test-pw", zaptest.NewLogger(t))
	err := c.PushCredentials(context.Background(), []secrets.LLMProviderData{
		{Kind: "amazon_bedrock", Slug: "amazon-bedrock", IsIRSABacked: true, Region: "us-west-2"},
		{Kind: "openai", Slug: "openai", APIKey: "sk-test"}, // a normal provider in the SAME batch must still push
	})
	require.NoError(t, err)

	mu.Lock()
	defer mu.Unlock()
	var bedrockPosted, openaiPosted bool
	for _, p := range posted {
		if p.IntegrationID == "amazon-bedrock" {
			bedrockPosted = true
		}
		if p.IntegrationID == "openai" {
			openaiPosted = true
		}
	}
	assert.False(t, bedrockPosted, "an IRSA-backed provider must never reach POST /api/credential — pushing APIKey=\"\" creates the exact empty 'type:key' credential that broke live Bedrock generation")
	assert.True(t, openaiPosted, "the guard is per-provider: a normal, non-IRSA provider in the SAME batch must still push normally")
	assert.Contains(t, deleted, "amazon-bedrock", "the IRSA-backed provider's slug must still be targeted by a cleanup delete, even with nothing to delete in this test (404 counts as success)")
}

// TestPushCredentials_EmptyAPIKeyNeverPostsCredential pins the second
// half of the guard: ANY provider with an empty APIKey is skipped, not
// only ones explicitly marked IsIRSABacked — the live incident's exact
// data shape (an IRSA-backed secrets.LLMProviderData structurally has
// APIKey=="", but the guard checks the empty string directly so a future
// IRSA-unmarked-but-keyless provider shape is covered too).
func TestPushCredentials_EmptyAPIKeyNeverPostsCredential(t *testing.T) {
	var mu sync.Mutex
	var posted []credentialCreateV2
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/credential":
			var body credentialCreateV2
			_ = json.NewDecoder(r.Body).Decode(&body)
			mu.Lock()
			posted = append(posted, body)
			mu.Unlock()
			w.WriteHeader(http.StatusOK)
		case r.Method == http.MethodDelete:
			w.WriteHeader(http.StatusNotFound)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	c := NewClient(srv.URL, "test-pw", zaptest.NewLogger(t))
	err := c.PushCredentials(context.Background(), []secrets.LLMProviderData{
		{Kind: "some-future-kind", Slug: "keyless-thing", IsIRSABacked: false, APIKey: ""},
	})
	require.NoError(t, err)

	mu.Lock()
	defer mu.Unlock()
	assert.Empty(t, posted, "an empty APIKey must never reach POST /api/credential, regardless of IsIRSABacked")
}

// TestPushCredentials_CleanupDeleteFailureNotFatal pins
// cleanupIRSACredential's documented error contract (client.go's
// PushCredentials doc comment: "A cleanup-delete failure for a skipped
// provider is logged ... but never returned — a best-effort cleanup
// must not turn into a reason to abort staging every OTHER provider in
// the batch"). The only prior coverage of the delete path asserted the
// 404-success arm; this exercises the genuine FAILURE arm (DELETE
// returns 500) and proves it is swallowed, not propagated: PushCredentials
// still returns nil, and a normal provider later in the SAME batch
// still reaches POST /api/credential. Without this pin, a future change
// that propagated the delete error would silently abort staging every
// remaining provider in the batch — indistinguishable from the intended
// behavior by the existing tests alone.
func TestPushCredentials_CleanupDeleteFailureNotFatal(t *testing.T) {
	var mu sync.Mutex
	var posted []credentialCreateV2
	var deleteAttempts int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/credential":
			var body credentialCreateV2
			_ = json.NewDecoder(r.Body).Decode(&body)
			mu.Lock()
			posted = append(posted, body)
			mu.Unlock()
			w.WriteHeader(http.StatusOK)
		case r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, "/api/credential/"):
			mu.Lock()
			deleteAttempts++
			mu.Unlock()
			// A genuine failure, NOT 404 -- DeleteCredentialV2 treats
			// 404 as success already; this exercises the real error
			// path cleanupIRSACredential must swallow.
			w.WriteHeader(http.StatusInternalServerError)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	c := NewClient(srv.URL, "test-pw", zaptest.NewLogger(t))
	err := c.PushCredentials(context.Background(), []secrets.LLMProviderData{
		{Kind: "amazon_bedrock", Slug: "amazon-bedrock", IsIRSABacked: true, Region: "us-west-2"},
		{Kind: "openai", Slug: "openai", APIKey: "sk-test"}, // must still push despite the cleanup delete failing above
	})

	require.NoError(t, err, "a cleanup-delete failure for a skipped provider must never be returned from PushCredentials — it is logged, not propagated, so the rest of the batch is never aborted by it")

	mu.Lock()
	defer mu.Unlock()
	assert.GreaterOrEqual(t, deleteAttempts, 1, "the delete must have been attempted (and failed) for the IRSA-backed provider")
	var openaiPosted bool
	for _, p := range posted {
		if p.IntegrationID == "openai" {
			openaiPosted = true
		}
	}
	assert.True(t, openaiPosted, "a normal provider in the SAME batch must still push even though the IRSA-backed provider's cleanup delete failed")
}

// TestGetSessionStatuses_WireDriftCorruption (leg-10, epic-71 /
// leg10-pins, #1312 — review r1 extended sweep): the four canonical
// corruption shapes riding a 200 on GET /session/status must fail AT
// THE PARSE — a lenient decode would hand the caller a phantom
// all-idle map (every unknown session looks idle).
func TestGetSessionStatuses_WireDriftCorruption(t *testing.T) {
	// trailing_garbage carries a type-satisfying prefix (a valid status
	// map) — a lenient decode would hand the caller a phantom map.
	modes := []struct {
		name string
		body string
	}{
		{"invalid_json", `{"ses_1":{"ty`},
		{"trailing_garbage", `{"ses_1":{"type":"idle"}}garbage-bytes`},
		{"empty_body", ``},
		{"html_error_page", `<html><body>502 Bad Gateway</body></html>`},
	}
	for _, mode := range modes {
		t.Run(mode.name, func(t *testing.T) {
			srv := seamDriftServer(t, mode.body)
			_, err := srv.GetSessionStatuses(context.Background())
			require.Error(t, err, "a corrupted 200 must never parse as a status map")
			assert.Contains(t, err.Error(), "decode",
				"the corrupted 200 must fail AT THE PARSE")
		})
	}
}
