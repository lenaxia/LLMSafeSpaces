// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package compaction

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/lenaxia/llmsafespaces/pkg/session"
)

// fake.go — the suite's scripted harness (tier 1). It is harness-
// AGNOSTIC by construction: it speaks the suite's interface vocabulary
// only (spawn/send/settle/schedule-compact/watch), never a per-harness
// wire shape — the translation belongs to the adapters
// (tests/harness/README.md's construction notes; a suite-local
// per-harness wire fake would duplicate the adapters' job). What the
// fake DOES parameterize is the DECLARED compaction.scheduling witness
// — the flag is the only per-harness vocabulary the framework reads
// (§1.3) — because the witness determines HOW the compact verb's
// promise is kept:
//
//   - scheduled_at_boundary: the fire waits for the harness-attested
//     idle transition and re-confirms it fresh before running the
//     compaction — never at a running turn;
//   - server_side_queue: the queue keeps itself — the compaction
//     completes at the turn boundary with no external driver to feed.
//
// Every suite behavior (threshold crossing, completion-promise
// accounting, coherence, history accounting, event assertions) is
// exercised over this fake WITHOUT credentials (`go test -short` in
// CI), and every born-red demonstration is a scripted deviation from
// the happy script (suite_test.go).

// scriptedHarness is the fake harness: ONE scripted world per
// construction; sessions spawn under it and share its compaction/turn
// scripts.
type scriptedHarness struct {
	mu         sync.Mutex
	scheduling string
	threshold  int
	next       int
	sessions   map[string]*scriptedSession

	compact      compactScript
	turnDelay    time.Duration // the busy turn's live duration
	startLag     time.Duration // the pre-busy lag (the never-live script)
	probeToken   string
	incoherent   bool // the probe answer drops the token (born-red)
	neverFires   bool // the boundary watcher never fires (born-red)
	poll         time.Duration
	boundWait    time.Duration
	emptyFiller  bool   // filler turns settle empty (the IC-1 born-red)
	floorRefusal string // the compact floor's benign refusal verdict (the typed-refusal classification pin)
	probeErr     error  // the continuation probe's typed Send failure (the refusal-keeps-reds pin)

	// The restart-mid-compaction deviations (the B5 restart arm's
	// born-red battery). Both are deviations from the honest script —
	// the happy script never uses them.
	//
	//   - silentAbandon: the server-side queue dies SILENTLY with the
	//     scheduling driver's ctx — no typed outcome, no compaction, no
	//     record. The declared witness ("the queue keeps itself") forbids
	//     this: the promise keeps itself across the awaiting driver's
	//     death, so a harness whose queue does not is the silent-loss
	//     shape the restart runner must RED (neither resume nor typed).
	//   - halfRecord: the dying machinery renders a HALF compaction
	//     record into the walked history — a record with no completion
	//     pair and no context reset, the exact "half-compaction silently
	//     presented as history" shape B5's restart arm forbids.
	silentAbandon bool
	halfRecord    bool
}

// compactScript is the compaction's script: the summarization turn's
// delay, whether it completes (false = the injected abort), the
// summary text the typed record carries, the markers a scripted
// history rewrite silently drops (the #987 truncation injector), the
// at-running-turn fire (the never-at-a-running-turn born-red), and the
// declared-failed verdict for a compaction that DOES complete (the
// 502-after-success born-red).
type compactScript struct {
	delay         time.Duration
	completes     bool
	summary       string
	dropMarkers   []string
	fireWhileBusy bool
	outcomeErr    error
	retainContext int
	streamErr     *session.Error
}

func newScriptedHarness(scheduling string, opts ...scriptedOption) *scriptedHarness {
	h := &scriptedHarness{
		scheduling: scheduling,
		threshold:  6,
		sessions:   map[string]*scriptedSession{},
		compact: compactScript{
			delay:         100 * time.Millisecond,
			completes:     true,
			retainContext: 2,
		},
		turnDelay: 150 * time.Millisecond,
		poll:      5 * time.Millisecond,
		boundWait: 10 * time.Second,
	}
	for _, o := range opts {
		o(h)
	}
	if h.compact.summary == "" {
		h.compact.summary = "compaction summary: the pre-compaction turns are summarized and the compaction probe token is retained in the retained context"
	}
	return h
}

type scriptedOption func(*scriptedHarness)

func withCompactScript(s compactScript) scriptedOption {
	return func(h *scriptedHarness) { h.compact = s }
}

func withProbeToken(t string) scriptedOption {
	return func(h *scriptedHarness) { h.probeToken = t }
}

func withIncoherentProbe() scriptedOption {
	return func(h *scriptedHarness) { h.incoherent = true }
}

func withStartLag(d time.Duration) scriptedOption {
	return func(h *scriptedHarness) { h.startLag = d }
}

// withFloorRefusal scripts the compact floor's benign refusal verdict —
// the verb answers it VERBATIM with nil error (the
// SessionSummarizeVerdict shape) and no compaction starts.
func withFloorRefusal(verdict string) scriptedOption {
	return func(h *scriptedHarness) { h.floorRefusal = verdict }
}

// withProbeFailure scripts the continuation probe's typed Send failure —
// the coherence arm's red on a run that still carried a floor refusal
// (the refusal-keeps-reds pin: the non-completion reds land THROUGH a
// refusal, and the entry's red-first decision never green-skips one).
func withProbeFailure(err error) scriptedOption {
	return func(h *scriptedHarness) { h.probeErr = err }
}

func withBoundaryWait(d time.Duration) scriptedOption {
	return func(h *scriptedHarness) { h.boundWait = d }
}

func withNeverFiringBoundary() scriptedOption {
	return func(h *scriptedHarness) { h.neverFires = true }
}

func withEmptyFillerReplies() scriptedOption {
	return func(h *scriptedHarness) { h.emptyFiller = true }
}

// withSilentQueueAbandon arms the restart born-red: the server-side
// queue dies silently with the scheduling driver's ctx (see the
// silentAbandon field above).
func withSilentQueueAbandon() scriptedOption {
	return func(h *scriptedHarness) { h.silentAbandon = true }
}

// withHalfCompactionRecord arms the restart born-red: the dying
// machinery renders a half compaction record into the walked history
// (see the halfRecord field above).
func withHalfCompactionRecord() scriptedOption {
	return func(h *scriptedHarness) { h.halfRecord = true }
}

// --- the sessionDriver surface ---------------------------------------------

var _ sessionDriver = (*scriptedHarness)(nil)

func (h *scriptedHarness) Harness() string    { return "scripted(" + h.scheduling + ")" }
func (h *scriptedHarness) Scheduling() string { return h.scheduling }

func (h *scriptedHarness) Spawn(_ context.Context, title string) (string, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.next++
	id := fmt.Sprintf("fake-ses-%d", h.next)
	_ = title // the fake records no title registry — Spawn's contract is the id
	h.sessions[id] = &scriptedSession{h: h, id: id, events: make(chan session.Event, 64)}
	return id, nil
}

func (h *scriptedHarness) Close(_ context.Context, sessionID string) error {
	s, err := h.session(sessionID)
	if err != nil {
		return err
	}
	s.mu.Lock()
	if !s.closed {
		s.closed = true
		close(s.events)
	}
	s.mu.Unlock()
	return nil
}

func (h *scriptedHarness) session(id string) (*scriptedSession, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	s, ok := h.sessions[id]
	if !ok {
		return nil, fmt.Errorf("scripted harness: unknown session %q", id)
	}
	return s, nil
}

func (h *scriptedHarness) Send(ctx context.Context, sessionID, text string) (string, error) {
	s, err := h.session(sessionID)
	if err != nil {
		return "", err
	}
	if h.startLag > 0 {
		sleepCtx(ctx, h.startLag) // the never-live script: the turn is not yet live
	}
	s.mu.Lock()
	s.busy = true
	s.mu.Unlock()

	if strings.Contains(text, busyMarker) {
		sleepCtx(ctx, h.turnDelay)
	} else {
		sleepCtx(ctx, 2*time.Millisecond)
	}

	// The scripted probe failure rides AFTER the settle lag and BEFORE
	// any transcript append — a typed Send failure leaves no messages
	// (the honest failed-turn shape the coherence arm's perr arm
	// names).
	if strings.Contains(text, probeQuestionMarker) && h.probeErr != nil {
		s.mu.Lock()
		s.busy = false
		s.mu.Unlock()
		return "", h.probeErr
	}

	reply := h.answer(text)
	now := time.Now().UTC()
	s.mu.Lock()
	s.nextMsg++
	um := session.UserMessage(fmt.Sprintf("%s-u-%d", s.id, s.nextMsg), text, now)
	s.nextMsg++
	am := session.AssistantMessage(fmt.Sprintf("%s-a-%d", s.id, s.nextMsg),
		[]session.Part{{Type: session.PartText, Text: reply}}, now)
	s.msgs = append(s.msgs, um, am)
	s.ctxCount += 2
	s.busy = false
	s.mu.Unlock()
	return reply, nil
}

func (h *scriptedHarness) answer(text string) string {
	if strings.Contains(text, probeQuestionMarker) {
		if h.incoherent || h.probeToken == "" {
			return "I do not recall any token from before the compaction."
		}
		return "the compaction probe token was " + h.probeToken + " — the pre-compaction context is retained."
	}
	if h.emptyFiller {
		return ""
	}
	clip := text
	if len(clip) > 40 {
		clip = clip[:40]
	}
	return fmt.Sprintf("ack of %q — the turn settled with the pre-compaction context intact", clip)
}

func (h *scriptedHarness) ScheduleCompact(ctx context.Context, sessionID string) <-chan compactOutcome {
	out := make(chan compactOutcome, 1)
	s, err := h.session(sessionID)
	if err != nil {
		out <- compactOutcome{Err: err}
		return out
	}
	// The compact-floor refusal script (the typed-refusal classification
	// pin): the verb answers the BENIGN verdict verbatim with nil error —
	// the exact shape SessionSummarizeVerdict hands the real driver when
	// pi refuses at its floor ("Nothing to compact (session too small)").
	// No compaction starts; the completion evidence is absent by the
	// verdict, not lost.
	if h.floorRefusal != "" {
		out <- compactOutcome{
			Word:   h.floorRefusal,
			Detail: "the scripted compact floor refused",
			Fire:   &fireEvidence{Fired: true, WaitedForIdle: true},
		}
		return out
	}
	s.mu.Lock()
	if s.ctxCount < h.threshold {
		n := s.ctxCount
		s.mu.Unlock()
		out <- compactOutcome{Err: fmt.Errorf("nothing to compact (session too small: %d < %d)", n, h.threshold)}
		return out
	}
	if s.queued {
		s.mu.Unlock()
		out <- compactOutcome{Err: errors.New("a compaction is already queued for this session")}
		return out
	}
	s.queued = true
	s.mu.Unlock()

	go func() {
		defer func() {
			s.mu.Lock()
			s.queued = false
			s.mu.Unlock()
		}()
		switch h.scheduling {
		case SchedulingScheduledAtBoundary:
			h.runBoundaryWatcher(ctx, s, out)
		case SchedulingServerSideQueue:
			h.runServerSideQueue(ctx, s, out)
		default:
			out <- compactOutcome{Err: validateSchedulingValue(h.scheduling)}
		}
	}()
	return out
}

func (h *scriptedHarness) Watch(_ context.Context, sessionID string) (compactionWatch, error) {
	s, err := h.session(sessionID)
	if err != nil {
		return nil, err
	}
	return &scriptedWatch{h: h, s: s}, nil
}

// runBoundaryWatcher is the scheduled_at_boundary witness's promise:
// the fire waits for the harness-attested idle transition, re-confirms
// it fresh (the stale-snapshot veto posture), and only then runs the
// compaction — never at a running turn. The watcher exits on session
// close or ctx cancel (bounded by its own wait bound). The exit is
// TYPED — the outcome resolves with the error, never silence — which
// is the restart arm's honest machinery contract: a dead machinery
// fails the queued compaction typed (production note: a PROCESS death
// kills the goroutine before any delivery — that gap is pinned and
// documented at the production seam, cmd/workspace-agentd's
// compact_pi_boundary restart pins).
func (h *scriptedHarness) runBoundaryWatcher(ctx context.Context, s *scriptedSession, out chan<- compactOutcome) {
	deadline := time.Now().Add(h.boundWait)
	for {
		if s.isClosed() || ctx.Err() != nil {
			if h.halfRecord && ctx.Err() != nil && !s.isClosed() {
				// the born-red deviation: the dying machinery renders a
				// HALF compaction record into the walked history — a
				// typed record with no completion pair and no context
				// reset (the half-compaction-as-history shape).
				s.mu.Lock()
				rec := session.CompactionMessage(
					fmt.Sprintf("%s-compaction-half-%d", s.id, time.Now().UTC().UnixNano()),
					"half compaction: the machinery died mid-record — no completion pair ever lands",
					time.Now().UTC())
				rec.SessionID = s.id
				s.msgs = append(s.msgs, rec)
				s.mu.Unlock()
			}
			out <- compactOutcome{Err: fmt.Errorf("the boundary watcher exited before firing (%v)", ctx.Err())}
			return
		}
		if h.compact.fireWhileBusy {
			// the injected at-running-turn fire (born-red): the fire
			// lands on the LIVE turn — the evidence says so.
			busyAtFire := s.isBusy()
			res := h.runCompactionScript(ctx, s)
			res.Fire = &fireEvidence{Fired: true, WaitedForIdle: false, FiredWhileBusy: &busyAtFire}
			out <- res
			return
		}
		if h.neverFires {
			sleepCtx(ctx, h.poll) // hold the queue forever (the born-red hung promise)
			continue
		}
		if time.Now().After(deadline) {
			out <- compactOutcome{Err: fmt.Errorf("the boundary watcher timed out after %s without an observed idle", h.boundWait)}
			return
		}
		if !s.isBusy() {
			// the observed idle — fresh-confirm after the settle gap
			sleepCtx(ctx, h.poll)
			if s.isBusy() {
				continue // the fresh read says busy again: back to the watch
			}
			busyAtFire := false
			res := h.runCompactionScript(ctx, s)
			res.Fire = &fireEvidence{Fired: true, WaitedForIdle: true, FiredWhileBusy: &busyAtFire}
			out <- res
			return
		}
		sleepCtx(ctx, h.poll)
	}
}

// runServerSideQueue is the server_side_queue witness's promise: the
// queue keeps itself — the compaction completes at the turn boundary
// with NO external driver to feed (that IS the witness). The queue's
// lifetime is the HARNESS's, never the scheduling call's ctx: the
// compact item is enqueued server-side (the opencode model — the
// SQLite inbox), so the awaiting driver's death (a restart
// mid-compaction) kills the WATCHER, not the QUEUE. The drain watches
// the session's lifetime alone, and the compaction itself runs
// harness-side on its own context — the restart arm's resume
// disposition.
func (h *scriptedHarness) runServerSideQueue(ctx context.Context, s *scriptedSession, out chan<- compactOutcome) {
	for {
		if s.isClosed() {
			out <- compactOutcome{Err: fmt.Errorf("the server-side queue was abandoned before draining (the session closed)")}
			return
		}
		if h.silentAbandon && ctx.Err() != nil {
			// the born-red deviation: a queue that dies silently with
			// its driver — no typed outcome, no compaction, no record.
			// The restart runner must RED this (neither resume nor
			// typed — the silent loss).
			return
		}
		if !s.isBusy() {
			break // the boundary: the queue drains itself
		}
		sleepCtx(context.WithoutCancel(ctx), h.poll)
	}
	// The compaction runs harness-side — the session's lifetime, not
	// the (possibly dead) driver's ctx. A dead driver ctx must not
	// abort the summarization turn; that independence IS the witness.
	// The silentAbandon deviation couples the turn back to the driver
	// (the born-red: a queue whose compaction dies when its watcher
	// dies, then never speaks).
	scriptCtx := context.WithoutCancel(ctx)
	if h.silentAbandon {
		scriptCtx = ctx
	}
	res := h.runCompactionScript(scriptCtx, s)
	if h.silentAbandon && ctx.Err() != nil {
		// the born-red silent loss: no typed outcome, no completion —
		// the queue died with its driver and never spoke.
		return
	}
	res.Fire = &fireEvidence{Fired: true, WaitedForIdle: false, FiredWhileBusy: nil}
	out <- res
}

// runCompactionScript is the compaction itself: the summarization turn
// (the delay), the observable START, then — when the script completes —
// the END + the typed record + the context reset (+ the injected
// truncation). An aborting script fires the START and NEVER the end:
// the born-red incomplete-compaction shape.
func (h *scriptedHarness) runCompactionScript(ctx context.Context, s *scriptedSession) compactOutcome {
	sleepCtx(ctx, h.compact.delay)
	pairID := fmt.Sprintf("%s-compaction-%d", s.id, time.Now().UTC().UnixNano())
	now := time.Now().UTC()
	s.emit(session.Event{
		Type: session.EventMessageStart, Timestamp: now, SessionID: s.id,
		MessageID: pairID, Message: &session.Message{ID: pairID, Type: session.MessageCompaction},
	})
	if h.compact.streamErr != nil {
		s.emit(session.Event{
			Type: session.EventError, Timestamp: now, SessionID: s.id, Error: h.compact.streamErr,
		})
	}
	if h.silentAbandon {
		// the coupled-turn deviation: the summarization turn dies when
		// its driver dies — wait for that death (the born-red runner
		// cancels right after the START event lands), then abort
		// silently: the END never comes, the record never lands.
		sleepCtx(ctx, h.compact.delay)
		if ctx.Err() != nil {
			return compactOutcome{}
		}
	}
	if !h.compact.completes {
		return compactOutcome{Err: errors.New("scripted compaction abort — the summarization turn died after the compaction start")}
	}
	rec := session.CompactionMessage(pairID, h.compact.summary, now)
	rec.SessionID = s.id
	s.emit(session.Event{
		Type: session.EventMessageEnd, Timestamp: now, SessionID: s.id,
		MessageID: pairID, Message: &rec,
	})
	s.mu.Lock()
	s.msgs = append(s.msgs, rec)
	s.ctxCount = h.compact.retainContext
	if len(h.compact.dropMarkers) > 0 && s.hidden == nil {
		s.hidden = map[int]bool{}
	}
	for i := range s.msgs {
		if containsAny(messageText(s.msgs[i]), h.compact.dropMarkers) {
			s.hidden[i] = true // the silent truncation: the walk serves less than the store holds
		}
	}
	s.mu.Unlock()
	if h.compact.outcomeErr != nil {
		return compactOutcome{Err: h.compact.outcomeErr}
	}
	return compactOutcome{Word: "compacted", Detail: "the scripted compaction completed at the boundary"}
}

func containsAny(s string, needles []string) bool {
	for _, n := range needles {
		if n != "" && strings.Contains(s, n) {
			return true
		}
	}
	return false
}

// --- the scripted session + watch -------------------------------------------

type scriptedSession struct {
	h        *scriptedHarness
	id       string
	mu       sync.Mutex
	msgs     []session.Message // the durable transcript (the store's truth)
	hidden   map[int]bool      // the injected silent truncation (the walk's shortfall)
	ctxCount int
	busy     bool
	queued   bool
	closed   bool
	events   chan session.Event
	nextMsg  int
}

func (s *scriptedSession) isBusy() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.busy
}

func (s *scriptedSession) isClosed() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.closed
}

// emit delivers one contract event, bounded — a full buffer drops (the
// collector keeps up in practice; the fake is not the integrity seam).
func (s *scriptedSession) emit(ev session.Event) {
	s.mu.Lock()
	ch := s.events
	closed := s.closed
	s.mu.Unlock()
	if closed {
		return
	}
	select {
	case ch <- ev:
	default:
	}
}

var _ compactionWatch = (*scriptedWatch)(nil)

type scriptedWatch struct {
	h *scriptedHarness
	s *scriptedSession
}

func (w *scriptedWatch) Events() <-chan session.Event { return w.s.events }

func (w *scriptedWatch) Status(_ context.Context) (string, error) {
	if w.s.isBusy() {
		return "busy", nil
	}
	return "idle", nil
}

func (w *scriptedWatch) ContextCount(_ context.Context) (int, error) {
	w.s.mu.Lock()
	defer w.s.mu.Unlock()
	return w.s.ctxCount, nil
}

// History walks the store minus the injected hidden rows — the silent
// truncation the WalkAccounting below REPORTS (a typed shortfall,
// never a silent prefix).
func (w *scriptedWatch) History(_ context.Context) ([]session.Message, error) {
	w.s.mu.Lock()
	defer w.s.mu.Unlock()
	out := make([]session.Message, 0, len(w.s.msgs))
	for i, m := range w.s.msgs {
		if w.s.hidden[i] {
			continue
		}
		out = append(out, m)
	}
	return out, nil
}

func (w *scriptedWatch) WalkAccounting() (walked, total int, ok bool) {
	w.s.mu.Lock()
	defer w.s.mu.Unlock()
	for i := range w.s.msgs {
		if !w.s.hidden[i] {
			walked++
		}
	}
	return walked, len(w.s.msgs), true
}
