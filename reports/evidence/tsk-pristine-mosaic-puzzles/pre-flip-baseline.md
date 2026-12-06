# Pre-flip baseline — 2026-12-06T03:37:30Z

## Deployment state
- API image: ghcr.io/lenaxia/llmsafespaces/api:0.44.25 (pods 6b94457f4d-6h8rx 10.69.8.116 / 6b94457f4d-6ngdt 10.69.4.120, 2/2)
- Chart: llmsafespaces-0.12.26_39186ec8bbe6 (appVersion 0.44.25)
- Flags (live env, API): LLMSAFESPACES_BOARD_PRESENCEV2=true; LLMSAFESPACES_BOARD_LADDERV3 **absent** (v0.44.25 predates the lane-2 chart wiring — engine consult OFF)
- Flags (live, agentd): LLMSAFESPACES_BOARD_PRESENCE_PUBLISHER **absent** → default OFF (v0.44.25 agentd: publisher dark)
- 0073 lanes in prod: lane 0 (honest render) + lane 1 (publisher code, flag off) + lane 2 (consult code, flag off) + lane 6; lane 3 (PR #2181) unmerged

## Counters (both API replicas, direct /metrics scrape)

### API pod 10.69.8.116
board_due_marks_total{trigger="event"} 4
board_due_marks_total{trigger="sweep_lapse"} 25
board_heartbeat_noadvance_cycles_total 12
board_ladder_fresh_due_mark_guard_total 0
board_ladder_heartbeat_lapse_total 9
board_ladder_nudges_total 17
board_ladder_wedges_total 1
board_lease_renewals_total{source="busy_gate"} 1
board_lease_renewals_total{source="movement"} 3
board_spawn_fires_failed_total 8
board_turn_advances_total 0

### API pod 10.69.4.120
board_due_marks_total{trigger="event"} 7
board_due_marks_total{trigger="sweep_lapse"} 27
board_heartbeat_noadvance_cycles_total 19
board_ladder_fresh_due_mark_guard_total 2
board_ladder_heartbeat_lapse_total 8
board_ladder_nudges_total 18
board_ladder_wedges_total 1
board_lease_renewals_total{source="busy_gate"} 3
board_lease_renewals_total{source="movement"} 3
board_spawn_fires_failed_total 13
board_turn_advances_total 0

## Aggregates (sum across replicas)
- due_marks: event=11, sweep_lapse=52, presence=0 → (event+presence)/all = 11/63 ≈ 17.5% (pre-flip; the ≥90% target is the v3-on posture)
- wedges_total=2, noadvance_cycles=31, heartbeat_lapse=17, fresh_due_mark_guard=2, spawn_fires_failed=21
- v3 counters (board_ladder_v3_*) ABSENT — engine consult off, as designed pre-flip

## board_health (platform surface, same timestamp)
- active_leases: 2 (this story + tsk-turbid-scroll-refrains)
- pending_input_by_origin: {"escalated":1} (tsk-cozy-javelin-waits, attempts-exhausted lane-5 row — pre-existing, not a wedge)
- event_channel: last_fold_age_seconds=9223372036.854776 (the never-folded honest render), degraded=true, claims_active=2, stale_claims=2
- No presence-channel line yet (publisher dark — the lane-3 line appears once rows exist)

## Interpretation for the soak
Pre-flip, the ladder entries are sweep_lapse-dominated (52/63) with the event leg at 11 — the
v2-era shape the design's §3.5 presence leg and the v3 consult are meant to invert: with the
publisher + consult default-on, event+presence should carry ≥90% of entries, wedges should
stay at zero-on-fresh-rows (the F8 belt + F4 rule), and the stuck_turn escalation counter
becomes the honest false-positive meter.
