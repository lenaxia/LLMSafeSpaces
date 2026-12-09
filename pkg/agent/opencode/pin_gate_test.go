// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package opencode

// pin_gate_test.go — the runtime pin cannot outrun the ported consumer
// surface (the 0.44.34 incident, 2026-12-09).
//
// The incident: the automated bump advanced
// runtimes/opencode/Dockerfile to opencode 2.4.5 while the API-side
// consumers were never ported — the raw session-create in
// api/internal/services/workspace/workspace_service.go POSTed the V1
// route (deleted in 2.x → 405 → `internal_error: session_create_failed
// (opencode returned 405)` on every NEW chat), and the Adapter's V1 GET
// routes answered the 2.x web-app HTML catch-all (every OLD chat read
// as session-gone at the by-ID resolve, the frontend re-created, and
// died on the same 405). The pod-side port (#2234/#2238) was complete;
// the API side was not — and nothing failed, because the port's own
// guard (port_regression_test.go LEG 1) scans only three consumer dirs
// and never saw api/internal/services, and the Adapter constructs its
// clients without the server-generation pin.
//
// This gate closes the CLASS, not the symptom: while the Dockerfile
// pin's major version is 1, the V1 wire is the live platform contract
// and the gate is disarmed. The moment any PR (including the bump
// workflow's) advances the pin to 2.x, the gate ARMS and reproduces the
// incident's exact wire shape against a fake 2.x server: the
// interactive surface (create, by-ID resolve, list, history, sync
// send) must succeed through the Adapter, and no raw V1 opencode URL
// may remain outside the seam packages. Only a real API-side port
// passes. A 2.x bump therefore cannot merge until the platform can
// talk to the binary it pins.
//
// The fake speaks the 2.x wire exactly as the pinned binary does
// (spike-verified, docs/migration/opencode-2.4.5-port-spike.md):
//   - GET /api/info → 200 JSON {"version":"2.4.5"} (the generation
//     discriminator; 1.18.x answers 200 HTML here — never a probe off
//     the status code);
//   - V1 POST routes → 405 (the route group is deleted, not
//     deprecated);
//   - V1 GET routes → 200 text/html (the SPA catch-all trap).

// The gate's arm predicate is the pin value in the Dockerfile. While
// that pin is 1.x the gate is DISARMED (PR #2256's design — the V1
// wire is the live platform contract). To exercise the 2.x arms
// BEFORE the pin advances (the port lane's story sequencing — the
// Adapter-arms story must prove its arms green, the pin re-advance is
// the FINAL story's move), the behavioral test also arms under
// OPENCODE_PIN_GATE_FAKE_2X=1: the five arms run against the fake 2.x
// server exactly as they will under the advanced pin — the Adapter
// resolves through the same generation probe (GET /api/info, one
// bounded body read per resolution, generation.go), so the fake-2.x
// run drives the REAL dispatch. The fake mode never changes the
// merge-time predicate: a 2.x bump still cannot merge until the
// Dockerfile pin itself arms the gate for everyone. Since the
// raw-create seam story landed (the service's raw V1 create moved
// behind the Adapter), the STRUCTURAL arm drills under fake-2.x too —
// the scan that flagged api/internal/services is exercised early,
// and its green-at-fake-2x is the lane's seam proof.

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/pkg/session"
)

// dockerfilePinRel is the runtime pin's home, relative to this
// package's test working directory (repo root is three levels up —
// the same convention as port_regression_test.go's scan paths).
const dockerfilePinRel = "../../../runtimes/opencode/Dockerfile"

var dockerfilePinRe = regexp.MustCompile(`(?m)^ARG OPENCODE_VERSION=([0-9]+)\.[0-9]+\.[0-9]+`)

// pinnedOpencodeMajor reads the Dockerfile's OPENCODE_VERSION pin and
// returns its major version. A missing or unparseable pin is fatal:
// the pin is the contract this gate enforces, and a silent skip here
// would disarm it exactly when it is needed.
func pinnedOpencodeMajor(t *testing.T) int {
	t.Helper()
	raw, err := os.ReadFile(dockerfilePinRel)
	if err != nil {
		t.Fatalf("read runtime pin %s: %v — the pin file must exist and be readable; an unreadable pin silently disarms the 2.x gate", dockerfilePinRel, err)
	}
	m := dockerfilePinRe.FindSubmatch(raw)
	if m == nil {
		t.Fatalf("parse runtime pin: no ARG OPENCODE_VERSION=<major.minor.patch> line in %s", dockerfilePinRel)
	}
	major, err := strconv.Atoi(string(m[1]))
	if err != nil {
		t.Fatalf("parse runtime pin major %q: %v", m[1], err)
	}
	return major
}

// pinGateFake2xEnv is the fake-2.x mode switch (see the file doc):
// OPENCODE_PIN_GATE_FAKE_2X=1 arms the five behavioral arms against
// the fake 2.x server while the Dockerfile pin is still 1.x — the
// lane's story-2 exercise. The pin value stays the authoritative
// merge-time predicate; this is a local, opt-in drill of the exact
// same arms.
const pinGateFake2xEnv = "OPENCODE_PIN_GATE_FAKE_2X"

// pinGateFake2x reports whether the gate is being drilled in fake-2.x
// mode (the env var above, truthy values "1"/"true"/"yes").
func pinGateFake2x() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv(pinGateFake2xEnv))) {
	case "1", "true", "yes":
		return true
	}
	return false
}

// fake2xServer is a minimal opencode 2.x HttpApi: the /api/* routes the
// interactive surface needs, the generation discriminator on
// /api/info, and the deleted-V1-group behavior (POST → 405, GET → the
// HTML catch-all) that produced the incident.
type fake2xServer struct {
	*httptest.Server
	requests []string
}

const gateSessionID = "ses_gate"

func newFake2xServer(t *testing.T) *fake2xServer {
	t.Helper()
	f := &fake2xServer{}
	serveJSON := func(w http.ResponseWriter, status int, body string) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, pw, _ := r.BasicAuth()
		if pw != testPassword {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		f.requests = append(f.requests, r.Method+" "+r.URL.Path)
		p := r.URL.Path
		switch {
		case p == "/api/info" && r.Method == http.MethodGet:
			serveJSON(w, http.StatusOK, `{"version":"2.4.5","pid":421}`)
		case p == "/api/mcp" && r.Method == http.MethodGet:
			// The MCP-status route the create path's #1312 wait polls
			// (the wait moved from the service's raw create onto the
			// seam): all-connected, so the wait settles in one poll.
			serveJSON(w, http.StatusOK, `{"location":{"directory":"/ws"},"data":[{"name":"llmsafespaces","status":{"status":"connected"}}]}`)
		case p == "/api/session" && r.Method == http.MethodPost:
			serveJSON(w, http.StatusOK, `{"data":{"id":"`+gateSessionID+`","title":"","time":{"created":1700000000,"updated":1700000000}}}`)
		case p == "/api/session" && r.Method == http.MethodGet:
			serveJSON(w, http.StatusOK, `{"data":[{"id":"`+gateSessionID+`","title":"gate","time":{"created":1700000000,"updated":1700000000}}],"cursor":{"next":null}}`)
		case p == "/api/session/"+gateSessionID && r.Method == http.MethodGet:
			serveJSON(w, http.StatusOK, `{"data":{"id":"`+gateSessionID+`","title":"gate","time":{"created":1700000000,"updated":1700000000}}}`)
		case p == "/api/session/"+gateSessionID+"/message" && r.Method == http.MethodGet:
			// Newest-first, the 2.x typed-union store: the terminal
			// assistant exchange above the user anchor row.
			serveJSON(w, http.StatusOK, `{"data":[`+
				`{"id":"msg_a","type":"assistant","time":{"created":2,"completed":3},"content":[{"type":"text","id":"pt_1","text":"Hi"}],"finish":"stop"},`+
				`{"id":"msg_u","type":"user","time":{"created":1},"text":"hello"}`+
				`],"cursor":{"next":null}}`)
		case p == "/api/session/"+gateSessionID+"/prompt" && r.Method == http.MethodPost:
			// The inbox admission response: the id anchors the turn.
			serveJSON(w, http.StatusOK, `{"data":{"admittedSeq":1,"id":"msg_u","sessionID":"`+gateSessionID+`"}}`)
		case strings.HasPrefix(p, "/api/"):
			serveJSON(w, http.StatusNotFound, `{"name":"NotFoundError"}`)
		default:
			// The deleted V1 route group. POSTs answered 405 (the live
			// incident: session_create_failed "opencode returned 405");
			// every other verb fell through to the web-app HTML
			// catch-all — 200 text/html, the silent trap that made old
			// sessions read as gone.
			if r.Method == http.MethodPost {
				w.WriteHeader(http.StatusMethodNotAllowed)
				return
			}
			w.Header().Set("Content-Type", "text/html")
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, "<!doctype html><html><body>opencode</body></html>")
		}
	}))
	t.Cleanup(f.Close)
	return f
}

// TestRuntimePinCannotOutrunAPIConsumers — the behavioral arm. See the
// file doc. Born-red on the 0.44.34 tree (pin 2.4.5, Adapter V1-only):
// every arm below failed exactly as production did. Drills in
// fake-2.x mode under OPENCODE_PIN_GATE_FAKE_2X=1 (pin 1.x): the arms
// are the same five, the server is the same fake, the Adapter's
// dispatch is the same real resolve probe.
func TestRuntimePinCannotOutrunAPIConsumers(t *testing.T) {
	if pinnedOpencodeMajor(t) < 2 && !pinGateFake2x() {
		t.Log("opencode runtime pin is 1.x — the V1 wire is the live platform contract; the 2.x consumer gate is disarmed")
		return
	}
	if pinnedOpencodeMajor(t) < 2 {
		t.Log("fake-2.x mode: drilling the five 2.x arms against the fake 2.x server while the Dockerfile pin is 1.x (the port lane's story-2 exercise); the pin value stays the merge-time predicate")
	}

	srv := newFake2xServer(t)
	a := newTestAdapter(t, srv.Server)
	ctx := context.Background()

	// requireV2Route asserts one verb's request slice dialed the 2.x
	// route and never the V1 route — the wire-level half of each arm.
	// The generation probe (GET /api/info) is resolution traffic and
	// rides along; the V1 route would be the incident's own shape.
	requireV2Route := func(t *testing.T, v2, v1 string) {
		t.Helper()
		require.Contains(t, srv.requests, v2, "the verb must ride its V2 arm (%s)", v2)
		require.NotContains(t, srv.requests, v1, "the verb dialed the V1 route %s — the route group deleted in 2.x (POST 405s, GETs hit the HTML catch-all), the 0.44.34 incident shape", v1)
	}

	// Arm 1 — the reported incident: NEW chats. The raw 405 (or the
	// Adapter's V1 POST) is the exact `session_create_failed (opencode
	// returned 405)` users saw on 0.44.34.
	t.Run("CreateSession", func(t *testing.T) {
		s, err := a.CreateSession(ctx, "u-1", "ws-gate", "")
		require.NoError(t, err,
			"0.44.34 incident shape: session create against a 2.x server hit the deleted V1 route (internal_error: session_create_failed, opencode returned 405)")
		require.NotNil(t, s)
		require.NotEmpty(t, s.ID)
		requireV2Route(t, "POST /api/session", "POST /session")
	})

	// Arm 2 — OLD chats: the by-ID resolve. On 0.44.34 the V1 GET
	// answered the HTML catch-all, the resolve errored, the frontend
	// read the session as gone and re-created — dying on Arm 1's 405.
	t.Run("GetSession", func(t *testing.T) {
		s, err := a.GetSession(ctx, "u-1", "ws-gate", gateSessionID)
		require.NoError(t, err,
			"the by-ID resolve must not read the HTML catch-all as a failure (the old-chat half of the incident)")
		require.NotNil(t, s)
		require.Equal(t, gateSessionID, s.ID)
		requireV2Route(t, "GET /api/session/"+gateSessionID, "GET /session/"+gateSessionID)
	})

	t.Run("ListSessions", func(t *testing.T) {
		list, err := a.ListSessions(ctx, "u-1", "ws-gate")
		require.NoError(t, err, "the sidebar list must not parse the HTML catch-all")
		require.NotEmpty(t, list)
		requireV2Route(t, "GET /api/session", "GET /session")
	})

	t.Run("GetHistoryPage", func(t *testing.T) {
		msgs, err := a.GetHistoryPage(ctx, "u-1", "ws-gate", gateSessionID, 50)
		require.NoError(t, err, "history must read the 2.x message store")
		require.NotEmpty(t, msgs)
		requireV2Route(t, "GET /api/session/"+gateSessionID+"/message", "GET /session/"+gateSessionID+"/message")
	})

	t.Run("Send", func(t *testing.T) {
		msg, err := a.Send(ctx, "u-1", "ws-gate", gateSessionID, "hello", session.SendOpts{})
		require.NoError(t, err, "synchronous send must not hit the deleted V1 message route")
		require.NotNil(t, msg)
		requireV2Route(t, "POST /api/session/"+gateSessionID+"/prompt", "POST /session/"+gateSessionID+"/message")
	})
}

// quotedURLRe matches any quoted http(s):// string literal. The path
// extraction happens in Go (split at the first "/" after the scheme
// host), which handles the Sprintf-embedded form the port's LEG 1
// root scanner could not see: the raw service path builds its URL as
// "http://%s:%d/session", so a literal-prefixed-with-"/" scan walks
// past it. Quoted-URL matching is collision-free against the API's own
// gin routes (platform paths are registered bare, not as URLs).
var quotedURLRe = regexp.MustCompile(`"https?://[^"]+"`)

// v1WireRootsExt is v1RouteRoots (port_regression_test.go) plus the
// routes the LEG 1 inventory missed because its scan never covered
// api/internal/services: /mcp (the workspace service's MCP-wait poll —
// moved to /api/mcp in 2.x).
var v1WireRootsExt = func() map[string]bool {
	m := map[string]bool{}
	for k, v := range v1RouteRoots {
		m[k] = v
	}
	m["mcp"] = true
	return m
}()

// seamDirs are the packages allowed to know opencode's wire: the seam
// itself (bilingual by design — it carries the V1 arms for 1.x pins)
// and the pod-side agentd consumer (dual-stack, generation-pinned by
// the supervisor's binary verification, pinned by its own suites).
var seamDirs = map[string]bool{
	"pkg/agent/opencode":   true,
	"cmd/workspace-agentd": true,
}

// TestRuntimePinCannotOutrunRawServiceWire — the structural arm: at a
// 2.x pin, no raw opencode V1 URL may be built outside the seam
// packages. The 0.44.34 literal
// api/internal/services/workspace/workspace_service.go
// "http://%s:%d/session" is the canonical hit.
//
// The predicate is the Dockerfile pin (the merge-time verdict), and
// — since the raw-create seam story landed the service's create
// behind the Adapter — ALSO the fake-2x drill
// (OPENCODE_PIN_GATE_FAKE_2X=1): the scan that reproduced the
// incident's blind spot (the port's LEG 1 literal scan never covered
// api/internal/services; this walk covers the WHOLE tree, the seam
// packages excepted) is exercised before the pin advances. Born-red
// on the pre-seam tree: the drill flags exactly workspace_service.go's
// raw POST /session and the /mcp MCP-wait poll; green once both moved
// behind the seam. The pin advance (the final story) arms it for the
// merge.
func TestRuntimePinCannotOutrunRawServiceWire(t *testing.T) {
	if pinnedOpencodeMajor(t) < 2 && !pinGateFake2x() {
		t.Log("opencode runtime pin is 1.x — raw V1 pod URLs are the live wire; the structural gate is disarmed")
		return
	}
	if pinnedOpencodeMajor(t) < 2 {
		t.Log("fake-2.x mode: drilling the structural scan (no raw V1 pod URL outside the seam) while the Dockerfile pin is 1.x; the pin value stays the merge-time predicate")
	}
	root := filepath.Clean("../../..")
	err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, rerr := filepath.Rel(root, path)
		if rerr != nil {
			return rerr
		}
		if d.IsDir() {
			if rel == "." {
				return nil
			}
			// Skip the seam packages (bilingual by design) and trees
			// that cannot carry Go wire literals.
			if seamDirs[rel] || strings.HasPrefix(rel, ".") || rel == "node_modules" || rel == "dist" {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(rel, ".go") || strings.HasSuffix(rel, "_test.go") {
			return nil
		}
		raw, rerr := os.ReadFile(path)
		if rerr != nil {
			return rerr
		}
		for i, line := range strings.Split(string(raw), "\n") {
			for _, m := range quotedURLRe.FindAllString(line, -1) {
				lit := strings.Trim(m, `"`)
				rest := strings.TrimPrefix(strings.TrimPrefix(lit, "http://"), "https://")
				slash := strings.Index(rest, "/")
				if slash < 0 {
					continue
				}
				// Only pod-dial targets count: an IP, localhost, or a
				// Sprintf placeholder. A fixed external hostname
				// (e.g. an SDK canary's https://mcp.example.com/mcp)
				// is not an opencode wire call.
				host := rest[:slash]
				if c := strings.LastIndex(host, ":"); c >= 0 {
					host = host[:c]
				}
				if !isPodDialHost(host) {
					continue
				}
				firstSeg := rest[slash+1:]
				if j := strings.IndexAny(firstSeg, "/?"); j >= 0 {
					firstSeg = firstSeg[:j]
				}
				if v1WireRootsExt[firstSeg] {
					t.Errorf("raw opencode V1 wire outside the seam: %s:%d builds %q — at a 2.x runtime pin every opencode URL must come from pkg/agent/opencode (0.44.34 incident class)", rel, i+1, m)
				}
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("structural scan: %v — the scan must run; a silent skip disarms the gate", err)
	}
}

// isPodDialHost reports whether a URL host is an agent-pod dial target
// (IP literal, localhost, or a Sprintf placeholder) rather than a
// fixed external hostname.
func isPodDialHost(host string) bool {
	host = strings.Trim(host, "[]")
	if host == "" || host == "localhost" || strings.ContainsAny(host, "%") {
		return true
	}
	return net.ParseIP(host) != nil
}
