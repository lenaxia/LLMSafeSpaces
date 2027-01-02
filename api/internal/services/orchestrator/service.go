// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/lenaxia/llmsafespaces/pkg/board"
)

// Backend is the pointer store (Store in production; a fake in tests).
type Backend interface {
	Get(ctx context.Context, workspaceID string) (State, error)
	CAS(ctx context.Context, workspaceID string, expected, next Pointer, note string) (bool, Pointer, error)
	ResolveSession(ctx context.Context, workspaceID, ref string) (string, error)
	Ineligible(ctx context.Context, workspaceID, sessionID string) (string, error)
	MostRecentEligible(ctx context.Context, workspaceID string) (string, error)
	WorkspaceRoleSlug(ctx context.Context, workspaceID string) (string, error)
	IsTombstoned(ctx context.Context, workspaceID, sessionID string) (bool, error)
	ShortIDOf(ctx context.Context, workspaceID, sessionID string) (string, error)
}

// Provisioner creates a fresh top-level session on the workspace's bound
// harness and registers it in the session index; it returns the harness
// session id. The workspace must be running.
type Provisioner func(ctx context.Context, workspaceID string) (string, error)

// Verdict is the identity plane's by-key probe answer.
type Verdict int

const (
	// Indeterminate: harness down, a timeout, a 5xx. Never acted on.
	Indeterminate Verdict = iota
	// Present: the harness holds the session.
	Present
	// Gone: the harness's definitive not-found.
	Gone
)

// Prober probes one session by id in the workspace's harness.
type Prober func(ctx context.Context, workspaceID, sessionID string) Verdict

// Notes: how the pointer last moved.
const (
	NoteDesignated  = "designated"  // backfill picked an existing session
	NoteProvisioned = "provisioned" // a fresh session was created for it
	NoteHealed      = "healed"      // the previous session was lost; re-provisioning
	NoteMoved       = "moved"       // session_set_orchestrator / successor=
	NoteReplaced    = "replaced"    // replace=fresh on delete/archive
)

// Typed errors. Handlers map them to the wire codes named in Code().
var (
	ErrNeedsDecision = errors.New("orchestrator_delete_needs_decision")
	ErrChanged       = errors.New("orchestrator_changed")
	ErrIneligible    = errors.New("orchestrator_ineligible")
	ErrPending       = errors.New("orchestrator_pending")
	ErrProvision     = errors.New("orchestrator_provision_failed")
	ErrForbidden     = errors.New("orchestrator_forbidden")
)

// Error carries the typed code plus its details.
type Error struct {
	Kind    error
	Reason  string // ErrIneligible's reason
	Current string // the pointer's current value (ErrChanged / ErrNeedsDecision)
	Cause   error
}

func (e *Error) Error() string {
	msg := e.Kind.Error()
	if e.Reason != "" {
		msg += ": " + e.Reason
	}
	if e.Cause != nil {
		msg += ": " + e.Cause.Error()
	}
	return msg
}

func (e *Error) Unwrap() error { return e.Kind }

// Code is the wire code.
func (e *Error) Code() string { return e.Kind.Error() }

// Service is the pointer's logic: designation, the guarded delete, the
// cleanup guard and the converge pass.
type Service struct {
	backend   Backend
	provision Provisioner
	probe     Prober
	now       func() time.Time

	// ProbeEvery throttles the converge pass's by-key probe of the
	// pointer session (one harness read per workspace per interval).
	ProbeEvery time.Duration

	mu        sync.Mutex
	wsLocks   map[string]*sync.Mutex
	lastProbe map[string]time.Time
}

// New builds the service. provision and probe may be nil (the converge
// pass then only designates; replace=fresh is refused).
func New(backend Backend, provision Provisioner, probe Prober) *Service {
	return &Service{
		backend:    backend,
		provision:  provision,
		probe:      probe,
		now:        time.Now,
		ProbeEvery: 10 * time.Minute,
		wsLocks:    map[string]*sync.Mutex{},
		lastProbe:  map[string]time.Time{},
	}
}

// SetProvisioner wires the provisioner after construction.
func (s *Service) SetProvisioner(p Provisioner) { s.provision = p }

// SetProber wires the prober after construction.
func (s *Service) SetProber(p Prober) { s.probe = p }

// wsLock serializes this replica's pointer writes per workspace, so two
// local passes never both provision. Cross-replica safety is the CAS.
func (s *Service) wsLock(workspaceID string) *sync.Mutex {
	s.mu.Lock()
	defer s.mu.Unlock()
	l, ok := s.wsLocks[workspaceID]
	if !ok {
		l = &sync.Mutex{}
		s.wsLocks[workspaceID] = l
	}
	return l
}

// Get reads the pointer state.
func (s *Service) Get(ctx context.Context, workspaceID string) (State, error) {
	return s.backend.Get(ctx, workspaceID)
}

// Current returns the designated session id ("" when unset/pending).
func (s *Service) Current(ctx context.Context, workspaceID string) (string, error) {
	st, err := s.backend.Get(ctx, workspaceID)
	if err != nil {
		return "", err
	}
	return st.Pointer.SessionID(), nil
}

// IsOrchestrator is the automatic-cleanup guard. It FAILS CLOSED: when
// the pointer can't be read it answers true, so the cleanup skips the
// session this pass rather than risk deleting the orchestrator.
func (s *Service) IsOrchestrator(ctx context.Context, workspaceID, sessionID string) bool {
	if s == nil || sessionID == "" {
		return false
	}
	st, err := s.backend.Get(ctx, workspaceID)
	if errors.Is(err, ErrWorkspaceNotFound) {
		return false
	}
	if err != nil {
		return true
	}
	cur := st.Pointer.SessionID()
	if cur == "" {
		return false
	}
	if cur == sessionID {
		return true
	}
	// The caller may hold the short id (phrase) rather than the harness id.
	raw, err := s.backend.ResolveSession(ctx, workspaceID, sessionID)
	if err != nil {
		return true
	}
	return raw == cur
}

// ShortID returns the session's short id ("" when unminted or unknown).
func (s *Service) ShortID(ctx context.Context, workspaceID, sessionID string) string {
	short, err := s.backend.ShortIDOf(ctx, workspaceID, sessionID)
	if err != nil {
		return ""
	}
	return short
}

// Resolve maps a session ref (id or short id) in this workspace to its
// harness id; "" when unknown.
func (s *Service) Resolve(ctx context.Context, workspaceID, ref string) (string, error) {
	return s.backend.ResolveSession(ctx, workspaceID, ref)
}

// Set is session_set_orchestrator: CAS the pointer to sessionID. expected
// is the caller's view of the current pointer ("" = no precondition:
// whatever it is now). Setting the current value is a no-op.
func (s *Service) Set(ctx context.Context, workspaceID, sessionID, expected string) error {
	l := s.wsLock(workspaceID)
	l.Lock()
	defer l.Unlock()
	return s.setLocked(ctx, workspaceID, sessionID, expected, NoteMoved)
}

func (s *Service) setLocked(ctx context.Context, workspaceID, sessionID, expected, note string) error {
	st, err := s.backend.Get(ctx, workspaceID)
	if err != nil {
		return err
	}
	cur := st.Pointer
	if cur.SessionID() == sessionID {
		return nil
	}
	if expected != "" && cur.Value != expected {
		return &Error{Kind: ErrChanged, Current: cur.Value}
	}
	reason, err := s.backend.Ineligible(ctx, workspaceID, sessionID)
	if err != nil {
		return err
	}
	if reason != "" {
		return &Error{Kind: ErrIneligible, Reason: reason}
	}
	ok, now, err := s.backend.CAS(ctx, workspaceID, cur, SessionPointer(sessionID), note)
	if err != nil {
		return err
	}
	if !ok {
		return &Error{Kind: ErrChanged, Current: now.Value}
	}
	return nil
}

// Decision is the delete/archive caller's choice for the orchestrator.
type Decision struct {
	Successor    string // a session ref: the role moves there first
	ReplaceFresh bool   // provision a new orchestrator first
}

// GuardRemoval runs BEFORE a user delete or archive of sessionID. A
// non-orchestrator session needs no decision (nil). The orchestrator's
// needs one: successor (CAS to it, then the caller removes) or
// replace=fresh (provision, CAS to the new session, then the caller
// removes). The order is the invariant: the workspace is never without
// one. Without a decision: ErrNeedsDecision.
func (s *Service) GuardRemoval(ctx context.Context, workspaceID, sessionID string, d Decision) error {
	if s == nil {
		return nil
	}
	l := s.wsLock(workspaceID)
	l.Lock()
	defer l.Unlock()
	st, err := s.backend.Get(ctx, workspaceID)
	if errors.Is(err, ErrWorkspaceNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if st.Pointer.SessionID() != sessionID {
		return nil
	}
	switch {
	case d.Successor != "":
		succ, err := s.backend.ResolveSession(ctx, workspaceID, d.Successor)
		if err != nil {
			return err
		}
		if succ == "" {
			return &Error{Kind: ErrIneligible, Reason: ReasonNotFound}
		}
		if succ == sessionID {
			return &Error{Kind: ErrIneligible, Reason: "successor_is_the_session_being_removed"}
		}
		return s.setLocked(ctx, workspaceID, succ, sessionID, NoteMoved)
	case d.ReplaceFresh:
		if s.provision == nil {
			return &Error{Kind: ErrProvision, Cause: errors.New("provisioning unavailable")}
		}
		n, err := s.provision(ctx, workspaceID)
		if err != nil {
			return &Error{Kind: ErrProvision, Cause: err}
		}
		ok, now, err := s.backend.CAS(ctx, workspaceID, st.Pointer, SessionPointer(n), NoteReplaced)
		if err != nil {
			return err
		}
		if !ok {
			return &Error{Kind: ErrChanged, Current: now.Value}
		}
		return nil
	}
	return &Error{Kind: ErrNeedsDecision, Current: sessionID}
}

// Outcome is one converge pass's disposition (metrics/logging).
type Outcome string

const (
	OutcomeNoop        Outcome = "noop"
	OutcomeDesignated  Outcome = "designated"
	OutcomeProvisioned Outcome = "provisioned"
	OutcomeHealing     Outcome = "healing"
	OutcomePending     Outcome = "pending"
	OutcomeLostCAS     Outcome = "lost_cas"
)

// Converge is the lifecycle pass for one RUNNING workspace:
//
//   - unset (pre-release workspace): designate the most recently active
//     eligible session when the workspace role is Orchestrator, else go
//     pending (a fresh session is provisioned);
//   - pending: provision, then CAS pending -> it; a failed provision
//     stays pending and the next pass retries;
//   - set: heal ONLY on a definitive loss (a durable tombstone, or the
//     harness's by-key not-found); an indeterminate probe never heals.
func (s *Service) Converge(ctx context.Context, workspaceID string) (Outcome, error) {
	l := s.wsLock(workspaceID)
	l.Lock()
	defer l.Unlock()
	st, err := s.backend.Get(ctx, workspaceID)
	if err != nil {
		return OutcomeNoop, err
	}
	p := st.Pointer
	if !p.Valid {
		slug, err := s.backend.WorkspaceRoleSlug(ctx, workspaceID)
		if err != nil {
			return OutcomeNoop, err
		}
		if slug == board.OrchestratorRoleSlug {
			cand, err := s.backend.MostRecentEligible(ctx, workspaceID)
			if err != nil {
				return OutcomeNoop, err
			}
			if cand != "" {
				ok, _, err := s.backend.CAS(ctx, workspaceID, Unset, SessionPointer(cand), NoteDesignated)
				if err != nil {
					return OutcomeNoop, err
				}
				if !ok {
					return OutcomeLostCAS, nil
				}
				return OutcomeDesignated, nil
			}
		}
		ok, _, err := s.backend.CAS(ctx, workspaceID, Unset, PendingPointer, "")
		if err != nil {
			return OutcomeNoop, err
		}
		if !ok {
			return OutcomeLostCAS, nil
		}
		p = PendingPointer
	}
	if p.IsPending() {
		return s.provisionPendingLocked(ctx, workspaceID, st.Note)
	}
	sid := p.SessionID()
	tomb, err := s.backend.IsTombstoned(ctx, workspaceID, sid)
	if err != nil {
		return OutcomeNoop, err
	}
	lost := tomb
	if !lost && s.probe != nil && s.probeDue(workspaceID) {
		lost = s.probe(ctx, workspaceID, sid) == Gone
	}
	if !lost {
		return OutcomeNoop, nil
	}
	ok, _, err := s.backend.CAS(ctx, workspaceID, p, PendingPointer, NoteHealed)
	if err != nil {
		return OutcomeNoop, err
	}
	if !ok {
		return OutcomeLostCAS, nil
	}
	if _, err := s.provisionPendingLocked(ctx, workspaceID, NoteHealed); err != nil {
		return OutcomeHealing, err
	}
	return OutcomeHealing, nil
}

func (s *Service) provisionPendingLocked(ctx context.Context, workspaceID, prevNote string) (Outcome, error) {
	if s.provision == nil {
		return OutcomePending, nil
	}
	n, err := s.provision(ctx, workspaceID)
	if err != nil {
		return OutcomePending, fmt.Errorf("orchestrator: provision: %w", err)
	}
	note := NoteProvisioned
	if prevNote == NoteHealed {
		note = NoteHealed
	}
	ok, _, err := s.backend.CAS(ctx, workspaceID, PendingPointer, SessionPointer(n), note)
	if err != nil {
		return OutcomePending, err
	}
	if !ok {
		// Another writer (an explicit set, another replica) won: the
		// fresh session stays as a plain session.
		return OutcomeLostCAS, nil
	}
	return OutcomeProvisioned, nil
}

func (s *Service) probeDue(workspaceID string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	if last, ok := s.lastProbe[workspaceID]; ok && now.Sub(last) < s.ProbeEvery {
		return false
	}
	s.lastProbe[workspaceID] = now
	return true
}
