// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package workspace

import (
	"context"
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/pkg/agent"
	"github.com/lenaxia/llmsafespaces/pkg/settings"
)

// harness_registry_walkthrough_test.go — the #2222 acceptance
// walkthrough, at the enabled-set layer: the picker's offer list is
// REGISTRY-driven (pkg/agent/harness_registry.go) — the former
// EnabledHarnesses hardcoded pi (harness_binding.go:56, the audit's
// third-harness edit site), so a third harness needed this file
// edited. It does not anymore: the offer derives from the registry
// each call, so the third harness's registry entry + settings listing
// is the whole enablement step.
//
// The registry cannot be extended from this package (it is private to
// pkg/agent by design); the registry-entry half of the walkthrough is
// pinned in pkg/agent/harness_registry_walkthrough_test.go, and the
// agentd fail-closed half in
// cmd/workspace-agentd/harness_failclosed_test.go.
//
// Pin-strength limitation (review r1, stated plainly): with the
// registry at its current {opencode, pi} vocabulary, the order/dedup
// subtests below would ALSO pass under the old pi hardcode — this
// suite alone cannot detect a regression back to it. The honest
// regression detector is the "outside the registry" subtest (the
// hardcode would not ignore a settings-listed value the registry
// does not know... the hardcode ignored everything but pi, so it
// passes that too — the limitation stands: hardcode-regression
// detection needs a THIRD registry member, which only the pkg/agent
// walkthrough can add). The compile-time derivation (v1 constants
// from agent.AgentType) and this suite together bracket the
// registry-driven behavior to the extent a two-member vocabulary
// allows.

func TestEnabledHarnesses_RegistryDrivenOffer(t *testing.T) {
	t.Run("a value outside the registry is ignored even when settings list it", func(t *testing.T) {
		// The BEFORE state of the walkthrough: "gustav" has no registry
		// entry, so enabling it changes nothing — the registry is the
		// gate, not the settings list (the pre-#2222 hardcode inverted
		// this: only "pi" could ever join).
		f := newHarnessFixture(t, false)
		isvc := settings.NewInstanceService(stubSettingsStore{}, nil)
		isvc.SetHelmOverrides(map[string]any{
			settings.KeyHarnessEnabled.Name(): []string{"opencode", "gustav"},
		})
		f.svc.SetInstanceSettings(isvc)
		assert.Equal(t, []string{"opencode"}, f.svc.EnabledHarnesses(context.Background()),
			"a settings-listed value with no registry entry is not a harness the platform knows")
	})

	t.Run("the offer follows the registry order and deduplicates", func(t *testing.T) {
		f := newHarnessFixture(t, false)
		isvc := settings.NewInstanceService(stubSettingsStore{}, nil)
		isvc.SetHelmOverrides(map[string]any{
			// pi listed twice and out of order — the registry drives
			// both (canonical order, no duplicates).
			settings.KeyHarnessEnabled.Name(): []string{"pi", "opencode", "pi"},
		})
		f.svc.SetInstanceSettings(isvc)
		assert.Equal(t, agent.HarnessTypeNames(), f.svc.EnabledHarnesses(context.Background()),
			"the offer IS the registry's order once every registry harness is listed")
	})

	t.Run("validateHarnessForBind names the registry vocabulary", func(t *testing.T) {
		// The 422's "known:" text renders from the registry — a third
		// harness needs no error-message edit here (the audit's
		// harness_binding.go:104 site).
		f := newHarnessFixture(t, true)
		err := f.svc.validateHarnessForBind(context.Background(), "gustav")
		require.Error(t, err)
		assert.Contains(t, err.Error(), fmt.Sprintf("known: %s", "opencode, pi"))
	})
}
