// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package board

// generation_health.go — the empty-turn circuit breaker's platform arm
// (2026-12-13 provider-exhaustion incident). Detection is agentd-side
// (the harness folds count consecutive zero-part assistant turns per
// session — the surface the incident's four empty turns were invisible
// on); the POLICY is platform-side: when the breaker fires, the
// worker's report lands here and the CAUSE-CLASS-TO-POLICY map decides
// the claim's fate (the design review's refinement 1 — a retryable
// capacity error must NOT escalate to the terminus):
//
//	retryable (429 WITH a Retry-After signal, e.g. the incident's
//		"No deployments available … Try again in 300 seconds")
//		→ COOLDOWN: the ReportThrottle-shaped requeue (§4.4 — the board's
//		existing 429 machinery): backlog + cooldown_until=Retry-After +
//		the project slot cooldown, the claim's attempt increment rolled
//		back — attempts preserved, the engine re-claims after the window.
//		Cause recorded (audit event payload: class, policy, retry window,
//		the verbatim).
//	persistent (exhaustion RECURRING after a cooldown episode — a prior
//		generation_unhealthy event for the task exists)
//		→ ESCALATE: pending_input origin provider_unhealthy, the typed
//		condition "provider/generation unhealthy: <last provider error>"
//		as the wait reason — the claim lifecycle suspends, attempts stop
//		burning, the manager's pending_input exits remain the ways forward.
//	unresolvable (model/config resolution — the spawn-refusal class,
//		sibling story's policy) and unknown (everything else, including
//		the bare quota-429 the sibling harness story fails fast)
//		→ ESCALATE (never terminus).
//
// The subscriber-wake discipline rides the same payload: only the
// ESCALATE policy's audit event wakes board subscriptions (the matcher
// classifies on it) — a self-healing cooldown blip stays quiet.
//
// Why escalation parks (and not a merely-recorded event): a
// pending_input row suspends the claim lifecycle (depose.go's guard
// and the re-claim ladder both refuse) — attempts STOP BURNING the
// moment the breaker escalates, instead of the incident's shape
// (lease-quiet, re-claim, +1 attempt, another empty turn, four stories
// failed with empty overlays). The typed condition is the escalation's
// CAUSE: the waiting section renders wait_reason verbatim, so the
// owner question carries its own diagnosis and the pending_input exits
// (the manager's resume / requeue) remain the only ways forward.
//
// Idempotence: the audit event is deterministic per claim episode
// (task + claim token) — a re-trip on the same episode is an
// ON CONFLICT no-op; the row UPDATE is guarded on the same claim token,
// so a report that lands AFTER a re-claim can never park the NEW
// episode with the OLD one's verdict. A report for a session with no
// claimable row (user chats, already-parked rows, terminal stages)
// is acted=false — a no-op, never an error: the breaker fires at the
// trip boundary only, the platform is the arbiter of what holds a
// claim.

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/lenaxia/llmsafespaces/pkg/session"
)

// ActionGenerationUnhealthy is the breaker's board event action: one
// row per claim episode whose worker produced N consecutive zero-part
// assistant turns (the attempt ledger records WHY the episode stalled,
// not just that it did).
const ActionGenerationUnhealthy = "generation_unhealthy"

// GenerationUnhealthyCausePrefix is the typed condition's prefix (the
// AC's shape: "provider/generation unhealthy: <last provider error>").
const GenerationUnhealthyCausePrefix = "provider/generation unhealthy: "

// GenerationUnhealthyCauseDefault is the cause suffix when the harness
// folds observed no provider error text (the silent empty-completion
// shape — some gateways answer an exhausted backend with a 200 and an
// empty body).
const GenerationUnhealthyCauseDefault = "generation produced no content (empty assistant turn)"

// generationCauseMaxBytes bounds the machine-composed wait reason (the
// textguard's wait_reason cap — the column itself is uncapped TEXT,
// the house posture for guarded prose).
const generationCauseMaxBytes = 512

// ErrGenerationWireDrift is the wire-vocabulary refusal (the presence
// arm's posture): the POST body is out of contract.
var ErrGenerationWireDrift = errors.New("board: generation-unhealthy report out of wire contract")

// --- The cause-class-to-policy map (design review refinement 1) -------------

// GenerationCauseClass is the classified cause of a breaker trip: the
// verbatim provider error mapped onto the board's 429 vocabulary.
type GenerationCauseClass string

const (
	// GenerationCauseRetryable: a capacity 429 carrying a Retry-After
	// signal ("Try again in 300 seconds") — cooldown, never escalate.
	GenerationCauseRetryable GenerationCauseClass = "retryable"
	// GenerationCauseUnresolvable: model/config resolution failure —
	// the spawn-refusal class (the sibling spawn story's policy); what
	// reaches the breaker escalates (a cooldown cannot fix a bad id).
	GenerationCauseUnresolvable GenerationCauseClass = "unresolvable"
	// GenerationCauseUnknown: everything else — the bare quota-429 (the
	// sibling harness story fails quota-429s fast, so one that reaches
	// this map already escaped bounded retry), 5xx, the silent empty
	// completion. Escalate (never terminus).
	GenerationCauseUnknown GenerationCauseClass = "unknown"
)

// GenerationPolicy is the map's applied policy for one trip.
type GenerationPolicy string

const (
	// GenerationPolicyCooldown: the ReportThrottle-shaped requeue —
	// backlog + Retry-After cooldown, attempts preserved.
	GenerationPolicyCooldown GenerationPolicy = "cooldown"
	// GenerationPolicyEscalate: the pending_input park with cause.
	GenerationPolicyEscalate GenerationPolicy = "escalate"
	// GenerationPolicySpawnRefusal: the unresolvable class's policy —
	// implemented spawn-side by the sibling story (spawn refuses the
	// unresolvable model before a session exists); a trip that REACHES
	// the breaker escalates the live claim instead. The class is
	// recorded so the ledger shows why neither cooldown nor a plain
	// unknown-escalation applies.
	GenerationPolicySpawnRefusal GenerationPolicy = "spawn_refusal"
)

// GenerationRetryAfterDefault is the cooldown applied when a retryable
// 429 carries the retry SIGNAL but no parseable window (the incident's
// own default: "Try again in 300 seconds").
const GenerationRetryAfterDefault = 300 * time.Second

// generationRetryAfterCap bounds a parsed hint (a broken or hostile
// gateway must not park a claim for a day).
const generationRetryAfterCap = time.Hour

// generationUnresolvableMarkers are the config/model-resolution shapes:
// a cooldown cannot fix them, so they classify unresolvable before the
// retryable scan (a "not found" with a retry hint is still a bad id).
var generationUnresolvableMarkers = []string{
	"model not found",
	"no such model",
	"unknown model",
	"model_not_found",
	"not found",
	"invalid model",
	"does not exist",
}

// retryAfterHint parses the provider's own retry window out of the
// verbatim error — the incident's "Try again in 300 seconds", the
// Retry-After header echoed in prose ("retry-after: 45", "retry after
// 120 seconds"). Returns 0 when no window is stated.
func retryAfterHint(verbatim string) time.Duration {
	low := strings.ToLower(verbatim)
	for _, key := range []string{"try again in", "retry after", "retry-after:"} {
		i := strings.Index(low, key)
		if i < 0 {
			continue
		}
		rest := low[i+len(key):]
		num := ""
		for _, r := range rest {
			if r >= '0' && r <= '9' {
				num += string(r)
				continue
			}
			if num != "" {
				break
			}
		}
		if num == "" {
			continue
		}
		n, err := strconv.Atoi(num)
		if err != nil || n <= 0 {
			continue
		}
		d := time.Duration(n) * time.Second
		if d > generationRetryAfterCap {
			d = generationRetryAfterCap
		}
		return d
	}
	return 0
}

// hasRetrySignal reports the retry SIGNAL without a parseable window
// ("try again"/"retry-after" present) — the default window applies.
func hasRetrySignal(low string) bool {
	return strings.Contains(low, "try again") || strings.Contains(low, "retry-after") || strings.Contains(low, "retry after")
}

// isCapacity429 reports the capacity/pressure marker class (429 or its
// prose synonyms) — the retryable candidate.
func isCapacity429(low string) bool {
	return strings.Contains(low, "429") || strings.Contains(low, "rate limit") || strings.Contains(low, "too many requests")
}

// isUnresolvable reports the config/model-resolution class.
func isUnresolvable(low string) bool {
	for _, m := range generationUnresolvableMarkers {
		if strings.Contains(low, m) {
			return true
		}
	}
	return false
}

// ClassifyGenerationCause maps the verbatim provider error onto the
// cause-class-to-policy map. Conservative by construction: only a
// capacity 429 WITH a Retry-After signal is retryable; unresolvable
// outranks it (a bad model id with a retry hint is still a bad id);
// everything else — including the bare quota-429 without a hint — is
// unknown. The returned duration is the cooldown window (retryable
// only; 0 otherwise) and the policy is the map's verdict for the
// CLASS — the record path overrides cooldown→escalate when the
// exhaustion has already persisted across a cooldown episode.
func ClassifyGenerationCause(verbatim string) (GenerationCauseClass, GenerationPolicy, time.Duration) {
	low := strings.ToLower(verbatim)
	if isUnresolvable(low) {
		return GenerationCauseUnresolvable, GenerationPolicySpawnRefusal, 0
	}
	// A provider POLICY refusal is permanent for the request (2026-12-27
	// aacdc929), whatever status shape wraps it: never a cooldown retry.
	if session.IsProviderPolicyRefusal("", verbatim) {
		return GenerationCauseUnknown, GenerationPolicyEscalate, 0
	}
	if isCapacity429(low) {
		if d := retryAfterHint(verbatim); d > 0 {
			return GenerationCauseRetryable, GenerationPolicyCooldown, d
		}
		if hasRetrySignal(low) {
			return GenerationCauseRetryable, GenerationPolicyCooldown, GenerationRetryAfterDefault
		}
	}
	return GenerationCauseUnknown, GenerationPolicyEscalate, 0
}

// GenerationUnhealthyOutcome is one report's applied verdict: whether
// a live claim was acted on, and which policy the map chose.
type GenerationUnhealthyOutcome struct {
	// Acted: a live claim was resolved and the policy applied. false
	// covers every no-op (no claim, already parked/event-wait, a
	// stale-episode report after a re-claim).
	Acted bool `json:"acted"`
	// Class is the verbatim error's cause class.
	Class GenerationCauseClass `json:"class"`
	// Policy is the applied policy (cooldown | escalate).
	Policy GenerationPolicy `json:"policy"`
}

// GenerationUnhealthyIn is one breaker trip's wire body.
type GenerationUnhealthyIn struct {
	// SessionID is the harness session that produced the empty turns
	// (the platform resolves the claim by assignee).
	SessionID string `json:"sessionId"`
	// ConsecutiveEmptyTurns is the breaker's observed streak at trip
	// time (>= 1).
	ConsecutiveEmptyTurns int `json:"consecutiveEmptyTurns"`
	// LastProviderError is the last observed provider error text,
	// VERBATIM ("" when the harness saw none).
	LastProviderError string `json:"lastProviderError"`
}

// GenerationCause composes the typed condition's reason text (the
// prefix + the verbatim error, else the canonical empty-turn reason).
// Machine-composed at the store edge, so it is length-bounded here
// rather than guarded at a verb.
func GenerationCause(lastProviderError string) string {
	suffix := lastProviderError
	if suffix == "" {
		suffix = GenerationUnhealthyCauseDefault
	}
	if len(suffix) > generationCauseMaxBytes {
		suffix = suffix[:generationCauseMaxBytes]
	}
	return GenerationUnhealthyCausePrefix + suffix
}

// GenerationStore is the breaker's platform arm over the board pool.
type GenerationStore struct {
	pool      *pgxpool.Pool
	publisher EventPublisher
}

// NewGenerationStore constructs the store over the shared board pool.
func NewGenerationStore(pool *pgxpool.Pool) *GenerationStore {
	return &GenerationStore{pool: pool}
}

// SetEventPublisher installs the post-commit publish hook (the SSE/bus
// plane and, wrapped above it, the subscription matcher). Nil (the
// default) = the report lands in board_events only — the ledger is
// always written, the fan-out is optional. The hook fires for BOTH
// policies: the committed row is truth either way, and the matcher
// classifies the escalate policy ONLY (a self-healing cooldown blip
// publishes — observably — but never wakes a subscriber).
func (s *GenerationStore) SetEventPublisher(p EventPublisher) {
	if s == nil {
		return
	}
	s.publisher = p
}

// validateGenerationReport enforces the wire vocabulary at the writer.
func validateGenerationReport(in GenerationUnhealthyIn) error {
	if in.SessionID == "" {
		return fmt.Errorf("%w: sessionId required", ErrGenerationWireDrift)
	}
	if in.ConsecutiveEmptyTurns < 1 {
		return fmt.Errorf("%w: consecutiveEmptyTurns must be >= 1", ErrGenerationWireDrift)
	}
	return nil
}

// RecordGenerationUnhealthy resolves the assignee's claimed row
// (workspace-scoped — a pod can never act on another tenant's claim)
// and applies the cause-class-to-policy map: retryable 429s on their
// FIRST episode cooldown-requeue (the ReportThrottle shape — attempts
// preserved); recurring exhaustion after a cooldown, unresolvable
// config, and unknown causes escalate the pending_input park with the
// typed condition. Returns the applied verdict; Acted=false covers
// every no-op (no claim, already parked, event-wait rows, a
// stale-episode report after a re-claim). The audit event rides the
// same transaction, deterministic per claim episode, and carries the
// class/policy/cause — the matcher wakes subscriptions on the
// escalate policy only.
func (s *GenerationStore) RecordGenerationUnhealthy(ctx context.Context, workspaceID string, in GenerationUnhealthyIn) (GenerationUnhealthyOutcome, error) {
	if s == nil || s.pool == nil {
		return GenerationUnhealthyOutcome{}, errors.New("board: generation store unwired")
	}
	if workspaceID == "" {
		return GenerationUnhealthyOutcome{}, errors.New("board: generation-unhealthy report requires workspaceID")
	}
	if err := validateGenerationReport(in); err != nil {
		return GenerationUnhealthyOutcome{}, err
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return GenerationUnhealthyOutcome{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var taskID, projectID, claimToken, shortID string
	err = tx.QueryRow(ctx, `
		SELECT t.id, t.project_id, t.claim_token, t.short_id
		FROM tasks t JOIN projects p ON p.id = t.project_id
		WHERE p.target_workspace_id = $1::uuid
		  AND t.assignee_session = $2
		  AND t.stage = 'in_progress'
		  AND t.claim_token IS NOT NULL
		  AND NOT t.paused
		  AND NOT t.pending_input
		  AND t.wait_on IS DISTINCT FROM 'event'
		ORDER BY t.updated_at DESC
		LIMIT 1`,
		workspaceID, in.SessionID).Scan(&taskID, &projectID, &claimToken, &shortID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return GenerationUnhealthyOutcome{}, nil // no claimable row — the no-op posture
		}
		return GenerationUnhealthyOutcome{}, err
	}

	// The map: classify the verbatim, then count this task's PRIOR
	// generation_unhealthy episodes — a retryable cause recurring after
	// a cooldown episode is PERSISTENT exhaustion and escalates.
	class, policy, retryAfter := ClassifyGenerationCause(in.LastProviderError)
	var prior int
	if err := tx.QueryRow(ctx, `
		SELECT count(*) FROM board_events WHERE item_id=$1 AND action=$2`,
		taskID, ActionGenerationUnhealthy).Scan(&prior); err != nil {
		return GenerationUnhealthyOutcome{}, err
	}
	if policy == GenerationPolicyCooldown && prior > 0 {
		class, policy, retryAfter = GenerationCauseRetryable, GenerationPolicyEscalate, 0
	}

	cause := GenerationCause(in.LastProviderError)

	switch policy {
	case GenerationPolicyCooldown:
		// The §4.4 throttle shape: requeue to backlog with the provider's
		// own retry window on BOTH the task and the project's worker
		// slots — the claim's attempt increment rolls back (attempts
		// preserved), the engine re-claims after the window.
		tag, err := tx.Exec(ctx, `
			UPDATE tasks SET stage='backlog', stage_entered_at=now(),
				cooldown_until=now()+make_interval(secs => $2::float8),
				claim_token=NULL, claim_admission=NULL, admission_queued_at=NULL, lease_expires_at=NULL, assignee_session=NULL, implementer_session=NULL,
				claim_incremented_attempts=false, claim_persona=NULL,
				nudge_id=NULL, nudged_at=NULL, last_heartbeat_at=NULL,
				wait_on=NULL, wait_reason=NULL,
				attempts = attempts - CASE WHEN claim_incremented_attempts THEN 1 ELSE 0 END
			WHERE id=$1 AND stage='in_progress' AND claim_token=$3 AND NOT pending_input`,
			taskID, retryAfter.Seconds(), claimToken)
		if err != nil {
			return GenerationUnhealthyOutcome{}, err
		}
		if tag.RowsAffected() == 0 {
			return GenerationUnhealthyOutcome{}, nil // the episode moved underneath the report
		}
		if _, err := tx.Exec(ctx, `
			UPDATE projects SET slot_cooldown_until=now()+make_interval(secs => $2::float8) WHERE id=$1`,
			projectID, retryAfter.Seconds()); err != nil {
			return GenerationUnhealthyOutcome{}, err
		}
		if err := writeTransition(ctx, txQ{tx}, taskID, StageInProgress, StageBacklog, "", Actor{Kind: ActorSystem}); err != nil {
			return GenerationUnhealthyOutcome{}, err
		}
	default:
		// Escalate: the pending_input park — the claim lifecycle
		// suspends, attempts stop burning, the typed condition is the
		// wait reason.
		tag, err := tx.Exec(ctx, `
			UPDATE tasks SET pending_input=true, pending_origin=$4,
				wait_on='user', wait_reason=$2, updated_at=now()
			WHERE id=$1 AND stage='in_progress' AND claim_token=$3 AND NOT pending_input`,
			taskID, cause, claimToken, PendingOriginProviderUnhealthy)
		if err != nil {
			return GenerationUnhealthyOutcome{}, err
		}
		if tag.RowsAffected() == 0 {
			return GenerationUnhealthyOutcome{}, nil // the episode moved underneath the report
		}
	}

	payload := map[string]any{
		"task_id":                 taskID,
		"short_id":                shortID,
		"origin":                  PendingOriginProviderUnhealthy,
		"session_id":              in.SessionID,
		"consecutive_empty_turns": in.ConsecutiveEmptyTurns,
		"last_provider_error":     in.LastProviderError,
		"cause":                   cause,
		"class":                   string(class),
		"policy":                  string(policy),
		"prior_episodes":          prior,
	}
	if retryAfter > 0 {
		payload["retry_after_seconds"] = int(retryAfter.Seconds())
	}
	evtID := "reconciler:generation_unhealthy:" + taskID + ":" + claimToken
	evt, err := recordEventTx(ctx, tx, projectID, evtID, ActionGenerationUnhealthy, "task", taskID,
		Actor{Kind: ActorSystem, Surface: SurfaceReconciler}, payload)
	if err != nil {
		return GenerationUnhealthyOutcome{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return GenerationUnhealthyOutcome{}, err
	}
	// Post-commit publish: the committed view rides the same publisher
	// chain every other board event uses (the matcher's consult and the
	// SSE plane see ONE canonical shape, not a private INSERT).
	if s.publisher != nil {
		s.publisher(evt)
	}
	return GenerationUnhealthyOutcome{Acted: true, Class: class, Policy: policy}, nil
}
