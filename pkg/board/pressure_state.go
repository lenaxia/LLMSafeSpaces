// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package board

// pressure_state.go — the board-level backpressure state (2026-12-27,
// owner ask "we need a way to indicate back pressure").
//
// The incident: three actively working stories were wedge-failed during
// sustained 100% CPU / 98% memory pressure while twelve ready stories sat
// unclaimed — and nothing anywhere said so. The memory guard already
// computed the answer (decorateTask's waiting_on=memory_guard note), but
// only a caller reading ONE task could see it.
//
// ONE SOURCE OF TRUTH. The raw verdict is the spawn-admission guard
// itself (rawAdmissionDeferred — the #1747 pressure latch, the #2265
// memory floor, and the CRD stale-sample backstop: the exact consult
// every claim-mint site runs; no thresholds are duplicated here — the
// value hysteresis lives reporter-side in agentd). This file adds only
// TIME debounce over that verdict, per workspace:
//
//   - start: the raw verdict must hold continuously for StartDwell
//     (default 60s — two or three 30s samples) before the state goes
//     active; a single-sample blip never announces.
//   - clear: the raw verdict must stay open continuously for ClearDwell
//     (default 2m) AND the episode must have lasted MinActive (default
//     5m) before the state clears — a pod oscillating on a boundary
//     produces ONE started/cleared pair, not a flap per sample.
//
// The debounced state is what every surface renders (board_health's
// backpressure line, the project read's pressure field, the UI banner),
// what the backpressure_started / backpressure_cleared board events
// announce, and what the liveness ladder honors (pressure_hold.go): a
// worker starved by its own pod is never read as a wedge.
//
// While the debounced state is active admission also stays deferred
// (admissionDeferred folds it in): the banner's "claims are gated" is
// true for the whole episode, including the clear dwell, and the TLA+
// model's NoMintUnderPressure invariant is a refinement of production.
//
// State is process-local, like the pressure samples it derives from
// (s.pressure): an API restart forgets both, and the next samples
// rebuild them (silence heals — the failure direction is always open).

import (
	"context"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
)

// Board event actions for the debounced transitions (item_kind project,
// one row per affected project — the subscribe_board wake vocabulary
// carries the same names: SubEventBackpressureStarted/Cleared).
const (
	ActionBackpressureStarted = "backpressure_started"
	ActionBackpressureCleared = "backpressure_cleared"
)

// PressureGated names what an active backpressure state gates — the
// banner's "what is gated" line, one wording on every surface.
const PressureGated = "new claim mints into this workspace (story claims, re-claims, reviewer spawns) are deferred — ready stories stay ready, attempts unchanged; in-flight leases are held, not aged"

// Debounce defaults (EngineConfig knobs; <=0 clamps to these at use).
const (
	defaultPressureStartDwell = 60 * time.Second
	defaultPressureClearDwell = 2 * time.Minute
	defaultPressureMinActive  = 5 * time.Minute
	// defaultPressureHoldMax bounds ONE episode's lease hold
	// (pressure_hold.go): past it the ladder ages the lease normally
	// again even if the pressure persists — a pod pinned at its limit
	// for half a day must not hold a genuinely dead worker's claim
	// forever.
	defaultPressureHoldMax = 6 * time.Hour
	// pressureHistoryRetain bounds the closed-episode history the
	// progress-clock credit reads (older than the longest plausible
	// progress window — the credit's own question never looks back
	// further than a claim's age).
	pressureHistoryRetain = 24 * time.Hour
	// pressureTrackIdle drops a workspace's tracker entry once it is
	// inactive and its last observation is this old (the reporter went
	// away with the pod).
	pressureTrackIdle = time.Hour
)

func (c EngineConfig) pressureStartDwellOrDefault() time.Duration {
	if c.PressureStartDwell <= 0 {
		return defaultPressureStartDwell
	}
	return c.PressureStartDwell
}

func (c EngineConfig) pressureClearDwellOrDefault() time.Duration {
	if c.PressureClearDwell <= 0 {
		return defaultPressureClearDwell
	}
	return c.PressureClearDwell
}

func (c EngineConfig) pressureMinActiveOrDefault() time.Duration {
	if c.PressureMinActive <= 0 {
		return defaultPressureMinActive
	}
	return c.PressureMinActive
}

func (c EngineConfig) pressureHoldMaxOrDefault() time.Duration {
	if c.PressureHoldMax <= 0 {
		return defaultPressureHoldMax
	}
	return c.PressureHoldMax
}

// --- metrics ------------------------------------------------------------------

const (
	// BackpressureActiveMetricName — workspaces whose debounced
	// backpressure state is active right now.
	BackpressureActiveMetricName = "board_backpressure_active_workspaces"
	// BackpressureTransitionsMetricName — debounced transitions by
	// direction (started|cleared).
	BackpressureTransitionsMetricName = "board_backpressure_transitions_total"
	// BackpressureProgressCreditsMetricName — heartbeat-lapse verdicts
	// reversed by the pressured-time credit.
	BackpressureProgressCreditsMetricName = "board_backpressure_progress_credits_total"
	// PressureMemoryBlindSamplesMetricName — samples whose reporter
	// could not read the workspace's memory (the fail-loud state).
	PressureMemoryBlindSamplesMetricName = "board_pressure_memory_source_unavailable_samples_total"
)

var (
	backpressureActive = promauto.NewGauge(prometheus.GaugeOpts{
		Name: BackpressureActiveMetricName,
		Help: "Workspaces under DEBOUNCED board backpressure (the spawn-admission guard deferring continuously past the start dwell): claim mints into them are deferred and their in-flight leases are held, not aged.",
	})
	backpressureTransitions = promauto.NewCounterVec(prometheus.CounterOpts{
		Name: BackpressureTransitionsMetricName,
		Help: "Debounced board backpressure transitions by direction (started|cleared). A climbing pair rate is a pod oscillating past the dwell bounds; one pair per episode is the healthy shape.",
	}, []string{"transition"})
	pressureMemoryBlindSamples = promauto.NewCounter(prometheus.CounterOpts{
		Name: PressureMemoryBlindSamplesMetricName,
		Help: "Resource-pressure samples received with mem_source_unavailable (agentd cannot read the workspace's memory — sidecar: the supervisor's control socket; single-container: cgroup v2/meminfo). Each such sample DEFERS claim admission into the workspace (fail loud, never 'no pressure'); a sustained rate is a blind reporter, not a busy pod.",
	})
	backpressureProgressCredits = promauto.NewCounter(prometheus.CounterOpts{
		Name: BackpressureProgressCreditsMetricName,
		Help: "Lease-due victims whose heartbeat-lapse verdict was REVERSED by the backpressure progress-clock freeze (pressure_hold.go): the progress clock was stale past HeartbeatLapseThreshold on wall time but not once the pressured interval is excluded — starvation not read as silence.",
	})
)

// --- the wire shape -------------------------------------------------------------

// BoardPressure is the board-level pressure state for one workspace —
// the ONE shape board_health, board_list (the project row), the UI
// banner, and the transition events all carry.
type BoardPressure struct {
	WorkspaceID string `json:"workspace_id"`
	// Active is the DEBOUNCED state (start/clear dwell over the guard).
	Active bool `json:"active"`
	// Since is the episode's start — the moment the guard began
	// deferring continuously (nil when inactive).
	Since *time.Time `json:"since,omitempty"`
	// Deferring is the guard's INSTANTANEOUS verdict (the raw input the
	// debounce runs over): true with Active=false is the start dwell;
	// false with Active=true is the clear dwell.
	Deferring bool `json:"deferring"`
	// Recovering is the memory guard's hysteresis band: available is
	// back above the floor but below the release mark.
	Recovering bool `json:"recovering,omitempty"`
	// MemorySourceUnavailable is the reporter's fail-loud state: agentd
	// cannot read the workspace's memory, so admission defers
	// conservatively (2026-12-28 sidecar cgroup fix).
	MemorySourceUnavailable bool `json:"memory_source_unavailable,omitempty"`
	// CPU / Memory / Disk are the pod's utilization fractions (0..1)
	// from the latest sample (nil when no fresh sample).
	CPU    *float64 `json:"cpu,omitempty"`
	Memory *float64 `json:"memory,omitempty"`
	Disk   *float64 `json:"disk,omitempty"`
	// Available / Floor / ReopenAbove / Limit are the memory guard's
	// byte figures (available counts reclaimable page cache; shmem stays
	// used — agentd's boardMemoryAvailable).
	Available   *uint64 `json:"available,omitempty"`
	Floor       *uint64 `json:"floor,omitempty"`
	ReopenAbove *uint64 `json:"reopen_above,omitempty"`
	Limit       *uint64 `json:"limit,omitempty"`
	// Reasons are the guard's own reason lines (the Summary + the
	// SpawnAdmissionReason — the same strings the mint site logs).
	Reasons []string `json:"reasons"`
	// Gated says what the active state gates (PressureGated).
	Gated string `json:"gated,omitempty"`
	// SampledAt is the latest pressure sample's receipt time.
	SampledAt *time.Time `json:"sampled_at,omitempty"`
	// DeferringSince is when the pressure gate began deferring claim
	// mints continuously (the episode's start while active; the raw
	// verdict's start inside the start dwell). Nil when the gate is open.
	DeferringSince *time.Time `json:"deferring_since,omitempty"`
	// ReopenWhen states the reopen threshold per deferring dimension
	// ("disk below 85% (now 96%)") — what must become true for claim
	// admission to reopen (2027-01-02: say what to do).
	ReopenWhen []string `json:"reopen_when,omitempty"`
	// TopConsumers are the top space consumers on the workspace volume
	// (agentd-measured while disk is at/above its exit mark; bounded to
	// PressureTopConsumersMax). TopConsumersPartial: the walk hit its
	// budget (sizes are lower bounds); TopConsumersAt: measured when.
	TopConsumers        []DiskConsumer `json:"top_consumers,omitempty"`
	TopConsumersPartial bool           `json:"top_consumers_partial,omitempty"`
	TopConsumersAt      *time.Time     `json:"top_consumers_at,omitempty"`
}

// Summary renders the one-line human form (event detail, logs).
func (b BoardPressure) Summary() string {
	state := "clear"
	if b.Active {
		state = "active"
		if b.Since != nil {
			state += " since " + b.Since.UTC().Format(time.RFC3339)
		}
	}
	if len(b.Reasons) == 0 {
		return "backpressure " + state
	}
	return "backpressure " + state + ": " + strings.Join(b.Reasons, "; ")
}

// sampleAdmissionVerdict is the guard's verdict over ONE fresh sample —
// the predicate admissionDeferred applies (factored so the state and
// the mint sites can never disagree): the #1747 pressure latch OR the
// memory floor. reason is the mint site's log string; reasons is the
// itemized list the state renders.
func sampleAdmissionVerdict(sample *PressureSample) (deferred bool, reason string, reasons []string) {
	if sample == nil {
		return false, "", nil
	}
	if sample.Pressured() {
		reasons = append(reasons, sample.Summary())
	}
	if sample.MemoryDeferred() {
		reasons = append(reasons, sample.SpawnAdmissionReason())
	}
	switch {
	case sample.Pressured():
		return true, "pod under resource pressure (" + sample.Summary() + ")", reasons
	case sample.MemoryDeferred():
		// SpawnDefer (below the floor) OR the blind source (2026-12-28:
		// mem_source_unavailable defers — never read as open).
		return true, sample.SpawnAdmissionReason(), reasons
	}
	return false, "", nil
}

// --- the debouncer (pure; the clock is the caller's) ----------------------------

type pressureInterval struct{ from, to time.Time }

type pressureEntry struct {
	raw      bool      // the last observed guard verdict
	rawSince time.Time // when raw last changed
	lastSeen time.Time // the last observation
	active   bool
	since    time.Time // the active episode's start (rawSince at the start)
	reasons  []string  // the latest deferring observation's reasons
	history  []pressureInterval
	// activatedAt is when the current episode went ACTIVE (the started
	// notice's moment — the continuing notices' cadence anchor);
	// noticeRepeats is the last continuing notice's index (pressure_
	// notice.go: one notice per repeat window, never one per sweep).
	activatedAt   time.Time
	noticeRepeats int
}

// pressureTracker holds the per-workspace debounced state.
type pressureTracker struct {
	mu sync.Mutex
	ws map[string]*pressureEntry
}

func newPressureTracker() *pressureTracker {
	return &pressureTracker{ws: map[string]*pressureEntry{}}
}

// pressureDebounce is the dwell triple one observation applies.
type pressureDebounce struct {
	startDwell, clearDwell, minActive time.Duration
}

func (c EngineConfig) pressureDebounce() pressureDebounce {
	return pressureDebounce{
		startDwell: c.pressureStartDwellOrDefault(),
		clearDwell: c.pressureClearDwellOrDefault(),
		minActive:  c.pressureMinActiveOrDefault(),
	}
}

// pressureTransition is one debounced edge (the event + metric input).
type pressureTransition struct {
	workspaceID string
	started     bool // true = started, false = cleared
	since       time.Time
	at          time.Time
	reasons     []string
}

func (t pressureTransition) action() string {
	if t.started {
		return ActionBackpressureStarted
	}
	return ActionBackpressureCleared
}

// observe folds one guard verdict into the workspace's debounced state
// and returns the transition it caused (nil = none).
func (t *pressureTracker) observe(ws string, raw bool, reasons []string, now time.Time, d pressureDebounce) *pressureTransition {
	if ws == "" {
		return nil
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	e := t.ws[ws]
	if e == nil {
		if !raw {
			return nil // nothing to track: a clean pod with no history
		}
		e = &pressureEntry{rawSince: now}
		t.ws[ws] = e
	}
	if raw != e.raw {
		e.raw = raw
		e.rawSince = now
	}
	e.lastSeen = now
	if raw && len(reasons) > 0 {
		e.reasons = append([]string(nil), reasons...)
	}
	switch {
	case !e.active && raw && now.Sub(e.rawSince) >= d.startDwell:
		e.active = true
		e.since = e.rawSince
		e.activatedAt = now
		e.noticeRepeats = 0
		return &pressureTransition{workspaceID: ws, started: true, since: e.since, at: now, reasons: e.reasons}
	case e.active && !raw && now.Sub(e.rawSince) >= d.clearDwell && now.Sub(e.since) >= d.minActive:
		e.active = false
		e.history = append(e.history, pressureInterval{from: e.since, to: now})
		t.pruneLocked(e, now)
		tr := &pressureTransition{workspaceID: ws, started: false, since: e.since, at: now, reasons: e.reasons}
		e.reasons = nil
		return tr
	}
	return nil
}

func (t *pressureTracker) pruneLocked(e *pressureEntry, now time.Time) {
	keep := e.history[:0]
	for _, iv := range e.history {
		if now.Sub(iv.to) <= pressureHistoryRetain {
			keep = append(keep, iv)
		}
	}
	e.history = keep
}

// snapshot is one workspace's debounced read.
type pressureSnapshot struct {
	tracked  bool
	active   bool
	raw      bool
	since    time.Time
	rawSince time.Time
	lastSeen time.Time
	reasons  []string
}

// gateSince is when the pressure gate began deferring continuously:
// the episode's start while active (the clear dwell still gates), else
// the raw verdict's start while the guard defers inside the start dwell.
func (p pressureSnapshot) gateSince() (time.Time, bool) {
	switch {
	case p.active:
		return p.since, true
	case p.raw:
		return p.rawSince, true
	}
	return time.Time{}, false
}

func (t *pressureTracker) snapshot(ws string) pressureSnapshot {
	t.mu.Lock()
	defer t.mu.Unlock()
	e := t.ws[ws]
	if e == nil {
		return pressureSnapshot{}
	}
	return pressureSnapshot{tracked: true, active: e.active, raw: e.raw, since: e.since, rawSince: e.rawSince,
		lastSeen: e.lastSeen, reasons: append([]string(nil), e.reasons...)}
}

// workspaces lists the tracked workspaces (the sweep's re-evaluation
// set), dropping idle inactive entries whose history aged out.
func (t *pressureTracker) workspaces(now time.Time) []string {
	t.mu.Lock()
	defer t.mu.Unlock()
	out := make([]string, 0, len(t.ws))
	for ws, e := range t.ws {
		t.pruneLocked(e, now)
		if !e.active && !e.raw && now.Sub(e.lastSeen) > pressureTrackIdle && len(e.history) == 0 {
			delete(t.ws, ws)
			continue
		}
		out = append(out, ws)
	}
	sort.Strings(out)
	return out
}

// activeCount is the gauge's input.
func (t *pressureTracker) activeCount() int {
	t.mu.Lock()
	defer t.mu.Unlock()
	n := 0
	for _, e := range t.ws {
		if e.active {
			n++
		}
	}
	return n
}

// credit is the pressured time inside [from, to] for one workspace:
// every closed episode's overlap plus the open episode's. The progress
// clock's freeze (pressure_hold.go) subtracts it from the clock's age.
func (t *pressureTracker) credit(ws string, from, to time.Time) time.Duration {
	if !to.After(from) {
		return 0
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	e := t.ws[ws]
	if e == nil {
		return 0
	}
	var total time.Duration
	add := func(a, b time.Time) {
		if a.Before(from) {
			a = from
		}
		if b.After(to) {
			b = to
		}
		if b.After(a) {
			total += b.Sub(a)
		}
	}
	for _, iv := range e.history {
		add(iv.from, iv.to)
	}
	if e.active {
		add(e.since, to)
	}
	return total
}

// --- the Service surface -----------------------------------------------------

// PressureHub is the process's ONE pressure state: the pods' latest
// samples and the debounced tracker over them. app.go builds one and
// hands it to both the API Service and the reconciler's Service
// (WithPressureHub) — the push lands on one, the sweep runs on the
// other, and both must read the same answer.
type PressureHub struct {
	mu      sync.RWMutex
	samples map[string]PressureSample
	track   *pressureTracker
	// gauged is the workspace label set the gate-deferring gauge
	// currently carries (pressure_notice.go) — pruned when a workspace
	// leaves the tracker so a stale series never outlives its episode.
	gaugeMu sync.Mutex
	gauged  map[string]bool
}

// NewPressureHub builds an empty hub.
func NewPressureHub() *PressureHub {
	return &PressureHub{samples: map[string]PressureSample{}, track: newPressureTracker(), gauged: map[string]bool{}}
}

// WithPressureHub shares one pressure hub across Services (the API
// Service and the reconciler's). Absent, each Service owns its own.
func WithPressureHub(h *PressureHub) Option {
	return func(s *Service) {
		if h != nil {
			s.pressureHubRef = h
		}
	}
}

// pressureHub returns the service's hub (lazily built for Services
// constructed without one — tests, single-instance wirings).
func (s *Service) pressureHub() *PressureHub {
	s.pressureHubOnce.Do(func() {
		if s.pressureHubRef == nil {
			s.pressureHubRef = NewPressureHub()
		}
	})
	return s.pressureHubRef
}

// pressureState returns the hub's debounced tracker.
func (s *Service) pressureState() *pressureTracker {
	return s.pressureHub().track
}

// setPressureSampleForTest installs a sample verbatim (At preserved) —
// the hermetic tests' seam (the production writer stamps At itself).
func (s *Service) setPressureSampleForTest(workspaceID string, sample PressureSample) {
	h := s.pressureHub()
	h.mu.Lock()
	h.samples[workspaceID] = sample
	h.mu.Unlock()
}

// rawAdmissionDeferred is the spawn-admission guard's instantaneous
// verdict — the live sample (the #1747 latch, the memory floor), else
// the CRD stale-sample backstop. admissionDeferred (the mint sites'
// gate) is this OR the debounced state.
func (s *Service) rawAdmissionDeferred(ctx context.Context, workspaceID string) (bool, string, []string) {
	sample := s.ActivePressure(workspaceID)
	if sample == nil {
		deferred, reason := s.crdMemoryDeferred(ctx, workspaceID)
		if deferred {
			return true, reason, []string{reason}
		}
		return false, "", nil
	}
	return sampleAdmissionVerdict(sample)
}

// observePressure folds one guard verdict for a workspace into the
// debounced state at now, and fires the transition's effects (metric,
// log, events) when it caused one.
func (s *Service) observePressure(ctx context.Context, workspaceID string, raw bool, reasons []string, now time.Time) {
	tr := s.pressureState().observe(workspaceID, raw, reasons, now, s.cfg.pressureDebounce())
	s.setGateDeferringGauge(workspaceID, now)
	if tr == nil {
		return
	}
	s.firePressureTransition(ctx, *tr)
}

// SweepPressure re-evaluates every tracked workspace's guard verdict
// (the reconciler's cadence — a stale sample reads open, so a reporter
// that went silent still CLEARS: silence heals). Exported for the
// reconciler and the tests.
func (s *Service) SweepPressure(ctx context.Context) {
	s.sweepPressureAt(ctx, time.Now())
}

func (s *Service) sweepPressureAt(ctx context.Context, now time.Time) {
	tracker := s.pressureState()
	tracked := tracker.workspaces(now)
	for _, ws := range tracked {
		raw, _, reasons := s.rawAdmissionDeferred(ctx, ws)
		s.observePressure(ctx, ws, raw, reasons, now)
		s.maybeContinuingNotice(ctx, ws, now)
	}
	s.pruneGateDeferringGauge(tracked)
	backpressureActive.Set(float64(tracker.activeCount()))
}

// pressureActive is the debounced state's predicate (admission, the
// ladder's hold).
func (s *Service) pressureActive(workspaceID string) (bool, time.Time) {
	if workspaceID == "" {
		return false, time.Time{}
	}
	snap := s.pressureState().snapshot(workspaceID)
	return snap.active, snap.since
}

// BoardPressureFor renders the workspace's board pressure state: the
// debounced state + the latest sample's numbers. Nil when the workspace
// has neither a live sample nor a tracked episode (nothing to say —
// the omitempty discipline keeps unpressured reads byte-identical).
// Pure in-memory: never a DB or CRD consult on the read path.
func (s *Service) BoardPressureFor(workspaceID string) *BoardPressure {
	if workspaceID == "" {
		return nil
	}
	snap := s.pressureState().snapshot(workspaceID)
	sample := s.ActivePressure(workspaceID)
	if sample == nil && !snap.tracked {
		return nil
	}
	out := &BoardPressure{WorkspaceID: workspaceID, Active: snap.active, Reasons: []string{}}
	if snap.active {
		since := snap.since
		out.Since = &since
		out.Gated = PressureGated
	}
	if sample != nil {
		deferred, _, reasons := sampleAdmissionVerdict(sample)
		out.Deferring = deferred
		if deferred {
			out.Reasons = reasons
		}
		out.Recovering = sample.SpawnRecovering()
		out.MemorySourceUnavailable = sample.MemoryBlind()
		cpu, mem, disk := sample.CPURate, sample.MemRate, sample.DiskRate
		out.CPU, out.Memory, out.Disk = &cpu, &mem, &disk
		if sample.MemLimitBytes > 0 {
			avail, floor, limit := sample.MemAvailBytes, sample.MemFloorBytes, sample.MemLimitBytes
			out.Available, out.Floor, out.Limit = &avail, &floor, &limit
			if sample.MemReopenBytes > 0 {
				reopen := sample.MemReopenBytes
				out.ReopenAbove = &reopen
			}
		}
		at := sample.At
		out.SampledAt = &at
		if deferred {
			out.ReopenWhen = pressureReopenWhen(sample)
		}
		if len(sample.DiskTopConsumers) > 0 {
			out.TopConsumers = clampTopConsumers(sample.DiskTopConsumers)
			out.TopConsumersPartial = sample.DiskTopPartial
			out.TopConsumersAt = sample.DiskTopAt
		}
	} else {
		// No fresh sample: the tracker's last word (the CRD backstop's
		// verdict, or the stale reporter's last reasons).
		out.Deferring = snap.raw
		if snap.raw || snap.active {
			out.Reasons = snap.reasons
		}
	}
	if out.Reasons == nil {
		out.Reasons = []string{}
	}
	if gs, ok := snap.gateSince(); ok {
		out.DeferringSince = &gs
	}
	return out
}

// firePressureTransition is one debounced edge's effects: the metric,
// one never-silent log line, and one board event per affected project
// (every non-archived project targeting the workspace) — delivered to
// subscribe_board project watchers by the subscription matcher.
// Best-effort and DETACHED from the caller's ctx (the push handler's
// request may end first): an event-write failure warns; the state and
// the metric already moved.
func (s *Service) firePressureTransition(ctx context.Context, tr pressureTransition) {
	if tr.started {
		backpressureTransitions.WithLabelValues("started").Inc()
	} else {
		backpressureTransitions.WithLabelValues("cleared").Inc()
	}
	backpressureActive.Set(float64(s.pressureState().activeCount()))
	state := s.BoardPressureFor(tr.workspaceID)
	if state == nil {
		state = &BoardPressure{WorkspaceID: tr.workspaceID, Reasons: []string{}}
	}
	if len(state.Reasons) == 0 && len(tr.reasons) > 0 {
		state.Reasons = append([]string(nil), tr.reasons...)
	}
	dur := tr.at.Sub(tr.since).Round(time.Second)
	var detail string
	if tr.started {
		detail = fmt.Sprintf("backpressure started on workspace %s (since %s): %s — %s",
			tr.workspaceID, tr.since.UTC().Format(time.RFC3339), strings.Join(state.Reasons, "; "), PressureGated)
	} else {
		detail = fmt.Sprintf("backpressure cleared on workspace %s after %s (since %s) — claim admission reopened; lease aging resumed",
			tr.workspaceID, dur, tr.since.UTC().Format(time.RFC3339))
	}
	slog.WarnContext(ctx, "board: "+detail, "workspace_id", tr.workspaceID, "transition", tr.action())
	// 2027-01-02: the manager-lane notice (pressure_notice.go) — the
	// per-project rows below stay the audit/project-read record; the
	// notice is what reaches the workspace's manager/orchestrator.
	if tr.started {
		s.emitPressureNotice(ctx, pressureNotice{workspaceID: tr.workspaceID, phase: PressureNoticeStarted,
			since: tr.since, at: tr.at, state: state})
	} else {
		s.emitPressureNotice(ctx, pressureNotice{workspaceID: tr.workspaceID, phase: PressureNoticeLifted,
			since: tr.since, at: tr.at, state: state})
	}

	if s.store == nil || s.store.pool == nil {
		return
	}
	actx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	rows, err := s.store.pool.Query(actx,
		`SELECT id::text FROM projects WHERE target_workspace_id=$1::uuid AND status <> 'archived' ORDER BY created_at`,
		tr.workspaceID)
	if err != nil {
		slog.WarnContext(actx, "board: backpressure event project scan failed (event dropped; state and metric moved)",
			"workspace_id", tr.workspaceID, "error", err.Error())
		return
	}
	var projects []string
	for rows.Next() {
		var id string
		if rows.Scan(&id) == nil {
			projects = append(projects, id)
		}
	}
	rows.Close()
	if len(projects) == 0 {
		return
	}
	payload := map[string]any{
		"workspace_id": tr.workspaceID,
		"active":       tr.started,
		"since":        tr.since.UTC().Format(time.RFC3339Nano),
		"reasons":      state.Reasons,
		"detail":       detail,
		"pressure":     state,
	}
	if tr.started {
		payload["gated"] = PressureGated
	} else {
		payload["cleared_at"] = tr.at.UTC().Format(time.RFC3339Nano)
		payload["duration_seconds"] = int64(dur.Seconds())
	}
	tx, err := s.store.pool.Begin(actx)
	if err != nil {
		slog.WarnContext(actx, "board: backpressure event begin failed", "workspace_id", tr.workspaceID, "error", err.Error())
		return
	}
	defer func() { _ = tx.Rollback(actx) }() //nolint:errcheck // best-effort: rollback only when the commit did not land
	sys := Actor{Kind: ActorSystem, Surface: "engine"}
	var pending []Event
	for _, pid := range projects {
		// Deterministic per (workspace, episode, direction, project): a
		// replica racing the same edge converges on ON CONFLICT.
		id := fmt.Sprintf("%s:%s:%d:%s", tr.action(), tr.workspaceID, tr.since.UnixNano(), pid)
		payload["project_id"] = pid
		evt, err := recordEventTx(actx, tx, pid, id, tr.action(), "project", pid, sys, payload)
		if err != nil {
			slog.WarnContext(actx, "board: backpressure event write failed", "workspace_id", tr.workspaceID,
				"project_id", pid, "error", err.Error())
			return
		}
		if evt.ID != "" {
			pending = append(pending, evt)
		}
	}
	if err := s.commitPublishing(actx, tx, pending...); err != nil {
		slog.WarnContext(actx, "board: backpressure event commit failed", "workspace_id", tr.workspaceID, "error", err.Error())
	}
}

// healthBackpressureOf folds per-workspace states into the health line
// (nil entries — nothing to say — are skipped; active rows sort first).
func healthBackpressureOf(states []*BoardPressure) *HealthBackpressure {
	out := &HealthBackpressure{Workspaces: []BoardPressure{}}
	for _, st := range states {
		if st == nil {
			continue
		}
		out.Workspaces = append(out.Workspaces, *st)
		if st.Active {
			out.Active = true
		}
	}
	sort.SliceStable(out.Workspaces, func(i, j int) bool {
		return out.Workspaces[i].Active && !out.Workspaces[j].Active
	})
	return out
}

// healthBackpressure renders the owner perimeter's line: one state per
// distinct target workspace the query names. A census failure renders
// an empty, inactive line with a warn (a lying active=false is the
// cost; the per-project reads still carry each project's state).
func (s *Service) healthBackpressure(ctx context.Context, h *Health, query string, arg any) {
	h.Backpressure = healthBackpressureOf(nil)
	h.Pressure = healthPressureOf(nil, time.Now())
	rows, err := s.q().Query(ctx, query, arg)
	if err != nil {
		slog.WarnContext(ctx, "board: backpressure health census failed (line rendered empty)", "error", err.Error())
		return
	}
	var states []*BoardPressure
	for rows.Next() {
		var ws string
		if rows.Scan(&ws) == nil {
			states = append(states, s.BoardPressureFor(ws))
		}
	}
	rows.Close()
	h.Backpressure = healthBackpressureOf(states)
	h.Pressure = healthPressureOf(states, time.Now())
}
