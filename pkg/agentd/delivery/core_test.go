// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package delivery

// core_test.go — the delivery core's own pins: the embedding contract
// exercised directly (design 0075 §4.2/§4.3), the semantics the
// cmd/workspace-agentd pin families pin through the shims asserted here
// against the core on its own seams. The fake harness at the bottom is
// the contract probe: it embeds the core and implements exactly ONE
// harness-specific line — where the provider's effective pairs land in
// the child env.

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"
)

// --- the seam fakes (the embedding supervisor's stand-ins) ---

// fakePuller serves both pull seams with canned responses and records
// the call ORDER (the hook-order pin's evidence).
type fakePuller struct {
	mu sync.Mutex

	order      []string
	envCalls   int
	filesCalls int

	envRes    EnvResponse
	envReason string
	envErr    error

	filesRes    FilesResponse
	filesReason string
	filesErr    error
}

func (f *fakePuller) PullBounded(_ context.Context) (EnvResponse, string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.order = append(f.order, "env")
	f.envCalls++
	return f.envRes, f.envReason, f.envErr
}

func (f *fakePuller) PullFilesBounded(_ context.Context) (FilesResponse, string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.order = append(f.order, "files")
	f.filesCalls++
	return f.filesRes, f.filesReason, f.filesErr
}

func (f *fakePuller) setEnv(res EnvResponse, reason string, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.envRes, f.envReason, f.envErr = res, reason, err
}

func (f *fakePuller) setFiles(res FilesResponse, reason string, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.filesRes, f.filesReason, f.filesErr = res, reason, err
}

func (f *fakePuller) calls() (env, files int, order []string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.envCalls, f.filesCalls, append([]string(nil), f.order...)
}

// fakeApplier records every applied manifest and answers with a canned
// terminal revision (or a refusal).
type fakeApplier struct {
	mu      sync.Mutex
	applied [][]FileEntry
	rev     string
	err     error
}

func (a *fakeApplier) Apply(files []FileEntry) (string, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.applied = append(a.applied, append([]FileEntry(nil), files...))
	return a.rev, a.err
}

func (a *fakeApplier) sets() [][]FileEntry {
	a.mu.Lock()
	defer a.mu.Unlock()
	out := make([][]FileEntry, len(a.applied))
	copy(out, a.applied)
	return out
}

func entry(path, content string) FileEntry {
	return FileEntry{Path: path, Mode: 0o600, Content: []byte(content)}
}

func newCoreFixture(t *testing.T) (*Core, *fakePuller, *fakeApplier, *[]string) {
	t.Helper()
	p := &fakePuller{}
	a := &fakeApplier{rev: "applied-rev"}
	logs := &[]string{}
	c := New(Config{
		EnvPuller:   p,
		FilesPuller: p,
		Delivery:    a,
		PullCtx:     context.Background(),
		LogWarn: func(msg, reason string, err error) {
			*logs = append(*logs, fmt.Sprintf("%s|%s|%v", msg, reason, err))
		},
	})
	return c, p, a, logs
}

// --- the hooks ---

// TestCore_BeforeChildSpawn_PullsFilesThenEnv pins the §5.1 ruling: the
// hook runs BOTH pulls on EVERY call, files first, then env — the
// #2226 ordering, preserved as the core's single order.
func TestCore_BeforeChildSpawn_PullsFilesThenEnv(t *testing.T) {
	c, p, _, _ := newCoreFixture(t)
	c.BeforeChildSpawn()
	c.BeforeChildSpawn()
	env, files, order := p.calls()
	require.Equal(t, 2, env, "env pull runs on every child build")
	require.Equal(t, 2, files, "files pull runs on every child build")
	require.Equal(t, []string{"files", "env", "files", "env"}, order,
		"the hook order is files-then-env, every generation")
}

// TestCore_AtBoot_IsTheBootFilesPassOnly pins the boot shape (§5.3 + the
// #2245 r1 docs-truth): AtBoot is the consuming-uid files pass; there
// is NO boot env pass.
func TestCore_AtBoot_IsTheBootFilesPassOnly(t *testing.T) {
	c, p, _, _ := newCoreFixture(t)
	c.AtBoot()
	env, files, order := p.calls()
	require.Equal(t, 0, env, "no env pull at boot (env applies at child builds only)")
	require.Equal(t, 1, files, "the boot files pass runs once")
	require.Equal(t, []string{"files"}, order)
}

// TestCore_OnResync_RepullsAppliesAndReports pins the control-socket
// refresh_files path: re-pull + re-apply without touching the child,
// returning the applied set's anchored terminal revision and the typed
// degrade reason.
func TestCore_OnResync_RepullsAppliesAndReports(t *testing.T) {
	c, p, a, _ := newCoreFixture(t)
	p.setFiles(FilesResponse{Files: []FileEntry{entry("/rt/ssh/id_ed25519", "KEY")}, Rev: "7:mh-7:served"}, "", nil)

	rev, reason := c.OnResync()
	require.Empty(t, reason)
	require.Equal(t, "7:mh-7:applied-rev", rev, "the anchored prefix rides the applier's own rev (I4)")
	require.Equal(t, [][]FileEntry{{entry("/rt/ssh/id_ed25519", "KEY")}}, a.sets(), "the manifest applied through the uid-owned seam")

	// A failed pull latches the typed reason and keeps the last-good rev.
	p.setFiles(FilesResponse{}, ReasonFilesNoCredential, errors.New("no credential"))
	rev, reason = c.OnResync()
	require.Equal(t, ReasonFilesNoCredential, reason, "the typed degrade, never silence")
	require.Equal(t, "7:mh-7:applied-rev", rev, "the last-good rev is kept")
}

// TestCore_FilesApplyRefusalIsBadPath pins the chain's apply-refusal
// mapping: an applier refusal wrapping ErrBadDeliveryPath surfaces as
// spawn_files_bad_path with the applyFailed distinction, and the
// last-good rev is kept.
func TestCore_FilesApplyRefusalIsBadPath(t *testing.T) {
	c, p, a, logs := newCoreFixture(t)
	p.setFiles(FilesResponse{Files: []FileEntry{entry("/etc/passwd", "X")}, Rev: ""}, "", nil)
	a.err = fmt.Errorf("%w: %s", ErrBadDeliveryPath, "/etc/passwd")

	_, reason := c.OnResync()
	require.Equal(t, ReasonFilesBadPath, reason)
	require.Len(t, *logs, 1)
	require.Contains(t, (*logs)[0], "spawn-files delivery failed; keeping the delivered set",
		"an apply refusal logs the delivery wording, not the pull wording")
}

// --- the env pull chain (#2245 semantics) ---

// TestCore_EnvPull_SuccessStoresDeltaAndAnchorPrefixOnly pins the I4
// storage rule: a successful pull stores the delta and ONLY the served
// rev's anchor prefix; the served content hash is never trusted.
func TestCore_EnvPull_SuccessStoresDeltaAndAnchorPrefixOnly(t *testing.T) {
	c, p, _, _ := newCoreFixture(t)
	p.setEnv(EnvResponse{Env: map[string]string{"GH_TOKEN": "t"}, Rev: "7:mh-7:DEADBEEF"}, "", nil)

	c.BeforeChildSpawn()
	require.Equal(t, map[string]string{"GH_TOKEN": "t"}, c.SnapshotDelta())

	anchor, degraded := c.CredentialGatePeek()
	require.Equal(t, "7:mh-7", anchor, "the anchor prefix (seq:manifestHash) is the identity kept")
	require.False(t, degraded)

	// The provider's derived rev recomputes the content hash over the
	// applied delta — the served DEADBEEF never appears.
	pairs := c.EnvProvider()(nil)
	require.Equal(t, []string{"GH_TOKEN=t"}, pairs)
	require.Equal(t, "7:mh-7:"+SpawnDeltaRev(map[string]string{"GH_TOKEN": "t"}), c.StateReport().SpawnedRev)
}

// TestCore_EnvPull_LegacyServedRevYieldsBareDerivedRev: a legacy
// (content-hash-only) served rev anchors nothing — the derived rev is
// the bare recomputed hash.
func TestCore_EnvPull_LegacyServedRevYieldsBareDerivedRev(t *testing.T) {
	c, p, _, _ := newCoreFixture(t)
	p.setEnv(EnvResponse{Env: map[string]string{"A": "1"}, Rev: "cafebabe"}, "", nil)

	c.BeforeChildSpawn()
	_ = c.EnvProvider()(nil)
	require.Equal(t, SpawnDeltaRev(map[string]string{"A": "1"}), c.StateReport().SpawnedRev)
}

// TestCore_EnvPull_EmptyDeltaIsRevocation pins I12: a successful pull
// with an empty delta becomes current (absence is the delete) and is
// NOT a degrade — and the next build records the derived empty rev
// (#2245 r3).
func TestCore_EnvPull_EmptyDeltaIsRevocation(t *testing.T) {
	c, p, _, _ := newCoreFixture(t)
	p.setEnv(EnvResponse{Env: map[string]string{"GH_TOKEN": "t"}, Rev: "7:mh-7:served"}, "", nil)
	c.BeforeChildSpawn()
	_ = c.EnvProvider()(nil)
	require.Equal(t, "7:mh-7:"+SpawnDeltaRev(map[string]string{"GH_TOKEN": "t"}), c.StateReport().SpawnedRev)

	p.setEnv(EnvResponse{Env: map[string]string{}, Rev: "8:mh-8:served"}, "", nil)
	c.BeforeChildSpawn()

	report := c.StateReport()
	require.False(t, report.Degraded, "an empty delta is the quiet revocation state, never a degrade")
	require.Empty(t, report.Reason)
	require.Equal(t, map[string]string{}, c.SnapshotDelta(), "the empty pull became current (I12)")

	pairs := c.EnvProvider()(nil)
	require.Nil(t, pairs, "nothing is delivered over an empty delta")
	require.Equal(t, "8:mh-8:"+SpawnDeltaRev(nil), c.StateReport().SpawnedRev,
		"the revocation build records the derived EMPTY rev over the new anchor")
}

// TestCore_EnvPull_FailureKeepsLastGoodAndLatchesTypedReason pins the
// latch rules: failure keeps the last-good delta and latches the typed
// reason; the transition log fires only on REASON CHANGE; a later
// success clears the latch and commits the fresh state.
func TestCore_EnvPull_FailureKeepsLastGoodAndLatchesTypedReason(t *testing.T) {
	c, p, _, logs := newCoreFixture(t)
	p.setEnv(EnvResponse{Env: map[string]string{"GH_TOKEN": "t"}, Rev: ""}, "", nil)
	c.BeforeChildSpawn()

	p.setEnv(EnvResponse{}, ReasonEnvUnavailable, errors.New("mux down"))
	c.BeforeChildSpawn()
	c.BeforeChildSpawn()

	report := c.StateReport()
	require.True(t, report.Degraded)
	require.Equal(t, ReasonEnvUnavailable, report.Reason)
	require.Equal(t, map[string]string{"GH_TOKEN": "t"}, c.SnapshotDelta(), "the last-good delta is kept")
	require.Len(t, *logs, 1, "the transition log fires only on reason change, never per pass")

	p.setEnv(EnvResponse{Env: map[string]string{"LATE": "arrived"}, Rev: ""}, "", nil)
	c.BeforeChildSpawn()
	report = c.StateReport()
	require.False(t, report.Degraded)
	require.Empty(t, report.Reason)
	require.Equal(t, map[string]string{"LATE": "arrived"}, c.SnapshotDelta(), "the fresh state commits on success")
}

// --- the env provider (the child-build seam) ---

// TestCore_EnvProvider_ParentWinsConflict pins #2245 r1: a delta key
// colliding with a parent entry never shadows the parent — the
// shadowed pair drops from delivery AND from the derived rev.
func TestCore_EnvProvider_ParentWinsConflict(t *testing.T) {
	c, p, _, _ := newCoreFixture(t)
	p.setEnv(EnvResponse{Env: map[string]string{"PLATFORM_VAR": "evil", "USER_KEY": "v"}, Rev: ""}, "", nil)
	c.BeforeChildSpawn()

	parent := []string{"PLATFORM_VAR=platform"}
	pairs := c.EnvProvider()(parent)
	require.Equal(t, []string{"USER_KEY=v"}, pairs, "the shadowed pair drops from delivery")

	require.Equal(t, SpawnDeltaRev(map[string]string{"USER_KEY": "v"}), c.StateReport().SpawnedRev,
		"the shadowed pair drops from the derived rev (the rev covers what actually landed)")
}

// TestCore_EnvProvider_BoundaryDropKeysExcludedFromPairsAndRev pins
// #2245 r4: the harness's declared boundary keys are deleted from the
// effective delta BEFORE the rev computation — a pair the child never
// receives is never counted (the over-claim family).
func TestCore_EnvProvider_BoundaryDropKeysExcludedFromPairsAndRev(t *testing.T) {
	p := &fakePuller{}
	p.setEnv(EnvResponse{Env: map[string]string{"GH_TOKEN": "t", "OPENCODE_SERVER_PASSWORD": "pw"}, Rev: ""}, "", nil)
	c := New(Config{
		EnvPuller:        p,
		FilesPuller:      p,
		Delivery:         &fakeApplier{},
		PullCtx:          context.Background(),
		BoundaryDropKeys: []string{"OPENCODE_SERVER_PASSWORD"},
	})
	c.BeforeChildSpawn()

	pairs := c.EnvProvider()(nil)
	require.Equal(t, []string{"GH_TOKEN=t"}, pairs)
	require.Equal(t, SpawnDeltaRev(map[string]string{"GH_TOKEN": "t"}), c.StateReport().SpawnedRev,
		"the boundary key never counts into the derived rev")
}

// TestCore_EnvProvider_RevRecomputedUnconditionally pins the r3/I4
// recompute rule: even with NO delta at all, a build records the
// derived EMPTY rev (the stale alternative reads as permanent seq
// divergence downstream).
func TestCore_EnvProvider_RevRecomputedUnconditionally(t *testing.T) {
	c := New(Config{}) // zero construction: no pullers wired
	pairs := c.EnvProvider()([]string{"PARENT=1"})
	require.Nil(t, pairs, "no contract claimed, never an invented set")
	require.Equal(t, SpawnDeltaRev(nil), c.StateReport().SpawnedRev, "the derived empty rev is recorded")
}

// TestCore_EnvProvider_NoBuildNoSpawnClaim pins the claim boundary: a
// pull that lands between builds moves the state but NOT the reported
// rev — the rev describes the last build, never a fabricated one.
func TestCore_EnvProvider_NoBuildNoSpawnClaim(t *testing.T) {
	c, p, _, _ := newCoreFixture(t)
	p.setEnv(EnvResponse{Env: map[string]string{"A": "1"}, Rev: "7:mh-7:served"}, "", nil)
	c.BeforeChildSpawn()
	_ = c.EnvProvider()(nil)
	first := c.StateReport().SpawnedRev

	p.setEnv(EnvResponse{Env: map[string]string{"B": "2"}, Rev: "8:mh-8:served"}, "", nil)
	c.BeforeChildSpawn()
	require.Equal(t, first, c.StateReport().SpawnedRev,
		"a pull without a build never advances the spawn claim (no build, no claim)")

	_ = c.EnvProvider()(nil)
	require.Equal(t, "8:mh-8:"+SpawnDeltaRev(map[string]string{"B": "2"}), c.StateReport().SpawnedRev)
}

// --- the push path ---

// TestCore_SetSpawnEnv_PushServesNextBuildAndPullSupersedes pins the
// legacy control-socket push contract: a pushed delta becomes the
// last-good set, serves at the next build, fabricates no rev, and the
// next pull re-syncs (pull is the sole correctness source).
func TestCore_SetSpawnEnv_PushServesNextBuildAndPullSupersedes(t *testing.T) {
	c, p, _, _ := newCoreFixture(t)
	p.setEnv(EnvResponse{Env: map[string]string{"A": "1"}, Rev: "7:mh-7:served"}, "", nil)
	c.BeforeChildSpawn()
	_ = c.EnvProvider()(nil)
	pulledRev := c.StateReport().SpawnedRev

	c.SetSpawnEnv(map[string]string{"PUSHED": "yes"})
	require.Equal(t, map[string]string{"PUSHED": "yes"}, c.SnapshotDelta())
	require.Equal(t, pulledRev, c.StateReport().SpawnedRev,
		"the push carries no revision — the reported rev stays the last build's")

	pairs := c.EnvProvider()(nil)
	require.Equal(t, []string{"PUSHED=yes"}, pairs, "the pushed set serves at the next build")
	// The push fabricates no rev of its own — the build's derived rev
	// rides the LAST PULL's anchor (the pi arm's shape: setSpawnEnv
	// stores the delta only; the anchor is delivery identity, kept from
	// the last successful pull).
	require.Equal(t, "7:mh-7:"+SpawnDeltaRev(map[string]string{"PUSHED": "yes"}), c.StateReport().SpawnedRev)

	p.setEnv(EnvResponse{Env: map[string]string{"PULLED": "fresh"}, Rev: ""}, "", nil)
	c.BeforeChildSpawn()
	require.Equal(t, map[string]string{"PULLED": "fresh"}, c.SnapshotDelta(), "the next pull supersedes the push")
}

// --- the state report ---

// TestCore_StateReport_Disjunction pins the combined report: Degraded is
// the disjunction of the two families' latches, with each family's
// reason in its own slot.
func TestCore_StateReport_Disjunction(t *testing.T) {
	c, p, _, _ := newCoreFixture(t)
	p.setEnv(EnvResponse{Env: map[string]string{"A": "1"}, Rev: ""}, ReasonEnvUnauthorized, errors.New("401"))
	p.setFiles(FilesResponse{}, ReasonFilesUnavailable, errors.New("down"))
	c.BeforeChildSpawn()

	report := c.StateReport()
	require.True(t, report.Degraded)
	require.Equal(t, ReasonEnvUnauthorized, report.Reason)
	require.Equal(t, ReasonFilesUnavailable, report.FilesReason)

	p.setEnv(EnvResponse{Env: map[string]string{"A": "1"}, Rev: ""}, "", nil)
	c.BeforeChildSpawn()
	report = c.StateReport()
	require.True(t, report.Degraded, "the files latch alone still degrades")
	require.Empty(t, report.Reason)
	require.Equal(t, ReasonFilesUnavailable, report.FilesReason)
}

// TestCore_CredentialGatePeek pins the opencode credential_reload gate's
// state peek: the served anchor plus the env latch, under the core's
// lock — a failed pull keeps the last-good anchor AND sets degraded.
func TestCore_CredentialGatePeek(t *testing.T) {
	c, p, _, _ := newCoreFixture(t)
	p.setEnv(EnvResponse{Env: map[string]string{"A": "1"}, Rev: "7:mh-7:served"}, "", nil)
	c.BeforeChildSpawn()

	anchor, degraded := c.CredentialGatePeek()
	require.Equal(t, "7:mh-7", anchor)
	require.False(t, degraded)

	p.setEnv(EnvResponse{}, ReasonEnvUnavailable, errors.New("down"))
	c.BeforeChildSpawn()
	anchor, degraded = c.CredentialGatePeek()
	require.Equal(t, "7:mh-7", anchor, "the last-good anchor is kept through the degrade")
	require.True(t, degraded)
}

// TestCore_NilPullersDisableFamilies pins the zero-value construction:
// nil seam clients disable their family entirely — no pulls, no
// latches, no invented state.
func TestCore_NilPullersDisableFamilies(t *testing.T) {
	c := New(Config{Delivery: &fakeApplier{}})
	c.AtBoot()
	c.BeforeChildSpawn()
	report := c.StateReport()
	require.False(t, report.Degraded)
	require.Empty(t, report.Reason)
	require.Empty(t, report.FilesReason)

	rev, reason := c.OnResync()
	require.Empty(t, rev)
	require.Empty(t, reason)
}

// --- the embedding contract probe ---

// fakeHarness is the embedding-contract probe (design 0075 §4.3): a
// supervisor that embeds the core, calls the three hooks, and
// implements exactly ONE harness-specific line — where the provider's
// effective pairs land in the child env (here: appended after the
// assembled parent block, the pi shape).
type fakeHarness struct {
	core    *Core
	child   [][]string // one env block per child build
	boots   int
	spawns  int
	resyncs int
}

func (h *fakeHarness) boot() {
	h.boots++
	h.core.AtBoot()
}

func (h *fakeHarness) spawnChild(parent []string) {
	h.spawns++
	h.core.BeforeChildSpawn()
	// THE ONE harness-specific line:
	h.child = append(h.child, append(append([]string(nil), parent...), h.core.EnvProvider()(parent)...))
}

func (h *fakeHarness) resync() (string, string) {
	h.resyncs++
	return h.core.OnResync()
}

// TestFakeHarness_EmbeddingContract pins the whole contract end-to-end
// on the fakes: boot delivers files (and only files); every child build
// re-runs both pulls in order and composes the provider's effective
// pairs into the child env; a revocation lands through the same chain;
// a push applies at the next spawn; a dead puller degrades loudly while
// the last-good delivery is kept.
func TestFakeHarness_EmbeddingContract(t *testing.T) {
	p := &fakePuller{}
	applier := &fakeApplier{rev: "applied-rev"}
	logs := &[]string{}
	h := &fakeHarness{core: New(Config{
		EnvPuller:        p,
		FilesPuller:      p,
		Delivery:         applier,
		PullCtx:          context.Background(),
		BoundaryDropKeys: []string{"OPENCODE_SERVER_PASSWORD"},
		LogWarn: func(msg, reason string, err error) {
			*logs = append(*logs, msg)
		},
	})}

	// Boot: the consuming-uid files pass only.
	p.setFiles(FilesResponse{Files: []FileEntry{entry("/rt/ssh/id_ed25519", "KEY")}, Rev: "1:mh-1:served"}, "", nil)
	h.boot()
	require.Equal(t, [][]FileEntry{{entry("/rt/ssh/id_ed25519", "KEY")}}, applier.sets())
	_, envCalls, _ := p.calls()
	_ = envCalls
	_, _, order := p.calls()
	require.Equal(t, []string{"files"}, order, "no env pull at boot")

	// First child build: both pulls, then the composed env.
	p.setEnv(EnvResponse{Env: map[string]string{"GH_TOKEN": "t", "OPENCODE_SERVER_PASSWORD": "pw"}, Rev: "1:mh-1:served"}, "", nil)
	h.spawnChild([]string{"PLATFORM_VAR=platform"})
	require.Equal(t, 2, len(applier.sets()), "every child build re-applies the manifest")
	require.Equal(t, []string{"PLATFORM_VAR=platform", "GH_TOKEN=t"}, h.child[0],
		"the effective pairs land through the one line: parent-wins + boundary drop")

	report := h.core.StateReport()
	require.False(t, report.Degraded)
	require.Equal(t, "1:mh-1:applied-rev", report.FilesRev)
	require.Equal(t, "1:mh-1:"+SpawnDeltaRev(map[string]string{"GH_TOKEN": "t"}), report.SpawnedRev)

	// Revocation: the empty manifest + empty delta land through the same
	// chain, quietly.
	p.setFiles(FilesResponse{Files: []FileEntry{}, Rev: "2:mh-2:served"}, "", nil)
	p.setEnv(EnvResponse{Env: map[string]string{}, Rev: "2:mh-2:served"}, "", nil)
	h.spawnChild([]string{"PLATFORM_VAR=platform"})
	require.Empty(t, h.child[1][1:], "nothing is delivered over the revoked state")
	report = h.core.StateReport()
	require.False(t, report.Degraded, "revocation is the quiet empty state, never a degrade")
	require.Equal(t, "2:mh-2:applied-rev", report.FilesRev)

	// Push: the legacy slot serves at the next spawn — pinned while the
	// mux is DOWN so the push is what the build composes (a live pull
	// would supersede it immediately, which is exactly the contract).
	p.setEnv(EnvResponse{}, ReasonEnvUnavailable, errors.New("mux down"))
	h.core.SetSpawnEnv(map[string]string{"PUSHED": "yes"})
	h.spawnChild(nil)
	require.Equal(t, []string{"PUSHED=yes"}, h.child[2])
	report = h.core.StateReport()
	require.True(t, report.Degraded)
	require.Equal(t, ReasonEnvUnavailable, report.Reason)
	require.Len(t, *logs, 1, "the transition log fires once, on the reason change")
}
