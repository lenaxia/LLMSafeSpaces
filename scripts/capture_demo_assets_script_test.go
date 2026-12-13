// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package scripts_test

// capture_demo_assets_script_test.go — structure pins for
// scripts/capture-demo-assets.sh (#2305 Phase 0, the demo GIF/stills
// capture). Same philosophy as workspace_lifecycle_script_test.go and
// local/dev_preview_script_test.go: the script is capture glue that
// needs a browser stack; mocking Playwright/ffmpeg would test the
// mocks. What IS pinnable deterministically — and what past incidents
// of this script class actually break:
//
//   - bash syntax validity (bash -n);
//   - BASE_URL plumbing: a real-deployment capture must never start
//     the dev stack (pinned structurally here, behaviorally below);
//   - the capture run contract: demo-capture.spec.ts via the capture
//     config (the ONLY video-on config), DEMO_CAPTURE=1 human pacing,
//     DEMO_STILLS_DIR written next to the GIF;
//   - the blank-lead trim (negate+blackframe uniform-frame detection)
//     and the two-pass palette GIF conversion (palettegen/paletteuse);
//   - the output budget: <8MB, 20-30s (18-35 enforced, the deterministic
//     pacing gives ~26s), width <=1280;
//   - the ASSETS STAY SHIPPED: the committed GIF + stills exist with
//     non-blank sizes — deleting the assets from docs/assets/ reddens
//     this suite, not just the README.

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const captureScript = "capture-demo-assets.sh"

func captureScriptBody(t *testing.T) string {
	t.Helper()
	_, thisFile, _, _ := runtime.Caller(0)
	//nolint:gosec // test fixture read of a checked-in script
	data, err := os.ReadFile(filepath.Join(filepath.Dir(thisFile), captureScript))
	require.NoError(t, err)
	return string(data)
}

func TestCaptureDemoAssetsScript_BashSyntax(t *testing.T) {
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("bash not on PATH")
	}
	_, thisFile, _, _ := runtime.Caller(0)
	//nolint:gosec // fixed script path beside this test, constant argv
	out, err := exec.Command("bash", "-n", filepath.Join(filepath.Dir(thisFile), captureScript)).CombinedOutput()
	require.NoError(t, err, "bash -n must parse: %s", out)
}

// TestCaptureDemoAssetsScript_ContractFragments pins the load-bearing
// rows: each leg keeps its fragment, or the capture silently stops
// honoring the contract it exists for.
func TestCaptureDemoAssetsScript_ContractFragments(t *testing.T) {
	s := captureScriptBody(t)

	rows := []struct {
		fragment string
		why      string
	}{
		// BASE_URL plumbing: the knob exists, is probed, and dies with
		// guidance instead of starting a doomed capture.
		{`BASE_URL="${BASE_URL:-}"`, "the BASE_URL knob must exist"},
		{`curl -fsS --max-time 10 -o /dev/null "${BASE_URL}"`, "a set BASE_URL must be probed for reachability before the run"},
		{`die "BASE_URL (${BASE_URL}) is not reachable`, "an unreachable BASE_URL must die loudly with the fix in the message"},
		// The dev-stack default: npm ci only when node_modules is absent,
		// the pinned browser, the Vite dev server owned by the capture
		// config (CAPTURE_PORT, off the e2e suite's 5173).
		{`(cd "${FRONTEND_DIR}" && npm ci)`, "a cold checkout must npm ci before the capture can run"},
		{`npx playwright install chromium`, "the pinned browser must be installed (CI's e2e lanes do the same)"},
		{`CAPTURE_PORT="${CAPTURE_PORT:-5199}"`, "the capture port knob must default off the e2e suite's 5173"},
		// The run: the capture config (the ONLY video-on config), the
		// human-pace switch, stills written to the assets dir, BASE_URL
		// passed through, and the output dir cleaned so video discovery
		// finds THIS run's recording.
		{`npx playwright test -c playwright.capture.config.ts`, "the capture must run the demo spec via the capture config"},
		{`DEMO_CAPTURE=1`, "the spec must run in human-paced capture mode"},
		{`DEMO_STILLS_DIR="${ASSETS_DIR}"`, "the spec's stills must land in the assets dir"},
		{`BASE_URL="${BASE_URL}"`, "BASE_URL must be passed through to the capture config (its no-webServer contract)"},
		{`VIDEO_IN="${VIDEO_IN:-}"`, "the re-encode knob must exist (an existing recording, no capture run)"},
		{`rm -rf "${CAPTURE_OUT_DIR}"`, "the capture output dir must be cleaned so video discovery is deterministic"},
		// The blank-lead trim: uniform-frame detection, the all-blank die
		// (BEFORE the trim decision — the guard order is the contract),
		// and the min-content leading-run guard (the 61s-cold-lead shape
		// the trim exists for).
		{`negate,blackframe=amount=${BLANK_AMOUNT}:threshold=${BLANK_THRESHOLD}`, "the trim must detect uniform frames (the dev-server cold-start lead)"},
		{`MIN_CONTENT_SECONDS=15`, "the trim must leave the demo's minimum content behind (the long-cold-lead shape)"},
		{`die "the recording has no content frames`, "an all-blank recording must die loudly, never convert to a blank GIF"},
		{`'BEGIN { exit !(last >= total - 0.5) }'`, "the all-blank check must fire on a uniform run that reaches the recording's end"},
		{`'BEGIN { exit !(total - last >= min) }'`, "the trim decision must guard on the trailing CONTENT run, not on half the recording (a 61s cold lead over 22s of content is the trim's own worst case)"},
		// The two-pass palette conversion (the ffmpeg idiom).
		{`palettegen=stats_mode=diff`, "pass 1 must derive the moving-pixel palette"},
		{`paletteuse=dither=bayer:bayer_scale=4`, "pass 2 must map frames onto the palette with bayer dither"},
		{`scale=${GIF_WIDTH}:-1:flags=lanczos`, "the GIF width must be capped (lanczos)"},
		// The output budget — a broken capture dies, never ships.
		{`MAX_GIF_BYTES=$((8 * 1024 * 1024))`, "the 8MB README-embed budget must be enforced"},
		{`MIN_GIF_SECONDS=18`, "the duration floor must exist"},
		{`MAX_GIF_SECONDS=35`, "the duration ceiling must exist"},
		// The stills contract: the three README stills are verified.
		{`STILL_CHAT="${ASSETS_DIR}/demo-chat.png"`, "the chat still must be verified"},
		{`STILL_SUSPENDED="${ASSETS_DIR}/demo-suspended.png"`, "the suspended still must be verified"},
		{`STILL_RESUMED="${ASSETS_DIR}/demo-resumed.png"`, "the resumed still must be verified"},
		// The manifest pointer (the honesty note lives there).
		{`manifest + reproduction: docs/assets/README.md`, "the summary must point at the manifest"},
	}
	for _, r := range rows {
		if !strings.Contains(s, r.fragment) {
			t.Errorf("script lost its %s — fragment %q not found", r.why, r.fragment)
		}
	}

	// ASSETS_DIR defaults to docs/assets — the README/docs-site contract
	// (docs/** changes redeploy the MkDocs site, which serves the assets).
	if !strings.Contains(s, `ASSETS_DIR="${ASSETS_DIR:-${REPO_ROOT}/docs/assets}"`) {
		t.Error("assets must default to docs/assets (the README embed + docs-site contract)")
	}
}

// TestCaptureDemoAssetsScript_CaptureConfig pins the config the script
// drives: the ONLY video-on Playwright config in the repo, the BASE_URL
// no-webServer branch, and the video/output settings the script's video
// discovery depends on.
func TestCaptureDemoAssetsScript_CaptureConfig(t *testing.T) {
	_, thisFile, _, _ := runtime.Caller(0)
	//nolint:gosec // test fixture read of a checked-in config
	data, err := os.ReadFile(filepath.Join(filepath.Dir(thisFile), "..", "frontend", "playwright.capture.config.ts"))
	require.NoError(t, err)
	s := string(data)

	rows := []struct {
		fragment string
		why      string
	}{
		{`testMatch: "demo-capture.spec.ts"`, "a capture is one browser run of the demo spec, not the suite"},
		{`video: { mode: "on", size: { width: 1280, height: 800 } }`, "video recording is THIS config's contract (the plain e2e config stays video-free)"},
		{`workers: 1`, "one browser, one video — parallel captures would race the assets"},
		{`outputDir: "./test-results/demo-capture"`, "the script's video discovery dir agreement"},
		{`...(BASE_URL`, "BASE_URL must conditionally skip the webServer (real-deployment capture attaches to the origin)"},
		{`npm run dev -- --port ${PORT} --strictPort`, "the default path starts the Vite dev server"},
		{`process.env.CAPTURE_PORT ?? 5199`, "the capture port default (off the e2e suite's 5173)"},
	}
	for _, r := range rows {
		if !strings.Contains(s, r.fragment) {
			t.Errorf("capture config lost its %s — fragment %q not found", r.why, r.fragment)
		}
	}

	// The webServer block must be INSIDE the conditional's no-BASE_URL
	// arm — and the BASE_URL arm must yield NOTHING (the `? {}` empty
	// arm). A BASE_URL capture that also started a dev server would be a
	// lie; an inverted conditional would be the same lie.
	condIdx := strings.Index(s, "...(BASE_URL")
	require.GreaterOrEqual(t, condIdx, 0, "the BASE_URL conditional must exist")
	emptyArm := strings.Index(s[condIdx:], "? {}")
	require.GreaterOrEqual(t, emptyArm, 0, "the BASE_URL arm of the conditional must be the empty arm (no webServer)")
	webServerIdx := strings.Index(s, "webServer:")
	require.GreaterOrEqual(t, webServerIdx, 0, "the webServer block must exist")
	assert.Less(t, condIdx+emptyArm, webServerIdx,
		"the empty arm must precede webServer — BASE_URL set means NO dev server")
}

// TestCaptureDemoAssetsScript_SpecFlowPins pins the flow the spec
// drives — the thesis beats and the honesty of the stubbing strategy.
func TestCaptureDemoAssetsScript_SpecFlowPins(t *testing.T) {
	_, thisFile, _, _ := runtime.Caller(0)
	//nolint:gosec // test fixture read of a checked-in spec
	data, err := os.ReadFile(filepath.Join(filepath.Dir(thisFile), "..", "frontend", "tests", "e2e", "demo-capture.spec.ts"))
	require.NoError(t, err)
	s := string(data)

	rows := []struct {
		fragment string
		why      string
	}{
		{`process.env.DEMO_CAPTURE`, "the spec's two modes (fast e2e / human-paced capture) hang off this switch"},
		{`DEMO_STILLS_DIR`, "capture mode requires the stills dir — the spec's own guard"},
		{`state.suspendCalls`, "the suspend verb must actually be driven (and counted)"},
		{`state.activateCalls`, "the resume verb must actually be driven (and counted)"},
		{"page.route(`${API}/workspaces/${WS}/suspend`", "the API is stubbed at the browser boundary (route interception)"},
		{"page.route(`${API}/workspaces/${WS}/activate`", "the resume stub is the browser-boundary contract too"},
		{"await page.screenshot({ path: `${STILLS_DIR}/${name}`", "the stills are written by the spec at the asserted beats"},
	}
	for _, r := range rows {
		if !strings.Contains(s, r.fragment) {
			t.Errorf("demo spec lost its %s — fragment %q not found", r.why, r.fragment)
		}
	}

	// THE verdict beat: after resume, BOTH turns of history are asserted
	// visible — "it remembers" is pinned, not implied.
	resumeIdx := strings.Index(s, `Resume to chat`)
	require.GreaterOrEqual(t, resumeIdx, 0, "the resume action must exist")
	tail := s[resumeIdx:]
	assert.Contains(t, tail, "SEED_PROMPT", "the resumed session must assert the SEEDED turn is visible")
	assert.Contains(t, tail, "DEMO_PROMPT", "the resumed session must assert the DEMO turn is visible")

	// The three stills exist by name in the spec (the script verifies
	// them on disk; this pins the names agree).
	for _, name := range []string{"demo-chat.png", "demo-suspended.png", "demo-resumed.png"} {
		assert.Contains(t, s, name, "the spec must write the %s still (name agreement with the script/manifest)", name)
	}
}

// TestCaptureDemoAssetsScript_ManifestHonesty pins the manifest: the
// reproduction command, the BASE_URL variant, and the honesty note —
// the manifest must never drift into implying a live-cluster capture.
func TestCaptureDemoAssetsScript_ManifestHonesty(t *testing.T) {
	_, thisFile, _, _ := runtime.Caller(0)
	//nolint:gosec // test fixture read of a checked-in manifest
	data, err := os.ReadFile(filepath.Join(filepath.Dir(thisFile), "..", "docs", "assets", "README.md"))
	require.NoError(t, err)
	s := string(data)

	rows := []struct {
		fragment string
		why      string
	}{
		{`bash scripts/capture-demo-assets.sh`, "the exact reproduction command"},
		{`BASE_URL=`, "the real-deployment variant must be documented"},
		{`The UI is the product; the data is illustrative`, "the honesty thesis, verbatim"},
		{`API is stubbed at the browser boundary`, "what exactly is stubbed must be stated"},
		{`not** a live-cluster capture`, "a live-cluster implication is the one lie this manifest must never tell"},
		{`demo.gif`, "the GIF must be named"},
		{`demo-chat.png`, "the chat still must be named"},
		{`demo-suspended.png`, "the suspended still must be named"},
		{`demo-resumed.png`, "the resumed still must be named"},
	}
	for _, r := range rows {
		if !strings.Contains(s, r.fragment) {
			t.Errorf("manifest lost its %s — fragment %q not found", r.why, r.fragment)
		}
	}

	// The manifest must point at the real-cluster suites that make the
	// depicted behavior TRUE (the capture makes it visible; those make
	// it true — the two-sided honesty).
	assert.Contains(t, s, "local/test.sh", "the kind-tier persistence pin must be credited")
}

// TestCaptureDemoAssetsScript_AssetsShipped pins the committed assets
// themselves: the GIF and the three stills exist, the GIF is a real GIF
// under the 8MB budget, and the stills are content-rich (a blank
// screenshot is a ~5KB file — the size floor is the cheap blankness
// guard). Deleting the assets reddens this suite, not just the README.
func TestCaptureDemoAssetsScript_AssetsShipped(t *testing.T) {
	_, thisFile, _, _ := runtime.Caller(0)
	dir := filepath.Join(filepath.Dir(thisFile), "..", "docs", "assets")

	// GIF magic bytes — a corrupted/truncated file fails here, before
	// any ffprobe dependency.
	//nolint:gosec // test fixture read of a committed asset
	gif, err := os.ReadFile(filepath.Join(dir, "demo.gif"))
	require.NoError(t, err, "docs/assets/demo.gif must be committed (the README embeds it)")
	assert.True(t, bytes.HasPrefix(gif, []byte("GIF87a")) || bytes.HasPrefix(gif, []byte("GIF89a")),
		"demo.gif must start with the GIF magic bytes")
	assert.Less(t, len(gif), 8*1024*1024, "demo.gif must stay under the 8MB README-embed budget")

	for _, still := range []string{"demo-chat.png", "demo-suspended.png", "demo-resumed.png"} {
		info, err := os.Stat(filepath.Join(dir, still))
		require.NoError(t, err, "the %s still must be committed", still)
		assert.Greater(t, info.Size(), int64(10*1024), "%s looks blank (a blank 1280x800 PNG is ~5KB)", still)
	}

	// Duration + width: ffprobe-gated (skipped where ffprobe is absent);
	// the budget envelope matches the script's own enforcement.
	if _, err := exec.LookPath("ffprobe"); err != nil {
		t.Skip("ffprobe not on PATH")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	//nolint:gosec // fixed asset path, constant argv against committed data
	out, err := exec.CommandContext(ctx, "ffprobe", "-v", "error",
		"-show_entries", "format=duration", "-select_streams", "v:0",
		"-show_entries", "stream=width", "-of", "csv=p=0",
		filepath.Join(dir, "demo.gif")).CombinedOutput()
	require.NoError(t, err, "ffprobe on demo.gif: %s", out)
	fields := strings.Fields(strings.TrimSpace(string(out)))
	require.GreaterOrEqual(t, len(fields), 1, "unexpected ffprobe output: %q", out)
	duration, err := strconv.ParseFloat(fields[len(fields)-1], 64)
	require.NoError(t, err, "parse duration from %q", out)
	assert.InDelta(t, 26.0, duration, 9.0, "demo.gif duration must stay in the 20-30s band (18-35 enforced), got %.1fs", duration)
}

// TestCaptureDemoAssetsScript_BASEURLNeverStartsDevStack is the
// behavioral pin of the BASE_URL contract: a set-but-dead BASE_URL must
// die at the reachability probe — BEFORE any dependency work, with the
// no-dev-stack log line already on record. Needs the phase-0 tools on
// PATH (skipped where the capture stack is absent).
func TestCaptureDemoAssetsScript_BASEURLNeverStartsDevStack(t *testing.T) {
	for _, cmd := range []string{"bash", "node", "npm", "npx", "ffmpeg", "ffprobe", "curl"} {
		if _, err := exec.LookPath(cmd); err != nil {
			t.Skipf("%s not on PATH", cmd)
		}
	}
	_, thisFile, _, _ := runtime.Caller(0)
	script := filepath.Join(filepath.Dir(thisFile), captureScript)

	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	//nolint:gosec // fixed script path beside this test, constant argv
	cmd := exec.CommandContext(ctx, "bash", script)
	cmd.Env = append(os.Environ(), "BASE_URL=http://127.0.0.1:1") // nothing listens on port 1
	out, err := cmd.CombinedOutput()

	require.Error(t, err, "a dead BASE_URL must fail the script (got output: %s)", out)
	combined := string(out)
	assert.Contains(t, combined, "no dev stack is started",
		"the BASE_URL path must log that it never starts the dev stack")
	assert.Contains(t, combined, "not reachable", "the failure must name the reachability problem")
	assert.Contains(t, combined, "BASE_URL", "the failure must name the BASE_URL knob")
	assert.NotContains(t, combined, "Phase 1/4",
		"a dead BASE_URL must die at phase 0 — before npm ci or any dev-server work")
}

// TestCaptureDemoAssetsScript_AllBlankRecordingDies is the behavioral
// pin of the all-blank die (review round 1, finding 1): a recording
// whose uniform run reaches the end never painted — the script must
// die in Phase 3, BEFORE the conversion, so a blank capture can never
// ship a blank GIF that passes every Phase-4 budget gate. The fixture
// is an ffmpeg-generated uniform source (no capture run needed).
func TestCaptureDemoAssetsScript_AllBlankRecordingDies(t *testing.T) {
	for _, cmd := range []string{"bash", "ffmpeg", "ffprobe"} {
		if _, err := exec.LookPath(cmd); err != nil {
			t.Skipf("%s not on PATH", cmd)
		}
	}
	_, thisFile, _, _ := runtime.Caller(0)
	script := filepath.Join(filepath.Dir(thisFile), captureScript)
	dir := t.TempDir()
	video := filepath.Join(dir, "blank.webm")

	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	//nolint:gosec // fixed output path in a test temp dir, constant argv
	if out, err := exec.CommandContext(ctx, "ffmpeg", "-y", "-loglevel", "error",
		"-f", "lavfi", "-i", "color=white:size=320x200:rate=5:duration=3",
		"-c:v", "libvpx", video).CombinedOutput(); err != nil {
		t.Fatalf("fixture: %v: %s", err, out)
	}

	//nolint:gosec // fixed script path beside this test, constant argv
	cmd := exec.CommandContext(ctx, "bash", script)
	cmd.Env = append(os.Environ(),
		"VIDEO_IN="+video, "ASSETS_DIR="+dir) // keep the repo's docs/assets untouched
	out, err := cmd.CombinedOutput()
	require.Error(t, err, "an all-blank recording must fail the script (got output: %s)", out)
	assert.Contains(t, string(out), "no content frames",
		"the failure must be the all-blank die, not a downstream budget gate")
	assert.Contains(t, string(out), "never painted", "the die must say what went wrong")
	// The die must fire BEFORE the conversion: no GIF may exist.
	assert.NoFileExists(t, filepath.Join(dir, "demo.gif"),
		"the all-blank die must precede the GIF conversion — a blank GIF must never be written")
}

// TestCaptureDemoAssetsScript_LongBlankLeadTrims is the behavioral
// pin of the min-content guard (review round 1, finding 2): the
// documented worst case is a ~61s cold-compile lead over ~22s of
// content — 2/3 of the recording. A half-of-video guard rejects
// exactly that shape; the trim must fire on the trailing CONTENT run
// instead. The fixture (20s uniform + 16s of test pattern) reproduces
// the shape; the trimmed GIF then fails the 18s duration floor, which
// is the loud Phase-4 verdict for a short-content recording.
func TestCaptureDemoAssetsScript_LongBlankLeadTrims(t *testing.T) {
	for _, cmd := range []string{"bash", "ffmpeg", "ffprobe"} {
		if _, err := exec.LookPath(cmd); err != nil {
			t.Skipf("%s not on PATH", cmd)
		}
	}
	_, thisFile, _, _ := runtime.Caller(0)
	script := filepath.Join(filepath.Dir(thisFile), captureScript)
	dir := t.TempDir()
	video := filepath.Join(dir, "longlead.webm")

	ctx, cancel := context.WithTimeout(t.Context(), 120*time.Second)
	defer cancel()
	// smptebars (flat, stationary bars): content that is NOT uniform
	// per-frame (blackframe will not flag it) yet cheap for the GIF
	// palette — testsrc2's noise would blow the 8MB gate before the
	// duration floor this test pins. GIF_FPS/GIF_WIDTH are narrowed the
	// same way (the knobs exist for exactly this).
	//nolint:gosec // fixed output path in a test temp dir, constant argv
	if out, err := exec.CommandContext(ctx, "ffmpeg", "-y", "-loglevel", "error",
		"-f", "lavfi", "-i", "color=white:size=320x200:rate=5:duration=20",
		"-f", "lavfi", "-i", "smptebars=size=320x200:rate=5:duration=16",
		"-filter_complex", "[0:v][1:v]concat=n=2:v=1",
		"-c:v", "libvpx", video).CombinedOutput(); err != nil {
		t.Fatalf("fixture: %v: %s", err, out)
	}

	//nolint:gosec // fixed script path beside this test, constant argv
	cmd := exec.CommandContext(ctx, "bash", script)
	cmd.Env = append(os.Environ(),
		"VIDEO_IN="+video, "ASSETS_DIR="+dir, // keep the repo's docs/assets untouched
		"GIF_FPS=6", "GIF_WIDTH=640")
	out, err := cmd.CombinedOutput()
	require.Error(t, err, "the 16s-content recording must fail the duration floor (got output: %s)", out)
	combined := string(out)
	assert.Regexp(t, `trimming the blank cold-start lead: starting at (19|20)\.`,
		combined, "the trim MUST fire on the long-lead shape (the trailing-content guard, not half-of-video)")
	assert.Contains(t, combined, "under the 18s floor",
		"the short-content recording gets the loud Phase-4 duration verdict")
}

// TestCaptureDemoAssetsScript_NoAmbientTokenUse pins the script against
// the one credential footgun its class has: a capture script never
// needs GitHub credentials, so it must not reference any token env.
func TestCaptureDemoAssetsScript_NoAmbientTokenUse(t *testing.T) {
	s := captureScriptBody(t)
	if regexp.MustCompile(`(?i)\b(GH_TOKEN|GITHUB_TOKEN|GH_ENTERPRISE_TOKEN)\b`).MatchString(s) {
		t.Error("the capture script must never reference GitHub token envs (README-LLM.md Rule 0b)")
	}
}
