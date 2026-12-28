// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package workspace

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/api/internal/config"
	"github.com/lenaxia/llmsafespaces/pkg/settings"
	"github.com/lenaxia/llmsafespaces/pkg/types"
)

// harness_deliverable_test.go — tsk-crimson-tanker-endures: the API
// offers only harnesses THIS deployment's controller can deliver. The
// failure it retires is "offered but unbuildable": pi was in
// harness.enabled on a single-container controller, the user picked
// it, and the controller refused the pod build
// (controller/internal/workspace/harness_delivery.go
// validateWorkspaceHarness). The deliverable set rides the chart's
// harnessDelivery facts (config.HarnessDeliveryConfig).

const noSidecarReason = "pi requires the agentd sidecar topology, which this controller does not run (helm controller.agentdSidecar.enabled=false)"

// deliverableFixture: pi ENABLED in the setting, with the controller
// topology given by hd.
func deliverableFixture(t *testing.T, hd config.HarnessDeliveryConfig) *ensureFixture {
	t.Helper()
	f := newHarnessFixture(t, true)
	f.svc.config.UndeliverableHarnesses = hd.Undeliverable()
	return f
}

var (
	sidecarTopology      = config.HarnessDeliveryConfig{OpencodeImage: true, PiImage: true, AgentdSidecar: true}
	singleContainer      = config.HarnessDeliveryConfig{OpencodeImage: true, PiImage: true, AgentdSidecar: false}
	sidecarNoPiImage     = config.HarnessDeliveryConfig{OpencodeImage: true, PiImage: false, AgentdSidecar: true}
	sidecarNoOpencodeImg = config.HarnessDeliveryConfig{OpencodeImage: false, PiImage: true, AgentdSidecar: true}
)

func TestHarnessDeliveryConfig_Undeliverable(t *testing.T) {
	assert.Empty(t, sidecarTopology.Undeliverable(), "sidecar + both images delivers everything")
	assert.Equal(t, map[string]string{"pi": noSidecarReason}, singleContainer.Undeliverable())
	assert.Contains(t, sidecarNoPiImage.Undeliverable()["pi"], "controller.piDelivery.image")
	assert.Contains(t, sidecarNoOpencodeImg.Undeliverable()["opencode"], "controller.opencodeDelivery.image")
	assert.NotContains(t, sidecarNoOpencodeImg.Undeliverable(), "pi")
}

func TestEnabledHarnesses_DropsUndeliverable(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name string
		hd   config.HarnessDeliveryConfig
		want []string
	}{
		{"sidecar offers pi", sidecarTopology, []string{"opencode", "pi"}},
		{"single-container withholds pi", singleContainer, []string{"opencode"}},
		{"no pi overlay image withholds pi", sidecarNoPiImage, []string{"opencode"}},
		{"no opencode overlay image withholds opencode", sidecarNoOpencodeImg, []string{"pi"}},
	} {
		f := deliverableFixture(t, tc.hd)
		assert.Equal(t, tc.want, f.svc.EnabledHarnesses(ctx), tc.name)
	}
}

// The catalog never offers what cannot be built, AND says why — the
// admin-visible note (HarnessesControl, the picker, harness_list).
func TestHarnessCatalog_UndeliverableIsListedWithReason(t *testing.T) {
	f := deliverableFixture(t, singleContainer)
	cat := f.svc.HarnessCatalog(context.Background())

	assert.Equal(t, []string{"opencode"}, cat.Enabled, "the offer excludes the undeliverable pi")
	byID := map[string]types.HarnessCatalogEntry{}
	for _, e := range cat.Harnesses {
		byID[e.ID] = e
	}
	pi := byID["pi"]
	assert.True(t, pi.Enabled, "pi stays enabled in the setting (the operator's choice is not rewritten)")
	assert.False(t, pi.Deliverable)
	assert.Equal(t, noSidecarReason, pi.UnavailableReason)
	oc := byID["opencode"]
	assert.True(t, oc.Deliverable)
	assert.Empty(t, oc.UnavailableReason)

	f = deliverableFixture(t, sidecarTopology)
	cat = f.svc.HarnessCatalog(context.Background())
	assert.Equal(t, []string{"opencode", "pi"}, cat.Enabled)
	for _, e := range cat.Harnesses {
		assert.True(t, e.Deliverable, e.ID)
	}
}

// API create with an undeliverable harness is refused AT CREATE with
// the typed 422 naming the reason — before any CRD write (the CRD
// mock carries no Create expectation: reaching it fails the test).
func TestCreateWorkspace_UndeliverableHarnessRefusedTyped(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name, reasonIn string
		hd             config.HarnessDeliveryConfig
	}{
		{"pi on a single-container controller", "agentd sidecar topology", singleContainer},
		{"pi with no overlay image", "controller.piDelivery.image", sidecarNoPiImage},
	} {
		f := deliverableFixture(t, tc.hd)
		_, err := f.svc.CreateWorkspace(ctx, "user-1", types.CreateWorkspaceRequest{
			Name: "ws", Runtime: "python:3.11", StorageSize: "5Gi", Harness: "pi",
		})
		apiErr := harnessAPIError(t, err)
		assert.Equal(t, 422, apiErr.StatusCode(), tc.name)
		assert.Equal(t, "harness_not_deliverable", apiErr.Code, tc.name)
		assert.Contains(t, apiErr.Message, tc.reasonIn, tc.name)
		assert.Equal(t, "pi", apiErr.Details["harness"], tc.name)
		assert.Contains(t, apiErr.Details["reason"], tc.reasonIn, tc.name)
		assert.Equal(t, []string{"opencode"}, apiErr.Details["harnessOptions"], tc.name)
	}
}

// The other two bind entrances share the gate: PUT /harness and the
// first-session bind on a born-unbound workspace.
func TestBind_UndeliverableHarnessRefusedTyped(t *testing.T) {
	ctx := context.Background()

	f := deliverableFixture(t, singleContainer)
	f.ws.On("Get", mock.Anything, "ws-1", mock.Anything).Return(bornUnboundCRD(), nil).Once()
	_, err := f.svc.BindWorkspaceHarness(ctx, "user-1", "ws-1", "pi")
	apiErr := harnessAPIError(t, err)
	assert.Equal(t, 422, apiErr.StatusCode())
	assert.Equal(t, "harness_not_deliverable", apiErr.Code)

	f = deliverableFixture(t, singleContainer)
	_, err = f.svc.resolveSessionHarness(ctx, bornUnboundCRD(), "ws-1", "pi")
	apiErr = harnessAPIError(t, err)
	assert.Equal(t, "harness_not_deliverable", apiErr.Code)
}

// Undeliverability wins over "not enabled" so the refusal names the
// infrastructure cause; a deliverable-but-disabled harness keeps the
// old not-enabled 422.
func TestValidateHarnessForBind_ReasonOrdering(t *testing.T) {
	ctx := context.Background()
	f := newHarnessFixture(t, false) // pi withdrawn
	f.svc.config.UndeliverableHarnesses = singleContainer.Undeliverable()
	apiErr := harnessAPIError(t, f.svc.validateHarnessForBind(ctx, "pi"))
	assert.Equal(t, "harness_not_deliverable", apiErr.Code)

	f = newHarnessFixture(t, false)
	f.svc.config.UndeliverableHarnesses = sidecarTopology.Undeliverable()
	apiErr = harnessAPIError(t, f.svc.validateHarnessForBind(ctx, "pi"))
	assert.Equal(t, "validation_error", apiErr.Code)
	assert.Contains(t, apiErr.Message, "not enabled")

	f = deliverableFixture(t, sidecarTopology)
	require.NoError(t, f.svc.validateHarnessForBind(ctx, "pi"))
}

// The default end to end at the service: nothing stored + the sidecar
// topology = pi offered with no operator action (the owner directive).
func TestEnabledHarnesses_DefaultOffersPiOnSidecar(t *testing.T) {
	f := deliverableFixture(t, sidecarTopology)
	f.svc.SetInstanceSettings(settings.NewInstanceService(stubSettingsStore{}, nil))
	assert.Equal(t, []string{"opencode", "pi"}, f.svc.EnabledHarnesses(context.Background()))
}

// The withheld harness rides the workspace reads with its reason (the
// picker's note), and is absent when everything enabled is offered.
func TestUnavailableHarnesses_CarriesReason(t *testing.T) {
	ctx := context.Background()
	f := deliverableFixture(t, singleContainer)
	assert.Equal(t, []types.HarnessUnavailable{{ID: "pi", Reason: noSidecarReason}}, f.svc.UnavailableHarnesses(ctx))

	f = deliverableFixture(t, sidecarTopology)
	assert.Empty(t, f.svc.UnavailableHarnesses(ctx))

	// A withdrawn (not enabled) pi is not "unavailable" — it is simply
	// not offered by the operator's choice.
	f = newHarnessFixture(t, false)
	f.svc.config.UndeliverableHarnesses = singleContainer.Undeliverable()
	assert.Empty(t, f.svc.UnavailableHarnesses(ctx))
}
