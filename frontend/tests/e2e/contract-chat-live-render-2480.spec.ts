/**
 * #2480 G2 — the e2e chat-live expansion (the render-class behaviors the
 * e2e tier never covered: the tier was one streaming-render spec thin —
 * contract-stream-live-render-2469.spec.ts — while the chat's other live
 * render behaviors carried NO e2e pins).
 *
 * The #2469 iteration-2 lesson governs every fixture here (the
 * fake-harness lesson: the fake never exercises the real stream's shape —
 * CI was green over the fake while the fleet broke): the fixtures carry
 * the frames the PRODUCTION translator emits over the REAL binary's
 * captured stream —
 *
 *   - the text stream: the ANNOUNCED part (the derived txt_ identity —
 *     assistantMessageID + ordinal; the real 2.x session.text.* family
 *     carries NO part id and the translator reconstructs it), the deltas
 *     KEYED to that identity, the authoritative ended with the full text;
 *   - the landed user echo: MESSAGE_START carrying the USER message (the
 *     real binary's message-updated for the persisted send);
 *   - the ask: the questions payload riding the TOOL part's input (the
 *     real session.tool.input.ended's JSON text — bytes on the ABI wire,
 *     base64 in protojson, exactly what the production emission serves),
 *     plus the INPUT_REQUEST frame (kind/header/question/options) the
 *     answerable prompt renders from;
 *   - the failure: EVENT_TYPE_ERROR with the {code, message} envelope the
 *     translator maps from the real session.error payload, and the
 *     zero-part error-bearing history record (pkg/session.Message.Error —
 *     deliberately not a PartType) the API serves after the turn;
 *   - the model switch: the MESSAGE_TYPE_MODEL_SWITCH record (the from+to
 *     shape and the pi store's to-only shape) riding the transcript.
 *
 * Behaviors (the #2480 gap inventory's render classes; each pin born-red —
 * the mutation A/B is recorded in the lane worklog):
 *
 *   sent_message_appears_live_e2e — the composer's send renders the sent
 *       message IMMEDIATELY (the optimistic bubble, visible while the
 *       POST /prompt round-trip is still in flight), the landed user echo
 *       reconciles the optimistic twin to EXACTLY ONE bubble, and the
 *       turn completes through the stream without a reload.
 *   question_tool_card_never_json_dump_e2e — a question-shaped tool part
 *       (the real ask wire: the questions payload riding the tool input,
 *       both live on the stream and in history) renders the STRUCTURED
 *       question card, never the ✗+raw-JSON dump.
 *   ask_buttons_render_live_e2e — the ask's OPTION BUTTONS render within
 *       the live window (the delayed-buttons shape closed) and the ask is
 *       answerable from that window (the reply POST fires with the
 *       selections).
 *   error_turn_renders_e2e — the error-bearing turn renders: the live
 *       ERROR frame surfaces the reason immediately (the ⚠️ bubble, never
 *       silence), and the zero-part error-bearing turn survives the
 *       stream-driven reconcile as the TurnFailureMarker with the
 *       verbatim reason — never a clean empty completion.
 *   model_switch_divider_renders_e2e — the model_switch record renders
 *       the system divider (both wire shapes) through the stream-driven
 *       reconcile — attributable in the transcript without a reload,
 *       never silently swallowed.
 *
 * Backend mocked via route interception (the contract-stream.spec.ts
 * harness shape — the same shape the landed #2469 render spec drives);
 * SSE bodies are fulfilled as complete bodies per connection and
 * reconnects advance the turn. Every body opens with a snapshot frame
 * (the protocol rule); every snapshot row carries the PAIR (phrase +
 * internal) the frontend's join requires. The no-reload proof is the
 * HONEST marker: a window flag set AFTER load — an addInitScript marker
 * re-arms on every reload and proves nothing — plus a main-frame
 * navigation counter registered after goto; a reload reddens the pin.
 */
import { test, expect, type Page, type Route } from "@playwright/test";

const WORKSPACE_ID = "ws-e2e-2480";
const PHRASE_ID = "sess-e2e-2480";
const HARNESS_ID = "ses_2480_live";
const API = "**/api/v1";
// The derived part identity the production translator emits on the real
// 2.x text stream (derivedTextPartID: assistantMessageID + the section
// ordinal — the wire carries no part id; the translator reconstructs it).
const DERIVED_PART_ID = "txt_msg_2480_stream_0";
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
function partStart(seq: number, sessionId: string, partId: string, text: string, messageId = "msg_a2"): string {
  return eventFrame(seq, {
    type: "EVENT_TYPE_PART_START", sessionId, messageId,
    part: { id: partId, type: "PART_TYPE_TEXT", text },
  });
}
function partDelta(seq: number, sessionId: string, partId: string, delta: string, messageId = "msg_a2"): string {
  return eventFrame(seq, { type: "EVENT_TYPE_PART_DELTA", sessionId, messageId, partId, delta });
}
function partEnd(seq: number, sessionId: string, partId: string, text: string, messageId = "msg_a2"): string {
  return eventFrame(seq, {
    type: "EVENT_TYPE_PART_END", sessionId, messageId,
    part: { id: partId, type: "PART_TYPE_TEXT", text },
  });
}
// The landed user echo: the real binary's message-updated for the persisted
// send, announced by the translator as MESSAGE_START with the USER message.
function messageStart(seq: number, sessionId: string, messageId: string, text: string): string {
  return eventFrame(seq, {
    type: "EVENT_TYPE_MESSAGE_START", sessionId,
    message: {
      id: messageId, sessionId, type: "MESSAGE_TYPE_USER",
      parts: [{ id: `p_${messageId}`, type: "PART_TYPE_TEXT", text }],
    },
  });
}
// The real ask wire: the questions payload rides the TOOL part's input.
// On the ABI wire the input is BYTES (the real session.tool.input.ended's
// JSON text); protojson carries bytes base64 — exactly what the
// production emission serves and the browser's fromJson decodes.
function base64Of(value: unknown): string {
  return Buffer.from(JSON.stringify(value)).toString("base64");
}
function toolPartStart(seq: number, sessionId: string, callId: string, name: string, input: unknown, messageId: string): string {
  return eventFrame(seq, {
    type: "EVENT_TYPE_PART_START", sessionId, messageId, partId: callId,
    part: {
      id: callId, type: "PART_TYPE_TOOL",
      tool: { callId, name, input: base64Of(input), state: { status: "TOOL_STATUS_RUNNING" } },
    },
  });
}
// The answerable ask: the INPUT_REQUEST frame (kind/header/question/options)
// the QuestionPrompt renders from, mid-turn.
function inputRequest(seq: number, sessionId: string, id: string, question: string, options: Array<{ label: string; description: string }>): string {
  return eventFrame(seq, {
    type: "EVENT_TYPE_INPUT_REQUEST", sessionId,
    input: { id, sessionId, kind: "INPUT_KIND_QUESTION", question, header: "Question", options },
  });
}
// The failure: the real session.error payload ({type, message}) mapped by
// the translator to EVENT_TYPE_ERROR with the {code, message} envelope.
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
      items: [{ id: WORKSPACE_ID, name: "Chat Live Render WS", userId: "u1", runtime: "base", storageSize: "1Gi", phase: "Active" }],
      pagination: { limit: 50, offset: 0, total: 1 },
    }) });
  });
  await page.route(`${API}/workspaces/${WORKSPACE_ID}/status`, (r: Route) =>
    r.fulfill({ status: 200, contentType: "application/json", body: JSON.stringify({ phase: "Active", credentialState: { available: true }, agentHealth: { status: "healthy", agentVersion: "1.0.0" }, sessions: [] }) }));
  await page.route(`${API}/workspaces/${WORKSPACE_ID}/sessions?*`, (r: Route) =>
    r.fulfill({ status: 200, contentType: "application/json", body: JSON.stringify(opts.sessions?.() ?? [{ id: PHRASE_ID, title: "Chat live render session", messageCount: 1, status: "idle" }]) }));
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
  // The ask's reply route — the REAL route questionReply POSTs
  // (/question/:id/reply, inputApi.questionReply), not an inputs/* path.
  await page.route(`${API}/workspaces/${WORKSPACE_ID}/question/*/reply`, (r: Route) =>
    r.fulfill({ status: 200, contentType: "application/json", body: "{}" }));
  await page.route(`${API}/workspaces/${WORKSPACE_ID}/question/*/reject`, (r: Route) =>
    r.fulfill({ status: 200, contentType: "application/json", body: "{}" }));
}

/** Registers the honest no-reload instrumentation: the window flag is set
 * AFTER load (an addInitScript flag would re-arm on reload and prove
 * nothing) and main-frame navigations are counted from now on. Returns a
 * read() that the spec asserts at the end: flag true, navigations 0. */
function noReloadProbe(page: Page): { read: () => Promise<{ marker: unknown; navigations: number }> } {
  let navigations = 0;
  page.on("framenavigated", (frame) => {
    if (frame === page.mainFrame()) navigations++;
  });
  return {
    read: async () => ({
      marker: await page.evaluate(() => (window as unknown as { __chatLive2480?: boolean }).__chatLive2480),
      navigations,
    }),
  };
}
function armNoReloadMarker(page: Page): Promise<void> {
  return page.evaluate(() => {
    (window as unknown as { __chatLive2480?: boolean }).__chatLive2480 = true;
  });
}

test.describe("#2480 chat-live render expansion (mocked backend)", () => {
  test("sent_message_appears_live_e2e: the sent message renders immediately (no reload) and the echo reconciles to exactly one bubble", async ({ page }) => {
    // The turn is NOT over while streaming: history carries only the
    // pre-existing turn until the stream's idle lands; then it catches up
    // with the authoritative pair (user echo + assistant reply).
    let turnOver = false;
    await setupChat(page, {
      history: () => (turnOver
        ? [userHistoryMessage("msg_u0", "import the plan"), userHistoryMessage("msg_u2", SENT), assistantHistoryMessage("msg_a2", REPLY)]
        : [userHistoryMessage("msg_u0", "import the plan")]),
    });

    // The POST /prompt round-trip is deliberately HUNG: the sent message
    // must render WITHOUT waiting for it. The failure shape this pin owns
    // (the #2469 owner symptom's message-appearance class — "new messages
    // don't appear until completed + reload") is the sent message waiting
    // for the round-trip/history; over a hung POST that shape renders
    // nothing and reddens the pin.
    let promptPosts = 0;
    await page.route(`${API}/workspaces/${WORKSPACE_ID}/sessions/${PHRASE_ID}/prompt`, async (r: Route) => {
      promptPosts++;
      sent = true; // the send left the composer — the stream goes BUSY
      void r; // the request is captured and deliberately HUNG (see below)
      await new Promise<never>(() => {}); // hold — the round-trip never completes
    });

    // Phase-gated contract stream: IDLE until the send leaves the
    // composer, the live mid-turn body while the turn runs, the end body
    // once the test flips turnOver after the live-window assertions.
    let sent = false;
    const contractBody = (): string => {
      if (!sent) {
        return snapshotFrame(1, [pairSnapshotRow("SESSION_STATUS_IDLE")]);
      }
      if (!turnOver) {
        // The pod's post-fix wire over the REAL 2.x stream shape: the
        // echo announced (MESSAGE_START, USER), the part ANNOUNCED on
        // the derived txt_ id, the deltas KEYED. The snapshot row
        // carries the PAIR (phrase + internal).
        return [
          snapshotFrame(7, [pairSnapshotRow()]),
          sessionStatus(8, PHRASE_ID, "SESSION_STATUS_BUSY"),
          messageStart(9, PHRASE_ID, "msg_u2", SENT),
          partStart(10, PHRASE_ID, DERIVED_PART_ID, ""),
          partDelta(11, PHRASE_ID, DERIVED_PART_ID, "Rolling the release"),
        ].join("");
      }
      return [
        snapshotFrame(20, [pairSnapshotRow()]),
        partEnd(21, PHRASE_ID, DERIVED_PART_ID, REPLY),
        sessionStatus(22, PHRASE_ID, "SESSION_STATUS_IDLE"),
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
    // Desktop composer binding: Enter is newline, Ctrl+Enter sends.
    await textarea.press("Control+Enter");

    // The send left the composer (the hung POST proves the round-trip is
    // in flight) and the sent message renders IMMEDIATELY — history does
    // NOT yet carry it, so any render here is the optimistic one.
    await expect.poll(() => promptPosts, { timeout: 10_000 }).toBe(1);
    await expect(page.getByText(SENT).first()).toBeVisible({ timeout: 10_000 });

    // The turn streams over the contract stream: the reply's tokens
    // render LIVE while the POST is still hung (never waits for the
    // round-trip) — the live window carries the keyed deltas' partial.
    await expect(page.getByText("Rolling the release").first()).toBeVisible({ timeout: 15_000 });

    // The turn completes through the stream (reconnect + the
    // authoritative PART_END + idle): the landed user echo reconciles the
    // optimistic twin — EXACTLY ONE bubble, no dup (the redelivery
    // storm's render shape never appears).
    turnOver = true;
    await expect
      .poll(() => page.getByText(SENT).count(), { timeout: 15_000 })
      .toBe(1);
    await expect(page.getByText(REPLY).first()).toBeVisible();
    await expect
      .poll(() => page.getByText(REPLY).count(), { timeout: 15_000 })
      .toBe(1);

    // No reload: the after-load marker survives (a reload would wipe it —
    // nothing re-arms it) and zero main-frame navigations since goto.
    const { marker, navigations } = await probe.read();
    expect(marker).toBe(true);
    expect(navigations).toBe(0);
  });

  test("question_tool_card_never_json_dump_e2e: the question-shaped tool part renders the structured card — never the ✗+JSON dump", async ({ page }) => {
    // History already carries the owner's exact reported shape: an ask
    // tool part in the ERROR arm whose input carries the questions
    // payload ({questions: [...]} — the real session.tool.input.ended's
    // JSON). Pre-fix this rendered the ✗ error-arm marker followed by the
    // literal questions JSON blob.
    let turnOver = false;
    const HIST_ASK = {
      questions: [
        { header: "Deployment", question: "Which environment should the release target?", options: ["staging", "production", "abort"] },
      ],
    };
    await setupChat(page, {
      history: () => {
        const histAsk = {
          id: "msg_a_hist", type: "assistant",
          parts: [{
            type: "tool",
            tool: {
              callId: "call_ask_hist",
              name: "question",
              input: HIST_ASK,
              state: { status: "error", error: "ask unresolved: session lost" },
            },
          }],
        };
        // After the turn, the store carries the live ask's TRANSCRIPT
        // record (the ask tool part, completed) beside the owner's
        // error-arm ask — both real wire shapes persist in the transcript.
        const completed = turnOver ? [{
          id: "msg_a4", type: "assistant",
          parts: [{
            type: "tool",
            tool: {
              callId: "call_ask_live",
              name: "ask_user",
              input: { question: "Proceed with the rollback?", options: ["yes", "no"] },
              state: { status: "completed" },
            },
          }],
        }] : [];
        return [userHistoryMessage("msg_u0", "run the deploy"), histAsk, ...completed];
      },
    });

    let connections = 0;
    await page.route(`${API}/workspaces/${WORKSPACE_ID}/contract-events`, async (r: Route) => {
      connections++;
      if (connections <= 2) {
        // The live window (both StrictMode mounts seed): a SECOND ask —
        // the single bare question object, the other real payload shape —
        // arrives ON the stream mid-turn as the tool part the production
        // emission serves (input bytes → base64 in protojson).
        const body = [
          snapshotFrame(7, [pairSnapshotRow()]),
          sessionStatus(8, PHRASE_ID, "SESSION_STATUS_BUSY"),
          toolPartStart(9, PHRASE_ID, "call_ask_live", "ask_user", { question: "Proceed with the rollback?", options: ["yes", "no"] }, "msg_a4"),
        ].join("");
        await fulfillSSE(r, body);
        return;
      }
      turnOver = true;
      const body = [
        snapshotFrame(20, [pairSnapshotRow()]),
        partEnd(21, PHRASE_ID, DERIVED_PART_ID, "the turn completed"),
        sessionStatus(22, PHRASE_ID, "SESSION_STATUS_IDLE"),
      ].join("");
      await fulfillSSE(r, body);
    });

    await page.goto(`/chat/${WORKSPACE_ID}/${PHRASE_ID}`);
    await armNoReloadMarker(page);
    const probe = noReloadProbe(page);

    // LIVE: the in-flight ask's STRUCTURED card renders within the live
    // window — the QuestionPrompt's presentation vocabulary (the
    // question, the option chips), from the REAL wire's tool-part shape.
    // (The history ask's card — 3 options — renders beside it.)
    const liveCard = page.getByTestId("question-tool-card").filter({ hasText: "Proceed with the rollback?" });
    await expect(liveCard).toBeVisible({ timeout: 10_000 });
    await expect(liveCard.getByTestId("question-tool-card-option")).toHaveCount(2);
    await expect(page.getByTestId("question-tool-card-option")).toHaveCount(5);

    // The turn completes through the stream; history owns the transcript
    // and the OWNER'S reported shape (the error-arm ask) still renders
    // the structured card with the header/question/options preserved.
    await expect(page.getByText("Which environment should the release target?")).toBeVisible({ timeout: 15_000 });
    await expect(page.getByTestId("question-tool-card")).toHaveCount(2);
    await expect(page.getByTestId("question-tool-card-option")).toHaveCount(5);
    // The ask's terminal state still surfaces (the sibling error block).
    await expect(page.getByText(/ask unresolved: session lost/).first()).toBeVisible();

    // The dump is gone: the literal JSON blob never renders as text (the
    // pre-fix arm dumped JSON.stringify(input) — the quoted key leaked
    // into the transcript).
    const bodyText = await page.locator("body").textContent();
    expect(bodyText).not.toContain('"questions"');
    expect(bodyText).not.toContain('"question":');

    // No reload: the history ask rendered through the stream-driven
    // reconcile — the card never waited for a document reload.
    const { marker, navigations } = await probe.read();
    expect(marker).toBe(true);
    expect(navigations).toBe(0);
  });

  test("ask_buttons_render_live_e2e: the ask's option buttons render within the live window and answer it", async ({ page }) => {
    // The turn is NOT over while the ask is pending: history carries only
    // the user message — the ask's UI (and its BUTTONS) must render from
    // the LIVE INPUT_REQUEST frame alone, never wait for a reload (the
    // delayed-buttons shape: the options were the late part).
    let turnOver = false;
    await setupChat(page, {
      history: () => (turnOver
        ? [userHistoryMessage("msg_u1", "run the deploy"), assistantHistoryMessage("msg_a5", "setting up")]
        : [userHistoryMessage("msg_u1", "run the deploy")]),
    });

    let connections = 0;
    await page.route(`${API}/workspaces/${WORKSPACE_ID}/contract-events`, async (r: Route) => {
      connections++;
      if (connections <= 2) {
        // The snapshot row carries NO pending inputs — the ask exists
        // ONLY as the live INPUT_REQUEST frame. Its OPTION BUTTONS must
        // render within this window.
        const body = [
          snapshotFrame(7, [pairSnapshotRow()]),
          sessionStatus(8, PHRASE_ID, "SESSION_STATUS_BUSY"),
          inputRequest(9, PHRASE_ID, "que_2480", "Proceed with the deploy?", [
            { label: "yes", description: "Ship to production now" },
            { label: "no", description: "Wait for the window" },
          ]),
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

    // The reply POST — the ask is answerable FROM the live window.
    const replyBodies: string[] = [];
    await page.route(`${API}/workspaces/${WORKSPACE_ID}/question/que_2480/reply`, async (r: Route) => {
      replyBodies.push(r.request().postData() ?? "");
      await r.fulfill({ status: 200, contentType: "application/json", body: "{}" });
    });

    await page.goto(`/chat/${WORKSPACE_ID}/${PHRASE_ID}`);
    await armNoReloadMarker(page);
    const probe = noReloadProbe(page);

    // The ask's buttons render from the live frame while the turn is
    // still running (no idle has been served) — the delayed-buttons shape
    // closed: the options are never the late part.
    await expect(page.getByText("Proceed with the deploy?").first()).toBeVisible({ timeout: 10_000 });
    const yes = page.getByRole("button", { name: "yes", exact: true }).first();
    const no = page.getByRole("button", { name: "no", exact: true }).first();
    await expect(yes).toBeVisible({ timeout: 10_000 });
    await expect(no).toBeVisible();
    await expect(page.getByRole("button", { name: /Submit answers/i })).toBeVisible();

    // The ask is answerable from the window: the option toggles, the
    // submit POSTs the selections.
    await yes.click();
    await expect(yes).toHaveAttribute("aria-pressed", "true");
    await page.getByRole("button", { name: /Submit answers/i }).click();
    await expect.poll(() => replyBodies.length, { timeout: 10_000 }).toBe(1);
    expect(replyBodies[0]).toContain("yes");

    // No reload: the ask rendered, was answered and submitted without the
    // document ever reloading.
    const { marker, navigations } = await probe.read();
    expect(marker).toBe(true);
    expect(navigations).toBe(0);
  });

  test("error_turn_renders_e2e: the live ERROR frame surfaces the reason and the zero-part turn survives as the failure marker", async ({ page }) => {
    // The turn FAILS before any content: no text parts stream at all. The
    // live ERROR frame (the real session.error → {code, message} shape)
    // must surface the reason immediately; the zero-part error-bearing
    // turn (pkg/session.Message.Error rides the message — deliberately
    // not a PartType) must survive the stream-driven reconcile as the
    // TurnFailureMarker with the verbatim reason — never a clean empty
    // completion, never a silent gap.
    let turnOver = false;
    const VERBATIM = "429 No deployments available";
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
        // provider error arrives on the wire (the translator's emission
        // shape for the real binary's session.error payload).
        const body = [
          snapshotFrame(7, [pairSnapshotRow()]),
          sessionStatus(8, PHRASE_ID, "SESSION_STATUS_BUSY"),
          errorEvent(9, PHRASE_ID, "ProviderAuthError", VERBATIM),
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

    // LIVE: the error renders within the live window — the reason (the
    // verbatim message, inside the mapped arm) is visible while the turn
    // is still in flight. Never silence.
    await expect(page.getByText(/429 No deployments available/).first()).toBeVisible({ timeout: 10_000 });

    // The turn completes through the stream; the zero-part error-bearing
    // turn SURVIVES the reconcile as the TurnFailureMarker — what the
    // live stream showed, the transcript still shows after the turn ends
    // (the history error bubble matches the live error surface).
    await expect(page.getByTestId("turn-failure").first()).toBeVisible({ timeout: 15_000 });
    await expect(page.getByTestId("turn-failure")).toHaveCount(1);
    await expect(page.getByTestId("turn-failure")).toContainText("Turn failed");
    await expect(page.getByTestId("turn-failure")).toContainText(VERBATIM);
    // The user's own turn still renders (the failure never eats the
    // transcript around it).
    await expect(page.getByText("draft the notes").first()).toBeVisible();

    // No reload: the live bubble AND the marker rendered through the
    // stream-driven reconcile — the error never waited for a reload.
    const { marker, navigations } = await probe.read();
    expect(marker).toBe(true);
    expect(navigations).toBe(0);
  });

  test("model_switch_divider_renders_e2e: the model_switch record renders the system divider through the stream — never a reload, never a swallow", async ({ page }) => {
    let turnOver = false;
    await setupChat(page, {
      history: () => (turnOver
        ? [
            userHistoryMessage("msg_u7", "draft the notes"),
            // The full wire shape: both endpoints ride the record.
            { id: "sw_1", type: "model_switch", fromModel: { id: "glm-5.3-flash", provider: "thekaocloud" }, toModel: { id: "glm-5.3", provider: "thekaocloud" } },
            assistantHistoryMessage("msg_a7", REPLY),
            // The pi store shape: only the to-side (fromModel absent) —
            // every endpoint shape must divide honestly.
            { id: "sw_2", type: "model_switch", toModel: { id: "glm-4.7", provider: "thekaocloud" } },
          ]
        : [userHistoryMessage("msg_u7", "draft the notes")]),
    });

    let connections = 0;
    await page.route(`${API}/workspaces/${WORKSPACE_ID}/contract-events`, async (r: Route) => {
      connections++;
      if (connections <= 2) {
        // The turn streams over the real wire shape (the derived txt_
        // part, keyed deltas); the switch RECORD lands with the history
        // the stream-driven reconcile fetches at the turn's end.
        const body = [
          snapshotFrame(7, [pairSnapshotRow()]),
          sessionStatus(8, PHRASE_ID, "SESSION_STATUS_BUSY"),
          partStart(9, PHRASE_ID, DERIVED_PART_ID, ""),
          partDelta(10, PHRASE_ID, DERIVED_PART_ID, "Rolling the release"),
        ].join("");
        await fulfillSSE(r, body);
        return;
      }
      turnOver = true;
      const body = [
        snapshotFrame(20, [pairSnapshotRow()]),
        partEnd(21, PHRASE_ID, DERIVED_PART_ID, REPLY),
        sessionStatus(22, PHRASE_ID, "SESSION_STATUS_IDLE"),
      ].join("");
      await fulfillSSE(r, body);
    });

    await page.goto(`/chat/${WORKSPACE_ID}/${PHRASE_ID}`);
    await armNoReloadMarker(page);
    const probe = noReloadProbe(page);

    // The turn streams live first (the real derived-part shape).
    await expect(page.getByText("Rolling the release").first()).toBeVisible({ timeout: 10_000 });

    // The turn completes through the stream; BOTH model_switch records
    // render as system dividers — attributable in the transcript, never
    // silently swallowed — and the surrounding bubbles still render.
    await expect(page.getByTestId("system-divider").first()).toBeVisible({ timeout: 15_000 });
    await expect(page.getByTestId("system-divider")).toHaveCount(2);
    await expect(page.getByTestId("system-divider").filter({ hasText: "Switched model: glm-5.3-flash → glm-5.3" })).toHaveCount(1);
    await expect(page.getByTestId("system-divider").filter({ hasText: "Switched model: glm-4.7" })).toHaveCount(1);
    await expect(page.getByText("draft the notes").first()).toBeVisible();
    await expect
      .poll(() => page.getByText(REPLY).count(), { timeout: 15_000 })
      .toBe(1);

    // No reload: the dividers rendered through the stream-driven
    // reconcile — the model switch never waited for a chat reload to be
    // attributable.
    const { marker, navigations } = await probe.read();
    expect(marker).toBe(true);
    expect(navigations).toBe(0);
  });
});
