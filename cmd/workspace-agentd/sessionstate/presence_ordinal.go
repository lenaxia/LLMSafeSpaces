// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package sessionstate

// presence_ordinal.go — the presence ordinals' timestamp rule and the
// boot re-derivation's one-page tail read (tsk-windy-magnet-pearls).
//
// THE DEFECT THIS REPLACES: the boot re-derivation recounted a session's
// WHOLE message history (every tool part, every assistant message) to
// anchor reaction_seq/turn_seq on absolute totals. The walk was bounded
// at 50 × 40 = 2000 messages, a page-budget exhaustion was an "unproven
// count", and an unproven count kept the row UNKNOWN forever: every
// session past 2000 messages (the orchestrator's own ~2950-message
// session on 2026-12-29) published unknown until agentd restarted, and
// the API's recovery banner read that one row as a permanent fault.
//
// THE RULE: the consumers never needed totals — only an ordinal that
// INCREASES on new activity and never decreases (the consumer audit
// rides the PR: the ladder's R3 reaction rung compares the live value
// against a stamp-time anchor; the presence watcher carries turn_seq as
// an idempotency key; nothing sums or subtracts them). So the ordinals
// are timestamp-based, Lamport-style:
//
//	new = max(prev + 1, event_ts_ms)
//
// on EVERY update — each live harness event AND the boot derivation.
// Plain max(prev, ts) STALLS once the published value runs ahead of the
// clock (a skewed-ahead timestamp, then later real events with smaller
// timestamps never move it — the consumers would read "no progress");
// the +1 makes every update strictly increase it, and same-millisecond
// events (two tool parts in one ms) still step it.
//
// The boot derivation reads ONLY the newest PresenceTailLimit messages
// (one page, metadata fields only) — never the history — and folds the
// tail's tool parts and turn ends through the same rule from zero (the
// within-page position is the same-ms tie-break), then lifts the
// session's previous high-water mark with it. The previous high-water
// survives an agentd restart in presence-ordinals.json (PlatformDir —
// beside pending-asks.json): a restored store or a node with a clock
// behind can never DECREASE a published ordinal.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/lenaxia/llmsafespaces/pkg/agentd/sharedmode"
	"go.uber.org/zap"
)

// PresenceTailLimit is the boot re-derivation's read size: the newest
// ≤10 messages of the session — one page, whatever the history's
// length (a 10k-message session converges in one read).
const PresenceTailLimit = 10

// Boot re-derivation failure bounds (corner case 15): a failed tail read
// keeps the row UNKNOWN (never idle on a read error) and retries with
// exponential backoff from the publisher tick (capped at
// presenceRederiveBackoffCap); after presenceRederiveMaxFails failed
// reads the row DEGRADES — it publishes the fold's own store-attested
// state (the reseed's clean session-list read: the live registry's busy
// verdict + the pending asks) with a conservative false-high ordinal
// step, counted (Metrics.PresenceRederiveDegraded) and logged once. The
// unknown window is bounded, never permanent. With the 15s tick the
// fifth failure lands ~4 minutes after the reseed.
const (
	presenceRederiveMaxFails   = 5
	presenceRederiveBackoffCap = 2 * time.Minute
)

// lamportOrdinal is the ordinal update rule: new = max(prev+1, ts).
// Strictly increasing on every call, whatever ts is — a timestamp in
// the future lifts it, a timestamp in the past (clock skew, a node
// move, a revert) still steps it, and a zero timestamp (no store clock
// on the event) is a plain step.
func lamportOrdinal(prev, tsMs int64) int64 {
	next := prev + 1
	if tsMs > next {
		return tsMs
	}
	return next
}

// PresenceTailTool is one tool part in the tail: the tool name (the
// child-session class keys on "task"), whether it is still running
// (pending/running — non-terminal), and its newest store timestamp in
// epoch milliseconds (0 when the store carries none).
type PresenceTailTool struct {
	Name    string
	Running bool
	AtMs    int64
}

// PresenceTailMessage is one message's METADATA from the newest page —
// never its content (corner case 14: the readers decode only ids,
// kinds, timestamps, and part types/status).
//
// Kind is the harness's own word, normalized: "user", "assistant",
// "compaction", "idle" (the 2.x turn-end record) or any other record
// word (carried, never interpreted). AtMs is the message's newest store
// timestamp (created/completed) in epoch milliseconds — the readers
// normalize every harness's unit (V1 and 2.x epoch ms, pi's RFC3339 /
// epoch timestamps) through NormalizeStoreTimestamp.
type PresenceTailMessage struct {
	ID    string
	Kind  string
	AtMs  int64
	Tools []PresenceTailTool
}

// PresenceTail is the session's newest ≤PresenceTailLimit messages in
// CHRONOLOGICAL order (oldest of the tail first — each reader states its
// harness's list order and normalizes) plus the harness's own open-turn
// verdict over that tail: Open = the newest records form a turn the
// harness never closed (a user message with no reply, an assistant
// still streaming or holding a running tool part, a 2.x record newer
// than the newest idle record).
type PresenceTail struct {
	Messages []PresenceTailMessage
	Open     bool
}

// ErrPresenceSessionGone is a tail read's DEFINITIVE not-found (the
// harness answered 404 for the session): the session vanished between
// the list and the read (corner case 16). The re-derivation drops it —
// the one-shot dead reap (the identity plane's tombstone path owns the
// index row) — never a crash, never a permanent unknown.
var ErrPresenceSessionGone = errors.New("sessionstate: presence tail: session gone from the harness store")

// PresenceTailReader is the optional StoreReader extension the boot
// re-derivation consults (§3.4): the session's newest ≤limit messages,
// metadata only, one bounded read. A transport failure, a non-2xx
// status (other than a definitive 404 → ErrPresenceSessionGone), or a
// corrupted body is an ERROR — the row stays unknown, never idle.
type PresenceTailReader interface {
	SessionPresenceTail(ctx context.Context, sessionID string, limit int) (PresenceTail, error)
}

// tailOrdinals is the tail's own ordinal evidence: the Lamport fold of
// its tool parts (reaction) and its turn ends (turn) from zero, in
// chronological order — the in-page position is the same-ms tie-break.
// has* is false when the tail carries no such event (the previous
// ordinal stands — an empty session never invents progress).
type tailOrdinals struct {
	reaction, turn       int64
	hasReaction, hasTurn bool
	newestMs             int64
}

// openTurnStart is the store's clock for the tail's OPEN turn: the
// newest user prompt after the last turn-closing record (the turn the
// restart interrupted began there), else the oldest record after that
// boundary. Zero when the tail carries no clock for it.
func (t PresenceTail) openTurnStart() time.Time {
	start := len(t.Messages)
	for i := len(t.Messages) - 1; i >= 0; i-- {
		if t.Messages[i].Kind == "idle" {
			break
		}
		start = i
	}
	var first, prompt int64
	for _, m := range t.Messages[start:] {
		if m.AtMs <= 0 {
			continue
		}
		if first == 0 {
			first = m.AtMs
		}
		if m.Kind == "user" {
			prompt = m.AtMs
		}
	}
	if prompt == 0 {
		prompt = first
	}
	if prompt == 0 {
		return time.Time{}
	}
	return time.UnixMilli(prompt)
}

func (t PresenceTail) ordinals() tailOrdinals {
	var o tailOrdinals
	for _, m := range t.Messages {
		if m.AtMs > o.newestMs {
			o.newestMs = m.AtMs
		}
		for _, tool := range m.Tools {
			ts := tool.AtMs
			if ts == 0 {
				ts = m.AtMs
			}
			if ts > o.newestMs {
				o.newestMs = ts
			}
			o.reaction = lamportOrdinal(o.reaction, ts)
			o.hasReaction = true
		}
		switch m.Kind {
		case "assistant", "compaction", "idle":
			// A turn boundary's evidence: the assistant reply (V1 + pi —
			// one per turn), the 2.x idle record (the turn end), and a
			// compaction (activity — corner case 11; the state comes from
			// what follows it).
			o.turn = lamportOrdinal(o.turn, m.AtMs)
			o.hasTurn = true
		}
	}
	return o
}

// NormalizeStoreTimestamp converts one store timestamp, in whichever
// unit the harness wrote it, to epoch MILLISECONDS (corner case 3):
//
//   - a JSON number or numeric string: seconds (< 1e11 — before the
//     year 5138 in seconds, after 1973 in ms), milliseconds (< 1e14),
//     microseconds (< 1e17), else nanoseconds; fractional seconds keep
//     their millisecond part;
//   - an RFC3339 / RFC3339Nano string (pi's entry timestamps).
//
// ok=false for an absent/null/zero/unparseable value (no clock — the
// ordinal rule's plain step covers it).
func NormalizeStoreTimestamp(raw json.RawMessage) (int64, bool) {
	s := strings.TrimSpace(string(raw))
	if s == "" || s == "null" {
		return 0, false
	}
	if strings.HasPrefix(s, `"`) {
		var str string
		if err := json.Unmarshal(raw, &str); err != nil {
			return 0, false
		}
		str = strings.TrimSpace(str)
		if t, err := time.Parse(time.RFC3339Nano, str); err == nil {
			return TimeToStoreMs(t)
		}
		s = str
	}
	if n, err := strconv.ParseInt(s, 10, 64); err == nil {
		// Integer clocks stay exact (a float64 loses the ms digit of an
		// epoch-ns value).
		switch {
		case n <= 0:
			return 0, false
		case n < 1e11:
			return n * 1000, true
		case n < 1e14:
			return n, true
		case n < 1e17:
			return n / 1e3, true
		default:
			return n / 1e6, true
		}
	}
	f, err := strconv.ParseFloat(s, 64)
	if err != nil || f <= 0 {
		return 0, false
	}
	switch {
	case f < 1e11:
		return int64(f * 1000), true
	case f < 1e14:
		return int64(f), true
	case f < 1e17:
		return int64(f / 1e3), true
	default:
		return int64(f / 1e6), true
	}
}

// TimeToStoreMs is the time.Time arm of the normalization (pi's
// translated messages carry parsed times).
func TimeToStoreMs(t time.Time) (int64, bool) {
	if t.IsZero() || t.UnixMilli() <= 0 {
		return 0, false
	}
	return t.UnixMilli(), true
}

// --- the durable high-water mark -----------------------------------------

const presenceOrdinalsFile = "presence-ordinals.json"

// presenceOrdinals is one session's last PUBLISHED ordinal pair — the
// boot derivation's floor (never go backwards across a restart).
type presenceOrdinals struct {
	Reaction int64 `json:"r"`
	Turn     int64 `json:"t"`
}

// loadPresenceOrdinals reads the high-water file. A missing file is the
// lost-state case (corner case 6: a wiped platform dir / new PVC) — an
// empty map, the derivation starts from the timestamps alone (still
// monotonic in absolute time). A torn or unreadable file degrades the
// same way, loudly (the caller logs the error).
func loadPresenceOrdinals(dir string) (map[string]presenceOrdinals, error) {
	out := map[string]presenceOrdinals{}
	raw, err := os.ReadFile(filepath.Join(dir, presenceOrdinalsFile))
	if os.IsNotExist(err) {
		return out, nil
	}
	if err != nil {
		return out, fmt.Errorf("presence ordinals file unreadable, starting from the store timestamps: %w", err)
	}
	if len(strings.TrimSpace(string(raw))) == 0 {
		return out, nil
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return map[string]presenceOrdinals{}, fmt.Errorf("presence ordinals file unreadable, starting from the store timestamps: %w", err)
	}
	return out, nil
}

// persistPresenceOrdinals writes the high-water map (temp + rename — the
// asks-store discipline in this same directory, without the fsyncs: a
// lost write costs one restart's floor, and the timestamps still carry
// the ordinal forward in absolute time).
func persistPresenceOrdinals(dir string, m map[string]presenceOrdinals) error {
	b, err := json.Marshal(m)
	if err != nil {
		return err
	}
	path := filepath.Join(dir, presenceOrdinalsFile)
	tmp := path + ".tmp"
	f, err := sharedmode.OpenFresh(tmp, os.O_WRONLY)
	if err != nil {
		return err
	}
	if _, err := f.Write(b); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// presenceHighLocked returns the session's previous ordinal floor: the
// durable high-water mark. a.mu must be held.
func (a *Authority) presenceHighLocked(sid string) presenceOrdinals {
	if a.presenceHigh == nil {
		return presenceOrdinals{}
	}
	return a.presenceHigh[sid]
}

// notePresencePublishedLocked lifts the high-water mark to a landed
// row's ordinals (only PUBLISHED values bind the consumers). a.mu must
// be held.
func (a *Authority) notePresencePublishedLocked(r PresenceRow) {
	if a.presenceHigh == nil {
		a.presenceHigh = map[string]presenceOrdinals{}
	}
	cur := a.presenceHigh[r.SessionID]
	next := cur
	if r.ReactionSeq > next.Reaction {
		next.Reaction = r.ReactionSeq
	}
	if r.TurnSeq > next.Turn {
		next.Turn = r.TurnSeq
	}
	if next != cur {
		a.presenceHigh[r.SessionID] = next
		a.presenceHighDirty = true
	}
}

// forgetPresenceHighLocked drops a reaped session's mark. a.mu must be
// held.
func (a *Authority) forgetPresenceHighLocked(sid string) {
	if _, ok := a.presenceHigh[sid]; ok {
		delete(a.presenceHigh, sid)
		a.presenceHighDirty = true
	}
}

// flushPresenceHigh persists the high-water map when it changed. The
// snapshot happens under a.mu; the write outside it. A failed write
// stays dirty (retried after the next publication) and is loud.
func (a *Authority) flushPresenceHigh() {
	a.mu.Lock()
	if !a.presenceHighDirty || a.presenceHighDir == "" {
		a.mu.Unlock()
		return
	}
	snap := make(map[string]presenceOrdinals, len(a.presenceHigh))
	for k, v := range a.presenceHigh {
		snap[k] = v
	}
	a.presenceHighDirty = false
	a.mu.Unlock()
	if err := persistPresenceOrdinals(a.presenceHighDir, snap); err != nil {
		a.mu.Lock()
		a.presenceHighDirty = true
		a.mu.Unlock()
		a.logger.Warn("sessionstate presence: ordinal high-water persist failed — retried next publication", zap.Error(err))
	}
}
