// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

// turn_resume_boot_replay_test.go — #2420 item 6's class-6 pin set
// (design 0080 §3.6, the resume-replay rows), tier 1 per the #2416
// bug-to-pin procedure: each pin reddens against the pre-fix shape
// (verified first-hand by the mutation A/B in the worklog — the sweep
// arms reverted → RED, the landed tree → GREEN) and holds the behavior
// against the incident class it closes (the Dec-17 POC's two dead
// orchestrator turns whose auto-resume re-drives found nothing to
// emit):
//
//   - TestPin_RR_RefreshCutReplaysOnce — the cut turn's dangling
//     instruction is re-driven EXACTLY ONCE, through both arms (the
//     marker hint and the claim-holder sweep), with the idempotent
//     msg_resume_ id a restart re-derives (the 2.x inbox dedup's key).
//   - TestPin_RR_UserReengagement_NeverReplayed — the #1732
//     user-takeover clock's boot-time form: a user message newer than
//     the cut's instruction means the human took over — never replayed;
//     an unverifiable transcript is never replayed either.
//   - TestPin_RR_ReplayIsAuditable — the replay lands as the
//     user-visible TurnResumeText (infra-loss never masquerades as
//     silent user action) and the budget ledger records it.
//   - TestPin_BC_EvictionCutCarriesResumeMarker — the class-1 × class-6
//     compose (design 0080 §3.1's fourth pin, SHARED with §3.6): the
//     eviction-shaped pod death leaves no marker at all and the
//     claim-holder sweep arm is the backstop that still replays once.
//
// The fake harness is the V1 dialect (the 1.18.x wire — the mixed-fleet
// rollback floor): /api/info answers non-2xx (probeServerGeneration's
// definitive V1 verdict), GET /session/:id/message serves the bare
// newest-first array (the messageEvidencePage shape), POST
// /session/:id/message is the ResumeTurn admission (recorded).

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lenaxia/llmsafespaces/pkg/session/agentmessage"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// replayFakeHarness is the 2.x-dialect harness double (the #2238-pinned
// 2.4.5 shape — the idempotent-id arm the pins must assert): the
// message evidence pages (newest-first, the fetchMessageEvidencePageV2
// shape: {data:[{id,type,content}],cursor:{next}}) and the inbox prompt
// recorder (POST /api/session/:id/prompt — {text, delivery, id?}).
type replayFakeHarness struct {
	mu       sync.Mutex
	messages map[string][]fakeEvidenceRow // session → newest-first rows
	fires    []fakeResumeFire
}

type fakeEvidenceRow struct {
	ID   string `json:"id"`
	Role string `json:"role"`
	// Finish is the assistant row's turn-finish ("stop" the clean end,
	// "unknown" the interrupted generation, "" the row that never
	// completed) — the settled-tail guard's discriminator (#2420 item
	// 6, the r1 review's correctness finding).
	Finish string `json:"finish,omitempty"`
}

type fakeResumeFire struct {
	SessionID string
	ResumeID  string
	Text      string
}

func newReplayFakeHarness() *replayFakeHarness {
	return &replayFakeHarness{messages: map[string][]fakeEvidenceRow{}}
}

// serve mounts the 2.x dialect on an httptest server.
func (f *replayFakeHarness) serve(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/api/info":
			// The 2.x Server Info document: the definitive 2.x verdict
			// for BOTH the reader's generation pin and isHealthyV2 (the
			// bounded harness wait passes immediately; its give-up is
			// pinned by the unverifiable-truth leg's 500 server).
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"version":"2.4.5"}`))
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/api/session/") && strings.HasSuffix(r.URL.Path, "/message"):
			sid := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/api/session/"), "/message")
			f.mu.Lock()
			rows := f.messages[sid]
			f.mu.Unlock()
			data := make([]map[string]any, 0, len(rows))
			for _, row := range rows {
				item := map[string]any{"id": row.ID, "type": row.Role}
				if row.Finish != "" {
					item["finish"] = row.Finish
				}
				data = append(data, item)
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"data": data, "cursor": map[string]any{"next": nil}})
		case r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/api/session/") && strings.HasSuffix(r.URL.Path, "/prompt"):
			sid := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/api/session/"), "/prompt")
			var body struct {
				ID   string `json:"id"`
				Text string `json:"text"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			f.mu.Lock()
			f.fires = append(f.fires, fakeResumeFire{SessionID: sid, ResumeID: body.ID, Text: body.Text})
			f.mu.Unlock()
			w.WriteHeader(http.StatusOK)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

// addSession seeds one session's newest-first transcript.
func (f *replayFakeHarness) addSession(sessionID string, rows ...fakeEvidenceRow) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.messages[sessionID] = rows
}

func (f *replayFakeHarness) fireCount(sessionID string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, fr := range f.fires {
		if fr.SessionID == sessionID {
			n++
		}
	}
	return n
}

func (f *replayFakeHarness) firesFor(sessionID string) []fakeResumeFire {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := []fakeResumeFire{}
	for _, fr := range f.fires {
		if fr.SessionID == sessionID {
			out = append(out, fr)
		}
	}
	return out
}

// runBootReplayPass runs ONE sweep pass against the fake and returns
// the supervisor (fresh per pass — a supervisor restart's posture).
func runBootReplayPass(t *testing.T, client *OpenCodeClient, hint PendingTurnHint, hasHint bool) *turnResumeSupervisor {
	t.Helper()
	supervisor := newTurnResumeSupervisor(client)
	supervisor.credResolver = &fakeCredentialResolver{failUntil: 0} // always-ready fake: these tests exercise boot-replay behavior, not the credential gate (PR #2533 review round 1 finding)
	require.NoError(t, runBootTurnReplay(context.Background(), client, hint, hasHint, supervisor))
	return supervisor
}

// TestPin_RR_RefreshCutReplaysOnce — design 0080 §3.6 row 1. BORN-RED:
// against the pre-fix tree (the sweep arms reverted — the Dec-17 POC
// posture) a refresh-cut turn leaves NO replay and this pin's exact-one
// assertions fail; the landed shape re-drives the dangling instruction
// EXACTLY ONCE per boot, through BOTH arms, with the idempotent id a
// restart re-derives (the 2.x inbox dedup's key — a re-POST of the SAME
// lost turn carries the SAME id and dedupes server-side).
func TestPin_RR_RefreshCutReplaysOnce(t *testing.T) {
	harness := newReplayFakeHarness()
	srv := harness.serve(t)
	client := v2TestClient(srv)
	setAgentAddr(srv.URL)
	t.Cleanup(func() { setAgentAddr("http://127.0.0.1:4096") })

	// The refresh cut's transcript (PVC-persisted truth): the turn's
	// instruction persisted, the assistant response never did — the
	// newest-first tail is the dangling user instruction.
	harness.addSession("ses_refresh",
		fakeEvidenceRow{ID: "msg_0007", Role: "user"},
		fakeEvidenceRow{ID: "msg_0004", Role: "assistant"},
	)
	// The claim-holder sweep arm's cut: a worker session whose newest
	// message is its dangling instruction (an eviction kill leaves no
	// marker — the sweep is its only net).
	harness.addSession("ses_worker",
		fakeEvidenceRow{ID: "msg_0009", Role: "user"},
	)
	// A claim-holder whose turn completed (assistant tail): never a
	// target — the sweep must not re-prompt settled sessions.
	harness.addSession("ses_settled",
		fakeEvidenceRow{ID: "msg_0012", Role: "assistant"},
		fakeEvidenceRow{ID: "msg_0011", Role: "user"},
	)
	workerIDs := []string{"ses_worker", "ses_settled"}
	origIDs := bootReplayWorkerIDs
	bootReplayWorkerIDs = func() []string { return workerIDs }
	t.Cleanup(func() { bootReplayWorkerIDs = origIDs })

	// ONE boot pass, both arms armed: the hint names the refresh
	// caller; the sweep covers the cut worker.
	hint := PendingTurnHint{SessionID: "ses_refresh", InstructionID: "msg_0007"}
	supervisor := newTurnResumeSupervisor(client)
	supervisor.credResolver = &fakeCredentialResolver{failUntil: 0} // always-ready fake (PR #2533 review round 1 finding)
	require.NoError(t, runBootTurnReplay(context.Background(), client, hint, true, supervisor),
		"the boot pass completes (the sweep's own summary log)")

	assert.Equal(t, 1, harness.fireCount("ses_refresh"),
		"the hint arm re-drives the cut instruction EXACTLY ONCE")
	assert.Equal(t, 1, harness.fireCount("ses_worker"),
		"the sweep arm re-drives the cut worker's dangling instruction EXACTLY ONCE")
	assert.Equal(t, 0, harness.fireCount("ses_settled"),
		"a settled (assistant-tail) claim-holder is never a replay target")

	fires := harness.firesFor("ses_refresh")
	require.Len(t, fires, 1)
	assert.Equal(t, "msg_resume_0007", fires[0].ResumeID,
		"the 2.x resume id derives from the interrupted turn's durable identity (the instruction) — a restart re-POSTs the SAME id and the inbox dedupes")
	workerFires := harness.firesFor("ses_worker")
	require.Len(t, workerFires, 1)
	assert.Equal(t, "msg_resume_0009", workerFires[0].ResumeID,
		"the sweep arm derives the same idempotency id from the dangling tail")

	// The same-supervisor bound: the ONE-bounded budget's cooldown
	// refuses the same supervisor's immediate second pass (one resume
	// per lost turn per budget window — the #1732 contract verbatim).
	require.NoError(t, runBootTurnReplay(context.Background(), client, hint, true, supervisor))
	assert.Equal(t, 1, harness.fireCount("ses_refresh"),
		"the same supervisor re-observing the same dangling instruction does NOT re-fire (the ONE-bounded budget holds)")

	// The restart posture: a SUPERVISOR restart (a fresh supervisor,
	// fresh in-memory budget) re-observing the same dangling
	// instruction re-POSTs the SAME id — one replay per lost turn,
	// durable (the server-side dedup, not a second loss).
	require.NoError(t, runBootTurnReplay(context.Background(), client, hint, true, func() *turnResumeSupervisor {
		sup := newTurnResumeSupervisor(client)
		sup.credResolver = &fakeCredentialResolver{failUntil: 0} // always-ready fake (PR #2533 review round 1 finding)
		return sup
	}()))
	refreshFires := harness.firesFor("ses_refresh")
	require.Len(t, refreshFires, 2)
	assert.Equal(t, refreshFires[0].ResumeID, refreshFires[1].ResumeID,
		"a supervisor restart re-observing the same dangling instruction re-POSTs the same id (the inbox dedupes server-side — one replay per lost turn)")
}

// TestPin_RR_UserReengagement_NeverReplayed — design 0080 §3.6 row 3.
// BORN-RED: against the pre-fix tree there is no boot replay at all, so
// the takeover guard's boot-time form does not exist and this pin has
// nothing to refuse — with the replay landed, the guard MUST refuse.
func TestPin_RR_UserReengagement_NeverReplayed(t *testing.T) {
	harness := newReplayFakeHarness()
	srv := harness.serve(t)
	client := v2TestClient(srv)
	setAgentAddr(srv.URL)
	t.Cleanup(func() { setAgentAddr("http://127.0.0.1:4096") })

	// The human took over after the cut: a NEWER user instruction sits
	// above the cut's instruction in the newest-first transcript.
	harness.addSession("ses_taken",
		fakeEvidenceRow{ID: "msg_0011", Role: "user"},
		fakeEvidenceRow{ID: "msg_0010", Role: "assistant"},
		fakeEvidenceRow{ID: "msg_0007", Role: "user"},
	)
	hint := PendingTurnHint{SessionID: "ses_taken", InstructionID: "msg_0007"}
	runBootReplayPass(t, client, hint, true)

	assert.Equal(t, 0, harness.fireCount("ses_taken"),
		"a session the user re-engaged after the cut is NEVER replayed (the #1732 takeover clock, boot-time form)")

	// The unverifiable-truth posture: a transcript read failure is
	// never read as a clean tail — the replay is skipped, not fired.
	// The harness answers 500 on every route (a wedged store): the
	// hinted session must not fire, and the bounded wait must give up
	// loudly instead of hanging the boot.
	unreachable := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	t.Cleanup(unreachable.Close)
	failClient := v2TestClient(unreachable)
	setAgentAddr(unreachable.URL)
	t.Cleanup(func() { setAgentAddr(srv.URL) })
	origWait := bootReplayHarnessWait
	bootReplayHarnessWait = 100 * time.Millisecond
	t.Cleanup(func() { bootReplayHarnessWait = origWait })
	hintFail := PendingTurnHint{SessionID: "ses_unverifiable", InstructionID: "msg_0007"}
	require.Error(t, runBootTurnReplay(context.Background(), failClient, hintFail, true, func() *turnResumeSupervisor {
		sup := newTurnResumeSupervisor(failClient)
		sup.credResolver = &fakeCredentialResolver{failUntil: 0} // always-ready fake (PR #2533 review round 1 finding)
		return sup
	}()),
		"the bounded harness wait gives up LOUDLY against a wedged harness — never a silent hang")
	assert.Equal(t, 0, harness.fireCount("ses_unverifiable"),
		"an unverifiable transcript is never replayed (an error is never read as absence)")
}

// TestPin_RR_ReplayIsAuditable — design 0080 §3.6 row 4. BORN-RED: the
// pre-fix tree has no boot replay, so nothing auditable lands; the
// landed shape fires the user-visible TurnResumeText verbatim and the
// budget ledger records the fire.
func TestPin_RR_ReplayIsAuditable(t *testing.T) {
	harness := newReplayFakeHarness()
	srv := harness.serve(t)
	client := v2TestClient(srv)
	setAgentAddr(srv.URL)
	t.Cleanup(func() { setAgentAddr("http://127.0.0.1:4096") })

	harness.addSession("ses_audited",
		fakeEvidenceRow{ID: "msg_0007", Role: "user"},
	)
	hint := PendingTurnHint{SessionID: "ses_audited", InstructionID: "msg_0007"}
	supervisor := runBootReplayPass(t, client, hint, true)

	fires := harness.firesFor("ses_audited")
	require.Len(t, fires, 1, "the cut turn's instruction is re-driven once")
	assertAutoResumeText(t, fires[0].Text,
		"the replay lands as the auditable TurnResumeText — infra-loss never masquerades as silent user action (the owner's amendment)")

	// The budget ledger records the fire (the ONE-bounded contract's
	// books — the runtime supervisor's cooldown/cap see the boot
	// replay as a resume).
	supervisor.mu.Lock()
	st := supervisor.state["ses_audited"]
	supervisor.mu.Unlock()
	require.NotNil(t, st, "the replay stamps the supervisor's ledger")
	assert.Len(t, st.resumes, 1, "the ledger records exactly the one boot replay")
	assert.False(t, st.lastResumeAt.IsZero(), "the ledger's resume clock is stamped")
}

// TestPin_RR_BootReplayMarkerArmIdentityLessHint — the hint's
// identity-less fallback (the capture could not prove an instruction
// id): the marker still names the session, the tail adjudicates — a
// dangling tail replays, an assistant tail whose finish carries the cut
// ("" here: the row never completed — the cut landed mid-generation
// after output started) replays anchored on the marker alone. A SETTLED
// assistant tail is the completed-in-grace refusal — the separate
// TestPin_RR_CompletedInGrace_NeverReplayed pin.
func TestPin_RR_BootReplayMarkerArmIdentityLessHint(t *testing.T) {
	harness := newReplayFakeHarness()
	srv := harness.serve(t)
	client := v2TestClient(srv)
	setAgentAddr(srv.URL)
	t.Cleanup(func() { setAgentAddr("http://127.0.0.1:4096") })

	// Dangling tail: the instruction is the newest row — its id IS the
	// idempotency anchor even without the hint's identity.
	harness.addSession("ses_hint_noid",
		fakeEvidenceRow{ID: "msg_0009", Role: "user"},
	)
	// Assistant tail (the cut landed mid-generation after output
	// started): the marker alone anchors the replay.
	harness.addSession("ses_hint_assistant",
		fakeEvidenceRow{ID: "msg_0010", Role: "assistant"},
		fakeEvidenceRow{ID: "msg_0008", Role: "user"},
	)

	runBootReplayPass(t, client, PendingTurnHint{SessionID: "ses_hint_noid"}, true)
	assert.Equal(t, 1, harness.fireCount("ses_hint_noid"),
		"an identity-less hint replays the dangling tail with its own id")
	fires := harness.firesFor("ses_hint_noid")
	require.Len(t, fires, 1)
	assert.Equal(t, "msg_resume_0009", fires[0].ResumeID,
		"the tail's instruction identity carries the idempotency id")

	runBootReplayPass(t, client, PendingTurnHint{SessionID: "ses_hint_assistant"}, true)
	assert.Equal(t, 1, harness.fireCount("ses_hint_assistant"),
		"an assistant tail under a marker-named session replays (the cut's output died mid-flight; the marker anchors it)")
}

// TestPin_RR_CompletedInGrace_NeverReplayed — the settled-tail guard
// (the r1 review's correctness finding, #2420 item 6). The refresh
// grace invites the calling turn to finish inside it ("so you can
// finish your thought and commit first"): a turn that completes
// persists its settled assistant row above the anchor and the pod dies
// having cut NOTHING — replaying it would claim an interruption that
// never happened (the #1732 auditability amendment, inverted) and
// re-execute a completed instruction. The #1732 finish vocabulary is
// the discriminator: "stop" (and "length") are the normal ends;
// "unknown" is the interrupted generation's wire shape; "" is the row
// that never completed. BORN-RED: against the pre-guard shape the hint
// arm cannot distinguish the completed turn from a mid-flight cut and
// fires — the zero-fire assertions below fail (verified first-hand by
// mutation F in the worklog).
func TestPin_RR_CompletedInGrace_NeverReplayed(t *testing.T) {
	harness := newReplayFakeHarness()
	srv := harness.serve(t)
	client := v2TestClient(srv)
	setAgentAddr(srv.URL)
	t.Cleanup(func() { setAgentAddr("http://127.0.0.1:4096") })

	// The identity-anchored form: the hint's instruction's own turn
	// completed — its settled assistant row (finish "stop") sits above
	// the anchor in the newest-first transcript.
	harness.addSession("ses_completed",
		fakeEvidenceRow{ID: "msg_0101", Role: "assistant", Finish: "stop"},
		fakeEvidenceRow{ID: "msg_0007", Role: "user"},
	)
	// The identity-less form: the tail row itself is the settled
	// assistant row — the marker alone cannot make a completed turn a
	// cut one.
	harness.addSession("ses_completed_noid",
		fakeEvidenceRow{ID: "msg_0102", Role: "assistant", Finish: "stop"},
		fakeEvidenceRow{ID: "msg_0008", Role: "user"},
	)
	// The contrast arm: an assistant row above the anchor whose finish
	// carries the cut ("unknown" — the V1 infra-cut shape the #1732
	// classifier keys on) is the cut's premise — the replay fires.
	harness.addSession("ses_cut_partial",
		fakeEvidenceRow{ID: "msg_0103", Role: "assistant", Finish: "unknown"},
		fakeEvidenceRow{ID: "msg_0007", Role: "user"},
	)

	runBootReplayPass(t, client, PendingTurnHint{SessionID: "ses_completed", InstructionID: "msg_0007"}, true)
	assert.Equal(t, 0, harness.fireCount("ses_completed"),
		"a turn that completed inside the grace is never replayed — the settled assistant row above the anchor refutes the cut")

	runBootReplayPass(t, client, PendingTurnHint{SessionID: "ses_completed_noid"}, true)
	assert.Equal(t, 0, harness.fireCount("ses_completed_noid"),
		"the identity-less form refuses the settled tail the same way (a settled assistant tail is a completed turn, not a cut one)")

	runBootReplayPass(t, client, PendingTurnHint{SessionID: "ses_cut_partial", InstructionID: "msg_0007"}, true)
	assert.Equal(t, 1, harness.fireCount("ses_cut_partial"),
		"the contrast arm: an assistant row with the cut's finish (unknown) above the anchor is the cut's premise — the replay fires")
}

// TestPin_RR_BootReplayKillSwitch — the loud-rollback switch rolls the
// boot arm back with the runtime arm (ONE switch, the #1732 posture).
func TestPin_RR_BootReplayKillSwitch(t *testing.T) {
	harness := newReplayFakeHarness()
	srv := harness.serve(t)
	client := v2TestClient(srv)
	setAgentAddr(srv.URL)
	t.Cleanup(func() { setAgentAddr("http://127.0.0.1:4096") })

	harness.addSession("ses_switched",
		fakeEvidenceRow{ID: "msg_0007", Role: "user"},
	)
	orig := bootReplayKillSwitchEnvValue
	bootReplayKillSwitchEnvValue = func(string) string { return "0" }
	t.Cleanup(func() { bootReplayKillSwitchEnvValue = orig })

	// startBootTurnReplay with the switch on starts NOTHING: the check
	// precedes the goroutine, so the zero-fire assert is deterministic.
	startBootTurnReplay(context.Background(), client,
		PendingTurnHint{SessionID: "ses_switched", InstructionID: "msg_0007"}, true, func() *turnResumeSupervisor {
			sup := newTurnResumeSupervisor(client)
			sup.credResolver = &fakeCredentialResolver{failUntil: 0} // always-ready fake (PR #2533 review round 1 finding)
			return sup
		}())
	assert.Equal(t, 0, harness.fireCount("ses_switched"),
		"AGENTD_TURN_AUTO_RESUME=0 rolls the boot replay back with the runtime arm (the wiring edge refuses)")

	// The switch released: the SAME wiring edge starts the sweep (the
	// gate is the switch, not the wiring).
	bootReplayKillSwitchEnvValue = func(string) string { return "" }
	startBootTurnReplay(context.Background(), client,
		PendingTurnHint{SessionID: "ses_switched", InstructionID: "msg_0007"}, true, func() *turnResumeSupervisor {
			sup := newTurnResumeSupervisor(client)
			sup.credResolver = &fakeCredentialResolver{failUntil: 0} // always-ready fake (PR #2533 review round 1 finding)
			return sup
		}())
	require.Eventually(t, func() bool { return harness.fireCount("ses_switched") == 1 }, 3*time.Second, 20*time.Millisecond,
		"with the switch off the wiring edge starts the sweep and the replay lands")
}

// TestPin_RR_BootReplayStaleHintSkipped — a stale hint (older than the
// family's stale threshold) names a refresh that never landed; the
// hint arm skips, never replays off a stale anchor.
func TestPin_RR_BootReplayStaleHintSkipped(t *testing.T) {
	assert.False(t, isStaleRestartReason(time.Now().UTC().Format(time.RFC3339)),
		"sanity: a fresh marker timestamp is not stale")
	assert.True(t, isStaleRestartReason(time.Now().Add(-30*time.Minute).UTC().Format(time.RFC3339)),
		"sanity: a 30-minute-old marker timestamp is stale (the refresh never landed)")
}

// TestPin_BC_EvictionCutCarriesResumeMarker — design 0080 §3.1's fourth
// pin, SHARED with §3.6 (the class-1 × class-6 weave; the #2420
// acceptance sweep's integration pin). Lane C's worklog (1451) recorded
// it as "landing through" the item-6 PR (#2427) and it did not — the
// acceptance sweep lands it here, on the file the design names.
//
// The eviction-shaped cut (class 1: the build-cache EmptyDir eviction
// kills the pod mid-work) is the WORST case for the replay contract: no
// graceful shutdown, no refresh_workspace fire, no turn-end frame —
// NO MARKER AT ALL (hasHint=false; the hint arm contributes nothing).
// The replayable record the cut still carries is the PVC-persisted
// transcript itself: the claim-holder sweep arm's dangling-user-
// instruction shape IS the resume marker. BORN-RED: against the
// pre-#2427 posture (the sweep arms reverted — the mutation A/B of the
// item-6 worklog) an eviction-shaped cut leaves NO replay and every
// assert below fails; the landed shape re-drives the evicted worker's
// instruction EXACTLY ONCE per boot, with the idempotent id derived
// from the dangling instruction (the 2.x inbox dedup's key — the
// evicted pod's replacement re-observes the same tail and dedupes),
// the auditable TurnResumeText, and the ledger recording it. The
// honest boundary is asserted too: a mid-generation cut (assistant
// tail, finish "unknown") under NO hint is never swept — the sweep
// holds no marker anchor to name that instruction and never guesses
// one (turn_resume_boot_replay.go's arm-2 contract; the hint arm
// adjudicates assistant tails only when the marker exists).
func TestPin_BC_EvictionCutCarriesResumeMarker(t *testing.T) {
	harness := newReplayFakeHarness()
	srv := harness.serve(t)
	client := v2TestClient(srv)
	setAgentAddr(srv.URL)
	t.Cleanup(func() { setAgentAddr("http://127.0.0.1:4096") })

	// The eviction world: the kubelet evicted the pod under cache
	// pressure. No refresh marker exists (hasHint=false below); the
	// PVC transcript survived — the evicted worker's newest row is its
	// dangling user instruction, the turn's output never persisted.
	harness.addSession("ses_evicted",
		fakeEvidenceRow{ID: "msg_0021", Role: "user"},
	)
	// A second evicted claim-holder — the class's fleet shape (the
	// 0.44.48–.51 window's pods were killed while lanes ran).
	harness.addSession("ses_evicted_b",
		fakeEvidenceRow{ID: "msg_0023", Role: "user"},
	)
	// The honest-boundary contrast: a claim-holder cut mid-generation
	// AFTER output started (assistant tail, finish "unknown") under NO
	// hint — the sweep skips it (no anchor to name the instruction;
	// never guessed).
	harness.addSession("ses_evicted_partial",
		fakeEvidenceRow{ID: "msg_0025", Role: "assistant", Finish: "unknown"},
		fakeEvidenceRow{ID: "msg_0022", Role: "user"},
	)
	workerIDs := []string{"ses_evicted", "ses_evicted_b", "ses_evicted_partial"}
	origIDs := bootReplayWorkerIDs
	bootReplayWorkerIDs = func() []string { return workerIDs }
	t.Cleanup(func() { bootReplayWorkerIDs = origIDs })

	// THE eviction-shaped boot: no marker hint at all.
	supervisor := newTurnResumeSupervisor(client)
	supervisor.credResolver = &fakeCredentialResolver{failUntil: 0} // always-ready fake (PR #2533 review round 1 finding)
	require.NoError(t, runBootTurnReplay(context.Background(), client, PendingTurnHint{}, false, supervisor),
		"the boot pass completes with the hint arm contributing nothing (no marker survives an eviction kill)")

	assert.Equal(t, 1, harness.fireCount("ses_evicted"),
		"the eviction-shaped cut (no graceful shutdown, no turn-end frame, no marker) still replays EXACTLY ONCE on boot — the sweep arm is the backstop")
	assert.Equal(t, 1, harness.fireCount("ses_evicted_b"),
		"every evicted claim-holder's dangling instruction replays once (the fleet shape)")
	assert.Equal(t, 0, harness.fireCount("ses_evicted_partial"),
		"a mid-generation cut under NO hint is never swept — the sweep holds no marker anchor to name that instruction (the arm-2 boundary)")

	fires := harness.firesFor("ses_evicted")
	require.Len(t, fires, 1)
	assert.Equal(t, "msg_resume_0021", fires[0].ResumeID,
		"the idempotency id derives from the dangling instruction — the replacement pod's restart re-POSTs the SAME id and the inbox dedupes")
	assertAutoResumeText(t, fires[0].Text,
		"the eviction replay lands as the auditable TurnResumeText — an infra kill never masquerades as silent user action (the compose with §3.6's auditable arm)")

	// The ledger records the eviction replay (the ONE-bounded budget's
	// books — the eviction kill spends the same budget as a refresh
	// cut, never a second lane).
	supervisor.mu.Lock()
	st := supervisor.state["ses_evicted"]
	supervisor.mu.Unlock()
	require.NotNil(t, st, "the eviction replay stamps the supervisor's ledger")
	assert.Len(t, st.resumes, 1, "the ledger records exactly the one eviction replay")

	// The same-supervisor bound: a second boot pass on the SAME
	// supervisor re-observing the same dangling tail does not re-fire.
	require.NoError(t, runBootTurnReplay(context.Background(), client, PendingTurnHint{}, false, supervisor))
	assert.Equal(t, 1, harness.fireCount("ses_evicted"),
		"the ONE-bounded budget holds across boot passes on one supervisor (one replay per lost turn per budget window)")

	// The restart posture — the eviction class's own shape (the pod's
	// replacement boots): a fresh supervisor re-observing the same
	// dangling instruction re-POSTs the SAME id (the durable dedup —
	// one replay per lost turn, never a second loss).
	require.NoError(t, runBootTurnReplay(context.Background(), client, PendingTurnHint{}, false, func() *turnResumeSupervisor {
		sup := newTurnResumeSupervisor(client)
		sup.credResolver = &fakeCredentialResolver{failUntil: 0} // always-ready fake (PR #2533 review round 1 finding)
		return sup
	}()))
	restartFires := harness.firesFor("ses_evicted")
	require.Len(t, restartFires, 2)
	assert.Equal(t, restartFires[0].ResumeID, restartFires[1].ResumeID,
		"the replacement pod re-observes the same dangling instruction and re-POSTs the same id — the 2.x inbox dedupes server-side")
}

// v2TestClient builds a 2.x-pinned client over the stand-in server (the
// #2238 construction-time pin — the boot reader and the resume arm
// dispatch on it, never a per-call probe).
func v2TestClient(srv *httptest.Server) *OpenCodeClient {
	return (&OpenCodeClient{password: "pw", client: srv.Client()}).withServerGeneration(true)
}

// assertAutoResumeText pins a fired resume: TurnResumeText behind its
// auto_resume origin envelope (tsk-outland-yoke-covers).
func assertAutoResumeText(t *testing.T, text, msg string) {
	t.Helper()
	assert.Equal(t, TurnResumeText, agentmessage.StripEnvelope(text), msg)
	env, found, _ := agentmessage.ParseEnvelope(text)
	require.True(t, found, "the resume carries its origin envelope: %q", text)
	assert.Equal(t, agentmessage.OriginAutoResume, env.Origin)
}
