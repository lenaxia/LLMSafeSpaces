# 2175 — the pod-side MCP tool surface through a harness-keyed seam client

**Issue:** #2175 (parent #2164 scope 5 — the adversarial design review's single largest
completeness miss). **Ruling applied:** the AgentConfigWriter contract
(`pkg/agent/agentconfig.go`) — platform code holds the interface, the concrete implementation
is constructed at ONE harness-selection point, "analogous to registering a database driver."
This is that ruling applied to the CLIENT seam.

## The gap (born-red)

`seamClientWithPassword` (mcp_tools.go:58) returned `opencode.NewLoopbackClient(getAgentAddr())`
unconditionally. On a pi pod :4096 is the supervise-pi bridge serving only `/v1/pi/*`
(pi_bridge.go:139-144): every opencode-shaped call 404s. The whole agent-side
workspace-memory surface — session_list/read/create/rename, delete/bulk, list_models,
send_message's ref resolution + did-you-mean + caller identity, subscribe lineage,
session_metadata, archive suggest, the notifier's settle deliveries, compact — was dead on pi.

## What was built

**The seam** (`pkg/agent/seamclient.go`): `agent.SeamClient` — the MCP tools' whole interface
to the workspace's agent runtime (17 methods: session lifecycle, raw reads, messaging, catalog,
busy truth, lineage facts). The four shared types (`SessionSummary`, `SendResult`,
`ImageAttachment`, `ModelInfo`) moved canonical to `pkg/agent` with aliases left in
`pkg/agent/opencode` — zero churn in existing consumers. `ErrSeamUnsupported` is the typed
unsupported verdict (a 404 says "the addressed thing is absent"; this says "this harness never
had the operation").

**The opencode arm** (`pkg/agent/opencode/loopback.go`): the loopback client, unchanged,
satisfies the interface — compile-time assertion AT the arm, so signature drift breaks the
build there, never at a call site. One new method (`ContractSessionList`) moves the notifier
facts' raw-parse inside the arm (the parse was at the caller; pi's raw body is pi-shaped).

**The pi arm** (`pkg/agent/pi/seamclient.go`): `SeamBridgeClient` over the bridge's loopback
HTTP surface, composed on the existing machinery — command vocabulary, envelope, settle wait,
file scans (all written once in the package). The wire client is shared with the API-side
`PodTransport` (podtransport.go's `bridgeSessionClient` generalized to standalone http
clients). Documented deviations, all MCP-contract-driven:
- raw bodies marshal the typed views (the bridge contract forbids forging opencode shapes);
- images render onto the prompt command;
- `SessionSummarize` is the typed unsupported verdict (pi has no manual compaction verb —
  the compact tool fails loud, never a 404-shaped probe);
- `SessionPromptTokens`/`SessionContextCount` answer 0 (the unknown encoding — the live legs
  cost a child attach per metadata row);
- busy truth (`GetSessionStatuses`) is INJECTED from the sidecar's supervise-pi
  harness-status store (the design-0055 busy authority, control-socket poller) — a
  per-session get_state census would queue behind the very turns being asked about;
- gone-class errors carry `errPiSessionGone` so the #1663 did-you-mean machinery classifies
  unchanged;
- `SessionSend`'s events subscription is bounded to the call (create_session's detached
  background delivery would otherwise leak the SSE stream forever).

**The ONE selection point** (`cmd/workspace-agentd/seam_client.go`): `harnessIsPi` →
`pi.NewLoopbackSeamClient(getAgentAddr(), pw, WithSeamStatusProvider(...))`; absent →
`opencode.NewLoopbackClient` (mixed-fleet default byte-identical). The busy-truth installer
is wired in the sidecar's pi branch (sidecar_mode.go). The three platform-API constructions
(`podPlatformClient`, `mcpAutomation`, `board_pressure`'s registry client,
`board_presence_publisher`) stay opencode-typed per the parent review's scoping — they target
the platform API, never the harness port.

**Routed through the seam:** all 18+ sites — mcp_server.go (session_list, session_read),
mcp_tools.go (rename, delete/bulk, list_models×2, create+bg send, send_message refs +
did-you-mean + caller identity, metadata, compact, subscribe lineage×2, abort), compact.go,
session_suggest.go, session_ref.go, session_notifier.go + delivery, main.go's and
workspace_eventbus.go's seam factories, sessionstate_wiring.go's compact leg.

## Acceptance evidence

1. **Born-red pins** (`mcp_seam_pi_test.go`): session_list, session_read, create_session
   (spawn + first-prompt delivery verified at the child's command log), rename_session
   (`set_session_name` reaches the pinned child AND the new title surfaces in the listing) —
   through the REAL `mcpHandler`-level tool functions → selection point → pi client → REAL
   bridge (per-session policy + aggregator) → scripted pi fixture binary. Red pre-change
   (all four fail against the unconditional opencode arm — the exact production 404), green
   post.
2. **ONE selection point, grep-pinned** (`mcp_seam_selection_pin_test.go`):
   `seamClientWithPassword` defined once in seam_client.go; `pi.NewLoopbackSeamClient`
   constructed once; `NewLoopbackClient(getAgentAddr(` appears only at the selection point
   (the pin scope-2's story pointed at, scoped to this seam).
3. `make fmt-check` clean, `go build`/`go vet` clean, `make repolint` all checks passed;
   touched packages' suites green (the two pre-existing supervise-pi subprocess flakes fail
   identically on pristine main — environment, not this change).

## Fake extensions (test infrastructure only)

`pi_fake_test.go`: `get_entries` (file-driven entries dir, empty default), a `_default.script`
fallback (the minted ids are unknown to the test up front), and `set_session_name` persisting
a `session_info` entry to the session file — real-pi behavior (adapter.go's RenameSession
contract: "the name also lands in the session file as a session_info entry and surfaces in
listings").
