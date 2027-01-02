import { test, expect, type Page, type Route } from "@playwright/test";
import { mockIdleContractStream } from "./helpers/contractStream";

// Quota-exceeded journey (coverage audit S11 / gap 10: "no quota-exceeded
// journey"). The proxy's usage-quota gate (api/internal/handlers/proxy.go
// checkProxyQuota, reached from every adapter-served write) refuses a send
// with 429 {"error":"quota exceeded","event_type":...} once the period's
// quota is used up. Before this, the chat treated every 429 as the
// active-session cap: it showed "Session limit reached — retrying in 60s"
// and then hid the banner without re-sending anything, so the user saw the
// wrong cause and a retry that never came. Pure route-mock strategy (the
// queue-resend.spec.ts setup): no live backend, deterministic in CI.

const WS = "ws-quota-e2e";
const SES = "sess-quota-e2e";
const API = "**/api/v1";

async function stubAuth(page: Page) {
  await page.route(`${API}/auth/me`, async (route: Route) => {
    await route.fulfill({
      status: 200,
      contentType: "application/json",
      body: JSON.stringify({ id: "u1", username: "e2e", email: "e2e@test", role: "user", status: "active" }),
    });
  });
}

// Background pollers answer empty-success, so they do not fall through to
// the dev server and churn (queue-resend.spec.ts r9/r10).
async function pollerStub(page: Page) {
  const empty = (body: unknown) => async (route: Route) => {
    await route.fulfill({ status: 200, contentType: "application/json", body: JSON.stringify(body) });
  };
  await page.route(`${API}/workspaces/${WS}/runs/active`, empty({ runs: [] }));
  await page.route(`${API}/workspaces/${WS}/agent-role`, empty({ role: null }));
  await page.route(`${API}/orgs`, empty([]));
  await page.route(`${API}/image-factory/configs`, empty({ configs: [] }));
  await page.route(`${API}/admin/agent-roles`, empty([]));
  await page.route(`${API}/workspaces/${WS}/sessions/${SES}/queue*`, empty({ messages: [] }));
}

async function stubWorkspace(page: Page) {
  await page.route(`${API}/workspaces`, async (route: Route) => {
    if (route.request().method() === "GET") {
      await route.fulfill({
        status: 200,
        contentType: "application/json",
        body: JSON.stringify({
          items: [{ id: WS, name: "quota-e2e", phase: "Active", userId: "u1", harness: "opencode", harnessOptions: ["opencode"] }],
          pagination: { limit: 20, offset: 0, total: 1 },
        }),
      });
    } else {
      await route.fulfill({ status: 201, contentType: "application/json", body: JSON.stringify({ id: WS }) });
    }
  });
  await page.route(`${API}/workspaces/${WS}/status`, async (route: Route) => {
    await route.fulfill({ status: 200, contentType: "application/json", body: JSON.stringify({ phase: "Active" }) });
  });
  await page.route(`${API}/workspaces/${WS}/sessions/new`, async (route: Route) => {
    if (route.request().method() === "POST") {
      await route.fulfill({
        status: 200,
        contentType: "application/json",
        body: JSON.stringify({ workspaceId: WS, sessionId: SES, resumed: false, workspacePhase: "Active" }),
      });
    } else {
      await route.fulfill({ status: 200, contentType: "application/json", body: JSON.stringify([]) });
    }
  });
  await page.route(`${API}/workspaces/${WS}/session-events`, async (route: Route) => {
    await route.fulfill({
      status: 200,
      contentType: "text/event-stream",
      body: `data: ${JSON.stringify({ type: "workspace.phase", phase: "Active" })}\n\n`,
    });
  });
  await page.route(`${API}/workspaces/${WS}/sessions?*`, async (route: Route) => {
    await route.fulfill({ status: 200, contentType: "application/json", body: JSON.stringify([]) });
  });
  await page.route(`${API}/workspaces/${WS}/models`, async (route: Route) => {
    await route.fulfill({
      status: 200,
      contentType: "application/json",
      body: JSON.stringify({ models: [], currentModel: "", currentModelProviderID: "" }),
    });
  });
  await page.route(`${API}/workspaces/${WS}/sessions/${SES}/message*`, async (route: Route) => {
    await route.fulfill({ status: 200, contentType: "application/json", body: JSON.stringify([]) });
  });
  await page.route(`${API}/workspaces/${WS}/sessions/${SES}/history**`, async (route: Route) => {
    await route.fulfill({ status: 200, contentType: "application/json", body: JSON.stringify([]) });
  });
  await page.route(`${API}/workspaces/${WS}/sessions/${SES}`, async (route: Route) => {
    await route.fulfill({ status: 200, contentType: "application/json", body: JSON.stringify({ id: SES, status: "idle" }) });
  });
  await mockIdleContractStream(page, `${API}/workspaces/${WS}/contract-events`, SES);
  let eventHits = 0;
  await page.route(`${API}/events`, async (route: Route) => {
    eventHits++;
    if (eventHits <= 2) {
      await route.fulfill({ status: 200, headers: { "Content-Type": "text/event-stream", "Cache-Control": "no-cache" }, body: ":\n\n" });
      return;
    }
    await new Promise<never>(() => {});
  });
}

async function stubPrompt(page: Page, status: number, body: unknown): Promise<() => number> {
  let calls = 0;
  await page.route(`${API}/workspaces/${WS}/sessions/${SES}/prompt`, async (route: Route) => {
    calls++;
    await route.fulfill({ status, contentType: "application/json", body: JSON.stringify(body) });
  });
  return () => calls;
}

async function send(page: Page, text: string) {
  await page.goto(`/chat/${WS}`);
  const composer = page.getByPlaceholder("Type a message...");
  await composer.fill(text);
  // Default desktop mode: Enter is newline, Ctrl+Enter sends.
  await composer.press("Control+Enter");
}

test.describe("quota exceeded (coverage audit S11)", () => {
  test("a usage-quota 429 tells the user their quota is used up — not a session limit, no phantom retry", async ({ page }) => {
    await pollerStub(page);
    await stubAuth(page);
    await stubWorkspace(page);
    const promptCalls = await stubPrompt(page, 429, { error: "quota exceeded", event_type: "llm_tokens" });

    await send(page, "summarize the quarter");

    const quotaError = page.getByText(/Usage quota reached \(LLM token limit\)/);
    await expect(quotaError).toBeVisible({ timeout: 15000 });
    await expect(page.getByText(/until your quota resets/)).toBeVisible();
    await expect(page.getByText(/Session limit reached/)).toHaveCount(0);
    expect(promptCalls()).toBe(1);

    // The refusal stays on screen (no countdown hides it) and nothing is
    // re-sent behind the user's back.
    await page.waitForTimeout(2000);
    await expect(quotaError).toBeVisible();
    expect(promptCalls()).toBe(1);

    // The user can dismiss it.
    await page.getByRole("button", { name: "Dismiss" }).click();
    await expect(quotaError).toHaveCount(0);
  });

  test("the active-session cap 429 still shows the session-limit banner", async ({ page }) => {
    await pollerStub(page);
    await stubAuth(page);
    await stubWorkspace(page);
    await stubPrompt(page, 429, { error: "active session limit reached", maxActiveSessions: 2, retryAfter: 30 });

    await send(page, "another session");

    await expect(page.getByText(/Session limit reached/)).toBeVisible({ timeout: 15000 });
    await expect(page.getByText(/Usage quota reached/)).toHaveCount(0);
  });
});
