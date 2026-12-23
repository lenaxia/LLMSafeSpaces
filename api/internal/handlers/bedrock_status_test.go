// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package handlers

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/pkg/secrets"
	"github.com/lenaxia/llmsafespaces/pkg/types"
)

// fakeBedrockCredentialReader implements BedrockCredentialReader for testing.
type fakeBedrockCredentialReader struct {
	row *secrets.CredentialRow
	err error
}

func (f *fakeBedrockCredentialReader) GetCredentialBySlug(_ context.Context, ownerType, ownerID, slug string) (*secrets.CredentialRow, error) {
	if f.err != nil {
		return nil, f.err
	}
	if f.row == nil {
		return nil, nil
	}
	if f.row.OwnerType != ownerType || f.row.OwnerID != ownerID || f.row.Slug != slug {
		return nil, nil
	}
	return f.row, nil
}

// fakeBedrockSettingsReader implements BedrockSettingsReader for testing.
type fakeBedrockSettingsReader struct {
	values map[string]bool
	err    error
}

func (f *fakeBedrockSettingsReader) GetBool(_ context.Context, key string) (bool, error) {
	if f.err != nil {
		return false, f.err
	}
	return f.values[key], nil
}

func performBedrockStatusGet(h *BedrockStatusHandler) *httptest.ResponseRecorder {
	gin.SetMode(gin.TestMode)
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodGet, "/api/v1/admin/bedrock/status", nil)
	h.GetStatus(c)
	return w
}

func TestBedrockStatusHandler_Disabled_NotSeeded(t *testing.T) {
	h := NewBedrockStatusHandler(
		&fakeBedrockCredentialReader{row: nil},
		&fakeBedrockSettingsReader{values: map[string]bool{"credentials.bedrockEnabled": false}},
		"",
	)
	w := performBedrockStatusGet(h)
	require.Equal(t, http.StatusOK, w.Code)

	var resp BedrockStatusResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	assert.False(t, resp.Enabled)
	assert.False(t, resp.CredentialSeeded)
	assert.Empty(t, resp.Region)
	assert.Empty(t, resp.RoleARN)
	assert.Empty(t, resp.Slug)
	// Never-nil convention mirrors CredentialResponse.ModelAllowlist.
	assert.NotNil(t, resp.ModelAllowlist)
	assert.Empty(t, resp.ModelAllowlist)
}

func TestBedrockStatusHandler_Enabled_Seeded(t *testing.T) {
	row := &secrets.CredentialRow{
		ID:             "cred-1",
		OwnerType:      "admin",
		OwnerID:        "_platform",
		Kind:           "bedrock",
		Slug:           bedrockCredentialSlug,
		ModelAllowlist: []string{"us.anthropic.claude-sonnet-5-5"},
	}
	h := NewBedrockStatusHandler(
		&fakeBedrockCredentialReader{row: row},
		&fakeBedrockSettingsReader{values: map[string]bool{"credentials.bedrockEnabled": true}},
		"arn:aws:iam::572169125554:role/BedrockInvokeRole",
	)
	w := performBedrockStatusGet(h)
	require.Equal(t, http.StatusOK, w.Code)

	var resp BedrockStatusResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	assert.True(t, resp.Enabled)
	assert.True(t, resp.CredentialSeeded)
	assert.Equal(t, "amazon-bedrock", resp.Slug)
	assert.Equal(t, []string{"us.anthropic.claude-sonnet-5-5"}, resp.ModelAllowlist)
	assert.Equal(t, "arn:aws:iam::572169125554:role/BedrockInvokeRole", resp.RoleARN)
	assert.Equal(t, "us-west-2", resp.Region)
}

// TestBedrockStatusHandler_EnabledButNotYetSeeded pins the deliberate
// "can legitimately disagree for one restart cycle" behavior documented
// on BedrockStatusResponse.CredentialSeeded: flipping the flag to true
// does not retroactively seed the row — ensureBedrockCredential only
// runs that reconciliation at API startup today (see the field's doc
// comment). A caller must poll CredentialSeeded, not infer it from
// Enabled.
func TestBedrockStatusHandler_EnabledButNotYetSeeded(t *testing.T) {
	h := NewBedrockStatusHandler(
		&fakeBedrockCredentialReader{row: nil},
		&fakeBedrockSettingsReader{values: map[string]bool{"credentials.bedrockEnabled": true}},
		"",
	)
	w := performBedrockStatusGet(h)
	require.Equal(t, http.StatusOK, w.Code)

	var resp BedrockStatusResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	assert.True(t, resp.Enabled)
	assert.False(t, resp.CredentialSeeded, "Enabled=true must not imply CredentialSeeded=true before the next seed runs")
}

// TestBedrockStatusHandler_SettingsReadError_FailsOpenToDisabled mirrors
// SettingsHandler.GetAdminSettings' graceful-degradation posture: a
// settings-store error must not 500 the whole status read, it should
// just report the schema default (false) for Enabled.
func TestBedrockStatusHandler_SettingsReadError_FailsOpenToDisabled(t *testing.T) {
	h := NewBedrockStatusHandler(
		&fakeBedrockCredentialReader{row: nil},
		&fakeBedrockSettingsReader{err: assertErr{}},
		"",
	)
	w := performBedrockStatusGet(h)
	require.Equal(t, http.StatusOK, w.Code)

	var resp BedrockStatusResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	assert.False(t, resp.Enabled)
}

// TestBedrockStatusHandler_CredentialReadError_ReportsNotSeeded mirrors
// Get/List's existing "nil row is not an error" convention: a lookup
// error must not 500 the whole status read, it should just report
// CredentialSeeded=false.
func TestBedrockStatusHandler_CredentialReadError_ReportsNotSeeded(t *testing.T) {
	h := NewBedrockStatusHandler(
		&fakeBedrockCredentialReader{err: assertErr{}},
		&fakeBedrockSettingsReader{values: map[string]bool{"credentials.bedrockEnabled": true}},
		"",
	)
	w := performBedrockStatusGet(h)
	require.Equal(t, http.StatusOK, w.Code)

	var resp BedrockStatusResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	assert.False(t, resp.CredentialSeeded)
}

// TestBedrockStatusHandler_NilDeps_DoesNotPanic covers the
// RouterConfig-optional wiring path: a handler constructed with nil
// store/settingsSvc (matching how NewBedrockStatusHandler is called
// when either dependency is unavailable) must still answer 200 with
// zero values, never panic.
func TestBedrockStatusHandler_NilDeps_DoesNotPanic(t *testing.T) {
	h := NewBedrockStatusHandler(nil, nil, "")
	w := performBedrockStatusGet(h)
	require.Equal(t, http.StatusOK, w.Code)

	var resp BedrockStatusResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	assert.False(t, resp.Enabled)
	assert.False(t, resp.CredentialSeeded)
}

// TestPin_BedrockStatusHandler_SlugMatchesSeeder pins
// bedrockCredentialSlug (this file's read-side duplicate) against the
// literal value api/internal/app/secrets_adapters.go's
// bedrockProviderSlug and pkg/secrets/pg_credential_store.go's
// bedrockCredentialSlug both use, per this file's header comment: this
// is a read-only consumer, and it must never independently drift from
// the real write-side identity. If this test ever fails, the fix is to
// update THIS constant to match the seeder, never the other way
// around — "amazon-bedrock" is load-bearing (both harnesses dispatch
// their native Bedrock provider only when the provider-map key matches
// this exact literal; see ensureBedrockCredential's doc comment).
func TestPin_BedrockStatusHandler_SlugMatchesSeeder(t *testing.T) {
	assert.Equal(t, "amazon-bedrock", bedrockCredentialSlug)
}

// TestPin_BedrockStatusHandler_SettingKeyMatchesSeeder is the same pin
// for bedrockEnabledSettingKey against
// pkg/settings/schema.go's "credentials.bedrockEnabled" key and
// api/internal/app/secrets_adapters.go's identically-named constant.
func TestPin_BedrockStatusHandler_SettingKeyMatchesSeeder(t *testing.T) {
	assert.Equal(t, "credentials.bedrockEnabled", bedrockEnabledSettingKey)
}

// TestPin_BedrockStatusHandler_DefaultRegionMatchesSeeder is the same
// pin for bedrockDefaultRegionForStatus against
// api/internal/app/secrets_adapters.go's bedrockDefaultRegion constant.
func TestPin_BedrockStatusHandler_DefaultRegionMatchesSeeder(t *testing.T) {
	assert.Equal(t, "us-west-2", bedrockDefaultRegionForStatus)
}

// assertErr is a trivial non-nil error for tests that only need "an
// error happened", not a specific message.
type assertErr struct{}

func (assertErr) Error() string { return "boom" }

// --- GetBedrockCandidateModels (this task, 2026-12-23) ---

// fakeOrgPolicyModelsReader implements orgPolicyModelsReader for testing.
type fakeOrgPolicyModelsReader struct {
	byOrg map[string][]*types.OrgPolicy
	err   error
}

func (f *fakeOrgPolicyModelsReader) GetOrgPolicies(_ context.Context, orgID string) ([]*types.OrgPolicy, error) {
	if f.err != nil {
		return nil, f.err
	}
	return f.byOrg[orgID], nil
}

func performGetBedrockCandidateModels(h *BedrockStatusHandler, orgID string) *httptest.ResponseRecorder {
	gin.SetMode(gin.TestMode)
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodGet, "/api/v1/orgs/"+orgID+"/policies/bedrock-models", nil)
	c.Params = gin.Params{{Key: "id", Value: orgID}}
	h.GetBedrockCandidateModels(c)
	return w
}

func TestBedrockCandidateModels_Unrestricted_NoPolicySet(t *testing.T) {
	h := NewBedrockStatusHandler(nil, nil, "")
	h.SetBedrockModelSource(func() []string { return fakeBedrockInvokeModelIDs })
	h.SetOrgPolicyReader(&fakeOrgPolicyModelsReader{byOrg: map[string][]*types.OrgPolicy{}})

	w := performGetBedrockCandidateModels(h, "org-1")
	require.Equal(t, http.StatusOK, w.Code)

	var resp BedrockCandidateModelsResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	assert.Equal(t, fakeBedrockInvokeModelIDs, resp.Candidates)
	assert.Nil(t, resp.AllowedSubset)
	assert.False(t, resp.Restricted)
}

func TestBedrockCandidateModels_Restricted_PolicySet(t *testing.T) {
	h := NewBedrockStatusHandler(nil, nil, "")
	h.SetBedrockModelSource(func() []string { return fakeBedrockInvokeModelIDs })
	h.SetOrgPolicyReader(&fakeOrgPolicyModelsReader{byOrg: map[string][]*types.OrgPolicy{
		"org-1": {
			{OrgID: "org-1", Key: types.PolicyAllowedModels, Value: json.RawMessage(`["us.anthropic.claude-sonnet-5-5"]`)},
		},
	}})

	w := performGetBedrockCandidateModels(h, "org-1")
	require.Equal(t, http.StatusOK, w.Code)

	var resp BedrockCandidateModelsResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	require.NotNil(t, resp.AllowedSubset)
	assert.Equal(t, []string{"us.anthropic.claude-sonnet-5-5"}, *resp.AllowedSubset)
	assert.True(t, resp.Restricted)
}

func TestBedrockCandidateModels_EmptyAllowlist_RestrictedToNothing(t *testing.T) {
	h := NewBedrockStatusHandler(nil, nil, "")
	h.SetBedrockModelSource(func() []string { return fakeBedrockInvokeModelIDs })
	h.SetOrgPolicyReader(&fakeOrgPolicyModelsReader{byOrg: map[string][]*types.OrgPolicy{
		"org-1": {
			{OrgID: "org-1", Key: types.PolicyAllowedModels, Value: json.RawMessage(`[]`)},
		},
	}})

	w := performGetBedrockCandidateModels(h, "org-1")
	require.Equal(t, http.StatusOK, w.Code)

	var resp BedrockCandidateModelsResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	require.NotNil(t, resp.AllowedSubset)
	assert.Empty(t, *resp.AllowedSubset)
	assert.True(t, resp.Restricted, "org explicitly disabled all models — must read as restricted, not unrestricted")
}

func TestBedrockCandidateModels_NilDeps_DoesNotPanic(t *testing.T) {
	h := NewBedrockStatusHandler(nil, nil, "")
	w := performGetBedrockCandidateModels(h, "org-1")
	require.Equal(t, http.StatusOK, w.Code)

	var resp BedrockCandidateModelsResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	assert.NotNil(t, resp.Candidates)
	assert.Empty(t, resp.Candidates)
	assert.Nil(t, resp.AllowedSubset)
}

func TestBedrockCandidateModels_OrgPolicyReadError_FailsOpenToUnrestricted(t *testing.T) {
	h := NewBedrockStatusHandler(nil, nil, "")
	h.SetBedrockModelSource(func() []string { return fakeBedrockInvokeModelIDs })
	h.SetOrgPolicyReader(&fakeOrgPolicyModelsReader{err: assertErr{}})

	w := performGetBedrockCandidateModels(h, "org-1")
	require.Equal(t, http.StatusOK, w.Code, "an org-policy lookup error must not fail the whole candidate-list read")

	var resp BedrockCandidateModelsResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	assert.Equal(t, fakeBedrockInvokeModelIDs, resp.Candidates)
	assert.Nil(t, resp.AllowedSubset)
}
