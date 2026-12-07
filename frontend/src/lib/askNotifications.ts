// #2152 (the ask-notification outbox): the browser Notification API
// surface. The SSE event (agent.question / agent.permission, live or
// whileAway re-present) is the outbox's browser-channel delivery — this
// module adds the NATIVE notification leg the issue is about: a
// backgrounded tab still tells the user, and the tab's handling of the
// event POSTs the ack that clears the record server-side (the delivery
// ledger's observable).
//
// Semantics (pinned by askNotifications.test.ts):
//   - one native notification per ask id (tag dedup — duplicate
//     emissions produce one notification);
//   - one ack per ask id per page load (the outbox's dedup holds
//     server-side too — a duplicate ack is a no-op);
//   - unsupported/denied permission degrades to pill-only (the SSE
//     prompt still rendered — the ack still fires);
//   - the notification shows even when the tab is backgrounded (that
//     is the point of the native surface; the pill alone needs the
//     tab visible).

import { api } from "../api/client";
import type { InputRequest } from "../api/types";

// NotificationPermission is the DOM lib's union; a local alias keeps
// the surface testable (the global is stubbed in tests).
type PermissionState = "default" | "granted" | "denied";

// NotificationCtor is the window.Notification shape: a constructor
// carrying the permission statics. The construct signature (not a
// named property) is what makes `new N(...)` type-check.
interface NotificationCtor {
  permission: PermissionState;
  requestPermission?: () => Promise<PermissionState>;
  new (title: string, options?: NotificationOptions): unknown;
}

// windowWithNotification is the window shape carrying the API.
interface WindowWithNotification extends Window {
  Notification?: NotificationCtor;
}

export function notificationApi(): NotificationCtor | undefined {
  if (typeof window === "undefined") return undefined;
  return (window as WindowWithNotification).Notification;
}

export function askNotificationSupported(): boolean {
  return notificationApi() !== undefined;
}

export function askNotificationPermission(): PermissionState {
  const api = notificationApi();
  return api ? api.permission : "denied";
}

// requestAskNotificationPermission asks from a user gesture (a
// settings toggle's click handler). Resolves "unsupported" when the
// API is absent.
export async function requestAskNotificationPermission(): Promise<PermissionState | "unsupported"> {
  const api = notificationApi();
  if (!api || !api.requestPermission) return "unsupported";
  return api.requestPermission();
}

// shown/acked track this page load's ask ids — the client-side dedup
// leg (the server's record dedup is the authority; these stop the
// duplicate emissions a reconnect's re-presents could produce).
const shown = new Set<string>();
const acked = new Set<string>();

export function resetAskNotificationTracking(): void {
  shown.clear();
  acked.clear();
}

// askNotificationTitle renders the native notification's title from
// the ask (kind-discriminated; permission asks lead with the verb).
export function askNotificationTitle(kind: string, data: InputRequest): string {
  if (kind === "agent.permission") {
    const perm = data.permission || "Permission";
    const patterns = data.patterns && data.patterns.length > 0 ? `: ${data.patterns.join(", ")}` : "";
    return `${perm}${patterns}`;
  }
  return data.header || data.question?.slice(0, 80) || "A session is asking";
}

export function askNotificationBody(kind: string, data: InputRequest): string {
  if (kind === "agent.permission") {
    return data.question || "A workspace session needs your permission decision.";
  }
  if (data.options && data.options.length > 0) {
    const labels = data.options.map((o) => o.label).join(" / ");
    return `${data.question || ""}${labels ? ` — ${labels}` : ""}`.trim();
  }
  return data.question || "Open the workspace to answer.";
}

// notifyAskOnce shows the native notification for one ask (deduped by
// ask id) and acks the browser channel — the tab rendered the ask, the
// outbox's delivery ledger learns it. Fire-and-forget: failures never
// break the SSE handling path (the pill is the primary surface).
export function notifyAskOnce(
  workspaceId: string,
  requestId: string,
  kind: string,
  data: InputRequest | undefined,
): void {
  if (!workspaceId || !requestId) return;
  ackAskNotification(workspaceId, requestId);

  if (shown.has(requestId)) return;
  shown.add(requestId);

  const Ctor = notificationApi();
  if (!Ctor || Ctor.permission !== "granted" || !data) return;

  try {
    new Ctor(askNotificationTitle(kind, data), {
      body: askNotificationBody(kind, data),
      tag: `ask-${requestId}`,
    });
  } catch {
    // A closed Notification constructor (old browsers, OS-level
    // blocks) degrades to the pill — never break the event handler.
  }
}

// ackAskNotification POSTs the browser-channel ack (deduped per page
// load). The server's Ack is idempotent; the dedup here only avoids
// redundant requests.
export function ackAskNotification(workspaceId: string, requestId: string): void {
  if (!workspaceId || !requestId || acked.has(requestId)) return;
  acked.add(requestId);
  void api
    .post(`/workspaces/${workspaceId}/notifications/${encodeURIComponent(requestId)}/ack`)
    .catch(() => {
      // The server retries via the whileAway re-present (the
      // recovering write); a failed ack leaves the record pending —
      // the observable the delivery ledger carries.
      acked.delete(requestId);
    });
}
