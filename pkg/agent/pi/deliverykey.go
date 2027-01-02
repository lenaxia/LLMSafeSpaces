// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package pi

// deliverykey.go — the #2273 keyed-dedupe channel, delivered as
// message METADATA. pi has no keyed upsert: every prompt mints a
// fresh entry id and the pinned wire carries no client-chosen id or
// metadata field on the prompt command (prompt = {type, message} +
// optional streamingBehavior/images — the drift-gate manifest,
// testdata/rpc_surface.json). The #2257 fix therefore threaded the
// ledger's stable per-entry key (harnessMessageID, "msg_" + entryID —
// attempt-independent by design, stable across the admission ladder,
// the terminus re-arm, and the boot replay) through the ONE keyed
// channel pi persists: the prompt TEXT, as a trailing
// [lls-delivery-id: msg_…] marker line.
//
// That channel was wrong three ways (issue #2273): the line rides
// every replay into model context (~30 tokens of internal plumbing
// per message, forever), it IS the persisted body the chat renders
// (the user sees the marker in their own bubble), and the mutated
// body never matched the frontend's optimistic render (the bubble
// and the annotated persisted message rendered side by side — the
// duplicate-message regression the operator's triage named).
//
// #2273 closes the channel: the prompt pi receives — and persists
// verbatim as the user entry, replays into model context, and serves
// back in history — is the delivery's BARE text, byte-exact, and the
// key rides a metadata record this package owns instead:
//
//   - the admitter's messageID PARAMETER (the key as a separate
//     field ALONGSIDE the text — exactly where the opencode leg
//     carries it: a wire-level id, invisible to the model and the
//     chat body);
//   - the DeliveryLedger below: one durable JSONL per session, ONE
//     APPEND PER ADMISSION, no read on the admission path (the
//     record is written after the admission's Send returned — either
//     way, including pre-issue failures (dial/auth/model-resolution
//     errors) where no prompt ever existed — with the delivery's bare
//     text and the admission's start. A record alone NEVER proves a
//     landing (or even that a prompt was issued); only the oracle's
//     transcript resolution does. —
//     entry's fields on the JSONL record, never parts[].text).
//
// The oracle (sessionstate_pi_wiring.go piResolveAdmittedEntry)
// scans these records keyed, unwindowed: a re-drive of entry K finds
// K's record, then resolves K's own prior landing in the transcript
// it already read — the FIRST user entry carrying the record's text
// at/after the record's stamp (the per-session single-flight
// serializes admissions, so a later same-text landing is another
// entry's, never mistaken for K's). The write is best-effort (a
// record that cannot be persisted degrades to the windowed text
// scan, pass 2) and the read is defensive (undecodable lines are
// skipped, the ledger never errors an admission).
//
// The #2257 cross-layer rule inverts: the persisted user entry keeps
// the user's text byte-intact (nothing to strip — and nothing may be
// invented: a user who types a marker-lookalike line keeps it, pinned
// by delivery_metadata_2273_test.go), and agentd's admitted-entry text
// scan (piResolveAdmittedEntry) compares bare-to-bare directly.

import (
	"bufio"
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/lenaxia/llmsafespaces/pkg/agentd/sharedmode"
)

// DeliveryRecord is one admission's durable metadata: the ledger's
// stable per-entry key, the bare text that admission prompted, and
// the moment that admission started. The entry id is NOT recorded —
// pi mints it at the run start and the admission learns it only
// through a transcript read the admission path does not spend: the
// oracle resolves the landing (the first user entry carrying
// rec.Text at/after rec.At) against the transcript it already holds.
type DeliveryRecord struct {
	DeliveryKey string    `json:"deliveryKey"`
	Text        string    `json:"text"`
	At          time.Time `json:"at"`
}

// DeliveryLedger is the durable delivery-metadata store: one JSONL
// file per session (pi-delivery/<session>.jsonl under the base dir —
// the same platform/ PVC plane the WAL ledger and the seq cursor
// live on, so the records survive the agentd restarts the delivery
// ladder exists for). Appends only; the newest record per key wins
// the scan (a re-drive that legitimately re-prompted — the record's
// own admission never landed — re-binds the key to the later
// attempt).
//
// All operations are nil-safe no-ops (a degraded construction — no
// platform dir — leaves the metadata arm inert; the windowed text
// scan carries idempotence alone, never worse than the pre-#2257
// floor) and serialized under one mutex: admissions run under the
// authority's per-session single-flight, but the store is shared
// across sessions and the dir scan must never observe a torn append.
type DeliveryLedger struct {
	mu  sync.Mutex
	dir string
}

// NewDeliveryLedger constructs the ledger over one base dir ("" or a
// nil ledger: the degraded no-op shape).
func NewDeliveryLedger(dir string) *DeliveryLedger {
	if dir == "" {
		return nil
	}
	return &DeliveryLedger{dir: dir}
}

// path resolves one session's metadata file. The session id becomes
// a file name, so the same charset guard every Transport id passes
// applies (validateSessionID — path-safety for the store).
func (l *DeliveryLedger) path(sessionID string) (string, error) {
	if err := validateSessionID(sessionID); err != nil {
		return "", err
	}
	return filepath.Join(l.dir, "pi-delivery", sessionID+".jsonl"), nil
}

// Record appends one admission's metadata: deliveryKey (the ledger's
// stable per-entry key), text (the BARE text the admission carries),
// at (that admission's start). Written after Send returned — either
// way: the record never asserts a landing (or even a successful
// prompt); the oracle's transcript read is the only proof of either.
// One append + fsync per admission — the WAL discipline (I9: the
// write is durable before the caller proceeds) — on a file that did
// not exist before (the session's first admission).
func (l *DeliveryLedger) Record(sessionID, deliveryKey, text string, at time.Time) error {
	if l == nil || l.dir == "" || deliveryKey == "" {
		return nil // the degraded shape: inert, never an admission error
	}
	rec := DeliveryRecord{DeliveryKey: deliveryKey, Text: text, At: at.UTC()}
	line, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	p, err := l.path(sessionID)
	if err != nil {
		return err
	}
	if err := sharedmode.MkdirAll(filepath.Dir(p)); err != nil {
		return err
	}
	f, err := sharedmode.OpenFile(p, os.O_CREATE|os.O_WRONLY|os.O_APPEND) // the platform dir is the ledger's own; the session id is charset-validated
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	if _, err := f.Write(append(line, '\n')); err != nil {
		return err
	}
	return f.Sync()
}

// Lookup scans one session's metadata for the newest record keyed
// by deliveryKey (newest-wins: file order, appends only). A missing
// file, a missing dir, an undecodable line, or an unknown key is a
// miss — never an error (the metadata arm is evidence, and stale
// evidence must fail to absence, not to a blocked admission).
func (l *DeliveryLedger) Lookup(sessionID, deliveryKey string) (DeliveryRecord, bool) {
	if l == nil || l.dir == "" || deliveryKey == "" {
		return DeliveryRecord{}, false
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	p, err := l.path(sessionID)
	if err != nil {
		return DeliveryRecord{}, false
	}
	f, err := os.Open(p)
	if err != nil {
		return DeliveryRecord{}, false
	}
	defer func() { _ = f.Close() }()
	var found DeliveryRecord
	hit := false
	br := bufio.NewReaderSize(f, 64*1024)
	for {
		line, rerr := br.ReadString('\n')
		if len(line) > 0 {
			var rec DeliveryRecord
			if jerr := json.Unmarshal([]byte(trimJSONLLine(line)), &rec); jerr == nil && rec.DeliveryKey == deliveryKey {
				found, hit = rec, true
			}
			// Undecodable lines and other keys' records: skipped
			// (defensive — the scan never fails the read).
		}
		if rerr != nil {
			return found, hit // io.EOF or a mid-file read stop: what scanned, scanned
		}
	}
}

// Forget removes one session's metadata file (the DeleteSession arm:
// pi unlinks the session's .jsonl, and the keyed records of that
// session's landings are dead weight otherwise — session ids are
// never reused, so a leftover record is inert, never a wrong hit).
// Best-effort: an error is swallowed (a forgotten forget costs
// bytes, never correctness).
func (l *DeliveryLedger) Forget(sessionID string) {
	if l == nil || l.dir == "" {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	p, err := l.path(sessionID)
	if err != nil {
		return
	}
	_ = os.Remove(p)
}

// trimJSONLLine strips one record's LF/CR framing (the same
// LF-terminated JSONL convention pi's own session files use).
func trimJSONLLine(s string) string {
	for len(s) > 0 && (s[len(s)-1] == '\n' || s[len(s)-1] == '\r') {
		s = s[:len(s)-1]
	}
	return s
}
