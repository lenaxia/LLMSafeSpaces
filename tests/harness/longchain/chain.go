// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package longchain

// chain.go — the ONE chain driver (contract §0.3 rule 4, §6): B4's
// ≥N-turn + ≥min-tool-call chain driven through the ABSTRACT interface,
// parameterized by the harness handle (the handle selects the harness
// and reads its §1.3 declarations; the ASSERTIONS never branch on the
// harness). It owns:
//
//   - the per-turn loop: status truth at every sampled point (B3's
//     bounded window), settle-or-typed per turn (B1/B2 at chain depth),
//     budget admission/charge (the #2387 posted caps), the no-progress
//     window per turn (a halt = typed NoProgressError + dump),
//   - the segmented run discipline: ONE segment per RunSegment (the
//     nightly leg), RunToCompletion looping segments for the tier-1
//     mocked endurance lane; the cumulative ledger carries partial
//     progress across segments (SaveCarried at every boundary AND
//     before every loud failure returns — never a silent truncate),
//   - the process.model witness arms: child_per_session drives ONE
//     mid-chain Release (the bounded edge: the chain continues through
//     attach-on-demand); multi_session_server drives no release (the
//     single-process survival witness),
//   - the end-condition evaluation over the WHOLE carried ledger:
//     completeness, transcript-count equality (the transcript's turn
//     count equals the drive's ledger count), the tool-density bound,
//     the history-walk tool-total reconciliation.

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/lenaxia/llmsafespaces/pkg/agent"
	"github.com/lenaxia/llmsafespaces/pkg/session"
)

// EnduranceHarness is the interface-level surface B4's chain drives —
// the subset of pkg/agent.Adapter the chain needs. The production
// adapters (pkg/agent/pi, pkg/agent/opencode) satisfy it implicitly
// (full Adapter); the tier-1 scripted mock implements the same surface
// with no wire shapes (the translation stays the adapters' domain).
type EnduranceHarness interface {
	CreateSession(ctx context.Context, userID, workspaceID, title string) (*session.Session, error)
	Send(ctx context.Context, userID, workspaceID, sessionID, text string, opts session.SendOpts) (*session.Message, error)
	GetSession(ctx context.Context, userID, workspaceID, sessionID string) (*session.Session, error)
	CountMessages(ctx context.Context, userID, workspaceID, sessionID string) (int, error)
	GetHistory(ctx context.Context, userID, workspaceID, sessionID string) ([]session.Message, error)
	Release(ctx context.Context, userID, workspaceID, sessionID string) error
}

// B4's contract defaults (§2 B4 bounds): N ≥ 200, tool-call density
// ≥ 100, segment size = the #2387 posted nightly turn cap.
const (
	DefaultTurns        = 200
	DefaultMinToolCalls = 100
	DefaultSegmentTurns = 50
	DefaultNoProgress   = 2 * time.Minute
	DefaultStatusWindow = 30 * time.Second
	DefaultPollInterval = 5 * time.Millisecond
)

// NoToolDensityBound is MinToolCalls' explicit sentinel for a chain
// whose prompt forbids tools BY DESIGN (the real no-tool endurance
// turn — the #2387 posted decision: the tool-density depth witness
// rides tier-1's mocked lane): the density end-condition is off and the
// chain's depth witness is the turn count. Only the sentinel disables
// the bound — a zero MinToolCalls still fills DefaultMinToolCalls, so
// a config typo can never silently drop the density bar the contract
// states.
const NoToolDensityBound = -1

// VerdictKind is the chain's terminal disposition. VerdictPartialCarried
// is NEVER a pass of B4: it names the carried progress and the resume
// point; only VerdictComplete asserts the end-condition.
type VerdictKind string

const (
	VerdictComplete       VerdictKind = "complete"        // the end-condition holds over the whole carried ledger
	VerdictPartialCarried VerdictKind = "partial_carried" // segments done, chain incomplete, progress carried
	VerdictFailed         VerdictKind = "failed"          // a typed mid-chain failure (cap/stall/truth/loss)
)

// ChainConfig parameterizes ONE chain (the contract §2 B4 bounds: every
// window a behavior promises is bounded and parameterized).
type ChainConfig struct {
	// ChainID scopes the chain across segments/nights (the carried
	// ledger's identity). Empty derives from the harness + N.
	ChainID string
	// Harness is the handle (the ONE registry's vocabulary).
	Harness     agent.AgentType
	UserID      string
	WorkspaceID string
	// Turns is the chain's N (default 200 — the contract's bar).
	Turns int
	// MinToolCalls is the density end-condition (default 100; the
	// explicit NoToolDensityBound sentinel disables it for a chain
	// whose prompt forbids tools by design — the real no-tool lane).
	MinToolCalls int
	// SegmentTurns is one segment-run's size (default 50 — the #2387
	// posted nightly cap; each segment-run gets a FRESH
	// BudgetAccountant against cfg.Budget).
	SegmentTurns int
	// Budget is the per-segment-run cap set. Zero fields fill from
	// PostedTier2Caps + the parameterized bounds.
	Budget Budget
	// RecycleAtTurn drives the child_per_session bounded edge: ONE
	// mid-chain Release, the chain continuing through attach-on-
	// demand. 0 = the handle default (Turns/2, child_per_session
	// only); negative disables the edge entirely.
	RecycleAtTurn int
	// ContinueOnTypedFailure keeps the chain driving after a typed
	// turn failure (B2's "the chain continues or ends typed" arm).
	// Default false: the chain ends typed at the failure.
	ContinueOnTypedFailure bool
	// ArtifactsDir receives the failure dumps. Empty →
	// DefaultArtifactDir.
	ArtifactsDir string
	// PollInterval is the status-truth poll cadence (default 5ms —
	// fake-scale; the real legs let the default stand).
	PollInterval time.Duration
	// TurnPrompt renders ONE turn's prompt (index, total, chainID).
	// Empty → the driver's default wording (the fake lanes' shape).
	// The REAL-LLM legs set a BOUNDED scripted turn: an open-ended
	// "advance the synthetic task" on a real harness is a tool-work
	// invitation — the 2026-12-18 live leg's turn 1 ran the platform's
	// own MCP surface for minutes (the model built chain-state files),
	// the no-progress halt fired loud and CORRECT, and the chain never
	// drove. The endurance the real segment measures is the CHAIN
	// discipline at depth (settle-or-typed per turn, status truth,
	// count reconciliation, the carried ledger) — the tool-density
	// depth witness rides tier-1's mocked lane per the #2387 posted
	// decision.
	TurnPrompt func(index, total int, chainID string) string
}

// withDefaults fills the zero fields (the returned copy is what drives).
func (c ChainConfig) withDefaults() ChainConfig {
	if c.Turns <= 0 {
		c.Turns = DefaultTurns
	}
	switch {
	case c.MinToolCalls == NoToolDensityBound:
		// The explicit no-tool-chain sentinel: the density end-
		// condition is off by design — a prompt that forbids tools
		// can never meet a bound, so the carried ledger's completion
		// would type a guaranteed LossToolDensity red the moment the
		// designed cross-night resumption reached N (the 2026-12-18
		// r1 review's test-integrity finding; #2387: the density
		// witness rides tier-1's mocked lane).
	case c.MinToolCalls <= 0:
		c.MinToolCalls = DefaultMinToolCalls
	}
	if c.SegmentTurns <= 0 {
		c.SegmentTurns = DefaultSegmentTurns
	}
	if c.SegmentTurns > c.Turns {
		c.SegmentTurns = c.Turns
	}
	if c.Budget.MaxTurns <= 0 {
		c.Budget.MaxTurns = PostedTier2Caps().MaxTurns
	}
	if c.Budget.MaxTokens <= 0 {
		c.Budget.MaxTokens = PostedTier2Caps().MaxTokens
	}
	if c.Budget.MaxWall <= 0 {
		c.Budget.MaxWall = PostedTier2Caps().MaxWall
	}
	if c.Budget.NoProgress <= 0 {
		c.Budget.NoProgress = DefaultNoProgress
	}
	if c.Budget.StatusWindow <= 0 {
		c.Budget.StatusWindow = DefaultStatusWindow
	}
	if c.PollInterval <= 0 {
		c.PollInterval = DefaultPollInterval
	}
	if c.UserID == "" {
		c.UserID = "longchain-e2e-user"
	}
	if c.WorkspaceID == "" {
		c.WorkspaceID = "longchain-e2e"
	}
	if c.ArtifactsDir == "" {
		c.ArtifactsDir = DefaultArtifactDir()
	}
	if c.ChainID == "" {
		c.ChainID = fmt.Sprintf("b4-%s-n%d", c.Harness, c.Turns)
	}
	if c.TurnPrompt == nil {
		c.TurnPrompt = func(index, total int, chainID string) string {
			return fmt.Sprintf("B4 endurance turn %d/%d (chain %s): advance the synthetic task one scripted step.", index, total, chainID)
		}
	}
	return c
}

// ChainResult is one run's terminal fact (never silence: a result is
// returned alongside every typed failure, carrying the ledger, the
// verdict, and the dump path).
type ChainResult struct {
	RunID        string
	ChainID      string
	Harness      agent.AgentType
	ProcessModel string
	Verdict      VerdictKind
	// Reason is the LOUD human wording (the carried progress on a
	// partial, the typed diagnosis on a failure).
	Reason string
	// DumpPath is the diagnostic artifact (empty on a green verdict —
	// a green chain writes no dump).
	DumpPath string
	// SegmentsDone / SegmentsTotal place the run in the chain's
	// segmentation.
	SegmentsDone  int
	SegmentsTotal int
	// ReachedFinalTurn + EndConditionMet are B4's two truth bits
	// (both asserted only on VerdictComplete).
	ReachedFinalTurn bool
	EndConditionMet  bool
	Ledger           *Ledger
}

// ChainDriver drives ONE chain (one carried ledger) over one harness.
type ChainDriver struct {
	cfg          ChainConfig
	flags        HarnessFlags
	harness      EnduranceHarness
	ledger       *Ledger
	resumed      bool
	carriedPath  string
	chainSession string // the chain's single attach point (set at spawn)
	lastDumpPath string
}

// NewChainDriver resolves the handle's §1.3 bindings (unknown handles
// fail typed BEFORE any turn drives) and opens the chain: an existing
// carried ledger for the chain id resumes (the #2387 reconciliation);
// a corrupt one is a typed loud failure — never a silent fresh start.
func NewChainDriver(cfg ChainConfig, harness EnduranceHarness) (*ChainDriver, error) {
	cfg = cfg.withDefaults()
	flags, err := DeclaredFlags(cfg.Harness)
	if err != nil {
		return nil, err
	}
	if harness == nil {
		return nil, fmt.Errorf("longchain: chain %s: nil harness for handle %q — the handle selects the adapter, never a framework branch", cfg.ChainID, cfg.Harness)
	}
	d := &ChainDriver{cfg: cfg, flags: flags, harness: harness}
	d.carriedPath = filepath.Join(cfg.ArtifactsDir, CarriedFileName(cfg.ChainID))
	if _, statErr := os.Stat(d.carriedPath); statErr == nil {
		ledger, loadErr := LoadCarriedLedger(d.carriedPath, cfg.ChainID, string(cfg.Harness), cfg.Turns)
		if loadErr != nil {
			return nil, loadErr
		}
		d.ledger = ledger
		d.resumed = true
		d.chainSession = ledger.SessionID()
	} else {
		d.ledger = NewLedger(cfg.ChainID, string(cfg.Harness), cfg.Turns)
	}
	return d, nil
}

// CarriedProgress reports the resumed state (the loud partial's
// wording uses it).
func (d *ChainDriver) CarriedProgress() (turns int, resumed bool) {
	return d.ledger.Count(), d.resumed
}

// SegmentsTotal is the chain's total segment count.
func (d *ChainDriver) SegmentsTotal() int {
	n := d.cfg.Turns / d.cfg.SegmentTurns
	if d.cfg.Turns%d.cfg.SegmentTurns != 0 {
		n++
	}
	return n
}

// RunSegment drives ONE segment-run (≤ SegmentTurns turns under a FRESH
// BudgetAccountant — the #2387 posted per-run caps) and persists the
// carried ledger at its boundary. This is the tier-2 nightly leg: one
// invocation = one nightly run's segment; the chain completes across
// invocations through the carried ledger. Every failure path is typed +
// dumped; nothing truncates silently.
func (d *ChainDriver) RunSegment(ctx context.Context) (*ChainResult, error) {
	runID := fmt.Sprintf("%s-%s", d.cfg.ChainID, time.Now().UTC().Format("20060102T150405.000000000"))

	// A carried ledger that already reached N evaluates its
	// end-condition (a completed chain re-answered is still only a
	// pass through the full evaluation).
	done, evalErr := d.evaluateIfComplete(ctx, runID)
	if evalErr != nil {
		return d.result(runID, VerdictFailed, evalErr.Error()), evalErr
	}
	if done {
		return d.result(runID, VerdictComplete, d.completeReason()), nil
	}

	acct := NewBudgetAccountant(d.cfg.Budget, runID)
	segmentTarget := d.ledger.Count() + d.cfg.SegmentTurns
	if segmentTarget > d.cfg.Turns {
		segmentTarget = d.cfg.Turns
	}
	d.ledger.Note("segment_start", fmt.Sprintf("run=%s turns %d..%d of %d (fresh accountant: the posted caps %d turns / %d tokens / %s)",
		runID, d.ledger.Count()+1, segmentTarget, d.cfg.Turns, d.cfg.Budget.MaxTurns, d.cfg.Budget.MaxTokens, d.cfg.Budget.MaxWall))

	if d.ledger.Count() == 0 {
		if err := d.spawn(ctx, runID); err != nil {
			return d.failAfterCarry(runID, err)
		}
	}

	for d.ledger.Count() < segmentTarget {
		index := d.ledger.Count() + 1
		if err := d.driveTurn(ctx, runID, acct, index); err != nil {
			return d.failAfterCarry(runID, err)
		}
	}

	// The segment boundary: carry the partial progress (the next
	// night's run resumes here), then either evaluate the end-
	// condition (the chain reached N) or answer the typed partial.
	if err := d.ledger.SaveCarried(d.carriedPath); err != nil {
		return d.result(runID, VerdictFailed, err.Error()), err
	}
	done, evalErr = d.evaluateIfComplete(ctx, runID)
	if evalErr != nil {
		return d.result(runID, VerdictFailed, evalErr.Error()), evalErr
	}
	if done {
		return d.result(runID, VerdictComplete, d.completeReason()), nil
	}
	remaining := d.cfg.Turns - d.ledger.Count()
	reason := fmt.Sprintf(
		"partial carried — NOT a pass of B4: chain %s holds %d/%d turns (%d tool calls) after segment-run %s; %d turn(s) remain; progress carried in %s; the end-condition is evaluated over the whole carried ledger only when it reaches N=%d (the #2387 reconciliation: segmented runs under the posted caps, the ledger carrying partial progress)",
		d.cfg.ChainID, d.ledger.Count(), d.cfg.Turns, d.ledger.ToolCallTotal(), runID, remaining, d.carriedPath, d.cfg.Turns)
	return d.result(runID, VerdictPartialCarried, reason), nil
}

// RunToCompletion loops segment-runs (each with a fresh accountant — the
// posted caps bind per run) until the chain completes or a leg fails.
// This is the tier-1 mocked endurance lane's driver (the #2387 posted
// decision: "200+ turns rides tier-1's mocked endurance lane instead").
func (d *ChainDriver) RunToCompletion(ctx context.Context) (*ChainResult, error) {
	for {
		res, err := d.RunSegment(ctx)
		if err != nil {
			return res, err
		}
		if res.Verdict == VerdictComplete {
			return res, nil
		}
		if res.Verdict != VerdictPartialCarried {
			return res, fmt.Errorf("longchain: unexpected verdict %q mid-chain: %s", res.Verdict, res.Reason)
		}
	}
}

// completeReason is the green verdict's loud wording (what held, named).
func (d *ChainDriver) completeReason() string {
	density := fmt.Sprintf("%d tool calls (density bound %d)", d.ledger.ToolCallTotal(), d.cfg.MinToolCalls)
	if d.cfg.MinToolCalls == NoToolDensityBound {
		density = fmt.Sprintf("%d tool calls (density bound off — the no-tool chain; the #2387 decision: the density witness rides tier-1's mocked lane)", d.ledger.ToolCallTotal())
	}
	return fmt.Sprintf(
		"chain %s complete: %d/%d turns settled-or-typed, %s, transcript reconciles, status truth held across the whole chain (process.model=%s)",
		d.cfg.ChainID, d.ledger.ResolvedCount(), d.cfg.Turns, density, d.flags.ProcessModel)
}

// failAfterCarry carries the partial ledger BEFORE the loud failure
// returns — a breach/stall/wedge truncates nothing silently.
func (d *ChainDriver) failAfterCarry(runID string, err error) (*ChainResult, error) {
	if carryErr := d.ledger.SaveCarried(d.carriedPath); carryErr != nil {
		return d.result(runID, VerdictFailed,
			fmt.Sprintf("%v (AND the carry failed: %v — inspect the artifacts dir)", err, carryErr)), err
	}
	return d.result(runID, VerdictFailed, err.Error()), err
}

// spawn creates the chain's session (the drive's attach point) and
// asserts the spawn truth (idle before the first send).
func (d *ChainDriver) spawn(ctx context.Context, runID string) error {
	s, err := d.harness.CreateSession(ctx, d.cfg.UserID, d.cfg.WorkspaceID,
		fmt.Sprintf("B4 longchain %s (chain %s)", d.cfg.Harness, d.cfg.ChainID))
	if err != nil {
		return fmt.Errorf("longchain: chain %s run %s: spawn failed: %w", d.cfg.ChainID, runID, err)
	}
	d.chainSession = s.ID
	d.ledger.SetSessionID(s.ID)
	d.ledger.Note("spawned", fmt.Sprintf("session=%s (process.model=%s)", s.ID, d.flags.ProcessModel))
	return d.awaitIdle(ctx, runID, 0, "spawn")
}

// driveTurn drives ONE turn through the interface: budget admission →
// status truth (pre-send) → the no-progress-bounded Send → settle-or-
// typed → token charge → status truth (post-settle) → the process.model
// edge. Every failure path is typed; the halt records itself unresolved.
func (d *ChainDriver) driveTurn(ctx context.Context, runID string, acct *BudgetAccountant, index int) error {
	if err := acct.AdmitTurn(d.ledger.Tail(5)); err != nil {
		return d.dumped(runID, DumpReasonBudgetCap, "", err)
	}
	if err := d.awaitIdle(ctx, runID, index, "pre_send"); err != nil {
		return err
	}

	rec := d.ledger.StartTurn()
	turnCtx, cancel := context.WithTimeout(ctx, d.cfg.Budget.NoProgress)
	defer cancel()

	prompt := d.cfg.TurnPrompt(index, d.cfg.Turns, d.cfg.ChainID)
	//lsp:prompt-passthrough the endurance test harness plays the user against a scripted chain — no production writer routes here
	msg, sendErr := d.harness.Send(turnCtx, d.cfg.UserID, d.cfg.WorkspaceID, d.chainSession, prompt,
		session.SendOpts{DedupKey: fmt.Sprintf("%s:turn:%d", d.cfg.ChainID, index)})

	// The no-progress window: a Send that outlives it is the stall
	// class (IC-2) — the run fails LOUDLY with the dump; the turn
	// stays UNRESOLVED in the ledger (the halt is recorded, never
	// swallowed).
	if errors.Is(turnCtx.Err(), context.DeadlineExceeded) && (sendErr != nil || msg == nil) {
		npErr := &NoProgressError{
			RunID:          runID,
			Window:         d.cfg.Budget.NoProgress,
			TurnIndex:      index,
			LastProgressAt: rec.StartedAt,
			LedgerTail:     d.ledger.Tail(10),
		}
		return d.dumped(runID, DumpReasonNoProgress, "", npErr)
	}
	if sendErr != nil {
		if errors.Is(ctx.Err(), context.Canceled) {
			// The CALLER aborted the chain — typed (the aborted
			// class, never overwritten by any repair — B2).
			d.ledger.ResolveFailed(rec, session.ErrCodeAborted, "the chain drive was aborted by its caller")
			return fmt.Errorf("longchain: chain %s run %s aborted by caller at turn %d", d.cfg.ChainID, runID, index)
		}
		code, reason := typedFailureShape(sendErr)
		d.ledger.ResolveFailed(rec, code, reason)
		d.ledger.Note("typed_failure", fmt.Sprintf("turn %d failed typed: %s", index, reason))
		if !d.cfg.ContinueOnTypedFailure {
			return d.dumped(runID, DumpReasonTypedEnd, "", fmt.Errorf(
				"chain %s ended TYPED at turn %d (B2: the chain continues or ends typed — never silence): %s; partial ledger carried in %s",
				d.cfg.ChainID, index, reason, d.carriedPath))
		}
	} else {
		d.ledger.ResolveSettled(rec, msg)
		if err := acct.ChargeSettled(rec.Tokens, d.ledger.Tail(5)); err != nil {
			return d.dumped(runID, DumpReasonBudgetCap, "", err)
		}
	}

	// Post-settle status truth: the busy→idle transition must land
	// within B3's bounded window — a latched busy (the wedge class,
	// IC-4) fails the chain LOUDLY mid-chain.
	if err := d.awaitIdle(ctx, runID, index, "post_settle"); err != nil {
		return err
	}

	// The process.model edge: the child_per_session bounded arm
	// drives ONE mid-chain release; the chain continues through
	// attach-on-demand (the next Send re-attaches — continuity is
	// asserted by the end-condition evaluation). The
	// multi_session_server arm performs no release.
	if d.flags.ProcessModel == ProcessModelChildPerSession {
		edge := d.cfg.RecycleAtTurn
		if edge == 0 {
			edge = d.cfg.Turns / 2
		}
		if edge > 0 && index == edge {
			if err := d.harness.Release(ctx, d.cfg.UserID, d.cfg.WorkspaceID, d.chainSession); err != nil {
				return d.dumped(runID, DumpReasonTypedEnd, "", fmt.Errorf(
					"chain %s: the child_per_session release edge at turn %d failed typed: %w", d.cfg.ChainID, index, err))
			}
			d.ledger.Note("release_edge", fmt.Sprintf("turn %d: the child released (the bounded edge); the next turn re-attaches on demand", index))
		}
	}
	return nil
}

// typedFailureShape maps a send error onto the ledger's typed-failure
// fields: the harness's own words ride VERBATIM as the reason (B2: the
// gateway's own words are the diagnosis), the canonical code marks the
// class.
func typedFailureShape(err error) (code, reason string) {
	return session.ErrCodeProviderError, err.Error()
}

// awaitIdle samples B3's status truth at one bounded point: the session
// must read idle within the propagation window. An unknown/other status
// degrades conservatively (keep waiting — never idle-by-default) and
// breaches the window LOUD (typed StatusTruthError + dump — the latched
// busy wedge can never pass silently at chain depth).
func (d *ChainDriver) awaitIdle(ctx context.Context, runID string, turnIndex int, phase string) error {
	deadline := time.Now().Add(d.cfg.Budget.StatusWindow)
	for {
		s, err := d.harness.GetSession(ctx, d.cfg.UserID, d.cfg.WorkspaceID, d.chainSession)
		if err != nil {
			return d.dumped(runID, DumpReasonStatusTruth, "", fmt.Errorf(
				"chain %s run %s: the status read at turn %d phase %s failed typed: %w", d.cfg.ChainID, runID, turnIndex, phase, err))
		}
		if s != nil && s.Status == session.StatusIdle {
			d.ledger.Note("status_idle", fmt.Sprintf("turn %d phase %s: idle (the settle witness %s holds)", turnIndex, phase, d.flags.SettleWitness))
			return nil
		}
		got := "nil session"
		if s != nil {
			got = string(s.Status)
		}
		if time.Now().After(deadline) {
			stErr := &StatusTruthError{RunID: runID, TurnIndex: turnIndex, Phase: phase, Got: got, Window: d.cfg.Budget.StatusWindow}
			return d.dumped(runID, DumpReasonStatusTruth, "", stErr)
		}
		select {
		case <-ctx.Done():
			return d.dumped(runID, DumpReasonStatusTruth, "", fmt.Errorf(
				"chain %s run %s: the status sample at turn %d phase %s outlived its caller's context: %w", d.cfg.ChainID, runID, turnIndex, phase, ctx.Err()))
		case <-time.After(d.cfg.PollInterval):
		}
	}
}

// evaluateIfComplete asserts B4's end-condition over the WHOLE carried
// ledger: completeness (every turn accounted), the transcript's turn
// count equal to the drive's ledger count (the no-loss arm), the
// tool-density bound, and the history-walk tool-total reconciliation
// (B8's full-walk rule at chain depth). It answers done=true only when
// the chain reached N with every invariant green (or red-typed on a
// violated invariant — never a silent pass).
func (d *ChainDriver) evaluateIfComplete(ctx context.Context, runID string) (bool, error) {
	if d.ledger.Count() < d.cfg.Turns {
		return false, nil
	}
	evalCtx, cancel := context.WithTimeout(ctx, d.cfg.Budget.StatusWindow)
	defer cancel()

	if err := d.ledger.Complete(runID); err != nil {
		return true, d.dumped(runID, DumpReasonLedgerLoss, "", err)
	}

	count, err := d.harness.CountMessages(evalCtx, d.cfg.UserID, d.cfg.WorkspaceID, d.chainSession)
	if err != nil {
		return true, d.dumped(runID, DumpReasonLedgerLoss, "", fmt.Errorf(
			"chain %s: the transcript count read failed typed: %w", d.cfg.ChainID, err))
	}
	// The scripted chain carries no compaction/redelivery: each
	// resolved turn is exactly one user + one assistant entry. The
	// equality IS the no-loss arm ("the transcript's turn count
	// equals the drive's ledger count" — contract §2 B4); any
	// divergence is a typed loud loss.
	if want := 2 * d.ledger.ResolvedCount(); count != want {
		return true, d.dumped(runID, DumpReasonLedgerLoss, "", &LedgerLossError{
			Kind: LossTranscriptCount, RunID: runID,
			Detail: fmt.Sprintf("the transcript holds %d messages against the ledger's %d resolved turns (expected %d = 2×resolved: one user + one assistant each) — a turn was lost or duplicated (IC-0)", count, d.ledger.ResolvedCount(), want),
		})
	}

	if d.cfg.MinToolCalls >= 0 && d.ledger.ToolCallTotal() < d.cfg.MinToolCalls {
		return true, d.dumped(runID, DumpReasonLedgerLoss, "", &LedgerLossError{
			Kind: LossToolDensity, RunID: runID,
			Detail: fmt.Sprintf("the chain's tool-call density is %d against the end-condition bound %d — the task did not force the depth (contract §2 B4: ≥100 tool calls)", d.ledger.ToolCallTotal(), d.cfg.MinToolCalls),
		})
	}

	history, err := d.harness.GetHistory(evalCtx, d.cfg.UserID, d.cfg.WorkspaceID, d.chainSession)
	if err != nil {
		return true, d.dumped(runID, DumpReasonLedgerLoss, "", fmt.Errorf(
			"chain %s: the history walk failed typed: %w", d.cfg.ChainID, err))
	}
	historyTools := 0
	for _, m := range history {
		for _, p := range m.Parts {
			if p.Type == session.PartTool && p.Tool != nil {
				historyTools++
			}
		}
	}
	if historyTools != d.ledger.ToolCallTotal() {
		return true, d.dumped(runID, DumpReasonLedgerLoss, "", &LedgerLossError{
			Kind: LossHistoryToolTotal, RunID: runID,
			Detail: fmt.Sprintf("the history walk carries %d tool parts against the ledger's %d — the transcript walk disagrees with the drive's ledger (the #1481/#754 count-oracle rule at chain depth)", historyTools, d.ledger.ToolCallTotal()),
		})
	}

	d.ledger.Note("end_condition", fmt.Sprintf("the end-condition holds: %d turns, %d tool calls, transcript=%d messages reconciles", d.ledger.ResolvedCount(), d.ledger.ToolCallTotal(), count))
	return true, nil
}

// dumped writes the failure's diagnostic dump (contract §2 B4 + §5 rule
// 4) and returns err untouched — the dump precedes the loud return, so
// even a red run carries its diagnosis. detail enriches the dump beyond
// err.Error() when non-empty. The dump NAMES the breached cap (asserted
// content, not presence).
func (d *ChainDriver) dumped(runID, reason, detail string, err error) error {
	if detail == "" && err != nil {
		detail = err.Error()
	}
	dump := buildDump(reason, dumpCapFor(reason, err), detail, runID, d.cfg, d.flags, d.ledger, 10)
	path, dumpErr := WriteDump(d.cfg.ArtifactsDir, dump)
	d.ledger.Note("dump_written", fmt.Sprintf("reason=%s path=%s (dumpErr=%v)", reason, path, dumpErr))
	if dumpErr != nil {
		return fmt.Errorf("longchain: chain %s run %s: %v (AND the diagnostic dump failed to write: %v — inspect the ledger: %s)",
			d.cfg.ChainID, runID, err, dumpErr, strings.Join(d.ledger.Tail(10), " | "))
	}
	d.lastDumpPath = path
	return err
}

// dumpCapFor names the breached cap inside the dump (the cap name is
// asserted content: the dump NAMES the cap, the run, the partial
// ledger). A *CapExceededError carries its own cap; the no-progress
// breach names the no_progress cap; a budget-reason dump whose error
// carries no cap falls back to the posted cap set.
func dumpCapFor(reason string, err error) string {
	switch {
	case reason == DumpReasonNoProgress:
		return CapNoProgress
	case reason == DumpReasonBudgetCap && err != nil:
		var capErr *CapExceededError
		if errors.As(err, &capErr) && capErr.Cap != "" {
			return capErr.Cap
		}
		return CapTurns + "|" + CapTokens + "|" + CapWallTime
	default:
		return ""
	}
}

// result assembles the ChainResult (the verdict + the loud wording);
// the typed error is returned by the failure path alongside it.
func (d *ChainDriver) result(runID string, verdict VerdictKind, reason string) *ChainResult {
	res := &ChainResult{
		RunID:         runID,
		ChainID:       d.cfg.ChainID,
		Harness:       d.cfg.Harness,
		ProcessModel:  d.flags.ProcessModel,
		Verdict:       verdict,
		Reason:        reason,
		DumpPath:      d.lastDumpPath,
		SegmentsTotal: d.SegmentsTotal(),
		Ledger:        d.ledger,
	}
	if verdict == VerdictPartialCarried {
		res.SegmentsDone = d.ledger.Count() / d.cfg.SegmentTurns
		if rem := d.ledger.Count() % d.cfg.SegmentTurns; rem != 0 {
			res.SegmentsDone++
		}
	} else {
		res.SegmentsDone = res.SegmentsTotal
	}
	if verdict == VerdictComplete {
		res.ReachedFinalTurn = true
		res.EndConditionMet = true
	}
	return res
}
