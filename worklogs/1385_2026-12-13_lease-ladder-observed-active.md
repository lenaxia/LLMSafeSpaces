# Worklog: The lease ladder's platform-observed-active deferral — a streaming pi worker is never reclaimed for lease quiet

**Date:** 2026-12-13
**Session:** Fix the board's liveness model after the 2026-12-12 failed-while-alive incident (tsk-tinted-turbine-masks)
**Status:** Complete

---

## Objective

Stop the lease ladder from reclaiming claims whose workers are demonstrably working. The 2026-12-12 incident, observed twice (`tsk-fallow-pamphlet-pearls`, `tsk-sober-column-masks`): both stories reached the `failed` terminus (attempts exhaustion / lease-wedge verdict) while their workers were ALIVE, attached, and streaming — both later landed APPROVED, merged PRs (#2299, #2301). A pi worker deep in a multi-hour review-remediation or coding turn sees board messages only at turn boundaries, so it cannot answer a lease nudge mid-turn; the wedge clock runs out and the claim is reclaimed from under a working session. The board's liveness model measured heartbeat cadence, not platform-observed activity — the exact observation the docs' contract already names ("a session streaming or tool-calling for an hour never trips") was never consulted for pi rows.

---

## Work Completed

### The incident's mechanics, traced (pre-fix)

A lapsed victim whose assignee's presence row is diagnostic-class (harness=`pi`, design 0073 §3.4's scoping — the fold has no durable tool-event log, so the class was diagnostic-only pending the §11 lane-5 journal) took this path in `decideV3` (pkg/board/ladder_v3.go): `!f.row.Authority` short-circuits every R4 deferral and the R3 ordinal arm → the no-evidence floor (`noEvidenceQuietDecision`) → nudge (unanswerable mid-turn) → one measure window later, no heartbeat (impossible mid-turn) and no ordinal answer (structurally impossible for a pi row — `toolAnswered` filters on Authority) → the wedge verdict: `stage='failed'`, `failure_count+1`, claim torn up. Meanwhile the pi publisher (cmd/workspace-agentd/board_presence_publisher.go, `piPresenceTickOnce`) re-published `state=mid_turn` with a fresh busy-age-anchored `turn_started_at` every 30s. The busy belt could not catch the class: its bounds (`boardBusyRenewCap=3`, the #2043 progress-lapse suppression at 90m without a board advance — exactly a long turn's shape) were built for the advisory map, and the incident's turns outlived them.

### The fix — one arm in `decideV3` (pkg/board/ladder_v3.go)

Placed AFTER the R1 response channel and the R3 reaction rung, BEFORE the no-evidence floor:

```go
if f.row != nil && !f.row.Authority && f.row.EffectiveState == PresenceStateMidTurn {
    // past MidTurnCeiling → the stuck_turn owner question
    return v3Decision{kind: v3DecideDefer, source: RenewSourceObservedActive}
}
```

A diagnostic-class row whose FRESH mid_turn state attests the session is streaming/tool-calling right now holds the claim: `defer` (renew-in-place, freeze-class, audited `source=observed_active` — `RenewSourceObservedActive`, the S4 lease event carries the source), no nudge to a session that cannot see one, no wedge on a worker the platform can see working. Both bounds are the read model's own honesty, structurally un-latchable: the 5m freshness decay (`effectivePresenceState`, presence.go — a dead/reaped pi session stops being re-published, decays to unknown, and takes today's no-evidence floor verbatim) and the MidTurnCeiling (4h — the owner question `stuck_turn`, the same bound the authority R4 arm rides; the pi `turn_started_at` derives from the statusz busy age, monotone for a busy session, so a latched-busy row escalates too). §3.4's scoping stands everywhere else: pi rows never answer R3 ordinals, never drive due-marks (§3.5 untouched), never mint the dead-evidence reclaim.

### The seam, made findable

`decideV3`'s decision-order header, `PresenceRow.Authority`'s field doc, presence.go's harness-class header, and stage.go's Heartbeat doc all name the arm; `RenewSourceObservedActive` names it in every audit row and lease event. R1 (heartbeat cadence, a worker that CAN answer) runs BEFORE the arm, so the response-channel UX is unchanged — the deferral is the hold for workers that cannot answer.

### The superseded pin, rewritten

`TestV3Decide_PiRowsNeverCarryAuthority` (pkg/board/ladder_v3_decide_unit_test.go) pinned the pre-incident posture (a pi mid_turn row as the no-evidence floor; wedge on a live sentinel) — exactly the 2026-12-12 failure mode. Rewritten as `TestV3Decide_PiRowsNeverCarryOrdinalAuthority` with the supersession note and the still-true legs: no R3 reaction renewal from a pi row's ordinals, no dead-evidence reclaim, no R4 deferral sources (opencode-scoped).

---

## Key Decisions

- **The deferral's evidence is the presence row, not the advisory busy map.** The row is the published truth (the design's own #2132 posture: "the busy map is advisory; the row at the settle is the fact"); the belt stays capped/suppressed for no-row victims. A row-backed hold is bounded by freshness + ceiling, not by the busy cap or the #2044 strike budget — the same posture the authority R4 deferrals already carry ("a deferral is not a strike — its bounds are freshness and ceiling").
- **Session GONE: the fast path stays authority-only.** The dead-evidence reclaim keys on an authority-class `dead` row, exactly as before. A diagnostic-class session has no dead state to publish (the pi fold derives from statusz, which has none; a reaped session simply leaves the snapshot): "gone" for a pi session is observed as silence — the row decays or was never published — which is the no-activity class the nudge→wedge ladder was built for. No fast path is minted for diagnostic rows (a pi `dead` row falls to the quiet arms — pinned).
- **Session ALIVE but SILENT (idle/unknown/decayed): never the fast reclaim.** The ordinary ladder: nudge (an idle session is woken by delivery), then heartbeat-or-wedge. A silent-but-alive worker that CAN answer keeps its claim by answering — the wedge for a genuinely silent pi worker remains reachable exactly as today.
- **Session ALIVE and ACTIVE (fresh mid_turn): never reclaimed for lease quiet.** The observed-active deferral holds the claim while the attestation holds; the 4h ceiling turns the unbounded case into the owner's question, never the machine's verdict.
- **R1 runs before the arm.** A post-nudge heartbeat keeps today's renewal (measure-window quantum, strike counting, slot cleared) instead of being shadowed by a deferral — the charter's "no change to the nudge UX for workers that CAN heartbeat."
- **v2 graph untouched.** Production runs v3 (flag default-on, config.go `board.ladderV3=true`); the v2 arms' busy belt bounds are deliberate design (#2043/#2044 remediations) for the advisory-map era and stay as they are.

---

## Blockers

None. (govulncheck GO-2026-7052 is fleet-wide environmental red — dependency versions this diff does not touch — never chased.)

---

## Tests Run

Born-red discipline: the pins were authored and run against the pre-fix tree first.

- Pre-fix (born-red), `TEST_DATABASE_URL=… go test -tags=integration -count=1 -run 'TestBoardSuite/TestPin_V3_OA' ./pkg/board/` — **FAIL (by design)**: OA1 red at pass 1 (lease not renewed — the nudge's measure window) and pass 2 (`stage="failed"`, the wedge verdict, claim token NULL — the incident's terminus); OA1b red (wedge on the queued-sentinel shape); OA2 red (no escalation). Controls green pre-fix: OA3 (`…/TestPin_V3_OA3` — silent pi sessions still nudge + wedge) and OA4 (`…/TestPin_V3_OA4` — idle row still nudged; heartbeat response still renews).
- Post-fix, unit truth table: `go test -count=1 -run 'TestV3Decide' ./pkg/board/` — **pass** (including the new `TestV3Decide_ObservedActive_*` rows and the rewritten authority-scoping pin).
- Post-fix, integration pins: `go test -tags=integration -count=1 -run 'TestBoardSuite/TestPin_V3_OA' ./pkg/board/` — **pass** (OA1 stays claimed across three wedge-window lapses; OA1b never wedges with a live sentinel; OA2 escalates stuck_turn; OA3/OA4 controls unchanged).
- Full board suite: `go test -count=1 -timeout 600s ./pkg/board/` — **pass**; `go test -tags=integration -count=1 -timeout 900s ./pkg/board/` — **pass** (all 16-row matrix pins re-run green).
- `go build ./...` — pass; `go vet ./pkg/board/` — pass; `make fmt-check` — pass (exit 0); full-repo `golangci-lint run --timeout=15m` — **0 issues**.

---

## Next Steps

None for this story (complete; PR #2303). If a future session revisits the class: design 0073's §11 lane-5 pi durable tool-event journal would promote pi rows to full R3 ordinal authority (the reaction evidence), at which point `toolAnswered`'s Authority filter could widen and the observed-active arm's evidence would gain the ordinal leg — the two changes are orthogonal and compose.

---

## Files Modified

- `pkg/board/ladder_v3.go` — the observed-active deferral arm in `decideV3` + `RenewSourceObservedActive` + the decision-order header.
- `pkg/board/ladder_v3_decide_unit_test.go` — the superseded pin rewritten (`TestV3Decide_PiRowsNeverCarryOrdinalAuthority`).
- `pkg/board/ladder_v3_observed_active_unit_test.go` — new: the hermetic truth table for the arm.
- `pkg/board/ladder_v3_observed_active_pins_test.go` — new: the store-backed born-red pins (OA1/OA1b/OA2 + OA3/OA4 controls).
- `pkg/board/presence.go` — harness-class header + `Authority` field doc name the arm's exception.
- `pkg/board/stage.go` — the Heartbeat doc's liveness sentence names the platform-observed posture.
- `worklogs/1385_2026-12-13_lease-ladder-observed-active.md` — this entry.
