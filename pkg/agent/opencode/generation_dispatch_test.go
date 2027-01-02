// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package opencode

// generation_dispatch_test.go — the resolve seam's generation-gate
// pins. The seam under test is resolveWorkspaceClient itself — every
// client resolution flows through it (WorkspaceClient.resolve,
// agent_client.go; Adapter.resolve, adapter.go) — so these pins drive
// the free function directly against the dual-dialect fixture
// (v245TestServer, client_245_test.go: gen2x=true answers the
// live-observed 2.x JSON /api/info; gen2x=false answers the
// live-observed 1.18.x HTML catch-all — the silent-200 trap).
//
// The gate contract under pin (opencode 1.x support was removed):
//
//   - a 2.x pod (JSON {"version":…} on /api/info) resolves a client
//     built exactly as NewClient builds it — the probe never mutates it;
//   - a 1.x pod (HTML shell on /api/info, a non-200 answer, a
//     versionless body) is REFUSED with ErrUnsupportedGeneration;
//   - an UNREADABLE generation (the transport refuses — no HTTP
//     answer at all) REFUSES loudly: an error naming the workspace and
//     the probe, never a guessed dialect (fail-closed);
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

// TestResolveWorkspaceClient_GatesOnGeneration — THE gate pin. One
// fixture, two dialects: a 2.x pod resolves a client whose calls land
// on the /api/* route surface (observable on the wire through
// GetSessionStatuses → the presence map GET /api/session/active); a
// 1.x pod is refused with ErrUnsupportedGeneration and no client.
func TestResolveWorkspaceClient_GatesOnGeneration(t *testing.T) {
	t.Run("1x pod is refused", func(t *testing.T) {
		f := newGenDispatchFixture(t, false)
		c, err := resolveAgainstFixture(t, f, nil, nil)
		require.Error(t, err, "the HTML-shell pod (1.18.35's live /api/info answer) must be refused")
		assert.Nil(t, c)
		assert.ErrorIs(t, err, ErrUnsupportedGeneration)
		assert.Contains(t, err.Error(), "ws-gen", "the refusal names the workspace")
		assert.Equal(t, "/api/info", f.ts.lastPath, "the refusal costs only the probe — no V1 route is ever dialed")
	})

	t.Run("2x pod resolves the V2 route surface", func(t *testing.T) {
		f := newGenDispatchFixture(t, true)
		f.ts.handlers["GET /api/session/active"] = func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"data":{"ses_v2":{"type":"running"}}}`))
		}
		c, err := resolveAgainstFixture(t, f, nil, nil)
		require.NoError(t, err)
		statuses, err := c.GetSessionStatuses(context.Background())
		require.NoError(t, err)
		assert.Equal(t, map[string]string{"ses_v2": "running"}, statuses)
		assert.Equal(t, "/api/session/active", f.ts.lastPath,
			"a 2.x pod's calls must land on the /api/* route surface")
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
			writeV2Info(w)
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

// TestResolveWorkspaceClient_2xResolvesThePlainConstruction — against
// a 2.x pod the resolved client is deep-equal to the plain
// construction (NewClient + the shared http client), field for field.
// The probe must not mutate the client — no pin, no cache priming,
// nothing.
func TestResolveWorkspaceClient_2xResolvesThePlainConstruction(t *testing.T) {
	f := newGenDispatchFixture(t, true)
	hc := newTunedHTTPClient()
	lg := zap.NewNop()

	c, err := resolveAgainstFixture(t, f, hc, lg)
	require.NoError(t, err)

	want := NewClient(fmt.Sprintf("http://%s:%d", f.host, f.port), "pw", lg, WithHTTPClient(hc))
	if !reflect.DeepEqual(c, want) {
		t.Fatalf("2.x resolution must equal the plain construction:\n got %+v\nwant %+v", c, want)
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

// TestResolveWorkspaceClient_Non2xAnswerIsRefused — a real HTTP
// answer that is not the 2.x info route (a 404, a versionless JSON
// body) is the 1.x line, DEFINITIVELY: refused with
// ErrUnsupportedGeneration (never an unreadable-generation error, never
// a 2.x guess).
func TestResolveWorkspaceClient_Non2xAnswerIsRefused(t *testing.T) {
	for name, h := range map[string]http.HandlerFunc{
		"404": func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusNotFound)
		},
		"versionless JSON": func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"name":"opencode"}`))
		},
	} {
		t.Run(name, func(t *testing.T) {
			srv := httptest.NewServer(h)
			t.Cleanup(srv.Close)
			host, port := hostPortOf(t, srv.URL)

			pw := func(_ context.Context, _ string) (string, error) { return "pw", nil }
			ip := &stubIPResolver{ip: host}
			c, err := resolveWorkspaceClient(context.Background(), ip, pw, port, nil, nil, "u-gen", "ws-404")
			require.Error(t, err)
			assert.Nil(t, c)
			assert.ErrorIs(t, err, ErrUnsupportedGeneration, "a non-2.x answer is the refused 1.x line, not an unreadable generation")
		})
	}
}
