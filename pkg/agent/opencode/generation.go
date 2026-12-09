// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package opencode

// generation.go — the resolve seam's generation dispatch: the API-side
// twin of the agentd boot latch (cmd/workspace-agentd/
// server_generation.go, #2238). The port landed the dual-stack arms
// and the generation pin, but the API-side resolutions — every client
// WorkspaceClient.resolve and Adapter.resolve constructs — still built
// the zero-value client: V1 unconditionally, whatever binary the pod
// runs. That was the 0.44.34 incident's second half ("the Adapter
// constructs its clients without the server-generation pin",
// pin_gate_test.go): against a 2.x pod every adapter method took the
// V1 arm into the deleted route group. This wiring closes it.
//
// The discipline is the port's own (probeServerGeneration,
// sessionstate_wiring.go — "the ONE bounded /api/info read"):
//
//	200-JSON carrying a "version" string ⇒ opencode 2.x (the rewritten
//	  HttpApi — its /api/* route surface);
//	any other HTTP answer (the 1.18.x HTML catch-all, a 404, a
//	  versionless body) ⇒ the 1.x line, DEFINITIVELY;
//	a transport failure (no HTTP answer at all) ⇒ UNREADABLE.
//
// A BODY READ, never a status code: every dead V1 GET on 2.x answers
// 200 HTML — the silent-200 trap (spike §1, live-probed on both
// binaries: 1.18.35 /api/info → 200 HTML; 2.4.5 → 200 JSON
// {"version":"2.4.5"}).
//
// Two deliberate divergences from the agentd twin, both load-bearing
// for THIS seam:
//
//   - FAIL-CLOSED, not degrade-open. The agentd latch may stay
//     V1-latched through an unreadable boot window (it retries for
//     180s, then logs a degraded mixed-fleet posture — the process
//     must not crash-loop). The resolve seam has no retry loop and no
//     boot window: an unreadable generation REFUSES the resolution
//     loudly (an error naming the workspace and the probe), because a
//     guessed dialect here is exactly the silent mis-route class this
//     dispatch exists to prevent — the 0.44.34 wire shapes (V1 arms
//     against a 2.x server: 405s and HTML-catch-all parses) fail
//     QUIETLY at the call site, never at the resolve.
//   - ALWAYS FRESH, never latched. agentd talks to ONE pod for the
//     process's lifetime, so its ONE boot read can feed every
//     construction. The API process resolves clients for MANY pods,
//     and pod IPs are recycled: a process-latched verdict keyed by
//     baseURL goes stale the moment a recycled IP carries a different
//     generation — the same silent mis-route. So the ONE read happens
//     per resolution (one bounded local GET per resolved client), and
//     the verdict is always the pod's CURRENT truth.

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/lenaxia/llmsafespaces/pkg/agentd"
)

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
// exactly the direction the mixed-fleet rollback posture wants.
const generationInfoReadLimit = 4096

// probeWorkspaceGeneration reads the pod's /api/info ONCE and answers
// the generation verdict for the dispatch: v2=true for the 2.x HttpApi,
// false for the 1.x line. An error means UNREADABLE — the caller must
// refuse, never guess (the fail-closed charter above; the agentd twin
// instead treats this case as "indefinite, retried" — it owns a retry
// loop, this seam does not).
//
// The probe rides the client's own httpClient and Basic auth (the same
// transport and credentials every subsequent call uses), and never
// mutates the client — the caller applies the verdict (the 1.x path
// leaves the construction byte-identical to the pre-port shape).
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
