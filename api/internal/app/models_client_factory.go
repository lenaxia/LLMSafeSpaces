// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package app

// models_client_factory.go — the ONE harness-selection point for the
// ModelsHandler's ModelClient (#2164 scope 2; the AgentConfigWriter
// ruling — pkg/agent/agentconfig.go: "platform code holds an
// interface; the concrete implementation is constructed at ONE
// harness-selection point, analogous to registering a database
// driver" — applied to the models/handler client seam).
//
// Pre-#2164, app.go's models wiring constructed the opencode
// WorkspaceClient at the call site (the exact anti-pattern the ruling
// indicts): on a pi pod every catalog read was
// GET http://<podIP>:4096/provider against the supervise-pi bridge,
// which serves only /v1/pi/* — a 404 on every read, the frontend's
// "failed to load models", and a dead PUT /model push leg.
//
// This file is where the concrete harness clients are constructed
// (once, at wiring time) and where per-workspace dispatch resolves:
//
//   - opencode (and "" — the unbound/mixed-fleet encoding) → the
//     SAME agentoc.NewWorkspaceClient the call site built pre-#2164,
//     with the same resolvers — the catalog path is byte-identical
//     (the parity pin);
//   - pi → agentpi.NewModelsClient: get_available_models over the
//     bridge's control RPC, rendered into the typed catalog
//     interchange (pkg/agent/pi/modelsclient.go — every byte of pi
//     wire knowledge stays in that package; #2222 gap 2: the seam
//     carries agent.ModelCatalog, not a sibling arm's JSON), and the
//     honest spawn-bounded PatchConfig verdict;
//   - anything else → fail CLOSED with the typed
//     agent.HarnessUnresolvedError (the #2168 lesson: an unknown
//     harness probing the opencode shape is the wrong-shape burn this
//     seam exists to prevent — no shape sniffing, no 404 fallback).
//
// Dispatch mirrors the HarnessRouter's rules (pkg/agent/
// harnessrouter.go): per-call lookup keyed on the caller's
// workspaceID; a lookup ERROR fails closed (the same apiserver the
// pod-IP resolver reads was already failing the call — a wrong-shape
// answer is never an improvement); the UNBOUND "" answer dispatches
// the default harness (the CRD default applied at the dispatch seam;
// the bind-at-first-session is the one ""→value transition and this
// router holds no cache that could mask it). The handler's 60s model
// cache (modelCacheTTL, api/internal/handlers/models.go — pinned by
// models_cache_ttl_test.go as one minute, NOT the historical 5s)
// bounds lookup QPS exactly as it bounds the catalog reads.
//
// Out of this seam's scope (the parent review's [Am. 1] scoping):
// the pod-side MCP seam client (cmd/workspace-agentd/mcp_tools.go,
// #2175's selection point) and the reload status-checker factories
// (#2174's agentoc.NewClient sites — landed as
// status_checker_factory.go, that scope's own selection point) — each
// is a separate seam with its own selection point.

import (
	"context"
	"fmt"

	"go.uber.org/zap"

	"github.com/lenaxia/llmsafespaces/api/internal/handlers"
	"github.com/lenaxia/llmsafespaces/api/internal/logger"
	"github.com/lenaxia/llmsafespaces/pkg/agent"
	agentoc "github.com/lenaxia/llmsafespaces/pkg/agent/opencode"
	agentpi "github.com/lenaxia/llmsafespaces/pkg/agent/pi"
)

// Compile-time checks that both arms satisfy the caller-shaped
// ModelClient interface (H2-a). If either arm's ListModels or
// PatchConfig signature drifts, this fails at build time instead of
// at the SetAgentClient call site.
var (
	_ handlers.ModelClient = (*agentoc.WorkspaceClient)(nil)
	_ handlers.ModelClient = (*agentpi.ModelsClient)(nil)
)

// Compile-time check that the shared agent.Adapter (constructed once
// in app.go as agentAdapter, the same instance proxyHandler holds)
// satisfies ModelsHandler's SessionModelPusher — ListSessions and
// SetSessionModel are already real, implemented methods there for
// both harnesses, so SetModel's live per-session push needs no new
// adapter code, only this narrower seam.
var _ handlers.SessionModelPusher = agent.Adapter(nil)

// newHarnessModelsClient builds the ModelsHandler's client at the ONE
// harness-selection point: both concrete arms constructed once (the
// opencode arm byte-identical to the pre-#2164 call-site
// construction — same resolvers, same shared connection pooling),
// dispatch resolved per call through the harness lookup (the same
// HarnessLookup the HarnessRouter wiring holds).
func newHarnessModelsClient(
	lookup agent.HarnessLookup,
	pw func(ctx context.Context, workspaceID string) (string, error),
	ip agent.WorkspacePodResolver,
	log *logger.Logger,
) handlers.ModelClient {
	var zapLog *zap.Logger
	if log != nil {
		zapLog = log.ZapLogger()
	}
	return &harnessModelsClient{
		lookup: lookup,
		oc:     agentoc.NewWorkspaceClient(pw, ip, zapLog),
		pi:     agentpi.NewModelsClient(pw, ip, zapLog),
		logger: zapLog,
	}
}

// harnessModelsClient is the routing ModelClient: resolves each
// call's workspace to its bound harness and delegates to that
// harness's arm. Stateless beyond the two shared arms (safe for
// concurrent use — both arms resolve pod + password per call).
type harnessModelsClient struct {
	lookup agent.HarnessLookup
	oc     handlers.ModelClient
	pi     handlers.ModelClient
	logger *zap.Logger
}

// armFor resolves the workspace's arm. Fail-closed on lookup errors
// and unknown harnesses (the #2168 lesson); "" (unbound, bind
// pending) dispatches the default harness exactly as the
// HarnessRouter does.
func (c *harnessModelsClient) armFor(ctx context.Context, workspaceID string) (handlers.ModelClient, error) {
	t, err := c.resolveHarness(ctx, workspaceID)
	if err != nil {
		return nil, err
	}
	switch t {
	case agent.AgentTypePi:
		return c.pi, nil
	case agent.AgentTypeOpenCode:
		return c.oc, nil
	default:
		// A harness with no arm here is a wiring gap, not a
		// default-harness probe (the #2168 fail-open lesson).
		return nil, &agent.HarnessUnresolvedError{
			WorkspaceID: workspaceID,
			Cause:       fmt.Errorf("models client: no arm for harness %q (add it at api/internal/app/models_client_factory.go)", t),
		}
	}
}

// resolveHarness mirrors the HarnessRouter's lookup contract: nil
// lookup routes everything to the default (pre-S5 parity); "" is the
// unbound answer (dispatch the default); a lookup error fails CLOSED.
func (c *harnessModelsClient) resolveHarness(ctx context.Context, workspaceID string) (agent.AgentType, error) {
	if c.lookup == nil || workspaceID == "" {
		return agent.AgentTypeOpenCode, nil
	}
	t, err := c.lookup(ctx, workspaceID)
	if err != nil {
		if c.logger != nil {
			c.logger.Warn("models client: workspace harness lookup failed; failing closed",
				zap.String("workspace", workspaceID), zap.Error(err))
		}
		return "", &agent.HarnessUnresolvedError{
			WorkspaceID: workspaceID,
			Cause:       fmt.Errorf("models client: harness lookup: %w", err),
		}
	}
	if t == "" {
		return agent.AgentTypeOpenCode, nil
	}
	return t, nil
}

// ListModels routes the catalog read through the workspace's arm —
// the typed catalog interchange (#2222 gap 2).
func (c *harnessModelsClient) ListModels(ctx context.Context, userID, workspaceID string) (*agent.ModelCatalog, error) {
	arm, err := c.armFor(ctx, workspaceID)
	if err != nil {
		return nil, err
	}
	return arm.ListModels(ctx, userID, workspaceID)
}

// PatchConfig routes the model push through the workspace's arm (the
// pi arm's verdict is the spawn-bounded sentinel — the handler maps
// it to applied=false, never a fake success).
func (c *harnessModelsClient) PatchConfig(ctx context.Context, userID, workspaceID string, config map[string]any) error {
	arm, err := c.armFor(ctx, workspaceID)
	if err != nil {
		return err
	}
	return arm.PatchConfig(ctx, userID, workspaceID, config)
}
