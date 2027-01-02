// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

// pi_kill.go — the pod side of the stop escalation
// (tsk-ember-pelican-supports): kill ONE session's pi child at once.
//
// The graceful ladder (Shutdown: stdin EOF, a grace, SIGTERM, SIGKILL)
// is wrong for a Stop: on stdin EOF pi waits for pending work, which is
// exactly the wedged turn the user is stopping. The kill skips the EOF
// rung: SIGTERM, a short grace, SIGKILL. A wedged turn is usually
// blocked in a tool process the child started, so the child's
// descendants (collected before the first signal: once the child dies
// they reparent and the link is lost) are SIGKILLed with it.
//
// After the process is gone the session's live state is cleared the
// way a cooperative abort clears it: the aggregator folds an
// agent_settled{aborted:true} record (platform-authored, marked
// "killed":true) and the bridge fans it out, so a Send waiting on the
// settle returns, the sidecar's pump folds the session idle, and the
// harness status stops reporting the turn. The child is removed from
// the policy the way Release removes it (the generation epoch is
// remembered), so the next command attaches a fresh child that resumes
// from the persisted .jsonl, and the bridge's generation-scoped dedupe
// ledger resets for it.

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"go.uber.org/zap"
)

// piKillTermGrace is the SIGTERM → SIGKILL grace of a kill (var for
// tests).
var piKillTermGrace = 2 * time.Second

// piKilledSettleRecord is the settle a kill folds for the session.
const piKilledSettleRecord = `{"type":"agent_settled","aborted":true,"killed":true}`

// piChildKiller is the optional policy capability behind the bridge's
// kill route (both production policies implement it; test fakes need
// not).
type piChildKiller interface {
	// Kill kills the session's live child at once and reports whether
	// one was running.
	Kill(sessionID string) bool
}

var (
	_ piChildKiller = (*processPerSessionPolicy)(nil)
	_ piChildKiller = (*singleProcessPolicy)(nil)
)

// Kill removes the session's supervised child from the policy (the
// Release bookkeeping: remembered, epoch recorded) and kills it.
func (p *processPerSessionPolicy) Kill(sessionID string) bool {
	p.mu.Lock()
	s, ok := p.children[sessionID]
	if ok {
		delete(p.children, sessionID)
		p.remembered[sessionID] = true
		p.sessionEpochs[sessionID] = s.Generation()
	}
	p.mu.Unlock()
	if ok {
		s.kill(piKillTermGrace)
	}
	p.agg.ApplyKilled(sessionID, time.Now())
	return ok
}

// Kill kills the shared child when it serves the session; the
// supervise loop respawns it at once (a restart, not a stop — the one
// child serves every session).
func (p *singleProcessPolicy) Kill(sessionID string) bool {
	p.mu.Lock()
	s, current := p.child, p.current
	p.mu.Unlock()
	if s == nil || current != sessionID {
		return false
	}
	s.mu.Lock()
	s.restartRequested = true
	child := s.child
	s.mu.Unlock()
	if child != nil {
		child.kill(piKillTermGrace)
	}
	p.agg.ApplyKilled(sessionID, time.Now())
	return child != nil
}

// kill stops the supervise loop and kills the current child (no
// graceful rung). Safe while a graceful stop is in progress: the kill
// overtakes its grace.
func (s *supervisedPiChild) kill(termGrace time.Duration) {
	s.mu.Lock()
	if !s.started {
		s.mu.Unlock()
		return
	}
	s.stopRequested = true
	s.killRequested = true
	child := s.child
	s.mu.Unlock()
	if child != nil {
		child.kill(termGrace)
	}
	<-s.doneCh
}

// kill is the stop escalation's signal ladder for this process:
// SIGTERM, termGrace, SIGKILL — the descendants SIGKILLed with it. It
// returns once the process is reaped.
func (c *piChild) kill(termGrace time.Duration) {
	c.mu.Lock()
	c.shutdownStarted = true
	stdin := c.stdin
	pid := c.pid()
	c.mu.Unlock()
	if pid <= 0 {
		return
	}
	select {
	case <-c.exited:
		return
	default:
	}
	descendants := piProcessDescendants(pid)
	c.log.Warn("pi stop escalation: killing the session's agent process",
		zap.Int("pid", pid), zap.Int("descendants", len(descendants)))
	// syscall.Kill, not cmd.Process.Signal: the wait goroutine owns cmd
	// (the Shutdown precedent).
	_ = syscall.Kill(pid, syscall.SIGTERM)
	select {
	case <-c.exited:
	case <-time.After(termGrace):
		_ = syscall.Kill(pid, syscall.SIGKILL)
	}
	for _, d := range descendants {
		if d.alive() {
			_ = syscall.Kill(d.pid, syscall.SIGKILL)
		}
	}
	if stdin != nil {
		_ = stdin.Close()
	}
	<-c.exited
}

// piProc identifies one process by pid and start time (so a reused pid
// is never signaled).
type piProc struct {
	pid   int
	start string
}

func (p piProc) alive() bool {
	st, _, ok := piProcStat(p.pid)
	return ok && st == p.start
}

// piProcessDescendants walks /proc for every descendant of root.
// Best-effort: an unreadable /proc yields none.
func piProcessDescendants(root int) []piProc {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return nil
	}
	children := map[int][]piProc{}
	for _, e := range entries {
		pid, err := strconv.Atoi(e.Name())
		if err != nil {
			continue
		}
		start, ppid, ok := piProcStat(pid)
		if !ok {
			continue
		}
		children[ppid] = append(children[ppid], piProc{pid: pid, start: start})
	}
	var out []piProc
	queue := []int{root}
	seen := map[int]bool{root: true}
	for len(queue) > 0 {
		next := queue[0]
		queue = queue[1:]
		for _, ch := range children[next] {
			if seen[ch.pid] {
				continue
			}
			seen[ch.pid] = true
			out = append(out, ch)
			queue = append(queue, ch.pid)
		}
	}
	return out
}

// piProcStat reads a process's start time and parent pid from
// /proc/<pid>/stat (fields 22 and 4; the comm field may contain spaces
// and parentheses, so fields are counted after its last ')').
func piProcStat(pid int) (start string, ppid int, ok bool) {
	b, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "stat")) //nolint:gosec // fixed /proc path
	if err != nil {
		return "", 0, false
	}
	s := string(b)
	i := strings.LastIndexByte(s, ')')
	if i < 0 {
		return "", 0, false
	}
	f := strings.Fields(s[i+1:])
	// f[0] is field 3 (state): ppid is field 4, starttime field 22.
	if len(f) < 20 {
		return "", 0, false
	}
	ppid, err = strconv.Atoi(f[1])
	if err != nil {
		return "", 0, false
	}
	return f[19], ppid, true
}

// ApplyKilled folds a killed child's end into the session cell: the
// turn settles as aborted (the platform-authored settle record, fanned
// out through the tap like any child record) and the in-memory queue is
// gone with the process.
func (a *piStateAggregator) ApplyKilled(sessionID string, now time.Time) {
	if sessionID == "" {
		return
	}
	a.ApplyEvent(sessionID, &piRecord{Type: "agent_settled"}, []byte(piKilledSettleRecord), now)
	a.mu.Lock()
	cell := a.cellLocked(sessionID)
	cell.queued = 0
	cell.streaming = false
	a.mu.Unlock()
}
