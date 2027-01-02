// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package board

// presence.go — design 0073 §3.2 (lease ladder v3, lane 1): the
// ground-truth presence store. agentd is the ONLY writer class (the
// pod-identity publication endpoint upserts through
// PresenceStore.UpsertPresenceRows, row-by-row validation); the engine reads read-only in its
// observation consult (lane 2, board.ladderV3). Store-native by ruling
// (§8.2): the presence publication never rides the event bus — the
// tables ARE the channel, the failure modes of a channel (staleness,
// absence) are first-class read-model inputs, never lost frames.
//
// FRESHNESS SEMANTICS (§3.3, red-team F5): published_at is stamped by
// the STORE at write time — the publication POST is the loop's
// attestation ("my fold still holds this cell in this state"), so a
// re-publish legitimately refreshes it and a row the loop stopped
// re-publishing decays to unknown past MidTurnFreshness. The decay is
// a READ-side derivation (EffectiveState) — no background job rewrites
// the row: an unknown-with-last-state-mid_turn row is a measurement
// gap, never a verdict (the anti-false-dead rule; the ladder consult
// owns what it does with it).
//
// Harness classes (§3.4/§3.5): harness='opencode' rows are
// authority-class (R3/R4); harness='pi' rows are diagnostic-class —
// every consult surface here exposes the class and the derived
// authority flag so consumers never need to remember the filter.
// The ONE consult that reads diagnostic rows as evidence without
// promoting the class: decideV3's observed-active deferral (the
// 2026-12-12 incident fix) — a FRESH pi mid_turn attestation holds a
// claimed lease (activity evidence, never ordinals, never due-marks,
// never the dead-evidence reclaim); everything else filters on
// Authority exactly as designed.

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/lenaxia/llmsafespaces/pkg/agent"
	"github.com/lenaxia/llmsafespaces/pkg/agentd"
	"github.com/lenaxia/llmsafespaces/pkg/shortid"
)

// Presence state vocabulary (§3.2). PresenceStateUnknown is the boot
// rule's shape (§3.4): post-restart rows re-publish unknown until
// re-derivation from the durable harness event log completes — never a
// false idle/dead without evidence.
const (
	PresenceStateMidTurn      = "mid_turn"
	PresenceStateSuspendedAsk = "suspended_ask"
	PresenceStateIdle         = "idle"
	PresenceStateDead         = "dead"
	PresenceStateUnknown      = "unknown"
)

// Harness authority classes (§3.4). The vocabulary DERIVES from the
// ONE harness registry (#2222 gap 3 — no second spelling to drift);
// authority classification stays a board-local fact: opencode rows
// are authority-class (R3/R4), every other harness is
// diagnostic-class until its consult semantics earn otherwise.
const (
	PresenceHarnessOpencode = string(agent.AgentTypeOpenCode)
	PresenceHarnessPi       = string(agent.AgentTypePi)
)

// Ladder-v3 presence clocks (design 0073 §3.3/§8; deploy-tunable knobs
// ride EngineConfig — these are the code defaults):
//
//   - PresenceFreshness (MidTurnFreshness): a mid_turn/suspended_ask
//     row whose published_at is older decays to UNKNOWN at read time
//     (the loop stopped attesting). Default ~5m (3× the 60s re-publish
//     period + fold lag, the design's arithmetic).
//   - PresenceChannelStaleAfter: the channel row goes stale past this
//     age (≥ ~2 missed 30s beats + poll slack) — the channel-down
//     signal (§8.1).
//   - ChannelDownEscalation: rows frozen by a channel-down escalate to
//     pending_input (origin stale_presence) at this age past the last
//     beat — one value everywhere (red-team F6): never silent, never a
//     kill, never forever.
//   - MidTurnCeiling: a FRESH mid_turn row whose turn_started_at is
//     older escalates origin stuck_turn (the owner question —
//     activity-without-progress is never a silent wedge and never a
//     silent re-pool).
//   - MidTurnStaleEscalation: a stale (loop-dead) mid_turn row
//     escalates origin stale_presence at this age past published_at.
//   - AskEpisodeCap: ask-resolution cycles per session (one board
//     worker per claim, R9 — per-session IS per-claim-epoch) before
//     the pendingCoupling escalates origin ask_loop instead of
//     re-arming.
const (
	PresenceFreshnessDefault      = 5 * time.Minute
	PresenceChannelStaleAfterDef  = 90 * time.Second
	ChannelDownEscalationDefault  = 2 * time.Hour
	MidTurnCeilingDefault         = 4 * time.Hour
	MidTurnStaleEscalationDefault = 2 * time.Hour
	AskEpisodeCapDefault          = 3
	presenceReadBatchSize         = 512
	presenceSessionIDMaxLen       = 128
	presenceAgentdInstanceMaxLen  = 256
	presenceGenerationMaxLen      = 256
)

// ErrPresenceBatchTooLarge refuses an oversized publication (the
// agentd publisher batches per tick; a batch past the cap is a wire
// drift, never a silent truncation).
var ErrPresenceBatchTooLarge = errors.New("board: presence publication batch exceeds cap")

// ErrPresenceWireDrift marks a wire-vocabulary refusal — the CALLER's
// payload is out of contract (the 400 class: a publication whose rows
// are ALL refused, or UpsertPresence's single-error view of any
// refusal). Everything else the store returns
// is a platform failure (the 500 class the publisher loop retries next
// tick): the endpoint must never misreport a DB outage as agent drift.
var ErrPresenceWireDrift = errors.New("board: presence wire drift")

// PresenceRowIn is ONE session's published facts — the wire shape the
// agentd publisher posts. published_at is NOT carried: the store stamps
// it at write time (the POST is the attestation — the one clock domain
// the freshness read trusts).
type PresenceRowIn struct {
	SessionID     string     `json:"sessionId"`
	State         string     `json:"state"`
	StateSince    time.Time  `json:"stateSince"`
	TurnStartedAt *time.Time `json:"turnStartedAt,omitempty"`
	LastFrameAt   *time.Time `json:"lastFrameAt,omitempty"`
	ReactionSeq   int64      `json:"reactionSeq"`
	TurnSeq       int64      `json:"turnSeq"`
	AskEpisodes   int        `json:"askEpisodes"`
	Harness       string     `json:"harness"`
}

// PresenceChannelIn is the publisher's channel heartbeat (one per
// workspace per ~30s).
type PresenceChannelIn struct {
	AgentdInstance    string `json:"agentdInstance"`
	SessionsPublished int    `json:"sessionsPublished"`
	// HarnessGeneration identifies the supervised harness child run
	// (opencode/pi) this publisher is attached to — opaque, new on every
	// child respawn or container restart, UNCHANGED across a sidecar-only
	// restart (migration 000076). Stamped on every session row this
	// publication lands and on the channel row; the chain reconcile's
	// same-generation leg (resume_reconcile.go) matches a row's
	// generation to the channel's CURRENT one. Empty = an older publisher
	// or no generation observed yet: the columns land NULL (no evidence,
	// never life).
	HarnessGeneration string `json:"harnessGeneration,omitempty"`
	// HarnessGenerationUptimeSeconds is the generation's age at
	// publication; the store renders its start instant in ITS clock
	// (write time minus age — the one-clock rule published_at follows).
	HarnessGenerationUptimeSeconds *int64 `json:"harnessGenerationUptimeSeconds,omitempty"`
}

// PresenceRow is one stored row with the read model's derivations.
type PresenceRow struct {
	SessionID      string
	WorkspaceID    string
	State          string
	StateSince     time.Time
	TurnStartedAt  *time.Time
	LastFrameAt    *time.Time
	ReactionSeq    int64
	TurnSeq        int64
	AskEpisodes    int
	Harness        string
	AgentdInstance string
	PublishedAt    time.Time
	// Phrase is the session's platform address (session_index.short_id
	// — the id space the frontend joins on), joined at read time by the
	// phrase-joined read surfaces (issue #2151 Option 5: "phrase join
	// via session_index" is part of the ONE PresenceStore seam). Empty
	// when the index has no live row for the session (unknown harness
	// id, pre-backfill short_id, or deleted — the DEGRADE shape, never
	// a mint: reads never create index rows).
	Phrase string
	// EffectiveState is the read model's verdict on this row: the
	// stored state when fresh, UNKNOWN for mid_turn/suspended_ask rows
	// past the freshness bound (the loop stopped attesting — §3.3).
	// idle/dead/unknown are stable under staleness (a settle is
	// terminal until a new turn; §8.4).
	EffectiveState string
	// Authority reports whether this row's class may carry R3/R4
	// authority (harness='opencode' — the §3.4 scoping; pi rows are
	// diagnostic only, consults filter on this flag — the one
	// exception is the observed-active deferral, which keys on the
	// class deliberately: ladder_v3.go's incident arm).
	Authority bool
}

// Fresh reports whether the row's publication is inside the freshness
// bound (the loop's attestation age).
func (r PresenceRow) Fresh(freshness time.Duration, now time.Time) bool {
	return now.Sub(r.PublishedAt) <= freshness
}

// PresenceChannelState is the per-workspace channel row with the
// staleness derivation.
type PresenceChannelState struct {
	WorkspaceID       string
	LastBeatAt        time.Time
	AgentdInstance    string
	SessionsPublished int
	// Stale: the channel row exists and its last beat is past the
	// staleness bound — the channel-down signal (§8.1). A row that
	// never existed reads ok=false, Stale=false: the feature-off shape
	// (the publisher flag is default ON since §11 lane 4, but the pod
	// predates the flip or resolved the kill-switch — absent is not
	// down).
	Stale bool
	// DownEscalationAt is when the channel-down bound fires (last beat
	// + ChannelDownEscalation — the single value, red-team F6). Only
	// meaningful when Stale.
	DownEscalationAt time.Time
}

// PresenceStore is the presence tables' owner: the writer (the
// publication endpoint) and the read model (the observation consult).
type PresenceStore struct {
	pool *pgxpool.Pool
}

// NewPresenceStore constructs the store over the shared board pool.
func NewPresenceStore(pool *pgxpool.Pool) *PresenceStore { return &PresenceStore{pool: pool} }

// validatePresenceRow enforces the wire vocabulary at the writer, ONE
// row at a time: a drifted row is refused loudly (named in the
// publication's per-row errors), never silently half-landed — and never
// allowed to take its valid siblings down with it (UpsertPresenceRows).
func validatePresenceRow(r PresenceRowIn) error {
	if r.SessionID == "" || len(r.SessionID) > presenceSessionIDMaxLen {
		return errors.New("board: presence row sessionId missing or oversized")
	}
	switch r.State {
	case PresenceStateMidTurn, PresenceStateSuspendedAsk, PresenceStateIdle, PresenceStateDead, PresenceStateUnknown:
	default:
		return errors.New("board: presence row state outside vocabulary")
	}
	if r.StateSince.IsZero() {
		return errors.New("board: presence row stateSince required")
	}
	// The vocabulary is the registry's (IsKnownHarness); opencode's
	// const is kept for the authority classification only — a third
	// harness's rows validate without this file learning its name.
	if !agent.IsKnownHarness(agent.AgentType(r.Harness)) {
		return fmt.Errorf("board: presence row harness %q outside vocabulary (known: %s)",
			r.Harness, strings.Join(agent.HarnessTypeNames(), ", "))
	}
	if r.ReactionSeq < 0 || r.TurnSeq < 0 || r.AskEpisodes < 0 {
		return errors.New("board: presence counters negative")
	}
	if (r.State == PresenceStateMidTurn || r.State == PresenceStateSuspendedAsk) && r.TurnStartedAt == nil {
		return errors.New("board: mid_turn/suspended_ask rows require turnStartedAt")
	}
	return nil
}

// PresenceRowError is one refused row of a publication: its position in
// the posted batch, its session id (as posted — possibly empty), and the
// wire-drift refusal text.
type PresenceRowError struct {
	Index     int    `json:"index"`
	SessionID string `json:"sessionId"`
	Error     string `json:"error"`
}

// PresenceUpsertResult reports a publication's per-row outcome: how many
// rows landed and which were refused (wire drift, row by row).
type PresenceUpsertResult struct {
	Applied  int
	Rejected []PresenceRowError
}

// UpsertPresence is UpsertPresenceRows for callers that want one error:
// the valid rows land exactly as UpsertPresenceRows lands them, and any
// refused row surfaces as an ErrPresenceWireDrift-classed error naming
// the first refusal.
func (s *PresenceStore) UpsertPresence(ctx context.Context, workspaceID string, rows []PresenceRowIn, channel PresenceChannelIn) error {
	res, err := s.UpsertPresenceRows(ctx, workspaceID, rows, channel)
	if err != nil {
		return err
	}
	if len(res.Rejected) > 0 {
		return fmt.Errorf("%w: row %d: %s", ErrPresenceWireDrift, res.Rejected[0].Index, res.Rejected[0].Error)
	}
	return nil
}

// UpsertPresenceRows lands one publication: the session rows (idempotent
// upsert keyed on session_id — loss never regresses, §3.6) plus the
// channel heartbeat. published_at is stamped HERE (write time, one
// clock domain); a row the publisher no longer sends simply goes
// stale by this clock. The workspace binding is structural (the
// endpoint's resolved workspace — a pod can never write another
// tenant's presence).
//
// Rows validate INDIVIDUALLY (the 2026-12-30 aacdc929 restart: one
// boot-derived mid_turn row without turnStartedAt refused its whole
// 50-row chunk for ~2 minutes, blacking out the workspace's presence
// and feeding a post-restart reap of a live worker). The valid rows and
// the beat land; each refused row is reported in Rejected. A
// publication whose rows are ALL refused writes nothing and returns
// ErrPresenceWireDrift (with Rejected filled). The batch cap stays a
// whole-publication refusal (the wire contract's bound, not a row fact).
func (s *PresenceStore) UpsertPresenceRows(ctx context.Context, workspaceID string, rows []PresenceRowIn, channel PresenceChannelIn) (PresenceUpsertResult, error) {
	var res PresenceUpsertResult
	if s == nil || s.pool == nil {
		return res, errors.New("board: presence store unwired")
	}
	if workspaceID == "" {
		return res, errors.New("board: presence publication requires workspaceID")
	}
	if len(rows) > agentd.PresencePublicationMaxBatch {
		return res, ErrPresenceBatchTooLarge
	}
	now := time.Now().UTC()
	if channel.HarnessGenerationUptimeSeconds != nil && *channel.HarnessGenerationUptimeSeconds < 0 {
		return res, fmt.Errorf("%w: channel harnessGenerationUptimeSeconds negative", ErrPresenceWireDrift)
	}
	generation := nullableStr(truncStr(channel.HarnessGeneration, presenceGenerationMaxLen))
	var generationStartedAt any
	if channel.HarnessGenerationUptimeSeconds != nil && generation != nil {
		generationStartedAt = now.Add(-time.Duration(*channel.HarnessGenerationUptimeSeconds) * time.Second)
	}
	valid := make([]PresenceRowIn, 0, len(rows))
	for i, r := range rows {
		if err := validatePresenceRow(r); err != nil {
			res.Rejected = append(res.Rejected, PresenceRowError{
				Index: i, SessionID: truncStr(r.SessionID, presenceSessionIDMaxLen), Error: err.Error(),
			})
			continue
		}
		valid = append(valid, r)
	}
	if len(rows) > 0 && len(valid) == 0 {
		// Every row drifted: the caller's payload is out of contract as
		// a whole — the 400 class, nothing written.
		return res, fmt.Errorf("%w: all %d rows refused (first: row %d: %s)",
			ErrPresenceWireDrift, len(rows), res.Rejected[0].Index, res.Rejected[0].Error)
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return res, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	for _, r := range valid {
		if _, err := tx.Exec(ctx, `
			INSERT INTO session_presence
				(session_id, workspace_id, state, state_since, turn_started_at, last_frame_at,
				 reaction_seq, turn_seq, ask_episodes, harness, agentd_instance, published_at, harness_generation)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13)
			ON CONFLICT (session_id) DO UPDATE SET
				workspace_id = EXCLUDED.workspace_id,
				state = EXCLUDED.state,
				state_since = EXCLUDED.state_since,
				turn_started_at = EXCLUDED.turn_started_at,
				last_frame_at = EXCLUDED.last_frame_at,
				reaction_seq = EXCLUDED.reaction_seq,
				turn_seq = EXCLUDED.turn_seq,
				ask_episodes = EXCLUDED.ask_episodes,
				harness = EXCLUDED.harness,
				agentd_instance = EXCLUDED.agentd_instance,
				published_at = EXCLUDED.published_at,
				harness_generation = EXCLUDED.harness_generation`,
			r.SessionID, workspaceID, r.State, r.StateSince.UTC(), nullableTime(r.TurnStartedAt),
			nullableTime(r.LastFrameAt), r.ReactionSeq, r.TurnSeq, r.AskEpisodes, r.Harness,
			truncStr(channel.AgentdInstance, presenceAgentdInstanceMaxLen), now, generation); err != nil {
			return PresenceUpsertResult{}, err
		}
	}
	instance := truncStr(channel.AgentdInstance, presenceAgentdInstanceMaxLen)
	if _, err := tx.Exec(ctx, `
		INSERT INTO presence_channels (workspace_id, last_beat_at, agentd_instance, sessions_published,
			harness_generation, harness_generation_started_at)
		VALUES ($1, $2, $3, $4, $5, $6)
		ON CONFLICT (workspace_id) DO UPDATE SET
			last_beat_at = EXCLUDED.last_beat_at,
			agentd_instance = EXCLUDED.agentd_instance,
			sessions_published = EXCLUDED.sessions_published,
			harness_generation = EXCLUDED.harness_generation,
			-- The start instant is fixed per generation: keep the FIRST
			-- rendering for the same generation (each beat re-derives it
			-- from a whole-second age plus transport latency, so a later
			-- rendering only drifts later).
			harness_generation_started_at = CASE
				WHEN presence_channels.harness_generation IS NOT DISTINCT FROM EXCLUDED.harness_generation
				     AND presence_channels.harness_generation_started_at IS NOT NULL
				     AND EXCLUDED.harness_generation_started_at IS NOT NULL
				THEN LEAST(presence_channels.harness_generation_started_at, EXCLUDED.harness_generation_started_at)
				ELSE EXCLUDED.harness_generation_started_at END`,
		workspaceID, now, instance, len(valid), generation, generationStartedAt); err != nil {
		return PresenceUpsertResult{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return PresenceUpsertResult{}, err
	}
	res.Applied = len(valid)
	return res, nil
}

func nullableTime(t *time.Time) any {
	if t == nil || t.IsZero() {
		return nil
	}
	return t.UTC()
}

func nullableStr(v string) any {
	if v == "" {
		return nil
	}
	return v
}

func truncStr(v string, max int) string {
	if len(v) <= max {
		return v
	}
	return v[:max]
}

// presencePhraseJoin is the read-side phrase resolution every lane-4b
// read shares: session_index's live row for the session (deleted rows
// resolve to no phrase — a deleted session has no frontend pill to
// address). The probe keys on the index's PRIMARY KEY
// (workspace_id, session_id); the uuid→text cast rides the PRESENCE
// side of the predicate so the index stays usable.
const presencePhraseJoin = `
	LEFT JOIN session_index si
	       ON si.workspace_id = sp.workspace_id::text
	      AND si.session_id = sp.session_id
	      AND si.deleted_at IS NULL`

// snapshotPresenceRows reads every presence row of one workspace with
// the freshness derivation applied (EffectiveState) and the phrase
// joined (the flight's one-SQL-read shape — issue #2151 Option 5).
func (s *PresenceStore) snapshotPresenceRows(ctx context.Context, workspaceID string, freshness time.Duration, now time.Time) ([]PresenceRow, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT sp.session_id, sp.workspace_id::text, sp.state, sp.state_since, sp.turn_started_at, sp.last_frame_at,
		       sp.reaction_seq, sp.turn_seq, sp.ask_episodes, sp.harness, sp.agentd_instance, sp.published_at,
		       COALESCE(si.short_id, '')
		FROM session_presence sp`+presencePhraseJoin+`
		WHERE sp.workspace_id=$1`, workspaceID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]PresenceRow, 0, presenceReadBatchSize)
	for rows.Next() {
		var r PresenceRow
		var turnStart, lastFrame *time.Time
		if err := rows.Scan(&r.SessionID, &r.WorkspaceID, &r.State, &r.StateSince, &turnStart, &lastFrame,
			&r.ReactionSeq, &r.TurnSeq, &r.AskEpisodes, &r.Harness, &r.AgentdInstance, &r.PublishedAt, &r.Phrase); err != nil {
			return nil, err
		}
		r.TurnStartedAt, r.LastFrameAt = turnStart, lastFrame
		r.EffectiveState = effectivePresenceState(r.State, r.PublishedAt, freshness, now)
		r.Authority = r.Harness == PresenceHarnessOpencode
		out = append(out, r)
	}
	return out, rows.Err()
}

// effectivePresenceState is the freshness decay (§3.3): mid_turn and
// suspended_ask rows decay to unknown past the bound — the loop
// stopped attesting, and unknown never renews, never defers, and
// (anti-false-dead) never wedges. idle/dead/unknown are stable under
// staleness: a settle is terminal until a new turn, and a new turn's
// absence of publication is the same stale row (§8.4).
func effectivePresenceState(state string, publishedAt time.Time, freshness time.Duration, now time.Time) string {
	switch state {
	case PresenceStateMidTurn, PresenceStateSuspendedAsk:
		if now.Sub(publishedAt) > freshness {
			return PresenceStateUnknown
		}
	}
	return state
}

// EffectivePresenceState is exported for the consult surfaces (and the
// pins): the read model's verdict for one stored state.
func EffectivePresenceState(state string, publishedAt time.Time, freshness time.Duration, now time.Time) string {
	return effectivePresenceState(state, publishedAt, freshness, now)
}

// PresenceSnapshot is one workspace's full presence read: the session
// rows (freshness-derived) and the channel state.
type PresenceSnapshot struct {
	WorkspaceID string
	Rows        []PresenceRow
	Channel     PresenceChannelState
}

// Snapshot reads one workspace's presence truth with every derivation
// applied (freshness decay, channel staleness).
func (s *PresenceStore) Snapshot(ctx context.Context, workspaceID string, freshness, channelStaleAfter, channelEscalation time.Duration, now time.Time) (PresenceSnapshot, error) {
	if s == nil || s.pool == nil {
		return PresenceSnapshot{}, errors.New("board: presence store unwired")
	}
	rows, err := s.snapshotPresenceRows(ctx, workspaceID, freshness, now)
	if err != nil {
		return PresenceSnapshot{}, err
	}
	ch, err := s.ChannelState(ctx, workspaceID, channelStaleAfter, channelEscalation, now)
	if err != nil {
		return PresenceSnapshot{}, err
	}
	return PresenceSnapshot{WorkspaceID: workspaceID, Rows: rows, Channel: ch}, nil
}

// ChannelState reads the channel row with the staleness derivation.
// ok=false (no row) is the feature-off shape: NOT stale, NOT down.
// Reads over the store's own pool — NEVER call this from code that is
// already holding a board-pool transaction (stampLadderNudgeTx et al.
// learned this the hard way, issue #2535: a held Begin() plus this
// acquiring a second connection from the SAME pool deadlocks the pool
// once concurrent callers >= MaxConns, with no deadline on the
// acquire). A caller inside a transaction must use ChannelStateQ with
// the caller's own tx instead.
func (s *PresenceStore) ChannelState(ctx context.Context, workspaceID string, staleAfter, escalation time.Duration, now time.Time) (PresenceChannelState, error) {
	if s == nil || s.pool == nil {
		return PresenceChannelState{}, errors.New("board: presence store unwired")
	}
	return s.ChannelStateQ(ctx, poolQ{s.pool}, workspaceID, staleAfter, escalation, now)
}

// ChannelStateQ is ChannelState over an explicit Queryer: pass
// poolQ{pool} for a standalone read, or txQ{tx} to ride a transaction
// the caller already holds on the SAME underlying pool — the #2535
// fix's whole point. The staleness derivation is identical either
// way; only the connection source changes.
func (s *PresenceStore) ChannelStateQ(ctx context.Context, q Queryer, workspaceID string, staleAfter, escalation time.Duration, now time.Time) (PresenceChannelState, error) {
	var ch PresenceChannelState
	var instance *string
	err := q.QueryRow(ctx, `
		SELECT workspace_id::text, last_beat_at, agentd_instance, sessions_published
		FROM presence_channels WHERE workspace_id=$1`, workspaceID).
		Scan(&ch.WorkspaceID, &ch.LastBeatAt, &instance, &ch.SessionsPublished)
	if errors.Is(err, pgx.ErrNoRows) {
		return PresenceChannelState{WorkspaceID: workspaceID}, nil
	}
	if err != nil {
		return PresenceChannelState{}, err
	}
	if instance != nil {
		ch.AgentdInstance = *instance
	}
	ch.Stale = now.Sub(ch.LastBeatAt) > staleAfter
	ch.DownEscalationAt = ch.LastBeatAt.Add(escalation)
	return ch, nil
}

// RowForAssignee resolves one assignee ref (raw harness id OR platform
// phrase) to its presence row — the pendingCoupling's ask-episode
// consult shape (the same phrase→raw resolution every board comms seam
// rides). ok=false: no row (the session never published — the
// feature-off shape; the caller keeps today's behavior verbatim).
//
// Reads over the store's own pool. NEVER call this from code already
// holding a board-pool transaction (issue #2535: busyBeltRowVeto's use
// of this from inside rc1Reclaims' open sweep transaction was exactly
// this bug's fourth live instance — a held Begin() plus this acquiring
// one or two more connections from the SAME pool). A caller inside a
// transaction must use RowForAssigneeQ with the caller's own tx
// instead.
func (s *PresenceStore) RowForAssignee(ctx context.Context, workspaceID, assigneeSession string, freshness time.Duration, now time.Time) (PresenceRow, bool, error) {
	if s == nil || s.pool == nil {
		return PresenceRow{}, false, errors.New("board: presence store unwired")
	}
	return s.RowForAssigneeQ(ctx, poolQ{s.pool}, workspaceID, assigneeSession, freshness, now)
}

// RowForAssigneeQ is RowForAssignee over an explicit Queryer: pass
// poolQ{pool} for a standalone read, or txQ{tx} to ride a transaction
// the caller already holds on the SAME underlying pool — the #2535
// fix's whole point. Both internal reads (the phrase resolution via
// LookupSessionIDByPhrase, which accepts any PhraseQueryer — Queryer
// satisfies it structurally — and the session_presence row read) ride
// the SAME passed-in connection.
func (s *PresenceStore) RowForAssigneeQ(ctx context.Context, q Queryer, workspaceID, assigneeSession string, freshness time.Duration, now time.Time) (PresenceRow, bool, error) {
	raw := assigneeSession
	if shortid.IsShortIDForm(assigneeSession) {
		resolved, err := LookupSessionIDByPhrase(ctx, q, workspaceID, assigneeSession)
		if err != nil {
			return PresenceRow{}, false, err
		}
		if resolved == "" {
			return PresenceRow{}, false, nil
		}
		raw = resolved
	}
	var r PresenceRow
	var turnStart, lastFrame *time.Time
	err := q.QueryRow(ctx, `
		SELECT session_id, workspace_id::text, state, state_since, turn_started_at, last_frame_at,
		       reaction_seq, turn_seq, ask_episodes, harness, agentd_instance, published_at
		FROM session_presence WHERE session_id=$1`, raw).
		Scan(&r.SessionID, &r.WorkspaceID, &r.State, &r.StateSince, &turnStart, &lastFrame,
			&r.ReactionSeq, &r.TurnSeq, &r.AskEpisodes, &r.Harness, &r.AgentdInstance, &r.PublishedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return PresenceRow{}, false, nil
	}
	if err != nil {
		return PresenceRow{}, false, err
	}
	r.TurnStartedAt, r.LastFrameAt = turnStart, lastFrame
	r.EffectiveState = effectivePresenceState(r.State, r.PublishedAt, freshness, now)
	r.Authority = r.Harness == PresenceHarnessOpencode
	return r, true, nil
}

// PresenceDeltaRow is one row of the presence watcher's watermark read
// (issue #2151 Option 5, lane 4b — the delta leg): every presence row
// whose publication advanced past the watermark, with the phrase joined
// and the transition-detection inputs (state, state_since, turn_seq)
// the watcher diffs on. A re-published unchanged row appears here (the
// publication IS the loop's attestation); the WATCHER's diff decides
// whether it carries a transition — the store never editorializes.
type PresenceDeltaRow struct {
	SessionID   string // the raw harness id (the publisher's key)
	WorkspaceID string
	State       string
	StateSince  time.Time
	TurnSeq     int64
	PublishedAt time.Time
	Harness     string
	// Phrase is session_index.short_id for the session ("" when the
	// index has no live row — the degrade shape; the watcher's
	// emission falls back to its LRU and then to the deprecated
	// harness-keyed frame, never a mint).
	Phrase string
}

// PresenceWatchBatch caps one watermark read (the poll is one indexed
// query per replica per 2s). The value is EXPORTED because the
// watcher's seed drain reads the SAME number — a batch that comes
// back FULL means the fleet read is incomplete and the watcher's seed
// must keep draining (issue #2151 lane 4b review finding 1: a
// truncated seed would re-classify the tail as NEW sessions on the
// next poll and flood the frontend with unread marks on every API
// restart past 4096 rows) — one value everywhere so the store's LIMIT
// and the watcher's drain detector can never drift. The drain's
// termination is bounded by the writer: one publication POST carries
// at most PresencePublicationMaxBatch (1024) rows under one store
// stamp, so >PresenceWatchBatch rows can never share a published_at
// — every full batch strictly advances the watermark, the drain is
// finite, and a short batch proves the fleet read complete.
const PresenceWatchBatch = 4096

// RowsPublishedSince is the watcher's ONE watermark poll: every row
// whose published_at is past the watermark, phrase-joined, ordered by
// publication (the watermark advances monotonically with the last row
// seen; equal-timestamp stragglers are re-read harmlessly — the
// watcher's diff no-ops rows it has already classified).
func (s *PresenceStore) RowsPublishedSince(ctx context.Context, watermark time.Time) ([]PresenceDeltaRow, error) {
	if s == nil || s.pool == nil {
		return nil, errors.New("board: presence store unwired")
	}
	rows, err := s.pool.Query(ctx, `
		SELECT sp.session_id, sp.workspace_id::text, sp.state, sp.state_since,
		       sp.turn_seq, sp.published_at, sp.harness, COALESCE(si.short_id, '')
		FROM session_presence sp`+presencePhraseJoin+`
		WHERE sp.published_at > $1
		ORDER BY sp.published_at
		LIMIT $2`, watermark, PresenceWatchBatch)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]PresenceDeltaRow, 0, 64)
	for rows.Next() {
		var r PresenceDeltaRow
		if err := rows.Scan(&r.SessionID, &r.WorkspaceID, &r.State, &r.StateSince,
			&r.TurnSeq, &r.PublishedAt, &r.Harness, &r.Phrase); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}
