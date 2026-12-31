// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

// pi_reap.go — the idle-child reap sweep: the supervisor releases a
// child no active turn or live subscriber NEEDS (#2265's follow-up, the
// idle-child attach leak — tsk-heavy-igloo-speeds).
//
// THE LEAK (re-measured on the incident pod, 2026-12-11 05:2x): 54
// live `pi --mode rpc` children (~88 MiB RSS avg, ~4.7 GiB total)
// where 47 had NO transcript file at all — spawned by the bridge's
// SSE default-attach (pi_bridge.go handleSessionEvents attaches on
// every subscribe: the frontend reconnect storm at pod boot re-attaches
// the whole sidebar, 21 children within 90s of the 04:00 boot, 21 more
// at 04:40) and by create_session calls whose prompt never landed
// (board worker spawn churn). Admission control (#2265 M2/M3) bounds
// NEW claims but nothing ever SHRINKS the live fleet: archive sets a
// platform marker, a never-prompted child never sees a command, and
// the population regrows within minutes of every pod boot.
//
// THE SWEEP (this file, the per-session policy layer): one pass per
// healthPass tick releases every attached child that satisfies ALL of:
//
//   - NOT busy — the aggregator's settle-contract busy truth (an
//     in-flight turn is never reaped; agent_settled is the only idle
//     transition, pi_state.go's recorded contract);
//   - no queued input — pi's steering/follow-up queue is in memory
//     only, and after an abort the child sits idle holding the
//     re-queued messages; releasing it would drop them
//     (tsk-level-seasoning-seizes);
//   - no recent command — a command that arrived through the handle
//     (the bridge's rpc path) within the window marks the child
//     spoken-for. This is the prompt-race guard: between the prompt's
//     arrival and its first transcript write the child is not yet busy
//     and the transcript is not yet fresh — without this guard the
//     sweep could reap a child mid-prompt. The supervisor's own health
//     polls deliberately do NOT stamp it (they go straight to the
//     child, never through the handle) or the fleet would never idle;
//   - no transcript writes — the session's persisted .jsonl mtime is
//     older than the idle TTL (a never-written transcript means the
//     prompt never arrived);
//   - the never-prompted grace — a child with NO transcript file is
//     measured from its attach time against the (shorter) grace
//     window.
//
// THE MID-PASS GUARD: every guard above is checked TWICE per
// candidate — once at pass start (the snapshot: cheap pre-filters,
// no lock held across the transcript stat) and once more IMMEDIATELY
// before the release decision (reapSpokenFor: fresh lastCommandTime
// + busy + entry identity, read under the policy lock). The second
// read exists because the releases are BLOCKING: the graceful ladder
// can hold ~15s per child, so a fleet-sized pass (the 155-child
// storm drain) spans minutes between the first candidate's snapshot
// and the last candidate's decision — a prompt or a turn start that
// lands mid-pass for a not-yet-evaluated candidate is invisible to
// pass-start truth. The re-read shrinks that race window from
// pass-duration to µs.
//
// Release is the policy's existing leg: the rpc.md graceful ladder
// (stdin EOF first — an in-flight turn completes — then bounded grace,
// SIGTERM, SIGKILL), the transcript survives untouched, and
// attach-on-demand re-spawns the child at the next rpc call (the
// #1627 reversible contract holds on every path).
//
// The single-process policy does not reap: it holds ONE child for the
// active session — bounded by construction; the leak class is
// per-session attach (recorded in its no-op below).

import (
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"go.uber.org/zap"
)

const (
	// envPiIdleReapSeconds bounds how long a child with NO transcript
	// writes stays attached once not busy (the idle TTL). Default 15m.
	envPiIdleReapSeconds = "LLMSAFESPACES_PI_IDLE_REAP_SECONDS"
	// envPiNeverPromptedGraceSeconds bounds how long a spawned child
	// whose prompt never arrived (no transcript file exists) stays
	// attached. Default 5m — short enough that a reconnect storm's
	// never-prompted fleet (47 of 53 children on the incident pod)
	// drains within minutes, long enough that any real subscribe-then-
	// prompt flow (the bridge's rpc attach) never races it.
	envPiNeverPromptedGraceSeconds = "LLMSAFESPACES_PI_NEVER_PROMPTED_GRACE_SECONDS"
	// envPiChildCap is the child fleet budget: the C1 hard cap at
	// attach (pi_policy.go's makeRoomLocked — LRU eviction past a 30s
	// quiet window, an all-busy fleet refuses with the typed 429) AND
	// the fleet-size figure surfaced by statusz/healthz (the operator
	// sees the fleet size against the budget the memory guard's
	// admission decisions become debuggable against). The reap's
	// activity-keyed TTLs remain the sweep's release legs, but they are
	// NOT the bound: the 2026-12-18 storm reset every attach-keyed
	// clock — a COUNT is the one bound a re-attach cannot outgrow.
	// Default 16.
	envPiChildCap = "LLMSAFESPACES_PI_CHILD_CAP"

	piDefaultIdleReapTTL        = 15 * time.Minute
	piDefaultNeverPromptedGrace = 5 * time.Minute
	piDefaultChildCap           = 16
)

// reapConfig carries the sweep's tunables. The ZERO value is unarmed
// (idleTTL 0) — the direct-construction posture tests and any
// explicitly-disabled deployment keep today's semantics byte-identical;
// newPiSupervisorFromEnv arms it from the environment (defaults above).
type reapConfig struct {
	// idleTTL: a not-busy child whose transcript has not been written
	// for this long is released. 0 = sweep disabled.
	idleTTL time.Duration
	// neverPromptedTTL: an attached child with NO transcript file is
	// released once this old (measured from attach).
	neverPromptedTTL time.Duration
	// childCap is the C1 hard fleet cap at attach (pi_policy.go
	// makeRoomLocked) — the count bound the re-attach storm cannot
	// outgrow; the reap's TTLs remain release legs, not the bound.
	childCap int
}

// armed reports whether the sweep runs at all.
func (r reapConfig) armed() bool { return r.idleTTL > 0 }

// reapConfigFromEnv resolves the sweep's tunables. Malformed values
// fall back to the defaults (a supervisor must boot on bad env, not
// crash-loop — piEnvDuration's discipline, this env pair parsed here
// because the seconds value rides the same warn-on-malformed posture).
func reapConfigFromEnv(log *zap.Logger, getenv func(string) string) reapConfig {
	cfg := reapConfig{
		idleTTL:          piDefaultIdleReapTTL,
		neverPromptedTTL: piDefaultNeverPromptedGrace,
		childCap:         piDefaultChildCap,
	}
	if v := getenv(envPiIdleReapSeconds); v != "" {
		if d, ok := piSecondsKnob(v); ok {
			cfg.idleTTL = d
		} else if log != nil {
			log.Warn("supervise-pi: ignoring malformed env knob",
				zap.String("name", envPiIdleReapSeconds), zap.String("value", v))
		}
	}
	if v := getenv(envPiNeverPromptedGraceSeconds); v != "" {
		if d, ok := piSecondsKnob(v); ok {
			cfg.neverPromptedTTL = d
		} else if log != nil {
			log.Warn("supervise-pi: ignoring malformed env knob",
				zap.String("name", envPiNeverPromptedGraceSeconds), zap.String("value", v))
		}
	}
	if v := getenv(envPiChildCap); v != "" {
		if n, ok := piIntKnob(v); ok {
			cfg.childCap = n
		} else if log != nil {
			log.Warn("supervise-pi: ignoring malformed env knob",
				zap.String("name", envPiChildCap), zap.String("value", v))
		}
	}
	return cfg
}

// piSecondsKnob parses a positive seconds value; non-positive and
// malformed values return ok=false — the caller keeps the default.
func piSecondsKnob(v string) (time.Duration, bool) {
	f, err := strconv.ParseFloat(strings.TrimSpace(v), 64)
	if err != nil || f <= 0 {
		return 0, false
	}
	return time.Duration(f * float64(time.Second)), true
}

// piIntKnob parses a positive int env value.
func piIntKnob(v string) (int, bool) {
	n, err := strconv.Atoi(strings.TrimSpace(v))
	if err != nil || n <= 0 {
		return 0, false
	}
	return n, true
}

// reapCandidate is one child the sweep evaluated this pass (a stable
// copy: the pass never holds the policy mutex across I/O — the
// pass-start fields below are PRE-FILTERS, and every release
// decision re-reads the guard truth against the same child entry
// immediately before releasing, reapSpokenFor).
type reapCandidate struct {
	id string
	// child is the snapshotted map entry: the pre-release re-read
	// verifies the map still holds THIS object — a mid-pass
	// release+attach replaced the entry, the snapshot's clocks
	// describe the OLD child, and the new entry gets its own pass.
	child         *supervisedPiChild
	attachedAt    time.Time
	lastCommandAt time.Time
}

// ReapIdle runs one sweep pass and returns how many children were
// released. See the file doc for the conditions; the busy truth comes
// from the aggregator (the settle contract), the transcript truth from
// the session dir (the persisted .jsonl mtime — the same file scan
// ReconcileDir and the single policy's switch_session use).
func (p *processPerSessionPolicy) ReapIdle(now time.Time) int {
	if !p.reap.armed() {
		return 0
	}
	p.mu.Lock()
	cands := make([]reapCandidate, 0, len(p.children))
	for id, s := range p.children {
		cands = append(cands, reapCandidate{
			id:            id,
			child:         s,
			attachedAt:    s.attachTime(),
			lastCommandAt: s.lastCommandTime(),
		})
	}
	p.mu.Unlock()
	if len(cands) == 0 {
		return 0
	}
	// Deterministic drain order (map iteration is random): the sweep's
	// sequence is stable pass to pass — the storm drain's release log
	// stays diffable, and the mid-pass pin rides a known first
	// candidate (piScanSessionDir's sorted-ids discipline).
	slices.SortFunc(cands, func(a, b reapCandidate) int {
		return strings.Compare(a.id, b.id)
	})
	busy := p.agg.unreleasableSessions()
	released := 0
	for _, c := range cands {
		if busy[c.id] {
			continue // an in-flight turn, or a child holding queued input, is never reaped
		}
		// The prompt-race guard: a command that arrived through the
		// handle within the idle window marks the child spoken-for
		// (the window covers the prompt→first-write gap; a child that
		// has not been commanded for a TTL is idle by definition).
		if !c.lastCommandAt.IsZero() && now.Sub(c.lastCommandAt) < p.reap.idleTTL {
			continue
		}
		path, perr := piSessionPath(p.sessionDir, c.id)
		if perr == nil {
			if info, serr := os.Stat(path); serr == nil {
				if now.Sub(info.ModTime()) <= p.reap.idleTTL {
					continue // the transcript was written recently: turn activity
				}
				// The pre-release re-read: the busy/command evidence above
				// is pass-start truth, and the pass's own releases have had
				// time to stale it (reapSpokenFor — the mid-pass guard).
				if p.reapSpokenFor(c, now) {
					continue
				}
				// Stale transcript AND not busy AND not commanded: idle.
				p.Release(c.id)
				released++
				p.log.Info("pi idle-child reap: released idle child (stale transcript; re-attach on demand)",
					zap.String("session", c.id),
					zap.Duration("idle_ttl", p.reap.idleTTL),
					zap.Time("last_transcript_write", info.ModTime()))
				continue
			}
		}
		// No transcript file: the prompt never arrived. The grace
		// window (measured from attach) bounds how long a
		// spawned-but-never-prompted child stays.
		if now.Sub(c.attachedAt) < p.reap.neverPromptedTTL {
			continue
		}
		// The pre-release re-read (same as the stale-transcript arm).
		if p.reapSpokenFor(c, now) {
			continue
		}
		p.Release(c.id)
		released++
		p.log.Info("pi idle-child reap: released never-prompted child (no transcript; re-attach on demand)",
			zap.String("session", c.id),
			zap.Duration("grace", p.reap.neverPromptedTTL),
			zap.Time("attached_at", c.attachedAt))
	}
	return released
}

// reapSpokenFor is the pre-release guard re-read — the mid-pass race
// the #2284 review pinned: the candidate snapshot and the busy map
// are PASS-START truth, but the sweep's releases are BLOCKING (the
// graceful ladder: stdin EOF → the 10s grace → SIGTERM → SIGKILL —
// ~15s per child; a 155-child storm drain is minutes of wall clock
// between the first candidate's snapshot and the last candidate's
// release decision). A prompt or a turn start that lands mid-pass
// for a not-yet-evaluated candidate is invisible to both snapshot
// guards, so every guard is re-read IMMEDIATELY before the release
// decision, under the policy lock, against the same child entry:
//
//   - identity — the map still holds the snapshotted child: a
//     mid-pass release+attach replaced the entry, and the snapshot's
//     clocks describe the OLD child (the new entry gets its own
//     pass); a mid-pass release removed it — someone else already
//     shrunk the fleet, and Release is not re-driven on stale
//     evidence;
//   - busy — the aggregator's settle-contract truth, one cell read
//     under the policy lock (a turn that started mid-pass is never
//     reaped);
//   - lastCommand — fresh lastCommandTime(): a command through the
//     handle mid-pass stamps the child spoken-for before its first
//     transcript write (the prompt-race guard, re-read — a stamp
//     NEWER than the pass's now reads as a negative age, still
//     spoken-for).
//
// The re-read shrinks the race window from pass-duration to the µs
// between this check and Release's own lock acquisition. Returns
// true when the child is spoken-for — skip this pass; the next pass
// re-evaluates from fresh evidence.
func (p *processPerSessionPolicy) reapSpokenFor(c reapCandidate, now time.Time) bool {
	p.mu.Lock()
	s, attached := p.children[c.id]
	same := attached && s == c.child
	var lastCommand time.Time
	if same {
		lastCommand = s.lastCommandTime()
	}
	// unreleasableSession takes the aggregator's leaf mutex under the policy
	// lock — one-way ordering (nothing on the aggregator's paths takes
	// the policy's), the p.mu → s.mu order Attach already holds.
	busy := p.agg.unreleasableSession(c.id)
	p.mu.Unlock()
	if !same {
		p.log.Debug("pi idle-child reap: candidate left the map mid-pass (snapshot stale; next pass re-evaluates)",
			zap.String("session", c.id))
		return true
	}
	if busy || (!lastCommand.IsZero() && now.Sub(lastCommand) < p.reap.idleTTL) {
		p.log.Debug("pi idle-child reap: candidate spoken-for mid-pass (fresh guard re-read held it)",
			zap.String("session", c.id),
			zap.Bool("busy", busy))
		return true
	}
	return false
}

// ReapIdle on the single-process policy is a no-op: the singleton is
// ONE bounded process by construction — the leak class this sweep
// exists for is per-session attach (per-session children accumulating
// per persisted/never-prompted session row), which this policy cannot
// produce.
func (p *singleProcessPolicy) ReapIdle(_ time.Time) int { return 0 }
