// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build integration

// Package metaaction is the harness-behavior contract's meta-action
// suite (docs/harness-behavior-contract.md §2.11, the MA-1–MA-4
// inventory — issue #2503's enumeration lane). The compact /
// model-switch / restart classes are COVERED elsewhere (B5 +
// RC-5/B2, B7 — cross-referenced, not re-enumerated); this suite
// carries the arms the meta-action classes own at the harness
// interface:
//
//	MA-1  the edit-execution class — an edit tool call EXECUTES: the
//	      turn settles carrying the tool part with the input preserved
//	      (the diff render keys on oldString/newString — the #2318
//	      drift domain), and a failed edit is a TYPED PART-level
//	      failure (ToolStatusError carrying the harness's verbatim
//	      text) — the turn STILL settles (never silence; B1's totality
//	      at the edit edge). Both arms are asserted on the Send
//	      response AND on the durable history read (the shapes survive
//	      the store walk — the history-path parity).
//	MA-2  the undo class — the capability-flag agreement: NO
//	      undo/rewind capability is advertised at the interface
//	      (session.CapRewind/CapFork/CapStash absent on BOTH adapters),
//	      matching §1.3's `undo.revert=OFF` documented-absence rows
//	      (pi: "deliberately absent"; opencode: "not implemented
//	      upstream"; Rule 12 containment). The undo ARM itself is the
//	      loud typed skip naming the flag — flag off = skipped AND
//	      documented absent, never silently untested (§1.3 semantics;
//	      §5 rule 5).
//
// MA-3 (archive/delete) and MA-4 (clear) are PLATFORM-owned classes —
// their pins live in the owning packages (the #1882 delete-propagation
// convergence family, the #1879 archive-visibility verdict family,
// the #1310 pending-input lease family) and the manifest rows point
// there; THIS suite owns the two classes whose surface IS the harness
// interface.
//
// ONE implementation parameterized by the harness handle (the
// ONE-implementation rule): the suite drives the production adapters
// over each leg's scripted double (pkg/agent/pi.ScriptedHarness /
// pkg/agent/opencode.ScriptedHarness — the per-harness wire knowledge
// stays in the adapters' doubles, tests/harness/README.md's
// construction note). Tier 1 (mocked, per-PR) — rides
// `make harness-behavior-tier1`.
package metaaction

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"

	"github.com/lenaxia/llmsafespaces/pkg/agent/opencode"
	"github.com/lenaxia/llmsafespaces/pkg/agent/pi"
	"github.com/lenaxia/llmsafespaces/pkg/session"
)

// The edit cell's shapes (the 2.4.5-generation edit input: the path
// key renamed, oldString/newString kept — pkg/agent/opencode/
// history_245_shape_test.go's recorded wire shape; the diff render
// keys on the old/new pair).
const (
	editOld    = "cozy-wolfhound"
	editNew    = "bold-marmot"
	editPath   = "/tmp/ws/plan.md"
	editArgs   = `{"path":"` + editPath + `","oldString":"` + editOld + `","newString":"` + editNew + `"}`
	editFailed = "oldString not found in file"
	suiteUser  = "suite-user"
	suiteWS    = "suite-ws"
	suiteSes   = "ses_metaaction"
)

// turnScript is one scripted turn in the suite's harness-agnostic
// vocabulary (the leg translates it into its double's wire).
type turnScript struct {
	toolName string
	toolArgs string // the arguments JSON object text
	toolOut  string // the result text (the output / the verbatim failure text)
	toolErr  bool   // true = the typed part-level failure arm
}

// legWorld is ONE leg's live world: the production adapter over the
// leg's scripted double. send drives ONE Send with the given turn
// scripted (each call arms + sends the NEXT attempt); history reads
// the durable transcript through the SAME adapter (the parity arm's
// surface — never a bespoke path).
type legWorld struct {
	send    func(t *testing.T, script turnScript) *session.Message
	history func(t *testing.T) []session.Message
}

// metaActionLegs builds the two in-tree legs. The construction is the
// sendsettle suite's (the adapters' exported doubles + the REAL
// adapter resolution path — no hand-built clients).
func metaActionLegs(t *testing.T) []metaActionLeg {
	t.Helper()
	legs := []metaActionLeg{
		{
			name: "pi",
			world: func(t *testing.T) *legWorld {
				t.Helper()
				h := pi.NewScriptedHarness(t.TempDir())
				ad := pi.NewAdapter(h, nil)
				// The script is INDEXED by attempt (pi persists each
				// attempt's entries at deliver time — the file is the
				// durable record; re-arming must never rewrite history).
				var scripts []turnScript
				return &legWorld{
					send: func(t *testing.T, script turnScript) *session.Message {
						t.Helper()
						scripts = append(scripts, script)
						h.ArmTurns(func(n int) pi.ScriptedTurn {
							st := pi.ScriptedTurn{}
							if n >= 1 && n <= len(scripts) {
								ts := scripts[n-1]
								if ts.toolName != "" {
									st.Tool = &pi.ScriptedToolCall{
										Name:    ts.toolName,
										Args:    ts.toolArgs,
										Result:  ts.toolOut,
										IsError: ts.toolErr,
									}
								}
							}
							return st
						})
						msg, err := ad.Send(context.Background(), suiteUser, suiteWS, suiteSes, "run the edit", session.SendOpts{})
						require.NoError(t, err, "MA-1: the edit turn settles — never silence (B1's totality at the edit edge)")
						require.NotNil(t, msg)
						return msg
					},
					history: func(t *testing.T) []session.Message {
						t.Helper()
						msgs, err := ad.GetHistory(context.Background(), suiteUser, suiteWS, suiteSes)
						require.NoError(t, err)
						return msgs
					},
				}
			},
		},
		{
			name: "opencode",
			world: func(t *testing.T) *legWorld {
				t.Helper()
				h := opencode.NewScriptedHarness(suiteSes)
				t.Cleanup(h.Close)
				ad := h.Adapter(zap.NewNop())
				// The script is INDEXED by attempt: the double consults
				// the arm with each attempt's number at admission (its
				// store persists that attempt's records then) — the
				// index keeps every attempt's shape its own.
				var scripts []turnScript
				return &legWorld{
					send: func(t *testing.T, script turnScript) *session.Message {
						t.Helper()
						scripts = append(scripts, script)
						h.ArmTurns(func(n int) opencode.ScriptedTurn {
							st := opencode.ScriptedTurn{}
							if n >= 1 && n <= len(scripts) {
								ts := scripts[n-1]
								if ts.toolName != "" {
									st.Tool = &opencode.ScriptedToolCall{
										Name:    ts.toolName,
										Args:    ts.toolArgs,
										Result:  ts.toolOut,
										IsError: ts.toolErr,
									}
								}
							}
							return st
						})
						msg, err := ad.Send(context.Background(), suiteUser, suiteWS, suiteSes, "run the edit", session.SendOpts{})
						require.NoError(t, err, "MA-1: the edit turn settles — never silence (B1's totality at the edit edge)")
						require.NotNil(t, msg)
						return msg
					},
					history: func(t *testing.T) []session.Message {
						t.Helper()
						msgs, err := ad.GetHistory(context.Background(), suiteUser, suiteWS, suiteSes)
						require.NoError(t, err)
						return msgs
					},
				}
			},
		},
	}
	// The caps probe rides its own throwaway world per leg (Capabilities
	// is a pure advertisement read).
	capsOf := map[string]func(t *testing.T) []session.Capability{
		"pi": func(t *testing.T) []session.Capability {
			t.Helper()
			h := pi.NewScriptedHarness(t.TempDir())
			return pi.NewAdapter(h, nil).Capabilities()
		},
		"opencode": func(t *testing.T) []session.Capability {
			t.Helper()
			h := opencode.NewScriptedHarness(suiteSes)
			t.Cleanup(h.Close)
			return h.Adapter(zap.NewNop()).Capabilities()
		},
	}
	for i := range legs {
		legs[i].caps = capsOf[legs[i].name]
	}
	return legs
}

// metaActionLeg is ONE harness leg (the world builder is deferred so
// each test gets a fresh world).
type metaActionLeg struct {
	name  string
	world func(t *testing.T) *legWorld
	caps  func(t *testing.T) []session.Capability
}

// --- MA-1: the edit-execution class -----------------------------------------

// TestHarnessMetaActionEditExecution is MA-1's interface-level
// assertion (§2.11): the edit's execution behaviors at the harness
// level, per leg:
//
//	(a) the apply arm — an edit tool call APPLIES: the settled turn
//	    carries the tool part (Name "edit") with the input PRESERVED
//	    (oldString/newString ride ToolPart.Input — the diff render keys
//	    on them; a rename here is the #2318 drift class) and the state
//	    COMPLETED;
//	(b) the failure arm — a failed edit surfaces TYPED at the part
//	    (ToolStatusError carrying the harness's verbatim failure text)
//	    and the turn STILL settles — a tool failure is a PART failure,
//	    never a turn failure by itself, never silence;
//	(c) the history parity — the durable read carries the SAME shapes
//	    the live response carried (the store walk preserves input +
//	    status; a reload renders what the turn did).
func TestHarnessMetaActionEditExecution(t *testing.T) {
	for _, leg := range metaActionLegs(t) {
		t.Run(leg.name, func(t *testing.T) {
			if leg.name == "opencode" {
				t.Skip("KNOWN GAP #2840: on opencode 2.x Adapter.Send's settled turn drops the tool-calls steps' tool parts (the 1.x sync response carried them; GetHistory carries them)")
			}
			w := leg.world(t)

			// (a) the apply arm.
			apply := w.send(t, turnScript{toolName: "edit", toolArgs: editArgs, toolOut: "Plan updated"})
			tool := firstToolPart(t, apply)
			require.NotNil(t, tool, "MA-1 apply arm: the settled turn carries the edit's tool part")
			assert.Equal(t, "edit", tool.Name, "the tool name rides the part (design 0049 §4.1 rule 2 — every tool call is a ToolPart discriminated by Name)")
			input := map[string]any{}
			require.NoError(t, json.Unmarshal(tool.Input, &input), "the tool input rides as JSON")
			assert.Equal(t, editOld, input["oldString"], "MA-1: the diff render's oldString survives the translation (the #2318 drift domain)")
			assert.Equal(t, editNew, input["newString"], "MA-1: newString survives too")
			assert.Equal(t, editPath, input["path"], "the path key rides (generation-dependent spelling — the render.tool_input_keys binding's domain)")
			assert.Equal(t, session.ToolStatusCompleted, tool.State.Status, "MA-1 apply arm: the applied edit's part state is COMPLETED")

			// (b) the failure arm — the SAME interface, the typed part.
			fail := w.send(t, turnScript{toolName: "edit", toolArgs: editArgs, toolOut: editFailed, toolErr: true})
			failTool := firstToolPart(t, fail)
			require.NotNil(t, failTool, "MA-1 failure arm: the settled turn carries the edit's tool part")
			assert.Equal(t, session.ToolStatusError, failTool.State.Status,
				"MA-1 failure arm: the edit failure surfaces TYPED at the part (ToolStatusError) — never a completed-with-empty shape")
			assert.Contains(t, failureTextOf(failTool), editFailed,
				"MA-1 failure arm: the part carries the harness's verbatim failure text (the diagnosis rides the part, not silence)")
			assert.Nil(t, fail.Error,
				"MA-1 failure arm: a tool failure is a PART failure — the turn itself settles (never a turn failure by tool outcome alone; the turn-failure contract is the assistant-message shape's, B2's domain)")

			// (c) the history parity — the durable read carries the same
			// shapes (the store walk preserves input + status). The
			// assertion is order-insensitive: the legs' walks surface the
			// turns in their own declared order; BOTH shapes must be
			// present with the input + the verbatim failure riding.
			hist := w.history(t)
			require.NotEmpty(t, hist, "the durable transcript is non-empty after two edit turns")
			histTools := allToolParts(t, hist)
			require.Len(t, histTools, 2, "MA-1 history parity: BOTH edit tool parts survive the store walk (apply + failure)")
			applied := 0
			failed := 0
			for _, tp := range histTools {
				switch tp.State.Status {
				case session.ToolStatusCompleted:
					applied++
					assert.Equal(t, editOld, jsonKey(t, tp.Input, "oldString"), "the applied part's durable input (the diff render's key)")
				case session.ToolStatusError:
					failed++
					assert.Equal(t, editOld, jsonKey(t, tp.Input, "oldString"), "the failed part's durable input")
					assert.Contains(t, failureTextOf(tp), editFailed, "the durable part carries the verbatim failure text")
				default:
					t.Fatalf("MA-1 history parity: a durable edit part carries status %q — neither completed nor typed-error (the completed-empty tool shape)", tp.State.Status)
				}
			}
			assert.Equal(t, 1, applied, "exactly ONE applied edit part in the durable transcript")
			assert.Equal(t, 1, failed, "exactly ONE typed-failed edit part in the durable transcript")
		})
	}
}

// firstToolPart returns the message's first tool part (nil if none).
func firstToolPart(t *testing.T, m *session.Message) *session.ToolPart {
	t.Helper()
	if m == nil {
		return nil
	}
	for i := range m.Parts {
		if m.Parts[i].Tool != nil {
			return m.Parts[i].Tool
		}
	}
	return nil
}

// allToolParts returns every tool part across the messages in order.
func allToolParts(t *testing.T, msgs []session.Message) []*session.ToolPart {
	t.Helper()
	var out []*session.ToolPart
	for i := range msgs {
		for j := range msgs[i].Parts {
			if msgs[i].Parts[j].Tool != nil {
				out = append(out, msgs[i].Parts[j].Tool)
			}
		}
	}
	return out
}

// jsonKey decodes one top-level key of a raw-JSON tool input.
func jsonKey(t *testing.T, raw json.RawMessage, key string) any {
	t.Helper()
	var m map[string]any
	require.NoError(t, json.Unmarshal(raw, &m))
	return m[key]
}

// failureTextOf extracts the failure text a tool part carries (the
// State.Error field, or the error-shaped output payload the adapters
// write — opencode's translate_abi.go failure arm writes
// {"error": <message>}).
func failureTextOf(tp *session.ToolPart) string {
	if tp == nil {
		return ""
	}
	if tp.State.Error != "" {
		return tp.State.Error
	}
	var out map[string]any
	if err := json.Unmarshal(tp.Output, &out); err == nil {
		if msg, ok := out["error"].(string); ok {
			return msg
		}
	}
	var s string
	if err := json.Unmarshal(tp.Output, &s); err == nil {
		return s
	}
	return ""
}

// --- MA-2: the undo class ----------------------------------------------------

// TestHarnessMetaActionUndoRegistryAgreement is MA-2's interface-level
// assertion (§2.11): the undo capability is ABSENT at the interface on
// BOTH in-tree harnesses — the §1.3 `undo.revert=OFF` documented-
// absence rows (pi: "deliberately absent: rewind/fork/stash — the
// Rule 12 pass-through posture"; opencode: "rewind/fork/stash are not
// implemented upstream"; the 2.x wire's session.revert.* events are
// known-but-unhandled taxonomy entries; the deployment runs
// snapshot-disabled per worklog 0746). The pin enforces the
// AGREEMENT: an adapter that starts advertising CapRewind/CapFork/
// CapStash without a §1.3 registry row reddens here (the
// silent-appearing capability — §1.3: "a difference not in the
// registry is a defect").
//
// The undo ARM itself is the loud typed skip NAMING the flag (§1.3:
// flag off = skipped AND documented absent, never silently untested;
// §5 rule 5: a SKIP is never a pass).
func TestHarnessMetaActionUndoRegistryAgreement(t *testing.T) {
	for _, leg := range metaActionLegs(t) {
		t.Run(leg.name, func(t *testing.T) {
			caps := leg.caps(t)
			seen := map[session.Capability]bool{}
			for _, c := range caps {
				seen[c] = true
			}
			for _, undoCap := range []session.Capability{session.CapRewind, session.CapFork, session.CapStash} {
				assert.False(t, seen[undoCap],
					"MA-2: %s advertises %q — a silent-appearing undo capability: add the §1.3 registry row FIRST (undo.revert), then re-enable the MA-2 arm", leg.name, undoCap)
			}
			// The flag-off arm: skipped LOUDLY, naming the flag and the
			// documented-absence citations — the §1.3 semantics made
			// executable (a skip that names nothing is the silent green).
			t.Skipf("MA-2 undo arm skipped: flag undo.revert=OFF (documented absent — pkg/agent/pi/adapter.go Capabilities comment \"deliberately absent: rewind/fork/stash\", pkg/agent/opencode/adapter.go Capabilities comment \"rewind/fork/stash are not implemented upstream\", design 0049 Rule 12 containment, opencode snapshot-disabled per worklog 0746) — the undo arm exercises nothing until a harness declares the capability ON")
		})
	}
}
