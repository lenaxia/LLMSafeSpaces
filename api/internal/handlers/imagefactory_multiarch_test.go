// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package handlers

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/api/internal/imagefactory"
	"github.com/lenaxia/llmsafespaces/api/internal/imagefactory/buildsvc"
	"github.com/lenaxia/llmsafespaces/api/internal/imagefactory/provider"
)

// Story S3b: the multi-arch contract (image-factory design §3.11, owner
// ruling 2026-12-27) at the HTTP surface.

// PUT platform-config with a list that is not a superset of
// RequiredPlatforms is refused with 422, and nothing is stored.
func TestAdmin_PlatformConfig_RejectsListWithoutBothPlatforms(t *testing.T) {
	t.Parallel()
	for _, archs := range [][]string{
		{"linux/amd64"},
		{"linux/arm64"},
		{"linux/amd64", "linux/riscv64"},
		{},
	} {
		store := &fakeAdminStore{platformCfg: imagefactory.PlatformConfig{Architectures: []string{"linux/amd64", "linux/arm64"}}}
		r := newAdminRouter(t, store)
		w := adminJSON(t, r, "PUT", "/api/v1/admin/image-factory/platform-config", setPlatformConfigRequest{Architectures: archs})
		require.Equal(t, http.StatusUnprocessableEntity, w.Code, "archs %v: body %s", archs, w.Body.String())
		var body struct {
			Error    string   `json:"error"`
			Required []string `json:"required"`
		}
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
		assert.Equal(t, []string{"linux/amd64", "linux/arm64"}, body.Required)
		assert.Contains(t, body.Error, "missing")
		assert.Equal(t, []string{"linux/amd64", "linux/arm64"}, store.platformCfg.Architectures, "a refused config must not be stored")
	}
}

// A superset (both required platforms plus more, any order) is accepted.
func TestAdmin_PlatformConfig_AcceptsSuperset(t *testing.T) {
	t.Parallel()
	store := &fakeAdminStore{}
	r := newAdminRouter(t, store)
	w := adminJSON(t, r, "PUT", "/api/v1/admin/image-factory/platform-config", setPlatformConfigRequest{
		Architectures: []string{"linux/arm64", "linux/riscv64", "linux/amd64"},
	})
	require.Equal(t, http.StatusOK, w.Code)
	assert.Equal(t, []string{"linux/arm64", "linux/riscv64", "linux/amd64"}, store.platformCfg.Architectures)
}

// The dispatch always asks for linux/amd64 + linux/arm64, even when the
// stored platform config says amd64 only (s4Store's), and the build row
// records the same list. The stored config is not even read.
func TestIF_CreateConfig_DispatchesRequiredPlatformsWhateverStoredConfigSays(t *testing.T) {
	t.Parallel()
	store := s4Store()
	require.Equal(t, []string{"linux/amd64"}, store.platformCfg.Architectures, "precondition: stored config is amd64-only")
	disp := &fakeDispatcher{ghRunID: 999}
	r := newIFRouterWithDispatcher(t, store, &fakeOrgResolver{}, disp)

	w := postConfigs(t, r, s4Body("both-arches", "ffmpeg"))
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	assert.Equal(t, []string{"linux/amd64", "linux/arm64"}, disp.lastReq.Architectures)
	assert.Equal(t, []string{"linux/amd64", "linux/arm64"}, store.lastCreatedBuild.Architectures)
	require.NotNil(t, store.lastCreatedBuild.DeadlineAt, "github-runner's 45m deadline is recorded")
}

// verifyRouter is a callback router whose provider double's registry is
// returned for scripting.
func verifyRouter(t *testing.T, bs buildStore) (*gin.Engine, *legacyGHProvider) {
	t.Helper()
	p := newTestGHProvider(nil, "ghcr.io/acme/ws")
	h := &ImageFactoryHandler{buildStore: bs, provider: p}
	r := gin.New()
	r.POST("/internal/image-factory/builds/:id/callback", h.Callback)
	return r, p
}

func dispatchedBuild() imagefactory.Build {
	return imagefactory.Build{ID: "b-1", ConfigID: "c-1", Hash: "s-abc", BaseName: "bookworm", BaseVersion: "0.20.1",
		Status: imagefactory.BuildDispatched, CallbackToken: "tok-secret"}
}

// S3b criterion 1: a github-runner "succeeded" callback for a tag whose
// ghcr index lacks arm64 leaves the build failed/infra, image_ref NULL,
// and no known_failure row; the LLM explainer is never called.
func TestIF_Callback_SucceededButIndexLacksArm64FailsInfra(t *testing.T) {
	t.Parallel()
	bs := &fakeBuildStore{builds: map[string]imagefactory.Build{"b-1": dispatchedBuild()}}
	r, p := verifyRouter(t, bs)
	p.registry.put("ghcr.io/acme/ws:s-abc-0.20.1", amd64OnlyIndex("sha256:amd64only"))

	w := postCallback(t, r, "b-1", "tok-secret", callbackRequest{Status: "succeeded", Digest: "sha256:amd64only"})
	require.Equal(t, http.StatusNoContent, w.Code, w.Body.String())

	b := bs.builds["b-1"]
	assert.Equal(t, imagefactory.BuildFailed, b.Status)
	assert.Equal(t, "infra", b.FailureClass)
	assert.Empty(t, b.ImageRef, "image_ref stays NULL: no workspace can launch it")
	assert.Empty(t, b.Digest)
	assert.Zero(t, bs.knownFailures, "a provider fault must not become a known failure")
	assert.Contains(t, b.FailureReason, "missing linux/arm64")
	assert.Equal(t, buildsvc.ExplanationIncompleteImage, b.Explanation)
	assert.Equal(t, 1, p.registry.readCount(), "the success was verified against the registry")
}

// The explainer is wired in production; it must not be reached by an
// infra failure (design §3.11 "Why infra and not build").
type countingExplainer struct{ calls int }

func (e *countingExplainer) Explain(context.Context, string, imagefactory.ResolvedValues) (string, string, error) {
	e.calls++
	return "llm", "ffmpeg", nil
}

func TestIF_Callback_IncompleteIndexNeverReachesExplainer(t *testing.T) {
	t.Parallel()
	bs := &fakeBuildStore{builds: map[string]imagefactory.Build{"b-1": dispatchedBuild()}}
	p := newTestGHProvider(nil, "ghcr.io/acme/ws")
	expl := &countingExplainer{}
	h := &ImageFactoryHandler{buildStore: bs, provider: p, explainer: expl}
	r := gin.New()
	r.POST("/internal/image-factory/builds/:id/callback", h.Callback)
	p.registry.put("ghcr.io/acme/ws:s-abc-0.20.1", provider.ResolvedImage{
		Digest: "sha256:single", MediaType: "application/vnd.oci.image.manifest.v1+json", Platforms: map[string]string{},
	})
	w := postCallback(t, r, "b-1", "tok-secret", callbackRequest{Status: "succeeded", Digest: "sha256:single"})
	require.Equal(t, http.StatusNoContent, w.Code)
	assert.Equal(t, "infra", bs.builds["b-1"].FailureClass)
	assert.True(t, strings.Contains(bs.builds["b-1"].FailureReason, "not an image index"), bs.builds["b-1"].FailureReason)
	assert.Zero(t, expl.calls)
}

// A complete index publishes, with the registry's digest.
func TestIF_Callback_SucceededWithCompleteIndexIsReady(t *testing.T) {
	t.Parallel()
	bs := &fakeBuildStore{builds: map[string]imagefactory.Build{"b-1": dispatchedBuild()}}
	r, p := verifyRouter(t, bs)
	p.registry.put("ghcr.io/acme/ws:s-abc-0.20.1", fullIndex("sha256:index"))
	w := postCallback(t, r, "b-1", "tok-secret", callbackRequest{Status: "succeeded", Digest: "sha256:index"})
	require.Equal(t, http.StatusNoContent, w.Code)
	b := bs.builds["b-1"]
	assert.Equal(t, imagefactory.BuildSucceeded, b.Status)
	assert.Equal(t, "ghcr.io/acme/ws:s-abc-0.20.1", b.ImageRef)
	assert.Equal(t, "sha256:index", b.Digest)
}

// S3b criterion 3 at the callback: a registry outage during verify is not
// an error to the runner (204) and leaves the row dispatched with
// verify_pending_since set and nothing published.
func TestIF_Callback_RegistryOutageLeavesVerifyPending(t *testing.T) {
	t.Parallel()
	bs := &fakeBuildStore{builds: map[string]imagefactory.Build{"b-1": dispatchedBuild()}}
	r, p := verifyRouter(t, bs)
	p.registry.setDown(true)
	w := postCallback(t, r, "b-1", "tok-secret", callbackRequest{Status: "succeeded", Digest: "sha256:x"})
	require.Equal(t, http.StatusNoContent, w.Code)
	b := bs.builds["b-1"]
	assert.Equal(t, imagefactory.BuildDispatched, b.Status)
	require.NotNil(t, b.VerifyPendingSince)
	require.NotNil(t, b.NextPollAt, "the reconciler's retry is scheduled")
	assert.Empty(t, b.ImageRef)
	assert.Zero(t, bs.knownFailures)
}
