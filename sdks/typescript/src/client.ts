import {
  AuthError,
  ConflictError,
  LLMSafeSpacesError,
  NotFoundError,
  RateLimitError,
  ServiceUnavailableError,
  TimeoutError,
} from "./errors.js";
import type {
  ActivateWorkspaceResponse,
  BoardProject,
  BoardProjectAdoptRequest,
  BoardProjectCreateRequest,
  BoardProjectUpdateRequest,
  BoardEpic,
  BoardEpicCreateRequest,
  BoardEpicUpdateRequest,
  BoardTask,
  BoardTaskCreateRequest,
  BoardTaskUpdateRequest,
  BoardClaim,
  BoardDependencyMutation,
  BoardDependencyRequest,
  BoardDeleteResult,
  BoardImportResult,
  BoardLifecycleRequest,
  BoardPlanRequest,
  BoardMoveStageRequest,
  BoardEpicActivateRequest,
  BoardEpicActivateResponse,
  BoardRequestIdOnly,
  BoardSearchFilters,
  BoardSearchResult,
  BoardHealth,
  ActiveSessionsResponse,
  APIKey,
  AuthResponse,
  ClientOptions,
  CreateProviderCredentialRequest,
  CreateSecretRequest,
  CreateWorkspaceRequest,
  EnsureSessionResponse,
  BindHarnessResult,
  CreateMcpServerRequest,
  FetchFn,
  FileUpload,
  InboxLateAnswerAccepted,
  InputRequest,
  McpAutoApplyRule,
  McpServer,
  UserPrompt,
  CreateUserPromptRequest,
  UpdateUserPromptRequest,
  Message,
  ProviderCredential,
  BedrockStatus,
  BedrockCandidateModels,
  PromptAccepted,
  QueuedMessage,
  SecretResponse,
  Session,
  SessionListItem,
  TerminalTicket,
  UpdateProviderCredentialRequest,
  UpdateMcpServerRequest,
  User,
  Workspace,
  WorkspaceListResult,
  WorkspaceStatusResult,
  RefreshWorkspaceResult,
} from "./types.js";

const DEFAULT_TIMEOUT = 120_000;

export class LLMSafeSpaces {
  readonly baseUrl: string;
  private readonly timeout: number;
  private readonly fetchFn: FetchFn;
  private token: string | undefined;
  private apiKey: string | undefined;
  private credentials: { email: string; password: string } | undefined;
  private loggingIn = false;

  public readonly workspaces: WorkspacesAPI;
  public readonly sessions: SessionsAPI;
  public readonly auth: AuthAPI;
  public readonly secrets: SecretsAPI;
  public readonly terminal: TerminalAPI;
  public readonly userSettings: UserSettingsAPI;
  public readonly account: AccountAPI;
  public readonly providerCredentials: ProviderCredentialsAPI;
  public readonly adminProviderCredentials: AdminProviderCredentialsAPI;
  public readonly usage: UsageAPI;
  public readonly inputRequests: InputRequestsAPI;
  public readonly probe: ProbeAPI;
  public readonly prompts: PromptsAPI;
  public readonly agentRoles: AgentRolesAPI;
  public readonly workflows: WorkflowsAPI;
  public readonly triggers: TriggersAPI;
  public readonly board: BoardAPI;
  public readonly mcpServers: McpServersAPI;
  public readonly userPrompts: UserPromptsAPI;
  public readonly adminMcpServers: AdminMcpServersAPI;
  public readonly orgMcpServers: OrgMcpServersAPI;

  constructor(options: ClientOptions) {
    this.baseUrl = options.baseUrl.replace(/\/$/, "");
    this.timeout = options.timeout ?? DEFAULT_TIMEOUT;
    this.apiKey = options.apiKey;
    this.credentials = options.credentials;
    this.fetchFn = options.fetch ?? globalThis.fetch.bind(globalThis);

    this.workspaces = new WorkspacesAPI(this);
    this.sessions = new SessionsAPI(this);
    this.auth = new AuthAPI(this);
    this.secrets = new SecretsAPI(this);
    this.terminal = new TerminalAPI(this);
    this.userSettings = new UserSettingsAPI(this);
    this.account = new AccountAPI(this);
    this.providerCredentials = new ProviderCredentialsAPI(this);
    this.adminProviderCredentials = new AdminProviderCredentialsAPI(this);
    this.usage = new UsageAPI(this);
    this.inputRequests = new InputRequestsAPI(this);
    this.probe = new ProbeAPI(this);
    this.prompts = new PromptsAPI(this);
    this.agentRoles = new AgentRolesAPI(this);
    this.workflows = new WorkflowsAPI(this);
    this.triggers = new TriggersAPI(this);
    this.board = new BoardAPI(this);
    this.mcpServers = new McpServersAPI(this);
    this.userPrompts = new UserPromptsAPI(this);
    this.adminMcpServers = new AdminMcpServersAPI(this);
    this.orgMcpServers = new OrgMcpServersAPI(this);
  }

  /** Internal: make an authenticated request. */
  async request<T>(method: string, path: string, body?: unknown, timeout?: number): Promise<T> {
    const url = `${this.baseUrl}/api/v1${path}`;
    const isForm = typeof FormData !== "undefined" && body instanceof FormData;
    const headers: Record<string, string> = isForm ? {} : { "Content-Type": "application/json" };

    if (this.apiKey) {
      headers["Authorization"] = `Bearer ${this.apiKey}`;
    } else if (this.token) {
      headers["Authorization"] = `Bearer ${this.token}`;
    } else if (this.credentials && !this.loggingIn) {
      await this.login();
      headers["Authorization"] = `Bearer ${this.token}`;
    }

    const controller = new AbortController();
    const timer = setTimeout(() => controller.abort(), timeout ?? this.timeout);

    let res: Response;
    try {
      res = await this.fetchFn(url, {
        method,
        headers,
        body: body ? (isForm ? (body as FormData) : JSON.stringify(body)) : undefined,
        signal: controller.signal,
      });
    } catch (e: unknown) {
      clearTimeout(timer);
      if (e instanceof Error && e.name === "AbortError") {
        throw new TimeoutError();
      }
      throw e;
    }
    clearTimeout(timer);

    // Handle 401 with auto-retry if credentials available (token expired)
    if (res.status === 401 && this.credentials && this.token) {
      this.token = undefined;
      return this.request<T>(method, path, body, timeout);
    }

    if (!res.ok) {
      const errBody = await res.json().catch(() => ({ error: res.statusText }));
      const msg = (errBody as { error?: string }).error ?? res.statusText;
      switch (res.status) {
        case 401:
        case 403:
          throw new AuthError(msg, res.status);
        case 404:
          throw new NotFoundError(msg);
        case 409: {
          const phase = (errBody as { phase?: string }).phase;
          const conflict = new ConflictError(msg);
          if (phase) conflict.phase = phase;
          throw conflict;
        }
        case 429:
          throw new RateLimitError(msg);
        case 503: {
          const reason = (errBody as { reason?: string }).reason;
          // The retry hint rides the body (reason-bearing 503s) or the
          // Retry-After header (the input surface's non-authoritative
          // 503s carry only {"error"} + the header).
          const headerAfter = Number(res.headers.get("Retry-After"));
          const retryAfter = (errBody as { retryAfter?: number }).retryAfter
            ?? (Number.isFinite(headerAfter) && headerAfter > 0 ? headerAfter : undefined);
          const apiMessage = (errBody as { message?: string }).message ?? msg;
          throw new ServiceUnavailableError(apiMessage, reason, retryAfter);
        }
        default:
          throw new LLMSafeSpacesError(msg, res.status, undefined, errBody);
      }
    }

    // 204 No Content has no body by definition. 202 Accepted MAY carry a
    // payload describing the accepted operation's status (RFC 7231 §6.3.3),
    // so read the body and return undefined only when it is actually empty
    // (preserving the void contract for endpoints like suspend/restart).
    if (res.status === 204) return undefined as T;
    const text = await res.text();
    if (text === "") return undefined as T;
    return JSON.parse(text) as T;
  }

  /**
   * Internal: like {@link request}, but also returns the response headers
   * (e.g. pagination cursors). Body decoding follows the same contract.
   */
  async requestWithHeaders<T>(
    method: string,
    path: string,
    body?: unknown,
    timeout?: number,
  ): Promise<{ data: T; headers: Headers }> {
    const url = `${this.baseUrl}/api/v1${path}`;
    const headers: Record<string, string> = { "Content-Type": "application/json" };

    if (this.apiKey) {
      headers["Authorization"] = `Bearer ${this.apiKey}`;
    } else if (this.token) {
      headers["Authorization"] = `Bearer ${this.token}`;
    }

    const controller = new AbortController();
    const timer = setTimeout(() => controller.abort(), timeout ?? this.timeout);

    let res: Response;
    try {
      res = await this.fetchFn(url, {
        method,
        headers,
        body: body ? JSON.stringify(body) : undefined,
        signal: controller.signal,
      });
    } catch (e: unknown) {
      clearTimeout(timer);
      if (e instanceof Error && e.name === "AbortError") {
        throw new TimeoutError();
      }
      throw e;
    }
    clearTimeout(timer);

    if (!res.ok) {
      const errBody = await res.json().catch(() => ({ error: res.statusText }));
      const msg = (errBody as { error?: string }).error ?? res.statusText;
      if (res.status === 401 || res.status === 403) throw new AuthError(msg, res.status);
      if (res.status === 404) throw new NotFoundError(msg);
      throw new LLMSafeSpacesError(msg, res.status, undefined, errBody);
    }

    let data: T;
    if (res.status === 204) {
      data = undefined as T;
    } else {
      const text = await res.text();
      data = text === "" ? (undefined as T) : (JSON.parse(text) as T);
    }
    return { data, headers: res.headers };
  }

  private async login(): Promise<void> {
    if (!this.credentials) throw new AuthError("No credentials configured");
    this.loggingIn = true;
    try {
      const url = `${this.baseUrl}/api/v1/auth/login`;
      const res = await this.fetchFn(url, {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify(this.credentials),
      });
      if (!res.ok) throw new AuthError("Login failed", res.status);
      const data = (await res.json()) as AuthResponse;
      this.token = data.token;
    } finally {
      this.loggingIn = false;
    }
  }
}

class WorkspacesAPI {
  constructor(private client: LLMSafeSpaces) {}

  list(limit = 20, offset = 0) {
    return this.client.request<WorkspaceListResult>("GET", `/workspaces?limit=${limit}&offset=${offset}`);
  }
  create(req: CreateWorkspaceRequest) {
    return this.client.request<Workspace>("POST", "/workspaces", req);
  }
  get(id: string) {
    return this.client.request<Workspace>("GET", `/workspaces/${id}`);
  }
  rename(id: string, name: string) {
    return this.client.request<void>("PUT", `/workspaces/${id}`, { name });
  }
  delete(id: string) {
    return this.client.request<void>("DELETE", `/workspaces/${id}`);
  }
  getStatus(id: string) {
    return this.client.request<WorkspaceStatusResult>("GET", `/workspaces/${id}/status`);
  }
  /**
   * Uploads a file into the workspace (Epic 68): multipart POST with a
   * single part named `file`; the file lands on the workspace PVC under
   * /workspace/uploads/. The returned path feeds the `files` parameter of
   * sessions.sendPromptAsync / sessions.enqueue. The workspace must be
   * Active; a 409 rejects with ConflictError carrying `phase`.
   */
  upload(id: string, filename: string, content: Blob | string): Promise<FileUpload> {
    const form = new FormData();
    form.append("file", typeof content === "string" ? new Blob([content]) : content, filename);
    return this.client.request<FileUpload>("POST", `/workspaces/${id}/uploads`, form);
  }
  activate(id: string) {
    return this.client.request<ActivateWorkspaceResponse>("POST", `/workspaces/${id}/activate`);
  }
  suspend(id: string) {
    return this.client.request<void>("POST", `/workspaces/${id}/suspend`);
  }
  restart(id: string) {
    return this.client.request<void>("POST", `/workspaces/${id}/restart`);
  }
  refreshCompute(id: string) {
    return this.client.request<RefreshWorkspaceResult>("POST", `/workspaces/${id}/refresh-compute`);
  }
  setBindings(id: string, secretIds: string[]) {
    return this.client.request<void>("PUT", `/workspaces/${id}/bindings`, { secretIds });
  }
  getBindings(id: string) {
    return this.client.request<{ bindings: Array<{ secretId: string; name: string; type: string }> }>(
      "GET", `/workspaces/${id}/bindings`);
  }
  reloadSecrets(id: string) {
    // US-70.3: the pod's resync outcome (status/appliedRev/restarted) —
    // no server-built reload count.
    return this.client.request<{ status: 'applied' | 'not_modified'; appliedRev: string; restarted: boolean }>(
      "POST", `/workspaces/${id}/reload-secrets`);
  }
  setModel(id: string, model: string) {
    return this.client.request<void>("PUT", `/workspaces/${id}/model`, { model });
  }
  getModels(id: string) {
    return this.client.request<{ models: unknown[]; currentModel: string }>("GET", `/workspaces/${id}/models`);
  }
  setEnv(id: string, env: Record<string, string>) {
    return this.client.request<void>("PUT", `/workspaces/${id}/env`, { vars: env });
  }
  getEnv(id: string) {
    return this.client.request<{ vars: string[] }>("GET", `/workspaces/${id}/env`);
  }
  deleteEnv(id: string, varName: string) {
    return this.client.request<void>("DELETE", `/workspaces/${id}/env/${varName}`);
  }
  setDevPreview(id: string, enabled: boolean) {
    return this.client.request<void>("PUT", `/workspaces/${id}/dev-preview`, { enabled });
  }
  /**
   * Returns the URL to open the dev-preview proxy in a browser.
   * The URL is authenticated via session cookie; no token in the URL.
   * The dev server must be running on `port` inside the workspace.
   */
  devPreviewUrl(id: string, port: number, path = "/"): string {
    const p = path.startsWith("/") ? path : `/${path}`;
    return `${this.client.baseUrl}/api/v1/workspaces/${id}/dev-preview/${port}${p}`;
  }

  /**
   * Bind an UNBOUND workspace's harness exactly once (PUT
   * /workspaces/{id}/harness; owner ruling 2026-11-16: workspaces do
   * NOT switch harnesses). Same value on a bound workspace is the
   * idempotent already-bound path; any other value is a 409
   * harness_immutable. There is no switch or recreate path.
   */
  bindHarness(id: string, harness: string) {
    return this.client.request<BindHarnessResult>("PUT", `/workspaces/${id}/harness`, { harness });
  }
}

class SessionsAPI {
  constructor(private client: LLMSafeSpaces) {}

  /**
   * Create a session. The workspace's BOUND harness serves the create;
   * on an unbound workspace this binds opencode, the non-interactive
   * default (owner ruling 2026-11-16: bind-once).
   */
  ensure(workspaceId: string) {
    return this.client.request<EnsureSessionResponse>("POST", `/workspaces/${workspaceId}/sessions/new`);
  }

  /**
   * Create a session with an explicit harness choice — the frontend
   * picker's submit on an UNBOUND workspace: the harness binds
   * atomically with the session (owner ruling 2026-11-16: bind-once).
   * On a bound workspace the harness must match or be empty (mismatch:
   * 409 harness_immutable).
   */
  ensureWithHarness(workspaceId: string, harness: string) {
    return this.client.request<EnsureSessionResponse>("POST", `/workspaces/${workspaceId}/sessions/new`, { harness });
  }
  /**
   * #1735: archived sessions are opt-in — excluded by default; pass
   * { includeArchived: true } to include them.
   */
  list(workspaceId: string, opts?: { includeArchived?: boolean }) {
    const query = opts?.includeArchived ? "?include_archived=true" : "";
    return this.client.request<SessionListItem[]>("GET", `/workspaces/${workspaceId}/sessions${query}`);
  }
  getActive(workspaceId: string) {
    return this.client.request<ActiveSessionsResponse>("GET", `/workspaces/${workspaceId}/sessions/active`);
  }
  rename(workspaceId: string, sessionId: string, title: string) {
    return this.client.request<void>("PUT", `/workspaces/${workspaceId}/sessions/${sessionId}/title`, { title });
  }
  /** Sends synchronously; returns the completed assistant Message (contract shape). */
  sendMessage(workspaceId: string, sessionId: string, content: string): Promise<Message> {
    return this.client.request<Message>(
      "POST",
      `/workspaces/${workspaceId}/sessions/${sessionId}/message`,
      { content, parts: [{ type: "text", text: content }] },
    );
  }
  /** Returns the session transcript in contract shape. */
  getHistory(workspaceId: string, sessionId: string): Promise<Message[]> {
    return this.client.request<Message[]>("GET", `/workspaces/${workspaceId}/sessions/${sessionId}/message`);
  }
  /**
   * Returns one page of session history with cursor pagination.
   * nextCursor is "" when the beginning of the session was reached
   * (no X-Next-Cursor response header).
   */
  async getHistoryPage(
    workspaceId: string,
    sessionId: string,
    opts?: { limit?: number; before?: string },
  ): Promise<{ messages: Message[]; nextCursor: string }> {
    const q = new URLSearchParams();
    if (opts?.limit && opts.limit > 0) q.set("limit", String(opts.limit));
    if (opts?.before) q.set("before", opts.before);
    const qs = q.toString();
    const path = `/workspaces/${workspaceId}/sessions/${sessionId}/message${qs ? `?${qs}` : ""}`;
    const { data, headers } = await this.client.requestWithHeaders<Message[]>("GET", path);
    return { messages: data ?? [], nextCursor: headers.get("X-Next-Cursor") ?? "" };
  }
  abort(workspaceId: string, sessionId: string) {
    return this.client.request<void>("POST", `/workspaces/${workspaceId}/sessions/${sessionId}/abort`);
  }
  /** Gets one session in contract shape (pkg/session Session). */
  get(workspaceId: string, sessionId: string): Promise<Session> {
    return this.client.request<Session>("GET", `/workspaces/${workspaceId}/sessions/${sessionId}`);
  }
  /**
   * Sends a prompt asynchronously into the delivery outbox (202) and
   * returns the accepted-entry receipt; the agent's reply arrives on the
   * workspace SSE stream. A retried clientMessageID answers 200 with the
   * ORIGINAL accepted entry (status "duplicate"). Optional `files`
   * (Epic 68) are upload-namespace paths — the API composes the v1
   * attachment manifest into the dispatched text.
   */
  sendPromptAsync(workspaceId: string, sessionId: string, message: string, files?: string[]): Promise<PromptAccepted> {
    const body: Record<string, unknown> = { parts: [{ type: "text", text: message }] };
    if (files && files.length > 0) body.files = files;
    return this.client.request<PromptAccepted>("POST", `/workspaces/${workspaceId}/sessions/${sessionId}/prompt`, body);
  }
  delete(workspaceId: string, sessionId: string) {
    return this.client.request<void>("DELETE", `/workspaces/${workspaceId}/sessions/${sessionId}`);
  }
  /** Enqueues a message for a busy session; optional `files` as in sendPromptAsync. */
  enqueue(workspaceId: string, sessionId: string, text: string, files?: string[]) {
    const body: Record<string, unknown> = { text };
    if (files && files.length > 0) body.files = files;
    return this.client.request<{ messageID: string }>("POST", `/workspaces/${workspaceId}/sessions/${sessionId}/queue`, body);
  }
  /**
   * @deprecated Under the V2 session-queue model (Epic 63), the queue is
   * inboard in opencode and this endpoint returns a best-effort shadow
   * derived from SSE events. Subscribe to the workspace SSE stream and
   * track `queue.update` events instead. Removed in next major.
   */
  listQueue(workspaceId: string, sessionId: string) {
    return this.client.request<{ messages: QueuedMessage[] }>("GET", `/workspaces/${workspaceId}/sessions/${sessionId}/queue`);
  }
  /**
   * @deprecated Under the V2 session-queue model (Epic 63), abort is
   * non-destructive and queued messages survive. This removes from the
   * best-effort shadow only; it does not revoke the durable input.
   * Removed in next major.
   */
  dismissQueued(workspaceId: string, sessionId: string, messageId: string) {
    return this.client.request<void>("DELETE", `/workspaces/${workspaceId}/sessions/${sessionId}/queue/${messageId}`);
  }
  markSeen(workspaceId: string, sessionId: string) {
    return this.client.request<void>("PUT", `/workspaces/${workspaceId}/sessions/${sessionId}/seen`);
  }
  /**
   * Archive or unarchive a session. Archived sessions are read-only:
   * chat sends are rejected with 409 session_archived, history stays
   * viewable, and unarchiving restores chat instantly. The agent-side
   * session is untouched.
   */
  setArchived(workspaceId: string, sessionId: string, archived: boolean) {
    return this.client.request<void>("PUT", `/workspaces/${workspaceId}/sessions/${sessionId}/archived`, {
      archived,
    });
  }
}

class AuthAPI {
  constructor(private client: LLMSafeSpaces) {}

  me() {
    return this.client.request<User>("GET", "/auth/me");
  }
  listApiKeys() {
    return this.client.request<APIKey[]>("GET", "/auth/api-keys");
  }
  createApiKey(name: string) {
    return this.client.request<APIKey>("POST", "/auth/api-keys", { name });
  }
  deleteApiKey(id: string) {
    return this.client.request<void>("DELETE", `/auth/api-keys/${id}`);
  }
}

class SecretsAPI {
  constructor(private client: LLMSafeSpaces) {}

  create(req: CreateSecretRequest) {
    return this.client.request<SecretResponse>("POST", "/secrets", req);
  }
  list() {
    // API wraps in {"secrets": [...]}
    return this.client.request<{ secrets: SecretResponse[] }>("GET", "/secrets")
      .then(r => (r as any)?.secrets ?? r as unknown as SecretResponse[]);
  }
  get(id: string) {
    return this.client.request<SecretResponse>("GET", `/secrets/${id}`);
  }
  update(id: string, value: string) {
    return this.client.request<void>("PUT", `/secrets/${id}`, { value });
  }
  delete(id: string) {
    return this.client.request<void>("DELETE", `/secrets/${id}`);
  }
  reveal(id: string, password: string) {
    return this.client.request<{ value: string }>("POST", `/secrets/${id}/reveal`, { password });
  }
  getAuditLog() {
    return this.client.request<{ entries: unknown[] }>("GET", "/secrets/audit");
  }
  getBindingsForSecret(id: string) {
    return this.client.request<{ workspaces: string[] }>("GET", `/secrets/${id}/bindings`);
  }
}

class TerminalAPI {
  constructor(private client: LLMSafeSpaces) {}

  getTicket(workspaceId: string) {
    return this.client.request<TerminalTicket>("POST", `/workspaces/${workspaceId}/terminal/ticket`);
  }
}

class UserSettingsAPI {
  constructor(private client: LLMSafeSpaces) {}

  get() {
    return this.client.request<{ settings: Record<string, unknown>; schemaVersion: number }>("GET", "/users/me/settings");
  }
  getSchema() {
    return this.client.request<{ settings: unknown[]; schemaVersion: number }>("GET", "/users/me/settings/schema");
  }
  set(key: string, value: unknown) {
    return this.client.request<{ key: string; value: unknown }>("PUT", `/users/me/settings/${key}`, { value });
  }
}

class AccountAPI {
  constructor(private client: LLMSafeSpaces) {}

}

class ProviderCredentialsAPI {
  constructor(private client: LLMSafeSpaces) {}

  create(req: CreateProviderCredentialRequest) {
    return this.client.request<ProviderCredential | { credential: ProviderCredential; bindWarning: string }>("POST", "/provider-credentials", req).then((data) => {
      if (data && typeof data === "object" && "credential" in data) {
        return (data as { credential: ProviderCredential }).credential;
      }
      return data as ProviderCredential;
    });
  }
  list() {
    return this.client.request<ProviderCredential[]>("GET", "/provider-credentials");
  }
  get(id: string) {
    return this.client.request<ProviderCredential>("GET", `/provider-credentials/${id}`);
  }
  delete(id: string) {
    return this.client.request<void>("DELETE", `/provider-credentials/${id}`);
  }
  probeModels(id: string) {
    return this.client.request<{ models: unknown[] }>("GET", `/provider-credentials/${id}/models`);
  }
  listBindings(id: string) {
    return this.client.request<{ workspaceIds: string[]; bindings: unknown[] }>("GET", `/provider-credentials/${id}/bindings`).then((data) => data.workspaceIds);
  }
  bind(credId: string, workspaceId: string) {
    return this.client.request<unknown>("POST", `/provider-credentials/${credId}/bind/${workspaceId}`);
  }
  unbind(credId: string, workspaceId: string) {
    return this.client.request<void>("DELETE", `/provider-credentials/${credId}/bind/${workspaceId}`);
  }
}

class AdminProviderCredentialsAPI {
  constructor(private client: LLMSafeSpaces) {}

  list() {
    return this.client.request<ProviderCredential[]>("GET", "/admin/provider-credentials");
  }
  create(req: CreateProviderCredentialRequest) {
    return this.client.request<ProviderCredential>("POST", "/admin/provider-credentials", req);
  }
  get(id: string) {
    return this.client.request<ProviderCredential>("GET", `/admin/provider-credentials/${id}`);
  }
  update(id: string, req: UpdateProviderCredentialRequest) {
    return this.client.request<ProviderCredential>("PUT", `/admin/provider-credentials/${id}`, req);
  }
  delete(id: string) {
    return this.client.request<void>("DELETE", `/admin/provider-credentials/${id}`);
  }
  probeModels(id: string) {
    return this.client.request<{ models: unknown[] }>("GET", `/admin/provider-credentials/${id}/models`);
  }
  createAutoApply(id: string, req: { targetType: string; targetId?: string; withinPriority?: number }) {
    return this.client.request<unknown>("POST", `/admin/provider-credentials/${id}/auto-apply`, req);
  }
  listAutoApply(id: string) {
    return this.client.request<unknown[]>("GET", `/admin/provider-credentials/${id}/auto-apply`);
  }
  deleteAutoApply(id: string, targetType: string, targetId: string) {
    return this.client.request<void>("DELETE", `/admin/provider-credentials/${id}/auto-apply/${targetType}/${targetId}`);
  }

  /**
   * Report the platform's Bedrock-via-IRSA configuration (follow-up to
   * #2444). Admin-only: GET /admin/bedrock/status. Read-only — enable
   * or disable Bedrock via the generic admin settings endpoint
   * (PUT /admin/settings/credentials.bedrockEnabled; not yet wrapped by
   * this SDK), not through this method.
   */
  bedrockStatus() {
    return this.client.request<BedrockStatus>("GET", "/admin/bedrock/status");
  }

  /**
   * List the Bedrock models an org could allow (the platform's real,
   * CDK/IAM-derived invokable set), and the org's current
   * allowed_models subset if one is configured. Org-admin:
   * GET /orgs/{orgId}/policies/bedrock-models. Read-only companion to
   * setOrgBedrockModels below.
   */
  bedrockCandidateModels(orgId: string) {
    return this.client.request<BedrockCandidateModels>("GET", `/orgs/${orgId}/policies/bedrock-models`);
  }

  /**
   * Set the org's Bedrock model subset through the existing, generic
   * org-policy PUT (allowed_models) — NOT a new write mechanism; this
   * is a thin, Bedrock-flavored convenience over that endpoint so the
   * two can never drift from each other by construction. `modelIds` is
   * the FULL desired allowed_models value (Bedrock IDs and any other
   * provider's model IDs the org allows) — it replaces the existing
   * value, it does not merge with it. A Bedrock-shaped ID outside the
   * platform's real, CDK/IAM-derived invokable set is rejected
   * server-side (the promise rejects). Org-admin, Business+ plan:
   * PUT /orgs/{orgId}/policies/allowed_models.
   */
  setOrgBedrockModels(orgId: string, modelIds: string[]) {
    return this.client.request<{ status: string }>("PUT", `/orgs/${orgId}/policies/allowed_models`, modelIds);
  }
}

class UsageAPI {
  constructor(private client: LLMSafeSpaces) {}
  get() { return this.client.request<Record<string, unknown>>("GET", "/usage"); }
  getWorkspace(workspaceId: string) { return this.client.request<Record<string, unknown>>("GET", `/usage/workspaces/${workspaceId}`); }
  getQuota() { return this.client.request<Record<string, unknown>>("GET", "/usage/quota"); }
}

/**
 * Agent question/permission requests — the whole surface speaks the
 * platform contract shape (InputRequest, #1302): typed list returns,
 * the late-answer 202 body on replies, and the inbox dismiss exit (#1313).
 */

/**
 * Live-vs-late classification for input replies: only the outbox's
 * accepted-entry body (status "queued") is a late answer, and status
 * "already_answered" is a duplicate reply that queued nothing. A live
 * answer is bodyless per the published contract — and if a server ever
 * answers 200 with any other body, it must still classify as live (r1
 * review).
 */
function lateAnswerOnly(late: InboxLateAnswerAccepted | undefined): InboxLateAnswerAccepted | undefined {
  return late?.status === "queued" || late?.status === "already_answered" ? late : undefined;
}

class InputRequestsAPI {
  constructor(private client: LLMSafeSpaces) {}

  /** Pending questions as contract InputRequest values (kind=question). */
  listQuestions(workspaceId: string) { return this.client.request<InputRequest[]>("GET", `/workspaces/${workspaceId}/question`); }

  /**
   * Answers a live question. When the ask is no longer live but its
   * unanswered-question inbox record is pending (#1313), the server
   * accepts the answer as a late answer through the delivery outbox
   * (202) and the resolved value carries the outbox entry; a live
   * answer (200) resolves to undefined. A duplicate reply to an
   * already-answered ask resolves to status "already_answered" (200,
   * nothing queued).
   */
  replyQuestion(workspaceId: string, requestId: string, answers: string[][]) {
    return this.client.request<InboxLateAnswerAccepted | undefined>("POST", `/workspaces/${workspaceId}/question/${requestId}/reply`, { answers }).then(lateAnswerOnly);
  }

  /** Rejects (dismisses) a pending question. */
  rejectQuestion(workspaceId: string, requestId: string) { return this.client.request<void>("POST", `/workspaces/${workspaceId}/question/${requestId}/reject`); }

  /** Pending permissions as contract InputRequest values (kind=permission). */
  listPermissions(workspaceId: string) { return this.client.request<InputRequest[]>("GET", `/workspaces/${workspaceId}/permission`); }

  /**
   * Answers a live permission with the reply vocabulary
   * ("once" | "always" | "reject") and an optional message. A late
   * decision (ask no longer live, inbox record pending) resolves to the
   * 202 outbox entry; a live answer (200) resolves to undefined; a
   * duplicate resolves to status "already_answered".
   */
  replyPermission(workspaceId: string, requestId: string, reply: "once" | "always" | "reject", message?: string) {
    const body: Record<string, unknown> = { reply };
    if (message !== undefined && message !== "") body.message = message;
    return this.client.request<InboxLateAnswerAccepted | undefined>("POST", `/workspaces/${workspaceId}/permission/${requestId}/reply`, body).then(lateAnswerOnly);
  }

  /**
   * Dismisses an unanswered-question inbox record (#1313): the record
   * becomes dismissed; a still-live ask is rejected first server-side.
   */
  dismissInboxRecord(workspaceId: string, sessionId: string, requestId: string) { return this.client.request<void>("DELETE", `/workspaces/${workspaceId}/sessions/${sessionId}/inbox/${requestId}`); }

  /** Triggers an input-snapshot flight (202; events arrive on the event streams). */
  requestInputSnapshot(workspaceId: string) { return this.client.request<void>("POST", `/workspaces/${workspaceId}/input-snapshot`); }
}

class ProbeAPI {
  constructor(private client: LLMSafeSpaces) {}
  probeModels(apiKey: string, baseURL: string) { return this.client.request<{ models: unknown[] }>("POST", "/probe-models", { apiKey, baseURL }); }
}



class PromptsAPI {
  constructor(private client: LLMSafeSpaces) {}

  getPlatform() {
    return this.client.request<{ prompt: string }>("GET", "/admin/prompt");
  }

  setPlatform(prompt: string) {
    return this.client.request<void>("PUT", "/admin/prompt", { prompt });
  }

  getOrg(orgId: string) {
    return this.client.request<{ prompt: string; allowUserPrompt: boolean }>("GET", `/orgs/${orgId}/prompt`);
  }

  setOrg(orgId: string, body: { prompt?: string; allowUserPrompt?: boolean }) {
    return this.client.request<void>("PUT", `/orgs/${orgId}/prompt`, body);
  }

  getWorkspace(workspaceId: string) {
    return this.client.request<{ prompt: string }>("GET", `/workspaces/${workspaceId}/prompt`);
  }

  setWorkspace(workspaceId: string, prompt: string) {
    return this.client.request<void>("PUT", `/workspaces/${workspaceId}/prompt`, { prompt });
  }
}

class AgentRolesAPI {
  constructor(private client: LLMSafeSpaces) {}

  listPlatform() {
    return this.client.request<unknown[]>("GET", "/admin/agent-roles");
  }

  createPlatform(body: Record<string, unknown>) {
    return this.client.request<unknown>("POST", "/admin/agent-roles", body);
  }

  getPlatform(roleId: string) {
    return this.client.request<unknown>("GET", `/admin/agent-roles/${roleId}`);
  }

  updatePlatform(roleId: string, body: Record<string, unknown>) {
    return this.client.request<unknown>("PUT", `/admin/agent-roles/${roleId}`, body);
  }

  deletePlatform(roleId: string) {
    return this.client.request<void>("DELETE", `/admin/agent-roles/${roleId}`);
  }

  listOrg(orgId: string) {
    return this.client.request<unknown[]>("GET", `/orgs/${orgId}/agent-roles`);
  }

  createOrg(orgId: string, body: Record<string, unknown>) {
    return this.client.request<unknown>("POST", `/orgs/${orgId}/agent-roles`, body);
  }

  getOrg(orgId: string, roleId: string) {
    return this.client.request<unknown>("GET", `/orgs/${orgId}/agent-roles/${roleId}`);
  }

  updateOrg(orgId: string, roleId: string, body: Record<string, unknown>) {
    return this.client.request<unknown>("PUT", `/orgs/${orgId}/agent-roles/${roleId}`, body);
  }

  deleteOrg(orgId: string, roleId: string) {
    return this.client.request<void>("DELETE", `/orgs/${orgId}/agent-roles/${roleId}`);
  }

  getWorkspaceRole(workspaceId: string) {
    return this.client.request<unknown | null>("GET", `/workspaces/${workspaceId}/agent-role`);
  }

  setWorkspaceRole(workspaceId: string, roleId: string) {
    return this.client.request<void>("PUT", `/workspaces/${workspaceId}/agent-role`, { roleId });
  }

  clearWorkspaceRole(workspaceId: string) {
    return this.client.request<void>("DELETE", `/workspaces/${workspaceId}/agent-role`);
  }

  getEffectiveWorkspaceRole(workspaceId: string) {
    return this.client.request<unknown>("GET", `/workspaces/${workspaceId}/effective-agent-role`);
  }
}

// ─── Epic 64: Workflows + Triggers ────────────────────────────────────────────

export interface WorkflowResponse {
  id: string;
  ownerType: string;
  name: string;
  slug: string;
  description: string;
  specYaml: string;
  status: string;
  createdAt: string;
  updatedAt: string;
}

export interface WorkflowRunResponse {
  id: string;
  workflowId: string;
  status: string;
  errorCode?: string;
  input?: unknown;
  output?: unknown;
  startedAt?: string;
  finishedAt?: string;
  createdAt: string;
}

/**
 * The #1812 inline gate script — INLINE SOURCE, never a path.
 *
 * The handler defines `handler(input) -> {proceed: boolean, vars:
 * {[key: string]: string}}` and runs in the routine's target workspace
 * before every fire's LLM call (input = the fire envelope):
 * - `proceed: false` exits the fire with NO LLM call;
 * - `proceed: true` fires the prompt with vars substituted jinja-style
 *   (`{{key}}`; unmatched tokens stay literal) and ALL vars appended as
 *   trailing `[trigger script vars]` metadata;
 * - any failure (runtime error, unparseable output, schema-violating
 *   return) fails CLOSED: failed fire, named error in the audit, no LLM
 *   call;
 * - a script trigger with NO prompt never calls the LLM at all.
 *
 * Routine targets only — rejected (400) alongside workflowId.
 *
 * Worked example — nightly digest, LLM called only when work
 * accumulated:
 *
 * ```ts
 * await client.triggers.create({
 *   name: "nightly-digest",
 *   sourceType: "cron",
 *   sourceConfig: { expr: "0 2 * * *", tz: "UTC" },
 *   workspaceId: wsId,
 *   prompt: "Summarize the {{count}} new items.",
 *   script: {
 *     language: "python",
 *     handler: 'def handler(input):\n    n = count_open_items()\n    return {"proceed": n > 0, "vars": {"count": str(n)}}\n',
 *   },
 * });
 * // proceed=false → fire skipped, no model call
 * // proceed=true  → prompt fires with {{count}} substituted + all
 * //                 vars appended as trailing metadata
 * ```
 */
export interface TriggerScript {
  /** Runtime: "python" or "node" (the workflow script-node runtimes). */
  language: "python" | "node";
  /** The inline handler source (≤ 64 KiB), not a path. */
  handler: string;
}

export interface TriggerResponse {
  id: string;
  name: string;
  enabled: boolean;
  sourceType: string;
  sourceConfig: unknown;
  workspaceId?: string;
  workflowId?: string;
  /**
   * Read-time dangling-target signal (absent unless true): the target
   * workflow of this workflow-mode trigger was deleted — the workflowId
   * reference was cleared by the delete, so the entry shows no target
   * and no routine payload. It looks normal, but every fire fails — a
   * webhook delivery answers 410 Gone, a cron/schedule fire mints a
   * failed trigger_has_no_target fire row; delete or retarget it.
   */
  workflowDeleted?: boolean;
  prompt?: string;
  agent?: string;
  /** Inline gate script — see {@link TriggerScript}. Absent = none. */
  script?: TriggerScript;
  scriptPath?: string;
  scriptArgs?: string[];
  scriptEnv?: unknown;
  memoryMode?: string;
  captureMode?: string;
  preserveSession?: string;
  consecutiveFailures: number;
  autoDisableAfter: number;
  lastFiredAt?: string;
  nextFireAt?: string;
}

class WorkflowsAPI {
  constructor(private readonly client: LLMSafeSpaces) {}

  list() {
    return this.client.request<{ workflows: WorkflowResponse[] }>("GET", "/me/workflows");
  }

  get(id: string) {
    return this.client.request<WorkflowResponse>("GET", `/me/workflows/${id}`);
  }

  create(req: { name: string; specYaml: string; status?: string }) {
    return this.client.request<WorkflowResponse>("POST", "/me/workflows", req);
  }

  update(id: string, req: { name?: string; status?: string; specYaml?: string }) {
    return this.client.request<WorkflowResponse>("PUT", `/me/workflows/${id}`, req);
  }

  delete(id: string) {
    return this.client.request<void>("DELETE", `/me/workflows/${id}`);
  }

  run(id: string, input?: unknown, workspaceId?: string) {
    return this.client.request<WorkflowRunResponse>("POST", `/me/workflows/${id}/runs`, { input, workspaceId });
  }

  getRun(runId: string) {
    return this.client.request<WorkflowRunResponse>("GET", `/me/runs/${runId}`);
  }

  cancelRun(runId: string) {
    return this.client.request<void>("POST", `/me/runs/${runId}/cancel`);
  }
}


/** Sprint Board, formerly Task Board (design 0067, #1699): user-level manager surface.
 * Prose says "story" (owner ruling 2026-10-30); the wire/API term stays "task". */
class BoardAPI {
  constructor(private readonly client: LLMSafeSpaces) {}

  listProjects() {
    return this.client.request<{ projects: BoardProject[] }>("GET", "/me/projects");
  }

  createProject(req: BoardProjectCreateRequest) {
    return this.client.request<BoardProject>("POST", "/me/projects", req);
  }

  getProject(id: string) {
    return this.client.request<BoardProject>("GET", `/me/projects/${id}`);
  }

  updateProject(id: string, req: BoardProjectUpdateRequest) {
    return this.client.request<BoardProject>("PATCH", `/me/projects/${id}`, req);
  }

  archiveProject(id: string, req: BoardRequestIdOnly = {}) {
    return this.client.request<BoardProject>("POST", `/me/projects/${id}/archive`, req);
  }

  unarchiveProject(id: string, req: BoardRequestIdOnly = {}) {
    return this.client.request<BoardProject>("POST", `/me/projects/${id}/unarchive`, req);
  }

  listProjectTasks(projectId: string, stage?: string, opts?: { failed?: boolean }) {
    const params = new URLSearchParams();
    if (stage) params.set("stage", stage);
    if (opts?.failed !== undefined) params.set("failed", String(opts.failed));
    const q = params.toString();
    return this.client.request<{ tasks: BoardTask[] }>("GET", `/me/projects/${projectId}/tasks${q ? `?${q}` : ""}`);
  }

  createEpic(projectId: string, req: BoardEpicCreateRequest) {
    return this.client.request<BoardEpic>("POST", `/me/projects/${projectId}/epics`, req);
  }

  getEpic(id: string) {
    return this.client.request<BoardEpic>("GET", `/me/epics/${id}`);
  }

  updateEpic(id: string, req: BoardEpicUpdateRequest) {
    return this.client.request<BoardEpic>("PATCH", `/me/epics/${id}`, req);
  }

  activateEpic(id: string, req: BoardEpicActivateRequest = {}) {
    return this.client.request<BoardEpicActivateResponse>("POST", `/me/epics/${id}/activate`, req);
  }

  pauseEpic(id: string, req: BoardRequestIdOnly = {}) {
    return this.client.request<BoardEpic>("POST", `/me/epics/${id}/pause`, req);
  }

  archiveEpic(id: string, req: BoardRequestIdOnly = {}) {
    return this.client.request<BoardEpic>("POST", `/me/epics/${id}/archive`, req);
  }

  unarchiveEpic(id: string, req: BoardRequestIdOnly = {}) {
    return this.client.request<BoardEpic>("POST", `/me/epics/${id}/unarchive`, req);
  }

  deleteEpic(id: string, force = false) {
    return this.client.request<BoardDeleteResult>("DELETE", `/me/epics/${id}${force ? "?force=true" : ""}`);
  }

  pauseProject(id: string, req: BoardLifecycleRequest = {}) {
    return this.client.request<BoardProject>("POST", `/me/projects/${id}/pause`, req);
  }

  resumeProject(id: string, req: BoardLifecycleRequest = {}) {
    return this.client.request<BoardProject>("POST", `/me/projects/${id}/resume`, req);
  }

  /**
   * #2309 (design 0078 §4, the #1747 amendment): adopt an ORPHANED
   * project (source workspace deleted) into a live workspace you own —
   * the ONE legal workspace-retarget path. A live or suspended source
   * refuses (403 workspace_binding); a live claim refuses (409
   * claim_live); the write is transactional, audited, and idempotent
   * by requestId.
   */
  adoptProject(id: string, req: BoardProjectAdoptRequest) {
    return this.client.request<BoardProject>("POST", `/me/projects/${id}/adopt`, req);
  }

  importPlan(projectId: string, req: BoardPlanRequest) {
    return this.client.request<BoardImportResult>("POST", `/me/projects/${projectId}/import-plan`, req);
  }

  createTask(epicId: string, req: BoardTaskCreateRequest) {
    return this.client.request<BoardTask>("POST", `/me/epics/${epicId}/tasks`, req);
  }

  getTask(id: string) {
    return this.client.request<BoardTask>("GET", `/me/tasks/${id}`);
  }

  updateTask(id: string, req: BoardTaskUpdateRequest) {
    return this.client.request<BoardTask>("PATCH", `/me/tasks/${id}`, req);
  }

  moveStage(id: string, req: BoardMoveStageRequest) {
    return this.client.request<BoardTask>("POST", `/me/tasks/${id}/move-stage`, req);
  }

  startTask(id: string, req: BoardLifecycleRequest = {}) {
    return this.client.request<BoardClaim>("POST", `/me/tasks/${id}/start`, req);
  }

  deleteTask(id: string, reconnect = false) {
    return this.client.request<BoardDeleteResult>("DELETE", `/me/tasks/${id}${reconnect ? "?reconnect=true" : ""}`);
  }

  pauseTask(id: string, req: BoardLifecycleRequest = {}) {
    return this.client.request<BoardTask>("POST", `/me/tasks/${id}/pause`, req);
  }

  resumeTask(id: string, req: BoardLifecycleRequest = {}) {
    return this.client.request<BoardTask>("POST", `/me/tasks/${id}/resume`, req);
  }

  addDependency(id: string, req: BoardDependencyRequest) {
    return this.client.request<BoardDependencyMutation>("POST", `/me/tasks/${id}/dependencies`, req);
  }

  removeDependency(id: string, dependsOn: string, requestId?: string) {
    const q = requestId ? `?requestId=${encodeURIComponent(requestId)}` : "";
    return this.client.request<BoardDependencyMutation>("DELETE", `/me/tasks/${id}/dependencies/${dependsOn}${q}`);
  }

  listBoardEpics(projectId: string) {
    return this.client.request<{ epics: BoardEpic[] }>("GET", `/me/projects/${projectId}/epics`);
  }

  searchBoard(q: string, filters: BoardSearchFilters = {}) {
    const params = new URLSearchParams({ q });
    if (filters.project) params.set("project", filters.project);
    if (filters.epic) params.set("epic", filters.epic);
    if (filters.stage) params.set("stage", filters.stage);
    for (const tag of filters.tags ?? []) params.append("tag", tag);
    return this.client.request<BoardSearchResult>("GET", `/me/board/search?${params.toString()}`);
  }

  getBoardHealth() {
    return this.client.request<BoardHealth>("GET", "/me/board/health");
  }
}

class TriggersAPI {
  constructor(private readonly client: LLMSafeSpaces) {}

  list() {
    return this.client.request<{ triggers: TriggerResponse[] }>("GET", "/me/triggers");
  }

  create(req: {
    name: string;
    sourceType: string;
    sourceConfig: unknown;
    workspaceId?: string;
    workflowId?: string;
    prompt?: string;
    agent?: string;
    /**
     * Inline gate script (#1812) — see {@link TriggerScript} for the
     * {proceed, vars} gate semantics (proceed=false exits with no LLM
     * call; true substitutes {{key}} tokens + appends all vars as
     * trailing metadata; failures fail closed). Routine mode only.
     */
    script?: TriggerScript;
    scriptPath?: string;
    scriptArgs?: string[];
    scriptEnv?: unknown;
    memoryMode?: string;
    captureMode?: string;
    preserveSession?: string;
  }) {
    return this.client.request<TriggerResponse>("POST", "/me/triggers", req);
  }

  update(
    id: string,
    req: {
      enabled?: boolean;
      autoDisableAfter?: number;
      /**
       * Patch the inline gate script (#1812): an omitted key keeps the
       * stored script, `null` clears it back to no-script, an object
       * replaces it. See {@link TriggerScript}.
       */
      script?: TriggerScript | null;
    },
  ) {
    return this.client.request<TriggerResponse>("PUT", `/me/triggers/${id}`, req);
  }

  delete(id: string) {
    return this.client.request<void>("DELETE", `/me/triggers/${id}`);
  }
}

/** MCP servers owned by the caller (/me/mcp-servers, Epic 53). */
class McpServersAPI {
  constructor(private readonly client: LLMSafeSpaces) {}

  list() {
    return this.client
      .request<{ servers?: McpServer[] } | McpServer[]>("GET", "/me/mcp-servers")
      .then((r) => (Array.isArray(r) ? r : (r.servers ?? [])));
  }
  get(id: string) {
    return this.client.request<McpServer>("GET", `/me/mcp-servers/${id}`);
  }
  create(req: CreateMcpServerRequest) {
    return this.client.request<McpServer>("POST", "/me/mcp-servers", req);
  }
  update(id: string, req: UpdateMcpServerRequest) {
    return this.client.request<McpServer>("PUT", `/me/mcp-servers/${id}`, req);
  }
  delete(id: string) {
    return this.client.request<void>("DELETE", `/me/mcp-servers/${id}`);
  }
  bind(id: string, workspaceId: string) {
    return this.client.request<void>("POST", `/me/mcp-servers/${id}/bindings`, { workspaceId });
  }
  unbind(id: string, workspaceId: string) {
    return this.client.request<void>("DELETE", `/me/mcp-servers/${id}/bindings/${workspaceId}`);
  }
  createAutoApply(id: string, targetType: string, targetId?: string) {
    return this.client.request<void>("POST", `/me/mcp-servers/${id}/auto-apply`, { targetType, targetId });
  }
  listAutoApply(id: string) {
    return this.client
      .request<{ rules?: McpAutoApplyRule[] } | McpAutoApplyRule[]>("GET", `/me/mcp-servers/${id}/auto-apply`)
      .then((r) => (Array.isArray(r) ? r : (r.rules ?? [])));
  }
}

/** The caller's saved prompts (/me/prompts, #1499). */
class UserPromptsAPI {
  constructor(private readonly client: LLMSafeSpaces) {}

  list() {
    return this.client
      .request<{ prompts?: UserPrompt[] } | UserPrompt[]>("GET", "/me/prompts")
      .then((r) => (Array.isArray(r) ? r : (r.prompts ?? [])));
  }
  create(req: CreateUserPromptRequest) {
    return this.client.request<{ prompt: UserPrompt }>("POST", "/me/prompts", req).then((r) => r.prompt);
  }
  update(id: string, req: UpdateUserPromptRequest) {
    return this.client.request<{ prompt: UserPrompt }>("PUT", `/me/prompts/${id}`, req).then((r) => r.prompt);
  }
  delete(id: string) {
    return this.client.request<void>("DELETE", `/me/prompts/${id}`);
  }
}

/** Platform MCP servers (/admin/mcp-servers; admin scope). */
class AdminMcpServersAPI {
  constructor(private readonly client: LLMSafeSpaces) {}

  list() {
    return this.client
      .request<{ servers?: McpServer[] } | McpServer[]>("GET", "/admin/mcp-servers")
      .then((r) => (Array.isArray(r) ? r : (r.servers ?? [])));
  }
  get(id: string) {
    return this.client.request<McpServer>("GET", `/admin/mcp-servers/${id}`);
  }
  create(req: CreateMcpServerRequest) {
    return this.client.request<McpServer>("POST", "/admin/mcp-servers", req);
  }
  update(id: string, req: UpdateMcpServerRequest) {
    return this.client.request<McpServer>("PUT", `/admin/mcp-servers/${id}`, req);
  }
  delete(id: string) {
    return this.client.request<void>("DELETE", `/admin/mcp-servers/${id}`);
  }
  bind(id: string, workspaceId: string) {
    return this.client.request<void>("POST", `/admin/mcp-servers/${id}/bindings`, { workspaceId });
  }
  unbind(id: string, workspaceId: string) {
    return this.client.request<void>("DELETE", `/admin/mcp-servers/${id}/bindings/${workspaceId}`);
  }
  createAutoApply(id: string, targetType: string, targetId?: string) {
    return this.client.request<void>("POST", `/admin/mcp-servers/${id}/auto-apply`, { targetType, targetId });
  }
  listAutoApply(id: string) {
    return this.client
      .request<{ rules?: McpAutoApplyRule[] } | McpAutoApplyRule[]>("GET", `/admin/mcp-servers/${id}/auto-apply`)
      .then((r) => (Array.isArray(r) ? r : (r.rules ?? [])));
  }
  /** targetId omitted → removes every rule of the targetType. */
  deleteAutoApply(id: string, targetType: string, targetId?: string) {
    const suffix = targetId ? `/${targetId}` : "";
    return this.client.request<void>("DELETE", `/admin/mcp-servers/${id}/auto-apply/${targetType}${suffix}`);
  }
}

/** Organization MCP servers (/orgs/{orgId}/mcp-servers; org-admin scope). */
class OrgMcpServersAPI {
  constructor(private readonly client: LLMSafeSpaces) {}

  list(orgId: string) {
    return this.client
      .request<{ servers?: McpServer[] } | McpServer[]>("GET", `/orgs/${orgId}/mcp-servers`)
      .then((r) => (Array.isArray(r) ? r : (r.servers ?? [])));
  }
  get(orgId: string, id: string) {
    return this.client.request<McpServer>("GET", `/orgs/${orgId}/mcp-servers/${id}`);
  }
  create(orgId: string, req: CreateMcpServerRequest) {
    return this.client.request<McpServer>("POST", `/orgs/${orgId}/mcp-servers`, req);
  }
  update(orgId: string, id: string, req: UpdateMcpServerRequest) {
    return this.client.request<McpServer>("PUT", `/orgs/${orgId}/mcp-servers/${id}`, req);
  }
  delete(orgId: string, id: string) {
    return this.client.request<void>("DELETE", `/orgs/${orgId}/mcp-servers/${id}`);
  }
  bind(orgId: string, id: string, workspaceId: string) {
    return this.client.request<void>("POST", `/orgs/${orgId}/mcp-servers/${id}/bindings`, { workspaceId });
  }
  unbind(orgId: string, id: string, workspaceId: string) {
    return this.client.request<void>("DELETE", `/orgs/${orgId}/mcp-servers/${id}/bindings/${workspaceId}`);
  }
  createAutoApply(orgId: string, id: string, targetType: string, targetId?: string) {
    return this.client.request<void>("POST", `/orgs/${orgId}/mcp-servers/${id}/auto-apply`, { targetType, targetId });
  }
  listAutoApply(orgId: string, id: string) {
    return this.client
      .request<{ rules?: McpAutoApplyRule[] } | McpAutoApplyRule[]>("GET", `/orgs/${orgId}/mcp-servers/${id}/auto-apply`)
      .then((r) => (Array.isArray(r) ? r : (r.rules ?? [])));
  }
}
