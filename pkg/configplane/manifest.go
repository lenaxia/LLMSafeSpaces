// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

// Package configplane is the config-delivery plane's desired state
// (session-antientropy design 02 §1.1 rows 5, 6a, 14, 18; story CF1).
//
// A workspace's desired configuration is ONE typed manifest built from
// Postgres: every MCP server, credential, allowed external directory,
// admin prompt and agent role the workspace should have, each as a
// keyed, content-hashed entry. The manifest is built, never written:
// writers change their own rows and then call Changed exactly once; the
// next build derives the new manifest.
//
// Removal is first-class: an entry that leaves the desired set stays in
// the manifest as a `removed` record (a durable tombstone, design §2.4)
// for RemovedRetention revisions, so a converge loop (CF2) can remove
// the effect even when it missed the revision that dropped the entry.
// That is the model's RemovedEntryEventuallyGone obligation
// (spec/tla/AE_ConfigDelivery.tla): "absent from a partial batch" is
// never evidence of removal, only an explicit removed record is.
//
// This package is pure (no I/O) so the API (builder) and agentd (CF2's
// converge loop) share one definition.
package configplane

import (
	"crypto/sha256"
	"encoding/hex"
	"sort"
	"strconv"
)

// Kind is the class of a manifest entry.
type Kind string

const (
	KindMCP        Kind = "mcp"
	KindCredential Kind = "credential"
	KindAllowDir   Kind = "allow_dir"
	KindPrompt     Kind = "prompt"
	KindRole       Kind = "role"
)

// Kinds lists every kind, in canonical order.
var Kinds = []Kind{KindMCP, KindCredential, KindAllowDir, KindPrompt, KindRole}

// State is an entry's lifecycle state in a manifest revision.
type State string

const (
	StatePresent State = "present"
	StateRemoved State = "removed"
)

// RestartClass says what the harness must do before an applied change
// is live (design §2.6 Effector). It is carried per entry so the
// converge loop decides per change, not per file (B-G1: the file-level
// restartRequired was dropped).
type RestartClass string

const (
	// RestartNone: the change is live as soon as it is applied.
	RestartNone RestartClass = "none"
	// RestartReload: the harness must re-read its config (opencode
	// dispose / instance reload) before the change is live. MCP servers,
	// permission rules, prompts, agent roles and staged provider
	// credentials are in this class today.
	RestartReload RestartClass = "reload"
	// RestartProcess: the harness process must restart (the env file
	// changed: env-secret / api-key types).
	RestartProcess RestartClass = "restart"
)

// Entry is one desired-state item.
//
// Key is unique within Kind and stable for the lifetime of the item
// (a row id, a directory pattern, a role id): the identity the converge
// loop applies and removes by. Hash is a content hash of everything that
// affects the delivered effect and NEVER of secret plaintext (the
// manifest is decrypt-free, like the secrets manifest tier). Rev is the
// manifest revision at which the entry last changed (became present,
// changed hash, or was removed).
type Entry struct {
	Kind         Kind         `json:"kind"`
	Key          string       `json:"key"`
	Hash         string       `json:"hash"`
	State        State        `json:"state"`
	RestartClass RestartClass `json:"restartClass"`
	Rev          uint64       `json:"rev"`
}

// Manifest is a workspace's desired configuration at one revision.
// Entries are sorted by (Kind, Key). Rev starts at 1 for the first
// build and increments by exactly one whenever the desired set changes.
type Manifest struct {
	WorkspaceID string  `json:"workspaceId"`
	Rev         uint64  `json:"rev"`
	Entries     []Entry `json:"entries"`
}

// DefaultRemovedRetention is the number of revisions a removed record
// is kept for (N in the story). A converge loop that has applied
// revision r sees every removal made after r as long as it is fewer
// than N revisions behind; a loop further behind does a full resync
// (CF2), which also removes anything not desired.
const DefaultRemovedRetention = 16

// Present returns the present entries only.
func (m Manifest) Present() []Entry {
	out := make([]Entry, 0, len(m.Entries))
	for _, e := range m.Entries {
		if e.State == StatePresent {
			out = append(out, e)
		}
	}
	return out
}

// Lookup returns the entry for (kind, key), present or removed.
func (m Manifest) Lookup(kind Kind, key string) (Entry, bool) {
	for _, e := range m.Entries {
		if e.Kind == kind && e.Key == key {
			return e, true
		}
	}
	return Entry{}, false
}

// Desired is a desired-set item before revisioning: what a source
// reports from Postgres.
type Desired struct {
	Kind         Kind
	Key          string
	Hash         string
	RestartClass RestartClass
}

// Next computes the manifest that follows prev for the given desired
// set. prev may be nil (no manifest built yet). retention <= 0 means
// DefaultRemovedRetention.
//
// The revision increments iff the desired set differs from prev's
// present set (an entry added, removed, or rehashed, or its restart
// class changed). When it does not, prev is returned unchanged with
// changed=false: removed records do not age on a no-op build, so a
// tombstone always survives N real revisions.
//
// Duplicate (Kind, Key) items in desired are collapsed: the first one
// wins, matching the slug-dedup "first binding wins" rule the batch
// builder already applies.
func Next(workspaceID string, prev *Manifest, desired []Desired, retention int) (Manifest, bool) {
	if retention <= 0 {
		retention = DefaultRemovedRetention
	}
	type k struct {
		kind Kind
		key  string
	}
	want := make(map[k]Desired, len(desired))
	order := make([]k, 0, len(desired))
	for _, d := range desired {
		id := k{d.Kind, d.Key}
		if _, dup := want[id]; dup {
			continue
		}
		if d.RestartClass == "" {
			d.RestartClass = RestartReload
		}
		want[id] = d
		order = append(order, id)
	}

	prevByKey := map[k]Entry{}
	var prevRev uint64
	if prev != nil {
		prevRev = prev.Rev
		for _, e := range prev.Entries {
			prevByKey[k{e.Kind, e.Key}] = e
		}
	}

	changed := prev == nil
	for _, id := range order {
		d := want[id]
		pe, ok := prevByKey[id]
		if !ok || pe.State != StatePresent || pe.Hash != d.Hash || pe.RestartClass != d.RestartClass {
			changed = true
			break
		}
	}
	if !changed {
		for id, pe := range prevByKey {
			if _, still := want[id]; !still && pe.State == StatePresent {
				changed = true
				break
			}
		}
	}
	if !changed {
		return *prev, false
	}

	rev := prevRev + 1
	out := Manifest{WorkspaceID: workspaceID, Rev: rev}
	for _, id := range order {
		d := want[id]
		e := Entry{Kind: d.Kind, Key: d.Key, Hash: d.Hash, State: StatePresent, RestartClass: d.RestartClass, Rev: rev}
		if pe, ok := prevByKey[id]; ok && pe.State == StatePresent && pe.Hash == d.Hash && pe.RestartClass == d.RestartClass {
			e.Rev = pe.Rev // unchanged entries keep their last-changed rev
		}
		out.Entries = append(out.Entries, e)
	}
	for id, pe := range prevByKey {
		if _, still := want[id]; still {
			continue
		}
		switch pe.State {
		case StatePresent:
			// Newly removed: the tombstone is born at this revision.
			out.Entries = append(out.Entries, Entry{Kind: pe.Kind, Key: pe.Key, Hash: pe.Hash, State: StateRemoved, RestartClass: pe.RestartClass, Rev: rev})
		case StateRemoved:
			// Kept for `retention` revisions after the one that removed it.
			if rev-pe.Rev < uint64(retention) {
				out.Entries = append(out.Entries, pe)
			}
		}
	}
	sortEntries(out.Entries)
	return out, true
}

func sortEntries(es []Entry) {
	sort.Slice(es, func(i, j int) bool {
		if es[i].Kind != es[j].Kind {
			return es[i].Kind < es[j].Kind
		}
		return es[i].Key < es[j].Key
	})
}

// HashParts returns a stable content hash of the given parts (each part
// length-prefixed, so ("ab","c") and ("a","bc") differ). Sources use it
// to hash an entry's effect-affecting fields.
func HashParts(parts ...string) string {
	h := sha256.New()
	for _, p := range parts {
		h.Write([]byte(strconv.Itoa(len(p))))
		h.Write([]byte{':'})
		h.Write([]byte(p))
		h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil))
}
