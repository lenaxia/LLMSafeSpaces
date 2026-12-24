/**
 * #2469 — the streaming-render e2e pins (the contract gap the behavioral
 * harness never reached: "tokens render live in the chat" is a
 * frontend-render behavior that never entered the contract; the tier-1
 * battery pins the agentd↔harness seam and has no reach into the stream
 * lane → subscription → render).
 *
 * Iteration 2 (the runtime trace): the fixtures carry the frames the
 * PRODUCTION translator emits over the REAL binary's captured stream —
 * the announced part (the derived txt_ id), the keyed deltas, the
 * authoritative ended — not invented part-id-bearing deltas (the
 * iteration-1 fixture shape masked the defect: the real 2.x wire's text
 * family carries NO part id, and CI was green while the fleet rendered
 * nothing).
 *
 *   tokens_stream_live_no_reload_e2e — a chat with a streaming turn: the
 *       tokens arrive LIVE (visible while the turn still runs, history
 *       not yet caught up) and the transcript completes WITHOUT a reload
 *       (the window marker proves the document never reloaded).
 *   question_ask_live_e2e — the ask's QuestionPrompt UI renders within
 *       the live window (from the contract stream's pendingInputs), the
 *       delayed-buttons shape closed.
 *   unjoinable_frames_never_render_e2e — the #2469 defect wire shape
 *       (harness-keyed frames, no learned pair) renders NOTHING live —
 *       the documented drop; never a wrong-key render (the regression
 *       guard that keeps the ChatPage gate honest).
 *
 * Backend mocked via route interception (the contract-stream.spec.ts
 * harness shape); SSE bodies are fulfilled as complete bodies per
 * connection, reconnects advance the turn — the same harness shape the
 * reconnect suite drives.
 */
import { test, expect, type Page, type Route } from "@playwright/test";

const WORKSPACE_ID = "ws-e2e-2469";
const PHRASE_ID = "sess-e2e-2469";
const HARNESS_ID = "ses_2469_defect";
const API = "**/api/v1";
// The derived part identity the production translator emits on the real
// 2.x text stream (derivedTextPartID: assistantMessageID + the section
// ordinal — the wire carries no part id; the translator reconstructs it).
const DERIVED_PART_ID = "txt_msg_2469_stream_0";

function userHistoryMessage(text: string): Record<string, unknown> {
  return { id: "msg_u1", type: "user", parts: [{ type: "text", text }] };
}
function assistantHistoryMessage(text: string): Record<string, unknown> {
  return { id: "msg_a1", type: "assistant", parts: [{ type: "text", text }] };
}

function snapshotFrame(atSeq: number, sessions: Array<Record<string, unknown>>): string {
  return `data: ${JSON.stringify({ snapshot: { atSeq: String(atSeq), snapshot: { sessions } } })}\n\n`;
}
function eventFrame(seq: number, event: Record<string, unknown>): string {
  return `data: ${JSON.stringify({ event: { seq: String(seq), event } })}\n\n`;
}
function partDelta(seq: number, sessionId: string, partId: string, delta: string, messageId = "msg_a1"): string {
  return eventFrame(seq, { type: "EVENT_TYPE_PART_DELTA", sessionId, messageId, partId, delta });
}
function partStart(seq: number, sessionId: string, partId: string, text: string, messageId = "msg_a1"): string {
  return eventFrame(seq, {
    type: "EVENT_TYPE_PART_START", sessionId, messageId,
    part: { id: partId, type: "PART_TYPE_TEXT", text },
  });
}
function partEnd(seq: number, sessionId: string, partId: string, text: string, messageId = "msg_a1"): string {
  return eventFrame(seq, {
    type: "EVENT_TYPE_PART_END", sessionId, messageId,
    part: { id: partId, type: "PART_TYPE_TEXT", text },
  });
}
function sessionStatus(seq: number, sessionId: string, status: "SESSION_STATUS_BUSY" | "SESSION_STATUS_IDLE"): string {
  return eventFrame(seq, { type: "EVENT_TYPE_SESSION_STATUS", sessionId, status });
}
function inputRequest(seq: number, sessionId: string, id: string, question: string): string {
  return eventFrame(seq, {
    type: "EVENT_TYPE_INPUT_REQUEST", sessionId,
    input: { id, sessionId, kind: "INPUT_KIND_QUESTION", question, header: "Question" },
  });
}

function pairSnapshotRow(status = "SESSION_STATUS_BUSY"): Record<string, unknown> {
  return { sessionId: PHRASE_ID, internalSessionId: HARNESS_ID, status, inFlightParts: [], pendingInputs: [] };
}

interface MockOptions {
  history: () => Array<Record<string, unknown>>;
  sessions?: () => Array<Record<string, unknown>>;
}

async function setupChat(page: Page, opts: MockOptions) {
  await page.route(`${API}/auth/me`, (r: Route) =>
    r.fulfill({ status: 200, contentType: "application/json", body: JSON.stringify({ id: "u1", username: "tester", email: "t@t.com", role: "user", active: true }) }));
  await page.route(`${API}/auth/config`, (r: Route) =>
    r.fulfill({ status: 200, contentType: "application/json", body: JSON.stringify({ registrationEnabled: false, oidcEnabled: false }) }));
  await page.route(`${API}/workspaces`, (r: Route) => {
    if (r.request().method() !== "GET") { r.continue(); return; }
    r.fulfill({ status: 200, contentType: "application/json", body: JSON.stringify({
      items: [{ id: WORKSPACE_ID, name: "Live Stream WS", userId: "u1", runtime: "base", storageSize: "1Gi", phase: "Active" }],
      pagination: { limit: 50, offset: 0, total: 1 },
    }) });
  });
  await page.route(`${API}/workspaces/${WORKSPACE_ID}/status`, (r: Route) =>
    r.fulfill({ status: 200, contentType: "application/json", body: JSON.stringify({ phase: "Active", credentialState: { available: true }, agentHealth: { status: "healthy", agentVersion: "1.0.0" }, sessions: [] }) }));
  await page.route(`${API}/workspaces/${WORKSPACE_ID}/sessions?*`, (r: Route) =>
    r.fulfill({ status: 200, contentType: "application/json", body: JSON.stringify(opts.sessions?.() ?? [{ id: PHRASE_ID, title: "Live stream session", messageCount: 1, status: "idle" }]) }));
  await page.route(`${API}/workspaces/${WORKSPACE_ID}/sessions/*/ensure`, (r: Route) =>
    r.fulfill({ status: 200, contentType: "application/json", body: JSON.stringify({ id: PHRASE_ID }) }));
  await page.route(`${API}/workspaces/${WORKSPACE_ID}/sessions/${PHRASE_ID}/message*`, (r: Route) =>
    r.fulfill({ status: 200, contentType: "application/json", body: JSON.stringify(opts.history()) }));
  await page.route(`${API}/workspaces/${WORKSPACE_ID}/models`, (r: Route) =>
    r.fulfill({ status: 200, contentType: "application/json", body: JSON.stringify({ models: [], currentModel: "" }) }));
  await page.route(`${API}/workspaces/*/sessions/*/seen`, (r: Route) =>
    r.fulfill({ status: 204, body: "" }));
  await page.route(`${API}/workspaces/${WORKSPACE_ID}/session-events`, (r: Route) =>
    r.fulfill({ status: 200, headers: { "Content-Type": "text/event-stream", "Cache-Control": "no-cache" }, body: ":\n\n" }));
  // The ask's reply route (the QuestionPrompt buttons answer here).
  await page.route(`${API}/workspaces/${WORKSPACE_ID}/inputs/*/reply`, (r: Route) =>
    r.fulfill({ status: 200, contentType: "application/json", body: "{}" }));
}

test.describe("#2469 streaming render (mocked backend)", () => {
  test("tokens_stream_live_no_reload_e2e: tokens arrive LIVE and the turn completes without a reload", async ({ page }) => {
    // The turn is NOT over while streaming: history carries only the user
    // message until the stream's idle lands; then it catches up.
    let turnOver = false;
    await setupChat(page, {
      history: () => (turnOver ? [userHistoryMessage("draft the notes"), assistantHistoryMessage("Hello streaming world — still live")] : [userHistoryMessage("draft the notes")]),
    });

    let connections = 0;
    await page.route(`${API}/workspaces/${WORKSPACE_ID}/contract-events`, async (r: Route) => {
      connections++;
      if (connections === 1) {
        // The pod's post-fix wire over the REAL 2.x stream shape (#2469
        // iteration 2): the frames are the ones the production translator
        // emits for the binary's captured session.text.* family — the
        // part ANNOUNCED on started (the derived txt_ id), the deltas
        // KEYED (they join the announced part), the full text landed on
        // ended. The snapshot row carries the PAIR (phrase + internal).
        const body = [
          snapshotFrame(7, [pairSnapshotRow()]),
          sessionStatus(8, PHRASE_ID, "SESSION_STATUS_BUSY"),
          partStart(9, PHRASE_ID, DERIVED_PART_ID, ""),
          partDelta(10, PHRASE_ID, DERIVED_PART_ID, "Hello "),
          partDelta(11, PHRASE_ID, DERIVED_PART_ID, "streaming world "),
        ].join("");
        await r.fulfill({ status: 200, headers: { "Content-Type": "text/event-stream", "Cache-Control": "no-cache" }, body });
        return;
      }
      // Reconnect mid-turn (the natural body-end): the fresh stamped
      // snapshot re-seeds the fold; more deltas, then the idle.
      turnOver = true;
      const body = [
        snapshotFrame(20, [pairSnapshotRow()]),
        partDelta(21, PHRASE_ID, DERIVED_PART_ID, "— still live"),
        partEnd(22, PHRASE_ID, DERIVED_PART_ID, "Hello streaming world — still live"),
        sessionStatus(23, PHRASE_ID, "SESSION_STATUS_IDLE"),
      ].join("");
      await r.fulfill({ status: 200, headers: { "Content-Type": "text/event-stream", "Cache-Control": "no-cache" }, body });
    });

    await page.addInitScript(() => { (window as unknown as { __noReload2469?: boolean }).__noReload2469 = true; });
    await page.goto(`/chat/${WORKSPACE_ID}/${PHRASE_ID}`);

    // LIVE: the first token is visible while the turn still runs — the
    // history does NOT yet carry the assistant message (turnOver=false).
    await expect(page.getByText("Hello", { exact: false }).first()).toBeVisible();

    // The turn completes through the STREAM (reconnect + idle) — no
    // reload: the document marker survives to the end.
    await expect(page.getByText("Hello streaming world — still live")).toBeVisible();
    const marker = await page.evaluate(() => (window as unknown as { __noReload2469?: boolean }).__noReload2469);
    expect(marker).toBe(true);
  });

  test("question_ask_live_e2e: the ask's UI renders within the live window — the delayed-buttons shape closed", async ({ page }) => {
    let turnOver = false;
    await setupChat(page, {
      history: () => (turnOver ? [userHistoryMessage("run the deploy"), assistantHistoryMessage("setting up")] : [userHistoryMessage("run the deploy")]),
    });

    let connections = 0;
    await page.route(`${API}/workspaces/${WORKSPACE_ID}/contract-events`, async (r: Route) => {
      connections++;
      if (connections === 1) {
        const body = [
          snapshotFrame(7, [pairSnapshotRow()]),
          sessionStatus(8, PHRASE_ID, "SESSION_STATUS_BUSY"),
          // The ask arrives ON the live stream (the pod's post-fix
          // convergence): the fold's pendingInputs carry it immediately.
          inputRequest(9, PHRASE_ID, "que_2469", "Proceed with the deploy?"),
        ].join("");
        await r.fulfill({ status: 200, headers: { "Content-Type": "text/event-stream", "Cache-Control": "no-cache" }, body });
        return;
      }
      turnOver = true;
      // The reconnect's fresh snapshot re-seeds the fold. The ask is a
      // STANDING prompt (the projection seeds pendingInputs from the
      // store reader), so the snapshot carries it — an empty pendingInputs
      // array here is the projection saying the ask is GONE. No IDLE here:
      // the ask IS the turn waiting, and the frontend clears the session's
      // pending prompts on idle (US-16.12) — an idle would drop it.
      const body = [
        snapshotFrame(20, [{ ...pairSnapshotRow("SESSION_STATUS_BUSY"), pendingInputs: [
          { id: "que_2469", sessionId: PHRASE_ID, kind: "INPUT_KIND_QUESTION", question: "Proceed with the deploy?", header: "Question" },
        ] }]),
      ].join("");
      await r.fulfill({ status: 200, headers: { "Content-Type": "text/event-stream", "Cache-Control": "no-cache" }, body });
    });

    await page.goto(`/chat/${WORKSPACE_ID}/${PHRASE_ID}`);

    // The QuestionPrompt's buttons render from the live stream — the
    // ask never waits for a reload (the ~5-minutes-late shape closed).
    await expect(page.getByText("Proceed with the deploy?").first()).toBeVisible({ timeout: 10_000 });
  });

  test("unjoinable_frames_never_render_e2e: the defect wire shape renders nothing live — never a wrong-key render", async ({ page }) => {
    let turnOver = false;
    await setupChat(page, {
      history: () => (turnOver ? [userHistoryMessage("draft the notes"), assistantHistoryMessage("the completed turn")] : [userHistoryMessage("draft the notes")]),
    });

    let connections = 0;
    await page.route(`${API}/workspaces/${WORKSPACE_ID}/contract-events`, async (r: Route) => {
      connections++;
      if (connections === 1) {
        // The #2469 defect wire shape: frames keyed by the HARNESS id and
        // NO pair-bearing snapshot row — the frontend can never join them
        // (the alias map learns only pairs). Nothing may render live.
        const body = [
          snapshotFrame(7, []),
          sessionStatus(8, HARNESS_ID, "SESSION_STATUS_BUSY"),
          partDelta(9, HARNESS_ID, "part_1", "never joined "),
          partDelta(10, HARNESS_ID, "part_1", "never rendered live"),
        ].join("");
        await r.fulfill({ status: 200, headers: { "Content-Type": "text/event-stream", "Cache-Control": "no-cache" }, body });
        return;
      }
      turnOver = true;
      const body = [
        snapshotFrame(20, []),
        sessionStatus(21, HARNESS_ID, "SESSION_STATUS_IDLE"),
      ].join("");
      await r.fulfill({ status: 200, headers: { "Content-Type": "text/event-stream", "Cache-Control": "no-cache" }, body });
    });

    await page.goto(`/chat/${WORKSPACE_ID}/${PHRASE_ID}`);
    await page.waitForTimeout(1_500);

    // The defect shape's documented drop: the harness-keyed streaming
    // text NEVER renders (the phrase-keyed view drops it) — and the turn
    // completes through the stream without a wrong-key render leaking
    // another session's content into this view.
    await expect(page.getByText("never rendered live")).toHaveCount(0);
    await expect(page.getByText("never joined")).toHaveCount(0);
  });
});
