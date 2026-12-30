// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

// control_socket_parity_gate_test.go — #2261's CLASS fix: the harness
// parity gate.
//
// The bug class (four instances and counting): each harness supervisor
// constructs its own control socket and wires its own engines, and
// anything not explicitly wired for the specific harness is nil —
// failing at request time with an "engine unwired" internal error (or
// a silent reserved envelope) instead of being caught at build/test
// time. #2226 (file secrets), #2245 (env credentials), #2258 (caller
// identity), #2261 (file upload — plus disk_recover, fs_audit, and
// script_exec, all of which the sidecar forwards over this socket on
// EVERY pod shape).
//
// The gate's contract, in two layers:
//
//   - METHOD layer (structural, catches future instances): the method
//     set is extracted from the dispatch itself — handleConn's
//     `switch req.Method` in control_socket.go, parsed with go/ast —
//     so a method that does not exist in the dispatch cannot be
//     demanded, and a method ADDED to the dispatch automatically joins
//     the gate. Every extracted method is then driven over a real
//     socket against BOTH harness supervisors' PRODUCTION control
//     server constructions (newSupervisorControlServer /
//     newPiControlSocketServer — the same functions the never-returning
//     entrypoints call, pinned by TestSupervisorEntriesWireProductionControlServers).
//     A method FAILS the gate when any harness answers the
//     "engine unwired" internal-error class, or answers method_unknown
//     without a ledgered, reason-carrying deliberate absence.
//
//   - FIELD layer (defense in depth): the engine/source fields behind
//     the wire methods are asserted non-nil on both constructions, so
//     a nil engine that answers a DESIGNED degradation (metrics'
//     reserved envelope, status' omitted scrub report) cannot hide
//     behind its graceful shape.
//
// The ledger is the honest way to keep a deliberate asymmetry: an
// absence must be DECLARED with its recorded reason or the gate stays
// red. You can no longer add a one-harness method silently — you wire
// it for every harness, or you write down why not.

import (
	"context"
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"net"
	"slices"
	"strings"
	"testing"
	"time"
)

// The harness names the gate reports (the subcommand vocabulary).
const (
	parityHarnessPi       = "supervise-pi"
	parityHarnessOpencode = "supervise-opencode"
)

// parityGateLedger is the set of DELIBERATE per-harness capability
// absences: methods a harness answers method_unknown for ON PURPOSE,
// each with the recorded reason. Everything else must be answered by
// BOTH harnesses. Adding an entry is a design decision that must
// carry its justification here; forgetting to wire an engine gives no
// such escape — the gate stays red until it is wired.
var parityGateLedger = map[string]map[string]string{
	parityHarnessPi: {
		// Capability-typed on the proc iface (#1632): vitals reports ONE
		// supervised child's pid+cpu; supervise-pi is process-per-session
		// (no single child), and its busy evidence is the aggregator's
		// (the event stream + health polls) — the sidecar's watchdog
		// degrades to evidence-unavailable, the same mixed-fleet semantics
		// an older opencode supervisor binary serves.
		"vitals": "pi is multi-child: no single child vitals; busy evidence is the aggregator's",
	},
	parityHarnessOpencode: {
		// Capability-typed field (S5): harness_status is the non-opencode
		// harness driver's parity snapshot; supervise-opencode derives its
		// statusz from the inline HTTP+SSE path instead, so the method is
		// deliberately absent there.
		"harness_status": "opencode's statusz derivation is the inline HTTP+SSE path — no driver aggregator",
	},
}

// gateSafeParams carries the per-method params the gate drives with.
// The gate proves methods are WIRED, not that they succeed — but the
// drive must be SAFE and bounded on every machine that runs the suite:
//
//   - disk_recover: dry_run=true, target_ratio=1.0 → the engine's
//     idempotent fast path (ratio ≤ target ⇒ nothing measured, nothing
//     deleted — never a live sweep of the runner's caches).
//   - fs_audit: a root that does not exist → the grounded walk fails
//     fast and reports the error entries (never a scan of the real
//     /workspace tree, whose size is environment-dependent).
//   - upload_apply / script_exec: empty params → the closed-param
//     validation rejects before any filesystem or exec work.
//   - restart / spawn_env: empty params → the guard-level bad_request
//     answers (the proc is never touched).
var gateSafeParams = map[string]map[string]any{
	"hello":         {},
	"status":        {},
	"restart":       {},
	"spawn_env":     {},
	"refresh_files": {},
	"metrics":       {},
	"vitals":        {},
	"upload_apply":  {},
	"disk_recover":  {"dry_run": true, "target_ratio": 1.0},
	"script_exec":   {},
	"fs_audit":      {"root": "parity-gate-nonexistent-root"},
	// storage_report / storage_gc (tsk-rainy-gondola-exhales): TestMain
	// points the process engine at a nonexistent scratch data dir, and
	// the gc drive skips every step besides — nothing real is touched.
	"storage_report": {},
	"storage_gc":     {"trigger": "parity_gate", "skip_db": true, "skip_outputs": true},
	"harness_status": {},
	// agent_config_quarantine (2026-12-13): a nonexistent path is the
	// safe drive — the supervisor answers with the typed lstat refusal
	// (an ANSWER: the method ran; nothing is quarantined), the same
	// safe-params discipline as fs_audit's nonexistent root. The
	// cross-uid contract itself is pinned in the quarantine tests.
	"agent_config_quarantine": {"path": "parity-gate-nonexistent-root/settings.json"},
}

// gateDispatchMethods extracts the control protocol's method set from
// the dispatch itself: handleConn's `switch req.Method` in
// control_socket.go. This is the structural half of the gate — the
// method list can never drift from the dispatch, and a method added
// tomorrow is gated tomorrow. The extraction refuses to pass vacuously
// (missing function, missing switch, empty case set, or a missing
// member of the frozen v1 core each fail loudly).
func gateDispatchMethods(t *testing.T) []string {
	t.Helper()
	const src = "control_socket.go"
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, src, nil, 0)
	if err != nil {
		t.Fatalf("parity gate: parse %s: %v", src, err)
	}
	var handleConn *ast.FuncDecl
	for _, decl := range f.Decls {
		if fd, ok := decl.(*ast.FuncDecl); ok && fd.Name.Name == "handleConn" && fd.Body != nil {
			handleConn = fd
			break
		}
	}
	if handleConn == nil {
		t.Fatalf("parity gate: handleConn not found in %s — the dispatch moved; the gate must follow it (a gate that cannot find the dispatch must fail, never pass)", src)
	}
	var methods []string
	ast.Inspect(handleConn.Body, func(n ast.Node) bool {
		sw, ok := n.(*ast.SwitchStmt)
		if !ok {
			return true
		}
		// The dispatch: switch req.Method { case "hello": ... }
		sel, ok := sw.Tag.(*ast.SelectorExpr)
		if !ok {
			return true
		}
		if id, ok := sel.X.(*ast.Ident); !ok || id.Name != "req" || sel.Sel.Name != "Method" {
			return true
		}
		for _, clause := range sw.Body.List {
			cc, ok := clause.(*ast.CaseClause)
			if !ok {
				continue
			}
			for _, expr := range cc.List {
				if lit, ok := expr.(*ast.BasicLit); ok && lit.Kind == token.STRING {
					methods = append(methods, strings.Trim(lit.Value, `"`))
				}
			}
		}
		return true
	})
	if len(methods) == 0 {
		t.Fatalf("parity gate: no case clauses on the req.Method switch in %s — the gate is stale; update it", src)
	}
	// The frozen v1 core (design 0051 A.2 + the additive methods that
	// joined it). If one of these disappears the protocol changed
	// deliberately: bump the version and update the gate in the same
	// commit — never let the extraction shrink silently.
	for _, want := range []string{
		"hello", "status", "restart", "spawn_env", "refresh_files",
		"metrics", "vitals", "upload_apply", "disk_recover",
		"script_exec", "fs_audit", "harness_status",
		"storage_report", "storage_gc",
	} {
		if !slices.Contains(methods, want) {
			t.Fatalf("parity gate: dispatched method %q not extracted — protocol v1's method set is frozen; if this removal is deliberate, bump the protocol and update the gate", want)
		}
	}
	return methods
}

// gateFunctionCalls returns the set of function/method call names made
// inside one function of one source file (AST-scoped: the call must
// appear inside the named function, not merely anywhere in the file).
func gateFunctionCalls(t *testing.T, src, fn string) map[string]bool {
	t.Helper()
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, src, nil, 0)
	if err != nil {
		t.Fatalf("parity gate: parse %s: %v", src, err)
	}
	var decl *ast.FuncDecl
	for _, d := range f.Decls {
		if fd, ok := d.(*ast.FuncDecl); ok && fd.Name.Name == fn && fd.Body != nil {
			decl = fd
			break
		}
	}
	if decl == nil {
		t.Fatalf("parity gate: function %s not found in %s", fn, src)
	}
	calls := map[string]bool{}
	ast.Inspect(decl.Body, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		switch fun := call.Fun.(type) {
		case *ast.Ident:
			calls[fun.Name] = true
		case *ast.SelectorExpr:
			calls[fun.Sel.Name] = true
		}
		return true
	})
	return calls
}

// gateOpencodeServer builds the opencode arm's PRODUCTION control
// server: the real construction (newSupervisorControlServer — engines
// and sources wired) over a real managedProcess test child (the
// cred_restart_gate_test.go fixture), with the real env-driven upload
// engine.
func gateOpencodeServer(t *testing.T) *controlSocketServer {
	t.Helper()
	withTestLogger(t)
	p := newGateTestProcess(t)
	a := &managedProcAdapter{p: p, pullCtx: context.Background()}
	srv, err := newSupervisorControlServer("127.0.0.1:0", a, uploadApplyEngineFromEnv())
	if err != nil {
		t.Fatalf("parity gate: opencode construction: %v", err)
	}
	t.Cleanup(func() { _ = srv.close() })
	go srv.serve()
	return srv
}

// gatePiServer builds the pi arm's PRODUCTION control server:
// newPiControlSocketServer (the #2261 wiring) over a minimal supervisor
// carrying what the driven methods read — the aggregator (status/
// harness_status) and the spawn cfg (the script-exec env's agent dir);
// the delivery core wires lazily exactly as the pin families' zero-
// value constructions do.
func gatePiServer(t *testing.T) *controlSocketServer {
	t.Helper()
	sup := &piSupervisor{
		agg: newPiStateAggregator(),
		cfg: piSpawnConfig{AgentDir: t.TempDir()},
	}
	srv, err := newPiControlSocketServer("127.0.0.1:0", sup, uploadApplyEngineFromEnv())
	if err != nil {
		t.Fatalf("parity gate: pi construction: %v", err)
	}
	t.Cleanup(func() { _ = srv.close() })
	go srv.serve()
	return srv
}

// gateDial drives ONE method over a real TCP round trip against a
// serving control socket: one JSON request per connection (A.0), the
// response decoded into the wire shape.
func gateDial(t *testing.T, addr, method string, params map[string]any) controlResponse {
	t.Helper()
	conn, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatalf("parity gate: dial %s for %q: %v", addr, method, err)
	}
	defer func() { _ = conn.Close() }()
	_ = conn.SetDeadline(time.Now().Add(20 * time.Second))
	v, id := 1, int64(1)
	if err := json.NewEncoder(conn).Encode(controlRequest{V: &v, ID: &id, Method: method, Params: params}); err != nil {
		t.Fatalf("parity gate: send %q: %v", method, err)
	}
	var resp controlResponse
	if err := json.NewDecoder(conn).Decode(&resp); err != nil {
		t.Fatalf("parity gate: read %q: %v (a method that hangs past the deadline surfaces here — the gate drives every method, so guards must answer)", method, err)
	}
	return resp
}

// TestControlSocketHarnessParityGate is the gate itself: every
// dispatched control-socket method, driven against BOTH harness
// supervisors' production control-server constructions, must be
// ANSWERED — never the "engine unwired" internal-error class, and
// method_unknown only for a ledgered deliberate absence.
//
// Born-red (the mutation proof this criterion demands): delete the pi
// arm's `srv.uploadApply = uploadEngine` line and this test fails with
// supervise-pi answering `internal: upload_apply engine unwired`;
// restore it and the gate passes. The same red fires for any future
// engine field wired on one harness only.
func TestControlSocketHarnessParityGate(t *testing.T) {
	methods := gateDispatchMethods(t)
	for _, ledgerHarness := range slices.Sorted(maps.Keys(parityGateLedger)) {
		for ledgerMethod := range parityGateLedger[ledgerHarness] {
			if !slices.Contains(methods, ledgerMethod) {
				t.Errorf("parity gate: ledger entry %s/%q names a method the dispatch never answers — fix the ledger (typo?) or wire the method", ledgerHarness, ledgerMethod)
			}
		}
	}

	arms := []struct {
		harness string
		srv     *controlSocketServer
	}{
		{parityHarnessOpencode, gateOpencodeServer(t)},
		{parityHarnessPi, gatePiServer(t)},
	}

	for _, arm := range arms {
		for _, method := range methods {
			params, ok := gateSafeParams[method]
			if !ok {
				// A method the dispatch answers but the gate has no safe
				// params for: the gate REFUSES to skip it silently —
				// provide safe params (this failure is the reminder).
				t.Errorf("parity gate: no safe params registered for dispatched method %q — the gate must drive every method; add a params entry", method)
				continue
			}
			resp := gateDial(t, arm.srv.addr(), method, params)
			if resp.Error != nil {
				if resp.Error.Code == "internal" && strings.Contains(resp.Error.Message, "unwired") {
					t.Errorf("parity gate: %s answers %q with the unwired-engine bug class: %s: %s — wire the engine for EVERY harness (the #2261 class)",
						arm.harness, method, resp.Error.Code, resp.Error.Message)
					continue
				}
				if resp.Error.Code == "method_unknown" {
					if reason, ledgered := parityGateLedger[arm.harness][method]; ledgered {
						t.Logf("parity gate: %s/%q is a ledgered deliberate absence: %s", arm.harness, method, reason)
						continue
					}
					t.Errorf("parity gate: %s answers %q with method_unknown and NO ledger entry — either wire the capability for this harness or record the deliberate absence (with its reason) in parityGateLedger",
						arm.harness, method)
					continue
				}
				// Any other error code is an ANSWER: the method ran past its
				// wiring (bad_request guard, typed runtime failure, ...).
				t.Logf("parity gate: %s/%q answered (typed error %s: %s)", arm.harness, method, resp.Error.Code, resp.Error.Message)
				continue
			}
			// hello's self-identification is a parity surface too
			// (#2261 review round): the answer must name the SERVING
			// harness arm, never another harness's name — the
			// pre-capability hardcode answered "supervise-opencode" on
			// pi pods, the same one-harness lie this gate exists to make
			// unlandable.
			if method == "hello" && resp.Result != nil {
				if name, _ := resp.Result["supervisor"].(string); name != arm.harness {
					t.Errorf("parity gate: %s's hello self-identifies as %q — hello must name the serving harness (the supervisorNamer capability; the #2261 class: a parity surface that lies)", arm.harness, name)
					continue
				}
			}
			if resp.Result == nil {
				// The omitempty-empty shape: controlResponse omits an EMPTY
				// result map, and a legitimately-empty snapshot (harness_status
				// over a zero-session aggregator — every field omitempty)
				// marshals to exactly that. The real poller decodes it as the
				// zero snapshot ("no evidence", never an alert), so the method
				// is ANSWERED; the classes the gate guards are the error shapes
				// above, not the empty result.
				t.Logf("parity gate: %s/%q answered (omitempty-empty result: zero snapshot)", arm.harness, method)
				continue
			}
			t.Logf("parity gate: %s/%q answered (result)", arm.harness, method)
		}
	}
}

// TestControlSocketParityEngineFieldsWired is the gate's FIELD layer:
// the engine/source fields behind the wire methods must be non-nil on
// BOTH production constructions. The method layer above catches the
// loud "unwired" error shapes; this layer catches the silent ones — a
// nil metricsSource or legacyScrubSnapshot answers a DESIGNED
// degradation (the reserved envelope / the omitted report field), so
// only the field assertion can hold the two harnesses to the same
// substance. harnessStatus is the one capability-typed asymmetry (the
// ledger's mirror).
func TestControlSocketParityEngineFieldsWired(t *testing.T) {
	type field struct {
		name  string
		wired func(*controlSocketServer) bool
	}
	engineFields := []field{
		{"uploadApply", func(s *controlSocketServer) bool { return s.uploadApply != nil }},
		{"diskRecover", func(s *controlSocketServer) bool { return s.diskRecover != nil }},
		{"scriptExec", func(s *controlSocketServer) bool { return s.scriptExec != nil }},
		{"fsAudit", func(s *controlSocketServer) bool { return s.fsAudit != nil }},
		{"ocStorage", func(s *controlSocketServer) bool { return s.ocStorage != nil }},
		{"metricsSource", func(s *controlSocketServer) bool { return s.metricsSource != nil }},
		{"legacyScrubSnapshot", func(s *controlSocketServer) bool { return s.legacyScrubSnapshot != nil }},
	}
	for _, tc := range []struct {
		harness string
		srv     *controlSocketServer
	}{
		{parityHarnessOpencode, gateOpencodeServer(t)},
		{parityHarnessPi, gatePiServer(t)},
	} {
		for _, f := range engineFields {
			if !f.wired(tc.srv) {
				t.Errorf("parity gate: %s wires no %s — every harness-neutral engine/source field must be wired on every harness construction (the #2261 class)", tc.harness, f.name)
			}
		}
	}
	// The one declared asymmetry: pi serves harness_status, opencode
	// deliberately does not (ledgered above with its reason).
	if gatePiServer(t).harnessStatus == nil {
		t.Error("parity gate: supervise-pi must serve its harness_status capability")
	}
}

// TestSupervisorEntriesWireProductionControlServers pins the chain the
// gate trusts: each harness's ENTRYPOINT (the never-returning command
// function) must construct its control socket through the PRODUCTION
// constructor the gate drives, and must build the upload engine through
// its env-driven constructor with the boot scrub + sweeper — so the
// gate's constructions are the real ones, and a revert of the entry to
// a bare newControlSocketServer call is a red test, not a silent
// unwiring.
func TestSupervisorEntriesWireProductionControlServers(t *testing.T) {
	pi := gateFunctionCalls(t, "pi_supervisor.go", "runSupervisePiCommand")
	for _, want := range []string{
		"uploadApplyEngineFromEnv", // the #2261 engine construction
		"scrubDestination",         // the boot scrub (design 0060 §4.3)
		"startDestinationSweeper",  // the TTL sweeper (§4.4)
		"newPiControlSocketServer", // the production constructor (the gate's pi arm)
	} {
		if !pi[want] {
			t.Errorf("parity gate: runSupervisePiCommand no longer calls %s — the entry must use the production wiring the gate pins (#2261)", want)
		}
	}

	oc := gateFunctionCalls(t, "supervise_opencode.go", "runSuperviseOpencodeCommand")
	for _, want := range []string{
		"uploadApplyEngineFromEnv",
		"newSupervisorControlServer",
	} {
		if !oc[want] {
			t.Errorf("parity gate: runSuperviseOpencodeCommand no longer calls %s — the entry must use the production wiring the gate pins", want)
		}
	}
}
