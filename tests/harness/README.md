# tests/harness — the harness-behavior contract's real-LLM suites

The REV-2 contract's executable legs (`docs/harness-behavior-contract.md` §6):
ONE package per behavior suite, ONE implementation per suite parameterized
by the harness handle (the ONE-implementation rule — no per-harness test
files; the per-harness translation lives in the adapters, `pkg/agent/pi`
and `pkg/agent/opencode`).

## The suites (the completing legs, tier 2/3)

| Package | Behavior | The suite | State |
|---|---|---|---|
| `tests/harness/longchain` | B4 | `HarnessLongchainEndurance` — ≥200 turns + ≥100 tool calls, ledger completeness, no-progress timeout + dump | queued (tsk-glassy-sitar-snorts) |
| `tests/harness/compaction` | B5 | `HarnessCompactionCompletion` — real threshold crossing, completion + coherent continuation, observable events | queued (tsk-tidal-stallion-sings) |
| `tests/harness/statusprop` | B3 | `HarnessStatusPropagationEdges` — spawn/restore/restart/re-claim/upgrade × busy/settled/failed | queued (tsk-torrid-poncho-verifies) |
| `tests/harness/ssereconnect` | B6 | `HarnessSSEReconnectBusyTruth` — forced disconnect (mid-turn / mid-tool-call / idle) × the handle × 5 cycles, current-state restore, fold accounting | queued (tsk-sacred-corridor-pricks) |
| `tests/harness/restartmidwork` | B7 (the WORK-continuation leg) | `TestHarnessRestartMidWorkRecovery` + the born-red matrix — kill at K of S → restore → the task CONTINUES from the restored state (the transcript-as-source, the multi-restart chain, the four failure modes pinned arm-contrast) | **landed** (tsk-linear-balcony-waits) — the mocked arm per-PR (tier-1), the real-LLM arm tier-2/3 (the production stack; SKIP names the flag) |

## The run discipline (the tiers)

- **Tier 1 (mocked, per-PR)** — `make harness-behavior-tier1`: the
  per-behavior mocked pin families in their owning packages (the
  contract §6's tier-1 column), run as ONE named battery. Runs in CI on
  every PR today.
- **Tier 2 (real-LLM, nightly)** — `make harness-behavior-tier2`: the
  suites above, SKIP-flagged per leg on absent `LLM_*` credentials
  (the skip NAMES the flag, per governance rule 5) and on flag-off
  arms. Budget caps (50 turns / 200K tokens / 30 min per harness per
  night, the #2387 posted decision) fail LOUDLY — a cap breach names
  the cap, the run, and the partial ledger; never a silent truncate.
- **Tier 3 (real-LLM, pre-release, FAIL-CLOSED)** —
  `make harness-behavior-tier3`: the gate battery before a
  tag-consuming publish (the #2387 posted decision: fail-closed — a
  red tier-3 blocks the train).

## Construction notes for the suite lanes (scoped, not solved here)

The wiring precedent is `cmd/workspace-agentd`'s e2e envs
(`newWiringEnv` — the authority + the seam + the fake harness, the
session_notifier_wiring pattern). The suites here construct the same
world with importable pieces: the adapter (`pkg/agent/{pi,opencode}`),
the sessionstate authority
(`cmd/workspace-agentd/sessionstate`), and per-harness doubles. The
per-harness doubles are the adapters' domain: export them from the
adapter packages (or land them as the adapter packages' exported
test-double constructors) rather than duplicating wire shapes here —
a suite-local per-harness fake would violate the ONE-implementation
rule's spirit (the translation belongs to the adapters).
