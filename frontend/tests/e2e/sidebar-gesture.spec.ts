import { test, expect } from "@playwright/test";
import type { Page, Route } from "@playwright/test";

// #1629 — the full-edge sidebar gesture, end to end in a real browser:
// the full stack (index.css root overscroll policy → app boot → AppShell
// wiring → hook recognition → drawer state) against real layout and the
// real CSS cascade.
//
// Scope honesty: Playwright cannot emulate the OS back-gesture itself
// (that lane is device QA on iOS Safari / Android Chrome — tracked on
// the issue). What this spec proves is the app-level contract: the CSS
// mechanism is actually applied at runtime (computed style on the root
// scroller), the deliberate full-edge gesture opens the drawer 100%
// here, and non-edge swipes stay unclaimed.

const API = "**/api/v1";

async function mockAuthenticated(page: Page) {
  await page.route(`${API}/auth/me`, async (route: Route) => {
    await route.fulfill({
      status: 200,
      contentType: "application/json",
      body: JSON.stringify({
        id: "e2e-user",
        username: "e2e",
        email: "e2e@test.com",
        role: "member",
        active: true,
      }),
    });
  });
  await page.route(`${API}/auth/config`, async (route: Route) => {
    await route.fulfill({
      status: 200,
      contentType: "application/json",
      body: JSON.stringify({
        registrationEnabled: true,
        oidcEnabled: false,
        instanceName: "E2E Test",
      }),
    });
  });
  await page.route(`${API}/workspaces`, async (route: Route) => {
    await route.fulfill({
      status: 200,
      contentType: "application/json",
      body: JSON.stringify({ items: [], pagination: { limit: 20, offset: 0, total: 0 } }),
    });
  });
}

// dispatchSwipe synthesizes a horizontal touch sequence in the browser,
// starting on whatever element actually sits at (fromX, y) — real hit
// testing, real propagation.
async function dispatchSwipe(page: Page, fromX: number, toX: number, y: number) {
  await page.evaluate<void, [number, number, number]>(([fx, tx, yy]) => {
    const mk = (x: number) => new Touch({ identifier: 1, target: document.elementFromPoint(x, yy)!, clientX: x, clientY: yy });
    const opts = (x: number) => ({ touches: [mk(x)], changedTouches: [mk(x)], bubbles: true, cancelable: true });
    const el = document.elementFromPoint(fx, yy) as HTMLElement;
    el.dispatchEvent(new TouchEvent("touchstart", opts(fx)));
    el.dispatchEvent(new TouchEvent("touchmove", opts(tx)));
    el.dispatchEvent(new TouchEvent("touchend", { touches: [], changedTouches: [mk(tx)], bubbles: true, cancelable: true }));
  }, [fromX, toX, y]);
}

test.use({ viewport: { width: 390, height: 844 }, hasTouch: true, isMobile: true });

test.describe("sidebar full-edge gesture (#1629)", () => {
  test("viewport meta carries viewport-fit=cover so safe-area insets engage", async ({ page }) => {
    await mockAuthenticated(page);
    await page.goto("/chat/ws-1/sess-1");
    const meta = page.locator('meta[name="viewport"]');
    await expect(meta).toHaveAttribute("content", /viewport-fit=cover/);
  });

  test("overscroll-behavior-x: none is applied at runtime on the root scroller (html and body)", async ({ page }) => {
    await mockAuthenticated(page);
    await page.goto("/chat/ws-1/sess-1");
    await expect(page.getByRole("button", { name: "Open menu" })).toBeVisible();

    const computed = await page.evaluate(() => ({
      html: getComputedStyle(document.documentElement).overscrollBehaviorX,
      body: getComputedStyle(document.body).overscrollBehaviorX,
    }));
    // The CSS half of the fix: this is what removes the browser's
    // horizontal swipe-back navigation at the platform level.
    expect(computed.html).toBe("none");
    expect(computed.body).toBe("none");
  });

  test("full-edge swipe opens the drawer through the full stack", async ({ page }) => {
    await mockAuthenticated(page);
    await page.goto("/chat/ws-1/sess-1");
    await expect(page.getByRole("button", { name: "Open menu" })).toBeVisible();

    // The absolute left edge — the #1626 strip is gone; with
    // overscroll-behavior-x owning the gesture, the edge is the app's.
    await dispatchSwipe(page, 8, 160, 300);
    await expect(page.getByRole("button", { name: "Close menu" })).toBeVisible({ timeout: 5000 });
  });

  test("non-edge swipe does not open the drawer (content drags stay unopened)", async ({ page }) => {
    await mockAuthenticated(page);
    await page.goto("/chat/ws-1/sess-1");
    await expect(page.getByRole("button", { name: "Open menu" })).toBeVisible();

    await dispatchSwipe(page, 60, 200, 300);
    // Give any mis-recognition a moment to (wrongly) settle.
    await page.waitForTimeout(300);
    await expect(page.getByRole("button", { name: "Open menu" })).toBeVisible();
  });

  test("hamburger opens the drawer from both halves of the button (the always-works path)", async ({ page }) => {
    await mockAuthenticated(page);
    await page.goto("/chat/ws-1/sess-1");
    const toggle = page.getByRole("button", { name: "Open menu" });
    await expect(toggle).toBeVisible();

    // The button's left half sits inside the 30px edge band (header
    // px-3 + 36px button). The #1626 r2 review proved a touchstart
    // preventDefault over a tappable control suppresses its synthetic
    // click — so the #1629 claim must skip interactive targets. Tap the
    // LEFT edge of the button first (the r2 regression class), then the
    // center.
    const box = await toggle.boundingBox();
    expect(box).not.toBeNull();
    await page.touchscreen.tap(box!.x + 6, box!.y + box!.height / 2);
    await expect(page.getByRole("button", { name: "Close menu" })).toBeVisible({ timeout: 5000 });

    // Close via the BACKDROP, not the covered "Close menu" box. When the
    // drawer is open it layers over the header (z-40 drawer vs the plain
    // header flow), so a tap at the close button's coordinates hits the
    // drawer's non-interactive content and does nothing — the test only
    // closed at all when the tap outraced the 200ms slide-in and landed
    // on the backdrop instead (instrumented: pass runs tapped
    // `DIV.fixed.inset-0` = backdrop; fail runs tapped the drawer's
    // "Safe Space" heading and the drawer stayed open → the CI flake,
    // ~170ms crossover, slow runners fail consistently). The backdrop's
    // onClick IS the deterministic touch close affordance; tap it inside
    // the uncovered 10% strip right of the 90vw drawer (390px viewport →
    // drawer ends at 351px; tap at 375) and outside the 30px edge band.
    const vp = page.viewportSize();
    if (!vp) throw new Error("viewport size unavailable");
    await page.touchscreen.tap(vp.width - 15, vp.height / 2);
    await expect(page.getByRole("button", { name: "Open menu" })).toBeVisible({ timeout: 5000 });

    // The drawer slides out over 200ms: wait until the hamburger's box is
    // actually the hit-test target at the tap point (the same race, on
    // the way out), then re-open from the center.
    await page.waitForFunction(
      ([px, py]) => {
        const el = document.elementFromPoint(px ?? 0, py ?? 0);
        return el !== null && el.closest("button[aria-label='Open menu']") !== null;
      },
      [box!.x + box!.width / 2, box!.y + box!.height / 2],
    );
    await page.touchscreen.tap(box!.x + box!.width / 2, box!.y + box!.height / 2);
    await expect(page.getByRole("button", { name: "Close menu" })).toBeVisible({ timeout: 5000 });
  });

  test("the open drawer is 90% of the viewport width and the remaining 10% backdrop closes it", async ({ page }) => {
    await mockAuthenticated(page);
    await page.goto("/chat/ws-1/sess-1");
    await page.getByRole("button", { name: "Open menu" }).click();
    await expect(page.getByRole("button", { name: "Close menu" })).toBeVisible({ timeout: 5000 });

    const vp = page.viewportSize();
    if (!vp) throw new Error("viewport size unavailable");
    const drawer = page.locator('div[aria-label="Navigation"]');
    // Wait out the 200ms slide-in, then pin the geometry: 0.9 * 390 = 351.
    await expect.poll(async () => (await drawer.boundingBox())?.x ?? -1).toBe(0);
    const box = await drawer.boundingBox();
    expect(box).not.toBeNull();
    expect(Math.round(box!.width)).toBe(Math.round(vp.width * 0.9));
    // The inner <aside> fills the drawer (not the desktop 16rem column).
    const aside = await page.locator('aside[aria-label="Navigation"]').boundingBox();
    expect(Math.round(aside!.width)).toBe(Math.round(vp.width * 0.9));

    // The uncovered strip hit-tests to the backdrop, and tapping it closes.
    const tapX = vp.width - Math.floor((vp.width * 0.1) / 2);
    const hit = await page.evaluate(([x, y]) => {
      const el = document.elementFromPoint(x ?? 0, y ?? 0);
      return el?.classList.contains("inset-0") ?? false;
    }, [tapX, vp.height / 2]);
    expect(hit).toBe(true);
    await page.touchscreen.tap(tapX, vp.height / 2);
    await expect(page.getByRole("button", { name: "Open menu" })).toBeVisible({ timeout: 5000 });
  });
});
