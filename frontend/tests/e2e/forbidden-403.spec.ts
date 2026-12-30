/**
 * E2E: the permission-denied (403) UX on core actions (coverage audit S5,
 * AC3). One arm per area — chat, workspace, board, settings — each a
 * refused write answered with the REAL API's 403 body, asserting the
 * user-visible signal (banner / alert / inline error / toast), that the
 * action does not appear to have succeeded, and that the page survives
 * (no crash, no /login redirect: 403 is not 401).
 *
 * 403 body shapes, from the API source:
 *   - WorkspaceAccessMiddleware (every /workspaces/:id route):
 *     respondWithAPIError → {"error": APIError.Error()} =
 *     "forbidden: workspace access denied (<detail>)"
 *     (api/internal/middleware/workspace_access.go,
 *     api/internal/errors/errors.go, CheckOwnership in
 *     api/internal/services/workspace/workspace_service.go).
 *   - Board guard authz (renderBoardError, api/internal/handlers/
 *     board_automation.go): {"error": "board: guard authz: <detail>",
 *     "code": "authz"} (pkg/board/board.go GuardError.Error()).
 *   - Workspace prompt policy (api/internal/handlers/prompts.go):
 *     {"error": "org admin has disabled member prompt customization"}.
 *   - /users/me/settings has no handler-level 403; the only 403 it can
 *     answer is the security middleware's bodiless AbortWithStatus
 *     (api/internal/middleware/security.go) — the client falls back to
 *     the HTTP status text.
 *
 * All backend APIs are mocked via Playwright route interception.
 */
import { test, expect, type Page, type Route } from "@playwright/test";
import { mockIdleContractStream } from "./helpers/contractStream";

const API = "**/api/v1";
const WS = "ws-forbidden-e2e";
const SES = "ses-forbidden-e2e";
const ORG = "org-forbidden-e2e";
const WS_NAME = "Forbidden E2E";

const WS_FORBIDDEN = {
  error: `forbidden: workspace access denied (user u1 does not have access to workspace ${WS})`,
};

const json = (body: unknown, status = 200) => ({
  status,
  contentType: "application/json",
  body: JSON.stringify(body),
});

async function stubAuth(page: Page) {
  await page.route(`${API}/auth/me`, (r: Route) =>
    r.fulfill(json({ id: "u1", username: "tester", email: "t@t.com", role: "user", active: true })));
  await page.route(`${API}/auth/config`, (r: Route) =>
    r.fulfill(json({ registrationEnabled: false, oidcEnabled: false, instanceName: "test" })));
}

// The chat shell around one Active workspace + one idle session
// (history-error-banner.spec.ts / queue-resend.spec.ts mock shape).
async function stubChatShell(page: Page, workspace: Record<string, unknown> = {}) {
  await stubAuth(page);
  const empty = (body: unknown) => (r: Route) => r.fulfill(json(body));
  await page.route(`${API}/workspaces/${WS}/runs/active`, empty({ runs: [] }));
  await page.route(`${API}/workspaces/${WS}/agent-role`, empty({ role: null }));
  await page.route(`${API}/orgs`, empty([]));
  await page.route(`${API}/image-factory/configs`, empty({ configs: [] }));
  await page.route(`${API}/admin/agent-roles`, empty([]));

  await page.route(`${API}/workspaces`, async (r: Route) => {
    if (r.request().method() !== "GET") { await r.continue(); return; }
    await r.fulfill(json({
      items: [{ id: WS, name: WS_NAME, userId: "u1", runtime: "python", storageSize: "1Gi", phase: "Active", harness: "opencode", harnessOptions: ["opencode"], ...workspace }],
      pagination: { limit: 50, offset: 0, total: 1 },
    }));
  });
  await page.route(`${API}/workspaces/${WS}/status`, (r: Route) =>
    r.fulfill(json({ phase: "Active", credentialState: { available: true }, agentHealth: { status: "healthy", agentVersion: "1.0.0" }, sessions: [] })));
  await page.route(`${API}/workspaces/${WS}/models`, (r: Route) =>
    r.fulfill(json({ models: [], currentModel: "", currentModelProviderID: "" })));
  await page.route(`${API}/workspaces/${WS}/sessions?*`, (r: Route) =>
    r.fulfill(json([{ id: SES, title: "Forbidden Session", messageCount: 0, status: "idle", hasUnread: false }])));
  await page.route(`${API}/workspaces/${WS}/sessions/*/ensure`, (r: Route) => r.fulfill(json({ id: SES })));
  await page.route(`${API}/workspaces/${WS}/sessions/*/seen`, (r: Route) => r.fulfill({ status: 204 }));
  await page.route(`${API}/workspaces/${WS}/sessions/${SES}`, (r: Route) =>
    r.fulfill(json({ id: SES, title: "Forbidden Session", status: "idle" })));
  await page.route(`${API}/workspaces/${WS}/sessions/${SES}/message*`, (r: Route) => r.fulfill(json([])));
  await page.route(`${API}/workspaces/${WS}/session-events`, (r: Route) =>
    r.fulfill({ status: 200, headers: { "Content-Type": "text/event-stream", "Cache-Control": "no-cache" }, body: "" }));
  await mockIdleContractStream(page, `${API}/workspaces/${WS}/contract-events`, SES);
  // The user event stream: two empty 200s (StrictMode double-connect),
  // then hold — unstubbed it reconnects forever (queue-resend.spec.ts r8).
  let eventHits = 0;
  await page.route(`${API}/events`, async (r: Route) => {
    eventHits++;
    if (eventHits <= 2) {
      await r.fulfill({ status: 200, headers: { "Content-Type": "text/event-stream", "Cache-Control": "no-cache" }, body: ":\n\n" });
      return;
    }
    await new Promise<never>(() => {});
  });
}

// The workspace row's kebab is the first "Actions" button inside the
// sidebar (session kebabs follow it; the ChatPage header kebab lives
// outside the aside — sidebar-kebab-viewport.spec.ts).
async function openWorkspaceKebab(page: Page) {
  await expect(page.locator('aside[aria-label="Navigation"]').getByText(WS_NAME)).toBeVisible({ timeout: 10_000 });
  await page.locator('aside[aria-label="Navigation"] button[aria-label="Actions"]').first().click();
  await expect(page.getByRole("menu")).toBeVisible();
}

test.describe("403 permission-denied UX (coverage audit S5)", () => {
  test("chat: a 403 on send renders the API's reason in the chat error banner, without retry or redirect", async ({ page }) => {
    await stubChatShell(page);
    let promptCalls = 0;
    await page.route(`${API}/workspaces/${WS}/sessions/${SES}/prompt`, async (r: Route) => {
      promptCalls++;
      await r.fulfill(json(WS_FORBIDDEN, 403));
    });

    await page.goto(`/chat/${WS}/${SES}`);
    const composer = page.getByPlaceholder("Type a message...");
    await expect(composer).toBeVisible({ timeout: 10_000 });
    await composer.fill("may I?");
    // Default desktop mode: Enter is newline, Ctrl+Enter sends.
    await composer.press("Control+Enter");

    await expect(page.getByText(WS_FORBIDDEN.error)).toBeVisible({ timeout: 10_000 });
    // 403 is terminal — only the 503 restart class is retried.
    expect(promptCalls).toBe(1);
    // 403 is not 401: no /login redirect, the chat stays usable.
    await expect(page).toHaveURL(new RegExp(`/chat/${WS}/${SES}`));
    await expect(composer).toBeEnabled();

    await page.getByText(WS_FORBIDDEN.error).locator("xpath=..").getByRole("button", { name: "Dismiss" }).click();
    await expect(page.getByText(WS_FORBIDDEN.error)).toHaveCount(0);
  });

  test("workspace: a 403 on Suspend alerts with the API's reason and the workspace stays Active", async ({ page }) => {
    await stubChatShell(page);
    let suspendCalls = 0;
    await page.route(`${API}/workspaces/${WS}/suspend`, async (r: Route) => {
      suspendCalls++;
      await r.fulfill(json(WS_FORBIDDEN, 403));
    });

    await page.goto(`/chat/${WS}/${SES}`);
    await openWorkspaceKebab(page);

    const dialog = page.waitForEvent("dialog");
    await page.getByRole("menuitem", { name: "Suspend" }).click();
    const alert = await dialog;
    expect(alert.type()).toBe("alert");
    expect(alert.message()).toBe(`Failed to suspend workspace: ${WS_FORBIDDEN.error}`);
    await alert.dismiss();

    expect(suspendCalls).toBe(1);
    // Not suspended: the kebab still offers Suspend (Active), not Resume.
    await expect(page.getByRole("menu")).toHaveCount(0);
    await page.locator('aside[aria-label="Navigation"] button[aria-label="Actions"]').first().click();
    await expect(page.getByRole("menuitem", { name: "Suspend" })).toBeVisible();
    await expect(page.getByRole("menuitem", { name: "Resume" })).toHaveCount(0);
  });

  test("workspace: a 403 on Delete alerts with the API's reason and the workspace stays listed", async ({ page }) => {
    await stubChatShell(page);
    let deleteCalls = 0;
    await page.route(`${API}/workspaces/${WS}`, async (r: Route) => {
      if (r.request().method() !== "DELETE") { await r.fallback(); return; }
      deleteCalls++;
      await r.fulfill(json(WS_FORBIDDEN, 403));
    });

    await page.goto(`/chat/${WS}/${SES}`);
    await openWorkspaceKebab(page);
    await page.getByRole("menuitem", { name: "Delete" }).click();

    const confirm = page.getByRole("dialog");
    await expect(confirm).toContainText(`Delete workspace "${WS_NAME}"?`);
    const dialog = page.waitForEvent("dialog");
    await confirm.getByRole("button", { name: "Delete" }).click();
    const alert = await dialog;
    expect(alert.message()).toBe(`Failed to delete workspace: ${WS_FORBIDDEN.error}`);
    await alert.dismiss();

    expect(deleteCalls).toBe(1);
    // The refused delete navigated nowhere and removed nothing.
    await expect(page).toHaveURL(new RegExp(`/chat/${WS}/${SES}`));
    await expect(page.locator('aside[aria-label="Navigation"]').getByText(WS_NAME)).toBeVisible();
  });

  test("board: a 403 authz on Start story renders the guard notice and the card stays in backlog", async ({ page }) => {
    const PROJECT = "prj-forb1111";
    const TASK = "tsk-forb0001";
    await stubAuth(page);
    // The user event stream (board SSE) — held open, never delivers.
    await page.addInitScript(() => {
      const origFetch = window.fetch.bind(window);
      window.fetch = async (input: RequestInfo | URL, init?: RequestInit) => {
        const url = typeof input === "string" ? input : input instanceof URL ? input.href : input.url;
        if (url.includes("/events")) {
          return new Response(new ReadableStream<Uint8Array>(), {
            status: 200,
            headers: { "Content-Type": "text/event-stream", "Cache-Control": "no-cache" },
          });
        }
        return origFetch(input as RequestInfo, init);
      };
    });
    await page.route(`${API}/workspaces`, async (r: Route) => {
      if (r.request().method() !== "GET") { await r.continue(); return; }
      await r.fulfill(json({
        items: [{ id: WS, name: WS_NAME, userId: "u1", runtime: "python", storageSize: "1Gi", phase: "Active" }],
        pagination: { limit: 50, offset: 0, total: 1 },
      }));
    });
    await page.route(`${API}/workspaces/${WS}/status`, (r: Route) =>
      r.fulfill(json({ phase: "Active", credentialState: { available: true }, agentHealth: { status: "healthy", agentVersion: "1.0.0" } })));
    await page.route(`${API}/workspaces/${WS}/session-events`, (r: Route) =>
      r.fulfill({ status: 200, headers: { "Content-Type": "text/event-stream", "Cache-Control": "no-cache" }, body: "" }));
    await page.route(`${API}/me/projects`, (r: Route) =>
      r.fulfill(json({
        projects: [{ id: PROJECT, short_id: PROJECT, user_id: "u1", name: "Apollo", target_workspace_id: WS, worker_slots: 2, tags: [], status: "active", created_at: "2026-10-01T00:00:00Z", updated_at: "2026-10-01T00:00:00Z" }],
      })));
    await page.route(`${API}/me/projects/*/epics`, (r: Route) => r.fulfill(json({ epics: [] })));
    await page.route(`${API}/me/projects/*/tasks*`, (r: Route) =>
      r.fulfill(json({
        tasks: [{
          id: `uuid-${TASK}`, project_id: PROJECT, epic_id: "epic-1", short_id: TASK,
          title: "Guarded story", description: "", stage: "backlog", paused: false,
          project_name: "Apollo", epic_name: "E1", tags: [], acceptance_criteria: [],
          is_blocked: false, attempts: 0, claim_incremented_attempts: false,
          last_attempt_failed: false, failure_count: 0,
          stage_entered_at: "2026-10-10T00:00:00Z", created_at: "2026-10-10T00:00:00Z", updated_at: "2026-10-10T00:00:00Z",
        }],
      })));
    let startCalls = 0;
    await page.route(`${API}/me/tasks/*/start`, async (r: Route) => {
      startCalls++;
      await r.fulfill(json({ error: "board: guard authz: board actions belong to the owning user (ruling R7)", code: "authz" }, 403));
    });

    await page.goto("/board");
    const card = page.getByTestId(`task-card-${TASK}`);
    await expect(card).toBeVisible({ timeout: 10_000 });
    await page.getByTestId(`start-${TASK}`).click();

    const notice = page.locator('[data-board-error="authz"]');
    await expect(notice).toBeVisible({ timeout: 8000 });
    await expect(notice).toContainText("board: guard authz: board actions belong to the owning user");
    // The BOARD_GUARD_MESSAGES hint for the authz code.
    await expect(notice).toContainText("You do not own this board.");
    expect(startCalls).toBe(1);
    // No dispatch notice, and the card did not move.
    await expect(page.getByTestId("board-notice")).toHaveCount(0);
    await expect(card).toHaveAttribute("data-stage", "backlog");
  });

  test("board: a 403 authz on saving Board defaults renders inline and keeps the dialog open", async ({ page }) => {
    await stubAuth(page);
    await page.addInitScript(() => {
      window.fetch = new Proxy(window.fetch, {
        apply(target, self, args) {
          if (String(args[0]).includes("/session-events")) return new Promise(() => {});
          return Reflect.apply(target, self, args);
        },
      });
    });
    // board-config.spec.ts mock shape.
    await page.route(`${API}/workspaces`, (r: Route) =>
      r.fulfill({ json: [{ id: WS, name: "W", status: "Active", runtime: "go:1.21", created_at: "", updated_at: "" }] }));
    await page.route(`${API}/workspaces/${WS}/status`, (r: Route) =>
      r.fulfill({ json: { phase: "Active", conditions: [], agent: { health: "ok" }, restarts: { count: 0 } } }));
    await page.route(`${API}/me/projects`, (r: Route) =>
      r.fulfill({ json: { projects: [{ id: "p1", short_id: "prj-forb2222", name: "Apollo", status: "active", tags: [], created_at: "", updated_at: "", worker_slots: 2, target_workspace_id: WS }] } }));
    await page.route(`${API}/me/projects/*/epics`, (r: Route) => r.fulfill({ json: { epics: [] } }));
    await page.route(`${API}/me/projects/*/tasks*`, (r: Route) => r.fulfill({ json: { tasks: [] } }));
    let putCalls = 0;
    await page.route(`${API}/me/board/config`, async (r: Route) => {
      if (r.request().method() === "PUT") {
        putCalls++;
        return r.fulfill(json({ error: "board: guard authz: board config defaults are user-scoped — an authenticated acting user is required", code: "authz" }, 403));
      }
      return r.fulfill({ json: { reviewColumn: "auto", autoAssignReviewer: false, defaultWorkerSlots: 2 } });
    });

    await page.goto("/board?config=defaults");
    const modal = page.getByTestId("board-defaults-modal");
    await expect(modal).toBeVisible({ timeout: 10_000 });
    const slots = page.getByTestId("cfg-defaultWorkerSlots").locator("input");
    await slots.fill("4");
    await slots.blur(); // NumberInput commits onChange on blur
    await page.getByTestId("cfg-save-global").click();

    await expect(page.getByTestId("cfg-error-global")).toContainText("board: guard authz: board config defaults are user-scoped");
    expect(putCalls).toBe(1);
    // The refused save does not close the dialog — the edit survives.
    await expect(modal).toBeVisible();
    await expect(slots).toHaveValue("4");
  });

  test("settings: a 403 on a Preferences save shows an error toast and rolls the toggle back", async ({ page }) => {
    await stubAuth(page);
    await page.route(`${API}/users/me/settings`, (r: Route) => r.fulfill(json({ settings: {}, schemaVersion: 1 })));
    await page.route(`${API}/users/me/settings/schema`, (r: Route) =>
      r.fulfill(json({
        settings: [{ key: "codeBlockWordWrap", tier: 3, type: "bool", default: false, category: "Chat", label: "Code Word Wrap", description: "Wrap long lines in code blocks" }],
        schemaVersion: 1,
      })));
    for (const ep of ["/provider-credentials", "/orgs", "/secrets", "/auth/api-keys"]) {
      await page.route(`${API}${ep}`, (r: Route) => r.fulfill(json([])));
    }
    let putCalls = 0;
    await page.route(`${API}/users/me/settings/codeBlockWordWrap`, async (r: Route) => {
      putCalls++;
      // The security middleware's bodiless AbortWithStatus(403).
      await r.fulfill({ status: 403, body: "" });
    });

    await page.goto("/settings/preferences");
    const toggle = page.getByRole("switch", { name: "Code Word Wrap" });
    await expect(toggle).toBeVisible({ timeout: 10_000 });
    await expect(toggle).toHaveAttribute("aria-checked", "false");
    await toggle.click();

    // No JSON body → the client surfaces the HTTP status text.
    await expect(page.getByText("Forbidden", { exact: true })).toBeVisible({ timeout: 5000 });
    expect(putCalls).toBe(1);
    // The optimistic write is reverted: the refused value never sticks.
    await expect(toggle).toHaveAttribute("aria-checked", "false");
    await expect(toggle).toBeEnabled();
    await expect(page).toHaveURL(/\/settings\/preferences/);
  });

  test("settings: a 403 on Workspace Settings save shows the policy reason inline and keeps the drawer open", async ({ page }) => {
    await stubChatShell(page, { orgId: ORG });
    // The org allowed member prompts when the drawer opened; the admin
    // disabled it before Save — the server's policy check refuses.
    await page.route(`${API}/orgs/${ORG}/prompt`, (r: Route) => r.fulfill(json({ prompt: "", allowUserPrompt: true })));
    await page.route(`${API}/secrets`, (r: Route) => r.fulfill(json({ secrets: [] })));
    await page.route(`${API}/workspaces/${WS}/bindings`, (r: Route) => r.fulfill(json({ bindings: [] })));
    await page.route(`${API}/workspaces/${WS}`, async (r: Route) => {
      if (r.request().method() !== "GET") { await r.fallback(); return; }
      await r.fulfill(json({ id: WS, name: WS_NAME, devPreviewEnabled: false }));
    });
    let promptPuts = 0;
    await page.route(`${API}/workspaces/${WS}/prompt`, async (r: Route) => {
      if (r.request().method() === "PUT") {
        promptPuts++;
        await r.fulfill(json({ error: "org admin has disabled member prompt customization" }, 403));
        return;
      }
      await r.fulfill(json({ prompt: "" }));
    });
    let devPreviewPuts = 0;
    await page.route(`${API}/workspaces/${WS}/dev-preview`, async (r: Route) => {
      devPreviewPuts++;
      await r.fulfill(json({ enabled: false }));
    });

    await page.goto(`/chat/${WS}/${SES}`);
    await openWorkspaceKebab(page);
    await page.getByRole("menuitem", { name: "Settings" }).click();

    const drawer = page.getByRole("dialog", { name: "Workspace Settings" });
    await expect(drawer).toBeVisible();
    const instructions = drawer.getByPlaceholder("Focus on test coverage this session...");
    await instructions.fill("use Tailwind");
    await drawer.getByRole("button", { name: "Save", exact: true }).click();

    await expect(drawer.getByText("org admin has disabled member prompt customization")).toBeVisible({ timeout: 5000 });
    expect(promptPuts).toBe(1);
    // The save stopped at the refusal: later writes never fired, the
    // drawer stays open with the user's text intact.
    expect(devPreviewPuts).toBe(0);
    await expect(drawer).toBeVisible();
    await expect(instructions).toHaveValue("use Tailwind");
  });
});
