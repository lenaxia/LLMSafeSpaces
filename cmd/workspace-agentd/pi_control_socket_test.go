// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

// pi_control_socket_test.go — #2261's direct pins over the pi arm's
// production control-socket construction (newPiControlSocketServer):
// the upload round trip (the issue's reproduction — a file upload to
// a pi session, end to end through the real dispatch, engine, and TCP
// socket) and the script-exec env construction (the #1878 "same
// environment the sessions run" ruling, pi edition).

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// TestPiControlSocketUploadApplyRoundTrip is the #2261 reproduction,
// inverted: through the pi supervisor's PRODUCTION control-server
// construction, a staged upload applies to the destination and the ack
// carries the applied flag and path — the same integration shape
// TestUploadApplySocketRoundTrip pins for the bare server, driven here
// through newPiControlSocketServer so the pin fails on any shape that
// reverts the pi wiring to a bare newControlSocketServer (the engine
// would be nil and every upload_apply answer "upload_apply engine
// unwired").
func TestPiControlSocketUploadApplyRoundTrip(t *testing.T) {
	e, staging, uploads, _ := applyEngineFixture(t, 1<<40)
	_ = stageTestObject(t, staging, testUploadID, "hello")

	sup := &piSupervisor{agg: newPiStateAggregator(), cfg: piSpawnConfig{AgentDir: t.TempDir()}}
	srv, err := newPiControlSocketServer("127.0.0.1:0", sup, e)
	require.NoError(t, err)
	go srv.serve()
	defer func() { _ = srv.close() }()

	c := newControlClient(srv.ln.Addr().String())
	res, aerr := c.UploadApply(context.Background(), uploadApplyRequest{
		UploadID: testUploadID, StagedName: testUploadID,
		Size: 5, SHA256: applyTestDigest(t, "hello"), TargetName: "notes.txt",
	})
	if aerr != nil {
		t.Fatalf("pi upload round trip: %+v", aerr)
	}
	if !res.Applied || res.Path == "" {
		t.Fatalf("pi upload ack: %+v", res)
	}
	if _, err := os.Stat(filepath.Join(uploads, testUploadID+"-notes.txt")); err != nil {
		t.Fatalf("pi upload destination object must exist: %v", err)
	}

	// The typed error leg rides the same wire on the pi arm.
	_, aerr = c.UploadApply(context.Background(), uploadApplyRequest{
		UploadID: "99999999-9999-4999-8999-999999999999", StagedName: "99999999-9999-4999-8999-999999999999",
		Size: 5, SHA256: applyTestDigest(t, "hello"), TargetName: "notes.txt",
	})
	if aerr == nil || aerr.Code != "staged_missing" {
		t.Fatalf("pi upload error leg: %+v", aerr)
	}
}

// TestPiControlSocketHelloNamesSupervisor pins the supervisorNamer
// capability on the pi arm (#2261 review round, the style finding):
// hello's self-identification must name the SERVING harness — a pi
// pod's control socket says "supervise-pi", not the pre-#2261
// hardcoded opencode name (the one-harness lie the parity gate now
// holds structurally: see the hello arm check in the gate's method
// drive).
func TestPiControlSocketHelloNamesSupervisor(t *testing.T) {
	sup := &piSupervisor{agg: newPiStateAggregator(), cfg: piSpawnConfig{AgentDir: t.TempDir()}}
	srv, err := newPiControlSocketServer("127.0.0.1:0", sup, uploadApplyEngineFromEnv())
	require.NoError(t, err)
	go srv.serve()
	defer func() { _ = srv.close() }()

	c := newControlClient(srv.ln.Addr().String())
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	hello, err := c.Hello(ctx)
	if err != nil {
		t.Fatalf("pi hello: %v", err)
	}
	require.Equal(t, "supervise-pi", hello.Supervisor, "hello must name the serving harness arm")
}

// TestPiScriptExecEnv_MirrorsChildParentBlock pins the script-exec
// engine's child env on the pi arm (#1878: script children run with
// the SAME environment construction the pi session children run —
// the shared piChildParentEnv parent block + the live spawn delta, so
// interpreters, PATH tools, and the secrets-env resolve identically,
// and the bridge password NEVER reaches script children (the pi
// boundary doctrine: no child but the bridge sees the workspace
// credential).
func TestPiScriptExecEnv_MirrorsChildParentBlock(t *testing.T) {
	// Stage the boundary: the supervisor process env carries the
	// password; the delta carries a delivered secret.
	t.Setenv("OPENCODE_SERVER_PASSWORD", "pi-script-env-boundary-secret")

	agentDir := t.TempDir()
	sup := &piSupervisor{agg: newPiStateAggregator(), cfg: piSpawnConfig{AgentDir: agentDir}}
	// The delta keys are chosen for what they pin: PARITY_DELTA_TOKEN
	// is absent from every parent env (its landing proves the delta
	// rides); PI_CODING_AGENT_DIR is IN the parent block (its delta
	// entry must LOSE — parent-wins r1, platform vars are not
	// overridable by user secrets).
	sup.coreOrInit().SetSpawnEnv(map[string]string{
		"PARITY_DELTA_TOKEN":  "delivered-to-script-children",
		"PI_CODING_AGENT_DIR": "/delta-must-not-win",
	})
	srv, err := newPiControlSocketServer("127.0.0.1:0", sup, uploadApplyEngineFromEnv())
	require.NoError(t, err)
	defer func() { _ = srv.close() }()
	require.NotNil(t, srv.scriptExec, "the pi control server must wire the script-exec engine")

	env := strings.Join(srv.scriptExec.childEnv(), "\n")
	require.Contains(t, env, "PI_CODING_AGENT_DIR="+agentDir, "the pi session parent block (agent dir) must ride the script env")
	require.NotContains(t, env, "PI_CODING_AGENT_DIR=/delta-must-not-win", "parent-wins (r1): a delta entry for a parent-block key must lose")
	require.Contains(t, env, "PARITY_DELTA_TOKEN=delivered-to-script-children", "the live spawn delta must ride the script env (the #2245 delivery)")
	require.NotContains(t, env, "pi-script-env-boundary-secret", "the bridge password must never reach script children (the pi boundary)")
	require.NotContains(t, env, "OPENCODE_SERVER_PASSWORD=", "no OPENCODE_SERVER_PASSWORD pair may survive the parent block filter")
}

// TestPiControlSocketServesHarnessStatus pins the S5 capability that
// stays deliberately pi-only (the parity gate's ledger entry): the pi
// construction serves the aggregator snapshot over harness_status.
func TestPiControlSocketServesHarnessStatus(t *testing.T) {
	sup := &piSupervisor{agg: newPiStateAggregator(), cfg: piSpawnConfig{AgentDir: t.TempDir()}}
	sup.agg.cell("sess-parity-pin")
	srv, err := newPiControlSocketServer("127.0.0.1:0", sup, uploadApplyEngineFromEnv())
	require.NoError(t, err)
	go srv.serve()
	defer func() { _ = srv.close() }()

	c := newControlClient(srv.ln.Addr().String())
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	res, err := c.call(ctx, "harness_status", map[string]any{})
	if err != nil {
		t.Fatalf("pi harness_status: %v", err)
	}
	if res == nil {
		t.Fatal("pi harness_status must answer a result map")
	}
}
