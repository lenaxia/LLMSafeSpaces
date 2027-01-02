// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package board

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

// AcceptanceCriterion is one checkable, LLM-verifiable criterion (ruling
// R2). Done = ALL criteria met + evidence — the criteria define Done, they
// never block (ruling R3's scope guard).
type AcceptanceCriterion struct {
	Text string `json:"text"`
	Met  bool   `json:"met"`
}

// Project is the DB row shape for projects (swimlane).
type Project struct {
	ID      string `json:"id"`
	ShortID string `json:"short_id"`
	// ShortIDDeprecated marks a row still carrying the pre-#1831 random
	// short-id form (IsDeprecatedBoardID): it keeps resolving through
	// the dual-accept window but is never minted again — new addressing
	// is the phrase form. Set at scan time; every read path carries it.
	ShortIDDeprecated bool       `json:"short_id_deprecated,omitempty"`
	UserID            string     `json:"user_id"`
	Name              string     `json:"name"`
	TargetWorkspaceID string     `json:"target_workspace_id,omitempty"`
	WorkerSlots       int        `json:"worker_slots"`
	SlotCooldownUntil *time.Time `json:"slot_cooldown_until,omitempty"`
	Tags              []string   `json:"tags"`
	Status            string     `json:"status"`
	Paused            bool       `json:"paused"` // #1747: the scheduling lever — blocks claiming, never interrupts leases
	// CreatorModelRef is the R1 creator snapshot (design 0077 §2.3):
	// captured ONCE at project create from the creating session's
	// current model via the SessionModelReader seam — the ONE writer is
	// CreateProject, the value never drifts after create, and it is
	// NEVER a caller input. Empty on REST-era/REST-shaped projects (no
	// caller session to snapshot). The QUALIFIED "provider/model"
	// persisted-selection string, bare flat when unqualified.
	CreatorModelRef string `json:"creator_model_ref,omitempty"`
	// Backpressure is the derived informational note when the project's
	// target workspace pod is under resource pressure (#1747 round 3:
	// "backpressure: disk 92%" — the engine stops claiming into the
	// workspace; the row says why).
	Backpressure string `json:"backpressure,omitempty"`
	// Pressure is the board-level backpressure state of the project's
	// target workspace (pressure_state.go, 2026-12-27): the DEBOUNCED
	// state over the spawn-admission guard — {active, since, cpu,
	// memory, available, floor, reasons, ...}. Nil when the workspace
	// has no live sample and no tracked episode. Derived, never stored.
	Pressure *BoardPressure `json:"pressure,omitempty"`
	// TargetWorkspaceName / TargetWorkspaceOrphaned are the #2309
	// provenance columns (design 0078 §2), DERIVED AT THE READ EDGE —
	// never stored: every projectColumns read LEFT JOINs workspaces on
	// the target id, so the name renders `coalesce(w.name,'')` and the
	// orphan marker is `w.id IS NULL OR w.deleted_at IS NOT NULL`. The
	// workspace row survives soft-delete (workspaces.deleted_at), so an
	// orphaned board still renders its name — empty only if the row were
	// hard-missing, which the FK and CreateProject's existence check make
	// impossible. Additive + omitempty: every Project-serializing surface
	// inherits them, unset rows render byte-identically.
	TargetWorkspaceName     string    `json:"target_workspace_name,omitempty"`
	TargetWorkspaceOrphaned bool      `json:"target_workspace_orphaned,omitempty"`
	CreatedAt               time.Time `json:"created_at"`
	UpdatedAt               time.Time `json:"updated_at"`
}

// Epic is the DB row shape for epics, including the DRR fairness state
// (vft/deficit/quantum — Postgres is the only fairness state, §4.4).
type Epic struct {
	ID        string `json:"id"`
	ProjectID string `json:"project_id"`
	ShortID   string `json:"short_id"`
	// ShortIDDeprecated: see Project.ShortIDDeprecated (#1831 window).
	ShortIDDeprecated bool      `json:"short_id_deprecated,omitempty"`
	Title             string    `json:"title"`
	Outcome           string    `json:"outcome"`
	Status            string    `json:"status"`
	ProjectName       string    `json:"project_name"`
	Tags              []string  `json:"tags"`
	VFT               int64     `json:"vft"`
	Deficit           int64     `json:"deficit"`
	Quantum           int       `json:"quantum"`
	CreatedAt         time.Time `json:"created_at"`
	UpdatedAt         time.Time `json:"updated_at"`
	// The epic wrap-up review lifecycle (§1b — explicit columns, never
	// derived). WrapUpReview is the on/off flag (default off); the rest
	// is engine-owned state: LastWrappedAt the coverage watermark
	// (advanced at close), WrapUpCount the consecutive-close ledger,
	// WrapUpTaskID the in-flight wrap-up pointer (rendered on reads as
	// the live wrap-up row's SHORT id — resolved at the read edge, never
	// stored denormalized), WrapUpAckPending the human circuit-breaker.
	WrapUpReview     bool       `json:"wrap_up_review,omitempty"`
	LastWrappedAt    *time.Time `json:"last_wrapped_at,omitempty"`
	WrapUpCount      int        `json:"wrapup_count,omitempty"`
	WrapUpTaskID     *string    `json:"wrapup_task_id,omitempty"`
	WrapUpAckPending bool       `json:"wrapup_ack_pending,omitempty"`
	// WrapUpCap renders the engine's consecutive-close cap beside the
	// count (§8's read surface: wrapup {count, cap, ack_pending,
	// in_flight_short_id, last_wrapped_at} — the flat fields above
	// render the rest; the cap is config-derived, decorated at the read
	// edge on wrap-up-enabled epics only).
	WrapUpCap int `json:"wrapup_cap,omitempty"`
	// Model is the epic's OWN model override (the chain's second
	// level, design 0077 §2.4 — the stored model_ref column; empty
	// renders absent). The RESOLVED model + source ride the resolution
	// lane's read-edge decoration, never this stored field.
	Model string `json:"model,omitempty"`
	// ResolvedModel is the DERIVED read-edge render (design 0077 §2.4,
	// §7.1 — the resolution lane's): the epic's chain walk with source
	// epic | project | creator (an epic's walk never consults a task
	// level). Never stored, never denormalized (R2).
	ResolvedModel *ResolvedModel `json:"resolvedModel,omitempty"`
	// Backpressure (derived, informational — see Project.Backpressure).
	Backpressure string `json:"backpressure,omitempty"`
	// Derived progress (never stored, ruling R2): Done over ALL tasks
	// (#1747). A zero denominator renders no-progress (IsNull true),
	// never 0/0.
	ProgressDone    int  `json:"progress_done"`
	ProgressTotal   int  `json:"progress_total"`
	ProgressDerived bool `json:"progress_derived"`
}

// Task is the DB row shape for tasks, including the dispatch state
// (claim_token, lease, attempts, provenance flag — §4.4).
type Task struct {
	ID        string `json:"id"`
	ProjectID string `json:"project_id"`
	EpicID    string `json:"epic_id"`
	ShortID   string `json:"short_id"`
	// ShortIDDeprecated: see Project.ShortIDDeprecated (#1831 window).
	ShortIDDeprecated bool   `json:"short_id_deprecated,omitempty"`
	Title             string `json:"title"`
	Description       string `json:"description"`
	Stage             string `json:"stage"`
	// Kind is the engine-owned row class (§1b): 'story' (the default —
	// every user-created row; omitted on the wire) or 'wrapup' (an
	// engine-minted epic wrap-up review row: born in_review, claimed by
	// the wrap-up reviewer persona, never served to worker spawns, never
	// a dependency endpoint, excluded from the epic's own drain/completion
	// math — no self-blocking paradox).
	Kind          string  `json:"kind,omitempty"`
	PendingOrigin *string `json:"pending_origin,omitempty"`
	PendingInput  bool    `json:"pending_input"`
	// NudgeID/NudgedAt are the LATEST lease-nudge sentinel (single
	// nullable slot, overwritten per nudge — owner ruling: only the most
	// recent nudge matters).
	NudgeID  string     `json:"nudge_id,omitempty"`
	NudgedAt *time.Time `json:"nudged_at,omitempty"`
	// Salvage is the LAST depose's recorded pointer (S5): what the
	// deposed attempt had pushed when its claim lapsed. Present on
	// lapsed-and-deposed rows (and backlog rows deposed after the
	// reclaim); the next claim's charter embeds it. Latest-only — see
	// SalvagePointer.
	Salvage     *SalvagePointer `json:"salvage,omitempty"`
	ProjectName string          `json:"project_name"`
	EpicName    string          `json:"epic_name"`
	Tags        []string        `json:"tags"`
	// Model is the story's OWN model override (the chain's first
	// level, design 0077 §2.4 — the stored model_ref column; empty
	// renders absent). The RESOLVED model + source ride the resolution
	// lane's read-edge decoration, never this stored field.
	Model string `json:"model,omitempty"`
	// ResolvedModel is the DERIVED read-edge render (design 0077 §2.4,
	// §7.1 — the resolution lane's): the effective chain walk
	// {model, source}, present when ANY level carries a value, absent
	// when the whole chain is empty (honest absence — the harness
	// default applies). Never stored, never denormalized (R2) —
	// re-derived at every read.
	ResolvedModel *ResolvedModel `json:"resolvedModel,omitempty"`
	// ModelStale is the DERIVED read-edge advisory (design 0077 §6):
	// the resolved ref misses the workspace's readable, TTL-cached
	// model catalog (provider removed / credential dropped). The
	// honest-unknown arms never stamp (no resolved ref, unreadable
	// catalog); never stored, never gates behavior — observability
	// only (the archived_set_stale class).
	ModelStale         bool                  `json:"model_stale,omitempty"`
	AcceptanceCriteria []AcceptanceCriterion `json:"acceptance_criteria"`
	IsBlocked          bool                  `json:"is_blocked"`
	BlockedBy          []string              `json:"blocked_by,omitempty"` // derived: non-done dependency short IDs
	// Paused is the task-level scheduling lever (#1747): blocks claim
	// candidacy, claim mints, and forward stage-writes. Never a stage —
	// the five-stage vocabulary is binding; a paused in-flight worker
	// received a HALT directive and finishes its current turn.
	Paused bool `json:"paused"`
	// The failed-state attribute overlay (#1813): a task whose worker
	// attempt failed (lease-lapse reclaim — the overlay's ONLY writer)
	// carries a VISIBLE failure marker — NEVER a stage (the five-stage
	// vocabulary is binding). An all-success attempts-cap exhaustion
	// carries NO marker (its signal: pending_origin='escalated').
	// Reset by any successful turn (in_review/done entry) and the
	// pending_input human exit.
	LastAttemptFailed bool       `json:"last_attempt_failed"`
	FailureCount      int        `json:"failure_count"`
	LastFailureAt     *time.Time `json:"last_failure_at,omitempty"`
	AssigneeSession   string     `json:"assignee_session,omitempty"`
	// AssigneeSessionDeprecated marks a read whose assignee could not be
	// resolved to the #1756 phrase (#1922): the value above is the raw
	// harness id (the design-0066 cold window — the registration seam has
	// not observed the session yet), flagged per the #1817/#1821 SSE
	// precedent. Set at the read edge ONLY; the stored row stays
	// canonical (bounce/reconciler/messenger consumers keep raw).
	AssigneeSessionDeprecated bool `json:"assignee_session_deprecated,omitempty"`
	// AssigneeBusy (derived, read-edge only — RC-C S2 badge honesty):
	// the assignee session is MID-TURN right now (the harness's
	// derived-busy truth: streaming or an in-flight tool call) AND the
	// claim's lease is live. False/absent = claimed-but-quiet — idle,
	// unobserved here, or past the lease without renewal (the busy
	// TTL: a lapsed claim never spins). Never stored: the answer is a
	// property of NOW, sampled per read (busy.go's decorate pass).
	AssigneeBusy bool `json:"assignee_busy,omitempty"`
	// AssigneeQuietSeconds / AssigneeBusySeconds (#2047, net-new
	// read-edge surface — owner decision 2026-11-15: the WIRE fields
	// are camelCase, the heartbeat-response precedent
	// leaseExpiresAt/lastProgressAt, not the row-shape snake_case):
	// seconds since the assignee's last WORKER-activity stamp (the
	// #2040 movement-allowlist index — post-#2042 its stamps are
	// worker-activity-only, so a quiet stamp is a true quiet), and —
	// while the derived-busy truth holds the row — how long that busy
	// worker has been frame-silent (mid-tool-call silence is ALIVE,
	// the 2026-10-29 ruling). nil = unknown (never observed in this
	// process / not busy). Never stored: properties of NOW, sampled
	// per read (quiet.go's decorate pass, beside the busy pass).
	AssigneeQuietSeconds *int `json:"assigneeQuietSeconds,omitempty"`
	AssigneeBusySeconds  *int `json:"assigneeBusySeconds,omitempty"`
	// AssigneeLiveState (derived, read-edge only — the 2026-12-16
	// live-vs-restored truth surface): the assignee session's
	// operational state — "live" (positive evidence a wake reaches a
	// live process), "restored" (PVC-persisted metadata, no attested
	// live process — the compute-refresh class; a wake to it must
	// resume-or-fail-LOUD, never the bare not-found), or "gone" (the
	// index row tombstoned). Absent = unknown (the ref never
	// resolved — index lag, degraded consult): unknown never labels.
	// Never stored: a property of NOW, sampled per read (live.go's
	// decorate pass, beside the busy/quiet passes).
	AssigneeLiveState string `json:"assigneeLiveState,omitempty"`
	// ImplementerSession is the #1959 bounce-consumer identity: the
	// session that moved the row to in_review — the ORIGINAL worker the
	// ruling's bounce re-dispatches. Captured at the forward exit
	// (=assignee_session at that moment), preserved through the whole
	// review lifecycle (the reviewer mint/stamp/lapse never touches
	// it), cleared on every new episode. Exposed on READ edges only
	// (owner ruling 2026-10-29 — the board card/drawer links straight
	// through to the implementer's session; during review the assignee
	// is the reviewer, so this is the row's worker identity): the
	// #1922 read-edge phrase translation resolves it exactly like
	// assignee_session. Write paths keep it internal addressing.
	ImplementerSession string `json:"implementer_session,omitempty"`
	// ImplementerSessionDeprecated: the cold-window degrade flag for
	// the field above — see AssigneeSessionDeprecated (#1922).
	ImplementerSessionDeprecated bool   `json:"implementer_session_deprecated,omitempty"`
	ClaimToken                   string `json:"claim_token,omitempty"`
	// ClaimPersona is the live claim's persona provenance (#1941 mint,
	// made durable by #1946): the configured persona name whose mint
	// holds the row. Empty on every ordinary claim (worker grant,
	// bounce re-claim, pending-input exit) and wherever the token is
	// cleared — the seam a reviewer-persona claim is distinguished
	// from a task-worker claim on.
	ClaimPersona     string     `json:"claim_persona,omitempty"`
	LeaseExpiresAt   *time.Time `json:"lease_expires_at,omitempty"`
	LastProgressAt   *time.Time `json:"last_progress_at,omitempty"`
	Attempts         int        `json:"attempts"`
	ClaimIncremented bool       `json:"claim_incremented_attempts"`
	// RequeuedAt is set while the row sits in backlog after a fail
	// verdict (or RC2's closed-unmerged re-entry) re-queued it
	// (requeue.go): dispatch picks such rows ahead of never-started
	// backlog in the same project, FIFO by this key. Cleared by the
	// next claim mint.
	RequeuedAt *time.Time `json:"requeuedAt,omitempty"`
	// ReviewRounds counts the story's fail-verdict review rounds; at
	// EngineConfig.ReviewRoundCap the story fails (needs a human)
	// instead of re-queuing. rearm resets it.
	ReviewRounds  int        `json:"reviewRounds"`
	CooldownUntil *time.Time `json:"cooldown_until,omitempty"`
	// Typed wait (claim-wait lifecycle, migration 000060): waitOn is
	// the wait TYPE — 'user' (dress on the 000050 pending_input flag;
	// byte-identical semantics) or 'event' (the new worker-anchored
	// state: pending_input stays FALSE, the platform owns resolution).
	// NET-NEW wire fields are camelCase (the #2047 read-edge precedent
	// assigneeQuietSeconds/assigneeBusySeconds — the legacy row shape
	// stays snake_case). WaitOn/WaitReason carry the STORED columns as
	// rendered by the read rule — no backfill: a pre-migration flagged
	// row (wait_on NULL) renders WaitOn='user' by COALESCE at the scan
	// edge. WaitingOnTyped is the composed prose for UIs ("PR 2083
	// merge" / "user: runtime bump scope" — the incident's "nobody can
	// see what the story needs" fix), never stored.
	WaitOn         string `json:"waitOn,omitempty"`
	WaitReason     string `json:"waitReason,omitempty"`
	WaitingOnTyped string `json:"waitingOn,omitempty"`
	// PendingInputExit (derived, informational — the pending-input
	// self-freeze usability fix, tsk-smooth-myriad-remembers): when the
	// pending_input flag is set, the row's routes are frozen except the
	// clear paths, and NONE of them was discoverable from the frozen
	// state without reading the stage machine's source (the 2026-12-16
	// live diagnosis). The read edge names them here — the setter's
	// in-place retraction and the manager-grade claim-token-less moves.
	// Empty when the flag is unset. camelCase per the #2047 net-new
	// wire-field precedent. Never stored — composed at the read edge.
	PendingInputExit string `json:"pendingInputExit,omitempty"`
	// WaitingOn (derived, informational): "concurrency_limit" when the
	// row is ready but the per-user or per-instance concurrent-claim cap
	// is saturated (#1747 round 3 — over-cap is never an error; the row
	// says why it waits); "worker_cap" (the workspace fleet cap);
	// "memory_guard" (the spawn-admission memory floor, #2265);
	// "backpressure" (the pod's pressure latch, or the debounced board
	// backpressure state's clear dwell — 2026-12-27). Empty when not
	// waiting.
	//
	// 2026-12-28: a backlog row OUTSIDE the claimable set names the
	// structural gate that excludes it instead of a cap it never reaches
	// (the caps are consulted only for a row that is claimable now):
	// "project_inactive", "project_paused", "epic_draft", "epic_paused",
	// "epic_inactive" (completed/archived), "cooldown" (the row's own
	// retry backoff), "slot_cooldown" (the project's throttle pause).
	// See taskWaitingGate (pause.go).
	WaitingOn string `json:"waiting_on,omitempty"`
	// WaitingDetail (derived, informational) carries the numbers or the
	// state behind WaitingOn, e.g. "per-user claim cap: 8 live claims
	// of cap 8 (counted across all the owner's workspaces)". Empty when
	// WaitingOn is empty or carries its own note (backpressure).
	WaitingDetail string `json:"waiting_detail,omitempty"`
	// Backpressure (derived, informational — see Project.Backpressure).
	Backpressure   string    `json:"backpressure,omitempty"`
	StageEnteredAt time.Time `json:"stage_entered_at"`
	CreatedAt      time.Time `json:"created_at"`
	UpdatedAt      time.Time `json:"updated_at"`
}

// Transition is the DB row shape for board_transitions (measured actuals —
// ruling R2: cycle time is derived from this log, never an estimate column).
type Transition struct {
	ID          int64           `json:"id"`
	TaskID      string          `json:"task_id"`
	FromStage   string          `json:"from_stage"`
	ToStage     string          `json:"to_stage"`
	EvidenceURL string          `json:"evidence_url,omitempty"`
	Actor       json.RawMessage `json:"actor"`
	At          time.Time       `json:"at"`
}

// Event is the DB row shape for board_events (idempotency + audit).
type Event struct {
	ID        string          `json:"id"`
	ProjectID string          `json:"project_id"`
	ItemKind  string          `json:"item_kind,omitempty"`
	ItemID    string          `json:"item_id,omitempty"`
	Action    string          `json:"action"`
	Actor     json.RawMessage `json:"actor"`
	Payload   json.RawMessage `json:"payload,omitempty"`
	CreatedAt time.Time       `json:"created_at"`
}

// Claim is the outcome of a successful (or escalated) claim.
type Claim struct {
	TaskID         string    `json:"task_id"`
	ShortID        string    `json:"short_id"`
	ProjectID      string    `json:"project_id"`
	EpicID         string    `json:"epic_id"`
	WorkspaceID    string    `json:"workspace_id"`          // the project's target — the spawn's destination (R9)
	ClaimToken     string    `json:"claim_token,omitempty"` // empty on escalation (grant withheld)
	Assignee       string    `json:"assignee,omitempty"`
	LeaseExpiresAt time.Time `json:"lease_expires_at,omitempty"` // zero on escalation
	// Escalated is true when the grant was withheld: the task's
	// pre-increment attempts >= N and it was staged to pending_input
	// (origin escalated) instead. The caller claims the next candidate.
	Escalated bool  `json:"escalated"`
	Task      *Task `json:"task,omitempty"`
	// VerdictChain (#1832 item 5): the task's prior review verdicts, in
	// order — the charter envelope embeds them for the next claimant
	// after a fail-bounce (iteration history, never a failure count).
	VerdictChain []Verdict `json:"verdictChain,omitempty"`
	// Salvage (S5, the DEPOSED directive): the row's recorded salvage
	// pointer, embedded in the next claim's charter after a lapsed
	// attempt was deposed (inherit, don't restart). nil = no depose has
	// recorded a handoff (the charter renders byte-identically).
	Salvage *SalvagePointer `json:"salvage,omitempty"`
	// Persona (stage-persona claim-then-spawn, owner directive
	// 2026-10-24): the configured agent persona this claim's spawned
	// session is chartered as. nil = the default worker charter
	// (byte-identical to today's spawn).
	Persona *PersonaConfig `json:"persona,omitempty"`
	// PersonaCharterInline (the 2026-12-16 wrap-up-dispatch finding):
	// the harness CANNOT carry the referenced role's agent — agentd's
	// A8 pre-validation refused the dispatch (the pi leg has no
	// named-agent registry at all, so the verdict is permanent there;
	// an opencode pod's registry can be stale until its next
	// bootstrap) — so the dispatch drops the agent key and the CHARTER
	// carries the persona's behavior inline instead: for review-lane
	// claims (in_review rows, wrapup rows) the pinned verdict-channel
	// charter (DefaultReviewerRoleSystemPrompt /
	// DefaultWrapUpReviewerRoleSystemPrompt) rides the prompt, and the
	// spawned session can actually perform the review. Never set by
	// the engine: the spawner's A8 degrade arm sets it on the degraded
	// dispatch copy only. Without it the degrade renders the
	// implementer loop on the review lane — the idle-hold defect class
	// (the session holds the reviewer claim with no verdict-channel
	// behavior; the row sits until the ladder churns it away).
	PersonaCharterInline bool `json:"personaCharterInline,omitempty"`
	// Model (design 0077 §5.1 step 1) is the claim's RESOLVED story
	// model — the chain's winner, live-checked against the workspace
	// catalog at the attach (claimModelFor). nil = byte-identical
	// dispatch (the Persona nullability discipline): no model key rides
	// the spec, the harness applies its own default — an empty chain,
	// a resolution failure, or the §6 stale fallback all land here.
	Model *ModelRef `json:"model,omitempty"`
	// ModelSource is the chain level the applied model came from
	// (story | epic | project | creator — ModelSource* consts). Empty
	// when Model is nil (the pair describes the APPLIED model only).
	ModelSource string `json:"model_source,omitempty"`
	// Stage is the stage this claim lives in (the persona resolution
	// key and the guarded spawn-stamp's stage predicate). Empty = the
	// worker-grant default (in_progress).
	Stage string `json:"stage,omitempty"`
}

// SearchFilters scopes a board search (design §4.8's search box: project
// focus, epic chips, tag filters, stage column). All fields optional; the
// query is required.
type SearchFilters struct {
	Project string // short id or UUID (project focus)
	Epic    string // short id or UUID (epic chip)
	Stage   string
	Tags    []string
}

// SearchResult is the search projection: matching task rows plus 0066-shape
// did-you-mean suggestions, populated only on zero-hit near-misses
// (suggest-only, never crossing the authorization perimeter).
type SearchResult struct {
	Results     []Task   `json:"results"`
	Suggestions []string `json:"suggestions"`
}

// HealthLease is one in-flight claim on the health panel (§4.8).
type HealthLease struct {
	TaskID          string `json:"task_id"`
	ShortID         string `json:"short_id"`
	Title           string `json:"title"`
	ProjectID       string `json:"project_id"`
	AssigneeSession string `json:"assignee_session,omitempty"`
	// AssigneeSessionDeprecated: the cold-window degrade flag — see
	// Task.AssigneeSessionDeprecated (#1922).
	AssigneeSessionDeprecated bool      `json:"assignee_session_deprecated,omitempty"`
	LeaseExpiresAt            time.Time `json:"lease_expires_at"`
}

// HealthTaskCooldown is one throttled task's cooldown (§4.4 throttle path).
type HealthTaskCooldown struct {
	TaskID        string    `json:"task_id"`
	ShortID       string    `json:"short_id"`
	ProjectID     string    `json:"project_id"`
	CooldownUntil time.Time `json:"cooldown_until"`
}

// HealthProjectCooldown is one project's worker-slot cooldown (new claims
// paused while in-flight leases run their course).
type HealthProjectCooldown struct {
	ProjectID     string    `json:"project_id"`
	ShortID       string    `json:"short_id"`
	CooldownUntil time.Time `json:"cooldown_until"`
}

// HealthReclaim is one recent lease reclaim, sourced from board_events
// (the reconciler's deterministic-id rows).
type HealthReclaim struct {
	TaskID string    `json:"task_id"`
	At     time.Time `json:"at"`
}

// HealthSlotViolation is one project where the health snapshot's slot
// accounting reads OVER the project's worker_slots (the slot-gate ruling's
// typed violation row).
type HealthSlotViolation struct {
	ProjectID   string `json:"project_id"`
	ShortID     string `json:"short_id"`
	InUse       int    `json:"in_use"`
	WorkerSlots int    `json:"worker_slots"`
}

// HealthSlotGate is the slot gate's typed board_health condition (the
// 2026-12-13 slot-gate ruling): ok:true with an empty violations list
// is the only healthy shape. in_use > worker_slots is impossible by
// construction (the gate binds at every claim-mint site, slots.go; no
// mint is exempt — the fail verdict re-queues to backlog), so a
// non-empty violations list is a LOUD regression — the accounting
// drifted from the gate — never a silent drift the panel shrugs off.
type HealthSlotGate struct {
	OK         bool                  `json:"ok"`
	Violations []HealthSlotViolation `json:"violations"`
}

// HealthProjectSlots reports per-project worker budget in use (the epic
// drawer's slots-in-use figure).
type HealthProjectSlots struct {
	ProjectID   string `json:"project_id"`
	ShortID     string `json:"short_id"`
	WorkerSlots int    `json:"worker_slots"`
	InUse       int    `json:"in_use"`
}

// HealthWait is one waiting claimed row on the health panel's `waiting`
// section (claim-wait lifecycle §2.3): per-claimed-row wait facts
// BESIDE the lease facts — the "no indication what is needed to move
// forward" fix. WaitOn renders the COALESCE read ('user' for flagged
// rows with NULL columns); Since is the declaration event's timestamp
// (wait_declared, or the pending_input_flag event for alias-entered
// user-waits), zero when no event is found.
type HealthWait struct {
	TaskID     string    `json:"task_id"`
	ShortID    string    `json:"short_id"`
	Title      string    `json:"title"`
	ProjectID  string    `json:"project_id"`
	WaitOn     string    `json:"wait_on"`
	WaitReason string    `json:"wait_reason,omitempty"`
	Since      time.Time `json:"since,omitempty"`
}

// Health is the board health snapshot (design §4.2 board_read(health) /
// §4.8's health panel): active leases + expiry, recent reclaims, task and
// project-slot cooldowns, pending_input by origin, per-project slots.
type Health struct {
	ActiveLeases         []HealthLease           `json:"active_leases"`
	TaskCooldowns        []HealthTaskCooldown    `json:"task_cooldowns"`
	ProjectCooldowns     []HealthProjectCooldown `json:"project_cooldowns"`
	PendingInputByOrigin map[string]int          `json:"pending_input_by_origin"`
	RecentReclaims       []HealthReclaim         `json:"recent_reclaims"`
	ProjectSlots         []HealthProjectSlots    `json:"project_slots"`
	// SlotGate is the typed slot-gate condition (the 2026-12-13 ruling):
	// the panel's in_use arithmetic IS the gate's arithmetic (slots.go —
	// one fragment, both consumers), so in_use <= worker_slots holds at
	// every sampled moment; a violation here is a loud, typed regression.
	SlotGate *HealthSlotGate `json:"slot_gate"`
	// AckWaits is the wrap-up recursion circuit-breaker's surface (§8):
	// every epic parked in ack-wait (wrapup_ack_pending — the human
	// holds the gate) or carrying a PARKED in-flight pointer (a
	// manager-override close, §4's fail-visible tail). A healthy
	// in-flight review rides the epic read, not this list.
	AckWaits []HealthAckWait `json:"ack_waits"`
	// Waiting is the typed-wait section (claim-wait lifecycle §2.3):
	// every waiting claimed row — user-waits (flagged) AND event-waits
	// — with its facts {short_id, wait_on, wait_reason, since}, beside
	// active_leases (the same health projection pass).
	Waiting []HealthWait `json:"waiting"`
	// DefaultModel is the workspace model health probe's line (2026-12-13
	// incident): the control-plane synthetic generation verdict for the
	// workspace default model — the spawn surface's health without
	// hand-probing. Nil (no source wired) ⇒ the line is absent, never
	// zero-valued (the EventChannel/PresenceChannel posture).
	DefaultModel *HealthDefaultModel `json:"default_model,omitempty"`
	// EventChannel is the turn-end event channel's heartbeat line
	// (#2100 design §1.3): the fold channel's age compared against
	// claims-active — the surface that makes a dead fold leg read
	// DEGRADED instead of invisible. Nil (no source wired) ⇒ the line
	// is absent, never zero-valued.
	EventChannel *HealthEventChannel `json:"event_channel,omitempty"`
	// PresenceChannel is the presence publisher's channel-heartbeat
	// line (0073 §3.2, lane 3): per-workspace channel age for every
	// workspace the health perimeter's live claims live in — the
	// #2100 lesson applied to the NEW evidence channel ("a dead
	// evidence channel must be visible on a surface a human reads").
	// A stale row reads stale here with its age and its agentd
	// instance; a claims-carrying workspace with NO row counts as
	// never_published (the feature-off shape — reported, never itself
	// a degraded verdict). Nil (no presence store wired) ⇒ the line
	// is absent, never zero-valued.
	PresenceChannel *HealthPresenceChannel `json:"presence_channel,omitempty"`
	// AskOutbox is the ask-notification outbox line (#2152): the
	// durable-notification ledger for asks raised by the perimeter's
	// workers — pending counts with ages, and the LOUD expirations
	// (undeliverable past TTL, never a silent drop). The line makes
	// the outbox's failure direction readable on the same panel a
	// human already reads. Nil (no source wired) ⇒ the line is
	// absent, never zero-valued.
	AskOutbox *HealthAskOutbox `json:"ask_outbox,omitempty"`
	// TruthPlane is the session_index feed's health line (the
	// 2026-12-19/20 storm's lesson): the workspace's newest index row's
	// age against the claims whose death/turn-evidence consults READ
	// that index. A claims-carrying workspace whose feed went silent is
	// the storm's exact precondition — the consults cannot answer, and
	// on the pre-fix mappings the silence read as death (38 false
	// record-gone verdicts in 100 minutes). The line makes the blind
	// truth plane visible on the same panel a human already reads
	// (#2100's rule applied to the plane the verdicts consume).
	// NeverRegistered (zero rows for the workspace) is reported
	// separately from stale — "the feed never registered a session" and
	// "the feed stopped" are different diagnoses. Nil (no source) ⇒ the
	// line is absent, never zero-valued.
	TruthPlane *HealthTruthPlane `json:"truth_plane,omitempty"`
	// Backpressure is the board backpressure line (pressure_state.go,
	// 2026-12-27): the DEBOUNCED pressure state of every workspace the
	// perimeter's projects target — active, since, the numbers, the
	// guard's reasons, and what is gated. Always present on both health
	// perimeters (active=false with an empty list is the healthy shape).
	Backpressure *HealthBackpressure `json:"backpressure,omitempty"`
	// Pressure is the TOP-LEVEL pressure gate headline (2027-01-02: a
	// 96% disk gate refused every claim mint for ~5h while the only
	// surface was a field inside a board_list response): is the
	// workspace pressure gate deferring claim mints right now, since
	// when, each resource's percentage, the reasons, what is gated,
	// the reopen threshold, and the top space consumers. Always present
	// on both health perimeters (active=false, deferring=false is the
	// healthy shape).
	Pressure *HealthPressure `json:"pressure,omitempty"`
	// VerdictLoops is the refused-verdict loop signal (tsk-salted-hurdle-
	// covers, verdict_refusal.go): every in_review story with >= 2
	// refused verdict transitions (applied=false) since it entered review
	// — a reviewer re-reaching a verdict the machine keeps refusing. The
	// strike exemption makes such a loop strike-free; this line keeps it
	// visible. Always present (empty is the healthy shape).
	VerdictLoops []HealthVerdictLoop `json:"verdict_loops"`
}

// HealthBackpressure is the health panel's backpressure line.
type HealthBackpressure struct {
	// Active is true when ANY perimeter workspace's state is active.
	Active bool `json:"active"`
	// Workspaces lists every perimeter workspace with something to say
	// (a live sample or a tracked episode); active rows first.
	Workspaces []BoardPressure `json:"workspaces"`
}

// HealthPressure is board_health's top-level pressure block — the
// headline of the perimeter's most relevant gated workspace (the
// longest-deferring one; every gated workspace is listed in
// DeferringWorkspaces).
type HealthPressure struct {
	// Active is the DEBOUNCED backpressure state of the headline
	// workspace (start/clear dwell over the guard).
	Active bool `json:"active"`
	// Deferring is the pressure gate's verdict: claim mints into the
	// headline workspace are being refused right now (the raw guard OR
	// the debounced state — exactly what admissionDeferred answers).
	Deferring bool `json:"deferring"`
	// Since is when the gate began deferring continuously.
	Since *time.Time `json:"since,omitempty"`
	// DeferringSeconds is the gate's continuous deferral age.
	DeferringSeconds *int64 `json:"deferring_seconds,omitempty"`
	WorkspaceID      string `json:"workspace_id,omitempty"`
	// CPUPct / MemoryPct / DiskPct are each resource's utilization
	// percentage (0..100) from the latest sample.
	CPUPct    *float64 `json:"cpu_pct,omitempty"`
	MemoryPct *float64 `json:"memory_pct,omitempty"`
	DiskPct   *float64 `json:"disk_pct,omitempty"`
	Reasons   []string `json:"reasons"`
	// Gated says what the deferring gate refuses (PressureGated).
	Gated string `json:"gated,omitempty"`
	// ReopenWhen states the reopen threshold per deferring dimension.
	ReopenWhen []string `json:"reopen_when,omitempty"`
	// TopConsumers are the top space consumers on the workspace volume
	// (bounded — PressureTopConsumersMax).
	TopConsumers        []DiskConsumer `json:"top_consumers,omitempty"`
	TopConsumersPartial bool           `json:"top_consumers_partial,omitempty"`
	// DeferringWorkspaces lists every perimeter workspace whose gate is
	// deferring (the headline is the first).
	DeferringWorkspaces []string `json:"deferring_workspaces"`
}

// HealthTruthPlane is the truth_plane health line. Degraded is true
// exactly when the workspace carries live claims AND its newest
// session_index row is older than boardTruthPlaneStaleAfter (or the
// workspace has never registered a row — the pre-registration shape).
// LastRowAgeSeconds renders the freshest row's age; a workspace with
// ZERO rows renders null + NeverRegistered=true (the honest "no
// evidence", the never-silence contract — a fabricated age is never the
// answer).
type HealthTruthPlane struct {
	// LastRowAgeSeconds is nil (JSON null) exactly when
	// NeverRegistered is true — one render contract, never set apart.
	LastRowAgeSeconds *float64 `json:"last_row_age_seconds"`
	// NeverRegistered reports the zero-row workspace: no session_index
	// row has EVER been written for it (the storm's shape — the feed
	// died before the workspace's first registration, or the transport
	// was never wired).
	NeverRegistered bool `json:"never_registered"`
	// UnknownFresh counts the workspace's presence rows published
	// UNKNOWN within the freshness window — the boot re-derivation's
	// own backlog (the 2026-12-20 storm's second lesson: a 993-session
	// boot flooded the plane with unknown while the drain crawled at
	// 4/tick, and the operator had NO indication). Zero means the drain
	// is done or was never needed; a nonzero count is the drain IN
	// PROGRESS — visible, bounded, never silent.
	UnknownFresh int `json:"unknown_fresh"`
	// Recovering is UnknownFresh > 0: the boot drain in flight — the
	// workspace-level "recovering from a fault" state the UI renders
	// (the TruthRecoveryStrip's own flag; the same count drives both).
	Recovering bool `json:"recovering"`
	// IndexedRows counts the workspace's live (non-deleted) index rows.
	IndexedRows int `json:"indexed_rows"`
	// ClaimsActive counts the workspace's live leases — the claims
	// whose consults consume this plane.
	ClaimsActive int `json:"claims_active"`
	// Degraded is exactly: ClaimsActive > 0 AND (NeverRegistered OR the
	// freshest row is older than boardTruthPlaneStaleAfter). A quiet
	// workspace with an old plane is NOT degraded (nothing consumes it).
	Degraded bool `json:"degraded"`
}

// HealthEventChannel is the event_channel health line. Degraded is
// true exactly when SOME live claim's channel is stale — no fold in
// boardEventChannelStaleAfter, or never folded (#2118 AC4: the
// claim-scoped comparison; pre-fix any session's fold anywhere cleared
// every claim's stall signal). LastFoldAgeSeconds renders the age of
// the FRESHEST claim fold; a perimeter with ZERO recorded folds —
// never folded, or folded so long ago the 8192-entry FIFO evicted the
// key — renders null + NeverFolded=true instead (#2151 D3: the
// honest "no evidence"; time.Since(zero-Time) saturates to maxDuration
// and painted the line 9.22e9 — a fabricated 292-year age is never the
// answer).
type HealthEventChannel struct {
	// LastFoldAgeSeconds is nil (JSON null) exactly when NeverFolded is
	// true — the two fields are one render contract, never set apart.
	LastFoldAgeSeconds *float64 `json:"last_fold_age_seconds"`
	// NeverFolded reports the zero-fold perimeter: no claim in it has
	// any recorded fold (the distinct state separating "no evidence"
	// from "old evidence" — the steady-state quiet board, the
	// restart-lossy first pass, and the FIFO-evicted key all answer
	// here, and the verdict layer may split on it later).
	NeverFolded  bool `json:"never_folded"`
	ClaimsActive int  `json:"claims_active"`
	Degraded     bool `json:"degraded"`
	// StaleClaims counts live claims whose channel has not folded a
	// turn-end within boardEventChannelStaleAfter, or ever (#2118
	// AC4). Degraded is exactly StaleClaims > 0.
	StaleClaims int `json:"stale_claims"`
	// ClaimsUnattributed counts live claims carrying no assignee key
	// to query the channel by (a transient mint-window shape —
	// reported, never itself a degraded verdict).
	ClaimsUnattributed int `json:"claims_unattributed"`
}

// HealthPresenceChannel is the presence_channel health line (0073
// §3.2, lane 3): the presence publisher's channel heartbeat, per
// workspace the perimeter's live claims live in. One row per
// claims-carrying workspace — the channel's AGE is the line's whole
// truth (the watchdog's freeze/escalation arms and the sweep's
// channel-down freeze all key on the same figure; this surface only
// makes it human-readable, the #2100 lesson).
type HealthPresenceChannel struct {
	// Channels carries one entry per claims-carrying workspace, its
	// channel row's age and instance when a row exists (Stale=true
	// past the channel-stale bound — the channel-down signal, the
	// same threshold every engine arm consults).
	Channels []HealthPresenceChannelWorkspace `json:"channels"`
	// Fresh / Stale / NeverPublished count the Channels entries by
	// their verdict. NeverPublished is the feature-off shape (the
	// publisher flag default OFF — a claims-carrying workspace that
	// never beat): reported, never itself a degraded verdict.
	Fresh          int `json:"fresh"`
	Stale          int `json:"stale"`
	NeverPublished int `json:"never_published"`
}

// HealthPresenceChannelWorkspace is one workspace's channel line.
type HealthPresenceChannelWorkspace struct {
	WorkspaceID string `json:"workspace_id"`
	// LastBeatAgeSeconds: now − last_beat_at. Zero when no channel
	// row exists (NeverPublished — the honest "never", the
	// event_channel line's own convention).
	LastBeatAgeSeconds float64 `json:"last_beat_age_seconds"`
	Stale              bool    `json:"stale"`
	AgentdInstance     string  `json:"agentd_instance,omitempty"`
	SessionsPublished  int     `json:"sessions_published"`
	// DownEscalatesAt is when the ChannelDownEscalation bound fires
	// (last beat + 2h, one value everywhere — red-team F6). Zero
	// value when no row exists; advisory on this surface (the
	// watchdog owns the write).
	DownEscalatesAt time.Time `json:"down_escalates_at,omitempty"`
}

// HealthAckWait is one epic awaiting the human's wrap-up ack.
type HealthAckWait struct {
	EpicID      string `json:"epic_id"`
	EpicShortID string `json:"epic_short_id"`
	ProjectID   string `json:"project_id"`
	EpicTitle   string `json:"epic_title"`
	WrapUpCount int    `json:"wrapup_count"`
	Cap         int    `json:"cap"`
	AckPending  bool   `json:"ack_pending"`
	// InFlightShortID names the wrap-up row the (parked) pointer names —
	// "" when the epic is in plain ack-wait (no pointer).
	InFlightShortID string `json:"in_flight_short_id,omitempty"`
}

// HeartbeatResult reports the nudge-response channel's decision (item 6
// amendment): a heartbeat on a row carrying no live nudge does not extend
// the lease — the PERIODIC self-report discipline is dead (liveness is
// platform-observed); only the response to a lease-nudge renews.
type HeartbeatResult struct {
	Extended       bool      `json:"extended"`
	LeaseExpiresAt time.Time `json:"lease_expires_at"`
	LastProgressAt time.Time `json:"last_progress_at"`
	// Reason explains a non-extending heartbeat: today exactly one
	// class — "no active lease nudge" (the periodic discipline is
	// dead; the arrival is still recorded for the wedge predicate).
	// Empty on every extension (a nudge response).
	Reason string `json:"reason,omitempty"`
}

// SweepResult summarizes one reconciler pass (health panel feed).
type SweepResult struct {
	Dispatched          int `json:"dispatched"`            // §4.4 sweep-backstop drive
	SessionIndexRepairs int `json:"session_index_repairs"` // #2470: the index-gap sweep (board-claimed sessions registered)
	Reclaims            int `json:"reclaims"`              // RC1
	QuietWakes          int `json:"quiet_wakes"`           // the quiet-threshold wake (the 2026-12-16 starvation leg)
	PhantomReaps        int `json:"phantom_reaps"`         // claim-ledger integrity: phantom owners reaped (phantom_reap.go)
	QuotaEvictions      int `json:"quota_evictions"`       // the worker quota's reconciliation arm (the owner's 2026-12-21 ruling — the oldest surplus evicted oldest-first until the cap holds)
	ResumeReaps         int `json:"resume_reaps"`          // the chain reconcile: stale lease holders reaped (resume_reconcile.go)
	PersonaReclaims     int `json:"persona_reclaims"`      // stage-persona claim lapses/re-arms/escalations (in_review)
	FailedSpawns        int `json:"failed_spawns"`         // #2124 failed fires minted (spawn-death scan)
	DriftDone           int `json:"drift_done"`            // RC2 merged, criteria met
	DriftReview         int `json:"drift_review"`          // RC2 merged, criteria unmet
	DriftReentry        int `json:"drift_reentry"`         // RC2 closed-unmerged → in_progress
	DepRepairs          int `json:"dep_repairs"`           // RC3 is_blocked recomputes
	PendingStaged       int `json:"pending_staged"`        // pending-input auto-stage (worker origin)
	Resumes             int `json:"resumes"`               // pending-input resolutions (lease re-armed)
	AskLoopEscalations  int `json:"ask_loop_escalations"`  // 0073 §3.3 F2: AskEpisodeCap parks (origin ask_loop — never silent, counted here too)
	UserWaitRewakes     int `json:"user_wait_rewakes"`     // the standing user-wait's manager-lane re-delivery (one per window bucket, publish truth)
	EpicCompletions     int `json:"epic_completions"`      // RC4 net
	SessionArchives     int `json:"session_archives"`      // RC6: terminal rows' sessions ARCHIVED (verb successes, not candidates examined — the census may defer; #2265 M1)
}

// DeleteResult is the delete_task/delete_epic outcome (#1747 round 3:
// cancel is eliminated — delete replaces it). Delete removes the object,
// NOT the history: every delete event embeds the final object snapshot
// (per-task on cascade), and each orphaned dependent (a task that lost
// its depends_on edge) gets its own "unblocked_by_delete" audit event —
// affected-party visibility, warning-only.
type DeleteResult struct {
	ItemKind string `json:"item_kind"`
	ID       string `json:"id"`
	ShortID  string `json:"short_id"`
	// CascadeTasks: epic deletes list every removed task's short id
	// (each carries its own snapshot event).
	CascadeTasks []string `json:"cascade_tasks,omitempty"`
	// OrphanedDependents: dependents that lost an edge to the deleted
	// row(s) — surfaced so the deleter sees who was affected. NO
	// auto-reconnect ever (#1747 6261560142): A→B→C, delete B ⇒ C
	// becomes ready, no A→C is created — the deleter re-adds edges
	// explicitly, or passes reconnect=true.
	OrphanedDependents []string `json:"orphaned_dependents,omitempty"`
	// Reconnected: with reconnect=true, the inherited edges
	// ("orphan→upstream" short-id pairs) — deduplicated, cycle-guarded.
	Reconnected []string `json:"reconnected,omitempty"`
}

// PlanTaskInput is one node of an import_plan payload; DependsOn names
// OTHER KEYS in the same payload (the graph is self-contained in v1).
type PlanTaskInput struct {
	Key                string                `json:"key"`
	Title              string                `json:"title"`
	Description        string                `json:"description"`
	Tags               []string              `json:"tags"`
	AcceptanceCriteria []AcceptanceCriterion `json:"acceptanceCriteria"`
	DependsOn          []string              `json:"dependsOn"`
}

// PlanEpicSpec is the unified plan document's new-epic arm (design
// 0070 §1a): the epic definition an import CREATES — the structured
// spelling of the legacy epicTitle/outcome/tags triple the REST/external
// surfaces keep using.
type PlanEpicSpec struct {
	Title   string   `json:"title"`
	Outcome string   `json:"outcome,omitempty"`
	Tags    []string `json:"tags,omitempty"`
}

// PlanInput is the import_plan payload: ONE epic arm — a new epic (the
// Epic object, or the legacy EpicTitle spelling) OR an existing epic
// (EpicID, §3's attach mode) — plus 1..N tasks + edges, materialized
// atomically (all-or-nothing) or validated dry-run (#1747: the user's
// plan-approval moment). Exactly one epic arm per payload (both/neither
// is a 400 at the arm resolver, never a silent pick).
type PlanInput struct {
	Epic      *PlanEpicSpec   `json:"epic,omitempty"`
	EpicID    string          `json:"epicId,omitempty"`
	EpicTitle string          `json:"epicTitle,omitempty"`
	Outcome   string          `json:"outcome,omitempty"`
	Tags      []string        `json:"tags,omitempty"`
	Tasks     []PlanTaskInput `json:"tasks"`
}

// PlanGraph is the rendered graph (dry-run validate mode).
type PlanGraph struct {
	Nodes []PlanNode `json:"nodes"`
	Edges []PlanEdge `json:"edges"` // from → to ("from depends on to")
}

// PlanNode is one node of the rendered graph (the plan render's shape).
type PlanNode struct {
	Key   string `json:"key"`
	Title string `json:"title"`
}

// PlanEdge is one rendered edge: from depends on to.
type PlanEdge struct {
	From string `json:"from"` // the dependent (source) task's key
	To   string `json:"to"`   // the prerequisite's key
}

// PlanValidation is the dry-run render: graph + warnings + the initial
// ready set (deps satisfied, claimable once activated), BEFORE any
// write — the plan-approval moment.
type PlanValidation struct {
	Valid           bool      `json:"valid"`
	Error           string    `json:"error,omitempty"`
	Graph           PlanGraph `json:"graph"`
	Warnings        []string  `json:"warnings"`
	InitialReadySet []string  `json:"initial_ready_set"` // task keys, plan order
}

// ImportResult is the import_plan outcome (write or dry-run).
type ImportResult struct {
	DryRun      bool            `json:"dry_run"`
	Plan        *PlanValidation `json:"plan,omitempty"` // dry-run render
	ProjectID   string          `json:"project_id"`
	EpicID      string          `json:"epic_id,omitempty"`
	EpicShortID string          `json:"epic_short_id,omitempty"`
	// TaskKeys maps each payload key to its minted short id (write mode).
	TaskKeys map[string]string `json:"task_keys,omitempty"`
	// InitialReadySet mirrors PlanValidation.InitialReadySet with minted
	// short ids (write mode).
	InitialReadySet []string `json:"initial_ready_set,omitempty"`
	Warnings        []string `json:"warnings"`
}

// PressureSample is one workspace-pod resource-pressure report (#1747
// round 3: natural backpressure — the pod's agentd reports CPU/memory/
// disk over the seam; static thresholds + hysteresis live reporter-side).
type PressureSample struct {
	CPU      bool    `json:"cpu"`
	Memory   bool    `json:"memory"`
	Disk     bool    `json:"disk"`
	CPURate  float64 `json:"cpu_rate"`
	MemRate  float64 `json:"mem_rate"`
	DiskRate float64 `json:"disk_rate"`
	// SpawnDefer is the memory guard's admission verdict (#2265 M3,
	// design 0076 §5.2): reporter-computed with hysteresis — true while
	// the pod's AVAILABLE memory is below the spawn-admission floor
	// (min(15% × limit, 8 GiB)) and until it recovers past
	// floor + 25% × limit. The claim-path consult defers mints while
	// set (the row stays backlog; the drive retries — never a
	// rejection, never an attempt burn). False/absent = admission open
	// (silence heals: no sample, no gate).
	SpawnDefer bool `json:"spawn_defer,omitempty"`
	// MemAvailBytes / MemLimitBytes / MemFloorBytes are the raw numbers
	// the deferral's Warn line and the reads' waiting note render (the
	// guard logs its decision — never silent).
	//
	// 2026-12-27: MemAvailBytes counts reclaimable page cache (the
	// cgroup's inactive_file + active_file — MemReclaimableBytes is that
	// credit) as available; shmem/tmpfs and kernel memory stay used
	// (cmd/workspace-agentd/board_pressure.go boardMemoryAvailable).
	MemAvailBytes       uint64 `json:"mem_avail_bytes,omitempty"`
	MemLimitBytes       uint64 `json:"mem_limit_bytes,omitempty"`
	MemFloorBytes       uint64 `json:"mem_floor_bytes,omitempty"`
	MemReclaimableBytes uint64 `json:"mem_reclaimable_bytes,omitempty"`
	// MemReopenBytes is the latched guard's hysteresis release mark
	// (floor + 25% × limit, reporter-computed — the one place the band
	// lives): a deferral whose available is ABOVE the floor is the
	// recovering band, and the reason text names this mark. Zero on
	// pre-2026-12-27 reporters (the text then names the band without
	// a number — never a fabricated one).
	MemReopenBytes uint64 `json:"mem_reopen_bytes,omitempty"`
	// MemSourceUnavailable is the reporter's FAIL-LOUD state (2026-12-28
	// sidecar cgroup fix): agentd could not read the workspace's memory
	// (sidecar: the supervisor's control socket did not answer cgroup
	// metrics; single-container: no cgroup v2 and no /proc/meminfo). The
	// engine treats it CONSERVATIVELY — admission defers exactly as below
	// the floor (sampleAdmissionVerdict), never "no pressure": a blind
	// reporter must not admit unbounded spawns (the TLA+ model's
	// NoMintWhileMemoryBlind; NEG_BlindSourceAdmits). The reporter also
	// sets SpawnDefer, so an engine predating the field defers too.
	MemSourceUnavailable bool `json:"mem_source_unavailable,omitempty"`
	// MemSource / MemSourceReason name the reporter's memory source
	// (local_cgroup | control_socket) and, while unavailable, why.
	MemSource       string `json:"mem_source,omitempty"`
	MemSourceReason string `json:"mem_source_reason,omitempty"`
	// CPUReopenBelow / MemReopenBelow / DiskReopenBelow are the
	// reporter's hysteresis EXIT marks (fractions 0..1): a latched
	// dimension clears only below its mark. They ride the sample so the
	// engine's pressure notice can state the reopen threshold instead of
	// guessing it (2027-01-02: "say what to do"). Zero on older
	// reporters — the notice then names the band without a number.
	CPUReopenBelow  float64 `json:"cpu_reopen_below,omitempty"`
	MemReopenBelow  float64 `json:"mem_reopen_below,omitempty"`
	DiskReopenBelow float64 `json:"disk_reopen_below,omitempty"`
	// DiskTopConsumers are the largest entries directly under /workspace
	// and /tmp ON THE WORKSPACE VOLUME (agentd measures them only while
	// disk usage is at/above the disk exit mark, cached, with an entry
	// and time budget — disk_consumers.go). Bounded reporter-side AND
	// clamped engine-side (PressureTopConsumersMax). DiskTopPartial says
	// the walk hit its budget (the sizes are lower bounds); DiskTopAt is
	// when the measurement finished.
	DiskTopConsumers []DiskConsumer `json:"disk_top_consumers,omitempty"`
	DiskTopPartial   bool           `json:"disk_top_partial,omitempty"`
	DiskTopAt        *time.Time     `json:"disk_top_at,omitempty"`
	At               time.Time      `json:"at"`
}

// DiskConsumer is one top space consumer on the workspace volume (a
// path directly under /workspace or /tmp, and its allocated bytes).
type DiskConsumer struct {
	Path  string `json:"path"`
	Bytes uint64 `json:"bytes"`
}

// MemoryBlind reports the fail-loud state (the reporter cannot see the
// workspace's memory) — a deferral, never an open guard.
func (p PressureSample) MemoryBlind() bool { return p.MemSourceUnavailable }

// MemoryDeferred is the memory guard's admission verdict: below the
// floor (SpawnDefer) OR blind (MemSourceUnavailable).
func (p PressureSample) MemoryDeferred() bool { return p.SpawnDefer || p.MemSourceUnavailable }

// Pressured reports whether the sample trips any dimension.
func (p PressureSample) Pressured() bool { return p.CPU || p.Memory || p.Disk }

// Summary renders the informational note ("disk 92%") — the surfaced
// form on project/epic/task reads.
func (p PressureSample) Summary() string {
	var parts []string
	if p.CPU {
		parts = append(parts, fmt.Sprintf("cpu %.0f%%", p.CPURate*100))
	}
	if p.Memory {
		parts = append(parts, fmt.Sprintf("memory %.0f%%", p.MemRate*100))
	}
	if p.Disk {
		parts = append(parts, fmt.Sprintf("disk %.0f%%", p.DiskRate*100))
	}
	if len(parts) == 0 {
		return ""
	}
	return "backpressure: " + strings.Join(parts, ", ")
}

// SpawnAdmissionReason renders the memory guard's deferral reason with
// the raw numbers (the Warn line at the mint site and the reads'
// waiting_on=memory_guard note share it — the guard's decision is
// always observable, never silent).
//
// TRUTHFUL IN BOTH LATCH STATES (2026-12-27, the orchestrator's 07:45
// finding): the guard defers in two distinct bands — BELOW the floor
// (the latch's entry), and RECOVERING (available is back above the
// floor but has not yet crossed the hysteresis release mark, floor +
// 25% × limit). The pre-fix text said "below the floor" in both, so a
// pod holding six stories at "available 4.5 GiB below the floor
// 2.4 GiB" read as a contradiction for 17 minutes. The recovering band
// now names the mark admission reopens above.
func (p PressureSample) SpawnAdmissionReason() string {
	if p.MemSourceUnavailable {
		src := p.MemSource
		if src == "" {
			src = "unknown source"
		}
		r := "memory guard: memory source unavailable (" + src
		if p.MemSourceReason != "" {
			r += ": " + p.MemSourceReason
		}
		return r + ") — admission deferred conservatively until the reporter can read the workspace's memory (a blind reporter is never read as no pressure)"
	}
	if !p.SpawnDefer {
		return ""
	}
	if p.MemAvailBytes < p.MemFloorBytes || p.MemFloorBytes == 0 {
		return fmt.Sprintf("memory guard: available %s below the spawn-admission floor %s (limit %s)",
			humanBytes(p.MemAvailBytes), humanBytes(p.MemFloorBytes), humanBytes(p.MemLimitBytes))
	}
	if p.MemReopenBytes > 0 {
		return fmt.Sprintf("memory guard: recovering — available %s, admission reopens above %s (floor %s + 25%% of limit %s; hysteresis)",
			humanBytes(p.MemAvailBytes), humanBytes(p.MemReopenBytes), humanBytes(p.MemFloorBytes), humanBytes(p.MemLimitBytes))
	}
	return fmt.Sprintf("memory guard: recovering — available %s is above the spawn-admission floor %s; admission reopens once it clears the hysteresis band (floor + 25%% of limit %s)",
		humanBytes(p.MemAvailBytes), humanBytes(p.MemFloorBytes), humanBytes(p.MemLimitBytes))
}

// SpawnRecovering reports the guard's recovering band: deferring while
// available is already at/above the floor (the hysteresis hold).
func (p PressureSample) SpawnRecovering() bool {
	return p.SpawnDefer && !p.MemSourceUnavailable && p.MemFloorBytes > 0 && p.MemAvailBytes >= p.MemFloorBytes
}

// humanBytes renders a byte count at GiB/MiB/KiB scale for the guard's
// reason strings (8 GiB reads better than 8589934592).
func humanBytes(b uint64) string {
	switch {
	case b >= 1<<30:
		return fmt.Sprintf("%.1f GiB", float64(b)/(1<<30))
	case b >= 1<<20:
		return fmt.Sprintf("%.1f MiB", float64(b)/(1<<20))
	default:
		return fmt.Sprintf("%d KiB", b>>10)
	}
}

// AskOutboxFacts is the app-side source's answer for ONE workspace:
// the ask-notification outbox's counts (#2152). The board package is
// import-clean of api/internal (the store lives there), so the source
// closure adapts the store's stats onto this board-local shape.
type AskOutboxFacts struct {
	// Pending is the count of non-terminal notification records (asks
	// awaiting the human).
	Pending int
	// Oldest is the mint time of the oldest pending record (zero =
	// none pending — renders honest-null, never a fabricated age).
	Oldest time.Time
	// Expired / LoudExpired count TTL expirations inside the record
	// retention window; LoudExpired are the undeliverable class (the
	// escalation events — never a silent drop).
	Expired     int
	LoudExpired int
}

// HealthAskOutbox is the ask_outbox health line (#2152): the
// notification ledger's failure direction made readable. One row per
// workspace the perimeter's live claims live in; Degraded is true
// exactly when some row carries loud expirations — the undelivered
// asks that already escalated. Nil source ⇒ the line is absent
// (back-compat for every existing health consumer).
type HealthAskOutbox struct {
	Workspaces []HealthAskOutboxWorkspace `json:"workspaces"`
	// Pending is the total across rows.
	Pending int `json:"pending"`
	// LoudExpired is the total undeliverable-past-TTL count; nonzero
	// implies Degraded.
	LoudExpired int  `json:"loud_expired"`
	Degraded    bool `json:"degraded"`
}

// HealthAskOutboxWorkspace is one workspace's outbox row.
type HealthAskOutboxWorkspace struct {
	WorkspaceID string `json:"workspace_id"`
	Pending     int    `json:"pending"`
	// OldestAgeSeconds is nil (JSON null) exactly when no record is
	// pending — the event_channel line's honest-null convention.
	OldestAgeSeconds *float64 `json:"oldest_age_seconds"`
	Expired          int      `json:"expired"`
	LoudExpired      int      `json:"loud_expired"`
}

// Worker directives (#1747 pause-must-pause): the engine→session
// messages delivered over the existing orchestrator↔worker message
// machinery at the pause/resume levers. They land at the current turn's
// boundary — a halt finishes the thought, then stops; it is NOT an
// abort (delete still uses the abort seam).
const (
	DirectiveHalt    = "halt"
	DirectiveResume  = "resume"
	DirectiveDeposed = "deposed"
)

// SalvagePointer is the DEPOSED directive's row-side record (S5, the
// 2026-10-30 incident remediation): what the deposed attempt had
// pushed when its claim lapsed — the branch, the PR, the last known
// head and state — so the NEXT claim's charter embeds a handoff
// (inherit, don't restart) instead of forcing every worker to re-derive
// the lane state from transcripts (the incident cost: 4 worker
// sessions, 3 claims, one worker re-doing pushed work).
//
// LATEST-ONLY on the row (the nudge_id house pattern): each depose
// overwrites the pointer with what was known at that deposition; the
// full trail is the 'depose' audit events. The charter renders it as a
// handoff to VERIFY — a starting point, never a substitute for the
// inheriting worker's own verification.
type SalvagePointer struct {
	// Branch is the pushed branch name (e.g. feat/sprint-board-rename).
	Branch string `json:"branch,omitempty"`
	// PR is the open pull request's number or URL.
	PR string `json:"pr,omitempty"`
	// Head is the last known commit SHA on that branch.
	Head string `json:"head,omitempty"`
	// State is the free-text last-known-state: what was done, what
	// gates ran, what remains (the incident's hand-written note).
	State string `json:"state,omitempty"`
	// Note is the orchestrator's guidance to the inheriting worker.
	Note string `json:"note,omitempty"`
}

// Empty reports whether the pointer carries no capture at all (an
// all-empty depose is GuardInput — the audit event must record
// SOMETHING for the handoff to exist).
func (p SalvagePointer) Empty() bool {
	return p.Branch == "" && p.PR == "" && p.Head == "" && p.State == "" && p.Note == ""
}
