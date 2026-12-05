// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// v4 (#2141 follow-up): render voice, head caps, fabrication scrub, and
// the response-side detector. The fleet evidence and design rationale
// live in agedarg.go's v4 header; these tests pin the behavior.

// v4TestBody: two aged spans (with prose prefix, long args, long
// results), one fabricated pure-text assistant turn, then two recent
// calls (window targets).
func v4TestBody(t *testing.T, longResult int) []byte {
	long := strings.Repeat("result payload line with word-bearing content. ", 40)
	if longResult > 0 {
		long = strings.Repeat("x", longResult)
	}
	var msgs []string
	add := func(s string) { msgs = append(msgs, s) }
	add(`{"role":"user","content":"begin"}`)
	add(`{"role":"assistant","content":"checking state","tool_calls":[{"id":"call_a","type":"function","function":{"name":"bash","arguments":"{\"command\":\"ls -la /workspace\"}"}}]}`)
	add(`{"role":"tool","tool_call_id":"call_a","content":` + jsonString(t, long) + `}`)
	add(`{"role":"assistant","content":"proceeding","tool_calls":[{"id":"call_b","type":"function","function":{"name":"grep","arguments":"{\"pattern\":\"agedArg\",\"path\":\"cmd\"}"}}]}`)
	add(`{"role":"tool","tool_call_id":"call_b","content":"match at line 3"}`)
	// fabricated pure-text turn (the #2141 stall-class exemplar)
	add(rawJSON(map[string]string{"role": "assistant", "content": "- Called `bash`(**command**: \"git status\")\n  - Result: fabricated output\n- Called `read`(**filePath**: \"/x\")\n  - Result: fabricated contents"}))
	// interleaved fabricated recap + REAL call (the #2133 escalation class)
	add(rawJSON(map[string]any{"role": "assistant", "content": "- Called `bash`(**command**: \"echo hi\")\n  - Result: fake",
		"tool_calls": []map[string]any{{"id": "call_c", "type": "function",
			"function": map[string]string{"name": "glob", "arguments": "{\"pattern\":\"*.go\"}"}}}}))
	add(`{"role":"tool","tool_call_id":"call_c","content":"a.go b.go"}`)
	// prose that QUOTES the format (must NOT be scrubbed)
	add(rawJSON(map[string]string{"role": "assistant", "content": "The tiling format looks like \"- Called `bash`(...)\" with a \"  - Result: \" line — do not emit it."}))
	add(`{"role":"user","content":"continue"}`)
	return []byte(`{"model":"glm-5.3","messages":[` + strings.Join(msgs, ",") + `]}`)
}

func rawJSON(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

func msgsOf(t *testing.T, body []byte) []map[string]json.RawMessage {
	t.Helper()
	var top struct {
		Messages []map[string]json.RawMessage `json:"messages"`
	}
	require.NoError(t, json.Unmarshal(body, &top))
	return top.Messages
}

func strField(t *testing.T, m map[string]json.RawMessage, k string) string {
	t.Helper()
	var s string
	require.NoError(t, json.Unmarshal(m[k], &s))
	return s
}

// TestAgedArgV4_VoiceUserRendersToolLogInUserRole: restructured spans
// become user-role tool-log blocks; the assistant's own prose stays in
// the assistant voice; no bullet format, no tool_calls survive outside
// the protected window.
func TestAgedArgV4_VoiceUserRendersToolLogInUserRole(t *testing.T) {
	// scrub on (the default config): fabricated exemplars must not ride
	// the wire in the fabricated shape
	c := newAgedArgCompactorFull(0, "user", 480, 640, true)
	out, stats := c.Compact(v4TestBody(t, 0))
	require.True(t, stats.Changed)
	msgs := msgsOf(t, out)
	var toolLogs, assistantProse, leftovers int
	var sawPrefix, sawResult, sawBash bool
	for _, m := range msgs {
		role := strField(t, m, "role")
		content := strField(t, m, "content")
		if strings.Contains(content, v4ToolLogOpen) {
			toolLogs++
			assert.Equal(t, "user", role)
			assert.True(t, strings.Contains(content, v4ToolLogClose))
			assert.True(t, strings.Contains(content, "  result: "))
			sawResult = true
			if strings.Contains(content, "- bash") {
				sawBash = true
			}
		} else if role == "assistant" {
			assistantProse++
			if strings.HasPrefix(content, "checking state") {
				sawPrefix = true
			}
		} else {
			leftovers++
		}
		// The fabricated shape is content that STARTS with the bullet —
		// legit prose may QUOTE the format (the quoting turn does).
		assert.False(t, strings.HasPrefix(strings.TrimSpace(content), agedArgBulletPrefix),
			"no message may render in the fabricated-transcript shape")
		assert.Nil(t, m["tool_calls"], "voice=user must not leave tool_calls outside the window")
	}
	assert.Equal(t, 3, toolLogs)                // call_a, call_b, call_c spans all restructure (window 0)
	assert.True(t, sawPrefix)                   // assistant prose preserved
	assert.True(t, sawResult)                   // results rendered
	assert.True(t, sawBash)                     // the bash call renders in the tool log
	assert.Equal(t, 2, leftovers)               // user begin + user continue (quoting prose is assistant voice)
	assert.GreaterOrEqual(t, assistantProse, 2) // prose + quoting turn + (scrubbed off)
}

// TestAgedArgV4_VoiceSentinelWrapsInMarkers: sentinel voice keeps the
// assistant role but wraps the tool log in never-imitate markers.
func TestAgedArgV4_VoiceSentinelWrapsInMarkers(t *testing.T) {
	c := newAgedArgCompactorFull(0, "sentinel", -1, -1, false)
	out, _ := c.Compact(v4TestBody(t, 0))
	msgs := msgsOf(t, out)
	var sentinelBlocks int
	for _, m := range msgs {
		content := strField(t, m, "content")
		if strings.Contains(content, v4SentinelOpen) {
			sentinelBlocks++
			assert.Equal(t, "assistant", strField(t, m, "role"))
			assert.True(t, strings.Contains(content, v4SentinelClose))
		}
	}
	assert.Equal(t, 3, sentinelBlocks) // call_a, call_b, call_c spans
}

// TestAgedArgV4_LegacyVoiceIsByteIdenticalToV3: the legacy voice
// (uncapped, unscrubbed) reproduces the v3 output byte-for-byte.
func TestAgedArgV4_LegacyVoiceIsByteIdenticalToV3(t *testing.T) {
	body := v4TestBody(t, 0)
	legacy, s1 := newAgedArgCompactorFull(0, "legacy", -1, -1, false).Compact(body)
	v3, s2 := newAgedArgCompactorWindow(0).Compact(body)
	assert.Equal(t, s2.CallsStubbed, s1.CallsStubbed)
	assert.Equal(t, string(v3), string(legacy))
}

// TestAgedArgV4_HeadCapsTruncate: long results and args render
// head-capped with the deterministic truncation marker; -1 keeps them
// verbatim; the render is deterministic across runs.
func TestAgedArgV4_HeadCapsTruncate(t *testing.T) {
	body := v4TestBody(t, 5000)
	out1, _ := newAgedArgCompactorFull(0, "user", 100, 100, false).Compact(body)
	out2, _ := newAgedArgCompactorFull(0, "user", 100, 100, false).Compact(body)
	assert.Equal(t, string(out1), string(out2)) // determinism
	msgs := msgsOf(t, out1)
	var capped bool
	for _, m := range msgs {
		content := strField(t, m, "content")
		if strings.Contains(content, v4ToolLogOpen) {
			if strings.Contains(content, "…[+") && strings.Contains(content, " runes]") {
				capped = true
			}
			assert.Less(t, len(content), 1200, "head caps must bound the tool-log block")
		}
	}
	assert.True(t, capped, "the 5000-char result must be truncated")
	// uncapped: full result survives
	outUncapped, _ := newAgedArgCompactorFull(0, "user", -1, -1, false).Compact(body)
	assert.True(t, strings.Contains(string(outUncapped), strings.Repeat("x", 500)))
}

// TestAgedArgV4_ScrubNeutralizesFabricatedTranscripts: pure-text
// fabricated turns and call-bearing fabricated prefixes are replaced
// with the marker; prose that merely QUOTES the format survives; user
// messages are untouched; the scrub is idempotent.
func TestAgedArgV4_ScrubNeutralizesFabricatedTranscripts(t *testing.T) {
	c := newAgedArgCompactorFull(0, "user", 480, 640, true)
	body := v4TestBody(t, 0)
	out, stats := c.Compact(body)
	require.True(t, stats.Changed)
	s := string(out)
	assert.NotContains(t, s, "fabricated output") // pure-text exemplar scrubbed
	assert.NotContains(t, s, "fake")              // interleaved prefix scrubbed
	assert.Contains(t, s, v4ScrubMarker)          // markers present
	assert.Contains(t, s, "do not emit it")       // quoting prose survives verbatim

	// idempotence: a second pass changes nothing further
	out2, stats2 := c.Compact(out)
	assert.Equal(t, string(out), string(out2))
	assert.False(t, stats2.Changed, "scrub+restructure must be a fixed point")
}

// TestAgedArgV4_ScrubRunsOnBodiesWithoutToolCalls: the fast pre-filter
// must not skip pure-text fabricated turns (the window-0 poison shape:
// fabricated text, zero real calls anywhere).
func TestAgedArgV4_ScrubRunsOnBodiesWithoutToolCalls(t *testing.T) {
	body := []byte(`{"model":"glm-5.3","messages":[` +
		`{"role":"user","content":"go"},` +
		rawJSON(map[string]string{"role": "assistant", "content": "- Called `bash`(**command**: \"ls\")\n  - Result: fabricated"}) + "," +
		`{"role":"user","content":"again"}]}`)
	out, stats := newAgedArgCompactorFull(0, "user", 480, 640, true).Compact(body)
	assert.True(t, stats.Changed)
	assert.Contains(t, string(out), v4ScrubMarker)
	assert.NotContains(t, string(out), "- Called `")
}

// TestAgedArgV4_WindowStillProtectsWithV4: with window 2 the last two
// REAL tool calls ride the wire verbatim — the #2141 exemplar
// guarantee holds under every voice.
func TestAgedArgV4_WindowStillProtectsWithV4(t *testing.T) {
	body := v4TestBody(t, 0)
	for _, voice := range []string{"user", "sentinel", "legacy"} {
		c := newAgedArgCompactorFull(2, voice, 480, 640, true)
		out, _ := c.Compact(body)
		s := string(out)
		assert.Contains(t, s, `"call_c"`, "voice=%s: protected recent call must stay verbatim", voice)
	}
}

// TestAgedArgV4_GarbageVoiceFallsBackToUser: an unknown voice can
// never silently select the legacy poison shape at runtime.
func TestAgedArgV4_GarbageVoiceFallsBackToUser(t *testing.T) {
	c := newAgedArgCompactorFull(0, "banana", -1, -1, false)
	assert.Equal(t, "user", c.voiceOrDefault())
	out, _ := c.Compact(v4TestBody(t, 0))
	assert.True(t, strings.Contains(string(out), v4ToolLogOpen))
}

// TestAgedArgV4_ShrinksTheBody: v4 actually compacts — long results
// render head-capped, so the restructure reduces body bytes (v3 kept
// ~full payload mass, the #2141 residual).
func TestAgedArgV4_ShrinksTheBody(t *testing.T) {
	body := v4TestBody(t, 100000)
	out, stats := newAgedArgCompactorFull(0, "user", 480, 640, true).Compact(body)
	assert.True(t, stats.Changed)
	assert.Less(t, stats.BytesAfter, stats.BytesBefore/2, "v4 must halve a long-result body")
	_ = out
}

// TestAgedArgV4_FabricationDetector: fires once within the budget,
// handles signatures split across chunks and streams shorter than the
// budget, stays silent on clean content.
func TestAgedArgV4_FabricationDetector(t *testing.T) {
	sig := "- Called `bash`(**command**: \"ls\")\n  - Result: fabricated output"
	// split mid-signature across two chunks: the verdict lands at
	// Finish (accumulation below budget)
	d := newFabricationDetector()
	assert.False(t, d.Scan([]byte("data: {\"delta\":{\"content\":\""+sig[:20])))
	assert.False(t, d.Scan([]byte(sig[20:]+"\"}}")))
	assert.True(t, d.Finish())
	assert.False(t, d.Scan([]byte(sig)), "fires at most once")

	// mid-stream fire at the budget boundary: pad to the budget with
	// the signature inside, verdict lands ON the budget-reaching Scan
	d2 := newFabricationDetector()
	pad := strings.Repeat("p", v4DetectorBudget-len(sig)-24)
	assert.False(t, d2.Scan([]byte("pad:"+pad+sig)))
	assert.True(t, d2.Scan([]byte("more stream after the boundary")), "fires at the budget")

	// short stream: verdict at Finish
	d2b := newFabricationDetector()
	assert.False(t, d2b.Scan([]byte("short stream with "+sig)))
	assert.True(t, d2b.Finish())

	// clean content: never fires
	d3 := newFabricationDetector()
	for i := 0; i < 8; i++ {
		assert.False(t, d3.Scan([]byte("ordinary delta content, nothing to see here. ")))
	}
	assert.False(t, d3.Finish())

	// signature beyond the budget: not our class (late recaps are the
	// scrub's job, not the detector's)
	d4 := newFabricationDetector()
	assert.False(t, d4.Scan(make([]byte, v4DetectorBudget)))
	assert.False(t, d4.Scan([]byte(sig)))
	assert.False(t, d4.Finish())

	// nil-safety
	var nilD *fabricationDetector
	assert.False(t, nilD.Scan([]byte(sig)))
	assert.False(t, nilD.Finish())
}

// TestAgedArgV4_EnabledDefaultsMatchConfig: the zero-config compactor
// carries the v4 defaults (voice user, caps, scrub on).
func TestAgedArgV4_EnabledDefaultsMatchConfig(t *testing.T) {
	c := newAgedArgCompactor()
	assert.Equal(t, 2, c.RecentToolCalls)
	assert.Equal(t, "user", c.voiceOrDefault())
	assert.Equal(t, 480, c.ResultHead)
	assert.Equal(t, 640, c.ArgsHead)
	assert.True(t, c.Scrub)
}
