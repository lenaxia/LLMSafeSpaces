// waiting_reasons.go — design 0082 §4.8 / §11 S1: the read edge lists
// EVERY gate that currently blocks a ready-shaped backlog row, and names
// who holds the seats.
//
// waiting_on / waiting_detail keep today's single value byte for byte
// (wire compatibility, §4.8): they are still computed by the first-match
// rules in decorateTask. waiting_reasons is the additive list beside
// them: the structural gates (all of them, not only the first), then the
// capacity gates on today's flat caps (project slots, owner cap,
// instance cap, workspace fleet), then the memory guard / backpressure.
// Every census failure drops its own reason (a lying reason is worse
// than none — the concurrencyFor posture). No admission decision reads
// any of this.

package board

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"time"
)

// WaitingReason is one entry of Task.WaitingReasons: a waiting code
// (the waiting_on vocabulary plus project_slots) and its detail.
type WaitingReason struct {
	Code   string `json:"code"`
	Detail string `json:"detail,omitempty"`
}

// Waiting codes that join the structural codes in waiting_reasons.
// WaitingProjectSlots is new (§1.6: a ready story in a full project read
// an empty waiting_on); the cap codes are today's waiting_on values.
const (
	WaitingProjectSlots     = "project_slots"
	WaitingConcurrencyLimit = "concurrency_limit"
	WaitingWorkerCap        = "worker_cap"
)

// waitingHoldersShown bounds every holder list in a detail; the rest
// read as "+N more".
const waitingHoldersShown = 8

// waitingStructural lists EVERY structural gate that excludes a
// ready-shaped row from the claimable set, in taskWaitingGate's order
// (so the first entry is taskWaitingGate's answer). shaped=false means
// the row is not a ready story at all (not backlog, blocked, paused,
// pending_input, a wrap-up row): its own badges explain it.
func waitingStructural(t *Task, p *Project, epicStatus string, now time.Time) (shaped bool, reasons []WaitingReason) {
	if t.Stage != StageBacklog || t.IsBlocked || t.Paused || t.PendingInput || t.Kind == TaskKindWrapup {
		return false, nil
	}
	if p.Status != ProjectActive {
		reasons = append(reasons, WaitingReason{WaitingProjectInactive, "the project is " + p.Status + " — only active projects are claimed"})
	}
	if p.Paused {
		reasons = append(reasons, WaitingReason{WaitingProjectPaused, "the project is paused — resume it to resume claims"})
	}
	switch epicStatus {
	case "", EpicActive:
	case EpicDraft:
		reasons = append(reasons, WaitingReason{WaitingEpicDraft, "the epic is a draft — activate it (or task_start the story) to claim"})
	case EpicPaused:
		reasons = append(reasons, WaitingReason{WaitingEpicPaused, "the epic is paused — resume it to resume claims"})
	default:
		reasons = append(reasons, WaitingReason{WaitingEpicInactive, "the epic is " + epicStatus + " — only active epics are claimed"})
	}
	if t.CooldownUntil != nil && t.CooldownUntil.After(now) {
		reasons = append(reasons, WaitingReason{WaitingCooldown, "retry backoff until " + t.CooldownUntil.UTC().Format(time.RFC3339)})
	}
	if p.SlotCooldownUntil != nil && p.SlotCooldownUntil.After(now) {
		reasons = append(reasons, WaitingReason{WaitingSlotCooldown, "the project's slots are throttled until " + p.SlotCooldownUntil.UTC().Format(time.RFC3339)})
	}
	return true, reasons
}

// waitingHolder is one named seat holder and its seat count.
type waitingHolder struct {
	name string
	n    int
}

// formatHolders renders "a ×3, b ×1" (counts) or "a, b" (single seats),
// at most waitingHoldersShown names, then "+N more".
func formatHolders(hs []waitingHolder, counts bool) string {
	parts := make([]string, 0, len(hs))
	for i, h := range hs {
		if i == waitingHoldersShown {
			parts = append(parts, fmt.Sprintf("+%d more", len(hs)-i))
			break
		}
		if counts {
			parts = append(parts, fmt.Sprintf("%s ×%d", h.name, h.n))
		} else {
			parts = append(parts, h.name)
		}
	}
	return strings.Join(parts, ", ")
}

// withHolders appends ": <holders>" when there are any.
func withHolders(head string, hs []waitingHolder, counts bool) string {
	if len(hs) == 0 {
		return head
	}
	return head + ": " + formatHolders(hs, counts)
}

// shortWorkspace is the 8-hex prefix a board owner recognizes
// ("091fa3f6"), the incident's naming.
func shortWorkspace(id string) string {
	if len(id) > 8 {
		return id[:8]
	}
	if id == "" {
		return "(no workspace)"
	}
	return id
}

// projectSlotsReason renders project_slots when the project's live story
// claims (slotOccupancyWhere — the slot gate's own count) are at or over
// worker_slots, naming the holding stories.
func projectSlotsReason(slots int, holders []string) (WaitingReason, bool) {
	if len(holders) < slots {
		return WaitingReason{}, false
	}
	hs := make([]waitingHolder, len(holders))
	for i, h := range holders {
		hs[i] = waitingHolder{name: h, n: 1}
	}
	return WaitingReason{WaitingProjectSlots,
		withHolders(fmt.Sprintf("project at %d/%d", len(holders), slots), hs, false)}, true
}

// capReasons renders the owner and instance caps (both when both bind)
// and the workspace fleet, from the same census the waiting_on note
// reads (concurrencyFor) plus the holder breakdowns.
func capReasons(cs ConcurrencyState, userCap, globalCap int, ownerHolders []waitingHolder,
	fleetN, fleetCap int, fleetHolders []waitingHolder, fleetOK bool) []WaitingReason {
	var out []WaitingReason
	if cs.UserAtCap {
		out = append(out, WaitingReason{WaitingConcurrencyLimit,
			withHolders(fmt.Sprintf("owner at %d/%d", cs.Counts.UserInFlight, userCap), ownerHolders, true) +
				" (per-user claim cap, counted across all the owner's workspaces)"})
	}
	if cs.GlobalAtCap {
		out = append(out, WaitingReason{WaitingConcurrencyLimit,
			fmt.Sprintf("instance at %d/%d (per-instance claim cap)", cs.Counts.GlobalInFlight, globalCap)})
	}
	if fleetOK && fleetN >= fleetCap {
		out = append(out, WaitingReason{WaitingWorkerCap,
			withHolders(fmt.Sprintf("workspace fleet %d/%d", fleetN, fleetCap), fleetHolders, true)})
	}
	return out
}

// --- per-call census cache (the modelBatch's §3 load discipline) -----------

// waitingCensus is one call's capacity reads, keyed so a list read pays
// each census once, not once per row.
type waitingCensus struct {
	concurrency  map[string]ConcurrencyState // owner user id
	ownerHolders map[string][]waitingHolder  // owner user id
	slotHolders  map[string][]string         // project id (nil value = read failed)
	fleet        map[string]fleetCensus      // workspace id
}

type fleetCensus struct {
	n       int
	holders []waitingHolder
	ok      bool
}

func (b *modelBatch) census() *waitingCensus {
	if b.waiting == nil {
		b.waiting = &waitingCensus{
			concurrency:  map[string]ConcurrencyState{},
			ownerHolders: map[string][]waitingHolder{},
			slotHolders:  map[string][]string{},
			fleet:        map[string]fleetCensus{},
		}
	}
	return b.waiting
}

// concurrencyCached is concurrencyFor, once per owner per call.
func (b *modelBatch) concurrencyCached(ctx context.Context, s *Service, p *Project) ConcurrencyState {
	c := b.census()
	if cs, ok := c.concurrency[p.UserID]; ok {
		return cs
	}
	cs := s.concurrencyFor(ctx, p)
	c.concurrency[p.UserID] = cs
	return cs
}

// ownerHoldersSQL breaks the owner's live claims (claimCapCensusSQL's
// first column: the same join, the same slotOccupancyWhere) down by
// target workspace, most seats first.
const ownerHoldersSQL = `
	SELECT COALESCE(pi.target_workspace_id::text, ''), count(*)
	FROM tasks ti JOIN projects pi ON pi.id = ti.project_id
	WHERE pi.user_id = $1 AND ` + slotOccupancyWhere + `
	GROUP BY 1 ORDER BY 2 DESC, 1`

func (b *modelBatch) ownerHoldersCached(ctx context.Context, s *Service, userID string) []waitingHolder {
	c := b.census()
	if hs, ok := c.ownerHolders[userID]; ok {
		return hs
	}
	var hs []waitingHolder
	rows, err := s.q().Query(ctx, ownerHoldersSQL, userID)
	if err == nil {
		for rows.Next() {
			var ws string
			var n int
			if err = rows.Scan(&ws, &n); err != nil {
				break
			}
			hs = append(hs, waitingHolder{name: shortWorkspace(ws), n: n})
		}
		rows.Close()
		if err == nil {
			err = rows.Err()
		}
	}
	if err != nil {
		// The cap reason still renders with its counts; only the
		// holder names are dropped.
		slog.WarnContext(ctx, "board: owner holder census failed (waiting_reasons names no holders)",
			"error", err.Error())
		hs = nil
	}
	c.ownerHolders[userID] = hs
	return hs
}

// projectSlotHoldersSQL names the project's live story claims — the
// rows the slot gate counts (slotOccupancyWhere), oldest first.
const projectSlotHoldersSQL = `
	SELECT short_id FROM tasks
	WHERE project_id = $1 AND ` + slotOccupancyWhere + `
	ORDER BY stage_entered_at, id`

// slotHoldersCached answers (holders, ok); ok=false when the read failed.
func (b *modelBatch) slotHoldersCached(ctx context.Context, s *Service, projectID string) ([]string, bool) {
	c := b.census()
	if hs, ok := c.slotHolders[projectID]; ok {
		return hs, hs != nil
	}
	hs := []string{}
	rows, err := s.q().Query(ctx, projectSlotHoldersSQL, projectID)
	if err == nil {
		for rows.Next() {
			var id string
			if err = rows.Scan(&id); err != nil {
				break
			}
			hs = append(hs, id)
		}
		rows.Close()
		if err == nil {
			err = rows.Err()
		}
	}
	if err != nil {
		slog.WarnContext(ctx, "board: project slot census failed (project_slots reason suppressed)",
			"project_id", projectID, "error", err.Error())
		hs = nil
	}
	c.slotHolders[projectID] = hs
	return hs, hs != nil
}

// fleetHoldersSQL breaks the workspace fleet count (WorkspaceFleetCount's
// predicate, the one the worker_cap note reads) down by project name.
const fleetHoldersSQL = `
	SELECT pw.name, count(*) FROM tasks tw
	JOIN projects pw ON pw.id = tw.project_id
	WHERE pw.target_workspace_id = $1::uuid
	  AND tw.stage IN ('in_progress','in_review')
	  AND tw.claim_token IS NOT NULL
	GROUP BY 1 ORDER BY 2 DESC, 1`

func (b *modelBatch) fleetCached(ctx context.Context, s *Service, workspaceID string) fleetCensus {
	c := b.census()
	if f, ok := c.fleet[workspaceID]; ok {
		return f
	}
	f := fleetCensus{ok: true}
	rows, err := s.q().Query(ctx, fleetHoldersSQL, workspaceID)
	if err == nil {
		for rows.Next() {
			var name string
			var n int
			if err = rows.Scan(&name, &n); err != nil {
				break
			}
			f.n += n
			f.holders = append(f.holders, waitingHolder{name: name, n: n})
		}
		rows.Close()
		if err == nil {
			err = rows.Err()
		}
	}
	if err != nil {
		slog.WarnContext(ctx, "board: workspace fleet census failed (worker_cap reason suppressed)",
			"error", err.Error())
		f = fleetCensus{}
	}
	c.fleet[workspaceID] = f
	return f
}
