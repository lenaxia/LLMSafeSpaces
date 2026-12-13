// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

// model_preflight.go — the spawn-side half of the no-silent-fallback
// contract (tsk-cloven-loggia-thirsts, the 2026-12-13 incident): the
// config writer now refuses to render an unresolvable model claim, so
// an unresolvable selection can no longer land silently — but a pod
// whose model leg already failed (the boot chain's model apply
// errored, or the on-disk selection was orphaned by a provider
// rotation) would still mint worker sessions that run model-blind on
// the harness default. The gate answers one question BEFORE the
// session create — "does this pod's model leg route?" — and its
// refusal is the typed error code the board spawner branches on
// (agentd.ErrorCodeModelUnresolved), surfacing the story wait_reason
// instead of burning a lease episode on a born-doomed session.
//
// Cost: one in-memory writer probe + one small tmpfs file read —
// config-time, ~100ms-class, against the incident's hours of
// attempt-burn. It is observability-derived (the same two inputs the
// statusz models leg and healthz read), never a harness I/O probe.

import (
	"encoding/json"
	"fmt"
	"os"

	"github.com/lenaxia/llmsafespaces/pkg/agent"
)

// modelPreflightGate answers "does this pod's model leg route?" for
// the agent-node dispatch pre-flight. "" = pass (the leg routes, or no
// configured selection is outstanding); non-empty = the typed refusal
// detail (names the unresolvable id / the marker's failed selection).
// The writer's model-source report (agent.ModelSourceReporter — both
// harness arms implement it) and the model-resolution warning marker
// (agentd.ModelResolutionWarningPath's base name) are the same surfaces
// statusz and healthz already read — one derivation, no new state.
func modelPreflightGate(deps serverDeps) func() string {
	return func() string {
		// (a) The writer's model leg: a source set against the rendered
		// provider set but not resolving it — the drift/transitional
		// shape (the render itself would fail; the state report is the
		// non-I/O probe).
		if deps.agentConfigWriter != nil {
			if reporter, ok := deps.agentConfigWriter.(agent.ModelSourceReporter); ok {
				s := reporter.ModelSourceRouted()
				if !s.Routed && s.UnresolvedModel != "" {
					return s.Reason
				}
			}
		}
		// (b) The model-resolution marker: a configured selection failed
		// to land at the last materialize (the boot chain recorded it
		// where healthz reads it). Absent/empty/unparseable = no signal.
		warnPath := harnessModelWarnPath()
		if warnPath == "" {
			return ""
		}
		data, err := os.ReadFile(warnPath)
		if err != nil || len(data) == 0 {
			return ""
		}
		var payload struct {
			DefaultModel string `json:"defaultModel"`
		}
		if json.Unmarshal(data, &payload) != nil || payload.DefaultModel == "" {
			return ""
		}
		return fmt.Sprintf("model-resolution warning present: configured default model %q did not resolve at the last materialize — the harness would fall back to its own default; fix the workspace model selection before spawning workers", payload.DefaultModel)
	}
}

// harnessModelWarnPath is the model-resolution marker's path for THIS
// pod's resolved harness — the same harness-keyed derivation healthz
// serves (extracted so the gate and the health endpoint cannot
// diverge). Unknown harness = "" (no marker consulted — the fail-closed
// healthz posture, mirrored).
func harnessModelWarnPath() string {
	t, err := agentdHarnessType(os.Getenv)
	if err != nil {
		return ""
	}
	switch t {
	case agent.AgentTypePi:
		return piModelWarnPathFromEnv()
	case agent.AgentTypeOpenCode:
		return modelWarnPathFromEnv()
	}
	return ""
}
