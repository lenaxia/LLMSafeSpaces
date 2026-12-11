# Worklog: pi compact call budget — the synchronous summarization turn vs the probe-sized deadline

- **Date:** 2026-12-11
- **Scope:** `pkg/agent/pi` (seam arm), `cmd/workspace-agentd` (child RPC machinery, pi fake fixture)
- **Incident:** live report — pi workspaces "can't compact" (chat `08d4585f-25a5-4379-8b83-eb9449624dba/thematic-sturgeon-ambles`, iPhone Safari, 2026-12-11 04:40)
- **Status:** implemented, pins green, suite green (two pre-existing environmental failures unrelated, below)

## The live evidence (kubectl, cluster `admin@home-kubernetes`, v0.44.38)

```
04:40:49.434Z  POST /api/v1/workspaces/08d4585f…/sessions/thematic-sturgeon-ambles/actions  body {"compact":{}}
04:41:43.355Z  502  "internal: pi call \"compact\": context deadline exceeded"   duration 53.921s
04:41:46.308Z  transcript: {"type":"compaction","id":"f904d7ac",…}               (pi's compact COMPLETED)
04:41:46.318Z  SSE: MESSAGE_END pi-compaction-1 (MESSAGE_TYPE_COMPACTION)
```

pi's compact ran and **succeeded 3 seconds after the platform declared it failed**. One attempt in the
logs; the workspace container had OOM-restarted at 04:00:25 (the session's own workstream: "context
limit" / "OOM restart cycle" — the compaction request was the user trying to clear a full context).

## Root cause

pi's compact RPC is **synchronous**: the response envelope arrives only after the summarization LLM
turn completes (pi rpc-commands.md #compact; `AgentSession.compact`). On a full-context session that
turn measured **57s live** (glm-5.3 via thekaocloud relay). Three call-path budgets were sized for
other things:

| Budget | Value | Sized for | Effect on compact |
|---|---|---|---|
| `piCallTimeout` (piChild default, `pi_rpc.go`) | 30s | state probes ("abort … wait for the session to become idle") | **the binding failure** — `pi call "compact": context deadline exceeded` |
| loopback/pod transport doer | 120s | fast-verdict commands | would truncate >120s compactions |
| API `agentdHTTPClient` (Act leg) | 3m30s | outbox deliver | the honest end-to-end bound — never reached |

The child-side default is the one that fired: HTTP client deadlines do not cross the wire (the bridge's
`r.Context()` never carries the seam client's budget), so `piChild.call` fell back to its 30s default
for the one command that is a full LLM turn. The ~24s of pre-RPC time inside the 53.9s request (attach
/ queued predecessor work on the freshly restarted container) only widened the gap.

**Second act (the retry the user was about to hit):** pi answers `success:false "Already compacted"`
on a retry after a completed compaction. The seam surfaced that verdict as a `piCallError` → the Act
arm wrapped it `internal` → 502 — so the user's retry would ALSO have failed ("can't compact" forever,
while the session was in fact compacted).

## The fix (one budget, both ends of the wire, contained in the pi seam)

1. **`pi.CompactCallBudget = 10 * time.Minute`** (`pkg/agent/pi/transport.go`, beside `cmdCompact`):
   the ONE shared wire-side budget for the compact RPC — 10 minutes matches the boundary watcher's
   own bound for the same operation (`piBoundaryCompactTimeout`).
2. **Child side** (`cmd/workspace-agentd/pi_rpc.go`): the no-deadline default is command-aware —
   `piDefaultCallBudget(command)`: compact → `piCompactCallTimeout` (= `pi.CompactCallBudget`);
   everything else keeps the 30s probe default. `piCallTimeout` const→var (the `piStdinWriteTimeout`
   test-tightening precedent; production never mutates it).
3. **Client side** (`pkg/agent/pi/podtransport.go` + `seamclient.go`): `bridgeSessionClient` gains a
   `slow` doer (`Timeout: CompactCallBudget`); `Call` routes compact commands onto it (nil-inert — a
   construction without one keeps the bounded doer). Both transports (in-pod loopback AND the
   API-side PodTransport — the shared wire implementation) construct it. The #1372 ruling applied one
   command wide: a synchronous LLM turn carries no probe-sized client cap; the caller's context stays
   the tighter boundary (the API Act leg's 3m30s for the frontend path, the MCP request ctx for the
   tool path).
4. **Benign verdicts** (`pkg/agent/pi/seamclient.go` `SessionSummarize` + `transport.go`
   `isBenignCompactVerdict`): pi's `"Already compacted"` / `"Nothing to compact (session too small)"`
   mean the compaction postcondition already holds — mapped to success (substring + case-insensitive,
   the `isSessionGoneMessage` posture). `"No model selected"` and unknown verdicts stay errors. Every
   pi compact caller (the idle arm, the boundary watcher's fire, the MCP tool) inherits the mapping —
   ONE place.

`cmd/workspace-agentd/compact.go` (the ONE mechanism) is **untouched**: the mapping lives in the seam
(pi's dialect home, Rule 12 containment), the mechanism's verdict vocabulary is unchanged
("compacted"/"scheduled").

## TDD record

Born-red, demonstrated at both layers:

- **Behavioral red (pre-fix, verbatim live text):**
  `TestSeamClient_SessionSummarize_BenignVerdictsAreSuccess` — `pi command compact failed: Already
  compacted` (pkg layer); `TestMCPCompact_PiHarness_BenignVerdictsAnswerCompacted` —
  `compaction failed: pi command compact failed: Already compacted` (e2e layer).
- **Compile-stage red** for the new surface (`slow` doer, `CompactCallBudget`, command-aware default):
  `unknown field slow`, `undefined: CompactCallBudget`, `cannot assign to piCallTimeout`, before any
  implementation existed.
- **Budget red at test scale:** `TestMCPCompact_PiHarness_SlowCompactionSurvivesTheCall` — the fake
  child holds the compact answer 400ms; the probe budget tightened to 80ms kills it pre-fix (the
  incident's exact mechanism), the compact budget (tightened to 3s) lets it through post-fix. The
  var conversion is a mechanical no-op (suite green on it alone), so the honest red sequence is:
  var conversion → pin red at tightened budgets → command-aware mapping → pin green.

## Pins

- `pkg/agent/pi/seamclient_compact_test.go`: benign verdicts (both strings, wire still hit);
  actionable verdicts stay errors; `TestBridgeSessionClient_CompactRidesTheSlowDoer` (compact rides
  the slow doer past a 60ms fast-doer timeout; get_state does not);
  `TestTransport_SlowDoerCarriesCompactBudget` (both production constructions carry the shared
  budget; the fast doers stay the 120s client).
- `cmd/workspace-agentd/pi_rpc_test.go`: `TestPiDefaultCallBudget_CommandAware` (the mapping — get_state,
  set_session_name, untyped keep the probe default; compact gets the compaction budget);
  `TestPiCallBudgets_ProductionValues` (30s / `pi.CompactCallBudget`).
- `cmd/workspace-agentd/compact_pi_e2e_test.go`: the slow-compaction survival pin; the contrast pin
  (`TestMCPCompact_PiHarness_FastCommandsKeepProbeBudget` — set_session_name delayed 400ms still
  fails at the tightened probe budget: the promotion is compact-only); the benign-verdict e2e pins;
  the `No model selected` refusal pin.
- `cmd/workspace-agentd/pi_fake_test.go`: `PI_FAKE_DELAY_CMD`/`PI_FAKE_DELAY_MS` (the
  synchronous-work window) + `PI_FAKE_COMPACT_VERDICT` (the refusal vocabulary) fixture knobs.

## Verification

- `go test ./pkg/agent/pi/ -count=1` — green.
- `go test ./cmd/... ./pkg/agent/... -count=1` — green except six **pre-existing environmental**
  failures in `pi_spawn_env_2245_test.go` (`TestPiRefreshEnv_*`, `TestPiSupervisor_SetSpawnEnvStores`,
  `TestPiChildCmd_ParentWinsOnDeltaConflict`): verified to fail identically on the **clean tree**
  (git stash → 6 FAIL → pop). Mechanism: those tests build the "parent env" from the test runner's
  ambient environment, which in this interactive session carries `GH_TOKEN` etc.; CI runners scrub
  those keys so the parent-wins merge never conflicts there. NOT introduced by this change; the files
  belong to the #2252 delivery-core epic's active claims (see COORDINATE) — recorded here, not fixed
  in this lane.
- `go vet`, `gofmt -l` — clean. `go build ./...` — clean.

## Assumptions stated and validated

1. **pi's compact is synchronous and can take a minute+** — validated: transcript compaction record
   04:41:46.308 vs request 04:40:49.434; the seam's own doc ("the response envelope arrives after the
   summarization completes"); the #2222 worklog's validation against the pinned binary.
2. **The 30s child default was the binding budget** — validated: the error string is pi_rpc.go's
   (`pi call %q: %w` with `ctx.Err()` = DeadlineExceeded); no other WithTimeout exists on that path;
   net/http server request contexts never carry client-side deadlines, so the default always applied.
3. **pi's benign verdict strings** — from the seam's own documented contract (validated against the
   pinned binary during #2222): "Already compacted", "Nothing to compact (session too small)",
   "No model selected". Matched case-insensitively by substring to tolerate phrasing drift.
4. **The API leg (3m30s) is an acceptable end-to-end bound for the frontend path** — validated
   against the observed need (57s; ~4x headroom). Not changed: it is the request context boundary,
   the #1372 stance.

## Adversarial self-review (Rule 11)

- **"The slow doer removes the bridge-hang guard"** — real but bounded: a wedged bridge HTTP handler
  (never reaching the child) now waits up to `CompactCallBudget` on the compact call instead of 120s.
  The child-side 10m default bounds the deadline-less case; the caller's ctx bounds every production
  caller (API leg 3m30s; MCP request ctx; watcher's 10m watchCtx). Verdict: accepted trade, the same
  one #1372 made for full turns.
- **"Benign mapping could mask a real failure"** — the mapping requires piCallError{command:"compact"}
  with the two matched substrings; "No model selected" (the actionable refusal) and unknown verdicts
  stay errors. A phrasing drift in a future pi ("already summarised"?) would regress to an error —
  loud, not silent. Verdict: false alarm with a documented failure mode.
- **"The 24s pre-RPC gap is unexplained"** — noted, not fixed: it does not change the failure (a 57s
  compaction fails at 30s regardless of pre-delay) and the evidence (attach/queued-work on a freshly
  OOM-restarted container) is in the pod's child-spawn burst at 04:40:47–58. The 10m budget absorbs
  it. Verdict: documented observation, not a defect of this change.
- **"abort during a long turn may hit the same 30s class"** — pi's abort "waits for the session to
  become idle before responding"; no live incident evidence; the interrupt path is out of this lane's
  scope and unvalidated. Verdict: recorded as a candidate follow-up, not changed on assumption.
- **"Should compactSessionPi surface 'already-compacted' distinctly?"** — the mechanism's verdict
  vocabulary ("compacted"/"scheduled") is the frozen surface; a third verdict would fork the response
  envelope consumers for no user-visible need (the goal state IS compacted). Verdict: rejected —
  simplest honest shape.

## Files

- `pkg/agent/pi/transport.go` — `CompactCallBudget`, `isBenignCompactVerdict`
- `pkg/agent/pi/podtransport.go` — `bridgeSessionClient.slow` + routing; `PodTransport.slowClient`
- `pkg/agent/pi/seamclient.go` — loopback `slowClient`; `SessionSummarize` benign mapping
- `cmd/workspace-agentd/pi_rpc.go` — command-aware no-deadline default; vars
- tests: `pkg/agent/pi/{seamclient_compact_test.go,fixture_test.go}`,
  `cmd/workspace-agentd/{pi_rpc_test.go,compact_pi_e2e_test.go,pi_fake_test.go}`
