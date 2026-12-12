// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package types

// Ledger item 7b regression: RunErrorCodeTimedOut ("timed_out") and
// RunErrorCodeOutputOversize ("output_oversize") had NO emitting path —
// no run-level failure site ever minted them (node timeouts surface as
// node_failed with agentd's per-node script_timeout/http_timeout codes
// in the detail; script outputs are uncapped by design, verified live
// with a 3MB output). The dead constants were REMOVED from the
// vocabulary rather than implemented: imposing an output cap or a
// run-level timeout classification is a behavior change beyond an
// error-message sweep's blast radius. Born-red on the pre-sweep code,
// where both were enumerated valid.

import "testing"

func TestRunErrorCode_Ledger7b_DeadCodesRemoved(t *testing.T) {
	for _, c := range []string{"timed_out", "output_oversize"} {
		if ValidRunErrorCode(c) {
			t.Errorf("%q was removed from the run error-code vocabulary (no emitting path — ledger 7b rationale); it must be invalid", c)
		}
	}
}
