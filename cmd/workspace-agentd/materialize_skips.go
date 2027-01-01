// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"encoding/json"
	"fmt"
	"io"
	"os"

	"github.com/lenaxia/llmsafespaces/pkg/agentd"
	"github.com/lenaxia/llmsafespaces/pkg/agentd/secrets"
)

// materializeSkipsSuffix names the per-entry skip marker (#2759): the
// last materialize's non-materialized entries, written beside the
// secrets env file (the rev anchor's coordinate discipline) so the init
// container's boot materialize and the in-process reload both land it
// where healthz reads it. Before this, a skipped entry (e.g. an MCP
// server whose name fails validation) was visible only in the
// init-container log.
const materializeSkipsSuffix = ".materialize-skips.json"

// maxMaterializeSkips / maxMaterializeSkipReason bound the marker (and so
// the healthz body and the CRD status it is mirrored into).
const (
	maxMaterializeSkips      = 32
	maxMaterializeSkipReason = 256
)

func materializeSkipsPath(secretsEnvPath string) string {
	return secretsEnvPath + materializeSkipsSuffix
}

// materializeSkipsFrom extracts the non-materialized entries of r,
// bounded by maxMaterializeSkips / maxMaterializeSkipReason.
func materializeSkipsFrom(r *secrets.MaterializeResult) []agentd.MaterializeSkip {
	if r == nil {
		return nil
	}
	var out []agentd.MaterializeSkip
	for _, sr := range r.Results {
		if sr.Outcome == secrets.OutcomeMaterialized {
			continue
		}
		if len(out) == maxMaterializeSkips {
			break
		}
		reason := sr.Reason
		if rs := []rune(reason); len(rs) > maxMaterializeSkipReason {
			reason = string(rs[:maxMaterializeSkipReason])
		}
		out = append(out, agentd.MaterializeSkip{Type: sr.Type, Name: sr.Name, Outcome: string(sr.Outcome), Reason: reason})
	}
	return out
}

// recordMaterializeSkips replaces the marker with r's non-materialized
// set (current-state semantics: a clean materialize removes it). Write
// failures are loud on stderr but never fail the materialize — the
// marker is observability.
func recordMaterializeSkips(path string, r *secrets.MaterializeResult, stderr io.Writer) {
	skips := materializeSkipsFrom(r)
	if len(skips) == 0 {
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			_, _ = fmt.Fprintf(stderr, "materialize: removing skip marker %s failed: %v\n", path, err)
		}
		return
	}
	data, err := json.Marshal(skips)
	if err == nil {
		err = atomicWriteAny(path, data, 0o600)
	}
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "materialize: writing skip marker %s failed: %v\n", path, err)
	}
}

// readMaterializeSkips reads the marker. Absent or corrupt → nil (no
// evidence; the next materialize rewrites it).
func readMaterializeSkips(path string) []agentd.MaterializeSkip {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var skips []agentd.MaterializeSkip
	if json.Unmarshal(data, &skips) != nil {
		return nil
	}
	if len(skips) > maxMaterializeSkips {
		skips = skips[:maxMaterializeSkips]
	}
	return skips
}

// materializeSkipWarning renders one skip as the healthz warning line the
// controller relays into the AgentHealthy condition message.
func materializeSkipWarning(s agentd.MaterializeSkip) string {
	w := fmt.Sprintf("secret entry %s/%s %s", s.Type, s.Name, s.Outcome)
	if s.Reason != "" {
		w += ": " + s.Reason
	}
	return w
}
