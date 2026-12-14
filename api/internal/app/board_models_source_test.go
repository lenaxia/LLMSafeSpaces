// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package app

// board_models_source_test.go — the #2307 RESOLUTION lane's app-concrete
// pin (design 0077 §4): the board's ModelCatalogSource concrete adapts
// the harness ModelClient interchange (the typed agent.ModelCatalog) to
// the neutral sorted entries pkg/board's qualifyModelRef needs, with the
// userID resolved to the WORKSPACE'S OWNER (never an acting worker) and
// the degraded verdicts surfacing as errors (the optimistic-persist /
// no-stamp arms in pkg/board).

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/pkg/agent"
	"github.com/lenaxia/llmsafespaces/pkg/board"
)

// fakeModelsClient is the ModelClient half: records the userID it was
// called with (the owner-not-actor pin) and answers the configured
// catalog / error.
type fakeModelsClient struct {
	gotUserID    string
	gotWorkspace string
	catalog      *agent.ModelCatalog
	err          error
}

func (f *fakeModelsClient) ListModels(ctx context.Context, userID, workspaceID string) (*agent.ModelCatalog, error) {
	f.gotUserID, f.gotWorkspace = userID, workspaceID
	return f.catalog, f.err
}

func (f *fakeModelsClient) PatchConfig(ctx context.Context, userID, workspaceID string, config map[string]any) error {
	return errors.New("the board never patches config (the spawn-bounded contract, design 0077 §5.4)")
}

func boolPtr(b bool) *bool { return &b }

func visionFalse() *bool { v := false; return &v }

// TestBoardModelsCatalogSource_ProjectsSortedEntries — the typed
// catalog projects to the board's neutral entries in DETERMINISTIC
// (provider, id) order: qualifyModelRef's first-claiming-provider rule
// must not race a map-ordered feed. The provider-local model KEY may
// differ from the model's own ID — the projection carries the ID (the
// persisted-selection form).
func TestBoardModelsCatalogSource_ProjectsSortedEntries(t *testing.T) {
	client := &fakeModelsClient{catalog: &agent.ModelCatalog{
		Connected: []string{"openai"},
		Providers: []agent.ModelProviderEntry{
			{ID: "openai", Models: map[string]agent.ModelEntry{
				"zeta":  {ID: "gpt-5.5", Name: "GPT", SupportsVision: visionFalse()},
				"alpha": {ID: "gpt-4.1", Name: "GPT small"},
			}},
			{ID: "thekaocloud", Models: map[string]agent.ModelEntry{
				"k1": {ID: "glm-5.3", Name: "GLM", SupportsVision: boolPtr(true)},
			}},
		},
	}}
	src := &boardModelsCatalogSource{
		client:  client,
		ownerOf: func(ctx context.Context, workspaceID string) (string, error) { return "owner-user", nil },
	}

	entries, err := src.WorkspaceModelCatalog(context.Background(), "ws-1")
	require.NoError(t, err)
	require.Len(t, entries, 3, "the provider-local map keys do not duplicate rows — the model IDs do")
	assert.Equal(t, []board.ModelCatalogEntry{
		{Provider: "openai", ID: "gpt-4.1"},
		{Provider: "openai", ID: "gpt-5.5"},
		{Provider: "thekaocloud", ID: "glm-5.3"},
	}, entries, "sorted (provider, id) — the first-claiming-provider order is deterministic")
	assert.Equal(t, "owner-user", client.gotUserID, "the catalog reads ride the WORKSPACE'S OWNER")
	assert.Equal(t, "ws-1", client.gotWorkspace)
}

// TestBoardModelsCatalogSource_DegradedVerdicts — the degraded classes
// surface as ERRORS (pkg/board's optimistic-persist arm and the stale
// stamp's no-starm arm answer on the error, never on a fabricated
// catalog): an owner lookup failure, a transport failure, a nil
// catalog.
func TestBoardModelsCatalogSource_DegradedVerdicts(t *testing.T) {
	// Owner lookup failure (the real wiring's boardWorkspaceOwner wraps
	// the message; the fake surfaces its own — the pin's subject is the
	// degraded CLASS: an unknown workspace errors, never a fabricated
	// catalog).
	src := &boardModelsCatalogSource{
		client: &fakeModelsClient{},
		ownerOf: func(ctx context.Context, workspaceID string) (string, error) {
			return "", errors.New("no such workspace")
		},
	}
	_, err := src.WorkspaceModelCatalog(context.Background(), "ws-ghost")
	require.Error(t, err, "an unknown workspace surfaces the error — never a fabricated catalog")
	assert.Contains(t, err.Error(), "no such workspace")

	// Transport failure.
	src2 := &boardModelsCatalogSource{
		client:  &fakeModelsClient{err: errors.New("pod suspended")},
		ownerOf: func(ctx context.Context, workspaceID string) (string, error) { return "owner", nil },
	}
	_, err = src2.WorkspaceModelCatalog(context.Background(), "ws-1")
	require.Error(t, err, "a transport failure surfaces (the optimistic arm's input)")

	// Nil catalog = "no catalog" (the degraded verdict).
	src3 := &boardModelsCatalogSource{
		client:  &fakeModelsClient{catalog: nil},
		ownerOf: func(ctx context.Context, workspaceID string) (string, error) { return "owner", nil },
	}
	_, err = src3.WorkspaceModelCatalog(context.Background(), "ws-1")
	require.Error(t, err, "a nil catalog surfaces — an empty-but-nil answer is NOT a valid empty vocabulary")

	// Empty catalog = valid, connected-nothing (a real empty vocabulary).
	src4 := &boardModelsCatalogSource{
		client:  &fakeModelsClient{catalog: &agent.ModelCatalog{}},
		ownerOf: func(ctx context.Context, workspaceID string) (string, error) { return "owner", nil },
	}
	entries, err := src4.WorkspaceModelCatalog(context.Background(), "ws-1")
	require.NoError(t, err)
	assert.Empty(t, entries, "an empty catalog is a valid connected-nothing answer")
}

// TestBoardModelsCatalogSource_SatisfiesBoardSeam — the concrete
// satisfies the board's seam interface at compile time (the app wiring
// contract).
func TestBoardModelsCatalogSource_SatisfiesBoardSeam(t *testing.T) {
	var src board.ModelCatalogSource = &boardModelsCatalogSource{}
	assert.NotNil(t, src)
}
