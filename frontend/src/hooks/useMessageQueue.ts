import { useState, useCallback, useRef, useEffect } from "react";
import { messagesApi } from "../api/messages";
import { ApiClientError } from "../api/client";

export type QueuedMessage = {
  id: string;
  text: string;
  /** Display state. Delivering/verifying are server-side durability
   * plumbing (POST in flight / ambiguous outcome being resolved) and are
   * deliberately NOT displayed: an entry delivering for a whole
   * multi-minute turn must not render as "queued" — once the agent owns
   * the message it is in the conversation, not the queue (TUI parity).
   * Failures resurface here as error pills. */
  status: "pending" | "error";
  error?: string;
  sessionId: string;
  /** Epic 68: upload paths attached to the queued entry (local re-enqueue only). */
  files?: string[];
  /** D3/#907 + #1320: one clientMessageID per composed message, stable
   * across local re-enqueues — the backend's outbox dedupes on it, so a
   * re-enqueue whose original entry actually delivered collapses instead
   * of minting a duplicate turn. Captured from the server queue where
   * present (getQueue returns it), minted at enqueue otherwise. */
  clientMessageID?: string;
  /** The server says this pending entry waits behind a delivery in
   * flight on the same session (the outbox's #1019 D blockedByInFlight):
   * it is queued behind the running turn and sends when that turn
   * settles. Refreshed on every queue refresh. */
  waitingBehindTurn?: boolean;
  /** A pending entry the server is still retrying: its last delivery
   * attempt failed (the outbox's lastError). It is NOT failed — it
   * sends on the next attempt — and "Retry now" can skip the backoff.
   * Refreshed on every queue refresh. */
  retryError?: string;
  /** The outcome of the user's last Dismiss/Retry on this pill when it
   * needs their attention (the session is stuck, the agent did not
   * confirm, the outcome is unknown). A pill carrying a notice survives
   * refreshes until it is dismissed again or its message is sent. */
  notice?: string;
  /** The notice's remedy is stopping the session (stuck session, or an
   * agent that may still hold a copy). */
  suggestStop?: boolean;
  /** The notice needs the user (an unknown outcome, a copy the agent may
   * still hold): the pill stays through refreshes even once the server
   * no longer lists it. A benign notice ("will retry") does not. */
  noticeKeep?: boolean;
  /** How long the delivery ahead of this pill has held the session
   * (the server's inFlightForMs); refreshed on every queue refresh. */
  waitingForMs?: number;
};

/** A delivery holding the session this long means the session is stuck
 * (the server's outbox.StuckAfter; a retry behind it answers
 * session_stuck). */
export const QUEUE_STUCK_AFTER_MS = 2 * 60 * 1000;

/** QueueDisplayState is what a pill shows and which actions work there
 * (tsk-windy-spectacle-speeds: the queue offered Retry/Dismiss that
 * could not work, and showed entries the server was still retrying as
 * failed).
 *   - failed: a real error entry — Retry and Dismiss;
 *   - waiting: queued behind a running turn — Dismiss (a retry cannot
 *     jump the turn);
 *   - retrying: the last attempt failed and the server retries on its
 *     own — Retry now and Dismiss;
 *   - queued: plain pending — Dismiss. */
export type QueueDisplayState = "failed" | "stuck" | "waiting" | "retrying" | "queued";

export function queueDisplayState(m: QueuedMessage): QueueDisplayState {
  if (m.status === "error") return "failed";
  // stuck: waiting behind a delivery that has held the session past the
  // server's stuck bound (the #2761 wedge) — only a Stop frees it, so the
  // pill offers Stop session and Dismiss.
  if (m.waitingBehindTurn && (m.waitingForMs ?? 0) >= QUEUE_STUCK_AFTER_MS) return "stuck";
  if (m.waitingBehindTurn) return "waiting";
  if (m.retryError) return "retrying";
  return "queued";
}

function errorBody(err: unknown): { error?: string; code?: string; action?: string } {
  if (err instanceof ApiClientError) return (err.body ?? {}) as { error?: string; code?: string; action?: string };
  return {};
}

const RESTART_PHASES = ["Creating", "Pending", "Suspending"];

export function useMessageQueue(
  workspaceId: string | undefined,
  sessionId: string | undefined,
) {
  const [queuedMessages, setQueuedMessages] = useState<QueuedMessage[]>([]);
  const refreshInFlightRef = useRef(false);

  const refreshQueue = useCallback(async () => {
    if (!workspaceId || !sessionId) return;
    if (refreshInFlightRef.current) return;
    refreshInFlightRef.current = true;
    try {
      const res = await messagesApi.getQueue(workspaceId, sessionId);
      setQueuedMessages((prev) => {
        // Only pending and error entries are displayed. A server-side
        // delivering/verifying entry must neither add a pill nor RETAIN
        // a local pending pill for the same id (the mid-turn staleness
        // bug: the GET races the turn, and an entry staged for delivery
        // is no longer "queued" from the user's perspective).
        // Only the known in-flight states are hidden; anything else —
        // missing, "pending", "error", or a future unknown status —
        // displays (degraded to pending), so a server newer than this
        // client never silently vanishes entries.
        const displayed = res.messages.filter((m) => {
          const st = m.status ?? "";
          return st !== "delivering" && st !== "verifying";
        });
        const redisIds = new Set(displayed.map((m) => m.id));
        const server = new Map(displayed.map((m) => [m.id, m]));
        const kept = prev
          .filter((m) =>
            m.status === "error" ||
            (m.notice !== undefined && m.noticeKeep === true) ||
            redisIds.has(m.id) ||
            m.sessionId !== sessionId,
          )
          .map((m) => {
            const srv = server.get(m.id);
            if (!srv) return m;
            const waiting = srv.blockedByInFlight === true;
            const waitingForMs = waiting ? (srv.inFlightForMs ?? 0) : undefined;
            const retryError = srv.status === "error" ? undefined : (srv.lastError || undefined);
            const status: QueuedMessage["status"] = srv.status === "error" ? "error" : m.status === "error" && !m.id.startsWith("err_") ? "pending" : m.status;
            const error = status === "error" ? (srv.lastError || m.error) : m.error;
            if (waiting === (m.waitingBehindTurn ?? false) && waitingForMs === m.waitingForMs && retryError === m.retryError && status === m.status && error === m.error) return m;
            return { ...m, waitingBehindTurn: waiting, waitingForMs, retryError, status, error };
          });
        const existingIds = new Set(kept.map((m) => m.id));
        const added: QueuedMessage[] = displayed
          .filter((m) => !existingIds.has(m.id))
          .map((m) => ({
            id: m.id,
            text: m.text,
            // Unknown/missing statuses degrade to pending (a server that
            // predates the status field still reports plain queued
            // entries — they must stay visible).
            status: (m.status === "error" ? "error" : "pending") as QueuedMessage["status"],
            error: m.lastError,
            sessionId: m.session_id,
            // The server's dedupe identity for this entry — a later
            // local re-enqueue reuses it (#1320).
            clientMessageID: m.clientMessageID,
            waitingBehindTurn: m.blockedByInFlight === true,
            waitingForMs: m.blockedByInFlight === true ? (m.inFlightForMs ?? 0) : undefined,
            retryError: m.status === "error" ? undefined : (m.lastError || undefined),
          }));
        return [...kept, ...added];
      });
    } catch {
      // Best-effort queue refresh; stale UI recovers on next poll.
    } finally {
      refreshInFlightRef.current = false;
    }
  }, [workspaceId, sessionId]);

  useEffect(() => {
    refreshQueue();
  }, [refreshQueue]);

  const enqueue = useCallback(async (text: string, files?: string[], clientMessageID?: string) => {
    if (!workspaceId || !sessionId) return;
    // D3/#907 + #1320: the cmid is the composed message's dedupe
    // identity — one per user intent, minted here if absent and REUSED
    // by every local re-enqueue of the same pill.
    const cmid = clientMessageID ?? crypto.randomUUID();
    try {
      const res = await messagesApi.queueMessage(workspaceId, sessionId, text, files, cmid);
      setQueuedMessages((prev) => [
        ...prev,
        { id: res.messageID, text, status: "pending", sessionId, files, clientMessageID: cmid },
      ]);
    } catch {
      setQueuedMessages((prev) => [
        ...prev,
        { id: "err_" + Date.now(), text, status: "error", sessionId, error: "Failed to queue", files, clientMessageID: cmid },
      ]);
    }
  }, [workspaceId, sessionId]);

  const markError = useCallback((id: string, error: string) => {
    setQueuedMessages((prev) =>
      prev.map((m) => (m.id === id ? { ...m, status: "error", error } : m)),
    );
  }, []);

  // keep: the notice needs the user, so the pill survives refreshes
  // that no longer list it (see noticeKeep).
  const setNotice = useCallback((id: string, notice: string | undefined, suggestStop = false, keep = false) => {
    setQueuedMessages((prev) =>
      prev.map((m) => (m.id === id
        ? { ...m, notice, suggestStop: notice ? suggestStop : undefined, noticeKeep: notice ? keep : undefined }
        : m)),
    );
  }, []);

  const removeById = useCallback((id: string) => {
    setQueuedMessages((prev) => prev.filter((m) => m.id !== id));
  }, []);

  // Echo-based pill clear (TUI parity): when the user's own message
  // lands in the stream, the matching pending pill is no longer
  // "queued" — the agent has admitted it. FIFO: with duplicate texts
  // queued as separate entries, the first pending match goes (each echo
  // consumes exactly one).
  const removeFirstByText = useCallback((text: string) => {
    setQueuedMessages((prev) => {
      const idx = prev.findIndex(
        (m) => m.sessionId === sessionId && m.status === "pending" && m.text === text,
      );
      if (idx < 0) return prev;
      return prev.filter((_, i) => i !== idx);
    });
  }, [sessionId]);

  const retry = useCallback(async (id: string) => {
    if (!workspaceId || !sessionId) return;
    // Server-side retry first (D3 #907): re-arms the SAME entry (attempts
    // reset, dedupe identity kept, ordering preserved) — error entries
    // and the pending entries the server is still retrying alike.
    // Local re-enqueue is the fallback for client-only entries (id not
    // known server-side, e.g. a failed local enqueue) and for a lost
    // outcome.
    if (!id.startsWith("err_")) {
      try {
        const res = await messagesApi.retryQueueMessage(workspaceId, sessionId, id);
        const queued = res && typeof res === "object" && res.status === "queued";
        setNotice(id, queued ? (res.message || "Will retry as soon as the message ahead of it is delivered.") : undefined);
        void refreshQueue();
        return;
      } catch (err) {
        const body = errorBody(err);
        if (err instanceof ApiClientError && err.status === 409) {
          // session_stuck: the entry waits behind a delivery only a Stop
          // frees; delivering: it is being sent right now. Neither is a
          // failure of the message, and re-enqueueing would duplicate it.
          setNotice(id, body.error || "The session is busy with this message.", body.code === "session_stuck" || body.action === "stop");
          void refreshQueue();
          return;
        }
        // #1318 + #1320: a 503 is not "retry unavailable" — re-enqueueing
        // here mints a duplicate entry while the original stays
        // deliverable. Keep the pill + hint.
        if (err instanceof ApiClientError && err.status === 503) {
          setNotice(id, body.error || "The queue is busy; try again shortly.");
          return;
        }
        // 404 already-delivered / network — fall through to local
        // re-enqueue.
      }
    }
    const msg = queuedMessages.find((m) => m.id === id);
    removeById(id);
    // Re-enqueue carries the pill's cmid: if the original entry actually
    // delivered (the lost-outcome case this fall-through exists for),
    // the backend dedupes instead of minting a second turn (#1320).
    if (msg) await enqueue(msg.text, msg.files, msg.clientMessageID);
  }, [workspaceId, sessionId, queuedMessages, enqueue, removeById, refreshQueue, setNotice]);

  const dismiss = useCallback(async (id: string) => {
    if (!workspaceId || !sessionId) return;
    if (id.startsWith("err_")) {
      removeById(id); // a local-only pill has no server entry
      return;
    }
    // Delete-first (#1318 + #1320): removing the pill before the server
    // confirms would silently un-dismiss an entry that still delivers.
    // The server withdraws the message from the platform queue and from
    // the agent's own queue (tsk-windy-spectacle-speeds); it no longer
    // makes the user wait out a running delivery.
    try {
      await messagesApi.deleteQueueMessage(workspaceId, sessionId, id);
      removeById(id); // 2xx: it will not be sent
    } catch (err) {
      const body = errorBody(err);
      if (err instanceof ApiClientError && (err.status === 404 || (err.status === 409 && body.code === "already_delivered"))) {
        // Already gone, or already in the conversation.
        removeById(id);
      } else if (err instanceof ApiClientError && err.status === 502) {
        // Removed from the platform queue, but the agent did not confirm
        // it dropped its copy: keep the pill so the user can Stop.
        setNotice(id, body.error || "The agent did not confirm it dropped this message. Stop the session to make sure it does not run.", true, true);
      } else {
        // Unknown outcome (network/5xx): keep the pill with a notice —
        // a notice carries the pill through refreshes, so an entry that
        // still sends is never silently dropped. SAFE beats tidy.
        setNotice(id, body.error || "Could not confirm the dismissal (network). Dismiss again if this message should not send.", false, true);
      }
    }
    void refreshQueue();
  }, [workspaceId, sessionId, refreshQueue, removeById, setNotice]);

  const clearAll = useCallback(async () => {
    if (!workspaceId || !sessionId) return;
    // Every server-known session pill joins the sweep (r4: error pills —
    // including dismiss-503 hinted ones — were skipped by a pending-only
    // filter and then wiped by the final filter: dismiss under
    // contention, hit Abort, and the hinted entry delivered silently).
    // Local-only pills (err_ prefix) have no server entry — they drop
    // with the sweep unconditionally.
    const targets = queuedMessages.filter((m) => m.sessionId === sessionId && !m.id.startsWith("err_"));
    const swept = new Set(targets.map((m) => m.id));
    const contended = new Set<string>();
    const confirmed = new Set<string>();
    await Promise.allSettled(targets.map(async (m) => {
      try {
        await messagesApi.deleteQueueMessage(workspaceId, sessionId, m.id);
        confirmed.add(m.id);
      } catch (err) {
        const body = errorBody(err);
        if (err instanceof ApiClientError && err.status === 503) {
          contended.add(m.id); // the queue store was unavailable — may still send
        } else if (err instanceof ApiClientError && (err.status === 404 || (err.status === 409 && body.code === "already_delivered"))) {
          confirmed.add(m.id); // already gone server-side, or in the conversation
        }
        // Unknown outcome (network/5xx): neither set — the pill stays
        // and refreshQueue resolves it (same contract as dismiss).
      }
    }));
    setQueuedMessages((prev) =>
      prev
        .filter((m) => m.sessionId !== sessionId || contended.has(m.id) || (!confirmed.has(m.id) && !m.id.startsWith("err_")))
        .map((m) => {
          if (contended.has(m.id)) {
            return { ...m, notice: "Could not clear this message yet — dismiss it again shortly.", noticeKeep: true };
          }
          // Unknown-outcome pills (swept server-known pills in neither
          // set): a notice carries them through refreshQueue (same
          // contract as dismiss); the sent-event or a manual dismiss
          // clears them. Pills enqueued DURING the sweep (not in
          // targets, absent from both sets) pass through untouched —
          // their entries are healthy.
          if (m.sessionId === sessionId && !m.id.startsWith("err_") && !confirmed.has(m.id) && swept.has(m.id)) {
            return { ...m, notice: "Could not confirm clearing this message — dismiss it again if it should not send.", noticeKeep: true };
          }
          return m;
        }),
    );
    void refreshQueue();
  }, [workspaceId, sessionId, queuedMessages, refreshQueue]);

  const onPhaseChange = useCallback((phase: string) => {
    if (RESTART_PHASES.includes(phase)) {
      setQueuedMessages([]);
    }
  }, []);

  const sessionQueue = sessionId
    ? queuedMessages.filter((m) => m.sessionId === sessionId)
    : [];

  return {
    queuedMessages: sessionQueue,
    enqueue,
    refreshQueue,
    markError,
    removeById,
    removeFirstByText,
    retry,
    dismiss,
    clearAll,
    onPhaseChange,
  };
}
