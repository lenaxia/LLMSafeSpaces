// Hand-written TypeScript types matching Go pkg/types/types.go
// Contract-tested via CI (see §17 of FRONTEND.md)

export interface User {
  id: string;
  username: string;
  email: string;
  role: string;
  active: boolean;
  createdAt: string;
  /**
   * #1651 / US-49.6: false until the user clicks the emailed verification
   * link. Instances without an email verifier auto-verify at registration
   * (and older API shapes omit the field) — treat undefined as verified.
   */
  emailVerified?: boolean;
}

export interface AuthConfig {
  registrationEnabled: boolean;
  oidcEnabled: boolean;
  passkeyEnabled?: boolean;
  passkeyDefaultSignup?: boolean;
  ssoProviders?: string[];
  instanceName: string;
  motd?: string;
  /**
   * Design 0064 (#1669): present iff this request arrived on an org
   * subdomain (<slug>.<baseDomain>) for an SSO-configured org — the login
   * surface is scoped to that org. Absent on the root host and on every
   * miss (fail-soft).
   */
  orgContext?: { slug: string; name?: string } | null;
}

export interface AuthResponse {
  token: string;
  user: User;
}

export interface LoginRequest {
  email: string;
  password: string;
  rememberMe?: boolean;
}

export interface RegisterRequest {
  username: string;
  email: string;
  password: string;
}

export interface WorkspaceListItem {
  id: string;
  name: string;
  userId: string;
  orgId?: string;
  runtime: string;
  storageSize: string;
  createdAt: string;
  updatedAt: string;
  phase?: string;
  imageTag?: string;
  agentVersion?: string;
  defaultModel?: string;
  maxActiveSessions?: number;
  agentNeedsRefresh?: boolean;
  credentialsPendingSince?: string;
  devPreviewEnabled?: boolean;
  /** Bound coding-agent harness (bind-once, owner ruling 2026-11-16):
   * "opencode" | "pi" when bound; ABSENT = UNBOUND (created without a
   * choice — the first-session picker binds it). Workspaces never
   * switch harnesses; this field is read-only badge context. */
  harness?: string;
  /** The instance's enabled harness set (the picker's offer list;
   * opencode always present). Read-only context. */
  harnessOptions?: string[];
  /** #2092: true while this unbound workspace's binds are FAILING to
   * persist (HarnessBindingPending condition reason BindNotPersisted —
   * the cluster's Workspace CRD predates the harness field, so the
   * apiserver prunes every bind write). Drives the degraded hint
   * ("blocked on cluster CRD — operator action required") instead of
   * the unbounded Creating state; clears once a bind lands after the
   * operator applies the CRD. */
  bindBlocked?: boolean;
}

export interface WorkspaceListResponse {
  items: WorkspaceListItem[];
  pagination: { limit: number; offset: number; total: number };
}

export interface ActivateWorkspaceResponse {
  resumed: string;
  suspended?: string;
}

export interface SessionListItem {
  id: string;
  title?: string;
  parentId?: string;
  lastMessageAt?: string;
  messageCount: number;
  status: string;
  lastSeenAt?: string;
  hasUnread: boolean;
  /** Prompt tokens from the last LLM step for this session. undefined = no step completed yet. */
  contextUsed?: number;
  /** Session origin: manual | routine | workflow | api | worker (from
   *  session_origins enrichment; 'worker' = board/engine fresh-worker
   *  spawn, #1966). */
  origin?: string;
  /**
   * Present and true when the session is archived (read-only: chat
   * sends are rejected with 409 session_archived; history stays
   * viewable; unarchiving restores chat instantly). ABSENT = not
   * archived.
   */
  archived?: boolean;
  /**
   * Set only on GET /workspaces/:id/sessions/orphaned rows (session
   * anti-entropy S5): when the reconcile pass confirmed the session
   * gone at the harness.
   */
  orphanedAt?: string;
}

// The platform session contract's Session object (pkg/session
// contract_gen.go) as returned by GET /workspaces/:id/sessions/:sessionId —
// the adapter seam translates the agent's native shape into this
// contract; no agent-native fields leak through.
export interface AgentSession {
  id: string;
  workspaceId?: string;
  parentId?: string;
  title?: string;
  // Contract Status values (session.Status). Ground-truth busy/idle
  // comes from the adapter's /v1/statusz sync (#792 Pattern 1) — the
  // timeout-recheck in useChatStream reads it before declaring an
  // interrupted stream (2026-08-26 false-positive incident).
  status: "unknown" | "idle" | "busy" | "error" | "compacting" | "archived";
}

// #1601: mechanical disk-recovery report (POST /workspaces/:id/disk-recover).
// Mirrors pkg/diskrecovery.Report — response-only, never persisted.
export interface DiskRecoveryClassReport {
  class: string;
  path: string;
  bytes: number;
  bytesFreed: number;
  entries: number;
  status: "freed" | "would_free" | "not_present" | "in_use" | "refused" | "error" | "skipped_target_met";
  reason?: string;
}

export interface DiskRecoveryReport {
  dryRun: boolean;
  alreadyBelowTarget: boolean;
  beforeUsedBytes: number;
  beforeTotalBytes: number;
  afterUsedBytes: number;
  afterTotalBytes: number;
  targetRatio: number;
  beforeRatio: number;
  afterRatio: number;
  bytesFreed: number;
  stoppedEarly: boolean;
  runtimeBase: string;
  classes: DiskRecoveryClassReport[];
}

export interface WorkspaceStatus {
  phase: string;
  /** Controller-set state text (WorkspaceStatusResult.Message): the
   * parked-unbound park writes "waiting for harness selection" (no pod
   * is built until the bind — bind-once story D2); pod-building and
   * other transitions carry their own message or none. Rendered in the
   * transitioning panel so parked-unbound never reads as pod-building. */
  message?: string;
  podName?: string;
  endpoint?: string;
  credentialState?: CredentialState;
  /** Relay-only key delivery (absent when disabled): `staged` is the
   * controller's CredentialsStaged (sealed and handed off), `delivered`
   * the API's CredentialsDelivered (the pod's last secret batch carried
   * usable relay credentials). `delivered` is the one that predicts
   * whether AI calls work — staged can be True while delivered is False. */
  relayCredentials?: RelayCredentials;
  agentHealth?: AgentHealth;
  supervisor?: SupervisorStatus;
  sessions?: AgentSessionInfo[];
  imageTag?: string;
  diskUsedBytes?: number;
  diskTotalBytes?: number;
  /** #2291: the successful-poll timestamp of the disk pair above (nil = never
   * scraped). An old stamp with unchanged numbers means the controller's
   * statusz poll is failing and the mirror is frozen — render "stale", not a
   * confidently-wrong percentage. */
  diskUsedAt?: string;
  memoryUsedBytes?: number;
  memoryTotalBytes?: number;
  contextUsed?: number;
  contextTotal?: number;
}

export interface AgentSessionInfo {
  id: string;
  title?: string;
  status: string; // "idle" | "busy"
  contextUsed?: number;
}

export interface RelayCredentialCondition {
  type: string;
  status: string;
  reason?: string;
  message?: string;
}

export interface RelayCredentials {
  staged?: RelayCredentialCondition;
  delivered?: RelayCredentialCondition;
}

export interface CredentialState {
  available: boolean;
  reason?: string;
  message?: string;
}

export interface AgentHealth {
  status: string;
  providersConfigured?: number;
  agentVersion?: string;
  connected?: string[];
  message?: string;
  lastCheckedAt?: string;
  /** Boot-time degradation notices (e.g. default model unavailable). Present with status "Healthy". */
  warnings?: string[];
}

/**
 * Supervisor health-watchdog observations about agent restarts (#1760).
 * agentRestarts is a lifetime count since the pod's supervisor boot —
 * never a resetting crash-loop counter.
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

/** One recorded agent restart by the supervisor (watchdog/crash/oom). */
export interface AgentRestartEvent {
  /** health_watchdog | health_watchdog_unknown_episode | crash | oom | container_restart */
  reason: string;
  /** hung | starved | flat | respawn | unknown; empty when uncorroborated */
  verdict?: string;
  lastError?: string;
  at: string;
}

/** agent_restarted platform event (#1760) — payload rides data, agent_died convention. */
export interface AgentRestartedEvent {
  type: "agent_restarted";
  workspace_id?: string;
  data: { reason: string; verdict?: string; agentRestarts?: string; at?: string };
}

export interface MessagePart {
  type: string;
  text?: string;
  name?: string;
  input?: unknown;
  id?: string;
  // Tool-call identity from the contract (tool.callId). The reconnect
  // boundary gate matches live SSE part.updated events against history
  // part ids AND call ids — see ChatPage historyPartIds.
  toolCallId?: string;
  hash?: string;
  toolState?: string;
  toolOutput?: string;
  // Error message from the runtime's ToolState.error (the WHY of a failed
  // tool call — present on both the SSE and history wires). Threading it
  // here lets the transcript render the failure reason next to the ✗
  // instead of a bare marker (owner report 2026-11-12).
  toolError?: string;
  // ISO timestamp when the tool call started (design 0050 D5): drives the
  // elapsed badge on running tools. Absent on older API payloads.
  toolStartedAt?: string;
}

export interface Message {
  id: string;
  // #2385: "system" is the model_switch divider role — transformHistory
  // maps contract model_switch messages to a lightweight system line
  // (systemText) instead of dropping them; it never reaches a chat bubble.
  role: "user" | "assistant" | "system";
  parts: MessagePart[];
  createdAt?: string;
  modelID?: string;
  /**
   * The turn-failure envelope (contract §2.9 B2's L4 render seam): the
   * typed failure the backend classifier attaches to a failed turn
   * (pkg/session/turnfailure.go) — code "provider_error" for the
   * provider/generation layer, code "aborted" for the user-abort marker
   * (never overwritten by the zero-part repair). The transcript renders
   * the failure marker + the verbatim reason from it; a zero-part turn
   * NEVER renders as a normal completion.
   */
  error?: { code: string; message: string };
  // #2385: system-divider text — the model_switch rendering ("Switched
  // model: a → b"). Set only on role "system" messages, which MessageList
  // renders as a divider, never a bubble.
  systemText?: string;
}

export interface SendMessageRequest {
  parts: MessagePart[];
  model?: { providerID: string; modelID: string };
  messageID?: string;
  // D3 (#907): caller-supplied idempotency key. Stable across the send
  // retry loop so a retried POST cannot double-send; the API dedupes on
  // accept and returns the original acceptance for a duplicate.
  clientMessageID?: string;
  /**
   * Epic 68 (D11): workspace upload paths to attach. The BACKEND composes
   * the attachment manifest into the dispatched text — the client never
   * mutates the text itself.
   */
  files?: string[];
}

export interface ApiKey {
  id: string;
  name: string;
  prefix: string;
  createdAt: string;
  lastUsedAt?: string;
}

export interface CreateApiKeyRequest {
  name: string;
}

export interface CreateApiKeyResponse {
  key: string;
  apiKey: ApiKey;
}

export interface ApiError {
  error: string;
  code?: string;
  /**
   * The metered event type a usage-quota 429 refused (`llm_tokens` or
   * `llm_request`; proxy.go checkProxyQuota, body
   * `{"error":"quota exceeded","event_type":...}`).
   */
  event_type?: string;
  /**
   * #1651 / US-49.6: present (false) on the login 403 that gates unverified
   * users — the credentials were correct, so the backend deliberately says
   * WHY instead of a generic invalid-credentials error.
   */
  emailVerified?: boolean;
  /**
   * Current workspace phase on upload 409s (the workspace must be Active
   * to accept uploads, Epic 68 D5) — surfaced in the composer chip error.
   */
  phase?: string;
  /**
   * Per-field validation details, keyed by JSON field name (e.g. "slug",
   * "ownerEmail"). Present on 400 responses generated by Gin binding
   * failures via bindingErrorResponse() in the backend. Absent for other
   * 4xx/5xx responses.
   */
  details?: Record<string, string>;
  /**
   * Seconds to wait before retrying. Sent by the proxy on 429 (active-
   * session cap / rate limit) and 503 (workspace not ready — booting,
   * resuming, or otherwise lacking an active pod; see
   * proxy_adapter_crosscutting.go).
   * Mirrors the HTTP `Retry-After` header value.
   */
  retryAfter?: number;
  /**
   * Structured recovery reason for 503 responses. NO API producer
   * emits it on the message routes today (the real 503 body is
   * `{"error":"workspace not ready","phase","retryAfter"}` —
   * proxy_adapter_crosscutting.go); the banner's reason-keyed
   * "Reconnecting…" branch is defensive display logic awaiting a
   * producer (#796 parity sweep).
   */
  reason?: string;
  /**
   * Human-readable explanation of the error. Carried by the 507
   * disk-full body (proxy_handlers.go); the {error}-only bodies
   * (502/503) do not set it — read `error` for those.
   */
  message?: string;
  /**
   * Did-you-mean candidates (#1702, design 0067 via 0066's shape): the
   * board's 404 resolution failures and dependency-write 409s carry
   * top-3 suggestions naming near-miss items. Rendered as clickable
   * chips by the Board UI.
   */
  suggestions?: string[];
}

// --- Workspace SSE event types ---
// These match the WorkspaceSSEEvent struct emitted by the backend broker.

export interface WorkspacePhaseEvent {
  type: "workspace.phase";
  phase: string;
}

// The tracker's session-state event still rides the workspace/user
// streams until US-69.11 retires the API-side emitter; the chat render
// path no longer consumes it (contract SESSION_STATUS replaced it).
export interface SessionStatusEvent {
  type: "session.status";
  session_id: string;
  // #786: "aborted" (force-stop) and "deleted" (session removal) ride
  // the same event — consumers must not drop them silently.
  status: "idle" | "busy" | "retry" | "aborted" | "deleted";
}

// --- Agent input request types (Epic 16) ---

export interface QuestionOption {
  label: string;
  description: string;
}

/**
 * The platform's unified pending-input contract (#1302 / 4a-2): ONE shape
 * on REST and SSE, `kind`-discriminated. On SSE events the inbox-only
 * re-presentation marker rides the event ENVELOPE (`whileAway` on
 * AgentQuestionEvent/AgentPermissionEvent), not this schema.
 */
export interface InputRequest {
  id: string;
  sessionId?: string;
  /** The user-visible ancestor session (subtask prompts bubble up). */
  rootSessionId?: string;
  kind: "question" | "permission";
  question?: string;
  header?: string;
  options?: QuestionOption[];
  multiple?: boolean;
  custom?: boolean;
  permission?: string;
  patterns?: string[];
  always?: string[];
  metadata?: Record<string, unknown>;
  tool?: { messageId: string; callId: string };
}

export interface AgentQuestionEvent {
  type: "agent.question";
  data: InputRequest;
  /** Envelope marker: an inbox-only re-presentation (#1313 / 4a D3). */
  whileAway?: boolean;
}

export interface AgentQuestionResolvedEvent {
  type: "agent.question.resolved";
  data: { request_id: string; session_id: string };
}

export interface AgentPermissionEvent {
  type: "agent.permission";
  data: InputRequest;
  /** Envelope marker: an inbox-only re-presentation (#1313 / 4a D3). */
  whileAway?: boolean;
}

export interface AgentPermissionResolvedEvent {
  type: "agent.permission.resolved";
  data: { request_id: string; session_id: string; reply: string };
}

export interface QueueUpdateEvent {
  type: "queue.update";
  session_id: string;
  data: { event: "enqueued" | "sent" | "error"; messageID: string; error?: string };
}

export interface AgentDiedEvent {
  type: "agent_died";
  workspace_id?: string;
  data: { reason: string; message?: string };
}

// D6 (#998): notify-only escalation for hung-and-alive sessions — a
// session busy past the threshold with no progress. Policy is
// notify-only: nothing is stopped or restarted automatically.
export interface WorkspaceAlertEvent {
  type: "workspace.alert";
  workspace_id?: string;
  session_id?: string;
  status: string; // "session_hung"
  data: {
    alert: string;
    oldest_busy_seconds: number;
    /**
     * #1685: seconds since the last MESSAGE-LEVEL progress (LLM-completed
     * or user-sent message) — the evidence the alert fired on. Absent on
     * older API servers; the banner falls back to busy-minutes.
     */
    last_progress_seconds?: number;
    busy_ages?: Record<string, number>;
    policy: "notify_only";
    guidance: string;
  };
}

/**
 * Discriminated union of the event types delivered over the workspace/user SSE
 * streams. Contract session-state events do NOT ride these streams for the
 * chat render path — they arrive as ABI frames on /contract-events
 * (US-69.10). The tracker's session.status and agent.* events remain here
 * (user-stream consumers own them until US-69.11).
 * Narrow on `type` to access type-specific fields.
 */
export type WorkspaceStreamEvent =
  | WorkspacePhaseEvent
  | SessionStatusEvent
  | AgentQuestionEvent
  | AgentQuestionResolvedEvent
  | AgentPermissionEvent
  | AgentPermissionResolvedEvent
  | QueueUpdateEvent
  | AgentDiedEvent
  | AgentRestartedEvent
  | WorkspaceAlertEvent;
