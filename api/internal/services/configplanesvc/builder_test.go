// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package configplanesvc

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/pkg/configplane"
	"github.com/lenaxia/llmsafespaces/pkg/secrets"
	"github.com/lenaxia/llmsafespaces/pkg/settings"
	"github.com/lenaxia/llmsafespaces/pkg/types"
)

// --- fakes ---

type fakeSettings struct {
	mu   sync.Mutex
	vals map[string][]string
	err  error
}

func (f *fakeSettings) GetStrings(_ context.Context, key string) ([]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return nil, f.err
	}
	return append([]string(nil), f.vals[key]...), nil
}

func (f *fakeSettings) set(key string, v ...string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.vals[key] = v
}

type fakeSecretRows struct {
	entries []secrets.ManifestEntry
	err     error
}

func (f *fakeSecretRows) WorkspaceManifestEntries(context.Context, string, string) ([]secrets.ManifestEntry, error) {
	return f.entries, f.err
}

type fakePrompts struct{ resolved string }

func (f *fakePrompts) ResolveEffective(context.Context, string) (*types.EffectivePrompt, error) {
	return &types.EffectivePrompt{Resolved: f.resolved}, nil
}

type fakeRoles struct{ byScope map[string][]*types.AgentRole }

func (f *fakeRoles) ListAgentRoles(_ context.Context, scope, orgID string) ([]*types.AgentRole, error) {
	return f.byScope[scope+"/"+orgID], nil
}

var allowKey = settings.KeyWorkspaceAllowedExternalDirs.Name()

var testWS = WorkspaceRef{WorkspaceID: "ws-1", OwnerUserID: "u-1", OrgID: "org-1"}

// --- criterion 3: changing allowedExternalDirectories changes the rev ---

func TestBuild_AllowedExternalDirectoriesChangeBumpsRev(t *testing.T) {
	st := &fakeSettings{vals: map[string][]string{allowKey: {"/tmp/*"}}}
	b := NewBuilder(NewMemStore(), 0, AllowDirSource{Settings: st})
	ctx := context.Background()

	m1, changed, err := b.Build(ctx, testWS)
	require.NoError(t, err)
	require.True(t, changed)
	require.Equal(t, uint64(1), m1.Rev)
	e, ok := m1.Lookup(configplane.KindAllowDir, "/tmp/*")
	require.True(t, ok)
	assert.Equal(t, configplane.StatePresent, e.State)
	assert.Equal(t, configplane.RestartReload, e.RestartClass)

	// Same setting: same rev (a rebuild is idempotent).
	m1b, changed, err := b.Build(ctx, testWS)
	require.NoError(t, err)
	assert.False(t, changed)
	assert.Equal(t, m1.Rev, m1b.Rev)

	// Add a pattern: rev advances.
	st.set(allowKey, "/tmp/*", "/data/**")
	m2, changed, err := b.Build(ctx, testWS)
	require.NoError(t, err)
	require.True(t, changed)
	assert.Equal(t, uint64(2), m2.Rev)

	// Remove a pattern: rev advances and the pattern is a removed record
	// (the revocation the converge loop applies — inventory B §2).
	st.set(allowKey, "/data/**")
	m3, changed, err := b.Build(ctx, testWS)
	require.NoError(t, err)
	require.True(t, changed)
	assert.Equal(t, uint64(3), m3.Rev)
	rec, ok := m3.Lookup(configplane.KindAllowDir, "/tmp/*")
	require.True(t, ok)
	assert.Equal(t, configplane.StateRemoved, rec.State)
	assert.Equal(t, uint64(3), rec.Rev)
}

// NoDesiredRemoved: a failing source must abort the build. A partial
// desired set revisioned as-is would turn every entry of the failed
// source into a removed record (NEG_ConfigPartialManifestRemoves; B-G3).
func TestBuild_SourceErrorStoresNothing(t *testing.T) {
	st := &fakeSettings{vals: map[string][]string{allowKey: {"/tmp/*"}}}
	rows := &fakeSecretRows{entries: []secrets.ManifestEntry{{SecretID: "srv-1", Version: 1, Type: secrets.SecretTypeMcpServer, Name: "wiki"}}}
	store := NewMemStore()
	b := NewBuilder(store, 0, SecretsSource{Rows: rows}, AllowDirSource{Settings: st})
	ctx := context.Background()

	m1, _, err := b.Build(ctx, testWS)
	require.NoError(t, err)
	require.Equal(t, uint64(1), m1.Rev)

	rows.err = errors.New("pg down")
	_, changed, err := b.Build(ctx, testWS)
	require.Error(t, err)
	assert.False(t, changed)

	stored, err := store.Load(ctx, testWS.WorkspaceID)
	require.NoError(t, err)
	require.NotNil(t, stored)
	assert.Equal(t, m1, *stored, "a failed build must leave the stored manifest untouched")
	e, ok := stored.Lookup(configplane.KindMCP, "srv-1")
	require.True(t, ok)
	assert.Equal(t, configplane.StatePresent, e.State)
}

// casStore fails the first Save with ErrConflict after another writer
// advanced the row.
type casStore struct {
	*MemStore
	raced bool
}

func (s *casStore) Save(ctx context.Context, m configplane.Manifest, prevRev uint64) error {
	if !s.raced {
		s.raced = true
		// A concurrent replica stores the same desired set first.
		if err := s.MemStore.Save(ctx, m, prevRev); err != nil {
			return err
		}
		return ErrConflict
	}
	return s.MemStore.Save(ctx, m, prevRev)
}

func TestBuild_ConcurrentBuildConvergesOnOneRev(t *testing.T) {
	st := &fakeSettings{vals: map[string][]string{allowKey: {"/tmp/*"}}}
	store := &casStore{MemStore: NewMemStore()}
	b := NewBuilder(store, 0, AllowDirSource{Settings: st})
	m, changed, err := b.Build(context.Background(), testWS)
	require.NoError(t, err)
	assert.False(t, changed, "the racing replica already stored this desired set")
	assert.Equal(t, uint64(1), m.Rev)
}

func TestSecretsSource_KindsKeysAndRestartClasses(t *testing.T) {
	rows := &fakeSecretRows{entries: []secrets.ManifestEntry{
		{SecretID: "srv-1", Version: 3, Type: secrets.SecretTypeMcpServer, Name: "wiki", Metadata: json.RawMessage(`{"url":"https://w"}`)},
		{SecretID: "cred-1", Version: 1, Type: secrets.SecretTypeLLMProvider, Name: "anthropic"},
		{SecretID: "env-1", Version: 2, Type: secrets.SecretTypeEnvSecret, Name: "db"},
		{SecretID: "key-1", Version: 1, Type: secrets.SecretTypeSSHKey, Name: "deploy"},
	}}
	got, err := SecretsSource{Rows: rows}.Desired(context.Background(), testWS)
	require.NoError(t, err)
	byKey := map[string]configplane.Desired{}
	for _, d := range got {
		byKey[string(d.Kind)+"|"+d.Key] = d
	}
	require.Len(t, byKey, 4)
	assert.Equal(t, configplane.RestartReload, byKey["mcp|srv-1"].RestartClass)
	assert.Equal(t, configplane.RestartReload, byKey["credential|llm-provider:cred-1"].RestartClass)
	assert.Equal(t, configplane.RestartProcess, byKey["credential|env-secret:env-1"].RestartClass)
	assert.Equal(t, configplane.RestartNone, byKey["credential|ssh-key:key-1"].RestartClass)

	// A version bump (e.g. a ciphertext rotation) changes the hash.
	before := byKey["mcp|srv-1"].Hash
	rows.entries[0].Version = 4
	got, err = SecretsSource{Rows: rows}.Desired(context.Background(), testWS)
	require.NoError(t, err)
	assert.NotEqual(t, before, got[0].Hash)
}

func TestPromptAndRoleSources(t *testing.T) {
	ctx := context.Background()
	p := &fakePrompts{resolved: ""}
	got, err := PromptSource{Prompts: p}.Desired(ctx, testWS)
	require.NoError(t, err)
	assert.Empty(t, got, "no configured prompt = no prompt entry")
	p.resolved = "be nice"
	got, err = PromptSource{Prompts: p}.Desired(ctx, testWS)
	require.NoError(t, err)
	require.Len(t, got, 1)
	assert.Equal(t, PromptKeyAdmin, got[0].Key)

	sys := "you review"
	roles := &fakeRoles{byScope: map[string][]*types.AgentRole{
		"platform/":   {{ID: "r-plat", Slug: "build"}},
		"org/org-1":   {{ID: "r-org", Slug: "reviewer", Config: types.RoleConfig{System: &sys}}, {ID: " "}},
		"org/org-off": {{ID: "r-other"}},
	}}
	got, err = RoleSource{Roles: roles}.Desired(ctx, testWS)
	require.NoError(t, err)
	keys := []string{}
	for _, d := range got {
		keys = append(keys, d.Key)
	}
	assert.ElementsMatch(t, []string{"r-plat", "r-org"}, keys)

	personal := testWS
	personal.OrgID = ""
	got, err = RoleSource{Roles: roles}.Desired(ctx, personal)
	require.NoError(t, err)
	require.Len(t, got, 1)
	assert.Equal(t, "r-plat", got[0].Key)
}
