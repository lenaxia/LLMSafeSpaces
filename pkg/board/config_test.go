// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package board

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// config_test.go — RED-first pins for the #1832 item 6 Task Board Config
// model: code defaults, the read-time merge (override wins / unset key
// inherits the global default), per-key validation, and unknown-key
// rejection. Landed BEFORE pkg/board/config.go (house red-first rule);
// the red state at this commit is the compile error (undefined
// DefaultBoardConfig / MergeBoardConfig / ValidateBoardConfigKey /
// DecodeBoardConfigOverride).

func strPtr(s string) *string { return &s }
func boolPtr(b bool) *bool    { return &b }
func intPtr(i int) *int       { return &i }

// TestBoardConfigDefaults pins the code defaults (owner ruling
// 2026-10-24 — "flip defaults for review to on"): reviewColumn=auto,
// autoAssignReviewer=true, defaultWorkerSlots=2 (the platform's
// existing worker-slots default — service create, 000036 column
// default, MCP tool docs all say 2). A stored explicit opt-out at
// either tier still wins (TestReview_ExplicitOptOutSurvivesDefaultFlip).
func TestBoardConfigDefaults(t *testing.T) {
	d := DefaultBoardConfig()
	assert.Equal(t, "auto", d.ReviewColumn)
	assert.True(t, d.AutoAssignReviewer)
	assert.Equal(t, 2, d.DefaultWorkerSlots)
}

// TestMergeBoardConfig_OverrideWins: a set override key always beats the
// base (global) value.
func TestMergeBoardConfig_OverrideWins(t *testing.T) {
	base := BoardConfig{ReviewColumn: "manual", AutoAssignReviewer: false, DefaultWorkerSlots: 2}
	o := &BoardConfigOverride{
		ReviewColumn:       strPtr("auto"),
		AutoAssignReviewer: boolPtr(true),
		DefaultWorkerSlots: intPtr(5),
	}
	got := MergeBoardConfig(base, o)
	assert.Equal(t, "auto", got.ReviewColumn)
	assert.True(t, got.AutoAssignReviewer)
	assert.Equal(t, 5, got.DefaultWorkerSlots)
}

// TestMergeBoardConfig_UnsetInherits: an unset (nil) override key
// inherits the base value — the unset=inherit contract at the heart of
// #1832 item 6's storage design.
func TestMergeBoardConfig_UnsetInherits(t *testing.T) {
	base := BoardConfig{ReviewColumn: "off", AutoAssignReviewer: true, DefaultWorkerSlots: 7}
	got := MergeBoardConfig(base, &BoardConfigOverride{DefaultWorkerSlots: intPtr(3)})
	assert.Equal(t, "off", got.ReviewColumn, "unset reviewColumn inherits base")
	assert.True(t, got.AutoAssignReviewer, "unset autoAssignReviewer inherits base")
	assert.Equal(t, 3, got.DefaultWorkerSlots)
}

// TestMergeBoardConfig_NilOverrideIsBase: no overrides at all renders
// the base verbatim.
func TestMergeBoardConfig_NilOverrideIsBase(t *testing.T) {
	base := BoardConfig{ReviewColumn: "auto", AutoAssignReviewer: true, DefaultWorkerSlots: 4}
	assert.Equal(t, base, MergeBoardConfig(base, nil))
	assert.Equal(t, base, MergeBoardConfig(base, &BoardConfigOverride{}))
}

// TestValidateBoardConfigKey pins per-key validation: every legal value
// passes, every malformed value (wrong type, out-of-domain enum, non-
// positive int, non-integral number) rejects as a GuardInput error, and
// any key outside the three known keys rejects.
func TestValidateBoardConfigKey(t *testing.T) {
	cases := []struct {
		name    string
		key     string
		raw     string
		wantErr string
	}{
		{"reviewColumn off", "reviewColumn", `"off"`, ""},
		{"reviewColumn manual", "reviewColumn", `"manual"`, ""},
		{"reviewColumn auto", "reviewColumn", `"auto"`, ""},
		{"reviewColumn bad enum", "reviewColumn", `"maybe"`, "reviewColumn"},
		{"reviewColumn wrong type", "reviewColumn", `true`, "reviewColumn"},
		{"autoAssignReviewer true", "autoAssignReviewer", `true`, ""},
		{"autoAssignReviewer false", "autoAssignReviewer", `false`, ""},
		{"autoAssignReviewer wrong type", "autoAssignReviewer", `"true"`, "autoAssignReviewer"},
		{"defaultWorkerSlots one", "defaultWorkerSlots", `1`, ""},
		{"defaultWorkerSlots large", "defaultWorkerSlots", `16`, ""},
		{"defaultWorkerSlots zero", "defaultWorkerSlots", `0`, "defaultWorkerSlots"},
		{"defaultWorkerSlots negative", "defaultWorkerSlots", `-2`, "defaultWorkerSlots"},
		{"defaultWorkerSlots fractional", "defaultWorkerSlots", `2.5`, "defaultWorkerSlots"},
		{"defaultWorkerSlots wrong type", "defaultWorkerSlots", `"3"`, "defaultWorkerSlots"},
		{"unknown key", "reviewQueue", `"off"`, "unknown"},
		{"case variant key is unknown", "ReviewColumn", `"auto"`, "unknown"},
		{"junk value", "reviewColumn", `{}`, "reviewColumn"},
		// JSON null is NEVER a valid value: an unset key is ABSENT
		// (omitempty), never null — null must not masquerade as an
		// explicit false/zero and flip inheritance semantics.
		{"null reviewColumn", "reviewColumn", `null`, "must not be null"},
		{"null autoAssignReviewer", "autoAssignReviewer", `null`, "must not be null"},
		{"null defaultWorkerSlots", "defaultWorkerSlots", `null`, "must not be null"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := ValidateBoardConfigKey(tc.key, json.RawMessage(tc.raw))
			if tc.wantErr == "" {
				assert.NoError(t, err)
				return
			}
			require.Error(t, err)
			assert.Contains(t, err.Error(), tc.wantErr)
			guard, ok := err.(*GuardError)
			require.True(t, ok, "validation failures render the GuardInput (400) class, got %T", err)
			assert.Equal(t, GuardInput, guard.Code)
		})
	}
}

// TestDecodeBoardConfigOverride round-trips a raw key/value map into the
// typed partial override, and rejects maps carrying unknown keys
// (nothing outside the known key set can EVER land in storage — writes
// validate first, reads fail closed on drift).
func TestDecodeBoardConfigOverride(t *testing.T) {
	t.Run("decodes all known keys", func(t *testing.T) {
		o, err := DecodeBoardConfigOverride(map[string]json.RawMessage{
			"reviewColumn":       json.RawMessage(`"auto"`),
			"autoAssignReviewer": json.RawMessage(`true`),
			"defaultWorkerSlots": json.RawMessage(`4`),
		})
		require.NoError(t, err)
		require.NotNil(t, o.ReviewColumn)
		require.NotNil(t, o.AutoAssignReviewer)
		require.NotNil(t, o.DefaultWorkerSlots)
		assert.Equal(t, "auto", *o.ReviewColumn)
		assert.True(t, *o.AutoAssignReviewer)
		assert.Equal(t, 4, *o.DefaultWorkerSlots)
	})

	t.Run("empty map decodes to the empty override", func(t *testing.T) {
		o, err := DecodeBoardConfigOverride(map[string]json.RawMessage{})
		require.NoError(t, err)
		assert.Nil(t, o.ReviewColumn)
		assert.Nil(t, o.AutoAssignReviewer)
		assert.Nil(t, o.DefaultWorkerSlots)
	})

	t.Run("unknown key rejects", func(t *testing.T) {
		_, err := DecodeBoardConfigOverride(map[string]json.RawMessage{
			"reviewColumn": json.RawMessage(`"auto"`),
			"nope":         json.RawMessage(`1`),
		})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "unknown")
	})

	t.Run("malformed value rejects", func(t *testing.T) {
		_, err := DecodeBoardConfigOverride(map[string]json.RawMessage{
			"defaultWorkerSlots": json.RawMessage(`0`),
		})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "defaultWorkerSlots")
	})

	t.Run("null value rejects (unset is absent, never null)", func(t *testing.T) {
		_, err := DecodeBoardConfigOverride(map[string]json.RawMessage{
			"autoAssignReviewer": json.RawMessage(`null`),
		})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "must not be null")
	})
}

// TestValidateBoardConfigOverride pins the TYPED service belt directly
// (happy + unhappy, per field): a caller that bypassed the adapter's
// decode still cannot land a malformed override.
func TestValidateBoardConfigOverride(t *testing.T) {
	t.Run("nil is valid (clears to full inheritance)", func(t *testing.T) {
		assert.NoError(t, ValidateBoardConfigOverride(nil))
	})
	t.Run("empty is valid", func(t *testing.T) {
		assert.NoError(t, ValidateBoardConfigOverride(&BoardConfigOverride{}))
	})
	t.Run("all-set happy path", func(t *testing.T) {
		assert.NoError(t, ValidateBoardConfigOverride(&BoardConfigOverride{
			ReviewColumn:       strPtr("auto"),
			AutoAssignReviewer: boolPtr(true),
			DefaultWorkerSlots: intPtr(4),
		}))
	})
	for name, in := range map[string]*BoardConfigOverride{
		"bad reviewColumn enum":   {ReviewColumn: strPtr("maybe")},
		"bad autoAssignReviewer":  {AutoAssignReviewer: boolPtr(true), ReviewColumn: strPtr("nope")},
		"zero defaultWorkerSlots": {DefaultWorkerSlots: intPtr(0)},
		"neg defaultWorkerSlots":  {DefaultWorkerSlots: intPtr(-1)},
	} {
		t.Run(name, func(t *testing.T) {
			err := ValidateBoardConfigOverride(in)
			require.Error(t, err)
			guard, ok := err.(*GuardError)
			require.True(t, ok, "typed belt failures render GuardInput, got %T", err)
			assert.Equal(t, GuardInput, guard.Code)
		})
	}
}

// TestBoardConfigOverrideWireShape pins the camelCase wire encoding and
// the omitempty partial-render: an override with one key set renders
// exactly that key (unset keys are absent, never null).
func TestBoardConfigOverrideWireShape(t *testing.T) {
	b, err := json.Marshal(&BoardConfigOverride{ReviewColumn: strPtr("auto")})
	require.NoError(t, err)
	assert.JSONEq(t, `{"reviewColumn":"auto"}`, string(b))

	eff, err := json.Marshal(BoardConfig{ReviewColumn: "manual", AutoAssignReviewer: false, DefaultWorkerSlots: 2, StagePersonas: map[string]PersonaConfig{}, WrapUpReviewer: DefaultWrapUpReviewerRoleSlug})
	require.NoError(t, err)
	assert.JSONEq(t, `{"reviewColumn":"manual","autoAssignReviewer":false,"defaultWorkerSlots":2,"stagePersonas":{},"stagePersonasSet":false,"wrapUpReviewerSet":false,"wrapUpReviewer":"`+DefaultWrapUpReviewerRoleSlug+`"}`, string(eff))
}

// TestBoardConfigOverrideRowsRoundTrip pins the storage encoding seam:
// set keys encode to key/value rows; the rows decode back to the same
// partial override (the per-key jsonb row shape mirrors
// instance_settings).
func TestBoardConfigOverrideRowsRoundTrip(t *testing.T) {
	o := &BoardConfigOverride{AutoAssignReviewer: boolPtr(true), DefaultWorkerSlots: intPtr(6)}
	rows := o.rows()
	assert.Equal(t, []configRow{
		{Key: "autoAssignReviewer", Value: json.RawMessage(`true`)},
		{Key: "defaultWorkerSlots", Value: json.RawMessage(`6`)},
	}, rows)

	back, err := DecodeBoardConfigOverride(rowsMap(rows))
	require.NoError(t, err)
	require.NotNil(t, back.AutoAssignReviewer)
	require.NotNil(t, back.DefaultWorkerSlots)
	assert.Nil(t, back.ReviewColumn)
	assert.True(t, *back.AutoAssignReviewer)
	assert.Equal(t, 6, *back.DefaultWorkerSlots)

	// The empty override encodes to no rows (absent = inherit).
	assert.Empty(t, (&BoardConfigOverride{}).rows())
}

func rowsMap(rows []configRow) map[string]json.RawMessage {
	m := map[string]json.RawMessage{}
	for _, r := range rows {
		m[r.Key] = r.Value
	}
	return m
}

// TestBoardConfigKnownKeys pins the key vocabulary (room to grow: add a
// key here + its validation + a struct field).
func TestBoardConfigKnownKeys(t *testing.T) {
	keys := BoardConfigKeys()
	assert.ElementsMatch(t, []string{"reviewColumn", "autoAssignReviewer", "defaultWorkerSlots", "stagePersonas", "wrapUpReviewer", "model"}, keys)
	for _, k := range keys {
		assert.False(t, strings.Contains(k, " "), "config keys are camelCase wire names")
	}
}

// --- #2307 storage: the project-only `model` config key -----------------------

// TestValidateBoardConfigKeyModel pins the schema-level discipline for
// the model key (design 0077 §2.2): a non-empty string, trim-aware,
// ≤ ModelRefMax, with BOTH the qualified "provider/model" form and a
// bare flat id admitted — the catalog-dependent qualification is the
// resolution lane's service belt (§4), not the pure schema validator's.
// JSON null rejects like every other key (an unset key is ABSENT, never
// null).
func TestValidateBoardConfigKeyModel(t *testing.T) {
	long := strings.Repeat("m", ModelRefMax+1)
	ok := strings.Repeat("m", ModelRefMax)
	cases := []struct {
		name    string
		raw     string
		wantErr string
	}{
		{"qualified ref", `"thekaocloud/glm-5.3-flash"`, ""},
		{"qualified ref with slash in model", `"openai/ft:gpt-4o:org"`, ""},
		{"bare flat id admitted at the schema level", `"glm-5.3-flash"`, ""},
		{"bare flat id with internal slash-ish shape", `"a/b/c"`, ""},
		{"empty string rejects", `""`, "non-empty"},
		{"whitespace-only rejects", `"   "`, "non-empty"},
		{"leading whitespace rejects", `" anthropic/claude"`, "leading/trailing"},
		{"trailing whitespace rejects", `"anthropic/claude "`, "leading/trailing"},
		{"non-string rejects", `42`, "must be a string"},
		{"object rejects", `{"id":"x"}`, "must be a string"},
		{"over cap rejects", `"` + long + `"`, "exceeds"},
		{"at cap accepts", `"` + ok + `"`, ""},
		{"null rejects (unset is absent, never null)", `null`, "must not be null"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := ValidateBoardConfigKey(ConfigKeyModel, json.RawMessage(tc.raw))
			if tc.wantErr == "" {
				assert.NoError(t, err)
				return
			}
			require.Error(t, err)
			assert.Contains(t, err.Error(), tc.wantErr)
			guard, ok := err.(*GuardError)
			require.True(t, ok, "validation failures render the GuardInput (400) class, got %T", err)
			assert.Equal(t, GuardInput, guard.Code)
		})
	}

	// The config-key arm's remedy names omit-the-key (review round 1's
	// minor): the config tier has NO clear-by-empty spelling — the
	// shared row-column remedy ("the empty string clears the override")
	// told this caller to clear with the very value just refused, a
	// remedy that fails again. The refusal must name the REPLACE-tier
	// remedy and must NOT carry the row-column spelling.
	t.Run("the refusal names omit-the-key, never the row-column clear spelling", func(t *testing.T) {
		err := ValidateBoardConfigKey(ConfigKeyModel, json.RawMessage(`""`))
		require.Error(t, err)
		assert.Contains(t, err.Error(), "omit it to clear (REPLACE semantics)")
		assert.NotContains(t, err.Error(), "the empty string clears the override")
	})
}

// TestValidateBoardConfigKeyModelUnknownNamesModel pins the known-keys
// error message: an unknown key's hint lists `model` alongside its
// siblings, so an agent setting the key gets the full vocabulary back.
func TestValidateBoardConfigKeyModelUnknownNamesModel(t *testing.T) {
	err := ValidateBoardConfigKey("reviewQueue", json.RawMessage(`"auto"`))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "model")
}

// TestDecodeBoardConfigOverrideModel + TestValidateBoardConfigOverrideModel
// pin the model arm through both decode layers (the adapter's raw decode
// and the typed service belt).
func TestDecodeBoardConfigOverrideModel(t *testing.T) {
	o, err := DecodeBoardConfigOverride(map[string]json.RawMessage{
		ConfigKeyModel: json.RawMessage(`"thekaocloud/glm-5.3-flash"`),
	})
	require.NoError(t, err)
	require.NotNil(t, o.Model)
	assert.Equal(t, "thekaocloud/glm-5.3-flash", *o.Model)

	t.Run("null rejects", func(t *testing.T) {
		_, err := DecodeBoardConfigOverride(map[string]json.RawMessage{
			ConfigKeyModel: json.RawMessage(`null`),
		})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "must not be null")
	})
}

func TestValidateBoardConfigOverrideModel(t *testing.T) {
	t.Run("valid ref passes", func(t *testing.T) {
		assert.NoError(t, ValidateBoardConfigOverride(&BoardConfigOverride{Model: strPtr("thekaocloud/glm-5.3-flash")}))
	})
	t.Run("empty string rejects (the config clear is key ABSENCE)", func(t *testing.T) {
		// Unlike the ROW tri-state (TaskInput/EpicInput.Model "" clears
		// the column), the config map's clear is key ABSENCE — the
		// REPLACE discipline. An empty string value is simply invalid
		// for the key (same rule the raw validator enforces).
		err := ValidateBoardConfigOverride(&BoardConfigOverride{Model: strPtr("")})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "non-empty")
	})
	t.Run("invalid ref rejects", func(t *testing.T) {
		err := ValidateBoardConfigOverride(&BoardConfigOverride{Model: strPtr("   ")})
		require.Error(t, err)
		guard, ok := err.(*GuardError)
		require.True(t, ok, "typed belt failures render GuardInput, got %T", err)
		assert.Equal(t, GuardInput, guard.Code)
	})
}

// TestMergeBoardConfigModel pins the merge arm: a set model override
// wins, a nil override inherits the base (which is nil unless a lower
// tier set it — there is no user/code default for model).
func TestMergeBoardConfigModel(t *testing.T) {
	t.Run("override wins", func(t *testing.T) {
		base := BoardConfig{}
		o := &BoardConfigOverride{Model: strPtr("thekaocloud/glm-5.3-flash")}
		got := MergeBoardConfig(base, o)
		require.NotNil(t, got.Model)
		assert.Equal(t, "thekaocloud/glm-5.3-flash", *got.Model)
	})
	t.Run("unset inherits", func(t *testing.T) {
		base := BoardConfig{Model: strPtr("thekaocloud/glm-5.3-flash")}
		got := MergeBoardConfig(base, &BoardConfigOverride{})
		require.NotNil(t, got.Model)
		assert.Equal(t, "thekaocloud/glm-5.3-flash", *got.Model)
	})
	t.Run("nil base stays nil", func(t *testing.T) {
		got := MergeBoardConfig(BoardConfig{}, &BoardConfigOverride{})
		assert.Nil(t, got.Model, "model has no user/code default — unset at every tier renders nil")
	})
}

// TestBoardConfigModelWireShape pins the wire encoding: an override
// carrying only the model key renders exactly that key; the effective
// row renders model only when set (nil omits — there is no default to
// render).
func TestBoardConfigModelWireShape(t *testing.T) {
	b, err := json.Marshal(&BoardConfigOverride{Model: strPtr("thekaocloud/glm-5.3-flash")})
	require.NoError(t, err)
	assert.JSONEq(t, `{"model":"thekaocloud/glm-5.3-flash"}`, string(b))

	eff, err := json.Marshal(BoardConfig{ReviewColumn: "auto", AutoAssignReviewer: true, DefaultWorkerSlots: 2, StagePersonas: map[string]PersonaConfig{}, WrapUpReviewer: DefaultWrapUpReviewerRoleSlug})
	require.NoError(t, err)
	assert.NotContains(t, string(eff), `"model"`, "the effective row omits model when unset (no code default)")

	effSet, err := json.Marshal(BoardConfig{ReviewColumn: "auto", AutoAssignReviewer: true, DefaultWorkerSlots: 2, StagePersonas: map[string]PersonaConfig{}, WrapUpReviewer: DefaultWrapUpReviewerRoleSlug, Model: strPtr("thekaocloud/glm-5.3-flash")})
	require.NoError(t, err)
	assert.Contains(t, string(effSet), `"model":"thekaocloud/glm-5.3-flash"`)
}

// TestBoardConfigOverrideRowsModelRoundTrip pins the storage-row encoding
// arm: a model override encodes to its key/value row and decodes back.
func TestBoardConfigOverrideRowsModelRoundTrip(t *testing.T) {
	o := &BoardConfigOverride{Model: strPtr("thekaocloud/glm-5.3-flash")}
	rows := o.rows()
	require.Len(t, rows, 1)
	assert.Equal(t, ConfigKeyModel, rows[0].Key)
	assert.JSONEq(t, `"thekaocloud/glm-5.3-flash"`, string(rows[0].Value))

	back, err := DecodeBoardConfigOverride(rowsMap(rows))
	require.NoError(t, err)
	require.NotNil(t, back.Model)
	assert.Equal(t, "thekaocloud/glm-5.3-flash", *back.Model)
}

// TestBuildBoardConfigViewModelSource pins the source-annotation arm:
// a project-tier set model renders project_override; unset at every
// tier renders code_default (the generic vocabulary — the §7.3
// creator_snapshot rendering is the resolution lane's read decoration
// and needs the project ROW, which this pure view does not carry).
func TestBuildBoardConfigViewModelSource(t *testing.T) {
	p := &BoardConfigOverride{Model: strPtr("thekaocloud/glm-5.3-flash")}
	view := buildBoardConfigView("project", "prj-1", &BoardConfigOverride{}, p, "")
	assert.Equal(t, ConfigSourceProjectOverride, view.Sources[ConfigKeyModel])

	// §7.3: unset at the override with NO creator snapshot ⇒ the key is
	// ABSENT from the sources map (honest absence — no level feeds the
	// project default; never a fabricated generic floor).
	view = buildBoardConfigView("project", "prj-1", &BoardConfigOverride{}, &BoardConfigOverride{}, "")
	_, listed := view.Sources[ConfigKeyModel]
	assert.False(t, listed, "no override + no snapshot ⇒ the model key is not listed")
	assert.Nil(t, view.Effective.Model)

	// §7.3: unset override + a captured snapshot ⇒ creator_snapshot
	// renders (the truthful answer to "where does the project default
	// come from") and the effective row carries the snapshot.
	view = buildBoardConfigView("project", "prj-1", &BoardConfigOverride{}, &BoardConfigOverride{}, "thekaocloud/glm-5.3-flash")
	assert.Equal(t, ConfigSourceCreatorSnapshot, view.Sources[ConfigKeyModel])
	require.NotNil(t, view.Effective.Model)
	assert.Equal(t, "thekaocloud/glm-5.3-flash", *view.Effective.Model,
		"the effective row's model is the resolved PROJECT default (override or snapshot)")

	// The user tier NEVER lists the key (it refuses the key — the
	// defaultWorkerSlots asymmetry), snapshot or not.
	view = buildBoardConfigView("user", "", nil, nil, "thekaocloud/glm-5.3-flash")
	_, listed = view.Sources[ConfigKeyModel]
	assert.False(t, listed, "the user tier never lists the model key")
	assert.Nil(t, view.Effective.Model)
}

// TestSetUserBoardConfigRefusesModel pins the defaultWorkerSlots mirror
// (design 0077 §2.2): the model key is PROJECT-level — the user tier has
// no level in the chain to feed, so the write REFUSES (GuardInput)
// before touching storage. Unit-speed: the refusal fires before the
// store's pool is ever reached (a nil pool proves it).
func TestSetUserBoardConfigRefusesModel(t *testing.T) {
	svc := NewService(nil, EngineConfig{})
	actor := Actor{Kind: ActorUser, UserID: "board-user", Surface: SurfaceREST}
	_, err := svc.SetUserBoardConfig(context.Background(), actor, &BoardConfigOverride{Model: strPtr("thekaocloud/glm-5.3-flash")})
	require.Error(t, err)
	guard, ok := err.(*GuardError)
	require.True(t, ok, "the refusal renders GuardInput, got %T", err)
	assert.Equal(t, GuardInput, guard.Code)
	assert.Contains(t, err.Error(), "project-level key")
	assert.Contains(t, err.Error(), "story.model → epic.model → project.model → creator-snapshot")
}

// TestValidateTaskEpicModelRef pins the row-column text guard (the
// ModelRefMax discipline applied to the stored story/epic override): the
// service write path refuses malformed model text — non-empty when
// present (nil and "" are legal tri-states), trim-aware, ≤ ModelRefMax.
func TestValidateTaskEpicModelRef(t *testing.T) {
	cases := []struct {
		name    string
		v       string
		wantErr bool
	}{
		{"qualified ok", "thekaocloud/glm-5.3-flash", false},
		{"flat ok", "glm-5.3-flash", false},
		{"empty never reaches the guard (the tri-state call sites skip it)", "", true},
		{"whitespace rejects", "   ", true},
		{"over cap rejects", strings.Repeat("m", ModelRefMax+1), true},
	}
	for _, tc := range cases {
		t.Run("task "+tc.name, func(t *testing.T) {
			err := validateModelRefText("model", tc.v)
			if tc.wantErr {
				require.Error(t, err)
				return
			}
			assert.NoError(t, err)
		})
	}
}

// TestMergeBoardConfig_WrapUpReviewerSet pins the set-ness surface for
// wrapUpReviewer: the REST user-tier GET renders only the effective map,
// so a REPLACE-tier client (the Board defaults panel) needs to know whether
// the reference was stored to carry it back on save. Without it every
// Board-defaults save wiped an MCP/API-set wrapUpReviewer (F21).
func TestMergeBoardConfig_WrapUpReviewerSet(t *testing.T) {
	d := DefaultBoardConfig()
	assert.False(t, d.WrapUpReviewerSet, "the code default is not a stored value")
	assert.False(t, MergeBoardConfig(d, &BoardConfigOverride{ReviewColumn: strPtr("auto")}).WrapUpReviewerSet)

	got := MergeBoardConfig(d, &BoardConfigOverride{WrapUpReviewer: strPtr("role-123")})
	assert.True(t, got.WrapUpReviewerSet)
	assert.Equal(t, "role-123", got.WrapUpReviewer)

	// Set at the user tier, inherited through an empty project tier.
	assert.True(t, MergeBoardConfig(got, &BoardConfigOverride{}).WrapUpReviewerSet)
}
