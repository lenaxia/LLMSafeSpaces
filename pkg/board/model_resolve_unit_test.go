// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package board

// model_resolve_unit_test.go — the #2307 RESOLUTION lane's born-red
// chain pins (design 0077 §3, §9 pin 4): the PURE resolution chain,
// pinnable without a DB. One pin per fallback level, exact-match at
// each; the all-empty honest-absence arm; the source vocabulary.
// Also: parseModelRef (trim + FIRST-"/" split + the cap) and
// qualifyModelRef (bare → first-claiming provider, qualified passes on
// hit) — the normalization the write belt and the read edge share.

import (
	"context"

	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestResolveChain_StoryWins — the chain's first level: a story's OWN
// override wins over every level below it, whatever they carry (§9
// pin 4, story level). Source renders the exact "story" vocabulary.
func TestResolveChain_StoryWins(t *testing.T) {
	rm := resolveModelRef(
		strp("thekaocloud/glm-5.3"),
		strp("openai/gpt-5.5"),
		strp("anthropic/claude-opus-4"),
		strp("google/gemini-3"),
	)
	require.NotNil(t, rm, "a story-level override resolves")
	assert.Equal(t, "thekaocloud", rm.Model.Provider)
	assert.Equal(t, "glm-5.3", rm.Model.ID)
	assert.Equal(t, ModelSourceStory, rm.Source)
}

// TestResolveChain_StoryEmptyFallsToEpic — an empty ("" — the tri-state's
// CLEAR value) story level is NOT a winner: the chain falls through to
// the epic. The empty string is honest absence at the chain walk, never
// a "keep my own nothing" veto (the R2 semantics: no denormalization,
// the chain resolves fresh at every read).
func TestResolveChain_StoryEmptyFallsToEpic(t *testing.T) {
	rm := resolveModelRef(
		strp(""),
		strp("openai/gpt-5.5"),
		strp("anthropic/claude-opus-4"),
		strp("google/gemini-3"),
	)
	require.NotNil(t, rm)
	assert.Equal(t, "openai", rm.Model.Provider)
	assert.Equal(t, "gpt-5.5", rm.Model.ID)
	assert.Equal(t, ModelSourceEpic, rm.Source)
}

// TestResolveChain_EpicFallback — no story value (nil), the epic's OWN
// override wins. Source "epic".
func TestResolveChain_EpicFallback(t *testing.T) {
	rm := resolveModelRef(
		nil,
		strp("openai/gpt-5.5"),
		strp("anthropic/claude-opus-4"),
		strp("google/gemini-3"),
	)
	require.NotNil(t, rm)
	assert.Equal(t, "openai/gpt-5.5", rm.Model.String())
	assert.Equal(t, ModelSourceEpic, rm.Source)
}

// TestResolveChain_ProjectFallback — neither story nor epic carries a
// value: the project's config-key override wins. Source "project".
func TestResolveChain_ProjectFallback(t *testing.T) {
	rm := resolveModelRef(
		nil, nil,
		strp("anthropic/claude-opus-4"),
		strp("google/gemini-3"),
	)
	require.NotNil(t, rm)
	assert.Equal(t, "anthropic/claude-opus-4", rm.Model.String())
	assert.Equal(t, ModelSourceProject, rm.Source)
}

// TestResolveChain_CreatorSnapshot — the bottom level: a bare flat id
// captured at project create (the R1 snapshot; the catalog may have
// been unreachable at capture, so the snapshot may store flat). Source
// "creator".
func TestResolveChain_CreatorSnapshot(t *testing.T) {
	rm := resolveModelRef(nil, nil, nil, strp("glm-5.3-flash"))
	require.NotNil(t, rm)
	assert.Equal(t, "", rm.Model.Provider, "a bare snapshot stays bare at the pure walk — qualification is the catalog's job, never the chain's")
	assert.Equal(t, "glm-5.3-flash", rm.Model.ID)
	assert.Equal(t, ModelSourceCreator, rm.Source)
}

// TestResolveChain_AllEmptyNil — every level empty ⇒ nil: the honest
// absence arm. The dispatch then carries NO model key and the harness
// applies its own default (identical to today's behavior, §1.1). A
// fabricated default here would silently change what every existing
// board worker runs on.
func TestResolveChain_AllEmptyNil(t *testing.T) {
	assert.Nil(t, resolveModelRef(nil, nil, nil, nil), "all levels nil ⇒ no resolution")
	assert.Nil(t, resolveModelRef(strp(""), strp(""), strp(""), strp("")), "all levels empty ⇒ no resolution (empty is absence, not a winner)")
}

// TestResolveChain_SourceVocabularyExact — the four source values are
// the wire contract (R5: agents see which level drives their model).
// The vocabulary is exact and closed.
func TestResolveChain_SourceVocabularyExact(t *testing.T) {
	assert.Equal(t, "story", ModelSourceStory)
	assert.Equal(t, "epic", ModelSourceEpic)
	assert.Equal(t, "project", ModelSourceProject)
	assert.Equal(t, "creator", ModelSourceCreator)
}

// TestParseModelRef — the persisted-selection form's parser: trim, split
// on the FIRST "/" ("a/b/c" = provider a, model b/c — the
// models_handler convention), the ModelRefMax cap, the malformed class.
func TestParseModelRef(t *testing.T) {
	// Qualified: first-slash split.
	ref, ok := parseModelRef("thekaocloud/glm-5.3")
	require.True(t, ok)
	assert.Equal(t, ModelRef{Provider: "thekaocloud", ID: "glm-5.3"}, ref)

	// Slash-in-model ids survive: "a/b/c" = provider a, model b/c.
	ref, ok = parseModelRef("openrouter/vendor/model")
	require.True(t, ok)
	assert.Equal(t, ModelRef{Provider: "openrouter", ID: "vendor/model"}, ref)

	// Bare flat id: provider empty.
	ref, ok = parseModelRef("glm-5.3-flash")
	require.True(t, ok)
	assert.Equal(t, ModelRef{ID: "glm-5.3-flash"}, ref)

	// Trim-aware.
	ref, ok = parseModelRef("  openai/gpt-5.5  ")
	require.True(t, ok, "surrounding whitespace trims")
	assert.Equal(t, ModelRef{Provider: "openai", ID: "gpt-5.5"}, ref)

	// Malformed: empty, whitespace-only, empty model half, empty
	// provider half, over-cap.
	_, ok = parseModelRef("")
	assert.False(t, ok, "the empty string is absence, not a ref")
	_, ok = parseModelRef("   ")
	assert.False(t, ok, "whitespace-only is absence")
	_, ok = parseModelRef("openai/")
	assert.False(t, ok, "a qualified ref with an empty model half is malformed")
	_, ok = parseModelRef("/gpt-5.5")
	assert.False(t, ok, "a leading slash carries no provider — malformed, never a bare id")
	_, ok = parseModelRef("/" + string(make([]byte, 0)) + "x")
	assert.False(t, ok, "a lone slash is malformed")
	_, ok = parseModelRef("a/" + string(make([]byte, ModelRefMax)))
	assert.False(t, ok, "over the ModelRefMax cap ⇒ malformed")

	// At-cap is legal.
	atCap := "openai/" + string(make([]byte, ModelRefMax-7))
	ref, ok = parseModelRef(atCap)
	require.True(t, ok, "exactly ModelRefMax bytes parse")
	assert.Equal(t, ModelRefMax, len(ref.String()))
}

// TestQualifyModelRef — the catalog-facing normalization: a bare id
// resolves through the FIRST-claiming provider (catalog order); a
// qualified ref passes through on a catalog hit and FAILS on a miss.
func TestQualifyModelRef(t *testing.T) {
	catalog := []ModelCatalogEntry{
		{Provider: "thekaocloud", ID: "glm-5.3-flash"},
		{Provider: "thekaocloud", ID: "glm-5.3"},
		{Provider: "openai", ID: "glm-5.3"}, // the second claimer — first-claiming wins
		{Provider: "openai", ID: "gpt-5.5"},
	}

	// Bare hit → qualified via the FIRST-claiming provider.
	q, ok := qualifyModelRef(ModelRef{ID: "glm-5.3"}, catalog)
	require.True(t, ok)
	assert.Equal(t, ModelRef{Provider: "thekaocloud", ID: "glm-5.3"}, q)

	// Qualified hit → passes through unchanged.
	q, ok = qualifyModelRef(ModelRef{Provider: "openai", ID: "gpt-5.5"}, catalog)
	require.True(t, ok)
	assert.Equal(t, ModelRef{Provider: "openai", ID: "gpt-5.5"}, q)

	// Qualified miss → not ok (the stale class at application; the
	// GuardInput class at set time when the catalog is readable).
	_, ok = qualifyModelRef(ModelRef{Provider: "gone", ID: "removed-model"}, catalog)
	assert.False(t, ok, "a qualified ref no provider claims misses")

	// Bare miss → not ok.
	_, ok = qualifyModelRef(ModelRef{ID: "no-such-model"}, catalog)
	assert.False(t, ok)

	// Empty catalog: everything misses.
	_, ok = qualifyModelRef(ModelRef{ID: "glm-5.3"}, nil)
	assert.False(t, ok)
	_, ok = qualifyModelRef(ModelRef{Provider: "openai", ID: "gpt-5.5"}, nil)
	assert.False(t, ok)
}

// TestReentryModelFor_NoStoreErrorsUp (the round-1 advisory's committed
// pin): the re-entry authority on a store-less Service ERRORS UP with a
// nil ref — a switch without the resolution authority refuses to
// fabricate (never the nil no-op a missing chain level would be). The
// pool-less shape is also the wiring-defect arm the app.go closure
// mirrors (an unwired board service errors, never silently delivers).
func TestReentryModelFor_NoStoreErrorsUp(t *testing.T) {
	svc := &Service{}
	ref, err := svc.ReentryModelFor(context.Background(), "tsk-1")
	require.Error(t, err, "a store-less re-entry resolve refuses to fabricate")
	require.Nil(t, ref, "no ref rides a refused resolve")
	require.Contains(t, err.Error(), "no store wired", "the error names the refuse-to-fabricate arm")
}

// TestClosestModelRefs — the did-you-mean builder (§4's closestModelRefs,
// the suggestTop3 discipline): bounded to n, best-first, over the
// catalog's qualified refs, never crossing a scope boundary (the
// suggestions come from the caller's catalog — workspace-scoped by
// construction).
func TestClosestModelRefs(t *testing.T) {
	catalog := []ModelCatalogEntry{
		{Provider: "thekaocloud", ID: "glm-5.3-flash"},
		{Provider: "thekaocloud", ID: "glm-5.3"},
		{Provider: "openai", ID: "gpt-5.5"},
		{Provider: "openai", ID: "gpt-5.5-mini"},
		{Provider: "anthropic", ID: "claude-opus-4"},
	}

	got := closestModelRefs(ModelRef{Provider: "thekaocloud", ID: "glm-5.3-flas"}, catalog, 3)
	require.NotEmpty(t, got, "a near-miss ref gets suggestions")
	assert.LessOrEqual(t, len(got), 3)
	assert.Contains(t, got, "thekaocloud/glm-5.3-flash")

	// A wild miss still suggests from the catalog (bounded, best-first) —
	// the remedy is the same: name a ref the workspace carries.
	got = closestModelRefs(ModelRef{Provider: "openai", ID: "gpt-5.5"}, catalog, 3)
	assert.LessOrEqual(t, len(got), 3)
	for _, s := range got {
		assert.Contains(t, s, "/", "suggestions render the qualified form")
	}

	// Empty catalog: no suggestions, no fabrication.
	assert.Empty(t, closestModelRefs(ModelRef{ID: "glm-5.3"}, nil, 3))
}
