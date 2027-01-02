// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

// model_stamp_pin_test.go — the #2420 class-5 (stillborn-spawn
// re-validation) lane's permanent behavior pins (design 0080 §3.5,
// lane S): the model-stamp verification as permanent behavior, the
// #2416 bug-to-pin conversion of the one-off probe procedure
// (tsk-valued-recital-wiggles, /workspace/probe-2307-model-tier/).
//
// TestPin_MS_SpawnedSessionModelMatchesRowStamp extends the #2347
// pin pattern (pkg/board/model_hierarchy_end_to_end_integration_test.go's
// mint-level attach chain, api/internal/app/board_spawner_model_test.go's
// dispatch pin) to the LAST hop: what the spawned child ACTUALLY BOOTS.
// A dispatch carrying the tier-applied model (spec["model"] — the story
// row's resolvedModel stamp, design 0077 §5.1 step 2) must (i) land on
// the child and (ii) be reflected on the child's transcript/model-stamp
// surface (the harness's OWN session-model read — the seam's
// SessionModelStamp). Born-red: the pin reddens when the attach
// silently no-ops — the pre-#2347 spawn-attach defect shape (the apply
// silently skipped or silently unlanded, the child boots the harness
// default, the spawn answers success): every such shape answers the
// A8-twin typed verdict (model_apply_failed — the agentd.IsModelRefusalCode
// posture the board spawner maps onto the story wait_reason, the arm
// pinned at board_spawner_model_test.go), the charter is NEVER
// delivered, and a born-doomed session is never minted.
//
// Both harness legs are pinned (the design's per-leg requirement): the
// opencode leg rides the modelApplyHarness twin, the pi leg rides the
// REAL bridge over the scripted pi fixture (the piSeamFixture pattern —
// the set_model wire, the cmdlog, and the state fold are the child's
// ground truth).

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// stampedBoardWorkerBody is the SPAWN dispatch shape: NodeID
// board-worker (the spawner's reserved id), spec.model = the
// tier-applied stamp (the non-flash ref the live leg validates —
// thekaocloud/glm-5.3), session "new" (fresh-charter, R9).
func stampedBoardWorkerBody(model string) string {
	return fmt.Sprintf(`{"nodeId":"board-worker","nodeType":"agent","spec":{"prompt":"work the charter","model":%q},"workflowId":"board:p-1","runId":"t-1-w-tok"}`, model)
}

// postStampedDispatch drives the handler with the stamped board-worker
// dispatch (the production shape's wire).
func postStampedDispatch(t *testing.T, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := authedReq(http.MethodPost, "/v1/workflow/node/execute", testAuthPassword, strings.NewReader(body))
	w := httptest.NewRecorder()
	workflowExecuteHandler(testAuthPassword)(w, req)
	return w
}

// TestPin_MS_SpawnedSessionModelMatchesRowStamp — the spawned child's
// model stamp carries the tier-applied model, per harness leg.
func TestPin_MS_SpawnedSessionModelMatchesRowStamp(t *testing.T) {
	const tierRef = "thekaocloud/glm-5.3" // the non-flash stamp the live leg validates

	t.Run("opencode: the stamp lands and the stamp surface reflects it", func(t *testing.T) {
		h := newModelApplyHarness(t)
		pointAgentAddrAt(t, h.srv.URL)

		w := postStampedDispatch(t, stampedBoardWorkerBody(tierRef))
		require.Equal(t, http.StatusOK, w.Code, "the 200 envelope family: %s", w.Body.String())
		errCode, detail, sessionID, _, output := decodeAgentNodeEnvelope(t, w)
		require.Empty(t, errCode, "an honoring harness completes the spawn: %s (%s)", w.Body.String(), detail)
		require.Equal(t, "ses_1", sessionID, "the spawn's identity")
		require.Equal(t, true, output["dispatched"], "the board-worker early-return arm")

		// The child's stamp surface carries the TIER-APPLIED model —
		// both halves, exactly (never the harness default).
		require.Equal(t, map[string]string{"id": "glm-5.3", "providerID": "thekaocloud"},
			h.stampOf("ses_1"), "the transcript/model-stamp surface reflects the tier-applied ref")

		// The verification's read-back PRECEDES the charter: the stamp
		// is verified before a single token of the charter can land.
		waitForCharter(t, h)
		require.Len(t, h.msgs(), 1, "the charter delivered once")
		readSeqs := h.stampReadSeqs()
		require.NotEmpty(t, readSeqs, "the stamp read-back ran")
		require.Less(t, readSeqs[0], h.msgs()[0].seq,
			"the stamp verification PRECEDES the charter (the model must precede the charter, verified)")
	})

	t.Run("opencode born-red: the attach silently no-ops (the pre-#2347 shape) — the spawn refuses, never a born-doomed session", func(t *testing.T) {
		h := newModelApplyHarness(t)
		h.silentNoopModel = true // the apply POST is ACCEPTED but never lands
		pointAgentAddrAt(t, h.srv.URL)

		w := postStampedDispatch(t, stampedBoardWorkerBody(tierRef))
		require.Equal(t, http.StatusOK, w.Code, "the 200 envelope family: %s", w.Body.String())
		errCode, detail, sessionID, _, output := decodeAgentNodeEnvelope(t, w)
		require.Equal(t, "model_apply_failed", errCode,
			"the silent no-op is the A8-twin typed refusal: %s", w.Body.String())
		require.Contains(t, detail, `booted on "stub-provider/stub-default-model"`,
			"the refusal names what the child ACTUALLY booted (the harness default): %s", detail)
		require.Contains(t, detail, `not the dispatched "thekaocloud/glm-5.3"`,
			"the refusal names the tier-applied stamp it disagreed with: %s", detail)
		require.Equal(t, "ses_1", sessionID,
			"the preserved session rides the envelope (#1470) — the spawner keys on the errorCode")
		require.Empty(t, output, "a refusal carries no turn output")
		require.Empty(t, h.msgs(),
			"the charter is NEVER delivered past a stamp mismatch — a born-doomed session is never chartered")
	})

	t.Run("opencode: a missing stamp refuses (the born-model-blind shape)", func(t *testing.T) {
		h := newModelApplyHarness(t)
		h.nilStamp = true // the harness reports NO model on the stamp surface
		pointAgentAddrAt(t, h.srv.URL)

		w := postStampedDispatch(t, stampedBoardWorkerBody(tierRef))
		errCode, detail, sessionID, _, _ := decodeAgentNodeEnvelope(t, w)
		require.Equal(t, "model_apply_failed", errCode, "%s", w.Body.String())
		require.Contains(t, detail, "reports NO model")
		require.Contains(t, detail, tierRef, "the refusal names the dispatched ref")
		require.Equal(t, "ses_1", sessionID, "the preserved session rides the envelope (#1470)")
		require.Empty(t, h.msgs(), "no charter past an unverifiable stamp")
	})

	t.Run("opencode: an unvalidatable stamp read refuses (fail-loud)", func(t *testing.T) {
		h := newModelApplyHarness(t)
		h.stampStatus = http.StatusInternalServerError // the read-back itself fails
		pointAgentAddrAt(t, h.srv.URL)

		w := postStampedDispatch(t, stampedBoardWorkerBody(tierRef))
		errCode, detail, _, _, _ := decodeAgentNodeEnvelope(t, w)
		require.Equal(t, "model_apply_failed", errCode,
			"an unvalidatable dispatch is not a validatable-in-practice one (the A8 posture): %s", w.Body.String())
		require.Contains(t, detail, "could not be verified")
		require.Empty(t, h.msgs(), "no charter past an unvalidatable read")
	})

	t.Run("opencode: the user-DAG arm tears down an unstampable ephemeral", func(t *testing.T) {
		h := newModelApplyHarness(t)
		h.silentNoopModel = true
		pointAgentAddrAt(t, h.srv.URL)

		w := dispatchAgentNode(t, "n1", "wf-ms-ephemeral", "run-1",
			`{"prompt":"work it","model":"`+tierRef+`"}`)
		require.Equal(t, http.StatusOK, w.Code)
		errCode, _, sessionID, deletedSessionID, _ := decodeAgentNodeEnvelope(t, w)
		require.Equal(t, "model_apply_failed", errCode, "%s", w.Body.String())
		require.Empty(t, sessionID, "a torn-down ephemeral reports no surviving session id (#1470)")
		require.Equal(t, "ses_1", deletedSessionID, "the teardown is visible (#1882)")
		require.Empty(t, h.msgs(), "no charter past the mismatch")
	})

	t.Run("pi: the stamp lands and the bridge state reflects it", func(t *testing.T) {
		_, fixture := piSeamFixture(t, "PI_FAKE_ANSWER_ON_PROMPT=the scripted answer")

		w := dispatchAgentNodePi(t, "board-worker", "wf-ms-pi", "run-ms-pi-1",
			`{"prompt":"summarize {{.topic}}","model":"`+tierRef+`"}`)
		require.Equal(t, http.StatusOK, w.Code, "the 200 envelope family: %s", w.Body.String())
		errCode, detail, sessionID, _, output := decodeAgentNodeEnvelope(t, w)
		require.Empty(t, errCode, "the pi harness honors a qualified ref end to end: %s (%s)", w.Body.String(), detail)
		sid := sessionID
		if sid == "" {
			if raw, ok := output["session_id"].(string); ok {
				sid = raw
			}
		}
		require.NotEmpty(t, sid, "the spawn's identity")

		// The wire: the set_model carries BOTH halves and PRECEDES the
		// charter prompt (the #2307 pin's contract, re-asserted here as
		// the stamp pins' precondition).
		lines := piModelCmds(t, fixture, sid)
		setModelIdx, promptIdx := -1, -1
		for i, l := range lines {
			switch {
			case strings.HasPrefix(l, "set_model ") && setModelIdx < 0:
				setModelIdx = i
			case strings.HasPrefix(l, "prompt") && promptIdx < 0:
				promptIdx = i
			}
		}
		require.NotEqual(t, -1, setModelIdx, "the child received the apply: %v", lines)
		require.Equal(t, "set_model provider=thekaocloud modelId=glm-5.3", lines[setModelIdx],
			"the apply carries both halves (pi requires the provider half): %v", lines)

		// The transcript/model-stamp surface: the child's state (the
		// get_state fold the verification read back) reports the
		// APPLIED halves — the applied model LANDED on the child, not
		// merely on the wire. The persist precedes the apply's response,
		// so this read is deterministic off the spawn envelope.
		stateRaw, readErr := os.ReadFile(filepath.Join(fixture, "state", sid+".state.json"))
		require.NoError(t, readErr, "the applied model persisted on the child's state (the read-back's truth)")
		var state struct {
			Model struct {
				ID       string `json:"id"`
				Provider string `json:"provider"`
			} `json:"model"`
		}
		require.NoError(t, json.Unmarshal(stateRaw, &state))
		require.Equal(t, "glm-5.3", state.Model.ID, "the child boots the tier-applied model id")
		require.Equal(t, "thekaocloud", state.Model.Provider, "the child boots the tier-applied provider")

		// The charter rides the DETACHED board-worker delivery — wait
		// for it (bounded), then assert the ordering: the apply and the
		// verification's own state read precede the prompt.
		waitForPiPrompt(t, fixture)
		lines = piModelCmds(t, fixture, sid)
		promptIdx = -1
		for i, l := range lines {
			if strings.HasPrefix(l, "prompt") {
				promptIdx = i
				break
			}
		}
		require.NotEqual(t, -1, promptIdx, "the charter delivered once: %v", lines)
		require.Less(t, setModelIdx, promptIdx,
			"the set_model PRECEDES the prompt (the model must precede the charter): %v", lines)
	})

	t.Run("pi born-red: the apply accepted, the child's resolution did not (the #2348 stillborn shape)", func(t *testing.T) {
		// PI_FAKE_SET_MODEL_NOOP=1 arms the #2348 class exactly: the
		// set_model is ACCEPTED over the bridge (200, the cmdlog logs
		// it) while the child's model resolution never lands — the
		// state keeps its boot default (fixture/test-model). Pre-fix,
		// this shape answered success: a born-model-blind session
		// chartered on the harness default.
		_, fixture := piSeamFixture(t,
			"PI_FAKE_ANSWER_ON_PROMPT=the scripted answer",
			"PI_FAKE_SET_MODEL_NOOP=1")

		w := dispatchAgentNodePi(t, "board-worker", "wf-ms-pi-noop", "run-ms-pi-noop-1",
			`{"prompt":"summarize {{.topic}}","model":"`+tierRef+`"}`)
		require.Equal(t, http.StatusOK, w.Code, "the 200 envelope family: %s", w.Body.String())
		errCode, detail, sessionID, _, output := decodeAgentNodeEnvelope(t, w)
		require.Equal(t, "model_apply_failed", errCode,
			"the green-apply model-blind boot is the typed refusal: %s", w.Body.String())
		require.Contains(t, detail, `booted on "fixture/test-model"`,
			"the refusal names what the child ACTUALLY booted: %s", detail)
		require.Contains(t, detail, `not the dispatched "thekaocloud/glm-5.3"`,
			"the refusal names the tier-applied stamp it disagreed with: %s", detail)
		require.Empty(t, output, "a refusal carries no turn output")
		require.NotEmpty(t, sessionID, "the preserved session rides the envelope (#1470) — the spawner keys on the errorCode")
		require.Empty(t, piModelCmdsPromptCount(t, fixture),
			"the charter is NEVER delivered past a stamp mismatch — a born-doomed session is never chartered")
	})
}

// waitForPiPrompt polls (bounded) for the detached charter's prompt
// line in the session's cmdlog — the delivery is asynchronous by
// design (the board-worker early return answers on identity alone).
func waitForPiPrompt(t *testing.T, fixture string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if piModelCmdsPromptCount(t, fixture) > 0 {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("the detached charter delivery never fired")
}

// waitForServed polls (bounded) until the harness has served req. It
// never fails on its own: on timeout it returns and the caller's
// assertion reports the served wire (the verdict stays the caller's).
func waitForServed(t *testing.T, h *modelApplyHarness, req string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		for _, r := range h.served() {
			if r == req {
				return
			}
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// piModelCmdsPromptCount counts prompt lines across every session
// cmdlog in the fixture — the charter-never-delivered assertion's
// ground truth (a refusal precedes the dispatch, so NO session may
// carry a prompt).
func piModelCmdsPromptCount(t *testing.T, fixture string) int {
	t.Helper()
	matches, _ := filepath.Glob(filepath.Join(fixture, "cmds", "*.cmds"))
	count := 0
	for _, f := range matches {
		for _, l := range piFakeLines(f) {
			if strings.HasPrefix(l, "prompt") {
				count++
			}
		}
	}
	return count
}

// TestPin_MS_SpawnedSessionModelStamp_NoModelKeyNeverCharters is the
// dispatch-absence control: a board-worker dispatch WITHOUT a model
// key (the pre-#2347 attach's observable wire shape — the silent
// no-op's CAUSE) must never be validated by the stamp verification
// (there is no contract to check) but MUST remain visible as the
// harness-default boot on the stamp surface — the shape this lane's
// verification exists to make loud wherever the tier-applied model WAS
// owed. The pin asserts the observable: the unmodeled dispatch boots
// the harness default and the stamp surface says so.
func TestPin_MS_SpawnedSessionModelStamp_NoModelKeyNeverCharters(t *testing.T) {
	h := newModelApplyHarness(t)
	pointAgentAddrAt(t, h.srv.URL)

	// The dispatch WITHOUT the model key — the pre-#2347 defect's wire
	// shape (the attach silently no-oped → no spec.model).
	w := postStampedDispatch(t, `{"nodeId":"board-worker","nodeType":"agent","spec":{"prompt":"work the charter"},"workflowId":"board:p-1","runId":"t-1-w-nomodel"}`)
	require.Equal(t, http.StatusOK, w.Code)
	errCode, _, sessionID, _, output := decodeAgentNodeEnvelope(t, w)
	require.Empty(t, errCode, "no contract, no verification — the dispatch proceeds: %s", w.Body.String())
	require.Equal(t, true, output["dispatched"])
	require.NotEmpty(t, sessionID)

	// The boot truth is the HARNESS DEFAULT — the born-model-blind
	// shape's stamp, the exact reality the tier-applied chain exists to
	// prevent and this lane's verification makes loud when a stamp was
	// owed but never rode the dispatch.
	require.Equal(t, map[string]string{"id": "stub-default-model", "providerID": "stub-provider"},
		h.stampOf(sessionID), "the unmodeled child boots the harness default — visible on the stamp surface, never silent")
	waitForCharter(t, h) // the detached delivery settles on THIS harness before the next test re-points the agent addr
}

// TestPin_MS_V2Generation_FreshSpawnStampVerification — review round
// 0's finding (v2-fresh-spawn-stamp-nil-refusal), locked: the
// spawn-path stamp verification must PASS legitimately on the
// SUPPORTED opencode 2.x generation. There the pre-charter session is
// transcript-empty BY CONSTRUCTION, so the transcript-only fold
// answered (nil, nil) and EVERY fresh modeled spawn refused
// model_apply_failed — the tier-applied stamp (#2420 item 5's exact
// shape) structurally unable to flow on the supported mixed fleet. The
// fix is the V2-visible model surface (the recorded 2.4.5 spec's
// Session.Info.model — GET /api/session/:id, the apply's own landing
// place): the verification reads the ROW pre-charter; the transcript
// fold stays the floor. Born-red: on the pre-fix source the
// fresh-spawn arm reddens with the false model_apply_failed
// ("reports NO model") and the disagreement arm reddens losing the
// name of what the child actually booted. The refusal arms prove the
// verification's teeth SURVIVE the generation change — a silent no-op
// still refuses (the row stays model-less: the apply is the row's only
// writer), and both-surfaces-silent stays a verdict, never a pass.
func TestPin_MS_V2Generation_FreshSpawnStampVerification(t *testing.T) {
	const tierRef = "thekaocloud/glm-5.3" // the non-flash stamp the live leg validates

	t.Run("opencode 2.x: a fresh modeled spawn completes — the row surface answers pre-charter", func(t *testing.T) {
		h := newModelApplyHarnessV2(t)
		pointAgentAddrAt(t, h.srv.URL)
		charterKey := workflowAgentMessageKey("board:p-1", "board-worker", "t-1-w-tok")

		// The ordering is driven by SYNC POINTS in the fake, never by
		// request-arrival order (tsk-rugged-railroad-wounds: the
		// positional rowSeq < promptSeq read reddened on the
		// self-hosted runners when a PREVIOUS test's late detached
		// charter landed on this harness). The verification's row read
		// is held open; while it is held, the spawn must neither have
		// chartered nor answered.
		rowArrived, releaseRow := h.armRowGate(t)
		launches := armCharterLaunchProbe(t)
		done := make(chan *httptest.ResponseRecorder, 1)
		go func() { done <- postStampedDispatch(t, stampedBoardWorkerBody(tierRef)) }()
		select {
		case <-rowArrived:
		case <-time.After(rowGateBound):
			t.Fatalf("the stamp verification never read the row: %v", h.served())
		}
		require.Empty(t, launches(),
			"NO charter LAUNCHED while the model-stamp verification is unanswered (the model must precede the charter, verified on 2.x)")
		require.Empty(t, h.chartersFor(charterKey),
			"NO charter while the model-stamp verification is unanswered (the model must precede the charter, verified on 2.x)")
		select {
		case w := <-done:
			t.Fatalf("the spawn answered while its verification was held — the early return must wait on the verdict: %s", w.Body.String())
		default:
		}
		releaseRow()
		var w *httptest.ResponseRecorder
		select {
		case w = <-done:
		case <-time.After(rowGateBound):
			t.Fatal("the spawn never answered after the verification was released")
		}

		require.Equal(t, http.StatusOK, w.Code, "the 200 envelope family: %s", w.Body.String())
		errCode, detail, sessionID, _, output := decodeAgentNodeEnvelope(t, w)
		require.Empty(t, errCode, "NO false refusal on the supported 2.x generation (the born-red shape answered model_apply_failed %q): %s", detail, w.Body.String())
		require.Equal(t, "ses_1", sessionID, "the spawn's identity")
		require.Equal(t, true, output["dispatched"], "the board-worker early-return arm")
		require.Equal(t, map[string]string{"id": "glm-5.3", "providerID": "thekaocloud"},
			h.stampOf("ses_1"), "the apply landed on the row — the verification's read-back truth")

		// The wire order proves the answer came from the ROW while the
		// store was still empty: apply < row read < charter prompt <
		// the delivery's own message reads (the detached await).
		waitForCharter(t, h)
		// waitForCharter returns once the prompt POST is RECORDED; the
		// detached delivery's message read (awaitTurnEndV2) is a
		// separate request the client issues only after the prompt's
		// response reaches it. Snapshotting here unsynchronised raced
		// that read under CI load (#2587's red runs). Wait — bounded —
		// for the read to be served; if it never comes, the assertion
		// below still reddens with the served wire.
		waitForServed(t, h, "GET /api/session/ses_1/message")
		servedReqs := h.served()
		applySeq, rowSeq, msgSeq := -1, -1, -1
		for i, req := range servedReqs {
			switch {
			case req == "POST /api/session/ses_1/model" && applySeq < 0:
				applySeq = i
			case req == "GET /api/session/ses_1" && rowSeq < 0:
				rowSeq = i
			case req == "GET /api/session/ses_1/message" && msgSeq < 0:
				msgSeq = i
			}
		}
		require.NotEqual(t, -1, applySeq, "the apply POST fired on the 2.x route: %v", servedReqs)
		require.NotEqual(t, -1, rowSeq, "the verification read the ROW (GET /api/session/:id — the V2-visible surface): %v", servedReqs)
		require.NotEqual(t, -1, msgSeq, "the detached delivery awaited its turn: %v", servedReqs)
		require.Less(t, applySeq, rowSeq, "the apply precedes the verification")
		require.Less(t, rowSeq, msgSeq, "the verification ran on the ROW — the message store was still empty when it answered")
		require.Equal(t, []string{"ses_1"}, launches(), "the charter launched once, past the green verdict")
		require.Len(t, h.chartersFor(charterKey), 1, "exactly this spawn's charter, on the 2.x prompt route: %v", servedReqs)
		require.Empty(t, charterOrderViolations(h, charterKey),
			"the stamp verification PRECEDES the charter (the model must precede the charter, verified on 2.x)")
	})

	t.Run("opencode 2.x born-red: the apply silently no-ops — the row stays model-less — the spawn refuses", func(t *testing.T) {
		h := newModelApplyHarnessV2(t)
		h.silentNoopModel = true // the apply POST is ACCEPTED but never lands — the row's only writer never wrote
		pointAgentAddrAt(t, h.srv.URL)
		launches := armCharterLaunchProbe(t)

		w := postStampedDispatch(t, stampedBoardWorkerBody(tierRef))
		require.Equal(t, http.StatusOK, w.Code, "the 200 envelope family: %s", w.Body.String())
		errCode, detail, sessionID, _, output := decodeAgentNodeEnvelope(t, w)
		require.Equal(t, "model_apply_failed", errCode,
			"the verification's teeth survive the generation change: %s", w.Body.String())
		require.Contains(t, detail, "reports NO model",
			"the model-less row is the born-model-blind verdict on 2.x: %s", detail)
		require.Contains(t, detail, tierRef, "the refusal names the dispatched ref: %s", detail)
		require.Equal(t, "ses_1", sessionID,
			"the preserved session rides the envelope (#1470) — the spawner keys on the errorCode")
		require.Empty(t, output, "a refusal carries no turn output")
		require.Empty(t, h.msgs(),
			"the charter is NEVER delivered past an unverified stamp on 2.x either — a born-doomed session is never chartered")
		require.Empty(t, launches(), "a failed verification fails the spawn — the charter is never launched")
	})

	t.Run("opencode 2.x: the row materialized the harness default (the disagreement shape) — the refusal names the boot", func(t *testing.T) {
		h := newModelApplyHarnessV2(t)
		h.silentNoopModel = true                                                                                // the apply never lands...
		h.sessionModels["ses_1"] = map[string]string{"id": "stub-default-model", "providerID": "stub-provider"} // ...so the row keeps the fresh-boot default it materialized
		pointAgentAddrAt(t, h.srv.URL)
		launches := armCharterLaunchProbe(t)

		w := postStampedDispatch(t, stampedBoardWorkerBody(tierRef))
		require.Equal(t, http.StatusOK, w.Code)
		errCode, detail, _, _, _ := decodeAgentNodeEnvelope(t, w)
		require.Equal(t, "model_apply_failed", errCode, "%s", w.Body.String())
		require.Contains(t, detail, `booted on "stub-provider/stub-default-model"`,
			"the refusal names what the child ACTUALLY booted — the #2348 naming contract holds on 2.x: %s", detail)
		require.Contains(t, detail, `not the dispatched "thekaocloud/glm-5.3"`,
			"the refusal names the tier-applied stamp it disagreed with: %s", detail)
		require.Empty(t, h.msgs(), "no charter past a stamp mismatch")
		require.Empty(t, launches(), "a failed verification fails the spawn — the charter is never launched")
	})

	t.Run("opencode 2.x: an unreadable row falls to the transcript floor — never a masked answer", func(t *testing.T) {
		h := newModelApplyHarnessV2(t)
		h.stampStatus = http.StatusInternalServerError // the row GET fails
		// The transcript floor: an assistant attribution (the
		// post-turn re-verification shape) answers when the row
		// cannot.
		h.v2Transcript["ses_1"] = []string{
			`{"id":"m1","type":"assistant","time":{"created":2,"completed":3},"agent":"build","model":{"id":"glm-5.3","providerID":"thekaocloud"},"content":[{"type":"text","text":"on it"}],"finish":"stop"}`,
		}
		pointAgentAddrAt(t, h.srv.URL)

		w := postStampedDispatch(t, stampedBoardWorkerBody(tierRef))
		require.Equal(t, http.StatusOK, w.Code, "the 200 envelope family: %s", w.Body.String())
		errCode, detail, _, _, _ := decodeAgentNodeEnvelope(t, w)
		require.Empty(t, errCode, "the transcript floor answers when the row read fails — the row arm extends the surfaces, it never masks one: %s (%s)", detail, w.Body.String())
		waitForCharter(t, h) // the detached delivery settles before the next subtest re-points the agent addr
	})

	t.Run("opencode 2.x: an unreadable row with a silent transcript refuses — both surfaces silent is a verdict", func(t *testing.T) {
		h := newModelApplyHarnessV2(t)
		h.stampStatus = http.StatusInternalServerError // the row GET fails
		pointAgentAddrAt(t, h.srv.URL)                 // the store stays empty — nothing verifiable exists
		launches := armCharterLaunchProbe(t)

		w := postStampedDispatch(t, stampedBoardWorkerBody(tierRef))
		require.Equal(t, http.StatusOK, w.Code)
		errCode, detail, _, _, _ := decodeAgentNodeEnvelope(t, w)
		require.Equal(t, "model_apply_failed", errCode, "%s", w.Body.String())
		require.Contains(t, detail, "reports NO model", "%s", detail)
		require.Empty(t, h.msgs(), "no charter past an unverifiable stamp")
		require.Empty(t, launches(), "a failed verification fails the spawn — the charter is never launched")
	})

	t.Run("opencode 2.x: a row that never carries the model (the older row shape) — the transcript floor decides", func(t *testing.T) {
		// Phase A: the row stays silent (the anti-fabrication fixture's
		// older-row shape) but the transcript carries the attribution —
		// the floor answers and the spawn completes.
		h := newModelApplyHarnessV2(t)
		h.v2RowSilent = true
		h.v2Transcript["ses_1"] = []string{
			`{"id":"m1","type":"assistant","time":{"created":2,"completed":3},"agent":"build","model":{"id":"glm-5.3","providerID":"thekaocloud"},"content":[{"type":"text","text":"on it"}],"finish":"stop"}`,
		}
		pointAgentAddrAt(t, h.srv.URL)

		w := postStampedDispatch(t, stampedBoardWorkerBody(tierRef))
		require.Equal(t, http.StatusOK, w.Code, "the 200 envelope family: %s", w.Body.String())
		errCode, detail, _, _, _ := decodeAgentNodeEnvelope(t, w)
		require.Empty(t, errCode, "the transcript floor carries the verification on a model-less row: %s (%s)", detail, w.Body.String())
		waitForCharter(t, h) // the detached delivery settles before the next subtest re-points the agent addr

		// Phase B: the same silent row with an EMPTY store — the fresh
		// spawn on a row generation that serves no model and no turns.
		// Nothing verifiable exists: the refusal is the honest verdict
		// (the supported fleet's rows carry the field — this is the
		// fail-loud default for the shapes that cannot answer).
		h2 := newModelApplyHarnessV2(t)
		h2.v2RowSilent = true
		pointAgentAddrAt(t, h2.srv.URL)
		launches2 := armCharterLaunchProbe(t)

		w2 := postStampedDispatch(t, stampedBoardWorkerBody(tierRef))
		require.Equal(t, http.StatusOK, w2.Code)
		errCode2, detail2, _, _, _ := decodeAgentNodeEnvelope(t, w2)
		require.Equal(t, "model_apply_failed", errCode2, "%s", w2.Body.String())
		require.Contains(t, detail2, "reports NO model", "%s", detail2)
		require.Empty(t, h2.msgs(), "no charter past an unverifiable stamp")
		require.Empty(t, launches2(), "a failed verification fails the spawn — the charter is never launched")
	})
}

// TestPin_MS_V2Generation_ChartersAfterVerification_MutantNegative is
// the ordering pin's NEGATIVE (tsk-rugged-railroad-wounds): a build
// whose charter does NOT wait on the model-stamp verification must
// redden the pin's checker — reliably, not when the schedule happens
// to expose it. The mutant is the spawn sequence with the charter
// launched ahead of the verdict (the production helpers, reordered:
// the detached delivery starts, THEN apply + verify run). The fake
// holds the verification's row read open until the mutant's charter
// has ARRIVED (promptArrived — a sync point the mutant always reaches,
// since its charter depends on nothing the gate holds), so the charter
// lands with the verification unanswered on every run and
// charterOrderViolations must name it. The production order cannot
// reach that state: its charter is issued only after the verdict
// returns (the positive pin holds the same gate and sees no charter).
func TestPin_MS_V2Generation_ChartersAfterVerification_MutantNegative(t *testing.T) {
	const tierRef = "thekaocloud/glm-5.3"
	h := newModelApplyHarnessV2(t)
	pointAgentAddrAt(t, h.srv.URL)
	rowArrived, releaseRow := h.armRowGate(t)
	launches := armCharterLaunchProbe(t)

	ctx := context.Background()
	seam := seamClientWithPassword(testAuthPassword)
	sid, failCode, failDetail := createOpencodeSession(ctx, testAuthPassword, "")
	require.NotEmpty(t, sid, "create: %s %s", failCode, failDetail)
	const wfID, nodeID, runID = "board:p-1", "board-worker", "t-1-w-mutant"
	charterKey := workflowAgentMessageKey(wfID, nodeID, runID)

	// THE MUTANT: the charter is launched (the production launch site)
	// before the verification runs.
	startBoardWorkerCharter(seam, sid, "", "work the charter", wfID, nodeID, runID)
	verdict := make(chan string, 1)
	go func() {
		code, detail := applyAgentNodeModel(ctx, seam, sid, tierRef)
		if code == "" {
			code, detail = verifyAgentNodeModelStamp(ctx, seam, sid, tierRef)
		}
		verdict <- code + detail
	}()

	for name, ch := range map[string]<-chan struct{}{"the verification's row read": rowArrived, "the mutant's charter": h.promptArrived} {
		select {
		case <-ch:
		case <-time.After(rowGateBound):
			t.Fatalf("sync point never reached: %s (%v)", name, h.served())
		}
	}
	require.NotEmpty(t, launches(),
		"the launch probe MUST see the mutant's charter while the verification is held (the positive pin's first check)")
	releaseRow()
	select {
	case v := <-verdict:
		require.Empty(t, v, "the stamp itself verifies — only the ORDER is broken")
	case <-time.After(rowGateBound):
		t.Fatal("the verification never answered after release")
	}
	waitForServed(t, h, "GET /api/session/"+sid+"/message") // the delivery settles on THIS harness

	require.Len(t, h.chartersFor(charterKey), 1, "the mutant chartered once")
	require.NotEmpty(t, charterOrderViolations(h, charterKey),
		"the pin's checker MUST redden on a build whose charter does not wait on the verification")
}

// TestPin_MS_DetachedCharter_RidesTheVerifiedHarness pins the root
// cause of the 2027-01-02 self-hosted red (tsk-rugged-railroad-wounds):
// the detached charter used to resolve the agent addr and the 2.x
// generation latch when its goroutine STARTED, so a late-scheduled
// delivery from one spawn landed on whatever harness the process
// pointed at by then (in CI: the next test's fake, as ses_1's charter
// ahead of that spawn's own verification). The charter is now bound to
// the seam client the spawn verified on. Deterministic: the process
// state is flipped to a second harness and generation BEFORE the launch
// — no scheduling is involved — and the charter must still land on the
// verified one.
func TestPin_MS_DetachedCharter_RidesTheVerifiedHarness(t *testing.T) {
	verified := newModelApplyHarness(t) // 1.x: the harness the spawn verified on
	pointAgentAddrAt(t, verified.srv.URL)
	seam := seamClientWithPassword(testAuthPassword) // bound at spawn, as execAgentNode does

	other := newModelApplyHarnessV2(t) // the process now points at a 2.x harness
	pointAgentAddrAt(t, other.srv.URL)

	startBoardWorkerCharter(seam, "ses_1", "", "work the charter", "board:p-1", "board-worker", "t-1-w-bound")
	waitForCharter(t, verified)
	require.Empty(t, other.msgs(), "a detached charter never re-resolves the harness: it rides the client its stamp was verified on: %v", other.served())
	require.Empty(t, other.served(), "the foreign harness saw no request at all")
}
