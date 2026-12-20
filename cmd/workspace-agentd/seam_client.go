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
	"context"
	"os"
	"sync"

	"github.com/lenaxia/llmsafespaces/pkg/agent"
	"github.com/lenaxia/llmsafespaces/pkg/agent/opencode"
	"github.com/lenaxia/llmsafespaces/pkg/agent/pi"
	"github.com/lenaxia/llmsafespaces/pkg/session"
)

// seamClientWithPassword is THE seam client construction: one
// harness-keyed selection point. Every MCP-surface call routes through
// it; no call site constructs a harness client itself (pinned by
// mcp_seam_selection_pin_test.go).
//
// #2222 gap 1: the selection is positively keyed on the registry's
// resolved harness — ""/opencode selects the opencode arm, pi the pi
// arm, and ANY other value (an unknown env key, or a future
// registered harness whose seam arm has not landed yet) selects the
// FAIL-CLOSED arm: every call answers the typed
// agent.UnknownHarnessError naming the harness and the registration
// site, never an opencode-shaped loopback probe (the #2175
// dead-surface class). The statusz mcp leg still reports the wired
// arm (SeamArmReporter, below), so the refusal is observable.
func seamClientWithPassword(password string) agent.SeamClient {
	t, err := agentdHarnessType(os.Getenv)
	if err != nil {
		return &failClosedSeamClient{err: err}
	}
	switch t {
	case agent.AgentTypePi:
		return pi.NewLoopbackSeamClient(
			getAgentAddr(),
			password,
			pi.WithSeamStatusProvider(seamPiBusyStatuses),
			pi.WithSeamVersionProvider(seamPiAgentVersion),
		)
	case agent.AgentTypeOpenCode:
		// #2238 production wiring: the generation pin from the process
		// latch (resolved once at boot — server_generation.go). A
		// memory read at construction, never a wire probe: the value is
		// the boot /api/info body-read's latched verdict. Zero value
		// (the boot window) = V1 — the mixed-fleet posture; the
		// per-call constructions here converge with the latch.
		return opencode.NewLoopbackClient(getAgentAddr(), password,
			opencode.WithServerGeneration(agentdServerGeneration.Load()))
	default:
		// A registry harness with no seam arm here yet (the third
		// harness mid-landing): the typed refusal names the site to
		// register at — fail-closed, never the opencode loopback.
		return &failClosedSeamClient{err: &agent.UnknownHarnessError{
			Harness: string(t),
			Site:    "seam client: no arm (add it at cmd/workspace-agentd/seam_client.go)",
		}}
	}
}

// failClosedSeamClient is the seam's refusal arm: every method answers
// the typed verdict — the wrong-shape-probe class this selection point
// exists to prevent never runs. Zero-value methods (the counters and
// the capability flags) answer their unknown encodings, matching the
// interface's documented unknown postures.
type failClosedSeamClient struct{ err error }

var (
	_ agent.SeamClient      = (*failClosedSeamClient)(nil)
	_ agent.SeamArmReporter = (*failClosedSeamClient)(nil)
)

// SeamArm implements SeamArmReporter: the statusz mcp leg sees the
// fail-closed arm by name (observable, never a silent opencode arm).
func (f *failClosedSeamClient) SeamArm() string { return "fail-closed:unknown-harness" }

func (f *failClosedSeamClient) SessionCreate(context.Context, string) (string, error) {
	return "", f.err
}

func (f *failClosedSeamClient) SessionRename(context.Context, string, string) error { return f.err }

func (f *failClosedSeamClient) SessionDelete(context.Context, string) error { return f.err }

func (f *failClosedSeamClient) SessionSend(_ context.Context, _ string, _ string, _ string, _ []agent.ImageAttachment) (*agent.SendResult, error) {
	return nil, f.err
}

func (f *failClosedSeamClient) SessionList(context.Context) ([]agent.SessionSummary, error) {
	return nil, f.err
}

func (f *failClosedSeamClient) SessionListRaw(context.Context) ([]byte, error) {
	return nil, f.err
}

func (f *failClosedSeamClient) SessionMessagesRaw(context.Context, string, int, string) ([]byte, string, error) {
	return nil, "", f.err
}

func (f *failClosedSeamClient) SessionExists(context.Context, string) (bool, error) {
	return false, f.err
}

func (f *failClosedSeamClient) SessionMessageCount(context.Context, string) (int, error) {
	return 0, f.err
}

func (f *failClosedSeamClient) SessionContextCount(context.Context, string) (int, error) {
	return 0, f.err
}

// SessionPromptTokens has no error return (the interface's unknown
// encoding is 0); the refusal is carried by every other method and
// the SeamArm name.
func (f *failClosedSeamClient) SessionPromptTokens(context.Context, string) int64 { return 0 }

func (f *failClosedSeamClient) SessionSummarize(context.Context, string, string, string) error {
	return f.err
}

// SessionCompactionCapable answers false — refusing (never claiming) a
// verb the arm cannot run.
func (f *failClosedSeamClient) SessionCompactionCapable() bool { return false }

func (f *failClosedSeamClient) Abort(context.Context, string) error { return f.err }

func (f *failClosedSeamClient) GetSessionStatuses(context.Context) (map[string]string, error) {
	return nil, f.err
}

func (f *failClosedSeamClient) AvailableModels(context.Context) ([]session.ModelInfo, error) {
	return nil, f.err
}

func (f *failClosedSeamClient) ModelInfo(context.Context, string, string) (*agent.ModelInfo, error) {
	return nil, f.err
}

func (f *failClosedSeamClient) ModelCapabilities(context.Context) (map[string]map[string]agent.ModelInfo, error) {
	return nil, f.err
}

func (f *failClosedSeamClient) ContractSessionList(context.Context, string) ([]session.Session, error) {
	return nil, f.err
}

func (f *failClosedSeamClient) SessionSendAgent(_ context.Context, _ string, _ string, _ string, _ string) (*agent.AgentTurn, error) {
	return nil, f.err
}

func (f *failClosedSeamClient) AgentNames(context.Context) (map[string]struct{}, error) {
	return nil, f.err
}

// SessionSetModel refuses typed like every other method — the
// fail-closed arm never fakes an apply (a silently-unmodeled session
// is exactly what the refusal exists to prevent).
func (f *failClosedSeamClient) SessionSetModel(context.Context, string, agent.ModelRefWire) error {
	return f.err
}

// SessionModelStamp refuses typed like every other method — the
// fail-closed arm never fakes a read (an unverified stamp is exactly
// what the spawn path's verification refuses).
func (f *failClosedSeamClient) SessionModelStamp(context.Context, string) (*agent.SessionModelRef, error) {
	return nil, f.err
}

// seamPiBusyStatusesMu + seamPiBusyStatusesFn carry the injected busy
// truth for the pi arm: the sidecar's supervise-pi harness-status
// snapshot (the design-0055 busy authority, polled over the control
// socket). Installed once during sidecar wiring; read per call.
var (
	seamPiBusyStatusesMu sync.RWMutex
	seamPiBusyStatusesFn func(ctx context.Context) map[string]string
)

// setSeamPiBusyStatuses installs the pi arm's busy-truth source (the
// sidecar's harnessStatusStore snapshot). Called from the pi branch of
// the sidecar wiring before any seam call can serve. The source rides
// the calling seam arm's context (a dialing read honors the caller's
// cancellation — the bounded-read posture every bridge client keeps).
func setSeamPiBusyStatuses(fn func(ctx context.Context) map[string]string) {
	seamPiBusyStatusesMu.Lock()
	defer seamPiBusyStatusesMu.Unlock()
	seamPiBusyStatusesFn = fn
}

// seamPiBusyStatuses reads the installed source; empty map when none
// is installed (no busy evidence — the caller-id resolution degrades
// to "pass session_id explicitly", never a probe of busy children).
// The context rides through to the source (the snapshot read ignores
// it; the suite's bridge twin honors it).
func seamPiBusyStatuses(ctx context.Context) map[string]string {
	seamPiBusyStatusesMu.RLock()
	fn := seamPiBusyStatusesFn
	seamPiBusyStatusesMu.RUnlock()
	if fn == nil {
		return nil
	}
	return fn(ctx)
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
