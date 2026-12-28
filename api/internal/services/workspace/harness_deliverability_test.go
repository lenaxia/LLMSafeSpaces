// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package workspace

// harness_deliverability_test.go — tsk-crimson-tanker-endures: the API
// never offers a harness the controller cannot deliver, names it with
// the reason in the catalog, and refuses create / PUT /harness /
// first-session bind with it as a typed 422 harness_not_deliverable
// BEFORE any CRD write (an unexpected workspace-client mock call fails
// these tests).

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/pkg/types"
)

// singleContainer is a controller on the single-container topology with
// every overlay image configured: pi is undeliverable.
var singleContainer = types.HarnessDeliveryConfig{
	Reported: true, AgentdSidecar: false, OverlayImages: []string{"opencode", "pi"},
}

// sidecarTopology is the sidecar topology with every overlay image.
var sidecarTopology = types.HarnessDeliveryConfig{
	Reported: true, AgentdSidecar: true, OverlayImages: []string{"opencode", "pi"},
}

func withDelivery(f *ensureFixture, d types.HarnessDeliveryConfig) *ensureFixture {
	f.svc.config.HarnessDelivery = d
	return f
}

const piSidecarReason = `requires the agentd sidecar topology`

func catalogEntry(t *testing.T, cat types.HarnessCatalog, id string) types.HarnessCatalogEntry {
	t.Helper()
	for _, h := range cat.Harnesses {
		if h.ID == id {
			return h
		}
	}
	t.Fatalf("catalog has no %q entry: %+v", id, cat)
	return types.HarnessCatalogEntry{}
}

func TestHarnessCatalog_WithholdsUndeliverableWithReason(t *testing.T) {
	ctx := context.Background()

	t.Run("single-container: pi listed but withheld, with the reason", func(t *testing.T) {
		f := withDelivery(newHarnessFixture(t, true), singleContainer)
		assert.Equal(t, []string{"opencode"}, f.svc.EnabledHarnesses(ctx), "pi is never offered")
		cat := f.svc.HarnessCatalog(ctx)
		assert.Equal(t, []string{"opencode"}, cat.Enabled)
		pi := catalogEntry(t, cat, "pi")
		assert.False(t, pi.Enabled)
		assert.False(t, pi.Buildable)
		assert.True(t, pi.Withheld, "harness.enabled lists pi, so the omission is flagged")
		assert.Contains(t, pi.UnbuildableReason, piSidecarReason)
		oc := catalogEntry(t, cat, "opencode")
		assert.True(t, oc.Enabled)
		assert.True(t, oc.Buildable)
		assert.False(t, oc.Withheld)
	})

	t.Run("single-container, pi not listed: undeliverable but not withheld", func(t *testing.T) {
		f := withDelivery(newHarnessFixture(t, false), singleContainer)
		pi := catalogEntry(t, f.svc.HarnessCatalog(ctx), "pi")
		assert.False(t, pi.Buildable)
		assert.False(t, pi.Withheld)
		assert.Contains(t, pi.UnbuildableReason, piSidecarReason)
	})

	t.Run("pi overlay image missing: withheld naming --pi-image", func(t *testing.T) {
		f := withDelivery(newHarnessFixture(t, true), types.HarnessDeliveryConfig{
			Reported: true, AgentdSidecar: true, OverlayImages: []string{"opencode"},
		})
		assert.Equal(t, []string{"opencode"}, f.svc.EnabledHarnesses(ctx))
		pi := catalogEntry(t, f.svc.HarnessCatalog(ctx), "pi")
		assert.True(t, pi.Withheld)
		assert.Contains(t, pi.UnbuildableReason, "--pi-image")
	})

	t.Run("sidecar: pi offered and buildable", func(t *testing.T) {
		f := withDelivery(newHarnessFixture(t, true), sidecarTopology)
		assert.Equal(t, []string{"opencode", "pi"}, f.svc.EnabledHarnesses(ctx))
		pi := catalogEntry(t, f.svc.HarnessCatalog(ctx), "pi")
		assert.True(t, pi.Enabled)
		assert.True(t, pi.Buildable)
		assert.False(t, pi.Withheld)
		assert.Empty(t, pi.UnbuildableReason)
	})

	t.Run("topology not reported: fail-open (pi offered)", func(t *testing.T) {
		f := newHarnessFixture(t, true)
		assert.Equal(t, []string{"opencode", "pi"}, f.svc.EnabledHarnesses(ctx))
		assert.True(t, catalogEntry(t, f.svc.HarnessCatalog(ctx), "pi").Buildable)
	})
}

func assertNotDeliverable(t *testing.T, err error) {
	t.Helper()
	apiErr := harnessAPIError(t, err)
	assert.Equal(t, 422, apiErr.StatusCode())
	assert.Equal(t, "harness_not_deliverable", apiErr.Code)
	assert.Contains(t, apiErr.Message, piSidecarReason, "the message names the controller prerequisite")
	assert.Equal(t, "pi", apiErr.Details["harness"])
	assert.Contains(t, apiErr.Details["reason"], piSidecarReason)
}

func TestCreateWorkspace_UndeliverableHarness_Refused422(t *testing.T) {
	// pi IS listed in harness.enabled: the refusal is the deliverability
	// check, not the enabled check ("not enabled" would hide the reason).
	f := withDelivery(newHarnessFixture(t, true), singleContainer)
	_, err := f.svc.CreateWorkspace(context.Background(), "user-1", types.CreateWorkspaceRequest{
		Name: "ws", Runtime: "python:3.11", StorageSize: "5Gi", Harness: "pi",
	})
	assertNotDeliverable(t, err)
	// The workspace-client mock has no Create expectation: reaching the
	// CRD write fails the test.
}

func TestBindWorkspaceHarness_UndeliverableHarness_Refused422(t *testing.T) {
	f := withDelivery(newHarnessFixture(t, true), singleContainer)
	f.ws.On("Get", mock.Anything, "ws-1", mock.Anything).Return(bornUnboundCRD(), nil).Once()
	_, err := f.svc.BindWorkspaceHarness(context.Background(), "user-1", "ws-1", "pi")
	assertNotDeliverable(t, err)
	// No Update expectation: spec.harness is never written.
}

func TestResolveSessionHarness_UndeliverableFirstSessionBind_Refused422(t *testing.T) {
	f := withDelivery(newHarnessFixture(t, true), singleContainer)
	_, err := f.svc.resolveSessionHarness(context.Background(), bornUnboundCRD(), "ws-1", "pi")
	assertNotDeliverable(t, err)
}

func TestUndeliverableHarness_OpencodeNeverWithheld(t *testing.T) {
	// opencode's pin is boot-mandatory; even a misreported block never
	// withdraws the platform default harness.
	f := withDelivery(newHarnessFixture(t, false), types.HarnessDeliveryConfig{Reported: true})
	assert.Equal(t, []string{"opencode"}, f.svc.EnabledHarnesses(context.Background()))
	require.NoError(t, f.svc.validateHarnessForBind(context.Background(), "opencode"))
}
