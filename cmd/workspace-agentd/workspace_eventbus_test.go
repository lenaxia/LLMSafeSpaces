// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

// workspace_eventbus_test.go — design 0072's agentd wiring units: the
// env gate (bus disabled is the honest default), the consumer-name
// mint, the topics alias meeting the v1 registry, and the lease
// sentinel's byte-parity pin against the grammar the API composes.

import (
	"context"
	"errors"
	"testing"

	"github.com/alicebob/miniredis/v2"
	"github.com/go-redis/redis/v8"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest"

	"github.com/lenaxia/llmsafespaces/pkg/agent"
	"github.com/lenaxia/llmsafespaces/pkg/eventbus"
)

func TestEventbusFromEnvDisabledByDefault(t *testing.T) {
	// Unset addr: point-to-point v1 stays; nil is the disabled state.
	assert.Nil(t, eventbusFromEnv(func(string) string { return "" }, zap.NewNop()))
}

func TestEventbusFromEnvRefusesWithoutWorkspaceID(t *testing.T) {
	bus := eventbusFromEnv(func(k string) string {
		if k == "AGENTD_EVENTBUS_ADDR" {
			return "127.0.0.1:1"
		}
		return ""
	}, zap.NewNop())
	assert.Nil(t, bus, "a bus without a workspace scope must disable, never publish unscoped")
}

func TestEventbusFromEnvRefusesDeadRedis(t *testing.T) {
	mr, err := miniredis.Run()
	require.NoError(t, err)
	addr := mr.Addr()
	mr.Close() // dead
	bus := eventbusFromEnv(func(k string) string {
		switch k {
		case "AGENTD_EVENTBUS_ADDR":
			return addr
		case "WORKSPACE_ID":
			return "ws-1"
		}
		return ""
	}, zap.NewNop())
	assert.Nil(t, bus, "an unreachable redis must disable the bus, never the wake-ups")
}

func TestEventbusFromEnvWiresOverLiveRedis(t *testing.T) {
	mr, err := miniredis.Run()
	require.NoError(t, err)
	defer mr.Close()
	bus := eventbusFromEnv(func(k string) string {
		switch k {
		case "AGENTD_EVENTBUS_ADDR":
			return mr.Addr()
		case "WORKSPACE_ID":
			return "ws-1"
		}
		return ""
	}, zap.NewNop())
	require.NotNil(t, bus)
	assert.Equal(t, eventbus.StreamKey("ws-1"), bus.Key())
	// The URL spelling wires the same.
	bus2 := eventbusFromEnv(func(k string) string {
		switch k {
		case "AGENTD_EVENTBUS_ADDR":
			return "redis://" + mr.Addr() + "/0"
		case "WORKSPACE_ID":
			return "ws-1"
		}
		return ""
	}, zap.NewNop())
	require.NotNil(t, bus2)
	assert.Equal(t, eventbus.StreamKey("ws-1"), bus2.Key())
}

func TestEventbusFromEnvMalformedAddr(t *testing.T) {
	bus := eventbusFromEnv(func(k string) string {
		if k == "AGENTD_EVENTBUS_ADDR" {
			return "htp://nope"
		}
		if k == "WORKSPACE_ID" {
			return "ws-1"
		}
		return ""
	}, zap.NewNop())
	assert.Nil(t, bus)
}

func TestEventbusConsumerName(t *testing.T) {
	assert.Equal(t, "overridden", eventbusConsumerName(func(k string) string {
		if k == "AGENTD_EVENTBUS_CONSUMER" {
			return " overridden "
		}
		return ""
	}))
	name := eventbusConsumerName(func(string) string { return "" })
	assert.NotEmpty(t, name)
}

// ---- the topics alias (design 0072 §6) ----

func TestSubscriptionEventsFromTopics(t *testing.T) {
	// The three accepted forms on the right broadcaster.
	evs, err := subscriptionEventsFromTopics([]string{"session.ses_B.idle"}, "ses_B")
	require.NoError(t, err)
	assert.Equal(t, []string{"idle"}, evs)

	evs, err = subscriptionEventsFromTopics([]string{"session.ses_B.*"}, "ses_B")
	require.NoError(t, err)
	assert.Equal(t, []string{"idle", "error"}, evs)

	// Phrase-form id segments resolve (the comparison is
	// post-resolution; canonicalNotifyDestination passes cold phrases
	// through, and the literal-equal arm catches the exact spelling).
	evs, err = subscriptionEventsFromTopics([]string{"session.ses_B.error", "session.ses_B.idle"}, "ses_B")
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{"idle", "error"}, evs)

	// Foreign families and foreign sessions refuse loudly.
	for _, bad := range []string{
		"lease.tsk-1.nudged",
		"task.tsk-1.stage_changed",
		"session.ses_OTHER.idle",
		"session.ses_B.busy",
		"session..idle",
	} {
		_, err := subscriptionEventsFromTopics([]string{bad}, "ses_B")
		assert.Error(t, err, "topic %q must refuse", bad)
	}
}

// ---- the lease sentinel's parity pin ----

// TestComposeLeaseNudgeParity: the sentinel + prose this pod composes
// must match the API nudge ladder's grammar byte-for-byte — the
// ordinal anchor (nudgeId) is what the engine's EventsAfterNudge
// question answers against; drift here wedges wrongly. The expected
// literal mirrors api/internal/app/board_liveness.go's
// leaseNudgeText.
func TestComposeLeaseNudgeParity(t *testing.T) {
	got := composeLeaseNudge("tsk-crimson-finch-blooms", "ndg-7")
	want := `<!-- lsp:agent-message-v1 {"mode":"lease-nudge","taskId":"tsk-crimson-finch-blooms","nudgeId":"ndg-7","expects":"respond|advance|fail"} -->` + "\n" +
		"BOARD LEASE NUDGE: your claim on task tsk-crimson-finch-blooms has gone quiet. " +
		"First RESPOND (call board_heartbeat once, with your claimToken) to confirm you are active — " +
		"respond before running any long command so the wedge clock clears. " +
		"Then: continue working if there is more work to do; otherwise move your task to its next stage " +
		"(board_move_stage with your claimToken), or declare it failed with a reason if you cannot complete it. " +
		"Do NOT restart — assess your current state."
	assert.Equal(t, want, got)
}

// TestLeaseBusConsumerUnknownArmsAck: the vocabulary is a convention
// — unknown lease arms and foreign shapes ack unread, never error (a
// poison refusal would wedge the group on vocabulary growth).
func TestLeaseBusConsumerUnknownArmsAck(t *testing.T) {
	lc := &leaseBusConsumer{seam: nil, logger: zap.NewNop()}
	require.NoError(t, lc.handle(context.Background(), eventbus.Message{Event: eventbus.Event{Topic: "lease.tsk-1.somenewarm"}}))
	require.NoError(t, lc.handle(context.Background(), eventbus.Message{Event: eventbus.Event{Topic: "session.ses_1.idle"}}))
	// A nudge without an assignee acks with a warn (nothing to
	// deliver — the ordinal anchor's task knows its assignee).
	require.NoError(t, lc.handle(context.Background(), eventbus.Message{Event: eventbus.Event{
		Topic:   eventbus.LeaseNudgeTopic("tsk-1"),
		Payload: map[string]string{"task": "tsk-1"},
	}}))
}

// TestLeaseBusConsumerLifecycleArmsLogNotMessage: the S4 observation
// arms (renewed / reclaimed / deferred) are LOG-ONLY at this consumer
// — a renewed worker is alive and working (a message is
// interruption), a reclaimed row's assignee is gone (the next
// claimant is the engine's business), and a deferred row is HELD (a
// transport failure is never a verdict — nothing for the worker to
// answer). The payloads are built by the SHARED pkg/eventbus
// constructors — exactly what the API's boardLeaseEventbus publishes
// — so the producer↔consumer agreement is code here, not copy-paste.
func TestLeaseBusConsumerLifecycleArmsLogNotMessage(t *testing.T) {
	var renewedLogged, reclaimedLogged, deferredLogged bool
	core := zaptest.NewLogger(t, zaptest.WrapOptions(zap.Hooks(func(e zapcore.Entry) error {
		switch e.Message {
		case "event bus: lease renewed":
			renewedLogged = true
		case "event bus: lease reclaimed":
			reclaimedLogged = true
		case "event bus: lease deferred — the renewal plane held the decision (re-decided next sweep)":
			deferredLogged = true
		}
		return nil
	})))
	lc := &leaseBusConsumer{seam: func() agent.SeamClient { panic("log-only arms must never deliver") }, logger: core}

	require.NoError(t, lc.handle(context.Background(), eventbus.Message{Event: eventbus.Event{
		Topic:   eventbus.LeaseRenewedTopic("tsk-1"),
		Payload: eventbus.LeaseRenewPayload("tsk-1", "tsk-crimson-finch-blooms", "ses_w", "busy_gate"),
	}}))
	require.True(t, renewedLogged, "the renewal is the pod's visibility — it must log")

	require.NoError(t, lc.handle(context.Background(), eventbus.Message{Event: eventbus.Event{
		Topic:   eventbus.LeaseReclaimedTopic("tsk-1"),
		Payload: eventbus.LeaseReclaimPayload("tsk-1", "tsk-crimson-finch-blooms", "ses_w", "lease_lapse", 2),
	}}))
	require.True(t, reclaimedLogged, "the 2026-10-30 incident's invisible transition — the reclaim must WARN")

	// #2420 class 2: the deferred arm is the reclaimed line's loudness
	// discipline on the transport plane — WARN + ack, never a message
	// (a faulted plane must not ask the worker a question it cannot
	// measure the answer to; the default-ack pre-fix would have
	// dropped it unseen).
	require.NoError(t, lc.handle(context.Background(), eventbus.Message{Event: eventbus.Event{
		Topic:   eventbus.LeaseDeferredTopic("tsk-1"),
		Payload: eventbus.LeaseDeferredPayload("tsk-1", "tsk-crimson-finch-blooms", "ses_w", "renewal_write_exhausted", "busy_gate"),
	}}))
	require.True(t, deferredLogged, "the renewal plane's HELD decision — the fault must WARN on the pod the claim lives in")
}

// TestRedactRedisAddr (review r1 Finding 4 + r2 hardening): credentialed
// URLs must never reach a log line with their userinfo intact — the
// warns fire during incidents, when logs get read. The split is at
// the LAST '@' (net/url's boundary — a password containing '@' would
// leak its tail under a first-'@' split).
func TestRedactRedisAddr(t *testing.T) {
	assert.Equal(t, "redis://***@127.0.0.1:6379/2", redactRedisAddr("redis://user:secretpw@127.0.0.1:6379/2"))
	assert.Equal(t, "rediss://***@redis.example.com:6380", redactRedisAddr("rediss://alice@redis.example.com:6380"))
	assert.Equal(t, "redis://***@host:6379", redactRedisAddr("redis://u:p@a@host:6379"), "userinfo split at the LAST @ (net/url's boundary)")
	assert.Equal(t, "127.0.0.1:6379", redactRedisAddr("127.0.0.1:6379"), "bare host:port passes through")
	assert.Equal(t, "redis://127.0.0.1:6379", redactRedisAddr("redis://127.0.0.1:6379"), "URL without userinfo passes through")
	assert.Equal(t, "", redactRedisAddr(""))
}

// TestURLFreeReason (review r2, Finding 2): a malformed credentialed
// URL's error must render WITHOUT the URL — *url.Error embeds the raw
// address (password included) in its Error(); the reason logged is
// the wrapped inner error only.
func TestURLFreeReason(t *testing.T) {
	_, err := redis.ParseURL("redis://u:secretpw@host:notaport")
	require.Error(t, err)
	reason := urlFreeReason(err)
	assert.NotContains(t, reason, "secretpw", "the inner reason must not carry the URL")
	assert.NotContains(t, reason, "redis://", "the inner reason must not carry the URL")
	assert.Equal(t, "malformed redis address", urlFreeReason(errors.New("plain")))
}

// TestRedisOptionsFromAddr: both spellings of the one knob.
func TestRedisOptionsFromAddr(t *testing.T) {
	o, err := redisOptionsFromAddr("127.0.0.1:6379")
	require.NoError(t, err)
	assert.Equal(t, "127.0.0.1:6379", o.Addr)

	o, err = redisOptionsFromAddr("redis://u:p@127.0.0.1:6379/2")
	require.NoError(t, err)
	assert.Equal(t, "127.0.0.1:6379", o.Addr)

	_, err = redisOptionsFromAddr("://nope")
	assert.Error(t, err)
}

// TestRunEventbusConsumersNilSafe: a disabled bus is a no-op (the v1
// path needs no consumers).
func TestRunEventbusConsumersNilSafe(t *testing.T) {
	assert.NotPanics(t, func() {
		runEventbusConsumers(context.Background(), nil, nil, nil, "", zap.NewNop())
	})
}

func TestEventbusPasswordEnvComposesOntoHostPort(t *testing.T) {
	// The secretKeyRef spelling (design 0072 rollout): the address is a
	// plaintext host:port and the password rides
	// AGENTD_EVENTBUS_PASSWORD. The composition must reach the redis
	// OPTIONS (the client auths) — pinned over miniredis with RequireAuth.
	mr, err := miniredis.Run()
	require.NoError(t, err)
	defer mr.Close()
	mr.RequireAuth("sekrit")
	bus := eventbusFromEnv(func(k string) string {
		switch k {
		case "AGENTD_EVENTBUS_ADDR":
			return mr.Addr()
		case "AGENTD_EVENTBUS_PASSWORD":
			return "sekrit"
		case "WORKSPACE_ID":
			return "ws-1"
		}
		return ""
	}, zap.NewNop())
	require.NotNil(t, bus, "host:port + password env must wire the bus")

	// The wrong password must NOT wire (the composition is real auth,
	// not a passthrough string).
	bus = eventbusFromEnv(func(k string) string {
		switch k {
		case "AGENTD_EVENTBUS_ADDR":
			return mr.Addr()
		case "AGENTD_EVENTBUS_PASSWORD":
			return "wrong"
		case "WORKSPACE_ID":
			return "ws-1"
		}
		return ""
	}, zap.NewNop())
	assert.Nil(t, bus, "a wrong password must disable the bus (nil), never a half-authed client")
}
