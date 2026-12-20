// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package compaction

import (
	"context"
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/pkg/agent"
	"github.com/lenaxia/llmsafespaces/tests/harness/localspawn"
)

// harness_test.go — the B5 completing suite's ENTRY (contract §6):
// TestHarnessCompactionCompletion, ONE implementation over BOTH
// harnesses by the handle. The real-LLM legs run on a credentialed pod
// (make harness-behavior-tier2/tier3): absent credentials, a harness
// mismatch, or an unusable seam endpoint produce a LOUD typed skip
// naming what is missing (§5 rule 5 — a SKIP is never a pass). The
// suite's driver logic, completion accounting, coherence checker, and
// event assertions are unit-tested WITHOUT credentials in suite_test.go
// (the scripted harness) — CI's `go test -short` lane exercises them.
func TestHarnessCompactionCompletion(t *testing.T) {
	if testing.Short() {
		t.Skip("the real-LLM legs do not run under -short — the scripted lane (suite_test.go) owns the mocked per-PR tier; the legs run under make harness-behavior-tier2/tier3")
	}
	// The lane mode (the LOCAL-SPAWN contract, tests/harness/localspawn):
	// HARNESS_COMPACTION_SPAWN ∈ {local, pod}; unset resolves LOCAL when
	// the pod seam URL is absent (the tier-2 nightly's pod-less default)
	// and POD when it is set (the explicit production-topology lane).
	// The POD mode below is byte-identical to the pre-local-spawn legs.
	mode, merr := localspawn.ResolveMode("HARNESS_COMPACTION", "HARNESS_COMPACTION_SEAM_URL")
	if merr != nil {
		t.Fatal(merr)
	}
	var spawn *localspawn.Server
	getenv := os.Getenv
	if mode == localspawn.ModeLocal {
		// The credential gate BEFORE the spawn (typed, loud): the local
		// mode writes the spawned harness's provider config from the
		// credential pattern — absent credentials skip the real legs,
		// never spawn a model-blind harness (governance rule 5). The
		// per-leg skip below still fires its own shape on a
		// credentialed-but-mismatched pod.
		if missing := localspawn.MissingCredentials(); len(missing) > 0 {
			t.Skipf("B5 HarnessCompactionCompletion — SKIP (the LOCAL-SPAWN mode is the resolved lane and the credential pattern is absent): missing %s — the local mode spawns the harness and writes its provider config from the local/test.sh pattern; a SKIP is never a pass (§5 rule 5)", strings.Join(missing, ", "))
		}
		spawn = localspawn.OpenCode(t)
		// The spawn's endpoints ride the SAME gates (the creds, the
		// harness mismatch) through a wrapper getenv — the pod-mode
		// skip decision is unchanged in shape; only the endpoint
		// values differ.
		getenv = func(k string) string {
			switch k {
			case envSeamURL:
				return spawn.BaseURL
			case envSeamPassword:
				return spawn.Password
			}
			return os.Getenv(k)
		}
	}
	for _, h := range declaredHandles() {
		h := h
		t.Run(string(h.ID), func(t *testing.T) {
			require.NoError(t, h.validate(), "the handle must carry a registry harness id + a registry compaction.scheduling witness")

			if spawn != nil && h.ID != agent.AgentTypeOpenCode {
				t.Skipf("B5 HarnessCompactionCompletion [%s] — SKIP (the LOCAL-SPAWN mode is active): the local mode boots the opencode harness only; the pi arm's seam surface is the supervise-pi bridge (the platform process, not the bare pi child) — pod mode on a pi pod serves it (a SKIP is never a pass: the pi leg runs under make harness-behavior-tier2/tier3 on a pi pod)", h.ID)
			}
			if skip := realLegSkip(h, getenv); skip != nil {
				t.Skipf("B5 HarnessCompactionCompletion [%s] — SKIP: %s (a SKIP is never a pass: the leg runs under make harness-behavior-tier2/tier3 on a credentialed pod)", h.ID, skip.Reason)
			}
			env, err := realLegEnvFrom(getenv)
			require.NoError(t, err, "the seam endpoint resolved during the skip decision — it cannot fail here")

			d, err := h.NewDriver(context.Background(), env)
			require.NoError(t, err, "the real driver construction must not dial")

			rep := runCompactionCompletion(context.Background(), d, realSuiteConfig())
			// The reds land FIRST (realLegEntryRefusal withholds the
			// typed-refusal skip while any red stands): a Skipf issued
			// before the red loop would swallow the non-completion reds
			// a refusal run deliberately keeps (the 2026-12-20 review
			// round 1 — the co-occurrence is REPORTED, never
			// green-skipped).
			reds, refusalSkip := realLegEntryRefusal(rep)
			for _, f := range reds {
				t.Errorf("B5 [%s/%s] %s: %s", h.ID, rep.Witness, f.Arm, f.Detail)
			}
			if len(reds) > 0 {
				t.Logf("B5 [%s] diagnostic dump (refusal verdict %q):\n%s", h.ID, rep.Refusal, rep.Dump())
			}
			if refusalSkip {
				t.Skipf("B5 HarnessCompactionCompletion [%s] — SKIP (typed, the harness's own compact-floor refusal): %q — no compaction started, so the completion arms are unassertable on this pod's model window (the run's other arms held — zero reds landed, enforced by the entry's red-first decision, not asserted here); a SKIP is never a pass (§5 rule 5)\n%s",
					h.ID, rep.Refusal, rep.Dump())
			}
		})
	}
}
