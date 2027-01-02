// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package board

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Option configures a Service (functional options, constructed at boot).
type Option func(*Service)

// WithEventPublisher installs the §4.6 post-commit event projection
// (SSE fan-out). See EventPublisher.
func WithEventPublisher(pub EventPublisher) Option {
	return func(s *Service) { s.publisher = pub }
}

// WithFailpoint installs the fault seam (kill-tests).
func WithFailpoint(fp Failpoint) Option {
	return func(s *Service) { s.failpoint = fp }
}

// WithWorkerSpawner installs the fresh-worker spawn seam (ruling R9:
// claim-then-spawn; spawn failure never revokes the claim — the lease
// lapse path heals).
func WithWorkerSpawner(sp WorkerSpawner) Option {
	return func(s *Service) { s.spawner = sp }
}

// WithWorkerAborter installs the abort seam (delete of an in-flight
// claim, superseded-claim cleanup).
func WithWorkerAborter(ab WorkerAborter) Option {
	return func(s *Service) { s.aborter = ab }
}

// WithWorkerMessenger installs the engine→session directive seam
// (#1747 pause-must-pause): halt/resume delivery to in-flight workers
// rides the SAME orchestrator↔worker message machinery the platform
// already uses (the spawner's transport, existing-session spec) — no
// new transport.
func WithWorkerMessenger(m WorkerMessenger) Option {
	return func(s *Service) { s.messenger = m }
}

// WithLivenessSource installs the seamless lease's observation seam
// (000050). Nil (or absent) resolves to NilLiveness — the inert
// contract: no observation, no renewal, no nudge; wall-clock semantics.
func WithLivenessSource(src AssigneeLivenessSource) Option {
	return func(s *Service) { s.lives = src }
}

// WithNudgeSender installs the lease-nudge sentinel's delivery seam
// (000050). Nil = the nudge ladder is inert; expiry with no movement
// falls to the wall-clock reclaim path.
func WithNudgeSender(n NudgeSender) Option {
	return func(s *Service) { s.nudger = n }
}

// WithLeaseEventSink installs the seamless lease's observation-plane
// projection (design 0072 S4): the ladder's post-commit decisions —
// renewals (which rung), wedge verdicts (evidence), reclaims (reason)
// — reported to the sink. Nil (the default) is the inert posture: the
// ladder behaves byte-identically, nothing is projected.
func WithLeaseEventSink(sink LeaseEventSink) Option {
	return func(s *Service) { s.leaseEvents = sink }
}

// WithStampSink installs the stamp-event projection (design 0072 S6):
// every landed assignee stamp (spawn or back-fill) is an event on the
// bus. Nil = inert (nothing is projected; the stamp semantics are
// unchanged).
func WithStampSink(sink StampEventSink) Option {
	return func(s *Service) { s.stampEvents = sink }
}

// WithBounceRedispatcher installs the #1959 bounce re-dispatch seam:
// delivery of a re-dispatch turn (fresh bounce claim token + embedded
// verdict chain) to the ORIGINAL implementer's EXISTING session — the
// owner ruling's bounce-target semantics. Nil = no delivery seam: the
// bounce falls back to a fresh-implementer spawn (today's shape).
func WithBounceRedispatcher(r BounceRedispatcher) Option {
	return func(s *Service) { s.redispatcher = r }
}

// WithModelSwitcher installs the #2307 re-entry model seam (design
// 0077 §5.2): the story's resolved model applied to an EXISTING
// session before the bounce re-delivery and the pending-input resume
// re-arm. Nil = the inert-engine shape — both arms proceed with NO
// switch (the pre-#2307 semantics, byte-identical).
func WithModelSwitcher(m ModelSwitcher) Option {
	return func(s *Service) { s.modelSwitcher = m }
}

// WithRoleDirectory installs the agent-role vocabulary seam (owner
// ruling 2026-10-29: stage personas REFERENCE the platform's agent
// roles instead of redefining model/tools/system-prompt per persona).
// Installed, it validates persona role references on writes, resolves
// legacy name-only personas to roles on reads (the lazy migration),
// and points the default reviewer composition at the reviewer role.
// Nil keeps the persona seam role-blind (legacy prose personas run
// byte-identically).
func WithRoleDirectory(d RoleDirectory) Option {
	return func(s *Service) { s.roles = d }
}

// WithSuspendSource installs the workspace-suspension freeze seam (the
// 2026-11-13/14 incident fix): while a workspace is suspended its
// claims are frozen (RC1 renews, nothing escalates) and the claim choke
// point grants nothing into it. Nil (or absent) is the inert contract —
// today's semantics: leases lapse and reclaim regardless of workspace
// phase (pinned).
func WithSuspendSource(src SuspendSource) Option {
	return func(s *Service) { s.suspended = src }
}

// WithPRDriftSource installs the RC2 external-truth source.
func WithPRDriftSource(src PRDriftSource) Option {
	return func(s *Service) { s.drift = src }
}

// WithPendingInputSource installs the pending-input coupling source.
func WithPendingInputSource(src PendingInputSource) Option {
	return func(s *Service) { s.pending = src }
}

// SessionIndexRegistrar is the #2470 repair seam the reconciler's
// session-index sweep resolves board-claimed sessions through — the
// session registry's synchronous adopter (session anti-entropy ID1;
// satisfied structurally by the api's *sessionindex.Service). Adopt
// never mints blindly: it probes the harness by id and Creates the row
// only for a live session, with the harness's parent; a claim on a
// deleted or never-existing session gets no row (that is runtime-plane
// drift, the phantom reap's verdict, not an identity create). "" = no
// row. The board layer never writes a session_index row.
type SessionIndexRegistrar interface {
	Adopt(ctx context.Context, workspaceID, sessionID string) string
}

// WithSessionIndexRegistrar installs the #2470 index-gap repair seam
// (session_index_sweep.go). Nil = the sweep is inert (the pre-#2470
// semantics byte-identical).
func WithSessionIndexRegistrar(r SessionIndexRegistrar) Option {
	return func(s *Service) { s.sessionIndex = r }
}

// Service is the ONE canonical action layer (design §4.2): guards,
// validation, idempotency, and audit live here; every projection is a thin
// adapter. Safe for concurrent use (pgxpool arbitrates; Postgres is the
// only scheduler state).
type Service struct {
	store      *Store
	cfg        EngineConfig
	failpoint  Failpoint
	spawner    WorkerSpawner
	asyncSpawn bool
	driveQueue chan<- string
	aborter    WorkerAborter
	drift      PRDriftSource
	pending    PendingInputSource
	// sessionIndex is the #2470 index-gap repair seam: the reconciler's
	// sweep registers board-claimed sessions the index never saw. Nil =
	// inert (the pre-#2470 semantics).
	sessionIndex SessionIndexRegistrar
	// turnEvidence is the #1832 WS4 stillborn guard's source: a
	// session's actual message/output count. Nil = the guard is inert
	// (today's timestamp-rule semantics).
	turnEvidence TurnEvidenceSource
	// modelProbe is the workspace model health probe's read seam
	// (model_probe.go, 2026-12-13 incident): the health assembly's
	// default_model line. Nil = the line is absent.
	modelProbe ModelProbeSource
	// death is the #2124 provably-dead consult (spawn_fire.go): an
	// authoritative "no session record" answer, gating the dead-claim
	// depose escape and sharpening the spawn-death scan. Nil = inert
	// (today's semantics).
	death AssigneeDeathSource
	// messenger delivers halt/resume directives to in-flight workers
	// (#1747 pause-must-pause). Nil = no delivery (the flags stay
	// authoritative; tests pin the nil-seam behavior).
	messenger WorkerMessenger
	// lives is the seamless lease's observation seam (000050): movement
	// deltas, dead-evidence, and the ordinal post-sentinel query. Nil
	// resolves to NilLiveness — the inert contract: honest wall-clock
	// semantics (the nudge ladder + heartbeat response floor still run
	// when a nudger is wired), every existing guarantee intact.
	lives AssigneeLivenessSource
	// turnEndFold answers the last BOARD_TURN_END fold time for ONE
	// claim's identity keys — the health assembly's claim-scoped
	// event_channel line (#2100 design §1.3, #2118 AC4). Nil = the line
	// is absent. Wired by the app beside the consumer.
	turnEndFold TurnEndFoldQuery
	// askOutbox answers the ask-notification outbox's facts for the
	// perimeter's workspaces — the health assembly's ask_outbox line
	// (#2152: the outbox's failure direction readable on the panel a
	// human already reads). Nil = the line is absent. Wired by the app
	// beside the asknotify store.
	askOutbox AskOutboxQuery
	// salvage is the salvage-prefer terminal's probe seam (the claim
	// wait lifecycle, §5): the two worker-claim exhaustion sites
	// (claimOnce + TaskStart escalate arms) consult it before writing
	// the failed terminal — differing salvage facts depose-with-salvage
	// (pointer + rearm posture) instead. Nil = inert: no probe, today's
	// terminal byte-identical (pinned).
	salvage SalvageSource
	// archiver executes the platform session-archive for a drained
	// worker/reviewer session (#2265 M1, design 0076 §3.3): the app's
	// in-process verb (session-index marker → SSE frame → pod-side
	// release). Nil = severed/inert — today's semantics, sessions
	// accumulate (the born-red pin's red arm; the #1966 retainer stays
	// the belt).
	archiver SessionArchiver
	// crdMemoryProbe is the E fail-open backstop (admission.go): the
	// controller-polled CRD memory consulted ONLY when the pressure
	// sample is absent/stale. Nil keeps today's open semantics.
	crdMemoryProbe CRDMemoryProbe
	// nudger delivers the lease-nudge sentinel to a quiet assignee's
	// session. Nil = no nudge ladder (expiry with no observation falls
	// to today's wall-clock reclaim).
	nudger NudgeSender
	// suspended answers which workspaces are currently suspended (the
	// freeze seam, suspend.go): RC1 freezes those claims, the choke
	// point grants nothing into them. Nil = inert (today's semantics).
	suspended SuspendSource
	// frozenMu/frozenSeen remember the frozen set across sweeps so the
	// chain reconcile observes the frozen→running transitions (the
	// resume edge, resume_reconcile.go — the reconciler's own sweep
	// memory, the watermark's class). Never a scheduler.
	frozenMu   sync.Mutex
	frozenSeen map[string]time.Time
	// sessionLive answers which sessions in a workspace have a LIVE
	// process right now (the pod's own registry — the wsstate ACTIVE
	// set in production): the chain reconcile's live-process leg
	// (resume_reconcile.go). Nil = the arm is inert (pinned) — without
	// the leg the check would false-reap live workers in
	// presence-publisher-off deployments.
	sessionLive SessionLiveSource
	// busySrc answers "is this assignee mid-turn right now?" for the
	// read edge (RC-C S2 badge honesty + the busy TTL — busy.go). Nil
	// = inert: nothing is ever reported busy; claimed rows render
	// claimed-but-quiet, never the dishonest spin.
	busySrc AssigneeBusySource
	// quietSrc answers "how long since this assignee's last worker
	// activity, and how long has a busy one been silent?" for the read
	// edge (#2047 — quiet.go). Nil = inert: rows render unknown (nil
	// fields), never a fabricated quiet figure.
	quietSrc AssigneeQuietSource
	// liveSrc answers "is this assignee session live, restored-but-not-
	// running, or gone" for the read edge's live-vs-restored truth
	// surface (live.go — the 2026-12-16 dead-session-claim-holder leg).
	// Nil = inert: rows render unknown (the omitted field), never a
	// fabricated label.
	liveSrc AssigneeLiveSource
	// leaseEvents projects the ladder's post-commit decisions (design
	// 0072 S4 — the observation plane). Nil = inert (nothing is
	// projected; the ladder itself is unchanged).
	leaseEvents LeaseEventSink
	// stampEvents projects landed assignee stamps (design 0072 S6 —
	// the observation plane). Nil = inert (the stamp write's own
	// semantics — retry, back-fill, stamp_lag — are unchanged).
	stampEvents StampEventSink
	// redispatcher delivers the #1959 bounce re-dispatch turn to the
	// ORIGINAL implementer's existing session (the ruling's
	// bounce-target semantics). Nil = no delivery seam: the bounce
	// falls back to a fresh-implementer spawn.
	redispatcher BounceRedispatcher
	// modelSwitcher applies the story's resolved model to an EXISTING
	// session before the re-entry arms deliver (design 0077 §5.2): the
	// bounce re-dispatch and the pending-input resume. Nil = inert —
	// both arms proceed with NO switch (the pre-#2307 semantics).
	modelSwitcher ModelSwitcher
	// roles resolves the agent-role vocabulary stagePersonas may
	// reference (owner ruling 2026-10-29 — personas REUSE the platform's
	// agent roles). Nil = role-blind: personas decode and run in the
	// legacy prose-only shape; role references in SET bodies reject
	// (nothing can silently store a reference nobody can resolve).
	roles RoleDirectory
	// sessionModelReader resolves one live session's current model —
	// the creator snapshot's read seam (design 0077 §2.3, R1). Nil =
	// inert: every project create stores NULL (today's REST-era
	// semantics byte-identical); the app wires the concrete adapter
	// read beside the harness router.
	sessionModelReader SessionModelReader
	// modelCatalogSrc resolves a workspace's model catalog — the
	// write-time validation belt's and the stale stamp's seam (design
	// 0077 §4/§6). Nil = role-blind: model-bearing writes refuse (this
	// deployment can never validate a ref) and the stale stamp stays
	// unstamped (the honest unknown).
	modelCatalogSrc ModelCatalogSource
	// modelCatalog guards the 60s-TTL per-workspace catalog cache (the
	// models handler's modelCacheTTL precedent): one consult per
	// workspace per TTL window — a list's decoration costs at most one
	// consult per workspace per call.
	modelCatalogMu sync.Mutex
	modelCatalog   map[string]cachedCatalog
	// pressureHubRef is the shared PressureHub holding the last
	// resource-pressure sample per workspace (#1747 round 3): agentd
	// pushes over the seam; the claim choke point skips pressured
	// workspaces; reads surface the note.
	//
	// 2026-12-27: the samples live in a PressureHub so the API's Service
	// and the reconciler's Service (two instances — app.go) read ONE
	// state: the hub also carries the DEBOUNCED board backpressure
	// tracker (pressure_state.go) the health line, the project read,
	// the transition events, and the ladder's lease hold all read.
	// Pre-fix the reconciler's Service never saw a sample (the push
	// lands on the API's), so its drive's admission consult and any
	// sweep-side reading were blind.
	pressureHubRef  *PressureHub
	pressureHubOnce sync.Once
	// publisher is the #1699 (#1772) §4.6 event projection.
	publisher EventPublisher
	// askEpisodes (design 0073 §3.3 F2, lane 1) consults the presence
	// feed's ask-resolution cycle count for one assignee. Nil = inert
	// (the ask_loop escalation never fires; today's coupling behavior
	// verbatim). Wired by the app beside the presence store.
	askEpisodes func(ctx context.Context, workspaceID, assigneeSession string) (episodes int, hasRow bool)
	// presence (design 0073 lane 2) is the v3 consult's store handle —
	// the same pool the Service owns, read-only for the engine (agentd
	// is the only writer class; lane 1's publication endpoint). Nil
	// pool (the zero Service) leaves the v3 arms unwired: ladderV3Active
	// answers false and every consult degrades to the no-row posture.
	presence *PresenceStore
}

// SetAskEpisodeSource wires the presence-feed ask-episode consult (the
// F2 ask_loop escalation's input). nil disables the arm.
func (s *Service) SetAskEpisodeSource(fn func(ctx context.Context, workspaceID, assigneeSession string) (int, bool)) {
	s.askEpisodes = fn
}

// SetEventPublisher installs or replaces the §4.6 event projection at
// wiring time (before first use); nil disables publishing.
func (s *Service) SetEventPublisher(pub EventPublisher) { s.publisher = pub }

// SetStampSink installs or replaces the stamp-event projection (the
// WithStampSink option's setter twin — tests mount it on the harness
// service). nil disables the projection.
func (s *Service) SetStampSink(sink StampEventSink) { s.stampEvents = sink }

// publishCommitted fans a committed board event to the installed
// publisher. Called strictly AFTER the writing transaction commits
// (persist-then-publish, §4.6 i). A zero Event (a replayed
// deterministic id — ON CONFLICT produced no row, no view) publishes
// nothing. Fail-open by construction: a nil publisher is a no-op and
// the write already succeeded.
func (s *Service) publishCommitted(evt Event) {
	if s.publisher != nil && evt.ID != "" {
		s.publisher(evt)
	}
}

// NewService constructs the BoardService.
func NewService(pool *pgxpool.Pool, cfg EngineConfig, opts ...Option) *Service {
	if cfg.AttemptsCap <= 0 {
		cfg.AttemptsCap = 3
	}
	if cfg.LeaseDuration <= 0 {
		// 000050: the wall-clock lease is the DEATH detector, not the
		// liveness detector — 45m absorbs the longest legitimate silent
		// stretch (full-suite verification + model thinking between
		// commands) while observation-based renewal carries liveness.
		cfg.LeaseDuration = 45 * time.Minute
	}
	if cfg.HeartbeatLapseThreshold <= 0 {
		// #2043: the progress clock's staleness bound — 2 lease windows
		// (one nudge measurement window + one response grace window)
		// before observation evidence loses renewal authority entirely.
		cfg.HeartbeatLapseThreshold = 90 * time.Minute
	}
	if cfg.NoAdvanceHeartbeatCap <= 0 {
		// #2044: the heartbeat-orbit budget — K presence-only responses
		// before the wedge verdict owns the row (same clamp class as
		// AttemptsCap: a missing/zero config means the default, never a
		// disabled budget).
		cfg.NoAdvanceHeartbeatCap = 3
	}
	if cfg.ThrottleBackoff <= 0 {
		cfg.ThrottleBackoff = 5 * time.Minute
	}
	if cfg.DRRQuantum <= 0 {
		cfg.DRRQuantum = 1
	}
	if cfg.SweepInterval <= 0 {
		cfg.SweepInterval = 30 * time.Second
	}
	if cfg.UserClaimCap <= 0 {
		cfg.UserClaimCap = 8
	}
	if cfg.GlobalClaimCap <= 0 {
		cfg.GlobalClaimCap = 64
	}
	if cfg.MaxEdgesPerNode <= 0 {
		cfg.MaxEdgesPerNode = 16
	}
	if cfg.MaxNodesPerEpic <= 0 {
		cfg.MaxNodesPerEpic = 64
	}
	if cfg.WrapUpConsecutiveCap <= 0 {
		cfg.WrapUpConsecutiveCap = 3
	}
	if cfg.PressureSampleTTL <= 0 {
		cfg.PressureSampleTTL = 2 * time.Minute
	}
	if cfg.AskEpisodeCap <= 0 {
		// Design 0073 §3.3 F2: the ask-resolution cycle budget (3 —
		// a missing/zero config means the default, never a disabled
		// budget; the AttemptsCap clamp class).
		cfg.AskEpisodeCap = 3
	}
	s := &Service{store: NewStore(pool), cfg: cfg, presence: NewPresenceStore(pool)}
	for _, o := range opts {
		o(s)
	}
	return s
}

// Config returns the effective engine config.
func (s *Service) Config() EngineConfig { return s.cfg }

// TurnEndFoldQuery answers "when did this claim's event channel last
// fold a turn-end?" (#2118 AC4, sharpening #2100 design §1.3): the
// last accepted fold's time under any of the claim's identity keys.
// ok=false means the claim's channel never folded — the honest stale
// input (visibility, never a verdict).
type TurnEndFoldQuery func(workspaceID string, refs []string) (time.Time, bool)

// SetTurnEndFoldSource wires the turn-end event channel's heartbeat
// (#2100 design §1.3). CLAIM-SCOPED since #2118 AC4 (#2100 §7 T2: the
// prior process-global stamp let any session's fold clear every
// claim's stall signal — the masking shape the health line exists to
// expose). The board_health assembly compares each live claim's fold
// answer against boardEventChannelStaleAfter — the surface that makes
// a dead fold leg read DEGRADED instead of invisible. Nil/unset keeps
// the event_channel line absent (back-compat). Read per health call;
// the app wires the turn-end consumer's per-ref stamps.
func (s *Service) SetTurnEndFoldSource(fn TurnEndFoldQuery) { s.turnEndFold = fn }

// AskOutboxQuery answers the ask-notification outbox's facts for the
// given workspaces (the #2152 ask_outbox health line's source). The
// map may omit workspaces with no records; the line renders only what
// the source answers. Read per health call; the app wires the
// asknotify store's stats read.
type AskOutboxQuery func(workspaceIDs []string) map[string]AskOutboxFacts

// SetAskOutboxSource wires the ask-notification outbox's facts source
// (#2152). Nil/unset keeps the ask_outbox line absent (back-compat for
// every existing health consumer).
func (s *Service) SetAskOutboxSource(fn AskOutboxQuery) { s.askOutbox = fn }

// --- Inputs ------------------------------------------------------------------

// ProjectInput is the create/update payload for projects.
// Deliberately NO creator-model field (design 0077 §2.3): the
// creator_model_ref snapshot is captured ONCE at create from the
// CALLER session's current model via the SessionModelReader seam —
// it is never an input, never a caller-supplied value.
type ProjectInput struct {
	Name              string
	TargetWorkspaceID string
	WorkerSlots       int
	Tags              []string
}

// EpicInput is the create/update payload for epics. WrapUpReview is the
// epic wrap-up review on/off flag (§1b): nil = unchanged on PATCH
// (create defaults false); the engine mints a wrap-up review story when
// a wrap_up_review epic drains and defers completion until it closes.
// Model is the epic's OWN model override (design 0077 §2.4): the
// tri-state below.
type EpicInput struct {
	Title string
	// Model is the epic's OWN model override (design 0077 §2.4 — the
	// tri-state write discipline): nil = untouched (create stores
	// NULL), "" = CLEAR the override (the column stores NULL), a value
	// = set it (the qualified-or-flat ref, validated by
	// validateModelRefText). The tags discipline; NULL never rides the
	// write.
	Model        *string
	Outcome      string
	Tags         []string
	WrapUpReview *bool
}

// TaskInput is the create/update payload for tasks. DependsOn (create
// only, #1747) names prerequisite tasks by short id or UUID — the edges
// are added in the SAME transaction (a bad ref rolls the create back).
type TaskInput struct {
	Title       string
	Description string
	Tags        []string
	// Model is the story's OWN model override (design 0077 §2.4 — the
	// tri-state write discipline): nil = untouched (create stores
	// NULL), "" = CLEAR the override (the column stores NULL), a value
	// = set it (the qualified-or-flat ref, validated by
	// validateModelRefText). The tags discipline; NULL never rides the
	// write.
	Model              *string
	AcceptanceCriteria []AcceptanceCriterion
	// SetCriteriaMet mutates the criterion at this 0-based index —
	// {index, met} (#1837 P2b; the legacy bare-integer decode is
	// {index, met:true}). Mutual exclusion with AcceptanceCriteria and
	// bounds are enforced loudly (validateCriteriaUpdate).
	SetCriteriaMet *CriteriaCheck
	DependsOn      []string
}

// --- Shared guard helpers ------------------------------------------------------

func (s *Service) q() Queryer { return poolQ{s.store.pool} }

// requireOwner enforces R7 (user-level boards): manager actions belong to
// the owning user. The engine paths (claim/lease/reconcile) never call
// this — they are ownership-agnostic by construction (§4.7).
//
// A foreign row answers the SAME 404 an unscoped miss of the caller's
// own ref answers (item + the identifier the caller sent, no
// suggestions — unscoped misses suggest nothing, scopeCandidates fails
// closed): existence hiding, matching every other foreign-resource
// route. Pre-fix this was a 403 GuardAuthz, which confirmed to any
// authenticated caller that a guessed epic/task id exists (authz matrix
// finding, coverage S5 / PR #2644). item is "project" | "epic" | "task"
// — the kind the caller addressed, never the project it resolved through.
func requireOwner(actor Actor, userID, item, ref string) error {
	if actor.UserID == "" || actor.UserID != userID {
		return ForeignNotFound(item, ref)
	}
	return nil
}

// ForeignNotFound is the existence-hiding refusal for a row the caller
// does not own: exactly the error an UNSCOPED miss of the same ref
// produces (suggestTop3 over no candidates — the same empty, non-nil
// list, so the rendered body is byte-identical). The single source for
// the service guard and the REST read perimeter.
func ForeignNotFound(item, ref string) *NotFoundError {
	return &NotFoundError{Item: item, Identifier: ref, Suggestions: suggestTop3(ref, nil)}
}

// requireManagerAction enforces the #1747 manager-action scope on the
// agent surfaces (worker and manager-grade): the acting pod's resolved
// workspace must be the project's target workspace (§4.4
// caller-workspace binding extended to manager rows — a pod manages ITS
// OWN workspace's board only). Manager surfaces (REST/external MCP)
// scope by ownership alone (requireOwner, R7); the engine never routes
// here.
func requireManagerAction(actor Actor, p *Project) error {
	if !isAgentSurface(actor.Surface) {
		return nil
	}
	if actor.WorkspaceID == "" || actor.WorkspaceID != p.TargetWorkspaceID {
		return &GuardError{Code: GuardWorkspaceBinding, Detail: "agent manager actions are workspace-scoped: the project must target the caller's workspace (ruling #1747)"}
	}
	return nil
}

// requireAgentWorkspaceTarget enforces the binding on CREATE (no project
// row exists yet): on the agent surfaces the payload's target workspace
// must be the caller's resolved workspace.
func requireAgentWorkspaceTarget(actor Actor, targetWorkspaceID string) error {
	if !isAgentSurface(actor.Surface) {
		return nil
	}
	if actor.WorkspaceID == "" || actor.WorkspaceID != targetWorkspaceID {
		return &GuardError{Code: GuardWorkspaceBinding, Detail: "agent manager actions are workspace-scoped: a project created here targets the caller's workspace only (ruling #1747)"}
	}
	return nil
}

// refuseTerminalEpicCreateTarget is the #1948 loud-refusal seam at
// board_create_story's boundary: a task landed in a terminal epic looks
// identical to a healthy backlog while the claim set silently starves
// it (candidateSQL gates on e.status='active' — never surfaced at
// create time; the issue's live evidence sat unfed for 20+ minutes).
// Terminal means no path back into the claimable set without an
// explicit lifecycle move: completed (reopen via epic_activate) or
// archived (unarchive). Paused is NOT refused — pause is a scheduling
// lever and resume re-feeds the rows (the trap a naive "not active →
// refuse" guard falls into) — and draft is not (create-then-activate
// is the documented flow).
func refuseTerminalEpicCreateTarget(e *Epic) error {
	return refuseTerminalEpicCreateStatus(e.ShortID, e.Status)
}

// refuseTerminalEpicCreateStatus is the same guard over freshly-read
// status — the authoritative in-transaction re-check's form (r1: the
// pre-write check is check-then-act; a concurrent epicCompletionCheck
// or archive between the read and the commit must still refuse, the
// TaskStart in-tx precedent).
func refuseTerminalEpicCreateStatus(shortID, status string) error {
	switch status {
	case EpicCompleted:
		return &GuardError{Code: GuardEpicState,
			Detail: fmt.Sprintf("epic %s is completed — create refuses loud: the row would sit silently unfed outside the claimable set (#1948); reopen the epic first (epic_activate; completed→active)", shortID)}
	case EpicArchived:
		return &GuardError{Code: GuardEpicState,
			Detail: fmt.Sprintf("epic %s is archived — create refuses loud: the row would sit silently unfed outside the claimable set (#1948); unarchive the epic first (unarchive restores active)", shortID)}
	}
	return nil
}

// refuseArchivedProjectCreateTarget is the project arm of the same
// #1948 starvation shape: eligibleProjectsSQL gates on
// p.status='active', so every row created under an archived project —
// task, epic, OR import_plan's whole fresh epic — sits silently unfed
// until an explicit unarchive (engine precedent: task_start's own
// "terminal storage stays closed").
func refuseArchivedProjectCreateTarget(p *Project) error {
	return refuseArchivedProjectCreateStatus(p.ShortID, p.Status)
}

// refuseArchivedProjectCreateStatus is the in-transaction re-check's
// form (r1: a concurrent ArchiveProject between the pre-write read and
// the commit must still refuse).
func refuseArchivedProjectCreateStatus(shortID, status string) error {
	if status == ProjectArchived {
		return &GuardError{Code: GuardProjectState,
			Detail: fmt.Sprintf("project %s is archived — create refuses loud: the row would sit silently unfed outside the claimable set (#1948); unarchive the project first (unarchive restores active)", shortID)}
	}
	return nil
}

// taskForUpdate loads a task under row lock inside tx.
func (st *Store) taskForUpdate(ctx context.Context, tx pgx.Tx, taskID string) (*Task, error) {
	return scanTask(tx.QueryRow(ctx, `SELECT `+taskColumns+` FROM tasks t WHERE t.id=$1 FOR UPDATE`, taskID))
}

// taskForUpdateSkipLocked loads a task under row lock without waiting
// (SKIP LOCKED): a row locked by another writer resolves as (nil, nil).
// The slot-gate lock discipline's arm (slots.go): a workspace-advisory
// holder (TaskStart's arbitration) never BLOCKS on rows — a busy row is
// a clean 409 to the caller, never a wait that could cycle with a
// gated mint waiting on the advisory.
func (st *Store) taskForUpdateSkipLocked(ctx context.Context, tx pgx.Tx, taskID string) (*Task, error) {
	row := tx.QueryRow(ctx, `SELECT `+taskColumns+` FROM tasks t WHERE t.id=$1 FOR UPDATE SKIP LOCKED`, taskID)
	t, err := scanTask(row)
	if err != nil {
		if err == pgx.ErrNoRows {
			return nil, nil // locked by a concurrent writer — no wait
		}
		return nil, err
	}
	return t, nil
}

func criteriaJSON(c []AcceptanceCriterion) []byte {
	if len(c) == 0 {
		return []byte("[]")
	}
	b, _ := json.Marshal(c)
	return b
}

func tagsOrEmpty(t []string) []string {
	if t == nil {
		return []string{}
	}
	return t
}

// --- Projects -------------------------------------------------------------------

// CreateProject creates a user-level board project (ruling R7). On the
// agent surface the target workspace is bound to the caller's resolved
// workspace (#1747 — structural, no pod creates boards for another
// tenant's workspace).
func (s *Service) CreateProject(ctx context.Context, actor Actor, in ProjectInput, requestID string) (*Project, error) {
	if err := requireAgentWorkspaceTarget(actor, in.TargetWorkspaceID); err != nil {
		return nil, err
	}
	if in.Name == "" {
		return nil, &GuardError{Code: "validation", Detail: "project name is required"}
	}
	// #1837 P1b: text-field caps + corruption heuristics (all surfaces).
	if err := ValidateProjectInput(in); err != nil {
		return nil, err
	}
	// R7/R8: the target must be a workspace the owning user can access
	// (v1: the workspace's owning user).
	var wsOwner string
	if err := s.q().QueryRow(ctx, `SELECT user_id FROM workspaces WHERE id=$1`, in.TargetWorkspaceID).Scan(&wsOwner); err != nil {
		return nil, &NotFoundError{Item: "workspace", Identifier: in.TargetWorkspaceID}
	}
	if wsOwner != actor.UserID {
		return nil, &GuardError{Code: GuardWorkspaceBinding, Detail: "target workspace must be accessible to the owning user (rulings R7/R8)"}
	}
	slots := in.WorkerSlots
	if slots <= 0 {
		// #1832 item 6: the caller-specified-none fallback is the
		// owner's board-wide defaultWorkerSlots (their user defaults
		// map; the code default DefaultBoardWorkerSlots when unset) —
		// the config key is consumed here, not decorative. Fail-closed:
		// a drifted defaults row surfaces as an error, never a silent
		// zero-value fallback.
		eff, err := s.GetUserBoardConfig(ctx, actor)
		if err != nil {
			return nil, err
		}
		slots = eff.DefaultWorkerSlots
	}

	// The creator snapshot (design 0077 §2.3, R1): captured ONCE here —
	// the ONE writer of projects.creator_model_ref. A sessioned
	// manager-surface caller over a wired reader snapshots the caller
	// session's CURRENT model (a bare flat id stores flat — the catalog
	// may be unreachable at capture; qualification is resolution-time).
	// Every other shape — REST-created projects (no caller session), a
	// nil seam, an unreadable session — stores NULL: the honest-absence
	// posture, never a fabricated ref. The snapshot is NEVER an input:
	// ProjectInput carries no creator field and the reader's answer
	// outranks any payload. The reader's answer is user-configurable
	// harness naming, so it rides the SAME stored-text guard as every
	// other model ref (validateModelRefText — the cap discipline, all
	// five write sites): a violation stores NULL, never a raw over-cap
	// or whitespace-shaped string into the unbounded text column — and
	// never refuses the create (the snapshot is best-effort context;
	// the honest-absence posture covers a malformed answer too).
	var creatorModelRef *string
	if actor.SessionID != "" && actor.WorkspaceID != "" && s.sessionModelReader != nil {
		if m := s.sessionModelReader(ctx, actor.WorkspaceID, actor.SessionID); m != nil && m.ID != "" {
			ref := m.String()
			if validateModelRefText("creator_model_ref", ref) == nil {
				creatorModelRef = &ref
			}
		}
	}

	// The project id is generated up front so the audit event can carry
	// its (project_id, id) scope key in the same transaction.
	projID := uuid.NewString()
	ew := &eventWriter{svc: s, projectID: projID, requestID: requestID, action: "create_project", itemKind: "project", itemID: projID, actor: actor}
	outcome, dup, err := ew.run(ctx, func(tx pgx.Tx) (map[string]any, error) {
		shortID, err := mintUnique(ctx, txQ{tx}, "projects", PrefixProject, ` AND user_id=$2`, actor.UserID)
		if err != nil {
			return nil, err
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO projects (id, short_id, user_id, name, target_workspace_id, worker_slots, tags, creator_model_ref)
			VALUES ($1, $2, $3, $4, $5::uuid, $6, $7, $8)`,
			projID, shortID, actor.UserID, in.Name, in.TargetWorkspaceID, slots, tagsOrEmpty(in.Tags), creatorModelRef); err != nil {
			return nil, err
		}
		return map[string]any{"id": projID, "short_id": shortID}, nil
	})
	if err != nil {
		return nil, err
	}
	_ = dup
	pid, _ := outcome["id"].(string)
	return s.store.resolveProject(ctx, s.q(), actor.UserID, pid)
}

// UpdateProject updates fields; a name rename cascades materialized
// display inheritance (one UPDATE per carrying table, §4.1).
func (s *Service) UpdateProject(ctx context.Context, actor Actor, projectID, shortIDOrID string, in ProjectInput, requestID string) (*Project, error) {
	p, err := s.store.resolveProject(ctx, s.q(), actor.UserID, pick(projectID, shortIDOrID))
	if err != nil {
		return nil, err
	}
	if err := requireOwner(actor, p.UserID, "project", pick(projectID, shortIDOrID)); err != nil {
		return nil, err
	}
	// #1837 P1b: caps + corruption heuristics on name AND tags. Write
	// semantics below are REPLACE-unconditional for tags (the
	// documented engine rule: omitted tags CLEAR the set — send the
	// full set to keep it).
	if err := ValidateProjectInput(in); err != nil {
		return nil, err
	}
	ew := &eventWriter{svc: s, projectID: p.ID, requestID: requestID, action: "update_project", itemKind: "project", itemID: p.ID, actor: actor}
	_, dup, err := ew.run(ctx, func(tx pgx.Tx) (map[string]any, error) {
		slots := in.WorkerSlots
		if slots <= 0 {
			slots = p.WorkerSlots
		}
		ws := in.TargetWorkspaceID
		if ws == "" {
			ws = p.TargetWorkspaceID
		}
		if ws != p.TargetWorkspaceID {
			// #1747, amended 2026-12-13 (design 0078 §4/§11, issue #2309):
			// the binding is structural on EVERY surface — adoption
			// (AdoptProject, orphan-only) is the ONE legal retarget path.
			// The pre-amendment user-surface retarget (any owned target,
			// no deleted_at filter) is closed by the amendment.
			return nil, &GuardError{Code: GuardWorkspaceBinding, Detail: "a project's target workspace is bound structurally; no surface may retarget it — adoption is the one legal retarget path, orphan-only (ruling #1747 amended 2026-12-13, issue #2309)"}
		}
		name := in.Name
		if name == "" {
			name = p.Name
		}
		// The binding column is NOT in this SET list — UpdateProject
		// never writes target_workspace_id (the writer-perimeter scan
		// pin enforces the two legal writers: CreateProject's mint,
		// AdoptProject's rebind).
		if _, err := tx.Exec(ctx, `
			UPDATE projects SET name=$2, worker_slots=$3, tags=$4 WHERE id=$1`,
			p.ID, name, slots, tagsOrEmpty(in.Tags)); err != nil {
			return nil, err
		}
		// Rename cascade: one statement per carrying table (§4.1).
		if name != p.Name {
			if _, err := tx.Exec(ctx, `UPDATE epics SET project_name=$2 WHERE project_id=$1`, p.ID, name); err != nil {
				return nil, err
			}
			if _, err := tx.Exec(ctx, `UPDATE tasks SET project_name=$2 WHERE project_id=$1`, p.ID, name); err != nil {
				return nil, err
			}
		}
		return map[string]any{"id": p.ID, "name": name}, nil
	})
	if err != nil {
		return nil, err
	}
	_ = dup
	return s.store.resolveProject(ctx, s.q(), actor.UserID, p.ID)
}

// AdoptProject rebinds an ORPHANED project — a board whose source
// workspace is soft-deleted (workspaces.deleted_at set; the pod is
// gone, the board rows survive owner-keyed) — into a live workspace
// the caller owns. The #1747 amendment's ONE legal retarget path
// (design 0078 §3–§7, issue #2309):
//
//   - the existence check and the rebind share ONE transaction under
//     row locks (the source workspace's deleted_at cannot move between
//     the guard and the rebind — MarkWorkspaceDeleted's UPDATE, the
//     only deleted_at writer, serializes behind the same lock; the
//     project row lock serializes adopt-vs-adopt/adopt-vs-update), so
//     the TOCTOU window is closed in BOTH directions;
//   - a live claim refuses (GuardClaimLive, rows named — the
//     delete_epic guard precedent); an EXPIRED claim is force-cleared
//     in the same transaction (stage→backlog, token/assignee NULL,
//     attempts UNCHANGED, no failure overlay — the S5 depose
//     philosophy: the workspace's deletion is not the worker's
//     failure), the count riding the audit payload as cleared_claims;
//   - everything else carries verbatim (config overrides are
//     project-keyed, epics/tasks are project-keyed, subscriptions are
//     project-keyed — carry everything, reset nothing);
//   - audited as action adopt_project with the from/to workspace pair;
//     idempotent by request_id (the (project_id, id) PK replay —
//     200-with-original).
//
// A project whose source workspace still exists — active or suspended —
// is NOT adoptable: adopting a live board would be a cross-workspace
// hijack. A foreign project renders the same plain 404 a miss renders
// (the resolveProject perimeter — never disclosed, never suggested
// across the boundary), and the destination must be a live workspace
// the caller owns.
func (s *Service) AdoptProject(ctx context.Context, actor Actor, projectID, destWorkspaceID, requestID string) (*Project, error) {
	// The resolve perimeter: user-scoped resolution — a foreign row is
	// the same plain 404 a miss renders (suggestions never cross the
	// ownership boundary; store.go's fail-closed scopeCandidates).
	p, err := s.store.resolveProject(ctx, s.q(), actor.UserID, projectID)
	if err != nil {
		return nil, err
	}
	if err := requireOwner(actor, p.UserID, "project", projectID); err != nil {
		return nil, err
	}
	if destWorkspaceID == "" {
		return nil, &GuardError{Code: GuardInput, Detail: "adoption requires a destination workspace (target_workspace_id)"}
	}
	if p.TargetWorkspaceID == "" {
		return nil, &GuardError{Code: GuardWorkspaceBinding, Detail: "project has no target workspace — adoption rebinds a project's target; no production path mints a targetless project"}
	}
	ew := &eventWriter{svc: s, projectID: p.ID, requestID: requestID, action: "adopt_project", itemKind: "project", itemID: p.ID, actor: actor}
	_, dup, err := ew.run(ctx, func(tx pgx.Tx) (map[string]any, error) {
		// Lock the project row first (the arbitration anchor), re-reading
		// the binding under the lock — the authoritative from-value.
		var sourceWS string
		if err := tx.QueryRow(ctx,
			`SELECT target_workspace_id::text FROM projects WHERE id=$1 FOR UPDATE`, p.ID).Scan(&sourceWS); err != nil {
			return nil, err
		}
		if sourceWS == "" {
			return nil, &GuardError{Code: GuardWorkspaceBinding, Detail: "project has no target workspace"}
		}
		// Lock + read the SOURCE workspace row: this is the TOCTOU
		// closure — MarkWorkspaceDeleted's UPDATE (the only deleted_at
		// writer) blocks behind this lock, so the deleted reading and
		// the rebind are atomic with respect to concurrent deletion in
		// either order (nothing ever clears deleted_at — the reading
		// cannot flip live).
		var deletedAt *time.Time
		err := tx.QueryRow(ctx,
			`SELECT deleted_at FROM workspaces WHERE id=$1::uuid FOR UPDATE`, sourceWS).Scan(&deletedAt)
		if err != nil {
			if err == pgx.ErrNoRows {
				// The FK guarantees the row; a missing row is the
				// targetless class (strict — refuse, never guess).
				return nil, &GuardError{Code: GuardWorkspaceBinding, Detail: "project has no target workspace"}
			}
			return nil, err
		}
		if deletedAt == nil {
			detail := "the source workspace still exists — live projects are not adoptable; adoption is for orphans whose source workspace is deleted (ruling #1747 amended 2026-12-13, issue #2309)"
			// The SuspendSource consult (best-effort, nil-inert): a
			// SUSPENDED workspace still exists — the message names the
			// state and the two ways out; the guard's predicate stays
			// the DB row.
			if s.workspaceSuspended(ctx, sourceWS) {
				detail += "; the workspace is suspended — activate or delete it first"
			}
			return nil, &GuardError{Code: GuardWorkspaceBinding, Detail: detail}
		}
		// Destination guard: LIVE and owned. Any lookup failure (miss,
		// foreign, malformed id, deleted) renders the same refusal —
		// adoption cannot inject a project into a workspace the caller
		// does not own, nor adopt INTO a dead workspace.
		var destOwner string
		var destDeleted *time.Time
		if err := tx.QueryRow(ctx,
			`SELECT user_id, deleted_at FROM workspaces WHERE id=$1::uuid FOR UPDATE`, destWorkspaceID).Scan(&destOwner, &destDeleted); err != nil {
			return nil, &GuardError{Code: GuardWorkspaceBinding, Detail: "destination must be a live workspace you own"}
		}
		if destDeleted != nil || destOwner != actor.UserID {
			return nil, &GuardError{Code: GuardWorkspaceBinding, Detail: "destination must be a live workspace you own"}
		}
		// C2 — the claim posture: a LIVE claim refuses adoption (rows
		// named by short id); the claim's worker died with the source
		// pod, but the lease has not lapsed — the reconciler's global
		// lapse sweep or the caller's depose owns that window (bounded
		// by the lease TTL). Both claimed stages count: an in_progress
		// worker claim AND an in_review reviewer-persona claim (design
		// 0078 §C2 refuses ANY unexpired claim).
		liveRows, err := tx.Query(ctx, `
			SELECT short_id FROM tasks
			WHERE project_id=$1 AND stage IN ('in_progress','in_review')
			  AND claim_token IS NOT NULL AND lease_expires_at > now()
			ORDER BY short_id`, p.ID)
		if err != nil {
			return nil, err
		}
		var liveIDs []string
		for liveRows.Next() {
			var sid string
			if err := liveRows.Scan(&sid); err != nil {
				liveRows.Close()
				return nil, err
			}
			liveIDs = append(liveIDs, sid)
		}
		liveRows.Close()
		if err := liveRows.Err(); err != nil {
			return nil, err
		}
		if len(liveIDs) > 0 {
			return nil, &GuardError{Code: GuardClaimLive, Detail: "claims in flight on the project — adoption refused until they lapse (the reconciler's sweep) or are deposed: " + strings.Join(liveIDs, ", ")}
		}
		// EXPIRED claims (token set, lease ≤ now — or NULL, the same
		// expired shape the reconciler lapses) are force-cleared IN this
		// transaction: provably dead — the source pod is gone, the claim
		// cannot renew. Clear without failure-marking: attempts are
		// UNCHANGED, no failure event, no cooldown touched (the S5
		// depose philosophy). The clear is the full claim release
		// (claim_release.go): a dead claim's lease, persona provenance,
		// nudge ladder and typed wait never survive onto the row.
		// in_progress rows return to backlog; in_review rows (a dead
		// reviewer-persona claim) stay in_review UNCLAIMED with
		// implementer_session kept — the reconciler's unclaimed-in_review
		// pass re-mints the reviewer, the bounce keeps its target. A
		// pending_input row is a human wait (its token is kept by design,
		// 000050) — it carries through untouched; its exits are the
		// manager moves.
		clearedProgress, err := tx.Exec(ctx, `
			UPDATE tasks SET stage='backlog', stage_entered_at=now(), `+claimReleaseSQL+`
			WHERE project_id=$1 AND stage='in_progress' AND NOT pending_input
			  AND claim_token IS NOT NULL
			  AND (lease_expires_at IS NULL OR lease_expires_at <= now())`, p.ID)
		if err != nil {
			return nil, err
		}
		clearedReview, err := tx.Exec(ctx, `
			UPDATE tasks SET `+claimReleaseKeepImplementerSQL+`
			WHERE project_id=$1 AND stage='in_review' AND NOT pending_input
			  AND claim_token IS NOT NULL
			  AND (lease_expires_at IS NULL OR lease_expires_at <= now())`, p.ID)
		if err != nil {
			return nil, err
		}
		// The rebind — adoption's whole write. Config, epics, tasks,
		// subscriptions are project-keyed: they carry verbatim, nothing
		// resets (design 0078 §6–§7).
		if _, err := tx.Exec(ctx,
			`UPDATE projects SET target_workspace_id=$2::uuid, updated_at=now() WHERE id=$1`,
			p.ID, destWorkspaceID); err != nil {
			return nil, err
		}
		return map[string]any{
			"id":                p.ID,
			"from_workspace_id": sourceWS,
			"to_workspace_id":   destWorkspaceID,
			"cleared_claims":    clearedProgress.RowsAffected() + clearedReview.RowsAffected(),
		}, nil
	})
	if err != nil {
		return nil, err
	}
	_ = dup // a replayed request_id falls through to the re-resolve below (200-with-original at the render)
	return s.store.resolveProject(ctx, s.q(), actor.UserID, p.ID)
}

func projectStatusTx(ctx context.Context, tx pgx.Tx, actor Actor, p *Project, to string, action string) error {
	if _, err := tx.Exec(ctx, `UPDATE projects SET status=$2 WHERE id=$1`, p.ID, to); err != nil {
		return err
	}
	return nil
}

// ArchiveProject is reversible storage; it stops all claims into the
// project (the p CTE's status predicate).
func (s *Service) ArchiveProject(ctx context.Context, actor Actor, projectID, requestID string) (*Project, error) {
	return s.projectLifecycle(ctx, actor, projectID, "", ProjectArchived, "archive_project", requestID)
}

// UnarchiveProject restores active.
func (s *Service) UnarchiveProject(ctx context.Context, actor Actor, projectID, requestID string) (*Project, error) {
	return s.projectLifecycle(ctx, actor, projectID, "", ProjectActive, "unarchive_project", requestID)
}

func (s *Service) projectLifecycle(ctx context.Context, actor Actor, projectID, shortIDOrID, to, action, requestID string) (*Project, error) {
	p, err := s.store.resolveProject(ctx, s.q(), actor.UserID, pick(projectID, shortIDOrID))
	if err != nil {
		return nil, err
	}
	if err := requireOwner(actor, p.UserID, "project", pick(projectID, shortIDOrID)); err != nil {
		return nil, err
	}
	if err := requireManagerAction(actor, p); err != nil {
		return nil, err
	}
	// Replay-first (a caller key that already landed renders the
	// original outcome — the status the original write left behind must
	// not turn a replay into a guard error).
	dup, err := s.replayOf(ctx, p.ID, requestID, action)
	if err != nil {
		return nil, err
	}
	if dup != nil {
		return nil, dup
	}
	if p.Status == to {
		return p, nil
	}
	ew := &eventWriter{svc: s, projectID: p.ID, requestID: requestID, action: action, itemKind: "project", itemID: p.ID, actor: actor}
	_, _, err = ew.run(ctx, func(tx pgx.Tx) (map[string]any, error) {
		if err := projectStatusTx(ctx, tx, actor, p, to, action); err != nil {
			return nil, err
		}
		return map[string]any{"id": p.ID, "status": to}, nil
	})
	if err != nil {
		return nil, err
	}
	return s.store.resolveProject(ctx, s.q(), actor.UserID, p.ID)
}

// --- Epics ----------------------------------------------------------------------

// CreateEpic creates a draft epic (the default status per ruling R2).
func (s *Service) CreateEpic(ctx context.Context, actor Actor, projectID, shortIDOrID string, in EpicInput, requestID string) (*Epic, error) {
	p, err := s.store.resolveProject(ctx, s.q(), actor.UserID, pick(projectID, shortIDOrID))
	if err != nil {
		return nil, err
	}
	if err := requireOwner(actor, p.UserID, "project", pick(projectID, shortIDOrID)); err != nil {
		return nil, err
	}
	if err := requireManagerAction(actor, p); err != nil {
		return nil, err
	}
	if in.Title == "" {
		return nil, &GuardError{Code: "validation", Detail: "epic title is required"}
	}
	// #1837 P1b: caps + corruption heuristics.
	if err := ValidateEpicInput(in); err != nil {
		return nil, err
	}
	// The epic's OWN model override (design 0077 §2.4): the stored text
	// guard rides the same discipline as the config key. "" is the
	// CLEAR value at the tri-state, never a stored text. The §4 belt
	// rides BEFORE any write: the catalog-facing validation (nil seam
	// ⇒ refuse; readable miss ⇒ refuse with did-you-mean; bare hit ⇒
	// store QUALIFIED; unreadable ⇒ optimistic verbatim). The whole
	// write refuses — nothing partial lands.
	if in.Model != nil && *in.Model != "" {
		if err := validateModelRefText("model", *in.Model); err != nil {
			return nil, err
		}
		qualified, verr := s.validateModelRef(ctx, p.TargetWorkspaceID, *in.Model)
		if verr != nil {
			return nil, verr
		}
		in.Model = &qualified
	}
	// #1948 r2: the project arm covers this seam too — a draft epic
	// minted into an archived project sits outside the claimable set
	// with no signal (the last unguarded creation seam of this class).
	replay, err := s.replayOf(ctx, p.ID, requestID, "create_epic")
	if err != nil {
		return nil, err
	}
	if replay == nil {
		if err := refuseArchivedProjectCreateTarget(p); err != nil {
			return nil, err
		}
	}
	epicID := uuid.NewString()
	ew := &eventWriter{svc: s, projectID: p.ID, requestID: requestID, action: "create_epic", itemKind: "epic", itemID: epicID, actor: actor}
	outcome, dup, err := ew.run(ctx, func(tx pgx.Tx) (map[string]any, error) {
		// r1 in-tx re-check (same discipline as CreateTask): a
		// concurrent ArchiveProject serializes against the locked
		// project row instead of slipping a starved epic through.
		var projStatus string
		if err := tx.QueryRow(ctx,
			`SELECT status FROM projects WHERE id=$1 FOR UPDATE`, p.ID).Scan(&projStatus); err != nil {
			return nil, err
		}
		if err := refuseArchivedProjectCreateStatus(p.ShortID, projStatus); err != nil {
			return nil, err
		}
		shortID, err := mintUnique(ctx, txQ{tx}, "epics", PrefixEpic, taskMintOwnerScope, actor.UserID)
		if err != nil {
			return nil, err
		}
		// The epic's OWN model override at create (design 0077 §2.4):
		// a set value stores verbatim; nil and "" store NULL — the
		// typed pointer binds NULL correctly (the in.WrapUpReview
		// *bool discipline).
		var epicModelRef *string
		if in.Model != nil && *in.Model != "" {
			epicModelRef = in.Model
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO epics (id, project_id, short_id, title, outcome, status, project_name, tags, model_ref, quantum, wrap_up_review)
			VALUES ($1, $2, $3, $4, $5, 'draft', $6, $7, $8, $9, COALESCE($10, false))`,
			epicID, p.ID, shortID, in.Title, in.Outcome, p.Name, tagsOrEmpty(in.Tags), epicModelRef, s.cfg.DRRQuantum, in.WrapUpReview); err != nil {
			return nil, err
		}
		return map[string]any{"id": epicID, "short_id": shortID}, nil
	})
	if err != nil {
		return nil, err
	}
	_ = dup
	// On replay the outcome's id is the ORIGINAL epic (a fresh uuid was
	// pre-generated this call): resolve from the recorded outcome.
	if oid, _ := outcome["id"].(string); oid != "" {
		return s.GetEpic(ctx, oid, "")
	}
	return s.GetEpic(ctx, epicID, "")
}

// UpdateEpic updates title/outcome/tags (outcome is the human's
// steering wheel, ruling R2). A title rename cascades tasks.epic_name.
func (s *Service) UpdateEpic(ctx context.Context, actor Actor, epicID, shortIDOrID string, in EpicInput, requestID string) (*Epic, error) {
	e, err := s.store.resolveEpic(ctx, s.q(), "", pick(epicID, shortIDOrID))
	if err != nil {
		return nil, err
	}
	p, err := s.store.resolveProject(ctx, s.q(), "", e.ProjectID)
	if err != nil {
		return nil, err
	}
	if err := requireOwner(actor, p.UserID, "epic", pick(epicID, shortIDOrID)); err != nil {
		return nil, err
	}
	if err := requireManagerAction(actor, p); err != nil {
		return nil, err
	}
	// #1837 P1b: caps + corruption heuristics. PATCH semantics (#2343
	// amendment — the epic PATCH rides the task-side patch-safe
	// discipline now): TITLE falls back to the stored value when
	// omitted; OUTCOME keeps the stored value when the patch carries
	// none or an empty one (the empty bind is the keep arm — the live
	// {model}-only repro cleared the outcome to "" because the omitted
	// field bound "" and the write was REPLACE-unconditional: a
	// full-replace read as data loss on real boards, issue #2343); TAGS
	// keep when absent (nil), replace when present ([] clears). Only
	// EMPTY values skip validation above.
	if err := ValidateEpicInput(in); err != nil {
		return nil, err
	}
	// The epic's OWN model override (design 0077 §2.4): the stored text
	// guard, then the tri-state arm on the UPDATE (nil untouched, ""
	// clears, a value sets). The §4 belt rides BEFORE any write (the
	// whole update refuses — nothing partial lands).
	if in.Model != nil && *in.Model != "" {
		if err := validateModelRefText("model", *in.Model); err != nil {
			return nil, err
		}
		qualified, verr := s.validateModelRef(ctx, p.TargetWorkspaceID, *in.Model)
		if verr != nil {
			return nil, verr
		}
		in.Model = &qualified
	}
	title := in.Title
	if title == "" {
		title = e.Title
	}
	ew := &eventWriter{svc: s, projectID: p.ID, requestID: requestID, action: "update_epic", itemKind: "epic", itemID: e.ID, actor: actor}
	_, dup, err := ew.run(ctx, func(tx pgx.Tx) (map[string]any, error) {
		// The patch-safe keeps ride the SQL arms (#2343): outcome keeps
		// on the empty bind (absent/explicit-"" never clear), tags keep
		// on the NULL bind (absent never clears; [] clears). in.Tags is
		// passed RAW — tagsOrEmpty would coerce nil to '{}' and defeat
		// the keep arm.
		if _, err := tx.Exec(ctx, `
			UPDATE epics SET title=$2,
				outcome=CASE WHEN $3::text = '' THEN outcome ELSE $3::text END,
				tags=CASE WHEN $4::text[] IS NULL THEN tags ELSE $4::text[] END,
				wrap_up_review=COALESCE($5, wrap_up_review),
				model_ref=CASE WHEN $6::text IS NULL THEN model_ref ELSE NULLIF($6::text, '') END
			WHERE id=$1`,
			e.ID, title, in.Outcome, in.Tags, in.WrapUpReview, in.Model); err != nil {
			return nil, err
		}
		if title != e.Title {
			if _, err := tx.Exec(ctx, `UPDATE tasks SET epic_name=$2 WHERE epic_id=$1`, e.ID, title); err != nil {
				return nil, err
			}
		}
		return map[string]any{"id": e.ID}, nil
	})
	if err != nil {
		return nil, err
	}
	_ = dup
	return s.GetEpic(ctx, e.ID, "")
}

// EpicActivate starts feeding. The immediate RC4 re-check applies to
// draft/paused/archived-origin activations (a finished epic completes at
// activation); the completed→active re-open is exempt (r13 pin).
// #1747: activation refuses cross-epic edges into INACTIVE epics unless
// acknowledged (structurally-broken subgraph guard) and resumes any
// in-flight workers paused under the epic (the pause-must-pause lever).
// #1699 (#1772): requestID threads the lifecycle replay (Duplicate→200).
func (s *Service) EpicActivate(ctx context.Context, actor Actor, epicID, shortIDOrID string, ackInactiveDeps bool, requestID string) (*Epic, error) {
	e, err := s.store.resolveEpic(ctx, s.q(), "", pick(epicID, shortIDOrID))
	if err != nil {
		return nil, err
	}
	// Ownership FIRST (authz matrix finding, PR #2644): the inactive-deps
	// 409 below previously answered a foreign epic before epicLifecycle's
	// owner check ran — a state oracle on someone else's board. A foreign
	// epic is the plain 404 a miss is.
	ep, err := s.store.resolveProject(ctx, s.q(), "", e.ProjectID)
	if err != nil {
		return nil, err
	}
	if err := requireOwner(actor, ep.UserID, "epic", pick(epicID, shortIDOrID)); err != nil {
		return nil, err
	}
	if !ackInactiveDeps {
		n, err := s.countInactiveEpicDeps(ctx, e.ID)
		if err != nil {
			return nil, err
		}
		if n > 0 {
			return nil, &GuardError{Code: GuardEpicState, Detail: fmt.Sprintf("%d cross-epic dependenc(ies) enter inactive epics — acknowledge (acknowledgeInactiveDeps) or resolve them first", n)}
		}
	}
	e, err = s.epicLifecycle(ctx, actor, epicID, shortIDOrID, EpicActive, "epic_activate", true, requestID)
	if err != nil {
		return nil, err
	}
	// Resume directives: in-flight workers held under the epic's pause
	// continue (post-commit, best-effort — the flag is authoritative).
	s.deliverToEpicWorkers(ctx, e.ID, DirectiveResume)
	return e, nil
}

// countInactiveEpicDeps counts the epic's dependency edges whose
// prerequisite task lives in an inactive (draft/paused/archived) epic —
// the structurally-broken-subgraph predicate for epic_activate (#1747).
func (s *Service) countInactiveEpicDeps(ctx context.Context, epicID string) (int, error) {
	var n int
	err := s.q().QueryRow(ctx, `
		SELECT count(*) FROM board_dependencies d
		JOIN tasks t ON t.id = d.task_id AND t.epic_id = $1
		JOIN tasks dep ON dep.id = d.depends_on_task_id
		JOIN epics de ON de.id = dep.epic_id
		WHERE de.status IN ('draft','paused','archived')`, epicID).Scan(&n)
	return n, err
}

// EpicInitialReadySet renders the epic's initial ready set (backlog,
// unblocked, unpaused, not cooling down) — epic_activate's report and
// import_plan's plan-approval render share it (#1747).
func (s *Service) EpicInitialReadySet(ctx context.Context, epicID string) ([]string, error) {
	rows, err := s.q().Query(ctx, `
		SELECT t.short_id FROM tasks t
		WHERE t.epic_id = $1 AND t.stage = 'backlog'
		  AND NOT t.is_blocked AND NOT t.paused
		  AND (t.cooldown_until IS NULL OR t.cooldown_until < now())
		ORDER BY t.created_at, t.id`, epicID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// EpicPause stops new claims, never interrupts in-flight leases — and,
// per #1747's pause-must-pause ruling, delivers HALT directives to every
// in-flight worker under the epic (they land at the current turn's
// boundary; forward writes refuse while the epic is paused).
func (s *Service) EpicPause(ctx context.Context, actor Actor, epicID, shortIDOrID, requestID string) (*Epic, error) {
	e, err := s.epicLifecycle(ctx, actor, epicID, shortIDOrID, EpicPaused, "epic_pause", false, requestID)
	if err != nil {
		return nil, err
	}
	s.deliverToEpicWorkers(ctx, e.ID, DirectiveHalt)
	return e, nil
}

// EpicArchive is reversible storage.
func (s *Service) EpicArchive(ctx context.Context, actor Actor, epicID, shortIDOrID, requestID string) (*Epic, error) {
	return s.epicLifecycle(ctx, actor, epicID, shortIDOrID, EpicArchived, "epic_archive", false, requestID)
}

// EpicUnarchive always restores active (the resumable default) — and, as
// an archived-origin activation, runs the immediate re-check (r13 pin).
func (s *Service) EpicUnarchive(ctx context.Context, actor Actor, epicID, shortIDOrID, requestID string) (*Epic, error) {
	return s.epicLifecycle(ctx, actor, epicID, shortIDOrID, EpicActive, "epic_unarchive", true, requestID)
}

func (s *Service) epicLifecycle(ctx context.Context, actor Actor, epicID, shortIDOrID, to, action string, recheck bool, requestID string) (*Epic, error) {
	e, err := s.store.resolveEpic(ctx, s.q(), "", pick(epicID, shortIDOrID))
	if err != nil {
		return nil, err
	}
	p, err := s.store.resolveProject(ctx, s.q(), "", e.ProjectID)
	if err != nil {
		return nil, err
	}
	if err := requireOwner(actor, p.UserID, "epic", pick(epicID, shortIDOrID)); err != nil {
		return nil, err
	}
	if err := requireManagerAction(actor, p); err != nil {
		return nil, err
	}
	// Replay-first: the allowed-map below reads the status the ORIGINAL
	// write may have changed (activate's replay sees active→active) — a
	// landed caller key renders the original outcome instead of a guard
	// error.
	dup, err := s.replayOf(ctx, p.ID, requestID, action)
	if err != nil {
		return nil, err
	}
	if dup != nil {
		return nil, dup
	}
	allowed := map[string][]string{
		EpicActive:   {EpicDraft, EpicPaused, EpicCompleted, EpicArchived},
		EpicPaused:   {EpicActive},
		EpicArchived: {EpicDraft, EpicActive, EpicPaused, EpicCompleted},
	}
	ok := false
	for _, from := range allowed[to] {
		if from == e.Status {
			ok = true
		}
	}
	if !ok {
		return nil, &GuardError{Code: GuardEpicState, Detail: fmt.Sprintf("epic %s→%s is not a lifecycle transition (from %s)", e.Status, to, e.Status)}
	}
	ew := &eventWriter{svc: s, projectID: p.ID, requestID: requestID, action: action, itemKind: "epic", itemID: e.ID, actor: actor}
	var wrapNudge nudge
	_, dup, err = ew.run(ctx, func(tx pgx.Tx) (map[string]any, error) {
		if _, err := tx.Exec(ctx, `UPDATE epics SET status=$2 WHERE id=$1`, e.ID, to); err != nil {
			return nil, err
		}
		// The immediate re-check (RC4): draft/paused/archived-origin
		// activations of a finished epic complete immediately (or mint
		// the wrap-up, when the epic has wrapUpReview enabled — the
		// seam funnels both); the completed→active re-open is exempt
		// (stays active until follow-up work lands and finishes).
		if recheck && e.Status != EpicCompleted {
			if _, _, err := s.wrapUpAwareEpicCompletion(ctx, tx, e.ID, &wrapNudge); err != nil {
				return nil, err
			}
		}
		return map[string]any{"id": e.ID, "status": to}, nil
	})
	if err != nil {
		return nil, err
	}
	_ = dup
	// A wrap-up minted at activation rides its spawn post-commit (r1-C5).
	wrapNudge.fire(ctx, s)
	if to == EpicActive {
		// Event-driven drive: activation starts feeding (§4.4).
		s.pokeDrive(p.ID)
	}
	return s.GetEpic(ctx, e.ID, "")
}

// --- Tasks ----------------------------------------------------------------------

// CreateTask creates a backlog task in an epic.
func (s *Service) CreateTask(ctx context.Context, actor Actor, epicID, shortIDOrID string, in TaskInput, requestID string) (*Task, error) {
	e, err := s.store.resolveEpic(ctx, s.q(), "", pick(epicID, shortIDOrID))
	if err != nil {
		return nil, err
	}
	p, err := s.store.resolveProject(ctx, s.q(), "", e.ProjectID)
	if err != nil {
		return nil, err
	}
	if err := requireOwner(actor, p.UserID, "epic", pick(epicID, shortIDOrID)); err != nil {
		return nil, err
	}
	if err := requireManagerAction(actor, p); err != nil {
		return nil, err
	}
	// #1948: refuse loud before any write — a task created into a
	// terminal epic (completed/archived) or an archived project sits
	// permanently outside the claimable set with no error and no audit
	// signal. Paused/draft targets stay green (scheduling lever /
	// pre-activation). Replay-first (projectLifecycle's discipline): a
	// requestId that already landed renders the original outcome — the
	// state the original write left behind must not turn a replay into
	// a guard error.
	replay, err := s.replayOf(ctx, p.ID, requestID, "create_task")
	if err != nil {
		return nil, err
	}
	if replay == nil {
		if err := refuseArchivedProjectCreateTarget(p); err != nil {
			return nil, err
		}
		if err := refuseTerminalEpicCreateTarget(e); err != nil {
			return nil, err
		}
	}
	if in.Title == "" {
		return nil, &GuardError{Code: "validation", Detail: "task title is required"}
	}
	// #1837 P1b: caps + corruption heuristics.
	if err := ValidateTaskInput(in); err != nil {
		return nil, err
	}
	// The story's OWN model override (design 0077 §2.4): the stored
	// text guard rides the same discipline as the config key. "" is the
	// CLEAR value at the tri-state, never a stored text. The §4 belt
	// rides BEFORE any write: the catalog-facing validation (the whole
	// create refuses — nothing partial lands; a bare hit stores
	// QUALIFIED).
	if in.Model != nil && *in.Model != "" {
		if err := validateModelRefText("model", *in.Model); err != nil {
			return nil, err
		}
		qualified, verr := s.validateModelRef(ctx, p.TargetWorkspaceID, *in.Model)
		if verr != nil {
			return nil, verr
		}
		in.Model = &qualified
	}
	// #1849 items 1+6: the atomic-create seed contract — a charter,
	// criteria, and no placeholder-class tokens (UPDATE is exempt:
	// patches clear fields deliberately).
	if err := validateTaskSeed(in); err != nil {
		return nil, err
	}
	// #1747 DAG blast-radius bound: nodes per epic.
	var nodes int
	if err := s.q().QueryRow(ctx, `SELECT count(*) FROM tasks WHERE epic_id=$1`, e.ID).Scan(&nodes); err != nil {
		return nil, err
	}
	if nodes >= s.cfg.MaxNodesPerEpic {
		return nil, &GuardError{Code: GuardGraphLimit, Detail: fmt.Sprintf("epic holds %d tasks (max %d) — the blast-radius bound refuses more", nodes, s.cfg.MaxNodesPerEpic)}
	}
	// Inline dependsOn (#1747): the edges are added in the create's OWN
	// transaction (a bad ref or guard rolls the create back).
	deps, err := s.resolveDepRefs(ctx, p, in.DependsOn)
	if err != nil {
		return nil, err
	}
	taskID := uuid.NewString()
	ew := &eventWriter{svc: s, projectID: p.ID, requestID: requestID, action: "create_task", itemKind: "task", itemID: taskID, actor: actor}
	outcome, dup, err := ew.run(ctx, func(tx pgx.Tx) (map[string]any, error) {
		// r1 (#1948 review): the pre-write guard is check-then-act —
		// re-check under row locks INSIDE the write transaction so a
		// concurrent epicCompletionCheck / archive / ArchiveProject
		// serializes against this create (the TaskStart in-tx
		// precedent). The failpoint between the two checks is the
		// deterministic race seam the kill-pin arms.
		if s.failpoint != nil {
			if ferr := s.failpoint("create_task.recheck"); ferr != nil {
				return nil, ferr
			}
		}
		var epicStatus, projStatus string
		if err := tx.QueryRow(ctx, `
			SELECT e.status, p.status FROM epics e
			JOIN projects p ON p.id = e.project_id
			WHERE e.id = $1 FOR UPDATE OF e, p`, e.ID).Scan(&epicStatus, &projStatus); err != nil {
			return nil, err
		}
		if err := refuseArchivedProjectCreateStatus(p.ShortID, projStatus); err != nil {
			return nil, err
		}
		if err := refuseTerminalEpicCreateStatus(e.ShortID, epicStatus); err != nil {
			return nil, err
		}
		shortID, err := mintUnique(ctx, txQ{tx}, "tasks", PrefixTask, taskMintOwnerScope, actor.UserID)
		if err != nil {
			return nil, err
		}
		// The story's OWN model override at create (design 0077 §2.4):
		// a set value stores verbatim; nil and "" (the no-override
		// shapes) store NULL — the typed pointer binds NULL correctly,
		// COALESCE-free.
		var taskModelRef *string
		if in.Model != nil && *in.Model != "" {
			taskModelRef = in.Model
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO tasks (id, project_id, epic_id, short_id, title, description,
			                   project_name, epic_name, tags, model_ref, acceptance_criteria)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)`,
			taskID, p.ID, e.ID, shortID, in.Title, in.Description,
			p.Name, e.Title, tagsOrEmpty(in.Tags), taskModelRef, criteriaJSON(in.AcceptanceCriteria)); err != nil {
			return nil, err
		}
		for _, dep := range deps {
			if err := s.insertDependencyTx(ctx, tx, p, taskID, dep); err != nil {
				return nil, err
			}
		}
		if err := rederiveBlocked(ctx, txQ{tx}, taskID); err != nil {
			return nil, err
		}
		return map[string]any{"id": taskID, "short_id": shortID}, nil
	})
	if err != nil {
		return nil, err
	}
	_ = dup
	// Event-driven drive: a created backlog task is potential work (the
	// project's epics gate it; the drive's predicates resolve the rest).
	s.pokeDrive(p.ID)
	// On replay the outcome's id is the ORIGINAL task: resolve from the
	// recorded outcome (200-with-original). The resolved row is the
	// original's CURRENT state — claimed+stamped since, possibly — so
	// the echo rides the #1922 read-edge translation like every other
	// task-bearing response (review round 2, finding 1).
	resolveEcho := func(id string) (*Task, error) {
		out, err := s.store.resolveTask(ctx, s.q(), p.ID, id)
		if err != nil {
			return nil, err
		}
		s.translateTaskReads(ctx, out)
		return out, nil
	}
	if oid, _ := outcome["id"].(string); oid != "" {
		return resolveEcho(oid)
	}
	return resolveEcho(taskID)
}

// UpdateTask patches fields; criteria check-off rides here (the
// reviewer's Done preparation).
func (s *Service) UpdateTask(ctx context.Context, actor Actor, taskID, shortIDOrID string, in TaskInput, requestID string) (*Task, error) {
	t, err := s.store.resolveTask(ctx, s.q(), "", pick(taskID, shortIDOrID))
	if err != nil {
		return nil, err
	}
	p, err := s.store.resolveProject(ctx, s.q(), "", t.ProjectID)
	if err != nil {
		return nil, err
	}
	if err := requireOwner(actor, p.UserID, "task", pick(taskID, shortIDOrID)); err != nil {
		return nil, err
	}
	if err := requireManagerAction(actor, p); err != nil {
		return nil, err
	}
	// #1837 P1b: caps + corruption heuristics (patch-safe: empty
	// fields pass and keep existing values).
	if err := ValidateTaskInput(in); err != nil {
		return nil, err
	}
	// The story's OWN model override (design 0077 §2.4): the stored
	// text guard rides the same discipline as the config key (the
	// ModelRefMax cap; qualified-or-flat admitted). "" is the CLEAR
	// value, never a stored text. The §4 belt rides BEFORE any write
	// (the whole update refuses — nothing partial lands).
	if in.Model != nil && *in.Model != "" {
		if err := validateModelRefText("model", *in.Model); err != nil {
			return nil, err
		}
		qualified, verr := s.validateModelRef(ctx, p.TargetWorkspaceID, *in.Model)
		if verr != nil {
			return nil, verr
		}
		in.Model = &qualified
	}
	title, desc := t.Title, t.Description
	if in.Title != "" {
		title = in.Title
	}
	if in.Description != "" {
		desc = in.Description
	}
	criteria := t.AcceptanceCriteria
	if in.AcceptanceCriteria != nil {
		criteria = in.AcceptanceCriteria
	}
	// #1837 P2b: mutual exclusion + bounds are LOUD (an accidental
	// pass-through never silently checks a criterion).
	if err := validateCriteriaUpdate(in, criteria); err != nil {
		return nil, err
	}
	if in.SetCriteriaMet != nil {
		criteria[in.SetCriteriaMet.Index].Met = in.SetCriteriaMet.Met
	}
	tags := t.Tags
	if in.Tags != nil {
		tags = in.Tags
	}
	ew := &eventWriter{svc: s, projectID: p.ID, requestID: requestID, action: "update_task", itemKind: "task", itemID: t.ID, actor: actor}
	// The tri-state model arm (design 0077 §2.4, the tags discipline):
	// nil = the column is untouched (CASE keeps it), "" = CLEAR (the
	// column stores NULL), a value = set. NULL never rides the write.
	_, dup, err := ew.run(ctx, func(tx pgx.Tx) (map[string]any, error) {
		if _, err := tx.Exec(ctx, `
			UPDATE tasks SET title=$2, description=$3, tags=$4, acceptance_criteria=$5,
				model_ref=CASE WHEN $6::text IS NULL THEN model_ref ELSE NULLIF($6::text, '') END
			WHERE id=$1`,
			t.ID, title, desc, tagsOrEmpty(tags), criteriaJSON(criteria), in.Model); err != nil {
			return nil, err
		}
		return map[string]any{"id": t.ID}, nil
	})
	if err != nil {
		return nil, err
	}
	_ = dup
	// #1922: the write echo rides the read-edge phrase translation (the
	// canonical row committed; the response copy translates).
	out, err := s.store.resolveTask(ctx, s.q(), p.ID, t.ID)
	if err != nil {
		return nil, err
	}
	s.translateTaskReads(ctx, out)
	return out, nil
}

// AddDependency adds a structural edge. The DB trigger enforces
// same-project / no-self / acyclic (full DFS); violations map to 409 +
// did-you-mean (R4a). is_blocked is re-derived in-transaction.
func (s *Service) AddDependency(ctx context.Context, actor Actor, taskID, shortIDOrID, dependsOnID, requestID string) error {
	return s.addDependency(ctx, actor, pick(taskID, shortIDOrID), dependsOnID, requestID)
}

func (s *Service) addDependency(ctx context.Context, actor Actor, taskRef, dependsOnID, requestID string) error {
	t, err := s.store.resolveTask(ctx, s.q(), "", taskRef)
	if err != nil {
		return err
	}
	p, err := s.store.resolveProject(ctx, s.q(), "", t.ProjectID)
	if err != nil {
		return err
	}
	if err := requireOwner(actor, p.UserID, "task", taskRef); err != nil {
		return err
	}
	if err := requireManagerAction(actor, p); err != nil {
		return err
	}
	// The target resolves UNSCOPED: a cross-workspace target must surface
	// as the trigger's 409-class (R4a), not a scoped 404 — the guard is
	// the authority, authz rides the SOURCE task's project.
	dep, err := s.store.resolveTask(ctx, s.q(), "", dependsOnID)
	if err != nil {
		var nf *NotFoundError
		if errors.As(err, &nf) {
			nf.Suggestions = append(nf.Suggestions, suggestTop3(dependsOnID, s.store.scopeCandidates(ctx, s.q(), "task", p.ID, ""))...)
		}
		return err
	}
	// A prerequisite on ANOTHER user's board is the plain miss (authz
	// matrix finding, PR #2644): the cross-workspace 409 below would
	// otherwise confirm that a guessed foreign task id exists. Same-owner
	// cross-workspace edges keep the R4a 409.
	if dp, perr := s.store.resolveProject(ctx, s.q(), "", dep.ProjectID); perr != nil {
		return perr
	} else if dp.UserID != p.UserID {
		return &NotFoundError{Item: "task", Identifier: dependsOnID,
			Suggestions: suggestTop3(dependsOnID, s.store.scopeCandidates(ctx, s.q(), "task", p.ID, ""))}
	}
	if t.ID == dep.ID {
		return &DependencyError{Code: "self", Detail: "a task cannot depend on itself",
			Suggestions: s.store.scopeCandidates(ctx, q2(s), "task", p.ID, "")}
	}
	// #1747 DAG spec: edges may cross epics (and projects) WITHIN a
	// workspace, never across workspaces. Pre-check in Go (r1-S2): the DB
	// trigger's RAISE carries identifiers a 409 has no business
	// disclosing; the trigger remains the race belt via mapDepErr.
	if err := s.checkEdgeWorkspace(ctx, p, dep); err != nil {
		return err
	}
	// #1747 blast-radius bound: max edges per node.
	if err := s.checkEdgeCaps(ctx, t.ID, dep.ID); err != nil {
		return err
	}
	ew := &eventWriter{svc: s, projectID: p.ID, requestID: requestID, action: "add_dependency", itemKind: "task", itemID: t.ID, actor: actor}
	_, dup, err := ew.run(ctx, func(tx pgx.Tx) (map[string]any, error) {
		if err := s.insertDependencyTx(ctx, tx, p, t.ID, dep); err != nil {
			return nil, err
		}
		if err := rederiveBlocked(ctx, tx, t.ID); err != nil {
			return nil, err
		}
		return map[string]any{"task_id": t.ID, "depends_on": dep.ID}, nil
	})
	if err != nil {
		return err
	}
	_ = dup
	return nil
}

// insertDependencyTx adds one edge inside an open transaction (the
// shared writer for add_dependency, create_task's inline dependsOn, and
// delete_task's reconnect) — duplicate edges are an idempotent no-op
// (ON CONFLICT DO NOTHING, #1747), the DB trigger is the cycle/shape
// belt, mapDepErr sanitizes its violations. §7 carve-out: wrap-up rows
// are born edge-free and STAY edge-free — either endpoint being a
// kind='wrapup' row refuses loud (the close path's unblockDependents
// exemption and the epic's drain math both lean on wrap-up rows never
// entering the dependency graph).
func (s *Service) insertDependencyTx(ctx context.Context, tx pgx.Tx, p *Project, taskID string, dep *Task) error {
	var srcKind, depKind string
	if err := tx.QueryRow(ctx, `
		SELECT (SELECT kind FROM tasks WHERE id=$1), (SELECT kind FROM tasks WHERE id=$2)`,
		taskID, dep.ID).Scan(&srcKind, &depKind); err != nil {
		return err
	}
	if srcKind == TaskKindWrapup || depKind == TaskKindWrapup {
		return &DependencyError{Code: "wrapup_endpoint",
			Detail: "wrap-up rows never enter the dependency graph (engine-driven review rows are edge-free, epic wrap-up review §7)"}
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO board_dependencies (task_id, depends_on_task_id, created_by)
		VALUES ($1, $2, $3) ON CONFLICT DO NOTHING`, taskID, dep.ID, p.UserID); err != nil {
		return mapDepErr(err, p.ID)
	}
	return nil
}

// checkEdgeWorkspace enforces "cross-epic within a workspace, never
// cross-workspace" (#1747): the dep task's project must target the SAME
// workspace as the source's.
func (s *Service) checkEdgeWorkspace(ctx context.Context, source *Project, dep *Task) error {
	var depWS string
	if err := s.q().QueryRow(ctx, `SELECT target_workspace_id::text FROM projects WHERE id=$1`, dep.ProjectID).Scan(&depWS); err != nil {
		return err
	}
	if depWS != source.TargetWorkspaceID {
		return &DependencyError{Code: "cross_workspace",
			Detail: "cross-workspace dependency rejected (edges live within a workspace, #1747)"}
	}
	return nil
}

// checkEdgeCaps enforces the per-node edge bound (#1747: 16 default) —
// counted over BOTH directions of each node.
func (s *Service) checkEdgeCaps(ctx context.Context, sourceID, depID string) error {
	var srcEdges, depEdges int
	if err := s.q().QueryRow(ctx, `
		SELECT
		  (SELECT count(*) FROM board_dependencies WHERE task_id=$1 OR depends_on_task_id=$1),
		  (SELECT count(*) FROM board_dependencies WHERE task_id=$2 OR depends_on_task_id=$2)`,
		sourceID, depID).Scan(&srcEdges, &depEdges); err != nil {
		return err
	}
	if srcEdges >= s.cfg.MaxEdgesPerNode || depEdges >= s.cfg.MaxEdgesPerNode {
		return &GuardError{Code: GuardGraphLimit, Detail: fmt.Sprintf("edge cap reached (max %d per node) — the blast-radius bound refuses more", s.cfg.MaxEdgesPerNode)}
	}
	return nil
}

// resolveDepRefs resolves inline dependsOn references (short id or UUID)
// for create_task/import_plan: every ref must resolve to a task in the
// same workspace; self/cycle guards ride the writers.
func (s *Service) resolveDepRefs(ctx context.Context, p *Project, refs []string) ([]*Task, error) {
	if len(refs) == 0 {
		return nil, nil
	}
	out := make([]*Task, 0, len(refs))
	for _, ref := range refs {
		dep, err := s.store.resolveTask(ctx, s.q(), "", ref)
		if err != nil {
			return nil, err
		}
		if err := s.checkEdgeWorkspace(ctx, p, dep); err != nil {
			return nil, err
		}
		out = append(out, dep)
	}
	return out, nil
}

// mapDepErr translates the BEFORE INSERT trigger's violations into the
// R4a 409 shape with did-you-mean suggestions.
func mapDepErr(err error, projectID string) error {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		// Sanitized details only (r1-S2): the trigger's RAISE carries row
		// identifiers — a 409 never discloses them.
		msg := pgErr.Message
		switch {
		case strings.Contains(msg, "cannot depend on itself"):
			return &DependencyError{Code: "self", Detail: "a task cannot depend on itself"}
		case strings.Contains(msg, "cross-workspace dependency"):
			return &DependencyError{Code: "cross_workspace",
				Detail: "cross-workspace dependency rejected (edges live within a workspace, #1747)"}
		case strings.Contains(msg, "would create a cycle"):
			return &DependencyError{Code: "cycle",
				Detail: "dependency edge would create a cycle (ruling R4a)"}
		}
	}
	return err
}

// rederiveBlocked recomputes is_blocked for one task from the edge table
// (§4.1-edges maintenance; RC3 is the sweep-level belt).
func rederiveBlocked(ctx context.Context, q Queryer, taskID string) error {
	_, err := q.Exec(ctx, `
		UPDATE tasks t SET is_blocked = EXISTS(
			SELECT 1 FROM board_dependencies d
			JOIN tasks dep ON dep.id = d.depends_on_task_id
			WHERE d.task_id = t.id AND dep.stage <> 'done')
		WHERE t.id = $1`, taskID)
	return err
}

// RemoveDependency removes an edge and re-derives is_blocked (one of the
// pending_input resolutions: removing an abandoned prerequisite's edge
// unblocks the row — the human re-queue stays a move_stage write).
func (s *Service) RemoveDependency(ctx context.Context, actor Actor, taskID, shortIDOrID, dependsOnID, requestID string) error {
	t, err := s.store.resolveTask(ctx, s.q(), "", pick(taskID, shortIDOrID))
	if err != nil {
		return err
	}
	p, err := s.store.resolveProject(ctx, s.q(), "", t.ProjectID)
	if err != nil {
		return err
	}
	if err := requireOwner(actor, p.UserID, "task", pick(taskID, shortIDOrID)); err != nil {
		return err
	}
	if err := requireManagerAction(actor, p); err != nil {
		return err
	}
	// Resolve the target like AddDependency does (r1-C1): every
	// addressing surface is short-ID-first, and a raw short id against
	// the uuid column would match zero rows and report success.
	dep, err := s.store.resolveTask(ctx, s.q(), p.ID, dependsOnID)
	if err != nil {
		return err
	}
	ew := &eventWriter{svc: s, projectID: p.ID, requestID: requestID, action: "remove_dependency", itemKind: "task", itemID: t.ID, actor: actor}
	_, dup, err := ew.run(ctx, func(tx pgx.Tx) (map[string]any, error) {
		if _, err := tx.Exec(ctx, `DELETE FROM board_dependencies WHERE task_id=$1 AND depends_on_task_id=$2`, t.ID, dep.ID); err != nil {
			return nil, err
		}
		if err := rederiveBlocked(ctx, txQ{tx}, t.ID); err != nil {
			return nil, err
		}
		return map[string]any{"task_id": t.ID, "removed": dep.ID}, nil
	})
	if err != nil {
		return err
	}
	_ = dup
	// Event-driven drive: removing an abandoned prerequisite's edge
	// unblocks the row (§4.4's unblocking events).
	s.pokeDrive(p.ID)
	return nil
}

func pick(id, shortIDOrID string) string {
	if id != "" {
		return id
	}
	return shortIDOrID
}

// q2 adapts the service to a Queryer for candidate scoping.
func q2(s *Service) Queryer { return s.q() }

// GetTaskInWorkspace is the agent surface's reader (r1-S1): resolution,
// row, and did-you-mean suggestions all scoped to the caller's workspace.
func (s *Service) GetTaskInWorkspace(ctx context.Context, workspaceID, taskID, shortIDOrID string) (*Task, error) {
	t, err := s.store.resolveTaskInWorkspace(ctx, s.q(), workspaceID, pick(taskID, shortIDOrID))
	if err != nil {
		return nil, err
	}
	s.decorateTask(ctx, t, nil, nil)
	// #1922: the worker's board_read rides the same phrase translation
	// as every other public read.
	s.translateTaskReads(ctx, t)
	return t, nil
}

// claimCapCensusSQL is THE #1747 concurrency-cap census, shared by the
// claim choke point (inFlightCountsForProject) and the read edge
// (concurrencyFor) so the gate and its waiting_on note cannot drift.
// $1 is the board owner's user id. Both counts use slotOccupancyWhere
// (slots.go), the same live-claim predicate the project slot gate and
// board_health's in_use count: an in_progress row occupies capacity
// only while it carries a claim token, its lease is live, and it is
// not pending_input-parked.
//
// 2026-12-28 (workspace aacdc929 starvation): the census used to count
// every stage='in_progress' row. A pending_input park keeps its real
// stage (000050), and the lease-lapse reclaim skips parked rows by
// design, so frozen parks counted against the owner's cap forever:
// three stuck_turn parks on one workspace plus a park on a soft-deleted
// workspace's archived project held 4 of the owner's 8 seats, and every
// ready story in the owner's other workspaces read concurrency_limit
// while its project showed 0 of 1 slots in use. A lapsed but not yet
// reclaimed lease is not counted either; the reconciler reclaims it
// within one sweep, and the slot gate already treats it as free.
//
// Review-bounce and pending-exit re-claims (stage.go) mint without
// consulting this cap. That is deliberate: the cap gates ADMISSION of
// new work at the drive and at task_start. A bounce continues a story
// that was already admitted, and refusing it would strand a reviewed
// story with its implementer idle. Those re-claims are counted here
// once minted, so the drive admits nothing new until the census drops
// back below the cap.
//
// The cap is consult-then-mint and is NOT serialized per owner: the
// drive's fleet lock is per WORKSPACE (claimOnce, engine.go), and
// task_start consults the census before taking that lock. Two
// admissions for one owner in different workspaces, or task_start
// racing the drive, can both read the census below the cap and both
// mint: a bounded transient overshoot (at most one per concurrent
// admitter), the same window shape the fleet cap's note in engine.go
// describes. The cap is a backpressure bound, never an exact ceiling.
const claimCapCensusSQL = `
	SELECT
	  (SELECT count(*) FROM tasks ti JOIN projects pi ON pi.id = ti.project_id
	   WHERE pi.user_id = $1 AND ` + slotOccupancyWhere + `),
	  (SELECT count(*) FROM tasks WHERE ` + slotOccupancyWhere + `)`

// claimCapCensus runs claimCapCensusSQL over q for one owner.
func claimCapCensus(ctx context.Context, q Queryer, userID string) (ConcurrencyCounts, error) {
	var c ConcurrencyCounts
	err := q.QueryRow(ctx, claimCapCensusSQL, userID).Scan(&c.UserInFlight, &c.GlobalInFlight)
	return c, err
}

// inFlightCountsForProject feeds the #1747 concurrency caps at the
// claim choke point: the project's owner (R7 — the per-USER cap is
// per-board-owner), the owner's and the instance's live-claim counts
// (claimCapCensusSQL), and the project's target workspace (the
// pressure gate's key). It lives in service.go, NOT
// engine.go/reconciler.go: the engine and reconciler are
// ownership-agnostic by construction (§4.7 forward-compat note,
// source-pinned by TestKill_SourceLevelOwnershipPins) — the owner
// column is this helper's business alone.
func (s *Service) inFlightCountsForProject(ctx context.Context, tx pgx.Tx, projectID string) (ConcurrencyCounts, string, error) {
	var targetWS, userID string
	if err := tx.QueryRow(ctx, `
		SELECT p.target_workspace_id::text, p.user_id FROM projects p WHERE p.id = $1`,
		projectID).Scan(&targetWS, &userID); err != nil {
		return ConcurrencyCounts{}, "", err
	}
	c, err := claimCapCensus(ctx, txQ{tx}, userID)
	return c, targetWS, err
}
