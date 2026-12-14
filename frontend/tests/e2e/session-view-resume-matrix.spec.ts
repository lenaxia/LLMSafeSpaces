import { test, expect, type Page } from "@playwright/test";
import {
  RESUME_SES,
  assertSessionViewAlive,
  liveSessionRow,
  openLiveSession,
  routeLiveStreams,
  setupRestMocks,
  startLiveStreams,
  type HarnessShape,
} from "./helpers/sessionResume";

/**
 * CLASS-LEVEL regression matrix — the session-view contract for ALL
 * navigation/resume shapes and BOTH harnesses:
 *
 *   A mid-turn session view — however it is (re)reached — shows busy and
 *   streams new messages live until turn end.
 *
 * Parametrized over:
 *   - return paths: session-switch ("tab switch": same-workspace sidebar
 *     navigation, ChatPage stays mounted, the render buffer resets),
 *     route-change (ChatPage unmounts; the contract stream tears down
 *     and re-arms snapshot-first on return), and full-reconnect (a full
 *     client reboot mid-turn, then the return).
 *   - harnesses: phrase-only (pi — the phrase is the wire id) and
 *     additive-pair (opencode — rows carry the harness internal id; the
 *     alias seam resolves them client-side).
 *
 * Every cell also lands the degraded-authority kill (a busy-snapshot
 * flight answering derived_busy:false for the live session) while the
 * viewer is away — the exact mid-turn event the 30s lease recheck
 * surfaces when the presence read is stale. "A returning viewer sees a
 * dead view" is a FAILING TEST for any future change, never a live
 * incident: each cell fails on pre-fix code (badge removed with nothing
 * to re-latch it; the render gate hides the streamed parts) and passes
 * post-fix (the fold gate + the contract confirm keep the view alive).
 */

type ReturnPath = "session-switch" | "route-change" | "full-reconnect";

const RETURN_PATHS: Array<{ id: ReturnPath; label: string }> = [
  { id: "session-switch", label: "tab switch (same-workspace session switch)" },
  { id: "route-change", label: "route change (ChatPage unmount + re-arm)" },
  { id: "full-reconnect", label: "full reconnect (client reboot mid-turn)" },
];

const HARNESS_SHAPES: HarnessShape[] = [
  { name: "phrase-only" },
  { name: "additive-pair", internalSessionId: "ses_harness_resume42" },
];

async function navigateAway(page: Page, path: ReturnPath): Promise<void> {
  if (path === "session-switch") {
    await page.getByRole("button", { name: /Other session/ }).first().click();
    await expect(page.getByText(/Other session/).first()).toBeVisible();
  } else if (path === "route-change") {
    await page.getByRole("button", { name: /Workflows/ }).first().click();
    await expect(page.getByText(/Workflows/).first()).toBeVisible();
  } else {
    // full-reconnect: a full client reboot on the away page (every
    // stream, cache, and provider map re-initializes from zero).
    await page.getByRole("button", { name: /Other session/ }).first().click();
    await expect(page.getByText(/Other session/).first()).toBeVisible();
    await page.reload();
    await expect(page.getByText(/Other session/).first()).toBeVisible({ timeout: 15_000 });
  }
}

async function navigateBack(page: Page, path: ReturnPath): Promise<void> {
  if (path === "route-change") {
    // The sidebar persists (AppShell) — click the live session row.
    await liveSessionRow(page).click();
  } else {
    await liveSessionRow(page).click();
    // session-switch/full-reconnect land on the live session by route.
    await expect(page).toHaveURL(new RegExp(`${RESUME_SES.replace(/[.*+?^${}()|[\]\\]/g, "\\$&")}$`), { timeout: 10_000 });
  }
}

for (const path of RETURN_PATHS) {
  for (const harness of HARNESS_SHAPES) {
    test(`resume[${path.id} × ${harness.name}]: mid-turn return stays busy + streams until turn end`, async ({ page }, testInfo) => {
      const logs = await setupRestMocks(page);
      const live = await startLiveStreams(harness);
      try {
        await routeLiveStreams(page, live);
        await openLiveSession(page);

        // Away; the degraded-authority kill lands while away (the
        // mid-turn lease-recheck shape); then the return.
        await navigateAway(page, path.id);
        await page.waitForTimeout(1200);
        live.publishStaleIdleFlight();
        await page.waitForTimeout(800);
        await navigateBack(page, path.id);
        await page.waitForTimeout(400);

        // The contract: busy indicator + live message streaming resume —
        // before turn end (the mock never idles the fold or the row).
        await assertSessionViewAlive(page, live);
      } finally {
        if (testInfo.status === "failed" || testInfo.status === "timedOut") {
          await testInfo.attach("browser-console", { body: logs.join("\n"), contentType: "text/plain" });
        }
        await live.close();
      }
    });
  }
}

// The matrix's guard against false-green: with the kill landing, the
// no-fix badge is genuinely gone (the removal is observable) — this pin
// exists so a future mock/app change cannot silently weaken the matrix.
// The removal transit is made DETERMINISTIC (review round 1, finding 3):
// the delta pump is parked (and any in-flight frame drained) before the
// flight lands, so nothing can re-latch the removed entry while the
// assertion observes it — no swallowed rejection, the guard can fail.
test("resume-guard: the stale flight really removes the provider badge (pre-fix observable)", async ({ page }, testInfo) => {
  const logs = await setupRestMocks(page);
  const live = await startLiveStreams({ name: "phrase-only" });
  try {
    await routeLiveStreams(page, live);
    await openLiveSession(page);
    const row = liveSessionRow(page);

    // Park the pump, drain any in-flight delta (one pump period), then
    // land the degraded-authority kill: with no PART_* event and no
    // fold publish arriving, the flight commit's removal is the only
    // state change left — the badge MUST go hidden. If a future change
    // makes the removal a no-op (the exact silent-weakening scenario
    // this guard exists to catch), this assertion fails the test.
    live.pauseDeltas();
    await page.waitForTimeout(800);
    live.publishStaleIdleFlight();
    await expect(row.locator('[data-busy="true"]')).toBeHidden({ timeout: 3_000 });

    // The heal (the fix's contract): the pump resumes and the next
    // delta's live evidence re-latches what the flight removed.
    live.resumeDeltas();
    await expect(row.locator('[data-busy="true"]')).toBeVisible({ timeout: 10_000 });
  } finally {
    if (testInfo.status === "failed" || testInfo.status === "timedOut") {
      await testInfo.attach("browser-console", { body: logs.join("\n"), contentType: "text/plain" });
    }
    await live.close();
  }
});
