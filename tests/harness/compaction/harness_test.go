// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package compaction

import (
	"context"
	"os"
	"testing"

	"github.com/stretchr/testify/require"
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
	for _, h := range declaredHandles() {
		h := h
		t.Run(string(h.ID), func(t *testing.T) {
			require.NoError(t, h.validate(), "the handle must carry a registry harness id + a registry compaction.scheduling witness")

			if skip := realLegSkip(h, os.Getenv); skip != nil {
				t.Skipf("B5 HarnessCompactionCompletion [%s] — SKIP: %s (a SKIP is never a pass: the leg runs under make harness-behavior-tier2/tier3 on a credentialed pod)", h.ID, skip.Reason)
			}
			env, err := realLegEnvFrom(os.Getenv)
			require.NoError(t, err, "the seam endpoint resolved during the skip decision — it cannot fail here")

			d, err := h.NewDriver(context.Background(), env)
			require.NoError(t, err, "the real driver construction must not dial")

			rep := runCompactionCompletion(context.Background(), d, realSuiteConfig())
			red := rep.Red()
			for _, f := range red {
				t.Errorf("B5 [%s/%s] %s: %s", h.ID, rep.Witness, f.Arm, f.Detail)
			}
			if len(red) > 0 {
				t.Logf("B5 [%s] diagnostic dump:\n%s", h.ID, rep.Dump())
			}
		})
	}
}
