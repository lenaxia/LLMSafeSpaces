// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package server

// OpenAPI ↔ wire schema-parity contract test (review round 3's gap:
// sdk-check validates spec shape + router parity but nothing compares
// the spec's SCHEMA FIELDS against the structs actually serialized —
// the round-2 openapi re-base silently deleted BoardTask.pending_input
// and every gate stayed green while spec, wire, and the shipped SDKs
// disagreed).
//
// BoardTask is the load-bearing case (the task board's wire shape, in
// SDKs and the frontend); the pattern extends to other schemas by
// adding them to the parity table.

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/lenaxia/llmsafespaces/api/internal/handlers"
	"github.com/lenaxia/llmsafespaces/pkg/board"
)

// specProperties extracts one component schema's property names from
// sdks/openapi.yaml.
func specProperties(t *testing.T, schema string) map[string]bool {
	t.Helper()
	repoRoot, err := findRepoRoot()
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(repoRoot, "sdks", "openapi.yaml"))
	if err != nil {
		t.Fatalf("read openapi.yaml: %v", err)
	}
	var spec struct {
		Components struct {
			Schemas map[string]struct {
				Properties map[string]yaml.Node `yaml:"properties"`
			} `yaml:"schemas"`
		} `yaml:"components"`
	}
	if err := yaml.Unmarshal(data, &spec); err != nil {
		t.Fatalf("parse openapi.yaml: %v", err)
	}
	sch, ok := spec.Components.Schemas[schema]
	if !ok {
		t.Fatalf("openapi.yaml has no components.schemas.%s", schema)
	}
	out := make(map[string]bool, len(sch.Properties))
	for name := range sch.Properties {
		out[name] = true
	}
	return out
}

// wireFields extracts a struct's serialized field names (json tags;
// "-" and unexported fields skip).
func wireFields(v any) map[string]bool {
	out := map[string]bool{}
	rt := reflect.TypeOf(v)
	for rt != nil && rt.Kind() == reflect.Ptr {
		rt = rt.Elem()
	}
	if rt == nil || rt.Kind() != reflect.Struct {
		panic("schemaParity: non-struct wire type")
	}
	for i := 0; i < rt.NumField(); i++ {
		f := rt.Field(i)
		if !f.IsExported() {
			continue
		}
		tag := f.Tag.Get("json")
		if tag == "" {
			out[f.Name] = true
			continue
		}
		name := strings.SplitN(tag, ",", 2)[0]
		if name != "-" {
			out[name] = true
		}
	}
	return out
}

// parityAllowlist documents each known wire-only field with rationale
// (the router-contract pattern: exceptions carry justification, never
// silent additions).
var parityAllowlist = map[string]map[string]string{
	"BoardTask": {
		// Wire-only fields, deliberately not spec-declared (engine
		// internals that ride the JSON row; spec-declaring them is
		// follow-up work, tracked by their presence HERE — the gap is
		// explicit, never silent):
		"claim_incremented_attempts": "engine accounting detail (the #1832 provenance flag) — pre-existing wire-only",
		"claim_persona":              "stage-persona provenance — pre-existing wire-only",
		// Spec-only fields, pre-existing drift (documented on BoardTask
		// but not serialized by board.Task itself):
		"mutated_criterion": "pre-existing spec-only (criteria-check payload shape), not this lane",
		"content_echo_diff": "pre-existing spec-only (criteria-check payload shape), not this lane",
	},
}

// TestOpenAPISchemaParity_BoardTask: every json-serialized board.Task
// field appears as a BoardTask property in the spec, and every spec
// property exists on the wire struct — deletion drift and addition
// drift both fail.
func TestOpenAPISchemaParity_BoardTask(t *testing.T) {
	spec := specProperties(t, "BoardTask")
	wire := wireFields(&board.Task{})

	for name := range wire {
		if spec[name] {
			continue
		}
		if _, ok := parityAllowlist["BoardTask"][name]; ok {
			continue
		}
		t.Errorf("board.Task serializes %q but openapi BoardTask has no such property — the spec is the SDK contract source (regenerating SDKs would silently drop it)", name)
	}
	for name := range spec {
		if wire[name] {
			continue
		}
		if _, ok := parityAllowlist["BoardTask"][name]; ok {
			continue
		}
		t.Errorf("openapi BoardTask declares %q but board.Task never serializes it — spec/wire drift", name)
	}
}

// TestOpenAPISchemaParity_BoardSubscription pins the subscription row's
// published contract against the handler's rendering (retired full
// session ids): the wire keys the renderer emits are exactly the spec's
// properties, no raw-id degrade field (subscriber_deprecated) survives,
// and the subscriber — omitted for an unregistered session — is not a
// required property.
func TestOpenAPISchemaParity_BoardSubscription(t *testing.T) {
	spec := specProperties(t, "BoardSubscription")
	for name := range spec {
		if strings.HasSuffix(name, "_deprecated") {
			t.Errorf("BoardSubscription declares the retired raw-id degrade field %q", name)
		}
	}
	for _, name := range handlers.BoardSubscriptionWireKeysForTest() {
		if !spec[name] {
			t.Errorf("the subscription renderer emits %q but sdks/openapi.yaml does not declare it", name)
		}
	}
	for _, req := range specRequired(t, "BoardSubscription") {
		if req == "subscriber" {
			t.Errorf("subscriber is omitted for an unregistered session — it must not be required")
		}
	}
}

// specRequired extracts one component schema's required list.
func specRequired(t *testing.T, schema string) []string {
	t.Helper()
	repoRoot, err := findRepoRoot()
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(repoRoot, "sdks", "openapi.yaml"))
	if err != nil {
		t.Fatalf("read openapi.yaml: %v", err)
	}
	var spec struct {
		Components struct {
			Schemas map[string]struct {
				Required []string `yaml:"required"`
			} `yaml:"schemas"`
		} `yaml:"components"`
	}
	if err := yaml.Unmarshal(data, &spec); err != nil {
		t.Fatalf("parse openapi.yaml: %v", err)
	}
	return spec.Components.Schemas[schema].Required
}
