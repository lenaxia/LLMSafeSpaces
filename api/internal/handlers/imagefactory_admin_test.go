// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package handlers

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/api/internal/imagefactory"
	"github.com/lenaxia/llmsafespaces/api/internal/middleware"
	"github.com/lenaxia/llmsafespaces/api/internal/services/database"
)

type fakeAdminStore struct {
	platformCfg imagefactory.PlatformConfig
	bases       []imagefactory.Base
	extensions  []imagefactory.Extension
	failures    []imagefactory.KnownFailure
	err         error
}

func (f *fakeAdminStore) GetPlatformConfig(ctx context.Context) (imagefactory.PlatformConfig, error) {
	return f.platformCfg, f.err
}
func (f *fakeAdminStore) SetPlatformConfig(ctx context.Context, pc imagefactory.PlatformConfig) error {
	f.platformCfg = pc
	return f.err
}
func (f *fakeAdminStore) ListBases(ctx context.Context) ([]imagefactory.Base, error) {
	return f.bases, f.err
}
func (f *fakeAdminStore) UpsertBase(ctx context.Context, b imagefactory.Base) error {
	f.bases = append(f.bases, b)
	return f.err
}
func (f *fakeAdminStore) DeleteBase(ctx context.Context, name, version string) error {
	if f.err != nil {
		return f.err
	}
	for i, b := range f.bases {
		if b.Name == name && b.Version == version {
			f.bases = append(f.bases[:i], f.bases[i+1:]...)
			return nil
		}
	}
	return database.ErrNotFound
}
func (f *fakeAdminStore) ListExtensions(ctx context.Context, includeRetired bool) ([]imagefactory.Extension, error) {
	return f.extensions, f.err
}
func (f *fakeAdminStore) PublishExtension(ctx context.Context, e imagefactory.Extension) error {
	f.extensions = append(f.extensions, e)
	return f.err
}
func (f *fakeAdminStore) RetireExtension(ctx context.Context, id string) error {
	if f.err != nil {
		return f.err
	}
	for i, e := range f.extensions {
		if e.ID == id {
			f.extensions[i].Retired = true
			return nil
		}
	}
	return database.ErrNotFound
}
func (f *fakeAdminStore) ListKnownFailures(ctx context.Context) ([]imagefactory.KnownFailure, error) {
	return f.failures, f.err
}
func (f *fakeAdminStore) SetKnownFailureRetriable(ctx context.Context, hash, baseName string, retriable bool) error {
	if f.err != nil {
		return f.err
	}
	for i, kf := range f.failures {
		if kf.SelectionHash == hash && kf.BaseName == baseName {
			f.failures[i].Retriable = retriable
			return nil
		}
	}
	return database.ErrNotFound
}
func (f *fakeAdminStore) DeleteKnownFailure(ctx context.Context, hash, baseName string) error {
	if f.err != nil {
		return f.err
	}
	for i, kf := range f.failures {
		if kf.SelectionHash == hash && kf.BaseName == baseName {
			f.failures = append(f.failures[:i], f.failures[i+1:]...)
			return nil
		}
	}
	return database.ErrNotFound
}

func newAdminRouter(t *testing.T, store imageFactoryAdminStore) *gin.Engine {
	t.Helper()
	r := gin.New()
	h := NewImageFactoryAdminHandler(store)
	g := r.Group("/api/v1/admin/image-factory")
	g.GET("/platform-config", h.GetPlatformConfig)
	g.PUT("/platform-config", h.SetPlatformConfig)
	g.GET("/bases", h.ListBases)
	g.POST("/bases", h.UpsertBase)
	g.DELETE("/bases/:name/:version", h.DeleteBase)
	g.GET("/extensions", h.ListExtensions)
	g.POST("/extensions", h.PublishExtension)
	g.DELETE("/extensions/:id", h.RetireExtension)
	g.GET("/known-failures", h.ListKnownFailures)
	g.PUT("/known-failures/:hash/:baseName", h.SetKnownFailureRetriable)
	g.DELETE("/known-failures/:hash/:baseName", h.DeleteKnownFailure)
	return r
}

func adminJSON(t *testing.T, r http.Handler, method, path string, body interface{}) *httptest.ResponseRecorder {
	t.Helper()
	var buf bytes.Buffer
	if body != nil {
		b, _ := json.Marshal(body)
		buf.Write(b)
	}
	req := httptest.NewRequest(method, path, &buf)
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
}

func TestAdmin_PlatformConfig_Get(t *testing.T) {
	t.Parallel()
	store := &fakeAdminStore{platformCfg: imagefactory.PlatformConfig{Architectures: []string{"linux/amd64"}}}
	r := newAdminRouter(t, store)
	w := adminJSON(t, r, "GET", "/api/v1/admin/image-factory/platform-config", nil)
	require.Equal(t, http.StatusOK, w.Code)
	var pc imagefactory.PlatformConfig
	json.Unmarshal(w.Body.Bytes(), &pc)
	assert.Equal(t, []string{"linux/amd64"}, pc.Architectures)
}

func TestAdmin_PlatformConfig_Set(t *testing.T) {
	t.Parallel()
	store := &fakeAdminStore{}
	r := newAdminRouter(t, store)
	w := adminJSON(t, r, "PUT", "/api/v1/admin/image-factory/platform-config", setPlatformConfigRequest{
		Architectures: []string{"linux/amd64", "linux/arm64"},
	})
	require.Equal(t, http.StatusOK, w.Code)
	assert.Equal(t, []string{"linux/amd64", "linux/arm64"}, store.platformCfg.Architectures)
}

func TestAdmin_Bases_CRUD(t *testing.T) {
	t.Parallel()
	store := &fakeAdminStore{}
	r := newAdminRouter(t, store)

	// Create
	w := adminJSON(t, r, "POST", "/api/v1/admin/image-factory/bases", upsertBaseRequest{
		Name: "bookworm", Version: "0.20.1", Image: "img", Tag: "0.20.1",
	})
	require.Equal(t, http.StatusCreated, w.Code)
	require.Len(t, store.bases, 1)

	// List
	w = adminJSON(t, r, "GET", "/api/v1/admin/image-factory/bases", nil)
	require.Equal(t, http.StatusOK, w.Code)

	// Delete
	w = adminJSON(t, r, "DELETE", "/api/v1/admin/image-factory/bases/bookworm/0.20.1", nil)
	require.Equal(t, http.StatusOK, w.Code)
	assert.Empty(t, store.bases)

	// Delete again → 404
	w = adminJSON(t, r, "DELETE", "/api/v1/admin/image-factory/bases/bookworm/0.20.1", nil)
	assert.Equal(t, http.StatusNotFound, w.Code)
}

func TestAdmin_Extensions_PublishRetire(t *testing.T) {
	t.Parallel()
	store := &fakeAdminStore{}
	r := newAdminRouter(t, store)

	// Publish
	w := adminJSON(t, r, "POST", "/api/v1/admin/image-factory/extensions", publishExtensionRequest{
		ID: "ffmpeg", Type: imagefactory.ExtensionTypeApt, Value: "ffmpeg",
		SupportedBases: []string{"bookworm"},
	})
	require.Equal(t, http.StatusCreated, w.Code)

	// List (include retired)
	w = adminJSON(t, r, "GET", "/api/v1/admin/image-factory/extensions", nil)
	require.Equal(t, http.StatusOK, w.Code)

	// Retire
	w = adminJSON(t, r, "DELETE", "/api/v1/admin/image-factory/extensions/ffmpeg", nil)
	require.Equal(t, http.StatusOK, w.Code)
	assert.True(t, store.extensions[0].Retired)

	// Retire again → 404
	w = adminJSON(t, r, "DELETE", "/api/v1/admin/image-factory/extensions/ghost", nil)
	assert.Equal(t, http.StatusNotFound, w.Code)
}

func TestAdmin_KnownFailures_ListToggleClear(t *testing.T) {
	t.Parallel()
	store := &fakeAdminStore{
		failures: []imagefactory.KnownFailure{
			{SelectionHash: "s-x", BaseName: "bookworm", Retriable: true},
		},
	}
	r := newAdminRouter(t, store)

	// List
	w := adminJSON(t, r, "GET", "/api/v1/admin/image-factory/known-failures", nil)
	require.Equal(t, http.StatusOK, w.Code)

	// Toggle retriable
	w = adminJSON(t, r, "PUT", "/api/v1/admin/image-factory/known-failures/s-x/bookworm", setRetriableRequest{Retriable: false})
	require.Equal(t, http.StatusOK, w.Code)
	assert.False(t, store.failures[0].Retriable)

	// Clear
	w = adminJSON(t, r, "DELETE", "/api/v1/admin/image-factory/known-failures/s-x/bookworm", nil)
	require.Equal(t, http.StatusOK, w.Code)
	assert.Empty(t, store.failures)

	// Toggle again → 404
	w = adminJSON(t, r, "PUT", "/api/v1/admin/image-factory/known-failures/s-x/bookworm", setRetriableRequest{Retriable: true})
	assert.Equal(t, http.StatusNotFound, w.Code)
}

func TestAdmin_StoreError500(t *testing.T) {
	t.Parallel()
	store := &fakeAdminStore{err: testError("db down")}
	r := newAdminRouter(t, store)
	w := adminJSON(t, r, "GET", "/api/v1/admin/image-factory/bases", nil)
	assert.Equal(t, http.StatusInternalServerError, w.Code)
}

func TestAdmin_NonAdminReturns404(t *testing.T) {
	t.Parallel()
	r := gin.New()
	// Use the REAL AdminGuard middleware — not a fake — so the test
	// exercises the actual auth gate the handler will run behind in
	// production. AdminGuard reads c.Get("userRole").
	r.Use(middleware.AdminGuard())
	h := NewImageFactoryAdminHandler(&fakeAdminStore{})
	r.GET("/api/v1/admin/image-factory/bases", h.ListBases)

	// Non-admin (no userRole set) → 404
	req := httptest.NewRequest("GET", "/api/v1/admin/image-factory/bases", nil)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	assert.Equal(t, http.StatusNotFound, w.Code)

	// Admin (userRole=admin) → 200
	req2 := httptest.NewRequest("GET", "/api/v1/admin/image-factory/bases", nil)
	req2.Header.Set("X-Test-Role", "admin") // ignored by real AdminGuard
	w2 := httptest.NewRecorder()
	// AdminGuard reads from gin context, not headers. Simulate the auth
	// middleware setting userRole.
	r2 := gin.New()
	r2.Use(func(c *gin.Context) { c.Set("userRole", "admin"); c.Next() })
	r2.Use(middleware.AdminGuard())
	h2 := NewImageFactoryAdminHandler(&fakeAdminStore{bases: []imagefactory.Base{}})
	r2.GET("/api/v1/admin/image-factory/bases", h2.ListBases)
	r2.ServeHTTP(w2, req2)
	assert.Equal(t, http.StatusOK, w2.Code)
}

func TestAdmin_PublishExtension_InvalidType422(t *testing.T) {
	t.Parallel()
	store := &fakeAdminStore{}
	r := newAdminRouter(t, store)
	w := adminJSON(t, r, "POST", "/api/v1/admin/image-factory/extensions", publishExtensionRequest{
		ID: "bad", Type: "run", Value: "rm -rf /", SupportedBases: []string{"bookworm"},
	})
	assert.Equal(t, http.StatusUnprocessableEntity, w.Code, "type=run must be rejected")
}

func TestAdmin_PublishExtension_FileWithoutSpec422(t *testing.T) {
	t.Parallel()
	store := &fakeAdminStore{}
	r := newAdminRouter(t, store)
	w := adminJSON(t, r, "POST", "/api/v1/admin/image-factory/extensions", publishExtensionRequest{
		ID: "bad", Type: imagefactory.ExtensionTypeFile, Value: "x", SupportedBases: []string{"bookworm"},
	})
	assert.Equal(t, http.StatusUnprocessableEntity, w.Code, "file without fileSpec must be rejected")
}

func TestAdmin_Bases_InvalidBody400(t *testing.T) {
	t.Parallel()
	store := &fakeAdminStore{}
	r := newAdminRouter(t, store)
	w := adminJSON(t, r, "POST", "/api/v1/admin/image-factory/bases", map[string]string{"bad": "shape"})
	assert.Equal(t, http.StatusBadRequest, w.Code)
}

func TestAdmin_Extensions_InvalidBody400(t *testing.T) {
	t.Parallel()
	store := &fakeAdminStore{}
	r := newAdminRouter(t, store)
	w := adminJSON(t, r, "POST", "/api/v1/admin/image-factory/extensions", map[string]string{"bad": "shape"})
	assert.Equal(t, http.StatusBadRequest, w.Code)
}

func TestAdmin_PlatformConfig_InvalidBody400(t *testing.T) {
	t.Parallel()
	store := &fakeAdminStore{}
	r := newAdminRouter(t, store)
	w := adminJSON(t, r, "PUT", "/api/v1/admin/image-factory/platform-config", map[string]string{})
	assert.Equal(t, http.StatusBadRequest, w.Code)
}

func TestAdmin_DeleteBase_500(t *testing.T) {
	t.Parallel()
	store := &fakeAdminStore{
		bases: []imagefactory.Base{{Name: "x", Version: "0"}},
		err:   testError("db down"),
	}
	r := newAdminRouter(t, store)
	w := adminJSON(t, r, "DELETE", "/api/v1/admin/image-factory/bases/x/0", nil)
	assert.Equal(t, http.StatusInternalServerError, w.Code)
}

func TestAdmin_RetireExtension_500(t *testing.T) {
	t.Parallel()
	store := &fakeAdminStore{
		extensions: []imagefactory.Extension{{ID: "x"}},
		err:        testError("db down"),
	}
	r := newAdminRouter(t, store)
	w := adminJSON(t, r, "DELETE", "/api/v1/admin/image-factory/extensions/x", nil)
	assert.Equal(t, http.StatusInternalServerError, w.Code)
}

func TestAdmin_SetKnownFailureRetriable_500(t *testing.T) {
	t.Parallel()
	store := &fakeAdminStore{
		failures: []imagefactory.KnownFailure{{SelectionHash: "s-x", BaseName: "b"}},
		err:      testError("db down"),
	}
	r := newAdminRouter(t, store)
	w := adminJSON(t, r, "PUT", "/api/v1/admin/image-factory/known-failures/s-x/b", setRetriableRequest{Retriable: false})
	assert.Equal(t, http.StatusInternalServerError, w.Code)
}

func TestAdmin_DeleteKnownFailure_500(t *testing.T) {
	t.Parallel()
	store := &fakeAdminStore{
		failures: []imagefactory.KnownFailure{{SelectionHash: "s-x", BaseName: "b"}},
		err:      testError("db down"),
	}
	r := newAdminRouter(t, store)
	w := adminJSON(t, r, "DELETE", "/api/v1/admin/image-factory/known-failures/s-x/b", nil)
	assert.Equal(t, http.StatusInternalServerError, w.Code)
}

func TestAdmin_PublishExtension_ValidFileSpec(t *testing.T) {
	t.Parallel()
	store := &fakeAdminStore{}
	r := newAdminRouter(t, store)
	w := adminJSON(t, r, "POST", "/api/v1/admin/image-factory/extensions", publishExtensionRequest{
		ID: "motd", Type: imagefactory.ExtensionTypeFile, Value: "hi",
		FileSpec:       &imagefactory.FileSpec{Path: "/etc/motd", Mode: "0644"},
		SupportedBases: []string{"bookworm"},
	})
	assert.Equal(t, http.StatusCreated, w.Code)
}

func TestAdmin_PublishExtension_InvalidFilePath422(t *testing.T) {
	t.Parallel()
	store := &fakeAdminStore{}
	r := newAdminRouter(t, store)
	w := adminJSON(t, r, "POST", "/api/v1/admin/image-factory/extensions", publishExtensionRequest{
		ID: "bad", Type: imagefactory.ExtensionTypeFile, Value: "x",
		FileSpec:       &imagefactory.FileSpec{Path: "etc/motd"},
		SupportedBases: []string{"bookworm"},
	})
	assert.Equal(t, http.StatusUnprocessableEntity, w.Code)
}

func TestAdmin_PublishExtension_InvalidFileMode422(t *testing.T) {
	t.Parallel()
	store := &fakeAdminStore{}
	r := newAdminRouter(t, store)
	w := adminJSON(t, r, "POST", "/api/v1/admin/image-factory/extensions", publishExtensionRequest{
		ID: "bad", Type: imagefactory.ExtensionTypeFile, Value: "x",
		FileSpec:       &imagefactory.FileSpec{Path: "/etc/motd", Mode: "9999"},
		SupportedBases: []string{"bookworm"},
	})
	assert.Equal(t, http.StatusUnprocessableEntity, w.Code)
}

func TestAdmin_PublishExtension_Mise_HappyPath(t *testing.T) {
	t.Parallel()
	store := &fakeAdminStore{}
	r := newAdminRouter(t, store)
	w := adminJSON(t, r, "POST", "/api/v1/admin/image-factory/extensions", publishExtensionRequest{
		ID: "python313", Type: imagefactory.ExtensionTypeMise, Value: "python@3.13",
		SupportedBases: []string{"bookworm"},
	})
	assert.Equal(t, http.StatusCreated, w.Code)
}

// npm entries are validated at publish time (imagefactory npm.go): a
// lockfile that floats a version / lacks a sha512 never reaches the DB.
func TestAdmin_PublishExtension_NpmMalformedLockfile422(t *testing.T) {
	t.Parallel()
	store := &fakeAdminStore{}
	r := newAdminRouter(t, store)
	w := adminJSON(t, r, "POST", "/api/v1/admin/image-factory/extensions", publishExtensionRequest{
		ID: "mcp-remote-0.19.0", Type: imagefactory.ExtensionTypeNpm,
		Value:          `{"lockfileVersion":3,"packages":{"":{"name":"x","version":"0.0.0","dependencies":{"mcp-remote":"^0.19.0"}}}}`,
		SupportedBases: []string{"bookworm"},
	})
	assert.Equal(t, http.StatusUnprocessableEntity, w.Code, w.Body.String())
	assert.Contains(t, w.Body.String(), "exact version")
}

func TestAdmin_PublishExtension_NpmSeedLockfile_HappyPath(t *testing.T) {
	t.Parallel()
	seed, err := imagefactory.LoadSeed()
	require.NoError(t, err)
	var lock string
	for _, e := range seed.Extensions {
		if e.ID == "mcp-remote-0.19.0" {
			lock = e.Value
		}
	}
	require.NotEmpty(t, lock)
	store := &fakeAdminStore{}
	r := newAdminRouter(t, store)
	w := adminJSON(t, r, "POST", "/api/v1/admin/image-factory/extensions", publishExtensionRequest{
		ID: "mcp-remote-0.19.0", Type: imagefactory.ExtensionTypeNpm, Value: lock,
		SupportedBases: []string{"bookworm"},
	})
	assert.Equal(t, http.StatusCreated, w.Code, w.Body.String())
}
