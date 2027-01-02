// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package compaction

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/lenaxia/llmsafespaces/pkg/agent"
	"github.com/lenaxia/llmsafespaces/pkg/agent/opencode"
	"github.com/lenaxia/llmsafespaces/pkg/agent/pi"
	"github.com/lenaxia/llmsafespaces/pkg/agentd"
	"github.com/lenaxia/llmsafespaces/pkg/session"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
)

// real_test.go — the tier-2/3 real-LLM drivers. ONE suite, both harnesses by
// the handle: each driver constructs the pod's OWN seam arm (the exact
// constructions cmd/workspace-agentd/seam_client.go — THE ONE harness-
// selection point — performs) plus the typed Adapter for the durable
// surfaces (the history walk + the event stream). NO wire shapes here:
// every call is pkg/agent.SeamClient / pkg/agent.Adapter's interface.
//
// This file is a TEST file by design: the agent-implementation packages
// stay behind the adapter seam for production code shape (Epic 65
// US-65.6 — repolint's agent-import boundary; test files that exercise
// the concrete arms are the gate's sanctioned exception), and the
// real-LLM legs are test runs (the tier-2/3 lanes). The suite's
// production-shaped core (suite.go, handle.go, fake.go) imports
// pkg/agent + pkg/session only.
//
// The drivers run ON the pod (the tier-2/3 lane is the credentialed
// pod — the same pod the make targets run on): the seam loopback is the
// pod's own harness bridge, the Adapter resolvers pin to the loopback.
//
// The walk-completeness witness (WalkAccounting) reports ok=false on
// the real arms today: the adapters' typed GetHistory and the seam's
// SessionMessageCount count different universes on some generations,
// and a fake equality would be worse than the honest degradation — the
// marker accounting carries the no-silent-truncation proof on real legs
// (§1.2: an unreadable witness degrades conservatively, never fakes).

// declaredHandles is the suite's harness × witness table — both
// in-tree harnesses, in registry order (opencode leads: the default).
// It binds the concrete driver factories, so it lives with them (test
// builds only — see the file header); TestHandle_DeclaredWitnessesMatch-
// TheRegistry pins it against the ONE registry's coverage and the §1.3
// registry's declared witnesses.
func declaredHandles() []harnessHandle {
	return []harnessHandle{
		{ID: agent.AgentTypeOpenCode, Scheduling: SchedulingServerSideQueue, NewDriver: newOpenCodeDriver},
		{ID: agent.AgentTypePi, Scheduling: SchedulingScheduledAtBoundary, NewDriver: newPiDriver},
	}
}

// TestRealCompactCallBudgetMatchesProduction pins the suite's local
// compact-call-budget constant against the ONE production budget — the
// completion window is sized to the summarization turn, and the copy
// must never drift from the seam's own bound (the 2026-12-11 incident's
// mechanism: probe-sized budgets killed a compaction that completed).
func TestRealCompactCallBudgetMatchesProduction(t *testing.T) {
	require.Equal(t, pi.CompactCallBudget, realCompactCallBudget,
		"the suite's compact-call budget must equal the seam's ONE shared compact budget (pkg/agent/pi.CompactCallBudget)")
}

// ---------------------------------------------------------------------------
// the pi driver — compaction.scheduling=scheduled_at_boundary
// ---------------------------------------------------------------------------

// piRealDriver is the pi handle's real driver: the pod's pi seam arm
// for send/summarize/statuses/counts, and the typed pi Adapter (the
// loopback transport — "one fixed bridge target: this pod IS the
// workspace") for the durable-.jsonl history walk and the event stream.
// piSeam is the CONCRETE seam client — the verdict-carrying compact
// (SessionSummarizeVerdict) the scheduled fire rides is a concrete-arm
// diagnostic (the agent.SeamClient interface carries only the mapped
// verdict).
type piRealDriver struct {
	seam    agent.SeamClient
	piSeam  *pi.SeamBridgeClient
	adapter *pi.Adapter
}

var _ sessionDriver = (*piRealDriver)(nil)

func newPiDriver(_ context.Context, env realLegEnv) (sessionDriver, error) {
	logger := zap.NewNop()
	seam := pi.NewLoopbackSeamClient(env.SeamURL, env.SeamPassword,
		pi.WithSeamStatusProvider(piBridgeStatusSource(env.SeamURL, env.SeamPassword)))
	return &piRealDriver{
		seam:    seam,
		piSeam:  seam,
		adapter: pi.NewAdapter(pi.NewLoopbackTransport(env.SeamURL, env.SeamPassword), logger),
	}, nil
}

// piBridgeStatusSource is the pi driver's busy-truth injection
// (WithSeamStatusProvider — the seam's documented construction seam:
// without it statuses are empty and the scheduled arm can NEVER see a
// live turn on pi — the 2026-12-19 rev-2 re-run's red after the F2
// empty-settle fix unblocked the fill turns: "the busy turn never went
// live within 1m30s (status \"\")"). The source is GET /v1/pi/status —
// the supervise-pi harness-status snapshot's wire twin (#2174): the
// SAME map the production seam injection feeds (pi_supervisor.go's
// HarnessStatus), read over the bridge the suite already drives. A
// failed read returns nil — no busy evidence, never a guessed word.
//
// The read is BOUNDED — the 2026-12-20 review round 1: the source rode
// http.DefaultClient (no timeout, no context), the one unbounded
// bridge read in the surface: a hung bridge read never returns, the
// fire loop wedges, and the run reds with the misleading "the compact
// promise never resolved" instead of the honest status-read failure
// (a hung read is neither failed nor nil). So: a 5s-timeout client,
// and the read rides the calling arm's context (the seam client hands
// GetSessionStatuses's ctx through) — a hung read returns within the
// bound, the nil contract holds, no goroutine outlives the run.
func piBridgeStatusSource(baseURL, password string) func(ctx context.Context) map[string]string {
	client := &http.Client{Timeout: 5 * time.Second}
	return func(ctx context.Context) map[string]string {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(baseURL, "/")+"/v1/pi/status", nil)
		if err != nil {
			return nil
		}
		req.SetBasicAuth(agentd.AuthUsername, password)
		resp, err := client.Do(req)
		if err != nil {
			return nil
		}
		defer func() { _ = resp.Body.Close() }()
		if resp.StatusCode >= 400 {
			return nil
		}
		var out struct {
			Sessions map[string]string `json:"sessions"`
		}
		if err := json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&out); err != nil {
			return nil
		}
		return out.Sessions
	}
}

func (d *piRealDriver) Harness() string    { return string(agent.AgentTypePi) }
func (d *piRealDriver) Scheduling() string { return SchedulingScheduledAtBoundary }

func (d *piRealDriver) Spawn(ctx context.Context, title string) (string, error) {
	return d.seam.SessionCreate(ctx, title)
}

func (d *piRealDriver) Send(ctx context.Context, sessionID, text string) (string, error) {
	res, err := d.seam.SessionSend(ctx, sessionID, text, "", nil)
	if err != nil {
		return "", err
	}
	return sendResultText(res), nil
}

// sendResultText renders the settle witness: the text parts; a
// text-less turn that carried non-text parts (tool calls) settles with
// the non-text excerpt — content, not a zero-part settle.
func sendResultText(res *agent.SendResult) string {
	if res == nil {
		return ""
	}
	if strings.TrimSpace(res.Text) != "" {
		return res.Text
	}
	return res.NonTextExcerpt
}

// ScheduleCompact implements the scheduled_at_boundary witness at the
// interface. The raw seam verb has NO server-side queue and ABORTS a
// running turn — so the fire waits for the harness-attested idle
// transition, re-confirms it against a FRESH read (no fresh evidence,
// no fire — fail-closed), and only then issues the compact RPC (which
// rides the compact-budget doer: the response arrives only after the
// summarization turn). This mirrors the platform's own boundary
// watcher (cmd/workspace-agentd/compact_pi_boundary.go) — the suite
// mirrors it because the SEAM exposes the verb, not the policy layer,
// and the never-at-a-running-turn rule outranks the queue's progress.
func (d *piRealDriver) ScheduleCompact(ctx context.Context, sessionID string) <-chan compactOutcome {
	out := make(chan compactOutcome, 1)
	go func() {
		const (
			watchBound = pi.CompactCallBudget   // the production watch bound's scale (10m)
			poll       = time.Second            // the snapshot refresh's cadence — faster buys nothing
			probeGap   = 750 * time.Millisecond // the settle gap before the fresh confirm
		)
		deadline := time.Now().Add(watchBound)
		waitedForIdle := false
		for {
			if ctx.Err() != nil {
				out <- compactOutcome{Err: fmt.Errorf("pi boundary wait canceled: %w", ctx.Err())}
				return
			}
			if time.Now().After(deadline) {
				out <- compactOutcome{Err: fmt.Errorf("pi boundary wait: the session never went idle within %s", watchBound)}
				return
			}
			sts, err := d.seam.GetSessionStatuses(ctx)
			if err != nil {
				sleepCtx(ctx, poll) // a transient read miss: keep watching (the timeout bounds the wait)
				continue
			}
			st, present := sts[sessionID]
			if !present {
				out <- compactOutcome{Err: fmt.Errorf("pi boundary wait: the session left the busy authority — the queue is void (the deletion edge)")}
				return
			}
			if statusLiveTurn(st) {
				sleepCtx(ctx, poll)
				continue
			}
			// The observed idle — the fresh confirm before the fire.
			waitedForIdle = true
			sleepCtx(ctx, probeGap)
			confirm, err := d.seam.GetSessionStatuses(ctx)
			if err != nil {
				continue // the probe failed: HOLD the fire (fail-closed), re-arm
			}
			cst, present := confirm[sessionID]
			if !present {
				out <- compactOutcome{Err: fmt.Errorf("pi boundary wait: the session left the fresh authority at the fire gate")}
				return
			}
			if statusLiveTurn(cst) {
				continue // a new turn is running: back to the watch
			}
			busyAtFire := false
			// The verdict-carrying fire (SessionSummarizeVerdict): the
			// benign family ("Nothing to compact (session too small)")
			// answers success through SessionSummarize's production
			// mapping — a caller asserting a REAL compaction must know
			// the verb refused, or the completion arms red as a LOST
			// compaction (IC-5) for what the harness refused at its
			// floor (the 2026-12-19 rev-2 re-run's live shape: the pod's
			// 1M-token model window dwarfs the fill budget).
			verdict, verr := d.piSeam.SessionSummarizeVerdict(ctx, sessionID, "", "")
			res := compactOutcome{
				Word:   verdict,
				Detail: "the pi compact RPC fired at the freshly re-confirmed idle boundary",
				Fire:   &fireEvidence{Fired: true, WaitedForIdle: waitedForIdle, FiredWhileBusy: &busyAtFire},
			}
			if verr != nil {
				res.Err = verr
				res.Word = ""
			}
			out <- res
			return
		}
	}()
	return out
}

func (d *piRealDriver) Watch(ctx context.Context, sessionID string) (compactionWatch, error) {
	ch, err := d.adapter.Stream(ctx, "", "", sessionID)
	if err != nil {
		return nil, fmt.Errorf("pi event stream: %w", err)
	}
	return &piWatch{d: d, events: ch, sid: sessionID}, nil
}

func (d *piRealDriver) Close(ctx context.Context, sessionID string) error {
	return d.seam.SessionDelete(ctx, sessionID) // idempotent cleanup; the transcript's fate is the harness's own
}

var _ compactionWatch = (*piWatch)(nil)

type piWatch struct {
	d      *piRealDriver
	events <-chan session.Event
	sid    string
}

func (w *piWatch) Events() <-chan session.Event { return w.events }

func (w *piWatch) Status(ctx context.Context) (string, error) {
	sts, err := w.d.seam.GetSessionStatuses(ctx)
	if err != nil {
		return "", err
	}
	return sts[w.sid], nil // "" = absent — the unknown encoding (never busy evidence)
}

func (w *piWatch) ContextCount(ctx context.Context) (int, error) {
	return w.d.seam.SessionContextCount(ctx, w.sid)
}

func (w *piWatch) History(ctx context.Context) ([]session.Message, error) {
	return w.d.adapter.GetHistory(ctx, "", "", w.sid) // the durable .jsonl walk (the file surface — never a one-shot RPC page)
}

func (w *piWatch) WalkAccounting() (int, int, bool) { return 0, 0, false }

// ---------------------------------------------------------------------------
// the opencode driver — compaction.scheduling=server_side_queue
// ---------------------------------------------------------------------------

// openCodeRealDriver is the opencode handle's real driver: the pod's
// opencode loopback seam client (the generation-pinned construction)
// plus the typed opencode Adapter for the server's records walk + the
// SSE event stream.
type openCodeRealDriver struct {
	seam    agent.SeamClient
	adapter *opencode.Adapter
}

var _ sessionDriver = (*openCodeRealDriver)(nil)

func newOpenCodeDriver(ctx context.Context, env realLegEnv) (sessionDriver, error) {
	logger := zap.NewNop()
	// The generation pin rides the ONE /api/info body-read (the #2238
	// production discipline — cmd/workspace-agentd/server_generation.go,
	// the same read the pod wiring latches at boot): a zero-value pin
	// rides the 2.x-deleted V1 route group — the live 2026-12-18 run's
	// POST /session 405 spawn (opencode 2.4.5 answers /api/info with
	// 200 JSON {"version":"2.4.5"}; 1.18.x answers the web-app HTML
	// shell, the SAME body-read discriminator the production latch
	// uses). The probe is read-only and mutates no session state; the
	// verdict pins EVERY wire call the seam client makes (each verb
	// dispatches on the pin — loopback.go's isV2Server arms).
	probe := opencode.NewLoopbackClient(env.SeamURL, env.SeamPassword)
	caps, err := probe.Capabilities(ctx)
	if err != nil {
		return nil, fmt.Errorf("the opencode generation probe failed against the seam at %s: %w", env.SeamURL, err)
	}
	if !caps.ServerGenerationV2 {
		return nil, fmt.Errorf("the seam at %s answered as opencode 1.x — unsupported (pin a 2.x binary)", env.SeamURL)
	}
	adapter := opencode.NewAdapter(
		opencode.PasswordResolver(func(context.Context, string) (string, error) { return env.SeamPassword, nil }),
		constantPodIP("127.0.0.1"),
		logger,
		opencode.WithAdapterPort(env.SeamPort),
	)
	return &openCodeRealDriver{
		seam:    opencode.NewLoopbackClient(env.SeamURL, env.SeamPassword),
		adapter: adapter,
	}, nil
}

// constantPodIP resolves the loopback pod IP: this suite runs ON the
// pod — the harness server is the pod's own harness port.
type constantPodIP string

func (c constantPodIP) GetWorkspacePodIP(context.Context, string, string) (string, error) {
	return string(c), nil
}

func (d *openCodeRealDriver) Harness() string    { return string(agent.AgentTypeOpenCode) }
func (d *openCodeRealDriver) Scheduling() string { return SchedulingServerSideQueue }

func (d *openCodeRealDriver) Spawn(ctx context.Context, title string) (string, error) {
	return d.seam.SessionCreate(ctx, title)
}

func (d *openCodeRealDriver) Send(ctx context.Context, sessionID, text string) (string, error) {
	res, err := d.seam.SessionSend(ctx, sessionID, text, "", nil)
	if err != nil {
		return "", err
	}
	return sendResultText(res), nil
}

// ScheduleCompact implements the server_side_queue witness at the
// interface: the summarize request queues server-side MID-TURN; the
// promise keeps itself at the turn boundary — the suite holds no
// watcher to feed (that IS the witness). The completion is judged on
// the evidence, never on this call's word.
func (d *openCodeRealDriver) ScheduleCompact(ctx context.Context, sessionID string) <-chan compactOutcome {
	out := make(chan compactOutcome, 1)
	go func() {
		err := d.seam.SessionSummarize(ctx, sessionID, "", "")
		res := compactOutcome{
			Word:   "compacted",
			Detail: "the summarize request queued server-side mid-turn; the promise keeps itself at the boundary",
			Fire:   &fireEvidence{Fired: true, WaitedForIdle: false, FiredWhileBusy: nil},
		}
		if err != nil {
			res.Err = err
			res.Word = ""
		}
		out <- res
	}()
	return out
}

func (d *openCodeRealDriver) Watch(ctx context.Context, sessionID string) (compactionWatch, error) {
	ch, err := d.adapter.Stream(ctx, "", "", sessionID)
	if err != nil {
		return nil, fmt.Errorf("opencode event stream: %w", err)
	}
	return &openCodeWatch{d: d, events: ch, sid: sessionID}, nil
}

func (d *openCodeRealDriver) Close(ctx context.Context, sessionID string) error {
	return d.seam.SessionDelete(ctx, sessionID) // sessions are records; delete is idempotent
}

var _ compactionWatch = (*openCodeWatch)(nil)

type openCodeWatch struct {
	d      *openCodeRealDriver
	events <-chan session.Event
	sid    string
}

func (w *openCodeWatch) Events() <-chan session.Event { return w.events }

func (w *openCodeWatch) Status(ctx context.Context) (string, error) {
	sts, err := w.d.seam.GetSessionStatuses(ctx)
	if err != nil {
		return "", err
	}
	return sts[w.sid], nil
}

func (w *openCodeWatch) ContextCount(ctx context.Context) (int, error) {
	return w.d.seam.SessionContextCount(ctx, w.sid)
}

func (w *openCodeWatch) History(ctx context.Context) ([]session.Message, error) {
	return w.d.adapter.GetHistory(ctx, "", "", w.sid) // the paged walk to the empty page (the records that survive the process)
}

func (w *openCodeWatch) WalkAccounting() (int, int, bool) { return 0, 0, false }
