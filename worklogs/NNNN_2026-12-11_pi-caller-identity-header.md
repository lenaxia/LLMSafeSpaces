# Worklog: #2258 — the pi session mesh, via the caller-identity header

**Date:** 2026-12-11
**Session:** operator implementation — the origin plugin's pi parity (send_message / subscribe_session identity for pi-harness sessions).
**Status:** Complete

---

## Objective

Close #2258: pi sessions must be able to use `send_message` and
`subscribe_session`. Both refuse on pi pods ("no origin / no caller
identity — degraded pod") because the caller-identity injection rides
the opencode origin plugin, an artifact pi harnesses cannot load.

## Work Completed

- Surveyed the identity machinery end to end: the opencode plugin's
  stamp (`lsp_injected_session` on the stamp-set tools' outgoing
  arguments), the agentd choke-point consumers (send_message's
  #1849 origin resolution, subscribe_session, create_session's
  subscribe edge, the board advance ledger, the strict-args
  admission split), and the pi side's constraint (upstream binary,
  mcp.json rendered by the platform's ConfigWriter).
- Found the parity channel: pi exports `PI_SESSION_ID` for the
  session it runs, and pi's MCP client expands `${…}` env tokens in
  mcp.json header values at request time. The value originates from
  the pi process's own environment — no tool call can influence it,
  the same harness-attestation posture the plugin's stamp carries.
- The wiring: `piPlatformEntryWithCallerIdentity` adds
  `X-LLS-Injected-Session: ${PI_SESSION_ID}` to the platform MCP
  entry at BOTH pi construction sites (sidecar_pi.go's
  ensureBootPiConfig and boot_harness.go's pi branch); the shared
  `platformAgentMCPServerEntry` stays untouched (opencode's channel
  remains the plugin; the header map is copied so the shared entry
  is never mutated).
- The receiving end: `injectPiCallerSession` at the tools/call
  choke point stamps the header onto the stamp-set tools' arguments
  with the plugin's own discipline — unconditional overwrite (#1849
  verbatim), stamp set only (boardStampSetTools — the plugin's tool
  set in lockstep), injected BEFORE strictBoardArgsCheck exactly
  like the plugin's arrival-time stamp (the platform's own stamp is
  not a model emission), original-name guard so alias-shaped board
  calls are never stamped (the plugin never stamps them either).

## Key Decisions

- **The env-expansion header over a pi extension or connection
  attribution**: pi's mcp.json env expansion is a documented,
  load-bearing pi feature (headers resolve per child against its
  own env); the MCP endpoint is stateless HTTP (no
  connection-to-session mapping exists to attribute), and the pi
  harness is an upstream binary this repo does not patch.
- **Inject at the choke point, not per-tool**: every
  identity-consuming verb reads `args["lsp_injected_session"]`
  already; one guarded injection covers them all and keeps the
  stamp/admission semantics byte-identical to the opencode leg.
- **Unconditional overwrite (not fill-if-absent)**: the plugin's
  #1849 rule — the platform namespace is harness-attested, a
  model-supplied copy must never survive. The header overwrites
  whatever the args carried.
- **In-pod trust posture unchanged**: a raw forged POST with the
  header is the same boundary the plugin's stamp already trusts
  (the MCP password is in the harness config either way); this
  change adds no new forgery surface, it removes a
  capability asymmetry.

## Tests Run

- `TestPiCallerIdentityHeader_SendMessageDelivers` — born-red
  against the pre-fix refusal; delivers with
  `origin_mode:injected`.
- `TestPiCallerIdentityHeader_OverwritesModelSuppliedStamp` — the
  forged arg never survives the header.
- `TestPiCallerIdentityHeader_AbsentStillRefuses` — the
  degraded-pod posture is not loosened.
- `TestPiCallerIdentityHeader_SubscribeRegisters` — the watch edge
  registers with the header's session.
- `TestPiCallerIdentityHeader_NonStampSetToolUntouched` + the
  entry-construction pin — plugin-parity guards.
- `TestPlatformMCPEntryIdentityHeader_RendersVerbatim` (pkg/agent/pi)
  — the `${PI_SESSION_ID}` token rides the render byte-exact (a
  templating writer would break the channel silently).
- Broader lanes: the MCP/send/subscribe/strict-args/pin-gate
  subsets in cmd/workspace-agentd and the full pkg/agent/pi suite —
  green. gofmt/vet clean.

## Blockers

None. (Live end-to-end verification — a real pi session calling
send_message — lands with the next pod restart, when this build
reaches production; the unit pins cover both halves of the channel.)

## Files Modified

- `cmd/workspace-agentd/mcp_pi_identity.go` (new) — the header const,
  the choke-point stamp, the entry helper.
- `cmd/workspace-agentd/mcp_pi_identity_test.go` (new) — the pins.
- `cmd/workspace-agentd/mcp_server.go` — the tools/call injection
  point (one guarded call).
- `cmd/workspace-agentd/sidecar_pi.go`,
  `cmd/workspace-agentd/boot_harness.go` — the pi entry sites gain
  the identity header.
- `pkg/agent/pi/configwriter_landed_test.go` — the render-verbatim
  pin.
- `CHANGELOG.md` — the [Unreleased] entry.
