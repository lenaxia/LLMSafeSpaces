// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

// harness_zombie_sweep.go — #2151 lane 7 (design 0073 extension; phase-1
// state audit finding D2): the harness-store zombie repair.
//
// The gap: durable part rows in the opencode harness store are written
// when a tool starts and only settled by the tool's own end; when the
// harness process dies mid-tool (OOM, crash, operator restart — the
// #1342 incident class), nothing ever writes terminal state. The #1342
// orphan sweep folds synthetic aborts into the agentd PROJECTION only
// (sessionstate.Reseed → captureOrphanedPartsLocked) and never writes
// back to the store, so every store reader keeps rendering the part as
// running forever — the phantom-spinner class (transcript render, the
// message-evidence walks, /session/:id/message pages).
//
// The repair: a bounded sweep that WRITES terminal state back through
// the harness's own part-update API (PATCH /session/:sid/message/:mid/
// part/:pid) for tool parts stuck "running" where the LIVE registry
// proves no turn. The write lands in the harness's durable store AND
// publishes the part-updated event, so live subscribers (agentd's SSE
// consumer, the projection fold) see the settle too. The #1342
// read-time repair (pkg/agent/opencode adapter.go,
// repairOrphanedRunningTools) stays as the serving-path backstop; this
// sweep is the durable cure (boot + generation boundaries + interval).
//
// Safety belts (STRICT failure semantics, the #1310 lesson — a failed
// or ambiguous read never reads as "idle"):
//
//   - the live-turn registry is read FIRST, through the harness seam
//     (the ONE selection point — construction-time generation
//     dispatch, never a per-call probe); any fetch error aborts the
//     whole sweep (a transport failure must never manufacture a
//     no-turn verdict). V1 → GET /session/status (the five-value
//     registry, wire-identical to the pre-port read); 2.x-pinned →
//     GET /api/session/active, where the map is PRESENCE-ONLY: a
//     session present in the map is running, absence = idle (the
//     portRoutes row for /session/status → /api/session/active; the
//     5-value vocabulary re-derives from session.execution.* events
//     on the consumers that need it — for a registry read, presence
//     IS the answer).
//   - only sessions the registry proves turnless are walked: an
//     explicit "idle" entry or absence from the registry (V1 reports
//     only sessions with active turns; the 2.x active map lists only
//     running sessions). busy/retry/error/compacting — any present
//     2.x entry, and any UNKNOWN vocab value (wire drift) — are
//     conservatively live: never touched. This is deliberately
//     stricter than the tracker's registrySaysBusy floor ("error"
//     counts as live here) because the sweep WRITES; a skipped
//     session costs one interval, a false abort costs a live turn.
//   - only "running" tool parts older than zombieSweepMinAge (1h) are
//     candidates — a turn that started after the registry read cannot
//     own an hour-old running part, so the check-then-write race has
//     no live-turn victim.
//   - every candidate is re-read (its owning message) immediately
//     before the write; the write body is built from the FRESH read,
//     and a part that already reached terminal state is left alone.
//
// Bounds: per-session page budget (zombieSweepPageBudget), per-sweep
// write budget (zombieSweepWriteBudget), a whole-sweep deadline, and
// one sweep per wake — boot, every harness generation boundary (that
// is when zombies are born), and the zombieSweepInterval ticker —
// together holding #2151's "zombies repaired at boot + ≤24h" contract
// with a 4x margin.

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"os"
	"strconv"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
	"go.uber.org/zap"

	"github.com/lenaxia/llmsafespaces/pkg/agent"
	"github.com/lenaxia/llmsafespaces/pkg/agent/opencode"
	agentd "github.com/lenaxia/llmsafespaces/pkg/agentd"
	"github.com/lenaxia/llmsafespaces/pkg/session"
)

const (
	// zombieSweepMinAge is the age belt under the registry cross-check:
	// running tool parts younger than this are never touched, however
	// idle the session looks. Long tools legitimately run tens of
	// minutes (the #1342 incident's 30m+ bash legs); one hour is past
	// that class while still holding the ≤24h repair contract.
	zombieSweepMinAge = time.Hour

	// zombieSweepInterval is the steady-state cadence (the ≤24h repair
	// contract's margin: a zombie born mid-interval is repaired within
	// one interval plus the boot/generation triggers).
	zombieSweepInterval = 6 * time.Hour

	// zombieSweepPageSize / zombieSweepPageBudget bound one session's
	// walk: pages of 50 messages (the presence recount's discipline),
	// at most 100 pages — 5000 messages per session per sweep. Budget
	// exhaustion is loud and leaves the deep tail to the read-time
	// repair (bounded by design, never a wedge).
	zombieSweepPageSize   = 50
	zombieSweepPageBudget = 100

	// zombieSweepSweepBudget bounds one whole sweep (the walk is many
	// bounded localhost calls; a wedged harness must not pin the loop).
	zombieSweepSweepBudget = 10 * time.Minute

	// zombieSweepBodyCap caps one decoded page (the presence recount's
	// 8 MiB posture — a page of 50 messages with tool output fits; a
	// runaway upstream stays bounded).
	zombieSweepBodyCap = 8 << 20

	// zombieSweepSessionListStart / zombieSweepSessionListCap bound the
	// session enumeration: the list starts at 500 rows and doubles
	// until a partial page proves completeness, never past the cap (a
	// store past 10k sessions in one workspace is already an anomaly —
	// the cap is loud, and the surplus sessions ride the next interval).
	zombieSweepSessionListStart = 500
	zombieSweepSessionListCap   = 10000
)

// Test seams (vars, not consts — the clock.go discipline: production
// values pinned by TestZombieSweepProductionBounds, tests shrink them
// and restore on cleanup):

// zombieSweepWriteBudget bounds the writes one sweep performs; with it
// spent the sweep finishes early and the next wake continues.
var zombieSweepWriteBudget = 250

// zombieSweepTriggerDebounce floors the gap between generation-
// triggered sweeps — a crashlooping harness (restart, crash, restart)
// must not turn the trigger into a sweep storm.
var zombieSweepTriggerDebounce = time.Minute

// zombieSweepMetrics is the wiring-layer export (the sessionstate
// prometheus convention: package-owned promauto, no registry plumbing).
var zombieSweepMetrics = struct {
	runs  *prometheus.CounterVec
	parts *prometheus.CounterVec
}{
	runs: promauto.NewCounterVec(prometheus.CounterOpts{
		Name: "llmsafespaces_harness_zombie_sweeps_total",
		Help: "Harness-store zombie sweeps by wake reason (boot|generation|interval) and reachability outcome (ok|registry_unread|list_failed).",
	}, []string{"reason", "outcome"}),
	parts: promauto.NewCounterVec(prometheus.CounterOpts{
		Name: "llmsafespaces_harness_zombie_parts_total",
		Help: "Harness-store running tool parts by sweep disposition: settled (terminal state written back), reread_conflict (already terminal at re-read), patch_failed (write refused), young (under the age belt), start_missing (zero/missing start stamp — age unprovable, never a candidate).",
	}, []string{"disposition"}),
}

// zombieSweepTrigger is the generation-boundary wake channel (buffered
// one: a trigger while a sweep runs coalesces into the next wake).
var zombieSweepTrigger = make(chan struct{}, 1)

// zombieSweepNewSeam is the sweep's seam-client resolution: production
// routes through the ONE harness-selection point (seamClientWithPassword
// — the sweep is opencode-gated, so the arm is the opencode loopback);
// tests pin the generation (WithServerGeneration) against a fake
// harness. Var, not const — the clock.go seam discipline.
var zombieSweepNewSeam = seamClientWithPassword

// harnessZombieSweepArmed reports whether the zombie sweeper runs for
// this pod's harness (#2151 review r3, the pi topology gap): the sweep
// reads and writes the opencode store's part rows through the
// opencode-shaped agent-addr surface — on a pi pod that addr is the
// supervise-pi bridge (/v1/pi/* only), where /session/status 404s
// deterministically and sweepUntilReachable would retry forever: a
// permanent false "sweep failing" signal with zero possible work (the
// pi store carries no opencode part rows). The opencode-only tracker
// wiring's else-branch discipline: gate the start AND the trigger.
//
// #2222 gap 1: the gate is keyed POSITIVELY on the harness whose
// store the sweep walks — t == opencode — not negatively on pi. The
// pre-#2222 !pi test armed the opencode-shaped walk on any typo'd
// value (the wrong-shape-probe class), and a `!= pi` form would
// re-encode the same shape one registry entry later (a future
// registered harness would silently arm this opencode-shaped sweep
// with no registration decision). pi disarms, an unknown value
// disarms (loudly — the typed refusal is logged at every gate
// evaluation; the boot-time entry validation fails the process
// outright), and the third harness must make its arming decision
// HERE, at this gate, when it lands.
func harnessZombieSweepArmed(getenv func(string) string) bool {
	t, err := agentdHarnessType(getenv)
	if err != nil {
		if log != nil {
			log.Warn("zombie sweep: refusing to arm on an unknown harness (fail-closed — the opencode-shaped sweep never runs against it)",
				zap.Error(err))
		}
		return false
	}
	return t == agent.AgentTypeOpenCode
}

// triggerHarnessZombieSweep requests a sweep soon (harness generation
// boundary — every opencode (re)start is when zombies are born).
// Non-blocking: the loop is either sleeping (signal lands), sweeping
// (the pending signal re-arms one more sweep), or gone. Inert on a pi
// pod (harnessZombieSweepArmed) — the belt under the call-site gates.
func triggerHarnessZombieSweep() {
	if !harnessZombieSweepArmed(os.Getenv) {
		return
	}
	select {
	case zombieSweepTrigger <- struct{}{}:
	default:
	}
}

// harnessZombieSweeper is the store-side zombie repair.
type harnessZombieSweeper struct {
	client *OpenCodeClient
	// newSeam resolves the seam client the sweep's LIVENESS consult
	// routes through — the ONE harness-selection point
	// (seamClientWithPassword), resolved PER SWEEP so agent-addr
	// changes ride through (the session notifier's factory
	// precedent). The resolved client's generation is CONSTRUCTION
	// truth on its side (WithServerGeneration — the supervisor's
	// binary pin; never a per-call probe): a 2.x-pinned seam consults
	// GET /api/session/active (the presence-only busy map — absence
	// from the map = idle), a V1/unpinned seam consults GET
	// /session/status, byte-identical to the pre-port registry read.
	// The walk/settle store path stays on the V1 part routes: the 2.x
	// API has no part-update equivalent (the portRoutes no-equivalent
	// decision — the #2151 lane-7 2.x redesign note).
	newSeam func(password string) agent.SeamClient
	// now is the clock seam (agentdNow in production; the #1532 class —
	// no real-clock reads inside testable logic).
	now func() time.Time
	// done closes when the loop goroutine exits. Tests join it before
	// the manual clock's seam restore runs (join-before-restore, the
	// runRefreshLoop precedent): a live loop reading agentdNewTicker
	// races the restore write under -race.
	done chan struct{}
}

// zombieSweepStats is one sweep's outcome (logged + counted).
type zombieSweepStats struct {
	sessionsWalked  int
	candidates      int
	settled         int
	rereadConflicts int
	patchFailed     int
	young           int
	startMissing    int
}

// reachedTurnlessVerdict is the WRITE-path live-registry vocabulary:
// true only when the registry PROVES no turn runs for the session —
// an explicit "idle" entry, or absence (opencode's /session/status
// reports only sessions with active turns). busy/retry/error/
// compacting are live activity; any other value is wire drift and
// conservatively live. Stricter than the tracker's registrySaysBusy
// floor on "error" and unknown values on purpose: this path writes.
func reachedTurnlessVerdict(known bool, status string) bool {
	if !known {
		return true // absent from the registry — no active turn
	}
	return status == "idle"
}

// startHarnessZombieSweeper runs the zombie repair loop: one boot pass
// (retried until opencode answers, the reseed ladder's cadence), then
// wakes on the interval ticker and the generation trigger. Both
// topologies wire it (single-container main.go, sidecar_mode.go) — it
// depends only on the OpenCodeClient, not on the projection.
func startHarnessZombieSweeper(ctx context.Context, client *OpenCodeClient) *harnessZombieSweeper {
	if client == nil || !harnessZombieSweepArmed(os.Getenv) {
		// Nil client = nothing to sweep; a pi pod = the opencode-shaped
		// surface is not there (harnessZombieSweepArmed) — the belt
		// under the call-site gates.
		return nil
	}
	s := &harnessZombieSweeper{client: client, newSeam: zombieSweepNewSeam, now: agentdNow, done: make(chan struct{})}
	go func() {
		defer close(s.done)
		s.loop(ctx)
	}()
	return s
}

// loop is the wake machine: sweep (retrying while opencode is
// unreachable), then wait for the next wake — interval tick,
// generation trigger (debounced), or shutdown.
func (s *harnessZombieSweeper) loop(ctx context.Context) {
	reason := "boot"
	for ctx.Err() == nil {
		s.sweepUntilReachable(ctx, reason)
		lastSweep := s.now() // the debounce window anchors to the completed sweep
		reason = "interval"
		tick, stop := agentdNewTicker(zombieSweepInterval)
	wait:
		for {
			select {
			case <-ctx.Done():
				stop()
				return
			case <-tick:
				break wait
			case <-zombieSweepTrigger:
				// Debounce: a crashlooping harness fires a trigger per
				// restart; one sweep per debounce window is enough. The
				// wake is HELD for the remainder (not dropped) — a
				// restart landing just after a sweep still gets its
				// repair, only later.
				if d := zombieSweepTriggerDebounce - s.now().Sub(lastSweep); d > 0 {
					wait, stopWait := agentdNewTimer(d)
					select {
					case <-ctx.Done():
						stopWait()
						stop()
						return
					case <-wait:
					}
				}
				reason = "generation"
				break wait
			}
		}
		stop()
	}
}

// sweepUntilReachable runs sweeps with the reseed-ladder backoff until
// one reaches the harness (session list + registry answered); a sweep
// aborted by an unreadable registry retries shortly instead of waiting
// a full interval — a generation trigger that fired while the harness
// was still booting must not be lost.
func (s *harnessZombieSweeper) sweepUntilReachable(ctx context.Context, reason string) {
	backoff := 500 * time.Millisecond
	const maxBackoff = 15 * time.Second
	for ctx.Err() == nil {
		if s.sweepOnce(ctx, reason) {
			return
		}
		wait, stopWait := agentdNewTimer(backoff)
		select {
		case <-ctx.Done():
			stopWait()
			return
		case <-wait:
		}
		if backoff*2 > maxBackoff {
			backoff = maxBackoff
		} else {
			backoff *= 2
		}
	}
}

// sweepOnce runs one bounded sweep. Returns false when the harness was
// unreachable (registry unread or session list failed) — the caller's
// retry posture. Every other failure is per-session/per-part, logged
// and counted; the sweep completes.
func (s *harnessZombieSweeper) sweepOnce(ctx context.Context, reason string) bool {
	sweepCtx, cancel := context.WithTimeout(ctx, zombieSweepSweepBudget)
	defer cancel()

	now := s.now()

	// STRICT order: the live registry is read BEFORE anything else — a
	// transport failure is an ABORT, never an idle verdict. The read
	// routes through the harness seam (newSeam — the ONE selection
	// point): construction-time generation dispatch on the seam client,
	// never a per-call wire probe. V1/unpinned → GET /session/status
	// (the five-value registry, wire-identical to the pre-port read);
	// 2.x-pinned → GET /api/session/active (presence-only — absence
	// from the map = idle, any present entry = a live turn).
	registry, err := s.newSeam(s.client.password).GetSessionStatuses(sweepCtx)
	if err != nil {
		zombieSweepMetrics.runs.WithLabelValues(reason, "registry_unread").Inc()
		log.Warn("zombie sweep: live registry unread — sweep aborted (never repair on an ambiguous registry)",
			zap.Error(err))
		return false
	}
	sessions, err := s.listAllSessions(sweepCtx)
	if err != nil {
		zombieSweepMetrics.runs.WithLabelValues(reason, "list_failed").Inc()
		log.Warn("zombie sweep: session list unread — sweep aborted", zap.Error(err))
		return false
	}

	stats := zombieSweepStats{}
	for i := range sessions {
		if sweepCtx.Err() != nil {
			break
		}
		sid := sessions[i].ID
		status, known := registry[sid]
		if !reachedTurnlessVerdict(known, status) {
			continue // live-turn vocabulary — never touch this session's parts
		}
		s.sweepSession(sweepCtx, sid, now, &stats)
	}
	zombieSweepMetrics.runs.WithLabelValues(reason, "ok").Inc()
	log.Info("zombie sweep complete",
		zap.String("reason", reason),
		zap.Int("sessions_walked", stats.sessionsWalked),
		zap.Int("candidates", stats.candidates),
		zap.Int("settled", stats.settled),
		zap.Int("reread_conflicts", stats.rereadConflicts),
		zap.Int("patch_failed", stats.patchFailed),
		zap.Int("young", stats.young),
		zap.Int("start_missing", stats.startMissing),
	)
	return true
}

// listAllSessions enumerates EVERY session in the harness's store. The
// GET /session default page is 100 rows and the cap is SILENT (no
// cursor, no total) — the live #2151 audit found the zombie backlog
// concentrated in OLD sessions, which the most-recently-updated sort
// pushes past the default page. The enumeration grows the limit until
// a partial page proves completeness (a full page means the list was
// truncated, so a bigger limit is fetched — each retry subsumes the
// previous). Bounded by zombieSweepSessionListCap.
//
// Dual-stack (#2392): a 2.x-pinned client pages GET /api/session —
// the {data, cursor} envelope makes exhaustion OBSERVABLE (an empty
// cursor.next ends the walk; V1's silent cap is what the limit-growth
// discipline above works around). The V1 arm stays byte-identical.
func (s *harnessZombieSweeper) listAllSessions(ctx context.Context) ([]agentd.SessionInfo, error) {
	if s.client.serverGenerationV2() {
		return s.listAllSessionsV2(ctx)
	}
	limit := zombieSweepSessionListStart
	for {
		resp, err := s.client.doRequest(ctx, "/session?limit="+strconv.Itoa(limit))
		if err != nil {
			return nil, err
		}
		if resp.StatusCode >= 400 {
			_ = resp.Body.Close()
			return nil, fmt.Errorf("GET /session: status %d", resp.StatusCode)
		}
		var sessions []struct {
			ID string `json:"id"`
		}
		decodeErr := decodeStrict(io.LimitReader(resp.Body, zombieSweepBodyCap), &sessions)
		_ = resp.Body.Close()
		if decodeErr != nil {
			return nil, fmt.Errorf("GET /session: decode: %w", decodeErr)
		}
		if len(sessions) < limit || limit >= zombieSweepSessionListCap {
			if len(sessions) == limit {
				log.Warn("zombie sweep: session list hit the enumeration cap — surplus sessions ride the next interval",
					zap.Int("count", len(sessions)), zap.Int("cap", zombieSweepSessionListCap))
			}
			out := make([]agentd.SessionInfo, len(sessions))
			for i := range sessions {
				out[i] = agentd.SessionInfo{ID: sessions[i].ID}
			}
			return out, nil
		}
		limit *= 2
		if limit >= zombieSweepSessionListCap {
			// Clamp the growth AT the cap: the doubling sequence
			// (500, 1000, …) would otherwise overshoot to 16000 on a
			// 10k-cap — the request itself must never exceed the cap.
			limit = zombieSweepSessionListCap
		}
	}
}

// listAllSessionsV2 is listAllSessions' 2.x arm: the cursor-paginated
// GET /api/session walk. The envelope carries {data, cursor.next};
// an EMPTY next cursor is the observable exhaustion signal that ends
// the walk (the SessionListPageV2 shape's documented contract — the
// opaque base64 blob rides back as ?cursor=, URL-escaped). Bounded by
// the same session-count cap as the V1 arm: a runaway cursor walk
// (a server that never returns an empty next) stops at
// zombieSweepSessionListCap sessions and the surplus rides the next
// interval — the V1 discipline, restated for a cursor protocol.
func (s *harnessZombieSweeper) listAllSessionsV2(ctx context.Context) ([]agentd.SessionInfo, error) {
	var out []agentd.SessionInfo
	cursor := ""
	for {
		path := (&opencode.DialectV2{}).SessionListPath()
		if cursor != "" {
			path += "?cursor=" + url.QueryEscape(cursor)
		}
		resp, err := s.client.doRequest(ctx, path)
		if err != nil {
			return nil, err
		}
		if resp.StatusCode >= 400 {
			_ = resp.Body.Close()
			return nil, fmt.Errorf("GET /api/session: status %d", resp.StatusCode)
		}
		var page struct {
			Data []struct {
				ID string `json:"id"`
			} `json:"data"`
			Cursor struct {
				Next string `json:"next"`
			} `json:"cursor"`
		}
		decodeErr := decodeStrict(io.LimitReader(resp.Body, zombieSweepBodyCap), &page)
		_ = resp.Body.Close()
		if decodeErr != nil {
			return nil, fmt.Errorf("GET /api/session: decode: %w", decodeErr)
		}
		// The ambiguous-page guard: an EMPTY page that still claims more
		// rows (cursor.next non-empty) would never grow `out`, so the
		// row cap below never fires and the walk spins to the sweep's
		// context budget on every attempt (the V1 arm terminates
		// structurally on a partial page; the cursor arm needs the
		// explicit shape). A server that answers this shape is LYING
		// about the enumeration — the strict-sweep posture treats it as
		// a loud ambiguous read, never a repair over a half-read store.
		if len(page.Data) == 0 && page.Cursor.Next != "" {
			return nil, fmt.Errorf("GET /api/session: ambiguous page — empty data with a non-empty cursor.next (never repaired on an ambiguous read)")
		}
		for i := range page.Data {
			out = append(out, agentd.SessionInfo{ID: page.Data[i].ID})
		}
		if len(out) >= zombieSweepSessionListCap {
			log.Warn("zombie sweep: session list hit the enumeration cap — surplus sessions ride the next interval",
				zap.Int("count", len(out)), zap.Int("cap", zombieSweepSessionListCap))
			return out, nil
		}
		if page.Cursor.Next == "" {
			return out, nil
		}
		cursor = page.Cursor.Next
	}
}

// sweepSession walks one turnless session's transcript pages and
// settles every aged running tool part it finds.
//
// Dual-stack (#2392 r1): a 2.x-pinned client walks the 2.x read route
// (GET /api/session/{id}/message — the {data, cursor} envelope) and the
// re-read rides GET /api/session/{id}/message/{mid}; the SETTLE write
// (the part PATCH) has NO 2.x route by the port decision (the
// portRoutes no-equivalent row) — on a 2.x server the write is
// REFUSED (the server's 404 on the dead V1 part route) and counted
// patch_failed, so the net is honest about the boundary: zombies are
// DETECTED and the settle gap stays LOUD in the metrics (never a
// silent ok). The V1 arm stays byte-identical.
func (s *harnessZombieSweeper) sweepSession(ctx context.Context, sessionID string, now time.Time, stats *zombieSweepStats) {
	if s.client.serverGenerationV2() {
		s.sweepSessionV2(ctx, sessionID, now, stats)
		return
	}
	stats.sessionsWalked++
	cursor := ""
	for page := 0; page < zombieSweepPageBudget; page++ {
		if ctx.Err() != nil {
			return
		}
		path := "/session/" + sessionID + "/message?limit=" + strconv.Itoa(zombieSweepPageSize)
		if cursor != "" {
			path += "&before=" + url.QueryEscape(cursor)
		}
		resp, err := s.client.doRequest(ctx, path)
		if err != nil {
			log.Debug("zombie sweep: session page fetch failed — session skipped (next sweep retries)",
				zap.String("sessionID", sessionID), zap.Error(err))
			return
		}
		if resp.StatusCode >= 400 {
			_ = resp.Body.Close()
			log.Debug("zombie sweep: session page fetch refused — session skipped",
				zap.String("sessionID", sessionID), zap.Int("status", resp.StatusCode))
			return
		}
		var msgs []zombieSweepMessage
		decodeErr := decodeStrict(io.LimitReader(resp.Body, zombieSweepBodyCap), &msgs)
		next := resp.Header.Get("X-Next-Cursor")
		_ = resp.Body.Close()
		if decodeErr != nil {
			log.Warn("zombie sweep: session page decode failed — session skipped (next sweep retries)",
				zap.String("sessionID", sessionID), zap.Error(decodeErr))
			return
		}
		if len(msgs) == 0 {
			return
		}
		for mi := range msgs {
			for pi := range msgs[mi].Parts {
				p := &msgs[mi].Parts[pi]
				if p.Type != "tool" || p.State == nil || p.State.Status != "running" {
					continue
				}
				if p.ID == "" || p.MessageID == "" {
					continue // wire drift — unaddressable, leave to the read-time repair
				}
				if p.State.Time.Start <= 0 {
					// Belt fail-closed: a zero/missing start stamp cannot
					// PROVE age (the zero time would read as ~2.56M hours
					// old — the belt would fail OPEN on this write path).
					// Never a candidate; left to the read-time repair.
					stats.startMissing++
					zombieSweepMetrics.parts.WithLabelValues("start_missing").Inc()
					continue
				}
				if now.Sub(time.UnixMilli(p.State.Time.Start)) < zombieSweepMinAge {
					stats.young++
					zombieSweepMetrics.parts.WithLabelValues("young").Inc()
					continue
				}
				stats.candidates++
				if stats.settled+stats.patchFailed+stats.rereadConflicts >= zombieSweepWriteBudget {
					log.Warn("zombie sweep: write budget spent — sweep finishing early",
						zap.String("sessionID", sessionID))
					return
				}
				s.settlePart(ctx, sessionID, p, now, stats)
			}
		}
		if next == "" {
			return
		}
		cursor = next
	}
	log.Warn("zombie sweep: page budget exhausted — deep tail left to the read-time repair (bounded by design)",
		zap.String("sessionID", sessionID))
}

// settlePart re-reads the candidate's owning message and writes the
// terminal state through the harness's own part-update API. The re-read
// closes the stale-snapshot race: the write body is built from the
// FRESH part, and a part that already reached terminal state (or went
// young) is left untouched.
func (s *harnessZombieSweeper) settlePart(ctx context.Context, sessionID string, cand *zombieSweepPart, now time.Time, stats *zombieSweepStats) {
	fresh, ok, err := s.readPart(ctx, sessionID, cand.MessageID, cand.ID)
	if err != nil {
		log.Debug("zombie sweep: candidate re-read failed — part untouched (indeterminate)",
			zap.String("sessionID", sessionID), zap.String("partID", cand.ID), zap.Error(err))
		return
	}
	if !ok {
		// The part vanished (message trimmed/reverted) — nothing to
		// settle, not a failure.
		return
	}
	if fresh.State == nil || fresh.State.Status != "running" {
		stats.rereadConflicts++
		zombieSweepMetrics.parts.WithLabelValues("reread_conflict").Inc()
		return
	}
	if fresh.State.Time.Start <= 0 {
		// Belt fail-closed at the fresh re-read too: a start stamp that
		// vanished between the walk and this read (wire drift) cannot
		// prove age — never a candidate.
		stats.startMissing++
		zombieSweepMetrics.parts.WithLabelValues("start_missing").Inc()
		return
	}
	if now.Sub(time.UnixMilli(fresh.State.Time.Start)) < zombieSweepMinAge {
		stats.young++
		zombieSweepMetrics.parts.WithLabelValues("young").Inc()
		return
	}
	body, err := terminalPartBody(sessionID, fresh, now)
	if err != nil {
		log.Warn("zombie sweep: terminal body build failed — part untouched",
			zap.String("sessionID", sessionID), zap.String("partID", cand.ID), zap.Error(err))
		return
	}
	if err := s.client.PatchSessionPart(ctx, sessionID, fresh.MessageID, fresh.ID, body); err != nil {
		stats.patchFailed++
		zombieSweepMetrics.parts.WithLabelValues("patch_failed").Inc()
		log.Warn("zombie sweep: terminal write refused — part stays running (next sweep retries)",
			zap.String("sessionID", sessionID), zap.String("partID", fresh.ID), zap.Error(err))
		return
	}
	stats.settled++
	zombieSweepMetrics.parts.WithLabelValues("settled").Inc()
	log.Info("zombie sweep: settled stuck-running tool part",
		zap.String("sessionID", sessionID),
		zap.String("messageID", fresh.MessageID),
		zap.String("partID", fresh.ID),
		zap.String("tool", fresh.Tool),
	)
}

// sweepSessionV2 is sweepSession's 2.x arm: the walk pages
// GET /api/session/{id}/message (the {data, cursor} envelope — an
// empty cursor.next is the observable exhaustion signal; V1's
// X-Next-Cursor header is gone). The 2.x message row carries the parts
// under `content` (no parts array, no per-part messageID/sessionID —
// both derive from the row and the walk's session); the tool part's
// age witness is the PART-level time.created (the 2.x state object has
// no time — the portRoutes row). The candidate logic (the age belt,
// the start-missing belt, the write budget, the settle call) is the
// shared V1 code path over the mapped rows.
func (s *harnessZombieSweeper) sweepSessionV2(ctx context.Context, sessionID string, now time.Time, stats *zombieSweepStats) {
	stats.sessionsWalked++
	cursor := ""
	for page := 0; page < zombieSweepPageBudget; page++ {
		if ctx.Err() != nil {
			return
		}
		path := (&opencode.DialectV2{}).SessionMessagePath(sessionID) + "?limit=" + strconv.Itoa(zombieSweepPageSize)
		if cursor != "" {
			path += "&cursor=" + url.QueryEscape(cursor)
		}
		resp, err := s.client.doRequest(ctx, path)
		if err != nil {
			log.Debug("zombie sweep: session page fetch failed — session skipped (next sweep retries)",
				zap.String("sessionID", sessionID), zap.Error(err))
			return
		}
		if resp.StatusCode >= 400 {
			_ = resp.Body.Close()
			log.Debug("zombie sweep: session page fetch refused — session skipped",
				zap.String("sessionID", sessionID), zap.Int("status", resp.StatusCode))
			return
		}
		var doc struct {
			Data   []zombieSweepMessageV2 `json:"data"`
			Cursor struct {
				Next string `json:"next"`
			} `json:"cursor"`
		}
		decodeErr := decodeStrict(io.LimitReader(resp.Body, zombieSweepBodyCap), &doc)
		next := doc.Cursor.Next
		_ = resp.Body.Close()
		if decodeErr != nil {
			log.Warn("zombie sweep: session page decode failed — session skipped (next sweep retries)",
				zap.String("sessionID", sessionID), zap.Error(decodeErr))
			return
		}
		if len(doc.Data) == 0 {
			return
		}
		for mi := range doc.Data {
			parts := doc.Data[mi].parts(sessionID)
			for pi := range parts {
				p := &parts[pi]
				if p.Type != "tool" || p.State == nil || p.State.Status != "running" {
					continue
				}
				if p.ID == "" || p.MessageID == "" {
					continue // wire drift — unaddressable, leave to the read-time repair
				}
				if p.State.Time.Start <= 0 {
					// Belt fail-closed: a zero/missing created stamp cannot
					// PROVE age. Never a candidate; read-time repair owns it.
					stats.startMissing++
					zombieSweepMetrics.parts.WithLabelValues("start_missing").Inc()
					continue
				}
				if now.Sub(time.UnixMilli(p.State.Time.Start)) < zombieSweepMinAge {
					stats.young++
					zombieSweepMetrics.parts.WithLabelValues("young").Inc()
					continue
				}
				stats.candidates++
				if stats.settled+stats.patchFailed+stats.rereadConflicts >= zombieSweepWriteBudget {
					log.Warn("zombie sweep: write budget spent — sweep finishing early",
						zap.String("sessionID", sessionID))
					return
				}
				s.settlePart(ctx, sessionID, p, now, stats)
			}
		}
		if next == "" {
			return
		}
		cursor = next
	}
	log.Warn("zombie sweep: page budget exhausted — deep tail left to the read-time repair (bounded by design)",
		zap.String("sessionID", sessionID))
}

// zombieSweepMessageV2 is one GET /api/session/{id}/message row: the
// 2.x message carries its parts under `content`, and the tool part's
// timestamps live at the part level (time.created) — not in the state.
type zombieSweepMessageV2 struct {
	ID      string              `json:"id"`
	Content []zombieSweepPartV2 `json:"content"`
}

// zombieSweepPartV2 is one content item of a 2.x message row (only the
// tool arm is interesting to the sweep; text/reasoning rows map to
// inert parts the candidate filter skips).
type zombieSweepPartV2 struct {
	Type  string                `json:"type"`
	ID    string                `json:"id"`
	Tool  string                `json:"name"`
	State *zombieSweepToolState `json:"state"`
	Time  struct {
		Created int64 `json:"created"`
	} `json:"time"`
}

// parts maps the 2.x row into the sweep's shared V1-shaped part
// vocabulary: messageID derives from the row, sessionID from the walk.
func (m zombieSweepMessageV2) parts(sessionID string) []zombieSweepPart {
	out := make([]zombieSweepPart, 0, len(m.Content))
	for _, c := range m.Content {
		p := zombieSweepPart{
			Type:      c.Type,
			ID:        c.ID,
			SessionID: sessionID,
			MessageID: m.ID,
			Tool:      c.Tool,
		}
		if c.State != nil {
			state := *c.State
			// The 2.x age witness is the part-level time.created; map it
			// into the state's Time.Start so the shared age belt reads
			// ONE vocabulary.
			if state.Time.Start == 0 {
				state.Time.Start = c.Time.Created
			}
			p.State = &state
		}
		out = append(out, p)
	}
	return out
}

// readPart fetches one message by ID and returns the part by ID.
// Dual-stack (#2392 r1): the 2.x arm reads GET /api/session/{id}/
// message/{mid} (the {data} envelope, the part under content — the
// fresh-state re-read closes the stale-snapshot race on 2.x too); the
// V1 arm stays byte-identical.
func (s *harnessZombieSweeper) readPart(ctx context.Context, sessionID, messageID, partID string) (*zombieSweepPart, bool, error) {
	return s.readPartMatching(ctx, sessionID, messageID, func(p *zombieSweepPart) bool { return p.ID == partID })
}

// readToolPartByCall reads the tool part of one message by its CALL id
// (an ask's ToolRef carries the call id): V1 parts carry it as callID
// beside their own prt_ id; 2.x tool content is keyed by the call id.
func (s *harnessZombieSweeper) readToolPartByCall(ctx context.Context, sessionID, messageID, callID string) (*zombieSweepPart, bool, error) {
	return s.readPartMatching(ctx, sessionID, messageID, func(p *zombieSweepPart) bool { return p.CallID == callID || p.ID == callID })
}

func (s *harnessZombieSweeper) readPartMatching(ctx context.Context, sessionID, messageID string, match func(*zombieSweepPart) bool) (*zombieSweepPart, bool, error) {
	if s.client.serverGenerationV2() {
		return s.readPartV2(ctx, sessionID, messageID, match)
	}
	resp, err := s.client.doRequest(ctx, "/session/"+sessionID+"/message/"+messageID)
	if err != nil {
		return nil, false, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode >= 400 {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return nil, false, fmt.Errorf("GET /session/%s/message/%s returned %d: %s",
			sessionID, messageID, resp.StatusCode, string(b))
	}
	var msg zombieSweepMessage
	if err := decodeStrict(io.LimitReader(resp.Body, zombieSweepBodyCap), &msg); err != nil {
		return nil, false, fmt.Errorf("GET /session/%s/message/%s: decode: %w", sessionID, messageID, err)
	}
	for i := range msg.Parts {
		if match(&msg.Parts[i]) {
			return &msg.Parts[i], true, nil
		}
	}
	return nil, false, nil
}

// readPartV2 is readPart's 2.x arm: GET /api/session/{id}/message/{mid}
// answers {data: {id, content}} — the part is located in content and
// mapped through the row (messageID from the row, the age witness from
// the part-level time.created).
func (s *harnessZombieSweeper) readPartV2(ctx context.Context, sessionID, messageID string, match func(*zombieSweepPart) bool) (*zombieSweepPart, bool, error) {
	resp, err := s.client.doRequest(ctx, (&opencode.DialectV2{}).SessionMessagePath(sessionID)+"/"+messageID)
	if err != nil {
		return nil, false, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode >= 400 {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return nil, false, fmt.Errorf("GET /api/session/%s/message/%s returned %d: %s",
			sessionID, messageID, resp.StatusCode, string(b))
	}
	var doc struct {
		Data zombieSweepMessageV2 `json:"data"`
	}
	if err := decodeStrict(io.LimitReader(resp.Body, zombieSweepBodyCap), &doc); err != nil {
		return nil, false, fmt.Errorf("GET /api/session/%s/message/%s: decode: %w", sessionID, messageID, err)
	}
	parts := doc.Data.parts(sessionID)
	for i := range parts {
		if match(&parts[i]) {
			return &parts[i], true, nil
		}
	}
	return nil, false, nil
}

// terminalPartBody builds the PATCH body: the fresh part with the tool
// state closed as error/`ToolAbortReasonHarnessRestart` (the same
// reason the #1342 projection sweep and the adapter's read-time repair
// use — one vocabulary across the three repair surfaces). Input and
// metadata are preserved verbatim (partial output is honest history);
// the running state's title is dropped (not a member of the error
// state's wire schema). The path's sessionID is authoritative for the
// body envelope (never a drifted wire field).
func terminalPartBody(sessionID string, fresh *zombieSweepPart, now time.Time) ([]byte, error) {
	state := terminalToolState{
		Status:   "error",
		Input:    fresh.State.Input,
		Metadata: fresh.State.Metadata,
		Error:    session.ToolAbortReasonHarnessRestart,
	}
	state.Time.Start = fresh.State.Time.Start
	state.Time.End = now.UnixMilli()
	if len(state.Input) == 0 {
		state.Input = json.RawMessage("{}")
	}
	part := zombiePartPatch{
		ID:        fresh.ID,
		SessionID: sessionID,
		MessageID: fresh.MessageID,
		Type:      fresh.Type,
		CallID:    fresh.CallID,
		Tool:      fresh.Tool,
		State:     state,
	}
	return json.Marshal(part)
}

// unixMilli converts an epoch-milliseconds stamp (the opencode wire
// time vocabulary) to a time.Time. Zero/missing stamps decode to the
// ZERO time — whose Sub reads as ~2.56M hours old, i.e. AGED, the
// opposite of young. The sweep's belt sites therefore gate on
// start > 0 before converting (start_missing, never a candidate);
// the audit-side counters keep this raw reading (a read, not a write).
func unixMilli(ms int64) time.Time {
	if ms <= 0 {
		return time.Time{}
	}
	return time.UnixMilli(ms)
}

// zombieSweepMessage is the minimal decode of one transcript item
// (the presence recount's discipline: decode only the fields the walk
// needs, never the full payload). The single-message endpoint shares
// the envelope shape.
type zombieSweepMessage struct {
	Parts []zombieSweepPart `json:"parts"`
}

// zombieSweepPart is the minimal decode of one part.
type zombieSweepPart struct {
	Type      string                `json:"type"`
	ID        string                `json:"id"`
	SessionID string                `json:"sessionID"`
	MessageID string                `json:"messageID"`
	CallID    string                `json:"callID"`
	Tool      string                `json:"tool"`
	State     *zombieSweepToolState `json:"state"`
}

// zombieSweepToolState is the minimal decode of a tool part's state.
type zombieSweepToolState struct {
	Status   string          `json:"status"`
	Input    json.RawMessage `json:"input"`
	Metadata json.RawMessage `json:"metadata"`
	Time     struct {
		Start int64 `json:"start"`
		End   int64 `json:"end"`
	} `json:"time"`
}

// zombiePartPatch is the PATCH /part write body (the harness's Part
// wire schema — required envelope fields carried from the fresh read).
type zombiePartPatch struct {
	ID        string            `json:"id"`
	SessionID string            `json:"sessionID"`
	MessageID string            `json:"messageID"`
	Type      string            `json:"type"`
	CallID    string            `json:"callID,omitempty"`
	Tool      string            `json:"tool,omitempty"`
	State     terminalToolState `json:"state"`
}

// terminalToolState is the error-state member of the tool state union.
type terminalToolState struct {
	Status   string          `json:"status"`
	Input    json.RawMessage `json:"input"`
	Metadata json.RawMessage `json:"metadata,omitempty"`
	Error    string          `json:"error"`
	Time     struct {
		Start int64 `json:"start"`
		End   int64 `json:"end"`
	} `json:"time"`
}
