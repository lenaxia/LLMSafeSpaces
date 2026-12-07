// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

// harness_driver_test.go — the sidecar's harness_status poll against a
// REAL protocol-enforcing control socket. The v1 socket contract
// (control_socket.go) rejects a request with no id ("bad_request:
// missing id"); the pi leg's statusz busy truth, the readiness cache,
// and the API's busy-snapshot authority reconciliation all ride this
// one round trip (the 2026-12-07 pi-busy incident: every poll answered
// bad_request, statusz served sessions_ok:false forever, and the
// frontend's latched busy could never be authoritatively cleared).

import (
	"context"
	"testing"
	"time"

	"github.com/lenaxia/llmsafespaces/pkg/agentd"
)

// fakeHarnessStatusSource is the harnessStatusSource the test socket serves.
type fakeHarnessStatusSource struct {
	snap harnessStatusSnapshot
}

func (f fakeHarnessStatusSource) HarnessStatus() harnessStatusSnapshot {
	return f.snap
}

// TestFetchHarnessStatus_SpeaksControlSocketV1 pins the protocol
// contract: the sidecar's poll request must satisfy the v1 server
// (versioned, id-bearing, method-named) and decode the served snapshot.
func TestFetchHarnessStatus_SpeaksControlSocketV1(t *testing.T) {
	want := harnessStatusSnapshot{
		Sessions: []agentd.SessionInfo{
			{ID: "s1", Status: "busy"},
			{ID: "s2", Status: "idle"},
		},
		SessionsActive:    1,
		OldestBusySeconds: 42,
		AgentVersion:      "1.5.2",
	}
	srv := newControlSocketServerWithProc(t, "127.0.0.1:0", &fakeRestartProc{})
	srv.harnessStatus = fakeHarnessStatusSource{snap: want}
	go srv.serve()

	got, err := fetchHarnessStatus(context.Background(), srv.addr())
	if err != nil {
		t.Fatalf("fetchHarnessStatus: %v (the sidecar's poll must speak the v1 control-socket contract — v, id, method)", err)
	}
	if len(got.Sessions) != 2 || got.Sessions[0].ID != "s1" || got.Sessions[0].Status != "busy" {
		t.Fatalf("snapshot sessions not decoded: %+v", got.Sessions)
	}
	if got.OldestBusySeconds != 42 || got.AgentVersion != "1.5.2" || got.SessionsActive != 1 {
		t.Fatalf("snapshot fields not decoded: %+v", got)
	}
}

// TestFetchHarnessStatus_UnreachableIsError pins the transport-failure
// shape (an unreachable socket is an error, never a zero snapshot).
func TestFetchHarnessStatus_UnreachableIsError(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	if _, err := fetchHarnessStatus(ctx, "127.0.0.1:1"); err == nil {
		t.Fatal("an unreachable control socket must surface as an error")
	}
}
