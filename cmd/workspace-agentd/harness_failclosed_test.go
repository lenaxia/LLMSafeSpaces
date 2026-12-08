// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

// harness_failclosed_test.go — the #2222 gap-1 born-red pins: every
// agentd harness branch fails CLOSED on an unknown harness value —
// the typed agent.UnknownHarnessError, never an opencode-shaped
// probe/write against a harness this build does not know.
//
// Pre-#2222 the branches failed OPEN to opencode: reloadArmFor sent
// opencode instance-dispose to ANY unknown harness, the zombie sweep
// armed its opencode store walk on any non-pi value, and the boot
// constructors selected the opencode arms wholesale. The "gustav"
// value below stands in for the third-harness/controller-skew class
// (a value the registry does not carry).

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap/zaptest"

	"github.com/lenaxia/llmsafespaces/pkg/agent"
	sec "github.com/lenaxia/llmsafespaces/pkg/secrets"
)

// unknownHarnessValue is the fail-closed fixture: a harness outside
// the registry (the third-harness-before-registration class).
const unknownHarnessValue = "gustav"

// requireUnknownHarnessVerdict asserts err is the typed fail-closed
// verdict naming the value and the site.
func requireUnknownHarnessVerdict(t *testing.T, err error, wantHarness string) {
	t.Helper()
	require.Error(t, err)
	var uhe *agent.UnknownHarnessError
	require.True(t, errors.As(err, &uhe), "expected *agent.UnknownHarnessError, got %T: %v", err, err)
	assert.Equal(t, wantHarness, uhe.Harness, "the verdict names the unknown value")
	assert.NotEmpty(t, uhe.Site, "the verdict names the refusing site")
	assert.True(t, errors.Is(err, agent.ErrUnknownHarness), "the verdict wraps the sentinel")
}

// TestReloadArmFor_UnknownHarness_FailsClosedTyped pins the named
// site (#2222 gap 1): reloadArmFor refuses an unknown harness with
// the typed verdict instead of selecting the opencode arm.
func TestReloadArmFor_UnknownHarness_FailsClosedTyped(t *testing.T) {
	arm, err := reloadArmFor(unknownHarnessValue)
	requireUnknownHarnessVerdict(t, err, unknownHarnessValue)
	assert.Empty(t, arm, "no arm is selected on refusal — never a default-harness probe")

	// The known values still select their arms (the parity pins).
	for h, want := range map[string]string{
		"":         reloadArmOpencode,
		"opencode": reloadArmOpencode,
		"pi":       reloadArmPi,
	} {
		arm, err := reloadArmFor(h)
		require.NoError(t, err, "harness %q", h)
		assert.Equal(t, want, arm, "harness %q", h)
	}
}

// TestAgentReloadHandler_UnknownHarness_NoDisposeProbe_TypedRefusal
// pins the wired route's fail-closed arm: an unknown harness answers
// 502 with the typed refusal — the opencode dispose probe is never
// constructed (nothing opencode-shaped listens on the harness port in
// this environment; a probe would burn to its 502 the same way a real
// wrong-shape probe would — the refusal must come from the arm, not
// from a dead probe).
func TestAgentReloadHandler_UnknownHarness_NoDisposeProbe_TypedRefusal(t *testing.T) {
	handler := agentReloadHandler(zaptest.NewLogger(t), unknownHarnessValue, "test-pw")

	req := httptest.NewRequest(http.MethodPost, "/v1/agent/reload", nil)
	req.Header.Set("Authorization", "Basic "+basicAuth("test-pw"))
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	require.Equal(t, http.StatusBadGateway, rec.Code, "the fail-closed arm refuses, body=%s", rec.Body.String())
	var body map[string]string
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
	assert.Contains(t, body["error"], unknownHarnessValue, "the refusal names the unknown harness")
	assert.Contains(t, body["error"], "unknown harness", "the typed verdict's grep anchor")

	// The wired arm is the fail-closed one — the statusz leg sees and
	// reports exactly this (never a silent opencode arm).
	assert.Equal(t, reloadArmUnknown, reloadSeamArmNow())
}

// TestReloadSeamLeg_UnknownHarness_FailsClosed pins the statusz leg:
// an unknown reported harness flips the leg (unrouted, typed detail).
func TestReloadSeamLeg_UnknownHarness_FailsClosed(t *testing.T) {
	leg := reloadSeamLeg(reloadArmUnknown, unknownHarnessValue)
	assert.False(t, leg.Routed, "the leg must not read as routed for an unknown harness")

	leg = reloadSeamLeg(reloadArmOpencode, unknownHarnessValue)
	assert.False(t, leg.Routed, "an opencode arm wired under an unknown harness must flip the leg")
}

// TestAgentdHarnessType_UnknownEnv_FailsClosed pins the validated
// resolver: "" resolves opencode (the mixed-fleet encoding); an
// unknown value is the typed refusal.
func TestAgentdHarnessType_UnknownEnv_FailsClosed(t *testing.T) {
	t.Run("absent = opencode", func(t *testing.T) {
		t.Setenv("AGENTD_HARNESS", "")
		got, err := agentdHarnessType(os.Getenv)
		require.NoError(t, err)
		assert.Equal(t, agent.AgentTypeOpenCode, got)
	})
	t.Run("unknown value", func(t *testing.T) {
		t.Setenv("AGENTD_HARNESS", unknownHarnessValue)
		got, err := agentdHarnessType(os.Getenv)
		requireUnknownHarnessVerdict(t, err, unknownHarnessValue)
		assert.Empty(t, got)
	})
}

// TestZombieSweep_UnknownHarness_Disarmed pins the sweep gate's
// fail-closed direction: an unknown harness arms NOTHING (the
// pre-#2222 !pi test armed the opencode-shaped sweep) and zero
// registry attempts are made.
func TestZombieSweep_UnknownHarness_Disarmed(t *testing.T) {
	t.Setenv("AGENTD_HARNESS", unknownHarnessValue)
	f := newFakeZombieHarness(t)
	f.sessions = []string{"ses_idle"}
	f.addRunningToolPart("ses_idle", "prt_z", time.Now().Add(-3*time.Hour), 0)

	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	s := startHarnessZombieSweeper(ctx, &OpenCodeClient{password: "pw", client: &http.Client{Timeout: 5 * time.Second}})
	require.Nil(t, s, "the sweeper must not start under an unknown harness")

	triggerHarnessZombieSweep()

	assert.Equal(t, 0, f.statusRequests, "zero /session/status attempts under an unknown harness (fail-closed, never the opencode-shaped probe)")
	assert.False(t, harnessZombieSweepArmed(os.Getenv), "the gate reads disarmed")
}

// TestBootConstructors_UnknownHarness_FailClosedTyped pins the boot
// arm-selection points: every constructor refuses an unknown harness
// with the typed verdict — never the opencode write sequence, config
// stamp, model-list probe, or auth-store PUT.
func TestBootConstructors_UnknownHarness_FailClosedTyped(t *testing.T) {
	t.Setenv("AGENTD_HARNESS", unknownHarnessValue)

	t.Run("materialize chain", func(t *testing.T) {
		chain, err := newMaterializeBootChain(loadMaterializeConfig(), os.Getenv, discardWriter())
		requireUnknownHarnessVerdict(t, err, unknownHarnessValue)
		assert.Nil(t, chain)
	})
	t.Run("runtime boot writer", func(t *testing.T) {
		w, err := newRuntimeBootConfigWriter(os.Getenv, "pw")
		requireUnknownHarnessVerdict(t, err, unknownHarnessValue)
		assert.Nil(t, w)
	})
	t.Run("relay injector kit", func(t *testing.T) {
		kit, err := newRelayInjectorKit(os.Getenv)
		requireUnknownHarnessVerdict(t, err, unknownHarnessValue)
		assert.Equal(t, relayInjectorKit{}, kit, "no opencode kit is wired on refusal")
	})
	t.Run("credential stager", func(t *testing.T) {
		// The stager keeps its signature (call-site plumbing is
		// wide); the ARM it returns refuses every call with the
		// typed verdict — the opencode auth-store PUT never runs.
		stage := newCredentialStager(os.Getenv, "pw", zaptest.NewLogger(t))
		require.NotNil(t, stage)
		err := stage(context.Background(), nil)
		requireUnknownHarnessVerdict(t, err, unknownHarnessValue)
	})
}

// discardWriter is a no-op io.Writer for the materialize chain's
// stderr (the typed error is asserted on the return, not the log).
func discardWriter() io.Writer { return io.Discard }

// TestSeamClient_UnknownHarness_FailsClosed pins the MCP seam's
// selection point: an unknown harness (or a registered harness with
// no seam arm yet) gets the REFUSING client — every tool call answers
// the typed verdict, never an opencode-shaped probe (the #2175
// dead-surface class).
func TestSeamClient_UnknownHarness_FailsClosed(t *testing.T) {
	t.Setenv("AGENTD_HARNESS", unknownHarnessValue)

	c := seamClientWithPassword("pw")
	require.NotNil(t, c)

	// The arm reports what it is (the statusz mcp leg's input).
	if reporter, ok := c.(agent.SeamArmReporter); ok {
		assert.Equal(t, "fail-closed:unknown-harness", reporter.SeamArm(), "the refusal names its arm")
	}

	// Every verb refuses with the typed verdict — spot the surface's
	// corners (send, raw, workflow executor, agent names).
	ctx := context.Background()
	_, err := c.SessionCreate(ctx, "")
	requireUnknownHarnessVerdict(t, err, unknownHarnessValue)

	_, err = c.SessionSend(ctx, "ses-1", "hi", "", nil)
	requireUnknownHarnessVerdict(t, err, unknownHarnessValue)

	_, err = c.SessionListRaw(ctx)
	requireUnknownHarnessVerdict(t, err, unknownHarnessValue)

	_, err = c.SessionSendAgent(ctx, "ses-1", "hi", "", "")
	requireUnknownHarnessVerdict(t, err, unknownHarnessValue)

	_, err = c.AgentNames(ctx)
	requireUnknownHarnessVerdict(t, err, unknownHarnessValue)

	assert.False(t, c.SessionCompactionCapable(), "the refusal is not compaction-capable")
}

// TestSeamClient_KnownHarnesses_KeepTheirArms pins the parity side:
// the opencode and pi selections are unchanged.
func TestSeamClient_KnownHarnesses_KeepTheirArms(t *testing.T) {
	t.Run("absent = opencode", func(t *testing.T) {
		t.Setenv("AGENTD_HARNESS", "")
		c := seamClientWithPassword("pw")
		if reporter, ok := c.(agent.SeamArmReporter); ok {
			assert.Equal(t, "opencode", reporter.SeamArm())
		}
	})
	t.Run("pi", func(t *testing.T) {
		t.Setenv("AGENTD_HARNESS", "pi")
		c := seamClientWithPassword("pw")
		if reporter, ok := c.(agent.SeamArmReporter); ok {
			assert.Equal(t, "pi", reporter.SeamArm())
		}
	})
}

// TestProviderInterchangeEntries_UnknownHarness_FailsClosed pins the
// interchange view's refusal: no provider entries are rendered (and
// no opencode auth-store filtering applied) for an unknown harness.
func TestProviderInterchangeEntries_UnknownHarness_FailsClosed(t *testing.T) {
	t.Setenv("AGENTD_HARNESS", unknownHarnessValue)
	staged := []sec.LLMProviderData{{Kind: "anthropic", Slug: "anthropic", APIKey: "sk-1"}}
	entries, err := providerInterchangeEntries(staged, os.Getenv)
	requireUnknownHarnessVerdict(t, err, unknownHarnessValue)
	assert.Nil(t, entries)
}

// TestHarnessZombieSweepArmed_PositiveKeying pins the gate's positive
// form: ONLY opencode arms the sweep — pi and any future registry
// member must decide HERE, never inherit the opencode-shaped walk.
func TestHarnessZombieSweepArmed_PositiveKeying(t *testing.T) {
	t.Setenv("AGENTD_HARNESS", "")
	assert.True(t, harnessZombieSweepArmed(os.Getenv), "the opencode store walk arms for the opencode harness")
	t.Setenv("AGENTD_HARNESS", "pi")
	assert.False(t, harnessZombieSweepArmed(os.Getenv), "pi carries no opencode part rows — disarmed")
	t.Setenv("AGENTD_HARNESS", unknownHarnessValue)
	assert.False(t, harnessZombieSweepArmed(os.Getenv), "unknown — disarmed (fail-closed)")
}
