// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

// model_preflight_test.go — the model-catalog probe's born-red pins
// (the 2026-12-20 storm's spawn-leg class): the probe rides the same
// gateway every dispatch rides, and a flapping gateway serves HTML
// error pages mid-window ("parse: invalid character '<'"). The probe's
// bounded retry smooths the transient window; the A8 fail-loud posture
// stands after the attempts. Born-RED: against the no-retry shape the
// transient leg fails at the FIRST call (the spawn dies — the storm's
// own shape: 5 null-assignee claims piled up while manual dispatch,
// which never probes, worked).

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/lenaxia/llmsafespaces/pkg/agent"
	"github.com/lenaxia/llmsafespaces/pkg/session"
)

// scriptedProbeClient is the probe's transport double: the scripted
// error sequence per call, then the models. Only AvailableModels is
// exercised (the probe's one call).
type scriptedProbeClient struct {
	agent.SeamClient // embedded: the unexercised methods never call through
	calls            atomic.Int64
	script           []error // per-call errors; nil = succeed
	models           []session.ModelInfo
}

func (s *scriptedProbeClient) AvailableModels(context.Context) ([]session.ModelInfo, error) {
	n := int(s.calls.Add(1))
	if n <= len(s.script) {
		if err := s.script[n-1]; err != nil {
			return nil, err
		}
	}
	return s.models, nil
}

func withScriptedProbe(t *testing.T, sc *scriptedProbeClient) {
	t.Helper()
	prev := seamClientFactory
	seamClientFactory = func(string) agent.SeamClient { return sc }
	t.Cleanup(func() { seamClientFactory = prev })
}

// TestModelPreflight_TransientProbeErrorRetries — the gateway's HTML
// error page is a TRANSPORT fact, not a catalog fact: the probe retries
// the transient window and the spawn proceeds. Born-RED: against the
// no-retry shape the first parse error kills the probe (the call count
// would be 1 and the spawn refused — the storm's null-assignee claims).
func TestModelPreflight_TransientProbeErrorRetries(t *testing.T) {
	htmlErr := errors.New("opencode provider catalog: parse: invalid character '<' looking for beginning of value")
	sc := &scriptedProbeClient{
		script: []error{htmlErr, htmlErr}, // two flaps, then the gateway serves
		models: []session.ModelInfo{{ID: "glm-5.3", Provider: "thekaocloud"}},
	}
	withScriptedProbe(t, sc)

	q, _, _, failCode, failDetail := harnessModelCatalog(context.Background(), "pw")
	if failCode != "" {
		t.Fatalf("the transient window must not fail the probe: code=%q detail=%q", failCode, failDetail)
	}
	if n := sc.calls.Load(); n != 3 {
		t.Fatalf("the probe called %d times, want exactly 3 (the bounded retries — born-red: the no-retry shape stops at 1)", n)
	}
	if !q["thekaocloud/glm-5.3"] {
		t.Fatalf("the models landed in the qualified set (the provider/id form)")
	}
}

// TestModelPreflight_PersistentFailureFailsLoudAfterAttempts — the A8
// posture stands: a genuinely unprovable catalog fails the probe after
// EXACTLY the bounded attempts (no hammering — the bounded retries are
// the transient smoothing, never an unbounded loop).
func TestModelPreflight_PersistentFailureFailsLoudAfterAttempts(t *testing.T) {
	sc := &scriptedProbeClient{
		script: []error{errors.New("catalog unavailable"), errors.New("catalog unavailable"), errors.New("catalog unavailable"), errors.New("catalog unavailable")},
	}
	withScriptedProbe(t, sc)

	// A DISTINCT password: the cache is password-keyed (the transient
	// leg's success must not serve this pin — the probes are per-pod).
	_, _, _, failCode, failDetail := harnessModelCatalog(context.Background(), "pw-persistent")
	if failCode != "model_catalog_failed" {
		t.Fatalf("failCode = %q, want model_catalog_failed (the fail-loud posture stands after the attempts)", failCode)
	}
	if !strings.Contains(failDetail, "could not be probed") {
		t.Fatalf("the detail must carry the probe failure verbatim: %q", failDetail)
	}
	if n := sc.calls.Load(); n != 3 {
		t.Fatalf("the probe called %d times, want exactly 3 (the bounded attempts — never a hammering loop)", n)
	}
}
