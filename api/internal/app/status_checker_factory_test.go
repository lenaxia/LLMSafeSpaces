// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package app

// status_checker_factory_test.go — issue #2174 (parent #2164 scope 6)
// pins at the selection point: the harness-keyed factory routes pi →
// the bridge status shape (/v1/pi/status), opencode/"" → the opencode
// 2.x active registry (/api/session/active) — and any other harness
// fails CLOSED with a typed error instead of
// probing a wrong shape.

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	agentpi "github.com/lenaxia/llmsafespaces/pkg/agent/pi"
)

// statusProbeServer serves BOTH harness shapes and counts probes per
// shape: "/v1/pi/status" (bridge) and "/api/session/active" (opencode
// 2.x — presence-only: a listed session is running).
type statusProbeServer struct {
	srv    *httptest.Server
	mu     sync.Mutex
	piHits int
	ocHits int
	piBody string
	ocBody string
}

func newStatusProbeServer(piBody string) *statusProbeServer {
	if piBody == "" {
		piBody = `{"harness":"pi","sessions":{},"sessionsActive":0}`
	}
	s := &statusProbeServer{piBody: piBody, ocBody: `{"data":{"s1":{"type":"busy"}}}`}
	s.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		defer s.mu.Unlock()
		switch r.URL.Path {
		case "/v1/pi/status":
			s.piHits++
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(s.piBody))
		case "/api/session/active":
			s.ocHits++
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(s.ocBody))
		default:
			http.NotFound(w, r)
		}
	}))
	return s
}

func (s *statusProbeServer) addr() string {
	return s.srv.Listener.Addr().String()
}

func (s *statusProbeServer) counts() (pi, oc int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.piHits, s.ocHits
}

// The factory tolerates a nil logger (every constructor in the chain
// no-ops its logger) — the pins pass nil.
func TestHarnessStatusCheckerFactory_PiHarness_ProbesBridgeOnly(t *testing.T) {
	srv := newStatusProbeServer(`{"harness":"pi","sessions":{"s1":"busy","s2":"idle"},"sessionsActive":1}`)
	defer srv.srv.Close()

	factory := newHarnessStatusCheckerFactory(nil)
	checker := factory("pi", srv.addr(), "pw")
	require.IsType(t, &agentpi.StatusClient{}, checker, "pi resolves the pi arm")

	statuses, err := checker.GetSessionStatuses(context.Background())
	require.NoError(t, err)
	assert.Equal(t, map[string]string{"s1": "busy", "s2": "idle"}, statuses)

	piHits, ocHits := srv.counts()
	assert.EqualValues(t, 1, piHits, "the pi arm probes the bridge status route")
	assert.Zero(t, ocHits, "the pi arm never probes the opencode shape")
}

func TestHarnessStatusCheckerFactory_OpencodeEncodings_ProbeSessionStatus(t *testing.T) {
	srv := newStatusProbeServer("")
	defer srv.srv.Close()

	factory := newHarnessStatusCheckerFactory(nil)

	// "" is the mixed-fleet encoding (nil/"" workspace harness) — the
	// original arm, unchanged probe shape and address.
	for _, harness := range []string{"", "opencode"} {
		checker := factory(harness, srv.addr(), "pw")
		statuses, err := checker.GetSessionStatuses(context.Background())
		require.NoError(t, err, "harness=%q", harness)
		assert.Equal(t, map[string]string{"s1": "busy"}, statuses, "harness=%q", harness)
	}

	piHits, ocHits := srv.counts()
	assert.Zero(t, piHits, "no pi-shaped probe may leave an opencode arm")
	assert.EqualValues(t, 2, ocHits)
}

func TestHarnessStatusCheckerFactory_UnknownHarness_FailsClosed(t *testing.T) {
	srv := newStatusProbeServer("")
	defer srv.srv.Close()

	factory := newHarnessStatusCheckerFactory(nil)
	checker := factory("some-future-harness", srv.addr(), "pw")

	statuses, err := checker.GetSessionStatuses(context.Background())
	require.Error(t, err, "a harness with no arm must fail closed, not probe a wrong shape")
	assert.Nil(t, statuses)
	assert.Contains(t, err.Error(), "some-future-harness")

	piHits, ocHits := srv.counts()
	assert.Zero(t, piHits)
	assert.Zero(t, ocHits, "the fail-closed arm probes NOTHING")
}
