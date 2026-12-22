// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package chart_test

// Pins the Tunnels (tunnels.lab.aws.dev) AWS-mode sidecar: a dedicated
// frontend ServiceAccount (so IRSA has something to annotate — the
// frontend previously ran under the namespace's implicit `default` SA,
// unlike every other component) and an opt-in sidecar container that
// opens a Midway-gated tunnel to localhost:8080, the frontend's own
// listen port in the same Pod network namespace. Off by default: the
// sidecar must never render unless frontend.tunnelsSidecar.enabled is
// explicitly set, and the dedicated SA must exist either way once
// frontend.enabled is true, so a later opt-in never needs a Pod restart
// racing an SA creation.

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestFrontend_HasDedicatedServiceAccount_SidecarDisabledByDefault(t *testing.T) {
	docs := helmTemplate(t, `
frontend:
  enabled: true
`)

	sa := findByKindAndSuffix(t, docs, "ServiceAccount", "-frontend")
	require.NotNil(t, sa, "frontend must get its own dedicated ServiceAccount, not the namespace default")

	dep := findByKindAndSuffix(t, docs, "Deployment", "-frontend")
	require.NotNil(t, dep)

	spec, _ := dep["spec"].(map[string]any)
	require.NotNil(t, spec)
	tmpl, _ := spec["template"].(map[string]any)
	require.NotNil(t, tmpl)
	podSpec, _ := tmpl["spec"].(map[string]any)
	require.NotNil(t, podSpec)

	saName, _ := podSpec["serviceAccountName"].(string)
	expectedName, _ := sa["metadata"].(map[string]any)["name"].(string)
	assert.Equal(t, expectedName, saName, "the frontend Deployment's pod must reference its own dedicated SA by name")

	containers, _ := podSpec["containers"].([]any)
	for _, c := range containers {
		cm, _ := c.(map[string]any)
		name, _ := cm["name"].(string)
		assert.NotEqual(t, "tunnels-sidecar", name,
			"the tunnels sidecar must not render when frontend.tunnelsSidecar.enabled is unset (default false)")
	}
}

func TestFrontend_TunnelsSidecar_RendersWithExpectedArgsWhenEnabled(t *testing.T) {
	docs := helmTemplate(t, `
frontend:
  enabled: true
  tunnelsSidecar:
    enabled: true
    name: llmsafespaces
    region: us-west-2
    allow: mikekao
    image:
      repository: example.com/tunnels-sidecar
      tag: latest
`)

	dep := findByKindAndSuffix(t, docs, "Deployment", "-frontend")
	require.NotNil(t, dep)

	podSpec := dep["spec"].(map[string]any)["template"].(map[string]any)["spec"].(map[string]any)
	containers, _ := podSpec["containers"].([]any)

	var sidecar map[string]any
	for _, c := range containers {
		cm, _ := c.(map[string]any)
		if name, _ := cm["name"].(string); name == "tunnels-sidecar" {
			sidecar = cm
			break
		}
	}
	require.NotNil(t, sidecar, "the tunnels sidecar must render when frontend.tunnelsSidecar.enabled is true")

	image, _ := sidecar["image"].(string)
	assert.Equal(t, "example.com/tunnels-sidecar:latest", image)

	argsRaw, _ := sidecar["args"].([]any)
	args := make([]string, 0, len(argsRaw))
	for _, a := range argsRaw {
		args = append(args, a.(string))
	}
	joined := strings.Join(args, " ")
	assert.Equal(t, `create 8080 --aws --name llmsafespaces --region us-west-2 --allow mikekao`, joined,
		"the sidecar must target localhost:8080 (the frontend container's own port, same Pod network namespace) in AWS mode, gated to the configured allow-list")

	sc, _ := sidecar["securityContext"].(map[string]any)
	require.NotNil(t, sc)
	assert.Equal(t, false, sc["allowPrivilegeEscalation"])
	assert.Equal(t, true, sc["readOnlyRootFilesystem"])
	assert.Equal(t, true, sc["runAsNonRoot"])
}
