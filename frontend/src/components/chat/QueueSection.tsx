import { useState, useEffect } from "react";
import { stuckTurnInfo, type QueuedMessage } from "../../hooks/useMessageQueue";
import { cn } from "../../lib/utils";
import { Button } from "../ui/Button";

interface Props {
  messages: QueuedMessage[];
  onRetry: (id: string) => void;
  onDismiss: (id: string) => void;
  isMobile: boolean;
  /** #2761: the chat's existing Stop/abort action, offered by the
   * stuck-turn banner. Without it the banner renders without a button. */
  onStop?: () => void;
}

function formatCountdown(ms: number): string {
  const total = Math.ceil(ms / 1000);
  const m = Math.floor(total / 60);
  const sec = total % 60;
  return `${m}:${sec.toString().padStart(2, "0")}`;
}

/** #2761: compact delivery-retry visibility for a pending pill, e.g.
 * "waiting · retry 3 · next 0:42". Null when there is nothing to say. */
export function retryLabel(m: QueuedMessage, nowMs: number): string | null {
  const r = m.retryInfo;
  if (!r) return null;
  const count = m.waitingBehindTurn && r.blockedPasses !== undefined
    ? r.blockedPasses
    : (r.attempts ?? 0) + (r.transientFails ?? 0);
  const next = r.nextAttemptAt ? Date.parse(r.nextAttemptAt) : NaN;
  const parts: string[] = [];
  if (count > 0) parts.push(`retry ${count}`);
  if (!Number.isNaN(next) && next > nowMs) parts.push(`next ${formatCountdown(next - nowMs)}`);
  if (parts.length === 0) return null;
  return [m.waitingBehindTurn ? "waiting" : "pending", ...parts].join(" · ");
}

export function QueueSection({ messages, onRetry, onDismiss, isMobile, onStop }: Props) {
  const [open, setOpen] = useState(!isMobile);
  const count = messages.length;
  const [now, setNow] = useState(() => Date.now());
  // Tick only while something time-dependent is on screen (a blocked
  // entry's stall age or a backoff countdown).
  const ticking = messages.some((m) => m.status === "pending" && (m.waitingBehindTurn || m.retryInfo?.nextAttemptAt));

  useEffect(() => {
    if (count === 0) setOpen(false);
  }, [count]);

  useEffect(() => {
    if (!ticking) return;
    setNow(Date.now());
    const t = setInterval(() => setNow(Date.now()), 1000);
    return () => clearInterval(t);
  }, [ticking]);

  if (count === 0 && !open) return null;

  const stuck = stuckTurnInfo(messages, now);

  return (
    <div className="border-t border-border">
      {stuck && (
        <div
          role="alert"
          data-testid="stuck-turn-banner"
          className="flex items-center justify-between gap-4 border-b border-border bg-muted/50 px-4 py-2 text-sm text-muted-foreground"
        >
          <span>
            Turn stuck since {stuck.since.toLocaleTimeString([], { hour: "2-digit", minute: "2-digit" })}
            {onStop ? " — Stop?" : ""}
          </span>
          {onStop && (
            <Button size="sm" variant="destructive" onClick={onStop} aria-label="Stop stuck turn">
              Stop
            </Button>
          )}
        </div>
      )}
      <button
        type="button"
        onClick={() => setOpen((o) => !o)}
        className={cn(
          "flex w-full items-center gap-2 px-4 py-1.5 text-xs text-muted-foreground hover:bg-muted/50 transition-colors",
        )}
      >
        <span className={cn("transition-transform", open ? "rotate-90" : "")}>▸</span>
        {count > 0 ? (
          <span>{count} message{count !== 1 ? "s" : ""} queued</span>
        ) : (
          <span>No queued messages</span>
        )}
      </button>
      <div
        className={cn(
          "overflow-hidden transition-all duration-200",
          open ? "max-h-96 opacity-100" : "max-h-0 opacity-0",
        )}
      >
        <div className="flex flex-col gap-2 px-4 pb-2">
          {count === 0 ? (
            <p className="text-xs text-muted-foreground py-1">No queued messages</p>
          ) : (
            messages.map((m) => (
              <div
                key={m.id}
                className={cn(
                  "flex justify-end",
                )}
              >
                <div
                  className={cn(
                    "max-w-[90%] sm:max-w-[80%] rounded-lg px-4 py-2.5 min-w-0 overflow-hidden break-words",
                    // #1716 r1: dark error ink was the destructive token
                    // (hsl(0 62.8% 30.6%)) on its own /30 tint — ~1.6:1,
                    // unreadable. red-400 on the same tint measures 5.8:1.
                    m.status === "error"
                      ? "bg-destructive/20 text-destructive dark:bg-destructive/30 dark:text-red-400"
                      : "bg-primary text-primary-foreground dark:bg-slate-600 dark:text-slate-100 dark:border dark:border-slate-500",
                  )}
                >
                  {m.status === "error" ? (
                    <>
                      {/* #1716 r1: opacity-70/80 diluted the ink below AA
                          (3.06/3.58:1 light); line-through alone already
                          carries the "not sent" semantics. Pinned by
                          QueueSection.contrast.test.tsx — re-adding any
                          opacity-* here fails it (light has only 0.09:1
                          of headroom over 4.5). */}
                      <p className="line-through text-sm">{m.text}</p>
                      {m.deadLetter ? (
                        <p className="text-xs mt-1" data-testid="queue-dead-letter" title={m.error}>
                          Not delivered (dead-letter)
                        </p>
                      ) : (
                        m.error && <p className="text-xs mt-1">{m.error}</p>
                      )}
                      <div className="flex gap-2 mt-1.5">
                        <button
                          type="button"
                          aria-label="Retry"
                          className="text-xs font-medium underline hover:no-underline"
                          onClick={() => onRetry(m.id)}
                        >
                          Retry
                        </button>
                        <button
                          type="button"
                          aria-label="Dismiss"
                          className="text-xs font-medium underline hover:no-underline"
                          onClick={() => onDismiss(m.id)}
                        >
                          Dismiss
                        </button>
                      </div>
                    </>
                  ) : (
                    <>
                      <p className="text-sm">{m.text}</p>
                      {m.waitingBehindTurn && (
                        <p className="text-xs mt-1" data-testid="queue-waiting-behind-turn">
                          Waiting for the running turn — sends when it finishes
                        </p>
                      )}
                      {m.deadLetter && (
                        <p className="text-xs mt-1" data-testid="queue-dead-letter-held" title={m.error}>
                          Past the delivery cap (dead-letter) — the workspace still holds this message
                        </p>
                      )}
                      {(() => {
                        const label = retryLabel(m, now);
                        return label && (
                          <p className="text-xs mt-1" data-testid="queue-retry-info">{label}</p>
                        );
                      })()}
                    </>
                  )}
                </div>
              </div>
            ))
          )}
        </div>
      </div>
    </div>
  );
}
