// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/api/internal/imagefactory"
	"github.com/lenaxia/llmsafespaces/api/internal/imagefactory/provider"
)

// probeStubProvider is an ImageFactoryProvider whose only live methods
// are Name and Probe — the two the health view may call. Any other call
// panics through the nil embedded interface, proving the view does not
// reach the build side.
type probeStubProvider struct {
	provider.ImageFactoryProvider
	name string

	mu    sync.Mutex
	err   error
	calls int
}

func (p *probeStubProvider) Name() string { return p.name }
func (p *probeStubProvider) Probe(ctx context.Context) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.calls++
	if _, ok := ctx.Deadline(); !ok {
		return errors.New("probe called without a deadline")
	}
	return p.err
}
func (p *probeStubProvider) probeCalls() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.calls
}

type fakeBuildViewStore struct {
	inFlight  int
	builds    []imagefactory.Build
	err       error
	lastLimit int
}

func (f *fakeBuildViewStore) CountInFlightBuilds(context.Context) (int, error) {
	return f.inFlight, f.err
}
func (f *fakeBuildViewStore) ListRecentBuilds(_ context.Context, limit int) ([]imagefactory.Build, error) {
	f.lastLimit = limit
	return f.builds, f.err
}

func newHealthRouter(t *testing.T, health *ImageFactoryHealth, store imageFactoryBuildViewStore) *gin.Engine {
	t.Helper()
	r := gin.New()
	h := NewImageFactoryAdminHandler(&fakeAdminStore{})
	if health != nil || store != nil {
		h.SetHealth(health, store)
	}
	g := r.Group("/api/v1/admin/image-factory")
	g.GET("/health", h.GetHealth)
	g.GET("/builds", h.ListBuilds)
	return r
}

// decodeObject decodes a JSON object body into a key → raw value map so
// a test can assert the exact key set, not just the values it expects.
func decodeObject(t *testing.T, body []byte) map[string]json.RawMessage {
	t.Helper()
	var m map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(body, &m), string(body))
	return m
}

func keysOf(m map[string]json.RawMessage) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}

// Criterion: the admin endpoint returns {provider, probe:{ok,error}, inFlight}.
func TestAdminHealth_Shape_ProviderProbeInFlight(t *testing.T) {
	t.Parallel()
	p := &probeStubProvider{name: "codebuild-ecr"}
	health := NewImageFactoryHealth(p, true, nil)
	r := newHealthRouter(t, health, &fakeBuildViewStore{inFlight: 3})

	w := adminJSON(t, r, "GET", "/api/v1/admin/image-factory/health", nil)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())

	top := decodeObject(t, w.Body.Bytes())
	assert.ElementsMatch(t, []string{"provider", "explicit", "probe", "inFlight"}, keysOf(top))
	assert.JSONEq(t, `"codebuild-ecr"`, string(top["provider"]))
	assert.JSONEq(t, `3`, string(top["inFlight"]))
	assert.JSONEq(t, `true`, string(top["explicit"]))

	probe := decodeObject(t, top["probe"])
	assert.ElementsMatch(t, []string{"ok", "error", "checkedAt"}, keysOf(probe))
	assert.JSONEq(t, `true`, string(probe["ok"]))
	assert.JSONEq(t, `""`, string(probe["error"]))
	assert.Equal(t, 1, p.probeCalls())
}

func TestAdminHealth_ProbeFailure_ReportsError(t *testing.T) {
	t.Parallel()
	p := &probeStubProvider{name: "codebuild-ecr", err: errors.New("codebuild-ecr: Probe: unauthorized: AccessDenied")}
	r := newHealthRouter(t, NewImageFactoryHealth(p, true, nil), &fakeBuildViewStore{})

	w := adminJSON(t, r, "GET", "/api/v1/admin/image-factory/health", nil)
	require.Equal(t, http.StatusOK, w.Code)
	var resp ImageFactoryHealthResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	assert.False(t, resp.Probe.OK)
	assert.Equal(t, "codebuild-ecr: Probe: unauthorized: AccessDenied", resp.Probe.Error)
	assert.Equal(t, 0, resp.InFlight)
}

func TestAdminHealth_ProbeErrorTruncated(t *testing.T) {
	t.Parallel()
	p := &probeStubProvider{name: "x", err: errors.New(strings.Repeat("e", 4096))}
	st := NewImageFactoryHealth(p, true, nil).Probe(context.Background(), false)
	assert.False(t, st.OK)
	assert.LessOrEqual(t, len(st.Error), imageFactoryProbeErrMax+len("…"))
}

// The networked Probe is cached for the TTL; ?refresh=true forces it.
func TestAdminHealth_ProbeCachedForTTL_RefreshForces(t *testing.T) {
	t.Parallel()
	p := &probeStubProvider{name: "codebuild-ecr"}
	health := NewImageFactoryHealth(p, true, nil)
	now := time.Date(2026, 12, 28, 9, 0, 0, 0, time.UTC)
	health.now = func() time.Time { return now }
	r := newHealthRouter(t, health, &fakeBuildViewStore{})

	get := func(q string) {
		w := adminJSON(t, r, "GET", "/api/v1/admin/image-factory/health"+q, nil)
		require.Equal(t, http.StatusOK, w.Code)
	}
	get("")
	get("")
	assert.Equal(t, 1, p.probeCalls(), "second read within the TTL must use the cache")

	get("?refresh=true")
	assert.Equal(t, 2, p.probeCalls(), "refresh=true forces a probe")

	now = now.Add(imageFactoryProbeTTL + time.Second)
	get("")
	assert.Equal(t, 3, p.probeCalls(), "an expired cache re-probes")
}

// The boot probe (app.go) seeds the cache: the first read does not probe again.
func TestAdminHealth_RecordProbe_SeedsCache(t *testing.T) {
	t.Parallel()
	p := &probeStubProvider{name: "codebuild-ecr"}
	health := NewImageFactoryHealth(p, true, nil)
	health.RecordProbe(errors.New("boot: sts unavailable"))
	r := newHealthRouter(t, health, &fakeBuildViewStore{})

	w := adminJSON(t, r, "GET", "/api/v1/admin/image-factory/health", nil)
	require.Equal(t, http.StatusOK, w.Code)
	var resp ImageFactoryHealthResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	assert.False(t, resp.Probe.OK)
	assert.Equal(t, "boot: sts unavailable", resp.Probe.Error)
	assert.Equal(t, 0, p.probeCalls())
}

func TestAdminHealth_BuildsDisabled_NoProvider(t *testing.T) {
	t.Parallel()
	health := NewImageFactoryHealth(nil, false, errors.New("github-runner: appId is required"))
	health.RecordProbe(nil) // no-op without a provider
	r := newHealthRouter(t, health, &fakeBuildViewStore{inFlight: 1})

	w := adminJSON(t, r, "GET", "/api/v1/admin/image-factory/health", nil)
	require.Equal(t, http.StatusOK, w.Code)
	top := decodeObject(t, w.Body.Bytes())
	assert.JSONEq(t, `""`, string(top["provider"]))
	assert.JSONEq(t, `1`, string(top["inFlight"]))
	var probe ImageFactoryProbeStatus
	require.NoError(t, json.Unmarshal(top["probe"], &probe))
	assert.False(t, probe.OK)
	assert.Equal(t, "image builds are disabled: github-runner: appId is required", probe.Error)
	assert.Nil(t, probe.CheckedAt)
}

func TestAdminHealth_Unwired_503(t *testing.T) {
	t.Parallel()
	r := newHealthRouter(t, nil, nil)
	assert.Equal(t, http.StatusServiceUnavailable, adminJSON(t, r, "GET", "/api/v1/admin/image-factory/health", nil).Code)
	assert.Equal(t, http.StatusServiceUnavailable, adminJSON(t, r, "GET", "/api/v1/admin/image-factory/builds", nil).Code)
}

func TestAdminHealth_CountError_500(t *testing.T) {
	t.Parallel()
	p := &probeStubProvider{name: "x"}
	r := newHealthRouter(t, NewImageFactoryHealth(p, true, nil), &fakeBuildViewStore{err: errors.New("db down")})
	assert.Equal(t, http.StatusInternalServerError, adminJSON(t, r, "GET", "/api/v1/admin/image-factory/health", nil).Code)
}

// The /builds twin of the count-error path: a store failure is a 500 with a
// generic message — never 200 "no builds", never the raw error text.
func TestAdminBuilds_StoreError_500(t *testing.T) {
	t.Parallel()
	p := &probeStubProvider{name: "x"}
	r := newHealthRouter(t, NewImageFactoryHealth(p, true, nil), &fakeBuildViewStore{err: errors.New("db down")})
	w := adminJSON(t, r, "GET", "/api/v1/admin/image-factory/builds", nil)
	assert.Equal(t, http.StatusInternalServerError, w.Code)
	assert.NotContains(t, w.Body.String(), "db down")
	assert.NotContains(t, w.Body.String(), `"builds"`)
}

// sensitiveBuild carries every admin-only column plus the callback token.
func sensitiveBuild() imagefactory.Build {
	deadline := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	return imagefactory.Build{
		ID: "b-1", ConfigID: "c-1", Hash: "s-abc", BaseName: "bookworm", BaseVersion: "0.20.1",
		Status:        imagefactory.BuildFailed,
		StartedAt:     time.Date(2026, 12, 28, 10, 0, 0, 0, time.UTC),
		Explanation:   "the package does not exist on arm64",
		FailureReason: "E: Unable to locate package foo",
		CallbackToken: "cb-secret-token",
		Provider:      "codebuild-ecr",
		ProviderRef:   "arn:aws:codebuild:us-west-2:123456789012:build-batch/llmsafespaces-imagefactory:1",
		LogsURL:       "https://console.aws.amazon.com/cloudwatch/home?region=us-west-2#logEvent:group=/llmsafespaces/imagefactory;stream=123456789012",
		FailureClass:  "build",
		DeadlineAt:    &deadline,
	}
}

// Criterion: logs_url and failure_class appear ONLY for admins. The admin
// build view carries them; the callback token never appears.
func TestAdminBuilds_AdminView_CarriesLogsURLAndFailureClass(t *testing.T) {
	t.Parallel()
	b := sensitiveBuild()
	store := &fakeBuildViewStore{builds: []imagefactory.Build{b}}
	r := newHealthRouter(t, NewImageFactoryHealth(&probeStubProvider{name: "x"}, true, nil), store)

	w := adminJSON(t, r, "GET", "/api/v1/admin/image-factory/builds", nil)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, adminBuildsDefaultLimit, store.lastLimit)

	var resp struct {
		Builds []map[string]json.RawMessage `json:"builds"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	require.Len(t, resp.Builds, 1)
	got := resp.Builds[0]
	assert.JSONEq(t, mustJSON(t, b.LogsURL), string(got["logsUrl"]))
	assert.JSONEq(t, `"build"`, string(got["failureClass"]))
	assert.JSONEq(t, `"codebuild-ecr"`, string(got["provider"]))
	assert.JSONEq(t, mustJSON(t, b.FailureReason), string(got["failureReason"]))
	assert.JSONEq(t, `"b-1"`, string(got["id"]))
	assert.JSONEq(t, `"failed"`, string(got["status"]))
	assert.NotContains(t, w.Body.String(), "cb-secret-token", "the callback token is never serialized")
	assert.NotContains(t, keysOf(got), "callbackToken")
}

func TestAdminBuilds_Limit(t *testing.T) {
	t.Parallel()
	store := &fakeBuildViewStore{}
	r := newHealthRouter(t, NewImageFactoryHealth(nil, false, nil), store)

	w := adminJSON(t, r, "GET", "/api/v1/admin/image-factory/builds?limit=5", nil)
	require.Equal(t, http.StatusOK, w.Code)
	assert.Equal(t, 5, store.lastLimit)
	assert.JSONEq(t, `{"builds":[]}`, w.Body.String())

	adminJSON(t, r, "GET", "/api/v1/admin/image-factory/builds?limit=100000", nil)
	assert.Equal(t, adminBuildsMaxLimit, store.lastLimit)

	for _, bad := range []string{"0", "-1", "x"} {
		w = adminJSON(t, r, "GET", "/api/v1/admin/image-factory/builds?limit="+bad, nil)
		assert.Equal(t, http.StatusBadRequest, w.Code, bad)
	}
}

// Criterion (non-admin JSON test): every non-admin path serializes
// imagefactory.Build directly, and its JSON carries neither the logs link
// nor the failure class (nor the other admin-only/internal columns), in
// either key spelling, and does not leak their values under any key.
func TestBuildJSON_NonAdmin_OmitsLogsURLAndFailureClass(t *testing.T) {
	t.Parallel()
	b := sensitiveBuild()
	raw, err := json.Marshal(b)
	require.NoError(t, err)
	m := decodeObject(t, raw)

	for _, k := range []string{
		"logsUrl", "logs_url", "logsURL", "LogsURL",
		"failureClass", "failure_class", "FailureClass",
		"failureReason", "failure_reason", "provider", "providerRef", "provider_ref",
		"callbackToken", "deadlineAt", "verifyPendingSince",
	} {
		assert.NotContains(t, keysOf(m), k)
	}
	body := string(raw)
	for _, v := range []string{b.LogsURL, b.ProviderRef, b.FailureReason, b.CallbackToken, "123456789012"} {
		assert.NotContains(t, body, v)
	}
	// failure_class "build" must not surface as a value either.
	assert.NotContains(t, body, `"build"`)
}

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	require.NoError(t, err)
	return string(b)
}
