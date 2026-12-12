# Worklog: refresh_workspace — the self-scoped MCP tool (an agent refreshes ITS OWN workspace, never another)

- **Date:** 2026-12-12
- **Story:** tsk-rugged-porcupine-seizes (project prj-crimson-radar-endures, epic "Workspace lifecycle resilience")
- **Scope:** `cmd/workspace-agentd` (the tool, the armed-cycle state, the marker planes) + `api/internal` (one internal automation route delegating to the existing service path)
- **Status:** DONE — PR #2289 AI review APPROVED (round 1, head df57eccf3; round 0's four findings remediated with pins, reviewer-verified). All pins green and mutation-verified born-red; suites green (the two known-unrelated failure classes excepted). Awaiting the operator's merge

- **Design gist:** https://paste.thekao.cloud/mike/c715378bc4494edabc27cf7c002320ee (the charter shape + the two recorded decisions + the pin matrix)
## The charter (what the story demanded, and where each demand landed)

| Story demand | Where it lives |
|---|---|
| One tool, `refresh_workspace`, agentd's `mcp_tools.go` family | catalog entry + dispatch in `mcp_server.go`; implementation in `refresh_workspace.go` (the family's sibling file, the `mcp_tools.go` header updated to name the third platform-facing path) |
| Existing refresh-compute path, untouched semantics | the API route delegates to the EXISTING `RefreshWorkspaceCompute` under the resolved owner — #1505 force marker, suspended-resume leg, conflict retry, audit, all verbatim |
| Pod-side trigger rides the pod_automation channel, SA credential | `POST /internal/v1/automation/workspace/refresh` on `PodAutomationHandler` (`resolve()`: TokenReview → SA principal `workspace-<id>` in-namespace → owner lookup → 403 on any mismatch) |
| NO workspace identifier — structural | schema advertises exactly `reason`; 10 workspace-addressing spellings refused UNCONDITIONALLY at dispatch; the wire body carries the pod's own WORKSPACE_ID from pod env |
| Receipt-then-fire (~45s grace) | receipt composed locally (no wire dependency), returned immediately; the goroutine sleeps the grace BEFORE building the request; default 45s, `LLMSAFESPACES_REFRESH_WORKSPACE_GRACE_MS` override (negative/garbage falls back — a bad knob cannot shorten the ordering guarantee) |
| Loud self-termination semantics | the catalog description + the receipt's `detail`/`resume` fields (TERMINATES THIS POD, #1505 in-flight-turn cut, ~15-20s same-PVC rebuild, files persist, #2222 turn-resume) |
| Reason ≥16 chars, lands in the typed restart marker | floor 16 / cap 512 at the tool; `agent_refresh` typed enum member + `agentReason` field in the `restartReason` family shape; written to BOTH planes (below) |
| Idempotence-in-grace: original receipt, one bump | process-wide armed state: replay returns the stored receipt byte-for-byte; ONE fire per cycle; a FAILED fire clears the arm so a retry can re-arm (never wedged for the pod's lifetime) |
| The resume-nudge coordination | the PVC twin `<platform-dir>/last-restart-reason.json` survives the pod recreation in every mode — the nudge story's shared source; the reason riding the nudge's text is their leg, the marker is mine |

## The two decisions worth recording (the review will ask)

1. **The receipt carries no fabricated restart-generation number.** The ordering pin (receipt BEFORE the request leaves) means the bump the number would describe has not happened yet — a numeric field would be a lie at receipt time. The receipt instead carries the grace window, the fire deadline, and the resume semantics (which name the restart-generation mechanism in prose). The fire's actual bumped generation lands in the agentd log line at fire time (`refresh_workspace: platform accepted the refresh ... restartGeneration=N`). The story's "(the restart generation)" is honored as semantics, not as a pre-fire oracle.
2. **The marker's surviving plane.** The existing family member (`markerPathFromEnv()`) is tmpfs in sidecar mode — it dies with the pod, and a refresh KILLS the pod. So the reason is written to BOTH planes: the family member (PVC-backed in single-container mode → next-boot attribution) and the PVC twin `<platform-dir>/last-restart-reason.json` (the `platform/` PVC subPath is mounted in both pod modes — this is the copy that survives, and the one the epic's resume-nudge story reads). Marker writes are best-effort (the family's M3 decision-time posture): a degraded PVC must not veto the one recovery action a degraded pod has; failures log loudly.

## The pin-gate note (the story's explicit ask)

The story: "if the implementation adds any adapter/seam verb (it should NOT — this is agentd-side + the API automation call), gate rows in BOTH interfaces." The implementation adds ZERO verbs to `agent.Adapter` and `AgentClient` (no `pkg/agent/opencode` change, no SDK/`pkg/mcp` change): the fire is a direct SA-token HTTP POST from agentd — the `rename_workspace` precedent, not the loopback seam — and the API leg is one route + one delegation. The pin gate's reflection guard stays silent because there is nothing to reflect. Verified by `git status`: no `pkg/agent/`, `pkg/mcp/`, or `sdks/` file touched.

## TDD record

**Born-red, mutation-verified (each mutation run, reddened, reverted):**

| Pin | Mutation that reddens it | Result |
|---|---|---|
| strict-args refusal (10 spellings) | refusal body disabled (`return nil` early) | 10 subtests red |
| receipt-before-fire | `time.Sleep(grace)` removed | ordering test red at the t+250ms window assertion (grace 800ms — deterministic, not racy) |
| idempotence-in-grace | the pending-replay early-return removed | replay test red (receipt differs + a second fire lands) |
| typed marker | `writeAgentRefreshRestartMarkers` call removed | marker test red |
| reason floor | floor 16 → 1 | floor test red |
| server-side self-scope | `resolve()` bypassed in the handler (stub ws/owner) | 6 handler tests red |
| OpenAPI contract row | the route (naturally, pre-implementation) | contract test red until the implOnlyAllowlist row landed |

The catalog-shape and catalog-existence pins are compile-stage red on the pre-fix tree (the tool did not exist).

**Green:** the full pin suites (`TestMCPRefreshWorkspace*`, `TestRefreshWorkspaceGrace`, the `refresh_workspace guidance` subtest in `TestMCPHandler_ToolDescriptionGuidance`, `TestPodAutomationWorkspaceRefresh*` — 14 handler-side subtests).

## Validation

- `go build`, `go vet`, `gofmt -l` — clean on all touched packages.
- `go test ./cmd/workspace-agentd/ -count=1 -timeout 1200s` — green EXCEPT the two known-unrelated classes named in the charter: `TestSupervisePiSubprocess_*` (sandbox) and `TestPiRefreshEnv*`/`TestPiSupervisor_SetSpawnEnvStores`/`TestPiChildCmd_ParentWinsOnDeltaConflict` (env-sensitivity). **Verified identical on pristine origin/main** (1a44c18ee, `/workspace/llmsafespaces`): same failures, no diff.
- `go test ./api/internal/handlers/ ./api/internal/server/ ./api/internal/app/ -count=1` — green (handlers 89s, server, app 49s).

## Adversarial self-review (Rule 11)

- **Could a replay after the fire but before pod death double-bump?** No: the armed state persists after a successful fire (the pod is about to die); every replay until process death returns the original receipt. A new cycle only begins after a FAILED fire (the honest re-arm) or a new pod.
- **Could the fire goroutine race the pending-clear?** The clear is deadline-keyed to the cycle it belongs to; a re-arm can only happen after the clear (the state must be nil to arm), so the guard is belt-and-suspenders, not load-bearing.
- **Could a refused call still arm something?** The refusal runs before the implementation in dispatch; the pins assert zero requests AND a nil armed state after every refused shape.
- **Is the `context.Background()` fire a contextcheck violation?** The Background lives in `fireWorkspaceRefresh`/`armWorkspaceRefreshFire` (no ctx param — the `newStateAuthority` precedent); the fire MUST outlive the tool call's request context by ~45s by construction.
- **gosec G704 (URL join)?** Both request constructions carry the `rename_workspace` precedent's nolint rationale (controller-set origin).
- **funlen?** `mcpRefreshWorkspace` split to 53 lines (receipt composition and the fire goroutine extracted) — under the 60-line gate.

## Review round 0 (CHANGES_REQUESTED) → remediated

The round-0 review validated the core ("the structural claims verify end-to-end"; the govulncheck CI red is stdlib-version staleness in untouched files — pre-existing noise, failing identically on merged PRs #2283/#2284/#2286) and filed four findings, all remediated on the follow-up head:

1. **The grace knob's partial parses** (`fmt.Sscanf("%d")` accepts "1e3"→1ms, "0x10"→0ms, "800ms"→800 — a malformed env could silently void the ordering guarantee): `parseDurationMillis` now uses strict `strconv.ParseInt` (trailing junk → default), non-positive values fall back to the default (a zero grace would let the fire race the receipt's own delivery), and `TestRefreshWorkspaceGraceEnv` grew the exact bad-value subtests the reviewer verified ("1e3", "0x10", "800ms", "0", "-0", "1.5", "45s", "12,3").
2. **The app wiring had no guard** (deleting the SetWorkspaceRefresher block compiles green and leaves the route 503 in production): NEW `TestPodAutomationHandler_RefresherWired` (the construction+wiring pair, the LoggerWired precedent) + `TestPodAutomationRefresherWiredInAppSource` (the fsaudit source-scan mechanics — the block, the service delegation, and the FailClosedRefresher fallback must all exist in app.go).
3. **The marker pin leaked a 45s fire goroutine** (a stray POST to a closed fake could flake sibling tests via port reuse): the marker test sets the 150ms grace override like its siblings.
4. **The replay branch's "no marker rewrite" comment was untrue** (the write ran before the pending check — every replay restamped both planes): the write moved BELOW the pending check, inside the critical section (arm+marker = one atomic cycle); the replay pin now asserts marker bytes AND mtime unchanged (mtime is the honest rewrite detector — same-second rewrites are byte-identical). Mutation-verified: the pre-lock write shape (the round-0 bug) reddens the pin; the fixed shape is green.

## Follow-ups recorded, NOT fixed here

- The resume-nudge story (tsk-rich-quadrant-sweeps) reads the PVC twin — its text should compose `agent_refresh` + `agentReason` when it lands (the story already says the marker is the shared source).
- The test-plan doc (`docs/testing/agentd-mcp-tools-test-plan.md`) predates this tool by design; no gate ties agentd tool docs to a table row, and none was added (the story's scope is the tool, not the doc tree).
