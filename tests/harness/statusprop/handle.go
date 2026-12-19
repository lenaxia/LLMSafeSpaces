// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package statusprop

import (
	"context"
	"fmt"

	"github.com/lenaxia/llmsafespaces/pkg/agent"
)

// handle.go — the harness handle: the ONE parameterization point
// (§0.3 rule 4: "the behavior suite is ONE implementation
// parameterized by a harness handle... the suite drives
// spawn/send/settle/restore/compact through the interface; the harness
// handle selects the adapter and reads its flag declarations").
//
// The interface carries NO harness vocabulary: every method speaks the
// contract's abstract verbs (spawn/drive/settle/release/restart/
// upgrade) and the harness-blind truth record (TruthView). Two
// implementations exist:
//
//   - fakeHarness (fake.go) — the tier-1 scripted harness:
//     harness-blind by construction (it speaks the contract's ABI
//     plane, the authority's input plane — the same fold the
//     production adapters' parsers feed) and runs WITHOUT credentials.
//   - realHandle (real.go) — the tier-2/3 handle over the
//     registry-constructed Adapter (agent.NewAdapterForType — the ONE
//     registry's adapter seam; zero per-harness construction code
//     here).
//
// A third harness joins by implementing the interface (or the Adapter
// factory) and declaring its §1.3 flags — zero changes to the driver.

// SessionRef is one handle-spawned session's identity.
type SessionRef struct {
	ID string
}

// HarnessHandle is the abstracted harness interface the driver runs
// the edge matrix over.
type HarnessHandle interface {
	// ID is the registered harness id (the ONE registry's value).
	ID() agent.AgentType
	// Flags is the harness's declared §1.3 bindings (the arms' map).
	Flags() FlagSet

	// Spawn births one session. The truth MUST read idle-or-absent at
	// rest (never busy at spawn — the never-prompted footprint is not
	// turn activity).
	Spawn(ctx context.Context) (SessionRef, error)

	// Drive admits one user turn asynchronously: it returns once the
	// prompt is admitted (the turn runs — busy truth is the turn's
	// propagation, not the drive's return). Exactly one transcript user
	// entry per logical prompt (B1's exactly-once at the edge).
	Drive(ctx context.Context, s SessionRef, prompt string) error

	// DriveTurn is the phase-setup verb: drive the session's NEXT turn
	// to the named phase (busy leaves the turn in flight; settled and
	// failed complete it — settled against the settle witness, failed
	// TYPED). Every await inside is window-bounded; a window breach is
	// the setup's failure (the dump carries it).
	DriveTurn(ctx context.Context, s SessionRef, phase Phase, prompt string) error

	// HoldTurn drives a turn that STAYS in flight (the mid-chain busy
	// premise: the turn is running when the lifecycle edge lands). The
	// prompt lands exactly once; busy truth propagates within
	// WindowBusyPropagate; nothing completes it until FinishHeldTurn.
	HoldTurn(ctx context.Context, s SessionRef, prompt string) error

	// FinishHeldTurn resolves the held turn honestly — settle (the
	// settle witness) or typed failure, within WindowSettlePropagate.
	FinishHeldTurn(ctx context.Context, s SessionRef) error

	// AwaitSettle waits for the DECLARED settle witness (the
	// witness.settle binding decides what proves the turn ended) and
	// returns the outcome's transcript shape. A turn that neither
	// settles nor fails typed within its bound is the B0 silence class.
	AwaitSettle(ctx context.Context, s SessionRef, w Window) (SettleOutcome, error)

	// AwaitFailure waits for the turn's TYPED failure (B2's closed enum
	// at the interface: aborted is a legal class and is NEVER
	// overwritten by any repair).
	AwaitFailure(ctx context.Context, s SessionRef, w Window) (FailureOutcome, error)

	// Abort stops the in-flight turn (the typed-failure drive's user
	// abort — non-destructive, design 0049 §3).
	Abort(ctx context.Context, s SessionRef) error

	// Release runs the release verb (the reap's graceful ladder where
	// the fleet.release witness is the supervisor drain; the documented
	// no-op where it is no_runtime_footprint). Idempotent; the
	// transcript survives (#1627).
	Release(ctx context.Context, s SessionRef) error

	// Restart kills the harness's runtime (the mid-turn death edge) and
	// runs the documented boot recovery (the authority's boot reseed).
	// The truth converges within WindowDeathConvergence — never latched
	// busy.
	Restart(ctx context.Context) error

	// Upgrade crosses the generation boundary (B7's harness-upgrade
	// edge): the authority's generation-change reseed (busy reset,
	// orphan fold, ordered flush).
	Upgrade(ctx context.Context) error

	// Restore re-attaches the session on demand (#1627's reversible
	// contract): the next drive works; no busy truth is manufactured by
	// the restore itself.
	Restore(ctx context.Context, s SessionRef) error

	// LapseClaim marks the session's board claim LAPSED — the store
	// evidence the next re-read sees (the claim-token guard's premise).
	// A composition that cannot observe the board-plane lapse returns
	// a *SkipError (the typed skip; the cell skips loudly naming its
	// scope — never a fake lapse).
	LapseClaim(ctx context.Context, s SessionRef) error

	// HoldLiveBusy arms the live-registry veto (the record-vs-alive
	// seam): the harness's LIVE turn registry still sees the turn while
	// the LIST record reads idle — the evidence the never-idle guard
	// reads instead of the record.
	HoldLiveBusy(ctx context.Context, s SessionRef) error

	// ReclaimEvidence runs the claim re-drive's re-read: the evidence
	// pass re-derives the truth from the store (the authority's
	// reconcile pass where the composition owns it) and re-enters the
	// drive under a fresh claim token. Reports whether the re-read
	// cleared a stale busy mark.
	ReclaimEvidence(ctx context.Context, s SessionRef) (clearedBusy bool, err error)

	// Truth reads the platform truth for one session (the projection's
	// harness-blind record). A read error is an UNREADABLE witness —
	// the caller degrades conservatively (never idle-by-default, B3's
	// rule) and the await's dump carries the error.
	Truth(ctx context.Context, s SessionRef) (TruthView, error)

	// TranscriptEntries counts the session's transcript user entries
	// matching text EXACTLY — the exactly-once oracle (B1 at the edge;
	// the durable witness the transcript_tail binding declares).
	TranscriptEntries(ctx context.Context, s SessionRef, text string) (int, error)
}

// SettleOutcome is one settled turn's projectable shape (B1: the
// settle witness must yield a projectable response — never empty).
type SettleOutcome struct {
	// AssistantText is the response's text (empty is the zero-part
	// RED shape unless Failure is set).
	AssistantText string
	// TurnCount is the truth surface's busy→idle edge count after the
	// settle (-1 when uncountable).
	TurnCount int
}

// FailureOutcome is one typed failure's shape (B2's closed enum at the
// interface).
type FailureOutcome struct {
	// Code is the typed failure class (the session.ErrCode* vocabulary
	// where the adapter carries it).
	Code string
	// Verbatim is the observed reason verbatim (the gateway's own words
	// when one exists — B2's fidelity rule).
	Verbatim string
}

// HarnessSummary renders the handle's identity line (leg names,
// reports) from its declared flags.
func HarnessSummary(h HarnessHandle) string { return summaryFromFlags(h.Flags()) }

// legName renders the matrix cell's leg name.
func legName(e Edge, p Phase) string {
	return fmt.Sprintf("%s/%s", e, p)
}

// timeoutCtx derives a leg-bounded context (the leg budget's clock is
// the leg's ctx bound — a leg can never outlive its budget silently).
func timeoutCtx(parent context.Context, b *RunBudget) (context.Context, context.CancelFunc) {
	if b == nil || b.Leg <= 0 {
		return context.WithCancel(parent)
	}
	return context.WithTimeout(parent, scaleDuration(b.Leg, windowScale()))
}
