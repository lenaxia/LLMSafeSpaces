// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package workspace

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	k8serrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/util/retry"

	apierrors "github.com/lenaxia/llmsafespaces/api/internal/errors"
	"github.com/lenaxia/llmsafespaces/api/internal/imagefactory"
	apiinterfaces "github.com/lenaxia/llmsafespaces/api/internal/interfaces"
	"github.com/lenaxia/llmsafespaces/api/internal/services/sessionindex"
	agent "github.com/lenaxia/llmsafespaces/pkg/agent"
	v1 "github.com/lenaxia/llmsafespaces/pkg/apis/llmsafespaces/v1"
	pkginterfaces "github.com/lenaxia/llmsafespaces/pkg/interfaces"
	"github.com/lenaxia/llmsafespaces/pkg/settings"
	"github.com/lenaxia/llmsafespaces/pkg/types"
	"github.com/lenaxia/llmsafespaces/pkg/workspaceresources"

	"github.com/google/uuid"
)

// RegisterAgentRuntime is called from app.go to register the opencode
// agent runtime. The actual opencode.Register() call happens in app.go
// (the allowed construction layer).
func RegisterAgentRuntime() {
	// No-op here; app.go calls agentoc.Register() directly.
}

// storageSizeRegex validates workspace storage size format. Matches the
// webhook's storageSizePattern (controller/internal/webhooks/workspace_webhook.go)
// and settings.StorageQuantityPattern — all three must agree on the accept-set.
var storageSizeRegex = regexp.MustCompile(`^([1-9][0-9]*)(Gi|Mi)$`)

// maxWorkspaceStorageGi is the API-layer cap on workspace storage, matching
// the controller webhook's default (--max-workspace-storage-gi=1024). Keeps
// the API self-contained when the webhook is disabled.
const maxWorkspaceStorageGi = 1024

// storageSizeInGi parses a storage size string (e.g. "15Gi", "512Mi") and
// returns the value in GiB, rounding Mi up. Returns (0, false) on malformed
// input. Mirrors the webhook's storageSizeGi.
func storageSizeInGi(s string) (int64, bool) {
	m := storageSizeRegex.FindStringSubmatch(s)
	if m == nil {
		return 0, false
	}
	n, err := strconv.ParseInt(m[1], 10, 64)
	if err != nil || n < 1 {
		return 0, false
	}
	if m[2] == "Mi" {
		gi := (n + 1023) / 1024
		if gi < 1 {
			gi = 1
		}
		return gi, true
	}
	return n, true
}

// WorkspaceConfig is non-sensitive workspace metadata persisted for pod boot.
// Re-exported from pkg/types to avoid requiring callers to import both.
type WorkspaceConfig = types.WorkspaceConfig

// Service implements apiinterfaces.WorkspaceService.
type Service struct {
	logger    pkginterfaces.LoggerInterface
	k8sClient pkginterfaces.KubernetesClient
	// limitRanges feeds the create/refresh LimitRange pre-check (nil =
	// disabled; wired by the app over the API's clientset).
	limitRanges LimitRangeLister
	// harnessBuildability reads the controller's published harness
	// verdicts (nil = disabled: every known harness counts as buildable).
	harnessBuildability HarnessBuildabilityReader
	dbService           apiinterfaces.DatabaseService
	cacheService        apiinterfaces.CacheService
	metricsService      apiinterfaces.MetricsService
	sessionIndex        apiinterfaces.SessionIndexService
	// sessionRefs backs EnsureSession's short-id registration (design
	// 0066 §4.2): the registration seam is the API's one mint owner.
	sessionRefs       sessionindex.RefResolver
	credProvisioner   CredentialProvisioner
	secretProvisioner SecretAutoProvisioner
	instanceSettings  *settings.InstanceService
	boardPending      BoardPendingReader
	orgStore          OrgMembershipChecker
	policyChecker     PolicyChecker
	imageFactoryStore LaunchableConfigResolver
	userSettings      UserDefaultReader
	devPreviewPusher  DevPreviewStatePusher
	// agentAdapter is the platform Agent Adapter (the harness router,
	// wired via SetAgentAdapter) — EnsureSession's session-create seam:
	// the router dispatches to the bound harness's adapter (pi: the
	// pod bridge; opencode: the generation-correct create with the
	// #1312 MCP-startup wait). Nil = unwired (the raw pod path is
	// gone; EnsureSession fails closed without the seam).
	agentAdapter agent.Adapter
	config       *Config
	// harnessCapability is the create-time CRD capability probe cache
	// (#2092 ruling 4): on a skewed cluster (Workspace CRD without
	// spec.harness) a create WITHOUT an explicit harness fails loud
	// instead of birthing a workspace that can never bind. Nil-safe
	// (nil = probe unavailable = fail-open; the bind-verify remains
	// the runtime authority).
	harnessCapability *capabilityCache
	// auditLogger records per-workspace resource resizes (SetAuditLogger;
	// nil = structured log line only).
	auditLogger AuditLogger
}

// DevPreviewStatePusher delivers the absolute dev-preview state to a
// running workspace pod (agentpush.Service implements it). Optional —
// nil keeps the toggle CRD-only (#1617).
type DevPreviewStatePusher interface {
	PushDevPreviewState(ctx context.Context, userID, workspaceID string, enabled bool) error
}

type OrgMembershipChecker interface {
	IsOrgMember(ctx context.Context, orgID, userID string) (bool, error)
	IsOrgAdmin(ctx context.Context, orgID, userID string) (bool, error)
	// GetUserOrgID returns the user's single org ID (or "" if not in any org).
	// Used by CreateWorkspace for D4 auto-attribution.
	GetUserOrgID(ctx context.Context, userID string) (string, error)
}

// PolicyChecker reads the effective org policy for enforcement. The policy
// service implements this; nil means no policy enforcement (dev/test).
type PolicyChecker interface {
	GetEffectivePolicy(ctx context.Context, orgID string) (*types.OrgPolicyValues, error)
}

// ErrConfigNotLaunchable is returned by LaunchableConfigResolver when the
// config doesn't exist, isn't Ready, or has no successful build. It lets
// the workspace service check for "try next scope" without coupling to the
// database package's ErrNotFound sentinel.
var ErrConfigNotLaunchable = errors.New("config not launchable")

// UserDefaultReader reads a user's default workspace image setting
// (preferredRuntime — an image-factory config hash, or empty). Nil
// disables the user-default tier of the hierarchy.
type UserDefaultReader interface {
	GetString(ctx context.Context, userID, key string) (string, error)
}

// LaunchableConfigResolver looks up an image-factory config by hash and
// returns its image ref if the config is Ready and owned by the caller.
// The workspace service uses this to resolve a user-selected config into
// a concrete image at launch time (design/0046 #15). Nil disables
// image-factory launch integration (the legacy `runtime` path is used).
//
// Implementations return ErrConfigNotLaunchable (wrapped or direct) when
// the config isn't found/ready/owned — NOT database.ErrNotFound — so the
// consumer (this package) doesn't import the database package.
type LaunchableConfigResolver interface {
	// scope/ownerID/orgID filter which config row the hash resolves to:
	//   member  → ownerID must equal the calling user
	//   org     → orgID must equal the caller's org
	//   platform→ no owner filter (any caller may launch platform configs)
	GetLaunchableConfigByHash(ctx context.Context, hash string, scope imagefactory.ConfigScope, ownerID, orgID *string) (imagefactory.Config, string, error)
}

func (s *Service) SetOrgStore(store OrgMembershipChecker) {
	s.orgStore = store
}

// SetImageFactoryStore installs the image-factory config resolver for
// workspace launch integration (design/0046). Optional — nil keeps the
// legacy runtime-only path.
func (s *Service) SetImageFactoryStore(store LaunchableConfigResolver) {
	s.imageFactoryStore = store
}

// SetUserSettings installs the user-default reader for the default-image
// hierarchy (user → org → platform). Optional — nil skips the user tier.
func (s *Service) SetUserSettings(r UserDefaultReader) {
	s.userSettings = r
}

// SetDevPreviewPusher installs the live dev-preview state pusher (#1617).
// Optional — nil keeps the toggle CRD-only (tests, unwired deployments).
func (s *Service) SetDevPreviewPusher(p DevPreviewStatePusher) {
	s.devPreviewPusher = p
}

// SetPolicyChecker installs the org policy checker for workspace quota enforcement.
func (s *Service) SetPolicyChecker(checker PolicyChecker) {
	s.policyChecker = checker
}

// CredentialProvisioner seeds workspace_credential_bindings from credential_auto_apply.
type CredentialProvisioner interface {
	SeedWorkspaceCredentials(ctx context.Context, workspaceID, userID string, orgID *string) error
	// SeedWorkspaceMCPServers seeds mcp_server_bindings from auto-apply rules.
	// Epic 53. Best-effort: a failure does not block workspace creation.
	SeedWorkspaceMCPServers(ctx context.Context, workspaceID, userID string, orgID *string) error
}

// SecretAutoProvisioner seeds user_secret_bindings from user_secrets where
// global_default=true. Called on workspace creation as a best-effort operation.
type SecretAutoProvisioner interface {
	SeedGlobalDefaultSecrets(ctx context.Context, workspaceID, userID string) error
}

// SetCredentialProvisioner installs the credential auto-apply seeder.
func (s *Service) SetCredentialProvisioner(cp CredentialProvisioner) {
	s.credProvisioner = cp
}

// SetSecretAutoProvisioner installs the global-default secret seeder.
func (s *Service) SetSecretAutoProvisioner(sp SecretAutoProvisioner) {
	s.secretProvisioner = sp
}

// LimitRangeLister reads the namespace's LimitRanges (the create/refresh
// pre-check's input).
type LimitRangeLister func(ctx context.Context, namespace string) ([]corev1.LimitRange, error)

// SetLimitRangeLister wires the LimitRange pre-check (nil = disabled).
func (s *Service) SetLimitRangeLister(l LimitRangeLister) { s.limitRanges = l }

// ClientsetLimitRangeLister is the production lister over a clientset.
func ClientsetLimitRangeLister(cs kubernetes.Interface) LimitRangeLister {
	return func(ctx context.Context, namespace string) ([]corev1.LimitRange, error) {
		list, err := cs.CoreV1().LimitRanges(namespace).List(ctx, metav1.ListOptions{})
		if err != nil {
			return nil, err
		}
		return list.Items, nil
	}
}

func (s *Service) workspaceCRDClient() (pkginterfaces.WorkspaceInterface, error) {
	v1Client, err := s.k8sClient.LlmsafespacesV1()
	if err != nil {
		return nil, fmt.Errorf("initialize LLMSafespacesV1 client: %w", err)
	}
	return v1Client.Workspaces(s.config.Namespace), nil
}

// markDeleted soft-deletes a workspace metadata row in the background.
// It accepts a context for symmetry with the caller and to silence
// contextcheck, but deliberately does NOT propagate it: the caller is
// typically a request goroutine whose context gets canceled as soon
// as the HTTP response is flushed, which would race with the marker
// write. context.Background inside the goroutine is correct and
// intentional. The ctx parameter is currently unused; it exists so
// future tracing/observability can be plumbed without changing every
// call site.
func (s *Service) markDeleted(_ context.Context, workspaceID string) {
	db := s.dbService
	if db == nil {
		return
	}
	//nolint:gosec,contextcheck // G118: intentional fresh context for fire-and-forget cleanup; see godoc above
	go func() {
		defer func() { _ = recover() }()
		db.MarkWorkspaceDeleted(context.Background(), workspaceID)
	}()
}

// Config holds workspace service configuration.
type Config struct {
	Namespace string
	// MaxCPUMillicores / MaxMemoryMi are the cluster caps on a
	// workspace's guaranteed AND maximum CPU/memory — the same values the
	// controller's validating webhook enforces (Helm
	// webhooks.maxWorkspace{CPUMillicores,MemoryMi} → API config
	// workspace.max{CPUMillicores,MemoryMi}). The API checks them first
	// so create/resize fail with a clear 422. 0 = uncapped.
	MaxCPUMillicores int64
	MaxMemoryMi      int64
	// OpencodePort is gone: the opencode port is the seam's fact
	// (agentd.AgentPort, pkg/agent/opencode) — the service dials no
	// pod (the raw-create seam story, #2255 lane).
}

var _ apiinterfaces.WorkspaceService = (*Service)(nil)

// New creates a validated workspace service. config may be nil to use defaults.
func New(
	logger pkginterfaces.LoggerInterface,
	k8sClient pkginterfaces.KubernetesClient,
	dbService apiinterfaces.DatabaseService,
	cacheService apiinterfaces.CacheService,
	metricsService apiinterfaces.MetricsService,
	config *Config,
) (*Service, error) {
	if logger == nil {
		return nil, fmt.Errorf("logger cannot be nil")
	}
	if k8sClient == nil {
		return nil, fmt.Errorf("kubernetes client cannot be nil")
	}
	if dbService == nil {
		return nil, fmt.Errorf("database service cannot be nil")
	}
	if config == nil {
		config = &Config{Namespace: "default"}
	}
	return &Service{
		logger:         logger,
		k8sClient:      k8sClient,
		dbService:      dbService,
		cacheService:   cacheService,
		metricsService: metricsService,
		config:         config,
		// harnessCapability (#2092 ruling 4) stays nil here — the
		// create-time CRD capability probe is an OPTIONAL seam in the
		// SetAgentAdapter house pattern: nil = inert (unwired tests
		// never probe, never gate); the production wiring arms it via
		// ArmCRDCapabilityProbe (services.go).
	}, nil
}

// SetSessionIndex injects the session index service. Optional — nil disables session tracking.
func (s *Service) SetSessionIndex(si apiinterfaces.SessionIndexService) {
	s.sessionIndex = si
}

// SetSessionRefs injects design 0066's short-id registration surface
// (the database service). Optional — nil leaves EnsureSession without
// a short id in its response (the harness id alone, today's shape).
func (s *Service) SetSessionRefs(r sessionindex.RefResolver) {
	s.sessionRefs = r
}

func (s *Service) Start() error {
	s.logger.Info("Starting workspace service")
	return nil
}

func (s *Service) Stop() error {
	s.logger.Info("Stopping workspace service")
	return nil
}

// CreateWorkspace validates the request, creates a Workspace CRD, and persists
// metadata to the database. On database failure the CRD is deleted.
func (s *Service) CreateWorkspace(ctx context.Context, userID string, req types.CreateWorkspaceRequest) (*types.Workspace, error) {
	start := time.Now()
	defer func() {
		if s.metricsService != nil {
			s.metricsService.RecordRequest("CreateWorkspace", "", 0, time.Since(start), 0)
		}
	}()

	if req.Name == "" {
		return nil, apierrors.NewValidationError(
			"workspace name is required",
			map[string]interface{}{"field": "name"},
			fmt.Errorf("name is empty"),
		)
	}
	if req.StorageSize == "" && s.instanceSettings != nil {
		if size, err := s.instanceSettings.DefaultStorageSize(ctx); err == nil && size != "" {
			req.StorageSize = size
		}
	}
	if req.StorageSize == "" {
		return nil, apierrors.NewValidationError(
			"storage size is required",
			map[string]interface{}{"field": "storageSize"},
			fmt.Errorf("storageSize is empty"),
		)
	}
	// D-canary: validate format + magnitude at the API layer so the API is
	// self-contained (does not depend solely on the controller validating
	// webhook, which may be disabled in some environments). Matches the
	// webhook's storageSizePattern and MaxStorageGi (default 1024Gi).
	if !storageSizeRegex.MatchString(req.StorageSize) {
		return nil, apierrors.NewValidationError(
			fmt.Sprintf("storage size %q must match format <positive-int>(Gi|Mi)", req.StorageSize),
			map[string]interface{}{"field": "storageSize"},
			fmt.Errorf("storageSize format invalid"),
		)
	}
	if gi, ok := storageSizeInGi(req.StorageSize); ok && gi > maxWorkspaceStorageGi {
		return nil, apierrors.NewValidationError(
			fmt.Sprintf("storage size %s (%d Gi) exceeds maximum %d Gi", req.StorageSize, gi, maxWorkspaceStorageGi),
			map[string]interface{}{"field": "storageSize"},
			fmt.Errorf("storageSize too large"),
		)
	}

	if err := s.enforceStorageClassPin(req.StorageClass); err != nil {
		return nil, err
	}

	// Bind-once harness (owner ruling 2026-11-16): an explicit create
	// param binds immediately — validated against the instance's
	// enabled set HERE (the same seam as the other two bind entrances:
	// PUT /harness and first-session), so a disabled or unknown value
	// is a 422 before any CRD write, never a later 500. Omitted =
	// UNBOUND — bound at first session (the frontend picker path) or
	// via the bind endpoint. The default CHANGE (implicit opencode →
	// unbound) is documented on the DTO.
	if req.Harness != "" {
		if err := s.validateHarnessForBind(ctx, req.Harness); err != nil {
			return nil, err
		}
	} else {
		// #2092 ruling 4 — create-time capability probe: on a cluster
		// whose Workspace CRD predates spec.harness, an omitted harness
		// births a workspace that can NEVER bind (every bind write is
		// pruned; it parks in Creating forever). FAIL LOUD HERE (the
		// #2051 lesson: refuse over silent degradation) while the
		// explicit-harness path above stays open (bound-at-create never
		// writes spec.harness post-create... it writes it AT create,
		// which the pruning CRD also drops — but then the workspace is
		// LEGACY-shaped: marker-less, effective opencode, and the
		// controller's backfill degrade keeps it running once the CRD
		// lands; the .15 ruling's compat path). Inconclusive probe =
		// never gate (#1685 posture); the bind-verify remains the
		// runtime authority.
		if cap := s.harnessCapability.get(ctx); cap == crdCapabilitySkewed {
			countBindNotPersisted(bindNotPersistedSurfaceCreateProbe)
			s.logger.Error("refusing harness-less create: the cluster's Workspace CRD predates bind-once (spec.harness)",
				fmt.Errorf("cluster CRD predates bind-once; pass an explicit harness or upgrade the CRD"),
				"operator_action", "kubectl apply -f helm/crds/workspace.yaml or bump the Flux crds path")
			// 503, not 500 (review r1): the refusal is a NAMED, temporary
			// server-side condition that clears without client change —
			// the operator applies the CRD — with an immediate client-side
			// exit (an explicit harness). An unexpected-error 500 would
			// misclassify a deterministic verdict AND invite blind client
			// retries that can never succeed while the condition stands.
			return nil, apierrors.NewServiceUnavailableError("crd_missing_harness_capability",
				"the cluster's Workspace CRD predates bind-once: pass an explicit harness or upgrade the CRD",
				errCRDMissingHarnessCapability())
		}
	}

	// D4: workspace auto-attribution. When the user is in an org and did not
	// supply OrgID, auto-attribute the workspace to their org. Users cannot
	// create personal workspaces while part of an org. Non-org users get
	// personal workspaces (org_id stays nil).
	if (req.OrgID == nil || *req.OrgID == "") && s.orgStore != nil {
		userOrgID, err := s.orgStore.GetUserOrgID(ctx, userID)
		if err != nil {
			s.logger.Warn("Failed to look up user org for auto-attribution", "userID", userID, "error", err)
			// Non-fatal: proceed as a personal workspace.
		} else if userOrgID != "" {
			req.OrgID = &userOrgID
		}
	}

	if req.OrgID != nil && *req.OrgID != "" {
		if s.orgStore == nil {
			return nil, apierrors.NewValidationError(
				"org support not configured",
				map[string]interface{}{"field": "orgId"},
				fmt.Errorf("org store not available"),
			)
		}
		isMember, err := s.orgStore.IsOrgMember(ctx, *req.OrgID, userID)
		if err != nil {
			return nil, apierrors.NewInternalError("org_membership_check_failed", err)
		}
		if !isMember {
			return nil, apierrors.NewForbiddenError("user is not a member of the specified org", fmt.Errorf("user %s is not a member of org %s", userID, *req.OrgID))
		}

		// US-43.8: Enforce org workspace quotas.
		if s.policyChecker != nil {
			pol, err := s.policyChecker.GetEffectivePolicy(ctx, *req.OrgID)
			if err != nil {
				return nil, apierrors.NewInternalError("policy_check_failed", err)
			}
			if pol != nil {
				if maxTotal := pol.MaxWorkspaces(); maxTotal >= 0 {
					count, err := s.dbService.CountWorkspacesByUserAndOrg(ctx, userID, *req.OrgID)
					if err != nil {
						return nil, apierrors.NewInternalError("workspace_count_failed", err)
					}
					if count >= maxTotal {
						return nil, apierrors.NewValidationError(
							fmt.Sprintf("workspace quota exceeded: you have %d of %d allowed workspaces in this org", count, maxTotal),
							map[string]interface{}{"policy": "max_workspaces_per_member"},
							fmt.Errorf("quota exceeded: %d >= %d", count, maxTotal),
						)
					}
				}
				if maxActive := pol.MaxActive(); maxActive >= 0 {
					active, err := s.dbService.CountActiveWorkspacesByUserAndOrg(ctx, userID, *req.OrgID)
					if err != nil {
						return nil, apierrors.NewInternalError("active_workspace_count_failed", err)
					}
					if active >= maxActive {
						return nil, apierrors.NewValidationError(
							fmt.Sprintf("active workspace quota exceeded: you have %d of %d concurrent active workspaces", active, maxActive),
							map[string]interface{}{"policy": "max_active_workspaces_per_member"},
							fmt.Errorf("active quota exceeded: %d >= %d", active, maxActive),
						)
					}
				}
			}
		}
	}

	// Resolve the workspace runtime via the default-image hierarchy when
	// the caller didn't supply one explicitly (design/0046 launch hierarchy):
	//
	//   1. User preference (preferredRuntime — a config hash)
	//   2. Org default (defaultRuntime — a config hash)
	//   3. Platform default (workspace.defaultImage — a direct image ref)
	//   4. "base" (RuntimeEnvironment name, resolved by the controller)
	//
	// Each tier may store a config hash (resolved via the image factory) or
	// a direct image ref (used as-is). If req.Runtime is already set (e.g.
	// a direct API caller), the hierarchy is skipped entirely.
	if req.Runtime == "" {
		req.Runtime = s.resolveDefaultRuntime(ctx, userID, req.OrgID)
	}

	// Image-factory launch integration (design/0046 #15). When the caller
	// supplies ImageConfigHash (the popup-menu path), resolve it to a Ready
	// config's built image and override Runtime with the image ref. This
	// takes priority over the default hierarchy — the user explicitly
	// chose this image for this workspace.
	if req.ImageConfigHash != "" {
		imageRef, err := s.resolveImageFactoryConfig(ctx, req.ImageConfigHash, userID, req.OrgID)
		if err != nil {
			return nil, err
		}
		req.Runtime = imageRef
	}

	workspaceID := uuid.New().String()

	crd := buildWorkspaceCRD(workspaceID, userID, req, s.config.Namespace)

	// Apply defaults from instance settings to the CRD spec
	s.applyWorkspaceDefaults(ctx, crd)
	// Explicit limits: limit >= request and the cluster caps, checked here
	// so the caller gets a 422 naming the setting instead of an opaque
	// admission denial surfacing as a 500 from the CRD write.
	if crd.Spec.Resources != nil {
		if err := s.validateWorkspaceResources(fromCRDResources(crd.Spec.Resources),
			"the instance resource defaults are invalid (an admin must fix workspace.defaultResources.*)"); err != nil {
			return nil, err
		}
	}

	// 2026-12-27 e845e1d1: refuse up front a spec whose computed limits
	// the namespace LimitRange would refuse at pod create (where it was
	// invisible — the UI showed "Creating" and the API timed out).
	if err := s.checkWorkspaceLimitRanges(ctx, crd); err != nil {
		return nil, err
	}

	s.logger.Info("Creating workspace in Kubernetes", "userID", userID, "name", req.Name)

	created, err := func() (*v1.Workspace, error) {
		wsClient, err := s.workspaceCRDClient()
		if err != nil {
			return nil, err
		}
		return wsClient.Create(ctx, crd)
	}()
	if err != nil {
		s.logger.Error("Failed to create workspace in Kubernetes", err, "userID", userID)
		if refusal := s.admissionRefusal("create", err); refusal != nil {
			return nil, refusal
		}
		return nil, apierrors.NewInternalError("workspace_creation_failed", err)
	}

	meta := &types.WorkspaceMetadata{
		ID:          created.Name,
		UserID:      userID,
		Name:        req.Name,
		Runtime:     req.Runtime,
		StorageSize: req.StorageSize,
		OrgID:       req.OrgID,
		CreatedAt:   time.Now(),
		UpdatedAt:   time.Now(),
	}

	if err := s.dbService.CreateWorkspace(ctx, meta); err != nil {
		s.logger.Error("Failed to store workspace metadata", err, "workspaceID", created.Name)
		if delErr := func() error {
			wsClient, wErr := s.workspaceCRDClient()
			if wErr != nil {
				return wErr
			}
			return wsClient.Delete(ctx, created.Name, metav1.DeleteOptions{})
		}(); delErr != nil {
			s.logger.Error("Failed to clean up workspace after metadata error", delErr, "workspaceID", created.Name)
		}
		return nil, apierrors.NewInternalError("metadata_creation_failed", err)
	}

	// #1757: mint the workspace phrase at creation — best-effort here;
	// a miss converges on the next authorized read (there is no sweep
	// job — see GetWorkspace). The phrase rides the metadata from the
	// next read on.
	if phrase, perr := s.dbService.EnsureWorkspacePhraseRegistered(ctx, meta.ID); perr == nil && phrase != "" {
		meta.PhraseID = phrase
	} else if perr != nil {
		s.logger.Warn("workspace phrase mint failed; backfill will converge", "workspaceID", meta.ID, "error", perr.Error())
	}

	s.logger.Info("Workspace created", "workspaceID", created.Name, "userID", userID)

	// Auto-provision default credentials if enabled (Epic 30).
	// Seeding is best-effort: a failure does NOT roll back workspace creation,
	// but is logged at Error (not Warn) so it surfaces in alerting dashboards.
	if s.credProvisioner != nil {
		if err := s.credProvisioner.SeedWorkspaceCredentials(ctx, meta.ID, userID, meta.OrgID); err != nil {
			s.logger.Error("credential seeding failed for new workspace; it will have no LLM credentials",
				err, "workspaceID", meta.ID, "userID", userID)
		}
		if err := s.credProvisioner.SeedWorkspaceMCPServers(ctx, meta.ID, userID, meta.OrgID); err != nil {
			s.logger.Error("MCP server seeding failed for new workspace",
				err, "workspaceID", meta.ID, "userID", userID)
		}
	}

	// Auto-bind global-default secrets if any exist for this user.
	// Best-effort: a failure does NOT roll back workspace creation.
	if s.secretProvisioner != nil {
		if err := s.secretProvisioner.SeedGlobalDefaultSecrets(ctx, meta.ID, userID); err != nil {
			s.logger.Error("global-default secret seeding failed for new workspace",
				err, "workspaceID", meta.ID, "userID", userID)
		}
	}

	// Epic 35: secrets are no longer pre-written to a K8s Secret — the init
	// container fetches them from the API via the bootstrap endpoint at pod
	// boot. No action needed here.

	ws := &types.Workspace{
		ID:             meta.ID,
		Name:           meta.Name,
		UserID:         meta.UserID,
		Runtime:        meta.Runtime,
		StorageSize:    meta.StorageSize,
		Phase:          string(created.Status.Phase),
		CreatedAt:      meta.CreatedAt,
		UpdatedAt:      meta.UpdatedAt,
		Harness:        harnessPtr(req.Harness),
		HarnessOptions: s.EnabledHarnesses(ctx),
	}

	return ws, nil
}

// GetWorkspace retrieves a workspace by ID, verifying owner.
func (s *Service) GetWorkspace(ctx context.Context, userID, workspaceID string) (*types.Workspace, error) {
	start := time.Now()
	defer func() {
		if s.metricsService != nil {
			s.metricsService.RecordRequest("GetWorkspace", "", 0, time.Since(start), 0)
		}
	}()

	meta, err := s.dbService.GetWorkspace(ctx, workspaceID)
	if err != nil {
		s.logger.Error("Failed to retrieve workspace", err, "workspaceID", workspaceID)
		return nil, apierrors.NewInternalError("workspace_retrieval_failed", err)
	}
	if meta == nil {
		return nil, apierrors.NewNotFoundError("workspace", workspaceID, fmt.Errorf("workspace not found"))
	}
	if err := s.verifyOwner(ctx, userID, workspaceID); err != nil {
		return nil, err
	}

	// #1757 r1: legacy (pre-phrase) rows converge HERE — after
	// verifyOwner, never before (the backfill is a write; an
	// unauthorized caller probing a foreign UUID must never mint).
	// Best-effort by the seam's contract; a miss only delays the
	// phrase one read.
	if meta.PhraseID == "" {
		if phrase, perr := s.EnsureWorkspacePhraseRegistered(ctx, meta.ID); perr == nil && phrase != "" {
			meta.PhraseID = phrase
		} else if perr != nil {
			s.logger.Warn("workspace phrase backfill failed; next authorized read retries",
				"workspaceID", meta.ID, "error", perr.Error())
		}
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
			// The CRD is gone — the workspace has been garbage-collected
			// after deletion. Return 404 so clients see a clean terminal
			// signal rather than a ghost row with an empty phase. The DB
			// row (soft-deleted by markDeleted below) is for cleanup only.
			s.markDeleted(ctx, workspaceID)
			return nil, apierrors.NewNotFoundError("workspace", workspaceID,
				fmt.Errorf("workspace CRD not found"))
		}
		s.logger.Warn("Failed to get workspace CRD status", "error", err, "workspaceID", workspaceID)
		crd = nil
	}

	ws := &types.Workspace{
		ID:                      meta.ID,
		Name:                    meta.Name,
		UserID:                  meta.UserID,
		Runtime:                 meta.Runtime,
		StorageSize:             meta.StorageSize,
		CreatedAt:               meta.CreatedAt,
		UpdatedAt:               meta.UpdatedAt,
		DefaultModel:            meta.DefaultModel,
		AgentNeedsRefresh:       meta.AgentNeedsRefresh,
		CredentialsPendingSince: meta.CredentialsPendingSince,
		PhraseID:                meta.PhraseID,
	}
	if crd != nil {
		ws.Phase = string(crd.Status.Phase)
		ws.PVCName = crd.Status.PVCName
		if crd.Spec.NetworkAccess != nil {
			ws.DevPreviewEnabled = crd.Spec.NetworkAccess.DevPreview
		}
		// Bind-once harness: nil only on a born-unbound workspace
		// (marker present); legacy marker-less empties read as
		// opencode (effectiveBoundHarness) — the old default, and the
		// controller backfill converges them to explicit shortly.
		if h, bound := effectiveBoundHarness(crd); bound {
			ws.Harness = harnessPtr(h)
		}
	}
	ws.HarnessOptions = s.EnabledHarnesses(ctx)

	return ws, nil
}

// ListWorkspaces returns workspace metadata for a user with pagination.
func (s *Service) ListWorkspaces(ctx context.Context, userID string, opts types.ListOptions) (*types.WorkspaceListResult, error) {
	start := time.Now()
	defer func() {
		if s.metricsService != nil {
			s.metricsService.RecordRequest("ListWorkspaces", "", 0, time.Since(start), 0)
		}
	}()

	limit := opts.Limit
	if limit <= 0 {
		limit = 20
	}

	metas, pagination, err := s.dbService.ListWorkspaces(ctx, userID, limit, opts.Offset)
	if err != nil {
		s.logger.Error("Failed to list workspaces", err, "userID", userID)
		return nil, apierrors.NewInternalError("workspace_list_failed", err)
	}

	// Phase is owned by the Workspace CRD; the DB only stores immutable
	// metadata. We enrich the list with phase via a single label-scoped LIST.
	// On k8s error the items are returned with empty phase; the platform is
	// already unusable in that scenario (every other operation hits the
	// kube-apiserver too) so there's nothing meaningful to fall back to.

	items := make([]types.WorkspaceListItem, 0, len(metas))
	states := s.fetchUserWorkspaceStates(ctx, userID)
	// HarnessOptions is instance-wide (the picker's offer list), so one
	// read serves every item. MUST ride the list: the sidebar evaluates
	// the list it already holds at "new session" click time — an absent
	// field degrades the frontend to the opencode-only fallback and the
	// first-session picker can never render (2026-11-18 prod incident;
	// same defect class as OrgID #477 / PhraseID #1757 r2). Mirrors
	// GetWorkspace's HarnessOptions.
	enabledHarnesses := s.EnabledHarnesses(ctx)
	for _, m := range metas {
		st := states[m.ID]
		item := types.WorkspaceListItem{
			ID:                      m.ID,
			Name:                    m.Name,
			UserID:                  m.UserID,
			Runtime:                 m.Runtime,
			StorageSize:             m.StorageSize,
			Phase:                   string(st.Phase),
			ImageTag:                m.ImageTag,
			AgentVersion:            m.AgentVersion,
			CreatedAt:               m.CreatedAt,
			UpdatedAt:               m.UpdatedAt,
			DefaultModel:            m.DefaultModel,
			AgentNeedsRefresh:       m.AgentNeedsRefresh,
			CredentialsPendingSince: m.CredentialsPendingSince,
			// Epic 11: org attribution. The frontend's Workspace Settings
			// drawer uses this to fetch the owning org's allow_user_prompt
			// policy and gate the Custom Instructions Lock UI.
			OrgID: m.OrgID,
			// #1757 r2: the phrase rides list responses so display
			// surfaces (dashboard, pickers, board refs — #1792) can
			// address workspaces without the UUID.
			PhraseID: m.PhraseID,
		}
		// Bind-once harness: nil only on born-unbound workspaces.
		if st.HarnessBound {
			item.Harness = harnessPtr(st.Harness)
		}
		// The picker's offer list — see the comment at enabledHarnesses.
		item.HarnessOptions = enabledHarnesses
		// #2092: the degraded-bind verdict rides the list — the
		// picker/sidebar's "blocked on cluster CRD" hint.
		item.BindBlocked = st.BindBlocked
		items = append(items, item)
	}

	return &types.WorkspaceListResult{Items: items, Pagination: pagination}, nil
}

// fetchUserWorkspacePhases returns id -> phase for the user's workspaces by
// listing CRDs filtered with the user-id label. Returns nil on k8s error so
// callers degrade gracefully (empty phase is propagated to the API response).
// A nil map is safe to read from in Go.
func (s *Service) fetchUserWorkspacePhases(ctx context.Context, userID string) map[string]string {
	states := s.fetchUserWorkspaceStates(ctx, userID)
	if states == nil {
		return nil
	}
	out := make(map[string]string, len(states))
	for id, st := range states {
		out[id] = string(st.Phase)
	}
	return out
}

// workspaceState holds the fields extracted from a CRD that callers need.
// fetchUserWorkspaceStates returns this so callers can access phase and
// LastActivityAt from a single K8s API call.
type workspaceState struct {
	Phase          v1.WorkspacePhase
	LastActivityAt time.Time // zero if no annotation or pre-US-23.3 workspace
	// HarnessBound/Harness carry the bind-once harness (owner ruling
	// 2026-11-16): HarnessBound=false only on a born-unbound workspace
	// (marker present, no pod yet); legacy marker-less empties read as
	// bound opencode (effectiveBoundHarness).
	Harness      string
	HarnessBound bool
	// BindBlocked (#2092): the HarnessBindingPending condition stands
	// True at reason BindNotPersisted — binds are failing to persist
	// against a skewed CRD. The list item surfaces it so the
	// picker/sidebar can replace the unbounded Creating state with the
	// operator-actionable degraded hint.
	BindBlocked bool
}

// fetchUserWorkspaceStates lists CRDs for a user and returns id -> state
// (phase + last activity). The activity timestamp comes from the
// llmsafespaces.dev/last-activity-at annotation written by ActivityTracker
// (every 60s on user interaction) and on Resume. This is the authoritative
// activity signal — more accurate than the DB UpdatedAt column, which is
// bumped by background operations unrelated to user activity.
func (s *Service) fetchUserWorkspaceStates(ctx context.Context, userID string) map[string]workspaceState {
	if s.k8sClient == nil || userID == "" {
		return nil
	}
	list, err := func() (*v1.WorkspaceList, error) {
		wsClient, wErr := s.workspaceCRDClient()
		if wErr != nil {
			return nil, wErr
		}
		return wsClient.List(ctx, metav1.ListOptions{
			LabelSelector: "user-id=" + userID,
		})
	}()
	if err != nil {
		s.logger.Warn("Failed to list workspaces from CRDs for phase enrichment",
			"userID", userID, "error", err.Error())
		return nil
	}
	out := make(map[string]workspaceState, len(list.Items))
	for i := range list.Items {
		w := &list.Items[i]
		st := workspaceState{Phase: w.Status.Phase}
		if t := v1.GetLastActivityAt(w); t != nil {
			st.LastActivityAt = t.Time
		}
		st.Harness, st.HarnessBound = effectiveBoundHarness(w)
		st.BindBlocked = harnessBindBlocked(w)
		out[w.Name] = st
	}
	return out
}

// harnessBindBlocked reports whether the workspace's
// HarnessBindingPending condition stands True at reason
// BindNotPersisted (#2092) — the API's degraded verdict while binds
// fail to persist against a skewed cluster CRD.
func harnessBindBlocked(w *v1.Workspace) bool {
	for i := range w.Status.Conditions {
		c := &w.Status.Conditions[i]
		if c.Type == v1.WorkspaceConditionHarnessBindingPending {
			return c.Status == "True" && c.Reason == v1.WorkspaceReasonBindNotPersisted
		}
	}
	return false
}

// DeleteWorkspace marks a workspace as terminating and deletes the CRD.
func (s *Service) DeleteWorkspace(ctx context.Context, userID, workspaceID string) error {
	start := time.Now()
	defer func() {
		if s.metricsService != nil {
			s.metricsService.RecordRequest("DeleteWorkspace", "", 0, time.Since(start), 0)
		}
	}()

	if err := s.verifyOwner(ctx, userID, workspaceID); err != nil {
		return err
	}

	if err := func() error {
		wsClient, wErr := s.workspaceCRDClient()
		if wErr != nil {
			return wErr
		}
		return wsClient.Delete(ctx, workspaceID, metav1.DeleteOptions{})
	}(); err != nil && !k8serrors.IsNotFound(err) {
		s.logger.Error("Failed to delete workspace CRD", err, "workspaceID", workspaceID)
		return apierrors.NewInternalError("workspace_deletion_failed", err)
	}

	s.markDeleted(ctx, workspaceID)

	s.logger.Info("Workspace deleted", "workspaceID", workspaceID, "userID", userID)
	return nil
}

// SuspendWorkspace transitions a workspace to Suspending phase.
// Post-#1510 (#1507) all suspend sources share the same bounded
// semantics: the controller deletes the pod unconditionally and the
// pod's terminationGracePeriodSeconds is the graceful-termination
// budget. There is no #761 drain on this path and no force variant.
func (s *Service) SuspendWorkspace(ctx context.Context, userID, workspaceID string) error {
	start := time.Now()
	defer func() {
		if s.metricsService != nil {
			s.metricsService.RecordRequest("SuspendWorkspace", "", 0, time.Since(start), 0)
		}
	}()

	if err := s.verifyOwner(ctx, userID, workspaceID); err != nil {
		return err
	}

	crd, err := func() (*v1.Workspace, error) {
		wsClient, wErr := s.workspaceCRDClient()
		if wErr != nil {
			return nil, wErr
		}
		return wsClient.Get(ctx, workspaceID, metav1.GetOptions{})
	}()
	if err != nil {
		return apierrors.NewInternalError("workspace_get_failed", err)
	}

	if crd.Status.Phase == v1.WorkspacePhaseSuspended || crd.Status.Phase == v1.WorkspacePhaseSuspending {
		return nil
	}

	if crd.Status.Phase != v1.WorkspacePhaseActive {
		return apierrors.NewConflictError(
			"workspace",
			workspaceID,
			fmt.Errorf("cannot suspend workspace in phase %q", crd.Status.Phase),
		)
	}

	// US-23.3: write Spec.Suspend instead of Status.Phase. The controller
	// observes the spec change in handleActive and transitions Phase.
	// This makes the controller the sole writer of Status.Phase.
	// Pointer semantics: non-nil true is a distinct state from nil
	// (unspecified) so pre-migration workspaces are not auto-resumed.
	suspendTrue := true
	crd.Spec.Suspend = &suspendTrue
	if _, err := func() (*v1.Workspace, error) {
		wsClient, wErr := s.workspaceCRDClient()
		if wErr != nil {
			return nil, wErr
		}
		return wsClient.Update(ctx, crd)
	}(); err != nil {
		s.logger.Error("Failed to set Spec.Suspend=true", err, "workspaceID", workspaceID)
		return apierrors.NewInternalError("workspace_suspend_failed", err)
	}

	s.logger.Info("Workspace suspend initiated", "workspaceID", workspaceID, "userID", userID)
	return nil
}

// NeutralizeUserWorkspaces suspends every Active workspace owned by
// userID and best-effort deletes any legacy workspace-secrets-<id> K8s
// Secret for each. Post-Epic-35, workspaces no longer create this Secret
// (secretless injection), so this is an upgrade-path cleanup no-op for
// post-Epic-35 workspaces. For pre-Epic-35 workspaces with a leftover
// Secret, it ensures the plaintext is scrubbed.
//
// Suspend is best-effort: workspaces not in the Active phase (Creating,
// Resuming, already Suspended, ...) are skipped without aborting the
// loop, and individual failures are logged. The Secret scrub runs for
// every workspace regardless of phase and ignores NotFound.
// A nil k8sClient (dev/test) makes the scrub a no-op.
func (s *Service) NeutralizeUserWorkspaces(ctx context.Context, userID string) error {
	phases := s.fetchUserWorkspacePhases(ctx, userID)
	for wsID := range phases {
		if err := s.SuspendWorkspace(ctx, userID, wsID); err != nil {
			// A conflict means the workspace is not Active (Creating,
			// Resuming, Suspended, Terminating, ...). That is expected
			// during a bulk sweep and must not be noisy. Anything else
			// is logged so an operator sees real degradation.
			var apiErr *apierrors.APIError
			if !errors.As(err, &apiErr) || apiErr.Type != apierrors.ErrorTypeConflict {
				s.logger.Warn("neutralize: suspend workspace failed",
					"workspaceID", wsID, "error", err.Error())
			}
		}
		if err := s.deleteWorkspaceSecretsManifest(ctx, wsID); err != nil && !k8serrors.IsNotFound(err) {
			s.logger.Warn("neutralize: scrub secrets manifest failed",
				"workspaceID", wsID, "error", err.Error())
		}
	}
	return nil
}

// deleteWorkspaceSecretsManifest deletes a legacy workspace-secrets-<id>
// K8s Secret if one exists (upgrade-path cleanup; post-Epic-35
// workspaces never create it).
func (s *Service) deleteWorkspaceSecretsManifest(ctx context.Context, workspaceID string) error {
	if s.k8sClient == nil {
		return nil
	}
	secretName := fmt.Sprintf("workspace-secrets-%s", workspaceID)
	clientset := s.k8sClient.Clientset()
	return clientset.CoreV1().Secrets(s.config.Namespace).Delete(ctx, secretName, metav1.DeleteOptions{})
}

// RestartWorkspace bumps spec.restartGeneration so the controller's
// handleFailed (Epic 21 Change A) or handleActive recovery paths walk
// the workspace back through Pending and rebuild the pod from scratch.
//
// Use cases:
//   - Recover a Failed workspace (the original motivation; previously
//     required `kubectl patch --subresource=status`).
//   - Force-restart a stuck Active workspace whose agent is hung but
//     the controller hasn't yet exhausted its transient-failure budget.
//
// Restart is REJECTED for Terminating/Terminated phases — those are
// genuinely terminal and would race with finalizer cleanup. For all
// other phases the call is idempotent at the spec layer (each call
// bumps the field by 1; the controller responds to each bump exactly
// once via the strict-greater-than check on observedRestartGeneration).
//
// Epic 35: the pod's init container fetches credentials via the bootstrap
// endpoint at boot — no pre-writing of a K8s Secret is needed.
func (s *Service) RestartWorkspace(ctx context.Context, userID, workspaceID string) error {
	start := time.Now()
	defer func() {
		if s.metricsService != nil {
			s.metricsService.RecordRequest("RestartWorkspace", "", 0, time.Since(start), 0)
		}
	}()

	if err := s.verifyOwner(ctx, userID, workspaceID); err != nil {
		return err
	}

	crd, err := func() (*v1.Workspace, error) {
		wsClient, wErr := s.workspaceCRDClient()
		if wErr != nil {
			return nil, wErr
		}
		return wsClient.Get(ctx, workspaceID, metav1.GetOptions{})
	}()
	if err != nil {
		return apierrors.NewInternalError("workspace_get_failed", err)
	}

	if crd.Status.Phase == v1.WorkspacePhaseTerminating || crd.Status.Phase == v1.WorkspacePhaseTerminated {
		return apierrors.NewConflictError(
			"workspace",
			workspaceID,
			fmt.Errorf("cannot restart workspace in phase %q", crd.Status.Phase),
		)
	}

	crd.Spec.RestartGeneration++
	if _, err := func() (*v1.Workspace, error) {
		wsClient, wErr := s.workspaceCRDClient()
		if wErr != nil {
			return nil, wErr
		}
		return wsClient.Update(ctx, crd)
	}(); err != nil {
		s.logger.Error("Failed to bump RestartGeneration", err, "workspaceID", workspaceID)
		return apierrors.NewInternalError("workspace_restart_failed", err)
	}

	s.logger.Info("Workspace restart initiated",
		"workspaceID", workspaceID, "userID", userID,
		"restartGeneration", crd.Spec.RestartGeneration, "fromPhase", string(crd.Status.Phase))
	return nil
}

// RefreshWorkspaceCompute re-syncs a workspace CRD with the platform's current
// defaults, then bumps spec.restartGeneration so the controller rebuilds the
// pod. The rebuild re-resolves spec.runtime to the latest RuntimeEnvironment
// image (picking up new image versions) and applies the refreshed resource
// requests.
//
// Use cases:
//   - A new runtime image version is published; the user wants the workspace
//     to pick it up without a full recreate.
//   - The platform's default CPU/memory (workspace.defaultResources) increased
//     and the user wants their long-lived workspace to adopt the new values.
//
// Fields re-applied from instance settings (overwritten to current platform
// defaults when configured): Resources.{CPU,CPULimit,Memory,MemoryLimit}
// (skipped when the workspace was resized per-workspace —
// AnnotationCustomResources — so refresh never clobbers a deliberate
// resize), MaxActiveSessions. SecurityLevel is not re-stamped (no
// setting backs it; settings audit S6 / F16). Storage.StorageClassName is
// NOT re-applied (the PVC's class is immutable; settings audit S5 / F9).
// Fields the platform has no opinion on (empty/zero default) are left
// untouched.
//
// Like RestartWorkspace, refresh is REJECTED for Terminating/Terminated phases
// (they race with finalizer cleanup) and idempotent at the spec layer.
//
// Suspended workspaces have no pod, and handleSuspended only observes
// spec.suspend (NOT restartGeneration) — so a generation bump alone would be a
// no-op. When the workspace is Suspended, refresh also requests a resume via
// ActivateWorkspace (which enforces the active-workspace cap and writes
// spec.suspend=false), so the controller builds a fresh pod carrying the
// refreshed spec. If the resume fails after the spec refresh has persisted,
// the error is returned but the config update remains in effect for the next
// manual activate.
func (s *Service) RefreshWorkspaceCompute(ctx context.Context, userID, workspaceID string) (*types.RefreshWorkspaceResult, error) {
	start := time.Now()
	defer func() {
		if s.metricsService != nil {
			s.metricsService.RecordRequest("RefreshWorkspaceCompute", "", 0, time.Since(start), 0)
		}
	}()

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
		return nil, apierrors.NewInternalError("workspace_get_failed", err)
	}

	if crd.Status.Phase == v1.WorkspacePhaseTerminating || crd.Status.Phase == v1.WorkspacePhaseTerminated {
		return nil, apierrors.NewConflictError(
			"workspace",
			workspaceID,
			fmt.Errorf("cannot refresh compute for workspace in phase %q", crd.Status.Phase),
		)
	}

	wasSuspended := crd.Status.Phase == v1.WorkspacePhaseSuspended

	// Conflict-retried (the bindUnboundWorkspace shape): the write is a
	// GET-mutate-UPDATE on a live object, and concurrent writers (the
	// controller's legacy harness backfill, an activity-tracker touch)
	// can bump resourceVersion between the GET and the UPDATE — a lost
	// race must retry from a fresh read, not 500 the user's refresh
	// (each attempt re-derives generation+marker together, so the pair
	// stays consistent no matter how many retries fire).
	// bumpedGeneration carries the FINAL attempt's written value — the
	// response contract is the generation that triggers the rebuild
	// (openapi: "The bumped restart generation"), never the pre-loop
	// snapshot a retried attempt superseded (review r1: the mock
	// suites' same-pointer Gets masked the stale read-back).
	bumpedGeneration := crd.Spec.RestartGeneration
	if err := retry.RetryOnConflict(retry.DefaultBackoff, func() error {
		fresh, err := func() (*v1.Workspace, error) {
			wsClient, wErr := s.workspaceCRDClient()
			if wErr != nil {
				return nil, wErr
			}
			return wsClient.Get(ctx, workspaceID, metav1.GetOptions{})
		}()
		if err != nil {
			return err
		}
		if fresh.Status.Phase == v1.WorkspacePhaseTerminating || fresh.Status.Phase == v1.WorkspacePhaseTerminated {
			return apierrors.NewConflictError(
				"workspace",
				workspaceID,
				fmt.Errorf("cannot refresh compute for workspace in phase %q", fresh.Status.Phase),
			)
		}
		if err := s.reapplyComputeDefaults(ctx, fresh); err != nil {
			return err
		}
		if lrErr := s.checkWorkspaceLimitRanges(ctx, fresh); lrErr != nil {
			return lrErr
		}
		fresh.Spec.RestartGeneration++
		// #1505: refresh-compute is the USER-consented force path (the UI
		// warning is the consent). Stamp the generation-keyed force marker so
		// the controller's recycle bypasses the #761 session drain — on a
		// multi-agent pod with perpetually busy sessions the drain would
		// never find quiet and the refresh would hang. In-flight turns die
		// by design. The controller clears the marker in the same reconcile
		// that observes this generation — the Active recycle honors it; the
		// Creating / Failed-recovery observes clear it as hygiene.
		if fresh.Annotations == nil {
			fresh.Annotations = map[string]string{}
		}
		fresh.Annotations[v1.AnnotationForceRecycle] = strconv.FormatInt(fresh.Spec.RestartGeneration, 10)
		bumpedGeneration = fresh.Spec.RestartGeneration

		wsClient, wErr := s.workspaceCRDClient()
		if wErr != nil {
			return wErr
		}
		_, err = wsClient.Update(ctx, fresh)
		return err
	}); err != nil {
		// A terminal phase observed mid-retry is the same verdict the
		// pre-write check delivers — the 409, not an internal 500.
		var apiErr *apierrors.APIError
		if errors.As(err, &apiErr) {
			return nil, apiErr
		}
		s.logger.Error("Failed to refresh workspace compute", err, "workspaceID", workspaceID)
		if refusal := s.admissionRefusal("refresh", err); refusal != nil {
			return nil, refusal
		}
		return nil, apierrors.NewInternalError("workspace_refresh_failed", err)
	}

	// A suspended workspace has no pod; the restartGeneration bump is invisible
	// to handleSuspended (it watches only spec.suspend). Resume so the
	// controller builds a fresh pod from the refreshed spec. ActivateWorkspace
	// enforces the active-workspace cap exactly like a manual resume.
	if wasSuspended {
		if _, err := s.ActivateWorkspace(ctx, userID, workspaceID); err != nil {
			s.logger.Error("Refresh applied defaults but resume failed", err, "workspaceID", workspaceID)
			return nil, err
		}
	}

	s.logger.Info("Workspace compute refresh initiated",
		"workspaceID", workspaceID, "userID", userID,
		"restartGeneration", bumpedGeneration, "fromPhase", string(crd.Status.Phase),
		"resumed", wasSuspended)
	return &types.RefreshWorkspaceResult{RestartGeneration: bumpedGeneration}, nil
}

// reapplyComputeDefaults overwrites the compute-oriented spec fields with the
// platform's current instance settings. Unlike applyWorkspaceDefaults (which
// only fills empty fields), this force-converges the workspace to the current
// platform defaults — the intent of "refresh compute".
//
// The settings service returns schema defaults for unconfigured keys (CPU
// 500m/4.0, memory 2Gi/16Gi, maxActiveSessions 5 —
// from schema.go), so refresh converges resources to the platform default even when
// an admin hasn't explicitly overridden them. Storage (size and class) is
// never touched: the PVC is provisioned once and both are fixed for its life.
func (s *Service) reapplyComputeDefaults(ctx context.Context, crd *v1.Workspace) error {
	if s.instanceSettings == nil {
		return nil
	}

	// Explicit limits: all four values (guaranteed + maximum) converge to
	// the instance defaults — unless an owner/admin resized this workspace
	// (AnnotationCustomResources), whose deliberate values refresh keeps.
	if crd.Annotations[v1.AnnotationCustomResources] != "true" {
		r, ok, err := s.defaultResources(ctx)
		if err != nil {
			return err
		}
		if ok {
			crd.Spec.Resources = mergeResources(crd.Spec.Resources, r)
		}
	}

	// Storage class is deliberately NOT re-applied (settings audit S5 /
	// F9): the PVC is created once and its class is immutable, so
	// rewriting spec.storage.storageClassName here only made the CRD
	// claim a class the volume does not have.

	if v, err := s.instanceSettings.GetInt(ctx, settings.KeyWorkspaceDefaultMaxActiveSessions.Name()); err == nil && v > 0 {
		crd.Spec.MaxActiveSessions = int32(v) //nolint:gosec // bounded by settings schema (1-100)
	}
	return nil
}

// GetWorkspaceStatus returns infrastructure state from the Workspace CRD.
func (s *Service) GetWorkspaceStatus(ctx context.Context, userID, workspaceID string) (*types.WorkspaceStatusResult, error) {
	start := time.Now()
	defer func() {
		if s.metricsService != nil {
			s.metricsService.RecordRequest("GetWorkspaceStatus", "", 0, time.Since(start), 0)
		}
	}()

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
			s.markDeleted(ctx, workspaceID)
			return nil, apierrors.NewNotFoundError("workspace", workspaceID, err)
		}
		return nil, apierrors.NewInternalError("workspace_get_failed", err)
	}

	result := &types.WorkspaceStatusResult{
		Phase:          string(crd.Status.Phase),
		PVCName:        crd.Status.PVCName,
		ActiveSessions: int(crd.Status.ActiveSessions),
		Message:        crd.Status.Message,
		ImageTag:       crd.Status.ImageTag,
		// #1746 agentd delivery drift visibility: "agentd X pending —
		// applies on next refresh".
		AgentdEffectiveDigest: crd.Status.AgentdEffectiveDigest,
		AgentdPendingDigest:   crd.Status.AgentdPendingDigest,
		// RC-A (2026-10-30): the RUNNING agentd's self-reported build
		// identity — fleet currency without shell access.
		AgentdVersion:   crd.Status.AgentdVersion,
		AgentdCommit:    crd.Status.AgentdCommit,
		AgentdBuildTime: crd.Status.AgentdBuildTime,
	}

	// Fallback: if controller hasn't set ImageTag yet (pre-upgrade pods), read from pod spec
	if result.ImageTag == "" && crd.Status.PodName != "" {
		ns := crd.Status.PodNamespace
		if ns == "" {
			ns = s.config.Namespace
		}
		if pod, podErr := s.k8sClient.Clientset().CoreV1().Pods(ns).Get(ctx, crd.Status.PodName, metav1.GetOptions{}); podErr == nil {
			if len(pod.Spec.Containers) > 0 {
				image := pod.Spec.Containers[0].Image
				if i := strings.LastIndex(image, ":"); i >= 0 {
					result.ImageTag = image[i+1:]
				} else {
					result.ImageTag = image
				}
			}
		}
	}
	// US-23.3: read LastActivityAt from the annotation (authoritative)
	// with fallback to the deprecated Status field.
	if lastActivity := v1.GetLastActivityAt(crd); lastActivity != nil {
		t := lastActivity.Time
		result.LastActivityAt = &t
	}
	for _, c := range crd.Status.Conditions {
		result.Conditions = append(result.Conditions, types.WorkspaceConditionResult{
			Type:    string(c.Type),
			Status:  c.Status,
			Reason:  c.Reason,
			Message: c.Message,
		})
	}

	result.CredentialState = credStateFromConditions(crd.Status.Conditions)
	result.AgentHealth = agentHealthFromConditions(crd.Status.Conditions, crd.Status.LastHealthCheckAt)
	result.Supervisor = supervisorFromCRD(crd.Status.AgentSupervisor)

	for _, s := range crd.Status.Sessions {
		result.Sessions = append(result.Sessions, types.SessionStatusItem{
			ID: s.ID, Title: s.Title, Status: s.Status, ContextUsed: s.ContextUsed,
		})
	}
	result.DiskUsedBytes = crd.Status.DiskUsedBytes
	result.DiskTotalBytes = crd.Status.DiskTotalBytes
	// #2291: the mirror's freshness stamp — clients render a stale
	// reading as stale instead of a confidently-wrong percentage.
	if crd.Status.DiskUsedAt != nil {
		t := crd.Status.DiskUsedAt.Time
		result.DiskUsedAt = &t
	}
	result.MemoryUsedBytes = crd.Status.MemoryUsedBytes
	result.MemoryTotalBytes = crd.Status.MemoryTotalBytes
	result.ContextUsed = crd.Status.ContextUsed
	result.ContextTotal = crd.Status.ContextTotal

	// Persist version info to DB so it's available in workspace list without extra K8s calls
	if result.ImageTag != "" || result.AgentHealth.AgentVersion != "" {
		s.dbService.SyncWorkspaceVersionInfo(ctx, workspaceID, result.ImageTag, result.AgentHealth.AgentVersion)
	}

	return result, nil
}

// (worklog 0591 introduced a watcher-driven auto-push here; US-70.5
// removed it — the secretsreconcile loop is the level-triggered
// correctness path, and notify-pull covers the latency path.)

// EnsureWorkspacePhraseRegistered delegates to the database seam so
// the access middleware can converge legacy rows POST-authorization
// (#1757 r1: authorized reads are the only backfill write trigger).
func (s *Service) EnsureWorkspacePhraseRegistered(ctx context.Context, workspaceID string) (string, error) {
	return s.dbService.EnsureWorkspacePhraseRegistered(ctx, workspaceID)
}

// ResolveWorkspace fetches workspace metadata by ID. It is the pure-fetch half
// of verifyOwner and the entry point for WorkspaceAccessMiddleware. Returns a
// NotFound APIError when the workspace does not exist (or the id is empty,
// mirroring GetWorkspace's empty-input contract) and an Internal APIError when
// the underlying lookup fails.
//
// #1757 r1: this is a PRE-authorization resolution path — it must never
// trigger the phrase backfill (a write). Legacy rows converge in the
// user-scoped GetWorkspace (post-verifyOwner) instead.
func (s *Service) ResolveWorkspace(ctx context.Context, workspaceID string) (*types.WorkspaceMetadata, error) {
	meta, err := s.dbService.GetWorkspace(ctx, workspaceID)
	if err != nil {
		return nil, apierrors.NewInternalError("workspace_retrieval_failed", err)
	}
	if meta == nil {
		return nil, apierrors.NewNotFoundError("workspace", workspaceID, fmt.Errorf("workspace not found"))
	}
	return meta, nil
}

// CheckOwnership is the pure-authorisation half of verifyOwner, operating on a
// previously-resolved *types.WorkspaceMetadata so callers can avoid a second
// DB hit. Behavior is identical to the post-fetch portion of verifyOwner:
//
//   - nil meta → fail-closed Forbidden (defense-in-depth; ResolveWorkspace
//     already returns NotFound for missing rows).
//   - creator match → for org-attributed workspaces the creator must still be
//     a CURRENT org member (D5 offboarding); personal workspaces pass.
//   - non-creator on an org workspace → allowed only as org admin (D6).
//   - anything else → Forbidden.
//
// Org-store failures propagate as wrapped errors (NOT *APIError) so callers
// can distinguish infrastructure failure from authorisation denial — this
// preserves the exact return-shape contract verifyOwner had before the split.
func (s *Service) CheckOwnership(ctx context.Context, userID string, meta *types.WorkspaceMetadata) error {
	if meta == nil {
		return apierrors.NewForbiddenError("workspace access denied", fmt.Errorf("nil metadata"))
	}
	if meta.UserID == userID {
		if meta.OrgID != nil && *meta.OrgID != "" && s.orgStore != nil {
			isMember, err := s.orgStore.IsOrgMember(ctx, *meta.OrgID, userID)
			if err != nil {
				return fmt.Errorf("check org membership: %w", err)
			}
			if !isMember {
				return apierrors.NewForbiddenError(
					"workspace access denied",
					fmt.Errorf("user %s is no longer a member of org %s", userID, *meta.OrgID),
				)
			}
		}
		return nil
	}
	if meta.OrgID != nil && *meta.OrgID != "" && s.orgStore != nil {
		isAdmin, err := s.orgStore.IsOrgAdmin(ctx, *meta.OrgID, userID)
		if err != nil {
			return fmt.Errorf("check org admin: %w", err)
		}
		if isAdmin {
			return nil
		}
	}
	return apierrors.NewForbiddenError(
		"workspace access denied",
		fmt.Errorf("user %s does not have access to workspace %s", userID, meta.ID),
	)
}

// verifyOwner returns a forbidden or not-found error if the user does not own
// the workspace. Returns nil when the user is the owner.
//
// As of design 0041 Story 2 this is a thin wrapper over ResolveWorkspace +
// CheckOwnership that trusts WorkspaceAccessMiddleware's prior decision when
// the middleware has already validated ownership for THIS workspace in the
// current request context. The short-circuit is what makes the middleware the
// single ownership gate without forcing the 11 service-layer callers to drop
// their defense-in-depth check: on the HTTP path the check becomes free, on
// background-job paths (no middleware) it still runs the full Resolve +
// Check (design 0041 edge case 5). The meta.ID == workspaceID guard is
// defensive — without it a caller could forge ownership of any workspace by
// stuffing an unrelated meta into context.
//
// Per Epic 43 decision D6, access to an org workspace requires either being the
// creator (meta.UserID) or an org admin (IsOrgAdmin). Plain org members can only
// access workspaces they themselves created — they can no longer reach other
// members' org workspaces. This makes verifyOwner equivalent to the former
// verifyOrgAdmin; that method has been consolidated into this one.
func (s *Service) verifyOwner(ctx context.Context, userID, workspaceID string) error {
	if meta, ok := types.WorkspaceMetaFromCtx(ctx); ok && meta.ID == workspaceID {
		return nil
	}
	resolved, err := s.ResolveWorkspace(ctx, workspaceID)
	if err != nil {
		return err
	}
	return s.CheckOwnership(ctx, userID, resolved)
}

// buildWorkspaceCRD constructs a v1.Workspace CRD from an API request.
func buildWorkspaceCRD(workspaceID, userID string, req types.CreateWorkspaceRequest, namespace string) *v1.Workspace {
	owner := v1.WorkspaceOwner{UserID: userID}
	if req.OrgID != nil {
		owner.OrgID = *req.OrgID
	}

	// Epic 51 S51.3: tenant label for quota enforcement + audit attribution.
	// tenantID = orgID if set (Design 0031 D4), else userID.
	tenantIDVal := userID
	if owner.OrgID != "" {
		tenantIDVal = owner.OrgID
	}

	// Merge user-supplied labels first into an empty map, then set system
	// labels — system labels must always win so users cannot spoof identity
	// attributes (tenant, user-id, app). This prevents cross-tenant
	// information disclosure and quota bypass via label spoofing.
	labels := make(map[string]string)
	for k, v := range req.Labels {
		labels[k] = v
	}
	labels["app"] = "llmsafespaces"
	labels["user-id"] = userID
	labels["llmsafespaces.dev/tenant"] = tenantIDVal
	// The human owner (never the org) — mirrors the controller's
	// llmsafespaces.dev/owner-user pod label (the k8s MCP grant
	// selector) so CRD and pod selectors agree. Set after the user merge
	// so a request-body label can never override it.
	labels["llmsafespaces.dev/owner-user"] = userID

	spec := v1.WorkspaceSpec{
		Owner: owner,
		Storage: v1.WorkspaceStorageConfig{
			Size:             req.StorageSize,
			StorageClassName: req.StorageClass,
		},
		Runtime: req.Runtime,
	}
	// Bind-once harness (owner ruling 2026-11-16): explicit param
	// binds at create; omitted leaves the workspace UNBOUND — the
	// marker annotation is the born-unbound discriminator (webhook 7a
	// + the controller's unbound gate + legacy backfill all key on
	// it), removed at bind.
	annotations := map[string]string{
		"llmsafespaces.dev/created-by": userID,
		"llmsafespaces.dev/name":       req.Name,
		// AnnotationRequestedAt records the exact moment the API
		// received the create request. The controller reads this to
		// anchor WorkspaceCreateDurationSeconds from the user's
		// perspective rather than the controller's first reconcile.
		v1.AnnotationRequestedAt: time.Now().UTC().Format(time.RFC3339Nano),
	}
	if req.Harness != "" {
		spec.Harness = v1.HarnessType(req.Harness)
	} else {
		annotations[v1.AnnotationHarnessUnbound] = "true"
	}

	return &v1.Workspace{
		TypeMeta: metav1.TypeMeta{APIVersion: "llmsafespaces.dev/v1", Kind: "Workspace"},
		ObjectMeta: metav1.ObjectMeta{
			Name:        workspaceID,
			Namespace:   namespace,
			Labels:      labels,
			Annotations: annotations,
		},
		Spec: spec,
	}
}

// resolveDefaultRuntime walks the default-image hierarchy: user → org →
// platform → "base". Each tier may store a config hash (resolved via the
// image factory) or a direct image ref (used as-is). The first non-empty
// tier wins. Failures at any tier are logged and fall through to the next
// (a missing user preference should never block workspace creation).
func (s *Service) resolveDefaultRuntime(ctx context.Context, userID string, orgID *string) string {
	// 1. User preference (preferredRuntime).
	if s.userSettings != nil {
		hash, err := s.userSettings.GetString(ctx, userID, "preferredRuntime")
		if err != nil {
			s.logger.Warn("Failed to read user preferredRuntime, falling through", "userID", userID, "error", err)
		} else if hash != "" {
			if ref, resolveErr := s.resolveImageFactoryConfig(ctx, hash, userID, orgID); resolveErr == nil {
				return ref
			} else {
				s.logger.Warn("User default image not launchable, falling through", "hash", hash, "userID", userID, "error", resolveErr)
			}
		}
	}

	// 2. Org default (defaultRuntime policy).
	if s.policyChecker != nil && orgID != nil && *orgID != "" {
		pol, err := s.policyChecker.GetEffectivePolicy(ctx, *orgID)
		if err != nil {
			s.logger.Warn("Failed to read org policy for defaultRuntime, falling through", "orgID", *orgID, "error", err)
		} else if pol != nil {
			if hash := pol.DefaultRuntimeImage(); hash != "" {
				if ref, resolveErr := s.resolveImageFactoryConfig(ctx, hash, userID, orgID); resolveErr == nil {
					return ref
				} else {
					s.logger.Warn("Org default image not launchable, falling through", "hash", hash, "orgID", *orgID, "error", resolveErr)
				}
			}
		}
	}

	// 3. Platform default (workspace.defaultImage — an image ref pinned to
	// a non-mutable tag or digest, or a RuntimeEnvironment name). Values
	// stored before write-side validation existed may still carry a
	// floating tag; launching those would silently resolve per-puller
	// (registry mirrors serve stale digests), so they are skipped with a
	// warning rather than launched.
	if s.instanceSettings != nil {
		img, err := s.instanceSettings.GetString(ctx, settings.KeyWorkspaceDefaultImage.Name())
		if err != nil {
			s.logger.Warn("Failed to read platform defaultImage, falling through", "error", err)
		} else if img != "" {
			if pinErr := settings.ValidateImageRefPinned(img); pinErr != nil {
				s.logger.Warn("Platform defaultImage is not pinned, falling through to base RuntimeEnvironment",
					"image", img, "error", pinErr.Error())
			} else {
				return img
			}
		}
	}

	// 4. Ultimate fallback: "base" RuntimeEnvironment name.
	return "base"
}

// resolveImageFactoryConfig looks up an image-factory config by hash and
// returns the image ref of its successful build. It enforces:
//   - the store is wired (returns a validation error if not)
//   - the config exists, is Ready, and is owned by the caller (checked
//     by the store's scope/owner filter)
//   - a successful build with an image ref exists
//
// The lookup tries member-scope first (the common case: user launches their
// own config), then org-scope, then platform-scope. This mirrors the
// ListVisibleConfigs visibility model — a user may launch any config they
// can see.
//
// The org policy gate (design/0046 #19 — assemble vs published_only) is NOT
// enforced here: org/platform configs are launchable by any org member. The
// published_only policy concerns which configs are *listed* in the picker,
// not which are launchable once visible. (Revisit if the design tightens.)
//
// Design/0047 D3: the allowed_image_configs policy IS enforced here —
// org/platform configs not in the org's allowed list are rejected. Member
// configs are always exempt. See isImageConfigRestricted.

// isImageConfigRestricted checks whether an org's allowed_image_configs
// policy blocks the given hash. Returns (false, "") when unrestricted or
// when the hash is in the allowed list. Returns (true, message) when blocked.
// Member-scoped configs should NOT call this (they're always exempt).
// Fails open: nil policy checker, read error, or nil policy = unrestricted.
func (s *Service) isImageConfigRestricted(ctx context.Context, orgID, hash string) (bool, string) {
	if s.policyChecker == nil {
		return false, ""
	}
	pol, err := s.policyChecker.GetEffectivePolicy(ctx, orgID)
	if err != nil || pol == nil || pol.AllowedImageConfigs == nil {
		return false, ""
	}
	allowed := *pol.AllowedImageConfigs
	if len(allowed) == 0 {
		return false, ""
	}
	for _, h := range allowed {
		if h == hash {
			return false, ""
		}
	}
	return true, fmt.Sprintf("image config %q is not in your organization's allowed image list", hash)
}

// resolveImageFactoryConfig resolves an image-factory config hash to a
// launchable image_ref, searching scopes in order (member -> org -> platform).
func (s *Service) resolveImageFactoryConfig(ctx context.Context, hash, userID string, orgID *string) (string, error) {
	if s.imageFactoryStore == nil {
		return "", apierrors.NewValidationError(
			"image factory is not configured",
			map[string]interface{}{"field": "imageConfigHash"},
			fmt.Errorf("image factory store not wired"),
		)
	}
	scopes := []struct {
		scope   imagefactory.ConfigScope
		ownerID *string
		orgArg  *string
	}{
		{imagefactory.ScopeMember, &userID, nil},
		{imagefactory.ScopeOrg, nil, orgID},
		{imagefactory.ScopePlatform, nil, nil},
	}
	var lastErr error
	for _, sc := range scopes {
		// Skip org-scope if the user has no org.
		if sc.scope == imagefactory.ScopeOrg && (orgID == nil || *orgID == "") {
			continue
		}
		cfg, imageRef, err := s.imageFactoryStore.GetLaunchableConfigByHash(ctx, hash, sc.scope, sc.ownerID, sc.orgArg)
		if err == nil {
			// Design/0047 D3: if the org has an allowed_image_configs policy,
			// reject org/platform configs not in the allowed list. Member
			// configs are always exempt (members can always launch their own).
			if sc.scope != imagefactory.ScopeMember && orgID != nil && *orgID != "" {
				if blocked, msg := s.isImageConfigRestricted(ctx, *orgID, hash); blocked {
					return "", apierrors.NewValidationError(
						msg,
						map[string]interface{}{"field": "imageConfigHash", "hash": hash},
						fmt.Errorf("image config %q is not in the org's allowed list", hash),
					)
				}
			}
			// Found a Ready, owned config with a built image.
			s.logger.Info("Resolved image-factory config for workspace launch",
				"hash", hash, "configID", cfg.ID, "scope", sc.scope,
				"imageRef", imageRef)
			return imageRef, nil
		}
		if errors.Is(err, ErrConfigNotLaunchable) {
			// Not found in this scope — try the next.
			continue
		}
		// A real error (DB failure etc.) — surface immediately rather
		// than continuing (a later ErrNotFound would overwrite this).
		lastErr = err
		break
	}
	if lastErr != nil {
		return "", apierrors.NewInternalError("image_factory_lookup_failed", lastErr)
	}
	// No scope matched → the hash is unknown, not owned by the caller, not
	// Ready, or has no built image. Distinguish for a better UX.
	return "", apierrors.NewValidationError(
		fmt.Sprintf("image config %q is not available for launch (it may not exist, may not be Ready, or you may not have access)", hash),
		map[string]interface{}{"field": "imageConfigHash", "hash": hash},
		fmt.Errorf("no launchable config found for hash %q", hash),
	)
}

// enforceStorageClassPin rejects a request-body storage class that differs
// from a Helm-pinned workspace.defaultStorageClass (settings audit S5 / F9).
// A pin is cluster policy (e.g. a dedicated low-durability class chosen
// after a fleet-wide incident on the 3-replica class), not merely a default
// for an empty field — pre-S5 any authenticated user could bypass it via
// the raw API. An empty request class (the UI path) or one equal to the pin
// passes; an unpinned (admin Tier-2) default keeps default semantics.
func (s *Service) enforceStorageClassPin(requested string) error {
	if requested == "" || s.instanceSettings == nil {
		return nil
	}
	pin, pinned, err := s.instanceSettings.HelmPinnedString(settings.KeyWorkspaceDefaultStorageClass.Name())
	if err != nil {
		// A wrong-typed pin must not read as "no pin" (fail closed).
		return fmt.Errorf("storage class pin unreadable: %w", err)
	}
	if !pinned || pin == "" || requested == pin {
		return nil
	}
	return apierrors.NewValidationError(
		fmt.Sprintf("storage class %q is not allowed: this instance pins workspace storage to %q (Helm workspace.defaultStorageClass); omit storageClass or use %q", requested, pin, pin),
		map[string]interface{}{"field": "storageClass", "allowed": pin},
		fmt.Errorf("storageClass differs from the Helm pin"),
	)
}

// applyWorkspaceDefaults reads instance settings and applies defaults to the
// CRD spec for fields not already set by the request. Gracefully degrades if
// settings are unavailable.
func (s *Service) applyWorkspaceDefaults(ctx context.Context, crd *v1.Workspace) {
	if s.instanceSettings == nil {
		return
	}

	// Storage class
	if crd.Spec.Storage.StorageClassName == "" {
		if sc, err := s.instanceSettings.DefaultStorageClass(ctx); err == nil && sc != "" {
			crd.Spec.Storage.StorageClassName = sc
		}
	}

	// Resources: explicit guaranteed + maximum values (design
	// NNNN_2026-12-27_explicit-workspace-limits) — all four are written,
	// there is no derived limit anywhere. Validated by the caller
	// (CreateWorkspace → validateWorkspaceResources) so a bad default is a
	// 422, never a webhook denial.
	if crd.Spec.Resources == nil {
		if r, err := s.instanceSettings.DefaultWorkspaceResources(ctx); err == nil {
			crd.Spec.Resources = toCRDResources(r)
		} else {
			s.logger.Warn("instance resource defaults unavailable; the CR carries none (controller CRD-default rule applies)", "error", err.Error())
		}
	}

	// Auto-suspend (only if not already set by request/CRD)
	if crd.Spec.AutoSuspend == nil {
		autoSuspendEnabled := true
		idleTimeout := int64(86400)
		if v, err := s.instanceSettings.GetBool(ctx, settings.KeyWorkspaceAutoSuspendEnabled.Name()); err == nil {
			autoSuspendEnabled = v
		}
		if v, err := s.instanceSettings.GetInt(ctx, settings.KeyWorkspaceAutoSuspendIdleTimeout.Name()); err == nil && v > 0 {
			idleTimeout = int64(v) * 60
		}
		crd.Spec.AutoSuspend = &v1.WorkspaceAutoSuspend{
			Enabled:            autoSuspendEnabled,
			IdleTimeoutSeconds: idleTimeout,
		}
	}

	// TTL after suspended
	if days, err := s.instanceSettings.GetInt(ctx, settings.KeyWorkspaceTTLDaysAfterSuspended.Name()); err == nil && days > 0 {
		crd.Spec.TTLSecondsAfterSuspended = int64(days) * 86400
	}

	// Network access
	if crd.Spec.NetworkAccess == nil {
		ingress, _ := s.instanceSettings.GetBool(ctx, settings.KeyWorkspaceDefaultNetworkIngress.Name())
		domains, _ := s.instanceSettings.GetStrings(ctx, settings.KeyWorkspaceDefaultNetworkEgress.Name())
		if ingress || len(domains) > 0 {
			egress := make([]v1.WorkspaceEgressRule, len(domains))
			for i, d := range domains {
				egress[i] = v1.WorkspaceEgressRule{Domain: d}
			}
			crd.Spec.NetworkAccess = &v1.WorkspaceNetworkAccess{
				Ingress: ingress, Egress: egress,
			}
		}
	}

	// Max active sessions — enforced by the proxy on every request.
	// Without this, the proxy falls back to a hardcoded constant of 5
	// regardless of what the admin configured. (Epic 13 US-13.3)
	if crd.Spec.MaxActiveSessions == 0 {
		if v, err := s.instanceSettings.GetInt(ctx, settings.KeyWorkspaceDefaultMaxActiveSessions.Name()); err == nil && v > 0 {
			crd.Spec.MaxActiveSessions = int32(v) //nolint:gosec // v is bounded by settings schema (1-100); overflow impossible
		}
	}
}

// --- Frontend methods (Phase A) ---

// EnsureSession guarantees the workspace has a Running sandbox and creates a
// new session on it. If the workspace is suspended it resumes it; if no sandbox
// exists it creates one. Blocks until the sandbox reaches Running, then creates
// the session on the workspace's BOUND harness (owner ruling 2026-11-16:
// bind-once — an unbound workspace binds atomically with this call; the
// request's harness is the frontend picker's submit, and an omitted harness on
// an unbound workspace binds opencode, the non-interactive default).
func (s *Service) EnsureSession(ctx context.Context, userID, workspaceID, harness string) (*types.EnsureSessionResponse, error) {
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
		return nil, apierrors.NewInternalError("workspace_get_failed", err)
	}

	// First-session binding: settle the harness BEFORE the pod wait —
	// an unbound workspace has no pod (the controller's unbound gate),
	// and the bind's spec write is what releases Creating to build
	// one. On a bound workspace a mismatched harness is a 409 here.
	boundHarness, err := s.resolveSessionHarness(ctx, crd, workspaceID, harness)
	if err != nil {
		return nil, err
	}

	resumed := false
	switch crd.Status.Phase {
	case v1.WorkspacePhaseSuspended:
		// ActivateWorkspace injects credentials then transitions to Resuming.
		if _, err := s.ActivateWorkspace(ctx, userID, workspaceID); err != nil {
			return nil, err
		}
		resumed = true
	case v1.WorkspacePhaseTerminating, v1.WorkspacePhaseTerminated, v1.WorkspacePhaseFailed:
		return nil, apierrors.NewValidationError(
			"workspace is not usable",
			map[string]interface{}{"phase": string(crd.Status.Phase)},
			fmt.Errorf("workspace %s is in %s phase", workspaceID, crd.Status.Phase),
		)
	case v1.WorkspacePhasePending, v1.WorkspacePhaseCreating, v1.WorkspacePhaseActive, v1.WorkspacePhaseResuming:
		// Will wait for Active below.
	}

	// Wait for the workspace to reach Active with a PodIP — the pod
	// must exist (and the CRD carry its IP) before the adapter can
	// resolve it; the adapter's resolve does the pod-IP + password
	// lookup itself, at the seam.
	if err := s.waitForWorkspaceActive(ctx, workspaceID); err != nil {
		return nil, err
	}

	// Create the session on the workspace's bound harness through the
	// platform Agent Adapter: the harness router dispatches to the
	// bound harness's adapter (pi: the pod bridge; opencode: the
	// generation-correct create, with the #1312 MCP-startup wait riding
	// the seam). The 0.44.34 incident's raw POST /session — this
	// service's own URL construction — moved behind that call: the
	// service no longer knows any opencode wire fact (the pin gate's
	// structural arm: no raw V1 pod URL outside pkg/agent/opencode).
	if s.agentAdapter == nil {
		return nil, apierrors.NewInternalError("agent_adapter_unavailable",
			fmt.Errorf("workspace %s is bound to %s but the agent adapter is not wired", workspaceID, boundHarness))
	}
	ses, cerr := s.agentAdapter.CreateSession(ctx, userID, workspaceID, "")
	if cerr != nil {
		return nil, apierrors.NewInternalError("session_create_failed", cerr)
	}
	sessionID := ses.ID

	// Design 0066 §4.2: POST /sessions/new registers before returning
	// — the mint point for the short id (idempotent seam; failure
	// degrades to a short-id-less response, the backfill sweep
	// converges). The harness type is the BOUND harness that served
	// the create (owner ruling 2026-11-16: one harness per workspace,
	// so the row can never disagree with the workspace's class).
	// The response's identifier IS the phrase; full session ids are
	// retired from every output (owner decision 2026-12-31), so a create
	// the registry could not register answers a 503 instead of a raw
	// id (the harness session exists; the adopter converges its row and
	// session_list shows it).
	//
	// ID1: the registry's Create, with the harness's create response as
	// the existence evidence (the harness create came first, above).
	//
	// No session index wired (the unit-fixture / index-less posture, like
	// the nil-resolver edge): there is no phrase system, and the harness
	// id is the only address.
	shortID := sessionID
	if s.sessionIndex != nil {
		var regErr error
		shortID, regErr = s.sessionIndex.Create(ctx, workspaceID, sessionID, types.SessionBirth{
			Evidence: types.SessionEvidenceCreated,
			Harness:  boundHarness,
		})
		if shortID == "" {
			return nil, apierrors.NewServiceUnavailableError("session_registration_unavailable",
				"the session was created but could not be registered with a phrase — retry, or find it in the session list shortly", regErr)
		}
	}
	resp := &types.EnsureSessionResponse{
		WorkspaceID:    workspaceID,
		WorkspacePhase: "Active",
		SessionID:      shortID,
		Resumed:        resumed,
		Harness:        boundHarness,
	}
	return resp, nil
}

// waitForWorkspaceActive polls the workspace CRD until it reaches
// Active with a PodIP, or the context is canceled. The PodIP is the
// adapter-resolve precondition (the resolved client dials it); the
// value itself stays in the CRD — the service never builds a pod URL
// (the adapter does the resolve at the seam).
func (s *Service) waitForWorkspaceActive(ctx context.Context, workspaceID string) error {
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	ticker := time.NewTicker(500 * time.Millisecond)
	defer ticker.Stop()

	for {
		crd, err := func() (*v1.Workspace, error) {
			wsClient, wErr := s.workspaceCRDClient()
			if wErr != nil {
				return nil, wErr
			}
			return wsClient.Get(ctx, workspaceID, metav1.GetOptions{})
		}()
		if err != nil {
			return apierrors.NewInternalError("workspace_get_failed", err)
		}
		if crd.Status.Phase == v1.WorkspacePhaseActive && crd.Status.PodIP != "" {
			return nil
		}
		if crd.Status.Phase == v1.WorkspacePhaseFailed || crd.Status.Phase == v1.WorkspacePhaseTerminated {
			return apierrors.NewInternalError("workspace_failed", fmt.Errorf("workspace %s entered %s phase", workspaceID, crd.Status.Phase))
		}
		// 2026-12-27 e845e1d1: the cluster REFUSED the workspace pod (a
		// LimitRange max, a quota, a policy webhook). Waiting cannot fix
		// it — return the apiserver's own reason now instead of a
		// generic workspace_timeout 60s later.
		if refused := podCreateRefusal(crd); refused != nil {
			return refused
		}
		select {
		case <-ctx.Done():
			return apierrors.NewInternalError("workspace_timeout", fmt.Errorf("timed out waiting for workspace %s to reach Active", workspaceID))
		case <-ticker.C:
		}
	}
}

// checkWorkspaceLimitRanges refuses (400 workspace_resources_exceed_limits)
// a workspace whose computed container requests/limits — the SAME
// computation the controller's pod builder uses — violate a Container
// LimitRange in the workspace namespace. Fail-open on a read failure
// (RBAC not yet rolled, apiserver hiccup): the controller's
// PodCreateFailed condition still surfaces a real refusal.
func (s *Service) checkWorkspaceLimitRanges(ctx context.Context, crd *v1.Workspace) error {
	if s.limitRanges == nil {
		return nil
	}
	items, err := s.limitRanges(ctx, s.config.Namespace)
	if err != nil {
		s.logger.Warn("LimitRange pre-check skipped (read failed); the controller surfaces any pod-create refusal", "error", err.Error())
		return nil
	}
	if v := workspaceresources.CheckLimitRanges(workspaceresources.Compute(crd.Spec.Resources), items); v != nil {
		return &apierrors.APIError{
			Type:    apierrors.ErrorTypeValidation,
			Code:    "workspace_resources_exceed_limits",
			Message: v.Error() + " — lower the workspace's CPU/memory (or set explicit limits within the cap), or raise the LimitRange",
			Details: map[string]interface{}{"limitRange": v.LimitRange, "problems": v.Problems},
		}
	}
	return nil
}

// podCreateRefusal returns the typed refusal when the controller recorded
// that the apiserver refused the workspace pod (PodCreateFailed=True),
// carrying the apiserver's message verbatim, or that the controller
// cannot build the pod with its configuration (PodBuildFailed=True —
// 2026-12-27 57d76dfa: a pi workspace on a sidecar-off controller); nil
// otherwise. Either way waiting cannot help, so the wait returns at once.
func podCreateRefusal(crd *v1.Workspace) *apierrors.APIError {
	for _, c := range crd.Status.Conditions {
		if c.Type == v1.WorkspaceConditionPodBuildFailed && c.Status == "True" {
			return &apierrors.APIError{
				Type:    apierrors.ErrorTypeValidation,
				Code:    "workspace_harness_unbuildable",
				Message: "this workspace's pod cannot be built by the platform's controller: " + c.Message,
				Details: map[string]interface{}{"workspaceId": crd.Name, "reason": c.Reason},
			}
		}
	}
	for _, c := range crd.Status.Conditions {
		if c.Type == v1.WorkspaceConditionPodCreateFailed && c.Status == "True" {
			return &apierrors.APIError{
				Type:    apierrors.ErrorTypeValidation,
				Code:    "workspace_pod_refused",
				Message: "the cluster refused to create this workspace's pod: " + c.Message,
				Details: map[string]interface{}{"workspaceId": crd.Name, "reason": c.Reason},
			}
		}
	}
	return nil
}

// ActivateWorkspace resumes a workspace, suspending the stalest active one if at cap.
func (s *Service) ActivateWorkspace(ctx context.Context, userID, workspaceID string) (*types.ActivateWorkspaceResponse, error) {
	// Verify ownership
	if err := s.verifyOwner(ctx, userID, workspaceID); err != nil {
		return nil, err
	}

	// Inject credentials into ephemeral K8s Secret before transitioning to
	// Epic 35: the pod's init container fetches credentials via the bootstrap
	// endpoint at boot — no pre-writing of a K8s Secret is needed.

	// Enforce max active workspaces — may suspend the stalest workspace
	suspended, err := s.enforceMaxActiveWorkspaces(ctx, userID, workspaceID)
	if err != nil {
		return nil, err
	}

	// Fetch current CRD state and transition to Resuming.
	crd, err := func() (*v1.Workspace, error) {
		wsClient, wErr := s.workspaceCRDClient()
		if wErr != nil {
			return nil, wErr
		}
		return wsClient.Get(ctx, workspaceID, metav1.GetOptions{})
	}()
	if err != nil {
		return nil, apierrors.NewInternalError("workspace_get_failed", err)
	}

	if isActivePhase(crd.Status.Phase) {
		// Already active — nothing to do (idempotent).
		return &types.ActivateWorkspaceResponse{
			Resumed:   workspaceID,
			Suspended: suspended,
		}, nil
	}

	if crd.Status.Phase != v1.WorkspacePhaseSuspended {
		return nil, apierrors.NewConflictError(
			"workspace",
			workspaceID,
			fmt.Errorf("cannot activate workspace in phase %q (must be Suspended or Active)", crd.Status.Phase),
		)
	}

	// US-23.3: write Spec.Suspend=false (pointer non-nil, value false)
	// instead of Status.Phase. The controller observes the spec change
	// in handleSuspended and transitions to Resuming → Creating → Active.
	// This makes the controller the sole writer of Status.Phase.
	//
	// LastActivityAt is written to the metadata annotation (not Status)
	// so it uses a separate optimistic-concurrency lane from
	// Status().Update, eliminating the cross-writer race.
	//
	// M13-a: wrapped in RetryOnConflict to handle concurrent spec/annotation
	// writes. The re-get inside the closure re-applies both Spec.Suspend=false
	// and the annotation so the retry doesn't clobber a concurrent spec change.
	wsClient, wErr := s.workspaceCRDClient()
	if wErr != nil {
		return nil, apierrors.NewInternalError("workspace_resume_failed", wErr)
	}
	var persisted *v1.Workspace
	if err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		current, err := wsClient.Get(ctx, crd.Name, metav1.GetOptions{})
		if err != nil {
			return err
		}
		suspendFalse := false
		current.Spec.Suspend = &suspendFalse
		if current.Annotations == nil {
			current.Annotations = make(map[string]string)
		}
		v1.SetLastActivityAtAnnotation(current.Annotations, metav1.Now())
		persisted, err = wsClient.Update(ctx, current)
		return err
	}); err != nil {
		s.logger.Error("Failed to set Spec.Suspend=false", err, "workspaceID", workspaceID)
		return nil, apierrors.NewInternalError("workspace_resume_failed", err)
	}

	// Post-write read-back assertion. The K8s apiserver silently prunes
	// fields not declared in the CRD's OpenAPI schema (default behavior
	// when x-kubernetes-preserve-unknown-fields is unset), so a successful
	// Update can still leave Spec.Suspend=nil if the deployed CRD is older
	// than the binary. This produced the worklog 0465 incident: every
	// resume request returned 200 OK with {"resumed":...} but the controller
	// never observed a transition because the field was dropped before
	// persistence, leaving the workspace stuck Suspended.
	//
	// The check covers two distinct CRD-misconfiguration shapes:
	//
	//   1. Field absent from the schema → apiserver prunes → Spec.Suspend=nil.
	//   2. Field present but with a wrong default (e.g. `default: true` on
	//      a clone of the CRD) → apiserver applies the default after our
	//      &false write → Spec.Suspend=&true.
	//
	// Both are operator-fixable by re-applying helm/crds/
	// workspace.yaml. We surface a concrete operator-actionable error
	// instead of a phantom success and name the field so the operator can
	// correlate directly to CRD schema drift.
	if persisted == nil || persisted.Spec.Suspend == nil || *persisted.Spec.Suspend {
		err := fmt.Errorf(
			"apiserver did not persist spec.suspend=false (got %s); "+
				"deployed CRD likely lacks the suspend field or has a wrong default — "+
				"re-apply helm/crds/workspace.yaml",
			specSuspendValue(persisted),
		)
		s.logger.Error("spec.suspend not persisted after Update", err,
			"workspaceID", workspaceID)
		return nil, apierrors.NewInternalError("workspace_resume_failed", err)
	}

	s.logger.Info("Workspace activated", "workspaceID", workspaceID, "userID", userID)
	return &types.ActivateWorkspaceResponse{
		Resumed:   workspaceID,
		Suspended: suspended,
	}, nil
}

// specSuspendValue renders Spec.Suspend for log/error output. The pointer-to-bool
// shape needs three states: nil (pruned/unset), &false, &true.
func specSuspendValue(ws *v1.Workspace) string {
	if ws == nil {
		return "<no object returned>"
	}
	if ws.Spec.Suspend == nil {
		return "<nil — field was pruned or never written>"
	}
	if *ws.Spec.Suspend {
		return "true"
	}
	return "false"
}

// ListWorkspaceSessions returns session index entries for a workspace.
func (s *Service) ListWorkspaceSessions(ctx context.Context, userID, workspaceID string) ([]types.SessionListItem, error) {
	if err := s.verifyOwner(ctx, userID, workspaceID); err != nil {
		return nil, err
	}
	if s.sessionIndex == nil {
		return []types.SessionListItem{}, nil
	}
	sessions, err := s.sessionIndex.ListByWorkspace(ctx, workspaceID)
	if err != nil {
		return nil, err
	}
	sessions = s.backfillContextUsed(ctx, workspaceID, sessions)
	return s.phraseOnlySessions(ctx, workspaceID, sessions), nil
}

// phraseOnlySessions enforces the wire's phrase-only identity (full
// session ids are retired, owner decision 2026-12-31): a row whose
// phrase is not minted yet is OBSERVED through the registry (ID1's
// update-only read fills an existing row's missing phrase) and is
// dropped from the listing when it still has none; a parent link
// without a phrase is cleared. A raw harness id never reaches the wire.
func (s *Service) phraseOnlySessions(ctx context.Context, workspaceID string, sessions []types.SessionListItem) []types.SessionListItem {
	// The list row's wire ID is the phrase once minted (the database
	// layer swaps it in); an unminted row still carries its harness id
	// there (ID == InternalID).
	unminted := func(row types.SessionListItem) bool {
		return row.ShortID == "" && row.InternalID != "" && row.ID == row.InternalID
	}
	phraseOf := map[string]string{}
	for _, row := range sessions {
		if !unminted(row) && row.InternalID != "" {
			phraseOf[row.InternalID] = row.ID
		}
	}
	out := sessions[:0]
	for _, row := range sessions {
		if unminted(row) {
			phrase := s.sessionIndex.Observe(ctx, workspaceID, row.InternalID)
			if phrase == "" {
				continue
			}
			row.ShortID, row.ID = phrase, phrase
			phraseOf[row.InternalID] = phrase
		}
		out = append(out, row)
	}
	for i := range out {
		if out[i].InternalParentID == "" || out[i].ParentID != out[i].InternalParentID {
			continue
		}
		out[i].ParentID = phraseOf[out[i].InternalParentID]
	}
	return out
}

// backfillContextUsed enriches sessions that have NULL context_used in
// the DB with values from the workspace CRD status (which carries fresh
// per-session ContextUsed from agentd's statusz, reported every ~60s by
// the controller).
//
// The session_index DB is populated by live SSE events
// (the usage bridge's MESSAGE_END cost persistence). When the API
// pod restarts (deploy, crash), the SSE tracker reconnects but events
// during the downtime are missed — leaving context_used NULL for any
// session whose last LLM step completed before the reconnection.
//
// This merge heals those gaps at read time. It only fetches the CRD
// when at least one session has NULL context_used, and persists the
// backfilled values to the DB so subsequent calls skip the CRD fetch
// entirely (self-healing).
func (s *Service) backfillContextUsed(ctx context.Context, workspaceID string, sessions []types.SessionListItem) []types.SessionListItem {
	needsBackfill := false
	for i := range sessions {
		if sessions[i].ContextUsed == nil {
			needsBackfill = true
			break
		}
	}
	if !needsBackfill {
		return sessions
	}

	wsClient, err := s.workspaceCRDClient()
	if err != nil {
		s.logger.Warn("backfillContextUsed: failed to init workspace client",
			"error", err, "workspaceID", workspaceID)
		return sessions
	}
	crd, err := wsClient.Get(ctx, workspaceID, metav1.GetOptions{})
	if err != nil {
		s.logger.Warn("backfillContextUsed: failed to fetch workspace CRD",
			"error", err, "workspaceID", workspaceID)
		return sessions
	}

	ctxBySession := make(map[string]int64, len(crd.Status.Sessions))
	for _, ses := range crd.Status.Sessions {
		if ses.ContextUsed > 0 {
			ctxBySession[ses.ID] = ses.ContextUsed
		}
	}

	for i := range sessions {
		if sessions[i].ContextUsed == nil {
			// ctxBySession is keyed by the CRD's harness ids; the
			// list item's wire ID is the phrase post-#1756 — match on
			// InternalID or the heal never fires, needsBackfill stays
			// true, and the CRD is fetched on every session-list call.
			if v, ok := ctxBySession[sessions[i].InternalID]; ok {
				val := v
				sessions[i].ContextUsed = &val
				if uErr := s.sessionIndex.UpsertContextUsed(ctx, workspaceID, sessions[i].InternalID, v); uErr != nil {
					s.logger.Warn("backfillContextUsed: failed to persist backfilled value",
						"error", uErr, "workspaceID", workspaceID, "sessionID", sessions[i].InternalID)
				}
			}
		}
	}
	return sessions
}

func (s *Service) MarkSessionSeen(ctx context.Context, userID, workspaceID, sessionID string) error {
	if err := s.verifyOwner(ctx, userID, workspaceID); err != nil {
		return err
	}
	if s.sessionIndex == nil {
		return nil
	}
	// ID1: last-seen is an update-only registry observation — an
	// unknown or deleted id writes no row and answers 404.
	return deletedSessionNotFound(sessionID, s.sessionIndex.UpdateLastSeen(ctx, workspaceID, sessionID))
}

// deletedSessionNotFound maps the registry's observation refusals to a
// 404: a session that was deleted (S4 tombstone) or that the registry
// has no row for (ID1: observations never mint) is not found, and a /seen
// or /title on it must neither mint a row nor read as a server fault.
func deletedSessionNotFound(sessionID string, err error) error {
	if errors.Is(err, types.ErrSessionTombstoned) || errors.Is(err, types.ErrSessionUnknown) {
		return apierrors.NewNotFoundError("session", sessionID, err)
	}
	return err
}

// SetSessionArchived flips the platform-level archived marker (#1627):
// archived sessions are read-only at the API proxy layer (chat sends
// rejected, history viewable) and unarchiving restores chat instantly.
// The agent itself is untouched. Unlike the seen/rename no-ops, a nil
// session index is an ERROR here — the caller relies on the state
// transition for enforcement, and a silent no-op would report success
// while sends keep flowing.
func (s *Service) SetSessionArchived(ctx context.Context, userID, workspaceID, sessionID string, archived bool) error {
	if err := s.verifyOwner(ctx, userID, workspaceID); err != nil {
		return err
	}
	if s.sessionIndex == nil {
		return apierrors.NewInternalError("session index unavailable", nil)
	}
	return s.sessionIndex.SetArchived(ctx, workspaceID, sessionID, archived)
}

// RenameWorkspace updates the name of a workspace.
func (s *Service) RenameWorkspace(ctx context.Context, userID, workspaceID, name string) error {
	if err := s.verifyOwner(ctx, userID, workspaceID); err != nil {
		return err
	}
	return s.dbService.UpdateWorkspace(ctx, workspaceID, types.WorkspaceUpdates{Name: &name})
}

// SetDevPreview toggles spec.networkAccess.devPreview on the workspace CRD
// (Epic 66). The opt-in flag is read by the dev-preview handler on every
// request, and the new state is pushed live to the running pod's agentd
// (#1617) so the in-pod tools (feature_status, dev_preview_url) report it
// without a pod recreate. The push is latency-only: the CRD is the source
// of truth, and a pod (re)build re-projects the env from it.
func (s *Service) SetDevPreview(ctx context.Context, userID, workspaceID string, enabled bool) error {
	if err := s.verifyOwner(ctx, userID, workspaceID); err != nil {
		return err
	}
	wsClient, err := s.workspaceCRDClient()
	if err != nil {
		return apierrors.NewInternalError("workspace_client_failed", err)
	}
	crd, err := wsClient.Get(ctx, workspaceID, metav1.GetOptions{})
	if err != nil {
		return apierrors.NewInternalError("workspace_get_failed", err)
	}
	if crd.Spec.NetworkAccess == nil {
		crd.Spec.NetworkAccess = &v1.WorkspaceNetworkAccess{}
	}
	crd.Spec.NetworkAccess.DevPreview = enabled
	if _, err := wsClient.Update(ctx, crd); err != nil {
		if k8serrors.IsConflict(err) {
			return apierrors.NewConflictError("workspace", workspaceID, err)
		}
		return apierrors.NewInternalError("workspace_update_failed", err)
	}
	if s.devPreviewPusher != nil {
		if err := s.devPreviewPusher.PushDevPreviewState(ctx, userID, workspaceID, enabled); err != nil {
			if s.logger != nil {
				s.logger.Warn("dev preview live push failed; CRD updated, in-pod tools converge on next pod build",
					"workspaceID", workspaceID, "error", err.Error())
			}
		}
	}
	return nil
}

// RenameSession updates the title of a session in the session index.
func (s *Service) RenameSession(ctx context.Context, userID, workspaceID, sessionID, title string) error {
	if err := s.verifyOwner(ctx, userID, workspaceID); err != nil {
		return err
	}
	if s.sessionIndex == nil {
		return nil
	}
	// ID1: a rename is an update-only registry observation — an
	// unknown or deleted id writes no row and answers 404.
	return deletedSessionNotFound(sessionID, s.sessionIndex.UpsertTitle(ctx, workspaceID, sessionID, title))
}

func credStateFromConditions(conditions []v1.WorkspaceCondition) types.CredentialStateResult {
	for _, c := range conditions {
		if c.Type == v1.WorkspaceConditionCredentialsAvailable {
			return types.CredentialStateResult{
				Available: c.Status == "True",
				Reason:    c.Reason,
				Message:   c.Message,
			}
		}
	}
	return types.CredentialStateResult{Available: false, Reason: "NotChecked"}
}

var connectedRe = regexp.MustCompile(`connected=\[([^\]]*)\]`)

// versionRe deliberately excludes ";" so appended condition suffixes
// ("... version=1.18.10; warnings: ...") do not leak into the captured
// version (review of PR #909: `\S+` greedily captured "1.18.10;").
var versionRe = regexp.MustCompile(`version=([^\s;]+)`)
var configuredRe = regexp.MustCompile(`configured=(\d+)`)

// warningsRe extracts the warning suffix appended by the controller's
// appendAgentWarnings: "<base>; warnings: w1; w2". Warning copy must not
// contain semicolons (pinned by the agentd-side renderer contract).
var warningsRe = regexp.MustCompile(`; warnings: (.+)$`)

func agentHealthFromConditions(conditions []v1.WorkspaceCondition, lastCheckAt *metav1.Time) types.AgentHealthResult {
	for _, c := range conditions {
		if c.Type == v1.WorkspaceConditionAgentHealthy {
			status := "Unknown"
			switch c.Status {
			case "True":
				status = "Healthy"
			case "False":
				switch c.Reason {
				case v1.ReasonAgentUnhealthy, v1.ReasonHealthCheckFailed:
					status = "Unhealthy"
				default:
					status = "Degraded"
				}
			}
			result := types.AgentHealthResult{
				Status:  status,
				Message: c.Message,
			}
			if m := connectedRe.FindStringSubmatch(c.Message); len(m) > 1 && m[1] != "" {
				parts := strings.Split(m[1], " ")
				result.Connected = make([]string, 0, len(parts))
				for _, p := range parts {
					if p != "" {
						result.Connected = append(result.Connected, p)
					}
				}
			}
			if m := versionRe.FindStringSubmatch(c.Message); len(m) > 1 {
				result.AgentVersion = m[1]
			}
			if m := configuredRe.FindStringSubmatch(c.Message); len(m) > 1 {
				_, _ = fmt.Sscanf(m[1], "%d", &result.ProvidersConfigured)
			}
			if m := warningsRe.FindStringSubmatch(c.Message); len(m) > 1 {
				result.Warnings = strings.Split(m[1], "; ")
			}
			if lastCheckAt != nil {
				result.LastCheckedAt = lastCheckAt.Format(time.RFC3339)
			}
			return result
		}
	}
	return types.AgentHealthResult{Status: "Unknown"}
}

// supervisorFromCRD maps the CRD's agentSupervisor block (#1760) into
// the DTO; nil CRD block → nil DTO field (omitted on the wire).
func supervisorFromCRD(s *v1.AgentSupervisorStatus) *types.SupervisorStatusResult {
	if s == nil {
		return nil
	}
	out := &types.SupervisorStatusResult{
		AgentRestarts:         int(s.AgentRestarts),
		SuppressedRestarts:    int(s.SuppressedRestarts),
		LastSuppressedVerdict: s.LastSuppressedVerdict,
	}
	if s.LastAgentRestart != nil {
		ev := &types.AgentRestartEventResult{
			Reason:    s.LastAgentRestart.Reason,
			Verdict:   s.LastAgentRestart.Verdict,
			LastError: s.LastAgentRestart.LastError,
		}
		if s.LastAgentRestart.At != nil {
			ev.At = s.LastAgentRestart.At.Time
		}
		out.LastAgentRestart = ev
	}
	return out
}

// --- Epic 10: Secret injection helpers ---

type sessionIDCtxKey struct{}

var sessionIDContextKey = sessionIDCtxKey{}

// ContextWithSessionID adds the session ID to context for secret injection during activation.
func ContextWithSessionID(ctx context.Context, sessionID string) context.Context {
	return context.WithValue(ctx, sessionIDContextKey, sessionID)
}
