// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package board

// admitctl.go — the board admission controller (design 0082 §4.4, story
// S2): the ONE decision point every story-claim mint site calls under the
// `flat` policy.
//
//   - Admit (admitTx): one owner-scoped census, the count caps (instance,
//     owner, project), the physical gates, the narrow fairness belt for
//     agent task_start, and the inline fleet eviction for the returning
//     sites (M3, M8).
//   - DriveOwner: the owner-keyed drive that replaces the per-workspace
//     ClaimNext loops. It holds the owner advisory lock (try-lock: a busy
//     owner is marked dirty and re-driven), lands held continuations and
//     queued rows ahead of new admissions, and calls claimInProject
//     (engine.go) in the order Admit → candidate → escalation → evict →
//     grant.
//   - The project → owner mapping and the owner iteration (driveOwners)
//     live HERE: engine.go and reconciler.go stay free of the owner column
//     (TestKill_SourceLevelOwnershipPins).
//
// The policy is the instance setting board.admissionPolicy, read per
// decision through the AdmissionPolicySource seam, so both API replicas
// run the same policy. `legacy` (the default) leaves every decision
// exactly as main makes it; the only legacy-visible change is the
// claim_admission/continuation_credit bookkeeping at the mint sites.
//
// Deliberate S2 limits (each the named later story's scope, design §11):
// the drive's pick stays the epic min-vft order across the owner's
// projects (fair-share pick, floors and round-robin are S3); there is no
// reserve class (S4a); the census has no pause term and resume (M6) is
// not re-admitted (S2b).

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// AdmissionPolicy selects the board's admission decision maker.
type AdmissionPolicy string

const (
	// AdmissionPolicyLegacy is decision-equivalent to the pre-controller
	// board: four flat caps checked at each mint site (design 0082 §7).
	AdmissionPolicyLegacy AdmissionPolicy = "legacy"
	// AdmissionPolicyFlat is the controller with flat caps: one census,
	// the owner lock, the eviction after admission, bounded continuations
	// and gated re-admissions.
	AdmissionPolicyFlat AdmissionPolicy = "flat"
)

// AdmissionPolicySettingKey is the instance setting the policy is read
// from (pkg/settings schema).
const AdmissionPolicySettingKey = "board.admissionPolicy"

// AdmissionPolicySource answers the current policy value. It is called
// once per admission decision; production wires the instance settings
// service (cached reads), so every replica answers the same value.
type AdmissionPolicySource func(ctx context.Context) string

// WithAdmissionPolicySource installs the per-decision policy read. nil
// (the default) reads `legacy`.
func WithAdmissionPolicySource(src AdmissionPolicySource) Option {
	return func(s *Service) { s.policySrc = src }
}

// ParseAdmissionPolicy maps a stored value onto a policy; anything that
// is not a known non-legacy value reads `legacy` (the safe direction).
func ParseAdmissionPolicy(v string) AdmissionPolicy {
	if AdmissionPolicy(strings.TrimSpace(v)) == AdmissionPolicyFlat {
		return AdmissionPolicyFlat
	}
	return AdmissionPolicyLegacy
}

// AdmissionPolicy reads the policy for one decision.
func (s *Service) AdmissionPolicy(ctx context.Context) AdmissionPolicy {
	if s.policySrc == nil {
		return AdmissionPolicyLegacy
	}
	return ParseAdmissionPolicy(s.policySrc(ctx))
}

func (s *Service) flatAdmission(ctx context.Context) bool {
	return s.AdmissionPolicy(ctx) == AdmissionPolicyFlat
}

// --- Seat classes ------------------------------------------------------------

// The claim_admission classes (migration 000076; NULL reads as admitted).
const (
	ClaimAdmitted     = "admitted"
	ClaimContinuation = "continuation"
	ClaimQueued       = "queued"
)

// seatHeldWhere is the single occupancy predicate (design §4.3): the
// slot gate's live-claim predicate minus queued rows (a denied
// re-admission holds no seat). The pause term joins it in S2b.
const seatHeldWhere = slotOccupancyWhere + `
	  AND claim_admission IS DISTINCT FROM 'queued'`

// fleetSeatHeldWhere is seatHeldWhere widened to in_review (reviewer
// claims are fleet members).
const fleetSeatHeldWhere = fleetOccupancyWhere + `
	  AND claim_admission IS DISTINCT FROM 'queued'`

// continuationClass is §4.2 rule 3: a continuation (M4, M5) spends the
// credit its admission minted; without one it is gated as admitted.
func continuationClass(credit bool) string {
	if credit {
		return ClaimContinuation
	}
	return ClaimAdmitted
}

// continuationCreditTx reads the row's credit inside the caller's tx.
func continuationCreditTx(ctx context.Context, tx pgx.Tx, taskID string) (bool, error) {
	var credit bool
	err := tx.QueryRow(ctx, `SELECT continuation_credit FROM tasks WHERE id=$1`, taskID).Scan(&credit)
	return credit, err
}

// --- Per-replica state -------------------------------------------------------

// httpAdmissionSlots is the per-replica bound on HTTP admissions holding
// or waiting on an owner lock (design §4.6: holders plus waiters = 2, so
// a third gets the retryable 409 without touching the board pool).
const httpAdmissionSlots = 2

// httpAdmissionLockTimeout bounds an HTTP caller's owner-lock wait.
const httpAdmissionLockTimeout = "2s"

type admissionState struct {
	sem   chan struct{}
	mu    sync.Mutex
	dirty map[string]struct{}
}

func newAdmissionState() *admissionState {
	return &admissionState{sem: make(chan struct{}, httpAdmissionSlots), dirty: map[string]struct{}{}}
}

// markOwnerDirty records a drive that lost the owner try-lock: the sweep
// re-drives dirty owners, and a project-keyed caller gets a one-shot
// re-poke after a second (the narrow window of design §4.6).
func (s *Service) markOwnerDirty(owner, pokeProject string) {
	s.adm.mu.Lock()
	s.adm.dirty[owner] = struct{}{}
	s.adm.mu.Unlock()
	if pokeProject != "" && s.driveQueue != nil {
		time.AfterFunc(time.Second, func() { s.pokeDrive(pokeProject) })
	}
}

func (s *Service) takeDirtyOwners() []string {
	s.adm.mu.Lock()
	defer s.adm.mu.Unlock()
	out := make([]string, 0, len(s.adm.dirty))
	for o := range s.adm.dirty {
		out = append(out, o)
	}
	s.adm.dirty = map[string]struct{}{}
	return out
}

type admitScopeKey struct{}

type admitScope struct{ release func() }

// withAdmissionScope makes the HTTP semaphore slot an admission takes
// live until the request's transaction ends (the returned func), so the
// slot counts the holder for the whole decision, not just its wait.
func withAdmissionScope(ctx context.Context) (context.Context, func()) {
	sc := &admitScope{}
	return context.WithValue(ctx, admitScopeKey{}, sc), func() {
		if sc.release != nil {
			sc.release()
			sc.release = nil
		}
	}
}

func (s *Service) acquireAdmissionSlot(ctx context.Context) (func(), bool) {
	sc, _ := ctx.Value(admitScopeKey{}).(*admitScope)
	if sc != nil && sc.release != nil {
		return func() {}, true
	}
	select {
	case s.adm.sem <- struct{}{}:
	default:
		return nil, false
	}
	var once sync.Once
	rel := func() { once.Do(func() { <-s.adm.sem }) }
	if sc != nil {
		sc.release = rel
		return func() {}, true
	}
	return rel, true
}

// reserveAdmissionSlot takes the request's semaphore slot up front (the
// scope keeps it until the request ends).
func (s *Service) reserveAdmissionSlot(ctx context.Context) error {
	if _, ok := s.acquireAdmissionSlot(ctx); !ok {
		admissionLockBusy.WithLabelValues("http").Inc()
		return errAdmissionBusy()
	}
	return nil
}

// --- The owner lock ----------------------------------------------------------

const ownerLockKeyExpr = `hashtextextended('board-owner:' || $1::text, 0)`

// errAdmissionBusy is the HTTP callers' retryable refusal.
func errAdmissionBusy() error {
	return &GuardError{Code: GuardConcurrency, Detail: "admission busy — retry (another admission for this owner holds the decision lock)"}
}

func (s *Service) tryOwnerLock(ctx context.Context, tx pgx.Tx, owner string) (bool, error) {
	var ok bool
	err := tx.QueryRow(ctx, `SELECT pg_try_advisory_xact_lock(`+ownerLockKeyExpr+`)`, owner).Scan(&ok)
	return ok, err
}

// httpOwnerLock takes the owner lock for a request-scoped admission: the
// per-replica semaphore first (no pool touch when full), then the
// blocking lock under lock_timeout. 55P03 is the retryable 409.
func (s *Service) httpOwnerLock(ctx context.Context, tx pgx.Tx, owner string) error {
	release, ok := s.acquireAdmissionSlot(ctx)
	if !ok {
		admissionLockBusy.WithLabelValues("http").Inc()
		return errAdmissionBusy()
	}
	defer release()
	// The wait runs inside a savepoint: a 55P03 rolls back to it, so the
	// caller's transaction stays usable (RecordVerdict records the
	// refusal as an outcome in the same transaction).
	sp, err := tx.Begin(ctx)
	if err != nil {
		return err
	}
	if _, err := sp.Exec(ctx, `SET LOCAL lock_timeout = '`+httpAdmissionLockTimeout+`'`); err != nil {
		_ = sp.Rollback(ctx)
		return err
	}
	if _, err := sp.Exec(ctx, `SELECT pg_advisory_xact_lock(`+ownerLockKeyExpr+`)`, owner); err != nil {
		_ = sp.Rollback(ctx)
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "55P03" {
			admissionLockBusy.WithLabelValues("http").Inc()
			return errAdmissionBusy()
		}
		return err
	}
	if _, err := sp.Exec(ctx, `SET LOCAL lock_timeout TO DEFAULT`); err != nil {
		_ = sp.Rollback(ctx)
		return err
	}
	return sp.Commit(ctx) // RELEASE SAVEPOINT: the xact-scoped lock stays held
}

// --- Ownership ----------------------------------------------------------------

// ownerOfProject resolves the board owner (projects.user_id, R7) and the
// target workspace of one project.
func ownerOfProject(ctx context.Context, q Queryer, projectID string) (owner, ws string, err error) {
	err = q.QueryRow(ctx, `
		SELECT p.user_id::text, COALESCE(p.target_workspace_id::text, '') FROM projects p WHERE p.id = $1`,
		projectID).Scan(&owner, &ws)
	return owner, ws, err
}

// ownerOfWorkspace resolves the owner of the projects targeting ws ("" if
// none does). Project creation requires the workspace's owner to be the
// project's owner, so the answer is unique.
func ownerOfWorkspace(ctx context.Context, q Queryer, ws string) string {
	var owner string
	_ = q.QueryRow(ctx, `
		SELECT p.user_id::text FROM projects p WHERE p.target_workspace_id = $1::uuid
		ORDER BY p.created_at LIMIT 1`, ws).Scan(&owner)
	return owner
}

// ownerWorkspaces lists the live workspaces an owner's projects target.
func (s *Service) ownerWorkspaces(ctx context.Context, owner string) ([]string, error) {
	rows, err := s.q().Query(ctx, `
		SELECT DISTINCT p.target_workspace_id::text FROM projects p
		JOIN workspaces w ON w.id = p.target_workspace_id AND w.deleted_at IS NULL
		WHERE p.user_id = $1 AND p.status = 'active'
		ORDER BY 1`, owner)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var ws string
		if err := rows.Scan(&ws); err != nil {
			return nil, err
		}
		out = append(out, ws)
	}
	return out, rows.Err()
}

// driveOwners lists the owners the sweep drives: every owner with ready
// work (a backlog candidate, a queued row or a held continuation) in an
// active project, plus every owner a busy try-lock marked dirty.
func (s *Service) driveOwners(ctx context.Context) ([]string, error) {
	rows, err := s.q().Query(ctx, `
		SELECT DISTINCT p.user_id::text FROM projects p
		JOIN workspaces w ON w.id = p.target_workspace_id AND w.deleted_at IS NULL
		WHERE p.status = 'active'
		  AND (EXISTS (SELECT 1 FROM tasks t3 JOIN epics e3 ON e3.id = t3.epic_id
		               WHERE t3.project_id = p.id AND e3.status = 'active'
		                 AND t3.kind = 'story' AND t3.stage = 'backlog'
		                 AND NOT t3.is_blocked AND NOT t3.paused AND NOT t3.pending_input
		                 AND (t3.cooldown_until IS NULL OR t3.cooldown_until < now()))
		       OR EXISTS (SELECT 1 FROM tasks tq WHERE tq.project_id = p.id
		                    AND tq.claim_admission = 'queued' AND tq.claim_token IS NOT NULL)
		       OR EXISTS (SELECT 1 FROM tasks tc WHERE tc.project_id = p.id
		                    AND tc.stage = 'in_review' AND tc.continuation_pending_at IS NOT NULL
		                    AND tc.claim_token IS NULL AND tc.assignee_session IS NULL))
		ORDER BY 1`)
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	var out []string
	for rows.Next() {
		var o string
		if err := rows.Scan(&o); err != nil {
			rows.Close()
			return nil, err
		}
		seen[o] = true
		out = append(out, o)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for _, o := range s.takeDirtyOwners() {
		if !seen[o] {
			out = append(out, o)
		}
	}
	return out, nil
}

// --- The single census -------------------------------------------------------

// projectSeats is one project's row of the owner census.
type projectSeats struct {
	ProjectID     string
	WorkspaceID   string
	WorkerSlots   int
	Open          bool // active, unpaused, not cooled down, live workspace
	InUse         int  // seatHeldWhere, all classes
	AdmittedInUse int  // the admitted class (NULL included)
	Ready         int  // backlog candidates
	Queued        int  // queued rows waiting for a seat
	Pending       int  // held continuations (§4.2 rule 1)
}

func (p *projectSeats) demand() int {
	if p == nil {
		return 0
	}
	ready := 0
	if p.Open {
		ready = p.Ready + p.Queued + p.Pending
	}
	d := p.InUse + ready
	if d > p.WorkerSlots {
		d = p.WorkerSlots
	}
	return d
}

func (p *projectSeats) eligible() bool {
	return p != nil && p.Open && p.Ready+p.Queued+p.Pending > 0 && p.InUse < p.WorkerSlots
}

// ownerCensus is the one owner-scoped read every decision makes (G1).
type ownerCensus struct {
	Owner         string
	OwnerInUse    int
	InstanceInUse int
	Projects      []*projectSeats
	Fleet         map[string]int // workspace → fleet seat holders (stories + reviewers)
}

func (k *ownerCensus) project(id string) *projectSeats {
	for _, p := range k.Projects {
		if p.ProjectID == id {
			return p
		}
	}
	return nil
}

func (k *ownerCensus) workspaceInUse(ws string) int {
	n := 0
	for _, p := range k.Projects {
		if p.WorkspaceID == ws {
			n += p.InUse
		}
	}
	return n
}

const ownerCensusProjectsSQL = `
	SELECT p.id::text, COALESCE(p.target_workspace_id::text, ''), p.worker_slots,
	  (p.status = 'active' AND NOT p.paused AND p.target_workspace_id IS NOT NULL
	   AND (p.slot_cooldown_until IS NULL OR p.slot_cooldown_until < now())
	   AND NOT EXISTS (SELECT 1 FROM workspaces w WHERE w.id = p.target_workspace_id AND w.deleted_at IS NOT NULL)),
	  (SELECT count(*) FROM tasks ts WHERE ts.project_id = p.id AND ` + seatHeldWhere + `),
	  (SELECT count(*) FROM tasks ts WHERE ts.project_id = p.id AND ` + seatHeldWhere + `
	     AND COALESCE(ts.claim_admission, 'admitted') = 'admitted'),
	  (SELECT count(*) FROM tasks t3 JOIN epics e3 ON e3.id = t3.epic_id
	   WHERE t3.project_id = p.id AND e3.status = 'active' AND t3.kind = 'story'
	     AND t3.stage = 'backlog' AND NOT t3.is_blocked AND NOT t3.paused AND NOT t3.pending_input
	     AND (t3.cooldown_until IS NULL OR t3.cooldown_until < now())),
	  (SELECT count(*) FROM tasks tq WHERE tq.project_id = p.id
	     AND tq.claim_admission = 'queued' AND tq.claim_token IS NOT NULL AND NOT tq.paused),
	  (SELECT count(*) FROM tasks tc WHERE tc.project_id = p.id
	     AND tc.stage = 'in_review' AND tc.continuation_pending_at IS NOT NULL
	     AND tc.claim_token IS NULL AND tc.assignee_session IS NULL AND NOT tc.paused)
	FROM projects p WHERE p.user_id = $1
	ORDER BY p.id`

const ownerCensusFleetSQL = `
	SELECT pw.target_workspace_id::text, count(*) FROM tasks tw
	JOIN projects pw ON pw.id = tw.project_id
	WHERE pw.target_workspace_id IN (SELECT po.target_workspace_id FROM projects po WHERE po.user_id = $1)
	  AND ` + fleetSeatHeldWhere + `
	GROUP BY 1`

const instanceCensusSQL = `SELECT count(*) FROM tasks WHERE ` + seatHeldWhere

// ownerCensusQ reads the census over q (txQ{tx} inside a decision).
func ownerCensusQ(ctx context.Context, q Queryer, owner string) (*ownerCensus, error) {
	k := &ownerCensus{Owner: owner, Fleet: map[string]int{}}
	rows, err := q.Query(ctx, ownerCensusProjectsSQL, owner)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		p := &projectSeats{}
		if err := rows.Scan(&p.ProjectID, &p.WorkspaceID, &p.WorkerSlots, &p.Open, &p.InUse, &p.AdmittedInUse,
			&p.Ready, &p.Queued, &p.Pending); err != nil {
			rows.Close()
			return nil, err
		}
		k.OwnerInUse += p.InUse
		k.Projects = append(k.Projects, p)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	frows, err := q.Query(ctx, ownerCensusFleetSQL, owner)
	if err != nil {
		return nil, err
	}
	for frows.Next() {
		var ws string
		var n int
		if err := frows.Scan(&ws, &n); err != nil {
			frows.Close()
			return nil, err
		}
		k.Fleet[ws] = n
	}
	frows.Close()
	if err := frows.Err(); err != nil {
		return nil, err
	}
	if err := q.QueryRow(ctx, instanceCensusSQL).Scan(&k.InstanceInUse); err != nil {
		return nil, err
	}
	return k, nil
}

// --- Physical verdicts -------------------------------------------------------

// physicalVerdict is one workspace's cached physical-gate answer: spawn
// admission (the pressure latch, the memory floor, the CRD backstop) and
// the suspension freeze. Computed BEFORE the owner lock (the CRD probe
// may take up to crdMemoryProbeBudget) and re-used for the decision.
type physicalVerdict struct {
	Deferred  bool
	Suspended bool
	Reason    string
}

func (v physicalVerdict) ok() bool { return !v.Deferred && !v.Suspended }

func (v physicalVerdict) level() string {
	if v.Deferred {
		return levelSpawnAdmission
	}
	return levelSuspended
}

func (s *Service) physicalFor(ctx context.Context, ws, projectID, taskID string) physicalVerdict {
	if deferred, reason := s.admissionDeferred(ctx, ws); deferred {
		s.logAdmissionDeferral(ctx, ws, projectID, taskID, reason)
		return physicalVerdict{Deferred: true, Reason: reason}
	}
	if s.workspaceSuspended(ctx, ws) {
		return physicalVerdict{Suspended: true, Reason: "the target workspace is suspended"}
	}
	return physicalVerdict{}
}

// --- Admit -------------------------------------------------------------------

type admitOrigin string

const (
	admitOriginDrive          admitOrigin = "drive"
	admitOriginHumanTaskStart admitOrigin = "human_task_start"
	admitOriginAgentTaskStart admitOrigin = "agent_task_start"
	admitOriginPendingExit    admitOrigin = "human_pending_exit" // M3
	admitOriginBounce         admitOrigin = "bounce"             // M4
	admitOriginDrift          admitOrigin = "drift"              // M5
	admitOriginRetraction     admitOrigin = "retraction"         // M8
)

type admitLock int

const (
	admitLockNone admitLock = iota // continuations: no admission lock (§4.6)
	admitLockHeld                  // the drive already holds it
	admitLockHTTP                  // request-scoped: semaphore + lock_timeout
)

// The binding levels a denial names.
const (
	levelInstance       = "instance"
	levelOwner          = "owner"
	levelProject        = "project"
	levelFleet          = "fleet"
	levelSpawnAdmission = "spawn_admission"
	levelSuspended      = "suspended"
	levelProjectClosed  = "project_closed"
	levelFairShare      = "fair_share"
)

type admitRequest struct {
	Owner     string
	ProjectID string
	Class     string
	Origin    admitOrigin
	Lock      admitLock
	// Physical is the target workspace's cached verdict; nil skips the
	// physical gates (M8 checks count caps only).
	Physical *physicalVerdict
	// FleetPhysical makes a full workspace fleet a physical gate (M5).
	FleetPhysical bool
	// Census is a census already read under the held lock (the drive).
	Census *ownerCensus
}

type admitDecision struct {
	Allow   bool
	Class   string
	Level   string
	Detail  string
	Census  *ownerCensus
	Evicted quotaEviction
	EvtEvt  Event
}

// continuationBound is §4.2 rule 4's per-level bound on in_use (all
// classes) a continuation may land under. The reserve (S4a) is not in
// S2, so the owner bound is C_O + 2.
func continuationBound(level string, cap int) int {
	if level == levelProject {
		return 2 * cap
	}
	return cap + 2
}

func (s *Service) deny(dec admitDecision, level, detail string) admitDecision {
	dec.Allow = false
	dec.Level = level
	dec.Detail = detail
	admissionDenials.WithLabelValues(level).Inc()
	return dec
}

// admitTx is Admit (design §4.4.4): the one admission decision. The
// caller owns the transaction (and, for M3/M8, already holds its task
// row; the lock order owner → workspace → rows holds because no advisory
// holder blocks on a row).
func (s *Service) admitTx(ctx context.Context, tx pgx.Tx, r admitRequest) (admitDecision, error) {
	if r.Lock == admitLockHTTP {
		if err := s.httpOwnerLock(ctx, tx, r.Owner); err != nil {
			return admitDecision{}, err
		}
	}
	k := r.Census
	if k == nil {
		var err error
		if k, err = ownerCensusQ(ctx, txQ{tx}, r.Owner); err != nil {
			return admitDecision{}, err
		}
	}
	dec := admitDecision{Class: r.Class, Census: k}
	ps := k.project(r.ProjectID)
	if ps == nil {
		return s.deny(dec, levelProjectClosed, "the project is not in its owner's census (deleted or re-owned)"), nil
	}
	checks := []struct {
		level  string
		inUse  int
		cap    int
		detail func() string
	}{
		{levelInstance, k.InstanceInUse, s.cfg.GlobalClaimCap, func() string {
			return fmt.Sprintf("instance at %d/%d", k.InstanceInUse, s.cfg.GlobalClaimCap)
		}},
		{levelOwner, k.OwnerInUse, s.cfg.UserClaimCap, func() string { return ownerHolders(k, s.cfg.UserClaimCap) }},
		{levelProject, ps.InUse, ps.WorkerSlots, func() string {
			return fmt.Sprintf("project at %d/%d worker_slots", ps.InUse, ps.WorkerSlots)
		}},
	}
	for _, c := range checks {
		if c.inUse < c.cap {
			continue
		}
		if r.Class == ClaimContinuation && c.inUse < continuationBound(c.level, c.cap) {
			continue
		}
		return s.deny(dec, c.level, c.detail()), nil
	}
	if r.Physical != nil {
		if !r.Physical.ok() {
			return s.deny(dec, r.Physical.level(), r.Physical.Reason), nil
		}
		if !ps.Open {
			return s.deny(dec, levelProjectClosed, "the project is inactive, paused or cooled down"), nil
		}
	}
	fleetFull := k.Fleet[ps.WorkspaceID] >= s.cfg.workerCapOrDefault()
	if r.FleetPhysical && fleetFull {
		return s.deny(dec, levelFleet, fmt.Sprintf("workspace fleet %d/%d", k.Fleet[ps.WorkspaceID], s.cfg.workerCapOrDefault())), nil
	}
	if r.Origin == admitOriginAgentTaskStart {
		if sib := unfairSibling(k, ps, s.cfg.UserClaimCap); sib != "" {
			return s.deny(dec, levelFairShare, sib), nil
		}
	}
	if fleetFull && (r.Origin == admitOriginPendingExit || r.Origin == admitOriginRetraction) {
		// §4.4.4 / should-fix 3: the returning sites never reach
		// claimInProject, so Admit runs the 12-21 eviction inline,
		// immediately before their own write.
		if err := s.workspaceFleetLock(ctx, tx, ps.WorkspaceID); err != nil {
			return admitDecision{}, err
		}
		v, evt, busy, err := s.evictSeatHolderTx(ctx, tx, ps.WorkspaceID)
		if err != nil {
			return admitDecision{}, err
		}
		if busy {
			return s.deny(dec, levelFleet, "workspace fleet full and every seat-holding worker is under a concurrent write — retry"), nil
		}
		dec.Evicted, dec.EvtEvt = v, evt
	}
	dec.Allow = true
	return dec, nil
}

// ownerHolders names who holds the owner's seats (G4).
func ownerHolders(k *ownerCensus, cap int) string {
	per := map[string]int{}
	for _, p := range k.Projects {
		if p.InUse > 0 {
			per[p.WorkspaceID] += p.InUse
		}
	}
	type h struct {
		ws string
		n  int
	}
	var hs []h
	for ws, n := range per {
		hs = append(hs, h{ws, n})
	}
	sort.Slice(hs, func(i, j int) bool {
		if hs[i].n != hs[j].n {
			return hs[i].n > hs[j].n
		}
		return hs[i].ws < hs[j].ws
	})
	parts := make([]string, 0, len(hs))
	for _, x := range hs {
		parts = append(parts, fmt.Sprintf("%s ×%d", short8(x.ws), x.n))
	}
	out := fmt.Sprintf("owner at %d/%d", k.OwnerInUse, cap)
	if len(parts) > 0 {
		out += ": " + strings.Join(parts, ", ")
	}
	return out
}

func short8(id string) string {
	if len(id) > 8 {
		return id[:8]
	}
	return id
}

// --- Shares (the narrow fairness belt, MF-1) ---------------------------------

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
		if remaining <= 1e-9 || len(unsat) == 0 || wsum <= 0 {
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

// unfairSibling is unfair() (design §4.4.4, MF-1): the target is refused
// only when, at some level on its path (owner → workspace → project), it
// is at or over its share while an eligible sibling is below its own.
// It returns the sibling it would starve ("" = fair). Sibling physical
// gates are not consulted (their verdicts are not cached at this site);
// a gated sibling is treated as eligible, the conservative direction for
// the sibling.
func unfairSibling(k *ownerCensus, target *projectSeats, ownerCap int) string {
	byWS := map[string][]*projectSeats{}
	var wsIDs []string
	for _, p := range k.Projects {
		if p.WorkspaceID == "" {
			continue
		}
		if _, ok := byWS[p.WorkspaceID]; !ok {
			wsIDs = append(wsIDs, p.WorkspaceID)
		}
		byWS[p.WorkspaceID] = append(byWS[p.WorkspaceID], p)
	}
	sort.Strings(wsIDs)
	wsDemand := func(ws string) int {
		d := 0
		for _, p := range byWS[ws] {
			d += p.demand()
		}
		return d
	}
	wsEligible := func(ws string) bool {
		for _, p := range byWS[ws] {
			if p.eligible() {
				return true
			}
		}
		return false
	}
	// Owner level: children are workspaces (weight 1).
	var kids []allocChild
	for _, ws := range wsIDs {
		kids = append(kids, allocChild{id: ws, demand: wsDemand(ws), weight: 1})
	}
	shares, ok := allocShares(float64(ownerCap), kids)
	tws := target.WorkspaceID
	if sib := starvedSibling(tws, k.workspaceInUse(tws), shares, ok, wsIDs, k.workspaceInUse, wsEligible); sib != "" {
		return fmt.Sprintf("workspace %s is at or over its share while workspace %s is below its own (next seat → %s)", short8(tws), short8(sib), short8(sib))
	}
	// Workspace level: children are the workspace's projects (weight
	// worker_slots), capacity the workspace's share.
	wsCap := 1.0
	if ok {
		wsCap = shares[tws]
	}
	var pkids []allocChild
	var pIDs []string
	inUse := map[string]int{}
	elig := map[string]bool{}
	for _, p := range byWS[tws] {
		pkids = append(pkids, allocChild{id: p.ProjectID, demand: p.demand(), weight: float64(p.WorkerSlots)})
		pIDs = append(pIDs, p.ProjectID)
		inUse[p.ProjectID] = p.InUse
		elig[p.ProjectID] = p.eligible()
	}
	pshares, pok := allocShares(wsCap, pkids)
	if sib := starvedSibling(target.ProjectID, target.InUse, pshares, pok, pIDs,
		func(id string) int { return inUse[id] }, func(id string) bool { return elig[id] }); sib != "" {
		return fmt.Sprintf("project %s is at or over its share while project %s is below its own (next seat → %s)", short8(target.ProjectID), short8(sib), short8(sib))
	}
	return ""
}

func starvedSibling(c string, cInUse int, shares map[string]float64, ok bool, ids []string,
	inUse func(string) int, eligible func(string) bool) string {
	atOrOver := func(id string, n int) bool {
		if !ok {
			return n >= 1
		}
		return float64(n) >= shares[id]-1e-9
	}
	below := func(id string) bool {
		if !ok {
			return inUse(id) == 0
		}
		return float64(inUse(id)) < shares[id]-1e-9
	}
	if !atOrOver(c, cInUse) {
		return ""
	}
	for _, d := range ids {
		if d != c && eligible(d) && below(d) {
			return d
		}
	}
	return ""
}

// --- The drive ---------------------------------------------------------------

// DriveOwner runs the owner-keyed drive (design §4.4.4) for one owner
// under the flat policy and returns the number of grants.
func (s *Service) DriveOwner(ctx context.Context, owner string) (int, error) {
	n, _, err := s.driveOwner(ctx, owner, "", 64, "")
	return n, err
}

// driveProjectFlat is DriveProject under the flat policy: the project
// maps to its owner and the whole owner subtree is driven.
func (s *Service) driveProjectFlat(ctx context.Context, projectID string) (int, error) {
	owner, _, err := ownerOfProject(ctx, s.q(), projectID)
	if err != nil || owner == "" {
		return 0, nil
	}
	n, _, err := s.driveOwner(ctx, owner, "", 64, projectID)
	return n, err
}

// claimNextFlat is ClaimNext under the flat policy: one owner-drive step
// restricted to the caller's workspace.
func (s *Service) claimNextFlat(ctx context.Context, workerID, workspaceID string) (*Claim, error) {
	owner := ownerOfWorkspace(ctx, s.q(), workspaceID)
	if owner == "" {
		return nil, ErrNoCandidate
	}
	_, c, err := s.driveOwner(ctx, owner, workspaceID, 1, "")
	if err != nil {
		return nil, err
	}
	if c == nil {
		return nil, ErrNoCandidate
	}
	return c, nil
}

// dispatchDriveFlat is the sweep backstop under the flat policy: every
// owner with demand or a dirty mark, at most 64 grants per sweep.
func (s *Service) dispatchDriveFlat(ctx context.Context) (int, error) {
	owners, err := s.driveOwners(ctx)
	if err != nil {
		return 0, err
	}
	const maxClaimsPerSweep = 64
	granted := 0
	for _, o := range owners {
		if granted >= maxClaimsPerSweep {
			s.markOwnerDirty(o, "")
			continue
		}
		n, _, err := s.driveOwner(ctx, o, "", maxClaimsPerSweep-granted, "")
		granted += n
		if err != nil {
			return granted, err
		}
	}
	return granted, nil
}

type driveStep struct {
	status string // busy | none | denied | skip | granted | regranted | continuation | escalated
	claim  *Claim
}

// driveOwner loops driveOwnerStep. restrictWS limits the pick to one
// workspace (ClaimNext); limit bounds the outcomes (grants, or for
// limit=1 the first outcome of any kind).
func (s *Service) driveOwner(ctx context.Context, owner, restrictWS string, limit int, pokeProject string) (int, *Claim, error) {
	wss, err := s.ownerWorkspaces(ctx, owner)
	if err != nil {
		return 0, nil, err
	}
	// The cached physical verdicts, computed outside the lock.
	phys := map[string]physicalVerdict{}
	closedWS := []string{} // never nil: a NULL array would read NOT (x = ANY(NULL)) as NULL
	for _, ws := range wss {
		v := s.physicalFor(ctx, ws, "", "")
		phys[ws] = v
		if !v.ok() {
			closedWS = append(closedWS, ws)
		}
	}
	st := &driveState{phys: phys, excluded: map[string]bool{}, closedWS: closedWS, skipPending: map[string]bool{}}
	granted := 0
	var first *Claim
	rolled := false
	for i := 0; i < 64 && granted < limit; i++ {
		step, err := s.driveOwnerStep(ctx, owner, restrictWS, st)
		if err != nil {
			return granted, first, err
		}
		switch step.status {
		case "busy":
			s.markOwnerDirty(owner, pokeProject)
			return granted, first, nil
		case "none":
			// The dispatcher-level DRR rollover, owner-wide: at-quota
			// epics with candidates reset once, then the pick re-runs.
			if !rolled && s.ownerAtQuotaCandidatesExist(ctx, owner, restrictWS) {
				rolled = true
				if err := s.resetOwnerDeficits(ctx, owner, restrictWS); err != nil {
					return granted, first, err
				}
				continue
			}
			return granted, first, nil
		case "denied":
			return granted, first, nil
		case "skip":
			continue
		}
		if first == nil {
			first = step.claim
		}
		if step.status != "escalated" {
			granted++
		}
		if limit == 1 {
			break
		}
	}
	return granted, first, nil
}

type driveState struct {
	phys        map[string]physicalVerdict
	excluded    map[string]bool // X: projects found empty or gated this drive
	closedWS    []string        // workspaces a physical gate closes
	skipPending map[string]bool // held continuations denied this drive
}

func (st *driveState) excludedList() []string {
	out := make([]string, 0, len(st.excluded))
	for id := range st.excluded {
		out = append(out, id)
	}
	return out
}

func (st *driveState) closeWorkspace(ws string) {
	st.closedWS = append(st.closedWS, ws)
}

// pickProjectSQL is S2's pick: the owner's eligible projects (open, a
// free slot on seatHeldWhere, a queued row or a DRR-eligible candidate),
// queued rows first, then the epic min-vft order the per-workspace drive
// used, across the owner's workspaces. The fleet cap is NOT a term (a
// full fleet evicts, §4.1). Fair-share pick is S3.
const pickProjectSQL = `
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
	                AND (t3.cooldown_until IS NULL OR t3.cooldown_until < now())))
	ORDER BY EXISTS (SELECT 1 FROM tasks tq WHERE tq.project_id = p.id
	                 AND tq.claim_admission = 'queued' AND tq.claim_token IS NOT NULL AND NOT tq.paused) DESC,
	         (SELECT min(e.vft) FROM epics e WHERE e.project_id = p.id AND e.status = 'active'
	          AND e.deficit < e.quantum
	          AND EXISTS (SELECT 1 FROM tasks t4 WHERE t4.epic_id = e.id
	                      AND t4.kind = 'story'
	                      AND t4.stage = 'backlog' AND NOT t4.is_blocked AND NOT t4.paused
	                      AND NOT t4.pending_input
	                      AND (t4.cooldown_until IS NULL OR t4.cooldown_until < now()))), p.id
	FOR UPDATE OF p SKIP LOCKED LIMIT 1`

// fpAdmitPick is the drive's per-pick fault seam (the empty-project
// exclusion pin counts its hits).
const fpAdmitPick = "admit.pick"

// driveOwnerStep is one DriveOwner iteration in its own transaction.
func (s *Service) driveOwnerStep(ctx context.Context, owner, restrictWS string, st *driveState) (driveStep, error) {
	tx, err := s.store.pool.Begin(ctx)
	if err != nil {
		return driveStep{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	ok, err := s.tryOwnerLock(ctx, tx, owner)
	if err != nil {
		return driveStep{}, err
	}
	if !ok {
		admissionLockBusy.WithLabelValues("drive").Inc()
		return driveStep{status: "busy"}, nil
	}
	k, err := ownerCensusQ(ctx, txQ{tx}, owner)
	if err != nil {
		return driveStep{}, err
	}

	// §4.2 rule 1: held continuations land ahead of new admissions.
	if step, handled, err := s.landHeldContinuationTx(ctx, tx, owner, restrictWS, k, st); err != nil || handled {
		return step, err
	}

	var projectID string
	if err := tx.QueryRow(ctx, pickProjectSQL, owner, restrictWS, st.excludedList(), st.closedWS).Scan(&projectID); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return driveStep{status: "none"}, tx.Commit(ctx)
		}
		return driveStep{}, err
	}
	if s.failpoint != nil {
		if ferr := s.failpoint(fpAdmitPick); ferr != nil {
			return driveStep{}, ferr
		}
	}
	ps := k.project(projectID)
	if ps == nil {
		st.excluded[projectID] = true
		return driveStep{status: "skip"}, nil
	}
	phys := st.phys[ps.WorkspaceID]
	dec, err := s.admitTx(ctx, tx, admitRequest{
		Owner: owner, ProjectID: projectID, Class: ClaimAdmitted, Origin: admitOriginDrive,
		Lock: admitLockHeld, Physical: &phys, Census: k,
	})
	if err != nil {
		return driveStep{}, err
	}
	if !dec.Allow {
		switch dec.Level {
		case levelInstance, levelOwner:
			return driveStep{status: "denied"}, nil // a count cap binds the whole subtree
		case levelSpawnAdmission, levelSuspended:
			st.closeWorkspace(ps.WorkspaceID)
		default:
			st.excluded[projectID] = true
		}
		return driveStep{status: "skip"}, nil
	}
	// The count-then-mint window's fault seams (the race pins): the
	// census is read and the decision made, under the owner lock.
	if s.failpoint != nil {
		if ferr := s.failpoint(fpClaimPreMint); ferr != nil {
			return driveStep{}, ferr
		}
		if ferr := s.failpoint(fpClaimPostCensus); ferr != nil {
			return driveStep{}, ferr
		}
	}
	r, err := s.claimInProject(ctx, tx, projectID, ps.WorkspaceID, "dispatch:"+ps.WorkspaceID)
	if err != nil {
		return driveStep{}, err
	}
	switch r.status {
	case "project_empty":
		_ = tx.Rollback(ctx)
		st.excluded[projectID] = true
		// Today's per-project rollover: a raced-away candidate resets
		// THAT project's deficits (the project stays excluded this drive).
		if err := s.resetDeficits(ctx, &projectID, ps.WorkspaceID); err != nil {
			return driveStep{}, err
		}
		return driveStep{status: "skip"}, nil
	case "fleet_busy":
		st.closeWorkspace(ps.WorkspaceID)
		return driveStep{status: "skip"}, nil
	case "escalated":
		return driveStep{status: "escalated", claim: r.claim}, nil // committed inside
	case "regranted":
		if err := s.commitPublishing(ctx, tx, r.events...); err != nil {
			return driveStep{}, err
		}
		s.afterEviction(ctx, r.evicted)
		t := s.mustTask(ctx, r.claim.TaskID)
		if t != nil {
			s.deliverToWorker(ctx, t, DirectiveResume)
		}
		r.claim.Task = t
		return driveStep{status: "regranted", claim: r.claim}, nil
	}
	// granted
	if err := s.commitPublishing(ctx, tx, r.events...); err != nil {
		return driveStep{}, err
	}
	s.afterEviction(ctx, r.evicted)
	s.spawnAfter(ctx, r.claim)
	r.claim.Task = s.mustTask(ctx, r.claim.TaskID)
	return driveStep{status: "granted", claim: r.claim}, nil
}

// afterEviction is the committed eviction's counter, WARN and archive
// intent (at the commit site — the quiet-gate churn rule).
func (s *Service) afterEviction(ctx context.Context, v quotaEviction) {
	if v.id == "" {
		return
	}
	quotaEvictions.Inc()
	slog.WarnContext(ctx, "board: worker quota eviction — the oldest seat-holding worker released (dispatch never blocks)",
		"task_id", v.id, "short_id", v.shortID, "project_id", v.project,
		"assignee", v.assignee, "attempts", v.attempts)
	s.archiveSessions(ctx, []sessionArchive{{
		taskID: v.id, taskShort: v.shortID, projectID: v.project,
		session: v.assignee, attempts: int(v.attempts), reason: ArchiveReasonQuota,
	}})
}

// heldContinuationSQL selects the owner's oldest held bounce (§4.2 rule
// 1/2): in_review, the reviewer's claim ended by the verdict
// (assignee_session cleared), continuation_pending_at set. A drift
// re-entry held at its gate keeps its assignee and is retried by rc2.
const heldContinuationSQL = `
	SELECT t.id FROM tasks t JOIN projects p ON p.id = t.project_id
	WHERE p.user_id = $1 AND ($2::text = '' OR p.target_workspace_id::text = $2::text)
	  AND t.stage = 'in_review' AND t.continuation_pending_at IS NOT NULL
	  AND t.claim_token IS NULL AND t.assignee_session IS NULL AND NOT t.paused
	  AND NOT (t.id::text = ANY($3::text[]))
	  AND NOT (p.target_workspace_id::text = ANY($4::text[]))
	ORDER BY t.continuation_pending_at, t.id
	FOR UPDATE OF t SKIP LOCKED LIMIT 1`

func (s *Service) landHeldContinuationTx(ctx context.Context, tx pgx.Tx, owner, restrictWS string, k *ownerCensus, st *driveState) (driveStep, bool, error) {
	skip := make([]string, 0, len(st.skipPending))
	for id := range st.skipPending {
		skip = append(skip, id)
	}
	var taskID string
	if err := tx.QueryRow(ctx, heldContinuationSQL, owner, restrictWS, skip, st.closedWS).Scan(&taskID); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return driveStep{}, false, nil
		}
		return driveStep{}, false, err
	}
	cur, err := s.store.taskForUpdate(ctx, tx, taskID)
	if err != nil {
		return driveStep{}, false, err
	}
	ps := k.project(cur.ProjectID)
	if ps == nil {
		st.skipPending[taskID] = true
		return driveStep{status: "skip"}, true, nil
	}
	imp := s.bounceTarget(ctx, tx, cur)
	credit, err := continuationCreditTx(ctx, tx, taskID)
	if err != nil {
		return driveStep{}, false, err
	}
	class := ClaimAdmitted
	if imp != "" {
		class = continuationClass(credit)
	}
	phys := st.phys[ps.WorkspaceID]
	dec, err := s.admitTx(ctx, tx, admitRequest{
		Owner: owner, ProjectID: cur.ProjectID, Class: class, Origin: admitOriginBounce,
		Lock: admitLockHeld, Physical: &phys, Census: k,
	})
	if err != nil {
		return driveStep{}, false, err
	}
	if !dec.Allow {
		st.skipPending[taskID] = true
		_ = tx.Rollback(ctx)
		return driveStep{status: "skip"}, true, nil
	}
	sys := Actor{Kind: ActorSystem, Surface: "engine"}
	resulting, n, err := s.bounceTxClass(ctx, tx, taskID, imp, sys, class)
	if err != nil {
		var g *GuardError
		if errors.As(err, &g) {
			st.skipPending[taskID] = true
			_ = tx.Rollback(ctx)
			return driveStep{status: "skip"}, true, nil
		}
		return driveStep{}, false, err
	}
	if err := writeTransition(ctx, txQ{tx}, taskID, StageInReview, resulting, "", sys); err != nil {
		return driveStep{}, false, err
	}
	evt, err := recordEventTx(ctx, tx, cur.ProjectID, "engine:continuation_landed:"+taskID+":"+uuidNew(), "continuation_landed",
		"task", taskID, sys, map[string]any{"task_id": taskID, "class": class})
	if err != nil {
		return driveStep{}, false, err
	}
	if err := s.commitPublishing(ctx, tx, evt); err != nil {
		return driveStep{}, false, err
	}
	n.fire(ctx, s)
	c := &Claim{TaskID: taskID, ShortID: cur.ShortID, ProjectID: cur.ProjectID, EpicID: cur.EpicID,
		ClaimToken: n.token, WorkspaceID: ps.WorkspaceID, Task: s.mustTask(ctx, taskID)}
	return driveStep{status: "continuation", claim: c}, true, nil
}

// bounceTarget resolves the bounce's re-dispatch target: the captured
// implementer, or "" when it is provably dead (the fresh-spawn fallback).
func (s *Service) bounceTarget(ctx context.Context, tx pgx.Tx, cur *Task) string {
	imp := bounceImplementer(cur)
	if imp == "" {
		return ""
	}
	var bws string
	if err := tx.QueryRow(ctx, `SELECT COALESCE(target_workspace_id::text,'') FROM projects WHERE id=$1`, cur.ProjectID).Scan(&bws); err == nil && s.bounceImplementerGone(ctx, txQ{tx}, bws, imp) {
		slog.WarnContext(ctx, "board: bounce implementer is provably dead — the re-claim falls back to a fresh worker spawn (never a workerless claim on a timer)",
			"task_id", cur.ID, "implementer", imp)
		return ""
	}
	return imp
}

// ownerAtQuotaCandidatesExist / resetOwnerDeficits are the owner-wide
// form of the dispatcher-level DRR rollover.
func (s *Service) ownerAtQuotaCandidatesExist(ctx context.Context, owner, restrictWS string) bool {
	var exists bool
	_ = s.q().QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM epics e
			JOIN projects p ON p.id = e.project_id
			JOIN tasks t ON t.epic_id = e.id
			WHERE p.user_id = $1 AND p.status='active'
			  AND ($2::text = '' OR p.target_workspace_id::text = $2::text)
			  AND e.status='active' AND e.deficit >= e.quantum
			  AND t.kind='story'
			  AND t.stage='backlog' AND NOT t.is_blocked
			  AND (t.cooldown_until IS NULL OR t.cooldown_until < now()))`, owner, restrictWS).Scan(&exists)
	return exists
}

func (s *Service) resetOwnerDeficits(ctx context.Context, owner, restrictWS string) error {
	_, err := s.q().Exec(ctx, `
		UPDATE epics e SET deficit=0 FROM projects p
		WHERE e.project_id=p.id AND e.deficit > 0
		  AND p.user_id=$1 AND p.status='active'
		  AND ($2::text = '' OR p.target_workspace_id::text = $2::text)`, owner, restrictWS)
	return err
}

// --- Mint-site adapters (the call sites outside this file stay
// owner-free) ------------------------------------------------------------------

// taskStartAdmitTx is M2 under the flat policy: the owner lock (HTTP),
// then Admit under it — closing the unlocked pre-flight race (§1.3.2).
// Human task_start has no fairness belt; agent task_start (workers
// delegate as the owner, R7) passes the narrow belt.
func (s *Service) taskStartAdmitTx(ctx context.Context, tx pgx.Tx, actor Actor, p *Project, taskID string) error {
	origin := admitOriginHumanTaskStart
	if actor.Surface == SurfaceAgent || actor.Surface == SurfaceAgentManager {
		origin = admitOriginAgentTaskStart
	}
	phys := physicalVerdict{} // the pre-flight already consulted spawn admission and suspension
	dec, err := s.admitTx(ctx, tx, admitRequest{
		Owner: p.UserID, ProjectID: p.ID, Class: ClaimAdmitted, Origin: origin,
		Lock: admitLockHTTP, Physical: &phys,
	})
	if err != nil {
		return err
	}
	if dec.Allow {
		return nil
	}
	if dec.Level == levelFairShare {
		return &GuardError{Code: GuardConcurrency, Detail: "fair_share: " + dec.Detail + " — the task stays ready; the drive serves the starved sibling first"}
	}
	return &GuardError{Code: GuardConcurrency, Detail: "concurrency limit reached (" + dec.Level + ": " + dec.Detail + ") — the task stays ready; retry when a claim completes"}
}

// pendingExitAdmitTx is M3 under the flat policy: a re-admission through
// every count cap (now including the owner level) and the physical
// gates; at a full fleet it evicts inline. allow=false is the graceful
// degrade (the flag clears, the row parks ready).
func (s *Service) pendingExitAdmitTx(ctx context.Context, tx pgx.Tx, cur *Task, n *nudge) (bool, error) {
	owner, ws, err := ownerOfProject(ctx, txQ{tx}, cur.ProjectID)
	if err != nil {
		return false, err
	}
	phys := s.physicalFor(ctx, ws, cur.ProjectID, cur.ID)
	dec, err := s.admitTx(ctx, tx, admitRequest{
		Owner: owner, ProjectID: cur.ProjectID, Class: ClaimAdmitted, Origin: admitOriginPendingExit,
		Lock: admitLockHTTP, Physical: &phys,
	})
	if err != nil {
		return false, err
	}
	if !dec.Allow {
		slog.WarnContext(ctx, "board: pending resume re-claim deferred — admission denied (the row parks ready; the drive re-claims when a seat frees)",
			"task_id", cur.ID, "project_id", cur.ProjectID, "binding_level", dec.Level, "detail", dec.Detail)
		return false, nil
	}
	n.carryEviction(dec)
	return true, nil
}

// retractionAdmitTx is M8 under the flat policy: count caps only (no
// physical gate, no fairness belt — the worker is mid-turn and reclaims
// the seat its own park released). At a full fleet it evicts inline.
func (s *Service) retractionAdmitTx(ctx context.Context, tx pgx.Tx, cur *Task, n *nudge) (admitDecision, error) {
	owner, _, err := ownerOfProject(ctx, txQ{tx}, cur.ProjectID)
	if err != nil {
		return admitDecision{}, err
	}
	dec, err := s.admitTx(ctx, tx, admitRequest{
		Owner: owner, ProjectID: cur.ProjectID, Class: ClaimAdmitted, Origin: admitOriginRetraction,
		Lock: admitLockHTTP,
	})
	if err != nil {
		return admitDecision{}, err
	}
	if dec.Allow {
		n.carryEviction(dec)
	}
	return dec, nil
}

// bounceAdmitTx is M4 under the flat policy: a continuation when the
// story holds its credit and the implementer is alive (no admission
// lock, count caps within the §4.2 bounds, physical gates bind); a
// gated admission otherwise (the second bounce, the dead-implementer
// fallback).
func (s *Service) bounceAdmitTx(ctx context.Context, tx pgx.Tx, cur *Task, imp string) (admitDecision, error) {
	owner, ws, err := ownerOfProject(ctx, txQ{tx}, cur.ProjectID)
	if err != nil {
		return admitDecision{}, err
	}
	credit, err := continuationCreditTx(ctx, tx, cur.ID)
	if err != nil {
		return admitDecision{}, err
	}
	class := ClaimAdmitted
	lock := admitLockHTTP
	if imp != "" && credit {
		class, lock = ClaimContinuation, admitLockNone
	}
	phys := s.physicalFor(ctx, ws, cur.ProjectID, cur.ID)
	return s.admitTx(ctx, tx, admitRequest{
		Owner: owner, ProjectID: cur.ProjectID, Class: class, Origin: admitOriginBounce,
		Lock: lock, Physical: &phys,
	})
}

// driftAdmitTx is M5 under the flat policy: a continuation (or, without
// credit, an admission taken under a try-lock) whose physical gates
// include a full workspace fleet. A denial marks the row
// continuation_pending (rc2 retries it every sweep).
func (s *Service) driftAdmitTx(ctx context.Context, tx pgx.Tx, taskID, projectID string) (bool, string, error) {
	owner, ws, err := ownerOfProject(ctx, txQ{tx}, projectID)
	if err != nil {
		return false, "", err
	}
	credit, err := continuationCreditTx(ctx, tx, taskID)
	if err != nil {
		return false, "", err
	}
	class := continuationClass(credit)
	lock := admitLockNone
	if class == ClaimAdmitted {
		ok, err := s.tryOwnerLock(ctx, tx, owner)
		if err != nil {
			return false, "", err
		}
		if !ok {
			admissionLockBusy.WithLabelValues("drive").Inc()
			return false, class, nil
		}
		lock = admitLockHeld
	}
	phys := s.physicalFor(ctx, ws, projectID, taskID)
	dec, err := s.admitTx(ctx, tx, admitRequest{
		Owner: owner, ProjectID: projectID, Class: class, Origin: admitOriginDrift,
		Lock: lock, Physical: &phys, FleetPhysical: true,
	})
	if err != nil {
		return false, "", err
	}
	if !dec.Allow {
		if _, err := tx.Exec(ctx, `
			UPDATE tasks SET continuation_pending_at = COALESCE(continuation_pending_at, now()), updated_at = now()
			WHERE id = $1 AND stage = 'in_review'`, taskID); err != nil {
			return false, "", err
		}
		slog.WarnContext(ctx, "board: drift re-entry held — continuation_pending (rc2 retries each sweep)",
			"task_id", taskID, "project_id", projectID, "binding_level", dec.Level, "detail", dec.Detail)
		return false, class, nil
	}
	return true, class, nil
}

// recordCouplingResumeTx is M7's accounting (an accounted continuation,
// never refused, no lock): a resume that lands with a level ABOVE its
// cap — the owner, the instance, the project dial or the workspace
// fleet — ticks continuation_overshoot_total for that level (§4.2; the
// owner decision 9 revisit trigger keys on level="owner"). Nothing new
// is admitted at that level until it drains; at the fleet the sweep's
// rcQuotaEvictions removes the surplus.
func (s *Service) recordCouplingResumeTx(ctx context.Context, tx pgx.Tx, projectID string) error {
	owner, ws, err := ownerOfProject(ctx, txQ{tx}, projectID)
	if err != nil {
		return err
	}
	k, err := ownerCensusQ(ctx, txQ{tx}, owner)
	if err != nil {
		return err
	}
	ps := k.project(projectID)
	if ps == nil {
		return nil
	}
	if k.InstanceInUse > s.cfg.GlobalClaimCap {
		continuationOvershoot.WithLabelValues(levelInstance).Inc()
	}
	if k.OwnerInUse > s.cfg.UserClaimCap {
		continuationOvershoot.WithLabelValues(levelOwner).Inc()
	}
	if ps.InUse > ps.WorkerSlots {
		continuationOvershoot.WithLabelValues(levelProject).Inc()
	}
	if k.Fleet[ws] > s.cfg.workerCapOrDefault() {
		continuationOvershoot.WithLabelValues(levelFleet).Inc()
	}
	return nil
}

// carryEviction moves an inline eviction's audit event and post-commit
// effects onto the caller's nudge.
func (n *nudge) carryEviction(dec admitDecision) {
	if dec.Evicted.id == "" {
		return
	}
	n.events = append(n.events, dec.EvtEvt)
	n.evicted = append(n.evicted, dec.Evicted)
}

// bounceFlatTx is the fail-verdict / manager bounce under the flat
// policy (M4). Allowed: bounceTx mints with the decided class. Denied: a
// verdict bounce is HELD — the reviewer's claim ends (no strike), the
// row stays in_review with continuation_pending_at set, and the drive
// lands it when the gate opens; a manager bounce is a loud 409 to its
// live caller. Returns the original implementer for the archive rule.
func (s *Service) bounceFlatTx(ctx context.Context, tx pgx.Tx, actor Actor, cur *Task, verdictBounce bool) (string, nudge, string, error) {
	origImp := bounceImplementer(cur)
	imp := s.bounceTarget(ctx, tx, cur)
	dec, err := s.bounceAdmitTx(ctx, tx, cur, imp)
	if err != nil {
		return "", nudge{}, origImp, err
	}
	if dec.Allow {
		resulting, n, err := s.bounceTxClass(ctx, tx, cur.ID, imp, actor, dec.Class)
		return resulting, n, origImp, err
	}
	if !verdictBounce {
		return "", nudge{}, origImp, &GuardError{Code: GuardBackpressure,
			Detail: "the bounce re-claim is held by admission (" + dec.Level + ": " + dec.Detail + ") — the row stays in_review; retry when a claim completes, or record a fail verdict (held continuations land automatically)"}
	}
	tag, err := tx.Exec(ctx, `
		UPDATE tasks SET claim_token=NULL, claim_admission=NULL, admission_queued_at=NULL,
			lease_expires_at=NULL, assignee_session=NULL, claim_persona=NULL, claim_incremented_attempts=false,
			nudge_id=NULL, nudged_at=NULL, continuation_pending_at=now(), updated_at=now()
		WHERE id=$1 AND stage='in_review' AND NOT paused`, cur.ID)
	if err != nil {
		return "", nudge{}, origImp, err
	}
	if tag.RowsAffected() == 0 {
		return "", nudge{}, origImp, &GuardError{Code: GuardStage, Detail: "row moved, paused, or terminal — the write is a no-op"}
	}
	evt, err := recordEventTx(ctx, tx, cur.ProjectID, "engine:continuation_pending:"+cur.ID+":"+uuidNew(), "continuation_pending",
		"task", cur.ID, actor, map[string]any{"task_id": cur.ID, "binding_level": dec.Level, "detail": dec.Detail,
			"note": "the fail verdict landed; the bounce waits for its gate and the drive lands it (design 0082 §4.2 rule 1)"})
	if err != nil {
		return "", nudge{}, origImp, err
	}
	slog.WarnContext(ctx, "board: bounce held — continuation_pending (the verdict committed; the drive lands it when the gate opens)",
		"task_id", cur.ID, "project_id", cur.ProjectID, "binding_level", dec.Level, "detail", dec.Detail)
	return StageInReview, nudge{events: []Event{evt}, pokeProjects: []string{cur.ProjectID}}, origImp, nil
}

// retractOrQueueTx runs M8's admission. queued=true: the row is now
// queued (claim_admission='queued', still parked), the post-commit abort
// is armed on n, and res carries the non-retryable refusal.
func (s *Service) retractOrQueueTx(ctx context.Context, tx pgx.Tx, cur *Task, n *nudge, res *moveStageResult) (bool, error) {
	dec, err := s.retractionAdmitTx(ctx, tx, cur, n)
	if err != nil {
		return false, err
	}
	if dec.Allow {
		return false, nil
	}
	tag, err := tx.Exec(ctx, `
		UPDATE tasks SET claim_admission='queued', admission_queued_at=COALESCE(admission_queued_at, now()), updated_at=now()
		WHERE id=$1 AND pending_input AND claim_token=$2::uuid`, cur.ID, cur.ClaimToken)
	if err != nil {
		return false, err
	}
	if tag.RowsAffected() == 0 {
		return false, &GuardError{Code: GuardStage, Detail: "the row moved or was already unflagged — server-arbitrated refusal"}
	}
	evt, err := recordEventTx(ctx, tx, cur.ProjectID, "engine:admission_queued:"+cur.ID+":"+uuidNew(), "admission_queued",
		"task", cur.ID, Actor{Kind: ActorSystem, Surface: "engine"},
		map[string]any{"task_id": cur.ID, "binding_level": dec.Level, "detail": dec.Detail, "origin": "retraction"})
	if err != nil {
		return false, err
	}
	n.events = append(n.events, evt)
	n.taskID = cur.ID
	n.abortOnly = cur.AssigneeSession
	res.postCommitErr = &GuardError{Code: GuardBackpressure,
		Detail: "queued: end your turn; a RESUME follows — do not retry (" + dec.Level + ": " + dec.Detail + "). Your claim and session are kept; the board resumes this story when a seat frees."}
	return true, nil
}

func boolSQL(b bool) string {
	if b {
		return "true"
	}
	return "false"
}
