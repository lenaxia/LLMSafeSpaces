// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package pi

// abort_requeue_test.go — tsk-level-seasoning-seizes: Abort's drain and
// re-queue preserve every queued message, in order, exactly once.
//
// queueModel is a small pi stand-in that follows pi 1.10.0's queue
// semantics (packages/coding-agent/src/core/agent-session.ts):
//   - a prompt sent while a run streams is queued (followUp), else it
//     starts a run and its user entry is persisted at once;
//   - follow_up always queues (an idle agent holds it for the next run);
//   - clear_queue empties both queues and returns their texts;
//   - abort ends the run (agent_settled aborted) and leaves the queue
//     alone: an aborted run does not continue queued messages
//     (_startRun's `while (!this._agentRunAbortRequested)`);
//   - the queue is in-memory: a child restart starts it empty;
//   - finishRun delivers the queued messages one by one (each persisted
//     as a user entry) and settles.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sync"
	"testing"
	"time"

	"github.com/lenaxia/llmsafespaces/pkg/session"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
)

type queueModel struct {
	mu         sync.Mutex
	gen        int
	streaming  bool
	steering   []string
	followUp   []string
	transcript []string // persisted user entries, in order
	commands   []string
	// before runs (unlocked) ahead of a command; it may mutate the
	// model (a racing send, a restart).
	before func(m *queueModel, gen int, cmd string)
	// fail makes a command fail (nil: no failure).
	fail func(gen int, cmd string) error
}

func (m *queueModel) Session(_ context.Context, _, _, _ string) (SessionClient, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return &queueModelClient{m: m, gen: m.gen}, nil
}

func (m *queueModel) CreateSession(ctx context.Context, u, w, s string) (SessionClient, error) {
	return m.Session(ctx, u, w, s)
}
func (m *queueModel) Control(ctx context.Context, u, w string) (SessionClient, error) {
	return m.Session(ctx, u, w, "")
}
func (m *queueModel) ListSessionFiles(context.Context, string, string) ([]SessionFileMeta, error) {
	return nil, nil
}
func (m *queueModel) OpenSessionFile(context.Context, string, string, string) (io.ReadCloser, error) {
	return nil, errors.New("no file")
}
func (m *queueModel) RemoveSessionFile(context.Context, string, string, string) error { return nil }
func (m *queueModel) Release(context.Context, string, string, string) error           { return nil }

// startRun begins the long turn (a prompt while idle).
func (m *queueModel) startRun(text string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.transcript = append(m.transcript, text)
	m.streaming = true
}

// enqueue is a send landing in pi (a prompt while streaming).
func (m *queueModel) enqueue(text string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.followUp = append(m.followUp, text)
}

// restart is a child restart: a new generation with an empty queue.
func (m *queueModel) restart() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.gen++
	m.streaming = false
	m.steering, m.followUp = nil, nil
}

// finishRun is the run's end: queued messages are delivered in order.
func (m *queueModel) finishRun() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.transcript = append(m.transcript, m.steering...)
	m.transcript = append(m.transcript, m.followUp...)
	m.steering, m.followUp = nil, nil
	m.streaming = false
}

func (m *queueModel) snapshot() (transcript, queue []string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]string(nil), m.transcript...), append(append([]string(nil), m.steering...), m.followUp...)
}

type queueModelClient struct {
	m   *queueModel
	gen int
}

func (c *queueModelClient) Events(ctx context.Context) (<-chan EventRecord, error) {
	ch := make(chan EventRecord)
	go func() { <-ctx.Done(); close(ch) }()
	return ch, nil
}

// EventsNoAttach mirrors Events (the queue model spawns nothing — the
// monitoring surface of the SessionClient contract).
func (c *queueModelClient) EventsNoAttach(ctx context.Context) (<-chan EventRecord, error) {
	return c.Events(ctx)
}

func (c *queueModelClient) Call(ctx context.Context, command map[string]any) (json.RawMessage, error) {
	name, _ := command["type"].(string)
	m := c.m
	if m.before != nil {
		m.before(m, c.gen, name)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.commands = append(m.commands, name)
	if c.gen != m.gen {
		return nil, fmt.Errorf("pi call %q: child exited", name)
	}
	if m.fail != nil {
		if err := m.fail(c.gen, name); err != nil {
			return nil, err
		}
	}
	ok := func(data any) (json.RawMessage, error) {
		return json.Marshal(map[string]any{"type": "response", "command": name, "success": true, "data": data})
	}
	text, _ := command["message"].(string)
	switch name {
	case "clear_queue":
		out := map[string]any{"steering": append([]string{}, m.steering...), "followUp": append([]string{}, m.followUp...)}
		m.steering, m.followUp = nil, nil
		return ok(out)
	case "abort":
		m.streaming = false
		return ok(nil)
	case "follow_up":
		m.followUp = append(m.followUp, text)
		return ok(map[string]any{"disposition": "queued"})
	case "prompt":
		if m.streaming {
			m.followUp = append(m.followUp, text)
			return ok(map[string]any{"disposition": "queued"})
		}
		m.transcript = append(m.transcript, text)
		m.streaming = true
		return ok(map[string]any{"disposition": "started"})
	default:
		return ok(nil)
	}
}

func newQueueModelAdapter(t *testing.T) (*Adapter, *queueModel) {
	t.Helper()
	prev := requeueBackoff
	requeueBackoff = time.Millisecond
	t.Cleanup(func() { requeueBackoff = prev })
	m := &queueModel{}
	return NewAdapter(m, zap.NewNop()), m
}

const qmSession = "qm-session"

// Many messages queued during a long-running turn, then an abort: every
// one is delivered afterwards, in order, exactly once.
func TestAbort_ManyQueuedDuringLongTurn_DeliveredInOrderExactlyOnce(t *testing.T) {
	a, m := newQueueModelAdapter(t)
	m.startRun("long turn")
	var msgs []string
	for i := 0; i < 25; i++ {
		msgs = append(msgs, fmt.Sprintf("queued %02d", i))
		m.enqueue(msgs[i])
	}
	require.NoError(t, a.Abort(context.Background(), "", "", qmSession))
	_, queue := m.snapshot()
	require.Equal(t, msgs, queue, "the abort restores the whole queue, in order")

	// The next wake: a new prompt starts a run; the restored queue
	// follows it.
	_, err := a.SendAsync(context.Background(), "", "", qmSession, "next wake", session.SendOpts{})
	require.NoError(t, err)
	m.finishRun()
	transcript, queue := m.snapshot()
	require.Empty(t, queue)
	require.Equal(t, append([]string{"long turn", "next wake"}, msgs...), transcript,
		"every queued message is delivered after the abort, in order, exactly once")
}

// An abort racing a send: the message lands in pi after the drain and
// before the abort settles. Pre-fix it was left out of the drain and
// ran ahead of the older restored messages; the second drain restores
// it behind them.
func TestAbort_RacingSend_KeepsOrderExactlyOnce(t *testing.T) {
	a, m := newQueueModelAdapter(t)
	m.startRun("long turn")
	m.enqueue("Continue")
	raced := false
	m.before = func(m *queueModel, _ int, cmd string) {
		if cmd == "abort" && !raced {
			raced = true
			m.enqueue("status") // the send lands between the drain and the abort
		}
	}
	require.NoError(t, a.Abort(context.Background(), "", "", qmSession))
	_, queue := m.snapshot()
	require.Equal(t, []string{"Continue", "status"}, queue)

	m.mu.Lock()
	m.streaming = true // the next wake's run
	m.mu.Unlock()
	m.finishRun()
	transcript, _ := m.snapshot()
	require.Equal(t, []string{"long turn", "Continue", "status"}, transcript)
}

// A pi child restart between the drain and the re-queue: the drained
// messages exist only in the adapter. The re-queue must land them in
// the new child (pre-fix it re-used the dead child's client and only
// logged the failures).
func TestAbort_ChildRestartBetweenDrainAndRequeue(t *testing.T) {
	a, m := newQueueModelAdapter(t)
	m.startRun("long turn")
	m.enqueue("Continue")
	m.enqueue("status")
	restarted := false
	m.before = func(m *queueModel, _ int, cmd string) {
		if cmd == "follow_up" && !restarted {
			restarted = true
			m.restart()
		}
	}
	require.NoError(t, a.Abort(context.Background(), "", "", qmSession))
	_, queue := m.snapshot()
	require.Equal(t, []string{"Continue", "status"}, queue, "the new child holds every drained message, in order, once")
}

// An abort that used up the caller's deadline must still restore what
// it drained (pre-fix every follow_up failed fast on the expired
// context and was only logged).
func TestAbort_CallerDeadlineSpentByAbort_StillRestores(t *testing.T) {
	a, m := newQueueModelAdapter(t)
	m.startRun("long turn")
	m.enqueue("Continue")
	m.enqueue("status")
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	m.before = func(_ *queueModel, _ int, cmd string) {
		if cmd == "abort" {
			<-ctx.Done() // the abort waits for a long tool call
		}
	}
	err := a.Abort(ctx, "", "", qmSession)
	require.ErrorIs(t, err, context.DeadlineExceeded, "the abort's own failure is reported")
	_, queue := m.snapshot()
	require.Equal(t, []string{"Continue", "status"}, queue, "the drained messages are restored all the same")
}

// A restore that cannot complete is an error naming every message not
// restored, in order. It is never only logged.
func TestAbort_RequeueFailureIsReturnedWithPendingMessages(t *testing.T) {
	a, m := newQueueModelAdapter(t)
	m.startRun("long turn")
	m.enqueue("Continue")
	m.enqueue("status")
	m.enqueue("third")
	requeued := 0
	m.fail = func(_ int, cmd string) error {
		if cmd != "follow_up" {
			return nil
		}
		if requeued == 0 {
			requeued++
			return nil // "Continue" is restored
		}
		return errors.New("child wedged")
	}
	err := a.Abort(context.Background(), "", "", qmSession)
	var rq *RequeueError
	require.ErrorAs(t, err, &rq)
	require.Equal(t, []string{"status", "third"}, rq.Pending)
}

// Design 0082 MF-F pause-mode abort: the drained messages are handed
// back, not re-queued (a HALT that runs next must not run them). A
// RESUME's Requeue then delivers them in order, exactly once.
func TestAbortHold_HoldsThenRequeueDeliversInOrderOnce(t *testing.T) {
	a, m := newQueueModelAdapter(t)
	m.startRun("long turn")
	m.enqueue("Continue")
	raced := false
	m.before = func(m *queueModel, _ int, cmd string) {
		if cmd == "abort" && !raced {
			raced = true
			m.enqueue("status")
		}
	}
	held, err := a.AbortHold(context.Background(), "", "", qmSession)
	require.NoError(t, err)
	require.Equal(t, []string{"Continue", "status"}, held)
	_, queue := m.snapshot()
	require.Empty(t, queue, "a pause-mode abort leaves nothing queued for the HALT run")

	// HALT runs alone.
	_, err = a.SendAsync(context.Background(), "", "", qmSession, "HALT", session.SendOpts{})
	require.NoError(t, err)
	m.finishRun()

	// RESUME: the held messages go back, then the run delivers them.
	require.NoError(t, a.Requeue(context.Background(), "", "", qmSession, held))
	_, err = a.SendAsync(context.Background(), "", "", qmSession, "RESUME", session.SendOpts{})
	require.NoError(t, err)
	m.finishRun()
	transcript, _ := m.snapshot()
	require.Equal(t, []string{"long turn", "HALT", "RESUME", "Continue", "status"}, transcript)
}

// A failed pause-mode abort leaves the run going, so there is nothing
// to hold: the drained messages are restored at once.
func TestAbortHold_AbortFailureRestores(t *testing.T) {
	a, m := newQueueModelAdapter(t)
	m.startRun("long turn")
	m.enqueue("status")
	m.fail = func(_ int, cmd string) error {
		if cmd == "abort" {
			return errors.New("abort refused")
		}
		return nil
	}
	held, err := a.AbortHold(context.Background(), "", "", qmSession)
	require.Error(t, err)
	require.Empty(t, held)
	_, queue := m.snapshot()
	require.Equal(t, []string{"status"}, queue)
}

// SendForDelivery reports the disposition so the agentd admitter can
// tell a queued (non-durable) acceptance and the bridge's deduped
// answer from a started run.
func TestSendForDelivery_ReportsDisposition(t *testing.T) {
	for _, tc := range []struct {
		arm  string
		want DeliveryDisposition
	}{
		{"queued", DeliveryQueued},
		{"handled", DeliveryHandled},
		{"bridge-deduped", DeliveryDeduped},
		{"bridge-deduped-started", DeliveryDedupedStarted},
	} {
		t.Run(tc.arm, func(t *testing.T) {
			a, ft := newFixtureAdapter(t)
			ft.armDisposition(tc.arm)
			ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
			defer cancel()
			_, got, err := a.SendForDelivery(ctx, fUserID, fWorkspaceID, fixtureSessionID, "hello", session.SendOpts{})
			if tc.want == DeliveryQueued {
				// The queued prompt's settle never comes in the
				// fixture: the wait expires, and the disposition still
				// rides the error (the admitter's held verdict).
				require.Error(t, err)
			} else {
				require.NoError(t, err)
			}
			require.Equal(t, tc.want, got)
		})
	}
	a, _ := newFixtureAdapter(t)
	_, got, err := a.SendForDelivery(context.Background(), fUserID, fWorkspaceID, fixtureSessionID, "hello", session.SendOpts{})
	require.NoError(t, err)
	require.Equal(t, DeliveryStarted, got)
}
