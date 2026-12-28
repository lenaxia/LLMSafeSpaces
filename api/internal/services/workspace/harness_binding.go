// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package workspace

import (
	"context"
	"fmt"
	"strings"

	k8serrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/util/retry"

	apierrors "github.com/lenaxia/llmsafespaces/api/internal/errors"
	agent "github.com/lenaxia/llmsafespaces/pkg/agent"
	v1 "github.com/lenaxia/llmsafespaces/pkg/apis/llmsafespaces/v1"
	"github.com/lenaxia/llmsafespaces/pkg/settings"
	"github.com/lenaxia/llmsafespaces/pkg/types"
)

// harness_binding.go — the API tier of the bind-once harness model
// (owner ruling 2026-11-16: workspaces do NOT switch harnesses — one
// harness per workspace, bound once, immutable forever; the
// 2026-11-15 prelim's switch-with-recreate design was REJECTED, so
// there is deliberately NO switch or recreate endpoint anywhere).
//
// The three bind entrances:
//
//   - CREATE with harness   — bound at create (buildWorkspaceCRD
//     writes spec.harness directly);
//   - CREATE without        — UNBOUND: the CRD carries the
//     AnnotationHarnessUnbound marker and no pod is built until …
//   - PUT /harness          — the explicit bind (bind-while-null), or
//   - first session         — POST /sessions/new {harness} binds
//     atomically with the session (the frontend picker's submit);
//     an omitted harness on an unbound workspace binds opencode
//     (the non-interactive default — programmatic callers and board
//     workers never present a choice).
//
// Every other harness-bearing write is a 409 harness_immutable
// (NewHarnessImmutableError); the validating webhook's admission
// denial is the CRD-tier twin.

// knownHarness reports whether h is a harness the platform knows —
// the ONE registry's vocabulary (pkg/agent/harness_registry.go,
// #2222 gap 3), not a hand-spelled list.
func knownHarness(h string) bool {
	return agent.IsKnownHarness(agent.AgentType(h))
}

// EnabledHarnesses returns the instance's enabled harness set (the
// picker's offer list): opencode ALWAYS (union-enforced — the
// platform's default harness cannot be withdrawn), plus every OTHER
// registry harness the instance lists (settings key
// harness.enabled; v1 platform config per the ruling). The registry
// drives the offer (#2222 gap 3: the former pi hardcode here was a
// third-harness edit site). Unknown values cannot be written any more
// (PUT validates against the registry, tsk-torrid-sapling-kicks);
// values that predate that check are ignored here. A settings failure
// degrades to opencode-only (the pre-ruling offer), never to an
// error: reads must not 500 on a settings hiccup — but the degrade is
// OBSERVABLE: it ticks llmsafespaces_harness_enabled_read_fallback_total
// (the LLMSafeSpacesHarnessEnabledReadFallback alert) and HarnessCatalog
// flags it for the admin UI and the harness_list MCP tools.
//
// tsk-crimson-tanker-endures: the offer is the enabled set MINUS what
// this deployment's controller cannot deliver (harnessUndeliverable —
// pi without the sidecar topology, a missing overlay image). An
// enabled-but-undeliverable harness is never offered; HarnessCatalog
// lists it with the reason, so the omission is never silent.
func (s *Service) EnabledHarnesses(ctx context.Context) []string {
	enabled, _ := s.enabledHarnessSet(ctx)
	return s.offeredHarnesses(enabled)
}

// harnessUndeliverable returns why this deployment's controller cannot
// deliver h ("" = deliverable). Source: Config.UndeliverableHarnesses
// (the chart's harnessDelivery facts, the same values the controller's
// flags render from).
func (s *Service) harnessUndeliverable(h string) string {
	if s.config == nil {
		return ""
	}
	return s.config.UndeliverableHarnesses[h]
}

// UnavailableHarnesses lists the ENABLED harnesses this deployment's
// controller cannot deliver, each with its reason — the picker's
// visible note (never a silent omission). nil when every enabled
// harness is offered.
func (s *Service) UnavailableHarnesses(ctx context.Context) []types.HarnessUnavailable {
	enabled, _ := s.enabledHarnessSet(ctx)
	var out []types.HarnessUnavailable
	for _, h := range enabled {
		if reason := s.harnessUndeliverable(h); reason != "" {
			out = append(out, types.HarnessUnavailable{ID: h, Reason: reason})
		}
	}
	return out
}

// offeredHarnesses filters an enabled set down to the deliverable ones,
// keeping order.
func (s *Service) offeredHarnesses(enabled []string) []string {
	out := make([]string, 0, len(enabled))
	for _, h := range enabled {
		if s.harnessUndeliverable(h) == "" {
			out = append(out, h)
		}
	}
	return out
}

// enabledHarnessSet is the one computation behind EnabledHarnesses and
// HarnessCatalog. The error is non-nil only on the read-failure
// fallback (the returned set is then opencode-only).
func (s *Service) enabledHarnessSet(ctx context.Context) ([]string, error) {
	out := []string{string(v1.HarnessOpencode)}
	if s.instanceSettings == nil {
		return out, nil
	}
	list, err := s.instanceSettings.GetStrings(ctx, settings.KeyHarnessEnabled.Name())
	if err != nil {
		countHarnessEnabledReadFallback()
		s.logger.Warn("harness enabled-set read failed; serving opencode-only", "error", err.Error())
		return out, err
	}
	// Canonical registry order, no duplicates: one pass over the
	// registry, membership-tested against the settings list.
	listed := make(map[string]bool, len(list))
	for _, h := range list {
		listed[h] = true
	}
	for _, spec := range agent.KnownHarnesses() {
		if spec.Type == agent.AgentTypeOpenCode {
			continue // already offered unconditionally
		}
		if listed[string(spec.Type)] {
			out = append(out, string(spec.Type))
		}
	}
	return out, nil
}

// HarnessCatalog returns every registry harness with its enabled,
// locked and deliverable flags (GET /api/v1/harnesses; the harness_list
// MCP tools; the platform-admin Harnesses control). Enabled is the
// harness.enabled membership; Deliverable/UnavailableReason say
// whether this controller can build it; the top-level Enabled is the
// effective OFFER (enabled AND deliverable). Fallback/FallbackReason
// flag the read-failure degrade so a hidden pi is never silent.
func (s *Service) HarnessCatalog(ctx context.Context) types.HarnessCatalog {
	enabled, err := s.enabledHarnessSet(ctx)
	on := make(map[string]bool, len(enabled))
	for _, h := range enabled {
		on[h] = true
	}
	cat := types.HarnessCatalog{Enabled: s.offeredHarnesses(enabled)}
	for _, spec := range agent.KnownHarnesses() {
		id := string(spec.Type)
		reason := s.harnessUndeliverable(id)
		cat.Harnesses = append(cat.Harnesses, types.HarnessCatalogEntry{
			ID:                id,
			Description:       spec.Description,
			Enabled:           on[id],
			Locked:            spec.Type == agent.AgentTypeOpenCode,
			Deliverable:       reason == "",
			UnavailableReason: reason,
		})
	}
	if err != nil {
		cat.Fallback = true
		cat.FallbackReason = "the harness.enabled setting could not be read (" + err.Error() +
			"); serving the opencode-only fallback — any other configured harness is hidden from new-workspace pickers until the settings read recovers"
	}
	return cat
}

// harnessEnabled reports whether h is in the instance's enabled set
// (harness.enabled membership — deliverability is checked separately so
// the refusal can name its own reason).
func (s *Service) harnessEnabled(ctx context.Context, h string) bool {
	enabled, _ := s.enabledHarnessSet(ctx)
	for _, e := range enabled {
		if e == h {
			return true
		}
	}
	return false
}

// validateHarnessForBind checks a requested bind value: non-empty,
// known, deliverable by this controller, and enabled. Validation
// errors are 422-shaped; an undeliverable harness is the typed 422
// harness_not_deliverable naming the reason (tsk-crimson-tanker-endures:
// refused at create/bind, never accepted and then refused at pod build).
func (s *Service) validateHarnessForBind(ctx context.Context, harness string) error {
	if harness == "" {
		return apierrors.NewValidationError(
			"harness is required: choose one of the instance's enabled harnesses",
			map[string]interface{}{"field": "harness", "harnessOptions": s.EnabledHarnesses(ctx)},
			fmt.Errorf("harness is empty"))
	}
	if !knownHarness(harness) {
		return apierrors.NewValidationError(
			fmt.Sprintf("unknown harness %q (known: %s)", harness, strings.Join(agent.HarnessTypeNames(), ", ")),
			map[string]interface{}{"field": "harness"},
			fmt.Errorf("unknown harness %q", harness))
	}
	if reason := s.harnessUndeliverable(harness); reason != "" {
		return apierrors.NewHarnessNotDeliverableError(harness, reason, s.EnabledHarnesses(ctx))
	}
	if !s.harnessEnabled(ctx, harness) {
		return apierrors.NewValidationError(
			fmt.Sprintf("harness %q is not enabled on this instance", harness),
			map[string]interface{}{"field": "harness", "harnessOptions": s.EnabledHarnesses(ctx)},
			fmt.Errorf("harness %q not in enabled set", harness))
	}
	return nil
}

// effectiveBoundHarness resolves a CRD's binding state to the harness
// the workspace effectively runs: spec.harness when bound; opencode
// for LEGACY marker-less empty-harness objects (pre-ruling creates
// under the old schema default — bound opencode in every observable
// way, and backfilled to explicit by the controller); "" only for a
// genuinely born-unbound workspace (marker present). The second
// return is true when the workspace is bound (non-empty effective
// value).
func effectiveBoundHarness(crd *v1.Workspace) (string, bool) {
	if crd.Spec.Harness != "" {
		return string(crd.Spec.Harness), true
	}
	if crd.Annotations[v1.AnnotationHarnessUnbound] == "true" {
		return "", false
	}
	// Legacy: absent harness = the old default, opencode.
	return string(v1.HarnessOpencode), true
}

// harnessPtr boxes a harness string for the DTOs (nil = unbound).
func harnessPtr(h string) *string {
	if h == "" {
		return nil
	}
	v := h
	return &v
}

// BindWorkspaceHarness services PUT /workspaces/:id/harness — the
// explicit bind-while-null (owner ruling 2026-11-16). Idempotent on
// the already-bound-same-value path (200, alreadyBound); any other
// value on a bound workspace is a 409 harness_immutable; a disabled
// or unknown harness is a 422. There is NO unbind and NO switch.
func (s *Service) BindWorkspaceHarness(ctx context.Context, userID, workspaceID, harness string) (*types.BindHarnessResult, error) {
	if err := s.verifyOwner(ctx, userID, workspaceID); err != nil {
		return nil, err
	}

	crd, err := func() (*v1.Workspace, error) {
		wsClient, wErr := s.workspaceCRDClient()
		if wErr != nil {
			return nil, wErr
		}
		return wsClient.Get(ctx, workspaceID, metav1.GetOptions{})
	}()
	if err != nil {
		if k8serrors.IsNotFound(err) {
			return nil, apierrors.NewNotFoundError("workspace", workspaceID, err)
		}
		return nil, apierrors.NewInternalError("workspace_get_failed", err)
	}

	current, bound := effectiveBoundHarness(crd)
	if bound {
		if harness == current {
			// Idempotent no-op — including on a harness the instance
			// has since disabled: bound workspaces ignore enablement
			// changes (immutability protects them).
			return &types.BindHarnessResult{
				Harness:        current,
				AlreadyBound:   true,
				HarnessOptions: s.EnabledHarnesses(ctx),
			}, nil
		}
		// Any other value — a different harness OR the empty unbind
		// attempt — is the loud 409 ("value -> anything else").
		return nil, apierrors.NewHarnessImmutableError(workspaceID, current, harness)
	}

	// Genuinely unbound (born-unbound marker): "" is the required-field
	// 422 here (nothing to be idempotent against); a value is validated
	// against the enabled set, then bound exactly once.
	if err := s.validateHarnessForBind(ctx, harness); err != nil {
		return nil, err
	}
	if err := s.bindUnboundWorkspace(ctx, workspaceID, harness); err != nil {
		return nil, err
	}
	s.logger.Info("workspace harness bound (explicit)", "workspaceID", workspaceID, "harness", harness)
	return &types.BindHarnessResult{
		Harness:        harness,
		HarnessOptions: s.EnabledHarnesses(ctx),
	}, nil
}

// bindUnboundWorkspace performs the one-time ""→value spec write on a
// born-unbound workspace: fresh-read + conflict-retry (the
// clearForceRecycleAnnotation shape), sets spec.harness, and VERIFIES
// persistence (the read-back below). The born-unbound marker is
// deliberately NOT touched by the bind write itself (review r2, the
// pruned-bind marker-consumption finding): on a skewed cluster the
// apiserver prunes the write's spec.harness while a marker deletion in
// the SAME write would persist (annotations are schema-known) — the
// workspace would then read as legacy-bound opencode
// (effectiveBoundHarness's marker-less arm), un-re-drivable (PUT
// harness_immutable, invisible to the recovery sweep's filter) while
// the degraded hint promised the choice was kept. The marker is
// removed only AFTER the verify confirms the bind landed
// (clearUnboundMarkerAfterVerifiedBind). A lost race (another writer
// bound first) re-reads as bound: same value → clean return; different
// value → 409 harness_immutable (the webhook denied the loser, which
// also surfaces here as a conflict-shaped retry exit — both converge
// on the re-read verdict).
func (s *Service) bindUnboundWorkspace(ctx context.Context, workspaceID, harness string) error {
	return retry.RetryOnConflict(retry.DefaultBackoff, func() error {
		fresh, err := func() (*v1.Workspace, error) {
			wsClient, wErr := s.workspaceCRDClient()
			if wErr != nil {
				return nil, wErr
			}
			return wsClient.Get(ctx, workspaceID, metav1.GetOptions{})
		}()
		if err != nil {
			return apierrors.NewInternalError("workspace_get_failed", err)
		}
		current, bound := effectiveBoundHarness(fresh)
		if bound {
			if harness == current {
				return nil // idempotent: someone bound our exact value
			}
			return apierrors.NewHarnessImmutableError(workspaceID, current, harness)
		}
		if fresh.Spec.Harness == "" && fresh.Annotations[v1.AnnotationHarnessUnbound] != "true" {
			// A legacy object that lost its race with the controller's
			// backfill stamp read window: only opencode may be stamped.
			if harness != string(v1.HarnessOpencode) {
				return apierrors.NewHarnessImmutableError(workspaceID, string(v1.HarnessOpencode), harness)
			}
		}
		fresh.Spec.Harness = v1.HarnessType(harness)
		// The marker STAYS on the bind write (review r2): it is the
		// re-drive discriminator, and on a skewed cluster it is the only
		// part of a pruned bind that must survive. Removal is deferred to
		// clearUnboundMarkerAfterVerifiedBind below.
		wsClient, err := s.workspaceCRDClient()
		if err != nil {
			return apierrors.NewInternalError("workspace_client_failed", err)
		}
		if _, err := wsClient.Update(ctx, fresh); err != nil {
			if k8serrors.IsConflict(err) {
				return err // retry
			}
			if k8serrors.IsForbidden(err) || k8serrors.IsInvalid(err) {
				// The webhook denied us (admission denial surfaces as
				// Forbidden/Invalid): re-read once for the verdict,
				// handing it the original denial so a non-binding
				// refusal is surfaced in its own class.
				return s.rereadBindingVerdict(ctx, workspaceID, harness, err)
			}
			return apierrors.NewInternalError("harness_bind_failed", err)
		}
		// VERIFY (CRD-skew seam, owner report 2026-11-16): a structural
		// apiserver serving the pre-.15 Workspace CRD PRUNES spec.harness
		// and returns success — reporting a bind that never landed parks
		// the born-unbound workspace in Creating forever (no pod, no
		// error, no event). Read back; an unlanded bind is a LOUD
		// internal error naming the operator action, never a silent
		// no-op. (Also collapses the benign re-entrancy: a concurrent
		// same-value bind reads back bound and returns clean.)
		after, err := func() (*v1.Workspace, error) {
			wsClient, wErr := s.workspaceCRDClient()
			if wErr != nil {
				return nil, wErr
			}
			return wsClient.Get(ctx, workspaceID, metav1.GetOptions{})
		}()
		if err != nil {
			return apierrors.NewInternalError("workspace_get_failed", err)
		}
		if after.Spec.Harness == "" {
			// #2092: the verdict is now OBSERVABLE, not just returned —
			// the counter (LLMSafeSpacesHarnessBindNotPersisted alert
			// rides it), the create-probe cache invalidation (the next
			// harness-less create re-probes instead of trusting a stale
			// "supported"), and the degraded condition the picker/sidebar
			// surfaces ("blocked on cluster CRD — operator action
			// required") instead of an unbounded Creating spinner.
			countBindNotPersisted(bindNotPersistedSurfaceBindVerify)
			s.harnessCapability.invalidate()
			s.markBindNotPersisted(ctx, workspaceID)
			return apierrors.NewInternalError("harness_bind_not_persisted", fmt.Errorf(
				"the harness bind for workspace %s was accepted but did not persist (spec.harness reads back empty) — the cluster's Workspace CRD predates 0.44.15 (helm does not upgrade crds/; the operator must `kubectl apply -f helm/crds/workspace.yaml`); retry the bind after the CRD lands",
				workspaceID,
			))
		}
		// The bind LANDED: now, and only now, the waiting-state marker
		// goes (still-unbound re-drives above never reach this line, so
		// a skewed cluster can never consume the discriminator).
		s.clearUnboundMarkerAfterVerifiedBind(ctx, workspaceID)
		return nil
	})
}

// markBindNotPersisted writes the DEGRADED verdict on the workspace
// itself: HarnessBindingPending=True/BindNotPersisted (#2092 ruling 3),
// the surface the picker/sidebar reads to replace the unbounded
// "waiting for harness selection" Creating state with the operator-
// actionable hint. Best-effort by design: the named error above is the
// primary surface — a condition-write failure (conflict exhaustion,
// transient apiserver error) logs and never masks the bind verdict. The
// condition heals on the next SUCCESSFUL bind: the controller's bound
// path (clearHarnessBindingPending) flips any True
// HarnessBindingPending to False/HarnessBound regardless of reason.
func (s *Service) markBindNotPersisted(ctx context.Context, workspaceID string) {
	wsClient, err := s.workspaceCRDClient()
	if err != nil {
		s.logger.Warn("bind-not-persisted condition write skipped: no workspace client", "workspaceID", workspaceID)
		return
	}
	err = retry.RetryOnConflict(retry.DefaultRetry, func() error {
		current, err := wsClient.Get(ctx, workspaceID, metav1.GetOptions{})
		if err != nil {
			return err
		}
		if !upsertBindNotPersistedCondition(current) {
			return nil // already standing — idempotent
		}
		_, err = wsClient.UpdateStatus(ctx, current)
		return err
	})
	if err != nil {
		// Never mask the bind verdict; the next failed bind re-attempts.
		s.logger.Warn("bind-not-persisted condition write failed (non-fatal; the bind error remains the verdict)",
			"workspaceID", workspaceID, "error", err.Error())
	}
}

// clearUnboundMarkerAfterVerifiedBind removes the born-unbound marker
// from a workspace whose bind has VERIFIED landed (the deferred half of
// the pruned-bind fix: the bind write itself never touches the marker,
// so a pruned bind leaves the workspace re-drivable). Best-effort by
// design: a leftover marker on a BOUND workspace is inert
// (effectiveBoundHarness reads spec.harness first; the controller's
// unbound gate, the legacy backfill, and the recovery sweep's filter
// all key on spec.harness==""), so a conflict-exhausted cleanup logs
// and never masks the bind result. Defensive guard: it never strips
// the marker from an object that reads unbound — that state is always
// re-read fresh here, and an unbound verdict aborts the cleanup.
func (s *Service) clearUnboundMarkerAfterVerifiedBind(ctx context.Context, workspaceID string) {
	wsClient, err := s.workspaceCRDClient()
	if err != nil {
		s.logger.Warn("born-unbound marker cleanup skipped: no workspace client", "workspaceID", workspaceID)
		return
	}
	err = retry.RetryOnConflict(retry.DefaultRetry, func() error {
		current, err := wsClient.Get(ctx, workspaceID, metav1.GetOptions{})
		if err != nil {
			return err
		}
		if current.Annotations[v1.AnnotationHarnessUnbound] != "true" {
			return nil // already clean
		}
		if current.Spec.Harness == "" {
			// Unbound again (suspend/resume edge, or the bind was undone
			// out-of-band): the marker is load-bearing — keep it.
			return nil
		}
		delete(current.Annotations, v1.AnnotationHarnessUnbound)
		_, err = wsClient.Update(ctx, current)
		return err
	})
	if err != nil {
		s.logger.Warn("born-unbound marker cleanup failed (non-fatal: the marker is inert on a bound workspace)",
			"workspaceID", workspaceID, "error", err.Error())
	}
}

// upsertBindNotPersistedCondition sets
// HarnessBindingPending=True/WorkspaceReasonBindNotPersisted on the
// in-memory object. Returns false when it is already standing (skip the
// UpdateStatus — the message is static, so a repeat write is pure
// churn).
func upsertBindNotPersistedCondition(ws *v1.Workspace) bool {
	// The message LEADS with the canonical hint phrase the sidebar
	// renders (byte-consistent across both surfaces — the reviewer's
	// wording-alignment finding), then the cause + remediation.
	const degradedMessage = "blocked on cluster CRD — operator action required: harness bind attempts are failing to persist because the cluster's Workspace CRD predates the harness field (apply helm/crds/workspace.yaml or bump the Flux crds path); the bind did not land — the workspace remains unbound, so re-submit the harness choice after the CRD lands and it will bind"
	for i := range ws.Status.Conditions {
		c := &ws.Status.Conditions[i]
		if c.Type == v1.WorkspaceConditionHarnessBindingPending {
			if c.Status == "True" && c.Reason == v1.WorkspaceReasonBindNotPersisted {
				return false
			}
			c.Status = "True"
			c.Reason = v1.WorkspaceReasonBindNotPersisted
			c.Message = degradedMessage
			c.LastTransitionTime = metav1.Now()
			return true
		}
	}
	ws.Status.Conditions = append(ws.Status.Conditions, v1.WorkspaceCondition{
		Type:               v1.WorkspaceConditionHarnessBindingPending,
		Status:             "True",
		Reason:             v1.WorkspaceReasonBindNotPersisted,
		Message:            degradedMessage,
		LastTransitionTime: metav1.Now(),
	})
	return true
}

// rereadBindingVerdict converts a webhook denial into the API's
// binding verdict: re-read; bound-same → nil (idempotent), bound-
// different → 409 harness_immutable, still unbound → the denial was
// about something else (RBAC update-refusal, CRD schema rejection)
// — surface the ORIGINAL denial's class and text (Forbidden → 403,
// Invalid → 422) so a non-binding refusal never masquerades as
// harness immutability: an unbound workspace has nothing immutable,
// and a 409 with current="" would be a false statement about its
// state.
func (s *Service) rereadBindingVerdict(ctx context.Context, workspaceID, harness string, denial error) error {
	fresh, err := func() (*v1.Workspace, error) {
		wsClient, wErr := s.workspaceCRDClient()
		if wErr != nil {
			return nil, wErr
		}
		return wsClient.Get(ctx, workspaceID, metav1.GetOptions{})
	}()
	if err != nil {
		return apierrors.NewInternalError("workspace_get_failed", err)
	}
	current, bound := effectiveBoundHarness(fresh)
	if bound {
		if harness == current {
			return nil
		}
		return apierrors.NewHarnessImmutableError(workspaceID, current, harness)
	}
	// Still unbound: the denial was not a binding race. The webhook's
	// own denial text rides the error (the message names the rule).
	switch {
	case k8serrors.IsForbidden(denial):
		return apierrors.NewForbiddenError(
			fmt.Sprintf("harness bind denied for workspace %s", workspaceID), denial)
	case k8serrors.IsInvalid(denial):
		return apierrors.NewValidationError(
			fmt.Sprintf("harness bind rejected for workspace %s", workspaceID),
			map[string]interface{}{"workspaceId": workspaceID, "attempted": harness}, denial)
	default:
		return apierrors.NewInternalError("harness_bind_failed", denial)
	}
}

// resolveSessionHarness settles the harness for a session-create on
// this workspace and performs the first-session bind when needed
// (owner ruling 2026-11-16: "bind atomically with the session" — the
// bind lands BEFORE any pod wait or session creation, so a session
// never exists on an unbound workspace; a later session-create
// failure leaves the chosen binding in place, which is the desired
// convergence: the user's picker choice persists for the retry).
//
//	requested == ""          → the bound harness (legacy: opencode;
//	                           born-unbound omitted: bind opencode —
//	                           the non-interactive default)
//	requested == bound       → proceed (match)
//	requested != bound       → 409 harness_immutable (bound case) or
//	                           422 not-enabled (unbound case)
func (s *Service) resolveSessionHarness(ctx context.Context, crd *v1.Workspace, workspaceID, requested string) (string, error) {
	current, bound := effectiveBoundHarness(crd)
	if bound {
		if requested != "" && requested != current {
			return "", apierrors.NewHarnessImmutableError(workspaceID, current, requested)
		}
		return current, nil
	}
	// Born-unbound: the picker's submit (or the non-interactive
	// default when omitted).
	target := requested
	if target == "" {
		target = string(v1.HarnessOpencode)
	}
	if err := s.validateHarnessForBind(ctx, target); err != nil {
		return "", err
	}
	if err := s.bindUnboundWorkspace(ctx, workspaceID, target); err != nil {
		return "", err
	}
	s.logger.Info("workspace harness bound (first session)", "workspaceID", workspaceID, "harness", target)
	return target, nil
}

// SetAgentAdapter wires the platform Agent Adapter (the harness
// router) for per-harness session creation (EnsureSession's pi arm;
// the opencode arm keeps its raw pod path unchanged). Optional — nil
// leaves EnsureSession opencode-only (pre-wiring shape).
func (s *Service) SetAgentAdapter(a agent.Adapter) { s.agentAdapter = a }
