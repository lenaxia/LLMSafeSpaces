import { expect, type Page, type Route } from "@playwright/test";
import { createServer } from "node:http";

/**
 * Faithful live-stream mock environment for the session-view resume pins.
 *
 * Unlike the suite's fulfill-per-connect SSE mocks, this helper stands up
 * a REAL node:http server holding both browser streams open (the
 * production shape):
 *
 *   - GET /api/v1/events                          — the user stream
 *     (AppShell-level): heartbeats, a test-driven frame publisher
 *     (session.status deltas, busy-snapshot flights).
 *   - GET /api/v1/workspaces/:id/contract-events  — the contract stream
 *     (ChatPage-level): snapshot-first, then continuous PART_DELTAs.
 *   - POST /api/v1/workspaces/:id/sessions/status-snapshot — the lease
 *     recheck trigger (202; the flight is published by the test).
 *
 * The REST surface is mocked at the Playwright-route level (the patterns
 * are host-agnostic, so they keep matching once env.json redirects the
 * app at the in-test server). What only a real browser + real streams
 * catch: the SSE connection lifecycles across navigation, the provider's
 * busy-lease/flight machinery, the contract fold, and the ChatView
 * streaming render gate.
 */

export interface HarnessShape {
  /** pi-style: the phrase is the wire id (no harness internal). */
  name: "phrase-only" | "additive-pair";
  /** opencode-style additive pair: rows carry the harness id alongside
   * the phrase; the alias seam resolves them client-side. */
  internalSessionId?: string;
}

export interface ResumeLive {
  port: number;
  close(): Promise<void>;
  stats(): { contractSeq: number; contractConnects: number; userConnects: number };
  /** The turn-start busy transition on the user stream (id 1). */
  publishBusyDelta(): void;
  /** The degraded-authority kill: a busy-snapshot flight whose snapshot
   * row answers derived_busy:false for the live session (the stale
   * presence answer the 30s lease recheck can surface mid-turn). */
  publishStaleIdleFlight(): void;
  /** Park the delta pump: no deltas are written or advanced (the
   * connections stay open). Used to make the kill's removal transit
   * deterministic — with the pump parked, no PART_* event and no fold
   * publish can re-latch what a flight removed. */
  pauseDeltas(): void;
  resumeDeltas(): void;
}

const WS = "ws-viewresume-e2e";
const SES = "sess-live-e2e";
const SES2 = "sess-other-e2e";
const API = "**/api/v1";

function empty<T>(body: T) {
  return (r: Route) => r.fulfill({ status: 200, contentType: "application/json", body: JSON.stringify(body) });
}

function userHistoryMessage(text: string): Record<string, unknown> {
  return { id: `msg_u_${text.length}`, type: "user", parts: [{ type: "text", text }] };
}

/** Every REST endpoint the chat surface touches (host-agnostic patterns:
 * they keep matching after env.json points the app at the live server). */
export async function setupRestMocks(page: Page): Promise<string[]> {
  const logs: string[] = [];
  page.on("console", (m) => logs.push(`[${m.type()}] ${m.text()}`));
  await page.route(`${API}/auth/me`, (r: Route) =>
    r.fulfill({ status: 200, contentType: "application/json", body: JSON.stringify({ id: "u1", username: "tester", email: "t@t.com", role: "user", active: true }) }));
  await page.route(`${API}/auth/config`, (r: Route) =>
    r.fulfill({ status: 200, contentType: "application/json", body: JSON.stringify({ registrationEnabled: false, oidcEnabled: false }) }));
  await page.route(`${API}/workspaces`, (r: Route) => {
    if (r.request().method() !== "GET") { r.continue(); return; }
    r.fulfill({ status: 200, contentType: "application/json", body: JSON.stringify({
      items: [{ id: WS, name: "View Resume WS", userId: "u1", runtime: "base", storageSize: "1Gi", phase: "Active" }],
      pagination: { limit: 50, offset: 0, total: 1 },
    }) });
  });
  await page.route(`${API}/workspaces/${WS}/status`, (r: Route) =>
    r.fulfill({ status: 200, contentType: "application/json", body: JSON.stringify({ phase: "Active", credentialState: { available: true }, agentHealth: { status: "healthy", agentVersion: "1.0.0" }, sessions: [] }) }));
  // Single-session contract endpoints (useSessionTitle) — registered
  // BEFORE the list route so the list pattern cannot shadow them.
  await page.route(`${API}/workspaces/${WS}/sessions/${SES2}`, (r: Route) =>
    r.fulfill({ status: 200, contentType: "application/json", body: JSON.stringify({ id: SES2, title: "Other session", status: "idle" }) }));
  await page.route(`${API}/workspaces/${WS}/sessions/${SES}`, (r: Route) =>
    r.fulfill({ status: 200, contentType: "application/json", body: JSON.stringify({ id: SES, title: "Live session", status: "busy" }) }));
  await page.route(`${API}/workspaces/${WS}/sessions?*`, (r: Route) => {
    if (r.request().method() === "POST") {
      r.fulfill({ status: 201, contentType: "application/json", body: JSON.stringify({ id: SES, sessionId: SES }) });
      return;
    }
    // The platform's REST overlay: the turn is live (busy row) — the
    // mount-time seed latches it (confirmEventId 0, governed by any
    // later snapshot).
    r.fulfill({ status: 200, contentType: "application/json", body: JSON.stringify([
      { id: SES, title: "Live session", messageCount: 1, status: "busy" },
      { id: SES2, title: "Other session", messageCount: 0, status: "idle", hasUnread: false },
    ]) });
  });
  await page.route(`${API}/workspaces/${WS}/sessions/*/ensure`, (r: Route) =>
    r.fulfill({ status: 200, contentType: "application/json", body: JSON.stringify({ id: SES }) }));
  await page.route(`${API}/workspaces/${WS}/sessions/${SES}/message*`, (r: Route) =>
    r.fulfill({ status: 200, contentType: "application/json", body: JSON.stringify([userHistoryMessage("prior turn")]) }));
  await page.route(`${API}/workspaces/${WS}/sessions/${SES2}/message*`, (r: Route) =>
    r.fulfill({ status: 200, contentType: "application/json", body: JSON.stringify([]) }));
  await page.route(`${API}/workspaces/${WS}/models`, (r: Route) =>
    r.fulfill({ status: 200, contentType: "application/json", body: JSON.stringify({ models: [], currentModel: "" }) }));
  await page.route(`${API}/workspaces/*/sessions/*/seen`, (r: Route) => r.fulfill({ status: 204, body: "" }));
  await page.route(`${API}/workspaces/*/sessions/*/queue*`, (r: Route) =>
    r.fulfill({ status: 200, contentType: "application/json", body: JSON.stringify({ messages: [] }) }));
  await page.route(`${API}/workspaces/*/sessions/*/queue/*`, (r: Route) => r.fulfill({ status: 204, body: "" }));
  await page.route(`${API}/workspaces/*/sessions/*/prompt`, (r: Route) =>
    r.fulfill({ status: 200, contentType: "application/json", body: "{}" }));
  await page.route(`${API}/workspaces/*/sessions/*/stop`, (r: Route) => r.fulfill({ status: 200, body: "{}" }));
  await page.route(`${API}/workspaces/${WS}/runs/active`, empty({ runs: [] }));
  await page.route(`${API}/workspaces/${WS}/agent-role`, empty({ role: null }));
  await page.route(`${API}/workspaces/${WS}/alerts`, empty({ alerts: [] }));
  await page.route(`${API}/orgs`, empty([]));
  await page.route(`${API}/image-factory/configs`, empty({ configs: [] }));
  // The away route (WorkflowsPage).
  await page.route(`${API}/workflows`, (r: Route) => r.fulfill({ status: 200, contentType: "application/json", body: "[]" }));
  await page.route(`${API}/workflow-runs*`, (r: Route) => r.fulfill({ status: 200, contentType: "application/json", body: "[]" }));
  return logs;
}

/** The live node:http server holding both streams open. */
export async function startLiveStreams(harness: HarnessShape): Promise<ResumeLive> {
  let userSse: import("node:http").ServerResponse | null = null;
  let eventId = 10;
  let contractSeq = 100;
  let contractConnects = 0;
  let userConnects = 0;

  // SINGLE-OWNER delta pump: exactly one interval writes the pod's live
  // tail to the LATEST contract connection, and the sequence only
  // advances when a live viewer is attached. Per-connection intervals
  // (the first draft) raced during reconnects/reloads: the dying
  // connection's timer kept advancing the shared seq while writing to
  // its dead socket — the live page then never sees those seq numbers
  // (the DOM gap that flaked the full-reconnect cells). The pod has one
  // truth; the mock now models it: latest viewer wins, the pump pauses
  // the moment its socket dies (re-arms on the next connection).
  let contractRes: import("node:http").ServerResponse | null = null;
  let contractTimer: ReturnType<typeof setInterval> | null = null;
  let deltasPaused = false;
  const startPump = () => {
    if (contractTimer) return;
    contractTimer = setInterval(() => {
      if (deltasPaused || !contractRes) return; // parked, or no live viewer — the seq waits
      contractSeq++;
      const frame = `data: ${JSON.stringify({ event: { seq: String(contractSeq), event: { type: "EVENT_TYPE_PART_DELTA", sessionId: SES, messageId: "msg_a1", partId: "p1", delta: `d${contractSeq} ` } } })}\n\n`;
      try {
        contractRes.write(frame);
        if (process.env.RESUME_DEBUG) console.log(`[srv] delta d${contractSeq} @${Date.now() % 100000}`);
      } catch {
        contractRes = null; // dead socket — stop advancing the seq
      }
    }, 700);
  };

  const cors = (res: import("node:http").ServerResponse, req: import("node:http").IncomingMessage) => {
    const origin = req.headers.origin ?? "*";
    res.setHeader("Access-Control-Allow-Origin", origin);
    res.setHeader("Access-Control-Allow-Credentials", "true");
    res.setHeader("Access-Control-Allow-Headers", req.headers["access-control-request-headers"] ?? "*");
    res.setHeader("Access-Control-Allow-Methods", "GET, POST, OPTIONS");
  };
  const sendUser = (payload: Record<string, unknown>) => {
    const id = ++eventId;
    userSse?.write(`id: ${id}\ndata: ${JSON.stringify({ event_id: id, ...payload })}\n\n`);
    return id;
  };

  const srv = createServer((req, res) => {
    const url = req.url ?? "";
    if (req.method === "OPTIONS") { cors(res, req); res.writeHead(204); return res.end(); }

    if (url.endsWith("/events")) {
      userConnects++;
      cors(res, req);
      res.writeHead(200, { "Content-Type": "text/event-stream", "Cache-Control": "no-cache" });
      userSse = res;
      const hb = setInterval(() => { try { res.write(":\n\n"); } catch { /* gone */ } }, 500);
      res.on("close", () => { clearInterval(hb); if (userSse === res) userSse = null; });
      return;
    }
    if (url.includes("/contract-events")) {
      contractConnects++;
      const cid = contractConnects;
      if (process.env.RESUME_DEBUG) console.log(`[srv] contract #${cid} connect @${Date.now() % 100000}`);
      cors(res, req);
      res.writeHead(200, { "Content-Type": "text/event-stream", "Cache-Control": "no-cache" });
      // Snapshot first (the pod protocol): the fold's BUSY row for the
      // live session — the additive-pair harness shape carries the
      // harness id additively (the alias seam resolves it client-side).
      const row: Record<string, unknown> = { sessionId: SES, status: "SESSION_STATUS_BUSY", inFlightParts: [], queueDepth: 0, pendingInputs: [] };
      if (harness.internalSessionId) row.internalSessionId = harness.internalSessionId;
      res.write(`data: ${JSON.stringify({ snapshot: { atSeq: String(contractSeq), snapshot: { sessions: [row] } } })}\n\n`);
      // This connection is now the pod's live viewer (latest wins).
      contractRes = res;
      startPump();
      res.on("close", () => {
        if (process.env.RESUME_DEBUG) console.log(`[srv] contract #${cid} CLOSE @${Date.now() % 100000}`);
        if (contractRes === res) contractRes = null;
      });
      return;
    }
    if (url.endsWith("/sessions/status-snapshot") && req.method === "POST") {
      cors(res, req);
      res.writeHead(202);
      res.end();
      return;
    }
    cors(res, req);
    res.writeHead(404);
    res.end();
  });
  await new Promise<void>((resolve) => srv.listen(0, "127.0.0.1", resolve));
  const port = (srv.address() as { port: number }).port;

  return {
    port,
    stats: () => ({ contractSeq, contractConnects, userConnects }),
    publishBusyDelta: () => {
      const payload: Record<string, unknown> = { type: "session.status", workspace_id: WS, session_id: SES, status: "busy" };
      if (harness.internalSessionId) payload.internal_session_id = harness.internalSessionId;
      sendUser(payload);
    },
    publishStaleIdleFlight: () => {
      const beginId = sendUser({ type: "session.status.snapshot_begin", workspace_id: WS, snapshot_id: "f-stale" });
      const row: Record<string, unknown> = { session_id: SES, derived_busy: false, status: "idle" };
      if (harness.internalSessionId) row.internal_session_id = harness.internalSessionId;
      const snapId = sendUser({ type: "session.status.snapshot", workspace_id: WS, snapshot_id: "f-stale", data: { cursor: beginId + 1, sessions: [row] } });
      sendUser({ type: "session.status.snapshot_complete", workspace_id: WS, snapshot_id: "f-stale", snapshot_ok: true });
      void snapId;
    },
    pauseDeltas: () => { deltasPaused = true; },
    resumeDeltas: () => { deltasPaused = false; },
    close: async () => {
      if (contractTimer) clearInterval(contractTimer);
      srv.closeAllConnections?.();
      await new Promise<void>((resolve) => srv.close(() => resolve()));
    },
  };
}

/** Redirects the app at the in-test server and falls the two streams (+
 * the recheck trigger) through to it. Call AFTER setupRestMocks. */
export async function routeLiveStreams(page: Page, live: ResumeLive): Promise<void> {
  await page.route("**/env.json", (r: Route) =>
    r.fulfill({ status: 200, contentType: "application/json", body: JSON.stringify({ apiBaseUrl: `http://127.0.0.1:${live.port}/api/v1` }) }));
  await page.route(`${API}/events`, (r: Route) => r.continue());
  await page.route(`${API}/workspaces/*/contract-events`, (r: Route) => r.continue());
  await page.route(`${API}/workspaces/*/sessions/status-snapshot`, (r: Route) => r.continue());
}

export const RESUME_WS = WS;
export const RESUME_SES = SES;
export const RESUME_SES2 = SES2;

/** Opens the live session and waits for the mid-turn view to be fully
 * alive: busy badge, streaming indicator, and the first deltas rendered. */
export async function openLiveSession(page: Page): Promise<void> {
  await page.goto(`/chat/${WS}/${SES}`);
  await expect(page.getByText("prior turn").first()).toBeVisible({ timeout: 15_000 });
  const row = liveSessionRow(page);
  await expect(row.locator('[data-busy="true"]')).toBeVisible({ timeout: 10_000 });
  await expect(page.locator(".animate-bounce").first()).toBeVisible({ timeout: 10_000 });
  await expect(page.getByText(/d10\d\b/).first()).toBeVisible({ timeout: 10_000 });
}

export function liveSessionRow(page: Page) {
  return page.getByRole("button", { name: /Live session/ }).first();
}

/** The session-view contract assertion: after ANY return path, mid-turn,
 * the view shows busy (sidebar badge + streaming indicator) and deltas
 * keep streaming into the DOM — before turn end (no idle is ever
 * delivered; the fold stays BUSY throughout). The return wipes the
 * render buffer by design (the session-switch reset), so the target is
 * a delta emitted AFTER the assertion begins (the live counter plus
 * headroom — the mock emits ~1.4 deltas/s). */
export async function assertSessionViewAlive(page: Page, live: ResumeLive): Promise<void> {
  const row = liveSessionRow(page);
  await expect(row.locator('[data-busy="true"]')).toBeVisible({ timeout: 10_000 });
  await expect(page.locator(".animate-bounce").first()).toBeVisible({ timeout: 10_000 });
  const target = live.stats().contractSeq + 3;
  await expect(page.getByText(new RegExp(`\\bd${target}\\b`)).first()).toBeVisible({ timeout: 15_000 });
}
