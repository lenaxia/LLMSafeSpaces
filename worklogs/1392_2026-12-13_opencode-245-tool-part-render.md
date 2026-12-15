# Worklog: opencode 2.4.5 tool calls render degraded — the write's file content, the path-key drift, and the class guard

**Date:** 2026-12-13
**Session:** tsk-cozy-wolfhound-rushes (the opencode 2.4.5 tool-part render defect, board task; worktree `/workspace/wt-oc245-tool-render`, branch `fix/opencode-245-tool-part-render` from `origin/main` @ 0d575da0d)
**Status:** **MERGED** — PR **#2318** (`fix(frontend): opencode 2.4.5 tool-part input
rendering — renamed input path key`) merged into `main` @ **e528a6b30**
(2026-12-14T03:55:47Z, the orchestrator's adjudication lane). The AI reviewer posted
**APPROVED** on the code head 73239505a (round 1 — root cause verified in code, fix
verified sound); two later **CHANGES_REQUESTED** rounds flagged rebase-corruption the
branch pickup process introduced (nested conflict markers committed verbatim into
`CHANGELOG.md`/`COORDINATE.md` while the session was interrupted — the reviewer was
correct). GIT-VERIFIED SEQUENCE (review r2 on this worklog, corrected here): the
merge e528a6b30 is tree-identical to 692767783 (`git diff e528a6b30 692767783` is
empty), so the merge CARRIED the corrupted docs onto `main` (e528a6b30 holds the
nested marker pair in both files); `main`'s own follow-ups repaired them — the
CHANGELOG de-dupe 78f9a8217 carries the 2.4.5 entry under [0.44.44], the #2321/#2324
doc cleanups cleared the markers, and main @ bf1dbe38e is marker-free — plus the
helper rename landed as 379e5a580 + the #2336 provenance worklog 1407). Branch pushed with the agentic-actor-coder App installation
token per Rule 0b (ambient GH_TOKEN never touched); GitHub issue **#2316** filed first;
issue **#730** cross-referenced in PR + this worklog + REFRESH.md + the port-spike
addendum. Never self-merge — the orchestrator adjudicated.

---

## Objective

After the opencode 2.4.5 pin (worklog 1363, #2255's re-advance), session views render
tool calls degraded. The owner's verbatim example (two independent sessions):

```
[Tool: write]
Output: Wrote file successfully: /exchange/plan-2307.json
```

— the tool NAME and OUTPUT render; the INPUT (the file content being written — long,
under the file-only payload discipline) is entirely missing. The assistant text renders
fine. Deliverable: root cause + fix + born-red pin + golden fixtures for the 2.4.5
shape + a class-level guard (owner directive 2026-12-13) so no future part-shape drift
can silently degrade tool rendering again.

## Root cause (live-verified against the pinned binary)

**The 2.4.5 binary renamed the file tools' input path key `filePath` → `path`.**

Rig: upstream `opencode-linux-x64` @ v2.4.5 downloaded from the release channel the
Dockerfile pins (sha-verified tarball, `opencode --version` → `v2.4.5`), `opencode serve`
on 127.0.0.1:40963, XDG-isolated, driven through a real agentic write/edit round. The
REAL 2.4.5 store history (GET /api/session/{id}/message) emits:

```json
{"type":"tool","id":"call_…","name":"write","executed":false,"native":{…},
 "state":{"status":"completed",
           "input":{"path":"/tmp/…/plan.md","content":"# Plan\n…"},
           "content":[{"type":"text","text":"Created file successfully: plan.md"}],
           "metadata":{"truncated":false}},
 "time":{"created":…,"ran":…,"completed":…}}
```

- `write` input: `{"path", "content"}` — 1.x carried `{"filePath", "content"}`.
  `edit` input: `{"path", "oldString", "newString"}` (the diff keys KEPT; only the
  path key renamed).
- `time` rides the PART level (sibling of `state`) — both pinned V2-store wires
  (1.18.15 and 2.4.5) place it there, never inside `state`.

The Go translation path (V2 store → contract) was already input-correct: `translateV2Tool`
carries `state.input` through to `ToolPart.Input` verbatim (verified by feeding the real
capture through `Adapter.GetHistory` — the contract part carries the file content). The
degradation was entirely RENDER-side, in two places:

1. **`frontend/src/components/chat/MessagePart.tsx`** — the file-write render keyed on
   `"filePath" in input`. A 2.4.5 write (`{path, content}`) missed it and fell into
   `ToolInput`'s path-only branch (`"path" in obj && Object.keys(obj).length <= 2` —
   `{path, content}` IS 2 keys), which renders ONLY the path string. The file content
   being written never rendered — the tool pane collapsed to name + path + the output
   line behind the Output toggle. The 1.x `filePath` spelling kept rendering fine, which
   is exactly why the 0.44.36-era port (#2276's history fix) looked green and the pin
   (#2255) shipped the degradation: nothing keyed the render on the input's presence.
2. **`frontend/src/components/chat/MessageBubble.tsx` `extractMessageText`** — the copy
   line (and the owner's verbatim degraded text) formatted tool parts as
   `[Tool: X]\nError: …\nOutput: …` — the input was never included. A write copied as
   name + output only.

Secondary, same class: **the V2-store tool part's times never reached the contract** —
`translateV2Tool` read `state.time`, which no pinned wire emits (part-level `time`), so
every V2-store tool part served times-less (`state.startedAt` — the live elapsed badge's
anchor — absent). The existing unit test constructed `state.time` directly (the canned
shape, not the wire shape) — the #730 lesson re-made: the test pinned a shape production
never emitted.

## The fix

- `MessagePart.tsx`: `isFileWrite` accepts the content+path-key shape in all three
  observed spellings (`filePath` | `path` | `file_path`) — a 2.4.5 write renders its
  file content in the tool pane (the 1.x and snake_case spellings unchanged).
- `MessageBubble.tsx`: `extractMessageText` gains an `Input:` section for tool parts
  carrying input — file-write content copies as the content itself (capped at 1500
  chars with an explicit truncation marker); every other input shape copies as compact
  JSON (same cap); a present-but-unextractable input emits the LOUD `[unrendered]`
  marker — never silence. Inputless parts keep the historical line exactly.
- Go (`client_v2.go`, `translate.go`): `V2ContentPart` captures the part-level
  `time` (`V2PartTime`); `translateV2Tool` maps `ran`/`completed` onto
  `ToolState.StartedAt`/`CompletedAt` with `state.time` (defensive, never observed on
  the wire) taking precedence — every V2-store tool part now serves its time anchors.

## Golden fixtures for the 2.4.5 shape

- `pkg/agent/opencode/testdata/history_2_4_5_store_tool.json` (NEW) — a live-captured
  2.4.5 store history (write round; identifiers and the written content redacted to
  fixture scale, every load-bearing field name and nesting byte-faithful). REFRESH.md's
  fixture table gains the row (the 2.x message-STORE surface class was unpinned: the
  2.4.5 captures to date were SSE-only).
- `frontend/src/api/history-2-4-5-tool-parts.fixture.json` (NEW) — the served-contract
  golden for the same capture (what `transformHistory` consumes; the write's input keys
  `path`), shared by the wiring tests.
- The ABI SSE goldens (`testdata/golden/*_abi.want.jsonl`) now pin `inputLen`/`outputLen`
  on every TOOL part summary (regenerated deliberately, REFRESH.md documents the pin):
  a wire drift that empties a tool part's input reddens the golden diff instead of
  surviving as a name+status-only summary — the live path's leg of the class guard.

## Born-red pins (evidence)

Feeding the real 2.4.5-shaped tool parts through the history/translation path, pre-fix
(fix stashed, tests + fixtures in place):

- **Frontend: 29 failed / 576 passed (605, chat + api scope)** — every cell of the
  degradation: the 2.4.5 write DOM pins (content absent — only the path rendered), the
  full-chain golden-history wiring pin, and every copy-line Input pin (the owner's
  verbatim `[Tool: write]\nOutput: …` line was the pre-fix actual). The 1.x `filePath`
  render and inputless copy lines PASSED pre-fix (the guard's contrast legs).
- **Go: `TestGetHistory_245ToolPartLevelTime` failed red** on first run
  (`Expected value not to be nil — part-level time.ran must populate State.StartedAt`);
  the input pin itself passed pre-fix (the Go translation was already input-correct —
  the pin holds the shape so a future upstream rename of `state.input` fails at the
  seam, not in the session view).

Post-fix: full frontend unit suite **2890 passed (0 failed)**; `./pkg/agent/...` all ok
(opencode 20.0s); `./api/internal/handlers/` history/proxy families ok; `go build`,
`go vet`, `make fmt-check`, goimports clean; frontend `tsc --noEmit` clean, eslint 0
errors/0 new warnings.

## Class-level guard (owner directive 2026-12-13)

- **Go fixture matrix** — `TestGoldenFixtureMatrix_ToolInputAlwaysRides`
  (`history_tool_input_matrix_test.go`): walks the FULL pinned history fixture matrix
  (V1 legacy-nested 1.15.12, V1 flat 1.18.10, V2 store 1.18.15, V2 store 2.4.5) with a
  shape-agnostic raw-wire collector and asserts per wire tool part: (1) a contract
  ToolPart ALWAYS exists (a parser miss makes the part VANISH — the original #730
  outage class), (2) identity (name, callID) rides, (3) a wire input ALWAYS rides the
  contract input JSON-intact — an unextractable input FAILS the test loudly, never
  silently degrades downstream. Drift-extending by design: a new pin adds its fixture
  to the matrix.
- **Frontend render matrix** — `MessagePart.toolInputMatrix.test.tsx`
  (39 tests): part types (`tool_use`, `tool_call`) × input-bearing tool kinds
  (bash/shell command, write in all three path spellings, edit, read path, url,
  generic JSON), each asserting the input RENDERS in the opened session view AND the
  copy line carries an `Input:` section — plus the loud-marker pin
  (`[unrendered]`), the cap pin, and the inputless contrast pins. The silent
  `[Tool: X] Output: …` fallback is unavailable for input-bearing parts by
  construction.
- **Live-path goldens** — the `inputLen`/`outputLen` pinning above.

## Issue cross-reference

Issue **#730** (the part-shape drift tracker, epic 65) is cross-referenced in the PR,
this worklog, REFRESH.md, and the port-spike doc addendum — this defect is the
tracker's fourth appearance of the class (wire-shape assumption baked in without a
pin on the field a consumer keys on; the canned-shape test gap repeated on the
`state.time` leg). The class guard exists so the fifth cannot land silently.

## Residuals / notes

- The owner's example output strings differ ("Wrote file successfully" vs the rig's
  "Created file successfully: plan.md") — same tool-part class; the rig is the pinned
  2.4.5 binary's own phrasing. Both spellings ride `state.content` identically.
- jsdom: `react-diff-viewer-continued` does not paint diff line text in the test DOM
  (layout-dependent surface); the edit legs assert the diff BRANCH mounted, and the
  copy-line matrix carries the `oldString`/`newString` strings.
- `make imports-check`'s go-install step cannot write to this sandbox's read-only
  GOBIN; goimports run directly over the tree: clean (not file-related).

## Timeline (the delivery, end to end)

- **08:19** — implementation complete locally; the App-identity key 401s against
  GitHub (the charter's stale-projection warning); reported `pending_input` with the
  exact error and declared the wait on the story. Zero credential improvisation
  (Rule 0b).
- **~16:00** — orchestrator UNBLOCK (owner rotated the registered key; platform
  resync converged; verified end-to-end by the lane). Fresh App JWT → 200,
  installation token minted (contents:write + pull_requests:write).
- **20:39 (relogged)** — branch `fix/opencode-245-tool-part-render` pushed; GitHub
  issue **#2316** filed first; PR **#2318** opened with the live-verified root cause
  in the body. The documented delivery-fault lever (run-watchdog #1844: zero
  check-runs = dropped synchronize event) fired and the `/review` comment admitted
  the AI review lane.
- **AI review r1: APPROVED** on the code head 73239505a ("no findings, approve").
- **While the session was interrupted** the branch was twice picked into rebase
  rounds against advancing `main`; the docs conflicts were resolved by committing
  conflict markers verbatim (nested, three entries) — the AI reviewer correctly
  flagged this twice (correctness, "still open and now worse"). GIT-VERIFIED: the
  merge e528a6b30 IS tree-identical to the corrupted head 692767783 (`git diff
  e528a6b30 692767783` empty), so the nested marker block RODE THE MERGE onto
  `main` — and `main`'s own follow-ups repaired it (CHANGELOG de-dupe 78f9a8217
  re-homing the 2.4.5 entry under [0.44.44]; the
  `mustJSON` helper rename 379e5a580 + #2336's provenance worklog 1407 — the same
  cross-PR clash, independently hit and documented by the #2336 lane).
- **03:55:47** — PR **#2318 merged** @ e528a6b30. The task's born-red pins, the
  2.4.5 golden fixtures, and the class guard are `main`'s.

## Post-merge verification (this docs commit's lane)

- Marker hygiene re-verified on THIS lane's correction (review r2 docs-truth):
  `git diff e528a6b30 692767783` empty; e528a6b30's CHANGELOG/COORDINATE carry 2
  marker pairs each; `origin/main` @ bf1dbe38e carries 0 — the follow-ups repaired
  what the merge rode in.
- `origin/main` @ bf1dbe38e contains every deliverable: the render fix
  (MessagePart.tsx:667 path-key arm), the copy-line Input section
  (MessageBubble.tsx toolInputText + the 1500-byte cap), the part-level time anchor
  (client_v2.go V2PartTime + translate.go's fallback), the born-red instance pins
  (history_245_shape_test.go), the Go class guard (history_tool_input_matrix_test.go
  — helpers renamed `mustJSONMatrix` by 379e5a580), the frontend class matrix
  (MessagePart.toolInputMatrix.test.tsx), both golden fixtures
  (history_2_4_5_store_tool.json, history-2-4-5-tool-parts.fixture.json), the
  strengthened ABI goldens (inputLen/outputLen), REFRESH.md, the port-spike
  addendum, issue #2316, PR #2318 (merged), #730 cross-references.
- CI on the merged head: the release 0.44.44 lane's golangci gate found the
  mustJSON clash and main fixed it (379e5a580) — the only CI red attributable to
  this change set, resolved on main before this worklog landed.
