// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/api/internal/imagefactory/provider"
)

// A probe error as codebuild-ecr renders it: the raw message names the
// role ARN and account. None of it may reach a member.
var secretProbeErr = provider.Errorf(provider.ErrUnauthorized, "codebuild-ecr", "Probe",
	"AccessDenied: arn:aws:iam::123456789012:role/image-builder is not authorized")

// buildsStatusHandler wires a handler with the test provider and a probe
// cache seeded with probeErr (nil = the probe passed).
func buildsStatusHandler(t *testing.T, probeErr error) (*ImageFactoryHandler, *fakeDispatcher) {
	t.Helper()
	h := NewImageFactoryHandler(s4Store(), &fakeOrgResolver{})
	disp := &fakeDispatcher{ghRunID: 7}
	setTestDispatcher(h, disp)
	health := NewImageFactoryHealth(&probeStubProvider{name: "codebuild-ecr"}, true, nil)
	health.RecordProbe(probeErr)
	h.SetHealth(health)
	return h, disp
}

func getCatalog(t *testing.T, h *ImageFactoryHandler) (CatalogResponse, map[string]json.RawMessage) {
	t.Helper()
	w := doAuthed(t, newIFRouterForHandler(t, h), "GET", "/api/v1/image-factory/catalog", "user-1")
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	var out CatalogResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &out))
	return out, decodeObject(t, w.Body.Bytes())
}

func TestIF_BuildsStatus_Enabled(t *testing.T) {
	t.Parallel()
	h, disp := buildsStatusHandler(t, nil)

	out, raw := getCatalog(t, h)
	assert.True(t, out.BuildsEnabled)
	assert.JSONEq(t, `true`, string(raw["buildsEnabled"]))
	_, hasReason := raw["buildsDisabledReason"]
	assert.False(t, hasReason, "no reason when builds are enabled")

	w := postConfigs(t, newIFRouterForHandler(t, h), s4Body("ok-cfg", "ffmpeg"))
	assert.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	assert.True(t, disp.called)
}

// A provider that was never probed (the legacy github-runner path keeps a
// no-call boot) is enabled: an unknown outcome must not block builds.
func TestIF_BuildsStatus_NeverProbed_Enabled(t *testing.T) {
	t.Parallel()
	h := NewImageFactoryHandler(s4Store(), &fakeOrgResolver{})
	setTestDispatcher(h, &fakeDispatcher{ghRunID: 7})
	h.SetHealth(NewImageFactoryHealth(&probeStubProvider{name: "github-runner"}, false, nil))

	out, _ := getCatalog(t, h)
	assert.True(t, out.BuildsEnabled)
	assert.Empty(t, out.BuildsDisabledReason)
}

func TestIF_BuildsStatus_DisabledNoProvider(t *testing.T) {
	t.Parallel()
	h := NewImageFactoryHandler(s4Store(), &fakeOrgResolver{})
	// The startup reason may carry config detail; members never see it.
	h.SetHealth(NewImageFactoryHealth(nil, false, errors.New("github-runner: appId is required")))

	out, _ := getCatalog(t, h)
	assert.False(t, out.BuildsEnabled)
	assert.Equal(t, "no image-build provider configured", out.BuildsDisabledReason)

	w := postConfigs(t, newIFRouterForHandler(t, h), s4Body("cfg", "ffmpeg"))
	require.Equal(t, http.StatusServiceUnavailable, w.Code)
	var body map[string]string
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
	assert.Equal(t, "no image-build provider configured", body["buildsDisabledReason"])
	assert.Equal(t, "image builds are unavailable: no image-build provider configured", body["error"])
	assert.NotContains(t, w.Body.String(), "appId")
}

// A provider with no probe cache wired reports enabled: without a cache
// there is no failure to report, so only a missing provider disables
// builds. (Production always wires the cache; the app package's
// TestWireImageFactoryHealth_MemberGateSharesProbeCache pins that.)
func TestIF_BuildsStatus_ProviderWithoutHealth_Enabled(t *testing.T) {
	t.Parallel()
	h := NewImageFactoryHandler(s4Store(), &fakeOrgResolver{})
	setTestDispatcher(h, &fakeDispatcher{ghRunID: 7})

	out, raw := getCatalog(t, h)
	assert.True(t, out.BuildsEnabled)
	_, hasReason := raw["buildsDisabledReason"]
	assert.False(t, hasReason)
}

// No health wired (unit-test construction): a nil provider still reports
// the no-provider reason on both surfaces.
func TestIF_BuildsStatus_DisabledNoProvider_NoHealth(t *testing.T) {
	t.Parallel()
	h := NewImageFactoryHandler(s4Store(), &fakeOrgResolver{})

	out, _ := getCatalog(t, h)
	assert.False(t, out.BuildsEnabled)
	assert.Equal(t, "no image-build provider configured", out.BuildsDisabledReason)
}

func TestIF_BuildsStatus_DisabledProbeFailed(t *testing.T) {
	t.Parallel()
	h, disp := buildsStatusHandler(t, secretProbeErr)

	out, _ := getCatalog(t, h)
	assert.False(t, out.BuildsEnabled)
	assert.Equal(t, "the provider probe failed: unauthorized", out.BuildsDisabledReason)

	w := postConfigs(t, newIFRouterForHandler(t, h), s4Body("cfg", "ffmpeg"))
	require.Equal(t, http.StatusServiceUnavailable, w.Code)
	var body map[string]string
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
	assert.Equal(t, "the provider probe failed: unauthorized", body["buildsDisabledReason"])
	assert.False(t, disp.called, "a disabled provider is never dispatched to")

	for _, leak := range []string{"arn:", "123456789012", "AccessDenied", "image-builder"} {
		assert.NotContains(t, w.Body.String(), leak)
	}
}

// The reason's class is the taxonomy kind, or a fixed fallback: never
// the error message.
func TestProbeFailureClass(t *testing.T) {
	t.Parallel()
	cases := []struct {
		err  error
		want string
	}{
		{secretProbeErr, "unauthorized"},
		{fmt.Errorf("wrapped: %w", provider.Errorf(provider.ErrTransient, "x", "Probe", "throttled")), "transient"},
		{provider.NewError(provider.ErrConfig, "x", "", nil), "invalid config"},
		{fmt.Errorf("sts: %w", context.DeadlineExceeded), "timed out"},
		{errors.New("arn:aws:iam::123456789012:role/x boom"), "unclassified error"},
	}
	for _, tc := range cases {
		assert.Equal(t, tc.want, probeFailureClass(tc.err), tc.err.Error())
	}
}

// A failed outcome older than the TTL is re-probed in the background; a
// recovered provider re-enables builds without an admin visit.
func TestIF_BuildsStatus_StaleFailureReprobes(t *testing.T) {
	t.Parallel()
	p := &probeStubProvider{name: "codebuild-ecr"}
	health := NewImageFactoryHealth(p, true, nil)
	now := time.Date(2027, 1, 1, 18, 0, 0, 0, time.UTC)
	health.now = func() time.Time { return now }
	health.RecordProbe(secretProbeErr)

	enabled, _ := health.BuildsStatus()
	assert.False(t, enabled)
	assert.Equal(t, 0, p.probeCalls(), "a fresh outcome is not re-probed")

	health.now = func() time.Time { return now.Add(imageFactoryProbeTTL + time.Second) }
	enabled, _ = health.BuildsStatus()
	assert.False(t, enabled, "the stale outcome answers while the re-probe runs")
	require.Eventually(t, func() bool {
		ok, _ := health.BuildsStatus()
		return ok
	}, 5*time.Second, 10*time.Millisecond)
	assert.Equal(t, 1, p.probeCalls())
}
