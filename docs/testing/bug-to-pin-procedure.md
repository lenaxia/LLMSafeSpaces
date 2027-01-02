# The bug-to-pin procedure — how every bug becomes a permanent behavior guarantee

> **Purpose:** when a bug is hit — in production, CI, a shakeout, a review finding, or a
> nightly — this procedure turns it into a permanent regression pin at the right tier, so
> the behavior is locked before the fix is called done. A bug that is fixed but not pinned
> will come back; a bug that is pinned is dead.
>
> **Provenance:** distilled from the 2026-12-18/19 pi-fleet incident + REV-2 shakeout —
> the pipeline that caught a production IC-5 defect, three suite-side bugs, and two
> reviewer-found issues the authors missed. Every step below was executed for real; this
> document is the practiced path, not an aspiration.

---

## 0. The one-rule

**The fix is not done until the test that catches it exists, fails against the buggy code,
and runs in a gate that would have caught the bug before it shipped.**

Everything below is that rule made mechanical.

---

## 1. When a bug is hit — capture BEFORE fixing

Evidence degrades (logs rotate, pods restart, runners reclaim). In order:

1. **Freeze the evidence.** Logs with full output (`tee` to a file — never rely on tail
   truncation; a 0.09s spawn detail was lost to `| tail` in this incident), the failing
   test's `-v` output, dump artifacts (`tests/harness/**/artifacts/`, the
   `LONGCHAIN_ARTIFACTS_DIR` convention), the cluster state (`kubectl get` the CR/pod/PVC),
   and the exact command that reproduces.
2. **Grade the claims** while the evidence is fresh: mark each statement
   **MEASURED** (observed, pointer given) / **CODE** (verified in-tree, file:line) /
   **INFERRED** (reasoning from measured facts, marked) / **ESTIMATE** (unverified
   magnitude). Claims without a grade do not enter the report.
3. **Reproduce deterministically or say so.** A bug you can reproduce on demand gets a
   tier-1/tier-2 pin. A bug you cannot (a one-off runner state, a race) still gets a pin —
   at the tier that approximates it — with the repro gap stated in the test comment.

---

## 2. Classify — where the bug lives and which contract it violated

Answer three questions; they determine the pin's home.

**Q1 — Which seam level?** (the contract §1.2's four levels)
- **L1** the adapter/harness seam (wire translation, generation dispatch, finish shapes)
- **L2** the platform machinery (the sessionstate authority, the board ladder, the
  admission gate, the fleet supervisor, the delivery core)
- **L3** the cluster (pods, PVCs, CRD state, scheduling)
- **L4** the frontend render (what the user sees)

**Q2 — Which behavior + incident class?**
- Map to `docs/harness-behavior-contract.md` §2 (B0–B8) and §4 (IC-1…IC-16).
- A bug that maps to nothing is a **new class**: add the IC row (§4) or the behavior row
  (§2 — via the review lane) as part of the fix. The registry is exhaustive by
  construction (§1.3): **a difference not in the registry is a defect** — capability
  divergences get a flag row, not a harness-specific `if`.

**Q3 — Which tier?** (the decision table)

| The bug reproduces… | The pin lives in | The gate that catches regressions |
|---|---|---|
| In mocked/controlled conditions | **Tier 1** — the owning package's `_test.go` (the pin families: `TestPin_*`, `TestKill_*`, `TestBornRed_*`) | `make harness-behavior-tier1` + `test-full ./...` per PR |
| Only against a real harness process / real provider failures | **Tier 2** — the suite leg in `tests/harness/<suite>/` (the scripted stub-relay scenarios; LOCAL-SPAWN mode) | the nightly (`harness-behavior-nightly.yml`) |
| Only in the fail-closed release context | **Tier 3** — the same suites; the gate is `release.yml`'s `harness-tier3` (all 8 image-build jobs need it — the ungated `build-relay-binaries` is the documented exception) | every release train |
| Only in the user's browser (render) | **L4** — the frontend vitest family beside the component (the `MessagePart`/`MessageBubble`/`transformHistory` patterns) | the frontend CI job |
| Only in production topology (PVC restore, upgrade mid-session, multi-pod) | **pod e2e** — the documented lane; tier-1/2 approximations + the gap comment | the e2e workflows |

Rules that hold at every tier:
- **ONE implementation** parameterized by the harness handle (§6) — no per-harness test
  files; the per-harness translation lives in the adapters (`pkg/agent/{pi,opencode}`).
- **The loud-skip discipline** (§5 rule 5): an arm that cannot run (credentials, flag-off,
  lever absent) emits a typed skip NAMING what is missing and citing the documented
  absence. **A skip is never a pass.**
- **Real harness failures are preferred over synthetic ones** when reproducible: the
  stub-relay injector (`tests/harness/stubrelay/`) scripts provider-boundary failures
  (429-burst, empty-completion, hang, reset, hold-open) against a REAL spawned harness —
  the recorded IC classes reproduce deterministically there. Use it before inventing a
  new fake.

---

## 3. Write the pin FIRST — born-red, proven by mutation

1. **Write the test that asserts the CORRECT behavior** — the behavior as documented, not
   the behavior as currently broken. Cite the behavior entry / incident class in the
   test's comment.
2. **Run it against the unfixed code: it must FAIL.** Record the failure (the born-red
   evidence). If it passes, the test does not catch the bug — tighten it until the bug
   makes it red (the mutation discipline: the teeth must be demonstrable).
3. **Fix the code minimally.** No drive-by refactors, no assertion weakening. If the fix
   needs a design decision (a durable queue vs a typed failure, an owner ruling), STOP at
   the smallest safe containment (e.g. pin the current behavior with the gap documented,
   structured so the future fix flips the pin red by design) and file the decision —
   the 2026-12-19 pi compaction-restart silent-loss window is the model: defect
   reported with evidence, gap pinned, owner decision recorded.
4. **The pin goes green.** Re-run the family + the neighbors (a pin can green its family
   and redden a sibling through shared fixtures — check both directions).

---

## 4. Land — gates, ledgers, records

1. **The commit:** conventional style, the behavior/incident cited in the message, the
   born-red evidence stated. **Stage explicit paths only — never `git add -A`/`git add .`**
   (it swept host-side files into a pushed commit once; the revert cost a round).
2. **The ledgers that must update with the fix:**
   - the contract traceability (§4): the incident class → the new pin (a review-lane edit
     if it changes the doc; otherwise the pin's comment carries the citation)
   - the capability registry (§1.3) if a divergence was found
   - `CHANGELOG.md` if user-facing (the sunset time bomb was user-facing and its entry
     initially missed — add it in the release section)
   - the worklog (`worklogs/NNNN_…` — the bot assigns the number; repolint holds the rest)
3. **The gates that now consume the pin:** tier-1 (add the family to
   `make harness-behavior-tier1` if it's a new family — the r1 rule: every named family's
   tests must appear in the leg's `-v` output), the nightly (the suite legs), tier-3 (the
   release gate — automatic).
4. **The review loop:** push → the AI reviewer (github-actions[bot]) posts
   APPROVED/CHANGES_REQUESTED against the head SHA. Event delivery drops events
   sometimes — the recovery levers, in order: an admitted `/review` comment (owner-gated),
   then `gh workflow run pr-review.yml -f pr=<n>` (the dispatch-recovery). Verify each
   finding against the code before acting; rebut with evidence when a finding contradicts
   verified facts; never merge without APPROVED against the exact head; never force-push;
   never `--no-verify`.

---

## 5. The known traps (each one bit us — each is now a rule)

| Trap | The rule it created |
|---|---|
| A comment line lost its `#` → the workflow file stopped parsing → the whole lane went dark silently | **Every workflow edit gets `python3 -c "import yaml; yaml.safe_load(open(f))"` + one green dispatch run.** The parse check is the regression pin for "the file always loads". |
| The coverage audit said "never executed"; the reviewer proved the unfiltered step already ran the whole suite | **Audit claims get verified against the merge base before work starts** — grep the ACTUAL lane's invocation, not the file's other steps. |
| `git add -A` pushed host-side files | **Explicit paths only.** Always. |
| The test matched nothing (`-run` pattern half-dead) while the leg stayed green | **Every named battery family's tests must appear in the leg's `-v` output** (the r1 rule — check the battery's own run). |
| Two heavy suites ran concurrently → timing pins flaked | **One suite at a time; rerun a failed suite in isolation before investigating.** |
| `go test ./cmd/workspace-agentd/` fails on the dev host (host-env collisions) | **Known pre-existing failures are proven on a pristine worktree once, then skipped by name** — the skip list lives in §8 below. |
| The tail truncated the evidence (a 0.09s detail lost) | **`tee` to a file; never `| tail` a failing leg.** |
| The ambient `GH_TOKEN` went invalid mid-session | **`env -u GH_TOKEN` on every gh call; the keyring auth is the fallback.** Never paste tokens; never echo captured secrets. |
| A driver reported a workspace "deleted" that was intact | **Cluster-side facts come from your own kubectl** — verify driver claims against the cluster before acting on them. |
| The 405 came from a raw client bypassing the Adapter's generation dispatch (third instance) | **Harness-driving code goes through the Adapter** (`isV2Server` dispatch) — never the raw wire client. The grep: `git grep isV2Server` vs the driver's construction. |

---

## 6. The escalation paths (when the pin alone is not the fix)

- **The defect needs a design decision** (durable-queue vs typed-fail, a policy change):
  contain minimally, pin the gap, record the decision request in the worklog's
  Blockers/Next Steps — the owner decides, the pin flips red by design when fixed.
- **The defect is upstream** (a harness binary bug — the pi 429 retry loop,
  pi#13219): pin the observed behavior + the workaround, file upstream, cite the filing
  in the pin.
- **The defect is a docs gap** (documented-but-unimplemented, or implemented-but-undocumented
  — the PTY idle-timeout dead constant, the ticket-burn-on-429): report with file:line
  evidence; the owner decides implement-or-un-document. Pins assert observed behavior and
  say so.
- **The defect is a platform divergence** (the harnesses differ in a way the registry
  doesn't declare): the registry row lands with the fix (governance rule 7) — the suite
  reading the new flag is the pin.

---


---

## 8. The dev-host skip list (proven pre-existing failures only)

Failure families proven pre-existing on a **pristine worktree** (reproduced identically at
the base commit — never assume; the stash/worktree proof is the entry fee) get skipped by
name so the host's env collisions don't mask real regressions. **A newly-proven failure
family is ADDED HERE with its pristine-worktree citation** — an undocumented skip is the
exact failure this list exists to prevent.

Current families (all `cmd/workspace-agentd`, all host-env collisions with the
parent-wins env semantics; worklog 1438 §A8 carries the full proof):

- `TestPiRefreshEnv_AppliesDeltaToChildEnv`
- `TestPiRefreshEnv_EmptyDeltaIsRevocation`
- `TestPiRefreshEnv_FailureKeepsLastGoodAndDegrades`
- `TestPiRefreshEnv_PasswordKeyExcludedFromDerivedRev`
- `TestPiSupervisor_SetSpawnEnvStores`
- `TestPiChildCmd_ParentWinsOnDeltaConflict`

2026-12-20 additions — the supervise-pi subprocess legs, the host's port-4099 collision
(the control-socket bind fails against this pod's own listener → "Condition never satisfied"
at the 60s deadline; pristine-worktree citation: `/tmp/opencode/ms-pristine` @ 3af7a40d4 —
origin/main tip, unmodified production files, byte-identical failure shape to the lane tree;
tsk-wayward-reservoir-refrains):

- `TestSupervisePiSubprocess_GracefulShutdown`
- `TestSupervisePiSubprocess_RepeatSignalExitsAtOnce`

The skip invocation:

```bash
go test -timeout 1200s -skip 'TestPiRefreshEnv_AppliesDeltaToChildEnv|TestPiRefreshEnv_EmptyDeltaIsRevocation|TestPiRefreshEnv_FailureKeepsLastGoodAndDegrades|TestPiRefreshEnv_PasswordKeyExcludedFromDerivedRev|TestPiSupervisor_SetSpawnEnvStores|TestPiChildCmd_ParentWinsOnDeltaConflict|TestSupervisePiSubprocess_GracefulShutdown|TestSupervisePiSubprocess_RepeatSignalExitsAtOnce' ./cmd/workspace-agentd/
```

The alternation enumerates each proven name EXPLICITLY — an unanchored family
prefix (e.g. `TestPiRefreshEnv`) silently over-skips unproven members (the
`TestPiRefreshEnv_SkewedServedRevNotTrusted` I4 pin is NOT proven
pre-existing and must keep running).

CI is the arbiter for these — the named families pass on clean runners; the skips are a
host-side dev convenience only.
---

## 7. The definition of done (checklist)

- [ ] Evidence frozen and graded before the fix
- [ ] Classified: seam level, behavior entry, incident class, tier
- [ ] The pin written FIRST, born-red proven (mutation or stash-rerun)
- [ ] The fix minimal; no assertion weakened; no skip that should be an arm
- [ ] The pin green + the family + the neighbors green (both directions checked)
- [ ] The gates consume the pin (the battery/nightly/release lane membership correct)
- [ ] The ledgers updated (traceability, registry if a divergence, CHANGELOG if
      user-facing, the worklog)
- [ ] The review loop APPROVED against the exact head
- [ ] The nightly/release gate green on the merged tree
