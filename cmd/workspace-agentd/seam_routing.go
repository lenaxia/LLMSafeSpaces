// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

// seam_routing.go — THE statusz seam-routing block (#2192, epic #2164
// Am. 10 — the pi-epic audit's headline gap: the epic-level
// requirement that fell between the per-PR charters). One leg per
// epic seam, each derived at its seam's OWN selection point — the
// configLandedReport discipline (boot_harness.go): the observability
// site type-asserts or reads the seam implementation the process
// already holds, never a concrete construction of its own.
//
// The five legs and what "routed" certifies on THIS pod:
//
//   - authority:mounted  — the session-state authority mounted at this
//     boot (deps.stateAuthority; nil = construction failed or the
//     harness branch skipped the mount — the #2164 chat-blocker class:
//     every ABI op 404'd, the first message sat pending forever).
//   - models:routed      — the platform's model source ROUTED into the
//     harness's model read (agent.ModelSourceReporter off the runtime
//     writer: pi resolves the default against the rendered provider
//     set into settings.json; opencode carries the fully-qualified
//     model in agent-config.json). The model:unknown incident class.
//   - config:landed      — the last render's bytes are on disk where
//     THIS harness reads them (the existing Am. 3b report, mirrored
//     into the block as its config leg).
//   - mcp:seam-routed    — the MCP seam client the ONE selection point
//     (seam_client.go) constructs RIGHT NOW resolved to the arm this
//     pod's reported harness selects (agent.SeamArmReporter): a seam
//     that stops routing per-harness (reverts to one arm) reports the
//     mismatch — the dead workspace-memory-surface class.
//   - reload:harness-aware — the /v1/agent/reload route actually wired
//     the arm this pod's harness selects (the recorded reloadSeamArm
//     vs reloadArmFor(harness)): a hardcoded or missing key is the
//     502 dispose_failed-on-pi class.
//
// Routed is the AND of the five — the single gate the born-red pi-chat
// e2e (local/pi-chat-e2e.sh, the nightly rail) keys on BEFORE any chat
// step: a false leg names its seam, at a glance, per pod.
//
// This is observability, not a readiness gate (the Am. 3b ruling
// carried to the block): a red leg never blocks the resync path that
// heals it.

import (
	"fmt"

	"github.com/lenaxia/llmsafespaces/cmd/workspace-agentd/sessionstate"
	"github.com/lenaxia/llmsafespaces/pkg/agent"
	"github.com/lenaxia/llmsafespaces/pkg/agentd"
)

// buildSeamRoutingReport derives the block off the seams the process
// already holds. The mcp leg constructs its client through the ONE
// seam selection point (seamClientWithPassword) — the same
// construction every MCP call site makes, so the leg observes the
// seam's LIVE routing, and the construction is stateless (no I/O).
func buildSeamRoutingReport(deps serverDeps, landed *agentd.ConfigLandedReport) *agentd.SeamRoutingReport {
	harness := deps.agentTypeName()
	r := &agentd.SeamRoutingReport{Harness: harness}
	r.Authority = authoritySeamLeg(deps.stateAuthority)
	r.Models = modelsSeamLeg(deps.agentConfigWriter)
	r.Config = configSeamLeg(landed)
	r.MCP = mcpSeamLeg(seamClientWithPassword(deps.password), harness)
	r.Reload = reloadSeamLeg(reloadSeamArmNow(), harness)
	r.Routed = r.Authority.Routed && r.Models.Routed && r.Config.Routed &&
		r.MCP.Routed && r.Reload.Routed
	return r
}

// authoritySeamLeg: mounted = deps.stateAuthority != nil. On the
// opencode leg the Epic 69 authority mounts at main/sidecar wiring;
// on pi, wirePiSidecarAuthority. Nil is a real degrade (the chat
// blocker) — reported, never hidden.
func authoritySeamLeg(authority *sessionstate.Authority) agentd.SeamLeg {
	if authority != nil {
		return agentd.SeamLeg{Routed: true, Detail: "session-state authority mounted"}
	}
	return agentd.SeamLeg{
		Routed: false,
		Detail: "session-state authority not mounted (construction failed or the harness branch skipped the mount — the #2164 chat-blocker class)",
	}
}

// modelsSeamLeg type-asserts agent.ModelSourceReporter off the runtime
// writer (both arms implement it); a writer that does not is a wiring
// gap — the leg fails loud naming it, never a silent unknown.
func modelsSeamLeg(writer agent.AgentConfigWriter) agentd.SeamLeg {
	if writer == nil {
		return agentd.SeamLeg{Routed: false, Detail: "no runtime AgentConfigWriter wired"}
	}
	reporter, ok := writer.(agent.ModelSourceReporter)
	if !ok {
		return agentd.SeamLeg{Routed: false, Detail: "writer reports no model source state (a wiring gap — add agent.ModelSourceReporter to the arm)"}
	}
	s := reporter.ModelSourceRouted()
	if s.Routed {
		return agentd.SeamLeg{Routed: true, Detail: fmt.Sprintf("model source routed: %s/%s", s.Provider, s.Model)}
	}
	return agentd.SeamLeg{Routed: false, Detail: s.Reason}
}

// configSeamLeg mirrors the Am. 3b landed-where-read report into the
// block (the block's config leg; the full report — Torn et al — stays
// on statusz as config_landed).
func configSeamLeg(landed *agentd.ConfigLandedReport) agentd.SeamLeg {
	if landed == nil {
		return agentd.SeamLeg{Routed: false, Detail: "no landed-where-read report (pre-#2167 writer shape)"}
	}
	if landed.Landed {
		return agentd.SeamLeg{Routed: true, Detail: "config landed at " + landed.Location}
	}
	detail := landed.Reason
	if len(landed.Torn) > 0 {
		detail = fmt.Sprintf("torn render: %v", landed.Torn)
	}
	return agentd.SeamLeg{Routed: false, Detail: detail}
}

// mcpSeamLeg type-asserts agent.SeamArmReporter off the client the ONE
// selection point constructed and compares the seam's live selection
// with the harness statusz reports — two independent derivations
// (env-keyed harness vs the seam's construction logic), so a seam that
// reverts to a single arm on a pi pod reports the mismatch.
func mcpSeamLeg(client agent.SeamClient, harness string) agentd.SeamLeg {
	if client == nil {
		return agentd.SeamLeg{Routed: false, Detail: "no seam client (the MCP seam selection point returned nothing)"}
	}
	reporter, ok := client.(agent.SeamArmReporter)
	if !ok {
		return agentd.SeamLeg{Routed: false, Detail: "seam client reports no arm (a wiring gap — add agent.SeamArmReporter to the arm)"}
	}
	arm := reporter.SeamArm()
	if arm == harness {
		return agentd.SeamLeg{Routed: true, Detail: "seam arm " + arm + " matches the reported harness"}
	}
	return agentd.SeamLeg{
		Routed: false,
		Detail: fmt.Sprintf("seam arm %q does not match the reported harness %q (the seam stopped routing per-harness)", arm, harness),
	}
}

// reloadSeamLeg compares the arm the reload route actually wired with
// the arm this pod's reported harness selects. wiredArm "" = the route
// never wired; any divergence from reloadArmFor(harness) — a hardcoded
// key at the route, a missing route — is the leg's flip. An unknown
// reported harness fails the leg closed with the typed verdict's
// detail (#2222 gap 1): the fail-closed arm wired by the handler is
// reported by name (the operator sees the route serves the honest
// refusal), but the leg stays UNROUTED — a refusal is not a working
// reload arm, and statusz must never read "reload works" under an
// unknown harness.
func reloadSeamLeg(wiredArm, harness string) agentd.SeamLeg {
	want, wantErr := reloadArmFor(harness)
	if wiredArm == "" {
		return agentd.SeamLeg{Routed: false, Detail: "reload route not wired (no /v1/agent/reload handler constructed)"}
	}
	if wantErr != nil {
		if wiredArm == reloadArmUnknown {
			return agentd.SeamLeg{
				Routed: false,
				Detail: "reload arm " + reloadArmUnknown + " — the route serves the typed refusal (" + wantErr.Error() + ")",
			}
		}
		return agentd.SeamLeg{
			Routed: false,
			Detail: fmt.Sprintf("reload route wired %q while harness %q is unknown: %s", wiredArm, harness, wantErr.Error()),
		}
	}
	if wiredArm == want {
		return agentd.SeamLeg{Routed: true, Detail: "reload arm " + wiredArm}
	}
	return agentd.SeamLeg{
		Routed: false,
		Detail: fmt.Sprintf("reload route wired %q but harness %q selects %q", wiredArm, harness, want),
	}
}
