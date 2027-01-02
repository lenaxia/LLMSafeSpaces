// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package app

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/gin-gonic/gin"
	"github.com/go-redis/redis/v8"
	"github.com/jackc/pgx/v5/pgxpool"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/lenaxia/llmsafespaces/api/internal/config"
	"github.com/lenaxia/llmsafespaces/api/internal/handlers"
	"github.com/lenaxia/llmsafespaces/api/internal/imagefactory"
	"github.com/lenaxia/llmsafespaces/api/internal/imagefactory/buildsvc"
	apiinterfaces "github.com/lenaxia/llmsafespaces/api/internal/interfaces"
	"github.com/lenaxia/llmsafespaces/api/internal/logger"
	"github.com/lenaxia/llmsafespaces/api/internal/middleware"
	"github.com/lenaxia/llmsafespaces/api/internal/server"
	"github.com/lenaxia/llmsafespaces/api/internal/services"
	"github.com/lenaxia/llmsafespaces/api/internal/services/agentpush"
	"github.com/lenaxia/llmsafespaces/api/internal/services/asknotify"
	"github.com/lenaxia/llmsafespaces/api/internal/services/auth"
	"github.com/lenaxia/llmsafespaces/api/internal/services/boardsubwake"
	"github.com/lenaxia/llmsafespaces/api/internal/services/cache"
	"github.com/lenaxia/llmsafespaces/api/internal/services/canary"
	"github.com/lenaxia/llmsafespaces/api/internal/services/configplanesvc"
	"github.com/lenaxia/llmsafespaces/api/internal/services/database"
	emailsvc "github.com/lenaxia/llmsafespaces/api/internal/services/email"
	"github.com/lenaxia/llmsafespaces/api/internal/services/health"
	"github.com/lenaxia/llmsafespaces/api/internal/services/inbox"
	"github.com/lenaxia/llmsafespaces/api/internal/services/keyrewrap"
	"github.com/lenaxia/llmsafespaces/api/internal/services/metering"
	"github.com/lenaxia/llmsafespaces/api/internal/services/metrics"
	"github.com/lenaxia/llmsafespaces/api/internal/services/orchestrator"
	"github.com/lenaxia/llmsafespaces/api/internal/services/outbox"
	"github.com/lenaxia/llmsafespaces/api/internal/services/passkey"
	"github.com/lenaxia/llmsafespaces/api/internal/services/policy"
	"github.com/lenaxia/llmsafespaces/api/internal/services/prompt"
	"github.com/lenaxia/llmsafespaces/api/internal/services/readinessbeat"
	"github.com/lenaxia/llmsafespaces/api/internal/services/role"
	"github.com/lenaxia/llmsafespaces/api/internal/services/secretsreconcile"
	"github.com/lenaxia/llmsafespaces/api/internal/services/sessionalerts"
	"github.com/lenaxia/llmsafespaces/api/internal/services/sessionindex"
	"github.com/lenaxia/llmsafespaces/api/internal/services/sso"
	"github.com/lenaxia/llmsafespaces/api/internal/services/usagestream"
	"github.com/lenaxia/llmsafespaces/api/internal/services/workspace"
	"github.com/lenaxia/llmsafespaces/api/internal/services/wsstate"
	apiwf "github.com/lenaxia/llmsafespaces/api/internal/workflows"
	abiclient "github.com/lenaxia/llmsafespaces/pkg/abi/abiclient"
	"github.com/lenaxia/llmsafespaces/pkg/agent"
	agentoc "github.com/lenaxia/llmsafespaces/pkg/agent/opencode"
	agentpi "github.com/lenaxia/llmsafespaces/pkg/agent/pi"
	"github.com/lenaxia/llmsafespaces/pkg/agent/systemnotices"
	"github.com/lenaxia/llmsafespaces/pkg/agentd"
	apisv1 "github.com/lenaxia/llmsafespaces/pkg/apis/llmsafespaces/v1"
	"github.com/lenaxia/llmsafespaces/pkg/billing"
	"github.com/lenaxia/llmsafespaces/pkg/board"
	emailpkg "github.com/lenaxia/llmsafespaces/pkg/email"
	pkginterfaces "github.com/lenaxia/llmsafespaces/pkg/interfaces"
	"github.com/lenaxia/llmsafespaces/pkg/kubernetes"
	"github.com/lenaxia/llmsafespaces/pkg/secrets"
	"github.com/lenaxia/llmsafespaces/pkg/settings"
	"github.com/lenaxia/llmsafespaces/pkg/types"
	"github.com/lenaxia/llmsafespaces/pkg/workflows"
)

type App struct {
	config                *config.Config
	logger                *logger.Logger
	router                *gin.Engine
	server                *http.Server
	k8sClient             *kubernetes.Client
	services              *services.Services
	proxyHandler          *handlers.ProxyHandler
	agentReloadHandler    *handlers.AgentReloadHandler
	bulkReloadHandler     *handlers.BulkReloadHandler
	sessionIndexSvc       *sessionindex.Service
	sessionAlertsSvc      *sessionalerts.Service
	instanceSettings      *settings.InstanceService
	userSettings          *settings.UserService
	asyncAudit            *secrets.AsyncAuditLogger // nil if pgxpool path not used
	secretsPool           *pgxpool.Pool             // pgx pool for secrets store; closed on shutdown
	dekCacheClient        *redis.Client             // redis client for DEK cache; closed on shutdown
	healthChecker         *health.Checker           // periodic dependency probe; nil only in degraded test setups
	pendingOrgCleaner     *handlers.PendingOrgCleaner
	jwtSessionJanitor     *secrets.JWTSessionJanitor // Epic 56: prunes expired jwt_sessions rows
	secretsReconcile      *secretsreconcile.Service  // US-70.3: level-triggered secrets-delivery reconcile loop
	configPlane           *configplanesvc.FanOut     // story CF1: the single config-change notify fan-out; Run drains it
	agentPusher           *agentpush.Service         // US-70.3 M2: shared notifier; Stop() cancels pending deferred 429 retries on shutdown
	keyRewrapSvc          *keyrewrap.Service         // US-70.4: login-independent user_keys re-wrap reconciler
	wfReconciler          *apiwf.Reconciler          // Epic 64: workflow run executor
	wfScheduler           *apiwf.Scheduler           // Epic 64: cron trigger scheduler
	boardReconciler       *board.Reconciler          // #1698: task-board convergence sweep (Lane 1: dark-runs with zero projects)
	imageBuildReconciler  *buildsvc.Reconciler       // image-factory design §3.5: in-flight build poller / deadline owner
	imageFactorySel       imageFactorySelection      // image-factory design §3.6: the selected build provider
	boardPresenceWatchdog *boardPresenceWatchdog     // design 0073 lane 1: the presence publisher's health arm (channel-down + ceiling)
	boardModelProbe       *boardModelProbe           // 2026-12-13 incident: the workspace model health probe (default_model line)
	boardPool             *pgxpool.Pool              // #1698: pgx pool for the board engine; closed on shutdown
	// The publisher-chain install pieces (the D6 wake's round-2 wiring
	// fix): New() evaluates BoardEventPublisher BEFORE proxyHandler.Start()
	// mounts the SSE broker — nil — so the construction-time install
	// skipped; Run() re-installs post-Start through these fields.
	boardSvc              *board.Service
	boardSubWakeStore     *boardsubwake.Service
	boardSubRegistry      *board.SubscriptionStore
	boardSubRedis         *redis.Client
	boardGenerationStore  *board.GenerationStore
	boardSessionHungStore *board.SessionHungStore
	canarySvc             *canary.Service     // epic-71 / 0c: metrics-only canary probe runner; nil when the knob is off
	readinessBeat         *readinessbeat.Beat // 2027-01-02 incident: CloudWatch readiness heartbeat; nil when the knob is off
	invitationsHandler    *handlers.InvitationsHandler
	emailService          *emailsvc.Service
	emailHandler          *handlers.EmailHandler
	emailVerifyHandler    *handlers.EmailVerifyHandler
	shutdownCh            chan struct{}
	ctx                   context.Context
	cancel                context.CancelFunc
}

// addTurnstileToCSP extends a Content-Security-Policy directive string
// with the Cloudflare Turnstile origin (challenges.cloudflare.com) in
// script-src and frame-src. Idempotent: if the origin is already
// present in a directive, the input is left unchanged.
//
// The Turnstile widget loads api.js from challenges.cloudflare.com and
// renders its challenge in an iframe on the same origin. Without both
// directives, the browser blocks the widget entirely; script-src fires
// onerror on the script tag, frame-src blocks the iframe. Users see a
// permanently-disabled submit button and no way to complete
// registration.
//
// If script-src or frame-src is absent, this function adds a new
// directive. When frame-src is absent it falls back to default-src, so
// we explicitly add frame-src rather than relying on that fallback.
//
// PR #501 review round 4 (2026-07-04) — the chart-side CSP annotation
// in frontend-ingress.yaml has an equivalent transformation for the
// nginx-ingress path. This function covers the API-level SecurityConfig
// used by the gin security middleware.
func addTurnstileToCSP(csp string) string {
	const origin = "https://challenges.cloudflare.com"
	// Split on ";", trim each directive, and extend/insert as needed.
	parts := strings.Split(csp, ";")
	var haveScript, haveFrame bool
	for i, p := range parts {
		trimmed := strings.TrimSpace(p)
		switch {
		case strings.HasPrefix(trimmed, "script-src"):
			haveScript = true
			if !strings.Contains(trimmed, origin) {
				parts[i] = " " + trimmed + " " + origin
			}
		case strings.HasPrefix(trimmed, "frame-src"):
			haveFrame = true
			if !strings.Contains(trimmed, origin) {
				parts[i] = " " + trimmed + " " + origin
			}
		}
	}
	if !haveScript {
		parts = append(parts, " script-src 'self' "+origin)
	}
	if !haveFrame {
		parts = append(parts, " frame-src 'self' "+origin)
	}
	return strings.Join(parts, ";")
}

// newEmailMailer resolves the configured email provider into an
// emailpkg.EmailProvider. Extracted from New to keep New under the funlen
// limit (worklog 0410). SES validation fails fast at boot.
func newEmailMailer(cfg *config.Config) (emailpkg.EmailProvider, error) {
	switch strings.ToLower(cfg.Email.Provider) {
	case "ses":
		if cfg.Email.FromAddress == "" || cfg.Email.BaseURL == "" {
			return nil, fmt.Errorf("email provider 'ses' requires fromAddress and baseUrl to be set")
		}
		awsCfg, err := awsconfig.LoadDefaultConfig(context.Background(),
			awsconfig.WithRegion(cfg.Email.SESRegion))
		if err != nil {
			return nil, fmt.Errorf("init aws config for ses: %w", err)
		}
		return emailpkg.NewSESProvider(awsCfg, cfg.Email.FromAddress), nil
	default:
		return &emailpkg.NoopProvider{}, nil
	}
}

//nolint:funlen,gocyclo // Sequential service initialization; decomposition would require a 20-field return struct with no clarity gain
func New(cfg *config.Config, log *logger.Logger) (*App, error) {
	ctx, cancel := context.WithCancel(context.Background())

	// validateMasterSecret is the very first check — before any infrastructure
	// is constructed. This ensures startup fails fast with a clear error rather
	// than a misleading K8s/DB error, and makes the enforcement unit-testable
	// without a live cluster (see TestApp_New_FailsWithoutMasterSecret).
	if err := validateMasterSecret(log); err != nil {
		cancel()
		return nil, err
	}

	// Image-factory provider selection (design §3.6) is also pure config
	// validation, so it runs before any infrastructure: an explicit but
	// unregistered or invalid imageFactory.provider fails boot here with
	// the registry's "registered: …" message.
	imageFactorySel, err := selectImageFactoryProvider(cfg, log)
	if err != nil {
		cancel()
		return nil, err
	}

	k8sClient, err := kubernetes.New(&cfg.Kubernetes, log)
	if err != nil {
		cancel()
		return nil, fmt.Errorf("failed to create Kubernetes client: %w", err)
	}

	// US-65.6-followup: register the agent runtime explicitly instead of
	// relying on init() side-effects.
	agentoc.Register()
	// S5 harness-selection plumbing: register the ADAPTER factories
	// (the registry seam the per-workspace router constructs through).
	// pi's runtime+factory import is the second harness the seam was
	// built for; the factories are cheap no-op registrations.
	agentoc.RegisterAdapter()
	agentpi.Register()
	agentpi.RegisterAdapter()

	svc, err := services.New(cfg, log, k8sClient)
	if err != nil {
		cancel()
		return nil, fmt.Errorf("failed to initialize services: %w", err)
	}

	// #828 final batch: the resolver host is constructed FIRST so the
	// Agent Adapter can be built over it and passed to the handler ctor
	// as a required parameter — one shared password cache + invalidation
	// for both the handler and the adapter (SetStateStore swaps forward
	// into the host).
	resolverHost := handlers.NewResolverHost(k8sClient, cfg.Kubernetes.Namespace)
	//
	// V2 delivery (design 0052, OPENCODE_V2_DELIVERY=1): routes outbox
	// delivery through the V2 admit-and-return prompt endpoint and
	// history reads/verification through the V2 store. The flag pairs
	// the adapter option with proxyHandler.SetV2Delivery below — the
	// two MUST move together (delivery and verification must agree on
	// the store). Off by default; requires opencode ≥ 1.18.15 (the
	// V2 queue-drain fixes — the runtime pin's floor).
	v2Delivery := strings.EqualFold(os.Getenv("OPENCODE_V2_DELIVERY"), "1") || strings.EqualFold(os.Getenv("OPENCODE_V2_DELIVERY"), "true")
	// Epic 69 US-69.8 (design 0055 M4): the authority flag gates the
	// outbox's terminus switch to the agentd delivery ledger. Illegal
	// combination (authority on, V2 off) is a BOOT ERROR — a dual
	// delivery regime is not maintained (D4).
	stateAuthority := strings.EqualFold(os.Getenv("AGENTD_STATE_AUTHORITY"), "1") || strings.EqualFold(os.Getenv("AGENTD_STATE_AUTHORITY"), "true")
	if err := handlers.ValidateDeliveryFlags(stateAuthority, v2Delivery); err != nil {
		log.Error("FATAL: delivery flag matrix violation", err)
		os.Exit(1)
	}
	// S5 harness-selection plumbing: the Adapter is constructed
	// PER-WORKSPACE from the CRD via the registry — the HarnessRouter
	// resolves spec.harness on each call and dispatches to the
	// harness's factory-built adapter. The opencode factory returns
	// the SHARED dispatching adapter (#2276: the pre-incident wrap in
	// NewAdapterV1 hardwired the V1 store and 502'd every 2.x pod's
	// history) — one construction per harness type, generation
	// resolved per pod at each resolve; the router is a pure
	// delegator.
	harnessRouter, err := agent.NewHarnessRouter(agent.HarnessRouterConfig{
		Default: agent.AgentTypeOpenCode,
		Lookup:  resolverHost.GetWorkspaceHarness,
		Deps: agent.AdapterFactoryDeps{
			PasswordResolver: resolverHost.GetPassword,
			PodResolver:      resolverHost,
			Logger:           log.ZapLogger(),
		},
		Logger: log.ZapLogger(),
	})
	if err != nil {
		cancel()
		return nil, fmt.Errorf("failed to construct harness router: %w", err)
	}
	agentAdapter := agent.Adapter(harnessRouter)

	// #944: system-notice injection at the Adapter seam — the ONE point
	// every entrypoint (HTTP chat, MCP, SDK) shares. The disk-pressure
	// nudge was twice orphaned by path migrations when it lived in the
	// proxy transport; wrapping here covers all of them forever.
	proxyHandler, err := handlers.NewProxyHandler(k8sClient, log, cfg.Kubernetes.Namespace, nil,
		systemnotices.Wrap(agentAdapter, &crdDiskUsage{
			k8s:       k8sClient,
			namespace: cfg.Kubernetes.Namespace,
		}))
	if err != nil {
		cancel()
		return nil, fmt.Errorf("failed to create proxy handler: %w", err)
	}
	proxyHandler.SetResolverHost(resolverHost)

	// Resolve subagent (subtask) sessions back to their root user-visible
	// session, so permission/question events from child sessions bubble up
	// to the chat view of the active parent session.
	proxyHandler.EnableSessionParentResolution()

	// Wire session index so sessions are tracked and listable.
	sessionIndexSvc := sessionindex.New(svc.Database, log)
	if wsSvc, ok := svc.Workspace.(*workspace.Service); ok {
		wsSvc.SetSessionIndex(sessionIndexSvc)
		wsSvc.SetSessionRefs(svc.Database)
		// Bind-once harness (owner ruling 2026-11-16): the harness
		// router backs EnsureSession's pi arm (first-session creates
		// on a pi-bound workspace dial the pod's bridge through the
		// adapter; the opencode arm keeps its raw pod path).
		wsSvc.SetAgentAdapter(agentAdapter)
	}
	proxyHandler.SetSessionIndex(sessionIndexSvc)
	proxyHandler.SetSessionRefs(svc.Database)
	// Session anti-entropy ID1: observations never mint a row; an
	// observed id with no row is adopted only after this by-id harness
	// probe answers live (then Created with the harness's parent).
	sessionIndexSvc.SetAdopter(sessionindex.AdoptProbe(proxyHandler.SessionProbe()))

	// D6 (#998) finding 4: persist hung-session escalations so alerts
	// survive SSE disconnects and remain queryable (GET /workspaces/:id/alerts).
	sessionAlertsSvc := sessionalerts.New(svc.Database, log)
	proxyHandler.SetSessionAlerts(sessionAlertsSvc)

	// Design 0076 (board-entity subscriptions): the wake outbox store
	// and the shared Redis client for the flip latches — declared
	// before the cache block that constructs them; the matcher and the
	// wake worker wire inside the board block below.
	var boardSubWakeStore *boardsubwake.Service
	var boardSubRedis *redis.Client
	// The publisher-chain install pieces (the D6 wake's round-2 wiring
	// fix) — function-level so New()'s struct literal can reach them and
	// Run()'s post-Start re-install can consult the same instances:
	// New() evaluates BoardEventPublisher BEFORE proxyHandler.Start()
	// mounts the SSE broker (nil — the construction-time install
	// skips); Run() re-installs post-Start.
	var boardSvc *board.Service
	var boardSubRegistry *board.SubscriptionStore
	var boardGenerationStore *board.GenerationStore
	var boardSessionHungStore *board.SessionHungStore
	// #2152 (the ask-notification outbox): declared before the cache
	// block that constructs it (Redis-side, the inbox's construction);
	// the delivery worker wires after the board block.
	var askNotifyStore *asknotify.Service

	if cacheSvc, ok := svc.Cache.(*cache.Service); ok {
		if v2Delivery {
			proxyHandler.SetV2Delivery(true)
		}
		// Epic 69 US-69.8: the terminus switch — when the authority flag
		// is on, the outbox delivers via the agentd ledger (POST/poll,
		// D1-B); the text-scan oracle path is bypassed entirely.
		if stateAuthority {
			proxyHandler.SetAgentdTerminus(true)
		}

		// US-45.2..US-45.8: swap the in-memory state store for a Redis-backed
		// one so multi-replica deployments share all per-workspace state
		// (active sessions, deleted tombstones, password cache, workspace
		// config, prior phase, parent backfill).
		redisStateStore := wsstate.NewRedisStoreWithLogger(
			cacheSvc.GetClient(),
			wsstate.DefaultActiveSessTTL,
			log.With("component", "wsstate"),
		)
		proxyHandler.SetStateStore(redisStateStore)

		// D3 (design 0050 §D3, #907): the durable-prompt outbox — same
		// Valkey instance (AOF-persisted); accepts survive client
		// disconnects and API restarts.
		proxyHandler.SetOutbox(outbox.New(cacheSvc.GetClient()))

		// #1313 (epic-71 / 3a): the unanswered-question inbox — the
		// outbox's sibling for inbound asks; Redis-side so records
		// survive workspace suspension.
		proxyHandler.SetInboxStore(inbox.New(cacheSvc.GetClient()))
		// Design 0076 §7: the board-subscription wake outbox (the
		// #2152 asknotify pattern, pattern-not-import) — one Redis HASH
		// per workspace, Lua single-insert mint deduped on
		// {subscriber}:{eventID} across all statuses; delivered
		// at-least-once by the wake worker (wired after the board
		// block, which needs the pool + the V1 sender).
		boardSubWakeStore = boardsubwake.New(cacheSvc.GetClient())
		boardSubRedis = cacheSvc.GetClient()
		// #2152 (the ask-notification outbox): the durable record every
		// ask mints — delivered at-least-once per channel by the
		// ask-notify worker (wired after the board block), acked by the
		// browser leg, cleared on resolution, expired loudly.
		askNotifyStore = asknotify.New(cacheSvc.GetClient())
		proxyHandler.SetAskNotifyStore(askNotifyStore)
		if v2Delivery {
			// Design 0052: admission-scale delivery windows. The V1
			// sync send blocks turn-to-completion (hence 10-minute
			// bounds); the V2 admit-and-return POST completes in
			// milliseconds, so the bounds shrink to admission scale —
			// but the delivery attempt ALSO carries the #1119
			// promotion-await loop, whose window must fit INSIDE the
			// budget with margin for the admission POST, the final
			// verify poll, and bookkeeping. First live traffic
			// (2026-08-29) showed the hazard of budget == window: the
			// detached ctx expires mid-loop and surfaces as
			// "ambiguous: context deadline exceeded" instead of the
			// promotion-window ambiguity. Set once here, before
			// Start() spawns the worker.
			outbox.DeliveryTimeout = handlers.V2PromotionAwaitBudget() + 20*time.Second
			outbox.LockTTL = 2 * time.Minute
		}
	} else {
		// M4 (worklog 371): surface the silent fallback to InMemoryStore.
		// Without this warning, a future refactor that wraps the cache
		// service (so the *cache.Service type assertion fails) silently
		// reintroduces multi-replica drift: each replica keeps its own
		// activeSess / deletedSessions / pwCache, and the 2026-06-16
		// stuck-session incident class returns. Single-replica dev/test
		// deployments intentionally hit this path and can ignore the warning.
		log.Warn("Redis cache service unavailable — ProxyHandler is using InMemoryStore. Multi-replica deployments will NOT share per-workspace state (active sessions, tombstones, password cache). This is expected for single-replica dev/test; investigate in production.")
	}

	if svc.Metering != nil {
		proxyHandler.SetMeteringService(svc.Metering)
		if concrete, ok := svc.Metering.(*metering.Service); ok {
			concrete.SetDatabaseService(svc.Database)
			concrete.SetActivePhasesChecker(proxyHandler.GetAllKnownPhases)
		}
	}

	// Initialize settings services (backed by the same DB service).
	dbSvc := svc.Database.(*database.Service)

	// tsk-junior-henna-wounds: the workspace orchestrator pointer. The
	// proxy wires its harness provisioner and prober; every automatic
	// delete (DeleteSessionAuthorized) and the board archiver consult the
	// guard. IsOrchestrator fails closed (an unreadable pointer skips).
	if dbSvc.DB != nil {
		orchestratorSvc := orchestrator.New(&orchestrator.Store{DB: dbSvc.DB}, nil, nil)
		proxyHandler.SetOrchestrator(orchestratorSvc)
		apiwf.SetProtectedSessionGuard(orchestratorSvc.IsOrchestrator)
	}

	instanceSettings := settings.NewInstanceService(dbSvc, log)
	userSettings := settings.NewUserService(dbSvc, log)

	// US-49.2 / settings audit S6 (F13): email delivery is Helm-only — the
	// mailer (newEmailMailer) and every link builder read cfg.Email and
	// nothing else. The email.* instance settings are statically ReadOnly
	// projections of it, pinned here on EVERY boot (empty values = not
	// configured; the admin UI says so). PUT attempts return 409.
	instanceSettings.SetHelmOverrides(map[string]any{
		"email.provider":    cfg.Email.Provider,
		"email.sesRegion":   cfg.Email.SESRegion,
		"email.fromAddress": cfg.Email.FromAddress,
		"email.baseUrl":     cfg.Email.BaseURL,
	})

	// workspace.defaultStorageClass is infrastructure policy (settings
	// audit S5): a non-empty Helm value pins the setting read-only (PUT
	// 409) AND is enforced on create — a differing request-body
	// storageClass is a 422 (workspace_service.go), and the chart renders
	// webhooks.allowedStorageClassNames to the pin when unset. An unpinned
	// value stays admin-mutable but is checked at save time against the
	// cluster (non-existent StorageClass → 422).
	configureStorageClassPolicy(instanceSettings, cfg.Workspace.DefaultStorageClass, k8sClient.Clientset())

	// S8 (settings audit F22): the upload cap + stream timeout are the
	// instance settings uploads.maxBytes / uploads.timeoutMs, read per
	// upload request (and forwarded to agentd on the hop).
	proxyHandler.SetUploadSettings(instanceSettings)

	// Explicit workspace limits: the cluster caps (Helm
	// webhooks.maxWorkspace*) bound the resource defaults at save time,
	// so an admin cannot save a default that makes every create fail.
	instanceSettings.SetResourceCaps(settings.ResourceCaps{
		MaxCPUMillicores: cfg.Workspace.MaxCPUMillicores,
		MaxMemoryMi:      cfg.Workspace.MaxMemoryMi,
	})

	// Inject instance settings into workspace service for enforcement.
	if wsSvc, ok := svc.Workspace.(*workspace.Service); ok {
		wsSvc.SetInstanceSettings(instanceSettings)
		// 2026-12-27 e845e1d1: refuse at create/refresh a spec the
		// namespace LimitRange would refuse at pod create.
		if cs := k8sClient.Clientset(); cs != nil {
			wsSvc.SetLimitRangeLister(workspace.ClientsetLimitRangeLister(cs))
			// 2026-12-27 57d76dfa: never offer, enable, or bind a harness
			// the controller reports it cannot build.
			wsSvc.SetHarnessBuildabilityReader(workspace.ClientsetHarnessBuildabilityReader(cs))
		}
		instanceSettings.SetValueValidator(settings.KeyHarnessEnabled.Name(), wsSvc.HarnessEnabledValidator())
	}

	// Wire version sync: whenever the watcher observes a workspace becoming
	// Active with a new imageTag, persist it to the DB immediately. This
	// replaces the lazy side-effect in GetWorkspaceStatus which only updated
	// the DB when the status endpoint was polled for that specific workspace.
	proxyHandler.SetVersionSyncCallback(func(workspaceID, imageTag, agentVersion string) {
		dbSvc.SyncWorkspaceVersionInfo(context.Background(), workspaceID, imageTag, agentVersion)
	})

	// Create settings handler for API routes.
	settingsHandler := handlers.NewSettingsHandler(instanceSettings, userSettings)

	// Wire secret management (Epic 10).
	var secretsHandler *handlers.SecretsHandler
	var secretsReconcileSvc *secretsreconcile.Service
	// Story CF1: the config plane's single notify (every config writer's
	// configplane.Changed) and its manifest builder. Constructed with the
	// pusher below; the builder is installed once the prompt and role
	// stores exist.
	var configPlaneFanOut *configplanesvc.FanOut
	var configPlaneSecrets configplanesvc.SecretRows
	var agentPusherSvc *agentpush.Service
	// Timezone setting updates push the user's zone to the user's active
	// workspace pods (the SSE-connect push is the re-delivery path; this
	// catches mid-session changes). agentPusherSvc is populated later in
	// startup — the closure reads it at call time.
	settingsHandler.SetTimezonePushHook(func(ctx context.Context, userID, tz string) {
		fanOutTimezonePush(ctx, agentPusherSvc, svc.Workspace, log, userID, tz)
	})
	var modelsHandler *handlers.ModelsHandler
	var workspaceEnvHandler *handlers.WorkspaceEnvHandler
	var unlockDEKHandler *handlers.UnlockDEKHandler
	var adminProvCredHandler *handlers.AdminProviderCredentialsHandler
	var bedrockStatusHandler *handlers.BedrockStatusHandler
	var userProvCredHandler *handlers.UserProviderCredentialsHandler
	var imageFactoryHandler *handlers.ImageFactoryHandler
	var imageFactoryAdminHandler *handlers.ImageFactoryAdminHandler
	var adminMcpHandler *handlers.MCPServersHandler
	var orgMcpHandler *handlers.MCPServersHandler
	var userMcpHandler *handlers.MCPServersHandler
	// Epic 64: workflow + trigger handlers
	var userWorkflowsHandler *handlers.WorkflowsHandler
	var orgWorkflowsHandler *handlers.WorkflowsHandler
	var userTriggersHandler *handlers.TriggersHandler
	var orgTriggersHandler *handlers.TriggersHandler
	var webhookReceiverHandler *handlers.WebhookReceiverHandler
	var wfReconciler *apiwf.Reconciler
	var wfScheduler *apiwf.Scheduler
	var engineLogger *apiwf.AppEngineLogger
	// mcpPushAdapter is assigned after agentPusher is constructed; used by
	// all three MCP handler scopes for live reload after bind.
	var mcpPushAdapter func(ctx context.Context, userID, workspaceID string) error
	var orgsHandler *handlers.OrgsHandler
	var orgCredsHandler *handlers.OrgCredentialsHandler
	var pgOrgStore *database.PgOrgStore
	var pendingOrgCleaner *handlers.PendingOrgCleaner
	var invitationsHandler *handlers.InvitationsHandler
	var emailService *emailsvc.Service
	var emailHandler *handlers.EmailHandler
	var emailVerifyHandler *handlers.EmailVerifyHandler
	var passwordResetHandler *handlers.PasswordResetHandler
	var orgCredBinder *secrets.PgSecretStore
	var keyService *secrets.KeyService
	var jwtSessionJanitor *secrets.JWTSessionJanitor // populated when secrets are enabled; goroutine started below
	var keyRewrapSvc *keyrewrap.Service              // populated when secrets are enabled; goroutine started below
	var policySvc *policy.Service
	var policyHandler *handlers.PolicyHandler
	var promptSvc *prompt.Service
	var promptHandler *handlers.PromptHandler
	var roleSvc *role.Service
	var agentRoleHandler *handlers.AgentRoleHandler
	var internalLLMProvidersHandler *handlers.InternalLLMProvidersHandler
	var internalBoardPendingHandler *handlers.InternalBoardPendingHandler
	var auditHandler *handlers.AuditHandler
	var platformAdminHandler *handlers.PlatformAdminHandler
	var internalOrgStatusHandler *handlers.InternalOrgStatusHandler
	var podBootstrapHandler *handlers.PodBootstrapHandler
	var ssoHandler *handlers.SSOHandler
	var loginDiscoveryHandler *handlers.LoginDiscoveryHandler
	var passkeyHandler *handlers.PasskeyHandler
	var asyncAudit *secrets.AsyncAuditLogger         // populated when secrets are enabled; drained on Shutdown
	var secretsPool *pgxpool.Pool                    // closed on Shutdown
	var boardPool *pgxpool.Pool                      // closed on Shutdown (board engine)
	var boardReconciler *board.Reconciler            // started in Run
	var imageBuildReconciler *buildsvc.Reconciler    // image-factory build reconciler — started in Run
	var boardPresenceWatchdog *boardPresenceWatchdog // design 0073 lane 1 — started in Run
	var boardModelProbeInst *boardModelProbe         // the workspace model health probe — started in Run
	var boardRESTHandler *handlers.BoardHandler      // #1699: REST projection (nil = engine off → routes unregistered)
	var boardEngineSvc *board.Service                // #2152: the ask-notify worker's waiting-lines seam (nil = board off)
	var dekCacheClient *redis.Client                 // closed on Shutdown
	{
		// US-50.2: construct per-purpose RootKeyProviders before the earliest
		// consumer (the Redis DEK cache below). Each purpose yields an
		// independent HKDF-derived key; the provider wraps it for the
		// Encrypt/Decrypt interface.
		providerCredsProv := newPurposeProvider(cfg, log, "provider-credentials")
		orgCredsProv := newPurposeProvider(cfg, log, "org-credentials")

		// US-57.1 D7: fail-closed guard. When RootKeyProvider is explicitly
		// "aws-kms" and any per-purpose provider construction failed (nil),
		// refuse to boot BEFORE AuditedProvider wrapping (which always
		// returns non-nil, making post-wrap nil checks dead code caught by
		// nilness/staticcheck).
		if cfg.Security.RootKeyProvider == "aws-kms" || cfg.Security.RootKeyProvider == "gcp-kms" {
			if providerCredsProv == nil {
				cancel()
				return nil, errors.New("KMS root key provider enabled but providerCredentials provider failed to initialize — refusing to boot")
			}
			if orgCredsProv == nil {
				cancel()
				return nil, errors.New("KMS root key provider enabled but orgCredentials provider failed to initialize — refusing to boot")
			}
		}

		mk := dekMasterKey()
		if mk == nil {
			// Unreachable after validateMasterSecret passed — env var is
			// immutable for the process lifetime. Guards against future
			// refactors that move validateMasterSecret.
			cancel()
			return nil, errors.New("internal: dekMasterKey returned nil after validateMasterSecret passed")
		}
		dekCacheClient = redis.NewClient(&redis.Options{
			Addr:     fmt.Sprintf("%s:%d", cfg.Redis.Host, cfg.Redis.Port),
			Password: cfg.Redis.Password,
			DB:       cfg.Redis.DB,
		})
		// Attach the same metrics hook the primary cache service uses
		// so DEK-cache traffic also feeds the redis duration and error
		// metrics. Without this, traffic that goes exclusively through
		// the DEK cache (key unlock paths) is invisible on the
		// dashboard.
		dekCacheClient.AddHook(cache.NewMetricsHook())
		dekCache := secrets.NewRedisDEKCache(dekCacheClient, mk)

		// Create pgxpool for secret stores (same DB, separate pool for pgx native queries).
		// No password in the DSN: newDBPoolConfig installs the dbcred
		// hook that re-reads it for every new connection.
		var pgxErr error
		// Attach the same QueryTracer used by the *sql.DB pool so every
		// query issued by the secrets/keys/credentials pgx-native code
		// also feeds llmsafespaces_db_query_duration_seconds and
		// llmsafespaces_db_errors_total. Without this the secret-store
		// queries are invisible to the operational dashboard.
		var pgxCfg *pgxpool.Config
		pgxCfg, pgxErr = newDBPoolConfig(cfg, log, "secrets")
		if pgxErr == nil {
			secretsPool, pgxErr = pgxpool.NewWithConfig(context.Background(), pgxCfg)
		}

		var secretService *secrets.SecretService
		if pgxErr != nil {
			// Refusing to start is the only correct response: the
			// in-memory adapter fallback (dbSecretStoreAdapter,
			// dbKeyStoreAdapter) is racy, unbounded in audit log
			// growth, and loses every secret + key on restart. It
			// existed for dev-environment convenience but in any
			// shape resembling production it is silent data loss
			// disguised as graceful degradation. Tests use the
			// in-memory adapters directly via NewSecretService;
			// production must always have pgxpool.
			cancel()
			return nil, fmt.Errorf("create pgxpool for secrets store: %w (refusing to fall back to in-memory; the in-memory secret/key adapters lose data on restart and are not safe for any environment that handles real user secrets)", pgxErr)
		}
		pgStore := secrets.NewPgSecretStore(secretsPool)
		orgCredBinder = pgStore
		// Wrap the secret store in an async audit logger so audit
		// writes do not block the request goroutine. The wrapper is
		// itself a SecretStore (CRUD methods delegate; LogAudit goes
		// through a 4096-entry buffered channel). Operators see drop
		// counts via Stats() and Warn-level logs.
		asyncAudit = secrets.NewAsyncAuditLogger(pgStore, 4096, log)
		// US-50.12 / G50: wrap each RootKeyProvider with AuditedProvider so
		// every production Decrypt is attributed to secret_audit_log
		// (action "decrypt:<label>", user from context, key version, success).
		// MUST run after asyncAudit is constructed (line above) — placing it
		// earlier makes the wrap dead code. AuditedProvider satisfies
		// VersionedProvider (delegates ActiveVersion to the inner provider) so
		// the key_version column is still stamped correctly at encrypt time.
		// Encrypt is NOT logged — only Decrypt. See pkg/secrets/audited_provider.go.
		providerCredsProv = secrets.NewAuditedProvider(providerCredsProv, asyncAudit, "provider-credentials")
		orgCredsProv = secrets.NewAuditedProvider(orgCredsProv, asyncAudit, "org-credentials")
		keyService = secrets.NewKeyService(secrets.NewPgKeyStore(secretsPool), dekCache)
		keyService.SetLogger(log)
		// Epic 56: wire the durable jwt_sessions store so GetDEK can
		// rehydrate user DEKs after Valkey restart / LRU eviction.
		// Without this, every cache miss surfaces ErrDEKUnavailable
		// regardless of JWT validity — the production bug this epic
		// closes (see design/stories/epic-56-durable-dek-session).
		jwtSessionStore := secrets.NewPgJWTSessionStore(secretsPool)
		keyService.SetJWTSessionStore(jwtSessionStore)
		// Epic 56: prune expired jwt_sessions rows on a 60s cron so the
		// table stays bounded as login traffic accrues. Idempotent and
		// best-effort — see pkg/secrets/jwt_session_janitor.go.
		jwtSessionJanitor = secrets.NewJWTSessionJanitor(jwtSessionStore, 0, log)
		secretService = secrets.NewSecretService(keyService, asyncAudit)

		// Epic 72 / US-72.4 (design 0058 §4.5): relay-only token
		// emission. When the deployment flag reaches the API, the one
		// builder swaps raw provider keys for the controller-staged
		// relay tokens (handoff Secret in the workspace namespace).
		// Flag off (default): nil source, byte-identical legacy batches.
		// (installRelayTokenSource — extracted so the seam is tested.)
		installRelayTokenSource(secretService, cfg.RelayOnlyKeyDelivery.Enabled, cfg.RelayOnlyKeyDelivery.FallbackMode,
			&k8sWorkspaceGetterAdapter{client: k8sClient, namespace: cfg.Kubernetes.Namespace},
			k8sClient.Clientset())

		// M2-a: shared model cache between SecretsHandler (evicts on bind) and
		// ModelsHandler (reads on ListModels). One cache, two consumers.
		sharedModelCache := handlers.NewInMemoryModelCache()

		secretsHandler = handlers.NewSecretsHandler(secretService)
		secretsHandler.SetModelCache(sharedModelCache)
		// US-29.5: ModelsHandler extracted from SecretsHandler. AgentClient
		// is set later after proxyHandler is constructed (it depends on the
		// runtime password getter). Parser + cache are wired now so the
		// handler is functional for construction-time validation.
		modelsHandler = handlers.NewModelsHandler(nil) // agentClient wired below
		modelsHandler.SetModelCache(sharedModelCache)

		// Wire billing/metering metrics recorder.
		if metricsSvc, ok := svc.GetMetrics().(*metrics.Service); ok {
			modelsHandler.SetMetricsRecorder(metricsSvc)
		}
		// Epic 26: mark relay active when configured.
		if inferenceRelayURL := cfg.Server.InferenceRelayURL; inferenceRelayURL != "" {
			modelsHandler.SetRelayActive(true)
		}
		modelsHandler.SetLogger(log)
		modelsHandler.SetModelStore(dbSvc)
		// Wire the Bedrock invokable-model filter (this task, 2026-12-23,
		// follow-up to the allowed_models validation in policies.go):
		// drops a live catalog entry the IRSA role's IAM policy does not
		// actually permit invoking, e.g. the bare foundation-model ID
		// Bedrock lists alongside its invokable region-prefixed
		// inference-profile ID. See ModelsHandler.bedrockModels's doc
		// comment for the real incident this fixes.
		modelsHandler.SetBedrockModelSource(func() []string {
			return resolveBedrockInvokeModelIDs(log)
		})
		// US-29.4: WorkspaceEnvHandler owns the env-var endpoints.
		workspaceEnvHandler = handlers.NewWorkspaceEnvHandler(secretService)
		workspaceEnvHandler.SetLogger(log)
		adminProvCredHandler = handlers.NewAdminProviderCredentialsHandler(pgStore, providerCredsProv)
		adminProvCredHandler.SetAutoApplyStore(pgStore)
		userProvCredHandler = handlers.NewUserProviderCredentialsHandler(pgStore, pgStore, keyService, secrets.NewPgKeyStore(secretsPool))
		userProvCredHandler.SetCredentialStateWriter(dbSvc)

		// Epic 53: MCP server handlers. Admin/org use the same RootKeyProvider
		// as their credential counterparts (D3 — reuse existing crypto purposes).
		// User-scope uses the session DEK (zero-knowledge, D13), mirroring the
		// user provider-credential handler.
		adminMcpHandler = handlers.NewAdminMCPServersHandler(pgStore, providerCredsProv)
		// pgOrgStore is not yet initialized here (it's created in the org
		// init block below). Pass nil now; SetOrgChecker is called after
		// pgOrgStore is available. Without this deferred wiring, UserCreate
		// panics on h.orgChecker.GetUserOrgID (nil pointer).
		userMcpHandler = handlers.NewUserMCPServersHandler(pgStore, nil, keyService, secrets.NewPgKeyStore(secretsPool))

		// Wire governance + operational deps shared across all MCP scopes.
		for _, mh := range []*handlers.MCPServersHandler{adminMcpHandler, userMcpHandler} {
			mh.SetSettings(instanceSettings)
			mh.SetLogger(log)
		}
		// Audit + settings wiring deferred to after pgOrgStore init for
		// BOTH admin and user handlers (pgOrgStore is nil here — created
		// in the org init block below). The old calls at lines 483-484
		// were nil-wired and silently dropped all audit events.

		// Startup audit: remove MCP auto-apply rules/bindings outside their
		// server owner's scope (logs the counts).
		auditMCPAutoApplyScope(context.Background(), pgStore, log)

		// Seed the free-tier opencode credential (Epic 30 US-30.4).
		if err := ensureFreeTierCredential(context.Background(), pgStore, providerCredsProv, log); err != nil {
			log.Warn("free-tier credential seeding skipped", "error", err.Error())
		}

		// Reconcile the Bedrock-via-IRSA admin credential against the
		// credentials.bedrockEnabled instance setting (off by default —
		// bedrock-irsa-design-sketch.md §2/§4). instanceSettings is
		// already constructed above this point in New().
		if err := ensureBedrockCredential(context.Background(), pgStore, instanceSettings, providerCredsProv, log); err != nil {
			log.Warn("bedrock credential reconciliation skipped", "error", err.Error())
		}

		// Dedicated Bedrock-via-IRSA status surface (follow-up to
		// #2444 — "configurable via UX/API/MCP/SDK"; see
		// api/internal/handlers/bedrock_status.go for the design).
		// BEDROCK_INVOKE_ROLE_ARN is optional and empty by default —
		// today the role ARN reaches only the controller (as a
		// --bedrock-invoke-role-arn flag, per helm/values.yaml's
		// bedrock.invokeRoleArn comment); this env var lets the API
		// process report the same ARN when a deployment chooses to
		// also wire it here, without requiring that wiring to exist
		// for this handler to function.
		bedrockStatusHandler = handlers.NewBedrockStatusHandler(pgStore, instanceSettings, os.Getenv("BEDROCK_INVOKE_ROLE_ARN"))

		// Epic 64: Workflow + trigger handlers. The workflows.Store wraps the
		// secrets pgxpool (same connection pool, different table set).
		wfStore := workflows.NewStore(secretsPool)
		userWorkflowsHandler = handlers.NewUserWorkflowsHandler(wfStore, instanceSettings)
		orgWorkflowsHandler = handlers.NewOrgWorkflowsHandler(wfStore, instanceSettings)
		userTriggersHandler = handlers.NewUserTriggersHandler(wfStore, instanceSettings, providerCredsProv)
		orgTriggersHandler = handlers.NewOrgTriggersHandler(wfStore, instanceSettings, providerCredsProv)
		// 2026-10-30 live-fire (trigger 7df2f7d4): without a logger the
		// generic 500 arms (fetch/update/delete) discard the underlying
		// store error — five 500s over 8 minutes left zero diagnostic
		// trace. SetLogger is REQUIRED for diagnosability, same
		// discipline as podBootstrapHandler above.
		userTriggersHandler.SetLogger(log)
		orgTriggersHandler.SetLogger(log)
		// Parent-id contract checks (the opaque-500 class audit): the
		// same pool owns workspaces — the store's unscoped existence
		// primitive backs the target-workspace 400s on workflow create
		// and trigger create/update.
		userWorkflowsHandler.SetWorkspaceExistencer(wfStore)
		orgWorkflowsHandler.SetWorkspaceExistencer(wfStore)
		userTriggersHandler.SetWorkspaceExistencer(wfStore)
		orgTriggersHandler.SetWorkspaceExistencer(wfStore)
		// #1729: the targetWorkspaceId routine-target gate — the
		// workspace service's ResolveWorkspace + CheckOwnership pair
		// (creator or org admin on the target; 404 for ids that do not
		// exist). Same deferred-injection discipline; the concrete type
		// assertion is guaranteed by services.New today and the setter
		// stays nil-safe (a targetWorkspaceId create then fails closed
		// with 500 rather than skipping the ownership gate).
		if wsSvc, ok := svc.Workspace.(*workspace.Service); ok {
			userTriggersHandler.SetWorkspaceOwnershipAuthorizer(wsSvc)
			orgTriggersHandler.SetWorkspaceOwnershipAuthorizer(wsSvc)
			// Authz matrix finding (PR #2644): the same shared target
			// predicate gates workflow targetWorkspaceId create/update
			// and the manual-run workspaceId override.
			userWorkflowsHandler.SetWorkspaceOwnershipAuthorizer(wsSvc)
			orgWorkflowsHandler.SetWorkspaceOwnershipAuthorizer(wsSvc)
			// #1757: phrase-form targetWorkspaceId acceptance (the
			// database service resolves phrases to UUIDs).
			userTriggersHandler.SetWorkspacePhraseResolver(svc.Database)
			orgTriggersHandler.SetWorkspacePhraseResolver(svc.Database)
		} else {
			log.Error("automation cross-workspace wiring: workspace service is not the concrete type; targetWorkspaceId creates will fail closed",
				errors.New("svc.Workspace type assertion failed"))
		}
		webhookReceiverHandler = handlers.NewWebhookReceiverHandler(wfStore, providerCredsProv, 1<<20)
		// triggers.webhookRateLimitPerSec, read per delivery (settings
		// audit S6 — formerly a hard-coded 10/20).
		webhookReceiverHandler.SetRateChecker(svc.GetRateLimiter(), instanceSettings)

		// Epic 64: Construct the workflow engine (reconciler + scheduler).
		// Started as background goroutines in Start() — same pattern as
		// jwtSessionJanitor. The engine runs in the API server because it
		// needs PostgreSQL access (FOR UPDATE SKIP LOCKED), K8s API (workspace
		// activation), and HTTP to workspace pods (agentd dispatch).
		engineLogger = &apiwf.AppEngineLogger{
			LogFn: func(msg string, kv ...any) { log.Info(msg, kv...) },
			ErrFn: func(err error, msg string, kv ...any) { log.Error(msg, err, kv...) },
		}
		wfReconciler = &apiwf.Reconciler{
			Store:        wfStore,
			AgentdClient: newWorkflowAgentdExecutor(proxyHandler),
			Activator: &apiwf.K8sWorkspaceActivator{
				K8sClient: k8sClient,
				Namespace: cfg.Kubernetes.Namespace,
			},
			WorkspaceCreator: &appWorkspaceCreator{
				wsSvc:   svc.Workspace.(*workspace.Service),
				wfStore: wfStore,
			},
			Logger: engineLogger,
			// Settings audit S6: workflows.workspaceActivationTimeoutSec
			// and workflows.maxRunDurationSec, read per run.
			Settings: instanceSettings,
			// #1476 DAG adoption: the node-retry cleanup shares the
			// scheduler's authorized-delete wiring (password + default
			// mux port; the honest 204/502 route).
			PasswordProvider: proxyHandler,
			// #1882: a confirmed node-retry delete propagates the
			// platform-side teardown (tombstone + index row + SSE).
			SessionDelete: proxyHandler,
			// PR #2644 finding: the fire-time ownership backstop — a run
			// whose workspace its workflow's owner may not target fails
			// before activation (the write-time handlers' predicate).
			TargetAuthz: svc.Workspace.(*workspace.Service),
		}
		wfScheduler = &apiwf.Scheduler{
			Store: wfStore,
			Activator: &apiwf.K8sWorkspaceActivator{
				K8sClient: k8sClient,
				Namespace: cfg.Kubernetes.Namespace,
			},
			AgentdClient:     newWorkflowAgentdExecutor(proxyHandler),
			Logger:           engineLogger,
			PasswordProvider: proxyHandler,
			// Settings audit S6: workflows.workspaceActivationTimeoutSec,
			// read per routine fire.
			Settings: instanceSettings,
			// #1452: preserved routine sessions land in the sidebar's
			// session_index at fire completion — the routine path never
			// rides the adapter routes that otherwise populate it.
			SessionIndex: sessionIndexSvc,
			// #1882: every session delete the engine authorizes or
			// observes (agentd-reported ephemeral teardowns) converges
			// on the user route's teardown — no more ghost rows.
			SessionDelete: proxyHandler,
			// PR #2644 finding: the routine fire-time ownership backstop
			// (cron + webhook drain both converge on executeRoutine).
			TargetAuthz: svc.Workspace.(*workspace.Service),
		}
		// PR #2650: never build the engine with the fire-time
		// workspace-target ownership backstop unwired — a stored
		// foreign-target routine/run would execute. Fail boot closed.
		if err := apiwf.RequireTargetAuthz(wfReconciler, wfScheduler); err != nil {
			cancel()
			return nil, fmt.Errorf("workflow engine: %w", err)
		}
		// S8 (session anti-entropy root cause, inventory-A G2): the
		// preserved-routine retention cap. Preserved routine sessions
		// no longer count toward the user's top-level quota, so this
		// cap is their bound: the on-preserve prune (the scheduler's
		// hook) plus the 15-minute sweep below.
		routineRetainer := newRoutineSessionRetainer(
			wfStore,
			func(ctx context.Context, workspaceID, podIP, sessionID string) bool {
				return apiwf.DeleteSessionAuthorized(ctx, engineLogger,
					wfStore, proxyHandler, proxyHandler, 4097,
					workspaceID, podIP, sessionID, deletePurposeRoutineRetention)
			},
			cfg.Board.RoutineSessionCap, cfg.Board.RoutineSessionGraceSecs,
		)
		// S8 criterion 3: the quota surface shows each cap's count —
		// the class census rides the same predicates the retainers
		// enforce, against the retainers' own clamped caps.
		proxyHandler.SetRoutineRetentionCap(routineRetainer.cap)
		proxyHandler.SetSessionClassCounts(func(ctx context.Context, workspaceID string) (handlers.SessionClassCounts, error) {
			c, err := wfStore.CountSessionClasses(ctx, workspaceID)
			return handlers.SessionClassCounts{RetainedWorkers: c.RetainedWorkers, PreservedRoutines: c.PreservedRoutines}, err
		})
		wfScheduler.RetainPreserved = func(ctx context.Context, workspaceID, podIP, keepSessionID string) {
			routineRetainer.prune(ctx, workspaceID, podIP, keepSessionID)
		}
		// THE ROUTINE RETENTION SWEEP: the on-preserve prune misses a
		// cap lowered after the fact and the backlog preserved before
		// S8. Every 15m, every workspace holding a preserved routine
		// session is pruned (keepSessionID empty; the grace floor
		// guards recent sessions; a workspace with no pod is skipped —
		// the delete leg has no target, the next tick retries).
		go func() {
			ticker := time.NewTicker(15 * time.Minute)
			defer ticker.Stop()
			for range ticker.C {
				sweepCtx, sweepCancel := context.WithTimeout(context.Background(), 5*time.Minute)
				wsIDs, err := wfStore.ListRoutineSessionWorkspaces(sweepCtx)
				if err != nil {
					sweepCancel()
					log.Warn("routine retention sweep: workspace listing failed", "error", err.Error())
					continue
				}
				v1Client, v1Err := k8sClient.LlmsafespacesV1()
				if v1Err != nil {
					sweepCancel()
					continue
				}
				for _, wsID := range wsIDs {
					ws, err := v1Client.Workspaces(cfg.Kubernetes.Namespace).Get(sweepCtx, wsID, metav1.GetOptions{})
					if err != nil || ws.Status.PodIP == "" {
						continue
					}
					routineRetainer.prune(sweepCtx, wsID, ws.Status.PodIP, "")
				}
				sweepCancel()
			}
		}()
		// #1901 carrier reap bypass (discriminated): the #1340 reconcile
		// reaps CARRIER-class origin-marked routine carriers
		// (kind='carrier' — platform-deleted ephemerals) absent at the
		// harness even when they carry history; preserved sessions'
		// marks never reach the guard (item b).
		proxyHandler.SetSessionOriginLister(newSessionOriginLister(wfStore))
		// #1901 item (c) drain-time tombstone visibility: a queued
		// RecordMessage event whose session was deleted between enqueue
		// and drain must be dropped, not applied — the upsert's INSERT
		// leg would re-mint a fresh visible ghost row (#1882 class).
		// Wired through the handler so the consult resolves the same
		// state store the delete routes tombstone through.
		sessionIndexSvc.SetDeletedSessionChecker(sessionindex.DeletedSessionChecker(proxyHandler.DeletedSessionChecker()))
		// Wire pod-IP resolver so resync notifies can reach in-pod agentd.
		// Without this the SecretsHandler returns 503 for every reload
		// request and the SetBindings auto-notify silently no-ops; see
		// Bug 1 + Bug 2 in worklog 0085.
		secretsPodResolver := newSecretsPodIPResolver(
			&k8sWorkspaceGetterAdapter{client: k8sClient, namespace: cfg.Kubernetes.Namespace},
			dbSvc,
			log,
		)
		secretsHandler.SetPodIPResolver(secretsPodResolver)
		secretsHandler.SetLogger(log)
		secretsHandler.SetCredentialStateWriter(dbSvc)

		// Build the single agentpush.Service (the US-70.3 notifier) and
		// share it across every live-delivery consumer: the
		// SecretsHandler (bindings/reload/revoke fan-out), the env
		// handler, the MCP handlers, the pod-recreation auto-notify, and
		// the secretsreconcile loop. Sharing one instance means one
		// place to change delivery semantics.
		//
		// llmsafespaces_secrets_notify_total is emitted from the shared
		// notifier itself (every dispatch, every caller).
		agentPusher := agentpush.New(
			agentpush.WithPodIPResolver(secretsPodResolver),
			agentpush.WithPasswordProvider(proxyHandler),
			agentpush.WithModelCache(sharedModelCache),
			agentpush.WithLogger(log),
			agentpush.WithNotifyMetricsHook(metrics.RecordSecretNotify),
		)

		// Live browser-timezone push (get_datetime source: browser): the
		// proxy pushes the user's stored IANA zone to the pod on every SSE
		// connect. Failures are latency-only by design.
		proxyHandler.SetTimezonePush(agentPusher, userSettings)
		agentPusherSvc = agentPusher
		secretsHandler.SetAgentPusher(agentPusher)

		// #1617: the dev-preview toggle pushes the new state to the
		// running pod so the in-pod tools report it live (the boot env
		// is a pod-creation snapshot). Failures are latency-only.
		if wsSvc, ok := svc.Workspace.(*workspace.Service); ok {
			wsSvc.SetDevPreviewPusher(agentPusher)
		}

		// US-70.3 flip: live delivery is notify → re-pull. The closure
		// shape (returning only error) matches the MCP and env handlers'
		// pusher seams.
		mcpPushAdapter = func(ctx context.Context, userID, workspaceID string) error {
			_, err := agentPusher.Notify(ctx, userID, workspaceID)
			return err
		}
		// Story CF1: ONE notify path for every config writer. The router's
		// config-writer middleware calls configPlaneFanOut.Changed once per
		// successful write; the fan-out resolves the scope to Active CRs,
		// rebuilds each manifest and notifies the pod. The handlers no
		// longer notify themselves.
		configPlaneFanOut = configplanesvc.NewFanOut(
			&k8sConfigPlaneWorkspaces{
				lister: &k8sWorkspaceListerAdapter{client: k8sClient, namespace: cfg.Kubernetes.Namespace},
				getter: &k8sWorkspaceGetterAdapter{client: k8sClient, namespace: cfg.Kubernetes.Namespace},
			},
			configPlanePodNotifier(mcpPushAdapter),
			nil,
			log,
		)
		configPlaneSecrets = secretService

		// US-70.3: the level-triggered reconcile loop. Notify shrinks
		// latency; this loop is the correctness path — every period it
		// derives each Active workspace's LIVE manifest from rows
		// (zero decrypts), mints any drift as a new stored-revision seq
		// (so conditional pulls flip 304→200 exactly when the loop
		// observes the change), and re-notifies workspaces whose pod
		// applied seq lags, with backoff + jitter. Started in Run()
		// after the K8s client is up; stopped on shutdown.
		// Multi-replica safe: notifies are idempotent from the pod's
		// perspective (conditional pull + rate limit), and the mint's
		// CAS keeps concurrent seqs distinct and monotonic.
		secretsReconcileSvc = secretsreconcile.New(
			&k8sActiveWorkspaceLister{
				client:    &k8sWorkspaceListerAdapter{client: k8sClient, namespace: cfg.Kubernetes.Namespace},
				namespace: cfg.Kubernetes.Namespace,
				logger:    log,
			},
			secretService,
			&reconcileNotifyAdapter{pusher: agentPusher},
			secretsreconcile.WithPolicySource(secretService),
			secretsreconcile.WithInterval(secretsreconcile.IntervalFromEnv(secretsreconcile.DefaultInterval)),
			secretsreconcile.WithLogger(log),
		)
		// Wire password getter so ListModels/SetModel can authenticate
		// to opencode. Uses the same K8s-secret-backed getter as ProxyHandler.
		// Wired after proxyHandler construction (see below).
		// Epic 35: the manifest writer (K8s Secret) has been removed —
		// secretless injection delivers credentials at boot via the
		// bootstrap endpoint. Bind-time delivery is live HTTP push only.
		// Wire the password verifier so RevealSecret enforces a real
		// re-authentication gate. Without this the field is theater
		// (validator finding on RevealSecret in worklog 0094 audit).
		if authSvc, ok := svc.Auth.(*auth.Service); ok {
			secretsHandler.SetPasswordVerifier(authSvc)
		}
		// Workspace-ownership enforcement for the bindings / env / reload-secrets (API-side route)
		// routes lives in WorkspaceAccessMiddleware (design 0041 D1+D5). The
		// SecretService trusts that decision and no longer carries its own
		// verifier — see pkg/secrets/secret_service.go.
		secretService.SetAdminProvider(providerCredsProv)
		secretService.SetOrgProvider(orgCredsProv)
		// Epic 56: soft-unlock handler — re-derives the DEK from user_keys
		// server-side and re-populates the Redis session cache when a
		// Valkey miss needs it mid-session.
		unlockDEKHandler = handlers.NewUnlockDEKHandler(keyService)

		rkp := newRootKeyProvider(cfg, log)
		// US-57.1 D7: fail-closed guard for the apiKeyProv path.
		if cfg.Security.RootKeyProvider == "aws-kms" && rkp == nil {
			cancel()
			return nil, errors.New("KMS root key provider enabled but masterKek provider failed to initialize — refusing to boot")
		}
		// US-50.7: apiKeyProv uses the "master-kek" purpose string (not
		// "dek-cache") so a Redis compromise cannot help unwrap Postgres
		// API-key ciphertexts. The multi-key provider (US-50.4) also holds the
		// old "dek-cache" key so existing rows still decrypt. New encrypts use
		// "master-kek" (version 2, active); the rotation CLI (US-50.5) re-wraps
		// legacy rows. When rkp is a sealed provider (production) it wraps the
		// raw root key — no purpose string applies, so rkp is used as-is.
		//
		// US-57.1 D7: when rkp is a CompositeProvider (KMS-backed), skip
		// the multi-version upgrade entirely.
		apiKeyProv := rkp
		if _, isComposite := apiKeyProv.(*secrets.CompositeProvider); isComposite {
			// KMS-backed composite — no multi-version upgrade needed.
		} else if apiKeyProv == nil {
			masterKEK := deriveServerKey("master-kek")
			dekCacheKey := deriveServerKey("dek-cache")
			if masterKEK != nil && dekCacheKey != nil {
				apiKeyProv, _ = secrets.NewStaticKeyProviderMultiVersion(2, map[int][]byte{
					1: dekCacheKey, // legacy: decrypts existing rows
					2: masterKEK,   // active: encrypts new rows
				})
			}
		} else if sp, ok := apiKeyProv.(*secrets.StaticKeyProvider); ok && sp != nil {
			// rkp is a static provider built from dekMasterKey() (the Helm
			// default path). Upgrade it to a domain-separated multi-key provider
			// so new encrypts use "master-kek" while old rows still decrypt.
			masterKEK := deriveServerKey("master-kek")
			dekCacheKey := deriveServerKey("dek-cache")
			if masterKEK != nil && dekCacheKey != nil {
				apiKeyProv, _ = secrets.NewStaticKeyProviderMultiVersion(2, map[int][]byte{
					1: dekCacheKey,
					2: masterKEK,
				})
			}
		}

		// US-50.12 / G50: wrap the API-key root provider with AuditedProvider
		// so API-key DEK unwraps (auth.go:707) are audited. Placed after the
		// multi-key upgrade so ActiveVersion delegation reports the post-
		// upgrade active version. Same no-key-material contract as above.
		if apiKeyProv != nil && asyncAudit != nil {
			apiKeyProv = secrets.NewAuditedProvider(apiKeyProv, asyncAudit, "api-keys")
		}

		if authSvc, ok := svc.Auth.(*auth.Service); ok {
			authSvc.SetKeyService(keyService)
			authSvc.SetInstanceSettings(instanceSettings)

			if apiKeyProv != nil {
				authSvc.SetRootKeyProvider(apiKeyProv)
			}

		}

		// US-70.4: the login-independent re-wrap reconciler. Same master
		// provider as KeyService's server-side unwrap path (apiKeyProv,
		// AuditedProvider-wrapped so the walk's decrypts are attributed per
		// user), the warm-cache DEK walk as the recovery source
		// (GetCachedDEKForUser, US-70.5), the PgSecretStore for the W9
		// source-agreement listing, and the async audit seam. Env-only
		// config (period / batch size / kill switch — see
		// api/internal/services/keyrewrap). Started in Run() after the
		// secrets services; stopped by the root-context cancel in Shutdown.
		keyRewrapSvc = keyrewrap.New(
			secrets.NewPgKeyStore(secretsPool),
			keyService,
			apiKeyProv,
			pgStore,
			asyncAudit,
			log,
			keyrewrap.ConfigFromEnv(),
		)

		pgOrgStore = database.NewPgOrgStore(dbSvc.DB)
		imageFactoryHandler = handlers.NewImageFactoryHandler(dbSvc, pgOrgStore)
		imageFactoryAdminHandler = handlers.NewImageFactoryAdminHandler(dbSvc)
		imageFactoryHandler.SetLogger(log)

		// Seed the catalog from the embedded YAML (design/0046 #9).
		if err := imagefactory.SeedCatalog(context.Background(), dbSvc); err != nil {
			log.Warn("image factory catalog seed failed", "error", err.Error())
		}

		// Design 0053 D5/S4: platform-train base sync removed — the base
		// is content-versioned on its own cadence (design 0053 §4.4).
		// Catalog rows advance by operator-reviewed seed updates, not
		// release-train auto-bumping.

		// The build provider (design §3.6): selected at the top of New.
		// The legacy GitHub Actions path is github-runner with a config
		// synthesized from the legacy keys; without its App credentials,
		// builds are disabled (POST /configs → 503), as before.
		imageFactoryHandler.SetBuildStore(dbSvc, imageFactoryCallbackURL(cfg))
		if imageFactorySel.Provider != nil {
			imageFactoryHandler.SetProvider(imageFactorySel.Provider)
			log.Info("image factory provider selected", "provider", imageFactorySel.Provider.Name(), "explicit", imageFactorySel.Explicit)
		} else if imageFactorySel.Disabled != nil {
			log.Info("image factory builds disabled", "reason", imageFactorySel.Disabled.Error())
		}
		// Image-factory S5: the read-only admin health view (provider,
		// probe, in-flight count) and the admin build view (logs link,
		// failure class). Both are AdminGuard'd routes.
		imageFactorySel.Health = handlers.NewImageFactoryHealth(imageFactorySel.Provider, imageFactorySel.Explicit, imageFactorySel.Disabled)
		imageFactoryAdminHandler.SetHealth(imageFactorySel.Health, dbSvc)

		if cfg.ImageFactory.LLMExplainer.BaseURL != "" {
			imageFactoryHandler.SetFailureExplainer(
				handlers.NewLLMExplainer(handlers.LLMExplainerConfig{
					BaseURL: cfg.ImageFactory.LLMExplainer.BaseURL,
					Model:   cfg.ImageFactory.LLMExplainer.Model,
					APIKey:  cfg.ImageFactory.LLMExplainer.APIKey,
				}))
			imageFactoryHandler.SetExtensionReviewer(dbSvc)
		}
		// Image-factory design §3.5: the build reconciler shares the
		// handler's build core (provider, explainer, reviewer). It polls
		// (codebuild-ecr), enforces the core deadline (github-runner: 45m
		// since story S3b) and retries multi-arch verifications deferred by
		// a registry outage. It is inert only for a push-only provider with
		// no deadline, a shape no registered provider has any more.
		if svc := imageFactoryHandler.BuildService(); svc != nil {
			imageBuildReconciler = svc.NewReconciler(dbSvc)
		}
		orgsHandler = handlers.NewOrgsHandler(pgOrgStore, svc.GetAuth())
		// Wire the logger at construction: rollbackOrgCreation logs ORPHAN
		// ORG rows at alert grade when the best-effort Option B rollback
		// itself fails (#1679) — without this the precise failure operators
		// must remediate would be silent in production.
		orgsHandler.SetLogger(log)
		orgCredsHandler = handlers.NewOrgCredentialsHandler(pgStore, pgStore, orgCredsProv, svc.GetAuth())
		orgMcpHandler = handlers.NewOrgMCPServersHandler(pgStore, orgCredsProv, pgOrgStore)
		orgMcpHandler.SetSettings(instanceSettings)
		orgMcpHandler.SetLogger(log)
		orgMcpHandler.SetAudit(pgOrgStore)

		// Deferred wiring: now that pgOrgStore is available, install it
		// on the user AND admin MCP handlers (were nil at construction time).
		if userMcpHandler != nil {
			userMcpHandler.SetOrgChecker(pgOrgStore)
			userMcpHandler.SetAudit(pgOrgStore)
		}
		if adminMcpHandler != nil {
			adminMcpHandler.SetAudit(pgOrgStore)
		}

		// Epic 64: deferred audit wiring for workflow + trigger handlers.
		if userWorkflowsHandler != nil {
			userWorkflowsHandler.SetAudit(pgOrgStore)
			// /me/runs/:runId owner check, org leg: an org-owned run is
			// visible to that org's admins (the org workflow routes'
			// OrgAdminGuard scope). Unwired → org runs answer 404.
			userWorkflowsHandler.SetOrgAdminChecker(pgOrgStore)
		}
		if orgWorkflowsHandler != nil {
			orgWorkflowsHandler.SetAudit(pgOrgStore)
		}
		if userTriggersHandler != nil {
			userTriggersHandler.SetAudit(pgOrgStore)
		}
		if orgTriggersHandler != nil {
			orgTriggersHandler.SetAudit(pgOrgStore)
		}

		// US-43.10: OIDC SSO. The service reuses the auth service as the JWT
		// issuer (GenerateToken) and the server KEK (RootKeyProvider) to encrypt
		// the IdP client secret (D17-S4). A dedicated state-signing key is
		// derived from the master secret so PKCE cookies are unforgeable.
		if authSvc, ok := svc.Auth.(*auth.Service); ok {
			stateKey := deriveServerKey("oidc-state-cookie")
			if stateKey != nil {
				ssoSvc, ssoErr := sso.New(pgOrgStore, dbSvc, sso.ServiceConfig{
					TokenIssuer:         authSvc,
					KeyManager:          authSvc,
					KeyProvider:         apiKeyProv,
					StateKey:            stateKey,
					TokenTTL:            cfg.Auth.TokenDuration,
					RedirectBaseURL:     cfg.OIDC.RedirectBaseURL,
					FrontendRedirectURL: cfg.OIDC.FrontendRedirectURL,
					StateCookieName:     cfg.OIDC.StateCookieName,
					Logger:              log,
				})
				if ssoErr != nil {
					log.Error("failed to construct sso service", ssoErr)
				} else {
					ssoHandler = handlers.NewSSOHandler(ssoSvc, pgOrgStore, svc.GetAuth(), cfg.Auth.CookieName, cfg.OrgSubdomainRouting.CookieDomain, cfg.OIDC.FrontendRedirectURL, log)
					// Design 0065 §4 (Option B, #1679): org creation requires
					// the initial SSO config in the same request. Without the
					// provisioner the handler refuses creation (503) rather
					// than producing an org in the unsupported no-SSO state.
					orgsHandler.SetSSOProvisioner(ssoSvc)
				}
			}
		}

		// US-43.19: platform-admin suspension handlers. orgStore provides
		// UpdateOrgStatus + audit + the atomic last-admin-guarded suspend;
		// dbSvc provides SetUserStatus. svc.GetAuth() wires the F4 token
		// revocation primitive (MarkUserSuspended/ClearUserSuspended). log
		// surfaces best-effort audit-write + revocation-write failures.
		platformAdminHandler = handlers.NewPlatformAdminHandler(pgOrgStore, dbSvc, svc.GetAuth(), svc.GetAuth(), log)
		internalOrgStatusHandler = handlers.NewInternalOrgStatusHandler(pgOrgStore)
		// US-72.3: the controller relay-staging credential source (design
		// 0058 §4.1 hop 1). Backed by the SecretService's ResolveLLMProviders
		// — the same rows/dedup/allowlist the batch builder applies, with a
		// per-reveal audit row.
		internalLLMProvidersHandler = handlers.NewInternalLLMProvidersHandler(secretService)

		// US-54.1: login discovery handler for POST /api/v1/auth/lookup. Harmless
		// when subdomain routing is disabled (falls back to direct SSO URL).
		loginDiscoveryHandler = handlers.NewLoginDiscoveryHandler(
			svc.Database, pgOrgStore,
			cfg.OrgSubdomainRouting.BaseDomain, log,
		)

		if apiKeyProv != nil {
			keyService.SetAPIKeyStore(&apiKeyStoreAdapter{db: dbSvc}, apiKeyProv)
		}

		// Epic 59: WebAuthn passkey registration + login. Constructed only when
		// RPID + RPOrigins are configured; nil handler = routes not registered.
		if cfg.Passkey.RPID != "" && len(cfg.Passkey.RPOrigins) > 0 {
			pkStore := passkey.NewPgStore(secretsPool)
			var pkSessionStore passkey.SessionStore
			if cacheSvc, ok := svc.Cache.(*cache.Service); ok {
				pkSessionStore = passkey.NewCacheSessionStore(cacheSvc.GetClient())
			}
			pkSvc, pkErr := passkey.New(passkey.ServiceConfig{
				RPID:      cfg.Passkey.RPID,
				RPName:    cfg.Passkey.RPName,
				RPOrigins: cfg.Passkey.RPOrigins,
				Store:     pkStore,
				Users:     dbSvc,
				Sessions:  pkSessionStore,
				Logger:    log,
			})
			if pkErr != nil {
				log.Error("failed to construct passkey service", pkErr)
			} else {
				if authSvc, ok := svc.Auth.(*auth.Service); ok {
					passkeyHandler = handlers.NewPasskeyHandler(pkSvc, authSvc, dbSvc, cfg.Auth.TokenDuration, cfg.Auth.CookieName, cfg.OrgSubdomainRouting.CookieDomain)
				}
			}
		}

		wsSvc, wsSvcOk := svc.Workspace.(*workspace.Service)
		if wsSvcOk {
			wsSvc.SetCredentialProvisioner(pgStore)
			wsSvc.SetSecretAutoProvisioner(secretService)
			wsSvc.SetOrgStore(pgOrgStore)
			// Explicit workspace limits: per-workspace resizes are audit-logged.
			wsSvc.SetAuditLogger(pgOrgStore)
			// Image-factory launch integration (design/0046). Wrap dbSvc
			// so database.ErrNotFound is translated to the workspace
			// package's ErrConfigNotLaunchable sentinel — keeps the
			// workspace service decoupled from the database package.
			wsSvc.SetImageFactoryStore(&launchableConfigAdapter{store: dbSvc})
			// Default-image hierarchy: user preference → org policy → platform.
			// The org tier reads from policyChecker (already wired via
			// SetPolicyChecker) — the defaultRuntime key is a standard
			// org_policies entry (migration 000015).
			wsSvc.SetUserSettings(userSettings)
		}
		// Epic 35 US-35.3: pod bootstrap handler. Uses the API's K8s
		// clientset for TokenReview + the SecretService for credential
		// decryption + the DB for workspace lookup + default model.
		// expectedNamespace validates the SA namespace (S1 defense-in-depth).
		//
		// SetLogger is REQUIRED — without it the handler swallows the
		// underlying error on 5xx responses and operators have to read
		// source to diagnose live boot failures (the very gap PR #407
		// closed). Enforced by TestPodBootstrapHandler_LoggerWired.
		podBootstrapHandler = handlers.NewPodBootstrapHandlerFromClientset(
			k8sClient.Clientset(), secretService, dbSvc, nil, cfg.Kubernetes.Namespace,
		)
		podBootstrapHandler.SetLogger(log)
		// Design 0061 §6 (M4): surface the relay batch outcome on the
		// Workspace CRD — the CredentialsStaged condition writer. Wired
		// only when the concrete workspace service exists (its
		// UpdateStatus path is the writer); otherwise the handler stays
		// pre-M4 byte-identical. The write itself is flag-gated inside
		// the handler on the installed relay source (RelayOnlyEnabled).
		if wsSvcOk {
			podBootstrapHandler.SetRelayOutcomeSink(wsSvc)
		}
		// Wire the instance settings reader so the bootstrap response carries
		// workspace.allowedExternalDirectories (default ["/tmp/*"]) — agentd
		// materializes it into /sandbox-runtime/allowed-dirs.json and the
		// AgentConfigWriter injects allow-rules into the TOP-LEVEL
		// permission.external_directory (the LIVE key on pinned opencode)
		// so agents stop prompting for /tmp/* on every session.
		podBootstrapHandler.SetSettingsReader(instanceSettings)
		// Wire the agent-role vocabulary reader so the bootstrap response
		// carries the workspace's addressable roles (platform + the
		// workspace's org): agentd stages them to
		// /sandbox-runtime/agent-roles.json and the ConfigWriter
		// materializes each as a NAMED opencode agent (agent.<roleID>) —
		// without them a stage-persona dispatch (spec["agent"] = <roleId>)
		// silently runs the build agent (the A8 fallback). Enforced by
		// TestPodBootstrapHandler_AgentRoleReaderWired.
		podBootstrapHandler.SetAgentRoleReader(pgOrgStore)
		// User provider-credential bind/unbind routes are NOT under
		// /api/v1/workspaces/:id (they live under /api/v1/provider-credentials/:id/bind/:workspaceId),
		// so WorkspaceAccessMiddleware does not cover them. Wire the
		// canonical ResolveWorkspace + CheckOwnership path so the
		// userProvCred surface shares the exact same authorisation
		// logic as every workspace route — including the D5
		// creator-membership re-check the old adapter lacked. If the
		// workspace service is somehow not the concrete type (defense-
		// in-depth — services.New always constructs *workspace.Service),
		// install a fail-closed checker that rejects every bind rather
		// than silently skipping the ownership check.
		if userProvCredHandler != nil {
			if wsSvcOk {
				userProvCredHandler.SetWorkspaceOwnerChecker(func(ctx context.Context, userID, wsID string) error {
					meta, err := wsSvc.ResolveWorkspace(ctx, wsID)
					if err != nil {
						return err
					}
					return wsSvc.CheckOwnership(ctx, userID, meta)
				})
			} else {
				log.Error("workspace service is not *workspace.Service; user provider-credential bind/unbind will fail-closed", nil)
				userProvCredHandler.SetWorkspaceOwnerChecker(func(_ context.Context, _, _ string) error {
					return fmt.Errorf("ownership verification unavailable: workspace service is misconfigured")
				})
			}
		}
	}

	// In development mode, disable RequireHTTPS so the API works over plain
	securityCfg := server.DefaultRouterConfig().SecurityConfig
	if cfg.Logging.Development {
		securityCfg.Development = true
		securityCfg.RequireHTTPS = false
		securityCfg.AllowHTTPSDowngrade = true
	}
	if len(cfg.Security.AllowedOrigins) > 0 {
		securityCfg.AllowedOrigins = cfg.Security.AllowedOrigins
	}
	securityCfg.AllowCredentials = cfg.Security.AllowCredentials

	// When Turnstile is enabled, the CSP must allow Cloudflare's
	// challenges.cloudflare.com origin in script-src (widget script)
	// and frame-src (challenge iframe). Without this, the browser
	// blocks the widget entirely and the register submit button
	// stays permanently disabled — a hard registration lockout.
	// PR #501 review round 4 flagged this at the API layer to match
	// the chart-side fix in the frontend Ingress CSP annotation.
	if cfg.Turnstile.Enabled {
		securityCfg.ContentSecurityPolicy = addTurnstileToCSP(securityCfg.ContentSecurityPolicy)
	}

	// The rateLimiting.* instance settings are the single source (read per
	// request by the middleware); this static config — the schema
	// defaults — applies only while settings are unreadable. The shadowed
	// api.config.rateLimiting / LLMSAFESPACES_RATELIMITING_* plumbing was
	// removed (settings audit S6, F15).
	rateLimitCfg := server.DefaultRouterConfig().RateLimitConfig

	// Create terminal handler (Epic 14 — WebSocket terminal proxy).
	//
	// G35: same-origin-only by default, with an operator-controlled
	// allowlist for cross-origin deployments. Configured via Helm value
	// `terminal.allowedOrigins`; empty → fail-closed to same-origin.
	terminalHandler := handlers.NewTerminalHandler(
		svc.Cache,
		&k8sWorkspaceGetterAdapter{client: k8sClient, namespace: cfg.Kubernetes.Namespace},
		cfg.Kubernetes.Namespace,
		log,
		cfg.Terminal.AllowedOrigins,
	)
	if proxyHandler != nil {
		terminalHandler.SetActivityRecorder(proxyHandler)
	}

	// Epic 66: Dev Preview handler (authenticated HTTP/WS tunnel to dev servers).
	// The ProxyHandler implements WorkspacePasswordProvider, so the dev-preview
	// handler shares the existing password cache via that interface (OQ3 in the
	// epic — resolved: inject ProxyHandler as the password provider).
	var devPreviewHandler *handlers.DevPreviewHandler
	if proxyHandler != nil {
		devPreviewHandler = handlers.NewDevPreviewHandler(
			&k8sWorkspaceGetterAdapter{client: k8sClient, namespace: cfg.Kubernetes.Namespace},
			proxyHandler,
			cfg.Kubernetes.Namespace,
			log,
			devPreviewConfigFromSettings(ctx, instanceSettings, log),
		)
		devPreviewHandler.SetActivityRecorder(proxyHandler)
	}

	// Epic 66 Phase 1: per-workspace preview origins. Wraps the SAME
	// devPreviewHandler (shared proxy machinery, gates, caps). Nil unless
	// config enables it AND the required secret is present — the config
	// loader already fails boot on enabled-without-secret; the nil-check
	// here is defense-in-depth (a nil handler means the engine middleware
	// is never registered: fail-closed, preview hosts 404 at the ingress).
	var previewOriginHandler *handlers.PreviewOriginHandler
	if devPreviewHandler != nil && cfg.PreviewOrigin.Enabled && cfg.PreviewOrigin.TokenSecret != "" {
		previewOriginHandler = handlers.NewPreviewOriginHandler(
			devPreviewHandler,
			handlers.PreviewOriginConfig{
				Enabled:        cfg.PreviewOrigin.Enabled,
				BaseDomain:     cfg.PreviewOrigin.BaseDomain,
				TokenSecret:    []byte(cfg.PreviewOrigin.TokenSecret),
				FrameAncestors: cfg.PreviewOrigin.FrameAncestors,
			},
			svc.GetCache(),
			log,
		)
	}

	// Epic 27a: Agent reload handler.
	var agentReloadHandler *handlers.AgentReloadHandler
	var bulkReloadHandler *handlers.BulkReloadHandler
	var diskRecoverHandler *handlers.DiskRecoverHandler
	var fsAuditHandler *handlers.FsAuditHandler
	if wsSvc, ok := svc.Workspace.(*workspace.Service); ok {
		agentReloadHandler = handlers.NewAgentReloadHandler(
			wsSvc,
			dbSvc,
			newSecretsPodIPResolver(
				&k8sWorkspaceGetterAdapter{client: k8sClient, namespace: cfg.Kubernetes.Namespace},
				dbSvc,
				log,
			),
			&http.Client{Timeout: 15 * time.Second},
			log,
		)
		bulkReloadHandler = handlers.NewBulkReloadHandler(
			dbSvc,
			wsSvc,
			dbSvc,
			newSecretsPodIPResolver(
				&k8sWorkspaceGetterAdapter{client: k8sClient, namespace: cfg.Kubernetes.Namespace},
				dbSvc,
				log,
			),
			&http.Client{Timeout: 15 * time.Second},
			log,
		)
		// #1601: mechanical disk-recovery facade (own client — the
		// bounded sweep needs far more than reload's 15s).
		diskRecoverHandler = handlers.NewDiskRecoverHandler(
			wsSvc,
			newSecretsPodIPResolver(
				&k8sWorkspaceGetterAdapter{client: k8sClient, namespace: cfg.Kubernetes.Namespace},
				dbSvc,
				log,
			),
			nil, // handler installs its own diskRecoverClientTimeout client
			log,
		)
		// #1808: zero-fill corruption audit facade (same dispatch
		// topology as disk-recover; response-only).
		fsAuditHandler = handlers.NewFsAuditHandler(
			wsSvc,
			newSecretsPodIPResolver(
				&k8sWorkspaceGetterAdapter{client: k8sClient, namespace: cfg.Kubernetes.Namespace},
				dbSvc,
				log,
			),
			nil, // handler installs its own fsAuditClientTimeout client
			log,
		)
	}

	// Epic 27b: Drain mode SSETracker wiring is deferred to Run() — the tracker
	// is nil until proxyHandler.Start() runs. Wire password getter + metrics here
	// (these are available at construction time).
	if agentReloadHandler != nil {
		pwGetter := proxyHandler.GetPasswordGetter()
		agentReloadHandler.SetPasswordGetter(pwGetter)
		bulkReloadHandler.SetPasswordGetter(pwGetter)
		if diskRecoverHandler != nil {
			diskRecoverHandler.SetPasswordGetter(pwGetter)
		}
		// #1808 r1 F1: the fs-audit facade MUST be wired to the same
		// password provider — an unwired getter is a 500 on every
		// production call (pinned in fsaudit_wiring_pin_test.go).
		if fsAuditHandler != nil {
			fsAuditHandler.SetPasswordGetter(pwGetter)
		}
		// US-65.6 / #2174: wire the HARNESS-KEYED status checker factory —
		// the ONE selection point (status_checker_factory.go) so
		// agent_reload.go imports no concrete agent package:
		// opencode/"" → the /session/status client, pi → the bridge's
		// /v1/pi/status client. Both drain legs receive the workspace's
		// bound harness at call time.
		statusCheckerFactory := newHarnessStatusCheckerFactory(log)
		agentReloadHandler.SetStatusCheckerFactory(statusCheckerFactory)
		bulkReloadHandler.SetStatusCheckerFactory(statusCheckerFactory)
		// US-29.5 / #2164 scope 2: construct ModelsHandler's client at
		// the ONE harness-selection point (models_client_factory.go) —
		// pre-#2164 this site built the opencode WorkspaceClient
		// directly, so a pi pod's catalog read was GET /provider
		// against the pi bridge (404, "failed to load models"). The
		// opencode arm is the SAME client this site built before (the
		// parity pin); the pi arm serves the bridge control surface.
		if modelsHandler != nil {
			ipResolver := newSecretsPodIPResolver(
				&k8sWorkspaceGetterAdapter{client: k8sClient, namespace: cfg.Kubernetes.Namespace},
				dbSvc, log,
			)
			pwAdapter := func(ctx context.Context, wsID string) (string, error) {
				return pwGetter.WorkspacePassword(ctx, wsID)
			}
			modelsHandler.SetAgentClient(newHarnessModelsClient(
				resolverHost.GetWorkspaceHarness,
				pwAdapter,
				ipResolver,
				log,
			))
			// Live per-session model push (found live 2026-12-23):
			// agentAdapter already implements ListSessions +
			// SetSessionModel for both harnesses (the same instance
			// proxyHandler holds) — reuse it rather than building a
			// second client. See SessionModelPusher's doc comment for
			// why PatchConfig above is not enough on its own.
			modelsHandler.SetSessionModelPusher(agentAdapter)
			if relayURL := cfg.Server.InferenceRelayURL; relayURL != "" {
				modelsHandler.SetRelayChecker(buildRelayChecker(ipResolver, func(ctx context.Context, wsID string) ([]string, error) {
					pw, pwErr := pwGetter.WorkspacePassword(ctx, wsID)
					if pwErr != nil {
						return nil, pwErr
					}
					candidates := []string{}
					secretName := fmt.Sprintf("workspace-pw-%s", wsID)
					if secret, sErr := k8sClient.Clientset().CoreV1().Secrets(cfg.Kubernetes.Namespace).Get(ctx, secretName, metav1.GetOptions{}); sErr == nil {
						if tok := strings.TrimSpace(string(secret.Data["admin-token"])); tok != "" {
							candidates = append(candidates, tok)
						}
					}
					if pw != "" {
						candidates = append(candidates, pw)
					}
					return candidates, nil
				}))
			}
		}
	}
	// Wire metrics into reload handlers (guarded: handlers are nil when workspace
	// service type assertion fails, e.g. in tests or future refactors).
	if agentReloadHandler != nil {
		if metricsSvc, ok := svc.Metrics.(*metrics.Service); ok {
			agentReloadHandler.SetMetrics(metricsSvc)
			bulkReloadHandler.SetMetrics(metricsSvc)
		}
	}

	usageHandler := handlers.NewUsageHandler(svc.Metering, svc.Database)
	if dbSvc, ok := svc.Database.(*database.Service); ok {
		usageHandler.SetDB(dbSvc.DB)
	}

	// US-44.11: admin-only session recovery (force-abort stuck sessions).
	// Wired with the same *sql.DB handle as the usage handler so the audit
	// log INSERT shares the connection pool; nil DB is handled gracefully.
	var adminSessionHandler *handlers.AdminSessionHandler
	if dbSvc, ok := svc.Database.(*database.Service); ok {
		adminSessionHandler = handlers.NewAdminSessionHandler(proxyHandler, dbSvc.DB, log)
	} else {
		adminSessionHandler = handlers.NewAdminSessionHandler(proxyHandler, nil, log)
	}
	adminWorkspaceDefaultsHandler := newAdminWorkspaceDefaultsHandler(svc, log)

	var checkoutProvider billing.CheckoutProvider
	var webhookHandler *handlers.StripeWebhookHandler
	if cfg.Billing.SecretKey != "" {
		sp, err := billing.NewStripeProvider(billing.StripeConfig{
			SecretKey:     cfg.Billing.SecretKey,
			WebhookSecret: cfg.Billing.WebhookSecret,
			PlanPrices:    cfg.Billing.PlanPrices,
			Meters:        cfg.Billing.Meters,
		})
		if err != nil {
			cancel()
			return nil, fmt.Errorf("init stripe provider: %w", err)
		}
		checkoutProvider = sp
		// US-43.17: Wire StripeProvider as usage reporter for metered billing.
		if mSvc, ok := svc.Metering.(*metering.Service); ok {
			mSvc.SetUsageReporter(sp)
		}
		if orgsHandler != nil && cfg.Billing.WebhookSecret != "" && pgOrgStore != nil {
			webhookHandler = handlers.NewStripeWebhookHandler(sp, pgOrgStore, log)
		}
		if orgsHandler != nil {
			orgsHandler.SetBilling(handlers.NewOrgBilling(checkoutProvider),
				cfg.Billing.CheckoutSuccessURL, cfg.Billing.CheckoutCancelURL, cfg.Billing.PortalReturnURL)
		}
	} else if orgsHandler != nil {
		noop := &billing.NoopCheckoutProvider{}
		orgsHandler.SetBilling(handlers.NewOrgBilling(noop),
			cfg.Billing.CheckoutSuccessURL, cfg.Billing.CheckoutCancelURL, cfg.Billing.PortalReturnURL)
	}

	// Pending org cleanup cron: reaps pending_activation orgs whose Stripe
	// checkout was never completed after 7 days. Only runs with a real Stripe
	// provider (needs checkout-session lookup); in dev mode without Stripe the
	// cleanup is a no-op (pending orgs accumulate but are harmless).
	if checkoutProvider != nil && pgOrgStore != nil {
		pendingOrgCleaner = handlers.NewPendingOrgCleaner(
			pgOrgStore, checkoutProvider, log, time.Hour, 7*24*time.Hour)
	}

	// Epic 49: email + password-reset wiring. Extracted into a helper to
	// keep New() under the funlen limit. The helper constructs the email
	// provider, EmailService, EmailHandler, and PasswordResetHandler.
	var emailInitErr error
	emailService, emailHandler, passwordResetHandler, emailInitErr = initEmailStack(cfg, svc, dbSvc, keyService, log)
	if emailInitErr != nil {
		cancel()
		return nil, emailInitErr
	}

	// US-49.6: Email verification. Wire the verifier adapter into auth.Service
	// (so Register sends verification emails) and construct the verify handler
	// (so users can verify + resend). The shared emailTokenStore backs both.
	emailTokenStore := database.NewPgEmailTokenStore(dbSvc.DB)
	verifier := handlers.NewEmailVerifierAdapter(emailTokenStore, emailService, cfg.Email.BaseURL)
	emailVerifyHandler = handlers.NewEmailVerifyHandler(emailTokenStore, svc.Database, emailService, verifier, log)
	if emailService.ProviderName() != "noop" {
		if authSvc, ok := svc.GetAuth().(*auth.Service); ok {
			authSvc.SetEmailVerifier(verifier)
		}
		if passkeyHandler != nil {
			passkeyHandler.SetEmailVerifier(verifier)
		}
	}

	// Invitations still needs the raw provider + the org store.
	if pgOrgStore != nil {
		mailer, _ := newEmailMailer(cfg)
		invitationsHandler = handlers.NewInvitationsHandler(pgOrgStore, mailer, svc.GetAuth(), cfg.Email.BaseURL, log)
		if orgCredBinder != nil {
			invitationsHandler.SetCredentialBinder(orgCredBinder)
		}
	}

	// US-43.7: Org policy service + handler.
	// Agent Customization: Prompt service + handler.
	if pgOrgStore != nil {
		policySvc = policy.New(pgOrgStore, svc.Cache)
		policyHandler = handlers.NewPolicyHandler(pgOrgStore, policySvc, svc.GetAuth(), log)
		// Wire the org allowed_models write path to the real,
		// CDK/IAM-derived Bedrock allowlist (this task, 2026-12-23):
		// rejects a request to widen an org's member-visible Bedrock
		// model set beyond what the IRSA role's IAM policy actually
		// permits to invoke, while leaving non-Bedrock model IDs and
		// narrowing-within-the-set writes unaffected. See
		// PolicyHandler.rejectedBedrockModelIDs's doc comment.
		policyHandler.SetBedrockModelSource(func() []string {
			return resolveBedrockInvokeModelIDs(log)
		})
		// GetBedrockCandidateModels (api/internal/handlers/bedrock_status.go)
		// needs the same model source plus read access to org policies to
		// show "candidates vs. current subset" — bedrockStatusHandler is
		// constructed earlier (around the BEDROCK_INVOKE_ROLE_ARN wiring
		// above) but only gains its org-policy dependency here, once
		// pgOrgStore exists.
		if bedrockStatusHandler != nil {
			bedrockStatusHandler.SetBedrockModelSource(func() []string {
				return resolveBedrockInvokeModelIDs(log)
			})
			bedrockStatusHandler.SetOrgPolicyReader(pgOrgStore)
		}
		promptSvc = prompt.New(pgOrgStore, svc.Cache)
		promptHandler = handlers.NewPromptHandler(pgOrgStore, promptSvc, svc.GetAuth(), log)
		roleSvc = role.New(pgOrgStore)
		agentRoleHandler = handlers.NewAgentRoleHandler(pgOrgStore, roleSvc, svc.GetAuth(), log)
		if podBootstrapHandler != nil {
			podBootstrapHandler.SetPromptService(promptSvc)
		}
		// Story CF1: the manifest builder's sources are the bootstrap's
		// own (secrets rows tier, the allowed-dirs setting, the effective
		// prompt, the platform + org agent roles).
		if configPlaneFanOut != nil {
			configPlaneFanOut.SetBuilder(configplanesvc.NewBuilder(
				configplanesvc.NewPgStore(secretsPool), 0,
				configplanesvc.SecretsSource{Rows: configPlaneSecrets},
				configplanesvc.AllowDirSource{Settings: instanceSettings},
				configplanesvc.PromptSource{Prompts: promptSvc},
				configplanesvc.RoleSource{Roles: pgOrgStore},
			))
		}
		if wsSvc, ok := svc.Workspace.(*workspace.Service); ok {
			wsSvc.SetPolicyChecker(policySvc)
		}
		// US-43.13: Org audit handler.
		auditHandler = handlers.NewAuditHandler(pgOrgStore)
	}

	// US-43.8 + PR #912: org-policy enforcement wiring (ListModels filter,
	// SetModel gate, per-prompt override gate). Extracted so the wiring is
	// unit-testable (see policy_enforcement_wiring_test.go).
	wirePolicyEnforcement(policySvc, modelsHandler, proxyHandler)

	relayRouterSvcURL := os.Getenv("RELAY_ROUTER_SVC_URL")
	if relayRouterSvcURL == "" {
		relayRouterSvcURL = "http://relay-router." + cfg.Kubernetes.Namespace + ".svc.cluster.local:8080"
	}
	routerNamespace := os.Getenv("LLMSAFESPACES_KUBERNETES_PODNAMESPACE")
	if routerNamespace == "" {
		routerNamespace = cfg.Kubernetes.Namespace
	}

	// Epic 70 US-70.0 (#1182): deterministic fault injection for the e2e
	// chaos harness, gated by LLMSAFESPACES_FAULT_INJECTION. Read once at
	// wire-up; a malformed rule list is a startup error ("loud or absent").
	faultInjectionRules, err := middleware.ParseFaultInjectionRules(os.Getenv(middleware.FaultInjectionEnvVar))
	if err != nil {
		cancel()
		return nil, fmt.Errorf("fault injection disabled, refusing to start: %w", err)
	}
	if len(faultInjectionRules) > 0 {
		log.Warn("fault injection enabled — e2e chaos harness mode, never enable in production",
			"rules", len(faultInjectionRules))
	}

	var relayAdminHandler *handlers.RelayAdminHandler
	if llmClient, err := k8sClient.LlmsafespacesV1(); err == nil {
		relayAdminHandler = handlers.NewRelayAdminHandler(
			k8sClient.Clientset(),
			llmClient,
			cfg.Kubernetes.Namespace,
			routerNamespace,
			relayRouterSvcURL,
		)
		// #475: inject the logger so scrapeRouterMetrics' three error paths
		// (request build, HTTP transport, response read) and non-2xx responses
		// surface as Warn lines instead of silently-zero dashboard counters.
		relayAdminHandler.SetLogger(log)
	} else {
		log.Warn("failed to construct LlmsafespacesV1 client, relay admin routes will not be available", "error", err.Error())
	}

	// PlatformInfoHandler reads deployed Deployment image tags for the admin
	// "Versions" tab. Uses the same clientset as RelayAdminHandler and the
	// instance settings for the base-runtime default image.
	platformInfoHandler := handlers.NewPlatformInfoHandler(
		k8sClient.Clientset(),
		cfg.Kubernetes.Namespace,
		instanceSettings,
	)
	platformInfoHandler.SetLogger(log)

	// Pod-identity workspace rename (agentd rename_workspace MCP tool).
	// Same TokenReview contract as pod-bootstrap. The renamer is the
	// workspace Service; if the concrete-type assertion ever fails
	// (services.New always constructs it today), the handler is built
	// with a FAIL-CLOSED renamer that 500s loudly on every call and the
	// error is logged at boot — the route must never silently vanish
	// (review finding: wiring failures of new routes are the named
	// failure class of the wiring guards).
	var podWorkspaceRenameHandler *handlers.PodWorkspaceRenameHandler
	if wsSvc, ok := svc.Workspace.(*workspace.Service); ok {
		podWorkspaceRenameHandler = handlers.NewPodWorkspaceRenameHandlerFromClientset(
			k8sClient.Clientset(), dbSvc, wsSvc, cfg.Kubernetes.Namespace,
		)
	} else {
		log.Error("workspace-rename wiring: workspace service is not the concrete type; installing fail-closed renamer",
			errors.New("svc.Workspace type assertion failed"))
		podWorkspaceRenameHandler = handlers.NewPodWorkspaceRenameHandlerFromClientset(
			k8sClient.Clientset(), dbSvc, handlers.FailClosedRenamer{}, cfg.Kubernetes.Namespace,
		)
	}
	podWorkspaceRenameHandler.SetLogger(log)

	// Pod-identity automation CRUD (agentd trigger_/workflow_ MCP
	// tools). Delegates to the existing user handlers under the pod's
	// resolved owner; constructed whenever the user handlers exist
	// (always, today).
	var podAutomationHandler *handlers.PodAutomationHandler
	if userTriggersHandler != nil && userWorkflowsHandler != nil {
		podAutomationHandler = handlers.NewPodAutomationHandlerFromClientset(
			k8sClient.Clientset(), dbSvc, userTriggersHandler, userWorkflowsHandler, cfg.Kubernetes.Namespace,
		)
		podAutomationHandler.SetLogger(log)
		if proxyHandler != nil {
			podAutomationHandler.SetActivityRecorder(proxyHandler)
		}
		// The workspace self-refresh delegation (the agentd refresh_
		// workspace tool's fire target): the concrete Service when the
		// wiring holds, FAIL-CLOSED otherwise (the rename path's posture —
		// the route must never silently vanish, and a broken wiring must
		// be a loud 500, not a silent no-op).
		if wsSvc, ok := svc.Workspace.(*workspace.Service); ok {
			podAutomationHandler.SetWorkspaceRefresher(wsSvc)
		} else {
			log.Error("automation wiring: workspace service is not the concrete type; installing fail-closed refresher",
				errors.New("svc.Workspace type assertion failed"))
			podAutomationHandler.SetWorkspaceRefresher(handlers.FailClosedRefresher{})
		}
	}

	// Task Board engine (design 0067, #1698 Lane 1): schema-backed in
	// migration 000036, no external surface yet — the engine dark-runs
	// harmlessly with zero projects (§7). The board pool mirrors the
	// secrets pool discipline (pgx-native, traced); the reconciler sweep
	// starts in Run beside the workflow engine.
	if cfg.Board.Enabled {
		boardCfg, boardErr := newDBPoolConfig(cfg, log, "board")
		if boardErr == nil {
			// #2535: MaxConns was left at pgxpool's default
			// (max(4, runtime.NumCPU())) — on a host with NumCPU < 8
			// that is BELOW deliverLadderNudges'/dispatchQuietWakes'
			// boardNudgeDeliveryConcurrency (8), so an ordinary sweep
			// with that many concurrent lapsed-task nudges could
			// already exhaust every connection in the pool before this
			// issue's actual trigger (the stamp transaction's
			// now-removed double-acquire) ever came into it. Pinned to
			// 16 here — comfortably above the delivery concurrency
			// bound (board.EngineConfig.NudgeDeliveryConcurrency, which
			// itself defaults to and never exceeds 8) with headroom for
			// the engine's other concurrent board-pool users (the
			// dispatch drive, health reads, the HTTP handlers' board
			// reads) — rather than leaving the pool's real concurrency
			// ceiling an accident of the host's CPU count. Revisit
			// together if NudgeDeliveryConcurrency is ever raised past
			// this.
			boardCfg.MaxConns = 16
			boardPool, boardErr = pgxpool.NewWithConfig(context.Background(), boardCfg)
		}
		if boardErr != nil {
			log.Error("board engine disabled: pgxpool construction failed", boardErr)
		} else {
			engineCfg := boardEngineConfigOf(cfg)
			// The §4.4 dispatch drive: with a spawn seam installed, the
			// reconciler's sweep feeds claimable work to fresh workers
			// (event-driven with a sweep backstop — the drive runs on the
			// reconciler's OWN service). The spawner rides the workflow
			// engine's agentd node-execution class (board_spawner.go); the
			// async spawn mode detaches pod activation + charter dispatch
			// from the sweep's cadence (the guarded stamp — identity +
			// lease re-arm — lands when the session id exists; a spawn
			// that never lands heals by lease lapse).
			// #1959c: the board worker-comms delivery dependency — the
			// adapter's V1 legs behind the phrase-registry resolver (a
			// PHRASE-addressed assignee/implementer resolves to its raw
			// harness id before any opencode post; raw refs pass through).
			boardSender := newBoardResolvingSender(agentAdapter, boardPhraseLookupFor(boardPool))
			// The seamless lease's opencode adapter (design
			// reports/specs/seamless-lease-design.md): the liveness hub
			// composes the 0069 frame stream (EVERY applied pod frame —
			// tool-part STARTs included — via the usagestream observer)
			// with session_index deltas, answering the engine's three
			// harness-agnostic questions (moved / exists / anything
			// after the sentinel). The nudge sender rides the same V1
			// delivery + scope-resolution seams as the directive
			// messenger, composing the agentmessage-v1 lease-nudge
			// sentinel + the advance-or-declare-failed prose. Read-only
			// over sessionstate; Nil-inert by construction (a hub with
			// no frames and an unreadable index answers no-evidence —
			// today's wall-clock semantics).
			boardLivenessHub := newBoardLivenessHub(boardPool)
			proxyHandler.SetFrameObserver(boardLivenessHub.ObserveFrame)
			// The D6 hang's manager-facing wake store (the 2026-12-14
			// incident): the proxy sweep's escalation publishes the claim's
			// story wake through it. Constructed here (move-together with
			// the liveness hub wiring); the event publisher installs in the
			// S6 block below (the post-matcher-wrap chain).
			boardSessionHungStore = board.NewSessionHungStore(boardPool)
			proxyHandler.SetSessionHungWaker(newSessionHungWaker(boardSessionHungStore))
			// The #2047 silent-worker arm's board seam (the same
			// one-function wiring style): the proxy-side evaluator
			// gets a NARROW read lookup — in_progress assignee facts
			// per workspace — never the board service. Rides the
			// existing alert evaluation pass (no new polling loop).
			proxyHandler.SetQuietBoardLookup(newQuietBoardLookup(boardPool, boardLivenessHub))
			// The busy-gate leg (2026-10-29 live-fire: three workers
			// died mid-`sleep`-poll — silent-but-busy is alive): the
			// usagestream singleton's consult-maintained derived truth
			// feeds the wedge verdict's candidates. Late-bound closure
			// (UsageStream lazily builds the singleton; the read
			// happens per sweep, never at wiring).
			boardLivenessHub.SetBusySource(func(workspaceID, harnessSessionID string) (bool, bool) {
				return proxyHandler.UsageStream().DerivedBusy(workspaceID, harnessSessionID)
			})
			// The live-vs-restored truth legs (the 2026-12-16
			// dead-session-claim-holder leg): the watcher's phase cache
			// (Suspending/Suspended ⇒ the restored class) and the wsstate
			// ACTIVE set (the 30m-TTL, boot-epoch-converged live memory).
			// Late-bound like the busy source — construction order stays
			// free; a nil leg is honest absence.
			boardLivenessHub.SetLiveLegs(proxyHandler.GetAllKnownPhases, func(ctx context.Context, workspaceID string) (map[string]bool, bool) {
				// The dark-consult contract (the review's robustness
				// finding; board_session_live_source.go's posture): a
				// degraded consult must NOT read as an empty ACTIVE
				// set — GetActiveSessions swallows backend errors by
				// contract, so a Redis outage (or the 2s boardObserve-
				// Budget expiring mid-call) would be indistinguishable
				// from a genuinely-empty set and every indexed holder
				// under a running workspace would fabricate `restored`.
				// The closure gates on the store's own health (Ping)
				// and answers known=false on the dark path — the hub
				// renders the workspace's rows UNKNOWN and the next
				// read retries.
				st := proxyHandler.StateStore()
				if st == nil {
					return nil, false
				}
				if err := st.Ping(ctx); err != nil {
					return nil, false
				}
				ids := st.GetActiveSessions(ctx, workspaceID)
				set := make(map[string]bool, len(ids))
				for _, id := range ids {
					set[id] = true
				}
				return set, true
			})
			// S4 (design 0072): the nudge ladder's decisions publish
			// onto the per-workspace event bus — the API's FIRST bus
			// producer. The knob is ONE POSTURE with the controller's
			// agentd arming (--workspace-eventbus-addr, same Redis):
			// arm both or neither. Unarmed (nil — the default) or
			// unreachable-at-boot ⇒ nudges keep the v1 direct leg
			// verbatim and the lease-event sink is inert; a mid-flight
			// publish failure falls back per-event (the phantom-nudge
			// contract is preserved).
			boardLeaseBus := newBoardLeaseEventbus(
				cfg.Board.LeaseEventbus.Addr, cfg.Board.LeaseEventbus.Password,
				boardScopeFor(boardPool))
			// Role-only personas (owner ruling 2026-10-29, round 2):
			// the default reviewer's verdict-channel charter lives in
			// the SEEDED built-in reviewer agent role (its system
			// prompt — board.DefaultReviewerRoleSystemPrompt), so the
			// default reviewer resolves to a role deterministically.
			// Best-effort at startup: a transient DB outage must not
			// kill the api boot, and an unseeded vocabulary merely
			// leaves the default reviewer degrading to persona-less
			// (warn-logged at spawn resolution) until the next boot
			// seeds it.
			if pgOrgStore != nil {
				seedCtx, seedCancel := context.WithTimeout(context.Background(), 15*time.Second)
				if err := seedBuiltinReviewerRole(seedCtx, pgOrgStore); err != nil {
					log.Warn("board: built-in reviewer role seeding skipped", "error", err.Error())
				} else {
					log.Info("board: built-in reviewer agent role ensured (slug reviewer, verdict-channel charter as system prompt)")
				}
				// The built-in wrap-up reviewer (epic wrap-up review,
				// design §6): the wrapUpReviewer config key's default —
				// the judgment-half charter as its system prompt. Same
				// best-effort posture and idempotency as the reviewer
				// seed (platform-scope slug check; an unseeded role
				// merely leaves wrap-up resolution degrading to nil
				// with a warn until the next boot seeds it).
				if err := seedBuiltinWrapUpReviewerRole(seedCtx, pgOrgStore); err != nil {
					log.Warn("board: built-in wrap-up reviewer role seeding skipped", "error", err.Error())
				} else {
					log.Info("board: built-in wrap-up reviewer agent role ensured (slug wrapup-reviewer, judgment charter as system prompt)")
				}
				// The shipped stage-persona vocabulary (2026-11-13):
				// implementer/reviewer pairs for coding, data analysis,
				// and writing — selectable from stagePersonas without
				// authoring custom roles. Same best-effort posture and
				// idempotency as the reviewer seed (per-role no-op when
				// the platform vocabulary already carries the slug).
				if err := seedBuiltinBoardRoles(seedCtx, pgOrgStore); err != nil {
					log.Warn("board: built-in stage-persona role seeding skipped", "error", err.Error())
				}
				// The built-in orchestrator (multi-stream manager charter):
				// selectable as a workspace role on both harnesses. Same
				// best-effort posture and create-only idempotency.
				if err := seedBuiltinOrchestratorRole(seedCtx, pgOrgStore); err != nil {
					log.Warn("board: built-in orchestrator role seeding skipped", "error", err.Error())
				} else {
					log.Info("board: built-in orchestrator agent role ensured (slug orchestrator)")
				}
				seedCancel()
			}
			// The spawner's own seams, hoisted to shared locals: the
			// pod activator + agentd node executor serve BOTH the
			// fresh-worker spawn and the salvage probe (the
			// salvage-prefer terminal's production SalvageSource — the
			// same EnsureActive + sessionless script-node dispatch,
			// read-only git/GitHub questions in the workspace pod).
			boardActivator := &apiwf.K8sWorkspaceActivator{K8sClient: k8sClient, Namespace: cfg.Kubernetes.Namespace}
			boardExecutor := &apiwf.HTTPAgentExecutor{Port: 4097, PasswordProvider: proxyHandler}
			// Late-bound for the re-entry model switcher's resolveTask
			// (design 0077 §5.2): the switcher installs with spawnOpts
			// BEFORE the Service is constructed (the reconciler rides
			// the same opts); the closure reads this variable at call
			// time — boot-complete by then.
			// The worker-session retainer (#1966 owner ruling, the
			// 2026-12-21 quota update): the cap serves BOTH legs — the
			// on-create prune (the spawner's hook) AND the
			// reconciliation sweep below (the owner's requirement: the
			// quota is enforced EVENTUALLY, not only when the set grows
			// through the spawn path).
			workerRetainer := newBoardWorkerRetainer(
				workflows.NewStore(boardPool),
				func() func(ctx context.Context, workspaceID, podIP, sessionID string) bool {
					retentionLogger := &apiwf.AppEngineLogger{
						LogFn: func(msg string, kv ...any) { log.Info(msg, kv...) },
						ErrFn: func(err error, msg string, kv ...any) { log.Error(msg, err, kv...) },
					}
					retentionStore := workflows.NewStore(boardPool)
					return func(ctx context.Context, workspaceID, podIP, sessionID string) bool {
						return apiwf.DeleteSessionAuthorized(ctx, retentionLogger,
							retentionStore, proxyHandler, proxyHandler, 4097,
							workspaceID, podIP, sessionID, "board worker retention cap (#1966)")
					}
				}(),
				cfg.Board.WorkerSessionCap, cfg.Board.WorkerSessionGraceSecs,
			)
			// S8 criterion 3: the retained-worker count is displayed
			// against the retainer's own clamped cap.
			proxyHandler.SetWorkerRetentionCap(workerRetainer.cap)
			// THE RECONCILIATION SWEEP (the owner's 2026-12-21 ruling):
			// the create-triggered prune's blind spot is a cap LOWERED
			// after the fact or a worker created outside the spawn path
			// — the sweep enforces the quota EVENTUALLY: every 15m,
			// every claim-active workspace's prune runs (keepSessionID
			// empty — the oldest surplus goes first; the grace floor
			// guards the mid-lease workers; the suspended workspaces
			// have no pod to delete against and are skipped). Best-
			// effort per workspace: a failure logs and the next tick
			// converges.
			go func(retainer *boardWorkerRetainer, listWorkspaces func(ctx context.Context) ([]string, error)) {
				ticker := time.NewTicker(15 * time.Minute)
				defer ticker.Stop()
				for range ticker.C {
					sweepCtx, sweepCancel := context.WithTimeout(context.Background(), 5*time.Minute)
					wsIDs, err := listWorkspaces(sweepCtx)
					if err != nil {
						sweepCancel()
						log.Warn("board: worker retention sweep: workspace listing failed", "error", err.Error())
						continue
					}
					for _, wsID := range wsIDs {
						v1Client, v1Err := k8sClient.LlmsafespacesV1()
						if v1Err != nil {
							continue
						}
						ws, err := v1Client.Workspaces(cfg.Kubernetes.Namespace).Get(sweepCtx, wsID, metav1.GetOptions{})
						if err != nil || ws.Status.PodIP == "" {
							// No pod (suspended/booting): the pod-side
							// delete leg has no target — the next tick
							// retries when the workspace is Active.
							continue
						}
						retainer.prune(sweepCtx, wsID, ws.Status.PodIP, "")
					}
					sweepCancel()
				}
			}(workerRetainer, boardClaimWorkspaces(boardPool, proxyHandler.GetAllKnownPhases))
			spawnOpts := []board.Option{
				board.WithLivenessSource(boardLivenessHub),
				// #2470: the reconciler's index-gap sweep registers
				// board-claimed sessions the index never saw (the
				// mint-time registration above is the immediate leg;
				// this is the eventual leg — a degraded mint, a missed
				// accident path, or a pre-fix spawn heals within one
				// sweep instead of level-triggering the phantom verdict
				// forever). The SAME registration seam the spawner
				// calls — the best-effort wrapper over the design-0066
				// mint (never a board-side row write).
				board.WithSessionIndexRegistrar(sessionIndexSvc),
				// RC-C S2 (badge honesty + busy TTL): the read edge's
				// busy seam — the SAME hub, pure (no cursors): a
				// claimed row renders busy only while its assignee is
				// observed MID-TURN under a live lease; idle, unknown,
				// and lapsed claims render claimed-but-quiet.
				board.WithBusySource(boardLivenessHub),
				// #2047: the read edge's quiet/busy-seconds seam — the
				// SAME hub, same purity (the GetTask wire's net-new
				// assigneeQuietSeconds/assigneeBusySeconds fields).
				board.WithQuietSource(boardLivenessHub),
				// The live-vs-restored truth surface (the 2026-12-16
				// dead-session-claim-holder leg): the SAME hub answers
				// live/restored/gone per assignee — the board rows'
				// assigneeLiveState field, and the wake-to-restored
				// contract's truth source. The derivation's two platform
				// legs are late-bound beside the busy source below.
				board.WithLiveSource(boardLivenessHub),
				board.WithNudgeSender(newBoardNudger(boardScopeFor(boardPool), boardSender, boardLeaseBus,
					// The wake-to-restored contract (board_wake_restore.go):
					// a wake whose target is restored-but-not-running either
					// resumes it (restore-from-PVC via the spawner's own
					// activator, then deliver) or fails LOUDLY with the
					// resume remediation — never the bare not-found.
					newBoardWakeRestorer(proxyHandler.GetAllKnownPhases, boardActivator))),
				// S4: the ladder's renew/wedge/reclaim decisions project
				// onto the workspace streams post-commit (nil-receiver
				// safe: unarmed = inert, the ladder unchanged).
				board.WithLeaseEventSink(boardLeaseBus.LeaseEventSink),
				// The suspension freeze (2026-11-13/14 incident): while a
				// workspace is Suspending/Suspended its claims are frozen
				// (RC1 renews, no attempt burn) and nothing new is granted
				// into it (a spawn would auto-RESUME the workspace through
				// the activator). The adapter answers from the watcher's
				// phase cache — nil-safe and honest (an unseen workspace
				// is never frozen; today's semantics).
				board.WithSuspendSource(newBoardSuspendSource(proxyHandler.GetAllKnownPhases)),
				// The lease→session→claim-token chain reconcile (the
				// 2026-12-15 dispatch-starvation fix, resume_reconcile.go):
				// the live-process leg over the resolver host's wsstate
				// ACTIVE set — the pod's own "this session has a live
				// process" memory (admission + TTL + the boot-epoch
				// converge pass). The resolver host is constructed before
				// this point and its store swaps forward on the Redis
				// wiring, so the accessor closure reads the FINAL store at
				// call time. A dark leg (Ping failure, unwired store)
				// skips the arm's reaps — never a mass-depose on an
				// outage; a nil source would render the arm inert.
				board.WithSessionLiveSource(newBoardSessionLiveSource(resolverHost.State)),
				// The salvage-prefer terminal (the claim wait lifecycle,
				// §5): the two worker-claim exhaustion sites probe the
				// lane's leftover work through this source — the same
				// activator + node-execution seams as the spawn, asking
				// git/GitHub the three questions in the workspace pod.
				// Nil-leg failures degrade loudly to today's terminal.
				board.WithSalvageSource(newBoardSalvageSource(boardScopeFor(boardPool), boardActivator, boardExecutor)),
				board.WithWorkerSpawner(newBoardSpawner(
					boardActivator,
					boardExecutor,
					// #1966: the spawner stamps the worker-class origin
					// mark (session_origins, kind='session') on every
					// successful fresh-worker spawn — the sidebar's
					// Workers folder classifies on it. Same DB (the
					// board pool shares cfg.Database), its own pool; the
					// mark write is best-effort like every #1915 mark.
					workflows.NewStore(boardPool),
					// #2470: the spawner registers the freshly-minted
					// worker session AT THE MINT — immediately after the
					// session is created, BEFORE the claim is recorded
					// and before any surface reads it. The session index
					// is what mints the 3-word name (design 0066 §4.2's
					// single registration seam); the best-effort Register
					// wrapper never fails the spawn — a degraded mint
					// heals through the reconciler's index-gap sweep
					// (WithSessionIndexRegistrar below). Registration
					// precedes the origin mark on purpose: the index row
					// must exist before ANY surface (the Workers folder's
					// own lister included) can read the session.
					sessionIndexSvc,
					// #1966 owner ruling: the worker-session hard cap
					// (default 50) — on-create prune hard-deletes the
					// OLDEST worker sessions past it (the #1882
					// authorized core), refusing anything without a
					// worker signal (re-verified per candidate) and
					// honoring a 1h grace floor. Best-effort, detached
					// from the spawn. The logger is bound fresh here:
					// engineLogger stays nil in no-pg builds and the
					// authorized core logs failures through it.
					workerRetainer.prune,
				)),
				board.WithAsyncSpawn(),
				// Stage-persona claim-then-spawn (owner directive
				// 2026-10-24): the ONE generalized mechanism absorbed the
				// dormant parallel auto-review assignment path (#1832
				// item 5's ReviewAssigner) — a persona-bearing stage
				// entry claims the row (lease + claim token) and spawns
				// through the SAME worker spawner above; the reviewer
				// persona rides the legacy reviewColumn=auto +
				// autoAssignReviewer composition or the stagePersonas
				// config key.
				// #1747: the worker-directive seams — delete's in-flight
				// abort + pause-must-pause halt/resume delivery, both on
				// the pkg/agent adapter's session routes (no new
				// transport).
				board.WithWorkerAborter(newBoardAborter(boardScopeFor(boardPool), boardSender)),
				// #2265 M1 (design 0076 §3.3): the terminal auto-archive —
				// census-clean worker/reviewer sessions drain at story
				// close (marker → SSE frame → the pod-side release leg),
				// in-process over the same platform DB. Nil would leave
				// today's accumulation (the born-red pin's red arm).
				board.WithSessionArchiver(newBoardSessionArchiver(
					boardScopeFor(boardPool), boardSender, sessionIndexSvc, proxyHandler.PublishSessionArchived)),
				board.WithWorkerMessenger(newBoardMessenger(boardScopeFor(boardPool), boardSender)),
				// #1959: the bounce re-dispatch seam — a fail verdict's
				// fresh claim delivered to the ORIGINAL implementer's
				// existing session (the ruling's bounce-target
				// semantics); delivery failure falls back to a
				// fresh-implementer spawn inside pkg/board.
				board.WithBounceRedispatcher(newBoardRedispatcher(boardScopeFor(boardPool), boardSender)),
				// #2127: the pending-input coupling's production source —
				// the automatic user-wait. A board-spawned worker whose
				// tool call raised an unanswered permission ask gets the
				// row staged pending_input (wait_on='user', the ask named
				// in the wait_reason) on the sweep cadence: visible in
				// board_health's waiting section, the ladder suspended
				// (the RC1 scan's flag predicate), instead of the ask
				// suspending the turn invisibly until the wedge verdict
				// burns an attempt. The source reads the harness's live
				// ask registry through the same adapter + phrase
				// resolution the comms seams ride; agentd-side, the
				// PermissionAskBound resolves what stays unanswered
				// DENIED so the turn proceeds.
				board.WithPendingInputSource(newBoardPendingInputSource(agentAdapter, boardPhraseLookupFor(boardPool))),
				// #1832 WS4: the stillborn guard's evidence source —
				// the session index's message_count (positive-zero
				// refuses heartbeat extension; errors fail open).
				board.WithTurnEvidenceSource(&boardTurnEvidence{pool: boardPool}),
				// #2124: the provably-dead consult (the dead-claim
				// escape's gate + the spawn-death scan's record-gone
				// evidence) — the session index's authoritative
				// row-absent/deleted check, grace-bounded engine-side.
				// Shared by the service AND the reconciler (spawnOpts
				// feeds both).
				board.WithDeathSource(&boardDeathSource{pool: boardPool}),
				// Owner ruling 2026-10-29 (role-only): stage personas
				// are ROLE REFERENCES (the referenced role is the
				// single source of truth for model/tools/system-prompt)
				// — the directory backs set-config role validation and
				// the spawn-time canonicalization/degradation. Shared
				// by the service AND the reconciler (spawnOpts feeds
				// both).
				board.WithRoleDirectory(newBoardRoleDirectory(pgOrgStore)),
				// The #2307 model hierarchy (design 0077 §4): the
				// board's workspace-catalog seam — the write belt's
				// set-time validation and the stale stamp's consult.
				// The SAME ModelClient selection point the models
				// handler uses (the harness-dispatching routing
				// client; a pi pod's catalog rides the pi arm, an
				// opencode pod's the opencode arm); the userID is the
				// WORKSPACE'S OWNER (never an acting worker — a
				// delegated manager's set-config sees the owner's
				// catalog). Nil-inert is not an option here: a
				// deployment without the seam must REFUSE
				// model-bearing writes (the role-blind posture), so
				// the concrete is always installed.
				board.WithModelCatalogSource(&boardModelsCatalogSource{
					client: newHarnessModelsClient(
						resolverHost.GetWorkspaceHarness,
						resolverHost.GetPassword,
						newSecretsPodIPResolver(
							&k8sWorkspaceGetterAdapter{client: k8sClient, namespace: cfg.Kubernetes.Namespace},
							dbSvc, log,
						),
						log,
					),
					ownerOf: boardWorkspaceOwner(boardPool),
				}),
				// The #2307 creator-snapshot read concrete (design 0077
				// §2.3; the capture is the storage lane's, the wiring is
				// the application lane's): the DEDICATED model read —
				// agent.Adapter.SessionModelRef (the HarnessRouter
				// dispatch; the 2.x row carries no model by design, so
				// this arm is the only honest read). nil conversion is
				// the honest-absence posture (REST-created projects,
				// cold pods, a pi-down read) — the snapshot stores NULL.
				board.WithSessionModelReader(func(ctx context.Context, workspaceID, sessionID string) *board.ModelRef {
					userID, err := boardWorkspaceOwner(boardPool)(ctx, workspaceID)
					if err != nil {
						return nil
					}
					ref, err := agentAdapter.SessionModelRef(ctx, userID, workspaceID, sessionID)
					if err != nil || ref == nil || ref.ID == "" {
						return nil
					}
					return &board.ModelRef{ID: ref.ID, Provider: ref.Provider}
				}),
				// The #2307 re-entry model switcher (design 0077 §5.2),
				// installed next to the bounce re-dispatcher: the
				// existing-session arms (the bounce re-delivery, the
				// pending-input resume re-arm) compare the held
				// session's CURRENT model (the dedicated read) against
				// the story's resolved ref and fire SwitchModelAction on
				// a mismatch; same-model is the tested no-op; any
				// failure errors up (the bounce falls back to the
				// fresh-worker spawn, the resume skips). The reference
				// abiclient rides the §D1 Basic-auth twin; the endpoint
				// resolves via the same agentdEndpoint semantics the
				// proxy routes use (resolverHost.GetPassword
				// cache-first + the CRD PodIP + agentd.AgentdPort).
				// resolveTask is late-bound on boardSvc: the switcher
				// installs with spawnOpts BEFORE the Service is
				// constructed (the reconciler instance rides the same
				// opts); at call time the variable is live.
				board.WithModelSwitcher((&boardModelSwitcher{
					scope:      boardScopeFor(boardPool),
					resolveRef: newBoardResolvingSender(agentAdapter, boardPhraseLookupFor(boardPool)),
					readModel:  agentAdapter,
					resolveTask: func(ctx context.Context, taskRef string) (*board.ModelRef, error) {
						if boardSvc == nil {
							return nil, errors.New("board model switch: the board service is not wired (a switch without the resolution authority would fabricate)")
						}
						return boardSvc.ReentryModelFor(ctx, taskRef)
					},
					endpoint: func(ctx context.Context, workspaceID string) (string, string, error) {
						pw, err := resolverHost.GetPassword(ctx, workspaceID)
						if err != nil {
							return "", "", err
						}
						ws, err := (&k8sWorkspaceGetterAdapter{client: k8sClient, namespace: cfg.Kubernetes.Namespace}).GetWorkspace(ctx, workspaceID)
						if err != nil {
							return "", "", err
						}
						if ws.Status.PodIP == "" {
							return "", "", fmt.Errorf("board model switch: no pod IP for %s (phase %s)", workspaceID, ws.Status.Phase)
						}
						return fmt.Sprintf("http://%s:%d", ws.Status.PodIP, agentd.AgentdPort), pw, nil
					},
					newAct: func(httpClient *http.Client, baseURL string) actSwitcher {
						return abiclient.New(httpClient, baseURL)
					},
				}).SwitchBeforeDelivery),
			}
			// S6 (design 0072): when the board eventbus is armed the
			// §4.6 SSE projection is BUS-FIRST — one
			// board.{project}.event entry per committed row on the
			// workspace stream (plus task.{id}.stage_changed for stage
			// moves and task.{id}.stamped for landed assignee stamps),
			// served to SSE consumers by the per-replica join group
			// rendering the SAME frames through the SAME handler path.
			// The v1 point-to-point leg (installed below when no bus
			// arms) remains the verbatim fallback — unarmed default and
			// per-event publish failure — and on bus success it is NOT
			// also called: the retired leg stays retired (pinned).
			boardV1Publisher := proxyHandler.BoardEventPublisher(boardPool, log)
			var boardBusPub *boardBusPublisher
			if boardV1Publisher != nil {
				if boardBusClientS6 := newBoardBusClient(cfg.Board.Eventbus.Addr, cfg.Board.Eventbus.Password, "board events"); boardBusClientS6 != nil {
					boardBusPub = newBoardBusPublisher(boardBusClientS6, newBoardScopeCache(boardPool), boardV1Publisher)
					// The stamp projection rides the same producer (the
					// stamp writes no board_events row — the bus entry
					// is its only event surface) — appended to
					// spawnOpts BEFORE the Service/Reconciler are
					// constructed below.
					spawnOpts = append(spawnOpts, board.WithStampSink(boardBusPub.StampEventSink))
					// The SSE join runs on the app context — Shutdown's
					// cancel releases the consumers and destroys this
					// replica's groups.
					join := newBoardSSEJoin(boardBusClientS6,
						proxyHandler.BoardEventBusHandler(boardPool, log),
						DiscoverBoardWorkspaces(boardPool))
					go join.Start(ctx)
					log.Info("board: event bus wired — board events and stamps publish onto the workspace streams; SSE served from the join (design 0072 S6)")
				}
			}
			// Event-driven drive half (§4.4): work-becoming-ready actions
			// poke the queue; this consumer drives the affected project
			// immediately. The reconciler sweep is the backstop.
			boardDriveCh := make(chan string, 256)
			// The workspace model health probe (2026-12-13 incident):
			// the control-plane synthetic generation verdict surfaced in
			// board_health's default_model line. Constructed only when
			// enabled (config gate — default OFF, no surprise outbound
			// calls); the source is nil otherwise and the line is absent.
			var boardModelProbeSrc *boardModelProbe
			if cfg.ModelProbe.Enabled {
				boardModelProbeSrc = newBoardModelProbe(boardPool, cfg.ModelProbe)
				boardModelProbeInst = boardModelProbeSrc
			}
			healthOpts := []board.Option{}
			if boardModelProbeSrc != nil {
				healthOpts = append(healthOpts, board.WithModelProbeSource(boardModelProbeSrc))
			}
			// E (the 2026-12-18 incident's fail-open hole): the stale-sample
			// backstop — when the pod's pressure reporter is dead (exactly
			// the starvation shape), the controller-polled CRD memory still
			// answers, and a pod at/over the admit ratio defers mints.
			// 2026-12-27: ONE pressure hub for the API Service (where agentd's
			// samples land) and the reconciler's Service (where the sweep
			// runs the debounced backpressure state, its transition events,
			// and the ladder's lease hold) — pre-fix the two instances held
			// separate sample maps and the sweep side never saw a sample.
			boardPressureHub := board.NewPressureHub()
			pressureOpts := []board.Option{board.WithPressureHub(boardPressureHub)}
			if k8sClient != nil {
				// The same stale-sample backstop on both sides: the
				// sweep's guard verdict must be the mint sites' verdict.
				pressureOpts = append(pressureOpts, board.WithCRDMemoryProbe(
					newBoardCRDMemoryProbe(k8sClient, cfg.Kubernetes.Namespace)))
			}
			healthOpts = append(healthOpts, pressureOpts...)
			boardSvc = board.NewService(boardPool, engineCfg, append(append(spawnOpts, board.WithDriveQueue(boardDriveCh)), healthOpts...)...)
			// The worker quota's count seam (the board's live worker
			// census — the quota surface's worker leg; the owner's
			// 2026-12-21 ruling: the limits surfaced in mcp/api/sdk/ux).
			proxyHandler.SetFleetCount(boardSvc.WorkspaceFleetCount)
			// The ADMIN-CONFIGURED caps (the owner's ruling: 75/25 are
			// the defaults — the admin settings override; the chart's
			// quota knobs thread to the quota surface AND the gate).
			// The worker cap's fallback mirrors board.workerCap (the
			// operator dialing workerCap alone: the display matches
			// the enforcement — the review's divergence finding).
			quotaWorker := cfg.Board.QuotaMaxWorkerSessions
			if quotaWorker <= 0 {
				quotaWorker = cfg.Board.WorkerCap
			}
			proxyHandler.SetQuotaCaps(cfg.Board.QuotaMaxTopLevelSessions, quotaWorker)
			// tsk-fuzzy-whistle-recants: the idle-suspend veto's counts
			// source — the board Service's PendingWorkForWorkspace exposed
			// on the cluster-internal endpoint (same auth contract as the
			// org-status endpoint). Nil boardPool ⇒ handler stays nil ⇒ the
			// route is unregistered and the controller's 404 contract
			// decodes as an empty board (pre-fix semantics).
			internalBoardPendingHandler = handlers.NewInternalBoardPendingHandler(boardSvc)
			// Settings audit S3 / F6: max-active eviction bypasses the
			// controller's idle veto (explicit Spec.Suspend), so it ranks
			// candidates by the same pending-work answer itself.
			if wsSvc, ok := svc.Workspace.(*workspace.Service); ok {
				wsSvc.SetBoardPendingReader(boardSvc)
			}
			go func() {
				for {
					select {
					case <-ctx.Done():
						return
					case pid := <-boardDriveCh:
						if n, err := boardSvc.DriveProject(ctx, pid); err != nil {
							log.Error("board: event-driven dispatch failed (sweep backstop re-drives)", err, "projectID", pid)
						} else if n > 0 {
							log.Info("board: event-driven dispatch", "projectID", pid, "granted", n)
						}
					}
				}
			}()
			boardReconciler = board.NewReconciler(boardPool, engineCfg, append(append([]board.Option{}, spawnOpts...), pressureOpts...)...)
			// Design 0073 lane 1 (§3): the presence store — the
			// ground-truth publisher's tables (agentd is the only writer
			// class, via the /presence publication route installed beside
			// the board service). Row-driven consumers follow: the
			// ask-episode consult (the F2 ask_loop escalation's input)
			// and the presence watchdog (channel-down freeze/escalation
			// + the turn ceiling). A workspace that never published has
			// no rows: every consumer reads nothing and keeps today's
			// behavior verbatim (the flag-off shape is honest by data,
			// not by code path).
			boardPresenceStore := board.NewPresenceStore(boardPool)
			// The empty-turn circuit breaker's store (the 2026-12-13
			// incident arm): the claim-holder parking — installed beside
			// the presence store, the same move-together wiring.
			boardGenerationStore = board.NewGenerationStore(boardPool)
			// The seam rides the RECONCILER's service — the sweep is the
			// pendingCoupling's only caller, and the reconciler owns its
			// own Service instance (boardSvc above is the event-driven
			// drive surface; a seam installed there would never reach a
			// sweep — the CI pin caught exactly this dual-instance shape).
			boardReconciler.SetAskEpisodeSource(func(ctx context.Context, workspaceID, assigneeSession string) (int, bool) {
				row, ok, err := boardPresenceStore.RowForAssignee(ctx, workspaceID, assigneeSession,
					board.PresenceFreshnessDefault, time.Now())
				if err != nil || !ok {
					return 0, false // no row / consult failure: the arm is inert this sweep
				}
				return row.AskEpisodes, true
			})
			boardPresenceWatchdog = newBoardPresenceWatchdog(boardPool, engineCfg.LeaseDuration)
			// The logger is the shipped-posture crash fix (kind posture
			// gate, PR #2146 run 1): without it, the watchdog's first
			// scan error hit a nil logger and segfaulted the API into a
			// crash loop. The app logger satisfies the Warn/Info shape.
			boardPresenceWatchdog.setLogger(log)
			// Design 0073 lane 4b (issue #2151 Option 5 — the frontend
			// truth re-sourcing, behind the v3 flip): the handler-side
			// consumers read the SAME store — the busy-snapshot flight's
			// re-source (read leg) and the presence watcher (delta leg,
			// started in Run). One seam, one truth table; the flag off
			// (or the store unwired) keeps every one of them on today's
			// statusz path verbatim (v3-off parity).
			proxyHandler.SetPresenceSource(boardPresenceStore)
			proxyHandler.SetLadderV3(cfg.Board.LadderV3)
			// Design 0076 §4/§9: the ONE shared subscription registry — the
			// matcher's consult, the lifecycle writer, AND the surfaced arms'
			// store (the user REST surface + the internal automation twins;
			// one instance so the subscribe-time latch observer rides EVERY
			// admission, whichever surface armed the edge). Created whenever
			// the board engine is on (the surfaces' route gating — the wake
			// machinery below arms its extra legs on Redis).
			boardSubRegistry = board.NewSubscriptionStore(boardPool)
			// §4.6 SSE live feed (#1699 gap 4): committed board events
			// fan out on the user + workspace channels as board.event.
			// Fail-open by construction — nil publisher (no broker)
			// leaves writes unaffected; the UI's reseed belt covers a
			// dropped projection.
			//
			// S6 (design 0072): the install choice — bus-first when the
			// arming above wired a producer, the v1 point-to-point leg
			// verbatim otherwise (and per-event on any publish
			// failure).
			if boardPub := boardBusPublisherOrV1(boardBusPub, boardV1Publisher); boardPub != nil {
				// Design 0076 §3: the matcher wrap + the four-consumer
				// install live in installBoardSubscriptionMatcherChain —
				// ALSO called from Run() after proxyHandler.Start() mounts
				// the SSE broker (the production boot's New()-time
				// evaluation is broker-less and returns nil; the round-2
				// review's wiring finding).
				installBoardSubscriptionMatcherChain(ctx, boardMatcherInstallDeps{
					boardSubWakeStore:     boardSubWakeStore,
					boardSubRegistry:      boardSubRegistry,
					boardSubRedis:         boardSubRedis,
					boardPool:             boardPool,
					boardSvc:              boardSvc,
					boardReconciler:       boardReconciler,
					boardGenerationStore:  boardGenerationStore,
					boardSessionHungStore: boardSessionHungStore,
				}, boardPub, log)
			}
			// Design 0076 §3/§7: the wake delivery worker (the
			// ask_notify_worker shape) — a 30s pass over every board
			// workspace (DiscoverBoardWorkspaces), per pending record a
			// ChannelState ledger with backoff/MaxAttempts/TTL, delivery
			// over the SAME V1 sender the board directives ride
			// (deliverBoardTextV1's route: detached POST
			// /session/{subscriber}/message; a busy target queues at the
			// turn boundary — the queue-wait IS the wake), the stable
			// event id as the send's #2257 boundary dedup key, the 60/h
			// per-subscriber storm bound, dead-subscriber edge drops, and
			// the lazy orphan sweep. Runs whenever the outbox exists
			// (Redis wired) and the board engine is on.
			if boardSubWakeStore != nil {
				wakeWorker := newBoardWakeWorker(boardWakeWorkerDeps{
					Store:  boardSubWakeStore,
					DB:     newBoardWakeDB(boardPool, boardSvc),
					Sender: boardSender,
					Logger: log,
				})
				if wakeWorker != nil {
					go wakeWorker.Run(ctx)
					log.Info("board: subscription wake delivery worker started (design 0076)")
				}
			}
			if podAutomationHandler != nil {
				podAutomationHandler.SetBoardService(boardSvc)
				// Design 0073 lane 1 (review round: presence-store-never-
				// installed): the publication route's store — without this
				// the /presence registration 503s "store unwired" forever
				// and the publisher cadence lands nothing once the flag
				// flips. Installed beside SetBoardService: construction,
				// route registration, and the store move together.
				podAutomationHandler.SetPresenceStore(boardPresenceStore)
				podAutomationHandler.SetGenerationStore(boardGenerationStore)
				// Design 0076 §9: the internal automation twins' registry —
				// installed beside the board service (construction, route
				// registration, and the store move together, the presence
				// route's posture). The prober rides the board pool (the
				// session_index consult is board-adjacent relational state).
				podAutomationHandler.SetBoardSubscriptions(boardSubRegistry, boardPool)
			}
			// #2061/#2065 story 2: the turn-end(no-advance) consumer —
			// the usagestream fold's second observer beside the liveness
			// hub's stamp (SetFrameObserver is late-bound by design, so
			// the composite re-installs over the hub-only observer wired
			// earlier: hub stamps FIRST, byte-identical to today for
			// every frame the consumer ignores; pods cannot stream
			// before serving starts). A turn-end(no-advance) for a
			// claim-holder marks the row's lease due (one guarded write
			// — Service.ConsumeTurnEnd); the NEXT sweep runs the
			// existing quiet arms. Degraded stream ⇒ no dispatches ⇒
			// today's sweep semantics verbatim (the accelerator-never-
			// dependency posture, epic R5).
			boardTurnEnds := newBoardTurnEndConsumer(boardSvc.ConsumeTurnEnd, log)
			go boardTurnEnds.Run(ctx)
			// #2118 AC3: every ACCEPTED fold invalidates the usagestream
			// gate's derived-busy latch under both identity keys — the
			// latch cannot outlive a turn whose end just folded (the
			// next busy-flip consult re-arms it; a no-gate workspace is
			// a no-op).
			boardTurnEnds.SetBusyLatchClear(func(workspaceID, sessionID string) {
				proxyHandler.UsageStream().ClearDerivedBusy(workspaceID, sessionID)
			})
			// #2100 §1.3, claim-scoped by #2118 AC4 — the channel's
			// heartbeat in board_health: each live claim's fold stamp vs
			// the staleness bound makes a dead (or masked) fold leg read
			// DEGRADED on the surface a human actually reads; one
			// session's fold no longer clears another claim's signal.
			boardSvc.SetTurnEndFoldSource(boardTurnEnds.lastFoldFor)
			// #2152: the ask_outbox health line's source — the store's
			// per-workspace stats (pending counts with ages + the LOUD
			// expirations) rendered on the same health panel the fold
			// and presence lines ride.
			if askNotifyStore != nil {
				boardSvc.SetAskOutboxSource(askNotifyHealthSource(askNotifyStore))
			}
			boardEngineSvc = boardSvc
			boardFrameObserver := chainFrameObservers(boardLivenessHub.ObserveFrame, boardTurnEnds.ObserveFrame)
			proxyHandler.SetFrameObserver(boardFrameObserver)
			// #2118 — the claim-scoped UNGATED turn-end lane: the
			// busy-gated usagestream consumer above is opened by
			// user-activity triggers only, so a board-only workspace (a
			// spawned worker driving its session pod-locally) holds NO
			// subscription when its turn settles — the fold+cursor die
			// with the dropped gate and the turn-end is lost
			// unrecoverably (the #2100 family's remaining delivery
			// hole). The lane holds one subscription per workspace in
			// the claim registry's live set (the due-mark's own match
			// predicate, Suspending/Suspended workspaces skipped via the
			// phase cache), feeding the SAME observer composite — the
			// billing/bridge/consult legs stay on the busy-gated
			// consumer alone. R5 verbatim: resolve/stream failures retry
			// loud-once; the sweep backstop owns every gap.
			laneResolve, laneClient := proxyHandler.UsageStreamLaneSeeds()
			boardTurnEndLane := usagestream.NewLane(usagestream.LaneConfig{
				Resolve:    laneResolve,
				NewClient:  laneClient,
				Workspaces: boardClaimWorkspaces(boardPool, proxyHandler.GetAllKnownPhases),
				OnFrame:    boardFrameObserver,
				Logger:     log,
				Interval:   usagestream.DefaultLaneInterval,
			})
			go boardTurnEndLane.Run(ctx)
			// REST projection (design 0067 §4.3a, #1699 Lane 2): a thin
			// adapter over the same canonical service — the manager
			// surface at /api/v1/me/projects|epics|tasks (user-level,
			// ruling R7; worker actions stay on the internal seam).
			boardRESTHandler = handlers.NewBoardHandler(boardSvc)
			// Design 0076 §9: the user REST surface's registry (the same
			// shared store the matcher and the internal twins speak — one
			// instance, every admission rides the latch observer).
			boardRESTHandler.SetBoardSubscriptions(boardSubRegistry, boardPool)
			log.Info("board engine enabled (dispatch drive + reconciler; Lane 1 internal seam)",
				"attemptsCap", engineCfg.AttemptsCap, "leaseSeconds", cfg.Board.LeaseSeconds,
				"drrQuantum", engineCfg.DRRQuantum, "sweepSeconds", cfg.Board.SweepSeconds)
		}
	}

	// #2152 (the ask-notification outbox): the delivery worker —
	// webhook attempts with backoff, the periodic digest (email +
	// webhook; strict once-per-state-change), and the LOUD TTL
	// escalation (board event on the ask's task when board-linked,
	// session-alerts row + SSE workspace.alert always). Runs whenever
	// the store exists (Redis wired); the board seams degrade to nil
	// when the engine is off (waiting lines absent, no board-event
	// escalation — the alert surfaces still fire).
	if askNotifyStore != nil {
		askNotifyWorker := newAskNotifyWorker(askNotifyWorkerDeps{
			Store:     askNotifyStore,
			Pool:      boardPool,
			Esc:       proxyHandler,
			Cfg:       &askNotifyUserConfig{svc: userSettings},
			Waiting:   boardEngineSvc,
			Emailer:   emailService,
			EmailOn:   emailService != nil && emailService.ProviderName() != "noop",
			Owners:    dbSvc,
			UserDB:    dbSvc,
			PhraseFor: sessionIndexSvc.ResolveShortID,
			Logger:    log,
		})
		go askNotifyWorker.Run(ctx)
		log.Info("ask-notification outbox delivery worker started (#2152)")
	}

	// Pod-identity session archive/delete (agentd #1627 MCP tools).
	// Needs the concrete workspace service (the archive write path) and
	// the proxy (the hard-delete flow + SSE announcements). The
	// type-assertion failure logs LOUD — a silently nil handler drops
	// the routes and the agentd tools 404 (the rename wiring's named
	// failure class, app.go's own comment above).
	var podSessionArchiveHandler *handlers.PodSessionArchiveHandler
	var podSessionRegistryHandler *handlers.PodSessionRegistryHandler
	if wsSvc, ok := svc.Workspace.(*workspace.Service); ok {
		podSessionArchiveHandler = handlers.NewPodSessionArchiveHandlerFromClientset(
			k8sClient.Clientset(), dbSvc, wsSvc, proxyHandler, sessionIndexSvc, cfg.Kubernetes.Namespace,
		)
		podSessionArchiveHandler.SetLogger(log)
		// Design 0066 §4.3: the control-plane surface for the agentd
		// short-id replica — list (boot/on-miss pull) + register-one
		// (create_session). Same pod-identity contract; the database
		// service is the single mint owner.
		podSessionRegistryHandler = handlers.NewPodSessionRegistryHandlerFromClientset(
			k8sClient.Clientset(), dbSvc, sessionIndexSvc, dbSvc, cfg.Kubernetes.Namespace,
		)
		podSessionRegistryHandler.SetLogger(log)
		podSessionRegistryHandler.SetSessionProbe(proxyHandler.SessionProbe())
	} else {
		log.Error("session-archive wiring: workspace service is not the concrete type; the pod session routes are NOT installed",
			errors.New("svc.Workspace type assertion failed"))
	}

	// Harness catalog + enabled-set write (tsk-torrid-sapling-kicks):
	// GET /api/v1/harnesses (any user), and the agentd harness_list /
	// harness_enabled_set pod-identity routes. The catalog is the
	// workspace service's own computation (the picker offer's), the
	// write goes through the same InstanceService the admin PUT uses.
	var harnessesHandler *handlers.HarnessesHandler
	if wsSvc, ok := svc.Workspace.(*workspace.Service); ok {
		harnessesHandler = handlers.NewHarnessesHandler(wsSvc, instanceSettings)
		harnessesHandler.SetLogger(log)
		harnessesHandler.SetPodIdentityFromClientset(k8sClient.Clientset(), dbSvc, dbSvc, cfg.Kubernetes.Namespace)
	} else {
		log.Error("harnesses wiring: workspace service is not the concrete type; the harness catalog routes are NOT installed",
			errors.New("svc.Workspace type assertion failed"))
	}

	router := server.NewRouter(svc, log, proxyHandler, server.RouterConfig{
		Debug:                           cfg.Logging.Development,
		LoggingConfig:                   server.DefaultRouterConfig().LoggingConfig,
		RateLimitConfig:                 rateLimitCfg,
		PerRouteRateLimitConfig:         server.DefaultRouterConfig().PerRouteRateLimitConfig,
		SecurityConfig:                  securityCfg,
		TracingConfig:                   server.DefaultRouterConfig().TracingConfig,
		SettingsHandler:                 settingsHandler,
		InstanceSettings:                instanceSettings,
		AdminProviderCredentialsHandler: adminProvCredHandler,
		BedrockStatusHandler:            bedrockStatusHandler,
		HarnessesHandler:                harnessesHandler,
		UserProviderCredentialsHandler:  userProvCredHandler,
		ImageFactoryHandler:             imageFactoryHandler,
		ImageFactoryAdminHandler:        imageFactoryAdminHandler,
		AdminMCPServersHandler:          adminMcpHandler,
		OrgMCPServersHandler:            orgMcpHandler,
		UserMCPServersHandler:           userMcpHandler,
		UserPromptsHandler:              handlers.NewUserPromptsHandler(dbSvc),
		SecretsHandler:                  secretsHandler,
		ModelsHandler:                   modelsHandler,
		WorkspaceEnvHandler:             workspaceEnvHandler,
		UnlockDEKHandler:                unlockDEKHandler,
		OrgsHandler:                     orgsHandler,
		OrgCredentialsHandler:           orgCredsHandler,
		TerminalHandler:                 terminalHandler,
		DevPreviewHandler:               devPreviewHandler,
		PreviewOriginHandler:            previewOriginHandler,
		ConfigPlane:                     configPlaneNotifier(configPlaneFanOut),
		AgentReloadHandler:              agentReloadHandler,
		DiskRecoverHandler:              diskRecoverHandler,
		FsAuditHandler:                  fsAuditHandler,
		BulkReloadHandler:               bulkReloadHandler,
		UsageHandler:                    usageHandler,
		WebhookHandler:                  webhookHandler,
		InvitationsHandler:              invitationsHandler,
		EmailHandler:                    emailHandler,
		EmailVerifyHandler:              emailVerifyHandler,
		PasswordResetHandler:            passwordResetHandler,
		PolicyHandler:                   policyHandler,
		PromptHandler:                   promptHandler,
		AgentRoleHandler:                agentRoleHandler,
		AuditHandler:                    auditHandler,
		RelayAdminHandler:               relayAdminHandler,
		PlatformInfoHandler:             platformInfoHandler,
		AdminSessionHandler:             adminSessionHandler,
		AdminWorkspaceDefaultsHandler:   adminWorkspaceDefaultsHandler,
		AuthorityFlipHandler:            handlers.NewAuthorityFlipHandler(proxyHandler, log),
		PlatformAdminHandler:            platformAdminHandler,
		InternalOrgStatusHandler:        internalOrgStatusHandler,
		InternalLLMProvidersHandler:     internalLLMProvidersHandler,
		InternalBoardPendingHandler:     internalBoardPendingHandler,
		PodBootstrapHandler:             podBootstrapHandler,
		PodWorkspaceRenameHandler:       podWorkspaceRenameHandler,
		PodAutomationHandler:            podAutomationHandler,
		PodSessionArchiveHandler:        podSessionArchiveHandler,
		PodSessionRegistryHandler:       podSessionRegistryHandler,
		SSOHandler:                      ssoHandler,
		LoginDiscoveryHandler:           loginDiscoveryHandler,
		PasskeyHandler:                  passkeyHandler,
		PasskeyDefaultSignup:            cfg.Passkey.DefaultSignup,
		UserWorkflowsHandler:            userWorkflowsHandler,
		OrgWorkflowsHandler:             orgWorkflowsHandler,
		UserTriggersHandler:             userTriggersHandler,
		OrgTriggersHandler:              orgTriggersHandler,
		WebhookReceiverHandler:          webhookReceiverHandler,
		BoardHandler:                    boardRESTHandler,
		CookieName:                      cfg.Auth.CookieName,
		CookieDomain:                    cfg.OrgSubdomainRouting.CookieDomain,
		OrgSubdomainBaseDomain:          cfg.OrgSubdomainRouting.BaseDomain,
		FaultInjectionRules:             faultInjectionRules,
		Turnstile: server.TurnstileRouterConfig{
			Enabled:   cfg.Turnstile.Enabled,
			SecretKey: cfg.Turnstile.SecretKey,
			VerifyURL: cfg.Turnstile.VerifyURL,
		},
	})

	httpServer := &http.Server{
		Addr:    fmt.Sprintf("%s:%d", cfg.Server.Host, cfg.Server.Port),
		Handler: router,
		// Slowloris hardening: cap header read time. Body read +
		// response write are bounded by per-handler logic; the API has
		// long-lived SSE endpoints so we deliberately do NOT set
		// ReadTimeout/WriteTimeout at the server level.
		ReadHeaderTimeout: 10 * time.Second,
	}

	// Epic-71 / 0c: the canary service. A construction error fails boot
	// (validateCanary owns the operator-reachable partial states; an
	// error here is a wiring defect — never silently disable an
	// explicitly-enabled canary).
	canarySvc, err := newCanaryService(cfg, k8sClient, log)
	if err != nil {
		cancel()
		return nil, fmt.Errorf("canary service: %w", err)
	}

	readinessBeat, err := newReadinessBeat(cfg, log)
	if err != nil {
		cancel()
		return nil, err
	}

	return &App{
		readinessBeat:         readinessBeat,
		config:                cfg,
		logger:                log,
		router:                router,
		server:                httpServer,
		k8sClient:             k8sClient,
		services:              svc,
		proxyHandler:          proxyHandler,
		agentReloadHandler:    agentReloadHandler,
		bulkReloadHandler:     bulkReloadHandler,
		sessionIndexSvc:       sessionIndexSvc,
		sessionAlertsSvc:      sessionAlertsSvc,
		instanceSettings:      instanceSettings,
		userSettings:          userSettings,
		asyncAudit:            asyncAudit,
		secretsPool:           secretsPool,
		pendingOrgCleaner:     pendingOrgCleaner,
		jwtSessionJanitor:     jwtSessionJanitor,
		secretsReconcile:      secretsReconcileSvc,
		configPlane:           configPlaneFanOut,
		agentPusher:           agentPusherSvc,
		keyRewrapSvc:          keyRewrapSvc,
		wfReconciler:          wfReconciler,
		wfScheduler:           wfScheduler,
		boardReconciler:       boardReconciler,
		imageBuildReconciler:  imageBuildReconciler,
		imageFactorySel:       imageFactorySel,
		boardPresenceWatchdog: boardPresenceWatchdog,
		boardModelProbe:       boardModelProbeInst,
		boardPool:             boardPool,
		canarySvc:             canarySvc,
		invitationsHandler:    invitationsHandler,
		emailService:          emailService,
		emailHandler:          emailHandler,
		emailVerifyHandler:    emailVerifyHandler,
		dekCacheClient:        dekCacheClient,
		boardSvc:              boardSvc,
		boardSubWakeStore:     boardSubWakeStore,
		boardSubRegistry:      boardSubRegistry,
		boardSubRedis:         boardSubRedis,
		boardGenerationStore:  boardGenerationStore,
		boardSessionHungStore: boardSessionHungStore,
		shutdownCh:            make(chan struct{}),
		ctx:                   ctx,
		cancel:                cancel,
	}, nil
}

// boardMatcherInstallDeps carries the pieces the publisher-chain
// install touches: the matcher's registry/redis/pool inputs and the
// four post-commit consumers. New() builds it from its construction
// locals; Run() builds the identical shape from the SAME instances
// (hoisted to App fields) after proxyHandler.Start() mounts the SSE
// broker.
type boardMatcherInstallDeps struct {
	boardSubWakeStore     *boardsubwake.Service
	boardSubRegistry      *board.SubscriptionStore
	boardSubRedis         *redis.Client
	boardPool             *pgxpool.Pool
	boardSvc              *board.Service
	boardReconciler       *board.Reconciler
	boardGenerationStore  *board.GenerationStore
	boardSessionHungStore *board.SessionHungStore
}

// installBoardSubscriptionMatcherChain wraps the given event publisher
// with the design-0076 board-subscription matcher and installs the
// chain on the four post-commit consumers (the engine, the reconciler,
// the generation-health store, and the D6 session-hung store — the
// session-hung store is reached through the App receiver).
//
// Called from TWO boot legs (the round-2 review's production wiring
// fix): New() passes the construction-time posture (the bus-armed
// publisher or the v1 leg — nil when the SSE broker is unmounted, which
// is EVERY production construction: the broker mounts inside
// proxyHandler.Start(), so the eager BoardEventPublisher evaluation
// returned nil and this install skipped for the life of the process —
// the D6 wake and every board event projection were dead on the wire
// while the escalation logged "published"); Run() re-evaluates AFTER
// Start() and calls this with the now-live publisher. Idempotent by
// construction: the setters replace, the latch observer re-arms, the
// reconciliation is init-if-absent and best-effort.
func installBoardSubscriptionMatcherChain(ctx context.Context, deps boardMatcherInstallDeps, boardPub board.EventPublisher, log *logger.Logger) {
	if boardPub == nil {
		return
	}
	if deps.boardSubWakeStore != nil {
		// The ONE shared registry store (the surfaces' store — the
		// matcher wrap and the surfaced arms share it, so the
		// subscribe-time latch observer rides every admission).
		boardSubMatcherDB := newBoardSubMatcherDB(deps.boardSubRegistry, deps.boardPool)
		boardSubLatches := newBoardFlipLatches(deps.boardSubRedis)
		deps.boardSubRegistry.SetSubscribeObserver(boardSubscriptionLatchInit(boardSubMatcherDB, boardSubLatches, log))
		subMatcher := newBoardSubscriptionMatcher(ctx, boardSubscriptionMatcherDeps{
			Next:    boardPub,
			DB:      boardSubMatcherDB,
			Outbox:  deps.boardSubWakeStore,
			Latches: boardSubLatches,
			Logger:  log,
		})
		if subMatcher != nil {
			// The boot latch reconciliation (§5b): initialize missing
			// flip latches from the entities' current state —
			// init-if-absent, never clobbering a live latch. Bounded,
			// best-effort (a failure warns; the lazy evaluation
			// initializes on first sight).
			go func() {
				rctx, cancel := context.WithTimeout(ctx, 30*time.Second)
				defer cancel()
				if err := subMatcher.ReconcileLatches(rctx); err != nil {
					log.Warn("board: subscription flip-latch boot reconciliation did not finish (lazy initialization covers it)", "error", err.Error())
				}
			}()
			boardPub = subMatcher.Publisher()
			log.Info("board: subscription matcher wired onto the event publisher chain (design 0076)")
		}
	}
	deps.boardSvc.SetEventPublisher(boardPub)
	deps.boardReconciler.SetEventPublisher(boardPub)
	// The breaker's platform arm publishes its audit event on the
	// SAME (post-matcher-wrap) chain — the escalation park's
	// subscriber wake rides the matcher (2026-12-13 incident).
	deps.boardGenerationStore.SetEventPublisher(boardPub)
	// The D6 hang's manager wake rides the SAME chain (the 2026-12-14
	// incident: the sweep's session_hung event fans out through the
	// subscription matcher).
	deps.boardSessionHungStore.SetEventPublisher(boardPub)
}

// installBoardEventChainPostStart re-runs the publisher-chain install
// AFTER proxyHandler.Start() has mounted the SSE broker (Run()'s boot
// order — Start runs after New()'s eager evaluation, so the
// construction-time install ran against a nil publisher and skipped).
// The re-evaluation sees the mounted broker and arms the chain. The
// bus posture stays as constructed (the stamp sink rode the spawn
// options at construction; re-arming the bus mid-process is not
// attempted) — the v1 point-to-point leg is the documented fallback
// posture and carries the full fan-out.
func (a *App) installBoardEventChainPostStart() {
	if a.proxyHandler == nil || a.boardPool == nil || a.boardSvc == nil {
		return
	}
	boardPub := a.proxyHandler.BoardEventPublisher(a.boardPool, a.logger)
	if boardPub == nil {
		return
	}
	installBoardSubscriptionMatcherChain(a.ctx, boardMatcherInstallDeps{
		boardSubWakeStore:     a.boardSubWakeStore,
		boardSubRegistry:      a.boardSubRegistry,
		boardSubRedis:         a.boardSubRedis,
		boardPool:             a.boardPool,
		boardSvc:              a.boardSvc,
		boardReconciler:       a.boardReconciler,
		boardGenerationStore:  a.boardGenerationStore,
		boardSessionHungStore: a.boardSessionHungStore,
	}, boardPub, a.logger)
}

func (a *App) Run() error {
	if err := a.services.Start(); err != nil {
		return fmt.Errorf("failed to start services: %w", err)
	}

	// Start the dependency health probe so llmsafespaces_dependency_up
	// and the db-pool gauges have a continuous signal independent of
	// request traffic. Constructed here (not in New) so we have access
	// to the already-initialized services.
	if dbSvc, ok := a.services.Database.(*database.Service); ok {
		deps := map[string]health.Pingable{
			"postgres": dbSvc,
		}
		if cacheSvc, ok := a.services.Cache.(*cache.Service); ok {
			deps["redis"] = cacheSvc
		}
		a.healthChecker = health.NewChecker(a.logger, health.Config{
			Dependencies: deps,
			PoolSource:   dbSvc.DB,
		})
		a.healthChecker.Start(a.ctx)
	}

	// Disabled: self-service org creation removed. Re-enable when billing portal ships.
	// if a.pendingOrgCleaner != nil {
	// 	go a.pendingOrgCleaner.Run(a.ctx)
	// 	a.logger.Info("pending org cleanup cron started", "interval", "1h", "maxAge", "7d")
	// }

	// Epic 56: prune expired jwt_sessions rows on a 60s cron. Started
	// here (after dependencies are healthy) so a transient PG outage at
	// boot doesn't prevent the API from coming up. The janitor's
	// runOnce is internally tolerant of store errors — it retries on
	// the next tick.
	if a.jwtSessionJanitor != nil {
		go a.jwtSessionJanitor.Run(a.ctx)
		a.logger.Info("jwt_sessions janitor started", "interval", secrets.DefaultJWTSessionJanitorInterval.String())
	}

	// Epic-71 / 0c (#1312): the metrics-only canary probe runner.
	// Janitor lifecycle — Stop is the root-context cancel in Shutdown.
	// Nil unless the knob is on (nil-service gating); every replica may
	// run it: probes are idempotent reads/absence-resolves on synthetic
	// ids, and per-replica series expose replica-local network paths.
	if a.readinessBeat != nil {
		go a.readinessBeat.Run(a.ctx)
		a.logger.Info("readiness heartbeat started",
			"interval", a.config.ReadinessHeartbeat.Interval.String(),
			"namespace", a.config.ReadinessHeartbeat.Namespace,
			"cluster", a.config.ReadinessHeartbeat.Cluster)
	}

	if a.canarySvc != nil {
		go a.canarySvc.Run(a.ctx)
		a.logger.Info("canary probe service started",
			"interval", a.config.Canary.Interval.String(),
			"timeout", a.config.Canary.Timeout.String(),
			"classes", len(a.config.Canary.Classes))
	}

	// US-70.4: start the user_keys re-wrap reconciler (immediate startup
	// pass + one pass per configured period). Ordering: after the
	// secrets services above; when US-70.3's secrets reconcile loop
	// lands in this tree, this must remain AFTER it so healed rows
	// converge through the delivery reconcile in the same boot. Stop is
	// the root-context cancel in Shutdown (the janitor lifecycle
	// pattern — no explicit Stop call needed).
	if a.keyRewrapSvc != nil {
		go a.keyRewrapSvc.Run(a.ctx)
	}

	// Epic 64: Start the workflow engine (reconciler + scheduler) as background
	// goroutines. These run in the API server, not the controller — the API has
	// the pgxpool, K8s client, and HTTP connectivity to workspace pods. FOR
	// UPDATE SKIP LOCKED provides multi-replica safety without leader election.
	if a.wfReconciler != nil {
		go func() {
			if err := a.wfReconciler.Start(a.ctx); err != nil {
				a.logger.Error("workflow reconciler stopped", err)
			}
		}()
		go func() {
			if err := a.wfScheduler.Start(a.ctx); err != nil {
				a.logger.Error("workflow scheduler stopped", err)
			}
		}()
		a.logger.Info("workflow engine started (reconciler + scheduler)")
	}

	// Image-factory build reconciler (design §3.5): every replica runs it;
	// FOR UPDATE SKIP LOCKED + guarded transitions arbitrate. Run returns
	// at once (logged) when the provider needs no polling or deadline.
	if a.imageBuildReconciler != nil {
		go a.imageBuildReconciler.Run(a.ctx)
	}
	// Design §3.6 step 5: one non-fatal readiness probe for an explicitly
	// selected provider (the legacy path keeps today's no-call boot).
	if sel := a.imageFactorySel; sel.Explicit && sel.Provider != nil {
		go probeImageFactoryProvider(a.ctx, sel.Provider, a.logger, sel.Health.RecordProbe)
	}

	// Board reconciler (design 0067 §4.5): the convergence sweep. Any API
	// replica may run it — SKIP LOCKED + guarded writes arbitrate without
	// leader election (the workflow-engine lifecycle pattern). Crash
	// safety is by construction: deterministic event ids replay to the
	// same state (§6 invariant 4).
	if a.boardReconciler != nil {
		go func() {
			if err := a.boardReconciler.Start(a.ctx); err != nil {
				a.logger.Error("board reconciler stopped", err)
			}
		}()
		a.logger.Info("board reconciler started")
	}

	// Design 0073 lane 1: the presence watchdog — channel-down freeze +
	// escalation (never silent, never a kill) and the turn ceiling's
	// stuck_turn owner question. Any replica may run it (idempotent,
	// keyed writes); row-driven, so a never-published workspace is
	// feature-off, never a false channel-down.
	if a.boardPresenceWatchdog != nil {
		go a.boardPresenceWatchdog.Run(a.ctx)
		a.logger.Info("board presence watchdog started")
	}

	// The workspace model health probe (2026-12-13 incident): the
	// default_model line's prober loop. One instance; the verdict is
	// cached for the health reads (never a completion call inside a
	// board read).
	if a.boardModelProbe != nil {
		go a.boardModelProbe.Start(a.ctx)
		a.logger.Info("board model probe started")
	}

	// Design 0073 lane 4b (issue #2151 Option 5, the delta leg): the
	// API presence watcher — ONE 2s watermark poll per replica, a
	// stateless diff-over-rows emitting session.status deltas on
	// transitions. RunPresenceWatcher is inert when unwired or v3-off
	// (deltas then flow from the usagestream gate's bridge exactly as
	// today); any replica may run it — duplicate-safe across the two
	// API replicas (the board_sse fail-open precedent: the frontend's
	// per-session EventID ordering absorbs a duplicate delta).
	if a.proxyHandler != nil {
		go a.proxyHandler.RunPresenceWatcher(a.ctx)
		a.logger.Info("presence watcher started (lane 4b, v3-gated)")
	}

	// Seed instance settings defaults (idempotent, may upgrade an
	// untouched superseded default), THEN load the cache, so the first
	// reads see the upgraded rows (settings.SeedThenLoad).
	if result, err := settings.SeedThenLoad(a.ctx, a.services.Database.(*database.Service), a.instanceSettings, a.logger); err != nil {
		a.logger.Warn("Settings seed failed", "error", err.Error())
	} else {
		a.logger.Info("Settings seed complete", "inserted", result.Inserted, "skipped", result.Skipped, "upgraded", result.Upgraded, "orphaned", len(result.Orphaned))
	}

	if err := a.k8sClient.Start(); err != nil {
		_ = a.services.Stop()
		return fmt.Errorf("failed to start Kubernetes client: %w", err)
	}

	if err := a.proxyHandler.Start(); err != nil {
		a.k8sClient.Stop()
		_ = a.services.Stop()
		return fmt.Errorf("failed to start proxy handler: %w", err)
	}

	// The board event publisher chain installs HERE (the round-2 review's
	// production wiring fix): Start() just mounted the SSE broker, and
	// New()'s eager BoardEventPublisher evaluation ran BEFORE that mount —
	// nil — so the construction-time install skipped and every board
	// event projection (story transitions, the D6 session-hung wake) was
	// dead on the wire for the life of the process while the escalation
	// logged "published". The re-evaluation sees the mounted broker and
	// installs the matcher-wrapped chain.
	a.installBoardEventChainPostStart()

	// Story CF1: drain the config plane's notify queue (stops with a.ctx).
	if a.configPlane != nil {
		go a.configPlane.Run(a.ctx)
	}

	// US-70.3: start the secrets-delivery reconcile loop after the K8s
	// client and services are up. The immediate first pass heals
	// divergence that accumulated overnight (pods unreachable at
	// revoke, missed notifies).
	if a.secretsReconcile != nil {
		if err := a.secretsReconcile.Start(a.ctx); err != nil {
			a.logger.Error("failed to start secrets reconcile loop", err)
		} else {
			a.logger.Info("secrets reconcile loop started",
				"interval", secretsreconcile.IntervalFromEnv(secretsreconcile.DefaultInterval).String())
		}
	}

	// Epic 27a/27b: wire the broker into the reload handlers (drain mode
	// polls statusz since the tracker retirement).
	if a.agentReloadHandler != nil {
		if b := a.proxyHandler.GetBroker(); b != nil {
			a.agentReloadHandler.SetBrokerPublisher(b)
			if a.bulkReloadHandler != nil {
				a.bulkReloadHandler.SetBrokerPublisher(b)
			}
		}
	}

	// US-69.11: wire the usage stream's billing sinks (the busy-gated ABI
	// consumer replaces the SSE tracker as the token-usage source; the
	// deterministic idempotency keys make multi-replica billing
	// exactly-once via usage_events' unique constraint).
	if metricsSvc, ok := a.services.Metrics.(*metrics.Service); ok {
		meteringSvc := a.services.Metering
		ph := a.proxyHandler
		ph.SetUsageBilling(func(modelID, providerID string, inputTokens, outputTokens int64, costDollars float64) {
			metricsSvc.RecordInference(modelID, providerID, inputTokens, outputTokens, costDollars)
		}, func(evt types.UsageEvent) {
			if meteringSvc == nil {
				return
			}
			meteringSvc.Record(evt)
		})
	}

	// Epic 27b US-27b.5: Wire agent state checker into proxy for chat error enrichment.
	// dbSvc is referenced via services; use a type assertion to get the concrete type
	// which implements AgentStateChecker (GetLastCredentialChangedAt).
	if dbSvc, ok := a.services.Database.(*database.Service); ok {
		a.proxyHandler.SetAgentStateChecker(dbSvc)
	}

	if err := a.sessionIndexSvc.Start(); err != nil {
		_ = a.proxyHandler.Stop()
		a.k8sClient.Stop()
		_ = a.services.Stop()
		return fmt.Errorf("failed to start session index: %w", err)
	}

	if err := a.sessionAlertsSvc.Start(); err != nil {
		_ = a.sessionAlertsSvc.Stop()
		_ = a.sessionIndexSvc.Stop()
		_ = a.proxyHandler.Stop()
		a.k8sClient.Stop()
		_ = a.services.Stop()
		return fmt.Errorf("failed to start session alerts: %w", err)
	}

	a.logger.Info("Starting HTTP server", "address", a.server.Addr)

	if err := a.server.ListenAndServe(); err != nil && err != http.ErrServerClosed {
		return fmt.Errorf("server error: %w", err)
	}

	return nil
}

// crdDiskUsage sources workspace disk usage for the system-notice
// decorator (#944) from the Workspace CRD status — the same numbers the
// controller mirrors from agentd /v1/statusz and the frontend renders.
// No new telemetry; read failures fail open inside the decorator.
type crdDiskUsage struct {
	k8s       *kubernetes.Client
	namespace string
}

var _ systemnotices.WorkspaceDiskUsage = (*crdDiskUsage)(nil)

func (c *crdDiskUsage) DiskUsage(ctx context.Context, workspaceID string) (int64, int64, time.Time, error) {
	v1Client, err := c.k8s.LlmsafespacesV1()
	if err != nil {
		return 0, 0, time.Time{}, fmt.Errorf("disk usage: llmsafespaces client: %w", err)
	}
	ws, err := v1Client.Workspaces(c.namespace).Get(ctx, workspaceID, metav1.GetOptions{})
	if err != nil {
		return 0, 0, time.Time{}, fmt.Errorf("disk usage: get workspace %s: %w", workspaceID, err)
	}
	// #2291: DiskUsedAt is the successful-poll timestamp of the mirror.
	// A zero value (never scraped) reads as stale and suppresses the
	// notice — fail-safe, same as a read error.
	var observedAt time.Time
	if ws.Status.DiskUsedAt != nil {
		observedAt = ws.Status.DiskUsedAt.Time
	}
	return ws.Status.DiskUsedBytes, ws.Status.DiskTotalBytes, observedAt, nil
}

func (a *App) Shutdown() error {
	a.logger.Info("Shutting down application")

	a.cancel()

	// Stop the dependency probe before the rest of the shutdown so the
	// loop is not still pinging dependencies as their connections are
	// closing. Stop is idempotent and safe even if Run never made it
	// past health-checker construction.
	if a.healthChecker != nil {
		a.healthChecker.Stop()
	}

	ctx, cancel := context.WithTimeout(context.Background(), a.config.Server.ShutdownTimeout)
	defer cancel()

	if err := a.server.Shutdown(ctx); err != nil {
		a.logger.Error("HTTP server shutdown error", err)
	}

	if err := a.proxyHandler.Stop(); err != nil {
		a.logger.Error("Proxy handler shutdown error", err)
	}

	if err := a.sessionIndexSvc.Stop(); err != nil {
		a.logger.Error("Session index shutdown error", err)
	}

	if err := a.sessionAlertsSvc.Stop(); err != nil {
		a.logger.Error("Session alerts shutdown error", err)
	}

	// Stop the secrets reconcile loop before the K8s client and DB pool
	// it reads from go away.
	if a.secretsReconcile != nil {
		if err := a.secretsReconcile.Stop(); err != nil {
			a.logger.Error("Secrets reconcile shutdown error", err)
		}
	}

	// M2: cancel any pending deferred notify retries (and wait for one
	// already in flight) before the pod resolver / password provider
	// they depend on tear down.
	if a.agentPusher != nil {
		a.agentPusher.Stop()
	}

	// Drain pending audit entries before tearing down the DB pool so
	// pending writes get a fair chance to land.
	if a.asyncAudit != nil {
		a.asyncAudit.Stop()
		stats := a.asyncAudit.Stats()
		a.logger.Info("Async audit logger drained",
			"written", stats.Written, "dropped", stats.Dropped, "failed", stats.Failed)
	}

	// Close the secrets pgxpool and Redis DEK cache last so any
	// last-millisecond audit write through asyncAudit.run() above
	// could complete. Both are nil-safe; we still nil-check for
	// belt-and-braces against future "secrets disabled" config paths.
	if a.secretsPool != nil {
		a.secretsPool.Close()
	}
	if a.dekCacheClient != nil {
		if err := a.dekCacheClient.Close(); err != nil {
			a.logger.Error("Redis DEK cache close error", err)
		}
	}

	a.k8sClient.Stop()

	if a.boardPool != nil {
		a.boardPool.Close()
	}

	if err := a.services.Stop(); err != nil {
		a.logger.Error("Services shutdown error", err)
	}

	a.logger.Info("Application shutdown complete")
	return nil
}

// validateMasterSecret verifies the master KEK is configured and usable.
// Source preference (US-50.1): the file mount (LLMSAFESPACES_MASTER_SECRET_FILE)
// is the modern, /proc-safe delivery; the legacy value env vars
// (LLMSAFESPACES_MASTER_SECRET / LLMSAFESPACES_DEK_MASTER_KEY) are retained for
// one release and log a deprecation Warn when relied upon.
func validateMasterSecret(log *logger.Logger) error {
	// 1) File mount path (preferred). If the path env is set, every referenced
	//    file must exist and decode to >=32 bytes; a configured-but-broken
	//    mount is a startup error, not a silent fallback.
	if fileEnv := os.Getenv(masterSecretFileEnv); fileEnv != "" {
		materials := loadMasterSecretMaterials()
		if len(materials) == 0 {
			return fmt.Errorf(
				"%s is set to %q but no readable key file was found; "+
					"verify the mounted Secret volume; refusing to start without a DEK encryption key",
				masterSecretFileEnv, fileEnv)
		}
		// The active material is the highest version (last file per the US-50.4
		// rotation-window convention); validate its length.
		active := materials[len(materials)-1]
		if len(active) < 32 {
			log.Warn("master KEK file material is too short for AES-256-GCM",
				"decoded_bytes", len(active), "required_bytes", 32, "source", masterSecretFileEnv)
			return fmt.Errorf(
				"master KEK from %s decodes to %d bytes; minimum is 32 (AES-256-GCM key size)",
				masterSecretFileEnv, len(active))
		}
		// File source is healthy. If a legacy value env var is ALSO set, warn: it
		// is unused at runtime (the file wins) but still exposes the KEK value in
		// /proc/1/environ, defeating H1. Operators should remove it. Check BOTH
		// legacy var names so a migration from either is flagged.
		if os.Getenv(masterSecretValueEnv) != "" {
			log.Warn("LLMSAFESPACES_MASTER_SECRET env var is set but ignored because the file mount takes precedence; remove it to avoid exposing the KEK in /proc/1/environ",
				"source", masterSecretFileEnv)
		}
		if os.Getenv(masterSecretLegacyEnv) != "" {
			log.Warn("LLMSAFESPACES_DEK_MASTER_KEY env var is set but ignored because the file mount takes precedence; remove it to avoid exposing the KEK in /proc/1/environ",
				"source", masterSecretFileEnv)
		}
		return nil
	}

	// 2) Legacy value env vars (deprecated). Log a Warn so operators move to
	//    the file mount; only warn when the value is actually present.
	masterRaw := os.Getenv(masterSecretValueEnv)
	if masterRaw == "" {
		masterRaw = os.Getenv(masterSecretLegacyEnv)
	}
	if masterRaw == "" {
		return errors.New(
			"master KEK is required but not configured. Set LLMSAFESPACES_MASTER_SECRET_FILE " +
				"(file mount, preferred) or LLMSAFESPACES_MASTER_SECRET (deprecated env var); " +
				"refusing to start without DEK encryption at rest in Redis. " +
				"Generate one with: openssl rand -hex 32")
	}
	log.Warn("master KEK delivered via env var is deprecated; use the file mount (masterSecret.deliveryMethod defaults to file in the Helm chart). See pkg/secrets/README.md.",
		"source", "env")

	var master []byte
	if decoded, err := hex.DecodeString(masterRaw); err == nil {
		master = decoded
	} else {
		master = []byte(masterRaw)
	}

	if len(master) < 32 {
		log.Warn("LLMSAFESPACES_MASTER_SECRET is set but too short for AES-256-GCM",
			"decoded_bytes", len(master), "required_bytes", 32)
		// masterRaw is intentionally NOT included in the error message or log.
		return fmt.Errorf(
			"LLMSAFESPACES_MASTER_SECRET decodes to %d bytes; minimum is 32 (AES-256-GCM key size). "+
				"Use at least 32 bytes (e.g. 64 hex chars, or 32+ alphanumeric chars)",
			len(master))
	}
	return nil
}

// buildRelayChecker creates a RelayStateChecker that reads the relay
// injection state from the agentd admin port (/v1/readyz). The checker
// resolves podIP + bearer candidates internally, keeping the ModelsHandler
// free of pod/auth concerns (US-29.5 design). Candidates: distinct admin
// token first, workspace password fallback (#887 D5.1 mixed fleet).
func buildRelayChecker(
	ipResolver handlers.PodIPResolver,
	bearerGetter func(context.Context, string) ([]string, error),
) handlers.RelayStateChecker {
	return newRelayChecker(&http.Client{Timeout: 5 * time.Second}, agentd.AgentdAdminPort, ipResolver, bearerGetter)
}

// readyzReadLimit bounds the /v1/readyz response read. readyz is a tiny
// envelope (a bool plus small fields); 16 KiB is ample and matches the
// precedent set by the statusz decoder in proxy_events.go. Worklog 0372
// (H4): the limit was dropped during the US-29.5 extraction, leaving the
// decoder exposed to an unbounded body.
const readyzReadLimit = 16 * 1024

// newRelayChecker is the testable core of buildRelayChecker. The port and
// http.Client are injected so tests can target an httptest server and
// verify the read limit without binding the real agentd admin port.
func newRelayChecker(
	client *http.Client,
	port int,
	ipResolver handlers.PodIPResolver,
	bearerGetter func(context.Context, string) ([]string, error),
) handlers.RelayStateChecker {
	return func(ctx context.Context, userID, workspaceID string) bool {
		podIP, err := ipResolver.GetWorkspacePodIP(ctx, userID, workspaceID)
		if err != nil || podIP == "" {
			return false
		}
		bearers, err := bearerGetter(ctx, workspaceID)
		if err != nil || len(bearers) == 0 {
			return false
		}
		url := fmt.Sprintf("http://%s:%d/v1/readyz", podIP, port)
		resp, err := handlers.GetWithBearers(ctx, client, url, bearers)
		if err != nil {
			return false
		}
		defer func() { _ = resp.Body.Close() }()
		if resp.StatusCode != http.StatusOK {
			return false
		}
		var readyz struct {
			RelayInjected bool `json:"relay_injected"`
		}
		if json.NewDecoder(io.LimitReader(resp.Body, readyzReadLimit)).Decode(&readyz) != nil {
			return false
		}
		return readyz.RelayInjected
	}
}

// initEmailStack constructs the EmailService, EmailHandler, and
// PasswordResetHandler. Extracted from New() to keep it under the funlen
// limit. Returns an error if the email provider is misconfigured (SES
// requires fromAddress + baseUrl); the caller must propagate it to fail
// fast at boot.
func initEmailStack(
	cfg *config.Config,
	svc *services.Services,
	dbSvc *database.Service,
	keyService *secrets.KeyService,
	log *logger.Logger,
) (*emailsvc.Service, *handlers.EmailHandler, *handlers.PasswordResetHandler, error) {
	mailer, err := newEmailMailer(cfg)
	if err != nil {
		return nil, nil, nil, err
	}
	emailService := emailsvc.NewService(mailer, cfg.Email.BaseURL, cfg.Email.Provider)
	emailHandler := handlers.NewEmailHandler(emailService, svc.GetRateLimiter(), log)

	emailTokenStore := database.NewPgEmailTokenStore(dbSvc.DB)
	var sessionRevoker interface {
		RevokeAllUserSessions(ctx context.Context, userID string) error
	}
	if authSvc, ok := svc.GetAuth().(*auth.Service); ok {
		sessionRevoker = authSvc
	}
	passwordResetHandler := handlers.NewPasswordResetHandler(
		emailTokenStore,
		svc.Database,
		keyService,
		&bcryptPasswordUpdater{db: svc.Database},
		sessionRevoker,
		emailService,
		log,
	)
	// Purge the user's encrypted secret rows on reset (makes the
	// "your saved keys will be deleted" guarantee literal).
	passwordResetHandler.SetSecretPurger(dbSvc)
	// Suspend the user's active workspaces + scrub their ephemeral
	// workspace-secrets-* K8s Secrets so relaunch yields no secrets.
	if wsSvc, ok := svc.GetWorkspace().(*workspace.Service); ok {
		passwordResetHandler.SetWorkspaceNeutralizer(wsSvc)
	}
	return emailService, emailHandler, passwordResetHandler, nil
}

// launchableConfigAdapter wraps a database.ImageFactoryStore so that
// database.ErrNotFound is translated to workspace.ErrConfigNotLaunchable.
// This keeps the workspace service decoupled from the database package —
// it only knows the workspace package's sentinel, not the DB layer's.
type launchableConfigAdapter struct {
	store database.ImageFactoryStore
}

func (a *launchableConfigAdapter) GetLaunchableConfigByHash(ctx context.Context, hash string, scope imagefactory.ConfigScope, ownerID, orgID *string) (imagefactory.Config, string, error) {
	cfg, ref, err := a.store.GetLaunchableConfigByHash(ctx, hash, scope, ownerID, orgID)
	if errors.Is(err, database.ErrNotFound) {
		return imagefactory.Config{}, "", workspace.ErrConfigNotLaunchable
	}
	return cfg, ref, err
}

// appWorkspaceCreator implements apiwf.WorkspaceCreator — provisions a new
// workspace for the workflow owner when on_missing_workspace='create' and
// the target workspace is gone. Pins the new workspace as the workflow's
// target_workspace_id so subsequent runs reuse it.
type appWorkspaceCreator struct {
	wsSvc   *workspace.Service
	wfStore *workflows.Store
}

// newWorkflowAgentdExecutor builds the agentd node-dispatch client used by
// both the workflow reconciler and the scheduler. Extracted from New so
// the wiring — especially the PasswordProvider required for authenticated
// dispatch (#762) — is testable without booting PostgreSQL/Redis.
func newWorkflowAgentdExecutor(pw apiinterfaces.WorkspacePasswordProvider) *apiwf.HTTPAgentExecutor {
	return &apiwf.HTTPAgentExecutor{Port: 4097, PasswordProvider: pw}
}

// wfSessionOriginLister adapts the workflows store's
// ListCarrierOriginMarks to the proxy handler's #1901 carrier-mark
// lookup (carrier-class ids only — the kind discriminator lives in the
// store's SQL).
type wfSessionOriginLister struct {
	store *workflows.Store
}

func newSessionOriginLister(store *workflows.Store) handlers.SessionOriginLister {
	return &wfSessionOriginLister{store: store}
}

func (l *wfSessionOriginLister) ListCarrierOriginMarks(ctx context.Context, workspaceID string) (map[string]bool, error) {
	return l.store.ListCarrierOriginMarks(ctx, workspaceID)
}

func (c *appWorkspaceCreator) CreateWorkspace(ctx context.Context, workflowID, ownerType, ownerID string) (string, error) {
	wfRow, err := c.wfStore.GetWorkflow(ctx, ownerType, ownerID, workflowID)
	if err != nil {
		return "", fmt.Errorf("lookup workflow for workspace creation: %w", err)
	}

	req := types.CreateWorkspaceRequest{
		Name:    "wf-" + wfRow.Slug,
		Runtime: "python",
	}
	if ownerType == types.WorkflowOwnerOrg {
		orgID := ownerID
		req.OrgID = &orgID
	}

	ws, err := c.wsSvc.CreateWorkspace(ctx, ownerID, req)
	if err != nil {
		return "", fmt.Errorf("create workspace for workflow %s: %w", workflowID, err)
	}

	wsID := ws.ID
	_, err = c.wfStore.UpdateWorkflow(ctx, ownerType, ownerID, workflowID, &workflows.WorkflowUpdate{
		TargetWorkspaceID: &wsID,
	})
	if err != nil {
		return "", fmt.Errorf("pin workspace %s on workflow %s: %w", wsID, workflowID, err)
	}
	return wsID, nil
}

// timezonePushTarget is the ListWorkspaces surface fanOutTimezonePush
// needs (satisfied by the workspace service; narrow for testability).
type timezonePushTarget interface {
	ListWorkspaces(ctx context.Context, userID string, opts types.ListOptions) (*types.WorkspaceListResult, error)
}

// fanOutTimezonePush pushes the user's zone to every Active/Creating/
// Resuming workspace pod. Best-effort by contract: list failures and
// per-pod failures log and continue — the SSE-connect push is the
// reliable re-delivery path.
func fanOutTimezonePush(ctx context.Context, pusher handlers.TimezonePusher, lister timezonePushTarget, log pkginterfaces.LoggerInterface, userID, tz string) {
	if pusher == nil || lister == nil {
		return
	}
	// Limit 50 mirrors the sidebar's page size; users beyond it are
	// covered by the SSE-connect push (fires per browser session).
	list, err := lister.ListWorkspaces(ctx, userID, types.ListOptions{Limit: 50})
	if err != nil || list == nil {
		if err == nil {
			err = fmt.Errorf("lister returned nil result")
		}
		if log != nil {
			log.Warn("timezone push: list workspaces failed", "userID", userID, "error", err.Error())
		}
		return
	}
	for _, ws := range list.Items {
		switch apisv1.WorkspacePhase(ws.Phase) {
		case apisv1.WorkspacePhaseActive, apisv1.WorkspacePhaseCreating, apisv1.WorkspacePhaseResuming:
		default:
			continue
		}
		if err := pusher.PushUserTimezone(ctx, userID, ws.ID, tz); err != nil {
			// Latency-only per contract; log for observability (the
			// Notify sibling logs its failures).
			if log != nil {
				log.Warn("timezone push: pod push failed", "userID", userID, "workspaceID", ws.ID, "error", err.Error())
			}
		}
	}
}

// boardEngineConfigOf maps the deploy surface (config loader + env
// overrides + helm) onto the board engine's knobs — the ONE
// production construction site of board.EngineConfig (extracted from
// the board wiring for the #2124 wiring pin: a knob documented at the
// loader/helm layer but unmapped here is a silent no-op — every
// deploy would ride the engine's built-in defaults). The env→struct
// leg is pinned in config's TestBoardEnvOverrides_R6; the struct→
// engine leg is pinned in TestBoardEngineConfig_DeadClaimGraceWired.

// quietWakeThresholdOf maps the loader's quiet-wake knob onto the
// engine's cadence: <=0 at the loader is the explicit DISABLE (the
// engine's negative posture); unset (zero — the engine's own default
// 15m applies inside the engine) cannot happen through this mapper
// because the loader defaults the knob to 900, so zero here means an
// EXPLICIT zero — disabled.
func quietWakeThresholdOf(seconds int) time.Duration {
	if seconds <= 0 {
		return -time.Second
	}
	return time.Duration(seconds) * time.Second
}

func boardEngineConfigOf(cfg *config.Config) board.EngineConfig {
	return board.EngineConfig{
		AttemptsCap: cfg.Board.AttemptsCap,
		// tsk-torrid-pulley-types: the per-story review-round cap (<=0
		// falls back to the engine default, 5).
		ReviewRoundCap: cfg.Board.ReviewRoundCap,
		LeaseDuration:  time.Duration(cfg.Board.LeaseSeconds) * time.Second,
		// #2043 two-clock split: the progress clock's staleness
		// bound; <=0 falls back to the engine's 90m default.
		HeartbeatLapseThreshold: time.Duration(cfg.Board.HeartbeatLapseSeconds) * time.Second,
		// #2100: the challenge's measure window — decoupled from the
		// lease (floor 5m at the loader; engine floors <=0 at the
		// 10m default).
		NudgeMeasureWindow: time.Duration(max(cfg.Board.NudgeMeasureWindowSeconds, 300)) * time.Second,
		// #2124: the dead-claim grace bound — past a claim's
		// mint-anchored expiry+lease a provably-dead claimant becomes
		// escape-deposable and the spawn-death scan may mint its
		// failed fire; <=0 falls back to the engine's 5m default.
		DeadClaimGrace: time.Duration(cfg.Board.DeadClaimGraceSeconds) * time.Second,
		// The quiet-threshold wake's cadence (the 2026-12-16
		// starvation leg) — a claim holder quiet this long gets a
		// CONTINUE nudge, INDEPENDENT of the lease TTL. <=0 at the
		// loader is the explicit DISABLE, passed through as negative
		// (the engine's disabled posture); unset (zero) rides the
		// engine's 15m default.
		QuietWakeThreshold: quietWakeThresholdOf(cfg.Board.QuietWakeSeconds),
		// #2128: the fresh-due-mark renewal veto's window — the
		// observation plane's trailing-frame lag bound. <=0 keeps
		// the engine guard DISABLED (pre-#2128 behavior verbatim,
		// the rollback lever); the loader's default arms 1000ms.
		DueMarkObservationLag: time.Duration(cfg.Board.DueMarkObservationLagMs) * time.Millisecond,
		// #2402: the resume-time lease reconcile's evidence grace —
		// how long a live claim's owning session may show NO
		// live-process evidence before the sweep reaps the
		// refresh-ghost lease. <=0 DISABLES the arm entirely (the
		// born-red control, pinned in pkg/board); the loader's
		// default arms 300s (the review r1 wiring fix — the arm must
		// run in production, the deployment that starved).
		ResumeReconcileGrace: time.Duration(cfg.Board.ResumeReconcileGraceSeconds) * time.Second,
		// #2100: the store-native evidence transport — the
		// engine-side half of the kill-switch (the agentd half reads
		// the same env).
		PresenceTransportV2: cfg.Board.PresenceV2,
		// Design 0073 lane 2 (§11): the engine-side presence consult —
		// v3 rungs on/off. Default OFF (v3-off = today's graph
		// verbatim); per-workspace the consult is additionally
		// conditioned on that workspace's presence channel being
		// observed fresh (the F8 coverage gate — the engine resolves
		// it per victim, no wiring here).
		LadderV3: cfg.Board.LadderV3,
		// #2044 heartbeat-orbit budget: K presence-only heartbeat
		// responses before the wedge verdict; <=0 falls back to the
		// engine's default (3).
		NoAdvanceHeartbeatCap: cfg.Board.NoAdvanceHeartbeatCap,
		ThrottleBackoff:       time.Duration(cfg.Board.ThrottleBackoffSeconds) * time.Second,
		FailureBackoff:        time.Duration(cfg.Board.FailureBackoffSeconds) * time.Second,
		DRRQuantum:            cfg.Board.DRRQuantum,
		SweepInterval:         time.Duration(cfg.Board.SweepSeconds) * time.Second,
		// #1747 backpressure caps + DAG blast-radius bounds +
		// #2265 M2: the workspace fleet cap (design 0076 §4 —
		// concurrently claimed rows per target workspace, the hard
		// limit worker_slots never was; <=0 clamps to the engine's 8).
		UserClaimCap:    cfg.Board.UserClaimCap,
		GlobalClaimCap:  cfg.Board.GlobalClaimCap,
		WorkerCap:       cfg.Board.WorkerCap,
		MaxEdgesPerNode: cfg.Board.MaxEdgesPerNode,
		MaxNodesPerEpic: cfg.Board.MaxNodesPerEpic,
	}
}
