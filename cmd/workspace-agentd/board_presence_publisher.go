// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

// board_presence_publisher.go — design 0073 §3/§11 lane 1 (agentd side):
// the ground-truth presence publisher behind
// LLMSAFESPACES_BOARD_PRESENCE_PUBLISHER (default ON since §11 lane 4 —
// the staged default-on rollout; env=false is the real kill-switch:
// flag-off compiles and publishes NOTHING, pinned). Two legs:
//
//   - opencode pods: the sessionstate authority IS the fold — the sink
//     is injected into its Config (sessionstate_wiring.go) and
//     RunPresencePublisher drives the §3.3 cadence (transitions + the
//     60s re-publish + the 30s channel beat; the boot rule, forced
//     settle, ordinals and the deny-bound interplay all live in the
//     sessionstate package).
//   - pi pods (AGENTD_HARNESS=pi): the two-process topology has no
//     durable tool-event log, so rows publish as DIAGNOSTIC-class
//     (harness='pi', §3.4 — never authority; every consult filters on
//     the class): a small loop derives rows from the harness-status
//     store the readiness poller maintains and beats the same channel.
//
// Store-native only (§8.2): the transport is the pod-identity
// automation seam POST (/internal/v1/automation/board/presence) — the
// POST itself is the loop's attestation, no eventbus dependency; a
// failed POST retries next tick (freshness degrades honestly, §3.6).

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/lenaxia/llmsafespaces/cmd/workspace-agentd/sessionstate"
	"github.com/lenaxia/llmsafespaces/pkg/agent/opencode"
	"go.uber.org/zap"
)

var (
	boardPresencePublisherOnce sync.Once
	boardPresencePublisherVal  bool
)

// boardPresencePublisherEnabled resolves the design-0073 lane-1 flag
// (env LLMSAFESPACES_BOARD_PRESENCE_PUBLISHER; DEFAULT ON since §11
// lane 4's flag flip — the publisher IS the ground-truth channel the
// v3 consult keys on, so default-on is the rollout posture; env=false
// restores the dark pre-0073 posture after a process restart, the
// rollback lever). Resolved once per process (the emission sites are
// loop-lifetime decisions, never runtime toggles — the
// boardTransportV2Enabled discipline).
func boardPresencePublisherEnabled() bool {
	boardPresencePublisherOnce.Do(func() {
		boardPresencePublisherVal = true // default ON (§11 lane 4)
		if v, ok := os.LookupEnv("LLMSAFESPACES_BOARD_PRESENCE_PUBLISHER"); ok {
			if b, err := strconv.ParseBool(v); err == nil {
				boardPresencePublisherVal = b
			}
		}
	})
	return boardPresencePublisherVal
}

// presenceWireRow is the publication body's row shape (the platform's
// wire contract — board.PresenceRowIn's JSON; mirrored here so the
// agentd transport never imports the API's board package).
type presenceWireRow struct {
	SessionID     string     `json:"sessionId"`
	State         string     `json:"state"`
	StateSince    time.Time  `json:"stateSince"`
	TurnStartedAt *time.Time `json:"turnStartedAt,omitempty"`
	LastFrameAt   *time.Time `json:"lastFrameAt,omitempty"`
	ReactionSeq   int64      `json:"reactionSeq"`
	TurnSeq       int64      `json:"turnSeq"`
	AskEpisodes   int        `json:"askEpisodes"`
	Harness       string     `json:"harness"`
}

// presenceWireChannel is the heartbeat member. The harness generation
// fields (board.PresenceChannelIn; migration 000074) identify the
// supervised child run this publisher is attached to: the board's
// chain reconcile honors a session's row as liveness evidence only
// while that generation is still the live channel generation and it
// started before the claim was minted (presence_generation.go).
type presenceWireChannel struct {
	AgentdInstance                 string `json:"agentdInstance"`
	SessionsPublished              int    `json:"sessionsPublished"`
	HarnessGeneration              string `json:"harnessGeneration,omitempty"`
	HarnessGenerationUptimeSeconds *int64 `json:"harnessGenerationUptimeSeconds,omitempty"`
}

// presenceWireBody is one POST's payload.
type presenceWireBody struct {
	Rows    []presenceWireRow   `json:"rows"`
	Channel presenceWireChannel `json:"channel"`
}

// platformPresenceSink is the opencode leg's transport: the sessionstate
// PresenceSink implemented over the pod-identity automation seam. The
// SA token resolves PER CALL: it is a kubelet-rotated projected volume
// (expirationSeconds: 600) — the kubelet swaps the file IN PLACE with
// no pod restart, so a construction-time capture goes stale ten
// minutes into every pod's life and every beat answers 401 "token not
// authenticated" forever (the live shape on workspace 08d4585f, and a
// contributor to the 0073 lane-4 soak's vacuous M1). API URL and
// workspace are boot-static env facts and stay at construction. Every
// call is best-effort (the caller's contract: fail = retry next tick).
type platformPresenceSink struct {
	client *opencode.Client
	// resolveToken reads the CURRENT projected token (per call — the
	// rotation contract). Injectable for the rotation pin.
	resolveToken func() (string, error)
	workspaceID  string
	instance     string
	harness      string
	logger       *zap.Logger
}

// newPlatformPresenceSink resolves the deps and builds the sink; nil
// (and a WARN) when the pod lacks the automation surface (degraded
// posture — the publisher runs unwired, the flag-off shape).
func newPlatformPresenceSink(harness string) *platformPresenceSink {
	_, apiURL, workspaceID, err := automationDeps()
	if err != nil {
		log.Warn("board presence publisher: automation deps unavailable — publisher unwired (flag-off shape)",
			zap.Error(err))
		return nil
	}
	hostname, _ := os.Hostname()
	instance := hostname
	if instance == "" {
		instance = "agentd"
	}
	return &platformPresenceSink{
		client:       opencode.NewLoopbackClient(apiURL, ""),
		resolveToken: readBootstrapSAToken,
		workspaceID:  workspaceID,
		instance:     instance,
		harness:      harness,
		logger:       log,
	}
}

// readBootstrapSAToken reads the projected SA token file per call (the
// kubelet rotates it in place; a read that races the rotation errors —
// the beat retries next tick, the loop's own contract).
func readBootstrapSAToken() (string, error) {
	raw, err := os.ReadFile(bootstrapTokenPathFromEnv())
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(raw)), nil
}

// PublishPresence lands one batch (rows verbatim; the channel member
// rides empty — the beat is its own call).
func (s *platformPresenceSink) PublishPresence(ctx context.Context, rows []sessionstate.PresenceRow) error {
	return s.post(ctx, s.wireRows(rows), presenceWireChannel{})
}

// PublishChannel lands the heartbeat (the beat counts the projection's
// session rows — the liveness proof's payload).
func (s *platformPresenceSink) PublishChannel(ctx context.Context, sessionsPublished int) error {
	return s.post(ctx, nil, presenceWireChannel{AgentdInstance: s.instance, SessionsPublished: sessionsPublished})
}

func (s *platformPresenceSink) wireRows(rows []sessionstate.PresenceRow) []presenceWireRow {
	out := make([]presenceWireRow, 0, len(rows))
	for _, r := range rows {
		out = append(out, presenceWireRow{
			SessionID:     r.SessionID,
			State:         string(r.State),
			StateSince:    r.StateSince.UTC(),
			TurnStartedAt: utcPtr(r.TurnStartedAt),
			LastFrameAt:   utcPtr(r.LastFrameAt),
			ReactionSeq:   r.ReactionSeq,
			TurnSeq:       r.TurnSeq,
			AskEpisodes:   r.AskEpisodes,
			Harness:       s.harness,
		})
	}
	return out
}

func (s *platformPresenceSink) post(ctx context.Context, rows []presenceWireRow, channel presenceWireChannel) error {
	if rows != nil {
		channel.AgentdInstance = s.instance
	}
	if id, startedAt, ok := presenceGeneration.snapshot(); ok {
		age := int64(time.Since(startedAt).Seconds())
		if age < 0 {
			age = 0
		}
		channel.HarnessGeneration = id
		channel.HarnessGenerationUptimeSeconds = &age
	}
	saToken, err := s.resolveToken()
	if err != nil {
		return fmt.Errorf("presence sink: token read: %w", err)
	}
	body, err := json.Marshal(presenceWireBody{Rows: rows, Channel: channel})
	if err != nil {
		return err
	}
	cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	resp, err := s.client.BoardPresencePublish(cctx, saToken, s.workspaceID, body)
	if err != nil {
		return err
	}
	if refused := s.rejectedRows(resp); len(refused) > 0 {
		return &sessionstate.PresencePartialError{Refused: refused}
	}
	return nil
}

// presencePublishResponse is the endpoint's per-row outcome: rows
// validate individually, so a 200 may still name refused rows.
type presencePublishResponse struct {
	Rejected []struct {
		Index     int    `json:"index"`
		SessionID string `json:"sessionId"`
		Error     string `json:"error"`
	} `json:"rejected"`
}

// rejectedRows reads the rows the platform refused while their siblings
// landed (index → refusal) and logs each — agentd-side wire drift, loud
// but never a whole-publication failure. A body without rejections (or
// one that does not parse — the landed 200 is the attested fact) is an
// empty set.
func (s *platformPresenceSink) rejectedRows(resp *opencode.AutomationResponse) map[int]string {
	if resp == nil || resp.Body == "" {
		return nil
	}
	var out presencePublishResponse
	if json.Unmarshal([]byte(resp.Body), &out) != nil || len(out.Rejected) == 0 {
		return nil
	}
	refused := make(map[int]string, len(out.Rejected))
	for _, r := range out.Rejected {
		refused[r.Index] = r.Error
		if s.logger != nil {
			s.logger.Warn("board presence publisher: platform refused a presence row (wire drift) — the rest of the chunk landed",
				zap.Int("index", r.Index), zap.String("session", r.SessionID), zap.String("error", r.Error))
		}
	}
	return refused
}

func utcPtr(t *time.Time) *time.Time {
	if t == nil || t.IsZero() {
		return nil
	}
	u := t.UTC()
	return &u
}

// newBoardPresenceSinkForAuthority resolves the opencode leg's sink at
// authority construction (sessionstate_wiring.go): the flag gates it,
// and unresolvable automation deps degrade to nil (unwired — the
// flag-off shape, loudly once).
func newBoardPresenceSinkForAuthority() sessionstate.PresenceSink {
	if !boardPresencePublisherEnabled() {
		return nil
	}
	sink := newPlatformPresenceSink(sessionstate.PresenceHarnessOpencode)
	if sink == nil {
		return nil
	}
	return sink
}

// startBoardPresencePublisher arms the opencode leg: the flag gates BOTH
// the sink injection (sessionstate_wiring.go, at construction) and this
// loop start — the flag-off path compiles, constructs, and runs with NO
// publication anywhere (RunPresencePublisher's nil-sink guard).
func startBoardPresencePublisher(ctx context.Context, a *sessionstate.Authority) {
	if a == nil || !boardPresencePublisherEnabled() {
		return
	}
	go a.RunPresencePublisher(ctx)
}

// piPresenceTick is the pi leg's cadence (diagnostic rows + the beat;
// coarser than the opencode leg — pi rows inform diagnostics only).
const piPresenceTick = 30 * time.Second

// runPiPresencePublisher is the pi leg: derive diagnostic-class rows
// (harness='pi' — never authority, §3.4) from the harness-status store
// the readiness poller maintains, and beat the same channel. The
// ordinals stay zero BY DESIGN (no durable tool-event log on pi — the
// §11 lane-5 journal would promote them; until then the rows inform
// diagnostics only). Flag-gated identically to the opencode leg.
func runPiPresencePublisher(ctx context.Context, poller *harnessStatusPoller) {
	if poller == nil || !boardPresencePublisherEnabled() {
		return
	}
	sink := newPlatformPresenceSink("pi")
	if sink == nil {
		return
	}
	tick := time.NewTicker(piPresenceTick)
	defer tick.Stop()
	for {
		piPresenceTickOnce(ctx, poller, sink)
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

// piPresenceTickOnce publishes one pi snapshot: every session the
// statusz parity state knows, mapped by the lane-6 table
// (session_status_vocab.go) — live-turn statuses (busy, retry, error,
// compacting) publish mid_turn, everything else idle; the busy age
// anchors the state clock. Rows ride the SAME publication cadence as
// the beat (one POST — pi rows are diagnostic; no per-message traffic,
// the #1906 ruling).
func piPresenceTickOnce(ctx context.Context, poller *harnessStatusPoller, sink *platformPresenceSink) {
	snap, ok := poller.store.snapshot()
	if !ok {
		// No successful poll yet: nothing to publish — the channel row
		// stays absent, the honest never-on shape (not channel-down).
		return
	}
	now := time.Now().UTC()
	rows := make([]sessionstate.PresenceRow, 0, len(snap.Sessions))
	for _, s := range snap.Sessions {
		row := sessionstate.PresenceRow{
			SessionID:  s.ID,
			State:      sessionstate.PresenceStateIdle,
			StateSince: now,
			Harness:    "pi",
		}
		// The lane-6 table is the ONE raw-status vocabulary: the pi row
		// answers mid_turn exactly when the statusz floor and MCP busy
		// answer busy (D9 — one answer per status value per surface).
		if sessionStatusSaysBusy(s.Status) {
			row.State = sessionstate.PresenceStateMidTurn
			started := now.Add(-time.Duration(snap.BusyAges[s.ID]) * time.Second)
			row.TurnStartedAt = &started
			row.StateSince = started
		}
		rows = append(rows, row)
	}
	// Publish rows + beat in ONE post (the sink's PublishPresence stamps
	// the channel member with the instance).
	if err := sink.PublishPresence(ctx, rows); err != nil {
		log.Warn("board presence publisher (pi): publication failed — retried next tick", zap.Error(err))
	}
}
