// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

// Package localspawn — the harness-behavior suites' LOCAL-SPAWN mode
// (the tier-2 real-LLM lanes without a workspace pod): the real opencode
// binary spawned as a child process, the relay provider config written
// from the local/test.sh credential pattern, the pod-mode endpoints
// pointed at the spawned process instead of a forwarded pod.
//
// The mode contract (per suite, <PREFIX>_HARNESS_SPAWN ∈ {local, pod}):
//
//   - an explicit value wins (a mis-set value fails LOUD — a silently
//     defaulted mode would run the wrong lane's legs);
//   - unset resolves the nightly default: LOCAL when the suite's
//     pod-endpoint env is absent, POD when it is set (the pod URL is
//     the explicit production-topology lane);
//
// the pod mode is byte-identical to the pre-local-spawn behavior —
// the local mode only supplies DIFFERENT endpoint values to the SAME
// drivers (the one-implementation rule: no per-mode legs, no per-mode
// assertions). What still requires a pod is skipped LOUDLY naming the
// mode and the platform piece (the agentd ABI plane, the supervise-pi
// bridge, the L3 cluster arms, PVC restore, upgrade-mid-session —
// pod-e2e by design).
//
// The spawn discipline mirrors pkg/agent/opencode's integration
// harness (the ONE proven boot: env strip + append, Setsid detach,
// stderr→file, bounded health probes) — a bespoke boot drifted once
// and wedged; the shape is copied, not re-invented.
package localspawn

import (
	"context"
	crand "crypto/rand"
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
	"syscall"
	"testing"
	"time"

	"github.com/lenaxia/llmsafespaces/pkg/session"
)

// Mode is the resolved lane topology.
type Mode string

const (
	// ModeLocal spawns the harness binary on the runner.
	ModeLocal Mode = "local"
	// ModePod targets the forwarded workspace pod (the explicit
	// production-topology lane).
	ModePod Mode = "pod"
)

// SpawnEnv is the per-suite mode knob (the suite's prefix + "_HARNESS_SPAWN";
// compaction's knob family is HARNESS_COMPACTION_*).
func SpawnEnv(prefix string) string {
	if prefix == "HARNESS_COMPACTION" {
		return "HARNESS_COMPACTION_SPAWN"
	}
	return prefix + "_HARNESS_SPAWN"
}

// ResolveMode reads the suite's mode knob; unset resolves the nightly
// default — LOCAL when none of the suite's pod-endpoint envs is set,
// POD when one is (the pod URL is the explicit pod lane). A knob value
// that is neither local nor pod fails LOUD (a mis-set lane selector
// must never silently pick a lane).
func ResolveMode(prefix string, podEndpointEnvs ...string) (Mode, error) {
	raw := strings.TrimSpace(os.Getenv(SpawnEnv(prefix)))
	switch raw {
	case string(ModeLocal):
		return ModeLocal, nil
	case string(ModePod):
		return ModePod, nil
	case "":
		for _, env := range podEndpointEnvs {
			if strings.TrimSpace(os.Getenv(env)) != "" {
				return ModePod, nil
			}
		}
		return ModeLocal, nil
	default:
		return "", fmt.Errorf("%s=%q is not a lane mode (known: local, pod) — a mis-set mode selector never defaults", SpawnEnv(prefix), raw)
	}
}

// opencodeVersionPin is the Dockerfile's ONE version pin
// (runtimes/opencode/Dockerfile ARG OPENCODE_VERSION — the #2255 2.4.5
// pin): the local spawn downloads THE pinned release so the runner's
// binary is the fleet's binary, not the runner's whatever-is-installed.
const opencodeVersionPin = "2.4.5"

// Credentials is the local/test.sh credential pattern the spawned
// harness's provider config is written from.
type Credentials struct {
	BaseURL string
	APIKey  string
	Model   string
}

// CredentialsFromEnv resolves the LLM_* pattern (the OPENAI_* fallbacks
// local/test.sh honors).
func CredentialsFromEnv() Credentials {
	return Credentials{
		BaseURL: firstNonEmpty(os.Getenv("LLM_BASE_URL"), os.Getenv("OPENAI_API_BASE")),
		APIKey:  firstNonEmpty(os.Getenv("LLM_API_KEY"), os.Getenv("OPENAI_API_KEY")),
		Model:   firstNonEmpty(os.Getenv("LLM_MODEL"), os.Getenv("OPENAI_DEFAULT_MODEL")),
	}
}

// pinnedBinaryCacheDir is the pinned-download lane's cache root (the
// integration harness's cache shape — one download per machine, every
// later resolution reuses it). A var only for the gate pin's
// redirection; production callers see the fixed shape.
var pinnedBinaryCacheDir = func() string {
	return filepath.Join(os.TempDir(), "opencode-localspawn-binaries")
}

// pinnedBinaryPath is the cache lane's binary location: the
// Dockerfile-pinned release (opencodeVersionPin) — the file the
// download lands in and every later resolution reuses.
func pinnedBinaryPath() string {
	return filepath.Join(pinnedBinaryCacheDir(), fmt.Sprintf("opencode-%s", opencodeVersionPin))
}

// BinaryAvailable reports whether a real harness binary is resolvable
// WITHOUT a fresh download — resolveBinary's exists-NOW lanes: the
// OPENCODE_BINARY switch, a PATH binary, or the pinned-cache binary a
// prior resolveBinary download left behind. It is the stub-relay arms'
// availability gate: those arms' provider IS the stub relay (LLM_*
// credentials are minted from the stub, never consulted), so the ONLY
// environmental prerequisite is the real harness binary itself — an
// absent binary skips the arm LOUDLY naming the gate, never blocks it
// on credentials the arm does not need.
//
// The gate deliberately does NOT pre-approve the download lane itself:
// whether the pinned release can be fetched is a network question the
// gate answers by fetching nothing (the spawn's own provisioning does
// the fetch, loudly, on t.Fatalf). The tier lanes that mean to run the
// arms export OPENCODE_BINARY (the ci.yml origin-plugin-pin job's
// precedent) — a cold cache with no switch is the loud skip.
func BinaryAvailable() bool {
	if p := strings.TrimSpace(os.Getenv("OPENCODE_BINARY")); p != "" {
		_, err := os.Stat(p) //nolint:gosec // G703: the operator-documented OPENCODE_BINARY switch, not untrusted input
		return err == nil
	}
	if _, err := exec.LookPath("opencode"); err == nil {
		return true
	}
	_, err := os.Stat(pinnedBinaryPath()) //nolint:gosec // G703: the pinned-cache path is constructed from constants, not untrusted input
	return err == nil
}

// MissingCredentials names the absent credential vars (the loud skip's
// payload — governance rule 5: a SKIP is never a pass).
func MissingCredentials() []string {
	c := CredentialsFromEnv()
	var missing []string
	if c.BaseURL == "" {
		missing = append(missing, "LLM_BASE_URL")
	}
	if c.APIKey == "" {
		missing = append(missing, "LLM_API_KEY")
	}
	if c.Model == "" {
		missing = append(missing, "LLM_MODEL")
	}
	return missing
}

// --- the pi spawn mode (#2480 AUDITOR-B F2) --------------------------------
//
// piVersionPin is the pi overlay's ONE version pin (runtimes/pi/Dockerfile
// ARG PI_VERSION — the 1.10.0 pin, the REFRESH.md S6 drift-gate regime):
// the local pi resolution resolves THE pinned release so the runner's
// binary is the fleet's binary, exactly as opencodeVersionPin does for
// the opencode spawn.
const piVersionPin = "1.10.0"

// PiVersionPin names the pi overlay's pinned version (the pin strings
// in the arms' skip/log lines carry it — the fleet's binary provenance).
func PiVersionPin() string { return piVersionPin }

// pinnedPiBinaryPath is the pi cache lane's binary location (the cache
// shape shared with the opencode lane — one resolved tree per machine,
// every later resolution reuses it).
func pinnedPiBinaryPath() string {
	return filepath.Join(pinnedBinaryCacheDir(), fmt.Sprintf("pi-%s", piVersionPin))
}

// PiBinaryAvailable reports whether a real pi binary is resolvable
// WITHOUT provisioning — the resolve lanes of PiBinary that answer by
// fetching nothing: the PI_BINARY switch, a PATH binary, or the
// pinned-cache tree a prior resolution left behind. It is the pi
// real-binary arms' availability gate: those arms' provider IS the stub
// relay (LLM_* credentials are never consulted), so the ONLY
// environmental prerequisite is the real pi binary itself — an absent
// binary skips the arm LOUDLY naming the gate, never fakes the wire
// (governance rule 5).
//
// There is deliberately NO download lane for pi: pi's release artifact
// is a DIRECTORY TREE (the bun-compiled executable plus the runtime
// assets it resolves relative to itself — runtimes/pi/Dockerfile's
// tree-layout ruling), so a one-file fetch cannot reproduce the
// artifact the fleet runs. The tree comes from the operator's PI_BINARY
// (the CI pi lanes export it), a PATH binary, or the pinned-cache tree
// the capture harness left behind. Whether a tree can be provisioned is
// a network question the gate answers by fetching nothing.
func PiBinaryAvailable() bool {
	if p := strings.TrimSpace(os.Getenv("PI_BINARY")); p != "" {
		_, err := os.Stat(p) //nolint:gosec // G703: the operator-documented PI_BINARY switch, not untrusted input
		return err == nil
	}
	if _, err := exec.LookPath("pi"); err == nil {
		return true
	}
	_, err := os.Stat(pinnedPiBinaryPath()) //nolint:gosec // G703: the pinned-cache path is constructed from constants, not untrusted input
	return err == nil
}

// PiBinary resolves the real pi binary for the local arms: PI_BINARY env
// → PATH → the pinned-cache tree (piVersionPin). The RPC-mode SPAWN
// itself stays the production machinery's — the supervisor's child
// contract (piChildCmd's fixed argv: pi --mode rpc --session-dir …) is
// what the fleet runs, and a bespoke local spawn would fork that
// contract; the arms point the supervisor's spawn config at THIS binary.
// The tree-layout caveat rides the resolution: the binary is only
// runnable inside its release tree (the adjacent package.json + assets
// it resolves), so the PINNED-CACHE and PI_BINARY lanes store/point at
// the tree the Dockerfile layout preserves.
func PiBinary(t *testing.T) string {
	t.Helper()

	if p := strings.TrimSpace(os.Getenv("PI_BINARY")); p != "" {
		if _, err := os.Stat(p); err == nil { //nolint:gosec // G703: p is the operator-documented PI_BINARY switch (the spawn's own pin), not untrusted input
			return p
		}
		t.Fatalf("localspawn: PI_BINARY=%q does not exist", p)
	}
	if p, err := exec.LookPath("pi"); err == nil {
		return p
	}
	p := pinnedPiBinaryPath()
	if _, err := os.Stat(p); err == nil { //nolint:gosec // G703: constructed path
		return p
	}
	t.Fatalf("localspawn: no real pi binary resolvable (PI_BINARY unset, no pi on PATH, no pinned-cache tree at %s) — the pi real-binary arms need the pinned %s release tree; absent binaries skip LOUD naming this gate, they never fake the wire", p, piVersionPin)
	return ""
}

// Server is one spawned opencode serve process.
type Server struct {
	// BaseURL is the loopback URL the drivers' endpoints point at.
	BaseURL string
	// Port is the claimed free port the child bound.
	Port int
	// Password is the §D1-shaped Basic credential the child was booted
	// requiring (OPENCODE_SERVER_PASSWORD) — the drivers' password
	// resolvers answer this.
	Password string
	// Generation2 is the boot's /api/info verdict (the ONE bounded
	// body-read — the #2238 discriminator: 200 JSON with a version
	// string = 2.x, the HTML shell = 1.x). Boot evidence for the run
	// log — the drivers never pin this field: each driver probes its
	// own generation through the resolved client's dispatch
	// (WithServerGeneration has no current consumer).
	Generation2 bool
	// Version is the boot's self-reported version string (the report's
	// binary provenance).
	Version string

	configDir string
	cmd       *exec.Cmd
	cancel    context.CancelFunc
}

// OpenCode spawns the real opencode binary as a child process on a
// CLAIMED FREE port (the port-ownership r5 discipline: a fixed port
// can be held by a foreign server and the health probe would validate
// THE FOREIGN SERVER — a false pass) and waits for health + the
// generation verdict.
func OpenCode(t *testing.T) *Server {
	t.Helper()
	return openCode(t, 0, "")
}

// OpenCodeWithConfigDir spawns the real opencode binary over a CALLER-
// OWNED config/data dir (the real-failure arms' re-attach shape: the
// IC-3 process-tear arm kills the child mid-stream and boots a SECOND
// child over the SAME dir — the session records are the durable witness
// that must survive the process, the witness.transcript_tail binding's
// SQLite face). The credential pattern, the claimed port, the health
// and generation probes are byte-identical to OpenCode — only the state
// root differs.
func OpenCodeWithConfigDir(t *testing.T, dir string) *Server {
	t.Helper()
	if strings.TrimSpace(dir) == "" {
		t.Fatal("localspawn: OpenCodeWithConfigDir needs a config dir — a silent TempDir would fork the durable witness the re-attach arm asserts against")
	}
	return openCode(t, 0, dir)
}

// OpenCodeOnAgentPort spawns the harness bound to agentd.AgentPort —
// the topology the REGISTRY-built adapters dial (the
// AdapterFactoryDeps carry no port: every registry factory rides the
// agent port). A busy agent port fails LOUD naming the holder class —
// never a steal, never a silent foreign-server substitution.
func OpenCodeOnAgentPort(t *testing.T) *Server {
	t.Helper()
	return openCode(t, agentPortConst, "")
}

// openCode is the spawn body: port 0 claims a free port; a fixed port
// binds the requested one (busy = loud failure). configDirOverride
// empty = a fresh TempDir (the pre-existing behavior, byte-identical);
// non-empty = the caller's dir (MkdirAll'd — the shared witness root).
func openCode(t *testing.T, port int, configDirOverride string) *Server {
	t.Helper()

	creds := CredentialsFromEnv()
	var missing []string
	if creds.BaseURL == "" {
		missing = append(missing, "LLM_BASE_URL")
	}
	if creds.APIKey == "" {
		missing = append(missing, "LLM_API_KEY")
	}
	if creds.Model == "" {
		missing = append(missing, "LLM_MODEL")
	}
	if len(missing) > 0 {
		t.Fatalf("the LOCAL-SPAWN mode's opencode harness needs the local/test.sh credential pattern to write the provider config — missing: %s; absent credentials fail loud, never spawn a model-blind harness (governance rule 5)", strings.Join(missing, ", "))
	}

	if port == 0 {
		port = claimFreePort(t)
	} else {
		assertPortFree(t, port)
	}
	binary := resolveBinary(t)
	password := randomPassword()
	configDir := configDirOverride
	if configDir == "" {
		configDir = t.TempDir()
	} else if err := os.MkdirAll(configDir, 0o750); err != nil {
		t.Fatalf("localspawn: config dir: %v", err)
	}

	configPath := writeRelayConfig(t, configDir, creds)
	t.Logf("localspawn: opencode config written (%s): model=%s provider baseURL=%s", configPath, creds.Model, creds.BaseURL)

	dataDir := filepath.Join(configDir, "data")
	if err := os.MkdirAll(dataDir, 0o750); err != nil {
		t.Fatalf("localspawn: data dir: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	//nolint:gosec // G204: binary is resolveBinary's verdict (OPENCODE_BINARY env → PATH → the Dockerfile-pinned download) — harness-controlled, never untrusted input
	cmd := exec.CommandContext(ctx, binary, "serve",
		"--hostname", "127.0.0.1",
		"--port", fmt.Sprintf("%d", port),
	)
	// The EXPLICIT, DEDUPLICATED child env (the integration harness's
	// strip + append — correct by construction whichever duplicate
	// resolution the binary uses). HOME/XDG point INSIDE the config
	// dir: the child's state is the leg's, never the runner's.
	childOverrides := map[string]string{
		"OPENCODE_CONFIG":          configPath,
		"XDG_DATA_HOME":            dataDir,
		"XDG_CONFIG_HOME":          configDir,
		"HOME":                     configDir,
		"OPENCODE_SERVER_PASSWORD": password,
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
	// Session-detached: the binary's outbound fetches misbehave inside
	// the test runner's process group (live-debugged 2026-09-13 — the
	// integration harness's precedent).
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}

	// stderr/stdout to a FILE, not a pipe: a stalled pipe consumer can
	// block the child's stderr writer on the request path (the
	// live-debugged hang class). The file survives for post-mortem.
	logPath := filepath.Join(configDir, "oc.stderr.log")
	logFile, err := os.Create(logPath)
	if err != nil {
		cancel()
		t.Fatalf("localspawn: log file: %v", err)
	}
	cmd.Stderr = logFile
	cmd.Stdout = logFile

	if err := cmd.Start(); err != nil {
		cancel()
		t.Fatalf("localspawn: opencode serve start: %v", err)
	}
	t.Logf("localspawn: opencode serve pid=%d port=%d binary=%s", cmd.Process.Pid, port, binary)

	s := &Server{
		BaseURL:   fmt.Sprintf("http://127.0.0.1:%d", port),
		Port:      port,
		Password:  password,
		configDir: configDir,
		cmd:       cmd,
		cancel:    cancel,
	}

	// The post-mortem tail rides the cleanup (the boot's structured
	// log carries the stages stderr never shows — #1469 r2).
	t.Cleanup(func() {
		_ = logFile.Close()
		if data, rerr := os.ReadFile(logPath); rerr == nil {
			lines := strings.Split(string(data), "\n")
			if len(lines) > 30 {
				lines = lines[len(lines)-30:]
			}
			for _, l := range lines {
				if strings.TrimSpace(l) != "" {
					t.Logf("[opencode] %s", l)
				}
			}
		}
	})
	t.Cleanup(s.Stop)

	s.waitHealthy(t, 45*time.Second)
	s.resolveGeneration(t)
	t.Logf("localspawn: opencode healthy: generation2=%t version=%s (%s)", s.Generation2, s.Version, s.BaseURL)
	return s
}

// Stop terminates the child (the graceful ladder: interrupt → bounded
// wait → kill — the integration harness's cleanup shape).
func (s *Server) Stop() {
	if s == nil || s.cmd == nil || s.cmd.Process == nil {
		return
	}
	_ = s.cmd.Process.Signal(os.Interrupt)
	done := make(chan error, 1)
	go func() { done <- s.cmd.Wait() }()
	select {
	case err := <-done:
		if err != nil && !errors.Is(err, os.ErrProcessDone) {
			// The child already exited with an error — the leg's own
			// failures name it; the stop is best-effort teardown.
			_ = err
		}
	case <-time.After(5 * time.Second):
		_ = s.cmd.Process.Kill()
	}
}

// Pid is the spawned child's process id (the real-failure arms' process
// access: the IC-3 tear arm SIGKILLs the harness mid-stream — the REAL
// process death, not a simulated one).
func (s *Server) Pid() int {
	if s == nil || s.cmd == nil || s.cmd.Process == nil {
		return 0
	}
	return s.cmd.Process.Pid
}

// Kill SIGKILLs the spawned child — the recorded IC-3-adjacent class's
// REAL process tear (mid-stream, no graceful ladder). The reaping is
// Stop's (the cleanup's Wait — a double Wait on the same cmd is an
// exec error, so the corpse is reaped exactly once).
func (s *Server) Kill() {
	if s == nil || s.cmd == nil || s.cmd.Process == nil {
		return
	}
	_ = s.cmd.Process.Kill() // SIGKILL — the tear is the point
}

// resolveBinary resolves the opencode binary: OPENCODE_BINARY env →
// PATH → the Dockerfile-pinned release download (the freeze-pin fetch
// pattern, the integration harness's cache shape). The runner's
// whatever-is-installed PATH binary is the DEV convenience; CI gets
// the fleet's pinned binary.
func resolveBinary(t *testing.T) string {
	t.Helper()

	if p := strings.TrimSpace(os.Getenv("OPENCODE_BINARY")); p != "" {
		if _, err := os.Stat(p); err == nil { //nolint:gosec // G703: p is the operator-documented OPENCODE_BINARY switch (the spawn's own pin), not untrusted input
			return p
		}
		t.Fatalf("localspawn: OPENCODE_BINARY=%q does not exist", p)
	}
	if p, err := exec.LookPath("opencode"); err == nil {
		return p
	}

	// The pinned download (runtimes/opencode/Dockerfile's ONE pin) —
	// the cache lane BinaryAvailable's third branch reads.
	cacheDir := pinnedBinaryCacheDir()
	binPath := pinnedBinaryPath()
	if _, err := os.Stat(binPath); err == nil {
		return binPath
	}
	arch := "x64"
	url := fmt.Sprintf(
		"https://github.com/anomalyco/opencode/releases/download/v%s/opencode-linux-%s.tar.gz",
		opencodeVersionPin, arch,
	)
	t.Logf("localspawn: downloading the Dockerfile-pinned opencode v%s ...", opencodeVersionPin)
	if err := os.MkdirAll(cacheDir, 0o750); err != nil {
		t.Fatalf("localspawn: cache dir: %v", err)
	}
	tmp := filepath.Join(cacheDir, "opencode.tar.gz")
	dlCtx, dlCancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer dlCancel()
	req, err := http.NewRequestWithContext(dlCtx, http.MethodGet, url, nil)
	if err != nil {
		t.Fatalf("localspawn: download request: %v", err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("localspawn: the pinned opencode download failed (%s): %v — set OPENCODE_BINARY or put opencode on PATH", url, err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("localspawn: the pinned opencode download answered %d (%s) — set OPENCODE_BINARY or put opencode on PATH", resp.StatusCode, url)
	}
	out, err := os.Create(tmp)
	if err != nil {
		t.Fatalf("localspawn: download file: %v", err)
	}
	_, err = io.Copy(out, resp.Body)
	_ = out.Close()
	if err != nil {
		t.Fatalf("localspawn: download write: %v", err)
	}
	//nolint:gosec // G204: tar extracts the Dockerfile-pinned release into the harness-owned cache dir; tmp/cacheDir are constructed paths, not untrusted input
	if err := exec.CommandContext(dlCtx, "tar", "-xzf", tmp, "-C", cacheDir, "opencode").Run(); err != nil {
		t.Fatalf("localspawn: extraction: %v", err)
	}
	extracted := filepath.Join(cacheDir, "opencode")
	if err := os.Rename(extracted, binPath); err != nil {
		t.Fatalf("localspawn: cache rename: %v", err)
	}
	if err := os.Chmod(binPath, 0o755); err != nil { //nolint:gosec // G302: the pinned binary must stay executable (the x-bit is the point); the cache dir is 0750 and the content is the pinned release tarball
		t.Fatalf("localspawn: chmod: %v", err)
	}
	_ = os.Remove(tmp)
	return binPath
}

// claimFreePort claims a FREE loopback port (bind :0, read, close —
// the port-ownership r5 discipline: a fixed port can be held by a
// foreign server and the health probe would validate THE FOREIGN
// SERVER — a false pass).
func claimFreePort(t *testing.T) int {
	t.Helper()
	var lc net.ListenConfig
	l, err := lc.Listen(context.Background(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("localspawn: free-port claim: %v", err)
	}
	port := l.Addr().(*net.TCPAddr).Port
	_ = l.Close()
	return port
}

// agentPortConst is the harness port the registry-built adapters dial
// (pkg/agentd.AgentPort — re-declared here as a test-infra constant to
// keep this package's import surface free of pkg/agentd).
const agentPortConst = 4096

// assertPortFree fails LOUD when the requested port is held: a foreign
// server on the agent port is the false-pass class — the spawn never
// shares, never steals.
func assertPortFree(t *testing.T, port int) {
	t.Helper()
	var lc net.ListenConfig
	l, err := lc.Listen(context.Background(), "tcp", fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil {
		t.Fatalf("localspawn: the agent port %d is held (a foreign server or an un-torn pod forward — the LOCAL-SPAWN mode on the agent-port topology needs it free): %v", port, err)
	}
	_ = l.Close()
}

// writeRelayConfig writes the spawned harness's provider config from
// the credential pattern (the pod's agent-config.json shape: an
// openai-compatible provider whose baseURL/apiKey are the relay's, the
// model ref selecting the model, the opencode provider disabled — the
// fleet config's posture).
func writeRelayConfig(t *testing.T, dir string, creds Credentials) string {
	t.Helper()
	prov, modelID, hasProv := strings.Cut(creds.Model, "/")
	if !hasProv || prov == "" || modelID == "" {
		t.Fatalf("localspawn: LLM_MODEL=%q is not a provider/id model ref — the spawned harness's config needs both halves (the fleet's model refs are provider/id)", creds.Model)
	}
	cfg := map[string]any{
		"$schema": "https://opencode.ai/config.json",
		"model":   creds.Model,
		"provider": map[string]any{
			prov: map[string]any{
				"name": prov + " (localspawn)",
				"npm":  "@ai-sdk/openai-compatible",
				"options": map[string]any{
					"baseURL": creds.BaseURL,
					"apiKey":  creds.APIKey,
				},
				"models": map[string]any{
					modelID: map[string]any{"name": modelID},
				},
			},
		},
		"disabled_providers": []string{"opencode"},
	}
	blob, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		t.Fatalf("localspawn: config marshal: %v", err)
	}
	path := filepath.Join(dir, "agent-config.json")
	if err := os.WriteFile(path, blob, 0o644); err != nil {
		t.Fatalf("localspawn: config write: %v", err)
	}
	return path
}

// waitHealthy waits for the child's health endpoint (bounded probes —
// an unbounded Do hangs forever when the child boots into a stalled
// state; bounded probes turn that into a loud timeout).
func (s *Server) waitHealthy(t *testing.T, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	probe := &http.Client{Timeout: 2 * time.Second}
	for time.Now().Before(deadline) {
		req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, s.BaseURL+"/global/health", nil)
		if err == nil {
			req.SetBasicAuth("opencode", s.Password)
			if resp, rerr := probe.Do(req); rerr == nil {
				_, _ = io.Copy(io.Discard, resp.Body)
				_ = resp.Body.Close()
				if resp.StatusCode == http.StatusOK {
					return
				}
			}
		}
		time.Sleep(200 * time.Millisecond)
	}
	s.Stop()
	t.Fatalf("localspawn: the opencode child never answered /global/health within %s — the boot is wedged (the child's log tail rides the cleanup dump)", timeout)
}

// resolveGeneration requires the /api/info verdict STABLE before the
// spawn is declared ready: the 2.x bootstrap's route-remount window
// answers non-200 AFTER a first 200-JSON verdict (CI run 50439209483:
// health-green at T, one 200-JSON verdict at T, a non-200 at the
// ADAPTER's own one-probe dispatch T+~0.1s — the resolve seam's
// ONE-probe discipline classified v1 definitively and every arm rode
// the deleted V1 route group into the 405). A single verdict is not
// readiness; the STABLE verdict is: two consecutive 200-JSON reads
// (version non-empty) separated by ≥750ms. The 1.x shapes stay
// definitive on the FIRST read (the 200-HTML shell — the silent-200
// trap is the 1.x line's own answer, never retried), and a transport
// failure is a read miss (retry within the window — the child was
// health-green a moment ago). The window closing loud is the harness
// bug it names.
func (s *Server) resolveGeneration(t *testing.T) {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	probe := &http.Client{Timeout: 2 * time.Second}
	const stabilityGap = 750 * time.Millisecond
	streak := 0
	for time.Now().Before(deadline) {
		req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, s.BaseURL+"/api/info", nil)
		if err == nil {
			req.SetBasicAuth("opencode", s.Password)
			if resp, rerr := probe.Do(req); rerr == nil {
				body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
				_ = resp.Body.Close()
				var info struct {
					Version string `json:"version"`
				}
				if resp.StatusCode == http.StatusOK && json.Unmarshal(body, &info) == nil && info.Version != "" {
					// A 200-JSON verdict: candidate 2.x — the stability
					// gate (the remount window closes and STAYS closed).
					streak++
					if streak >= 2 {
						s.Generation2 = true
						s.Version = info.Version
						return
					}
					time.Sleep(stabilityGap)
					continue
				}
				if resp.StatusCode == http.StatusOK {
					// 200 non-JSON (the 1.18.x HTML shell) or versionless:
					// the 1.x line, DEFINITIVELY — the mixed-fleet posture.
					s.Generation2 = false
					s.Version = ""
					return
				}
			}
		}
		// A read miss (non-200, transport): still inside the boot
		// window — reset the streak and retry within the bound.
		streak = 0
		time.Sleep(300 * time.Millisecond)
	}
	s.Stop()
	t.Fatalf("localspawn: the opencode child's /api/info never reached a stable verdict within %s — an unreadable boot is a harness bug, not a mixed-fleet verdict", 30*time.Second)
}

// randomPassword mints the spawned server's Basic credential.
func randomPassword() string {
	b := make([]byte, 16)
	if _, err := crand.Read(b); err != nil {
		// crypto/rand failing is a runner-level breakage — the panic
		// names it (never a predictable password).
		panic(fmt.Sprintf("localspawn: password entropy: %v", err))
	}
	return fmt.Sprintf("%x", b)
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}

// HistoryReader is the transcript read PromptCount needs (agent.Adapter
// satisfies it).
type HistoryReader interface {
	GetHistory(ctx context.Context, userID, workspaceID, sessionID string) ([]session.Message, error)
}

// PromptCount counts the user messages in a session's transcript that
// carry prompt as a text part (or as the message text). The legs assert
// a prompt's cardinality with it: exactly one means the prompt reached
// the transcript and was never re-driven.
func PromptCount(ctx context.Context, r HistoryReader, userID, workspaceID, sessionID, prompt string) (int, error) {
	msgs, err := r.GetHistory(ctx, userID, workspaceID, sessionID)
	if err != nil {
		return 0, err
	}
	n := 0
	for _, m := range msgs {
		if m.Type != session.MessageUser {
			continue
		}
		if m.Text == prompt {
			n++
			continue
		}
		for _, p := range m.Parts {
			if p.Type == session.PartText && p.Text == prompt {
				n++
				break
			}
		}
	}
	return n, nil
}
