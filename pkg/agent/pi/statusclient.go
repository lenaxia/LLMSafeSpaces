// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package pi

// statusclient.go — the API-server-side status-checker arm for pi
// pods (#2174, parent #2164 scope 6). The opencode arm of the same
// seam is pkg/agent/opencode.Client.GetSessionStatuses (GET
// /session/status); on a pi pod that port is the supervise-pi bridge,
// which serves only /v1/pi/* — every opencode-shaped probe 404s and a
// drain-mode reload burns to its full timeout retrying. This client
// reads the bridge's GET /v1/pi/status route (pi_bridge.go
// handleStatus): one live supervisor HarnessStatus() snapshot
// projected to the session→status map, behind the bridge's existing
// workspace-password Basic gate. The supervisor's aggregator is the
// design-0055 busy authority on pi (the state authority is nil on the
// pi leg — a per-session get_state fan-out was rejected deliberately:
// a busy child queues RPC behind in-flight work and could never
// report the busy state a drain waits on).
//
// The status vocabulary is pi's own ("idle"/"busy", SessionInfo
// parity) — the drain consumer (WaitUntilIdle) treats everything but
// "idle" as live turn activity, so the two harnesses agree without a
// shared enum. Read failures surface as errors (a down bridge is NOT
// drain completion — the caller retries until the deadline).

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"time"

	"go.uber.org/zap"

	"github.com/lenaxia/llmsafespaces/pkg/agentd"
)

// StatusClient reads session statuses from a pi pod's bridge.
// Constructed at the harness-selection point
// (api/internal/app/status_checker_factory.go) — never at call sites.
type StatusClient struct {
	baseURL  string
	password string
	client   *http.Client
	logger   *zap.Logger
}

// NewStatusClient builds a status client against one pod's bridge
// (baseURL is "http://<podIP>:<port>"; the port is agentd.AgentPort —
// the harness port the bridge holds on pi pods). The password is the
// workspace password (the bridge's Basic gate; the same credential
// the opencode arm presents to opencode serve).
func NewStatusClient(baseURL, password string, logger *zap.Logger) *StatusClient {
	if logger == nil {
		logger = zap.NewNop()
	}
	return &StatusClient{
		baseURL:  baseURL,
		password: password,
		client: &http.Client{
			Timeout: 10 * time.Second,
		},
		logger: logger,
	}
}

// piStatusBody is the bridge's /v1/pi/status response shape.
type piStatusBody struct {
	Harness        string            `json:"harness"`
	Sessions       map[string]string `json:"sessions"`
	SessionsActive int               `json:"sessionsActive"`
}

// GetSessionStatuses calls GET /v1/pi/status on the pod's bridge and
// returns the live session→status map ("idle"/"busy"). It satisfies
// the api/internal/handlers SessionStatusChecker interface — the same
// drain contract the opencode client serves on opencode pods.
func (c *StatusClient) GetSessionStatuses(ctx context.Context) (map[string]string, error) {
	url := c.baseURL + "/v1/pi/status"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, fmt.Errorf("build pi status request: %w", err)
	}
	req.SetBasicAuth(agentd.AuthUsername, c.password)

	resp, err := c.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("GET /v1/pi/status: %w", err)
	}
	defer resp.Body.Close() //nolint:errcheck
	if resp.StatusCode >= 400 {
		errBody, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return nil, fmt.Errorf("GET /v1/pi/status returned %d: %s", resp.StatusCode, string(errBody))
	}

	var body piStatusBody
	if err := json.NewDecoder(io.LimitReader(resp.Body, 64*1024)).Decode(&body); err != nil {
		return nil, fmt.Errorf("decode pi status: %w", err)
	}
	if body.Harness != "pi" {
		return nil, fmt.Errorf("pi status route answered harness %q (wrong-harness probe?)", body.Harness)
	}
	if body.Sessions == nil {
		body.Sessions = map[string]string{}
	}
	return body.Sessions, nil
}
