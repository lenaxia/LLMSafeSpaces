// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package workspace

// harness_delivery_parity_test.go — tsk-crimson-tanker-endures: the API
// decides what to OFFER with types.HarnessUndeliverableReason over the
// Helm-rendered workspace.harnessDelivery block; the controller REFUSES
// at pod build with validateWorkspaceHarness. This test pins the two to
// the same verdict and the same words for every harness × topology ×
// image-configured combination, so the offer and the refusal cannot
// drift (the 'offered but unbuildable' failure).

import (
	"testing"

	"github.com/stretchr/testify/require"

	v1 "github.com/lenaxia/llmsafespaces/pkg/apis/llmsafespaces/v1"
	"github.com/lenaxia/llmsafespaces/pkg/types"
)

func TestHarnessDeliverability_APIRuleMatchesPodBuildRefusal(t *testing.T) {
	for _, h := range []v1.HarnessType{v1.HarnessOpencode, v1.HarnessPi} {
		for _, sidecar := range []bool{false, true} {
			for _, image := range []bool{false, true} {
				r := reconcilerWithAllOverlays(t, sidecar)
				if !image {
					switch h {
					case v1.HarnessPi:
						r.PiImage = ""
					default:
						r.OpencodeImage = ""
					}
				}
				ws := newWorkspaceForSecurity(t)
				ws.Spec.Harness = h

				var cfg types.HarnessDeliveryConfig
				cfg.Reported = true
				cfg.AgentdSidecar = sidecar
				if image {
					cfg.OverlayImages = []string{string(h)}
				}

				podErr := r.validateWorkspaceHarness(ws)
				reason := cfg.UndeliverableReason(string(h))
				if podErr == nil {
					require.Empty(t, reason, "h=%s sidecar=%v image=%v: the controller builds it, so the API must offer it", h, sidecar, image)
					continue
				}
				require.Equal(t, podErr.Error(), reason, "h=%s sidecar=%v image=%v: the API must refuse it with the controller's words", h, sidecar, image)
			}
		}
	}
}
