// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

// pi_bridge_dedupe.go — #2257's boundary dedup key at the pi bridge's
// session-message admission (design 0076 §7.1): one bounded
// per-session recent-key ledger (LRU, 256 keys, TTL'd). A prompt/
// steer/follow_up command carrying a dedupeKey the session has
// ALREADY admitted no-ops: the bridge answers 200 with a synthetic
// "handled" disposition envelope and never reaches the child — "a
// retry that lands after a successful turn must no-op, not create a
// sibling."
//
// Scope discipline (the bridge's dumb-pipe contract): the admission
// consults ONLY the optional top-level "dedupeKey" string field. Every
// command without it takes the byte-verbatim pass-through path
// unchanged — the 2026-12-05 incident's "the bridge never inspects the
// body" posture holds for everything except this one declared field,
// and the response the dedupe arm writes is a COMPLETE response
// envelope (the incident's other half).

import (
	"container/list"
	"encoding/json"
	"sync"
	"time"
)

// bridgeDedupe tunables.
const (
	// bridgeDedupeMax is the per-session recent-key bound (~256 — the
	// design's number: one wake pipeline's in-flight window, not a
	// transcript).
	bridgeDedupeMax = 256
	// bridgeDedupeTTL bounds how long a key is remembered (24h — the
	// wake outbox's own record TTL; a retry older than the record it
	// belongs to is no longer a retry).
	bridgeDedupeTTL = 24 * time.Hour
)

// bridgeDedupeState is one session's ledger plus the child
// GENERATION it is scoped to (the 2026-12-13 fix): a queued prompt
// can only land while the generation that received it lives, so a
// retained key is valid exactly that long — a crash/respawn, an
// idle-child release, or any other generation bump RESETS the
// session's ledger and a re-drive re-prompts (at-least-once: a
// prompt that died queued with its child is never silently
// swallowed by a stale key, the LOST-message anti-pattern).
type bridgeDedupeState struct {
	ledger     *bridgeDedupeLedger
	generation uint64
}

// bridgeDedupeLedger is the per-session recent-key LRU.
type bridgeDedupeLedger struct {
	mu   sync.Mutex
	keys map[string]*list.Element
	lru  *list.List // front = most recently admitted
	now  func() time.Time
}

type bridgeDedupeEntry struct {
	key string
	at  time.Time
}

func newBridgeDedupeLedger() *bridgeDedupeLedger {
	return &bridgeDedupeLedger{
		keys: map[string]*list.Element{},
		lru:  list.New(),
		now:  time.Now,
	}
}

// admit records the key and reports whether it was NEW. A seen key
// refreshes its recency (an LRU touch) but never re-arms — the verdict
// is permanent within the TTL. The ledger is PER SESSION by
// construction (the bridge's dedupeLedgerFor), so the key alone
// identifies an entry here.
func (l *bridgeDedupeLedger) admit(key string) bool {
	if key == "" {
		return true
	}
	now := l.now()
	l.mu.Lock()
	defer l.mu.Unlock()
	if el, ok := l.keys[key]; ok {
		entry := el.Value.(*bridgeDedupeEntry)
		if now.Sub(entry.at) < bridgeDedupeTTL {
			l.lru.MoveToFront(el)
			return false // seen: the no-op verdict
		}
		// Expired: fall through to re-admission under a fresh stamp.
		l.lru.Remove(el)
		delete(l.keys, key)
	}
	l.keys[key] = l.lru.PushFront(&bridgeDedupeEntry{key: key, at: now})
	for l.lru.Len() > bridgeDedupeMax {
		el := l.lru.Back()
		if el == nil {
			break
		}
		l.lru.Remove(el)
		delete(l.keys, el.Value.(*bridgeDedupeEntry).key)
	}
	return true
}

// unadmit removes a key whose command never reached the child
// (attach/forward failure): a FAILED first delivery must not poison
// the key for the ledger's TTL — the worker's legitimate retry
// (at-least-once, the retryable 502 class it books) re-admits and
// re-forwards instead of being swallowed by the synthetic handled
// envelope while the record acks delivered with zero wakes landed
// (the exact LOST-wake anti-pattern #2257's architecture exists to
// prevent — a lost wake is never the cost of at-most-once-per-key).
// The re-admission refreshes recency under a fresh TTL stamp.
func (l *bridgeDedupeLedger) unadmit(key string) {
	if key == "" {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if el, ok := l.keys[key]; ok {
		l.lru.Remove(el)
		delete(l.keys, key)
	}
}

// bridgeDedupeKeyOf extracts the command's optional client dedup key
// ("" when absent — the pass-through shape). The ONLY field the
// admission inspects.
func bridgeDedupeKeyOf(cmd map[string]any) string {
	v, ok := cmd["dedupeKey"].(string)
	if !ok {
		return ""
	}
	return v
}

// dedupeNoopResponse renders the synthetic response envelope for a
// re-admitted key: success with the "handled" disposition (pi's
// acceptance verdict for "an extension consumed this; no run
// started" — the same shape a prompt-level extension answers), plus
// the deduped marker for honest client-side attribution. The API-side
// transport (pkg/agent/pi transport.go piCallResult) decodes it as a
// clean success with no settle wait.
func dedupeNoopResponse(commandType string) []byte {
	payload := map[string]any{
		"type":    "response",
		"command": commandType,
		"success": true,
		"data": map[string]any{
			"disposition": "handled",
			"deduped":     true,
		},
	}
	b, err := json.Marshal(payload)
	if err != nil {
		return []byte(`{"type":"response","success":true,"data":{"disposition":"handled","deduped":true}}`)
	}
	return b
}

// commandTypeOf renders the command's type for the synthetic envelope
// ("?" when absent — the transport's commandName discipline).
func commandTypeOf(cmd map[string]any) string {
	if v, ok := cmd["type"].(string); ok {
		return v
	}
	return "?"
}

// dedupeLedgerFor returns (initializing on first use, RESETTING on a
// generation change) one session's ledger. The map is unbounded in
// KEYS only by session count — the per-session LRU is the bound that
// matters, and the session set is the pod's own. The generation
// scope is the 2026-12-13 fix's loss guard: the ledger's retained
// keys are evidence the CURRENT generation's child holds the queued
// prompts they key; a new generation never inherited them, so its
// first request starts a fresh ledger and a re-drive re-prompts.
func (b *piBridge) dedupeLedgerFor(sessionID string, generation uint64) *bridgeDedupeLedger {
	b.mu.Lock()
	defer b.mu.Unlock()
	st, ok := b.dedupe[sessionID]
	if !ok || st.generation != generation {
		st = &bridgeDedupeState{ledger: newBridgeDedupeLedger(), generation: generation}
		b.dedupe[sessionID] = st
	}
	return st.ledger
}
