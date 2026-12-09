// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package delivery

// core.go — the delivery state machine (design 0075 §4.2): the shared
// body of opencode's managedProcAdapter and pi's piSupervisor delivery
// wiring, extracted byte-identical in behavior. The embedding
// supervisor calls the three hooks (AtBoot / BeforeChildSpawn /
// OnResync), hands the EnvProvider closure to its child build, and
// forwards its control-socket surface (SetSpawnEnv, RefreshFiles,
// SpawnEnvState) to the core's methods. State is memory only (design
// 0057 I7 — no PVC, no logs of values, no socket read-back): pod death
// forgets it, and the next pull re-derives everything.

import (
	"context"
	"sort"
	"sync"
)

// Config is the embedding supervisor's wiring. Zero values disable the
// corresponding family (the zero-value test construction pins).
type Config struct {
	// EnvPuller is the env-family client (the /v1/spawn-env pull).
	// Nil: env family disabled — refreshEnv no-ops, the provider
	// renders from an empty delta.
	EnvPuller EnvPuller
	// FilesPuller is the file-family client (the /v1/spawn-files
	// pull). Nil: files family disabled — refreshFiles no-ops.
	FilesPuller FilesPuller
	// Delivery is the uid-owned applier the pulled manifests apply
	// through (the harness's fileDelivery: roots + ledger + sshDir).
	Delivery Applier
	// PullCtx bounds the pulls — the supervisor lifetime context (a
	// shutdown signal cancels in-flight pull I/O). Nil falls back to
	// context.Background() per pass.
	PullCtx context.Context
	// BoundaryDropKeys is the harness's exec-boundary declaration
	// (#2245 r4): keys never delivered to the harness's child AND never
	// counted into the derived rev. The provider deletes them from the
	// effective delta BEFORE the rev computation — counting a pair the
	// child never receives is the over-claim family. pi declares
	// ["OPENCODE_SERVER_PASSWORD"] (a pi child has no HTTP surface and
	// must never see the workspace credential); opencode declares none
	// (its parent env carries the password, so parent-wins shadows a
	// user-bound pair out of delivery AND rev structurally — and the
	// opencode child legitimately receives it).
	BoundaryDropKeys []string
	// LogWarn is the transition-log seam: the core reports a delivery
	// state TRANSITION (a latch moving to a new reason — the
	// reason-change-only contract; the steady state never logs). Nil
	// disables logging.
	LogWarn func(msg, reason string, err error)
}

// The transition-log messages (the opencode arm's unprefixed forms; the
// embedding harness can prefix at the seam — the pi migration wires
// its "pi " prefix there). A degrade is logged only when the latch
// CHANGES, never per pass.
const (
	logMsgEnvPullFailed    = "spawn-env pull failed; keeping the last-good delta"
	logMsgFilesPullFailed  = "spawn-files pull failed; keeping the delivered set"
	logMsgFilesApplyFailed = "spawn-files delivery failed; keeping the delivered set"
)

// Core owns the delivery state machine: the last-good env delta, the
// env/files latches, the served anchors, and the derived spawn rev.
// ONE mutex guards the whole machine (design 0075 §5.2's ruling: the
// opencode arm's single-lock discipline; no code path nests the two
// lock families the pi arm carried, so the single lock is
// behavior-identical for every pinned interleaving — the state's
// writers serialize here, the readers snapshot under it, and the two
// families' latches read as a disjunction at read time).
type Core struct {
	cfg Config
	mu  sync.Mutex

	// The env family (#2245): envDelta is the last-good set in memory
	// ONLY; an EMPTY delta is revocation (I12: absence is the delete).
	// envAnchor is the served rev's anchored PREFIX (the only segment
	// ever taken from the served rev, I4). envRev is the DERIVED rev of
	// the last child build — it stays the last build's until the next
	// provider call recomputes it (no build, no spawn claim; a push
	// carries no rev, so it never fabricates one).
	envDelta  map[string]string
	envAnchor string
	envReason string
	envRev    string

	// The files family (#2226/#1165): filesRev is the anchored terminal
	// revision over what THIS process applied; servedFilesRevAnchor the
	// served rev's anchored prefix. The on-disk delivered set is the
	// last-good cache — a failed pull keeps it and degrades loudly.
	filesRev             string
	servedFilesRevAnchor string
	filesReason          string
}

// New builds the core. The zero Config disables both families; a nil
// PullCtx falls back to context.Background() per pass.
func New(cfg Config) *Core {
	return &Core{cfg: cfg}
}

// AtBoot is the boot files pass (the #2226 boot ordering: the
// consuming-uid deliver runs at boot — before any boot-attach child
// spawns and before the socket can report state. The sidecar
// materializes in parallel; a lost race here heals at the next child
// build (BeforeChildSpawn) or the sidecar's own refresh_files boot
// heal — never silently). pi calls it from run(); opencode does NOT —
// its boot pass is the supervisor loop's first BeforeChildSpawn
// (design 0075 §5.3's ruling: an extra boot files pull would double
// boot I/O for zero semantic gain). There is NO boot env pass (the
// #2245 r1 docs-truth: env applies at child builds only).
func (c *Core) AtBoot() {
	c.refreshFiles()
}

// BeforeChildSpawn runs BOTH pulls before every child build (first
// boot, restarts, crash recovery, watchdog respawn). Ordering: files,
// then env (design 0075 §5.1's ruling — the #2226 ordering; the two
// pulls touch disjoint state and both must complete before the child
// build that consumes them). A successful pull including an EMPTY
// delta becomes current (I12); a failed pull keeps the last-good state
// and latches the typed reason. Never blocks beyond the pullers'
// bounds: never-block-boot extends to never-block-spawn.
func (c *Core) BeforeChildSpawn() {
	c.refreshFiles()
	c.refreshEnv()
}

// OnResync is the control-socket refresh_files live-reload path:
// re-pull and re-apply the staged manifest WITHOUT touching the child
// (files land on disk; the harness's children read them at invocation
// time). Returns the applied set's terminal revision and the typed
// degrade reason ("" healthy) — never a silent empty pair.
func (c *Core) OnResync() (filesRev, filesReason string) {
	c.refreshFiles()
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.filesRev, c.filesReason
}

// EnvProvider returns the closure the harness calls AT CHILD BUILD with
// the assembled parent env — the ONE harness-specific seam: the harness
// decides where the returned pairs land in the child exec (opencode:
// cmd.Env = ParentPlusDelta(cmd.Env, …); pi: append after the parent
// block). The provider resolves the effective delta (parent-wins §r1),
// drops the harness's BoundaryDropKeys (r4 — BEFORE the rev
// computation), records the derived rev
// AnchoredSpawnRev(anchor, SpawnDeltaRev(effective)) (I4 — the
// recompute runs UNCONDITIONALLY, so a revocation build records the
// derived EMPTY rev, #2245 r3), and returns the effective pairs as
// sorted "K=V" lines (empty set: nil). Live read per call: a policy
// holding the config by value can never serve a stale credential set.
func (c *Core) EnvProvider() func(parent []string) []string {
	return c.currentSpawnEnvFor
}

// SetSpawnEnv stores a PUSHED delta (the legacy control-socket push
// contract): it becomes the last-good set, serves at the next child
// build via the provider, and the next BeforeChildSpawn pull re-syncs
// (pull is the sole correctness source, I3). The push carries no
// revision — the reported rev stays the last build's, never a
// fabricated one. Memory-only (I7).
func (c *Core) SetSpawnEnv(env map[string]string) {
	c.mu.Lock()
	c.envDelta = env
	c.mu.Unlock()
}

// StateReport is the supervisor's status read: the derived rev, the
// two families' latches, and the disjunction. Byte-identical to the
// arms' spawnEnvStateReport (the control socket's status method and
// the healthz mirror consume this shape).
func (c *Core) StateReport() StateReport {
	c.mu.Lock()
	defer c.mu.Unlock()
	return StateReport{
		SpawnedRev:  c.envRev,
		Degraded:    c.envReason != "" || c.filesReason != "",
		Reason:      c.envReason,
		FilesRev:    c.filesRev,
		FilesReason: c.filesReason,
	}
}

// SnapshotDelta returns the live last-good delta (the opencode
// script-exec seam: ParentPlusDelta(opencodeBaseEnv(),
// SnapshotDelta()) — #1878, so script children see exactly what the
// harness tool children see).
func (c *Core) SnapshotDelta() map[string]string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.envDelta
}

// CredentialGatePeek exposes the anchor + degrade pair the opencode
// credential_reload rev gate reads (suppressRedundantCredentialRestart:
// a clean pull ∧ not degraded ∧ served == spawned may suppress the
// restart). The GATE itself stays in the embedding supervisor (restart
// policy, not delivery state); the core only owns the state it peeks.
func (c *Core) CredentialGatePeek() (servedAnchor string, degraded bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.envAnchor, c.envReason != ""
}

// --- the shared bodies (the state machine's private half) ---

// pullCtx resolves the pull context per pass: the configured lifetime
// ctx, or Background when unset (the zero-value construction).
func (c *Core) pullCtx() context.Context {
	if c.cfg.PullCtx != nil {
		return c.cfg.PullCtx
	}
	return context.Background()
}

// refreshFiles is the shared refreshFiles body (both arms carry it
// verbatim): one bounded pull of the staged spawn-files manifest,
// applied by the embedding uid — ownership by construction. A failed
// pull or apply keeps the last-good delivered set and latches the typed
// machine-readable reason; the transition log fires only on REASON
// CHANGE; the next pass heals. Nil puller disables the pass entirely.
func (c *Core) refreshFiles() {
	if c.cfg.FilesPuller == nil {
		return
	}
	out := PullAndApplyFiles(c.cfg.FilesPuller, c.cfg.Delivery, c.pullCtx())
	c.mu.Lock()
	defer c.mu.Unlock()
	if out.Err != nil {
		if c.filesReason != out.Reason {
			if out.ApplyFailed {
				c.warn(logMsgFilesApplyFailed, out.Reason, out.Err)
			} else {
				c.warn(logMsgFilesPullFailed, out.Reason, out.Err)
			}
		}
		c.filesReason = out.Reason
		return
	}
	c.filesReason = ""
	c.servedFilesRevAnchor = out.Anchor
	c.filesRev = out.Rev
}

// refreshEnv is the #2245 env twin: one bounded pull of /v1/spawn-env,
// folded into the in-memory last-good delta — the pairs the NEXT child
// build inherits through the provider (a running child keeps its
// start-time env; env applies at process start). A successful pull
// INCLUDING AN EMPTY DELTA becomes current (I12: absence is the delete
// — revocation lands without a restart); a failed pull keeps the
// last-good set and latches the typed reason; the next pass heals.
// The served Rev is a CLAIM, not truth: only its anchor PREFIX is
// stored; the content hash is recomputed at child build over the delta
// that actually lands.
func (c *Core) refreshEnv() {
	if c.cfg.EnvPuller == nil {
		return
	}
	res, reason, err := c.cfg.EnvPuller.PullBounded(c.pullCtx())
	c.mu.Lock()
	defer c.mu.Unlock()
	if err != nil {
		if c.envReason != reason {
			c.warn(logMsgEnvPullFailed, reason, err)
		}
		c.envReason = reason
		return
	}
	c.envReason = ""
	// I4 (rev.go): the served Rev is a CLAIM, not truth — the anchor
	// prefix ("<seq>:<manifestHash>") is the identity the derived rev
	// rides on; the content hash is ALWAYS recomputed at child build
	// over the delta that actually lands. envRev stays the last build's
	// derived rev until the next build recomputes it (composeChild
	// parity: no build, no spawn claim).
	c.envAnchor = AnchoredPrefix(res.Rev)
	c.envDelta = res.Env
}

// currentSpawnEnvFor is the provider body (the pi arm's
// currentSpawnEnvFor computation, BoundaryDropKeys generalized from the
// pi literal): given the child build's assembled parent env, resolve
// the EFFECTIVE delta (parent-wins), render it as sorted K=V pairs,
// and record the derived spawned revision. The rev recomputation runs
// UNCONDITIONALLY — an empty delta is a REVOCATION (I12) and must move
// SpawnedRev to the derived empty rev, not leave a stale claim over the
// revoked set (the stale-rev alternative reads as permanent seq
// divergence in the convergence chain downstream). Supervisor memory
// only (design 0057 I7). A nil delta (no puller wired) renders
// nothing: no contract claimed, never an invented set.
func (c *Core) currentSpawnEnvFor(parent []string) []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	effective := EffectiveDelta(parent, c.envDelta)
	// r4: the exec-boundary drop runs BEFORE the rev computation —
	// counting a pair the child never receives is the over-claim family
	// (the opencode arm shadows such keys structurally: its parent env
	// carries the password, so parent-wins drops it from delivery AND
	// rev; a harness that filters the key from its parent env declares
	// the exclusion here, on both sides of the boundary).
	for _, k := range c.cfg.BoundaryDropKeys {
		delete(effective, k)
	}
	c.envRev = AnchoredSpawnRev(c.envAnchor, SpawnDeltaRev(effective))
	if len(effective) == 0 {
		return nil
	}
	pairs := make([]string, 0, len(effective))
	for k, v := range effective {
		pairs = append(pairs, k+"="+v)
	}
	sort.Strings(pairs)
	return pairs
}

// warn reports a transition through the LogWarn seam (nil = disabled).
func (c *Core) warn(msg, reason string, err error) {
	if c.cfg.LogWarn != nil {
		c.cfg.LogWarn(msg, reason, err)
	}
}
