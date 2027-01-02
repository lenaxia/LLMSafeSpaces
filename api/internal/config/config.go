// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package config

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/viper"

	k8sconfig "github.com/lenaxia/llmsafespaces/pkg/config"
)

// DefaultJWTIssuer / DefaultJWTAudience are the iss/aud claims minted on
// every JWT and validated on every parse, when the operator hasn't set
// them explicitly. Defaults keep out-of-the-box deploys working; operators
// running multiple LLMSafeSpaces instances that should not accept each
// other's tokens set their own values via Helm or env.
const (
	DefaultJWTIssuer   = "llmsafespaces"
	DefaultJWTAudience = "llmsafespaces"
)

// Config represents the application configuration
type Config struct {
	Server struct {
		Host            string        `mapstructure:"host"`
		Port            int           `mapstructure:"port"`
		ShutdownTimeout time.Duration `mapstructure:"shutdownTimeout"`
		// InferenceRelayURL is the self-hosted relay fleet URL (Epic 42)
		// the controller uses for free-tier inference IP distribution. When
		// set, ListModels remaps free-tier opencode models to providerID=opencode-relay.
		// Empty (the chart default) means direct-to-Zen mode and no remap.
		InferenceRelayURL string `mapstructure:"inferenceRelayURL"`
	} `mapstructure:"server"`

	// Use the shared Kubernetes config
	Kubernetes k8sconfig.KubernetesConfig `mapstructure:"kubernetes"`

	Database struct {
		Host     string `mapstructure:"host"`
		Port     int    `mapstructure:"port"`
		User     string `mapstructure:"user"`
		Password string `mapstructure:"password"`
		// PasswordFile, when set, is re-read for every NEW connection
		// (dbcred.Source) so a rotated credential takes effect without a
		// restart; Password is then only the fallback used while the file
		// is unreadable (2027-01-02 RDS rotation incident).
		PasswordFile    string        `mapstructure:"passwordFile"`
		Database        string        `mapstructure:"database"`
		SSLMode         string        `mapstructure:"sslMode"`
		MaxOpenConns    int           `mapstructure:"maxOpenConns"`
		MaxIdleConns    int           `mapstructure:"maxIdleConns"`
		ConnMaxLifetime time.Duration `mapstructure:"connMaxLifetime"`
	} `mapstructure:"database"`

	Redis struct {
		Host     string `mapstructure:"host"`
		Port     int    `mapstructure:"port"`
		Password string `mapstructure:"password"`
		DB       int    `mapstructure:"db"`
		PoolSize int    `mapstructure:"poolSize"`
		// TLS enables TLS-in-transit to the Redis server (#465). Set to
		// true for AWS ElastiCache with TransitEncryptionEnabled, GCP
		// Memorystore with TLS, or any self-hosted Redis/Valkey with
		// TLS. When true, the client uses a tls.Config with ServerName
		// set from Host. InsecureSkipVerify is also exposed for the
		// self-signed-cert dev case (DO NOT use in production).
		TLS                bool `mapstructure:"tls"`
		InsecureSkipVerify bool `mapstructure:"insecureSkipVerify"`
	} `mapstructure:"redis"`

	Auth struct {
		JWTSecret string `mapstructure:"jwtSecret"`
		// JWTPreviousSecrets is the list of previous JWT signing keys
		// retained for VALIDATION ONLY. Tokens signed with any entry
		// here are still accepted; new tokens are always signed with
		// JWTSecret. Operators rotate by:
		//   1. Move current JWTSecret to head of JWTPreviousSecrets.
		//   2. Set JWTSecret to a fresh random string.
		//   3. Restart API; old sessions stay valid until they
		//      expire (TokenDuration), at which point the entry can
		//      be removed.
		// Closes F1.7.5 (Epic 17). Set via env
		// LLMSAFESPACES_AUTH_JWTPREVIOUSSECRETS as a comma-separated
		// list, OR via the YAML key `jwtPreviousSecrets: [...]`.
		JWTPreviousSecrets []string `mapstructure:"jwtPreviousSecrets"`
		// JWTIssuer is the iss claim minted on every token and validated
		// on every parse. Default "llmsafespaces". Set when deploying
		// multiple LLMSafeSpaces instances that should not accept each
		// other's tokens. Set via env LLMSAFESPACES_AUTH_JWTISSUER.
		JWTIssuer string `mapstructure:"jwtIssuer"`
		// JWTAudience is the aud claim minted on every token and validated
		// on every parse. Default "llmsafespaces". Same deployment-shape
		// rationale as JWTIssuer. Set via env
		// LLMSAFESPACES_AUTH_JWTAUDIENCE.
		JWTAudience        string        `mapstructure:"jwtAudience"`
		TokenDuration      time.Duration `mapstructure:"tokenDuration"`
		APIKeyPrefix       string        `mapstructure:"apiKeyPrefix"`
		CookieName         string        `mapstructure:"cookieName"`
		RememberMeDuration time.Duration `mapstructure:"rememberMeDuration"`
		// NOTE: the auth.registrationEnabled static config field was removed
		// (#1650). It was never read anywhere — registration gating lives in
		// the auth.registrationEnabled INSTANCE setting (runtime,
		// admin-toggleable, default true), enforced by
		// server.registrationGateMiddleware and advertised by /auth/config.
		// NOTE: the lockoutEnabled/lockoutAttempts/lockoutDuration fields
		// and their LLMSAFESPACES_AUTH_LOCKOUT* env reads were removed
		// (settings audit S6, F15): the auth.lockout* instance settings
		// always won, so the static values never applied.
		APIKeyDEKTTL time.Duration `mapstructure:"apiKeyDEKTTL"`
	} `mapstructure:"auth"`

	Security struct {
		AllowedOrigins       []string `mapstructure:"allowedOrigins"`
		AllowCredentials     bool     `mapstructure:"allowCredentials"`
		RootKeyProvider      string   `mapstructure:"rootKeyProvider"`
		SealedKeyPath        string   `mapstructure:"sealedKeyPath"`
		PassphrasePath       string   `mapstructure:"passphrasePath"`
		SkipMasterKeyWarning bool     `mapstructure:"skipMasterKeyWarning"`
		// KMS holds cloud KMS provider configuration (Epic 57 US-57.1).
		// When RootKeyProvider is "aws-kms", KMS.AWS.KeyArns must contain
		// ARNs for each purpose (providerCredentials, orgCredentials,
		// masterKek). See design/stories/epic-57-rce-resistance-hardening/
		// README.md D4 for the three-key model.
		KMS KMSConfig `mapstructure:"kms"`
	} `mapstructure:"security"`

	Logging struct {
		Level       string `mapstructure:"level"`
		Development bool   `mapstructure:"development"`
		Encoding    string `mapstructure:"encoding"`
	} `mapstructure:"logging"`

	// NOTE: the rateLimiting config block (api.config.rateLimiting Helm
	// values, LLMSAFESPACES_RATELIMITING_* env) was removed (settings audit
	// S6, F15): the rateLimiting.* instance settings always won, so Helm
	// `enabled: false` could never disable the limiter. The settings are
	// the single source; middleware.DefaultRateLimitConfig (= the schema
	// defaults) covers a settings outage.

	Proxy struct {
	} `mapstructure:"proxy"`

	// Billing holds Stripe configuration for org subscriptions (Epic 43).
	// When SecretKey is empty, a NoopCheckoutProvider is used and the webhook
	// endpoint rejects all deliveries — development/test mode.
	Billing struct {
		SecretKey          string            `mapstructure:"secretKey"`
		WebhookSecret      string            `mapstructure:"webhookSecret"`
		CheckoutSuccessURL string            `mapstructure:"checkoutSuccessUrl"`
		CheckoutCancelURL  string            `mapstructure:"checkoutCancelUrl"`
		PortalReturnURL    string            `mapstructure:"portalReturnUrl"`
		PlanPrices         map[string]string `mapstructure:"planPrices"`
		Meters             map[string]string `mapstructure:"meters"`
	} `mapstructure:"billing"`

	// Email holds outbound email configuration (US-43.2 invitations). When
	// Provider is empty or "noop", NoopProvider logs to stderr — no AWS
	// dependency. "ses" requires AWS credentials via IRSA or env.
	Email struct {
		Provider    string `mapstructure:"provider"`
		SESRegion   string `mapstructure:"sesRegion"`
		FromAddress string `mapstructure:"fromAddress"`
		BaseURL     string `mapstructure:"baseUrl"`
	} `mapstructure:"email"`

	// OIDC holds SSO login wiring (US-43.10, D17). RedirectBaseURL is the
	// origin the IdP redirects back to after authentication; the full callback
	// is {RedirectBaseURL}/api/v1/auth/sso/:orgSlug/callback. When empty the
	// start endpoint derives it from the incoming request. FrontendRedirectURL
	// is where the browser lands after a successful or failed SSO callback.
	OIDC struct {
		RedirectBaseURL     string `mapstructure:"redirectBaseUrl"`
		FrontendRedirectURL string `mapstructure:"frontendRedirectUrl"`
		// StateCookieName is the signed PKCE/state cookie name.
		StateCookieName string `mapstructure:"stateCookieName"`
	} `mapstructure:"oidc"`

	// Passkey holds WebAuthn Relying Party configuration (Epic 59). RPID is the
	// registrable domain shared across all access origins. When empty, passkey
	// endpoints are not registered (nil handler).
	Passkey struct {
		RPID          string   `mapstructure:"rpId"`
		RPName        string   `mapstructure:"rpName"`
		RPOrigins     []string `mapstructure:"rpOrigins"`
		DefaultSignup bool     `mapstructure:"defaultSignup"`
	} `mapstructure:"passkey"`

	// OrgSubdomainRouting holds Epic 54 (US-54.1) email-led login discovery
	// config. When BaseDomain is non-empty, POST /auth/lookup redirects found
	// users to https://<orgSlug>.<baseDomain>. When empty (subdomain routing
	// disabled — the default), the lookup falls back to the direct SSO start
	// URL (/api/v1/auth/sso/<slug>/start), which works regardless of chart
	// config. CookieDomain is the value set on the lsp_session cookie's
	// Domain attribute so the session survives root→subdomain redirects; it
	// is consumed by the auth cookie setter (US-54.3 wires it through Helm).
	OrgSubdomainRouting struct {
		BaseDomain   string `mapstructure:"baseDomain"`
		CookieDomain string `mapstructure:"cookieDomain"`
	} `mapstructure:"orgSubdomainRouting"`

	// Turnstile is Cloudflare's CAPTCHA. When Enabled, the /register
	// middleware validates the client-supplied cf-turnstile-response
	// token against SecretKey using VerifyURL. When Enabled but SecretKey
	// is empty, /register 500s at startup — fail-closed, don't run in
	// a state where the operator thinks Turnstile is on but it isn't.
	//
	// When Enabled is false, the middleware is a no-op and /register
	// accepts requests without a token. All chart-side wiring flows
	// through Enabled+SecretKey+SiteKey; there's no partial-config state.
	//
	// Wired via ops-prod cluster-config → chart values → env:
	//   LLMSAFESPACES_TURNSTILE_ENABLED     ("true" | unset)
	//   LLMSAFESPACES_TURNSTILE_SECRETKEY   (secretKeyRef; never in ConfigMap)
	//   LLMSAFESPACES_TURNSTILE_VERIFYURL   (defaults to Cloudflare production)
	Turnstile struct {
		Enabled   bool   `mapstructure:"enabled"`
		SecretKey string `mapstructure:"secretKey"`
		VerifyURL string `mapstructure:"verifyURL"`
	} `mapstructure:"turnstile"`

	// PreviewOrigin is the Epic-66 Phase-1 per-workspace preview origin
	// (<uuid>-preview.<baseDomain>). When Enabled, the API serves preview
	// hosts through the preview pipeline (signed one-time bootstrap →
	// __Host-pv cookie) and NEVER serves /api/* on those hosts. Fail-closed
	// like Turnstile: Enabled without BaseDomain+TokenSecret refuses to
	// boot. Off by default — the path-based dev-preview route is unaffected.
	//
	// Wired via ops-prod cluster-config → chart values → env:
	//   LLMSAFESPACES_PREVIEW_ORIGIN_ENABLED     ("true" | unset)
	//   LLMSAFESPACES_PREVIEW_ORIGIN_BASEDOMAIN  (ConfigMap)
	//   LLMSAFESPACES_PREVIEW_ORIGIN_TOKENSECRET (secretKeyRef; never ConfigMap)
	PreviewOrigin struct {
		Enabled     bool   `mapstructure:"enabled"`
		BaseDomain  string `mapstructure:"baseDomain"`
		TokenSecret string `mapstructure:"tokenSecret"`
		// FrameAncestors: origins allowed to embed preview pages
		// (CSP frame-ancestors; empty = no embedding). Env:
		// LLMSAFESPACES_PREVIEW_ORIGIN_FRAMEANCESTORS (comma-separated).
		FrameAncestors []string `mapstructure:"frameAncestors"`
	} `mapstructure:"previewOrigin"`

	// Workspace holds Helm-managed workspace defaults. Currently only
	// DefaultStorageClass is exposed here: when non-empty the API pins the
	// `workspace.defaultStorageClass` instance setting via SetHelmOverrides
	// so admins cannot override it via the settings UI (Tier 1). When
	// empty, the setting stays admin-mutable (Tier 2) with its DB-backed
	// value (which itself defaults to "" — meaning "use cluster default SC").
	//
	// This pathway exists so operators running LLMSafeSpaces on clusters
	// with dedicated low-durability StorageClasses (e.g. Longhorn 2-replica
	// pools) can declare that choice in the Helm chart rather than having
	// to remember to set it in the admin UI after every install/re-install.
	//
	// Wired via: values.yaml `workspace.defaultStorageClass` → API
	// ConfigMap `workspace.defaultStorageClass` → this field → app.go
	// configureStorageClassPolicy (SetHelmOverrides) → workspace service
	// Create path, where a differing request-body storageClass is a 422
	// (settings audit S5).
	//
	// MaxCPUMillicores / MaxMemoryMi (explicit workspace limits, design
	// NNNN_2026-12-27): the cluster caps on a workspace's guaranteed and
	// maximum CPU/memory. Sourced from the SAME Helm values the
	// controller's validating webhook reads (webhooks.maxWorkspace
	// {CPUMillicores,MemoryMi} → API ConfigMap workspace.max*), defaulting
	// to the controller flags' defaults (16000 / 65536) when unset, so the
	// API rejects create/resize/settings saves above the caps with a clear
	// 4xx instead of an opaque webhook denial. 0 = uncapped.
	Workspace struct {
		DefaultStorageClass string `mapstructure:"defaultStorageClass"`
		MaxCPUMillicores    int64  `mapstructure:"maxCPUMillicores"`
		MaxMemoryMi         int64  `mapstructure:"maxMemoryMi"`
	} `mapstructure:"workspace"`

	// Canary is the epic-71 / 0c production canary (#1312, metrics-only):
	// a per-class probe runner (snapshot-path liveness + S6
	// resolve-by-absence) that turns stale-state incidents into metrics
	// while the wave fixes land. Fail-closed like Turnstile: Enabled
	// without Classes refuses to boot (a canary probing nothing is a
	// false sense of coverage). Off by default; alerts are gated until
	// L3/L4 are green per the epic's wave plan.
	//
	// Wired via ops-prod cluster-config → chart values → env:
	//   LLMSAFESPACES_CANARY_ENABLED   ("true" | unset)
	//   LLMSAFESPACES_CANARY_INTERVAL  (Go duration; default 60s)
	//   LLMSAFESPACES_CANARY_TIMEOUT   (Go duration; default 2s)
	//   LLMSAFESPACES_CANARY_CLASSES   (comma-separated runtime-env names)
	Canary struct {
		Enabled  bool          `mapstructure:"enabled"`
		Interval time.Duration `mapstructure:"interval"`
		Timeout  time.Duration `mapstructure:"timeout"`
		Classes  []string      `mapstructure:"classes"`
	} `mapstructure:"canary"`

	// ReadinessHeartbeat (2027-01-02 incident: the API was not ready for
	// 72 minutes and nothing alerted). When enabled, every replica probes
	// its own /readyz each Interval and publishes ApiReady (1/0) plus the
	// DbAuthFailures delta to CloudWatch (Namespace, dimension Cluster). A
	// CloudWatch alarm treating MISSING data as breaching turns this into
	// a dead-man's switch that also fires when the pod, the node or the
	// whole cluster is gone. Off by default; Enabled without Region or
	// Cluster refuses to boot (an unaddressable heartbeat is no alarm).
	//
	// Wired via chart values (api.readinessHeartbeat.*) → env:
	//   LLMSAFESPACES_READINESSHEARTBEAT_ENABLED   ("true" | unset)
	//   LLMSAFESPACES_READINESSHEARTBEAT_NAMESPACE (default LLMSafeSpaces/API)
	//   LLMSAFESPACES_READINESSHEARTBEAT_REGION
	//   LLMSAFESPACES_READINESSHEARTBEAT_CLUSTER
	//   LLMSAFESPACES_READINESSHEARTBEAT_INTERVAL  (Go duration; default 60s)
	ReadinessHeartbeat struct {
		Enabled   bool          `mapstructure:"enabled"`
		Namespace string        `mapstructure:"namespace"`
		Region    string        `mapstructure:"region"`
		Cluster   string        `mapstructure:"cluster"`
		Interval  time.Duration `mapstructure:"interval"`
	} `mapstructure:"readinessHeartbeat"`

	// RelayOnlyKeyDelivery (Epic 72 / US-72.4, design 0058 §4.5): when
	// enabled, the API's batch builder (the one builder, US-70.2) emits
	// llm-provider entries with the scoped relay token + router URL from
	// the controller-staged handoff Secret (workspace-relay-<ws>) in the
	// workspace namespace, instead of raw provider keys. Off by default
	// (US-72.5 owns the flip); flag-off is byte-identical legacy batches
	// (mixed fleet, W15). The SAME deployment flag the controller
	// consumes (relayOnlyKeyDelivery.enabled in the chart).
	//
	// Wired via chart values → env:
	//   LLMSAFESPACES_RELAYONLYKEYDELIVERY_ENABLED   ("true" | unset)
	//   LLMSAFESPACES_RELAYONLYKEYDELIVERY_FALLBACK_MODE ("migration" | "strict"; default migration)
	RelayOnlyKeyDelivery struct {
		Enabled bool `mapstructure:"enabled"`
		// FallbackMode (design 0061 §4, M2): migration = not-ready
		// staging delivers pre-flip raw keys + relay_fallback_deliveries
		// _total (the migration default); strict = the fail-closed
		// class-mute (flip AFTER the counter reads zero 7 consecutive
		// days + the posture gate green — the runbook paragraph).
		FallbackMode string `mapstructure:"fallbackMode"`
	} `mapstructure:"relayOnlyKeyDelivery"`

	// Board (design 0067, ruling R6): the Task Board engine's
	// platform-deploy tunables — code defaults + override via helm
	// values.yaml → env (the same class as the relay/rate-limit knobs).
	// NEVER user-facing UI, NEVER per-project: worker count stays
	// per-project data (worker_slots on projects).
	//
	// Wired via chart values → env:
	//   LLMSAFESPACES_BOARD_ENABLED             ("true" | unset; default true — the engine dark-runs harmlessly with zero projects)
	//   LLMSAFESPACES_BOARD_ATTEMPTSCAP         (default 3 — the (N+1)th claim attempt escalates to pending_input)
	//   LLMSAFESPACES_BOARD_REVIEWROUNDCAP      (default 5 — the fail verdict reaching this many review rounds fails the story for a human)
	//   LLMSAFESPACES_BOARD_LEASESECONDS        (default 2700 — the death-detector window, 000050: movement renews, quiet gets the nudge ladder; wall-clock only bounds the provably-gone case)
	//   LLMSAFESPACES_BOARD_QUIETWAKESECONDS    (default 900 — the quiet-threshold wake's cadence, the 2026-12-16 starvation leg: a claim holder quiet this long gets a CONTINUE nudge, INDEPENDENT of the lease TTL; the env override REJECTS <=0 (the R6 invalid-ignored contract — a non-positive env value never clobbers the base), so the DISABLE posture is config-yaml-only: an explicit quietWakeSeconds <= 0 maps to the engine's disabled arm (quietWakeThresholdOf); chart values → env thread POSITIVE overrides)
	//   LLMSAFESPACES_BOARD_HEARTBEATLAPSESECONDS (default 5400 — #2043 two-clock split: the worker-anchored progress clock's staleness bound; past it, observation evidence cannot renew — the row takes the quiet arms; nil progress lapses immediately)
	//   LLMSAFESPACES_BOARD_NOADVANCEHEARTBEATCAP (default 3 — #2044 heartbeat-orbit budget: K presence-only heartbeat responses before the wedge verdict owns the row)
	//   LLMSAFESPACES_BOARD_THROTTLEBACKOFFSECONDS
	//   LLMSAFESPACES_BOARD_FAILUREBACKOFFSECONDS  (default 60 — #1813 failed-attempt backoff base) (default 300 — 429 cooldown on the task AND the project's slots)
	//   LLMSAFESPACES_BOARD_DRRQUANTUM          (default 1 — deficit-round-robin round allowance)
	//   LLMSAFESPACES_BOARD_SWEEPSECONDS        (default 30 — reconciler cadence)
	//   LLMSAFESPACES_BOARD_USERCLAIMCAP        (default 8 — #1747 per-user concurrent-claim cap)
	//   LLMSAFESPACES_BOARD_GLOBALCLAIMCAP      (default 64 — #1747 per-instance concurrent-claim cap)
	//   LLMSAFESPACES_BOARD_WORKERCAP           (default 8 — #2265 M2 workspace fleet cap: claimed rows per target workspace; worker_slots becomes a preference)
	//   LLMSAFESPACES_BOARD_MAXEDGESPERNODE     (default 16 — #1747 DAG blast-radius bound)
	//   LLMSAFESPACES_BOARD_MAXNODESPEREPIC     (default 64 — #1747 DAG blast-radius bound)
	//   LLMSAFESPACES_BOARD_WORKERSESSIONCAP    (default 50 — #1966 worker-session hard cap per workspace)
	//   LLMSAFESPACES_BOARD_WORKERSESSIONGRACESECONDS (default 3600 — #1966 retention grace floor)
	//   LLMSAFESPACES_BOARD_LEASEEVENTBUS_ADDR  (default unset — design 0072 S4: the nudge ladder's event publisher; unset keeps the v1 point-to-point leg verbatim. Arm WITH the controller's --workspace-eventbus-addr, same Redis)
	//   LLMSAFESPACES_BOARD_LEASEEVENTBUS_PASSWORD (the secretKeyRef spelling; a URL addr's own credentials win)
	Board struct {
		Enabled     bool `mapstructure:"enabled"`
		AttemptsCap int  `mapstructure:"attemptsCap"`
		// ReviewRoundCap bounds the fail-verdict review loop per story
		// (tsk-torrid-pulley-types): at the cap the story fails for a
		// human instead of re-queuing. <=0 falls back to the engine
		// default (5).
		ReviewRoundCap int `mapstructure:"reviewRoundCap"`
		LeaseSeconds   int `mapstructure:"leaseSeconds"`
		// #2043 two-clock split: the worker-anchored progress clock's
		// staleness bound (HeartbeatLapseThreshold on the board engine
		// config). <=0 falls back to the engine default (90m).
		HeartbeatLapseSeconds int `mapstructure:"heartbeatLapseSeconds"`
		// #2044 heartbeat-orbit budget: K consecutive heartbeat
		// responses whose declared watermark never crossed the claim
		// mint before presence-only renewal declines and the wedge
		// verdict owns the row (NoAdvanceHeartbeatCap on the board
		// engine config). <=0 falls back to the engine default (3).
		NoAdvanceHeartbeatCap int `mapstructure:"noAdvanceHeartbeatCap"`
		// #2100: the nudge rung's measurement window (seconds) — the
		// challenge's cost, DECOUPLED from leaseSeconds (the 45→20m
		// lease retune stays a separately-gated phase, never coupled
		// here). Default 600; the loader floors the knob at 300 (the
		// engine honors any positive value so integration pins can run
		// sub-floor windows — the 200ms LeaseDuration precedent).
		NudgeMeasureWindowSeconds int `mapstructure:"nudgeMeasureWindowSeconds"`
		// The quiet-threshold wake's cadence (seconds) — the 2026-12-16
		// starvation leg: a claim holder whose worker activity has been
		// quiet this long receives a CONTINUE nudge, INDEPENDENT of
		// leaseSeconds. Default 900 (~15m); <=0 DISABLES the arm (the
		// inert posture — the due-mark's lag=0 disabled shape). The
		// decoupling is the fix's whole point: the lease ladder only
		// sees due rows, so a stretched lease silently stretched the
		// nudge cadence with it.
		QuietWakeSeconds int `mapstructure:"quietWakeSeconds"`
		// #2124 dead-claim grace (seconds): how long a provably-dead
		// claimant (no session record) can hold a claim past its
		// mint-anchored expiry against the dead-claim depose escape
		// and the spawn-death scan — the honest lag cover
		// (session-index propagation, async spawn latency). <=0 falls
		// back to the engine default (5m).
		DeadClaimGraceSeconds int `mapstructure:"deadClaimGraceSeconds"`
		// #2128 fresh-due-mark guard: the observation plane's
		// trailing-frame lag bound in MILLISECONDS (DueMarkObservationLag
		// on the board engine config). A lease-due, sentinel-less row
		// whose due-mark stamp is younger than this may NOT renew on
		// movement/busy observation evidence — inside the window that
		// evidence can be the parking turn's own trailing frames (probe
		// B on v0.44.20: park 05:23:13.2 → due-mark 05:23:13.5 → sweep
		// renewed 05:23:13.887, +45m, no nudge), so the row takes the
		// quiet arms and the park's nudge lands within one measure
		// window. Default 1000 (the measured ~1s observation lag); the
		// engine treats <=0 as DISABLED (pre-#2128 behavior verbatim —
		// the rollback lever). Sub-second on purpose: the window bounds
		// a sub-second masking seam, so the knob is ms-grained unlike
		// the seconds-class lease knobs.
		DueMarkObservationLagMs int `mapstructure:"dueMarkObservationLagMs"`
		// ResumeReconcileGraceSeconds arms the lease→session→claim-token
		// chain reconcile's evidence grace (ResumeReconcileGrace on the
		// board engine config): how long a live claim's owning session may
		// show NO live-process evidence before the sweep reaps the
		// refresh-ghost lease and re-feeds the row. Default 300 (the 5m
		// phantom-reap bound — the same "how long may a live claim's owner
		// show no evidence" question). <=0 DISABLES the arm entirely (the
		// born-red control — the disabled posture is the pre-fix starved
		// world, pinned in pkg/board; the review r1 wiring fix exists so
		// the arm runs in PRODUCTION by default, not only in integration
		// pins that arm it by hand).
		ResumeReconcileGraceSeconds int `mapstructure:"resumeReconcileGraceSeconds"`
		// PresenceV2 arms the store-native evidence transport (#2100,
		// design Phase 2): ungated turn-end emission + store-side
		// advance derivation — the file-artifact class stops being
		// authoritative. Default TRUE (the class-kill IS the fix);
		// false is the kill-switch restoring the v1 path verbatim on
		// BOTH halves (the agentd side reads the same env).
		PresenceV2 bool `mapstructure:"presenceV2"`
		// LadderV3 arms the board engine's presence consult (design
		// 0073 lane 2, §11): the v3 decision rungs, the store-native
		// ordinal anchor, the R1 response-quantum rule, the #2044
		// strike widening, and the §3.5 due-mark leg. Default TRUE
		// since §11 lane 4's flag flip (the staged default-on rollout;
		// env/config false is the kill-switch restoring the v2 graph
		// verbatim on process restart). The pinned flip order held in
		// the landings (publisher PR first, engine consult second,
		// demotions last) and holds per-workspace by construction: the
		// consult is additionally conditioned on that workspace's
		// presence channel being observed fresh (the F8 coverage gate)
		// — a workspace whose publisher has not started (no channel
		// row) is the feature-off shape and takes the v2 graph, never
		// the 2026-10-29 mid-tool false-wedge.
		LadderV3               bool `mapstructure:"ladderV3"`
		ThrottleBackoffSeconds int  `mapstructure:"throttleBackoffSeconds"`
		FailureBackoffSeconds  int  `mapstructure:"failureBackoffSeconds"`
		DRRQuantum             int  `mapstructure:"drrQuantum"`
		SweepSeconds           int  `mapstructure:"sweepSeconds"`
		UserClaimCap           int  `mapstructure:"userClaimCap"`
		GlobalClaimCap         int  `mapstructure:"globalClaimCap"`
		MaxEdgesPerNode        int  `mapstructure:"maxEdgesPerNode"`
		MaxNodesPerEpic        int  `mapstructure:"maxNodesPerEpic"`
		// WorkerCap (#2265 M2, design 0076 §4): the WORKSPACE fleet cap —
		// concurrently claimed rows (in_progress + in_review with a live
		// token; reviewers are fleet members) per target workspace, the
		// real concurrency bound at every claim-mint site. Never
		// user-facing, never per-project (the hard resource-cap class);
		// per-project worker_slots becomes a preference tier. <=0 clamps
		// to the default 8 at use.
		WorkerCap int `mapstructure:"workerCap"`
		// #1966 worker retention: hard cap on worker sessions per
		// workspace (oldest hard-deleted past it) and the grace floor
		// (never delete a worker session updated more recently than
		// this). <=0 falls back to the ruling defaults (50 / 3600s) at
		// the retainer.
		// QuotaMaxTopLevelSessions (the owner's 2026-12-21 ruling):
		// the top-level session quota's cap — active AND archived
		// counted; creation refused at the cap, never auto-deleted.
		// <=0 falls back to the default (75).
		QuotaMaxTopLevelSessions int `mapstructure:"quotaMaxTopLevelSessions"`
		// QuotaMaxWorkerSessions mirrors board.workerCap for the
		// quota surface's display (ONE number, two homes — the
		// board's cap is the enforcement; this is the display's
		// mirror). <=0 falls back to board.workerCap.
		QuotaMaxWorkerSessions int `mapstructure:"quotaMaxWorkerSessions"`
		WorkerSessionCap       int `mapstructure:"workerSessionCap"`
		WorkerSessionGraceSecs int `mapstructure:"workerSessionGraceSeconds"`
		// RoutineSessionCap / RoutineSessionGraceSecs (S8, the
		// session anti-entropy root cause's G2): the preserved-routine
		// retention cap per workspace (oldest preserved routine
		// sessions hard-deleted past it) and its grace floor. These
		// sessions ride this cap, not the top-level quota. <=0 falls
		// back to the defaults (25 / 3600s) at the retainer.
		RoutineSessionCap       int `mapstructure:"routineSessionCap"`
		RoutineSessionGraceSecs int `mapstructure:"routineSessionGraceSeconds"`
		// LeaseEventbus arms the API-side nudge-ladder publisher (design
		// 0072 S4): the ladder's decisions (nudge/renewal/wedge/reclaim)
		// publish onto the per-workspace event stream, where agentd's
		// lease consumer group delivers. Addr is host:port or a
		// credentialess redis:// URL; the password is the
		// secretKeyRef spelling (a URL's own credentials win).
		// ONE POSTURE WITH THE AGENTD EDGE: arm this together with the
		// controller's --workspace-eventbus-addr against the SAME
		// Redis — arm both or neither (a published nudge whose
		// workspace runs an unarmed agentd has no consumer). Empty addr
		// (the default) keeps the v1 point-to-point leg verbatim.
		// Env: LLMSAFESPACES_BOARD_LEASEEVENTBUS_ADDR / _PASSWORD.
		LeaseEventbus struct {
			Addr     string `mapstructure:"addr"`
			Password string `mapstructure:"password"`
		} `mapstructure:"leaseEventbus"`
		// Eventbus arms the API-side board bus legs (design 0072 S6):
		// the committed-board-events publisher (board.{project}.event +
		// task.{id}.stage_changed), the stamp publisher
		// (task.{id}.stamped), and the SSE consumer join that serves
		// board.event frames from the stream. When unset it FALLS BACK
		// to LeaseEventbus's values — one Redis, one arming posture,
		// the S4 knob keeps working unchanged. Same addr spelling and
		// same ONE POSTURE rule as LeaseEventbus (arm with the
		// controller's --workspace-eventbus-addr; arm both or neither).
		// Empty effective addr (the default) keeps every v1 leg
		// verbatim: the board SSE publisher stays point-to-point and
		// no consumer joins the streams.
		// Env: LLMSAFESPACES_BOARD_EVENTBUS_ADDR / _PASSWORD.
		Eventbus struct {
			Addr     string `mapstructure:"addr"`
			Password string `mapstructure:"password"`
		} `mapstructure:"eventbus"`
	} `mapstructure:"board"`

	// ImageFactory holds the image-factory config (design/0046; provider
	// seam: image-factory design §3.6).
	//
	// Provider selects the build provider by its registered name
	// ("github-runner", "codebuild-ecr", …) and Providers holds each
	// provider's own config subtree; a provider decodes ONLY its own
	// (imageFactory.providers.<name>), so adding a provider never touches
	// this struct. An explicit but unregistered or invalid Provider fails
	// boot. Provider secrets are NOT config: each provider reads its
	// declared env vars itself (provider.Meta.SecretEnv).
	//
	// Legacy keys (Provider unset): ImageRepo, CallbackURL and
	// GHDispatcher configure "github-runner" exactly as before; without
	// its GitHub App credentials (env LLMSAFESPACES_IMAGE_FACTORY_APP_ID /
	// _APP_PRIVATE_KEY) image builds are disabled (POST /configs returns
	// 503). CallbackURL is also the core's callback base URL for any push
	// provider. When LLMExplainer.BaseURL is empty, the failure explainer
	// uses a fallback string.
	ImageFactory struct {
		Provider     string                    `mapstructure:"provider"`
		Providers    map[string]map[string]any `mapstructure:"providers"`
		ImageRepo    string                    `mapstructure:"imageRepo"`
		CallbackURL  string                    `mapstructure:"callbackURL"`
		GHDispatcher struct {
			Owner      string `mapstructure:"owner"`
			Repo       string `mapstructure:"repo"`
			WorkflowID string `mapstructure:"workflowId"`
			Ref        string `mapstructure:"ref"`
		} `mapstructure:"ghDispatcher"`
		LLMExplainer struct {
			BaseURL string `mapstructure:"baseUrl"`
			Model   string `mapstructure:"model"`
			APIKey  string `mapstructure:"apiKey"`
		} `mapstructure:"llmExplainer"`
	} `mapstructure:"imageFactory"`

	// ModelProbe holds the workspace model health probe's config (the
	// 2026-12-13 provider-exhaustion incident's spawn-surface line):
	// a control-plane synthetic generation — ONE-token completion of
	// the workspace default model — surfaced in board_health
	// (default_model {id, status, last_probe}). Default OFF: the prober
	// constructs only when enabled, and the health line is absent then
	// (never a fabricated verdict).
	ModelProbe struct {
		Enabled      bool   `mapstructure:"enabled"`
		BaseURL      string `mapstructure:"baseUrl"`
		APIKey       string `mapstructure:"apiKey"`
		Model        string `mapstructure:"model"` // "" = resolve from the workspaces' default_model
		IntervalSecs int    `mapstructure:"intervalSecs"`
		TimeoutSecs  int    `mapstructure:"timeoutSecs"`
		MaxModels    int    `mapstructure:"maxModels"`
	} `mapstructure:"modelProbe"`

	// Terminal holds the WebSocket terminal proxy's security config.
	//
	// AllowedOrigins governs the gorilla/websocket Upgrader's CheckOrigin:
	//   - Empty (default): same-origin only. Browser requests whose Origin
	//     does not match the API's own Host are rejected at upgrade.
	//     Non-browser clients (no Origin) are accepted; they authenticate
	//     via the single-use ticket, not cookies.
	//   - Contains "*": all origins accepted (the historical behavior).
	//     Operators who really want this must opt in explicitly.
	//   - Otherwise: same-origin requests plus anything in the list.
	//
	// Wired via: values.yaml `terminal.allowedOrigins` → API ConfigMap
	// `terminal.allowedOrigins` → this field → app.go → NewTerminalHandler.
	// Default empty so an out-of-the-box install is fail-closed against
	// cross-site WebSocket hijacking (G35).
	Terminal struct {
		AllowedOrigins []string `mapstructure:"allowedOrigins"`
	} `mapstructure:"terminal"`
}

// KMSConfig holds cloud KMS provider configuration for the master KEK
// (Epic 57 US-57.1/57.3). When Security.RootKeyProvider is "aws-kms",
// KMS.AWS must be fully configured. When "gcp-kms", KMS.GCP.
// Otherwise this struct is ignored.
type KMSConfig struct {
	AWS AWSKMSConfig `mapstructure:"aws"`
	GCP GCPKMSConfig `mapstructure:"gcp"`
}

// AWSKMSConfig holds AWS KMS-specific provider configuration.
// CredentialsFile is the path to an AWS shared-credentials file mounted
// from a K8s Secret (D2: file-mount, not IRSA — narrower trust surface).
// Region is the AWS region of the configured keys. KeyArns maps purpose
// strings to KMS key ARNs; exactly three purposes are expected (D4):
// "providerCredentials", "orgCredentials", "masterKek".
type AWSKMSConfig struct {
	Region          string            `mapstructure:"region"`
	CredentialsFile string            `mapstructure:"credentialsFile"`
	KeyArns         map[string]string `mapstructure:"keyArns"`
}

// GCPKMSConfig holds GCP KMS-specific provider configuration (US-57.3).
// Parallel to AWSKMSConfig. CredentialsFile is the path to a service-account
// JSON file mounted from a K8s Secret. KeyNames maps purpose strings to
// GCP KMS key resource names.
type GCPKMSConfig struct {
	CredentialsFile string            `mapstructure:"credentialsFile"`
	KeyNames        map[string]string `mapstructure:"keyNames"`
}

// Load loads configuration from file and environment variables
//
//nolint:gocyclo // grandfathered; tracked for incremental reduction per .golangci.yml
func Load(path string) (*Config, error) {
	var config Config

	// Set up viper
	v := viper.New()
	v.SetConfigType("yaml")

	// Read config file
	if path != "" {
		v.SetConfigFile(path)
	} else {
		// Look for config in default locations
		v.AddConfigPath("./config")
		v.AddConfigPath(".")
		v.SetConfigName("config")
	}

	// Read config file
	if err := v.ReadInConfig(); err != nil {
		return nil, fmt.Errorf("failed to read config file: %w", err)
	}

	// Set up environment variable overrides.
	// Replace underscores with dots so LLMSAFESPACES_KUBERNETES_INCLUSTER maps
	// to the nested viper key kubernetes.incluster (matches struct tag inCluster).
	v.SetEnvPrefix("LLMSAFESPACES")
	v.SetEnvKeyReplacer(strings.NewReplacer(".", "_"))
	v.AutomaticEnv()
	// Explicit bindings for nested keys that AutomaticEnv misses because
	// viper only replaces dots→underscores in env names, not the reverse.
	_ = v.BindEnv("kubernetes.inCluster", "LLMSAFESPACES_KUBERNETES_INCLUSTER")
	_ = v.BindEnv("kubernetes.configPath", "LLMSAFESPACES_KUBERNETES_CONFIGPATH")
	_ = v.BindEnv("server.inferenceRelayURL", "LLMSAFESPACES_SERVER_INFERENCERELAYURL")
	_ = v.BindEnv("modelProbe.enabled", "LLMSAFESPACES_MODELPROBE_ENABLED")
	_ = v.BindEnv("modelProbe.baseUrl", "LLMSAFESPACES_MODELPROBE_BASEURL")
	_ = v.BindEnv("modelProbe.apiKey", "LLMSAFESPACES_MODELPROBE_APIKEY")
	_ = v.BindEnv("modelProbe.model", "LLMSAFESPACES_MODELPROBE_MODEL")
	_ = v.BindEnv("modelProbe.intervalSecs", "LLMSAFESPACES_MODELPROBE_INTERVALSECS")
	_ = v.BindEnv("modelProbe.timeoutSecs", "LLMSAFESPACES_MODELPROBE_TIMEOUTSECS")
	_ = v.BindEnv("modelProbe.maxModels", "LLMSAFESPACES_MODELPROBE_MAXMODELS")
	_ = v.BindEnv("modelProbe.baseUrl", "LLMSAFESPACES_MODELPROBE_BASEURL")
	_ = v.BindEnv("modelProbe.apiKey", "LLMSAFESPACES_MODELPROBE_APIKEY")
	_ = v.BindEnv("modelProbe.model", "LLMSAFESPACES_MODELPROBE_MODEL")
	_ = v.BindEnv("modelProbe.intervalSecs", "LLMSAFESPACES_MODELPROBE_INTERVALSECONDS")
	_ = v.BindEnv("modelProbe.timeoutSecs", "LLMSAFESPACES_MODELPROBE_TIMEOUTSECONDS")
	_ = v.BindEnv("modelProbe.maxModels", "LLMSAFESPACES_MODELPROBE_MAXMODELS")
	// Epic 72 / US-72.4: relay-only batch emission flag (same chart flag
	// the controller consumes).
	_ = v.BindEnv("relayOnlyKeyDelivery.enabled", "LLMSAFESPACES_RELAYONLYKEYDELIVERY_ENABLED")
	// M2: the fallback mode env (chart default migration).
	_ = v.BindEnv("relayOnlyKeyDelivery.fallbackMode", "LLMSAFESPACES_RELAYONLYKEYDELIVERY_FALLBACK_MODE")
	v.SetDefault("relayOnlyKeyDelivery.fallbackMode", "migration")

	// Explicit workspace limits: mirror the controller's
	// --max-workspace-{cpu-millicores,memory-mi} flag defaults.
	v.SetDefault("workspace.maxCPUMillicores", 16000)
	v.SetDefault("workspace.maxMemoryMi", 65536)

	// Board (design 0067, ruling R6): platform-deploy knobs, chart → env.
	v.SetDefault("board.enabled", true)
	v.SetDefault("board.attemptsCap", 3)
	v.SetDefault("board.leaseSeconds", 2700)
	v.SetDefault("board.quietWakeSeconds", 900)
	// #2043: the progress clock's staleness bound — 2 lease windows
	// (one nudge-measurement window + one response-grace window).
	v.SetDefault("board.heartbeatLapseSeconds", 5400)
	v.SetDefault("board.noAdvanceHeartbeatCap", 3)
	// #2100: the nudge measurement window — default 10m.
	v.SetDefault("board.nudgeMeasureWindowSeconds", 600)
	v.SetDefault("board.deadClaimGraceSeconds", 300)
	v.SetDefault("board.dueMarkObservationLagMs", 1000)
	// #2402 (the 2026-12-15 dispatch-starvation fix): the resume-time
	// lease reconcile's evidence grace — the loader arms the 5m
	// phantom-reap bound by default so the chain reconcile runs in
	// production (the review r1 finding: an engine knob with no deploy
	// surface is a silent no-op; <=0 here stays the disable lever).
	v.SetDefault("board.resumeReconcileGraceSeconds", 300)
	v.SetDefault("board.presenceV2", true)
	// 0073 §11 lane 4: default ON — the staged default-on rollout (the
	// pinned flip order held in the landings; the per-workspace
	// channel-freshness coverage gate rides the engine side, so a
	// workspace without a live publisher takes the v2 graph — the
	// default-on flip can never re-create the mid-tool false-wedge).
	// env/config false is the kill-switch restoring the v2 graph.
	v.SetDefault("board.ladderV3", true)
	v.SetDefault("board.throttleBackoffSeconds", 300)
	// #1813: failed-attempt auto-return-to-ready BASE backoff (doubling
	// per consecutive failure, capped at 1h engine-side).
	v.SetDefault("board.failureBackoffSeconds", 60)
	v.SetDefault("board.drrQuantum", 1)
	v.SetDefault("board.sweepSeconds", 30)
	// #2265 M2 (design 0076 §4.4): the workspace fleet cap — the
	// owner's 2026-12-21 quota ruling set it to 25 (the per-owner
	// precedent's dial raised; the bare deploy and the chart agree —
	// the display/enforcement divergence class the review flagged).
	v.SetDefault("board.workerCap", 25)

	// Epic 57 US-57.1: KMS nested-key bindings.
	bindKMSEnvVars(v)

	// Unmarshal config
	if err := v.Unmarshal(&config); err != nil {
		return nil, fmt.Errorf("failed to unmarshal config: %w", err)
	}

	// Apply manual env-var overrides for fields that viper's AutomaticEnv
	// misses (nested keys, comma-separated lists, typed values). Extracted
	// to keep Load()'s cyclomatic complexity under the linter threshold.
	applyEnvOverrides(&config)

	// Board knobs (design 0067 R6): the int/bool fields viper's
	// AutomaticEnv misses on nested keys — the relay-knob class.
	applyBoardEnvOverrides(&config)

	// JWT iss/aud defaults + Turnstile env overrides + CORS validation:
	// all extracted to helpers for the same reason.
	applyAuthDefaults(&config)
	if err := applyTurnstileEnv(&config); err != nil {
		return nil, err
	}
	if err := applyPreviewOriginEnv(&config); err != nil {
		return nil, err
	}
	if err := validateRelayFallbackMode(&config); err != nil {
		return nil, fmt.Errorf("invalid config: %w", err)
	}
	if err := validateCanary(&config); err != nil {
		return nil, err
	}
	if err := validateReadinessHeartbeat(&config); err != nil {
		return nil, err
	}
	if err := validateSecurity(&config); err != nil {
		return nil, err
	}

	return &config, nil
}

// applyEnvOverrides applies manual os.Getenv overrides for config fields
// that viper's AutomaticEnv doesn't reliably reach (nested struct keys,
// comma-separated lists, typed values like durations and ints). Each block
// follows the same pattern: read env, parse if needed, assign if non-empty.
//
// This function is extracted from Load() to keep the latter's cyclomatic
// complexity under the project linter threshold (65). Every if-statement
// here would otherwise contribute to Load's complexity score.
func applyEnvOverrides(config *Config) {
	if v := os.Getenv("LLMSAFESPACES_DATABASE_PASSWORD"); v != "" {
		config.Database.Password = v
	}
	if v := os.Getenv("LLMSAFESPACES_DATABASE_PASSWORD_FILE"); v != "" {
		config.Database.PasswordFile = v
	}
	if v := os.Getenv("LLMSAFESPACES_REDIS_PASSWORD"); v != "" {
		config.Redis.Password = v
	}
	// #465: TLS toggle for managed Redis (ElastiCache, Memorystore, etc.).
	// Accepts "1", "true", "yes" (case-insensitive). Anything else is false.
	if v := os.Getenv("LLMSAFESPACES_REDIS_TLS"); v != "" {
		config.Redis.TLS = isTruthy(v)
	}
	if v := os.Getenv("LLMSAFESPACES_REDIS_INSECURE_SKIP_VERIFY"); v != "" {
		config.Redis.InsecureSkipVerify = isTruthy(v)
	}
	if v := os.Getenv("LLMSAFESPACES_AUTH_JWTSECRET"); v != "" {
		config.Auth.JWTSecret = v
	}

	// Image factory config overrides.
	applyImageFactoryEnvOverrides(config)

	// Epic-71 / 0c: canary knob plumbing.
	applyCanaryEnv(config)

	applyReadinessHeartbeatEnv(config)
}

// applyReadinessHeartbeatEnv loads the readiness heartbeat knobs (see
// Config.ReadinessHeartbeat). A malformed or non-positive interval keeps
// the default; validateReadinessHeartbeat owns the boot refusal.
func applyReadinessHeartbeatEnv(config *Config) {
	hb := &config.ReadinessHeartbeat
	if v := os.Getenv("LLMSAFESPACES_READINESSHEARTBEAT_ENABLED"); v != "" {
		hb.Enabled = isTruthy(v)
	}
	if v := os.Getenv("LLMSAFESPACES_READINESSHEARTBEAT_NAMESPACE"); v != "" {
		hb.Namespace = v
	}
	if v := os.Getenv("LLMSAFESPACES_READINESSHEARTBEAT_REGION"); v != "" {
		hb.Region = v
	}
	if v := os.Getenv("LLMSAFESPACES_READINESSHEARTBEAT_CLUSTER"); v != "" {
		hb.Cluster = v
	}
	if v := os.Getenv("LLMSAFESPACES_READINESSHEARTBEAT_INTERVAL"); v != "" {
		if d, err := time.ParseDuration(v); err == nil && d > 0 {
			hb.Interval = d
		}
	}
	if hb.Namespace == "" {
		hb.Namespace = "LLMSafeSpaces/API"
	}
	if hb.Interval <= 0 {
		hb.Interval = 60 * time.Second
	}
}

// validateReadinessHeartbeat refuses boot on an enabled heartbeat that
// cannot be addressed: the alarm keys on Region + the Cluster dimension,
// so publishing without either would leave the alarm permanently
// INSUFFICIENT/missing — a silent dead man's switch.
func validateReadinessHeartbeat(config *Config) error {
	hb := config.ReadinessHeartbeat
	if !hb.Enabled {
		return nil
	}
	if strings.TrimSpace(hb.Region) == "" || strings.TrimSpace(hb.Cluster) == "" {
		return fmt.Errorf("readinessHeartbeat.enabled is true but region or cluster is empty — the CloudWatch alarm keys on both; set them or disable the heartbeat")
	}
	return nil
}

// applyCanaryEnv loads the canary config from env vars that viper's
// AutomaticEnv doesn't reliably reach (nested keys, comma-separated
// lists, durations). Malformed durations degrade to the defaults
// (IntervalFromEnv convention); Enabled+Classes validation is
// validateCanary's, applied in Load.
func applyCanaryEnv(config *Config) {
	if v := os.Getenv("LLMSAFESPACES_CANARY_ENABLED"); v != "" {
		config.Canary.Enabled = isTruthy(v)
	}
	if v := os.Getenv("LLMSAFESPACES_CANARY_INTERVAL"); v != "" {
		if d, err := time.ParseDuration(v); err == nil && d > 0 {
			config.Canary.Interval = d
		}
	}
	if v := os.Getenv("LLMSAFESPACES_CANARY_TIMEOUT"); v != "" {
		if d, err := time.ParseDuration(v); err == nil && d > 0 {
			config.Canary.Timeout = d
		}
	}
	if v := os.Getenv("LLMSAFESPACES_CANARY_CLASSES"); v != "" {
		var classes []string
		for _, c := range strings.Split(v, ",") {
			if c = strings.TrimSpace(c); c != "" {
				classes = append(classes, c)
			}
		}
		config.Canary.Classes = classes
	}
}

// validateRelayFallbackMode (M2, design 0061 §4): the enum is
// fail-loud — a typo ("srtict") must REFUSE boot, not silently arm the
// fail-open raw-key path for an operator who intended fail-closed
// (fallbackMode != "strict" arms migration; the bar is the repo's own
// config-load convention).
func validateRelayFallbackMode(config *Config) error {
	switch config.RelayOnlyKeyDelivery.FallbackMode {
	case "migration", "strict":
		return nil
	default:
		return fmt.Errorf("relayOnlyKeyDelivery.fallbackMode must be \"migration\" or \"strict\", got %q", config.RelayOnlyKeyDelivery.FallbackMode)
	}
}

// validateCanary fails boot on the one partial-config state that would
// silently defeat the canary's purpose: enabled with no classes probes
// nothing while looking enabled (the Turnstile fail-closed discipline).
func validateCanary(config *Config) error {
	if config.Canary.Enabled && len(config.Canary.Classes) == 0 {
		return fmt.Errorf("canary.enabled is true but canary.classes is empty — a canary probing nothing is false coverage; configure classes or disable the knob")
	}
	return nil
}

// applyImageFactoryEnvOverrides loads image-factory secrets from env vars
// that viper's AutomaticEnv doesn't reach (nested struct keys). Extracted
// from applyEnvOverrides to keep cyclomatic complexity under the linter
// threshold.
func applyImageFactoryEnvOverrides(config *Config) {
	// The GitHub App credentials (LLMSAFESPACES_IMAGE_FACTORY_APP_ID /
	// _APP_PRIVATE_KEY) are no longer config: the github-runner provider
	// reads them itself (image-factory design §3.7).
	if v := os.Getenv("LLMSAFESPACES_IMAGE_FACTORY_LLM_KEY"); v != "" {
		config.ImageFactory.LLMExplainer.APIKey = v
	}

	// F1.7.5: comma-separated list of previous JWT secrets for
	// rotation-during-grace-period validation.
	if envPrev := os.Getenv("LLMSAFESPACES_AUTH_JWTPREVIOUSSECRETS"); envPrev != "" {
		var out []string
		for _, p := range strings.Split(envPrev, ",") {
			p = strings.TrimSpace(p)
			if p != "" {
				out = append(out, p)
			}
		}
		if len(out) > 0 {
			config.Auth.JWTPreviousSecrets = out
		}
	}

	if v := os.Getenv("LLMSAFESPACES_AUTH_REMEMBEREDURATION"); v != "" {
		if d, err := time.ParseDuration(v); err == nil && d > 0 {
			config.Auth.RememberMeDuration = d
		}
	}

	if v := os.Getenv("LLMSAFESPACES_SECURITY_ALLOWEDORIGINS"); v != "" {
		config.Security.AllowedOrigins = strings.Split(v, ",")
	}
	if v := os.Getenv("LLMSAFESPACES_SECURITY_ALLOWCREDENTIALS"); v == "true" {
		config.Security.AllowCredentials = true
	}
	if v := os.Getenv("LLMSAFESPACES_SECURITY_ROOTKEYPROVIDER"); v != "" {
		config.Security.RootKeyProvider = v
	}
	if v := os.Getenv("LLMSAFESPACES_SECURITY_SEALEDKEYPATH"); v != "" {
		config.Security.SealedKeyPath = v
	}
	if v := os.Getenv("LLMSAFESPACES_SECURITY_PASSPHRASEPATH"); v != "" {
		config.Security.PassphrasePath = v
	}
	if v := os.Getenv("LLMSAFESPACES_SECURITY_SKIPMASTERKEYWARNING"); v == "true" {
		config.Security.SkipMasterKeyWarning = true
	}

	if v := os.Getenv("LLMSAFESPACES_BILLING_SECRETKEY"); v != "" {
		config.Billing.SecretKey = v
	}
	if v := os.Getenv("LLMSAFESPACES_BILLING_WEBHOOKSECRET"); v != "" {
		config.Billing.WebhookSecret = v
	}
	if v := os.Getenv("LLMSAFESPACES_BILLING_CHECKOUTSUCCESSURL"); v != "" {
		config.Billing.CheckoutSuccessURL = v
	}
	if v := os.Getenv("LLMSAFESPACES_BILLING_CHECKOUTCANCELURL"); v != "" {
		config.Billing.CheckoutCancelURL = v
	}
	if v := os.Getenv("LLMSAFESPACES_BILLING_PORTALRETURNURL"); v != "" {
		config.Billing.PortalReturnURL = v
	}
	if v := os.Getenv("LLMSAFESPACES_EMAIL_PROVIDER"); v != "" {
		config.Email.Provider = v
	}
	if v := os.Getenv("LLMSAFESPACES_EMAIL_SESREGION"); v != "" {
		config.Email.SESRegion = v
	}
	if v := os.Getenv("LLMSAFESPACES_EMAIL_FROMADDRESS"); v != "" {
		config.Email.FromAddress = v
	}
	if v := os.Getenv("LLMSAFESPACES_EMAIL_BASEURL"); v != "" {
		config.Email.BaseURL = v
	}
	if v := os.Getenv("LLMSAFESPACES_OIDC_REDIRECTBASEURL"); v != "" {
		config.OIDC.RedirectBaseURL = v
	}
	if v := os.Getenv("LLMSAFESPACES_OIDC_FRONTENDREDIRECTURL"); v != "" {
		config.OIDC.FrontendRedirectURL = v
	}
	if v := os.Getenv("LLMSAFESPACES_OIDC_STATECOOKIENAME"); v != "" {
		config.OIDC.StateCookieName = v
	}
	for _, envKey := range []string{
		"LLMSAFESPACES_BILLING_PLANPRICES_TEAM",
		"LLMSAFESPACES_BILLING_PLANPRICES_BUSINESS",
		"LLMSAFESPACES_BILLING_PLANPRICES_ENTERPRISE",
		"LLMSAFESPACES_BILLING_PLANPRICES_PRO",
	} {
		if v := os.Getenv(envKey); v != "" {
			plan := strings.ToLower(strings.TrimPrefix(envKey, "LLMSAFESPACES_BILLING_PLANPRICES_"))
			if config.Billing.PlanPrices == nil {
				config.Billing.PlanPrices = make(map[string]string)
			}
			config.Billing.PlanPrices[plan] = v
		}
	}
	for _, envKey := range []string{
		"LLMSAFESPACES_BILLING_METERS_LLM_TOKENS",
		"LLMSAFESPACES_BILLING_METERS_COMPUTE_SECONDS",
	} {
		if v := os.Getenv(envKey); v != "" {
			meter := strings.ToLower(strings.TrimPrefix(envKey, "LLMSAFESPACES_BILLING_METERS_"))
			if config.Billing.Meters == nil {
				config.Billing.Meters = make(map[string]string)
			}
			config.Billing.Meters[meter] = v
		}
	}

	// Pod identity for leader election. Set via the Downward API in the
	// chart (metadata.name → LLMSAFESPACES_KUBERNETES_PODNAME). Without
	// this, leader election panics with "Lock identity is empty".
	if envPodName := os.Getenv("LLMSAFESPACES_KUBERNETES_PODNAME"); envPodName != "" {
		config.Kubernetes.PodName = envPodName
	}

	// Defensive fallback: if PodName is still empty but leader election is
	// enabled, fall back to os.Hostname() (the pod's hostname matches its
	// name in Kubernetes by default). Better than panicking.
	if config.Kubernetes.LeaderElection.Enabled && config.Kubernetes.PodName == "" {
		if hn, err := os.Hostname(); err == nil && hn != "" {
			config.Kubernetes.PodName = hn
		}
	}
}

// applyAuthDefaults populates Auth.JWTIssuer / Auth.JWTAudience with the
// "llmsafespaces" defaults when the operator hasn't set them. Production
// deploys go through Load(); tests construct Service directly via New(),
// which also calls this.
func applyAuthDefaults(config *Config) {
	if config.Auth.JWTIssuer == "" {
		config.Auth.JWTIssuer = DefaultJWTIssuer
	}
	if config.Auth.JWTAudience == "" {
		config.Auth.JWTAudience = DefaultJWTAudience
	}
}

// validateSecurity enforces startup-time invariants on SecurityConfig.
//
// Today: AllowedOrigins=["*"] + AllowCredentials=true is forbidden. The CORS
// spec (Fetch §3.2.1) forbids this combination because it would let any
// website read authenticated responses from this API in a victim's browser.
// Browsers reject the combo client-side, but relying on browser enforcement
// is not a security posture — a misconfigured deploy would silently produce
// broken CORS responses with no server-side signal. Fail-closed at boot
// instead: refuse to start, log the cause, operator fixes the chart values.
//
// Mirrors the Turnstile fail-closed guard pattern (applyTurnstileEnv).
var errCORSWildcardWithCredentials = fmt.Errorf("config: security.allowedOrigins=\"*\" is incompatible with security.allowCredentials=true; use an explicit origin list when allowCredentials is true")

func validateSecurity(config *Config) error {
	if !config.Security.AllowCredentials {
		return nil
	}
	for _, o := range config.Security.AllowedOrigins {
		if o == "*" {
			return errCORSWildcardWithCredentials
		}
	}
	return nil
}

// applyTurnstileEnv applies LLMSAFESPACES_TURNSTILE_* env overrides to
// config.Turnstile and returns an error when Enabled=true and SecretKey
// is empty (fail-closed guard).
//
// The env layer is separate from the YAML/viper unmarshal path because
// the secret is loaded via a K8s Secret + valueFrom.secretKeyRef in the
// chart, and viper's AutomaticEnv doesn't pick up nested keys reliably
// when they contain dots.
// applyPreviewOriginEnv applies LLMSAFESPACES_PREVIEW_ORIGIN_* env
// overrides and enforces the fail-closed guard: Enabled=true without
// BaseDomain and TokenSecret refuses to boot (mirrors errCORSWildcard-
// WithCredentials / Turnstile posture — never run in a state where the
// operator thinks preview origins are on but they aren't, or worse, on
// with an empty HMAC key that would make every token forgeable).
//
// The env layer is separate from the YAML path because the secret arrives
// via a K8s Secret + secretKeyRef (same reason as Turnstile).
func applyPreviewOriginEnv(config *Config) error {
	if v := os.Getenv("LLMSAFESPACES_PREVIEW_ORIGIN_ENABLED"); v == "true" {
		config.PreviewOrigin.Enabled = true
	}
	if v := os.Getenv("LLMSAFESPACES_PREVIEW_ORIGIN_BASEDOMAIN"); v != "" {
		config.PreviewOrigin.BaseDomain = v
	}
	if v := os.Getenv("LLMSAFESPACES_PREVIEW_ORIGIN_TOKENSECRET"); v != "" {
		config.PreviewOrigin.TokenSecret = v
	}
	if v := os.Getenv("LLMSAFESPACES_PREVIEW_ORIGIN_FRAMEANCESTORS"); v != "" {
		config.PreviewOrigin.FrameAncestors = strings.Split(v, ",")
	}
	if !config.PreviewOrigin.Enabled {
		return nil
	}
	if config.PreviewOrigin.BaseDomain == "" || config.PreviewOrigin.TokenSecret == "" {
		return fmt.Errorf("config: previewOrigin.enabled=true requires previewOrigin.baseDomain and previewOrigin.tokenSecret (env LLMSAFESPACES_PREVIEW_ORIGIN_BASEDOMAIN / _TOKENSECRET)")
	}
	return nil
}

func applyTurnstileEnv(config *Config) error {
	if v := os.Getenv("LLMSAFESPACES_TURNSTILE_ENABLED"); v == "true" {
		config.Turnstile.Enabled = true
	}
	if v := os.Getenv("LLMSAFESPACES_TURNSTILE_SECRETKEY"); v != "" {
		config.Turnstile.SecretKey = v
	}
	if v := os.Getenv("LLMSAFESPACES_TURNSTILE_VERIFYURL"); v != "" {
		config.Turnstile.VerifyURL = v
	}
	// Sensible default for the verify URL so operators don't have to
	// set it in the common case. Cloudflare's Turnstile production
	// endpoint has been stable since GA (2023-09).
	if config.Turnstile.Enabled && config.Turnstile.VerifyURL == "" {
		config.Turnstile.VerifyURL = "https://challenges.cloudflare.com/turnstile/v0/siteverify"
	}
	// Fail-closed guard: refuse to start with Enabled=true and an empty
	// secret. Ships an obvious log line at boot rather than a subtle
	// "every /register succeeds without CAPTCHA" bypass.
	if config.Turnstile.Enabled && config.Turnstile.SecretKey == "" {
		return fmt.Errorf("config: turnstile.enabled=true but turnstile.secretKey is empty; set LLMSAFESPACES_TURNSTILE_SECRETKEY or disable")
	}
	return nil
}

// bindKMSEnvVars registers explicit Viper env-var bindings for the KMS
// nested config keys (Epic 57 US-57.1). Viper's AutomaticEnv only
// replaces dots→underscores in env names, not the reverse, so map keys
// like keyArns.providerCredentials need explicit binding.
func bindKMSEnvVars(v *viper.Viper) {
	_ = v.BindEnv("security.kms.aws.region", "LLMSAFESPACES_SECURITY_KMS_AWS_REGION")
	_ = v.BindEnv("security.kms.aws.credentialsFile", "LLMSAFESPACES_SECURITY_KMS_AWS_CREDENTIALSFILE")
	_ = v.BindEnv("security.kms.aws.keyArns.providerCredentials", "LLMSAFESPACES_SECURITY_KMS_AWS_KEYARNS_PROVIDERCREDENTIALS")
	_ = v.BindEnv("security.kms.aws.keyArns.orgCredentials", "LLMSAFESPACES_SECURITY_KMS_AWS_KEYARNS_ORGCREDENTIALS")
	_ = v.BindEnv("security.kms.aws.keyArns.masterKek", "LLMSAFESPACES_SECURITY_KMS_AWS_KEYARNS_MASTERKEK")
	_ = v.BindEnv("security.kms.gcp.credentialsFile", "LLMSAFESPACES_SECURITY_KMS_GCP_CREDENTIALSFILE")
	_ = v.BindEnv("security.kms.gcp.keyNames.providerCredentials", "LLMSAFESPACES_SECURITY_KMS_GCP_KEYNAMES_PROVIDERCREDENTIALS")
	_ = v.BindEnv("security.kms.gcp.keyNames.orgCredentials", "LLMSAFESPACES_SECURITY_KMS_GCP_KEYNAMES_ORGCREDENTIALS")
	_ = v.BindEnv("security.kms.gcp.keyNames.masterKek", "LLMSAFESPACES_SECURITY_KMS_GCP_KEYNAMES_MASTERKEK")
}

// isTruthy parses common boolean string representations for env-var
// toggles: "1", "true", "yes", "on" (case-insensitive). Empty string and
// anything else is false. Mirrors the value-interpretation rules used by
// strconv.ParseBool but accepts a wider set (Viper's AutomaticEnv does
// not auto-coerce env strings to bool).
func isTruthy(v string) bool {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "1", "true", "yes", "on":
		return true
	default:
		return false
	}
}

// applyBoardEnvOverrides applies the board platform-deploy knobs (design
// 0067, ruling R6) from env — the helm values.yaml → env → config chain,
// same class as the relay/rate-limit knobs.
func applyBoardEnvOverrides(config *Config) {
	if v := os.Getenv("LLMSAFESPACES_BOARD_ENABLED"); v != "" {
		config.Board.Enabled = isTruthy(v)
	}
	if n, ok := envInt("LLMSAFESPACES_BOARD_ATTEMPTSCAP"); ok {
		config.Board.AttemptsCap = n
	}
	if n, ok := envInt("LLMSAFESPACES_BOARD_REVIEWROUNDCAP"); ok {
		config.Board.ReviewRoundCap = n
	}
	if n, ok := envInt("LLMSAFESPACES_BOARD_LEASESECONDS"); ok {
		config.Board.LeaseSeconds = n
	}
	if n, ok := envInt("LLMSAFESPACES_BOARD_HEARTBEATLAPSESECONDS"); ok {
		config.Board.HeartbeatLapseSeconds = n
	}
	if n, ok := envInt("LLMSAFESPACES_BOARD_NOADVANCEHEARTBEATCAP"); ok {
		config.Board.NoAdvanceHeartbeatCap = n
	}
	if n, ok := envInt("LLMSAFESPACES_BOARD_NUDGEMEASUREWINDOW"); ok {
		config.Board.NudgeMeasureWindowSeconds = n
	}
	if n, ok := envInt("LLMSAFESPACES_BOARD_QUIETWAKESECONDS"); ok {
		config.Board.QuietWakeSeconds = n
	}
	if n, ok := envInt("LLMSAFESPACES_BOARD_DEADCLAIMGRACESECONDS"); ok {
		config.Board.DeadClaimGraceSeconds = n
	}
	if n, ok := envInt("LLMSAFESPACES_BOARD_DUEMARKOBSERVATIONLAGMS"); ok {
		config.Board.DueMarkObservationLagMs = n
	}
	if n, ok := envInt("LLMSAFESPACES_BOARD_RESUMERECONCILEGRACESECONDS"); ok {
		config.Board.ResumeReconcileGraceSeconds = n
	}
	if v, ok := envBool("LLMSAFESPACES_BOARD_PRESENCEV2"); ok {
		config.Board.PresenceV2 = v
	}
	if v, ok := envBool("LLMSAFESPACES_BOARD_LADDERV3"); ok {
		config.Board.LadderV3 = v
	}
	if n, ok := envInt("LLMSAFESPACES_BOARD_THROTTLEBACKOFFSECONDS"); ok {
		config.Board.ThrottleBackoffSeconds = n
	}
	if n, ok := envInt("LLMSAFESPACES_BOARD_FAILUREBACKOFFSECONDS"); ok {
		config.Board.FailureBackoffSeconds = n
	}
	if n, ok := envInt("LLMSAFESPACES_BOARD_DRRQUANTUM"); ok {
		config.Board.DRRQuantum = n
	}
	if n, ok := envInt("LLMSAFESPACES_BOARD_SWEEPSECONDS"); ok {
		config.Board.SweepSeconds = n
	}
	if n, ok := envInt("LLMSAFESPACES_BOARD_USERCLAIMCAP"); ok {
		config.Board.UserClaimCap = n
	}
	if n, ok := envInt("LLMSAFESPACES_BOARD_WORKERCAP"); ok {
		config.Board.WorkerCap = n
	}
	if n, ok := envInt("LLMSAFESPACES_API_QUOTAMAXTOPLEVELSESSIONS"); ok {
		config.Board.QuotaMaxTopLevelSessions = n
	}
	if n, ok := envInt("LLMSAFESPACES_API_QUOTAMAXWORKERSESSIONS"); ok {
		config.Board.QuotaMaxWorkerSessions = n
	}
	if n, ok := envInt("LLMSAFESPACES_BOARD_GLOBALCLAIMCAP"); ok {
		config.Board.GlobalClaimCap = n
	}
	if n, ok := envInt("LLMSAFESPACES_BOARD_MAXEDGESPERNODE"); ok {
		config.Board.MaxEdgesPerNode = n
	}
	if n, ok := envInt("LLMSAFESPACES_BOARD_MAXNODESPEREPIC"); ok {
		config.Board.MaxNodesPerEpic = n
	}
	if n, ok := envInt("LLMSAFESPACES_BOARD_WORKERSESSIONCAP"); ok {
		config.Board.WorkerSessionCap = n
	}
	if n, ok := envInt("LLMSAFESPACES_BOARD_WORKERSESSIONGRACESECONDS"); ok {
		config.Board.WorkerSessionGraceSecs = n
	}
	if n, ok := envInt("LLMSAFESPACES_BOARD_ROUTINESESSIONCAP"); ok {
		config.Board.RoutineSessionCap = n
	}
	if n, ok := envInt("LLMSAFESPACES_BOARD_ROUTINESESSIONGRACESECONDS"); ok {
		config.Board.RoutineSessionGraceSecs = n
	}
	// Design 0072 S4: the API-side nudge-ladder event publisher. String
	// knobs (an addr is a URL-or-host:port spelling, not an int); the
	// empty default keeps the v1 point-to-point leg verbatim.
	if v := strings.TrimSpace(os.Getenv("LLMSAFESPACES_BOARD_LEASEEVENTBUS_ADDR")); v != "" {
		config.Board.LeaseEventbus.Addr = v
	}
	if v := strings.TrimSpace(os.Getenv("LLMSAFESPACES_BOARD_LEASEEVENTBUS_PASSWORD")); v != "" {
		config.Board.LeaseEventbus.Password = v
	}
	// Design 0072 S6: the board bus legs (stage-move/stamp publishers
	// + the SSE consumer join). Falls back to the S4 knob's values —
	// one Redis, one posture.
	if v := strings.TrimSpace(os.Getenv("LLMSAFESPACES_BOARD_EVENTBUS_ADDR")); v != "" {
		config.Board.Eventbus.Addr = v
	}
	if v := strings.TrimSpace(os.Getenv("LLMSAFESPACES_BOARD_EVENTBUS_PASSWORD")); v != "" {
		config.Board.Eventbus.Password = v
	}
	// Per-field fallback, BOTH directions: either knob's values fill
	// the other's gaps — one Redis, one arming posture, whichever knob
	// the operator arms (the S4 spelling keeps working unchanged; the
	// canonical spelling wins field-by-field; arming the canonical knob
	// alone must arm the lease publisher too, not leave it silently on
	// v1 with lease events unpublished — PR #2007 r3 review).
	if strings.TrimSpace(config.Board.Eventbus.Addr) == "" {
		config.Board.Eventbus.Addr = config.Board.LeaseEventbus.Addr
	}
	if strings.TrimSpace(config.Board.Eventbus.Password) == "" {
		config.Board.Eventbus.Password = config.Board.LeaseEventbus.Password
	}
	if strings.TrimSpace(config.Board.LeaseEventbus.Addr) == "" {
		config.Board.LeaseEventbus.Addr = config.Board.Eventbus.Addr
	}
	if strings.TrimSpace(config.Board.LeaseEventbus.Password) == "" {
		config.Board.LeaseEventbus.Password = config.Board.Eventbus.Password
	}
}

// envBool parses a boolean env var (ok=false when unset/invalid).
func envBool(key string) (bool, bool) {
	v := strings.TrimSpace(os.Getenv(key))
	if v == "" {
		return false, false
	}
	b, err := strconv.ParseBool(v)
	if err != nil {
		return false, false
	}
	return b, true
}

// envInt parses a positive integer env var (ok=false when unset/invalid).
func envInt(key string) (int, bool) {
	v := strings.TrimSpace(os.Getenv(key))
	if v == "" {
		return 0, false
	}
	n, err := strconv.Atoi(v)
	if err != nil || n <= 0 {
		return 0, false
	}
	return n, true
}
