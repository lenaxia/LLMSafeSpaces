// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package board

// pressure_notice.go — the LOUD pressure gate (2027-01-02, cluster
// thread 149).
//
// The incident: workspace 091fa3f6's disk reached 96%. The pressure
// gate deferred EVERY claim mint into the workspace (story claims,
// re-claims, reviewer spawns) for ~5 hours while two VIP stories sat in
// backlog with free project slots. The debounced state was correct and
// the backpressure_started rows were written — but those rows wake only
// PROJECT-level subscribe_board edges, filterably, and the orchestrator
// watched its EPICS (the charter's "subscribe_board on each epic"), so
// the only place the gate showed was a field in a board_list response.
//
// What this file adds (the existing board-wake mechanism, no new
// channel):
//
//   - the pressure_notice event: ONE row per (workspace, episode,
//     phase[, repeat]) recorded under the workspace's anchor project
//     (the oldest non-archived project targeting it). The subscription
//     matcher delivers it to the workspace's MANAGER LANE — every
//     subscriber holding a project OR epic edge in any non-archived
//     project targeting the workspace — filter-immune, one wake per
//     subscriber (the outbox's {subscriber}:{eventID} key).
//   - phases: started (at the debounced start — within the start dwell
//     plus one sample of the gate beginning to defer), continuing (every
//     pressureNoticeRepeat while the episode lasts — at most one per
//     window, anchored on the activation so the gap is never shorter),
//     and lifted (at the debounced clear).
//   - the detail says what to do: the reasons, what is gated, the
//     reopen threshold, and the top space consumers on the workspace
//     volume (agentd measures them — disk_consumers.go).
//   - board_pressure_gate_deferring_seconds{workspace_id}: the gate's
//     continuous deferral age (the LLMSafeSpacesBoardPressureGate
//     Deferring alert fires past 10 minutes) and
//     board_pressure_notices_total{phase}.
//
// Process-local like the state it derives from: an API restart forgets
// the episode, and the next samples rebuild it (a fresh started notice
// — the failure direction is a repeat, never silence). Event ids are
// deterministic per episode, so a redelivery or a racing replica on the
// same episode converges on the board_events primary key.

import (
	"context"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
)

// ActionPressureNotice is the manager-lane pressure notice's action
// (item_kind project — the anchor project; the payload's phase names
// the edge).
const ActionPressureNotice = "pressure_notice"

// Pressure notice phases (the payload's "phase"; the wake vocabulary
// maps them onto backpressure_started / backpressure_continuing /
// backpressure_cleared).
const (
	PressureNoticeStarted    = "started"
	PressureNoticeContinuing = "continuing"
	PressureNoticeLifted     = "lifted"
)

// PressureTopConsumersMax bounds the top-consumers list on every
// surface (the sample is pod-reported — clamped engine-side too).
const PressureTopConsumersMax = 5

// pressureTopConsumerPathMax bounds one reported path.
const pressureTopConsumerPathMax = 256

// pressureNoticeRepeat is the continuing notice's cadence: at most one
// re-notice per window while the gate keeps deferring. Var for tests.
var pressureNoticeRepeat = 30 * time.Minute

// PressureNoticeRepeat reports the re-notice window (docs/pins).
func PressureNoticeRepeat() time.Duration { return pressureNoticeRepeat }

const (
	// PressureGateDeferringMetricName — the gate's continuous deferral
	// age per workspace (absent when the gate is open).
	PressureGateDeferringMetricName = "board_pressure_gate_deferring_seconds"
	// PressureNoticesMetricName — manager-lane notices emitted by phase.
	PressureNoticesMetricName = "board_pressure_notices_total"
)

var (
	pressureGateDeferring = promauto.NewGaugeVec(prometheus.GaugeOpts{
		Name: PressureGateDeferringMetricName,
		Help: "Seconds the board's workspace pressure gate has been deferring claim mints continuously (story claims, re-claims, reviewer spawns), per workspace. The series is absent while the gate is open. Alert: LLMSafeSpacesBoardPressureGateDeferring (> 10 min).",
	}, []string{"workspace_id"})
	pressureNotices = promauto.NewCounterVec(prometheus.CounterOpts{
		Name: PressureNoticesMetricName,
		Help: "Board pressure notices emitted to the workspace's manager lane, by phase (started|continuing|lifted). One started and one lifted per episode; continuing at most once per 30 min while it lasts.",
	}, []string{"phase"})
)

// pressureNotice is one manager-lane notice (pure data; the emitter
// records it).
type pressureNotice struct {
	workspaceID string
	phase       string
	since       time.Time // the episode's start (the gate began deferring)
	at          time.Time
	repeat      int // the continuing notice's index (1, 2, …)
	state       *BoardPressure
}

// eventID is deterministic per (workspace, episode, phase[, repeat]).
func (n pressureNotice) eventID() string {
	id := fmt.Sprintf("%s:%s:%s:%d", ActionPressureNotice, n.phase, n.workspaceID, n.since.UnixNano())
	if n.phase == PressureNoticeContinuing {
		id += fmt.Sprintf(":%d", n.repeat)
	}
	return id
}

// clampTopConsumers bounds and orders a pod-reported list: at most
// PressureTopConsumersMax entries, largest first, empty paths dropped,
// each path capped.
func clampTopConsumers(in []DiskConsumer) []DiskConsumer {
	if len(in) == 0 {
		return nil
	}
	out := make([]DiskConsumer, 0, len(in))
	for _, c := range in {
		if c.Path == "" {
			continue
		}
		if len(c.Path) > pressureTopConsumerPathMax {
			c.Path = c.Path[:pressureTopConsumerPathMax] + "…"
		}
		out = append(out, c)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Bytes > out[j].Bytes })
	if len(out) > PressureTopConsumersMax {
		out = out[:PressureTopConsumersMax]
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// pressureReopenWhen renders the reopen threshold for every deferring
// dimension of one sample — what must become true for the gate to open
// (the reporter's hysteresis exit marks; the memory guard's release
// mark). The debounced clear dwell follows the reopen.
func pressureReopenWhen(p *PressureSample) []string {
	if p == nil {
		return nil
	}
	var out []string
	dim := func(name string, rate, below float64) {
		if below > 0 {
			out = append(out, fmt.Sprintf("%s below %.0f%% (now %.0f%%)", name, below*100, rate*100))
			return
		}
		out = append(out, fmt.Sprintf("%s below the reporter's exit mark (now %.0f%%)", name, rate*100))
	}
	if p.Disk {
		dim("disk", p.DiskRate, p.DiskReopenBelow)
	}
	if p.CPU {
		dim("cpu", p.CPURate, p.CPUReopenBelow)
	}
	if p.Memory {
		dim("memory", p.MemRate, p.MemReopenBelow)
	}
	switch {
	case p.MemSourceUnavailable:
		out = append(out, "the memory source becomes readable again")
	case p.SpawnDefer && p.MemReopenBytes > 0:
		out = append(out, fmt.Sprintf("available memory above %s (now %s)", humanBytes(p.MemReopenBytes), humanBytes(p.MemAvailBytes)))
	case p.SpawnDefer:
		out = append(out, "available memory clears the spawn-admission hysteresis band (floor + 25% of limit)")
	}
	return out
}

// renderTopConsumers renders the list for the notice's prose.
func renderTopConsumers(cs []DiskConsumer, partial bool) string {
	if len(cs) == 0 {
		return ""
	}
	parts := make([]string, 0, len(cs))
	for _, c := range cs {
		parts = append(parts, fmt.Sprintf("%s %s", c.Path, humanBytes(c.Bytes)))
	}
	s := strings.Join(parts, ", ")
	if partial {
		s += " (partial walk — sizes are lower bounds)"
	}
	return s
}

// pressureNoticeDetail renders the notice's detail line (the wake's
// compose reads it verbatim — the manager learns the numbers, what is
// gated, the reopen threshold, and where the space went, without a
// board read).
func pressureNoticeDetail(n pressureNotice) string {
	st := n.state
	if st == nil {
		st = &BoardPressure{WorkspaceID: n.workspaceID, Reasons: []string{}}
	}
	since := n.since.UTC().Format(time.RFC3339)
	age := n.at.Sub(n.since).Round(time.Minute)
	var b strings.Builder
	switch n.phase {
	case PressureNoticeLifted:
		fmt.Fprintf(&b, "BOARD PRESSURE GATE LIFTED on workspace %s after %s (deferring since %s) — claim admission reopened; ready stories are claimed on the next drive.",
			n.workspaceID, age, since)
		return b.String()
	case PressureNoticeContinuing:
		fmt.Fprintf(&b, "BOARD PRESSURE GATE STILL DEFERRING on workspace %s for %s (since %s)", n.workspaceID, age, since)
	default:
		fmt.Fprintf(&b, "BOARD PRESSURE GATE DEFERRING on workspace %s since %s", n.workspaceID, since)
	}
	if len(st.Reasons) > 0 {
		b.WriteString(": " + strings.Join(st.Reasons, "; "))
	}
	b.WriteString(". Gated: " + PressureGated + ".")
	if len(st.ReopenWhen) > 0 {
		b.WriteString(" Reopens when: " + strings.Join(st.ReopenWhen, "; ") + ".")
	}
	if tc := renderTopConsumers(st.TopConsumers, st.TopConsumersPartial); tc != "" {
		b.WriteString(" Top space consumers on the workspace volume: " + tc + ".")
	}
	b.WriteString(" To act: relieve the named resource (free space under the listed paths for disk) — admission reopens by itself once it clears the threshold.")
	fmt.Fprintf(&b, " Re-notified every %s while it persists; a lift notice follows.", pressureNoticeRepeat)
	return b.String()
}

// pressureNoticePayload is the event row's payload.
func pressureNoticePayload(n pressureNotice, anchor string) map[string]any {
	st := n.state
	if st == nil {
		st = &BoardPressure{WorkspaceID: n.workspaceID, Reasons: []string{}}
	}
	p := map[string]any{
		"workspace_id":     n.workspaceID,
		"project_id":       anchor,
		"phase":            n.phase,
		"since":            n.since.UTC().Format(time.RFC3339Nano),
		"at":               n.at.UTC().Format(time.RFC3339Nano),
		"duration_seconds": int64(n.at.Sub(n.since).Seconds()),
		"reasons":          st.Reasons,
		"detail":           pressureNoticeDetail(n),
		"pressure":         st,
	}
	if n.phase != PressureNoticeLifted {
		p["gated"] = PressureGated
		p["reopen_when"] = st.ReopenWhen
		p["top_consumers"] = st.TopConsumers
		p["next_notice_within_seconds"] = int64(pressureNoticeRepeat.Seconds())
	}
	if n.phase == PressureNoticeContinuing {
		p["repeat"] = n.repeat
	}
	return p
}

// emitPressureNotice records one notice: the metric, one never-silent
// log line, then ONE board event under the workspace's anchor project
// (published post-commit — the subscription matcher resolves the
// manager lane). Best-effort and detached from the caller's ctx like
// the transition rows: a write failure warns; the metric moved.
func (s *Service) emitPressureNotice(ctx context.Context, n pressureNotice) {
	pressureNotices.WithLabelValues(n.phase).Inc()
	if s.pressureNoticeHook != nil {
		s.pressureNoticeHook(n)
	}
	detail := pressureNoticeDetail(n)
	slog.WarnContext(ctx, "board: "+detail, "workspace_id", n.workspaceID, "notice_phase", n.phase)
	if s.store == nil || s.store.pool == nil {
		return
	}
	actx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	var anchor string
	if err := s.store.pool.QueryRow(actx,
		`SELECT id::text FROM projects WHERE target_workspace_id=$1::uuid AND status <> 'archived'
		 ORDER BY created_at, id LIMIT 1`, n.workspaceID).Scan(&anchor); err != nil {
		// No project targets the workspace (nothing to wake), or the scan
		// failed — either way the log line above is the notice.
		slog.DebugContext(actx, "board: pressure notice has no anchor project (log line only)",
			"workspace_id", n.workspaceID, "error", err.Error())
		return
	}
	tx, err := s.store.pool.Begin(actx)
	if err != nil {
		slog.WarnContext(actx, "board: pressure notice begin failed", "workspace_id", n.workspaceID, "error", err.Error())
		return
	}
	defer func() { _ = tx.Rollback(actx) }() //nolint:errcheck // best-effort: rollback only when the commit did not land
	sys := Actor{Kind: ActorSystem, Surface: "engine"}
	evt, err := recordEventTx(actx, tx, anchor, n.eventID(), ActionPressureNotice, "project", anchor, sys, pressureNoticePayload(n, anchor))
	if err != nil {
		slog.WarnContext(actx, "board: pressure notice write failed", "workspace_id", n.workspaceID, "error", err.Error())
		return
	}
	var pending []Event
	if evt.ID != "" {
		pending = append(pending, evt)
	}
	if err := s.commitPublishing(actx, tx, pending...); err != nil {
		slog.WarnContext(actx, "board: pressure notice commit failed", "workspace_id", n.workspaceID, "error", err.Error())
	}
}

// dueContinuing reports whether the workspace's active episode owes a
// continuing notice at now: k = whole repeat windows since activation,
// due when k exceeds the last emitted index (marked here — one notice
// per window, and a long sweep gap collapses into ONE notice, never a
// burst).
func (t *pressureTracker) dueContinuing(ws string, now time.Time, every time.Duration) (int, time.Time, bool) {
	if every <= 0 {
		return 0, time.Time{}, false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	e := t.ws[ws]
	if e == nil || !e.active || e.activatedAt.IsZero() {
		return 0, time.Time{}, false
	}
	k := int(now.Sub(e.activatedAt) / every)
	if k <= e.noticeRepeats {
		return 0, time.Time{}, false
	}
	e.noticeRepeats = k
	return k, e.since, true
}

// maybeContinuingNotice emits the continuing notice when one is due.
func (s *Service) maybeContinuingNotice(ctx context.Context, ws string, now time.Time) {
	k, since, ok := s.pressureState().dueContinuing(ws, now, pressureNoticeRepeat)
	if !ok {
		return
	}
	s.emitPressureNotice(ctx, pressureNotice{workspaceID: ws, phase: PressureNoticeContinuing,
		since: since, at: now, repeat: k, state: s.BoardPressureFor(ws)})
}

// setGateDeferringGauge publishes the gate's continuous deferral age
// for one workspace (deleting the series when the gate is open).
func (s *Service) setGateDeferringGauge(ws string, now time.Time) {
	if ws == "" {
		return
	}
	h := s.pressureHub()
	gs, ok := s.pressureState().snapshot(ws).gateSince()
	h.gaugeMu.Lock()
	defer h.gaugeMu.Unlock()
	if !ok {
		if h.gauged[ws] {
			pressureGateDeferring.DeleteLabelValues(ws)
			delete(h.gauged, ws)
		}
		return
	}
	age := now.Sub(gs).Seconds()
	if age < 0 {
		age = 0
	}
	pressureGateDeferring.WithLabelValues(ws).Set(age)
	h.gauged[ws] = true
}

// pruneGateDeferringGauge drops series for workspaces the tracker no
// longer holds.
func (s *Service) pruneGateDeferringGauge(tracked []string) {
	keep := make(map[string]bool, len(tracked))
	for _, ws := range tracked {
		keep[ws] = true
	}
	h := s.pressureHub()
	h.gaugeMu.Lock()
	defer h.gaugeMu.Unlock()
	for ws := range h.gauged {
		if !keep[ws] {
			pressureGateDeferring.DeleteLabelValues(ws)
			delete(h.gauged, ws)
		}
	}
}

// healthPressureOf renders board_health's top-level pressure block
// from the perimeter's per-workspace states: the headline is the
// longest-deferring gated workspace (else the first with something to
// say); every gated workspace is listed.
func healthPressureOf(states []*BoardPressure, now time.Time) *HealthPressure {
	out := &HealthPressure{Reasons: []string{}, DeferringWorkspaces: []string{}}
	var gated []*BoardPressure
	var first *BoardPressure
	for _, st := range states {
		if st == nil {
			continue
		}
		if first == nil {
			first = st
		}
		if st.Active || st.Deferring {
			gated = append(gated, st)
		}
	}
	sort.SliceStable(gated, func(i, j int) bool {
		a, b := gated[i].DeferringSince, gated[j].DeferringSince
		switch {
		case a == nil:
			return false
		case b == nil:
			return true
		}
		return a.Before(*b)
	})
	for _, st := range gated {
		out.DeferringWorkspaces = append(out.DeferringWorkspaces, st.WorkspaceID)
	}
	head := first
	if len(gated) > 0 {
		head = gated[0]
	}
	if head == nil {
		return out
	}
	pct := func(v *float64) *float64 {
		if v == nil {
			return nil
		}
		p := float64(int(*v*1000+0.5)) / 10
		return &p
	}
	out.WorkspaceID = head.WorkspaceID
	out.Active = head.Active
	out.Deferring = head.Active || head.Deferring
	out.CPUPct, out.MemoryPct, out.DiskPct = pct(head.CPU), pct(head.Memory), pct(head.Disk)
	out.TopConsumers = head.TopConsumers
	out.TopConsumersPartial = head.TopConsumersPartial
	if !out.Deferring {
		return out
	}
	out.Reasons = append(out.Reasons, head.Reasons...)
	out.Gated = PressureGated
	out.ReopenWhen = head.ReopenWhen
	if head.DeferringSince != nil {
		since := *head.DeferringSince
		out.Since = &since
		secs := int64(now.Sub(since).Seconds())
		if secs < 0 {
			secs = 0
		}
		out.DeferringSeconds = &secs
	}
	return out
}
