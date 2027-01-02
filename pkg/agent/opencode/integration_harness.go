// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build integration

// Package-shared integration boot harness: the REAL pinned opencode
// binary behind the seam, booted the one proven way (env discipline,
// detach, log-to-file, readiness wait). Lives in a tagged non-test
// file so OUT-OF-PACKAGE integration tests (the cmd/workspace-agentd
// origin e2e, #1469) can boot the identical harness via
// StartIntegrationServer — a bespoke boot there drifted once and
// wedged; drift is now structurally impossible.
package opencode

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/lenaxia/llmsafespaces/pkg/agentd"
	"github.com/stretchr/testify/require"
)

const opencodeVersion = "1.18.10"

func findOrDownloadBinary(t *testing.T) string {
	t.Helper()

	envBinary := os.Getenv("OPENCODE_BINARY")
	if envBinary != "" {
		if _, err := os.Stat(envBinary); err == nil { //nolint:gosec // G703 operator-supplied path, tag-gated harness
			return envBinary
		}
	}

	cacheDir := filepath.Join(os.TempDir(), "opencode-test-binaries")
	binPath := filepath.Join(cacheDir, fmt.Sprintf("opencode-%s", opencodeVersion))

	if _, err := os.Stat(binPath); err == nil {
		return binPath
	}

	t.Logf("Downloading opencode v%s ...", opencodeVersion)
	require.NoError(t, os.MkdirAll(cacheDir, 0o755)) //nolint:gosec // G301 test-harness pattern (tag-gated)

	arch := "x64"
	url := fmt.Sprintf(
		"https://github.com/anomalyco/opencode/releases/download/v%s/opencode-linux-%s.tar.gz",
		opencodeVersion, arch,
	)

	tmp := filepath.Join(cacheDir, "opencode.tar.gz")
	out, err := os.Create(tmp)
	require.NoError(t, err)

	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, url, nil) //nolint:gosec // G107 pinned release URL, tag-gated test download
	require.NoError(t, err)
	resp, err := http.DefaultClient.Do(req) //nolint:gosec // G107 pinned release URL, tag-gated test download
	if err != nil {
		_ = out.Close()
		require.NoError(t, err)
	}
	defer func() { _ = resp.Body.Close() }()
	require.Equal(t, http.StatusOK, resp.StatusCode, "download failed: %s", url)

	_, err = io.Copy(out, resp.Body)
	_ = out.Close()
	require.NoError(t, err)

	require.NoError(t, exec.CommandContext(context.Background(), "tar", "-xzf", tmp, "-C", cacheDir, "opencode").Run()) //nolint:gosec // G204 fixed argv, tag-gated test extraction

	extracted := filepath.Join(cacheDir, "opencode")
	require.NoError(t, os.Rename(extracted, binPath)) //nolint:gosec // G703 trusted cache path, tag-gated
	require.NoError(t, os.Chmod(binPath, 0o755))      //nolint:gosec // G302 binary must be executable
	require.NoError(t, os.Remove(tmp))

	return binPath
}

type opencodeServer struct {
	baseURL string
	// dataDir is the synthetic XDG_DATA_HOME the child was booted with —
	// carried so the env-strip pin can prove the child honored OUR value
	// over any inherited one.
	dataDir string
	ctx     context.Context
	cancel  context.CancelFunc
	t       *testing.T
	// stop terminates the child (idempotent; also registered as the
	// boot's cleanup) — Stop's backing, so a leg can restart the binary
	// onto the same data dir mid-test (a pod restart onto the same PVC).
	stop func()
}

// waitForPortFree blocks until 127.0.0.1:port binds cleanly (nothing
// listening) or fails the test — the wedge-retry's inter-boot guard
// (the killed child releases the port on death; this closes the
// microseconds-to-seconds window before the reboot's bind).
func waitForPortFree(t *testing.T, port int) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	addr := fmt.Sprintf("127.0.0.1:%d", port)
	var lc net.ListenConfig // noctx: the config form, the port-claim precedent above
	for time.Now().Before(deadline) {
		l, err := lc.Listen(context.Background(), "tcp", addr)
		if err == nil {
			_ = l.Close()
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("port %d never freed after the wedged child was killed", port)
}

// wedgeRetryCreate is the third live-debugged hang class's harness
// guard (2026-12-08, after setsid 2026-09-13 and stderr-to-file
// #1469 r2): the pinned binary sometimes boots, serves /global/health
// green, then wedges POST /session — the create never completes and
// the server logs NOTHING past the config-load phase (run 48029396227
// et al; ~half of CI runs on the 1.18.35 pin; never reproduced
// locally). The wedge is inside the third-party binary, not the
// platform surface under test, so the harness retries: reboot() once,
// re-attempt. This is flake hardening, NEVER error masking — only the
// BOOT is retried, the caller's attempt closure runs in full against
// the fresh server, and a second failure is fatal with the
// deterministic-breakage message (a real API error fails identically
// on both boots and the retry surfaces it verbatim).
func wedgeRetryCreate(t *testing.T, attempt func() (string, error), reboot func()) (string, error) {
	t.Helper()
	sessionID, err := attempt()
	if err == nil {
		return sessionID, nil
	}
	t.Logf("[wedge-retry] session create failed against a healthy boot (%v) — killing the child and rebooting once: the pinned binary's third hang class (POST /session wedges, no server log activity past config load)", err)
	reboot()
	sessionID, err = attempt()
	if err != nil {
		return "", fmt.Errorf("session create failed on the fresh boot too — deterministic breakage (the ORIGINAL failure is logged above; this is the retry's). Not the boot-wedge flake this retry exists for: %w", err)
	}
	return sessionID, nil
}

func startOpencodeServer(t *testing.T, port int) *opencodeServer {
	t.Helper()
	return startOpencodeServerWithConfig(t, port, legacyIntegrationConfig)
}

// legacyIntegrationConfig is the historical integration-provider config
// (opencode.ai zen) the provider/config endpoint tests run against.
const legacyIntegrationConfig = `{
	"$schema": "https://opencode.ai/config.json",
	"provider": {
		"opencode": {
			"options": {
				"apiKey": "public",
				"baseURL": "https://opencode.ai/zen/v1"
			}
		}
	}
}`

// startOpencodeServerWithConfig boots the real opencode binary with an
// arbitrary agent config (the loopback L2 tests point it at a local mock
// provider so sends complete offline).
func startOpencodeServerWithConfig(t *testing.T, port int, configJSON string) *opencodeServer {
	t.Helper()
	return startOpencodeServerBoot(t, IntegrationBoot{Port: port, Config: configJSON})
}

// IntegrationBoot is the option form of StartIntegrationServer.
type IntegrationBoot struct {
	// Port: 0 claims a free port (see startOpencodeServerBoot).
	Port int
	// Config is the agent config JSON.
	Config string
	// DataDir, when set, is the child's XDG_DATA_HOME (created if
	// absent) instead of a fresh per-boot tempdir. Two uses: a restart
	// onto the SAME data dir (opencode 2.x keeps its credential table in
	// <data>/opencode/opencode.db — the pod's PVC), and a leg that must
	// know the data dir before boot (rules rendered against it).
	DataDir string
	// WorkDir, when set, is the child's working directory — the
	// directory its sessions resolve as the project — instead of the
	// boot's config tempdir. A leg that mirrors the pod layout (the data
	// dir INSIDE the project, /workspace + /workspace/.local) sets both.
	WorkDir string
}

// StartIntegrationServerWith boots the real binary per b (the
// tag-gated export of the option form).
func StartIntegrationServerWith(t *testing.T, b IntegrationBoot) *opencodeServer {
	t.Helper()
	return startOpencodeServerBoot(t, b)
}

// IntegrationDataDir is the child's XDG_DATA_HOME (opencode's own data
// dir is IntegrationDataDir()/opencode).
func (s *opencodeServer) IntegrationDataDir() string { return s.dataDir }

// Stop terminates the child now (idempotent with the boot's cleanup).
func (s *opencodeServer) Stop() { s.stop() }

func startOpencodeServerBoot(t *testing.T, b IntegrationBoot) *opencodeServer {
	t.Helper()
	port, configJSON := b.Port, b.Config

	// Port ownership (r5): port 0 = claim a FREE port (bind :0, read
	// it, close, immediately launch the child). A FIXED port can be
	// held by a foreign or stale server from an earlier leg — the
	// health probe would then validate THE FOREIGN SERVER and hand the
	// test a false pass. The claim narrows the window to the
	// microseconds between close and the child's bind; any taker in
	// that window makes the child's bind fail loudly (unhealthy →
	// timeout), never a silent substitution.
	if port == 0 {
		var lc net.ListenConfig
		l, err := lc.Listen(context.Background(), "tcp", "127.0.0.1:0")
		require.NoError(t, err)
		port = l.Addr().(*net.TCPAddr).Port
		_ = l.Close()
	}

	binary := findOrDownloadBinary(t)

	configDir := t.TempDir()
	dataDir := filepath.Join(configDir, "data")
	if b.DataDir != "" {
		dataDir = b.DataDir
	}
	require.NoError(t, os.MkdirAll(dataDir, 0o755)) //nolint:gosec // G301 tempdir, tag-gated //nolint:gosec // G301 test-harness pattern (tag-gated)

	agentConfigPath := filepath.Join(configDir, "agent-config.json")
	require.NoError(t, os.WriteFile(agentConfigPath, []byte(configJSON), 0o644)) //nolint:gosec // G302 test-harness pattern (tag-gated)
	xdgConfigDir := filepath.Join(configDir, "opencode")
	require.NoError(t, os.MkdirAll(xdgConfigDir, 0o755))                                                       //nolint:gosec // G301 tempdir, tag-gated
	require.NoError(t, os.WriteFile(filepath.Join(xdgConfigDir, "opencode.jsonc"), []byte(configJSON), 0o644)) //nolint:gosec // G302 test-harness pattern (tag-gated)

	ctx, cancel := context.WithCancel(context.Background()) //nolint:gosec // G118 test-harness pattern (tag-gated)

	cmd := exec.CommandContext(ctx, binary, "serve", //nolint:gosec // G204 test-harness pattern (tag-gated)
		"--hostname", "127.0.0.1",
		"--port", fmt.Sprintf("%d", port),
	)
	// EXPLICIT, DEDUPLICATED child env — deterministic under either
	// duplicate-resolution semantics. The original 2026-09-13 comment
	// here claimed duplicated env vars resolve first-match in the
	// child's libc, so an inherited HOME/XDG_* from the runner would
	// silently override the test's configDirs (live-debugged then:
	// send hangs, "ServeError"). #1759's salvage re-probed that premise
	// on the pinned 1.18.15 (a Bun-built binary): with overrides
	// appended AFTER os.Environ(), the child still honors the appended
	// values — this build resolves duplicates LAST-match (process.env
	// overwrite semantics), contradicting the first-match narrative for
	// this binary. The strip below is therefore hygiene, not a fix for
	// an observed leak: with it, the child env is correct by
	// construction whichever way any future binary resolves duplicates.
	// Path/TMPDIR are the only pass-throughs the binary needs. ONE map
	// drives both the strip and the append — a future override added
	// here cannot re-introduce the coupling.
	childOverrides := map[string]string{
		"OPENCODE_CONFIG":          agentConfigPath,
		"XDG_DATA_HOME":            dataDir,
		"XDG_CONFIG_HOME":          configDir,
		"HOME":                     configDir,
		"OPENCODE_SERVER_PASSWORD": "test-password",
	}
	env := make([]string, 0, len(os.Environ())+len(childOverrides))
	for _, kv := range os.Environ() {
		if _, overridden := childOverrides[strings.SplitN(kv, "=", 2)[0]]; overridden {
			continue
		}
		env = append(env, kv)
	}
	for k, v := range childOverrides {
		env = append(env, k+"="+v)
	}
	cmd.Env = env
	cmd.Dir = configDir
	if b.WorkDir != "" {
		cmd.Dir = b.WorkDir
	}
	// Session-detached, mirroring how agentd's supervisor actually
	// spawns opencode and how every live-validated manual boot ran: the
	// pinned binary's outbound fetches misbehave when it remains in the
	// test runner's process group (live-debugged 2026-09-13 — same
	// binary/config/mock answers perfectly when detached, "Cannot
	// connect to API" for every provider call when not).
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}

	// stderr/stdout to a FILE, not a pipe: a pipe consumer that stalls
	// or dies can block the child's stderr writer, and opencode places
	// writes on the request path under load (live-debugged 2026-09-13:
	// harness boots served health but hung every message send; the
	// shell-booted identical binary+config served the same sends in
	// ~1s). The file also survives for post-mortem; the tail is dumped
	// into the test log at cleanup.
	logPath := filepath.Join(configDir, "oc.stderr.log")
	logFile, err := os.Create(logPath)
	require.NoError(t, err)
	cmd.Stderr = logFile
	cmd.Stdout = logFile

	require.NoError(t, cmd.Start())

	t.Cleanup(func() {
		_ = logFile.Close()
		if data, rerr := os.ReadFile(logPath); rerr == nil {
			lines := strings.Split(string(data), "\n")
			if len(lines) > 40 {
				lines = lines[len(lines)-40:]
			}
			for _, l := range lines {
				t.Logf("[opencode] %s", l)
			}
		}
		// The structured file log carries the boot stages stderr never
		// shows (config/MCP/plugin subsystems) — the difference between
		// a wedged boot and a working one (live-debugged #1469 r2).
		if data, rerr := os.ReadFile(filepath.Join(dataDir, "opencode", "log", "opencode.log")); rerr == nil {
			lines := strings.Split(string(data), "\n")
			if len(lines) > 40 {
				lines = lines[len(lines)-40:]
			}
			for _, l := range lines {
				if strings.TrimSpace(l) != "" {
					t.Logf("[opencode-file] %s", l)
				}
			}
		}
	})

	var stopOnce sync.Once
	stop := func() {
		stopOnce.Do(func() {
			if cmd.Process == nil {
				return
			}
			_ = cmd.Process.Signal(os.Interrupt)
			done := make(chan error, 1)
			go func() { done <- cmd.Wait() }()
			select {
			case err := <-done:
				if err != nil && !errors.Is(err, os.ErrProcessDone) {
					t.Logf("opencode harness: process exited with error during stop: %v", err)
				}
			case <-time.After(5 * time.Second):
				_ = cmd.Process.Kill()
				<-done
			}
		})
	}
	t.Cleanup(stop)

	srv := &opencodeServer{
		baseURL: fmt.Sprintf("http://127.0.0.1:%d", port),
		dataDir: dataDir,
		ctx:     ctx,
		cancel:  cancel,
		t:       t,
		stop:    stop,
	}

	srv.waitForHealthy(30 * time.Second)
	return srv
}

func (s *opencodeServer) waitForHealthy(timeout time.Duration) {
	deadline := time.Now().Add(timeout)
	// Bounded probe client: an unbounded Do() hangs forever when the
	// child boots into a stalled state (its catalog fetch can blackhole
	// on egress-filtered runners — the kernel accepts the SYN, the app
	// never answers). Bounded probes turn that into a retry, then a
	// loud timeout, instead of an infinite hang (live-debugged
	// 2026-09-13).
	probeClient := &http.Client{Timeout: 2 * time.Second}
	for time.Now().Before(deadline) {
		req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, s.baseURL+"/global/health", nil) //nolint:gosec // G107 harness baseURL //nolint:gosec // G107 test-harness pattern (tag-gated)
		if err != nil {
			time.Sleep(200 * time.Millisecond)
			continue
		}
		req.SetBasicAuth("opencode", "test-password")
		resp, err := probeClient.Do(req)
		if err == nil {
			var body map[string]interface{}
			_ = json.NewDecoder(resp.Body).Decode(&body)
			_ = resp.Body.Close()
			if healthy, _ := body["healthy"].(bool); healthy {
				return
			}
		}
		// 2.x generation: /global/health is the web-app HTML catch-all
		// (200, non-JSON — the silent-200 trap), so the V1 probe above
		// never turns healthy. The 2.x readiness route is /api/info
		// (JSON with a version string). Probing it makes the shared
		// harness boot BOTH generations (the 2.4.5 port, #2234). Only a
		// 2xx counts: during the schema bootstrap 2.x answers 503 with
		// the version record already in the body, and returning then
		// hands the caller a server whose first status-checked probe
		// misreads the generation.
		req2, err2 := http.NewRequestWithContext(context.Background(), http.MethodGet, s.baseURL+"/api/info", nil) //nolint:gosec // G107 harness baseURL //nolint:gosec // G107 test-harness pattern (tag-gated)
		if err2 == nil {
			req2.SetBasicAuth("opencode", "test-password")
			if resp2, err2 := probeClient.Do(req2); err2 == nil {
				var info struct {
					Version string `json:"version"`
				}
				_ = json.NewDecoder(resp2.Body).Decode(&info)
				_ = resp2.Body.Close()
				if resp2.StatusCode/100 == 2 && info.Version != "" {
					return
				}
			}
		}
		time.Sleep(200 * time.Millisecond)
	}
	s.t.Fatal("opencode did not become healthy within " + timeout.String())
}

// StartIntegrationServer is the tag-gated export for out-of-package
// integration tests needing the real binary booted the proven way.
func StartIntegrationServer(t *testing.T, port int, configJSON string) *opencodeServer {
	t.Helper()
	return startOpencodeServerWithConfig(t, port, configJSON)
}

// WaitMCPConnected blocks, bounded, until every MCP server the booted
// child has configured reports "connected" on its generation's status
// route (GET /mcp on 1.x, GET /api/mcp on 2.x), and fails the test
// loudly when the bound runs out (#2621).
//
// Why legs need it: opencode connects its MCP servers asynchronously
// AFTER the health/info route turns ready. A turn that starts before
// the connect lands finds no llmsafespaces tool ("No tool named
// \"llmsafespaces_…\" is currently available"), the model's call
// resolves to a tool error, and the turn completes WITHOUT ever
// reaching the MCP server. Under 100ms loopback lag the connect
// handshake (several round trips, plus the 2.x older-protocol pool
// fallback) outlives the session create, so every leg that prompted
// right after boot saw an empty tool-call record. Production closes
// the same race at the session-create boundary (the Adapter's #1312
// waitForMCPServers); the loopback seam client these legs drive has
// no such wait, so the harness supplies it with the SAME poll and
// predicates (pollMCPReady → mcpReadyV1/mcpReadyV2) — but strict: a
// leg that asserts on a tool call cannot proceed degraded, and a
// missing status route on the pinned binary is a harness failure.
func (s *opencodeServer) WaitMCPConnected(timeout time.Duration) {
	s.t.Helper()
	if err := waitMCPConnectedStrict(s.ResolvedLoopbackClient(), timeout, harnessMCPPollSpacing); err != nil {
		s.t.Fatalf("%v — a turn started now would find no MCP tools", err)
	}
}

// harnessMCPPollSpacing is the strict harness wait's poll spacing.
const harnessMCPPollSpacing = 200 * time.Millisecond

// waitMCPConnectedStrict is WaitMCPConnected's verdict, split out so
// its unhappy shapes are pinned without a real binary
// (integration_harness_mcpwait_test.go). It returns nil only once one
// poll of the generation-correct status route reports every server
// connected (pollMCPReady → mcpReadyV1/V2, the production predicates).
// Every other shape keeps polling until the bound and then returns an
// error carrying the last poll's verdict — INCLUDING a 404: unlike the
// production wait (waitForMCPServers proceeds on a 404, best-effort),
// a leg that asserts on a tool call cannot proceed when the pinned
// binary has no status route, so the strict wait never treats an
// absent route as ready.
func waitMCPConnectedStrict(c *Client, timeout, spacing time.Duration) error {
	v2 := c.isV2Server(context.Background())
	probe := &Adapter{}
	deadline := time.Now().Add(timeout)
	for {
		ctx, cancel := context.WithTimeout(context.Background(), mcpPollTimeout)
		ready, err := probe.pollMCPReady(ctx, c, v2)
		cancel()
		if err == nil && ready {
			return nil
		}
		if time.Now().After(deadline) {
			last := "servers not yet connected"
			if err != nil {
				last = err.Error()
			}
			return fmt.Errorf("opencode MCP servers not connected within %s (last poll: %s)", timeout, last)
		}
		time.Sleep(spacing)
	}
}

// IntegrationBaseURL returns the booted server's loopback base URL.
func (s *opencodeServer) IntegrationBaseURL() string { return s.baseURL }

// ResolvedGeneration probes the booted server's generation ONCE — the
// /api/info body-read verdict (probeWorkspaceGeneration: 200-JSON
// carrying a version string ⇒ 2.x; the 1.18.x HTML catch-all ⇒ 1.x).
// This is the test twin of the pod wiring's boot latch
// (cmd/workspace-agentd/server_generation.go, #2238): the harness has
// ALREADY waited for health (waitForHealthy answers both
// generations), so the probe is definitive — an unreadable answer
// here fails the boot loudly, never a guessed dialect. Callers that
// mirror the agentd process wiring store the verdict on the process
// latch (agentdServerGeneration); callers that just need a seam
// client use ResolvedLoopbackClient below.
func (s *opencodeServer) ResolvedGeneration() bool {
	s.t.Helper()
	probe := NewLoopbackClient(s.baseURL, "test-password")
	// Bounded retry across the 2.x boot window (the same verdict rule
	// as probeWorkspaceGeneration, split by status): waitForHealthy can
	// pass on a 503 /api/info whose body already carries the version
	// record (it decodes the body, never the status), so a non-2xx
	// answer here is the boot WINDOW, not a verdict — retry until the
	// route answers definitively. A 2xx answer is definitive both ways:
	// JSON with a version string ⇒ 2.x; the 1.x HTML catch-all ⇒ 1.x.
	deadline := time.Now().Add(15 * time.Second)
	for {
		req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, probe.baseURL+"/api/info", nil) //nolint:gosec // G107 harness baseURL //nolint:gosec // G107 test-harness pattern (tag-gated)
		require.NoError(s.t, err)
		req.SetBasicAuth(agentd.AuthUsername, probe.password)
		resp, err := probe.httpClient.Do(req)
		if err == nil {
			body, rerr := io.ReadAll(io.LimitReader(resp.Body, generationInfoReadLimit))
			_ = resp.Body.Close()
			if rerr == nil && resp.StatusCode/100 == 2 {
				var info struct {
					Version string `json:"version"`
				}
				if json.Unmarshal(body, &info) == nil && info.Version != "" {
					return true
				}
				return false
			}
		}
		if time.Now().After(deadline) {
			s.t.Fatal("the generation probe never answered definitively — /api/info stayed non-2xx past the health wait; an unreadable boot is a harness bug, not a mixed-fleet verdict")
		}
		time.Sleep(200 * time.Millisecond)
	}
}

// ResolvedLoopbackClient constructs the loopback seam client for THIS
// booted server with the server generation RESOLVED from the boot —
// the freeze-pin legs' construction since the 2.4.5 re-advance
// (#2255): a bare NewLoopbackClient is zero-value V1 (the mixed-fleet
// rollback posture), which 405s every stateful verb against a 2.x
// binary — the exact 0.44.34 wire shape, reproduced in a test. The
// probe is ONE bounded read per boot (never per call — construction-
// time truth, the seam's own discipline). Tag-gated export: the
// out-of-package agentd e2e legs use the same construction.
func (s *opencodeServer) ResolvedLoopbackClient() *Client {
	s.t.Helper()
	return NewLoopbackClient(s.baseURL, "test-password", WithServerGeneration(s.ResolvedGeneration()))
}
