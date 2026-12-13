// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package pi

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
)

// seamclient_dedupe_test.go — the workflow leg's dedupe-key wire pin
// (AI review round 1, 2026-12-13): the 2026-12-13 duplicate-delivery
// fix threaded SessionSendAgent's dedupeKey into
// session.SendOpts{DedupKey}, but NO test drove the pi arm's
// SessionSendAgent with a non-empty key — a regression dropping that
// one line re-opens the incident's duplicate class on the workflow
// leg with every bridge/admitter pin still green (they never traverse
// this seam). This pin locks the wire: the key the caller names is
// the key the prompt command carries, exactly where the bridge's
// #2257 admission consumes it (adapter.go deliver's cmd["dedupeKey"]).
func TestSeamClient_SessionSendAgent_DedupeKeyRidesTheWire(t *testing.T) {
	c, ft := newSeamFixtureClient(t)

	turn, err := c.SessionSendAgent(context.Background(), fixtureSessionID,
		"workflow leg text", "", "msg_wf_entry-1")
	require.NoError(t, err, "the seeded fixture session settles a prompt turn")
	require.NotEmpty(t, turn.MessageID, "the turn identity rides back")

	cmd := ft.lastCommand(fixtureSessionID, "prompt")
	require.NotNil(t, cmd, "the prompt command must be issued against the session")
	require.Equal(t, "msg_wf_entry-1", cmd["dedupeKey"],
		"the caller's dedupe key must ride the prompt command's wire — the bridge's #2257 admission keys on exactly this field; dropping the thread re-opens the duplicate-delivery class on the workflow leg")
}

// TestSeamClient_SessionSendAgent_NoKeyStaysOffTheWire pins the
// contrast: a keyless send must not mint a "dedupeKey" field at all —
// the pass-through shape (every command without the field takes the
// bridge's byte-verbatim path unchanged, the 2026-12-05 posture).
func TestSeamClient_SessionSendAgent_NoKeyStaysOffTheWire(t *testing.T) {
	c, ft := newSeamFixtureClient(t)

	_, err := c.SessionSendAgent(context.Background(), fixtureSessionID,
		"workflow leg text (keyless)", "", "")
	require.NoError(t, err)

	cmd := ft.lastCommand(fixtureSessionID, "prompt")
	require.NotNil(t, cmd, "the prompt command must be issued against the session")
	_, present := cmd["dedupeKey"]
	require.False(t, present,
		"a keyless send must carry no dedupeKey field — the bridge's pass-through path is keyed on the field's ABSENCE, never an empty string")
}
