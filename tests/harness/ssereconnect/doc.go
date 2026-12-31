// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

// Package ssereconnect implements the REV-2 harness-behavior contract's
// B6 suite: HarnessSSEReconnectBusyTruth — stream integrity (contract
// docs/harness-behavior-contract.md §2 B6, §0.4, §5 rules 2/5/6, §6).
//
// B6's statement: forcing the stream down mid-turn and reconnecting
// restores the CURRENT live state — busy/settled truth matching the
// harness's actual state, not a replay of stale events; events missed
// during the gap are accounted (the fold/replay contract); torn or
// malformed frames are counted and typed, never silently swallowed; and
// repeated disconnect/reconnect cycles (5×) hold the contract. An
// unhonored cursor emits resync — the silent empty replay is impossible
// by construction.
//
// Pinned failure class: IC-3 (envelope tears) + IC-4 (stale busy after
// reconnect). Precedent instances: the owner-observed opencode reconnect
// staleness ("not properly reconnect its sse stream to show busy
// status" — the session-view resume class); the P0 client-ahead
// silent-empty replay; the 2026-12-18 reconnect-storm incident shape
// (rapid reconnect cycles re-attaching the session set wedging the
// stream / producing phantom busy).
//
// # The suite's shape (the ONE-implementation rule, contract §0.3/§6)
//
// ONE implementation parameterized by the harness handle (Handle — the
// ONE registry's id, pkg/agent/harness_registry.go, read through
// agent.KnownHarnesses()). The suite is harness-blind: the handle
// contributes only its §1.3 capability-flag declarations (the
// witness.settle binding and the delivery.async_queue binding, mirrored
// from the contract's §1.3 registry with citations) — never an
// assertion. A third harness complying with the registry is driven by
// this suite automatically (zero framework changes); a drift between
// the mirror and the registry goes red on the handle pin.
//
// The matrix (tier 1, the fake world, NO credentials — CI runs it on
// every -short pass):
//
//	forced disconnect (mid-turn / mid-tool-call / idle)
//	  × the handle (every registered harness)
//	  × 5 reconnect cycles
//
// asserting, per reconnect:
//
//   - current-state restore: the reconnecting fold, the authority's
//     projection (the design-0055 busy authority — the aggregator's
//     truth surface) and a fresh GetSnapshot give the SAME answer, and
//     it is the harness's ACTUAL scripted phase (busy mid-turn with the
//     live-turn never-idle guard; the RUNNING tool part in-flight on
//     the mid-tool timing; idle only after the settle witness landed);
//   - the settle-after-reconnect path: the turn continues post-reconnect,
//     the declared witness lands, idle propagates within the bound, and
//     busy never latches afterwards;
//   - fold accounting: every emitted event is accounted — applied live,
//     replayed from the durable seq cursor, or explicitly
//     dropped-with-record (superseded by the resync's snapshot). No
//     loss, no duplication, no re-ordered replay (foldLedger.verify);
//   - the eventbroker's replay-ordering CONTRACT (the tier-1 pins
//     TestSSEReplayOrdering/TestUserBroker own the broker-internal
//     ring mechanics; this suite extends — does not duplicate — them
//     at the interface level): publish order == apply order across all
//     forced cycles, gapless seq, resync on every unhonored cursor.
//
// Plus the incident legs: the reconnect-storm leg (2026-12-18 shape),
// the torn/malformed-frame classification arms, and the resync-covers-
// the-gap leg (a cursor below the ring's low-water degrades to the
// honest snapshot-first fallback — dropped events recorded, never
// silent). The born-red discipline is world-level, not comparator-only:
// TestWorldBornRed_StaleBusyAfterReconnectRedsTheSuite drives the
// 2026-12-14 stale-busy-after-reconnect shape (the owner-observed
// "not properly reconnect its sse stream to show busy status" class)
// THROUGH the real machinery — the scripted markDefect suppresses one
// state mark while the harness's actual phase advances — and requires
// the suite's own busy-truth contract to name the violation
// (stale-idle on the reconnecting fold; all-surface phantom busy on
// the storm arm).
//
// # The world (the newWiringEnv precedent, importable pieces only)
//
// The fake world is REAL machinery end-to-end except the harness
// process: the production sessionstate.Authority (ordered fanout, the
// durable seq cursor, the design-0069 replay ring, the ONE busy
// vocabulary), its REAL ABI HTTP surface (authority.Handler() —
// Events/GetSnapshot behind Basic auth), and the REAL client-side fold
// (pkg/abi/abiclient — the discard rule, the resume cursor, the
// resync/snapshot-first recognition; the same implementation the API's
// shadow consumer runs). The fake harness is a scripted stream at the
// CONTRACT level feeding authority.Ingest through a contract-identity
// parser — the per-harness wire translation stays in the adapters
// (pkg/agent/{pi,opencode}), where it belongs; a suite-local wire fake
// would violate the ONE-implementation rule's spirit (tests/harness/
// README.md construction notes).
//
// # The tiers (contract §0.5, §6)
//
// Tier 1 (this package's fake world) is the per-PR wall: the
// disconnect-injection driver, the 5-cycle matrix, the fold-accounting
// ledger, the busy-truth assertions and the skip shapes run WITHOUT
// credentials (go test -short ./... exercises them in CI).
// Tier 2/3 (the real-LLM legs, realllm_leg.go) drive the REAL harness
// handle's adapter and the pod's agentd ABI surface across real forced
// disconnects; they SKIP LOUDLY naming every missing credential
// (LLM_BASE_URL/LLM_API_KEY/LLM_MODEL — the local/test.sh pattern,
// governance rule 5: a SKIP is never a pass) and name the flag on any
// flag-off arm (delivery.async_queue OFF on opencode — #755, the
// CLOSED SEV1). Budgets are loud-exceed (rule 4).
package ssereconnect
