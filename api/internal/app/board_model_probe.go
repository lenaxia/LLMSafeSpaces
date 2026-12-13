// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package app

// board_model_probe.go — the workspace model health probe (2026-12-13
// provider-exhaustion incident). A control-plane synthetic generation:
// ONE-token completion of the workspace default model on a ticker, its
// verdict cached and surfaced in board_health's default_model line
// (pkg/board/model_probe.go) — the spawn surface's health without the
// hand-probing the responders did all incident long (FLASH-READY /
// PROBE-READY).
//
// Placement (the "controller-side" clause, stated as an assumption in
// the worklog): the API is the control-plane service that serves
// board_health and already makes outbound provider calls (the
// imagefactory explainer); the K8s controller binary has no board-store
// path and no completion credentials. The probe NEVER runs inside
// worker pods — it observes the same generation path from outside,
// which is the point.
//
// The model resolves from config when set, else from the workspaces'
// default_model column (DISTINCT, bounded) — the workspace default
// model IS the model the next spawned worker session gets, which is
// exactly the surface the orchestrator is asking about.
//
// Honesty rules: an unprobed surface renders unresolvable (never
// healthy); a 429 renders "429" with the provider's error text
// verbatim in Detail (the incident's diagnosis class); a probe failure
// or an unresolvable model renders unresolvable with the reason; the
// verdict is a cache — the health read never performs I/O.

import (
	"bytes"
	"context"
	"encoding/json"
	"expvar"
	"fmt"
	"io"
	"net/http"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/lenaxia/llmsafespaces/pkg/board"
)

// Probe gauges (the "never silent" surface — /debug/vars).
var (
	boardModelProbeRuns       expvar.Int
	boardModelProbe429s       expvar.Int
	boardModelProbeUnresolv   expvar.Int
	boardModelProbeHealthy    expvar.Int
	boardModelProbeResolves   expvar.Int
	boardModelProbeResolveErr expvar.Int
)

func init() {
	expvar.Publish("board_model_probe_runs_total", &boardModelProbeRuns)
	expvar.Publish("board_model_probe_429s_total", &boardModelProbe429s)
	expvar.Publish("board_model_probe_unresolvables_total", &boardModelProbeUnresolv)
	expvar.Publish("board_model_probe_healthy_total", &boardModelProbeHealthy)
	expvar.Publish("board_model_probe_model_resolves_total", &boardModelProbeResolves)
	expvar.Publish("board_model_probe_model_resolve_errors_total", &boardModelProbeResolveErr)
}

const (
	// boardModelProbeIntervalDefault is the probe cadence (the spawn
	// surface's health clock; 60s is cheap and fresh enough for a
	// degradation that announces itself in seconds-to-minutes).
	boardModelProbeIntervalDefault = 60 * time.Second
	boardModelProbeIntervalMin     = 10 * time.Second
	// boardModelProbeTimeoutDefault bounds ONE probe completion (a
	// one-token answer; anything slower is an unhealthy surface).
	boardModelProbeTimeoutDefault = 15 * time.Second
	// boardModelProbeMaxModels bounds the DISTINCT default-model probe
	// set (one model per workspace, in practice one platform-wide; a
	// fleet of defaults probes the first four and names the bound).
	boardModelProbeMaxModels = 4
	// boardModelProbeDetailMax bounds the cached Detail (the provider's
	// verbatim text, truncated at the cache edge).
	boardModelProbeDetailMax = 512
)

// apiConfigModelProbe mirrors config.ModelProbe's inline shape (named
// so the wiring passes it structurally; the mapstructure tags must stay
// in lockstep with api/internal/config/config.go).
type apiConfigModelProbe struct {
	Enabled      bool   `mapstructure:"enabled"`
	BaseURL      string `mapstructure:"baseUrl"`
	APIKey       string `mapstructure:"apiKey"`
	Model        string `mapstructure:"model"`
	IntervalSecs int    `mapstructure:"intervalSecs"`
	TimeoutSecs  int    `mapstructure:"timeoutSecs"`
	MaxModels    int    `mapstructure:"maxModels"`
}

// boardModelProbeConfig is the prober's resolved config.
type boardModelProbeConfig struct {
	baseURL   string
	apiKey    string
	model     string // "" = resolve from the workspaces
	interval  time.Duration
	timeout   time.Duration
	maxModels int
}

// boardModelProbe is the prober: the loop + the cached verdict.
type boardModelProbe struct {
	cfg  boardModelProbeConfig
	pool *pgxpool.Pool
	http *http.Client

	mu      sync.Mutex
	verdict board.HealthDefaultModel
}

// newBoardModelProbe resolves the config (defaults applied; zero
// negative values); enabled=false returns nil (the line-absent shape).
// The config rides the named app-level type (config.ModelProbe's
// inline shape) so the wiring passes it structurally.
func newBoardModelProbe(pool *pgxpool.Pool, cfg apiConfigModelProbe) *boardModelProbe {
	if !cfg.Enabled {
		return nil
	}
	c := boardModelProbeConfig{
		baseURL:   cfg.BaseURL,
		apiKey:    cfg.APIKey,
		model:     cfg.Model,
		interval:  boardModelProbeIntervalDefault,
		timeout:   boardModelProbeTimeoutDefault,
		maxModels: boardModelProbeMaxModels,
	}
	if cfg.IntervalSecs > 0 {
		c.interval = time.Duration(cfg.IntervalSecs) * time.Second
	}
	if c.interval < boardModelProbeIntervalMin {
		c.interval = boardModelProbeIntervalMin
	}
	if cfg.TimeoutSecs > 0 {
		c.timeout = time.Duration(cfg.TimeoutSecs) * time.Second
	}
	if cfg.MaxModels > 0 {
		c.maxModels = cfg.MaxModels
	}
	p := &boardModelProbe{
		cfg:  c,
		pool: pool,
		http: &http.Client{Timeout: c.timeout},
	}
	p.mu.Lock()
	p.verdict = board.HealthDefaultModel{Status: board.ModelProbeUnresolvable, Detail: "probe never ran yet"}
	p.mu.Unlock()
	return p
}

// Start drives the loop: probe once at boot (a stale-free first
// verdict), then on the ticker.
func (p *boardModelProbe) Start(ctx context.Context) {
	if p == nil {
		return
	}
	go func() {
		p.probeOnce(ctx)
		tick := time.NewTicker(p.cfg.interval)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
				p.probeOnce(ctx)
			}
		}
	}()
}

// DefaultModelProbe is the board seam: the cached verdict (no I/O).
func (p *boardModelProbe) DefaultModelProbe(_ context.Context) *board.HealthDefaultModel {
	if p == nil {
		return nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	v := p.verdict
	return &v
}

// probeOnce runs one probe pass and caches the verdict.
func (p *boardModelProbe) probeOnce(ctx context.Context) {
	models := p.resolveModels(ctx)
	boardModelProbeResolves.Add(1)
	if len(models) == 0 {
		boardModelProbeResolveErr.Add(1)
		p.cache(board.HealthDefaultModel{
			ID:        p.cfg.model,
			Status:    board.ModelProbeUnresolvable,
			LastProbe: time.Now().UTC(),
			Detail:    "no workspace default model configured",
		})
		return
	}
	verdict := board.HealthDefaultModel{LastProbe: time.Now().UTC()}
	worst := board.ModelProbeHealthy
	worstDetail := ""
	var extraDetails []string
	for i, m := range models {
		st, detail := p.probeModel(ctx, m)
		if i == 0 {
			verdict.ID = m
		} else {
			extraDetails = append(extraDetails, fmt.Sprintf("%s: %s (%s)", m, st, detail))
		}
		switch st {
		case board.ModelProbeUnresolvable:
			// unresolvable dominates 429 (a dead surface, not a busy one)
			worst = board.ModelProbeUnresolvable
			worstDetail = detail
		case board.ModelProbe429:
			if worst == board.ModelProbeHealthy {
				worst = board.ModelProbe429
				worstDetail = detail
			}
		}
	}
	verdict.Status = worst
	verdict.Detail = worstDetail // the worst class's verbatim rides the line
	if len(extraDetails) > 0 {
		extra := extraDetails[0]
		if len(extraDetails) > 1 {
			extra += fmt.Sprintf(" (+%d more, bounded at %d)", len(extraDetails)-1, p.cfg.maxModels)
		}
		if verdict.Detail == "" {
			verdict.Detail = extra
		} else {
			verdict.Detail += "; " + extra
		}
	}
	boardModelProbeRuns.Add(1)
	switch worst {
	case board.ModelProbe429:
		boardModelProbe429s.Add(1)
	case board.ModelProbeUnresolvable:
		boardModelProbeUnresolv.Add(1)
	default:
		boardModelProbeHealthy.Add(1)
	}
	p.cache(verdict)
}

// cache stores the verdict bounded (the Detail truncation is the cache
// edge — the health read renders verbatim within the bound).
func (p *boardModelProbe) cache(v board.HealthDefaultModel) {
	if len(v.Detail) > boardModelProbeDetailMax {
		v.Detail = v.Detail[:boardModelProbeDetailMax]
	}
	p.mu.Lock()
	p.verdict = v
	p.mu.Unlock()
}

// resolveModels resolves the probe set: the configured model, else the
// DISTINCT workspace default_model (bounded).
func (p *boardModelProbe) resolveModels(ctx context.Context) []string {
	if p.cfg.model != "" {
		return []string{p.cfg.model}
	}
	if p.pool == nil {
		return nil
	}
	rows, err := p.pool.Query(ctx,
		`SELECT DISTINCT default_model FROM workspaces WHERE default_model <> '' ORDER BY default_model LIMIT $1`,
		p.cfg.maxModels)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var m string
		if rows.Scan(&m) == nil && m != "" {
			out = append(out, m)
		}
	}
	return out
}

// probeModel runs the ONE-token synthetic completion and classifies.
func (p *boardModelProbe) probeModel(ctx context.Context, model string) (status, detail string) {
	if p.cfg.baseURL == "" {
		return board.ModelProbeUnresolvable, "probe baseURL unwired"
	}
	body, err := json.Marshal(map[string]any{
		"model":      model,
		"max_tokens": 1,
		"messages":   []map[string]string{{"role": "user", "content": "ping"}},
	})
	if err != nil {
		return board.ModelProbeUnresolvable, err.Error()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, p.cfg.baseURL+"/chat/completions", bytes.NewReader(body))
	if err != nil {
		return board.ModelProbeUnresolvable, err.Error()
	}
	req.Header.Set("Content-Type", "application/json")
	if p.cfg.apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+p.cfg.apiKey)
	}
	resp, err := p.http.Do(req)
	if err != nil {
		return board.ModelProbeUnresolvable, err.Error()
	}
	defer func() { _ = resp.Body.Close() }()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 8192))
	switch {
	case resp.StatusCode == http.StatusOK:
		// A 200 WITHOUT a completion body is not a healthy generation
		// (the empty-completion class the incident rode on — honest
		// unresolvable, never a fabricated healthy verdict).
		var shaped struct {
			Choices []json.RawMessage `json:"choices"`
		}
		if json.Unmarshal(raw, &shaped) == nil && len(shaped.Choices) == 0 {
			return board.ModelProbeUnresolvable, "200 without a completion (empty choices)"
		}
		return board.ModelProbeHealthy, ""
	case resp.StatusCode == http.StatusTooManyRequests:
		return board.ModelProbe429, verbatimError(raw, resp.Status)
	default:
		return board.ModelProbeUnresolvable, verbatimError(raw, resp.Status)
	}
}

// verbatimError extracts the provider's error text verbatim from a
// response body (the OpenAI-compatible error shape first, else the raw
// body), falling back to the HTTP status.
func verbatimError(raw []byte, httpStatus string) string {
	var shaped struct {
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if json.Unmarshal(raw, &shaped) == nil && shaped.Error.Message != "" {
		return shaped.Error.Message
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) > 0 {
		return string(trimmed)
	}
	return httpStatus
}
