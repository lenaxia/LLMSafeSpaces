// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

// pi_spawn_files_2226_test.go — issue #2226's pins, all born red at
// HEAD: file-class credentials (ssh keys, git-credentials) must land
// in the uid-1000 home on a pi pod. Pre-fix, the pi supervisor opted
// out of file delivery (piSupervisorProc.RefreshFiles returned the
// empty pair — "the ConfigWriter handles it") while the ConfigWriter
// only handles provider-class credentials: the sidecar staged the
// manifest, ~/.ssh stayed empty, and ~/.git-credentials dangled as a
// symlink to a target nobody ever writes — secrets_resync converged
// the whole time (the permanent silent degrade).
//
// The delivery topology the pins model is the production one: the
// init-fs symlink farm (~/.ssh → rt/ssh, ~/.git-credentials →
// rt/git-credentials), the sidecar's staged manifest served at
// /v1/spawn-files, and the uid-1000 supervisor's pull+apply — the
// SAME one-pass chain and applier opencode's path uses (design 0075
// §4.3: both arms ride the delivery core's files family now).

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lenaxia/llmsafespaces/pkg/agentd/delivery"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest"
)

// serveSpawnFiles fakes the sidecar user mux's /v1/spawn-files: the
// staged manifest with contents inlined, served under the §D1 Basic
// gate (the puller always presents the pair; a wrong password gets
// the production 401).
func serveSpawnFiles(t *testing.T, password string, files []spawnFileEntry, rev string) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/spawn-files", func(w http.ResponseWriter, r *http.Request) {
		_, pass, ok := r.BasicAuth()
		if !ok || pass != password {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(spawnFilesResponse{Files: files, Rev: rev})
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

// piFileDeliveryFixture builds the pod-shaped tree: a runtime root
// with rt/ (the delivery targets) and home/ carrying the init-fs
// symlink farm pointing at them — the exact surface SSH and git see.
type piFileDeliveryFixture struct {
	root  string
	rtDir string
	rtSSH string
	rtGit string
	home  string
}

func newPiFileDeliveryFixture(t *testing.T) *piFileDeliveryFixture {
	t.Helper()
	root := t.TempDir()
	f := &piFileDeliveryFixture{
		root:  root,
		rtDir: filepath.Join(root, "rt"),
		rtSSH: filepath.Join(root, "rt", "ssh"),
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

// newPiSupervisorWithFiles builds a pi supervisor whose file-class
// delivery points at the fixture tree (tests construct directly; the
// zero-value supervisors elsewhere keep the files family unwired and
// skip). Design 0075 §4.3 adaptation (intent-preserving): the
// file-family wiring has no supervisor fields anymore — the helper
// wires the core directly with the same puller/applier pair the
// production wiring composes in newPiSupervisorFromEnv
// (rev_anchor_test.go's files pin set the precedent; assertions
// unchanged).
func newPiSupervisorWithFiles(t *testing.T, f *piFileDeliveryFixture, puller *spawnEnvPuller) *piSupervisor {
	t.Helper()
	return &piSupervisor{
		log: zaptest.NewLogger(t),
		deliveryCore: delivery.New(delivery.Config{
			FilesPuller: puller,
			Delivery: fileDelivery{
				roots:      []string{f.rtDir},
				ledgerPath: filepath.Join(f.root, "ledger.json"),
				sshDir:     f.rtSSH,
			},
			PullCtx: context.Background(),
		}),
	}
}

// scriptedSpawnFiles is the MOVING manifest state a scripted timeline
// serves: the staged file set + rev RESTAGE between pulls. Design 0075
// §4.3 adaptation (intent-preserving): the pre-core pins swapped
// sup.filesPuller mid-flight (a deleted field — the puller is the
// core's Config now); the equivalent — and the production shape the
// swap modeled, a credential unbind re-staging the manifest — is ONE
// puller with a mux that moves.
type scriptedSpawnFiles struct {
	mu    sync.Mutex
	files []spawnFileEntry
	rev   string
}

func (s *scriptedSpawnFiles) restage(files []spawnFileEntry, rev string) {
	s.mu.Lock()
	s.files, s.rev = files, rev
	s.mu.Unlock()
}

// serveSpawnFilesScripted is serveSpawnFiles over a moving state: the
// handler reads the CURRENT manifest+rev per request under the §D1
// Basic gate.
func serveSpawnFilesScripted(t *testing.T, password string, served *scriptedSpawnFiles) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/spawn-files", func(w http.ResponseWriter, r *http.Request) {
		_, pass, ok := r.BasicAuth()
		if !ok || pass != password {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		served.mu.Lock()
		files, rev := served.files, served.rev
		served.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(spawnFilesResponse{Files: files, Rev: rev})
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

// TestPiRefreshFiles_DeliversSSHKeyAndGitCredentials is the #2226
// born-red acceptance pin: bind an SSH-key + git-credential, run the
// spawn-time pull, assert ~/.ssh/* and ~/.git-credentials exist
// THROUGH THE SYMLINK FARM (was: ~/.ssh empty, ~/.git-credentials
// dangling) and that RefreshFiles reports the applied rev.
func TestPiRefreshFiles_DeliversSSHKeyAndGitCredentials(t *testing.T) {
	withTestLogger(t)
	f := newPiFileDeliveryFixture(t)

	// pkg/secrets' fake-key precedent: a header-only literal (no END
	// marker) — the content is opaque bytes to the applier, and an
	// unterminated block never trips the secrets scanner's PEM rule.
	keyBytes := []byte("-----BEGIN OPENSSH PRIVATE KEY-----\n...fixture-key-material...\n")
	credsBytes := []byte("https://user:token@example.com")
	files := []spawnFileEntry{
		// The materializer's staging shapes: ModeSSHPrivateKey /
		// ModeGitCredential — both 0600 (pkg/agentd/secrets staging).
		{Path: filepath.Join(f.rtSSH, "id_ed25519"), Mode: 0o600, Content: keyBytes},
		{Path: f.rtGit, Mode: 0o600, Content: credsBytes},
	}
	srv := serveSpawnFiles(t, "pw", files, "7:mh-7:cafebabe")
	p := newSpawnFilesPuller(hostOf(t, srv), "pw")
	p.bound, p.attempt, p.retryGap = fastTiming()
	sup := newPiSupervisorWithFiles(t, f, p)
	proc := &piSupervisorProc{sup: sup}

	// The spawn-time pull — the boot pass (the core's AtBoot), every
	// child build (cfg.beforeSpawn — the core's BeforeChildSpawn), and
	// the socket's refresh_files (proc.RefreshFiles — the core's
	// OnResync) all ride the same one-pass files chain (#2226's
	// "uid-1000 file puller"). (design 0075 §4.3 adaptation,
	// intent-preserving: the pre-core single method became the core's
	// three entry points; this pin drives the child-build hook, the
	// socket path below drives OnResync — same assertions.)
	sup.deliveryCore.BeforeChildSpawn()

	st, err := os.Stat(filepath.Join(f.home, ".ssh", "id_ed25519"))
	require.NoError(t, err, "~/.ssh/id_ed25519 must exist after spawn (#2226: pre-fix it was never written)")
	assert.Equal(t, os.FileMode(0o600), st.Mode().Perm(), "the private-key mode contract")
	st, err = os.Stat(filepath.Join(f.home, ".git-credentials"))
	require.NoError(t, err, "~/.git-credentials target must exist after spawn (#2226: pre-fix the symlink dangled)")
	assert.Equal(t, os.FileMode(0o600), st.Mode().Perm(), "the git-credential mode contract")
	// Ownership by construction: the writing uid IS this process —
	// the OpenSSH secure-file property a uid-2000 writer could never
	// confer; no chown dance exists to assert.
	seen, err := os.ReadFile(filepath.Join(f.home, ".ssh", "id_ed25519"))
	require.NoError(t, err)
	assert.Equal(t, keyBytes, seen, "the delivered bytes are the staged canonical bytes")

	// The user-fragment home the ssh config Include line resolves
	// against exists from the first delivery on.
	st, err = os.Stat(filepath.Join(f.rtSSH, "config.d"))
	require.NoError(t, err, "the config.d user-fragment home materializes with the first delivery")
	assert.True(t, st.IsDir(), "config.d is a directory")

	// AC: RefreshFiles reports the pulled rev (never the silent empty
	// pair) — anchored served prefix + the terminal rev over what THIS
	// process applied.
	rev, reason := proc.RefreshFiles()
	require.Empty(t, reason, "a healthy delivery reports no degrade reason")
	assert.Equal(t, "7:mh-7:"+spawnFilesRev(files), rev,
		"anchored prefix from the served rev + self-computed terminal hash (I4)")

	stRep := proc.SpawnEnvState()
	assert.Equal(t, rev, stRep.FilesRev, "the status surface carries the same terminal rev")
	assert.False(t, stRep.Degraded, "the files family is not degraded")
	assert.Empty(t, stRep.FilesReason)
}

// TestPiRefreshFiles_RevocationHealsThroughTheSymlink pins the
// ledger-scoped reset on the pi side: an empty manifest (a credential
// unbind is absence, I12) removes exactly the delivered set — the
// dangling-symlink state is the HONEST post-revoke shape, while
// user-owned files in ~/.ssh survive untouched.
func TestPiRefreshFiles_RevocationHealsThroughTheSymlink(t *testing.T) {
	withTestLogger(t)
	f := newPiFileDeliveryFixture(t)
	files := []spawnFileEntry{
		{Path: filepath.Join(f.rtSSH, "id_ed25519"), Mode: 0o600, Content: []byte("key")},
		{Path: f.rtGit, Mode: 0o600, Content: []byte("https://u:p@h")},
	}
	// (design 0075 §4.3 adaptation, intent-preserving) The scripted
	// mux carries BOTH stages: one puller, the served manifest RESTAGES
	// between passes — the production shape the pre-core mid-flight
	// puller swap modeled (the platform re-staged the manifest; the
	// puller is the core's Config now and cannot be hot-swapped).
	served := &scriptedSpawnFiles{files: files, rev: "1:mh-1:aa"}
	srv := serveSpawnFilesScripted(t, "pw", served)
	p := newSpawnFilesPuller(hostOf(t, srv), "pw")
	p.bound, p.attempt, p.retryGap = fastTiming()
	sup := newPiSupervisorWithFiles(t, f, p)
	proc := &piSupervisorProc{sup: sup}

	// The pass rides the core's BeforeChildSpawn (the child-build
	// hook; the env family is unwired in this pin, so the hook IS the
	// files pull).
	sup.deliveryCore.BeforeChildSpawn()
	_, err := os.Stat(filepath.Join(f.home, ".ssh", "id_ed25519"))
	require.NoError(t, err, "delivered first")

	// A user-owned file in the same directory (known_hosts, a user
	// key) — the ledger must never touch it.
	userOwned := filepath.Join(f.rtSSH, "known_hosts")
	require.NoError(t, os.WriteFile(userOwned, []byte("host key\n"), 0o600))

	// The unbind: the empty manifest revokes the delivered set — the
	// mux restages (see the scripted-mux note above).
	served.restage([]spawnFileEntry{}, "2:mh-2:bb")

	rev, reason := proc.RefreshFiles()
	require.Empty(t, reason)
	assert.NotEqual(t, "", rev, "the empty set's terminal rev is the (anchored) empty hash, still reported")

	_, err = os.Stat(filepath.Join(f.home, ".ssh", "id_ed25519"))
	assert.True(t, os.IsNotExist(err), "the revoked key is gone (absence is the delete)")
	_, err = os.Stat(userOwned)
	require.NoError(t, err, "user-owned files in the delivery dirs survive the reset (ledger-scoped, #1165)")
	// ~/.git-credentials dangles again — honestly: the credential is
	// unbound. The symlink itself is init-fs property, untouched.
	_, err = os.Lstat(filepath.Join(f.home, ".git-credentials"))
	require.NoError(t, err, "the PVC-side symlink itself is never the supervisor's to touch")
}

// TestPiRefreshFiles_ReportsTypedDegradeNotSilentEmpty is the
// silent-degrade fix pin: a failed pull reports a TYPED reason code —
// never the pre-fix empty pair that made a dead file delivery
// indistinguishable from no contract on statusz.
func TestPiRefreshFiles_ReportsTypedDegradeNotSilentEmpty(t *testing.T) {
	withTestLogger(t)
	f := newPiFileDeliveryFixture(t)
	// Unreachable mux: the pull bound exhausts into the typed
	// spawn_files_unavailable (127.0.0.1:1 refuses in this sandbox).
	p := newSpawnFilesPuller("127.0.0.1:1", "pw")
	p.bound, p.attempt, p.retryGap = fastTiming()
	sup := newPiSupervisorWithFiles(t, f, p)
	proc := &piSupervisorProc{sup: sup}

	rev, reason := proc.RefreshFiles()
	assert.Empty(t, rev)
	assert.Equal(t, spawnFilesReasonUnavailable, reason,
		"the #2226 silent-degrade fix: a failed pull reports a typed reason, never the empty pair")

	stRep := proc.SpawnEnvState()
	assert.True(t, stRep.Degraded, "the degrade is visible on the status surface")
	assert.Equal(t, spawnFilesReasonUnavailable, stRep.FilesReason)
}

// TestPiRefreshFiles_NoCredentialIsTypedNotSilent pins the other
// degrade shape: a supervisor booted without the pull credential
// reports spawn_files_no_credential (the controller wiring bug
// state), not silence.
func TestPiRefreshFiles_NoCredentialIsTypedNotSilent(t *testing.T) {
	withTestLogger(t)
	f := newPiFileDeliveryFixture(t)
	p := newSpawnFilesPuller("127.0.0.1:1", "")
	p.bound, p.attempt, p.retryGap = fastTiming()
	sup := newPiSupervisorWithFiles(t, f, p)
	proc := &piSupervisorProc{sup: sup}

	rev, reason := proc.RefreshFiles()
	assert.Empty(t, rev)
	assert.Equal(t, spawnFilesReasonNoCredential, reason, "missing OPENCODE_SERVER_PASSWORD surfaces typed")
}

// TestPiChildSpawn_RunsBeforeSpawnHookEveryGeneration pins the
// "at pi child spawn" half of the fix: the file pull runs before EVERY
// child build — first generation, and again on the watchdog respawn
// (the preSpawn translation: boot delivery + self-heal per
// generation), against the real re-exec'd fixture child.
func TestPiChildSpawn_RunsBeforeSpawnHookEveryGeneration(t *testing.T) {
	withTestLogger(t)
	fixture := t.TempDir()
	cfg := piFakeBaseConfig(t, fixture)
	var calls atomic.Int32
	cfg.beforeSpawn = func() { calls.Add(1) }
	s := newSupervisedPiChild(cfg, zap.NewNop(), newPiStateAggregator(), func() string { return "sess-2226" })
	s.start()

	require.True(t, s.waitLive(), "the first generation must come up")
	require.EqualValues(t, 1, calls.Load(), "the file pull ran before the FIRST child build")

	// The watchdog respawn path: generation 2 re-runs the pull.
	s.requestRestart()
	require.Eventually(t, func() bool {
		return s.Generation() >= 2 && calls.Load() >= 2
	}, 15*time.Second, 50*time.Millisecond,
		"every child build re-runs the file pull (preSpawn parity)")

	s.stop(context.Background(), 5*time.Second)
}

// TestNewPiSupervisorFromEnv_WiresFileDelivery pins the construction
// seam: the env-built supervisor owns the spawn-files puller, the
// delivery config, and the spawn hook — and its control-socket surface
// already reports the honest state (typed degrade against the dead
// test-env mux, never the silent pair).
func TestNewPiSupervisorFromEnv_WiresFileDelivery(t *testing.T) {
	withTestLogger(t)
	t.Setenv(envPiImageVolume, "")
	t.Setenv(envPiBinary, piFakeBinary(t))
	t.Setenv(envPiSessionDir, t.TempDir())
	t.Setenv(envPiAgentDir, t.TempDir())
	t.Setenv(supervisorCredentialEnv, "pw")
	// Pin the pull at a dead address (the production default
	// 127.0.0.1:4097 is LIVE in a pod-side test run — this sandbox IS
	// one; the 401 answer would make the pin environment-dependent).
	t.Setenv(spawnEnvPullAddrEnvVar, "127.0.0.1:1")
	// Fasten the pull budgets: the default 2s bound would make the
	// dead-mux probe the slow half of the test.
	t.Setenv(spawnEnvPullBoundEnvVar, "150ms")
	t.Setenv(spawnEnvPullAttemptEnvVar, "100ms")

	sup, err := newPiSupervisorFromEnv(context.Background(), zap.NewNop())
	require.NoError(t, err)
	// (design 0075 §4.3 adaptation, intent-preserving) The puller and
	// the applier are the core's Config now — the wiring pin asserts
	// the embedding: the core exists and the hook is wired; that the
	// files family is LIVE is proven by the pass below (an unwired
	// family would no-op and report healthy — the typed degrade is the
	// wiring proof, not just the state). The roots-from-env resolution
	// stays pinned by spawn_files_apply_test.go's from-env family.
	require.NotNil(t, sup.deliveryCore, "the pi supervisor must embed a delivery core wired with the spawn-files family (#2226)")
	require.NotNil(t, sup.cfg.beforeSpawn, "every child build must run the file pull")

	rev, reason := (&piSupervisorProc{sup: sup}).RefreshFiles()
	assert.Empty(t, rev)
	assert.Equal(t, spawnFilesReasonUnavailable, reason,
		"no mux listens in the test env — the state is the TYPED degrade, not the pre-fix silence")
}
