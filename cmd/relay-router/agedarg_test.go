// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// agedArgTestBody builds a body with nAged aged llmsafespaces calls
// (each followed by a bash call) and nRecent fresh llmsafespaces calls.
func agedArgTestBody(nAged, nRecent int) []byte {
	var msgs []string
	add := func(s string) { msgs = append(msgs, s) }
	bulk := strings.Repeat("charter prose for the aged bulk payload. ", 60)
	add(`{"role":"user","content":"begin"}`)
	for i := 0; i < nAged; i++ {
		add(`{"role":"assistant","content":"working","tool_calls":[{"id":"call_old_` + itoa(i) + `","type":"function","function":{"name":"llmsafespaces_board_create_task","arguments":"{\"acceptanceCriteria\":[{\"text\":\"c1\"},{\"text\":\"c2\"}],\"description\":\"` + bulk + `\",\"epicId\":\"epc-1\",\"tags\":[\"t\"],\"title\":\"old ` + itoa(i) + `\"}"}}]}`)
		add(`{"role":"tool","tool_call_id":"call_old_` + itoa(i) + `","content":"{\"ok\":true,\"task\":{\"id\":\"tsk-` + itoa(i) + `\"}}"}`)
		add(`{"role":"assistant","content":"done","tool_calls":[{"id":"call_bash","type":"function","function":{"name":"bash","arguments":"{\"command\":\"ls -la /workspace && git status --short && echo done\"}"}}]}`)
		add(`{"role":"tool","tool_call_id":"call_bash","content":"total 0"}`)
	}
	for i := 0; i < nRecent; i++ {
		add(`{"role":"assistant","content":"","tool_calls":[{"id":"call_new_` + itoa(i) + `","type":"function","function":{"name":"llmsafespaces_board_update_task","arguments":"{\"taskId\":\"tsk-` + itoa(i) + `\",\"setCriteriaMet\":{\"index\":0,\"met\":true}}"}}]}`)
		add(`{"role":"tool","tool_call_id":"call_new_` + itoa(i) + `","content":"{\"ok\":true}"}`)
	}
	add(`{"role":"user","content":"continue"}`)
	return []byte(`{"model":"glm-5.3","stream":false,"messages":[` + strings.Join(msgs, ",") + `],"max_tokens":4096}`)
}

func itoa(i int) string {
	if i == 0 {
		return "0"
	}
	digits := ""
	for i > 0 {
		digits = string(rune('0'+i%10)) + digits
		i /= 10
	}
	return digits
}

func parseMessages(t *testing.T, body []byte) []map[string]json.RawMessage {
	t.Helper()
	var top struct {
		Messages []map[string]json.RawMessage `json:"messages"`
	}
	require.NoError(t, json.Unmarshal(body, &top))
	return top.Messages
}

// TestAgedArgCompaction_StubsAgedLLMSafeSpacesArgs — v3: aged tool usage
// is restructured into plain text (params + results as bullets); call
// identity, results, and platform calls all survive as content; the
// tool_calls STRUCTURE is gone from the restructured messages.
func TestAgedArgCompaction_StubsAgedLLMSafeSpacesArgs(t *testing.T) {
	c := newAgedArgCompactorWindow(0) // restructure EVERYTHING (validated setting)
	body := agedArgTestBody(6, 2)
	out, stats := c.Compact(body)

	assert.True(t, stats.Changed)
	assert.Equal(t, 14, stats.CallsStubbed, "all tool calls restructured: 6 create + 6 bash + 2 update")

	msgs := parseMessages(t, out)
	// NO tool_calls anywhere in the restructured body
	for _, m := range msgs {
		_, has := m["tool_calls"]
		assert.False(t, has, "no tool_calls survive restructuring")
		role, hasRole := m["role"]
		if hasRole {
			assert.NotEqual(t, `"tool"`, string(role), "no role:tool messages survive")
		}
	}
	// the prose keeps full information: params + results verbatim
	joined := string(out)
	assert.Contains(t, joined, "Called `llmsafespaces_board_create_task`", "call recorded as a bullet")
	assert.Contains(t, joined, `**epicId**: \"epc-1\"`, "parameters visible (wire-escaped form)")
	assert.Contains(t, joined, `Result: {\"ok\":true,\"task\":{\"id\":\"tsk-0\"}}`, "results verbatim (wire-escaped form)")
	assert.Contains(t, joined, "charter prose for the aged bulk payload", "bulk payload content PRESERVED (lossless)")
	assert.Contains(t, joined, "Called `bash`", "platform calls restructured too (validated config)")
	assert.Contains(t, joined, `**command**: \"ls -la`, "platform params visible")
}

// TestAgedArgCompaction_DeterministicRendering — the v3 determinism
// contract: the same body restructures to byte-identical output on
// every pass (prefix-cache stability depends on it).
func TestAgedArgCompaction_DeterministicRendering(t *testing.T) {
	body := agedArgTestBody(4, 2)
	out1, _ := newAgedArgCompactorWindow(0).Compact(body)
	out2, _ := newAgedArgCompactorWindow(0).Compact(body)
	assert.Equal(t, string(out1), string(out2), "restructure is a pure function: byte-identical across passes")
}

// TestAgedArgCompaction_WindowProtectsRecentVerbatim — window > 0 keeps
// the last N tool calls in verbatim tool-call form (untested-in-prod
// tuning knob; the default is 0 = restructure everything).
func TestAgedArgCompaction_WindowProtectsRecentVerbatim(t *testing.T) {
	body := agedArgTestBody(6, 2)
	c := newAgedArgCompactorWindow(4)
	out, stats := c.Compact(body)
	require.True(t, stats.Changed)
	msgs := parseMessages(t, out)
	// the 4 most recent calls (2 bash+... positional: new_0, bash_tail?, new_1)
	// stay verbatim: their tool_calls survive
	verbatim := 0
	for _, m := range msgs {
		if _, ok := m["tool_calls"]; ok {
			verbatim++
		}
	}
	assert.Equal(t, 4, verbatim, "the window-protected calls (old_5, its bash, new_0, new_1) stay in 4 verbatim messages")

}

// TestAgedArgCompaction_IdempotentAcrossTurns — re-applying the
// transform to an already-restructured body changes nothing (there are
// no tool_calls left to restructure).
func TestAgedArgCompaction_IdempotentAcrossTurns(t *testing.T) {
	body := agedArgTestBody(3, 2)
	once, _ := newAgedArgCompactorWindow(0).Compact(body)
	twice, stats2 := newAgedArgCompactorWindow(0).Compact(once)
	assert.Equal(t, string(once), string(twice), "byte-stable: the restructured form re-renders identically")
	assert.False(t, stats2.Changed, "second pass is a no-op")
}

// TestAgedArgCompaction_PassthroughSafety — bodies without tool calls,
// without messages, or malformed are forwarded unchanged.
func TestAgedArgCompaction_PassthroughSafety(t *testing.T) {
	for name, body := range map[string][]byte{
		"no tool calls":  []byte(`{"model":"m","messages":[{"role":"user","content":"hi"}]}`),
		"no messages":    []byte(`{"model":"m"}`),
		"malformed body": []byte(`{"model":`),
	} {
		out, stats := newAgedArgCompactorWindow(0).Compact(body)
		assert.Equal(t, string(body), string(out), name+": passthrough")
		assert.False(t, stats.Changed, name+": unchanged")
	}
}

// TestAgedArgCompaction_UntouchedFieldsBytePreserved — unknown
// top-level fields, results, ids, and names survive.
func TestAgedArgCompaction_UntouchedFieldsBytePreserved(t *testing.T) {
	body := []byte(`{"future_field":{"nested":[1,2,{"deep":true}]},"max_tokens":10,"model":"m","messages":[{"role":"user","content":"hi"},{"role":"assistant","content":"","tool_calls":[{"id":"call_old_1","type":"function","function":{"name":"llmsafespaces_board_epic_activate","arguments":"{\"acknowledgeInactiveDeps\":true,\"epicId\":\"epc-x\"}"}}]},{"role":"tool","tool_call_id":"call_old_1","content":"{\"ok\":true}"}]}`)
	out, stats := newAgedArgCompactorWindow(0).Compact(body)
	require.True(t, stats.Changed)
	s := string(out)
	assert.Contains(t, s, `"future_field":{"nested":[1,2,{"deep":true}]}`, "unknown top-level fields preserved")
	assert.Contains(t, s, "Called `llmsafespaces_board_epic_activate`", "call bullet present")
	assert.Contains(t, s, "**acknowledgeInactiveDeps**: true", "boolean param visible")
	assert.Contains(t, s, `**epicId**: \"epc-x\"`, "id param visible")
	assert.Contains(t, s, `Result: {\"ok\":true}`, "result visible")
}

// TestAgedArgRenderMatchesReplayHarness — the python mirror
// (scripts/1949-aged-arg-replay.py) renders the same merged markdown
// as the Go transform for a fixed sample (semantic parity on a parsed
// representation — the cure bytes must match across the pin).
func TestAgedArgRenderMatchesReplayHarness(t *testing.T) {
	script := filepath.Join("..", "..", "scripts", "1949-aged-arg-replay.py")
	src, err := os.ReadFile(script)
	require.NoError(t, err, "the replay harness must ship beside this package")
	srcS := string(src)
	assert.Contains(t, srcS, "- Called `", "the harness renders the same bullet form")
	assert.Contains(t, srcS, "  - Result: ", "the harness renders the same result line")
	assert.NotContains(t, srcS, "arguments removed by relay",
		"the failed v1 prose stub must not survive in the harness")
	assert.Contains(t, srcS, "RESTRUCTURE_TOOL_CALLS = True",
		"the harness mirrors the v3 restructure (not stub/dot)")

	// Executed leg: the harness --print-stub prints the restructured
	// form of a FIXED sample body; the Go transform of the identical
	// body must render byte-identically (deterministic rendering parity
	// across the pin).
	var (
		foundInterp bool
		lastPath    string
		lastErr     error
		lastOut     []byte
	)
	// The sample carries < and & — the r2 finding 5 divergence (Go's
	// default Marshal HTML-escapes them; both sides now emit raw bytes).
	// KNOWN, DOCUMENTED divergence NOT covered here: non-integer number
	// FORMATS (Go json.Number preserves "1.50"; python re-serializes
	// "1.5") — semantic parity only for number formatting.
	sampleBody := []byte(`{"model":"glm-5.3","messages":[` +
		`{"role":"user","content":"go < & >"},` +
		`{"role":"assistant","content":"working","tool_calls":[{"id":"call_1","type":"function","function":{"name":"llmsafespaces_board_create_task","arguments":"{\"epicId\":\"epc-1 < & >\",\"title\":\"t\"}"}}]},` +
		`{"role":"tool","tool_call_id":"call_1","content":"{\"ok\":true}"}]}`)
	goOut, _ := newAgedArgCompactorWindow(0).Compact(sampleBody)
	// RAW-BYTES leg (r3 finding 3): parsed comparison cannot see HTML
	// escaping — \u003c parses back to < — so assert the literal bytes.
	assert.Contains(t, string(goOut), `epc-1 < & >`,
		"Go wire bytes carry < & > LITERALLY (no \u003c escaping — marshalTop and the merge marshal are escape-free)")
	var goParsed struct {
		Messages []struct{ Content string } `json:"messages"`
	}
	require.NoError(t, json.Unmarshal(goOut, &goParsed))
	require.Len(t, goParsed.Messages, 2)
	goRendered := goParsed.Messages[1].Content

	for _, interp := range []string{"python3", "python"} {
		path, lerr := exec.LookPath(interp)
		if lerr != nil {
			continue
		}
		foundInterp, lastPath = true, path
		captured, xerr := exec.Command(path, script, "--print-stub").CombinedOutput()
		if xerr == nil {
			pyRaw := strings.TrimSpace(string(captured))
			assert.Contains(t, pyRaw, `epc-1 < & >`,
				"python wire bytes carry < & > literally (ensure_ascii=False)")
			var pyParsed struct {
				Messages []struct{ Content string } `json:"messages"`
			}
			require.NoError(t, json.Unmarshal([]byte(pyRaw), &pyParsed))
			require.Len(t, pyParsed.Messages, 2)
			assert.Equal(t, goRendered, pyParsed.Messages[1].Content,
				"python mirror renders byte-identical markdown to the Go transform")
			return
		}
		lastErr, lastOut = xerr, captured
	}
	if foundInterp {
		t.Fatalf("replay harness failed to run under %s: %v; output: %q", lastPath, lastErr, lastOut)
	}
	t.Skip("no python interpreter on PATH — source-pin leg above still enforced")
}

// TestAgedArgMirrorProbe_AnomalyParity — the checked-in python mirror
// (the harness's "compacted" arm) must behave EXACTLY like the Go
// transform on anomaly shapes. r6 findings 1-3: the mirror must merge
// absent and null content (Go does), passthrough array/number content
// and role anomalies, and this test must FAIL LOUDLY when the mirror
// crashes (a crash silently skipped the leg with a false message).
// Both legs execute: the Go transform on the same bodies is the
// expected oracle, so the probe enforces PARITY, not hardcoded
// python behavior.
func TestAgedArgMirrorProbe_AnomalyParity(t *testing.T) {
	script := filepath.Join("..", "..", "scripts", "1949-aged-arg-replay.py")
	abs, err := filepath.Abs(script)
	require.NoError(t, err)

	// The anomaly bodies (one span each) and the GO ORACLE: what the
	// shipped transform does with each.
	shapes := []struct {
		name string
		msgs []string
	}{
		{"role_user", []string{
			`{"role":"user","content":"","tool_calls":[{"id":"c1","type":"function","function":{"name":"llmsafespaces_session_list","arguments":"{\"a\":1}"}}]}`,
			`{"role":"tool","tool_call_id":"c1","content":"{\"ok\":true}"}`}},
		{"role_absent", []string{
			`{"content":"","tool_calls":[{"id":"c1","type":"function","function":{"name":"llmsafespaces_session_list","arguments":"{\"a\":1}"}}]}`,
			`{"role":"tool","tool_call_id":"c1","content":"{\"ok\":true}"}`}},
		{"array_content", []string{
			`{"role":"assistant","content":[{"type":"text","text":"x"}],"tool_calls":[{"id":"c1","type":"function","function":{"name":"llmsafespaces_session_list","arguments":"{\"a\":1}"}}]}`,
			`{"role":"tool","tool_call_id":"c1","content":"{\"ok\":true}"}`}},
		{"num_content", []string{
			`{"role":"assistant","content":42,"tool_calls":[{"id":"c1","type":"function","function":{"name":"llmsafespaces_session_list","arguments":"{\"a\":1}"}}]}`,
			`{"role":"tool","tool_call_id":"c1","content":"{\"ok\":true}"}`}},
		{"null_content", []string{
			`{"role":"assistant","content":null,"tool_calls":[{"id":"c1","type":"function","function":{"name":"llmsafespaces_session_list","arguments":"{\"a\":1}"}}]}`,
			`{"role":"tool","tool_call_id":"c1","content":"{\"ok\":true}"}`}},
		{"non_dict_fn", []string{
			`{"role":"assistant","content":"","tool_calls":[{"id":"c1","type":"function","function":"garbage"}]}`}},
	}
	bodies := map[string]string{}
	goOracle := map[string]bool{}
	for _, sh := range shapes {
		body := `{"model":"m","messages":[` + strings.Join(sh.msgs, ",") + `]}`
		bodies[sh.name] = body
		_, stats := newAgedArgCompactorWindow(0).Compact([]byte(body))
		goOracle[sh.name] = stats.Changed
	}

	// Go leg is the oracle; the python mirror must MATCH it exactly.
	expected := map[string]bool{}
	for k, v := range goOracle {
		expected[k] = v
	}

	bodiesJSON, err := json.Marshal(bodies)
	require.NoError(t, err)

	handled := false
	var lastPath string
	var lastErr error
	var lastOut []byte
	for _, interp := range []string{"python3", "python"} {
		path, lerr := exec.LookPath(interp)
		if lerr != nil {
			continue
		}
		lastPath = path
		probeCode := `
import importlib.util, json, sys
spec = importlib.util.spec_from_file_location('mirror', sys.argv[1])
mod = importlib.util.module_from_spec(spec)
spec.loader.exec_module(mod)
bodies = json.loads(sys.argv[2])
out = {}
for name, body_text in bodies.items():
    # window 0 EXPLICITLY — this probe pins the anomaly-parity contract
    # against the Go window-0 oracle (newAgedArgCompactorWindow(0)); the
    # mirror's FUNCTION default is 2 (#2141), so the render pins pass
    # their window explicitly.
    _, n = mod.restructure(json.loads(body_text), 0)
    out[name] = (n > 0)
print(json.dumps(out))
`
		captured, xerr := exec.Command(path, "-c", probeCode, abs, string(bodiesJSON)).CombinedOutput()
		if xerr != nil {
			// r6 finding 2: a mirror CRASH is a DEFECT, not a skip —
			// the v6 draft skipped with a false "no python" message.
			t.Fatalf("mirror probe crashed under %s: %v; output: %q (a crash on any anomaly shape is a mirror defect)", path, xerr, captured)
		}
		var pyChanged map[string]bool
		require.NoError(t, json.Unmarshal(captured, &pyChanged), "probe output")
		for name, goChanged := range expected {
			pyChanged := pyChanged[name]
			assert.Equal(t, goChanged, pyChanged,
				"%s: mirror/relay parity — go changed=%v, mirror changed=%v", name, goChanged, pyChanged)
		}
		handled = true
		break
	}
	if !handled {
		t.Skip("no python interpreter on PATH — source pins above still enforced")
	}
	_ = lastErr
	_ = lastOut
	_ = lastPath
}

// TestAgedArgCompaction_MalformedEntriesLeftUntouched// TestAgedArgCompaction_MalformedEntriesLeftUntouched — a message whose
// tool_calls entries are malformed is forwarded as-is; the transform
// never breaks a request over garbage it cannot parse.
func TestAgedArgCompaction_MalformedEntriesLeftUntouched(t *testing.T) {
	body := []byte(`{"model":"m","messages":[{"role":"assistant","tool_calls":["garbage", 42]},{"role":"assistant","tool_calls":[{"id":"x","type":"function","function":{"name":"llmsafespaces_session_list","arguments":"{\"includeArchived\":true,\"sessionId\":\"ses-1\"}"}}]},{"role":"tool","tool_call_id":"x","content":"{\"ok\":true}"}]}`)
	out, stats := newAgedArgCompactorWindow(0).Compact(body)
	assert.True(t, stats.Changed, "the well-formed call (with its paired result) is still restructured")
	assert.Contains(t, string(out), `"garbage"`, "malformed entry preserved verbatim")
	assert.Contains(t, string(out), `**sessionId**: \"ses-1\"`, "params visible in the bullet")
}

// --- r1-review adversarial passthrough pins: the lossless-by-
// construction contract. Each anomaly span forwards VERBATIM — we never
// drop or reshape what we cannot perfectly pair (findings 1,2,3,5,7).

func TestAgedArgCompaction_OrphanResultPassthrough(t *testing.T) {
	// A tool message whose id matches no rendered call → the span is
	// forwarded verbatim (r1 finding 1: silently deleted in the v3 draft).
	body := []byte(`{"model":"m","messages":[` +
		`{"role":"assistant","content":"","tool_calls":[{"id":"call_1","type":"function","function":{"name":"llmsafespaces_session_list","arguments":"{\"includeArchived\":true}"}}]},` +
		`{"role":"tool","tool_call_id":"call_UNKNOWN","content":"{\"ok\":true}"},` +
		`{"role":"user","content":"go"}]}`)
	out, stats := newAgedArgCompactorWindow(0).Compact(body)
	assert.False(t, stats.Changed, "unpairable result → span passthrough")
	assert.Equal(t, string(body), string(out), "byte-verbatim")
}

func TestAgedArgCompaction_DuplicateResultIDPassthrough(t *testing.T) {
	// Two tool messages sharing one tool_call_id → passthrough (r1
	// finding 2: last-wins dropped the first result).
	body := []byte(`{"model":"m","messages":[` +
		`{"role":"assistant","content":"","tool_calls":[{"id":"call_1","type":"function","function":{"name":"llmsafespaces_session_list","arguments":"{\"includeArchived\":true}"}}]},` +
		`{"role":"tool","tool_call_id":"call_1","content":"{\"first\":true}"},` +
		`{"role":"tool","tool_call_id":"call_1","content":"{\"second\":true}"},` +
		`{"role":"user","content":"go"}]}`)
	out, stats := newAgedArgCompactorWindow(0).Compact(body)
	assert.False(t, stats.Changed, "duplicate result ids → span passthrough")
	assert.Equal(t, string(body), string(out), "byte-verbatim")
}

func TestAgedArgCompaction_NonStringResultContentPassthrough(t *testing.T) {
	// Array-shaped (parts) result content → passthrough (r1 finding 3:
	// content was dropped while the message was consumed).
	body := []byte(`{"model":"m","messages":[` +
		`{"role":"assistant","content":"","tool_calls":[{"id":"call_1","type":"function","function":{"name":"llmsafespaces_session_list","arguments":"{\"includeArchived\":true}"}}]},` +
		`{"role":"tool","tool_call_id":"call_1","content":[{"type":"text","text":"parts-shaped"}]},` +
		`{"role":"user","content":"go"}]}`)
	out, stats := newAgedArgCompactorWindow(0).Compact(body)
	assert.False(t, stats.Changed, "non-string result content → span passthrough")
	assert.Equal(t, string(body), string(out), "byte-verbatim")
}

func TestAgedArgCompaction_ArrayAssistantContentPassthrough(t *testing.T) {
	// Array-shaped assistant content → passthrough (r1 finding 4: the
	// content was silently dropped while bullets still rendered).
	body := []byte(`{"model":"m","messages":[` +
		`{"role":"assistant","content":[{"type":"text","text":"parts-shaped thinking"}],"tool_calls":[{"id":"call_1","type":"function","function":{"name":"llmsafespaces_session_list","arguments":"{\"includeArchived\":true}"}}]},` +
		`{"role":"tool","tool_call_id":"call_1","content":"{\"ok\":true}"},` +
		`{"role":"user","content":"go"}]}`)
	out, stats := newAgedArgCompactorWindow(0).Compact(body)
	assert.False(t, stats.Changed, "array assistant content → span passthrough")
	assert.Equal(t, string(body), string(out), "byte-verbatim")
}

func TestAgedArgCompaction_UnnameableCallPassthrough(t *testing.T) {
	// A call missing its function.name → the whole span passes through
	// (r1 finding 5: the call was skipped while its result was consumed).
	body := []byte(`{"model":"m","messages":[` +
		`{"role":"assistant","content":"","tool_calls":[{"id":"call_1","type":"function","function":{"arguments":"{\"a\":1}"}}]},` +
		`{"role":"tool","tool_call_id":"call_1","content":"{\"ok\":true}"},` +
		`{"role":"user","content":"go"}]}`)
	out, stats := newAgedArgCompactorWindow(0).Compact(body)
	assert.False(t, stats.Changed, "unnameable call → span passthrough")
	assert.Equal(t, string(body), string(out), "byte-verbatim")
}

func TestAgedArgCompaction_UnconsumedResultPassthrough(t *testing.T) {
	// r2 finding 1: an ORPHAN riding alongside a COMPLETE pair — the
	// one-directional v3 draft consumed and deleted it. Pairing must be
	// exactly bijective.
	body := []byte(`{"model":"m","messages":[` +
		`{"role":"assistant","content":"","tool_calls":[{"id":"call_1","type":"function","function":{"name":"llmsafespaces_session_list","arguments":"{\"includeArchived\":true}"}}]},` +
		`{"role":"tool","tool_call_id":"call_1","content":"{\"ok\":true}"},` +
		`{"role":"tool","tool_call_id":"call_UNKNOWN","content":"{\"orphan\":true}"},` +
		`{"role":"user","content":"go"}]}`)
	out, stats := newAgedArgCompactorWindow(0).Compact(body)
	assert.False(t, stats.Changed, "orphan result alongside a complete pair → span passthrough")
	assert.Equal(t, string(body), string(out), "byte-verbatim")
}

func TestAgedArgCompaction_NullResultContentPassthrough(t *testing.T) {
	// r2 finding 3 / r4 review: null RESULT content — JSON null into
	// *string is a silent no-op in Go; the v3 draft rendered an empty
	// Result line while consuming the message. Passthrough.
	body := []byte(`{"model":"m","messages":[` +
		`{"role":"assistant","content":"","tool_calls":[{"id":"call_1","type":"function","function":{"name":"llmsafespaces_session_list","arguments":"{\"includeArchived\":true}"}}]},` +
		`{"role":"tool","tool_call_id":"call_1","content":null},` +
		`{"role":"user","content":"go"}]}`)
	out, stats := newAgedArgCompactorWindow(0).Compact(body)
	assert.False(t, stats.Changed, "null result content → span passthrough")
	assert.Equal(t, string(body), string(out), "byte-verbatim")
}

func TestAgedArgCompaction_NullToolCallIDPassthrough(t *testing.T) {
	// r2 finding 2: null tool_call_id — null-into-string is a silent
	// no-op in Go; the v3 draft landed it in resultByID[""] (deleted).
	body := []byte(`{"model":"m","messages":[` +
		`{"role":"assistant","content":"","tool_calls":[{"id":"call_1","type":"function","function":{"name":"llmsafespaces_session_list","arguments":"{\"includeArchived\":true}"}}]},` +
		`{"role":"tool","tool_call_id":null,"content":"{\"vanishing\":true}"},` +
		`{"role":"user","content":"go"}]}`)
	out, stats := newAgedArgCompactorWindow(0).Compact(body)
	assert.False(t, stats.Changed, "null tool_call_id → span passthrough")
	assert.Equal(t, string(body), string(out), "byte-verbatim")
}

func TestAgedArgCompaction_UnknownAssistantFieldPassthrough(t *testing.T) {
	// r2 finding 3: a real glm wire field (reasoning_content) must not be
	// silently dropped by the {role, content} merge marshal.
	body := []byte(`{"model":"m","messages":[` +
		`{"role":"assistant","content":"working","reasoning_content":"hidden chain","tool_calls":[{"id":"call_1","type":"function","function":{"name":"llmsafespaces_session_list","arguments":"{\"includeArchived\":true}"}}]},` +
		`{"role":"tool","tool_call_id":"call_1","content":"{\"ok\":true}"},` +
		`{"role":"user","content":"go"}]}`)
	out, stats := newAgedArgCompactorWindow(0).Compact(body)
	assert.False(t, stats.Changed, "unknown assistant fields → span passthrough (lossless)")
	assert.Equal(t, string(body), string(out), "byte-verbatim")
}

func TestAgedArgCompaction_RoleFabricationPassthrough(t *testing.T) {
	// r3 finding 1: a span whose role is absent or not "assistant" is
	// never reshaped into an assistant turn (the merge hardcodes
	// role:assistant — fabrication).
	for _, tc := range []struct{ name, roleJSON string }{
		{"absent role", ""},
		{"user role", `"role":"user",`},
		{"null role", `"role":null,`},
	} {
		_ = tc
		var roleJSON string
		if tc.roleJSON != "" {
			roleJSON = tc.roleJSON
		}
		body := []byte(`{"model":"m","messages":[` +
			`{"role":"user","content":"hi"},` +
			`{` + roleJSON + `"content":"","tool_calls":[{"id":"call_1","type":"function","function":{"name":"llmsafespaces_session_list","arguments":"{\"includeArchived\":true}"}}]},` +
			`{"role":"tool","tool_call_id":"call_1","content":"{\"ok\":true}"},` +
			`{"role":"user","content":"go"}]}`)
		out, stats := newAgedArgCompactorWindow(0).Compact(body)
		assert.False(t, stats.Changed, tc.name+" → span passthrough (no role fabrication)")
		assert.Equal(t, string(body), string(out), "byte-verbatim")
	}
}

func TestAgedArgCompaction_DuplicateCallIDPassthrough(t *testing.T) {
	// r2 finding 7: duplicate CALL ids — one result would render on both
	// bullets (inconsistent with the any-anomaly-passthrough contract).
	body := []byte(`{"model":"m","messages":[` +
		`{"role":"assistant","content":"","tool_calls":[` +
		`{"id":"call_1","type":"function","function":{"name":"llmsafespaces_session_list","arguments":"{\"a\":1}"}},` +
		`{"id":"call_1","type":"function","function":{"name":"llmsafespaces_session_list","arguments":"{\"a\":2}"}}]},` +
		`{"role":"tool","tool_call_id":"call_1","content":"{\"ok\":true}"},` +
		`{"role":"user","content":"go"}]}`)
	out, stats := newAgedArgCompactorWindow(0).Compact(body)
	assert.False(t, stats.Changed, "duplicate call ids → span passthrough")
	assert.Equal(t, string(body), string(out), "byte-verbatim")
}

func TestAgedArgRenderArguments_TrailingBracketVerbatim(t *testing.T) {
	// r2 finding 4: More() is FALSE for a trailing `]` and Token()
	// ERRORS on it — the v3 draft fell through to a partial bullet.
	out := renderArguments(`{"a":1} ]`)
	assert.Contains(t, out, `"a":1} ]`, "the trailing ] rides verbatim (raw render, total function)")
}

func TestAgedArgRenderArguments_TrailingTokenVerbatim(t *testing.T) {
	// a trailing VALID token must also render raw (not silently dropped)
	out := renderArguments(`{"a":1} 42`)
	assert.Contains(t, out, `"a":1} 42`, "trailing valid token rides verbatim")
}

// TestAgedArgRenderArguments_MalformedTrailingContentVerbatim — a
// payload that parses as an object but carries trailing garbage renders
// the RAW inner text verbatim (total function; r1 finding 6: the draft
// rendered a partial bullet).
func TestAgedArgRenderArguments_MalformedTrailingContentVerbatim(t *testing.T) {
	out := renderArguments(`{"epicId":"epc-1"} GARBAGE`)
	assert.Contains(t, out, `"epicId":"epc-1"} GARBAGE`, "the raw payload rides verbatim inside the bullet (total function)")
}

func TestAgedArgRenderArguments_DuplicateKeysCollapseLastWins(t *testing.T) {
	// r1 finding 8: Go and python must agree on duplicate keys — last
	// value wins, first position kept, ONE bullet (the per-occurrence
	// rendering re-created the duplicate-key attractor).
	out := renderArguments(`{"epicId":"epc-first","epicId":"epc-second","force":true}`)
	assert.Equal(t, `**epicId**: "epc-second", **force**: true`, out)
}

// TestAgedArgCompactorDefaults — the default window matches the
// documented constant (2 = #2141: the last 2 tool calls stay in
// verbatim tool-call form so the model's context always holds fresh
// real-emission examples; <0 disables).
func TestAgedArgCompactorDefaults(t *testing.T) {
	c := newAgedArgCompactor()
	assert.Equal(t, 2, c.RecentToolCalls,
		"default 2 (#2141) — window 0 starves the model of every real tool_calls example and glm-5.3 pattern-continues the bullet format as fabricated text")
	var nilC *agedArgCompactor
	out, stats := nilC.Compact([]byte(`{"x":1}`))
	assert.Equal(t, []byte(`{"x":1}`), out, "nil compactor is a passthrough")
	assert.False(t, stats.Changed)
}

// --- #2141 born-red pins: the emission-starvation replay arms ---

// agedArg2141PoisonedTurn is the session's OWN prior fabricated
// transcript — the #2141 production shape (msg_23e0cc291001 /
// msg_23e1ac86f): a text-only assistant turn whose content is itself
// fabricated "- Called ..." bullets with duplicated/garbled result
// bodies. The restructure only rewrites tool_calls spans, so this
// poisoned TEXT passes through VERBATIM on every arm — the replay's B2
// arm stayed clean WITH it in context (0/9 fabricated), and the arms
// below must keep faithfully carrying it.
const agedArg2141PoisonMarker = "(dup relay) 2141-poison-marker consolidation is a filed follow-up."

var agedArg2141PoisonedTurn = strings.Join([]string{
	"- Called `read`(**filePath**: \"/workspace/fmd-web/web/src/pages/SearchHomePage.tsx\", **limit**: 50, **offset**: 595)",
	"  - Result: 595:           {pages.hasNextPage ? (",
	"596:             <Button",
	"597:             type=\"button\"",
	"599:             type=\"button\"",
	"...",
	"595:           {pages.hasNextPage ? (",
	"596:             <Button",
	"597:             type=\"button\"",
	"598:             variant=\"outline\"",
	"- Called `bash`(**command**: \"grep -n P1 docs/UX-AUDIT.md | head -20\", **workdir**: \"/workspace/fmd-web\")",
	"  - Result: 63: 1. **P0 — the v0.4.1 owner pain.** (garbled)",
	"  63: 1. **P0 — the v0.0/0.4.1 owner pain.** (dup, drifted body)",
	agedArg2141PoisonMarker,
	"",
}, "\n")

// agedArg2141ProdShapeBody builds the #2141 replay-arm context: a
// prod-shaped history — nCalls real tool calls (one per assistant
// message, each with its paired result), the poisoned fabricated turn
// mid-history, and a final user turn. One call per message keeps the
// window counting exact.
func agedArg2141ProdShapeBody(t *testing.T, nCalls int) []byte {
	t.Helper()
	var msgs []string
	add := func(s string) { msgs = append(msgs, s) }
	add(`{"role":"user","content":"orchestrate the board work"}`)
	for i := 0; i < nCalls; i++ {
		id := "call_" + itoa(i)
		var tool, args string
		switch i % 3 {
		case 0:
			tool = "read"
			args = `{"filePath":"/workspace/fmd-web/docs/UX-AUDIT.md","limit":50,"offset":` + itoa(100+i) + `}`
		case 1:
			tool = "llmsafespaces_board_read"
			args = `{"taskId":"tsk-` + itoa(i) + `"}`
		default:
			tool = "bash"
			args = `{"command":"grep -n P1 docs/UX-AUDIT.md | head -20","workdir":"/workspace/fmd-web"}`
		}
		add(`{"role":"assistant","content":"working","tool_calls":[{"id":"` + id + `","type":"function","function":{"name":"` + tool + `","arguments":` + jsonString(t, args) + `}}]}`)
		add(`{"role":"tool","tool_call_id":"` + id + `","content":"result body ` + itoa(i) + ` ok"}`)
		if i == nCalls/2 {
			// The poisoned fabricated turn mid-history (the failing
			// session's own stored corrupted text).
			add(`{"role":"assistant","content":` + jsonString(t, agedArg2141PoisonedTurn) + `}`)
		}
	}
	add(`{"role":"user","content":"continue the board work"}`)
	return []byte(`{"model":"glm-5.3","messages":[` + strings.Join(msgs, ",") + `]}`)
}

type agedArg2141Shape struct {
	callMsgs   int      // messages carrying verbatim tool_calls
	toolMsgs   int      // role:"tool" result messages
	bullets    int      // rendered "- Called `" bullets
	ids        []string // surviving verbatim call ids, in order
	poisonSeen bool     // the poisoned fabricated turn rides verbatim
}

func agedArg2141CountShape(t *testing.T, body []byte) agedArg2141Shape {
	t.Helper()
	var parsed struct {
		Messages []struct {
			Role      string `json:"role"`
			Content   string `json:"content"`
			ToolCalls []struct {
				ID string `json:"id"`
			} `json:"tool_calls"`
		} `json:"messages"`
	}
	require.NoError(t, json.Unmarshal(body, &parsed))
	var s agedArg2141Shape
	for _, m := range parsed.Messages {
		if len(m.ToolCalls) > 0 {
			s.callMsgs++
			for _, c := range m.ToolCalls {
				s.ids = append(s.ids, c.ID)
			}
		}
		if m.Role == "tool" {
			s.toolMsgs++
		}
		// Count RESTRUCTURED bullets only — the poisoned fabricated turn
		// carries its own (fake) bullets in the same format, which is
		// exactly the point of #2141; the fixture results
		// ("result body i ok") disambiguate the restructure's own
		// renderings from the session's stored poison.
		s.bullets += strings.Count(m.Content, "  - Result: result body ")
	}
	s.poisonSeen = strings.Contains(string(body), agedArg2141PoisonMarker)
	return s
}

// TestAgedArg2141_EmissionStarvationArms — the born-red replay-arm pin
// for the #2141 emission-corruption class. The live replay (issue
// #2141, exact-context, glm-5.3) proved the failure is the CONTEXT
// SHAPE, dose-dependently: window 0 leaves the model's history with
// ZERO real tool_calls messages — the only tool-usage format it ever
// sees is the restructure's own bullets, and it pattern-continues them
// as fabricated text (arm A0: 2/3 fabricated turns, the production
// signature reproduced exactly; arm B2 window 2: 0/9 fabricated, 9/9
// healthy, CLEAN even with the poisoned prior-turn text in context; C
// control clean). CI cannot run the live model — this pin fixes the
// causal precondition the replay validated: arm A0's output MUST be
// starved (zero real tool_calls, everything bullets, poison present)
// and arm B2's output MUST keep exactly the last 2 real calls
// verbatim with the poison still faithfully in context. The same
// shapes are asserted through the checked-in python mirror (the replay
// instrument itself) — the arms the harness runs are the arms this
// story validated.
func TestAgedArg2141_EmissionStarvationArms(t *testing.T) {
	const nCalls = 8
	body := agedArg2141ProdShapeBody(t, nCalls)

	// Arm A0 — window 0, the production shape until #2141: the
	// emission-template starvation. Born-red: this documents the defect
	// signature (reverting the default silently reintroduces it, and
	// B2's assertions below fail).
	out0, stats0 := newAgedArgCompactorWindow(0).Compact(body)
	require.True(t, stats0.Changed)
	require.Equal(t, nCalls, stats0.CallsStubbed, "window 0 restructures every call")
	s0 := agedArg2141CountShape(t, out0)
	assert.Zero(t, s0.callMsgs,
		"A0 starved: ZERO real tool_calls remain in context — the #2141 failure precondition (glm-5.3 then pattern-continues the only format it sees: the bullets)")
	assert.Zero(t, s0.toolMsgs, "A0: no role:tool results remain either")
	assert.Equal(t, nCalls, s0.bullets, "A0: every call rendered as a bullet")
	assert.True(t, s0.poisonSeen, "A0 faithfully contains the poison (the replay precondition)")

	// Arm B2 — window 2, the shape the #2141 replay validated (v3
	// rendering: bullets, uncapped, unscrubbed): fresh emission examples
	// always ride the wire; the poison rides verbatim and does not
	// re-poison (the replay's B2 was clean WITH it).
	require.Equal(t, 2, newAgedArgCompactor().RecentToolCalls, "the production default IS the B2 window")
	out2, stats2 := newAgedArgCompactorWindow(2).Compact(body)
	require.True(t, stats2.Changed)
	require.Equal(t, nCalls-2, stats2.CallsStubbed, "window 2 restructures all but the last 2 calls")
	s2 := agedArg2141CountShape(t, out2)
	assert.Equal(t, 2, s2.callMsgs, "B2: exactly TWO messages keep verbatim tool_calls")
	assert.Equal(t, 2, s2.toolMsgs, "B2: their two paired results stay role:tool messages")
	assert.Equal(t, []string{"call_" + itoa(nCalls-2), "call_" + itoa(nCalls-1)}, s2.ids,
		"B2 protects the LAST two calls (backward flatten)")
	assert.Equal(t, nCalls-2, s2.bullets, "B2: the older calls ride as bullets")
	assert.True(t, s2.poisonSeen, "B2: the poisoned prior-turn text is still present verbatim — and the live replay proved it does NOT re-poison at window 2")

	// Arm B2-v4 — the PRODUCTION DEFAULT since the v4 follow-up: same
	// window semantics (last 2 calls verbatim), user-voice tool logs
	// instead of bullets, and the poison SCRUBBED (the #2141 residual
	// was bullet mass + self-authored exemplars at scale — the scrub
	// breaks the self-amplification loop).
	out2v4, stats2v4 := newAgedArgCompactor().Compact(body)
	require.True(t, stats2v4.Changed)
	require.Equal(t, nCalls-2, stats2v4.CallsStubbed, "v4 default: window 2 still restructures all but the last 2 calls")
	s2v4 := agedArg2141CountShape(t, out2v4)
	assert.Equal(t, 2, s2v4.callMsgs, "v4: exactly TWO messages keep verbatim tool_calls")
	assert.Equal(t, 2, s2v4.toolMsgs, "v4: their two paired results stay role:tool messages")
	assert.Equal(t, []string{"call_" + itoa(nCalls-2), "call_" + itoa(nCalls-1)}, s2v4.ids,
		"v4 protects the LAST two calls (backward flatten)")
	assert.Zero(t, s2v4.bullets, "v4: user voice renders tool logs, not bullets")
	assert.False(t, s2v4.poisonSeen, "v4: the poisoned prior-turn text is SCRUBBED — the self-amplification loop is broken at the relay")
	assert.Contains(t, string(out2v4), v4ScrubMarker)

	// Mirror leg: the checked-in replay harness (python) must render
	// the SAME arm shapes — the instrument's window semantics are
	// pinned to the Go oracle (CI runs this leg wherever a python
	// interpreter exists; the source pins below run everywhere).
	script := filepath.Join("..", "..", "scripts", "1949-aged-arg-replay.py")
	abs, err := filepath.Abs(script)
	require.NoError(t, err)
	src, err := os.ReadFile(script)
	require.NoError(t, err)
	assert.Contains(t, string(src), "RECENT_TOOL_CALLS = 2",
		"the harness driver defaults to the #2141 validated window (mirror of agedArgDefaultWins)")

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
body = sys.argv[2]
marker = sys.argv[3]
res = {}
for w in (0, 2):
    out, n = mod.restructure(json.loads(body), w)
    msgs = json.loads(out)["messages"]
    real = [c["id"] for m in msgs if isinstance(m.get("tool_calls"), list)
            for c in m["tool_calls"]]
    tools = sum(1 for m in msgs if m.get("role") == "tool")
    bullets = sum(m.get("content", "").count("  - Result: result body ")
                  for m in msgs if isinstance(m.get("content"), str))
    res[str(w)] = {"stubbed": n, "ids": real, "tools": tools,
                   "bullets": bullets, "poison": marker in out}
print(json.dumps(res))
`
		captured, xerr := exec.Command(path, "-c", probeCode, abs, string(body), agedArg2141PoisonMarker).CombinedOutput()
		require.NoError(t, xerr, "mirror probe crashed under %s (output: %q) — a crash is a mirror defect", path, captured)
		var arms map[string]struct {
			Stubbed int      `json:"stubbed"`
			IDs     []string `json:"ids"`
			Tools   int      `json:"tools"`
			Bullets int      `json:"bullets"`
			Poison  bool     `json:"poison"`
		}
		require.NoError(t, json.Unmarshal(captured, &arms))

		a0 := arms["0"]
		assert.Equal(t, nCalls, a0.Stubbed, "mirror A0: every call restructured")
		assert.Empty(t, a0.IDs, "mirror A0 starved: zero real tool_calls (the #2141 failure precondition)")
		assert.Zero(t, a0.Tools)
		assert.Equal(t, nCalls, a0.Bullets, "mirror A0: every call a bullet")
		assert.True(t, a0.Poison, "mirror A0 carries the poison verbatim")

		b2 := arms["2"]
		assert.Equal(t, nCalls-2, b2.Stubbed, "mirror B2: all but the last 2 restructured")
		assert.Equal(t, []string{"call_" + itoa(nCalls-2), "call_" + itoa(nCalls-1)}, b2.IDs,
			"mirror B2 protects the LAST two calls — same backward flatten as Go")
		assert.Equal(t, 2, b2.Tools)
		assert.Equal(t, nCalls-2, b2.Bullets)
		assert.True(t, b2.Poison, "mirror B2 keeps the poisoned text verbatim")
		return
	}
	t.Skip("no python interpreter on PATH — Go-oracle legs and source pins above still enforced")
}

// TestAgedArg2141_AnomalyWindowParity — the red-team pass's 9-body
// Go-vs-mirror differential (rugged-keystone-blooms, vector b), folded
// as a CI table: anomalous and window-edge shapes must behave
// IDENTICALLY through the Go transform and the checked-in python
// mirror at BOTH window 0 and window 2 — the parity seam the replay
// instrument depends on (the red team probed it live; this pins it on
// every push). Shapes: multi-call spans at the window edge (the
// protected dose is >= N calls, not exactly N), protected spans
// carrying anomalies (forwarded verbatim — the model keeps its real
// call even when its result is unpairable), non-assistant
// tool_calls holders, unknown assistant fields, empty/null
// tool_calls, non-string arguments, and missing results.
func TestAgedArg2141_AnomalyWindowParity(t *testing.T) {
	call := func(id, name, args string) string {
		return `{"id":"` + id + `","type":"function","function":{"name":"` + name + `","arguments":` + jsonString(t, args) + `}}`
	}
	result := func(id, content string) string {
		return `{"role":"tool","tool_call_id":"` + id + `","content":` + jsonString(t, content) + `}`
	}
	span := func(prefix, calls string) string {
		return `{"role":"assistant","content":"` + prefix + `","tool_calls":[` + calls + `]}`
	}
	bodies := map[string]string{}
	add := func(name string, msgs ...string) {
		bodies[name] = `{"model":"m","messages":[` + strings.Join(msgs, ",") + `]}`
	}

	// 1. multi-call span in the window: 3 calls in ONE message; window 2
	// protects the last 2 POSITIONS but the span granularity forwards
	// all 3 (dose >= N).
	add("multi_call_span_in_window",
		`{"role":"user","content":"go"}`,
		span("three", call("a", "bash", `{"command":"ls"}`)+","+call("b", "read", `{"filePath":"/tmp/x"}`)+","+call("c", "bash", `{"command":"pwd"}`)),
		result("a", "a-out")+","+result("b", "b-out")+","+result("c", "c-out"),
		`{"role":"user","content":"end"}`)

	// 2. protected span + anomalous span + old clean span: the newest 2
	// positions span an anomaly (missing result) — forwarded verbatim.
	add("protected_anomalous_mixed",
		`{"role":"user","content":"go"}`,
		span("old", call("old1", "bash", `{"command":"ls"}`)),
		result("old1", "old-out"),
		`{"role":"assistant","content":"no result follows","tool_calls":[`+call("mid1", "bash", `{"command":"cd"}`)+`]}`,
		span("new", call("new1", "read", `{"filePath":"/tmp/y"}`)),
		result("new1", "new-out"),
		`{"role":"user","content":"end"}`)

	// 3. non-assistant tool_calls holder (role fabrication class): the
	// flatten counts its calls; the span never restructures.
	add("non_assistant_holder",
		`{"role":"user","content":"go"}`,
		`{"role":"user","content":"","tool_calls":[`+call("u1", "bash", `{"command":"ls"}`)+`]}`,
		result("u1", "u-out"),
		span("clean", call("c1", "read", `{"filePath":"/tmp/z"}`)),
		result("c1", "c-out"),
		`{"role":"user","content":"end"}`)

	// 4. unknown assistant field (real glm wire field class).
	add("unknown_assistant_field",
		`{"role":"user","content":"go"}`,
		`{"role":"assistant","content":"thinking","reasoning_content":"hidden","tool_calls":[`+call("r1", "bash", `{"command":"ls"}`)+`]}`,
		result("r1", "r-out"),
		span("clean", call("r2", "read", `{"filePath":"/tmp/w"}`)),
		result("r2", "r2-out"),
		`{"role":"user","content":"end"}`)

	// 5. empty tool_calls array (forwarded as-is on both).
	add("empty_tool_calls",
		`{"role":"user","content":"go"}`,
		`{"role":"assistant","content":"empty","tool_calls":[]}`,
		span("clean", call("e1", "bash", `{"command":"ls"}`)),
		result("e1", "e-out"),
		`{"role":"user","content":"end"}`)

	// 6. null tool_calls (forwarded as-is on both).
	add("null_tool_calls",
		`{"role":"user","content":"go"}`,
		`{"role":"assistant","content":"null","tool_calls":null}`,
		span("clean", call("n1", "bash", `{"command":"ls"}`)),
		result("n1", "n-out"),
		`{"role":"user","content":"end"}`)

	// 7. non-string arguments (passthrough span).
	add("non_string_arguments",
		`{"role":"user","content":"go"}`,
		`{"role":"assistant","content":"bad","tool_calls":[{"id":"x1","type":"function","function":{"name":"bash","arguments":42}}]}`,
		result("x1", "x-out"),
		span("clean", call("x2", "read", `{"filePath":"/tmp/v"}`)),
		result("x2", "x2-out"),
		`{"role":"user","content":"end"}`)

	// 8. missing result mid-history (unpairable — verbatim).
	add("missing_result",
		`{"role":"user","content":"go"}`,
		span("orphan", call("m1", "bash", `{"command":"ls"}`)),
		span("clean", call("m2", "read", `{"filePath":"/tmp/u"}`)),
		result("m2", "m-out"),
		`{"role":"user","content":"end"}`)

	// 9. mixed: several of the above in one body.
	add("mixed",
		`{"role":"user","content":"go"}`,
		span("old", call("k1", "bash", `{"command":"ls"}`)),
		result("k1", "k-out"),
		`{"role":"assistant","content":"bad","tool_calls":[{"id":"k2","type":"function","function":{"name":"bash","arguments":42}}]}`,
		result("k2", "k2-out"),
		`{"role":"assistant","content":"three","tool_calls":[`+call("k3", "bash", `{"command":"pwd"}`)+","+call("k4", "read", `{"filePath":"/tmp/t"}`)+`]}`,
		result("k3", "k3-out")+","+result("k4", "k4-out"),
		`{"role":"user","content":"end"}`)

	type shape struct {
		callMsgs int
		toolMsgs int
		bullets  int
		ids      []string
	}
	goShape := func(body string, window int) shape {
		out, _ := newAgedArgCompactorWindow(window).Compact([]byte(body))
		var parsed struct {
			Messages []struct {
				Role     string `json:"role"`
				Content  string `json:"content"`
				ToolCall []struct {
					ID string `json:"id"`
				} `json:"tool_calls"`
			} `json:"messages"`
		}
		require.NoError(t, json.Unmarshal(out, &parsed))
		var s shape
		for _, m := range parsed.Messages {
			if len(m.ToolCall) > 0 {
				s.callMsgs++
				for _, c := range m.ToolCall {
					s.ids = append(s.ids, c.ID)
				}
			}
			if m.Role == "tool" {
				s.toolMsgs++
			}
			s.bullets += strings.Count(m.Content, "  - Result: ")
		}
		return s
	}

	script := filepath.Join("..", "..", "scripts", "1949-aged-arg-replay.py")
	abs, err := filepath.Abs(script)
	require.NoError(t, err)
	for _, interp := range []string{"python3", "python"} {
		path, lerr := exec.LookPath(interp)
		if lerr != nil {
			continue
		}
		bodiesJSON, err := json.Marshal(bodies)
		require.NoError(t, err)
		probeCode := `
import importlib.util, json, sys
spec = importlib.util.spec_from_file_location('mirror', sys.argv[1])
mod = importlib.util.module_from_spec(spec)
spec.loader.exec_module(mod)
bodies = json.loads(sys.argv[2])
res = {}
for name, body_text in bodies.items():
    res[name] = {}
    for w in (0, 2):
        out, _ = mod.restructure(json.loads(body_text), w)
        msgs = json.loads(out)["messages"]
        real = [c["id"] for m in msgs if isinstance(m.get("tool_calls"), list)
                for c in m["tool_calls"]]
        call_msgs = sum(1 for m in msgs if isinstance(m.get("tool_calls"), list)
                        and m["tool_calls"])
        tools = sum(1 for m in msgs if m.get("role") == "tool")
        bullets = sum(m.get("content", "").count("  - Result: ")
                      for m in msgs if isinstance(m.get("content"), str))
        res[name][str(w)] = {"call_msgs": call_msgs,
                             "ids": real, "tools": tools, "bullets": bullets}
print(json.dumps(res))
`
		captured, xerr := exec.Command(path, "-c", probeCode, abs, string(bodiesJSON)).CombinedOutput()
		require.NoError(t, xerr, "mirror probe crashed under %s (output: %q)", path, captured)
		var mirror map[string]map[string]struct {
			CallMsgs int      `json:"call_msgs"`
			IDs      []string `json:"ids"`
			Tools    int      `json:"tools"`
			Bullets  int      `json:"bullets"`
		}
		require.NoError(t, json.Unmarshal(captured, &mirror))

		for name, body := range bodies {
			for _, w := range []int{0, 2} {
				g := goShape(body, w)
				if g.ids == nil {
					g.ids = []string{}
				}
				m := mirror[name][strconv.Itoa(w)]
				assert.Equal(t, m.CallMsgs, g.callMsgs,
					"%s window %d: mirror/Go call-message count parity", name, w)
				assert.Equal(t, m.IDs, g.ids,
					"%s window %d: mirror/Go surviving call ids parity (order included)", name, w)
				assert.Equal(t, m.Tools, g.toolMsgs,
					"%s window %d: mirror/Go tool-message count parity", name, w)
				assert.Equal(t, m.Bullets, g.bullets,
					"%s window %d: mirror/Go bullet count parity", name, w)
			}
		}
		return
	}
	t.Skip("no python interpreter on PATH — source pins above still enforced")
}
