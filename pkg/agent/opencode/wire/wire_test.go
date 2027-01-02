// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package wire

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
)

func TestIsPartUpdatedToleratesVersionSuffix(t *testing.T) {
	tests := []struct {
		eventType string
		want      bool
	}{
		{"message.part.updated", true},
		{"message.part.updated.1", true},
		{"message.part.updated.12", true},
		{"session.updated.1", false},
		{"session.updated", false},
		{"message.updated.1", false},
		{"", false},
	}
	for _, tt := range tests {
		if got := IsPartUpdated(tt.eventType); got != tt.want {
			t.Errorf("IsPartUpdated(%q) = %v, want %v", tt.eventType, got, tt.want)
		}
	}
}

func TestIsStepEndedMatchesLegacyNameOnly(t *testing.T) {
	for _, legacy := range []string{"session.next.step.ended"} {
		if !IsStepEnded(legacy) {
			t.Errorf("IsStepEnded(%q) must be true for legacy events", legacy)
		}
	}
	for _, other := range []string{"session.next.step.ended.1", "message.part.updated", "step-finish"} {
		if IsStepEnded(other) {
			t.Errorf("IsStepEnded(%q) must be false — the legacy event is unversioned", other)
		}
	}
}

func TestParseStepUsageFromPartUpdate(t *testing.T) {
	raw := `{"id":"evt1","type":"message.part.updated.1","properties":{"sessionID":"ses_a","part":{"id":"prt1","type":"step-finish","reason":"tool-calls","cost":0,"tokens":{"total":3950,"input":2310,"output":285,"reasoning":75,"cache":{"read":1280,"write":0}}}}}`
	u, ok, err := ParseStepUsage("message.part.updated.1", raw)
	if err != nil || !ok {
		t.Fatalf("ParseStepUsage: ok=%v err=%v", ok, err)
	}
	if u.SessionID != "ses_a" {
		t.Fatalf("SessionID = %q, want ses_a", u.SessionID)
	}
	if got := u.Tokens.PromptTokens(); got != 2310+1280+0 {
		t.Fatalf("PromptTokens = %d, want 3590 (input + cache.read + cache.write)", got)
	}
	if u.Tokens.Output != 285 || u.Tokens.Reasoning != 75 || u.Tokens.Total != 3950 {
		t.Fatalf("tokens = %+v", u.Tokens)
	}
}

func TestParseStepUsageFromPartUpdateWithoutSuffix(t *testing.T) {
	raw := `{"id":"evt1","type":"message.part.updated","properties":{"sessionID":"ses_a","part":{"type":"step-finish","tokens":{"input":100,"cache":{"read":50,"write":25}}}}}`
	u, ok, err := ParseStepUsage("message.part.updated", raw)
	if err != nil || !ok {
		t.Fatalf("ParseStepUsage: ok=%v err=%v", ok, err)
	}
	if got := u.Tokens.PromptTokens(); got != 175 {
		t.Fatalf("PromptTokens = %d, want 175", got)
	}
}

func TestParseStepUsageFromLegacyStepEnded(t *testing.T) {
	raw := `{"type":"session.next.step.ended","properties":{"sessionID":"ses_legacy","tokens":{"input":800,"output":400,"reasoning":100,"cache":{"read":200,"write":50}}}}`
	u, ok, err := ParseStepUsage("session.next.step.ended", raw)
	if err != nil || !ok {
		t.Fatalf("ParseStepUsage: ok=%v err=%v", ok, err)
	}
	if u.SessionID != "ses_legacy" {
		t.Fatalf("SessionID = %q", u.SessionID)
	}
	if got := u.Tokens.PromptTokens(); got != 800+200+50 {
		t.Fatalf("PromptTokens = %d, want 1050", got)
	}
}

func TestParseStepUsageNonFinishPartIsNotUsage(t *testing.T) {
	raw := `{"id":"evt1","type":"message.part.updated.1","properties":{"sessionID":"ses_a","part":{"type":"text","text":"hello"}}}`
	_, ok, err := ParseStepUsage("message.part.updated.1", raw)
	if err != nil {
		t.Fatalf("err: %v", err)
	}
	if ok {
		t.Fatalf("text parts carry no usage; ok must be false")
	}
}

func TestParseStepUsageMalformed(t *testing.T) {
	cases := []struct {
		name      string
		eventType string
		raw       string
	}{
		{"broken json", "message.part.updated.1", `{"type":"message.part.updated.1","properties":`},
		{"missing sessionID", "message.part.updated.1", `{"properties":{"part":{"type":"step-finish","tokens":{"input":1}}}}`},
		{"missing tokens", "message.part.updated.1", `{"properties":{"sessionID":"ses_a","part":{"type":"step-finish"}}}`},
		{"wrong event type", "session.updated.1", `{"properties":{"sessionID":"ses_a"}}`},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			_, ok, err := ParseStepUsage(tt.eventType, tt.raw)
			if err == nil && ok {
				t.Fatalf("malformed input must not decode to usage")
			}
		})
	}
}

// --- message.updated (message-level progress, #1685 owner ruling) ---

// TestParseMessageLevelProgress is the direct table-driven pin for the
// #1685 progress classifier, defensive branches included. Real-wire
// shapes are the 1.x golden-capture shapes (the captures were deleted
// with 1.x support); the synthetic rows exist to hit defensive branches.
// RULING R1 (rework r3): the completion discriminator is
// info.time.completed — present on final upserts, absent mid-flight.
// The old len(info.Cost)==0 discriminator was inert on every captured
// wire ("cost":0 rides every upsert as a JSON number, in-flight
// creation upserts included), so the in-flight rows here were RED
// until the re-anchor.
func TestParseMessageLevelProgress(t *testing.T) {
	tests := []struct {
		name      string
		eventType string
		props     string
		wantSID   string
		wantOK    bool
	}{
		{
			name:      "user-sent message stamps (real shape: cost null)",
			eventType: "message.updated",
			props:     `{"sessionID":"ses_a","info":{"id":"msg_1","role":"user","cost":null,"time":{"created":1787071934103}}}`,
			wantSID:   "ses_a",
			wantOK:    true,
		},
		{
			name:      "completed assistant message stamps (real final-upsert shape: cost 0 + time.completed)",
			eventType: "message.updated",
			props:     `{"sessionID":"ses_a","info":{"id":"msg_2","role":"assistant","cost":0,"time":{"created":1787074779006,"completed":1787074798309}}}`,
			wantSID:   "ses_a",
			wantOK:    true,
		},
		{
			name:      "suffixed store variant of a user send stamps",
			eventType: "message.updated.1",
			props:     `{"sessionID":"ses_a","info":{"role":"user","text":"hi"}}`,
			wantSID:   "ses_a",
			wantOK:    true,
		},
		{
			name:      "in-flight assistant creation upsert does NOT stamp (real shape: cost 0, time.created only)",
			eventType: "message.updated",
			props:     `{"sessionID":"ses_a","info":{"id":"msg_3","role":"assistant","cost":0,"time":{"created":1787074798343}}}`,
			wantOK:    false,
		},
		{
			name:      "assistant upsert without a cost field does NOT stamp (defensive; on no captured wire)",
			eventType: "message.updated",
			props:     `{"sessionID":"ses_a","info":{"role":"assistant","time":{"created":1}}}`,
			wantOK:    false,
		},
		{
			name:      "assistant with object cost and no completion does NOT stamp (defensive; on no captured wire)",
			eventType: "message.updated",
			props:     `{"sessionID":"ses_a","info":{"role":"assistant","cost":{"input":1,"output":2}}}`,
			wantOK:    false,
		},
		{
			name:      "assistant with null cost and no completion does NOT stamp (the cost:null latent)",
			eventType: "message.updated",
			props:     `{"sessionID":"ses_a","info":{"role":"assistant","cost":null,"time":{"created":1}}}`,
			wantOK:    false,
		},
		{
			name:      "assistant with null cost but completed DOES stamp (cost shape is not the anchor)",
			eventType: "message.updated",
			props:     `{"sessionID":"ses_a","info":{"role":"assistant","cost":null,"time":{"created":1,"completed":2}}}`,
			wantSID:   "ses_a",
			wantOK:    true,
		},
		{
			name:      "completed:null is not a completion",
			eventType: "message.updated",
			props:     `{"sessionID":"ses_a","info":{"role":"assistant","cost":0,"time":{"created":1,"completed":null}}}`,
			wantOK:    false,
		},
		{
			name:      "wrong event type is not progress",
			eventType: "message.part.updated",
			props:     `{"sessionID":"ses_a","part":{"type":"text","text":"chunk"}}`,
			wantOK:    false,
		},
		{
			name:      "empty props",
			eventType: "message.updated",
			wantOK:    false,
		},
		{
			name:      "malformed props JSON",
			eventType: "message.updated",
			props:     `{"sessionID":`,
			wantOK:    false,
		},
		{
			name:      "props not an object",
			eventType: "message.updated",
			props:     `"just a string"`,
			wantOK:    false,
		},
		{
			name:      "info not an object (info-unmarshal failure)",
			eventType: "message.updated",
			props:     `{"sessionID":"ses_a","info":"not-an-object"}`,
			wantOK:    false,
		},
		{
			name:      "info absent",
			eventType: "message.updated",
			props:     `{"sessionID":"ses_a"}`,
			wantOK:    false,
		},
		{
			name:      "empty sessionID does not stamp",
			eventType: "message.updated",
			props:     `{"sessionID":"","info":{"role":"user","text":"hi"}}`,
			wantOK:    false,
		},
		{
			name:      "completed assistant with empty sessionID does not stamp",
			eventType: "message.updated",
			props:     `{"info":{"role":"assistant","cost":0,"time":{"created":1,"completed":2}}}`,
			wantOK:    false,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			sid, ok := ParseMessageLevelProgress(tt.eventType, json.RawMessage(tt.props))
			if ok != tt.wantOK {
				t.Fatalf("ParseMessageLevelProgress ok = %v, want %v", ok, tt.wantOK)
			}
			if ok && sid != tt.wantSID {
				t.Fatalf("sessionID = %q, want %q", sid, tt.wantSID)
			}
		})
	}
}

// --- session.updated (cumulative usage / metering attribution) ---

func TestIsSessionUpdatedToleratesVersionSuffix(t *testing.T) {
	for _, tt := range []struct {
		eventType string
		want      bool
	}{
		{"session.updated", true},
		{"session.updated.1", true},
		{"session.status", false},
		{"message.part.updated", false},
		{"", false},
	} {
		if got := IsSessionUpdated(tt.eventType); got != tt.want {
			t.Errorf("IsSessionUpdated(%q) = %v, want %v", tt.eventType, got, tt.want)
		}
	}
}

// --- IsKnownEventType (drift observability taxonomy) ---

func TestIsKnownEventType(t *testing.T) {
	known := []string{
		// Live /event taxonomy (the 1.x capture set, deleted with 1.x support)
		"session.status", "session.updated", "session.created",
		"message.part.updated", "message.part.delta", "message.updated",
		"session.idle", "session.diff", "server.connected", "server.heartbeat",
		"plugin.added", "catalog.updated", "reference.updated",
		"integration.updated", "file.edited", "file.watcher.updated",
		// Legacy event system (mixed fleet)
		"session.next.step.ended", "session.next.step.started",
		"session.next.step.failed", "session.next.prompt.admitted",
		"session.next.prompted", "session.next.text.started",
		"session.next.text.delta", "session.next.text.ended",
		"message.created", "session.error",
	}
	for _, tt := range known {
		if !IsKnownEventType(tt) {
			t.Errorf("IsKnownEventType(%q) = false, want true", tt)
		}
	}
	// Version-suffixed store variants are the same logical types.
	if !IsKnownEventType("message.part.updated.1") || !IsKnownEventType("session.updated.12") {
		t.Error("suffixed variants of known types must be known")
	}
	unknown := []string{"", "totally.new.event", "session.updatedx", "message.part.updated.x", "SESsion.status"}
	for _, tt := range unknown {
		if IsKnownEventType(tt) {
			t.Errorf("IsKnownEventType(%q) = true, want false", tt)
		}
	}
}

// Every event type in the pinned capture fixtures must classify as
// known — the fixtures are the pinned truth; a fixture refresh that
// introduces a new type must extend the taxonomy in the same change
// (this test forces it).
func TestIsKnownEventType_CoversFixtures(t *testing.T) {
	for _, fixture := range []string{
		// The #1291 captures: the now-first-class session.next.reasoning.*
		// and session.next.tool.* families (fixtures are SSE `data: ` lines).
		"../testdata/events-text-turn.txt",
		"../testdata/events-tool-turn.txt",
		// The 2.x /api/event captures (the pinned generation).
		"../testdata/sse_events_2_4_5_live.jsonl",
		"../testdata/sse_events_2_4_5_asks_live.jsonl",
	} {
		data, err := os.ReadFile(fixture)
		if err != nil {
			t.Fatalf("read fixture: %v", err)
		}
		seen := map[string]bool{}
		for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
			line = strings.TrimPrefix(line, "data: ")
			var env Envelope
			if json.Unmarshal([]byte(line), &env) != nil || env.Type == "" {
				continue
			}
			if !seen[env.Type] {
				seen[env.Type] = true
				if !IsKnownEventType(env.Type) {
					t.Errorf("%s: fixture type %q not in taxonomy — extend IsKnownEventType with the fixture refresh", fixture, env.Type)
				}
			}
		}
		// Floor: a fixture yielding zero parseable types would otherwise
		// pass silently (the #1291 r6 guard).
		if len(seen) == 0 {
			t.Errorf("%s: no parseable event types — the guard is vacuous", fixture)
		}
	}
}
