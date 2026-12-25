// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package statusprop

import (
	"context"
	"fmt"
	"net"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	abiv1 "github.com/lenaxia/llmsafespaces/pkg/abi/v1"
	"github.com/lenaxia/llmsafespaces/pkg/agent"
	"github.com/lenaxia/llmsafespaces/pkg/agent/opencode"
	"github.com/lenaxia/llmsafespaces/pkg/agent/pi"
	"github.com/lenaxia/llmsafespaces/pkg/agentd"
	"github.com/lenaxia/llmsafespaces/pkg/session"
	"github.com/lenaxia/llmsafespaces/tests/harness/localspawn"
	"go.uber.org/zap"
)

// real.go — the tier-2/3 real-LLM handle.
//
// The handle's adapter is constructed THROUGH the ONE registry's
// adapter seam (agent.NewAdapterForType — the same registry-driven
// construction the API wiring routes harness selection through): the
// per-harness construction lives in the adapters' own RegisterAdapter
// factories (pkg/agent/{pi,opencode}/register.go), and this file
// carries ZERO per-harness construction code — it registers the
// factories (the boot posture: explicit registration, no init side
// effects) and resolves via the registry id.
//
// The truth read is the interface's OWN surfaces (B3's L1 arm: "the
// adapter's status readback reflects the harness process's actual
// phase"): the adapter's GetSession readback CROSS-CHECKED against
// the stream's live status fold (the Stream contract events — the
// same surface the clients render). The record-vs-alive rule is
// honored at the read: a record-only idle answer is never busy
// evidence (opencode's /session records survive the turn); live busy
// truth comes from the STREAM fold (live turn activity), never from
// a record alone.
//
// The edges the composition cannot observe honestly return typed
// SkipErrors (never fake arms): the board-plane claim lapse (L3's
// machinery — the coordinator's lane) and any lane lever left
// unwired. The wall-time budget (#2387) binds the run; the gates skip
// loudly naming the missing env.

// realEnvHarness is the resolved real-arm identity.
type realEnvHarness struct {
	id       agent.AgentType
	endpoint string // host[:port]
	port     int
	password string
}

// resolveRealHarness gates and resolves the real arm's env (the
// credential gate FIRST — a missing credential is the loudest and most
// common skip; then the endpoint gate; then the registry validation of
// the harness id).
func resolveRealHarness(arm string) (*realEnvHarness, *SkipReason) {
	if reason := credentialGate(arm); reason != nil {
		return nil, reason
	}
	if reason := endpointGate(arm); reason != nil {
		return nil, reason
	}
	id := agent.AgentType(strings.TrimSpace(os.Getenv(EnvHarness)))
	if !agent.IsKnownHarness(id) {
		// An unknown value fails LOUD (#2222 gap 1) — a misconfigured
		// lane is the operator's red, never a default.
		panic(fmt.Sprintf("statusprop: %s=%q is not in the ONE registry (known: %v) — an unknown harness never defaults (#2222 gap 1)",
			EnvHarness, os.Getenv(EnvHarness), agent.HarnessTypeNames()))
	}
	endpoint := strings.TrimSpace(os.Getenv(EnvHarnessEndpoint))
	host, portStr, err := net.SplitHostPort(endpoint)
	if err != nil {
		host, portStr = endpoint, ""
	}
	port := agentDefaultPort
	if portStr != "" {
		port, err = strconv.Atoi(portStr)
		if err != nil || port <= 0 {
			panic(fmt.Sprintf("statusprop: %s=%q carries a malformed port — the endpoint is host[:port]", EnvHarnessEndpoint, endpoint))
		}
	}
	h := &realEnvHarness{
		id:       id,
		endpoint: host,
		port:     port,
		password: os.Getenv(EnvHarnessPassword),
	}
	if h.password == "" {
		h.password = "pw" // the local/test.sh pod's default Basic pair
	}
	return h, nil
}

// realHandle is the tier-2/3 harness handle over the registry-built
// adapter.
type realHandle struct {
	env      *realEnvHarness
	flags    FlagSet
	ad       agent.Adapter
	userID   string
	wsID     string
	logger   *zap.Logger
	mu       sync.Mutex
	folds    map[string]*streamFold
	lastSent map[string]*sentTurn // sessionID → the in-flight Send's outcome slot
	// legSpawned tracks the sessions the matrix's legs spawned since the
	// last janitor pass — the per-leg release's bookkeeping (F1's fix:
	// the 15-cell matrix × the per-leg sessions vs the pi fleet cap; the
	// release at leg end frees the child so the LRU never saturates).
	legSpawned map[string]bool
}

// streamFold is one session's live status fold (the stream-derived
// truth: busy evidence is LIVE turn activity, never a record).
type streamFold struct {
	mu           sync.Mutex
	lastStatus   session.Status
	lastActivity time.Time // the last live turn-activity event (part/delta)
}

// sentTurn pairs the drive goroutine's outcome with the fold.
type sentTurn struct {
	mu   sync.Mutex
	done chan struct{}
	msg  *session.Message
	err  error
}

// realAdaptersRegistered guards the one-time factory registration.
var realAdaptersRegistered sync.Once

// registerRealAdapters installs the adapters' factories (the boot
// posture: explicit registration, no init side effects — the same
// call shape the wiring makes).
func registerRealAdapters() {
	realAdaptersRegistered.Do(func() {
		opencode.RegisterAdapter()
		pi.RegisterAdapter()
	})
}

// newRealHandle builds the handle for the resolved env: the adapter
// via the registry, the resolvers answering the endpoint statically
// (the tier-2 lane's pod wiring is ONE endpoint per harness run).
func newRealHandle(env *realEnvHarness) (*realHandle, error) {
	registerRealAdapters()
	logger := zap.NewNop()
	deps := agent.AdapterFactoryDeps{
		PasswordResolver: func(ctx context.Context, workspaceID string) (string, error) {
			return env.password, nil
		},
		PodResolver: staticPodResolver{host: env.endpoint},
		Logger:      logger,
	}
	var ad agent.Adapter
	var err error
	if env.port != agentd.AgentPort {
		return nil, fmt.Errorf("statusprop: the harness bridges ride agentd.AgentPort (%d) by construction — endpoint %q must use that port (the lane's pod wiring constraint; the ONE registry's factories are the only construction seam, and neither accepts a port override)",
			agentd.AgentPort, env.endpoint)
	}
	ad, err = agent.NewAdapterForType(env.id, deps)
	if err != nil {
		return nil, fmt.Errorf("statusprop: the registry could not build the %s adapter: %w", env.id, err)
	}
	flags, err := flagsFor(env.id)
	if err != nil {
		return nil, err
	}
	return &realHandle{
		env:        env,
		flags:      flags,
		ad:         ad,
		userID:     "statusprop-suite",
		wsID:       "ws-statusprop",
		logger:     logger,
		folds:      map[string]*streamFold{},
		lastSent:   map[string]*sentTurn{},
		legSpawned: map[string]bool{},
	}, nil
}

// staticPodResolver answers the lane's endpoint (the resolver's
// production shape, statically resolved — one endpoint per harness
// run; the opencode and pi factories share the same resolver shape).
type staticPodResolver struct{ host string }

func (s staticPodResolver) GetWorkspacePodIP(ctx context.Context, userID, workspaceID string) (string, error) {
	return s.host, nil
}

// agentDefaultPort is the harness port the bridges serve (agentd's
// own constant — the suite never re-states the value).
const agentDefaultPort = agentd.AgentPort

// --- HarnessHandle -------------------------------------------------------

func (r *realHandle) ID() agent.AgentType { return r.env.id }
func (r *realHandle) Flags() FlagSet      { return r.flags }

func (r *realHandle) Spawn(ctx context.Context) (SessionRef, error) {
	sess, err := r.ad.CreateSession(ctx, r.userID, r.wsID, "statusprop — the B3 status-truth edge matrix")
	if err != nil {
		return SessionRef{}, fmt.Errorf("create session: %w", err)
	}
	r.mu.Lock()
	r.legSpawned[sess.ID] = true
	r.mu.Unlock()
	if err := r.attachFold(ctx, sess.ID); err != nil {
		return SessionRef{}, err
	}
	return SessionRef{ID: sess.ID}, nil
}

// ReleaseLegSessions is the driver's per-leg janitor (legFleetJanitor,
// F1's fix): every session the matrix's legs spawned since the last
// pass releases at leg end — the supervisor drain (non-destructive, the
// transcript survives, attach-on-demand re-spawns at the next verb).
// The release frees the pi child so the 15-cell matrix never saturates
// the C1 fleet cap (the late legs' "pi fleet cap reached" 429 class).
// The pass clears the bookkeeping FIRST (a release that errors is
// logged by the driver, never re-attempted mid-leg — the next leg's
// spawn is the honest witness of a hot fleet).
func (r *realHandle) ReleaseLegSessions(ctx context.Context) error {
	r.mu.Lock()
	ids := make([]string, 0, len(r.legSpawned))
	for id := range r.legSpawned {
		ids = append(ids, id)
	}
	r.legSpawned = map[string]bool{}
	r.mu.Unlock()
	var first error
	for _, id := range ids {
		if err := r.ad.Release(ctx, r.userID, r.wsID, id); err != nil && first == nil {
			first = fmt.Errorf("release %s: %w", id, err)
		}
	}
	return first
}

// attachFold subscribes the session's contract stream (the live
// status fold — busy evidence is LIVE turn activity).
func (r *realHandle) attachFold(ctx context.Context, sessionID string) error {
	events, err := r.ad.Stream(ctx, r.userID, r.wsID, sessionID)
	if err != nil {
		return fmt.Errorf("stream subscribe: %w", err)
	}
	r.mu.Lock()
	fold := r.folds[sessionID]
	if fold == nil {
		// First attach (the spawn): a fresh truth plane. A RE-attach
		// (the restore/re-drive edge) keeps the EXISTING plane: the
		// fold is the session's truth, not the subscription's — the
		// landed marks survive the transport re-arm (the restore/failed
		// class the 2026-12-18 live leg caught: a fresh fold answered
		// status="" after the re-subscribe and the typed-mark honesty
		// arms breached on evidence the platform HAD landed — the
		// interrupted turn's terminal mark — before the transport
		// re-armed).
		fold = &streamFold{}
		r.folds[sessionID] = fold
	}
	if _, ok := r.lastSent[sessionID]; !ok {
		// The drive slot is the drive lifecycle's too: the first attach
		// mints it; a re-attach never clobbers an in-flight Send's
		// outcome slot (the awaiter holds the reference).
		r.lastSent[sessionID] = &sentTurn{done: make(chan struct{})}
	}
	r.mu.Unlock()
	go r.pumpFold(sessionID, events, fold)
	return nil
}

// pumpFold folds the contract stream into the session's live truth.
func (r *realHandle) pumpFold(sessionID string, events <-chan session.Event, fold *streamFold) {
	for evt := range events {
		// The fold is THIS session's truth: the stream surface is
		// server-global (the V1 /event and the V2 /api/event both carry
		// every session's frames), so a foreign session's frame never
		// folds here — a leaked turn's deltas must never answer THIS
		// session's busy (the cross-session contamination class the
		// 2026-12-18 live legs caught: the phantom-busy guard sampled
		// a dead cell's still-looping turn as ITS OWN busy truth for
		// the whole reap window). Session-less frames stay fold-
		// relevant: they are this subscription's own transport truth
		// (the error carrier below), not another session's.
		if evt.SessionID != "" && evt.SessionID != sessionID {
			continue
		}
		fold.mu.Lock()
		switch evt.Type {
		case session.EventSessionStatus:
			// D9: ONE busy answer per status VALUE — a status mark
			// folds only when it carries a value. The valueless
			// promotion signal (the adapters' delivered/prompted
			// translation) is not terminal evidence: it must never
			// clobber the live busy mark (the busy-erase class —
			// live-probed 2026-12-18 on 2.4.5: execution.started's
			// busy mark and inbox.delivered's valueless mark landed
			// 50ms apart on one turn) nor clear the streaming latch
			// mid-turn.
			if evt.Status != "" {
				fold.lastStatus = evt.Status
				if evt.Status != session.StatusBusy && evt.Status != session.StatusCompacting {
					// The landed non-live status mark is the settle
					// witness (the record's terminal truth): it clears
					// the streaming latch. Fresh part activity is busy
					// evidence only until the record marks the turn
					// over — an unscaled freshness window must never
					// outlive its own (scaled) settle window, or every
					// real settle/failure cell deterministically
					// breaches at the shipped defaults (D9: ONE busy
					// answer per status value).
					fold.lastActivity = time.Time{}
				}
			}
		case session.EventPartDelta, session.EventPartStart:
			fold.lastActivity = time.Now()
		case session.EventError:
			fold.lastStatus = session.StatusError
			// The typed failure's terminal mark ends the turn the
			// same way a settle does (B2: the failure IS the turn's
			// end) — clear the streaming latch with it.
			fold.lastActivity = time.Time{}
		}
		fold.mu.Unlock()
	}
}

func (r *realHandle) Drive(ctx context.Context, s SessionRef, prompt string) error {
	r.mu.Lock()
	// ONE outcome slot PER drive: the slot pairs THIS Send's outcome
	// with its awaiter (the "in-flight Send's outcome slot"). A
	// session's second drive — the cells' cleanup turn, the re-drive —
	// allocates its own slot; re-closing the resolved one is a
	// double-close panic (the first green re-run against the live pod
	// caught it: spawn/busy's cleanup drive raced the seed slot's
	// close the moment the drive legs actually ran to completion).
	slot := &sentTurn{done: make(chan struct{})}
	r.lastSent[s.ID] = slot
	r.mu.Unlock()
	go func() {
		msg, err := r.ad.Send(ctx, r.userID, r.wsID, s.ID, prompt, session.SendOpts{})
		slot.mu.Lock()
		slot.msg, slot.err = msg, err
		slot.mu.Unlock()
		close(slot.done)
	}()
	return nil
}

func (r *realHandle) DriveTurn(ctx context.Context, s SessionRef, phase Phase, prompt string) error {
	switch phase {
	case PhaseBusy:
		if err := r.HoldTurn(ctx, s, prompt); err != nil {
			return err
		}
		return nil
	case PhaseSettled:
		if err := r.HoldTurn(ctx, s, prompt); err != nil {
			return err
		}
		return r.finishTurn(ctx, s, WindowSettlePropagate, true)
	case PhaseFailed:
		if err := r.HoldTurn(ctx, s, prompt); err != nil {
			return err
		}
		// Wait for the turn to be LIVE before aborting (the abort of a
		// not-yet-started turn is a race, not an edge).
		if _, err := AwaitTruth(ctx, WindowBusyPropagate, EdgeScript, PhaseBusy, string(r.env.id),
			func() (TruthView, error) { return r.Truth(ctx, s) },
			func(v TruthView) bool { return v.Busy || v.Streaming }); err != nil {
			return fmt.Errorf("the turn never went live: %w", err)
		}
		if err := r.Abort(ctx, s); err != nil {
			return err
		}
		return r.finishTurn(ctx, s, WindowFailureTyped, false)
	default:
		return fmt.Errorf("unknown phase %q", phase)
	}
}

func (r *realHandle) HoldTurn(ctx context.Context, s SessionRef, prompt string) error {
	return r.Drive(ctx, s, prompt)
}

// FinishHeldTurn resolves the held turn: the drive's Send IS the
// turn's completion path (the V1 synchronous witness) — awaiting it
// against the settle gate IS the finish.
func (r *realHandle) FinishHeldTurn(ctx context.Context, s SessionRef) error {
	return r.finishTurn(ctx, s, WindowSettlePropagate, true)
}

// finishTurn awaits the drive's outcome and asserts its honesty: the
// settle witness yields a projectable response (never completed-empty
// — B2's red shape), the failure is TYPED (never silence).
func (r *realHandle) finishTurn(ctx context.Context, s SessionRef, w Window, wantSettled bool) error {
	r.mu.Lock()
	slot := r.lastSent[s.ID]
	r.mu.Unlock()
	if slot == nil {
		return fmt.Errorf("session %s: no drive slot", s.ID)
	}
	select {
	case <-slot.done:
	case <-ctx.Done():
		return fmt.Errorf("the drive's outcome never landed within the leg's budget (B0: never silence): %w", ctx.Err())
	case <-time.After(w.effective()):
		return &WindowBreach{
			Window: w, Edge: EdgeScript, Phase: PhaseSettled, Harness: string(r.env.id),
			Elapsed: w.effective(), Last: TruthView{SessionID: s.ID, Detail: "the Send never returned"},
			Scale: windowScale(),
		}
	}
	slot.mu.Lock()
	defer slot.mu.Unlock()
	if wantSettled {
		if slot.err != nil {
			return fmt.Errorf("the settle witness FAILED TYPED (code=%s): %w", turnErrorCode(slot.msg), slot.err)
		}
		if slot.msg == nil {
			return fmt.Errorf("the settle witness returned no message — B0 silence")
		}
		if len(slot.msg.Parts) == 0 && slot.msg.Error == nil {
			return fmt.Errorf("the settle witness returned a COMPLETED-EMPTY turn — the zero-part red shape (B2's incident class)")
		}
		return nil
	}
	if slot.err == nil && (slot.msg == nil || (slot.msg.Error == nil && len(slot.msg.Parts) > 0)) {
		return fmt.Errorf("the turn COMPLETED normally where a typed failure was driven — the abort never landed")
	}
	return nil
}

func (r *realHandle) AwaitSettle(ctx context.Context, s SessionRef, w Window) (SettleOutcome, error) {
	r.mu.Lock()
	slot := r.lastSent[s.ID]
	fold := r.folds[s.ID]
	r.mu.Unlock()
	out := SettleOutcome{TurnCount: -1}
	select {
	case <-slot.done:
	case <-ctx.Done():
		return out, ctx.Err()
	case <-time.After(w.effective()):
		return out, &WindowBreach{Window: w, Edge: EdgeScript, Phase: PhaseSettled,
			Harness: string(r.env.id), Elapsed: w.effective(),
			Last: TruthView{SessionID: s.ID, Detail: "the settle witness never landed"}, Scale: windowScale()}
	}
	slot.mu.Lock()
	err := slot.err
	slot.mu.Unlock()
	if err != nil {
		return out, err
	}
	// The truth folds not-busy within the window (the settle gate's
	// clear — the stream's live fold must agree the turn ended).
	if _, err := AwaitTruth(ctx, w, EdgeScript, PhaseSettled, string(r.env.id),
		func() (TruthView, error) { return r.Truth(ctx, s) },
		func(v TruthView) bool { return v.NotBusy() }); err != nil {
		return out, err
	}
	if fold != nil {
		fold.mu.Lock()
		settled := fold.lastStatus == "" || fold.lastStatus == session.StatusIdle
		fold.mu.Unlock()
		if !settled {
			return out, fmt.Errorf("the stream fold disagrees with the settle witness — the truth surfaces must give the same answer (the D9 rule)")
		}
	}
	out.AssistantText = "settled"
	return out, nil
}

func (r *realHandle) AwaitFailure(ctx context.Context, s SessionRef, w Window) (FailureOutcome, error) {
	r.mu.Lock()
	slot := r.lastSent[s.ID]
	r.mu.Unlock()
	out := FailureOutcome{}
	select {
	case <-slot.done:
	case <-ctx.Done():
		return out, ctx.Err()
	case <-time.After(w.effective()):
		return out, &WindowBreach{Window: w, Edge: EdgeScript, Phase: PhaseFailed,
			Harness: string(r.env.id), Elapsed: w.effective(),
			Last: TruthView{SessionID: s.ID, Detail: "the typed failure never landed"}, Scale: windowScale()}
	}
	slot.mu.Lock()
	defer slot.mu.Unlock()
	if slot.err == nil && slot.msg != nil && slot.msg.Error != nil {
		out.Code = slot.msg.Error.Code
		out.Verbatim = slot.msg.Error.Message
		return out, nil
	}
	if slot.err != nil {
		out.Code = turnErrorCode(slot.msg)
		out.Verbatim = slot.err.Error()
		return out, nil
	}
	return out, fmt.Errorf("the abort landed as a NORMAL completion — the typed failure class never surfaced (B2)")
}

// turnErrorCode renders the typed failure code from the failed turn's
// message (the session.ErrCode* vocabulary where the adapter carries
// it).
func turnErrorCode(msg *session.Message) string {
	if msg != nil && msg.Error != nil {
		return msg.Error.Code
	}
	return "unknown"
}

func (r *realHandle) Abort(ctx context.Context, s SessionRef) error {
	return r.ad.Abort(ctx, r.userID, r.wsID, s.ID)
}

func (r *realHandle) Release(ctx context.Context, s SessionRef) error {
	return r.ad.Release(ctx, r.userID, r.wsID, s.ID)
}

func (r *realHandle) Restart(ctx context.Context) error {
	// The lane's mid-turn kill lever: the suite asserts the recovery;
	// the lane kills the process (the composition has no process
	// handle — the honest split).
	cmd := strings.TrimSpace(os.Getenv(EnvHarnessRestartCmd))
	if cmd == "" {
		return &SkipError{Reason: SkipReason{
			Kind:    SkipKindLever,
			Missing: []string{EnvHarnessRestartCmd},
			Arm:     "restart/mid-turn-kill",
			Citation: fmt.Sprintf("%s is the lane's kill lever (e.g. the pod's harness process restart); the suite asserts the boot-epoch convergence and the re-drive recovery around it",
				EnvHarnessRestartCmd),
		}}
	}
	return runLaneLever(ctx, cmd)
}

func (r *realHandle) Upgrade(ctx context.Context) error {
	// The lane's upgrade lever: the reload seam is the harness's own
	// machinery (the generation boundary's edge); the lane wires it.
	cmd := strings.TrimSpace(os.Getenv(EnvHarnessUpgradeCmd))
	if cmd == "" {
		return &SkipError{Reason: SkipReason{
			Kind:    SkipKindLever,
			Missing: []string{EnvHarnessUpgradeCmd},
			Arm:     "upgrade/generation-boundary",
			Citation: fmt.Sprintf("%s is the lane's upgrade lever (the harness reload/restart that crosses the generation boundary); the suite asserts the busy reset and the coherent continuation around it",
				EnvHarnessUpgradeCmd),
		}}
	}
	return runLaneLever(ctx, cmd)
}

// runLaneLever runs ONE lane lever (sh -c; the lever is the lane's
// trusted wiring, never suite-authored).
func runLaneLever(ctx context.Context, cmd string) error {
	cctx, cancel := context.WithTimeout(ctx, laneLeverBound)
	defer cancel()
	out, err := exec.CommandContext(cctx, "sh", "-c", cmd).CombinedOutput() //nolint:gosec // G204: the lever is the lane's env-provided wiring
	if err != nil {
		return fmt.Errorf("the lane lever %q failed: %v — output: %s", cmd, err, strings.TrimSpace(string(out)))
	}
	return nil
}

// laneLeverBound bounds one lever's run (a hung lever is the lane's
// outage, not the suite's wedge).
const laneLeverBound = 60 * time.Second

func (r *realHandle) Restore(ctx context.Context, s SessionRef) error {
	// Attach-on-demand (#1627): the adapter's next verb re-attaches;
	// the restore re-arms the fold (the stream died with the process).
	if err := r.attachFold(ctx, s.ID); err != nil {
		// The pre-edge fold may still hold the route — a live
		// subscription is not a failure (the fold is the same surface).
		r.logger.Warn("statusprop restore: re-subscribe", zap.String("session", s.ID), zap.Error(err))
	}
	return nil
}

func (r *realHandle) Truth(ctx context.Context, s SessionRef) (TruthView, error) {
	r.mu.Lock()
	fold := r.folds[s.ID]
	r.mu.Unlock()
	v := TruthView{SessionID: s.ID, TurnCount: -1}
	if fold == nil {
		return v, nil
	}
	fold.mu.Lock()
	live := fold.lastStatus == session.StatusBusy || fold.lastStatus == session.StatusCompacting
	streaming := !fold.lastActivity.IsZero() && time.Since(fold.lastActivity) < streamActivityFresh
	lastMark := fold.lastStatus
	fold.mu.Unlock()
	// The record-vs-alive rule at the read: busy evidence is the
	// LIVE fold (a live status mark or fresh stream activity) —
	// never a record-only answer. The adapter's GetSession readback
	// cross-checks (the readback's idle is the record's idle; the
	// live fold owns busy truth).
	v.Busy = live || streaming
	v.Streaming = streaming
	if sess, err := r.ad.GetSession(ctx, r.userID, r.wsID, s.ID); err == nil && sess != nil {
		v.Detail = fmt.Sprintf("readback_status=%s", sess.Status)
		if sess.Status == session.StatusBusy || sess.Status == session.StatusCompacting {
			v.Busy = true // the readback's live busy IS busy evidence
		}
	}
	// D9's ONE busy answer at the render (#1574: busy AND the
	// components that say why): the view's own surfaces must agree —
	// at the real adapter seam the busy WHY is the live mark plus the
	// fresh activity (the fake plane's in-flight/queue components do
	// not exist here), so a busy view renders streaming=true and the
	// BUSY status even while the mark lags the first delta; a not-busy
	// view renders its landed terminal mark (idle/error), never a
	// stale live mark (a mark with cold activity carries no busy
	// answer — the record-vs-alive rule's own read — so it renders
	// evidence-neutral rather than resurrecting busy on the Status
	// surface).
	if v.Busy {
		v.Streaming = true
		v.Status = abiStatusName(statusBusyABI)
	} else if lastMark != "" && lastMark != session.StatusBusy && lastMark != session.StatusCompacting {
		v.Status = abiStatusName(realFoldStatusABI(lastMark))
	}
	return v, nil
}

// realFoldStatusABI maps the fold's landed session.Status mark onto
// the ABI vocabulary the driver's render/assert vocabulary reads (the
// D9 surfaces' shared name space).
func realFoldStatusABI(st session.Status) abiv1.SessionStatus {
	switch st {
	case session.StatusIdle:
		return abiv1.SessionStatus_SESSION_STATUS_IDLE
	case session.StatusError:
		return abiv1.SessionStatus_SESSION_STATUS_ERROR
	case session.StatusCompacting:
		return abiv1.SessionStatus_SESSION_STATUS_COMPACTING
	case session.StatusBusy:
		return abiv1.SessionStatus_SESSION_STATUS_BUSY
	default:
		return abiv1.SessionStatus_SESSION_STATUS_UNSPECIFIED
	}
}

// streamActivityFresh is the live-activity window: a stream part event
// inside it is live turn activity (busy evidence); older activity is
// the record's history.
const streamActivityFresh = 10 * time.Second

func (r *realHandle) TranscriptEntries(ctx context.Context, s SessionRef, text string) (int, error) {
	hist, err := r.ad.GetHistory(ctx, r.userID, r.wsID, s.ID)
	if err != nil {
		return 0, err
	}
	n := 0
	for _, m := range hist {
		if m.Type != session.MessageUser {
			continue
		}
		// The exactly-once oracle reads the user entry from the
		// contract's documented user-text carriers: the Text field AND
		// its materialized PartText (the parity contract — user text
		// rides both at creation, "exactly like the assistant arms do",
		// because parts-based consumers drop parts-less rows). The
		// history surfaces deliver the part carrier (live-verified
		// 2026-12-18 on the 2.4.5 V2 store: the Text field is the
		// constructors' creation shape, not the history reader's). One
		// message counts ONCE whichever carrier it rides.
		if m.Text == text {
			n++
			continue
		}
		for _, p := range m.Parts {
			if p.Type == session.PartText && p.Text == text {
				n++
				break
			}
		}
	}
	return n, nil
}

func (r *realHandle) LapseClaim(ctx context.Context, s SessionRef) error {
	// The board-plane claim lapse is L3's machinery (the board's
	// reconciler + the claim-token guard) — the suite's composition
	// does not own it; the arm skips loudly naming its scope. The
	// re-drive arms that DO ride this composition run without the
	// lapse (the fresh-token re-entry is the Restore+Drive below).
	return &SkipError{Reason: SkipReason{
		Kind:     SkipKindTierGate,
		Missing:  []string{"the board-plane claim-lapse composition (pkg/board's reconciler + the claim-token guard — the L3 lane's stack)"},
		Arm:      "re-claim/lapse",
		Citation: "the suite's real-LLM composition is the adapter seam (L1) + the pod surfaces; the board-plane lapse rides the L3 lane's store pins (pkg/board fleet_lifecycle_2265_pins_test.go) and the pod e2e",
	}}
}

func (r *realHandle) HoldLiveBusy(ctx context.Context, s SessionRef) error {
	// The live-registry veto's arm rides the store reader's LiveBusy
	// seam — the suite's real composition has no harness-store reader
	// wired (the authority's store seam is the production boot's
	// wiring); the arm skips loudly naming its scope.
	return &SkipError{Reason: SkipReason{
		Kind:     SkipKindTierGate,
		Missing:  []string{"the authority's store-reader seam over the real pod (the LiveBusy witness — the production agentd boot's wiring)"},
		Arm:      "re-claim/live-registry-veto",
		Citation: "the REAL record-vs-alive machinery is exercised over the fake harness (the tier-1 legs, the LiveBusy seam); the real pod's store reader rides the agentd boot",
	}}
}

func (r *realHandle) ReclaimEvidence(ctx context.Context, s SessionRef) (bool, error) {
	return false, &SkipError{Reason: SkipReason{
		Kind:     SkipKindTierGate,
		Missing:  []string{"the authority's reconcile pass over the real pod (the L2 wiring composition — the production agentd boot's machinery)"},
		Arm:      "re-claim/evidence-re-read",
		Citation: "the REAL reconcile machinery is exercised over the fake harness (the tier-1 legs); the real pod's authority rides the agentd boot, not this suite's composition",
	}}
}

// real_test.go — the tier-2/3 real-LLM arm: the SAME ONE driver
// (HarnessStatusPropagationEdges) over the REAL handle — a real
// session per harness, driven by REAL LLM turns through the
// registry-built adapter, every lifecycle edge asserted to HOLD and be
// OBSERVED per B7's documented recovery, wall-time budget-capped per
// the #2387 decision.
//
// The gates (governance rule 5 — a SKIP is never a pass):
//   - `-short` (the per-PR CI lane) → tier-gate skip naming the lane;
//   - LLM_BASE_URL / LLM_API_KEY / LLM_MODEL absent → credential skip
//     naming exactly the missing variables (the local/test.sh pattern);
//   - STATUSPROP_HARNESS / STATUSPROP_HARNESS_ENDPOINT absent →
//     endpoint skip naming the lane wiring;
//   - flag-off sub-arms (e.g. opencode's fleet.release no-op) skip
//     INSIDE the matrix naming the flag;
//   - unwired lane levers (restart/upgrade commands) skip naming the
//     lever env.
//
// The wall-time caps: STATUSPROP_WALL_TIME_BUDGET (default 30m — the
// nightly's per-harness cap) and STATUSPROP_LEG_BUDGET (default 90s —
// raise it on a live pod; a real LLM turn outlives the fake's clock).
// A cap breach fails LOUDLY naming the cap and dumping the partial
// ledger; the window scale (STATUSPROP_WINDOW_SCALE) must size the
// windows to real turn latencies — a scaled run's breaches report the
// scale.

// TestHarnessStatusPropagationEdges_RealLLM: the full matrix over the
// real handle for the env-named harness (the tier-2 lane's pod serves
// ONE harness per run — the env NAMES the handle, the registry
// validates it, the adapters translate).
//
// The lane mode (the LOCAL-SPAWN contract, tests/harness/localspawn):
// STATUSPROP_HARNESS_SPAWN ∈ {local, pod}; unset resolves LOCAL when
// STATUSPROP_HARNESS_ENDPOINT is absent and POD when it is set. The
// LOCAL mode drives the registry-built opencode adapter against the
// spawned harness — which binds agentd.AgentPort (the registry
// factories carry no port override: the pod wiring constraint the
// handle check enforces holds on BOTH topologies).
func TestHarnessStatusPropagationEdges_RealLLM(t *testing.T) {
	if testing.Short() {
		skipLoud(t, SkipReason{
			Kind:     SkipKindTierGate,
			Missing:  []string{"-short (the per-PR CI lane runs the tier-1 fake legs; the real-LLM arms are the nightly/release lanes)"},
			Arm:      "real-llm/full-matrix",
			Citation: "tier-2 runs `.github/workflows/harness-behavior-nightly.yml`; tier-3 the release gate — both credentialed pods (the local/test.sh pattern)",
		})
	}
	arm := "real-llm/full-matrix"
	mode, merr := localspawn.ResolveMode("STATUSPROP", "STATUSPROP_HARNESS_ENDPOINT")
	if merr != nil {
		t.Fatal(merr)
	}
	var env *realEnvHarness
	if mode == localspawn.ModeLocal {
		// The credential gate BEFORE the spawn (typed, loud): the local
		// mode writes the spawned harness's provider config from the
		// credential pattern — absent credentials skip the real arms,
		// never spawn a model-blind harness.
		if missing := localspawn.MissingCredentials(); len(missing) > 0 {
			skipLoud(t, SkipReason{
				Kind:     SkipKindCredential,
				Missing:  missing,
				Arm:      arm,
				Citation: "the LOCAL-SPAWN mode spawns the opencode harness and writes its provider config from the local/test.sh credential pattern (LLM_BASE_URL/LLM_API_KEY/LLM_MODEL) — absent credentials skip, never spawn a model-blind harness",
			})
		}
		// The LOCAL-SPAWN mode: the registry-built opencode adapter
		// against the spawned harness (the agent-port topology — the
		// registry factories ride agentd.AgentPort on every topology).
		spawn := localspawn.OpenCodeOnAgentPort(t)
		env = &realEnvHarness{
			id:       agent.AgentTypeOpenCode,
			endpoint: "127.0.0.1",
			port:     spawn.Port,
			password: spawn.Password,
		}
	} else {
		resolved, reason := resolveRealHarness(arm)
		if reason != nil {
			skipLoud(t, *reason)
		}
		env = resolved
	}
	h, err := newRealHandle(env)
	if err != nil {
		t.Fatalf("the registry could not build the %s handle: %v", env.id, err)
	}

	ctx := context.Background()
	budget := BudgetFromEnv()
	budget.Start("real-llm[" + string(env.id) + "]")
	t.Logf("the real arm's caps: run=%s leg=%s window-scale=%g (size the scale to the live turn latencies — a real LLM turn outlives the fake's clock)",
		budget.Total, budget.Leg, windowScale())

	report := HarnessStatusPropagationEdges(ctx, t, h, budget)
	for _, leg := range report.Legs {
		if leg.Outcome == "FAIL" {
			t.Errorf("leg %s/%s FAILED: %s", leg.Edge, leg.Phase, leg.Note)
		}
	}
	t.Logf("%s", report.Render())

	// The charter's SIXTH lifecycle edge — concurrent sessions — runs
	// the SAME ONE implementation over the real handle (the tier-1 leg
	// runs it over the fake; the two planes share every assertion).
	// Budget- and janitor-accounted like every matrix leg.
	t.Run("concurrent", func(t *testing.T) {
		name := "concurrent"
		if err := budget.CheckLeg("statusprop[" + string(env.id) + "]/" + name); err != nil {
			t.Fatal(err) // the breach's error IS the loud dump (cap + partial ledger)
		}
		legCtx, cancel := timeoutCtx(ctx, &budget)
		defer cancel()
		// The per-leg fleet release (legFleetJanitor) — deferred so a
		// failed leg releases too (the leg's own release arm covers the
		// happy path; the janitor covers every earlier exit).
		if j, ok := any(h).(legFleetJanitor); ok {
			defer func() {
				jctx, jcancel := context.WithTimeout(context.WithoutCancel(ctx), legReleaseBound)
				defer jcancel()
				if rerr := j.ReleaseLegSessions(jctx); rerr != nil {
					t.Logf("leg %s: the per-leg fleet release failed (%v) — the fleet may stay hot; the next leg's spawn names it", name, rerr)
				}
			}()
		}
		started := time.Now()
		note, err := cellConcurrentIsolation(legCtx, t, h)
		spent := time.Since(started)
		if err != nil {
			budget.Record("statusprop["+string(env.id)+"]/"+name, spent, "FAIL")
			t.Fatalf("leg %s [%s]: %v", name, HarnessSummary(h), err)
		}
		budget.Record("statusprop["+string(env.id)+"]/"+name, spent, "pass")
		t.Logf("leg %s: %s", name, note)
	})
}

// stubTruthAdapter answers the Truth readback with a settled idle
// record — the record arm of the cross-check (the fold owns the busy
// truth under test; the readback must never ADD busy here, and the
// record's idle is exactly the state a settle witness leaves).
type stubTruthAdapter struct {
	agent.Adapter
}

func (stubTruthAdapter) GetSession(context.Context, string, string, string) (*session.Session, error) {
	return &session.Session{Status: session.StatusIdle}, nil
}

// TestRealHandle_TruthBusyClearsAfterSettleWitness pins the settle
// witness's latch clear: fresh stream activity is busy evidence, but a
// landed non-live status mark is the record's terminal witness — the
// streaming latch must clear WITH it. Without the clear, the unscaled
// 10s freshness window outlives the scaled 3–5s settle windows and
// every real-LLM settle/failure cell deterministically breaches at the
// shipped defaults (the tier-2 arms could not pass their own windows).
func TestRealHandle_TruthBusyClearsAfterSettleWitness(t *testing.T) {
	r := &realHandle{
		ad:       stubTruthAdapter{},
		userID:   "statusprop-suite",
		wsID:     "ws-statusprop",
		logger:   zap.NewNop(),
		folds:    map[string]*streamFold{},
		lastSent: map[string]*sentTurn{},
	}
	s := SessionRef{ID: "ses-settle-witness"}
	fold := &streamFold{}
	r.folds[s.ID] = fold
	ctx := context.Background()

	// Mid-turn: the busy mark + fresh part activity ARE busy evidence.
	activity := make(chan session.Event, 4)
	activity <- session.Event{Type: session.EventSessionStatus, Status: session.StatusBusy}
	activity <- session.Event{Type: session.EventPartStart}
	activity <- session.Event{Type: session.EventPartDelta}
	close(activity)
	r.pumpFold(s.ID, activity, fold)

	view, err := r.Truth(ctx, s)
	if err != nil {
		t.Fatalf("the mid-turn truth read failed: %v", err)
	}
	if !view.Busy || !view.Streaming {
		t.Fatalf("fresh part activity must read busy (live turn activity IS busy evidence): busy=%t streaming=%t", view.Busy, view.Streaming)
	}

	// The settle witness lands (the record's idle mark): the streaming
	// latch clears with it and the truth answers not-busy inside its
	// own settle window — the answer the real settle cells await.
	witness := make(chan session.Event, 1)
	witness <- session.Event{Type: session.EventSessionStatus, Status: session.StatusIdle}
	close(witness)
	r.pumpFold(s.ID, witness, fold)

	fold.mu.Lock()
	cleared := fold.lastActivity.IsZero()
	fold.mu.Unlock()
	if !cleared {
		t.Fatal("the landed idle mark must clear the streaming latch — fresh activity older than the witness is the record's history, not busy evidence")
	}
	if _, err := AwaitTruth(ctx, WindowSettlePropagate, EdgeScript, PhaseSettled, "real-handle-pin",
		func() (TruthView, error) { return r.Truth(ctx, s) },
		func(v TruthView) bool { return v.NotBusy() }); err != nil {
		t.Fatalf("the truth must answer not-busy inside %s once the settle witness landed: %v", WindowSettlePropagate.Name, err)
	}
}
