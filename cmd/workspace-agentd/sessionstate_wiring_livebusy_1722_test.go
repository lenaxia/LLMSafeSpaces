// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

// sessionstate_wiring_livebusy_1722_test.go — #1727 r1 F4: the store
// reader's #1722 settle-gate fill is a correctness contract, not an
// implementation detail — pin it:
//
//   - a registry that CANNOT be read marks every seed potentially-live
//     (LiveBusy=true) — the conservative direction. Inverting the
//     default would silently break "never mis-fires mid-turn": a
//     transient registry outage would read as "no live turns" and the
//     reconcile could settle live turns.
//   - a successful read maps per-session: presence on the active map
//     floors its seed, absence does not.

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// liveBusyRegistryServer serves the store-reader surface (2.x wire)
// with a scriptable GET /api/session/active (failMode toggles a 500).
type liveBusyRegistryServer struct {
	srv       *httptest.Server
	registry  atomic.Value // string body
	failReg   atomic.Bool
	regCalls  atomic.Int64
	sessionID string
}

func newLiveBusyRegistryServer(t *testing.T, sessionID, registryBody string) *liveBusyRegistryServer {
	t.Helper()
	h := &liveBusyRegistryServer{}
	h.registry.Store(registryBody)
	h.sessionID = sessionID
	h.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/session":
			_, _ = w.Write([]byte(`{"data":[{"id":"` + sessionID + `","title":"t"}],"cursor":{"previous":null,"next":null}}`))
		case "/api/session/active":
			h.regCalls.Add(1)
			if h.failReg.Load() {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			w.WriteHeader(http.StatusOK)
			body, _ := h.registry.Load().(string)
			_, _ = w.Write([]byte(body))
		default:
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"data":[]}`))
		}
	}))
	t.Cleanup(h.srv.Close)
	orig := agentAddrAtomic.Load()
	t.Cleanup(func() { agentAddrAtomic.Store(orig) })
	agentAddrAtomic.Store(h.srv.URL)
	return h
}

func TestSessionStates_LiveBusyRegistryFailureIsConservative(t *testing.T) {
	h := newLiveBusyRegistryServer(t, "ses_1", `{"data":{}}`)
	h.failReg.Store(true)

	client := &OpenCodeClient{password: "pw", client: h.srv.Client()}
	r := opencodeStoreReader{client: client, gen: newOCAskGeneration(client)}
	seeds, err := r.SessionStates(context.Background())
	require.NoError(t, err, "a registry outage must not fail the store read (the settle retries next pass)")
	require.Len(t, seeds, 1)
	assert.True(t, seeds["ses_1"].LiveBusy,
		"an unreadable registry marks every session potentially-live — the conservative direction; reading it as 'no live turns' would let the reconcile settle LIVE turns mid-run")
	assert.EqualValues(t, 1, h.regCalls.Load(), "the registry IS consulted (the failure is the signal, not a skipped call)")
}

func TestSessionStates_LiveBusyPerSessionMapping(t *testing.T) {
	h := newLiveBusyRegistryServer(t, "ses_1", `{"data":{"ses_1":{"type":"running"}}}`)

	client := &OpenCodeClient{password: "pw", client: h.srv.Client()}
	r := opencodeStoreReader{client: client, gen: newOCAskGeneration(client)}
	seeds, err := r.SessionStates(context.Background())
	require.NoError(t, err)
	require.Len(t, seeds, 1)
	assert.True(t, seeds["ses_1"].LiveBusy, "presence on the active map floors the seed (the live-turn hold)")
}

func TestSessionStates_LiveBusyAbsentOrNonBusyIsFalse(t *testing.T) {
	// The session is ABSENT from an otherwise healthy registry — the
	// post-abort shape (wire-proven: the registry clears at the abort).
	h := newLiveBusyRegistryServer(t, "ses_1", `{"data":{}}`)

	client := &OpenCodeClient{password: "pw", client: h.srv.Client()}
	r := opencodeStoreReader{client: client, gen: newOCAskGeneration(client)}
	seeds, err := r.SessionStates(context.Background())
	require.NoError(t, err)
	assert.False(t, seeds["ses_1"].LiveBusy,
		"absent from a healthy registry = no live turn (the settle signal's registry half is satisfied)")
}
