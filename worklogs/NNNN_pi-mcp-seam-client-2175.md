# Worklog: 2175 — the pod-side MCP seam client, harness-keyed

**Date:** 2026-12-05
**Session:** Implementation + review rounds for #2175 (parent #2164 scope 5): the pod-side MCP tool surface routed through ONE harness-keyed seam client, then the r1 review's two merge-gating findings fixed with born-red regression pins.
**Status:** Complete

---

## Objective

Issue #2175 (parent #2164 scope 5 — the adversarial design review's single largest completeness miss). `seamClientWithPassword` (mcp_tools.go:58) returned `opencode.NewLoopbackClient(getAgentAddr())` unconditionally. On a pi pod :4096 is the supervise-pi bridge serving only `/v1/pi/*` (pi_bridge.go:139-144): every opencode-shaped call 404s, so the whole agent-side workspace-memory surface — session_list/read/create/rename, delete/bulk, list_models, send_message's ref resolution + did-you-mean + caller identity, subscribe lineage, session_metadata, archive suggest, the notifier's settle deliveries, compact — was dead on pi.

**Ruling applied:** the AgentConfigWriter contract (`pkg/agent/agentconfig.go`) — platform code holds the interface, the concrete implementation is constructed at ONE harness-selection point, "analogous to registering a database driver." This is that ruling applied to the CLIENT seam. Fix the seam, not the symptom.

---

## Work Completed

### The seam (`pkg/agent/seamclient.go`)

`agent.SeamClient` — the MCP tools' whole interface to the workspace's agent runtime (17 methods: session lifecycle, raw reads, messaging, catalog, busy truth, lineage facts). The four shared types (`SessionSummary`, `SendResult`, `ImageAttachment`, `ModelInfo`) moved canonical to `pkg/agent` with aliases left in `pkg/agent/opencode` — zero churn in existing consumers. `ErrSeamUnsupported` is the typed unsupported verdict (a 404 says "the addressed thing is absent"; this says "this harness never had the operation").

### The opencode arm (`pkg/agent/opencode/loopback.go`)

The loopback client, unchanged, satisfies the interface — compile-time assertion AT the arm, so signature drift breaks the build there, never at a call site. One new method (`ContractSessionList`) moves the notifier facts' raw-parse inside the arm (the parse was at the caller; pi's raw body is pi-shaped).

### The pi arm (`pkg/agent/pi/seamclient.go`)

`SeamBridgeClient` over the bridge's loopback HTTP surface, composed on the existing machinery — command vocabulary, envelope, settle wait, file scans (all written once in the package). The wire client is shared with the API-side `PodTransport` (podtransport.go's `bridgeSessionClient` generalized to standalone http clients). Documented deviations, all MCP-contract-driven:

- raw bodies marshal the typed views (the bridge contract forbids forging opencode shapes);
- images render onto the prompt command;
- the #1307 read-side image rule is enforced at PI TRANSLATE TIME — pi's image blocks carry `mimeType`+`data` keys, a shape the read-surface stripper (mime/url/uri) cannot see, so the arm owns its strip with the `imageOmitted` marker (review r1 finding 2);
- `SessionSummarize` is the typed unsupported verdict (pi has no manual compaction verb — the compact tool fails loud, never a 404-shaped probe);
- `SessionPromptTokens`/`SessionContextCount` answer 0 (the unknown encoding — the live legs cost a child attach per metadata row);
- busy truth (`GetSessionStatuses`) is INJECTED from the sidecar's supervise-pi harness-status store (the design-0055 busy authority, control-socket poller) — a per-session get_state census would queue behind the very turns being asked about;
- gone-class errors carry `errPiSessionGone` so the #1663 did-you-mean machinery classifies unchanged;
- `SessionSend`'s events subscription is bounded to the call (create_session's detached background delivery would otherwise leak the SSE stream forever);
- `SessionList.Time` renders epoch MILLISECONDS — the canonical `SessionSummary.Time` contract every consumer reads with `time.UnixMilli` (review r1 finding 1; seconds rendered every pi session as 1970).

### The ONE selection point (`cmd/workspace-agentd/seam_client.go`)

`harnessIsPi` → `pi.NewLoopbackSeamClient(getAgentAddr(), pw, WithSeamStatusProvider(...))`; absent → `opencode.NewLoopbackClient` (mixed-fleet default byte-identical). The busy-truth installer is wired in the sidecar's pi branch (sidecar_mode.go). The platform-API constructions (`podPlatformClient`, `mcpAutomation`, `board_pressure`'s registry client, `board_presence_publisher`) stay opencode-typed per the parent review's scoping — they target the platform API, never the harness port.

**Routed through the seam:** all 18+ sites — mcp_server.go (session_list, session_read), mcp_tools.go (rename, delete/bulk, list_models×2, create+bg send, send_message refs + did-you-mean + caller identity, metadata, compact, subscribe lineage×2, abort), compact.go, session_suggest.go, session_ref.go, session_notifier.go + delivery, main.go's and workspace_eventbus.go's seam factories, sessionstate_wiring.go's compact leg.

### Review r1 round (CHANGES_REQUESTED → fixed, born-red)

- **Time unit** (finding 1, correctness): `pkg/agent/pi/seamclient.go:237` supplied epoch SECONDS where the canonical contract is epoch MILLISECONDS (`mcp_tools.go:1503` reads `time.UnixMilli`) — `session_metadata` rendered `created` in 1970 on a pi pod and raw rows changed unit across harnesses. Fix: `.UnixMilli()` at the arm boundary, plus pins `TestMCPSessionList_PiHarness_TimeMilliseconds` (magnitude + the planted file clock's exact ms) and `TestMCPSessionMetadata_PiHarness_TimestampsMilli` (created_at decodes to the persisted instant via the planted mtime; age bounded — the seconds misread renders ~56 years).
- **Tool-result image blocks** (finding 2, robustness): pi image blocks (`mimeType`+`data` keys) survived `toolResultOutput`'s verbatim passthrough AND the opencode read-surface stripper (probe-verified by the reviewer at the head) — `session_read` could ship multi-MB base64 blobs with no omission marker. Fix: `stripPiImageBlocks` at pi translate time (translate.go, `mimeType`/`data`-aware, recursive, `imageOmitted` marker, non-image passthrough byte-identical — `stripEmbeddedImageData` parity), plus pin `TestMCPSessionRead_PiHarness_ImageStripped` (toolResult with an image block: no base64 in the served body, marker present, sibling text survives) and unit pin `TestTranslate_ToolResultImageStripped` (mimeType-keyed, type-keyed, nested, passthrough).
- **Worklog template** (finding 3, advisory): reformed onto the README-LLM Worklog Requirements structure (this entry).

### Fake extensions (test infrastructure only)

`pi_fake_test.go`: `get_entries` (file-driven entries dir, empty default), a `_default.script` fallback (the minted ids are unknown to the test up front), and `set_session_name` persisting a `session_info` entry to the session file — real-pi behavior (adapter.go's RenameSession contract: "the name also lands in the session file as a session_info entry and surfaces in listings").

---

## Key Decisions

- The seam interface lives in `pkg/agent` with canonical types aliased into `pkg/agent/opencode` — both harness packages already import `pkg/agent`; the interface's types cannot live in either arm (reverse import would cycle). Validated by build + every importer's suite.
- One new method (`ContractSessionList`) instead of exposing raw-parse at the caller — pi's raw body is pi-shaped; the parse belongs inside the arm.
- The image strip lives in the PI arm at translate time, not in the opencode stripper — the reviewer's prescribed placement ("fix at pi translate time, parity with the opencode arm's stripEmbeddedImageData, not at the opencode stripper"); the opencode arm's shapes keep their own strip.
- The timestamp pins plant the file clock with `os.Chtimes` (the bridge lists mtime; the adapter carries it as the session clock) — deterministic, no clock-race.
- The metadata pin scopes by TITLE (design-0066 alias resolution): pi's uuid-hex ids are not id-form for the inline scope resolver — the id-class gap is the recorded residual on the parent epic (#2175 residual findings), not this scope's subject.
- Residuals recorded, NOT smuggled into this scope: the pi-id did-you-mean gap (`pkg/sessionref.Rank`'s documented silence); `list_models` on pi works via the sessionless control child (spawn-per-request cost posture); this seam is wired-but-unreachable on pi pods until #2169 lands (the platform MCP entry stamps disabled while the sidecar cannot read the password).

---

## Blockers

None. (The two supervise-pi subprocess tests — `TestSupervisePiSubprocess_GracefulShutdown`/`_RepeatSignalExitsAtOnce` — fail identically at the PR base head and on this pod's environment: a fixed-port 4099 bind collision with the pod's own agentd. Pre-existing environment red, not this change's delta; CI runs them in clean runners where the full suite passes.)

---

## Tests Run

- `go test ./cmd/workspace-agentd/ -run 'TestMCPSession|TestMCPCreateSession|TestMCPRenameSession' -race -count=1` — ok (the four round-trip pins + the r1 regression pins, race-clean).
- `go test ./pkg/agent/pi/ -race -count=1` — ok.
- `go test ./pkg/agent/... -count=1` — ok (pi, opencode, filediff, wire, systemnotices).
- `go test ./cmd/workspace-agentd/ -count=1` — only the two pre-existing supervise-pi subprocess port-collision failures (verified identical at the stashed base head); everything else green.
- Born-red verification: all four new pins (list magnitude, metadata instant, image strip, translate unit) observed RED at the pre-fix head before the fixes, GREEN after.
- `make fmt-check`, `go build ./...`, `go vet ./...` — clean (r2 head).

---

## Next Steps

- The orchestrator merges PR #2180 on APPROVED (the AI review re-runs on the new head).
- The CI `Lint` and `Origin plugin freeze pin` failures on the PR are inherited main-branch reds (the same jobs fail on origin/main at run 47576271215: reconciler.go gocyclo — in-flight #2158 — and the real-opencode e2e SessionCreate hang, also failing on sibling PRs #2178/#2158); re-check after #2158 lands.
- Parent #2164 ledger: record scope 5 complete once merged; the recorded residuals (pi-id did-you-mean, #2169 password channel unblocking this seam) ride the parent epic.

---

## Files Modified

- `pkg/agent/seamclient.go` — new: the seam interface + canonical types.
- `pkg/agent/opencode/loopback.go` — the arm assertion, type aliases, `ContractSessionList`.
- `pkg/agent/pi/seamclient.go` — the pi arm; r1: epoch-ms Time, deviation records.
- `pkg/agent/pi/translate.go` — r1: `stripPiImageBlocks` at `toolResultOutput`.
- `pkg/agent/pi/podtransport.go` — `bridgeSessionClient` generalized.
- `cmd/workspace-agentd/seam_client.go` — new: THE selection point.
- `cmd/workspace-agentd/mcp_tools.go`, `mcp_server.go`, `compact.go`, `main.go`, `session_notifier.go`, `session_notifier_delivery.go`, `session_suggest.go`, `sidecar_mode.go`, `workspace_eventbus.go` — the 18 sites routed + the busy-truth installer.
- `cmd/workspace-agentd/mcp_seam_pi_test.go` — the four round-trip pins + the r1 regression pins.
- `cmd/workspace-agentd/mcp_seam_selection_pin_test.go` — the ONE-selection-point grep pin (mutation-verified).
- `cmd/workspace-agentd/pi_fake_test.go` — fixture extensions (get_entries, script fallback, set_session_name persistence).
- `pkg/agent/pi/translate_test.go` — the image-strip unit pin.
- `cmd/workspace-agentd/session_notifier_delivery_test.go`, `workspace_eventbus_test.go` — seam-factory updates.
- `worklogs/NNNN_pi-mcp-seam-client-2175.md` — this entry (template reformed, review round added).
