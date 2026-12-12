// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package workflows

// The 2026-12-12 live exercise (automation-exercise/REPORT.md §B "gate
// scripts — fail-closed contract") verified FIVE malformed-verdict
// classes, each → a `failed` fire with its exact named error and NO LLM
// call:
//
//	runtime raise (full traceback)         → gate script failed: script_failed: <traceback>
//	proceed non-bool                       → gate script output field "proceed" must be a bool ...
//	vars value non-string                  → gate script output "vars"["k"] must be a string ...
//	vars key starting "." (reserved ns)    → gate script output "vars" key ".input" starts with "." ...
//	non-object return                      → gate script failed: script_output_invalid: handler returned non-object JSON ...
//
// The parse-level arms are pinned in pkg/workflows/trigger_gate_test.go
// and the raise/errCode arms in engine_gate_test.go; this table is the
// class WALK at the engine level: one function, all five rows from the
// exercise, each asserting the fail-closed contract end-to-end — failed
// fire, the named error in BOTH the gate action payload and the fire
// result, failure accounting, and ZERO agent (LLM) legs.

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	wf "github.com/lenaxia/llmsafespaces/pkg/workflows"
)

func TestScheduler_RoutineGateFailClosedMatrix(t *testing.T) {
	cases := []struct {
		name string
		// setup arms the mock agentd's routine-gate leg for the row's
		// failure mode.
		setup func(agentd *mockAgentd)
		// wantCause is the EXACT named error the fire audit carries
		// (action payload gate.error AND fire result error).
		wantCause string
	}{
		{
			name: "runtime raise carries the traceback",
			setup: func(agentd *mockAgentd) {
				agentd.errCodes["routine-gate"] = "script_failed"
				agentd.errDetails["routine-gate"] = "Traceback (most recent call last):\n  File \"<handler>\", line 2, in handler\nRuntimeError: boom-gate-matrix"
			},
			wantCause: "gate script failed: script_failed: Traceback (most recent call last):\n  File \"<handler>\", line 2, in handler\nRuntimeError: boom-gate-matrix",
		},
		{
			name: "proceed non-bool",
			setup: func(agentd *mockAgentd) {
				agentd.outputs["routine-gate"] = json.RawMessage(`{"proceed":"yes","vars":{}}`)
			},
			wantCause: `gate script output field "proceed" must be a bool (true fires the prompt, false exits with no LLM call), got string`,
		},
		{
			name: "vars value non-string",
			setup: func(agentd *mockAgentd) {
				agentd.outputs["routine-gate"] = json.RawMessage(`{"proceed":true,"vars":{"n":5}}`)
			},
			wantCause: `gate script output "vars"["n"] must be a string (values substitute into the prompt as {{n}}), got float64`,
		},
		{
			name: "vars key starting with dot (reserved platform-token namespace)",
			setup: func(agentd *mockAgentd) {
				agentd.outputs["routine-gate"] = json.RawMessage(`{"proceed":true,"vars":{".input":"x"}}`)
			},
			wantCause: `gate script output "vars" key ".input" starts with "." — that namespace is reserved for platform tokens ({{.input}}, {{.prevResult}}, {{.scriptResult}}); drop the leading dot`,
		},
		{
			name: "non-object return",
			setup: func(agentd *mockAgentd) {
				agentd.errCodes["routine-gate"] = "script_output_invalid"
				agentd.errDetails["routine-gate"] = "handler returned non-object JSON: [1, 2]"
			},
			wantCause: "gate script failed: script_output_invalid: handler returned non-object JSON: [1, 2]",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			store := newMockSchedulerStore()
			trig := makeDueRoutineTrigger("trig-gate-matrix", "Prompt")
			trig.ScriptLanguage = "python"
			trig.ScriptHandler = gateHandlerSrc
			store.triggers = []*wf.TriggerRow{trig}

			agentd := newMockAgentd()
			tc.setup(agentd)

			sched := &Scheduler{Store: store, Activator: &mockActivator{}, AgentdClient: agentd,
				Logger: noopLogger{}, TickInterval: 30 * time.Second}
			sched.tick(context.Background(), noopLogger{}, 10)

			// Zero LLM legs: the ONLY agentd dispatch is the gate node.
			if got := agentd.callNodeIDs(); len(got) != 1 || got[0] != "routine-gate" {
				t.Fatalf("a fail-closed gate must dispatch ONLY the gate node, got %v", got)
			}
			if _, spawned := agentd.sentSpecs["routine-agent"]; spawned {
				t.Fatal("a malformed gate verdict must spawn ZERO agent (LLM) legs")
			}

			fire := fireByTriggerID(t, store, "trig-gate-matrix")
			if fire.Status != "failed" {
				t.Fatalf("every malformed verdict must fail the fire (fail-closed), got %q", fire.Status)
			}

			// The named error lands in BOTH audit surfaces, verbatim: the
			// gate action payload ({gate:{proceed:false,error:...}}) and
			// the fire result ({"error":...}).
			var action struct {
				Gate struct {
					Proceed bool   `json:"proceed"`
					Error   string `json:"error"`
				} `json:"gate"`
			}
			if err := json.Unmarshal(store.actions[fire.ID], &action); err != nil {
				t.Fatalf("gate action payload unparseable: %v (%s)", err, store.actions[fire.ID])
			}
			if action.Gate.Proceed {
				t.Fatal("a failed gate must record proceed=false")
			}
			if action.Gate.Error != tc.wantCause {
				t.Fatalf("gate action error:\n got: %s\nwant: %s", action.Gate.Error, tc.wantCause)
			}
			var result struct {
				Error string `json:"error"`
			}
			if err := json.Unmarshal(store.results[fire.ID], &result); err != nil {
				t.Fatalf("fire result unparseable: %v (%s)", err, store.results[fire.ID])
			}
			if result.Error != tc.wantCause {
				t.Fatalf("fire result error:\n got: %s\nwant: %s", result.Error, tc.wantCause)
			}

			// Fail-closed drives the auto-disable ledger.
			if store.triggerFail["trig-gate-matrix"] != 1 {
				t.Fatalf("a failed gate must count toward auto-disable, got %d", store.triggerFail["trig-gate-matrix"])
			}
		})
	}
}
