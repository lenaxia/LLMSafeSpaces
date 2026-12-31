// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"hash/fnv"
	"testing"
)

// Test phrases for harness ids (owner decision 2026-12-31: full session
// ids are retired — tool outputs carry the phrase, inputs refuse raw
// ids). Fixtures that address or assert on sessions map their harness
// ids to these deterministic phrases in the replica.

var (
	testPhraseAdj  = []string{"amber", "brisk", "calm", "dusty", "eager", "fuzzy", "gentle", "hollow", "ivory", "jolly", "keen", "lucid", "mellow", "noble", "olive", "proud"}
	testPhraseNoun = []string{"anchor", "badger", "cedar", "dune", "ember", "falcon", "grove", "heron", "island", "jasper", "kettle", "lantern", "meadow", "nectar", "orchid", "pebble"}
	testPhraseVerb = []string{"aligns", "blinks", "carves", "drifts", "echoes", "floats", "glides", "hums", "ignites", "juggles", "knits", "leaps", "mends", "nods", "orbits", "paints"}
)

// testPhrase is the deterministic test phrase for a harness id.
func testPhrase(harnessID string) string {
	h := fnv.New32a()
	_, _ = h.Write([]byte(harnessID))
	v := h.Sum32()
	return testPhraseAdj[v&15] + "-" + testPhraseNoun[(v>>4)&15] + "-" + testPhraseVerb[(v>>8)&15]
}

// withPhrases installs a fresh replica mapping every given harness id
// to its testPhrase and returns the store (more ids can be added with
// putPhrases).
func withPhrases(t *testing.T, harnessIDs ...string) *sessionShortIDStore {
	t.Helper()
	store := withShortIDStore(t)
	putPhrases(t, store, harnessIDs...)
	return store
}

// putPhrases maps each harness id to its testPhrase in the store.
func putPhrases(t *testing.T, store *sessionShortIDStore, harnessIDs ...string) {
	t.Helper()
	for _, id := range harnessIDs {
		p := testPhrase(id)
		if got, ok := store.resolveShortID(p); ok && got != id {
			t.Fatalf("test phrase collision: %q maps %q and %q", p, got, id)
		}
		store.put(p, id)
	}
}

// phrasesOf maps harness ids to their test phrases.
func phrasesOf(ids ...string) []string {
	out := make([]string, len(ids))
	for i, id := range ids {
		out[i] = testPhrase(id)
	}
	return out
}

// withPhraseReplica installs a fresh replica in which every session the
// fake has born — and every one it births later — is known under its
// testPhrase (the registered-workspace steady state).
func (f *fakeAgent) withPhraseReplica(t *testing.T) *sessionShortIDStore {
	t.Helper()
	store := withShortIDStore(t)
	f.mu.Lock()
	ids := make([]string, 0, len(f.titles))
	for id := range f.titles {
		ids = append(ids, id)
	}
	f.phraseStore = store
	f.mu.Unlock()
	putPhrases(t, store, ids...)
	return store
}

// harnessOf resolves an emitted phrase back to its harness id through
// the replica (the test-side join for fixtures keyed by harness id).
func harnessOf(t *testing.T, store *sessionShortIDStore, phrase string) string {
	t.Helper()
	id, ok := store.resolveShortID(phrase)
	if !ok {
		t.Fatalf("phrase %q is not replica-known", phrase)
	}
	return id
}
