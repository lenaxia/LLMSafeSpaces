// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package board

// spawn_refusal.go — the typed spawn refusal (tsk-cloven-loggia-thirsts,
// the 2026-12-13 incident): a spawn the pod's own pre-flight REFUSED —
// the model leg does not route (agentd.ErrorCodeModelUnresolved: a
// configured model selection failed to resolve against the harness
// catalog the config writer rendered, or failed to land at the last
// materialize) — is not an ordinary spawn error. The pre-fix shape was
// the incident itself: a refused-doomed session would have been minted
// anyway, run model-blind on the harness default, produced zero-part
// turns, and burned lease episodes until the failure terminus, with
// every layer reading healthy. The refusal inverts that: the spawn
// never mints, the story carries a typed wait_reason (the operator
// reads WHY no worker is coming), and the failed-fire event classifies
// the episode as a refusal (spawn_refused) rather than a boot death
// (spawn_error) — the board answers "what happened to attempt N" with
// the config defect named.
//
// The error type crosses the spawner→service boundary (the production
// spawner closure in api/internal/app constructs it; the board service
// classifies it — pkg/board never imports the api package). It is a
// WRAP, not a replace: the underlying envelope detail (the unresolvable
// id, the available catalog) rides Error() verbatim.
//
// Not a claim revocation: the claim still sits and the lease-lapse
// ladder still owns convergence (R9's design — a spawn failure never
// revokes a claim). What changes is visibility: a refusal is cheap
// (~100ms, config-time) and now LOUD on the story row itself, while
// the operator fixes the model selection the board points at.

import (
	"context"
	"fmt"
	"log/slog"
)

// SpawnReasonRefused is the spawn-fire evidence reason for a
// pre-flight REFUSAL (the pod's model leg does not route): distinct
// from SpawnReasonError (the spawner itself failed — pod activation,
// charter dispatch, a provider 429 at boot). A refusal names a config
// defect the operator fixes; an error names an outage that heals.
const SpawnReasonRefused = "spawn_refused"

// SpawnRefusedError is the typed spawn refusal: the pod's pre-flight
// refused the spawn with code (agentd's typed error code —
// model_unresolved today) and detail (the unresolvable id / the
// available catalog / the marker's failed selection). Constructed by
// the production spawner when the dispatch envelope carries the typed
// code; classified by spawnSync (errors.As) to dress the story's
// wait_reason and type the failed-fire event.
type SpawnRefusedError struct {
	// Code is the pod's typed refusal code (agentd.ErrorCodeModelUnresolved).
	Code string
	// Detail is the pod's refusal detail verbatim — the operator-facing
	// half (what does not resolve, what would).
	Detail string
}

func (e *SpawnRefusedError) Error() string {
	return fmt.Sprintf("spawn refused (%s): %s", e.Code, e.Detail)
}

// composeSpawnRefusalWaitReason dresses the story's wait_reason: the
// typed code, then the pod's detail — capped at MaxWaitReasonBytes (a
// reason is a pointer for humans, never a charter).
func composeSpawnRefusalWaitReason(e *SpawnRefusedError) string {
	reason := fmt.Sprintf("spawn_refused (%s): %s", e.Code, e.Detail)
	if len(reason) > MaxWaitReasonBytes {
		keep := MaxWaitReasonBytes - 1
		for keep > 0 && !isRunelStart(reason[keep]) {
			keep-- // never split a UTF-8 rune
		}
		reason = reason[:keep] + "…"
	}
	return reason
}

// isRunelStart reports whether b is a UTF-8 lead byte (or ASCII) — the
// byte a truncated string may end on.
func isRunelStart(b byte) bool { return b&0xC0 != 0x80 }

// dressSpawnRefusalWaitReason writes the typed wait_reason onto the
// story row. Best-effort in the refusal's aftermath posture: the claim
// still sits and the ladder owns convergence; a failed dress is a WARN
// and the failed-fire event still classifies the episode. Guarded on
// the claim token — a row that moved while the spawn was in flight is
// not ours to dress.
func (s *Service) dressSpawnRefusalWaitReason(ctx context.Context, claim *Claim, e *SpawnRefusedError) {
	if claim == nil || claim.TaskID == "" || claim.ClaimToken == "" || e == nil {
		return
	}
	tag, err := s.q().Exec(ctx, `
		UPDATE tasks SET wait_reason=$2, updated_at=now()
		WHERE id=$1 AND claim_token=$3`,
		claim.TaskID, composeSpawnRefusalWaitReason(e), claim.ClaimToken)
	if err != nil {
		slog.WarnContext(ctx, "board: failed to dress the spawn-refusal wait_reason (the failed-fire event still records it)",
			"taskId", claim.TaskID, "error", err.Error())
		return
	}
	if tag.RowsAffected() == 0 {
		// The claim moved mid-spawn (lapsed/re-claimed): not ours to dress.
		slog.WarnContext(ctx, "board: spawn-refusal wait_reason not dressed — the claim moved mid-spawn",
			"taskId", claim.TaskID)
	}
}
