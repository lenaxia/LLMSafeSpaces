// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package opencode

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/lenaxia/llmsafespaces/pkg/agent/opencode/wire"
)

// The port regression gates (#2234, owner requirement 2026-12-08). Three
// legs live here; the live-binary legs (consumer integration + the
// contract script's 2.x variant) live in the integration harness and
// local/opencode-binary-contract-v2.sh.
//
// LEG 1 — ROUTE MAPPING EXHAUSTIVENESS: the V1→V2 route table below is
// the port's contract. It is enforced against BOTH sides of the wire:
// every V1 route root the consuming source actually references must be
// covered (no unmapped route families — the silent-404/HTML-shell class
// the spike exposed), every table entry must reference a root that
// really appears in source (no stale/aspirational entries), and every
// mapped V2 route must EXIST in the pinned spec fixture with the exact
// method+path (openapi-2.4.5.json — the no-silent-404 guarantee).
//
// LEG 2 — EVENT PARITY: every load-bearing V1 event type (the analysis
// §2.2 set the fold/presence/usagestream/deny-bound/pendingCoupling/
// turn_resume/zombie-sweep consumers key on) has a V2 mapping whose type
// exists in the spec's 101-type enum, and the decoder-level state
// equivalence is asserted on representative wire payloads (fixture
// shapes on both sides).
//
// LEG 3 — DUAL-STACK ISOLATION: the V1 and V2 event taxonomies are
// DISJOINT (a name in both maps would mask drift — an unknown-type
// counter could never distinguish the generations), the V1 suffix rule
// survives, and V1 fixture streams classify exactly as they did
// pre-port (the golden suite already pins decoder behavior; this leg
// pins the classification layer the port touched).

// portRoute is one row of the V1→V2 route contract.
type portRoute struct {
	v1Method string
	v1Path   string
	v2Method string // "" — no V2 equivalent (must be a known port decision)
	v2Path   string
	// wireChanged documents the request/response shape delta; the
	// consumers port against this note. Empty = shape-compatible.
	wireChanged string
}

// portRoutes is EVERY V1 route the platform calls (the analysis §2.1
// inventory, verified against source literals by this test). V2 paths
// use the spec's parameter form ({sessionID} etc.) so the spec-side
// assertion is exact.
var portRoutes = []portRoute{
	{v1Method: "POST", v1Path: "/session", v2Method: "POST", v2Path: "/api/session",
		wireChanged: "response {data: Session.Info} — no status field; outcome+time.busy/idle after turns"},
	{v1Method: "GET", v1Path: "/session", v2Method: "GET", v2Path: "/api/session",
		wireChanged: "body-cursor {data, cursor{previous,next}} (default 50/page; V1 silently capped 100)"},
	{v1Method: "GET", v1Path: "/session/{id}", v2Method: "GET", v2Path: "/api/session/{sessionID}",
		wireChanged: "{data: Session.Info}; 404 typed SessionNotFoundError, 400 malformed id"},
	{v1Method: "PATCH", v1Path: "/session/{id}", v2Method: "PATCH", v2Path: "/api/session/{sessionID}",
		wireChanged: "204; body gains metadata/permissions/archived"},
	{v1Method: "DELETE", v1Path: "/session/{id}", v2Method: "DELETE", v2Path: "/api/session/{sessionID}",
		wireChanged: "204 hit; 404 typed miss (idempotent per #2176)"},
	{v1Method: "POST", v1Path: "/session/{id}/message", v2Method: "POST", v2Path: "/api/session/{sessionID}/prompt",
		wireChanged: "flat {id?, text, delivery steer|queue, resume?} — no parts[], NO per-prompt model (session model only); response = inbox item; completion correlation moves to SSE+history"},
	{v1Method: "GET", v1Path: "/session/{id}/message", v2Method: "GET", v2Path: "/api/session/{sessionID}/message",
		wireChanged: "typed union items (user.text top-level, assistant.content[], idle, system, …); body cursor {data, cursor} replaces the X-Next-Cursor header; limit/order/type filters"},
	{v1Method: "PATCH", v1Path: "/session/{sid}/message/{mid}/part/{pid}", v2Method: "", v2Path: "",
		wireChanged: "NO EQUIVALENT — parts are internal rows; the #2151 lane-7 zombie sweep redesigns around session.execution.* + /api/session/active (port decision, tracked in the consumer port)"},
	{v1Method: "POST", v1Path: "/session/{id}/summarize", v2Method: "POST", v2Path: "/api/session/{sessionID}/compact",
		wireChanged: "{id?, delivery?} — no providerID/modelID (the session's model summarizes; set it via the model route first); response = inbox compaction item"},
	{v1Method: "POST", v1Path: "/session/{id}/abort", v2Method: "POST", v2Path: "/api/session/{sessionID}/interrupt",
		wireChanged: "non-destructive (queue survives); 200 {interrupted: bool} not 200-empty"},
	{v1Method: "GET", v1Path: "/session/status", v2Method: "GET", v2Path: "/api/session/active",
		wireChanged: "presence-only {data: {sesID: {type: running}}} — absence = idle; the 5-value vocabulary re-derives from session.execution.* events"},
	{v1Method: "GET", v1Path: "/event", v2Method: "GET", v2Path: "/api/event",
		wireChanged: "data:-only frames stay, but envelope {id, created, metadata, type, location, data:{payload}, durable{aggregateID,seq,version}} — payload properties→data; 101-type taxonomy; ?types= server-side filter (repeated params)"},
	{v1Method: "GET", v1Path: "/question", v2Method: "GET", v2Path: "/api/session/{sessionID}/form",
		wireChanged: "forms: {id: frm_…, fields:[{key, type, options:[{value,label,description}], custom}]}; global list at /api/form"},
	{v1Method: "POST", v1Path: "/question/{id}/reply", v2Method: "POST", v2Path: "/api/session/{sessionID}/form/{formID}/reply",
		wireChanged: "{answer: {fieldKey: value}} replaces {answers: string[][]}"},
	{v1Method: "POST", v1Path: "/question/{id}/reject", v2Method: "DELETE", v2Path: "/api/session/{sessionID}/form/{formID}",
		wireChanged: "DELETE cancels (form.cancelled event)"},
	{v1Method: "GET", v1Path: "/permission", v2Method: "GET", v2Path: "/api/session/{sessionID}/permission",
		wireChanged: "request {id: per_…, action, resources[], save[], source} — permission→action, patterns→resources, always→save; global list at /api/permission/request"},
	{v1Method: "POST", v1Path: "/permission/{id}/reply", v2Method: "POST", v2Path: "/api/session/{sessionID}/permission/{requestID}/reply",
		wireChanged: "reply key renamed decision (once|always|reject — values identical)"},
	{v1Method: "GET", v1Path: "/provider", v2Method: "GET", v2Path: "/api/provider",
		wireChanged: "{location, data:[Provider.Info]} (the 1.19.5 route merge, completed)"},
	{v1Method: "GET", v1Path: "/config/providers", v2Method: "GET", v2Path: "/api/model",
		wireChanged: "{location, data:[Model.Info]} — per-model limit/capabilities/cost"},
	{v1Method: "PATCH", v1Path: "/global/config", v2Method: "PATCH", v2Path: "/api/experimental/config",
		wireChanged: "read side GET /api/config (normalized documents); the write route is experimental"},
	{v1Method: "PUT", v1Path: "/auth/{providerID}", v2Method: "POST", v2Path: "/api/credential",
		wireChanged: "credential CRUD (/api/credential, /{id}, /{id}/activate) replaces the per-provider PUT"},
	{v1Method: "POST", v1Path: "/instance/dispose", v2Method: "POST", v2Path: "/api/location/reload",
		wireChanged: "the #2269 port decision: instances became locations — the dispose (invalidate instance state so fresh auth is read) maps to the location reload (POST /api/location/reload, 'Reload configuration'); /api/experimental/space/reset is the harder reset"},
	{v1Method: "GET", v1Path: "/global/health", v2Method: "GET", v2Path: "/api/info",
		wireChanged: "{version, pid, urls, paths, capabilities} — doubles as the generation probe (1.18.x answers the HTML shell here)"},
	{v1Method: "GET", v1Path: "/agent", v2Method: "GET", v2Path: "/api/agent",
		wireChanged: "agents carry the new permission grammar {action, resource, effect}"},
}

// v1RouteRoots are the first-segment roots of every V1 opencode route.
// The source scanner maps every found literal to one of these; anything
// with an opencode V1 root that is NOT in the table fails the leg.
var v1RouteRoots = map[string]bool{
	"session": true, "event": true, "question": true, "permission": true,
	"provider": true, "config": true, "global": true, "auth": true,
	"instance": true, "agent": true,
}

// stringLiteralRe extracts every double-quoted Go string literal.
var stringLiteralRe = regexp.MustCompile(`"([^"\\]*(\\.[^"\\]*)*)"`)

// scanDirV1RouteRoots scans one consumer dir's non-test .go files for
// V1 opencode route literals and returns the found route roots. An
// unreadable dir is an ERROR — the declared consumer scans must fail
// loudly, never silently skip (the port-route-scan-paths finding: the
// two-levels-short paths made agentd/handlers invisible while the leg
// stayed green).
func scanDirV1RouteRoots(dir string) (map[string]bool, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, fmt.Errorf("scan dir %s unreadable: %w", dir, err)
	}
	roots := map[string]bool{}
	for _, e := range entries {
		name := e.Name()
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			return nil, fmt.Errorf("scan file %s: %w", filepath.Join(dir, name), err)
		}
		for _, m := range stringLiteralRe.FindAllStringSubmatch(string(raw), -1) {
			lit := m[1]
			if !strings.HasPrefix(lit, "/") {
				continue
			}
			seg := strings.TrimPrefix(lit, "/")
			if i := strings.IndexAny(seg, "/?"); i >= 0 {
				seg = seg[:i]
			}
			if v1RouteRoots[seg] {
				roots[seg] = true
			}
		}
	}
	return roots, nil
}

// portTableRoots extracts the V1 route-root set of a route table.
func portTableRoots(routes []portRoute) map[string]bool {
	roots := map[string]bool{}
	for _, r := range routes {
		seg := strings.TrimPrefix(r.v1Path, "/")
		if i := strings.IndexAny(seg, "/"); i >= 0 {
			seg = seg[:i]
		}
		roots[seg] = true
	}
	return roots
}

// TestPortRouteMappingExhaustive — LEG 1. See the file doc.
func TestPortRouteMappingExhaustive(t *testing.T) {
	// --- side A: every table V1 root appears in the consuming source ---
	// Scan the declared consumer dirs (the opencode seam, the in-pod
	// agentd, the API proxy, and the API services) for opencode V1
	// route literals. The paths are relative to THIS package's dir
	// (pkg/agent/opencode) — the repo root is three levels up.
	//
	// api/internal/services is the 0.44.34 postmortem's blind spot:
	// the dir was a live consumer (the raw /session POST and the /mcp
	// poll lived there) but was never in this scan — and its raw URLs
	// were Sprintf-embedded ("http://%s:%d/session"), structurally
	// invisible to this literal-prefixed-with-"/" scanner even when
	// the dir IS scanned. The raw-create seam story moved both behind
	// pkg/agent/opencode (the pin gate's structural arm guards the
	// URL form, repo-wide); the dir stays declared here so any FUTURE
	// literal V1 route in the services tree is table-checked like
	// every other consumer.
	scanDirs := []string{
		".",
		"../../../cmd/workspace-agentd",
		"../../../api/internal/handlers",
		"../../../api/internal/services",
	}
	foundRoots := map[string]bool{}
	agentdRoots := map[string]bool{}
	for _, dir := range scanDirs {
		roots, err := scanDirV1RouteRoots(dir)
		if err != nil {
			t.Fatalf("LEG 1 consumer scan: %v — a declared scan dir must exist and be readable; a silent skip here would unsupervise the agentd/API route families (port-route-scan-paths)", err)
		}
		if dir == "../../../cmd/workspace-agentd" {
			for r := range roots {
				agentdRoots[r] = true
			}
		}
		for r := range roots {
			foundRoots[r] = true
		}
	}
	if len(foundRoots) == 0 {
		t.Fatalf("source scan found no V1 route literals — the scanner is broken, not the code")
	}
	// The agentd dir must actually contribute: its consumer literals
	// (session/, permission/, question/, config/providers, global/health,
	// provider, event) are the leg's declared supervision surface.
	if len(agentdRoots) == 0 {
		t.Fatalf("the agentd scan found no V1 route literals — cmd/workspace-agentd is a declared consumer; an empty result means the scan is pointed at the wrong dir (port-route-scan-paths)")
	}
	tableRoots := portTableRoots(portRoutes)
	for root := range foundRoots {
		if !tableRoots[root] {
			t.Errorf("LEG 1 GAP: source calls V1 route root /%s but the port route table has no entry — unmapped route family (the silent-404/HTML-shell class)", root)
		}
	}
	for root := range tableRoots {
		if !foundRoots[root] {
			t.Errorf("LEG 1 STALE: table maps V1 root /%s but no source literal references it — remove or re-verify the entry", root)
		}
	}

	// --- side B: every mapped V2 route exists in the spec, method+path ---
	spec, err := loadSpecPaths()
	if err != nil {
		t.Fatalf("load spec: %v", err)
	}
	noEquiv := 0
	for _, r := range portRoutes {
		if r.v2Method == "" {
			noEquiv++
			if r.wireChanged == "" {
				t.Errorf("LEG 1: %s %s has no V2 mapping and no documented decision", r.v1Method, r.v1Path)
			}
			continue
		}
		if !spec[r.v2Method+" "+r.v2Path] {
			t.Errorf("LEG 1 SILENT-404: %s %s → %s %s is NOT in openapi-2.4.5.json — the mapping is wrong or upstream moved it", r.v1Method, r.v1Path, r.v2Method, r.v2Path)
		}
	}
	if noEquiv == 0 {
		t.Fatalf("LEG 1: expected the documented no-equivalent entries (part patch, instance dispose) — table edited?")
	}
}

// loadSpecPaths loads the pinned 2.4.5 spec's method+path set.
func loadSpecPaths() (map[string]bool, error) {
	raw, err := os.ReadFile("testdata/openapi-2.4.5.json")
	if err != nil {
		return nil, err
	}
	var spec struct {
		Paths map[string]map[string]json.RawMessage `json:"paths"`
	}
	if err := json.Unmarshal(raw, &spec); err != nil {
		return nil, err
	}
	out := map[string]bool{}
	for path, ops := range spec.Paths {
		for method := range ops {
			switch method {
			case "get", "post", "put", "patch", "delete":
				out[strings.ToUpper(method)+" "+path] = true
			}
		}
	}
	return out, nil
}

// portEventPair is one LEG 2 row: a load-bearing consumer branch keyed
// on a V1 event type, the 2.x replacement, and the invariant the
// consumer re-derives.
type portEventPair struct {
	consumer  string
	v1Event   string
	v2Event   string
	invariant string
}

// portEventPairs — the analysis §2.2 load-bearing set.
var portEventPairs = []portEventPair{
	{"deny bound / pendingCoupling (ask input)", "question.asked", "form.created", "a pending ask fires with an addressable id (frm_) and terminal reply/reject routes"},
	{"deny bound / pendingCoupling (ask resolution)", "question.replied", "form.replied", "reply is observable and clears the pending ask"},
	{"deny bound (permission input)", "permission.asked", "permission.asked", "same type name; fields permission→action, patterns→resources"},
	{"deny bound (permission resolution)", "permission.replied", "permission.replied", "same type name"},
	{"busy truth (fold, settle, zombie sweep, statusz)", "session.status {busy}", "session.execution.started", "turn start is observable per session"},
	{"busy truth (settle gates)", "session.status {idle}", "session.execution.succeeded|failed|interrupted", "turn end is observable per session, with the outcome vocabulary"},
	{"metering / usagestream (#739)", "session.updated (info.tokens/cost)", "session.usage.updated {cost, tokens} + session.step.ended {tokens, cost}", "cumulative usage per session; step-level usage per assistant step"},
	{"metering model attribution", "session.updated (info.model)", "session.step.started {model}", "the model rides the step start on 2.x"},
	{"fold / presence (part lifecycle)", "message.part.updated", "session.text.* / session.tool.* / session.reasoning.*", "per-part progress events (part lifecycle family)"},
	{"presence (streaming)", "message.part.delta", "session.text.delta {ordinal, delta}", "streaming chunks carry delta text"},
	{"queue-drain admission (board bounce, send_message)", "session.next.prompt.admitted", "session.inbox.enqueued {inboxID, item}", "admission is observable before delivery"},
	{"queue-drain delivery", "session.next.prompted", "session.inbox.delivered {inboxID}", "delivery to the turn is observable"},
	{"turn_resume (#1732 abort class)", "session.error {MessageAbortedError}", "session.execution.interrupted {reason: user}", "user-initiated interrupt is a first-class event — no heuristic"},
	{"turn_resume (infra loss class)", "assistant finish unknown", "session.execution.failed + session.step.failed {error}", "infra loss is outcome-typed — no finish-unknown heuristic"},
	{"legacy per-step usage", "session.next.step.ended", "session.step.ended {tokens, cost}", "step usage rides the terminal step event"},
}

// TestPortEventParity — LEG 2. See the file doc.
func TestPortEventParity(t *testing.T) {
	// The V2 side of every pair must exist in the spec's 101-type enum
	// (the /api/event `types` query parameter).
	raw, err := os.ReadFile("testdata/openapi-2.4.5.json")
	if err != nil {
		t.Fatalf("load spec: %v", err)
	}
	var spec struct {
		Paths map[string]struct {
			Get struct {
				Parameters []struct {
					Name   string `json:"name"`
					Schema struct {
						AnyOf []struct {
							Enum []string `json:"enum"`
						} `json:"anyOf"`
					} `json:"schema"`
				} `json:"parameters"`
			} `json:"get"`
		} `json:"paths"`
	}
	if err := json.Unmarshal(raw, &spec); err != nil {
		t.Fatalf("decode spec: %v", err)
	}
	enum := map[string]bool{}
	for _, prm := range spec.Paths["/api/event"].Get.Parameters {
		if prm.Name != "types" {
			continue
		}
		for _, sub := range prm.Schema.AnyOf {
			for _, ty := range sub.Enum {
				enum[ty] = true
			}
		}
	}
	if len(enum) != 101 {
		t.Fatalf("spec enum parsed %d types, want 101 — fixture changed", len(enum))
	}
	for _, p := range portEventPairs {
		// Composite rows carry alternatives separated by |; every named
		// V2 type (dotted, no spaces — prose and wildcard rows are
		// documentation) must be in the enum.
		v2 := p.v2Event
		if i := strings.Index(v2, " {"); i >= 0 {
			v2 = v2[:i]
		}
		for _, ty := range strings.Split(v2, "|") {
			ty = strings.TrimSpace(ty)
			if ty == "" || !strings.Contains(ty, ".") || strings.ContainsAny(ty, " *") {
				continue // prose rows and wildcard families
			}
			if !enum[ty] {
				t.Errorf("LEG 2: %s: V2 event %q is not in the spec taxonomy — mapping wrong or drifted", p.consumer, ty)
			}
		}
	}

	// Decoder-level state equivalence on representative payloads: the
	// V1 step-usage path (session.next.step.ended) and the V2
	// (session.step.ended) must produce the same session + tokens.
	v1Line := `{"id":"evt1","type":"session.next.step.ended","properties":{"sessionID":"ses_parity","tokens":{"input":42,"output":3,"reasoning":0,"cache":{"read":0,"write":0}}}}`
	v2Line := []byte(`{"id":"evt2","type":"session.step.ended","data":{"sessionID":"ses_parity","assistantMessageID":"msg_a","finish":"stop","tokens":{"input":42,"output":3,"reasoning":0,"cache":{"read":0,"write":0}},"cost":0}}`)
	v1u, ok1, err := wire.ParseStepUsage("session.next.step.ended", v1Line)
	if err != nil || !ok1 {
		t.Fatalf("LEG 2: V1 step usage decode failed: ok=%v err=%v", ok1, err)
	}
	v2u, ok2, err := wire.ParseStepUsageV2("session.step.ended", v2Line)
	if err != nil || !ok2 {
		t.Fatalf("LEG 2: V2 step usage decode failed: ok=%v err=%v", ok2, err)
	}
	if v1u.SessionID != v2u.SessionID || v1u.Tokens.Input != v2u.Tokens.Input || v1u.Tokens.Output != v2u.Tokens.Output {
		t.Errorf("LEG 2 PARITY: step usage diverges: V1 %+v vs V2 %+v", v1u, v2u)
	}

	// Session-level cumulative usage: V1 session.updated vs V2
	// session.usage.updated.
	v1Sess := `{"id":"evt3","type":"session.updated","properties":{"info":{"id":"ses_parity","model":{"id":"m","providerID":"p"},"tokens":{"input":126,"output":12},"cost":0}}}`
	v2Sess := []byte(`{"id":"evt4","type":"session.usage.updated","data":{"sessionID":"ses_parity","cost":0,"tokens":{"input":126,"output":12,"reasoning":0,"cache":{"read":0,"write":0}}}}`)
	v1su, ok1, err := wire.ParseSessionUpdated("session.updated", v1Sess)
	if err != nil || !ok1 {
		t.Fatalf("LEG 2: V1 session usage decode failed: ok=%v err=%v", ok1, err)
	}
	v2su, ok2, err := wire.ParseSessionUsageV2("session.usage.updated", v2Sess)
	if err != nil || !ok2 {
		t.Fatalf("LEG 2: V2 session usage decode failed: ok=%v err=%v", ok2, err)
	}
	if v1su.SessionID != v2su.SessionID || v1su.InputTokens != v2su.InputTokens || v1su.OutputTokens != v2su.OutputTokens {
		t.Errorf("LEG 2 PARITY: session usage diverges: V1 %+v vs V2 %+v", v1su, v2su)
	}

	// Busy/invariant: V1 session.status {busy} ↔ V2 execution.started +
	// the active map's presence.
	v2Exec, ok, err := wire.ParseExecutionV2("session.execution.started", []byte(`{"id":"evt5","type":"session.execution.started","data":{"sessionID":"ses_parity"}}`))
	if err != nil || !ok || v2Exec.Outcome != "started" || v2Exec.SessionID != "ses_parity" {
		t.Fatalf("LEG 2: V2 execution decode failed: %+v ok=%v err=%v", v2Exec, ok, err)
	}
}

// TestDualStack_V1PathUnchanged — LEG 3 (classification layer). The V1
// fixture streams must classify exactly as pre-port: every V1 fixture
// type stays known, the suffix rule still resolves store-suffixed names
// through the V1 map only, and no V1 name leaked into the V2 taxonomy
// (the disjointness invariant lives in the wire package where both maps
// are visible: TestDualStack_TaxonomiesDisjoint in wire_v2_test.go).
func TestDualStack_V1PathUnchanged(t *testing.T) {
	v1Fixtures := []string{
		"testdata/sse_events_1_18_10_live.jsonl",
		"testdata/sse_events_1_18_15_live.jsonl",
		"testdata/sse_events_1_18_35_live.jsonl",
		"testdata/sse_events_1_19_5_live.jsonl",
	}
	seen := map[string]bool{}
	for _, fx := range v1Fixtures {
		raw, err := os.ReadFile(fx)
		if err != nil {
			t.Fatalf("read %s: %v", fx, err)
		}
		for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
			var env struct {
				Type string `json:"type"`
			}
			if err := json.Unmarshal([]byte(line), &env); err != nil || env.Type == "" {
				continue // heartbeats
			}
			seen[env.Type] = true
			if !wire.IsKnownEventType(env.Type) {
				t.Errorf("LEG 3 REGRESSION: V1 fixture type %q no longer classifies as known", env.Type)
			}
		}
	}
	if len(seen) < 10 {
		t.Fatalf("fixture scan found only %d types — scanner broken", len(seen))
	}
	// The store-suffix rule: V1-only, still resolving.
	if !wire.IsKnownEventType("message.part.updated.1") {
		t.Errorf("LEG 3 REGRESSION: the V1 suffix rule stopped resolving message.part.updated.1")
	}
	if wire.IsKnownEventType("session.step.ended.1") {
		t.Errorf("LEG 3: suffix rule must not extend into the V2 set (2.x types are unsuffixed)")
	}
}

// TestPortRouteMapping_ScannerGapScenario pins the LEG 1 failure mode
// the wrong scan paths hid (#2238 review: port-route-scan-paths): a
// bogus V1 route literal dropped into a SCANNED consumer dir must fail
// the leg. The scanner runs against a synthetic consumer dir; the found
// root must survive to the coverage check, a table lacking that root's
// entries must report the GAP, and an unreadable scan dir must error
// loudly (never the silent continue that unsupervised agentd).
func TestPortRouteMapping_ScannerGapScenario(t *testing.T) {
	// A synthetic consumer dir carrying a bogus V1 literal family.
	dir := t.TempDir()
	src := "package consumer\n" +
		"const bogus = \"/question/frm_bogus/reply\"\n" +
		"const root = \"/session\"\n"
	if err := os.WriteFile(filepath.Join(dir, "bogus_consumer.go"), []byte(src), 0o644); err != nil {
		t.Fatalf("write bogus consumer: %v", err)
	}
	roots, err := scanDirV1RouteRoots(dir)
	if err != nil {
		t.Fatalf("scan bogus dir: %v", err)
	}
	if !roots["question"] || !roots["session"] {
		t.Fatalf("scanner missed the bogus V1 literals: found %v", roots)
	}

	// The coverage check: a table copy WITHOUT the question entries must
	// report the GAP for the found question root — this is the exact
	// arm that stays green when the scanner silently skips the dir.
	table := make([]portRoute, 0, len(portRoutes))
	for _, r := range portRoutes {
		if r.v1Path == "/question" || strings.HasPrefix(r.v1Path, "/question/") {
			continue
		}
		table = append(table, r)
	}
	tableRoots := portTableRoots(table)
	if tableRoots["question"] {
		t.Fatal("scenario setup: the question root must be absent from the reduced table")
	}
	gapReported := false
	for root := range roots {
		if !tableRoots[root] {
			gapReported = true
		}
	}
	if !gapReported {
		t.Fatal("a bogus V1 literal in a scanned dir reported NO gap — the unmapped-family guard is broken")
	}

	// The loud-dir guard: an unreadable scan dir must error, not skip.
	if _, err := scanDirV1RouteRoots(filepath.Join(dir, "does-not-exist")); err == nil {
		t.Fatal("scanning a nonexistent dir must fail loudly — the silent continue is how agentd went unsupervised")
	}
}
