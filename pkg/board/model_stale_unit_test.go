// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package board

// model_stale_unit_test.go — the #2307 RESOLUTION lane's born-red
// stale/observability pins (design 0077 §6, §9 pin 12): the read-edge
// stamp (a resolved ref that misses the readable TTL-cached catalog
// stamps model_stale; the honest-unknown arms never stamp) and the
// application-time fallback (claimModelFor: a stale ref falls back to
// the workspace default = NO model key, with the loud WARN; an
// unreadable catalog applies verbatim; a hit applies qualified).
// These run over a zero-value Service + fakes — no DB: the stamp
// operates on the task's ALREADY-RESOLVED render, the claim walk
// degrades honestly when the store is unreachable.

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// captureWarns swaps the default slog logger for one that records Warn
// lines into a buffer (the never-silent rule's pin — the
// fleet_lifecycle_2265 pattern). Restored on cleanup.
func captureWarns(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelWarn})))
	t.Cleanup(func() { slog.SetDefault(prev) })
	return &buf
}

// TestModelStaleReadEdgeStamp (§9 pin 12, read edge): a resolved ref
// that MISSES the readable TTL-cached workspace catalog stamps
// Task.ModelStale. The honest-unknown arms NEVER stamp: no resolved
// ref, an unreadable catalog, a nil seam — never a fabricated false.
func TestModelStaleReadEdgeStamp(t *testing.T) {
	ctx := context.Background()

	readable := &fakeModelCatalogSource{catalogs: map[string][]ModelCatalogEntry{
		"ws": {{Provider: "openai", ID: "gpt-5.5"}},
	}}
	svc := &Service{modelCatalogSrc: readable, modelCatalog: map[string]cachedCatalog{}}

	// MISS ⇒ stamped.
	stale := &Task{ResolvedModel: &ResolvedModel{Model: ModelRef{Provider: "openai", ID: "ghost-model"}, Source: ModelSourceEpic}}
	svc.stampModelStale(ctx, "ws", stale)
	assert.True(t, stale.ModelStale, "a resolved ref the catalog no longer claims stamps model_stale")

	// HIT ⇒ not stamped.
	fresh := &Task{ResolvedModel: &ResolvedModel{Model: ModelRef{Provider: "openai", ID: "gpt-5.5"}, Source: ModelSourceProject}}
	svc.stampModelStale(ctx, "ws", fresh)
	assert.False(t, fresh.ModelStale, "a resolvable ref never stamps")

	// No resolved ref ⇒ never stamped (the chain was empty — the
	// honest-absence arm; there is nothing to be stale).
	empty := &Task{}
	svc.stampModelStale(ctx, "ws", empty)
	assert.False(t, empty.ModelStale, "no resolved ref ⇒ no stamp")

	// UNREADABLE catalog ⇒ no stamp (the honest unknown — a fabricated
	// false would lie about a live provider; a fabricated true would
	// lie about an unreachable one).
	unreadable := &fakeModelCatalogSource{err: errors.New("pod suspended")}
	svc2 := &Service{modelCatalogSrc: unreadable, modelCatalog: map[string]cachedCatalog{}}
	t2 := &Task{ResolvedModel: &ResolvedModel{Model: ModelRef{Provider: "openai", ID: "gpt-5.5"}, Source: ModelSourceCreator}}
	svc2.stampModelStale(ctx, "ws", t2)
	assert.False(t, t2.ModelStale, "an unreadable catalog never stamps — the honest unknown")

	// NIL seam ⇒ no stamp (role-blind posture).
	svc3 := &Service{}
	t3 := &Task{ResolvedModel: &ResolvedModel{Model: ModelRef{ID: "anything"}, Source: ModelSourceStory}}
	svc3.stampModelStale(ctx, "ws", t3)
	assert.False(t, t3.ModelStale)

	// BARE resolved ref (rendered as-stored over an unreadable window):
	// a readable catalog claiming the bare id's flat form resolves it —
	// not stale; not claiming it — stale.
	bare := &Task{ResolvedModel: &ResolvedModel{Model: ModelRef{ID: "gpt-5.5"}, Source: ModelSourceCreator}}
	svc.stampModelStale(ctx, "ws", bare)
	assert.False(t, bare.ModelStale, "a bare ref the catalog claims (flat form) is not stale")
	bareGhost := &Task{ResolvedModel: &ResolvedModel{Model: ModelRef{ID: "ghost-bare"}, Source: ModelSourceCreator}}
	svc.stampModelStale(ctx, "ws", bareGhost)
	assert.True(t, bareGhost.ModelStale, "a bare ref nobody claims stamps")
}

// TestModelStale_TTLCacheOneConsultPerWindow — the TTL cache (§6: one
// consult per workspace per call/window; the modelCacheTTL value): the
// first decoration consults the seam, the window's rest ride the cache,
// expiry re-consults. The unreadable verdict is cached TOO (no stamp
// storm against a dead pod).
func TestModelStale_TTLCacheOneConsultPerWindow(t *testing.T) {
	ctx := context.Background()

	src := &fakeModelCatalogSource{catalogs: map[string][]ModelCatalogEntry{
		"ws": {{Provider: "openai", ID: "gpt-5.5"}},
	}}
	svc := &Service{modelCatalogSrc: src, modelCatalog: map[string]cachedCatalog{}}

	stale := &Task{ResolvedModel: &ResolvedModel{Model: ModelRef{Provider: "openai", ID: "ghost"}, Source: ModelSourceEpic}}
	svc.stampModelStale(ctx, "ws", stale)
	svc.stampModelStale(ctx, "ws", stale)
	svc.stampModelStale(ctx, "ws", stale)
	assert.EqualValues(t, 1, src.calls.Load(), "one seam consult serves the TTL window")

	// Expire the window → the next decoration re-consults.
	svc.modelCatalogMu.Lock()
	c := svc.modelCatalog["ws"]
	c.fetchedAt = time.Now().Add(-2 * modelCatalogTTL)
	svc.modelCatalog["ws"] = c
	svc.modelCatalogMu.Unlock()
	svc.stampModelStale(ctx, "ws", stale)
	assert.EqualValues(t, 2, src.calls.Load(), "TTL expiry re-consults")

	// The unreadable verdict caches too (no re-probe storm).
	failing := &fakeModelCatalogSource{err: errors.New("dead")}
	svc4 := &Service{modelCatalogSrc: failing, modelCatalog: map[string]cachedCatalog{}}
	t4 := &Task{ResolvedModel: &ResolvedModel{Model: ModelRef{ID: "x"}, Source: ModelSourceStory}}
	svc4.stampModelStale(ctx, "ws", t4)
	svc4.stampModelStale(ctx, "ws", t4)
	assert.EqualValues(t, 1, failing.calls.Load(), "the unreadable verdict rides the cache window")
	assert.False(t, t4.ModelStale)
}

// TestStaleRefFallsBackToWorkspaceDefault (§9 pin 12, application): the
// §6 fallback authority — claimModelFor over a stale ref returns NIL
// (the dispatch then carries NO model key — the harness applies its own
// default) with the LOUD WARN naming the stale ref and the story; a
// hit applies the QUALIFIED ref; an unreadable catalog applies the
// resolved ref VERBATIM (optimistic — the set-time validation already
// ran; a readable miss is the stale class, an unreadable one is not).
func TestStaleRefFallsBackToWorkspaceDefault(t *testing.T) {
	ctx := context.Background()

	newClaim := func(model string) *Claim {
		return &Claim{
			WorkspaceID: "ws",
			Task:        &Task{ID: "t-1", ShortID: "tsk-1", ProjectID: "p-1", Model: model},
		}
	}

	// HIT ⇒ the qualified ref rides the claim.
	src := &fakeModelCatalogSource{catalogs: map[string][]ModelCatalogEntry{
		"ws": {{Provider: "thekaocloud", ID: "glm-5.3"}},
	}}
	svc := &Service{modelCatalogSrc: src, modelCatalog: map[string]cachedCatalog{}}
	ref, _ := svc.claimModelFor(ctx, newClaim("glm-5.3"))
	require.NotNil(t, ref, "a resolvable ref applies")
	assert.Equal(t, "thekaocloud/glm-5.3", ref.String(), "the qualified form rides (flat qualification normalized)")

	// MISS ⇒ nil + the loud WARN (the workspace default applies).
	warns := captureWarns(t)
	ghost, _ := svc.claimModelFor(ctx, newClaim("openai/ghost-model"))
	assert.Nil(t, ghost, "a stale ref falls back to the workspace default — NO model key rides the dispatch")
	logged := warns.String()
	assert.Contains(t, logged, "stale", "the fallback is LOUD")
	assert.Contains(t, logged, "openai/ghost-model", "the WARN names the stale ref")
	assert.Contains(t, logged, "tsk-1", "the WARN names the story")

	// UNREADABLE catalog at application ⇒ the resolved ref VERBATIM
	// (optimistic — set-time validation already ran).
	svc2 := &Service{modelCatalogSrc: &fakeModelCatalogSource{err: errors.New("pod suspended")}, modelCatalog: map[string]cachedCatalog{}}
	ref, _ = svc2.claimModelFor(ctx, newClaim("openai/whatever"))
	require.NotNil(t, ref, "an unreadable catalog is NOT the stale class — the ref applies")
	assert.Equal(t, "openai/whatever", ref.String())

	// EMPTY chain ⇒ nil (byte-identical dispatch — today's semantics).
	svc3 := &Service{modelCatalogSrc: &fakeModelCatalogSource{catalogs: map[string][]ModelCatalogEntry{
		"ws": {{Provider: "openai", ID: "gpt-5.5"}},
	}}, modelCatalog: map[string]cachedCatalog{}}
	refEmpty, srcEmpty := svc3.claimModelFor(ctx, newClaim(""))
	assert.Nil(t, refEmpty, "an empty chain carries no model key")
	assert.Empty(t, srcEmpty, "no applied model ⇒ no source (the pair describes the APPLIED model)")

	// nil claim / nil task ⇒ nil (the inert guard).
	refNil, srcNil := svc3.claimModelFor(ctx, nil)
	assert.Nil(t, refNil)
	assert.Empty(t, srcNil)
	refNoTask, _ := svc3.claimModelFor(ctx, &Claim{WorkspaceID: "ws"})
	assert.Nil(t, refNoTask)

	// The stale-fallback WARN renders the source-tagged vocabulary the
	// design names (§6: source-tagged).
	assert.True(t, strings.Contains(logged, "source=story"), "the WARN carries the chain source tag, got %q", logged)
}
