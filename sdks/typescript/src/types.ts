/** SDK configuration options. */
export type FetchFn = (input: RequestInfo | URL, init?: RequestInit) => Promise<Response>;

export interface ClientOptions {
  baseUrl: string;
  apiKey?: string;
  credentials?: { email: string; password: string };
  timeout?: number;
  fetch?: FetchFn;
}

/** Workspace resource. */
export interface Workspace {
  id: string;
  name: string;
  userId: string;
  runtime: string;
  storageSize: string;
  phase: string;
  pvcName?: string;
  labels?: Record<string, string>;
  createdAt: string;
  updatedAt: string;
  /** #1757 workspace phrase (2 words + 1 digit, fleet-unique) — the display address. */
  phraseId?: string;
  /**
   * The bound coding-agent harness (owner ruling 2026-11-16: bind-once,
   * immutable forever). null/absent = unbound — no pod until the bind
   * (first session or bindWorkspaceHarness).
   */
  harness?: string | null;
  /** The instance's enabled harness set (picker context; opencode always present). */
  harnessOptions?: string[];
}

export interface CreateWorkspaceRequest {
  name?: string;
  runtime?: string;
  storageSize?: string;
  storageClass?: string;
  labels?: Record<string, string>;
  /**
   * Bind the harness at create (owner ruling 2026-11-16: bind-once; must
   * be in the instance's enabled set). DEFAULT CHANGE (2026-11-16):
   * omitted no longer means opencode implicitly — the workspace is
   * created UNBOUND; bind it (first session or bindWorkspaceHarness)
   * before first use. Existing workspaces were backfilled to explicit
   * opencode.
   */
  harness?: string;
}

export interface WorkspaceListResult {
  items: WorkspaceListItem[];
  pagination?: PaginationMetadata;
}

export interface WorkspaceListItem {
  id: string;
  name: string;
  userId: string;
  runtime: string;
  storageSize: string;
  phase?: string;
  maxActiveSessions?: number;
  createdAt: string;
  updatedAt: string;
  /** #1757 workspace phrase — the display address (surfaces in list responses as of #1757 r2). */
  phraseId?: string;
  /** The bound harness (owner ruling 2026-11-16: bind-once, immutable forever); null/absent = unbound. */
  harness?: string | null;
}

export interface PaginationMetadata {
  total: number;
  start: number;
  end: number;
  limit: number;
  offset: number;
}

export interface WorkspaceStatusResult {
  phase: string;
  pvcName?: string;
  activeSessions: number;
  lastActivityAt?: string;
  message?: string;
  conditions?: WorkspaceCondition[];
  credentialState: { available: boolean; reason?: string; message?: string };
  /**
   * Relay-only key delivery (absent when disabled): `staged` is the
   * controller's CredentialsStaged (sealed and handed off); `delivered`
   * is the API's CredentialsDelivered (the pod's last batch carried usable
   * relay credentials) — the one that predicts whether AI calls work.
   */
  relayCredentials?: { staged?: WorkspaceCondition; delivered?: WorkspaceCondition };
  agentHealth: { status: string; providersConfigured: number; agentVersion?: string };
  supervisor?: SupervisorStatus;
  /**
   * RUNNING agentd's self-reported build version from its healthz
   * (RC-A, 2026-10-30) — e.g. "0.44.7". Empty while the pod is
   * unreachable. The AgentdVersionStale condition flags a version
   * older than the fleet release.
   */
  agentdVersion?: string;
  /** RUNNING agentd's self-reported git commit ("unknown" when unstamped). */
  agentdCommit?: string;
  /** RUNNING agentd's self-reported UTC build timestamp. */
  agentdBuildTime?: string;
  sessions?: { id: string; title?: string; status: string }[];
  diskUsedBytes?: number;
  diskTotalBytes?: number;
  /** #2291: the successful-poll timestamp of the disk pair above (nil = never
   * scraped). An old stamp with unchanged numbers means the controller's
   * statusz poll is failing and the mirror is frozen — render "stale", not a
   * confidently-wrong percentage. */
  diskUsedAt?: string;
}

/**
 * Supervisor health-watchdog observations about agent restarts in the
 * workspace (#1760). agentRestarts is a lifetime count since the
 * workspace pod's supervisor boot — supervisor-watchdog restarts plus
 * supervisor-attributed process-crash (crash/oom) restarts, in both
 * container topologies — never a resetting crash-loop counter.
 */
export interface SupervisorStatus {
  /** Total recorded agent restarts since the pod's supervisor boot. */
  agentRestarts: number;
  /** Attribution of the most recent recorded restart; absent when none was recorded this boot. */
  lastAgentRestart?: AgentRestartEvent;
  /** Total would-fire watchdog restarts suppressed by corroborating evidence (the agent was alive). */
  suppressedRestarts: number;
  /** Verdict of the most recent suppression (hung | starved | flat | respawn | unknown); empty when none. */
  lastSuppressedVerdict?: string;
}

/**
 * One recorded agent restart by the supervisor (watchdog/crash/oom).
 */
export interface AgentRestartEvent {
  /** Why the agent was restarted: health_watchdog, health_watchdog_unknown_episode, crash, or oom. */
  reason: string;
  /** Classification at the restart decision: hung, starved, flat, respawn, or unknown; empty when uncorroborated. */
  verdict?: string;
  /** The health-check error of the episode that led to the restart, when any. */
  lastError?: string;
  at: string;
}

export interface WorkspaceCondition {
  type: string;
  status: string;
  reason?: string;
  message?: string;
}

export interface ActivateWorkspaceResponse {
  resumed: string;
  suspended?: string;
}

export interface RefreshWorkspaceResult {
  restartGeneration: number;
}

export interface EnsureSessionResponse {
  workspaceId: string;
  workspacePhase: string;
  sessionId: string;
  resumed: boolean;
  /**
   * The bound harness (owner ruling 2026-11-16: bind-once). On an
   * unbound workspace, the request's harness (or the opencode default
   * when omitted) bound atomically with this session.
   */
  harness?: string;
}

/** PUT /workspaces/{id}/harness response (owner ruling 2026-11-16: bind-once). */
export interface BindHarnessResult {
  harness: string;
  alreadyBound?: boolean;
  harnessOptions?: string[];
}

export interface SessionListItem {
  id: string;
  title?: string;
  lastMessageAt?: string;
  messageCount: number;
  status: string;
  /**
   * Session spawn provenance (#1966/ruling 6): "worker" marks a
   * board/engine fresh-worker spawn (the sidebar's Workers group
   * is populated from this); "routine" | "workflow" | "api" mark the
   * trigger classes. ABSENT means a manual user session.
   */
  origin?: string;
  /**
   * Present and true when the session is archived (read-only: chat
   * sends are rejected with 409 session_archived; history stays
   * viewable; unarchiving restores chat instantly). ABSENT means not
   * archived.
   */
  archived?: boolean;
}

/**
 * The platform-owned view of one agent session (pkg/session contract,
 * design 0049) — the getSession response shape.
 */
export interface Session {
  id: string;
  workspaceId: string;
  parentId?: string;
  title?: string;
  agentId?: string;
  model?: ModelRef;
  status: "unknown" | "idle" | "busy" | "error" | "compacting" | "archived";
  cost?: Cost;
  contextUsage?: ContextUsage;
  time?: TimeRange;
  summary?: string;
  archived?: boolean;
}

/** The session's live context occupancy (non-monotonic: compaction resets it). */
export interface ContextUsage {
  used: number;
  window?: number;
}

/** Bounds a session or message. completedAt is absent while busy. */
export interface TimeRange {
  startedAt: string;
  completedAt?: string;
}

/**
 * The delivery-outbox receipt for an async prompt: the 202 body of a
 * fresh accept, and the 200 body of a retried clientMessageID (which
 * echoes the ORIGINAL accepted entry with status "duplicate").
 */
export interface PromptAccepted {
  messageID: string;
  clientMessageID?: string;
  status: "queued" | "duplicate";
}

export interface ActiveSessionsResponse {
  active: string[];
  maxActive: number;
}

/**
 * One entry in a session transcript (pkg/session contract, design 0049).
 * Flat discriminated struct: type selects which fields are meaningful.
 */
export interface Message {
  id: string;
  sessionId?: string;
  type: "user" | "assistant" | "shell" | "agent_switch" | "model_switch" | "compaction" | "system";
  createdAt?: string;
  parts?: Part[];
  model?: ModelRef;
  cost?: Cost;
  /** Plain-text form (user/system/compaction messages). */
  text?: string;
  /** Shell-message fields. */
  command?: string;
  exitCode?: number;
  /** Agent/model-switch fields. */
  fromAgent?: string;
  toAgent?: string;
  fromModel?: ModelRef;
  toModel?: ModelRef;
  error?: { code?: string; message: string };
}

/** One renderable part of a message — the closed 5-type union. */
export interface Part {
  type: "text" | "reasoning" | "tool" | "file_change" | "custom";
  id?: string;
  text?: string;
  reasoning?: string;
  tool?: ToolPart;
  fileChange?: FileDiff;
  custom?: { kind: string; data?: unknown };
}

/** Every tool call is a ToolPart discriminated by name. */
export interface ToolPart {
  callId?: string;
  name: string;
  input?: unknown;
  output?: unknown;
  state: {
    status: "pending" | "running" | "completed" | "error";
    error?: string;
    startedAt?: string;
    completedAt?: string;
  };
}

/** Unified-diff payload of a file-change part (patch text is authoritative). */
export interface FileDiff {
  path: string;
  oldPath?: string;
  status: "added" | "modified" | "deleted" | "renamed";
  patch: string;
  additions?: number;
  deletions?: number;
}

/** The unified pending-input shape ("the agent needs a human"). */
export interface InputRequest {
  id: string;
  sessionId?: string;
  rootSessionId?: string;
  kind: "question" | "permission";
  question?: string;
  header?: string;
  options?: InputOption[];
  multiple?: boolean;
  custom?: boolean;
  permission?: string;
  patterns?: string[];
  always?: string[];
  metadata?: Record<string, unknown>;
  tool?: ToolRef;
}

export interface InputOption {
  label: string;
  description?: string;
}

export interface ToolRef {
  messageId?: string;
  callId?: string;
}

/**
 * The 202 body for a reply that landed as a late answer through the
 * delivery outbox (#1313): the ask was no longer live, so the answer
 * rides a Q&A user message instead of the live ask.
 */
export interface InboxLateAnswerAccepted {
  status: "queued";
  /** Ask-scoped dedupe key (`inbox-{requestID}-answer`); duplicate clicks return the original. */
  clientMessageID: string;
  /** The outbox entry ID (202) or the original accepted entry (duplicate). */
  messageID: string;
  /** Present and true when the ask-scoped key was already accepted. */
  duplicate?: boolean;
}

export interface ModelRef {
  id: string;
  provider?: string;
}

/** Display-only token/cost data (never billing). */
export interface Cost {
  inputTokens?: number;
  outputTokens?: number;
  reasoningTokens?: number;
  cacheReadTokens?: number;
  cacheWriteTokens?: number;
  totalTokens?: number;
  costUsd?: number;
}

export interface AuthResponse {
  token: string;
  user: User;
}

export interface User {
  id: string;
  username: string;
  email: string;
  createdAt: string;
  updatedAt: string;
  active: boolean;
  role: string;
}

export interface APIKey {
  id: string;
  name: string;
  key?: string;
  prefix: string;
  active: boolean;
  createdAt: string;
  expiresAt?: string;
}

export interface TerminalTicket {
  ticket: string;
  expiresAt: string;
}

export interface SecretResponse {
  id: string;
  name: string;
  type: string;
  metadata?: unknown;
  globalDefault: boolean;
  createdAt: string;
  updatedAt: string;
}

/** Regex pattern for valid secret names. Keep in sync with pkg/validation/name.go. */
export const SECRET_NAME_PATTERN = /^[a-z0-9._-]+$/;

export interface CreateSecretRequest {
  /** Lowercase alphanumeric, dots, underscores, hyphens only. Must not start with dot or hyphen. */
  name: string;
  type: "api-key" | "ssh-key" | "git-credential" | "secret-file" | "env-secret";
  value: string;
  metadata?: unknown;
}

// --- Provider credentials (US-62.4) ---

export interface ProviderCredential {
  id: string;
  name: string;
  kind: string;
  slug: string;
  baseURL?: string;
  modelAllowlist?: string[];
  modelContextLimits?: Record<string, number>;
  modelOutputLimits?: Record<string, number>;
  createdAt: string;
  updatedAt: string;
}

/**
 * The platform's Bedrock-via-IRSA configuration (follow-up to #2444 —
 * "configurable via UX/API/MCP/SDK"). Mirrors the API's
 * BedrockStatusResponse (api/internal/handlers/bedrock_status.go in the
 * LLMSafeSpaces repo) field-for-field.
 *
 * `credentialSeeded` can legitimately disagree with `enabled` for one
 * restart cycle: flipping the admin setting to true does not
 * retroactively seed the admin credential row until the next
 * reconciliation (today: next API process start). Poll
 * `credentialSeeded`, do not infer it from `enabled`.
 */
export interface BedrockStatus {
  enabled: boolean;
  credentialSeeded: boolean;
  region?: string;
  roleARN: string;
  modelAllowlist: string[];
  slug?: string;
}

/**
 * Response for GET /orgs/{id}/policies/bedrock-models (this task,
 * 2026-12-23 — the write half of Bedrock configurability). Mirrors the
 * API's BedrockCandidateModelsResponse field-for-field.
 *
 * `allowedSubset` is `undefined` when the org has no `allowed_models`
 * policy set at all (unrestricted — every candidate is currently
 * usable); a present, possibly-empty array means the org has an
 * explicit subset (empty = every model explicitly disabled). `restricted`
 * mirrors whether `allowedSubset` is present.
 */
export interface BedrockCandidateModels {
  candidates: string[];
  allowedSubset?: string[];
  restricted: boolean;
}

export interface CreateProviderCredentialRequest {
  name: string;
  kind: string;
  slug: string;
  apiKey: string;
  baseURL?: string;
}

export interface UpdateProviderCredentialRequest {
  name?: string;
  apiKey?: string;
  baseURL?: string;
  modelAllowlist?: string[];
  modelContextLimits?: Record<string, number>;
  modelOutputLimits?: Record<string, number>;
}

/**
 * A message waiting in the session queue.
 *
 * Under the V2 session-queue model (Epic 63), this is a best-effort shadow
 * derived from SSE events. `retry_count` is vestigial (V2 has no retry —
 * opencode handles durability internally).
 */
export interface QueuedMessage {
  id: string;
  text: string;
  session_id: string;
  workspace_id: string;
  enqueued_at: string;
  retry_count: number;
}

/**
 * Result of a workspace file upload (Epic 68): the absolute path of the
 * stored file on the workspace PVC (/workspace/uploads/&lt;uuid&gt;-&lt;name&gt;),
 * its sanitized name, and the stored byte count.
 */
export interface FileUpload {
  path: string;
  name: string;
  size: number;
}

// MCP server management (Epic 53). Secrets (env/headers) are write-only —
// responses carry hasSecret only.
export interface McpServer {
  id: string;
  name: string;
  transport: "http" | "sse" | "stdio";
  url?: string;
  command?: string;
  args?: string[];
  timeoutMs?: number;
  hasSecret: boolean;
  enabled: boolean;
  createdAt?: string;
  updatedAt?: string;
}

export interface CreateMcpServerRequest {
  name: string;
  transport: "http" | "sse" | "stdio";
  url?: string;
  command?: string;
  args?: string[];
  timeoutMs?: number;
  enabled?: boolean;
  env?: Record<string, string>;
  headers?: Record<string, string>;
  autoApply?: { targetType: string; targetId?: string };
}

export interface UpdateMcpServerRequest {
  name?: string;
  url?: string;
  command?: string;
  args?: string[];
  timeoutMs?: number;
  enabled?: boolean;
  env?: Record<string, string>;
  headers?: Record<string, string>;
}

export interface McpAutoApplyRule {
  targetType: string;
  targetId?: string;
}

/** One saved prompt row (#1499) — the caller's prompt library. */
export interface UserPrompt {
  id: string;
  name: string;
  content: string;
  createdAt?: string;
  updatedAt?: string;
}

export interface CreateUserPromptRequest {
  name: string;
  content: string;
}

export interface UpdateUserPromptRequest {
  name?: string;
  content?: string;
}

// ─── Sprint Board, formerly Task Board (design 0067, #1699) ────────────────
// Prose says "story"; the wire/API term stays "task".
// Row encoding is the engine's canonical JSON (snake_case short_id —
// identical to the internal automation seam's rendering).

export interface BoardAcceptanceCriterion {
  text: string;
  met: boolean;
}

export interface BoardProject {
  id: string;
  short_id: string;
  user_id: string;
  name: string;
  target_workspace_id?: string;
  /** #2309 (design 0078 §2): read-edge provenance — the target
   * workspace's name (renders even for orphans: the workspace row
   * survives soft-delete). */
  target_workspace_name?: string;
  /** True when the target workspace row is deleted (orphaned board). */
  target_workspace_orphaned?: boolean;
  worker_slots: number;
  slot_cooldown_until?: string | null;
  tags: string[];
  status: string;
  paused: boolean;
  backpressure?: string;
  /** The R1 creator snapshot (design 0077 §2.3): captured ONCE at
   * project create from the creating session's current model — never a
   * caller input, never drifting after create. Absent on REST-created
   * projects (no caller session to snapshot). */
  creator_model_ref?: string;
  created_at: string;
  updated_at: string;
}

/** The read-edge chain render (design 0077 §3/§7.1): the effective
 * model for a row plus WHICH level supplied it — always present when
 * any level resolves, absent when the whole chain is empty. */
export interface BoardResolvedModel {
  model: BoardModelRef;
  source: "story" | "epic" | "project" | "creator";
}

/** The ABI-shaped model currency (design 0077 §3). */
export interface BoardModelRef {
  id: string;
  provider?: string;
}

export interface BoardEpic {
  id: string;
  project_id: string;
  short_id: string;
  title: string;
  outcome: string;
  status: string;
  project_name?: string;
  tags: string[];
  /** The epic's OWN model override (design 0077 §2.4 — the chain's
   * second level); absent when unset. */
  model?: string;
  /** Derived at read time: the effective model + its source
   * (epic | project | creator). */
  resolvedModel?: BoardResolvedModel;
  created_at: string;
  updated_at: string;
  /** Derived at read time (ruling R2 — never stored); progress_derived false = no-progress, never 0/0. */
  progress_done: number;
  progress_total: number;
  progress_derived: boolean;
}

export interface BoardTask {
  id: string;
  project_id: string;
  epic_id: string;
  short_id: string;
  title: string;
  description: string;
  stage: string;
  /** 000050: pending_input is a FLAG riding the real stage (never a
   * stored stage; `failed` is the stored failure terminus) — render a
   * badge where the work lives. */
  pending_input: boolean;
  /** Derived at read time (the pending-input self-freeze usability fix,
   * tsk-smooth-myriad-remembers): when pending_input is true, the clear
   * paths NAMED — the worker-setter's in-place retraction (same-stage
   * board_move_stage with the live claim token) and the manager-grade
   * claim-token-less moves (→ in_progress / → backlog) — so a frozen
   * state is self-describing. Absent when unflagged. */
  pendingInputExit?: string;
  paused: boolean;
  waiting_on?: string;
  /** The numbers or state behind waiting_on (2026-12-28). */
  waiting_detail?: string;
  backpressure?: string;
  pending_origin?: string | null;
  /** 000052: the live lease-nudge sentinel's id — set while a nudge
   * episode is open, cleared at every episode boundary (renewal,
   * reclaim, wedge, re-claim). */
  nudge_id?: string | null;
  /** 000052: when the live sentinel was positioned (the sweep
   * transaction's clock) — a post-nudge heartbeat or session activity
   * answers it. */
  nudged_at?: string | null;
  project_name?: string;
  epic_name?: string;
  tags: string[];
  /** The story's OWN model override (design 0077 §2.4 — the chain's
   * first level); absent when unset. */
  model?: string;
  /** Derived at read time: the effective model + its source
   * (story | epic | project | creator) — which level is driving the
   * worker's model, visible BEFORE claiming (R5's consumer). */
  resolvedModel?: BoardResolvedModel;
  /** Read-edge staleness stamp (design 0077 §1.3b): the resolved ref
   * misses the workspace's live model catalog (provider removed /
   * credential dropped). Never stored, never gates behavior — a
   * stale fallback to the workspace default applies when the model
   * is applied. */
  model_stale?: boolean;
  acceptance_criteria: BoardAcceptanceCriterion[];
  is_blocked: boolean;
  blocked_by?: string[];
  assignee_session?: string;
  /** Set when assignee_session could not be resolved to the session
   * phrase (#1922 cold window — the value is the raw harness id, still
   * a resolvable session ref). */
  assignee_session_deprecated?: boolean;
  /** RC-C S2 (badge honesty): the assignee session is MID-TURN right
   * now (derived busy — streaming or an in-flight tool call) on a
   * LIVE lease; absent/false = claimed-but-quiet: idle, unknown, or
   * past the lease without renewal (the busy TTL — a lapsed claim
   * never reports busy). Read-edge derived per poll, never stored. */
  assignee_busy?: boolean;
  /** #1959 implementer identity (the session that moved the row to
   * in_review) — a resolvable session ref exactly like
   * assignee_session (owner ruling 2026-10-29). */
  implementer_session?: string;
  /** Cold-window degrade flag for implementer_session. */
  implementer_session_deprecated?: boolean;
  claim_token?: string;
  lease_expires_at?: string | null;
  last_progress_at?: string | null;
  attempts: number;
  /** #1813 failed-state overlay: the last worker attempt failed. */
  last_attempt_failed: boolean;
  /** Consecutive failures — the doubling backoff driver. */
  failure_count: number;
  last_failure_at?: string | null;
  cooldown_until?: string | null;
  stage_entered_at: string;
  created_at: string;
  updated_at: string;
}

export interface BoardClaim {
  task_id: string;
  short_id: string;
  project_id: string;
  epic_id: string;
  workspace_id?: string;
  claim_token?: string;
  assignee?: string;
  lease_expires_at?: string;
  /** true = attempts cap reached; the grant was withheld and the row
   * landed `failed` with origin `escalated` (000050 — the failure
   * terminus the re-arm exits; pending_input is a flag, not a stage). */
  escalated: boolean;
  task?: BoardTask;
}

export interface BoardDependencyMutation {
  task: BoardTask;
}

export interface BoardProjectCreateRequest {
  name: string;
  targetWorkspaceId: string;
  workerSlots?: number;
  tags?: string[];
  requestId?: string;
}

export interface BoardProjectUpdateRequest {
  name?: string;
  /**
   * Omitted or unchanged keeps the binding; a CHANGED value refuses
   * (403 workspace_binding) — ruling #1747, amended 2026-12-13 (issue
   * #2309): adoption is the single legal retarget path.
   */
  targetWorkspaceId?: string;
  workerSlots?: number;
  /** REPLACES the set when provided — send the full set. */
  tags?: string[];
  requestId?: string;
}

/** #2309 (design 0078 §4, the #1747 amendment): the adoption request.
 * The destination workspace is REQUIRED on the owner surface (it has no
 * ambient workspace — contrast the pod seam, whose destination is
 * stamped from the pod identity). */
export interface BoardProjectAdoptRequest {
  /** Destination workspace UUID — must be a live workspace you own. */
  targetWorkspaceId: string;
  requestId?: string;
}

export interface BoardEpicCreateRequest {
  title: string;
  outcome?: string;
  /** The epic's OWN model override (design 0077 §2.4): a qualified
   * provider/model ref preferred; bare flat ids normalize through the
   * workspace's model catalog at set time. Omitted inherits. */
  model?: string;
  tags?: string[];
  requestId?: string;
}

export interface BoardEpicUpdateRequest {
  title?: string;
  outcome?: string;
  /** PATCH tri-state (design 0077 §2.4): a value SETS the epic's own
   * override (retroactive for every non-overriding story under it),
   * `""` CLEARs it, omitted leaves it unchanged. */
  model?: string;
  /** REPLACES the set when provided — send the full set. */
  tags?: string[];
  requestId?: string;
}

export interface BoardTaskCreateRequest {
  title: string;
  /** REQUIRED at create (#1849): markdown; seeds the fresh worker's charter. */
  description: string;
  /** May carry the pr:N anchor tag (owner ruling OR4: pattern ^pr:[1-9][0-9]*$). */
  tags?: string[];
  /** REQUIRED at create (#1849): Done is undefined without at least one. */
  acceptanceCriteria: BoardAcceptanceCriterion[];
  /** The story's OWN model override (design 0077 §2.4): a qualified
   * provider/model ref preferred; bare flat ids normalize through the
   * workspace's model catalog at set time. The resolved ref applies
   * at spawn and re-entry — the story's model is the claim contract.
   * Omitted inherits (story → epic → project → creator snapshot). */
  model?: string;
  requestId?: string;
}

export interface BoardTaskUpdateRequest {
  title?: string;
  description?: string;
  /** PATCH tri-state (design 0077 §2.4): a value SETS the story's own
   * override, `""` CLEARs it (the row falls back up the chain),
   * omitted leaves it unchanged. */
  model?: string;
  tags?: string[];
  acceptanceCriteria?: BoardAcceptanceCriterion[];
  /** Checks off the criterion at this 0-based index (Done preparation). */
  setCriteriaMet?: number;
  requestId?: string;
}

export interface BoardMoveStageRequest {
  toStage: string;
  evidenceUrl?: string;
  requestId?: string;
}

export interface BoardLifecycleRequest {
  requestId?: string;
}

/** #1747: the delete result — orphaned dependents listed; every removal
 * keeps a full snapshot in the audit log. */
export interface BoardDeleteResult {
  item_kind: string;
  id: string;
  short_id: string;
  cascade_tasks?: string[];
  orphaned_dependents?: string[];
  reconnected?: string[];
}

/** #1747: one plan node (dependsOn names other keys in the payload). */
export interface BoardPlanTask {
  key: string;
  title: string;
  /** REQUIRED per node (#1849): the worker's charter — seedless nodes refuse at dry-run. */
  description: string;
  tags?: string[];
  /** REQUIRED per node (#1849): Done is undefined without at least one. */
  acceptanceCriteria: Array<{ text: string; met: boolean }>;
  dependsOn?: string[];
}

export interface BoardPlanRequest {
  epicTitle: string;
  outcome?: string;
  dryRun?: boolean;
  tasks: BoardPlanTask[];
  requestId?: string;
}

export interface BoardImportResult {
  dry_run: boolean;
  plan?: { valid: boolean; error?: string; warnings: string[]; initial_ready_set: string[] };
  project_id: string;
  epic_id?: string;
  epic_short_id?: string;
  task_keys?: Record<string, string>;
  initial_ready_set?: string[];
  warnings: string[];
}

export interface BoardDependencyRequest {
  dependsOn: string;
  requestId?: string;
}

export interface BoardRequestIdOnly {
  requestId?: string;
}

export interface BoardEpicActivateRequest {
  acknowledgeInactiveDeps?: boolean;
  requestId?: string;
}

export interface BoardEpicActivateResponse {
  epic: BoardEpic;
  initial_ready_set: string[];
}

export interface BoardSearchFilters {
  project?: string;
  epic?: string;
  stage?: string;
  tags?: string[];
}

export interface BoardSearchResult {
  results: BoardTask[];
  suggestions: string[];
}

export interface BoardHealthLease {
  task_id: string;
  short_id: string;
  title: string;
  project_id: string;
  assignee_session?: string;
  lease_expires_at: string;
}

export interface BoardHealthTaskCooldown {
  task_id: string;
  short_id: string;
  project_id: string;
  cooldown_until: string;
}

export interface BoardHealthProjectCooldown {
  project_id: string;
  short_id: string;
  cooldown_until: string;
}

export interface BoardHealthReclaim {
  task_id: string;
  at: string;
}

export interface BoardHealthProjectSlots {
  project_id: string;
  short_id: string;
  worker_slots: number;
  in_use: number;
}

export interface BoardHealth {
  active_leases: BoardHealthLease[];
  task_cooldowns: BoardHealthTaskCooldown[];
  project_cooldowns: BoardHealthProjectCooldown[];
  pending_input_by_origin: Record<string, number>;
  recent_reclaims: BoardHealthReclaim[];
  project_slots: BoardHealthProjectSlots[];
}
