// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

// turn_resume_pi.go — #2222 gap 4: the pi twin of #1732's turn-resume
// supervisor (turn_resume.go). On opencode, a severed provider stream
// still emits a wire event (assistant finish "unknown", no
// session.error) the tracker feeds the supervisor; a pi pod's mid-turn
// restart emits NOTHING — the per-session event stream dies with the
// child, the aggregator state dies with the main container, and the
// only witness that survives is the durable harness state: the
// session .jsonl file. This supervisor therefore DETECTS by scanning
// that state (pi.ReadTurnTail — the durable-tail classifier) and
// RE-DRIVES with the same single bounded prompt (#1732's shape):
// the fixed audit text, admit-and-schedule, one per session per
// window.
//
// Parity ledger (the opencode supervisor's rules, carried across):
//
//   - the RESUME text is TurnResumeText, verbatim — the same
//     user-visible audit line (infra-loss never masquerades as silent
//     user action; the transcript stays the audit surface);
//   - the BOUNDS are the same constants: ResumeCooldown spacing and
//     the ResumeHourlyCap rolling-hour budget — a crash-looping pod
//     can never hot-loop resumes;
//   - the KILL-SWITCH is the same env knob (AGENTD_TURN_AUTO_RESUME=0,
//     gated at the sidecar's arming site beside the opencode legs);
//   - the METRIC is the same counter (workspace_agentd_turn_resumes_
//     total);
//   - USER ABORTS never resume: on pi the abort marker is DURABLE (the
//     assistant entry's stopReason "aborted"), so the rule needs no
//     event ledger — the classifier reads it off the tail;
//   - the SUCCESS ledger stamps only successful prompts; the FAILURE
//     arm carries its own ledger (#2045 R4's twin, scan-cadence
//     shaped): a failed prompt backs off one full ResumeCooldown (the
//     scan would otherwise re-admit every 30s — the hot loop), the
//     rolling-hour failure count mirrors the success cap, and the
//     cap-th failure escalates to ERROR with wedge_suspect=true and
//     feeds the admission canary (timeout-class failures also feed
//     the strike ring, exactly as turn_resume.go's resume does).
//
// Where the harnesses differ (and why):
//
//   - DETECTION is scan-based, not event-fed: an interruption produces
//     no events on pi — the stream's death IS the interruption. The
//     scan runs once after the bridge first answers (the boot leg —
//     the pod-restart case: the sidecar boots before the main
//     container's bridge is up, so the leg waits, bounded), then on a
//     slow cadence (the main-container-restart case: a pi pod's
//     generation signal never fires — the supervisor-status ChildPID
//     is always 0 on per-session pi, so the cadence pass is the only
//     restart window a surviving sidecar observes).
//   - the scan never attaches children: the list is the bridge's
//     session-dir scan and the classification is the file read (the
//     #2165 pump ruling — a per-row child is ~79 MiB); a session file
//     whose mtime is unchanged since its last CLEAN classification is
//     not re-read (the steady-state pass lists and reads nothing).
//
// The race window the opencode supervisor does not have: a turn that
// STARTS between the file read and the live-status gate reads
// tail=user with busy not yet folded. The fire-time re-check (one
// live /v1/pi/status read inside resume, after the scan's gate)
// narrows it to the persist→agent_start gap (sub-millisecond in the
// child's own run-start sequence), and a prompt that slips through
// lands queued behind the live turn — the same class as the tracker's
// accepted micro-race (session_tracker.go, onOpencodeGenerationStart).

import (
	"context"
	"sync"
	"time"

	"go.uber.org/zap"

	"github.com/lenaxia/llmsafespaces/pkg/agent/pi"
	"github.com/lenaxia/llmsafespaces/pkg/session"
)

// piTurnResumeBootWait bounds the boot leg's wait for the main
// container's bridge (the kubelet starts it after this sidecar's
// startup probe — the first scan cannot assume it). Expired: one loud
// warn and the cadence leg owns later windows. A var (the
// piAdmitterTimeoutBudget injectability discipline) so the pins drive
// the deadline→cadence hand-off without a 5-minute wait.
var piTurnResumeBootWait = 5 * time.Minute

// piTurnResumeBootTick is the boot leg's bridge retry spacing (var:
// same injectability seam).
var piTurnResumeBootTick = 2 * time.Second

// piTurnResumeScanInterval is the steady-state cadence: how often the
// durable tails are re-derived. Slow by design — this is the
// restart-window watcher for a surviving sidecar, not a liveness poll
// (the bounds make misses cheap: the mtime gate reads nothing, and a
// missed window is only one interval late). Var for the same seam.
var piTurnResumeScanInterval = 30 * time.Second

// piTurnResumeScanBudget bounds one whole pass (list + file reads +
// resume prompts); sessions beyond the budget retry next pass.
const piTurnResumeScanBudget = 30 * time.Second

// piTurnResumePromptBudget bounds one resume prompt (child attach +
// the admit-and-schedule RPC — not the turn: SendAsync never waits
// for the settle).
const piTurnResumePromptBudget = 30 * time.Second

// piTurnResumeMaxTailAge bounds the interrupted tail's staleness: the
// interruption is tied to a restart, and the scan lands within one
// boot/restart of it (the constants above bound that distance to
// minutes). A tail older than this is a turn the user left behind
// days ago — surfacing an auto-resume for it now would be surprise,
// not parity (the opencode supervisor fires only on live turn-ends;
// this window is the honest freshness analog).
const piTurnResumeMaxTailAge = 30 * time.Minute

// piTurnResumeSupervisor owns the scan + the bounded re-drive.
type piTurnResumeSupervisor struct {
	// seam is the pi authority's seam: the adapter (file read +
	// admit-and-schedule prompt), the bootstrap feed arm (the pump
	// subscription before the prompt — the first-turn fix's
	// discipline), and the poller-store busy fallback.
	seam *piAuthoritySeam
	// status is the live busy read (the bridge's /v1/pi/status — the
	// aggregator's own truth, fresher than the 5s poller store).
	status *pi.StatusClient
	// watch is the #2045 prompt-path admission canary, the opencode
	// supervisor's twin: timeout-class prompt failures feed the strike
	// ring, and the give-up escalates with the wedge-suspect marker.
	// Defaults to the process-wide pkgAdmissionWatch; injectable for
	// tests (the newTurnResumeSupervisorWithWatch discipline).
	watch *admissionWatch
	// now is the clock seam (tests).
	now func() time.Time

	// scanMu serializes passes (the boot leg vs the cadence leg).
	scanMu sync.Mutex
	// storeFailing dedups the store-read warns (a down bridge warns
	// once per outage, not per pass).
	storeFailing bool

	// mu guards the per-session ledgers.
	mu    sync.Mutex
	state map[string]*piTurnResumeSession
	memo  map[string]piTurnTailMemo

	// credResolver/credGetenv: same credential-readiness seam as
	// turnResumeSupervisor's (turn_resume.go) -- nil uses the real AWS
	// SDK chain and the real os.Getenv binding. Injectable for tests.
	credResolver awsCredentialsResolver
	credGetenv   func(string) string

	// turnCuts is the authority's durable in-flight turn record
	// (sessionstate/turncut.go): the boot leg's authoritative cut set,
	// and the user-Stop latch every resume honors. Nil = not wired.
	turnCuts turnCutJournal
}

// piTurnResumeSession is one session's resume ledger (the #1732
// shape: cooldown spacing + a rolling-hour budget) plus the R4
// failure ledger the scan cadence needs (the opencode twin retries
// only on the NEXT interrupted turn; a scan re-attempts every pass,
// so a persistently-failing prompt must back off and eventually give
// up loudly, never hot-loop).
type piTurnResumeSession struct {
	lastResumeAt time.Time
	resumes      []time.Time
	// lastPromptFailureAt stamps the last failed prompt; a failure
	// backs off one full ResumeCooldown (the bridge is likely still
	// wedged — retrying into it every 30s is the hot loop).
	lastPromptFailureAt time.Time
	// promptFailures is the rolling-hour failure ledger; the
	// ResumeHourlyCap-th failure inside the hour is the give-up
	// (ERROR with wedge_suspect + the canary suspect — the #2045 R4
	// escalation's scan-cadence shape: attempts, successful or not,
	// are bounded by the SAME cap).
	promptFailures []time.Time
}

// piTurnTailMemo is the mtime gate's memory: the last classification
// for one session. A clean verdict with an unchanged file is not
// re-read; an interrupted verdict always is (the retry arm).
type piTurnTailMemo struct {
	kind        pi.TurnTailKind
	interrupted bool
	modifiedAt  time.Time
}

// newPiTurnResumeSupervisor constructs the supervisor over the
// sidecar's pi seam. bridgePassword is the workspace password the
// bridge's Basic gate (and the status route behind it) checks.
func newPiTurnResumeSupervisor(seam *piAuthoritySeam, bridgePassword string) *piTurnResumeSupervisor {
	return &piTurnResumeSupervisor{
		seam:   seam,
		status: pi.NewStatusClient(getAgentAddr(), bridgePassword, log),
		watch:  pkgAdmissionWatch,
		now:    time.Now,
		state:  map[string]*piTurnResumeSession{},
		memo:   map[string]piTurnTailMemo{},
	}
}

// startPiTurnResumeSupervisor arms the supervisor's legs: the boot
// leg (wait for the bridge, bounded, then one scan) and the cadence
// leg (the steady-state watcher). The kill-switch is checked at the
// sidecar's arming site (sidecar_mode.go) beside the opencode legs —
// this function starts unconditionally so tests drive the legs
// directly.
func startPiTurnResumeSupervisor(ctx context.Context, wg *sync.WaitGroup, seam *piAuthoritySeam, bridgePassword string, cuts turnCutJournal) *piTurnResumeSupervisor {
	sup := newPiTurnResumeSupervisor(seam, bridgePassword)
	sup.turnCuts = cuts
	wg.Add(1)
	go func() {
		defer wg.Done()
		deadline := time.Now().Add(piTurnResumeBootWait)
		cutsDone := false
		for {
			if ctx.Err() != nil {
				return
			}
			scanCtx, cancel := context.WithTimeout(ctx, piTurnResumeScanBudget)
			if !cutsDone {
				// The authoritative arm first: the turns the previous
				// process was running at its death, whatever the tail
				// shows (an aborted marker included). The tail scan
				// below is the fallback net.
				cutsDone = sup.ReplayTurnCuts(scanCtx)
			}
			storeOK := sup.Scan(scanCtx)
			cancel()
			if storeOK {
				break // the boot scan ran
			}
			if time.Now().After(deadline) {
				log.Warn("pi turn auto-resume: the bridge never answered within the boot wait — the boot scan is skipped; the cadence pass owns later windows",
					zap.Duration("waited", piTurnResumeBootWait))
				break
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(piTurnResumeBootTick):
			}
		}
		tick := time.NewTicker(piTurnResumeScanInterval)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
				scanCtx, cancel := context.WithTimeout(ctx, piTurnResumeScanBudget)
				sup.Scan(scanCtx)
				cancel()
			}
		}
	}()
	return sup
}

// Scan runs one detection pass: list the session store (the bridge's
// dir scan — no attach), classify every changed-or-interrupted tail,
// and fire the bounded resume for the fresh interrupted ones. Returns
// whether the store read succeeded (the boot leg's retry signal; a
// failed pass warns once per outage).
func (s *piTurnResumeSupervisor) Scan(ctx context.Context) bool {
	s.scanMu.Lock()
	defer s.scanMu.Unlock()
	files, err := s.seam.transport.ListSessionFiles(ctx, "", "")
	if err != nil {
		s.noteStoreFailure(err)
		return false
	}
	s.noteStoreOK()
	busy := s.liveBusy(ctx)
	for _, f := range files {
		if ctx.Err() != nil {
			return true
		}
		if s.skipUnchanged(f) {
			continue
		}
		tail, err := s.seam.adapter.ReadTurnTail(ctx, "", "", f.ID)
		if err != nil {
			// File-level failure (gone between list and read, torn
			// stream): skip, no memo — the next pass re-reads it.
			s.forgetMemo(f.ID)
			continue
		}
		interrupted := tail.Interrupted
		if interrupted && s.turnCuts != nil && s.turnCuts.TurnStopped(f.ID) {
			// A user Stop is latched on this turn (one that raced the
			// admission leaves the same dangling user entry a cut does):
			// never re-driven.
			interrupted = false
		}
		if interrupted && s.now().Sub(tail.LastAt) > piTurnResumeMaxTailAge {
			// Stale: mtime-gate the verdict. A stale tail can only
			// become fresh via a new file write, and any write moves
			// the mtime — the gate re-reads exactly then, never on
			// the cadence.
			interrupted = false
		}
		s.noteMemo(f.ID, piTurnTailMemo{kind: tail.Kind, interrupted: interrupted, modifiedAt: f.ModifiedAt})
		if !interrupted {
			continue
		}
		if sessionStatusSaysBusy(busy[f.ID]) {
			// A live turn is running — never double-prompt. The memo
			// STAYS interrupted (always re-read): a main-container
			// restart can freeze the file mid-turn with this sidecar
			// — and its memo — alive; only the re-read arm detects
			// that the turn never resumed (the mtime never moves
			// again).
			continue
		}
		s.resume(ctx, f.ID)
	}
	return true
}

// liveBusy reads the bridge's live session→status map (the
// aggregator's truth — fresher than the 5s poller store). A failed
// read falls back to the seam's poller-store map (degraded but
// honest); an absent busy map is no busy evidence, never a probe.
func (s *piTurnResumeSupervisor) liveBusy(ctx context.Context) map[string]string {
	busy, err := s.status.GetSessionStatuses(ctx)
	if err == nil {
		return busy
	}
	if s.seam.busy != nil {
		return s.seam.busy(ctx)
	}
	return nil
}

// skipUnchanged applies the mtime gate: a session whose file has not
// changed since its last CLEAN classification is not re-read. An
// interrupted verdict is always re-read (the retry arm after a failed
// prompt, and the re-classification after a resume changes the file).
func (s *piTurnResumeSupervisor) skipUnchanged(f pi.SessionFileMeta) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	m, ok := s.memo[f.ID]
	return ok && !m.interrupted && !f.ModifiedAt.After(m.modifiedAt)
}

func (s *piTurnResumeSupervisor) noteMemo(sessionID string, m piTurnTailMemo) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.memo[sessionID] = m
}

func (s *piTurnResumeSupervisor) forgetMemo(sessionID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.memo, sessionID)
}

func (s *piTurnResumeSupervisor) noteStoreFailure(err error) {
	s.mu.Lock()
	first := !s.storeFailing
	s.storeFailing = true
	s.mu.Unlock()
	if first {
		log.Warn("pi turn auto-resume: session store read failed — scans paused until the bridge answers",
			zap.Error(err))
	}
}

func (s *piTurnResumeSupervisor) noteStoreOK() {
	s.mu.Lock()
	s.storeFailing = false
	s.mu.Unlock()
}

// awaitRuntimeCredentialReadiness is resume's credential gate, the
// pi twin of turnResumeSupervisor.awaitRuntimeCredentialReadiness
// (turn_resume.go) -- same seam, same shared bounded-retry contract
// (awaitRuntimeCredentialReadinessBounded, credential_readiness.go).
// Kept as a separate method (not shared) because the two supervisors
// have no common embedding; the retry logic itself IS shared, via the
// helper both call into.
//
// Unlike opencode's twin, pi's resume(ctx, sessionID) genuinely owns a
// real caller ctx (the scan pass's own budget) -- threaded through
// rather than fabricating a background one. The bounded retry loop
// respects that ctx's cancellation (scan-budget expiry mid-wait returns
// promptly, same as a single check always did).
func (s *piTurnResumeSupervisor) awaitRuntimeCredentialReadiness(ctx context.Context) {
	getenv := s.credGetenv
	if getenv == nil {
		getenv = credentialReadinessGetenv
	}
	awaitRuntimeCredentialReadinessBounded(ctx, s.credResolver, getenv, "pi turn auto-resume")
}

// resume fires the single bounded re-prompt (the #1732 shape:
// admit-and-schedule — a success stamps the resume ledger, a failure
// stamps the backoff + attempt ledger). The fire-time live-status
// re-check narrows the started-turn race to the child's own
// persist→agent_start gap; the bootstrap feed arms the pump's
// subscription BEFORE the prompt so the resumed turn's records reach
// the authority's ordered ABI stream — the user-visible surface —
// from the first line.
//
// Credential gate: pi's poll loop calls this for the entire lifetime
// of the agentd process (every scan cadence tick, not just at boot) —
// the same #2499-class race opencode's resumeWithID (turn_resume.go)
// was found to still have post-boot applies here identically. One
// short, bounded check before firing; never drops the resume on a
// failed check.
func (s *piTurnResumeSupervisor) resume(ctx context.Context, sessionID string) bool {
	if s.turnCuts != nil && s.turnCuts.TurnStopped(sessionID) {
		log.Info("pi turn auto-resume skipped: the user stopped this turn — a Stop is never overridden by an automatic resume",
			zap.String("sessionID", sessionID))
		return false
	}
	s.awaitRuntimeCredentialReadiness(ctx)
	now := s.now()
	s.mu.Lock()
	st := s.stateForLocked(sessionID)
	eligible := s.eligibleLocked(st, now)
	s.mu.Unlock()
	if !eligible {
		return false
	}
	// The prompt's budget derives from the scan's ctx (the contextcheck
	// discipline — a detached context.Background() is the #2045 class):
	// a scan-budget expiry mid-prompt aborts it and the failure ledger
	// below owns the backoff.
	promptCtx, cancel := context.WithTimeout(ctx, piTurnResumePromptBudget)
	defer cancel()
	// Fire-time re-check: a turn that started since the scan's gate
	// must not be double-prompted.
	if live, err := s.status.GetSessionStatuses(promptCtx); err == nil && sessionStatusSaysBusy(live[sessionID]) {
		return false
	}
	if s.seam.bootstrapFeed != nil {
		s.seam.bootstrapFeed(promptCtx, sessionID)
	}
	if _, err := s.seam.adapter.SendAsync(promptCtx, "", "", sessionID, TurnResumeText, session.SendOpts{}); err != nil {
		s.notePromptFailure(sessionID, err)
		return false
	}
	s.noteResume(sessionID)
	return true
}

// ReplayTurnCuts is the boot leg's authoritative arm: every turn the
// authority's durable record says the previous process was running at
// its death (or saw aborted inside the attribution window) is re-driven
// once, whatever the durable tail shows — pi writes the same
// stopReason "aborted" for the cut's shutdown as for a user's Stop, so
// the tail classifier alone would skip it. The record already excludes
// turns a user stopped and turns an earlier boot claimed. Returns false
// only while the bridge's live status cannot be read (the boot leg
// retries); a session the bridge reports busy is left alone (a live
// turn superseded the cut).
func (s *piTurnResumeSupervisor) ReplayTurnCuts(ctx context.Context) bool {
	if s.turnCuts == nil {
		return true
	}
	cuts := s.turnCuts.BootTurnCuts()
	if len(cuts) == 0 {
		return true
	}
	busy, err := s.status.GetSessionStatuses(ctx)
	if err != nil {
		return false
	}
	for _, c := range cuts {
		if ctx.Err() != nil {
			return true
		}
		if sessionStatusSaysBusy(busy[c.SessionID]) {
			continue
		}
		if !s.turnCuts.BeginTurnCutReplay(c.SessionID) {
			continue
		}
		fired := s.resume(ctx, c.SessionID)
		s.turnCuts.FinishTurnCutReplay(c.SessionID, fired)
		log.Info("pi turn boot replay: restart-cut turn adjudicated from the in-flight record",
			zap.String("sessionID", c.SessionID), zap.Bool("runningAtCut", c.EndedAt.IsZero()),
			zap.String("endCode", c.EndCode), zap.Bool("fired", fired))
	}
	return true
}

// eligibleLocked applies the cooldown + rolling-hour budget (the
// opencode supervisor's constants, verbatim), plus the FAILURE backoff:
// a failed prompt stamps a full ResumeCooldown before the next attempt
// — the scan cadence (30s) would otherwise re-admit a wedged bridge
// every pass (the r1 review's hot-loop finding: ~60
// attach-and-fail attempts per session against the same dead bridge).
// Caller holds s.mu.
func (s *piTurnResumeSupervisor) eligibleLocked(st *piTurnResumeSession, now time.Time) bool {
	if !st.lastResumeAt.IsZero() && now.Sub(st.lastResumeAt) < ResumeCooldown {
		return false
	}
	if !st.lastPromptFailureAt.IsZero() && now.Sub(st.lastPromptFailureAt) < ResumeCooldown {
		return false
	}
	kept := st.resumes[:0]
	for _, at := range st.resumes {
		if now.Sub(at) < time.Hour {
			kept = append(kept, at)
		}
	}
	st.resumes = kept
	keptF := st.promptFailures[:0]
	for _, at := range st.promptFailures {
		if now.Sub(at) < time.Hour {
			keptF = append(keptF, at)
		}
	}
	st.promptFailures = keptF
	// One ledger of ATTEMPTS: successes and failures share the hourly
	// cap (the give-up bound — a persistently failing bridge exhausts
	// the same budget a healthy one does, never an open-ended retry).
	return len(st.resumes)+len(st.promptFailures) < ResumeHourlyCap
}

// notePromptFailure records one failed re-prompt: the backoff stamp
// (eligibleLocked's cooldown leg), the hourly attempt ledger, and the
// #2045 R4 escalation — a timeout-class failure feeds the admission
// canary (strike ring), and the SESSION-GIVE-UP (attempts at the cap,
// all failed) escalates to ERROR with wedge_suspect=true plus the
// suspects counter, mirroring turn_resume.go's repeated-failure arm.
// The warn stays a Warn (never silent), but the give-up is loud.
func (s *piTurnResumeSupervisor) notePromptFailure(sessionID string, err error) {
	s.mu.Lock()
	st := s.stateForLocked(sessionID)
	now := s.now()
	st.lastPromptFailureAt = now
	st.promptFailures = append(st.promptFailures, now)
	gaveUp := len(st.promptFailures) >= ResumeHourlyCap
	s.mu.Unlock()
	if classified := classifyAdmission(sessionID, err); classified != nil && s.watch != nil {
		s.watch.record(classified)
	}
	if gaveUp {
		log.Error("pi turn auto-resume gave up — the prompt path is failing repeatedly (attempts at the hourly cap, all failed — session wedge-suspect)",
			zap.String("sessionID", sessionID),
			zap.Bool("wedge_suspect", true),
			zap.Error(err))
		if s.watch != nil {
			s.watch.noteSuspect(sessionID)
		}
		return
	}
	log.Warn("pi turn auto-resume prompt failed (backing off one cooldown; the give-up bound is the shared hourly attempt cap)",
		zap.String("sessionID", sessionID), zap.Error(err))
}

// noteResume stamps the ledger (a fired resume) and the shared
// metric.
func (s *piTurnResumeSupervisor) noteResume(sessionID string) {
	s.mu.Lock()
	st := s.stateForLocked(sessionID)
	now := s.now()
	st.lastResumeAt = now
	st.resumes = append(st.resumes, now)
	s.mu.Unlock()
	log.Info("pi turn auto-resume fired (roll-classified loss detected from the durable session tail)",
		zap.String("sessionID", sessionID),
		zap.String("resumeText", TurnResumeText))
	pkgOpsMetrics.RecordTurnResume(workspaceIDFromEnv())
}

func (s *piTurnResumeSupervisor) stateForLocked(sessionID string) *piTurnResumeSession {
	st, ok := s.state[sessionID]
	if !ok {
		st = &piTurnResumeSession{}
		s.state[sessionID] = st
	}
	return st
}
