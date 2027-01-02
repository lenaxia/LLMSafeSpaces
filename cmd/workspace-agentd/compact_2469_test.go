// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

// compact_2469_test.go — #2469's born-red pins (#2416's bug-to-pin
// procedure): the detached compaction fire's failure must surface TYPED
// on the session's live surface (the PublishNotice part frame — the
// 429-retry-visibility mechanism), never drown in the sidecar WARN
// alone. TWO swallow sites, both pinned:
//
//   - the opencode busy branch's detached goroutine (compact.go) — the
//     claret-persimmon shape: "scheduled" was already answered, the
//     fire's refusal reached only the log;
//   - the pi boundary watcher's fire (compact_pi_boundary.go) — the
//     same promise-then-WARN shape at the observed idle transition.
//
// The lifecycle pins ride the same emission seam: start → done (the
// frontend indicator's presence/clearance) on every fire path — busy
// detached, pi boundary, and both synchronous idle branches.
//
// BORN-RED: pre-fix these pins BUILD-FAIL (`undefined:
// compactNoticePublisher`) — the emission seam's ABSENCE is the
// swallowed-WARN shape itself (the #2495 build-fail-as-RED precedent).
// Post-fix all green; the A/B is recorded in the worklog.

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	abiv1 "github.com/lenaxia/llmsafespaces/pkg/abi/v1"
	"github.com/lenaxia/llmsafespaces/pkg/agent/opencode"
)

// captureCompactNotices swaps the package emission seam for a capture
// buffer and restores it on cleanup. The returned reader snapshots the
// "sessionID|partId|text" rows published so far (the detached
// goroutines write after the test goroutine returns — read under the
// lock).
func captureCompactNotices(t *testing.T) func() []string {
	t.Helper()
	orig := compactNoticePublisherPtr.Load()
	var mu sync.Mutex
	var got []string
	sink := func(sessionID string, part *abiv1.Part) {
		mu.Lock()
		defer mu.Unlock()
		got = append(got, sessionID+"|"+part.GetId()+"|"+part.GetText())
	}
	compactNoticePublisherPtr.Store(&sink)
	t.Cleanup(func() { compactNoticePublisherPtr.Store(orig) })
	return func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string{}, got...)
	}
}

// noticesWith filters captured rows to one part id.
func noticesWith(rows []string, partID string) []string {
	var out []string
	for _, r := range rows {
		if strings.Contains(r, "|"+partID+"|") {
			out = append(out, r)
		}
	}
	return out
}

// failingSummarizeSeam wraps the real loopback client with a failing
// SessionSummarize — the busy branch's detached fire and the idle
// branch's synchronous fire both drive it, so every swallow site is
// exercised through the real seam surface (nothing else overridden).
type failingSummarizeSeam struct {
	*opencode.Client
	err error
}

func (s failingSummarizeSeam) SessionSummarize(ctx context.Context, sessionID, providerID, modelID string) error {
	return s.err
}

// TestPin_2469_CompactBusyFireFailure_SurfacesTypedNotice — THE
// claret-persimmon shape closed: a busy target's detached fire fails
// AFTER "scheduled" was already answered. Pre-fix the refusal reached
// ONLY the sidecar WARN ('compact: background summarize failed') — the
// user never learned the compaction they requested was dead. Post-fix
// the failure is a typed part frame on the session's live surface
// (compact-start marks the happening, compact-failure carries the
// verbatim error), and the WARN stays as the audit trail.
func TestPin_2469_CompactBusyFireFailure_SurfacesTypedNotice(t *testing.T) {
	f := newFakeAgent245()
	s1 := "ses_busy_fail"
	f.addSession(s1)
	f.busySet[s1] = true
	withAgentServer(t, f.handler(t))
	seam := failingSummarizeSeam{
		Client: opencode.NewLoopbackClient(getAgentAddr(), mcpTestPassword),
		err:    errors.New("summarize failed: 500 upstream"),
	}

	notices := captureCompactNotices(t)

	status, err := compactSession(context.Background(), seam, s1, "p/text")
	require.NoError(t, err, "the busy branch answers scheduled — the fire is detached")
	require.Equal(t, "scheduled", status)

	require.Eventually(t, func() bool {
		rows := notices()
		return len(noticesWith(rows, compactNoticeStart)) > 0 &&
			len(noticesWith(rows, compactNoticeFailure)) > 0
	}, 5*time.Second, 20*time.Millisecond, "the failure must reach the session surface typed, never the WARN alone")

	rows := notices()
	start := noticesWith(rows, compactNoticeStart)
	require.Len(t, start, 1, "the start notice marks the compaction's happening")
	assert.True(t, strings.HasPrefix(start[0], s1+"|"+compactNoticeStart+"|Compacting session history"),
		"the start notice rides the fired session with the happening line, got %q", start[0])

	fails := noticesWith(rows, compactNoticeFailure)
	require.Len(t, fails, 1, "exactly one failure surface per fire")
	assert.True(t, strings.HasPrefix(fails[0], s1+"|"+compactNoticeFailure+"|⚠️ Compaction failed: "),
		"the failure surface names the session and the typed line, got %q", fails[0])
	assert.Contains(t, fails[0], "summarize failed: 500 upstream",
		"the verbatim error rides INTACT — the harness's words are the diagnosis")
	assert.NotContains(t, strings.Join(rows, "\n"), "|"+compactNoticeDone+"|",
		"a failed fire never publishes the completion notice")
}

// TestPin_2469_CompactBusyFireSuccess_PublishesLifecycle — the
// success path's typed lifecycle: start → done, no failure. The
// frontend indicator's presence/clearance channel.
func TestPin_2469_CompactBusyFireSuccess_PublishesLifecycle(t *testing.T) {
	f := newFakeAgent245()
	s1 := "ses_busy_ok"
	f.addSession(s1)
	f.busySet[s1] = true
	withAgentServer(t, f.handler(t))
	seam := opencode.NewLoopbackClient(getAgentAddr(), mcpTestPassword)

	notices := captureCompactNotices(t)

	status, err := compactSession(context.Background(), seam, s1, "p/text")
	require.NoError(t, err)
	require.Equal(t, "scheduled", status)

	require.Eventually(t, func() bool {
		rows := notices()
		return len(noticesWith(rows, compactNoticeStart)) > 0 &&
			len(noticesWith(rows, compactNoticeDone)) > 0
	}, 5*time.Second, 20*time.Millisecond, "the success lifecycle is start → done")

	rows := notices()
	assert.Empty(t, noticesWith(rows, compactNoticeFailure),
		"a successful fire never publishes the failure surface")
}

// TestPin_2469_CompactIdleFailure_SurfacesTypedNotice — the idle
// branch's synchronous fire fails: the caller gets the typed error
// return, AND the session surface gets the failure notice (every OTHER
// watcher of the session — the other tabs, the MCP operator — sees the
// typed fact too; the caller alone was the pre-fix reach).
func TestPin_2469_CompactIdleFailure_SurfacesTypedNotice(t *testing.T) {
	f := newFakeAgent245()
	s1 := "ses_idle_fail"
	f.addSession(s1)
	withAgentServer(t, f.handler(t))
	seam := failingSummarizeSeam{
		Client: opencode.NewLoopbackClient(getAgentAddr(), mcpTestPassword),
		err:    errors.New("summarize failed: 429 quota"),
	}

	notices := captureCompactNotices(t)

	_, err := compactSession(context.Background(), seam, s1, "p/text")
	require.Error(t, err, "the idle branch fails the caller typed")

	require.Eventually(t, func() bool {
		rows := notices()
		return len(noticesWith(rows, compactNoticeStart)) > 0 &&
			len(noticesWith(rows, compactNoticeFailure)) > 0
	}, 5*time.Second, 20*time.Millisecond, "the idle fire's failure lands typed on the surface too")

	assert.Contains(t, noticesWith(notices(), compactNoticeFailure)[0], "summarize failed: 429 quota",
		"the verbatim error rides intact")
}

// TestPin_2469_PiBoundaryFireFailure_SurfacesTypedNotice — the pi
// boundary watcher's fire is the SECOND swallow site: the watcher
// already waited out the boundary, the caller already holds
// "scheduled", and a failed fire reached only the WARN. The typed
// failure notice closes it. The success arm pins the same watcher's
// start → done lifecycle.
func TestPin_2469_PiBoundaryFireFailure_SurfacesTypedNotice(t *testing.T) {
	sid := "pi-session-2469"

	// Failure arm: the fire refuses at the observed idle transition.
	notices := captureCompactNotices(t)
	wFail := piBoundaryWatcher{
		status: func(context.Context) (map[string]string, error) {
			return map[string]string{sid: "idle"}, nil
		},
		fresh: func(context.Context) (map[string]string, error) {
			return map[string]string{sid: "idle"}, nil
		},
		fire: func(context.Context) error {
			return errors.New("pi: compact refused: the harness rejected the command")
		},
	}
	require.True(t, wFail.pollOnce(context.Background(), sid, log),
		"a failed fire ends the watch (the queue does not retry)")
	fails := noticesWith(notices(), compactNoticeFailure)
	require.Len(t, fails, 1, "the pi fire's failure surfaces typed — never the WARN alone")
	assert.True(t, strings.HasPrefix(fails[0], sid+"|"+compactNoticeFailure+"|⚠️ Compaction failed: pi: compact refused"),
		"the verbatim refusal rides intact, got %q", fails[0])

	// Success arm: the same watcher's fire completing publishes the
	// start → done lifecycle (the indicator's clearance channel).
	before := len(notices())
	wOK := piBoundaryWatcher{
		status: func(context.Context) (map[string]string, error) {
			return map[string]string{sid: "idle"}, nil
		},
		fresh: func(context.Context) (map[string]string, error) {
			return map[string]string{sid: "idle"}, nil
		},
		fire: func(context.Context) error { return nil },
	}
	require.True(t, wOK.pollOnce(context.Background(), sid, log))
	rows := notices()[before:]
	assert.Len(t, noticesWith(rows, compactNoticeStart), 1, "the start notice marks the happening")
	assert.Len(t, noticesWith(rows, compactNoticeDone), 1, "the done notice clears the indicator")
	assert.Empty(t, noticesWith(rows, compactNoticeFailure), "success never publishes failure")
}
