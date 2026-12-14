// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package app

// board_model_probe_test.go — the workspace model health probe's
// decision pins (2026-12-13 incident). The prober's classification is
// pinned against a synthetic provider (httptest): the closed verdict
// vocabulary (healthy | 429 | unresolvable), the verbatim provider
// text in Detail, the honesty rules (unprobed renders unresolvable,
// never healthy), and the cheap-read contract (the health read serves
// the cached verdict — no I/O).

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/lenaxia/llmsafespaces/pkg/board"
)

func probeForTest(t *testing.T, url string) *boardModelProbe {
	t.Helper()
	p := newBoardModelProbe(nil, apiConfigModelProbe{
		Enabled:      true,
		BaseURL:      url,
		Model:        "glm-5.3-flash",
		IntervalSecs: 1,
		TimeoutSecs:  2,
	})
	if p == nil {
		t.Fatal("enabled probe must construct")
	}
	return p
}

// The one-token completion request shape (cheap by contract).
func TestBoardModelProbe_RequestShape(t *testing.T) {
	var gotBody []byte
	var gotPath string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotBody, _ = io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"ok"}}]}`))
	}))
	defer srv.Close()

	p := probeForTest(t, srv.URL)
	p.probeOnce(context.Background())
	v := p.DefaultModelProbe(context.Background())
	if v.Status != board.ModelProbeHealthy {
		t.Fatalf("verdict: %+v", v)
	}
	if v.ID != "glm-5.3-flash" {
		t.Fatalf("model id: %q", v.ID)
	}
	if v.LastProbe.IsZero() {
		t.Fatal("last_probe zero on a probed surface")
	}
	if !strings.HasSuffix(gotPath, "/chat/completions") {
		t.Fatalf("probe path: %q", gotPath)
	}
	var shape struct {
		MaxTokens int `json:"max_tokens"`
	}
	if err := json.Unmarshal(gotBody, &shape); err != nil || shape.MaxTokens != 1 {
		t.Fatalf("max_tokens: %s (%v) — one-token completion", gotBody, err)
	}
}

// The incident's class: a 429 renders "429" with the provider's text
// VERBATIM.
func TestBoardModelProbe_429CarriesVerbatim(t *testing.T) {
	const verbatim = `{"error":{"message":"No deployments available for selected model, Try again in 300 seconds. Passed model=glm-5.3-flash"}}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte(verbatim))
	}))
	defer srv.Close()

	p := probeForTest(t, srv.URL)
	p.probeOnce(context.Background())
	v := p.DefaultModelProbe(context.Background())
	if v.Status != board.ModelProbe429 {
		t.Fatalf("verdict: %+v", v)
	}
	if !strings.Contains(v.Detail, "No deployments available for selected model") {
		t.Fatalf("detail: %q", v.Detail)
	}
}

// Every other failure renders unresolvable with its reason.
func TestBoardModelProbe_FailuresRenderUnresolvable(t *testing.T) {
	t.Run("5xx", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusInternalServerError)
		}))
		defer srv.Close()
		p := probeForTest(t, srv.URL)
		p.probeOnce(context.Background())
		if v := p.DefaultModelProbe(context.Background()); v.Status != board.ModelProbeUnresolvable {
			t.Fatalf("verdict: %+v", v)
		}
	})
	t.Run("connection refused", func(t *testing.T) {
		p := probeForTest(t, "http://127.0.0.1:1")
		p.probeOnce(context.Background())
		if v := p.DefaultModelProbe(context.Background()); v.Status != board.ModelProbeUnresolvable {
			t.Fatalf("verdict: %+v", v)
		}
	})
	t.Run("empty choices", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte(`{"choices":[]}`))
		}))
		defer srv.Close()
		p := probeForTest(t, srv.URL)
		p.probeOnce(context.Background())
		if v := p.DefaultModelProbe(context.Background()); v.Status != board.ModelProbeUnresolvable {
			t.Fatalf("verdict: %+v", v)
		}
	})
}

// Honesty: a never-probed surface renders unresolvable with its reason
// (never healthy, never a zero-valued fake).
func TestBoardModelProbe_NeverProbedRendersUnresolvable(t *testing.T) {
	p := probeForTest(t, "http://127.0.0.1:1")
	v := p.DefaultModelProbe(context.Background())
	if v.Status != board.ModelProbeUnresolvable || v.LastProbe.IsZero() == false {
		t.Fatalf("verdict: %+v", v)
	}
	if !strings.Contains(v.Detail, "never ran") {
		t.Fatalf("detail: %q", v.Detail)
	}
}

// Disabled = nil (the line-absent shape); baseURL unwired = an
// unresolvable line (loud, never silent).
func TestBoardModelProbe_ConfigShapes(t *testing.T) {
	if p := newBoardModelProbe(nil, apiConfigModelProbe{Enabled: false, BaseURL: "http://x"}); p != nil {
		t.Fatal("disabled probe must construct nil")
	}
	p := newBoardModelProbe(nil, apiConfigModelProbe{Enabled: true, Model: "glm-5.3-flash"})
	p.probeOnce(context.Background())
	v := p.DefaultModelProbe(context.Background())
	if v.Status != board.ModelProbeUnresolvable || !strings.Contains(v.Detail, "baseURL") {
		t.Fatalf("unwired baseURL verdict: %+v", v)
	}
}

// The verdict ID falls back to the config model when the DB is
// unreachable (nil pool) — the honest degraded shape.
func TestBoardModelProbe_ModelResolveNilPool(t *testing.T) {
	p := newBoardModelProbe(nil, apiConfigModelProbe{Enabled: true})
	if m := p.resolveModels(context.Background()); m != nil {
		t.Fatalf("nil pool resolves nothing: %v", m)
	}
}
