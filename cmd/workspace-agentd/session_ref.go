// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

// session_ref.go — design 0066 §4.4 acceptance + §4.6 did-you-mean on
// the agentd MCP tools. The precedence, exactly as the design states
// it:
//
//  1. exact short id, case-insensitive — the replica (with an on-miss
//     pull from the platform's registry);
//  2. full/hashed id — RETIRED (owner decision 2026-12-31): refused
//     with the typed session_id_format_retired error naming the phrase;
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
	"fmt"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/lenaxia/llmsafespaces/pkg/agent/opencode"
	"github.com/lenaxia/llmsafespaces/pkg/sessionref"
	"github.com/lenaxia/llmsafespaces/pkg/shortid"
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
// converges).
func registerSessionShortIDs(ctx context.Context, sessionID string) bool {
	client, saToken, workspaceID, err := podPlatformClient()
	if err != nil {
		return false
	}
	regCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	_, err = client.RegisterSessionShortID(regCtx, saToken, workspaceID, sessionID)
	return err == nil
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
		if _, ok := resolved[id]; ok {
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

// unregisteredSessionLabel is the text stand-in for a session that has
// no phrase yet (the registry could not register it at emission). Full
// session ids are retired (owner decision 2026-12-31): a raw harness id
// never reaches a tool output, text or structured.
const unregisteredSessionLabel = sessionref.UnregisteredSessionLabel

// emitRegisterRetryTTL bounds how often ONE unknown id may trigger a
// synchronous emission-time registration (a hot output loop over a
// session the platform refuses must not hammer the registry).
const emitRegisterRetryTTL = 30 * time.Second

var (
	emitRegisterMu   sync.Mutex
	emitRegisterLast = map[string]time.Time{}
)

// emitSessionID renders a canonical harness id for TOOL OUTPUT: the
// phrase when the replica knows it; otherwise the session is registered
// AT THIS POINT through the platform's single registry writer
// (POST /internal/v1/session-register → the registry's Create, which
// probes the harness and births the row with its parent — session
// anti-entropy ID1) and the minted phrase is returned. "" when the
// session still has no phrase — the caller OMITS the field (and the
// warm worker keeps converging it). A phrase-form value is already
// canonical output and renders normalized.
func emitSessionID(ctx context.Context, canonical string) string {
	canonical = strings.TrimSpace(canonical)
	if canonical == "" {
		return ""
	}
	if short := currentSessionShortIDs().shortIDFor(canonical); short != "" {
		return short
	}
	if shortid.IsShortIDForm(canonical) {
		return shortid.Normalize(canonical)
	}
	if !emitRegisterAllowed(ctx) || !emitRegisterDue(canonical) {
		warmSessionShortIDsOnMiss(canonical)
		return ""
	}
	regCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), emitRegisterAttemptTimeout)
	defer cancel()
	start := time.Now()
	phrase, ok := registerFreshSessionAtMint(regCtx, canonical)
	if ok {
		return phrase
	}
	if time.Since(start) >= emitRegisterAttemptTimeout {
		// The platform is slow or hung: stop paying synchronous
		// registrations on emission for a while (the warm worker keeps
		// converging in the background).
		suspendEmitRegistration()
	}
	warmSessionShortIDsOnMiss(canonical)
	return ""
}

// Emission-time registration is BOUNDED (the never-wedge rule: a slow
// platform must never stall a tool result):
//   - each attempt has emitRegisterAttemptTimeout;
//   - one tools/call result pays at most emitRegisterPerOutput
//     synchronous attempts (withEmitBudget) — the rest omit and queue
//     for the warm worker; budget-less emitters (the notifier) are
//     bounded by the attempt timeout, the per-id TTL and the suspension;
//   - an attempt that times out suspends emission-time registration
//     globally for emitRegisterSuspend.
const (
	emitRegisterAttemptTimeout = 2 * time.Second
	emitRegisterPerOutput      = 3
	emitRegisterSuspend        = 30 * time.Second
)

var emitRegisterSuspendedUntil atomic.Int64 // unix nanos

func suspendEmitRegistration() {
	emitRegisterSuspendedUntil.Store(time.Now().Add(emitRegisterSuspend).UnixNano())
}

type emitBudgetKey struct{}

// withEmitBudget scopes one output's synchronous-registration budget.
func withEmitBudget(ctx context.Context, n int32) context.Context {
	b := &atomic.Int32{}
	b.Store(n)
	return context.WithValue(ctx, emitBudgetKey{}, b)
}

// emitRegisterAllowed consumes one attempt of the context's budget (a
// context without one — a non-tools/call emitter — is bounded only by
// the per-attempt timeout, the per-id TTL and the global suspension).
func emitRegisterAllowed(ctx context.Context) bool {
	if time.Now().UnixNano() < emitRegisterSuspendedUntil.Load() {
		return false
	}
	b, ok := ctx.Value(emitBudgetKey{}).(*atomic.Int32)
	if !ok {
		return true
	}
	return b.Add(-1) >= 0
}

// emitRegisterDue reports whether the id may trigger a synchronous
// registration now (one attempt per id per emitRegisterRetryTTL).
func emitRegisterDue(id string) bool {
	now := time.Now()
	emitRegisterMu.Lock()
	defer emitRegisterMu.Unlock()
	if last, ok := emitRegisterLast[id]; ok && now.Sub(last) < emitRegisterRetryTTL {
		return false
	}
	if len(emitRegisterLast) >= shortIDWarmMaxEntries {
		for k, t := range emitRegisterLast {
			if now.Sub(t) >= emitRegisterRetryTTL {
				delete(emitRegisterLast, k)
			}
		}
		if len(emitRegisterLast) >= shortIDWarmMaxEntries {
			return false
		}
	}
	emitRegisterLast[id] = now
	return true
}

// emitID is emitSessionID for TEXT output (error and warning messages,
// composed message headers): the phrase, else unregisteredSessionLabel.
func emitID(ctx context.Context, canonical string) string {
	if id := emitSessionID(ctx, canonical); id != "" {
		return id
	}
	return unregisteredSessionLabel
}

// scrubSessionIDs rewrites a decoded JSON document for TOOL OUTPUT
// through the shared phrase-only rule (sessionref.ScrubDocument): a
// session-id field renders as the phrase (registered at this point when
// unknown — emitSessionID) or is omitted; ses_ tokens in free text
// render as phrases. Full session ids are retired from every
// agent-facing surface (owner decision 2026-12-31).
func scrubSessionIDs(ctx context.Context, v any) any {
	return sessionref.ScrubDocument(v, func(id string) string { return emitSessionID(ctx, id) })
}

// scrubSessionIDText replaces every ses_ token in free text with the
// session's phrase, or the unregistered label when it has none.
func scrubSessionIDText(ctx context.Context, s string) string {
	return sessionref.ScrubText(s, func(id string) string { return emitSessionID(ctx, id) })
}

// replicaPhraseOrLabel renders a harness id for TEXT from the replica
// alone (no registration round trip): the phrase, a phrase-form value
// as-is, else the unregistered label. For context-free text helpers.
func replicaPhraseOrLabel(id string) string {
	if short := currentSessionShortIDs().shortIDFor(id); short != "" {
		return short
	}
	if shortid.IsShortIDForm(id) {
		return shortid.Normalize(id)
	}
	return unregisteredSessionLabel
}

// errSessionIDFormatRetired is the typed refusal of a full or hashed
// session id INPUT (owner decision 2026-12-31: the #1756 deprecation
// window is over). Code mirrors the platform REST 400's
// session_id_format_retired.
const errCodeSessionIDFormatRetired = "session_id_format_retired"

func sessionIDFormatRetiredError(ref string) error {
	_ = ref // the retired value is never echoed back
	return &errSessionRef{msg: errCodeSessionIDFormatRetired +
		": full and hashed session ids are no longer accepted — address the session by its " +
		"3-word phrase (e.g. amber-falcon-glides; see session_list)"}
}

// retiredSessionArgsCheck scans one tools/call argument set for
// caller-typed session refs in a retired form (full/hashed ids) and
// returns the typed refusal (nil when every ref is clean). Covers
// `session_id`, the board manager tools' camelCase `sessionId`,
// send_message's `destination`, and the bulk arrays. The harness's own
// injected caller attestation (`lsp_injected_session`, the
// X-LLS-Caller-Session stamp) is internal plumbing — never caller-typed
// — and is deliberately exempt.
func retiredSessionArgsCheck(args map[string]any) error {
	for _, key := range []string{"session_id", "sessionId", "destination"} {
		if ref, ok := args[key].(string); ok && shortid.IsRetiredInputForm(ref) {
			return sessionIDFormatRetiredError(ref)
		}
	}
	for _, key := range []string{"sessionIds", "session_ids"} {
		items, ok := args[key].([]any)
		if !ok {
			continue
		}
		for _, it := range items {
			if ref, ok := it.(string); ok && shortid.IsRetiredInputForm(ref) {
				return sessionIDFormatRetiredError(ref)
			}
		}
	}
	return nil
}

// errSessionRef is the structured resolution failure returned to tool
// callers: the message carries the did-you-mean clause (the #1667
// style — suggest-only, never an auto-correct).
type errSessionRef struct {
	msg string
}

func (e *errSessionRef) Error() string { return e.msg }

// resolveSessionRef applies the §4.4 precedence for one ref. Full and
// hashed ids are REFUSED (session_id_format_retired — the deprecation
// window is over); short ids cost a replica lookup (plus one
// rate-limited pull on miss); aliases cost the one bounded GET /session
// the tools mostly already pay. Internal callers holding a harness id
// (the injected caller attestation) never route through here.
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

	// 2. full/hashed id — retired: refused with the typed error.
	if shortid.IsRetiredInputForm(ref) {
		return "", sessionIDFormatRetiredError(ref)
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

// resolveInternalSessionRef resolves an INTERNAL session identity —
// the harness's injected caller attestation (lsp_injected_session /
// X-LLS-Caller-Session), never caller-typed: a harness id is the
// canonical internal key and passes through byte-identical; any other
// form resolves like a caller ref.
func resolveInternalSessionRef(ctx context.Context, password, ref string) (string, error) {
	if trimmed := strings.TrimSpace(ref); shortid.IsRetiredInputForm(trimmed) {
		return trimmed, nil
	}
	return resolveSessionRef(ctx, password, ref)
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
// ONLY. A candidate with no known phrase renders by its title (an
// alias the caller can retype) or the unregistered label — never its
// raw harness id (full session ids are retired).
func describeSuggestion(s sessionref.Suggestion) string {
	label := s.ShortID
	switch {
	case label != "" && s.Title != "":
		label += " — " + s.Title
	case label == "" && s.Title != "":
		label = s.Title
	case label == "":
		label = unregisteredSessionLabel
	}
	return label
}
