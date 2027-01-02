// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package handlers

import (
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/pkg/agentd"
	"github.com/lenaxia/llmsafespaces/pkg/settings"
)

// S8 (settings audit F22 / 05 §4 X11): the upload cap and stream timeout
// are the instance settings uploads.maxBytes / uploads.timeoutMs, read per
// request and forwarded to agentd on the hop — the UPLOAD_MAX_BYTES /
// UPLOAD_TIMEOUT_MS env reads are gone from both hops.

type uploadSettingsStore struct {
	data map[string]json.RawMessage
}

func (s *uploadSettingsStore) GetAllInstanceSettings(context.Context) (map[string]json.RawMessage, error) {
	out := make(map[string]json.RawMessage, len(s.data))
	for k, v := range s.data {
		out[k] = v
	}
	return out, nil
}

func (s *uploadSettingsStore) SetInstanceSetting(_ context.Context, key string, value json.RawMessage) error {
	s.data[key] = value
	return nil
}

func newUploadInstanceSettings(t *testing.T) *settings.InstanceService {
	t.Helper()
	svc := settings.NewInstanceService(&uploadSettingsStore{data: map[string]json.RawMessage{}}, nil)
	require.NoError(t, svc.Start())
	return svc
}

func uploadOf(t *testing.T, env *uploadEnv, size int) int {
	t.Helper()
	body, ct := buildMultipart(t, uploadPartSpec{field: "file", filename: "f.bin", content: make([]byte, size)})
	return doUpload(env, opaqueReader{body}, ct).Code
}

// The AC pin: lowering and raising uploads.maxBytes binds on the NEXT
// request, no restart.
func TestUpload_MaxBytesSetting_ChangeAppliesWithoutRestart(t *testing.T) {
	env, _ := newUploadEnvWithFakeAgentd(t, http.StatusCreated, "")
	env.setupPassword(t, "test-password")
	env.setupWorkspace(t, activeUploadWS())
	inst := newUploadInstanceSettings(t)
	env.handler.SetUploadSettings(inst)
	key := settings.KeyUploadsMaxBytes.Name()

	require.Equal(t, http.StatusCreated, uploadOf(t, env, 4096), "4 KiB is under the 25 MiB default")

	require.NoError(t, inst.Set(context.Background(), key, 2048))
	require.Equal(t, http.StatusRequestEntityTooLarge, uploadOf(t, env, 4096), "the lowered cap binds on the next request")
	require.Equal(t, http.StatusCreated, uploadOf(t, env, 2048), "exactly the cap is accepted")

	require.NoError(t, inst.Set(context.Background(), key, 8192))
	require.Equal(t, http.StatusCreated, uploadOf(t, env, 4096), "the raised cap binds on the next request")
}

// The live limits ride the agentd hop so agentd enforces the SAME
// numbers (one source of truth; X11's two-env split is gone).
func TestUpload_SettingsForwardedToAgentd(t *testing.T) {
	env, rec := newUploadEnvWithFakeAgentd(t, http.StatusCreated, "")
	env.setupPassword(t, "test-password")
	env.setupWorkspace(t, activeUploadWS())
	inst := newUploadInstanceSettings(t)
	env.handler.SetUploadSettings(inst)
	require.NoError(t, inst.Set(context.Background(), settings.KeyUploadsMaxBytes.Name(), 5000))
	require.NoError(t, inst.Set(context.Background(), settings.KeyUploadsTimeoutMs.Name(), 42000))

	require.Equal(t, http.StatusCreated, uploadOf(t, env, 100))

	rec.mu.Lock()
	defer rec.mu.Unlock()
	assert.Equal(t, "5000", rec.uploadMaxBytes)
	assert.Equal(t, "42000", rec.uploadTimeoutMs)
}

// Defaults: with the settings service wired but no rows, the schema
// defaults (25 MiB / 5 min) apply and are forwarded.
func TestUpload_SettingsDefaultsForwarded(t *testing.T) {
	env, rec := newUploadEnvWithFakeAgentd(t, http.StatusCreated, "")
	env.setupPassword(t, "test-password")
	env.setupWorkspace(t, activeUploadWS())
	env.handler.SetUploadSettings(newUploadInstanceSettings(t))

	require.Equal(t, http.StatusCreated, uploadOf(t, env, 100))

	rec.mu.Lock()
	defer rec.mu.Unlock()
	assert.Equal(t, strconv.Itoa(25<<20), rec.uploadMaxBytes)
	assert.Equal(t, "300000", rec.uploadTimeoutMs)
}

// No settings service wired: the code defaults apply (and are still
// forwarded, so agentd never falls back to a divergent number).
func TestUpload_NoSettingsService_CodeDefaults(t *testing.T) {
	env, rec := newUploadEnvWithFakeAgentd(t, http.StatusCreated, "")
	env.setupPassword(t, "test-password")
	env.setupWorkspace(t, activeUploadWS())

	require.Equal(t, http.StatusCreated, uploadOf(t, env, 100))

	rec.mu.Lock()
	defer rec.mu.Unlock()
	assert.Equal(t, strconv.Itoa(25<<20), rec.uploadMaxBytes)
	assert.Equal(t, "300000", rec.uploadTimeoutMs)
}

// The removed env knobs are inert on the API hop.
func TestUpload_EnvKnobsIgnored(t *testing.T) {
	t.Setenv("UPLOAD_MAX_BYTES", "10")
	t.Setenv("UPLOAD_TIMEOUT_MS", "2000")
	env, rec := newUploadEnvWithFakeAgentd(t, http.StatusCreated, "")
	env.setupPassword(t, "test-password")
	env.setupWorkspace(t, activeUploadWS())

	require.Equal(t, http.StatusCreated, uploadOf(t, env, 4096))

	rec.mu.Lock()
	defer rec.mu.Unlock()
	assert.Equal(t, strconv.Itoa(25<<20), rec.uploadMaxBytes)
	// The timeout leg too (review r0): a reintroduced UPLOAD_TIMEOUT_MS
	// read would forward "2000" here.
	assert.Equal(t, "300000", rec.uploadTimeoutMs)
}

// A settings read failure falls back to the code defaults rather than
// failing the upload (the cap is policy; the defaults are the bounded
// pre-S8 numbers).
func TestUpload_SettingsReadError_FallsBackToDefaults(t *testing.T) {
	env, rec := newUploadEnvWithFakeAgentd(t, http.StatusCreated, "")
	env.setupPassword(t, "test-password")
	env.setupWorkspace(t, activeUploadWS())
	env.handler.SetUploadSettings(failingUploadSettings{})

	require.Equal(t, http.StatusCreated, uploadOf(t, env, 100))

	rec.mu.Lock()
	defer rec.mu.Unlock()
	assert.Equal(t, strconv.Itoa(25<<20), rec.uploadMaxBytes)
	assert.Equal(t, "300000", rec.uploadTimeoutMs)
}

type failingUploadSettings struct{}

func (failingUploadSettings) GetInt(context.Context, string) (int, error) {
	return 0, assert.AnError
}

// The header names are the shared pkg/agentd contract.
func TestUpload_LimitHeaderNames(t *testing.T) {
	assert.Equal(t, "X-LLS-Upload-Max-Bytes", agentd.UploadMaxBytesHeader)
	assert.Equal(t, "X-LLS-Upload-Timeout-Ms", agentd.UploadTimeoutMsHeader)
}

// The settings schema maxima ARE agentd's header ceilings: any value an
// admin can save is honored on both hops, and nothing larger is (a drift
// here would make agentd silently ignore a saved value and fall back to
// its default — the X11 two-number split again).
func TestUpload_SchemaBoundsMatchAgentdCeilings(t *testing.T) {
	idx := settings.InstanceSettingIndex()
	mb := idx[settings.KeyUploadsMaxBytes.Name()]
	require.NotNil(t, mb.Max)
	assert.EqualValues(t, agentd.UploadMaxBytesCeiling, *mb.Max)
	to := idx[settings.KeyUploadsTimeoutMs.Name()]
	require.NotNil(t, to.Max)
	require.NotNil(t, to.Min)
	assert.EqualValues(t, agentd.UploadTimeoutMsCeiling, *to.Max)
	assert.EqualValues(t, agentd.UploadTimeoutMsFloor, *to.Min)
}

// A typed-nil *InstanceService (an unwired dev harness) must not reach
// GetInt: SetUploadSettings normalizes it to "unset" → code defaults.
func TestUpload_TypedNilSettingsService_CodeDefaults(t *testing.T) {
	env, rec := newUploadEnvWithFakeAgentd(t, http.StatusCreated, "")
	env.setupPassword(t, "test-password")
	env.setupWorkspace(t, activeUploadWS())
	var nilSvc *settings.InstanceService
	env.handler.SetUploadSettings(nilSvc)

	require.Equal(t, http.StatusCreated, uploadOf(t, env, 100))

	rec.mu.Lock()
	defer rec.mu.Unlock()
	assert.Equal(t, strconv.Itoa(25<<20), rec.uploadMaxBytes)
}
