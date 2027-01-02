// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

// server_generation_test.go — pins the boot generation check
// (server_generation.go): opencode 1.x is refused at startup with a
// FATAL exit once its /api/info evidence holds for the confirm window;
// a 2.x answer (including after a boot window of 1.x-shaped or 5xx
// answers — the e845e1d1 incident) passes; a pi workspace is never
// checked; and the generation verdict every arm reads is constant 2.x.

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"
)

// fakeGenerationBackend serves the two /api/info shapes (2.x JSON /
// 1.x HTML shell) and counts the status-route hits for the seam
// dispatch assertion.
type fakeGenerationBackend struct {
	infoBody string // 2.x JSON or the 1.x HTML shell
	infoCode int
	// bootFor, when set, answers /api/info with bootBody/bootCode (a 2.x
	// server's boot window) for that WALL-CLOCK span from the first hit,
	// then the steady infoBody/infoCode answer. Time-based, not
	// hit-counted, so the pins never race the resolver's poll cadence
	// on a loaded runner.
	bootFor   time.Duration
	bootBody  string
	bootCode  int
	bootOnce  sync.Once
	bootUntil time.Time
	// flap5xx interleaves a 503 between the steady answers (every other
	// hit): 1.x evidence that never holds unbroken.
	flap5xx bool

	activeHits int
	statusHits int
	infoHits   int
}

func (f *fakeGenerationBackend) handler() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/info":
			f.infoHits++
			f.bootOnce.Do(func() { f.bootUntil = time.Now().Add(f.bootFor) })
			if f.bootFor > 0 && time.Now().Before(f.bootUntil) {
				if f.bootCode != 0 {
					w.WriteHeader(f.bootCode)
					_, _ = w.Write([]byte("bootstrapping"))
					return
				}
				w.Header().Set("Content-Type", "text/html")
				_, _ = w.Write([]byte(f.bootBody))
				return
			}
			if f.flap5xx && f.infoHits%2 == 0 {
				w.WriteHeader(http.StatusServiceUnavailable)
				_, _ = w.Write([]byte("bootstrapping"))
				return
			}
			if f.infoCode != 0 {
				w.WriteHeader(f.infoCode)
				_, _ = w.Write([]byte("gateway unavailable"))
				return
			}
			if len(f.infoBody) > 0 && f.infoBody[:1] == "{" {
				w.Header().Set("Content-Type", "application/json")
			} else {
				w.Header().Set("Content-Type", "text/html")
			}
			_, _ = w.Write([]byte(f.infoBody))
		case "/api/session/active":
			f.activeHits++
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"data":{"ses_1":{"type":"running"}}}`))
		case "/session/status":
			f.statusHits++
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"ses_1":{"type":"busy"}}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}
}

func withGenerationBackend(t *testing.T, backend *fakeGenerationBackend) {
	t.Helper()
	srv := httptest.NewServer(backend.handler())
	t.Cleanup(func() { srv.Close() })
	origAddr := getAgentAddr()
	t.Cleanup(func() { setAgentAddr(origAddr) })
	setAgentAddr(srv.URL)
	// Fast check tunables: the production confirm window is 10s.
	op, oc, ob := generationPollEvery, generationV1Confirm, generationCheckBound
	generationPollEvery, generationV1Confirm, generationCheckBound = 10*time.Millisecond, 150*time.Millisecond, 2*time.Second
	t.Cleanup(func() { generationPollEvery, generationV1Confirm, generationCheckBound = op, oc, ob })
}

const htmlShell = "<!doctype html><html><body>the web shell</body></html>"

// runGenerationCheck drives the boot check against the backend and
// reports the exit code it called (-1: no exit) and the logs.
func runGenerationCheck(t *testing.T, getenv func(string) string) (int, *observer.ObservedLogs) {
	t.Helper()
	core, logs := observer.New(zap.InfoLevel)
	client := &OpenCodeClient{password: "pw", client: &http.Client{Timeout: 2 * time.Second}}
	exitCode := -1
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	refuseUnsupportedServerGeneration(ctx, client, getenv, zap.New(core), func(code int) { exitCode = code })
	return exitCode, logs
}

func opencodeEnv(k string) string {
	if k == envAgentdHarness {
		return "opencode"
	}
	return ""
}

func TestBootGenerationCheck_2xPasses(t *testing.T) {
	withGenerationBackend(t, &fakeGenerationBackend{infoBody: `{"version":"2.5.1","pid":1}`})
	code, logs := runGenerationCheck(t, opencodeEnv)
	require.Equal(t, -1, code, "a 2.x harness must never be refused")
	require.Equal(t, 1, logs.FilterMessageSnippet("2.x HttpApi").Len())
}

func TestBootGenerationCheck_1xIsRefusedWithAClearError(t *testing.T) {
	withGenerationBackend(t, &fakeGenerationBackend{infoBody: "<!doctype html><html><body>the 1.18.x web shell</body></html>"})
	code, logs := runGenerationCheck(t, opencodeEnv)
	require.Equal(t, 1, code, "a 1.x harness must be refused with exit(1) — no silent V1 fallback")
	fatal := logs.FilterMessageSnippet("opencode 1.x is not supported")
	require.Equal(t, 1, fatal.Len(), "the refusal must name the problem")
	require.Equal(t, zap.ErrorLevel, fatal.All()[0].Level)
}

func TestBootGenerationCheck_VersionlessOr404IsRefused(t *testing.T) {
	t.Run("versionless JSON", func(t *testing.T) {
		withGenerationBackend(t, &fakeGenerationBackend{infoBody: `{"pid":1}`})
		code, _ := runGenerationCheck(t, opencodeEnv)
		require.Equal(t, 1, code)
	})
	t.Run("404", func(t *testing.T) {
		withGenerationBackend(t, &fakeGenerationBackend{infoCode: http.StatusNotFound})
		code, _ := runGenerationCheck(t, opencodeEnv)
		require.Equal(t, 1, code)
	})
}

// The 2026-12-27 e845e1d1 incident: a 2.5.1 server answered its boot
// window with the 1.x shape. A boot window shorter than the confirm
// window must never refuse a healthy 2.x pod.
func TestBootGenerationCheck_BootWindowHTMLThen2xPasses(t *testing.T) {
	withGenerationBackend(t, &fakeGenerationBackend{bootFor: 50 * time.Millisecond, bootBody: htmlShell, infoBody: `{"version":"2.5.1","pid":1}`})
	code, _ := runGenerationCheck(t, opencodeEnv)
	require.Equal(t, -1, code, "boot-window HTML shorter than the confirm window must not refuse")
}

func TestBootGenerationCheck_BootWindow503Then2xPasses(t *testing.T) {
	withGenerationBackend(t, &fakeGenerationBackend{bootFor: 50 * time.Millisecond, bootCode: http.StatusServiceUnavailable, infoBody: `{"version":"2.5.1","pid":1}`})
	code, _ := runGenerationCheck(t, opencodeEnv)
	require.Equal(t, -1, code, "a 503 boot window must not refuse")
}

func TestBootGenerationCheck_Unresolved5xxGivesUpWithoutRefusing(t *testing.T) {
	withGenerationBackend(t, &fakeGenerationBackend{infoCode: http.StatusServiceUnavailable})
	generationCheckBound = 100 * time.Millisecond
	code, logs := runGenerationCheck(t, opencodeEnv)
	require.Equal(t, -1, code, "an unreachable harness is a liveness problem, never a generation refusal")
	require.Equal(t, 1, logs.FilterMessageSnippet("unresolved after the boot bound").Len())
}

// 1.x evidence broken by an indefinite answer (5xx) restarts the
// confirm window: evidence that never holds UNBROKEN for the window is
// never a refusal, however long the check runs in total.
func TestBootGenerationCheck_BrokenEvidenceResetsConfirmation(t *testing.T) {
	backend := &fakeGenerationBackend{infoBody: htmlShell, flap5xx: true}
	withGenerationBackend(t, backend)
	generationCheckBound = 3 * generationV1Confirm
	code, logs := runGenerationCheck(t, opencodeEnv)
	require.Equal(t, -1, code, "interrupted 1.x evidence must never confirm a refusal")
	require.Zero(t, logs.FilterMessageSnippet("opencode 1.x is not supported").Len())
	require.Equal(t, 1, logs.FilterMessageSnippet("unresolved after the boot bound").Len(),
		"the check gives up at the bound, never refusing")
	require.Greater(t, backend.infoHits, 4, "the check kept probing across the flapping answers")
}

func TestBootGenerationCheck_PiIsNeverChecked(t *testing.T) {
	backend := &fakeGenerationBackend{infoBody: htmlShell}
	withGenerationBackend(t, backend)
	pi := func(k string) string {
		if k == envAgentdHarness {
			return "pi"
		}
		return ""
	}
	code, _ := runGenerationCheck(t, pi)
	require.Equal(t, -1, code, "a pi workspace runs no opencode")
	require.Zero(t, backend.infoHits, "the check must not probe a pi workspace")
}

func TestProbeServerGeneration_5xxIsNotAVerdict(t *testing.T) {
	backend := &fakeGenerationBackend{infoCode: http.StatusServiceUnavailable}
	withGenerationBackend(t, backend)
	client := &OpenCodeClient{password: "pw", client: &http.Client{Timeout: 2 * time.Second}}
	_, definitive := probeServerGeneration(context.Background(), client)
	require.False(t, definitive, "a 503 is the harness boot window — never a generation verdict")
}

// TestServerGeneration_IsConstant2x — the latch is a constant: an
// unprobed client and the fold's ask-surface verdict read 2.x, and the
// production seam construction takes the 2.x route with no wire probe.
func TestServerGeneration_IsConstant2x(t *testing.T) {
	backend := &fakeGenerationBackend{infoBody: htmlShell}
	withGenerationBackend(t, backend)
	client := &OpenCodeClient{password: "pw", client: &http.Client{Timeout: 2 * time.Second}}
	require.True(t, client.serverGenerationV2())
	require.True(t, newOCAskGeneration(client).v2(context.Background()))

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, err := seamClientWithPassword("pw").GetSessionStatuses(ctx)
	require.NoError(t, err)
	require.Equal(t, 1, backend.activeHits, "the seam reads /api/session/active")
	require.Zero(t, backend.statusHits, "no V1-route traffic")
	require.Zero(t, backend.infoHits, "the arms never probe the generation")
}
