// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package board

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// claim_reaped.go — the reaped worker's typed answer
// (tsk-solvent-sunrise-verifies, the 2026-12-30 restart incident: a worker
// whose claim the stale-lease reap had taken moved its finished story to
// in_review and got "backlog→in_review is not enumerated" — a refusal that
// names the machine, not what happened to the worker).
//
// A platform reap stamps the reaped token's SHA-256 on its reclaim event
// (claimTokenFingerprint — the token itself never lands in the audit row or
// on the SSE stream). A later write carrying that token, refused because
// the row no longer holds it, is answered 409 claim_reaped naming when,
// why, and what to do next, instead of the generic stage/token class.
//
// Scope: the arms that stamp the fingerprint (the stale-lease chain
// reconcile, resume_reconcile.go). Another arm joins by adding the
// payload key to its reclaim event; the lookup is arm-agnostic.

// claimTokenFingerprintKey is the reclaim-event payload key carrying
// the reaped token's fingerprint.
const claimTokenFingerprintKey = "claim_token_sha256"

func claimTokenFingerprint(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// reapReasonProse renders a reclaim reason for the worker reading the
// refusal.
func reapReasonProse(reason string) string {
	switch reason {
	case ReclaimReasonStaleLease:
		return "your session showed no live-process evidence (no working presence, not in the workspace's live session set, no recent heartbeat)"
	case ReclaimReasonVerdictAnswered:
		return "your verdict was already recorded under this claim"
	default:
		return "the platform converged the claim"
	}
}

// claimReapedGuard answers "was THIS token reaped by the platform?" for a
// write the row's live token refused. nil = no reap record names the
// token (the caller's ordinary refusal stands). Read through q — the
// caller's own transaction when it holds one (the #2535 one-connection
// discipline).
func claimReapedGuard(ctx context.Context, q Queryer, taskID, shortID, token string) (*GuardError, error) {
	if token == "" {
		return nil, nil
	}
	var at time.Time
	var reason string
	err := q.QueryRow(ctx, `
		SELECT created_at, COALESCE(payload->>'reason','')
		FROM board_events
		WHERE item_id=$1 AND item_kind='task' AND action='reclaim'
		  AND payload->>'`+claimTokenFingerprintKey+`' = $2
		ORDER BY created_at DESC LIMIT 1`, taskID, claimTokenFingerprint(token)).Scan(&at, &reason)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	ref := shortID
	if ref == "" {
		ref = taskID
	}
	return &GuardError{Code: GuardClaimReaped, Detail: fmt.Sprintf(
		"your claim on %s was reaped at %s (reason: %s — %s). The story was re-queued: stop working it — do not retry this write, re-claim, or open a new PR; the next claim will pick it up (work you pushed stays on the branch for it)",
		ref, at.UTC().Format(time.RFC3339), reason, reapReasonProse(reason))}, nil
}
