// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/lenaxia/llmsafespaces/pkg/agent/opencode"
	"github.com/lenaxia/llmsafespaces/pkg/agentd"
	"go.uber.org/zap"
)

// OpenCodeClient is the HTTP client agentd uses to talk to the local
// opencode serve process. All requests use HTTP basic auth with the
// workspace password; the base URL comes from the package-level
// agentAddrAtomic (set once at boot, overridable in tests via
// setAgentAddr).
type OpenCodeClient struct {
	password string
	client   *http.Client
}

func (c *OpenCodeClient) doRequest(ctx context.Context, path string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, "GET", getAgentAddr()+path, nil)
	if err != nil {
		return nil, err
	}
	req.SetBasicAuth(agentd.AuthUsername, c.password)
	return c.client.Do(req)
}

// ResumeTurn re-prompts a session whose turn was interrupted by a
// roll-classified infrastructure loss (#1732): the fixed audit text
// (TurnResumeText) makes every auto-resume identifiable in the
// transcript. Admit-and-schedule — the prompt is FIRED, never awaited
// (a waiting resume could be the busy turn's own client).
//
// The wire (the 2.4.5 port, #2238 consumer 3/4): POST
// /api/session/:id/prompt (the dialect's prompt route) with the FLAT
// body {text, delivery: "queue"} — queue delivery is the
// queue-at-boundary semantics (spike §9.3: a prompt fired while a turn
// runs lands queued) — plus the id: resumeID when non-empty. The 2.x
// inbox is IDEMPOTENT by id (msg_-prefixed, spike §8): a re-drive of
// the same interrupted turn (SSE replay after reconnect, a supervisor
// restart re-observing the turn-end) re-POSTs the same id and the
// server dedupes — the resume survives restarts natively, one resume
// per interrupted turn regardless of how many times the classification
// re-fires. The 200 response's inbox item is drained, never awaited.
// #2045: an await-headers timeout (the prompt-path wedge's wire
// signature) is classified so the admission canary can count it per
// session.
func (c *OpenCodeClient) ResumeTurn(ctx context.Context, sessionID, resumeID, text string) error {
	body := map[string]any{
		"text":     text,
		"delivery": "queue",
	}
	if resumeID != "" {
		body["id"] = resumeID
	}
	raw, err := json.Marshal(body)
	if err != nil {
		return err
	}
	url := getAgentAddr() + (&opencode.DialectV2{}).SessionPromptPath(sessionID)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(raw))
	if err != nil {
		return err
	}
	req.SetBasicAuth(agentd.AuthUsername, c.password)
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.client.Do(req)
	if err != nil {
		if classified := classifyAdmission(sessionID, err); classified != nil {
			return classified
		}
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode >= 400 {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return fmt.Errorf("POST /api/session/%s/prompt returned %d: %s", sessionID, resp.StatusCode, strings.TrimSpace(string(b)))
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	return nil
}

// PatchSessionPart writes a part's terminal state through the harness's
// own part-update API (PATCH /session/:sid/message/:mid/part/:pid —
// operationId part.update). This is #2151 lane 7's store-side settle:
// the write persists the part row AND publishes the part-updated event,
// so every store reader and live subscriber sees the terminal state.
// The body is the harness's Part wire shape; the caller (the zombie
// sweep) builds it from a fresh read.
func (c *OpenCodeClient) PatchSessionPart(ctx context.Context, sessionID, messageID, partID string, body []byte) error {
	url := getAgentAddr() + "/session/" + sessionID + "/message/" + messageID + "/part/" + partID
	req, err := http.NewRequestWithContext(ctx, http.MethodPatch, url, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.SetBasicAuth(agentd.AuthUsername, c.password)
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.client.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode >= 400 {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return fmt.Errorf("PATCH /session/%s/message/%s/part/%s returned %d: %s",
			sessionID, messageID, partID, resp.StatusCode, strings.TrimSpace(string(b)))
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	return nil
}

// decodeStrict decodes exactly ONE JSON value and requires the stream
// to end there. A plain Decode silently accepts trailing bytes — the
// leg-10 wire-drift class (#1308: drifted or proxy-corrupted bytes
// riding a valid HTTP 200 parsing as a phantom success). Local twin of
// pkg/agent/opencode's helper (unexported, two owning packages).
func decodeStrict(r io.Reader, v any) error {
	dec := json.NewDecoder(r)
	if err := dec.Decode(v); err != nil {
		return err
	}
	if _, err := dec.Token(); err != io.EOF {
		if err != nil {
			return fmt.Errorf("trailing bytes after JSON value: %w", err)
		}
		return errors.New("trailing bytes after JSON value")
	}
	return nil
}

// IsHealthy probes the harness's own health route (the 2.4.5 port,
// #2238): GET /api/info — 2.x has no /global/health (that route
// answers the web-app HTML shell, spike §1); the info route answering
// 200-JSON with a version string IS the health verdict. The Server
// Info document is decoded strict: a 200 HTML shell (the dead-route
// trap) or a truncated body is a LOUD error, never a healthy verdict —
// the healthz watchdog restarts on error.
func (c *OpenCodeClient) IsHealthy(ctx context.Context) (bool, string, error) {
	resp, err := c.doRequest(ctx, (&opencode.DialectV2{}).InfoPath())
	if err != nil {
		return false, "", err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return false, "", fmt.Errorf("GET /api/info returned %d: %s", resp.StatusCode, string(body))
	}
	var info struct {
		Version string `json:"version"`
	}
	if err := decodeStrict(io.LimitReader(resp.Body, 8*1024), &info); err != nil {
		return false, "", fmt.Errorf("GET /api/info: decode: %w", err)
	}
	// The route answering a decodable ServerInfo with a version string
	// is the 2.x health verdict (2.x has no /global/health).
	return info.Version != "", info.Version, nil
}

// ConnectedProviders returns the harness's CONNECTED provider IDs —
// the statusz readiness input (ready = healthy && len(connected) > 0):
// GET /api/provider (the providers whose package is loaded — spike
// §6), the {data} envelope of provider records (id per row). A non-2xx
// or undecodable body is an error — never a decodable-empty catalog
// (the #1848 sessions_ok discipline: a swallowed HTML shell would
// render every pod NOT-ready).
func (c *OpenCodeClient) ConnectedProviders(ctx context.Context) ([]string, error) {
	resp, err := c.doRequest(ctx, (&opencode.DialectV2{}).ProviderListPath())
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return nil, fmt.Errorf("GET /api/provider returned %d: %s", resp.StatusCode, string(body))
	}
	var doc struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := decodeStrict(io.LimitReader(resp.Body, 256*1024), &doc); err != nil {
		return nil, fmt.Errorf("GET /api/provider: decode: %w", err)
	}
	ids := make([]string, 0, len(doc.Data))
	for _, p := range doc.Data {
		ids = append(ids, p.ID)
	}
	return ids, nil
}

// ConfiguredProviderCount returns how many providers the harness is
// CONFIGURED with (statusz's providers_configured display value): the
// distinct providerIDs of the /api/model catalog (spike §6 — the seam's
// ModelCapabilities precedent). Failures error loudly.
func (c *OpenCodeClient) ConfiguredProviderCount(ctx context.Context) (int, error) {
	rows, err := c.fetchModelCatalogV2(ctx)
	if err != nil {
		return 0, err
	}
	distinct := make(map[string]struct{}, len(rows))
	for _, m := range rows {
		distinct[m.ProviderID] = struct{}{}
	}
	return len(distinct), nil
}

// GetSessionActiveMap calls GET /api/session/active — the 2.x busy
// truth (spike §3: presence-only {data: {sesID: {type: "running"}}};
// ABSENCE = idle) — and renders it in the live-turn registry's shape
// (session ID → status word): presence is a live turn, mapped onto
// "busy" — the lane-6 table's (session_status_vocab.go) live-turn
// word, so the registry floor and every sessionStatusSaysBusy consumer
// keep one vocabulary. The richer five-value vocabulary (retry/error/
// compacting) re-derives from session.execution.* events, which the
// tracker's SSE leg already marks.
func (c *OpenCodeClient) GetSessionActiveMap(ctx context.Context) (map[string]string, error) {
	resp, err := c.doRequest(ctx, (&opencode.DialectV2{}).SessionActivePath())
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return nil, fmt.Errorf("GET /api/session/active returned %d: %s", resp.StatusCode, string(body))
	}
	var active struct {
		Data map[string]struct {
			Type string `json:"type"`
		} `json:"data"`
	}
	// 64 KB cap: a session count in the thousands still fits (~30
	// bytes/entry) while a runaway upstream stays bounded.
	if err := decodeStrict(io.LimitReader(resp.Body, 64*1024), &active); err != nil {
		return nil, fmt.Errorf("GET /api/session/active: decode: %w", err)
	}
	result := make(map[string]string, len(active.Data))
	for id := range active.Data {
		result[id] = "busy"
	}
	return result, nil
}

// fetchSessionTitleV2 reads a session's title: GET /api/session/{id}
// behind the {data} envelope. Best-effort by contract (a drifted title
// must never fail the listing) — but the decode is strict and the
// failure is logged.
func (c *OpenCodeClient) fetchSessionTitleV2(ctx context.Context, sessionID string) string {
	resp, err := c.doRequest(ctx, (&opencode.DialectV2{}).SessionGetPath(sessionID))
	if err != nil {
		return ""
	}
	defer func() { _ = resp.Body.Close() }()
	var doc struct {
		Data struct {
			Title string `json:"title"`
		} `json:"data"`
	}
	if err := decodeStrict(io.LimitReader(resp.Body, 64*1024), &doc); err != nil {
		log.Debug("fetchSessionTitleV2: decode failed", zap.Error(err), zap.String("sessionID", sessionID))
	}
	return doc.Data.Title
}

// ocSessionRowV2 is one GET /api/session row (the Session.Info subset
// statusz renders: id, title, tokens, model.id).
type ocSessionRowV2 struct {
	ID     string `json:"id"`
	Title  string `json:"title"`
	Tokens *struct {
		Input     int64 `json:"input"`
		Output    int64 `json:"output"`
		Reasoning int64 `json:"reasoning"`
		Cache     struct {
			Read  int64 `json:"read"`
			Write int64 `json:"write"`
		} `json:"cache"`
	} `json:"tokens"`
	Model *struct {
		ID string `json:"id"`
	} `json:"model"`
}

// ListSessions lists the harness sessions for statusz's session rows
// (#1848: only a successful list marks the cache authoritative —
// sessions_ok): the FIRST page of GET /api/session (50 rows — the
// sessionListV2 seam precedent) rendered as agentd.SessionInfo, Status
// defaulting "idle" (the tracker's SSE marks and the registry floor own
// the busy vocabulary). The #1848 r1 discipline holds: a non-2xx is an
// ERROR, never a decodable empty list.
func (c *OpenCodeClient) ListSessions(ctx context.Context) ([]agentd.SessionInfo, error) {
	resp, err := c.doRequest(ctx, (&opencode.DialectV2{}).SessionListPath())
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return nil, fmt.Errorf("GET /api/session: status %d", resp.StatusCode)
	}
	var page struct {
		Data []ocSessionRowV2 `json:"data"`
	}
	if err := decodeStrict(io.LimitReader(resp.Body, 4<<20), &page); err != nil {
		return nil, fmt.Errorf("GET /api/session: decode: %w", err)
	}
	result := make([]agentd.SessionInfo, len(page.Data))
	for i, s := range page.Data {
		info := agentd.SessionInfo{ID: s.ID, Title: s.Title, Status: "idle"}
		if s.Tokens != nil {
			info.Tokens = &agentd.SessionTokens{
				Input:      s.Tokens.Input,
				Output:     s.Tokens.Output,
				Reasoning:  s.Tokens.Reasoning,
				CacheRead:  s.Tokens.Cache.Read,
				CacheWrite: s.Tokens.Cache.Write,
			}
		}
		if s.Model != nil {
			info.Model = s.Model.ID
		}
		if info.Title == "" {
			if title := c.fetchSessionTitleV2(ctx, s.ID); title != "" {
				info.Title = title
			}
		}
		result[i] = info
	}
	return result, nil
}

// ocModelCatalogRowV2 is one GET /api/model row (the subset the
// compose legs read: modelID, providerID, limit.context).
type ocModelCatalogRowV2 struct {
	ModelID    string `json:"modelID"`
	ProviderID string `json:"providerID"`
	Limit      struct {
		Context int64 `json:"context"`
	} `json:"limit"`
}

// fetchModelCatalogV2 reads GET /api/model once (the configured
// provider count and the per-model context window). Shared by
// ConfiguredProviderCount and ModelContextLimit.
func (c *OpenCodeClient) fetchModelCatalogV2(ctx context.Context) ([]ocModelCatalogRowV2, error) {
	resp, err := c.doRequest(ctx, (&opencode.DialectV2{}).ModelCatalogPath())
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return nil, fmt.Errorf("GET /api/model returned %d: %s", resp.StatusCode, string(body))
	}
	var doc struct {
		Data []ocModelCatalogRowV2 `json:"data"`
	}
	// 4 MB cap — the same bound the seam's provider-catalog read uses
	// order-of-magnitude (the catalog is the /config/providers
	// replacement; a real catalog is well under this).
	if err := decodeStrict(io.LimitReader(resp.Body, 4<<20), &doc); err != nil {
		return nil, fmt.Errorf("GET /api/model: decode: %w", err)
	}
	return doc.Data, nil
}

// ModelContextLimit resolves a model's context window (statusz
// ContextUsed's TotalTokens — a display value): the /api/model catalog
// row matching modelID (providerID filters when given) carries
// limit.context (spike §6). Fail-open 0 by contract — but loud on
// decode failure, never a silent swallow.
func (c *OpenCodeClient) ModelContextLimit(ctx context.Context, modelID, providerID string) int64 {
	if modelID == "" {
		return 0
	}
	rows, err := c.fetchModelCatalogV2(ctx)
	if err != nil {
		log.Debug("ModelContextLimit: catalog read failed", zap.Error(err), zap.String("modelID", modelID))
		return 0
	}
	for _, m := range rows {
		if m.ModelID != modelID {
			continue
		}
		if providerID != "" && m.ProviderID != providerID {
			continue
		}
		if m.Limit.Context > 0 {
			return m.Limit.Context
		}
	}
	return 0
}

// fetchSessionPromptTokens recovers the most recent assistant prompt-token
// usage for a session by scanning its message history. Used by the
// fillGaps background loop to backfill sessions that started before the
// SSE tracker was connected.
func (c *OpenCodeClient) fetchSessionPromptTokens(ctx context.Context, sessionID string) int64 {
	fetchCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	resp, err := c.doRequest(fetchCtx, "/session/"+sessionID+"/message?limit=20")
	if err != nil {
		log.Debug("fetchSessionPromptTokens: request failed", zap.Error(err), zap.String("sessionID", sessionID))
		return 0
	}
	defer func() { _ = resp.Body.Close() }()

	var messages []struct {
		Info struct {
			Role   string `json:"role"`
			Tokens *struct {
				Input int64 `json:"input"`
				Cache struct {
					Read  int64 `json:"read"`
					Write int64 `json:"write"`
				} `json:"cache"`
			} `json:"tokens"`
		} `json:"info"`
	}
	if err := decodeStrict(io.LimitReader(resp.Body, 16<<20), &messages); err != nil {
		log.Debug("fetchSessionPromptTokens: decode failed", zap.Error(err), zap.String("sessionID", sessionID))
		return 0
	}

	// Mid-turn, the in-flight assistant message carries a ZEROED token
	// stamp until step completion (live-proven 2026-09-14 — same root
	// cause as the seam's SessionPromptTokens; post-#1342 interrupt-first
	// restarts can leave those stamps zeroed permanently, so skipping them
	// is what keeps fillGaps/statusz ContextUsed honest). A real
	// completion always carries input > 0; zero-total stamps are skipped.
	for i := len(messages) - 1; i >= 0; i-- {
		if messages[i].Info.Role != "assistant" || messages[i].Info.Tokens == nil {
			continue
		}
		if total := messages[i].Info.Tokens.Input + messages[i].Info.Tokens.Cache.Read + messages[i].Info.Tokens.Cache.Write; total > 0 {
			return total
		}
	}
	log.Debug("fetchSessionPromptTokens: no completed assistant step with tokens found", zap.String("sessionID", sessionID))
	return 0
}
