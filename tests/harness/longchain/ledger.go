// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package longchain

// ledger.go — the per-turn LEDGER, B4's completeness witness: every
// turn the drive started is accounted (settled OR failed-typed — never
// silence, contract §2 B1 at chain depth), the indices are contiguous
// 1..N, and the ledger carries partial progress across segments/nights
// (the #2387 reconciliation: SaveCarried/LoadCarriedLedger). A turn that
// starts and never resolves stays in the ledger UNRESOLVED — the halt is
// itself recorded, never swallowed (the IC-0 rule); Complete() names it.

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/lenaxia/llmsafespaces/pkg/session"
)

// TurnOutcome is a turn's terminal ledger outcome. The empty value means
// the turn is IN FLIGHT (started, unresolved) — the halt shape.
type TurnOutcome string

const (
	TurnSettled    TurnOutcome = "settled"      // the assistant's completed response exists and is projectable (B1)
	TurnFailedType TurnOutcome = "failed_typed" // the turn failed TYPED — verbatim/canonical reason on the record (B2)
)

// ToolCall is one tool call the turn carried (a Tool part on the
// assistant message — contract §2 B4's tool-call density witness).
type ToolCall struct {
	CallID string `json:"callId"`
	Name   string `json:"name"`
}

// TurnRecord is one turn's ledger row.
type TurnRecord struct {
	Index     int         `json:"index"`
	StartedAt time.Time   `json:"startedAt"`
	EndedAt   *time.Time  `json:"endedAt,omitempty"`
	Outcome   TurnOutcome `json:"outcome,omitempty"`
	ErrCode   string      `json:"errCode,omitempty"`
	Reason    string      `json:"reason,omitempty"` // the verbatim/canonical failure reason (B2)
	MessageID string      `json:"messageId,omitempty"`
	Tokens    int64       `json:"tokens,omitempty"`
	ToolCalls []ToolCall  `json:"toolCalls,omitempty"`
}

// resolved reports whether the turn reached a terminal outcome. An
// unresolved record is a halt the ledger NAMES, never hides.
func (r *TurnRecord) resolved() bool { return r.Outcome == TurnSettled || r.Outcome == TurnFailedType }

// Describe renders the one-line ledger-tail row the dumps and the loud
// failures carry.
func (r *TurnRecord) Describe() string {
	tools := 0
	for range r.ToolCalls {
		tools++
	}
	switch r.Outcome {
	case TurnSettled:
		return fmt.Sprintf("turn %d: settled (tools=%d tokens=%d msg=%s)", r.Index, tools, r.Tokens, r.MessageID)
	case TurnFailedType:
		return fmt.Sprintf("turn %d: failed_typed code=%s reason=%q tools=%d", r.Index, r.ErrCode, r.Reason, tools)
	default:
		return fmt.Sprintf("turn %d: IN FLIGHT — started %s, never resolved (the halt shape, IC-0)",
			r.Index, r.StartedAt.Format(time.RFC3339Nano))
	}
}

// LedgerEvent is one entry in the ledger's bounded event ring — the
// "last events" the diagnostic dumps carry (contract §2 B4, §5 rule 4).
type LedgerEvent struct {
	At     time.Time `json:"at"`
	Kind   string    `json:"kind"`
	Detail string    `json:"detail,omitempty"`
}

func (e LedgerEvent) Describe() string {
	if e.Detail == "" {
		return fmt.Sprintf("%s %s", e.At.Format(time.RFC3339Nano), e.Kind)
	}
	return fmt.Sprintf("%s %s: %s", e.At.Format(time.RFC3339Nano), e.Kind, e.Detail)
}

// eventRingCap bounds the event ring (memory bounded — the dumps carry
// the TAIL, not the whole chain).
const eventRingCap = 512

// Ledger is the chain's per-turn ledger: harness-blind, one instance
// per chain (the chain id scopes the carried file), safe for the
// driver's single-writer loop.
type Ledger struct {
	mu         sync.Mutex
	chainID    string
	harness    string
	chainTurns int    // the chain's declared N
	sessionID  string // the chain's single attach point (carried across segments)
	records    []*TurnRecord
	events     []LedgerEvent
}

// NewLedger constructs the chain-scoped ledger.
func NewLedger(chainID, harness string, chainTurns int) *Ledger {
	return &Ledger{chainID: chainID, harness: harness, chainTurns: chainTurns}
}

// StartTurn opens the next turn's record (index = the contiguous next
// turn). The record stays unresolved until Resolve.
func (l *Ledger) StartTurn() *TurnRecord {
	l.mu.Lock()
	defer l.mu.Unlock()
	rec := &TurnRecord{Index: len(l.records) + 1, StartedAt: time.Now()}
	l.records = append(l.records, rec)
	l.noteLocked("turn_start", rec.Describe())
	return rec
}

// ResolveSettled closes a settled turn: the assistant message's Tool
// parts become the record's tool calls, the message's Cost becomes the
// token charge (combined input+output, the #2387 posted cap's basis).
func (l *Ledger) ResolveSettled(rec *TurnRecord, msg *session.Message) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := time.Now()
	rec.EndedAt = &now
	rec.Outcome = TurnSettled
	if msg != nil {
		rec.MessageID = msg.ID
		if msg.Cost != nil {
			rec.Tokens = msg.Cost.InputTokens + msg.Cost.OutputTokens + msg.Cost.ReasoningTokens
		}
		for _, p := range msg.Parts {
			if p.Type == session.PartTool && p.Tool != nil {
				rec.ToolCalls = append(rec.ToolCalls, ToolCall{CallID: p.Tool.CallID, Name: p.Tool.Name})
			}
		}
	}
	l.noteLocked("turn_settled", rec.Describe())
}

// ResolveFailed closes a failed-typed turn (B2 at chain depth: the
// verbatim/canonical reason rides the record).
func (l *Ledger) ResolveFailed(rec *TurnRecord, code, reason string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := time.Now()
	rec.EndedAt = &now
	rec.Outcome = TurnFailedType
	rec.ErrCode = code
	rec.Reason = reason
	l.noteLocked("turn_failed_typed", rec.Describe())
}

// Note appends a ledger event (status samples, budget charges, release
// edges, segment boundaries).
func (l *Ledger) Note(kind, detail string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.noteLocked(kind, detail)
}

// SetSessionID pins the chain's session id (the drive's attach point;
// carried so a resumed segment-run re-attaches to the SAME session).
func (l *Ledger) SetSessionID(id string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.sessionID = id
}

// SessionID returns the pinned session id ("" before the first spawn).
func (l *Ledger) SessionID() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.sessionID
}

func (l *Ledger) noteLocked(kind, detail string) {
	l.events = append(l.events, LedgerEvent{At: time.Now(), Kind: kind, Detail: detail})
	if len(l.events) > eventRingCap {
		l.events = l.events[len(l.events)-eventRingCap:]
	}
}

// Count is the number of turns STARTED (resolved or not).
func (l *Ledger) Count() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.records)
}

// SettledCount is the number of turns settled.
func (l *Ledger) SettledCount() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	n := 0
	for _, r := range l.records {
		if r.Outcome == TurnSettled {
			n++
		}
	}
	return n
}

// ResolvedCount is settled + failed-typed (every accounted turn).
func (l *Ledger) ResolvedCount() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	n := 0
	for _, r := range l.records {
		if r.resolved() {
			n++
		}
	}
	return n
}

// ToolCallTotal is the chain's tool-call density witness.
func (l *Ledger) ToolCallTotal() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	n := 0
	for _, r := range l.records {
		n += len(r.ToolCalls)
	}
	return n
}

// TokenTotal is the combined input+output token charge so far.
func (l *Ledger) TokenTotal() int64 {
	l.mu.Lock()
	defer l.mu.Unlock()
	var n int64
	for _, r := range l.records {
		n += r.Tokens
	}
	return n
}

// Records returns a copy of the records (safe against the writer).
func (l *Ledger) Records() []TurnRecord {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := make([]TurnRecord, 0, len(l.records))
	for _, r := range l.records {
		out = append(out, *r)
	}
	return out
}

// Tail renders the last n records' one-line rows (the dumps' and the
// loud failures' partial-ledger witness).
func (l *Ledger) Tail(n int) []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.tailLocked(n)
}

func (l *Ledger) tailLocked(n int) []string {
	if n <= 0 || len(l.records) == 0 {
		return nil
	}
	start := len(l.records) - n
	if start < 0 {
		start = 0
	}
	out := make([]string, 0, len(l.records)-start)
	for _, r := range l.records[start:] {
		out = append(out, r.Describe())
	}
	return out
}

// EventTail renders the last n events.
func (l *Ledger) EventTail(n int) []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	if n <= 0 || len(l.events) == 0 {
		return nil
	}
	start := len(l.events) - n
	if start < 0 {
		start = 0
	}
	out := make([]string, 0, len(l.events)-start)
	for _, e := range l.events[start:] {
		out = append(out, e.Describe())
	}
	return out
}

// Complete asserts the ledger's completeness invariants (contract §2 B4:
// "the turn ledger is COMPLETE — no lost/unaccounted turns"). Indices
// must be contiguous 1..N and every record resolved; any shortfall is a
// typed LedgerLossError naming the offending turns — a halt can never
// pass silently.
func (l *Ledger) Complete(runID string) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	var unresolved []string
	for i, r := range l.records {
		if r.Index != i+1 {
			return &LedgerLossError{Kind: LossIndexGap, RunID: runID,
				Detail: fmt.Sprintf("ledger index gap: position %d holds turn %d — the 1..%d contiguity broke", i+1, r.Index, len(l.records))}
		}
		if !r.resolved() {
			unresolved = append(unresolved, r.Describe())
		}
	}
	if len(unresolved) > 0 {
		return &LedgerLossError{Kind: LossUnresolvedTurn, RunID: runID,
			Detail: fmt.Sprintf("%d turn(s) started but never resolved: %s", len(unresolved), strings.Join(unresolved, " | "))}
	}
	return nil
}

// ---- the carried-ledger persistence (the #2387 reconciliation) ----

// CarriedFileName is the per-chain carried-ledger file name (the partial
// progress carrier across segments/nights).
func CarriedFileName(chainID string) string {
	return fmt.Sprintf("longchain-carried-%s.json", chainID)
}

// carriedLedger is the on-disk shape. The chain id + declared N ride
// along so a resume cannot silently attach to a DIFFERENT chain.
type carriedLedger struct {
	ChainID    string        `json:"chainId"`
	Harness    string        `json:"harness"`
	ChainTurns int           `json:"chainTurns"`
	SessionID  string        `json:"sessionId,omitempty"`
	UpdatedAt  time.Time     `json:"updatedAt"`
	Records    []TurnRecord  `json:"records"`
	Events     []LedgerEvent `json:"events,omitempty"`
}

// SaveCarried persists the ledger's partial progress (called at every
// segment boundary AND before every loud failure returns — a cap breach
// truncates nothing silently; the next run resumes from here).
func (l *Ledger) SaveCarried(path string) error {
	l.mu.Lock()
	records := make([]TurnRecord, 0, len(l.records))
	for _, r := range l.records {
		records = append(records, *r)
	}
	events := append([]LedgerEvent(nil), l.events...)
	chainID, harness, chainTurns, sessionID := l.chainID, l.harness, l.chainTurns, l.sessionID
	l.mu.Unlock()
	carried := carriedLedger{
		ChainID:    chainID,
		Harness:    harness,
		ChainTurns: chainTurns,
		SessionID:  sessionID,
		UpdatedAt:  time.Now(),
		Records:    records,
		Events:     events,
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		return fmt.Errorf("%w: mkdir %s: %v", ErrCarriedLedger, filepath.Dir(path), err)
	}
	blob, err := json.MarshalIndent(carried, "", "  ")
	if err != nil {
		return fmt.Errorf("%w: marshal: %v", ErrCarriedLedger, err)
	}
	if err := os.WriteFile(path, blob, 0o644); err != nil {
		return fmt.Errorf("%w: write %s: %v", ErrCarriedLedger, path, err)
	}
	return nil
}

// LoadCarriedLedger restores a carried ledger for resumption. A corrupt
// file, a mismatched chain identity, a shortfall against the declared
// count, or ANY unresolved record is a typed loud failure — a resume
// into a half-ledger silently is the IC-0 loss shape.
func LoadCarriedLedger(path, chainID, harness string, chainTurns int) (*Ledger, error) {
	blob, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("%w: read %s: %v", ErrCarriedLedger, path, err)
	}
	var carried carriedLedger
	if err := json.Unmarshal(blob, &carried); err != nil {
		return nil, fmt.Errorf("%w: %s does not decode: %v", ErrCarriedLedger, path, err)
	}
	if carried.ChainID != chainID || carried.ChainTurns != chainTurns {
		return nil, fmt.Errorf("%w: %v", ErrCarriedLedger, &LedgerLossError{Kind: LossIndexGap, RunID: chainID,
			Detail: fmt.Sprintf("carried ledger %s belongs to chain %q (N=%d), not %q (N=%d) — refusing to attach to a foreign chain",
				path, carried.ChainID, carried.ChainTurns, chainID, chainTurns)})
	}
	if len(carried.Records) > chainTurns {
		return nil, fmt.Errorf("%w: %v", ErrCarriedLedger, &LedgerLossError{Kind: LossIndexGap, RunID: chainID,
			Detail: fmt.Sprintf("carried ledger %s holds %d records against a declared N=%d — shortfall against its own count", path, len(carried.Records), chainTurns)})
	}
	restored := NewLedger(chainID, harness, chainTurns)
	for i := range carried.Records {
		r := carried.Records[i]
		if r.Index != i+1 {
			return nil, fmt.Errorf("%w: %v", ErrCarriedLedger, &LedgerLossError{Kind: LossIndexGap, RunID: chainID,
				Detail: fmt.Sprintf("carried ledger %s: position %d holds turn %d — contiguity broke", path, i+1, r.Index)})
		}
		if !r.resolved() {
			return nil, fmt.Errorf("%w: %v", ErrCarriedLedger, &LedgerLossError{Kind: LossUnresolvedTurn, RunID: chainID,
				Detail: fmt.Sprintf("carried ledger %s: %s", path, r.Describe())})
		}
		restored.records = append(restored.records, &carried.Records[i])
	}
	restored.events = carried.Events
	restored.sessionID = carried.SessionID
	restored.Note("carried_resume", fmt.Sprintf("resumed %d carried turn(s) from %s (updated %s)", len(carried.Records), path, carried.UpdatedAt.Format(time.RFC3339)))
	return restored, nil
}
