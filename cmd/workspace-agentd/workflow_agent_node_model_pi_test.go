// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

// workflow_agent_node_model_pi_test.go — the #2307 APPLICATION lane's
// born-red pins for the agent-node model apply on PI wiring (design
// 0077 §5.1 + §9 pin 9, the piSeamFixture pattern). The spec's model
// key must ride the bridge as ONE set_model command carrying BOTH
// halves (provider + modelId — cmdSetModel's wire, pi REQUIRES the
// provider half) BEFORE the prompt, and an unqualified flat ref must
// answer model_apply_failed with the typed detail — never a silent
// model-less dispatch. The fixture's .cmds log is the ground truth:
// every command the child received, in order.

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/pkg/agent"
)

// piModelCmds reads one session's .cmds log (the command ground truth —
// one line per command the child received, in receive order).
func piModelCmds(t *testing.T, fixture, sid string) []string {
	t.Helper()
	return piFakeLines(filepath.Join(fixture, "cmds", sid+".cmds"))
}

// piCmdsLine is the n-th command line (index from 0), failing the test
// when the log is shorter — ordering assertions need the real log.
func piCmdsLine(t *testing.T, lines []string, n int) string {
	t.Helper()
	require.Greater(t, len(lines), n, "the cmdlog must carry the command (line %d of %d)", n+1, len(lines))
	return lines[n]
}

// TestExecAgentNode_PiSetModel (§9 pin 9): the model apply rides the
// bridge as set_model with provider+modelId BEFORE the prompt. Born-red
// pre-fix: no set_model command exists — the cmdlog holds only the
// prompt.
func TestExecAgentNode_PiSetModel(t *testing.T) {
	_, fixture := piSeamFixture(t, "PI_FAKE_ANSWER_ON_PROMPT=the scripted answer")

	w := dispatchAgentNodePi(t, "n1", "wf-model-pi", "run-1",
		`{"prompt":"summarize {{.topic}}","model":"thekaocloud/glm-5.3"}`)
	require.Equal(t, 200, w.Code, "the 200 envelope family: %s", w.Body.String())
	errCode, _, _, deletedSessionID, output := decodeAgentNodeEnvelope(t, w)
	require.Empty(t, errCode, "the pi harness honors a qualified ref: %s", w.Body.String())
	require.Equal(t, "the scripted answer", output["response"])

	sid := deletedSessionID
	if sid == "" {
		if raw, ok := output["session_id"].(string); ok {
			sid = raw
		}
	}
	require.NotEmpty(t, sid, "the applied session's id must be known to read its cmdlog")

	lines := piModelCmds(t, fixture, sid)
	// The set_model carries BOTH halves (pi REQUIRES the provider half;
	// cmdSetModel's wire renders provider= and modelId=) and PRECEDES
	// the prompt — the attach leg's own get_state may run first (the
	// bridge's state read at attach), the contract is model-before-
	// charter.
	setModelIdx := -1
	promptIdx := -1
	for i, l := range lines {
		switch {
		case strings.HasPrefix(l, "set_model ") && setModelIdx < 0:
			setModelIdx = i
		case strings.HasPrefix(l, "prompt") && promptIdx < 0:
			promptIdx = i
		}
	}
	require.NotEqual(t, -1, setModelIdx, "the child received exactly the model apply: %v", lines)
	require.Equal(t, "set_model provider=thekaocloud modelId=glm-5.3", lines[setModelIdx],
		"the apply carries both halves (pi requires the provider half): %v", lines)
	require.NotEqual(t, -1, promptIdx, "the prompt followed: %v", lines)
	require.Less(t, setModelIdx, promptIdx,
		"the set_model PRECEDES the prompt (the model must precede the charter): %v", lines)
}

// TestExecAgentNode_PiSetModel_FlatRefRefused pins pi's typed verdict
// on an unqualified flat ref: pi REQUIRES the provider half — the arm
// refuses with model_apply_failed and the 'pi requires provider/model'
// detail, and NO set_model ever reaches the child (never a silent
// model-less dispatch). Born-red pre-fix: the flat ref silently rides
// the dispatch (no errorCode).
func TestExecAgentNode_PiSetModel_FlatRefRefused(t *testing.T) {
	_, fixture := piSeamFixture(t, "PI_FAKE_ANSWER_ON_PROMPT=the scripted answer")

	w := dispatchAgentNodePi(t, "n1", "wf-model-pi-flat", "run-1",
		`{"prompt":"summarize {{.topic}}","model":"glm-5.3"}`)
	require.Equal(t, 200, w.Code)
	errCode, detail, _, _, _ := decodeAgentNodeEnvelope(t, w)
	require.Equal(t, "model_apply_failed", errCode,
		"an unqualified flat ref is the typed refusal on pi (the provider half is required): %s", w.Body.String())
	require.Contains(t, detail, "pi requires provider/model",
		"the detail names the requirement verbatim: %s", detail)

	// NO set_model reached any child (the refusal precedes the dispatch).
	matches, _ := filepath.Glob(filepath.Join(fixture, "cmds", "*.cmds"))
	for _, f := range matches {
		for _, l := range piFakeLines(f) {
			require.False(t, strings.HasPrefix(l, "set_model"),
				"no set_model may ride a refused ref (the child must never boot unmodeled): %s in %s", l, f)
		}
	}
}

// TestPiSeamSessionSetModel_RequiresProvider pins the seam arm's
// contract directly (the switcher's agentd-side leg rides exactly
// this): a qualified ref succeeds over the bridge; a bare ref fails
// typed. Complements the execAgentNode-level pins above.
func TestPiSeamSessionSetModel_RequiresProvider(t *testing.T) {
	_, _ = piSeamFixture(t, "PI_FAKE_ANSWER_ON_PROMPT=the scripted answer")
	const sid = "ses_model_pin_1" // any id: the bridge attaches the child at rpc time

	c := seamClientWithPassword("seam-pin-pw")

	// A qualified ref succeeds over the bridge (the live surface).
	require.NoError(t, c.SessionSetModel(t.Context(), sid, agent.ModelRefWire{Provider: "thekaocloud", ID: "glm-5.3"}),
		"the qualified ref rides the bridge")

	// A bare ref is the typed refusal (the provider half is required).
	err := c.SessionSetModel(t.Context(), sid, agent.ModelRefWire{ID: "glm-5.3"})
	require.Error(t, err, "a bare ref is the typed refusal on pi (the provider half is required)")
	require.Contains(t, err.Error(), "pi requires provider/model", "the typed verdict names the requirement: %v", err)
}
