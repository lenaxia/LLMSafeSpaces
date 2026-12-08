// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

// seam_client.go — THE ONE harness-selection point for the pod-side
// MCP tool surface's seam client (#2175/#2164 scope 5). The
// AgentConfigWriter ruling (pkg/agent/agentconfig.go) applied to the
// client seam: platform code constructs the concrete client HERE —
// analogous to registering a database driver — and every call site
// holds pkg/agent.SeamClient. Before this seam the tools built the
// opencode loopback client against the agent addr at the call site:
// on a pi pod :4096 is the supervise-pi bridge serving only /v1/pi/*,
// so every opencode-shaped call 404'd and the whole agent-side
// workspace-memory surface was dead.
//
// Harness key: AGENTD_HARNESS (pkg/agentd/harness_env.go, wired by
// the controller on non-default harnesses; absent = opencode, the
// mixed-fleet encoding). The opencode arm is byte-identical to the
// pre-seam loopback client; the pi arm drives the same bridge the
// API-side transport drives.
//
// NOT seam constructions (stay opencode-typed, harness-neutral): the
// SA-token platform-API clients (podPlatformClient, mcpAutomation,
// board_pressure's registry client) — they target the platform API,
// never the harness; rename-class debt, out of this seam's scope.

import (
	"os"
	"sync"

	"github.com/lenaxia/llmsafespaces/pkg/agent"
	"github.com/lenaxia/llmsafespaces/pkg/agent/opencode"
	"github.com/lenaxia/llmsafespaces/pkg/agent/pi"
)

// seamClientWithPassword is THE seam client construction: one
// harness-keyed selection point. Every MCP-surface call routes through
// it; no call site constructs a harness client itself (pinned by
// mcp_seam_selection_pin_test.go).
func seamClientWithPassword(password string) agent.SeamClient {
	if harnessIsPi(os.Getenv) {
		return pi.NewLoopbackSeamClient(
			getAgentAddr(),
			password,
			pi.WithSeamStatusProvider(seamPiBusyStatuses),
			pi.WithSeamVersionProvider(seamPiAgentVersion),
		)
	}
	return opencode.NewLoopbackClient(getAgentAddr(), password,
		// #2238 production wiring: the generation pin from the process
		// latch (resolved once at boot — server_generation.go). A
		// memory read at construction, never a wire probe: the value is
		// the boot /api/info body-read's latched verdict. Zero value
		// (the boot window) = V1 — the mixed-fleet posture; the per-call
		// constructions here converge with the latch.
		opencode.WithServerGeneration(agentdServerGeneration.Load()))
}

// seamPiBusyStatusesMu + seamPiBusyStatusesFn carry the injected busy
// truth for the pi arm: the sidecar's supervise-pi harness-status
// snapshot (the design-0055 busy authority, polled over the control
// socket). Installed once during sidecar wiring; read per call.
var (
	seamPiBusyStatusesMu sync.RWMutex
	seamPiBusyStatusesFn func() map[string]string
)

// setSeamPiBusyStatuses installs the pi arm's busy-truth source (the
// sidecar's harnessStatusStore snapshot). Called from the pi branch of
// the sidecar wiring before any seam call can serve.
func setSeamPiBusyStatuses(fn func() map[string]string) {
	seamPiBusyStatusesMu.Lock()
	defer seamPiBusyStatusesMu.Unlock()
	seamPiBusyStatusesFn = fn
}

// seamPiBusyStatuses reads the installed source; empty map when none
// is installed (no busy evidence — the caller-id resolution degrades
// to "pass session_id explicitly", never a probe of busy children).
func seamPiBusyStatuses() map[string]string {
	seamPiBusyStatusesMu.RLock()
	fn := seamPiBusyStatusesFn
	seamPiBusyStatusesMu.RUnlock()
	if fn == nil {
		return nil
	}
	return fn()
}

// seamPiAgentVersionMu + seamPiAgentVersionFn carry the injected agent
// version for the pi arm (#2227): the supervisor's --version probe as
// it rides the harness-status snapshot. Same install-once wiring shape
// as the busy truth above.
var (
	seamPiAgentVersionMu sync.RWMutex
	seamPiAgentVersionFn func() string
)

// setSeamPiAgentVersion installs the pi arm's version source (the
// snapshot's AgentVersion). Called from the same sidecar wiring point
// as the busy truth.
func setSeamPiAgentVersion(fn func() string) {
	seamPiAgentVersionMu.Lock()
	defer seamPiAgentVersionMu.Unlock()
	seamPiAgentVersionFn = fn
}

// seamPiAgentVersion reads the installed source; "" when none is
// installed or the probe came back empty — unreported, never a guess.
func seamPiAgentVersion() string {
	seamPiAgentVersionMu.RLock()
	fn := seamPiAgentVersionFn
	seamPiAgentVersionMu.RUnlock()
	if fn == nil {
		return ""
	}
	return fn()
}
