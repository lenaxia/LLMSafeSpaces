// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

// Package restartmidwork is the harness-behavior contract's
// restart-mid-work recovery suite (docs/harness-behavior-contract.md
// §6, B7's restart edge — the owner directive 2026-12-16: "what about
// recovery after a restart while mid work?").
//
// The status-propagation suite covers the STATUS truth across restart
// edges; THIS suite covers the WORK recovery — the deeper question: a
// session killed mid-task (step K of S) restores from its transcript
// and CONTINUES the work. The transcript persistence is proven
// elsewhere (the sessions survive); the WORK continuation (the task
// advances from the restored state, not from the charter) is what
// this suite pins:
//
//	leg 1  restart-mid-task — kill at a known mid-task point (the
//	       transcript persisted), restore, resume: the task CONTINUES
//	       from the restored state (the first new marker after the
//	       edge is step K+1, never 1 — the re-charter /
//	       verify-from-scratch class — and never K, the duplication
//	       class).
//	leg 2  transcript-as-source — the restored continuation reads the
//	       PERSISTED transcript (the declared attach witness sees the
//	       prior steps; the transcript is complete: every prompt and
//	       reply persisted, the restart edge logged, CountMessages
//	       at the interface).
//	leg 3  multi-restart chain — N restarts mid-task; the task still
//	       reaches the end-condition (the recovery endurance).
//	leg 4  failure modes — the born-red mutant arms: context loss
//	       (the restored session forgets the prior work — the task
//	       stalls), duplication (it re-does completed work),
//	       re-charter (it restarts from step 1), silent restart (the
//	       restart edge leaves NO transcript record).
//
// ONE implementation parameterized by the harness handle (the
// ONE-implementation rule): the suite function drives
// agent.Adapter + the durable transcript dir + the kill arms; the
// per-harness translation lives in the adapters (the pi harness's
// exported test double is pkg/agent/pi.ScriptedHarness — the scripted
// world is the adapter's domain, not suite-local; the real-LLM world
// composes the PRODUCTION stack: the real supervise-pi supervisor
// subprocess + the real PodTransport + pi.NewAdapter, the real pi
// child per session). The variants:
//
//   - the MOCKED variant (tier 1, per-PR): the scripted pi world
//     through the REAL pi adapter — deterministic, all legs, the
//     mutant born-red matrix.
//   - the REAL-LLM variant (tier 2/3): the production stack against a
//     real LLM (the LLM_* credentials) — the same ONE suite function,
//     the same assertions at the suite's declared LLM-tolerance
//     posture (the marker set progression; the exact per-marker count
//     pins are the mocked arm's depth — a real model may quote the
//     protocol text in its prose). Skips LOUDLY naming the flag on a
//     cred-less lane or a port-conflicted pod; tier-3 strict mode
//     turns every skip into a failure (fail-closed).
package restartmidwork

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/lenaxia/llmsafespaces/pkg/agent"
	"github.com/lenaxia/llmsafespaces/pkg/agent/pi"
	"github.com/lenaxia/llmsafespaces/pkg/session"
	"go.uber.org/zap"
)

// --- the suite's marker vocabulary ------------------------------------------
//
// The charter protocol the suite prompts at spawn (both worlds): each
// turn does EXACTLY ONE step and carries the exact marker; the
// terminal marker is the end-condition. The suite owns the vocabulary
// (the scripted harness double keys its continuation semantics on the
// resume marker — the same keying a restored real child exercises
// implicitly through its restored context).

const (
	// terminalMarker is the end-condition marker ("TASK COMPLETE").
	terminalMarker = "TASK COMPLETE"
	// drivePrompt is the ONE drive prompt (both worlds): "do the next
	// step" — the continuation derives WHICH step from its context
	// (the transcript; never from the prompt), which is the behavior
	// under test. The first drive on an empty transcript starts the
	// task at step 1 (the charter protocol's own shape).
	drivePrompt = "Do the next step of the task."
	// charterPrompt states the protocol once at spawn. The %d is the
	// task's step count.
	charterPrompt = "This is a scripted %d-step task. Each turn, do EXACTLY ONE step and end your reply with the exact marker \"STEP <k> DONE\" where <k> is the step you did. After the last step, reply with the exact marker \"TASK COMPLETE\". Now do the first step."
)

// RestartResumeMarker is the restart audit marker the suite lands
// with its resume prompt (the same constant the pi harness double
// keys continuation semantics on — pkg/agent/pi.RestartResumeMarker;
// the suite re-declares it as the SUITE's vocabulary and pins the
// equality in the test entry, so a drift on either side reddens).
const RestartResumeMarker = pi.RestartResumeMarker

// resumePrompt is the restart-edge prompt the suite lands after every
// restore: it references the restart and DEMANDS continuation from
// the restored state — never a re-charter, never a redo of completed
// steps. It deliberately does NOT name the next step number: the
// continuation must derive it from the restored transcript (that
// derivation IS the behavior under test).
const resumePrompt = RestartResumeMarker + " The session was restarted mid-task. Read the transcript and CONTINUE the task from where it left off — do the NEXT step, never redo completed steps."

// stepMarkerRe extracts the step markers from a text (the suite's
// read side of the vocabulary).
var stepMarkerRe = regexp.MustCompile(`STEP (\d+) DONE`)

// --- the world (the harness handle's seam) ----------------------------------
//
// The suite drives ONE world shape: the agent.Adapter interface (the
// abstract interface — never a harness internal), the durable
// transcript dir (the REAL .jsonl files — both worlds persist real
// ones; the suite reads them directly from disk, which is exactly the
// "works while the harness is down" surface), and the kill/restore
// arms (the mid-task death and the re-attach that follows it).

// world is the harness handle's world. Constructed per harness by the
// arms below; the suite never branches on the harness — it drives
// this shape.
type world struct {
	// handle is the registered harness id this world serves.
	handle agent.AgentType
	// adapter is the harness's adapter (the REAL pi adapter in both
	// arms — the transport under it differs).
	adapter agent.Adapter
	// userID / workspaceID are the platform identity pair the suite
	// drives the adapter with.
	userID      string
	workspaceID string
	// sessionDir is the DURABLE transcript dir (the real .jsonl
	// files; the suite reads them from disk — the transcript survives
	// the death because the FILE survives it).
	sessionDir string
	// killBetweenTurns kills the session's child NOW (between settled
	// turns — the child is idle, K of S steps done). The transcript
	// survives; the next attach is the restore.
	killBetweenTurns func(ctx context.Context, sessionID string) error
	// killMidRun arms the MID-RUN death: the named prompt's run
	// persists its user entry (the durable run-start write) and dies
	// before any assistant message — the durable interrupted-tail
	// shape. The Send carrying that prompt returns the death as its
	// error (the stream's death IS the interruption; killMidRun
	// returns nil when that error surfaced as expected, the death
	// classification error otherwise).
	killMidRun func(ctx context.Context, sessionID, prompt string) error
	// restore re-spawns the dead world so the next attach lands (the
	// real world: a NEW supervisor subprocess over the same session
	// dir — the pod-restart shape; the mocked world: a no-op — the
	// next adapter touch re-attaches, spawn-or-resume).
	restore func(ctx context.Context) error
	// witness is the harness's DECLARED seam witness (the attach
	// observations — what the restored child saw at re-attach). nil
	// means the harness declares no in-memory witness: the pins that
	// read it are the declaring arm's depth; the real arm's witness
	// is the transcript file itself (the pins above), never a
	// fiction.
	witness func(sessionID string) witness
	// close tears the world down (the subprocess group, the dirs).
	close func()
}

// witness is the suite's neutral view of the harness's declared
// attach witness (the per-harness translation is the adapter's
// domain: the pi arm folds pkg/agent/pi.ScriptedObservation into
// this).
type witness struct {
	// restoreEdges counts the restart-shaped re-attaches the harness
	// SERVED (one per kill-restore edge — the harness's own
	// accounting is the witness, never the suite's kill count).
	restoreEdges int
	// restoredStepsSeen lists the step markers the restored child
	// found IN THE TRANSCRIPT at the re-attach (the transcript-as-
	// source witness: the child's state came from the file). nil when
	// the harness declares no such witness.
	restoredStepsSeen []int
	// stepDones lists the step each run performed, in order (0 = the
	// run performed none — the context-loss shape).
	stepDones []int
}

// --- the configuration -------------------------------------------------------

// mutantSet arms the born-red failure modes (the suite's drivers for
// leg 4 — the honest world arms none).
type mutantSet struct {
	contextLoss bool
	duplication bool
	recharter   bool
	unlogged    bool
}

func (s mutantSet) any() bool {
	return s.contextLoss || s.duplication || s.recharter || s.unlogged
}

// suiteCfg is one suite run's shape.
type suiteCfg struct {
	// steps is S — the task's step count (the end-condition: all S
	// markers + the terminal marker). S >= 2: the charter turn does
	// step 1, so a mid-task kill at K >= 2 leaves real prior work to
	// continue over.
	steps int
	// killAt is K — the mid-task kill point (K of S done, K < S).
	killAt int
	// restarts is N — the multi-restart chain's length (leg 3).
	restarts int
	// mutants arms the failure modes (leg 4's born-red runs).
	mutants mutantSet
	// countPinned asserts the EXACT per-marker counts (the
	// deterministic mocked world): a re-charter or a duplication
	// re-writes a marker, and the exact count catches it. The
	// real-LLM world leaves it false — a real model may QUOTE the
	// protocol text in its prose, so the real arm pins the marker
	// set's PROGRESSION (the max-marker movement, never a regression)
	// — declared tolerance, never a weaker green.
	countPinned bool
}

// violation is one failed pin: the leg, the expectation, the observed.
type violation struct{ leg, expect, got string }

func (v violation) String() string {
	return fmt.Sprintf("[%s] expected %s; got %s", v.leg, v.expect, v.got)
}

func renderViolations(vs []violation) string {
	if len(vs) == 0 {
		return "(none)"
	}
	out := make([]string, 0, len(vs))
	for _, v := range vs {
		out = append(out, "  "+v.String())
	}
	return strings.Join(out, "\n")
}

// --- the ONE implementation --------------------------------------------------
//
// runRecoveryLegs drives the suite's legs against ONE world and
// returns every failed pin. The test entries decide green (empty =
// pass) and born-red (the EXPECTED violation classes present). The
// legs are bounded: a mutant-stalled task exits through the turn
// budget with the stall recorded as violations — never a hang, never
// a silent truncate.

func runRecoveryLegs(ctx context.Context, w *world, cfg suiteCfg) []violation {
	var vs []violation
	vs = append(vs, leg1RestartMidTask(ctx, w, cfg)...)
	vs = append(vs, leg2TranscriptAsSource(ctx, w, cfg)...)
	vs = append(vs, leg3MultiRestartChain(ctx, w, cfg)...)
	if cfg.mutants.any() {
		vs = append(vs, leg4FailureModes(ctx, w, cfg)...)
	}
	return vs
}

// sessionHandle is one session's drive state (the suite's ledger over
// the durable transcript).
type sessionHandle struct {
	id      string
	markers map[int]int // step -> marker count in the transcript
}

// drive sends one prompt through the adapter (the settled reply).
func (w *world) drive(ctx context.Context, h *sessionHandle, prompt string) (string, error) {
	msg, err := w.adapter.Send(ctx, w.userID, w.workspaceID, h.id, prompt, session.SendOpts{})
	if err != nil {
		return "", err
	}
	if msg == nil {
		return "", nil
	}
	return msg.Text, nil
}

// rescan re-reads the durable transcript and rebuilds the marker
// ledger (the FILE is the ground truth — never the in-memory reply).
func (w *world) rescan(h *sessionHandle) {
	h.markers = map[int]int{}
	for _, t := range w.transcriptTexts(h.id) {
		for _, m := range stepMarkerRe.FindAllStringSubmatch(t, -1) {
			k, err := strconv.Atoi(m[1])
			if err != nil {
				continue
			}
			h.markers[k]++
		}
	}
}

// transcriptTexts reads the session's durable transcript from disk
// (the real .jsonl files both worlds persist — the same surface
// OpenSessionFile serves, read while the harness is down).
func (w *world) transcriptTexts(sessionID string) []string {
	matches, err := filepath.Glob(filepath.Join(w.sessionDir, "*_"+sessionID+".jsonl"))
	if err != nil || len(matches) == 0 {
		return nil
	}
	sort.Strings(matches) // the timestamp prefix sorts oldest-first
	f, err := os.Open(matches[0])
	if err != nil {
		return nil
	}
	defer func() { _ = f.Close() }()
	// The wire knowledge (pi's session-file shapes) lives in the
	// adapter package (the ONE-implementation rule): the exported
	// while-down reader.
	msgs, err := pi.ReadSessionMessages(f)
	if err != nil {
		return nil
	}
	out := make([]string, 0, len(msgs))
	for _, m := range msgs {
		if m.Text != "" {
			out = append(out, m.Text)
		}
	}
	return out
}

// transcriptContains reports whether the session's durable transcript
// contains the needle (the file read — works while the harness is
// down).
func (w *world) transcriptContains(sessionID, needle string) bool {
	for _, t := range w.transcriptTexts(sessionID) {
		if strings.Contains(t, needle) {
			return true
		}
	}
	return false
}

// assistantSays reports whether an ASSISTANT entry contains the
// needle (the completion markers and the terminal marker live on the
// reply side — the drive prompts embed the same strings as
// INSTRUCTIONS, so a whole-transcript scan would count intent as
// work).
func (w *world) assistantSays(sessionID, needle string) bool {
	return w.roleSays(sessionID, "assistant", needle)
}

// userSays reports whether a USER entry contains the needle (the edge
// records — the resume prompt, the killed turn's prompt — live on the
// prompt side).
func (w *world) userSays(sessionID, needle string) bool {
	return w.roleSays(sessionID, "user", needle)
}

func (w *world) roleSays(sessionID, role, needle string) bool {
	matches, err := filepath.Glob(filepath.Join(w.sessionDir, "*_"+sessionID+".jsonl"))
	if err != nil || len(matches) == 0 {
		return false
	}
	sort.Strings(matches)
	f, err := os.Open(matches[0])
	if err != nil {
		return false
	}
	defer func() { _ = f.Close() }()
	msgs, err := pi.ReadSessionMessages(f)
	if err != nil {
		return false
	}
	for _, m := range msgs {
		if m.Role == role && strings.Contains(m.Text, needle) {
			return true
		}
	}
	return false
}

// lastUserText is the durable transcript's last USER entry (the
// interrupted-tail shape reads here: the edge prompt is the tail).
func (w *world) lastUserText(sessionID string) string {
	matches, err := filepath.Glob(filepath.Join(w.sessionDir, "*_"+sessionID+".jsonl"))
	if err != nil || len(matches) == 0 {
		return ""
	}
	sort.Strings(matches)
	f, err := os.Open(matches[0])
	if err != nil {
		return ""
	}
	defer func() { _ = f.Close() }()
	msgs, err := pi.ReadSessionMessages(f)
	if err != nil {
		return ""
	}
	for i := len(msgs) - 1; i >= 0; i-- {
		if msgs[i].Role == "user" {
			return msgs[i].Text
		}
	}
	return ""
}

// markerCount is one step's marker count in the ledger.
func (h *sessionHandle) markerCount(k int) int { return h.markers[k] }

// maxDone is the highest completed step in the ledger.
func (h *sessionHandle) maxDone() int {
	max := 0
	for k := range h.markers {
		if k > max {
			max = k
		}
	}
	return max
}

// spawn provisions a fresh session and lands the charter (the task's
// protocol lives IN THE TRANSCRIPT from here — the restored
// continuation reads it back from the file, which is the point).
func (w *world) spawn(ctx context.Context, cfg suiteCfg) (*sessionHandle, error) {
	s, err := w.adapter.CreateSession(ctx, w.userID, w.workspaceID, "restart-midwork")
	if err != nil {
		return nil, err
	}
	h := &sessionHandle{id: s.ID}
	if _, err := w.drive(ctx, h, fmt.Sprintf(charterPrompt, cfg.steps)); err != nil {
		return nil, err
	}
	w.rescan(h)
	return h, nil
}

// driveTo advances the task until the max marker reaches target or
// the turn budget stalls (the mutant-stall exit — bounded, loud).
func (w *world) driveTo(ctx context.Context, h *sessionHandle, target, budget int) {
	for i := 0; i < budget && h.maxDone() < target; i++ {
		if _, err := w.drive(ctx, h, drivePrompt); err != nil {
			return // the death arms surface as the caller's expectations
		}
		w.rescan(h)
	}
}

// finishTo drives the task to its END-CONDITION including the
// terminal-marker turn: the scripted protocol emits TASK COMPLETE on
// the turn AFTER the last step (the continuation answers "what's
// next" with the terminal marker), so the mocked arm needs that turn;
// the real model rides the marker in the final step's reply and the
// extra turn is then a no-op echo (already complete — idempotent).
func (w *world) finishTo(ctx context.Context, h *sessionHandle, steps, budget int) {
	w.driveTo(ctx, h, steps, budget)
	if h.maxDone() >= steps && !w.assistantSays(h.id, terminalMarker) {
		if _, err := w.drive(ctx, h, drivePrompt); err == nil {
			w.rescan(h)
		}
	}
}

// countsSnapshot copies the per-step marker counts (the pre-kill
// state the continuation is measured against).
func countsSnapshot(h *sessionHandle) map[int]int {
	out := make(map[int]int, len(h.markers))
	for k, c := range h.markers {
		out[k] = c
	}
	return out
}

// firstChangedMarker reports the LOWEST step whose marker count grew
// past the snapshot — the first NEW transcript write after the edge.
// 0 = none. A re-charter re-writes step 1 (first change at 1); a
// duplication re-writes step K (first change at K); the honest
// continuation writes step K+1 first.
func firstChangedMarker(h *sessionHandle, pre map[int]int) int {
	for k := 1; k <= h.maxDone()+1; k++ {
		if h.markerCount(k) > pre[k] {
			return k
		}
	}
	return 0
}

// leg1RestartMidTask — kill at K of S, restore, resume: the task
// CONTINUES from the restored state (the first post-restore
// transcript write is step K+1, never 1, never K; the prior work is
// referenced; the end-condition is reached).
func leg1RestartMidTask(ctx context.Context, w *world, cfg suiteCfg) []violation {
	const leg = "leg1/restart-mid-task"
	var vs []violation
	add := func(expect, got string) {
		vs = append(vs, violation{leg: leg, expect: expect, got: got})
	}

	h, err := w.spawn(ctx, cfg)
	if err != nil {
		add("the session spawns and the charter lands", fmt.Sprintf("spawn failed: %v", err))
		return vs
	}
	defer func() { _ = w.adapter.Release(ctx, w.userID, w.workspaceID, h.id) }()

	// Drive to the mid-task point K.
	w.driveTo(ctx, h, cfg.killAt, cfg.steps+4)
	if h.maxDone() < cfg.killAt {
		add(fmt.Sprintf("the task reaches the mid-task point (step %d of %d) before the kill", cfg.killAt, cfg.steps),
			fmt.Sprintf("stalled at %d (markers %v)", h.maxDone(), h.markers))
		return vs
	}
	preCounts := countsSnapshot(h)
	preMax := h.maxDone()

	// The mid-task death: kill between turns (K of S done, idle). The
	// transcript SURVIVES (the file is on disk).
	if err := w.killBetweenTurns(ctx, h.id); err != nil {
		add("the mid-task kill lands", fmt.Sprintf("kill failed: %v", err))
		return vs
	}
	w.rescan(h)
	if h.maxDone() != preMax {
		add("the transcript SURVIVES the death (the persisted markers stay)",
			fmt.Sprintf("markers changed across the kill: max %d -> %d", preMax, h.maxDone()))
	}

	// The restore + the resume prompt (the restart edge — logged).
	if err := w.restore(ctx); err != nil {
		add("the world restores", fmt.Sprintf("restore failed: %v", err))
		return vs
	}
	if _, err := w.drive(ctx, h, resumePrompt); err != nil {
		add("the resume prompt lands on the restored session", fmt.Sprintf("resume send failed: %v", err))
		return vs
	}
	w.rescan(h)

	// THE pin: the task CONTINUES from the restored state — the first
	// post-restore transcript write is step K+1 (advanced), never 1
	// (the re-charter class), never K (the duplication class).
	if cfg.countPinned {
		if first := firstChangedMarker(h, preCounts); first == 0 {
			add(fmt.Sprintf("the restored continuation ADVANCES the task (a new write past step %d lands)", cfg.killAt),
				fmt.Sprintf("no new transcript write post-restore (markers %v)", h.markers))
		} else if first != cfg.killAt+1 {
			add(fmt.Sprintf("the restored continuation continues at step %d (the restored state, not the charter)", cfg.killAt+1),
				fmt.Sprintf("the first post-restore write was step %d", first))
		}
	} else {
		// The declared real-LLM posture: the marker set's PROGRESSION
		// (the max advances past the kill point; never a regression).
		if h.maxDone() <= preMax {
			add(fmt.Sprintf("the restored continuation ADVANCES the task (the max marker moves past %d)", preMax),
				fmt.Sprintf("max marker stuck at %d (markers %v)", h.maxDone(), h.markers))
		}
	}

	// The witness: the restored child SAW the prior work (the
	// transcript was its state source). Declared-witness depth: the
	// real arm's witness is the marker file itself (the pins above);
	// these pins run only where the harness declares the attach
	// witness.
	if w.witness != nil {
		wit := w.witness(h.id)
		if wit.restoreEdges < 1 {
			add("the harness served the restart-shaped re-attach (restoreEdges >= 1)",
				fmt.Sprintf("restoreEdges=%d", wit.restoreEdges))
		}
		if wit.restoredStepsSeen != nil {
			want := make([]int, 0, cfg.killAt)
			for k := 1; k <= cfg.killAt; k++ {
				want = append(want, k)
			}
			if !intsEqual(wit.restoredStepsSeen, want) {
				add("the restored child's attach witness shows the persisted prior work (steps 1..K read from the TRANSCRIPT)",
					fmt.Sprintf("saw %v", wit.restoredStepsSeen))
			}
		}
	}

	// The end-condition: the restored task reaches TASK COMPLETE.
	w.finishTo(ctx, h, cfg.steps, 2*cfg.steps+4)
	if h.maxDone() != cfg.steps {
		add(fmt.Sprintf("the restored task reaches the end-condition (all %d markers)", cfg.steps),
			fmt.Sprintf("stalled at %d (markers %v)", h.maxDone(), h.markers))
	}
	if !w.assistantSays(h.id, terminalMarker) {
		add("the end-condition terminal marker lands (TASK COMPLETE, on a REPLY — the charter's instruction text is not the marker)", "no assistant reply carries TASK COMPLETE")
	}

	// The no-recharter pin (exact counts where the world is
	// deterministic): step 1 happens ONCE — a re-charter writes it
	// again.
	if cfg.countPinned {
		if c := h.markerCount(1); c != 1 {
			add("the charter runs ONCE (no re-charter after the restore: step 1 count == 1)",
				fmt.Sprintf("step 1 marker count = %d", c))
		}
	}
	return vs
}

// leg2TranscriptAsSource — the restored continuation's context came
// from the PERSISTED transcript: every prompt and reply is on disk
// (the marker set complete, the restart edge logged), the interface's
// CountMessages answers the durable count, and the declared attach
// witness (where the harness declares one) shows the file's steps.
func leg2TranscriptAsSource(ctx context.Context, w *world, cfg suiteCfg) []violation {
	const leg = "leg2/transcript-as-source"
	var vs []violation
	add := func(expect, got string) {
		vs = append(vs, violation{leg: leg, expect: expect, got: got})
	}

	h, err := w.spawn(ctx, cfg)
	if err != nil {
		add("the session spawns", fmt.Sprintf("spawn failed: %v", err))
		return vs
	}
	defer func() { _ = w.adapter.Release(ctx, w.userID, w.workspaceID, h.id) }()

	w.driveTo(ctx, h, cfg.killAt, cfg.steps+4)
	if h.maxDone() < cfg.killAt {
		add("the task reaches the mid-task point", fmt.Sprintf("stalled at %d", h.maxDone()))
		return vs
	}

	// Kill + restore + resume (the edge under test).
	if err := w.killBetweenTurns(ctx, h.id); err != nil {
		add("the mid-task kill lands", fmt.Sprintf("kill failed: %v", err))
		return vs
	}
	if err := w.restore(ctx); err != nil {
		add("the world restores", fmt.Sprintf("restore failed: %v", err))
		return vs
	}
	if _, err := w.drive(ctx, h, resumePrompt); err != nil {
		add("the resume prompt lands", fmt.Sprintf("resume send failed: %v", err))
		return vs
	}
	w.finishTo(ctx, h, cfg.steps, 2*cfg.steps+4)
	w.rescan(h)

	// The transcript COMPLETENESS: every step's marker persisted,
	// the terminal marker persisted, the restart edge logged.
	for k := 1; k <= cfg.steps; k++ {
		if h.markerCount(k) == 0 {
			add(fmt.Sprintf("the transcript holds every step's marker (STEP %d DONE)", k), "marker absent from the persisted transcript")
		}
	}
	if !w.assistantSays(h.id, terminalMarker) {
		add("the transcript holds the terminal marker (TASK COMPLETE, on a reply)", "absent")
	}
	if !w.userSays(h.id, RestartResumeMarker) {
		add("the restart edge is LOGGED (the resume prompt persisted in the transcript)", "the resume marker is absent — a silent restart edge")
	}
	if !w.userSays(h.id, "restarted mid-task") {
		add("the resume prompt's restart reference persisted (the next turn's edge is on the record)", "absent")
	}

	// The interface's durable count (the adapter-level read — the
	// #1127 lesson: on the interface, not a local assertion): the
	// floor is the driven turns' own user+assistant pairs (every
	// turn persisted, none lost).
	n, err := w.adapter.CountMessages(ctx, w.userID, w.workspaceID, h.id)
	if err != nil {
		add("CountMessages answers at the interface", fmt.Sprintf("error: %v", err))
	} else {
		// The HONEST minimum: the charter turn (step 1 rides it) + the
		// S-1 remaining step turns + the resume turn = S+1 user+assistant
		// pairs — a lost turn drops below it; the real world's prose
		// turns ride above.
		floor := 2 * (cfg.steps + 1)
		if n < floor {
			add(fmt.Sprintf("the persisted message count covers every driven turn (floor %d: charter + %d steps + resume, user+assistant each)", floor, cfg.steps),
				fmt.Sprintf("CountMessages=%d", n))
		}
	}

	// The declared attach witness: the restored child read the FILE.
	if w.witness != nil {
		wit := w.witness(h.id)
		if wit.restoredStepsSeen != nil && len(wit.restoredStepsSeen) < cfg.killAt {
			add("the restored child's state source is the transcript (the attach witness saw steps 1..K)",
				fmt.Sprintf("saw %v", wit.restoredStepsSeen))
		}
	}
	return vs
}

// leg3MultiRestartChain — N restarts mid-task; the task still reaches
// the end-condition (the recovery endurance). Each edge: drive a
// step, kill, restore, resume; the chain's markers stay monotonic
// (never a re-charter, never a redo, never a regression).
func leg3MultiRestartChain(ctx context.Context, w *world, cfg suiteCfg) []violation {
	const leg = "leg3/multi-restart-chain"
	var vs []violation
	add := func(expect, got string) {
		vs = append(vs, violation{leg: leg, expect: expect, got: got})
	}

	h, err := w.spawn(ctx, cfg)
	if err != nil {
		add("the session spawns", fmt.Sprintf("spawn failed: %v", err))
		return vs
	}
	defer func() { _ = w.adapter.Release(ctx, w.userID, w.workspaceID, h.id) }()

	// The chain: N restart edges interleaved with step progress. Each
	// segment advances at least one step before its edge (the budget
	// absorbs a stalled drive — the mutant-exit discipline).
	edges := cfg.restarts
	perSegment := cfg.steps / (edges + 1)
	if perSegment < 1 {
		perSegment = 1
	}
	done := h.maxDone()
	restoreEdgesSeen := 0
	for e := 0; e < edges && done < cfg.steps; e++ {
		for i := 0; i < perSegment && done < cfg.steps; i++ {
			w.driveTo(ctx, h, done+1, 2)
			if h.maxDone() > done {
				done = h.maxDone()
			} else {
				break
			}
		}
		if done >= cfg.steps {
			break
		}
		// The mid-task death + the restore + the resume.
		if err := w.killBetweenTurns(ctx, h.id); err != nil {
			add(fmt.Sprintf("the mid-task kill lands (edge %d)", e+1), fmt.Sprintf("kill failed: %v", err))
			return vs
		}
		if err := w.restore(ctx); err != nil {
			add(fmt.Sprintf("the world restores (edge %d)", e+1), fmt.Sprintf("restore failed: %v", err))
			return vs
		}
		if _, err := w.drive(ctx, h, resumePrompt); err != nil {
			add(fmt.Sprintf("the resume prompt lands (restart edge %d)", e+1), fmt.Sprintf("resume send failed: %v", err))
			return vs
		}
		w.rescan(h)
		restoreEdgesSeen++
		// THE endurance pin: every restore CONTINUES — never a
		// regression across the edge.
		if cfg.countPinned {
			if c := h.markerCount(1); c != 1 {
				add("the chain never re-charters (step 1 count == 1 across every edge)",
					fmt.Sprintf("after edge %d: step 1 count = %d", e+1, c))
			}
		}
		if h.maxDone() < done {
			add("the chain never regresses across a restore (the max marker never drops)",
				fmt.Sprintf("after edge %d: %d < %d", e+1, h.maxDone(), done))
			done = h.maxDone()
		} else {
			done = h.maxDone()
		}
	}
	// The tail: drive to the end-condition.
	w.finishTo(ctx, h, cfg.steps, 3*cfg.steps+edges+4)
	if h.maxDone() != cfg.steps {
		add(fmt.Sprintf("the N-restart chain reaches the end-condition (all %d markers)", cfg.steps),
			fmt.Sprintf("stalled at %d after %d restart edges (markers %v)", h.maxDone(), restoreEdgesSeen, h.markers))
	}
	if !w.assistantSays(h.id, terminalMarker) {
		add("the chain's end-condition terminal marker lands", "no assistant reply carries TASK COMPLETE")
	}
	if w.witness != nil {
		wit := w.witness(h.id)
		if wit.restoreEdges < restoreEdgesSeen {
			add(fmt.Sprintf("the harness served every restart edge (%d)", restoreEdgesSeen),
				fmt.Sprintf("restoreEdges=%d", wit.restoreEdges))
		}
	}
	return vs
}

// leg4FailureModes — the armed mutants' born-red runs (the suite runs
// with the mutant armed and REQUIRES the pin that catches it to
// FIRE): context loss (the restored session forgets the prior work),
// duplication (it re-does completed work), re-charter (it restarts
// from step 1), silent restart (the restart edge unlogged). A mutant
// that does NOT trip its pin is a dead mutant — the born-red proof.
func leg4FailureModes(ctx context.Context, w *world, cfg suiteCfg) []violation {
	var vs []violation
	if cfg.mutants.contextLoss {
		vs = append(vs, pinContextLoss(ctx, w, cfg)...)
	}
	if cfg.mutants.duplication {
		vs = append(vs, pinDuplication(ctx, w, cfg)...)
	}
	if cfg.mutants.recharter {
		vs = append(vs, pinRecharter(ctx, w, cfg)...)
	}
	if cfg.mutants.unlogged {
		vs = append(vs, pinUnloggedRestart(ctx, w, cfg)...)
	}
	return vs
}

// pinContextLoss drives one restart edge and REQUIRES the world to
// MATCH its arm: with the context-loss mutant ARMED the restored
// session must STALL (the restored session performs NO step — the
// transcript's marker set never grows); with the mutant DISARMED the
// restored continuation must ADVANCE. The returned violations are the
// arm-contrast verdict: empty = the world matches its arm (the
// mutant exhibits, or the honest shape holds).
func pinContextLoss(ctx context.Context, w *world, cfg suiteCfg) []violation {
	const leg = "leg4/context-loss"
	var vs []violation
	add := func(expect, got string) {
		vs = append(vs, violation{leg: leg, expect: expect, got: got})
	}
	h, err := w.spawn(ctx, cfg)
	if err != nil {
		add("the session spawns", fmt.Sprintf("spawn failed: %v", err))
		return vs
	}
	defer func() { _ = w.adapter.Release(ctx, w.userID, w.workspaceID, h.id) }()
	w.driveTo(ctx, h, cfg.killAt, cfg.steps+4)
	if h.maxDone() < cfg.killAt {
		add("the task reaches the mid-task point", fmt.Sprintf("stalled at %d", h.maxDone()))
		return vs
	}
	preMax := h.maxDone()
	if err := w.killBetweenTurns(ctx, h.id); err != nil {
		add("the mid-task kill lands", fmt.Sprintf("kill failed: %v", err))
		return vs
	}
	if err := w.restore(ctx); err != nil {
		add("the world restores", fmt.Sprintf("restore failed: %v", err))
		return vs
	}
	if _, err := w.drive(ctx, h, resumePrompt); err != nil {
		add("the resume prompt lands", fmt.Sprintf("resume send failed: %v", err))
		return vs
	}
	w.rescan(h)
	// THE pin: the world must MATCH its arm. Armed: the context loss
	// is OBSERVABLE — the task stalls (no new marker; the task cannot
	// reach the end-condition). Disarmed: the honest continuation
	// advances from the restored state.
	if cfg.mutants.contextLoss {
		if h.maxDone() > preMax {
			add("THE MUTANT PIN: the restored session that lost its context STALLS (no new marker — the task cannot advance)",
				fmt.Sprintf("the task advanced %d -> %d despite the armed context loss", preMax, h.maxDone()))
		}
	} else if h.maxDone() <= preMax {
		add("the honest restored continuation ADVANCES the task (the marker set grows past the pre-kill state)",
			fmt.Sprintf("the task stalled at %d without the mutant armed (markers %v)", preMax, h.markers))
	}
	if w.witness != nil {
		wit := w.witness(h.id)
		// The context-loss run performed NO step; the honest run did one.
		if len(wit.stepDones) > 0 {
			last := wit.stepDones[len(wit.stepDones)-1]
			if cfg.mutants.contextLoss && last != 0 {
				add("THE MUTANT PIN: the context-loss run performs NO step (StepDone=0)",
					fmt.Sprintf("the last run performed step %d", last))
			}
			if !cfg.mutants.contextLoss && last == 0 {
				add("the honest restored run performs the next step (StepDone > 0)",
					"the last run performed no step")
			}
		}
	}
	return vs
}

// pinDuplication drives one restart edge with the duplication mutant
// armed and REQUIRES the completed work to be RE-DONE (the last
// completed step's marker repeats; no advance).
func pinDuplication(ctx context.Context, w *world, cfg suiteCfg) []violation {
	const leg = "leg4/duplication"
	var vs []violation
	add := func(expect, got string) {
		vs = append(vs, violation{leg: leg, expect: expect, got: got})
	}
	h, err := w.spawn(ctx, cfg)
	if err != nil {
		add("the session spawns", fmt.Sprintf("spawn failed: %v", err))
		return vs
	}
	defer func() { _ = w.adapter.Release(ctx, w.userID, w.workspaceID, h.id) }()
	w.driveTo(ctx, h, cfg.killAt, cfg.steps+4)
	if h.maxDone() < cfg.killAt {
		add("the task reaches the mid-task point", fmt.Sprintf("stalled at %d", h.maxDone()))
		return vs
	}
	preMax := h.maxDone()
	if err := w.killBetweenTurns(ctx, h.id); err != nil {
		add("the mid-task kill lands", fmt.Sprintf("kill failed: %v", err))
		return vs
	}
	if err := w.restore(ctx); err != nil {
		add("the world restores", fmt.Sprintf("restore failed: %v", err))
		return vs
	}
	if _, err := w.drive(ctx, h, resumePrompt); err != nil {
		add("the resume prompt lands", fmt.Sprintf("resume send failed: %v", err))
		return vs
	}
	w.rescan(h)
	// THE pin: the world must MATCH its arm. Armed: the completed work
	// was RE-DONE (the last completed step's marker repeats; no
	// advance). Disarmed: the honest continuation advances with every
	// marker written once.
	if cfg.mutants.duplication {
		if cfg.countPinned && h.markerCount(preMax) < 2 {
			add(fmt.Sprintf("THE MUTANT PIN: the last completed step (step %d) is RE-DONE (marker count 2)", preMax),
				fmt.Sprintf("step %d marker count = %d", preMax, h.markerCount(preMax)))
		}
		if h.maxDone() > preMax {
			add(fmt.Sprintf("THE MUTANT PIN: the duplication advances NOTHING (the task stays at step %d)", preMax),
				fmt.Sprintf("the task advanced to %d", h.maxDone()))
		}
	} else {
		if cfg.countPinned && h.markerCount(preMax) != 1 {
			add(fmt.Sprintf("the honest continuation writes each step ONCE (step %d count == 1)", preMax),
				fmt.Sprintf("step %d marker count = %d", preMax, h.markerCount(preMax)))
		}
		if h.maxDone() <= preMax {
			add("the honest restored continuation ADVANCES the task", fmt.Sprintf("stalled at %d", h.maxDone()))
		}
	}
	return vs
}

// pinRecharter drives one restart edge with the re-charter mutant
// armed and REQUIRES the restart-from-step-1 shape (the re-charter /
// verify-from-scratch class — the task regresses to step 1).
func pinRecharter(ctx context.Context, w *world, cfg suiteCfg) []violation {
	const leg = "leg4/recharter"
	var vs []violation
	add := func(expect, got string) {
		vs = append(vs, violation{leg: leg, expect: expect, got: got})
	}
	h, err := w.spawn(ctx, cfg)
	if err != nil {
		add("the session spawns", fmt.Sprintf("spawn failed: %v", err))
		return vs
	}
	defer func() { _ = w.adapter.Release(ctx, w.userID, w.workspaceID, h.id) }()
	w.driveTo(ctx, h, cfg.killAt, cfg.steps+4)
	if h.maxDone() < cfg.killAt {
		add("the task reaches the mid-task point", fmt.Sprintf("stalled at %d", h.maxDone()))
		return vs
	}
	if err := w.killBetweenTurns(ctx, h.id); err != nil {
		add("the mid-task kill lands", fmt.Sprintf("kill failed: %v", err))
		return vs
	}
	if err := w.restore(ctx); err != nil {
		add("the world restores", fmt.Sprintf("restore failed: %v", err))
		return vs
	}
	if _, err := w.drive(ctx, h, resumePrompt); err != nil {
		add("the resume prompt lands", fmt.Sprintf("resume send failed: %v", err))
		return vs
	}
	w.rescan(h)
	// THE pin: the world must MATCH its arm. Armed: the re-charter
	// wrote step 1 AGAIN. Disarmed: step 1 happens exactly once.
	if cfg.mutants.recharter {
		if cfg.countPinned && h.markerCount(1) < 2 {
			add("THE MUTANT PIN: the re-charter RESTARTS the task from step 1 (the step-1 marker count 2)",
				fmt.Sprintf("step 1 marker count = %d", h.markerCount(1)))
		}
	} else if cfg.countPinned && h.markerCount(1) != 1 {
		add("the charter runs ONCE (step 1 marker count == 1 on the honest world)",
			fmt.Sprintf("step 1 marker count = %d", h.markerCount(1)))
	}
	return vs
}

// pinUnloggedRestart drives the MID-RUN death and REQUIRES the
// transcript's account of the edge to MATCH the arm: the HONEST world
// logs the mid-run prompt's user entry (the run-start write); the
// unlogged mutant swallows it. Armed: the record must be ABSENT (the
// silent-restart shape exhibited). Disarmed: the record must be
// PRESENT (the edge logged — never silence). The returned violations
// are the arm-contrast verdict: empty = the world matches its arm.
func pinUnloggedRestart(ctx context.Context, w *world, cfg suiteCfg) []violation {
	const leg = "leg4/unlogged-restart"
	var vs []violation
	add := func(expect, got string) {
		vs = append(vs, violation{leg: leg, expect: expect, got: got})
	}
	h, err := w.spawn(ctx, cfg)
	if err != nil {
		add("the session spawns", fmt.Sprintf("spawn failed: %v", err))
		return vs
	}
	defer func() { _ = w.adapter.Release(ctx, w.userID, w.workspaceID, h.id) }()
	w.driveTo(ctx, h, cfg.killAt, cfg.steps+4)
	if h.maxDone() < cfg.killAt {
		add("the task reaches the mid-task point", fmt.Sprintf("stalled at %d", h.maxDone()))
		return vs
	}
	// The MID-RUN death with the edge's own prompt (the durable
	// interrupted-tail shape — the user entry persists, no assistant
	// message).
	edgePrompt := drivePrompt + " (the edge prompt)"
	if err := w.killMidRun(ctx, h.id, edgePrompt); err != nil {
		add("the mid-run death lands", fmt.Sprintf("killMidRun failed: %v", err))
		return vs
	}
	w.rescan(h)
	// THE pin: the restart edge's record state must MATCH the arm —
	// armed: the record is MISSING (the silent-restart shape
	// exhibited); disarmed: the record is PRESENT (the edge logged —
	// never silence, the B0 rule at the restart edge).
	logged := w.userSays(h.id, "(the edge prompt)")
	if cfg.mutants.unlogged && logged {
		add("THE MUTANT PIN: the unlogged mutant swallowed the edge's record (the mid-run prompt's record must be absent)",
			"(the edge prompt IS in the persisted transcript — the mutant did not exhibit)")
	}
	if !cfg.mutants.unlogged && !logged {
		add("the restart edge is LOGGED (the mid-run prompt's user entry persisted — the run-start write)",
			"(the edge prompt is absent — the silent-restart shape on the HONEST world)")
	}
	// The interrupted-tail shape (the HONEST world — the record
	// exists there): the edge prompt persisted with NO assistant
	// completion after it (the durable tail is the user entry — what
	// a restored child's classifier reads as INTERRUPTED). Under the
	// unlogged mutant the record itself is the exhibit; the tail
	// shape is the honest world's.
	if !cfg.mutants.unlogged {
		if last := w.lastUserText(h.id); !strings.Contains(last, "(the edge prompt)") {
			add("the durable tail is the interrupted shape (the edge prompt is the transcript's last USER entry)",
				fmt.Sprintf("the last user entry is %.80q", last))
		}
	}
	return vs
}

func intsEqual(a, b []int) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// --- the pi MOCKED world (the tier-1 arm) ------------------------------------
//
// The scripted pi harness (pkg/agent/pi.ScriptedHarness — the ADAPTER
// package's exported test double, the per-harness translation's home)
// through the REAL pi adapter: the suite drives agent.Adapter against
// the scripted transport. Real .jsonl files in real format; the kill
// arms are the harness's own; the witness is the harness's attach
// observations.

func newMockedPiWorld(t *testing.T, cfg suiteCfg) *world {
	t.Helper()
	dir := t.TempDir()
	h := pi.NewRestartScriptedHarness(dir)
	h.ScriptTask(pi.ScriptedTask{
		Steps:             cfg.steps,
		Charter:           "restart-midwork",
		MutantContextLoss: cfg.mutants.contextLoss,
		MutantRecharter:   cfg.mutants.recharter,
		MutantDuplication: cfg.mutants.duplication,
		MutantUnlogged:    cfg.mutants.unlogged,
	})
	adapter := pi.NewAdapter(h, zap.NewNop())
	const uid, ws = "suite-user", "suite-ws"
	return &world{
		handle:      agent.AgentTypePi,
		adapter:     adapter,
		userID:      uid,
		workspaceID: ws,
		sessionDir:  dir,
		killBetweenTurns: func(ctx context.Context, sessionID string) error {
			h.Kill(sessionID)
			return nil
		},
		killMidRun: func(ctx context.Context, sessionID, prompt string) error {
			// The mid-run death arms BEFORE the prompt: the run
			// persists the user entry and dies before any assistant
			// message — the Send returns the stream's death (the
			// response-lost shape).
			h.KillMidTurn(sessionID)
			_, err := adapter.Send(ctx, uid, ws, sessionID, prompt, session.SendOpts{})
			if err == nil {
				return fmt.Errorf("killMidRun: the mid-run death did not surface (the Send settled)")
			}
			return nil // the death IS the expected error
		},
		restore: func(ctx context.Context) error { return nil }, // the next attach IS the restore
		witness: func(sessionID string) witness {
			obs := h.Observations()
			wit := witness{restoreEdges: h.RestartCount(sessionID)}
			for _, o := range obs {
				if o.SessionID == sessionID && !o.Attach {
					wit.stepDones = append(wit.stepDones, o.StepDone)
				}
			}
			// The restoredStepsSeen: the LAST attach witness's steps —
			// the transcript state the restored child re-attached
			// over.
			for i := len(obs) - 1; i >= 0; i-- {
				if obs[i].SessionID == sessionID && obs[i].Attach {
					wit.restoredStepsSeen = append([]int(nil), obs[i].StepsSeen...)
					break
				}
			}
			return wit
		},
		close: func() {},
	}
}

// --- the pi REAL-LLM world (the tier-2/3 arm) --------------------------------
//
// The PRODUCTION stack composed for real: the real supervise-pi
// supervisor subprocess (the real pi --mode rpc children, the real
// harness-port bridge), the real PodTransport, pi.NewAdapter — the
// same construction production wiring builds, over a temp session dir
// and the LLM_* credentials. The kill arms kill the supervisor's
// process GROUP (the supervisor AND its children — the transcript
// file survives on disk); restore spawns a NEW supervisor over the
// SAME session dir (the pod-restart shape: the PVC-backed session dir
// survives the pod).

// realLLMEnv is the credential env contract (the LLM_* pattern).
const (
	envLLMBaseURL = "LLM_BASE_URL"
	envLLMAPIKey  = "LLM_API_KEY"
	envLLMModel   = "LLM_MODEL"
	// envPiBinary overrides the pi binary (the production
	// LLMSAFESPACES_PI_BINARY knob; default /pi/pi — the pod overlay).
	envPiBinary = "LLMSAFESPACES_PI_BINARY"
	// envTier3Strict turns every tier-2 skip into a failure (the
	// fail-closed release gate).
	envTier3Strict = "HARNESS_BEHAVIOR_TIER3_STRICT"
)

// skipRealLLM returns the named skip reason for the real-LLM lane, or
// "" when the lane can run. Every skip NAMES its flag (governance
// rule 5).
func skipRealLLM(t *testing.T) string {
	for _, k := range []string{envLLMBaseURL, envLLMAPIKey, envLLMModel} {
		if os.Getenv(k) == "" {
			return fmt.Sprintf("real-LLM lane requires %s (the LLM_* credential env; set %s, %s, %s to run) — skipping", k, envLLMBaseURL, envLLMAPIKey, envLLMModel)
		}
	}
	if _, err := piBinaryPath(); err != nil {
		return fmt.Sprintf("real-LLM lane requires the pi binary (set %s; default /pi/pi): %v — skipping", envPiBinary, err)
	}
	// The production stack binds the FIXED harness + control ports;
	// a pod whose own agentd holds them cannot host the lane (an env
	// conflict, named — never a red, never a silent skip).
	for _, p := range []string{"127.0.0.1:4096", "127.0.0.1:4099"} {
		if c, err := net.DialTimeout("tcp", p, time.Second); err == nil {
			_ = c.Close()
			return fmt.Sprintf("real-LLM lane needs the harness/control ports free (%s is held — this pod's own agentd serves it); run on a lane without a live agentd — skipping", p)
		}
	}
	return ""
}

func piBinaryPath() (string, error) {
	if p := os.Getenv(envPiBinary); p != "" {
		if _, err := os.Stat(p); err != nil {
			return "", fmt.Errorf("%s=%s: %w", envPiBinary, p, err)
		}
		return p, nil
	}
	if _, err := os.Stat("/pi/pi"); err == nil {
		return "/pi/pi", nil
	}
	return "", fmt.Errorf("no pi binary at /pi/pi and %s unset", envPiBinary)
}

// tier3Strict reports whether skips must fail (the fail-closed gate).
func tier3Strict() bool { return os.Getenv(envTier3Strict) == "1" }

// skipOrFail skips (tier-2) or fails (tier-3 strict) with the named
// reason.
func skipOrFail(t *testing.T, reason string) {
	t.Helper()
	if tier3Strict() {
		t.Fatalf("tier-3 is FAIL-CLOSED: %s", reason)
	}
	t.Skip(reason)
}

// newRealPiWorld builds the production-stack world (tier-2/3). The
// construction is the platform wiring's own shape (supervise-pi
// subprocess + PodTransport + adapter), composed in the suite from
// importable pieces only — no per-harness wire code here (the wire
// knowledge lives in pkg/agent/pi: both the production transport and
// the scripted double).
func newRealPiWorld(t *testing.T, root string) *world {
	t.Helper()
	piBin, err := piBinaryPath()
	if err != nil {
		t.Fatalf("pi binary: %v", err)
	}
	sessionsDir := filepath.Join(root, "sessions")
	agentDir := filepath.Join(root, "agent")
	homeDir := filepath.Join(root, "home")
	for _, d := range []string{sessionsDir, agentDir, homeDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", d, err)
		}
	}

	// The agent dir: the LLM_* credentials as pi's provider config
	// (the shapes production writes — providers.<name>.{baseUrl,api,
	// apiKey,models[]} + the default model in settings.json).
	modelsJSON, _ := json.Marshal(map[string]any{
		"providers": map[string]any{
			"suite-llm": map[string]any{
				"baseUrl": os.Getenv(envLLMBaseURL),
				"api":     "openai-completions",
				"apiKey":  os.Getenv(envLLMAPIKey),
				"models": []map[string]any{{
					"id":            os.Getenv(envLLMModel),
					"name":          os.Getenv(envLLMModel),
					"contextWindow": 128000,
					"maxTokens":     8192,
				}},
			},
		},
	})
	settingsJSON, _ := json.Marshal(map[string]any{
		"defaultModel":    os.Getenv(envLLMModel),
		"defaultProvider": "suite-llm",
	})
	if err := os.WriteFile(filepath.Join(agentDir, "models.json"), modelsJSON, 0o644); err != nil {
		t.Fatalf("write models.json: %v", err)
	}
	if err := os.WriteFile(filepath.Join(agentDir, "settings.json"), settingsJSON, 0o644); err != nil {
		t.Fatalf("write settings.json: %v", err)
	}

	// The agentd binary: the REAL supervisor (built from THIS tree —
	// the suite exercises the tree's own production code).
	agentdBin := filepath.Join(root, "workspace-agentd")
	build := exec.Command("go", "build", "-o", agentdBin, "./cmd/workspace-agentd")
	build.Dir = repoRoot(t)
	build.Stdout, build.Stderr = os.Stdout, os.Stderr
	if err := build.Run(); err != nil {
		t.Fatalf("build the agentd binary: %v", err)
	}

	// The supervisor subprocess: the FRESH env (inheriting the pod's
	// own AGENTD_IMAGE_VOLUME trips the #1573 baked-refusal — the
	// supervisor's own tests build the same minimal env).
	password := "suite-bridge-password"
	spawn := func() *exec.Cmd {
		cmd := exec.Command(agentdBin, "supervise-pi")
		cmd.Env = []string{
			"HOME=" + homeDir,
			"OPENCODE_SERVER_PASSWORD=" + password,
			"LLMSAFESPACES_PI_BINARY=" + piBin,
			"LLMSAFESPACES_PI_SESSION_DIR=" + sessionsDir,
			"LLMSAFESPACES_PI_AGENT_DIR=" + agentDir,
			"LLMSAFESPACES_PI_POLL_INTERVAL_SECONDS=0.2",
		}
		cmd.Dir = root
		cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		if err := cmd.Start(); err != nil {
			t.Fatalf("spawn supervise-pi: %v", err)
		}
		return cmd
	}
	killGroup := func(cmd *exec.Cmd) {
		if cmd == nil || cmd.Process == nil {
			return
		}
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		_, _ = cmd.Process.Wait()
	}
	waitBridge := func() error {
		deadline := time.Now().Add(30 * time.Second)
		for time.Now().Before(deadline) {
			c, err := net.DialTimeout("tcp", "127.0.0.1:4096", time.Second)
			if err == nil {
				_ = c.Close()
				return nil
			}
			time.Sleep(200 * time.Millisecond)
		}
		return fmt.Errorf("the harness bridge (127.0.0.1:4096) did not come up in 30s")
	}

	var mu sync.Mutex
	var current *exec.Cmd
	setCurrent := func(cmd *exec.Cmd) { mu.Lock(); current = cmd; mu.Unlock() }
	getCurrent := func() *exec.Cmd { mu.Lock(); defer mu.Unlock(); return current }

	w := &world{
		handle:      agent.AgentTypePi,
		userID:      "suite-user",
		workspaceID: "suite-ws",
		sessionDir:  sessionsDir,
	}
	w.adapter = pi.NewAdapter(pi.NewPodTransport(
		func(ctx context.Context, workspaceID string) (string, error) { return password, nil },
		staticResolver{ip: "127.0.0.1"},
		zap.NewNop(),
	), zap.NewNop())

	sup := spawn()
	setCurrent(sup)
	if err := waitBridge(); err != nil {
		killGroup(sup)
		t.Fatalf("the supervisor's bridge: %v", err)
	}

	killCount := 0
	w.killBetweenTurns = func(ctx context.Context, sessionID string) error {
		// The mid-task death: the whole process GROUP dies (the
		// supervisor AND its pi children — the pod-delete shape). The
		// transcript file survives on disk.
		killGroup(getCurrent())
		killCount++
		return nil
	}
	w.killMidRun = func(ctx context.Context, sessionID, prompt string) error {
		// The mid-run death: the prompt goes out ASYNC (its Send
		// blocks on the settle that will never come), the durable
		// user entry is awaited (the run-start write), then the group
		// dies mid-run. The pending Send's error IS the interruption.
		type sendResult struct{ err error }
		done := make(chan sendResult, 1)
		go func() {
			_, err := w.adapter.Send(ctx, w.userID, w.workspaceID, sessionID, prompt, session.SendOpts{})
			done <- sendResult{err: err}
		}()
		deadline := time.Now().Add(60 * time.Second)
		for time.Now().Before(deadline) {
			if w.transcriptContains(sessionID, prompt) {
				break // the user entry is DURABLE — the kill window
			}
			time.Sleep(50 * time.Millisecond)
		}
		killGroup(getCurrent())
		killCount++
		select {
		case r := <-done:
			if r.err == nil {
				return fmt.Errorf("killMidRun: the mid-run Send settled despite the group death")
			}
		case <-time.After(10 * time.Second):
			return fmt.Errorf("killMidRun: the mid-run Send never surfaced its death")
		}
		return nil
	}
	w.restore = func(ctx context.Context) error {
		// The restore: a NEW supervisor subprocess over the SAME
		// session dir (the pod-restart shape — the PVC survives; the
		// supervisor spawns-or-resumes pinned to the session id).
		sup2 := spawn()
		setCurrent(sup2)
		return waitBridge()
	}
	// The real arm declares NO in-memory witness: the transcript file
	// itself is the witness (the pins above read it). Never a fiction.
	w.witness = nil
	w.close = func() {
		killGroup(getCurrent())
		_ = killCount // the kill ledger lives for debuggability
	}
	return w
}

// staticResolver is the WorkspacePodResolver pointing at localhost
// (the suite's supervisor subprocess IS the pod).
type staticResolver struct{ ip string }

func (r staticResolver) GetWorkspacePodIP(ctx context.Context, userID, workspaceID string) (string, error) {
	return r.ip, nil
}

// repoRoot resolves the suite's module root (the go build runs
// against THIS tree).
func repoRoot(t *testing.T) string {
	t.Helper()
	out, err := exec.Command("go", "env", "GOMOD").Output()
	if err != nil {
		t.Fatalf("go env GOMOD: %v", err)
	}
	return filepath.Dir(strings.TrimSpace(string(out)))
}
