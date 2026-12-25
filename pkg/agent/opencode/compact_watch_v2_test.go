package opencode

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/lenaxia/llmsafespaces/pkg/agent/opencode/wire"
)

// The PR #2515 review's correctness finding: sessionSummarizeV2's
// success verdict built from awaitTurnEndV2 alone is FALSE — the 2.x
// compaction turn ends execution.succeeded even when the compaction
// itself failed (spike §3), and the failure rides ONLY
// session.compaction.failed on the event stream. These pins drive the
// real client against a stubbed 2.x pod (the compact POST, the
// messages poll, the /api/event SSE stream) and assert the failure
// frame overrides the turn-end verdict in every arrival order.
//
// Review r1's structural corrections, honored here:
//   - the stub flushes its response HEADERS immediately, so the
//     watch's connect completes before any frame — the pins exercise
//     the shapes their names claim (the reviewer caught the previous
//     stub shipping headers with the first frame, which collapsed
//     every pin into the same both-ready race);
//   - the watch's connect failure must never fabricate a verdict —
//     the channel simply never fires (the await's verdict stands);
//   - the watch rides the no-timeout client posture (the r1
//     robustness finding) — pinned by the short-client-timeout pin.

// sseCompactStubServer serves the three routes sessionSummarizeV2
// touches: POST /api/session/:id/compact (the inbox item), GET
// /api/session/:id/message (the await's poll — messageDelay gates the
// terminal record so pins control whether the await resolves before
// the frame), GET /api/event (the SSE stream — headers flushed
// immediately, frames played after frameDelay).
type sseCompactStubServer struct {
	server      *httptest.Server
	frames      []string
	frameDelay  time.Duration
	messageHold time.Duration // how long the messages route withholds the terminal record
}

func newSSECompactStub(tb *testing.T, frames []string, frameDelay time.Duration) *sseCompactStubServer {
	return newSSECompactStubFull(tb, frames, frameDelay, 0)
}

func newSSECompactStubFull(tb *testing.T, frames []string, frameDelay, messageHold time.Duration) *sseCompactStubServer {
	s := &sseCompactStubServer{
		frames:      frames,
		frameDelay:  frameDelay,
		messageHold: messageHold,
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/api/session/ses_cw/compact", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":{"id":"item_cw1"}}`))
	})
	mux.HandleFunc("/api/session/ses_cw/message", func(w http.ResponseWriter, r *http.Request) {
		if s.messageHold > 0 {
			select {
			case <-time.After(s.messageHold):
			case <-r.Context().Done():
				return
			}
		}
		w.Header().Set("Content-Type", "application/json")
		// One idle record with a non-empty outcome: the await's
		// "turn ended without a terminal assistant message" verdict.
		_, _ = w.Write([]byte(`{"data":[{"id":"m_idle","type":"idle","outcome":"succeeded"}]}`))
	})
	mux.HandleFunc("/api/event", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fl, ok := w.(http.Flusher)
		if !ok {
			http.Error(w, "no flusher", http.StatusInternalServerError)
			return
		}
		// Headers flushed IMMEDIATELY — the watch's connect completes
		// before any frame lands, so each pin's timing claims are
		// about FRAMES, not about the connect (review r1's style note).
		fl.Flush()
		for _, frame := range s.frames {
			time.Sleep(s.frameDelay)
			fmt.Fprintf(w, "data: %s\n\n", frame) //nolint:errcheck // test stub
			fl.Flush()
		}
		// The stream stays open until the client's ctx ends (the
		// watcher's lifecycle is ctx-bound — never EOF-driven).
		<-r.Context().Done()
	})
	s.server = httptest.NewServer(mux)
	tb.Cleanup(s.server.Close)
	return s
}

func sseFailedFrame(sessionID string) string {
	return fmt.Sprintf(`{"type":"session.compaction.failed","data":{"sessionID":%q,"inputID":"item_cw1","error":"context length exceeded"}}`, sessionID)
}

// TestPin_2515_CompactFailureFrameOverridesTurnEndSuccess — the failure
// frame lands while the await is STILL polling (the messages route
// withholds the terminal record past the frame): the select's failCh
// arm wins and the typed failure surfaces.
func TestPin_2515_CompactFailureFrameOverridesTurnEndSuccess(t *testing.T) {
	s := newSSECompactStubFull(t, []string{
		sseFailedFrame("ses_cw"),
	}, 100*time.Millisecond, 500*time.Millisecond)

	c := NewClient(s.server.URL, "pw", nil)
	err := c.sessionSummarizeV2(context.Background(), "ses_cw", "", "")
	if err == nil {
		t.Fatal("sessionSummarizeV2 = nil, want the typed compaction failure — the frame must override the turn end")
	}
	if !strings.Contains(err.Error(), "compaction failed") || !strings.Contains(err.Error(), "context length exceeded") {
		t.Fatalf("err = %v, want the typed compaction failure carrying the frame's detail", err)
	}
}

// TestPin_2515_CompactFailureAfterAwaitResolves_StillWins — the
// GENUINE await-resolves-then-frame-arrives shape (review r1's style
// note): the terminal record is served immediately so the await
// resolves first, the failure frame lands ~150ms later — INSIDE the
// bounded drain window — and must still win over the false success.
func TestPin_2515_CompactFailureAfterAwaitResolves_StillWins(t *testing.T) {
	s := newSSECompactStubFull(t, []string{
		sseFailedFrame("ses_cw"),
	}, 150*time.Millisecond, 0)

	c := NewClient(s.server.URL, "pw", nil)
	err := c.sessionSummarizeV2(context.Background(), "ses_cw", "", "")
	if err == nil {
		t.Fatal("sessionSummarizeV2 = nil, want the drain to catch the late failure frame over the false success")
	}
	if !strings.Contains(err.Error(), "compaction failed") || !strings.Contains(err.Error(), "context length exceeded") {
		t.Fatalf("err = %v, want the typed compaction failure carrying the frame's detail", err)
	}
}

// TestPin_2515_CompactCleanTurn_NoFailureReported — the ended frame
// (the clean compaction's terminal): the await resolves, the drain
// window sees no failure, the method returns nil — the success notice
// stays truthful.
func TestPin_2515_CompactCleanTurn_NoFailureReported(t *testing.T) {
	s := newSSECompactStub(t, []string{
		`{"type":"session.compaction.ended","data":{"sessionID":"ses_cw","inputID":"item_cw1"}}`,
	}, 10*time.Millisecond)

	c := NewClient(s.server.URL, "pw", nil)
	err := c.sessionSummarizeV2(context.Background(), "ses_cw", "", "")
	if err != nil {
		t.Fatalf("sessionSummarizeV2 = %v, want nil (the ended frame is not a failure)", err)
	}
}

// TestPin_2515_Watcher_IgnoresOtherSessionsFailures — a failure frame
// for ANOTHER session must not fail this session's compact await.
func TestPin_2515_Watcher_IgnoresOtherSessionsFailures(t *testing.T) {
	s := newSSECompactStub(t, []string{
		sseFailedFrame("ses_other"),
	}, 10*time.Millisecond)

	c := NewClient(s.server.URL, "pw", nil)
	err := c.sessionSummarizeV2(context.Background(), "ses_cw", "", "")
	if err != nil {
		t.Fatalf("sessionSummarizeV2 = %v, want nil (the foreign session's failure is filtered)", err)
	}
}

// TestPin_2515_WatchSurvivesClientTimeout — the r1 robustness finding:
// the watch must NOT ride c.httpClient (whose client-level Timeout
// covers the whole exchange INCLUDING body reads — the production seam
// client's 10m timeout would kill the SSE subscription silently and
// reinstate the false success for failures landing past it). Pin: a
// client with a 1s timeout, the failure frame landing at ~1.5s — PAST
// the timeout — must still surface. RED on the c.httpClient-riding
// shape (the body read dies at 1s; no frame; the await resolves; the
// drain sees nothing; nil).
func TestPin_2515_WatchSurvivesClientTimeout(t *testing.T) {
	s := newSSECompactStubFull(t, []string{
		sseFailedFrame("ses_cw"),
	}, 1500*time.Millisecond, 2*time.Second)

	c := NewClient(s.server.URL, "pw", nil, WithHTTPClient(&http.Client{Timeout: 1 * time.Second}))
	err := c.sessionSummarizeV2(context.Background(), "ses_cw", "", "")
	if err == nil {
		t.Fatal("sessionSummarizeV2 = nil, want the failure frame landing past the client's timeout to still surface (the no-timeout watch posture)")
	}
	if !strings.Contains(err.Error(), "compaction failed") {
		t.Fatalf("err = %v, want the typed compaction failure", err)
	}
}

// The frame's decode contract: {type, data} envelope, data carrying
// sessionID — the same shape translateSSEEventV2 parses. The watcher
// shares the vocabulary constants with the wire package; this pin
// guards the constant's value against drift (the event name is the
// 2.x binary's, spike-verified).
func TestPin_2515_CompactionFailedVocabularyConstant(t *testing.T) {
	if wire.EventTypeV2CompactionFailed != "session.compaction.failed" {
		t.Fatal("the compaction-failed vocabulary constant drifted")
	}
}
