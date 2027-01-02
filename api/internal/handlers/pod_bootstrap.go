// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package handlers

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	authv1 "k8s.io/api/authentication/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	"github.com/lenaxia/llmsafespaces/api/internal/services/prompt"
	"github.com/lenaxia/llmsafespaces/pkg/interfaces"
	"github.com/lenaxia/llmsafespaces/pkg/secrets"
	"github.com/lenaxia/llmsafespaces/pkg/settings"
	"github.com/lenaxia/llmsafespaces/pkg/types"
)

// bootstrapAudience is the TokenReview audience. Must match the projected
// ServiceAccountToken volume's audience in the init container (US-35.4) and
// the agentd bootstrap subcommand (US-35.2).
const bootstrapAudience = "llmsafespace-api"

// errTokenNotAuthenticated is returned by TokenReviewer.Review when the K8s
// API server successfully processed the TokenReview but reported
// Status.Authenticated == false (invalid token, wrong audience, expired).
// This is a CLIENT error (401), distinct from a transport-level failure (500).
var errTokenNotAuthenticated = errors.New("token not authenticated")

// TokenReviewer validates a projected ServiceAccount token via K8s TokenReview.
// Returns the authenticated username (e.g.
// "system:serviceaccount:<ns>:workspace-<id>") on success.
type TokenReviewer interface {
	Review(ctx context.Context, token string) (string, error)
}

// bootstrapSettingsReader resolves instance settings (read-only subset).
// Local interface so this file does not need to import
// api/internal/interfaces (which would collide with the pkg/interfaces
// alias used for LoggerInterface). Mirrors the file's TokenReviewer /
// bootstrapInjector local-interface pattern.
type bootstrapSettingsReader interface {
	GetStrings(ctx context.Context, key string) ([]string, error)
}

// bootstrapInjector prepares the workspace secret batch for pod
// injection.
//
// This is the one-builder contract from pkg/secrets (US-70.2): the init
// container has no user session, and none is needed — user-owned
// env-secrets and SSH keys decrypt via the server-side DEK unwrap
// (GetDEKServerSide), so they are available at first opencode spawn
// (design 0045, design 0052 §4.1). On DEK-tier failure the build
// degrades loudly: server-KEK entries plus a machine-readable
// BuildDegrade reason, with every skipped user row audited.
//
// Production wiring passes *secrets.SecretService, which satisfies
// secrets.WorkspaceBatchBuilder via BuildWorkspaceBatch.
type bootstrapInjector interface {
	BuildWorkspaceBatch(ctx context.Context, userID, workspaceID string) (*secrets.Batch, *secrets.BuildDegrade, error)
}

// bootstrapManifestSource is the decrypt-free seam the conditional
// (304) decision runs on (US-70.2 Part 2). Optional by type assertion:
// an injector without it (mixed fleet inside the API process) keeps
// serving today's legacy shape to every client, and the v2 bootstrap
// client consumes both shapes.
type bootstrapManifestSource interface {
	ManifestFor(ctx context.Context, ownerUserID, workspaceID string) (manifestHash string, err error)
	CurrentRevision(ctx context.Context, workspaceID string) (seq int64, manifestHash string, ok bool, err error)
}

// bootstrapPolicySource is the global-default policy convergence seam
// (binding provenance, migration 000033). Optional by type assertion:
// an injector without it keeps the pre-policy bootstrap behavior.
type bootstrapPolicySource interface {
	SyncGlobalDefaultBindings(ctx context.Context, ownerUserID, workspaceID string) (added, removed []string, err error)
}

// bootstrapContractV2 is the negotiated delivery contract version: the
// client understands the revisioned envelope + conditional 304s.
const bootstrapContractV2 = 2

// relayFlagAware reports whether the relay-only token source is
// installed (the relayOnlyKeyDelivery deployment flag — production:
// *secrets.SecretService.RelayOnlyEnabled). Optional by type assertion,
// the bootstrapManifestSource pattern: an injector without it (every
// test double, a mixed-fleet in-process builder) keeps flag-off
// behavior — the CredentialsDelivered condition stays absent (W15).
type relayFlagAware interface {
	RelayOnlyEnabled() bool
}

// relayOutcomeSink writes the batch outcome onto the Workspace CRD
// (design 0061 §6/M4 — production: the workspace Service's
// ReportRelayBatchOutcome). Optional by setter: without a sink the
// bootstrap path is byte-identical to the pre-M4 handler.
type relayOutcomeSink interface {
	ReportRelayBatchOutcome(ctx context.Context, workspaceID, degradeReason string) error
}

// bootstrapWorkspaceLookup resolves workspace metadata for bootstrap.
type bootstrapWorkspaceLookup interface {
	GetWorkspace(ctx context.Context, workspaceID string) (*types.WorkspaceMetadata, error)
}

// bootstrapAgentRoleReader is the agent-role vocabulary seam (the
// stage-persona materialization source): satisfied structurally by
// *database.PgOrgStore. Optional — no reader means no agentRoles in
// the bootstrap response and the pod materializes no named agents
// (the SetSettingsReader pattern).
type bootstrapAgentRoleReader interface {
	ListAgentRoles(ctx context.Context, scope string, orgID string) ([]*types.AgentRole, error)
}

// k8sTokenReviewer implements TokenReviewer via the K8s API server's
// TokenReview endpoint.
type k8sTokenReviewer struct {
	clientset kubernetes.Interface
}

func (r *k8sTokenReviewer) Review(ctx context.Context, token string) (string, error) {
	tr, err := r.clientset.AuthenticationV1().TokenReviews().Create(ctx, &authv1.TokenReview{
		Spec: authv1.TokenReviewSpec{
			Token:     token,
			Audiences: []string{bootstrapAudience},
		},
	}, metav1.CreateOptions{})
	if err != nil {
		return "", fmt.Errorf("token review: %w", err)
	}
	if !tr.Status.Authenticated {
		return "", errTokenNotAuthenticated
	}
	return tr.Status.User.Username, nil
}

// bootstrapAPIResponse is the JSON envelope returned by POST /internal/v1/pod-bootstrap.
// Mirrors the bootstrapResponse in cmd/workspace-agentd/bootstrap.go.
type bootstrapAPIResponse struct {
	Secrets         json.RawMessage `json:"secrets"`
	WorkspaceConfig json.RawMessage `json:"workspaceConfig,omitempty"`
	AdminPrompt     string          `json:"adminPrompt,omitempty"`
	// AllowedExternalDirectories is the instance setting that the agentd
	// bootstrap subcommand materializes into /sandbox-runtime/allowed-dirs.json
	// and the AgentConfigWriter merges into the TOP-LEVEL
	// permission.external_directory (the LIVE key on pinned opencode)
	// as "allow" rules (stops agents prompting for /tmp/* on every session).
	AllowedExternalDirectories []string `json:"allowedExternalDirectories,omitempty"`
	// AgentRoles is the workspace's addressable agent-role vocabulary
	// (platform scope + the workspace's org — the same composition
	// ListForMe serves the board owner). The agentd bootstrap
	// subcommand stages it verbatim to /sandbox-runtime/agent-roles.json
	// and the AgentConfigWriter materializes each entry as a NAMED
	// opencode agent (agent.<roleID>) so a board stage-persona
	// dispatch (spec["agent"] = <roleId>) resolves to the role's own
	// system prompt — opencode silently falls back to the build agent
	// for an unknown agentID (NODE-EXECUTE-CONTRACT §A8), so the role
	// must exist in the pod's registry. Omitted when no reader is
	// wired (tests/local) or the vocabulary resolves empty.
	AgentRoles []types.MaterializedAgentRole `json:"agentRoles,omitempty"`
}

// PodBootstrapHandler handles POST /internal/v1/pod-bootstrap — the
// secretless credential injection endpoint (Epic 35 US-35.3).
//
// Auth is via K8s TokenReview (projected SA token, audience "llmsafespace-api").
// No JWT middleware — the init container has no user identity. The handler
// verifies the SA name matches workspace-<workspaceID> AND the SA namespace
// matches the expected workspace namespace to enforce pod-to-workspace
// isolation: a compromised workspace pod can only retrieve its own credentials.
type PodBootstrapHandler struct {
	tokenReviewer     TokenReviewer
	injector          bootstrapInjector
	lookup            bootstrapWorkspaceLookup
	promptSvc         *prompt.Service
	settings          bootstrapSettingsReader
	agentRoles        bootstrapAgentRoleReader
	expectedNamespace string
	logger            interfaces.LoggerInterface
	relaySink         relayOutcomeSink
}

// NewPodBootstrapHandler constructs the handler. In production, pass a
// *k8sTokenReviewer wrapping the API's K8s clientset. expectedNamespace is the
// K8s namespace where workspace ServiceAccounts live — validated against the
// SA namespace in the TokenReview username (S1 defense-in-depth).
func NewPodBootstrapHandler(reviewer TokenReviewer, injector bootstrapInjector, lookup bootstrapWorkspaceLookup, promptSvc *prompt.Service, expectedNamespace string) *PodBootstrapHandler {
	return &PodBootstrapHandler{
		tokenReviewer:     reviewer,
		injector:          injector,
		lookup:            lookup,
		promptSvc:         promptSvc,
		expectedNamespace: expectedNamespace,
	}
}

// NewPodBootstrapHandlerFromClientset is the production constructor that wraps
// a kubernetes.Interface into a k8sTokenReviewer.
func NewPodBootstrapHandlerFromClientset(clientset kubernetes.Interface, injector bootstrapInjector, lookup bootstrapWorkspaceLookup, promptSvc *prompt.Service, expectedNamespace string) *PodBootstrapHandler {
	return NewPodBootstrapHandler(&k8sTokenReviewer{clientset: clientset}, injector, lookup, promptSvc, expectedNamespace)
}

// SetPromptService wires the prompt resolution service after construction.
// Used when the prompt service is built later in the startup sequence.
func (h *PodBootstrapHandler) SetPromptService(svc *prompt.Service) {
	h.promptSvc = svc
}

// SetRelayOutcomeSink wires the CredentialsDelivered condition writer
// (design 0061 §6/M4) after construction — the SetPromptService
// pattern. Without it the bootstrap path never writes the condition.
func (h *PodBootstrapHandler) SetRelayOutcomeSink(sink relayOutcomeSink) {
	h.relaySink = sink
}

// HasRelayOutcomeSink reports whether the condition writer is wired —
// the wiring-guard seam (TestPodBootstrapHandler_RelaySinkWired
// mirrors app.go's construction, the LoggerWired/SettingsReaderWired
// precedent): deleting the app.go wiring must fail a test, not kill
// the feature silently on flag-on deployments.
func (h *PodBootstrapHandler) HasRelayOutcomeSink() bool { return h.relaySink != nil }

// SetSettingsReader wires the instance settings reader used to resolve the
// workspace.allowedExternalDirectories setting into the bootstrap response.
// Optional — when nil, no allow-rules are delivered and agents prompt for
// /tmp/* as before (the agentd writer's loadAllowedDirs finds no file).
// Accepts api/internal/interfaces.SettingsReader (which satisfies the local
// bootstrapSettingsReader interface) or any other GetStrings-capable reader.
func (h *PodBootstrapHandler) SetSettingsReader(sr bootstrapSettingsReader) {
	h.settings = sr
}

// SetAgentRoleReader wires the agent-role vocabulary source used to
// deliver the workspace's addressable roles in the bootstrap response
// (the stage-persona materialization half of the A8 seam). Optional —
// when nil, no agentRoles are delivered and the pod materializes no
// named agents. The SetSettingsReader pattern: production wiring is
// enforced by the app-level wiring test, not a hard constructor arg.
func (h *PodBootstrapHandler) SetAgentRoleReader(ar bootstrapAgentRoleReader) {
	h.agentRoles = ar
}

// HasAgentRoleReader reports whether an agent-role reader has been
// wired. Used by the app-level wiring test to enforce that production
// constructs the handler with SetAgentRoleReader called — without it,
// stage-persona dispatches would silently run the build agent (the A8
// fallback) on every pod.
func (h *PodBootstrapHandler) HasAgentRoleReader() bool {
	return h.agentRoles != nil
}

// SetLogger installs a structured logger so the handler can emit
// diagnostic events for 5xx responses. Without this, the handler returns
// a generic "secret preparation failed" body and the underlying error
// (e.g. "DEK not available", "decrypt failed", "DB timeout") is silently
// dropped — exactly the observability gap that turned the 2026-06-24
// outage into a 30-minute diagnosis exercise instead of a 1-minute one.
//
// The logger is optional: when nil, the handler falls back to a silent
// no-op so unit tests that don't care about log emission can omit it.
// Production wiring (api/internal/app/app.go) MUST install one — see
// TestPodBootstrapHandler_LoggerWired in api/internal/app/ for the
// regression guard that enforces this.
func (h *PodBootstrapHandler) SetLogger(l interfaces.LoggerInterface) {
	h.logger = l
}

// HasLogger reports whether a logger has been wired. Used by the
// app-level wiring test to enforce that production constructs the
// handler with SetLogger called — without this, the underlying error
// in 5xx responses is silently dropped (the very gap PR #407 closed).
func (h *PodBootstrapHandler) HasLogger() bool {
	return h.logger != nil
}

// HasSettingsReader reports whether a settings reader has been wired. Used
// by the app-level wiring test to enforce that production constructs the
// handler with SetSettingsReader called — without it, the allowed-
// external-directories setting is never delivered to agentd and agents
// prompt for /tmp/* on every session (the very gap this feature closes).
func (h *PodBootstrapHandler) HasSettingsReader() bool {
	return h.settings != nil
}

// Bootstrap handles POST /internal/v1/pod-bootstrap.
func (h *PodBootstrapHandler) Bootstrap(c *gin.Context) {
	token := extractBearerToken(c.GetHeader("Authorization"))
	if token == "" {
		c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"error": "missing authorization"})
		return
	}

	username, err := h.tokenReviewer.Review(c.Request.Context(), token)
	if err != nil {
		// C1: distinguish "token rejected by apiserver" (401, client error)
		// from "TokenReview API call failed" (500, server fault).
		if errors.Is(err, errTokenNotAuthenticated) {
			c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"error": "token not authenticated"})
			return
		}
		c.AbortWithStatusJSON(http.StatusInternalServerError, gin.H{"error": "token review failed"})
		return
	}
	// Defense-in-depth expiry check (F4b, #1244): the cluster's TokenReview
	// does not enforce the mint's exp — empirically authenticated:true for a
	// TokenRequest token 40 minutes past expiry on kind v1.35. The signature
	// and audience WERE validated by the reviewer, so reading the exp claim
	// here (unverified parse of the already-authenticated token) is sound:
	// reject anything past its own exp plus a small clock-skew leeway.
	if exp, ok := unverifiedJWTExp(token); ok && time.Now().After(exp.Add(jwtExpiryLeeway)) {
		c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"error": "token expired"})
		return
	}

	var req struct {
		WorkspaceID        string `json:"workspaceID"`
		ContractVersion    int    `json:"contractVersion"`
		ClientManifestHash string `json:"clientManifestHash"`
	}
	if err := c.ShouldBindJSON(&req); err != nil || req.WorkspaceID == "" {
		c.AbortWithStatusJSON(http.StatusBadRequest, gin.H{"error": "workspaceID required"})
		return
	}

	// S1: validate both the workspaceID (from SA name) AND the namespace.
	// A token from a different namespace's workspace-<id> SA must be rejected.
	saNamespace, saWorkspaceID, ok := parseSAPrincipal(username)
	if !ok || saWorkspaceID != req.WorkspaceID || saNamespace != h.expectedNamespace {
		c.AbortWithStatusJSON(http.StatusForbidden, gin.H{"error": "workspace identity mismatch"})
		return
	}

	ws, err := h.lookup.GetWorkspace(c.Request.Context(), req.WorkspaceID)
	if err != nil {
		c.AbortWithStatusJSON(http.StatusInternalServerError, gin.H{"error": "workspace lookup failed"})
		return
	}
	if ws == nil {
		c.AbortWithStatusJSON(http.StatusNotFound, gin.H{"error": "workspace not found"})
		return
	}

	// Global-default policy convergence (bind_source rows): suspended
	// workspaces are not in the reconcile loop's Active enumeration,
	// so their bindings converge HERE at boot — before the manifest
	// tier derives the live hash, so a policy flip that landed while
	// the workspace was down 304-compares against the converged rows,
	// not the stale ones. Best-effort by design: a failure is logged
	// and the bootstrap proceeds (the reconcile loop re-converges once
	// the workspace is Active). The empty-owner guard mirrors the
	// loop's: a broken owner field must not turn the sync into a
	// destructive strip (ws.UserID comes from the DB row, so this is
	// symmetry rather than a reachable path).
	if ps, ok := h.injector.(bootstrapPolicySource); ok && ws.UserID != "" {
		if _, _, serr := ps.SyncGlobalDefaultBindings(c.Request.Context(), ws.UserID, req.WorkspaceID); serr != nil {
			if h.logger != nil {
				h.logger.Error("pod-bootstrap: global-default policy sync failed (continuing)", serr,
					"workspaceID", req.WorkspaceID)
			}
		}
	}

	// US-70.2 conditional pull: a contract-v2 client presenting its last
	// manifest hash gets a decrypt-free compare first. The manifest tier
	// is rows + hashing (SecretService.ManifestFor never touches a
	// ciphertext, the DEK key store, or the root providers), so an
	// unchanged workspace short-circuits to 304 with zero decrypts and
	// no batch build. Non-v2 clients (and injectors without the seam)
	// skip this entirely — their response is byte-shape-identical to the
	// pre-negotiation handler (W15).
	if req.ContractVersion == bootstrapContractV2 {
		if ms, ok := h.injector.(bootstrapManifestSource); ok {
			manifestHash, err := ms.ManifestFor(c.Request.Context(), ws.UserID, req.WorkspaceID)
			if err != nil {
				if h.logger != nil {
					h.logger.Error("pod-bootstrap: manifest resolution failed", err,
						"workspaceID", req.WorkspaceID, "userID", ws.UserID)
				}
				c.AbortWithStatusJSON(http.StatusInternalServerError, gin.H{"error": "secret preparation failed"})
				return
			}
			if req.ClientManifestHash != "" && req.ClientManifestHash == manifestHash {
				seq, storedHash, ok, err := ms.CurrentRevision(c.Request.Context(), req.WorkspaceID)
				if err != nil {
					if h.logger != nil {
						h.logger.Error("pod-bootstrap: revision read failed", err,
							"workspaceID", req.WorkspaceID)
					}
					c.AbortWithStatusJSON(http.StatusInternalServerError, gin.H{"error": "secret preparation failed"})
					return
				}
				if ok && storedHash == manifestHash {
					c.Header("ETag", fmt.Sprintf(`"%d:%s"`, seq, manifestHash))
					c.Status(http.StatusNotModified)
					return
				}
				// Hash matches the rows but the revision row disagrees or is
				// absent: fall through to the build — the DB row is the only
				// seq writer, and the 200 path mints through it.
			}
		}
	}

	batch, degrade, err := h.injector.BuildWorkspaceBatch(c.Request.Context(), ws.UserID, req.WorkspaceID)
	if err != nil {
		// Surface the underlying error to operators. The user-facing body
		// stays generic ("secret preparation failed") to avoid leaking
		// internal-state detail across the trust boundary, but operators
		// need the actual error to diagnose live boot failures (the
		// 2026-06-24 outage took 30+ minutes to localize because this
		// log line was missing).
		if h.logger != nil {
			h.logger.Error("pod-bootstrap: secret preparation failed", err,
				"workspaceID", req.WorkspaceID,
				"userID", ws.UserID)
		}
		c.AbortWithStatusJSON(http.StatusInternalServerError, gin.H{"error": "secret preparation failed"})
		return
	}
	// A degraded build still boots the pod (server-KEK subset); the
	// builder already audited the DEK failure and every skipped row
	// (pod_bootstrap_dek_failed / *_skipped_no_session). Log the reason
	// here so the boot path carries the same signal as the push path.
	if degrade != nil && h.logger != nil {
		h.logger.Warn("pod-bootstrap: secret batch degraded",
			"workspaceID", req.WorkspaceID, "reason", degrade.Reason)
	}
	// Design 0061 §6 (M4): surface the RELAY batch outcome on the
	// Workspace CRD as the CredentialsDelivered condition (the API is
	// its only writer; the controller owns CredentialsStaged) —
	// False/<reason> on a relay degrade, True on a clean batch. The
	// condition mirrors the relay tier ONLY (secrets.IsRelayDegrade —
	// the builder owns the vocabulary): a DEK-tier degrade under flag-on
	// (dek_unwrap_failed/owner_no_keys) says nothing about relay
	// staging — admin/org providers were still relay-delivered — so it
	// writes NEITHER arm (its signal rides the existing degrade log +
	// audit rows). Flag-gated by the injector (relay-only off ⇒ the
	// condition stays absent, the W15 contract) and sink-gated by
	// construction (tests/local without the writer stay
	// byte-identical). Best-effort by design — this is user-facing
	// visibility on an object the controller owns, never a gate on the
	// boot: a write failure logs and the batch still delivers. The
	// reason is passed through verbatim (relay_staging_not_ready; M2's
	// relay_fallback_delivery joins IsRelayDegrade's set in the same
	// seam).
	if h.relaySink != nil {
		if flagAware, ok := h.injector.(relayFlagAware); ok && flagAware.RelayOnlyEnabled() && (degrade == nil || secrets.IsRelayDegrade(degrade)) {
			reason := ""
			if degrade != nil {
				reason = degrade.Reason
			}
			if err := h.relaySink.ReportRelayBatchOutcome(c.Request.Context(), req.WorkspaceID, reason); err != nil && h.logger != nil {
				h.logger.Warn("pod-bootstrap: CredentialsDelivered condition write failed",
					"workspaceID", req.WorkspaceID, "error", err)
			}
		}
	}
	var secretsJSON json.RawMessage
	if req.ContractVersion == bootstrapContractV2 {
		// v2: the self-describing envelope (entries in construction order
		// + the two-tier revision). The pod persists it verbatim; the
		// revision rides inside.
		envelope, mErr := json.Marshal(batch)
		if mErr != nil {
			c.AbortWithStatusJSON(http.StatusInternalServerError, gin.H{"error": "secret preparation failed"})
			return
		}
		secretsJSON = envelope
	} else {
		secretsJSON = secrets.LegacyBatchJSON(*batch)
	}

	resp := bootstrapAPIResponse{Secrets: secretsJSON}
	if ws.DefaultModel != "" {
		cfgJSON, err := json.Marshal(types.WorkspaceConfig{DefaultModel: ws.DefaultModel})
		if err != nil {
			c.AbortWithStatusJSON(http.StatusInternalServerError, gin.H{"error": "workspace config marshal failed"})
			return
		}
		resp.WorkspaceConfig = cfgJSON
	}

	// Resolve effective admin prompt (platform → org → user). Failures are
	// non-fatal — the pod boots without admin instructions. When the merged
	// prompt is empty (no platform/org/user prompt configured), the response
	// omits AdminPrompt and bootstrap skips the write entirely; agentd's
	// loadAdminPrompt finds no file at agentd.AdminPromptPath and treats
	// it as "no prompt configured" (#483: the file is on /sandbox-runtime
	// tmpfs, not /tmp, so the write actually succeeds when AdminPrompt is
	// non-empty).
	if h.promptSvc != nil {
		effective, err := h.promptSvc.ResolveEffective(c.Request.Context(), req.WorkspaceID)
		if err == nil && effective != nil && effective.Resolved != "" {
			resp.AdminPrompt = effective.Resolved
		}
	}

	// Resolve allowed-external-directories (instance setting). Failures are
	// non-fatal — the pod boots without pre-approved allow-rules and agents
	// prompt for /tmp/* as before. Delivered so the agentd bootstrap
	// subcommand can materialize /sandbox-runtime/allowed-dirs.json and the
	// AgentConfigWriter can inject rules into the LIVE top-level
	// permission.external_directory key.
	if h.settings != nil {
		if dirs, err := h.settings.GetStrings(c.Request.Context(), settings.KeyWorkspaceAllowedExternalDirs.Name()); err == nil {
			resp.AllowedExternalDirectories = dirs
		}
	}

	// Resolve the workspace's addressable agent-role vocabulary (the
	// stage-persona materialization half of the A8 seam — without it a
	// persona'd dispatch silently runs the build agent). Failures are
	// non-fatal: the pod boots with no named agents and agentd's A8
	// pre-validation degrades persona'd dispatches loudly. Composition
	// mirrors ListForMe/the board role directory: platform scope
	// always, the workspace's org scope when it belongs to one; the
	// flat config is served as stored (the same posture as the
	// selectable-vocabulary read — no extends resolution).
	if h.agentRoles != nil {
		roles, rErr := h.agentRoles.ListAgentRoles(c.Request.Context(), "platform", "")
		if rErr != nil {
			h.warnBootstrapDegradation("pod-bootstrap: platform agent-role list failed", req.WorkspaceID, rErr)
		} else {
			if ws.OrgID != nil && *ws.OrgID != "" {
				orgRoles, oErr := h.agentRoles.ListAgentRoles(c.Request.Context(), "org", *ws.OrgID)
				if oErr != nil {
					h.warnBootstrapDegradation("pod-bootstrap: org agent-role list failed", req.WorkspaceID, oErr)
				} else {
					roles = append(roles, orgRoles...)
				}
			}
			resp.AgentRoles = materializedAgentRoles(roles)
		}
	}

	c.JSON(http.StatusOK, resp)
}

// warnBootstrapDegradation emits a bootstrap-resolution warning through
// the optional logger (silent no-op when unwired — tests/local).
func (h *PodBootstrapHandler) warnBootstrapDegradation(msg, workspaceID string, err error) {
	if h.logger != nil {
		h.logger.Warn(msg, "workspaceID", workspaceID, "error", err)
	}
}

// materializedAgentRoles projects store rows onto the pod-delivery
// shape (ID is the opencode agent name; the config's pointer fields
// deref safely — a nil field is simply omitted from the wire). Nil
// rows and blank IDs are skipped (the ID is the dispatch key).
func materializedAgentRoles(roles []*types.AgentRole) []types.MaterializedAgentRole {
	out := make([]types.MaterializedAgentRole, 0, len(roles))
	for _, r := range roles {
		if r == nil || strings.TrimSpace(r.ID) == "" {
			continue
		}
		entry := types.MaterializedAgentRole{
			ID:    r.ID,
			Slug:  r.Slug,
			Name:  r.Name,
			Tools: r.Config.Tools,
		}
		if r.Config.System != nil {
			entry.System = *r.Config.System
		}
		if r.Config.Description != nil {
			entry.Description = *r.Config.Description
		}
		if r.Config.Model != nil {
			entry.Model = *r.Config.Model
		}
		if r.Config.Mode != nil {
			entry.Mode = *r.Config.Mode
		}
		out = append(out, entry)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func extractBearerToken(header string) string {
	if !strings.HasPrefix(header, "Bearer ") {
		return ""
	}
	return strings.TrimPrefix(header, "Bearer ")
}

// parseSAPrincipal extracts the namespace and workspace ID from a K8s
// TokenReview username of the form
// "system:serviceaccount:<namespace>:workspace-<workspaceID>".
//
// Returns (namespace, workspaceID, ok). The SA name uses "workspace-" as a
// prefix (not a delimiter) so UUID hyphens in the workspaceID are preserved.
// Returns ok=false if the username does not match the workspace SA pattern.
func parseSAPrincipal(username string) (namespace, workspaceID string, ok bool) {
	const saPrefix = "system:serviceaccount:"
	if !strings.HasPrefix(username, saPrefix) {
		return "", "", false
	}
	rest := strings.TrimPrefix(username, saPrefix)
	parts := strings.SplitN(rest, ":", 2)
	if len(parts) != 2 {
		return "", "", false
	}
	namespace = parts[0]
	saName := parts[1]
	const wsPrefix = "workspace-"
	if !strings.HasPrefix(saName, wsPrefix) {
		return "", "", false
	}
	return namespace, strings.TrimPrefix(saName, wsPrefix), true
}

// jwtExpiryLeeway tolerates clock skew between the API pod and the
// apiserver when comparing the token's own exp claim.
const jwtExpiryLeeway = 60 * time.Second

// unverifiedJWTExp extracts the exp claim from a JWT's payload segment
// WITHOUT verifying the signature — safe ONLY for tokens whose signature
// was already validated (here: by TokenReview). Returns ok=false for
// malformed segments or an absent/non-numeric exp; callers treat that as
// "no self-declared expiry" and defer to the reviewer's verdict.
func unverifiedJWTExp(token string) (time.Time, bool) {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return time.Time{}, false
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return time.Time{}, false
	}
	var claims struct {
		Exp float64 `json:"exp"`
	}
	if err := json.Unmarshal(payload, &claims); err != nil || claims.Exp <= 0 {
		return time.Time{}, false
	}
	return time.Unix(int64(claims.Exp), 0), true
}
