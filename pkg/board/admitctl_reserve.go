// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package board

// admitctl_reserve.go — the owner reserve (design 0082 §4.5, story S4a):
// a small seat budget above the per-owner claim cap that only a HUMAN's
// own action may spend, so a release blocker a person starts by hand
// does not wait behind the owner's running workers.
//
//   - Who: M2 (task_start) and M3 (the manager pending exit) when the
//     actor is the user on the REST/UI surface. Workers delegate as the
//     owner (R7) on the agent surfaces and never spend it.
//   - When: only when the owner level is full. Every other cap still
//     binds — the project's worker_slots, the instance cap, the physical
//     gates, and (for task_start) the workspace fleet.
//   - Accounting: a reserve seat counts in the owner's in_use, so while
//     it is held nothing new is admitted until in_use < cap again.
//   - Conversion: every admission (under the owner lock) and the sweep
//     convert the oldest reserve row back to admitted once it fits under
//     the cap (FOR UPDATE SKIP LOCKED; a locked row waits for the next
//     decision), so the reserve frees again.
//   - Eviction: reserve workers sort LAST in the quota victim order
//     (quota_evict.go), never exempt.
//
// The reserve is the `hierarchical` policy's; under `legacy` and `flat`
// no admission spends it (rows already holding it still convert).

import (
	"context"
	"errors"
	"log/slog"

	"github.com/jackc/pgx/v5"
)

// OwnerReserveSettingKey is the instance setting the reserve size is read
// from (pkg/settings schema; default DefaultOwnerReserve).
const OwnerReserveSettingKey = "board.ownerReserve"

// DefaultOwnerReserve is the owner reserve's size when no source is
// installed (owner decision, design 0082 §12 item 2: one seat).
const DefaultOwnerReserve = 1

// OwnerReserveSource answers the reserve size, read once per human
// admission (production wires the cached instance settings service).
type OwnerReserveSource func(ctx context.Context) int

// WithOwnerReserveSource installs the per-decision reserve-size read.
// nil (the default) reads DefaultOwnerReserve.
func WithOwnerReserveSource(src OwnerReserveSource) Option {
	return func(s *Service) { s.reserveSrc = src }
}

// ownerReserve reads the reserve size for one decision (negative reads 0).
func (s *Service) ownerReserve(ctx context.Context) int {
	n := DefaultOwnerReserve
	if s.reserveSrc != nil {
		n = s.reserveSrc(ctx)
	}
	if n < 0 {
		return 0
	}
	return n
}

// humanActed is the reserve's actor check (design §4.5, §12 item 3): the
// request's actor is the user on the REST/UI surface — not a worker
// delegating as the owner (R7) on the agent or agent-manager surface, and
// not a system actor.
func humanActed(a Actor) bool {
	return a.Kind == ActorUser && a.Surface == SurfaceREST
}

// reserveFor is the reserve an admission by actor may use: the policy's
// size when the policy carries the reserve and a human acted, else 0.
func (s *Service) reserveFor(ctx context.Context, a Actor) int {
	if !humanActed(a) || s.AdmissionPolicy(ctx) != AdmissionPolicyHierarchical {
		return 0
	}
	return s.ownerReserve(ctx)
}

// reserveVictimSQL selects the owner's oldest seat-holding reserve row,
// SKIP LOCKED: an owner-lock holder never blocks on a row (design §4.6).
const reserveVictimSQL = `
	SELECT ts.id::text, ts.project_id::text FROM tasks ts
	WHERE ts.project_id IN (SELECT p.id FROM projects p WHERE p.user_id = $1)
	  AND ts.claim_admission = 'reserve' AND ` + seatHeldWhere + `
	ORDER BY ts.stage_entered_at, ts.id
	FOR UPDATE SKIP LOCKED
	LIMIT 1`

// convertReserveTx is convert_reserve (design §4.4.4, §4.5): under the
// owner lock, while reserve seats are held and one fits under the cap —
// the admitted seats (in_use − reserve_in_use) below C_O; for the default
// one-seat reserve that is in_use − 1 < C_O — the oldest reserve row
// becomes admitted and a reserve_converted audit event is written. A
// locked row ends the pass (the next decision or the sweep converts it).
// k is updated in place so a drive's census stays exact.
func (s *Service) convertReserveTx(ctx context.Context, tx pgx.Tx, k *ownerCensus) ([]Event, error) {
	var evts []Event
	for k.OwnerReserveInUse > 0 && k.OwnerInUse-k.OwnerReserveInUse < s.cfg.UserClaimCap {
		var id, projectID string
		if err := tx.QueryRow(ctx, reserveVictimSQL, k.Owner).Scan(&id, &projectID); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				break
			}
			return nil, err
		}
		if _, err := tx.Exec(ctx, `UPDATE tasks SET claim_admission='admitted', updated_at=now()
			WHERE id=$1 AND claim_admission='reserve'`, id); err != nil {
			return nil, err
		}
		evt, err := recordEventTx(ctx, tx, projectID, "engine:reserve_converted:"+id+":"+uuidNew(), "reserve_converted",
			"task", id, Actor{Kind: ActorSystem, Surface: "engine"},
			map[string]any{"task_id": id, "owner_in_use": k.OwnerInUse, "owner_cap": s.cfg.UserClaimCap})
		if err != nil {
			return nil, err
		}
		evts = append(evts, evt)
		k.OwnerReserveInUse--
		if ps := k.project(projectID); ps != nil {
			ps.ReserveInUse--
			ps.AdmittedInUse++
		}
	}
	return evts, nil
}

// rcReserveConversions is the conversion's sweep arm (design §4.5: "the
// same conversion runs in the sweep, so it happens even without
// admissions"): every owner holding a reserve seat, under the owner
// try-lock (a busy owner is converted by the holder's decision or the
// next sweep).
func (s *Service) rcReserveConversions(ctx context.Context) (int, error) {
	rows, err := s.q().Query(ctx, `
		SELECT DISTINCT p.user_id::text FROM tasks ts
		JOIN projects p ON p.id = ts.project_id
		WHERE ts.claim_admission = 'reserve' AND ts.claim_token IS NOT NULL
		ORDER BY 1`)
	if err != nil {
		return 0, err
	}
	var owners []string
	for rows.Next() {
		var o string
		if err := rows.Scan(&o); err != nil {
			rows.Close()
			return 0, err
		}
		owners = append(owners, o)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}
	converted := 0
	for _, o := range owners {
		n, err := s.convertOwnerReserve(ctx, o)
		if err != nil {
			slog.WarnContext(ctx, "board: reserve conversion sweep failed for one owner (the next decision or sweep retries)",
				"owner", o, "error", err)
			continue
		}
		converted += n
	}
	return converted, nil
}

func (s *Service) convertOwnerReserve(ctx context.Context, owner string) (int, error) {
	tx, err := s.store.pool.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	ok, err := s.tryOwnerLock(ctx, tx, owner)
	if err != nil || !ok {
		return 0, err
	}
	k, err := ownerCensusQ(ctx, txQ{tx}, owner)
	if err != nil {
		return 0, err
	}
	evts, err := s.convertReserveTx(ctx, tx, k)
	if err != nil {
		return 0, err
	}
	if len(evts) == 0 {
		return 0, nil
	}
	return len(evts), s.commitPublishing(ctx, tx, evts...)
}
