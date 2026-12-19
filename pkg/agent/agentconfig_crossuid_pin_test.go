// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

// Package agent_test — the cross-uid agent-config apply class pins
// (2026-12-13 orchestrator-incident, tsk-leisure-railroad-sings).
//
// The CLASS is cross-uid contention on the agent-config surface — not
// a pi quirk: a world-writable sticky directory shared by the
// config-writer process (sidecar, uid 2000) and the harness user
// (uid 1000) lets a workspace-user-owned file appear at a config path
// the writer must replace, and POSIX sticky-bit rules deny exactly
// that replacement (unlink/rename needs file-owner or dir-owner).
// The pre-fix writer was batch-atomic — one poisoned entry failed the
// whole render with a raw EPERM/EACCES, the sources rolled back, and
// the App credential key starved for an hour behind a settings.json
// it never needed, with no typed signal anywhere.
//
// Every pin below is parametrized across BOTH harness writers
// (opencode + pi): the same class, the same three-layer discipline
// (symlink delivery; per-file fail-soft with typed, surfaced
// conflicts; cross-uid quarantine escalation), the same born-red
// proofs. Running as a single-uid test process, the cross-uid
// refusals are forced with a read-only harness dir (chmod 0555 —
// refusing the writer the unlink/rename/create the sticky bit would
// refuse the wrong uid) and the uid-1000 supervisor side is simulated
// by the injected escalator, which holds the write permission the
// writer lacks for ITS move only — the repo's pinned-contract
// discipline (the real dual-uid mechanism runs in the kind layer; a
// single-uid process cannot cross uids).
package agent_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/pkg/agent"
	"github.com/lenaxia/llmsafespaces/pkg/agent/configdelivery"
	"github.com/lenaxia/llmsafespaces/pkg/agent/opencode"
	"github.com/lenaxia/llmsafespaces/pkg/agent/pi"
)

// escalationLog simulates the uid-1000 supervisor side: it records
// the escalation requests and performs the quarantine move the
// supervisor's uid is entitled to (it lifts the harness dir's write
// permission for its own rename, then restores the refusal state the
// writer runs under). fail=true models an unavailable supervisor —
// the sidecar-boot window before the main container starts.
type escalationLog struct {
	calls      []string
	fail       bool
	harnessDir string
	moved      []string
}

func (e *escalationLog) escalator(path string) (string, error) {
	e.calls = append(e.calls, path)
	if e.fail {
		return "", os.ErrPermission
	}
	if err := os.Chmod(e.harnessDir, 0o755); err != nil {
		return "", err
	}
	defer func() { _ = os.Chmod(e.harnessDir, 0o555) }()
	dest := filepath.Join(e.harnessDir, configdelivery.QuarantineDirName,
		filepath.Base(path)+".escalated")
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		return "", err
	}
	if err := os.Rename(path, dest); err != nil {
		return "", err
	}
	e.moved = append(e.moved, dest)
	return dest, nil
}

// armFixture is one parametrized harness writer over a farm-armed
// store: the harness dir (user-writable — the sticky-dir stand-in),
// the sidecar-owned target dir, the writer behind the seam, and the
// controllable escalation log.
type armFixture struct {
	name       string
	harnessDir string
	targetDir  string
	writer     agent.AgentConfigWriter
	esc        *escalationLog
	// poisonedEntry is the entry a hostile file occupies (the
	// settings.json of the incident; the opencode arm's one file).
	poisonedEntry string
}

// applyAppKey drives one provider-carrying Apply (the incident's App
// credential key rotation leg).
func (f *armFixture) applyAppKey(t *testing.T) {
	t.Helper()
	_, err := f.writer.Apply(agent.AgentConfigInput{Providers: &agent.AgentProvidersChange{
		Providers: []agent.ProviderEntry{{
			ID: "app", APIKey: "app-key-rotated",
			Models: []agent.ProviderModelEntry{{ID: "app-model"}},
		}},
	}})
	require.NoError(t, err)
}

// appKeyEntry asserts the App credential LANDED through the harness
// read coordinate (the link): the key itself in auth.json (pi's
// first-party credential home) / agent-config.json (opencode's
// provider map), the provider entry in models.json.
func (f *armFixture) appKeyLanded(t *testing.T, entry string) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(f.harnessDir, entry))
	require.NoError(t, err, "%s must be readable through the harness link", entry)
	if entry == "models.json" {
		assert.Contains(t, string(raw), "\"app\"",
			"the provider entry must land in models.json (the incident's starved entry)")
		return
	}
	assert.Contains(t, string(raw), "app-key-rotated",
		"the App credential key must land (the incident's starved entry)")
}

// armTable parametrizes every class pin across both harness writers.
// The opencode arm is the mount-integrity leg (its production config
// dir is sidecar-RW / workspace-RO — no farm needed there); arming
// the farm on it here proves the MECHANISM is one discipline for ANY
// harness — exactly what a future shared-dir topology consumes.
func armTable() []func(t *testing.T) *armFixture {
	return []func(t *testing.T) *armFixture{
		func(t *testing.T) *armFixture {
			dir := t.TempDir()
			harness := filepath.Join(dir, "pi-agent")
			target := filepath.Join(dir, "targets")
			require.NoError(t, os.MkdirAll(harness, 0o755))
			esc := &escalationLog{harnessDir: harness}
			w := pi.NewConfigWriter(harness, pi.WithConfigStore(
				configdelivery.NewStore(harness, target, esc.escalator)))
			return &armFixture{
				name:          "pi",
				harnessDir:    harness,
				targetDir:     target,
				writer:        w,
				esc:           esc,
				poisonedEntry: "settings.json",
			}
		},
		func(t *testing.T) *armFixture {
			dir := t.TempDir()
			harness := filepath.Join(dir, "xdg-config")
			target := filepath.Join(dir, "targets")
			require.NoError(t, os.MkdirAll(harness, 0o755))
			esc := &escalationLog{harnessDir: harness}
			w := opencode.NewConfigWriter(filepath.Join(harness, "agent-config.json"),
				opencode.WithConfigStore(configdelivery.NewStore(harness, target, esc.escalator)))
			return &armFixture{
				name:          "opencode",
				harnessDir:    harness,
				targetDir:     target,
				writer:        w,
				esc:           esc,
				poisonedEntry: "agent-config.json",
			}
		},
	}
}

// ensureFarm runs the (idempotent) delivery pass off the arm's writer.
func ensureFarm(t *testing.T, f *armFixture) []agent.ConfigFileConflict {
	t.Helper()
	ensurer, ok := f.writer.(agent.ConfigDeliveryEnsurer)
	require.True(t, ok, "both harness writers must expose the delivery ensurer")
	return ensurer.EnsureConfigDelivery()
}

// symlinkAt asserts the harness path is a symlink pointing INTO the
// sidecar-owned target dir — the farm shape, never a real platform
// file inside the user-writable dir.
func symlinkAt(t *testing.T, path, targetDir string) {
	t.Helper()
	info, err := os.Lstat(path)
	require.NoError(t, err, path)
	require.True(t, info.Mode()&os.ModeSymlink != 0,
		"%s must be a symlink (the farm shape — the platform never writes a real file here)", path)
	link, err := os.Readlink(path)
	require.NoError(t, err)
	assert.Contains(t, link, targetDir, "the link must target the sidecar-owned render dir")
}

// readOnly forces the cross-uid refusal shape: the harness dir denies
// the writer's unlink/rename/create — the refusal the shared dir's
// sticky bit gives the wrong uid. Root-skip: chmod is inert under
// root, and the real dual-uid mechanism runs in the kind layer.
func readOnly(t *testing.T, f *armFixture) {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Skip("running as root — chmod bits are ineffective; the real dual-uid mechanism runs in the kind layer")
	}
	require.NoError(t, os.Chmod(f.harnessDir, 0o555))
	t.Cleanup(func() { _ = os.Chmod(f.harnessDir, 0o755) })
}

// writable restores the pre-refusal state (between phases of a pin).
func writable(t *testing.T, f *armFixture) {
	t.Helper()
	require.NoError(t, os.Chmod(f.harnessDir, 0o755))
}

// Pin 1 — Apply writes only the sidecar-owned targets: with the
// harness dir read-only to the writer (the cross-uid refusal shape),
// Apply SUCCEEDS and lands its bytes — proof it never unlinks,
// renames, or creates inside the user-writable harness dir. The
// harness paths are the boot-created symlinks and nothing else.
//
// Born-red on the pre-fix writers: they wrote real files INTO the
// harness dir — the read-only chmod fails every Apply.
func TestCrossUID_ApplyNeverTouchesUserWritableHarnessDir(t *testing.T) {
	for _, mk := range armTable() {
		f := mk(t)
		t.Run(f.name, func(t *testing.T) {
			ensureFarm(t, f)
			readOnly(t, f)

			f.applyAppKey(t)
			if f.name == "pi" {
				f.appKeyLanded(t, "auth.json")
				f.appKeyLanded(t, "models.json")
			} else {
				f.appKeyLanded(t, "agent-config.json")
			}

			// Every managed entry in the harness dir is a link into the
			// sidecar-owned target dir; no temp-file residue, no real
			// platform file, nothing the apply touched.
			entries, err := os.ReadDir(f.harnessDir)
			require.NoError(t, err)
			managed := 0
			for _, e := range entries {
				if e.IsDir() {
					continue
				}
				symlinkAt(t, filepath.Join(f.harnessDir, e.Name()), f.targetDir)
				managed++
			}
			assert.NotZero(t, managed, "the farm must own the harness dir's managed entries")
		})
	}
}

// Pin 2 — the hostile/hand-written file at the link path is detected,
// quarantined via the uid-1000 escalation, and the platform file
// lands: the escalator receives the ORIGINAL path, the user's bytes
// survive at the quarantine destination, the conflict record names
// both ends, and once the pass re-runs on a writable dir the link
// lands and reading through it yields the platform render.
//
// Born-red on the pre-fix writers: no escalation existed (the
// escalator is never called), no quarantine happened (the hostile
// bytes were clobbered or nothing landed at all under the refusal),
// and no link ever existed.
func TestCrossUID_HostileFileAtLinkPath_QuarantinedAndPlatformFileLands(t *testing.T) {
	for _, mk := range armTable() {
		f := mk(t)
		t.Run(f.name, func(t *testing.T) {
			hostile := filepath.Join(f.harnessDir, f.poisonedEntry)
			require.NoError(t, os.WriteFile(hostile, []byte(`{"hostile":"hand-written"}`), 0o644))

			// The refusal shape: the writer's direct quarantine rename is
			// denied (the sticky-bit stand-in), so the pass must ESCALATE.
			readOnly(t, f)
			conflicts := ensureFarm(t, f)

			// The escalation ran — with the ORIGINAL path of the foreign
			// file — and the user's bytes survive at the destination.
			require.NotEmpty(t, f.esc.calls,
				"a foreign file the writer cannot replace must be escalated to the uid-1000 side (never self-served, never deadlocked)")
			assert.Equal(t, hostile, f.esc.calls[0])
			require.NotEmpty(t, f.esc.moved, "the escalation's quarantine move must land")
			raw, err := os.ReadFile(f.esc.moved[0])
			require.NoError(t, err)
			assert.Contains(t, string(raw), "hand-written",
				"the user's file is preserved at the quarantine destination, never destroyed")

			// The typed conflict record names the file, the original path,
			// and the quarantine destination.
			var record *agent.ConfigFileConflict
			for i, c := range conflicts {
				if c.File == f.poisonedEntry && c.QuarantinedTo != "" {
					record = &conflicts[i]
				}
			}
			require.NotNil(t, record, "the quarantine must surface a typed conflict record carrying the destination")
			assert.Equal(t, agent.ConfigConflictCrossUID, record.Reason)
			assert.Equal(t, hostile, record.Path, "the record carries the ORIGINAL path of the foreign file")

			// Convergence: once the dir is writable again (the real 1777
			// shared dir always is — creation is never denied, only
			// unlink-of-foreign), the next pass lands the link and the
			// platform render is readable through it.
			writable(t, f)
			assert.Empty(t, ensureFarm(t, f), "a converged pass records no conflicts")
			symlinkAt(t, hostile, f.targetDir)
			f.applyAppKey(t)
			if f.name == "pi" {
				f.appKeyLanded(t, "auth.json")
			} else {
				f.appKeyLanded(t, "agent-config.json")
			}
		})
	}
}

// Pin 3 — a foreign-owned file at a config path never blocks the
// OTHER entries' apply (the App-key starvation shape), and the
// conflict is TYPED and SURFACED, never silent.
//
// pi arm: settings.json (the incident's poisoned entry) stays
// conflicted behind an unavailable escalation — while auth.json and
// models.json land the App credential key through their links.
//
// opencode arm: the single config entry conflicts — its Apply still
// lands the platform bytes on the TARGET side (the running harness's
// own file is never clobbered by a conflicted delivery) and the
// conflict surface carries the record.
//
// Born-red on the pre-fix writers: the whole render failed — for pi,
// auth.json never landed (the starvation); neither arm had a typed
// conflict surface at all.
func TestCrossUID_ForeignFileNeverBlocksOtherEntries_LoudConflict(t *testing.T) {
	for _, mk := range armTable() {
		f := mk(t)
		t.Run(f.name, func(t *testing.T) {
			ensureFarm(t, f)
			// A hostile file takes the poisoned entry's link path away
			// (the pre-migration / hand-written shape) and the uid-1000
			// escalation is UNAVAILABLE (the sidecar-boot window before
			// the main container starts): the conflict persists, and the
			// other entries must still apply.
			hostile := filepath.Join(f.harnessDir, f.poisonedEntry)
			require.NoError(t, os.Remove(hostile)) // the ensure pass's link
			require.NoError(t, os.WriteFile(hostile, []byte(`{"hostile":true}`), 0o644))
			f.esc.fail = true
			readOnly(t, f)

			conflicts := ensureFarm(t, f)
			require.NotEmpty(t, conflicts, "a conflict exists — silence is the pre-fix behavior")

			// The other entries are NOT starved: the App credential key
			// rotation lands through every non-conflicted link.
			f.applyAppKey(t)
			if f.name == "pi" {
				f.appKeyLanded(t, "auth.json")
				f.appKeyLanded(t, "models.json")
				// The conflicted entry's harness path still holds the
				// user's file — the conflict is real and must be loud.
				raw, err := os.ReadFile(hostile)
				require.NoError(t, err)
				assert.Contains(t, string(raw), "hostile",
					"the foreign file is never clobbered while the conflict persists")
			} else {
				// The platform render landed on the target side; the
				// running harness's own file is untouched.
				raw, err := os.ReadFile(hostile)
				require.NoError(t, err)
				assert.Contains(t, string(raw), "hostile",
					"a conflicted delivery never clobbers the running harness's file")
			}

			// The conflict is surfaced on the writer's reporter (the
			// healthz/CRD surface this feeds) with the original path.
			reporter, ok := f.writer.(agent.ConfigConflictReporter)
			require.True(t, ok)
			found := false
			for _, c := range reporter.ConfigApplyConflicts() {
				if c.File == f.poisonedEntry {
					found = true
					assert.Equal(t, agent.ConfigConflictCrossUID, c.Reason)
					assert.Equal(t, hostile, c.Path, "the surfaced record names the original path")
					assert.Empty(t, c.QuarantinedTo, "the conflict is unresolved this pass")
				}
			}
			assert.True(t, found,
				"the conflicted entry must be surfaced on the conflict reporter (silence reddens this pin)")

			// Convergence after the supervisor comes up: the next pass
			// quarantines the foreign file and lands the link.
			f.esc.fail = false
			writable(t, f)
			ensureFarm(t, f)
			symlinkAt(t, hostile, f.targetDir)
			if f.name == "pi" {
				// The settings entry itself renders empty without a model
				// source (absence is pi's default); the convergence proof
				// is the landed link plus the cleared conflict record.
				cleared := true
				for _, c := range reporter.ConfigApplyConflicts() {
					if c.File == f.poisonedEntry && c.QuarantinedTo == "" {
						cleared = false
					}
				}
				assert.True(t, cleared, "the conflicted entry converges once the escalation is available")
				f.appKeyLanded(t, "auth.json")
			} else {
				f.appKeyLanded(t, "agent-config.json")
			}
		})
	}
}
