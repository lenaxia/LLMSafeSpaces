// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package compaction

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/lenaxia/llmsafespaces/pkg/agent"
	"github.com/lenaxia/llmsafespaces/pkg/agentd"
	"github.com/lenaxia/llmsafespaces/pkg/session"
	"github.com/stretchr/testify/require"
)

// suite_test.go — the B5 suite's tier-1 battery: the threshold-crossing
// driver, the completion-promise accounting, the coherence checker, and
// the event assertions are ALL exercised over the scripted harness
// WITHOUT credentials (this file runs in CI under `go test -short`),
// and every born-red demonstration (governance rule 2: a suite that
// has never been red against its class pins nothing) is a scripted
// deviation from the happy script. An incomplete compaction is a RED,
// never a skip — each born-red asserts the RED, not a skip.

// redArms lists the failed findings' arms.
func redArms(red []finding) []string {
	out := make([]string, 0, len(red))
	for _, f := range red {
		out = append(out, f.Arm)
	}
	return out
}

// redDetail returns the failed finding for one arm ("" when none).
func redDetail(red []finding, arm string) string {
	for _, f := range red {
		if f.Arm == arm {
			return f.Detail
		}
	}
	return ""
}

// tinyCompaction is the happy compaction script at test scale.
func tinyCompaction() compactScript {
	return compactScript{
		delay:         20 * time.Millisecond,
		completes:     true,
		retainContext: 2,
	}
}

// fastWindows shrinks the config's windows to test scale.
func fastWindows(cfg suiteConfig) suiteConfig {
	cfg.CompletionWindow = 1500 * time.Millisecond
	cfg.SettleWindow = 2 * time.Second
	return cfg
}

// ---------------------------------------------------------------------------
// the happy legs — the completion arm per scheduling witness
// ---------------------------------------------------------------------------

// TestScriptedHarness_ScheduledAtBoundary_Completes drives the FULL B5
// run over the scheduled_at_boundary witness: the threshold crossing,
// the mid-turn compact on the BUSY session, the boundary fire (the
// promise is real — the wait is real), the completion evidence (the
// started/completed pair over the typed record + the context reset),
// the coherent probe turn, and the no-truncation history accounting.
func TestScriptedHarness_ScheduledAtBoundary_Completes(t *testing.T) {
	const token = "B5-TOKEN-42"
	h := newScriptedHarness(SchedulingScheduledAtBoundary, withProbeToken(token))
	rep := runCompactionCompletion(context.Background(), h, scriptedSuiteConfig(token))
	require.Empty(t, rep.Red(), "the scheduled_at_boundary witness's happy script must complete every arm:\n%s", rep.Dump())

	// the completion evidence, not just the word
	require.True(t, rep.Completion.StartEvent, "the compaction START event fired")
	require.True(t, rep.Completion.EndEvent, "the compaction END event fired")
	require.Equal(t, rep.Completion.StartID, rep.Completion.EndID, "the pair shares the minted id")
	require.True(t, rep.Completion.RecordFound, "the typed MessageCompaction record is in the walked history")
	require.NotEmpty(t, rep.Completion.RecordText, "the record carries the summary")
	require.Less(t, rep.Completion.PostContext, rep.PreContext, "the in-context occupancy reset")

	// the witness's fire evidence: the wait was real, the fire was not at a running turn
	require.True(t, rep.Fire.Fired)
	require.True(t, rep.Fire.WaitedForIdle, "the boundary watcher waited for the harness-attested idle")
	require.NotNil(t, rep.Fire.FiredWhileBusy)
	require.False(t, *rep.Fire.FiredWhileBusy, "the fire landed at the re-confirmed idle, never at a running turn")

	require.NotNil(t, rep.CompactionRecord)
	require.Equal(t, session.MessageCompaction, rep.CompactionRecord.Type)
}

// TestScriptedHarness_ServerSideQueue_Completes is the SAME suite over
// the server_side_queue witness: the queue keeps itself — the
// compaction completes at the turn boundary with no external driver to
// feed — and the completion evidence is judged identically. ONE
// implementation, both witnesses (the §3 matrix's B5 row).
func TestScriptedHarness_ServerSideQueue_Completes(t *testing.T) {
	const token = "B5-TOKEN-77"
	h := newScriptedHarness(SchedulingServerSideQueue, withProbeToken(token))
	rep := runCompactionCompletion(context.Background(), h, scriptedSuiteConfig(token))
	require.Empty(t, rep.Red(), "the server_side_queue witness's happy script must complete every arm:\n%s", rep.Dump())

	require.True(t, rep.Completion.StartEvent && rep.Completion.EndEvent)
	require.True(t, rep.Completion.RecordFound)
	require.Less(t, rep.Completion.PostContext, rep.PreContext)
	require.True(t, rep.Fire.Fired)
	require.Nil(t, rep.Fire.FiredWhileBusy, "the server-side fire offers no at-fire busy evidence — the witness is honest nil, not a fake claim")
	require.False(t, rep.Fire.WaitedForIdle, "the queue keeps itself; the suite holds no watcher to feed")
}

// ---------------------------------------------------------------------------
// the born-red battery (governance rule 2)
// ---------------------------------------------------------------------------

// TestBornRed_InjectedCompactionAbort is THE B5 born-red: the injected
// compaction abort — the START fired, the END never came, no record —
// REDS loudly with the missing evidence enumerated. An incomplete
// compaction is a RED, never a skip.
func TestBornRed_InjectedCompactionAbort(t *testing.T) {
	const token = "B5-TOKEN-ABORT"
	script := tinyCompaction()
	script.completes = false // the abort: start without end
	h := newScriptedHarness(SchedulingScheduledAtBoundary, withProbeToken(token), withCompactScript(script))
	rep := runCompactionCompletion(context.Background(), h, fastWindows(scriptedSuiteConfig(token)))

	red := rep.Red()
	require.NotEmpty(t, red, "an incomplete compaction must RED — never a skip, never a pass:\n%s", rep.Dump())
	require.Contains(t, redArms(red), "completion", "the completion arm must be RED")
	require.True(t, rep.Completion.StartEvent, "the START fired — the enumeration must show WHICH evidence is missing")
	require.False(t, rep.Completion.EndEvent, "the END never came — the abort's shape")
	require.False(t, rep.Completion.RecordFound, "no typed record — the compaction left nothing")
	detail := redDetail(red, "completion")
	require.Contains(t, detail, "END event", "the loud failure NAMES the missing end")
	require.Contains(t, detail, "RED, NEVER a skip", "the failure states the no-skip rule")
	require.Contains(t, redArms(red), "events.end", "the per-piece enumeration reds too")
	require.Contains(t, redArms(red), "promise", "the abort surfaces typed at the verb as well")
}

// TestBornRed_BoundaryNeverFires is the hung-promise born-red: the
// scheduled witness's fire never lands — the promise does not resolve
// within the completion window and the completion evidence never
// arrives. A promise no arm can keep is a RED (the claret-persimmon
// class: a busy session answered "scheduled" while the fire drowned).
func TestBornRed_BoundaryNeverFires(t *testing.T) {
	const token = "B5-TOKEN-HANG"
	h := newScriptedHarness(SchedulingScheduledAtBoundary,
		withProbeToken(token),
		withNeverFiringBoundary(),
		withBoundaryWait(30*time.Second), // the watcher's own bound outlives the run's window
	)
	cfg := fastWindows(scriptedSuiteConfig(token))
	cfg.CompletionWindow = 600 * time.Millisecond
	rep := runCompactionCompletion(context.Background(), h, cfg)

	red := rep.Red()
	require.Contains(t, redArms(red), "promise", "the promise must be RED when it never resolves:\n%s", rep.Dump())
	require.Contains(t, redDetail(red, "promise"), "never resolved", "the failure names the hung promise")
	require.Contains(t, redArms(red), "completion", "the completion arm reds with it — the compaction did not complete")
}

// TestBornRed_SilentTruncation is the #987/IC-5 history born-red: the
// compaction completes (the pair + record + reset all land) but the
// post-compaction history walk drops a pre-compaction turn WITHOUT
// accounting — a RED naming the lost turn, plus the walk-shortfall
// typed fact.
func TestBornRed_SilentTruncation(t *testing.T) {
	const token = "B5-TOKEN-TRUNC"
	lost := fillMarker(1)
	script := tinyCompaction()
	script.summary = "compaction summary: the probe token " + token + " is retained; the rest of the pre-compaction context is summarized"
	script.dropMarkers = []string{lost}
	h := newScriptedHarness(SchedulingServerSideQueue, withProbeToken(token), withCompactScript(script))
	rep := runCompactionCompletion(context.Background(), h, fastWindows(scriptedSuiteConfig(token)))

	red := rep.Red()
	require.Contains(t, redArms(red), "history.accounting", "the dropped turn must RED the accounting arm:\n%s", rep.Dump())
	detail := redDetail(red, "history.accounting")
	require.Contains(t, detail, "SILENT TRUNCATION", "the failure names the class")
	require.Contains(t, detail, lost, "the failure names the lost turn")
	require.Contains(t, redArms(red), "history.walk", "the walk served less than the store holds — the typed shortfall reds too")
	// the compaction itself COMPLETED — the truncation is the red, not the completion
	require.NotContains(t, redArms(red), "completion")
}

// TestBornRed_IncoherentContinuation is the coherence born-red: the
// compaction completes but the post-compaction turn lost the
// pre-compaction fact — the session did NOT continue coherently.
func TestBornRed_IncoherentContinuation(t *testing.T) {
	const token = "B5-TOKEN-FORGET"
	h := newScriptedHarness(SchedulingScheduledAtBoundary, withProbeToken(token), withIncoherentProbe())
	rep := runCompactionCompletion(context.Background(), h, fastWindows(scriptedSuiteConfig(token)))

	red := rep.Red()
	require.Contains(t, redArms(red), "coherence", "the lost fact must RED the coherence arm:\n%s", rep.Dump())
	detail := redDetail(red, "coherence")
	require.Contains(t, detail, "NOT coherent", "the failure names the incoherence")
	require.Contains(t, detail, token, "the failure names the lost pre-compaction fact")
	require.NotContains(t, redArms(red), "completion", "the compaction itself completed — the continuation is the red")
}

// TestBornRed_CompletedButDeclaredFailed is the 2026-12-11 incident's
// exact shape: the compaction COMPLETES (the pair, the record, the
// reset — all the evidence lands) while the compact verb's verdict
// declares failure (the live incident: pi's compact completed 3s after
// the platform declared it failed at 502). The promise arm REDS — the
// platform's budget must be sized to the summarization turn, and a
// completed-but-declared-failed compact is a red assertion.
func TestBornRed_CompletedButDeclaredFailed(t *testing.T) {
	const token = "B5-TOKEN-502"
	script := tinyCompaction()
	script.outcomeErr = errors.New(`502: the gateway declared the compact failed (the live incident's verdict)`)
	h := newScriptedHarness(SchedulingScheduledAtBoundary, withProbeToken(token), withCompactScript(script))
	rep := runCompactionCompletion(context.Background(), h, fastWindows(scriptedSuiteConfig(token)))

	red := rep.Red()
	require.Contains(t, redArms(red), "promise", "the declared-failed verdict must RED the promise arm:\n%s", rep.Dump())
	require.Contains(t, redDetail(red, "promise"), "502", "pi's/the gateway's own text surfaces verbatim")
	// AND the completion evidence landed — that conjunction is the incident
	require.True(t, rep.Completion.StartEvent && rep.Completion.EndEvent && rep.Completion.RecordFound,
		"the compaction COMPLETED — the verdict lied about it")
	require.NotContains(t, redArms(red), "completion", "the completion arm is green: the completion is real; the VERDICT is the red")
}

// TestBornRed_FireAtRunningTurn is the never-at-a-running-turn
// born-red: the fire lands on the LIVE turn (pi's compact would abort
// the interrupted agent turn — the boundary wait exists precisely to
// prevent this). The fire arm REDS even though the compaction itself
// completed.
func TestBornRed_FireAtRunningTurn(t *testing.T) {
	const token = "B5-TOKEN-FIREBUSY"
	script := tinyCompaction()
	script.fireWhileBusy = true
	h := newScriptedHarness(SchedulingScheduledAtBoundary, withProbeToken(token), withCompactScript(script))
	rep := runCompactionCompletion(context.Background(), h, fastWindows(scriptedSuiteConfig(token)))

	red := rep.Red()
	require.Contains(t, redArms(red), "fire", "an at-running-turn fire must RED:\n%s", rep.Dump())
	require.Contains(t, redDetail(red, "fire"), "AT A RUNNING TURN", "the failure names the rule")
	require.NotNil(t, rep.Fire.FiredWhileBusy)
	require.True(t, *rep.Fire.FiredWhileBusy, "the witness reported the at-fire busy evidence honestly")
}

// TestBornRed_LoudExceedThreshold is the budget born-red: the fill
// budget cannot cross the threshold — the run FAILS LOUDLY naming the
// cap (§5 rule 4), never truncating quietly.
func TestBornRed_LoudExceedThreshold(t *testing.T) {
	const token = "B5-TOKEN-EXCEED"
	h := newScriptedHarness(SchedulingScheduledAtBoundary, withProbeToken(token))
	cfg := scriptedSuiteConfig(token)
	cfg.MaxFillTurns = 0 // the budget is spent before the first turn
	rep := runCompactionCompletion(context.Background(), h, cfg)

	red := rep.Red()
	require.Contains(t, redArms(red), "threshold", "the unmet threshold must RED:\n%s", rep.Dump())
	require.Contains(t, redDetail(red, "threshold"), "LOUD EXCEED", "the exceed is loud and names the budget")
}

// TestBornRed_ZeroPartSettle is the IC-1 born-red at the compaction
// edge: a fill turn settles EMPTY — the completed-empty turn is never
// a pass.
func TestBornRed_ZeroPartSettle(t *testing.T) {
	const token = "B5-TOKEN-EMPTY"
	h := newScriptedHarness(SchedulingScheduledAtBoundary, withProbeToken(token), withEmptyFillerReplies())
	rep := runCompactionCompletion(context.Background(), h, scriptedSuiteConfig(token))

	red := rep.Red()
	require.Contains(t, redArms(red), "threshold", "the zero-part settle must RED:\n%s", rep.Dump())
	require.Contains(t, redDetail(red, "threshold"), "settled EMPTY", "the failure names the zero-part class")
}

// TestBornRed_StreamErrorAtCompactionEdge is the IC-3 born-red: the
// event stream tears during the compaction — counted and typed, never
// silently swallowed.
func TestBornRed_StreamErrorAtCompactionEdge(t *testing.T) {
	const token = "B5-TOKEN-TEAR"
	script := tinyCompaction()
	script.streamErr = &session.Error{Code: "stream_error", Message: "scripted envelope tear at the compaction edge"}
	h := newScriptedHarness(SchedulingServerSideQueue, withProbeToken(token), withCompactScript(script))
	rep := runCompactionCompletion(context.Background(), h, fastWindows(scriptedSuiteConfig(token)))

	red := rep.Red()
	require.Contains(t, redArms(red), "events", "the torn stream must RED the events arm:\n%s", rep.Dump())
	require.Contains(t, redDetail(red, "events"), "envelope tear", "the failure names the IC-3 class")
}

// ---------------------------------------------------------------------------
// the runner's guards
// ---------------------------------------------------------------------------

// TestBornRed_TurnNeverGoesLive is the scheduled-shape born-red: the
// busy turn never goes live within the busy window — the scheduled
// shape is a BUSY-session compact, so the arm REDS naming the observed
// status (and still accounts the turn's own settle — never a dangling
// goroutine's silence).
func TestBornRed_TurnNeverGoesLive(t *testing.T) {
	const token = "B5-TOKEN-SLOWSTART"
	h := newScriptedHarness(SchedulingScheduledAtBoundary, withProbeToken(token), withStartLag(600*time.Millisecond))
	cfg := fastWindows(scriptedSuiteConfig(token))
	cfg.BusyWindow = 150 * time.Millisecond // expires before the lagged turn goes live
	rep := runCompactionCompletion(context.Background(), h, cfg)

	red := rep.Red()
	require.Contains(t, redArms(red), "scheduled", "the never-live turn must RED the scheduled arm:\n%s", rep.Dump())
	detail := redDetail(red, "scheduled")
	require.Contains(t, detail, "never went live", "the failure names the missed live transition")
	require.Contains(t, detail, `"idle"`, "the failure reports the observed status")
	// the lagged turn's own settle is still accounted — no dangling silence:
	// the settle arm lands an OK finding (the turn settled, late), while the
	// scheduled arm above carries the RED.
	var settleOK bool
	for _, f := range rep.Findings {
		if f.Arm == "scheduled.settle" && f.OK {
			settleOK = true
		}
	}
	require.True(t, settleOK, "the lagged turn's own settle must be accounted (an OK finding), never dangled:\n%s", rep.Dump())
}

// TestScriptedHarness_CompactFloorRefusal_TypedSkip pins the typed
// refusal classification (the 2026-12-19 rev-2 re-run's live shape):
// the compact verb answering the harness's OWN floor refusal verbatim
// ("Nothing to compact (session too small)" — the benign family the
// production mapping turns into silent success) with no compaction
// started means the completion evidence is absent BY THE VERDICT, not
// lost — the run carries the refusal (the ENTRY SKIPs naming it) and
// the completion-family arms do NOT red the same fact three times
// (IC-5's started-but-unfinished red is a different class). Born-red:
// pre-classification this exact script red'd completion/events.start/
// events.end/completion.record — the lost-compaction masquerade.
func TestScriptedHarness_CompactFloorRefusal_TypedSkip(t *testing.T) {
	const verdict = "Nothing to compact (session too small)"
	h := newScriptedHarness(SchedulingScheduledAtBoundary,
		withProbeToken("B5-TOKEN-REFUSAL"),
		withFloorRefusal(verdict))
	cfg := fastWindows(scriptedSuiteConfig("B5-TOKEN-REFUSAL"))
	rep := runCompactionCompletion(context.Background(), h, cfg)

	require.Equal(t, verdict, rep.Refusal, "the run must carry the harness's own refusal verdict verbatim (the ENTRY's typed-skip decision)")
	require.Empty(t, rep.Red(), "the refusal class carries NO red — the completion-family arms do not re-red the verdict's absence (IC-5 is the started-but-unfinished class):\n%s", rep.Dump())
	var completionOK bool
	for _, f := range rep.Findings {
		if f.Arm == "completion" && f.OK && strings.Contains(f.Detail, "TYPED REFUSAL") {
			completionOK = true
		}
	}
	require.True(t, completionOK, "the completion finding must name the typed refusal:\n%s", rep.Dump())
}

// TestCompactionRefusalKeepsOtherArmsRed pins the refusal SKIP's red
// contract (the 2026-12-20 review round 1): a refusal run still lands
// the non-completion reds (the suite gates only the completion family
// behind rep.Refusal — events/coherence/fire/history reds ride
// through), and the ENTRY's red-first decision must never green-skip
// over one. Born-red: the pre-fix entry issued the Skipf before the
// red loop, so a floor refusal co-occurring with a coherence red
// green-skipped the leg with the red hidden — the skip message's "the
// other arms held" was an assertion in a string, not an enforced one.
func TestCompactionRefusalKeepsOtherArmsRed(t *testing.T) {
	const verdict = "Nothing to compact (session too small)"
	h := newScriptedHarness(SchedulingScheduledAtBoundary,
		withProbeToken("B5-TOKEN-REFUSAL-RED"),
		withFloorRefusal(verdict),
		withProbeFailure(errors.New("the post-compaction probe turn failed typed (scripted)")))
	cfg := fastWindows(scriptedSuiteConfig("B5-TOKEN-REFUSAL-RED"))
	rep := runCompactionCompletion(context.Background(), h, cfg)

	require.Equal(t, verdict, rep.Refusal, "the run carries the harness's own refusal verdict verbatim")
	reds := rep.Red()
	require.NotEmpty(t, reds,
		"a refusal run's non-completion reds still land — the coherence arm's typed failure is never hidden by the refusal class:\n%s", rep.Dump())
	require.Contains(t, redArms(reds), "coherence",
		"the failing continuation probe is the red that must survive the refusal:\n%s", rep.Dump())

	// The ENTRY's decision: the reds surface FIRST and the skip is
	// WITHHELD while any red stands — the co-occurrence is reported,
	// never green-skipped.
	entryReds, refusalSkip := realLegEntryRefusal(rep)
	require.NotEmpty(t, entryReds, "the entry's reds are the run's reds — none dropped at the decision")
	require.False(t, refusalSkip, "the refusal SKIP is withheld on a red run — a Skipf over a red would hide it")

	// The clean refusal run (zero reds) is still the typed SKIP the
	// entry grants — the red-first decision only withholds on reds.
	clean := newScriptedHarness(SchedulingScheduledAtBoundary,
		withProbeToken("B5-TOKEN-REFUSAL"),
		withFloorRefusal(verdict))
	cleanRep := runCompactionCompletion(context.Background(), clean, fastWindows(scriptedSuiteConfig("B5-TOKEN-REFUSAL")))
	require.Empty(t, cleanRep.Red(), "the clean refusal run reds nothing:\n%s", cleanRep.Dump())
	_, cleanSkip := realLegEntryRefusal(cleanRep)
	require.True(t, cleanSkip, "a clean refusal run is the typed SKIP the entry grants (the other arms held — enforced, not asserted)")
}

// TestRunner_UnknownWitnessRefusedLoudly: a driver whose declared
// compaction.scheduling witness is not in the registry is refused
// before ANY arm runs — the suite reads declarations, never guesses.
func TestRunner_UnknownWitnessRefusedLoudly(t *testing.T) {
	h := newScriptedHarness("banana")
	rep := runCompactionCompletion(context.Background(), h, scriptedSuiteConfig("B5-TOKEN-X"))
	red := rep.Red()
	require.NotEmpty(t, red, "an undeclared witness must RED")
	require.Equal(t, "handle", red[0].Arm)
	require.Contains(t, red[0].Detail, compactionSchedulingFlag, "the refusal names the flag")
	require.Contains(t, red[0].Detail, "banana", "the refusal names the offending witness")
	// no session was spawned — the refusal precedes any driving
	require.Empty(t, rep.SessionID)
}

// TestSkipShape_MissingCredentialsAreNamed pins §5 rule 5's loud-skip
// shape: each missing LLM_* credential is NAMED in the skip (the
// local/test.sh pattern, fallback names included); a fully-credentialed
// pod resolves no skip.
func TestSkipShape_MissingCredentialsAreNamed(t *testing.T) {
	handle := declaredHandles()[0] // opencode — the pod default
	base := map[string]string{
		"LLM_BASE_URL":  "http://llm.example/v1",
		"LLM_API_KEY":   "k",
		"LLM_MODEL":     "m",
		envSeamPassword: "pw",
	}
	getenv := func(m map[string]string) func(string) string {
		return func(k string) string { return m[k] }
	}
	require.Nil(t, realLegSkip(handle, getenv(base)), "a fully-credentialed pod runs the leg")

	for _, drop := range []string{"LLM_BASE_URL", "LLM_API_KEY", "LLM_MODEL"} {
		m := map[string]string{}
		for k, v := range base {
			if k != drop {
				m[k] = v
			}
		}
		skip := realLegSkip(handle, getenv(m))
		require.NotNil(t, skip, "%s missing: the leg must skip", drop)
		require.Contains(t, skip.Reason, drop, "the skip must NAME the missing credential %s", drop)
	}

	all := map[string]string{envSeamPassword: "pw"}
	skip := realLegSkip(handle, getenv(all))
	require.NotNil(t, skip)
	for _, cred := range []string{"LLM_BASE_URL", "LLM_API_KEY", "LLM_MODEL"} {
		require.Contains(t, skip.Reason, cred, "the all-missing skip names EVERY credential")
	}
}

// TestSkipShape_HarnessMismatchIsNamed pins the #2175 wrong-arm guard's
// skip shape: the pod seam serves ONE harness per pod — a leg whose
// handle is not the pod's harness skips naming the env knob and both
// values, never probing with the wrong arm.
func TestSkipShape_HarnessMismatchIsNamed(t *testing.T) {
	pi := declaredHandles()[1]
	getenv := func(k string) string {
		switch k {
		case agentd.EnvAgentdHarness:
			return string(agent.AgentTypeOpenCode)
		case "LLM_BASE_URL":
			return "http://llm.example/v1"
		case "LLM_API_KEY":
			return "k"
		case "LLM_MODEL":
			return "m"
		case envSeamPassword:
			return "pw"
		}
		return ""
	}
	skip := realLegSkip(pi, getenv)
	require.NotNil(t, skip, "the pi leg must skip on an opencode pod")
	require.Contains(t, skip.Reason, agentd.EnvAgentdHarness, "the skip names the knob")
	require.Contains(t, skip.Reason, string(agent.AgentTypePi), "the skip names the refused leg's harness")

	// the unset encoding means opencode — the pi leg skips there too
	unset := func(k string) string {
		if k == agentd.EnvAgentdHarness {
			return ""
		}
		return getenv(k)
	}
	skip = realLegSkip(pi, unset)
	require.NotNil(t, skip)
	require.Contains(t, skip.Reason, "absent = opencode", "the skip states the mixed-fleet encoding")

	// and the opencode leg on the same (unset/opencode) pod passes the harness check
	oc := declaredHandles()[0]
	require.Nil(t, realLegSkip(oc, unset), "the opencode leg runs on the default-harness pod")
}

// TestHandle_UnknownDeclarationsRefusedLoudly pins the flag-off /
// degenerate-declaration refusal: an unknown scheduling witness names
// the flag; an unknown harness id names the registry.
func TestHandle_UnknownDeclarationsRefusedLoudly(t *testing.T) {
	h := harnessHandle{ID: agent.AgentTypePi, Scheduling: "banana"}
	err := h.validate()
	require.Error(t, err)
	require.Contains(t, err.Error(), compactionSchedulingFlag, "the refusal names the flag")

	h2 := harnessHandle{ID: agent.AgentType("third"), Scheduling: SchedulingServerSideQueue}
	err = h2.validate()
	require.Error(t, err)
	require.Contains(t, err.Error(), "registry", "the refusal names the ONE registry")
}

// TestHandle_DeclaredWitnessesMatchTheRegistry pins the harness ×
// witness table against the contract's §1.3 registry rows and against
// the ONE harness registry's coverage: both in-tree harnesses, each
// with its declared compaction.scheduling witness.
func TestHandle_DeclaredWitnessesMatchTheRegistry(t *testing.T) {
	handles := declaredHandles()
	require.Len(t, handles, 2)
	seen := map[agent.AgentType]string{}
	for _, h := range handles {
		require.NoError(t, h.validate())
		seen[h.ID] = h.Scheduling
	}
	require.Equal(t, SchedulingServerSideQueue, seen[agent.AgentTypeOpenCode],
		"opencode declares server_side_queue (§1.3: the summarize route queues server-side; the promise keeps itself)")
	require.Equal(t, SchedulingScheduledAtBoundary, seen[agent.AgentTypePi],
		"pi declares scheduled_at_boundary (§1.3: the boundary watcher answers scheduled; the promise is real)")
	for _, spec := range agent.KnownHarnesses() {
		require.Contains(t, seen, spec.Type, "every REGISTERED harness must be covered by the suite's handle table")
	}
}

// TestRealDrivers_DeclareTheirHandleWitness pins the real drivers'
// construction + declarations offline: each handle builds a driver
// whose harness id and declared witness match the handle. The opencode
// constructor's capability probe is answered by a local 2.x fake
// (/api/info → {"version":"2.4.5"}; opencode 1.x is refused at
// construction).
func TestRealDrivers_DeclareTheirHandleWitness(t *testing.T) {
	seam := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/api/info" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"version":"2.4.5"}`))
			return
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(seam.Close)
	for _, h := range declaredHandles() {
		require.NoError(t, h.validate())
		d, err := h.NewDriver(context.Background(), realLegEnv{SeamURL: seam.URL, SeamPassword: "x"})
		require.NoError(t, err, "the driver constructor must build against a 2.x seam")
		require.Equal(t, string(h.ID), d.Harness())
		require.Equal(t, h.Scheduling, d.Scheduling())
		require.NoError(t, validateSchedulingValue(d.Scheduling()))
	}
}

// ---------------------------------------------------------------------------
// the thresholds the config carries
// ---------------------------------------------------------------------------

// TestSuiteConfig_BoundsAreParameterized pins §5 rule 6's shape: the
// real config's completion window is SIZED TO THE SUMMARIZATION TURN —
// the production compact call budget is the floor, never a probe-sized
// window (the 2026-12-11 incident's pinned failure).
func TestSuiteConfig_BoundsAreParameterized(t *testing.T) {
	cfg := realSuiteConfig()
	require.Greater(t, cfg.CompletionWindow, cfg.PollInterval)
	require.Greater(t, cfg.WallBudget, cfg.CompletionWindow, "the wall budget outlives the completion window")
	require.Greater(t, cfg.MaxFillTurns, 0)
	require.NotEmpty(t, cfg.ProbeToken)
	// the marker scheme the accounting arms key on
	for i := 0; i < 2; i++ {
		require.Contains(t, cfg.Filler(i), fillMarker(i), "the real Filler embeds the accounting markers")
	}
	require.Contains(t, cfg.BusyPrompt, busyMarker, "the real BusyPrompt embeds its accounting marker")

	scfg := scriptedSuiteConfig("T")
	require.Contains(t, scfg.Filler(0), fillMarker(0))
	require.Contains(t, scfg.BusyPrompt, busyMarker)
	require.Contains(t, scfg.ProbeQuestion, probeQuestionMarker, "the scripted probe question keys the scripted harness's coherent answer")
	require.True(t, strings.Contains(scfg.Filler(0), "T"), "the filler plants the probe token")
}
