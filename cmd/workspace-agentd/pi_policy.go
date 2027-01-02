// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

// pi_policy.go — the §1.4 process-model ruling made executable: how
// platform sessions map onto pi RPC child processes (pi second harness
// S2; scoping §1.4).
//
// THE RECORDED RULING (docs/operator/pi-supervisor.md is the long form):
// pi RPC mode is a single-conversation process — get_state/prompt/
// events address THE active session, and a busy session blocks
// switching. The platform's session-state authority (design 0055 R4)
// and the D6 escalation inputs (OldestBusySeconds et al.) require
// per-session busy truth that option (b) single-process+switch_session
// structurally cannot observe ("other sessions' busy-state is
// unobservable" — scoping §1.4). RULING: process-per-session is the
// platform policy; single-process stays implemented behind the same
// interface as the cost-bounded alternative (measured: ~79 MiB RSS per
// idle child, real pinned binary — see the ruling doc), selected per
// workspace by S5's harness plumbing, never by accident.
//
// Spawn shapes (both validated against the pinned binary):
//
//	per-session: pi --mode rpc --session-dir <PVC> --session-id <id>
//	  (persisted; a crashed child respawns with the same id and RESUMES
//	  — the §5 restart contract)
//	single:      pi --mode rpc --no-session --session-dir <PVC>
//	  (in-memory current session; Attach drives switch_session)

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"go.uber.org/zap"
)

// errPiBusySwitch is the single-process policy's typed refusal: the
// active session is busy, so switch_session cannot address another
// session right now (the recorded limitation of policy (b) — callers
// surface it, the per-session policy never produces it).
var errPiBusySwitch = errors.New("pi single-process policy: active session is busy; switch_session blocked")

// ErrPiFleetCapReached is the C1 hard-fleet-cap refusal: the fleet is
// at cap and every child is busy or recently commanded, so a NEW attach
// has no room and no evictable victim. The bridge maps it to 429 — the
// caller retries when a child frees (attach-on-demand, the #1627
// reversible contract: the refused session re-spawns on the next
// attach). This is the 2026-12-18 incident's missing bound: the reap's
// TTLs are activity-keyed and every pod boot's re-attach storm resets
// every clock, so the ONLY bound a re-attach cannot outgrow is a
// COUNT. Armed from LLMSAFESPACES_PI_CHILD_CAP (the workspace's
// maxActiveSessions rides it); a direct construction (cap 0) keeps
// today's unlimited semantics.
var ErrPiFleetCapReached = errors.New("pi fleet cap reached: every child busy or recently commanded; no evictable victim")

// piCapEvictQuietWindow protects the prompt race at eviction time: a
// child commanded within this window may be between the prompt's
// arrival and its first transcript write (not yet busy, the settle
// contract cannot see it) — killing it mid-prompt loses the turn. The
// reap's idleTTL is too long for a cap eviction (a fleet of recently
// active children would refuse), so the cap uses its own short window:
// children idle longer than this are evictable even if a command
// landed recently.
const piCapEvictQuietWindow = 30 * time.Second

// piSessionHandle is one addressable platform session under a policy.
type piSessionHandle interface {
	// Call issues one RPC command against the session's process,
	// returning the envelope's data member (a success=false envelope
	// returns the response's error message as the Go error).
	Call(ctx context.Context, command map[string]any) (result []byte, err error)
	// CallRaw issues one RPC command and returns the child's response
	// record VERBATIM — the complete response envelope. The bridge's
	// dumb-pipe contract (S4): the API-side transport decodes the
	// envelope itself, so the verdict and error text must cross the
	// wire intact.
	CallRaw(ctx context.Context, command map[string]any) (result []byte, err error)
	// Generation is the child epoch (bumped every respawn — the #1632
	// generation contract: a new generation must not inherit the dead
	// one's unhealthy episode).
	Generation() uint64
	// Restarts is the lifetime crash/respawn count of this session's
	// process (diagnostic parity with managedProcess).
	Restarts() int
}

// piProcessPolicy is the §1.4 internal interface. Exactly two
// production implementations exist (processPerSessionPolicy,
// singleProcessPolicy); tests may fake it.
type piProcessPolicy interface {
	// Attach returns the handle for a platform session id, spawning or
	// switching as the policy dictates.
	Attach(ctx context.Context, sessionID string) (piSessionHandle, error)
	// Release drops the policy's hold on a session (idle reaping,
	// shutdown). The session's persisted files are untouched.
	Release(sessionID string)
	// Snapshot renders the statusz parity surface across all sessions
	// the policy knows (live + remembered + session-dir scan).
	Snapshot() harnessStatusSnapshot
	// ReconcileDir folds the session-dir truth (persisted session
	// files) into the state surface — the no-list-sessions-RPC
	// workaround, run by the supervisor's health pass.
	ReconcileDir()
	// HealthPoll runs one #1632-semantics pass over the policy's live
	// children (get_state/get_session_stats corroboration + wedge
	// restart).
	HealthPoll(ctx context.Context)
	// ReapIdle runs one idle-child reap pass (pi_reap.go — the
	// idle-child attach leak fix): releases children no active turn
	// needs. Returns the count released.
	ReapIdle(now time.Time) int
	// Shutdown terminates every child via the rpc.md ladder.
	Shutdown(ctx context.Context) error
}

// supervisedPiChild owns ONE pi child with the managedProcess lifecycle
// model (single supervisor goroutine, sole Wait, intent flags) adapted
// for RPC mode: crash → backoff → respawn with the SAME session id
// (resume), operator stop → the rpc.md shutdown ladder. Session events
// fold into the aggregator under sessionID().
type supervisedPiChild struct {
	cfg piSpawnConfig
	log *zap.Logger
	agg *piStateAggregator
	// sessionOf resolves the session id the pump attributes events to
	// (per-session: fixed at spawn; single: the policy's current id).
	sessionOf func() string

	mu               sync.Mutex
	child            *piChild
	generation       uint64
	restarts         int
	lastRestartAt    time.Time
	stopRequested    bool
	restartRequested bool
	// killRequested marks a stop that is a kill (pi_kill.go): the exit
	// fold leaves the busy episode to ApplyKilled's attested settle.
	killRequested bool
	upCh          chan struct{}
	doneCh        chan struct{}
	started       bool
	// attachedAt stamps the moment this supervised child entered the
	// policy's map (pi_reap.go: the never-prompted grace measures from
	// here — a crash-respawn does NOT reset it, so a crash-looping
	// never-prompted child still drains at grace).
	attachedAt time.Time
	// lastCommandAt stamps the last command that arrived through the
	// HANDLE (the bridge's rpc path — supervisedPiChild.Call/CallRaw).
	// The supervisor's own health polls deliberately bypass the handle
	// (child.Call direct) so they never refresh it: the stamp is the
	// prompt-race guard for the reap sweep, never a liveness source.
	lastCommandAt time.Time
}

func newSupervisedPiChild(cfg piSpawnConfig, log *zap.Logger, agg *piStateAggregator, sessionOf func() string) *supervisedPiChild {
	return &supervisedPiChild{
		cfg:       cfg,
		log:       log.With(zap.String("component", "pi_supervised_child")),
		agg:       agg,
		sessionOf: sessionOf,
		upCh:      make(chan struct{}),
		doneCh:    make(chan struct{}),
	}
}

// start spawns the supervisor goroutine (idempotent).
func (s *supervisedPiChild) start() {
	s.mu.Lock()
	if s.started {
		s.mu.Unlock()
		return
	}
	s.started = true
	s.mu.Unlock()
	go s.supervise()
}

// supervise is the loop: spawn → announce → wait exit → classify →
// backoff/stop. Mirrors managedProcess.supervise's invariants (sole
// Wait, fresh upCh per generation); the health-watchdog restart path
// lives in pi_supervisor.go and calls requestRestart.
func (s *supervisedPiChild) supervise() {
	defer close(s.doneCh)
	for {
		// #2226/#2245 (design 0075 §4.3): the delivery core's
		// BeforeChildSpawn — BOTH pulls, files then env — before every
		// child build (the preSpawn translation: boot delivery +
		// self-heal at each generation). Runs BEFORE s.mu is taken
		// (bounded I/O must not block restart/state readers), and the
		// loop re-checks stopRequested under the lock: a stop landing
		// during the pull returns here instead of spawning a child
		// nothing will reap.
		if pre := s.cfg.beforeSpawn; pre != nil {
			pre()
		}
		// sessionOf is read OUTSIDE s.mu: the single-process policy's
		// closure takes p.mu, and p.mu → s.mu is the established order
		// (Attach holds p.mu across waitLive/Generation).
		sid := s.sessionOf()
		s.mu.Lock()
		if s.stopRequested {
			s.mu.Unlock()
			return
		}
		child := newPiChild(s.cfg, s.log, s.onEvent)
		err := child.start()
		if err != nil {
			s.log.Error("pi child spawn failed", zap.Error(err))
			s.mu.Unlock()
			if !s.backoffSleep() {
				return
			}
			continue
		}
		s.generation++
		gen := s.generation
		// #2619: the generation boundary (GenerationStart voids the dead
		// generation's busy episode) MUST land BEFORE the new child is
		// published. s.child != nil is what waitLive's fast path and
		// currentChild (every Call) read, so the instant it is set an
		// Attach can return and a prompt can reach the child — whose
		// agent_start folds busy=true. Folding the boundary AFTER that
		// (the pre-fix order: publish, unlock, then GenerationStart)
		// wiped THIS generation's in-flight turn, and the idle reap /
		// fleet-cap eviction then read a mid-turn child as idle and
		// killed it. Both agg calls run under s.mu: the aggregator's
		// mutex is a leaf (its hooks fire outside it; nothing on its
		// paths takes s.mu), so s.mu → agg.mu cannot invert.
		s.agg.SetLive(sid, true)
		s.agg.GenerationStart(sid, gen)
		s.child = child
		s.lastRestartAt = time.Now()
		upCh := s.upCh
		s.upCh = make(chan struct{})
		published := s.cfg.afterPublish
		s.mu.Unlock()

		if published != nil {
			published() // test seam: the instant the child is reachable
		}
		close(upCh)

		<-child.exited // sole Wait owner is the child's wait goroutine

		s.mu.Lock()
		stop := s.stopRequested
		restart := s.restartRequested
		killed := s.killRequested
		s.restartRequested = false
		s.child = nil
		s.mu.Unlock()
		if killed {
			// The kill's attested settle (ApplyKilled) folds right after
			// the loop exits; voiding here would silence its turn end.
			s.agg.SetLive(s.sessionOf(), false)
		} else {
			s.agg.ChildExited(s.sessionOf(), time.Now())
		}
		if stop {
			return
		}
		if restart {
			continue // operator/watchdog restart: no backoff
		}
		s.restarts++
		if !s.backoffSleep() {
			return
		}
	}
}

// backoffSleep applies the managedProcess backoff curve and reports
// whether the loop should continue (false once stop was requested).
func (s *supervisedPiChild) backoffSleep() bool {
	s.mu.Lock()
	step := s.restarts
	if step > 5 {
		step = 5
	}
	if !s.lastRestartAt.IsZero() && time.Since(s.lastRestartAt) > 60*time.Second {
		s.restarts = 0
		step = 0
	}
	s.mu.Unlock()
	d := time.Duration(1<<step) * time.Second
	if d > maxBackoffSec*time.Second {
		d = maxBackoffSec * time.Second
	}
	s.log.Warn("pi child exited unexpectedly; respawning", zap.Duration("backoff", d))
	deadline := time.Now().Add(d)
	for time.Now().Before(deadline) {
		s.mu.Lock()
		stop := s.stopRequested
		s.mu.Unlock()
		if stop {
			return false
		}
		time.Sleep(100 * time.Millisecond)
	}
	return true
}

// onEvent folds the child's session events into the aggregator.
func (s *supervisedPiChild) onEvent(rec *piRecord, raw []byte) {
	if sid := s.sessionOf(); sid != "" {
		s.agg.ApplyEvent(sid, rec, raw, time.Now())
	}
}

// currentChild snapshots the live *piChild (nil between generations).
func (s *supervisedPiChild) currentChild() *piChild {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.child
}

// waitLive is Attach's wait: a live child NOW, or the next
// generation's announcement while a respawn is in flight. Waiting on
// the pending upCh when a child is ALREADY up would block until that
// child's death (upCh is per-NEXT-generation by construction — the
// managedProcess swap discipline), so the live check comes first.
func (s *supervisedPiChild) waitLive() bool {
	s.mu.Lock()
	live := s.child != nil
	upCh := s.upCh
	done := s.doneCh
	s.mu.Unlock()
	if live {
		return true
	}
	select {
	case <-upCh:
		return true
	case <-done:
		return false
	}
}

// Call issues a command against the current generation's child.
func (s *supervisedPiChild) Call(ctx context.Context, command map[string]any) ([]byte, error) {
	s.noteExternalCommand()
	child := s.currentChild()
	if child == nil {
		return nil, errors.New("pi child not running")
	}
	return child.Call(ctx, command)
}

// CallRaw issues a command and returns the child's verbatim response
// record (the bridge's dumb-pipe contract — see piSessionHandle).
func (s *supervisedPiChild) CallRaw(ctx context.Context, command map[string]any) ([]byte, error) {
	s.noteExternalCommand()
	child := s.currentChild()
	if child == nil {
		return nil, errors.New("pi child not running")
	}
	return child.CallRaw(ctx, command)
}

// noteExternalCommand stamps the reap sweep's prompt-race guard: a
// command that arrived through the handle marks the child spoken-for
// (pi_reap.go). Called at command ENTRY so an in-flight prompt guards
// the child even before its first transcript write.
func (s *supervisedPiChild) noteExternalCommand() {
	s.mu.Lock()
	s.lastCommandAt = time.Now()
	s.mu.Unlock()
}

// attachTime snapshots the child's map-entry moment (the
// never-prompted grace's clock).
func (s *supervisedPiChild) attachTime() time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.attachedAt
}

// lastCommandTime snapshots the last handle-command moment (the
// prompt-race guard's clock).
func (s *supervisedPiChild) lastCommandTime() time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.lastCommandAt
}

// Generation reports the current generation epoch.
func (s *supervisedPiChild) Generation() uint64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.generation
}

// Restarts reports the lifetime respawn count.
func (s *supervisedPiChild) Restarts() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.restarts
}

// requestRestart signals the loop to respawn without backoff (the
// watchdog path: the restart IS the remedy, not a crash). The ladder
// context is detached from any request context on purpose: the respawn
// must proceed even when the poll that noticed the wedge is long gone.
func (s *supervisedPiChild) requestRestart() {
	s.mu.Lock()
	s.restartRequested = true
	child := s.child
	s.mu.Unlock()
	if child != nil {
		_ = child.Shutdown(context.Background(), 2*time.Second, time.Second) //nolint:contextcheck // deliberate detached ladder
	}
}

// stop runs the rpc.md ladder and waits for the loop to exit.
func (s *supervisedPiChild) stop(ctx context.Context, grace time.Duration) {
	s.mu.Lock()
	if !s.started || s.stopRequested {
		s.mu.Unlock()
		return
	}
	s.stopRequested = true
	child := s.child
	s.mu.Unlock()
	if child != nil {
		_ = child.Shutdown(ctx, grace, 5*time.Second)
	}
	<-s.doneCh
}

// --- session-directory scan (no list-sessions RPC exists — scoping
// §1.1 validated fact: sessions are found by scanning the session dir;
// session-format.md File Location: <timestamp>_<session-id>.jsonl) ---

// piScanSessionDir lists session ids from the session dir's persisted
// files. The timestamp prefix never contains '_', session ids may — so
// the id is everything after the FIRST '_'. Newest file wins on
// duplicates; ordering is deterministic (sorted ids).
func piScanSessionDir(dir string) ([]string, error) {
	entries, err := os.ReadDir(dir) //nolint:gosec // PVC session dir from spawn config
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	seen := make(map[string]time.Time)
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".jsonl") {
			continue
		}
		name := strings.TrimSuffix(e.Name(), ".jsonl")
		i := strings.Index(name, "_")
		if i <= 0 || i == len(name)-1 {
			continue
		}
		id := name[i+1:]
		info, err := e.Info()
		if err != nil {
			continue
		}
		if prev, ok := seen[id]; !ok || info.ModTime().After(prev) {
			seen[id] = info.ModTime()
		}
	}
	ids := make([]string, 0, len(seen))
	for id := range seen {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return ids, nil
}

// piSessionPath resolves the newest persisted file for a session id
// (the single-process policy's switch_session target).
func piSessionPath(dir, sessionID string) (string, error) {
	entries, err := os.ReadDir(dir) //nolint:gosec // PVC session dir from spawn config
	if err != nil {
		return "", err
	}
	var newest string
	var newestMT time.Time
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".jsonl") {
			continue
		}
		name := strings.TrimSuffix(e.Name(), ".jsonl")
		i := strings.Index(name, "_")
		if i <= 0 || name[i+1:] != sessionID {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		if newest == "" || info.ModTime().After(newestMT) {
			newest = filepath.Join(dir, e.Name())
			newestMT = info.ModTime()
		}
	}
	if newest == "" {
		return "", fmt.Errorf("pi session %q has no persisted file under %s", sessionID, dir)
	}
	return newest, nil
}

// piSessionFiles lists EVERY persisted file for a session id (the
// scan's "newest wins on duplicates" means several can exist). A
// missing dir is no files; any other ReadDir failure is returned.
func piSessionFiles(dir, sessionID string) ([]string, error) {
	entries, err := os.ReadDir(dir) //nolint:gosec // PVC session dir from spawn config
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var paths []string
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".jsonl") {
			continue
		}
		name := strings.TrimSuffix(e.Name(), ".jsonl")
		i := strings.Index(name, "_")
		if i <= 0 || name[i+1:] != sessionID {
			continue
		}
		paths = append(paths, filepath.Join(dir, e.Name()))
	}
	return paths, nil
}

// piRemoveSessionFiles unlinks every persisted file for a session id
// and verifies none remains. nil means the session is gone from the
// dir (including "was never there"); an error means the dir could not
// be read, an unlink failed, or a file survived.
func piRemoveSessionFiles(dir, sessionID string) error {
	paths, err := piSessionFiles(dir, sessionID)
	if err != nil {
		return fmt.Errorf("pi session %q: read session dir: %w", sessionID, err)
	}
	var errs []error
	for _, path := range paths {
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) { //nolint:gosec // path is a ReadDir entry joined to the session dir
			errs = append(errs, err)
		}
	}
	if len(errs) > 0 {
		return errors.Join(errs...)
	}
	left, err := piSessionFiles(dir, sessionID)
	if err != nil {
		return fmt.Errorf("pi session %q: re-read session dir: %w", sessionID, err)
	}
	if len(left) > 0 {
		return fmt.Errorf("pi session %q: %d persisted file(s) remain after unlink", sessionID, len(left))
	}
	return nil
}

// processPerSessionPolicy — THE ruling's policy: one persisted child
// per platform session, all state observable, sessions independent.
type processPerSessionPolicy struct {
	base       piSpawnConfig
	log        *zap.Logger
	agg        *piStateAggregator
	sessionDir string

	mu       sync.Mutex
	children map[string]*supervisedPiChild
	// remembered tracks released sessions (last-known idle state stays
	// renderable until the session file disappears).
	remembered map[string]bool
	// sessionEpochs records the last generation each released session's
	// child reached (the 2026-12-13 dedupe loss guard, review round 1):
	// the pi bridge's dedupe ledger is scoped to the child generation,
	// and a RELEASED child's replacement must never re-enter the epoch
	// numbers its predecessor burned — a fresh supervisedPiChild starts
	// at generation 0, so its first spawn would collide with the
	// retained ledger (both "1") and a re-drive of a key the released
	// generation admitted would no-op handled while the queued prompt
	// it keyed died unlanded with the released child (pi's queue is
	// in-memory — the LOST-message anti-pattern). Seeding the
	// replacement past the released epoch makes the bridge's ledger
	// RESET on re-attach: the re-drive re-prompts, at-least-once.
	sessionEpochs map[string]uint64
	// reap is the idle-child sweep's configuration (pi_reap.go). The
	// zero value is UNARMED — direct constructions (the pin families)
	// keep today's semantics; newPiSupervisorFromEnv arms it from the
	// environment.
	reap reapConfig
}

func newProcessPerSessionPolicy(base piSpawnConfig, log *zap.Logger, agg *piStateAggregator) *processPerSessionPolicy {
	return &processPerSessionPolicy{
		base:          base,
		log:           log.With(zap.String("component", "pi_policy_per_session")),
		agg:           agg,
		sessionDir:    base.SessionDir,
		children:      make(map[string]*supervisedPiChild),
		remembered:    make(map[string]bool),
		sessionEpochs: make(map[string]uint64),
	}
}

// childIDs snapshots the attached sessions' ids (the storm pin's
// survivor-set assertion).
func (p *processPerSessionPolicy) childIDs() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	ids := make([]string, 0, len(p.children))
	for id := range p.children {
		ids = append(ids, id)
	}
	return ids
}

// childCount reports the attached-session count (the fleet size —
// the reap pins' observable).
func (p *processPerSessionPolicy) childCount() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.children)
}

// Attach returns (spawning if needed) the session's supervised child.
// The spawn pins --session-id, so a respawn after crash RESUMES the
// persisted session (validated: messageCount and entries survive
// kill -9 + respawn).
//
// C1: a NEW attach at the hard fleet cap first evicts idle victims
// (makeRoomLocked); a fleet of all-busy or all-recently-commanded
// children refuses with ErrPiFleetCapReached — the cap is the one
// bound the re-attach storm cannot outgrow (the incident's leak rode
// activity-keyed TTLs that every attach resets).
func (p *processPerSessionPolicy) Attach(_ context.Context, sessionID string) (piSessionHandle, error) {
	if sessionID == "" {
		return nil, errors.New("pi per-session policy: empty session id")
	}
	p.mu.Lock()
	s, ok := p.children[sessionID]
	var evicted []*supervisedPiChild
	if !ok {
		var refused bool
		evicted, refused = p.makeRoomLocked()
		if refused {
			p.mu.Unlock()
			p.log.Warn("pi fleet cap: attach refused — every child busy or recently commanded",
				zap.String("session", sessionID),
				zap.Int("cap", p.reap.childCap),
				zap.Duration("quiet_window", piCapEvictQuietWindow))
			return nil, ErrPiFleetCapReached
		}
		cfg := p.base
		cfg.SessionID = sessionID
		cfg.Ephemeral = false
		s = newSupervisedPiChild(cfg, p.log, p.agg, func() string { return sessionID })
		// Seed the epoch past a released predecessor's last
		// generation (sessionEpochs — the dedupe loss guard above):
		// BEFORE start() — the supervise loop owns the number from
		// here on, and the first spawn's ++ lands at seed+1, never a
		// number the released child already burned.
		s.generation = p.sessionEpochs[sessionID]
		s.attachedAt = time.Now()
		p.children[sessionID] = s
		s.start()
	}
	if !s.waitLive() {
		p.mu.Unlock()
		p.stopEvicted(sessionID, evicted) //nolint:contextcheck // G118: deliberate — same detached-ladder discipline as the return path above
		return nil, fmt.Errorf("pi per-session policy: session %q supervisor exited", sessionID)
	}
	p.mu.Unlock()
	p.stopEvicted(sessionID, evicted) //nolint:contextcheck // G118: deliberate — the victims' graceful ladders run detached OFF the attach path (the caller's ctx dies with the request; the ladder owns its fresh background context via stop's own discipline, the Release leg's shape)
	return s, nil
}

// makeRoomLocked enforces the hard fleet cap at attach (C1): when the
// fleet is at cap, non-busy children past the quiet window are evicted
// — never-commanded first, then oldest-commanded, then oldest-attached,
// with a deterministic id tie-break (the reap's diffable-drain
// discipline) — until one slot is free for the caller's spawn. The
// victims leave the map UNDER the lock (the serialization point: two
// racing attaches cannot both evict the same child) and their graceful
// stops run AFTER the unlock (Release's discipline: never hold the
// policy lock across the ~15s ladder). The busy truth is the
// aggregator's settle contract (busySessions) read under the policy
// lock — the same under-lock consult the reap's re-read establishes as
// safe; a fleet of all-busy children refuses rather than killing a
// mid-turn for capacity.
func (p *processPerSessionPolicy) makeRoomLocked() ([]*supervisedPiChild, bool) {
	fleetCap := p.reap.childCap
	if fleetCap <= 0 || len(p.children) < fleetCap {
		return nil, false
	}
	busy := p.agg.unreleasableSessions()
	now := time.Now()
	type capVictim struct {
		id    string
		child *supervisedPiChild
		cmdAt time.Time
		attAt time.Time
	}
	victims := make([]capVictim, 0, len(p.children))
	for id, s := range p.children {
		if busy[id] {
			continue // an in-flight turn, or a child holding queued input, is never killed for capacity
		}
		cmdAt := s.lastCommandTime()
		if !cmdAt.IsZero() && now.Sub(cmdAt) < piCapEvictQuietWindow {
			continue // the prompt-race guard: a recently commanded child may be mid-prompt
		}
		victims = append(victims, capVictim{id, s, cmdAt, s.attachTime()})
	}
	sort.Slice(victims, func(i, j int) bool {
		a, b := victims[i], victims[j]
		if !a.cmdAt.IsZero() || !b.cmdAt.IsZero() {
			if a.cmdAt.IsZero() != b.cmdAt.IsZero() {
				return a.cmdAt.IsZero() // never-commanded children evict first
			}
			if !a.cmdAt.Equal(b.cmdAt) {
				return a.cmdAt.Before(b.cmdAt)
			}
		}
		if !a.attAt.Equal(b.attAt) {
			return a.attAt.Before(b.attAt)
		}
		return a.id < b.id
	})
	need := len(p.children) - fleetCap + 1
	if len(victims) < need {
		return nil, true // every child busy or quiet-window protected: refuse
	}
	out := make([]*supervisedPiChild, 0, need)
	for _, v := range victims[:need] {
		delete(p.children, v.id)
		p.remembered[v.id] = true
		p.sessionEpochs[v.id] = v.child.Generation()
		out = append(out, v.child)
	}
	return out, false
}

// stopEvicted runs the evicted children's graceful ladder OFF the
// policy lock, in the background (the map removal above already
// serialized the eviction — no new attach can reach the victims; the
// ladder's ~15s worst case must not stall the caller's attach). The
// originating session id rides the log line so the eviction is
// attributable ("s-three's attach evicted s-one").
func (p *processPerSessionPolicy) stopEvicted(requested string, victims []*supervisedPiChild) {
	if len(victims) == 0 {
		return
	}
	go func() {
		var wg sync.WaitGroup
		for _, v := range victims {
			wg.Add(1)
			go func(v *supervisedPiChild) {
				defer wg.Done()
				p.log.Info("pi fleet cap: evicted idle child (LRU; re-attach on demand)",
					zap.String("requested_session", requested),
					zap.String("session", v.sessionOf()),
					zap.Time("last_command", v.lastCommandTime()))
				v.stop(context.Background(), 10*time.Second)
			}(v)
		}
		wg.Wait()
	}()
}

// Release stops the session's child; the aggregator cell stays as the
// last-known (idle) truth until Forget. The child's last generation is
// recorded in sessionEpochs (the dedupe loss guard — see Attach): a
// re-attach's replacement seeds past it, so the pi bridge's
// generation-scoped dedupe ledger RESETS instead of colliding with the
// released child's numbers while its queued prompts died unlanded.
func (p *processPerSessionPolicy) Release(sessionID string) {
	p.mu.Lock()
	s, ok := p.children[sessionID]
	if ok {
		delete(p.children, sessionID)
		p.remembered[sessionID] = true
		p.sessionEpochs[sessionID] = s.Generation()
	}
	p.mu.Unlock()
	if ok {
		s.stop(context.Background(), 10*time.Second)
	}
}

// Snapshot renders parity over live + remembered sessions (the dir
// scan is ReconcileDir's job — a snapshot must not do I/O; the health
// pass reconciles before anyone snapshots).
func (p *processPerSessionPolicy) Snapshot() harnessStatusSnapshot {
	return p.agg.Snapshot(time.Now())
}

// Shutdown stops every child (rpc.md ladder per child, parallel).
func (p *processPerSessionPolicy) Shutdown(ctx context.Context) error {
	p.mu.Lock()
	kids := make([]*supervisedPiChild, 0, len(p.children))
	for _, s := range p.children {
		kids = append(kids, s)
	}
	p.children = make(map[string]*supervisedPiChild)
	p.mu.Unlock()
	var wg sync.WaitGroup
	for _, s := range kids {
		wg.Add(1)
		go func(s *supervisedPiChild) {
			defer wg.Done()
			s.stop(ctx, 15*time.Second)
		}(s)
	}
	wg.Wait()
	return nil
}

// singleProcessPolicy — the cost-bounded alternative: ONE child, the
// active session switched via switch_session. Busy-state for other
// sessions is unobservable (the recorded limitation; it is why the
// ruling did not choose it).
type singleProcessPolicy struct {
	base       piSpawnConfig
	log        *zap.Logger
	agg        *piStateAggregator
	sessionDir string

	mu      sync.Mutex
	child   *supervisedPiChild
	current string
	// switchMu serializes session switches and is NEVER taken by the
	// event pump: the blocking switch_session RPC runs WITHOUT p.mu
	// held (the pump's sessionOf closure takes p.mu on every event —
	// holding it across the call would stall the sole response
	// deliverer mid-switch, the review finding).
	switchMu sync.Mutex
}

func newSingleProcessPolicy(base piSpawnConfig, log *zap.Logger, agg *piStateAggregator) *singleProcessPolicy {
	cfg := base
	cfg.Ephemeral = true // in-memory current session; Attach switches
	cfg.SessionID = ""
	return &singleProcessPolicy{
		base:       cfg,
		log:        log.With(zap.String("component", "pi_policy_single")),
		agg:        agg,
		sessionDir: base.SessionDir,
	}
}

// Attach switches the one child onto the requested session.
func (p *singleProcessPolicy) Attach(ctx context.Context, sessionID string) (piSessionHandle, error) {
	if sessionID == "" {
		return nil, errors.New("pi single-process policy: empty session id")
	}
	p.mu.Lock()
	p.ensureStartedLocked()
	child := p.child
	p.mu.Unlock()
	if !child.waitLive() {
		return nil, errors.New("pi single-process policy: supervisor exited")
	}
	p.switchMu.Lock()
	defer p.switchMu.Unlock()

	p.mu.Lock()
	if p.current == sessionID {
		p.mu.Unlock()
		return child, nil
	}
	if st := p.agg.Snapshot(time.Now()); st.SessionsActive > 0 {
		p.mu.Unlock()
		return nil, errPiBusySwitch
	}
	path, err := piSessionPath(p.sessionDir, sessionID)
	p.mu.Unlock()
	if err != nil {
		return nil, err
	}
	// The blocking switch_session Call runs WITHOUT p.mu: the pump's
	// sessionOf closure keeps flowing (events in flight during the
	// switch attribute to the OLD session until p.current updates
	// below — the GenerationStart there marks the boundary).
	if _, err := child.Call(ctx, map[string]any{
		"type": "switch_session", "sessionPath": path,
	}); err != nil {
		return nil, fmt.Errorf("pi switch_session: %w", err)
	}
	p.mu.Lock()
	p.current = sessionID
	p.agg.GenerationStart(sessionID, child.Generation())
	p.mu.Unlock()
	return child, nil
}

// ensureStartedLocked spawns the singleton child on first use.
func (p *singleProcessPolicy) ensureStartedLocked() {
	if p.child != nil {
		return
	}
	p.child = newSupervisedPiChild(p.base, p.log, p.agg, func() string {
		p.mu.Lock()
		defer p.mu.Unlock()
		return p.current
	})
	p.child.start()
}

// Release is a no-op: the singleton keeps running (the policy's cost
// argument IS one process; per-session Release semantics do not apply).
func (p *singleProcessPolicy) Release(string) {}

// Snapshot renders the ACTIVE session's truth (other sessions have
// none here — the recorded limitation, stated honestly).
func (p *singleProcessPolicy) Snapshot() harnessStatusSnapshot {
	return p.agg.Snapshot(time.Now())
}

// Shutdown stops the singleton via the rpc.md ladder.
func (p *singleProcessPolicy) Shutdown(ctx context.Context) error {
	p.mu.Lock()
	child := p.child
	p.child = nil
	p.mu.Unlock()
	if child != nil {
		child.stop(ctx, 15*time.Second)
	}
	return nil
}
