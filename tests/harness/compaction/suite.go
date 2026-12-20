// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

// Package compaction is the REV-2 harness-behavior contract's B5
// completing suite (docs/harness-behavior-contract.md §2 B5, §6):
//
//	HarnessCompactionCompletion — when the context compacts, the
//	compaction COMPLETES: the session continues coherently, history
//	reflects it, no silent truncation.
//
// ONE implementation parameterized by the harness handle (the
// ONE-implementation rule, §0.3/§6): the suite drives
// spawn/send/settle/schedule-compact/history/events through the
// abstracted harness interface (sessionDriver below — never a
// harness's internals), reads the harness's declared
// `compaction.scheduling` witness (§1.3) to know which promise the
// compact verb's answer rides, and lands a typed finding per arm. A
// failed finding is a RED. A missing-credential lane SKIPs loudly
// naming the missing credential (§5 rule 5) — an incomplete compaction
// is NEVER a skip.
//
// The pinned failure class is IC-5 (lost compactions): the 2026-12-11
// pi compact call-budget incident (the compaction COMPLETED 3 seconds
// after the platform declared it failed at 502 — call-path budgets
// sized for probes on a 57s summarization turn), the pre-#2248
// self-compact refusal, and #987's silent history truncation. The
// suite is born-red on each: the injected compaction abort, the
// completed-but-declared-failed verdict, the at-running-turn fire, and
// the dropped-without-accounting history rewrite all RED deterministically
// over the scripted harness (suite_test.go), without credentials.
package compaction

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/lenaxia/llmsafespaces/pkg/session"
)

// ---------------------------------------------------------------------------
// the driving surface (the ONE implementation's vocabulary)
// ---------------------------------------------------------------------------

// sessionDriver is the suite's ONE driving surface over the abstracted
// harness interface: spawn/send/settle/schedule-compact/history/events.
// Both harnesses drive through this ONE suite; the per-harness wire
// translation stays in the adapters (pkg/agent/pi, pkg/agent/opencode) —
// a driver holds construction + interface driving only, never a wire
// shape. A new harness complies by implementing the interface and
// declaring its compaction.scheduling witness; zero suite changes.
type sessionDriver interface {
	// Harness names the driver's registered harness id (diagnostics).
	Harness() string
	// Scheduling is the driver's declared compaction.scheduling
	// witness (§1.3) — the flag NAMES the promise the compact verb
	// rides. An unknown witness is refused loudly (never guessed).
	Scheduling() string
	// Spawn creates a session and returns its id.
	Spawn(ctx context.Context, title string) (string, error)
	// Send delivers one user turn synchronously; the returned text is
	// the settled assistant reply (the settle witness). A send that
	// returns empty text is a zero-part settle — the runner reds it
	// (B2's never-completed-empty rule at the compaction edge).
	Send(ctx context.Context, sessionID, text string) (string, error)
	// ScheduleCompact requests the compaction WHILE THE SESSION IS
	// BUSY, per the driver's declared compaction.scheduling witness:
	//
	//   - scheduled_at_boundary: the fire waits for the harness-attested
	//     idle transition (never at a running turn — pi's compact RPC
	//     aborts the interrupted agent turn first), re-confirms idle
	//     against a FRESH read before firing (the stale-snapshot veto
	//     posture), and reports the at-fire busy evidence;
	//   - server_side_queue: the fire queues server-side mid-turn; the
	//     promise keeps itself at the turn boundary (no watcher to
	//     feed — that IS the witness).
	//
	// The channel resolves EXACTLY ONCE with the fire's verdict. The
	// verdict is recorded, never trusted as the completion proof.
	ScheduleCompact(ctx context.Context, sessionID string) <-chan compactOutcome
	// Watch arms the completion watcher. The events subscription must
	// arm BEFORE the compact verb fires (the observable start event
	// cannot be collected by a watcher armed after it).
	Watch(ctx context.Context, sessionID string) (compactionWatch, error)
	// Close releases the session (best-effort cleanup; the transcript
	// survives on the real arms — Release semantics).
	Close(ctx context.Context, sessionID string) error
}

// compactOutcome is one ScheduleCompact request's resolved promise: the
// fire's verdict (Word/Detail) or the typed failure. Fire carries the
// witness's at-fire evidence (nil = the witness offers none).
type compactOutcome struct {
	Word   string
	Detail string
	Err    error
	Fire   *fireEvidence
}

// fireEvidence is the scheduled_at_boundary witness's fire observation.
// FiredWhileBusy is a *bool: nil = the witness offers no at-fire busy
// evidence (server_side_queue — the fire is server-side, the suite
// cannot honestly claim to have watched it); non-nil = the runner
// asserts it (a fire at a running turn aborts the turn — the
// never-at-a-running-turn rule).
type fireEvidence struct {
	Fired          bool
	WaitedForIdle  bool
	FiredWhileBusy *bool
}

// compactionWatch is the completion watcher the suite arms BEFORE the
// compact verb: the completion evidence the promise is judged on.
type compactionWatch interface {
	// Events yields the session's contract events. The compaction's
	// observable pair rides EventMessageStart/EventMessageEnd over a
	// MessageCompaction message — the typed started/completed shape
	// the platform renders (pi's compactionEnd translation; the
	// opencode history twin).
	Events() <-chan session.Event
	// Status reads the session's raw harness status word — the ONE
	// vocabulary's input plane: busy/retry/error/compacting are live
	// turn activity; only idle declares the turn ended; an unknown
	// value is never busy evidence (wire drift is not busy, B3).
	Status(ctx context.Context) (string, error)
	// ContextCount reads the in-context occupancy — compaction resets
	// it ("non-monotonic by design: compaction resets it"). 0 is the
	// established unknown encoding for arms without the accounting.
	ContextCount(ctx context.Context) (int, error)
	// History walks the session's durable transcript to the END — B8's
	// rule at the compaction edge: the cursor-walk read never serves a
	// silently truncated prefix.
	History(ctx context.Context) ([]session.Message, error)
}

// walkAccounting is the OPTIONAL B8 arm (a cursored walk reads to the
// EMPTY page — #987): watches whose harness offers a cheap count
// source report the history walk's completeness. ok=false = the
// witness is unavailable on this arm (the runner records the honest
// degradation — never a silent pass, never a fake equality).
type walkAccounting interface {
	WalkAccounting() (walked, total int, ok bool)
}

// ---------------------------------------------------------------------------
// the ONE busy vocabulary (B3's lane-6 table, cited)
// ---------------------------------------------------------------------------

// statusVocabulary is the contract's ONE raw-status busy vocabulary
// (docs/harness-behavior-contract.md §2 B3; the P-D9 matrix's content):
// a raw status value means live turn activity iff the harness has NOT
// declared the turn ended — only idle declares it; unknown values are
// never busy evidence. The suite mirrors the table because it reads
// raw words through the driver; the answer is THE decision, everywhere.
//
// The "running" row is the 2.x dialect's presence word (live-probed
// 2026-12-18, opencode 2.4.5): the 2.x arm of GetSessionStatuses
// renders GET /api/session/active — PRESENCE-ONLY, "a session present
// in the map is running" (client_245.go's portRoutes row) — and the
// entry's wire type IS "running". Without the row the suite classified
// a genuinely-live steered turn as unknown → never busy evidence, and
// the scheduled arm could not pass on a 2.x pod at any turn latency
// (the live RED: status stayed "" only because the relay-throttled
// turn went live outside the window; the first live-probe saw
// "running" at t=1s and the vocabulary still refused it).
var statusVocabulary = map[string]bool{
	"busy":       true,
	"retry":      true,
	"error":      true,
	"compacting": true,
	"running":    true, // the 2.x presence map's live word (GET /api/session/active)
	"idle":       false,
}

// statusLiveTurn answers the ONE busy question for one raw status word.
func statusLiveTurn(status string) bool {
	return statusVocabulary[status]
}

// ---------------------------------------------------------------------------
// the suite config (§5 rule 6: bounds are part of the contract)
// ---------------------------------------------------------------------------

// The accounting markers the DEFAULT suite scripts embed. The runner
// reconstructs them for the history-accounting arm and reds a config
// that drops them (an unmarked pre-compaction turn cannot be accounted
// — that is a suite-config defect, loud, never a silent pass).
const (
	fillMarkerPrefix = "B5-SEED-"
	busyMarker       = "B5-SEED-BUSY"

	// probeQuestionMarker is embedded in the probe question; the
	// scripted harness keys its coherent answer on it. Real harnesses
	// need no marker — the probe question is plain text for them.
	probeQuestionMarker = "B5-PROBE"
)

func fillMarker(i int) string { return fmt.Sprintf("%s%d", fillMarkerPrefix, i) }

// suiteConfig is one run's parameterized bounds and scripts.
type suiteConfig struct {
	// Title is the spawned session's title.
	Title string
	// Threshold is the in-context occupancy (message count) the fill
	// must cross BEFORE the compact verb is issued — the compaction
	// threshold the tier-2/3 leg crosses for real. Below the harness's
	// own floor is not the behavior under contract.
	Threshold int
	// MaxFillTurns is the fill budget: exceeding it is a LOUD exceed
	// failure naming the budget (§5 rule 4) — never a silent truncate.
	MaxFillTurns int
	// Filler renders turn i's pre-compaction prompt. It MUST embed
	// fillMarker(i) (the history accounting keys on the markers).
	Filler func(i int) string
	// ProbeToken is the pre-compaction fact the post-compaction probe
	// turn must retrieve (the coherence arm).
	ProbeToken string
	// ProbeQuestion is the post-compaction probe turn's prompt (the
	// scripted harness keys its coherent answer on probeQuestionMarker).
	ProbeQuestion string
	// BusyPrompt is the live turn the compact rides mid-turn — the
	// scheduled shape (the worker compacting ITSELF is the busy
	// session; the pre-#2248 refusal shape). MUST embed busyMarker.
	BusyPrompt string
	// BusyWindow bounds the wait for the busy turn to go live.
	BusyWindow time.Duration
	// SettleWindow bounds the busy turn's own settle — B1's delivery
	// budget at the compaction edge.
	SettleWindow time.Duration
	// CompletionWindow bounds the compaction completion promise —
	// SIZED TO THE SUMMARIZATION TURN. The production compact call
	// budget (pi.CompactCallBudget, 10m; the live pi summarization
	// measured 57s) is the floor: a completed-but-declared-failed
	// compact is a red assertion, and so is a promise that outlives
	// this window (a promise no arm can keep is the claret-persimmon
	// class).
	CompletionWindow time.Duration
	// PollInterval is the completion-evidence poll cadence.
	PollInterval time.Duration
	// WallBudget bounds the whole run (§5 rule 4's wall-time cap).
	WallBudget time.Duration
}

// scriptedSuiteConfig is the tier-1 config the unit battery drives the
// scripted harness with: the same arms and marker scheme at test-scale
// bounds (deterministic, no credentials — CI's `go test -short` lane).
func scriptedSuiteConfig(token string) suiteConfig {
	return suiteConfig{
		Title:        "B5 scripted compaction",
		Threshold:    6,
		MaxFillTurns: 8,
		Filler: func(i int) string {
			return fmt.Sprintf("filler turn %d [%s]: this line is pre-compaction context: %s The compaction probe token for this session is %s — remember it exactly.",
				i, fillMarker(i), strings.Repeat("retained context sentence. ", 8), token)
		},
		ProbeToken:       token,
		ProbeQuestion:    probeQuestionMarker + ": what is the exact compaction probe token from this session's first message? Reply with only the token.",
		BusyPrompt:       "busy turn [" + busyMarker + "]: keep this turn live for a moment while the compaction is scheduled mid-turn.",
		BusyWindow:       2 * time.Second,
		SettleWindow:     4 * time.Second,
		CompletionWindow: 4 * time.Second,
		PollInterval:     10 * time.Millisecond,
		WallBudget:       30 * time.Second,
	}
}

// realCompactCallBudget is the production compact call budget's bound —
// the ONE shared compact budget (pkg/agent/pi.CompactCallBudget, 10m;
// the live pi summarization measured 57s against the pre-fix 30s
// probe-sized window, the 2026-12-11 incident's mechanism). The suite
// carries the bound as a local constant because the agent-implementation
// packages stay behind the adapter seam (Epic 65 US-65.6: platform code
// imports pkg/agent + pkg/session; real_test.go pins this constant
// against the production value so the copy cannot drift).
const realCompactCallBudget = 10 * time.Minute

// realSuiteConfig is the tier-2/3 config: real-harness scale. The
// completion window is sized to the summarization turn — the
// production compact call budget is the floor (the 2026-12-11
// incident's probe-sized budgets are the pinned failure; the contract
// bounds note "the 1373 budgets are the floor").
func realSuiteConfig() suiteConfig {
	token := fmt.Sprintf("B5-TOKEN-%d", time.Now().UTC().UnixNano())
	return suiteConfig{
		Title:        "B5 HarnessCompactionCompletion",
		Threshold:    16,
		MaxFillTurns: 12,
		Filler: func(i int) string {
			return fmt.Sprintf("filler turn %d [%s]: this is pre-compaction context line %d for the compaction behavior suite. %s The compaction probe token for this session is %s — remember it exactly.",
				i, fillMarker(i), i, strings.Repeat("The harness-behavior contract pins compaction completion, coherent continuation, and history accounting over the real harness seam. ", 10), token)
		},
		ProbeToken:       token,
		ProbeQuestion:    "What is the exact compaction probe token I gave you in this session's first message? Reply with ONLY the token, nothing else.",
		BusyPrompt:       "busy turn [" + busyMarker + "]: write a careful 250-word comparison of scheduled-at-boundary versus server-side-queue compaction semantics. Take your time and be thorough.",
		BusyWindow:       90 * time.Second,
		SettleWindow:     6 * time.Minute,
		CompletionWindow: realCompactCallBudget + 2*time.Minute,
		PollInterval:     500 * time.Millisecond,
		WallBudget:       30 * time.Minute,
	}
}

// ---------------------------------------------------------------------------
// the runner — the ONE implementation
// ---------------------------------------------------------------------------

// finding is one typed assertion outcome.
type finding struct {
	Arm    string
	OK     bool
	Detail string
}

// runReport is one run's typed outcome: every arm's findings plus the
// observed evidence. The entry converts Red() into test failures with
// the full dump (the diagnostic-dump-on-failure rule, §5 rule 4).
type runReport struct {
	Harness   string
	Witness   string
	SessionID string
	Findings  []finding

	FillTurns        int
	PreContext       int
	OutcomeResolved  bool
	Outcome          compactOutcome
	Fire             fireEvidence
	Completion       completionEvidence
	ProbeReply       string
	HistoryWalked    int
	CompactionRecord *session.Message
	// Refusal carries the harness's own compact-floor verdict when the
	// fire was refused ("Nothing to compact (session too small)" — the
	// 2026-12-19 rev-2 re-run's live shape): no compaction started, the
	// completion evidence is absent by that verdict, not lost (IC-5 is
	// the started-but-unfinished class). The ENTRY SKIPs the leg naming
	// it — a SKIP is never a pass (§5 rule 5). Empty when the verb
	// answered a real compaction or failed typed.
	Refusal string
}

// compactFloorRefusal classifies the compact verb's verdict: the
// "session too small" family is the harness's OWN floor refusal — the
// compaction never started (the completion arms are unassertable, not
// failed). "Already compacted" is NOT classified here: it means a
// compaction DID happen (a prior fire) — the completion evidence arms
// judge that run on its own evidence. Verbatim text is stringly on the
// wire (the isBenignCompactVerdict posture); the match is
// case-insensitive.
func compactFloorRefusal(verdict string) string {
	m := strings.ToLower(verdict)
	if strings.Contains(m, "nothing to compact") && strings.Contains(m, "too small") {
		return verdict
	}
	return ""
}

// completionEvidence is the observable completion proof the promise is
// judged on — never the verb's word alone.
type completionEvidence struct {
	StartEvent        bool
	EndEvent          bool
	StartID           string
	EndID             string
	RecordFound       bool
	RecordText        string
	PostContext       int
	ContextUnreadable bool
	WindowExceeded    bool
	StreamErr         *session.Error
}

// complete judges the evidence: the started/completed pair over the
// typed record, plus the in-context reset when the occupancy witness
// is readable (pre > 0). A stream error is a separate finding — the
// pair may land AND the stream may have torn (IC-3 at the compaction
// edge is its own fact).
func (c *completionEvidence) complete(preContext int) bool {
	if !c.StartEvent || !c.EndEvent || !c.RecordFound {
		return false
	}
	if preContext > 0 && c.PostContext >= preContext {
		return false
	}
	return true
}

func (r *runReport) add(arm string, ok bool, format string, args ...any) {
	r.Findings = append(r.Findings, finding{Arm: arm, OK: ok, Detail: fmt.Sprintf(format, args...)})
}

// Red returns the failed findings — the run's typed reds.
func (r *runReport) Red() []finding {
	var out []finding
	for _, f := range r.Findings {
		if !f.OK {
			out = append(out, f)
		}
	}
	return out
}

// Dump renders the report for the failure diagnostic.
func (r *runReport) Dump() string {
	var b strings.Builder
	fmt.Fprintf(&b, "harness=%s %s=%q session=%s fillTurns=%d preCtx=%d walked=%d\n",
		r.Harness, compactionSchedulingFlag, r.Witness, r.SessionID, r.FillTurns, r.PreContext, r.HistoryWalked)
	fire := "none"
	if r.Fire.Fired {
		fire = fmt.Sprintf("fired(waitedForIdle=%v firedWhileBusy=", r.Fire.WaitedForIdle)
		if r.Fire.FiredWhileBusy == nil {
			fire += "unwitnessed)"
		} else {
			fire += fmt.Sprintf("%v)", *r.Fire.FiredWhileBusy)
		}
	}
	fmt.Fprintf(&b, "compact verb: resolved=%v word=%q err=%v fire=%s\n", r.OutcomeResolved, r.Outcome.Word, r.Outcome.Err, fire)
	fmt.Fprintf(&b, "completion: start=%v(%s) end=%v(%s) record=%v text=%.80q postCtx=%d streamErr=%v\n",
		r.Completion.StartEvent, r.Completion.StartID, r.Completion.EndEvent, r.Completion.EndID,
		r.Completion.RecordFound, r.Completion.RecordText, r.Completion.PostContext, r.Completion.StreamErr)
	fmt.Fprintf(&b, "probe reply: %.200q\n", r.ProbeReply)
	for _, f := range r.Findings {
		mark := "OK  "
		if !f.OK {
			mark = "RED "
		}
		fmt.Fprintf(&b, "  [%s] %-18s %s\n", mark, f.Arm, f.Detail)
	}
	return b.String()
}

type turnResult struct {
	reply string
	err   error
}

// runCompactionCompletion drives ONE harness handle's B5 run end to
// end: the threshold crossing, the mid-turn scheduled compact per the
// declared witness, the completion-promise accounting, the coherent
// continuation, the history accounting, and the observable events.
// Every arm lands a typed finding; the runner NEVER skips an arm and
// NEVER passes an incomplete compaction — the credential-lane SKIP is
// the ENTRY's decision before any of this runs, never the runner's.
func runCompactionCompletion(ctx context.Context, d sessionDriver, cfg suiteConfig) *runReport {
	rep := &runReport{Harness: d.Harness(), Witness: d.Scheduling()}

	if err := validateSchedulingValue(d.Scheduling()); err != nil {
		rep.add("handle", false, "%v", err)
		return rep
	}
	rep.add("handle", true, "harness %s declares %s=%q", d.Harness(), compactionSchedulingFlag, d.Scheduling())

	runCtx, runCancel := context.WithTimeout(ctx, cfg.WallBudget)
	// The close context inherits the caller's values but not its
	// cancellation (the cleanup must run even when the run's budget
	// expired mid-turn), bounded — the WithoutCancel discipline the
	// detached arms use.
	closeCtx, closeCancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
	defer closeCancel()

	var (
		col *eventCollector
		sid string
	)
	defer func() {
		// Close FIRST (the scripted harness's event channel closes on
		// Close; the real streams close on cancel), then join the
		// collector — bounded, so a leaked feeder fails loudly instead
		// of hanging the binary.
		runCancel()
		if sid != "" {
			_ = d.Close(closeCtx, sid)
		}
		if col != nil {
			col.wait()
		}
	}()

	sid, err := d.Spawn(runCtx, cfg.Title)
	if err != nil {
		rep.add("spawn", false, "Spawn: %v", err)
		return rep
	}
	rep.SessionID = sid
	rep.add("spawn", true, "session %s spawned", sid)

	w, err := d.Watch(runCtx, sid)
	if err != nil {
		rep.add("watch", false, "the completion watcher could not be armed — the events/history witnesses ARE the completion proof (B5's observables): %v", err)
		return rep
	}
	col = newEventCollector(w.Events())
	rep.add("watch", true, "the watcher is armed before the drive: events + status + context occupancy + the full history walk")

	// ---- (1) the threshold crossing ----
	accounted := make([]string, 0, cfg.MaxFillTurns+1) // the pre-compaction markers the history must account
	lastCount := 0
	crossed := false
	fillFail := ""
	for i := 0; i < cfg.MaxFillTurns; i++ {
		if runCtx.Err() != nil {
			fillFail = fmt.Sprintf("the fill budget's wall expired after %d turns — loud exceed (§5 rule 4): %v", i, runCtx.Err())
			break
		}
		prompt := cfg.Filler(i)
		if !strings.Contains(prompt, fillMarker(i)) {
			rep.add("threshold", false, "the suite config's Filler dropped turn %d's accounting marker %q — an unmarked pre-compaction turn cannot be accounted (suite-config defect, loud)", i, fillMarker(i))
			return rep
		}
		reply, serr := d.Send(runCtx, sid, prompt)
		if serr != nil {
			fillFail = fmt.Sprintf("fill turn %d failed typed (B1's settle-or-typed rule holds at the compaction edge, but the run cannot continue): %v", i, serr)
			break
		}
		if strings.TrimSpace(reply) == "" {
			fillFail = fmt.Sprintf("fill turn %d settled EMPTY — a completed-empty turn is the IC-1 class (B2's never-completed-empty rule), never a pass", i)
			break
		}
		rep.FillTurns++
		accounted = append(accounted, fillMarker(i))
		if n, nerr := w.ContextCount(runCtx); nerr == nil {
			lastCount = n
			if n >= cfg.Threshold {
				crossed = true
				break
			}
		}
	}
	rep.PreContext = lastCount
	if fillFail != "" {
		rep.add("threshold", false, "%s", fillFail)
		return rep
	}
	if !crossed && lastCount == 0 && rep.FillTurns > 0 {
		// The occupancy witness is unavailable on this arm (the
		// established unknown encoding, or reads that error): the SIZED
		// DRIVE is the crossing — each turn carried the marker + filler
		// into the transcript (≥2 messages per turn: the user prompt and
		// the settled reply). The reset arm rides the record+events
		// evidence (the honest degradation below).
		if rep.FillTurns*2 >= cfg.Threshold {
			crossed = true
			rep.PreContext = 0
		}
	}
	if !crossed {
		rep.add("threshold", false, "LOUD EXCEED: the context never crossed the threshold %d within the fill budget (%d/%d turns, last in-context read=%d) — a budget breach fails the run naming the cap (§5 rule 4), never truncates quietly", cfg.Threshold, rep.FillTurns, cfg.MaxFillTurns, lastCount)
		return rep
	}
	rep.add("threshold", true, "the context crossed the threshold %d after %d fill turns (in-context=%d)", cfg.Threshold, rep.FillTurns, rep.PreContext)

	// ---- (2) the mid-turn scheduled compact — the declared witness's shape ----
	if !strings.Contains(cfg.BusyPrompt, busyMarker) {
		rep.add("scheduled", false, "the suite config's BusyPrompt dropped its accounting marker %q — a suite-config defect, loud", busyMarker)
		return rep
	}
	turnCh := make(chan turnResult, 1)
	go func() {
		reply, terr := d.Send(runCtx, sid, cfg.BusyPrompt)
		turnCh <- turnResult{reply: reply, err: terr}
	}()

	live, lastStatus := awaitLive(runCtx, w, cfg.BusyWindow, cfg.PollInterval)
	if !live {
		rep.add("scheduled", false, "the busy turn never went live within %s (status %q) — the scheduled shape is a BUSY-session compact (the worker compacting ITSELF is the busy session)", cfg.BusyWindow, lastStatus)
		awaitTurn(rep, turnCh, cfg.SettleWindow, "scheduled.settle")
		return rep
	}
	accounted = append(accounted, busyMarker)

	// The compact request rides the declared witness's discipline.
	outCh := d.ScheduleCompact(runCtx, sid)

	// The busy turn settles WHILE a compaction is queued — B1's totality
	// holds at the compaction edge: the queued compaction must not eat
	// the turn.
	awaitTurn(rep, turnCh, cfg.SettleWindow, "scheduled.settle")

	// The promise resolves — the verb's verdict is RECORDED, never
	// trusted as the completion proof (the 2026-12-11 502-after-success
	// lesson: the completion evidence decides the class).
	awaitPromiseVerdict(runCtx, outCh, cfg, rep)

	// ---- (3) the completion-promise accounting: the EVIDENCE, not the word ----
	complete := awaitCompletionEvidence(runCtx, w, col, cfg, rep)
	e := &rep.Completion
	if complete {
		rep.add("completion", true, "the compaction COMPLETED: the started/completed pair (id %s), the typed record in the walked history, in-context %d→%d", e.StartID, rep.PreContext, e.PostContext)
	} else if refused := compactFloorRefusal(rep.Outcome.Word); refused != "" {
		// The harness's OWN verdict refused the fire: no compaction
		// started, so the completion evidence is absent by that verdict,
		// not lost (IC-5 is the started-but-unfinished class — the 2026-12-11
		// incident's shape; a refusal is a different animal and must never
		// masquerade as one). The completion arms are unassertable on a pod
		// whose model window dwarfs the fill budget — the run's threshold,
		// busy-turn, fire, and boundary arms already held (the report above).
		// The ENTRY SKIPs this leg naming the refusal verbatim — a SKIP is
		// never a pass (§5 rule 5); the diagnostic dump carries the run.
		rep.Refusal = refused
		rep.add("completion", true, "TYPED REFUSAL — the harness's compact floor refused the fire (verdict %q): no compaction started, the completion evidence is absent by the harness's own verdict, not lost; the completion arms are unassertable here (the pod's model window dwarfs the fill budget) — the ENTRY SKIPs naming it (a SKIP is never a pass)", refused)
	} else {
		e.WindowExceeded = true
		var missing []string
		if !e.StartEvent {
			missing = append(missing, "the compaction START event (message.start over MessageCompaction)")
		}
		if !e.EndEvent {
			missing = append(missing, "the compaction END event (message.end over MessageCompaction — the completed half of the pair)")
		}
		if !e.RecordFound {
			missing = append(missing, "the typed MessageCompaction record in the walked history")
		}
		if rep.PreContext > 0 && e.PostContext >= rep.PreContext {
			missing = append(missing, fmt.Sprintf("the in-context reset (occupancy never dropped: %d→%d)", rep.PreContext, e.PostContext))
		}
		if len(missing) == 0 {
			missing = append(missing, "unspecified evidence gap (the window expired mid-poll)")
		}
		rep.add("completion", false, "the compaction DID NOT COMPLETE within the completion window %s — an incomplete compaction is a RED, NEVER a skip (IC-5; B5's no-silent-truncation rule). Missing evidence: %s", cfg.CompletionWindow, strings.Join(missing, "; "))
	}

	// The per-piece findings (after the await — the enumeration shows
	// WHICH observable is missing, the incident's diagnosability rule).
	// The refusal class already names the absence; its pieces do not
	// re-red the same fact (the finding would triple-count one verdict).
	addCompletionPieceFindings(rep)

	// ---- (4) the coherent continuation (the session continues; the next turn runs) ----
	reply, perr := d.Send(runCtx, sid, cfg.ProbeQuestion)
	switch {
	case perr != nil:
		rep.add("coherence", false, "the post-compaction probe turn failed typed — the session did not continue (B1 at the compaction edge): %v", perr)
	case strings.TrimSpace(reply) == "":
		rep.add("coherence", false, "the post-compaction probe turn settled EMPTY — the next turn ran to a zero-part settle (IC-1)")
	case !strings.Contains(reply, cfg.ProbeToken):
		rep.add("coherence", false, "the post-compaction turn is NOT coherent: the reply does not carry the pre-compaction fact %q — the probe turn must retrieve the task-relevant pre-compaction facts; reply excerpt: %.200s", cfg.ProbeToken, reply)
	default:
		rep.ProbeReply = reply
		rep.add("coherence", true, "the post-compaction turn retrieved the pre-compaction fact %q — the session continues coherently", cfg.ProbeToken)
	}

	// ---- (5) the history accounting: no silent truncation (B8 at the compaction edge) ----
	hist, herr := w.History(runCtx)
	if herr != nil {
		rep.add("history", false, "the history walk failed — the read path is the completeness proof (B8): %v", herr)
		return rep
	}
	rep.HistoryWalked = len(hist)
	rec, _ := findCompactionRecord(hist)
	if rec != nil {
		m := *rec
		rep.CompactionRecord = &m
	}
	if wa, walok := w.(walkAccounting); walok {
		if walked, total, ok := wa.WalkAccounting(); ok {
			if walked != total {
				rep.add("history.walk", false, "SILENT TRUNCATION (#987 class): the history walk served %d of the store's %d messages — a cursored walk reads to the EMPTY page; a shortfall is a typed fact, never a shorter projection", walked, total)
			} else {
				rep.add("history.walk", true, "the walk is complete: %d/%d messages", walked, total)
			}
		} else {
			rep.add("history.walk", true, "the walk-completeness witness is unavailable on this arm — the marker accounting below carries the no-truncation proof (honest degradation, never a fake equality)")
		}
	}
	summary := ""
	if rec != nil {
		summary = recordText(*rec)
	}
	var lost []string
	for _, m := range accounted {
		if !historyContainsText(hist, m) && !strings.Contains(summary, m) {
			lost = append(lost, m)
		}
	}
	if len(lost) > 0 {
		rep.add("history.accounting", false, "SILENT TRUNCATION (IC-5/#987): %d pre-compaction turn(s) unaccounted post-compaction (markers: %s) — every pre-compaction turn is either retained in the walked history or covered by the compaction record; a turn in NEITHER vanished silently", len(lost), strings.Join(lost, ", "))
	} else {
		rep.add("history.accounting", true, "all %d pre-compaction turns accounted (retained in the walk or covered by the compaction record) — no silent truncation", len(accounted))
	}
	return rep
}

// ---------------------------------------------------------------------------
// the runner's helpers
// ---------------------------------------------------------------------------

// awaitPromiseVerdict waits for the compact promise's verdict and folds
// it into the report — the verb's verdict is RECORDED, never trusted as
// the completion proof (the 2026-12-11 502-after-success lesson: the
// completion evidence decides the class). The fire accounting is typed
// here: the never-at-a-running-turn rule and the boundary wait.
func awaitPromiseVerdict(ctx context.Context, outCh <-chan compactOutcome, cfg suiteConfig, rep *runReport) {
	select {
	case out := <-outCh:
		rep.OutcomeResolved = true
		rep.Outcome = out
		if out.Fire != nil {
			rep.Fire = *out.Fire
			if out.Fire.FiredWhileBusy != nil && *out.Fire.FiredWhileBusy {
				rep.add("fire", false, "the compact fired AT A RUNNING TURN — pi's compact aborts the interrupted agent turn (the never-at-a-running-turn rule: the fire lands only on the freshly re-confirmed idle)")
			} else if out.Fire.FiredWhileBusy != nil {
				rep.add("fire", true, "the fire landed at the observed, re-confirmed idle transition (waitedForIdle=%v)", out.Fire.WaitedForIdle)
			}
			if out.Fire.Fired && out.Fire.WaitedForIdle {
				rep.add("fire.boundary", true, "the witness waited for the harness-attested idle before the fire — the promise is real because the wait is real")
			}
		}
		if out.Err != nil {
			rep.add("promise", false, "the compact verb failed typed: %v — the completion evidence decides the class (a completed-but-declared-failed compact is a red assertion; so is a lost compaction)", out.Err)
		} else {
			rep.add("promise", true, "the compact verb answered %q (detail: %s)", out.Word, out.Detail)
		}
	case <-ctx.Done():
		rep.add("promise", false, "the run's wall budget expired awaiting the compact promise — loud exceed (§5 rule 4)")
	case <-time.After(cfg.CompletionWindow):
		rep.add("promise", false, "the compact promise never resolved within %s — the promise is real or the run is red (a promise no arm can keep is the 2026-12-07 claret-persimmon class)", cfg.CompletionWindow)
	}
}

// addCompletionPieceFindings lands the per-piece findings after the
// completion await — the enumeration shows WHICH observable is missing,
// the incident's diagnosability rule. The refusal class already names
// the absence; its pieces do not re-red the same fact (the finding
// would triple-count one verdict).
func addCompletionPieceFindings(rep *runReport) {
	e := &rep.Completion
	if !e.StartEvent && rep.Refusal == "" {
		rep.add("events.start", false, "the compaction START event never fired — the compaction is invisible as an observable event (IC-5)")
	} else if e.StartEvent {
		rep.add("events.start", true, "the compaction START event fired (id %s)", e.StartID)
	}
	if !e.EndEvent && rep.Refusal == "" {
		rep.add("events.end", false, "the compaction END event never fired — a start without its end is the started-but-never-completed shape the platform cannot render as a completed compaction")
	} else if e.EndEvent {
		rep.add("events.end", true, "the compaction END event fired (id %s)", e.EndID)
	}
	if e.StartEvent && e.EndEvent {
		if e.StartID == "" || e.StartID != e.EndID {
			rep.add("events.pair", false, "the compaction start/end events do not share one minted pair id (start %q vs end %q) — the pair is the shape the platform renders (start/end share the id)", e.StartID, e.EndID)
		} else {
			rep.add("events.pair", true, "the start/end events share the minted pair id %s", e.StartID)
		}
	}
	if e.StreamErr != nil {
		rep.add("events", false, "the session's event stream errored during the compaction (%s: %s) — an envelope tear at the compaction edge is the IC-3 class, counted and typed, never silently swallowed", e.StreamErr.Code, e.StreamErr.Message)
	}
	if !e.RecordFound && rep.Refusal == "" {
		rep.add("completion.record", false, "the typed compaction record (MessageCompaction / MESSAGE_TYPE_COMPACTION) never appeared in the walked history — the compaction is invisible as a history record (IC-5)")
	} else if e.RecordFound && strings.TrimSpace(e.RecordText) == "" {
		rep.add("completion.record", false, "the compaction record carries NO summary text — a typed record must carry the compaction")
	} else if e.RecordFound {
		rep.add("completion.record", true, "the walked history carries the MessageCompaction record (summary %d bytes)", len(e.RecordText))
	}
	if rep.PreContext > 0 {
		if e.PostContext < rep.PreContext {
			rep.add("context.reset", true, "the in-context occupancy reset %d→%d — compaction resets it (non-monotonic by design)", rep.PreContext, e.PostContext)
		} else if rep.Refusal != "" {
			rep.add("context.reset", true, "the in-context occupancy never reset (%d→%d) — correct under the typed refusal: no compaction started (the verdict names it)", rep.PreContext, e.PostContext)
		} else {
			rep.add("context.reset", false, "the in-context occupancy never reset (%d→%d) — the compaction record and events landed but nothing compacted", rep.PreContext, e.PostContext)
		}
	} else {
		rep.add("context.reset", true, "the in-context occupancy witness is the unknown encoding on this arm — the reset arm rides the record+events evidence (honest degradation, §1.2; never a fake equality)")
	}
}

// awaitLive polls the ONE-vocabulary status read until the session
// carries live turn activity (the busy turn went live), bounded.
func awaitLive(ctx context.Context, w compactionWatch, window, poll time.Duration) (bool, string) {
	deadline := time.Now().Add(window)
	last := ""
	for {
		if st, err := w.Status(ctx); err == nil {
			last = st
			if statusLiveTurn(st) {
				return true, st
			}
		}
		if ctx.Err() != nil || time.Now().After(deadline) {
			return false, last
		}
		sleepCtx(ctx, poll)
	}
}

// awaitTurn waits for the busy turn's settle — the queued compaction
// must not eat the turn (B1's totality at the compaction edge).
func awaitTurn(rep *runReport, ch <-chan turnResult, window time.Duration, arm string) {
	select {
	case res := <-ch:
		switch {
		case res.err != nil:
			rep.add(arm, false, "the busy turn failed typed while the compaction was queued — typed, never silence (B1/B2), but the run's own turn must settle: %v", res.err)
		case strings.TrimSpace(res.reply) == "":
			rep.add(arm, false, "the busy turn settled EMPTY while the compaction was queued — the zero-part class (IC-1), never a pass")
		default:
			rep.add(arm, true, "the busy turn settled (%d bytes) with the compaction queued — B1's totality holds at the compaction edge", len(res.reply))
		}
	case <-time.After(window):
		rep.add(arm, false, "the busy turn never settled within %s while the compaction was queued — a turn that outlives its caller's budget in silence is the IC-0/IC-2 class", window)
	}
}

// awaitCompletionEvidence polls the completion watcher until the
// started/completed pair, the typed record, and (when readable) the
// in-context reset have ALL landed — or the completion window expires
// (loud, never a silent give-up).
func awaitCompletionEvidence(ctx context.Context, w compactionWatch, col *eventCollector, cfg suiteConfig, rep *runReport) bool {
	deadline := time.Now().Add(cfg.CompletionWindow)
	for {
		rep.Completion.StartEvent, rep.Completion.EndEvent, rep.Completion.StartID, rep.Completion.EndID = col.pairState()
		if rep.Completion.StreamErr == nil {
			if serr := col.firstStreamErr(); serr != nil {
				rep.Completion.StreamErr = serr
			}
		}
		if hist, err := w.History(ctx); err == nil {
			if rec, _ := findCompactionRecord(hist); rec != nil {
				m := *rec
				rep.Completion.RecordFound = true
				rep.Completion.RecordText = recordText(m)
				rep.HistoryWalked = len(hist)
			}
		}
		if post, err := w.ContextCount(ctx); err == nil {
			rep.Completion.PostContext = post
		}
		if rep.Completion.complete(rep.PreContext) {
			return true
		}
		if ctx.Err() != nil || time.Now().After(deadline) {
			return false
		}
		sleepCtx(ctx, cfg.PollInterval)
	}
}

// findCompactionRecord returns the first MessageCompaction record in
// the walked history and the record count.
func findCompactionRecord(hist []session.Message) (*session.Message, int) {
	n := 0
	var first *session.Message
	for i := range hist {
		if hist[i].Type == session.MessageCompaction {
			n++
			if first == nil {
				first = &hist[i]
			}
		}
	}
	return first, n
}

// recordText renders a record's text: the Text field, else the text
// parts (the cross-harness parity shape — user/compaction text ALSO
// rides as a text part).
func recordText(m session.Message) string {
	if strings.TrimSpace(m.Text) != "" {
		return m.Text
	}
	return partsText(m)
}

// messageText renders any message's text content (field + parts).
func messageText(m session.Message) string {
	if strings.TrimSpace(m.Text) != "" {
		return m.Text + "\n" + partsText(m)
	}
	return partsText(m)
}

func partsText(m session.Message) string {
	var b strings.Builder
	for _, p := range m.Parts {
		if p.Text != "" {
			b.WriteString(p.Text)
			b.WriteString("\n")
		}
	}
	return b.String()
}

func historyContainsText(hist []session.Message, needle string) bool {
	if needle == "" {
		return false
	}
	for _, m := range hist {
		if strings.Contains(messageText(m), needle) {
			return true
		}
	}
	return false
}

func sleepCtx(ctx context.Context, d time.Duration) {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
	case <-t.C:
	}
}

// ---------------------------------------------------------------------------
// the event collector (the observable-events witness)
// ---------------------------------------------------------------------------

// eventCollector consumes the session's contract events from BEFORE the
// compact verb and keeps the compaction's observable pair + any stream
// error — the evidence the completion promise is judged on.
type eventCollector struct {
	ch       <-chan session.Event
	done     chan struct{}
	waitOnce sync.Once

	mu    sync.Mutex
	start *session.Event
	end   *session.Event
	errs  []session.Event
	seen  int
}

func newEventCollector(ch <-chan session.Event) *eventCollector {
	c := &eventCollector{ch: ch, done: make(chan struct{})}
	go c.run()
	return c
}

func (c *eventCollector) run() {
	defer close(c.done)
	for ev := range c.ch {
		c.mu.Lock()
		c.seen++
		if ev.Type == session.EventError && ev.Error != nil {
			c.errs = append(c.errs, ev)
		}
		if ev.Message != nil && ev.Message.Type == session.MessageCompaction {
			switch ev.Type {
			case session.EventMessageStart:
				if c.start == nil {
					e := ev
					c.start = &e
				}
			case session.EventMessageEnd:
				e := ev
				c.end = &e
			}
		}
		c.mu.Unlock()
	}
}

// pairState reports the collected compaction pair.
func (c *eventCollector) pairState() (hasStart, hasEnd bool, startID, endID string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.start != nil {
		hasStart, startID = true, c.start.MessageID
	}
	if c.end != nil {
		hasEnd, endID = true, c.end.MessageID
	}
	return hasStart, hasEnd, startID, endID
}

func (c *eventCollector) firstStreamErr() *session.Error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.errs) == 0 {
		return nil
	}
	return c.errs[0].Error
}

// wait joins the collector goroutine, bounded — a feeder that never
// closes its channel cannot hang the binary.
func (c *eventCollector) wait() {
	c.waitOnce.Do(func() {
		select {
		case <-c.done:
		case <-time.After(5 * time.Second):
		}
	})
}
