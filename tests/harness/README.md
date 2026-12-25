# tests/harness — the harness-behavior contract's real-LLM suites

The REV-2 contract's executable legs (`docs/harness-behavior-contract.md` §6):
ONE package per behavior suite, ONE implementation per suite parameterized
by the harness handle (the ONE-implementation rule — no per-harness test
files; the per-harness translation lives in the adapters, `pkg/agent/pi`
and `pkg/agent/opencode`).

## The suites (the completing legs, tier 2/3)

| Package | Behavior | The suite | State |
|---|---|---|---|
| `tests/harness/sendsettle` | B1 | `HarnessSendSettleTotality` — the FULL failure taxonomy (429 capacity, 429 free-limit, 5xx, mid-stream break, partial-stream death, timeout, auth, unknown, the born-red empty-turn silence class) × both harness legs × the graceful-retry on/off; every cell settles-or-typed with the verbatim reason, ZERO silence across the matrix | landed (mocked, deterministic — rides the tier-1 battery; the doubles are the adapters' exported `ScriptedHarness` constructors, `integration`-tagged) |
| `tests/harness/questioncallback` | the pending_input lifecycle (the 2026-12-16 owner directive "what about questions/callbacks?") | `TestHarnessQuestionCallbackLifecycle` — the question leg (the question renders for the manager on EVERY surface: the row read, board_health's Waiting section, the persist-then-publish event plane — the wake's silent-hole class born-red), the answer leg (the answer wakes the waiting worker: the re-claim's fresh-claim spawn, the interrupt arm, the coupling's resolution resume — the silent-drop class born-red), the resume leg (context preserved: the retraction's no-mint preserve-case, the coupling's in-place resume, no re-charter, no ledger reset beyond the ONE documented attempts reset), the timeout/wait semantics (board_wait's refusal classes incl. the in_review wedge class, the #2203 wait-freeze, the event-wait grammar + conversions, the parked row's slot release + suspended lease), the class matrix (block-on-answer / fire-and-forget / multi-question × immediate / delayed / never × both legs) | landed (the REAL board.Service over real PostgreSQL — the PG board lane; the pending source is the PRODUCTION `board.NewAdapterPendingInputSource` over the legs' REAL adapters — pi's authoritative-empty registry is the DOCUMENTED capability absence, its registry cells skip naming the flag; 45 cells, the born-red A/B in the worklog) |
| `tests/harness/longchain` | B4 | `HarnessLongchainEndurance` — ≥200 turns + ≥100 tool calls, ledger completeness, no-progress timeout + dump | **landed** (the ≥200 depth witness rides tier-1's mocked lane per the #2387 posted budget; real-LLM legs run one posted-cap segment per invocation, ledger carried, `partial_carried` typed) |
| `tests/harness/compaction` | B5 | `HarnessCompactionCompletion` — real threshold crossing, completion + coherent continuation, observable events | **landed** (born-red ×8 incl. the 2026-12-11 502-after-success shape; per-witness arms: `scheduled_at_boundary` / `server_side_queue`) |
| `tests/harness/statusprop` | B3 | `HarnessStatusPropagationEdges` — spawn/restore/restart/re-claim/upgrade × busy/settled/failed, plus the charter's sixth edge (the concurrent-sessions leg: two live sessions, each truth row answers its OWN phase — the cross-session pollution class) | **landed** (15-cell matrix, contract-owned windows, no-phantom-busy-after-reap, D9 fold, the concurrent leg born-red A/B; real arms typed-skip naming the L3 scope) |
| `tests/harness/ssereconnect` | B6 | `HarnessSSEReconnectBusyTruth` — forced disconnect (mid-turn / mid-tool-call / idle) × the handle × 5 cycles, current-state restore, fold accounting | **landed** (three-surface restore, fold conservation, the 2026-12-18 storm leg; real legs cred-gated) |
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

## The lane topology: LOCAL-SPAWN vs POD mode (tier 2/3)

Each suite's real legs resolve a lane mode through
`tests/harness/localspawn` (`<PREFIX>_HARNESS_SPAWN ∈ {local, pod}`;
unset resolves **LOCAL** when the suite's pod-endpoint env is absent —
the tier-2 nightly's pod-less default on plain runners — and **POD**
when it is set, the explicit production-topology lane):

| Suite | Spawn knob | Pod endpoint env(s) |
|---|---|---|
| `compaction` | `HARNESS_COMPACTION_SPAWN` | `HARNESS_COMPACTION_SEAM_URL` |
| `ssereconnect` | `SSERECONNECT_HARNESS_SPAWN` | `SSERECONNECT_HARNESS_BASE_URL`, `SSERECONNECT_AGENTD_ABI_URL` |
| `statusprop` | `STATUSPROP_HARNESS_SPAWN` | `STATUSPROP_HARNESS_ENDPOINT` |
| `longchain` | `LONGCHAIN_HARNESS_SPAWN` | `LONGCHAIN_POD_IP` |

The LOCAL mode spawns the REAL opencode binary (the Dockerfile-pinned
2.4.5 release; `OPENCODE_BINARY` or PATH override for dev), writes its
provider config from the `LLM_*` credential pattern, and points the
SAME drivers at it — the one-implementation rule holds (no per-mode
legs, no per-mode assertions). Absent credentials skip typed before
any spawn. What stays pod-only (typed skips naming the platform piece):
the ssereconnect agentd-ABI leg (the agentd boot's authority + tracker
+ admitter wiring), the pi harness arms (the supervise-pi bridge), and
the L3 cluster arms / PVC restore / upgrade-mid-session (pod-e2e by
design).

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

The sendsettle suite is the worked example of that note: its doubles
are `pkg/agent/pi.ScriptedHarness` and
`pkg/agent/opencode.ScriptedHarness` (exported constructors,
`//go:build integration` — the cross-package shared-harness convention,
the `integration_harness.go` precedent), each accepting the SAME
five-field `ScriptedTurn` vocabulary; the suite's harness handle is a
field copy away from either wire. A tag-off build of the suite package
emits a loud typed skip naming the tag (never silent-green).
