// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package workspace

import (
	"context"
	"fmt"
	"testing"

	"github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/pkg/agent"
	"github.com/lenaxia/llmsafespaces/pkg/settings"
)

// harness_catalog_test.go — tsk-torrid-sapling-kicks: the harness
// catalog (every registry harness + enabled/locked flags) and the
// OBSERVABLE read-failure fallback. Before this, a settings read
// failure served opencode-only with one log line: a deployed pi was
// hidden from every picker and nothing an admin looks at said so.

func TestHarnessCatalog_ListsEveryRegistryHarness(t *testing.T) {
	f := newHarnessFixture(t, false)
	cat := f.svc.HarnessCatalog(context.Background())

	require.Len(t, cat.Harnesses, len(agent.KnownHarnesses()), "every registry harness is listed, enabled or not")
	for i, spec := range agent.KnownHarnesses() {
		assert.Equal(t, string(spec.Type), cat.Harnesses[i].ID, "registry order")
		assert.Equal(t, spec.Description, cat.Harnesses[i].Description)
	}
	assert.Equal(t, []string{"opencode"}, cat.Enabled)
	assert.False(t, cat.Fallback)
	assert.Empty(t, cat.FallbackReason)

	byID := map[string]bool{}
	for _, h := range cat.Harnesses {
		byID[h.ID+":enabled"] = h.Enabled
		byID[h.ID+":locked"] = h.Locked
	}
	assert.True(t, byID["opencode:enabled"])
	assert.True(t, byID["opencode:locked"], "opencode is the locked, always-on harness")
	assert.False(t, byID["pi:enabled"])
	assert.False(t, byID["pi:locked"])
}

func TestHarnessCatalog_PiEnabled(t *testing.T) {
	f := newHarnessFixture(t, true)
	cat := f.svc.HarnessCatalog(context.Background())
	assert.Equal(t, []string{"opencode", "pi"}, cat.Enabled)
	for _, h := range cat.Harnesses {
		assert.True(t, h.Enabled, "%s should be enabled", h.ID)
	}
	assert.Equal(t, cat.Enabled, f.svc.EnabledHarnesses(context.Background()),
		"the catalog and the picker offer are one computation")
}

func TestHarnessCatalog_ReadFailureIsObservable(t *testing.T) {
	f := newHarnessFixture(t, false)
	isvc := settings.NewInstanceService(stubSettingsStore{err: fmt.Errorf("db down")}, nil)
	f.svc.SetInstanceSettings(isvc)

	before := testutil.ToFloat64(harnessEnabledReadFallbackTotal)
	cat := f.svc.HarnessCatalog(context.Background())
	assert.Equal(t, []string{"opencode"}, cat.Enabled, "the degrade itself is unchanged: opencode-only, never an error")
	assert.True(t, cat.Fallback, "the fallback is flagged on the catalog")
	assert.Contains(t, cat.FallbackReason, "db down", "the reason names the read failure")
	assert.Equal(t, before+1, testutil.ToFloat64(harnessEnabledReadFallbackTotal),
		"the fallback ticks the counter the alert rides")

	// The picker-offer path counts too (it is the same read).
	_ = f.svc.EnabledHarnesses(context.Background())
	assert.Equal(t, before+2, testutil.ToFloat64(harnessEnabledReadFallbackTotal))
}

func TestHarnessCatalog_HealthyReadDoesNotCount(t *testing.T) {
	f := newHarnessFixture(t, true)
	before := testutil.ToFloat64(harnessEnabledReadFallbackTotal)
	_ = f.svc.HarnessCatalog(context.Background())
	_ = f.svc.EnabledHarnesses(context.Background())
	assert.Equal(t, before, testutil.ToFloat64(harnessEnabledReadFallbackTotal))
}
