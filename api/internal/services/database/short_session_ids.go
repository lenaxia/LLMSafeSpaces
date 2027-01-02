// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package database

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"github.com/lenaxia/llmsafespaces/pkg/shortid"
	"github.com/lenaxia/llmsafespaces/pkg/types"
)

// registerRetries bounds the mint's check-and-retry loop (ruling 3).
// Expected lifetime collisions ≈ 0.002% in a 10k-session workspace;
// 5 attempts make a lost race astronomically unlikely to surface.
const registerRetries = 5

// EnsureSessionRegistered is the registry's ONE row-birth statement
// (design 0066 §4.2; session anti-entropy ID1): the only DB write path
// that can create a session_index row or a short id. Its only caller is
// the registry's Create (sessionindex.Service.Create), which demands
// existence evidence first; every other writer is update-only.
//
// Mint in Go (crypto/rand over the 36-symbol alphabet — never SQL
// random, never a deterministic derivation), INSERT … ON CONFLICT
// (workspace_id, session_id) DO NOTHING, and on the unique-violation
// path re-mint and retry (ruling 3's check-and-retry). A pre-existing
// row without a short id (rollout backfill) is filled atomically by
// UPDATE … WHERE short_id IS NULL; a raced fill converges on re-read.
// Idempotent: re-registering returns the surviving short id, never
// re-mints.
//
// ID1 (S7's birth half): birth.Parent is written in the birth
// statement, so a subagent row is excluded from the top-level count
// from its first write. A pre-existing row with no parent link gets the
// birth's parent (never overwrites a link it already has).
//
// #1889 F1: the base is the LEDGER phrase when one is durably bound —
// a session re-registered after its row died (hard delete,
// post-grace reap) CONVERGES on its original phrase instead of a
// fresh mint. The ledger binding survives the row (migration 000047);
// a fresh mint is claimed into the ledger BEFORE the row is born.
//
// S4: the INSERT is tombstone-gated in the same statement; a tombstoned
// id answers types.ErrSessionTombstoned.
func (s *Service) EnsureSessionRegistered(ctx context.Context, workspaceID, sessionID string, birth types.SessionBirth) (string, error) {
	// #1756: the mint is a 3-word phrase; a collision (the partial
	// unique index raises 23505) re-mints with the DETERMINISTIC
	// counter suffix — base-2, then base-3, … — never a re-roll. The
	// BASE is drawn ONCE, outside the loop: two concurrent minters of
	// the same base converge on the same suffixed form (that is the
	// determinism the ruling buys — a fresh base per attempt would
	// diverge the racers for no benefit). #1889: the base is the
	// ledger phrase when bound (durable convergence), else the claim-
	// winning fresh mint.
	base := s.phraseBaseFor(ctx, workspaceID, sessionID)
	if base == "" {
		fresh, err := shortid.MintPhrase()
		if err != nil {
			return "", err
		}
		base = fresh
	}
	for attempt := 0; attempt < registerRetries; attempt++ {
		minted := base
		if attempt > 0 {
			minted = shortid.WithCounterSuffix(base, attempt+1)
		}
		tag, err := s.DB.ExecContext(ctx,
			`INSERT INTO session_index (workspace_id, session_id, short_id, parent_session_id, message_count, updated_at)
			 SELECT $1::text, $2::text, $3::text, NULLIF($4::text, ''), 0, NOW()
			 WHERE `+sessionTombstoneGate+`
			 ON CONFLICT (workspace_id, session_id) DO NOTHING`,
			workspaceID, sessionID, minted, birth.Parent)
		if err != nil {
			if isUniqueViolation(err) {
				// The (workspace_id, short_id) partial unique index
				// arbitrated a mint collision — re-mint.
				continue
			}
			return "", err
		}
		n, err := tag.RowsAffected()
		if err != nil {
			return "", err
		}
		if n == 1 {
			if attempt > 0 {
				// A suffixed birth won (the base phrase is owned by
				// another live row) — the ledger tracks the phrase the
				// row actually holds (#1889).
				s.recordPhraseLedger(ctx, workspaceID, sessionID, minted)
			}
			return minted, nil
		}
		// Row already exists: link a parent it lacks, then read back the
		// surviving short id.
		if birth.Parent != "" {
			if _, err := s.DB.ExecContext(ctx,
				`UPDATE session_index SET parent_session_id = $3, updated_at = NOW()
				 WHERE workspace_id = $1 AND session_id = $2 AND parent_session_id IS NULL
				   AND `+sessionTombstoneGate,
				workspaceID, sessionID, birth.Parent); err != nil {
				return "", err
			}
		}
		var existing sql.NullString
		err = s.DB.QueryRowContext(ctx,
			`SELECT short_id FROM session_index WHERE workspace_id = $1 AND session_id = $2`,
			workspaceID, sessionID).Scan(&existing)
		if errors.Is(err, sql.ErrNoRows) {
			// S4: no row and nothing inserted — the tombstone gate
			// refused the birth (or a delete raced the read-back).
			if s.sessionTombstoned(ctx, workspaceID, sessionID) {
				return "", types.ErrSessionTombstoned
			}
			continue
		}
		if err != nil {
			return "", err
		}
		if existing.Valid && existing.String != "" {
			// The row pre-dated the claim (born while the ledger was
			// degraded, or a raced birth): the ROW's phrase is the
			// truth the ledger must hold, or a later death+resurrection
			// would converge on the never-exposed claim instead (the
			// re-phrase class, #1889 r2 robustness finding 2).
			s.recordPhraseLedger(ctx, workspaceID, sessionID, existing.String)
			return existing.String, nil
		}
		// Pre-rollout row (short_id NULL): backfill atomically.
		filled, err := s.fillShortID(ctx, workspaceID, sessionID, minted)
		if err != nil {
			return "", err
		}
		if filled != "" {
			if attempt > 0 {
				s.recordPhraseLedger(ctx, workspaceID, sessionID, filled)
			}
			return filled, nil
		}
	}
	return "", fmt.Errorf("session registration did not converge (workspace %s, session %s) after %d attempts", workspaceID, sessionID, registerRetries)
}

// fillShortID backfills a NULL short_id on an existing row. The WHERE
// short_id IS NULL guard makes two racing replicas converge — exactly
// one UPDATE lands, the loser re-reads. Answers "" (nil error) when the
// caller should retry: the fill raced, or the mint collided.
func (s *Service) fillShortID(ctx context.Context, workspaceID, sessionID, minted string) (string, error) {
	var filled sql.NullString
	err := s.DB.QueryRowContext(ctx,
		`UPDATE session_index SET short_id = $3, updated_at = NOW()
		 WHERE workspace_id = $1 AND session_id = $2 AND short_id IS NULL
		 RETURNING short_id`,
		workspaceID, sessionID, minted).Scan(&filled)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) || isUniqueViolation(err) {
			return "", nil
		}
		return "", err
	}
	if filled.Valid {
		return filled.String, nil
	}
	return "", nil
}

// EnsureSessionPhrase is the registry's update-only phrase read (ID1):
// the short id of an EXISTING, untombstoned row, filling a NULL one (the
// rollout backfill) in place. It never inserts a row: an id with no row
// answers types.ErrSessionUnknown, a tombstoned id
// types.ErrSessionTombstoned.
func (s *Service) EnsureSessionPhrase(ctx context.Context, workspaceID, sessionID string) (string, error) {
	var base string
	for attempt := 0; attempt < registerRetries; attempt++ {
		var existing sql.NullString
		err := s.DB.QueryRowContext(ctx,
			`SELECT short_id FROM session_index
			 WHERE workspace_id = $1 AND session_id = $2 AND `+sessionTombstoneGate,
			workspaceID, sessionID).Scan(&existing)
		if errors.Is(err, sql.ErrNoRows) {
			return "", s.observeMiss(ctx, workspaceID, sessionID)
		}
		if err != nil {
			return "", err
		}
		if existing.Valid && existing.String != "" {
			return existing.String, nil
		}
		if base == "" {
			if base = s.phraseBaseFor(ctx, workspaceID, sessionID); base == "" {
				fresh, err := shortid.MintPhrase()
				if err != nil {
					return "", err
				}
				base = fresh
			}
		}
		minted := base
		if attempt > 0 {
			minted = shortid.WithCounterSuffix(base, attempt+1)
		}
		filled, err := s.fillShortID(ctx, workspaceID, sessionID, minted)
		if err != nil {
			return "", err
		}
		if filled != "" {
			if attempt > 0 {
				s.recordPhraseLedger(ctx, workspaceID, sessionID, filled)
			}
			return filled, nil
		}
	}
	return "", fmt.Errorf("session phrase fill did not converge (workspace %s, session %s) after %d attempts", workspaceID, sessionID, registerRetries)
}

// observeMiss classifies an update-only write that touched no row (ID1):
// a tombstoned id answers types.ErrSessionTombstoned, an existing row
// (the write was a no-op, e.g. the count rebuild's DISTINCT guard) nil,
// and anything else types.ErrSessionUnknown — the registry queues it
// for the adopter, it never mints it.
func (s *Service) observeMiss(ctx context.Context, workspaceID, sessionID string) error {
	var tombstoned, exists bool
	err := s.DB.QueryRowContext(ctx,
		`SELECT EXISTS (SELECT 1 FROM session_tombstones WHERE workspace_id = $1 AND session_id = $2),
		        EXISTS (SELECT 1 FROM session_index WHERE workspace_id = $1 AND session_id = $2)`,
		workspaceID, sessionID).Scan(&tombstoned, &exists)
	switch {
	case err != nil:
		return err
	case tombstoned:
		return types.ErrSessionTombstoned
	case exists:
		return nil
	default:
		return types.ErrSessionUnknown
	}
}

// execObserve runs one update-only, tombstone-gated session_index
// UPDATE and classifies a zero-row outcome (observeMiss).
func (s *Service) execObserve(ctx context.Context, workspaceID, sessionID string, res sql.Result, err error) error {
	if err != nil {
		return err
	}
	if n, rerr := res.RowsAffected(); rerr == nil && n == 0 {
		return s.observeMiss(ctx, workspaceID, sessionID)
	}
	return nil
}

// sessionTombstoneGate is the S4 writer gate: the row-birth INSERT
// selects its values WHERE this holds, and every update-only observation
// carries it in its WHERE, so a tombstoned session's row is never
// (re)born or written — the consult and the write are one statement. $1
// is the workspace id, $2 the session id (both text).
const sessionTombstoneGate = `NOT EXISTS (SELECT 1 FROM session_tombstones st WHERE st.workspace_id = $1::text AND st.session_id = $2::text)`

// sessionTombstoned reports whether the session carries a durable
// tombstone. Used only to classify a write the gate already refused, so
// a read error answers false (the refusal itself was in-statement).
func (s *Service) sessionTombstoned(ctx context.Context, workspaceID, sessionID string) bool {
	var one int
	err := s.DB.QueryRowContext(ctx,
		`SELECT 1 FROM session_tombstones WHERE workspace_id = $1 AND session_id = $2`,
		workspaceID, sessionID).Scan(&one)
	return err == nil
}

// FindSessionByShortID resolves a case-insensitive short id (ruling 2:
// OC-AB12CD34 resolves) to the canonical harness session id within the
// workspace. Per-workspace uniqueness (ruling 3) means at most one row.
// Returns "" when no session holds the short id.
func (s *Service) FindSessionByShortID(ctx context.Context, workspaceID, shortID string) (string, error) {
	var sessionID string
	err := s.DB.QueryRowContext(ctx,
		`SELECT session_id FROM session_index WHERE workspace_id = $1 AND lower(short_id) = $2`,
		workspaceID, shortid.Normalize(shortID)).Scan(&sessionID)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return sessionID, nil
}

// FindSessionsByAlias returns the workspace's sessions whose current
// title equals the alias under casefold+trim (design 0066 §4.4
// precedence 3). More than one row is the ambiguity the caller must
// refuse — NEVER auto-resolve (ruling 8). Aliases are computed, never
// stored: a rename changes future resolution immediately.
func (s *Service) FindSessionsByAlias(ctx context.Context, workspaceID, alias string) ([]types.SessionListItem, error) {
	// ORDER BY last_message_at DESC: the ambiguity payload's
	// "newest first" contract (review r1: the truncation to the top-3
	// must be deterministic, never DB-order-arbitrary).
	rows, err := s.DB.QueryContext(ctx,
		`SELECT session_id, title, short_id, last_message_at
		 FROM session_index WHERE workspace_id = $1 AND lower(btrim(title)) = $2
		 ORDER BY last_message_at DESC NULLS LAST, session_id ASC`,
		workspaceID, shortid.Normalize(alias))
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	out := make([]types.SessionListItem, 0)
	for rows.Next() {
		var item types.SessionListItem
		var title sql.NullString
		var shortID sql.NullString
		var lastMsg sql.NullTime
		if err := rows.Scan(&item.ID, &title, &shortID, &lastMsg); err != nil {
			return nil, err
		}
		if title.Valid {
			item.Title = title.String
		}
		if shortID.Valid {
			item.ShortID = shortID.String
		}
		if lastMsg.Valid {
			t := lastMsg.Time
			item.LastMessageAt = &t
		}
		out = append(out, item)
	}
	return out, rows.Err()
}

// ListWorkspaceIDsByOwner feeds the cross-workspace suggestion scope
// (§4.6): suggestions may only enumerate rows in workspaces the
// requester can already list.
func (s *Service) ListWorkspaceIDsByOwner(ctx context.Context, userID string) ([]string, error) {
	rows, err := s.DB.QueryContext(ctx,
		`SELECT id FROM workspaces WHERE user_id = $1 AND deleted_at IS NULL`, userID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	ids := make([]string, 0)
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// FindRefCandidatesAcrossWorkspaces exact-matches a ref across the
// given workspaces — short id case-insensitive, harness id
// byte-equal, alias casefolded. The wrong-workspace did-you-mean only:
// edit-distance scoring stays inside the caller's own workspace
// (bounded inventory, the #1667 covenant).
func (s *Service) FindRefCandidatesAcrossWorkspaces(ctx context.Context, workspaceIDs []string, ref string) ([]types.SessionListItem, error) {
	if len(workspaceIDs) == 0 {
		return nil, nil
	}
	// IN-list expansion (not = ANY($1)): stays driver-portable and
	// mock-friendly; the set is the owner's bounded workspace list.
	args := make([]any, 0, len(workspaceIDs)+2)
	placeholders := make([]string, 0, len(workspaceIDs))
	for i, id := range workspaceIDs {
		placeholders = append(placeholders, fmt.Sprintf("$%d", i+1))
		args = append(args, id)
	}
	// TWO ref bindings (review r1 finding 2): the normalized (lower-
	// cased) form for the case-insensitive short-id and alias matches,
	// and the RAW form for the legacy harness id's BYTE-equal match —
	// harness ids are case-sensitive; lowercasing the needle would
	// make every mixed-case ses_… row unmatchable.
	args = append(args, shortid.Normalize(ref), ref)
	normIdx, rawIdx := len(args)-1, len(args)
	rows, err := s.DB.QueryContext(ctx,
		fmt.Sprintf(`SELECT workspace_id, session_id, title, short_id, last_message_at
		 FROM session_index
		 WHERE workspace_id IN (%s)
		   AND (lower(short_id) = $%d OR session_id = $%d OR lower(btrim(title)) = $%d)`,
			strings.Join(placeholders, ", "), normIdx, rawIdx, normIdx),
		args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	out := make([]types.SessionListItem, 0)
	for rows.Next() {
		var item types.SessionListItem
		var title sql.NullString
		var shortID sql.NullString
		var lastMsg sql.NullTime
		if err := rows.Scan(&item.Workspace, &item.ID, &title, &shortID, &lastMsg); err != nil {
			return nil, err
		}
		if title.Valid {
			item.Title = title.String
		}
		if shortID.Valid {
			item.ShortID = shortID.String
		}
		if lastMsg.Valid {
			t := lastMsg.Time
			item.LastMessageAt = &t
		}
		out = append(out, item)
	}
	return out, rows.Err()
}

// --- #1757: workspace phrase IDs -------------------------------------------

// workspacePhraseRetries bounds the fleet-unique check-and-retry.
// Workspaces are fleet-scarce; collisions are correspondingly rare.
const workspacePhraseRetries = 5

// EnsureWorkspacePhraseRegistered mints and persists a workspace's
// phrase id (idempotent — re-registering returns the surviving
// phrase). The global partial unique index (phrase_id WHERE NOT NULL
// AND deleted_at IS NULL) arbitrates races across replicas. Soft-
// deleted rows are never written (their phrases are unresolvable by
// the live-only lookup — a mint onto a dead row would be a pointless
// write); the seam answers ("", nil) when there is nothing live to
// converge onto.
func (s *Service) EnsureWorkspacePhraseRegistered(ctx context.Context, workspaceID string) (string, error) {
	for attempt := 0; attempt < workspacePhraseRetries; attempt++ {
		minted := shortid.MintWorkspacePhrase()
		tag, err := s.DB.ExecContext(ctx,
			`UPDATE workspaces SET phrase_id = $2, updated_at = NOW()
			 WHERE id = $1 AND (phrase_id IS NULL OR phrase_id = '')
			 AND deleted_at IS NULL`,
			workspaceID, minted)
		if err != nil {
			if isUniqueViolation(err) {
				continue // fleet collision — fresh draw
			}
			return "", err
		}
		n, err := tag.RowsAffected()
		if err != nil {
			return "", err
		}
		var phrase sql.NullString
		readErr := s.DB.QueryRowContext(ctx,
			`SELECT phrase_id FROM workspaces WHERE id = $1`, workspaceID).Scan(&phrase)
		if readErr != nil {
			return "", readErr
		}
		if n == 1 || (phrase.Valid && phrase.String != "") {
			return phrase.String, nil
		}
		// n == 0 with a NULL/empty read-back: the row is soft-deleted
		// (or vanished) — nothing live to converge onto, not a retry
		// case. NULL-aware scan per the GetWorkspace convention
		// (database.go) — a plain string errors on the NULL that
		// migration 00038 leaves on every legacy row.
		return "", nil
	}
	return "", fmt.Errorf("workspace phrase registration did not converge (%s) after %d attempts", workspaceID, workspacePhraseRetries)
}

// FindWorkspaceIDByPhrase resolves a case-insensitive workspace
// phrase to the workspace UUID — FLEET scope (unlike session phrases,
// workspace phrases are globally unique). "" when no live workspace
// holds the phrase.
func (s *Service) FindWorkspaceIDByPhrase(ctx context.Context, phrase string) (string, error) {
	var id string
	err := s.DB.QueryRowContext(ctx,
		`SELECT id FROM workspaces WHERE phrase_id = $1 AND deleted_at IS NULL`,
		shortid.Normalize(phrase)).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return id, nil
}

// FindWorkspaceIDByName resolves a workspace NAME to the UUID — the
// unambiguous-only input form of the #1757 deprecation window (names
// are caller-owned and may collide: 0 or >1 rows is a miss).
func (s *Service) FindWorkspaceIDByName(ctx context.Context, userID, name string) (string, error) {
	rows, err := s.DB.QueryContext(ctx,
		`SELECT id FROM workspaces WHERE user_id = $1 AND lower(name) = lower($2) AND deleted_at IS NULL`,
		userID, name)
	if err != nil {
		return "", err
	}
	defer func() { _ = rows.Close() }()
	ids := make([]string, 0, 2)
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return "", err
		}
		ids = append(ids, id)
	}
	// r1: a mid-iteration stream failure must surface as an error on
	// EVERY cardinality path — previously only the exactly-one-row
	// return checked rows.Err(), folding a broken stream into a clean
	// "absent"/"ambiguous" miss (a confident 404 on infra fault).
	if err := rows.Err(); err != nil {
		return "", err
	}
	if len(ids) != 1 {
		return "", nil // ambiguous or absent — never guess
	}
	return ids[0], nil
}
