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
	// envPiChildCap is the child fleet budget surfaced by
	// statusz/healthz (observability — the operator sees the fleet
	// size against the budget the memory guard's admission decisions
	// become debuggable against; not enforced here: the reap's TTLs are
	// the enforcement). Default 16.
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
	// childCap is the observability budget (never gates the sweep).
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
// copy: the pass never holds the policy mutex across I/O).
type reapCandidate struct {
	id            string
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
			attachedAt:    s.attachTime(),
			lastCommandAt: s.lastCommandTime(),
		})
	}
	p.mu.Unlock()
	if len(cands) == 0 {
		return 0
	}
	busy := p.agg.busySessions()
	released := 0
	for _, c := range cands {
		if busy[c.id] {
			continue // an in-flight turn is never reaped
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
		p.Release(c.id)
		released++
		p.log.Info("pi idle-child reap: released never-prompted child (no transcript; re-attach on demand)",
			zap.String("session", c.id),
			zap.Duration("grace", p.reap.neverPromptedTTL),
			zap.Time("attached_at", c.attachedAt))
	}
	return released
}

// ReapIdle on the single-process policy is a no-op: the singleton is
// ONE bounded process by construction — the leak class this sweep
// exists for is per-session attach (per-session children accumulating
// per persisted/never-prompted session row), which this policy cannot
// produce.
func (p *singleProcessPolicy) ReapIdle(_ time.Time) int { return 0 }
