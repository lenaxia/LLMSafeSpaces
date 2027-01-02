import { ApiClientError } from "../../api/client";

// StopOutcome is what the last Stop press came to (tsk-basic-abbey-rambles):
// every outcome is shown — a failed stop must never look like a dead button.
export type StopOutcome =
  | { kind: "stopping" }
  | { kind: "stopped"; discarded: boolean }
  // The agent process did not stop in time (or Force stop) and was killed
  // and restarted; the session's history is kept
  // (tsk-ember-pelican-supports).
  | { kind: "killed"; discarded: boolean }
  // Accepted while a turn was being admitted: that turn is aborted as
  // soon as it starts (agentd's latch, #2746).
  | { kind: "latched"; discarded: boolean }
  // 409 stale_turn: the turn this view targeted had already ended.
  | { kind: "stale"; discardQueue?: boolean }
  | { kind: "retryable"; detail: string; canForce: boolean; discardQueue?: boolean }
  | { kind: "error"; detail: string; canForce: boolean; discardQueue?: boolean };

// A 5xx, a 429 or a transport failure (no HTTP answer) is worth retrying;
// any other 4xx is a definite refusal.
export function isRetryableStopError(err: unknown): boolean {
  if (err instanceof ApiClientError) return err.status >= 500 || err.status === 429;
  return true;
}

interface Props {
  outcome: StopOutcome;
  queuedCount: number;
  onRetry: () => void;
  onForce: () => void;
  onDismiss: () => void;
}

function queueNote(queuedCount: number, discarded: boolean): string {
  if (discarded) return " Queued messages were discarded.";
  if (queuedCount === 0) return "";
  return queuedCount === 1
    ? " Your queued message is kept and will run next."
    : ` Your ${queuedCount} queued messages are kept and will run next.`;
}

export function StopOutcomeBanner({ outcome, queuedCount, onRetry, onForce, onDismiss }: Props) {
  let text: string;
  let tone: "muted" | "warn" = "muted";
  let retry = false;
  let force = false;
  switch (outcome.kind) {
    case "stopping":
      text = "Stopping…";
      break;
    case "stopped":
      text = "Stopped." + queueNote(queuedCount, outcome.discarded);
      break;
    case "killed":
      text = "Stopped — the agent process was restarted to stop it; the session's history is kept." + queueNote(queuedCount, outcome.discarded);
      break;
    case "latched":
      text = "Stop accepted — a turn is starting and will be stopped as soon as it begins." + queueNote(queuedCount, outcome.discarded);
      break;
    case "stale":
      text = "That turn had already finished, so nothing was stopped. Use Force stop to stop whatever is running now.";
      force = true;
      break;
    case "retryable":
      text = `Stop didn't go through (${outcome.detail}) — the turn may still be running. Your queued messages are kept.`;
      tone = "warn";
      retry = true;
      force = outcome.canForce;
      break;
    case "error":
      text = `Couldn't stop the session: ${outcome.detail}. Your queued messages are kept.`;
      tone = "warn";
      retry = true;
      force = outcome.canForce;
      break;
  }
  return (
    <div
      data-testid="stop-outcome"
      data-outcome={outcome.kind}
      role={tone === "warn" ? "alert" : "status"}
      className={
        tone === "warn"
          ? "flex items-center gap-2 border-b border-yellow-200 bg-yellow-50 px-4 py-2 text-xs text-yellow-800 dark:border-yellow-800 dark:bg-yellow-950 dark:text-yellow-200"
          : "flex items-center gap-2 border-b border-muted px-4 py-2 text-xs text-muted-foreground"
      }
    >
      <span>{text}</span>
      <span className="ml-auto flex shrink-0 gap-3">
        {retry && (
          <button type="button" className="underline hover:no-underline" onClick={onRetry}>
            Retry stop
          </button>
        )}
        {force && (
          <button type="button" className="underline hover:no-underline" onClick={onForce}>
            Force stop
          </button>
        )}
        {outcome.kind !== "stopping" && (
          <button type="button" className="underline hover:no-underline" onClick={onDismiss}>
            Dismiss
          </button>
        )}
      </span>
    </div>
  );
}
