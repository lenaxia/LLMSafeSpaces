// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package githubrunner

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/api/internal/imagefactory/provider"
)

func validRaw() map[string]any {
	return map[string]any{"owner": "lenaxia", "repo": "llmsafespaces-images", "workflowId": "image-build.yml"}
}

func newTestProvider(t *testing.T, raw map[string]any) *Provider {
	t.Helper()
	p, err := New(provider.Deps{Getenv: func(k string) string { return testEnv()[k] }}, raw)
	require.NoError(t, err)
	return p.(*Provider)
}

func TestRegistered(t *testing.T) {
	t.Parallel()
	assert.Contains(t, provider.Names(), Name)
	assert.Equal(t, []string{AppIDEnv, PrivateKeyEnv}, Meta.SecretEnv)
}

// Capabilities (design §4): S3's move kept today's; S3b adds exactly the
// 45m core deadline (NEG_PushNoDeadline: push-only needs one).
func TestCapabilities(t *testing.T) {
	t.Parallel()
	c := newTestProvider(t, validRaw()).Capabilities()
	assert.Equal(t, provider.CompletionPush, c.Completion, "push only")
	assert.Equal(t, 45*time.Minute, c.MaxBuildDuration, "S3b: the 45m core deadline")
	assert.Equal(t, provider.IdempotencyOutcomeOnly, c.Idempotency)
	assert.Zero(t, c.DispatchRetries, "workflow_dispatch has no idempotency key: never retried")
	assert.False(t, c.AdoptExisting)
	assert.Zero(t, c.MaxContextBytes)
	assert.Equal(t, provider.RequiredPlatforms, c.Architectures)
}

func TestConfig_DefaultsAndValidation(t *testing.T) {
	t.Parallel()
	p := newTestProvider(t, validRaw())
	assert.Equal(t, DefaultImageRepo, p.cfg.ImageRepo, "today's default image repository")
	assert.Equal(t, "main", p.cfg.Ref)
	assert.Equal(t, defaultAPIBase, p.cfg.APIBaseURL)

	// Viper lower-cases keys: decoding is case-insensitive.
	p = newTestProvider(t, map[string]any{"OWNER": "o", "repo": "r", "workflowid": "w.yml", "imagerepo": "ghcr.io/o/ws", "CallbackURL": "https://x/cb"})
	assert.Equal(t, "ghcr.io/o/ws", p.cfg.ImageRepo)
	assert.Equal(t, "https://x/cb", p.cfg.CallbackURL)

	bad := []struct {
		name string
		edit func(map[string]any)
		want string
	}{
		{"unknown key", func(m map[string]any) { m["appId"] = "x" }, `unknown key "appId"`},
		{"non-string", func(m map[string]any) { m["owner"] = 3 }, "want a string"},
		{"repo with tag", func(m map[string]any) { m["imageRepo"] = "ghcr.io/o/ws:latest" }, "imageRepo"},
		{"repo without path", func(m map[string]any) { m["imageRepo"] = "ws" }, "imageRepo"},
		{"repo with scheme", func(m map[string]any) { m["imageRepo"] = "https://ghcr.io/o/ws" }, "imageRepo"},
		{"plain http API", func(m map[string]any) { m["apiBaseURL"] = "http://api.github.com" }, "https"},
	}
	for _, tc := range bad {
		raw := validRaw()
		tc.edit(raw)
		_, err := New(provider.Deps{Getenv: func(k string) string { return testEnv()[k] }}, raw)
		require.ErrorIs(t, err, provider.ErrConfig, tc.name)
		assert.Contains(t, err.Error(), tc.want, tc.name)
		assert.True(t, strings.HasPrefix(err.Error(), "github-runner: "), "provider-prefixed: %v", err)
	}

	_, err := New(provider.Deps{Getenv: func(string) string { return "" }}, validRaw())
	require.ErrorIs(t, err, provider.ErrConfig)
	assert.Contains(t, err.Error(), "GitHub App credentials are not set")
}

func TestTargetAndPullRefAreTodaysTag(t *testing.T) {
	t.Parallel()
	p := newTestProvider(t, map[string]any{"owner": "o", "repo": "r", "workflowId": "w", "imageRepo": "ghcr.io/acme/ws"})
	tg := p.ImageTarget(provider.BuildKey{Hash: "s-abc", BaseVersion: "0.20.1"})
	assert.Equal(t, provider.ImageTarget{Repository: "ghcr.io/acme/ws", Tag: "s-abc-0.20.1"}, tg)
	assert.Equal(t, "ghcr.io/acme/ws:s-abc-0.20.1", p.PullRef(tg, provider.ResolvedImage{Digest: "sha256:x"}),
		"today's image_ref is the tag, not digest-pinned")
}

func TestStatusUnsupported(t *testing.T) {
	t.Parallel()
	_, err := newTestProvider(t, validRaw()).Status(context.Background(), provider.BuildHandle{})
	require.ErrorIs(t, err, provider.ErrUnsupported)
}

func TestCancel_ParsesRunID(t *testing.T) {
	t.Parallel()
	var paths []string
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.URL.Path)
		w.WriteHeader(http.StatusAccepted)
	}))
	defer srv.Close()
	p := newTestProvider(t, validRaw())
	p.dispatcher.client, p.dispatcher.apiBase = srv.Client(), srv.URL
	p.dispatcher.cachedToken, p.dispatcher.cachedTokenExp = "tok", p.dispatcher.clock().Add(1e12)

	ctx := context.Background()
	for _, ref := range []provider.BuildRef{"", "0", "-1", "not-a-number"} {
		require.NoError(t, p.Cancel(ctx, provider.BuildHandle{Ref: ref}), "ref %q", ref)
	}
	assert.Empty(t, paths, "no run id → no backend call (today's runID<=0 no-op)")
	require.NoError(t, p.Cancel(ctx, provider.BuildHandle{Ref: "777"}))
	assert.Equal(t, []string{"/repos/lenaxia/llmsafespaces-images/actions/runs/777/cancel"}, paths)
}

func TestClassifyGitHub(t *testing.T) {
	t.Parallel()
	hdr := func(kv ...string) http.Header {
		h := http.Header{}
		for i := 0; i+1 < len(kv); i += 2 {
			h.Set(kv[i], kv[i+1])
		}
		return h
	}
	wrap := func(se *statusError) error { return fmt.Errorf("gh dispatch: %w", se) }
	cases := []struct {
		name string
		err  error
		want error
	}{
		{"401", wrap(&statusError{code: 401, header: hdr()}), provider.ErrUnauthorized},
		{"403 forbidden", wrap(&statusError{code: 403, body: `{"message":"Resource not accessible by integration"}`, header: hdr()}), provider.ErrUnauthorized},
		{"403 primary limit", wrap(&statusError{code: 403, header: hdr("X-RateLimit-Remaining", "0")}), provider.ErrQuotaExceeded},
		{"429 primary limit", wrap(&statusError{code: 429, header: hdr("X-RateLimit-Remaining", "0")}), provider.ErrQuotaExceeded},
		{"403 secondary limit", wrap(&statusError{code: 403, header: hdr("Retry-After", "60")}), provider.ErrTransient},
		{"403 secondary limit message", wrap(&statusError{code: 403, body: "You have exceeded a secondary rate limit", header: hdr()}), provider.ErrTransient},
		{"429", wrap(&statusError{code: 429, header: hdr()}), provider.ErrTransient},
		{"404 not installed", fmt.Errorf("gh dispatch: get token: get installation id: %w", &statusError{code: 404, header: hdr()}), provider.ErrUnauthorized},
		{"422", wrap(&statusError{code: 422, header: hdr()}), provider.ErrInvalidRequest},
		{"502", wrap(&statusError{code: 502, header: hdr()}), provider.ErrTransient},
		{"network", errors.New("gh dispatch: call: dial tcp: connection refused"), provider.ErrTransient},
		{"bad key", errors.New("gh dispatch: get token: mint app jwt: parse private key: invalid key"), provider.ErrUnauthorized},
	}
	for _, tc := range cases {
		assert.Equal(t, tc.want, classifyGitHub(tc.err), tc.name)
	}
}

// The status error keeps today's text, so the operator log line is
// unchanged ("gh dispatch: unexpected status 403: …").
func TestDispatchError_KeepsTodaysText(t *testing.T) {
	t.Parallel()
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"message":"Resource not accessible by integration"}`))
	}))
	defer srv.Close()
	p := newTestProvider(t, validRaw())
	p.dispatcher.client, p.dispatcher.apiBase = srv.Client(), srv.URL
	p.dispatcher.cachedToken, p.dispatcher.cachedTokenExp = "tok", p.dispatcher.clock().Add(1e12)
	_, err := p.Dispatch(context.Background(), goldenRequest)
	require.ErrorIs(t, err, provider.ErrUnauthorized)
	var pe *provider.Error
	require.ErrorAs(t, err, &pe)
	assert.Equal(t, `gh dispatch: unexpected status 403: {"message":"Resource not accessible by integration"}`, pe.Err.Error())
}

func callbackReq(t *testing.T, token, body string) *http.Request {
	t.Helper()
	r := httptest.NewRequest(http.MethodPost, "/internal/image-factory/builds/b-1/callback", strings.NewReader(body))
	if token != "" {
		r.Header.Set("Authorization", "Bearer "+token)
	}
	return r
}

func TestVerifyCallback_TodaysWireFormat(t *testing.T) {
	t.Parallel()
	p := newTestProvider(t, validRaw())
	h := provider.BuildHandle{BuildID: "b-1", Secret: "tok"}
	ctx := context.Background()

	obs, err := p.VerifyCallback(ctx, h, callbackReq(t, "tok", `{"status":"succeeded","digest":"sha256:abc"}`))
	require.NoError(t, err)
	assert.Equal(t, provider.Observation{Phase: provider.PhaseSucceeded, Digest: "sha256:abc"}, obs)

	obs, err = p.VerifyCallback(ctx, h, callbackReq(t, "tok", `{"status":"failed","failureReason":"E: no ffmpeg"}`))
	require.NoError(t, err)
	assert.Equal(t, provider.Observation{Phase: provider.PhaseFailed, Class: provider.ClassBuild, LogTail: "E: no ffmpeg"}, obs,
		"today's workflow sends no class: every failure is the selection's")

	obs, err = p.VerifyCallback(ctx, h, callbackReq(t, "tok", `{"status":"failed","failureReason":"runner lost","failureClass":"infra"}`))
	require.NoError(t, err)
	assert.Equal(t, provider.ClassInfra, obs.Class)

	long := strings.Repeat("x", provider.MaxLogTail) + "LAST LINE"
	obs, err = p.VerifyCallback(ctx, h, callbackReq(t, "tok", `{"status":"failed","failureReason":"`+long+`"}`))
	require.NoError(t, err)
	assert.Len(t, obs.LogTail, provider.MaxLogTail)
	assert.True(t, strings.HasSuffix(obs.LogTail, "LAST LINE"), "the tail is kept")

	rejected := []struct{ token, body, msg string }{
		{"", `{"status":"succeeded"}`, "missing callback token"},
		{"nope", `{"status":"succeeded"}`, "invalid callback token"},
	}
	for _, tc := range rejected {
		_, err := p.VerifyCallback(ctx, h, callbackReq(t, tc.token, tc.body))
		require.ErrorIs(t, err, provider.ErrCallbackRejected)
		assert.Contains(t, err.Error(), tc.msg)
	}
	_, err = p.VerifyCallback(ctx, provider.BuildHandle{BuildID: "b-1"}, callbackReq(t, "", `{"status":"succeeded"}`))
	require.ErrorIs(t, err, provider.ErrCallbackRejected, "a build without a token accepts nothing")

	invalid := []struct{ body, msg string }{
		{`{nope`, "invalid callback body"},
		{`{"bad":"shape"}`, "invalid callback body"},
		{`{"status":"wat"}`, "status must be 'succeeded' or 'failed'"},
		{`{"status":"failed","failureClass":"timeout"}`, "failureClass must be 'build' or 'infra'"},
	}
	for _, tc := range invalid {
		_, err := p.VerifyCallback(ctx, h, callbackReq(t, "tok", tc.body))
		require.ErrorIs(t, err, provider.ErrInvalidRequest, tc.body)
		assert.Contains(t, err.Error(), tc.msg)
	}
}

func TestProbe_MintsInstallationToken(t *testing.T) {
	t.Parallel()
	calls := 0
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		switch r.URL.Path {
		case "/repos/lenaxia/llmsafespaces-images/installation":
			_, _ = w.Write([]byte(`{"id":5}`))
		case "/app/installations/5/access_tokens":
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"token":"ghs_x"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	raw := validRaw()
	raw["apiBaseURL"] = srv.URL
	p, err := New(provider.Deps{HTTPClient: srv.Client(), Getenv: func(k string) string { return testEnv()[k] }}, raw)
	require.NoError(t, err)
	require.NoError(t, p.Probe(context.Background()))
	assert.Equal(t, 2, calls)

	raw["owner"] = "not-installed"
	p, err = New(provider.Deps{HTTPClient: srv.Client(), Getenv: func(k string) string { return testEnv()[k] }}, raw)
	require.NoError(t, err)
	require.ErrorIs(t, p.Probe(context.Background()), provider.ErrUnauthorized, "App not installed on the repo")
}
