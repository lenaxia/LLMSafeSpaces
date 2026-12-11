// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

// mcp_caller_identity.go — #2258: the harness-neutral caller-identity
// seam at the MCP choke point. send_message's return address,
// subscribe_session's subscriber edge, create_session's subscribe arm,
// session_metadata's default scope, the delete tools' self-guard, and
// the board tools' audit attribution all resolve the calling session
// from ONE args-level key — lsp_injected_session — that the opencode
// origin plugin (runtimes/opencode/plugins/llmsafespaces-origin.js)
// stamps per tool call. pi pods structurally run no plugin, so every
// one of those surfaces refused from pi sessions ('no origin' / 'no
// caller identity' — issue #2258): the session mesh was opencode-only.
//
// The fix rides the seam the board's audit attribution already owns:
// the MCP DISPATCH CHOKE POINT (mcpHandler's tools/call arm) derives
// the calling session connection-side and stamps it into the argument
// map under the SAME lsp_injected_session key, with the plugin's own
// precedence (the platform's stamp overwrites any model-supplied copy
// unconditionally). The connection-side source is one HTTP header —
// X-LLS-Caller-Session — that the harness's MCP client sends on every
// JSON-RPC request; on pi pods the value comes from the supervisor
// (each per-session child is spawned with its session id in
// LLMSAFESPACES_CALLER_SESSION, and mcp.json's platform entry renders
// the header as "${LLMSAFESPACES_CALLER_SESSION}" — pi expands env
// vars in header values, verified against the pinned binary). No
// plugin anywhere: any harness whose MCP traffic carries the header
// gets its sessions' identity injected, and the opencode leg (no
// header on the wire) is byte-identical to today.
//
// Trust posture (unchanged, stated honestly): the header is
// provenance, NOT authentication — exactly like the plugin's stamp
// ("the sentinel is provenance metadata, NOT authentication — every
// session shares the pod credential"). Any in-pod process with the
// workspace password could already forge lsp_injected_session in tool
// arguments today; the header adds no new authority, it moves the
// same platform-authored fact to the layer that can know it on pi.
// The derivation still refuses to stamp anything it cannot verify: an
// unresolvable, malformed, or unknown-session value stamps NOTHING
// (and strips any model-emitted copy — on a header-bearing connection
// the derivation is the only identity source, mirroring the plugin's
// overwrite), so the #1849 posture (refuse an unattested origin, never
// guess) holds on both legs.

import (
	"context"
	"strings"
	"sync"
	"time"

	"go.uber.org/zap"
)

// mcpCallerSessionHeader is the connection-scoped identity header: the
// value the harness's MCP client stamps on every JSON-RPC request. On
// pi pods the platform mcp.json entry renders it as
// "${LLMSAFESPACES_CALLER_SESSION}" (pi's documented env expansion in
// header values) and the supervisor seeds each per-session child's
// env with its session id (piChildCmd) — so every request off that
// child's connection names its session.
const mcpCallerSessionHeader = "X-LLS-Caller-Session"

// piCallerSessionEnv is the per-child env var the supervisor seeds
// (mcp.json's header references it through pi's ${ENV} expansion).
const piCallerSessionEnv = "LLMSAFESPACES_CALLER_SESSION"

// piCallerSessionUnattributed is the non-empty placeholder seeded for
// children with no single session identity (the ephemeral control
// child, the single-process policy's shared child): pi refuses to
// RESOLVE a header whose env var is unset or empty — the whole MCP
// server would fail for that child — so the env is always seeded and
// the unattributable shape carries a value the derivation's format
// guard rejects ('.' is outside every session id charset; it can never
// collide with a real id).
const piCallerSessionUnattributed = "unattributed.control"

// callerSessionDerivationTTL bounds how long one derived session id
// stays trusted without a re-probe: identity is per-connection-stable
// (the child and its session live and die together), so a short cache
// keeps the per-call wire cost at one SessionExists probe per session
// per window. A var so pins can collapse it.
var callerSessionDerivationTTL = 30 * time.Second

// callerSessionDerivations is the derivation cache: header value →
// the verified verdict. Positive AND negative results cache (a bogus
// or forged value must not re-probe per call — the loopback list scan
// is cheap, but a caller looping on a typo should not multiply it).
type callerSessionDerivations struct {
	mu    sync.Mutex
	byVal map[string]callerSessionDerivation
}

type callerSessionDerivation struct {
	sessionID string
	ok        bool
	expires   time.Time
}

var callerSessionCache = &callerSessionDerivations{byVal: map[string]callerSessionDerivation{}}

// callerSessionDerived resolves one header value to a verified session
// id, through the TTL cache. Cache-miss path: SessionExists over the
// harness-keyed seam client (the by-ID probe is immune to the #1452
// list-visibility gap, exactly the probe send_message itself runs).
// The value is platform-authored (the supervisor's own spawn id), so
// there is no §4.4 alias walk: byte-equal passthrough on the happy
// path — resolution and did-you-mean belong to the CALLER-TYPED refs.
// A transport error is NEVER a stamp (fail-closed: an unverified id
// does not ride the args, the same posture as the plugin's absence).
func callerSessionDerived(ctx context.Context, password, raw string) (string, bool) {
	val := strings.TrimSpace(raw)
	now := time.Now()
	callerSessionCache.mu.Lock()
	if d, ok := callerSessionCache.byVal[val]; ok && now.Before(d.expires) {
		callerSessionCache.mu.Unlock()
		return d.sessionID, d.ok
	}
	callerSessionCache.mu.Unlock()

	// Format guard BEFORE any wire round trip: only id-shaped values
	// probe (the unattributed placeholder, a mangled header, or an
	// injection attempt with whitespace/JSON junk costs nothing).
	if val == "" || !bridgeSessionIDRe.MatchString(val) {
		callerSessionCache.mu.Lock()
		callerSessionCache.byVal[val] = callerSessionDerivation{ok: false, expires: now.Add(callerSessionDerivationTTL)}
		callerSessionCache.mu.Unlock()
		return "", false
	}

	client := seamClientWithPassword(password)
	exists, err := client.SessionExists(ctx, val)
	if err != nil {
		// Fail-closed and UNCACHED: a transient bridge failure must not
		// pin a negative verdict for a whole TTL window (the next call
		// re-probes; the successful shape caches below).
		if log != nil {
			log.Debug("mcp caller identity: derivation probe failed — not stamping",
				zap.String("value", val), zap.Error(err))
		}
		return "", false
	}
	d := callerSessionDerivation{ok: exists, expires: now.Add(callerSessionDerivationTTL)}
	if exists {
		d.sessionID = val
	}
	callerSessionCache.mu.Lock()
	callerSessionCache.byVal[val] = d
	callerSessionCache.mu.Unlock()
	return d.sessionID, d.ok
}

// injectCallerSession is the choke-point stamp: derive the calling
// session from the request's connection-scoped header and stamp it
// into the tool arguments under lsp_injected_session — the one key
// every identity consumer already reads (send_message's origin,
// subscribe_session's caller, session_metadata's default scope, the
// delete tools' self-guard, boardManagerSession's audit actor, and
// the board advance ledger's turn-end stamp).
//
// Parity contract with the opencode origin plugin, by construction:
//
//   - STAMP SET: the plugin stamps exactly its INJECTED_SESSION_TOOLS
//     (mirrored in boardStampSetTools, lockstep-pinned by
//     TestStrictBoardArgs_PluginSetParity); the choke point stamps the
//     same set, keyed by the ORIGINAL wire name (an alias-named call
//     is never stamped — the plugin does not stamp aliases either).
//
//   - PRECEDENCE: the platform's stamp overwrites any model-supplied
//     copy unconditionally. On a header-bearing connection the
//     derivation is the ONLY identity source: a value that fails
//     derivation strips the model-emitted key rather than trusting it
//     (an unattested origin is refused downstream, never smuggled in
//     as "injected").
//
//   - ABSENCE: no header (the opencode leg — its platform MCP entry
//     carries none) leaves the arguments byte-identical to today; the
//     plugin's own stamp, when present, already landed in the args and
//     wins by the same overwrite rule.
//
// The stamp runs AFTER strictBoardArgsCheck (argument-shape validation
// first, identity injection where the plugin's stamp would sit) and
// BEFORE callMCPTool, so the dispatch-level consumers — the board
// advance ledger's observeToolCall at callMCPTool's head included —
// see the stamped identity exactly as they see the plugin's.
func injectCallerSession(ctx context.Context, password, headerVal, wireName string, args map[string]any) {
	if args == nil {
		return
	}
	if !boardStampSetTools[wireName] {
		// Parity: the plugin stamps its set only; every other tool
		// arrives (and stays) identity-free on the opencode leg.
		return
	}
	val := strings.TrimSpace(headerVal)
	if val == "" {
		return // the opencode leg: no header, no derivation, byte-identical
	}
	// Header-bearing connection: the derivation is authoritative — a
	// model-emitted copy never survives it (the plugin's overwrite
	// posture, enforced at the seam the plugin cannot reach).
	delete(args, "lsp_injected_session")
	if sid, ok := callerSessionDerived(ctx, password, val); ok {
		args["lsp_injected_session"] = sid
	}
}
