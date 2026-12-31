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
	key  string
	at   time.Time
	text string // the forwarded message text (matches clear_queue's drained texts)
	// disposition is pi's answer to the forward ("started", "queued",
	// "handled"; "" while unknown, e.g. a response lost). A repeat's
	// no-op reports it, so the admitter can tell a key whose message
	// started a run (persisted at the run start) from one pi only
	// queued (tsk-level-seasoning-seizes).
	disposition string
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
	return l.admitText(key, "")
}

// admitText is admit that also remembers the forwarded message text,
// so a later clear_queue drain can name the keys it took out of the
// child.
func (l *bridgeDedupeLedger) admitText(key, text string) bool {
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
	l.keys[key] = l.lru.PushFront(&bridgeDedupeEntry{key: key, at: now, text: text})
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

// setDisposition records pi's disposition for an admitted key.
func (l *bridgeDedupeLedger) setDisposition(key, disposition string) {
	if key == "" {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if el, ok := l.keys[key]; ok {
		el.Value.(*bridgeDedupeEntry).disposition = disposition
	}
}

// dispositionOf is the recorded disposition for an admitted key.
func (l *bridgeDedupeLedger) dispositionOf(key string) string {
	l.mu.Lock()
	defer l.mu.Unlock()
	if el, ok := l.keys[key]; ok {
		return el.Value.(*bridgeDedupeEntry).disposition
	}
	return ""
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
func dedupeNoopResponse(commandType string, forwarded ...string) []byte {
	data := map[string]any{
		"disposition": "handled",
		"deduped":     true,
	}
	if len(forwarded) > 0 && forwarded[0] != "" {
		// pi's disposition for the forward this repeat dedupes against.
		data["forwarded"] = forwarded[0]
	}
	payload := map[string]any{
		"type":    "response",
		"command": commandType,
		"success": true,
		"data":    data,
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

// piResponseRefused reports a response envelope pi answered with
// success:false (a refusal: the child did not take the command). An
// envelope that does not decode is not a refusal.
func piResponseRefused(resp []byte) bool {
	var env struct {
		Success *bool `json:"success"`
	}
	if json.Unmarshal(resp, &env) != nil || env.Success == nil {
		return false
	}
	return !*env.Success
}

// bridgeMessageOf is the command's message text ("" when absent).
func bridgeMessageOf(cmd map[string]any) string {
	v, _ := cmd["message"].(string)
	return v
}

// keysForTexts maps drained texts back to the keys that forwarded
// them: for each text, the oldest admitted key carrying it that no
// earlier text already claimed. Texts no key forwarded (keyless
// sends) map to nothing.
func (l *bridgeDedupeLedger) keysForTexts(texts []string) []bridgeDrainedKey {
	l.mu.Lock()
	defer l.mu.Unlock()
	claimed := map[string]bool{}
	var out []bridgeDrainedKey
	for _, t := range texts {
		var best *bridgeDedupeEntry
		for el := l.lru.Front(); el != nil; el = el.Next() {
			e := el.Value.(*bridgeDedupeEntry)
			if e.text != t || claimed[e.key] {
				continue
			}
			if best == nil || e.at.Before(best.at) {
				best = e
			}
		}
		if best != nil {
			claimed[best.key] = true
			out = append(out, bridgeDrainedKey{key: best.key, text: t})
		}
	}
	return out
}

// bridgeDrainedKey is one keyed message an abort drained out of the
// child, waiting for its re-queue.
type bridgeDrainedKey struct {
	key  string
	text string
	at   time.Time // when the drain took it out of the child
	// reprompted: the restore grace passed with no re-queue, and the
	// delivery ledger's re-drive re-prompted the key. A late keyless
	// re-queue of the same text is then swallowed (exactly once).
	reprompted bool
}

// bridgeDrainedMax bounds one session's drained-key memory.
const bridgeDrainedMax = 256

// bridgeDrainedRestoreGrace is how long a drained key waits for the
// abort's re-queue before a re-drive may re-prompt it. An ordinary
// Abort re-queues within its own budget (pkg/agent/pi requeueBudget);
// a pause-mode abort never re-queues, and a failed restore leaves the
// message nowhere: past the grace the re-drive delivers it. Var for
// tests.
var bridgeDrainedRestoreGrace = 30 * time.Second

// bridgeRestoreUnlockedHook, when set, runs right after a keyless
// re-queue restored a drained key and released b.mu: the point where a
// restore split into two lock sections would leave the key in neither
// the drained set nor the ledger. Test-only (nil in production).
var bridgeRestoreUnlockedHook func(key string)

// bridgeDrainedRetention bounds how long a reprompted entry is kept to
// swallow a late re-queue.
const bridgeDrainedRetention = 10 * time.Minute

// claimDrainedForReprompt reports whether a keyed re-drive may reach
// the child although its key is still admitted: the key was drained
// out of the child, the restore grace has passed, and nothing put it
// back. The key is released from the ledger and marked reprompted.
func (b *piBridge) claimDrainedForReprompt(sessionID string, generation uint64, key string) bool {
	if key == "" {
		return false
	}
	now := time.Now()
	b.mu.Lock()
	claimed := false
	for i := range b.drained[sessionID] {
		dk := &b.drained[sessionID][i]
		if dk.key == key && !dk.reprompted && now.Sub(dk.at) >= bridgeDrainedRestoreGrace {
			dk.reprompted = true
			dk.at = now
			claimed = true
			break
		}
	}
	b.mu.Unlock()
	if claimed {
		b.dedupeLedgerFor(sessionID, generation).unadmit(key)
	}
	return claimed
}

// drainedAwaitingRequeue reports whether key was drained out of the
// child by an abort and is still waiting for its re-queue (inside the
// restore grace: claimDrainedForReprompt releases it past the grace).
func (b *piBridge) drainedAwaitingRequeue(sessionID, key string) bool {
	if key == "" {
		return false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, dk := range b.drained[sessionID] {
		if dk.key == key && !dk.reprompted {
			return true
		}
	}
	return false
}

// swallowRepromptedRequeue reports (and consumes) a keyless re-queue
// whose drained key a re-drive already re-prompted: forwarding it would
// queue the message twice.
func (b *piBridge) swallowRepromptedRequeue(sessionID, text string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	d := b.drained[sessionID]
	for i, dk := range d {
		if dk.reprompted && dk.text == text {
			b.drained[sessionID] = append(d[:i:i], d[i+1:]...)
			if len(b.drained[sessionID]) == 0 {
				delete(b.drained, sessionID)
			}
			return true
		}
	}
	return false
}

// trackDrainAndRestore keeps the dedupe ledger true across an abort's
// drain and re-queue (tsk-level-seasoning-seizes). The adapter's
// Abort drains pi's queue (clear_queue) and re-queues the texts as
// KEYLESS follow_ups; when the child restarts in between, the new
// generation's ledger starts empty, and the delivery ledger's held
// re-drive would then re-prompt a message the re-queue already put
// back: a duplicate. So:
//   - a clear_queue response records which admitted keys it drained
//     (matched by text, oldest first);
//   - a keyless follow_up carrying a drained text re-admits that key
//     in the generation that took the follow_up, so the re-drive
//     dedupes against the re-queued copy;
//   - until then, a keyed re-drive of a drained key no-ops in ANY
//     generation (drainedAwaitingRequeue): the drained copy lives in
//     the caller, so a restart between the drain and the re-queue
//     must not let the re-drive queue a second copy;
//   - a keyed forward clears its key's drained mark (the message was
//     re-prompted directly).
//
// A drained key that is NOT re-queued within bridgeDrainedRestoreGrace
// (a pause-mode abort, which never re-queues, or a restore that failed)
// is released to the delivery ledger's held re-drive, which re-prompts
// it: the message is never lost. A keyless re-queue that arrives after
// that re-prompt is swallowed, so it is not delivered twice.
func (b *piBridge) trackDrainAndRestore(sessionID string, generation uint64, key string, cmd map[string]any, resp []byte) {
	switch commandTypeOf(cmd) {
	case "clear_queue":
		var env struct {
			Data struct {
				Steering []string `json:"steering"`
				FollowUp []string `json:"followUp"`
			} `json:"data"`
		}
		if json.Unmarshal(resp, &env) != nil {
			return
		}
		texts := append(append([]string(nil), env.Data.Steering...), env.Data.FollowUp...)
		if len(texts) == 0 {
			return
		}
		keys := b.dedupeLedgerFor(sessionID, generation).keysForTexts(texts)
		if len(keys) == 0 {
			return
		}
		now := time.Now()
		for i := range keys {
			keys[i].at = now
		}
		b.mu.Lock()
		if b.drained == nil {
			b.drained = map[string][]bridgeDrainedKey{}
		}
		kept := b.drained[sessionID][:0:0]
		for _, dk := range b.drained[sessionID] {
			if !dk.reprompted || now.Sub(dk.at) < bridgeDrainedRetention {
				kept = append(kept, dk)
			}
		}
		d := append(kept, keys...)
		if len(d) > bridgeDrainedMax {
			d = d[len(d)-bridgeDrainedMax:]
		}
		b.drained[sessionID] = d
		b.mu.Unlock()
	case "follow_up", "steer", "prompt":
		// The key is re-admitted under b.mu, before its drained entry is
		// removed: a concurrent re-drive always sees one of the two
		// (drainedAwaitingRequeue or the ledger) and dedupes.
		var l *bridgeDedupeLedger
		if key == "" {
			l = b.dedupeLedgerFor(sessionID, generation)
		}
		b.mu.Lock()
		d := b.drained[sessionID]
		restored := ""
		for i, dk := range d {
			if dk.reprompted {
				continue // kept only to swallow a late re-queue
			}
			if (key != "" && dk.key == key) || (key == "" && dk.text == bridgeMessageOf(cmd)) {
				if key == "" {
					restored = dk.key
					l.admitText(dk.key, bridgeMessageOf(cmd))
					l.setDisposition(dk.key, "queued") // re-queued: in pi's memory again, not persisted
				}
				b.drained[sessionID] = append(d[:i:i], d[i+1:]...)
				break
			}
		}
		if len(b.drained[sessionID]) == 0 {
			delete(b.drained, sessionID)
		}
		b.mu.Unlock()
		if restored != "" && bridgeRestoreUnlockedHook != nil {
			bridgeRestoreUnlockedHook(restored)
		}
	}
}

// piResponseDisposition is the disposition a success envelope carries
// ("" when absent).
func piResponseDisposition(resp []byte) string {
	var env struct {
		Data struct {
			Disposition string `json:"disposition"`
		} `json:"data"`
	}
	if json.Unmarshal(resp, &env) != nil {
		return ""
	}
	return env.Data.Disposition
}
