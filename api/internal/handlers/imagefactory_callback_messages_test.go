// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package handlers

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/api/internal/imagefactory"
)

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

// With no provider (builds disabled) the callback route stays registered
// but answers 503, never dereferencing a nil build core, and the build row
// is left untouched (image-factory S3).
func TestIF_Callback_NoProviderIs503(t *testing.T) {
	t.Parallel()
	bs := &fakeBuildStore{builds: map[string]imagefactory.Build{
		"b-1": {ID: "b-1", ConfigID: "c-1", Hash: "s-abc", BaseName: "bookworm", BaseVersion: "0.20.1",
			Status: imagefactory.BuildDispatched, CallbackToken: "tok"},
	}}
	h := &ImageFactoryHandler{buildStore: bs} // nil provider
	require.Nil(t, h.BuildService())
	r := gin.New()
	r.POST("/internal/image-factory/builds/:id/callback", h.Callback)

	w := postCallback(t, r, "b-1", "tok", callbackRequest{Status: "succeeded", Digest: "sha256:x"})
	require.Equal(t, http.StatusServiceUnavailable, w.Code)
	var got map[string]string
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &got))
	assert.Equal(t, "image builds are not configured", got["error"])
	assert.Equal(t, imagefactory.BuildDispatched, bs.builds["b-1"].Status, "no transition")
	assert.Empty(t, bs.builds["b-1"].ImageRef)
}
