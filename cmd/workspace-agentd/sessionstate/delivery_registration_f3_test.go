// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package sessionstate_test

// delivery_registration_f3_test.go — the F3 born-red pins (the
// 2026-12-19 rev-2 real-LLM verification): the projection's session set
// is built from the store reseed (pi's FILE scan — the dir IS the
// store) and the event fold (the pump's subscriptions, file-scan
// discovered). A BRIDGE-MINTED session — the harness-internal id the
// ABI Deliver admits — has no transcript file until its first prompt,
// so neither source ever admitted it: GetSnapshot answered not_found
// for the session's whole life (the live pod's shape: "unknown session:
// <hex>" at every poll), the subscribe-time snapshots carried no row
// for it (the ABI Events stream rendered snapshot-only), and the fold
// had nothing for the turn's busy deltas to land on. The fix: the
// Deliver path (the ack AND the boot-replay re-drive) registers the
// session in the projection's set at delivery time — the snapshot then
// answers, the busy deltas flow, and the delivery ladder converges on
// the store evidence (F4's file-scan reads).

import (
	"context"
	"testing"
	"time"

	"connectrpc.com/connect"
	"github.com/lenaxia/llmsafespaces/cmd/workspace-agentd/sessionstate"
	abiv1 "github.com/lenaxia/llmsafespaces/pkg/abi/v1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// f3Authority builds the ledger authority with the F3 registration hook
// wired exactly as the production wiring does (the closure over the
// not-yet-constructed authority — the Wake seam's pattern).
func f3Authority(t *testing.T) *sessionstate.Authority {
	t.Helper()
	var a *sessionstate.Authority
	a, err := sessionstate.New(sessionstate.Config{
		PlatformDir: t.TempDir(),
		Parser:      &fixtureParser{},
		Store:       &mapStore{},
		Passwords:   []string{"pw"},
		Admitter:    &recordingAdmitter{},
		FastCursor:  true,
		RegisterDeliverySession: func(sessionID string) {
			if a == nil {
				return
			}
			a.RegisterDeliverySession(sessionID)
		},
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = a.Close() })
	return a
}

// TestDeliverRegistersBridgeMintedSession is F3's born-red pin: a
// session the projection has NEVER seen (no reseed seed, no event fold)
// must answer GetSnapshot from the Deliver ack onward — UNKNOWN (the
// honest no-evidence shape), never not_found. The busy delta folds onto
// the registered record (the turn's busy truth flows), and the settle
// delta lands IDLE. Born-red verified: pre-fix the first GetSnapshot
// returned connect.CodeNotFound ("unknown session") — the shape the
// agentd-ABI leg chased for its whole 90s window.
func TestDeliverRegistersBridgeMintedSession(t *testing.T) {
	a := f3Authority(t)
	sid := "bridge-minted-413699bc" // the harness-internal id Deliver addresses

	ack, err := a.Deliver(context.Background(), connect.NewRequest(&abiv1.DeliveryRequest{
		SessionId: sid, EntryId: "f3-entry-1", Attempt: 1,
		Parts: []*abiv1.DeliveryPart{{Part: &abiv1.DeliveryPart_Text{Text: "the turn the ABI leg drives"}}},
	}))
	require.NoError(t, err)
	require.NotEmpty(t, ack.Msg.GetEntryId(), "the admission must ledger the delivery")

	// THE BORN-RED ARM: immediately post-ack (before any harness event
	// could fold — the bridge-minted session's transcript file does not
	// exist yet, so none will), the snapshot must ANSWER. The status is
	// the #1574 derived truth: the delivery is in flight (the ledger
	// row — ledgered ∪ admitted-unpromoted — is this session's queue),
	// so the snapshot renders BUSY with the component saying why. The
	// pre-fix code answered not_found ("unknown session") here — the
	// shape the agentd-ABI leg chased for its whole 90s window.
	snap, err := a.GetSnapshot(context.Background(), connect.NewRequest(&abiv1.GetSnapshotRequest{SessionId: sid}))
	require.NoError(t, err, "GetSnapshot must answer from the Deliver ack onward (pre-fix: not_found 'unknown session' for the session's whole life)")
	require.Equal(t, sid, snap.Msg.GetSessionId())
	require.Equal(t, abiv1.SessionStatus_SESSION_STATUS_BUSY, snap.Msg.GetStatus(),
		"the in-flight delivery is the #1574 derived busy (the ledger row is this session's queue) — the snapshot answers with the components, never not_found")
	require.True(t, snap.Msg.GetBusy().GetBusy(), "the busy components carry the why (D9: ONE busy answer)")
	require.EqualValues(t, 1, snap.Msg.GetQueueDepth(), "the queued admission is the depth-1 queue")

	// Idempotence: a duplicate Deliver re-registers nothing harmful.
	_, err = a.Deliver(context.Background(), connect.NewRequest(&abiv1.DeliveryRequest{
		SessionId: sid, EntryId: "f3-entry-1", Attempt: 1,
		Parts: []*abiv1.DeliveryPart{{Part: &abiv1.DeliveryPart_Text{Text: "the turn the ABI leg drives"}}},
	}))
	require.NoError(t, err)
	snap, err = a.GetSnapshot(context.Background(), connect.NewRequest(&abiv1.GetSnapshotRequest{SessionId: sid}))
	require.NoError(t, err)
	require.Equal(t, sid, snap.Msg.GetSessionId(), "the duplicate ack's session surface still answers")

	// The busy deltas flow onto the registered record: the turn's
	// agent_start folds BUSY (already the derived verdict — the status
	// event agrees with the queue), and once the row terminates on the
	// store evidence (the sweep) the settle delta lands IDLE — the
	// never-idle guard's baseline for the next turn.
	a.Ingest([]byte("busy " + sid))
	snap, err = a.GetSnapshot(context.Background(), connect.NewRequest(&abiv1.GetSnapshotRequest{SessionId: sid}))
	require.NoError(t, err)
	require.Equal(t, abiv1.SessionStatus_SESSION_STATUS_BUSY, snap.Msg.GetStatus(),
		"the turn's busy delta must land on the registered record (the ABI Events stream's busy-propagating arm)")

	// The settle: the sweep terminates the row on the store evidence
	// (the mapStore says idle-at-rest, no live turn) and the settle
	// delta lands IDLE once nothing is in flight (the #1574 single
	// busy definition). Eventually: a live admission may hold the
	// session's single-flight for one pass — the next pass converges.
	require.Eventually(t, func() bool {
		a.Reconcile(context.Background())
		a.Ingest([]byte("idle " + sid))
		snap, err := a.GetSnapshot(context.Background(), connect.NewRequest(&abiv1.GetSnapshotRequest{SessionId: sid}))
		return err == nil && snap.Msg.GetStatus() == abiv1.SessionStatus_SESSION_STATUS_IDLE
	}, 5*time.Second, 100*time.Millisecond,
		"the settle delta lands IDLE once the row terminated and nothing is in flight (the #1574 single busy definition)")
}

// TestDeliverRowReachesTurnEnded is F3's fidelity pin (the ladder's
// terminal state): the delivery row converges ADMITTED → TURN_ENDED on
// the store-evidence sweep once the turn settles. The sweep is
// store-driven (reconcileLocked), so this arm is green pre-fix too — it
// pins the JOIN's end-to-end shape: a bridge-minted session's delivery
// reaches its terminal state (the pre-fix live shape stalled rows at
// ADMITTED under the attach-refused evidence reads — F4's compounding,
// fixed by the store reader's file-scan reads).
func TestDeliverRowReachesTurnEnded(t *testing.T) {
	a := f3Authority(t)
	sid := "bridge-minted-ladder"

	_, err := a.Deliver(context.Background(), connect.NewRequest(&abiv1.DeliveryRequest{
		SessionId: sid, EntryId: "f3-ladder-1", Attempt: 1,
		Parts: []*abiv1.DeliveryPart{{Part: &abiv1.DeliveryPart_Text{Text: "the turn that settles"}}},
	}))
	require.NoError(t, err)

	st := waitForState(t, wireClient(t, a), "f3-ladder-1", 1, abiv1.LedgerState_LEDGER_STATE_ADMITTED)
	require.NotNil(t, st, "the admission lands (the recording admitter answers wire-msg)")

	// The store evidence: the session is idle at rest (the turn
	// settled). The reconcile sweep reads it and terminates the row
	// (the sweep's settle signal is EXPLICIT: idle AND no live turn —
	// the mapStore carries no live-busy evidence).
	require.Eventually(t, func() bool {
		a.Reconcile(context.Background()) // the sweep's outcome is the row state's to name
		status, err := a.GetDeliveryStatus(context.Background(), connect.NewRequest(&abiv1.GetDeliveryStatusRequest{
			EntryId: "f3-ladder-1", Attempt: 1,
		}))
		return err == nil && status.Msg.GetState() == abiv1.LedgerState_LEDGER_STATE_TURN_ENDED
	}, 5*time.Second, 100*time.Millisecond,
		"the delivery row must reach its terminal state on the settle (the ladder's funnel: ledgered → admitted → turn-ended)")
}

// TestRegistrationSilentNoSeqNoFrame pins the registration's SILENT
// posture: the direct Config-hook target is idempotent and carries no
// harness-attested truth — the projection answers UNKNOWN without a
// fabricated verdict, and a re-arm never mutates an existing record.
func TestRegistrationSilentNoSeqNoFrame(t *testing.T) {
	a := f3Authority(t)
	a.RegisterDeliverySession("silent-reg-1")
	snap, err := a.GetSnapshot(context.Background(), connect.NewRequest(&abiv1.GetSnapshotRequest{SessionId: "silent-reg-1"}))
	require.NoError(t, err)
	assert.Equal(t, abiv1.SessionStatus_SESSION_STATUS_UNKNOWN, snap.Msg.GetStatus())

	a.RegisterDeliverySession("silent-reg-1") // the idempotent re-arm
	snap, err = a.GetSnapshot(context.Background(), connect.NewRequest(&abiv1.GetSnapshotRequest{SessionId: "silent-reg-1"}))
	require.NoError(t, err)
	assert.Equal(t, abiv1.SessionStatus_SESSION_STATUS_UNKNOWN, snap.Msg.GetStatus(),
		"the re-arm never mutates an existing record")
}

// wireClient wraps the authority's handler for the status-op fixtures.
func wireClient(t *testing.T, a *sessionstate.Authority) abiclientIface {
	t.Helper()
	_, h := a.Handler()
	return newAuthedServer(t, h)
}
