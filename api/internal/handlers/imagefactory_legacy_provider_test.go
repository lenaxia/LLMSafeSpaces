// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package handlers

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/api/internal/imagefactory"
	"github.com/lenaxia/llmsafespaces/api/internal/imagefactory/provider"
)

// The transitional adapter (story S2) keeps today's wire behavior while
// buildsvc drives it. These pin the parts the handler-level tests do not
// reach directly.

func TestLegacyGHProvider_Capabilities(t *testing.T) {
	t.Parallel()
	p := &legacyGHProvider{}
	c := p.Capabilities()
	assert.Equal(t, "github-runner", p.Name())
	assert.Equal(t, provider.CompletionPush, c.Completion, "push only — the reconciler is inert for it")
	assert.Zero(t, c.MaxBuildDuration, "no core deadline before S3b")
	assert.Equal(t, provider.IdempotencyOutcomeOnly, c.Idempotency)
	assert.Zero(t, c.DispatchRetries, "workflow_dispatch has no idempotency key: never retried")
}

func TestLegacyGHProvider_DispatchMapsTodaysRequest(t *testing.T) {
	t.Parallel()
	d := &fakeDispatcher{ghRunID: 4242}
	p := &legacyGHProvider{dispatcher: d, imageRepo: "ghcr.io/acme/ws"}
	res, err := p.Dispatch(context.Background(), provider.DispatchRequest{
		BuildID: "b-1", Key: provider.BuildKey{Hash: "s-abc", BaseVersion: "0.20.1"}, BaseName: "bookworm",
		Architectures: []string{"linux/amd64"}, Dockerfile: "FROM x\n",
		Callback: &provider.CallbackSpec{URL: "/internal/image-factory", Token: "tok"},
	})
	require.NoError(t, err)
	assert.Equal(t, provider.BuildRef("4242"), res.Ref)
	assert.Equal(t, dispatchRequest{
		BuildID: "b-1", CallbackURL: "/internal/image-factory", CallbackToken: "tok", Hash: "s-abc",
		BaseName: "bookworm", BaseVersion: "0.20.1", Architectures: []string{"linux/amd64"}, Dockerfile: "FROM x\n",
	}, d.lastReq)
}

func TestLegacyGHProvider_DispatchErrorKeepsCause(t *testing.T) {
	t.Parallel()
	cause := errors.New("gh dispatch: unexpected status 403: forbidden")
	p := &legacyGHProvider{dispatcher: &fakeDispatcher{err: cause}}
	_, err := p.Dispatch(context.Background(), provider.DispatchRequest{BuildID: "b-1"})
	assert.ErrorIs(t, err, cause)
	_, err = (&legacyGHProvider{}).Dispatch(context.Background(), provider.DispatchRequest{BuildID: "b-1"})
	assert.ErrorIs(t, err, provider.ErrUnsupported, "no dispatcher wired")
}

func TestLegacyGHProvider_TargetAndPullRefAreTodaysTag(t *testing.T) {
	t.Parallel()
	p := &legacyGHProvider{imageRepo: "ghcr.io/acme/ws"}
	tg := p.ImageTarget(provider.BuildKey{Hash: "s-abc", BaseVersion: "0.20.1"})
	assert.Equal(t, "ghcr.io/acme/ws:s-abc-0.20.1", p.PullRef(tg, provider.ResolvedImage{Digest: "sha256:x"}),
		"today's image_ref is the tag, not digest-pinned")
}

func TestLegacyGHProvider_CancelParsesRunID(t *testing.T) {
	t.Parallel()
	d := &fakeDispatcher{}
	p := &legacyGHProvider{dispatcher: d}
	require.NoError(t, p.Cancel(context.Background(), provider.BuildHandle{Ref: "777"}))
	require.NoError(t, p.Cancel(context.Background(), provider.BuildHandle{Ref: ""}))
	require.NoError(t, p.Cancel(context.Background(), provider.BuildHandle{Ref: "not-a-number"}))
	assert.Equal(t, []int64{777}, d.cancelCalls, "only a parseable run id reaches the dispatcher")
	require.NoError(t, (&legacyGHProvider{}).Cancel(context.Background(), provider.BuildHandle{Ref: "1"}))
}

func TestLegacyGHProvider_StatusAndResolveUnsupported(t *testing.T) {
	t.Parallel()
	p := &legacyGHProvider{}
	_, err := p.Status(context.Background(), provider.BuildHandle{})
	assert.ErrorIs(t, err, provider.ErrUnsupported)
	_, err = p.ResolveImage(context.Background(), provider.ImageTarget{})
	assert.ErrorIs(t, err, provider.ErrUnsupported)
}

// The callback's 403/400 bodies are today's messages.
func TestIF_Callback_ErrorMessagesUnchanged(t *testing.T) {
	t.Parallel()
	bs := &fakeBuildStore{builds: map[string]imagefactory.Build{
		"b-1": {ID: "b-1", Status: imagefactory.BuildDispatched, CallbackToken: "tok"},
	}}
	r := newCallbackRouter(t, bs)
	cases := []struct {
		token string
		body  any
		code  int
		msg   string
	}{
		{"", callbackRequest{Status: "succeeded"}, http.StatusForbidden, "missing callback token"},
		{"nope", callbackRequest{Status: "succeeded"}, http.StatusForbidden, "invalid callback token"},
		{"tok", map[string]string{"bad": "shape"}, http.StatusBadRequest, "invalid callback body"},
		{"tok", callbackRequest{Status: "wat"}, http.StatusBadRequest, "status must be 'succeeded' or 'failed'"},
	}
	for _, tc := range cases {
		w := postCallback(t, r, "b-1", tc.token, tc.body)
		require.Equal(t, tc.code, w.Code)
		var got map[string]string
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &got))
		assert.Equal(t, tc.msg, got["error"])
	}
	// Non-JSON body.
	req := httptest.NewRequest("POST", "/internal/image-factory/builds/b-1/callback", bytes.NewReader([]byte("{nope")))
	req.Header.Set("Authorization", "Bearer tok")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	assert.Equal(t, http.StatusBadRequest, w.Code)
	assert.Equal(t, imagefactory.BuildDispatched, bs.builds["b-1"].Status)
}

// A callback that loses the race to another observation (the guarded
// store returns ErrBuildNotOpen) is a 204 no-op, never a 500.
func TestIF_Callback_LostRaceIs204(t *testing.T) {
	t.Parallel()
	bs := &fakeBuildStore{
		builds: map[string]imagefactory.Build{
			"b-1": {ID: "b-1", ConfigID: "c-1", Hash: "s-abc", BaseName: "bookworm", BaseVersion: "0.20.1",
				Status: imagefactory.BuildDispatched, CallbackToken: "tok"},
		},
		succeedErr: imagefactory.ErrBuildNotOpen,
	}
	r := newCallbackRouter(t, bs)
	w := postCallback(t, r, "b-1", "tok", callbackRequest{Status: "succeeded", Digest: "sha256:x"})
	assert.Equal(t, http.StatusNoContent, w.Code)
}
