// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package wire

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
)

// The V2 (opencode 2.x) decoder tests. Fixtures: the live v2.4.5 captures
// (sse_events_2_4_5_live.jsonl — a happy two-round turn;
// sse_events_2_4_5_asks_live.jsonl — permission + form asks and a
// mid-turn interrupt) and the spec fixture (openapi-2.4.5.json), which
// pins the taxonomy itself.

// TestDualStack_TaxonomiesDisjoint — the port's LEG 3 invariant: the V1
// and V2 event maps must not share names EXCEPT the sanctioned overlaps
// — six lifecycle/catalog names that survived the 2.x rewrite verbatim
// (verified against the 2.x spec enum): server.connected,
// session.created, session.idle, session.status (the compat/TUI pair,
// present in the enum even though 2.x turns end via
// session.execution.*), integration.updated, reference.updated. Any
// OTHER shared name would make the unknown-type drift counter blind to
// the generation mix — a 1.x-only type classifying as known on 2.x
// streams and vice versa — defeating the #739 drift signal during the
// mixed-fleet rollout.
func TestDualStack_TaxonomiesDisjoint(t *testing.T) {
	sanctioned := map[string]bool{
		"server.connected":    true,
		"session.created":     true,
		"session.idle":        true,
		"session.status":      true,
		"integration.updated": true,
		"reference.updated":   true,
	}
	for ty := range knownEventTypes {
		if knownEventTypesV2[ty] && !sanctioned[ty] {
			t.Errorf("LEG 3 OVERLAP: %q is in BOTH taxonomies — drift masking", ty)
		}
	}
}

func TestV2Envelope_DecodesLiveFixtureLine(t *testing.T) {
	raw := []byte(`{"id":"evt_2532ad04d001pl4ABo2PClo4ta","created":1796691644493,"type":"session.execution.succeeded","data":{"sessionID":"ses_dacd5367fffemwmosfDiKxyjGz"},"durable":{"aggregateID":"ses_dacd5367fffemwmosfDiKxyjGz","seq":19,"version":1}}`)
	env, err := ParseEnvelopeV2(raw)
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	if env.Type != EventTypeV2ExecutionSucceeded {
		t.Fatalf("type = %q", env.Type)
	}
	if env.Durable == nil || env.Durable.Seq != 19 || env.Durable.AggregateID != "ses_dacd5367fffemwmosfDiKxyjGz" {
		t.Fatalf("durable = %+v", env.Durable)
	}
	if sid := SessionIDFromData(env); sid != "ses_dacd5367fffemwmosfDiKxyjGz" {
		t.Fatalf("SessionIDFromData = %q", sid)
	}
}

func v2FixtureLines(t *testing.T, fixture string) []EnvelopeV2 {
	t.Helper()
	data, err := os.ReadFile(fixture)
	if err != nil {
		t.Fatalf("read fixture: %v", err)
	}
	var envs []EnvelopeV2
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		line = strings.TrimPrefix(line, "data: ")
		env, err := ParseEnvelopeV2([]byte(line))
		if err != nil {
			t.Fatalf("fixture line is not a valid v2 envelope: %v — %s", err, line[:min(len(line), 80)])
		}
		envs = append(envs, env)
	}
	return envs
}

// TestV2Taxonomy_MatchesSpec pins knownEventTypesV2 against the spec
// fixture's /api/event types enum — the 2.x equivalent of the fixture-
// coverage discipline: an upstream taxonomy change fails here instead of
// drifting. server.connected is the one deliberate exception (observed on
// the wire, absent from the filter enum).
func TestV2Taxonomy_MatchesSpec(t *testing.T) {
	data, err := os.ReadFile("../testdata/openapi-2.4.5.json")
	if err != nil {
		t.Fatalf("read spec: %v", err)
	}
	var spec struct {
		Paths map[string]struct {
			Get struct {
				Parameters []struct {
					Name   string `json:"name"`
					Schema struct {
						AnyOf []struct {
							Enum []string `json:"enum"`
						} `json:"anyOf"`
					} `json:"schema"`
				} `json:"parameters"`
			} `json:"get"`
		} `json:"paths"`
	}
	if err := json.Unmarshal(data, &spec); err != nil {
		t.Fatalf("parse spec: %v", err)
	}
	route, ok := spec.Paths["/api/event"]
	if !ok {
		t.Fatalf("spec lacks /api/event")
	}
	var enum []string
	for _, p := range route.Get.Parameters {
		if p.Name != "types" {
			continue
		}
		for _, sub := range p.Schema.AnyOf {
			if len(sub.Enum) > 0 {
				enum = sub.Enum
				break
			}
		}
	}
	if len(enum) == 0 {
		t.Fatalf("spec /api/event types enum not found")
	}
	want := make(map[string]bool, len(enum)+1)
	for _, e := range enum {
		want[e] = true
	}
	want["server.connected"] = true // wire-observed, not in the filter enum

	for ty := range knownEventTypesV2 {
		if !want[ty] {
			t.Errorf("knownEventTypesV2 has %q which the spec enum lacks (taxonomy drift)", ty)
		}
	}
	for ty := range want {
		if !knownEventTypesV2[ty] {
			t.Errorf("spec enum has %q which knownEventTypesV2 lacks (taxonomy drift)", ty)
		}
	}
	if got, wantN := len(knownEventTypesV2), len(want); got != wantN {
		t.Errorf("taxonomy size: got %d, want %d", got, wantN)
	}
}

// TestV2Fixtures_AllTypesKnown walks both live fixtures and asserts every
// observed type is in the pinned dual-stack taxonomy — the drift signal
// stays dark on the captured wire.
func TestV2Fixtures_AllTypesKnown(t *testing.T) {
	for _, fixture := range []string{
		"../testdata/sse_events_2_4_5_live.jsonl",
		"../testdata/sse_events_2_4_5_asks_live.jsonl",
	} {
		t.Run(fixture, func(t *testing.T) {
			for _, env := range v2FixtureLines(t, fixture) {
				if !IsKnownEventTypeV2(env.Type) {
					t.Errorf("fixture type %q not in the v2 taxonomy", env.Type)
				}
				if !IsKnownEventType(env.Type) {
					t.Errorf("fixture type %q not in the dual-stack IsKnownEventType", env.Type)
				}
			}
		})
	}
}

// TestV2Fixture_HappyTurn pins the load-bearing invariants of a complete
// two-round turn on the real wire: the durable seq is per-session
// strictly monotonic, the inbox enqueued/delivered pair fires, both steps
// carry usage with the observed finish values, the cumulative usage event
// sums the rounds, and the turn ends with execution.succeeded.
func TestV2Fixture_HappyTurn(t *testing.T) {
	envs := v2FixtureLines(t, "../testdata/sse_events_2_4_5_live.jsonl")

	lastSeq := map[string]int64{}
	var inboxEnq, inboxDel, execStarted, execSucceeded int
	var stepEnds []StepUsageV2
	var lastUsage SessionUsageV2
	for _, env := range envs {
		if env.Durable != nil {
			if prev, ok := lastSeq[env.Durable.AggregateID]; ok && env.Durable.Seq <= prev {
				t.Errorf("durable seq regressed for %s: %d after %d", env.Durable.AggregateID, env.Durable.Seq, prev)
			}
			lastSeq[env.Durable.AggregateID] = env.Durable.Seq
		}
		switch env.Type {
		case EventTypeV2InboxEnqueued:
			inboxEnq++
			in, ok, err := ParseInboxV2(env.Type, mustJSON(t, env))
			if err != nil || !ok {
				t.Fatalf("ParseInboxV2(enqueued): ok=%v err=%v", ok, err)
			}
			if in.SessionID == "" || in.InboxID == "" {
				t.Errorf("enqueued event missing ids: %+v", in)
			}
		case EventTypeV2InboxDelivered:
			inboxDel++
		case EventTypeV2ExecutionStarted:
			execStarted++
		case EventTypeV2ExecutionSucceeded:
			execSucceeded++
			e, ok, err := ParseExecutionV2(env.Type, mustJSON(t, env))
			if err != nil || !ok {
				t.Fatalf("ParseExecutionV2: ok=%v err=%v", ok, err)
			}
			if e.Outcome != "succeeded" {
				t.Errorf("execution.succeeded decoded outcome=%q", e.Outcome)
			}
		case EventTypeV2StepEnded:
			u, ok, err := ParseStepUsageV2(env.Type, mustJSON(t, env))
			if err != nil || !ok {
				t.Fatalf("ParseStepUsageV2: ok=%v err=%v", ok, err)
			}
			stepEnds = append(stepEnds, u)
		case EventTypeV2UsageUpdated:
			u, ok, err := ParseSessionUsageV2(env.Type, mustJSON(t, env))
			if err != nil || !ok {
				t.Fatalf("ParseSessionUsageV2: ok=%v err=%v", ok, err)
			}
			lastUsage = u
		}
	}
	if inboxEnq != 1 || inboxDel != 1 {
		t.Errorf("inbox pair: enqueued=%d delivered=%d, want 1/1", inboxEnq, inboxDel)
	}
	if execStarted != 1 || execSucceeded != 1 {
		t.Errorf("execution pair: started=%d succeeded=%d, want 1/1", execStarted, execSucceeded)
	}
	if len(stepEnds) != 2 {
		t.Fatalf("step.ended count: %d, want 2 (tool round + text round)", len(stepEnds))
	}
	if stepEnds[0].Finish != "tool-calls" || stepEnds[1].Finish != "stop" {
		t.Errorf("step finishes: got %q then %q, want tool-calls then stop", stepEnds[0].Finish, stepEnds[1].Finish)
	}
	if stepEnds[0].Tokens.Input != 42 || stepEnds[1].Tokens.Input != 84 {
		t.Errorf("per-step usage: inputs got %d/%d, want 42/84", stepEnds[0].Tokens.Input, stepEnds[1].Tokens.Input)
	}
	// Cumulative session usage sums the rounds (42+84 input, 3+9 output).
	if lastUsage.InputTokens != 126 || lastUsage.OutputTokens != 12 {
		t.Errorf("cumulative usage: got %d/%d, want 126/12", lastUsage.InputTokens, lastUsage.OutputTokens)
	}
	if lastUsage.SessionID == "" || lastUsage.CostMalformed {
		t.Errorf("usage event: %+v", lastUsage)
	}
}

// TestV2Fixture_AsksAndInterrupt pins the ask surface and the interrupt
// path: permission.asked with the renamed fields, form.created, and the
// mid-turn interrupt (step.failed error.type aborted +
// execution.interrupted reason user — the #1732 abort marker, first-class
// in 2.x).
func TestV2Fixture_AsksAndInterrupt(t *testing.T) {
	envs := v2FixtureLines(t, "../testdata/sse_events_2_4_5_asks_live.jsonl")

	var permAsk *PermissionAskV2
	var formSeen, interrupted, stepFailed bool
	var stepFailedErr string
	for _, env := range envs {
		switch env.Type {
		case EventTypeV2PermissionAsked:
			p, ok, err := ParsePermissionAskV2(env.Type, mustJSON(t, env))
			if err != nil || !ok {
				t.Fatalf("ParsePermissionAskV2: ok=%v err=%v", ok, err)
			}
			permAsk = &p
		case EventTypeV2FormCreated:
			formSeen = true
		case EventTypeV2ExecutionInterrupted:
			e, ok, err := ParseExecutionV2(env.Type, mustJSON(t, env))
			if err != nil || !ok {
				t.Fatalf("ParseExecutionV2(interrupted): ok=%v err=%v", ok, err)
			}
			interrupted = true
			if e.Reason != "user" {
				t.Errorf("interrupted reason: got %q, want user", e.Reason)
			}
		case EventTypeV2StepFailed:
			u, ok, err := ParseStepUsageV2(env.Type, mustJSON(t, env))
			if err != nil || !ok {
				t.Fatalf("ParseStepUsageV2(step.failed): ok=%v err=%v", ok, err)
			}
			stepFailed = true
			stepFailedErr = u.ErrorType
			if !u.Failed {
				t.Errorf("step.failed decoded Failed=false")
			}
		}
	}
	if permAsk == nil {
		t.Fatalf("no permission.asked in the asks fixture")
	}
	if permAsk.Action != "read" || len(permAsk.Resources) != 1 || permAsk.Resources[0] != ".env" {
		t.Errorf("permission.asked: action=%q resources=%v, want read [.env]", permAsk.Action, permAsk.Resources)
	}
	if !strings.HasPrefix(permAsk.RequestID, "per_") {
		t.Errorf("permission request id %q lacks per_ prefix", permAsk.RequestID)
	}
	if !formSeen {
		t.Errorf("no form.created in the asks fixture")
	}
	if !interrupted {
		t.Errorf("no execution.interrupted in the asks fixture")
	}
	if !stepFailed {
		t.Errorf("no session.step.failed in the asks fixture")
	}
	if stepFailedErr != "aborted" {
		t.Errorf("step.failed error.type: got %q, want aborted", stepFailedErr)
	}
}

// TestV2Parsers_Unit pins the decode contracts on hand-built envelopes:
// the data-vs-properties split, drift errors, and the family matchers.
func TestV2Parsers_Unit(t *testing.T) {
	raw := func(t string, data string) []byte {
		return []byte(`{"id":"evt_1","type":"` + t + `","data":` + data + `}`)
	}

	t.Run("step usage ok", func(t *testing.T) {
		u, ok, err := ParseStepUsageV2(EventTypeV2StepEnded,
			raw(EventTypeV2StepEnded, `{"sessionID":"ses_1","assistantMessageID":"msg_1","finish":"stop","tokens":{"input":1,"output":2,"reasoning":0,"cache":{"read":0,"write":0}},"cost":0}`))
		if err != nil || !ok {
			t.Fatalf("ok=%v err=%v", ok, err)
		}
		if u.SessionID != "ses_1" || u.MessageID != "msg_1" || u.Finish != "stop" || u.Tokens.Input != 1 {
			t.Errorf("decoded: %+v", u)
		}
	})

	t.Run("step usage drift errors", func(t *testing.T) {
		if _, ok, err := ParseStepUsageV2(EventTypeV2StepEnded, raw(EventTypeV2StepEnded, `{}`)); err == nil || ok {
			t.Errorf("empty data: ok=%v err=%v, want error", ok, err)
		}
		if _, ok, err := ParseStepUsageV2(EventTypeV2StepEnded, raw(EventTypeV2StepEnded, `{"tokens":{}}`)); err == nil || ok {
			t.Errorf("missing sessionID: ok=%v err=%v, want error", ok, err)
		}
		if _, ok, _ := ParseStepUsageV2("session.created", raw("session.created", `{"sessionID":"x"}`)); ok {
			t.Errorf("non-usage type claimed usage")
		}
	})

	t.Run("usage updated", func(t *testing.T) {
		u, ok, err := ParseSessionUsageV2(EventTypeV2UsageUpdated,
			raw(EventTypeV2UsageUpdated, `{"sessionID":"ses_1","cost":1.25,"tokens":{"input":10,"output":5}}`))
		if err != nil || !ok {
			t.Fatalf("ok=%v err=%v", ok, err)
		}
		if u.CostUSD != 1.25 || u.InputTokens != 10 {
			t.Errorf("decoded: %+v", u)
		}
	})

	t.Run("malformed cost is flagged not fatal", func(t *testing.T) {
		u, ok, err := ParseSessionUsageV2(EventTypeV2UsageUpdated,
			raw(EventTypeV2UsageUpdated, `{"sessionID":"ses_1","cost":"lots","tokens":{"input":1,"output":1}}`))
		if err != nil || !ok {
			t.Fatalf("ok=%v err=%v", ok, err)
		}
		if !u.CostMalformed {
			t.Errorf("cost drift not flagged: %+v", u)
		}
	})

	t.Run("step model attribution", func(t *testing.T) {
		m, ok, err := ParseStepModelV2(EventTypeV2StepStarted,
			raw(EventTypeV2StepStarted, `{"sessionID":"ses_1","assistantMessageID":"msg_1","agent":"build","model":{"id":"m1","providerID":"p1"}}`))
		if err != nil || !ok {
			t.Fatalf("ok=%v err=%v", ok, err)
		}
		if m.ModelID != "m1" || m.ProviderID != "p1" || m.Agent != "build" {
			t.Errorf("decoded: %+v", m)
		}
	})

	t.Run("assistant turn end", func(t *testing.T) {
		a, ok, err := ParseAssistantTurnEndV2(EventTypeV2StepEnded,
			raw(EventTypeV2StepEnded, `{"sessionID":"ses_1","assistantMessageID":"msg_9","finish":"tool-calls","tokens":{"input":1,"output":1,"reasoning":0,"cache":{"read":0,"write":0}}}`))
		if err != nil || !ok {
			t.Fatalf("ok=%v err=%v", ok, err)
		}
		if a.MessageID != "msg_9" || a.Finish != "tool-calls" || a.Failed {
			t.Errorf("decoded: %+v", a)
		}
	})

	t.Run("family matchers", func(t *testing.T) {
		if !IsPartDeltaV2(EventTypeV2TextDelta) {
			t.Errorf("text.delta not matched")
		}
		if IsPartDeltaV2(EventTypeV2TextEnded) {
			t.Errorf("text.ended matched as delta")
		}
		for _, ty := range []string{EventTypeV2TextStarted, EventTypeV2ToolCalled, EventTypeV2ToolSuccess, "session.step.streamed", "session.reasoning.delta"} {
			if !IsPartLifecycleV2(ty) {
				t.Errorf("%q not matched as part lifecycle", ty)
			}
		}
		for _, ty := range []string{EventTypeV2UsageUpdated, EventTypeV2PermissionAsked, "session.created"} {
			if IsPartLifecycleV2(ty) {
				t.Errorf("%q matched as part lifecycle", ty)
			}
		}
	})

	t.Run("session id from data", func(t *testing.T) {
		env, err := ParseEnvelopeV2(raw("session.created", `{"sessionID":"ses_2"}`))
		if err != nil {
			t.Fatalf("envelope: %v", err)
		}
		if got := SessionIDFromData(env); got != "ses_2" {
			t.Errorf("SessionIDFromData: got %q", got)
		}
		env.Data = nil
		if got := SessionIDFromData(env); got != "" {
			t.Errorf("SessionIDFromData on empty data: got %q", got)
		}
	})
}

// TestV2DualStack_IsKnownEventType pins the mixed-fleet classification:
// V1 types, V1-suffixed types, V2 types, and the unknown drift case.
func TestV2DualStack_IsKnownEventType(t *testing.T) {
	for _, ty := range []string{
		"session.updated", "message.part.updated", "message.part.updated.1", // V1 + suffix
		EventTypeV2StepEnded, EventTypeV2UsageUpdated, EventTypeV2PermissionAsked, EventTypeV2FormCreated, // V2
	} {
		if !IsKnownEventType(ty) {
			t.Errorf("IsKnownEventType(%q) = false, want true", ty)
		}
	}
	for _, ty := range []string{"", "session.made.up", "message.part.updated.x", "session.step.ended.1"} {
		if IsKnownEventType(ty) {
			t.Errorf("IsKnownEventType(%q) = true, want false", ty)
		}
	}
}

func mustJSON(t *testing.T, env EnvelopeV2) []byte {
	t.Helper()
	b, err := json.Marshal(env)
	if err != nil {
		t.Fatalf("marshal envelope: %v", err)
	}
	return b
}

func TestIsPartLifecycleV2PrefixSafety(t *testing.T) {
	// Bare prefixes must not match (guard against a truncated family name
	// matching by prefix).
	for _, ty := range []string{"session.text", "session.tool", "session.step", "session."} {
		if IsPartLifecycleV2(ty) {
			t.Errorf("IsPartLifecycleV2(%q) = true, want false", ty)
		}
	}
}

// TestIsPartLifecycleV2FamilySemantics pins the RESOLVED family semantics
// (#2238 review: ispartlifecycle-step-family). session.step.* IS in the
// family — deliberate: V1's message.part.updated carried the step boundary
// as step-start/step-finish PARTS, and 2.x lifted them to step-level
// events; the fold/presence consumer port dispatches step activity through
// the same family. The step arms stay message-scoped in the translator
// (no part identity) — the family groups V1's part-stream successor.
func TestIsPartLifecycleV2FamilySemantics(t *testing.T) {
	// Every family member: per-part text/reasoning/tool arms...
	for _, ty := range []string{
		EventTypeV2TextStarted, EventTypeV2TextDelta, EventTypeV2TextEnded,
		"session.reasoning.started", "session.reasoning.delta", "session.reasoning.ended",
		EventTypeV2ToolInputStarted, EventTypeV2ToolInputDelta, EventTypeV2ToolInputEnded,
		EventTypeV2ToolCalled, EventTypeV2ToolProgress, EventTypeV2ToolSuccess, EventTypeV2ToolFailed, "session.tool.durable",
	} {
		if !IsPartLifecycleV2(ty) {
			t.Errorf("IsPartLifecycleV2(%q) = false, want true (per-part arm)", ty)
		}
	}
	// ...and the message-scoped step arms (the V1 step-start/step-finish
	// parts' successor — in the family BY DECISION, not by accident).
	for _, ty := range []string{
		EventTypeV2StepStarted, EventTypeV2StepEnded, EventTypeV2StepFailed,
		"session.step.first-token", "session.step.streamed", "session.step.updated",
	} {
		if !IsPartLifecycleV2(ty) {
			t.Errorf("IsPartLifecycleV2(%q) = false, want true (step arm — the lifted step-start/step-finish successor)", ty)
		}
	}
	// Session surface — NOT streaming activity, not the family.
	for _, ty := range []string{
		"session.created", "session.updated", "session.status", "session.idle", "session.error",
		EventTypeV2UsageUpdated, EventTypeV2PermissionAsked, EventTypeV2PermissionReplied,
		EventTypeV2FormCreated, EventTypeV2FormReplied,
		"session.compaction.started", "session.inbox.delivered",
		"server.connected", "message.part.updated", // V1 wire, never the 2.x family
	} {
		if IsPartLifecycleV2(ty) {
			t.Errorf("IsPartLifecycleV2(%q) = true, want false (session surface, not part lifecycle)", ty)
		}
	}
}
