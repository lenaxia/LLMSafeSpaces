// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package pi

// model_stamp_pin_test.go — the #2420 class-5 (stillborn-spawn
// re-validation) lane's PI-LEG stamp pins (design 0080 §3.5, the #2416
// conversion of the one-off probe procedure into permanent behavior).
// The transcript/model-stamp surface here is the LIVE get_state fold:
// what the child actually boots with, never a config-side claim. The
// set→read roundtrip is the per-leg half of
// TestPin_MS_SpawnedSessionModelMatchesRowStamp (the agentd-side
// spawn-path pin, cmd/workspace-agentd/model_stamp_pin_test.go): the
// spawn verification reads THIS surface back, so the surface must
// reflect an applied ref exactly, and the seam arm must carry it in
// the seam's wire shape.

import (
	"context"
	"errors"
	"testing"

	"github.com/lenaxia/llmsafespaces/pkg/agent"
	"github.com/lenaxia/llmsafespaces/pkg/session"
)

// TestPin_MS_Pi_StampSurfaceReflectsTheAppliedModel pins the set→read
// consistency the spawn path's stamp verification stands on: a
// SetSessionModel with a qualified ref lands on the child, and the
// stamp surface (the LIVE get_state fold — Adapter.SessionModelRef)
// reports the APPLIED halves afterwards, never the boot default.
// Born-red against the pre-fix fixture semantics: set_model answered
// ok without touching the child's state, so a read-back always saw the
// recorded boot default and the consistency pin had nothing to pass on.
func TestPin_MS_Pi_StampSurfaceReflectsTheAppliedModel(t *testing.T) {
	a, _ := newFixtureAdapter(t)

	// The boot default the fixture records (the read BEFORE any apply —
	// the surface has a truth even unmodeled).
	before, err := a.SessionModelRef(context.Background(), fUserID, fWorkspaceID, fixtureSessionID)
	if err != nil {
		t.Fatalf("pre-apply SessionModelRef: %v", err)
	}
	if before == nil || before.ID != "fixture-model" || before.Provider != "fixture" {
		t.Fatalf("the boot default should read fixture/fixture-model, got %+v", before)
	}

	// Apply the tier-applied ref (the qualified shape the board's
	// tier-applied stamp always carries).
	if err := a.SetSessionModel(context.Background(), fUserID, fWorkspaceID, fixtureSessionID,
		&session.ModelRef{Provider: "thekaocloud", ID: "glm-5.3"}); err != nil {
		t.Fatalf("SetSessionModel: %v", err)
	}

	// The stamp surface reflects the APPLIED ref — the applied halves,
	// exactly, never a silent fallback to the boot default.
	after, err := a.SessionModelRef(context.Background(), fUserID, fWorkspaceID, fixtureSessionID)
	if err != nil {
		t.Fatalf("post-apply SessionModelRef: %v", err)
	}
	if after == nil {
		t.Fatalf("the stamp surface reports NO model after an applied ref — the born-model-blind shape is a verdict, never a pass")
	}
	if after.ID != "glm-5.3" || after.Provider != "thekaocloud" {
		t.Fatalf("the stamp surface must reflect the applied ref thekaocloud/glm-5.3, got %+v", after)
	}
}

// TestPin_MS_Pi_SeamStampArm_CarriesTheSurfaceTruth pins the seam's
// stamp read-back arm (agent.SeamClient.SessionModelStamp — the spawn
// verification's per-leg read): the fixture's state truth rendered in
// the seam wire shape ({id, providerID}), a pi-down read an error,
// and a session pi reports gone typed.
func TestPin_MS_Pi_SeamStampArm_CarriesTheSurfaceTruth(t *testing.T) {
	a, _ := newFixtureAdapter(t)
	c := &SeamBridgeClient{a: a}

	if err := a.SetSessionModel(context.Background(), fUserID, fWorkspaceID, fixtureSessionID,
		&session.ModelRef{Provider: "thekaocloud", ID: "glm-5.3"}); err != nil {
		t.Fatalf("SetSessionModel: %v", err)
	}
	stamp, err := c.SessionModelStamp(context.Background(), fixtureSessionID)
	if err != nil {
		t.Fatalf("SessionModelStamp: %v", err)
	}
	if stamp == nil || stamp.ID != "glm-5.3" || stamp.ProviderID != "thekaocloud" {
		t.Fatalf("the seam stamp arm must carry the applied ref in the seam shape (providerID key), got %+v", stamp)
	}

	// A pi-down read is an ERROR — never a silent nil that would read
	// as "the session carries no model" (the arm's posture, pinned
	// through the seam surface the verification rides).
	a2, ft2 := newFixtureAdapter(t)
	c2 := &SeamBridgeClient{a: a2}
	ft2.setDown()
	if _, err := c2.SessionModelStamp(context.Background(), fixtureSessionID); err == nil {
		t.Fatalf("a pi-down stamp read is an ERROR — never a silent nil")
	}

	// A session pi reports gone fails typed (agent.ErrSessionNotFound).
	a3, _ := newFixtureAdapter(t)
	c3 := &SeamBridgeClient{a: a3}
	if _, err := c3.SessionModelStamp(context.Background(), "nosuchsession0000"); !errors.Is(err, agent.ErrSessionNotFound) {
		t.Fatalf("expected typed gone, got %v", err)
	}
}
