// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	sec "github.com/lenaxia/llmsafespaces/pkg/secrets"
)

const (
	resyncCanary = "sk-RESYNC-0canary-raw"
	resyncToken  = "lrt_token-from-staging"
)

// fixture: the production shape — $HOME/.local/opencode/auth.json is a
// symlink into the tmpfs runtime dir, and the boot batch (a migration
// fallback) left the raw key in it plus an unrelated oauth entry.
func resyncFixture(t *testing.T) (home, store string) {
	t.Helper()
	t.Setenv("XDG_DATA_HOME", "")
	home = t.TempDir()
	rt := t.TempDir()
	store = filepath.Join(rt, "auth.json")
	require.NoError(t, os.WriteFile(store, []byte(`{
  "us72sweep": {"key": "`+resyncCanary+`", "type": "api"},
  "github-copilot": {"type": "oauth", "refresh": "r", "access": "a", "expires": 1}
}`), 0o660))
	link := filepath.Join(home, ".local", "opencode", "auth.json")
	require.NoError(t, os.MkdirAll(filepath.Dir(link), 0o755))
	require.NoError(t, os.Symlink(store, link))
	return home, store
}

func tokenBatch() []sec.LLMProviderData {
	return []sec.LLMProviderData{{
		Slug:    "us72sweep",
		APIKey:  resyncToken,
		BaseURL: "http://llm-relay-router.llm-relay.svc.cluster.local/w/ws/us72sweep/v1",
	}}
}

func TestSyncAuthStoreFileAfterStage_V2OverwritesSupersededRawKey(t *testing.T) {
	home, store := resyncFixture(t)

	require.NoError(t, syncAuthStoreFileAfterStage(home, tokenBatch(), true))

	got, err := os.ReadFile(store)
	require.NoError(t, err)
	assert.NotContains(t, string(got), resyncCanary, "the boot batch's raw key must not outlive the token batch")
	assert.Contains(t, string(got), resyncToken)
	assert.Contains(t, string(got), `"oauth"`, "entries the batch does not carry are preserved")

	fi, err := os.Lstat(filepath.Join(home, ".local", "opencode", "auth.json"))
	require.NoError(t, err)
	assert.NotZero(t, fi.Mode()&os.ModeSymlink, "the PVC-side link stays a link (no plaintext on the PVC)")
}

func TestSyncAuthStoreFileAfterStage_IRSATransitionDropsSupersededRealKey(t *testing.T) {
	home, store := resyncFixture(t)

	irsa := []sec.LLMProviderData{{Slug: "us72sweep", IsIRSABacked: true}}
	require.NoError(t, syncAuthStoreFileAfterStage(home, irsa, true))

	got, err := os.ReadFile(store)
	require.NoError(t, err)
	assert.NotContains(t, string(got), resyncCanary, "a real key superseded by an IRSA-backed binding must leave the file")
	assert.NotContains(t, string(got), `"us72sweep"`)
	assert.Contains(t, string(got), `"oauth"`, "unrelated entries survive")
}

func TestSyncAuthStoreFileAfterStage_NoOpOutsideOpencodeV2(t *testing.T) {
	cases := map[string]struct {
		v2     bool
		staged []sec.LLMProviderData
	}{
		"1.x: PUT /auth already writes the file": {v2: false, staged: tokenBatch()},
		"nothing staged":                         {v2: true, staged: nil},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			home, store := resyncFixture(t)
			before, err := os.ReadFile(store)
			require.NoError(t, err)

			require.NoError(t, syncAuthStoreFileAfterStage(home, tc.staged, tc.v2))

			after, err := os.ReadFile(store)
			require.NoError(t, err)
			assert.Equal(t, string(before), string(after))
		})
	}
}

// The wiring: the opencode stager re-merges the file on 2.x even when the
// live PUT fails (nothing listens on the agent port here); the pi stager
// never touches an opencode auth store.
func TestNewCredentialStager_ResyncsAuthFileOnOpencodeV2Only(t *testing.T) {
	prev := agentdServerGeneration.Load()
	agentdServerGeneration.Store(true)
	t.Cleanup(func() { agentdServerGeneration.Store(prev) })

	for _, harness := range []string{"opencode", "pi"} {
		t.Run(harness, func(t *testing.T) {
			home, store := resyncFixture(t)
			getenv := func(k string) string {
				switch k {
				case "HOME":
					return home
				case envAgentdHarness:
					return harness
				}
				return ""
			}
			_ = newCredentialStager(getenv, "pw", nil)(context.Background(), tokenBatch())

			got, err := os.ReadFile(store)
			require.NoError(t, err)
			if harness == "opencode" {
				assert.NotContains(t, string(got), resyncCanary)
				assert.Contains(t, string(got), resyncToken)
			} else {
				assert.Contains(t, string(got), resyncCanary, "pi arm leaves the opencode store alone")
			}
		})
	}
}
