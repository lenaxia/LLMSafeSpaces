// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package sessionstate

// lane_tear.go — the 2026-12-14 incident's owning-pod eyes
// (tsk-quaint-lumber-snorts). The agentd↔API usagestream lane tore
// mid-turn (`protocol error: incomplete envelope: unexpected EOF` on
// the wire) and the API side logged it while THE POD THAT OWNED THE
// STREAM — this one, the Authority serving the Events lane — logged
// NOTHING: 71KB/460 lines in 14h, zero stream/EOF lines. The pod that
// owned the connection was blind to its own failure, and diagnosis
// required cross-pod log correlation. This file closes the blindness:
//
//   - Every ABI Events lane gets an identity at open (lane id, peer,
//     mode, cursor) and an exit interrogation (service.go's Events):
//     context cancellation, a failed Send, or an authority-side
//     subscriber drop each log ONE ERROR — "ABI lane torn" — carrying
//     the lane identity, the protocol error VERBATIM (the server's own
//     observation, never re-labeled or simplified: the wire's
//     client-side label "protocol error: incomplete envelope: unexpected
//     EOF" and the server-side "context canceled" are the two ends of
//     the same tear, each pod logging its own end verbatim), the
//     affected sessions (the session ids whose frames the lane
//     actually delivered), and the reconnect expectation (the
//     protocol-determined posture the reconnecting consumer will find:
//     ring-resume, snapshot-first fallback, or fresh subscribe).
//
//   - The tear and its re-establishment are ONE correlated log pair:
//     the tear mints a lane_event_id and registers in the unmatched-
//     tear register; when a later lane opens from the same peer host
//     within the window, its open logs "ABI lane re-established after
//     tear" carrying the SAME lane_event_id and the ACTUAL reconnect
//     outcome (resume honored / snapshot-first fallback / fresh
//     subscribe). The peer match is by HOST, not addr:port — every
//     redial is a fresh TCP connection (the port differs, the pod does
//     not). The match is a heuristic, said plainly: a same-host
//     consumer opening an unrelated lane inside the window can claim
//     the pair; oldest-first matching plus the small window keeps the
//     false-pair rate negligible for the one-API-pod-per-workspace
//     topology. Cross-pod tears (the agentd pod itself dying) remain
//     invisible to the dying pod — a process that is gone cannot log;
//     those tears belong to the API side's logs and kubernetes events,
//     which is the same division of labor as before. What is fixed is
//     the incident class: a LIVING owning pod that saw nothing.
//
// Shutdown tears too: Close cancels every subscriber, so lanes end
// mid-stream at process stop — those log the same ERROR (honest: the
// lane did tear; the API reconnects and resyncs by the protocol's own
// rules). Loud-and-true beats the silent 14-hour pod.

import (
	"fmt"
	"net"
	"sort"
	"sync/atomic"
	"time"

	"connectrpc.com/connect"
	"go.uber.org/zap"

	abiv1 "github.com/lenaxia/llmsafespaces/pkg/abi/v1"
)

const (
	// laneReconnectWindow is how long a tear stays pairable in the
	// unmatched-tear register: comfortably beyond the API consumer's
	// retry backoff (its reconnect lands within seconds), short enough
	// that an unrelated later lane cannot harvest a stale pair.
	laneReconnectWindow = 60 * time.Second

	// laneAffectedSessionCap bounds the affected_sessions field: a
	// long-lived lane touches many sessions; the ERROR line carries the
	// first-cap distinct ids plus the overflow count (never a wall of
	// text in an operator's face, never a silent truncation).
	laneAffectedSessionCap = 32

	// laneMaxPendingTears caps the unmatched-tear register (a burst of
	// tears evicts the oldest unmatched — the register is a pairing
	// aid, not a forensic store; the ERROR lines themselves are the
	// durable record).
	laneMaxPendingTears = 8
)

// abiLane is one ABI Events connection's identity + delivery tally.
// Touched by the Events handler goroutine alone (open, delivered,
// tear) — no lock; the pairing register under a.laneMu is the only
// shared state.
type abiLane struct {
	id       string
	peer     string // host:port as the server observed it
	peerHost string // host only — the pairing key (redials change the port, not the pod)
	mode     string // "snapshot" | "resume"
	since    uint64 // the cursor a resume presented (0 for snapshot)

	sessions         map[string]struct{} // wire session ids whose frames this lane delivered (capped)
	sessionsOverflow int                 // distinct ids beyond the cap
	lastSeq          uint64              // last seq successfully delivered to the peer
	frames           int                 // frames successfully delivered
}

// laneTearRecord is one unmatched tear awaiting its re-establishment
// leg (the pair's first half, held under a.laneMu).
type laneTearRecord struct {
	eventID  string
	laneID   string
	peerHost string
	lastSeq  uint64
	tornAt   time.Time
}

// newLane mints the lane identity at Events entry.
func (a *Authority) newLane(req *connect.Request[abiv1.EventsRequest]) *abiLane {
	lane := &abiLane{
		id:       fmt.Sprintf("abi-lane-%04d", atomic.AddUint64(&a.laneSeq, 1)),
		sessions: map[string]struct{}{},
		mode:     "snapshot",
	}
	if p := req.Peer(); p.Addr != "" {
		lane.peer = p.Addr
		if host, _, err := net.SplitHostPort(p.Addr); err == nil && host != "" {
			lane.peerHost = host
		} else {
			lane.peerHost = p.Addr
		}
	}
	if since := req.Msg.Since; since != nil {
		lane.mode = "resume"
		lane.since = *since
	}
	return lane
}

// delivered records one frame the lane successfully handed to the
// peer (called AFTER Send returns nil — a failed Send may not have
// reached the wire and must not inflate the tally). The stamped
// snapshot is the fresh subscriber's FIRST cursor: abiclient resumes
// from the fold's Seq — the snapshot's AtSeq whenever no seq'd frame
// followed — so the baseline counts. Snapshot frames carry the pod-
// wide session set, not per-session traffic, and never enter the
// affected-sessions tally (that tally is what this lane actually
// delivered for which sessions).
func (l *abiLane) delivered(f *abiv1.StreamFrame) {
	if snap := f.GetSnapshot(); snap != nil {
		if l.lastSeq == 0 {
			l.lastSeq = snap.GetAtSeq()
		}
		l.frames++
		return
	}
	if seq := frameSeq(f); seq != 0 {
		l.lastSeq = seq
	}
	l.frames++
	sid := ""
	if e := f.GetEvent(); e != nil {
		sid = e.GetEvent().GetSessionId()
	}
	if sid == "" {
		return
	}
	if _, ok := l.sessions[sid]; !ok {
		if len(l.sessions) < laneAffectedSessionCap {
			l.sessions[sid] = struct{}{}
		} else {
			l.sessionsOverflow++
		}
	}
}

// affectedSessions returns the delivered session ids (sorted — a
// deterministic field) plus the overflow count.
func (l *abiLane) affectedSessions() ([]string, int) {
	out := make([]string, 0, len(l.sessions))
	for sid := range l.sessions {
		out = append(out, sid)
	}
	sort.Strings(out)
	return out, l.sessionsOverflow
}

// tear logs the owning pod's ERROR for one lane tear and registers the
// unmatched half of the pair. protocolErr is the server's own
// observation VERBATIM (context cancellation, the Send error, or the
// authority-side drop reason) — never re-labeled.
func (l *abiLane) tear(a *Authority, protocolErr string) {
	sessions, overflow := l.affectedSessions()
	eventID := a.registerTear(l)
	a.logger.Error("sessionstate: ABI lane torn — streaming connection ended mid-lane",
		zap.String("lane_event_id", eventID),
		zap.String("lane_id", l.id),
		zap.String("peer", l.peer),
		zap.String("mode", l.mode),
		zap.Uint64("since", l.since),
		zap.String("protocol_error", protocolErr),
		zap.Strings("affected_sessions", sessions),
		zap.Int("affected_session_count", len(sessions)+overflow),
		zap.Uint64("last_seq", l.lastSeq),
		zap.Int("frames_sent", l.frames),
		zap.String("reconnect_expectation", a.reconnectExpectation(l)),
	)
}

// reconnectExpectation answers, from the protocol's own rules, what
// the reconnecting consumer will find. The reconnecting consumer is
// never cursorless: abiclient re-presents the fold's Seq on every
// redial once the fold is seeded (pkg/abi/abiclient — "the fold's Seq
// is the truthful cursor"), and a torn lane's fold ends at exactly
// the last seq this lane delivered (the snapshot's AtSeq when nothing
// followed). The design-0069 resume path honors that cursor inside
// the replay ring's servable range and falls back snapshot-first
// outside it. This is the reconnect outcome's posture AT TEAR TIME
// (ring eviction between the tear and the redial can still degrade a
// predicted resume — the pair's second leg logs the actual outcome).
func (a *Authority) reconnectExpectation(l *abiLane) string {
	cursor := l.lastSeq
	a.mu.Lock()
	low := a.ring.lowWater(a.seq)
	cur := a.seq
	a.mu.Unlock()
	if cursor >= low && cursor <= cur {
		return fmt.Sprintf("ring-resume expected — cursor %d within the replay ring (low-water %d, seq %d)", cursor, low, cur)
	}
	return fmt.Sprintf("snapshot-first fallback expected — cursor %d outside the replay ring (low-water %d, seq %d)", cursor, low, cur)
}

// registerTear mints the pair's event id and appends to the
// unmatched-tear register (oldest-evicted at the cap).
func (a *Authority) registerTear(l *abiLane) string {
	eventID := fmt.Sprintf("lane-tear-%d-%04d", time.Now().UTC().UnixMilli(), atomic.AddUint64(&a.tearSeq, 1))
	a.laneMu.Lock()
	a.pendingTears = append(a.pendingTears, &laneTearRecord{
		eventID:  eventID,
		laneID:   l.id,
		peerHost: l.peerHost,
		lastSeq:  l.lastSeq,
		tornAt:   time.Now(),
	})
	if len(a.pendingTears) > laneMaxPendingTears {
		a.pendingTears = a.pendingTears[len(a.pendingTears)-laneMaxPendingTears:]
	}
	a.laneMu.Unlock()
	return eventID
}

// laneOpened runs at every Events open (after the subscription exists
// — the resume outcome is already known): if an unmatched tear from
// this peer host is inside the window, the pair closes — the
// re-establishment leg logs with the tear's lane_event_id and the
// ACTUAL reconnect outcome. No pending tear → an ordinary healthy
// open logs nothing (the pre-fix posture for healthy lanes is correct;
// only the tear was the blindness).
func (a *Authority) laneOpened(lane *abiLane, resumed bool) {
	a.laneMu.Lock()
	now := time.Now()
	var matched *laneTearRecord
	keep := a.pendingTears[:0]
	for _, t := range a.pendingTears {
		if now.Sub(t.tornAt) > laneReconnectWindow {
			continue // expired — evicted
		}
		if matched == nil && t.peerHost == lane.peerHost {
			matched = t // oldest-first: the earliest live tear from this peer
			continue
		}
		keep = append(keep, t)
	}
	a.pendingTears = keep
	a.laneMu.Unlock()
	if matched == nil {
		return
	}
	outcome := "fresh subscribe — snapshot-first (no cursor presented)"
	if lane.mode == "resume" {
		if resumed {
			outcome = fmt.Sprintf("resume honored — ring replay from cursor %d", lane.since)
		} else {
			outcome = fmt.Sprintf("snapshot-first fallback — cursor %d unservable by the ring", lane.since)
		}
	}
	a.logger.Info("sessionstate: ABI lane re-established after tear",
		zap.String("lane_event_id", matched.eventID),
		zap.String("lane_id", lane.id),
		zap.String("reconnected_lane", matched.laneID),
		zap.String("peer", lane.peer),
		zap.String("mode", lane.mode),
		zap.Uint64("since", lane.since),
		zap.Uint64("torn_last_seq", matched.lastSeq),
		zap.String("outcome", outcome),
		zap.Duration("tear_age", now.Sub(matched.tornAt)),
	)
}
