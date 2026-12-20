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
}

var _ = time.Second // the wait helper's cadence stays bounded
