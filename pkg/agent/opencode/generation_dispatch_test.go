// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package opencode

// generation_dispatch_test.go — the resolve seam's generation-dispatch
// pins (the opencode 2.x port lane, #2255's forward inventory: "needs
// the generation pin wired into resolveWorkspaceClient"). The seam
// under test is resolveWorkspaceClient itself — every client
// resolution flows through it (WorkspaceClient.resolve,
// agent_client.go:135; Adapter.resolve, adapter.go:146) — so these
// pins drive the free function directly against the port's dual
// dialect fixture (v245TestServer, client_245_test.go: gen2x=true
// answers the live-observed 2.x JSON /api/info; gen2x=false answers
// the live-observed 1.18.x HTML catch-all — the silent-200 trap).
//
// The dispatch contract under pin:
//
//   - a 1.x pod (HTML shell on /api/info) resolves the V1 client
//     BYTE-IDENTICALLY to the pre-port construction — the 1.18.35
//     rollback state keeps working untouched (LEG 3);
//   - a 2.x pod (JSON {"version":…} on /api/info) resolves the V2
//     route surface — the dual-stack arms (already on main from the
//     port) take the /api/* routes;
//   - an UNREADABLE generation (the transport refuses — no HTTP
//     answer at all) REFUSES loudly: an error naming the workspace and
//     the probe, never a guessed dialect (fail-closed);
//   - a non-200 HTTP answer is the 1.x line, definitively — the port's
//     own discipline (probeServerGeneration, sessionstate_wiring.go:
//     "any other HTTP answer ⇒ the 1.x line, definitively"; the
//     fakes' 404-on-unknown shape is exactly this class);
//   - the probe is the ONE bounded /api/info read per resolution — no
//     battery, and a hanging info route cannot hang the resolve.

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
)

// genDispatchFixture wires the port's dual-dialect fake into the
// resolve seam's inputs: a PodIPResolver + PasswordResolver pointing
// at the fixture's host:port, so resolveWorkspaceClient dials the fake
// exactly as it would dial a workspace pod.
type genDispatchFixture struct {
	ts   *v245TestServer
	host string
	port int
}

func newGenDispatchFixture(t *testing.T, gen2x bool) *genDispatchFixture {
	t.Helper()
	ts := new245TestServer(t, "pw", gen2x)
	host, port := hostPortOf(t, ts.server.URL)
	return &genDispatchFixture{ts: ts, host: host, port: port}
}

// hostPortOf splits an httptest server URL into host and port (the
// newTestAdapter convention, adapter_test.go).
func hostPortOf(t *testing.T, srvURL string) (string, int) {
	t.Helper()
	hostPort := srvURL[len("http://"):]
	parts := strings.SplitN(hostPort, ":", 2)
	port, err := strconv.Atoi(parts[1])
	require.NoError(t, err)
	return parts[0], port
}

// resolveAgainstFixture drives the seam under test against the fixture.
func resolveAgainstFixture(t *testing.T, f *genDispatchFixture, hc *http.Client, lg *zap.Logger) (*Client, error) {
	t.Helper()
	pw := func(_ context.Context, _ string) (string, error) { return "pw", nil }
	ip := &stubIPResolver{ip: f.host}
	return resolveWorkspaceClient(context.Background(), ip, pw, f.port, hc, lg, "u-gen", "ws-gen")
}

// TestResolveWorkspaceClient_DispatchesByGeneration — THE dispatch pin
// (born-red: the 2.x arm fails on the pre-change tree, where the seam
// returns the V1 shape unconditionally). One fixture, two dialects:
// the probe's verdict must select the route surface the resolved
// client speaks — observable on the wire through a dual-stack seam
// method (GetSessionStatuses: V1 GET /session/status vs the 2.x
// presence map GET /api/session/active).
func TestResolveWorkspaceClient_DispatchesByGeneration(t *testing.T) {
	t.Run("1x pod keeps the V1 route surface", func(t *testing.T) {
		f := newGenDispatchFixture(t, false)
		f.ts.handlers["GET /session/status"] = func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"ses_v1":{"type":"idle"}}`))
		}
		c, err := resolveAgainstFixture(t, f, nil, nil)
		require.NoError(t, err, "the HTML-shell pod (1.18.35's live /api/info answer) must resolve")
		require.False(t, c.isV2Server(context.Background()),
			"the HTML catch-all is the 1.x verdict — the client must take V1 arms")
		statuses, err := c.GetSessionStatuses(context.Background())
		require.NoError(t, err)
		assert.Equal(t, map[string]string{"ses_v1": "idle"}, statuses)
		assert.Equal(t, "/session/status", f.ts.lastPath,
			"a 1.x pod's calls must keep the V1 routes (LEG 3 — the rollback state untouched)")
	})

	t.Run("2x pod resolves the V2 route surface", func(t *testing.T) {
		f := newGenDispatchFixture(t, true)
		f.ts.handlers["GET /api/session/active"] = func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"data":{"ses_v2":{"type":"running"}}}`))
		}
		c, err := resolveAgainstFixture(t, f, nil, nil)
		require.NoError(t, err)
		require.True(t, c.isV2Server(context.Background()),
			"the JSON {\"version\":…} body is the 2.x verdict — the client must take the V2 arms")
		statuses, err := c.GetSessionStatuses(context.Background())
		require.NoError(t, err)
		assert.Equal(t, map[string]string{"ses_v2": "running"}, statuses)
		assert.Equal(t, "/api/session/active", f.ts.lastPath,
			"a 2.x pod's calls must land on the /api/* route surface (the port's dual-stack arms)")
	})
}

// TestResolveWorkspaceClient_ProbeIsTheOneInfoRead — the resolve's
// only extra wire traffic is exactly ONE GET /api/info (the port's
// "ONE /api/info read feeds every construction" discipline, #2238):
// no probe battery, no double read.
func TestResolveWorkspaceClient_ProbeIsTheOneInfoRead(t *testing.T) {
	var infoReads atomic.Int32
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/info" {
			infoReads.Add(1)
			w.Header().Set("Content-Type", "text/html")
			_, _ = w.Write([]byte("<!doctype html><html><title>OpenCode</title></html>"))
			return
		}
		w.WriteHeader(http.StatusNotFound)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	host, port := hostPortOf(t, srv.URL)

	pw := func(_ context.Context, _ string) (string, error) { return "pw", nil }
	ip := &stubIPResolver{ip: host}
	_, err := resolveWorkspaceClient(context.Background(), ip, pw, port, nil, nil, "u-gen", "ws-gen")
	require.NoError(t, err)
	assert.Equal(t, int32(1), infoReads.Load(), "exactly ONE /api/info read per resolution")
}

// TestResolveWorkspaceClient_1xResolvesByteIdenticalToToday — the
// rollback-state pin: against a 1.x pod the resolved client is
// deep-equal to the pre-port construction (NewClient + the shared
// http client), field for field. The probe must not mutate the client
// on the 1.x verdict — no pin, no cache priming, nothing.
func TestResolveWorkspaceClient_1xResolvesByteIdenticalToToday(t *testing.T) {
	f := newGenDispatchFixture(t, false)
	hc := newTunedHTTPClient()
	lg := zap.NewNop()

	c, err := resolveAgainstFixture(t, f, hc, lg)
	require.NoError(t, err)

	want := NewClient(fmt.Sprintf("http://%s:%d", f.host, f.port), "pw", lg, WithHTTPClient(hc))
	if !reflect.DeepEqual(c, want) {
		t.Fatalf("1.x resolution must be byte-identical to the pre-port construction:\n got %+v\nwant %+v", c, want)
	}
}

// TestResolveWorkspaceClient_FailClosedOnUnreadableGeneration — the
// fail-closed pin: a pod whose runtime cannot be read at all (the
// transport refuses — connection refused, the down-pod class) REFUSES
// the resolution loudly: an error naming the workspace and the
// generation probe, and NO client. Never a guessed dialect.
func TestResolveWorkspaceClient_FailClosedOnUnreadableGeneration(t *testing.T) {
	// A port that nothing listens on: the dial itself refuses.
	l, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	port := l.Addr().(*net.TCPAddr).Port
	require.NoError(t, l.Close())

	pw := func(_ context.Context, _ string) (string, error) { return "pw", nil }
	ip := &stubIPResolver{ip: "127.0.0.1"}
	c, err := resolveWorkspaceClient(context.Background(), ip, pw, port, nil, nil, "u-gen", "ws-dead")
	require.Error(t, err, "an unreadable generation must refuse, never guess")
	assert.Nil(t, c)
	assert.Contains(t, err.Error(), "ws-dead", "the refusal names the workspace")
	assert.Contains(t, err.Error(), "generation", "the refusal names the verdict it could not read")
	assert.Contains(t, err.Error(), "/api/info", "the refusal names the probe route")
}

// TestResolveWorkspaceClient_HangingProbeRefusesWithinBound — the
// probe is bounded: an /api/info that never answers cannot hang the
// resolve past the probe's ceiling (the caller's context here has NO
// deadline — the bound is the probe's own).
func TestResolveWorkspaceClient_HangingProbeRefusesWithinBound(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/info" {
			<-r.Context().Done() // never answers
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	t.Cleanup(srv.Close)
	host, port := hostPortOf(t, srv.URL)

	pw := func(_ context.Context, _ string) (string, error) { return "pw", nil }
	ip := &stubIPResolver{ip: host}
	start := time.Now()
	c, err := resolveWorkspaceClient(context.Background(), ip, pw, port, nil, nil, "u-gen", "ws-hang")
	elapsed := time.Since(start)
	require.Error(t, err, "a hanging info route is an unreadable generation — refuse")
	assert.Nil(t, c)
	assert.Less(t, elapsed, 10*time.Second,
		"the probe's own ceiling bounds the resolve even under a caller context with no deadline (took %v)", elapsed)
}

// TestResolveWorkspaceClient_Non200IsDefinitive1x — the port's own
// discipline, held here as a pin: a real HTTP answer that is not the
// 2.x info route is the 1.x line, DEFINITIVELY (never a refusal, never
// a 2.x guess). The fakes' 404-on-unknown-path shape — the standard
// fixture convention across the seam's suites — is exactly this
// class, which is why the pre-existing suites resolve V1 against it.
func TestResolveWorkspaceClient_Non200IsDefinitive1x(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound) // an answer, not the 2.x info route
	}))
	t.Cleanup(srv.Close)
	host, port := hostPortOf(t, srv.URL)

	pw := func(_ context.Context, _ string) (string, error) { return "pw", nil }
	ip := &stubIPResolver{ip: host}
	c, err := resolveWorkspaceClient(context.Background(), ip, pw, port, nil, nil, "u-gen", "ws-404")
	require.NoError(t, err, "a 404 answer is the definitive 1.x line, not a refusal")
	require.False(t, c.isV2Server(context.Background()))
}
