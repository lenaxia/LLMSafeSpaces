// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package board

import "testing"

// 2026-12-27 aacdc929: a provider POLICY refusal is permanent for the
// request — the board must never classify it retryable (no cooldown
// re-attempt of the same refused request); it escalates.
func TestClassifyGenerationCause_PolicyRefusalIsNeverRetried(t *testing.T) {
	for _, verbatim := range []string{
		"validationException: cyber_policy: This request has been flagged for potentially high-risk cyber activity",
		"429 Too Many Requests: content_filter triggered; retry after 30 seconds",
	} {
		class, policy, _ := ClassifyGenerationCause(verbatim)
		if class == GenerationCauseRetryable || policy == GenerationPolicyCooldown {
			t.Errorf("%q classified %s/%s — a policy refusal must never be retried", verbatim, class, policy)
		}
	}
}
