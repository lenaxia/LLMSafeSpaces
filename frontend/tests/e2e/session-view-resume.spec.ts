import { test, expect } from "@playwright/test";
import {
  assertSessionViewAlive,
  liveSessionRow,
  openLiveSession,
  routeLiveStreams,
  setupRestMocks,
  startLiveStreams,
} from "./helpers/sessionResume";

/**
 * Session-view resume — the click-away/click-back instance pin.
 *
 * SYMPTOM (owner-observed 2026-12-13, pi AND opencode 2.4.5 sessions):
 * mid-turn, clicking away from a session and back leaves the view dead —
 * no busy badge, no new messages — until the turn ENDS (the idle-triggered
 * reconcile revives it).
 *
 * ROOT CAUSE (two legs, one contract breach):
 *
 * 1. The busy/streaming display truth is a SINGLE-LEGGED leased cache.
 *    SessionActivityProvider.busySessions is refreshed only by
 *    user-stream evidence — transition deltas (the presence watcher
 *    emits on transitions only) and presence-flight commits. Since
 *    #2151 lane 4b (222c2d820) the lease is 30s and the flight's
 *    authority is the session_presence read: a mid-turn flight whose
 *    authority answer is stale/degraded (derived_busy:false) REMOVES
 *    the entry, and nothing re-latches it — the live contract-stream
 *    deltas (direct proof the turn runs) feed nothing. The commit's
 *    idle mirror also flips the sessions-cache row to idle.
 *
 * 2. ChatView's render gate is keyed to that map:
 *    streaming = localStreaming || isSessionBusy(provider). With the
 *    entry gone, the StreamingIndicator disappears AND every streamed
 *    part (streaming && hasStreamedContent) is hidden — even though the
 *    contract stream (re-armed snapshot-first on the return; the fold
 *    says BUSY) keeps delivering deltas into sseStreamParts. The view
 *    is dead until turn end: contract SESSION_STATUS idle →
 *    reconcileOnIdle → history refetch → messages appear.
 *
 * FIX (harness-agnostic — the contract fold is the pod's projection for
 * BOTH phrase-keyed (pi) and additive-pair (opencode) sessions):
 *   - ChatView's streaming gate also honors the viewed session's fold
 *     status (foldSaysViewedBusy) — the pod's live authority rides the
 *     same connection as the deltas.
 *   - Live contract evidence re-latches the provider entry
 *     (confirmSessionBusy: fold-publish leg + PART_* delta leg,
 *     half-lease throttled; the authority still governs between
 *     confirms).
 *
 * BORN-RED: on pre-fix code the stale flight kills the badge mid-turn
 * (nothing re-latches it) and the render gate hides every streamed part
 * — all three assertions below fail. Post-fix, the fold gate keeps the
 * view alive and the contract confirm heals the badge within a delta
 * tick.
 */

test.describe("session-view resume (click-away/click-back mid-turn)", () => {
  // The plain-navigation control: away/back alone never kills the view.
  test("control — same-workspace away/back keeps busy + live deltas", async ({ page }, testInfo) => {
    const logs = await setupRestMocks(page);
    const live = await startLiveStreams({ name: "phrase-only" });
    try {
      await routeLiveStreams(page, live);
      await openLiveSession(page);

      await page.getByRole("button", { name: /Other session/ }).first().click();
      await expect(page.getByText(/Other session/).first()).toBeVisible();
      await page.waitForTimeout(800);
      await liveSessionRow(page).click();
      await page.waitForTimeout(800);

      await assertSessionViewAlive(page, live);
    } finally {
      if (testInfo.status === "failed" || testInfo.status === "timedOut") {
        await testInfo.attach("browser-console", { body: logs.join("\n"), contentType: "text/plain" });
      }
      await live.close();
    }
  });

  // The instance pin: the stale-authority flight (what the 30s lease
  // recheck surfaces whenever the presence read degrades mid-turn) lands
  // while the viewer is away; on return the view MUST still be alive.
  test("stale-authority flight mid-turn — the returning view stays busy + streams", async ({ page }, testInfo) => {
    const logs = await setupRestMocks(page);
    const live = await startLiveStreams({ name: "phrase-only" });
    try {
      await routeLiveStreams(page, live);
      await openLiveSession(page);

      // The turn-start transition (user stream) + the deltas have
      // latched busy; step away.
      await page.getByRole("button", { name: /Other session/ }).first().click();
      await expect(page.getByText(/Other session/).first()).toBeVisible();
      await page.waitForTimeout(1200);

      // The degraded-authority kill, while away: a busy-snapshot flight
      // whose snapshot row answers derived_busy:false for the live
      // session. The commit removes the provider's busy entry (its
      // confirmEventId ≤ cursor) and mirrors the cache row to idle.
      live.publishStaleIdleFlight();
      await page.waitForTimeout(800);

      // Back to the live session. The turn is STILL running (the
      // contract stream never idles — no end-of-turn anywhere).
      await liveSessionRow(page).click();
      await page.waitForTimeout(400);

      await assertSessionViewAlive(page, live);
    } finally {
      if (testInfo.status === "failed" || testInfo.status === "timedOut") {
        await testInfo.attach("browser-console", { body: logs.join("\n"), contentType: "text/plain" });
      }
      await live.close();
    }
  });

  // The badge-heal leg in isolation: the kill lands while the viewer
  // WATCHES — the badge must return within a delta tick (the contract
  // confirm re-latches what the stale flight removed).
  test("stale-authority flight while watching — the badge heals from live evidence", async ({ page }, testInfo) => {
    const logs = await setupRestMocks(page);
    const live = await startLiveStreams({ name: "phrase-only" });
    try {
      await routeLiveStreams(page, live);
      await openLiveSession(page);
      const row = liveSessionRow(page);

      live.publishStaleIdleFlight();

      // Pre-fix this stays hidden forever (nothing re-latches); post-fix
      // the next PART_DELTA re-latches the entry (≤ one delta tick).
      await expect(row.locator('[data-busy="true"]')).toBeVisible({ timeout: 10_000 });
      // And the streamed parts never stopped rendering (the fold gate).
      await assertSessionViewAlive(page, live);
    } finally {
      if (testInfo.status === "failed" || testInfo.status === "timedOut") {
        await testInfo.attach("browser-console", { body: logs.join("\n"), contentType: "text/plain" });
      }
      await live.close();
    }
  });
});
