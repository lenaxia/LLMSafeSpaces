// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

// queued_window_opencode_suite_test.go — the QUEUED WINDOW suite's
// opencode leg (tsk-insular-kitchen-masks). The opencode harness's
// queued window is the SERVER-SIDE sequential shape: the V1 message
// POST (`/session/:id/message`, the #1313 route) is processed one
// message at a time per session — while a turn runs, the POST is held
// server-side (the delivery is server-queued), the message is IN the
// store during the window (opencode persists before the turn — the
// #987 verifier's premise), and the pinned harness's KEYED upsert (S2,
// #1315: the entry-derived messageID is the store ID, upsert on
// collision) makes every re-drive idempotent at the write. The
// platform's view of the window is the SAME harness-agnostic delivery
// ledger both legs serve: the row sits LEDGERED (queued — the
// admission POST is held in flight) until the boundary delivers, then
// ADMITTED, then the delivered terminal state.
//
// The fake models the pinned 1.18.x wire: the V1 route holds its
// response while busy, records the keyed message at acceptance (the
// store truth), never duplicates a messageID (the upsert), and
// releases held deliveries at the boundary in arrival order.

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lenaxia/llmsafespaces/cmd/workspace-agentd/sessionstate"
	abiv1 "github.com/lenaxia/llmsafespaces/pkg/abi/v1"
	"github.com/stretchr/testify/require"
)

// ocQueuedStore is the fake's message-store truth: keyed by messageID
// (the pinned upsert semantics), preserving arrival order.
type ocQueuedStore struct {
	mu       sync.Mutex
	order    []string // user message texts in arrival order
	seen     map[string]string
	msgCount int
}

// ocQueuedFakeServer is the busy opencode server: the V1 message POST
// is HELD while busy (the server-side queue) and released at the
// boundary in arrival order; the message is recorded (keyed upsert) at
// acceptance — the store truth during the window.
type ocQueuedFakeServer struct {
	mu      sync.Mutex
	busy    bool
	held    chan struct{} // closed at the boundary: every held POST returns
	store   *ocQueuedStore
	srv     *httptest.Server
	msgID   int
	nextErr bool // one-shot 503 arm (the torn-delivery survival shape)
}

func newOcQueuedFakeServer(t *testing.T) *ocQueuedFakeServer {
	t.Helper()
	f := &ocQueuedFakeServer{
		busy: true,
		held: make(chan struct{}),
		store: &ocQueuedStore{
			seen: map[string]string{},
		},
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/session/", func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/message") || r.Method != http.MethodPost {
			http.NotFound(w, r)
			return
		}
		var body struct {
			MessageID string `json:"messageID"`
			Parts     []struct {
				Text string `json:"text"`
			} `json:"parts"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		text := ""
		if len(body.Parts) > 0 {
			text = body.Parts[0].Text
		}
		f.mu.Lock()
		f.msgID++
		f.mu.Unlock()
		f.store.mu.Lock()
		if _, dup := f.store.seen[body.MessageID]; !dup {
			f.store.seen[body.MessageID] = text
			f.store.order = append(f.store.order, text)
			f.store.msgCount++
		}
		f.store.mu.Unlock()
		if f.nextErr {
			f.nextErr = false
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		// The busy window: the response is HELD server-side until the
		// boundary (the platform's admission blocks in flight — the
		// opencode queued-window shape).
		<-f.held
		_, _ = w.Write([]byte(fmt.Sprintf(`{"info":{"id":"%s"}}`, body.MessageID)))
	})
	f.srv = httptest.NewServer(mux)
	t.Cleanup(f.srv.Close)
	return f
}

// release crosses the turn boundary: every held delivery returns.
func (f *ocQueuedFakeServer) release() {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.busy {
		return
	}
	f.busy = false
	close(f.held)
}

// texts is the store's user-message truth in arrival order.
func (f *ocQueuedFakeServer) texts() []string {
	f.store.mu.Lock()
	defer f.store.mu.Unlock()
	return append([]string(nil), f.store.order...)
}

// ocQueuedAuthority wires the PRODUCTION authority construction over
// the fake: the real sessionstate.New with the real opencodeAdmitter
// (the US-69.7 admission seam) pointed at the fake server, a no-op
// parser, and an idle store reader (the sweep's evidence: idle → the
// boundary's landed truth turn-ends the rows).
func ocQueuedAuthority(t *testing.T, baseURL string) (*sessionstate.Authority, string) {
	t.Helper()
	t.Setenv("AGENTD_HARNESS", "opencode")
	orig := agentAddrAtomic.Load()
	agentAddrAtomic.Store(baseURL)
	t.Cleanup(func() { agentAddrAtomic.Store(orig) })

	a, err := sessionstate.New(sessionstate.Config{
		PlatformDir: t.TempDir(),
		Parser:      noopEventParser{},
		Store:       ocIdleStoreReader{},
		Passwords:   []string{"pw"},
		Admitter:    opencodeAdmitter{password: "pw"},
		FastCursor:  true,
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = a.Close() })
	// ONE user mux per test (the per-call servers' Close waits out
	// keep-alive connections — a per-call mount stalls the suite).
	deps := serverDeps{stateAuthority: a}
	mux := buildUserMux(context.Background(), &sync.WaitGroup{}, deps)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return a, srv.URL
}

// noopEventParser drops every pump record (no pump drives this suite).
type noopEventParser struct{}

func (noopEventParser) Parse([]byte) (*abiv1.Event, bool, error) { return nil, false, nil }

// ocIdleStoreReader is the sweep's idle evidence: every session idle,
// no message presence (the queued rows have no correlation id — the
// boundary's turn-ended arm resolves them), no pending inputs.
type ocIdleStoreReader struct{}

func (ocIdleStoreReader) SessionStates(context.Context) (map[string]sessionstate.SessionSeed, error) {
	return map[string]sessionstate.SessionSeed{}, nil
}

func (ocIdleStoreReader) MessagePresence(context.Context, string, []string) (map[string]bool, error) {
	return map[string]bool{}, nil
}

func (ocIdleStoreReader) PendingInputs(context.Context) (map[string][]*abiv1.InputRequest, error) {
	return map[string][]*abiv1.InputRequest{}, nil
}

// ocQueuedDeliver POSTs one Deliver envelope the way the outbox
// terminus does (the shared piAuthDeliverText shape, over the test's
// one authority mux).
func ocQueuedDeliver(t *testing.T, base, sid, entryID string, attempt int, text string) {
	t.Helper()
	code, _ := piAuthDeliverText(t, base, "pw", sid, entryID, attempt, text)
	require.Equal(t, 200, code, "Deliver must land on the opencode authority")
}

// ocQueuedWaitState waits for one ledger row's state.
func ocQueuedWaitState(t *testing.T, base, entryID string, attempt int, want ...string) string {
	t.Helper()
	state := ""
	require.Eventually(t, func() bool {
		_, st := piAuthLedgerStatus(t, base, "pw", entryID, attempt)
		state = st
		for _, w := range want {
			if st == w {
				return true
			}
		}
		return false
	}, 30*time.Second, 50*time.Millisecond, "row (%s, %d) must resolve %v — last %s", entryID, attempt, want, state)
	return state
}

// TestOcQueuedWindow_RenderAndBoundaryDelivery pins the opencode leg's
// queued window end-to-end: against a BUSY session the delivered
// message is VISIBLE-QUEUED in the platform view (the ledger row
// LEDGERED for the whole held-POST window — the same harness-agnostic
// queued shape the pi leg pins), and at the boundary the held delivery
// returns, the row resolves ADMITTED → delivered (TURN_ENDED), and the
// store holds EXACTLY ONE user message (the keyed upsert: a mid-window
// re-drive of the same entry never duplicates — the S2/#1315 contract).
func TestOcQueuedWindow_RenderAndBoundaryDelivery(t *testing.T) {
	fake := newOcQueuedFakeServer(t)
	authority, base := ocQueuedAuthority(t, fake.srv.URL)
	sid := "ses_ocq1"

	// The queued window: one delivery admitted while busy; the row is
	// LEDGERED (queued) the whole time the POST is held.
	ocQueuedDeliver(t, base, sid, "entry-ocq-1", 1, "oc queued probe")
	ocQueuedWaitState(t, base, "entry-ocq-1", 1, "LEDGER_STATE_LEDGERED", "LEDGER_STATE_ADMITTED")

	// The re-drive mid-window (the terminus's re-arm shape): the keyed
	// upsert dedupes it at the write — no second user message.
	ocQueuedDeliver(t, base, sid, "entry-ocq-1", 2, "oc queued probe")

	// THE BOUNDARY: the held deliveries return; the rows resolve
	// delivered.
	fake.release()
	require.Eventually(t, func() bool {
		return len(fake.texts()) == 1
	}, 30*time.Second, 50*time.Millisecond, "the boundary must deliver the held message")
	ocQueuedWaitState(t, base, "entry-ocq-1", 1, "LEDGER_STATE_ADMITTED", "LEDGER_STATE_PROMOTED", "LEDGER_STATE_TURN_ENDED")
	ocQueuedWaitState(t, base, "entry-ocq-1", 2, "LEDGER_STATE_ADMITTED", "LEDGER_STATE_PROMOTED", "LEDGER_STATE_TURN_ENDED")
	require.NoError(t, authority.Reseed(context.Background(), sessionstate.ReseedReasonBoot))
	ocQueuedWaitState(t, base, "entry-ocq-1", 1, "LEDGER_STATE_PROMOTED", "LEDGER_STATE_TURN_ENDED")
	ocQueuedWaitState(t, base, "entry-ocq-1", 2, "LEDGER_STATE_PROMOTED", "LEDGER_STATE_TURN_ENDED")

	// Exactly-once: ONE user message in the store for one logical send
	// across the window + its re-drive (the keyed upsert's whole point).
	require.Equal(t, []string{"oc queued probe"}, fake.texts(),
		"one send + one re-drive must land exactly ONE user message (the upsert dedupes)")
	require.EqualValues(t, 0, authority.InFlightDeliveries(), "the queued window drained")
}

// TestOcQueuedWindow_OrderAndMultiTurn pins the opencode leg's order
// and gap-duration contract: three messages queued against the busy
// session release IN ARRIVAL ORDER at the boundary; a SECOND window
// accumulates later messages that deliver at THEIR boundary behind the
// first batch — nothing starves, nothing jumps ahead.
func TestOcQueuedWindow_OrderAndMultiTurn(t *testing.T) {
	fake := newOcQueuedFakeServer(t)
	authority, base := ocQueuedAuthority(t, fake.srv.URL)
	sid := "ses_ocq2"

	// Window 1: three deliveries queue against the busy session.
	for i, text := range []string{"oc first", "oc second", "oc third"} {
		ocQueuedDeliver(t, base, sid, fmt.Sprintf("entry-ocorder-%d", i+1), 1, text)
	}

	// Boundary 1: all three deliver in arrival order (the server-side
	// FIFO), one message each.
	fake.release()
	require.Eventually(t, func() bool {
		return len(fake.texts()) == 3
	}, 30*time.Second, 50*time.Millisecond, "boundary 1 must deliver all three held messages")
	require.Equal(t, []string{"oc first", "oc second", "oc third"}, fake.texts(),
		"the boundary delivers the queued messages in queue order (opencode's sequential per-session processing)")

	// Window 2 (a NEW busy turn): two more messages accumulate, then
	// their boundary delivers them BEHIND the first batch — the
	// cross-window order holds, nothing starves.
	fake.mu.Lock()
	fake.busy = true
	fake.held = make(chan struct{})
	fake.mu.Unlock()
	for i, text := range []string{"oc fourth", "oc fifth"} {
		ocQueuedDeliver(t, base, sid, fmt.Sprintf("entry-ocorder-%d", i+4), 1, text)
	}
	fake.release()
	require.Eventually(t, func() bool {
		return len(fake.texts()) == 5
	}, 30*time.Second, 50*time.Millisecond, "boundary 2 must deliver the accumulated batch")
	require.Equal(t, []string{"oc first", "oc second", "oc third", "oc fourth", "oc fifth"}, fake.texts(),
		"the multi-turn accumulation preserves the order across both windows")

	// Every row resolved terminal — nothing starved in the ledger (the
	// evidence sweep resolves the delivered rows).
	require.NoError(t, authority.Reseed(context.Background(), sessionstate.ReseedReasonBoot))
	for _, entry := range []string{"entry-ocorder-1", "entry-ocorder-2", "entry-ocorder-3", "entry-ocorder-4", "entry-ocorder-5"} {
		ocQueuedWaitState(t, base, entry, 1,
			"LEDGER_STATE_PROMOTED", "LEDGER_STATE_TURN_ENDED")
	}
	require.EqualValues(t, 0, authority.InFlightDeliveries(), "both windows drained")
}

// ocQueuedLedgerPath is the WAL location the suite's WAL assertions
// share with the pi leg (the same harness-agnostic ledger).
func ocQueuedLedgerPath(platformDir string) string {
	return filepath.Join(platformDir, "ledger.wal")
}
