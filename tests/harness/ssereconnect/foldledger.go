// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package ssereconnect

// foldledger.go — the fold-accounting ledger: B6's no-loss arm as an
// exact, auditable book. Every event the scripted harness emits is
// stamped with the authority's seq AND a payload-level tag; every event
// a reconnecting client fold applies is recorded in arrival order with
// the connection that applied it; every forced disconnect records the
// fold cursor it tore; every connection records its opening shape.
//
// verify() then closes the conservation: every emitted event ends in
// EXACTLY ONE terminal disposition —
//
//	delivered-live        applied above a resume connection's server frontier
//	                      (the connection's live tail)
//	replayed              applied within a HONORED resume's replay window
//	                      (cursor, server frontier] — the durable seq cursor's
//	                      ring replay restored the missed events
//	dropped-with-record   inside a snapshot-first coverage (frontier, stamp] —
//	                      events a torn cursor cannot replay are explicitly
//	                      superseded by the resync's CURRENT projection:
//	                      recorded, counted, never silent
//
// — with no duplication (arrival seqs strictly increasing: the discard
// rule holds), no phantom (nothing applied that was never emitted), and
// publish order == apply order (the payload tags increase in arrival
// order across ALL forced cycles: a replay that re-delivers consumed
// events, or interleaves the disconnected-period events with consumed
// ones, goes red — the TestSSEReplayOrdering contract re-asserted at
// the interface under the forced cycles).
//
// The ledger is deliberately independent of BOTH sides it audits: it
// trusts neither the scripted source nor the client fold — only the
// records their taps feed it.

import (
	"fmt"
	"sort"
	"strings"
	"sync"

	abiv1 "github.com/lenaxia/llmsafespaces/pkg/abi/v1"
)

// disposition is an event's terminal accounting (the deliverable's
// three-way rule: delivered, replayed, or explicitly dropped-with-record).
type disposition string

const (
	dispLive              disposition = "delivered-live"
	dispReplayed          disposition = "replayed"
	dispDroppedWithRecord disposition = "dropped-with-record"
)

// opening shape — how a connection opened (the first frame decided).
type openingShape int

const (
	openingUndecided openingShape = iota
	openingSeed                   // first-ever connect: snapshot-first (the fold did not exist)
	openingResume                 // an honored resume: replayed frames, then live — NO coverage
	openingResync                 // an UNHONORED cursor: the honest snapshot-first fallback
)

// connectionOpening is one attach generation's opening record. An
// OBSERVER opening belongs to an ephemeral snapshot-reader client (the
// storm legs' fresh re-attaches): it reads truth but ACCOUNTS nothing —
// its coverage would overlap the accounting fold's by design, so verify
// excludes it.
type connectionOpening struct {
	conn      int
	frontier  uint64 // the fold seq the client presented (its resume cursor; 0 pre-seed)
	serverSeq uint64 // the authority's seq at attach (the server frontier the resume replays up to)
	shape     openingShape
	stamp     uint64 // seed/resync: the snapshot's AtSeq (the fold re-stamped here)
	observer  bool   // ephemeral snapshot-reader: excluded from the accounting fold's conservation
}

// appliedRecord is one applied event, arrival-ordered.
type appliedRecord struct {
	seq  uint64
	tag  string
	conn int
}

// dropRecord is one forced disconnect's tear: the fold cursor the tear
// left behind (everything above it was in flight across the gap). An
// OBSERVER's tear accounts nothing.
type dropRecord struct {
	cursor   uint64
	conn     int
	where    string
	observer bool
}

// foldLedger is one episode's book. Its methods are called from BOTH
// the driver goroutine (emission, opens, drops) and the client folds'
// stream goroutines (applied, resync/resume marks) — every access is
// mutex-guarded (the storm leg runs several folds concurrently).
type foldLedger struct {
	mu sync.Mutex

	emittedSeqs []uint64
	emittedTags map[uint64]string

	applied  []appliedRecord
	openings []connectionOpening
	drops    []dropRecord

	resumedCount int
	resyncCount  int

	conn int
}

func newFoldLedger() *foldLedger {
	return &foldLedger{emittedTags: map[uint64]string{}}
}

// recordEmitted feeds the emission side: the authority's seq for the
// event and the event's payload-level tag.
func (l *foldLedger) recordEmitted(seq uint64, tag string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.emittedSeqs = append(l.emittedSeqs, seq)
	l.emittedTags[seq] = tag
}

// beginConnection mints the next connection id (one attach generation).
func (l *foldLedger) beginConnection() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.conn++
	return l.conn
}

// recordOpen stamps a connection's opening: the fold seq the client
// presented (its resume cursor; 0 pre-seed) and the authority's seq at
// that instant (the server frontier a resume replays up to). The shape
// starts undecided; the first frame's callbacks refine it.
func (l *foldLedger) recordOpen(conn int, frontier, serverSeq uint64) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.openings = append(l.openings, connectionOpening{conn: conn, frontier: frontier, serverSeq: serverSeq})
}

// recordOpenObserver stamps an OBSERVER connection's opening (an
// ephemeral snapshot-reader — the storm legs' fresh re-attaches): it
// reads truth, accounts nothing.
func (l *foldLedger) recordOpenObserver(conn int, frontier, serverSeq uint64) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.openings = append(l.openings, connectionOpening{conn: conn, frontier: frontier, serverSeq: serverSeq, observer: true})
}

// recordDropObserver records an observer's forced disconnect (its tear
// accounts nothing — the events after it belong to the next observer).
func (l *foldLedger) recordDropObserver(conn int, cursor uint64, where string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.drops = append(l.drops, dropRecord{cursor: cursor, conn: conn, where: where, observer: true})
}

func (l *foldLedger) latestOpening(conn int) *connectionOpening {
	for i := len(l.openings) - 1; i >= 0; i-- {
		if l.openings[i].conn == conn {
			return &l.openings[i]
		}
	}
	return nil
}

// openingOf returns one connection's opening record (the resume cursor
// presented, the server frontier, the opening shape) — the per-cycle
// assertions read it to prove the replay contract's exact shape.
func (l *foldLedger) openingOf(conn int) (frontier, serverSeq uint64, shape openingShape, ok bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	o := l.latestOpening(conn)
	if o == nil {
		return 0, 0, openingUndecided, false
	}
	return o.frontier, o.serverSeq, o.shape, true
}

// markSeeded refines the newest opening of conn: first-ever connect, the
// fold seeded by the stamped snapshot — events in (0, stamp] are covered
// by the snapshot's CURRENT projection.
func (l *foldLedger) markSeeded(conn int, stamp uint64) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if o := l.latestOpening(conn); o != nil {
		o.shape = openingSeed
		o.stamp = stamp
	}
}

// markResumed refines the newest opening of conn: the resume was
// HONORED (the stream opened with replayed/live frames, no snapshot) —
// the events in (frontier, serverSeq] replayed; the tail delivered live.
func (l *foldLedger) markResumed(conn int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.resumedCount++
	if o := l.latestOpening(conn); o != nil {
		o.shape = openingResume
	}
}

// markResynced refines the newest opening of conn: the cursor was
// UNHONORED and the fallback re-seeded the fold from the snapshot —
// events in (frontier, stamp] are dropped-with-record (superseded by
// the CURRENT projection), and the resync counter ticks: the silent
// empty replay is impossible by construction, and this counter is the
// proof the honest path fired.
func (l *foldLedger) markResynced(conn int, stamp uint64) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.resyncCount++
	if o := l.latestOpening(conn); o != nil {
		o.shape = openingResync
		o.stamp = stamp
	}
}

// recordDrop records a forced disconnect: the tear left the fold at
// cursor on conn (everything above was in flight across the gap).
func (l *foldLedger) recordDrop(conn int, cursor uint64, where string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.drops = append(l.drops, dropRecord{cursor: cursor, conn: conn, where: where})
}

// recordApplied feeds the consumption side, arrival-ordered.
func (l *foldLedger) recordApplied(conn int, seq uint64, evt *abiv1.Event) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.applied = append(l.applied, appliedRecord{seq: seq, tag: payloadTag(evt), conn: conn})
}

// payloadTag extracts the scripted event's payload-level identity tag
// ("ev-<n>"): the ordering assertion's INDEPENDENT id space — publish
// order is carried IN the payload, so a replay cannot fake it by
// re-stamping seqs.
func payloadTag(evt *abiv1.Event) string {
	if evt == nil {
		return ""
	}
	if id := evt.GetMessageId(); strings.HasPrefix(id, tagPrefix) {
		return id
	}
	return ""
}

const tagPrefix = "ev-"

// verify closes the conservation and returns the typed violations
// (nil == the episode accounted cleanly: no loss, no duplication, no
// re-ordering, every tear explained).
func (l *foldLedger) verify() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	var problems []string

	// 1. No duplication: arrival seqs strictly increasing (the discard
	// rule holds — an event applied twice is the redelivery-storm shape).
	for i := 1; i < len(l.applied); i++ {
		if l.applied[i].seq <= l.applied[i-1].seq {
			problems = append(problems, fmt.Sprintf(
				"DUPLICATION: seq %d applied after seq %d (arrival order %d→%d) — an event was applied more than once or out of order",
				l.applied[i].seq, l.applied[i-1].seq, i-1, i))
		}
	}

	emittedSet := map[uint64]struct{}{}
	maxEmitted := uint64(0)
	for _, s := range l.emittedSeqs {
		emittedSet[s] = struct{}{}
		if s > maxEmitted {
			maxEmitted = s
		}
	}

	// 2. No phantom: nothing applied that was never emitted.
	for _, a := range l.applied {
		if _, ok := emittedSet[a.seq]; !ok {
			problems = append(problems, fmt.Sprintf(
				"PHANTOM: seq %d (tag %q) was applied but never emitted — the fold applied an event outside the emission truth",
				a.seq, a.tag))
		}
	}

	// 3. Coverage: a snapshot-first opening (seed or resync) of the
	// ACCOUNTING fold accounts (frontier, stamp] — the events its
	// CURRENT projection supersedes. Observer openings account nothing.
	covered := map[uint64]connectionOpening{}
	for _, o := range l.openings {
		if o.observer || (o.shape != openingSeed && o.shape != openingResync) {
			continue
		}
		if o.stamp < o.frontier {
			problems = append(problems, fmt.Sprintf(
				"COVERAGE-ORDER: connection %d re-stamped the fold BACKWARD (frontier %d → stamp %d)",
				o.conn, o.frontier, o.stamp))
			continue
		}
		for s := o.frontier + 1; s <= o.stamp; s++ {
			if prev, ok := covered[s]; ok {
				problems = append(problems, fmt.Sprintf(
					"COVERAGE-OVERLAP: seq %d covered twice (connections %d and %d)", s, prev.conn, o.conn))
			}
			covered[s] = o
		}
	}

	// 4. Conservation: every emitted event is applied exactly once OR
	// covered exactly once. Anything else is LOSS — the silent gap the
	// fold accounting exists to make impossible.
	appliedSet := map[uint64]appliedRecord{}
	for _, a := range l.applied {
		appliedSet[a.seq] = a
	}
	for _, s := range l.emittedSeqs {
		if _, ok := appliedSet[s]; ok {
			continue
		}
		if _, ok := covered[s]; ok {
			continue
		}
		problems = append(problems, fmt.Sprintf(
			"LOSS: seq %d (tag %q) was emitted but is neither applied nor covered by a snapshot-first restore — "+
				"the event crossed a disconnect and nobody accounted it (the silent gap)",
			s, l.emittedTags[s]))
	}

	// 5. Publish order == apply order: the payload tags arrive strictly
	// increasing across the WHOLE episode (every forced cycle included).
	// A replay that re-delivers consumed events (a smaller tag after a
	// larger one) or interleaves the disconnected-period events with
	// consumed ones is the TestSSEReplayOrdering class — red here too.
	lastTag := int64(-1)
	for i, a := range l.applied {
		if a.tag == "" {
			continue
		}
		var n int64
		if _, err := fmt.Sscanf(a.tag, "ev-%d", &n); err != nil {
			problems = append(problems, fmt.Sprintf(
				"TAG-SHAPE: applied seq %d carries unparseable tag %q (arrival %d)", a.seq, a.tag, i))
			continue
		}
		if n <= lastTag {
			problems = append(problems, fmt.Sprintf(
				"REORDER: event %s applied after ev-%d (arrival %d) — publish order broke across the reconnect replay "+
					"(the disconnected-period events interleaved with consumed ones)",
				a.tag, lastTag, i))
		}
		lastTag = n
	}

	// 6. Tag conservation: every emitted tag applied exactly once or
	// covered (the payload identity's own accounting — a duplicated
	// payload re-stamped under a fresh seq has a repeated tag).
	seenTags := map[string]int{}
	for _, a := range l.applied {
		if a.tag != "" {
			seenTags[a.tag]++
		}
	}
	for _, s := range l.emittedSeqs {
		tag := l.emittedTags[s]
		if tag == "" {
			continue
		}
		if cnt := seenTags[tag]; cnt > 1 {
			problems = append(problems, fmt.Sprintf(
				"DUP-REMOUNT: tag %s applied %d times — the same payload rode multiple seqs (the duplication storm shape)", tag, cnt))
		}
	}

	// 7. Every torn cursor of the ACCOUNTING fold is explained: each
	// drop's in-flight range is fully applied on its healing connection
	// or covered by its resync. Observer tears account nothing.
	for _, d := range l.drops {
		if d.observer {
			continue
		}
		for s := d.cursor + 1; s <= maxEmitted; s++ {
			if _, ok := appliedSet[s]; ok {
				continue
			}
			if _, ok := covered[s]; ok {
				continue
			}
			problems = append(problems, fmt.Sprintf(
				"UNEXPLAINED-DROP: the tear at %q (conn %d, cursor %d) left seq %d unaccounted",
				d.where, d.conn, d.cursor, s))
		}
	}

	if len(problems) == 0 {
		return nil
	}
	return fmt.Errorf("fold accounting violated (%d problems):\n  - %s\n%s",
		len(problems), strings.Join(problems, "\n  - "), l.dump())
}

// dispositions returns the terminal accounting of every emitted event.
// An applied event on a HONORED-resume connection is replayed when it
// sits in the replay window (cursor, serverSeq], live above it; on a
// snapshot-first opening everything applied is live (the snapshot
// carried the past); a covered event is dropped-with-record.
func (l *foldLedger) dispositions() map[uint64]disposition {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := map[uint64]disposition{}
	openingByConn := map[int]*connectionOpening{}
	for i := range l.openings {
		o := &l.openings[i]
		cur, ok := openingByConn[o.conn]
		if !ok || o.serverSeq >= cur.serverSeq { // the newest opening per connection wins
			openingByConn[o.conn] = o
		}
	}
	for _, a := range l.applied {
		d := dispLive
		if o, ok := openingByConn[a.conn]; ok && !o.observer && o.shape == openingResume && a.seq <= o.serverSeq {
			d = dispReplayed
		}
		out[a.seq] = d
	}
	for _, o := range l.openings {
		if o.observer || (o.shape != openingSeed && o.shape != openingResync) {
			continue
		}
		for s := o.frontier + 1; s <= o.stamp; s++ {
			out[s] = dispDroppedWithRecord
		}
	}
	return out
}

// replayedSeqs returns the seqs a specific connection restored via the
// honored resume's ring replay (the matrix asserts the missed range is
// EXACTLY here — a reconnect that restored only by snapshot where the
// ring could replay is a weaker restore than the contract promises).
func (l *foldLedger) replayedSeqs(conn int) []uint64 {
	l.mu.Lock()
	defer l.mu.Unlock()
	var out []uint64
	var o *connectionOpening
	for i := range l.openings {
		if l.openings[i].conn == conn {
			o = &l.openings[i]
		}
	}
	if o == nil || o.shape != openingResume {
		return nil
	}
	for _, a := range l.applied {
		if a.conn == conn && a.seq > o.frontier && a.seq <= o.serverSeq {
			out = append(out, a.seq)
		}
	}
	return out
}

// counts summarizes the episode (the suite's report lines) over the
// ACCOUNTING fold (observer openings excluded).
func (l *foldLedger) counts() (emitted, applied, droppedWithRecord int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	covered := map[uint64]struct{}{}
	for _, o := range l.openings {
		if o.observer || (o.shape != openingSeed && o.shape != openingResync) {
			continue
		}
		for s := o.frontier + 1; s <= o.stamp; s++ {
			covered[s] = struct{}{}
		}
	}
	appliedSet := map[uint64]struct{}{}
	for _, a := range l.applied {
		appliedSet[a.seq] = struct{}{}
	}
	droppedWithRecord = 0
	for _, s := range l.emittedSeqs {
		if _, ok := appliedSet[s]; !ok {
			if _, ok := covered[s]; ok {
				droppedWithRecord++
			}
		}
	}
	return len(l.emittedSeqs), len(appliedSet), droppedWithRecord
}

// resyncTotal reports the episode's resync count (locked — the marks
// arrive on the folds' stream goroutines).
func (l *foldLedger) resyncTotal() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.resyncCount
}

// resumeTotal reports the episode's honored-resume count (locked).
func (l *foldLedger) resumeTotal() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.resumedCount
}

// dump renders the ledger (the failure dump — budgets rule 4's
// diagnostic-dump discipline at the accounting layer). The caller holds
// or needs no lock: verify (the only dump consumer) holds l.mu.
func (l *foldLedger) dump() string {
	var b strings.Builder
	fmt.Fprintf(&b, "ledger: %d emitted, %d applied, %d forced drops, %d openings (%d resyncs, %d honored resumes)\n",
		len(l.emittedSeqs), len(l.applied), len(l.drops), len(l.openings), l.resyncCount, l.resumedCount)
	emittedOrder := append([]uint64(nil), l.emittedSeqs...)
	sort.Slice(emittedOrder, func(i, j int) bool { return emittedOrder[i] < emittedOrder[j] })
	b.WriteString("emitted: [")
	for i, s := range emittedOrder {
		if i > 0 {
			b.WriteString(",")
		}
		fmt.Fprintf(&b, "%d:%s", s, l.emittedTags[s])
	}
	b.WriteString("]\napplied: [")
	for i, a := range l.applied {
		if i > 0 {
			b.WriteString(",")
		}
		fmt.Fprintf(&b, "%d:%s@c%d", a.seq, a.tag, a.conn)
	}
	b.WriteString("]\ndrops: [")
	for i, d := range l.drops {
		if i > 0 {
			b.WriteString(",")
		}
		fmt.Fprintf(&b, "@c%d:%d(%s)", d.conn, d.cursor, d.where)
	}
	b.WriteString("]\nopenings: [")
	for i, o := range l.openings {
		if i > 0 {
			b.WriteString(",")
		}
		shape := "undecided"
		switch o.shape {
		case openingSeed:
			shape = "seed"
		case openingResume:
			shape = "resume"
		case openingResync:
			shape = "resync"
		}
		fmt.Fprintf(&b, "@c%d %s frontier=%d server=%d stamp=%d", o.conn, shape, o.frontier, o.serverSeq, o.stamp)
	}
	b.WriteString("]")
	return b.String()
}
