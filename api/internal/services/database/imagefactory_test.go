// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package database

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/api/internal/imagefactory"
)

// newMockService creates a *Service with a sqlmock DB for store unit tests.
// Uses the default regex query matcher (QueryMatcherRegexp) so test cases
// match on a substring/pattern rather than the exact SQL string — keeps the
// tests robust against cosmetic SQL changes (whitespace, column reordering)
// while still asserting the right statement ran.
func newMockService(t *testing.T) (*Service, sqlmock.Sqlmock) {
	t.Helper()
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	return &Service{DB: db}, mock
}

// qAny is a regex that matches any query. Use for store methods whose exact
// SQL the test doesn't care about — it only cares about the args and the
// returned rows.
const qAny = `.+`

func mustJSON(t *testing.T, v interface{}) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	require.NoError(t, err)
	return b
}

// ── Platform config ─────────────────────────────────────────────────────

func TestGetPlatformConfig(t *testing.T) {
	t.Parallel()
	svc, mock := newMockService(t)
	rows := sqlmock.NewRows([]string{"architectures"}).AddRow(`{linux/amd64,linux/arm64}`)
	mock.ExpectQuery(`SELECT architectures FROM image_factory_platform_config WHERE id = 1`).
		WillReturnRows(rows)
	pc, err := svc.GetPlatformConfig(context.Background())
	require.NoError(t, err)
	assert.Equal(t, []string{"linux/amd64", "linux/arm64"}, pc.Architectures)
}

func TestSetPlatformConfig(t *testing.T) {
	t.Parallel()
	svc, mock := newMockService(t)
	mock.ExpectExec(qAny).
		WithArgs(sqlmock.AnyArg()).
		WillReturnResult(sqlmock.NewResult(0, 1))
	err := svc.SetPlatformConfig(context.Background(),
		imagefactory.PlatformConfig{Architectures: []string{"linux/amd64"}})
	require.NoError(t, err)
}

// ── Bases ───────────────────────────────────────────────────────────────

func TestGetBase_NotFound(t *testing.T) {
	t.Parallel()
	svc, mock := newMockService(t)
	mock.ExpectQuery(qAny).WillReturnError(sql.ErrNoRows)
	_, err := svc.GetBase(context.Background(), "ghost", "0.0.0")
	assert.ErrorIs(t, err, ErrNotFound)
}

func TestListBases(t *testing.T) {
	t.Parallel()
	svc, mock := newMockService(t)
	rows := sqlmock.NewRows([]string{"name", "version", "image", "tag", "digest", "is_default"}).
		AddRow("bookworm", "0.6.0", "img", "0.6.0", "", true).
		AddRow("trixie", "0.1.0", "img2", "", "sha256:abc", false)
	mock.ExpectQuery(qAny).WillReturnRows(rows)
	bases, err := svc.ListBases(context.Background())
	require.NoError(t, err)
	assert.Len(t, bases, 2)
	assert.Equal(t, "bookworm", bases[0].Name)
	assert.True(t, bases[0].IsDefault)
}

// ── Extensions ──────────────────────────────────────────────────────────

func TestGetExtension_Happy(t *testing.T) {
	t.Parallel()
	svc, mock := newMockService(t)
	rows := sqlmock.NewRows([]string{"id", "type", "value", "file_spec", "supported_bases", "retired", "review_requested", "description"}).
		AddRow("ffmpeg", "apt", "ffmpeg", nil, "{bookworm,trixie}", false, false, "FFmpeg")
	mock.ExpectQuery(qAny).WillReturnRows(rows)
	ext, err := svc.GetExtension(context.Background(), "ffmpeg")
	require.NoError(t, err)
	assert.Equal(t, "ffmpeg", ext.ID)
	assert.Equal(t, imagefactory.ExtensionTypeApt, ext.Type)
	assert.False(t, ext.Retired)
}

func TestPublishExtension_WithFileSpec(t *testing.T) {
	t.Parallel()
	svc, mock := newMockService(t)
	mock.ExpectExec(qAny).
		WithArgs("motd", "file", "hi\n", sqlmock.AnyArg(), sqlmock.AnyArg(), false, false, "").
		WillReturnResult(sqlmock.NewResult(0, 1))
	err := svc.PublishExtension(context.Background(), imagefactory.Extension{
		ID:             "motd",
		Type:           imagefactory.ExtensionTypeFile,
		Value:          "hi\n",
		FileSpec:       &imagefactory.FileSpec{Path: "/etc/motd"},
		SupportedBases: []string{"bookworm"},
	})
	require.NoError(t, err)
}

// ── Known failures ──────────────────────────────────────────────────────

func TestGetKnownFailure_NotFound(t *testing.T) {
	t.Parallel()
	svc, mock := newMockService(t)
	mock.ExpectQuery(qAny).WillReturnError(sql.ErrNoRows)
	_, err := svc.GetKnownFailure(context.Background(), "s-abc", "bookworm")
	assert.ErrorIs(t, err, ErrNotFound)
}

func TestRecordKnownFailure_Upsert(t *testing.T) {
	t.Parallel()
	svc, mock := newMockService(t)
	mock.ExpectExec(qAny).
		WillReturnResult(sqlmock.NewResult(0, 1))
	err := svc.RecordKnownFailure(context.Background(), imagefactory.KnownFailure{
		SelectionHash: "s-abc",
		Selection:     imagefactory.Selection{"ffmpeg"},
		BaseName:      "bookworm",
		Explanation:   "apt fetch failed",
		Retriable:     true,
	})
	require.NoError(t, err)
}

func TestDeleteKnownFailure_NotFound(t *testing.T) {
	t.Parallel()
	svc, mock := newMockService(t)
	mock.ExpectExec(qAny).WillReturnResult(sqlmock.NewResult(0, 0))
	err := svc.DeleteKnownFailure(context.Background(), "s-ghost", "bookworm")
	assert.ErrorIs(t, err, ErrNotFound)
}

// ── Configs ─────────────────────────────────────────────────────────────

func TestCreateConfig(t *testing.T) {
	t.Parallel()
	svc, mock := newMockService(t)
	ownerID := "user-1"
	rv := imagefactory.ResolvedValues{
		"ffmpeg": {Type: imagefactory.ExtensionTypeApt, Value: "ffmpeg"},
	}
	mock.ExpectQuery(qAny).
		WithArgs("s-hash", "ml-stack", sqlmock.AnyArg(), sqlmock.AnyArg(),
			"bookworm", "0.6.0", "member", ownerID, nil, "building").
		WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow("cfg-1"))
	cfg := imagefactory.Config{
		Hash:           "s-hash",
		Name:           "ml-stack",
		Selection:      imagefactory.Selection{"ffmpeg"},
		ResolvedValues: rv,
		BaseName:       "bookworm",
		BaseVersion:    "0.6.0",
		Scope:          imagefactory.ScopeMember,
		OwnerID:        &ownerID,
		Status:         imagefactory.StatusBuilding,
	}
	require.NoError(t, svc.CreateConfig(context.Background(), &cfg))
}

func TestGetConfig_NotFound(t *testing.T) {
	t.Parallel()
	svc, mock := newMockService(t)
	mock.ExpectQuery(qAny).WillReturnError(sql.ErrNoRows)
	_, err := svc.GetConfig(context.Background(), "cfg-ghost")
	assert.ErrorIs(t, err, ErrNotFound)
}

func TestListVisibleConfigs(t *testing.T) {
	t.Parallel()
	svc, mock := newMockService(t)
	rvJSON := mustJSON(t, imagefactory.ResolvedValues{})
	rows := sqlmock.NewRows(configColumnsForTest()).
		AddRow("cfg-1", "s-a", "my-cfg", "{ffmpeg}", rvJSON,
			"bookworm", "0.6.0", "member", "user-1", nil, "ready").
		AddRow("cfg-2", "s-b", "platform-cfg", "{python313}", rvJSON,
			"bookworm", "0.6.0", "platform", nil, nil, "ready")
	mock.ExpectQuery(qAny).
		WithArgs("user-1", nil).
		WillReturnRows(rows)
	cfgs, err := svc.ListVisibleConfigs(context.Background(), strPtr("user-1"), nil)
	require.NoError(t, err)
	assert.Len(t, cfgs, 2)
	assert.Equal(t, "my-cfg", cfgs[0].Name)
	assert.NotNil(t, cfgs[0].OwnerID)
	assert.Nil(t, cfgs[1].OwnerID)
}

// ── Builds ──────────────────────────────────────────────────────────────

func TestCreateBuild(t *testing.T) {
	t.Parallel()
	svc, mock := newMockService(t)
	rv := imagefactory.ResolvedValues{}
	ghRun := int64(12345)
	mock.ExpectQuery(qAny).
		WithArgs("cfg-1", "s-hash", "bookworm", "0.6.0", sqlmock.AnyArg(),
			sqlmock.AnyArg(), "dispatched", &ghRun, "tok-abc", nil).
		WillReturnRows(sqlmock.NewRows([]string{"id", "started_at"}).
			AddRow("build-1", time.Now()))
	err := svc.CreateBuild(context.Background(), &imagefactory.Build{
		ConfigID:       "cfg-1",
		Hash:           "s-hash",
		BaseName:       "bookworm",
		BaseVersion:    "0.6.0",
		ResolvedValues: rv,
		Architectures:  []string{"linux/amd64"},
		Status:         imagefactory.BuildDispatched,
		GHRunID:        &ghRun,
		CallbackToken:  "tok-abc",
	})
	require.NoError(t, err)
}

// GetInFlightOrSuccessfulBuild is the coalescing probe — the most security/
// cost-critical store method. Verify all three branches.
func TestGetInFlightOrSuccessfulBuild_PrefersSucceededOverDispatched(t *testing.T) {
	t.Parallel()
	svc, mock := newMockService(t)
	rvJSON := mustJSON(t, imagefactory.ResolvedValues{})
	mock.ExpectQuery(qAny).
		WillReturnRows(sqlmock.NewRows(buildColumnsForTest()).
			AddRow("b-1", "cfg-1", "s-hash", "bookworm", "0.6.0", rvJSON,
				"{linux/amd64}", "ghcr.io/ws:s-hash-0.6.0", "sha256:ok",
				"succeeded", nil, nil, nil, nil, nil, time.Now(), time.Now(), "member", nil,
				"github-runner", nil, nil, nil, nil, nil, 0, nil))
	build, err := svc.GetInFlightOrSuccessfulBuild(context.Background(), "s-hash", "0.6.0")
	require.NoError(t, err)
	require.NotNil(t, build)
	assert.Equal(t, imagefactory.BuildSucceeded, build.Status)
	assert.Equal(t, "ghcr.io/ws:s-hash-0.6.0", build.ImageRef)
	// Verify billing attribution fields scan correctly (design/0047 Q1).
	assert.Equal(t, imagefactory.ScopeMember, build.Scope)
	assert.Nil(t, build.OrgID)
}

func TestGetInFlightOrSuccessfulBuild_ReturnsDispatchedIfNoSucceeded(t *testing.T) {
	t.Parallel()
	svc, mock := newMockService(t)
	rvJSON := mustJSON(t, imagefactory.ResolvedValues{})
	ghRun := int64(99)
	mock.ExpectQuery(qAny).
		WillReturnRows(sqlmock.NewRows(buildColumnsForTest()).
			AddRow("b-2", "cfg-1", "s-hash", "bookworm", "0.6.0", rvJSON,
				"{linux/amd64}", nil, nil,
				"dispatched", ghRun, "tok", nil, nil, nil, time.Now(), nil, "member", nil,
				"github-runner", "99", nil, nil, nil, nil, 0, nil))
	build, err := svc.GetInFlightOrSuccessfulBuild(context.Background(), "s-hash", "0.6.0")
	require.NoError(t, err)
	require.NotNil(t, build)
	assert.Equal(t, imagefactory.BuildDispatched, build.Status)
	assert.Equal(t, "github-runner", build.Provider, "000071 provider column scans")
	assert.Equal(t, "99", build.ProviderRef, "000071 provider_ref column scans")
	assert.Nil(t, build.DeadlineAt, "NULL deadline_at scans as nil")
	assert.Equal(t, imagefactory.ScopeMember, build.Scope)
	assert.Nil(t, build.OrgID)
}

func TestGetInFlightOrSuccessfulBuild_ReturnsNilWhenNone(t *testing.T) {
	t.Parallel()
	svc, mock := newMockService(t)
	mock.ExpectQuery(qAny).WillReturnError(sql.ErrNoRows)
	build, err := svc.GetInFlightOrSuccessfulBuild(context.Background(), "s-hash", "0.6.0")
	require.NoError(t, err, "no rows is not an error — it's a cache miss")
	assert.Nil(t, build)
}

func TestMarkBuildSucceeded(t *testing.T) {
	t.Parallel()
	svc, mock := newMockService(t)
	mock.ExpectExec(qAny).
		WithArgs("ghcr.io/ws:s-1", "sha256:abc", "build-1").
		WillReturnResult(sqlmock.NewResult(0, 1))
	err := svc.MarkBuildSucceeded(context.Background(), "build-1", "ghcr.io/ws:s-1", "sha256:abc")
	require.NoError(t, err)
}

func TestMarkBuildFailed(t *testing.T) {
	t.Parallel()
	svc, mock := newMockService(t)
	mock.ExpectExec(qAny).
		WithArgs("apt: 404", "package not found", "build-1").
		WillReturnResult(sqlmock.NewResult(0, 1))
	err := svc.MarkBuildFailed(context.Background(), "build-1", "apt: 404", "package not found")
	require.NoError(t, err)
}

func TestGetBuildByGHRunID_NotFound(t *testing.T) {
	t.Parallel()
	svc, mock := newMockService(t)
	mock.ExpectQuery(qAny).WillReturnError(sql.ErrNoRows)
	_, err := svc.GetBuildByGHRunID(context.Background(), 999)
	assert.ErrorIs(t, err, ErrNotFound)
}

// ── ResolveHash ─────────────────────────────────────────────────────────

func TestResolveHash_AggregatesVersionsAndRecoversSelection(t *testing.T) {
	t.Parallel()
	svc, mock := newMockService(t)
	rvJSON := mustJSON(t, imagefactory.ResolvedValues{
		"ffmpeg":      {Type: "apt", Value: "ffmpeg"},
		"python-3.13": {Type: "mise", Value: "python@3.13"},
	})
	rows := sqlmock.NewRows([]string{"base_name", "base_version", "resolved_values"}).
		AddRow("bookworm", "0.21.2", rvJSON).
		AddRow("bookworm", "0.23.0", rvJSON)
	mock.ExpectQuery(qAny).WithArgs("s-abc123def4567890").WillReturnRows(rows)

	res, err := svc.ResolveHash(context.Background(), "s-abc123def4567890")
	require.NoError(t, err)
	assert.Equal(t, "s-abc123def4567890", res.Hash)
	assert.Equal(t, "bookworm", res.BaseName)
	assert.Equal(t, imagefactory.Selection{"ffmpeg", "python-3.13"}, res.Selection)
	// Newest first, regardless of row order.
	assert.Equal(t, []string{"0.23.0", "0.21.2"}, res.Versions)
}

func TestResolveHash_DedupesVersions(t *testing.T) {
	t.Parallel()
	svc, mock := newMockService(t)
	rvJSON := mustJSON(t, imagefactory.ResolvedValues{"ffmpeg": {Type: "apt", Value: "ffmpeg"}})
	rows := sqlmock.NewRows([]string{"base_name", "base_version", "resolved_values"}).
		AddRow("bookworm", "0.23.0", rvJSON).
		AddRow("bookworm", "0.23.0", rvJSON)
	mock.ExpectQuery(qAny).WithArgs("s-abc123def4567890").WillReturnRows(rows)

	res, err := svc.ResolveHash(context.Background(), "s-abc123def4567890")
	require.NoError(t, err)
	assert.Equal(t, []string{"0.23.0"}, res.Versions)
}

func TestResolveHash_NotFound(t *testing.T) {
	t.Parallel()
	svc, mock := newMockService(t)
	mock.ExpectQuery(qAny).WithArgs("s-abc123def4567890").
		WillReturnRows(sqlmock.NewRows([]string{"base_name", "base_version", "resolved_values"}))
	_, err := svc.ResolveHash(context.Background(), "s-abc123def4567890")
	assert.ErrorIs(t, err, ErrNotFound)
}

func TestResolveHash_QueryError(t *testing.T) {
	t.Parallel()
	svc, mock := newMockService(t)
	mock.ExpectQuery(qAny).WithArgs("s-abc123def4567890").WillReturnError(errors.New("db down"))
	_, err := svc.ResolveHash(context.Background(), "s-abc123def4567890")
	require.Error(t, err)
}

func TestResolveHash_CorruptResolvedValues(t *testing.T) {
	t.Parallel()
	svc, mock := newMockService(t)
	rows := sqlmock.NewRows([]string{"base_name", "base_version", "resolved_values"}).
		AddRow("bookworm", "0.23.0", []byte(`{not json`))
	mock.ExpectQuery(qAny).WithArgs("s-abc123def4567890").WillReturnRows(rows)
	_, err := svc.ResolveHash(context.Background(), "s-abc123def4567890")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "unmarshal resolved_values")
}

func TestListRejectedConfigsForFailure(t *testing.T) {
	t.Parallel()
	svc, mock := newMockService(t)
	rvJSON := mustJSON(t, imagefactory.ResolvedValues{})
	rows := sqlmock.NewRows(configColumnsForTest()).
		AddRow("cfg-1", "s-abc", "ml-stack", "{ffmpeg}", rvJSON,
			"bookworm", "0.6.0", "member", "user-1", nil, "rejected")
	mock.ExpectQuery(qAny).
		WithArgs("s-abc", "bookworm").
		WillReturnRows(rows)
	cfgs, err := svc.ListRejectedConfigsForFailure(context.Background(), "s-abc", "bookworm")
	require.NoError(t, err)
	assert.Len(t, cfgs, 1)
	assert.Equal(t, imagefactory.StatusRejected, cfgs[0].Status)
}

// ── helpers ─────────────────────────────────────────────────────────────

// strPtr lives in pg_org_store_test.go (same package).

// launchConfigColumnsForTest returns the config columns + the extra
// image_ref column that GetLaunchableConfigByHash's JOIN produces.
func launchConfigColumnsForTest() []string {
	return append(configColumnsForTest(), "image_ref")
}

func TestGetLaunchableConfigByHash_Success(t *testing.T) {
	t.Parallel()
	svc, mock := newMockService(t)
	rvJSON := mustJSON(t, imagefactory.ResolvedValues{})
	rows := sqlmock.NewRows(launchConfigColumnsForTest()).
		AddRow("cfg-1", "s-ready", "My Config", "{ffmpeg,python-3.12}", rvJSON,
			"bookworm", "0.6.0", "member", "11111111-1111-1111-1111-111111111111", nil, "ready",
			"ghcr.io/lenaxia/ws:s-ready-0.6.0")
	mock.ExpectQuery(qAny).
		WithArgs("s-ready", "member", "11111111-1111-1111-1111-111111111111").
		WillReturnRows(rows)

	cfg, imageRef, err := svc.GetLaunchableConfigByHash(context.Background(), "s-ready", imagefactory.ScopeMember, strPtr("11111111-1111-1111-1111-111111111111"), nil)
	require.NoError(t, err)
	assert.Equal(t, "cfg-1", cfg.ID)
	assert.Equal(t, imagefactory.StatusReady, cfg.Status)
	assert.Equal(t, "ghcr.io/lenaxia/ws:s-ready-0.6.0", imageRef)
	assert.Equal(t, []string{"ffmpeg", "python-3.12"}, []string(cfg.Selection))
}

func TestGetLaunchableConfigByHash_NotFound(t *testing.T) {
	t.Parallel()
	svc, mock := newMockService(t)
	mock.ExpectQuery(qAny).
		WithArgs("s-ghost", "member", "11111111-1111-1111-1111-111111111111").
		WillReturnError(sql.ErrNoRows)

	_, _, err := svc.GetLaunchableConfigByHash(context.Background(), "s-ghost", imagefactory.ScopeMember, strPtr("11111111-1111-1111-1111-111111111111"), nil)
	assert.ErrorIs(t, err, ErrNotFound)
}

func TestGetLaunchableConfigByHash_PlatformScope(t *testing.T) {
	t.Parallel()
	svc, mock := newMockService(t)
	rvJSON := mustJSON(t, imagefactory.ResolvedValues{})
	rows := sqlmock.NewRows(launchConfigColumnsForTest()).
		AddRow("cfg-plat", "s-plat", "Platform Default", "{python-3.12}", rvJSON,
			"bookworm", "0.6.0", "platform", nil, nil, "ready",
			"ghcr.io/lenaxia/ws:s-plat-0.6.0")
	mock.ExpectQuery(qAny).
		WithArgs("s-plat", "platform").
		WillReturnRows(rows)

	cfg, imageRef, err := svc.GetLaunchableConfigByHash(context.Background(), "s-plat", imagefactory.ScopePlatform, nil, nil)
	require.NoError(t, err)
	assert.Equal(t, "platform", string(cfg.Scope))
	assert.Equal(t, "ghcr.io/lenaxia/ws:s-plat-0.6.0", imageRef)
}

func TestGetLaunchableConfigByHash_InvalidOwnerUUID(t *testing.T) {
	t.Parallel()
	svc, _ := newMockService(t)

	_, _, err := svc.GetLaunchableConfigByHash(context.Background(), "s-ready", imagefactory.ScopeMember, strPtr("not-a-uuid"), nil)
	assert.ErrorIs(t, err, ErrNotFound)
}

func TestGetLaunchableConfigByHash_InvalidOrgUUID(t *testing.T) {
	t.Parallel()
	svc, _ := newMockService(t)

	_, _, err := svc.GetLaunchableConfigByHash(context.Background(), "s-ready", imagefactory.ScopeOrg, nil, strPtr("not-a-uuid"))
	assert.ErrorIs(t, err, ErrNotFound)
}

func configColumnsForTest() []string { return splitCols(configColumns) }
func buildColumnsForTest() []string  { return splitCols(buildColumns) }

func splitCols(commaCols string) []string {
	parts := strings.Split(commaCols, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}

// ── Transactional method tests (atomicity verification) ─────────────────

func TestCreateConfigAndBuild_AtomicBeginInsertInsertCommit(t *testing.T) {
	t.Parallel()
	svc, mock := newMockService(t)
	ctx := context.Background()

	mock.ExpectBegin()
	mock.ExpectQuery(`INSERT INTO image_factory_configs`).
		WithArgs("s-hash", "cfg-name", sqlmock.AnyArg(), sqlmock.AnyArg(),
			"bookworm", "0.6.0", "member", sqlmock.AnyArg(), nil, "building").
		WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow("cfg-uuid"))
	mock.ExpectExec(`INSERT INTO image_factory_builds`).
		WithArgs("build-uuid", "cfg-uuid", "s-hash", "bookworm", "0.6.0",
			sqlmock.AnyArg(), sqlmock.AnyArg(),
			"dispatched", sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg(),
			"member", nil, "", "", "", nil, nil).
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectCommit()

	ownerID := "user-1"
	cfg := imagefactory.Config{
		Hash: "s-hash", Name: "cfg-name",
		Selection:      imagefactory.Selection{"ffmpeg"},
		ResolvedValues: imagefactory.ResolvedValues{"ffmpeg": {Type: imagefactory.ExtensionTypeApt, Value: "ffmpeg"}},
		BaseName:       "bookworm", BaseVersion: "0.6.0",
		Scope: imagefactory.ScopeMember, OwnerID: &ownerID,
		Status: imagefactory.StatusBuilding,
	}
	build := imagefactory.Build{
		ID: "build-uuid", Hash: "s-hash",
		BaseName: "bookworm", BaseVersion: "0.6.0",
		ResolvedValues: cfg.ResolvedValues,
		Architectures:  []string{"linux/amd64"},
		Status:         imagefactory.BuildDispatched,
		Scope:          imagefactory.ScopeMember,
		OrgID:          nil,
	}
	err := svc.CreateConfigAndBuild(ctx, &cfg, &build)
	require.NoError(t, err)
	assert.Equal(t, "cfg-uuid", cfg.ID, "config ID populated from RETURNING")
	assert.Equal(t, "cfg-uuid", build.ConfigID, "build.ConfigID wired to cfg.ID")
}

// TestCreateConfigAndBuild_OrgScopeWritesBillingFields verifies the INSERT
// for the builds table includes the org scope + org_id billing columns.
func TestCreateConfigAndBuild_OrgScopeWritesBillingFields(t *testing.T) {
	t.Parallel()
	svc, mock := newMockService(t)
	ctx := context.Background()

	orgID := "org-billing-1"
	mock.ExpectBegin()
	mock.ExpectQuery(`INSERT INTO image_factory_configs`).
		WithArgs("s-hash", "org-cfg", sqlmock.AnyArg(), sqlmock.AnyArg(),
			"bookworm", "0.6.0", "org", nil, orgID, "building").
		WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow("cfg-uuid"))
	// The ExpectExec WithArgs verifies scope ($12) and org_id ($13) are
	// passed to the INSERT in the correct position.
	mock.ExpectExec(`INSERT INTO image_factory_builds`).
		WithArgs("build-uuid", "cfg-uuid", "s-hash", "bookworm", "0.6.0",
			sqlmock.AnyArg(), sqlmock.AnyArg(),
			"dispatched", sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg(),
			"org", orgID, "", "", "", nil, nil).
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectCommit()

	cfg := imagefactory.Config{
		Hash: "s-hash", Name: "org-cfg",
		Selection:      imagefactory.Selection{"ffmpeg"},
		ResolvedValues: imagefactory.ResolvedValues{"ffmpeg": {Type: imagefactory.ExtensionTypeApt, Value: "ffmpeg"}},
		BaseName:       "bookworm", BaseVersion: "0.6.0",
		Scope: imagefactory.ScopeOrg, OrgID: &orgID,
		Status: imagefactory.StatusBuilding,
	}
	build := imagefactory.Build{
		ID: "build-uuid", Hash: "s-hash",
		BaseName: "bookworm", BaseVersion: "0.6.0",
		ResolvedValues: cfg.ResolvedValues,
		Architectures:  []string{"linux/amd64"},
		Status:         imagefactory.BuildDispatched,
		Scope:          imagefactory.ScopeOrg,
		OrgID:          &orgID,
	}
	err := svc.CreateConfigAndBuild(ctx, &cfg, &build)
	require.NoError(t, err)
}

func TestTransitionBuildSucceeded_AtomicUpdateUpdateCommit(t *testing.T) {
	t.Parallel()
	svc, mock := newMockService(t)
	ctx := context.Background()

	mock.ExpectBegin()
	mock.ExpectExec(`UPDATE image_factory_builds SET status = 'succeeded'`).
		WithArgs("ghcr.io/ws:s-1-0.6.0", "sha256:ok", "b-1").
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec(`UPDATE image_factory_configs SET status = 'ready'`).
		WithArgs("c-1").
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectCommit()

	err := svc.TransitionBuildSucceeded(ctx, "b-1", "c-1", "ghcr.io/ws:s-1-0.6.0", "sha256:ok")
	require.NoError(t, err)
}

func TestTransitionBuildFailed_AtomicUpdateInsertUpdateCommit(t *testing.T) {
	t.Parallel()
	svc, mock := newMockService(t)
	ctx := context.Background()

	kf := imagefactory.KnownFailure{
		SelectionHash: "s-fail",
		Selection:     imagefactory.Selection{"ffmpeg"},
		BaseName:      "bookworm",
		Explanation:   "apt: package not found",
		FailureReason: "E: Unable to locate package ffmpegx",
		Retriable:     true,
	}

	mock.ExpectBegin()
	mock.ExpectExec(`UPDATE image_factory_builds SET status = 'failed'`).
		WithArgs(kf.FailureReason, kf.Explanation, "b-1").
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec(`INSERT INTO image_factory_known_failures`).
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec(`UPDATE image_factory_configs SET status = 'rejected'`).
		WithArgs("c-1").
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectCommit()

	err := svc.TransitionBuildFailed(ctx, "b-1", "c-1", kf)
	require.NoError(t, err)
}

func TestCreateConfigAndBuild_RollbackOnError(t *testing.T) {
	t.Parallel()
	svc, mock := newMockService(t)
	ctx := context.Background()

	mock.ExpectBegin()
	mock.ExpectQuery(`INSERT INTO image_factory_configs`).
		WillReturnError(errors.New("constraint violation"))
	mock.ExpectRollback()

	cfg := imagefactory.Config{Hash: "s-x", Name: "x", ResolvedValues: imagefactory.ResolvedValues{}}
	build := imagefactory.Build{ID: "b-x"}
	err := svc.CreateConfigAndBuild(ctx, &cfg, &build)
	require.Error(t, err, "constraint violation must propagate")
}

func TestCreateConfigAndBuild_BuildInsertFailureRollsBack(t *testing.T) {
	t.Parallel()
	svc, mock := newMockService(t)
	ctx := context.Background()
	mock.ExpectBegin()
	mock.ExpectQuery(`INSERT INTO image_factory_configs`).
		WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow("cfg-ok"))
	mock.ExpectExec(`INSERT INTO image_factory_builds`).
		WillReturnError(errors.New("build insert failed"))
	mock.ExpectRollback()
	cfg := imagefactory.Config{Hash: "s-x", Name: "x", ResolvedValues: imagefactory.ResolvedValues{}}
	build := imagefactory.Build{ID: "b-x"}
	err := svc.CreateConfigAndBuild(ctx, &cfg, &build)
	require.Error(t, err)
}

func TestTransitionBuildSucceeded_RollbackOnError(t *testing.T) {
	t.Parallel()
	svc, mock := newMockService(t)
	ctx := context.Background()
	mock.ExpectBegin()
	mock.ExpectExec(`UPDATE image_factory_builds`).
		WillReturnError(errors.New("connection lost"))
	mock.ExpectRollback()
	err := svc.TransitionBuildSucceeded(ctx, "b-1", "c-1", "ref", "sha256:x")
	require.Error(t, err)
}

func TestTransitionBuildFailed_RollbackOnError(t *testing.T) {
	t.Parallel()
	svc, mock := newMockService(t)
	ctx := context.Background()
	mock.ExpectBegin()
	mock.ExpectExec(`UPDATE image_factory_builds`).
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec(`INSERT INTO image_factory_known_failures`).
		WillReturnError(errors.New("constraint"))
	mock.ExpectRollback()
	err := svc.TransitionBuildFailed(ctx, "b-1", "c-1", imagefactory.KnownFailure{
		SelectionHash: "s-x", Selection: imagefactory.Selection{"x"}, BaseName: "b",
	})
	require.Error(t, err)
}

func TestDeleteConfig_CascadesBuilds(t *testing.T) {
	t.Parallel()
	svc, mock := newMockService(t)
	ctx := context.Background()

	mock.ExpectBegin()
	mock.ExpectExec(`DELETE FROM image_factory_builds WHERE config_id = \$1`).
		WithArgs("cfg-1").
		WillReturnResult(sqlmock.NewResult(0, 2))
	mock.ExpectExec(`DELETE FROM image_factory_configs WHERE id = \$1`).
		WithArgs("cfg-1").
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectCommit()

	err := svc.DeleteConfig(ctx, "cfg-1")
	require.NoError(t, err)
}

func TestDeleteConfig_NotFound(t *testing.T) {
	t.Parallel()
	svc, mock := newMockService(t)

	mock.ExpectBegin()
	mock.ExpectExec(`DELETE FROM image_factory_builds WHERE config_id = \$1`).
		WithArgs("ghost").
		WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectExec(`DELETE FROM image_factory_configs WHERE id = \$1`).
		WithArgs("ghost").
		WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectRollback()

	err := svc.DeleteConfig(context.Background(), "ghost")
	assert.ErrorIs(t, err, ErrNotFound)
}

func TestRenameConfig_Success(t *testing.T) {
	t.Parallel()
	svc, mock := newMockService(t)

	mock.ExpectExec(`UPDATE image_factory_configs SET name = \$1`).
		WithArgs("New Name", "cfg-1").
		WillReturnResult(sqlmock.NewResult(0, 1))

	err := svc.RenameConfig(context.Background(), "cfg-1", "New Name")
	require.NoError(t, err)
}

func TestRenameConfig_NotFound(t *testing.T) {
	t.Parallel()
	svc, mock := newMockService(t)

	mock.ExpectExec(`UPDATE image_factory_configs SET name`).
		WithArgs("Name", "ghost").
		WillReturnResult(sqlmock.NewResult(0, 0))

	err := svc.RenameConfig(context.Background(), "ghost", "Name")
	assert.ErrorIs(t, err, ErrNotFound)
}

func TestRenameConfig_Conflict(t *testing.T) {
	t.Parallel()
	svc, mock := newMockService(t)

	// Simulate a pq unique violation (SQLSTATE 23505)
	pgErr := &pgconn.PgError{Code: "23505", Message: "duplicate key"}
	mock.ExpectExec(`UPDATE image_factory_configs SET name`).
		WithArgs("Dup", "cfg-1").
		WillReturnError(pgErr)

	err := svc.RenameConfig(context.Background(), "cfg-1", "Dup")
	assert.ErrorIs(t, err, ErrConflict)
}

// ── Guarded transitions (image-factory design §3.5 step 4, migration 000071) ──

// A guarded transition that matches zero rows (the build already left
// 'dispatched') rolls back with NO further statement — no config flip,
// no known_failure row — and returns ErrBuildNotOpen.
func TestTransitionBuildSucceeded_GuardLostRaceIsNoOp(t *testing.T) {
	t.Parallel()
	svc, mock := newMockService(t)
	mock.ExpectBegin()
	mock.ExpectExec(`UPDATE image_factory_builds SET status = 'succeeded'.*WHERE id = \$3 AND status = 'dispatched'`).
		WithArgs("ref", "sha256:x", "b-1").
		WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectRollback()
	err := svc.TransitionBuildSucceeded(context.Background(), "b-1", "c-1", "ref", "sha256:x")
	assert.ErrorIs(t, err, imagefactory.ErrBuildNotOpen)
	require.NoError(t, mock.ExpectationsWereMet(), "a lost race must not touch the config")
}

func TestTransitionBuildFailed_GuardLostRaceWritesNoKnownFailure(t *testing.T) {
	t.Parallel()
	svc, mock := newMockService(t)
	mock.ExpectBegin()
	mock.ExpectExec(`UPDATE image_factory_builds SET status = 'failed'.*failure_class = 'build'.*WHERE id = \$3 AND status = 'dispatched' AND verify_pending_since IS NULL`).
		WithArgs("reason", "expl", "b-1").
		WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectRollback()
	err := svc.TransitionBuildFailed(context.Background(), "b-1", "c-1", imagefactory.KnownFailure{
		SelectionHash: "s-x", Selection: imagefactory.Selection{"x"}, BaseName: "b",
		FailureReason: "reason", Explanation: "expl",
	})
	assert.ErrorIs(t, err, imagefactory.ErrBuildNotOpen)
	require.NoError(t, mock.ExpectationsWereMet(), "a lost race must not write a known_failure row")
}

// MarkBuildVerifyPending (story S3b) is the model's Observe(succeeded):
// one guarded UPDATE that sets verify_pending_since and schedules the
// reconciler's retry, only from a plain dispatched row.
func TestMarkBuildVerifyPending_GuardedAndSchedulesRetry(t *testing.T) {
	t.Parallel()
	svc, mock := newMockService(t)
	at := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	next := at.Add(30 * time.Second)
	mock.ExpectExec(`UPDATE image_factory_builds SET verify_pending_since = \$1, next_poll_at = \$2\s+WHERE id = \$3 AND status = 'dispatched' AND verify_pending_since IS NULL`).
		WithArgs(at, next, "b-1").
		WillReturnResult(sqlmock.NewResult(0, 1))
	require.NoError(t, svc.MarkBuildVerifyPending(context.Background(), "b-1", at, next))
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestMarkBuildVerifyPending_LostRaceIsErrBuildNotOpen(t *testing.T) {
	t.Parallel()
	svc, mock := newMockService(t)
	mock.ExpectExec(`UPDATE image_factory_builds SET verify_pending_since`).
		WillReturnResult(sqlmock.NewResult(0, 0))
	err := svc.MarkBuildVerifyPending(context.Background(), "b-1", time.Now(), time.Now())
	assert.ErrorIs(t, err, imagefactory.ErrBuildNotOpen, "already verifying or terminal: another observer won")
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestTransitionBuildFailedClass_NoKnownFailureRow(t *testing.T) {
	t.Parallel()
	svc, mock := newMockService(t)
	mock.ExpectBegin()
	mock.ExpectExec(`UPDATE image_factory_builds SET status = 'failed'.*failure_class = \$3.*WHERE id = \$4 AND status = 'dispatched'`).
		WithArgs("log", "fixed", "timeout", "b-1").
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec(`UPDATE image_factory_configs SET status = 'rejected'`).
		WithArgs("c-1").
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectCommit()
	require.NoError(t, svc.TransitionBuildFailedClass(context.Background(), "b-1", "c-1", "timeout", "log", "fixed"))
	require.NoError(t, mock.ExpectationsWereMet(), "no INSERT INTO image_factory_known_failures")
}

func TestTransitionBuildFailedClass_GuardLostRace(t *testing.T) {
	t.Parallel()
	svc, mock := newMockService(t)
	mock.ExpectBegin()
	mock.ExpectExec(`UPDATE image_factory_builds SET status = 'failed'`).
		WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectRollback()
	err := svc.TransitionBuildFailedClass(context.Background(), "b-1", "c-1", "infra", "", "fixed")
	assert.ErrorIs(t, err, imagefactory.ErrBuildNotOpen)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestTransitionBuildFailedClass_RejectsBuildClass(t *testing.T) {
	t.Parallel()
	svc, mock := newMockService(t)
	for _, class := range []string{"", "build"} {
		err := svc.TransitionBuildFailedClass(context.Background(), "b-1", "c-1", class, "", "")
		assert.Error(t, err, "class %q must go through TransitionBuildFailed (it records the known failure)", class)
	}
	require.NoError(t, mock.ExpectationsWereMet(), "no statement for a rejected class")
}

func TestClaimDueBuilds_SkipLockedLeaseAndScan(t *testing.T) {
	t.Parallel()
	svc, mock := newMockService(t)
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	deadline := now.Add(-time.Minute)
	rvJSON := mustJSON(t, imagefactory.ResolvedValues{})
	mock.ExpectQuery(`UPDATE image_factory_builds SET next_poll_at = .*FOR UPDATE SKIP LOCKED.*RETURNING`).
		WithArgs("fake", now, (2 * time.Minute).Seconds(), 100).
		WillReturnRows(sqlmock.NewRows(buildColumnsForTest()).
			AddRow("b-1", "cfg-1", "s-hash", "bookworm", "0.6.0", rvJSON,
				"{linux/amd64}", nil, nil, "dispatched", nil, nil, nil, nil, nil, now, nil, "member", nil,
				"fake", "ref-1", "https://logs", nil, deadline, now, 2, nil))
	got, err := svc.ClaimDueBuilds(context.Background(), "fake", now, 2*time.Minute, 100)
	require.NoError(t, err)
	require.Len(t, got, 1)
	assert.Equal(t, "fake", got[0].Provider)
	assert.Equal(t, "ref-1", got[0].ProviderRef)
	assert.Equal(t, "https://logs", got[0].LogsURL)
	require.NotNil(t, got[0].DeadlineAt)
	assert.True(t, got[0].DeadlineAt.Equal(deadline))
	require.NotNil(t, got[0].NextPollAt)
	assert.Equal(t, 2, got[0].PollMisses)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestSetBuildPollState_Guarded(t *testing.T) {
	t.Parallel()
	svc, mock := newMockService(t)
	next := time.Date(2026, 12, 27, 12, 0, 20, 0, time.UTC)
	mock.ExpectExec(`UPDATE image_factory_builds SET next_poll_at = \$1, poll_misses = \$2\s+WHERE id = \$3 AND status = 'dispatched'`).
		WithArgs(next, 1, "b-1").
		WillReturnResult(sqlmock.NewResult(0, 0))
	require.NoError(t, svc.SetBuildPollState(context.Background(), "b-1", next, 1), "a row that left dispatched is a no-op")
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestListStaleForeignBuilds_Query(t *testing.T) {
	t.Parallel()
	svc, mock := newMockService(t)
	before := time.Date(2026, 12, 27, 8, 0, 0, 0, time.UTC)
	mock.ExpectQuery(`WHERE status = 'dispatched' AND provider <> \$1 AND started_at < \$2`).
		WithArgs("codebuild-ecr", before, 100).
		WillReturnRows(sqlmock.NewRows(buildColumnsForTest()))
	got, err := svc.ListStaleForeignBuilds(context.Background(), "codebuild-ecr", before, 100)
	require.NoError(t, err)
	assert.Empty(t, got)
	require.NoError(t, mock.ExpectationsWereMet())
}

// The insert carries the provider columns; an empty Provider keeps the
// migration default (COALESCE(NULLIF(...))) and empty ref/logs are NULL.
func TestCreateConfigAndBuild_WritesProviderColumns(t *testing.T) {
	t.Parallel()
	svc, mock := newMockService(t)
	deadline := time.Date(2026, 12, 27, 12, 45, 0, 0, time.UTC)
	next := time.Date(2026, 12, 27, 12, 0, 20, 0, time.UTC)
	mock.ExpectBegin()
	mock.ExpectQuery(`INSERT INTO image_factory_configs`).
		WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow("cfg-uuid"))
	mock.ExpectExec(`INSERT INTO image_factory_builds.*COALESCE\(NULLIF\(\$14, ''\), 'github-runner'\), NULLIF\(\$15, ''\), NULLIF\(\$16, ''\), \$17, \$18`).
		WithArgs("build-uuid", "cfg-uuid", "s-hash", "bookworm", "0.6.0",
			sqlmock.AnyArg(), sqlmock.AnyArg(), "dispatched", sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg(),
			"member", nil, "fake", "arn:aws:codebuild:ref", "https://logs", deadline, next).
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectCommit()
	cfg := imagefactory.Config{Hash: "s-hash", Name: "n", ResolvedValues: imagefactory.ResolvedValues{},
		BaseName: "bookworm", BaseVersion: "0.6.0", Scope: imagefactory.ScopeMember, Status: imagefactory.StatusBuilding}
	build := imagefactory.Build{ID: "build-uuid", Hash: "s-hash", BaseName: "bookworm", BaseVersion: "0.6.0",
		ResolvedValues: imagefactory.ResolvedValues{}, Status: imagefactory.BuildDispatched, Scope: imagefactory.ScopeMember,
		Provider: "fake", ProviderRef: "arn:aws:codebuild:ref", LogsURL: "https://logs", DeadlineAt: &deadline, NextPollAt: &next}
	require.NoError(t, svc.CreateConfigAndBuild(context.Background(), &cfg, &build))
	require.NoError(t, mock.ExpectationsWereMet())
}
