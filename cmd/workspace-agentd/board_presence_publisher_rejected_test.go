// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

// board_presence_publisher_rejected_test.go — tsk-salted-shanty-stencils:
// the platform validates presence rows individually, so a 200 may name
// refused rows. The sink must log each refusal and convey the refused
// set as a typed partial outcome (sessionstate.PresencePartialError) so
// the publisher commits only the landed rows; a 200 without rejections
// (or a body that does not parse) is plain success and logs nothing.

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/lenaxia/llmsafespaces/cmd/workspace-agentd/sessionstate"
	"github.com/lenaxia/llmsafespaces/pkg/agent/opencode"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"
)

func newRejectedTestSink(t *testing.T, body string) (*platformPresenceSink, *observer.ObservedLogs) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	core, logs := observer.New(zapcore.WarnLevel)
	return &platformPresenceSink{
		client:       opencode.NewLoopbackClient(srv.URL, ""),
		resolveToken: func() (string, error) { return "tok", nil },
		workspaceID:  "ws-rej",
		instance:     "rej-test",
		harness:      sessionstate.PresenceHarnessOpencode,
		logger:       zap.New(core),
	}, logs
}

func rejectedTestRows() []sessionstate.PresenceRow {
	now := time.Now()
	return []sessionstate.PresenceRow{
		{SessionID: "s-ok", State: sessionstate.PresenceStateIdle, StateSince: now},
		{SessionID: "s-bad", State: sessionstate.PresenceStateIdle, StateSince: now},
	}
}

func TestPlatformPresenceSink_RejectedRowsAreAPartialOutcome(t *testing.T) {
	sink, logs := newRejectedTestSink(t,
		`{"published":1,"rejected":[{"index":1,"sessionId":"s-bad","error":"board: presence row state outside vocabulary"}],"workspaceId":"ws-rej"}`)
	err := sink.PublishPresence(t.Context(), rejectedTestRows())
	var pe *sessionstate.PresencePartialError
	if !errors.As(err, &pe) {
		t.Fatalf("a 200 naming refused rows must be a PresencePartialError, got %v", err)
	}
	if len(pe.Refused) != 1 || pe.Refused[1] != "board: presence row state outside vocabulary" {
		t.Fatalf("refused set %v, want {1: the refusal}", pe.Refused)
	}
	entries := logs.All()
	if len(entries) != 1 {
		t.Fatalf("want one warn per refused row, got %d", len(entries))
	}
	f := entries[0].ContextMap()
	if f["index"] != int64(1) || f["session"] != "s-bad" || f["error"] != "board: presence row state outside vocabulary" {
		t.Fatalf("the warn must name index/session/error, got %v", f)
	}
}

func TestPlatformPresenceSink_NoRejectionsIsPlainSuccess(t *testing.T) {
	for name, body := range map[string]string{
		"empty rejected":    `{"published":2,"rejected":[],"workspaceId":"ws-rej"}`,
		"no rejected field": `{"published":2,"workspaceId":"ws-rej"}`,
		"malformed body":    `not json`,
	} {
		t.Run(name, func(t *testing.T) {
			sink, logs := newRejectedTestSink(t, body)
			if err := sink.PublishPresence(t.Context(), rejectedTestRows()); err != nil {
				t.Fatalf("a 200 without rejections is success, got %v", err)
			}
			if n := logs.Len(); n != 0 {
				t.Fatalf("a 200 without rejections logs nothing, got %d entries", n)
			}
		})
	}
}
