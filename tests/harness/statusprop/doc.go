// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

// Package statusprop implements the REV-2 harness-behavior contract's
// B3 completing suite — `HarnessStatusPropagationEdges`
// (docs/harness-behavior-contract.md §2 B3, §6's tier-2 column:
// "spawn/restore/restart/re-claim/upgrade × busy/settled/failed, real
// restarts, bounded windows, no phantom claims"; the same suite is
// B7's tier-2 edge legs). It is ONE implementation parameterized by
// the harness handle (§0.3 rule 4): the handle is the registered
// harness id from the ONE registry (pkg/agent/harness_registry.go via
// agent.KnownHarnesses), the adapters translate, and this package
// carries ZERO per-harness assertions — a test here that names a
// harness is a directive violation (§7), not a convention choice.
//
// The matrix (15 cells — 5 lifecycle edges × 3 turn phases):
//
//	spawn    — the session is born: idle-or-absent truth at rest, never busy
//	           at spawn (the never-prompted footprint is not turn activity);
//	           a driven turn's busy/settled/failed truth propagates within
//	           the window.
//	restore  — the released/reaped session (B10's release, #1627's
//	           reversible contract): the truth folds idle-or-absent and is
//	           sampled NEVER busy across the window (a reap NEVER produces a
//	           phantom busy — the design-0050 class); re-attach on demand
//	           re-marks busy only when a turn actually runs; the transcript
//	           survives (release is never destructive).
//	restart  — harness process death mid-turn (the 2026-12-14 IC-4 class):
//	           within the boot-epoch convergence bound the truth converges
//	           idle-or-error — NEVER latched busy; the documented recovery
//	           is OBSERVED (the re-drive completes; the prompt is in the
//	           transcript EXACTLY ONCE — #2222 gap 4 / #2319's class).
//	re-claim — the board claim re-drive mid-chain (B7): the evidence pass
//	           (the authority's REAL Reconcile — the claim-token guard's
//	           "the claim lapsed — re-read") clears stale busy from store
//	           evidence within the lease bound; the live-turn never-idle
//	           guard holds (a busy-mark younger than the bound, or a live
//	           registry still seeing the turn, is NEVER cleared); a lapsed
//	           claim never resurrects; the ledger stays complete.
//	upgrade  — the harness-upgrade generation boundary (B7): the old busy
//	           marks reset (they are exactly as fictional as the dead
//	           process), in-flight tool parts fold HONESTLY ABORTED
//	           (OrphanSweepReason), post-boundary events order after the
//	           flush, and the session continues coherently.
//
// The charter's SIXTH lifecycle edge rides beside the matrix as the
// dedicated concurrent leg (concurrent.go): two live sessions on ONE
// harness, each truth row answering its OWN phase — the 2026-12-14
// pod-wide delivery ledger's cross-session pollution class pinned at
// the truth plane (no cross-row bleed, no cross-session transcript
// replay, no phantom busy post-release on either row).
//
// Each cell asserts B3's interface-level statement: the platform truth
// (the sessionstate authority's projection — Status, Busy, BusyComponents)
// matches the harness's ACTUAL phase within the cell's bounded window,
// with ONE busy answer across every surface the truth carries (the D9
// discipline), and never conflates record-vs-alive into busy.
//
// Legs and tiers (§5, §6):
//
//   - Tier-1 fake legs (NO credentials — run in `go test -short`): the
//     edge-matrix driver over the fake harness, the D9 status-fold
//     vocabulary, the bounded-window mechanics (born-red on the wedged
//     busy shape), the no-phantom-busy-after-reap leg, and the
//     skip-shape pins. The fake harness is harness-blind: it speaks the
//     contract's ABI plane directly (the authority's input plane — the
//     same fold the production adapters' parsers feed) and duplicates
//     NO harness wire shape (the per-harness translation lives in
//     pkg/agent/{pi,opencode}; the wiring precedent is
//     cmd/workspace-agentd's session_notifier_wiring_e2e_test.go).
//   - Tier-2/3 real-LLM arms (TestHarnessStatusPropagationEdgesRealLLM):
//     a real session per harness through the registry-constructed
//     adapter (agent.NewAdapterForType — the ONE registry's adapter
//     seam), driven to busy with a REAL LLM turn, and each lifecycle
//     edge asserted to HOLD and be OBSERVED per B7's documented
//     recovery. Wall-time budget-capped per the #2387 posted decision
//     (30 min per harness per night) — a cap breach fails LOUDLY naming
//     the cap and dumping the partial ledger, never a silent truncate.
//
// Environment the tiers supply (every absence is a LOUD typed skip
// naming what is missing — governance rule 5, "a SKIP is never a
// pass"):
//
//	LLM_BASE_URL / LLM_API_KEY / LLM_MODEL
//	    the local/test.sh credential pattern (the OPENAI_API_BASE /
//	    OPENAI_API_KEY / OPENAI_DEFAULT_MODEL fallbacks are honored);
//	    arms any real-LLM leg. Absent → the leg skips naming exactly
//	    the missing variables.
//	STATUSPROP_HARNESS
//	    the real arm's harness handle — a registry-validated harness id
//	    (an unknown value fails loud per #2222 gap 1, never defaults).
//	STATUSPROP_HARNESS_ENDPOINT / STATUSPROP_HARNESS_PASSWORD
//	    the harness bridge endpoint (host[:port]) and its Basic pair;
//	    the tier-2 lane's pod wiring. The pi bridge rides
//	    agentd.AgentPort by construction.
//	STATUSPROP_HARNESS_RESTART_CMD / STATUSPROP_HARNESS_UPGRADE_CMD
//	    the lane's levers for the restart (mid-turn process kill) and
//	    upgrade (reload) edges — the suite asserts, the lane kills.
//	STATUSPROP_WALL_TIME_BUDGET / STATUSPROP_LEG_BUDGET /
//	STATUSPROP_WINDOW_SCALE
//	    the #2387 budget caps and the window scale (bounds are
//	    contract-owned constants, governance rule 6; the env overrides
//	    are the parameterization the contract requires, not a license
//	    to loosen silently — a scaled run reports its scale in every
//	    breach dump).
//
// Scope honesty (the reviewer's map): the real-LLM arms assert B3 at
// the surfaces the suite's composition owns — the adapter's status
// readback and stream fold (L1's arm in B3's ownership table: "the
// adapter's status readback reflects the harness process's actual
// phase") and the REAL sessionstate authority over the fake harness
// (the L2 machinery, exercised in the fake legs). The full-cluster L3
// arm (API busy snapshot + session_index across a real pod restart)
// rides the pod e2e lane (local/pi-chat-e2e.sh's block-gate pattern);
// this suite does not fake it.
package statusprop
