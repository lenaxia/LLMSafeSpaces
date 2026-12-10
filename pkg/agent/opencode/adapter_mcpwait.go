// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package opencode

// adapter_mcpwait.go — the MCP startup-race wait (#1312), behind the
// seam.
//
// The race: opencode's MCP servers connect asynchronously after pod
// boot. If the FIRST turn executes before they're connected, the model
// truthfully reports "no MCP tools" — permanently coloring the user's
// perception (the registry IS dynamic and the tools appear on later
// turns, but the first response said they're absent). The wait bridges
// boot→ready at the session-create boundary, the one moment the
// platform knows a first turn is about to run.
//
// History: this wait lived in the API service as a raw poll of
// http://<podIP>:4096/mcp (workspace_service.go, pre-#2255 story 3) —
// a raw V1 pod URL outside the seam, invisible to the port's LEG 1
// literal scan and exactly the 0.44.34 incident's containment class.
// The raw-create seam story moved it here: the service asks the
// Adapter to create the session, the Adapter waits first. Containment
// (README Rule 12) — the route, the auth, and the status shapes are
// opencode's business; the service knows none of it.
//
// Generation-correct by the same dispatch as the create itself: a 1.x
// pod polls GET /mcp (the flat status map), a 2.x pod polls GET
// /api/mcp (the {location, data:[{name, status}]} server list — the
// spec's mcp.list). The predicates are preserved from the legacy
// service wait: every listed server must report "connected", and an
// empty list is NOT ready (the platform always stages its own server,
// so an empty list means the status surface is still booting).
//
// Posture: best-effort and bounded, always. On timeout the caller
// proceeds to the create anyway — a degraded session (tools connect on
// later turns) beats a hung one. A 404 on the status route also
// proceeds immediately: the route is absent from the booted binary,
// and polling a route that cannot appear is pure latency burn. Real
// binaries serve their generation's status route from boot, so the
// fast path never fires in production; it keeps test fakes that model
// only the create route honest and fast.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"

	"go.uber.org/zap"
)

// The wait's budget, poll spacing, and per-poll bound — the legacy
// service wait's exact values. Unexported vars (not consts) so the
// wait's own tests can shorten them.
var (
	mcpWaitBudget  = 10 * time.Second
	mcpPollSpacing = 500 * time.Millisecond
	mcpPollTimeout = 2 * time.Second
)

// waitForMCPServers waits, bounded and best-effort, until every MCP
// server the pod has configured reports connected. It returns nil when
// ready (or when the status route is absent — nothing to wait for),
// and a non-nil error when the budget or context ran out; the caller
// proceeds to the create either way, logging the miss.
func (a *Adapter) waitForMCPServers(ctx context.Context, c *Client) error {
	v2 := c.isV2Server(ctx)
	deadline := time.Now().Add(mcpWaitBudget)
	for time.Now().Before(deadline) {
		pollCtx, cancel := context.WithTimeout(ctx, mcpPollTimeout)
		ready, err := a.pollMCPReady(pollCtx, c, v2)
		cancel()
		if err == nil {
			if ready {
				return nil
			}
		} else {
			var se *mcpStatusError
			if errors.As(err, &se) && se.status == http.StatusNotFound {
				// The status route is absent on this binary: waiting
				// cannot conjure it. Proceed (see the file doc).
				return nil
			}
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(mcpPollSpacing):
		}
	}
	return fmt.Errorf("timeout after %s waiting for MCP servers", mcpWaitBudget)
}

// pollMCPReady polls the generation-correct MCP status route once and
// reports whether every configured server is connected.
func (a *Adapter) pollMCPReady(ctx context.Context, c *Client, v2 bool) (bool, error) {
	path := "/mcp"
	if v2 {
		path = "/api/mcp"
	}
	resp, err := a.doGet(ctx, c, path)
	if err != nil {
		return false, err
	}
	defer resp.Body.Close() //nolint:errcheck // best-effort drain
	if resp.StatusCode != http.StatusOK {
		return false, &mcpStatusError{path: path, status: resp.StatusCode}
	}
	raw, err := readBody(resp, 64*1024)
	if err != nil {
		return false, fmt.Errorf("GET %s: read body: %w", path, err)
	}
	if v2 {
		return mcpReadyV2(raw)
	}
	return mcpReadyV1(raw)
}

// mcpStatusError is the status route's non-200 verdict, carrying the
// status code so the wait driver can distinguish the 404
// (route absent → proceed immediately) from every other shape
// (keep polling under the budget).
type mcpStatusError struct {
	path   string
	status int
}

func (e *mcpStatusError) Error() string {
	return fmt.Sprintf("GET %s: status %d", e.path, e.status)
}

// mcpReadyV1 decodes the 1.x status map —
// {"llmsafespaces": {"status": "connected"}, ...} — and reports
// whether every server is connected. The legacy predicate, preserved:
// an empty map is NOT ready.
func mcpReadyV1(raw []byte) (bool, error) {
	var status map[string]struct {
		Status string `json:"status"`
	}
	if err := json.Unmarshal(raw, &status); err != nil {
		return false, fmt.Errorf("decode /mcp status: %w", err)
	}
	if len(status) == 0 {
		return false, nil
	}
	for _, srv := range status {
		if srv.Status != "connected" {
			return false, nil
		}
	}
	return true, nil
}

// mcpReadyV2 decodes the 2.x server list —
// {"location": {...}, "data": [{"name": "...", "status": {"status":
// "connected"}}, ...]} — and reports whether every server is
// connected. Same posture as the V1 predicate: an empty list is NOT
// ready; a server that has not reached "connected" (pending, failed,
// disabled, needs_auth) keeps the wait polling under its budget —
// waiting cannot fix a failed server, but the create proceeds on
// timeout regardless.
func mcpReadyV2(raw []byte) (bool, error) {
	var body struct {
		Data []struct {
			Name   string `json:"name"`
			Status struct {
				Status string `json:"status"`
			} `json:"status"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		return false, fmt.Errorf("decode /api/mcp status: %w", err)
	}
	if len(body.Data) == 0 {
		return false, nil
	}
	for _, srv := range body.Data {
		if srv.Status.Status != "connected" {
			return false, nil
		}
	}
	return true, nil
}

// warnMCPNotReady is the create arms' shared proceed-anyway log — the
// legacy service wait's "log but don't block" posture, in the seam's
// logger.
func (a *Adapter) warnMCPNotReady(workspaceID string, err error) {
	a.logger.Warn("opencode create session: MCP servers not ready; proceeding anyway",
		zap.String("workspace", workspaceID),
		zap.Error(err))
}
