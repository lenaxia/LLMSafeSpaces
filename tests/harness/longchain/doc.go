// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

// Package longchain is B4's completing suite (HarnessLongchainEndurance,
// tsk-glassy-sitar-snorts): the long-chain endurance battery of
// docs/harness-behavior-contract.md §2 B4 — N sequential agent turns with
// tool calls (N ≥ 200) reach the final turn — no halt, no stall, no loss,
// status truth holding across the whole chain.
//
// # The ONE-implementation rule
//
// ONE implementation, parameterized by the harness handle (contract §0.3
// rule 4, §6): the chain driver, ledger, budget accountant, no-progress
// detector, and dump mechanics are harness-blind code that drives the
// abstract interface (EnduranceHarness — the subset of pkg/agent.Adapter
// B4 needs; the real adapters satisfy it implicitly). The handle selects
// the harness and reads its §1.3 declarations (flags.go); the ASSERTIONS
// never branch on the harness. A handle outside agent.KnownHarnesses is
// a typed loud failure before any turn drives — never a silent guess.
//
// # The process.model witness (contract §1.3)
//
// B4's endurance arms read the handle's declared process.model binding:
//
//   - pi (child_per_session): the recycle/release re-attach is the
//     bounded edge — the driver performs ONE mid-chain Release and
//     asserts the chain continues (attach-on-demand re-spawn), the
//     ledger stays complete, and the transcript reconciles across the
//     edge.
//   - opencode (multi_session_server): single-process endurance — the
//     driver performs NO mid-chain release (Release is a no-op for the
//     opencode class by the Adapter contract), asserts the session
//     record survives the whole chain, and the tier-1 mock additionally
//     witnesses memory bounded + zero event-loop starvation false-fires
//     (the corroborated-watchdog rule's mock-level shape).
//
// # The B4-vs-tier-2-budget reconciliation (the #2387 posted decision)
//
// The tier-2 budget caps are posted operating numbers (issue #2387, the
// owner delegate's decision of 2026-12-17): **50 turns / 200K input+output
// tokens combined / 30 min wall, per harness per nightly run**, each cap
// failing LOUDLY (the budget-exceeded verdict names the cap, the run, and
// the partial ledger — never a silent truncate). B4 demands ≥200 turns.
// The posted decision reconciles the two explicitly: "big enough to
// exercise B4's long-chain tail (200+ turns rides tier-1's mocked
// endurance lane instead)". This package implements that reconciliation:
//
//  1. The ≥200-turn + ≥100-tool-call DEPTH witness rides the tier-1
//     mocked endurance lane (TestHarnessLongchainEndurance_Tier1Mocked):
//     the full N=200 chain over the interface-level scripted mock, no
//     credentials, green in CI (`go test -short ./...`).
//  2. The real-LLM tier-2 legs run SEGMENTED under the posted caps: each
//     nightly run drives ONE segment (≤ the posted 50 turns, ≤ 200K
//     tokens, ≤ 30 min wall — a fresh BudgetAccountant per segment-run)
//     while the cumulative per-turn LEDGER carries partial progress
//     across segments/nights (SaveCarried/LoadCarriedLedger). A segment
//     ending inside the caps with the chain incomplete yields the typed
//     VerdictPartialCarried — NEVER a pass of B4 (the end-condition is
//     evaluated over the whole carried ledger only when it reaches N).
//     The next run resumes from the carried ledger; a corrupt carried
//     ledger is a typed loud failure, never a silent resume.
//  3. A cap breached MID-segment (the runaway class: a turn loop that
//     will not stop) fails the run LOUDLY: typed CapExceededError naming
//     the cap, the run, and the partial ledger tail, plus a dump
//     artifact written to the artifacts dir. The partial progress is
//     carried before the failure returns — a breach truncates nothing
//     silently. The same holds for the no-progress timeout (a stall
//     window with no ledger progress = typed NoProgressError + dump) and
//     every other mid-chain failure (status-truth wedge, transcript
//     loss, end-condition shortfall): all typed, all dumped, all loud.
//
// # The skip discipline (contract §5 rule 5)
//
// The real-LLM legs gate on the local/test.sh credential pattern
// (LLM_BASE_URL / LLM_API_KEY / LLM_MODEL). Absent credentials produce a
// LOUD typed skip NAMING the missing flag — a SKIP is never a pass. The
// same rule governs the harness-endpoint environment (LONGCHAIN_POD_IP
// etc.): each absent piece names itself.
//
// # The tier-1 mock's domain boundary
//
// The scripted mock (fakeharness.go) is an INTERFACE-level double: it
// implements EnduranceHarness directly and duplicates NO harness wire
// shape and NO adapter translation — the per-harness translation is the
// adapters' domain (tests/harness/README.md construction notes), and the
// adapters' exported wire-level test doubles remain that lane's landing;
// this suite's construction point (newHarnessForHandle) is the single
// site to swap them in without touching an assertion.
//
// # The dump artifact
//
// Every typed failure writes a JSON diagnostic dump (dump.go — state,
// ledger tail, last events, budgets; the contract §2 B4 dump clause and
// §5 rule 4) to the artifacts dir: env LONGCHAIN_ARTIFACTS_DIR, else
// os.TempDir()/llmsafespaces-longchain-artifacts. Tests pass t.TempDir()
// and assert the dump's content (cap name, run id, ledger tail, last
// events). A green chain writes no dump.
package longchain
