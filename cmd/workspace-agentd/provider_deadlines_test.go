// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/lenaxia/llmsafespaces/pkg/agent"
	opencode "github.com/lenaxia/llmsafespaces/pkg/agent/opencode"
)

func TestProviderDeadlinesFromEnv(t *testing.T) {
	def := opencode.DefaultProviderDeadlines()
	cases := []struct {
		name string
		env  map[string]string
		want opencode.ProviderDeadlines
	}{
		{"unset → defaults", nil, def},
		{"set", map[string]string{envProviderFirstTokenTimeout: "30", envProviderStallTimeout: "120", envProviderRequestTimeout: "900"},
			opencode.ProviderDeadlines{FirstToken: 30 * time.Second, Stall: 2 * time.Minute, Request: 15 * time.Minute}},
		{"zero is the explicit opt-out", map[string]string{envProviderFirstTokenTimeout: "0"},
			opencode.ProviderDeadlines{FirstToken: 0, Stall: def.Stall, Request: def.Request}},
		{"malformed or negative never removes the deadline", map[string]string{envProviderFirstTokenTimeout: "5m", envProviderStallTimeout: "-1", envProviderRequestTimeout: " "}, def},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			for _, k := range []string{envProviderFirstTokenTimeout, envProviderStallTimeout, envProviderRequestTimeout} {
				t.Setenv(k, "")
				os.Unsetenv(k)
			}
			for k, v := range tc.env {
				t.Setenv(k, v)
			}
			if got := providerDeadlinesFromEnv(); got != tc.want {
				t.Fatalf("got %+v, want %+v", got, tc.want)
			}
		})
	}
}

// The production writer construction site renders the env's bounds into
// the provider blocks: the knob reaches opencode.
func TestNewOpenCodeConfigWriter_RendersProviderDeadlines(t *testing.T) {
	t.Setenv(envProviderFirstTokenTimeout, "30")
	t.Setenv(envProviderStallTimeout, "120")
	t.Setenv(envProviderRequestTimeout, "900")
	t.Setenv(agentConfigTargetDirEnv, "")
	path := filepath.Join(t.TempDir(), "agent-config.json")
	w := newOpenCodeConfigWriter(path)
	if err := w.SetProviders([]agent.ProviderEntry{{ID: "s4-mock", APIKey: "k", BaseURL: "http://mock/v1"}}); err != nil {
		t.Fatal(err)
	}
	if err := w.Rebuild(); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var cfg struct {
		Provider map[string]struct {
			Options map[string]any `json:"options"`
		} `json:"provider"`
	}
	if err := json.Unmarshal(raw, &cfg); err != nil {
		t.Fatal(err)
	}
	o := cfg.Provider["s4-mock"].Options
	if o["headerTimeout"] != float64(30000) || o["chunkTimeout"] != float64(120000) || o["timeout"] != float64(900000) {
		t.Fatalf("rendered options %v, want headerTimeout 30000, chunkTimeout 120000, timeout 900000", o)
	}
}

// The env names are the controller's wire (controller/internal/workspace
// provider_deadlines.go injects the same literals): pinned literally on
// both sides so a rename on one side reddens.
func TestProviderDeadlineEnvNames_MatchControllerWire(t *testing.T) {
	for got, want := range map[string]string{
		envProviderFirstTokenTimeout: "LLMSAFESPACES_PROVIDER_FIRST_TOKEN_TIMEOUT_SECONDS",
		envProviderStallTimeout:      "LLMSAFESPACES_PROVIDER_STALL_TIMEOUT_SECONDS",
		envProviderRequestTimeout:    "LLMSAFESPACES_PROVIDER_REQUEST_TIMEOUT_SECONDS",
	} {
		if got != want {
			t.Fatalf("env name %q, want %q", got, want)
		}
	}
}
