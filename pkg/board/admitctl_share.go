// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package board

// admitctl_share.go — weighted fair share over the owner's quota tree
// (design 0082 §4.4.1-4.4.3, story S3; the `hierarchical` policy).
//
//   - allocShares is §4.4.1's alloc: weighted max-min with floors.
//   - shareTree holds one decision's shares over owner → workspace →
//     project, computed from the single census (concurrency fairness:
//     seats held now, never counters, so nothing drifts).
//   - pick is §4.4.2: at each level the eligible child furthest below its
//     share (in_use / share, then the oldest last_admitted_at, then id);
//     when the floors oversubscribe (§4.4.3) a zero-holding eligible
//     child first, round-robin on last_admitted_at.
//   - unfair is §4.4.4's narrow belt (MF-1): a target at or over its share
//     while an eligible sibling is below its own.
//   - board_admission_last is the round-robin cursor, stamped for owner,
//     workspace and project at every admission under the owner lock.
//     Losing it degrades to id order, never to a wrong decision.
//
// Default weights (§4.1): workspace 1, project worker_slots. The epic
// level below the project is the existing DRR, unchanged.

import (
	"context"
	"fmt"
	"log/slog"
	"sort"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
)

// shareEpsilon absorbs the water-filling's float error.
const shareEpsilon = 1e-9

type allocChild struct {
	id     string
	demand int
	weight float64
}

// allocShares is design §4.4.1's weighted max-min with floors: every
// child with demand gets one seat, the rest water-fills by weight capped
// at demand. ok=false is OVERSUBSCRIBED (more active children than seats).
func allocShares(capacity float64, kids []allocChild) (map[string]float64, bool) {
	s := map[string]float64{}
	var active []allocChild
	for _, c := range kids {
		if c.demand > 0 {
			active = append(active, c)
		}
	}
	if len(active) == 0 {
		return s, true
	}
	if capacity < float64(len(active)) {
		return nil, false
	}
	for _, c := range active {
		s[c.id] = 1
	}
	remaining := capacity - float64(len(active))
	for iter := 0; iter <= len(active); iter++ {
		var unsat []allocChild
		wsum := 0.0
		for _, c := range active {
			if s[c.id] < float64(c.demand) {
				unsat = append(unsat, c)
				wsum += c.weight
			}
		}
		if remaining <= shareEpsilon || len(unsat) == 0 || wsum <= 0 {
			break
		}
		r := remaining
		for _, c := range unsat {
			give := r * c.weight / wsum
			if room := float64(c.demand) - s[c.id]; give > room {
				give = room
			}
			s[c.id] += give
			remaining -= give
		}
	}
	return s, true
}

// shareLevel is one parent's allocation over its children.
type shareLevel struct {
	ids    []string // every child, sorted by id
	shares map[string]float64
	ok     bool // false = OVERSUBSCRIBED (§4.4.3)
	inUse  map[string]int
	elig   map[string]bool
}

func (l *shareLevel) atOrOver(id string) bool {
	if !l.ok {
		return l.inUse[id] >= 1
	}
	return float64(l.inUse[id]) >= l.shares[id]-shareEpsilon
}

// below is "under its share"; under OVERSUBSCRIBED floors it means
// holding zero seats (§4.4.4).
func (l *shareLevel) below(id string) bool {
	if !l.ok {
		return l.inUse[id] == 0
	}
	return float64(l.inUse[id]) < l.shares[id]-shareEpsilon
}

// starved returns an eligible sibling of c below its share while c is at
// or over its own ("" = none).
func (l *shareLevel) starved(c string) string {
	if !l.atOrOver(c) {
		return ""
	}
	for _, d := range l.ids {
		if d != c && l.elig[d] && l.below(d) {
			return d
		}
	}
	return ""
}

// choose is one level of pick (§4.4.2-4.4.3) over the eligible children
// that pass allow. last answers a child's last_admitted_at (zero = never
// admitted, which sorts first).
func (l *shareLevel) choose(allow func(string) bool, last func(string) time.Time) string {
	var e []string
	for _, id := range l.ids {
		if l.elig[id] && allow(id) {
			e = append(e, id)
		}
	}
	if len(e) == 0 {
		return ""
	}
	pool := e
	if !l.ok {
		var z []string
		for _, id := range e {
			if l.inUse[id] == 0 {
				z = append(z, id)
			}
		}
		if len(z) > 0 {
			pool = z
		}
	}
	ratio := func(id string) float64 {
		if !l.ok {
			return 0 // round-robin: last_admitted_at alone orders
		}
		s := l.shares[id]
		if s <= 0 {
			return float64(l.inUse[id]) / shareEpsilon
		}
		return float64(l.inUse[id]) / s
	}
	best := pool[0]
	for _, id := range pool[1:] {
		ri, rb := ratio(id), ratio(best)
		switch {
		case ri < rb-shareEpsilon:
			best = id
		case ri > rb+shareEpsilon:
		default:
			li, lb := last(id), last(best)
			if li.Before(lb) {
				best = id
			}
			// equal stamps keep the lower id (pool is id-sorted)
		}
	}
	return best
}

// shareTree is one decision's shares over the owner's tree.
type shareTree struct {
	owner    *shareLevel
	ws       map[string]*shareLevel // workspace id → its projects' level
	projects map[string]*projectSeats
	last     map[string]time.Time // "<kind>:<id>" → last_admitted_at
}

// newShareTree computes the shares from the census. eligible answers a
// project's pick eligibility (§4.4.2's eligible(c, X)); a workspace is
// eligible when one of its projects is. ownerCap is the owner node's
// capacity C_O; a workspace's capacity is its owner-level share (one
// seat when the owner level is oversubscribed).
func newShareTree(k *ownerCensus, ownerCap int, eligible func(*projectSeats) bool, last map[string]time.Time) *shareTree {
	t := &shareTree{ws: map[string]*shareLevel{}, projects: map[string]*projectSeats{}, last: last}
	byWS := map[string][]*projectSeats{}
	for _, p := range k.Projects {
		if p.WorkspaceID == "" {
			continue
		}
		byWS[p.WorkspaceID] = append(byWS[p.WorkspaceID], p)
		t.projects[p.ProjectID] = p
	}
	ol := &shareLevel{inUse: map[string]int{}, elig: map[string]bool{}}
	var kids []allocChild
	for ws, ps := range byWS {
		ol.ids = append(ol.ids, ws)
		d := 0
		for _, p := range ps {
			d += p.demand()
			ol.inUse[ws] += p.InUse
			if eligible(p) {
				ol.elig[ws] = true
			}
		}
		kids = append(kids, allocChild{id: ws, demand: d, weight: 1})
	}
	sort.Strings(ol.ids)
	sort.Slice(kids, func(i, j int) bool { return kids[i].id < kids[j].id })
	ol.shares, ol.ok = allocShares(float64(ownerCap), kids)
	t.owner = ol
	for ws, ps := range byWS {
		wsCap := 1.0
		if ol.ok {
			wsCap = ol.shares[ws]
		}
		l := &shareLevel{inUse: map[string]int{}, elig: map[string]bool{}}
		var pk []allocChild
		for _, p := range ps {
			l.ids = append(l.ids, p.ProjectID)
			l.inUse[p.ProjectID] = p.InUse
			l.elig[p.ProjectID] = eligible(p)
			pk = append(pk, allocChild{id: p.ProjectID, demand: p.demand(), weight: float64(p.WorkerSlots)})
		}
		sort.Strings(l.ids)
		sort.Slice(pk, func(i, j int) bool { return pk[i].id < pk[j].id })
		l.shares, l.ok = allocShares(wsCap, pk)
		t.ws[ws] = l
	}
	return t
}

func (t *shareTree) lastOf(kind string) func(string) time.Time {
	return func(id string) time.Time { return t.last[kind+":"+id] }
}

// pick is §4.4.2's pick(owner, X): the project the next free seat goes
// to ("" = ⊥). restrictWS ("" = none) limits the owner-level choice to
// one workspace (ClaimNext's caller binding).
func (t *shareTree) pick(restrictWS string) string {
	ws := t.owner.choose(func(id string) bool { return restrictWS == "" || id == restrictWS }, t.lastOf("workspace"))
	if ws == "" {
		return ""
	}
	return t.ws[ws].choose(func(string) bool { return true }, t.lastOf("project"))
}

// unfair is §4.4.4's unfair(target, K) (MF-1): at the owner level (the
// target's workspace among its siblings) and at the workspace level (the
// target project among its siblings), the target is at or over its share
// while an eligible sibling is below its own. It returns the refusal's
// detail naming the next recipient ("" = fair).
func (t *shareTree) unfair(target *projectSeats) string {
	tws := target.WorkspaceID
	if sib := t.owner.starved(tws); sib != "" {
		return fmt.Sprintf("workspace %s is at or over its share while workspace %s is below its own (next seat → %s)", short8(tws), short8(sib), short8(sib))
	}
	l := t.ws[tws]
	if l == nil {
		return ""
	}
	if sib := l.starved(target.ProjectID); sib != "" {
		return fmt.Sprintf("project %s is at or over its share while project %s is below its own (next seat → %s)", short8(target.ProjectID), short8(sib), short8(sib))
	}
	return ""
}

// unfairSibling is the narrow belt over the census' own eligibility
// (agent task_start: sibling physical gates are not cached at that site,
// so a gated sibling counts as eligible — the conservative direction for
// the sibling).
func unfairSibling(k *ownerCensus, target *projectSeats, ownerCap int) string {
	return newShareTree(k, ownerCap, (*projectSeats).eligible, nil).unfair(target)
}

// WaitingFairShare is the waiting code (design §4.8) for a ready row
// whose owner is at its cap while the row's workspace or project is at or
// over its share and an eligible sibling is below its own: the next freed
// seat goes to that sibling (hierarchical only).
const WaitingFairShare = "fair_share"

// fairShareCensuses counts the read edge's fair_share owner censuses
// (the once-per-call pin reads it).
var fairShareCensuses atomic.Int64

// fairShare answers the batch's project once per call (the list path's
// load discipline): every ready row of a list shares the answer.
func (b *modelBatch) fairShare(ctx context.Context, s *Service, p *Project) string {
	if b == nil {
		return s.fairShareWaiting(ctx, p)
	}
	if !b.fairShareDone {
		b.fairShareDone = true
		b.fairShareWhy = s.fairShareWaiting(ctx, p)
	}
	return b.fairShareWhy
}

// fairShareWaiting is the read edge's fair_share answer for a ready row
// in p: the belt's detail naming the next recipient, or "" when the row's
// project is not eligible or is not at or over its share. A census
// failure answers "" (a lying reason is worse than none).
func (s *Service) fairShareWaiting(ctx context.Context, p *Project) string {
	fairShareCensuses.Add(1)
	k, err := ownerCensusQ(ctx, s.q(), p.UserID)
	if err != nil {
		slog.WarnContext(ctx, "board: owner census failed (fair_share waiting reason suppressed)",
			"project_id", p.ID, "error", err.Error())
		return ""
	}
	ps := k.project(p.ID)
	if !ps.eligible() {
		return ""
	}
	return unfairSibling(k, ps, s.cfg.UserClaimCap)
}

// --- board_admission_last: the round-robin cursor ---------------------------

// readLastAdmitted reads the owner's cursor rows (workspace and project
// nodes) into "<kind>:<id>" keys.
func readLastAdmitted(ctx context.Context, q Queryer, k *ownerCensus) (map[string]time.Time, error) {
	var wss, ps []string
	seen := map[string]bool{}
	for _, p := range k.Projects {
		ps = append(ps, p.ProjectID)
		if p.WorkspaceID != "" && !seen[p.WorkspaceID] {
			seen[p.WorkspaceID] = true
			wss = append(wss, p.WorkspaceID)
		}
	}
	out := map[string]time.Time{}
	if len(ps) == 0 {
		return out, nil
	}
	rows, err := q.Query(ctx, `
		SELECT node_kind, node_id, last_admitted_at FROM board_admission_last
		WHERE (node_kind = 'workspace' AND node_id = ANY($1::text[]))
		   OR (node_kind = 'project' AND node_id = ANY($2::text[]))`, wss, ps)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var kind, id string
		var at time.Time
		if err := rows.Scan(&kind, &id, &at); err != nil {
			return nil, err
		}
		out[kind+":"+id] = at
	}
	return out, rows.Err()
}

// stampLastAdmittedTx stamps last_admitted_at = now() for the admitted
// node at every level (§4.4.3), inside the admission transaction under
// the owner lock (every writer of these rows holds it, so the upsert
// never waits on another admission).
func stampLastAdmittedTx(ctx context.Context, tx pgx.Tx, owner, ws, project string) error {
	_, err := tx.Exec(ctx, `
		INSERT INTO board_admission_last (node_kind, node_id, last_admitted_at)
		VALUES ('owner', $1, now()), ('workspace', $2, now()), ('project', $3, now())
		ON CONFLICT (node_kind, node_id) DO UPDATE SET last_admitted_at = EXCLUDED.last_admitted_at`,
		owner, ws, project)
	return err
}

// sortOwnersByLastAdmitted orders the sweep's owners oldest
// last_admitted_at first (never admitted first, then id) — §4.4.5's
// backstop order under the hierarchical policy. A failed read keeps the
// given order.
func (s *Service) sortOwnersByLastAdmitted(ctx context.Context, owners []string) []string {
	if len(owners) < 2 {
		return owners
	}
	last := map[string]time.Time{}
	rows, err := s.q().Query(ctx, `
		SELECT node_id, last_admitted_at FROM board_admission_last
		WHERE node_kind = 'owner' AND node_id = ANY($1::text[])`, owners)
	if err != nil {
		return owners
	}
	for rows.Next() {
		var id string
		var at time.Time
		if rows.Scan(&id, &at) == nil {
			last[id] = at
		}
	}
	rows.Close()
	out := append([]string(nil), owners...)
	sort.SliceStable(out, func(i, j int) bool {
		li, lj := last[out[i]], last[out[j]]
		if !li.Equal(lj) {
			return li.Before(lj)
		}
		return out[i] < out[j]
	})
	return out
}

// pickEligibleSQL is the hierarchical drive's eligible set (§4.4.2's
// eligible(c, X) for projects): S2's pick predicate — open, a free slot
// on seatHeldWhere, a queued row or a DRR-eligible candidate, not in X,
// not in a physically closed workspace — without its min-vft order. The
// fair-share choice among them is made in Go (shareTree.pick).
const pickEligibleSQL = `
	SELECT p.id::text FROM projects p
	WHERE p.user_id = $1 AND p.status = 'active' AND NOT p.paused
	  AND p.target_workspace_id IS NOT NULL
	  AND ($2::text = '' OR p.target_workspace_id::text = $2::text)
	  AND NOT (p.id::text = ANY($3::text[]))
	  AND NOT (p.target_workspace_id::text = ANY($4::text[]))
	  AND (p.slot_cooldown_until IS NULL OR p.slot_cooldown_until < now())
	  AND NOT EXISTS (SELECT 1 FROM workspaces w WHERE w.id = p.target_workspace_id AND w.deleted_at IS NOT NULL)
	  AND (SELECT count(*) FROM tasks ts WHERE ts.project_id = p.id AND ` + seatHeldWhere + `) < p.worker_slots
	  AND (EXISTS (SELECT 1 FROM tasks tq WHERE tq.project_id = p.id
	               AND tq.claim_admission = 'queued' AND tq.claim_token IS NOT NULL AND NOT tq.paused)
	       OR EXISTS (SELECT 1 FROM tasks t3 JOIN epics e3 ON e3.id = t3.epic_id
	              WHERE t3.project_id = p.id AND e3.status = 'active'
	                AND e3.deficit < e3.quantum
	                AND t3.kind = 'story'
	                AND t3.stage = 'backlog' AND NOT t3.is_blocked AND NOT t3.paused
	                AND NOT t3.pending_input
	                AND (t3.cooldown_until IS NULL OR t3.cooldown_until < now())))`

// pickHierarchicalTx is the hierarchical drive's pick: the eligible set,
// the shares from the census, the choice, then the chosen project's row
// lock (SKIP LOCKED, as S2's pick takes it). locked=false: the chosen
// project's row is held by a concurrent writer — the caller excludes it
// for this drive. projectID "" is ⊥.
func (s *Service) pickHierarchicalTx(ctx context.Context, tx pgx.Tx, k *ownerCensus, restrictWS string, st *driveState) (projectID string, tree *shareTree, locked bool, err error) {
	rows, err := tx.Query(ctx, pickEligibleSQL, k.Owner, restrictWS, st.excludedList(), st.closedWS)
	if err != nil {
		return "", nil, false, err
	}
	elig := map[string]bool{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return "", nil, false, err
		}
		elig[id] = true
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return "", nil, false, err
	}
	if len(elig) == 0 {
		return "", nil, false, nil
	}
	last, err := readLastAdmitted(ctx, txQ{tx}, k)
	if err != nil {
		return "", nil, false, err
	}
	tree = newShareTree(k, s.cfg.UserClaimCap, func(p *projectSeats) bool { return elig[p.ProjectID] }, last)
	projectID = tree.pick(restrictWS)
	if projectID == "" {
		return "", tree, false, nil
	}
	var one int
	if err := tx.QueryRow(ctx, `SELECT 1 FROM projects WHERE id = $1 FOR UPDATE SKIP LOCKED`, projectID).Scan(&one); err != nil {
		if err == pgx.ErrNoRows {
			return projectID, tree, false, nil
		}
		return "", nil, false, err
	}
	return projectID, tree, true, nil
}
