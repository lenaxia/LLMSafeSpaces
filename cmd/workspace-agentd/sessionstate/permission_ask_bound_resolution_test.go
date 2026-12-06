// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package sessionstate_test

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	abiv1 "github.com/lenaxia/llmsafespaces/pkg/abi/v1"
)

// permission_ask_bound_resolution_test.go — the #2191 pins: the deny-bound
// knob resolves ONCE, at the authority construction entry (sessionstate.New)
// — the single site every harness leg flows through. The round-2 audit's
// finding: the knob resolved at TWO wiring sites (the opencode and pi legs
// of authority construction); one knob function, two callers — a third
// harness path is where that drifts. Post-#2191 the wiring legs leave
// Config.PermissionAskBound unset and New resolves it; an explicit config
// value (the #2127 pins' injection seam) keeps winning verbatim.
//
// Resolution semantics pinned here:
//   - an unset field resolves the env knob
//     LLMSAFESPACES_PERMISSION_ASK_DENY_BOUND (seconds) at construction;
//   - unset/malformed/non-positive env falls to PermissionAskBoundDefault —
//     a broken knob must never widen into a zero bound;
//   - an explicit positive config value wins over the env knob.
//
// Red discipline: the env-honored pin is born red against the pre-#2191
// shape (the env was read only at the two wiring sites — an authority
// constructed directly with the field unset never saw it).

// PIN 2191-A (the env knob honored at construction): a knobless authority
// (field unset — the shape both harness legs now hand New) resolves the
// env knob: past the env-set bound the ask denies, and the deny feedback
// names the RESOLVED bound — the value the construction site produced.
func TestPin_2191_EnvKnobResolvesAtConstruction(t *testing.T) {
	t.Setenv("LLMSAFESPACES_PERMISSION_ASK_DENY_BOUND", "1")
	h := newBoundHarness(t, func(string) bool { return true }, 0)

	h.a.IngestForTest(askPermission("ses_worker", "per_env"))
	h.store.register("ses_worker", &abiv1.InputRequest{Id: "per_env", Kind: abiv1.InputKind_INPUT_KIND_PERMISSION})
	time.Sleep(1300 * time.Millisecond) // past the 1s env-resolved bound

	stats := h.a.Reconcile(context.Background())
	require.Equal(t, 1, stats.PermissionAskDenied, "the env-set bound resolved at construction denied the ask")
	answers := h.actor.answersOf()
	require.Len(t, answers, 1)
	require.Contains(t, answers[0].GetMessage(), "1s",
		"the deny feedback names the construction-resolved bound (the env value, not the default)")
}

// PIN 2191-B (the broken knob falls to the default): a knobless authority
// under every degenerate env shape still bounds asks at
// PermissionAskBoundDefault — an ask aged far inside 10m survives the
// pass. A malformed or non-positive knob must never widen into a zero
// bound (the #2127 discipline, now enforced at the single site).
func TestPin_2191_BrokenKnobFallsToDefault(t *testing.T) {
	for _, tc := range []struct {
		name string
		env  string
		set  bool
	}{
		{name: "unset", set: false},
		{name: "garbage", env: "not-a-number", set: true},
		{name: "zero", env: "0", set: true},
		{name: "negative", env: "-600", set: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.set {
				t.Setenv("LLMSAFESPACES_PERMISSION_ASK_DENY_BOUND", tc.env)
			}
			h := newBoundHarness(t, func(string) bool { return true }, 0)

			h.a.IngestForTest(askPermission("ses_worker", "per_dflt"))
			h.store.register("ses_worker", &abiv1.InputRequest{Id: "per_dflt", Kind: abiv1.InputKind_INPUT_KIND_PERMISSION})
			time.Sleep(60 * time.Millisecond) // far inside the 10m default

			stats := h.a.Reconcile(context.Background())
			require.Equal(t, 0, stats.PermissionAskDenied, "the default bound owns the window: no deny")
			require.Empty(t, h.actor.answersOf(), "no deny forward under a degenerate knob")
			require.Equal(t, []string{"per_dflt"}, pendingIDsOf(t, h.a, "ses_worker"), "the ask survives inside the default bound")
		})
	}
}

// PIN 2191-C (explicit injection wins — the #2127 pins' seam unchanged):
// an explicit Config.PermissionAskBound beats the env knob. The existing
// deny-bound pins inject their bounds directly; that seam must keep
// winning verbatim, in both directions (a huge env bound must not delay
// an injected 40ms deny).
func TestPin_2191_ExplicitConfigWinsOverEnv(t *testing.T) {
	t.Setenv("LLMSAFESPACES_PERMISSION_ASK_DENY_BOUND", "3600")
	h := newBoundHarness(t, func(string) bool { return true }, 40*time.Millisecond)

	h.a.IngestForTest(askPermission("ses_worker", "per_inject"))
	h.store.register("ses_worker", &abiv1.InputRequest{Id: "per_inject", Kind: abiv1.InputKind_INPUT_KIND_PERMISSION})
	time.Sleep(60 * time.Millisecond) // past the injected 40ms, far inside the env's 3600s

	stats := h.a.Reconcile(context.Background())
	require.Equal(t, 1, stats.PermissionAskDenied, "the injected bound won over the env knob")
	answers := h.actor.answersOf()
	require.Len(t, answers, 1)
	require.Contains(t, answers[0].GetMessage(), "40ms", "the deny feedback names the injected bound")
}
