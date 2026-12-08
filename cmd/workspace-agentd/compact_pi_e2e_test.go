// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect"
	abiv1 "github.com/lenaxia/llmsafespaces/pkg/abi/v1"
	"github.com/stretchr/testify/require"
)

// compact_pi_e2e_test.go — #2222's compact-verb closure, the pi arm.
// The parity audit recorded pi's missing manual compaction as a
// "declared divergence" (seamclient.go's §1.5 citation); the pinned
// binary (v1.5.2, re-verified identical on the now-pinned v1.8.0)
// actually serves the compact RPC command
// (rpc-commands.md #compact) — synchronous, model-free (the session's
// current model summarizes), ABORTING any running turn first (pi's
// own AgentSession.compact: "Manual compaction never retries or
// continues the interrupted agent turn"). The born-red pins hold the
// three behaviors the story's ACs name:
//
//   - an idle target TRIGGERS compaction: the compact command reaches
//     the pinned child and the tool answers "compacted";
//   - a busy target gets the CLEAR actionable refusal (pi never
//     queues a compaction — the shared "scheduled" promise would fire
//     a turn-aborting command at the very turn it claimed to wait
//     for; the 2026-12-07 claret-persimmon finding one layer deeper);
//   - a model override is refused (pi has no per-compaction model).
//
// plus the ACTION arm: the pi actor's Compact routes the ONE
// mechanism (compactSession) — the frontend /compact works on a pi
// pod exactly as on an opencode pod. The opencode legs of every
// behavior stay pinned by compact_action_e2e_test.go (byte-identical
// mechanics — the parity pin).

// withSeamPiBusy injects the pi seam arm's busy truth (the global
// snapshot source the ONE selection point wires) for one test; the
// injection is removed on cleanup so later pins read the fixture's
// honest no-evidence empty map.
func withSeamPiBusy(t *testing.T, statuses map[string]string) {
	t.Helper()
	setSeamPiBusyStatuses(func() map[string]string { return statuses })
	t.Cleanup(func() { setSeamPiBusyStatuses(nil) })
}

// TestMCPCompact_PiHarness_Compacts pins the tool's core promise on
// a pi pod: an idle session's compact RUNS. The compact command must
// reach the pinned child (the fake records one "compact" line per
// command) and the tool must answer the synchronous verdict.
// Born-red on the declared-divergence posture: the capability probe
// refused at compactSession entry ("this harness has no compaction
// verb") — the bare error the live report carried.
func TestMCPCompact_PiHarness_Compacts(t *testing.T) {
	srv, fixture := piSeamFixture(t)
	piSeamWriteSessionFile(t, fixture, "pincompact1", "Pin Compact Title", "hello from compact pin", "the compact pin reply")

	out, err := mcpCompact(context.Background(), "seam-pin-pw", "pincompact1", "")
	require.NoError(t, err, "compact must drive pi's compact command (was: the bare no-verb refusal)")
	require.Contains(t, out, `"status":"compacted"`, "an idle pi target compacts synchronously — the response envelope arrives after the summarization")

	// The compact command reached the pinned child.
	require.Eventually(t, func() bool {
		for _, l := range piFakeLines(filepath.Join(fixture, "cmds", "pincompact1.cmds")) {
			if l == "compact" {
				return true
			}
		}
		return false
	}, 10*time.Second, 50*time.Millisecond, "the compact command must reach the pinned child")
	_ = srv
}

// TestMCPCompact_PiHarness_BusyRefusesClear pins the busy branch's
// pi verdict: pi's compact ABORTS the running turn (never retries or
// continues it — pi's own semantics), so the shared machinery's
// "scheduled at the turn boundary" answer would be a lie that then
// aborts the caller's own turn. A busy pi target must refuse AT CALL
// TIME with the actionable message — never "scheduled", never a
// command on the wire, never a bare error.
func TestMCPCompact_PiHarness_BusyRefusesClear(t *testing.T) {
	srv, fixture := piSeamFixture(t)
	piSeamWriteSessionFile(t, fixture, "pincompact2", "Pin Busy Title", "hello from busy pin", "the busy pin reply")
	withSeamPiBusy(t, map[string]string{"pincompact2": "busy"})

	_, err := mcpCompact(context.Background(), "seam-pin-pw", "pincompact2", "")
	require.Error(t, err, "a busy pi target must refuse at call time (never answer scheduled)")
	msg := err.Error()
	require.Contains(t, msg, "never interrupts a running turn", "the refusal states pi's real busy semantics")
	require.Contains(t, msg, "retry when the current turn ends", "the refusal is actionable")
	require.Contains(t, msg, "auto-compacts", "the refusal names pi's own threshold behavior — the caller's other remedy")

	// No compact may hit the wire: the refusal fired BEFORE the arm's
	// verb (the claret-persimmon lesson — a detached fire drowns the
	// verdict in a WARN; here there is no fire at all).
	require.Never(t, func() bool {
		for _, l := range piFakeLines(filepath.Join(fixture, "cmds", "pincompact2.cmds")) {
			if l == "compact" {
				return true
			}
		}
		return false
	}, 500*time.Millisecond, 50*time.Millisecond, "no compact command may be issued against a busy pi target")
	_ = srv
}

// TestMCPCompact_PiHarness_ModelOverrideRefused pins the tool's model
// parameter on pi: pi's compact takes no model (the session's current
// model summarizes), and a set_model+compact dance would move the
// WHOLE session to the override model and keep it there — a side
// effect the caller never asked for. The override is refused with the
// actionable verdict, never silently dropped, never approximated.
func TestMCPCompact_PiHarness_ModelOverrideRefused(t *testing.T) {
	srv, fixture := piSeamFixture(t)
	piSeamWriteSessionFile(t, fixture, "pincompact3", "Pin Model Title", "hello from model pin", "the model pin reply")

	_, err := mcpCompact(context.Background(), "seam-pin-pw", "pincompact3", "p/vision")
	require.Error(t, err, "a model override must be refused on pi (pi has no per-compaction model)")
	require.Contains(t, err.Error(), "session's current model", "the refusal names pi's real behavior")
	require.Contains(t, err.Error(), "omit model", "the refusal is actionable")

	require.Never(t, func() bool {
		for _, l := range piFakeLines(filepath.Join(fixture, "cmds", "pincompact3.cmds")) {
			if l == "compact" || l == "set_model" {
				return true
			}
		}
		return false
	}, 500*time.Millisecond, 50*time.Millisecond, "neither compact nor set_model may hit the wire under a refused override")
	_ = srv
}

// TestPiActionSurface_DeclaresCompact pins the boot capability
// report: the pi authority declares action.compact (the gate at
// Authority.Act answers notSupported for undeclared verbs — the
// frontend /compact would 501 without this row).
func TestPiActionSurface_DeclaresCompact(t *testing.T) {
	require.Contains(t, piActionSurface(), abiv1.ActionType_ACTION_TYPE_COMPACT,
		"the pi authority must declare action.compact (the #2222 compact-verb closure)")
}

// TestPiActorAct_Compact_RoutesTheOneMechanism pins the ACTION arm's
// full chain on the production wiring: Authority.Act (the capability
// gate that 501'd before the surface carried COMPACT) → the pi
// actor's Compact arm → compactSession's pi path → the bridge → the
// pinned child's compact command. The same ONE mechanism the MCP tool
// rides — the #2145 rule, now both harnesses.
func TestPiActorAct_Compact_RoutesTheOneMechanism(t *testing.T) {
	authority, _, fixture, _ := piAuthorityFixture(t)
	sid := "pinactcompact1"
	piAuthSessionFile(t, fixture, sid)
	piAuthEntriesFor(t, fixture, sid, "Hi", "compact reply")

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	res, err := authority.Act(ctx, connect.NewRequest(&abiv1.ActionRequest{
		SessionId: sid,
		Action:    &abiv1.ActionRequest_Compact{Compact: &abiv1.CompactAction{}},
	}))
	require.NoError(t, err, "the compact action must execute on pi (was: notSupported at the capability gate)")
	require.NotNil(t, res.Msg.GetCompact())

	// The ONE mechanism drove the child: compact landed on the wire
	// under the addressed session id.
	require.Eventually(t, func() bool {
		cmds := strings.Join(piFakeLines(filepath.Join(fixture, "cmds", sid+".cmds")), "\n")
		return strings.Contains(cmds, "compact")
	}, 10*time.Second, 50*time.Millisecond, "the compact command must reach the pinned child through the actor's route")
}

// TestPiActorAct_Compact_BusyRefuses pins the ACT route's busy verdict
// (review r1, finding compact-pi-e2e-act-busy-unpinned): the actor
// arm must surface compactSessionPi's call-time refusal as an Act
// ERROR — never the frozen empty CompactResult (a silent false
// success on the frontend /compact), never opencode's "scheduled" —
// and no compact command may reach the child. The MCP route's busy
// refusal is pinned above (TestMCPCompact_PiHarness_BusyRefusesClear);
// this is the actor arm's own error-mapping surface — a regression
// that swallows the refusal and answers success stays red here.
func TestPiActorAct_Compact_BusyRefuses(t *testing.T) {
	authority, _, fixture, _ := piAuthorityFixture(t)
	require.NotNil(t, authority)

	sid := "pinactbusy1"
	piAuthSessionFile(t, fixture, sid)
	piAuthEntriesFor(t, fixture, sid, "Hi", "busy refusal reply")

	// The busy truth the seam client reads (the injected
	// harness-status snapshot — the design-0055 busy authority).
	withSeamPiBusy(t, map[string]string{sid: "busy"})

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	res, err := authority.Act(ctx, connect.NewRequest(&abiv1.ActionRequest{
		SessionId: sid,
		Action:    &abiv1.ActionRequest_Compact{Compact: &abiv1.CompactAction{}},
	}))
	require.Error(t, err, "a busy target must surface the refusal as an Act error — never a silent empty CompactResult")
	require.Nil(t, res, "no result may ride a refused compact")
	require.Contains(t, err.Error(), "never interrupts a running turn",
		"the actor arm must map compactSessionPi's actionable verdict verbatim, not swallow it")
	require.Contains(t, err.Error(), "auto-compacts at its own threshold",
		"the remedy rides the refusal (the worker's actionable path)")

	// The refusal happened BEFORE any wire call: no child, no compact.
	for _, l := range piFakeLines(filepath.Join(fixture, "cmds", sid+".cmds")) {
		require.NotEqual(t, "compact", l, "no compact may reach the child on a busy refusal")
	}
}
