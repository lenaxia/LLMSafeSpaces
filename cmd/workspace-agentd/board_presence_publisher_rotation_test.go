// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

// board_presence_publisher_rotation_test.go — the projected-token
// rotation pin. The pod's SA token is a kubelet-rotated projected
// volume (expirationSeconds: 600): the kubelet swaps the file IN PLACE
// — no pod restart, no agentd say. The sink resolved the token ONCE at
// construction (its comment even claimed "a mid-loop credential
// rotation is a pod restart"), so ten minutes into every pod's life
// the presence channel started answering 401 "token not authenticated"
// forever — the live shape on workspace 08d4585f (sidecar log, every
// 15s since boot+10m) and a direct contributor to the 0073 lane-4
// soak's vacuous M1 ("presence=0, ZERO workspaces activated").
//
// The pin: two POSTs straddling a token-file swap must carry the NEW
// token on the second.

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/lenaxia/llmsafespaces/cmd/workspace-agentd/sessionstate"
	"github.com/lenaxia/llmsafespaces/pkg/agent/opencode"
	"go.uber.org/zap"
)

func TestPlatformPresenceSink_RotatedTokenReachesWire(t *testing.T) {
	var mu sync.Mutex
	bearers := []string{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		bearers = append(bearers, r.Header.Get("Authorization"))
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	t.Cleanup(srv.Close)

	current := "token-v1"
	sink := &platformPresenceSink{
		client: opencode.NewLoopbackClient(srv.URL, ""),
		resolveToken: func() (string, error) {
			mu.Lock()
			defer mu.Unlock()
			return current, nil
		},
		workspaceID: "ws-rot",
		instance:    "rot-test",
		harness:     "pi",
		logger:      zap.NewNop(),
	}

	if err := sink.PublishChannel(t.Context(), 1); err != nil {
		t.Fatalf("first beat: %v", err)
	}
	mu.Lock()
	current = "token-v2" // the kubelet rotated the projected token
	mu.Unlock()
	if err := sink.PublishChannel(t.Context(), 1); err != nil {
		t.Fatalf("second beat: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(bearers) != 2 {
		t.Fatalf("expected 2 beats, got %d (%v)", len(bearers), bearers)
	}
	if bearers[0] != "Bearer token-v1" || bearers[1] != "Bearer token-v2" {
		t.Fatalf("the rotated token must reach the wire on the second beat: %v", bearers)
	}
}

// TestPlatformPresenceSink_PresenceRowsRideRotation covers the rows
// leg with the same swap (PublishPresence shares post()).
func TestPlatformPresenceSink_PresenceRowsRideRotation(t *testing.T) {
	var mu sync.Mutex
	bearers := []string{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		bearers = append(bearers, r.Header.Get("Authorization"))
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	t.Cleanup(srv.Close)

	current := "r1"
	sink := &platformPresenceSink{
		client:       opencode.NewLoopbackClient(srv.URL, ""),
		resolveToken: func() (string, error) { return current, nil },
		workspaceID:  "ws-rot",
		instance:     "rot-test",
		harness:      "pi",
		logger:       zap.NewNop(),
	}
	rows := []sessionstate.PresenceRow{{SessionID: "s1", State: sessionstate.PresenceStateMidTurn}}
	if err := sink.PublishPresence(t.Context(), rows); err != nil {
		t.Fatalf("rows post: %v", err)
	}
	current = "r2"
	if err := sink.PublishPresence(t.Context(), rows); err != nil {
		t.Fatalf("rows post after rotation: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(bearers) != 2 || bearers[1] != "Bearer r2" {
		t.Fatalf("the rotated token must reach the wire: %v", bearers)
	}
}

// TestPlatformPresenceSink_GenerationOnEveryPost pins the harness
// generation fields (migration 000074, tsk-olive-drifter-verifies):
// both the channel beat and the rows post carry the current generation
// and its age; with no generation observed, neither field is sent (the
// board reads NULL as no evidence).
func TestPlatformPresenceSink_GenerationOnEveryPost(t *testing.T) {
	var mu sync.Mutex
	var bodies []presenceWireBody
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var b presenceWireBody
		if err := json.NewDecoder(r.Body).Decode(&b); err != nil {
			t.Errorf("decode: %v", err)
		}
		mu.Lock()
		bodies = append(bodies, b)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	t.Cleanup(srv.Close)
	t.Cleanup(presenceGeneration.clear)

	sink := &platformPresenceSink{
		client:       opencode.NewLoopbackClient(srv.URL, ""),
		resolveToken: func() (string, error) { return "tok", nil },
		workspaceID:  "ws-gen",
		instance:     "gen-test",
		harness:      "opencode",
		logger:       zap.NewNop(),
	}
	presenceGeneration.clear()
	if err := sink.PublishChannel(t.Context(), 1); err != nil {
		t.Fatalf("beat: %v", err)
	}
	presenceGeneration.set("gen:test", time.Now().Add(-90*time.Second))
	if err := sink.PublishChannel(t.Context(), 1); err != nil {
		t.Fatalf("beat: %v", err)
	}
	rows := []sessionstate.PresenceRow{{SessionID: "s1", State: sessionstate.PresenceStateIdle}}
	if err := sink.PublishPresence(t.Context(), rows); err != nil {
		t.Fatalf("rows: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(bodies) != 3 {
		t.Fatalf("expected 3 posts, got %d", len(bodies))
	}
	if bodies[0].Channel.HarnessGeneration != "" || bodies[0].Channel.HarnessGenerationUptimeSeconds != nil {
		t.Fatalf("no generation observed: neither field may be sent: %+v", bodies[0].Channel)
	}
	for i, b := range bodies[1:] {
		if b.Channel.HarnessGeneration != "gen:test" {
			t.Fatalf("post %d: generation %q, want gen:test", i+1, b.Channel.HarnessGeneration)
		}
		if up := b.Channel.HarnessGenerationUptimeSeconds; up == nil || *up < 89 || *up > 120 {
			t.Fatalf("post %d: generation age must be the generation's own (~90s): %v", i+1, up)
		}
	}
}
