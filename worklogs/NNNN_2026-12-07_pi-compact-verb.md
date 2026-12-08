# #2222 compact-verb closure — pi's manual compaction

**Story:** tsk-native-zinc-sings (issue #2222 — the third-harness
readiness gaps; this lane closes the compact "declared divergence"
the live report surfaced). **Branch:** `feat/2222-pi-compact-verb`
off `origin/main` (4a82a80c0). **Isolated worktree:**
`/tmp/opencode/2222-compact-wt` (the FIRST worktree —
`/workspace/2222-compact-wt` — was deleted by a mid-turn
/workspace sweep with all work uncommitted; recreated here and
committed early).

## The finding (validate-first)

The live report: the `llmsafespaces_compact` MCP tool on a pi
workspace returns `this harness has no compaction verb: harness
does not support this operation` — a worker with a full context
has no way to clear it.

The platform's claim ("pi has NO manual compaction verb — §1.5",
`pkg/agent/pi/seamclient.go`) is FALSE for the pinned binary:

- pi v1.5.2's RPC surface serves `{"type":"compact"}` (verified
  against the **v1.5.2 tag** of earendil-works/pi:
  `packages/coding-agent/docs/rpc-commands.md` §Compaction, and the
  tag's `src/modes/rpc/rpc-mode.ts` `case "compact"` →
  `session.compact(customInstructions)`).
- `AgentSession.compact()` semantics (the tag's
  `agent-session.ts`): **aborts the current agent operation
  first** ("Manual compaction never retries or continues the
  interrupted agent turn"), requires a selected model, uses the
  session's CURRENT model, fails typed ("Already compacted",
  "Nothing to compact (session too small)"), emits
  `compaction_start {reason:"manual"}` / `compaction_end`, and its
  response data is `{summary, firstKeptEntryId, tokensBefore,
  estimatedTokensAfter, usage?, details?}` — the shape
  `piCompactionResult` (events.go) already documented as "the
  compact response's shared shape".
- The repo's own `rpc_surface.json` manifest lists only the 10
  commands the capture harness exercised — the manifest is a
  partial recording, not the surface census.

## What was built (the ONE mechanism stays ONE)

- `pkg/agent/pi/transport.go` — `cmdCompact()` (the command
  builder; no customInstructions from this seam).
- `pkg/agent/pi/seamclient.go` — `SessionCompactionCapable()` →
  true; `SessionSummarize` = attach + `compact` command
  (success:false verdicts surface through the piCallError family).
  A provider/model override is REFUSED typed at the seam (pi has
  no per-compaction model; a set_model+compact dance would move
  the whole session to the override model — a side effect the
  caller never asked for).
- `cmd/workspace-agentd/compact.go` — `compactSession` gains the
  pi dispatch (after the capability guard and the shared
  phrase→id resolution, before the opencode model resolution):
  `compactSessionPi` refuses a model override, refuses a BUSY
  target at call time (pi never queues; the detached
  run-at-boundary fire would abort the caller's own turn), and
  compacts idle targets synchronously. **The opencode path below
  the dispatch is byte-identical** (parity pin — the #2145/#2219
  suites run unchanged).
- `cmd/workspace-agentd/sessionstate_pi_wiring.go` — `piActor`
  holds the workspace password; its Compact arm routes
  `compactSession` through `seamClientWithPassword` (the same
  route the opencode actor rides); `piActionSurface()` declares
  `ACTION_TYPE_COMPACT`; the stale "compact" case in
  `errPiActionUnsupported` is removed (the message would have
  been a lie post-fix). `sidecar_pi.go`'s interrupter
  construction passes the password.
- Drift gates: the golden scenario drives the seam's
  `SessionSummarize` (label `Seam.SessionSummarize.compact`);
  `commands_golden.jsonl` regenerated (+1 line);
  `rpc_surface.json` gains the compact command row
  (`fields: [type]`, optional `customInstructions`) + the
  doc-derived responses row.

## The born-red pins (and mutation evidence)

- `cmd/workspace-agentd/compact_pi_e2e_test.go` — the MCP tool on
  the REAL bridge + scripted pi fake: idle → `compacted` + the
  compact command reaches the child; busy → the clear actionable
  refusal (and NO compact on the wire); model override → refused.
  The actor chain: `piAuthorityFixture` → `authority.Act`
  (capability gate + actor) → the compact lands; plus the
  `piActionSurface` declaration pin.
- `pkg/agent/pi/seamclient_compact_test.go` — the seam verb pins
  (capability, the exact `{"type":"compact"}` wire, the override
  refusal, the id guard).
- Mutations verified RED: capability → false reproduces the live
  report's error verbatim; the pi dispatch neutered falls into the
  opencode model resolution ("has no current model — pass model
  explicitly" — the OTHER half of the trap); the surface
  declaration removed → the Act gate 501s again.

## Gates

`go build ./...`, `go vet`, `gofmt`/`make fmt-check`,
golangci-lint (v2) 0 issues on the touched packages;
`./pkg/agent/...` and `./cmd/workspace-agentd/` full suites;
the opencode compact family green (parity pin). See the PR for
the exact head's runs.

## r2 — the pi 1.8.0 re-verification + catch-up merge

PR #2231 (pi 1.5.2 → 1.8.0) merged under this lane. The compact
command re-verified against the **v1.8.0 tag** of
earendil-works/pi (rpc-commands.md §Compaction): byte-identical
shape — `{"type":"compact"}`, optional `customInstructions`, response
data `{summary, firstKeptEntryId, tokensBefore,
estimatedTokensAfter, usage, details}`. The mapping is
version-neutral (the 1.8.0 light-touch bump kept the 1.5.2-captured
fixtures; the manifest now pins 1.8.0 with my compact rows unioned
in). Code conflicts: none (seamclient/sidecar_pi/pi_fake_test/rpc_surface
auto-merged — disjoint regions); CHANGELOG union only.

## r3 — review round 1 remediations

Both findings folded (mutation-verified):
- `TestPiActorAct_Compact_BusyRefuses` (compact-pi-e2e-act-busy-unpinned)
  — the Act route's busy verdict pinned: `authority.Act` ERRORS with
  the actionable refusal (never the frozen empty CompactResult, never
  "scheduled") and no `compact` reaches the child's cmds log. Mutation
  (busy-refusal neutered → Act returned nil error) → pin RED.
- `incapableSeam` comment + fake message rewritten
  (incapable-seam-stale-comment) — the fake is now a HYPOTHETICAL
  future arm without a compaction verb ("harness-x"), never a claim
  about pi (whose seam now drives the real command).
