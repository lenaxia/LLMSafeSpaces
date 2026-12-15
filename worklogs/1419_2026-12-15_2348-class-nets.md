# Worklog: the #2348 class-level nets — the follower-consumability convergence pin + the posture gate's pi leg

**Date:** 2026-12-15
**Session:** issue #2348's follow-through (the owner directive: regression tests for the fix + class-level tests so no similar regression can recur)
**Status:** Complete (branch `tests/2348-class-level-follower-consumability` from `origin/main` @ de1ad63be)

---

## Objective

The fix shipped (v0.44.49 + v0.44.50); this wave closes the TESTING debt the incident exposed: the 0.44.47 and 0.44.49 layers both shipped because no test ever asked the FOLLOWER's question — can the harness uid actually consume the config the platform rendered? Both layers are real-uid physics (fs.protected_symlinks, the lock-dir write) invisible to same-uid unit tests.

## The existing regression pins (verified green on this head — the r1/r2 rounds' deliverables)

- `pkg/agent/configdelivery`: the farm/link-ownership family (the deferred sidecar creating NO links, the self-clean, the foreign-link conflict, the stat-first chmod, the deferred hijack recording, the lock-creation + sticky discipline, ReadPath), and now the convergence matrix (below).
- `pkg/agent/pi`: the farm-mode seeding round-trip (the empty-seed wipe class).
- `cmd/workspace-agentd`: the wiring mode split, the healthz surfacing seam, the links-only supervisor boot.
- `controller`: the main-container env arming (pi positive + opencode negative).

## The new class-level nets

1. **`TestFarmCooperationProtocol_SidecarRenderSupervisorLinkFollowerConsume`** (configdelivery): the FULL two-boot cooperation protocol as ONE sequence — the sidecar's boot (render targets, defer links), the supervisor's boot (create the links as the follower's uid), the follower's consumption (read through EVERY link, create the availability lock beside EVERY target), the steady state (the sidecar's re-check over the supervisor's foreign-uid links records nothing), and the upgrade path (the self-clean + recreation). The uid split is modeled with the `currentUID` seam (the in-process stand-in shares the real uid — the seam drives the comparison exactly as the real topology's uids do). Every incident shape reddens this: the sidecar owning the links, the supervisor not creating them, a mode bit lost, a read or a lock failing.

2. **The posture gate's pi leg (`Assert 6`)** — the real-uid E2E, the net that would have caught BOTH layers before shipping: a REAL pi-harness workspace on the kind cluster, asserting (a) the `/pi-agent` links' owner is the workspace uid (the 0.44.47 layer's shape is a foreign owner), (b) the follower reads every config through the links (the exec runs as the container's uid — the 0.44.47 EACCES shape), (c) the target dir is 3770 and the lock mkdir lands (the 0.44.49 layer's shape), (d) the control RPC's `get_available_models` answers success with a NON-EMPTY catalog (the user-visible symptom: "could not load models"). The free-models ConfigMap is a waited precondition (the catalog assert's determinism — the physics asserts never depend on it). Every assumption live-validated on the production cluster before landing (the label selector, the ls/awk owner read, the mode stat, the lock mkdir, the RPC shape — all ran there today).

3. **The gate's own pin suite extended** (local/posture_gate_workflow_test.go, the mutation-war discipline): Assert 6 joins the assertion specs (literals, exact lines, the 7 FAIL-branch exit-1 floor), the allowed-name set, and the complete golden statement inventory; the gate's trigger set gains its own workflow path (a gate change must run the gate). The step complies with the suite's bans (no break/continue, no countermands, no env carriers, verdicts in FAIL branches).

## Validation

- `./local/ ./pkg/agent/configdelivery/ ./pkg/agent/pi/ ./controller/internal/workspace/` green; the agentd pin families green; golangci-lint 0 issues.
- The `TestPiRefreshEnv_*` family fails identically on pristine `origin/main` (stash-rerun verified) — the pi spawn-env lane's known red, untouched by this change.
- Test-only + CI-only change: no shipped artifact changes (no release needed; the images of v0.44.50 stand).

## Review round 0 (CHANGES_REQUESTED → fixed) + the first live gate run's finding

- **The gate's first live run failed at a NEW layer (a real finding)**: the pi harness requires the agentd sidecar topology — the controller refuses to build a pi pod without it ("workspace harness \"pi\" requires the agentd sidecar topology"), and the SHIPPED-default posture does not enable it. The leg now carries its own posture precondition: an explicit `helm upgrade --set agentdSidecar.enabled=true --reuse-values` before the probe (the shipped-default verdict stands recorded above it — pi is not livable under the shipped defaults, now a documented finding).
- **`posture-gate-599-correctness` (the reviewer's catch — the dead assert)**: the empty-catalog FAIL branch was UNREACHABLE — the control-RPC envelope always carries its own correlation `"id"`, so the `grep -o '"id"' | wc -l` count was ≥ 1 even on the incident's exact empty-catalog symptom. Fixed: `jq '.data.models | length'` (model ENTRIES only). The pin spec + golden updated.
- Two style nits: the duplicated free-models needle (removed) and the convergence test's umask-defeated `MkdirAll(0o1777)` (now `MkdirAll(0o755)` + the explicit `Chmod(0o1777)` — the file's own documented pattern).

## Review round 1 (CHANGES_REQUESTED → fixed, 2 findings)

- **`posture-gate-520-helm-noop` (correctness — helm-template proven by the reviewer)**: the posture precondition's `--set agentdSidecar.enabled=true` was a silent NO-OP — the key lives at `controller.agentdSidecar.enabled` and helm accepts unknown keys without complaint, so the controller rendered without `--agentd-sidecar=true` and refused every pi pod (the gate's second live run red). Fixed: the consumed chart path + the spec literal carries it as the structural guard (an unconsumed-key regression fails the pin suite, not just the cluster).
- **`assert6-append-system-read` (test-integrity)**: the read loop covered 4 of the 5 managed links — `APPEND_SYSTEM.md` skipped; a per-file consumability break on the admin-prompt link would pass the net. Fixed: all five files in the loop (matching the unit convergence pin's coverage).

## The gate's third live run → the uuid-naming finding

The posture fix landed (the pod built, the links created, the ownership assert passed) and the read assert failed on DANGLING links — the targets never landed. Root cause (the recorded finding): the internal provider-resolve's lookups are UUID-TYPED (`WHERE wcb.workspace_id = $1` over a uuid column — pkg/secrets/pg_credential_store.go), and the platform's own convention is that workspace names ARE uuids (every live workspace ✓). The gate's human-named probe ("posture-gate-pi-probe") 500s the resolve → the relay staging starves → the pre-boot render lands no providers → the writer renders no models.json → the supervisor's links dangle. The probe is renamed to a UUID shape (the naming note rides the workspace-creation heredoc). A latent platform bug worth its own lane: the resolve gives a typed 500 for non-uuid workspace names instead of a clean 400 (Assert 5's opencode probe trips it too — its pod still builds, the staging is non-blocking for it).

## The gate's fourth live run → the DB-row finding (the bootstrap 404)

The read assert's new diagnostics named it: the init agentd's log printed `bootstrap: fetch failed after 3 attempts: API returned 404` — the pod's init-time secret fetch 404s because a **kubectl-created CR has no DB row** (the platform's real flow is api-first: the api creates the row + the CR together; the repo's own e2e seeds the row for its kubectl-created workspace — local/test.sh Test 6's documented pattern). The leg now seeds the row (the user + workspace INSERT, ON CONFLICT idempotent) exactly like test.sh. The live render's relay entry carries the literal key "public" (verified on the live pod), so the free-models render needs no staged user credentials — the catalog assert stays honest.

(The iteration's comedy: the workflow-test suite's "trap " substring ban rejected "bootstrap fetch" — bootstRAP + space. Reworded.)

## The gate's fifth live run → the relay-less default finding

The seed fixed the bootstrap (196 bytes ✓, the fetch 200) but the render chain still never ran — no materialize/enricher/relay lines. The chain: `init-fs` copies the free-models ConfigMap into /sandbox-cfg **only when the controller's relay URL is set** (the `relayOn` predicate), a ReadFile failure skips silently, and the agentd init's `ApplyPreBootRelay` silently skips without the relay URL — `controller.inferenceRelay.enabled` is **false in the shipped default posture** (helm/values.yaml:539). Recorded finding #3: under the shipped defaults, pi pods render NO models.json at all (the catalog is structurally empty — no relay, no providers) — the leg's posture precondition now enables BOTH levers explicitly (the sidecar topology + the inference relay), the same explicit-overlay class as the image plumbing; the shipped-default verdict stands recorded above.

The FAIL branch's evidence set became the `pi_diag` function (the sandbox-cfg listing, the target dir, both init containers' logs) — one function, every verdict's window intact.

## The gate's sixth live run → the §8.1 render guard (the third lever)

The relay lever tripped the chart's own guard: `controller.inferenceRelay.enabled under rbac.scope=namespace requires controller.watchNamespaces` (design 0061 §8.1 residual — the fleet's cluster-wide Secret informer cannot LIST under the mandated posture). The production overlay sets the exact triple (sidecar + relay + watchNamespaces — talos-ops-prod's helm-release, the same guard's comment block); the leg's posture precondition now mirrors it verbatim.

## The gate's seventh live run → the string-form finding

The three-lever upgrade crash-looped the controller (restarts=2 within minutes of the roll; the pi pod never appeared). The cause: `--set controller.watchNamespaces={llmsafespaces}` passes a LIST where the chart value is a STRING (the production overlay's shape — `watchNamespaces: "llmsafespaces"`); the controller misparses the flag form and dies. The string spelling `--set "controller.watchNamespaces=$NS"` matches prod exactly. The pod-wait's FAIL branch gained `pi_boot_diag` (the workspace + pods + the controller's PREVIOUS container log — the crash evidence the seventh run lacked).

## The gate's eighth live run → the render LANDED; the physics-matched read

The string-form fix held (the controller healthy) and **the full render chain ran**: `pre-boot relay: wrote relay config, models:59, outcome=applied` — models.json reads through the link ✓. The FAIL moved to settings.json — an OPTIONAL render (no settings source exists on a providerless probe; the writer skips absent sources). The read assert is now physics-matched: models.json (the load-bearing relay render) must RESOLVE; an EXISTING sibling must be READABLE (`test -r` — the access(2) check, the EACCES class); a skipped optional render is not a defect.
