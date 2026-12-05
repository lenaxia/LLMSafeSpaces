// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"encoding/json"
	"os/exec"
	"path/filepath"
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
// fabricated turns are DROPPED from the wire list and call-bearing
// fabricated prefixes keep their structure with EMPTY content — NO
// textual marker rides the wire (the marker variant was replay-
// rejected: any assistant-voice text is an attractor). Prose that
// merely QUOTES the format survives; the scrub is idempotent.
func TestAgedArgV4_ScrubNeutralizesFabricatedTranscripts(t *testing.T) {
	c := newAgedArgCompactorFull(0, "user", 480, 640, true)
	body := v4TestBody(t, 0)
	out, stats := c.Compact(body)
	require.True(t, stats.Changed)
	s := string(out)
	assert.NotContains(t, s, "fabricated output") // pure-text exemplar dropped
	assert.NotContains(t, s, "fake")              // interleaved prefix emptied
	assert.NotContains(t, s, "[relay-scrub")      // NO textual marker rides the wire
	assert.Contains(t, s, "do not emit it")       // quoting prose survives verbatim
	// the call-bearing fabricated message survives structurally: its
	// tool_calls pair the a.go b.go result, which renders in the tool log
	assert.Contains(t, s, "a.go b.go")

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
	assert.NotContains(t, string(out), "- Called `")
	// the pure-text fabricated turn is DROPPED, not emptied
	msgs := msgsOf(t, out)
	assert.Len(t, msgs, 2, "go + again only — the fabricated turn is gone")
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

// TestAgedArgV4_MirrorScrubParity — the r0 review's parity gap: the
// mirror-parity probes only exercised the v3 window shape (legacy
// voice, scrub off), which let the shipped Go scrub drift from the
// mirror (marker-replace vs drop/empty) with all suites green. This
// probe runs the v4 DEFAULT config (user voice, caps, scrub on)
// through BOTH the Go compactor and the python mirror on
// fabricated-turn bodies and pins full shape parity: the message
// sequence (roles + contents) must be IDENTICAL. Go is the oracle.
func TestAgedArgV4_MirrorScrubParity(t *testing.T) {
	script := filepath.Join("..", "..", "scripts", "1949-aged-arg-replay.py")
	abs, err := filepath.Abs(script)
	require.NoError(t, err)

	bodies := map[string]string{
		// pure-text fabricated turn + a real span + quoting prose
		"pure_text_fake": `{"model":"m","messages":[` +
			`{"role":"user","content":"go"},` +
			rawJSON(map[string]string{"role": "assistant", "content": "- Called `bash`(**command**: \"ls\")\n  - Result: fabricated output"}) + "," +
			`{"role":"assistant","content":"working","tool_calls":[{"id":"c1","type":"function","function":{"name":"bash","arguments":"{\"command\":\"ls -la /workspace\"}"}}]},` +
			`{"role":"tool","tool_call_id":"c1","content":"total 0"},` +
			rawJSON(map[string]string{"role": "assistant", "content": "The format looks like \"- Called `bash`(...)\" — do not emit it."}) + `]}`,
		// interleaved fabricated prefix + real call (the escalation class)
		"interleaved_fake": `{"model":"m","messages":[` +
			`{"role":"user","content":"go"},` +
			rawJSON(map[string]any{"role": "assistant", "content": "- Called `bash`(**command**: \"echo hi\")\n  - Result: fake",
				"tool_calls": []map[string]any{{"id": "c2", "type": "function",
					"function": map[string]string{"name": "glob", "arguments": `{"pattern":"*.go"}`}}}}) + "," +
			`{"role":"tool","tool_call_id":"c2","content":"a.go"}]}`,
		// no fabricated content: pure restructure parity under v4
		"clean": `{"model":"m","messages":[` +
			`{"role":"user","content":"go"},` +
			`{"role":"assistant","content":"checking","tool_calls":[{"id":"c3","type":"function","function":{"name":"grep","arguments":"{\"pattern\":\"x\",\"path\":\"cmd\"}"}}]},` +
			`{"role":"tool","tool_call_id":"c3","content":"match"}]}`,
	}

	type wireMsg struct {
		Role    string          `json:"role"`
		Content string          `json:"content"`
		Rest    json.RawMessage `json:"-"`
	}
	parseMsgs := func(body []byte) []wireMsg {
		var top struct {
			Messages []wireMsg `json:"messages"`
		}
		require.NoError(t, json.Unmarshal(body, &top))
		return top.Messages
	}

	goOut := map[string][]wireMsg{}
	for name, body := range bodies {
		out, _ := newAgedArgCompactorFull(0, "user", 480, 640, true).Compact([]byte(body))
		goOut[name] = parseMsgs(out)
	}

	bodiesJSON, err := json.Marshal(bodies)
	require.NoError(t, err)

	handled := false
	for _, interp := range []string{"python3", "python"} {
		path, lerr := exec.LookPath(interp)
		if lerr != nil {
			continue
		}
		probeCode := `
import importlib.util, json, sys
spec = importlib.util.spec_from_file_location('mirror', sys.argv[1])
mod = importlib.util.module_from_spec(spec)
spec.loader.exec_module(mod)
bodies = json.loads(sys.argv[2])
out = {}
for name, body_text in bodies.items():
    body = json.loads(body_text)
    # v4 default config — MUST match the Go oracle's
    # newAgedArgCompactorFull(0, "user", 480, 640, true)
    rendered, _ = mod.restructure(body, 0, "user", 480, 640, True)
    out[name] = json.loads(rendered)["messages"]
print(json.dumps(out))
`
		captured, xerr := exec.Command(path, "-c", probeCode, abs, string(bodiesJSON)).CombinedOutput()
		if xerr != nil {
			t.Fatalf("v4 mirror probe crashed under %s: %v; output: %q (a crash is a mirror defect — the r0 drift class)", path, xerr, captured)
		}
		var pyOut map[string][]wireMsg
		require.NoError(t, json.Unmarshal(captured, &pyOut), "probe output")
		for name, goMsgs := range goOut {
			pyMsgs := pyOut[name]
			assert.Equal(t, len(goMsgs), len(pyMsgs),
				"%s: message-count parity (the drop/empty scrub must drop the same turns)", name)
			for i := range goMsgs {
				if i < len(pyMsgs) {
					assert.Equal(t, goMsgs[i].Role, pyMsgs[i].Role, "%s msg %d: role parity", name, i)
					assert.Equal(t, goMsgs[i].Content, pyMsgs[i].Content, "%s msg %d: content parity (scrub + voice + caps must render identically)", name, i)
				}
			}
		}
		handled = true
		break
	}
	if !handled {
		t.Skip("no python interpreter on PATH — the source-shape pins above still enforced")
	}
}
