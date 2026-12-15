// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

// board_generation_breaker.go — the empty-turn circuit breaker
// (2026-12-13 provider-exhaustion incident). The incident: an
// exhausted gateway (relay 429 "No deployments available", the
// FreeUsageLimitError) turned worker generations into consecutive
// ZERO-PART assistant turns; the session surface rendered them
// completed-empty, the board saw lease-quiet, and attempts burned
// through four stories — the cause visible only in the sidecar logs.
//
// This breaker is the detection half: BOTH harness folds report every
// assistant turn's part count through observeAssistantTurn (the pi
// pump's message_end fold and the sessionstate authority's turn-end
// fold), the streak of zero-part turns is counted per session, and
// crossing the threshold fires ONE report to the platform
// (/internal/v1/automation/board/generation-health) — which parks the
// claim (pending_input origin provider_unhealthy, the typed condition
// "provider/generation unhealthy: <last provider error>" as the wait
// reason) and stops the attempt burn. A turn with parts resets the
// streak and clears a prior trip: the breaker re-arms for the NEXT
// degradation episode, never spamming per-empty-turn.
//
// Threshold: LLMSAFESPACES_BOARD_EMPTYTURNBREAKERTHRESHOLD (default 3
// — the AC's default; values < 1 disable the breaker, the test lever).
//
// The report is best-effort: a failed POST logs (with the streak
// state retained — the next zero-part turn re-fires) and the platform
// side is idempotent per claim episode regardless.

import (
	"context"
	"encoding/json"
	"expvar"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/lenaxia/llmsafespaces/pkg/agent/opencode"
	"go.uber.org/zap"
)

// The "never silent" surface (/debug/vars): the trip counter and the
// report-failure counter — a breaker that cannot reach the platform
// must be visible, not just logged.
var (
	boardGenerationTrips          expvar.Int
	boardGenerationReportFailures expvar.Int
)

func init() {
	expvar.Publish("board_generation_breaker_trips_total", &boardGenerationTrips)
	expvar.Publish("board_generation_breaker_report_failures_total", &boardGenerationReportFailures)
}

// generationBreakerThreshold resolves the trip threshold (default 3;
// values < 1 disable the breaker — every fold observation becomes a
// no-op and no report is ever composed).
func generationBreakerThreshold() int {
	if v, ok := os.LookupEnv("LLMSAFESPACES_BOARD_EMPTYTURNBREAKERTHRESHOLD"); ok {
		if n, err := strconv.Atoi(strings.TrimSpace(v)); err == nil {
			return n
		}
	}
	return 3
}

// GenerationUnhealthySink is the breaker's platform transport (the
// automation seam POST; nil = unwired — streaks are tracked, nothing
// fires).
type GenerationUnhealthySink interface {
	ReportGenerationUnhealthy(ctx context.Context, sessionID string, consecutiveEmptyTurns int, lastProviderError string) error
}

// platformGenerationSink is the sink over the pod-identity automation
// seam (the presence publisher's posture: SA token resolved PER CALL —
// the kubelet rotates the projected volume in place).
type platformGenerationSink struct {
	client      *opencode.Client
	resolveTok  func() (string, error)
	workspaceID string
	logger      *zap.Logger
}

func newPlatformGenerationSink(logger *zap.Logger) *platformGenerationSink {
	_, apiURL, workspaceID, err := automationDeps()
	if err != nil {
		logger.Warn("board generation breaker: automation deps unavailable — report transport unwired (streaks tracked, nothing fires)", zap.Error(err))
		return nil
	}
	return &platformGenerationSink{
		client:      opencode.NewLoopbackClient(apiURL, ""),
		resolveTok:  readBootstrapSAToken,
		workspaceID: workspaceID,
		logger:      logger,
	}
}

// ReportGenerationUnhealthy lands one trip report.
func (s *platformGenerationSink) ReportGenerationUnhealthy(ctx context.Context, sessionID string, consecutive int, lastErr string) error {
	if s == nil {
		return nil
	}
	saToken, err := s.resolveTok()
	if err != nil {
		return err
	}
	body, err := json.Marshal(map[string]any{
		"sessionId":             sessionID,
		"consecutiveEmptyTurns": consecutive,
		"lastProviderError":     lastErr,
	})
	if err != nil {
		return err
	}
	cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	_, err = s.client.BoardGenerationUnhealthy(cctx, saToken, s.workspaceID, body)
	return err
}

// generationBreaker is the per-session streak counter + trip logic.
// Both harness folds feed observeAssistantTurn; the lock is the pump
// goroutine vs the authority fold — cheap counter arithmetic only.
type generationBreaker struct {
	mu        sync.Mutex
	threshold int
	streak    map[string]int
	lastErr   map[string]string
	refire    map[string]bool
	sink      GenerationUnhealthySink
	logger    *zap.Logger
}

func newGenerationBreaker(sink GenerationUnhealthySink, logger *zap.Logger) *generationBreaker {
	if logger == nil {
		logger = zap.NewNop()
	}
	return &generationBreaker{
		threshold: generationBreakerThreshold(),
		streak:    map[string]int{},
		lastErr:   map[string]string{},
		refire:    map[string]bool{},
		sink:      sink,
		logger:    logger,
	}
}

// observeAssistantTurn folds one assistant turn observation:
// providerErr "" = no error text observed; parts < 0 is an error-text-
// only observation (no message boundary — pi's auto-retry events; it
// refreshes the captured cause without touching the streak).
func (b *generationBreaker) observeAssistantTurn(sessionID string, parts int, providerErr string) {
	if b == nil || sessionID == "" {
		return
	}
	b.mu.Lock()
	if providerErr != "" {
		b.lastErr[sessionID] = providerErr
	}
	if parts < 0 {
		b.mu.Unlock()
		return
	}
	if b.threshold < 1 || parts > 0 {
		// Disabled, or a turn with content: reset the streak, re-arm.
		delete(b.streak, sessionID)
		delete(b.refire, sessionID)
		b.mu.Unlock()
		return
	}
	b.streak[sessionID]++
	streak := b.streak[sessionID]
	// Fire at every threshold CROSSING — the claim-episode boundary as
	// the platform sees it. The platform arm is idempotent per claim
	// episode (its audit event is deterministic on task + claim token;
	// its row guards refuse a repeat inside one episode), so a re-trip
	// within one episode is a no-op there — but a NEW episode (the
	// cooldown requeue re-claimed the story) MUST re-report: the
	// persistence rule escalates on prior episodes, and a once-per-latch
	// breaker goes SILENT across re-claims when the gateway stays dead
	// (only a parts-bearing turn re-armed it, and a dead gateway never
	// produces one) — the second episode's exhaustion never surfaces and
	// the burn loop the breaker exists to close runs on. The chaos
	// chain caught exactly that on its first real execution (the
	// episode-2 escalation never fired). A pending re-fire (the last
	// report failed) fires at the next observation — at-least-once.
	if streak%b.threshold != 0 && !b.refire[sessionID] {
		b.mu.Unlock()
		return
	}
	delete(b.refire, sessionID)
	consecutive := streak
	lastErr := b.lastErr[sessionID]
	b.mu.Unlock()

	if b.sink == nil {
		b.logger.Warn("board generation breaker: threshold crossed — sink unwired (claim NOT parked)",
			zap.String("session", sessionID), zap.Int("consecutive_empty_turns", consecutive))
		return
	}
	if err := b.sink.ReportGenerationUnhealthy(context.Background(), sessionID, consecutive, lastErr); err != nil {
		// The report failed: arm the re-fire so the NEXT observation
		// reports again (at-least-once; the platform side is idempotent
		// per claim episode).
		b.mu.Lock()
		b.refire[sessionID] = true
		b.mu.Unlock()
		boardGenerationReportFailures.Add(1)
		b.logger.Warn("board generation breaker: report failed — re-armed for the next observation",
			zap.String("session", sessionID), zap.Int("consecutive_empty_turns", consecutive), zap.Error(err))
		return
	}
	boardGenerationTrips.Add(1)
	b.logger.Warn("board generation breaker: tripped — claim parked as provider_unhealthy",
		zap.String("session", sessionID), zap.Int("consecutive_empty_turns", consecutive),
		zap.String("last_provider_error", lastErr))
}

// The process-wide breaker. The pi pump (supervise-pi process) and the
// main agentd each construct their own — same threshold, same
// idempotent platform arm.
var (
	generationBreakerOnce sync.Once
	generationBreakerVal  *generationBreaker
)

func generationBreakerInst() *generationBreaker {
	generationBreakerOnce.Do(func() {
		generationBreakerVal = newGenerationBreaker(newPlatformGenerationSink(log), log)
	})
	return generationBreakerVal
}
