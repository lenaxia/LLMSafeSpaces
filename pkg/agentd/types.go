// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package agentd

import "time"

// Well-known paths shared between entrypoint scripts and agentd.
// Shell scripts reference these by convention — keep in sync.
//
// US-35.7: credential output paths point to /sandbox-runtime (tmpfs, RAM-backed)
// so no plaintext persists on the PVC at rest. $HOME-relative paths (SSH, git,
// secrets) are symlinks created by the init container pointing into /sandbox-runtime/rt/*.
//
// AdminPromptPath also lives on /sandbox-runtime — both because the merged
// platform/org/role/user system prompt is sensitive control-surface content
// (canary tokens, safety guardrails) that should die with the pod, and because
// the credential-setup init container that writes it has ReadOnlyRootFilesystem
// without a writable emptyDir at /tmp. Previously (#483) the constant pointed
// at /tmp/admin-prompt.md and the bootstrap subcommand silently failed every
// write — the admin prompt never reached opencode on any workspace, breaking
// the three-tier prompt chain end-to-end.
const (
	SecretsEnvPath  = "/sandbox-runtime/secrets-env"
	AgentConfigPath = "/sandbox-runtime/agent-config.json"
	AdminPromptPath = "/sandbox-runtime/admin-prompt.md"
	PasswordPath    = "/sandbox-cfg/password"
	SecretsBasePath = "/sandbox-runtime/rt/secrets"
	WorkspacePath   = "/workspace"
	// ExchangePath is the board payload exchange dir (design 0070
	// §2.4a): the ONE PVC subtree mounted RW in BOTH uid spaces — the
	// runtime container (uid 1000, where the agent's write tool
	// creates payload files) and the agentd sidecar (uid 2000, where
	// the design-0070 auto-cleanup hook unlinks consumed ones). In
	// sidecar mode /workspace is ReadOnly to the sidecar (design 0055
	// M2 integrity control) and /platform is uid-2000-exclusive, so no
	// other path is both runtime-writable and sidecar-deletable — the
	// 0070 "the file auto-deletes on success" contract was
	// unsatisfiable before this dir existed (every payload call in
	// sidecar mode returned cleanup_warning: read-only file system).
	// Holds ONLY short-lived board payload files (bodyFile/patchFile/
	// planFile/configFile); relative board file params anchor here.
	ExchangePath = "/exchange"
	// StagedFilesMaxBytes is the W8 file-class delivery budget: the
	// staged manifest + bytes MUST fit under it because it is also the
	// /v1/spawn-files response cap the supervisor enforces. Binding-time
	// per-secret validation (pkg/secrets) is the user-facing gate; the
	// materializer's per-entry and whole-batch checks are the
	// defense-in-depth ceiling (size_exceeded).
	StagedFilesMaxBytes = 8 << 20
	// AllowedDirsPath is where the bootstrap subcommand writes the instance's
	// allowedExternalDirectories setting (a JSON array of glob patterns). The
	// AgentConfigWriter reads it once at init and merges each pattern into
	// agent-config.json's TOP-LEVEL permission.external_directory (the
	// LIVE key on pinned opencode — mode.permissions is inert) as an
	// "allow" rule, so agents stop prompting for /tmp/* on every
	// session. Lives on
	// /sandbox-runtime tmpfs: survives container restart, wiped on pod
	// death, no plaintext-on-PVC concern (it's a list of public path
	// globs, not secrets).
	AllowedDirsPath = "/sandbox-runtime/allowed-dirs.json"
	// AgentRolesPath is where the bootstrap subcommand writes the
	// workspace's addressable agent-role vocabulary (a JSON array of
	// role entries — id + slug/name + the role config's behavior
	// fields). The AgentConfigWriter reads it once at init and
	// materializes each role as a NAMED opencode agent
	// (agent.<roleID> — prompt/model/mode/tools) so a board
	// stage-persona dispatch (spec["agent"] = <roleId>, the A8
	// agentID seam) resolves to the role's own system prompt instead
	// of silently falling back to the build agent (NODE-EXECUTE-
	// CONTRACT §A8: opencode never errors on an unknown agentID).
	// Same tmpfs lifecycle as admin-prompt.md: written at every pod
	// bootstrap, wiped on pod death, never on the PVC.
	AgentRolesPath = "/sandbox-runtime/agent-roles.json"
	// ModelResolutionWarningPath is where the materialize subcommand records
	// that the workspace's persisted default model could not be resolved to
	// any provider in agent-config.json (e.g. a relay-only model selected
	// while the relay injector failed at boot — incident 2026-08-16). The
	// model key is deliberately omitted from agent-config.json in that case
	// (a bare ID poisons opencode's model resolution: every prompt in every
	// session fails with ProviderModelNotFoundError until the pod rebuilds).
	// agentd's healthz/statusz read this marker so the controller can relay
	// the condition into the AgentHealthy condition message the user sees.
	// Same tmpfs lifecycle as agent-config.json; removed by the next
	// successful resolution.
	ModelResolutionWarningPath = "/sandbox-runtime/model-resolution-warning.json"
	// SidecarRestartMarkerPath is where the restart-reason marker lives
	// in sidecar mode (design 0051 US-2): the shared /sandbox-runtime
	// tmpfs. Writers straddle uids (sidecar 2000, supervisor 1000) with
	// the pod's shared group 1000 in common, so markers there are 0640.
	// The controller stamps it into LLMSAFESPACES_RESTART_MARKER_PATH on
	// BOTH containers; env unset keeps the single-container default.
	SidecarRestartMarkerPath = "/sandbox-runtime/last-restart-reason.json"
	// UploadsPath is the Epic 68 file-ingest root on the workspace PVC:
	// every PUT /v1/files upload lands here as <uuid>-<sanitized-name>
	// (atomic tmp+rename, design epic-68 D2/D3). Override via
	// LLMSAFESPACES_UPLOADS_PATH (tests, dev relocatability).
	UploadsPath = "/workspace/uploads"
)

// Upload limits forwarded API → agentd (S8, settings audit F22 / 05 §4
// X11). The cap and stream timeout are the instance settings
// uploads.maxBytes / uploads.timeoutMs; the API reads them per request
// and sets these headers on the PUT /v1/files hop so agentd enforces the
// SAME numbers (one source of truth — the old UPLOAD_MAX_BYTES /
// UPLOAD_TIMEOUT_MS env pair could diverge between hops). agentd ignores
// a missing, malformed, or out-of-range value and keeps its code
// defaults (25 MiB / 5 min).
const (
	UploadMaxBytesHeader  = "X-LLS-Upload-Max-Bytes"
	UploadTimeoutMsHeader = "X-LLS-Upload-Timeout-Ms"
	// UploadMaxBytesCeiling / UploadTimeoutMsCeiling bound what agentd
	// accepts from the headers; they equal the settings schema maxima
	// (pkg/settings/schema.go uploads.*), so any value the admin can
	// save is honored and nothing larger is.
	UploadMaxBytesCeiling  = int64(1 << 30)
	UploadTimeoutMsCeiling = int64(3600000)
	// UploadTimeoutMsFloor is the smallest accepted timeout (1 s), the
	// settings schema minimum.
	UploadTimeoutMsFloor = int64(1000)
)

// Ports and network constants shared between agentd and the controller.
const (
	// AgentPort is the HARNESS port: opencode serve listens here on
	// opencode workspaces; on pi workspaces the supervise-pi bridge
	// (pi_bridge.go) holds it — the API-side transports address the
	// pod's harness identically either way (S5 harness-selection
	// plumbing).
	AgentPort        = 4096
	AgentHarnessAddr = "0.0.0.0:4096"
	AgentdPort       = 4097 // agentd user-facing HTTP API (resync-secrets, future proxy)
	AgentdAddr       = "0.0.0.0:4097"
	AgentdAdminPort  = 4098 // agentd admin HTTP API (healthz, readyz, statusz) — US-22.8
	AgentdAdminAddr  = "0.0.0.0:4098"
	AuthUsername     = "opencode" // Basic Auth username for opencode
	// ErrorCodeAgentNotFound is the A8 pre-validation rejection
	// (NODE-EXECUTE-CONTRACT §A8): an agent-node dispatch named an
	// agent absent from opencode's live registry — the failure that
	// opencode itself would have swallowed (silent build-agent
	// fallback). Rides the 200 workflow-execute error envelope so the
	// engine-side callers (the board spawner) can branch on it: a
	// persona'd spawn degrades to a persona-less re-dispatch instead
	// of spawning a silently role-less worker.
	ErrorCodeAgentNotFound = "agent_not_found"
	// ErrorCodeModelUnresolved is the model pre-flight rejection
	// (tsk-cloven-loggia-thirsts, the 2026-12-13 incident): the pod's
	// model leg does not route — a configured model selection failed
	// to resolve against the harness catalog the config writer
	// rendered (or failed to land at the last materialize, per the
	// model-resolution marker) — so the spawned session would fall
	// back to the harness default and run model-blind on it. Rides the
	// 200 workflow-execute error envelope so the board spawner can
	// branch on it: the spawn is REFUSED with a typed story wait_reason
	// (never a born-doomed session). No degrade arm — a model problem
	// is not persona-shaped. Checked BEFORE the session create (a
	// config-time refusal, ~an in-memory probe + one small file read).
	ErrorCodeModelUnresolved = "model_unresolved"
	// ErrorCodeModelNotInImageCatalog is the model pre-flight's
	// image-catalog rejection (the design-review refinement of
	// tsk-cloven-loggia-thirsts): the model source RESOLVES against the
	// rendered provider config, but the HARNESS IMAGE's live catalog
	// (the seam's AvailableModels — the image's embedded catalog plus
	// the rendered providers it actually loaded, connected-credential
	// filtered) does not serve the resolved id. The last successful
	// render is STALE relative to the image — a harness image bump that
	// dropped the model, a credential that no longer resolves, a
	// config the harness failed to load — and validating against the
	// render alone would false-green the spawn onto a model-blind
	// session. Same refusal family as ErrorCodeModelUnresolved (see
	// IsModelRefusalCode): the board dresses the story wait_reason with
	// the code + the disagreement named (which side serves what).
	ErrorCodeModelNotInImageCatalog = "model_not_in_image_catalog"
	// ErrorCodeModelApplyFailed is the agent-node model-apply refusal
	// (design 0077 §5.1 step 4): the harness refused the dispatch's
	// resolved model ref through the seam's SessionSetModel (pi's
	// provider-required typed verdict, a transport failure, a 4xx/5xx
	// model POST) BEFORE the charter delivery. Rides the same 200
	// error-envelope family; the board spawner treats it like spawn
	// failure (warn + lease-lapse heal) and NEVER retries model-less —
	// unlike the A8 persona degrade, a model fallback is a silent
	// contract break (the story's model is the contract).
	ErrorCodeModelApplyFailed = "model_apply_failed"
)

// IsModelRefusalCode reports whether code is the model pre-flight's
// typed refusal family (tsk-cloven-loggia-thirsts + its design-review
// refinement): the configured model does not resolve against the
// rendered config (ErrorCodeModelUnresolved) or the harness image's
// live catalog does not serve the resolved id
// (ErrorCodeModelNotInImageCatalog). The board spawner maps the family
// to the typed SpawnRefusedError — the story wait_reason carries the
// code + the pod's disagreement detail verbatim. NOT in the family:
// model_catalog_failed (an unvalidatable catalog probe — the
// agent_list_failed posture: a plain spawn failure the lease heals,
// never a config-defect dress).
func IsModelRefusalCode(code string) bool {
	return code == ErrorCodeModelUnresolved || code == ErrorCodeModelNotInImageCatalog
}

// OverlayMountPath is the agentd image-volume mount inside workspace
// pods (controller internal mirror: agentdMountPath). Shared here so
// the #1573 baked-path self-denial — the binary refuses to run from
// outside this mount when the overlay marker is set — judges the same
// prefix the controller mounts.
const OverlayMountPath = "/agentd"

// DeliveryCapability is this build's secret-delivery generation (US-70.5
// fleet-version evidence): "v2" marks the conditional-pull stack — the v2
// bootstrap envelope contract, revision anchoring, the resync endpoint,
// and spawn-rev terminal verification. Pre-US-70.2 runtimes omit the
// healthz delivery field entirely, so a fleet scrape can count pods still
// on the legacy stack (the W15 mixed-fleet gauge). It is a capability
// statement only — convergence is still judged from the revision signals
// (spawned_rev), never from this field.
const DeliveryCapability = "v2"

// HealthzResponse is the response for GET /v1/healthz.
type HealthzResponse struct {
	Healthy       bool   `json:"healthy"`
	Version       string `json:"version"`
	UptimeSeconds int    `json:"uptime_seconds"`
	// Delivery is the build's delivery capability marker
	// (DeliveryCapability; absent on pre-US-70.2 runtimes).
	Delivery string `json:"delivery,omitempty"`
	// CommitSHA is the git commit this agentd binary was built from
	// (pkg/version, -ldflags injected; buildinfo vcs fallback). Surfaced
	// so a deployed agentd can be traced to source without binary
	// forensics — a devel hash build reporting a clean release Version
	// (incident 2026-08-15) must be distinguishable from the real tag.
	// "unknown" means neither ldflags nor vcs buildinfo could supply it.
	CommitSHA string `json:"commit_sha,omitempty"`
	// BuildTime is the UTC build timestamp (pkg/version). Same purpose
	// as CommitSHA; "unknown" when not stamped via ldflags (unstamped
	// builds never emit an empty string, so the omitempty tags on both
	// fields are inert by design — kept for forward-compatibility if the
	// defaults ever change).
	BuildTime string `json:"build_time,omitempty"`
	// Warnings are boot-time degradation notices (e.g. the persisted
	// default model could not be resolved — ModelResolutionWarningPath).
	// Observability only: never affects Healthy, never gates liveness.
	// The controller relays them into the AgentHealthy condition message
	// so users see why their selected model is not in use.
	Warnings []string `json:"warnings,omitempty"`
	// SpawnEnv (US-70.1, design 0057) is the supervisor's
	// terminal-verified spawn-env state: the revision of the secrets
	// delta the agent process actually spawned with, plus a
	// machine-readable degrade reason when delivery is incomplete.
	// Nil when the reporter has no supervisor evidence yet
	// (single-container mode, or before the first status poll) — no
	// evidence is not a degrade. Observability only, like Warnings.
	SpawnEnv *SpawnEnvHealth `json:"spawnEnv,omitempty"`
	// PendingApply (#1342, L11) is the deferred-credential-apply state:
	// a restart-worthy credential change staged on the pod but its
	// applying restart is riding a maintenance window behind busy
	// sessions. Nil when nothing is pending (the credential applied, or
	// no restart-worthy change arrived). The controller mirrors it into
	// the Workspace CRD's CredentialsApplyPending condition.
	PendingApply *PendingApplyHealth `json:"pendingApply,omitempty"`
	// Relay (US-72.4, design 0058 §4.5) is the relay-only liveness
	// slice: cached monitor state over the batch's relay-fronted
	// providers. Nil when the monitor is not wired (tests); a non-nil
	// RelayHealth with Present=false is a flag-off pod. Observability
	// only — a relay degrade never flips Healthy (it must not cascade to
	// a liveness-probe kill; the §4.8 remedy is bounded re-arm).
	Relay *RelayHealth `json:"relay,omitempty"`
	// LegacyScrub (US-72.6, design 0058 §8) is the one-time legacy-key
	// migration scrub's outcome. Since the run-36135708380 fix the scrub
	// fires UNCONDITIONALLY at boot (the #1537 first-relay-Present hook
	// alone was starved by design 0061 M2's migration-mode fail-open
	// fallback, which can deliver a raw batch — no relay-fronted entries
	// — on any unconverged boot, exactly when the residue migration must
	// run), so the report is non-nil on EVERY posture once boot completes
	// (flag-off and raw-batch pods included; AlreadyClean on clean roots).
	// Nil only before the boot call lands (early boot) or in topologies
	// that never construct the tracker. Observability only.
	LegacyScrub *LegacyScrubHealth `json:"legacyScrub,omitempty"`
	// Supervisor (#1760) is the supervisor/watchdog restart slice:
	// lifetime restart count, the last restart's attribution
	// (reason/verdict/lastError/at), the current health-failure run, and
	// the suppression count. Nil when this agentd build does not record
	// restarts (pre-#1760 mixed fleet) — no evidence is not a restart.
	// Observability only: never affects Healthy.
	Supervisor *SupervisorStatus `json:"supervisor,omitempty"`
	// PiChildren is the pi pod's live-child count vs its declared
	// budget (pi_reap.go; nil on opencode pods and before the first
	// harness-status poll — no evidence is not a fleet). Cached state
	// only (the store's last poll — US-22.1's no-I/O contract holds).
	// Observability only: never affects Healthy.
	PiChildren *PiChildFleet `json:"piChildren,omitempty"`
	// ConfigConflicts (2026-12-13 incident) is the agent-config
	// per-file conflict set off the runtime AgentConfigWriter (the
	// typed ConfigConflictReporter surface): a foreign-owned or
	// hostile file at one of the harness's config paths — recorded
	// with the original path, the reason class, and the quarantine
	// destination when the uid-1000 escalation moved the foreign
	// file. Nil when the writer reports no conflicts (no farm armed,
	// or every entry landed). Every conflict ALSO renders a Warnings
	// line; the controller mirrors the set into the Workspace's
	// SecretsDelivery surface. Observability only: never affects
	// Healthy (the remedy is the escalation + the level-triggered
	// retry, never a liveness kill).
	ConfigConflicts []AgentConfigConflict `json:"configConflicts,omitempty"`
}

// LegacyScrubHealth is the US-72.6 scrub slice of HealthzResponse: the
// one-time removal counts and any error. The controller mirrors it into
// the LegacyKeysScrubbed condition and emits the event on first
// observation (idempotent thereafter — the report is static).
type LegacyScrubHealth struct {
	RanAt             int64  `json:"ranAt"`
	AuthKeysRemoved   int    `json:"authKeysRemoved"`
	ConfigKeysRemoved int    `json:"configKeysRemoved"`
	Error             string `json:"error,omitempty"`
}

// PendingApplyHealth is the deferred-apply slice of HealthzResponse.
// Reason is the closed reason set's first value ("credential_change");
// WaitingSeconds/BusySessions tell the operator how long and why.
type PendingApplyHealth struct {
	Reason         string `json:"reason,omitempty"`
	WaitingSeconds int    `json:"waitingSeconds"`
	BusySessions   int    `json:"busySessions"`
}

// SpawnEnvHealth is the spawn-env delivery slice of HealthzResponse.
// Degraded=true carries a non-empty Reason from the closed reason set
// (spawn_env_unavailable, spawn_env_unauthorized, spawn_env_no_credential,
// spawn_env_bad_response); the controller mirrors it into the Workspace
// CRD's secretsDelivery status.
type SpawnEnvHealth struct {
	SpawnedRev string `json:"spawnedRev,omitempty"`
	Degraded   bool   `json:"degraded"`
	Reason     string `json:"reason,omitempty"`
	// FilesRev / FilesDegraded / FilesReason (R2b, #1165): the file-class
	// delivery slice — the terminal revision over the files the uid-1000
	// supervisor actually wrote, and its machine-readable degrade reason
	// ("" healthy).
	FilesRev      string `json:"filesRev,omitempty"`
	FilesDegraded bool   `json:"filesDegraded,omitempty"`
	FilesReason   string `json:"filesReason,omitempty"`
}

// SupervisorStatus is the #1760 supervisor/watchdog slice of healthz
// and statusz: what the supervisor observed about agent restarts —
// lifetime counts plus the last restart's attribution. AgentRestarts is
// a LIFETIME count since agentd boot (watchdog-initiated restarts plus
// supervisor-attributed process-crash restarts — reason crash/oom — in
// both container topologies); it is NOT a crash-loop/backoff counter
// and never resets on recovery. Observability only: never flips Healthy,
// never gates liveness.
type SupervisorStatus struct {
	// AgentRestarts: total supervisor/watchdog-initiated agent restarts
	// recorded since agentd boot.
	AgentRestarts int `json:"agentRestarts"`
	// LastAgentRestart: attribution of the most recent recorded restart.
	// Nil when no restart has been recorded this boot.
	LastAgentRestart *AgentRestartEvent `json:"lastAgentRestart,omitempty"`
	// ConsecutiveFailures: the current run of consecutive failed agent
	// health checks (the watchdog's evidence input).
	ConsecutiveFailures int `json:"consecutiveFailures"`
	// LastHealthError: the most recent health-check error, empty when
	// the agent currently answers healthy.
	LastHealthError string `json:"lastHealthError,omitempty"`
	// SuppressedRestarts: total would-fire watchdog restarts suppressed
	// by corroborating evidence since agentd boot (the agent was alive
	// — starved, blocked, respawning, or evidence was unavailable — so
	// the watchdog held its kill).
	SuppressedRestarts int `json:"suppressedRestarts"`
	// LastSuppressedVerdict: the verdict of the most recent suppression
	// (starved | flat | respawn | unknown); empty when none occurred.
	LastSuppressedVerdict string `json:"lastSuppressedVerdict,omitempty"`
}

// AgentRestartEvent is one recorded agent restart. Reason is the closed
// reason set also used by the restart-reason marker
// (health_watchdog | health_watchdog_unknown_episode | crash | oom).
// Verdict is the supervisor watchdog's classification of the agent
// process at the restart decision (hung | starved | flat | respawn |
// unknown) — empty when the restart was not watchdog-initiated or was
// uncorroborated.
type AgentRestartEvent struct {
	Reason    string    `json:"reason"`
	Verdict   string    `json:"verdict,omitempty"`
	LastError string    `json:"lastError,omitempty"`
	At        time.Time `json:"at"`
}

// RelayHealth is the relay-only liveness slice of healthz/readyz/statusz
// (US-72.4, design 0058 §4.5/§4.6): cached monitor state only — the
// handlers perform no I/O. The controller mirrors DegradedReason into
// the Workspace CRD's SecretsDelivery surface the US-72.3 staging
// classification reads; AppliedRevision feeds the lineage conjunct.
type RelayHealth struct {
	// Present reports whether relay-fronted providers were observed in
	// the applied batch (the entry metadata the US-72.4 builder emits).
	// False on flag-off pods: nothing to watch, never a degrade.
	Present bool `json:"present"`
	// Reachable reports the last credential-level probe outcome (GET
	// {baseURL}/models with the scoped token — served from the router's
	// staged catalog, zero upstream).
	Reachable bool `json:"reachable"`
	// DegradedReason is the active degrade code ("" healthy):
	// relay_unreachable | token_expired — plus the router's
	// machine-readable reject reasons when a probe was rejected
	// (credential_stale, scope_violation, sanitization_refused,
	// quota_exceeded) — the CredentialRejected/CredentialStale feeds.
	DegradedReason string `json:"degradedReason,omitempty"`
	// RouterURL is the router origin the monitor probes (no path, no
	// token material).
	RouterURL string `json:"routerUrl,omitempty"`
	// TokenExpiresAt is the earliest RFC3339 expiry across the batch's
	// relay tokens ("" when unknown).
	TokenExpiresAt string `json:"tokenExpiresAt,omitempty"`
	// AppliedRevision is the staged relay revision of the applied batch
	// (the entry metadata's relayRevision) — the controller compares it
	// against the workspace's staged-revision annotation (the lineage
	// conjunct of the §4.2 terminator).
	AppliedRevision string `json:"appliedRevision,omitempty"`
	// LastProbeAt is the last probe's unix seconds (0 before the first).
	LastProbeAt int64 `json:"lastProbeAt,omitempty"`
}

// ReadyzResponse is the response for GET /v1/readyz.
type ReadyzResponse struct {
	Ready               bool     `json:"ready"`
	ProvidersConnected  []string `json:"providers_connected"`
	ProvidersConfigured int      `json:"providers_configured"`
	AgentVersion        string   `json:"agent_version"`
	AgentType           string   `json:"agent_type"`
	// RelayInjected is true when the writer holds relay state — i.e. the
	// relay config block has been applied (via pre-boot injection, a
	// successful injector run, or a successful #910 re-arm cycle
	// mid-pod-life; evaluated live per request, not latched at boot).
	// The opencode restart that LOADS the config may still be pending:
	// session-aware deferral holds it until sessions idle, and the
	// re-arm path skips its own kill entirely when another deferred
	// restart is outstanding. False before any apply, when skipped
	// (personal opencode key), or while every attempt keeps failing.
	// Known corner (pre-existing, documented): a terminal auth.json
	// write failure after a successful config apply leaves this true
	// with the opencode-relay auth entry missing. Included here (readyz)
	// rather than statusz: readyz is cache-based and lightweight (no
	// synchronous opencode calls), and the API server needs this flag
	// on every ListModels cache miss — using statusz (which has no
	// latency upper bound) would be unsafe.
	RelayInjected bool `json:"relay_injected"`
	// Relay (US-72.4): the relay-only liveness degrade codes
	// (relay_unreachable / token_expired / router reject reasons).
	// Observability only — NEVER gates Ready: a relay outage must not
	// drop the pod from Service endpoints (that would compound the
	// outage); the remedy is the bounded re-arm + conditions.
	Relay *RelayHealth `json:"relay,omitempty"`
}

// AgentzResponse is the /v1/agentz payload (#1632 fix #3): the
// agent-health-derived LIVENESS answer. OK is the probe decision (true =
// 200, false = 503); State names the branch ("no-evidence" |
// "unhealthy-episode" | "unhealthy-episode-sustained"); EpisodeSeconds
// is the current unhealthy-episode age when one is open;
// SustainSeconds echoes the configured bound for observability.
type AgentzResponse struct {
	OK                 bool   `json:"ok"`
	State              string `json:"state"`
	EpisodeSeconds     int    `json:"episodeSeconds,omitempty"`
	SustainSeconds     int    `json:"sustainSeconds,omitempty"`
	ConsecutiveHealthy int    `json:"consecutiveHealthy,omitempty"`
	LastError          string `json:"lastError,omitempty"`
}

// FileUploadResponse is the response for PUT /v1/files (Epic 68 US-68.1).
// Path is the absolute final location (/workspace/uploads/<uuid>-<name> in
// production); Name is the sanitized filename; Size the byte count on disk.
// Error responses never echo .tmp or internal paths (design U1.1.20).
type FileUploadResponse struct {
	Path string `json:"path"`
	Name string `json:"name"`
	Size int64  `json:"size"`
}

// SessionTokens describes token usage for a session.
type SessionTokens struct {
	Input      int64 `json:"input"`
	Output     int64 `json:"output"`
	Reasoning  int64 `json:"reasoning"`
	CacheRead  int64 `json:"cache_read"`
	CacheWrite int64 `json:"cache_write"`
}

// SessionInfo describes a single opencode session.
type SessionInfo struct {
	ID          string         `json:"id"`
	Title       string         `json:"title,omitempty"`
	Status      string         `json:"status"` // "idle" | "busy"
	Tokens      *SessionTokens `json:"tokens,omitempty"`
	Model       string         `json:"model,omitempty"` // model ID, e.g. "claude-sonnet-4-20250514"
	ContextUsed int64          `json:"contextUsed"`
}

// CPUUsage reports cumulative CPU consumption from cgroup v2 cpu.stat.
type CPUUsage struct {
	// UsageMicros is cumulative CPU microseconds consumed (cpu.stat usage_usec).
	// Monotonically increasing — callers compute delta between polls for rate.
	UsageMicros int64 `json:"usage_micros"`
	// LimitMicrosPerSec is the CPU quota in µs/s from cpu.max (quota/period×1e6).
	// 0 means no quota (unlimited).
	LimitMicrosPerSec int64 `json:"limit_micros_per_sec,omitempty"`
}

// DiskUsage reports workspace filesystem usage.
type DiskUsage struct {
	UsedBytes  int64 `json:"used_bytes"`
	TotalBytes int64 `json:"total_bytes"`
}

// MemoryUsage reports workspace memory usage.
type MemoryUsage struct {
	UsedBytes  int64 `json:"used_bytes"`
	TotalBytes int64 `json:"total_bytes"`
}

// ContextUsage reports LLM context window usage across active sessions.
type ContextUsage struct {
	UsedTokens  int64 `json:"used_tokens"`
	TotalTokens int64 `json:"total_tokens"`
}

// PiChildFleet is the pi pod's supervised-child fleet line (the
// idle-child attach leak fix, #2265's follow-up): the live `pi --mode
// rpc` child count vs the pod's declared fleet budget. The line rides
// statusz and healthz so an operator can see the fleet size the
// memory guard's admission decisions react to — the incident's
// debuggability gap (53 children vs ~6 active sessions was a manual
// `ps` discovery). Cap 0 = no budget declared (unset env); the count
// is the supervisor's live-process truth (SetLive), not the session-
// row count statusz also renders (which includes persisted-but-
// unattached rows).
type PiChildFleet struct {
	Live int `json:"live"`
	Cap  int `json:"cap"`
}

// AgentConfigConflict is the healthz mirror of one typed agent-config
// per-file conflict (agent.ConfigFileConflict — the 2026-12-13
// orchestrator-incident surface): a foreign-owned or hostile file at
// one of the harness's config paths, the reason class
// (cross_uid_unreplaceable | write_failed), and the quarantine
// destination when the uid-1000 escalation moved the foreign file
// (the record then names where the user's file lives; Path names the
// original). The controller mirrors the set into the Workspace
// CRD's secretsDelivery.configConflicts.
type AgentConfigConflict struct {
	File          string `json:"file"`
	Path          string `json:"path"`
	Reason        string `json:"reason"`
	QuarantinedTo string `json:"quarantinedTo,omitempty"`
	Detail        string `json:"detail,omitempty"`
}

// TurnStall is one in-flight session's #2761 watchdog row (statusz).
type TurnStall struct {
	// TurnStartedAt is the in-flight turn's start (RFC3339; "" unknown).
	TurnStartedAt string `json:"turn_started_at,omitempty"`
	// LastEventSeconds is the harness event silence for the session.
	LastEventSeconds int `json:"last_event_seconds"`
	// OldestBlockedSeconds is the age of the oldest delivery blocked
	// behind the turn (0 when none).
	OldestBlockedSeconds int `json:"oldest_blocked_seconds,omitempty"`
	// Suspect is the active wedge signal ("event_silence" |
	// "blocked_starvation"; "" when the turn is not a wedge suspect).
	Suspect string `json:"suspect,omitempty"`
}

// StatuszResponse is the response for GET /v1/statusz.
type StatuszResponse struct {
	Healthy             bool          `json:"healthy"`
	Ready               bool          `json:"ready"`
	Connected           []string      `json:"connected"`
	ProvidersConfigured int           `json:"providers_configured"`
	Sessions            []SessionInfo `json:"sessions"`
	SessionsActive      int           `json:"sessions_active"`
	SessionsError       int           `json:"sessions_error"`
	// SessionsOK is the session-list authority signal (#1821 piece 2 /
	// #1848 r0 finding 4): false when the pod's ListSessions fetch
	// failed and Sessions holds the swallowed empty result — an
	// indicator consumer must treat the busy set as unknown, not
	// empty. Pointer: nil on older pods (no signal — readers treat
	// absent as ok, never worse than the pre-signal behavior).
	SessionsOK    *bool        `json:"sessions_ok,omitempty"`
	LastError     string       `json:"last_error"`
	AgentType     string       `json:"agent_type"`
	AgentVersion  string       `json:"agent_version"`
	UptimeSeconds int          `json:"uptime_seconds"`
	Disk          *DiskUsage   `json:"disk,omitempty"`
	Memory        *MemoryUsage `json:"memory,omitempty"`
	CPU           *CPUUsage    `json:"cpu,omitempty"`
	// RelayFreeModels: 0 unknown, 1 ok, 2 degraded (terminal fetch
	// failure this attempt — free-tier routing degraded until a re-arm
	// cycle applies, bounded by the 5m→30m backoff; #901 G8, #910).
	RelayFreeModels int32 `json:"relay_free_models"`
	// InFlightDeliveries: the ledger's unresolved delivery count pod-wide
	// (ledgered + admitted + stalled — the flip gate's drain signal,
	// design 0055 M4; 0 when the authority is not mounted).
	InFlightDeliveries int64 `json:"ledger_in_flight"`
	// OldestBusySeconds: age of the longest-busy session, 0 when idle
	// (D6/#998: unattended-escalation detection input — a session busy
	// this long with sustained watchdog flat-suppressions is likely
	// hung-and-alive; the API escalates to the owner, never executes).
	OldestBusySeconds int            `json:"oldest_busy_seconds"`
	BusyAges          map[string]int `json:"busy_ages,omitempty"`
	// LastProgressSeconds (#1685, owner ruling): seconds since the most
	// recent MESSAGE-LEVEL progress event — an LLM-completed message
	// (final message.updated upsert carrying info.time.completed) or a
	// user-sent message — on the longest-quiet BUSY session. The D6
	// escalation's evidence input: busy-age alone fired on healthy
	// 30-60+ min turns; an alert now additionally requires this silence
	// window (30 min default). Stream chunks, tool execution, and
	// heartbeats do NOT reset it. 0 when no busy session or no message
	// has been observed (agentd restart mid-turn, or a pre-#1685
	// agentd that never emits the field — the mixed-fleet blackout,
	// disclosed in the CHANGELOG) — the gate reads 0 as "evidence
	// unavailable" and does not alert (fails toward silence).
	LastProgressSeconds int `json:"last_progress_seconds,omitempty"`
	// TurnStalls (#2761) is the in-flight stall watchdog's view, one row
	// per in-flight session (harness session id): when the turn started,
	// how long the harness has been silent, the oldest delivery blocked
	// behind it, and the active wedge signal. The API's /queue reads it
	// for turnStartedAt and the blocking reason. Absent on older pods.
	TurnStalls map[string]TurnStall `json:"turn_stalls,omitempty"`
	Context    *ContextUsage        `json:"context,omitempty"`
	// MemoryPressure is true when memory usage exceeds the warning
	// threshold (85% of cgroup limit). Set by agentd's periodic memory
	// check (US-44.5). The controller reads this to set the
	// WorkspaceConditionMemoryPressure condition.
	MemoryPressure bool `json:"memory_pressure,omitempty"`
	// MemorySourceUnavailable (2026-12-28 sidecar cgroup fix) is true
	// while agentd cannot read the workspace's memory (sidecar: the
	// supervisor's control socket is not answering cgroup metrics;
	// single-container: no cgroup v2 and no /proc/meminfo). The FAIL-LOUD
	// state: MemoryPressure=false then means "unknown", never "no
	// pressure" — the board's reporter defers claims meanwhile.
	MemorySourceUnavailable bool `json:"memory_source_unavailable,omitempty"`
	// Warnings mirrors HealthzResponse.Warnings: boot-time degradation
	// notices (ModelResolutionWarningPath). The deep-status scrape feeds
	// the controller's AgentHealthy condition message, so the warning
	// must appear here too or it would be erased between scrapes.
	Warnings []string `json:"warnings,omitempty"`
	// SpawnedRev (US-70.1 / design 0057 I4): the env revision the agent
	// child ACTUALLY spawned with — terminal verification at the point
	// of consumption, relayed from the supervisor's control socket.
	SpawnedRev string `json:"spawned_rev,omitempty"`
	// Degraded (US-70.1 / design 0057 I10): active machine-readable
	// degrade reason ("" healthy). First value of the family:
	// spawn_env_unavailable — the child spawned platform-env-only from
	// the last-good cache because the pull missed its bound.
	Degraded string `json:"degraded,omitempty"`
	// Relay (US-72.4): the relay-only liveness slice (cached monitor
	// state; nil when not wired). Mirrors healthz's field on the deep
	// status endpoint so a relay degrade is visible between scrapes.
	Relay *RelayHealth `json:"relay,omitempty"`
	// Supervisor (#1760): the supervisor/watchdog restart slice (cached
	// state; nil when not wired). Mirrors healthz's field so restart
	// attribution is visible on the deep scrape too.
	Supervisor *SupervisorStatus `json:"supervisor,omitempty"`
	// ConfigLanded (#2164 scope 3, review Am. 3b — acceptance-mandatory):
	// the config:landed-where-read invariant per harness — whether the
	// boot config chain's last write landed in the files THIS harness
	// reads. A pi render is per-file atomic with no cross-file
	// transaction (configwriter), so a restart between file writes can
	// tear it: Torn names the files whose bytes do not match the last
	// render manifest, and the NEXT RESYNC's full re-render flips
	// Landed back to true — the self-heal is observable here, never a
	// silent half-integration. Nil on pods whose writer reports no
	// landed state (older agents).
	ConfigLanded *ConfigLandedReport `json:"config_landed,omitempty"`
	// SeamRouting (#2192, epic #2164 Am. 10 — the pi-epic audit's
	// headline gap): the seam-routing block, one leg per epic seam
	// (authority, models, config, mcp, reload). Each leg is derived at
	// its seam's own selection point via the configLandedReport
	// type-assert discipline — never a concrete construction at the
	// observability site — so a seam that stops routing per-harness
	// flips its leg independently (born red). Routed is the AND of the
	// five legs: the single gate the pi-chat e2e (nightly rail) and
	// any routing-regression consumer keys on. Nil on older pods (the
	// block is additive — readers treat absent as unknown, and the
	// e2e treats absent as a hard failure, never a skip).
	SeamRouting *SeamRoutingReport `json:"seam_routing,omitempty"`
	// PiChildren (the idle-child attach leak fix, #2265's follow-up):
	// the pi pod's live-child count vs its declared fleet budget
	// (LLMSAFESPACES_PI_CHILD_CAP). Nil on opencode pods — the field is
	// the pi harness's own. The count-vs-cap line makes the memory
	// guard's admission signal debuggable: the operator sees the fleet
	// that drives the pressure, not just the pressure.
	PiChildren *PiChildFleet `json:"pi_children,omitempty"`
}

// SeamRoutingReport is the statusz rendering of the epic #2164 seam
// routing state (see StatuszResponse.SeamRouting). Legs are values,
// not pointers: a leg that cannot derive its truth reports Routed=false
// with a Reason — unknown is a failure to the gate, never a silent
// green (the F8/#1459 loud-skip discipline runs at the e2e, not here).
type SeamRoutingReport struct {
	// Authority: the session-state authority is mounted (the #2164
	// scope-1 chat blocker — pre-#2184 the pi branch left
	// stateAuthority nil and every ABI op 404'd).
	Authority SeamLeg `json:"authority"`
	// Models: the platform's model source routed into the harness's
	// model read (pi: settings.json defaultProvider/defaultModel
	// resolved against the rendered provider set; opencode: the
	// agent-config.json model). The scope-2 incident shape —
	// opencode-shaped boot writes leaving get_state model:unknown —
	// flips this leg.
	Models SeamLeg `json:"models"`
	// Config: the config:landed-where-read invariant (the ConfigLanded
	// field's summary — one derivation, two renderings).
	Config SeamLeg `json:"config"`
	// MCP: the pod-side MCP seam client constructed by the ONE
	// selection point (seam_client.go) resolved to THIS harness's arm —
	// the pre-#2180 regression (opencode loopback against the pi
	// bridge, every agent-side tool 404) flips it.
	MCP SeamLeg `json:"mcp"`
	// Reload: the reload route's arm (agent_reload.go) matches the
	// harness the pod reports — the pre-#2174 regression (an
	// opencode-shape dispose probe on a pi pod) flips it.
	Reload SeamLeg `json:"reload"`
	// Harness is the harness this block certifies (the same value
	// statusz reports as AgentType).
	Harness string `json:"harness"`
	// Routed is the AND of the five legs — the e2e's single gate.
	Routed bool `json:"routed"`
}

// SeamLeg is one epic seam's routing verdict in the seam-routing
// block. Detail carries the leg's evidence when routed (the resolved
// model, the seam arm, the landed location) or the reason when not
// (which seam regressed and how) — the at-a-glance regression triage.
type SeamLeg struct {
	Routed bool   `json:"routed"`
	Detail string `json:"detail,omitempty"`
}

// ConfigLandedReport is the statusz rendering of the
// config:landed-where-read invariant (see StatuszResponse.ConfigLanded).
type ConfigLandedReport struct {
	// Landed: every file of the last completed render is on disk
	// byte-identical at the harness's read location.
	Landed bool `json:"landed"`
	// Harness: the harness the report certifies ("opencode"/"pi").
	Harness string `json:"harness"`
	// Location: the harness's config read coordinate (opencode:
	// agent-config.json path; pi: the agent dir).
	Location string `json:"location"`
	// Torn: files whose on-disk bytes do not match the last render
	// manifest (pi's multi-file writer; empty for the single-file
	// opencode writer, which has no torn-revision class).
	Torn []string `json:"torn,omitempty"`
	// Reason: why the landed state is unknown or false when not torn
	// (manifest absent/unreadable, config file absent).
	Reason string `json:"reason,omitempty"`
}
