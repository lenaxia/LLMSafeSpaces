// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

// #1919 red pins — the injected-origin sentinel must carry the
// PLATFORM phrase, never the raw harness id, when the replica knows
// the mapping. The send_message result fields already phrase-emit via
// emitSessionID (#1756 §1); the sentinel stamped at the Compose
// call still carried the resolved CANONICAL raw id — the last
// un-migrated id emission in the injected-origin flow, delivered into
// the recipient's transcript and rendered verbatim by the frontend
// AgentOriginBadge.
//
// These pins are born RED on main: mcpSendMessage stamps
// FromSession: origin (canonical ses_…) regardless of replica warmth,
// so the phrase-shape assertion fails while the raw form succeeds.

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/pkg/session/agentmessage"
	"github.com/lenaxia/llmsafespaces/pkg/shortid"
)

// deliveredSentinelText waits for the detached delivery to land on the
// target and returns the first text part (the sentinel-stamped
// payload).
func deliveredSentinelText(t *testing.T, f *fakeAgent, target string) string {
	t.Helper()
	var delivered string
	require.Eventually(t, func() bool {
		bodies := f.sentFor(target)
		if len(bodies) == 0 {
			return false
		}
		parts, ok := bodies[0]["parts"].([]any)
		if !ok || len(parts) == 0 {
			return false
		}
		text, ok := parts[0].(map[string]any)["text"].(string)
		if !ok {
			return false
		}
		delivered = text
		return strings.HasPrefix(delivered, "<!-- lsp:agent-message-v1 ")
	}, 5*time.Second, 25*time.Millisecond, "the sentineled delivery must land")
	return delivered
}

// TestSendMessage_OriginSentinelCarriesPhrase_WarmReplica — the #1919
// pin: with the replica WARM (the caller's phrase known), the delivered
// sentinel's fromSession is the PHRASE form. The raw ses_ shape FAILS
// this pin by construction (the second assertion).
func TestSendMessage_OriginSentinelCarriesPhrase_WarmReplica(t *testing.T) {
	f := newFakeAgent()
	target := f.newSession("target")
	caller := f.newSession("caller")
	store := withShortIDStore(t)
	const phrase = "amber-falcon-glides"
	store.put(phrase, caller)
	putPhrases(t, store, target)
	withAgentServer(t, f.handler(t))

	out, err := mcpSendMessage(context.Background(), mcpTestPassword, testPhrase(target), "status report", caller)
	require.NoError(t, err)
	assert.Contains(t, out, `"origin":"`+phrase+`"`,
		"the result's origin field already phrase-emits (#1756); the sentinel must match")

	delivered := deliveredSentinelText(t, f, target)
	origin, found, _ := agentmessage.Parse(delivered)
	require.True(t, found, "the delivery must open with a parseable v1 sentinel: %q", delivered)

	assert.True(t, shortid.IsShortIDForm(origin.FromSession),
		"#1919: the sentinel's fromSession must carry the short-id (phrase) shape, got %q", origin.FromSession)
	assert.False(t, shortid.IsLegacyIDForm(origin.FromSession),
		"#1919: the sentinel's fromSession must NOT be the raw harness id (ses_…) — the phrase machinery retires that emission")
	assert.Equal(t, phrase, origin.FromSession,
		"the sentinel's fromSession is the replica-known phrase for the caller")
	assert.Equal(t, agentmessage.ModeInjected, origin.Mode)
}

// TestSendMessage_OriginSentinelNeverRawWhenReplicaCold — full session
// ids are retired from every output (owner decision 2026-12-31): with
// the caller's phrase unknown AND the platform unable to register it,
// the sentinel's fromSession is the unregistered-session label — never
// the raw harness id.
func TestSendMessage_OriginSentinelNeverRawWhenReplicaCold(t *testing.T) {
	f := newFakeAgent()
	target := f.newSession("target")
	caller := f.newSession("caller")
	store := withShortIDStore(t)
	putPhrases(t, store, target)
	withAgentServer(t, f.handler(t))

	_, err := mcpSendMessage(context.Background(), mcpTestPassword, testPhrase(target), "status report", caller)
	require.NoError(t, err)

	delivered := deliveredSentinelText(t, f, target)
	origin, found, _ := agentmessage.Parse(delivered)
	require.True(t, found, "cold-replica delivery still carries the sentinel: %q", delivered)
	assert.Equal(t, unregisteredSessionLabel, origin.FromSession,
		"cold: the sentinel carries the unregistered label, never the raw id")
	assert.NotContains(t, delivered, caller)
}

// TestSendMessage_OriginSentinelRegistersColdCaller — a cold replica
// with a reachable platform registers the caller AT EMISSION and the
// sentinel carries the freshly minted phrase.
func TestSendMessage_OriginSentinelRegistersColdCaller(t *testing.T) {
	f := newFakeAgent()
	target := f.newSession("target")
	caller := f.newSession("caller")
	srv, registered := registerCapturePlatform(t)
	setupPodSessionEnv(t, srv)
	store := withShortIDStore(t)
	putPhrases(t, store, target)
	withAgentServer(t, f.handler(t))

	out, err := mcpSendMessage(context.Background(), mcpTestPassword, testPhrase(target), "status report", caller)
	require.NoError(t, err)
	assert.Contains(t, out, `"origin":"coral-mint-tides"`)

	delivered := deliveredSentinelText(t, f, target)
	origin, found, _ := agentmessage.Parse(delivered)
	require.True(t, found)
	assert.Equal(t, "coral-mint-tides", origin.FromSession, "the sentinel carries the phrase minted at emission")
	assert.Contains(t, registeredSessions(registered), caller)
}
