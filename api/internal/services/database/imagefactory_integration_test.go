// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build integration

package database

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/api/internal/imagefactory"
	"github.com/lenaxia/llmsafespaces/api/internal/testharness"
)

// These tests exercise the image-factory store against real PostgreSQL via
// the shared integration-test harness. They verify: SQL validity against the
// real migration-000013 schema, column names/types match, the partial unique
// indexes enforce scoped friendly-name uniqueness, the coalescing probe's
// ORDER BY CASE preference works, pq.Array round-trips with text[], and
// CHECK/ON CONFLICT constraints behave. These are exactly the failure modes
// a real-DB round-trip catches and sqlmock cannot (per design/0047).

func newIFService(h *testharness.Harness) *Service {
	return &Service{DB: h.SQLDB()}
}

func TestIntegration_IF_PlatformConfig(t *testing.T) {
	h := testharness.New(t)
	svc := newIFService(h)
	ctx := h.NewContext()

	pc, err := svc.GetPlatformConfig(ctx)
	require.NoError(t, err, "singleton row seeded by migration")
	assert.Contains(t, pc.Architectures, "linux/amd64")

	err = svc.SetPlatformConfig(ctx, imagefactory.PlatformConfig{
		Architectures: []string{"linux/amd64", "linux/arm64"},
	})
	require.NoError(t, err)

	pc, err = svc.GetPlatformConfig(ctx)
	require.NoError(t, err)
	assert.Equal(t, []string{"linux/amd64", "linux/arm64"}, pc.Architectures)
}

func TestIntegration_IF_Bases_CRUD(t *testing.T) {
	h := testharness.New(t)
	svc := newIFService(h)
	ctx := h.NewContext()

	err := svc.UpsertBase(ctx, imagefactory.Base{
		Name: "bookworm", Version: "0.6.0", Image: "ghcr.io/acme/base", Tag: "0.6.0", IsDefault: true,
	})
	require.NoError(t, err)

	b, err := svc.GetBase(ctx, "bookworm", "0.6.0")
	require.NoError(t, err)
	assert.Equal(t, "ghcr.io/acme/base", b.Image)
	assert.True(t, b.IsDefault)

	bases, err := svc.ListBases(ctx)
	require.NoError(t, err)
	assert.GreaterOrEqual(t, len(bases), 1)

	_, err = svc.GetBase(ctx, "ghost", "0.0.0")
	assert.ErrorIs(t, err, ErrNotFound)

	err = svc.DeleteBase(ctx, "bookworm", "0.6.0")
	require.NoError(t, err)

	_, err = svc.GetBase(ctx, "bookworm", "0.6.0")
	assert.ErrorIs(t, err, ErrNotFound)

	err = svc.DeleteBase(ctx, "bookworm", "0.6.0")
	assert.ErrorIs(t, err, ErrNotFound, "double-delete must return ErrNotFound")
}

func TestIntegration_IF_Extensions_CRUD(t *testing.T) {
	h := testharness.New(t)
	svc := newIFService(h)
	ctx := h.NewContext()

	err := svc.PublishExtension(ctx, imagefactory.Extension{
		ID:             "integ-ffmpeg",
		Type:           imagefactory.ExtensionTypeApt,
		Value:          "ffmpeg",
		SupportedBases: []string{"bookworm", "trixie"},
		Description:    "test extension",
	})
	require.NoError(t, err)

	ext, err := svc.GetExtension(ctx, "integ-ffmpeg")
	require.NoError(t, err)
	assert.Equal(t, imagefactory.ExtensionTypeApt, ext.Type)
	assert.False(t, ext.Retired)

	exts, err := svc.ListExtensions(ctx, false)
	require.NoError(t, err)
	found := false
	for _, e := range exts {
		if e.ID == "integ-ffmpeg" {
			found = true
		}
	}
	assert.True(t, found, "extension must appear in non-retired list")

	require.NoError(t, svc.RetireExtension(ctx, "integ-ffmpeg"))
	exts, _ = svc.ListExtensions(ctx, false)
	for _, e := range exts {
		if e.ID == "integ-ffmpeg" {
			t.Fatal("retired extension must NOT appear when includeRetired=false")
		}
	}
	exts, _ = svc.ListExtensions(ctx, true)
	found = false
	for _, e := range exts {
		if e.ID == "integ-ffmpeg" {
			found = true
		}
	}
	assert.True(t, found, "retired extension must appear when includeRetired=true")

	require.NoError(t, svc.SetExtensionReviewRequested(ctx, "integ-ffmpeg", true))
	ext, _ = svc.GetExtension(ctx, "integ-ffmpeg")
	assert.True(t, ext.ReviewRequested)
}

func TestIntegration_IF_Extension_FileSpecRoundTrip(t *testing.T) {
	h := testharness.New(t)
	svc := newIFService(h)
	ctx := h.NewContext()

	fs := &imagefactory.FileSpec{Path: "/etc/motd", Mode: "0644"}
	require.NoError(t, svc.PublishExtension(ctx, imagefactory.Extension{
		ID:             "integ-motd",
		Type:           imagefactory.ExtensionTypeFile,
		Value:          "welcome\n",
		FileSpec:       fs,
		SupportedBases: []string{"bookworm"},
	}))

	ext, err := svc.GetExtension(ctx, "integ-motd")
	require.NoError(t, err)
	require.NotNil(t, ext.FileSpec, "file_spec must round-trip through JSONB")
	assert.Equal(t, "/etc/motd", ext.FileSpec.Path)
	assert.Equal(t, "0644", ext.FileSpec.Mode)
}

// Migration 000070: the type CHECK admits npm, and the seed's real
// lockfile Value (several KB of JSON) round-trips byte-for-byte; an
// unknown type is still refused by the constraint.
func TestIntegration_IF_Extension_NpmTypeRoundTrip(t *testing.T) {
	h := testharness.New(t)
	svc := newIFService(h)
	ctx := h.NewContext()

	seed, err := imagefactory.LoadSeed()
	require.NoError(t, err)
	var npmExt imagefactory.Extension
	for _, e := range seed.Extensions {
		if e.ID == "mcp-remote-0.19.0" {
			npmExt = e.ToExtension()
		}
	}
	require.Equal(t, imagefactory.ExtensionTypeNpm, npmExt.Type)
	require.NoError(t, svc.PublishExtension(ctx, npmExt))

	got, err := svc.GetExtension(ctx, "mcp-remote-0.19.0")
	require.NoError(t, err)
	assert.Equal(t, imagefactory.ExtensionTypeNpm, got.Type)
	assert.Equal(t, npmExt.Value, got.Value, "lockfile must round-trip byte-for-byte")

	err = svc.PublishExtension(ctx, imagefactory.Extension{
		ID: "integ-run", Type: "run", Value: "x", SupportedBases: []string{"bookworm"},
	})
	require.Error(t, err, "type CHECK must still refuse unknown types")
}

func TestIntegration_IF_Configs_FriendlyNameScopedUniqueness(t *testing.T) {
	h := testharness.New(t)
	svc := newIFService(h)
	ctx := context.Background()

	rv := imagefactory.ResolvedValues{"ffmpeg": {Type: imagefactory.ExtensionTypeApt, Value: "ffmpeg"}}
	rvJSON, _ := json.Marshal(rv)

	// Two platform-scope configs with the same name must collide (partial unique index).
	_, err := svc.DB.ExecContext(ctx,
		`INSERT INTO image_factory_configs (hash, name, selection, resolved_values, base_name, base_version, scope, status)
		 VALUES ($1, 'ml-stack', $2, $3, 'bookworm', '0.6.0', 'platform', 'building')`,
		"s-aaa", `{ffmpeg}`, rvJSON)
	require.NoError(t, err)

	_, err = svc.DB.ExecContext(ctx,
		`INSERT INTO image_factory_configs (hash, name, selection, resolved_values, base_name, base_version, scope, status)
		 VALUES ($1, 'ml-stack', $2, $3, 'bookworm', '0.6.0', 'platform', 'building')`,
		"s-bbb", `{ffmpeg}`, rvJSON)
	assert.Error(t, err, "same friendly name in platform scope must violate unique index")

	// Same name in member scope for different ownerIDs must be fine.
	owner1 := "11111111-1111-1111-1111-111111111111"
	owner2 := "22222222-2222-2222-2222-222222222222"
	_, err = svc.DB.ExecContext(ctx,
		`INSERT INTO image_factory_configs (hash, name, selection, resolved_values, base_name, base_version, scope, owner_id, status)
		 VALUES ($1, 'my-cfg', $2, $3, 'bookworm', '0.6.0', 'member', $4, 'building')`,
		"s-ccc", `{ffmpeg}`, rvJSON, owner1)
	require.NoError(t, err)
	_, err = svc.DB.ExecContext(ctx,
		`INSERT INTO image_factory_configs (hash, name, selection, resolved_values, base_name, base_version, scope, owner_id, status)
		 VALUES ($1, 'my-cfg', $2, $3, 'bookworm', '0.6.0', 'member', $4, 'building')`,
		"s-ddd", `{ffmpeg}`, rvJSON, owner2)
	require.NoError(t, err, "same friendly name for different member owners must be fine")

	// Same name for the SAME owner must collide.
	_, err = svc.DB.ExecContext(ctx,
		`INSERT INTO image_factory_configs (hash, name, selection, resolved_values, base_name, base_version, scope, owner_id, status)
		 VALUES ($1, 'my-cfg', $2, $3, 'bookworm', '0.6.0', 'member', $4, 'building')`,
		"s-eee", `{ffmpeg}`, rvJSON, owner1)
	assert.Error(t, err, "same friendly name for same member owner must violate unique index")
}

func TestIntegration_IF_Configs_RoundTrip(t *testing.T) {
	h := testharness.New(t)
	svc := newIFService(h)
	ctx := context.Background()

	ownerID := "33333333-3333-3333-3333-333333333333"
	rv := imagefactory.ResolvedValues{
		"ffmpeg":    {Type: imagefactory.ExtensionTypeApt, Value: "ffmpeg"},
		"python313": {Type: imagefactory.ExtensionTypeMise, Value: "python@3.13"},
	}
	cfg := imagefactory.Config{
		Hash:           "s-roundtrip",
		Name:           "rt-cfg",
		Selection:      imagefactory.Selection{"ffmpeg", "python313"},
		ResolvedValues: rv,
		BaseName:       "bookworm",
		BaseVersion:    "0.6.0",
		Scope:          imagefactory.ScopeMember,
		OwnerID:        &ownerID,
		Status:         imagefactory.StatusBuilding,
	}
	require.NoError(t, svc.CreateConfig(ctx, &cfg))

	got, err := svc.GetConfig(ctx, cfg.ID)
	require.NoError(t, err)
	assert.Equal(t, "rt-cfg", got.Name)
	assert.Equal(t, "s-roundtrip", got.Hash)
	assert.Equal(t, imagefactory.ScopeMember, got.Scope)
	require.NotNil(t, got.OwnerID)
	assert.Equal(t, ownerID, *got.OwnerID)
	// resolved_values round-trip through JSONB
	assert.Equal(t, imagefactory.ExtensionTypeApt, got.ResolvedValues["ffmpeg"].Type)
	assert.Equal(t, "python@3.13", got.ResolvedValues["python313"].Value)
	// selection round-trips through pq.Array text[]
	assert.ElementsMatch(t, imagefactory.Selection{"ffmpeg", "python313"}, got.Selection)

	// Status update
	require.NoError(t, svc.SetConfigStatus(ctx, cfg.ID, imagefactory.StatusReady))
	got, _ = svc.GetConfig(ctx, cfg.ID)
	assert.Equal(t, imagefactory.StatusReady, got.Status)
}

func TestIntegration_IF_Builds_CoalescingProbe(t *testing.T) {
	h := testharness.New(t)
	svc := newIFService(h)
	ctx := context.Background()

	// Seed a config to attach builds to.
	ownerID := "44444444-4444-4444-4444-444444444444"
	rv := imagefactory.ResolvedValues{}
	rvJSON, _ := json.Marshal(rv)
	var configID string
	err := svc.DB.QueryRowContext(ctx,
		`INSERT INTO image_factory_configs (hash, name, selection, resolved_values, base_name, base_version, scope, owner_id, status)
		 VALUES ('s-coal', 'coal-cfg', '{}', $1, 'bookworm', '0.6.0', 'member', $2, 'building')
		 RETURNING id`,
		rvJSON, ownerID).Scan(&configID)
	require.NoError(t, err)

	// No build yet → probe returns nil.
	build, err := svc.GetInFlightOrSuccessfulBuild(ctx, "s-coal", "0.6.0")
	require.NoError(t, err)
	assert.Nil(t, build, "no build → nil (cache miss)")

	// Insert a dispatched (in-flight) build.
	ghRun1 := int64(100)
	require.NoError(t, svc.CreateBuild(ctx, &imagefactory.Build{
		ConfigID: configID, Hash: "s-coal", BaseName: "bookworm", BaseVersion: "0.6.0",
		ResolvedValues: rv, Architectures: []string{"linux/amd64"},
		Status: imagefactory.BuildDispatched, GHRunID: &ghRun1, CallbackToken: "tok-1",
	}))

	// Probe returns the in-flight build.
	build, err = svc.GetInFlightOrSuccessfulBuild(ctx, "s-coal", "0.6.0")
	require.NoError(t, err)
	require.NotNil(t, build)
	assert.Equal(t, imagefactory.BuildDispatched, build.Status)

	// Now insert a succeeded build for the same hash+version.
	ghRun2 := int64(200)
	succeededBuild := &imagefactory.Build{
		ConfigID: configID, Hash: "s-coal", BaseName: "bookworm", BaseVersion: "0.6.0",
		ResolvedValues: rv, Architectures: []string{"linux/amd64"},
		Status: imagefactory.BuildSucceeded, GHRunID: &ghRun2, CallbackToken: "tok-2",
	}
	require.NoError(t, svc.CreateBuild(ctx, succeededBuild))
	require.NoError(t, svc.MarkBuildSucceeded(ctx, succeededBuild.ID, "ghcr.io/ws:s-coal-0.6.0", "sha256:succeeded"))

	// Probe must now prefer the succeeded build (succeededBuild) over the
	// dispatched one (the first build, still at status=dispatched).
	build, err = svc.GetInFlightOrSuccessfulBuild(ctx, "s-coal", "0.6.0")
	require.NoError(t, err)
	require.NotNil(t, build)
	assert.Equal(t, imagefactory.BuildSucceeded, build.Status, "probe must prefer succeeded over dispatched")
	assert.Equal(t, succeededBuild.ID, build.ID, "probe must return the succeeded build, not the dispatched one")
	assert.Equal(t, "ghcr.io/ws:s-coal-0.6.0", build.ImageRef)
}

// TestIntegration_IF_CreateConfigAndBuild_OrgScopeBillingFields verifies
// that CreateConfigAndBuild writes scope + org_id to the build row, and
// GetBuild reads them back correctly. This is the integration round-trip
// for billing attribution (design/0047 Q1).
func TestIntegration_IF_CreateConfigAndBuild_OrgScopeBillingFields(t *testing.T) {
	h := testharness.New(t)
	svc := newIFService(h)
	ctx := context.Background()

	orgID := "55555555-5555-5555-5555-555555555555"
	rv := imagefactory.ResolvedValues{}
	cfg := &imagefactory.Config{
		Hash: "s-billing", Name: "billing-cfg",
		Selection:      imagefactory.Selection{"ffmpeg"},
		ResolvedValues: rv,
		BaseName:       "bookworm", BaseVersion: "0.6.0",
		Scope:  imagefactory.ScopeOrg,
		OrgID:  &orgID,
		Status: imagefactory.StatusBuilding,
	}
	ghRun := int64(777)
	build := &imagefactory.Build{
		ID:   "66666666-6666-6666-6666-666666666666",
		Hash: "s-billing", BaseName: "bookworm", BaseVersion: "0.6.0",
		ResolvedValues: rv, Architectures: []string{"linux/amd64"},
		Status: imagefactory.BuildDispatched, GHRunID: &ghRun, CallbackToken: "billing-tok",
		Scope: imagefactory.ScopeOrg, OrgID: &orgID,
	}
	require.NoError(t, svc.CreateConfigAndBuild(ctx, cfg, build))
	assert.Equal(t, cfg.ID, build.ConfigID, "build.ConfigID wired to cfg.ID")

	// Read the build back — scope + org_id must survive the round-trip.
	got, err := svc.GetBuild(ctx, build.ID)
	require.NoError(t, err)
	assert.Equal(t, imagefactory.ScopeOrg, got.Scope,
		"build scope must be org for billing attribution")
	require.NotNil(t, got.OrgID, "build org_id must not be nil")
	assert.Equal(t, orgID, *got.OrgID,
		"build org_id must match the org for billing attribution")
}

func TestIntegration_IF_KnownFailures_CRUD(t *testing.T) {
	h := testharness.New(t)
	svc := newIFService(h)
	ctx := context.Background()

	kf := imagefactory.KnownFailure{
		SelectionHash: "s-kf-test",
		Selection:     imagefactory.Selection{"ffmpeg"},
		BaseName:      "bookworm",
		Explanation:   "apt: dependency conflict",
		Retriable:     true,
	}
	require.NoError(t, svc.RecordKnownFailure(ctx, kf))

	got, err := svc.GetKnownFailure(ctx, "s-kf-test", "bookworm")
	require.NoError(t, err)
	assert.Equal(t, "apt: dependency conflict", got.Explanation)
	assert.True(t, got.Retriable)

	// Upsert (update existing)
	kf.Explanation = "updated reason"
	require.NoError(t, svc.RecordKnownFailure(ctx, kf))
	got, _ = svc.GetKnownFailure(ctx, "s-kf-test", "bookworm")
	assert.Equal(t, "updated reason", got.Explanation)

	// Toggle retriable
	require.NoError(t, svc.SetKnownFailureRetriable(ctx, "s-kf-test", "bookworm", false))
	got, _ = svc.GetKnownFailure(ctx, "s-kf-test", "bookworm")
	assert.False(t, got.Retriable)

	// List
	failures, err := svc.ListKnownFailures(ctx)
	require.NoError(t, err)
	assert.GreaterOrEqual(t, len(failures), 1)

	// Delete
	require.NoError(t, svc.DeleteKnownFailure(ctx, "s-kf-test", "bookworm"))
	_, err = svc.GetKnownFailure(ctx, "s-kf-test", "bookworm")
	assert.ErrorIs(t, err, ErrNotFound)
}

// TestIntegration_IF_GetLaunchableConfigByHash validates the JOIN query +
// pq.Array scan against real PostgreSQL — the failure modes sqlmock can't
// catch (ambiguous column refs, text[] scan, JOIN cardinality).
func TestIntegration_IF_GetLaunchableConfigByHash(t *testing.T) {
	h := testharness.New(t)
	svc := newIFService(h)
	ctx := context.Background()

	ownerID := "55555555-5555-5555-5555-555555555555"
	rv := imagefactory.ResolvedValues{
		"ffmpeg": {Type: "apt", Value: "ffmpeg"},
	}
	rvJSON, _ := json.Marshal(rv)

	// Seed a Ready config with a successful build.
	var configID string
	err := svc.DB.QueryRowContext(ctx,
		`INSERT INTO image_factory_configs (hash, name, selection, resolved_values, base_name, base_version, scope, owner_id, status)
		 VALUES ('s-launch', 'launch-cfg', '{ffmpeg,python-3.12}', $1, 'bookworm', '0.6.0', 'member', $2, 'ready')
		 RETURNING id`,
		rvJSON, ownerID).Scan(&configID)
	require.NoError(t, err)

	ghRun := int64(300)
	build := &imagefactory.Build{
		ConfigID: configID, Hash: "s-launch", BaseName: "bookworm", BaseVersion: "0.6.0",
		ResolvedValues: rv, Architectures: []string{"linux/amd64"},
		Status: imagefactory.BuildSucceeded, GHRunID: &ghRun, CallbackToken: "tok-l",
	}
	require.NoError(t, svc.CreateBuild(ctx, build))
	require.NoError(t, svc.MarkBuildSucceeded(ctx, build.ID, "ghcr.io/ws:s-launch-0.6.0", "sha256:abc"))

	// Happy path: Ready config with successful build → returns config + image_ref.
	cfg, imageRef, err := svc.GetLaunchableConfigByHash(ctx, "s-launch", imagefactory.ScopeMember, &ownerID, nil)
	require.NoError(t, err)
	assert.Equal(t, "launch-cfg", cfg.Name)
	assert.Equal(t, imagefactory.StatusReady, cfg.Status)
	assert.Equal(t, imagefactory.Selection{"ffmpeg", "python-3.12"}, cfg.Selection, "pq.Array scan must round-trip")
	assert.Equal(t, "ghcr.io/ws:s-launch-0.6.0", imageRef)

	// Wrong owner → ErrNotFound (scope filter works).
	_, _, err = svc.GetLaunchableConfigByHash(ctx, "s-launch", imagefactory.ScopeMember, strPtr("00000000-0000-0000-0000-000000000000"), nil)
	assert.ErrorIs(t, err, ErrNotFound)

	// Unknown hash → ErrNotFound.
	_, _, err = svc.GetLaunchableConfigByHash(ctx, "s-ghost", imagefactory.ScopeMember, &ownerID, nil)
	assert.ErrorIs(t, err, ErrNotFound)

	// Platform scope → ErrNotFound (this is a member-scope config).
	_, _, err = svc.GetLaunchableConfigByHash(ctx, "s-launch", imagefactory.ScopePlatform, nil, nil)
	assert.ErrorIs(t, err, ErrNotFound)
}

// ── #936: backend debts from the base-update-pill work ─────────────────

// TestIntegration_IF_CreateConfig_NameCollision_Conflict: a duplicate
// scoped name must surface as ErrConflict (#936 fix 1), not an opaque
// wrapped 23505 the handler 500s on.
func TestIntegration_IF_CreateConfig_NameCollision_Conflict(t *testing.T) {
	h := testharness.New(t)
	svc := newIFService(h)
	ctx := h.NewContext()
	uid := "11111111-1111-1111-1111-111111111111"

	first := imagefactory.Config{Hash: "s-a", Name: "dup", Selection: []string{"e"}, BaseName: "b", BaseVersion: "1", Scope: imagefactory.ScopeMember, OwnerID: &uid, Status: imagefactory.StatusReady}
	require.NoError(t, svc.CreateConfig(ctx, &first))

	second := imagefactory.Config{Hash: "s-b", Name: "dup", Selection: []string{"e"}, BaseName: "b", BaseVersion: "1", Scope: imagefactory.ScopeMember, OwnerID: &uid, Status: imagefactory.StatusReady}
	err := svc.CreateConfig(ctx, &second)
	assert.ErrorIs(t, err, ErrConflict, "scoped duplicate name must map to ErrConflict (the handler turns it into 409)")

	// Same name different owner is FINE (uniqueness is scoped).
	uid2 := "22222222-2222-2222-2222-222222222222"
	third := imagefactory.Config{Hash: "s-c", Name: "dup", Selection: []string{"e"}, BaseName: "b", BaseVersion: "1", Scope: imagefactory.ScopeMember, OwnerID: &uid2, Status: imagefactory.StatusReady}
	require.NoError(t, svc.CreateConfig(ctx, &third))
}

// TestIntegration_IF_CreateConfigAndBuild_NameCollision_Conflict: the
// fresh path must also map collisions to ErrConflict, and (because the
// handler dispatches GH before this call) the CALLER needs the typed
// error to decide dispatch cleanup — the store contract is the typed
// error, not rollback of an external dispatch.
func TestIntegration_IF_CreateConfigAndBuild_NameCollision_Conflict(t *testing.T) {
	h := testharness.New(t)
	svc := newIFService(h)
	ctx := h.NewContext()
	uid := "11111111-1111-1111-1111-111111111111"

	cfg := imagefactory.Config{Hash: "s-d", Name: "dupab", Selection: []string{"e"}, BaseName: "b", BaseVersion: "1", Scope: imagefactory.ScopeMember, OwnerID: &uid, Status: imagefactory.StatusBuilding}
	require.NoError(t, svc.CreateConfig(ctx, &cfg))

	cfg2 := imagefactory.Config{Hash: "s-e", Name: "dupab", Selection: []string{"e"}, BaseName: "b", BaseVersion: "1", Scope: imagefactory.ScopeMember, OwnerID: &uid, Status: imagefactory.StatusBuilding}
	build := imagefactory.Build{ID: "bld-1", ConfigID: "", Hash: "s-e", BaseName: "b", BaseVersion: "1", Status: imagefactory.BuildDispatched}
	err := svc.CreateConfigAndBuild(ctx, &cfg2, &build)
	assert.ErrorIs(t, err, ErrConflict, "fresh-path duplicate name must map to ErrConflict")
}

// TestIntegration_IF_UpsertDefaultBase_ClearsOthers: setting a base's
// isDefault=true must clear every other default in the same statement
// (#936 fix 2) — moving the default is ONE call.
func TestIntegration_IF_UpsertDefaultBase_ClearsOthers(t *testing.T) {
	h := testharness.New(t)
	svc := newIFService(h)
	ctx := h.NewContext()

	require.NoError(t, svc.UpsertBase(ctx, imagefactory.Base{Name: "bw", Version: "1.0", Image: "i1", IsDefault: true}))
	require.NoError(t, svc.UpsertBase(ctx, imagefactory.Base{Name: "tx", Version: "1.0", Image: "i2", IsDefault: true}))

	bases, err := svc.ListBases(ctx)
	require.NoError(t, err)
	defaults := 0
	for _, b := range bases {
		if b.IsDefault {
			defaults++
		}
	}
	assert.Equal(t, 1, defaults, "exactly one default must exist after a default=true upsert")

	// Explicitly clearing is still possible (isDefault:false upsert on the
	// current default leaves NO default — operator's explicit choice).
	require.NoError(t, svc.UpsertBase(ctx, imagefactory.Base{Name: "tx", Version: "1.0", Image: "i2", IsDefault: false}))
	bases, err = svc.ListBases(ctx)
	require.NoError(t, err)
	defaults = 0
	for _, b := range bases {
		if b.IsDefault {
			defaults++
		}
	}
	assert.Equal(t, 0, defaults, "explicit isDefault:false must not auto-promote anything")
}

// TestIntegration_IF_Seed_DoesNotRevertRuntimeDefault: seeding after a
// runtime default-move must not re-assert the seed's default on rows
// that already exist (#936 fix 3 — insert-only default).
func TestIntegration_IF_Seed_DoesNotRevertRuntimeDefault(t *testing.T) {
	h := testharness.New(t)
	svc := newIFService(h)
	ctx := h.NewContext()

	// Runtime state: operator moved the default to tx.
	require.NoError(t, svc.UpsertBase(ctx, imagefactory.Base{Name: "bw", Version: "1.0", Image: "i1", IsDefault: false}))
	require.NoError(t, svc.UpsertBase(ctx, imagefactory.Base{Name: "tx", Version: "1.0", Image: "i2", IsDefault: true}))

	// The seed's contract: bw default=true — but only for rows it
	// INSERTS; existing rows keep their runtime is_default.
	seedBase := imagefactory.Base{Name: "bw", Version: "1.0", Image: "i1", IsDefault: true}
	require.NoError(t, seedUpsertBase(ctx, svc, seedBase))

	bases, err := svc.ListBases(ctx)
	require.NoError(t, err)
	assert.Equal(t, 1, countDefaults(bases), "exactly one default at every step of the seed lifecycle")
	assert.Equal(t, "tx", defNameOf(bases), "seed re-upsert of an existing base must NOT revert the runtime default")

	// Seed-after-delete (the adversarial shape from the review): operator
	// deleted the seed row while the runtime default lives on tx. The seed
	// must NOT mint a second default — the runtime default wins. This is
	// the exact sequence the round-3 review reproduced producing two
	// defaults; the NOT EXISTS guard + partial unique index close it.
	require.NoError(t, svc.DeleteBase(ctx, "bw", "1.0"))
	require.NoError(t, seedUpsertBase(ctx, svc, seedBase))
	bases, err = svc.ListBases(ctx)
	require.NoError(t, err)
	defaults := 0
	for _, b := range bases {
		if b.IsDefault {
			defaults++
		}
	}
	assert.Equal(t, 1, defaults, "seed-after-delete must not create a second default")
	assert.Equal(t, "tx", defNameOf(bases), "the runtime default survives")

	// True fresh install: empty bases table → seed carries its default.
	require.NoError(t, svc.DeleteBase(ctx, "bw", "1.0"))
	require.NoError(t, svc.DeleteBase(ctx, "tx", "1.0"))
	require.NoError(t, seedUpsertBase(ctx, svc, seedBase))
	bases, err = svc.ListBases(ctx)
	require.NoError(t, err)
	assert.Equal(t, 1, countDefaults(bases))
	assert.Equal(t, "bw", defNameOf(bases), "seed INSERT into an empty catalog carries its default")
}

// seedUpsertBase mirrors seed.go's call — kept here so the test pins
// the store-level contract seed.go relies on (UpsertBase seeded=true
// distinction is internal to the store).
func seedUpsertBase(ctx context.Context, s *Service, b imagefactory.Base) error {
	return s.SeedUpsertBase(ctx, b)
}

func countDefaults(bases []imagefactory.Base) int {
	n := 0
	for _, b := range bases {
		if b.IsDefault {
			n++
		}
	}
	return n
}

func defNameOf(bases []imagefactory.Base) string {
	for _, b := range bases {
		if b.IsDefault {
			return b.Name
		}
	}
	return ""
}

// TestIntegration_IF_CreateConfigAndBuild_FailureLeavesNoBuildRow (#936
// AC1): a failed fresh-path transaction must not leave a build row
// without its config — the tx rolls back both inserts.
func TestIntegration_IF_CreateConfigAndBuild_FailureLeavesNoBuildRow(t *testing.T) {
	h := testharness.New(t)
	svc := newIFService(h)
	ctx := h.NewContext()
	uid := "33333333-3333-3333-3333-333333333333"

	cfg := imagefactory.Config{Hash: "s-orp", Name: "orphan-test", Selection: []string{"e"}, BaseName: "b", BaseVersion: "1", Scope: imagefactory.ScopeMember, OwnerID: &uid, Status: imagefactory.StatusBuilding}
	build := imagefactory.Build{ID: "44444444-4444-4444-4444-444444444444", Hash: "s-orp", BaseName: "b", BaseVersion: "1", Status: imagefactory.BuildDispatched}
	// Collision on the config insert → whole tx must roll back.
	require.NoError(t, svc.CreateConfig(ctx, &imagefactory.Config{Hash: "s-orp2", Name: "orphan-test", Selection: []string{"e"}, BaseName: "b", BaseVersion: "1", Scope: imagefactory.ScopeMember, OwnerID: &uid, Status: imagefactory.StatusReady}))
	err := svc.CreateConfigAndBuild(ctx, &cfg, &build)
	require.ErrorIs(t, err, ErrConflict)

	_, gerr := svc.GetBuild(ctx, "44444444-4444-4444-4444-444444444444")
	assert.ErrorIs(t, gerr, ErrNotFound, "no build row may survive the rolled-back config insert")
}

// TestIntegration_IF_Migration000025_TwoDefaultUpgradePath (#936 r4): a
// database ALREADY in the two-default state (the bug this migration
// rescues) must migrate cleanly, keeping exactly one default — the
// highest (name, version), matching the pill resolver's semantics.
func TestIntegration_IF_Migration000025_TwoDefaultUpgradePath(t *testing.T) {
	h := testharness.New(t)
	svc := newIFService(h)
	ctx := h.NewContext()

	// Migrations (incl. 000025) already ran in harness setup on an empty
	// table. Recreate the pre-migration two-default state by dropping the
	// index, inserting two defaults, then re-running the migration body —
	// the same statements an upgrading database executes.
	_, err := h.SQLDB().ExecContext(ctx, `DROP INDEX IF EXISTS uq_image_factory_bases_single_default`)
	require.NoError(t, err)
	// Bypass the store's guards: raw inserts of the broken state.
	// tag/digest supplied: nullable columns, and ListBases scans into
	// plain strings — NULL here fails the scan before any assertion runs
	// (round-6 finding B1').
	_, err = h.SQLDB().ExecContext(ctx, `INSERT INTO image_factory_bases (name, version, image, tag, digest, is_default) VALUES
		('bookworm', '0.6.0', 'i1', '0.6.0', '', TRUE), ('trixie', '0.1.0', 'i2', '0.1.0', '', TRUE)`)
	require.NoError(t, err)

	// Execute the REAL migration file (round-6 recommendation): reading
	// the artifact prevents silent drift between the test's copy and the
	// shipped migration.
	migSQL, err := os.ReadFile(filepath.Join("..", "..", "..", "migrations", "000025_image_factory_single_default.up.sql"))
	require.NoError(t, err, "read the shipped migration")
	_, err = h.SQLDB().ExecContext(ctx, string(migSQL))
	require.NoError(t, err, "shipped migration must succeed on a two-default database")

	bases, err := svc.ListBases(ctx)
	require.NoError(t, err)
	assert.Equal(t, 1, countDefaults(bases), "exactly one default after migration")
	assert.Equal(t, "trixie", defNameOf(bases), "highest (name,version) wins — pill-resolver-compatible")

	// And the index now BLOCKS regression to two defaults.
	_, err = h.SQLDB().ExecContext(ctx, `UPDATE image_factory_bases SET is_default = TRUE WHERE name = 'bookworm'`)
	require.Error(t, err, "the partial unique index must structurally block a second default")
}
