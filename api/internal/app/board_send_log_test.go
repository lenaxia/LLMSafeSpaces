// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package app

// board_send_log_test.go — review r4 (tsk-outland-yoke-covers): the
// board's sends ride the BARE harness router (not the systemnotices
// wrapper whose "prompt send" line the proxy handler's sends log
// through), so boardResolvingSender.Send is their info-log chokepoint.
// These pins capture the real slog output of a board wake and a HALT
// directive delivered through the production sender and assert the
// envelope's origin and event id ride the info line.

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/api/internal/services/boardsubwake"
	"github.com/lenaxia/llmsafespaces/pkg/board"
	"github.com/lenaxia/llmsafespaces/pkg/session"
)

// syncBuffer is a goroutine-safe log sink (directive delivery is detached).
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) lines() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return strings.Split(strings.TrimSpace(b.buf.String()), "\n")
}

// captureSlog swaps the default slog logger for a JSON one writing to a
// buffer (info level) for the test's duration.
func captureSlog(t *testing.T) *syncBuffer {
	t.Helper()
	buf := &syncBuffer{}
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(buf, &slog.HandlerOptions{Level: slog.LevelInfo})))
	t.Cleanup(func() { slog.SetDefault(prev) })
	return buf
}

// promptSendLine returns the decoded "prompt send" line for sessionID.
func promptSendLine(buf *syncBuffer, sessionID string) map[string]any {
	for _, l := range buf.lines() {
		var m map[string]any
		if json.Unmarshal([]byte(l), &m) != nil {
			continue
		}
		if m["msg"] == "prompt send" && m["session"] == sessionID {
			return m
		}
	}
	return nil
}

func TestBoardSend_WakeLogsOriginAndEventIDAtInfo(t *testing.T) {
	buf := captureSlog(t)
	stub := newStubOpencode(t)
	sender := newBoardTestSender(newBoardCommsAdapter(t, stub.Server))

	rec := boardsubwake.Record{
		EventID: "evt-log-1", Event: "failed", EntityKind: "task", EntityShortID: "tsk-log-pin",
		From: "in_progress", To: "failed", CreatedAt: time.Now().UTC(),
	}
	_, err := sender.Send(context.Background(), "user-1", "ws-1", "ses_wake_log", composeBoardWake(rec), session.SendOpts{})
	require.NoError(t, err)

	line := promptSendLine(buf, "ses_wake_log")
	require.NotNil(t, line, "the board send logs a 'prompt send' info line: %v", buf.lines())
	assert.Equal(t, "INFO", line["level"])
	assert.Equal(t, "board", line["path"])
	assert.Equal(t, "board_wake", line["origin"])
	assert.Equal(t, "evt-log-1", line["event_id"])
	assert.Equal(t, componentBoardWake, line["component"])
	assert.NotEmpty(t, line["queued_at"])
}

func TestBoardSend_DirectiveLogsOriginAndAuditIDAtInfo(t *testing.T) {
	buf := captureSlog(t)
	stub := newStubOpencode(t)
	scope := &stubScope{}
	messenger := newBoardMessenger(scope.resolve, newBoardTestSender(newBoardCommsAdapter(t, stub.Server)))

	require.NoError(t, messenger(context.Background(), "ses_directive_log",
		board.Directive{Kind: board.DirectiveHalt, TaskShortID: wireShortID, AuditID: "dir-log-1"}))

	var line map[string]any
	require.Eventually(t, func() bool {
		line = promptSendLine(buf, "ses_directive_log")
		return line != nil
	}, 5*time.Second, 20*time.Millisecond, "the detached directive send logs a 'prompt send' info line")
	assert.Equal(t, "pause_directive", line["origin"])
	assert.Equal(t, "dir-log-1", line["event_id"], "the audit id is the directive's event id")
}
