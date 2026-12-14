// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package board

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

// persona_config_model_guard_test.go — the #2307 acceptance lane's
// PersonaConfig isolation GUARD (design 0077 §9 pin 15, §10): the
// role-only owner ruling (2026-10-29) stays clean by CONSTRUCTION,
// not by review vigilance. The model axis (story.model → epic.model →
// project.model → creator-snapshot) is an orthogonal feature and lands
// NOWHERE near the persona family — PersonaConfig carries a role
// reference and nothing else, its codec admits role references only,
// and any future field addition (model-shaped or not) reddens this
// pin before it can ship.
//
// Born-red by construction (the design's §9 note): the pin walks the
// REAL type — while the type is clean it is green, and a model field
// (or ANY field) added later turns it red. The detector's power is
// demonstrated in-suite against a local mutant shape carrying a model
// field (the walk flags it), so the guard's green on the real type is
// evidence of cleanliness, not of a vacuous walk.

// personaFieldNames reflects the exported+unexported field names of a
// struct type — the walk's raw material.
func personaFieldNames(t *testing.T, v any) []string {
	t.Helper()
	rt := reflect.TypeOf(v)
	if rt.Kind() == reflect.Pointer {
		rt = rt.Elem()
	}
	if rt.Kind() != reflect.Struct {
		t.Fatalf("guard walk needs a struct, got %s", rt.Kind())
	}
	names := make([]string, 0, rt.NumField())
	for i := 0; i < rt.NumField(); i++ {
		names = append(names, rt.Field(i).Name)
	}
	return names
}

// assertNoModelShapedField fails when any field name contains "model"
// (case-insensitive — the design's §9 wording: a model-shaped field
// under ANY casing/spacing convention is still the model axis trying
// to enter the persona family).
func assertNoModelShapedField(t *testing.T, typeLabel string, names []string) {
	t.Helper()
	for _, n := range names {
		if strings.Contains(strings.ToLower(n), "model") {
			t.Errorf("%s grew a model-shaped field %q — the role-only owner ruling (2026-10-29, design 0077 §10) forbids the model axis in the persona family", typeLabel, n)
		}
	}
}

// TestPersonaConfigStaysRoleOnly (§9 pin 15, §10) — three arms:
//
//  1. the REAL type's field set stays EXACTLY {RoleID} — any new field
//     at all fails (the strict-vocabulary posture is structural, not
//     cosmetic), with a dedicated model-shaped-field scan;
//  2. the sibling persona-bearing surfaces that KEY on PersonaConfig
//     (the config override + effective rows) carry no model-shaped
//     persona field either — the axis cannot re-enter through a
//     sibling of the same family;
//  3. the codec round-trip: both admitted shapes (the bare string
//     canonical, the {roleId} object) decode to the same single-field
//     value and marshal back to the bare string byte-exactly — and a
//     model-shaped payload key is REFUSED by the decoder (the wire
//     stays model-free even if a caller tries).
func TestPersonaConfigStaysRoleOnly(t *testing.T) {
	// Arm 1 — the real type. EXACTLY {RoleID}: any addition (not just
	// model-shaped ones) breaks the guard. A model field sneaking in
	// under any name trips the dedicated scan with the ruling's wording.
	got := personaFieldNames(t, PersonaConfig{})
	assertNoModelShapedField(t, "PersonaConfig", got)
	if len(got) != 1 || got[0] != "RoleID" {
		t.Fatalf("PersonaConfig must stay exactly {RoleID} (the role-only ruling, design 0077 §10) — fields now: %v", got)
	}

	// Arm 1b — the detector is not vacuous: the SAME walk over a local
	// mutant shape carrying a model field flags it. (This is the pin's
	// born-red demonstration: the mutation "add a model field to the
	// persona shape" is executable right here, and the walk reddens.)
	type mutantPersonaWithModel struct {
		RoleID       string
		ModelSetting string `json:"model,omitempty"`
	}
	mutantNames := personaFieldNames(t, mutantPersonaWithModel{})
	flagged := false
	for _, n := range mutantNames {
		if strings.Contains(strings.ToLower(n), "model") {
			flagged = true
		}
	}
	if !flagged {
		t.Fatalf("the guard's model-scan failed to flag a mutant persona shape carrying a model field (%v) — the walk would miss the real regression", mutantNames)
	}

	// Arm 2 — the persona-family sibling surfaces: the config rows that
	// CARRY personas key on map[string]PersonaConfig. Nobody may swap
	// that value type for a persona+model hybrid (the model axis
	// re-entering through a sibling of the same family). NOTE:
	// BoardConfig.Model / BoardConfigOverride.Model EXIST — they are
	// the PROJECT-tier board config key (design 0077 §2.2), the
	// resolution chain's project level, deliberately NOT persona
	// fields, and out of this pin's jurisdiction (the storage lane's
	// pins own the key). The persona VALUE type is what stays
	// role-only.
	personaValueType := func(t *testing.T, label, field string, cfg reflect.Type) reflect.Type {
		t.Helper()
		f, ok := cfg.FieldByName(field)
		if !ok {
			t.Fatalf("%s.%s must exist — the persona family's anchor", label, field)
		}
		mt := f.Type
		if mt.Kind() == reflect.Pointer {
			mt = mt.Elem()
		}
		if mt.Kind() != reflect.Map {
			t.Fatalf("%s.%s must stay a persona map, got %s", label, field, mt.Kind())
		}
		return mt.Elem()
	}
	if vt := personaValueType(t, "BoardConfig", "StagePersonas", reflect.TypeOf(BoardConfig{})); vt != reflect.TypeOf(PersonaConfig{}) {
		t.Fatalf("the stagePersonas value type must stay PersonaConfig (role-only), got %s — a persona+model hybrid type is the model axis re-entering the family", vt)
	}
	if vt := personaValueType(t, "BoardConfigOverride", "StagePersonas", reflect.TypeOf(BoardConfigOverride{})); vt != reflect.TypeOf(PersonaConfig{}) {
		t.Fatalf("the override's stagePersonas value type must stay PersonaConfig (role-only), got %s", vt)
	}

	// Arm 3 — the codec round-trip (the charter's bare-string /
	// {roleId} shapes). Both admitted shapes decode to the same
	// single-field value; the canonical marshal renders the bare
	// string byte-exactly; nothing model-shaped can ride the wire.
	var fromBare, fromObj PersonaConfig
	if err := json.Unmarshal([]byte(`"reviewer"`), &fromBare); err != nil {
		t.Fatalf("the bare-string shape must decode: %v", err)
	}
	if err := json.Unmarshal([]byte(`{"roleId":"reviewer"}`), &fromObj); err != nil {
		t.Fatalf("the {roleId} object shape must decode: %v", err)
	}
	if fromBare != (PersonaConfig{RoleID: "reviewer"}) || fromObj != (PersonaConfig{RoleID: "reviewer"}) {
		t.Fatalf("both shapes decode to the same role-only value, got %v / %v", fromBare, fromObj)
	}
	bare, err := json.Marshal(fromBare)
	if err != nil {
		t.Fatalf("marshal failed: %v", err)
	}
	if string(bare) != `"reviewer"` {
		t.Fatalf("the canonical wire/storage form is the bare role string, got %s", bare)
	}

	// The model-shaped payload REFUSAL: the codec's strict vocabulary
	// rejects any object key beyond roleId — a {"roleId","model"}
	// payload (the shape a model-in-persona future would need on the
	// wire) fails loud, so the wire surface and the type agree.
	var refused PersonaConfig
	err = json.Unmarshal([]byte(`{"roleId":"reviewer","model":"thekaocloud/glm-5.3"}`), &refused)
	if err == nil {
		t.Fatalf("the persona codec must REJECT a model-shaped payload key — the wire stays role-only by construction")
	}
	if !strings.Contains(err.Error(), "role reference") {
		t.Fatalf("the refusal names the role-reference contract, got: %v", err)
	}
}
