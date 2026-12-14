// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

// agentconfig_crossuid_batch_test.go — the batch-pipeline and surface
// pins of the cross-uid agent-config apply class (2026-12-13
// orchestrator-incident, tsk-leisure-railroad-sings), parametrized
// across BOTH harness writers.
//
// The incident: one poisoned file (a uid-1000 settings.json in the
// shared sticky /pi-agent dir) failed the ENTIRE secrets batch apply —
// the App credential key rotation could not materialize for an hour
// while the resync loop burned on a raw EPERM. These pins hold the
// batch-level half of the fix: the other entries apply, the conflict
// is TYPED in the response, healthz carries the warning line + the
// structured field the controller mirrors, and the control-socket
// quarantine escalation lands the uid-1000 supervisor side's move.

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/pkg/agent"
	"github.com/lenaxia/llmsafespaces/pkg/agent/configdelivery"
	"github.com/lenaxia/llmsafespaces/pkg/agent/opencode"
	"github.com/lenaxia/llmsafespaces/pkg/agent/pi"
	"github.com/lenaxia/llmsafespaces/pkg/agentd"
)

// crossUIDBatchArm is one harness writer's pipeline shape: the writer
// (farm-armed over a temp harness dir with a CONTROLLABLE escalation),
// the poisoned entry a hostile file occupies, and how the App
// credential key's landing is asserted.
type crossUIDBatchArm struct {
	name          string
	harnessDir    string
	writer        agent.AgentConfigWriter
	poisonedEntry string
	// appKeyFile is the file the App credential lands in (read through
	// the harness link) — "" when the single-entry arm's file IS the
	// poisoned one (its landing assertion is the hostile-file-survives
	// one instead).
	appKeyFile string
}

func crossUIDBatchTable() []func(t *testing.T) *crossUIDBatchArm {
	return []func(t *testing.T) *crossUIDBatchArm{crossUIDPiArm, crossUIDOpencodeArm}
}

// crossUIDPiArm builds the pi arm: the farm-armed pi writer whose
// escalation is UNAVAILABLE (the sidecar-boot window — the supervisor
// has not started), so the conflict persists and must be loud.
func crossUIDPiArm(t *testing.T) *crossUIDBatchArm {
	t.Helper()
	dir := t.TempDir()
	harness := filepath.Join(dir, "pi-agent")
	target := filepath.Join(dir, "targets")
	require.NoError(t, os.MkdirAll(harness, 0o755))
	w := pi.NewConfigWriter(harness, pi.WithConfigStore(
		configdelivery.NewStore(harness, target, func(string) (string, error) {
			return "", os.ErrPermission
		})))
	return &crossUIDBatchArm{
		name: "pi", harnessDir: harness, writer: w,
		poisonedEntry: "settings.json", appKeyFile: "auth.json",
	}
}

// crossUIDOpencodeArm builds the opencode arm: the same farm-armed
// discipline over its single config entry.
func crossUIDOpencodeArm(t *testing.T) *crossUIDBatchArm {
	t.Helper()
	dir := t.TempDir()
	harness := filepath.Join(dir, "xdg-config")
	target := filepath.Join(dir, "targets")
	require.NoError(t, os.MkdirAll(harness, 0o755))
	w := opencode.NewConfigWriter(filepath.Join(harness, "agent-config.json"),
		opencode.WithConfigStore(configdelivery.NewStore(harness, target, func(string) (string, error) {
			return "", os.ErrPermission
		})))
	return &crossUIDBatchArm{
		name: "opencode", harnessDir: harness, writer: w,
		poisonedEntry: "agent-config.json", appKeyFile: "",
	}
}

// armBatch constructs one arm over a materializeConfig, planting the
// hostile file at the poisoned entry's harness path (the
// pre-migration / hand-written shape).
func armBatch(t *testing.T, arm *crossUIDBatchArm, cfg materializeConfig) {
	t.Helper()
	// The boot pass lands the links while the dir is writable; then a
	// hostile file takes the poisoned entry's path (the pre-migration /
	// hand-written shape) and the CROSS-UID REFUSAL is forced (the
	// read-only stand-in for the sticky-bit denial): the writer cannot
	// self-serve the quarantine, the escalation is unavailable, and the
	// conflict persists loud for the pipeline pins below.
	require.Empty(t, ensureFarm(t, arm))
	hostile := filepath.Join(arm.harnessDir, arm.poisonedEntry)
	require.NoError(t, os.Remove(hostile))
	require.NoError(t, os.WriteFile(hostile, []byte(`{"hostile":true}`), 0o644))
	if os.Geteuid() == 0 {
		t.Skip("running as root — chmod bits are ineffective; the real dual-uid mechanism runs in the kind layer")
	}
	require.NoError(t, os.Chmod(arm.harnessDir, 0o555))
	t.Cleanup(func() { _ = os.Chmod(arm.harnessDir, 0o755) })
	ensurer, ok := arm.writer.(agent.ConfigDeliveryEnsurer)
	require.True(t, ok)
	ensureConflicts := ensurer.EnsureConfigDelivery()
	require.NotEmpty(t, ensureConflicts)
	for _, c := range ensureConflicts {
		require.Empty(t, c.QuarantinedTo, "the conflict must persist unresolved (no working escalation)")
	}
}

func ensureFarm(t *testing.T, arm *crossUIDBatchArm) []agent.ConfigFileConflict {
	t.Helper()
	ensurer, ok := arm.writer.(agent.ConfigDeliveryEnsurer)
	require.True(t, ok)
	return ensurer.EnsureConfigDelivery()
}

// TestCrossUIDBatch_AppKeyStarvation: the App-key starvation shape.
// One poisoned entry (the incident's settings.json / the single config
// file) must NEVER block the other entries' apply: the env secret
// lands in secrets-env, and on the pi arm the App credential key
// lands in auth.json through its link — while the response is a TYPED
// partial failure carrying the structured conflicts array (never a
// bare 500 string).
//
// Born-red on the pre-fix pipeline: the writer Apply failure 500'd
// the batch with nothing typed, and the pi writer's whole-render
// rollback left auth.json absent — the starvation.
func TestCrossUIDBatch_AppKeyStarvation(t *testing.T) {
	withTestLogger(t)
	for _, mk := range crossUIDBatchTable() {
		arm := mk(t)
		t.Run(arm.name, func(t *testing.T) {
			dir := t.TempDir()
			envPath := filepath.Join(dir, "secrets-env")
			cfg := materializeConfig{
				home:            dir,
				secretsBaseDir:  filepath.Join(dir, "secrets"),
				sshDir:          filepath.Join(dir, "ssh"),
				agentConfigPath: filepath.Join(dir, "agent-config.json"),
				secretsEnvPath:  envPath,
				gitCredsPath:    filepath.Join(dir, "git-credentials"),
				stagingDir:      filepath.Join(dir, "staged"),
			}
			armBatch(t, arm, cfg)

			// The batch: an env secret (the other entry whose delivery
			// must hold) + the App credential key rotation (the incident's
			// starved llm-provider entry).
			body := `[` +
				`{"type":"env-secret","name":"e","metadata":{"var_name":"APP_TOKEN"},"plaintext":"delivered"},` +
				`{"type":"llm-provider","name":"app","plaintext":"{\"kind\":\"openai\",\"slug\":\"app\",\"apiKey\":\"app-key-rotated\"}"}` +
				`]`
			req := httptest.NewRequest(http.MethodPost, "/v1/apply-batch", strings.NewReader(body))
			req.Header.Set("Authorization", "Basic "+basicAuth("test-pw"))
			rec := httptest.NewRecorder()
			applyBatchHandler(cfg, applySecretsDeps{
				OpencodePassword:  "test-pw",
				AgentConfigWriter: arm.writer,
			})(rec, req)

			// Typed partial failure: a 500 (the loud, retried doctrine —
			// same as the materialize partial) whose body carries the
			// STRUCTURED conflict set.
			require.Equal(t, http.StatusInternalServerError, rec.Code,
				"a conflicted agent-config entry is a loud partial failure")
			var resp struct {
				Status    string                        `json:"status"`
				Conflicts []agent.ConfigFileConflict    `json:"conflicts"`
				Results   []secretsMaterializeEntryView `json:"results"`
			}
			require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
			require.NotEmpty(t, resp.Conflicts,
				"the response must carry the typed conflicts array (a bare error string is the pre-fix silence)")
			found := false
			for _, c := range resp.Conflicts {
				if c.File == arm.poisonedEntry {
					found = true
					assert.Equal(t, agent.ConfigConflictCrossUID, c.Reason)
					assert.Equal(t, filepath.Join(arm.harnessDir, arm.poisonedEntry), c.Path,
						"the surfaced conflict names the ORIGINAL path")
				}
			}
			assert.True(t, found, "the poisoned entry must be in the surfaced conflict set")

			// The OTHER entries applied: the env secret landed.
			raw, err := os.ReadFile(envPath)
			require.NoError(t, err, "the env secret's delivery must hold")
			assert.Contains(t, string(raw), "APP_TOKEN='delivered'",
				"a conflicted agent-config entry never blocks the other entries' apply")

			// The App credential key itself: on the pi arm it landed in
			// auth.json through its link (the incident's starved entry —
			// THE pin); on the single-entry opencode arm the poisoned
			// file survives untouched (the running harness's own state,
			// converged by the escalation on a later pass).
			if arm.appKeyFile != "" {
				auth, err := os.ReadFile(filepath.Join(arm.harnessDir, arm.appKeyFile))
				require.NoError(t, err)
				assert.Contains(t, string(auth), "app-key-rotated",
					"the App credential key rotation must materialize (the incident's starved entry)")
			} else {
				hostile, err := os.ReadFile(filepath.Join(arm.harnessDir, arm.poisonedEntry))
				require.NoError(t, err)
				assert.Contains(t, string(hostile), "hostile",
					"a conflicted delivery never clobbers the running harness's file")
			}
		})
	}
}

// TestCrossUIDBatch_HealthzWarningLineAndField: whenever a conflict
// exists, healthz answers with BOTH a warning line (relayed by the
// controller into the AgentHealthy condition message the user sees)
// and the structured configConflicts field (mirrored into the
// Workspace's SecretsDelivery CRD surface). Silence is the pre-fix
// behavior and reddens this pin.
func TestCrossUIDBatch_HealthzWarningLineAndField(t *testing.T) {
	withTestLogger(t)
	for _, mk := range crossUIDBatchTable() {
		arm := mk(t)
		t.Run(arm.name, func(t *testing.T) {
			dir := t.TempDir()
			cfg := materializeConfig{
				home:            dir,
				secretsBaseDir:  filepath.Join(dir, "secrets"),
				sshDir:          filepath.Join(dir, "ssh"),
				agentConfigPath: filepath.Join(dir, "agent-config.json"),
				secretsEnvPath:  filepath.Join(dir, "secrets-env"),
				gitCredsPath:    filepath.Join(dir, "git-credentials"),
				stagingDir:      filepath.Join(dir, "staged"),
			}
			armBatch(t, arm, cfg)

			rec := httptest.NewRecorder()
			healthzRoute(serverDeps{
				startedAt:         time.Now(),
				agentConfigWriter: arm.writer,
				pendingApply:      newPendingApplyTracker(),
			}).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/v1/healthz", nil))
			require.Equal(t, http.StatusOK, rec.Code)

			var resp agentd.HealthzResponse
			require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
			require.NotEmpty(t, resp.ConfigConflicts,
				"a live conflict must surface on the healthz configConflicts field")
			c := resp.ConfigConflicts[0]
			assert.Equal(t, arm.poisonedEntry, c.File)
			assert.Equal(t, filepath.Join(arm.harnessDir, arm.poisonedEntry), c.Path)
			assert.Equal(t, string(agent.ConfigConflictCrossUID), c.Reason)
			assert.True(t, resp.Healthy,
				"a config conflict is observability, never a liveness flip (the retry path must survive)")

			// The warning line: names the file, the original path, and the
			// reason — the line the controller relays into the condition
			// message.
			warned := false
			for _, w := range resp.Warnings {
				if strings.Contains(w, "agent-config conflict") &&
					strings.Contains(w, arm.poisonedEntry) &&
					strings.Contains(w, arm.harnessDir) {
					warned = true
				}
			}
			assert.True(t, warned,
				"a live conflict must render a healthz warning line naming the file and path (silence reddens this pin)")
		})
	}
}

// secretsMaterializeEntryView is the results array's decode shape.
type secretsMaterializeEntryView struct {
	Name    string `json:"name"`
	Outcome string `json:"outcome"`
	Reason  string `json:"reason,omitempty"`
}

// TestQuarantineForeignFile_SupervisorSide: the uid-1000 side's move —
// the foreign file is renamed into the harness dir's
// .agentd-quarantine subtree (one atomic rename, ownership and bytes
// preserved, collision-safe name); a symlink is moved AS a link (the
// replaceSymlink discipline — never followed).
func TestQuarantineForeignFile_SupervisorSide(t *testing.T) {
	dir := t.TempDir()
	foreign := filepath.Join(dir, "settings.json")
	require.NoError(t, os.WriteFile(foreign, []byte(`{"user":true}`), 0o640))

	dest, err := quarantineForeignFile(foreign)
	require.NoError(t, err)
	assert.Contains(t, dest, configdelivery.QuarantineDirName)
	assert.True(t, strings.HasPrefix(filepath.Base(dest), "settings.json."),
		"the quarantine name derives from the original (the user can find it)")
	raw, err := os.ReadFile(dest)
	require.NoError(t, err)
	assert.Contains(t, string(raw), "user", "the user's bytes survive the quarantine")
	_, err = os.Lstat(foreign)
	assert.True(t, os.IsNotExist(err), "the original path is freed for the platform file")

	// A second quarantine of a fresh file at the same path never
	// collides with the first.
	require.NoError(t, os.WriteFile(foreign, []byte(`{"user2":true}`), 0o640))
	dest2, err := quarantineForeignFile(foreign)
	require.NoError(t, err)
	assert.NotEqual(t, dest, dest2, "collision-safe names")

	// A symlink is quarantined AS a link.
	link := filepath.Join(dir, "mcp.json")
	require.NoError(t, os.Symlink("/etc/hostname", link))
	dest3, err := quarantineForeignFile(link)
	require.NoError(t, err)
	info, err := os.Lstat(dest3)
	require.NoError(t, err)
	assert.True(t, info.Mode()&os.ModeSymlink != 0, "a hijacked symlink moves as a link, never followed")
}

// TestQuarantineForeignFile_UnwritablePreExistingQdir: a quarantine
// dir that predates the group-write admission (an older sidecar's
// 0750, or any owner-unwritable variant) must not wedge the
// escalation — the supervisor body heals the dir it owns (chmod 0770)
// and lands the move. Born-red: pre-fix the rename into the unwritable
// dir fails EACCES on every pass and the cross-uid conflict never
// converges (the review's two-uid sim: a sidecar-created 0750 qdir
// denies the uid-1000 supervisor's rename forever).
func TestQuarantineForeignFile_UnwritablePreExistingQdir(t *testing.T) {
	dir := t.TempDir()
	foreign := filepath.Join(dir, "settings.json")
	require.NoError(t, os.WriteFile(foreign, []byte(`{"user":true}`), 0o640))
	qdir := filepath.Join(dir, configdelivery.QuarantineDirName)
	require.NoError(t, os.Mkdir(qdir, 0o550))

	dest, err := quarantineForeignFile(foreign)
	require.NoError(t, err, "the escalation heals an unwritable qdir it owns and lands the move")
	raw, err := os.ReadFile(dest)
	require.NoError(t, err)
	assert.Contains(t, string(raw), "user", "the user's bytes survive")
	info, err := os.Stat(qdir)
	require.NoError(t, err)
	assert.NotZero(t, info.Mode().Perm()&0o020,
		"the healed qdir admits the shared gid's writers (0770)")
	assert.Zero(t, info.Mode().Perm()&0o007, "never world-accessible")
}

// TestQuarantineForeignFile_PlantedQdirSymlink_Refused: the supervisor
// twin of the store's planted-qdir pin — a symlink planted at the
// quarantine coordinate (aimed at a platform-owned dir) is REFUSED,
// never followed: no chmod through the link, no bytes land inside the
// planted target, the foreign file stays at its path.
func TestQuarantineForeignFile_PlantedQdirSymlink_Refused(t *testing.T) {
	dir := t.TempDir()
	victim := filepath.Join(dir, "victim-target")
	require.NoError(t, os.MkdirAll(victim, 0o750))
	require.NoError(t, os.Chmod(victim, 0o750))
	require.NoError(t, os.Symlink(victim, filepath.Join(dir, configdelivery.QuarantineDirName)))
	foreign := filepath.Join(dir, "settings.json")
	require.NoError(t, os.WriteFile(foreign, []byte(`{"user":true}`), 0o640))

	_, err := quarantineForeignFile(foreign)
	require.Error(t, err, "a planted qdir symlink is refused, never followed")
	info, err := os.Lstat(victim)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o750), info.Mode().Perm(),
		"the planted target's mode is untouched — the chmod never follows the link")
	landed, err := os.ReadDir(victim)
	require.NoError(t, err)
	assert.Empty(t, landed, "no bytes land inside the planted target")
	_, err = os.Lstat(foreign)
	assert.NoError(t, err, "the foreign file stays at its path")
}

// TestControlSocket_AgentConfigQuarantine_Method: the control-socket
// method round-trips the escalation: the uid-1000 supervisor side
// answers the call by moving the foreign file and returning the
// destination; a supervisor that predates the capability answers the
// typed method_unknown (the mixed-fleet semantics — the writer
// records the conflict and retries).
func TestControlSocket_AgentConfigQuarantine_Method(t *testing.T) {
	withTestLogger(t)
	dir := t.TempDir()
	foreign := filepath.Join(dir, "settings.json")
	require.NoError(t, os.WriteFile(foreign, []byte(`{"user":true}`), 0o640))

	// The opencode supervisor arm's proc (managedProcAdapter).
	p := newGateTestProcess(t)
	a := &managedProcAdapter{p: p, pullCtx: context.Background()}
	srv, err := newSupervisorControlServer("127.0.0.1:0", a, uploadApplyEngineFromEnv())
	require.NoError(t, err)
	t.Cleanup(func() { _ = srv.close() })
	go srv.serve()

	cc := newControlClient(srv.addr())
	dest, err := cc.QuarantineAgentConfig(context.Background(), foreign)
	require.NoError(t, err, "the escalation round-trips over the control socket")
	assert.FileExists(t, dest, "the foreign file landed at the quarantine destination")
	assert.True(t, strings.Contains(dest, configdelivery.QuarantineDirName))
	_, statErr := os.Lstat(foreign)
	assert.True(t, os.IsNotExist(statErr), "the original path is freed")

	// Mixed fleet: a proc that predates the capability answers
	// method_unknown (typed), never a hang or an internal error.
	srv2, err := newControlSocketServer("127.0.0.1:0", &gateNonCapableProc{})
	require.NoError(t, err)
	t.Cleanup(func() { _ = srv2.close() })
	go srv2.serve()
	cc2 := newControlClient(srv2.addr())
	_, err = cc2.QuarantineAgentConfig(context.Background(), foreign)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "method_unknown",
		"an older supervisor answers the typed method_unknown — the conflict is retried, never wedged")
}

// gateNonCapableProc is a supervisedProcIface WITHOUT the quarantine
// capability (the pre-method supervisor binary shape).
type gateNonCapableProc struct{}

func (g *gateNonCapableProc) Restart(string, int) (bool, bool) { return false, false }
func (g *gateNonCapableProc) State() (int, string, int, time.Time) {
	return 1, "running", 0, time.Time{}
}
func (g *gateNonCapableProc) SetSpawnEnv(map[string]string)      {}
func (g *gateNonCapableProc) SpawnEnvState() spawnEnvStateReport { return spawnEnvStateReport{} }
func (g *gateNonCapableProc) RefreshFiles() (string, string)     { return "", "" }
