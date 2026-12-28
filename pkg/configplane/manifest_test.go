// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package configplane

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func d(kind Kind, key, hash string) Desired {
	return Desired{Kind: kind, Key: key, Hash: hash, RestartClass: RestartReload}
}

func TestNext_FirstBuildIsRevOne(t *testing.T) {
	m, changed := Next("ws", nil, []Desired{d(KindMCP, "s1", "h1"), d(KindAllowDir, "/tmp/*", "a")}, 0)
	require.True(t, changed)
	assert.Equal(t, uint64(1), m.Rev)
	assert.Equal(t, "ws", m.WorkspaceID)
	require.Len(t, m.Entries, 2)
	// Sorted by (kind, key); every entry present at rev 1.
	assert.Equal(t, KindAllowDir, m.Entries[0].Kind)
	assert.Equal(t, KindMCP, m.Entries[1].Kind)
	for _, e := range m.Entries {
		assert.Equal(t, StatePresent, e.State)
		assert.Equal(t, uint64(1), e.Rev)
	}
}

func TestNext_EmptyFirstBuildStillMintsRev(t *testing.T) {
	m, changed := Next("ws", nil, nil, 0)
	require.True(t, changed)
	assert.Equal(t, uint64(1), m.Rev)
	assert.Empty(t, m.Entries)
}

func TestNext_UnchangedDesiredKeepsRev(t *testing.T) {
	prev, _ := Next("ws", nil, []Desired{d(KindMCP, "s1", "h1")}, 0)
	next, changed := Next("ws", &prev, []Desired{d(KindMCP, "s1", "h1")}, 0)
	assert.False(t, changed)
	assert.Equal(t, prev, next)
}

func TestNext_HashChangeBumpsRevAndEntryRev(t *testing.T) {
	prev, _ := Next("ws", nil, []Desired{d(KindMCP, "s1", "h1"), d(KindMCP, "s2", "x")}, 0)
	next, changed := Next("ws", &prev, []Desired{d(KindMCP, "s1", "h2"), d(KindMCP, "s2", "x")}, 0)
	require.True(t, changed)
	assert.Equal(t, uint64(2), next.Rev)
	e1, _ := next.Lookup(KindMCP, "s1")
	e2, _ := next.Lookup(KindMCP, "s2")
	assert.Equal(t, uint64(2), e1.Rev, "a rehashed entry carries the new rev")
	assert.Equal(t, uint64(1), e2.Rev, "an unchanged entry keeps its last-changed rev")
}

func TestNext_RestartClassChangeBumpsRev(t *testing.T) {
	prev, _ := Next("ws", nil, []Desired{d(KindCredential, "c", "h")}, 0)
	next, changed := Next("ws", &prev, []Desired{{Kind: KindCredential, Key: "c", Hash: "h", RestartClass: RestartProcess}}, 0)
	require.True(t, changed)
	assert.Equal(t, uint64(2), next.Rev)
}

// A removed entry becomes a removed record (a tombstone) at the rev that
// removed it and is kept for exactly `retention` revisions.
func TestNext_RemovedRecordKeptForNRevisions(t *testing.T) {
	const n = 3
	m, _ := Next("ws", nil, []Desired{d(KindMCP, "gone", "g"), d(KindAllowDir, "a", "0")}, n)
	m, changed := Next("ws", &m, []Desired{d(KindAllowDir, "a", "0")}, n) // rev 2 removes "gone"
	require.True(t, changed)
	rec, ok := m.Lookup(KindMCP, "gone")
	require.True(t, ok)
	assert.Equal(t, StateRemoved, rec.State)
	assert.Equal(t, uint64(2), rec.Rev)
	assert.Equal(t, "g", rec.Hash, "the tombstone remembers what was removed")
	assert.NotContains(t, m.Present(), rec)

	// No-op builds never age a tombstone.
	for i := 0; i < 5; i++ {
		var ch bool
		m, ch = Next("ws", &m, []Desired{d(KindAllowDir, "a", "0")}, n)
		require.False(t, ch)
	}
	_, ok = m.Lookup(KindMCP, "gone")
	require.True(t, ok)

	// Real revisions 3 and 4 keep it (rev - removedRev < n); rev 5 drops it.
	for _, step := range []struct {
		rev  uint64
		kept bool
	}{{3, true}, {4, true}, {5, false}} {
		m, changed = Next("ws", &m, []Desired{d(KindAllowDir, "a", string(rune('0'+step.rev)))}, n)
		require.True(t, changed)
		require.Equal(t, step.rev, m.Rev)
		_, ok = m.Lookup(KindMCP, "gone")
		assert.Equal(t, step.kept, ok, "rev %d", step.rev)
	}
}

func TestNext_ReAddedEntryIsPresentAgain(t *testing.T) {
	m, _ := Next("ws", nil, []Desired{d(KindRole, "r", "1")}, 0)
	m, _ = Next("ws", &m, nil, 0)
	rec, _ := m.Lookup(KindRole, "r")
	require.Equal(t, StateRemoved, rec.State)
	m, changed := Next("ws", &m, []Desired{d(KindRole, "r", "1")}, 0)
	require.True(t, changed)
	e, ok := m.Lookup(KindRole, "r")
	require.True(t, ok)
	assert.Equal(t, StatePresent, e.State)
	assert.Equal(t, m.Rev, e.Rev)
	assert.Len(t, m.Entries, 1, "a re-added key replaces its tombstone")
}

func TestNext_DuplicateKeysFirstWins(t *testing.T) {
	m, _ := Next("ws", nil, []Desired{d(KindCredential, "k", "first"), d(KindCredential, "k", "second")}, 0)
	require.Len(t, m.Entries, 1)
	assert.Equal(t, "first", m.Entries[0].Hash)
}

func TestNext_DefaultRestartClassIsReload(t *testing.T) {
	m, _ := Next("ws", nil, []Desired{{Kind: KindPrompt, Key: "admin", Hash: "h"}}, 0)
	assert.Equal(t, RestartReload, m.Entries[0].RestartClass)
}

func TestHashParts_LengthPrefixed(t *testing.T) {
	assert.NotEqual(t, HashParts("ab", "c"), HashParts("a", "bc"))
	assert.Equal(t, HashParts("x", "y"), HashParts("x", "y"))
}

func TestScope_ValidAndContains(t *testing.T) {
	assert.True(t, All().Valid())
	assert.True(t, Workspace("w").Valid())
	assert.False(t, Workspace("").Valid())
	assert.False(t, Workspaces().Valid(), "an empty workspace set has nothing to notify")
	assert.False(t, Workspaces("a", "").Valid())
	assert.True(t, Workspaces("a", "b").Valid())
	assert.False(t, Scope{Kind: "bogus", ID: "x"}.Valid())

	assert.True(t, All().Contains("w", "u", ""))
	assert.True(t, Workspace("w").Contains("w", "u", "o"))
	assert.False(t, Workspace("w").Contains("w2", "u", "o"))
	assert.True(t, Workspaces("a", "w").Contains("w", "", ""))
	assert.True(t, User("u").Contains("w", "u", ""))
	assert.False(t, User("u").Contains("w", "u2", ""))
	assert.True(t, Org("o").Contains("w", "u", "o"))
	assert.False(t, Org("o").Contains("w", "u", ""), "a personal workspace is never in an org scope")
}
