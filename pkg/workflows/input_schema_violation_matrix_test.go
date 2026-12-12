// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package workflows

// The 2026-12-12 live exercise (automation-exercise/REPORT.md §A "Input
// validation") drove workflow_run against a strict schema and observed
// six JSON-pointer violation classes rejected before execution, each
// with its live-rendered message:
//
//	got string, want integer          (string-for-integer)
//	missing properties 'label', 'n'   (two missing required)
//	additional properties 'extra' not allowed
//	value must be one of 'fast', 'slow' (enum)
//	got string, want object           (depth — object-typed property)
//	got number, want integer          (float-for-integer)
//
// This is the class walk: one table, every row from the exercise, each
// pinned at BOTH layers — the raw library message the API echoes
// ("input does not satisfy the workflow's inputSchema: %v") and the
// typed, location-only violation records the fire audit records. The
// per-class micro-tests (TestValidateRunInput's subset,
// TestExtractSchemaViolations_Pointers' nesting) stay; this table proves
// the set is complete against the live-verified class list.

import (
	"encoding/json"
	"strings"
	"testing"
)

const liveExerciseMatrixSchema = `{
	"type": "object",
	"required": ["label", "n"],
	"properties": {
		"label": {"type": "string"},
		"n":     {"type": "integer"},
		"cfg":   {"type": "object"},
		"speed": {"enum": ["fast", "slow"]}
	},
	"additionalProperties": false
}`

func TestValidateRunInput_LiveExerciseViolationMatrix(t *testing.T) {
	cases := []struct {
		name            string
		input           string
		wantMsgFragment string            // the live-rendered message the API echoes
		wantRecords     []SchemaViolation // the typed records the audit stores
	}{
		{
			name:            "string-for-integer",
			input:           `{"label":"x","n":"5"}`,
			wantMsgFragment: "got string, want integer",
			wantRecords:     []SchemaViolation{{JSONPointer: "/n", Keyword: "type"}},
		},
		{
			name:            "missing required (two, plural form)",
			input:           `{}`,
			wantMsgFragment: "missing properties 'label', 'n'",
			wantRecords: []SchemaViolation{
				{JSONPointer: "/label", Keyword: "required"},
				{JSONPointer: "/n", Keyword: "required"},
			},
		},
		{
			name:            "additional properties not allowed",
			input:           `{"label":"x","n":1,"extra":true}`,
			wantMsgFragment: "additional properties 'extra' not allowed",
			wantRecords:     []SchemaViolation{{JSONPointer: "", Keyword: "additionalProperties"}},
		},
		{
			name:            "enum violation",
			input:           `{"label":"x","n":1,"speed":"meh"}`,
			wantMsgFragment: "value must be one of 'fast', 'slow'",
			wantRecords:     []SchemaViolation{{JSONPointer: "/speed", Keyword: "enum"}},
		},
		{
			name:            "depth — object-typed property given a string",
			input:           `{"label":"x","n":1,"cfg":"str"}`,
			wantMsgFragment: "got string, want object",
			wantRecords:     []SchemaViolation{{JSONPointer: "/cfg", Keyword: "type"}},
		},
		{
			name:            "float-for-integer",
			input:           `{"label":"x","n":5.5}`,
			wantMsgFragment: "got number, want integer",
			wantRecords:     []SchemaViolation{{JSONPointer: "/n", Keyword: "type"}},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := ValidateRunInput(json.RawMessage(liveExerciseMatrixSchema), json.RawMessage(tc.input))
			if err == nil {
				t.Fatal("expected a validation error, got nil — the violation must be rejected before execution")
			}
			// Layer 1: the raw message the run API echoes verbatim
			// (the live exercise's rendered form).
			if msg := err.Error(); !strings.Contains(msg, tc.wantMsgFragment) {
				t.Fatalf("error message must contain the live-rendered form %q, got:\n%s", tc.wantMsgFragment, msg)
			}
			// Layer 2: the typed, location-only records the fire audit
			// stores (pointer + keyword; a superset is tolerated — other
			// violations the input happens to also carry may ride along).
			got := ExtractSchemaViolations(err)
			for _, want := range tc.wantRecords {
				found := false
				for _, v := range got {
					if v.JSONPointer == want.JSONPointer && v.Keyword == want.Keyword {
						found = true
						break
					}
				}
				if !found {
					t.Fatalf("violation record {pointer:%s keyword:%s} missing from %+v", want.JSONPointer, want.Keyword, got)
				}
			}
		})
	}

	// The control arm: a conforming input against the same schema passes
	// — the matrix rejects violations, not the schema.
	if err := ValidateRunInput(json.RawMessage(liveExerciseMatrixSchema), json.RawMessage(`{"label":"x","n":1,"cfg":{},"speed":"fast"}`)); err != nil {
		t.Fatalf("conforming input must pass, got %v", err)
	}
}
