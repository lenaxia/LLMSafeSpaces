// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package delivery

// merge.go — the parent-wins conflict resolution (#2245 r1, design 0057
// I4): a delta key colliding with a parent entry (platform var, static
// pair) NEVER shadows the parent — parent wins, the shadowed pair drops
// from delivery AND from the derived rev (buildEnvFrom parity; the
// blind-append alternative made the winner consumer-defined: bun/Node
// last-wins, glibc/Go first-wins).

import "strings"

// EffectiveDelta returns the subset of delta that ParentPlusDelta will
// actually append: keys absent from the parent env block. Platform vars
// shadow delta keys (buildEnvFrom parity), and the shadowed keys drop
// out of the effective revision the supervisor records (design 0057 I4
// — the rev covers what actually landed in the child's env).
func EffectiveDelta(parent []string, delta map[string]string) map[string]string {
	present := make(map[string]struct{}, len(parent))
	for _, e := range parent {
		if i := strings.IndexByte(e, '='); i > 0 {
			present[e[:i]] = struct{}{}
		}
	}
	out := make(map[string]string, len(delta))
	for k, v := range delta {
		if _, dup := present[k]; dup {
			continue
		}
		out[k] = v
	}
	return out
}

// ParentPlusDelta merges a spawn delta onto a parent env block: parent
// entries win on key conflict (platform vars must not be overridable by
// user secrets — buildEnvFrom parity), delta keys absent from the parent
// are appended.
func ParentPlusDelta(parent []string, delta map[string]string) []string {
	effective := EffectiveDelta(parent, delta)
	out := make([]string, 0, len(parent)+len(effective))
	out = append(out, parent...)
	for k, v := range effective {
		out = append(out, k+"="+v)
	}
	return out
}
