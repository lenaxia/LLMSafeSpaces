// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package opencode

// The class-level guard for issue #730's part-shape drift family
// (owner directive 2026-12-13, tsk-cozy-wolfhound-rushes).
//
// The 2.4.5 pin landed with tool calls rendering degraded
// ("[Tool: write] Output: …") because a field the renderer keys on
// (the file tools' input key, filePath → path) drifted and NOTHING
// reddened: every fixture pinned identity/output-shaped fields, not
// the input's presence. This test walks the FULL pinned history
// fixture matrix — every wire shape the platform has ever pinned
// (V1 legacy-nested 1.15.12, V1 flat 1.18.10, V2 store 1.18.15, V2
// store 2.4.5) — and asserts, per wire tool part, the CLASS invariant:
//
//   1. a wire tool part ALWAYS yields a contract ToolPart (a parser
//      that misses the shape makes the part VANISH — the original #730
//      outage class),
//   2. the tool identity (name, callID) rides the contract part,
//   3. a wire input ALWAYS rides the contract input, JSON-intact —
//      an input the translator cannot extract FAILS loudly here,
//      never silently degrades downstream.
//
// The matrix is drift-EXTENDING by design: a new opencode pin adds its
// fixture to `matrix` (and to testdata/); a rename upstream breaks
// legs 1-3 here at the seam, not in the session view.

import (
	"encoding/json"
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/pkg/session"
)

// wireTool is one tool part observed on a RAW fixture wire, before any
// platform parsing: the collector is shape-agnostic (nested, flat,
// store) so it keeps working when the translator changes.
type wireTool struct {
	callID   string
	name     string
	input    json.RawMessage // nil when the wire part carries no input
	location string          // where the input was found (for failure messages)
}

// collectV1WireTools walks a V1 history array (ocMessage shape): the
// legacy nested part ("tool": {...}) and the flat string part
// ("tool": "name" with callID/state hoisted to the part).
func collectV1WireTools(t *testing.T, body []byte) []wireTool {
	t.Helper()
	var raw []map[string]any
	require.NoError(t, json.Unmarshal(body, &raw), "V1 fixture must be a message array")
	var tools []wireTool
	for mi, m := range raw {
		parts, _ := m["parts"].([]any)
		for pi, pAny := range parts {
			p, ok := pAny.(map[string]any)
			if !ok || p["type"] != "tool" {
				continue
			}
			where := fmtLoc("msg[%d].parts[%d]", mi, pi)
			switch tv := p["tool"].(type) {
			case map[string]any: // legacy nested (≤1.15.x)
				wt := wireTool{
					callID:   str(tv["callID"]),
					name:     str(tv["name"]),
					location: where + ".tool",
				}
				if in, ok := tv["input"]; ok {
					wt.input = mustJSONMatrix(t, in)
				}
				tools = append(tools, wt)
			case string: // flat (1.18.10+)
				wt := wireTool{callID: str(p["callID"]), name: tv, location: where}
				if state, ok := p["state"].(map[string]any); ok {
					if in, ok := state["input"]; ok {
						wt.input = mustJSONMatrix(t, in)
						wt.location += ".state"
					}
				}
				tools = append(tools, wt)
			case nil:
				// "tool": null — the V1 wire's degenerate part; the
				// translator deliberately skips it (no invariant).
			default:
				t.Fatalf("%s: unrecognized tool wire kind %T — extend the collector (class guard)", where, tv)
			}
		}
	}
	return tools
}

// collectV2WireTools walks a V2 store envelope ({data: [...]}): tool
// content parts carry id/name at the part level and state.input inside.
func collectV2WireTools(t *testing.T, body []byte) []wireTool {
	t.Helper()
	var env struct {
		Data []struct {
			Content []map[string]any `json:"content"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal(body, &env), "V2 fixture must be a {data:[...]} envelope")
	var tools []wireTool
	for mi, m := range env.Data {
		for ci, c := range m.Content {
			if c["type"] != "tool" {
				continue
			}
			wt := wireTool{
				callID:   str(c["id"]),
				name:     str(c["name"]),
				location: fmtLoc("data[%d].content[%d]", mi, ci),
			}
			if state, ok := c["state"].(map[string]any); ok {
				if in, ok := state["input"]; ok {
					wt.input = mustJSONMatrix(t, in)
					wt.location += ".state"
				}
			}
			tools = append(tools, wt)
		}
	}
	return tools
}

var matrix = []struct {
	name    string
	fixture string
	v2      bool
}{
	{"V1 legacy nested 1.15.12", "history_1_15_12_nested_tool.json", false},
	{"V1 flat 1.18.10", "history_1_18_10_flat_tool.json", false},
	{"V2 store 1.18.15", "v2_messages_1_18_15.json", true},
	{"V2 store 2.4.5", "history_2_4_5_store_tool.json", true},
}

// TestGoldenFixtureMatrix_ToolInputAlwaysRides is the class-level
// contract test: every pinned wire tool part translates with its
// identity AND its input intact. An input the translator cannot
// extract redden here — the silent degradation that let 2.4.5 land is
// unavailable by construction.
func TestGoldenFixtureMatrix_ToolInputAlwaysRides(t *testing.T) {
	for _, tc := range matrix {
		t.Run(tc.name, func(t *testing.T) {
			body := loadFixture(t, tc.fixture)

			var wireTools []wireTool
			if tc.v2 {
				wireTools = collectV2WireTools(t, body)
			} else {
				wireTools = collectV1WireTools(t, body)
			}
			require.NotEmpty(t, wireTools, "fixture must carry at least one tool part (a matrix leg with no tools pins nothing)")

			// Translate through the same paths production uses.
			var msgs []session.Message
			if tc.v2 {
				var env struct {
					Data []V2Message `json:"data"`
				}
				require.NoError(t, json.Unmarshal(body, &env))
				for _, m := range env.Data {
					msgs = append(msgs, translateV2Message(m))
				}
			} else {
				var downgraded int
				var err error
				msgs, _, downgraded, err = ParseHistoryWire(body, "ws-matrix")
				require.NoError(t, err)
				require.Zero(t, downgraded, "no message may be downgraded on a pinned shape")
			}

			// Index the contract tool parts by callID (fallback: name).
			byCallID := map[string]*session.ToolPart{}
			byName := map[string]*session.ToolPart{}
			for i := range msgs {
				for j := range msgs[i].Parts {
					p := &msgs[i].Parts[j]
					if p.Type != session.PartTool || p.Tool == nil {
						continue
					}
					if p.Tool.CallID != "" {
						byCallID[p.Tool.CallID] = p.Tool
					}
					if p.Tool.Name != "" {
						byName[p.Tool.Name] = p.Tool
					}
				}
			}

			for _, wt := range wireTools {
				var got *session.ToolPart
				if wt.callID != "" {
					got = byCallID[wt.callID]
				}
				if got == nil && wt.name != "" {
					got = byName[wt.name]
				}
				// CLASS RULE 1 — the part must not vanish.
				require.NotNil(t, got, "%s (callID=%q name=%q): wire tool part produced NO contract ToolPart — the parser missed the shape (issue #730 class)",
					wt.location, wt.callID, wt.name)
				// CLASS RULE 2 — identity rides.
				assert.Equal(t, wt.name, got.Name, "%s: tool name drifted between wire and contract", wt.location)
				if wt.callID != "" {
					assert.Equal(t, wt.callID, got.CallID, "%s: callID drifted between wire and contract", wt.location)
				}
				// CLASS RULE 3 — the input rides, JSON-intact; an
				// input present on the wire but empty in the contract
				// FAILS here (loud), never downstream.
				if wt.input != nil {
					require.NotEmpty(t, got.Input,
						"%s: wire carries tool input (%s) but the contract part's Input is EMPTY — unextractable input (issue #730 class: would render degraded downstream)",
						wt.location, wt.location)
					assert.JSONEq(t, string(wt.input), string(got.Input),
						"%s: contract input differs from the wire input", wt.location)
				}
			}
		})
	}
}

func fmtLoc(format string, args ...int) string {
	return fmt.Sprintf(format, args[0], args[1])
}

func str(v any) string {
	s, _ := v.(string)
	return s
}

func mustJSONMatrix(t *testing.T, v any) json.RawMessage {
	t.Helper()
	b, err := json.Marshal(v)
	require.NoError(t, err)
	return b
}
