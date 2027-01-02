// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package board

// STORAGE NAMING — documented keep (owner ruling 2026-10-30 phase 2,
// the Sprint Board story rename): the tables and columns KEEP their
// task spellings — `tasks`, `task_dependencies`, `task_id` FKs, the
// `tsk-` short-id prefix, and the board_events action vocabulary
// (`create_task`, `delete_task`, `task_start`, …). Renaming the schema
// would be a data migration with zero user-facing gain: the DB is the
// platform's private wire term (the ruling's phase 1 note — "story
// (the wire-term is 'task')" — names exactly this layer), every SQL
// site here and in api/internal/handlers would churn, and the
// board_events audit history would carry both vocabularies forever.
// The user-facing vocabulary (UI, MCP tool names + input keys) says
// story; the engine and storage say task. Decision recorded in the
// CHANGELOG under the rename's breaking-change entry.

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/lenaxia/llmsafespaces/pkg/shortid"
)

// Queryer abstracts pool vs tx (pgx's own common surface).
type Queryer interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// poolQ adapts *pgxpool.Pool; txQ adapts pgx.Tx — both to Queryer.
type poolQ struct{ p *pgxpool.Pool }

func (q poolQ) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	return q.p.Exec(ctx, sql, args...)
}

func (q poolQ) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	return q.p.Query(ctx, sql, args...)
}

func (q poolQ) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	return q.p.QueryRow(ctx, sql, args...)
}

type txQ struct{ t pgx.Tx }

func (q txQ) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	return q.t.Exec(ctx, sql, args...)
}

func (q txQ) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	return q.t.Query(ctx, sql, args...)
}

func (q txQ) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	return q.t.QueryRow(ctx, sql, args...)
}

const taskColumns = `t.id, t.project_id, t.epic_id, t.short_id, t.title, t.description,
	t.stage, t.kind, t.pending_origin, t.pending_input, t.nudge_id, t.nudged_at, t.salvage,
	t.wait_on, t.wait_reason,
	t.project_name, t.epic_name, t.tags, t.model_ref,
	t.acceptance_criteria, t.is_blocked, t.paused, t.assignee_session, t.implementer_session, t.claim_token::text,
	t.claim_persona,
	t.lease_expires_at, t.last_progress_at, t.attempts, t.claim_incremented_attempts,
	t.last_attempt_failed, t.failure_count, t.last_failure_at,
	t.cooldown_until, t.stage_entered_at, t.created_at, t.updated_at,
	t.requeued_at, t.review_rounds`

func scanTask(row pgx.Row) (*Task, error) {
	var t Task
	var criteria []byte
	var salvage []byte
	var token, assignee, implementer, persona, nudgeID, kind, waitOn, waitReason, modelRef *string
	err := row.Scan(&t.ID, &t.ProjectID, &t.EpicID, &t.ShortID, &t.Title, &t.Description,
		&t.Stage, &kind, &t.PendingOrigin, &t.PendingInput, &nudgeID, &t.NudgedAt, &salvage,
		&waitOn, &waitReason,
		&t.ProjectName, &t.EpicName, &t.Tags, &modelRef,
		&criteria, &t.IsBlocked, &t.Paused, &assignee, &implementer, &token,
		&persona,
		&t.LeaseExpiresAt, &t.LastProgressAt, &t.Attempts, &t.ClaimIncremented,
		&t.LastAttemptFailed, &t.FailureCount, &t.LastFailureAt,
		&t.CooldownUntil, &t.StageEnteredAt, &t.CreatedAt, &t.UpdatedAt,
		&t.RequeuedAt, &t.ReviewRounds)
	if err != nil {
		return nil, err
	}
	// The row-class marker: only the engine-minted class rides the wire
	// (story — the default, every user-created row — omits).
	if kind != nil && *kind == TaskKindWrapup {
		t.Kind = TaskKindWrapup
	}
	if nudgeID != nil {
		t.NudgeID = *nudgeID
	}
	if len(salvage) > 0 {
		var p SalvagePointer
		if err := json.Unmarshal(salvage, &p); err != nil {
			return nil, fmt.Errorf("board: salvage decode: %w", err)
		}
		t.Salvage = &p
	}
	if token != nil {
		t.ClaimToken = *token
	}
	if assignee != nil {
		t.AssigneeSession = *assignee
	}
	if implementer != nil {
		t.ImplementerSession = *implementer
	}
	if persona != nil {
		t.ClaimPersona = *persona
	}
	// The story's OWN model override (design 0077 §2.4): a NULL column
	// renders absent (the wire omits); a stored value renders verbatim
	// — the resolution lane's read-edge decoration computes the
	// RESOLVED model + source on top of this stored fact.
	if modelRef != nil {
		t.Model = *modelRef
	}
	// Typed wait read rule (claim-wait lifecycle §1, NO backfill): the
	// stored wait_on is authoritative; a NULL wait_on on a FLAGGED row
	// renders 'user' by COALESCE (pre-000060 rows and alias entries the
	// flag-op stamped before the verb existed). The composed prose rides
	// the same edge so every read — engine guards, wire, health — sees
	// one truth.
	if waitOn != nil {
		t.WaitOn = *waitOn
	} else if t.PendingInput {
		t.WaitOn = "user"
	}
	if waitReason != nil {
		t.WaitReason = *waitReason
	}
	t.WaitingOnTyped = composeWaitingOn(t.WaitOn, t.WaitReason)
	t.ShortIDDeprecated = IsDeprecatedBoardID(t.ShortID)
	if len(criteria) > 0 {
		if err := json.Unmarshal(criteria, &t.AcceptanceCriteria); err != nil {
			return nil, fmt.Errorf("board: criteria decode: %w", err)
		}
	}
	return &t, nil
}

// projectColumns is the project read projection. The last two columns
// are the #2309 provenance derivation (design 0078 §2), computed AT THE
// READ EDGE — never stored, never denormalized: every query carrying
// this projection also carries projectFrom (the workspaces LEFT JOIN),
// so target_workspace_name renders coalesce(w.name,”) and
// target_workspace_orphaned is w.id IS NULL OR w.deleted_at IS NOT NULL.
// The workspace row survives soft-delete (workspaces.deleted_at), so an
// orphaned board still renders its name; empty only if the row were
// hard-missing, which the FK and CreateProject's existence check make
// impossible. creator_model_ref is the R1 creator snapshot column
// (design 0077 §2.3, migration 000067) — a NULL renders absent.
const projectColumns = `p.id, p.short_id, p.user_id, p.name, p.target_workspace_id::text, p.worker_slots,
	p.slot_cooldown_until, p.tags, p.status, p.paused,
	coalesce(w.name, '') AS target_workspace_name,
	(w.id IS NULL OR w.deleted_at IS NOT NULL) AS target_workspace_orphaned,
	p.creator_model_ref, p.created_at, p.updated_at`

// projectFrom is the FROM clause every projectColumns query carries —
// the LEFT JOIN half of the read-edge provenance derivation.
const projectFrom = `FROM projects p LEFT JOIN workspaces w ON w.id = p.target_workspace_id`

func scanProject(row pgx.Row) (*Project, error) {
	var p Project
	var ws, creatorModelRef *string
	err := row.Scan(&p.ID, &p.ShortID, &p.UserID, &p.Name, &ws, &p.WorkerSlots,
		&p.SlotCooldownUntil, &p.Tags, &p.Status, &p.Paused,
		&p.TargetWorkspaceName, &p.TargetWorkspaceOrphaned,
		&creatorModelRef, &p.CreatedAt, &p.UpdatedAt)
	if err != nil {
		return nil, err
	}
	if ws != nil {
		p.TargetWorkspaceID = *ws
	}
	// The R1 creator snapshot (design 0077 §2.3): a NULL column renders
	// absent — REST-era projects and every non-sessioned create.
	if creatorModelRef != nil {
		p.CreatorModelRef = *creatorModelRef
	}
	p.ShortIDDeprecated = IsDeprecatedBoardID(p.ShortID)
	return &p, nil
}

const epicColumns = `id, project_id, short_id, title, outcome, status, project_name,
	tags, model_ref, vft, deficit, quantum, wrap_up_review, last_wrapped_at, wrapup_count,
	wrapup_task_id::text, wrapup_ack_pending, created_at, updated_at`

func scanEpic(row pgx.Row) (*Epic, error) {
	var e Epic
	var modelRef *string
	err := row.Scan(&e.ID, &e.ProjectID, &e.ShortID, &e.Title, &e.Outcome, &e.Status,
		&e.ProjectName, &e.Tags, &modelRef, &e.VFT, &e.Deficit, &e.Quantum,
		&e.WrapUpReview, &e.LastWrappedAt, &e.WrapUpCount, &e.WrapUpTaskID,
		&e.WrapUpAckPending, &e.CreatedAt, &e.UpdatedAt)
	if err != nil {
		return nil, err
	}
	// The epic's OWN model override (design 0077 §2.4): a NULL column
	// renders absent; a stored value renders verbatim.
	if modelRef != nil {
		e.Model = *modelRef
	}
	e.ShortIDDeprecated = IsDeprecatedBoardID(e.ShortID)
	return &e, nil
}

// isUUID reports whether s is a canonical UUID (identity vs display
// resolution: FKs are identity, names/short IDs are display data).
func isUUID(s string) bool {
	_, err := uuid.Parse(s)
	return err == nil
}

// resolveProject resolves a project by UUID or case-insensitive short ID.
// userID scopes manager-surface resolution (R7 ownership); pass "" for
// engine scope. A miss returns NotFoundError with in-scope suggestions.
func (st *Store) resolveProject(ctx context.Context, q Queryer, userID, idOrShort string) (*Project, error) {
	var row pgx.Row
	if isUUID(idOrShort) {
		if userID != "" {
			row = q.QueryRow(ctx, `SELECT `+projectColumns+` `+projectFrom+` WHERE p.id=$1 AND p.user_id=$2`, idOrShort, userID)
		} else {
			row = q.QueryRow(ctx, `SELECT `+projectColumns+` `+projectFrom+` WHERE p.id=$1`, idOrShort)
		}
	} else {
		if userID != "" {
			row = q.QueryRow(ctx, `SELECT `+projectColumns+` `+projectFrom+` WHERE lower(p.short_id)=lower($1) AND p.user_id=$2`, idOrShort, userID)
		} else {
			row = q.QueryRow(ctx, `SELECT `+projectColumns+` `+projectFrom+` WHERE lower(p.short_id)=lower($1)`, idOrShort)
		}
	}
	p, err := scanProject(row)
	if err != nil {
		if err == pgx.ErrNoRows {
			_ = userID // ownership scoping is the caller's requireOwner; suggestions scope below
			return nil, st.notFoundProject(ctx, q, "", "", idOrShort)
		}
		return nil, err
	}
	return p, nil
}

func (st *Store) notFoundProject(ctx context.Context, q Queryer, projectID, workspaceID, idOrShort string) error {
	cands := st.scopeCandidates(ctx, q, "project", projectID, workspaceID)
	return &NotFoundError{Item: "project", Identifier: idOrShort, Suggestions: suggestTop3(idOrShort, cands)}
}

// scopeCandidates returns in-scope short IDs for did-you-mean. A scope is
// REQUIRED (project or workspace): suggestions never cross authorization
// boundaries (design §5 — the r1 S1 finding; an unscoped suggestion list
// would leak other tenants' short IDs and make discovery feasible).
func (st *Store) scopeCandidates(ctx context.Context, q Queryer, kind, projectID, workspaceID string) []string {
	var rows pgx.Rows
	var err error
	switch kind {
	case "project":
		if workspaceID != "" {
			rows, err = q.Query(ctx,
				`SELECT short_id FROM projects WHERE target_workspace_id=$1::uuid`, workspaceID)
		} else if projectID != "" {
			rows, err = q.Query(ctx, `SELECT short_id FROM projects WHERE id=$1::uuid`, projectID)
		} else {
			return nil // fail-closed: no scope, no suggestions
		}
	case "epic":
		if projectID == "" {
			return nil
		}
		rows, err = q.Query(ctx, `SELECT short_id FROM epics WHERE project_id=$1`, projectID)
	case "task":
		switch {
		case projectID != "":
			rows, err = q.Query(ctx, `SELECT short_id FROM tasks WHERE project_id=$1`, projectID)
		case workspaceID != "":
			rows, err = q.Query(ctx,
				`SELECT t.short_id FROM tasks t JOIN projects p ON p.id=t.project_id
				 WHERE p.target_workspace_id=$1::uuid`, workspaceID)
		default:
			return nil // fail-closed
		}
	default:
		return nil
	}
	if err != nil {
		return nil
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err == nil {
			out = append(out, id)
		}
	}
	return out
}

// resolveTask resolves a task by UUID or case-insensitive short ID, with
// optional project scope.
func (st *Store) resolveTask(ctx context.Context, q Queryer, projectID, idOrShort string) (*Task, error) {
	// Canonicalized ONCE for the UUID arm: uuid.Parse (isUUID's own
	// machinery) accepts variant spellings — braces, urn:uuid:… — that
	// a uuid-typed comparison of the raw text rejects (22P02 from a
	// 404-class read, the #2107 r2 review's finding). Parsed and
	// rerendered, the bind always holds (#2107 r3).
	canonicalUUID := idOrShort
	if id, perr := uuid.Parse(strings.TrimSpace(idOrShort)); perr == nil {
		canonicalUUID = id.String()
	}
	resolve := func() pgx.Row {
		base := `SELECT ` + taskColumns + ` FROM tasks t WHERE `
		if isUUID(idOrShort) {
			if projectID != "" {
				return q.QueryRow(ctx, base+`t.id=$1 AND t.project_id=$2`, canonicalUUID, projectID)
			}
			return q.QueryRow(ctx, base+`t.id=$1`, canonicalUUID)
		}
		if projectID != "" {
			return q.QueryRow(ctx, base+`lower(t.short_id)=lower($1) AND t.project_id=$2`, idOrShort, projectID)
		}
		return q.QueryRow(ctx, base+`lower(t.short_id)=lower($1)`, idOrShort)
	}
	t, err := scanTask(resolve())
	if err != nil {
		if err == pgx.ErrNoRows {
			return nil, st.notFoundTask(ctx, q, projectID, "", idOrShort)
		}
		return nil, err
	}
	if err := st.attachBlockedBy(ctx, q, t); err != nil {
		return nil, err
	}
	return t, nil
}

func (st *Store) notFoundTask(ctx context.Context, q Queryer, projectID, workspaceID, idOrShort string) error {
	cands := st.scopeCandidates(ctx, q, "task", projectID, workspaceID)
	return &NotFoundError{Item: "task", Identifier: idOrShort, Suggestions: suggestTop3(idOrShort, cands)}
}

func (st *Store) attachBlockedBy(ctx context.Context, q Queryer, t *Task) error {
	rows, err := q.Query(ctx, `
		SELECT dep.short_id FROM board_dependencies d
		JOIN tasks dep ON dep.id = d.depends_on_task_id
		WHERE d.task_id = $1 AND dep.stage <> 'done'
		ORDER BY dep.short_id`, t.ID)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return err
		}
		t.BlockedBy = append(t.BlockedBy, id)
	}
	return nil
}

// resolveTaskInWorkspace resolves a task SCOPED to the caller's
// workspace (the agent-surface reader, design §4.4 caller-workspace
// binding): only tasks whose project targets workspaceID resolve; a miss
// is a 404 whose suggestions stay inside the same tenant. This is the
// r1-S1 fix — the unscoped reader leaked cross-tenant rows and ids.
func (st *Store) resolveTaskInWorkspace(ctx context.Context, q Queryer, workspaceID, idOrShort string) (*Task, error) {
	var row pgx.Row
	base := `SELECT ` + taskColumns + ` FROM tasks t
		JOIN projects p ON p.id = t.project_id
		WHERE p.target_workspace_id = $1::uuid AND `
	if isUUID(idOrShort) {
		row = q.QueryRow(ctx, base+`t.id=$2`, workspaceID, idOrShort)
	} else {
		row = q.QueryRow(ctx, base+`lower(t.short_id)=lower($2)`, workspaceID, idOrShort)
	}
	t, err := scanTask(row)
	if err != nil {
		if err == pgx.ErrNoRows {
			return nil, st.notFoundTask(ctx, q, "", workspaceID, idOrShort)
		}
		return nil, err
	}
	if err := st.attachBlockedBy(ctx, q, t); err != nil {
		return nil, err
	}
	return t, nil
}

// resolveEpic resolves an epic by UUID or case-insensitive short ID.
func (st *Store) resolveEpic(ctx context.Context, q Queryer, projectID, idOrShort string) (*Epic, error) {
	var row pgx.Row
	if isUUID(idOrShort) {
		if projectID != "" {
			row = q.QueryRow(ctx, `SELECT `+epicColumns+` FROM epics WHERE id=$1 AND project_id=$2`, idOrShort, projectID)
		} else {
			row = q.QueryRow(ctx, `SELECT `+epicColumns+` FROM epics WHERE id=$1`, idOrShort)
		}
	} else {
		if projectID != "" {
			row = q.QueryRow(ctx, `SELECT `+epicColumns+` FROM epics WHERE lower(short_id)=lower($1) AND project_id=$2`, idOrShort, projectID)
		} else {
			row = q.QueryRow(ctx, `SELECT `+epicColumns+` FROM epics WHERE lower(short_id)=lower($1)`, idOrShort)
		}
	}
	e, err := scanEpic(row)
	if err != nil {
		if err == pgx.ErrNoRows {
			cands := st.scopeCandidates(ctx, q, "epic", "", projectID)
			return nil, &NotFoundError{Item: "epic", Identifier: idOrShort, Suggestions: suggestTop3(idOrShort, cands)}
		}
		return nil, err
	}
	return e, nil
}

// taskMintOwnerScope is the #1831 phrase-mint uniqueness scope for
// epics/tasks: a candidate is taken if ANY of the owner's projects
// holds it. The phrase space (~2M) makes the design-0067 per-project
// scope insufficient for the resolution perimeter — the worker read
// (resolveTaskInWorkspace) resolves workspace-scoped and search
// resolves user-scoped, so a same-phrase row in a sibling project
// would resolve silently wrong. The per-project UNIQUE constraints
// remain as DB backstops; the owner-wide check is the mint's guard.
const taskMintOwnerScope = ` AND project_id IN (SELECT id FROM projects WHERE user_id=$2)`

// mintLadderMax bounds the deterministic counter-suffix rungs tried
// per draw before re-minting a fresh base (paranoid bound: a scope
// holding base..base-N all taken re-draws rather than suffixing
// deeper).
const mintLadderMax = 5

// mintUnique mints a #1831 phrase id with the deterministic collision
// ladder inside the caller's tx: draw a base phrase, then try base,
// base-2, base-3, … (shortid.WithCounterSuffix discipline) against the
// scope's existence check; a fully-exhausted ladder re-draws, bounded.
func mintUnique(ctx context.Context, q Queryer, table, prefix, scopeSQL string, scopeArgs ...any) (string, error) {
	for draw := 0; draw < 3; draw++ {
		base, err := mintBoardID(prefix)
		if err != nil {
			return "", err
		}
		id, err := arbitrateMint(ctx, q, table, base, scopeSQL, scopeArgs...)
		if err != nil {
			return "", err
		}
		if id != "" {
			return id, nil
		}
	}
	return "", fmt.Errorf("board: short-id mint exhausted for %s", prefix)
}

// arbitrateMint walks the collision ladder for one drawn base:
// candidate n is the base (n=1) or base-n (n>=2), returned as the
// first candidate the scope does not already hold; "" when every rung
// is taken (the caller re-draws).
func arbitrateMint(ctx context.Context, q Queryer, table, base, scopeSQL string, scopeArgs ...any) (string, error) {
	for n := 1; n <= mintLadderMax; n++ {
		candidate := base
		if n >= 2 {
			candidate = shortid.WithCounterSuffix(base, n)
		}
		var exists bool
		args := append([]any{candidate}, scopeArgs...)
		err := q.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM `+table+` WHERE short_id=$1`+scopeSQL+`)`, args...).Scan(&exists)
		if err != nil {
			return "", err
		}
		if !exists {
			return candidate, nil
		}
	}
	return "", nil
}

// writeTransition records one board_transitions row.
func writeTransition(ctx context.Context, q Queryer, taskID, from, to, evidence string, actor Actor) error {
	_, err := q.Exec(ctx, `
		INSERT INTO board_transitions (task_id, from_stage, to_stage, evidence_url, actor)
		VALUES ($1, $2, $3, NULLIF($4, ''), $5)`, taskID, from, to, evidence, actorViewOf(actor))
	return err
}

// unblockDependents re-derives is_blocked for non-terminal dependents of
// the given task (the reverse-edge cascade, §4.1-edges). Called in-tx on
// every →done write and its inverse.
func unblockDependents(ctx context.Context, q Queryer, taskID string, targetDone bool) (int64, error) {
	sql := `
		UPDATE tasks t SET is_blocked = `
	if targetDone {
		sql += `EXISTS(SELECT 1 FROM board_dependencies d
			JOIN tasks dep ON dep.id = d.depends_on_task_id
			WHERE d.task_id = t.id AND dep.stage <> 'done')`
	} else {
		sql += `true`
	}
	sql += `
		WHERE t.stage <> 'done'
		  AND EXISTS(SELECT 1 FROM board_dependencies d WHERE d.depends_on_task_id = $1 AND d.task_id = t.id)`
	tag, err := q.Exec(ctx, sql, taskID)
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}

// epicCompletionCheck (the drain/completion seam) moved to wrapup.go as
// wrapUpAwareEpicCompletion; the disabled-branch implementation is
// epicCompletionCheckPlain there (the statement above is byte-identical,
// D9).

// actorView is the persisted actor shape (board_events.actor,
// board_transitions.actor).
type actorView struct {
	Kind        string `json:"kind"`
	UserID      string `json:"user_id,omitempty"`
	Surface     string `json:"surface,omitempty"`
	ClaimToken  string `json:"claim_token,omitempty"`
	WorkspaceID string `json:"workspace_id,omitempty"`
	// SessionID attributes agent-surface actions to the creating session
	// (#1747 audit ruling). Empty on session-less surfaces.
	SessionID string `json:"session_id,omitempty"`
}

func actorViewOf(a Actor) []byte {
	v := actorView(a) //nolint:staticcheck // ST1016 opt-out: the struct exists for the JSON field tags/omitempty
	v.SessionID = a.SessionID
	b, _ := json.Marshal(v)
	return b
}

// criteriaAllMet reports whether every acceptance criterion is met (the
// Done guard's first half, ruling R2).
func criteriaAllMet(t *Task) bool {
	if len(t.AcceptanceCriteria) == 0 {
		return true
	}
	for _, c := range t.AcceptanceCriteria {
		if !c.Met {
			return false
		}
	}
	return true
}

// prAnchor extracts a conservative `pr:N` anchor from a task's tags (RC2;
// never free-text guessing).
func prAnchor(tags []string) (int, bool) {
	for _, tg := range tags {
		if strings.HasPrefix(tg, "pr:") {
			var n int
			if _, err := fmt.Sscanf(tg, "pr:%d", &n); err == nil && n > 0 {
				return n, true
			}
		}
	}
	return 0, false
}

func uuidNew() string { return uuid.NewString() }
