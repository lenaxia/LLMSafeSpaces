// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

// mcp_pi_identity.go — #2258: the PI parity of the opencode origin
// plugin's caller-identity stamp.
//
// The opencode leg stamps the calling session onto the platform
// tools' outgoing arguments via the first-party origin plugin
// (runtimes/opencode/plugins/llmsafespaces-origin) — "lsp_injected_
// session", the platform namespace key agentd's MCP choke point
// reads for send_message / subscribe_session / create_session's
// subscribe edge. Pi harnesses cannot load that plugin (it is an
// opencode artifact), so on pi pods those tools refused with
// "no origin / no caller identity (degraded pod)" — the session
// mesh was opencode-only (#2258).
//
// The parity channel: pi's own per-session env. Pi exports
// PI_SESSION_ID for the session it is running (pi's documented
// environment), and pi's MCP client expands ${PI_SESSION_ID} in the
// platform mcp.json entry's headers at request time (pi's documented
// env expansion — the value comes from the pi process's OWN
// environment, which no tool call can influence). The sidecar's pi
// boot wiring (sidecar_pi.go / boot_harness.go) pins that header on
// the entry; THIS file is the receiving end: the header arrives on
// every tools/call, and the choke point stamps it onto the
// stamp-set tools' arguments with the plugin's own discipline —
//
//   - UNCONDITIONAL overwrite: the platform namespace is
//     harness-attested; a model-supplied copy can never survive
//     (the #1849 rule, verbatim from the plugin's contract);
//   - the STAMP SET ONLY (boardStampSetTools — the plugin's own
//     tool set, kept in lockstep by TestStrictBoardArgs_
//     PluginSetParity): exactly the tools whose identity is
//     load-bearing, never an extra field anywhere else.
//
// Trust posture: identical to the plugin stamp. The model cannot
// forge the header through its own tool calls (it cannot change the
// pi process's env), and a raw forged POST is the same in-pod
// boundary the plugin's stamp already trusts (the MCP password is
// in the harness config either way). OpenCode pods never send the
// header (PI_SESSION_ID is unset there), so the plugin stamp remains
// their channel, unchanged.

import (
	"net/http"
	"strings"

	"github.com/lenaxia/llmsafespaces/pkg/agent"
)

// piPlatformEntryWithCallerIdentity is the mcp.json side of #2258:
// the pi entry gains the ${PI_SESSION_ID} header pi expands at
// request time (its own per-session env) so the harness-attested
// caller identity rides every tools/call — received by
// injectPiCallerSession at the choke point. The shared
// platformAgentMCPServerEntry stays untouched (opencode pods keep
// the origin plugin as their identity channel; the header is
// pi-specific wiring, added at both pi entry construction sites).
func piPlatformEntryWithCallerIdentity(entry agent.MCPServerEntry) agent.MCPServerEntry {
	// Copy the header map: the entry is constructed from the SHARED
	// platformAgentMCPServerEntry at both pi sites, and that shared
	// construction must stay untouched (opencode's channel is the
	// plugin, never this header).
	headers := make(map[string]string, len(entry.Headers)+1)
	for k, v := range entry.Headers {
		headers[k] = v
	}
	// The literal ${PI_SESSION_ID} is INTENTIONAL: it is pi's env
	// expansion syntax, resolved per pi child against its own
	// environment — never a Go format string, never interpolated
	// here.
	headers[piCallerSessionHeader] = "${PI_SESSION_ID}"
	entry.Headers = headers
	return entry
}

// piCallerSessionHeader is the #2258 wire name: the header pi's MCP
// client sets by expanding ${PI_SESSION_ID} from the platform mcp.json
// entry the sidecar renders (sidecar_pi.go).
const piCallerSessionHeader = "X-LLS-Injected-Session"

// injectPiCallerSession stamps the header's harness-attested session
// identity onto the stamp-set tools' arguments — the pi parity of the
// origin plugin's unconditional overwrite. No header, a blank header
// (an env-less or non-pi client), or a tool outside the stamp set:
// nothing is stamped, byte-identical behavior (the degraded-pod
// refusals stay pinned exactly as they are).
//
// The stamp happens BEFORE strictBoardArgsCheck on purpose: the
// injected key is the platform's own stamp (not a model emission), so
// the strict lane must see it exactly as it sees the plugin's
// arrival-time stamp on opencode pods — admitted on stamp-set tools,
// and the original-name guard means alias-shaped calls are never
// stamped (the plugin never stamps them either).
func injectPiCallerSession(r *http.Request, originalToolName string, args map[string]any) map[string]any {
	if r == nil {
		return args
	}
	h := strings.TrimSpace(r.Header.Get(piCallerSessionHeader))
	if h == "" || !boardStampSetTools[originalToolName] {
		return args
	}
	if args == nil {
		args = map[string]any{}
	}
	args["lsp_injected_session"] = h
	return args
}
