// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

// answer_envelope_wiring_test.go — review r2 (tsk-outland-yoke-covers):
// the recovered-ask AnswerEnvelope seam is PRODUCTION wiring
// (newStateAuthority → recoveredAnswerEnvelope); no other test observes
// it. This pin runs the real constructor: deleting the wiring line makes
// StampRecoveredAnswer return ErrNoAnswerEnvelope (a nil seam refuses —
// it never falls back to bare text), and reverting the composer drops
// the ask_answer origin. The re-drive-reuses-the-first-stamp half is
// pinned in sessionstate (TestAsks_RedriveResendsTheFirstStampVerbatim).

import (
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/pkg/session/agentmessage"
)

func TestAnswerRecovered_RealWiringStampsAskAnswer(t *testing.T) {
	f := newFakeAgent()
	withAgentServer(t, f.handler(t))
	client := &OpenCodeClient{password: mcpTestPassword, client: &http.Client{Timeout: 5 * time.Second}}
	authority := newStateAuthority(client, mcpTestPassword, "")
	require.NotNil(t, authority)
	t.Cleanup(func() { _ = authority.Close() })

	before := time.Now().UTC().Add(-time.Second)
	const text = "[auto-resume] A platform restart interrupted this session while it was waiting for the user's input (not a user action). You had asked: \"Which?\". The user answered: A. Continue from where you left off with this answer in mind."
	stamped, err := authority.StampRecoveredAnswer("ses_a", "frm_q1", text)
	require.NoError(t, err, "the production wiring installs the AnswerEnvelope seam")

	env, found, rest := agentmessage.ParseEnvelope(stamped)
	require.True(t, found, "the recovered answer carries its origin envelope: %q", stamped)
	assert.Equal(t, agentmessage.OriginAskAnswer, env.Origin)
	assert.Equal(t, "agentd.sessionstate.answer_recovered", env.Component)
	assert.Equal(t, "frm_q1", env.EventID, "the ask id is the envelope's event id")
	assert.True(t, env.QueuedAtTime().After(before), "queuedAt is the answer's stamp time")
	assert.Equal(t, text, rest, "the answer prose rides verbatim after the envelope")
}
