import { ApiClientError } from "../../api/client";
import { extractAgentErrorMessage, extractAgentErrorRef } from "../../api/agentErrorRef";
import { isSessionGoneError } from "../../hooks/useMessageHistory";

interface ChatHistoryErrorBannerProps {
  error: unknown;
  onRetry: () => void;
}

/**
 * ChatHistoryErrorBanner (LLMSafeSpaces#490) — inline diagnostic banner
 * shown when the message-history query fails. Replaces the pre-#490
 * silent-empty-chat state that made session-history failures
 * indistinguishable from "no messages yet."
 *
 * Design decisions:
 *   - Inline banner (not toast) — a user staring at a blank chat needs
 *     the error visible in the chat area, not dismissed in a corner.
 *   - Retry action — the underlying react-query hook supports refetch;
 *     wire it here so the user can self-service the transient case
 *     (pod-restart, rate-limit, etc.) without a page reload.
 *   - Agent ref — pulled from the API error body via
 *     extractAgentErrorRef, shown in a `<details>` block. Not front-and-
 *     center (users don't need it) but discoverable for operators
 *     debugging their own or a support-ticketed session.
 *   - Visual language reused from the sibling chatError + streamTimedOut
 *     banners in ChatPage.tsx:971-982 (destructive/10 background,
 *     destructive/50 border, text-destructive foreground).
 *
 * The companion server-side observability (#488) records the same ref
 * as a metric label + log line. An operator debugging an incident goes:
 * user reports "chat blank" → operator opens the DevTools banner →
 * copies the ref → greps agent logs by that ref → stack trace.
 *
 * Message extraction hierarchy (verified against the API-authored
 * shapes; the API authors every error body on the message routes since
 * #828/#1302 — #1303):
 *   1. `extractAgentErrorMessage(body)` — the top-level allowlisted
 *      `message` the API promotes via EnrichChatErrorBody on the
 *      POST-prompt path, and the API's own structured `message`
 *      (e.g. the 507 disk-full body from proxy_handlers.go).
 *   2. `body.error` — the API's own error responses (e.g. the GET
 *      history 502 "failed to fetch history" and the 503
 *      "workspace not ready" from proxy_adapter_crosscutting.go).
 *   3. `err.message` from the Error base class — network-layer failures
 *      where there is no body at all (fetch threw). Note: for an
 *      ApiClientError this equals `body.error` because the constructor
 *      does `super(body.error)`; when `body.error` is `undefined` the
 *      Error constructor produces `err.message = ""` (empty string).
 *      We treat empty as absent via truthy-check (`error.message && ...`).
 *      The `!== "undefined"` clause is defense-in-depth against a
 *      hypothetical stricter subclass that stringifies undefined.
 *   4. Placeholder "Unknown error" — pathological case where nothing
 *      is available.
 */
export function ChatHistoryErrorBanner({
  error,
  onRetry,
}: ChatHistoryErrorBannerProps) {
  const status = error instanceof ApiClientError ? error.status : undefined;
  const ref = error instanceof ApiClientError ? extractAgentErrorRef(error.body) : undefined;

  // #1340: the typed gone-state — the agent reports the session deleted
  // and the API reaped the stale index row. Terminal (no Retry) and
  // visually distinct from a fetch failure: never a generic banner.
  if (isSessionGoneError(error)) {
    const human =
      typeof (error as ApiClientError).body?.error === "string" && (error as ApiClientError).body.error.length > 0
        ? (error as ApiClientError).body.error
        : "This session no longer exists.";
    return (
      <div
        role="alert"
        data-testid="session-gone-banner"
        className="flex flex-col gap-2 border-b border-muted-foreground/25 bg-muted/30 px-4 py-3 text-sm text-muted-foreground"
      >
        <div className="flex items-center gap-2">
          <span className="font-medium">Session no longer exists</span>
        </div>
        <p className="text-xs">{human}</p>
      </div>
    );
  }

  let message: string = "Unknown error";
  const body = error instanceof ApiClientError ? error.body : undefined;
  const reason = error instanceof ApiClientError ? error.body?.reason : undefined;
  // #2446: the API's 503 readiness body carries the phase + retryAfter
  // ({"error":"workspace not ready","phase","retryAfter"} —
  // proxy_adapter_crosscutting.go:59). Pre-fix the banner discarded both
  // (it keyed only on `reason`, a field NO producer emits on these
  // routes) and rendered the destructive generic arm — the readiness
  // truth never reached the user. The workspace-not-ready shape is a
  // RECOVERING state (the pod is booting/refreshing), so it takes the
  // yellow arm with the phase rendered verbatim and the API's own
  // retry hint.
  const notReadyPhase =
    status === 503 && typeof body?.phase === "string" && body.phase.length > 0 && body.phase !== "Active"
      ? body.phase
      : undefined;
  const retryAfter = body?.retryAfter;
  const isRecovering =
    (status === 503 && (reason === "agent_unreachable" || reason === "agent_restarting")) ||
    notReadyPhase !== undefined;

  if (error instanceof ApiClientError) {
    // Prefer the API's structured `message` field (e.g. the 507
    // disk-full body) when present; absent on the {error}-only bodies.
    if (typeof error.body?.message === "string" && error.body.message.length > 0) {
      message = error.body.message;
    } else {
      message =
        extractAgentErrorMessage(error.body) ??
        (typeof error.body?.error === "string" && error.body.error.length > 0
          ? error.body.error
          : error.message && error.message !== "undefined"
            ? error.message
            : "Unknown error");
    }
  } else if (error instanceof Error && error.message) {
    message = error.message;
  }

  return (
    <div
      role="alert"
      className={`flex flex-col gap-2 border-b px-4 py-3 text-sm ${
        isRecovering
          ? "border-yellow-300/50 bg-yellow-50 text-yellow-800 dark:border-yellow-800/50 dark:bg-yellow-950 dark:text-yellow-200"
          : "border-destructive/50 bg-destructive/10 text-destructive"
      }`}
    >
      <div className="flex items-center justify-between gap-2">
        <span className="font-medium">
          {notReadyPhase
            ? `Workspace is ${notReadyPhase.toLowerCase()} — not ready yet`
            : isRecovering
              ? "Reconnecting…"
              : "Chat history unavailable"}
        </span>
        <button
          type="button"
          onClick={onRetry}
          className="underline hover:no-underline"
        >
          Retry
        </button>
      </div>
      {notReadyPhase && (
        <p className="text-xs" data-testid="workspace-readiness-phase" data-phase={notReadyPhase}>
          {notReadyPhase}
          {typeof retryAfter === "number" && retryAfter > 0 ? ` — retry in ${retryAfter}s` : ""}
        </p>
      )}
      <details className="text-xs">
        <summary className="cursor-pointer">Details</summary>
        <div className="mt-1 space-y-0.5 font-mono">
          {status !== undefined && <div>HTTP {status}</div>}
          {notReadyPhase && <div>Phase: {notReadyPhase}</div>}
          {typeof retryAfter === "number" && retryAfter > 0 && <div>Retry-After: {retryAfter}s</div>}
          {reason && <div>Reason: {reason}</div>}
          <div>{message}</div>
          {ref && <div>Ref: {ref}</div>}
        </div>
      </details>
    </div>
  );
}
