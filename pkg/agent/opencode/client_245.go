// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package opencode

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/lenaxia/llmsafespaces/pkg/agent"
	"github.com/lenaxia/llmsafespaces/pkg/agentd"
)

// The opencode 2.x route surface (the 2.4.5 port, #2234). Every method
// here targets a /api/* route that exists only on the 2.x HttpApi — the
// corresponding 1.18.x route where one exists is noted per method. All
// wire shapes are pinned by the live spike capture
// (docs/migration/opencode-2.4.5-port-spike.md; bodies under
// /tmp/opencode/port-245-spike/capture on the spike pod) and by the spec
// fixture testdata/openapi-2.4.5.json. Callers must gate on
// Capabilities.ServerGenerationV2 — against a 1.18.x server every route
// here degrades into the web-app HTML catch-all (200 text/html) or a 405,
// never a clean 404 (spike §1), so the routes are generation-checked, not
// status-code-checked.

// SessionInfoV2 is the 2.x Session.Info record. Unlike V1 there is no
// `status` field: turn state is `outcome` (set after a turn:
// "succeeded" | "failed" | "interrupted") plus the time markers — busy is
// the last execution start, idle the last execution end.
type SessionInfoV2 struct {
	ID        string  `json:"id"`
	ProjectID string  `json:"projectID"`
	Title     string  `json:"title"`
	Outcome   string  `json:"outcome,omitempty"`
	Cost      float64 `json:"cost"`
	Tokens    *struct {
		Input  int64 `json:"input"`
		Output int64 `json:"output"`
	} `json:"tokens"`
	Time struct {
		Created int64 `json:"created"`
		Updated int64 `json:"updated"`
		Busy    int64 `json:"busy,omitempty"`
		Idle    int64 `json:"idle,omitempty"`
	} `json:"time"`
	Location *struct {
		Directory string `json:"directory"`
	} `json:"location"`
}

// SessionListPageV2 is one page of GET /api/session. The 2.x list is
// CURSOR-paginated in the body (V1's X-Next-Cursor header is gone);
// the default page is 50 sessions (spike-observed — V1 silently capped
// at 100). Cursor is an opaque base64 blob; pass it back as `cursor`.
type SessionListPageV2 struct {
	Sessions []SessionInfoV2 `json:"data"`
	Cursor   struct {
		Previous string `json:"previous"`
		Next     string `json:"next"`
	} `json:"cursor"`
}

// ActiveSessionV2 is one entry of the active map — the 2.x busy truth.
// Only RUNNING sessions appear; absence = idle. The V1 five-value
// vocabulary (busy/retry/error/compacting/idle) collapses to presence
// here plus the session.execution.* event stream.
type ActiveSessionV2 struct {
	Type string `json:"type"`
}

// InboxItemV2 is one inbox entry — the response shape of a 2.x prompt
// (and of a compact request). type is "user" for prompts, "compaction"
// for compactions.
type InboxItemV2 struct {
	ID        string `json:"id"`
	SessionID string `json:"sessionID"`
	Type      string `json:"type"`
	Time      struct {
		Created int64 `json:"created"`
	} `json:"time"`
	Delivery string `json:"delivery,omitempty"`
}

// v2ErrorBody is the 2.x typed error envelope: {"_tag": "...", ...}.
// The _tag discriminant replaces V1's text-matching error
// classification (spike §3: SessionNotFoundError, InvalidRequestError,
// ConflictError).
type v2ErrorBody struct {
	Tag      string `json:"_tag"`
	Message  string `json:"message"`
	Kind     string `json:"kind,omitempty"`
	Resource string `json:"resource,omitempty"`
}

// classifyV2Error turns a >=400 response into the platform's typed
// errors where the 2.x tag discriminates: a SessionNotFoundError body
// maps to agent.SessionNotFoundError (the shared V1/V2 verdict,
// #1340's unification); everything else stays a plain status error
// with the tag in the text for diagnosability (the 2.x error bodies
// are readable by design — the empty-499 class is gone).
func classifyV2Error(op string, statusCode int, body []byte) error {
	base := fmt.Errorf("%s returned %d: %s", op, statusCode, truncateForError(string(body)))
	var tagErr v2ErrorBody
	if len(body) > 0 && json.Unmarshal(body, &tagErr) == nil {
		if tagErr.Tag == "SessionNotFoundError" {
			return &agent.SessionNotFoundError{Err: base}
		}
	}
	return base
}

// truncateForError bounds error-body text.
func truncateForError(s string) string {
	const max = 512
	if len(s) > max {
		return s[:max]
	}
	return s
}

// doV2 issues one JSON request against a 2.x route with the standard
// basic auth; on success it decodes the {data: …} envelope into out.
// method/path/body/Out are the request; op names the operation for
// error text. sessionID, when non-empty, is validated before URL
// interpolation (these methods are reachable with caller-supplied IDs
// from the API proxy path — same discipline as V1 Abort).
func (c *Client) doV2(ctx context.Context, method, op string, body []byte, out any) error {
	var rdr io.Reader
	if body != nil {
		rdr = bytes.NewReader(body)
	} else {
		rdr = http.NoBody
	}
	req, err := http.NewRequestWithContext(ctx, method, op, rdr)
	if err != nil {
		return fmt.Errorf("%s: build request: %w", op, err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.SetBasicAuth(agentd.AuthUsername, c.password)

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("%s: %w", op, err)
	}
	defer func() { _, _ = io.Copy(io.Discard, resp.Body); _ = resp.Body.Close() }()

	if resp.StatusCode >= 400 {
		errBody, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return classifyV2Error(op, resp.StatusCode, errBody)
	}
	if out == nil {
		return nil
	}
	var envelope struct {
		Data json.RawMessage `json:"data"`
	}
	if err := decodeStrict(io.LimitReader(resp.Body, 64<<20), &envelope); err != nil {
		return fmt.Errorf("decode %s response: %w", op, err)
	}
	if len(envelope.Data) == 0 {
		return fmt.Errorf("decode %s response: no data envelope", op)
	}
	if err := decodeStrict(bytes.NewReader(envelope.Data), out); err != nil {
		return fmt.Errorf("decode %s data: %w", op, err)
	}
	return nil
}

// SessionCreateV2 creates a session (POST /api/session, body {title?}).
// 2.x only — V1's POST /session 405s. The create is idempotent by body
// id on 2.x (id omitted here: the server assigns ses_* IDs).
func (c *Client) SessionCreateV2(ctx context.Context, title string) (*SessionInfoV2, error) {
	payload, err := json.Marshal(map[string]string{"title": title})
	if err != nil {
		return nil, fmt.Errorf("marshal 2.x session-create body: %w", err)
	}
	var info SessionInfoV2
	if err := c.doV2(ctx, http.MethodPost, c.baseURL+"/api/session", payload, &info); err != nil {
		return nil, err
	}
	if info.ID == "" {
		return nil, fmt.Errorf("2.x session-create response lacks id")
	}
	return &info, nil
}

// SessionGetV2 fetches one session (GET /api/session/:id). A
// well-formed-but-missing ID is a typed 404; a malformed ID is a 400
// (spike §3).
func (c *Client) SessionGetV2(ctx context.Context, sessionID string) (*SessionInfoV2, error) {
	if err := validateSessionID(sessionID); err != nil {
		return nil, err
	}
	var info SessionInfoV2
	if err := c.doV2(ctx, http.MethodGet, c.baseURL+"/api/session/"+sessionID, nil, &info); err != nil {
		return nil, err
	}
	return &info, nil
}

// SessionListV2 lists sessions (GET /api/session, first page — 50 rows
// by default; pass cursor for subsequent pages). Unlike V1's silent
// 100-row cap, exhaustion is observable: an empty Next cursor ends the
// walk. 2.x only.
func (c *Client) SessionListV2(ctx context.Context, cursor string) (*SessionListPageV2, error) {
	url := c.baseURL + "/api/session"
	if cursor != "" {
		url += "?cursor=" + cursor
	}
	var page SessionListPageV2
	// doV2 decodes {data}; the list's cursor rides the envelope's top
	// level, so decode the full page here instead.
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, fmt.Errorf("GET /api/session: build request: %w", err)
	}
	req.SetBasicAuth(agentd.AuthUsername, c.password)
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("GET /api/session (2.x): %w", err)
	}
	defer func() { _, _ = io.Copy(io.Discard, resp.Body); _ = resp.Body.Close() }()
	if resp.StatusCode >= 400 {
		errBody, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return nil, classifyV2Error("GET /api/session (2.x)", resp.StatusCode, errBody)
	}
	if err := decodeStrict(io.LimitReader(resp.Body, 64<<20), &page); err != nil {
		return nil, fmt.Errorf("decode 2.x session list: %w", err)
	}
	return &page, nil
}

// SessionActiveV2 returns the active (running) session map (GET
// /api/session/active). Only running sessions appear; absence = idle.
// This is the 2.x replacement for V1's GET /session/status and its
// five-value vocabulary: "retry"/"error" distinctions move to the
// session.execution.* + session.retry.scheduled events.
func (c *Client) SessionActiveV2(ctx context.Context) (map[string]ActiveSessionV2, error) {
	var active struct {
		Data map[string]ActiveSessionV2 `json:"data"`
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+"/api/session/active", nil)
	if err != nil {
		return nil, fmt.Errorf("GET /api/session/active: build request: %w", err)
	}
	req.SetBasicAuth(agentd.AuthUsername, c.password)
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("GET /api/session/active: %w", err)
	}
	defer func() { _, _ = io.Copy(io.Discard, resp.Body); _ = resp.Body.Close() }()
	if resp.StatusCode >= 400 {
		errBody, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return nil, classifyV2Error("GET /api/session/active", resp.StatusCode, errBody)
	}
	if err := decodeStrict(io.LimitReader(resp.Body, 1<<20), &active); err != nil {
		return nil, fmt.Errorf("decode 2.x active map: %w", err)
	}
	return active.Data, nil
}

// getSessionStatusesV2 is GetSessionStatuses' 2.x arm (construction-time
// dispatch, never a wire probe): the active map (GET /api/session/active)
// rendered as the id → status-word registry the seam's consumers classify
// through. The 2.x route is PRESENCE-ONLY — a session present in the map
// is running, ABSENCE = idle (the portRoutes row for /session/status →
// /api/session/active); the V1 five-value vocabulary's retry/error/
// compacting distinctions re-derive from the session.execution.* event
// stream on the consumers that need them, not from a registry read. The
// entry's type word is carried VERBATIM: present-but-not-"idle" is the
// conservative live verdict in every consumer's vocabulary table, so a
// future type value degrades safe (never a manufactured idle).
func (c *Client) getSessionStatusesV2(ctx context.Context) (map[string]string, error) {
	active, err := c.SessionActiveV2(ctx)
	if err != nil {
		return nil, err
	}
	out := make(map[string]string, len(active))
	for sid, entry := range active {
		out[sid] = entry.Type
	}
	return out, nil
}

// SessionRenameV2 renames a session (PATCH /api/session/:id, body
// {title}) → 204. V1's POST-and-ignore rename is gone; PATCH is real on
// both generations (the V1 loopback already used PATCH).
func (c *Client) SessionRenameV2(ctx context.Context, sessionID, title string) error {
	if err := validateSessionID(sessionID); err != nil {
		return err
	}
	payload, err := json.Marshal(map[string]string{"title": title})
	if err != nil {
		return fmt.Errorf("marshal 2.x rename body: %w", err)
	}
	return c.doV2(ctx, http.MethodPatch, c.baseURL+"/api/session/"+sessionID, payload, nil)
}

// SessionDeleteV2 deletes a session (DELETE /api/session/:id). 2.x
// answers 204 on hit and 404-with-typed-SessionNotFoundError on miss
// (spike-verified on the 2.4.5 release binary) — the miss is classified
// idempotent-success exactly like V1's DELETE /session/:id 404 rule
// (#2176): deleting an absent session is a no-op, not an error. Note
// the delete is not a hard purge (rows persist in the DB; spike §7).
func (c *Client) SessionDeleteV2(ctx context.Context, sessionID string) error {
	if err := validateSessionID(sessionID); err != nil {
		return err
	}
	op := "DELETE /api/session/" + sessionID + " (2.x)"
	req, err := http.NewRequestWithContext(ctx, http.MethodDelete, c.baseURL+"/api/session/"+sessionID, nil)
	if err != nil {
		return fmt.Errorf("%s: build request: %w", op, err)
	}
	req.SetBasicAuth(agentd.AuthUsername, c.password)
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("%s: %w", op, err)
	}
	defer func() { _, _ = io.Copy(io.Discard, resp.Body); _ = resp.Body.Close() }()
	if resp.StatusCode >= 400 {
		errBody, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		var tagErr v2ErrorBody
		if resp.StatusCode == http.StatusNotFound && len(errBody) > 0 && json.Unmarshal(errBody, &tagErr) == nil && tagErr.Tag == "SessionNotFoundError" {
			return nil // idempotent miss (#2176 rule)
		}
		return classifyV2Error(op, resp.StatusCode, errBody)
	}
	return nil
}

// AbortV2 interrupts a session's current turn (POST
// /api/session/:id/interrupt — the 2.x rewrite's restored interrupt
// surface, operationId session.interrupt; the V1 /session/:id/abort
// route group is deleted → 405). No request body; 200 answers
// {"interrupted":bool}. 404 keeps the V1 arm's typed not-found verdict
// (#2190: aborting an absent session classifies for the #1663
// near-miss clause).
func (c *Client) AbortV2(ctx context.Context, sessionID string) error {
	if err := validateSessionID(sessionID); err != nil {
		return err
	}
	op := "POST /api/session/" + sessionID + "/interrupt (2.x)"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+"/api/session/"+sessionID+"/interrupt", bytes.NewReader([]byte("{}")))
	if err != nil {
		return fmt.Errorf("%s: build request: %w", op, err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.SetBasicAuth(agentd.AuthUsername, c.password)
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("%s: %w", op, err)
	}
	defer func() { _, _ = io.Copy(io.Discard, resp.Body); _ = resp.Body.Close() }()
	if resp.StatusCode >= 400 {
		errBody, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		err := fmt.Errorf("%s returned %d: %s", op, resp.StatusCode, strings.TrimSpace(string(errBody)))
		if resp.StatusCode == http.StatusNotFound {
			return &agent.SessionNotFoundError{Err: err}
		}
		return err
	}
	return nil
}

// CompactV2 requests a compaction (POST /api/session/:id/compact, body
// {} — the 2.x route that retires the V1 /summarize workaround, #2145).
// The response is an INBOX item (type "compaction") delivered through
// the session's inbox — not a completed summary: the compaction runs as
// a turn (events session.compaction.started → .delta → .ended|.failed;
// the failure path was live-captured in the spike). The summarizer is
// the session's model — set it first via the model route when a
// specific one is wanted; there is no providerID/modelID body anymore.
func (c *Client) CompactV2(ctx context.Context, sessionID string) (*InboxItemV2, error) {
	if err := validateSessionID(sessionID); err != nil {
		return nil, err
	}
	var item InboxItemV2
	if err := c.doV2(ctx, http.MethodPost, c.baseURL+"/api/session/"+sessionID+"/compact", []byte("{}"), &item); err != nil {
		return nil, err
	}
	return &item, nil
}

// ListModelsV2 fetches the model catalog (GET /api/model — the 2.x
// replacement for V1 GET /provider + /config/providers, the exact
// surface 1.19.5 broke). Returns the raw JSON body: the per-model
// limit/capabilities/cost entries are parsed by the same contract
// parsers as the V1 catalogs (the shapes are close enough that
// parseProviderCatalogForContract handles both; the caller-level
// unification is the consumer port's job).
func (c *Client) ListModelsV2(ctx context.Context) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+"/api/model", nil)
	if err != nil {
		return nil, fmt.Errorf("build GET /api/model: %w", err)
	}
	req.SetBasicAuth(agentd.AuthUsername, c.password)
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("GET /api/model: %w", err)
	}
	defer func() { _, _ = io.Copy(io.Discard, resp.Body); _ = resp.Body.Close() }()
	if resp.StatusCode >= 400 {
		errBody, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return nil, fmt.Errorf("GET /api/model returned %d: %s", resp.StatusCode, string(errBody))
	}
	return io.ReadAll(io.LimitReader(resp.Body, providerCatalogReadLimit))
}
