// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

// model_preflight.go — the spawn-side half of the no-silent-fallback
// contract (tsk-cloven-loggia-thirsts, the 2026-12-13 incident, plus
// its design-review refinement): the config writer now refuses to
// render an unresolvable model claim, so an unresolvable selection can
// no longer land silently — but a pod whose model leg already failed
// (the boot chain's model apply errored, or the on-disk selection was
// orphaned by a provider rotation) would still mint worker sessions
// that run model-blind on the harness default. The gate answers one
// question BEFORE the session create — "will the model the config
// carries actually be served by THIS harness?" — and its refusals are
// the typed error codes the board spawner branches on
// (agentd.IsModelRefusalCode), surfacing the story wait_reason instead
// of burning a lease episode on a born-doomed session.
//
// Three legs, in order:
//
//   - (a) the writer's model-source report: a source set against the
//     rendered provider set but not resolving it — the
//     drift/transitional shape (model_unresolved).
//   - (b) the model-resolution warning marker: a configured selection
//     failed to land at the last materialize (the boot chain recorded
//     it where healthz reads it) (model_unresolved).
//   - (c) THE IMAGE CATALOG (the refinement): when the model leg
//     ROUTES, the resolved id must be served by the HARNESS IMAGE's
//     live catalog — the seam's AvailableModels (opencode GET /provider
//     / 2.x /api/model; pi get_available_models), the image's embedded
//     catalog plus the rendered providers it actually loaded,
//     connected-credential filtered. The last successful render is NOT
//     the truth about what the image serves: an image bump that dropped
//     a model, a credential that stopped resolving, or a config the
//     harness failed to load all false-green a render-only check. A
//     render-vs-image disagreement is itself surfaced: the refusal
//     names which side serves what (the render resolved it, the image
//     does not list it — and whether the provider survives at all).
//   - (c2) THE STAMPED REF (design 0080 class 5): the DISPATCH's own
//     model ref (spec["model"] — the board's tier-applied stamp) is
//     validated against the SAME image catalog, independently of the
//     config leg: the config-carried ref and the dispatched ref can
//     differ (the tier override is the point), and a project-tier ref
//     the image cannot serve must fail the spawn loudly before a
//     session is created. This leg plus the post-apply stamp
//     verification (workflow_execute.go's verifyAgentNodeModelStamp)
//     are the #2348 neighborhood's permanent guard: the image proves
//     it SERVES the ref, the read-back proves the child BOOTED it.
//
// The probe failure posture is the A8 agent_list_failed twin
// (model_catalog_failed): an unvalidatable dispatch is not a
// validatable-in-practice one — fail the node loudly, never pass
// through unvalidated. The enrichment probes on the (a)/(b) refusals
// are best-effort: the refusal stands on the config evidence; the
// image side of the disagreement is added when readable.
//
// Cost: two in-memory probes + one small tmpfs read, plus the image
// catalog probe only when a model id is actually in play — TTL-cached
// (60s, the model-handler cache cadence) and invalidated on the writer
// Apply sites (credential resync, relay injection), so a resync that
// drops a provider is visible to the very next spawn. Config-time,
// against the incident's hours of attempt-burn. The inputs are the
// same surfaces statusz and healthz already read — one derivation, no
// new state.

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"sync"
	"time"

	"github.com/lenaxia/llmsafespaces/pkg/agent"
	"github.com/lenaxia/llmsafespaces/pkg/agentd"
	"github.com/lenaxia/llmsafespaces/pkg/session"
)

// modelCatalogCacheTTL bounds the image-catalog probe cadence: the
// catalog is spawn-frozen on pi (children read models.json at boot) and
// opencode's catalog changes only on credential/resync events, which
// invalidate explicitly — the TTL is the drift bound for anything else
// (the model-handler cache's cadence, pinned there as one minute).
const modelCatalogCacheTTL = time.Minute

// modelCatalogCache holds the last successful image-catalog probe —
// the agentRegistryCache pattern (password-keyed; a pod recreation is
// a new agentd process, so an image bump starts cold) plus a TTL and
// an explicit invalidation the writer Apply sites call.
var modelCatalogCache struct {
	sync.Mutex
	password string
	at       time.Time
	// qualified holds "providerID/modelID" pairs; providerless holds
	// bare model ids whose entry named no provider (the fallback
	// membership match — never a false refusal on a shape variant).
	qualified    map[string]bool
	providerless map[string]bool
	providers    map[string]bool
}

func invalidateModelCatalogCache() {
	modelCatalogCache.Lock()
	modelCatalogCache.password = ""
	modelCatalogCache.qualified = nil
	modelCatalogCache.providerless = nil
	modelCatalogCache.providers = nil
	modelCatalogCache.Unlock()
}

// modelCatalogProbeAttempts bounds the image-catalog probe's retry: the
// probe rides the same gateway every spawn's dispatch rides, and a
// flapping gateway serves HTML error pages mid-window — the parse
// failure is a TRANSPORT fact ("invalid character '<'"), not a catalog
// fact. The A8 fail-loud posture is preserved: after the attempts the
// failure stands (an unvalidatable dispatch still refuses loudly) —
// the retries only smooth the transient window (the 2026-12-20 storm:
// the board's spawns died at the probe during every gateway flap while
// manual dispatch, which never probes, worked).
const modelCatalogProbeAttempts = 3

// modelCatalogRetryBackoff is the probe retry's backoff ladder.
var modelCatalogRetryBackoff = []time.Duration{300 * time.Millisecond, 900 * time.Millisecond}

// seamClientFactory is the probe's client seam — the pin-overridable
// indirection (the production default is seamClientWithPassword; the
// pins script transient-transport failures through it).
var seamClientFactory = seamClientWithPassword

// probeModelsWithRetry runs the image-catalog probe with the bounded
// retry: a failed attempt re-arms (the gateway flap's HTML error page
// is a transport fact), the failure stands only after the attempts —
// the fail-loud posture intact, the transient window smoothed.
func probeModelsWithRetry(ctx context.Context, password string) ([]session.ModelInfo, error) {
	var lastErr error
	for attempt := 0; attempt < modelCatalogProbeAttempts; attempt++ {
		if attempt > 0 {
			select {
			case <-time.After(modelCatalogRetryBackoff[min(attempt-1, len(modelCatalogRetryBackoff)-1)]):
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		models, err := seamClientFactory(password).AvailableModels(ctx)
		if err == nil {
			return models, nil
		}
		lastErr = err
	}
	return nil, lastErr
}

// harnessModelCatalog probes the harness image's live model catalog
// through the ONE seam selection point (the same client the A8
// registry probe uses) and renders the membership sets the gate
// checks. A failed probe returns non-empty (code, detail) — the
// caller's model_catalog_failed posture.
func harnessModelCatalog(ctx context.Context, password string) (qualified, providerless, providers map[string]bool, failCode, failDetail string) {
	modelCatalogCache.Lock()
	cached := modelCatalogCache.qualified != nil && modelCatalogCache.password == password &&
		time.Since(modelCatalogCache.at) < modelCatalogCacheTTL
	if cached {
		q, pl, pr := modelCatalogCache.qualified, modelCatalogCache.providerless, modelCatalogCache.providers
		modelCatalogCache.Unlock()
		return q, pl, pr, "", ""
	}
	modelCatalogCache.Unlock()

	models, err := probeModelsWithRetry(ctx, password)
	if err != nil {
		return nil, nil, nil, "model_catalog_failed",
			fmt.Sprintf("the harness image's model catalog could not be probed: %v", err)
	}
	q := make(map[string]bool, len(models))
	pl := make(map[string]bool)
	pr := make(map[string]bool, len(models))
	for _, m := range models {
		if m.ID == "" {
			continue
		}
		if m.Provider != "" {
			q[m.Provider+"/"+m.ID] = true
			pr[m.Provider] = true
		} else {
			pl[m.ID] = true
		}
	}
	modelCatalogCache.Lock()
	modelCatalogCache.password = password
	modelCatalogCache.at = time.Now()
	modelCatalogCache.qualified = q
	modelCatalogCache.providerless = pl
	modelCatalogCache.providers = pr
	modelCatalogCache.Unlock()
	return q, pl, pr, "", ""
}

// modelPreflightGate builds the spawn-side model pre-flight off the
// seams the process already holds: the runtime writer's
// ModelSourceReporter, the harness's model-resolution warning marker,
// and the workspace password for the image-catalog probe. The
// stampedModel argument is the DISPATCH's own model ref (spec["model"]
// — the board's tier-applied stamp, design 0077 §5.1 step 2) and
// extends leg (c) to it (design 0080 class 5): the config-carried ref
// and the dispatched ref can differ (the whole point of the tier
// override), and a project-tier ref the image cannot serve must fail
// the spawn loudly BEFORE a session is created — validating only the
// config leg would wave the doomed spawn through. "" code = pass;
// non-empty code = the typed refusal (agentd.IsModelRefusalCode — or
// model_catalog_failed, the plain-failure posture).
func modelPreflightGate(deps serverDeps) func(ctx context.Context, stampedModel string) (string, string) {
	return func(ctx context.Context, stampedModel string) (string, string) {
		var (
			routedID   string // "providerID/modelID" — the leg-(c) subject
			failedID   string // a configured selection that did not land/resolve
			baseCode   string
			baseDetail string
		)
		// (a) The writer's model leg.
		if deps.agentConfigWriter != nil {
			if reporter, ok := deps.agentConfigWriter.(agent.ModelSourceReporter); ok {
				s := reporter.ModelSourceRouted()
				switch {
				case s.Routed && s.Provider != "":
					routedID = s.Provider + "/" + s.Model
				case !s.Routed && s.UnresolvedModel != "":
					failedID = s.UnresolvedModel
					baseCode, baseDetail = agentd.ErrorCodeModelUnresolved, s.Reason
				}
			}
		}
		// (b) The model-resolution marker: a configured selection failed
		// to land at the last materialize. Absent/empty/unparseable = no
		// signal. The marker leg wins over a bare no-source pass (the
		// writer legs above stay as reported).
		if warnPath := harnessModelWarnPath(); warnPath != "" {
			if data, err := os.ReadFile(warnPath); err == nil && len(data) > 0 {
				var payload struct {
					DefaultModel string `json:"defaultModel"`
				}
				if json.Unmarshal(data, &payload) == nil && payload.DefaultModel != "" {
					if failedID == "" {
						failedID = payload.DefaultModel
						baseCode = agentd.ErrorCodeModelUnresolved
						baseDetail = fmt.Sprintf("model-resolution warning present: configured default model %q did not resolve at the last materialize — the harness would fall back to its own default; fix the workspace model selection before spawning workers", payload.DefaultModel)
					}
				}
			}
		}

		// (c2) THE STAMPED REF (design 0080 class 5): the dispatch's
		// own model — the board's tier-applied stamp — must be served
		// by the harness image's live catalog too. Validating only the
		// config-carried ref (the leg-(c) gap) waves through the spawn
		// whose story demands a model the image dropped: the apply
		// would 200 into a harness that cannot serve it. The stamped
		// check runs BEFORE the session create (a config-time refusal
		// is cheaper than a harness round-trip) and FIRST — the
		// dispatch's ref is the spawn's contract.
		if stampedModel != "" {
			qualified, providerless, providers, failCode, failDetail := harnessModelCatalog(ctx, deps.password)
			if failCode != "" {
				return failCode, fmt.Sprintf("the dispatched model %q could not be validated: %s", stampedModel, failDetail)
			}
			if !modelServedBy(qualified, providerless, stampedModel) {
				provider, _, _ := splitQualified(stampedModel)
				disagreement := fmt.Sprintf("the dispatched model %q (the story's tier-applied stamp) is NOT served by the harness image's live catalog", stampedModel)
				if providers[provider] {
					disagreement += fmt.Sprintf(" (provider %q is served but does not list the model — the image's embedded catalog or a dropped credential removed it)", provider)
				} else {
					disagreement += fmt.Sprintf(" (provider %q is not in the image catalog either — an image bump likely dropped it; %d provider(s) served)", provider, len(providers))
				}
				return agentd.ErrorCodeModelNotInImageCatalog, disagreement
			}
		}
		if routedID == "" && failedID == "" {
			return "", "" // no configured selection in play — the sibling story's territory
		}

		// The image-catalog probe: REQUIRED when a routed id must be
		// validated (leg c); best-effort enrichment on a config refusal.
		qualified, providerless, providers, failCode, failDetail := harnessModelCatalog(ctx, deps.password)

		if baseCode != "" {
			// Legs (a)/(b) refuse on config evidence; the image side of
			// the disagreement is surfaced when readable (the
			// refinement: the disagreement itself is named, never
			// silently resolved one way or the other).
			if failCode != "" {
				return baseCode, baseDetail + " (the harness image's catalog could not be probed to name the disagreement: " + failDetail + ")"
			}
			if modelServedBy(qualified, providerless, failedID) {
				return baseCode, baseDetail + " — DISAGREEMENT: the harness image's catalog DOES serve this id, so the rendered config is stale (re-materialize/resync heals; the spawn is refused until the config routes it)"
			}
			return baseCode, baseDetail + " (the harness image's catalog does not serve this id either — an image bump may have dropped it)"
		}

		// (c) The image-catalog validation of the ROUTED id: the render
		// resolving it is not the truth about what the image serves.
		if failCode != "" {
			return failCode, failDetail
		}
		if modelServedBy(qualified, providerless, routedID) {
			return "", "" // the render and the image agree — the spawn may proceed
		}
		provider, _, _ := splitQualified(routedID)
		disagreement := fmt.Sprintf("model %q resolves against the rendered provider config but is NOT served by the harness image's live catalog", routedID)
		if providers[provider] {
			disagreement += fmt.Sprintf(" (provider %q is served but does not list the model — the image's embedded catalog or a dropped credential removed it; the last render is stale)", provider)
		} else {
			disagreement += fmt.Sprintf(" (provider %q is not in the image catalog either — an image bump likely dropped it; the last render is stale; %d provider(s) served)", provider, len(providers))
		}
		return agentd.ErrorCodeModelNotInImageCatalog, disagreement
	}
}

// modelServedBy reports whether the catalog probe's membership sets
// serve the id — the qualified hit first, then the providerless
// fallback (a bare model id whose catalog entry named no provider:
// never a false refusal on a shape variant). Shared by the gate's
// leg-(c) and leg-(c2) arms so the two can never disagree.
func modelServedBy(qualified, providerless map[string]bool, id string) bool {
	if qualified[id] {
		return true
	}
	if _, modelOnly, ok := splitQualified(id); ok && providerless[modelOnly] {
		return true
	}
	return false
}

// splitQualified splits "providerID/modelID" on the FIRST "/" (the
// opencode routing convention; the empty-tail guard mirrors the
// resolvers).
func splitQualified(id string) (provider, model string, ok bool) {
	for i := 0; i < len(id); i++ {
		if id[i] == '/' {
			if i == 0 || i == len(id)-1 {
				return "", "", false
			}
			return id[:i], id[i+1:], true
		}
	}
	return "", "", false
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
