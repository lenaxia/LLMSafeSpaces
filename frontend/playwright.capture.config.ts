import { defineConfig } from "@playwright/test";

/**
 * The #2305 demo-capture config — the ONLY place video recording is
 * enabled in this repo. The plain e2e suite (playwright.config.ts) stays
 * video-free; this config exists for scripts/capture-demo-assets.sh,
 * which drives demo-capture.spec.ts at human pace (DEMO_CAPTURE=1) and
 * converts the recording to docs/assets/demo.gif.
 *
 * BASE_URL plumbing (the capture script's contract):
 *   - BASE_URL set → the target is an already-running deployment; NO
 *     webServer is started here, the run attaches to that origin. The
 *     API stubs live in the spec (browser-bound route interception), so
 *     the capture works against any deployment of the frontend.
 *   - BASE_URL unset → this config owns the dev stack: the Vite dev
 *     server on CAPTURE_PORT (default 5199 — deliberately off the e2e
 *     suite's 5173 so a capture never latches onto a sibling worktree's
 *     e2e server; see playwright.config.ts's E2E_PORT note).
 */
const BASE_URL = process.env.BASE_URL ?? "";
const PORT = Number(process.env.CAPTURE_PORT ?? 5199);

export default defineConfig({
  testDir: "./tests/e2e",
  // Only the demo spec — a capture is one browser run, not the suite.
  testMatch: "demo-capture.spec.ts",
  timeout: 120_000,
  // One browser, one video: parallel capture runs would race the assets.
  workers: 1,
  retries: 0,
  use: {
    baseURL: BASE_URL || `http://localhost:${PORT}`,
    headless: true,
    viewport: { width: 1280, height: 800 },
    // The GIF's source: 1280x800 (README width cap), full run of the
    // single demo test — the chat exchange, the suspend, the resume.
    video: { mode: "on", size: { width: 1280, height: 800 } },
    screenshot: "off",
  },
  outputDir: "./test-results/demo-capture",
  ...(BASE_URL
    ? {}
    : {
        webServer: {
          command: `npm run dev -- --port ${PORT} --strictPort`,
          port: PORT,
          reuseExistingServer: true,
          // Generous cold-start budget: a cold vite (first-run dependency
          // optimization) can exceed 10s on slow runners — the server
          // readiness wait gets the wide window, never the test.
          timeout: 60_000,
        },
      }),
});
