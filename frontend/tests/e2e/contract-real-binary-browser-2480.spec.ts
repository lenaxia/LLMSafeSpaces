/**
 * #2480 audit D4 — the e2e tier's real-browser × real-binary cell: the
 * composition the #2469 incident actually lived on, executed as ONE path
 * in ONE spec:
 *
 *   the REAL pinned binary's stream (localspawn: OPENCODE_BINARY → PATH →
 *   the pinned cache) → the real SSE (the tracker's subscription →
 *   Authority.Ingest with the production translator → Authority.Events) →
 *   the real /contract-events leg (the ProxyHandler's exact upstream — the
 *   generated connect client's Events op over Basic auth, the frames
 *   re-marshalled to protojson data: lines) → the REAL browser fold
 *   (useContractStream's fromJson + applySequenced, unmocked) → the real
 *   render (the streaming bubble, MID-TURN).
 *
 * This is the origin-pin's Go test's TS twin (cmd/workspace-agentd/
 * livestream_real_binary_2469_test.go): every other spec in this tier
 * drives a ROUTE-INTERCEPTED backend — the real binary appears only in the
 * Go origin-pin (the reference fold, never the browser). Here NOTHING is
 * intercepted except the HOST: the single page.route below is a reverse
 * proxy that re-addresses /api/** to the bridge process; the bytes on the
 * wire are the production chain's own (the SSE bodies are never
 * synthesized by the test — a fulfilled body would be the fake-harness
 * shape the #2469 iteration-1 lesson bans).
 *
 * The bridge (cmd/workspace-agentd/e2e_browser_bridge_2480_test.go) is
 * launched by this spec and wires the production machinery unexported-
 * verbatim (a separate package would re-implement the chain and the
 * composition under test would no longer be the production one). The
 * arm's provider IS the stub relay (the stub-relay arms' posture —
 * LLM_* credentials are minted from the stub, never consulted), so the
 * ONLY environmental prerequisite is the real harness binary itself.
 *
 * Arming: E2E_REAL_BINARY=1 (the CI origin-pin job's precedent — the arm
 * runs where the real binary is provisioned). Without the flag the spec
 * skips LOUDLY naming the gate: the default e2e tier drives the
 * route-intercepted harness, and a silently-absent real-binary cell is
 * exactly the D4 gap. An absent binary (the bridge's BRIDGE-SKIP marker)
 * skips the same way — the skip names the gate, never fakes the wire
 * (governance rule 5).
 *
 * The MID-TURN proof (the origin-pin's verdicts, browser-native): the
 * stub's paced stream paces one delta per 700ms for twelve deltas (≈8.4s
 * of genuine turn), so a partial visible inside the tight window (5s) can
 * only be the LIVE stream — a boundary flush cannot exist before the last
 * delta lands. The growth assertion (a second, longer prefix) proves the
 * accumulation, not one shot. The no-reload proof is the honest marker
 * (the after-load flag nothing re-arms) plus a main-frame navigation
 * counter (the #2480 G2 spec's upgrade, mirrored).
 */
import { test, expect, type Route } from "@playwright/test";
import { spawn, type ChildProcess } from "node:child_process";
import { createInterface } from "node:readline";
import { mkdtempSync } from "node:fs";
import { tmpdir } from "node:os";
import path from "node:path";
import { fileURLToPath } from "node:url";

const ARM_ENV = "E2E_REAL_BINARY";
// The arm's opt-in gate — named, never silent (governance rule 5).
test.skip(process.env[ARM_ENV] !== "1", `${ARM_ENV}!=1: the real-browser × real-binary cell is the opt-in arm (the CI origin-pin job sets it) — the default e2e tier drives the route-intercepted harness; this spec needs the bridge's REAL chain (the real binary → the real SSE → the real browser fold), and running it without the arm would be the D4 gap wearing a green coat`);

interface BridgeInfo {
  proc: ChildProcess;
  port: number;
  base: string;
  workspace: string;
  session: string;
  harnessID: string;
  binary: string;
}

let bridge: BridgeInfo | undefined;
const bridgeLog: string[] = [];

// The spec file lives at frontend/tests/e2e/ — three levels up is the
// repo root (the bridge's compile cwd). ESM-safe: the Playwright
// transpiler runs specs as ES modules (no __dirname).
const REPO_ROOT = path.resolve(path.dirname(fileURLToPath(import.meta.url)), "..", "..", "..");

// The stub's paced completion text (stubrelay's default) — the render's
// expected content family. SENT never substring-collides with it.
const COMPLETION = "the stub relay acknowledges the turn";
// The MID-TURN window: the bridge paces twelve 700ms deltas (≈8.4s of
// genuine turn). A partial visible inside 5s can only be the live stream —
// the earliest possible boundary flush is after the LAST delta (≥8.4s),
// far past this window. If the render waits for any post-turn surface,
// this expect times out: the born-red arm (the #2469 symptom: nothing
// renders live; the composition's absence reddens here). The two margins
// stretch together on slower hosts: provider latency inflates the first
// render AND the settle floor equally, so the window stays between them.
const MID_TURN_WINDOW_MS = 5_000;

const bridgeSkipTag = "BRIDGE-SKIP:";
class SkipSignal extends Error {}

  // eslint-disable-next-line no-empty-pattern -- Playwright's hook signature: the first argument must destructure the fixtures, even when the hook needs only testInfo
  test.beforeAll(async ({}, testInfo) => {
  // The bridge compile (a cold go test -c over the package) can take
  // minutes — the hook gets its own wide budget, never the 30s default.
  testInfo.setTimeout(12 * 60_000);

  const bin = process.env.E2E_BRIDGE_BIN || path.join(
    mkdtempSync(path.join(tmpdir(), "bridge2469-")),
    `e2e-bridge-${process.env.TEST_WORKER_INDEX ?? "0"}`,
  );
  if (!process.env.E2E_BRIDGE_BIN) {
    // The bridge is a package-main TEST (the production wiring is
    // unexported) — compile the test binary and run IT directly, so the
    // handshake lines stream live (go-tool wrapping would buffer).
    await new Promise<void>((resolve, reject) => {
      const p = spawn("go", ["test", "-c", "-tags", "integration", "-o", bin, "./cmd/workspace-agentd"], {
        cwd: REPO_ROOT,
        stdio: ["ignore", "pipe", "pipe"],
      });
      let errTail = "";
      p.stderr?.on("data", (d) => { errTail += d.toString(); });
      p.on("error", reject);
      p.on("exit", (code) => code === 0 ? resolve() : reject(new Error(`the bridge compile failed (${code}): ${errTail.slice(-2000)}`)));
    });
  }

  // An absent binary is the named gate, never a failure: the bridge's
  // BRIDGE-SKIP marker becomes this spec's own loud skip (governance
  // rule 5 — a skip names its gate; it is never a red and never a pass).
  try {
    bridge = await launchBridge(bin);
  } catch (e) {
    if (e instanceof SkipSignal) test.skip(true, e.message);
    throw e;
  }
});

function launchBridge(bin: string): Promise<BridgeInfo> {
  return new Promise<BridgeInfo>((resolve, reject) => {
    console.log(`[bridge-launch] bin=${bin} cwd=${REPO_ROOT}`);
    const proc = spawn(bin, ["-test.run", "TestE2EBridge2480RealBrowserServe", "-test.v", "-test.timeout", "35m"], {
      cwd: REPO_ROOT,
      env: { ...process.env, E2E_BRIDGE_SERVE: "1" },
      stdio: ["ignore", "pipe", "pipe"],
    });
    console.log(`[bridge-launch] pid=${proc.pid}`);
    const deadline = Date.now() + 8 * 60_000;
    let out = "";
    const settle = (fn: () => void) => {
      proc.stdout?.removeAllListeners();
      proc.removeAllListeners();
      fn();
    };
    proc.on("error", (e) => reject(e));
    proc.on("exit", (code) => reject(new Error(`the bridge exited before readiness (code ${code}):\n${out.slice(-3000)}`)));
    createInterface({ input: proc.stdout! }).on("line", (line) => {
      console.log(`[bridge] ${line}`);
      out += line + "\n";
      bridgeLog.push(line);
      if (line.startsWith(bridgeSkipTag)) {
        settle(() => reject(new SkipSignal(line.slice(bridgeSkipTag.length).trim())));
        return;
      }
      if (line.startsWith("BRIDGE READY")) {
        const kv: Record<string, string> = {};
        for (const tok of line.split(/\s+/).slice(2)) {
          const [k, v] = tok.split("=");
          if (k && v) kv[k] = v;
        }
        settle(() => resolve({
          proc,
          port: Number(kv.port),
          base: `http://127.0.0.1:${kv.port}`,
          workspace: kv.workspace!,
          session: kv.session!,
          harnessID: kv.harness!,
          binary: kv.binary ?? "unknown",
        }));
      }
    });
    setTimeout(() => reject(new Error(`the bridge never reported ready in 8m:\n${out.slice(-3000)}`)), deadline - Date.now()).unref();
  });
}

test.afterAll(async () => {
  const proc = bridge?.proc;
  if (!proc) return;
  await new Promise<void>((resolve) => {
    proc.once("exit", () => resolve());
    proc.kill("SIGTERM"); // the bridge's graceful ladder stops the real binary
    setTimeout(() => { try { proc.kill("SIGKILL"); } catch { /* already gone */ } }, 10_000).unref();
    setTimeout(resolve, 15_000).unref();
  });
});

test.describe.serial("#2480 D4 — the real-binary browser cell (the origin-pin's TS twin)", () => {
  test("real_binary_stream_renders_live_in_browser_e2e: the real binary's stream → the real SSE → the real browser fold → the live render, ONE path", async ({ page }) => {
    test.setTimeout(180_000);

    // The ONE interception: the host rewrite. The pattern matches the API
    // PREFIX only (`**/api/**` would also swallow the app's own source
    // modules — src/api/*.ts — and 404 them off the dev server; caught
    // first-hand in the draft run). The request proceeds to the bridge
    // UNCHANGED — method, headers, body, and (critically) the response
    // STREAM pass through natively; the test never synthesizes a byte of
    // the wire. A fulfilled body here would be the fake-harness shape the
    // #2469 iteration-1 lesson bans.
    const rewrite = (r: Route) => {
      const u = new URL(r.request().url());
      return r.continue({ url: bridge!.base + u.pathname + u.search });
    };
    await page.route("**/api/v1/**", rewrite);

    await page.goto(`/chat/${bridge!.workspace}/${bridge!.session}`);

    // The app booted against the REAL chain: the composer is up (auth/me,
    // workspaces, sessions, models all served by the bridge; the contract
    // stream is OPEN — snapshot-first over the real upstream).
    const textarea = page.getByRole("textbox");
    await expect(textarea).toBeVisible({ timeout: 15_000 });

    // The honest no-reload probe: the flag is set AFTER load (nothing
    // re-arms it; a reload wipes it) and main-frame navigations count from
    // now on. A reload reddens the pin.
    await page.evaluate(() => {
      (window as unknown as { __realBinary2469?: boolean }).__realBinary2469 = true;
    });
    let navigations = 0;
    page.on("framenavigated", (frame) => {
      if (frame === page.mainFrame()) navigations++;
    });

    const SENT = "draft the streaming render cell";
    await textarea.fill(SENT);
    // Desktop composer binding: Enter is newline, Ctrl+Enter sends.
    await textarea.press("Control+Enter");

    // THE MID-TURN RENDER (the composition's green arm): the stub's first
    // paced deltas reach the browser INSIDE the tight window — the real
    // binary's emission, the production translator's keyed deltas, the
    // real SSE, the real fold, the live bubble. The history cannot carry
    // the reply yet (the binary persists at completion), so any render in
    // this window is the STREAM's. Born-red arm: the composition's absence
    // (the unjoinable wire, the muted fold) reddens HERE — the render's
    // absence in the browser.
    await expect(
      page.getByText("the stub rel", { exact: false }).first(),
    ).toBeVisible({ timeout: MID_TURN_WINDOW_MS });

    // The render GREW (the streaming shape, not a boundary flush): a
    // longer prefix lands — accumulation across the paced deltas, the
    // origin-pin's midTurn≥2/grew≥1 verdicts in the DOM.
    await expect(
      page.getByText("the stub relay ack", { exact: false }).first(),
    ).toBeVisible({ timeout: 15_000 });

    // The turn completes through the stream (the authoritative tail + the
    // idle) and the transcript converges on the FULL completion text
    // WITHOUT a reload — the history reconcile rides the stream-driven
    // idle, never a manual refresh.
    await expect(page.getByText(COMPLETION, { exact: false }).first()).toBeVisible({ timeout: 20_000 });

    // EXACTLY ONE reply bubble: the streaming buffer's bubble is replaced
    // by the authoritative history bubble (the buffer wipe on the fold's
    // idle), never a dup (the redelivery storm's render shape).
    await expect.poll(() => page.getByText(COMPLETION, { exact: false }).count(), { timeout: 20_000 }).toBe(1);

    // The user's own turn still renders.
    await expect(page.getByText(SENT, { exact: false }).first()).toBeVisible();

    // No reload: the after-load marker survives (a reload would wipe it —
    // nothing re-arms it) and zero main-frame navigations since goto.
    const marker = await page.evaluate(() => (window as unknown as { __realBinary2469?: boolean }).__realBinary2469);
    expect(marker).toBe(true);
    expect(navigations).toBe(0);
  });
});
