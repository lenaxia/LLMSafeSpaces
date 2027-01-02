// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build integration

package database

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/pkg/shortid"
	"github.com/lenaxia/llmsafespaces/pkg/types"
)

// #1889 F1 — durable phrase binding, the integration tier. The ledger
// is keyed independently of the session_index row, so a session whose
// row died and is later re-born CONVERGES ON ITS ORIGINAL phrase:
//
//  1. REGISTER → row born with P1; the ledger holds P1.
//  2. Row death (hard delete / reap — any path that removes the row).
//  3. Re-register (the resurrection vector: late events, backfill,
//     create_session retry) → the row is born under P1 again, NEVER a
//     fresh mint.
//
// Also pins: the migration backfill (pre-ledger minted rows become
// ledger-known), and the upsert-leg convergence (UpsertSessionTitle on
// an absent row births it under the ledger phrase).

func TestIntegration_PhraseLedger_ResurrectionConvergesOnOriginalPhrase(t *testing.T) {
	svc, h := newIntegrationService(t)
	ctx := h.NewContext()
	wsID, sesID := "int-ws-1889-ledger", "ses_"+h.ID()

	first, err := svc.EnsureSessionRegistered(ctx, wsID, sesID, types.SessionBirth{Harness: "opencode"})
	require.NoError(t, err)
	require.True(t, shortid.IsShortIDForm(first), "minted %q must be a phrase", first)

	// Row death — the delete every reap/hard-delete path runs.
	require.NoError(t, svc.DeleteSessionTree(ctx, wsID, sesID))

	// Resurrection: the registration seam re-births the row.
	second, err := svc.EnsureSessionRegistered(ctx, wsID, sesID, types.SessionBirth{Harness: "opencode"})
	require.NoError(t, err)
	assert.Equal(t, first, second,
		"a resurrected session must CONVERGE on its original phrase (the durable binding, #1889 F1)")
}

func TestIntegration_PhraseLedger_UpsertRebirthCarriesLedgerPhrase(t *testing.T) {
	svc, h := newIntegrationService(t)
	ctx := h.NewContext()
	wsID, sesID := "int-ws-1889-upsert", "ses_"+h.ID()

	first, err := svc.EnsureSessionRegistered(ctx, wsID, sesID, types.SessionBirth{Harness: "opencode"})
	require.NoError(t, err)

	require.NoError(t, svc.DeleteSessionTree(ctx, wsID, sesID))

	// ID1: the OTHER resurrection vector is closed — a late title event
	// on the dead row writes nothing (observations are update-only)…
	require.ErrorIs(t, svc.UpsertSessionTitle(ctx, wsID, sesID, "Resurrected"), types.ErrSessionUnknown)
	var rows int
	require.NoError(t, svc.DB.QueryRowContext(ctx,
		`SELECT count(*) FROM session_index WHERE workspace_id = $1 AND session_id = $2`, wsID, sesID).Scan(&rows))
	require.Zero(t, rows, "an observation never re-births a dead row")
	// …and the registry's existence-checked birth (the adopter, after a
	// live probe) re-births it under the ledger phrase.
	_, err = svc.EnsureSessionRegistered(ctx, wsID, sesID, types.SessionBirth{Evidence: types.SessionEvidenceProbed})
	require.NoError(t, err)

	var got string
	require.NoError(t, svc.DB.QueryRowContext(ctx,
		`SELECT short_id FROM session_index WHERE workspace_id = $1 AND session_id = $2`,
		wsID, sesID).Scan(&got))
	assert.Equal(t, first, got,
		"a rebirth must carry the ledger phrase (#1889 F1)")
}

func TestIntegration_PhraseLedger_MigrationBackfillKnowsLivePhrases(t *testing.T) {
	svc, h := newIntegrationService(t)
	ctx := h.NewContext()
	wsID, sesID := "int-ws-1889-backfill", "ses_"+h.ID()

	minted, err := svc.EnsureSessionRegistered(ctx, wsID, sesID, types.SessionBirth{Harness: "opencode"})
	require.NoError(t, err)

	// The migration backfilled every live minted row; the ledger must
	// already know this phrase (a later claim must NOT outrank it).
	var led string
	require.NoError(t, svc.DB.QueryRowContext(ctx,
		`SELECT short_id FROM session_phrase_ledger WHERE workspace_id = $1 AND session_id = $2`,
		wsID, sesID).Scan(&led))
	assert.Equal(t, minted, led, "the ledger row for a live session carries its actual phrase")
}

func TestIntegration_PhraseLedger_DistinctSessionsKeepDistinctPhrases(t *testing.T) {
	svc, h := newIntegrationService(t)
	ctx := h.NewContext()
	wsID := "int-ws-1889-distinct"

	a, err := svc.EnsureSessionRegistered(ctx, wsID, "ses_a_"+h.ID(), types.SessionBirth{Harness: "opencode"})
	require.NoError(t, err)
	b, err := svc.EnsureSessionRegistered(ctx, wsID, "ses_b_"+h.ID(), types.SessionBirth{Harness: "opencode"})
	require.NoError(t, err)
	assert.NotEqual(t, a, b, "unrelated sessions never share a phrase")
}

func TestIntegration_PhraseLedger_WorkspaceResetClearsLedger(t *testing.T) {
	svc, h := newIntegrationService(t)
	ctx := h.NewContext()
	wsID, sesID := "int-ws-1889-reset", "ses_"+h.ID()

	first, err := svc.EnsureSessionRegistered(ctx, wsID, sesID, types.SessionBirth{Harness: "opencode"})
	require.NoError(t, err)
	require.True(t, shortid.IsShortIDForm(first))

	// The workspace-reset path clears BOTH the rows and the ledger
	// (the migration header's recorded retention posture: ledger rows
	// live as long as the workspace).
	require.NoError(t, svc.DeleteSessionIndex(ctx, wsID))

	var n int
	require.NoError(t, svc.DB.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM session_phrase_ledger WHERE workspace_id = $1`, wsID).Scan(&n))
	assert.Zero(t, n, "the reset path must clear the ledger (no phrases outliving their workspace)")

	// Post-reset, a new session in the workspace mints fresh (the old
	// binding is gone with the workspace — nothing converges on dead
	// phrases).
	next, err := svc.EnsureSessionRegistered(ctx, wsID, sesID, types.SessionBirth{Harness: "opencode"})
	require.NoError(t, err)
	assert.True(t, shortid.IsShortIDForm(next))
}
