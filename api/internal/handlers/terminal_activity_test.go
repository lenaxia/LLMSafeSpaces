// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package handlers

import (
	"io"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"k8s.io/client-go/tools/remotecommand"
)

// terminal_activity_test.go — settings audit S3 / F4: a user working only
// in the web terminal is using the pod. Terminal input frames record
// workspace activity (rate-limited per connection); resize frames and
// output do not.

type fakeActivityRecorder struct {
	mu  sync.Mutex
	ids []string
}

func (f *fakeActivityRecorder) RecordActivity(workspaceID string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.ids = append(f.ids, workspaceID)
}

func (f *fakeActivityRecorder) recorded() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.ids...)
}

// runTerminalInputs drives n input frames through the real bridge; the
// script reads every byte before exiting, so every frame was handled.
func runTerminalInputs(t *testing.T, h *terminalWSHarness, inputs []string) {
	t.Helper()
	total := 0
	for _, in := range inputs {
		total += len(in)
	}
	h.exec.script = func(opts remotecommand.StreamOptions) error {
		buf := make([]byte, total)
		_, err := io.ReadFull(opts.Stdin, buf)
		return err
	}

	ticket := requestTerminalTicket(t, h.server.URL, "ws-1")
	conn, resp, err := dialTerminalWS(t, h.server, "ws-1", "?ticket="+ticket)
	require.NoError(t, err)
	require.Equal(t, http.StatusSwitchingProtocols, resp.StatusCode)
	defer func() { _ = conn.Close() }()

	for _, in := range inputs {
		require.NoError(t, conn.WriteJSON(TerminalMessage{Type: "input", Data: in}))
	}
	exit := readWSFrame(t, conn)
	require.Equal(t, "exit", exit.Type)
	require.Equal(t, 0, exit.Code)
}

func TestTerminalWS_InputRecordsActivity(t *testing.T) {
	h := newTerminalWSHarness(t, terminalPod("ws-1-pod", "ws-1"))
	rec := &fakeActivityRecorder{}
	h.handler.SetActivityRecorder(rec)

	runTerminalInputs(t, h, []string{"ls\n"})

	assert.Equal(t, []string{"ws-1"}, rec.recorded(),
		"terminal input is human activity on the workspace")
}

func TestTerminalWS_InputActivityIsRateLimited(t *testing.T) {
	h := newTerminalWSHarness(t, terminalPod("ws-1-pod", "ws-1"))
	rec := &fakeActivityRecorder{}
	h.handler.SetActivityRecorder(rec)

	runTerminalInputs(t, h, []string{"l", "s", "\n", "p", "w", "d", "\n"})

	assert.Equal(t, []string{"ws-1"}, rec.recorded(),
		"keystrokes inside one interval record once, not per frame")
}

func TestTerminalWS_InputActivityRecordsAgainAfterInterval(t *testing.T) {
	h := newTerminalWSHarness(t, terminalPod("ws-1-pod", "ws-1"))
	rec := &fakeActivityRecorder{}
	h.handler.SetActivityRecorder(rec)
	h.handler.activityInterval = time.Nanosecond

	runTerminalInputs(t, h, []string{"a", "b", "c"})

	assert.Len(t, rec.recorded(), 3, "past the interval each input records again")
}

func TestTerminalWS_ResizeDoesNotRecordActivity(t *testing.T) {
	h := newTerminalWSHarness(t, terminalPod("ws-1-pod", "ws-1"))
	rec := &fakeActivityRecorder{}
	h.handler.SetActivityRecorder(rec)
	// The executor consumes the handler's pre-buffered 80x24 at stream
	// entry; until then the handler's 1-slot size buffer is full and a
	// resize read off the socket is DROPPED (terminal.go's non-blocking
	// send) — leaving Next() below blocked forever. The ready frame is
	// the sync point: the client sends its resize only once the stream
	// is running (the TestTerminalWS_Resize_ReachesExecStream shape).
	h.exec.script = func(opts remotecommand.StreamOptions) error {
		if _, err := opts.Stdout.Write([]byte("ready")); err != nil {
			return err
		}
		if size := opts.TerminalSizeQueue.Next(); size == nil {
			return io.ErrUnexpectedEOF
		}
		return nil
	}

	ticket := requestTerminalTicket(t, h.server.URL, "ws-1")
	conn, resp, err := dialTerminalWS(t, h.server, "ws-1", "?ticket="+ticket)
	require.NoError(t, err)
	require.Equal(t, http.StatusSwitchingProtocols, resp.StatusCode)
	defer func() { _ = conn.Close() }()

	ready := readWSFrame(t, conn)
	require.Equal(t, "output", ready.Type)
	require.Equal(t, "ready", ready.Data)

	require.NoError(t, conn.WriteJSON(TerminalMessage{Type: "resize", Cols: 100, Rows: 30}))
	exit := readWSFrame(t, conn)
	require.Equal(t, "exit", exit.Type)
	require.Equal(t, 0, exit.Code)

	assert.Empty(t, rec.recorded(), "a window resize is not user activity")
}

func TestTerminalWS_NoRecorderIsInert(t *testing.T) {
	h := newTerminalWSHarness(t, terminalPod("ws-1-pod", "ws-1"))

	runTerminalInputs(t, h, []string{"ls\n"})
}
