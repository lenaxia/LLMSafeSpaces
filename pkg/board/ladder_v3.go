// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package board

// ladder_v3.go — design 0073 (lease ladder v3, lane 2): the engine-side
// presence consult behind board.ladderV3. EVERYTHING in this file is
// inert unless the flag is armed AND the workspace's presence channel
// is observed fresh (the F8 coverage gate, §11 lane 3) — v3-off runs
// today's graph verbatim (reconciler.go's v2 arms untouched), and a
// v3-on workspace whose channel went stale falls back to the v2 graph
// too, so the v3-on/publisher-off skew can never re-create the
// 2026-10-29 mid-tool false-wedge.
//
// THE CONSULT (§3.4, replacing the three-exhaust-legs composition):
// the sweep reads session_presence read-only — per-assignee rows keyed
// by the RAW harness id and the wire phrase alike (the same resolution
// every board comms seam rides) — and decides each lease-due victim
// from the published facts: state (freshness-derived), reaction_seq
// (the store-native ordinal answer), harness class. The exhaustive
// legs the consult REPLACES (busy map, movement frames, index counts)
// stay advisory in the v2 source and demote fully in lane 3.
//
// THE DECISION ORDER (§7, composed — see decideV3): deferrals first
// (mid_turn / suspended_ask, R4 — audited freeze-class writes), then
// the response channel (R1, quantum rule), the no-advance budget
// (#2044, widened), the reaction rung (R3, re-sourced to the store
// ordinal with the F4 rule: a tool-answered sentinel never converts
// to a wedge verdict — it routes to the stuck_turn escalation), the
// dead-evidence reclaim, the platform-observed-active deferral for
// diagnostic-class rows (the 2026-12-12 incident fix — a fresh pi
// mid_turn attestation holds the claim; activity evidence, not
// heartbeat cadence), then the quiet arms (nudge with the
// stamp-time ordinal anchor / wedge / wall-clock).
//
// THE ADVANCE CLOCK (§1 R2 / the #2043 re-key): last_advance_at keys
// on stage transitions, verdict writes, and claim mints ONLY —
// criteria toggles (#1946 grants), reads, heartbeats, and idempotent
// writes never advance it. Realized store-side as tasks.stage_entered_
// at + the assignee-attributed store-advance belt (advanceClockSQL):
// every keyed writer stamps stage_entered_at in the SAME statement as
// its mint/transition (a verdict always co-moves the row), so the
// column IS the clock — and the belt catches any future write class
// that lands an in-row advance without a stage move. Within a live
// claim epoch the mint is the only reachable advance write, which is
// exactly the design's posture: presence is not progress.

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
)

// Renewal/deferral audit sources for the v3 arms (the S4 lease-event
// plane's Source vocabulary extension — deferrals are freeze-class,
// lease-HOLDING writes, named by their source per §4's audit row).
const (
	RenewSourceMidTurn      = "mid_turn"       // R4: a fresh mid_turn deferral
	RenewSourceSuspendedAsk = "suspended_ask"  // R4: a fresh suspended_ask deferral
	RenewSourceStaleMidTurn = "stale_mid_turn" // the unknown-with-last-mid_turn freeze (§3.3)

	// RenewSourceObservedActive — the 2026-12-12 incident's arm: a
	// DIAGNOSTIC-class (pi) row whose fresh mid_turn state attests the
	// session is streaming/tool-calling right now. The one authority
	// the class earns without promotion (§3.4 stands for everything
	// ordinal and negative): the mid-activity ATTESTATION holds the
	// claim — activity evidence, a different channel from heartbeat
	// cadence, bounded by the row's own freshness and the ceiling.
	RenewSourceObservedActive = "observed_active"
)

// Escalation wait-reason composers (the dress names its class, the
// F2 stage composer's prefix discipline — never the coupling's prefix,
// never a DECLARED reason's prose).
func composeStuckTurnWaitReason(turnAge, ceiling time.Duration) string {
	return "stuck turn: the worker answered the sentinel with tool activity but no board advance for " +
		turnAge.Round(time.Second).String() + " (the " + ceiling.String() +
		" advance-lapse bound) — presence-without-progress is an owner question; decide (keep waiting, nudge, or release the claim)"
}

// composeStuckTurnNoProgressWaitReason dresses the F4 escalation when
// the row carries NO progress clock (last_progress_at NULL — the
// victims scan's documented nil-default posture, reconciler.go's
// `t.last_progress_at IS NULL` leg): derefTime(nil) is the zero time
// and now.Sub(zero) renders a ~17,000-year age (2562047h47m…). The
// nil leg names the absent clock instead — the bound still carries
// the class, the dress never lies about a duration nobody measured.
func composeStuckTurnNoProgressWaitReason(ceiling time.Duration) string {
	return "stuck turn: the worker answered the sentinel with tool activity but no board advance is recorded " +
		"(no progress clock — last_progress_at NULL, the pre-epoch shape; the " + ceiling.String() +
		" advance-lapse bound) — presence-without-progress is an owner question; decide (keep waiting, nudge, or release the claim)"
}

func composeCeilingWaitReason(turnAge, ceiling time.Duration) string {
	return "stuck turn: the worker session has been mid_turn for " + turnAge.Round(time.Second).String() +
		" (past the " + ceiling.String() + " ceiling) with no stage transition — activity-without-progress is an owner question; decide (keep waiting, nudge, or release the claim)"
}

func composeStalePresenceWaitReason(staleness, bound time.Duration) string {
	return "stale presence: the assignee's mid_turn row stopped being re-published " + staleness.Round(time.Second).String() +
		" ago (past the " + bound.String() + " escalation bound) — the publisher stopped measuring this session; decide (restore the fold, re-pool the claim, or release it)"
}

// ladderV3Active answers the coverage gate for ONE workspace: the flag
// is armed AND that workspace's presence channel is observed fresh
// (§11 lane 3's F8 ruling). A channel row that never existed is the
// feature-off shape (not down); a stale row is down — both answer
// false and the workspace's rows take today's graph. The missing-row
// guard is the gate's own fact, not a derivation: ChannelState answers
// a never-published workspace Stale=false (NOT down — absent is not
// down), so keying the gate on !Stale alone would arm v3 for a
// workspace whose publisher has never published — the exact opposite
// of the staged rollout's per-workspace ramp (the default-on flip
// makes this load-bearing: an old-agentd workspace must take the v2
// graph, review r1's merge-gating find).
//
// Reads over the service's own board pool (s.q()). NEVER call this
// from code already holding a board-pool transaction (issue #2535): a
// held Begin() plus this acquiring a second connection from the SAME
// pool deadlocks the pool once concurrent callers >= MaxConns, with no
// deadline on the acquire. A caller inside a transaction must use
// ladderV3ActiveQ with the caller's own tx (txQ{tx}) instead.
func (s *Service) ladderV3Active(ctx context.Context, workspaceID string) bool {
	return s.ladderV3ActiveQ(ctx, s.q(), workspaceID)
}

// ladderV3ActiveQ is ladderV3Active over an explicit Queryer: pass
// s.q() for a standalone read, or txQ{tx} to ride a transaction the
// caller already holds on the SAME underlying board pool — the #2535
// fix's whole point (stampLadderNudgeTx / stampQuietWakeTx / the main
// rc1Reclaims sweep transaction all call this form now).
func (s *Service) ladderV3ActiveQ(ctx context.Context, q Queryer, workspaceID string) bool {
	if !s.cfg.LadderV3 || workspaceID == "" || s.presence == nil || s.presence.pool == nil {
		return false
	}
	ch, err := s.presence.ChannelStateQ(ctx, q, workspaceID, s.cfg.presenceChannelStaleAfterOrDefault(), 0, time.Now())
	if err != nil {
		// The gate consult is not load-bearing for safety in the false
		// direction: an unreadable channel answers NOT active — the v2
		// graph (the same posture a replica without the presence tables
		// would take, never a wedge on an unmeasured channel).
		return false
	}
	if ch.LastBeatAt.IsZero() {
		// No channel row: the workspace's publisher has never
		// published — the feature-off shape (the flag's flip can never
		// out-run the publisher's own rollout).
		return false
	}
	return !ch.Stale
}

// ladderV3Partition splits one sweep's victims by the coverage gate:
// per workspace, the flag AND a fresh presence channel decide which
// graph a victim takes — v3 (the presence consult REPLACES the
// three-exhaust-legs composition, §3.4) or v2 (today's graph
// verbatim, so the v3-on/publisher-off skew degrades to the v2 arms
// instead of the 2026-10-29 mid-tool false-wedge). The v3 workspaces
// get ONE batched presence consult each (every victim's assignee in a
// single read, raw + phrase forms — presenceConsult's keying); the v2
// side is the victim list the composition still observes. Extracted
// from rc1Reclaims verbatim (the sweep's single partition point).
//
// Reads over the service's own board pool (s.q()). NEVER call this
// from code already holding a board-pool transaction (issue #2535) —
// ladderV3PartitionQ splits one sweep's victims by the coverage gate:
// per workspace, the flag AND a fresh presence channel decide which
// graph a victim takes — v3 (the presence consult REPLACES the
// three-exhaust-legs composition, §3.4) or v2 (today's graph
// verbatim, so the v3-on/publisher-off skew degrades to the v2 arms
// instead of the 2026-10-29 mid-tool false-wedge). The v3 workspaces
// get ONE batched presence consult each (every victim's assignee in a
// single read, raw + phrase forms — presenceConsultQ's keying); the
// v2 side is the victim list the composition still observes.
// Extracted from rc1Reclaims verbatim (the sweep's single partition
// point).
//
// Takes an explicit Queryer: rc1Reclaims' main sweep transaction
// passes its own tx (txQ{tx}) so this never double-acquires from the
// SAME pool the caller's Begin() already holds a connection on
// (issue #2535).
func (s *Service) ladderV3PartitionQ(ctx context.Context, q Queryer, victims []victim) (map[string]bool, map[string]map[string]PresenceRow, []victim) {
	v3Active := make(map[string]bool)
	if s.cfg.LadderV3 {
		for _, v := range victims {
			if _, seen := v3Active[v.ws]; !seen {
				v3Active[v.ws] = s.ladderV3ActiveQ(ctx, q, v.ws)
			}
		}
	}
	// One consult per v3 workspace: every victim's assignee in one
	// batched read (raw + phrase forms — presenceConsult's keying).
	v3Rows := make(map[string]map[string]PresenceRow)
	for _, v := range victims {
		if !v3Active[v.ws] || v.assignee == "" {
			continue
		}
		if _, seeded := v3Rows[v.ws]; !seeded {
			v3Rows[v.ws] = make(map[string]PresenceRow)
			var assignees []string
			for _, w := range victims {
				if v3Active[w.ws] && w.ws == v.ws && w.assignee != "" && !containsString(assignees, w.assignee) {
					assignees = append(assignees, w.assignee)
				}
			}
			v3Rows[v.ws] = s.presenceConsultQ(ctx, q, v.ws, assignees)
		}
	}
	v2Victims := make([]victim, 0, len(victims))
	for _, v := range victims {
		if !v3Active[v.ws] {
			v2Victims = append(v2Victims, v)
		}
	}
	return v3Active, v3Rows, v2Victims
}

// presenceConsult reads the v3 decision facts for one workspace's
// victims: the assignees' presence rows keyed by EVERY form the
// assignee column may carry (the raw harness id — the spawn stamp's
// form — and the wire phrase, resolved through session_index, the
// RowForAssignee idiom batched). One query per workspace; the sweep's
// per-victim map lookup then hits the same key the victim carried.
//
// presenceConsultQ reads the v3 decision facts for one workspace's
// victims: the assignees' presence rows keyed by EVERY form the
// assignee column may carry (the raw harness id — the spawn stamp's
// form — and the wire phrase, resolved through session_index, the
// RowForAssignee idiom batched). One query per workspace; the sweep's
// per-victim map lookup then hits the same key the victim carried.
//
// Takes an explicit Queryer: pass s.q() for a standalone read, or
// txQ{tx} to ride a transaction the caller already holds on the SAME
// underlying board pool — the #2535 fix's whole point (this used to
// always reach for s.q() even when called from inside a held
// transaction).
func (s *Service) presenceConsultQ(ctx context.Context, q Queryer, workspaceID string, assignees []string) map[string]PresenceRow {
	out := make(map[string]PresenceRow, len(assignees))
	if len(assignees) == 0 || workspaceID == "" || s.presence == nil || s.presence.pool == nil {
		return out
	}
	lower := make([]string, 0, len(assignees))
	for _, a := range assignees {
		lower = append(lower, lowerASCII(a))
	}
	rows, err := q.Query(ctx, `
		SELECT sp.session_id, sp.workspace_id::text, sp.state, sp.state_since, sp.turn_started_at,
		       sp.last_frame_at, sp.reaction_seq, sp.turn_seq, sp.ask_episodes, sp.harness,
		       sp.agentd_instance, sp.published_at
		FROM session_presence sp
		WHERE sp.workspace_id = $1::uuid
		  AND (sp.session_id = ANY($2)
		       OR sp.session_id IN (SELECT si.session_id FROM session_index si
		                            WHERE si.workspace_id = $1::text
		                              AND lower(si.short_id) = ANY($3)))`,
		workspaceID, assignees, lower)
	if err != nil {
		// Degrade to the empty map — the no-row posture (the heartbeat
		// floor) for every assignee: honest, never a wedge on an
		// unmeasurable consult.
		return out
	}
	defer rows.Close()
	freshness := s.cfg.presenceFreshnessOrDefault()
	now := time.Now()
	for rows.Next() {
		var r PresenceRow
		var turnStart, lastFrame *time.Time
		if err := rows.Scan(&r.SessionID, &r.WorkspaceID, &r.State, &r.StateSince, &turnStart, &lastFrame,
			&r.ReactionSeq, &r.TurnSeq, &r.AskEpisodes, &r.Harness, &r.AgentdInstance, &r.PublishedAt); err != nil {
			return out
		}
		r.TurnStartedAt, r.LastFrameAt = turnStart, lastFrame
		r.EffectiveState = effectivePresenceState(r.State, r.PublishedAt, freshness, now)
		r.Authority = r.Harness == PresenceHarnessOpencode
		// Key by the row's own id AND its wire phrase (the session_index
		// alias): a victim carrying either form resolves the same truth.
		out[r.SessionID] = r
		if phrase, ok, perr := presencePhraseFor(ctx, q, workspaceID, r.SessionID); perr == nil && ok {
			out[phrase] = r
		}
	}
	return out
}

// taskLadderV3Active resolves the coverage gate for one task's
// workspace (the heartbeat handler's task→project→workspace hop — the
// response-quantum rule's gate). Unreadable/unresolvable answers false:
// the full lease window (today's behavior — the conservative direction
// for a renewal quantum is never the v3 compression).
func (s *Service) taskLadderV3Active(ctx context.Context, t *Task) bool {
	if !s.cfg.LadderV3 || t == nil || t.ProjectID == "" {
		return false
	}
	var ws string
	if err := s.q().QueryRow(ctx,
		`SELECT target_workspace_id::text FROM projects WHERE id=$1`, t.ProjectID).Scan(&ws); err != nil || ws == "" {
		return false
	}
	return s.ladderV3Active(ctx, ws)
}

// stalePresenceChannels resolves which of one sweep's victim
// workspaces carry a STALE presence channel row (0073 §8.1, lane 3's
// re-route). POSITIVE evidence only, the suspension snapshot's own
// posture: an unreadable consult, a missing row (the feature-off
// shape — the publisher flag default-on since §11 lane 4, but the pod
// predates the flip or resolved the kill-switch), or a fresh beat all
// answer nil (NOT stale) and the ladder keeps the workspace's victims
// — the honest lapse path never freezes on an unmeasured channel. A
// stale row answers the channel state (the freeze's audit key rides
// LastBeatAt).
//
// Reads over the service's own board pool (s.q()). NEVER call this
// from code already holding a board-pool transaction — rc1Reclaims'
// stalePresenceChannelsQ resolves which of one sweep's victim
// workspaces carry a STALE presence channel row (0073 §8.1, lane 3's
// re-route). POSITIVE evidence only, the suspension snapshot's own
// posture: an unreadable consult, a missing row (the feature-off
// shape — the publisher flag default-on since §11 lane 4, but the pod
// predates the flip or resolved the kill-switch), or a fresh beat all
// answer nil (NOT stale) and the ladder keeps the workspace's victims
// — the honest lapse path never freezes on an unmeasured channel. A
// stale row answers the channel state (the freeze's audit key rides
// LastBeatAt).
//
// Takes an explicit Queryer: rc1Reclaims' main sweep transaction
// passes its own tx (txQ{tx}) so this never double-acquires from the
// SAME pool the caller's Begin() already holds a connection on
// (issue #2535).
func (s *Service) stalePresenceChannelsQ(ctx context.Context, q Queryer, victims []victim) map[string]*PresenceChannelState {
	out := make(map[string]*PresenceChannelState)
	if s.presence == nil || s.presence.pool == nil {
		return out
	}
	for _, v := range victims {
		if v.ws == "" {
			continue
		}
		if _, seen := out[v.ws]; seen {
			continue
		}
		ch, err := s.presence.ChannelStateQ(ctx, q, v.ws, s.cfg.presenceChannelStaleAfterOrDefault(), 0, time.Now())
		if err != nil || !ch.Stale {
			out[v.ws] = nil
			continue
		}
		stale := ch
		out[v.ws] = &stale
	}
	return out
}

// busyBeltRowVeto answers whether the assignee's AUTHORITY-class
// presence row vetoes the busy belt (the demotion's coverage gate —
// the #2151 design review's amendment 2): a published idle or dead
// row IS the busy truth (§2: the busy map is advisory; the row at the
// settle is the fact — #2132's stale-latched map renews nothing), so
// the belt may not hold the row. The vetoing row is returned for the
// caller's alert duty (§2/§8.4: the disagreement is the loudest
// signal a plane broke — diagnostics only). Absent rows,
// non-authority (pi) rows, and mid_turn/unknown rows answer false: no
// published truth contradicts the map, and the belt (the soak's
// temporary 2026-10-29 protection) keeps it. Unreadable consults
// answer false (the belt's own direction is holding, never killing).
func (s *Service) busyBeltRowVeto(ctx context.Context, v victim) (bool, *PresenceRow) {
	if s.presence == nil || s.presence.pool == nil || v.ws == "" || v.assignee == "" {
		return false, nil
	}
	row, ok, err := s.presence.RowForAssignee(ctx, v.ws, v.assignee, s.cfg.presenceFreshnessOrDefault(), time.Now())
	if err != nil || !ok || !row.Authority {
		return false, nil
	}
	if row.State == PresenceStateIdle || row.State == PresenceStateDead {
		return true, &row
	}
	return false, nil
}

// busyBeltSaysBusy consults the ADVISORY busy map through the badge
// seam (AssigneeBusySource — the same legs the read edge decorates
// with, sampled without any sweep state): the belt's only input
// outside the v2 composition. Nil seam (unwired), an empty answer,
// or a degraded resolve all answer false — the belt never fires on
// an unmeasured map, and the row-3 pin (the liveness composition is
// never asked for v3 victims) stands: this is a DIFFERENT seam.
func (s *Service) busyBeltSaysBusy(ctx context.Context, v victim) bool {
	if s.busySrc == nil || v.assignee == "" {
		return false
	}
	return s.busySrc.BusyAssignees(ctx, []string{v.assignee})[v.assignee]
}

// alertPresenceInconsistent is the advisory plane's publisher-health
// triangulation duty (0073 §2/§8.4, lane 3): when an advisory sensor
// (the derived busy map) claims mid-turn while the authority-class
// presence row publishes idle or dead, the disagreement is LOUD — a
// stale-latched map (the #2132 engine) or a publisher that stopped
// telling the truth; either way it is the clearest signal the two
// planes diverged. Diagnostics only: the counter + the warn line
// write nothing, renew nothing, defer nothing — the belt's row veto
// already decided the row (the published truth wins, #2132's pin).
func (s *Service) alertPresenceInconsistent(ctx context.Context, v victim, row *PresenceRow) {
	kind := "busy_vs_idle"
	if row.State == PresenceStateDead {
		kind = "busy_vs_dead"
	}
	presenceInconsistent.WithLabelValues(kind).Inc()
	slog.WarnContext(ctx, "board: presence_inconsistent — the advisory busy map disagrees with the published presence row (diagnostics only; the published truth wins)",
		"task", v.shortID, "assignee", v.assignee,
		"presence_state", row.State, "presence_state_since", row.StateSince.UTC().Format(time.RFC3339),
		"presence_published_at", row.PublishedAt.UTC().Format(time.RFC3339))
}

// heartbeatResponseAdvanced is the R1 quantum's epoch-advance belt: did
// the CALLER land a stage-transition write on this task NEWER than the
// claim mint? The store-derived advance (the same derivation the
// due-mark's storeAdvanceNotExistsSQL rides — a board_transitions row
// by the assignee), keyed to the caller's own session identity so the
// actor form matches by construction. Unreachable in practice (any
// such transition moves the row out of the response arm's claim stage
// — see the Heartbeat handler's quantum comment) but honestly derived:
// a future in-epoch advance write class earns the full lease window
// through this belt. Unreadable answers false (the window — the
// quantum rule's own direction).
func (s *Service) heartbeatResponseAdvanced(ctx context.Context, t *Task, actor Actor) bool {
	if t == nil || actor.SessionID == "" {
		return false
	}
	var found bool
	if err := s.q().QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM board_transitions bt
			WHERE bt.task_id=$1 AND bt.at > $2 AND bt.actor->>'session_id'=$3
		)`, t.ID, t.StageEnteredAt, actor.SessionID).Scan(&found); err != nil {
		return false
	}
	return found
}

// presenceDueMarkScan is the #2065 accelerator's store-native leg
// (0073 §3.5, lane 2): a live claim whose assignee's presence row is
// authority-class IDLE with a settle (state_since) NEWER than the
// claim's advance clock (stage_entered_at — the mint/transition clock;
// the advance belt's keyed realization) is marked lease-DUE now, so the
// next RC1 pass runs the ordinary quiet arms. The ABI turn-end event
// stays the fast path (both may fire — the due-mark write's own guards
// are the idempotence: nudge slot armed ⇒ the episode is owned, lease
// already due ⇒ converged, R4's pending/paused rows ⇒ never due-marked).
// Harness-class filtered (§3.5's one-line ruling: pi rows NEVER drive
// due-marks — a fresh-but-wrong diagnostic idle row must never truncate
// a live lease); channel-fresh per workspace (the F8 coverage gate —
// the same gate the consult rides, so a dead publisher freezes rather
// than due-marks); the assignee matches BOTH identity forms (the raw
// harness id — the spawn stamp's form — and the wire phrase through
// session_index, the ConsumeTurnEnd refs discipline).
func (s *Service) presenceDueMarkScan(ctx context.Context) error {
	if s.presence == nil || s.presence.pool == nil {
		return nil
	}
	tag, err := s.q().Exec(ctx, `
		UPDATE tasks t SET lease_expires_at=now(), updated_at=now()
		FROM projects p
		JOIN presence_channels ch ON ch.workspace_id = p.target_workspace_id
		WHERE p.id = t.project_id
		  AND t.stage='in_progress' AND NOT t.pending_input AND NOT t.paused
		  AND t.claim_token IS NOT NULL AND t.nudge_id IS NULL
		  AND t.lease_expires_at > now()
		  AND ch.last_beat_at > now() - make_interval(secs=>$1::float8)
		  AND EXISTS (
		      SELECT 1 FROM session_presence sp
		      WHERE sp.workspace_id = p.target_workspace_id
		        AND sp.harness='opencode'
		        AND sp.state='idle'
		        AND (sp.session_id = t.assignee_session
		             OR EXISTS (SELECT 1 FROM session_index si
		                        WHERE si.session_id = sp.session_id
		                          AND si.workspace_id = p.target_workspace_id::text
		                          AND si.deleted_at IS NULL
		                          AND lower(si.short_id) = lower(t.assignee_session)))
		        AND sp.state_since > t.stage_entered_at)`,
		s.cfg.presenceChannelStaleAfterOrDefault().Seconds())
	if err != nil {
		return err
	}
	if n := tag.RowsAffected(); n > 0 {
		dueMarksByTrigger.WithLabelValues(DueMarkTriggerPresence).Add(float64(n))
	}
	return nil
}

// presencePhraseFor resolves one raw session id to its wire phrase
// (the reverse of LookupSessionIDByPhrase — the same index row).
func presencePhraseFor(ctx context.Context, q Queryer, workspaceID, sessionID string) (string, bool, error) {
	var phrase string
	err := q.QueryRow(ctx, `
		SELECT short_id FROM session_index
		WHERE workspace_id=$1 AND session_id=$2 AND deleted_at IS NULL`,
		workspaceID, sessionID).Scan(&phrase)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	return phrase, true, nil
}

func lowerASCII(v string) string {
	b := []byte(v)
	for i, c := range b {
		if c >= 'A' && c <= 'Z' {
			b[i] = c + 'a' - 'A'
		}
	}
	return string(b)
}

func containsString(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

// v3Decision is one victim's v3 verdict — the decision half's entire
// output, kept pure (testable without PG) so the matrix rows pin as a
// truth table and the write half owns every store effect.
type v3Decision struct {
	kind     v3DecisionKind
	source   string // deferral: the freeze source; renewal: the S4 source
	origin   string // escalation: the pending_origin
	reason   string // escalation: the wait_reason dress
	evidence string // wedge: the evidence prose
}

type v3DecisionKind uint8

const (
	v3DecideReclaim  v3DecisionKind = iota // wall-clock fallback (today's path)
	v3DecideRenew                          // R1/R3 renewal (quantum/strike rules applied by the caller)
	v3DecideDefer                          // R4 deferral — the freeze-class write
	v3DecideEscalate                       // the owner question (stuck_turn / stale_presence)
	v3DecideNudge                          // arm the sentinel (the stamp writes the anchor)
	v3DecideWedge                          // the machine verdict
)

// v3Facts is the pure decision's input: the victim row facts (scan
// time) plus the assignee's presence row (nil = no row — the
// no-evidence floor).
type v3Facts struct {
	v          victim
	row        *PresenceRow
	now        time.Time
	ceiling    time.Duration // MidTurnCeiling
	staleBound time.Duration // MidTurnStaleEscalation
	lapseBound time.Duration // HeartbeatLapseThreshold — the advance clock's staleness bound
}

// decideV3 is §7's loop over one victim, pure. The caller has already
// run the pre-ladder guards (paused/identity-less lapse, the
// suspension freeze) and holds the v3-active verdict (flag + fresh
// channel — the coverage gate), so the channel-health predicate inside
// §7's wedge arm is satisfied by construction here.
func decideV3(f v3Facts, atCap bool) v3Decision {
	v := f.v
	hbAfterNudge := v.nudgeID != "" && v.nudgedAt != nil && v.lastHeartbeat != nil &&
		v.lastHeartbeat.After(*v.nudgedAt)
	// The dead-evidence reclaim (fast wall-clock): a reaped session
	// never consumes another nudge (#1847/#2124). The presence dead
	// state corroborates session_index.deleted_at — the row's own
	// state is the v3 source, authority-class (§3.4: a pi row is the
	// heartbeat floor whatever its state says).
	if f.row != nil && f.row.Authority && f.row.State == PresenceStateDead {
		return v3Decision{kind: v3DecideReclaim, source: ReclaimReasonDeadEvidence}
	}
	// R4 DEFERRALS (before every quiet arm — §7's order): a session the
	// fold attests mid-activity is ALIVE however silent; the queued
	// nudge presents at turn end and the worker answers on the response
	// channel. Authority-class only (§3.4: pi rows never carry R4).
	if f.row != nil && f.row.Authority {
		switch {
		case f.row.EffectiveState == PresenceStateMidTurn:
			// FRESH mid_turn. The ceiling (§3.3): a turn older than
			// MidTurnCeiling is the owner question — never a silent
			// wedge, never a silent re-pool.
			if f.row.TurnStartedAt != nil && f.now.Sub(*f.row.TurnStartedAt) > f.ceiling {
				return v3Decision{
					kind:   v3DecideEscalate,
					origin: PendingOriginStuckTurn,
					reason: composeCeilingWaitReason(f.now.Sub(*f.row.TurnStartedAt), f.ceiling),
				}
			}
			return v3Decision{kind: v3DecideDefer, source: RenewSourceMidTurn}
		case f.row.State == PresenceStateMidTurn:
			// STALE mid_turn (effective unknown, §3.3): the loop stopped
			// attesting — a measurement gap, never a verdict. Freeze +
			// alert; past MidTurnStaleEscalation the owner question
			// (origin stale_presence). Never a wedge, never a renewal.
			staleness := f.now.Sub(f.row.PublishedAt)
			if staleness > f.staleBound {
				return v3Decision{
					kind:   v3DecideEscalate,
					origin: PendingOriginStalePresence,
					reason: composeStalePresenceWaitReason(staleness, f.staleBound),
				}
			}
			return v3Decision{kind: v3DecideDefer, source: RenewSourceStaleMidTurn}
		case f.row.EffectiveState == PresenceStateSuspendedAsk:
			// Fresh suspended_ask: the ask is VISIBLE (the pendingCoupling
			// stages it on its own pass); the ladder holds the claim
			// while the deny bound / the owner resolve it. #2127's
			// 2h55m-invisible-ask class dies here.
			return v3Decision{kind: v3DecideDefer, source: RenewSourceSuspendedAsk}
		}
		// A STALE suspended_ask decays to unknown and falls through the
		// deferral arms honestly (§3.3: unknown never defers) — the ask
		// deny bound and the coupling own its lifecycle, and the
		// channel-down freeze owns the publisher-gone class.
	}
	// The response channel (R1): the strong ALIVE signal OR'd in at
	// every rung — at the no-advance cap the arm is skipped (the
	// budget's decline; the cycles were counted at the response write).
	if hbAfterNudge && !atCap {
		return v3Decision{kind: v3DecideRenew, source: RenewSourceHeartbeat}
	}
	// The reaction rung (R3, re-sourced): a TOOL answer after the
	// sentinel's ordinal anchor. Valid only inside a live challenge
	// episode, authority-class. The F4 rule: a tool-answered sentinel
	// NEVER converts to a wedge verdict — advance-lapsed or at the
	// budget cap, it routes to the stuck_turn escalation (which keeps
	// the claim for the owner's call).
	toolAnswered := v.nudgeID != "" && v.nudgeReactionSeq != nil && f.row != nil && f.row.Authority &&
		f.row.ReactionSeq > *v.nudgeReactionSeq
	if toolAnswered {
		if v.progressLapsed || atCap {
			// #2043 re-keyed + re-scoped: the suppressed RENEWAL routes
			// to the owner question; #2044 at cap: the strike budget's
			// terminus for a tool-answering non-advancer (row 2).
			// The nil-progress leg (the scan's documented nil-default):
			// no clock to age — the absent-clock dress, never a
			// zero-time-deref garbage duration.
			if v.lastProgress == nil {
				return v3Decision{
					kind:   v3DecideEscalate,
					origin: PendingOriginStuckTurn,
					reason: composeStuckTurnNoProgressWaitReason(f.lapseBound),
				}
			}
			return v3Decision{
				kind:   v3DecideEscalate,
				origin: PendingOriginStuckTurn,
				reason: composeStuckTurnWaitReason(f.now.Sub(*v.lastProgress), f.lapseBound),
			}
		}
		// Advance fresh, below cap: the renewal — motionless strikes
		// count (the #2044 widening: a strike is a strike, whatever
		// channel answered).
		return v3Decision{kind: v3DecideRenew, source: RenewSourceReaction}
	}
	// THE PLATFORM-OBSERVED-ACTIVE DEFERRAL (the 2026-12-12 incident:
	// tsk-fallow-pamphlet-pearls / tsk-sober-column-masks both reached
	// the failed terminus while their workers were alive, attached, and
	// streaming — both later landed APPROVED, merged PRs): a
	// diagnostic-class (pi) row whose FRESH mid_turn state attests the
	// session is streaming/tool-calling RIGHT NOW is ALIVE on the
	// platform's own observation — the same observation the docs'
	// liveness contract names ("a session streaming or tool-calling for
	// an hour never trips"). Activity evidence is a DIFFERENT channel
	// from heartbeat cadence, and the two must not be confused: a pi
	// worker deep in a multi-hour review-remediation or coding turn
	// sees board messages only at TURN BOUNDARIES, so it cannot answer
	// a sentinel mid-turn — the pre-fix graph read that unanswerable
	// silence through the no-evidence floor (nudge, then the wedge
	// verdict the row's own ordinals could never answer, §3.4) and
	// landed the failure terminus on demonstrably working workers.
	// The nudge→wedge ladder fires on NO activity, not on NO
	// heartbeat: this arm holds the claim while the attestation holds.
	//
	// The evidence is the ROW, held to the read model's own honesty
	// bounds — both legs are structurally un-latchable: the 5m
	// freshness decay (a publisher that stops re-publishing decays
	// mid_turn to unknown: a measurement gap is never activity, and a
	// reaped pi session simply stops being published — the true-wedge
	// class keeps today's ladder verbatim), and the MidTurnCeiling (a
	// turn older than the bound is the owner question, stuck_turn —
	// never a silent hold, never a silent kill, the same bound the
	// authority R4 arm rides). §3.4's scoping stands everywhere else:
	// pi rows never answer R3 ordinals, never drive due-marks, never
	// mint the dead-evidence reclaim — this arm is the class's ONE
	// earned consult, and its source is named in every audit row
	// (observed_active: a reviewer can point at the seam). Placed
	// AFTER the R1 response channel so a worker that CAN answer keeps
	// today's response UX verbatim — the deferral is the hold for the
	// workers that cannot.
	if f.row != nil && !f.row.Authority && f.row.EffectiveState == PresenceStateMidTurn {
		// The ceiling (the owner question bound): a nil anchor defers
		// (the ceiling is a bound, not a gate — validatePresenceRow
		// requires the anchor for mid_turn rows, so the nil leg is the
		// defensive shape, same as the authority arm).
		if f.row.TurnStartedAt != nil && f.now.Sub(*f.row.TurnStartedAt) > f.ceiling {
			return v3Decision{
				kind:   v3DecideEscalate,
				origin: PendingOriginStuckTurn,
				reason: composeCeilingWaitReason(f.now.Sub(*f.row.TurnStartedAt), f.ceiling),
			}
		}
		return v3Decision{kind: v3DecideDefer, source: RenewSourceObservedActive}
	}
	// No row / non-authority: the no-evidence floor (§3.6) — the
	// heartbeat floor exactly as today (deliver-a-message + call-a-tool
	// is the minimal harness capability; NilLiveness's own posture).
	// The post-nudge-heartbeat response was already credited above (the
	// R1 arm ORs in at every rung); here only the quiet arms remain.
	if f.row == nil || !f.row.Authority {
		return noEvidenceQuietDecision(v)
	}
	// Authority row, effective idle/unknown, channel healthy, no tool
	// answer, no heartbeat: the wedge verdict — silence of the
	// ANSWERING kind is a machine verdict, not a heuristic (#2130's
	// semantics preserved by the tool-class counter).
	if v.nudgeID == "" {
		return v3Decision{kind: v3DecideNudge}
	}
	return v3Decision{
		kind: v3DecideWedge,
		evidence: "no TOOL-part events after the sentinel's ordinal anchor (store-native reaction_seq; presence " +
			effectiveStateLabel(f.row) + "; no post-nudge heartbeat)",
	}
}

// noEvidenceQuietDecision renders the no-evidence rung for a floor
// victim: no nudge seam consultable is the caller's (the nudger check
// lives in the write half — the pure half renders the intent and the
// caller reconciles); this helper keeps decideV3's floor arm identical
// to the v2 !observed arm's shape.
func noEvidenceQuietDecision(v victim) v3Decision {
	if v.nudgeID == "" {
		return v3Decision{kind: v3DecideNudge}
	}
	return v3Decision{
		kind:     v3DecideWedge,
		evidence: "no response to the sentinel (no post-nudge heartbeat; no observation available)",
	}
}

func effectiveStateLabel(r *PresenceRow) string {
	if r == nil {
		return "absent"
	}
	return r.EffectiveState
}

// decideVictimV3 is the sweep's v3 decision arm for ONE victim: §7's
// composed loop over the pure decideV3 verdict, mapping its kinds onto
// the shared decision vocabulary (renew/nudge/wedge/reclaim) plus the
// two v3-only kinds (defer/escalate). Extracted verbatim from
// rc1Reclaims's `if v3Active` branch — the caller holds the coverage
// gate and the presence-row lookup; every store effect stays in the
// write half. Lane 3 adds the busy BELT interception: the advisory
// busy map (consulted through the AssigneeBusySource BADGE seam —
// never the liveness composition, whose row-3 pin stands) may hold a
// row the consult could not see (absent or non-authority — the
// publisher's blind spots, the F8 skew's residual window) as a
// loud, capped busy_belt deferral.
func (s *Service) decideVictimV3(ctx context.Context, p *ladderPass, v victim, row *PresenceRow) {
	noAdvAtCap, noAdvEvidence := noAdvanceAtCap(s.cfg.NoAdvanceHeartbeatCap, v.noAdvance, v.noEpochMotion)
	if noAdvAtCap {
		p.wedgeEvidence[v.id] = noAdvEvidence
	}
	// The advisory plane's triangulation duty (§2/§8.4): an
	// authority-class idle/dead row with the busy map still claiming
	// mid-turn is the #2132 disagreement — alert it (diagnostics
	// only; the row already decided: the map renews nothing).
	if row != nil && row.Authority &&
		(row.EffectiveState == PresenceStateIdle || row.EffectiveState == PresenceStateDead) &&
		s.busyBeltSaysBusy(ctx, v) {
		s.alertPresenceInconsistent(ctx, v, row)
	}
	d := decideV3(v3Facts{
		v: v, row: row, now: time.Now().UTC(),
		ceiling:    s.cfg.midTurnCeilingOrDefault(),
		staleBound: s.cfg.midTurnStaleEscalationOrDefault(),
		lapseBound: s.cfg.HeartbeatLapseThreshold,
	}, noAdvAtCap)
	// The busy belt (0073 lane 3, §4 busy row's F8 rollout note):
	// before a NO-ROW or NON-AUTHORITY floor falls to the quiet
	// arms, the advisory busy map gets ONE bounded veto — a session
	// the map says mid-turn is held (busy_belt deferral, capped by
	// busy_renews, loudly audited) instead of nudged/wedged. The
	// row's own deferral arms above are untouched (mid_turn /
	// suspended_ask / stale_mid_turn stay the authority); the belt
	// only covers the consult's blind spots, so the 2026-10-29
	// mid-tool false-wedge cannot return through them during the
	// soak. Suppressions mirror the v2 belt's: #2043 lapse, #2044
	// cap, #2128 fresh-due-mark, and the row coverage gate is
	// structural (only absent/non-authority rows reach here).
	if (d.kind == v3DecideNudge || d.kind == v3DecideWedge) &&
		(row == nil || !row.Authority) &&
		v.busyRenews < boardBusyRenewCap && !v.progressLapsed && !noAdvAtCap && !v.dueMarkFresh &&
		s.busyBeltSaysBusy(ctx, v) {
		p.decisions[v.id] = ladderDefer
		p.renewSource[v.id] = RenewSourceBusyBelt
		p.busyOnlyRenew[v.id] = true // the defer write counts busy_renews (the cap's input)
		return
	}
	switch d.kind {
	case v3DecideReclaim:
		p.reclaimReason[v.id] = d.source // dead_evidence, or "" (the wall-clock default below)
	case v3DecideRenew:
		p.decisions[v.id] = ladderRenew
		p.renewSource[v.id] = d.source
		// The #2044 strike widening (F9) + the response quantum
		// (R1): under v3 EVERY motionless renewal counts — the
		// reaction rung's renewals strike like the heartbeat
		// arm's (a strike is a strike, whatever channel
		// answered), and a motionless renewal's lease extension
		// takes the MEASURE window, not the lease (the
		// response-quantum rule's orbit compression, matrix
		// rows 1-2).
		p.hbNoMotionRenew[v.id] = v.noEpochMotion
	case v3DecideDefer:
		p.decisions[v.id] = ladderDefer
		p.renewSource[v.id] = d.source
	case v3DecideEscalate:
		p.decisions[v.id] = ladderEscalate
		p.escalateOrigin[v.id] = d.origin
		p.escalateReason[v.id] = d.reason
	case v3DecideNudge:
		if s.nudger == nil {
			p.reclaimReason[v.id] = ReclaimReasonLapse
			return
		}
		p.send(v)
	case v3DecideWedge:
		p.decisions[v.id] = ladderWedge
		setWedgeEvidence(p.wedgeEvidence, v.id, d.evidence)
	}
}

// applyLadderDeferTx writes one victim's R4 deferral (the freeze
// shape): renew in place, the episode-keyed deterministic audit row
// naming the source + the presence facts, the counters. Extracted
// verbatim from rc1Reclaims's ladderDefer case; lane 3 widens it to
// the busy BELT (row=nil, busyOnly=true: the advisory busy map is the
// holding input, the deferral counts busy_renews so the cap bounds
// the belt — the renewal write's own CASE discipline) while the
// presence-backed deferrals (row != nil) leave the counters alone (a
// deferral's bounds are freshness/ceiling, not the strike budget).
// landed=false when the stage guard lost the race (converged by the
// superseding writer — nothing written, nothing counted).
func (s *Service) applyLadderDeferTx(ctx context.Context, tx pgx.Tx, sys Actor, v victim, source string, row *PresenceRow, busyOnly bool) (evt Event, landed bool, err error) {
	tag, err := tx.Exec(ctx, `
		UPDATE tasks SET lease_expires_at=now()+make_interval(secs=>$2::float8),
			last_renewed_at=now(), updated_at=now(),
			busy_renews=CASE WHEN $3::bool THEN busy_renews+1 ELSE busy_renews END
		WHERE id=$1 AND stage='in_progress'`, v.id, s.cfg.LeaseDuration.Seconds(), busyOnly)
	if err != nil {
		return Event{}, false, err
	}
	if tag.RowsAffected() == 0 {
		return Event{}, false, nil // raced a concurrent writer: converged by them
	}
	payload := map[string]any{"task_id": v.id, "source": source,
		"lapsed_lease_expires_at": v.episode}
	if row != nil {
		payload["presence_state"] = row.State
		payload["presence_state_since"] = row.StateSince.UTC().Format(time.RFC3339)
		payload["presence_published_at"] = row.PublishedAt.UTC().Format(time.RFC3339)
		if row.TurnStartedAt != nil {
			payload["turn_started_at"] = row.TurnStartedAt.UTC().Format(time.RFC3339)
		}
	} else {
		// The belt: the advisory busy map is the holding input — the
		// audit row carries the fact and the counter it moved (the
		// #2100-R4 "an orbit reads as its counters climbing" shape).
		payload["busy_map"] = true
		payload["busy_renews"] = int(v.busyRenews) + 1
	}
	evt, err = recordEventTx(ctx, tx, v.project, "reconciler:defer:"+v.id+":"+v.episode, "defer",
		"task", v.id, sys, payload)
	if err != nil {
		return Event{}, false, err
	}
	leaseRenewalsBySource.WithLabelValues(source).Inc()
	ladderV3Defers.WithLabelValues(source).Inc()
	return evt, true, nil
}

// applyLadderEscalateTx parks one victim under the v3 owner question
// (pending_input + the origin + the wait_reason dress — the claim
// token, stage, lease, assignee, and provenance flag are all
// untouched: an owner question HOLDS the claim) with the deterministic
// audit row and the counter. Extracted verbatim from rc1Reclaims's
// ladderEscalate case. landed=false when the row is already escalated
// (stable) or the guard raced: nothing to write.
func (s *Service) applyLadderEscalateTx(ctx context.Context, tx pgx.Tx, sys Actor, v victim, origin, reason string) (evt Event, landed bool, err error) {
	tag, err := tx.Exec(ctx, `
		UPDATE tasks SET pending_input=true, pending_origin=$2, wait_on='user', wait_reason=$3,
			updated_at=now()
		WHERE id=$1 AND stage='in_progress' AND NOT pending_input`, v.id, origin, reason)
	if err != nil {
		return Event{}, false, err
	}
	if tag.RowsAffected() == 0 {
		return Event{}, false, nil // already escalated (stable) or raced: nothing to write
	}
	escID, escAction := "reconciler:stuckturn:"+v.id+":"+v.episode, "stuck_turn_escalation"
	if origin == PendingOriginStalePresence {
		escID, escAction = "reconciler:stalepresence:"+v.id+":"+v.episode, "stale_presence_escalation"
	}
	evt, err = recordEventTx(ctx, tx, v.project, escID, escAction, "task", v.id, sys,
		map[string]any{"task_id": v.id, "origin": origin, "wait_reason": reason})
	if err != nil {
		return Event{}, false, err
	}
	ladderV3Escalations.WithLabelValues(origin).Inc()
	return evt, true, nil
}
