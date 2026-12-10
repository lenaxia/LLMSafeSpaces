# Worklog: #2261 — pi's upload_apply engine wired + the control-socket harness parity gate

**Date:** 2026-12-09
**Task:** tsk-pristine-moonlight-pearls (#2261 — "pi pods: upload_apply engine unwired — file uploads fail (the fourth 'unwired on pi' parity gap)")
**Branch:** `tla-impl/upload-parity` from `origin/main` @ 4bcd7ee6d (worktree `/workspace/lls-tla-impl`)
**Status:** Complete — moved to in_review with the evidence gist

---

## Objective

Fix #2261 (wire `uploadApplyEngineFromEnv()` into the pi supervisor's control socket — "the same construction `supervise_opencode.go:98` does; the engine is harness-neutral, taking env for the staging dir and destination path") and its CLASS: a parity gate that verifies every control-socket method is answered by every harness, so the "unwired engine" family (`upload_apply`, `disk_recover`, `fs_audit` — all the same shape) is caught structurally, including future instances.

## Root cause (verified in the code, not guessed)

The sidecar forwards upload_apply, disk_recover, script_exec, and fs_audit over the design-0051 control socket **unconditionally** in sidecar mode (`sidecar_mode.go:452-463` — the forwarders are wired with no harness branch: `deps.diskRecover`, `deps.scriptExecForwarder`, `deps.fsAudit`, and the design-0060 upload leg at `:500`). But only supervise-opencode constructs and wires the engines: `newSupervisorControlServer` (`supervise_opencode.go:247`) sets `metricsSource`, `uploadApply` (from the entry's `uploadApplyEngineFromEnv()` boot construction at `:98`, shared with the §4.3 destination scrub and §4.4 sweeper), `diskRecover`, `scriptExec`, `fsAudit`, `legacyScrubSnapshot`. `runSupervisePiCommand` (`pi_supervisor.go:157`) built the **bare** server (`newControlSocketServer`) and set only `ctrl.harnessStatus` — every engine field nil, so pi pods answered:

```
internal: upload_apply engine unwired   (upload_apply.go:344)
internal: disk_recover engine unwired   (disk_recover.go:161)
internal: fs_audit engine unwired       (fs_audit.go:138)
internal: script_exec engine unwired    (script_exec.go:181)
```

and metrics answered the empty reserved envelope, status omitted the legacy-scrub report. The issue's own table names the class: #2226 (file secrets), #2245 (env credentials), #2258 (caller identity), #2261 (file upload). Architectural root cause, every time: each harness supervisor constructs its own control socket and wires its own engines; anything not explicitly wired for the specific harness is nil — a request-time "unwired" error instead of a test-time failure.

## The fix (production)

### `cmd/workspace-agentd/pi_control_socket.go` (NEW)

`newPiControlSocketServer(addr, sup, uploadEngine)` — supervise-pi's production control-socket construction, the exact mirror of the opencode arm's `newSupervisorControlServer`, extracted from the never-returning entry so the wiring is pinnable by test (the parity gate's pi arm):

- `uploadApply = uploadEngine` — the #2261 headline. Harness-neutral by design: env for staging dir (`LLMSAFESPACES_UPLOADS_STAGING_PATH`, default the shared tmpfs `/sandbox-runtime/staged-upload-files`) and destination path (`LLMSAFESPACES_UPLOADS_PATH`).
- `diskRecover = newDiskRecoverEngine()` — #1601's executor role; the pi supervisor is the same uid-1000 RW-PVC view (fail-loud boot on a bad manifest, mirroring the opencode arm).
- `scriptExec = newScriptExecEngine(...)` — #1878's "scripts execute in the environment the sessions run", pi edition: `parentPlusDelta(piChildParentEnv(sup.cfg.AgentDir), sup.coreOrInit().SnapshotDelta())`.
- `fsAudit = newFsAuditEngine()` — #1808's zero-fill scan over the same RW PVC view.
- `metricsSource = newWorkspaceCgroupReader().read` — US-2: supervise-pi is PID 1 of the same workspace container; its own cgroup IS the container's.
- `legacyScrubSnapshot` — US-72.6: the same only-process-that-sees-/workspace finding; the entry now runs the two boot lines (`legacyScrubBootWiring` + `supervisorLegacyScrub.Store`) verbatim.
- `harnessStatus = sup` — S5's capability, unchanged (the ONE deliberate asymmetry; ledgered in the gate).

### `cmd/workspace-agentd/pi_supervisor.go`

The entry gains the opencode arm's boot construction verbatim (`supervise_opencode.go:98-103`): `uploadApplyEngineFromEnv()` + the §4.3 boot `scrubDestination(0)` + the §4.4 `startDestinationSweeper` (10 min TTL, one engine instance shared by sweeper and control server — r1 finding 6's rule), placed after `verifyPiOverlayAtBoot` (the position opencode gives it after its boot-layers step); the ctrl construction now calls `newPiControlSocketServer` (construction error = exit 1, fail-loud); the US-72.6 scrub wiring (`legacyScrubBootWiring` + `supervisorLegacyScrub.Store`) lands AFTER `go ctrl.serve()` starts — unlike the opencode arm's pre-socket store — which is functionally benign: a status poll in the microsecond window omits `legacy_scrub` and decodes as the designed no-evidence, and later polls carry the report (r1 docs-truth finding, corrected in place).

### `cmd/workspace-agentd/pi_rpc.go`

`piChildParentEnv(agentDir)` extracted — the pi child's parent env block (supervisor env MINUS `OPENCODE_SERVER_PASSWORD`, plus `PI_CODING_AGENT_DIR`), now the SINGLE construction point for "the environment the pi sessions run in": `piChildCmd` and the #2261 script-exec engine share it, so the two consumers cannot drift. `piChildCmd` is behavior-identical (the base suite pins it unchanged — see the parity section).

## The class fix — the parity gate (`cmd/workspace-agentd/control_socket_parity_gate_test.go`, NEW)

Three layers:

1. **Method layer (structural — catches future instances).** The method set is extracted from the dispatch itself: `handleConn`'s `switch req.Method` in `control_socket.go`, parsed with `go/ast`. A method added to the dispatch joins the gate tomorrow; a method the dispatch doesn't answer cannot be demanded; the extraction **refuses to pass vacuously** (function/switch/cases missing, or a member of the frozen v1 core missing, each fail loudly — a refactor that moves the dispatch turns the gate red, not green). Every method is driven over a real TCP round trip against BOTH harnesses' **production constructions** with per-method SAFE params (disk_recover: `dry_run:true, target_ratio:1.0` → the engine's idempotent fast path, never a live sweep; fs_audit: a nonexistent root → the grounded walk fails fast, never a scan of the runner's tree; upload_apply/script_exec/restart/spawn_env: guard-level bad_request before any work). A method FAILS when any harness answers the unwired-engine class (`internal` + "unwired") or `method_unknown` without a **ledgered** deliberate absence. The ledger (reason-carrying, typo-checked against the dispatch) holds exactly the two deliberate asymmetries: `vitals` on pi (multi-child supervisor — busy evidence is the aggregator's; the mixed-fleet semantics #1632 designed) and `harness_status` on opencode (statusz derives from the inline HTTP+SSE path). Keeping a deliberate asymmetry is now a written decision, not a silent nil.
2. **Field layer (defense in depth).** The engine/source fields (`uploadApply`, `diskRecover`, `scriptExec`, `fsAudit`, `metricsSource`, `legacyScrubSnapshot`) asserted non-nil on both constructions — a nil engine answering a DESIGNED degradation (metrics' reserved envelope, status' omitted scrub report) cannot hide behind its graceful shape.
3. **Entry layer.** `TestSupervisorEntriesWireProductionControlServers` AST-pins that each entrypoint calls its production constructor + engine construction (pi: `uploadApplyEngineFromEnv`, `scrubDestination`, `startDestinationSweeper`, `newPiControlSocketServer`; opencode: `uploadApplyEngineFromEnv`, `newSupervisorControlServer`) — a revert of the entry to a bare `newControlSocketServer` call is a red test, not a silent unwiring.

Design note (recorded finding): `harness_status` over a zero-session aggregator legitimately marshals to `{}` (every snapshot field is omitempty) and `controlResponse` omits an empty result map — the wire answer is result-less-but-errorless, and the real poller decodes it as the zero snapshot ("no evidence", never an alert). The gate classifies that as ANSWERED (an error-class guard, not a result-shape guard); the finding is documented in the gate's comment and in the pi harness-status pin.

### The pins (`cmd/workspace-agentd/pi_control_socket_test.go`, NEW)

- `TestPiControlSocketUploadApplyRoundTrip` — the #2261 reproduction, fixed: a real staged object applied through the pi construction over a real socket (the real dispatch + engine + TCP), the file lands in the destination dir, the ack carries the path, the closed-enum error leg (`staged_missing`) rides the same wire.
- `TestPiScriptExecEnv_MirrorsChildParentBlock` — the script env: bridge password dropped, delta lands (`PARITY_DELTA_TOKEN`), parent-wins (a delta `PI_CODING_AGENT_DIR` loses to the parent block), `PI_CODING_AGENT_DIR` present.
- `TestPiControlSocketServesHarnessStatus` — the S5 surface through the new construction (parity with the pre-change wiring).

## Born-red evidence (mutation-verified, both directions)

**Mutation 1 — remove the pi upload wiring** (`srv.uploadApply = uploadEngine` deleted from `pi_control_socket.go`):

```
--- FAIL: TestControlSocketHarnessParityGate
    control_socket_parity_gate_test.go:332: parity gate: supervise-pi answers "upload_apply" with the unwired-engine bug class: internal: upload_apply engine unwired — wire the engine for EVERY harness (the #2261 class)
--- FAIL: TestControlSocketParityEngineFieldsWired
    control_socket_parity_gate_test.go:397: parity gate: supervise-pi wires no uploadApply — every harness-neutral engine/source field must be wired on every harness construction (the #2261 class)
--- FAIL: TestPiControlSocketUploadApplyRoundTrip
    pi_control_socket_test.go:49: pi upload round trip: internal: upload_apply engine unwired
```

Restored → all three PASS. (The same red fires for any future engine field wired on one harness only.)

**Mutation 2 — an unledgered capability absence** (`srv.harnessStatus = sup` deleted):

```
--- FAIL: TestControlSocketHarnessParityGate
    control_socket_parity_gate_test.go:341: parity gate: supervise-pi answers "harness_status" with method_unknown and NO ledger entry — either wire the capability for this harness or record the deliberate absence (with its reason) in parityGateLedger
```

Restored → PASS. The deliberate-absence discipline is enforced, not assumed.

## Gate green run (the answered matrix, both arms)

Every dispatched method × both harness constructions: `hello`/`status`/`refresh_files`/`metrics`/`disk_recover`/`fs_audit` → result; `restart`/`spawn_env`/`upload_apply`/`script_exec` → guard-level typed `bad_request` (the method ran past its wiring — that is the point); `vitals` → result on opencode, ledgered absence on pi; `harness_status` → result on pi (non-empty aggregator), ledgered absence on opencode; `harness_status` on a zero-session pi aggregator → the omitempty-empty zero-snapshot answer (see the design note).

## Existing suites (baseline parity, verified on the pristine base in an isolated worktree)

`go test ./cmd/workspace-agentd/... ./pkg/agentd/...` on this branch: `faultmatrix` ok, `sessionstate` ok, `pkg/agentd` ok, `pkg/agentd/delivery` ok, `pkg/agentd/secrets` ok; the agentd package carries 8 failures, **all reproduced identically on pristine `origin/main` @ 4bcd7ee6d** in an isolated worktree (`git worktree add /tmp/2261-baseline origin/main`):

- 6 × the runner-env family (`TestPiChildCmd_ParentWinsOnDeltaConflict`, `TestPiRefreshEnv_{AppliesDeltaToChildEnv,EmptyDeltaIsRevocation,FailureKeepsLastGoodAndDegrades,PasswordKeyExcludedFromDerivedRev}`, `TestPiSupervisor_SetSpawnEnvStores`): THIS session's sandbox carries the coding agent's own `GH_TOKEN` in its process env, and parent-wins (r1) correctly keeps the parent value, so the delta-pinning assertions see the runner's token — 5 of the 6 pass under `env -u GH_TOKEN`; the 6th pins an env-derived rev hash and fails byte-identically on the base either way. CI runners (no `GH_TOKEN` in the test env) pass these — they passed in the #2245 lane's runs.
- 2 × the documented `TestSupervisePiSubprocess` sandbox-signal failures (60s timeouts — the known-environmental class every worklog since #2165 records).

Zero new failures; zero changed assertions (no existing test file modified — at the first commit's head, `git status` attested: only `pi_rpc.go`, `pi_supervisor.go`, `CHANGELOG.md`, `COORDINATE.md`, this worklog modified; the three new files added). The r1 follow-up commit edits two existing production files (`control_socket.go`, `supervise_opencode.go`) and extends the two new-test files; the full agentd package re-ran on it with the same residual set (see the r1 section below).

## Other gates

- `gofmt -l` clean; `go vet ./cmd/workspace-agentd/` clean; `make fmt-check` green. (`make imports-check` fails in THIS sandbox only at its `go install goimports` step — read-only GOBIN; not file-related.)
- `-race` green: the gate + all three new pins + the full `TestUploadApply*` / `TestControlSocket_*` families in one battery (`go test -race -run 'TestControlSocketHarnessParityGate|TestControlSocketParityEngineFieldsWired|TestSupervisorEntriesWireProductionControlServers|TestPiControlSocket|TestPiScriptExecEnv|TestUploadApply|TestControlSocket_'` → ok, 28.1s).

## Review round (r1) — both advisories, addressed

The PR review (approved, 2026-12-09) carried two advisory findings; both are addressed in the follow-up commit on this branch:

1. **docs-truth (worklog:43)** — the worklog claimed the US-72.6 scrub wiring "sits before the socket like the opencode arm's"; the code stores it after `go ctrl.serve()` (the opencode arm stores before socket construction). Functionally benign (a status poll in the microsecond window omits `legacy_scrub`, which decodes as the designed no-evidence). Corrected the sentence in place, as the review prescribed for a not-yet-merged worklog.
2. **style (control_socket.go:316)** — `hello` hardcoded `"supervisor": "supervise-opencode"`, so a pi pod's control socket introduced itself as the opencode supervisor — the same one-harness-lie shape this PR closes. Fixed capability-typed (the `vitalsProvider`/`crashReporter` idiom): the `supervisorNamer` optional interface, implemented by both production procs (`managedProcAdapter` → "supervise-opencode", `piSupervisorProc` → "supervise-pi"); non-implementing stubs/older binaries keep the pre-capability wire answer (mixed-fleet semantics). The gate's method drive now also holds hello's `supervisor` field to each arm's own name, and `TestPiControlSocketHelloNamesSupervisor` pins "supervise-pi". Born-red re-verified for this arm too: deleting `piSupervisorProc.SupervisorName` fails the gate with `supervise-pi's hello self-identifies as "supervise-opencode"`; restored → green. (The upload-wiring mutation was re-verified in the same session: delete → the exact three reds; restore → green.)

## Adversarial self-review

- **Can the gate pass vacuously?** No: the AST extraction fails loudly when the dispatch moves, shrinks, or the frozen v1 core loses a member; a dispatched method with no safe-params entry is a red "the gate must drive every method" — no silent skips.
- **Does the gate force false parity?** The ledger is the pressure valve: a deliberate asymmetry must be declared with a reason (typo-checked), and the two current entries are the recorded design decisions (#1632's mixed-fleet vitals typing, S5's harness_status scope). Everything else — the four engines, metrics, the scrub report — is genuinely harness-neutral (the same uid-1000 PID-1-of-the-workspace-container facts), so the gate demands exactly what the architecture already claims.
- **Is the field layer redundant?** No: it catches the SILENT nils (metrics' reserved envelope, the omitted scrub report) that the method layer cannot see through their designed-degradation shapes.
- **Script-exec on pi — same-env fidelity?** The env is built from the shared `piChildParentEnv` + the live core delta (`SnapshotDelta`, the same side-effect-free seam the opencode arm uses), NOT the provider (calling the provider would record a script build's rev — I4's spawn-site semantics preserved). The password boundary is enforced twice by construction: the parent block drops it, and the delta never carries it (pi's BoundaryDropKeys declaration).
- **Scope check**: #2258 (send/subscribe origin) is named in the issue's class table but is an open issue with its own fix sketch — NOT this lane (it's not a control-socket engine; it's the MCP choke-point identity seam). The gate's method coverage is the class fix for the control-socket family, which is what #2261's "option 2" asks for.

## Files

- `cmd/workspace-agentd/pi_control_socket.go` (NEW) — the pi arm's production construction
- `cmd/workspace-agentd/pi_supervisor.go` — the entry wiring (upload engine boot + scrub/sweeper, the constructor call, the US-72.6 scrub) + `SupervisorName` (r1: "supervise-pi")
- `cmd/workspace-agentd/pi_rpc.go` — `piChildParentEnv` extraction (behavior-identical)
- `cmd/workspace-agentd/control_socket.go` — r1: the `supervisorNamer` capability + hello's honest self-identification
- `cmd/workspace-agentd/supervise_opencode.go` — r1: `managedProcAdapter.SupervisorName` ("supervise-opencode", the wire value unchanged)
- `cmd/workspace-agentd/control_socket_parity_gate_test.go` (NEW) — the gate (3 layers + r1's hello-name arm)
- `cmd/workspace-agentd/pi_control_socket_test.go` (NEW) — the #2261 pins + r1's hello-name pin
- `CHANGELOG.md`, `COORDINATE.md`, this worklog
