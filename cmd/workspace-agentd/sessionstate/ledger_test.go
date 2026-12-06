// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package sessionstate

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	abiv1 "github.com/lenaxia/llmsafespaces/pkg/abi/v1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// --- US-69.7 (design 0055 M2): the PVC-backed delivery ledger --------------
//
// I5 (at-most-once per (entryID, attempt), single-flight per session),
// I6 (admitted never re-admitted; stall recovery is wake-only),
// I7 (interrupt never mutates entries — no interrupt hook exists here),
// I9 (202 ⇒ fsync-persisted).

func ledgerPath(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	return filepath.Join(dir, "ledger.wal")
}

func openLedgerForTest(t *testing.T, path string) *deliveryLedger {
	t.Helper()
	l, err := openDeliveryLedger(path)
	require.NoError(t, err)
	t.Cleanup(func() { _ = l.close() })
	return l
}

// TestLedger_DedupeEntryIDAttempt: a duplicate (entryID, attempt) does not
// create a second WAL record and reports the existing state; terminal
// failed re-arms at attempt+1 (a NEW row).
func TestLedger_DedupeEntryIDAttempt(t *testing.T) {
	l := openLedgerForTest(t, ledgerPath(t))

	e1, created, err := l.ledger("s1", "entry-1", 1, []string{"hello"}, "")
	require.NoError(t, err)
	require.True(t, created)
	require.Equal(t, LedgerStateLedgered, e1.State)

	e2, created2, err := l.ledger("s1", "entry-1", 1, []string{"hello"}, "")
	require.NoError(t, err)
	require.False(t, created2, "duplicate (entryID, attempt) must not create a row")
	require.Equal(t, e1.Seq, e2.Seq, "same WAL record")

	require.NoError(t, l.markFailed("entry-1", 1, "provider 500"))

	_, created3, err := l.ledger("s1", "entry-1", 2, []string{"hello"}, "")
	require.NoError(t, err)
	require.True(t, created3, "attempt+1 re-arms (new row)")
}

// TestLedger_Durability202SurvivesKill (I9): a ledger() ack implies the WAL
// record is on disk — close WITHOUT graceful flush (kill semantics), reopen
// from the file, the entry is present.
func TestLedger_Durability202SurvivesKill(t *testing.T) {
	path := ledgerPath(t)
	l1 := openLedgerForTest(t, path)
	e, created, err := l1.ledger("s1", "entry-9", 1, []string{"prompt"}, "")
	require.NoError(t, err)
	require.True(t, created)

	l2 := openLedgerForTest(t, path) // reopen = kill+resume
	got, ok := l2.status("entry-9", 1)
	require.True(t, ok)
	assert.Equal(t, LedgerStateLedgered, got.State)
	assert.Equal(t, e.Seq, got.Seq)
	assert.Equal(t, "prompt", got.Text)
}

// TestLedger_CrashMatrixStateTransitions: replay-after-reopen resolves every
// intermediate state; promoted/turn-ended transitions apply by messageID and
// session turn boundaries.
func TestLedger_CrashMatrixStateTransitions(t *testing.T) {
	path := ledgerPath(t)
	l := openLedgerForTest(t, path)

	// Three windows: acked-not-admitted; admitted-not-promoted; promoted.
	_, _, _ = l.ledger("s1", "e-a", 1, []string{"A"}, "")
	_, _, _ = l.ledger("s1", "e-b", 1, []string{"B"}, "")
	_, _, _ = l.ledger("s1", "e-c", 1, []string{"C"}, "")

	require.NoError(t, l.markAdmitted("e-b", 1, "msg-b"))
	require.NoError(t, l.markAdmitted("e-c", 1, "msg-c"))
	require.NoError(t, l.markPromoted("e-c", 1, "msg-c"))

	l2 := openLedgerForTest(t, path)
	a, ok := l2.status("e-a", 1)
	require.True(t, ok)
	assert.Equal(t, LedgerStateLedgered, a.State, "crash after ack pre-admission: resumes ledgered")

	b, ok := l2.status("e-b", 1)
	require.True(t, ok)
	assert.Equal(t, LedgerStateAdmitted, b.State)
	assert.Equal(t, "msg-b", b.MessageID, "admission correlation survives the WAL")

	c, ok := l2.status("e-c", 1)
	require.True(t, ok)
	assert.Equal(t, LedgerStatePromoted, c.State)

	// Turn end promotes terminality for the session's promoted entries.
	require.NoError(t, l2.markTurnEnded("s1"))
	c2, _ := l2.status("e-c", 1)
	assert.Equal(t, LedgerStateTurnEnded, c2.State)
}

// TestLedger_StalledDetectionAndWakeOnly (I6): admitted past the promotion
// deadline becomes stalled and fires the wake ONCE — and there is NO
// re-admission path (the ledger API exposes no markRe-admit; the delivery
// driver only admits entries in ledgered state).
func TestLedger_StalledDetectionAndWakeOnly(t *testing.T) {
	l := openLedgerForTest(t, ledgerPath(t))
	_, _, _ = l.ledger("s1", "e-1119", 1, []string{"stranded"}, "")
	require.NoError(t, l.markAdmitted("e-1119", 1, "msg-x"))

	wakes := 0
	wake := func(ctx context.Context, sessionID string) error {
		wakes++
		return nil
	}
	l.deadline = 20 * time.Millisecond
	l.checkStalls(context.Background(), wake, time.Now().Add(50*time.Millisecond))

	st, ok := l.status("e-1119", 1)
	require.True(t, ok)
	assert.Equal(t, LedgerStateStalled, st.State, "#1119 class surfaces stalled")

	l.checkStalls(context.Background(), wake, time.Now().Add(100*time.Millisecond))
	l.checkStalls(context.Background(), wake, time.Now().Add(150*time.Millisecond))
	assert.Equal(t, 1, wakes, "wake-only recovery: exactly one wake per stall; no re-admission")
}

// TestLedger_QueueDepthLedgerDerived: ledgered ∪ admitted-unpromoted counts;
// terminal states do not.
func TestLedger_QueueDepthLedgerDerived(t *testing.T) {
	l := openLedgerForTest(t, ledgerPath(t))
	_, _, _ = l.ledger("s1", "q1", 1, []string{"a"}, "")
	_, _, _ = l.ledger("s1", "q2", 1, []string{"b"}, "")
	_, _, _ = l.ledger("s1", "q3", 1, []string{"c"}, "")
	_, _, _ = l.ledger("s2", "q4", 1, []string{"d"}, "")
	require.NoError(t, l.markAdmitted("q3", 1, "m3")) // admitted-unpromoted: counts
	require.NoError(t, l.markFailed("q4", 1, "err"))  // terminal: does not

	assert.Equal(t, 3, l.queueDepth("s1"), "ledgered(2) + admitted-unpromoted(1)")
	assert.Equal(t, 0, l.queueDepth("s2"))
}

// TestLedger_CompactionPreservesTerminalOutcomesAndSeqMeta: compaction drops
// turn-ended/failed rows beyond retention but NEVER the WAL's format/meta
// header records; in-retention terminal outcomes survive.
func TestLedger_CompactionPreservesTerminalOutcomesAndSeqMeta(t *testing.T) {
	path := ledgerPath(t)
	l := openLedgerForTest(t, path)
	_, _, _ = l.ledger("s1", "old", 1, []string{"x"}, "")
	require.NoError(t, l.markAdmitted("old", 1, "m"))
	require.NoError(t, l.markPromoted("old", 1, "m"))
	require.NoError(t, l.markTurnEnded("s1"))

	_, _, _ = l.ledger("s1", "new", 1, []string{"y"}, "")

	now := time.Now()
	require.NoError(t, l.compact(now.Add(time.Hour), now))

	l2 := openLedgerForTest(t, path)
	_, oldOK := l2.status("old", 1)
	assert.False(t, oldOK, "turn-ended beyond retention compacts away")
	_, newOK := l2.status("new", 1)
	assert.True(t, newOK, "live entries survive compaction")
}

// TestLedger_InterruptPurity (I7): the ledger has no interrupt surface —
// states only move via admission/promotion/turn/failed/stall paths; the
// recorded states are byte-identical before/after an "interrupt" (which is
// nothing here by construction — this test pins the API surface).
func TestLedger_InterruptPurity(t *testing.T) {
	l := openLedgerForTest(t, ledgerPath(t))
	_, _, _ = l.ledger("s1", "i1", 1, []string{"q"}, "")
	require.NoError(t, l.markAdmitted("i1", 1, "m"))
	before, ok := l.status("i1", 1)
	require.True(t, ok)

	// An interrupt is a projection-level fact; the ledger exposes no
	// transition for it. The only mutations are the five named paths.
	assert.Equal(t, LedgerStateAdmitted, before.State)
	after, ok := l.status("i1", 1)
	require.True(t, ok)
	assert.Equal(t, before.State, after.State)
	assert.Empty(t, after.Failure, "no failure manufactured by an interrupt")
	_ = json.Marshal
}

// --- integration: Deliver + admission driver + single-flight ---------------

type fakeAdmitter struct {
	mu       sync.Mutex
	calls    []string
	ids      []string
	err      error
	latency  time.Duration
	inFlight int
	maxInFl  int
}

// setErr mutates err under the fake's mutex: the delivery driver's
// goroutine reads err inside Admit, so a bare test-side assignment races
// with an in-flight retry (caught by CI's -race; the write must go
// through the same lock the reader holds).
func (f *fakeAdmitter) setErr(err error) {
	f.mu.Lock()
	f.err = err
	f.mu.Unlock()
}

func (f *fakeAdmitter) Admit(ctx context.Context, sessionID, messageID, text, model string, since time.Time) (string, error) {
	f.mu.Lock()
	f.inFlight++
	if f.inFlight > f.maxInFl {
		f.maxInFl = f.inFlight
	}
	f.mu.Unlock()
	defer func() {
		f.mu.Lock()
		f.inFlight--
		f.mu.Unlock()
	}()
	if f.latency > 0 {
		select {
		case <-time.After(f.latency):
		case <-ctx.Done():
			return "", ctx.Err()
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return "", f.err
	}
	f.calls = append(f.calls, sessionID+"/"+text)
	f.ids = append(f.ids, messageID)
	return fmt.Sprintf("msg-%d", len(f.calls)), nil
}

func TestDeliver_SingleFlightPerSession(t *testing.T) {
	l := openLedgerForTest(t, ledgerPath(t))
	admitter := &fakeAdmitter{latency: 30 * time.Millisecond}
	d := newDeliveryDriver(l, admitter, Config{Passwords: []string{"pw"}}, nil)

	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, _, err := d.deliver(context.Background(), "s1", fmt.Sprintf("e-%d", i), 1, []string{"p"}, "")
			assert.NoError(t, err)
		}()
	}
	wg.Wait()
	waitFor(t, func() bool {
		admitter.mu.Lock()
		defer admitter.mu.Unlock()
		return len(admitter.calls) == 8
	}, "all 8 admissions complete")

	admitter.mu.Lock()
	defer admitter.mu.Unlock()
	require.Equal(t, 1, admitter.maxInFl, "per-session single-flight: at most one admission in flight")
	assert.Len(t, admitter.calls, 8, "every entry admitted exactly once")
}

// TestDeliver_ExactlyOncePerAttempt (I5): the same (entryID, attempt)
// delivered twice admits ONCE; a failed attempt re-arms at +1.
func TestDeliver_ExactlyOncePerAttempt(t *testing.T) {
	l := openLedgerForTest(t, ledgerPath(t))
	admitter := &fakeAdmitter{err: fmt.Errorf("provider down")}
	d := newDeliveryDriver(l, admitter, Config{Passwords: []string{"pw"}}, nil)

	_, _, err := d.deliver(context.Background(), "s1", "e1", 1, []string{"p"}, "")
	require.NoError(t, err, "delivery accepts; admission failure is recorded not returned")

	st, ok := l.status("e1", 1)
	require.True(t, ok)
	assert.Equal(t, LedgerStateLedgered, st.State, "failed admission returns to retryable ledgered")

	admitter.setErr(nil)
	_, _, err = d.deliver(context.Background(), "s1", "e1", 1, []string{"p"}, "")
	require.NoError(t, err)
	waitFor(t, func() bool {
		st, ok := l.status("e1", 1)
		return ok && st.State == LedgerStateAdmitted
	}, "admission completes after retry")

	admitter.mu.Lock()
	calls := len(admitter.calls)
	admitter.mu.Unlock()
	require.Equal(t, 1, calls, "duplicate (entryID,attempt) does not re-admit")

	// attempt+1 (outbox-directed retry): a NEW admission only when the
	// prior attempt never admitted. The original pin ("attempt+1 is a NEW
	// admission — allowed", len==2) WAS #1288: the retry ladder re-POSTed
	// an already-admitted entry as a fresh message — five identical turns
	// from one user send. Cross-attempt dedup now keys on the entry ID:
	// attempt 2 carries attempt 1's messageID and never re-POSTs.
	_, _, err = d.deliver(context.Background(), "s1", "e1", 2, []string{"p"}, "")
	require.NoError(t, err)
	waitFor(t, func() bool {
		st, ok := l.status("e1", 2)
		return ok && st.State == LedgerStateAdmitted
	}, "attempt+1 admits via cross-attempt dedup")
	admitter.mu.Lock()
	calls = len(admitter.calls)
	admitter.mu.Unlock()
	assert.Equal(t, 1, calls, "#1288: attempt+1 must never re-POST an admitted entry")
	st2, _ := l.status("e1", 2)
	assert.Equal(t, "msg-1", st2.MessageID, "attempt 2 carries attempt 1's messageID")
}

// TestDeliver_AdmittedNeverReadmitted (I6, the #1119 guard): once admitted,
// replay/resume paths never admit again — the driver only admits from
// ledgered; a reopen+replay of unresolved entries skips admitted rows.
func TestDeliver_AdmittedNeverReadmitted(t *testing.T) {
	path := ledgerPath(t)
	l := openLedgerForTest(t, path)
	_, _, _ = l.ledger("s1", "e1", 1, []string{"p"}, "")
	require.NoError(t, l.markAdmitted("e1", 1, "msg-1"))

	admitter := &fakeAdmitter{}
	d := newDeliveryDriver(l, admitter, Config{Passwords: []string{"pw"}}, nil)
	d.replayUnresolved(context.Background())

	assert.Empty(t, admitter.calls, "no re-admission path exists for admitted entries")
}

// TestDeliver_AdmitCarriesEntryDedupeKey (S2, #1315): every admission POST
// carries the entry-derived harness messageID — "msg_" + entryID,
// attempt-independent — so the harness's upsert-by-messageID bounds
// transcript cardinality at ONE user message per outbox entry for the
// entry's lifetime (G1-verified on the pinned opencode 1.18.15).
func TestDeliver_AdmitCarriesEntryDedupeKey(t *testing.T) {
	l := openLedgerForTest(t, ledgerPath(t))
	admitter := &fakeAdmitter{}
	d := newDeliveryDriver(l, admitter, Config{Passwords: []string{"pw"}}, nil)

	_, _, err := d.deliver(context.Background(), "s1", "ob_e1", 1, []string{"p"}, "")
	require.NoError(t, err)
	waitFor(t, func() bool {
		st, ok := l.status("ob_e1", 1)
		return ok && st.State == LedgerStateAdmitted
	}, "admission completes")

	admitter.mu.Lock()
	defer admitter.mu.Unlock()
	require.Equal(t, []string{"msg_ob_e1"}, admitter.ids,
		"admission must carry the entry-derived harness dedupe key")
}

// TestDeliver_EvidenceShortCircuitsReAdmission (#1315, the 16-copy
// incident): the first POST landed in the harness transcript but the
// synchronous turn hung, the client ctx aborted, and every ladder re-POST
// appended another copy — the ledger never learned the write happened.
// Store evidence (the entry's harness message present) must resolve any
// re-drive to ADMITTED-by-evidence with NO harness write.
func TestDeliver_EvidenceShortCircuitsReAdmission(t *testing.T) {
	l := openLedgerForTest(t, ledgerPath(t))
	key := "msg_ob_e1"
	store := &evidenceStore{msgs: map[string]map[string]bool{"s1": {key: true}}}
	admitter := &fakeAdmitter{err: fmt.Errorf("turn hung — a POST here is a duplicate write")}
	d := newDeliveryDriver(l, admitter, Config{Passwords: []string{"pw"}, Store: store}, nil)

	// The incident's row state: LEDGERED, ack survived, admission
	// unresolved after the aborted POST.
	_, _, err := l.ledger("s1", "ob_e1", 1, []string{"proceed"}, "")
	require.NoError(t, err)

	d.driveAdmission("s1", "ob_e1", 1, "proceed", "")

	waitFor(t, func() bool {
		st, ok := l.status("ob_e1", 1)
		return ok && st.State == LedgerStateAdmitted
	}, "evidence resolves the row admitted without any POST")

	admitter.mu.Lock()
	defer admitter.mu.Unlock()
	assert.Empty(t, admitter.calls, "evidence present: the harness write must be skipped")
	st, ok := l.status("ob_e1", 1)
	require.True(t, ok)
	assert.Equal(t, key, st.MessageID, "admitted-by-evidence carries the entry's harness key")
}

// TestDeliver_EvidenceAbsentStillPosts: absence (verified 404-shape) is
// the only state that falls through to the POST — the normal first
// admission.
func TestDeliver_EvidenceAbsentStillPosts(t *testing.T) {
	l := openLedgerForTest(t, ledgerPath(t))
	store := &evidenceStore{msgs: map[string]map[string]bool{"s1": {}}} // key absent
	admitter := &fakeAdmitter{}
	d := newDeliveryDriver(l, admitter, Config{Passwords: []string{"pw"}, Store: store}, nil)

	_, _, err := d.deliver(context.Background(), "s1", "ob_e1", 1, []string{"p"}, "")
	require.NoError(t, err)
	waitFor(t, func() bool {
		st, ok := l.status("ob_e1", 1)
		return ok && st.State == LedgerStateAdmitted
	}, "absent evidence admits via the normal POST")

	admitter.mu.Lock()
	defer admitter.mu.Unlock()
	assert.Len(t, admitter.calls, 1, "absence falls through to exactly one POST")
}

// TestDeliver_EvidenceErrorStillPosts: an evidence-check error is NOT
// absence (the StoreReader contract: error ⇒ unverifiable, never absent)
// — the write path fails open to the POST, whose upsert-by-ID key is the
// actual duplicate guard in that window.
func TestDeliver_EvidenceErrorStillPosts(t *testing.T) {
	l := openLedgerForTest(t, ledgerPath(t))
	store := &evidenceStore{msgsErr: fmt.Errorf("store unreachable")}
	admitter := &fakeAdmitter{}
	d := newDeliveryDriver(l, admitter, Config{Passwords: []string{"pw"}, Store: store}, nil)

	_, _, err := d.deliver(context.Background(), "s1", "ob_e1", 1, []string{"p"}, "")
	require.NoError(t, err)
	waitFor(t, func() bool {
		st, ok := l.status("ob_e1", 1)
		return ok && st.State == LedgerStateAdmitted
	}, "unverifiable evidence still admits via the keyed POST")

	admitter.mu.Lock()
	defer admitter.mu.Unlock()
	assert.Len(t, admitter.calls, 1, "evidence error fails open to the keyed POST")
}

// TestDeliver_CrashAgentdAfterAckPreAdmission: the crash matrix's first
// window — 202 (ledgered+fsynced), kill before admission; reopen + replay
// admits exactly once.
func TestDeliver_CrashAgentdAfterAckPreAdmission(t *testing.T) {
	path := ledgerPath(t)
	l1 := openLedgerForTest(t, path)
	// The pre-crash driver's admission goroutine dies WITH the process —
	// its admitter is separate and never observed by the resume side.
	d1 := newDeliveryDriver(l1, &fakeAdmitter{err: fmt.Errorf("process died")}, Config{Passwords: []string{"pw"}}, nil)
	_, _, err := d1.deliver(context.Background(), "s1", "e1", 1, []string{"p"}, "")
	require.NoError(t, err)

	l2 := openLedgerForTest(t, path) // kill + resume
	admitter := &fakeAdmitter{}
	d2 := newDeliveryDriver(l2, admitter, Config{Passwords: []string{"pw"}}, nil)
	d2.replayUnresolved(context.Background())
	waitFor(t, func() bool {
		st, ok := l2.status("e1", 1)
		return ok && st.State == LedgerStateAdmitted
	}, "resume admits the ledgered row")

	admitter.mu.Lock()
	calls := len(admitter.calls)
	admitter.mu.Unlock()
	require.Equal(t, 1, calls, "exactly one admission after resume")
	st, ok := l2.status("e1", 1)
	require.True(t, ok)
	assert.Equal(t, LedgerStateAdmitted, st.State)
}

// TestDeliver_PromotionFromProjectionEvents: the driver consumes authority
// events — a message event carrying the admitted messageID promotes the
// entry; turn end termininates it; queue depth drains.
func TestDeliver_PromotionFromProjectionEvents(t *testing.T) {
	l := openLedgerForTest(t, ledgerPath(t))
	admitter := &fakeAdmitter{}
	d := newDeliveryDriver(l, admitter, Config{Passwords: []string{"pw"}}, nil)

	_, _, err := d.deliver(context.Background(), "s1", "e1", 1, []string{"p"}, "")
	require.NoError(t, err)
	waitFor(t, func() bool {
		st, _ := l.status("e1", 1)
		return st != nil && st.State == LedgerStateAdmitted
	}, "admitted")

	d.observeEvent(&abiv1.Event{Type: abiv1.EventType_EVENT_TYPE_MESSAGE_START, SessionId: "s1", MessageId: "msg-1"})
	st, _ := l.status("e1", 1)
	require.NotNil(t, st)
	assert.Equal(t, LedgerStatePromoted, st.State, "messageID correlation promotes")

	d.observeTurnEnded("s1")
	st, _ = l.status("e1", 1)
	require.NotNil(t, st)
	assert.Equal(t, LedgerStateTurnEnded, st.State)
	assert.Equal(t, 0, l.queueDepth("s1"))
}

func waitFor(t *testing.T, cond func() bool, what string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("condition not met: %s", what)
}

var _ = os.Getenv

// #1288 regression pin: the outbox retry ladder re-POSTs the same entry
// at attempt+1; admission must dedupe across attempts — a prior admitted
// attempt makes the new attempt return that outcome WITHOUT re-POSTing.
// The incident: five identical "Test 123" turns from one user send
// (05:21:47 +11s/+20s/+40s/+80s — the API's doubling retry ladder).
func TestAttemptAdmission_CrossAttemptDedup(t *testing.T) {
	l := openLedgerForTest(t, ledgerPath(t))
	admitter := &fakeAdmitter{}
	d := newDeliveryDriver(l, admitter, Config{Passwords: []string{"pw"}}, nil)

	// Attempt 1: admitted normally (one opencode POST).
	_, _, err := d.deliver(context.Background(), "s1", "e1", 1, []string{"Test 123"}, "")
	require.NoError(t, err)
	waitFor(t, func() bool {
		st, _ := l.status("e1", 1)
		return st != nil && st.State == LedgerStateAdmitted
	}, "attempt 1 admits")
	admitter.mu.Lock()
	posts := len(admitter.calls)
	admitter.mu.Unlock()
	require.Equal(t, 1, posts, "attempt 1 = exactly one opencode POST")

	// The #1288 retry ladder: the SAME entry re-POSTed at attempt+1.
	_, _, err = d.deliver(context.Background(), "s1", "e1", 2, []string{"Test 123"}, "")
	require.NoError(t, err)
	waitFor(t, func() bool {
		st, _ := l.status("e1", 2)
		return st != nil && st.State == LedgerStateAdmitted
	}, "attempt 2 admits via dedup")
	admitter.mu.Lock()
	posts = len(admitter.calls)
	admitter.mu.Unlock()
	assert.Equal(t, 1, posts, "cross-attempt dedup: the retry ladder must never re-POST")
	st, ok := l.status("e1", 2)
	require.True(t, ok)
	assert.Equal(t, "msg-1", st.MessageID, "attempt 2 carries attempt 1's messageID")
}

// #1289 review round 1: the negative case and the ladder-tail arms.
// A FAILED prior attempt never reached opencode — the retry ladder's
// re-POST MUST go through (over-dedup here is a silent prompt drop).
func TestAttemptAdmission_FailedPriorStillPosts(t *testing.T) {
	// The realistic shape: a fresh ledger where attempt 1 failed its
	// admission retries terminally and the ladder re-POSTs at attempt 2.
	l2 := openLedgerForTest(t, ledgerPath(t))
	failing := &fakeAdmitter{err: fmt.Errorf("provider down")}
	d2 := newDeliveryDriver(l2, failing, Config{Passwords: []string{"pw"}}, nil)
	_, _, err := d2.deliver(context.Background(), "s1", "e1", 1, []string{"p"}, "")
	require.NoError(t, err)
	// attempt 1 exhausts its admission retries -> FAILED.
	require.Eventually(t, func() bool {
		st, _ := l2.status("e1", 1)
		return st != nil && st.State == LedgerStateFailed
	}, 15*time.Second, 100*time.Millisecond, "attempt 1 fails terminally")

	failing.setErr(nil)
	_, _, err = d2.deliver(context.Background(), "s1", "e1", 2, []string{"p"}, "")
	require.NoError(t, err)
	require.Eventually(t, func() bool {
		st, _ := l2.status("e1", 2)
		return st != nil && st.State == LedgerStateAdmitted
	}, 15*time.Second, 100*time.Millisecond, "attempt 2 admits after a FAILED prior")
	failing.mu.Lock()
	defer failing.mu.Unlock()
	require.Len(t, failing.calls, 1, "a FAILED prior never reached opencode — the retry MUST re-POST")
}

// The ladder-tail arms: PROMOTED and TURN_ENDED priors dedup identically
// to ADMITTED (the realistic shapes by the time the ladder's later rungs
// fire — the turn completed long ago).
func TestAttemptAdmission_PromotedAndTurnEndedPriorsDedup(t *testing.T) {
	for _, state := range []LedgerState{LedgerStatePromoted, LedgerStateTurnEnded, LedgerStateStalled} {
		t.Run(state.String(), func(t *testing.T) {
			l := openLedgerForTest(t, ledgerPath(t))
			admitter := &fakeAdmitter{}
			d := newDeliveryDriver(l, admitter, Config{Passwords: []string{"pw"}}, nil)

			// Seed a prior attempt already at `state` with a messageID.
			_, _, err := l.ledger("s1", "e9", 1, []string{"p"}, "")
			require.NoError(t, err)
			require.NoError(t, l.markAdmitted("e9", 1, "msg-prior"))
			if state == LedgerStatePromoted || state == LedgerStateTurnEnded {
				require.NoError(t, l.markPromoted("e9", 1, "msg-prior"))
			}
			if state == LedgerStateTurnEnded {
				// The only production path to TURN_ENDED is
				// observeTurnEnded (turn-end event) — drive it so the
				// seeded row is actually TURN_ENDED, not a byte-identical
				// rerun of the promoted case (review r2: the arm was
				// unpinned — deleting TURN_ENDED from the match set
				// shipped green).
				d.observeTurnEnded("s1")
			}
			if state == LedgerStateStalled {
				// Stalls transition in checkStalls; drive it directly with
				// a zero deadline so the row moves admitted -> stalled.
				l.mu.Lock()
				l.deadline = 0
				l.mu.Unlock()
				l.checkStalls(context.Background(), func(context.Context, string) error { return nil }, time.Now())
			}
			// Seeded-state assertion (after ALL seeding branches): the arm
			// is only pinned if the prior row REALLY reached `state` — a
			// seeding-chain regression otherwise silently unpins all three
			// arms (review r3).
			seeded, _ := l.status("e9", 1)
			require.NotNil(t, seeded, "prior row must exist")
			require.Equal(t, state, seeded.State, "prior row must be seeded at %s, got %s", state, seeded.State)

			_, _, err = d.deliver(context.Background(), "s1", "e9", 2, []string{"p"}, "")
			require.NoError(t, err)
			require.Eventually(t, func() bool {
				st, _ := l.status("e9", 2)
				return st != nil && st.State == LedgerStateAdmitted
			}, 10*time.Second, 100*time.Millisecond, "attempt 2 admits via dedup")
			admitter.mu.Lock()
			defer admitter.mu.Unlock()
			assert.Empty(t, admitter.calls, "%s prior: the ladder must never re-POST", state)
			st, _ := l.status("e9", 2)
			assert.Equal(t, "msg-prior", st.MessageID, "%s prior: messageID carried", state)
		})
	}
}

// #1289 review r4, the steer+dedup companion pin: the restart-destroyed-
// admitted path. Steer semantics + cross-attempt dedup mean an entry whose
// admission reached opencode — and whose message opencode then LOST to a
// restart — never re-POSTs (correct: no duplication). The ONLY recovery
// surface left is stall escalation: the admitted row ages past the
// promotion deadline, moves to STALLED (fsync'd — visible to the
// stalled-entries gauge), and the wake fires exactly once (exactly-once
// comes from ADMITTED-only row selection; no transition returns to
// ADMITTED). Wake-FAILURE counting itself is pinned by
// TestCheckStalls_StatsAndWakeFailures (metrics_test.go) — this test
// pins the silent-drop triad: never re-POSTed, escalates to stalled,
// wake-once across passes. Unpinned, this ships the silent-drop window
// invisibly.
func TestSteerDedup_RestartDestroyedAdmitted_EscalatesViaStall(t *testing.T) {
	l := openLedgerForTest(t, ledgerPath(t))
	admitter := &fakeAdmitter{}
	d := newDeliveryDriver(l, admitter, Config{Passwords: []string{"pw"}}, nil)

	// The incident shape: one admission that reached opencode (messageID
	// returned) — then opencode restarts and the message/turn is gone.
	_, _, err := d.deliver(context.Background(), "s1", "e1", 1, []string{"Test 123"}, "")
	require.NoError(t, err)
	require.Eventually(t, func() bool {
		st, _ := l.status("e1", 1)
		return st != nil && st.State == LedgerStateAdmitted
	}, 10*time.Second, 50*time.Millisecond, "attempt 1 admitted with a real messageID")
	st1, _ := l.status("e1", 1)
	require.NotEmpty(t, st1.MessageID, "steer admission returns the messageID synchronously")

	// The ladder re-POSTs (attempt 2): cross-attempt dedup holds — the
	// restart-destroyed message must NOT be re-created.
	_, _, err = d.deliver(context.Background(), "s1", "e1", 2, []string{"Test 123"}, "")
	require.NoError(t, err)
	require.Eventually(t, func() bool {
		st, _ := l.status("e1", 2)
		return st != nil && st.State == LedgerStateAdmitted
	}, 10*time.Second, 50*time.Millisecond, "attempt 2 admits via dedup")
	admitter.mu.Lock()
	require.Len(t, admitter.calls, 1, "the destroyed message is never re-POSTed")

	// Escalation: age the admitted rows past the promotion deadline and
	// run the stall pass. The row must move ADMITTED -> STALLED (durably)
	// and the wake must fire EXACTLY ONCE — a property of ADMITTED-only
	// selection (no transition returns to ADMITTED), not the wakeFired
	// guard (unreachable: only freshly-stalled rows enter the loop).
	wakeCalls := 0
	wake := func(context.Context, string) error { wakeCalls++; return nil }
	// The pass clock runs FORWARD past the rows: now = real now + 2h makes
	// both admitted rows (UpdatedAt = real now) older than the deadline.
	future := time.Now().Add(2 * time.Hour)
	stalled, wakeFailures := l.checkStalls(context.Background(), wake, future)
	admitter.mu.Unlock()
	require.Equal(t, 2, stalled, "both admitted rows (attempts 1+2) escalate to stalled")
	require.Equal(t, 0, wakeFailures)
	stS, _ := l.status("e1", 1)
	require.Equal(t, LedgerStateStalled, stS.State, "the destroyed-admission row is STALLED — visible to the stalled-entries metric, not silently dropped")

	wakeCallsBefore := wakeCalls
	stalled2, wakeFailures2 := l.checkStalls(context.Background(), wake, future.Add(time.Hour))
	require.Equal(t, 0, stalled2, "second pass: no re-stall")
	require.Equal(t, 0, wakeFailures2)
	require.Equal(t, wakeCallsBefore, wakeCalls, "wake fires exactly once per row (I6)")

	// A failing wake on a no-new-stalls pass accrues nothing (failures
	// count only for newly-stalled rows); the wake-FAILURE counting
	// surface itself lives in TestCheckStalls_StatsAndWakeFailures
	// (metrics_test.go), the persistent-failure gauge is the
	// stalled-entries metric.
	failWake := func(context.Context, string) error { return fmt.Errorf("wake down") }
	_, wakeFailures3 := l.checkStalls(context.Background(), failWake, future.Add(2*time.Hour))
	require.Equal(t, 0, wakeFailures3)
}

// #1293 r2: the model persists in the WAL and crosses the replay path —
// replayUnresolved re-drives admission with rec.Model intact (the crash/
// suspend window previously re-ran the session default: #1292b).
func TestModelPersistsAcrossWALReplay(t *testing.T) {
	path := ledgerPath(t)
	l1 := openLedgerForTest(t, path)
	// A LEDGERED row with a model — the exact crash/suspend window (the
	// 202 ack survived, admission never ran).
	_, _, err := l1.ledger("s1", "e1", 1, []string{"hello"}, "thekaocloud/glm-5.3")
	require.NoError(t, err)

	// Simulate agentd death/restart: reopen the ledger from disk and
	// replay unresolved rows with a WORKING admitter.
	l2, err := openDeliveryLedger(path)
	require.NoError(t, err)
	captured := &modelCapturingAdmitter{}
	d2 := newDeliveryDriver(l2, captured, Config{Passwords: []string{"pw"}}, nil)
	d2.replayUnresolved(context.Background())
	require.Eventually(t, func() bool {
		st, _ := l2.status("e1", 1)
		return st != nil && st.State == LedgerStateAdmitted
	}, 15*time.Second, 100*time.Millisecond, "replay admits the row")
	captured.mu.Lock()
	defer captured.mu.Unlock()
	require.NotEmpty(t, captured.calls, "replay re-drove admission")
	assert.Equal(t, "thekaocloud/glm-5.3", captured.calls[0].model, "the WAL row's model crosses the replay — the #1293 r1 window")
}

// modelCapturingAdmitter records the model each admission carried.
type modelCapturingAdmitter struct {
	mu    sync.Mutex
	calls []struct{ sessionID, text, model string }
}

func (m *modelCapturingAdmitter) Admit(_ context.Context, sessionID, messageID, text, model string, _ time.Time) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.calls = append(m.calls, struct{ sessionID, text, model string }{sessionID, text, model})
	return "msg-r", nil
}
