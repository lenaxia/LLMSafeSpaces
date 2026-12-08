// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package pi

// modelsclient.go — the pi arm of the API server's ModelClient seam
// (#2164 scope 2, parent issue #2164; the AgentConfigWriter ruling —
// pkg/agent/agentconfig.go, "analogous to registering a database
// driver" — applied to the models/handler client). The ModelsHandler
// (api/internal/handlers) holds a ModelClient (ListModels +
// PatchConfig); pre-#2164 app.go:1375 constructed the opencode
// WorkspaceClient at the call site, so on a pi pod GET /provider hit
// the supervise-pi bridge on the harness port (which serves only
// /v1/pi/*) and 404'd — the frontend's "failed to load models", PUT
// /model dead. This file is the pi leg the ONE selection point
// (api/internal/app/models_client_factory.go) dispatches to; every
// byte of pi wire knowledge stays in this package.
//
// ListModels answers in the ModelClient catalog interchange shape —
// the TYPED agent.ModelCatalog (#2222 gap 2: the neutral entries the
// seam carries; the opencode /provider JSON era — where this arm
// FORGED a sibling document for the handler's opencodeProviderParser
// — is gone, and pi's wire knowledge stops at this package). The
// conversion is pi-faithful:
//   - get_available_models over the sessionless control surface (the
//     same command the pi Adapter's ListAvailableModels issues —
//     models are workspace config, not per-session state);
//   - provider grouping keyed on the model object's provider field;
//     every listed provider is connected (the control child only
//     returns models whose credentials resolve — "remain unavailable
//     ... until Pi can resolve credentials", models.md);
//   - the input-modality list rides the interchange's modalities.input
//     (the #1307 tri-state: a present list is a KNOWN verdict — image
//     membership — an absent list stays unknown, never a false);
//   - the cost block rides through when the object carries it (nil is
//     no-evidence, never free; free-tier classification stays the
//     handler's zero-cost+opencode-id rule).
//
// Every ListModels pays one control-child spawn (podtransport.go's
// ephemeral --no-session child, the recorded S5 cost posture). The
// handler's 60s model cache (modelCacheTTL — one minute, pinned as
// such, NOT the historical 5s) bounds QPS; the pooled control child
// is the follow-up the bridge measures (S7) — noted on the issue.
//
// PatchConfig carries the honest pi verdict: there is no live
// model-push surface. The workspace default lives in settings.json
// (defaultProvider/defaultModel — the pi ConfigWriter's Model
// source), which children read at spawn ("read at process/session
// start", the configwriter restart matrix); the API's persisted
// selection lands through the boot chain (workspace-config.json →
// the materialize arm) and the credential resync. The handler maps
// the returned error to applied=false — the frontend's benign
// "takes effect on your next message" branch — so the verdict is
// user-visible honesty, never a silent fake success.

import (
	"context"
	"errors"
	"fmt"

	"go.uber.org/zap"

	"github.com/lenaxia/llmsafespaces/pkg/agent"
)

// ErrModelPushSpawnBounded is the typed verdict PatchConfig returns:
// the selection is durable (persisted by the handler, landed by the
// pod-side writer at the next boot/credential resync) but there is no
// live push surface — pi reads its workspace model at child spawn.
// errors.Is-able so future callers distinguish it from transport
// failures.
var ErrModelPushSpawnBounded = errors.New("pi: workspace model is spawn-bounded (settings.json is read at child spawn; the persisted selection lands via the boot chain / credential resync — there is no live push surface)")

// ModelsClient is the pi arm of handlers.ModelClient: the model
// catalog over the bridge's control surface, rendered into the
// ModelClient interchange shape. Constructed ONCE at the selection
// point and shared; every call resolves the workspace's pod + password
// fresh (the PodTransport contract), so pod migrations and password
// rotations are transparent.
type ModelsClient struct {
	transport *PodTransport
	logger    *zap.Logger
}

// NewModelsClient builds the pi ModelClient arm from the same wiring
// inputs the opencode WorkspaceClient receives (the password + pod-IP
// resolvers the API's selection point holds).
func NewModelsClient(
	pw func(ctx context.Context, workspaceID string) (string, error),
	ip agent.WorkspacePodResolver,
	logger *zap.Logger,
) *ModelsClient {
	if logger == nil {
		logger = zap.NewNop()
	}
	return &ModelsClient{
		transport: NewPodTransport(pw, ip, logger),
		logger:    logger,
	}
}

// ListModels fetches the workspace's model catalog (get_available_models
// over the bridge's control RPC) and answers it as the typed
// interchange catalog (#2222 gap 2 — the arm renders the neutral
// entries directly; no sibling-arm JSON is forged). The userID rides
// the transport's resolver so an ownership-checking pod resolver
// enforces the same contract the opencode path enforces.
func (m *ModelsClient) ListModels(ctx context.Context, userID, workspaceID string) (*agent.ModelCatalog, error) {
	c, err := m.transport.Control(ctx, userID, workspaceID)
	if err != nil {
		return nil, err
	}
	data, err := call(ctx, c, cmdGetAvailableModels())
	if err != nil {
		return nil, fmt.Errorf("pi models client: get_available_models: %w", err)
	}
	res := piModelsData{}
	if err := decodeInto(data, &res); err != nil {
		return nil, fmt.Errorf("pi models client: get_available_models decode: %w", err)
	}
	return interchangeCatalog(res.Models), nil
}

// PatchConfig is the spawn-bounded verdict (see ErrModelPushSpawnBounded).
// The config map's "model" key (the only key the ModelsHandler sends)
// is echoed into the verdict so the handler's warn log names what was
// durably persisted.
func (m *ModelsClient) PatchConfig(_ context.Context, _, _ string, config map[string]any) error {
	model, _ := config["model"].(string)
	if model != "" {
		return fmt.Errorf("%w (model %q)", ErrModelPushSpawnBounded, model)
	}
	return ErrModelPushSpawnBounded
}

// --- the interchange conversion -------------------------------------------

// interchangeCatalog converts the pi catalog objects into the seam's
// typed agent.ModelCatalog (#2222 gap 2 — the ProviderEntry pattern:
// neutral entries at the seam; the pi wire shapes stay in this
// package). Entries with no provider or no id are skipped: the
// interchange's whole point is the qualified "providerID/modelID"
// routing form (the handler's resolveCatalogModel + pi's own
// set_model both need the provider half), so a provider-less entry
// is unroutable on every consumer — surfaced as absence, never as a
// malformed catalog.
func interchangeCatalog(models []piModelObject) *agent.ModelCatalog {
	cat := &agent.ModelCatalog{
		Connected: []string{},
		Providers: []agent.ModelProviderEntry{},
	}
	byProvider := map[string]map[string]agent.ModelEntry{}
	order := []string{}
	for _, m := range models {
		if m.Provider == "" || m.ID == "" {
			continue
		}
		pm, ok := byProvider[m.Provider]
		if !ok {
			pm = map[string]agent.ModelEntry{}
			byProvider[m.Provider] = pm
			order = append(order, m.Provider)
			cat.Connected = append(cat.Connected, m.Provider)
		}
		entry := agent.ModelEntry{ID: m.ID, Name: m.Name}
		if m.Cost != nil {
			entry.Cost = agent.ModelCost{Input: m.Cost.Input, Output: m.Cost.Output}
		}
		if len(m.Input) > 0 {
			// The input-modality list is the only truthful image signal
			// pi carries (seamModelImageInfo's rule): a present list is
			// a KNOWN verdict, an absent list must stay unknown — so the
			// vision tri-state is emitted ONLY when the list is present
			// (nil → unknown, never false).
			vision := false
			for _, mod := range m.Input {
				if mod == "image" {
					vision = true
					break
				}
			}
			entry.SupportsVision = &vision
		}
		pm[m.ID] = entry
	}
	for _, p := range order {
		cat.Providers = append(cat.Providers, agent.ModelProviderEntry{ID: p, Models: byProvider[p]})
	}
	return cat
}
