// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package pi

// podtransport_password_memo_test.go — the wsstate-password N+1 pins
// (the b7e9c337 release-blocking cascade, 2026-12-19): the session-state
// reconcile's phantom-busy heal enumerates the pod's sessions through
// the pi adapter's file walk (adapter.ListSessions → ListSessionFiles
// once + OpenSessionFile per session), and EVERY per-session transport
// call re-resolved the workspace password (PodTransport.resolve → the
// wired password resolver → wsstate GetCachedPassword → Redis, with the
// K8s Secret GET as the fail-through). A 789-session walk therefore
// fired 789 Redis GETs under the walk's shared deadline: under load the
// GETs deadline-exceeded, every failure fell through to a K8s Secret
// GET, the client-go rate limiter saturated, rows skipped, and the
// phantom-busy heal lost rows — the UI pinned every session busy.
//
// The pins below hold the walk-level discipline the fix implements:
//
//   - ONE password resolution per walk regardless of session count
//     (born-red: the un-fixed transport resolves per call);
//   - a failed resolution surfaces ONCE per walk (the walk aborts at
//     the enumeration step — never a per-session retry storm).

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// countingPwResolver is the born-red instrument: a password resolver
// that counts every consultation. The walk pin asserts the count, not
// the wire — the resolver identity is the observable seam.
type countingPwResolver struct {
	calls atomic.Int64
	pw    string
	err   error
}

func (c *countingPwResolver) resolve(_ context.Context, _ string) (string, error) {
	c.calls.Add(1)
	if c.err != nil {
		return "", c.err
	}
	return c.pw, nil
}

// memoWalkBridge serves the bridge surface for an N-session walk: the
// enumeration route lists N sessions, each file route streams a minimal
// valid session file (a session header + one entry — enough for the
// scan to fold a titled row).
func memoWalkBridge(t *testing.T, n int) (*PodTransport, *countingPwResolver, *atomic.Int64) {
	t.Helper()
	var fileHits atomic.Int64
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/pi/sessions", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"sessions":[`)
		for i := 0; i < n; i++ {
			if i > 0 {
				fmt.Fprint(w, ",")
			}
			fmt.Fprintf(w, `{"id":"sess-%04d","name":"sess-%04d.jsonl","modifiedAt":"2026-12-19T00:00:00Z","sizeBytes":64}`, i, i)
		}
		fmt.Fprint(w, `]}`)
	})
	mux.HandleFunc("/v1/pi/sessions/", func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/file") {
			http.NotFound(w, r)
			return
		}
		fileHits.Add(1)
		w.Header().Set("Content-Type", "application/octet-stream")
		fmt.Fprintf(w, `{"type":"session","id":%q,"timestamp":"2026-12-19T00:00:00Z"}`+"\n", sessionIDFromPath(r.URL.Path))
		fmt.Fprintf(w, `{"type":"message","id":"e-1","role":"user"}`+"\n")
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	tr := NewPodTransport(nil, staticPodResolver{ip: "127.0.0.1"}, nil)
	cr := &countingPwResolver{pw: "test-bridge-password"}
	tr.pw = cr.resolve
	var port int
	_, err := fmt.Sscanf(srv.URL[strings.LastIndex(srv.URL, ":")+1:], "%d", &port)
	require.NoError(t, err)
	tr.port = port
	return tr, cr, &fileHits
}

// sessionIDFromPath strips the /v1/pi/sessions/{id}/file framing.
func sessionIDFromPath(p string) string {
	p = strings.TrimPrefix(p, "/v1/pi/sessions/")
	return strings.TrimSuffix(p, "/file")
}

// --- the round-1 review pins: eviction + the invalidation hook -------------

// TestPwMemo_ExpiredEntryEvicted pins the eviction discipline (the
// pwmemo-no-eviction review finding): expired entries — and their
// credential bytes — leave process memory at expiry, via the get-path
// evict-on-sight AND the put-path opportunistic sweep; the map never
// grows without bound with workspace churn.
func TestPwMemo_ExpiredEntryEvicted(t *testing.T) {
	m := newPwMemo()
	m.ttl = 10 * time.Millisecond
	m.put("ws-a", "pw-a")
	m.put("ws-b", "pw-b")
	require.Len(t, m.byWS, 2)

	// get-path: an expired entry is evicted on sight.
	time.Sleep(20 * time.Millisecond)
	_, ok := m.get("ws-a")
	require.False(t, ok, "expired entry answers a miss")
	require.Len(t, m.byWS, 1, "the expired entry was evicted from the map, not left to rot")

	// put-path: the sweep evicts the OTHER expired entry too.
	m.put("ws-c", "pw-c")
	require.Len(t, m.byWS, 1, "the opportunistic sweep dropped ws-b's expired bytes")
	require.Contains(t, m.byWS, "ws-c")
}

// basicAuthPassword decodes a captured "Basic ..." header value into
// its password part (§D1-safe: compared in memory, never printed).
func basicAuthPassword(t *testing.T, header string) string {
	t.Helper()
	raw, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(header, "Basic "))
	require.NoError(t, err)
	_, pw, _ := strings.Cut(string(raw), ":")
	return pw
}

// TestPodTransport_PasswordMemo_InvalidateSurfacesRotation pins the
// rotation hook end-to-end (the pwmemo-invalidation-bypass review
// finding): a memoized OLD credential, once invalidated, is gone — the
// next resolution consults the resolver and the WIRE carries the
// rotated credential (the bridge sees the new basic-auth password).
func TestPodTransport_PasswordMemo_InvalidateSurfacesRotation(t *testing.T) {
	var gotAuth atomic.Value // the bridge-captured basic-auth credential
	var fileHits atomic.Int64
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/pi/sessions", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"sessions":[{"id":"sess-1","name":"sess-1.jsonl","sizeBytes":8}]}`)
	})
	mux.HandleFunc("/v1/pi/sessions/", func(w http.ResponseWriter, r *http.Request) {
		fileHits.Add(1)
		gotAuth.Store(r.Header.Get("Authorization"))
		fmt.Fprint(w, `{"type":"session","id":"sess-1","timestamp":"2026-12-19T00:00:00Z"}`+"\n")
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	calls := &atomic.Int64{}
	current := &atomic.Value{}
	current.Store("pre-rotation-password")
	tr := NewPodTransport(func(context.Context, string) (string, error) {
		calls.Add(1)
		return current.Load().(string), nil
	}, staticPodResolver{ip: "127.0.0.1"}, nil)
	var port int
	_, err := fmt.Sscanf(srv.URL[strings.LastIndex(srv.URL, ":")+1:], "%d", &port)
	require.NoError(t, err)
	tr.port = port
	a := NewAdapter(tr, nil)

	// Walk 1: the pre-rotation credential resolves once and rides the wire.
	_, err = a.ListSessions(context.Background(), "u", "ws-rotate")
	require.NoError(t, err)
	require.EqualValues(t, 1, calls.Load())
	require.Equal(t, "pre-rotation-password", basicAuthPassword(t, gotAuth.Load().(string)))

	// Rotation: the controller regenerates the secret under the SAME
	// workspaceID; the phase-change path invalidates.
	current.Store("rotated-password")
	tr.InvalidatePassword("ws-rotate")

	// Walk 2: the memo is cold — the resolver is consulted again and
	// the rotated credential rides the wire (never the stale one).
	_, err = a.ListSessions(context.Background(), "u", "ws-rotate")
	require.NoError(t, err)
	require.EqualValues(t, 2, calls.Load(),
		"invalidation drops the memoized old credential — the next resolution re-consults the resolver")
	require.Equal(t, "rotated-password", basicAuthPassword(t, gotAuth.Load().(string)),
		"the bridge sees the rotated credential — no ≤TTL window of stale-credential 401s")

	// A second invalidation without a rotation is a no-op on the wire
	// (drop-then-resolve-memoize semantics, not a per-call resolution).
	tr.InvalidatePassword("ws-rotate")
	_, err = a.ListSessions(context.Background(), "u", "ws-rotate")
	require.NoError(t, err)
	require.EqualValues(t, 3, calls.Load(), "each walk after an invalidation resolves exactly once")
	require.Equal(t, "rotated-password", basicAuthPassword(t, gotAuth.Load().(string)))
}

// TestAdapter_InvalidatePassword_ForwardsToTransport pins the adapter
// leg of the hook: the pi adapter forwards to a memo-carrying transport
// (and would no-op on one without the hook — the loopback arm).
func TestAdapter_InvalidatePassword_ForwardsToTransport(t *testing.T) {
	tr, cr, _ := memoWalkBridge(t, 1)
	a := NewAdapter(tr, nil)

	_, err := a.ListSessions(context.Background(), "u", "ws-fwd")
	require.NoError(t, err)
	require.EqualValues(t, 1, cr.calls.Load())

	a.InvalidatePassword("ws-fwd")
	_, err = a.ListSessions(context.Background(), "u", "ws-fwd")
	require.NoError(t, err)
	require.EqualValues(t, 2, cr.calls.Load(),
		"the adapter forwards the invalidation — the transport's memo is cold")
}

// TestAdapter_Walk_ResolvesPasswordOnce is the born-red N+1 pin: the
// walk performs ONE password resolution for N sessions. The production
// victim was 789 sessions × resolve (Redis GET each, K8s Secret GET on
// each failure) under one shared walk deadline — the cascade that kept
// workspace b7e9c337's rows phantom-busy.
func TestAdapter_Walk_ResolvesPasswordOnce(t *testing.T) {
	const n = 50
	tr, cr, fileHits := memoWalkBridge(t, n)
	a := NewAdapter(tr, nil)

	out, err := a.ListSessions(context.Background(), "u", "ws-walk")
	require.NoError(t, err)
	require.Len(t, out, n, "the walk returns every enumerated row")
	require.EqualValues(t, n, fileHits.Load(), "every row's file was fetched")

	require.EqualValues(t, 1, cr.calls.Load(),
		"the walk must resolve the workspace password ONCE — per-session resolution is the b7e9c337 N+1 (789 Redis GETs under one walk deadline)")
}

// TestAdapter_Walk_FailedResolutionSurfacesOnce pins the fall-through
// discipline: when the password cannot be resolved, the walk fails at
// the enumeration step with ONE resolver consultation — never a
// per-session retry storm (789 × Redis-miss → K8s Secret GET was the
// rate-limiter saturation in the live cascade).
func TestAdapter_Walk_FailedResolutionSurfacesOnce(t *testing.T) {
	tr, cr, _ := memoWalkBridge(t, 50)
	cr.err = errors.New("secret gone")
	a := NewAdapter(tr, nil)

	_, err := a.ListSessions(context.Background(), "u", "ws-walk")
	require.ErrorContains(t, err, "secret gone",
		"the resolution failure surfaces (never swallowed into row shells)")
	require.EqualValues(t, 1, cr.calls.Load(),
		"one failed resolution per walk — the fallback path is walked once, not per session")
}

// --- the memo's own semantics ---------------------------------------------

// TestPodTransport_PasswordMemo_TTLExpiryResolvesAgain pins the
// failure-safe backstop: the memo is TTL-bounded, so even a workspace
// whose invalidation event was never observed re-resolves within
// pwMemoTTL — the bound can never pin a credential forever (the
// rotation MECHANISM is the phase-change invalidation hook; the TTL is
// the backstop, documented on pwMemoTTL).
func TestPodTransport_PasswordMemo_TTLExpiryResolvesAgain(t *testing.T) {
	tr, cr, _ := memoWalkBridge(t, 1)
	tr.pwMemo.ttl = 10 * time.Millisecond
	a := NewAdapter(tr, nil)

	_, err := a.ListSessions(context.Background(), "u", "ws-ttl")
	require.NoError(t, err)
	require.EqualValues(t, 1, cr.calls.Load(), "the first walk resolves once")

	time.Sleep(20 * time.Millisecond) // past the shrunk TTL window
	_, err = a.ListSessions(context.Background(), "u", "ws-ttl")
	require.NoError(t, err)
	require.EqualValues(t, 2, cr.calls.Load(),
		"after the TTL expires the resolver is consulted again — the memo never pins a credential forever")
}

// TestPodTransport_PasswordMemo_WorkspacesAreIsolated pins the memo
// key: two workspaces resolve independently — no cross-workspace
// credential bleed (the memo is keyed by workspaceID, never shared).
func TestPodTransport_PasswordMemo_WorkspacesAreIsolated(t *testing.T) {
	tr, cr, _ := memoWalkBridge(t, 1)
	a := NewAdapter(tr, nil)

	for _, ws := range []string{"ws-a", "ws-b"} {
		_, err := a.ListSessions(context.Background(), "u", ws)
		require.NoError(t, err)
	}
	require.EqualValues(t, 2, cr.calls.Load(),
		"one resolution per workspace — ws-b never reuses ws-a's memoized credential")

	pw, ok := tr.pwMemo.get("ws-a")
	require.True(t, ok)
	require.Equal(t, "test-bridge-password", pw)
	_, ok = tr.pwMemo.get("ws-c")
	require.False(t, ok, "an unresolved workspace has no memo entry")
}
