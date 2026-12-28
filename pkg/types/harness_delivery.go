// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package types

import "fmt"

// HarnessDeliveryConfig is the API's view of which harnesses the
// platform's controller can deliver (tsk-crimson-tanker-endures: pi was
// offered through harness.enabled while the controller ran the
// single-container topology, so every pi workspace was refused at pod
// build).
//
// Channel: the SAME Helm values the controller's own args come from
// (controller.agentdSidecar.enabled → --agentd-sidecar-enabled,
// controller.{opencode,pi}Delivery.image → --{opencode,pi}-image) are
// rendered into the API ConfigMap under workspace.harnessDelivery, the
// existing helm-values → API-config path the explicit workspace limits
// use (webhooks.maxWorkspace* → workspace.max*). No new runtime channel.
//
// Reported=false is the zero value only (a programmatically built
// service, e.g. a unit test): every known harness counts as deliverable.
// A LOADED API config always reports: a config file without the block
// gets the controller's flag defaults (images present, sidecar off — pi
// withheld), see api/internal/config Load.
type HarnessDeliveryConfig struct {
	Reported bool `mapstructure:"reported" json:"reported"`
	// AgentdSidecar mirrors controller.agentdSidecar.enabled.
	AgentdSidecar bool `mapstructure:"agentdSidecar" json:"agentdSidecar"`
	// OverlayImages lists the harnesses whose overlay delivery image is
	// configured on the controller.
	OverlayImages []string `mapstructure:"overlayImages" json:"overlayImages"`
}

// HarnessUndeliverableReason is the ONE pure deliverability rule, shared
// by the API (offer, catalog, create/bind refusal) and pinned against
// the controller's pod-build refusal (validateWorkspaceHarness) by
// controller/internal/workspace/harness_delivery_parity_test.go, so the
// offer and the refusal cannot drift. It returns "" when harness h is
// deliverable, else the controller's own refusal text.
func HarnessUndeliverableReason(h string, imageConfigured, agentdSidecar bool) string {
	if !imageConfigured {
		return fmt.Sprintf("workspace harness %q requires its overlay delivery (--%s-image) configured on this controller", h, h)
	}
	if h == "pi" && !agentdSidecar {
		return fmt.Sprintf("workspace harness %q requires the agentd sidecar topology (supervise-pi is a PID-1 supervisor; set helm agentdSidecar.enabled on this controller)", h)
	}
	return ""
}

// UndeliverableReason applies HarnessUndeliverableReason to this
// configuration; "" when h is deliverable or the topology is not
// reported (fail-open).
func (c HarnessDeliveryConfig) UndeliverableReason(h string) string {
	if !c.Reported {
		return ""
	}
	image := false
	for _, i := range c.OverlayImages {
		if i == h {
			image = true
			break
		}
	}
	return HarnessUndeliverableReason(h, image, c.AgentdSidecar)
}
