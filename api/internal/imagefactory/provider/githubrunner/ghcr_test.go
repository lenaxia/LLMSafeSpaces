// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package githubrunner

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/api/internal/imagefactory/provider"
)

const (
	testIndexDigest = "sha256:1111111111111111111111111111111111111111111111111111111111111111"
	testAmdDigest   = "sha256:aaaa000000000000000000000000000000000000000000000000000000000000"
	testArmDigest   = "sha256:bbbb000000000000000000000000000000000000000000000000000000000000"
	testAttDigest   = "sha256:cccc000000000000000000000000000000000000000000000000000000000000"
)

const testIndexJSON = `{"schemaVersion":2,"mediaType":"application/vnd.oci.image.index.v1+json","manifests":[
 {"mediaType":"application/vnd.oci.image.manifest.v1+json","digest":"` + testAmdDigest + `","size":1,"platform":{"os":"linux","architecture":"amd64"}},
 {"mediaType":"application/vnd.oci.image.manifest.v1+json","digest":"` + testArmDigest + `","size":1,"platform":{"os":"linux","architecture":"arm64","variant":"v8"}},
 {"mediaType":"application/vnd.oci.image.manifest.v1+json","digest":"` + testAttDigest + `","size":1,"platform":{"os":"unknown","architecture":"unknown"},
  "annotations":{"vnd.docker.reference.type":"attestation-manifest","vnd.docker.reference.digest":"` + testAmdDigest + `"}}]}`

// registryServer serves /token and /v2/acme/ws/manifests/* with the given
// per-path statuses (default 200 for the tag, the index body, and every
// child).
func registryServer(t *testing.T, override map[string]int, gotAccept *string) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if code, ok := override[r.URL.Path]; ok {
			w.WriteHeader(code)
			return
		}
		switch {
		case r.URL.Path == "/token":
			if r.URL.Query().Get("scope") != "repository:acme/ws:pull" {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			_, _ = w.Write([]byte(`{"token":"tok123"}`))
		case r.URL.Path == "/v2/acme/ws/manifests/s-abc-1.0":
			if r.Method != http.MethodGet || r.Header.Get("Authorization") != "Bearer tok123" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			if gotAccept != nil {
				*gotAccept = r.Header.Get("Accept")
			}
			w.Header().Set("Docker-Content-Digest", testIndexDigest)
			w.Header().Set("Content-Type", provider.MediaTypeOCIIndex)
			_, _ = w.Write([]byte(testIndexJSON))
		case strings.HasPrefix(r.URL.Path, "/v2/acme/ws/manifests/sha256:") && r.Method == http.MethodHead:
			w.WriteHeader(http.StatusOK)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
}

func TestGHCR_ResolvesIndexPlatforms(t *testing.T) {
	t.Parallel()
	var accept string
	srv := registryServer(t, nil, &accept)
	defer srv.Close()
	res := &ghcrResolver{Base: srv.URL}
	img, err := res.resolve(context.Background(), "acme/ws", "s-abc-1.0")
	require.NoError(t, err)
	assert.Equal(t, testIndexDigest, img.Digest)
	assert.Equal(t, provider.MediaTypeOCIIndex, img.MediaType)
	assert.Equal(t, map[string]string{"linux/amd64": testAmdDigest, "linux/arm64/v8": testArmDigest}, img.Platforms,
		"attestation entries are excluded; a variant is kept in the key")
	require.NoError(t, provider.VerifyMultiArch(img))
	assert.Equal(t, manifestAccept, accept, "today's Accept list, index first")
}

func TestGHCR_HostDerivedFromImageRef(t *testing.T) {
	t.Parallel()
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/token" && r.URL.Query().Get("scope") == "repository:acme/base:pull" {
			_, _ = w.Write([]byte(`{"token":"tok123"}`))
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()
	host := strings.TrimPrefix(srv.URL, "https://")
	res := &ghcrResolver{Client: srv.Client()}
	_, err := res.resolve(context.Background(), host+"/acme/base", "0.23.0")
	require.ErrorIs(t, err, errAbsent, "the token scope names the bare repo; the tag then 404s")
}

func TestGHCR_ErrorClassification(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name     string
		override map[string]int
		absent   bool
	}{
		{"tag 404 is absent", map[string]int{"/v2/acme/ws/manifests/s-abc-1.0": http.StatusNotFound}, true},
		{"token 401 is unavailable", map[string]int{"/token": http.StatusUnauthorized}, false},
		{"token 500 is unavailable", map[string]int{"/token": http.StatusInternalServerError}, false},
		{"tag 401 is unavailable", map[string]int{"/v2/acme/ws/manifests/s-abc-1.0": http.StatusUnauthorized}, false},
		{"tag 503 is unavailable", map[string]int{"/v2/acme/ws/manifests/s-abc-1.0": http.StatusServiceUnavailable}, false},
		{"child 502 is unavailable", map[string]int{"/v2/acme/ws/manifests/" + testArmDigest: http.StatusBadGateway}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			srv := registryServer(t, tc.override, nil)
			defer srv.Close()
			_, err := (&ghcrResolver{Base: srv.URL}).resolve(context.Background(), "acme/ws", "s-abc-1.0")
			require.Error(t, err)
			assert.Equal(t, tc.absent, errors.Is(err, errAbsent), "err = %v", err)
		})
	}
}

func TestGHCR_MissingChildIsRecordedEmpty(t *testing.T) {
	t.Parallel()
	srv := registryServer(t, map[string]int{"/v2/acme/ws/manifests/" + testArmDigest: http.StatusNotFound}, nil)
	defer srv.Close()
	img, err := (&ghcrResolver{Base: srv.URL}).resolve(context.Background(), "acme/ws", "s-abc-1.0")
	require.NoError(t, err)
	assert.Equal(t, "", img.Platforms["linux/arm64/v8"])
	require.ErrorIs(t, provider.VerifyMultiArch(img), provider.ErrIncompleteImage)
}

func TestGHCR_EmptyTokenAndMissingDigest(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{}`))
	}))
	defer srv.Close()
	_, err := (&ghcrResolver{Base: srv.URL}).resolve(context.Background(), "acme/ws", "t")
	require.ErrorContains(t, err, "empty token")

	srv2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/token" {
			_, _ = w.Write([]byte(`{"token":"tok123"}`))
			return
		}
		_, _ = w.Write([]byte(testIndexJSON))
	}))
	defer srv2.Close()
	_, err = (&ghcrResolver{Base: srv2.URL}).resolve(context.Background(), "acme/ws", "t")
	require.ErrorContains(t, err, "no docker-content-digest")
	require.False(t, errors.Is(err, errAbsent))
}

func TestGHCR_PlainManifestHasNoPlatforms(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/token" {
			_, _ = w.Write([]byte(`{"token":"tok123"}`))
			return
		}
		w.Header().Set("Docker-Content-Digest", testAmdDigest)
		_, _ = w.Write([]byte(`{"schemaVersion":2,"mediaType":"application/vnd.oci.image.manifest.v1+json","config":{},"layers":[]}`))
	}))
	defer srv.Close()
	img, err := (&ghcrResolver{Base: srv.URL}).resolve(context.Background(), "acme/ws", "t")
	require.NoError(t, err)
	assert.Empty(t, img.Platforms)
	require.ErrorIs(t, provider.VerifyMultiArch(img), provider.ErrIncompleteImage)
}
