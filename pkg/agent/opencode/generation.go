// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package opencode

// generation.go — the resolve seam's generation gate: the API-side
// twin of agentd's boot refusal (cmd/workspace-agentd/
// server_generation.go). opencode 1.x support was removed (owner
// decision 2026-12-31): every client speaks the 2.x HttpApi, and a pod
// whose /api/info does not answer as 2.x is refused, never guessed at.
//
// The discipline is the agentd twin's (probeServerGeneration,
// sessionstate_wiring.go — "the ONE bounded /api/info read"):
//
//	200-JSON carrying a "version" string ⇒ opencode 2.x (the rewritten
//	  HttpApi — its /api/* route surface);
//	any other HTTP answer (the 1.18.x HTML catch-all, a 404, a
//	  versionless body) ⇒ the 1.x line ⇒ ErrUnsupportedGeneration;
//	a transport failure (no HTTP answer at all) ⇒ UNREADABLE.
//
// A BODY READ, never a status code: every dead V1 GET on 2.x answers
// 200 HTML — the silent-200 trap (spike §1, live-probed on both
// binaries: 1.18.35 /api/info → 200 HTML; 2.4.5 → 200 JSON
// {"version":"2.4.5"}).
//
// ALWAYS FRESH, never latched: the API process resolves clients for
// MANY pods, and pod IPs are recycled, so the ONE read happens per
// resolution (one bounded local GET per resolved client).

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/lenaxia/llmsafespaces/pkg/agentd"
)

// ErrUnsupportedGeneration is the resolve seam's refusal of a pod whose
// /api/info answers as anything but opencode 2.x (the 1.18.x HTML
// shell, a 404, a versionless body): opencode 1.x is no longer
// supported.
var ErrUnsupportedGeneration = errors.New("opencode 1.x is not supported: the workspace's /api/info did not answer as opencode 2.x (upgrade the pinned opencode binary to 2.x)")

// generationProbeTimeout bounds the ONE /api/info read behind the
// dispatch, capping it even under a caller context with no deadline
// (the agentd twin's 2s ceiling — the info route is a local
// single-round-trip read; anything slower is a transport problem).
const generationProbeTimeout = 2 * time.Second

// generationInfoReadLimit bounds the /api/info body read (the twin's
// 4096). The 2.x info body is a small JSON record; the 1.18.x
// catch-all is the web-app HTML shell. A body longer than this is
// read truncated — and truncation fails the strict decode into the
// version struct, which classifies 1.x (never 2.x): conservative in
// the refusing direction.
const generationInfoReadLimit = 4096

// probeWorkspaceGeneration reads the pod's /api/info ONCE and answers
// the generation verdict for the gate: v2=true for the 2.x HttpApi,
// false for the 1.x line (refused by the caller). An error means
// UNREADABLE — the caller must refuse, never guess.
//
// The probe rides the client's own httpClient and Basic auth (the same
// transport and credentials every subsequent call uses), and never
// mutates the client.
func probeWorkspaceGeneration(ctx context.Context, c *Client) (v2 bool, err error) {
	pctx, cancel := context.WithTimeout(ctx, generationProbeTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(pctx, http.MethodGet, c.baseURL+"/api/info", nil)
	if err != nil {
		return false, fmt.Errorf("build GET /api/info: %w", err)
	}
	req.SetBasicAuth(agentd.AuthUsername, c.password)
	resp, err := c.httpClient.Do(req)
	if err != nil {
		// No HTTP answer at all: connection refused, timeout, TLS —
		// the pod's runtime is unreadable. The caller refuses loudly.
		return false, fmt.Errorf("GET /api/info: %w", err)
	}
	defer func() { _ = resp.Body.Close() }() //nolint:errcheck // probe path
	body, rerr := io.ReadAll(io.LimitReader(resp.Body, generationInfoReadLimit))
	if rerr != nil {
		return false, fmt.Errorf("read /api/info body: %w", rerr)
	}
	if resp.StatusCode != http.StatusOK {
		// A real answer that is not the 2.x info route: the 1.x line,
		// definitively (the twin's rule — the 2.x HttpApi answers this
		// route with JSON; nothing else in the fleet does).
		return false, nil
	}
	var info struct {
		Version string `json:"version"`
	}
	// 200 non-JSON (the 1.18.x HTML shell) or a versionless body: 1.x.
	// The status code carries no information — only the body does.
	if derr := decodeStrict(bytes.NewReader(body), &info); derr != nil || info.Version == "" {
		return false, nil
	}
	return true, nil
}
