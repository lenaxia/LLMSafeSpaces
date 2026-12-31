// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package sessionstate

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	abiv1 "github.com/lenaxia/llmsafespaces/pkg/abi/v1"
	"github.com/lenaxia/llmsafespaces/pkg/agentd/sharedmode"
	"go.uber.org/zap"
)

// LedgerState is the M2 state machine:
//
//	ledgered → admitted → promoted → turn-ended
//
// with `failed` (per attempt, terminal for THAT attempt — re-armable at
// attempt+1) and `stalled` (admitted past the promotion deadline —
// recovered by WAKE ONLY, never re-admitted; I6).
type LedgerState int

const (
	LedgerStateUnspecified LedgerState = iota
	LedgerStateLedgered
	LedgerStateAdmitted
	LedgerStatePromoted
	LedgerStateTurnEnded
	LedgerStateStalled
	LedgerStateFailed
)

// String returns the lowercase wire name (metric labels, logs).
func (s LedgerState) String() string {
	switch s {
	case LedgerStateLedgered:
		return "ledgered"
	case LedgerStateAdmitted:
		return "admitted"
	case LedgerStatePromoted:
		return "promoted"
	case LedgerStateTurnEnded:
		return "turn_ended"
	case LedgerStateStalled:
		return "stalled"
	case LedgerStateFailed:
		return "failed"
	}
	return "unknown"
}

func (s LedgerState) proto() abiv1.LedgerState {
	switch s {
	case LedgerStateLedgered:
		return abiv1.LedgerState_LEDGER_STATE_LEDGERED
	case LedgerStateAdmitted:
		return abiv1.LedgerState_LEDGER_STATE_ADMITTED
	case LedgerStatePromoted:
		return abiv1.LedgerState_LEDGER_STATE_PROMOTED
	case LedgerStateTurnEnded:
		return abiv1.LedgerState_LEDGER_STATE_TURN_ENDED
	case LedgerStateStalled:
		return abiv1.LedgerState_LEDGER_STATE_STALLED
	case LedgerStateFailed:
		return abiv1.LedgerState_LEDGER_STATE_FAILED
	default:
		return abiv1.LedgerState_LEDGER_STATE_UNSPECIFIED
	}
}

// ledgerKey identifies a WAL row: the outbox's (entryID, attempt) — the
// dedupe scope of I5.
type ledgerKey struct {
	EntryID string
	Attempt uint32
}

// ledgerRecord is one WAL row. Terminal outcome retention (compaction
// policy) is independent of any consumer cursor; the seq-cursor meta row
// (format header) is uncompactable by construction — it is not a
// ledgerRecord.
type ledgerRecord struct {
	Seq       uint64      `json:"seq"`
	SessionID string      `json:"session_id"`
	EntryID   string      `json:"entry_id"`
	Attempt   uint32      `json:"attempt"`
	State     LedgerState `json:"state"`
	Text      string      `json:"text"` // joined delivery parts (multi-text join rule, D3)
	Model     string      `json:"model,omitempty"`
	MessageID string      `json:"message_id,omitempty"`
	Failure   string      `json:"failure,omitempty"`
	// CreatedAt is the row's IMMUTABLE creation stamp (#2165 review r3):
	// set once at ledger(), never bumped by transition/advanceSweep —
	// every state change bumps UpdatedAt (the transition clock), but
	// the Admitter's idempotence floor (entrySince) needs the moment
	// the ENTRY first entered the WAL, which survives the retry
	// ladder's FAILED transitions and the outbox's attempt+1 re-arm.
	// omitempty keeps pre-#2165 WAL rows decodable (zero ⇒ entrySince
	// falls back to UpdatedAt).
	CreatedAt time.Time `json:"created_at,omitempty"`
	UpdatedAt time.Time `json:"updated_at"`
	wakeFired bool
}

const ledgerFormatVersion = 1

// deliveryLedger is the PVC-backed WAL on the platform/ subPath. Format:
// one JSON record per line; the FIRST line is the format header
// {"format":1} — written at creation, never compacted, never a delivery
// record. Every mutation is an append + fsync BEFORE the caller proceeds
// (I9: the ledger() ack — the 202 equivalent — implies durability).
type deliveryLedger struct {
	mu       sync.Mutex
	path     string
	file     *os.File
	nextSeq  uint64
	rows     map[ledgerKey]*ledgerRecord
	deadline time.Duration
	// admissionDeadline bounds LEDGERED rows (#1311 deadlines-on-every-state).
	admissionDeadline time.Duration
	// held marks the LEDGERED rows a live driver is re-driving on
	// ErrAdmissionHeld (in memory only: a boot replay re-marks them).
	// The sweep's admission deadline skips them: after an abort the
	// session is idle while pi still holds the message in its queue,
	// and failing the row would re-arm the outbox for a message that
	// is about to land.
	held map[ledgerKey]bool
	// renameFn is compact()'s swap step (tmp → WAL), injectable so the
	// #2194 atomicity pin can fault the rename after a durable rewrite
	// (default os.Rename).
	renameFn func(old, new string) error
}

func openDeliveryLedger(path string) (*deliveryLedger, error) {
	if err := sharedmode.MkdirAll(filepath.Dir(path)); err != nil {
		return nil, fmt.Errorf("sessionstate ledger: dir: %w", err)
	}
	l := &deliveryLedger{
		path:     path,
		nextSeq:  1,
		rows:     map[ledgerKey]*ledgerRecord{},
		deadline: defaultPromotionDeadline,
		// #1311: every ledger state gets a bound — LEDGERED's is the
		// admission deadline (retry envelope ~6s + boot replay; the
		// reconcile sweep fails rows past it, re-armable at attempt+1).
		admissionDeadline: defaultAdmissionDeadline,
		renameFn:          os.Rename,
	}
	created := false
	if _, err := os.Stat(path); os.IsNotExist(err) {
		created = true
	} else if err != nil {
		return nil, err
	}
	f, err := sharedmode.OpenFile(path, os.O_CREATE|os.O_RDWR|os.O_APPEND) // sharedmode rule: the other mode's uid must append after a flip
	if err != nil {
		return nil, fmt.Errorf("sessionstate ledger: open: %w", err)
	}
	l.file = f
	if created {
		if err := l.appendSyncLocked(map[string]any{"format": ledgerFormatVersion}); err != nil {
			_ = f.Close()
			return nil, fmt.Errorf("sessionstate ledger: header: %w", err)
		}
		return l, nil
	}
	// Replay (crash/suspend resume path): rebuild rows from the WAL;
	// the header validates the format version.
	data, err := os.ReadFile(path) //nolint:gosec // deployment-configured platform/ coordinate
	if err != nil {
		_ = f.Close()
		return nil, err
	}
	lines := strings.Split(string(data), "\n")
	first := true
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		var probe map[string]any
		if err := json.Unmarshal([]byte(line), &probe); err != nil {
			// A torn tail line (crash mid-append) is truncated away: the
			// previous fsynced records are the truth.
			break
		}
		if first {
			first = false
			if v, _ := probe["format"].(float64); int(v) != ledgerFormatVersion {
				_ = f.Close()
				return nil, fmt.Errorf("sessionstate ledger: unknown format %v", probe["format"])
			}
			continue
		}
		var rec ledgerRecord
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			break // torn tail
		}
		key := ledgerKey{EntryID: rec.EntryID, Attempt: rec.Attempt}
		if existing, ok := l.rows[key]; !ok || rec.Seq > existing.Seq {
			cp := rec
			l.rows[key] = &cp
		}
		if rec.Seq >= l.nextSeq {
			l.nextSeq = rec.Seq + 1
		}
	}
	return l, nil
}

const defaultPromotionDeadline = 10 * time.Minute

// appendSyncLocked writes one JSON line and fsyncs (I9). mu held.
func (l *deliveryLedger) appendSyncLocked(v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	b = append(b, '\n')
	if _, err := l.file.Write(b); err != nil {
		return err
	}
	return l.file.Sync()
}

func (l *deliveryLedger) writeLocked(rec *ledgerRecord) error {
	rec.Seq = l.nextSeq
	l.nextSeq++
	rec.UpdatedAt = time.Now().UTC()
	if err := l.appendSyncLocked(rec); err != nil {
		return err
	}
	cp := *rec
	l.rows[ledgerKey{EntryID: rec.EntryID, Attempt: rec.Attempt}] = &cp
	return nil
}

// ledger idempotently records a delivery: a duplicate (entryID, attempt)
// returns the existing row WITHOUT a new WAL record (I5 dedupe). The
// returned bool reports whether this call created the row. The ack implies
// fsync-persistence (I9) — a 202 from Deliver is exactly this return.
func (l *deliveryLedger) ledger(sessionID, entryID string, attempt uint32, parts []string, model string) (*ledgerRecord, bool, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	key := ledgerKey{EntryID: entryID, Attempt: attempt}
	if existing, ok := l.rows[key]; ok {
		return snapshotRecord(existing), false, nil
	}
	now := time.Now().UTC()
	state, failure := LedgerStateLedgered, ""
	dismissed := l.isDismissedLocked(entryID)
	if dismissed {
		// A Deliver racing (or following) the user's dismissal: the row
		// is born failed and no admission is driven for it.
		state, failure = LedgerStateFailed, dismissedFailure
	}
	rec := &ledgerRecord{
		SessionID: sessionID,
		EntryID:   entryID,
		Attempt:   attempt,
		State:     state,
		Failure:   failure,
		Text:      strings.Join(parts, "\n"), // D3 multi-text join rule
		// #1293 r1: the model MUST persist in the WAL — replayUnresolved
		// re-drives admission from the row alone, and a row without the
		// model re-runs the session default (the #1292b crash/suspend
		// replay window).
		Model:     model,
		CreatedAt: now,
		UpdatedAt: now,
	}
	if err := l.writeLocked(rec); err != nil {
		return nil, false, err
	}
	return snapshotRecord(l.rows[key]), !dismissed, nil
}

// transition moves a row to `to` when the from-set matches; no-op (with
// the current row returned) otherwise. State monotonicity: admitted→
// promoted→turn-ended is one-way; stalled is admitted-with-alarm; failed
// is per-attempt terminal.
func (l *deliveryLedger) transition(key ledgerKey, to LedgerState, allowed map[LedgerState]bool, messageID, failure string) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	rec, ok := l.rows[key]
	if !ok {
		return fmt.Errorf("sessionstate ledger: no row for %s/%d", key.EntryID, key.Attempt)
	}
	if !allowed[rec.State] {
		return nil // already at/ past the target: idempotent no-op
	}
	if to == LedgerStateAdmitted {
		rec.MessageID = messageID
	}
	if to == LedgerStateFailed {
		rec.Failure = failure
	}
	rec.State = to
	rec.UpdatedAt = time.Now().UTC()
	// A transition is a NEW WAL line with a fresh Seq — replay's
	// last-writer-wins merge (same key, highest Seq) must resolve to the
	// latest state, not the first occurrence.
	rec.Seq = l.nextSeq
	l.nextSeq++
	return l.appendSyncLocked(rec)
}

var fromLedgered = map[LedgerState]bool{LedgerStateLedgered: true}
var fromAdmitted = map[LedgerState]bool{LedgerStateAdmitted: true, LedgerStateStalled: true}

func (l *deliveryLedger) markAdmitted(entryID string, attempt uint32, messageID string) error {
	return l.transition(ledgerKey{entryID, attempt}, LedgerStateAdmitted, fromLedgered, messageID, "")
}

func (l *deliveryLedger) markPromoted(entryID string, attempt uint32, messageID string) error {
	return l.transition(ledgerKey{entryID, attempt}, LedgerStatePromoted, fromAdmitted, messageID, "")
}

func (l *deliveryLedger) markFailed(entryID string, attempt uint32, reason string) error {
	return l.transition(ledgerKey{entryID, attempt}, LedgerStateFailed, fromLedgered, "", reason)
}

// markTurnEnded terminates the session's promoted rows at turn end.
func (l *deliveryLedger) markTurnEnded(sessionID string) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	for key, rec := range l.rows {
		if rec.SessionID != sessionID || rec.State != LedgerStatePromoted {
			continue
		}
		rec.State = LedgerStateTurnEnded
		rec.Seq = l.nextSeq
		l.nextSeq++
		if err := l.appendSyncLocked(rec); err != nil {
			return err
		}
		_ = key
	}
	return nil
}

// checkStalls moves admitted rows older than the deadline to stalled and
// fires the wake exactly once per row (I6: wake-only recovery — there is
// no re-admission path from this state, by construction and by API).
// Returns the stall/wake-failure counts of THIS pass (US-69.12 metrics).
func (l *deliveryLedger) checkStalls(ctx context.Context, wake func(context.Context, string) error, now time.Time) (stalled, wakeFailures int) {
	l.mu.Lock()
	var toStall []*ledgerRecord
	for _, rec := range l.rows {
		if rec.State == LedgerStateAdmitted && now.Sub(rec.UpdatedAt) > l.deadline {
			rec.State = LedgerStateStalled
			rec.Seq = l.nextSeq
			l.nextSeq++
			if err := l.appendSyncLocked(rec); err != nil && logger() != nil {
				logger().Warn("sessionstate ledger: stall append failed", zap.Error(err))
			}
			toStall = append(toStall, rec)
		}
	}
	l.mu.Unlock()
	for _, rec := range toStall {
		if rec.wakeFired {
			continue
		}
		rec.wakeFired = true
		stalled++
		if err := wake(ctx, rec.SessionID); err != nil {
			wakeFailures++
			if logger() != nil {
				logger().Warn("sessionstate ledger: stall wake failed", zap.String("session", rec.SessionID), zap.Error(err))
			}
		}
	}
	return stalled, wakeFailures
}

// depths returns the per-state row counts (the ledger funnel: ledgered →
// admitted → promoted/turn-ended, with stalled and failed visible).
func (l *deliveryLedger) depths() map[string]int64 {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := map[string]int64{}
	for _, rec := range l.rows {
		out[rec.State.String()]++
	}
	return out
}

// oldestAdmittedAge is how long the oldest admitted-unpromoted row has
// waited (seconds; 0 when none) — the promotion-stall signal (#1119
// class, made visible before it crosses the stall deadline).
func (l *deliveryLedger) oldestAdmittedAge(now time.Time) float64 {
	l.mu.Lock()
	defer l.mu.Unlock()
	oldest := time.Duration(0)
	for _, rec := range l.rows {
		if rec.State != LedgerStateAdmitted {
			continue
		}
		if age := now.Sub(rec.UpdatedAt); age > oldest {
			oldest = age
		}
	}
	return oldest.Seconds()
}

// stalledCount returns the current stalled-row count.
func (l *deliveryLedger) stalledCount() int64 {
	l.mu.Lock()
	defer l.mu.Unlock()
	var n int64
	for _, rec := range l.rows {
		if rec.State == LedgerStateStalled {
			n++
		}
	}
	return n
}

func (l *deliveryLedger) status(entryID string, attempt uint32) (*ledgerRecord, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	rec, ok := l.rows[ledgerKey{entryID, attempt}]
	if !ok {
		return nil, false
	}
	return snapshotRecord(rec), true
}

// admittedAnywhere reports the best live outcome across ALL attempts of
// an entry. The #1288 incident: the API-side outbox retries an entry on
// a doubling ladder (10s/20s/40s/80s) and each re-POST carried
// attempt+1; attempt-scoped status lookups treated every new attempt as
// fresh, so an entry whose attempt-1 admission HAD reached opencode
// (message persisted, turn completed) was re-POSTed as a new message —
// five identical turns from one user send. Admission dedup is keyed by
// the OUTBOX ENTRY ID (stable across the retry ladder); any prior
// attempt whose message REACHED OPENCODE — ADMITTED, PROMOTED,
// TURN_ENDED, or STALLED (under steer admission a stalled row is a
// posted-but-never-completed message — the restart-destroyed window;
// re-POSTing it is exactly the duplication this function exists to
// prevent) — makes a new attempt return that outcome instead of
// re-POSTing. LEDGERED never reached opencode and falls through to the
// evidence check. FAILED means the ladder exhausted without a returning
// admission — but the #1315 incident proved a POST can land in the
// transcript while the synchronous turn hangs past the client ctx
// (FAILED-compatible-with-write), so FAILED too falls through to the
// evidence check, which resolves ADMITTED-by-evidence when the store
// holds the entry's keyed message and only otherwise proceeds to a
// fresh keyed admission.
func (l *deliveryLedger) admittedAnywhere(entryID string) (*ledgerRecord, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	var best *ledgerRecord
	for key, rec := range l.rows {
		if key.EntryID != entryID {
			continue
		}
		switch rec.State {
		case LedgerStateAdmitted, LedgerStatePromoted, LedgerStateTurnEnded, LedgerStateStalled:
			if best == nil || rec.Attempt > best.Attempt {
				best = rec
			}
		}
	}
	if best == nil {
		return nil, false
	}
	return snapshotRecord(best), true
}

// dismissedAttempt is the attempt number of an entry's dismissal
// sentinel row: the outbox numbers real attempts from 1, so attempt 0
// never collides with a delivery row (tsk-windy-spectacle-speeds).
const dismissedAttempt = 0

// dismissedFailure is the failure reason a dismissal stamps.
const dismissedFailure = "dismissed by the user"

// isDismissedLocked reports whether the entry carries a dismissal
// sentinel. l.mu held.
func (l *deliveryLedger) isDismissedLocked(entryID string) bool {
	rec, ok := l.rows[ledgerKey{EntryID: entryID, Attempt: dismissedAttempt}]
	return ok && rec.State == LedgerStateFailed && rec.Failure == dismissedFailure
}

// isDismissed reports whether the user dismissed the entry.
func (l *deliveryLedger) isDismissed(entryID string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.isDismissedLocked(entryID)
}

// markDismissed writes the entry's dismissal sentinel (idempotent): from
// here on a Deliver of the entry is refused (its row is born failed) and
// no driver admits it. Durable like every other WAL row, so a boot
// replay honors it too.
func (l *deliveryLedger) markDismissed(sessionID, entryID string) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.isDismissedLocked(entryID) {
		return nil
	}
	now := time.Now().UTC()
	return l.writeLocked(&ledgerRecord{
		SessionID: sessionID,
		EntryID:   entryID,
		Attempt:   dismissedAttempt,
		State:     LedgerStateFailed,
		Failure:   dismissedFailure,
		CreatedAt: now,
		UpdatedAt: now,
	})
}

// entryForDismiss summarizes an entry's delivery rows (the sentinel
// excluded): whether any row reached the harness (admitted or later),
// whether any row exists, and the text and first stamp of the entry.
func (l *deliveryLedger) entryForDismiss(entryID string) (delivered, exists bool, text string, since time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for key, rec := range l.rows {
		if key.EntryID != entryID || key.Attempt == dismissedAttempt {
			continue
		}
		exists = true
		if text == "" {
			text = rec.Text
		}
		stamp := rec.CreatedAt
		if stamp.IsZero() {
			stamp = rec.UpdatedAt
		}
		if since.IsZero() || stamp.Before(since) {
			since = stamp
		}
		switch rec.State {
		case LedgerStateAdmitted, LedgerStatePromoted, LedgerStateTurnEnded, LedgerStateStalled:
			delivered = true
		}
	}
	return delivered, exists, text, since
}

// failDismissedRows fails every still-ledgered row of the entry as
// dismissed and reports whether some row had already been admitted.
func (l *deliveryLedger) failDismissedRows(entryID string) (delivered bool, err error) {
	l.mu.Lock()
	var keys []ledgerKey
	for key, rec := range l.rows {
		if key.EntryID != entryID || key.Attempt == dismissedAttempt {
			continue
		}
		switch rec.State {
		case LedgerStateLedgered:
			keys = append(keys, key)
		case LedgerStateAdmitted, LedgerStatePromoted, LedgerStateTurnEnded, LedgerStateStalled:
			delivered = true
		}
	}
	l.mu.Unlock()
	for _, key := range keys {
		if terr := l.transition(key, LedgerStateFailed, fromLedgered, "", dismissedFailure); terr != nil {
			err = terr
		}
	}
	return delivered, err
}

// admitDismissedRows resolves the entry's ledgered rows admitted: the
// dismissal found the harness had already taken the message into a turn.
func (l *deliveryLedger) admitDismissedRows(entryID, messageID string) {
	l.mu.Lock()
	var keys []ledgerKey
	for key, rec := range l.rows {
		if key.EntryID == entryID && key.Attempt != dismissedAttempt && rec.State == LedgerStateLedgered {
			keys = append(keys, key)
		}
	}
	l.mu.Unlock()
	for _, key := range keys {
		_ = l.transition(key, LedgerStateAdmitted, fromLedgered, messageID, "")
	}
}

// setHeld marks or clears one row's held re-drive (see held).
func (l *deliveryLedger) setHeld(entryID string, attempt uint32, held bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	key := ledgerKey{EntryID: entryID, Attempt: attempt}
	if !held {
		delete(l.held, key)
		return
	}
	if l.held == nil {
		l.held = map[ledgerKey]bool{}
	}
	l.held[key] = true
}

// queueDepth is ledger-derived (M2): ledgered ∪ admitted-unpromoted.
func (l *deliveryLedger) queueDepth(sessionID string) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	n := 0
	for _, rec := range l.rows {
		if rec.SessionID != sessionID {
			continue
		}
		if rec.State == LedgerStateLedgered || rec.State == LedgerStateAdmitted || rec.State == LedgerStateStalled {
			n++
		}
	}
	return n
}

// unresolvedSessions snapshots the session IDs holding non-terminal rows
// (#1311: the sweep's work list — the rows themselves are re-read per
// session under the session lock). PROMOTED/TURN_ENDED/FAILED are resolved.
func (l *deliveryLedger) unresolvedSessions() map[string]struct{} {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := map[string]struct{}{}
	for _, rec := range l.rows {
		switch rec.State {
		case LedgerStateLedgered, LedgerStateAdmitted, LedgerStateStalled:
			out[rec.SessionID] = struct{}{}
		}
	}
	return out
}

// rowsForSweep copies one session's unresolved rows for evidence matching
// (the sweep re-reads state under the session lock before advancing).
func (l *deliveryLedger) rowsForSweep(sessionID string) []ledgerRecord {
	l.mu.Lock()
	defer l.mu.Unlock()
	var out []ledgerRecord
	for _, rec := range l.rows {
		if rec.SessionID != sessionID {
			continue
		}
		switch rec.State {
		case LedgerStateLedgered, LedgerStateAdmitted, LedgerStateStalled:
			out = append(out, *rec)
		}
	}
	return out
}

// sweepSession applies the #1311 reconciliation matrix to one session's
// rows in a single ledger critical section (caller holds the session's
// single-flight lock, so no admission can interleave):
//
//	LEDGERED past admissionDeadline + no evidence → FAILED (re-armable)
//	ADMITTED/STALLED + message present            → PROMOTED
//	ADMITTED/STALLED + turnEnded                  → TURN_ENDED
//
// Evidence discipline (review r1): "no evidence" for a LEDGERED row is the
// session status — a BUSY store session may be running this row's
// admission/turn, so the sweep holds; the FAILED transition fires only on
// the no-evidence arms (idle/ERROR/absent). An ADMITTED/STALLED row whose
// messageID was NOT queried for this pass's evidence (it appeared after
// the evidence gather — a live turn landing mid-pass) is never resolved on
// that evidence; present == nil means "no usable message evidence" and the
// turn-ended arm still applies. Returns per-outcome advance counts.
func (l *deliveryLedger) sweepSession(sessionID string, present map[string]bool, queried map[string]bool, turnEnded bool, now time.Time) (promoted, turnEndedN, failed int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, rec := range l.rows {
		if rec.SessionID != sessionID {
			continue
		}
		switch rec.State {
		case LedgerStateLedgered:
			if l.held[ledgerKey{EntryID: rec.EntryID, Attempt: rec.Attempt}] {
				continue // held by the harness; its driver is re-driving it
			}
			if turnEnded && now.Sub(rec.UpdatedAt) > l.admissionDeadline {
				rec.State = LedgerStateFailed
				rec.Failure = "admission deadline exceeded with no admission evidence (store-evidence sweep)"
				if err := l.advanceSweepLocked(rec); err != nil {
					l.warnSweepAppend("FAILED", err)
				} else {
					failed++
				}
			}
		case LedgerStateAdmitted, LedgerStateStalled:
			if rec.MessageID != "" && !queried[rec.MessageID] {
				continue // landed after this pass's evidence gather
			}
			if present[rec.MessageID] {
				rec.State = LedgerStatePromoted
				if err := l.advanceSweepLocked(rec); err != nil {
					l.warnSweepAppend("PROMOTED", err)
				} else {
					promoted++
				}
			} else if turnEnded {
				rec.State = LedgerStateTurnEnded
				if err := l.advanceSweepLocked(rec); err != nil {
					l.warnSweepAppend("TURN_ENDED", err)
				} else {
					turnEndedN++
				}
			}
		}
	}
	return promoted, turnEndedN, failed
}

// advanceSweepLocked stamps + persists one sweep transition (mu held).
func (l *deliveryLedger) advanceSweepLocked(rec *ledgerRecord) error {
	rec.Seq = l.nextSeq
	l.nextSeq++
	rec.UpdatedAt = time.Now().UTC()
	return l.appendSyncLocked(rec)
}

func (l *deliveryLedger) warnSweepAppend(outcome string, err error) {
	if lg := logger(); lg != nil {
		lg.Warn("sessionstate ledger: sweep "+outcome+" append failed", zap.Error(err))
	}
}

// compact rewrites the WAL dropping terminal rows (turn-ended/failed)
// older than retention. The format header is preserved (uncompactable);
// in-retention terminal outcomes survive. Outcomes' retention is
// independent of any consumer cursor by construction (the ledger has no
// consumer cursors).
func (l *deliveryLedger) compact(retentionCutoff, now time.Time) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	tmp := l.path + ".compact"
	// O_APPEND: the handle outlives the swap — after the rename it
	// becomes l.file (see below), and every later mutation must append.
	f, err := sharedmode.OpenFresh(tmp, os.O_WRONLY|os.O_APPEND)
	if err != nil {
		return err
	}
	if _, err := fmt.Fprintf(f, "{\"format\":%d}\n", ledgerFormatVersion); err != nil {
		_ = f.Close()
		return err
	}
	// Deterministic order: WAL sequence. The doomed (droppable) rows are
	// collected, NOT deleted yet — the memory set shrinks only after the
	// swap is durable (#2194 review: a mid-rewrite failure — ENOSPC/EIO,
	// the near-full-PVC shape — must leave memory and the WAL in
	// agreement, or the next sweep's probe finds nothing droppable,
	// stamps the daily clock, and the rows linger while in-memory dedupe
	// misses let redeliveries re-admit terminal entries).
	type kv struct {
		key ledgerKey
		rec *ledgerRecord
	}
	var kept, doomed []kv
	for key, rec := range l.rows {
		if (rec.State == LedgerStateTurnEnded || rec.State == LedgerStateFailed) && rec.UpdatedAt.Before(retentionCutoff) {
			doomed = append(doomed, kv{key, rec})
			continue
		}
		kept = append(kept, kv{key, rec})
	}
	sort.Slice(kept, func(i, j int) bool { return kept[i].rec.Seq < kept[j].rec.Seq })
	for _, e := range kept {
		b, err := json.Marshal(e.rec)
		if err != nil {
			_ = f.Close()
			return err
		}
		if _, err := f.Write(append(b, '\n')); err != nil {
			_ = f.Close()
			return err
		}
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return err
	}
	if err := l.renameFn(tmp, l.path); err != nil {
		_ = f.Close()
		return err
	}
	// Durable swap done: NOW the memory set may shrink.
	for _, e := range doomed {
		delete(l.rows, e.key)
	}
	// The tmp handle IS the new WAL (#2194 review r1: a post-swap
	// reopen could fail — EMFILE/EROFS — AFTER the swap already
	// happened; returning an error there would count a "failed rewrite
	// (WAL untouched)" that was nothing of the sort, and l.file would
	// keep pointing at the unlinked old inode, silently detaching every
	// later acked append from the durable WAL (I9). The handle's offset
	// sits at end-of-data and l.mu serializes every write — swap it in
	// directly, no reopen).
	_ = l.file.Close()
	l.file = f
	return nil
}

// rowCount is the WAL's current row count — the compaction row-floor's
// denominator (O(1): the in-memory map is the replayed truth).
func (l *deliveryLedger) rowCount() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.rows)
}

// compactable reports how many terminal rows a compact(retentionCutoff)
// called NOW would drop — the sweep's due probe, so the rewrite (and its
// I/O) only runs when there is work. Same predicate as compact()'s drop
// arm; states never move backwards out of terminal, so the count cannot
// overstate what the immediately-following compact() drops.
func (l *deliveryLedger) compactable(retentionCutoff time.Time) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	var n int
	for _, rec := range l.rows {
		if (rec.State == LedgerStateTurnEnded || rec.State == LedgerStateFailed) && rec.UpdatedAt.Before(retentionCutoff) {
			n++
		}
	}
	return n
}

func (l *deliveryLedger) close() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.file == nil {
		return nil
	}
	err := l.file.Close()
	l.file = nil
	return err
}

func snapshotRecord(r *ledgerRecord) *ledgerRecord {
	cp := *r
	return &cp
}

var ledgerLogger *zap.Logger

func logger() *zap.Logger { return ledgerLogger }

// --- the delivery driver ----------------------------------------------------

// Admitter is the dialect seam for admission: POST the harness's prompt
// endpoint. The wiring layer injects the opencode implementation
// (localhost :4096, Basic §D1 credential — same seam class as
// EventParser/StoreReader). messageID is the entry-derived dedupe key
// ("msg_" + entryID, S2/#1315): the pinned harness validates it
// (msg-prefix), uses it verbatim as the user message's store ID, and
// UPSERTS on collision — the same-ID re-POST returns the existing
// exchange instead of appending (G1-verified on opencode 1.18.15).
// Returns the harness's response message ID for promotion correlation.
//
// since is the ENTRY's first ledger stamp — the moment THIS entry's
// (attempt 1) row entered the WAL (the driver passes it; the current
// attempt row's stamp when the first is unavailable): dialects whose
// harness carries no client-keyed upsert (pi) use it to window their
// text-scan idempotence oracle (the VerifyDelivery discipline). The
// entry-scoped floor separates the two write classes exactly: this
// entry's OWN writes land after its first Deliver (a crash-window
// re-drive finds them — idempotent), while an OLDER delivery's
// same-text writes land before it (a legitimately repeated message —
// its own turn). Keyed dialects (opencode) may ignore it.
type Admitter interface {
	Admit(ctx context.Context, sessionID, messageID, text, model string, since time.Time) (string, error)
}

// ErrAdmissionHeld is the Admitter's verdict for a message the harness
// took but has not made durable: pi accepts a prompt sent during a
// turn into its in-memory queue and writes the user entry only when it
// delivers it. Such a row must stay LEDGERED (the outbox keeps its
// entry: a ledgered row is "agentd owns admission") until store
// evidence shows the entry, because an abort's drain, a child exit or
// an idle reap can empty pi's queue first (tsk-level-seasoning-seizes).
// A held attempt is not a failed attempt: the driver re-drives it
// without spending the ladder, and the re-drive's idempotence oracle
// admits it once the entry lands (or re-prompts a new child that never
// had it).
var ErrAdmissionHeld = errors.New("admission held: the harness accepted the message but has not persisted it")

// Held-admission re-drive tunables (vars for tests).
var (
	// HeldRetryBackoff is the first wait before a held row is
	// re-driven; it doubles per held pass up to HeldRetryMaxBackoff.
	HeldRetryBackoff = 2 * time.Second
	// HeldRetryMaxBackoff caps the held re-drive interval.
	HeldRetryMaxBackoff = time.Minute
	// HeldMaxAge bounds how long one driver keeps re-driving a held
	// row (the outbox dedupe horizon). Past it the row fails and the
	// outbox re-arms it.
	HeldMaxAge = 24 * time.Hour
)

// Admission429Budgeter is the OPTIONAL seam an Admitter implements when
// its admission runs the provider-429 retry loop (2026-12-13 incident,
// tsk-regal-rodeo-pricks): the worst-case wall clock the loop's WAITS
// can add to ONE admission (agent.Provider429Policy.WorstCaseWaitBudget).
//
// The delivery driver absorbs it into the DEFAULT admission budget: the
// #1313 3-minute default bounds one LLM turn, but the 429 retry's
// instructed wait ("Try again in 300 seconds") is part of the SAME
// admission's contract — a wait longer than the remaining budget died
// mid-wait ("admit: retry wait aborted: context deadline exceeded",
// the admitter-retry-wait-3min-truncation finding, PR #2314 review r3)
// and the ladder re-drove into the same truncation: the retry never
// landed. An EXPLICITLY set AdmitterTimeout stays verbatim — the
// operator owns the whole window (the injectability discipline: the
// hung-turn repros drive exact windows).
type Admission429Budgeter interface {
	Admission429Budget() time.Duration
}

// harnessMessageID derives the entry-level dedupe key: attempt-independent
// by design, so every write path — the driver ladder, the outbox's
// attempt+1 re-arm, replayUnresolved after wake — converges on ONE
// harness message identity per outbox entry (S2: at most one transcript
// user message per entry for the entry's lifetime).
func harnessMessageID(entryID string) string {
	return "msg_" + entryID
}

// entrySince returns the entry's FIRST ledger stamp — the earliest
// row's IMMUTABLE CreatedAt across attempts (set once at ledger(),
// never bumped by transitions: a FAILED re-arm's floor must stay at
// the entry's first Deliver, not slide to the fail stamp). Pre-#2165
// WAL rows carry no CreatedAt (zero) — UpdatedAt is the fallback. Zero
// when no row exists (the caller falls back to the attempt row's
// stamp). l.mu-guarded.
func (l *deliveryLedger) entrySince(entryID string) time.Time {
	l.mu.Lock()
	defer l.mu.Unlock()
	var first time.Time
	for _, rec := range l.rows {
		if rec.EntryID != entryID {
			continue
		}
		stamp := rec.CreatedAt
		if stamp.IsZero() {
			stamp = rec.UpdatedAt
		}
		if first.IsZero() || stamp.Before(first) {
			first = stamp
		}
	}
	return first
}

// storeEvidenceTimeout bounds the pre-POST evidence check: a hung store
// must surface as a failed check (fail-open to the keyed POST), never
// block admission.
const storeEvidenceTimeout = 10 * time.Second

// deliveryDriver owns Deliver + admission + promotion correlation.
// Per-session single-flight: at most one admission in flight per session
// (I5 — bounds every ambiguity window to exactly one entry). The lock map
// is INJECTED (the authority's) so actions (US-69.9) join the same
// sole-writer domain; a nil injection owns a private map (tests).
type deliveryDriver struct {
	ledger *deliveryLedger
	admit  Admitter
	cfg    Config

	sessionLock func(string) *sync.Mutex

	ownMu       sync.Mutex
	ownLocks    map[string]*sync.Mutex
	promotionMu sync.Mutex

	// The held re-drive tunables, snapshotted at construction (a held
	// driver can outlive whatever set the package vars).
	heldMin, heldMax, heldMaxAge time.Duration
	// stop ends every held re-drive (close): the row stays LEDGERED in
	// the WAL and the next boot's replay picks it up.
	stop     chan struct{}
	stopOnce sync.Once

	// inflight tracks the admission running for an entry, so a
	// dismissal can cancel it and wait for it to return
	// (tsk-windy-spectacle-speeds).
	inflightMu sync.Mutex
	inflight   map[string]*inflightAdmission
}

// inflightAdmission is one running Admit call.
type inflightAdmission struct {
	cancel context.CancelFunc
	done   chan struct{}
}

func newDeliveryDriver(l *deliveryLedger, admit Admitter, cfg Config, lock func(string) *sync.Mutex) *deliveryDriver {
	d := &deliveryDriver{
		ledger: l, admit: admit, cfg: cfg, sessionLock: lock, ownLocks: map[string]*sync.Mutex{},
		inflight: map[string]*inflightAdmission{},
		heldMin:  HeldRetryBackoff, heldMax: HeldRetryMaxBackoff, heldMaxAge: HeldMaxAge,
		stop: make(chan struct{}),
	}
	if lock == nil {
		d.sessionLock = d.privateSessionLock
	}
	return d
}

// close stops the held re-drives (idempotent).
func (d *deliveryDriver) close() {
	d.stopOnce.Do(func() { close(d.stop) })
}

// privateSessionLock is the fallback single-flight domain (no injection).
func (d *deliveryDriver) privateSessionLock(sessionID string) *sync.Mutex {
	d.ownMu.Lock()
	defer d.ownMu.Unlock()
	m, ok := d.ownLocks[sessionID]
	if !ok {
		m = &sync.Mutex{}
		d.ownLocks[sessionID] = m
	}
	return m
}

// deliver is the Deliver op core: idempotent ledger ack (the 202
// equivalent; I9 fsync inside), then asynchronous admission with retry.
// Admission failure returns the row to ledgered (retryable) or failed
// (terminal per attempt) — never an error to the caller: the accept seam
// accepts.
func (d *deliveryDriver) deliver(ctx context.Context, sessionID, entryID string, attempt uint32, parts []string, model string) (*ledgerRecord, bool, error) {
	// F3 (the 2026-12-19 rev-2 real-LLM verification): the Deliver op
	// registers the delivery-addressed session in the projection's set
	// at ack time — created or duplicate. A bridge-minted session (the
	// harness-internal id the admission addresses) has no transcript
	// file until its first prompt, so neither the store reseed (the
	// file scan) nor the event fold (file-scan-discovered
	// subscriptions) ever admitted it: GetSnapshot answered not_found
	// for the session's whole life and the fold carried no row for the
	// turn's busy deltas to land on. Registration is silent + idempotent
	// (the ruling rides Config.RegisterDeliverySession).
	if d.cfg.RegisterDeliverySession != nil {
		d.cfg.RegisterDeliverySession(sessionID)
	}
	rec, created, err := d.ledger.ledger(sessionID, entryID, attempt, parts, model)
	if err != nil {
		return nil, false, err
	}
	if !created {
		return rec, false, nil // duplicate (entryID, attempt): deduped (I5)
	}
	// Admission is asynchronous against agentd's own queue (M3.1): the
	// ack returns immediately; the driver admits under single-flight.
	//nolint:gosec // G118: admission is queue-scoped by design (M2 async
	// against agentd's own queue), not request-scoped — the 202 must not
	// couple admission lifetime to the request.
	go d.driveAdmission(sessionID, entryID, attempt, strings.Join(parts, "\n"), model)
	return rec, true, nil
}

const admissionAttempts = 5

// couple admission lifetime to the accepting request's context.
//
//nolint:contextcheck // admission is queue-scoped (M2): the 202 must not
func (d *deliveryDriver) driveAdmission(sessionID, entryID string, attempt uint32, text, model string) {
	backoff := 200 * time.Millisecond
	heldBackoff := d.heldMin
	var heldSince time.Time
	reason := "admission exhausted retries"
	for i := 0; i < admissionAttempts; {
		done, held := d.attemptAdmission(sessionID, entryID, attempt, text, model)
		if done {
			return
		}
		if held {
			// ErrAdmissionHeld: the harness holds the message in memory.
			// Not an attempt; keep the row ledgered and look again.
			if heldSince.IsZero() {
				heldSince = time.Now()
				d.ledger.setHeld(entryID, attempt, true)
				defer d.ledger.setHeld(entryID, attempt, false)
				if logger() != nil {
					logger().Info("sessionstate: admission held by the harness — the row stays ledgered until the message is persisted",
						zap.String("session", sessionID), zap.String("entry", entryID), zap.Uint32("attempt", attempt))
				}
			}
			if time.Since(heldSince) > d.heldMaxAge {
				reason = "admission held past the held-row horizon"
				break
			}
			select {
			case <-d.stop:
				return // shutdown: the row stays LEDGERED for the next boot's replay
			case <-time.After(heldBackoff):
			}
			heldBackoff *= 2
			if heldBackoff > d.heldMax {
				heldBackoff = d.heldMax
			}
			continue
		}
		i++
		// The backoff sleeps OUTSIDE the session lock: an action (US-69.9)
		// queuing behind a failing admission waits at most ONE attempt
		// (~10s), not the whole retry chain — the sole-writer invariant
		// holds per attempt (nothing is in flight while unlocked).
		time.Sleep(backoff)
		backoff *= 2
	}
	if err := d.ledger.markFailed(entryID, attempt, reason); err != nil && logger() != nil {
		logger().Warn("sessionstate: failed append failed", zap.Error(err))
	}
}

// attemptAdmission runs ONE admission attempt under the session's
// single-flight lock. done is true when the row reached a terminal state
// (admitted by this attempt — or already terminal via a replay); held
// is true when the Admitter answered ErrAdmissionHeld.
func (d *deliveryDriver) attemptAdmission(sessionID, entryID string, attempt uint32, text, model string) (done, held bool) {
	// F3: the boot-replay path re-drives admissions for rows the
	// restart left LEDGERED — their sessions may be absent from a fresh
	// store reseed (never prompted → no transcript file → the file scan
	// never seeded them). Register before the evidence checks so the
	// replayed row's session surface answers too (idempotent).
	if d.cfg.RegisterDeliverySession != nil {
		d.cfg.RegisterDeliverySession(sessionID)
	}
	m := d.sessionLock(sessionID)
	m.Lock()
	defer m.Unlock()
	// Re-read state under the session lock: a replay may have already
	// admitted this row (crash-window resolution), and a prior attempt's
	// failure may have re-armed at attempt+1.
	if rec, ok := d.ledger.status(entryID, attempt); ok && rec.State != LedgerStateLedgered {
		return true, false
	}
	// tsk-windy-spectacle-speeds: the user dismissed the entry — it is
	// never admitted, and the row fails as dismissed.
	if d.ledger.isDismissed(entryID) {
		_ = d.ledger.transition(ledgerKey{entryID, attempt}, LedgerStateFailed, fromLedgered, "", dismissedFailure)
		return true, false
	}
	// #1288 cross-attempt dedup: the retry ladder re-POSTs with attempt+1
	// under the SAME entry ID — if ANY prior attempt of this entry already
	// reached opencode (admitted or later), admit idempotently with that
	// outcome instead of manufacturing a second message.
	if rec, ok := d.ledger.admittedAnywhere(entryID); ok {
		if err := d.ledger.markAdmitted(entryID, attempt, rec.MessageID); err != nil && logger() != nil {
			logger().Warn("sessionstate: cross-attempt dedup append failed", zap.Error(err))
		}
		return true, false
	}
	// S2 (#1315, the 16-copy incident): the ledger only knows a write
	// happened when Admit RETURNS — a synchronous turn that hangs past the
	// client ctx aborts leaves the row LEDGERED while the message is
	// already in the transcript, and every re-drive re-POSTed another
	// copy. Store evidence (the entry's harness message present) resolves
	// the row admitted-by-evidence with NO harness write. Errors are NOT
	// absence (the StoreReader contract: error ⇒ unverifiable) — an
	// unverifiable check fails open to the keyed POST, whose upsert-by-ID
	// is the duplicate guard in that window.
	if d.cfg.Store != nil {
		key := harnessMessageID(entryID)
		ectx, ecancel := context.WithTimeout(context.Background(), storeEvidenceTimeout)
		presence, perr := d.cfg.Store.MessagePresence(ectx, sessionID, []string{key})
		ecancel()
		if perr == nil && presence[key] {
			if err := d.ledger.markAdmitted(entryID, attempt, key); err != nil && logger() != nil {
				logger().Warn("sessionstate: evidence admission append failed", zap.Error(err))
			}
			return true, false
		}
	}
	// The idempotence window's anchor: the ENTRY's first ledger stamp
	// (review r2: the attempt row's own stamp widens backward with
	// every re-arm — a fast same-text repeat absorbed onto the prior
	// entry and was silently dropped). The entry-scoped floor puts
	// this entry's own writes inside the window and every older
	// delivery's writes outside it.
	since := d.ledger.entrySince(entryID)
	if since.IsZero() {
		if rec, ok := d.ledger.status(entryID, attempt); ok {
			since = rec.UpdatedAt
		}
	}
	// #1313 follow-up: V1 is SYNCHRONOUS — the response IS the assistant
	// message, which takes 30-120s for an LLM turn. The 10s timeout was
	// designed for V2 steer's fast admission (admit-and-return). With V1,
	// a 10s window causes timeout → markFailed → retry ladder → duplicate
	// messages (the #1296 triplication class reborn through a different
	// mechanism). The admitter runs in a goroutine (driveAdmission), so
	// this timeout doesn't block anything else — it just needs to be
	// long enough for the model to finish. AdmitterTimeout (0 ⇒ default)
	// lets the #1315 incident repro drive the hung-turn window fast.
	timeout := d.cfg.AdmitterTimeout
	if timeout <= 0 {
		// The 3-minute #1313 default, widened by the admitter's
		// provider-429 wait reserve (Admission429Budgeter): the retry's
		// instructed wait is part of THIS admission's contract — an
		// instructed 300s must land INSIDE the deadline, not die mid-wait
		// and hand the truncation back to the ladder.
		timeout = 3*time.Minute + d.admission429Budget()
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout) //nolint:contextcheck // queue-scoped by design
	release := d.trackInflight(entryID, cancel)
	msgID, err := d.admit.Admit(ctx, sessionID, harnessMessageID(entryID), text, model, since)
	cancel()
	release()
	if err == nil {
		if err := d.ledger.markAdmitted(entryID, attempt, msgID); err != nil && logger() != nil {
			logger().Warn("sessionstate: admitted append failed", zap.Error(err))
		}
		return true, false
	}
	return false, errors.Is(err, ErrAdmissionHeld)
}

// trackInflight registers the entry's running admission; the returned
// func unregisters it and signals its return.
func (d *deliveryDriver) trackInflight(entryID string, cancel context.CancelFunc) func() {
	ia := &inflightAdmission{cancel: cancel, done: make(chan struct{})}
	d.inflightMu.Lock()
	d.inflight[entryID] = ia
	d.inflightMu.Unlock()
	return func() {
		d.inflightMu.Lock()
		if d.inflight[entryID] == ia {
			delete(d.inflight, entryID)
		}
		d.inflightMu.Unlock()
		close(ia.done)
	}
}

// cancelInflight cancels the entry's running admission, if any, and
// waits at most wait for it to return. It reports false when an
// admission was still running at the bound.
func (d *deliveryDriver) cancelInflight(entryID string, wait time.Duration) bool {
	d.inflightMu.Lock()
	ia := d.inflight[entryID]
	d.inflightMu.Unlock()
	if ia == nil {
		return true
	}
	ia.cancel()
	select {
	case <-ia.done:
		return true
	case <-time.After(wait):
		return false
	}
}

// admission429Budget resolves the admitter's provider-429 wait reserve
// (zero for admitters that do not run the retry loop — the
// Admission429Budgeter contract is optional).
func (d *deliveryDriver) admission429Budget() time.Duration {
	if b, ok := d.admit.(Admission429Budgeter); ok {
		return b.Admission429Budget()
	}
	return 0
}

// replayUnresolved resumes after agentd death/suspend: every ledgered row
// (the ack-survived, un-admitted window) drives admission again —
// exactly-once per attempt holds because the WAL's admitted rows are
// skipped (I6: admitted is never re-admitted).
func (d *deliveryDriver) replayUnresolved(ctx context.Context) {
	d.ledger.mu.Lock()
	var pending []ledgerKey
	for key, rec := range d.ledger.rows {
		if rec.State == LedgerStateLedgered {
			pending = append(pending, key)
		}
	}
	d.ledger.mu.Unlock()
	for _, key := range pending {
		rec, ok := d.ledger.status(key.EntryID, key.Attempt)
		if !ok || rec.State != LedgerStateLedgered {
			continue
		}
		//nolint:gosec // G118: replay path — no request scope exists.
		go d.driveAdmission(rec.SessionID, rec.EntryID, rec.Attempt, rec.Text, rec.Model)
	}
}

// observeEvent consumes the authority's own contract events for
// promotion correlation: a message event carrying an admitted row's
// messageID promotes it (I12 stitch by ID), and a session-idle event
// turn-ends the session's live rows (#1311: the event path for
// PROMOTED→TURN_ENDED — previously observeTurnEnded had no production
// caller, so promoted rows never terminated on the turn boundary).
func (d *deliveryDriver) observeEvent(evt *abiv1.Event) {
	if evt == nil {
		return
	}
	switch evt.GetType() {
	case abiv1.EventType_EVENT_TYPE_MESSAGE_START, abiv1.EventType_EVENT_TYPE_MESSAGE_END:
		mid := evt.GetMessageId()
		if mid == "" {
			return
		}
		d.promotionMu.Lock()
		defer d.promotionMu.Unlock()
		d.ledger.mu.Lock()
		keys := make([]ledgerKey, 0, 1)
		for key, rec := range d.ledger.rows {
			if rec.State == LedgerStateAdmitted && rec.MessageID == mid {
				keys = append(keys, key)
			}
		}
		d.ledger.mu.Unlock()
		for _, key := range keys {
			_ = d.ledger.markPromoted(key.EntryID, key.Attempt, mid)
		}
	case abiv1.EventType_EVENT_TYPE_SESSION_STATUS:
		if evt.GetStatus() == abiv1.SessionStatus_SESSION_STATUS_IDLE && evt.GetSessionId() != "" {
			d.observeTurnEnded(evt.GetSessionId())
		}
	}
}

// observeTurnEnded terminates the session's promoted rows at turn end.
func (d *deliveryDriver) observeTurnEnded(sessionID string) {
	_ = d.ledger.markTurnEnded(sessionID)
}
