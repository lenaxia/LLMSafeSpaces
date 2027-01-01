// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

// session_ref.go — design 0066 §4.4 acceptance + §4.6 did-you-mean on
// the agentd MCP tools. The precedence, exactly as the design states
// it:
//
//  1. exact short id, case-insensitive — the replica (with an on-miss
//     pull from the platform's registry);
//  2. exact legacy harness id — byte-equal passthrough, NEVER rewritten
//     and never probed first (an unindexed-but-live session must stay
//     addressable — the #1663 lesson; the seam's own 404 remains the
//     verdict and carries the suggestion clause);
//  3. alias — the session's current title OR the harness slug
//     ('sunny-wolf'), workspace-scoped, UNAMBIGUOUS ONLY: a name two
//     sessions share is a did-you-mean, never a guess.
//
// Id-shaped refs that match nothing pass through untouched (the seam
// arbitrates downstream — byte-identical to today). Alias-shaped refs
// that match nothing cannot be ids at all: they fail HERE with the
// did-you-mean clause instead of a bare seam 404.

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/lenaxia/llmsafespaces/pkg/agent/opencode"
	"github.com/lenaxia/llmsafespaces/pkg/sessionref"
	"github.com/lenaxia/llmsafespaces/pkg/shortid"
	"github.com/lenaxia/llmsafespaces/pkg/types"
	"go.uber.org/zap"
)

// shortIDPullTTL bounds how often an unresolved short id may trigger a
// registry pull (the on-miss path must not hammer the platform when a
// caller loops on a typo).
const shortIDPullTTL = 30 * time.Second

var (
	shortIDPullMu   sync.Mutex
	shortIDLastPull time.Time
)

// pullSessionShortIDs fetches the workspace's registry from the
// platform and MERGES it into the replica (upsert — a pull never
// removes entries; #1850: a pull's snapshot can predate a
// create_session's register round-trip, and a replace-style apply
// wiped the fresh mapping). Best-effort: errors return false
// (resolution degrades; nothing fails).
func pullSessionShortIDs(ctx context.Context) bool {
	client, saToken, workspaceID, err := podPlatformClient()
	if err != nil {
		return false
	}
	pullCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	entries, err := client.SessionShortIDRegistry(pullCtx, saToken, workspaceID)
	if err != nil {
		return false
	}
	m := make(map[string]string, len(entries))
	for _, e := range entries {
		m[e.ShortID] = e.SessionID
	}
	currentSessionShortIDs().putAll(m)
	return true
}

// pullSessionShortIDsRateLimited is the on-miss pull behind the TTL (the
// MCP ref-resolution path — the caller loops on a typo, so a fixed window
// bounds platform hammering). The EMISSION warm uses a different gate: the
// queue+worker+backoff in this file — see its doc for why the fixed TTL is
// wrong for the multi-session warm case.
func pullSessionShortIDsRateLimited(ctx context.Context) bool {
	shortIDPullMu.Lock()
	if time.Since(shortIDLastPull) < shortIDPullTTL {
		shortIDPullMu.Unlock()
		return false
	}
	shortIDLastPull = time.Now()
	shortIDPullMu.Unlock()
	return pullSessionShortIDs(ctx)
}

// emissionMissFirstWarn records the session's first unresolved-emission
// miss (#2469) and reports whether THIS caller owns the warn. The warn
// fires once per miss episode (pruned with the warm entries) — never per
// frame: a hot stream must cost one warn, not one per delta.
func emissionMissFirstWarn(harnessID string) bool {
	warmMu.Lock()
	defer warmMu.Unlock()
	if _, warned := warmEmissionWarned[harnessID]; warned {
		return false
	}
	if _, gone := warmTombstoned[harnessID]; gone {
		return false // deleted on the platform — nothing to warn about
	}
	warmEmissionWarned[harnessID] = struct{}{}
	return true
}

// registerSessionShortIDs asks the control plane to register (mint or
// return, idempotent) the platform phrase for ONE harness session id —
// the #2469 register arm of the emission warm. The pull alone cannot
// repair a session the platform index lacks (its registry rows ARE the
// index): #2470's class — sessions that never registered have no phrase
// at all, so every warm pull returns unresolved and the emission frames
// leave harness-keyed FOREVER (the phrase-keyed chat view can never join
// them; the live plane is dead until something else happens to mint the
// row — the usage bridge's accident path, itself dependent on the
// #2367-mortal busy-gated lane). Registering from the EMISSION path
// closes the class at the seam that owns it: the pod is emitting a live
// harness event for this session, so the session is alive pod-side (the
// strongest freshness signal available here — a PlatformSessionDelete
// removes the session from the pod's own store, so no events exist to
// trigger the arm). Best-effort: false on any failure (the warm worker's
// backoff bounds the retry; the next successful pull or register
// converges). A tombstoned answer drops the id for good
// (noteRegisterTombstoned).
func registerSessionShortIDs(ctx context.Context, sessionID string) bool {
	client, saToken, workspaceID, err := podPlatformClient()
	if err != nil {
		return false
	}
	regCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	_, err = client.RegisterSessionShortID(regCtx, saToken, workspaceID, sessionID)
	noteRegisterTombstoned(sessionID, err)
	return err == nil
}

// noteRegisterTombstoned drops a session id the platform answered
// tombstoned (410 {"reason":"tombstoned"}: the session was deleted and
// will never register). The id leaves the pending and backoff sets and
// joins warmTombstoned, so neither the warm worker nor the emission and
// tracker enqueues ask again. Any other error keeps the retry/backoff.
func noteRegisterTombstoned(sessionID string, err error) {
	if sessionID == "" || !errors.Is(err, types.ErrSessionTombstoned) {
		return
	}
	warmMu.Lock()
	_, already := warmTombstoned[sessionID]
	if !already {
		if len(warmTombstoned) >= shortIDWarmMaxTombstoned {
			// Evict one arbitrary entry: the worst case is one more
			// register for it, answered tombstoned again.
			for id := range warmTombstoned {
				delete(warmTombstoned, id)
				break
			}
		}
		warmTombstoned[sessionID] = struct{}{}
	}
	delete(warmPending, sessionID)
	delete(warmBackoff, sessionID)
	delete(warmEmissionWarned, sessionID)
	warmMu.Unlock()
	if !already {
		log.Debug("session register: platform answered tombstoned — id dropped, no retry",
			zap.String("session", sessionID))
	}
}

// sessionRegisterTombstoned reports whether the platform answered this id
// tombstoned.
func sessionRegisterTombstoned(sessionID string) bool {
	warmMu.Lock()
	defer warmMu.Unlock()
	_, gone := warmTombstoned[sessionID]
	return gone
}

// registerFreshSessionAtMint is the #2470 user-session variant's
// CREATION-PATH registration: a seam that just minted a harness session
// asks the control plane to register it immediately (the single mint
// owner behind POST /internal/v1/session-register → EnsureSessionRegistered,
// short_session_ids.go:88 — the #2474 spawner fix's shape mirrored at the
// pod's creation seams) and installs the returned phrase into the replica
// so the FIRST surface read already resolves. The verified gap: sessions
// created outside the platform's own CRUD (the owner's chat sessions
// driven on the harness directly, the harness's own subagent spawns) had
// NO registration moment at all — they stayed invisible to every
// phrase-keyed join until an accident minted them (the #2469 streaming
// join's root cause on those sessions). Returns (phrase, true) when the
// platform confirmed the registration; best-effort by contract — a
// failed register degrades to the heal window (the warm worker's #2469
// register arm converges later; the harness-observation arm in
// session_tracker.go re-enqueues), and it must never fail the creation
// it rides.
func registerFreshSessionAtMint(ctx context.Context, sessionID string) (string, bool) {
	if sessionID == "" {
		return "", false
	}
	client, saToken, workspaceID, err := podPlatformClient()
	if err != nil {
		return "", false
	}
	regCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	phrase, err := client.RegisterSessionShortID(regCtx, saToken, workspaceID, sessionID)
	noteRegisterTombstoned(sessionID, err)
	if err != nil || phrase == "" {
		return "", false
	}
	currentSessionShortIDs().put(phrase, sessionID)
	return phrase, true
}

// Emission-path warm worker (#1817 r6 findings 1-4). The per-emission
// goroutine and its in-flight CAS could not bound a hot stream: every
// unresolved frame forked a goroutine, an overlapping id was dropped, and
// without the TTL a registry that never resolved an id pulled once per
// frame. This is ONE long-lived worker (sync.Once) fed by a bounded wake
// channel: misses only enqueue an id and signal; the worker coalesces a
// batch into one pull and applies per-id exponential backoff (1s → 30s)
// to ids the registry still does not resolve, so pulls stay bounded. Ids
// arriving while a pull is in flight stay pending and are pulled on the
// next loop — never dropped.
const (
	shortIDWarmBackoffMin = time.Second
	shortIDWarmBackoffMax = 30 * time.Second
	// Entries idle this long are pruned (a session deleted/renamed away
	// cannot pin a queue slot forever).
	shortIDWarmEntryTTL = 10 * time.Minute
	// Hard ceiling on the backoff map: prune the oldest entries past it.
	shortIDWarmMaxEntries = 4096
	// Hard ceiling on the pending set. Overflow drops the NEWEST id (the
	// enqueue that found the set full) and keeps the existing retry backlog
	// intact; a dropped id re-enqueues only on its next emission.
	shortIDWarmMaxPending = 4096
	// Hard ceiling on the tombstoned set (see noteRegisterTombstoned).
	shortIDWarmMaxTombstoned = 4096
)

// shortIDWarmMinPullInterval is the GLOBAL floor between emission-path warm
// pulls. Per-id backoff alone still let N DISTINCT newly-seen ids (each
// immediately due on first sight) trigger ~N pulls; the floor batches them.
// It is deliberately short (not the 30s MCP TTL): a new session that appears
// just after a pull still warms within a second. It is a variable so tests
// can inject a floor without depending on wall-clock scheduling.
var shortIDWarmMinPullInterval = time.Second

var (
	warmWorkerOnce   sync.Once
	warmWorkerCancel context.CancelFunc
	warmWorkerWg     sync.WaitGroup

	warmWake = make(chan struct{}, 1)
	warmMu   sync.Mutex
	// warmPending holds ids awaiting a pull. warmBackoff holds per-id
	// negative-cache state (absent = due now). Both are guarded by warmMu.
	warmPending = map[string]struct{}{}
	warmBackoff = map[string]shortIDWarmBackoff{}
	// warmFloorWaitNotify is a test-only observer signaled when the worker
	// parks on the global pull floor. Nil in production.
	warmFloorWaitNotify chan time.Duration

	// warmEmissionWarned (#2469) is the loud-once set: the session ids
	// whose first unresolved-emission miss already warned. Guarded by
	// warmMu; pruned with the backoff entries (the same idle TTL) so a
	// long-lived session that resolves and later re-misses warns again
	// on its NEW miss episode rather than staying silent forever.
	warmEmissionWarned = map[string]struct{}{}

	// warmTombstoned holds the ids the platform answered tombstoned on
	// register. They are never enqueued again for this process's
	// lifetime (tombstones are durable). Guarded by warmMu; bounded by
	// shortIDWarmMaxTombstoned.
	warmTombstoned = map[string]struct{}{}
)

type shortIDWarmBackoff struct {
	delay     time.Duration
	notBefore time.Time
	lastSeen  time.Time
}

// ensureShortIDWarmWorker starts the singleton worker. The caller's
// context governs its lifetime. Production calls it at the TOP of
// startBackgroundLoops with the process bgCtx and registers the worker on
// bgWg, so runShutdown cancels it and waits on it for up to 5s; the pull's
// own 10s context bounds the remainder. Tests pass nil for the lifecycle
// group and join via warmWorkerWg. The first caller wins; no
// lazy/Background fallback exists because the boot path always starts it
// before any emitter can run.
func ensureShortIDWarmWorker(ctx context.Context, lifecycle *sync.WaitGroup) {
	warmWorkerOnce.Do(func() {
		workerCtx, cancel := context.WithCancel(ctx)
		warmWorkerCancel = cancel
		if lifecycle != nil {
			lifecycle.Add(1)
		}
		warmWorkerWg.Add(1)
		go func(ctx context.Context) {
			defer warmWorkerWg.Done()
			if lifecycle != nil {
				defer lifecycle.Done()
			}
			shortIDWarmWorker(ctx)
		}(workerCtx)
	})
}

// warmSessionShortIDsOnMiss records one unresolved emission id and wakes
// the worker. It NEVER spawns a goroutine and never blocks on the pull.
// The worker is started once at boot (ensureShortIDWarmWorker); a miss
// before that (only possible in tests that bypass boot) simply queues and
// the boot start drains it.
func warmSessionShortIDsOnMiss(harnessID string) {
	if harnessID == "" {
		return
	}
	now := time.Now()
	warmMu.Lock()
	if _, gone := warmTombstoned[harnessID]; gone {
		warmMu.Unlock()
		return
	}
	shortIDWarmAddPendingLocked(harnessID)
	if b, ok := warmBackoff[harnessID]; ok {
		b.lastSeen = now
		warmBackoff[harnessID] = b
	}
	warmMu.Unlock()
	select {
	case warmWake <- struct{}{}:
	default:
	}
}

// shortIDWarmAddPendingLocked enqueues one id under the hard pending
// ceiling. An id already pending is a no-op. On overflow the NEWEST id is
// dropped (the caller returns without enqueueing) so the existing backlog
// survives; a dropped id re-enqueues only on its next emission. Caller
// holds warmMu.
func shortIDWarmAddPendingLocked(id string) {
	if _, ok := warmPending[id]; ok {
		return
	}
	if len(warmPending) >= shortIDWarmMaxPending {
		return
	}
	warmPending[id] = struct{}{}
}

func shortIDWarmWorker(ctx context.Context) {
	// lastPull is worker-local: the global floor resets with the worker,
	// and there is exactly one worker at a time.
	var lastPull time.Time
	for {
		select {
		case <-ctx.Done():
			return
		case <-warmWake:
		}
		for {
			if ctx.Err() != nil {
				return
			}
			due, wait := shortIDWarmDue()
			if len(due) == 0 {
				if wait <= 0 {
					break // nothing pending — park on warmWake
				}
				timer := time.NewTimer(wait)
				select {
				case <-ctx.Done():
					timer.Stop()
					return
				case <-warmWake:
					timer.Stop()
				case <-timer.C:
				}
				continue
			}
			if !lastPull.IsZero() {
				if remaining := shortIDWarmMinPullInterval - time.Since(lastPull); remaining > 0 {
					if warmFloorWaitNotify != nil {
						select {
						case warmFloorWaitNotify <- remaining:
						default:
						}
					}
					timer := time.NewTimer(remaining)
					select {
					case <-ctx.Done():
						timer.Stop()
						return
					case <-timer.C:
					}
				}
			}
			// #2469 register-after-pull: a pull cannot repair a session the
			// platform index lacks (its registry rows ARE the index) — but
			// the register must never GATE the pull either: the pull cadence
			// is the worker's contract (the shutdown-join pin times the
			// pull's start; a slow or failed register cannot delay it). So:
			// pull FIRST (the existing cadence, byte-identical), then
			// register the ids the pull could not resolve and the replica
			// still lacks (idempotent mint; the arm's own guards hold), so
			// the NEXT cycle's pull — bounded by the floor — resolves the
			// minted phrase. One register per warm cycle, never one per
			// frame. The archived set (the #1735 freshness-gated read) is
			// the cheap second guard: an archived session's phrase is not
			// worth a mint on this path; the ghost-resurrection class the
			// usage bridge's r2-finding-4 closed stays closed.
			lastPull = time.Now()
			_ = pullSessionShortIDs(ctx)
			for _, id := range due {
				if currentSessionShortIDs().shortIDFor(id) != "" {
					continue // the pull resolved it — never re-register
				}
				if archived := filterableArchivedSet(); archived != nil && archived[id] {
					continue
				}
				if sessionRegisterTombstoned(id) {
					continue
				}
				_ = registerSessionShortIDs(ctx, id)
			}
			shortIDWarmSettle(due)
		}
	}
}

// shortIDWarmDue takes the currently due ids out of pending and returns the
// wait until the earliest still-backed-off id (0 when none are waiting).
func shortIDWarmDue() ([]string, time.Duration) {
	now := time.Now()
	warmMu.Lock()
	defer warmMu.Unlock()
	shortIDWarmPruneLocked(now)
	var due []string
	var next time.Time
	for id := range warmPending {
		b, backedOff := warmBackoff[id]
		if !backedOff || !now.Before(b.notBefore) {
			due = append(due, id)
			delete(warmPending, id)
			continue
		}
		if next.IsZero() || b.notBefore.Before(next) {
			next = b.notBefore
		}
	}
	if len(due) == 0 && !next.IsZero() {
		return nil, time.Until(next)
	}
	return due, 0
}

// shortIDWarmSettle records the outcome of one pull for the ids it covered:
// resolved ids leave both maps; unresolved ids stay pending under a doubled
// (capped) backoff. The store is consulted before taking warmMu — the store's
// lock is never nested under the warm lock.
func shortIDWarmSettle(ids []string) {
	resolved := make(map[string]struct{}, len(ids))
	for _, id := range ids {
		if currentSessionShortIDs().shortIDFor(id) != "" {
			resolved[id] = struct{}{}
		}
	}
	now := time.Now()
	warmMu.Lock()
	defer warmMu.Unlock()
	for _, id := range ids {
		_, gone := warmTombstoned[id]
		if _, ok := resolved[id]; ok || gone {
			delete(warmPending, id)
			delete(warmBackoff, id)
			continue
		}
		b := warmBackoff[id]
		if b.delay <= 0 {
			b.delay = shortIDWarmBackoffMin
		} else {
			b.delay *= 2
			if b.delay > shortIDWarmBackoffMax {
				b.delay = shortIDWarmBackoffMax
			}
		}
		b.notBefore = now.Add(b.delay)
		if b.lastSeen.IsZero() {
			b.lastSeen = now
		}
		warmBackoff[id] = b
		shortIDWarmAddPendingLocked(id)
	}
	shortIDWarmPruneLocked(now)
}

// shortIDWarmPruneLocked drops idle entries and enforces both hard
// ceilings in a single pass: it collects the expired keys and, when over
// the backoff ceiling, the excess oldest by lastSeen, then deletes them in
// one loop. No repeated full-map scan per deletion. Caller holds warmMu.
func shortIDWarmPruneLocked(now time.Time) {
	cutoff := now.Add(-shortIDWarmEntryTTL)
	type warmEntry struct {
		id       string
		lastSeen time.Time
	}
	expired := make([]warmEntry, 0)
	live := make([]warmEntry, 0, len(warmBackoff))
	for id, b := range warmBackoff {
		if b.lastSeen.Before(cutoff) {
			expired = append(expired, warmEntry{id: id, lastSeen: b.lastSeen})
			continue
		}
		live = append(live, warmEntry{id: id, lastSeen: b.lastSeen})
	}
	victims := expired
	if excess := len(live) - shortIDWarmMaxEntries; excess > 0 {
		sort.Slice(live, func(i, j int) bool {
			return live[i].lastSeen.Before(live[j].lastSeen)
		})
		victims = append(victims, live[:excess]...)
	}
	for _, v := range victims {
		delete(warmBackoff, v.id)
		delete(warmPending, v.id)
	}
	// The #2469 warn-once set rides the same lifecycle: an id whose warm
	// entries expired (a session deleted/renamed away) may warn again on
	// its next emission episode.
	for id := range warmEmissionWarned {
		if _, stillTracked := warmBackoff[id]; !stillTracked {
			if _, stillPending := warmPending[id]; !stillPending {
				delete(warmEmissionWarned, id)
			}
		}
	}
}

// bootPullSessionShortIDs warms the replica at agentd start (§4.3
// population path (a)). Detached context, bounded, best-effort.
func bootPullSessionShortIDs(ctx context.Context) {
	pullCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	pullSessionShortIDs(pullCtx)
}

// emitID renders a canonical harness id for TOOL OUTPUT (#1756 §1):
// the phrase when the replica knows it, the harness id in the
// degraded window (replica cold). Output-only; resolution/inputs are
// unchanged.
func emitID(canonical string) string {
	if short := currentSessionShortIDs().shortIDFor(canonical); short != "" {
		return short
	}
	return canonical
}

// emitIDFields is emitID plus the degraded marker parity session_list
// rows already carry ("id_deprecated"): when the replica does not
// know the phrase (cold), the harness id ships FLAGGED on single-id
// results instead of silently raw (#1756 §1 consistency).
func emitIDFields(canonical string) (id string, degraded bool) {
	if short := currentSessionShortIDs().shortIDFor(canonical); short != "" {
		return short, false
	}
	return canonical, true
}

// deprecationNote returns the #1756 one-release input-deprecation
// clause for a ref addressed in a deprecated form ("" for canonical
// phrase/alias inputs).
func deprecationNote(ref string) string {
	if !shortid.IsDeprecatedInputForm(ref) {
		return ""
	}
	return " — DEPRECATED: you addressed this session by its full/hashed id; use the 3-word phrase (see session_list)"
}

// sessionArgsDeprecationNote scans one tools/call argument set for
// caller-typed session refs in deprecated form (full/hashed ids) and
// returns the standalone notice block for the result envelope (""
// when every ref is clean). Covers `session_id` and the board manager
// tools' camelCase `sessionId` — the CALLER-typed session args left
// in the catalog (#1849: from_session_id is gone, origin is injected;
// `lsp_injected_session` is the harness's own attestation, never
// caller-typed, deliberately exempt — a deprecated INJECTED origin is
// flagged in the result's origin_deprecated field instead, where the
// platform can see it). #1816: envelope-level §2 parity with the REST
// Deprecation/Sunset headers.
func sessionArgsDeprecationNote(args map[string]any) string {
	// #1849 casing pass: sessionId/destination are canonical; the
	// snake_case spellings resolve as one-release legacy aliases.
	for _, key := range []string{"session_id", "sessionId", "destination"} {
		if ref, ok := args[key].(string); ok && shortid.IsDeprecatedInputForm(ref) {
			return "DEPRECATED: you addressed a session by its full/hashed id; " +
				"use the 3-word phrase (see session_list). Full/hashed session-id inputs are " +
				"accepted through one release, then rejected."
		}
	}
	// #1836 bulk arrays: every entry is a caller-typed ref — one
	// deprecated form anywhere in the batch carries the same notice
	// (the envelope-level carrier covers array-shaped tools the string
	// scan cannot see).
	for _, key := range []string{"sessionIds", "session_ids"} {
		items, ok := args[key].([]any)
		if !ok {
			continue
		}
		for _, it := range items {
			if ref, ok := it.(string); ok && shortid.IsDeprecatedInputForm(ref) {
				return "DEPRECATED: you addressed a session by its full/hashed id; " +
					"use the 3-word phrase (see session_list). Full/hashed session-id inputs are " +
					"accepted through one release, then rejected."
			}
		}
	}
	return ""
}

// errSessionRef is the structured resolution failure returned to tool
// callers: the message carries the did-you-mean clause (the #1667
// style — suggest-only, never an auto-correct).
type errSessionRef struct {
	msg string
}

func (e *errSessionRef) Error() string { return e.msg }

// resolveSessionRef applies the §4.4 precedence for one ref. Legacy
// ids and unresolved id-shaped refs cost ZERO extra seam round trips
// (the passthrough is byte-identical and immediate); short ids cost a
// replica lookup (plus one rate-limited pull on miss); aliases cost
// the one bounded GET /session the tools mostly already pay.
func resolveSessionRef(ctx context.Context, password, ref string) (string, error) {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return "", fmt.Errorf("session_id is required")
	}

	// 1. short id, case-insensitive — replica, then on-miss pull.
	if shortid.IsShortIDForm(ref) {
		if id, ok := currentSessionShortIDs().resolveShortID(ref); ok {
			return id, nil
		}
		if pullSessionShortIDsRateLimited(ctx) {
			if id, ok := currentSessionShortIDs().resolveShortID(ref); ok {
				return id, nil
			}
		}
		// Unresolved short id: id-shaped → pass through. The seam's
		// 404 (with the generalized clause) stays the verdict.
		return ref, nil
	}

	// 2. legacy harness id — byte-equal passthrough, never rewritten.
	if shortid.IsLegacyIDForm(ref) {
		return ref, nil
	}

	// 3. alias — title or slug, workspace-scoped, unambiguous only.
	sessions, err := seamClientWithPassword(password).SessionList(ctx)
	if err != nil {
		// The list fetch failed (transport/5xx): NEVER a suggestion
		// surface — degrade to passthrough and let the seam answer.
		return ref, nil
	}
	folded := strings.ToLower(strings.TrimSpace(ref))
	var matches []opencode.SessionSummary
	for _, s := range sessions {
		if strings.ToLower(strings.TrimSpace(s.Title)) == folded ||
			(s.Slug != "" && strings.ToLower(strings.TrimSpace(s.Slug)) == folded) {
			matches = append(matches, s)
		}
	}
	switch len(matches) {
	case 1:
		return matches[0].ID, nil
	case 0:
		// No title/slug match. Charset-valid refs pass through
		// byte-identical: the seam's 404-class verdict downstream
		// appends the generalized clause (titles + slugs + short ids +
		// harness ids), and ids outside the ses_ shape (the
		// "ses-two" class) keep working. Refs the seam could never
		// accept anyway (spaces, dots, …) fail HERE with the clause —
		// a name was meant, and the caller gets the did-you-mean
		// instead of a client-side charset error.
		if shortid.IsSeamIDForm(ref) {
			return ref, nil
		}
		return "", &errSessionRef{msg: fmt.Sprintf(
			"session %q not found: no session in this workspace is titled (or slugged) %q%s",
			ref, ref, suggestRefClauseFrom(ref, sessions))}
	default:
		names := make([]string, 0, len(matches))
		for _, m := range matches {
			names = append(names, describeSuggestion(sessionref.Suggestion{
				SessionID: m.ID,
				ShortID:   currentSessionShortIDs().shortIDFor(m.ID),
				Title:     m.Title,
			}))
		}
		return "", &errSessionRef{msg: fmt.Sprintf(
			"session alias %q is ambiguous — %d sessions share it (%s); none was used (use the exact session id or short id)",
			ref, len(matches), strings.Join(names, ", "))}
	}
}

// candidateOf builds the §4.6 candidate for one live session: short
// id from the replica, title + slug live, last-active from the
// harness row.
func candidateOf(s opencode.SessionSummary) sessionref.Candidate {
	last := time.Time{}
	if s.Time.Updated > 0 {
		last = time.UnixMilli(s.Time.Updated).UTC()
	}
	return sessionref.Candidate{
		SessionID:  s.ID,
		ShortID:    currentSessionShortIDs().shortIDFor(s.ID),
		Title:      s.Title,
		Slug:       s.Slug,
		LastActive: last,
	}
}

// suggestRefClauseFrom ranks the live sessions against a failed ref
// and formats the did-you-mean clause (the #1667 text style,
// generalized: candidates carry short ids, titles, and slugs).
func suggestRefClauseFrom(requested string, sessions []opencode.SessionSummary) string {
	cands := make([]sessionref.Candidate, 0, len(sessions))
	for _, s := range sessions {
		cands = append(cands, candidateOf(s))
	}
	ranked := sessionref.Rank(requested, cands)
	switch len(ranked) {
	case 0:
		return ""
	case 1:
		return fmt.Sprintf(" — did you mean %s? re-copy the exact id from session_list / session_metadata",
			describeSuggestion(ranked[0]))
	default:
		names := make([]string, 0, len(ranked))
		for _, r := range ranked {
			names = append(names, describeSuggestion(r))
		}
		return fmt.Sprintf(" — %d sessions are near %q (%s); none was used — re-copy the exact id from session_list / session_metadata",
			len(ranked), requested, strings.Join(names, ", "))
	}
}

// describeSuggestion renders one candidate for the clause: the phrase
// when the replica knows it — the #1756 §1 re-copy affordance, phrase
// ONLY (r2: the harness parenthetical leaked the full id beside the
// canonical address). The harness id renders alone only when no phrase
// is known (cold replica — the caller must have SOME addressable form).
// The title/slug ride along when present.
func describeSuggestion(s sessionref.Suggestion) string {
	label := s.SessionID
	if s.ShortID != "" {
		label = s.ShortID
	}
	if s.Title != "" {
		label += " — " + s.Title
	} else if s.SessionID == "" && s.ShortID != "" {
		label = s.ShortID
	}
	return label
}
