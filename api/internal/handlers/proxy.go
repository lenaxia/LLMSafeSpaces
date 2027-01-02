// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package handlers

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"github.com/lenaxia/llmsafespaces/pkg/board"

	"github.com/gin-gonic/gin"

	"github.com/lenaxia/llmsafespaces/api/internal/interfaces"
	"github.com/lenaxia/llmsafespaces/api/internal/services/activity"
	"github.com/lenaxia/llmsafespaces/api/internal/services/asknotify"
	"github.com/lenaxia/llmsafespaces/api/internal/services/eventbroker"
	"github.com/lenaxia/llmsafespaces/api/internal/services/inbox"
	"github.com/lenaxia/llmsafespaces/api/internal/services/metrics"
	"github.com/lenaxia/llmsafespaces/api/internal/services/orchestrator"
	"github.com/lenaxia/llmsafespaces/api/internal/services/outbox"
	"github.com/lenaxia/llmsafespaces/api/internal/services/sessionindex"
	"github.com/lenaxia/llmsafespaces/api/internal/services/usagestream"
	"github.com/lenaxia/llmsafespaces/api/internal/services/workspace"
	"github.com/lenaxia/llmsafespaces/api/internal/services/wsstate"
	"github.com/lenaxia/llmsafespaces/pkg/agent"
	"github.com/lenaxia/llmsafespaces/pkg/agentd"
	v1 "github.com/lenaxia/llmsafespaces/pkg/apis/llmsafespaces/v1"
	pkginterfaces "github.com/lenaxia/llmsafespaces/pkg/interfaces"
	"github.com/lenaxia/llmsafespaces/pkg/types"
)

const (
	defaultMaxActiveSessions = 5
	// defaultMaxTopLevelSessions is the top-level quota's default (the
	// owner's 2026-12-21 ruling: 75 top-level sessions — active AND
	// archived counted, the children/workers excluded (their own caps)
	// — refused at the cap, never auto-deleted; the operator deletes to
	// make room).
	defaultMaxTopLevelSessions = 75
	maxConnectionsPerWorkspace = 10
	opencodePort               = agentd.AgentPort
	retryAfterSec              = 10

	phaseActive      = v1.WorkspacePhaseActive
	phaseSuspending  = "Suspending"
	phaseSuspended   = "Suspended"
	phaseTerminating = "Terminating"
	phaseTerminated  = "Terminated"
)

type ProxyHandler struct {
	// contractStream: the /contract-events manager (proxy_contract_stream.go).
	contractStream contractStreamState

	// User-timezone live push (get_datetime source: browser): set from
	// app wiring; nil in tests that don't exercise the path.
	timezonePusher    TimezonePusher
	userTimezones     UserTimezoneReader
	k8sClient         pkginterfaces.KubernetesClient
	httpClient        *http.Client
	logger            pkginterfaces.LoggerInterface
	namespace         string
	agentStateChecker AgentStateChecker
	// resolvers owns the shared connection-resolution state (password
	// cache + pod-IP lookup) the Agent Adapter and the handler both
	// consume — see ResolverHost. Lazily initialized for struct-literal
	// constructions; resolversMu guards the lazy init so concurrent
	// requests cannot race the nil-check write (#1641 — the release-run
	// DATA RACE in ProxyHandler.host() under the upload storm test).
	resolvers   *ResolverHost
	resolversMu sync.RWMutex

	// connCount is intentionally NOT in stateStore — it represents a
	// per-replica resource (HTTP file descriptors, memory) that must
	// remain local even after the Redis migration. See US-45 design.
	connCount map[string]int
	connMu    sync.RWMutex

	activityTracker *activity.ActivityTracker
	watcher         *workspace.Watcher
	// phaseSource is how the SSE watch reconciler (#902) enumerates
	// Active workspaces; production wires the CRD watcher
	// (GetAllKnownPhases). Interface so tests can inject phases without
	// a k8s informer.
	phaseSource interface {
		GetAllKnownPhases() map[string]string
	}
	sessionIndex interfaces.SessionIndexService
	// orch is the workspace orchestrator pointer (tsk-junior-henna-wounds):
	// the guarded delete/archive, the cleanup guard and the converge pass.
	// Nil: no guard (tests that don't wire it).
	orch *orchestrator.Service
	// reconcileProbeTuning overrides the reconcile pass's probe
	// scheduler limits (session anti-entropy S3). Zero fields take the
	// production defaults; only tests set it.
	reconcileProbeTuning reconcileProbeSchedule
	// fleetCount is the worker quota's count seam (the board's live
	// worker census — WorkspaceFleetCount), wired from the board
	// service at the app assembly. Nil = the worker count reads 0 in
	// the quota surface (the unwired shape — the tests).
	fleetCount func(ctx context.Context, workspaceID string) (int, error)
	// quotaCaps are the ADMIN-CONFIGURED caps (the owner's 2026-12-21
	// ruling: 75/25 are the DEFAULTS — the admin settings override).
	// Zero = the code default at use (the clamps in the getters).
	maxTopLevelSessions int
	maxWorkerSessions   int
	// classCounts is the per-class retention census (S8 criterion 3:
	// the quota strip shows each cap's count): the retained worker
	// sessions (the #1966 50-cap's projection) and the preserved
	// routine sessions (the routine retention cap's projection) —
	// the classes the top-level count excludes. Nil = the class
	// legs are omitted from the surface (the unwired shape).
	classCounts func(ctx context.Context, workspaceID string) (SessionClassCounts, error)
	// The retention caps the class counts are measured against (the
	// retainers' effective, clamped caps). Zero = not displayed.
	maxRetainedWorkerSessions int
	maxRoutineSessions        int
	// sessionRefs is design 0066's resolution/suggestion read surface
	// (nil = resolution disabled: every ref passes through and 404s
	// stay suggestion-free — the pre-rollout behavior byte-for-byte).
	sessionRefs sessionindex.RefResolver
	// sessionOriginLister feeds the #1901 carrier reap-guard bypass:
	// CARRIER-class origin-marked routine sessions (kind='carrier' —
	// platform-deleted ephemerals) absent at the harness are reaped
	// even with history (the harness-store-reset rationale does not
	// apply to platform carriers). Preserved sessions' marks
	// (kind='session') are invisible through the seam. Nil = no marks =
	// DefaultReapGuard semantics only.
	sessionOriginLister SessionOriginLister
	userBroker          *eventbroker.UserEventBroker
	sessionParents      *sessionParentCache

	// countServe is the #1880 listing serve-through's in-replica walk
	// tracker (rotation fairness + unchanged-row cooldown). Lazy:
	// struct-literal constructions (tests) reach it through
	// ProxyHandler.countServeState(), never the nil field directly.
	countServe   *countServeTracker
	countServeMu sync.Mutex

	// countWalkAsync is the dispatched walk pass's dispatch seam (the
	// listing-latency async redesign): production default runs the
	// pass on a goroutine; SetCountWalkDispatchForTest pins it inline
	// for deterministic wiring assertions. Lazy-resolved through
	// countWalkDispatch() so struct-literal constructions stay safe.
	countWalkAsync func(fn func())

	// countPassIndexOverride pins the #1880 r2 rebuild-rotation
	// window (tests). Production derives the window statelessly from
	// wall-clock buckets of the reconcile cadence (see
	// countPassIndex); a test driving consecutive passes flips this
	// override instead of sleeping past window boundaries.
	countPassIndexOverride *int64
	// gateReconcileAt is the creation gate's per-workspace pass
	// cooldown (S2, gateReconcile): the last gate pass per workspace.
	gateReconcileMu sync.Mutex
	gateReconcileAt map[string]time.Time

	meteringSvc interfaces.MeteringService

	// versionSyncCb is the callback wired into the CRD watcher to persist
	// runtime version info (imageTag) to the DB whenever a workspace becomes
	// Active. Set via SetVersionSyncCallback before Start().
	versionSyncCb workspace.VersionSyncCallback

	// v2Delivery routes outbox delivery through the V2 admit-and-return
	// prompt endpoint (design 0052, OPENCODE_V2_DELIVERY). When on, the
	// adapter MUST also read the V2 store (WithV2Store) — delivery
	// completes at admission instead of turn completion.
	v2Delivery bool
	// agentdTerminus (US-69.8): the outbox delivers via the pod's ABI
	// delivery ledger instead of the adapter + verify oracle. Atomic:
	// the state reconciler's #1732 re-arm pass reads it from its own
	// goroutine while tests flip it after Start() (the field predates
	// any background reader; #1732 added the first — keeping the flag
	// lock-free beats threading it through every reader).
	agentdTerminus atomic.Bool

	// Usage billing sinks (SetUsageBilling; guarded by usageBillingMu).
	usageBillingMu sync.Mutex
	usageInference func(modelID, providerID string, inputTokens, outputTokens int64, costDollars float64)
	usageMetering  func(types.UsageEvent)

	// frameObserver (SetFrameObserver; guarded by frameObserverMu) is
	// the seamless lease's per-frame activity hook — the board's
	// assignee-liveness index stamps EVERY applied pod frame (tool-part
	// starts included) as session-movement evidence. Late-bound by
	// design: the usagestream singleton may already be built when the
	// board wiring runs, so buildUsageStream's OnFrame closure reads
	// the holder at call time rather than capturing the value.
	frameObserverMu sync.RWMutex
	frameObserver   usagestream.FrameObserver

	startOnce sync.Once
	stopOnce  sync.Once
	// started is set true inside startOnce.Do. Used by SetStateStore to
	// panic if called after Start — request goroutines read stateStore
	// without synchronization, so a late swap would race.
	started bool

	// stopCh is closed by Stop() to signal background goroutines
	// (e.g. the stranded-queue sweep) to shut down.
	stopCh chan struct{}

	// busyAlerts / busyAlertsMu back the D6 (#998) escalation cooldown.
	busyAlerts   map[string]time.Time
	busyAlertsMu sync.Mutex

	// sessionHungWaker (SetSessionHungWaker; guarded by
	// sessionHungWakerMu) is the D6 escalation's manager-facing wake
	// seam — the same late-bound, one-function style as
	// quietBoardLookup below. Nil = inert (the notify-only log is
	// then the only surface, the pre-2026-12-14 shape).
	sessionHungWaker   SessionHungWaker
	sessionHungWakerMu sync.RWMutex

	// quietBoardLookup (SetQuietBoardLookup; guarded by
	// quietBoardLookupMu) is the #2047 silent-worker arm's narrow board
	// seam: the in_progress assignee facts per workspace, wired by
	// app.go's board setup (the SetFrameObserver one-function style —
	// the handler never holds the board service). nil = inert.
	quietBoardLookupMu sync.RWMutex
	quietBoardLookup   QuietBoardLookup

	// presence is design 0073 lane 4b's read seam (issue #2151 Option
	// 5): the ONE PresenceStore surface the handler-side consumers —
	// the busy-snapshot flight (read leg) and the presence watcher
	// (delta leg) — read through. Satisfied by *board.PresenceStore in
	// production; nil (or the v3 flag off) keeps every consumer on
	// today's statusz path verbatim (v3-off parity). Set via
	// SetPresenceSource before Start.
	presence presenceSource

	// ladderV3 arms lane 4b's presence-truth legs at the handler
	// surface — the SAME board.ladderV3 flip that arms the engine
	// consult (design 0073 §11): on, the flight reads session_presence
	// (fallback to statusz on store/channel failure), the watcher runs,
	// and the usagestream gate's session-status bridge demotes to
	// billing/context/title/agent-death; off, every one of those runs
	// today's path byte-for-byte. Atomic in the agentdTerminus style:
	// background goroutines (the watcher) read it while tests flip it
	// after construction.
	ladderV3 atomic.Bool

	// silentAlerts / silentAlertsMu back the #2047 worker_silent
	// cooldown — SESSION-scoped (key: workspace + "\x00" + session),
	// unlike busyAlerts' workspace scope: 3 silent workers are 3
	// independent cooldowns, never one workspace-wide gate.
	silentAlerts   map[string]time.Time
	silentAlertsMu sync.Mutex

	// sessionAlerts persists D6 (#998) escalations (nil = dev/test:
	// SSE-only, no durability). Wired via SetSessionAlerts before Start.
	sessionAlerts interfaces.SessionAlertsService

	// outboxCancel stops the outbox delivery worker on Stop().
	outboxCancel context.CancelFunc
	// outboxDone closes when the outbox Run loop has fully returned
	// (workers joined). Stop waits on it (bounded) so no Run goroutine
	// leaks past the handler's lifetime into later tests' package-var
	// tuning — the #1316 review round 2 race.
	outboxDone chan struct{}

	// outbox is the D3 durable-prompt outbox (design 0050, #907). nil
	// means the outbox is disabled (dev/test) and the legacy synchronous
	// send path is used; when set, POST /prompt accepts into the outbox
	// and a detached worker delivers via the adapter.
	outbox *outbox.Service

	// inbox is the unanswered-question inbox (#1313, epic-71 / 3a) — the
	// outbox's sibling for inbound asks. nil means the inbox is disabled
	// and asks revert to fire-and-forget (pre-inbox behavior). Set via
	// SetInboxStore before Start.
	inbox *inbox.Service

	// askNotify is the ask-notification outbox (#2152): the durable
	// record minted at ask projection, delivered at-least-once per
	// channel by the app-level worker (webhook/digest), acked by the
	// browser leg, cleared on resolution. nil = notifications disabled
	// (dev/test); mint/resolve/ack are all no-ops. Set via
	// SetAskNotifyStore before Start.
	askNotify *asknotify.Service

	// adapter is the US-65.3 Agent Adapter seam, ctor-required since
	// the #828 final batch (nil → construction error). The
	// outbox-backed queue view routes never consult it, and
	// RenameSessionInAgent fails with its own error. The dialect field
	// was retired in batch 4 (zero readers remained; agent.Dialect's
	// interface went with it — the opencode Dialect struct stays,
	// agent-side: the adapter and agentd's store readers consume it,
	// no platform/handler code).
	adapter agent.Adapter

	// modelPolicyChecker enforces org allowed-models/allowed-providers on
	// explicit per-prompt model overrides (2026-08-16 follow-up: policy was
	// enforced only by hiding models in ListModels). nil = no enforcement
	// (personal deployments). Read on the prompt path after Start, so it is
	// set once via SetModelPolicyChecker before Start — same invariant as
	// SetStateStore.
	modelPolicyChecker OrgPolicyChecker

	// Epic 68 US-68.2 upload overrides. Zero → the live instance
	// settings (uploadSettings) or the code defaults; set via
	// SetUploadLimitsForTest. Written only before Start (test wiring),
	// read on the upload path.
	uploadMaxBytesOverride      int64
	uploadStreamTimeoutOverride time.Duration
	// uploadSettings (S8): the uploads.maxBytes / uploads.timeoutMs
	// reader, consulted per upload request. Nil → code defaults. Set
	// once before Start via SetUploadSettings.
	uploadSettings UploadSettingsReader

	// agentdPortOverride redirects the ABI-surface port (terminus +
	// actions) at a test stub; zero → agentd.AgentdPort.
	agentdPortOverride int
}

func NewProxyHandler(
	k8sClient pkginterfaces.KubernetesClient,
	logger pkginterfaces.LoggerInterface,
	namespace string,
	httpClient *http.Client,
	adapter agent.Adapter,
) (*ProxyHandler, error) {
	if k8sClient == nil {
		return nil, fmt.Errorf("kubernetes client cannot be nil")
	}
	if logger == nil {
		return nil, fmt.Errorf("logger cannot be nil")
	}
	if adapter == nil {
		return nil, fmt.Errorf("agent adapter cannot be nil")
	}
	if namespace == "" {
		namespace = "default"
	}
	if httpClient == nil {
		httpClient = &http.Client{
			Transport: &http.Transport{
				DialContext:           (&net.Dialer{Timeout: 10 * time.Second}).DialContext,
				TLSHandshakeTimeout:   10 * time.Second,
				ResponseHeaderTimeout: 60 * time.Second,
			},
		}
	}
	return &ProxyHandler{
		k8sClient:    k8sClient,
		httpClient:   httpClient,
		logger:       logger,
		namespace:    namespace,
		connCount:    make(map[string]int),
		busyAlerts:   make(map[string]time.Time),
		silentAlerts: make(map[string]time.Time),
		adapter:      adapter,
	}, nil
}

// SetInboxStore wires the unanswered-question inbox (#1313). nil (or a
// nil service) leaves the inbox disabled — asks revert to
// fire-and-forget.
func (h *ProxyHandler) SetInboxStore(s *inbox.Service) {
	if s == nil {
		return
	}
	if h.started {
		panic("SetInboxStore called after Start — request goroutines may already be reading h.inbox")
	}
	h.inbox = s
}

// SetInboxStoreForTest wires the inbox after Start (tests only;
// production wires via SetInboxStore before Start).
func (h *ProxyHandler) SetInboxStoreForTest(s *inbox.Service) {
	h.inbox = s
}

// SetAskNotifyStore wires the ask-notification outbox (#2152). nil (or
// a nil service) leaves notifications disabled — mint/resolve/ack are
// no-ops and the REST observability surface reports 503.
func (h *ProxyHandler) SetAskNotifyStore(s *asknotify.Service) {
	if s == nil {
		return
	}
	if h.started {
		panic("SetAskNotifyStore called after Start — request goroutines may already be reading h.askNotify")
	}
	h.askNotify = s
}

// SetAskNotifyStoreForTest wires the ask-notification outbox after
// Start (tests only; production wires via SetAskNotifyStore before
// Start).
func (h *ProxyHandler) SetAskNotifyStoreForTest(s *asknotify.Service) {
	h.askNotify = s
}

// SetOutbox wires the D3 durable-prompt outbox (design 0050 §D3, #907).
// The worker launches in Start() when the outbox is set (nil = legacy
// synchronous send path, dev/test).
func (h *ProxyHandler) SetOutbox(o *outbox.Service) {
	if o == nil {
		return
	}
	if h.started {
		panic("SetOutbox called after Start — request goroutines may already be reading h.outbox")
	}
	h.outbox = o
}

// GetOutbox exposes the outbox service (admin authority-flip endpoints).
func (h *ProxyHandler) GetOutbox() *outbox.Service {
	return h.outbox
}

// GetOutboxForTest is the historical test alias.
func (h *ProxyHandler) GetOutboxForTest() *outbox.Service {
	return h.outbox
}

// DeliverOutboxOnceForTest drives one delivery tick through the
// production bridge (h.outboxDeliver) for one session.
func (h *ProxyHandler) DeliverOutboxOnceForTest(ws, ses string) bool {
	if h.outbox == nil {
		return false
	}
	return h.outbox.DeliverOnce(context.Background(), ws, ses, h.outboxDeliver)
}

// SetOutboxForTest wires the outbox after Start (tests only; production
// wires via SetOutbox before Start).
func (h *ProxyHandler) SetOutboxForTest(o *outbox.Service) {
	h.outbox = o
}

// SetUserBrokerForTest wires the workspace SSE broker without running
// Start (tests only; production creates the broker inside Start). The
// mcp-router integration gate (api/internal/server) drives StreamEvents
// through the production router and publishes events on this broker.
func (h *ProxyHandler) SetUserBrokerForTest(b *eventbroker.UserEventBroker) {
	h.userBroker = b
}

// SetModelPolicyChecker wires the org-policy checker for per-prompt model
// override enforcement. Optional (nil = unenforced). Panics after Start for
// the same race-safety reason as SetStateStore.
func (h *ProxyHandler) SetModelPolicyChecker(p OrgPolicyChecker) {
	if p == nil {
		return
	}
	if h.started {
		panic("SetModelPolicyChecker called after Start — request goroutines may already be reading h.modelPolicyChecker")
	}
	h.modelPolicyChecker = p
}

// HasModelPolicyChecker reports whether org-policy enforcement is wired on
// the prompt paths. Exists for wiring tests (app-level): the enforcement is
// fail-open when nil, so an unwired deployment looks identical to a
// disabled one at runtime — only an explicit probe distinguishes them
// (the #912 round-2 review found exactly this gap).
func (h *ProxyHandler) HasModelPolicyChecker() bool {
	return h.modelPolicyChecker != nil
}

// SetStateStore overrides the per-workspace state store. By default the
// ProxyHandler uses an InMemoryStore (single-replica); app.go swaps in a
// RedisStore when a Redis/Valkey client is available so multi-replica
// deployments share active-session state. Panics if called after Start()
// — request goroutines read stateStore without synchronization, so a
// late swap would race.
func (h *ProxyHandler) SetStateStore(store wsstate.Store) {
	if store == nil {
		return
	}
	if h.started {
		panic("SetStateStore called after Start — request goroutines may already be reading stateStore")
	}
	h.host().SetStateStore(store)
}

// SetResolverHost adopts a pre-built ResolverHost (app.go constructs the
// host first, builds the Agent Adapter over it, then passes the adapter
// to the handler ctor and adopts the host here — one shared password
// cache + invalidation for both). Panics if called after Start(): same
// pre-Start-only invariant as SetStateStore.
func (h *ProxyHandler) SetResolverHost(host *ResolverHost) {
	if host == nil {
		return
	}
	if h.started {
		panic("SetResolverHost called after Start — request goroutines may already be reading resolvers")
	}
	h.resolversMu.Lock()
	defer h.resolversMu.Unlock()
	h.resolvers = host
}

// checkProxyQuota gates a proxied request on the caller's quotas.
// Returns true if the request should proceed, false if it was rejected
// (429 quota exceeded or 503 check unavailable — already written to the
// response).
//
// Two gates (#768):
//   - llm_tokens: deny new requests once the period's accumulated token
//     usage is at the limit. Absence of a token limit row means
//     unlimited — deployments that never configured one are unaffected.
//   - llm_request: atomic slot reservation (advisory-locked
//     check-then-insert) — concurrent requests cannot both claim the
//     last free slot.
//
// Quota check failures fail CLOSED (503): a transient DB outage must
// not silently disable enforcement — that was the fail-open gap.
func (h *ProxyHandler) checkProxyQuota(c *gin.Context, workspace *v1.Workspace) bool {
	if h.meteringSvc == nil {
		return true
	}
	userID, _ := extractAuth(c)
	if userID == "" {
		return true
	}
	if workspace.Labels["llmsafespaces.dev/canary"] == "true" {
		return true
	}
	owner := types.BillingOwner{ID: userID, Type: types.OwnerTypeUser}

	tokensAllowed, _, tokErr := h.meteringSvc.CheckQuota(c.Request.Context(), owner, "llm_tokens")
	if tokErr != nil {
		return h.quotaCheckFailed(c, tokErr, userID, "llm_tokens")
	}
	if !tokensAllowed {
		metrics.RecordQuotaExceeded("llm_tokens")
		c.JSON(http.StatusTooManyRequests, gin.H{"error": "quota exceeded", "event_type": "llm_tokens"})
		return false
	}

	allowed, _, rerr := h.meteringSvc.ReserveQuota(c.Request.Context(), owner, "llm_request", 1)
	if rerr != nil {
		return h.quotaCheckFailed(c, rerr, userID, "llm_request")
	}
	if !allowed {
		metrics.RecordQuotaExceeded("llm_request")
		c.JSON(http.StatusTooManyRequests, gin.H{"error": "quota exceeded", "event_type": "llm_request"})
		return false
	}
	return true
}

// quotaCheckFailed writes the fail-closed response for a quota gate
// that could not reach its data (#768b). 503 — not 429 — so clients and
// operators can distinguish "quota exhausted" from "enforcement
// unavailable".
func (h *ProxyHandler) quotaCheckFailed(c *gin.Context, err error, userID, eventType string) bool {
	metrics.RecordQuotaCheckFailed(eventType)
	h.logger.Error("Quota check failed, denying request (fail-closed)", err,
		"user_id", userID, "event_type", eventType)
	c.JSON(http.StatusServiceUnavailable, gin.H{"error": "quota check unavailable, please retry"})
	return false
}

// SetTimezonePush wires the live browser-timezone push (SSE connect path).
func (h *ProxyHandler) SetTimezonePush(p TimezonePusher, r UserTimezoneReader) {
	h.timezonePusher = p
	h.userTimezones = r
}

// ActiveSessionCount is the exported active-set count (the creation
// path's MaxActiveSessions check counts the SAME set the write-op
// checks enforce — one definition of "active", every consumer).
func (h *ProxyHandler) ActiveSessionCount(ctx context.Context, workspaceID string) int {
	return h.activeSessionCount(ctx, workspaceID)
}

// DefaultMaxActiveSessions is the platform default when the workspace's
// CRD field is unset (the config's contract — Epic 13).
func (h *ProxyHandler) DefaultMaxActiveSessions() int {
	return defaultMaxActiveSessions
}

// SetFleetCount wires the worker quota's count seam (the board's live
// worker census). Nil = the worker count reads 0 (the unwired shape).
func (h *ProxyHandler) SetFleetCount(fn func(ctx context.Context, workspaceID string) (int, error)) {
	h.fleetCount = fn
}

// SessionClassCounts is the class census the quota surface renders
// beside the top-level count (S8): the sessions each retention cap
// bounds — the classes CountTopLevelSessions excludes.
type SessionClassCounts struct {
	RetainedWorkers   int
	PreservedRoutines int
}

func quotaIntPtr(n int) *int { return &n }

// SetSessionClassCounts wires the per-class census seam (S8).
func (h *ProxyHandler) SetSessionClassCounts(fn func(ctx context.Context, workspaceID string) (SessionClassCounts, error)) {
	h.classCounts = fn
}

// SetWorkerRetentionCap installs the worker-session retention cap the
// retained-worker count is displayed against (the retainer's own
// clamped cap — the display matches the enforcement).
func (h *ProxyHandler) SetWorkerRetentionCap(n int) { h.maxRetainedWorkerSessions = n }

// SetRoutineRetentionCap installs the preserved-routine retention cap
// (S8) the routine count is displayed against.
func (h *ProxyHandler) SetRoutineRetentionCap(n int) { h.maxRoutineSessions = n }

// SessionQuota is the quota surface's payload (the owner's 2026-12-21
// ruling: the limits are CLEARLY DISPLAYED in mcp/api/sdk/ux — this
// struct is the API leg; the MCP tools, the SDK, and the UX render it).
type SessionQuota struct {
	MaxTopLevelSessions int  `json:"maxTopLevelSessions"`
	TopLevelSessions    int  `json:"topLevelSessions"`
	MaxWorkerSessions   int  `json:"maxWorkerSessions"`
	WorkerSessions      int  `json:"workerSessions"`
	CreationDisabled    bool `json:"creationDisabled"`
	// S8: the classes the top-level count EXCLUDES, each against its
	// own cap — retained worker sessions (the #1966 retention cap,
	// default 50) and preserved routine sessions (the routine
	// retention cap, default 25). Omitted when the seam is unwired.
	MaxRetainedWorkerSessions *int `json:"maxRetainedWorkerSessions,omitempty"`
	RetainedWorkerSessions    *int `json:"retainedWorkerSessions,omitempty"`
	MaxRoutineSessions        *int `json:"maxRoutineSessions,omitempty"`
	RoutineSessions           *int `json:"routineSessions,omitempty"`
	// Degraded: a count error on either seam — the quota surface went
	// blind (the counts are unreadable; the operator sees the
	// blindness, never a silent 0 as the "live count" — rule 3).
	Degraded bool   `json:"degraded,omitempty"`
	Reason   string `json:"reason,omitempty"`
}

// SessionQuotaHandler serves GET /workspaces/:id/session-quota: BOTH
// caps with their live counts and the creation-disabled flag (the
// top-level quota's state — the workers' eviction never blocks, so the
// flag is the top-level quota's alone).
func (h *ProxyHandler) SessionQuotaHandler(c *gin.Context, workspaceID string) {
	q := SessionQuota{
		MaxTopLevelSessions: h.maxTopLevelSessionsOrDefault(),
		MaxWorkerSessions:   h.maxWorkerSessionsOrDefault(),
	}
	if h.sessionIndex != nil {
		if n, err := h.sessionIndex.CountTopLevelSessions(c.Request.Context(), workspaceID); err == nil {
			q.TopLevelSessions = n
		} else {
			// Rule 3: never swallow — the count error DEGRADES the
			// surface (the operator sees the blindness, never a
			// silent 0 as the "live count").
			h.logger.Warn("session-quota: the top-level count failed — the surface is degraded",
				"workspaceID", workspaceID, "error", err)
			q.Degraded = true
		}
	}
	if h.fleetCount != nil {
		if n, err := h.fleetCount(c.Request.Context(), workspaceID); err == nil {
			q.WorkerSessions = n
		} else {
			h.logger.Warn("session-quota: the fleet count failed — the surface is degraded",
				"workspaceID", workspaceID, "error", err)
			q.Degraded = true
		}
	}
	if h.classCounts != nil {
		if h.maxRetainedWorkerSessions > 0 {
			q.MaxRetainedWorkerSessions = quotaIntPtr(h.maxRetainedWorkerSessions)
		}
		if h.maxRoutineSessions > 0 {
			q.MaxRoutineSessions = quotaIntPtr(h.maxRoutineSessions)
		}
		if cc, err := h.classCounts(c.Request.Context(), workspaceID); err == nil {
			if q.MaxRetainedWorkerSessions != nil {
				q.RetainedWorkerSessions = quotaIntPtr(cc.RetainedWorkers)
			}
			if q.MaxRoutineSessions != nil {
				q.RoutineSessions = quotaIntPtr(cc.PreservedRoutines)
			}
		} else {
			h.logger.Warn("session-quota: the class count failed — the surface is degraded",
				"workspaceID", workspaceID, "error", err)
			q.Degraded = true
		}
	}
	if q.TopLevelSessions >= q.MaxTopLevelSessions {
		q.CreationDisabled = true
		q.Reason = "max top-level sessions reached — delete sessions to make room"
	}
	c.JSON(http.StatusOK, q)
}

// SetQuotaCaps installs the ADMIN-CONFIGURED caps (the owner's
// 2026-12-21 ruling: 75/25 are the defaults — the admin settings
// override). Zero/negative values clamp to the defaults at use.
func (h *ProxyHandler) SetQuotaCaps(maxTopLevel, maxWorker int) {
	h.maxTopLevelSessions = maxTopLevel
	h.maxWorkerSessions = maxWorker
}

// maxTopLevelSessionsOrErrDefault renders the configured top-level cap
// (zero/negative → the code default 75 — the misconfigured-zero
// posture: the DeadClaimGrace clamp class).
func (h *ProxyHandler) maxTopLevelSessionsOrDefault() int {
	if h.maxTopLevelSessions <= 0 {
		return defaultMaxTopLevelSessions
	}
	return h.maxTopLevelSessions
}

// maxWorkerSessionsOrDefault renders the configured worker cap (the
// board's configured WorkerCap — the same number the enforcement
// uses; zero → the code default 25).
func (h *ProxyHandler) maxWorkerSessionsOrDefault() int {
	if h.maxWorkerSessions <= 0 {
		return board.DefaultBoardWorkerCap
	}
	return h.maxWorkerSessions
}

// DefaultMaxTopLevelSessions is the top-level quota's default (the
// owner's 2026-12-21 ruling: 75 — active and archived counted, the
// children/workers excluded). Exported for the pins.
func (h *ProxyHandler) DefaultMaxTopLevelSessions() int {
	return defaultMaxTopLevelSessions
}

// DefaultMaxWorkerSessions is the worker quota's default (the owner's
// 2026-12-21 ruling: 25 workers kept — the oldest surplus evicted at
// dispatch and by the reconciliation sweep, dispatch never blocked).
// The board's DefaultBoardWorkerCap is the SAME number (one ruling,
// two constants' homes — the board's cap is the enforcement, this is
// the display's mirror).
func (h *ProxyHandler) DefaultMaxWorkerSessions() int {
	return h.maxWorkerSessionsOrDefault()
}

// ReleaseAdapterConnection is the exported release seam (the creation
// path's resolve acquires a connection slot — the route's own exit
// releases it; the adapter handlers' defers are the same discipline).
func (h *ProxyHandler) ReleaseAdapterConnection(workspaceID string) {
	h.releaseConnection(workspaceID)
}

// EnforceMaxActiveSessionsOnCreate is the sessions/new route's
// MaxActiveSessions gate (Epic 13's platform config — the owner's
// ruling: the config is CONTRACT, not decoration). The proxy's
// write-op checks enforce the limit per request; the CREATION path
// never did — the workspace accumulated 993 sessions (the storm's
// unknown-flood's own precondition; the truth-plane drain's own
// backlog). Returns false when the response is already written (the
// at-cap 429, or the resolve's own failure shapes) — the route
// returns, never a second body.
//
// #2446 — the gate is READINESS-AWARE: a not-ready workspace (phase
// Creating/Pending/Resuming, no PodIP) does NOT take the adapter
// resolve's 503 "workspace not ready". The creation route is the one
// route whose handler establishes readiness — EnsureSession binds the
// first-session harness BEFORE the pod wait (the parked-unbound record
// holds the chosen harness; the bind's spec write releases Creating to
// build the pod; the service waits for Active itself) — so a 503 here
// was a retry-forever trap: the bind-once picker's choice was lost and
// the workspace stayed stuck unbound. The cap STILL counts the SAME
// tracked active set regardless of phase (one definition of "active"),
// so the enforcement does not regress on a not-ready workspace.
//
// THE READY PATH'S RESOLVE ACQUIRES A CONNECTION SLOT (the adapter
// crosscutting's own discipline): the gate releases it on EVERY exit
// (the defer), or ten creations brick the workspace's adapter routes
// until API restart (the round-4 review's leak finding). The
// not-ready path acquires none (the creation never proxies to the
// pod); the release's decrement is guarded, so the shared defer is
// safe on both arms.
func (h *ProxyHandler) EnforceMaxActiveSessionsOnCreate(c *gin.Context, workspaceID string) bool {
	workspace, ready := h.resolveWorkspaceForCreation(c, workspaceID)
	if workspace == nil {
		return false
	}
	defer h.ReleaseAdapterConnection(workspaceID)

	maxSessions := int(workspace.Spec.MaxActiveSessions)
	if maxSessions <= 0 {
		maxSessions = h.DefaultMaxActiveSessions()
	}
	if h.ActiveSessionCount(c.Request.Context(), workspaceID) >= maxSessions {
		c.Header("Retry-After", fmt.Sprintf("%d", AdapterRetryAfterSec))
		c.JSON(http.StatusTooManyRequests, gin.H{
			"error":             "max active sessions reached — close or let idle sessions expire before creating a new one",
			"maxActiveSessions": maxSessions,
			"retryAfter":        AdapterRetryAfterSec,
		})
		return false
	}
	// THE TOP-LEVEL QUOTA (the owner's 2026-12-21 ruling): 75
	// top-level sessions — active AND archived counted (the archive is
	// a state, not a deletion; archiving never frees capacity), the
	// children/workers excluded (their own caps) — refused at the cap,
	// NEVER auto-deleted: the operator deletes to make room. The
	// active gate bounds concurrency; THIS gate bounds accumulation.
	if h.sessionIndex != nil {
		topLevel, countErr := h.sessionIndex.CountTopLevelSessions(c.Request.Context(), workspaceID)
		// S2: at the cap, ONE bounded synchronous convergence pass
		// before the refusal — a cap that ghosts fill must not refuse
		// while the background tick's next window is still pending. Only
		// on a ready workspace (no harness to list otherwise), then the
		// count is re-read: the refusal below answers the healed count.
		if countErr == nil && ready && topLevel >= h.maxTopLevelSessionsOrDefault() &&
			h.gateReconcile(c.Request.Context(), workspaceID) {
			topLevel, countErr = h.sessionIndex.CountTopLevelSessions(c.Request.Context(), workspaceID)
		}
		if countErr != nil {
			// Rule 3: never swallow the count error — a DB instability
			// DISABLES the quota gate (the count is unreadable), and
			// proceeding silently is the exact shape the owner's
			// ruling forbids with zero operator signal. The warn is the
			// blind-window's marker; the active gate still bounds
			// concurrency.
			h.logger.Warn("sessions/new: the top-level quota count failed — the quota gate is blind this request",
				"workspaceID", workspaceID, "error", countErr)
		} else if topLevel >= h.maxTopLevelSessionsOrDefault() {
			c.Header("Retry-After", fmt.Sprintf("%d", AdapterRetryAfterSec))
			c.JSON(http.StatusTooManyRequests, gin.H{
				"error":               "max top-level sessions reached — archived sessions count against the limit; delete sessions to make room",
				"maxTopLevelSessions": h.maxTopLevelSessionsOrDefault(),
				"topLevelSessions":    topLevel,
				"maxActiveSessions":   maxSessions,
				"retryAfter":          AdapterRetryAfterSec,
			})
			return false
		}
	}
	if !ready {
		h.logger.Info("sessions/new proceeding on a not-ready workspace — the creation carries the first-session harness bind and the service waits for Active",
			"workspaceID", workspaceID, "phase", string(workspace.Status.Phase))
	}
	return true
}
