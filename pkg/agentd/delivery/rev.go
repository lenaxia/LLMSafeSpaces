// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package delivery

// rev.go — the derived-rev helpers (design 0057 I4/I6, US-70.2): the
// terminal-verification layer. A served Rev is a CLAIM, never truth —
// the only segment ever taken from it is the anchor prefix
// ("<seq>:<manifestHash>"); the content hash is ALWAYS recomputed over
// the bytes that actually landed.

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"sort"
	"strings"
)

// SpawnDeltaRev derives the terminal content revision of a spawn delta:
// hex SHA-256 over the canonical serialization (sorted `k=v` lines
// joined by `\n`). Map iteration order, timestamps, and replica
// identity never affect it (design 0057 I6). US-70.2: when the
// materialized batch carried a delivery revision this hash becomes the
// final component of the anchored rev
// ("<seq>:<manifestHash>:<contentHash>") — the self-computed
// terminal-verification layer over the server's revision identity.
func SpawnDeltaRev(delta map[string]string) string {
	keys := make([]string, 0, len(delta))
	for k := range delta {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var b strings.Builder
	for i, k := range keys {
		if i > 0 {
			b.WriteByte('\n')
		}
		b.WriteString(k)
		b.WriteByte('=')
		b.WriteString(delta[k])
	}
	sum := sha256.Sum256([]byte(b.String()))
	return hex.EncodeToString(sum[:])
}

// SpawnFilesRev derives the terminal revision over a delivered file
// set: hex SHA-256 over the canonical serialization (sorted by path:
// `path\x00mode\x00content` joined by `\n`). Order, timestamps, and
// replica identity never affect it.
func SpawnFilesRev(files []FileEntry) string {
	sorted := make([]FileEntry, len(files))
	copy(sorted, files)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].Path < sorted[j].Path })
	h := sha256.New()
	for i, f := range sorted {
		if i > 0 {
			h.Write([]byte("\n"))
		}
		_, _ = fmt.Fprintf(h, "%s\x00%d\x00", f.Path, f.Mode)
		h.Write(f.Content)
	}
	return hex.EncodeToString(h.Sum(nil))
}

// AnchoredSpawnRev composes the served/supervisor rev: when anchor (a
// "<seq>:<manifestHash>" string) is present the rev gains it as a
// prefix; the content hash stays terminal (design 0057 I4 — it is
// always computed over what is actually present, never taken from the
// anchor).
func AnchoredSpawnRev(anchor, contentHash string) string {
	if anchor == "" {
		return contentHash
	}
	return anchor + ":" + contentHash
}

// AnchoredPrefix splits a served rev into its anchored prefix. A bare
// content hash (no anchor) yields "".
func AnchoredPrefix(servedRev string) string {
	parts := strings.Split(servedRev, ":")
	if len(parts) != 3 {
		return ""
	}
	return parts[0] + ":" + parts[1]
}
