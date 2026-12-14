/**
 * #2305 Phase 0 — the demo capture spec.
 *
 * Drives the product's whole thesis in ONE browser run: a chat exchange
 * with a live-streamed assistant reply → suspend the workspace → resume
 * it → the resumed session still shows its history ("it remembers").
 *
 * TWO modes, one spec:
 *   - plain e2e (npm run test:e2e): the assertions run at full speed —
 *     this flow is the regression pin for the suspend/resume UX (the
 *     banner, the lifecycle menu, and history surviving the round trip).
 *   - capture mode (DEMO_CAPTURE=1, via frontend/playwright.capture.config.ts
 *     + scripts/capture-demo-assets.sh): human-paced typing and pauses,
 *     Playwright video on, and the three README stills written to
 *     DEMO_STILLS_DIR.
 *
 * Pure route-mock strategy (queue-resend.spec.ts precedent): no live
 * backend — the API is stubbed at the browser boundary so the run is
 * deterministic and the frames are content-rich (the UI is the product,
 * the data is illustrative — docs/assets/README.md states this). The
 * SSE endpoints stream incrementally through the fetch monkey-patch
 * (chat-scroll-tail.spec.ts precedent): route interception can only
 * return complete bodies, it cannot stream.
 */
import { test, expect, type Page, type Route } from "@playwright/test";

const WS = "billing-api";
const WS_NAME = "billing-api";
const SES = "sess-billing-demo";
const API = "**/api/v1";

const CAPTURE = !!process.env.DEMO_CAPTURE;
const STILLS_DIR = process.env.DEMO_STILLS_DIR ?? "";

if (CAPTURE && !STILLS_DIR) {
  throw new Error("DEMO_CAPTURE=1 requires DEMO_STILLS_DIR (where the README stills land)");
}

// --- the script (what the demo says) -----------------------------------------

const SEED_PROMPT =
  "Set up the FastAPI skeleton for the billing service: /healthz plus a stub /v1/quotes. Add smoke tests.";
const SEED_REPLY =
  'Done — `app/main.py` serves `/healthz` (returns {"status":"ok"}) and `/v1/quotes` (empty list until the pricing table lands). Smoke tests: 2 passed.';
const DEMO_PROMPT =
  "Now add a token-bucket rate limiter to /v1/quotes and run the tests.";
const DEMO_REPLY_CHUNKS = [
  "Working on it.\n\n",
  "I'll key the bucket by client IP so per-tenant fairness comes for free later.\n\n",
  "`app/ratelimit.py` now carries a `TokenBucket` (10 req/s, burst 20) ",
  "wired onto `/v1/quotes` ahead of the handler. ",
  "Config lands in `settings.py` so ops can tune it without a code change.\n\n",
  "Tests: `pytest -q` — 5 passed, ",
  "including a burst-then-refill case that pins the refill math.\n\n",
  "Want me to gate it behind a config flag before you ship?",
];
const DEMO_REPLY = DEMO_REPLY_CHUNKS.join("");

interface ContractMessage {
  id: string;
  type: string;
  parts: Array<Record<string, unknown>>;
  model?: { id?: string; provider?: string };
}

function seedHistory(): ContractMessage[] {
  return [
    { id: "msg_u1", type: "user", parts: [{ type: "text", text: SEED_PROMPT }] },
    {
      id: "msg_a1",
      type: "assistant",
      parts: [
        {
          type: "tool",
          tool: {
            name: "edit",
            input: { filePath: "app/main.py", oldString: "", newString: "@app.get('/healthz')\ndef healthz(): ..." },
            state: { status: "completed" },
          },
        },
        { type: "text", text: SEED_REPLY },
      ],
      model: { id: "claude-sonnet-4-5" },
    },
  ];
}

function demoTurnHistory(): ContractMessage[] {
  return [
    ...seedHistory(),
    { id: "msg_u2", type: "user", parts: [{ type: "text", text: DEMO_PROMPT }] },
    {
      id: "msg_a2",
      type: "assistant",
      parts: [
        {
          type: "tool",
          tool: {
            name: "edit",
            input: { filePath: "app/ratelimit.py", oldString: "", newString: "class TokenBucket: ..." },
            state: { status: "completed" },
          },
        },
        { type: "text", text: DEMO_REPLY },
      ],
      model: { id: "claude-sonnet-4-5" },
    },
  ];
}

// --- incremental SSE via fetch patch (chat-scroll-tail.spec.ts precedent) ----

async function installSSEEmitters(page: Page) {
  await page.addInitScript(
    (args: { sessionId: string }) => {
      const enc = new TextEncoder();
      // Live per-connection controllers. StrictMode's dev double-mount
      // destroys connection #1; broadcasting to every live controller
      // (enqueue on a cancelled stream throws — swallowed) reaches
      // whichever mount survives.
      const contractCtrls = new Set<ReadableStreamDefaultController<Uint8Array>>();
      const userCtrls = new Set<ReadableStreamDefaultController<Uint8Array>>();

      const idleSeed = `data: ${JSON.stringify({
        snapshot: { atSeq: "1", snapshot: { sessions: [{ sessionId: args.sessionId, status: "SESSION_STATUS_IDLE", inFlightParts: [], queueDepth: 0, pendingInputs: [] }] } },
      })}\n\n`;

      const broadcast = (ctrls: Set<ReadableStreamDefaultController<Uint8Array>>, frame: string) => {
        for (const c of ctrls) {
          try {
            c.enqueue(enc.encode(frame));
          } catch {
            /* cancelled connection */
          }
        }
      };

      (window as unknown as Record<string, unknown>).__contract = (frame: string) => broadcast(contractCtrls, frame);
      (window as unknown as Record<string, unknown>).__user = (frame: string) => broadcast(userCtrls, frame);

      const origFetch = window.fetch.bind(window);
      window.fetch = async (input: RequestInfo | URL, init?: RequestInit) => {
        const url = typeof input === "string" ? input : input instanceof URL ? input.href : input.url;
        if (url.includes("/contract-events") || url.includes("/events")) {
          const isContract = url.includes("/contract-events");
          const ctrls = isContract ? contractCtrls : userCtrls;
          let ctl: ReadableStreamDefaultController<Uint8Array> | null = null;
          const stream = new ReadableStream<Uint8Array>({
            start(c) {
              ctl = c;
              ctrls.add(c);
              if (isContract) {
                // Protocol rule: every body opens with a snapshot.
                c.enqueue(enc.encode(idleSeed));
              }
            },
            cancel: () => {
              if (ctl) ctrls.delete(ctl);
            },
          });
          void stream;
          return new Response(stream, {
            status: 200,
            headers: { "Content-Type": "text/event-stream", "Cache-Control": "no-cache" },
          });
        }
        return origFetch(input as RequestInfo, init);
      };
    },
    { sessionId: SES },
  );
}

// --- contract-frame builders --------------------------------------------------

function snapshotFrame(atSeq: number, sessions: Array<Record<string, unknown>>): string {
  return `data: ${JSON.stringify({
    snapshot: { atSeq: String(atSeq), snapshot: { sessions } },
  })}\n\n`;
}

function eventFrame(seq: number, event: Record<string, unknown>): string {
  return `data: ${JSON.stringify({
    event: { seq: String(seq), event },
  })}\n\n`;
}

function partDelta(seq: number, delta: string): string {
  return eventFrame(seq, {
    type: "EVENT_TYPE_PART_DELTA",
    sessionId: SES,
    messageId: "msg_a2",
    partId: "p_demo",
    delta,
  });
}

function partEnd(seq: number, text: string): string {
  return eventFrame(seq, {
    type: "EVENT_TYPE_PART_END",
    sessionId: SES,
    messageId: "msg_a2",
    partId: "p_demo",
    part: { id: "p_demo", type: "PART_TYPE_TEXT", text },
  });
}

// The turn's authoritative end on the contract stream: ChatPage's
// SESSION_STATUS IDLE arm is what fires reconcileOnIdle (the history
// refetch that replaces the streamed bubble with the persisted turn) —
// the idle snapshot alone only quiets the fold.
function sessionStatusEvent(seq: number, status: "SESSION_STATUS_IDLE" | "SESSION_STATUS_BUSY"): string {
  return eventFrame(seq, { type: "EVENT_TYPE_SESSION_STATUS", sessionId: SES, status });
}

const busySnapshot = (seedText: string) =>
  snapshotFrame(10, [{
    sessionId: SES,
    status: "SESSION_STATUS_BUSY",
    inFlightParts: [{ id: "p_demo", type: "PART_TYPE_TEXT", text: seedText }],
    queueDepth: 0,
    pendingInputs: [],
  }]);

const idleSnapshot = () =>
  snapshotFrame(900, [{ sessionId: SES, status: "SESSION_STATUS_IDLE", inFlightParts: [], queueDepth: 0, pendingInputs: [] }]);

const userStatus = (status: "busy" | "idle") =>
  `data: ${JSON.stringify({ type: "session.status", workspace_id: WS, session_id: SES, status })}\n\n`;

const workspacePhase = (phase: string) =>
  `data: ${JSON.stringify({ type: "workspace.phase", workspace_id: WS, phase })}\n\n`;

// --- REST mocks ----------------------------------------------------------------

/** Mutable server state — the route handlers and the test drive it
 * together, so the phase machine behaves like the real controller:
 * suspend answers "Suspending", the user stream announces the flip, and
 * the status poll converges on "Suspended". */
interface DemoServerState {
  phase: string;
  history: ContractMessage[];
  suspendCalls: number;
  activateCalls: number;
}

async function setupAPIMocks(page: Page, state: DemoServerState) {
  const json = (body: unknown) => (r: Route) =>
    r.fulfill({ status: 200, contentType: "application/json", body: JSON.stringify(body) });

  // Auth — the app boots straight into the chat shell.
  await page.route(`${API}/auth/me`, (r: Route) =>
    r.fulfill({ status: 200, contentType: "application/json", body: JSON.stringify({ id: "u1", username: "demo", email: "demo@llmsafespaces.dev", role: "user", active: true }) }));
  await page.route(`${API}/auth/config`, (r: Route) =>
    r.fulfill({ status: 200, contentType: "application/json", body: JSON.stringify({ registrationEnabled: false, oidcEnabled: false }) }));

  // Background pollers (queue-resend.spec.ts's pollerStub set): unstubbed,
  // these fall through to the dev proxy and churn retries forever.
  await page.route(`${API}/workspaces/${WS}/runs/active`, json({ runs: [] }));
  await page.route(`${API}/workspaces/${WS}/agent-role`, json({ role: null }));
  await page.route(`${API}/orgs`, json([]));
  await page.route(`${API}/image-factory/configs`, json({ configs: [] }));
  await page.route(`${API}/admin/agent-roles`, json([]));
  // The queue poller rides the idle reconcile — unstubbed it falls through
  // to the dev proxy and retries forever (the queue-resend r9 lesson).
  await page.route(`${API}/workspaces/${WS}/sessions/${SES}/queue`, json({ messages: [] }));
  await page.route(`${API}/workspaces/${WS}/alerts`, json({ alerts: [] }));

  // Workspace listing + status — phase is live state.
  await page.route(`${API}/workspaces`, async (route: Route) => {
    if (route.request().method() !== "GET") {
      await route.fulfill({ status: 201, contentType: "application/json", body: JSON.stringify({ id: WS }) });
      return;
    }
    await route.fulfill({
      status: 200,
      contentType: "application/json",
      body: JSON.stringify({
        items: [{ id: WS, name: WS_NAME, userId: "u1", phase: state.phase, harness: "opencode", harnessOptions: ["opencode"], agentVersion: "1.0.0" }],
        pagination: { limit: 20, offset: 0, total: 1 },
      }),
    });
  });
  await page.route(`${API}/workspaces/${WS}/status`, (r: Route) =>
    r.fulfill({
      status: 200,
      contentType: "application/json",
      body: JSON.stringify({
        phase: state.phase,
        credentialState: { available: true },
        agentHealth: { status: "healthy", agentVersion: "1.0.0" },
        imageTag: "runtime-base:latest",
      }),
    }));

  // Lifecycle verbs — the demo's second and third acts.
  await page.route(`${API}/workspaces/${WS}/suspend`, (r: Route) => {
    if (r.request().method() !== "POST") {
      void r.fulfill({ status: 405 });
      return;
    }
    state.suspendCalls++;
    state.phase = "Suspending";
    void r.fulfill({ status: 204, body: "" });
  });
  await page.route(`${API}/workspaces/${WS}/activate`, (r: Route) => {
    if (r.request().method() !== "POST") {
      void r.fulfill({ status: 405 });
      return;
    }
    state.activateCalls++;
    state.phase = "Resuming";
    void r.fulfill({ status: 200, contentType: "application/json", body: JSON.stringify({ resumed: WS }) });
  });

  // Sessions.
  await page.route(`${API}/workspaces/${WS}/sessions?*`, async (route: Route) => {
    if (route.request().method() === "POST") {
      await route.fulfill({ status: 201, contentType: "application/json", body: JSON.stringify({ id: SES, sessionId: SES }) });
      return;
    }
    await route.fulfill({
      status: 200,
      contentType: "application/json",
      body: JSON.stringify([{ id: SES, title: "Billing API groundwork", messageCount: 4, status: "idle", hasUnread: false }]),
    });
  });
  await page.route(`${API}/workspaces/${WS}/sessions/new`, (r: Route) =>
    r.fulfill({ status: 200, contentType: "application/json", body: JSON.stringify({ workspaceId: WS, sessionId: SES, resumed: false, workspacePhase: state.phase }) }));
  await page.route(`${API}/workspaces/${WS}/sessions/${SES}`, (r: Route) =>
    r.fulfill({ status: 200, contentType: "application/json", body: JSON.stringify({ id: SES, title: "Billing API groundwork" }) }));
  await page.route(`${API}/workspaces/${WS}/sessions/*/seen`, (r: Route) => r.fulfill({ status: 204 }));

  // Models — the composer's picker reads these.
  await page.route(`${API}/workspaces/${WS}/models`, (r: Route) =>
    r.fulfill({
      status: 200,
      contentType: "application/json",
      body: JSON.stringify({
        models: [
          { id: "claude-sonnet-4-5", name: "Claude Sonnet 4.5", providerID: "anthropic", tier: "standard", freeTier: false, selected: true, enabled: true },
          { id: "glm-5.1", name: "GLM 5.1", providerID: "zhipu", tier: "standard", freeTier: true, selected: false, enabled: true },
        ],
        currentModel: "claude-sonnet-4-5",
        currentModelProviderID: "anthropic",
      }),
    }));

  // History (paged GET) + the prompt POST of the demo turn.
  await page.route(`${API}/workspaces/${WS}/sessions/${SES}/message*`, (r: Route) =>
    r.fulfill({ status: 200, contentType: "application/json", body: JSON.stringify(state.history) }));
  await page.route(`${API}/workspaces/${WS}/sessions/${SES}/prompt`, (r: Route) =>
    r.fulfill({ status: 202, contentType: "application/json", body: "{}" }));

  // Platform stream (workspace-scoped): phase events arrive through the
  // patched /events user stream in this spec, so a one-shot body is fine
  // here (streaming.spec.ts precedent).
  await page.route(`${API}/workspaces/${WS}/session-events`, (r: Route) =>
    r.fulfill({ status: 200, headers: { "Content-Type": "text/event-stream", "Cache-Control": "no-cache" }, body: "" }));
}

// --- capture-mode helpers -------------------------------------------------------

/** Pacing: only in capture mode — the plain e2e run must stay fast. */
const _beats: Array<[string, number]> = [];
function beat(label: string) { _beats.push([label, Date.now()]); }
async function pace(page: Page, ms: number) {
  beat(`pace ${ms}`);
  if (CAPTURE) await page.waitForTimeout(ms);
}

async function still(page: Page, name: string) {
  if (!CAPTURE) return;
  await page.screenshot({ path: `${STILLS_DIR}/${name}`, fullPage: false });
}

async function typePrompt(page: Page, text: string) {
  const textarea = page.getByPlaceholder("Type a message...");
  if (CAPTURE) {
    // Human-paced typing is the GIF's opening beat.
    await textarea.pressSequentially(text, { delay: 28 });
  } else {
    await textarea.fill(text);
  }
  return textarea;
}

const emitContract = (page: Page, frame: string) =>
  page.evaluate((f: string) => {
    (window as unknown as { __contract: (frame: string) => void }).__contract(f);
  }, frame);

const emitUser = (page: Page, frame: string) =>
  page.evaluate((f: string) => {
    (window as unknown as { __user: (frame: string) => void }).__user(f);
  }, frame);

// -------------------------------------------------------------------------------

test("chat → suspend → resume → history intact (the #2305 demo flow)", async ({ page }) => {
  test.setTimeout(CAPTURE ? 120_000 : 60_000);

  const state: DemoServerState = { phase: "Active", history: seedHistory(), suspendCalls: 0, activateCalls: 0 };
  await setupAPIMocks(page, state);
  await installSSEEmitters(page);

  // --- Act 1: the chat exchange (the agent starts working) -----------------
  await page.goto(`/chat/${WS}/${SES}`);
  // The seeded exchange renders — the product in use, not an empty shell.
  await expect(page.getByText(SEED_PROMPT).first()).toBeVisible({ timeout: 10_000 });
  await expect(page.getByText("app/main.py").first()).toBeVisible();
  await pace(page, 1500);

  const textarea = await typePrompt(page, DEMO_PROMPT);
  await pace(page, 900);
  await textarea.press("Control+Enter");
  // The optimistic user bubble lands immediately.
  await expect(page.getByText(DEMO_PROMPT).first()).toBeVisible({ timeout: 5_000 });
  await pace(page, 900);

  // The agent turns busy and streams the first half of its reply. The
  // turn is deliberately LEFT MID-FLIGHT when the demo suspends below —
  // the honest parked-pod story (a suspended workspace freezes the turn;
  // the local stream state stays on screen, so no frame ever goes empty)
  // and the strongest "it remembers": resume finishes the turn.
  await emitUser(page, userStatus("busy"));
  await emitContract(page, busySnapshot("Working on it.\n\n"));
  await emitContract(page, partDelta(11, DEMO_REPLY_CHUNKS[0]!));
  await expect(page.getByText("Working on it.").first()).toBeVisible({ timeout: 5_000 });

  let seq = 12;
  for (const chunk of DEMO_REPLY_CHUNKS.slice(1, 5)) {
    await emitContract(page, partDelta(seq++, chunk));
    await pace(page, 520);
  }
  await pace(page, 600);
  await still(page, "demo-chat.png");
  await pace(page, 600);

  // --- Act 2: suspend mid-turn ---------------------------------------------
  const wsToggle = page.getByRole("button", { name: new RegExp(WS_NAME) }).first();
  const wsKebab = wsToggle.locator("xpath=..").getByRole("button", { name: "Actions" });
  await wsKebab.click();
  await page.getByRole("menuitem", { name: "Suspend" }).click();
  await expect.poll(() => state.suspendCalls, { timeout: 5_000 }).toBe(1);

  // The controller-style transition: Suspending → Suspended, announced on
  // the user stream (which is what drives the status invalidation).
  await emitUser(page, workspacePhase("Suspending"));
  await expect(page.getByText(/Workspace is suspending/i)).toBeVisible({ timeout: 5_000 });
  await pace(page, 900);
  state.phase = "Suspended";
  await emitUser(page, workspacePhase("Suspended"));
  await expect(page.getByText(`${WS_NAME} is suspended`)).toBeVisible({ timeout: 5_000 });
  // The in-flight turn stays on screen under the banner (the pod is
  // parked, the conversation is not lost).
  await expect(page.getByText(DEMO_PROMPT).first()).toBeVisible();
  await expect(page.getByText("I'll key the bucket by client IP").first()).toBeVisible();
  await pace(page, 2000);
  await still(page, "demo-suspended.png");
  await pace(page, 1000);

  // --- Act 3: resume — the agent finishes, and it remembers ----------------
  await page.getByRole("button", { name: "Resume to chat" }).click();
  await expect.poll(() => state.activateCalls, { timeout: 5_000 }).toBe(1);
  await emitUser(page, workspacePhase("Resuming"));
  await expect(page.getByText(/Workspace is resuming/i)).toBeVisible({ timeout: 5_000 });
  await pace(page, 1600);
  state.phase = "Active";
  await emitUser(page, workspacePhase("Active"));
  // The banner is gone and the composer is live again.
  await expect(page.getByText(`${WS_NAME} is suspended`)).toHaveCount(0, { timeout: 10_000 });
  await expect(page.getByPlaceholder("Type a message...")).toBeEnabled();

  // The turn continues exactly where it parked.
  for (const chunk of DEMO_REPLY_CHUNKS.slice(5)) {
    await emitContract(page, partDelta(seq++, chunk));
    await pace(page, 520);
  }
  // Turn end: the part finalizes, the session goes idle, history becomes
  // authoritative (the tool badge + final text arrive with the refetch).
  state.history = demoTurnHistory();
  await emitContract(page, partEnd(seq, DEMO_REPLY));
  await emitContract(page, sessionStatusEvent(seq + 1, "SESSION_STATUS_IDLE"));
  await emitContract(page, idleSnapshot());
  await emitUser(page, userStatus("idle"));

  // THE verdict: BOTH turns of the conversation are on screen — the
  // resumed session kept (and completed) its history.
  await expect(page.getByText(SEED_PROMPT).first()).toBeVisible({ timeout: 10_000 });
  await expect(page.getByText(DEMO_PROMPT).first()).toBeVisible();
  await expect(page.getByText(DEMO_REPLY.slice(-60)).first()).toBeVisible();
  await expect(page.getByText("app/ratelimit.py").first()).toBeVisible();
  await expect(page.getByPlaceholder("Type a message...")).toBeEnabled();
  await pace(page, 2000);
  await still(page, "demo-resumed.png");
  await pace(page, 900);
  beat("end");
  console.log("BEATS " + _beats.map(([l, t]) => `${l}@${(t - (_beats[0]?.[1] ?? t)) / 1000}s`).join(" | "));
});
