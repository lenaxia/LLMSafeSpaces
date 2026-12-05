// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

// pi_bridge_wire_test.go — pins the S4 wire contract at the bridge:
// the HTTP body of a session RPC call is the child's VERBATIM response
// record — the full {"type":"response","id","command","success",
// "data"} envelope — not the envelope's data member. The API-side
// transport (pkg/agent/pi/transport.go, piCallResult) decodes the
// envelope, and the recorded driftgate fixtures carry it; a bare-data
// body decodes as {success:false, error:""} so every command surfaces
// as "pi command get_state failed: unknown error" — the 2026-12-05 pi
// session-create incident (the bridge consumed the envelope and wrote
// only rec.Data to the wire).

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"go.uber.org/zap"

	"github.com/lenaxia/llmsafespaces/pkg/agentd"
)

func TestPiBridgeRPCReturnsFullResponseEnvelope(t *testing.T) {
	withTestLogger(t)
	fixture := t.TempDir()
	cfg := piFakeBaseConfig(t, fixture)
	agg := newPiStateAggregator()
	sup := &piSupervisor{
		log:       zap.NewNop(),
		policy:    newProcessPerSessionPolicy(cfg, zap.NewNop(), agg),
		agg:       agg,
		cfg:       cfg,
		pollEvery: time.Hour,
	}
	b := newPiBridge(sup, "test-bridge-pw")
	handler := b.handler()

	sid := "envelopetest1"
	createReq := httptest.NewRequest(http.MethodPost, "/v1/pi/sessions/"+sid, strings.NewReader("{}"))
	createReq.SetBasicAuth(agentd.AuthUsername, "test-bridge-pw")
	createRec := httptest.NewRecorder()
	handler.ServeHTTP(createRec, createReq)
	require.Equal(t, http.StatusCreated, createRec.Code, "session create must spawn the child")

	rpcReq := httptest.NewRequest(http.MethodPost, "/v1/pi/sessions/"+sid+"/rpc", strings.NewReader(`{"type":"get_state"}`))
	rpcReq.SetBasicAuth(agentd.AuthUsername, "test-bridge-pw")
	rpcRec := httptest.NewRecorder()
	handler.ServeHTTP(rpcRec, rpcReq)
	require.Equal(t, http.StatusOK, rpcRec.Code)

	var env struct {
		Type    string          `json:"type"`
		Command string          `json:"command"`
		Success *bool           `json:"success"`
		Data    json.RawMessage `json:"data"`
	}
	require.NoError(t, json.Unmarshal(rpcRec.Body.Bytes(), &env), "body must be one JSON object")
	require.Equal(t, "response", env.Type, "the child's response record carries type=response")
	require.Equal(t, "get_state", env.Command)
	require.NotNil(t, env.Success, "the envelope's success verdict must cross the wire")
	require.True(t, *env.Success, "the child answered success; the bridge must carry the verdict")
	require.NotEmpty(t, env.Data, "the envelope's data member must cross the wire")

	// The failure verdict must cross VERBATIM too: the child's error
	// text rides the envelope's error field, and the API transport
	// surfaces it — not the "unknown error" placeholder a bare body
	// decodes to. The fake's default branch answers unknown commands
	// with success=false, "unknown command <type>".
	failReq := httptest.NewRequest(http.MethodPost, "/v1/pi/sessions/"+sid+"/rpc", strings.NewReader(`{"type":"no_such_command"}`))
	failReq.SetBasicAuth(agentd.AuthUsername, "test-bridge-pw")
	failRec := httptest.NewRecorder()
	handler.ServeHTTP(failRec, failReq)
	require.Equal(t, http.StatusOK, failRec.Code, "a failed command is a 200 envelope, not a bridge error")
	var failEnv struct {
		Type    string `json:"type"`
		Command string `json:"command"`
		Success *bool  `json:"success"`
		Error   string `json:"error"`
	}
	require.NoError(t, json.Unmarshal(failRec.Body.Bytes(), &failEnv))
	require.Equal(t, "response", failEnv.Type)
	require.Equal(t, "no_such_command", failEnv.Command)
	require.NotNil(t, failEnv.Success)
	require.False(t, *failEnv.Success)
	require.Equal(t, "unknown command no_such_command", failEnv.Error, "the child's error text must cross the wire verbatim")
}

// TestPiBridgeControlRPCReturnsFullResponseEnvelope pins the control
// path's wire contract — the same dumb-pipe shape as the session RPC
// (the ephemeral --no-session child's response envelope, verbatim).
func TestPiBridgeControlRPCReturnsFullResponseEnvelope(t *testing.T) {
	withTestLogger(t)
	fixture := t.TempDir()
	cfg := piFakeBaseConfig(t, fixture)
	agg := newPiStateAggregator()
	sup := &piSupervisor{
		log:       zap.NewNop(),
		policy:    newProcessPerSessionPolicy(cfg, zap.NewNop(), agg),
		agg:       agg,
		cfg:       cfg,
		pollEvery: time.Hour,
	}
	b := newPiBridge(sup, "test-bridge-pw")
	handler := b.handler()

	req := httptest.NewRequest(http.MethodPost, "/v1/pi/control/rpc", strings.NewReader(`{"type":"get_state"}`))
	req.SetBasicAuth(agentd.AuthUsername, "test-bridge-pw")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code)

	var env struct {
		Type    string          `json:"type"`
		Command string          `json:"command"`
		Success *bool           `json:"success"`
		Data    json.RawMessage `json:"data"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &env), "body must be one JSON object")
	require.Equal(t, "response", env.Type, "the control child's response record carries type=response")
	require.Equal(t, "get_state", env.Command)
	require.NotNil(t, env.Success, "the envelope's success verdict must cross the wire")
	require.True(t, *env.Success)
	require.NotEmpty(t, env.Data)
}
