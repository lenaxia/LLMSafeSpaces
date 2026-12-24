/**
 * #2480 AUDITOR-B F1 — the render tier's PI leg (the live-render e2e
 * tier's missing harness cell).
 *
 * The audit's finding: the eight live-render e2e pins (#2469's three,
 * #2480's five render-class) drive opencode 2.x emission shapes only —
 * pi's distinct wire vocabulary (the pi-msg-N:cN keyed part identity,
 * the MESSAGE_START/END pair riding every turn, the agent_start/
 * agent_settled liveness) never crossed a render assertion; a pi-plane
 * regression that survives the fold (part-id shape, message ordering,
 * the message-pair envelope) was invisible to every tier — the exact
 * "every layer stops at its own boundary" mist, one plane further down.
 *
 * The fix per the audit's requirement: a dedicated pi-leg spec — "the
 * only per-harness delta is the frame sequence the fold consumes, and
 * each shape is already pinned by its matrix half (the Go sse-proxy
 * cells and the TS matrix legs are the fixtures' source of truth)".
 * Every frame sequence below IS that pinned emission: the production
 * translator's pi leg (the parity matrix's pi rows,
 * cmd/workspace-agentd/parity_matrix_2480_test.go pmPiTurn +
 * frontend/src/session/parity-matrix-2480.test.ts piLeg) — the keyed
 * pi-msg-1:cN content-index identity, the MESSAGE_START/END pair, the
 * liveness pair. Never invented shapes.
 *
 *   tokens_stream_live_pi_e2e — the pi-shaped streaming render: the
 *       deltas accumulate live under the keyed identity while the turn
 *       runs (the fold's keyed-accumulate arm, driven by pi's own part
 *       vocabulary), the MESSAGE pair rides (discarded by the fold's
 *       documented discard rule — the frames are carried anyway, because
 *       that is what the production emission carries), the turn
 *       completes WITHOUT a reload.
 *   sent_message_appears_live_pi_e2e — the optimistic send renders
 *       immediately (the POST /prompt round-trip hung), the pi-shaped
 *       turn streams live under the same hung POST, the reconcile lands
 *       EXACTLY ONE bubble per message (no reload).
 *   error_turn_renders_pi_e2e — the pi provider-error render: the live
 *       ERROR frame surfaces the reason immediately (pi's translation
 *       maps the provider stream error to {code:"provider_error"}), and
 *       the zero-part error-bearing turn survives the reconcile as the
 *       TurnFailureMarker (never a clean empty completion).
 *   unjoinable_frames_never_render_pi_e2e — the pi-shaped defect guard:
 *       pi frames keyed by the HARNESS id with no pair-bearing snapshot
 *       row render NOTHING live (the documented drop); never a
 *       wrong-key render.
 *
 * HONEST SCOPE NOTES (the pi leg's boundaries, stated not gestured):
 *   - the ask pins (the question card, the buttons) have NO pi leg BY
 *     PI'S OWN NATURE: pi has no in-band ask surface (§1.5 — the store
 *     reader's PendingInputs is the authoritative empty; no
 *     INPUT_REQUEST frame can exist on a pi pod), so there is no pi
 *     shape to drive.
 *   - the model-switch divider's pi shape (the to-only record) rides
 *     contract-chat-live-render-2480.spec.ts's history leg (sw_2) — the
 *     record rides the transcript, not the live stream, for BOTH
 *     harnesses (the ABI has no live switch event).
 *   - the transport is route-mocked (shapes real, transport synthetic —
 *     the documented contract-stream.spec harness shape, NOT a gap per
 *     AUDITOR-B F5); the REAL binary's live reach is the Go pin's
 *     charter (livestream_real_binary_pi_2480_test.go, F2's fill).
 *
 * Backend mocked via route interception (the contract-stream.spec.ts
 * harness shape — the same shape the landed render specs drive); SSE
 * bodies are fulfilled as complete bodies per connection and
 * reconnects advance the turn. The no-reload proof is the HONEST
 * marker: a window flag set AFTER load plus a main-frame navigation
 * counter registered after goto — a reload reddens the pin.
 */
import { test, expect, type Page, type Route } from "@playwright/test";

const WORKSPACE_ID = "ws-e2e-2480-pi";
const PHRASE_ID = "sess-e2e-2480-pi";
const HARNESS_ID = "ses_2480_pi";
const API = "**/api/v1";
// The keyed part identity the production pi translator mints
// (client_events.go: pi-msg-N:c<contentIndex> — pi's wire carries no
// ids; the translator's per-session state minted pi-msg-1 for the
// assistant message and the text family's content index is c0). The
// same identity the parity matrix's pi legs pin.
const PI_PART_ID = "pi-msg-1:c0";
const PI_MESSAGE_ID = "pi-msg-1";
const SENT = "ship the release now";
const REPLY = "Rolling the release out — the answer body";

function userHistoryMessage(id: string, text: string): Record<string, unknown> {
  return { id, type: "user", parts: [{ type: "text", text }] };
}
function assistantHistoryMessage(id: string, text: string): Record<string, unknown> {
  return { id, type: "assistant", parts: [{ type: "text", text }] };
}

function snapshotFrame(atSeq: number, sessions: Array<Record<string, unknown>>): string {
  return `data: ${JSON.stringify({ snapshot: { atSeq: String(atSeq), snapshot: { sessions } } })}\n\n`;
}
function eventFrame(seq: number, event: Record<string, unknown>): string {
  return `data: ${JSON.stringify({ event: { seq: String(seq), event } })}\n\n`;
}
function sessionStatus(seq: number, sessionId: string, status: "SESSION_STATUS_BUSY" | "SESSION_STATUS_IDLE"): string {
  return eventFrame(seq, { type: "EVENT_TYPE_SESSION_STATUS", sessionId, status });
}
// The pi message envelope: MESSAGE_START/END pair riding every turn —
// the translator emits it for every message_start/message_end record
// (the shape the TS matrix's pi leg pins). The fold's discard rule
// drops it; the frames are carried because the production emission
// carries them.
function piMessageStart(seq: number, sessionId: string): string {
  return eventFrame(seq, { type: "EVENT_TYPE_MESSAGE_START", sessionId, messageId: PI_MESSAGE_ID });
}
function piMessageEnd(seq: number, sessionId: string): string {
  return eventFrame(seq, { type: "EVENT_TYPE_MESSAGE_END", sessionId, messageId: PI_MESSAGE_ID });
}
function partStart(seq: number, sessionId: string, partId: string, text: string): string {
  return eventFrame(seq, {
    type: "EVENT_TYPE_PART_START", sessionId, messageId: PI_MESSAGE_ID,
    part: { id: partId, type: "PART_TYPE_TEXT", text },
  });
}
function partDelta(seq: number, sessionId: string, partId: string, delta: string): string {
  return eventFrame(seq, { type: "EVENT_TYPE_PART_DELTA", sessionId, messageId: PI_MESSAGE_ID, partId, delta });
}
function partEnd(seq: number, sessionId: string, partId: string, text: string): string {
  return eventFrame(seq, {
    type: "EVENT_TYPE_PART_END", sessionId, messageId: PI_MESSAGE_ID,
    part: { id: partId, type: "PART_TYPE_TEXT", text },
  });
}
// The failure: pi's translation maps the provider stream error to
// EVENT_TYPE_ERROR with the {code, message} envelope (client_events.go's
// ameError arm — code "provider_error").
function errorEvent(seq: number, sessionId: string, code: string, message: string): string {
  return eventFrame(seq, { type: "EVENT_TYPE_ERROR", sessionId, error: { code, message } });
}

function pairSnapshotRow(status = "SESSION_STATUS_BUSY"): Record<string, unknown> {
  return { sessionId: PHRASE_ID, internalSessionId: HARNESS_ID, status, inFlightParts: [], pendingInputs: [] };
}

const SSE_HEADERS = { "Content-Type": "text/event-stream", "Cache-Control": "no-cache" };

function fulfillSSE(r: Route, body: string): Promise<void> {
  return r.fulfill({ status: 200, headers: SSE_HEADERS, body }).then(() => undefined);
}

interface MockOptions {
  history: () => Array<Record<string, unknown>>;
}

async function setupChat(page: Page, opts: MockOptions) {
  await page.route(`${API}/auth/me`, (r: Route) =>
    r.fulfill({ status: 200, contentType: "application/json", body: JSON.stringify({ id: "u1", username: "tester", email: "t@t.com", role: "user", active: true }) }));
  await page.route(`${API}/auth/config`, (r: Route) =>
    r.fulfill({ status: 200, contentType: "application/json", body: JSON.stringify({ registrationEnabled: false, oidcEnabled: false }) }));
  await page.route(`${API}/workspaces`, (r: Route) => {
    if (r.request().method() !== "GET") { r.continue(); return; }
    r.fulfill({ status: 200, contentType: "application/json", body: JSON.stringify({
      items: [{ id: WORKSPACE_ID, name: "Chat Live Render PI WS", userId: "u1", runtime: "base", storageSize: "1Gi", phase: "Active" }],
      pagination: { limit: 50, offset: 0, total: 1 },
    }) });
  });
  await page.route(`${API}/workspaces/${WORKSPACE_ID}/status`, (r: Route) =>
    r.fulfill({ status: 200, contentType: "application/json", body: JSON.stringify({ phase: "Active", credentialState: { available: true }, agentHealth: { status: "healthy", agentVersion: "1.10.0" }, sessions: [] }) }));
  await page.route(`${API}/workspaces/${WORKSPACE_ID}/sessions?*`, (r: Route) =>
    r.fulfill({ status: 200, contentType: "application/json", body: JSON.stringify([{ id: PHRASE_ID, title: "Chat live render pi session", messageCount: 1, status: "idle" }]) }));
  await page.route(`${API}/workspaces/${WORKSPACE_ID}/sessions/*/ensure`, (r: Route) =>
    r.fulfill({ status: 200, contentType: "application/json", body: JSON.stringify({ id: PHRASE_ID }) }));
  await page.route(`${API}/workspaces/${WORKSPACE_ID}/sessions/${PHRASE_ID}/message*`, (r: Route) =>
    r.fulfill({ status: 200, contentType: "application/json", body: JSON.stringify(opts.history()) }));
  await page.route(`${API}/workspaces/${WORKSPACE_ID}/models`, (r: Route) =>
    r.fulfill({ status: 200, contentType: "application/json", body: JSON.stringify({ models: [], currentModel: "" }) }));
  await page.route(`${API}/workspaces/*/sessions/*/seen`, (r: Route) =>
    r.fulfill({ status: 204, body: "" }));
  await page.route(`${API}/workspaces/${WORKSPACE_ID}/session-events`, (r: Route) =>
    r.fulfill({ status: 200, headers: SSE_HEADERS, body: ":\n\n" }));
}

/** Registers the honest no-reload instrumentation (the 2480 spec's
 * pattern): the window flag is set AFTER load and main-frame
 * navigations are counted from now on. */
function noReloadProbe(page: Page): { read: () => Promise<{ marker: unknown; navigations: number }> } {
  let navigations = 0;
  page.on("framenavigated", (frame) => {
    if (frame === page.mainFrame()) navigations++;
  });
  return {
    read: async () => ({
      marker: await page.evaluate(() => (window as unknown as { __chatLive2480Pi?: boolean }).__chatLive2480Pi),
      navigations,
    }),
  };
}
function armNoReloadMarker(page: Page): Promise<void> {
  return page.evaluate(() => {
    (window as unknown as { __chatLive2480Pi?: boolean }).__chatLive2480Pi = true;
  });
}

test.describe("#2480 F1 — the render tier's pi leg (mocked backend)", () => {
  test("tokens_stream_live_pi_e2e: the pi-shaped turn streams live under its keyed identity and completes without a reload", async ({ page }) => {
    // The turn is NOT over while streaming: history carries only the
    // user message until the stream's idle lands; then it catches up.
    let turnOver = false;
    await setupChat(page, {
      history: () => (turnOver
        ? [userHistoryMessage("msg_u1", "draft the notes"), assistantHistoryMessage("msg_a1", "Hey streaming world — still live")]
        : [userHistoryMessage("msg_u1", "draft the notes")]),
    });

    let connections = 0;
    await page.route(`${API}/workspaces/${WORKSPACE_ID}/contract-events`, async (r: Route) => {
      connections++;
      if (!turnOver) {
        // The live window (every reconnect re-serves it until the test
        // flips the phase): the pod's post-fix wire over the REAL pi
        // family's emission — the part ANNOUNCED on the keyed
        // pi-msg-1:c0 identity, the first deltas KEYED, the
        // MESSAGE_START pair riding the turn (the fold's documented
        // discard). Deliberately NO tail and NO part end here: the
        // accumulated partial is the mid-turn discriminator — it can
        // only render through the fold's keyed-append arm, never
        // through a boundary flush (the #2469 lesson; the born-red A/B
        // in the lane worklog reddens exactly here). The snapshot row
        // carries the PAIR (phrase + internal).
        const body = [
          snapshotFrame(7, [pairSnapshotRow()]),
          sessionStatus(8, PHRASE_ID, "SESSION_STATUS_BUSY"),
          piMessageStart(9, PHRASE_ID),
          partStart(10, PHRASE_ID, PI_PART_ID, ""),
          partDelta(11, PHRASE_ID, PI_PART_ID, "Hey "),
          partDelta(12, PHRASE_ID, PI_PART_ID, "streaming world "),
        ].join("");
        await fulfillSSE(r, body);
        return;
      }
      // The end phase (the test flips it after the mid-turn assert):
      // the fresh stamped snapshot re-seeds the fold; the rest of the
      // stream, the authoritative end + the message envelope's close +
      // the liveness pair's idle arm.
      const body = [
        snapshotFrame(20, [pairSnapshotRow()]),
        partDelta(21, PHRASE_ID, PI_PART_ID, "— still live"),
        partEnd(22, PHRASE_ID, PI_PART_ID, "Hey streaming world — still live"),
        piMessageEnd(23, PHRASE_ID),
        sessionStatus(24, PHRASE_ID, "SESSION_STATUS_IDLE"),
      ].join("");
      await fulfillSSE(r, body);
    });

    await page.goto(`/chat/${WORKSPACE_ID}/${PHRASE_ID}`);
    await armNoReloadMarker(page);
    const probe = noReloadProbe(page);

    // LIVE MID-TURN: the accumulated partial is visible while the turn
    // still runs — the history does NOT yet carry the assistant message
    // and no boundary frame has landed, so any render here is the fold's
    // keyed-append work over the pi part vocabulary. A pi-plane part
    // regression (the keyed identity dropped, the deltas unkeyed)
    // renders NOTHING here — the exact pre-#2475 symptom, one harness
    // over.
    await expect(page.getByText("Hey streaming world").first()).toBeVisible({ timeout: 10_000 });

    // The turn completes through the STREAM (reconnect + the
    // authoritative PART_END + idle) — no reload; exactly one bubble.
    // The end window clears the SSE connection's own reconnect backoff
    // cap (sseConnection.ts: 30s max) — the live window's reconnect
    // loop climbed the ladder before the phase flipped.
    turnOver = true;
    await expect(page.getByText("Hey streaming world — still live").first()).toBeVisible({ timeout: 45_000 });
    await expect.poll(() => page.getByText("Hey streaming world — still live").count(), { timeout: 45_000 }).toBe(1);

    const { marker, navigations } = await probe.read();
    expect(marker).toBe(true);
    expect(navigations).toBe(0);
  });

  test("sent_message_appears_live_pi_e2e: the optimistic send renders immediately, the pi turn streams live, the reconcile lands exactly one bubble", async ({ page }) => {
    let turnOver = false;
    await setupChat(page, {
      history: () => (turnOver
        ? [userHistoryMessage("msg_u0", "import the plan"), userHistoryMessage("msg_u2", SENT), assistantHistoryMessage("msg_a2", REPLY)]
        : [userHistoryMessage("msg_u0", "import the plan")]),
    });

    // The POST /prompt round-trip is deliberately HUNG: the sent message
    // must render WITHOUT waiting for it (the #2469 owner symptom's
    // message-appearance class, driven over the pi leg).
    let promptPosts = 0;
    await page.route(`${API}/workspaces/${WORKSPACE_ID}/sessions/${PHRASE_ID}/prompt`, async (r: Route) => {
      promptPosts++;
      sent = true;
      void r;
      await new Promise<never>(() => {});
    });

    let sent = false;
    const contractBody = (): string => {
      if (!sent) {
        return snapshotFrame(1, [pairSnapshotRow("SESSION_STATUS_IDLE")]);
      }
      if (!turnOver) {
        // The pod's post-fix wire over the REAL pi family: the pi part
        // announced on the keyed identity, the deltas KEYED, the message
        // envelope open.
        return [
          snapshotFrame(7, [pairSnapshotRow()]),
          sessionStatus(8, PHRASE_ID, "SESSION_STATUS_BUSY"),
          piMessageStart(9, PHRASE_ID),
          partStart(10, PHRASE_ID, PI_PART_ID, ""),
          partDelta(11, PHRASE_ID, PI_PART_ID, "Rolling the release"),
        ].join("");
      }
      return [
        snapshotFrame(20, [pairSnapshotRow()]),
        partEnd(21, PHRASE_ID, PI_PART_ID, REPLY),
        piMessageEnd(22, PHRASE_ID),
        sessionStatus(23, PHRASE_ID, "SESSION_STATUS_IDLE"),
      ].join("");
    };
    await page.route(`${API}/workspaces/${WORKSPACE_ID}/contract-events`, async (r: Route) => {
      await fulfillSSE(r, contractBody());
    });

    await page.goto(`/chat/${WORKSPACE_ID}/${PHRASE_ID}`);
    await armNoReloadMarker(page);
    const probe = noReloadProbe(page);

    const textarea = page.getByRole("textbox");
    await expect(textarea).toBeVisible();
    await textarea.fill(SENT);
    await textarea.press("Control+Enter");

    // The send left the composer (the hung POST proves the round-trip
    // is in flight) and the sent message renders IMMEDIATELY.
    await expect.poll(() => promptPosts, { timeout: 10_000 }).toBe(1);
    await expect(page.getByText(SENT).first()).toBeVisible({ timeout: 10_000 });

    // The turn streams over the contract stream (the pi leg): the
    // reply's tokens render LIVE while the POST is still hung.
    await expect(page.getByText("Rolling the release").first()).toBeVisible({ timeout: 15_000 });

    // The turn completes through the stream (reconnect + the
    // authoritative PART_END + idle): EXACTLY ONE bubble per message.
    turnOver = true;
    await expect.poll(() => page.getByText(SENT).count(), { timeout: 15_000 }).toBe(1);
    await expect(page.getByText(REPLY).first()).toBeVisible();
    await expect.poll(() => page.getByText(REPLY).count(), { timeout: 15_000 }).toBe(1);

    const { marker, navigations } = await probe.read();
    expect(marker).toBe(true);
    expect(navigations).toBe(0);
  });

  test("error_turn_renders_pi_e2e: the pi provider error renders live and the zero-part turn survives as the failure marker", async ({ page }) => {
    // The turn FAILS before any content: pi's translation maps the
    // provider stream error to EVENT_TYPE_ERROR with the
    // {code:"provider_error"} envelope mid-turn. The zero-part
    // error-bearing turn must survive the stream-driven reconcile as
    // the TurnFailureMarker with the verbatim reason.
    let turnOver = false;
    const VERBATIM = "529 529 overloaded";
    await setupChat(page, {
      history: () => (turnOver
        ? [
            userHistoryMessage("msg_u6", "draft the notes"),
            { id: "msg_a6", type: "assistant", parts: [], error: { code: "provider_error", message: VERBATIM } },
          ]
        : [userHistoryMessage("msg_u6", "draft the notes")]),
    });

    let connections = 0;
    await page.route(`${API}/workspaces/${WORKSPACE_ID}/contract-events`, async (r: Route) => {
      connections++;
      if (connections <= 2) {
        // The live window: the turn goes BUSY, no parts stream, the
        // provider error arrives on the wire — pi's translation shape
        // (the ameError arm's envelope), the same surface the 2480
        // spec's opencode leg drives.
        const body = [
          snapshotFrame(7, [pairSnapshotRow()]),
          sessionStatus(8, PHRASE_ID, "SESSION_STATUS_BUSY"),
          errorEvent(9, PHRASE_ID, "provider_error", VERBATIM),
        ].join("");
        await fulfillSSE(r, body);
        return;
      }
      turnOver = true;
      const body = [
        snapshotFrame(20, [pairSnapshotRow()]),
        sessionStatus(21, PHRASE_ID, "SESSION_STATUS_IDLE"),
      ].join("");
      await fulfillSSE(r, body);
    });

    await page.goto(`/chat/${WORKSPACE_ID}/${PHRASE_ID}`);
    await armNoReloadMarker(page);
    const probe = noReloadProbe(page);

    // LIVE: the error renders within the live window — the verbatim
    // reason is visible while the turn is still in flight. Never
    // silence.
    await expect(page.getByText(/529 529 overloaded/).first()).toBeVisible({ timeout: 10_000 });

    // The turn completes through the stream; the zero-part error-bearing
    // turn SURVIVES the reconcile as the TurnFailureMarker.
    await expect(page.getByTestId("turn-failure").first()).toBeVisible({ timeout: 15_000 });
    await expect(page.getByTestId("turn-failure")).toHaveCount(1);
    await expect(page.getByTestId("turn-failure")).toContainText("Turn failed");
    await expect(page.getByTestId("turn-failure")).toContainText(VERBATIM);
    await expect(page.getByText("draft the notes").first()).toBeVisible();

    const { marker, navigations } = await probe.read();
    expect(marker).toBe(true);
    expect(navigations).toBe(0);
  });

  test("unjoinable_frames_never_render_pi_e2e: the pi-shaped defect wire renders nothing live — never a wrong-key render", async ({ page }) => {
    let turnOver = false;
    await setupChat(page, {
      history: () => (turnOver ? [userHistoryMessage("msg_u1", "draft the notes"), assistantHistoryMessage("msg_a1", "the completed turn")] : [userHistoryMessage("msg_u1", "draft the notes")]),
    });

    let connections = 0;
    await page.route(`${API}/workspaces/${WORKSPACE_ID}/contract-events`, async (r: Route) => {
      connections++;
      if (connections <= 2) {
        // The pi-shaped defect wire: frames keyed by the HARNESS id and
        // NO pair-bearing snapshot row — the frontend can never join
        // them (the alias map learns only pairs). The frames carry the
        // keyed pi identity (the production emission's part vocabulary)
        // — the drop is the alias's, not the ids'. Nothing may render
        // live.
        const body = [
          snapshotFrame(7, []),
          sessionStatus(8, HARNESS_ID, "SESSION_STATUS_BUSY"),
          partDelta(9, HARNESS_ID, PI_PART_ID, "never joined "),
          partDelta(10, HARNESS_ID, PI_PART_ID, "never rendered live"),
        ].join("");
        await fulfillSSE(r, body);
        return;
      }
      turnOver = true;
      const body = [
        snapshotFrame(20, []),
        sessionStatus(21, HARNESS_ID, "SESSION_STATUS_IDLE"),
      ].join("");
      await fulfillSSE(r, body);
    });

    await page.goto(`/chat/${WORKSPACE_ID}/${PHRASE_ID}`);
    await page.waitForTimeout(1_500);

    // The defect shape's documented drop: the harness-keyed streaming
    // text NEVER renders (the phrase-keyed view drops it) — and the
    // turn completes through the stream without a wrong-key render
    // leaking another session's content into this view.
    await expect(page.getByText("never rendered live")).toHaveCount(0);
    await expect(page.getByText("never joined")).toHaveCount(0);
  });
});
