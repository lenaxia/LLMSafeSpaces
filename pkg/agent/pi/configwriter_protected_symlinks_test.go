// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package pi

// configwriter_protected_symlinks_test.go — tsk-scenic-factory-loses:
// the 0.44.80 pi canary (57d76dfa) reported statusz `config` NOT
// routed — "torn render: auth.json mcp.json models.json settings.json"
// — while every target's sha256 matched the render manifest. /pi-agent
// is the world-writable sticky emptyDir (drwxrwsrwt 0:1000) and its
// entries are symlinks OWNED BY THE UID-1000 SUPERVISOR (#2348); with
// fs.protected_symlinks=1 the kernel refuses the uid-2000 sidecar the
// follow (EACCES), so ConfigLandedWhereRead's read through the link
// failed for every written file. The fix verifies the link's SHAPE
// (Lstat/Readlink — never followed) and hashes the TARGET.

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/pkg/agent/configdelivery"
)

// emulateProtectedSymlinks makes landedReadFile refuse any read whose
// path is a symlink inside harness — the kernel's answer to a uid that
// owns neither the link nor the sticky world-writable dir.
func emulateProtectedSymlinks(t *testing.T, harness string) {
	t.Helper()
	orig := landedReadFile
	landedReadFile = func(name string) ([]byte, error) {
		if filepath.Dir(name) == harness {
			if info, err := os.Lstat(name); err == nil && info.Mode()&os.ModeSymlink != 0 {
				return nil, &fs.PathError{Op: "open", Path: name, Err: syscall.EACCES}
			}
		}
		return orig(name)
	}
	t.Cleanup(func() { landedReadFile = orig })
}

// newSidecarFarm builds the production farm shape: the sticky
// world-writable harness dir, the target dir, and the supervisor's
// links (created up front — the supervisor's boot pass). Unprivileged,
// the links can only be this uid's own, which a DEFERRED store rightly
// refuses to certify (configdelivery's own-link pin covers that leg);
// the writer's store is therefore link-owning here, and the foreign
// owner's read refusal is emulated (emulateProtectedSymlinks). The
// real deferred uid-2000 shape is the root-gated kernel pin below.
func newSidecarFarm(t *testing.T) (w *ConfigWriter, harness, target string) {
	t.Helper()
	dir := t.TempDir()
	harness = filepath.Join(dir, "pi-agent")
	target = filepath.Join(dir, "agent-config", "pi")
	require.NoError(t, os.MkdirAll(harness, 0o755))
	require.NoError(t, os.Chmod(harness, 0o777|os.ModeSticky|os.ModeSetgid))
	require.Empty(t, EnsureSupervisorLinkFarm(configdelivery.NewStore(harness, target, nil)))
	return NewConfigWriter(harness, WithConfigStore(configdelivery.NewStore(harness, target, nil))), harness, target
}

// TestConfigLandedWhereRead_ProtectedSymlinks_ReadsTargets is the
// always-on pin: with reads through the harness links refused (the
// protected_symlinks shape), a complete render is still landed — the
// check never opens a link. Pre-fix this returned Torn = every
// receipted file (the canary's torn-render failure class; the fixture's
// receipted set differs from the canary's file list).
func TestConfigLandedWhereRead_ProtectedSymlinks_ReadsTargets(t *testing.T) {
	w, harness, _ := newSidecarFarm(t)
	emulateProtectedSymlinks(t, harness)
	_, err := w.Apply(landedFixtureInput())
	require.NoError(t, err)

	// The emulation really refuses the link read (the pre-fix path).
	_, refused := landedReadFile(filepath.Join(harness, "settings.json"))
	require.True(t, errors.Is(refused, syscall.EACCES), "the emulation must refuse the read through the link")

	state := w.ConfigLandedWhereRead()
	assert.True(t, state.Landed, "a complete render is landed when only the link follow is refused; state=%+v", state)
	assert.Empty(t, state.Torn)
}

// TestConfigLandedWhereRead_FarmLinkShapeStillCertified: reading the
// target must not blind the check to what the HARNESS reads — a
// missing link, a redirected link, or a real file at the link path is
// still torn (the harness would read nothing / foreign bytes), and a
// tampered target is torn too.
func TestConfigLandedWhereRead_FarmLinkShapeStillCertified(t *testing.T) {
	cases := map[string]func(t *testing.T, harness, target string){
		"link removed": func(t *testing.T, harness, _ string) {
			require.NoError(t, os.Remove(filepath.Join(harness, "settings.json")))
		},
		"link redirected": func(t *testing.T, harness, _ string) {
			p := filepath.Join(harness, "settings.json")
			require.NoError(t, os.Remove(p))
			require.NoError(t, os.Symlink(filepath.Join(t.TempDir(), "elsewhere.json"), p))
		},
		"real file at link path": func(t *testing.T, harness, _ string) {
			p := filepath.Join(harness, "settings.json")
			require.NoError(t, os.Remove(p))
			require.NoError(t, os.WriteFile(p, []byte(`{}`), 0o640))
		},
		"target tampered": func(t *testing.T, _, target string) {
			require.NoError(t, os.WriteFile(filepath.Join(target, "settings.json"), []byte(`{"tampered":true}`), 0o640))
		},
	}
	for name, tamper := range cases {
		t.Run(name, func(t *testing.T) {
			w, harness, target := newSidecarFarm(t)
			emulateProtectedSymlinks(t, harness)
			_, err := w.Apply(landedFixtureInput())
			require.NoError(t, err)
			require.True(t, w.ConfigLandedWhereRead().Landed)

			tamper(t, harness, target)
			state := w.ConfigLandedWhereRead()
			assert.False(t, state.Landed)
			assert.Equal(t, []string{"settings.json"}, state.Torn)
		})
	}
}

// TestProtectedSymlinks_RealKernel_SidecarCertifiesLandedRender is the
// real-kernel reproduction: the production ownership (sticky
// world-writable root:1000 harness dir, uid-1000 links, uid-2000
// target dir) and a uid-2000/gid-1000 child that (1) is REFUSED the
// read through the link — fs.protected_symlinks reproduced — and (2)
// renders + certifies the config landed off the targets. Needs root to
// set the ownership and the child's credentials; CI's test-root-seams job
// runs it under sudo with LSS_REQUIRE_PROTECTED_SYMLINKS_REPRO=1, which
// turns every skip into a failure.
func TestProtectedSymlinks_RealKernel_SidecarCertifiesLandedRender(t *testing.T) {
	required := os.Getenv("LSS_REQUIRE_PROTECTED_SYMLINKS_REPRO") == "1"
	skip := func(why string) {
		if required {
			t.Fatalf("protected_symlinks reproduction required but: %s", why)
		}
		t.Skip(why)
	}
	if runtime.GOOS != "linux" {
		skip("linux-only kernel rule")
	}
	if os.Geteuid() != 0 {
		skip("requires root (ownership + setuid child); the emulation pins cover unprivileged runs")
	}
	if b, err := os.ReadFile("/proc/sys/fs/protected_symlinks"); err != nil || strings.TrimSpace(string(b)) != "1" {
		skip("fs.protected_symlinks is not 1 on this kernel")
	}

	base, err := os.MkdirTemp("", "pi-psym-*")
	require.NoError(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(base) })
	require.NoError(t, os.Chmod(base, 0o755))

	// The test binary must be exec-able by uid 2000 (go test's own
	// build dir is root-0700).
	bin := filepath.Join(base, "pi.test")
	self, err := os.ReadFile(os.Args[0])
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(bin, self, 0o755)) //nolint:gosec // G306: the uid-2000 child execs it

	harness := filepath.Join(base, "pi-agent")
	require.NoError(t, os.Mkdir(harness, 0o755))
	require.NoError(t, os.Chown(harness, 0, 1000))
	require.NoError(t, os.Chmod(harness, 0o777|os.ModeSticky|os.ModeSetgid)) // drwxrwsrwt 0:1000
	require.NoError(t, os.Mkdir(filepath.Join(base, "agent-config"), 0o755))
	target := filepath.Join(base, "agent-config", "pi")
	require.NoError(t, os.Mkdir(target, 0o755))
	require.NoError(t, os.Chown(target, 2000, 1000))
	require.NoError(t, os.Chmod(target, 0o770|os.ModeSticky|os.ModeSetgid))
	// A pre-rendered target so the refusal cannot be ENOENT.
	pre := filepath.Join(target, "settings.json")
	require.NoError(t, os.WriteFile(pre, []byte(`{}`), 0o640))
	require.NoError(t, os.Chown(pre, 2000, 1000))
	// The supervisor's links: uid 1000.
	for _, n := range append(piConfigFileNames[:], modelResolutionWarningFile) {
		link := filepath.Join(harness, n)
		require.NoError(t, os.Symlink(filepath.Join(target, n), link))
		require.NoError(t, os.Lchown(link, 1000, 1000))
	}

	cmd := exec.Command(bin, "-test.run=^TestHelperProtectedSymlinksSidecar$", "-test.v")
	cmd.Env = append(os.Environ(), "LSS_PSYM_HELPER=1", "LSS_PSYM_HARNESS="+harness, "LSS_PSYM_TARGET="+target)
	cmd.SysProcAttr = &syscall.SysProcAttr{Credential: &syscall.Credential{Uid: 2000, Gid: 1000}}
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, "uid-2000 sidecar child: %s", out)
	assert.Contains(t, string(out), "PSYM-OK", "the child must reach the end of its assertions: %s", out)
}

// TestHelperProtectedSymlinksSidecar runs only re-exec'd as uid 2000 by
// the real-kernel pin.
func TestHelperProtectedSymlinksSidecar(t *testing.T) {
	if os.Getenv("LSS_PSYM_HELPER") != "1" {
		t.Skip("helper: only runs via re-exec")
	}
	harness, target := os.Getenv("LSS_PSYM_HARNESS"), os.Getenv("LSS_PSYM_TARGET")

	// (1) The refusal: the kernel denies the follow of a uid-1000 link
	// in the sticky world-writable dir — the canary's failing read.
	_, err := os.ReadFile(filepath.Join(harness, "settings.json"))
	require.Error(t, err, "fs.protected_symlinks must refuse the uid-2000 follow")
	require.True(t, errors.Is(err, syscall.EACCES), "want EACCES, got %v", err)

	// (2) The fix: the sidecar's writer renders the targets and
	// certifies the render landed without following a link.
	store := configdelivery.NewStore(harness, target, nil)
	store.DeferLinkCreation()
	w := NewConfigWriter(harness, WithConfigStore(store))
	_, err = w.Apply(landedFixtureInput())
	require.NoError(t, err)
	state := w.ConfigLandedWhereRead()
	require.True(t, state.Landed, "config seam must route under protected_symlinks; state=%+v", state)
	require.Empty(t, state.Torn)
	fmt.Println("PSYM-OK")
}
