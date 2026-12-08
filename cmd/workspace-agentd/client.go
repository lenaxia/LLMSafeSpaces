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

	// v2Server is the CONSTRUCTION-time server-generation pin (the
	// 2.4.5 port, #2238): true = the opencode 2.x HttpApi, and every
	// generation-dispatching surface the tracker consumes (the SSE
	// subscribe route, the live-turn registry fetch) picks its V2 arm.
	// The zero value (unknown) is V1 — the mixed-fleet rollback
	// posture, byte-identical V1 wire — mirroring the pkg/agent/
	// opencode seam's WithServerGeneration shape. Set once at
	// construction, read-only afterwards: the supervisor wiring pins
	// it from the binary truth before any consumer goroutine starts;
	// it is NEVER probed per call.
	v2Server bool
}

// withServerGeneration pins the server generation on the client (the
// construction-time truth — the agentd twin of the opencode seam's
// WithServerGeneration). Callers: the pod wiring (main), tests pinning
// either generation. After construction the pin is immutable.
func (c *OpenCodeClient) withServerGeneration(v2 bool) *OpenCodeClient {
	c.v2Server = v2
	return c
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
// roll-classified infrastructure loss (#1732): POST /session/:id/message
// with a plain text part — the same user-message wire shape the adapter
// uses (admit-and-schedule on the harness side). The fixed audit text
// (TurnResumeText) makes every auto-resume identifiable in the
// transcript.
func (c *OpenCodeClient) ResumeTurn(ctx context.Context, sessionID, text string) error {
	body, err := json.Marshal(map[string]any{
		"parts": []map[string]string{{"type": "text", "text": text}},
	})
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost,
		getAgentAddr()+"/session/"+sessionID+"/message", bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.SetBasicAuth(agentd.AuthUsername, c.password)
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.client.Do(req)
	if err != nil {
		// #2045: an await-headers timeout (client whole-request timeout
		// or ctx deadline) is the prompt-path wedge's wire signature —
		// classified so the admission canary can count it per session.
		// Fast 4xx refusals and slow-BODY timeouts never classify (Do
		// returned; the drain below ignores body errors).
		if classified := classifyAdmission(sessionID, err); classified != nil {
			return classified
		}
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode >= 400 {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return fmt.Errorf("POST /session/%s/message returned %d: %s", sessionID, resp.StatusCode, strings.TrimSpace(string(b)))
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

func (c *OpenCodeClient) IsHealthy(ctx context.Context) (bool, string, error) {
	resp, err := c.doRequest(ctx, "/global/health")
	if err != nil {
		return false, "", err
	}
	defer func() { _ = resp.Body.Close() }()
	var result struct {
		Healthy bool   `json:"healthy"`
		Version string `json:"version"`
	}
	if err := decodeStrict(resp.Body, &result); err != nil {
		return false, "", err
	}
	return result.Healthy, result.Version, nil
}

func (c *OpenCodeClient) ConnectedProviders(ctx context.Context) ([]string, error) {
	resp, err := c.doRequest(ctx, "/provider")
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	var result struct {
		Connected []string `json:"connected"`
	}
	if err := decodeStrict(resp.Body, &result); err != nil {
		return nil, err
	}
	return result.Connected, nil
}

func (c *OpenCodeClient) ConfiguredProviderCount(ctx context.Context) (int, error) {
	resp, err := c.doRequest(ctx, "/config/providers")
	if err != nil {
		return 0, err
	}
	defer func() { _ = resp.Body.Close() }()
	var result struct {
		Providers []struct{} `json:"providers"`
	}
	if err := decodeStrict(resp.Body, &result); err != nil {
		return 0, err
	}
	return len(result.Providers), nil
}

// ModelContextLimit queries /config/providers for the context window limit of a given model.
// Returns 0 if the model or limit cannot be found.
func (c *OpenCodeClient) ModelContextLimit(ctx context.Context, modelID, providerID string) int64 {
	resp, err := c.doRequest(ctx, "/config/providers")
	if err != nil {
		return 0
	}
	defer func() { _ = resp.Body.Close() }()
	var result struct {
		Providers []struct {
			ID     string `json:"id"`
			Models map[string]struct {
				ID    string `json:"id"`
				Limit struct {
					Context int64 `json:"context"`
				} `json:"limit"`
			} `json:"models"`
		} `json:"providers"`
	}
	// Fail-open 0 by contract (display value) — but strict and logged,
	// never a silent swallow (Rule 3; leg-10 drift visibility).
	if err := decodeStrict(resp.Body, &result); err != nil {
		log.Debug("ModelContextLimit: decode failed", zap.Error(err), zap.String("modelID", modelID), zap.String("providerID", providerID))
		return 0
	}
	for _, p := range result.Providers {
		if providerID != "" && p.ID != providerID {
			continue
		}
		if m, ok := p.Models[modelID]; ok && m.Limit.Context > 0 {
			return m.Limit.Context
		}
		// Fallback: search all models in this provider
		for _, m := range p.Models {
			if m.ID == modelID && m.Limit.Context > 0 {
				return m.Limit.Context
			}
		}
	}
	return 0
}

// GetSessionStatuses calls GET /session/status on the local opencode and
// returns the harness live-turn registry: session ID → status type
// ("idle", "busy", "retry", ...). #1672: the event-fed tracker misses
// turns that start inside SSE recycle/backoff gaps — this registry is
// the live truth the platform's own status consumers (session_metadata,
// the drain gate, the orphaned-tool repair) already read.
func (c *OpenCodeClient) GetSessionStatuses(ctx context.Context) (map[string]string, error) {
	resp, err := c.doRequest(ctx, "/session/status")
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return nil, fmt.Errorf("GET /session/status returned %d: %s", resp.StatusCode, string(body))
	}
	var raw map[string]struct {
		Type string `json:"type"`
	}
	// 64 KB cap, mirroring the pkg/agent/opencode twin (client.go
	// GetSessionStatuses): a session count in the thousands still fits
	// (~30 bytes/entry) while a runaway upstream stays bounded.
	if err := decodeStrict(io.LimitReader(resp.Body, 64*1024), &raw); err != nil {
		return nil, fmt.Errorf("GET /session/status: decode: %w", err)
	}
	result := make(map[string]string, len(raw))
	for id, info := range raw {
		result[id] = info.Type
	}
	return result, nil
}

// GetSessionActiveMap calls GET /api/session/active — the 2.x busy
// truth (spike §3: presence-only {data: {sesID: {type: "running"}};
// ABSENCE = idle) — and renders it in the live-turn registry's shape
// (session ID → status word): presence is a live turn, mapped onto
// "busy" — the lane-6 table's (session_status_vocab.go) live-turn
// word, so the registry floor and every sessionStatusSaysBusy consumer
// keep one vocabulary. The richer five-value vocabulary (retry/error/
// compacting) re-derives from session.execution.* events, which the
// tracker's SSE leg already marks. The mirrored twin of
// GetSessionStatuses (V1 → GET /session/status); the status bridge
// (session_tracker.go fetchLiveTurnRegistry) dispatches between the
// two on the client's construction-time generation pin.
func (c *OpenCodeClient) GetSessionActiveMap(ctx context.Context) (map[string]string, error) {
	resp, err := c.doRequest(ctx, (&opencode.DialectV2{}).SessionActivePath())
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return nil, fmt.Errorf("GET /api/session/active returned %d: %s", resp.StatusCode, string(body))
	}
	var active struct {
		Data map[string]struct {
			Type string `json:"type"`
		} `json:"data"`
	}
	// 64 KB cap, mirroring GetSessionStatuses: the active map is the
	// same registry shape (one live-turn entry per running session).
	if err := decodeStrict(io.LimitReader(resp.Body, 64*1024), &active); err != nil {
		return nil, fmt.Errorf("GET /api/session/active: decode: %w", err)
	}
	result := make(map[string]string, len(active.Data))
	for id := range active.Data {
		result[id] = "busy"
	}
	return result, nil
}

func (c *OpenCodeClient) ListSessions(ctx context.Context) ([]agentd.SessionInfo, error) {
	resp, err := c.doRequest(ctx, "/session")
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	// #1821 piece 2 / #1848 r1 robustness: a non-2xx must be an ERROR,
	// never a decodable empty list — cachedState keys the statusz
	// sessions_ok authority signal off this verdict, and a swallowed
	// error would render as an authoritative "no sessions".
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return nil, fmt.Errorf("GET /session: status %d", resp.StatusCode)
	}
	var sessions []struct {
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
	if err := decodeStrict(resp.Body, &sessions); err != nil {
		return nil, fmt.Errorf("GET /session: decode: %w", err)
	}
	result := make([]agentd.SessionInfo, len(sessions))
	for i, s := range sessions {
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
		// If title wasn't in list, fetch it individually
		if info.Title == "" {
			if title := c.fetchSessionTitle(ctx, s.ID); title != "" {
				info.Title = title
			}
		}
		result[i] = info
	}
	return result, nil
}

func (c *OpenCodeClient) fetchSessionTitle(ctx context.Context, sessionID string) string {
	resp, err := c.doRequest(ctx, "/session/"+sessionID)
	if err != nil {
		return ""
	}
	defer func() { _ = resp.Body.Close() }()
	var s struct {
		Title string `json:"title"`
	}
	// Best-effort by contract (a drifted title must never fail the
	// listing) — but the decode is strict and the failure is logged,
	// never silently swallowed (Rule 3; leg-10 drift visibility).
	if err := decodeStrict(resp.Body, &s); err != nil {
		log.Debug("fetchSessionTitle: decode failed", zap.Error(err), zap.String("sessionID", sessionID))
	}
	return s.Title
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
