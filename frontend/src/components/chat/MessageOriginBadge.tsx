import { Clock, Cog } from "lucide-react";
import type { MessageEnvelope } from "../../lib/agentMessage";

/**
 * The platform-message provenance surface (tsk-outland-yoke-covers): every
 * user-role message carries the v2 origin envelope. An AUTOMATED message
 * (auto-resume, board wake/nudge, pause directive, trigger, …) renders a
 * small "sent by <origin>" badge so it is never mistaken for the owner's
 * own words; a message that RAN well after it was QUEUED (a 09:33
 * "Continue" that ran at 12:18) renders "queued 09:33, ran 12:18". Both
 * sit INSIDE the user bubble and borrow its foreground ink (the
 * AgentOriginBadge #1716 contrast discipline — never muted tokens).
 */

const ORIGIN_LABELS: Record<string, string> = {
  user: "you",
  agent_message: "another session",
  session_create: "create_session",
  model_call: "call_with_model",
  session_notify: "session notification",
  auto_resume: "auto-resume",
  ask_answer: "recovered answer",
  resume_nudge: "restart resume nudge",
  board_wake: "board wake",
  board_nudge: "board nudge",
  board_charter: "board charter",
  board_redispatch: "board re-dispatch",
  pause_directive: "board directive",
  trigger: "trigger",
  relay: "relay",
  workflow: "workflow",
};

/** Human label for an origin value; unknown (newer) origins render verbatim. */
export function originLabel(origin: string): string {
  return ORIGIN_LABELS[origin] ?? origin;
}

/** A message counts as run-late when it ran at least this long after queuing. */
export const LATE_RUN_THRESHOLD_MS = 60_000;

function sameDay(a: Date, b: Date): boolean {
  return a.getFullYear() === b.getFullYear() && a.getMonth() === b.getMonth() && a.getDate() === b.getDate();
}

function clock(d: Date): string {
  return d.toLocaleTimeString(undefined, { hour: "2-digit", minute: "2-digit", hourCycle: "h23" });
}

/**
 * queuedRanLabel returns "queued 09:33, ran 12:18" when the message ran at
 * least LATE_RUN_THRESHOLD_MS after it was queued, else null. A different
 * calendar day prefixes the queued time with its date.
 */
export function queuedRanLabel(queuedAt: string | undefined, ranAt: string | undefined): string | null {
  if (!queuedAt || !ranAt) return null;
  const q = new Date(queuedAt);
  const r = new Date(ranAt);
  if (Number.isNaN(q.getTime()) || Number.isNaN(r.getTime())) return null;
  if (r.getTime() - q.getTime() < LATE_RUN_THRESHOLD_MS) return null;
  const queued = sameDay(q, r)
    ? clock(q)
    : `${q.toLocaleDateString(undefined, { month: "short", day: "numeric" })} ${clock(q)}`;
  return `queued ${queued}, ran ${clock(r)}`;
}

const badgeClass =
  "mb-1.5 mr-1.5 inline-flex max-w-full items-center gap-1.5 rounded-md border border-primary-foreground/25 bg-primary-foreground/10 px-2 py-0.5 font-mono text-[11px] text-primary-foreground dark:border-slate-100/25 dark:bg-slate-900/40 dark:text-slate-100";

interface Props {
  envelope: MessageEnvelope;
  /** When the message ran (the transcript entry's creation time). */
  ranAt?: string;
  /** Render the "sent by" badge (false for the owner's own sends and for
   *  agent_message, which AgentOriginBadge already labels). */
  showSentBy: boolean;
}

export function MessageOriginBadge({ envelope, ranAt, showSentBy }: Props) {
  const late = queuedRanLabel(envelope.queuedAt, ranAt);
  if (!showSentBy && !late) return null;
  const detail = [envelope.component && `component ${envelope.component}`, envelope.eventId && `event ${envelope.eventId}`]
    .filter(Boolean)
    .join(" · ");
  return (
    <div className="flex flex-wrap">
      {showSentBy && (
        <div data-testid="message-origin-badge" data-origin={envelope.origin} className={badgeClass} title={detail || undefined}>
          <Cog className="h-3 w-3 shrink-0" aria-hidden="true" />
          <span data-testid="message-origin-label" className="min-w-0 break-all">
            sent by {originLabel(envelope.origin)}
            {envelope.fromSession ? ` · session ${envelope.fromSession}` : ""}
          </span>
        </div>
      )}
      {late && (
        <div data-testid="message-queued-ran" className={badgeClass} title={`queued ${envelope.queuedAt} · ran ${ranAt}`}>
          <Clock className="h-3 w-3 shrink-0" aria-hidden="true" />
          <span>{late}</span>
        </div>
      )}
    </div>
  );
}
