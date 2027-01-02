/** Base error for all LLMSafeSpaces API errors. */
export class LLMSafeSpacesError extends Error {
  constructor(
    message: string,
    public readonly status: number,
    public readonly code?: string,
    /**
     * The full decoded JSON error body, when the server sent one and it
     * parsed. Most call sites only need `message`; this exists so a
     * richer error body (e.g. PUT /orgs/{id}/policies/allowed_models
     * rejecting a Bedrock model ID: the body also carries `rejected`
     * and `invokableModels`) isn't silently dropped on the generic
     * error path just because this base class doesn't have a named
     * field for every possible extra key every endpoint might add.
     */
    public readonly body?: unknown,
  ) {
    super(message);
    this.name = "LLMSafeSpacesError";
  }
}

export class AuthError extends LLMSafeSpacesError {
  constructor(message: string, status: number = 401) {
    super(message, status, "AUTH_ERROR");
    this.name = "AuthError";
  }
}

export class NotFoundError extends LLMSafeSpacesError {
  constructor(message: string) {
    super(message, 404, "NOT_FOUND");
    this.name = "NotFoundError";
  }
}

export class ConflictError extends LLMSafeSpacesError {
  /** Current workspace phase, when the 409 body carries one (upload phase gate, Epic 68 D5). */
  public phase?: string;

  constructor(message: string) {
    super(message, 409, "CONFLICT");
    this.name = "ConflictError";
  }
}

export class TimeoutError extends LLMSafeSpacesError {
  constructor(message: string = "Request timed out — the prompt may still be processing") {
    super(message, 0, "TIMEOUT");
    this.name = "TimeoutError";
  }
}

export class RateLimitError extends LLMSafeSpacesError {
  constructor(message: string = "Rate limit exceeded") {
    super(message, 429, "RATE_LIMIT");
    this.name = "RateLimitError";
  }
}

export class ServiceUnavailableError extends LLMSafeSpacesError {
  /**
   * The workspace exists but cannot service requests (503). The `reason`
   * field distinguishes the cause:
   * - "not_ready" — workspace is booting or resuming
   * - "agent_unreachable" — the agent process hung or crashed
   * - "agent_restarting" — the agent is being restarted by the health
   *   watchdog or a credential reload
   *
   * Retry after `retryAfter` seconds (defaults to 10).
   */
  public readonly reason?: string;
  public readonly retryAfter?: number;

  constructor(
    message: string = "Service temporarily unavailable",
    reason?: string,
    retryAfter?: number,
  ) {
    super(message, 503, "SERVICE_UNAVAILABLE");
    this.name = "ServiceUnavailableError";
    this.reason = reason;
    this.retryAfter = retryAfter;
  }
}
