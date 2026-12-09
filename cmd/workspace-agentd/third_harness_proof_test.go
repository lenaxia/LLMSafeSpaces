// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

// third_harness_proof_test.go — the #2252 payoff (design 0075 §4.3 +
// §6 story 5): the third-consumer proof. A NEW harness gets FULL
// delivery by EMBEDDING the core, not by re-implementing it.
//
// thirdHarness below is a minimal test-only supervisor for a
// hypothetical THIRD harness — neither opencode's managedProcAdapter
// nor pi's piSupervisor — whose ENTIRE delivery surface is the
// embedding contract: three constructor lines (the §D1 puller pair +
// the uid-owned applier, through their real env-driven constructors),
// three hook calls (AtBoot / BeforeChildSpawn / OnResync), two
// control-socket forwards (SetSpawnEnv / StateReport), and exactly
// ONE implemented harness-specific line: where the env provider's
// effective pairs land in its child's exec. The child is FAKE — its
// recorded env block is the surface a real child build would exec
// with — and the sidecar is a fake user mux (serveSpawnEnv /
// serveSpawnFiles style: one server, both /v1 endpoints, the §D1
// Basic gate, moving staged state).
//
// The chain is machinery-real end-to-end: fake sidecar mux → the REAL
// spawnEnvPuller (bounded wait, §D1 credential) → the delivery core →
// the REAL fileDelivery applier (roots + ledger + config.d) → files
// on disk owned by this uid — then the provider → the fake child
// builds. Placement note (the one adaptation of design 0075 §6 story
// 5's "in the core's tests"): the concrete puller client and the
// uid-owned applier stay in package main by the extraction's recorded
// divergence (the pin families construct and mutate them through
// package-internal fields — §4.1's alias mechanism realized as
// interface seams), and package main is importable from nowhere, so
// the machinery-real proof assembles here, beside the
// serveSpawnEnv/serveSpawnFiles fixtures whose style it reuses. The
// core's own suite carries the interface-level embedding probe
// (pkg/agentd/delivery/core_test.go,
// TestFakeHarness_EmbeddingContract); this file is the end-to-end leg
// the epic's payoff demands. No re-exec'd test main: the design did
// not call for one (the child is fake by charter — its "env landing"
// is the one line), and the exec-level form already covers the
// opencode embedding (spawn_env_pull_exec_test.go /
// spawn_files_exec_test.go).
//
// THIS IS THE REGRESSION THAT WOULD HAVE CAUGHT BOTH #2226 AND #2245
// BEFORE THEY SHIPPED — every pin below fails on the defect class
// each issue was filed on, exercised through a consumer that owns NO
// delivery code of its own:
//
//   - #2226 (file-class pi gap — the sidecar staged SSH keys and
//     git-credentials while the pi supervisor never pulled or applied
//     them; months of silently empty ~/.ssh and a dangling
//     ~/.git-credentials, with every pin green because no pin
//     exercised a harness's file wiring end-to-end from a fresh
//     embedding): TestThirdHarness_BootAndChildBuildsDeliverEndToEnd
//     asserts a hook-calling, one-line consumer lands the staged
//     manifest uid-owned on disk — a harness with #2226's missing
//     wiring (or a core whose chain regresses) leaves the disk empty
//     and fails here; TestThirdHarness_RevocationLandsQuietlyAndUserFilesSurvive
//     asserts the revocation leg of the same chain.
//   - #2245 (env-class pi gap + review rounds r1–r4 — the env twin
//     was a hand-translation that served no env at all, then dropped
//     parent-wins (r1), trusted the served rev as SpawnedRev (r2),
//     skipped the rev recompute on the revocation build (r3), and
//     counted the boundary password pair into the derived rev (r4)):
//     the headline pin exercises every one of those semantics
//     THROUGH the embedding (parent-wins, the derived rev over the
//     delta that actually lands, the derived empty rev on
//     revocation, the boundary drop before the rev computation),
//     plus the typed-degrade latches (#2245's silent-loss class) and
//     the push slot. A fourth consumer — or a core refactor — that
//     loses any one fails here without a per-arm pin rewrite.
//
// The deeper point the pin set encodes: the #2226/#2245 bug CLASS is
// translation drift between hand-rolled twins. An embedding consumer
// has no twin to drift from — the semantics it observes can only
// come from the ONE core, and this file pins exactly that sufficiency.

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"

	"github.com/lenaxia/llmsafespaces/pkg/agentd/delivery"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// --- the fake sidecar user mux (serveSpawnEnv/serveSpawnFiles style) ---

const thirdHarnessPassword = "third-harness-pw"

// fakeThirdSidecar fakes the sidecar's user mux: ONE server serving
// BOTH /v1/spawn-env and /v1/spawn-files over a MOVING staged state
// (the scriptedSpawnEnv/scriptedSpawnFiles idiom), under the §D1
// Basic gate, recording the endpoint REQUEST ORDER (the hook-order
// evidence: files-then-env, design 0075 §5.1) and able to fail every
// request (the dead-mux leg — 500s retry until the puller's bound,
// then degrade loudly).
type fakeThirdSidecar struct {
	mu       sync.Mutex
	env      map[string]string
	envRev   string
	files    []spawnFileEntry
	filesRev string
	fail     atomic.Bool

	orderMu sync.Mutex
	order   []string

	srv *httptest.Server
}

func newFakeThirdSidecar(t *testing.T) *fakeThirdSidecar {
	t.Helper()
	s := &fakeThirdSidecar{}
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/spawn-env", s.handleEnv)
	mux.HandleFunc("/v1/spawn-files", s.handleFiles)
	s.srv = httptest.NewServer(mux)
	t.Cleanup(s.srv.Close)
	return s
}

func (s *fakeThirdSidecar) restageEnv(env map[string]string, rev string) {
	s.mu.Lock()
	s.env, s.envRev = env, rev
	s.mu.Unlock()
}

func (s *fakeThirdSidecar) restageFiles(files []spawnFileEntry, rev string) {
	s.mu.Lock()
	s.files, s.filesRev = files, rev
	s.mu.Unlock()
}

// requests returns the recorded endpoint request order.
func (s *fakeThirdSidecar) requests() []string {
	s.orderMu.Lock()
	defer s.orderMu.Unlock()
	return append([]string(nil), s.order...)
}

// gate is the shared handler preamble: record the request, enforce
// the §D1 Basic pair (the puller always presents it; a wrong password
// gets the production 401), and honor the fail flag (the dead-mux leg).
func (s *fakeThirdSidecar) gate(w http.ResponseWriter, r *http.Request, kind string) bool {
	s.orderMu.Lock()
	s.order = append(s.order, kind)
	s.orderMu.Unlock()
	_, pass, ok := r.BasicAuth()
	if !ok || pass != thirdHarnessPassword {
		w.WriteHeader(http.StatusUnauthorized)
		return false
	}
	if s.fail.Load() {
		w.WriteHeader(http.StatusInternalServerError)
		return false
	}
	return true
}

func (s *fakeThirdSidecar) handleEnv(w http.ResponseWriter, r *http.Request) {
	if !s.gate(w, r, "env") {
		return
	}
	s.mu.Lock()
	env, rev := s.env, s.envRev
	s.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(spawnEnvResponse{Env: env, Rev: rev})
}

func (s *fakeThirdSidecar) handleFiles(w http.ResponseWriter, r *http.Request) {
	if !s.gate(w, r, "files") {
		return
	}
	s.mu.Lock()
	files, rev := s.files, s.filesRev
	s.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(spawnFilesResponse{Files: files, Rev: rev})
}

// --- the pod-shaped tree (the piFileDeliveryFixture idiom) ---

// thirdHarnessTree is the pod-shaped surface: a runtime root with rt/
// (the delivery targets) and home/ carrying the init-fs symlink farm
// pointing at them — the exact surface SSH and git see.
type thirdHarnessTree struct {
	root  string
	rtDir string // the widest root (the git-credentials file's parent)
	rtSSH string
	rtSec string
	rtGit string
	home  string
}

func newThirdHarnessTree(t *testing.T) *thirdHarnessTree {
	t.Helper()
	root := t.TempDir()
	f := &thirdHarnessTree{
		root:  root,
		rtDir: filepath.Join(root, "rt"),
		rtSSH: filepath.Join(root, "rt", "ssh"),
		rtSec: filepath.Join(root, "rt", "secrets"),
		rtGit: filepath.Join(root, "rt", "git-credentials"),
		home:  filepath.Join(root, "home"),
	}
	require.NoError(t, os.MkdirAll(f.home, 0o750))
	// The US-35.7 symlink farm (init_fs.go initFSManagedLinks): the
	// PVC-side user-visible locations → tmpfs targets.
	require.NoError(t, os.Symlink(f.rtSSH, filepath.Join(f.home, ".ssh")))
	require.NoError(t, os.Symlink(f.rtGit, filepath.Join(f.home, ".git-credentials")))
	return f
}

// thirdHarnessManifest is the staged manifest the fake sidecar serves
// (the materializer's shapes: ssh config + key, git credentials, a
// secrets-dir entry). Content is opaque bytes to the applier (the
// fake-key precedent: no END marker, never trips the secrets
// scanner's PEM rule).
func thirdHarnessManifest(f *thirdHarnessTree) []spawnFileEntry {
	return []spawnFileEntry{
		{Path: filepath.Join(f.rtSSH, "config"), Mode: 0o600, Content: []byte("Include config.d/*\n")},
		{Path: filepath.Join(f.rtSSH, "id_ed25519_github"), Mode: 0o600, Content: []byte("-----BEGIN OPENSSH PRIVATE KEY-----\n...third-harness-fixture-material...\n")},
		{Path: f.rtGit, Mode: 0o600, Content: []byte("https://user:token@example.com")},
		{Path: filepath.Join(f.rtSec, "app.pem"), Mode: 0o600, Content: []byte("third-harness-app-key-material")},
	}
}

// --- the third harness (the embedding consumer under proof) ---

// thirdHarness is the #2252 payoff probe: a minimal test-only
// supervisor for a hypothetical THIRD harness, built ONLY from the
// core's public embedding contract. Its delivery surface is the whole
// of newThirdHarness + the forwards below + the ONE line in
// spawnChild — nothing else exists to get wrong.
type thirdHarness struct {
	core  *delivery.Core
	child [][]string // the fake child's env block, one per build
	logs  []string   // the transition-log seam render (this harness's "supervisor logger")
}

// newThirdHarness composes the core exactly as the two production
// harnesses do (newPiSupervisorFromEnv / newSupervisorProcess shape):
// the §D1 puller pair and the uid-owned applier through their REAL
// env-driven constructors (the pull address + credential + budgets +
// delivery roots + ledger the test wires via the exec-level env
// seams), the lifetime pull ctx, the boundary declaration for
// whatever this harness's child must never receive (the §4.3
// declaration line — this child has no HTTP surface, so the workspace
// credential is out), and the transition-log seam rendered through
// the harness's own log.
func newThirdHarness(ctx context.Context) *thirdHarness {
	h := &thirdHarness{}
	h.core = delivery.New(delivery.Config{
		EnvPuller:        newSpawnEnvPuller(spawnEnvPullAddr(), supervisorSpawnCredential()),
		FilesPuller:      newSpawnFilesPuller(spawnEnvPullAddr(), supervisorSpawnCredential()),
		Delivery:         fileDeliveryFromEnv(),
		PullCtx:          ctx,
		BoundaryDropKeys: []string{supervisorCredentialEnv},
		LogWarn: func(msg, reason string, err error) {
			h.logs = append(h.logs, msg+"|"+reason)
		},
	})
	return h
}

// boot is the harness's boot hook call: the AtBoot files pass —
// before any boot-attach child and before a socket could report.
func (h *thirdHarness) boot() { h.core.AtBoot() }

// resync is the harness's control-socket refresh_files forward.
func (h *thirdHarness) resync() (string, string) { return h.core.OnResync() }

// push is the harness's control-socket spawn_env forward.
func (h *thirdHarness) push(env map[string]string) { h.core.SetSpawnEnv(env) }

// state is the harness's status read (the SpawnEnvState forward).
func (h *thirdHarness) state() delivery.StateReport { return h.core.StateReport() }

// spawnChild is the harness's child build: the BeforeChildSpawn hook
// call, then THE ONE HARNESS-SPECIFIC LINE of the embedding contract
// (§4.3) — where the provider's effective pairs land in the child
// exec. This harness appends them after its assembled parent block
// (the same site-shape pi's piChildCmd and opencode's composeChild
// carry); the child itself is fake — the recorded env block is what a
// real exec would receive.
func (h *thirdHarness) spawnChild(parent []string) {
	h.core.BeforeChildSpawn()
	// THE ONE HARNESS-SPECIFIC LINE:
	child := append(append([]string{}, parent...), h.core.EnvProvider()(parent)...)
	h.child = append(h.child, child)
}

// startThirdHarness assembles the full proof topology: the tree, the
// fake sidecar (both endpoints), and the harness composed through the
// real env-driven constructors — the production construction path,
// not a test shortcut (the exec-level seam set:
// LLMSAFESPACES_SPAWN_ENV_PULL_ADDR/BOUND/ATTEMPT, the §D1 credential,
// the delivery roots + ledger).
func startThirdHarness(t *testing.T) (*thirdHarness, *fakeThirdSidecar, *thirdHarnessTree) {
	t.Helper()
	tree := newThirdHarnessTree(t)
	side := newFakeThirdSidecar(t)
	t.Setenv(spawnEnvPullAddrEnvVar, hostOf(t, side.srv))
	t.Setenv(supervisorCredentialEnv, thirdHarnessPassword)
	// Fast pull budgets (the exec-level seam): the dead-mux legs fail
	// within the bound instead of the production 2s.
	t.Setenv(spawnEnvPullBoundEnvVar, "150ms")
	t.Setenv(spawnEnvPullAttemptEnvVar, "100ms")
	// The production THREE-root shape (ssh, secrets, and the rt root
	// the git-credentials file lives in), hermetic under the tree.
	t.Setenv(fileDeliveryRootsEnvOverride, strings.Join([]string{tree.rtSSH, tree.rtSec, tree.rtDir}, ":"))
	t.Setenv(fileDeliveryLedgerEnvOverride, filepath.Join(tree.root, "ledger.json"))
	return newThirdHarness(context.Background()), side, tree
}

// requireOwnedByThisUID asserts ownership by construction: the
// writing uid IS this process — the OpenSSH secure-file property a
// uid-2000 sidecar writer could never confer; no chown dance exists
// to assert (the #2226 applier doctrine).
func requireOwnedByThisUID(t *testing.T, path string) os.FileInfo {
	t.Helper()
	fi, err := os.Stat(path)
	require.NoError(t, err, path)
	if st, ok := fi.Sys().(*syscall.Stat_t); ok {
		require.Equal(t, os.Getuid(), int(st.Uid),
			"%s must be owned by this uid — ownership by construction (the OpenSSH property a uid-2000 writer could never confer)", path)
	}
	return fi
}

// --- the pins ---

// TestThirdHarness_BootAndChildBuildsDeliverEndToEnd is the epic's
// payoff pin: a harness that owns NO delivery code beyond the one
// line gets the FULL contract through the embedding. The boot files
// pass lands the staged manifest uid-owned through the REAL applier
// (the #2226 class — a harness that stops calling the hooks, or a
// core whose file chain regresses, leaves the disk empty and fails
// here); every child build re-pulls and composes the served delta
// into the child env with every #2245 r1–r4 semantic intact
// (parent-wins, boundary drop, the derived rev, live per-build
// reads); the hook order through the REAL chain is files-then-env.
func TestThirdHarness_BootAndChildBuildsDeliverEndToEnd(t *testing.T) {
	h, side, tree := startThirdHarness(t)

	// The staged state: the served env carries the §D1 boundary pair
	// (r4: a user-bound OPENCODE_SERVER_PASSWORD passes validation and
	// lands in the delta) and a platform-parent conflict (r1); the
	// served rev's content-hash segment is deliberately WRONG (r2: a
	// served rev is a CLAIM, never truth).
	side.restageEnv(map[string]string{
		"GH_TOKEN":                  "ghp_third_harness",
		"AGENTIC_ACTOR_CODER_APPID": "5111445",
		"OPENCODE_SERVER_PASSWORD":  "user-bound-password",
		"LLMSAFESPACES_WORKSPACE":   "user-secret",
	}, "36:manifest-36:SERVED-CLAIM-NEVER-TRUSTED")
	files := thirdHarnessManifest(tree)
	side.restageFiles(files, "7:mh-7:served-files-claim")

	// --- the boot files pass (#2226's wiring class) ---
	h.boot()
	require.Equal(t, []string{"files"}, side.requests(),
		"AtBoot is the boot FILES pass — no env pull at boot (the #2245 r1 docs-truth: env applies at child builds only)")

	// Files landed uid-owned, mode contract intact, staged bytes
	// identical — through the symlink farm SSH and git read.
	fi := requireOwnedByThisUID(t, filepath.Join(tree.home, ".ssh", "id_ed25519_github"))
	assert.Equal(t, os.FileMode(0o600), fi.Mode().Perm(), "the private-key mode contract")
	seen, err := os.ReadFile(filepath.Join(tree.home, ".ssh", "id_ed25519_github"))
	require.NoError(t, err)
	assert.Equal(t, []byte("-----BEGIN OPENSSH PRIVATE KEY-----\n...third-harness-fixture-material...\n"), seen,
		"the delivered bytes are the staged canonical bytes")
	fi = requireOwnedByThisUID(t, filepath.Join(tree.home, ".git-credentials"))
	assert.Equal(t, os.FileMode(0o600), fi.Mode().Perm(), "the git-credential mode contract")
	requireOwnedByThisUID(t, filepath.Join(tree.rtSec, "app.pem"))
	cfg, err := os.ReadFile(filepath.Join(tree.home, ".ssh", "config"))
	require.NoError(t, err)
	assert.Contains(t, string(cfg), "Include config.d/*", "the user-fragment home's Include line is part of the staged config")
	// The config.d user-fragment home materializes with the first
	// delivery (never a manifest target, always present).
	st, err := os.Stat(filepath.Join(tree.rtSSH, "config.d"))
	require.NoError(t, err, "the config.d user-fragment home materializes with the first delivery")
	assert.True(t, st.IsDir())

	// The boot state: the files family reports the anchored applied
	// rev; the env family claims NOTHING (no build, no spawn claim —
	// the I4/#2245-r2 claim boundary).
	rep := h.state()
	require.False(t, rep.Degraded)
	require.Equal(t, "7:mh-7:"+spawnFilesRev(files), rep.FilesRev,
		"the anchored applied files rev (I4: the served prefix + the self-computed terminal hash)")
	require.Empty(t, rep.SpawnedRev, "no child build yet — no spawn claim (a push or pull without a build never fabricates one)")

	// --- the child builds: every generation re-pulls, then composes ---
	parent := []string{"LLMSAFESPACES_WORKSPACE=ws-platform", "HOME=" + tree.home, "PATH=/usr/bin"}
	h.spawnChild(parent)

	// The hook order through the REAL chain: files, then env (§5.1's
	// ruling — the #2226 ordering, the core's single order).
	require.Equal(t, []string{"files", "files", "env"}, side.requests(),
		"every child build re-runs BOTH pulls, files first (§5.1)")

	// r1: parent wins — the shadowed pair dropped from delivery AND
	// from the derived rev. r4: the boundary pair dropped — a child
	// with no HTTP surface never receives the workspace credential.
	require.Equal(t, []string{
		"LLMSAFESPACES_WORKSPACE=ws-platform", "HOME=" + tree.home, "PATH=/usr/bin",
		"AGENTIC_ACTOR_CODER_APPID=5111445", "GH_TOKEN=ghp_third_harness",
	}, h.child[0], "the effective pairs land through the one line: parent-wins (r1) + boundary drop (r4)")

	// The state: SpawnedRev is DERIVED over the delta that actually
	// landed (I4/r2) — the anchor prefix rides the served rev, the
	// content hash is recomputed; the served claim never appears.
	rep = h.state()
	require.False(t, rep.Degraded)
	require.Equal(t, "36:manifest-36:"+spawnDeltaRev(map[string]string{
		"GH_TOKEN":                  "ghp_third_harness",
		"AGENTIC_ACTOR_CODER_APPID": "5111445",
	}), rep.SpawnedRev,
		"I4: the anchor prefix is the served rev's ONLY trusted segment; the content hash is recomputed over the applied delta")
	assert.NotContains(t, rep.SpawnedRev, "SERVED-CLAIM", "the served content-hash claim never surfaces")

	// --- generation 2: the platform re-stages; the next build reads it LIVE (r0) ---
	side.restageEnv(map[string]string{"GH_TOKEN": "ghp_rotated"}, "37:manifest-37:claim")
	h.spawnChild(parent)
	require.Equal(t, []string{"files", "files", "env", "files", "env"}, side.requests(),
		"every generation re-pulls (the live provider read — a cfg copy can never serve a stale credential set)")
	require.Equal(t, []string{
		"LLMSAFESPACES_WORKSPACE=ws-platform", "HOME=" + tree.home, "PATH=/usr/bin",
		"GH_TOKEN=ghp_rotated",
	}, h.child[1], "the re-staged delta serves the NEXT child build")
	require.Equal(t, "37:manifest-37:"+spawnDeltaRev(map[string]string{"GH_TOKEN": "ghp_rotated"}), h.state().SpawnedRev,
		"the derived rev follows the build that consumed it")
}

// TestThirdHarness_RevocationLandsQuietlyAndUserFilesSurvive pins I12
// + #2245 r3 + the ledger-scoped blast radius through the embedding:
// a successful restage to the EMPTY delta and EMPTY manifest is a
// revocation — the next child build composes nothing, records the
// derived EMPTY rev over the NEW anchor (r3: a stale claim over the
// revoked set reads as permanent seq divergence downstream), the
// delivered files are removed through the symlink farm, and a
// user-owned file in the SAME directory survives (§3.6: reset is
// ledger-scoped, never directory-scoped).
func TestThirdHarness_RevocationLandsQuietlyAndUserFilesSurvive(t *testing.T) {
	h, side, tree := startThirdHarness(t)
	side.restageEnv(map[string]string{"GH_TOKEN": "ghp_third_harness"}, "36:manifest-36:claim")
	side.restageFiles(thirdHarnessManifest(tree), "7:mh-7:claim")
	h.boot()
	parent := []string{"PATH=/usr/bin"}
	h.spawnChild(parent)
	require.Len(t, h.child, 1)

	// A uid-1000 user-owned file in the same directory — NOT in any
	// manifest, never in the ledger (a user's own key).
	userKey := filepath.Join(tree.rtSSH, "id_user_own")
	require.NoError(t, os.WriteFile(userKey, []byte("user-owned-key-material"), 0o600))

	// The platform re-stages to nothing (a credential unbind is
	// absence, I12):
	side.restageEnv(map[string]string{}, "37:manifest-37:revoked")
	side.restageFiles(nil, "8:mh-8:revoked")
	h.spawnChild(parent)

	// Env: the empty delta became current; the build composes nothing;
	// the derived rev is the EMPTY rev over the new anchor (r3); the
	// state stays QUIET (an empty delta is the "no secrets bound"
	// state, never a degrade).
	require.Equal(t, parent, h.child[1], "nothing is delivered over the revoked state")
	rep := h.state()
	require.False(t, rep.Degraded, "revocation is the quiet empty state, never a degrade")
	require.Empty(t, rep.Reason)
	require.Equal(t, "37:manifest-37:"+spawnDeltaRev(nil), rep.SpawnedRev,
		"the revocation build records the derived EMPTY rev (r3/I12 — the recompute runs unconditionally)")
	require.Empty(t, h.core.SnapshotDelta(), "the empty pull became current (I12: absence is the delete)")

	// Files: the delivered set is revoked THROUGH the symlink farm;
	// the user-owned file survives (ledger-scoped reset).
	_, err := os.Stat(filepath.Join(tree.home, ".ssh", "id_ed25519_github"))
	require.True(t, os.IsNotExist(err), "the delivered key is revoked (absence is the delete)")
	_, err = os.Stat(filepath.Join(tree.home, ".git-credentials"))
	require.True(t, os.IsNotExist(err), "the delivered git-credential is revoked")
	_, err = os.Stat(filepath.Join(tree.rtSSH, "config"))
	require.True(t, os.IsNotExist(err), "the delivered ssh config is revoked")
	require.FileExists(t, userKey,
		"a user-owned file in the SAME directory survives the revocation — reset is ledger-scoped, never directory-scoped (§3.6)")
	_, err = os.Stat(filepath.Join(tree.rtSSH, "config.d"))
	require.NoError(t, err, "the user-fragment home persists across the revocation")

	// The files rev moved to the revoked (empty) manifest's anchored rev.
	require.Equal(t, "8:mh-8:"+spawnFilesRev(nil), rep.FilesRev)
}

// TestThirdHarness_DeadMuxDegradesLoudlyAndKeepsLastGood pins the
// typed-degrade latches through the embedding — the silent-loss class
// is what let BOTH #2226 and #2245 ship undetected: a dead sidecar
// never blocks the child build (never-block-boot extends to
// never-block-spawn), the state degrades LOUDLY with the typed
// machine-readable reasons for BOTH families (I10/I13), the last-good
// delivery is KEPT (the child still composes the last-good delta; the
// files stay on disk), the transition log fires only on the REASON
// CHANGE, and the next healthy pull heals both latches.
func TestThirdHarness_DeadMuxDegradesLoudlyAndKeepsLastGood(t *testing.T) {
	h, side, tree := startThirdHarness(t)
	side.restageEnv(map[string]string{
		"GH_TOKEN":                  "ghp_lastgood",
		"AGENTIC_ACTOR_CODER_APPID": "5111445",
	}, "36:manifest-36:claim")
	side.restageFiles(thirdHarnessManifest(tree), "7:mh-7:claim")
	parent := []string{"PATH=/usr/bin"}
	h.boot()
	h.spawnChild(parent)
	require.Empty(t, h.logs)

	// The sidecar dies (every request 500s).
	side.fail.Store(true)
	h.spawnChild(parent) // the build MUST still happen — never-block-spawn

	// The child built and composed the LAST-GOOD delta (memory-only
	// last-good state, design 0057 I7):
	require.Equal(t, []string{"PATH=/usr/bin", "AGENTIC_ACTOR_CODER_APPID=5111445", "GH_TOKEN=ghp_lastgood"}, h.child[1],
		"the last-good delta is kept and still serves through the degrade")

	rep := h.state()
	require.True(t, rep.Degraded, "a dead sidecar must degrade the state — loudly")
	require.Equal(t, spawnEnvReasonUnavailable, rep.Reason, "the typed env reason (I10), never silence")
	require.Equal(t, spawnFilesReasonUnavailable, rep.FilesReason, "the typed files reason (I13), never silence")

	// The on-disk last-good set is kept too.
	require.FileExists(t, filepath.Join(tree.home, ".ssh", "id_ed25519_github"),
		"the delivered files stay through the degrade (the last-good cache)")

	// A second failing build: the transition log fired ONCE per family
	// (reason-change-only — the steady state never logs).
	h.spawnChild(parent)
	require.Len(t, h.logs, 2, "one transition line per family, on the reason change only — never per pass")

	// Heal: the sidecar returns with a fresh staged set; the next
	// build clears both latches and commits the fresh state.
	side.fail.Store(false)
	side.restageEnv(map[string]string{"GH_TOKEN": "ghp_healed"}, "38:manifest-38:claim")
	side.restageFiles(thirdHarnessManifest(tree), "9:mh-9:claim")
	h.spawnChild(parent)
	rep = h.state()
	require.False(t, rep.Degraded, "the next healthy pull heals both latches")
	require.Empty(t, rep.Reason)
	require.Empty(t, rep.FilesReason)
	require.Equal(t, []string{"PATH=/usr/bin", "GH_TOKEN=ghp_healed"}, h.child[3],
		"the fresh state commits on the heal")
	require.Len(t, h.logs, 2, "healing clears silently — only reason changes log")
}

// TestThirdHarness_SetSpawnEnvPushAppliesAtNextSpawn pins the legacy
// control-socket push contract through the embedding: a pushed delta
// becomes the last-good set and serves at the NEXT child build, the
// push fabricates no rev of its own (the reported rev stays the last
// build's until a build recomputes over the pushed set — riding the
// LAST PULL's anchor), and the next successful pull supersedes the
// push (pull is the sole correctness source, I3). Pinned with the
// sidecar dead so the push is what the build composes — a live pull
// would supersede it at once, which is exactly the contract.
func TestThirdHarness_SetSpawnEnvPushAppliesAtNextSpawn(t *testing.T) {
	h, side, tree := startThirdHarness(t)
	side.restageEnv(map[string]string{"GH_TOKEN": "ghp_pulled"}, "36:manifest-36:claim")
	side.restageFiles(thirdHarnessManifest(tree), "7:mh-7:claim")
	parent := []string{"PATH=/usr/bin"}
	h.boot()
	h.spawnChild(parent)
	pulledRev := h.state().SpawnedRev
	require.NotEmpty(t, pulledRev)

	// The push lands while the sidecar is dead (the control-socket
	// store works without the sidecar — memory-only, I7).
	side.fail.Store(true)
	h.push(map[string]string{"PUSHED": "yes"})
	require.Equal(t, pulledRev, h.state().SpawnedRev,
		"the push carries no revision — the reported rev stays the last build's (no fabricated spawn claim)")

	// The next spawn composes the pushed set.
	h.spawnChild(parent)
	require.Equal(t, []string{"PATH=/usr/bin", "PUSHED=yes"}, h.child[1],
		"the pushed set serves at the next spawn")
	require.Equal(t, "36:manifest-36:"+spawnDeltaRev(map[string]string{"PUSHED": "yes"}), h.state().SpawnedRev,
		"the build over the push derives its rev from the pushed set, riding the LAST PULL's anchor — the push adds no anchor of its own")

	// The pull supersedes: the sidecar returns with a fresh served set.
	side.fail.Store(false)
	side.restageEnv(map[string]string{"GH_TOKEN": "ghp_fresh"}, "37:manifest-37:claim")
	h.spawnChild(parent)
	require.Equal(t, []string{"PATH=/usr/bin", "GH_TOKEN=ghp_fresh"}, h.child[2],
		"the next pull supersedes the push (I3: pull is the sole correctness source)")
	require.Equal(t, map[string]string{"GH_TOKEN": "ghp_fresh"}, h.core.SnapshotDelta())
}

// TestThirdHarness_OnResyncReappliesFilesWithoutTouchingChildren pins
// the refresh_files path through the embedding: OnResync re-pulls and
// re-applies the staged manifest WITHOUT a child build and WITHOUT an
// env pull (files land on disk; the harness's children read them at
// invocation time), returning the applied set's anchored terminal rev
// and the typed reason slot ("" healthy) — never a silent empty pair.
func TestThirdHarness_OnResyncReappliesFilesWithoutTouchingChildren(t *testing.T) {
	h, side, tree := startThirdHarness(t)
	side.restageEnv(map[string]string{"GH_TOKEN": "ghp_x"}, "36:manifest-36:claim")
	side.restageFiles(thirdHarnessManifest(tree), "7:mh-7:claim")
	h.boot()

	// The platform re-stages the manifest (a credential rotation): the
	// key rotates, two entries drop out of the manifest.
	rotated := []spawnFileEntry{
		{Path: filepath.Join(tree.rtSSH, "config"), Mode: 0o600, Content: []byte("Include config.d/*\n")},
		{Path: filepath.Join(tree.rtSSH, "id_ed25519_github"), Mode: 0o600, Content: []byte("-----BEGIN OPENSSH PRIVATE KEY-----\n...rotated-material...\n")},
	}
	side.restageFiles(rotated, "8:mh-8:claim")

	before := side.requests()
	rev, reason := h.resync()
	require.Empty(t, reason, "a healthy resync reports no degrade reason")
	require.Equal(t, "8:mh-8:"+spawnFilesRev(rotated), rev,
		"the anchored applied rev over the re-applied set (I4)")

	// The files landed through the resync — the rotated key is live,
	// the dropped entries are revoked (ledger−manifest), and NO child
	// build and NO env pull rode along.
	seen, err := os.ReadFile(filepath.Join(tree.home, ".ssh", "id_ed25519_github"))
	require.NoError(t, err)
	assert.Contains(t, string(seen), "rotated-material", "the rotated key landed through the resync")
	_, err = os.Stat(filepath.Join(tree.home, ".git-credentials"))
	require.True(t, os.IsNotExist(err), "the dropped git-credential is revoked by the resync")
	_, err = os.Stat(filepath.Join(tree.rtSec, "app.pem"))
	require.True(t, os.IsNotExist(err), "the dropped secrets entry is revoked by the resync")
	require.Empty(t, h.child, "no child build rides the resync")
	require.Equal(t, append(append([]string(nil), before...), "files"), side.requests(),
		"OnResync pulls FILES only — no env pull, no child build")
}
