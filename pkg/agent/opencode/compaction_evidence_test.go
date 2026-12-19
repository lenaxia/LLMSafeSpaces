// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package opencode

import (
	"context"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/pkg/session"
)

// The 2.x compaction evidence's credential-free pins (the #2412
// production fix's review round): the fix rides live-probed wire
// shapes — exactly the drift class the package's pin tests exist to
// lock, since the per-PR CI lane never executes the credential-gated
// harness legs that exercise it live. Three pins:
//
//   - TestTranslateSSEEventV2_CompactionPair — the SSE frames' shape
//     (started's inputID → the pair id, the delta's `text` field, the
//     ended frame's summary PartText).
//   - TestTranslateV2Message_CompactionRecordSummary — the walked
//     record's summary IS the record's content.
//   - TestAdapterV2Stream_CompactionPairAcrossResubscribe — the pair
//     id survives a mid-pair subscription tear (the B6 reconnect
//     class): the cursor lives at the adapter, never the stream.

// TestTranslateSSEEventV2_CompactionPair pins the 2.x compaction SSE
// frames' translation (live-probed 2026-12-18 on 2.4.5): started
// carries inputID (the minted pair id — the walked record's id),
// delta carries the summary's streaming text in `text` (NOT the
// execution family's `delta`), ended carries only the summary text.
// The pair renders EventMessageStart/End over a MessageCompaction
// message sharing one id (the B5 completion arms' observable pair).
func TestTranslateSSEEventV2_CompactionPair(t *testing.T) {
	t.Parallel()

	const pairID = "msg_c_pair"

	tests := []struct {
		name  string
		frame string
		check func(t *testing.T, evt session.Event, ok bool)
	}{
		{
			name: "started carries the minted pair id (inputID)",
			frame: `{"id":"e1","type":"session.compaction.started",` +
				`"data":{"sessionID":"ses_c","inputID":"` + pairID + `"}}`,
			check: func(t *testing.T, evt session.Event, ok bool) {
				require.True(t, ok)
				assert.Equal(t, session.EventMessageStart, evt.Type)
				assert.Equal(t, "ses_c", evt.SessionID)
				assert.Equal(t, pairID, evt.MessageID)
				require.NotNil(t, evt.Message)
				assert.Equal(t, session.MessageCompaction, evt.Message.Type)
				assert.Equal(t, pairID, evt.Message.ID)
				assert.Empty(t, evt.Message.Parts, "the started frame opens the pair; the summary rides the ended frame")
			},
		},
		{
			name: "delta carries the streaming summary text in `text`",
			frame: `{"id":"e2","type":"session.compaction.delta",` +
				`"data":{"sessionID":"ses_c","text":"## Objective"}}`,
			check: func(t *testing.T, evt session.Event, ok bool) {
				require.True(t, ok)
				assert.Equal(t, session.EventPartDelta, evt.Type)
				assert.Equal(t, "ses_c", evt.SessionID)
				assert.Equal(t, "## Objective", evt.Delta)
			},
		},
		{
			name: "ended carries only the summary (the live 2.4.5 shape — no inputID; the adapter's pair cursor stamps the id)",
			frame: `{"id":"e3","type":"session.compaction.ended",` +
				`"data":{"sessionID":"ses_c","text":"## Objective\n\nThe turn folded."}}`,
			check: func(t *testing.T, evt session.Event, ok bool) {
				require.True(t, ok)
				assert.Equal(t, session.EventMessageEnd, evt.Type)
				assert.Equal(t, "ses_c", evt.SessionID)
				assert.Empty(t, evt.MessageID, "the ended frame carries no id on the wire — the adapter's pair cursor stamps it (the stream pin)")
				require.NotNil(t, evt.Message)
				assert.Equal(t, session.MessageCompaction, evt.Message.Type)
				require.Len(t, evt.Message.Parts, 1)
				assert.Equal(t, session.PartText, evt.Message.Parts[0].Type)
				assert.Equal(t, "## Objective\n\nThe turn folded.", evt.Message.Parts[0].Text)
			},
		},
		{
			name: "ended with its own inputID keeps it (the defensive shape — the pair needs no stamping)",
			frame: `{"id":"e4","type":"session.compaction.ended",` +
				`"data":{"sessionID":"ses_c","inputID":"` + pairID + `","text":"## Objective"}}`,
			check: func(t *testing.T, evt session.Event, ok bool) {
				require.True(t, ok)
				assert.Equal(t, session.EventMessageEnd, evt.Type)
				assert.Equal(t, pairID, evt.MessageID)
				require.NotNil(t, evt.Message)
				assert.Equal(t, pairID, evt.Message.ID)
				assert.Equal(t, session.MessageCompaction, evt.Message.Type)
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			evt, ok := translateSSEEventV2([]byte(tt.frame))
			tt.check(t, evt, ok)
		})
	}
}

// TestTranslateV2Message_CompactionRecordSummary pins the walked 2.x
// compaction record's translation (live-probed 2026-12-18 on 2.4.5:
// {"type":"compaction","status":"completed","reason":"manual",...,
// "summary":"## Objective..."}): the summary IS the record's content —
// one PartText part. A compaction rendered as MessageSystem (or with
// a lost summary) is the IC-5 invisible-record shape the B5 suite
// exists to catch.
func TestTranslateV2Message_CompactionRecordSummary(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		msg     V2Message
		parts   []string // the expected PartText texts (nil = no parts)
		msgType session.MessageType
	}{
		{
			name: "completed record renders the summary as the record's text",
			msg: V2Message{
				ID: "msg_c_walk", Type: "compaction",
				Status: "completed", Reason: "manual",
				Summary: "## Objective\n\nThe turn folded.",
			},
			parts:   []string{"## Objective\n\nThe turn folded."},
			msgType: session.MessageCompaction,
		},
		{
			name:    "a summary-less record still renders as a compaction message",
			msg:     V2Message{ID: "msg_c_bare", Type: "compaction", Status: "completed"},
			parts:   nil,
			msgType: session.MessageCompaction,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			sm := translateV2Message(tt.msg)
			assert.Equal(t, tt.msgType, sm.Type, "a compaction record rendered as MessageSystem is the IC-5 invisible-record shape")
			assert.Equal(t, tt.msg.ID, sm.ID)
			if tt.parts == nil {
				assert.Empty(t, sm.Parts)
				return
			}
			require.Len(t, sm.Parts, len(tt.parts))
			for i, want := range tt.parts {
				assert.Equal(t, session.PartText, sm.Parts[i].Type)
				assert.Equal(t, want, sm.Parts[i].Text)
			}
		})
	}
}

// TestAdapterV2Stream_CompactionPairAcrossResubscribe pins the pair
// id's survival across a mid-pair subscription tear — the B6
// reconnect class. Subscription 1 delivers the started frame and
// EOFs (the tear); the re-attach delivers ONLY the ended frame (its
// id exists nowhere on that subscription). The adapter's pair cursor
// (adapter lifetime, session-keyed — never the subscription's) stamps
// the ended frame with the started frame's minted id: one pair, one
// id, exactly the identity B5's pair-identity assertion pins.
func TestAdapterV2Stream_CompactionPairAcrossResubscribe(t *testing.T) {
	f := newV2WireFake(t, true)

	const (
		pairID       = "msg_c_pair"
		endedSummary = "## Objective — the turn folded (one SSE line: a raw newline would break the data-line framing)"
	)
	var streamReqs atomic.Int32
	f.respond["GET /api/event"] = func(w http.ResponseWriter, _ string) {
		w.Header().Set("Content-Type", "text/event-stream")
		if streamReqs.Add(1) == 1 {
			// Subscription 1: the started frame, then the body EOFs —
			// the mid-pair tear.
			_, _ = w.Write([]byte(
				`data: {"id":"e1","type":"session.compaction.started","data":{"sessionID":"ses_c","inputID":"` + pairID + `"}}` + "\n\n"))
			return
		}
		// Subscription 2 (the re-attach): only the ended frame — no
		// inputID, nothing this subscription could derive the id from.
		_, _ = w.Write([]byte(
			`data: {"id":"e2","type":"session.compaction.ended","data":{"sessionID":"ses_c","text":"` + endedSummary + `"}}` + "\n\n"))
	}

	a := adapterAt(t, f)

	// Subscription 1: read the started frame, then the tear closes the
	// channel.
	ch1, err := a.Stream(context.Background(), "u-1", "ws-1", "ses_c")
	require.NoError(t, err)
	var got1 []session.Event
	timeout := time.After(5 * time.Second)
collect1:
	for {
		select {
		case evt, ok := <-ch1:
			if !ok {
				break collect1
			}
			got1 = append(got1, evt)
		case <-timeout:
			t.Fatal("subscription 1 did not deliver and close within 5s")
		}
	}
	require.Len(t, got1, 1)
	assert.Equal(t, session.EventMessageStart, got1[0].Type)
	assert.Equal(t, pairID, got1[0].MessageID)
	require.NotNil(t, got1[0].Message)
	assert.Equal(t, pairID, got1[0].Message.ID)

	// Subscription 2: the re-attach after the tear. The ended frame
	// must arrive stamped with the started frame's id.
	ch2, err := a.Stream(context.Background(), "u-1", "ws-1", "ses_c")
	require.NoError(t, err)
	var got2 []session.Event
	timeout = time.After(5 * time.Second)
collect2:
	for {
		select {
		case evt, ok := <-ch2:
			if !ok {
				break collect2
			}
			got2 = append(got2, evt)
		case <-timeout:
			t.Fatal("subscription 2 did not deliver and close within 5s")
		}
	}
	require.Len(t, got2, 1, "the re-attach carries exactly the ended frame")
	ended := got2[0]
	assert.Equal(t, session.EventMessageEnd, ended.Type)
	assert.Equal(t, pairID, ended.MessageID, "the adapter's pair cursor stamps the re-attach's ended frame — one pair, one id")
	require.NotNil(t, ended.Message)
	assert.Equal(t, pairID, ended.Message.ID)
	assert.Equal(t, session.MessageCompaction, ended.Message.Type)
	require.Len(t, ended.Message.Parts, 1)
	assert.Equal(t, session.PartText, ended.Message.Parts[0].Type)
	assert.Equal(t, endedSummary, ended.Message.Parts[0].Text)

	assert.Equal(t, []wireRecord{
		probeRecord,
		{http.MethodGet, "/api/event", ""},
		probeRecord,
		{http.MethodGet, "/api/event", ""},
	}, f.wire(), "each subscription resolves fresh (the generation probe) and lands on GET /api/event")

	// The cursor is consumed with the pair: a third ended frame with
	// no open pair stays unstampable ("" — the wire's own shape), the
	// map holds nothing.
	ch3, err := a.Stream(context.Background(), "u-1", "ws-1", "ses_c")
	require.NoError(t, err)
	var got3 []session.Event
	timeout = time.After(5 * time.Second)
collect3:
	for {
		select {
		case evt, ok := <-ch3:
			if !ok {
				break collect3
			}
			got3 = append(got3, evt)
		case <-timeout:
			t.Fatal("subscription 3 did not deliver and close within 5s")
		}
	}
	require.Len(t, got3, 1)
	assert.Empty(t, got3[0].MessageID, "no open pair — nothing to stamp with (the cursor was consumed)")
	a.compactionMu.Lock()
	assert.Empty(t, a.compactionPairIDs, "the cursor map never holds entries past the pair's end")
	a.compactionMu.Unlock()
}
