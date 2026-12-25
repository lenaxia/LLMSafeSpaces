package opencode

import (
	"context"
	"encoding/json"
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
// frame overrides the turn-end verdict in both arrival orders.

// sseCompactStubServer serves the three routes sessionSummarizeV2
// touches: POST /api/session/:id/compact (the inbox item), GET
// /api/session/:id/message (the await's poll — serves an idle record
// with an outcome so the await resolves), GET /api/event (the SSE
// stream — plays the frames from the given script after a small delay
// so the caller's watch is connected first).
type sseCompactStubServer struct {
	server *httptest.Server
	frames chan string // SSE data lines played to the subscriber
	sseHit chan struct{}
}

func newSSECompactStub(tb *testing.T, frames []string, delay time.Duration) *sseCompactStubServer {
	s := &sseCompactStubServer{
		frames: make(chan string, len(frames)),
		sseHit: make(chan struct{}, 1),
	}
	for _, f := range frames {
		s.frames <- f
	}
	close(s.frames)
	mux := http.NewServeMux()
	mux.HandleFunc("/api/session/ses_cw/compact", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":{"id":"item_cw1"}}`))
	})
	mux.HandleFunc("/api/session/ses_cw/message", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		// One idle record with a non-empty outcome: the await's
		// "turn ended without a terminal assistant message" verdict.
		_, _ = w.Write([]byte(`{"data":[{"id":"m_idle","type":"idle","outcome":"succeeded"}]}`))
	})
	mux.HandleFunc("/api/event", func(w http.ResponseWriter, r *http.Request) {
		select {
		case s.sseHit <- struct{}{}:
		default:
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fl, ok := w.(http.Flusher)
		if !ok {
			http.Error(w, "no flusher", http.StatusInternalServerError)
			return
		}
		for frame := range s.frames {
			time.Sleep(delay)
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

func TestPin_2515_CompactFailureFrameOverridesTurnEndSuccess(t *testing.T) {
	s := newSSECompactStub(t, []string{
		`{"type":"session.compaction.started","data":{"sessionID":"ses_cw","inputID":"item_cw1"}}`,
		sseFailedFrame("ses_cw"),
	}, 30*time.Millisecond)

	c := NewClient(s.server.URL, "pw", nil)
	err := c.sessionSummarizeV2(context.Background(), "ses_cw", "", "")
	if err == nil {
		t.Fatal("sessionSummarizeV2 = nil, want the compaction-failure error (the turn-end's false success must be overridden)")
	}
	if !strings.Contains(err.Error(), "compaction failed") || !strings.Contains(err.Error(), "context length exceeded") {
		t.Fatalf("err = %v, want the typed compaction failure carrying the frame's detail", err)
	}
}

func TestPin_2515_CompactFailureAfterAwaitResolves_StillWins(t *testing.T) {
	// The frames' delay exceeds the await's first resolving poll: the
	// turn-end verdict arrives first, the bounded drain window must
	// still catch the in-flight failed frame.
	s := newSSECompactStub(t, []string{
		sseFailedFrame("ses_cw"),
	}, 600*time.Millisecond)

	c := NewClient(s.server.URL, "pw", nil)
	err := c.sessionSummarizeV2(context.Background(), "ses_cw", "", "")
	if err == nil {
		t.Fatal("sessionSummarizeV2 = nil, want the compaction-failure error (the drain window must catch the late failure frame)")
	}
	if !strings.Contains(err.Error(), "compaction failed") {
		t.Fatalf("err = %v, want the typed compaction failure", err)
	}
}

func TestPin_2515_CompactCleanTurn_NoFailureReported(t *testing.T) {
	// The ended frame (the clean compaction's terminal): the await
	// resolves, the drain window sees no failure, the method returns
	// nil — the success notice stays truthful.
	s := newSSECompactStub(t, []string{
		`{"type":"session.compaction.ended","data":{"sessionID":"ses_cw","inputID":"item_cw1"}}`,
	}, 10*time.Millisecond)

	c := NewClient(s.server.URL, "pw", nil)
	err := c.sessionSummarizeV2(context.Background(), "ses_cw", "", "")
	if err != nil {
		t.Fatalf("sessionSummarizeV2 = %v, want nil (the ended frame is not a failure)", err)
	}
}

func TestPin_2515_Watcher_IgnoresOtherSessionsFailures(t *testing.T) {
	// A failure frame for ANOTHER session must not fail this session's
	// compact await.
	s := newSSECompactStub(t, []string{
		sseFailedFrame("ses_other"),
	}, 10*time.Millisecond)

	c := NewClient(s.server.URL, "pw", nil)
	err := c.sessionSummarizeV2(context.Background(), "ses_cw", "", "")
	if err != nil {
		t.Fatalf("sessionSummarizeV2 = %v, want nil (the foreign session's failure is filtered)", err)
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
	raw := map[string]any{}
	if err := json.Unmarshal([]byte(sseFailedFrame("ses_x")), &raw); err != nil {
		t.Fatalf("the failed frame fixture must stay parseable: %v", err)
	}
}
