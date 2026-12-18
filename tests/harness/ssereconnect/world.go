// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package ssereconnect

// world.go — one episode's world: the REAL sessionstate.Authority (the
// design-0055 busy authority: ordered fanout, the durable seq cursor,
// the design-0069 replay ring, the ONE busy vocabulary), its REAL ABI
// HTTP surface (authority.Handler(): Events/GetSnapshot behind the §D1
// Basic gate), and the REAL client-side fold (pkg/abi/abiclient — the
// discard rule, the resume cursor, the resync/snapshot-first
// recognition; the exact implementation the API's shadow consumer
// shares). The only fake is the harness stream (fakeharness.go) —
// the newWiringEnv precedent (session_notifier_wiring_e2e_test.go):
// production wiring, synthetic script.
//
// The sseClient is the reconnecting consumer the matrix drives:
// attach/detach are the connect/forced-disconnect edges, and the client
// PERSISTS its fold across them (the design-0069 client-held cursor) —
// the resume is a truthful claim ("I hold exactly the fold of events
// 1..Seq"), which is what makes the replay an accountable contract
// rather than a best-effort.

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"go.uber.org/zap"

	"github.com/lenaxia/llmsafespaces/cmd/workspace-agentd/sessionstate"
	"github.com/lenaxia/llmsafespaces/pkg/abi/abiclient"
	abiv1 "github.com/lenaxia/llmsafespaces/pkg/abi/v1"
)

// worldPassword is the world's §D1 Basic password (I8: every route
// authenticated — the client injects it; the authority compares it
// constant-time).
const worldPassword = "ssereconnect-world-pw"

// world is one episode's full stack.
type world struct {
	t        *testing.T
	handle   Handle
	auth     *sessionstate.Authority
	harness  *fakeHarness
	srv      *httptest.Server
	abiURL   string
	ledger   *foldLedger
	sessions []string

	clientsMu sync.Mutex
	clients   []*sseClient
}

// worldOptions tunes one world (the bounds stay the suite's constants).
type worldOptions struct {
	// ringFrames overrides the authority's replay-ring cap (design 0069
	// default 1024). The resync leg drives a tiny ring to force the
	// honest fallback arm.
	ringFrames int
	// sessions is the session set (the storm leg re-attaches the set).
	sessions int
}

func newWorld(t *testing.T, h Handle, opts worldOptions) *world {
	t.Helper()

	cfg := sessionstate.Config{
		PlatformDir: t.TempDir(),
		Parser:      contractIdentityParser{},
		Passwords:   []string{worldPassword},
		FastCursor:  true,
		Logger:      zap.NewNop(),
	}
	if opts.ringFrames > 0 {
		cfg.ReplayRingFrames = opts.ringFrames
	}
	auth, err := sessionstate.New(cfg)
	require.NoError(t, err, "the production authority constructs")
	t.Cleanup(func() { _ = auth.Close() })

	mountPath, handler := auth.Handler()
	mux := http.NewServeMux()
	mux.Handle(mountPath, handler)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	// The connect client appends the procedure path to the base URL
	// itself — the base is the SERVER ROOT; the mux mounts the handler
	// at the service's procedure prefix (agentd's server.go mounting).
	w := &world{
		t:      t,
		handle: h,
		auth:   auth,
		srv:    srv,
		abiURL: srv.URL,
		ledger: newFoldLedger(),
	}
	if opts.sessions < 1 {
		opts.sessions = 1
	}
	for i := 0; i < opts.sessions; i++ {
		w.sessions = append(w.sessions, fmtSessionID(i))
	}
	w.harness = newFakeHarness(t, h, auth, w.ledger)

	// The client teardown MUST run before the server's Close: a live
	// stream connection is "active" forever until its ctx cancels, and
	// httptest.Server.Close blocks on active connections (the hang is
	// itself the wedged-stream shape — the cleanup makes it impossible).
	// Cleanups run LIFO: this (registered last) runs FIRST.
	t.Cleanup(func() { w.closeAllClients() })
	return w
}

// trackClient registers a client for the world's teardown.
func (w *world) trackClient(c *sseClient) {
	w.clientsMu.Lock()
	w.clients = append(w.clients, c)
	w.clientsMu.Unlock()
}

// closeAllClients cancels every client's live stream and joins its
// goroutine (bounded) — the world's stream surface is empty before the
// server closes, whatever the test's outcome.
func (w *world) closeAllClients() {
	w.clientsMu.Lock()
	clients := append([]*sseClient(nil), w.clients...)
	w.clients = nil
	w.clientsMu.Unlock()
	for _, c := range clients {
		c.shutdown()
	}
}

func fmtSessionID(i int) string {
	return fmt.Sprintf("ses-reconnect-%d", i)
}

// currentSeq reads the authority's seq (the replay window's high-water:
// the resume frontier the contract promises to serve from).
func (w *world) currentSeq() uint64 {
	_, high := w.auth.ReplayWindow()
	return high
}

// newClient mints one reconnecting consumer (a REAL abiclient fold).
func (w *world) newClient() *sseClient {
	t := w.t
	t.Helper()
	cl := abiclient.New(authHTTPClient(t, worldPassword), w.abiURL)
	c := &sseClient{w: w, cl: cl, errCh: make(chan error, 1)}
	w.trackClient(c)
	return c
}

// authHTTPClient injects the §D1 Basic credential (abiclient's contract:
// "supply an http.Client whose transport injects the credential").
func authHTTPClient(t *testing.T, password string) *http.Client {
	t.Helper()
	return &http.Client{Transport: &basicAuthTransport{pw: password, base: http.DefaultTransport}}
}

type basicAuthTransport struct {
	pw   string
	base http.RoundTripper
}

func (b *basicAuthTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	r2 := r.Clone(r.Context())
	r2.SetBasicAuth("opencode", b.pw) // agentd.AuthUsername — the §D1 twin
	return b.base.RoundTrip(r2)
}

// ---- the reconnecting consumer ---------------------------------------------

// sseClient is one reconnecting consumer: the REAL abiclient fold whose
// cursor survives the forced disconnects (the design-0069 client-held
// cursor), wired into the fold ledger's taps. An OBSERVER client is an
// ephemeral snapshot-reader (the storm legs' fresh re-attaches): it
// reads CURRENT truth and accounts nothing — the episode's accounting
// fold is the long-lived witness.
type sseClient struct {
	w           *world
	cl          *abiclient.Client
	observeOnly bool

	conn int

	mu           sync.Mutex
	last         *abiclient.SessionState
	pendingStamp bool
	errCh        chan error
	cancel       context.CancelFunc
	done         chan struct{}
}

// shutdown cancels the live stream (if any) and joins its goroutine —
// the world teardown's per-client leg (bounded: a wedged stream
// goroutine fails loudly instead of hanging the cleanup).
func (c *sseClient) shutdown() {
	c.mu.Lock()
	cancel, done := c.cancel, c.done
	c.mu.Unlock()
	if cancel == nil {
		return
	}
	cancel()
	if done == nil {
		return
	}
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		c.w.t.Errorf("a stream goroutine did not return within 5s of the world teardown — the stream wedged")
	}
}

// attach opens one connection generation: the opening is booked into
// the ledger (the presented cursor + the server frontier), and the
// first frame's shape (seed / honored resume / resync fallback) refines
// it through the abiclient's callbacks.
func (c *sseClient) attach() {
	c.w.t.Helper()
	conn := c.w.ledger.beginConnection()
	c.conn = conn
	frontier := c.foldSeq()
	serverSeq := c.w.currentSeq()
	if c.observeOnly {
		c.w.ledger.recordOpenObserver(conn, frontier, serverSeq)
	} else {
		c.w.ledger.recordOpen(conn, frontier, serverSeq)
	}

	ctx, cancel := context.WithCancel(context.Background())
	c.cancel = cancel
	c.done = make(chan struct{})
	c.errCh = make(chan error, 1)
	go func() {
		defer close(c.done)
		err := c.cl.Stream(ctx,
			func(st *abiclient.SessionState) {
				c.mu.Lock()
				c.last = st
				pending := c.pendingStamp
				c.pendingStamp = false
				c.mu.Unlock()
				if pending {
					// The snapshot re-stamped the fold: resolve the opening's
					// stamp with the TRUE AtSeq the fold now carries.
					if frontier == 0 {
						c.w.ledger.markSeeded(conn, st.Seq)
					} else {
						c.w.ledger.markResynced(conn, st.Seq)
					}
				}
			},
			abiclient.WithAppliedEvents(func(evt *abiv1.Event, seq uint64) {
				c.w.ledger.recordApplied(conn, seq, evt)
			}),
			abiclient.WithResumed(func() {
				c.w.ledger.markResumed(conn)
			}),
			abiclient.WithResynced(func() {
				c.mu.Lock()
				c.pendingStamp = true
				c.mu.Unlock()
			}),
		)
		if err != nil && ctx.Err() == nil {
			select {
			case c.errCh <- err:
			default:
			}
		}
	}()
}

// detach is the FORCED disconnect: the transport dies mid-stream (the
// context cancel is the torn lane), the tear is booked (the fold cursor
// it left behind), and the stream goroutine must return promptly — a
// wedged stream goroutine is itself a red finding.
func (c *sseClient) detach(where string) {
	c.w.t.Helper()
	cursor := c.foldSeq()
	if c.observeOnly {
		c.w.ledger.recordDropObserver(c.conn, cursor, where)
	} else {
		c.w.ledger.recordDrop(c.conn, cursor, where)
	}
	c.cancel()
	select {
	case <-c.done:
	case <-time.After(5 * time.Second):
		c.w.t.Errorf("the stream goroutine did not return within 5s of the forced disconnect at %q — the stream wedged", where)
	}
}

// streamError surfaces a connection's abnormal end (a protocol stall —
// the wedged-stream signal; a forced disconnect's ctx error is not one).
func (c *sseClient) streamError() error {
	select {
	case err := <-c.errCh:
		return err
	default:
		return nil
	}
}

// fold returns the client's current fold (an immutable snapshot).
func (c *sseClient) fold() *abiclient.SessionState {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.last
}

// foldSeq returns the fold's last applied seq — the resume cursor.
func (c *sseClient) foldSeq() uint64 {
	f := c.fold()
	if f == nil {
		return 0
	}
	return f.Seq
}

// waitFoldSeq waits for the fold to reach seq (the convergence bound is
// the suite's reconnect budget).
func (c *sseClient) waitFoldSeq(seq uint64, msg string) {
	c.w.t.Helper()
	require.Eventually(c.w.t, func() bool {
		return c.foldSeq() >= seq
	}, reconnectBudget, 2*time.Millisecond, "%s (fold at %d, want ≥ %d) %s", msg, c.foldSeq(), seq, c.streamErrSuffix())
}

func (c *sseClient) streamErrSuffix() string {
	if err := c.streamError(); err != nil {
		return fmt.Sprintf(" [stream error: %v]", err)
	}
	return ""
}

// sessionTruth reads one surface's busy-truth answer.
type sessionTruth struct {
	status    abiv1.SessionStatus
	busy      bool
	streaming bool
	inFlight  int
	toolRun   int
	seq       uint64
}

// truthFromAuthoritativeSnapshot reads an authoritative surface's
// answer: the #1574 derived BusyComponents are computed AT READ TIME
// (the authority projection's State()/sessionSnapshotLocked, and a
// fresh GetSnapshot payload) — busy is authoritative here, never
// recomputed by the reader.
func truthFromAuthoritativeSnapshot(snap *abiv1.SessionSnapshot, seq uint64) sessionTruth {
	t := sessionTruth{seq: seq}
	if snap == nil {
		return t
	}
	t.status = snap.GetStatus()
	t.inFlight = int(snap.GetBusy().GetInFlightParts()) //nolint:gosec // G115: the derived component is a small bounded count
	if b := snap.GetBusy(); b != nil {
		t.busy = b.GetBusy()
		t.streaming = b.GetStreaming()
	}
	t.toolRun = runningToolCount(snap.GetInFlightParts())
	return t
}

// truthFromFoldSnapshot reads the RECONNECTING CONSUMER's answer. The
// fold's Busy components are snapshot-time data — the abiclient folds
// LIVE events into Status and InFlightParts (the server flips the
// rendered status to BUSY on every snapshot; the live status events
// carry the harness-attested mark), so the fold's honest live busy
// truth is the status mark plus the live tool count — never a stale
// components flag.
func truthFromFoldSnapshot(snap *abiv1.SessionSnapshot, seq uint64) sessionTruth {
	t := sessionTruth{seq: seq}
	if snap == nil {
		return t
	}
	t.status = snap.GetStatus()
	t.busy = snap.GetStatus() == abiv1.SessionStatus_SESSION_STATUS_BUSY
	t.inFlight = len(snap.GetInFlightParts())
	t.toolRun = runningToolCount(snap.GetInFlightParts())
	return t
}

func runningToolCount(parts []*abiv1.Part) int {
	n := 0
	for _, p := range parts {
		if p.GetType() == abiv1.PartType_PART_TYPE_TOOL && p.GetTool().GetState().GetStatus() == abiv1.ToolStatus_TOOL_STATUS_RUNNING {
			n++
		}
	}
	return n
}

// truthFromFold reads the reconnecting consumer's answer.
func (c *sseClient) truthFromFold(sid string) sessionTruth {
	f := c.fold()
	if f == nil {
		return sessionTruth{}
	}
	return truthFromFoldSnapshot(f.Sessions[sid], f.Seq)
}

// authorityTruth reads the design-0055 busy authority's answer (the
// aggregator's truth surface — the ONE busy vocabulary's projection).
func (w *world) authorityTruth(sid string) sessionTruth {
	st := w.auth.State()
	v := st.Sessions[sid]
	if v == nil {
		return sessionTruth{seq: st.Seq}
	}
	t := sessionTruth{
		status:   v.Status,
		busy:     v.Busy,
		seq:      st.Seq,
		inFlight: int(v.BusyComponents.GetInFlightParts()), //nolint:gosec // G115: the derived component is a small bounded count
	}
	if v.BusyComponents != nil {
		t.streaming = v.BusyComponents.GetStreaming()
	}
	t.toolRun = runningToolCount(v.InFlightParts)
	return t
}

// snapshotTruth reads a FRESH GetSnapshot (the API snapshot path — the
// snapshot-first reconnect's payload; Busy components computed at
// serve time).
func (c *sseClient) snapshotTruth(sid string) sessionTruth {
	c.w.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	snap, err := c.cl.GetSnapshot(ctx, sid)
	require.NoError(c.w.t, err, "GetSnapshot (the API snapshot path) must serve the current projection")
	return truthFromAuthoritativeSnapshot(snap, c.currentServerSeq())
}

func (c *sseClient) currentServerSeq() uint64 {
	return c.w.currentSeq()
}

// waitFoldSeeded waits for the fold to exist (the snapshot frame's
// onUpdate fired — the first connection's seed landed).
func (c *sseClient) waitFoldSeeded(msg string) {
	c.w.t.Helper()
	require.Eventually(c.w.t, func() bool { return c.fold() != nil },
		reconnectBudget, 2*time.Millisecond, "%s (no fold seeded within the reconnect budget)%s", msg, c.streamErrSuffix())
}
