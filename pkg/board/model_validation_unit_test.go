// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package board

// model_validation_unit_test.go — the #2307 RESOLUTION lane's born-red
// validation-belt pins (design 0077 §4, §9 pin 7): the SET-path belt's
// error classes over a FAKE catalog source (no DB — the belt is pure
// service logic over the seam). The write-site WIRING (CreateTask /
// UpdateTask / CreateEpic / UpdateEpic / SetProjectBoardConfig refuse
// BEFORE any write) is pinned in model_resolve_integration_test.go.

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fakeModelCatalogSource is the belt's fake: per-workspace catalogs (the
// workspace-scoping IS the seam's contract) or a configured error (the
// degraded verdict).
type fakeModelCatalogSource struct {
	catalogs map[string][]ModelCatalogEntry
	err      error
	calls    atomic.Int64
}

func (f *fakeModelCatalogSource) WorkspaceModelCatalog(_ context.Context, workspaceID string) ([]ModelCatalogEntry, error) {
	f.calls.Add(1)
	if f.err != nil {
		return nil, f.err
	}
	return f.catalogs[workspaceID], nil
}

// TestValidateModelRef_RefusedWithDidYouMean — a readable catalog + an
// unresolvable ref ⇒ GuardInput with the did-you-mean built from THIS
// workspace's catalog (3 suggestions, bounded, best-first); another
// workspace's entries never leak into the suggestions (the
// scopeCandidates discipline — suggestions never cross authorization
// boundaries).
func TestValidateModelRef_RefusedWithDidYouMean(t *testing.T) {
	ctx := context.Background()
	src := &fakeModelCatalogSource{catalogs: map[string][]ModelCatalogEntry{
		"ws-a": {
			{Provider: "openai", ID: "gpt-5.5-turbo-a"},
			{Provider: "openai", ID: "gpt-5.5-turbo-b"},
			{Provider: "openai", ID: "gpt-5.5-turbo-c"},
			{Provider: "anthropic", ID: "claude-opus-4"},
		},
		"ws-b": {
			{Provider: "other", ID: "wildly-different-model"},
		},
	}}
	svc := &Service{modelCatalogSrc: src, modelCatalog: map[string]cachedCatalog{}}

	_, err := svc.validateModelRef(ctx, "ws-a", "openai/gpt-5.5-turbo-x")
	require.Error(t, err, "an unresolvable ref refuses at set time")
	guard, ok := err.(*GuardError)
	require.True(t, ok, "the refusal renders GuardInput (400), got %T", err)
	assert.Equal(t, GuardInput, guard.Code)
	assert.Contains(t, guard.Detail, "openai/gpt-5.5-turbo-x", "the refusal names the offending ref")
	assert.Contains(t, guard.Detail, "did you mean", "the refusal carries the did-you-mean")

	// THREE suggestions from THIS workspace's catalog, in the wire text.
	count := 0
	for _, near := range []string{"gpt-5.5-turbo-a", "gpt-5.5-turbo-b", "gpt-5.5-turbo-c"} {
		if strings.Contains(guard.Detail, "openai/"+near) {
			count++
		}
	}
	assert.Equal(t, 3, count, "the did-you-mean carries the workspace's three near misses, got %q", guard.Detail)
	assert.NotContains(t, guard.Detail, "wildly-different-model", "another workspace's catalog never leaks")

	// Workspace-scoped by construction: the same miss in ws-b has no
	// near miss to suggest — the refusal carries the offending ref and
	// NOTHING else (suggestions never cross authorization boundaries).
	_, err = svc.validateModelRef(ctx, "ws-b", "openai/gpt-5.5-turbo-x")
	require.Error(t, err)
	assert.NotContains(t, err.Error(), "did you mean", "ws-b's catalog has no near miss — no suggestions, never another workspace's")

	// An unrelated far miss still refuses — with whatever the bound
	// admits (possibly nothing; the refusal never fabricates).
	_, err = svc.validateModelRef(ctx, "ws-a", "openai/zzzzzzzzzzzzz")
	require.Error(t, err)
	guard, ok = err.(*GuardError)
	require.True(t, ok)
	assert.Equal(t, GuardInput, guard.Code)
}

// TestValidateModelRef_FlatQualifiedViaFirstClaimingProvider — a bare
// flat id that the catalog claims stores QUALIFIED (the
// first-claiming-provider class; flat storage would push the ambiguity
// to every read). A qualified hit passes through unchanged.
func TestValidateModelRef_FlatQualifiedViaFirstClaimingProvider(t *testing.T) {
	ctx := context.Background()
	src := &fakeModelCatalogSource{catalogs: map[string][]ModelCatalogEntry{
		"ws": {
			{Provider: "thekaocloud", ID: "glm-5.3"},
			{Provider: "openai", ID: "glm-5.3"}, // the second claimer
			{Provider: "openai", ID: "gpt-5.5"},
			{Provider: "openai", ID: "gpt-5.5-turbo-a"}, // the bare-miss's near neighbor
		},
	}}
	svc := &Service{modelCatalogSrc: src, modelCatalog: map[string]cachedCatalog{}}

	// Bare hit ⇒ QUALIFIED via the FIRST-claiming provider.
	stored, err := svc.validateModelRef(ctx, "ws", "glm-5.3")
	require.NoError(t, err)
	assert.Equal(t, "thekaocloud/glm-5.3", stored, "flat storage is normalized to the qualified form at set time")

	// Qualified hit ⇒ passes through (qualified is preferred).
	stored, err = svc.validateModelRef(ctx, "ws", "openai/gpt-5.5")
	require.NoError(t, err)
	assert.Equal(t, "openai/gpt-5.5", stored)

	// A qualified miss (provider known, model not claimed) refuses.
	_, err = svc.validateModelRef(ctx, "ws", "openai/no-such-model")
	require.Error(t, err, "a qualified ref nobody claims refuses")

	// A bare miss refuses with did-you-mean.
	_, err = svc.validateModelRef(ctx, "ws", "gpt-5.5-turbo-x")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "did you mean")
}

// TestValidateModelRef_CatalogUnreadablePersistsOptimistic — the
// optimistic-persist arm (§1.3a, the PUT /model precedent): a catalog
// READ ERROR lands the parsed value verbatim with the loud WARN, never
// a 400 against a catalog we could not read. A nil seam is the OPPOSITE
// arm: model-bearing writes REFUSE (the validatePersonaRoleRefs wording
// adapted — this deployment can never honor the ref).
func TestValidateModelRef_CatalogUnreadablePersistsOptimistic(t *testing.T) {
	ctx := context.Background()

	// Catalog ERROR ⇒ (parsed raw, nil error) — the write lands.
	failing := &fakeModelCatalogSource{err: errors.New("pod suspended: transport dead")}
	svc := &Service{modelCatalogSrc: failing, modelCatalog: map[string]cachedCatalog{}}
	stored, err := svc.validateModelRef(ctx, "ws", "glm-5.3-flash")
	require.NoError(t, err, "never a 400 against a catalog we could not read")
	assert.Equal(t, "glm-5.3-flash", stored, "the parsed value lands verbatim (unvalidated)")
	stored, err = svc.validateModelRef(ctx, "ws", "thekaocloud/glm-5.3-flash")
	require.NoError(t, err)
	assert.Equal(t, "thekaocloud/glm-5.3-flash", stored, "a qualified ref lands verbatim too")
	assert.Positive(t, failing.calls.Load(), "the seam was consulted (the WARN is not fabricated)")

	// Malformed STILL refuses even on the optimistic arm — parse is
	// local, no catalog involved.
	_, err = svc.validateModelRef(ctx, "ws", "openai/")
	require.Error(t, err, "a malformed ref refuses regardless of catalog health")
	guard, ok := err.(*GuardError)
	require.True(t, ok)
	assert.Equal(t, GuardInput, guard.Code)

	// NIL SEAM ⇒ refuse (the role-blind posture: model-bearing writes
	// cannot be honored by this deployment).
	svc = &Service{}
	_, err = svc.validateModelRef(ctx, "ws", "glm-5.3-flash")
	require.Error(t, err, "a model-bearing write over a nil seam refuses")
	guard, ok = err.(*GuardError)
	require.True(t, ok, "the nil-seam refusal renders GuardInput, got %T", err)
	assert.Equal(t, GuardInput, guard.Code)
	assert.Contains(t, guard.Detail, "glm-5.3-flash")

	// Malformed over a nil seam reports the MALFORMED class (parse
	// precedes the seam check).
	_, err = svc.validateModelRef(ctx, "ws", "   ")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "malformed", "the empty string is absence — malformed, never a nil-seam refusal")
}

// TestValidateModelRef_MalformedClasses — the schema-level malformed
// vocabulary (§4's class 1) at the belt: the refusal names the expected
// form.
func TestValidateModelRef_MalformedClasses(t *testing.T) {
	ctx := context.Background()
	svc := &Service{modelCatalogSrc: &fakeModelCatalogSource{catalogs: map[string][]ModelCatalogEntry{
		"ws": {{Provider: "openai", ID: "gpt-5.5"}},
	}}, modelCatalog: map[string]cachedCatalog{}}

	for _, bad := range []string{"openai/", "/gpt-5.5", "   ", ""} {
		_, err := svc.validateModelRef(ctx, "ws", bad)
		require.Error(t, err, "ref %q must refuse", bad)
		guard, ok := err.(*GuardError)
		require.True(t, ok, "ref %q renders GuardInput, got %T", bad, err)
		assert.Equal(t, GuardInput, guard.Code)
		assert.Contains(t, guard.Detail, "malformed", "the refusal names the expected form")
	}

	// Over-cap rides the same class.
	_, err := svc.validateModelRef(ctx, "ws", "openai/"+strings.Repeat("m", ModelRefMax))
	require.Error(t, err)
	assert.Contains(t, err.Error(), fmt.Sprintf("%d", ModelRefMax), "the refusal names the bound")
}
