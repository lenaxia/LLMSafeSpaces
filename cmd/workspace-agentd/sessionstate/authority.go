// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

// Package sessionstate is the pod-local session state authority (design
// 0055, Epic 69 US-69.2): a module-sealed subsystem that owns seq
// assignment (I1), the store-reseeded projection (I3/I4), the stamped
// snapshot + ordered event fanout (I2), the durable seq cursor on the
// platform/ PVC subPath (I9 prep), and the authenticated ABI surface
// (I8). It is dialect-free machinery: the harness event parser and store
// reader are injected seams (US-69.3 grows the opencode implementations).
//
// Sealing rules (enforced by TestModuleSealDependencies): no imports of
// agentd supervision or any cmd/ package; callers reach the authority only
// through this package's exported API.
package sessionstate

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"

	abiv1 "github.com/lenaxia/llmsafespaces/pkg/abi/v1"
	"go.uber.org/zap"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// ErrNoStore is returned by Reseed when no store reader is wired: the
// projection cannot be rebuilt from truth, so reseed fails loudly instead
// of silently trusting the (possibly stale) in-memory state.
var ErrNoStore = errors.New("sessionstate: no store reader wired")

// ReseedReason classifies why a projection reseed ran.
type ReseedReason int

const (
	ReseedReasonBoot ReseedReason = iota
	ReseedReasonGenerationChange
	// ReseedReasonStallWake (US-69.12): the stall watchdog reseeded
	// because an admitted row crossed the promotion deadline — the
	// store refresh is the wake (events completing the turn promote or
	// turn-end the row; a still-missing promotion escalates via the
	// stalled-entries/wake-failure alerts).
	ReseedReasonStallWake
)

func (r ReseedReason) proto() abiv1.ReseedReason {
	if r == ReseedReasonGenerationChange {
		return abiv1.ReseedReason_RESEED_REASON_GENERATION_CHANGE
	}
	return abiv1.ReseedReason_RESEED_REASON_BOOT
}

// OrphanSweepReason is the synthetic terminal-state error folded onto
// in-flight tool parts orphaned by a harness restart (#1342 S12
// backstop): the part never received terminal state because the process
// died mid-turn; the restored projection reports it aborted so the UI
// renders honestly and the agent's next turn sees the tool died. The
// value equals the contract constant session.ToolAbortReasonHarnessRestart
// (the adapter's transcript repair closes already-orphaned parts with the
// same reason) — the equality is pinned by TestOrphanSweepReasonMatches-
// ContractConstant so the two repair sites never fork. The constant is
// duplicated rather than imported: the module seal (seal_test.go) admits
// only the ABI schema into this package.
const OrphanSweepReason = "harness restart"

// EventParser translates one raw harness SSE payload into a contract
// event. ok=false means the payload carries nothing projectable (dropped,
// counted); err signals a decode failure of a payload that CLAIMED to be
// projectable (wire drift — logged, never fatal). Implementations must be
// safe for concurrent use.
type EventParser interface {
	Parse(raw []byte) (evt *abiv1.Event, ok bool, err error)
}

// StoreReader snapshots the harness store's session truth — the reseed
// source (I3/I4) and the reconcile pass's evidence (#1311). Implementations
// must respect ctx deadlines; a hung store must surface as ctx error, never
// block forever. MessagePresence answers which of the given message IDs the
// store currently holds; an error means NO evidence (the caller must treat
// the session's rows as unverifiable this pass — never as absent).
type StoreReader interface {
	SessionStates(ctx context.Context) (map[string]SessionSeed, error)
	MessagePresence(ctx context.Context, sessionID string, messageIDs []string) (map[string]bool, error)
	// PendingInputs is the lease diff's truth source (#1310 slice B):
	// the harness live ask registries, keyed by session. STRICT failure
	// semantics — unlike SessionStates (whose reseed tolerates
	// endpoint-absence-as-empty), any fetch that is not a clean read
	// returns an error and the caller MUST treat the pending set as
	// indeterminate (skip the diff), never as empty.
	PendingInputs(ctx context.Context) (map[string][]*abiv1.InputRequest, error)
}

// RateLimitConfig bounds per-session mutating-op rates (I8).
type RateLimitConfig struct {
	Burst        int
	RefillPerSec float64
}

const (
	defaultBurst        = 20
	defaultRefillPerSec = 5
)

// Config wires the authority. PlatformDir holds the durable seq cursor
// (platform/ PVC subPath in production; any dir in tests).
type Config struct {
	PlatformDir string
	Parser      EventParser
	Store       StoreReader
	Passwords   []string
	RateLimit   RateLimitConfig
	Logger      *zap.Logger
	// IDTranslator (#1817/#1821 piece 1): maps a harness session id to
	// the platform PHRASE at the EMISSION surface (contract-stream
	// frames), mirroring the API's user-broker translation. Nil or a ""
	// return passes the harness id through — the heal-window behavior
	// of an un-refreshed emitter; consumers must not require the phrase.
	// The internal state machine stays keyed by the harness id.
	IDTranslator func(harnessID string) string
	// ABIVersion is reported in the capability report snapshot frame.
	ABIVersion string
	// Capabilities, when set, is the capability report served on the
	// snapshot frame (provenance, supported actions, supported part
	// kinds). Built by the wiring layer from boot-time facts (0053 pins,
	// versions, D3 part limits) — the report is STATIC per boot so the
	// hot path never touches the harness (M3.1).
	Capabilities *abiv1.CapabilityReport
	// Admitter (US-69.7) is the delivery-admission seam; nil DISABLES
	// the ledger (Deliver returns NotSupported) — the authority owns
	// nothing dialect-specific.
	Admitter Admitter
	// AdmitterTimeout bounds one synchronous V1 admission (#1313: the
	// response IS the LLM turn, 30-120s). Zero ⇒ the 3-minute default
	// WIDENED by the admitter's provider-429 retry wait reserve
	// (Admission429Budgeter — the instructed wait is part of the same
	// admission's contract). Injectable so the #1315 incident repro can
	// drive the hung-turn window without wall-clock waits; an explicit
	// value is used verbatim (the operator owns the whole window).
	AdmitterTimeout time.Duration
	// RegisterDeliverySession (F3, the 2026-12-19 rev-2 real-LLM
	// verification) registers one delivery-addressed session in the
	// projection's session set. The projection's set is built from the
	// store reseed (the FILE scan — pi's dir IS the store) and the event
	// fold (the pump's subscriptions — file-scan discovered): a
	// BRIDGE-MINTED session (harness-internal ids admitted by Deliver)
	// has no transcript file until its first prompt, so neither source
	// ever admits it — GetSnapshot answered not_found for the session's
	// whole life, the subscribe-time snapshots carried no row for it
	// (the ABI Events stream rendered snapshot-only), and the fold had
	// nothing for the turn's busy deltas to land on. The Deliver path
	// (the ack AND the boot-replay re-drive) calls this at delivery
	// time: the snapshot answers from the ack onward, and the turn's
	// busy deltas fold onto the registered record. The registration is
	// SILENT (no seq, no frame — the record carries no harness-attested
	// truth; UNKNOWN is the honest no-evidence shape and the first
	// harness event folds over it) and idempotent. Nil (degraded/test
	// constructions) skips — the pre-fix discovery-cadence shape, never
	// worse. A registration landing inside the reseed's rebuild window
	// is lost (the reseed's map rebuild wins) — the next delivery or
	// harness event re-arms it (the same heal window the emission
	// translator's on-miss pull runs).
	RegisterDeliverySession func(sessionID string)
	// AnswerTimeout (#1396) bounds one ANSWER_QUESTION forward. The
	// forward targets the harness ask registry and completes in
	// milliseconds (53-307ms measured); zero ⇒ answerForwardBudget (5s).
	// Injectable so the budget leg tests expire it without wall-clock
	// waits (the AdmitterTimeout precedent).
	AnswerTimeout time.Duration
	// Actor (US-69.9) is the typed-actions seam; nil DISABLES the Act op
	// (NotSupported) — the wiring layer injects the opencode executor.
	Actor Actor
	// Wake (US-69.12) is the stall-recovery seam: agentd's best-effort
	// nudge when an admitted row crosses the promotion deadline
	// (checkStalls fires it once per row). Nil = no-op wake (stalls
	// still surface via metrics/alerts; wake failures count only when a
	// wake exists).
	Wake func(ctx context.Context, sessionID string) error
	// FastCursor disables per-event fsync (scenario harnesses replaying
	// event BURSTS; durability is covered by the fault-injection suite).
	FastCursor bool
	// ReplayRingFrames caps the retained-frame replay ring (design
	// 0069) by count. Zero ⇒ defaultReplayFrames (1024).
	ReplayRingFrames int
	// ReplayRingBytes caps the ring by serialized byte size (frames can
	// be large — see the 16 MB SSE line-buffer precedent). Zero ⇒
	// defaultReplayBytes (16 MiB). The newest frame is always retained
	// even when it alone exceeds the budget.
	ReplayRingBytes int
	// BoardTurnEndProbe (#2061/#2064 story 1) is the board seam
	// consulted at a harness-attested turn end: it answers whether the
	// session is a board CLAIM-HOLDER (spawner-minted assignee — user
	// chats never are) and whether an advance-class board write
	// (record_progress | stage move | verdict) occurred inside the turn
	// window that opened at turnStart. Nil ⇒ the feature is unwired
	// (degraded pod / seam absent): no event, sweep semantics (epic R5).
	// The probe runs under the authority lock at turn transitions: it
	// must be cheap, in-process, and never block (the #1722
	// publication discipline); a panic is contained and counted, never
	// thrown into the harness turn (R4).
	BoardTurnEndProbe func(sessionID string, turnStart time.Time) BoardTurnEndFacts
	// BoardTurnEndUngated (#2100 transport v2, lease-evidence-core
	// design §2.1): emit EVENT_TYPE_BOARD_TURN_END for EVERY
	// harness-attested busy→idle transition — the claim-holder consult
	// above is DELETED under this flag (the registry gate the #2100-A
	// incident proved EROFS-dead), `advanced` is emitted false always
	// (the verdict derives store-side at the consumer), and the payload
	// carries the turn window's absolute start. The API consumer's
	// assignee-match is the claim filter: a user chat's turn-end
	// matches no claim and is inert. Default false = the v1 path
	// verbatim.
	BoardTurnEndUngated bool
	// GenerationBreaker is the empty-turn circuit breaker's observation
	// hook (2026-12-13 provider-exhaustion incident): called at the
	// harness-attested busy→idle transition with the turn's parts count
	// (0 = the incident's zero-part turn) and the turn's last observed
	// provider error VERBATIM ("" when none). Nil = unwired — no
	// streaks tracked, the incident's blind spot unchanged.
	GenerationBreaker func(sessionID string, turnParts int, lastError string)
	// InterruptLockWait bounds how long a conditional stop waits for the
	// session admission lock (TurnLifecycle W1). Zero = 3s.
	InterruptLockWait time.Duration
	// AskToolFinished (design 0081 §3C) is agentd's own evidence for a
	// durable ask the harness registry no longer holds: whether the
	// harness store shows the asking tool part FINISHED (answered — its
	// resolution event was missed) rather than lost to a restart. Nil =
	// no evidence: every lost ask is re-surfaced (fail toward re-showing).
	AskToolFinished func(ctx context.Context, sessionID string, tool *abiv1.ToolRef) (bool, error)
	// AnswerResumer (design 0081 §3C) delivers a RECOVERED ask's answer as
	// one idempotent resume prompt (resumeID dedupes a re-drive). Nil =
	// recovered asks are still re-surfaced but answering them is refused
	// (NotSupported) rather than silently dropped.
	AnswerResumer func(ctx context.Context, sessionID, resumeID, text string) error
	// LostAskConfirmSweeps / LostAskConfirmSpan / LostAskRegistrationGrace
	// bound the lost-input reaper (TurnLifecycle.tla A3; 221's tail-part-
	// age check): a durable ask is reaped only after it was absent from
	// the live registry on N consecutive gathers spanning at least the
	// span, AND it was first asked at least the grace ago — so an ask
	// still registering (the cut→observe window) is never reaped,
	// independent of sweep timing. Zero = defaults (2, 10s, 30s).
	LostAskConfirmSweeps     int
	LostAskConfirmSpan       time.Duration
	LostAskRegistrationGrace time.Duration
	// BoardWorkers (#2127) scopes the permission-ask deny bound: it
	// reports whether a session was spawned as a board worker (the
	// spawner-minted registry — user chats never are). Nil ⇒ the deny
	// bound is UNWIRED (degraded pod: today's behavior verbatim, no
	// invented worker identity). Consulted OUTSIDE the authority lock
	// (the #2100 registry hydrates from the shared file on mtime
	// movement — the probe's never-block discipline).
	BoardWorkers func(sessionID string) bool
	// PermissionAskBound (#2127) bounds how long an unanswered
	// PERMISSION ask on a board-worker session may suspend the turn:
	// past the bound the reconcile pass resolves it DENIED (reply
	// "reject" through the answer forward) so the turn proceeds — the
	// worker sees the denial and declares its user-wait, reports, and
	// ends the turn instead of parking mid-turn forever. #2191: New is
	// the knob's SINGLE resolution site — an explicit positive value
	// wins verbatim (the pins' injection seam); an unset or non-positive
	// field resolves the env knob
	// LLMSAFESPACES_PERMISSION_ASK_DENY_BOUND (seconds), whose
	// unset/malformed/non-positive shapes fall to
	// PermissionAskBoundDefault (10m). The bound is permission-scoped
	// by design: questions are the explicit ask-the-user surface with
	// their own lifecycle, and USER chat sessions are exempt through
	// BoardWorkers (the inbox re-presentation owns that class — a human
	// may take hours).
	PermissionAskBound time.Duration
	// --- Design 0073 lane 1: the presence publisher (§3) ------------------
	//
	// The ground-truth publisher behind
	// LLMSAFESPACES_BOARD_PRESENCE_PUBLISHER (default off — the wiring
	// layer resolves the flag and injects the sink; a nil PresenceSink
	// leaves the whole lane inert: no loop, no publications, the
	// flag-off shape byte-identical).
	//
	// PresenceSink is the store transport (the platform publication
	// endpoint — the wiring layer's implementation). Nil = unwired.
	PresenceSink PresenceSink
	// PresenceHarness names the publishing fold's authority class
	// (§3.4): "opencode" rows carry R3/R4 authority; "pi" rows are
	// diagnostic-class (the pi leg's wiring sets it). Empty = "opencode".
	PresenceHarness string
	// PresenceTick is the publisher loop's base cadence:
	// state-transition flushes (O(transitions)) + the forced-settle and
	// re-derivation passes. Zero = 15s (the watchdog's rhythm; NEVER
	// per-message — the #1906 coalescing ruling).
	PresenceTick time.Duration
	// PresenceRederiveBatch overrides the boot re-derivation's per-tick
	// batch (the drain rate's knob — the default is the
	// presenceRederiveBatch constant, 128 with the 8 parallel walkers).
	// The pins drive it small: the drain ORDER is only observable when
	// the batch is smaller than the backlog (the live-first lane's
	// born-red geometry). Zero = the constant.
	PresenceRederiveBatch int
	// PresenceRepublish is the non-idle re-publish period (§3.3): every
	// mid_turn/suspended_ask/unknown row re-publishes at this cadence —
	// the re-publish IS the loop's attestation (red-team F5). Zero = 60s.
	PresenceRepublish time.Duration
	// PresenceChannelEvery is the per-workspace channel heartbeat period
	// (the publisher's own liveness proof, §3.2). Zero = 30s.
	PresenceChannelEvery time.Duration
	// FrameSilenceBound (§3.3 F5) bounds the forced-settle: a mid_turn
	// row with no observed frames past this bound AND no tool in flight
	// is cross-checked against the harness authority (the store's live
	// registry) — the authority says idle/dead = settle/reap; busy = the
	// cell stands (frame silence ALONE never settles — a quiet build is
	// mid-turn truth). Zero = 10m.
	FrameSilenceBound time.Duration
	// AskEpisodeCap (§3.3 F2) is the ask-resolution cycle budget: cycles
	// are counted per session (one board worker per claim, R9 —
	// per-session IS per-claim-epoch) and published in the row's
	// ask_episodes; the engine's pendingCoupling escalates origin
	// ask_loop at the cap instead of re-arming. Zero = 3.
	AskEpisodeCap int
	// InFlightStallBound / BlockedStarvationBound (#2761) are the
	// in-flight watchdog's bounds (inflight_watchdog.go). An explicit
	// positive value wins; unset resolves the env knobs
	// LLMSAFESPACES_INFLIGHT_STALL_BOUND /
	// LLMSAFESPACES_BLOCKED_STARVATION_BOUND (seconds), else 10m each.
	InFlightStallBound     time.Duration
	BlockedStarvationBound time.Duration
}

// BoardTurnEndFacts is the board seam's verdict for one observed turn
// end. The authority contributes the turn facts (epoch ordinal, turn
// duration) and publishes EVENT_TYPE_BOARD_TURN_END; the event is
// management-class under #2042 — it carries due-marking signal for the
// board consumer and ZERO liveness/renewal authority.
type BoardTurnEndFacts struct {
	// ClaimHolder reports whether the session was spawned as a board
	// worker (the spawner-minted assignee registry). false ⇒ no event.
	ClaimHolder bool
	// Advanced reports whether an advance-class board write occurred
	// inside the turn window — the narrow set (record_progress | stage
	// move | verdict), deliberately excluding presence reads and
	// heartbeats (the keystone lesson).
	Advanced bool
}

// StateSnapshot is an atomically-stamped view of the projection (I1: the
// state is exactly the fold of events 1..Seq).
type StateSnapshot struct {
	Seq      uint64
	Sessions map[string]*SessionView
}

type subscriber struct {
	ch     chan *abiv1.StreamFrame
	cancel context.CancelFunc
}

// Authority is the module-sealed session state authority. All mutable
// state lives under mu: seq assignment, the projection, and fanout
// registration share one lock so the stamp is atomic by construction.
type Authority struct {
	cfg    Config
	logger *zap.Logger

	// asks is the durable pending-ask store (design 0081 §3C, asks.go);
	// mutated under mu. asksRecovered / asksAnsweredAfterRecovery count
	// re-surfaced asks and their resumed answers.
	asks                      *askStore
	asksRecovered             int64
	asksAnsweredAfterRecovery int64
	// askAbsence tracks durable asks the live registry lacks, per input
	// id: the first gather that saw it absent and the consecutive count
	// (the lost-input reaper, TurnLifecycle.tla A3). Under mu.
	askAbsence map[string]*askAbsence
	// reseedEpoch counts completed projection rebuilds (TurnLifecycle W1:
	// a reaper re-present never follows a reseed inside its window).
	reseedEpoch uint64
	asksReaped  int64

	mu  sync.Mutex
	seq uint64
	// leaseBoundOverride is SetLeaseBoundForTest's override (0 = default).
	leaseBoundOverride time.Duration
	serveGathersMu     sync.Mutex
	serveGathers       map[string]*serveGather
	// leaseGatherFails counts cadence pending-gather failures (the
	// unnoticed-source-failure signal; Metrics-exposed).
	leaseGatherFails int64
	leaseResolvedCum int64
	leaseAppearedCum int64
	closeOnce        sync.Once
	// lastSeqAt is when the projection last advanced (the seq-stall
	// signal's clock, R5/US-69.12).
	lastSeqAt time.Time
	sessions  map[string]*sessionRecord
	subs      map[*subscriber]struct{}
	buffering bool
	pending   [][]byte
	// ring is the design-0069 replay window: every published frame,
	// evict-oldest under count + byte budgets. a.mu-guarded; appended
	// in fanoutLocked so nothing that consumes a seq escapes it.
	ring replayRing
	// replayFallbacks counts Events resume attempts that degraded to
	// the snapshot-first protocol: cursor below the ring's low-water
	// mark OR beyond the authority's current seq (the client-ahead
	// guard — a cursor from a foreign/reset seq space). Either arm is
	// an unservable cursor (the honest-fallback signal; a.mu-guarded,
	// Metrics-exposed).
	replayFallbacks int64

	reseedMu sync.Mutex
	cursor   *seqCursor
	limiter  *sessionLimiter

	// Lane-tear correlation (lane_tear.go, the 2026-12-14 incident):
	// the owning pod's per-lane identity mint and the unmatched-tear
	// register the re-establishment leg pairs against.
	laneMu       sync.Mutex
	laneSeq      uint64
	tearSeq      uint64
	pendingTears []*laneTearRecord

	ledger  *deliveryLedger
	deliver *deliveryDriver

	// --- issue #2194: the delivery-WAL compaction sweep's state ---
	// Atomics, not a.mu-guarded: the watchdog loop is the sole writer
	// and Metrics()/ops reads must not take a.mu for them (the
	// panicsContained discipline).
	compactSweepAt      atomic.Int64 // unix-nano of the last COMPLETED evaluation (0 ⇒ first pass due)
	compactRetentionVal atomic.Int64 // nanoseconds; 0 ⇒ DeliveryRetention
	compactEveryVal     atomic.Int64 // nanoseconds; 0 ⇒ DeliveryCompactSweepEvery
	compactFloorVal     atomic.Int64 // rows; 0 ⇒ DeliveryCompactRowFloor
	compactRowsCum      atomic.Int64 // terminal rows dropped by compaction, cumulative
	compactFailsCum     atomic.Int64 // compaction rewrite failures, cumulative

	// sessionLocks is the per-session single-flight domain shared by
	// delivery admission and Act (US-69.9 sole-writer serialization:
	// TRANSCRIPT verbs serialize against in-flight delivery on the same
	// lock; #1396 exempts answer verbs — registry forwards that commute
	// with admissions — from the domain).
	sessionLocks   map[string]*sync.Mutex
	sessionLocksMu sync.Mutex

	// stopIntents is the per-session user-Stop memory (stop_intent.go):
	// the latched stop and the recent-stop window auto-resume honors.
	// a.mu-guarded.
	stopIntents map[string]*stopIntent
	// stopLatchAbortFails counts latched aborts that failed every attempt
	// (a.mu-guarded, Metrics-exposed).
	stopLatchAbortFails int64

	// #2761: the in-flight watchdog's ladder state and counters
	// (inflight_watchdog.go; a.mu-guarded). wedgeSuspects is keyed by
	// signal; maxInFlightSilence / oldestBlockedDelivery are the last
	// pass's gauges; turnDurations buffers completed turns' in-flight
	// durations for the metrics bridge.
	wedges                map[string]*wedgeEpisode
	wedgeSuspects         map[string]int64
	wedgeAborts           int64
	wedgeAbortFails       int64
	wedgeEscalations      int64
	maxInFlightSilence    time.Duration
	oldestBlockedDelivery time.Duration
	turnDurations         []time.Duration

	droppedEvents     int64
	parserFailures    int64
	panicsContained   atomic.Int64 // no lock: the reseed flush parses UNDER a.mu; reads go through .Load()
	customValveEvents int64
	// orphanPartsAborted counts in-flight tool parts folded as aborted
	// by the #1342 reseed sweep (cumulative).
	orphanPartsAborted int64
	// Cumulative #1311 reconcile outcomes (Metrics bridge; a.mu-guarded).
	reconPromoted int64
	// reconcileTimeoutVal bounds one reconcile pass's evidence I/O
	// (a.mu-guarded; accessor reconcileTimeout).
	reconcileTimeoutVal time.Duration
	reconTurnEnded      int64
	reconFailed         int64
	reconBusyCleared    int64
	reconEvidenceFails  int64
	// answerBudgetExceeded counts budget-expired answer forwards
	// (#1396; a.mu-guarded, Metrics-exposed).
	answerBudgetExceeded int64
	// permissionAskDeniedCum counts #2127 deny-bound resolutions
	// (permission asks on board-worker sessions resolved DENIED past
	// the bound, resolve-by-absence races included — every count is a
	// suspended turn that proceeded; a.mu-guarded, Metrics-exposed).
	permissionAskDeniedCum int64
	// #2061/#2064 story 1: the board turn-end publication's counters
	// and per-session epoch ordinals (a.mu-guarded; Metrics-exposed).
	// boardTurnEpochs is the EMITTER's 1-based per-session count of
	// observed harness-attested turn ends — process-lifetime, the
	// redelivery-dedupe/consecutive-no-advance key for the board
	// consumer (the DB's claim epoch is unobservable agentd-side).
	boardTurnEpochs           map[string]uint64
	boardTurnEndsPublished    int64
	boardTurnEndProbeFailures int64
	// --- Design 0073 lane 1: the presence publisher's state ----
	// presenceNowFnVal is the presence clock seam (tests age
	// frame-silence and re-publish windows without wall-clock waits).
	// atomic.Value, NOT a mutex-guarded field: presenceClock() is called
	// from inside a.mu holds (the fold's accounting) — a locking read
	// would self-deadlock on the non-reentrant mutex.
	presenceNowFnVal atomic.Value // func() time.Time
	// presenceDeadQueue is the one-shot reap publications (§8.3):
	// sessions the store evidence proved gone — published dead ONCE,
	// then dropped.
	presenceDeadQueue []presenceDeadRow
	// presencePublishedAt/State are the publication bookkeeping: what
	// the loop last landed per session (the re-publish and dirty-flush
	// gates).
	presencePublishedAt    map[string]time.Time
	presencePublishedState map[string]PresenceState
	// presenceLastBeat is the last SUCCESSFUL channel heartbeat (the
	// beat cadence's clock).
	presenceLastBeat time.Time
	// Presence counters (Metrics-exposed; a.mu-guarded).
	presenceRowsPublished int64
	presenceChannelBeats  int64
	presencePublishFails  int64
	presenceForcedSettles int64
	presenceDeadPublished int64
	presenceRederived     int64
	presenceConsults      int64
	// The boot re-derivation's outcome counters (presence_ordinal.go):
	// Degraded = sessions whose tail reads failed past the bound and
	// published the fold's store-attested state; Gone = sessions the
	// tail read proved absent (reaped); Interrupted = open turns the
	// restart killed (the tail open, the live registry idle).
	presenceRederiveDegraded    int64
	presenceRederiveGone        int64
	presenceInterruptedAtReseed int64
	// presenceHigh is the durable ordinal high-water mark (the last
	// PUBLISHED pair per session — presence-ordinals.json in
	// presenceHighDir): the boot derivation's floor, so a restart never
	// lowers a published ordinal.
	presenceHigh      map[string]presenceOrdinals
	presenceHighDirty bool
	presenceHighDir   string
}

// New constructs the authority and loads the durable seq cursor from
// PlatformDir. It does NOT reseed — callers run Reseed(ReseedBoot) once the
// store reader is reachable (boot ordering is the caller's decision).
func New(cfg Config) (*Authority, error) {
	if cfg.Parser == nil {
		return nil, errors.New("sessionstate: parser is required")
	}
	if len(cfg.Passwords) == 0 {
		return nil, errors.New("sessionstate: at least one auth password is required (I8: no unauthenticated routes)")
	}
	logger := cfg.Logger
	if logger == nil {
		logger = zap.NewNop()
	}
	if cfg.RateLimit.Burst <= 0 {
		cfg.RateLimit.Burst = defaultBurst
	}
	if cfg.RateLimit.RefillPerSec <= 0 {
		cfg.RateLimit.RefillPerSec = defaultRefillPerSec
	}
	if cfg.ReplayRingFrames <= 0 {
		cfg.ReplayRingFrames = defaultReplayFrames
	}
	if cfg.ReplayRingBytes <= 0 {
		cfg.ReplayRingBytes = defaultReplayBytes
	}
	// Design 0073 lane 1 defaults: the publisher knobs' code floors (the
	// wiring layer owns the env overrides; zero/negative here means the
	// default, never a zero bound — the PermissionAskBound discipline).
	if cfg.PresenceHarness == "" {
		cfg.PresenceHarness = PresenceHarnessOpencode
	}
	if cfg.PresenceTick <= 0 {
		cfg.PresenceTick = PresenceTickDefault
	}
	if cfg.PresenceRepublish <= 0 {
		cfg.PresenceRepublish = PresenceRepublishDefault
	}
	if cfg.PresenceChannelEvery <= 0 {
		cfg.PresenceChannelEvery = PresenceChannelEveryDefault
	}
	if cfg.FrameSilenceBound <= 0 {
		cfg.FrameSilenceBound = FrameSilenceBoundDefault
	}
	if cfg.AskEpisodeCap <= 0 {
		cfg.AskEpisodeCap = AskEpisodeCapDefault
	}
	// #2191: the deny-bound knob resolves HERE — the one construction site
	// every harness leg flows through (the wiring legs no longer resolve
	// it; a future third harness cannot forget). An explicit positive
	// value wins verbatim (the #2127 pins' injection seam); an unset or
	// non-positive field resolves the env knob, whose degenerate shapes
	// fall to PermissionAskBoundDefault — never a zero bound.
	if cfg.PermissionAskBound <= 0 {
		cfg.PermissionAskBound = permissionAskDenyBoundEnv()
	}
	if cfg.InFlightStallBound <= 0 {
		cfg.InFlightStallBound = envSeconds("LLMSAFESPACES_INFLIGHT_STALL_BOUND", InFlightStallBoundDefault)
	}
	if cfg.BlockedStarvationBound <= 0 {
		cfg.BlockedStarvationBound = envSeconds("LLMSAFESPACES_BLOCKED_STARVATION_BOUND", BlockedStarvationBoundDefault)
	}
	dir := cfg.PlatformDir
	if dir == "" {
		dir = DefaultPlatformDir
	}
	cursor, err := openSeqCursor(dir, cfg.FastCursor)
	if err != nil {
		return nil, fmt.Errorf("sessionstate: seq cursor: %w", err)
	}
	var ledger *deliveryLedger
	var driver *deliveryDriver
	if cfg.Admitter != nil {
		ledger, err = openDeliveryLedger(filepath.Join(dir, "ledger.wal"))
		if err != nil {
			return nil, fmt.Errorf("sessionstate: ledger: %w", err)
		}
	}
	asks, askErr := openAskStore(dir)
	if askErr != nil {
		logger.Warn("sessionstate: durable pending-ask store degraded", zap.Error(askErr))
	}
	presenceHigh, highErr := loadPresenceOrdinals(dir)
	if highErr != nil {
		logger.Warn("sessionstate: presence ordinal high-water degraded", zap.Error(highErr))
	}
	if cfg.ABIVersion == "" {
		cfg.ABIVersion = "1"
	}
	a := &Authority{
		cfg:                 cfg,
		logger:              logger,
		seq:                 cursor.last(),
		sessions:            map[string]*sessionRecord{},
		serveGathers:        map[string]*serveGather{},
		subs:                map[*subscriber]struct{}{},
		ring:                replayRing{cap: cfg.ReplayRingFrames, budget: cfg.ReplayRingBytes},
		cursor:              cursor,
		limiter:             newSessionLimiter(cfg.RateLimit),
		ledger:              ledger,
		sessionLocks:        map[string]*sync.Mutex{},
		reconcileTimeoutVal: defaultReconcileTimeout,
		asks:                asks,
		presenceHigh:        presenceHigh,
		presenceHighDir:     dir,
	}
	if cfg.Admitter != nil {
		// The driver joins the authority's per-session single-flight —
		// the lock domain Act's TRANSCRIPT verbs execute under
		// (US-69.9: actions and admissions serialize per session; M1
		// sole writer. #1396: answer verbs forward to the ask registry
		// outside this domain).
		driver = newDeliveryDriver(ledger, cfg.Admitter, cfg, a.sessionLock)
		a.deliver = driver
	}
	return a, nil
}

// DefaultPlatformDir is the platform/ PVC subPath mount (pod_builder).
// Overridable for tests via Config.PlatformDir.
const DefaultPlatformDir = "/platform"

// sessionLock returns the session's single-flight mutex — the sole-writer
// domain admissions (US-69.7) and actions (US-69.9) share.
func (a *Authority) sessionLock(sessionID string) *sync.Mutex {
	a.sessionLocksMu.Lock()
	defer a.sessionLocksMu.Unlock()
	m, ok := a.sessionLocks[sessionID]
	if !ok {
		m = &sync.Mutex{}
		a.sessionLocks[sessionID] = m
	}
	return m
}

// RegisterDeliverySession registers one delivery-addressed session in
// the projection's session set (F3, the 2026-12-19 rev-2 real-LLM
// verification — the full ruling rides Config.RegisterDeliverySession).
// SILENT by design: the record carries no harness-attested truth, so it
// consumes no seq and emits no frame — UNKNOWN is the honest no-evidence
// shape (the boot rule's posture), the subscribe-time snapshot renders
// it, and the first harness event folds over it. Idempotent under a.mu.
func (a *Authority) RegisterDeliverySession(sessionID string) {
	if sessionID == "" {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.sessions[sessionID] != nil {
		return
	}
	a.sessions[sessionID] = newSessionRecord(abiv1.SessionStatus_SESSION_STATUS_UNKNOWN)
}

// Ingest applies one raw harness event. It is the recover wall: parser
// panics and decode failures are contained (counted + logged), never
// propagated — agentd must not die from projection input. During a reseed
// the payload is buffered instead of applied (I3 ordering).
func (a *Authority) Ingest(raw []byte) {
	evt, ok, err := a.parseContained(raw)
	if err != nil {
		// #1291 r5: a payload that CLAIMED projectability but failed to
		// decode returns (nil, true, err) from the parser — err governs,
		// NEVER ok: applyLocked(nil) was a live SIGSEGV on the production
		// hot path (properties-shape drift is the expected drift class).
		a.mu.Lock()
		a.parserFailures++
		a.mu.Unlock()
		a.logger.Warn("sessionstate: parser rejected payload claiming to be projectable", zap.Error(err))
		return
	}
	if !ok {
		a.mu.Lock()
		a.droppedEvents++
		a.mu.Unlock()
		return
	}

	a.mu.Lock()
	if a.buffering {
		a.pending = append(a.pending, raw)
		a.mu.Unlock()
		return
	}
	// The #1576 layer-2 fold-dead hold lifts HERE — the harness-event
	// boundary — and only here: applyLocked is also fed by store-derived
	// lease-diff events and platform-local actions (a user answering a
	// pending ask on a fold-dead session must NOT re-arm the stale
	// store's BUSY re-derivation). The harness speaking again is the
	// definitive alive signal; everything else goes around the hold.
	//
	// #2061/#2064: this is ALSO the sole board turn-end emission site —
	// applyHarnessEventLocked observes the busy→idle transition on the
	// harness's own settle and (claim-holders only) publishes
	// EVENT_TYPE_BOARD_TURN_END after the harness event is applied. The
	// synthetic settle sites never route through it (the anti-#2040
	// emission-site rule).
	a.applyHarnessEventLocked(evt)
	a.mu.Unlock()
}

// liftFoldDeadLocked clears the #1576 layer-2 fold-dead hold for the
// event's session — called ONLY at harness-provenance boundaries
// (Ingest and its test shim): the harness speaking again is the
// definitive alive signal that re-legitimizes the store's status
// truth. a.mu must be held.
func (a *Authority) liftFoldDeadLocked(evt *abiv1.Event) {
	if evt == nil {
		return
	}
	sid := evt.SessionId
	if sid == "" && evt.GetSession() != nil {
		sid = evt.GetSession().GetId()
	}
	if sid == "" {
		return
	}
	if rec := a.sessions[sid]; rec != nil {
		rec.foldedDead = false
	}
}

// parseContained runs the injected parser behind a recover wall.
// panicsContained is an atomic.Int64: the reseed flush path calls
// parseContained while HOLDING a.mu, so a lock here deadlocks the flush;
// and atomics synchronize only with atomics — every read goes through
// .Load() (Metrics, accessors), never a plain read.
func (a *Authority) parseContained(raw []byte) (evt *abiv1.Event, ok bool, err error) {
	defer func() {
		if r := recover(); r != nil {
			a.panicsContained.Add(1)
			a.logger.Error("sessionstate: parser panic contained by recover wall", zap.Any("panic", r))
			evt, ok, err = nil, false, nil
		}
	}()
	return a.cfg.Parser.Parse(raw)
}

// applyLocked assigns the next seq (fsync-persisting the cursor BEFORE
// publication — I1: a published seq is never reused after crash) and
// updates the projection + fanout. mu must be held.
func (a *Authority) applyLocked(evt *abiv1.Event) {
	next := a.seq + 1
	if err := a.cursor.persist(next); err != nil {
		// Never publish a seq that could be reused after a crash: a cursor
		// write failure drops the event instead (visible, counted) —
		// integrity over availability for ordering.
		a.logger.Error("sessionstate: seq cursor persist failed — dropping event", zap.Uint64("seq", next), zap.Error(err))
		return
	}
	a.seq = next
	a.lastSeqAt = time.Now()
	a.projectLocked(evt)
	wire := a.wireEvent(evt)
	// Design 0081 §3A: stamp the folded turn ordinal on the emitted copy
	// (never on the projected event — the clone detaches it).
	if rec := a.sessions[evt.GetSessionId()]; rec != nil && rec.turnID != 0 {
		if wire == evt {
			wire = proto.Clone(evt).(*abiv1.Event)
		}
		wire.SessionTurnSeq = rec.turnID
	}
	frame := &abiv1.StreamFrame{Frame: &abiv1.StreamFrame_Event{Event: &abiv1.SequencedEvent{Seq: next, Event: wire}}}
	a.fanoutLocked(frame)
}

// wireEvent is the EMISSION-surface id translation (#1817/#1821 piece
// 1): the frame's session id becomes the platform PHRASE with the
// harness id preserved ADDITIVELY as internal_session_id — one id
// space for the frontend fold's join. The internal projection (and
// State()/statusz) keep the harness id; only this clone translates.
// proto.Clone (not a struct copy): Event embeds protoimpl.MessageState
// (a lock — govet copylocks), and the clone detaches nested messages so
// the wire copy can never alias mutable projection state. Nil
// translator / unresolved id → the original event (the heal window —
// consumers must not require the phrase).
func (a *Authority) wireEvent(evt *abiv1.Event) *abiv1.Event {
	if a.cfg.IDTranslator == nil || evt == nil || evt.SessionId == "" {
		return evt
	}
	phrase := a.cfg.IDTranslator(evt.SessionId)
	if phrase == "" || phrase == evt.SessionId {
		return evt
	}
	// proto.Clone (not a struct copy): Event embeds protoimpl.MessageState
	// (a lock — govet copylocks); the clone also detaches nested messages
	// so the wire copy can never alias mutable projection state.
	out := proto.Clone(evt).(*abiv1.Event)
	out.InternalSessionId = evt.SessionId
	out.SessionId = phrase
	return out
}

func (a *Authority) projectLocked(evt *abiv1.Event) {
	a.applyContractLocked(evt)
	if a.deliver != nil {
		a.deliver.observeEvent(evt)
	}
}

func (a *Authority) fanoutLocked(frame *abiv1.StreamFrame) {
	// Design 0069: every frame that consumes a seq and reaches fanout
	// (harness events, reseed notices, orphan-sweep aborts, action
	// events) is retained in the replay ring FIRST — the ring append is
	// under the same a.mu hold as the subscriber send loop below, which
	// is what makes StreamSince's replay-copy + live-registration
	// gapless by construction.
	a.ring.append(frame)
	for sub := range a.subs {
		select {
		case sub.ch <- frame:
		default:
			// M3.4 backpressure: a slow consumer is dropped — it resyncs
			// with a fresh stamped snapshot on reconnect, or resumes from
			// the ring with EventsRequest.since (0069).
			sub.cancel()
			delete(a.subs, sub)
		}
	}
}

// Reseed runs the ordered, race-free reseed procedure (design 0055 M1):
// quiesce → buffer inbound → reseed from the store → emit
// projection.reseeded (consuming a seq) → flush buffered → resume live.
// Serialized by reseedMu; the store read happens OUTSIDE mu so ingest and
// stream reads stay hot (M3.1).
func (a *Authority) Reseed(ctx context.Context, reason ReseedReason) error {
	a.reseedMu.Lock()
	defer a.reseedMu.Unlock()
	// TurnLifecycle.tla A2: after the rebuild, re-drive answered recovered
	// asks whose resume an earlier process never saw admitted.
	defer a.redriveAnsweredResumes(ctx)

	if a.cfg.Store == nil {
		return ErrNoStore
	}
	// Freshness clock BEFORE the evidence read (review r2-1 — same rule
	// as the cadence pass): a busy-fold landing during the store read
	// must postdate the sweep's stamp.
	seqAtEvidence := a.currentSeq()
	seeds, err := a.cfg.Store.SessionStates(ctx)
	if err != nil {
		return fmt.Errorf("sessionstate: store read during reseed: %w", err)
	}
	// Design 0081 §3C: durable asks the fresh registry no longer holds,
	// filtered by agentd's own tool-part evidence (I/O outside a.mu).
	recoverKeep, recoverAnswered := a.recoveryCandidates(ctx, seeds)

	a.mu.Lock()
	a.buffering = true
	// #1342 S12 backstop: a generation change means the previous harness
	// died. In-flight tool parts that never reached terminal state are
	// orphans by definition (nothing will ever fold their PART_END) —
	// capture them from the pre-restart projection BEFORE the ledger
	// evidence sweep runs: that sweep legitimately clears busy-view
	// in-flight state for ledgered sessions (L4), and the orphans must
	// not be silently dropped ahead of the abort fold. Capture happens
	// with buffering armed, so no live event can interleave.
	var orphans map[string][]*abiv1.Part
	if reason == ReseedReasonGenerationChange {
		orphans = a.captureOrphanedPartsLocked(seeds)
	}
	a.mu.Unlock()
	// quiesce point: everything ingested from here on buffers.

	// #1311: the ledger joins the reseed. Stranded rows are reconciled
	// against the store evidence BEFORE the projection swap, so the first
	// post-reseed snapshot serves converged queueDepth/status — deploying
	// this auto-heals every currently-wedged session with no operator
	// action. Evidence I/O stays outside a.mu (M3.1) and carries the SAME
	// pass deadline the cadence path has (r3-2): a hung store must not
	// wedge the reseed — the sweep gives up, rows retry next pass.
	if a.ledger != nil {
		sweepCtx, sweepCancel := context.WithTimeout(ctx, a.reconcileTimeout())
		stats := a.sweepAgainstEvidence(sweepCtx, seeds, seqAtEvidence)
		sweepCancel()
		// The reseed-embedded sweep records through the same single site
		// the cadence pass uses (r3: the pass end owns recording), so its
		// outcomes reach the cumulative Metrics counters identically.
		a.recordReconcile(stats)
	}

	flush := func() {
		a.mu.Lock()
		a.buffering = false
		pending := a.pending
		a.pending = nil
		for _, raw := range pending {
			if evt, ok, err := a.parseContained(raw); err != nil {
				a.parserFailures++
			} else if ok {
				// The buffered frames are the pre-reseed Ingest events —
				// the HARNESS-provenance payloads (authority.go:601-646's
				// own entry). They route through applyLocked (NOT the
				// harness boundary — the flush runs under a.mu before the
				// live pump resumes), so the live-first drain's signal
				// must be set HERE for the SESSION_STATUS folds landing in
				// the reseed window: speech arriving during a generation
				// change is still speech (the 2026-12-20 storm's window —
				// every generation-change restart dropped it).
				a.applyLocked(evt)
				if evt.Type == abiv1.EventType_EVENT_TYPE_SESSION_STATUS {
					if rec := a.sessions[evt.SessionId]; rec != nil && rec.presenceRederive {
						rec.harnessSpoken = true
					}
				}
			}
		}
		a.mu.Unlock()
	}

	a.mu.Lock()
	next := a.seq + 1
	if err := a.cursor.persist(next); err != nil {
		a.mu.Unlock()
		flush()
		return fmt.Errorf("sessionstate: reseed seq persist: %w", err)
	}
	a.seq = next
	a.lastSeqAt = time.Now()
	// F1 (#1584 r3): snapshot the fold-dead sessions BEFORE the map
	// rebuild — Reseed(StallWake) runs while the harness is still dead
	// in the SAME generation, and a fresh record (foldedDead=false)
	// let the stale store's BUSY row re-latch on the next rederive,
	// re-forming the exact wedge this PR kills. The hold's lift lives
	// at the harness-event boundary (liftFoldDeadLocked); a reseed is
	// store truth, not harness speech.
	foldDeadBefore := map[string]bool{}
	for id, old := range a.sessions {
		if old != nil && old.foldedDead {
			foldDeadBefore[id] = true
		}
	}
	// Design 0073 §8.3 (lane 1): the reseed reap — sessions the
	// pre-restart projection held that this CLEAN store read no longer
	// lists are dead by evidence: queue their ONE-SHOT dead publication
	// (never a false idle — the boot rule's twin for the absent class).
	a.capturePresenceDeadLocked(seeds)
	// The ordinal floor (never go backwards): the pre-reseed record's
	// live ordinals (an in-process reseed) or the durable high-water
	// mark (a process restart) carry into the rebuilt record — the
	// re-derivation then lifts them with the store tail's timestamps.
	prevOrd := make(map[string]presenceOrdinals, len(a.sessions))
	for id, old := range a.sessions {
		if old != nil {
			prevOrd[id] = presenceOrdinals{Reaction: old.reactionSeq, Turn: old.turnSeq}
		}
	}
	for id := range a.presenceHigh {
		if _, live := seeds[id]; !live {
			a.forgetPresenceHighLocked(id) // the clean read no longer lists it
		}
	}
	a.sessions = make(map[string]*sessionRecord, len(seeds))
	for id, seed := range seeds {
		rec := seedLocked(seed)
		floor := a.presenceHighLocked(id)
		if p := prevOrd[id]; p.Reaction > floor.Reaction || p.Turn > floor.Turn {
			floor.Reaction = max(floor.Reaction, p.Reaction)
			floor.Turn = max(floor.Turn, p.Turn)
		}
		rec.reactionSeq, rec.turnSeq = floor.Reaction, floor.Turn
		rec.seedLiveBusy = seed.LiveBusy
		if foldDeadBefore[id] && seed.Status == abiv1.SessionStatus_SESSION_STATUS_BUSY {
			rec.foldedDead = true
		}
		// The boot rule (§3.4): a reseeded session re-publishes UNKNOWN
		// until its ordinals re-derive from the durable harness event
		// table — the seed's status is store truth, never published as a
		// verdict ahead of re-derivation (the post-restart
		// false-idle-to-false-wedge path, pinned born-red).
		rec.presenceRederive = true
		rec.PresenceState = PresenceStateUnknown
		rec.PresenceStateSince = time.Now()
		a.sessions[id] = rec
		// Design 0081 §3C: an ask the store read seeds is projected
		// without an event fold — persist it here too.
		for _, in := range seed.PendingInputs {
			a.rememberAskLocked(id, in)
		}
	}
	frame := &abiv1.StreamFrame{Frame: &abiv1.StreamFrame_Reseeded{Reseeded: &abiv1.ReseedNotice{Seq: next, Reason: reason.proto()}}}
	a.fanoutLocked(frame)
	// Fold the synthetic aborts into the restored projection (seq-assigned,
	// fanned out — subscribers see reseeded → aborted PART_ENDs). Runs
	// before the buffered flush so new-generation events land after the
	// aborts in seq order. The counter advances only when the fold actually
	// published: applyLocked drops the event on a cursor-persist failure,
	// and the metric must not overcount in exactly the disk-failure case it
	// exists to surface.
	a.reseedEpoch++
	// Design 0081 §3C: re-surface the asks the restart lost — after the
	// reseeded notice, so subscribers see the rebuilt projection first.
	a.resurfaceRecoveredLocked(recoverKeep, recoverAnswered, RecoveredDetailHarnessRestart)
	for sid, parts := range orphans {
		for _, p := range parts {
			seqBefore := a.seq
			a.applyLocked(&abiv1.Event{
				SessionId: sid,
				Type:      abiv1.EventType_EVENT_TYPE_PART_END,
				Part:      p,
			})
			if a.seq > seqBefore {
				a.orphanPartsAborted++
			}
		}
	}
	a.mu.Unlock()

	flush()
	return nil
}

// captureOrphanedPartsLocked collects the pre-restart projection's
// non-terminal TOOL parts for sessions the store still holds: these are
// the parts a harness restart killed mid-flight (no terminal state, no
// future PART_END). Each is cloned with the synthetic aborted state
// (TOOL_STATUS_ERROR + OrphanSweepReason + completed stamp) so folding
// it as PART_END renders the restored projection honestly. Terminal
// parts (COMPLETED/ERROR) keep their own state; text parts are not
// resurrected (the phantom-spinner class is tools); sessions absent
// from the seeds are not resurrected. a.mu must be held.
func (a *Authority) captureOrphanedPartsLocked(seeds map[string]SessionSeed) map[string][]*abiv1.Part {
	var orphans map[string][]*abiv1.Part
	now := timestamppb.New(time.Now())
	for sid, rec := range a.sessions {
		if rec == nil {
			continue
		}
		if _, live := seeds[sid]; !live {
			continue
		}
		for _, p := range rec.inFly {
			tool, ok := p.GetPayload().(*abiv1.Part_Tool)
			if !ok {
				continue
			}
			switch tool.Tool.GetState().GetStatus() {
			case abiv1.ToolStatus_TOOL_STATUS_COMPLETED, abiv1.ToolStatus_TOOL_STATUS_ERROR:
				continue // already terminal — its own state is honest
			}
			if orphans == nil {
				orphans = map[string][]*abiv1.Part{}
			}
			clone := proto.Clone(p).(*abiv1.Part)
			if toolClone, ok := clone.GetPayload().(*abiv1.Part_Tool); ok {
				toolClone.Tool.State = &abiv1.ToolState{
					Status:      abiv1.ToolStatus_TOOL_STATUS_ERROR,
					Error:       OrphanSweepReason,
					StartedAt:   tool.Tool.GetState().GetStartedAt(),
					CompletedAt: now,
				}
			}
			orphans[sid] = append(orphans[sid], clone)
		}
	}
	return orphans
}

// State returns the atomically-stamped projection snapshot.
func (a *Authority) State() StateSnapshot {
	a.mu.Lock()
	defer a.mu.Unlock()
	out := make(map[string]*SessionView, len(a.sessions))
	for k, v := range a.sessions {
		view := v.view()
		// #1574: one busy definition on every surface — State() serves
		// the same derived truth the snapshots serve.
		a.enrichBusyLocked(k, view)
		out[k] = view
	}
	return StateSnapshot{Seq: a.seq, Sessions: out}
}

// capabilityReportLocked builds the snapshot frame's capability report at
// the current story stage. US-69.4 replaces this with the full provenance
// wiring (0054 predicate); the frame shape is stable from day one.
// capabilityReport serves the wiring-provided static report (provenance,
// supported actions, supported part kinds — US-69.4); the fallback covers
// bare constructions (tests) with the D3 opencode part limits.
func (a *Authority) capabilityReport() *abiv1.CapabilityReport {
	if a.cfg.Capabilities != nil {
		return a.cfg.Capabilities
	}
	return &abiv1.CapabilityReport{
		Provenance:             abiv1.Provenance_PROVENANCE_PLATFORM_PINNED,
		SupportedActions:       nil,
		SupportedDeliveryParts: []abiv1.DeliveryPartKind{abiv1.DeliveryPartKind_DELIVERY_PART_KIND_TEXT},
		AbiVersion:             a.cfg.ABIVersion,
	}
}

// Stream subscribes to the ordered frame stream. The mandatory connection
// ordering (I2): (1) register the per-connection buffer, (2) capture the
// stamped snapshot under the projection lock, (3) flush buffered frames
// with seq > stamp, (4) go live. Canceling the returned func tears the
// subscription down.
func (a *Authority) Stream(ctx context.Context) (<-chan *abiv1.StreamFrame, func(), error) {
	subCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	sub := &subscriber{ch: make(chan *abiv1.StreamFrame, streamBuffer), cancel: cancel}

	a.mu.Lock()
	stamp := a.seq
	pod := &abiv1.PodSnapshot{Sessions: a.podSnapshotsLocked()}
	a.subs[sub] = struct{}{} // (1) subscribe BEFORE snapshot capture
	a.mu.Unlock()            // (2) stamp captured under the same lock hold

	snap := &abiv1.SnapshotFrame{
		AtSeq:        stamp,
		Snapshot:     pod,
		Capabilities: a.capabilityReport(),
	}
	select {
	case sub.ch <- &abiv1.StreamFrame{Frame: &abiv1.StreamFrame_Snapshot{Snapshot: snap}}:
	case <-subCtx.Done():
		a.dropSub(sub)
		return nil, func() {}, subCtx.Err()
	}
	// (3)+(4) live pump: buffered channel carries everything published
	// after registration; slow consumers are dropped by fanoutLocked.
	out := make(chan *abiv1.StreamFrame, streamBuffer)
	go func() {
		defer close(out)
		for {
			select {
			case f := <-sub.ch:
				select {
				case out <- f:
				case <-subCtx.Done():
					return
				}
			case <-subCtx.Done():
				return
			}
		}
	}()
	return out, func() { a.dropSub(sub) }, nil
}

func (a *Authority) dropSub(sub *subscriber) {
	sub.cancel()
	a.mu.Lock()
	delete(a.subs, sub)
	a.mu.Unlock()
}

// StreamSince is the design-0069 Events resume path. since is the
// caller's last applied seq. Two outcomes:
//
//   - resumed=true: since is INSIDE the ring's servable range —
//     low-water <= since <= the current seq. The stream does NOT
//     open with a snapshot frame; it opens with the retained frames
//     seq > since in publish order, then continues live. Gapless and
//     duplicate-free by construction: the replay copy and the live
//     subscriber registration happen under ONE a.mu hold — every frame
//     published before the hold is in the copy (and never in the
//     channel), every frame published after is in the channel (and
//     never in the copy). This is the same lock discipline that makes
//     the stamped snapshot's atomic cut exact (I2); the ring's
//     contiguity (one frame per published seq, appended in
//     fanoutLocked) is what makes every in-range since exact.
//     A ReseedNotice inside the replayed range is delivered in seq
//     position — the client's mandatory re-snapshot rule applies to it
//     as on any connection.
//
//   - resumed=false: since is OUTSIDE the servable range — below
//     low-water (cursor too old; an empty ring floors low-water AT
//     the current seq, so after a process restart — the ring is
//     memory, the seq counter is the durable thing — every held
//     cursor short of caught-up is below it), or beyond the current
//     seq (the client-ahead guard, below). The honest fallback: a
//     plain snapshot-first Stream (today's behavior, byte-identical);
//     the caller detects it by the returned flag (the wire-level
//     signal is the SnapshotFrame first frame).
//
// Cursor bounds: since == a.seq is the legitimate caught-up resume —
// empty replay, then live. since > a.seq is ALSO a fallback (the
// client-ahead guard): a cursor beyond the current seq cannot come from
// this seq space, and serving it as an empty resume would make the
// client's discard rule silently drop the whole renumbered stream —
// the silent-gap class this design exists to close.
func (a *Authority) StreamSince(ctx context.Context, since uint64) (<-chan *abiv1.StreamFrame, bool, func(), error) {
	subCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	sub := &subscriber{ch: make(chan *abiv1.StreamFrame, streamBuffer), cancel: cancel}

	a.mu.Lock()
	low := a.ring.lowWater(a.seq)
	// Client-ahead guard: a cursor BEYOND the authority's current seq
	// cannot come from this seq space — it means the client's fold was
	// built against a DIFFERENT authority generation (a lost/reset
	// cursor file under a stable endpoint, a wiped platform dir). The
	// durable cursor makes that practically impossible from a healthy
	// authority, but "practically impossible" is not a code guarantee,
	// and serving it as an empty resume would make the client's discard
	// rule silently drop the entire renumbered stream — the exact
	// silent-gap class design 0069 exists to close (and the L4a P0 fix
	// closes on the browser leg). Fall back honestly: the snapshot
	// re-seeds the fold. since == a.seq stays a legitimate caught-up
	// resume (empty replay, then live).
	if since < low || since > a.seq {
		a.replayFallbacks++
		a.mu.Unlock()
		cancel()
		frames, fallbackCancel, err := a.Stream(ctx)
		return frames, false, fallbackCancel, err
	}
	// (1) register the live buffer and (2) copy the replay tail under
	// the SAME hold — the atomic cut resume rests on.
	a.subs[sub] = struct{}{}
	replay := a.ring.after(since)
	a.mu.Unlock()

	out := make(chan *abiv1.StreamFrame, streamBuffer)
	go func() {
		defer close(out)
		for _, f := range replay {
			select {
			case out <- f:
			case <-subCtx.Done():
				return
			}
		}
		// Live pump: identical to Stream's — frames published after
		// registration; slow consumers dropped by fanoutLocked.
		for {
			select {
			case f := <-sub.ch:
				select {
				case out <- f:
				case <-subCtx.Done():
					return
				}
			case <-subCtx.Done():
				return
			}
		}
	}()
	return out, true, func() { a.dropSub(sub) }, nil
}

// ReplayWindow reports the ring's water marks: low is the smallest
// since value StreamSince can serve exactly, high is the newest
// retained seq (== the authority's current seq). Observability for
// tests and ops; the values are consistent under the authority lock.
func (a *Authority) ReplayWindow() (low, high uint64) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.ring.lowWater(a.seq), a.seq
}

// Close persists the final cursor and releases resources. Idempotent
// (once-guarded): test cleanups and shutdown paths may both close.
func (a *Authority) Close() error {
	var err error
	a.closeOnce.Do(func() {
		err = a.closeLocked()
	})
	return err
}

func (a *Authority) closeLocked() error {
	a.serveGathersMu.Lock()
	// A fresh map, never nil: an in-flight serve past this point would
	// assign into nil and panic (r3 finding 4). Post-Close the authority
	// is discarded with the map.
	a.serveGathers = map[string]*serveGather{}
	a.serveGathersMu.Unlock()
	if a.deliver != nil {
		a.deliver.close()
	}
	if a.ledger != nil {
		_ = a.ledger.close()
	}
	return a.cursor.close()
}

// ReplayUnresolvedDeliveries drives admission for ledgered rows after a
// crash/suspend resume (M2 pod-death path: exactly-once per attempt —
// admitted rows are skipped by construction, I6).
func (a *Authority) ReplayUnresolvedDeliveries(ctx context.Context) {
	if a.deliver != nil {
		a.deliver.replayUnresolved(ctx)
	}
}

// KillForTest simulates SIGKILL semantics for the kill-9 fault-injection
// test: resources are abandoned WITHOUT graceful cleanup (no cursor close,
// no subscriber teardown) exactly as a hard process death would.
func (a *Authority) KillForTest() {}

// Metrics exposes module counters for ops_metrics wiring (US-69.12).
type Metrics struct {
	DroppedEvents     int64
	ParserFailures    int64
	PanicsContained   int64
	CustomValveEvents int64
	Subscribers       int
	BufferedPending   int
	// SecondsSinceSeqAdvance is how long since the projection last moved
	// (the R5 starvation signal: seq stalled N seconds while the pod
	// runs). Initialized at construction; a reseed counts as advance.
	SecondsSinceSeqAdvance float64
	// LedgerDepths is the per-state row count (the ledger funnel).
	// Nil when no ledger is wired.
	LedgerDepths map[string]int64
	// StalledEntries is the current stalled-row count (the #1119 class,
	// visible).
	// LeaseResolved/LeaseAppeared are the cumulative pending-lease diff
	// outcomes (#1310 slice B: asks resolved by absence; asks appeared
	// from live truth); LeaseGatherFails counts cadence pending-gather
	// failures (the unnoticed-source-failure signal).
	LeaseResolved    int64
	LeaseAppeared    int64
	LeaseGatherFails int64
	// OrphanPartsAborted is the cumulative count of in-flight tool parts
	// folded as aborted by the #1342 harness-restart sweep (S12's
	// backstop — every count is a turn that died without terminal state).
	OrphanPartsAborted int64
	StalledEntries     int64
	// OldestPromotionStallSeconds is the age of the oldest
	// admitted-unpromoted row (0 when none).
	OldestPromotionStallSeconds float64
	// Reconcile counts are the cumulative #1311 sweep outcomes (S7's
	// observable surface) plus evidence-read failures (rows left
	// untouched, retried next pass).
	ReconcilePromoted      int64
	ReconcileTurnEnded     int64
	ReconcileFailed        int64
	ReconcileBusyCleared   int64
	ReconcileEvidenceFails int64
	// AnswerBudgetExceeded is the cumulative count of answer forwards
	// that exceeded AnswerTimeout (#1396): the typed retryable
	// DeadlineExceeded path — every count is a would-be 125s hang made
	// visible and fast.
	AnswerBudgetExceeded int64
	// StopLatchAbortFailures is the cumulative count of latched user
	// stops whose abort failed every attempt (stop_intent.go): the stop
	// answered 200 and the turn may still be running.
	StopLatchAbortFailures int64
	// Design 0081 §3C durable-ask outcomes (cumulative): asks re-surfaced
	// after a restart, recovered asks answered (resume delivered), and asks
	// the lost-input reaper re-surfaced.
	AsksRecovered, AsksAnsweredAfterRecovery, AsksReaped int64
	// PermissionAskDenied (#2127) is the cumulative count of permission
	// asks on board-worker sessions resolved DENIED past the
	// PermissionAskBound (resolve-by-absence races included) — every
	// count is a turn that was suspended on an unanswered ask and
	// proceeded instead of parking forever.
	PermissionAskDenied int64
	// #2061/#2064 story 1: the board turn-end publication's counters.
	// BoardTurnEndsPublished counts turn-end events that actually
	// crossed applyLocked (a cursor-persist drop does not count); the
	// delta-bridged ops series is
	// llmsafespaces_board_turn_ends_published_total. BoardTurnEndProbe-
	// Failures counts contained seam failures (panics) — a non-zero
	// rate means the emission path is degraded, never that a turn was
	// disturbed.
	BoardTurnEndsPublished    int64
	BoardTurnEndProbeFailures int64
	// ReplayRing (design 0069): the retained-frame window's shape —
	// frame count, serialized bytes, and the low/high water marks.
	// ReplayFallbacks counts Events resume attempts that degraded to
	// the snapshot-first protocol — any unservable cursor: below
	// low-water (ring turnover, restarts) OR beyond the current seq
	// (client-ahead: the client's fold is from a foreign/reset seq
	// space). A permanently-high low-water rate means consumers
	// reconnect slower than the ring turns over or restarts keep
	// eating it; a client-ahead rate means cursor-file resets or
	// endpoint reuse across authority generations.
	ReplayRingFrames int
	ReplayRingBytes  int
	ReplayLowWater   uint64
	ReplayHighWater  uint64
	ReplayFallbacks  int64
	// Presence (design 0073 lane 1) — the publisher's observable surface.
	// RowsPublished/ChannelBeats count successful landings; PublishFails
	// counts failed sink calls (retried next tick — a sustained non-zero
	// rate is the channel-down signal's agentd-side twin); ForcedSettles
	// counts authority-consult settles; DeadPublished counts reaps;
	// Rederived counts completed boot re-derivations; Consults counts
	// store consults (forced-settle + re-derivation); BootUnknown is the
	// CURRENT count of sessions still publishing unknown (the boot
	// rule's live gauge — post-restart it must drain to zero).
	PresenceRowsPublished int64
	PresenceChannelBeats  int64
	PresencePublishFails  int64
	PresenceForcedSettles int64
	PresenceDeadPublished int64
	PresenceRederived     int64
	PresenceConsults      int64
	PresenceBootUnknown   int64
	// PresenceRederiveDegraded counts boot re-derivations that failed
	// their tail read past the bound and published the fold's
	// store-attested state instead (a sustained non-zero rate is the
	// harness-store-unreadable signal); PresenceRederiveGone counts tail
	// reads that proved the session absent (reaped dead);
	// PresenceInterruptedAtReseed counts open turns the restart killed.
	PresenceRederiveDegraded    int64
	PresenceRederiveGone        int64
	PresenceInterruptedAtReseed int64
	// DeliveryCompact (#2194) — the WAL compaction sweep's surface.
	// Rows counts terminal rows dropped (cumulative; the boot-replay
	// bound doing its work). Fails counts failed rewrites (the WAL is
	// untouched and the sweep retries next pass; a sustained non-zero
	// rate is the PVC-degradation signal).
	DeliveryCompactRows  int64
	DeliveryCompactFails int64
	// #2761 — the in-flight watchdog. WedgeSuspects is cumulative per
	// signal (event_silence | blocked_starvation); Aborts/AbortFailures/
	// Escalations count the ladder's steps. MaxEventSilenceSeconds is the
	// longest harness event silence over the in-flight sessions at the
	// last pass; OldestBlockedDeliverySeconds the oldest blocked
	// (LEDGERED) delivery's age on an in-flight session.
	WedgeSuspects                map[string]int64
	WedgeAborts                  int64
	WedgeAbortFailures           int64
	WedgeEscalations             int64
	MaxEventSilenceSeconds       float64
	OldestBlockedDeliverySeconds float64
}

func (a *Authority) Metrics() Metrics {
	a.mu.Lock()
	defer a.mu.Unlock()
	m := Metrics{
		DroppedEvents:               a.droppedEvents,
		ParserFailures:              a.parserFailures,
		PanicsContained:             a.panicsContained.Load(),
		CustomValveEvents:           a.customValveEvents,
		Subscribers:                 len(a.subs),
		BufferedPending:             len(a.pending),
		SecondsSinceSeqAdvance:      time.Since(a.lastSeqAt).Seconds(),
		LedgerDepths:                nil,
		StalledEntries:              0,
		OldestPromotionStallSeconds: 0,
		LeaseGatherFails:            a.leaseGatherFails,
		LeaseResolved:               a.leaseResolvedCum,
		LeaseAppeared:               a.leaseAppearedCum,
		OrphanPartsAborted:          a.orphanPartsAborted,
	}
	if a.ledger != nil {
		m.LedgerDepths = a.ledger.depths()
		m.StalledEntries = a.ledger.stalledCount()
		m.OldestPromotionStallSeconds = a.ledger.oldestAdmittedAge(time.Now())
	}
	m.ReconcilePromoted = a.reconPromoted
	m.ReconcileTurnEnded = a.reconTurnEnded
	m.ReconcileFailed = a.reconFailed
	m.ReconcileBusyCleared = a.reconBusyCleared
	m.ReconcileEvidenceFails = a.reconEvidenceFails
	m.AnswerBudgetExceeded = a.answerBudgetExceeded
	m.StopLatchAbortFailures = a.stopLatchAbortFails
	m.AsksRecovered, m.AsksAnsweredAfterRecovery, m.AsksReaped = a.asksRecovered, a.asksAnsweredAfterRecovery, a.asksReaped
	m.PermissionAskDenied = a.permissionAskDeniedCum
	m.BoardTurnEndsPublished = a.boardTurnEndsPublished
	m.BoardTurnEndProbeFailures = a.boardTurnEndProbeFailures
	m.ReplayRingFrames = len(a.ring.frames)
	m.ReplayRingBytes = a.ring.bytes
	m.ReplayLowWater = a.ring.lowWater(a.seq)
	m.ReplayHighWater = a.seq
	m.ReplayFallbacks = a.replayFallbacks
	m.PresenceRowsPublished = a.presenceRowsPublished
	m.PresenceChannelBeats = a.presenceChannelBeats
	m.PresencePublishFails = a.presencePublishFails
	m.PresenceForcedSettles = a.presenceForcedSettles
	m.PresenceDeadPublished = a.presenceDeadPublished
	m.PresenceRederived = a.presenceRederived
	m.PresenceConsults = a.presenceConsults
	m.PresenceBootUnknown = a.presenceBootUnknownLocked()
	m.PresenceRederiveDegraded = a.presenceRederiveDegraded
	m.PresenceRederiveGone = a.presenceRederiveGone
	m.PresenceInterruptedAtReseed = a.presenceInterruptedAtReseed
	m.DeliveryCompactRows = a.compactRowsCum.Load()
	m.DeliveryCompactFails = a.compactFailsCum.Load()
	m.WedgeSuspects = map[string]int64{}
	for k, v := range a.wedgeSuspects {
		m.WedgeSuspects[k] = v
	}
	m.WedgeAborts = a.wedgeAborts
	m.WedgeAbortFailures = a.wedgeAbortFails
	m.WedgeEscalations = a.wedgeEscalations
	m.MaxEventSilenceSeconds = a.maxInFlightSilence.Seconds()
	m.OldestBlockedDeliverySeconds = a.oldestBlockedDelivery.Seconds()
	return m
}

// InFlightDeliveries is the ledger's unresolved delivery count
// (ledgered + admitted + stalled) — design 0055 M4's flip-gate drain
// signal. Promoted/turn-ended/failed rows are resolved from the flip's
// perspective (failed is terminal per attempt; the outbox owns retries).
func (a *Authority) InFlightDeliveries() int64 {
	m := a.Metrics()
	var n int64
	for _, state := range []string{"ledgered", "admitted", "stalled"} {
		n += m.LedgerDepths[state]
	}
	return n
}

// StallStats is one stall-watchdog pass's outcome (US-69.12).
type StallStats struct {
	// Stalled is the number of rows moved admitted→stalled THIS pass.
	Stalled int
	// WakeFailures is the number of wake attempts that errored THIS pass
	// (the escalation signal: wake-only recovery failing).
	WakeFailures int
}

// CheckStalls runs one stall-detection pass: admitted rows older than the
// promotion deadline move to stalled (fsync'd), and the configured Wake
// fires once per newly-stalled row. No-op without a ledger.
func (a *Authority) CheckStalls(ctx context.Context) StallStats {
	if a.ledger == nil {
		return StallStats{}
	}
	wake := a.cfg.Wake
	if wake == nil {
		wake = func(context.Context, string) error { return nil }
	}
	stalled, failures := a.ledger.checkStalls(ctx, wake, time.Now())
	return StallStats{Stalled: stalled, WakeFailures: failures}
}

// SetStoreForTest swaps the store reader (fault-injection support).
func (a *Authority) SetStoreForTest(s StoreReader) { a.cfg.Store = s }

// PlatformDir reports the durable-cursor directory (suspend/resume
// diagnostics and the S1 scenario harness's restart scenarios).
func (a *Authority) PlatformDir() string { return a.cfg.PlatformDir }

// SetParserForTest swaps the parser seam (the #1291 r6 restart-mid-turn
// e2e: a fresh translator instance models the process restarting with an
// empty tool-call memo).
func (a *Authority) SetParserForTest(p EventParser) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.cfg.Parser = p
}

// ParserFailuresForTest exposes the parser-failure counter (the #1291
// r5 shape-drift accounting pin).
func (a *Authority) ParserFailuresForTest() int64 {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.parserFailures
}

// IngestForTest applies a contract event directly, bypassing the parser
// seam (fault-injection + comparator support: the projection fold is
// exercised without dialect fixtures).
func (a *Authority) IngestForTest(evt *abiv1.Event) {
	a.mu.Lock()
	if a.buffering {
		a.pending = append(a.pending, nil)
		a.mu.Unlock()
		return
	}
	// Same harness provenance as Ingest (this shim IS the harness
	// contract entry for tests) — the fold-dead hold lifts here too,
	// and the board turn-end emission site applies identically.
	a.applyHarnessEventLocked(evt)
	a.mu.Unlock()
}

// PublishNotice publishes ONE platform-authored notice part into the
// session's live projection + fanout — the provider-429 retry
// visibility (2026-12-13 incident, tsk-regal-rodeo-pricks): the
// bridge's bounded-retry wait must be visible and intentional on the
// session surface, never a silent hang. The wiring (both harness
// legs) hands this method to the adapters'/admitter's notice sink, so
// every wait "provider rate-limited — retrying in 300s (attempt 2/5)"
// lands as a live part frame.
//
// The event rides EVENT_TYPE_PART_END with the COMPLETE part — the one
// fold that upserts a part WITHOUT fabricating harness state: PART_START
// marks busy (synthetic busy is forbidden — the busy truth is
// harness-attested), the harness boundary (applyHarnessEventLocked)
// never applies to platform-authored events (the anti-#2040
// emission-site rule: no synthetic turn-end emission), and no presence
// ordinals feed from it (the reaction fold counts TOOL parts only).
// Applied via applyLocked: seq-assigned, projected, fanned out — one
// live frame. Never persisted to the harness store: the notice is a
// live-episode signal; the failed attempt's durable record is the
// translation surfaces' failed turn (the sibling story's contract).
// Dropped during the boot buffering window (best-effort live
// telemetry — never disturbs the reseed's seq ordering).
func (a *Authority) PublishNotice(sessionID string, part *abiv1.Part) {
	if a == nil || part == nil || part.GetId() == "" || sessionID == "" {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.buffering {
		return
	}
	a.applyLocked(&abiv1.Event{
		Type:      abiv1.EventType_EVENT_TYPE_PART_END,
		Timestamp: timestamppb.Now(),
		SessionId: sessionID,
		PartId:    part.GetId(),
		Part:      part,
	})
}

const streamBuffer = 256

// SetStallDeadlineForTest shrinks the promotion-stall deadline (the
// fault-injection harness makes a row cross it without waiting 10m).
func (a *Authority) SetStallDeadlineForTest(d time.Duration) {
	if a.ledger != nil {
		a.ledger.mu.Lock()
		a.ledger.deadline = d
		a.ledger.mu.Unlock()
	}
}

// SetAdmissionDeadlineForTest reshapes the LEDGERED admission deadline
// (#1311's fault-injection harness: a negative value makes rows instantly
// past-deadline without sleeping the real 1m window).
func (a *Authority) SetAdmissionDeadlineForTest(d time.Duration) {
	if a.ledger != nil {
		a.ledger.mu.Lock()
		a.ledger.admissionDeadline = d
		a.ledger.mu.Unlock()
	}
}
