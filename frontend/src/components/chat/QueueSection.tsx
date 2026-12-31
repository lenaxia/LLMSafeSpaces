import { useState, useEffect } from "react";
import { queueDisplayState, type QueuedMessage } from "../../hooks/useMessageQueue";
import { cn } from "../../lib/utils";

interface Props {
  messages: QueuedMessage[];
  onRetry: (id: string) => void;
  onDismiss: (id: string) => void;
  /** Stops the session's running turn — offered when a queue action's
   * remedy is a Stop (the session is stuck behind a delivery). */
  onStop?: () => void;
  isMobile: boolean;
}

const actionClass = "text-xs font-medium underline hover:no-underline";

// Each pill offers only the actions that work in its state
// (queueDisplayState; tsk-windy-spectacle-speeds).
function QueueActions({ m, onRetry, onDismiss, onStop }: { m: QueuedMessage; onRetry: (id: string) => void; onDismiss: (id: string) => void; onStop?: () => void }) {
  const state = queueDisplayState(m);
  const canRetry = state === "failed" || state === "retrying";
  const offerStop = (state === "stuck" || m.suggestStop) && onStop;
  return (
    <div className="flex gap-2 mt-1.5">
      {canRetry && (
        <button type="button" aria-label="Retry" className={actionClass} onClick={() => onRetry(m.id)}>
          {state === "retrying" ? "Retry now" : "Retry"}
        </button>
      )}
      <button type="button" aria-label="Dismiss" className={actionClass} onClick={() => onDismiss(m.id)}>
        Dismiss
      </button>
      {offerStop && (
        <button type="button" aria-label="Stop session" className={actionClass} onClick={onStop}>
          Stop session
        </button>
      )}
    </div>
  );
}

export function QueueSection({ messages, onRetry, onDismiss, onStop, isMobile }: Props) {
  const [open, setOpen] = useState(!isMobile);
  const count = messages.length;

  useEffect(() => {
    if (count === 0) setOpen(false);
  }, [count]);

  if (count === 0 && !open) return null;

  return (
    <div className="border-t border-border">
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
                      <p className="text-xs mt-1" data-testid="queue-state-failed">
                        Failed to send{m.error ? `: ${m.error}` : ""}
                      </p>
                    </>
                  ) : (
                    <>
                      <p className="text-sm">{m.text}</p>
                      {queueDisplayState(m) === "stuck" ? (
                        <p className="text-xs mt-1" data-testid="queue-state-stuck">
                          The session looks stuck behind a running turn — stop it to send this message
                        </p>
                      ) : m.waitingBehindTurn ? (
                        <p className="text-xs mt-1" data-testid="queue-waiting-behind-turn">
                          Waiting behind a running turn — sends when it finishes
                        </p>
                      ) : m.retryError ? (
                        <p className="text-xs mt-1" data-testid="queue-state-retrying">
                          Not sent yet — retrying automatically ({m.retryError})
                        </p>
                      ) : null}
                    </>
                  )}
                  {m.notice && (
                    <p className="text-xs mt-1 font-medium" role="status" data-testid="queue-notice">
                      {m.notice}
                    </p>
                  )}
                  <QueueActions m={m} onRetry={onRetry} onDismiss={onDismiss} onStop={onStop} />
                </div>
              </div>
            ))
          )}
        </div>
      </div>
    </div>
  );
}
