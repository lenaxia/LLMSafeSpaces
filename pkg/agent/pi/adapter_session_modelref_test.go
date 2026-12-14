// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package pi

// adapter_session_modelref_test.go — the #2307 APPLICATION lane's pin
// for the DEDICATED model read's pi arm (design 0077 §2.3): the
// Adapter's SessionModelRef answers from the LIVE get_state fold
// (sessionFromState — the same source GetSession carries), and a
// pi-down read is an ERROR — never a silent nil (the dedicated arm
// wants the live truth; the sessionfile fold at ListSessions is that
// read's zero-attach source, NOT this seam's).

import (
	"context"
	"errors"
	"testing"

	"github.com/lenaxia/llmsafespaces/pkg/agent"
)

// fUserID/fWorkspaceID/fixtureSessionID ride the contract fixtures
// (contract_test.go); the recorded get_state carries model
// fixture-model/fixture.

// TestAdapterSessionModelRef_LiveGetStateFold pins the dedicated arm:
// the model answers from the LIVE get_state fold — the fixture's
// recorded state (fixture-model/fixture), exactly what GetSession
// surfaces, through the arm the HarnessRouter dispatches.
func TestAdapterSessionModelRef_LiveGetStateFold(t *testing.T) {
	a, _ := newFixtureAdapter(t)

	ref, err := a.SessionModelRef(context.Background(), fUserID, fWorkspaceID, fixtureSessionID)
	if err != nil {
		t.Fatalf("SessionModelRef: %v", err)
	}
	if ref == nil {
		t.Fatalf("the live get_state fold answers the model — never a silent nil")
	}
	if ref.ID != "fixture-model" || ref.Provider != "fixture" {
		t.Fatalf("model: %+v", ref)
	}
}

// TestAdapterSessionModelRef_DownIsError pins the LIVE-truth posture:
// a pi-down read is an ERROR (the caller's differing-policy and the
// creator-snapshot capture surface it) — never a silent nil that would
// read as "the session carries no model".
func TestAdapterSessionModelRef_DownIsError(t *testing.T) {
	a, ft := newFixtureAdapter(t)
	ft.setDown()

	_, err := a.SessionModelRef(context.Background(), fUserID, fWorkspaceID, fixtureSessionID)
	if err == nil {
		t.Fatalf("a pi-down read is an ERROR — never a silent nil")
	}
	if errors.Is(err, context.Canceled) {
		t.Fatalf("unexpected sentinel: %v", err)
	}
}

// TestAdapterSessionModelRef_GoneIsTyped pins the gone arm: a session
// pi reports gone fails typed (agent.ErrSessionNotFound) — the caller
// distinguishes a dead session from a transport failure.
func TestAdapterSessionModelRef_GoneIsTyped(t *testing.T) {
	a, _ := newFixtureAdapter(t)

	_, err := a.SessionModelRef(context.Background(), fUserID, fWorkspaceID, "nosuchsession0000")
	if !errors.Is(err, agent.ErrSessionNotFound) {
		t.Fatalf("expected typed gone, got %v", err)
	}
}
