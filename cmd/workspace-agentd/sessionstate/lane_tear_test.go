// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package sessionstate_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/lenaxia/llmsafespaces/cmd/workspace-agentd/sessionstate"
	abiv1 "github.com/lenaxia/llmsafespaces/pkg/abi/v1"
)

// lane_tear_test.go — the 2026-12-14 incident's born-red pins
// (tsk-quaint-lumber-snorts): the agentd↔API usagestream lane tore
// mid-turn (`protocol error: incomplete envelope: unexpected EOF`) and
// the API side logged it while THE POD THAT OWNED THE STREAM logged
// NOTHING — the owning pod was blind to its own failure, and diagnosis
// required cross-pod log correlation. The pins hold the owning pod to
// its own eyes:
//
//   - AC1: an injected lane tear produces ONE ERROR log carrying the
//     lane identity, the protocol error VERBATIM, the affected
//     sessions, and the reconnect expectation (the reconnect outcome's
//     protocol-determined posture at tear time).
//   - AC2: the tear + re-establishment are one correlated log pair —
//     the reconnect leg carries the SAME lane_event_id as the tear leg.
//   - AC3: pre-fix silence reddens every leg (the tear ERROR never
//     existed on the owning pod; the pair did not exist).
//
// The injected tear is the incident class itself: the client's request
// context is canceled mid-lane, which is exactly what the server-side
// net/http layer observes when the peer vanishes mid-envelope — the
// wire's client-side label ("protocol error: incomplete envelope:
// unexpected EOF") and the server-side label ("context canceled") are
// the two ends of the same tear, each logged verbatim on its own pod.

const (
	laneTearWait = 5 * time.Second
	laneTearPoll = 20 * time.Millisecond
)

// fieldStrings normalizes an observer ContextMap array value — zap
// array fields marshal through MapObjectEncoder to []any, never
// []string.
func fieldStrings(v any) []string {
	switch t := v.(type) {
	case []string:
		return t
	case []any:
		out := make([]string, 0, len(t))
		for _, x := range t {
			s, _ := x.(string)
			out = append(out, s)
		}
		return out
	}
	return nil
}

// waitLaneLog polls the observer for ONE entry at the given level whose
// message contains needle and whose fields satisfy check (a second
// poller may co-exist — snapshots are non-consuming).
func waitLaneLog(t *testing.T, logs *observer.ObservedLogs, lvl zapcore.Level, needle string, check func(observer.LoggedEntry) bool) observer.LoggedEntry {
	t.Helper()
	deadline := time.Now().Add(laneTearWait)
	for time.Now().Before(deadline) {
		for _, e := range logs.All() {
			if e.Level == lvl && strings.Contains(e.Message, needle) && check(e) {
				return e
			}
		}
		time.Sleep(laneTearPoll)
	}
	t.Fatalf("no %s log containing %q arrived within %s (the owning pod went blind again — the pin is red)", lvl, needle, laneTearWait)
	return observer.LoggedEntry{}
}

// TestPin_LaneTear_OwningPodLogsTheErrorPair — the born-red main pin:
// an injected lane tear produces the agentd ERROR pair. Leg 1 (ERROR):
// lane identity + verbatim protocol error + affected sessions +
// reconnect expectation. Leg 2: the re-establishment of a lane after
// the tear, carrying the SAME lane_event_id and the actual reconnect
// outcome. Pre-fix, leg 1 never existed (silence) and leg 2 had
// nothing to pair with — both assertions red.
func TestPin_LaneTear_OwningPodLogsTheErrorPair(t *testing.T) {
	obs, logs := observer.New(zapcore.InfoLevel)
	a, ts := testServer(t, func(c *sessionstate.Config) { c.Logger = zap.New(obs) })

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	cl := authedClient(ts.URL, "agentd-password")
	lane, err := cl.Events(ctx, connect.NewRequest(&abiv1.EventsRequest{}))
	require.NoError(t, err)
	defer func() { _ = lane.Close() }()

	// The stamped snapshot opens every fresh lane (design 0055 M1).
	require.True(t, lane.Receive(), "snapshot frame arrives")
	require.NotNil(t, lane.Msg().GetSnapshot(), "a fresh subscribe opens snapshot-first")

	// Two worker sessions mid-turn — the incident's shape: frames for
	// both flow on the live lane while the tear lands.
	for _, sid := range []string{"sess-worker-alpha", "sess-worker-beta"} {
		a.IngestForTest(&abiv1.Event{
			SessionId: sid,
			Type:      abiv1.EventType_EVENT_TYPE_PART_END,
			Timestamp: timestamppb.Now(),
			PartId:    sid + "-part-1",
			Part:      &abiv1.Part{Id: sid + "-part-1", Type: abiv1.PartType_PART_TYPE_TEXT, Payload: &abiv1.Part_Text{Text: "mid-turn"}},
		})
	}
	var lastSeq uint64
	for i := 0; i < 2; i++ {
		require.True(t, lane.Receive(), "worker-session frame %d/2 arrives", i+1)
		evt := lane.Msg().GetEvent()
		require.NotNil(t, evt, "live event frame (not a snapshot) arrives")
		lastSeq = evt.GetSeq()
	}
	require.NotZero(t, lastSeq, "the lane delivered seq'd frames for both sessions")

	// Inject the tear: kill the client's request mid-lane. The server
	// observes exactly what net/http surfaces for a vanished peer —
	// request-context cancellation — the server-side end of the wire's
	// "incomplete envelope" EOF.
	cancel()

	// AC1 leg 1: the owning pod logs its OWN lane tear at ERROR with
	// the lane identity, the protocol error verbatim, the affected
	// sessions, and the reconnect expectation.
	tear := waitLaneLog(t, logs, zapcore.ErrorLevel, "lane torn", func(e observer.LoggedEntry) bool {
		return strings.Contains(e.Message, "ABI lane torn")
	})
	fields := tear.ContextMap()
	t.Logf("tear leg: %s %v", tear.Message, fields)

	assert.NotEmpty(t, fields["lane_id"], "the lane identity is on the tear line")
	assert.Equal(t, "snapshot", fields["mode"], "the lane's open mode is recorded")
	assert.Equal(t, "context canceled", fields["protocol_error"],
		"the protocol error is VERBATIM — the server's own observation, unsimplified")
	sessions := fieldStrings(fields["affected_sessions"])
	assert.ElementsMatch(t, []string{"sess-worker-alpha", "sess-worker-beta"}, sessions,
		"the affected sessions are the sessions whose frames flowed on the torn lane")
	assert.Equal(t, lastSeq, fields["last_seq"], "the last delivered seq is recorded (the reconnect's cursor)")
	assert.Contains(t, fields["reconnect_expectation"], "ring-resume",
		"the reconnect outcome's posture is on the tear line (cursor servable by the ring)")
	eventID, _ := fields["lane_event_id"].(string)
	require.NotEmpty(t, eventID, "the tear mints the pair's event id")

	// AC2 leg 2: the lane RE-ESTABLISHES (the API consumer's own
	// redial: same client, resume from the last applied seq — one seq
	// behind, the realistic mid-turn cursor, so the ring replays the
	// beta frame and the response flushes) and the pair closes — same
	// lane_event_id, actual outcome.
	ctx2, cancel2 := context.WithCancel(context.Background())
	defer cancel2()
	lane2, err := cl.Events(ctx2, connect.NewRequest(&abiv1.EventsRequest{Since: uint64Ptr(lastSeq - 1)}))
	require.NoError(t, err)
	require.True(t, lane2.Receive(), "the resume replays the torn lane's last frame")
	assert.Equal(t, lastSeq, lane2.Msg().GetEvent().GetSeq(),
		"the replay serves the torn lane's final seq — the reconnect is gapless")

	est := waitLaneLog(t, logs, zapcore.InfoLevel, "lane re-established", func(e observer.LoggedEntry) bool {
		id, _ := e.ContextMap()["lane_event_id"].(string)
		return strings.Contains(e.Message, "ABI lane re-established") && id == eventID
	})
	estFields := est.ContextMap()
	t.Logf("re-establishment leg: %s %v", est.Message, estFields)
	assert.Equal(t, eventID, estFields["lane_event_id"], "the pair shares ONE event id (AC2)")
	assert.Contains(t, estFields["outcome"], "resume honored",
		"the reconnect outcome is recorded on the pair's second leg")
	assert.Equal(t, fields["lane_id"], estFields["reconnected_lane"],
		"the new lane names the lane it re-establishes")
	cancel2() // retire the second lane before cleanup (its own tear fires — after the assertions)
}

// TestPin_LaneTear_PreFixSilenceReddens — AC3's negative pin: without
// the tear logging, NOTHING at ERROR exists for a torn lane. This is
// the born-red leg itself: the assertions below are exactly the ones
// the pre-fix tree fails (zero ERROR entries about lanes). Against the
// fix they pass trivially-with-tear; against the silence they red —
// kept as an explicit pin so a future regression that stops logging
// (the 14-hour silent-pod class) reddens here first.
func TestPin_LaneTear_PreFixSilenceReddens(t *testing.T) {
	obs, logs := observer.New(zapcore.InfoLevel)
	a, ts := testServer(t, func(c *sessionstate.Config) { c.Logger = zap.New(obs) })

	ctx, cancel := context.WithCancel(context.Background())
	cl := authedClient(ts.URL, "agentd-password")
	lane, err := cl.Events(ctx, connect.NewRequest(&abiv1.EventsRequest{}))
	require.NoError(t, err)
	require.True(t, lane.Receive(), "snapshot frame arrives")
	a.IngestForTest(&abiv1.Event{
		SessionId: "sess-worker-gamma",
		Type:      abiv1.EventType_EVENT_TYPE_PART_END,
		Timestamp: timestamppb.Now(),
		PartId:    "p1",
		Part:      &abiv1.Part{Id: "p1", Type: abiv1.PartType_PART_TYPE_TEXT, Payload: &abiv1.Part_Text{Text: "mid-turn"}},
	})
	require.True(t, lane.Receive(), "session frame arrives")
	cancel() // the injected tear
	defer cancel()

	// The tear ERROR must ARRIVE (pre-fix: this poll times out and the
	// pin is red — the owning pod's 14-hour silence, pinned).
	waitLaneLog(t, logs, zapcore.ErrorLevel, "ABI lane torn", func(observer.LoggedEntry) bool { return true })

	// And it must be the ONLY blindness: after the tear lands, no
	// other ERROR about lanes may be missing — the tear is logged
	// exactly once per torn lane (no duplicate ERROR storm).
	errTears := 0
	for _, e := range logs.All() {
		if e.Level == zapcore.ErrorLevel && strings.Contains(e.Message, "ABI lane torn") {
			errTears++
		}
	}
	assert.Equal(t, 1, errTears, "one tear, one ERROR — the pair is not a storm")
}

// TestPin_LaneTear_TornAtBirth_ExpectsCaughtUpResume — the reconnect
// expectation is the protocol's own answer, not a constant: a lane
// torn after only the stamped snapshot has a client whose fold ends
// at AtSeq — abiclient re-presents that cursor on the redial ("the
// fold's Seq is the truthful cursor"), so the honest expectation for
// a lane torn at birth on a quiet authority is the CAUGHT-UP resume
// (empty replay, then live) — and the affected-sessions tally is
// empty (a snapshot is a state stamp, not per-session traffic).
func TestPin_LaneTear_TornAtBirth_ExpectsCaughtUpResume(t *testing.T) {
	obs, logs := observer.New(zapcore.InfoLevel)
	_, ts := testServer(t, func(c *sessionstate.Config) { c.Logger = zap.New(obs) })

	ctx, cancel := context.WithCancel(context.Background())
	cl := authedClient(ts.URL, "agentd-password")
	lane, err := cl.Events(ctx, connect.NewRequest(&abiv1.EventsRequest{}))
	require.NoError(t, err)
	defer func() { _ = lane.Close() }()
	require.True(t, lane.Receive(), "snapshot frame arrives")

	cancel() // tear after only the snapshot flowed

	tear := waitLaneLog(t, logs, zapcore.ErrorLevel, "ABI lane torn", func(e observer.LoggedEntry) bool {
		mode, _ := e.ContextMap()["mode"].(string)
		return mode == "snapshot"
	})
	fields := tear.ContextMap()
	assert.Empty(t, fieldStrings(fields["affected_sessions"]), "no session traffic flowed — no sessions were riding this lane")
	assert.Contains(t, fields["reconnect_expectation"], "ring-resume",
		"the cursor is the snapshot's AtSeq — the reconnect is the caught-up resume")
	assert.Contains(t, fields["reconnect_expectation"], "cursor 0",
		"the torn-at-birth lane's cursor is exactly the fresh snapshot's AtSeq")
}

func uint64Ptr(v uint64) *uint64 { return &v }
