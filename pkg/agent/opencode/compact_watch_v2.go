package opencode

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	"github.com/lenaxia/llmsafespaces/pkg/agent/opencode/wire"
	"github.com/lenaxia/llmsafespaces/pkg/agentd"
)

// watchCompactionFailureV2 opens a short-lived SSE subscription to the
// 2.x event stream (/api/event) and reports the session's compaction
// FAILURE frame. Why this exists: the 2.x compaction turn ends
// execution.succeeded even when the compaction itself failed (the
// port spike §3) — the failure detail rides ONLY
// session.compaction.failed on the event stream, never the message
// layer the awaitTurnEndV2 poll reads, so a success verdict built from
// the await alone is false. The PR #2515 review's correctness finding
// names this exact seam: the compact consumer must observe the failure
// signal in the loopback's await, not trust the turn end.
//
// Contract: the returned channel carries exactly one error when the
// failure frame arrives (scoped to sessionID; a frame without a
// sessionID is accepted — the watch is session-scoped by construction),
// and closes ONLY when the watch's context ends. The watcher is
// best-effort: a connect failure returns nil and the caller's await
// verdict stands (the watcher's absence must never break the compact
// path — the V1 arm and the pi arm have no such stream at all).
func (c *Client) watchCompactionFailureV2(ctx context.Context, sessionID string) <-chan error {
	ch := make(chan error, 1)
	d2 := &DialectV2{}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+d2.EventStreamPath(), nil)
	if err != nil {
		return nil
	}
	req.Header.Set("Accept", "text/event-stream")
	req.SetBasicAuth(agentd.AuthUsername, c.password)

	// PR #2515 review r1's robustness finding: this watch must NOT ride
	// c.httpClient — the production compact seam's client carries
	// http.Client.Timeout = seamDefaultTimeout (10m), and a client-level
	// Timeout covers the ENTIRE exchange INCLUDING the body read, so the
	// SSE subscription dies silently at the 10-minute mark (the scanner
	// error is discarded; the goroutine exits without a trace) and a
	// compaction whose failure frame lands past that bound reinstates
	// the false success — the exact masked-failure class this watch
	// exists to close. The no-timeout posture is the codebase's own
	// recorded rationale (newTunedHTTPClient, agent_client.go: a fixed
	// client.Timeout breaks long body reads) and the adapter's
	// long-lived streamV2 rides the same posture; the watch's ctx is
	// its correct lifetime bound.
	//
	// The connect runs INSIDE the goroutine (never synchronously in the
	// caller's path): the compact await's select must enter at once, or
	// the drain window's arrival-order semantics collapse into the
	// connect's (review r1's structural note on the r0 pins).
	httpWatch := newTunedHTTPClient()
	go func() {
		resp, err := httpWatch.Do(req) //nolint:bodyclose // Body is closed by this goroutine via defer; closing here would break the stream
		if err != nil {
			return // best-effort: the connect failure leaves the await's verdict standing, the channel never fires
		}
		if resp.StatusCode != http.StatusOK {
			resp.Body.Close() //nolint:errcheck // error path, best-effort close
			return
		}
		defer resp.Body.Close() //nolint:errcheck
		c.scanCompactionFailure(ctx, sessionID, resp, ch)
	}()
	return ch
}

// scanCompactionFailure consumes the SSE frames and sends exactly one
// error when the session's compaction-failure frame arrives.
func (c *Client) scanCompactionFailure(ctx context.Context, sessionID string, resp *http.Response, ch chan<- error) {
	// The same data:-only framing and scanner bounds as the V2
	// stream arm (adapter_v2.go streamV2) — the SSE frames are
	// single-line data payloads carrying {type, data}.
	scanner := bufio.NewScanner(resp.Body)
	scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for scanner.Scan() {
		line := scanner.Text()
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		payload := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		var raw struct {
			Type string          `json:"type"`
			Data json.RawMessage `json:"data"`
		}
		if err := json.Unmarshal([]byte(payload), &raw); err != nil || raw.Type == "" {
			continue
		}
		if raw.Type != wire.EventTypeV2CompactionFailed {
			continue
		}
		var cd struct {
			SessionID string `json:"sessionID"`
			Error     string `json:"error"`
		}
		_ = json.Unmarshal(raw.Data, &cd)
		if cd.SessionID != "" && cd.SessionID != sessionID {
			continue // another session's compaction
		}
		detail := cd.Error
		if detail == "" {
			// The frame's exact error field is not contract-pinned
			// (live-probe class); carry the raw payload verbatim so
			// the user sees whatever the harness served.
			detail = strings.TrimSpace(string(raw.Data))
		}
		ch <- fmt.Errorf("compaction failed: %s", detail)
		return
	}
}
