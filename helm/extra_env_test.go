// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package chart_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// apiDeploymentFrom finds the rendered api Deployment doc.
func apiDeploymentFrom(t *testing.T, valuesYAML string) map[string]any {
	t.Helper()
	for _, d := range helmTemplate(t, valuesYAML) {
		if d["kind"] != "Deployment" {
			continue
		}
		meta, _ := d["metadata"].(map[string]any)
		if name, _ := meta["name"].(string); name == "test-release-llmsafespaces-api" {
			return d
		}
	}
	t.Fatal("api Deployment not rendered")
	return nil
}

func apiEnvNamesAndValues(t *testing.T, valuesYAML string) map[string]string {
	t.Helper()
	dep := apiDeploymentFrom(t, valuesYAML)
	spec := dep["spec"].(map[string]any)
	template := spec["template"].(map[string]any)
	pod := template["spec"].(map[string]any)
	containers := pod["containers"].([]any)
	c := containers[0].(map[string]any)
	out := map[string]string{}
	for _, e := range c["env"].([]any) {
		env, _ := e.(map[string]any)
		name, _ := env["name"].(string)
		value, _ := env["value"].(string) // secretKeyRef entries carry none
		if name != "" {
			out[name] = value
		}
	}
	return out
}

// TestAPIExtraEnv_Render verifies the api.extraEnv passthrough: entries
// land as quoted env vars alongside the hardcoded ones; an absent/empty
// list renders nothing extra.
func TestAPIExtraEnv_Render(t *testing.T) {
	t.Run("empty by default — only hardcoded env present", func(t *testing.T) {
		env := apiEnvNamesAndValues(t, "")
		assert.Contains(t, env, "CONFIG_PATH")
		// S8 (settings audit F23): the delivery-regime flags are now
		// first-class values (api.opencodeV2Delivery, default true), no
		// longer extraEnv-only — the default renders them ON. The
		// explicit-off path is pinned in deploy_hygiene_chart_test.go.
		assert.Equal(t, "1", env["OPENCODE_V2_DELIVERY"],
			"the first-class default (both live deploys ran it via extraEnv)")
	})

	t.Run("entries render and values are quoted", func(t *testing.T) {
		env := apiEnvNamesAndValues(t, `
api:
  extraEnv:
    - name: OPENCODE_V2_DELIVERY
      value: "1"
    - name: SOME_TOKEN
      value: "a b c"
`)
		assert.Equal(t, "1", env["OPENCODE_V2_DELIVERY"])
		assert.Equal(t, "a b c", env["SOME_TOKEN"], "values with spaces survive quoting")
		assert.Contains(t, env, "CONFIG_PATH", "hardcoded env untouched")
		require.NotNil(t, env)
	})
}

// TestAPIE2EFaultInjectionEnv pins the US-70.0 fault-injection env wiring:
// the LLMSAFESPACES_FAULT_INJECTION env var renders into the API container
// ONLY when api.e2eFaultInjection is non-empty (e2e chaos harness only —
// never set in production; the API fails to boot on a malformed rule).
func TestAPIE2EFaultInjectionEnv(t *testing.T) {
	t.Run("default renders no env", func(t *testing.T) {
		env := apiEnvNamesAndValues(t, "")
		assert.NotContains(t, env, "LLMSAFESPACES_FAULT_INJECTION",
			"the fault seam must stay inert unless explicitly enabled")
	})

	t.Run("set value renders the env var", func(t *testing.T) {
		env := apiEnvNamesAndValues(t, `
api:
  e2eFaultInjection: "5:POST:/internal/v1/pod-bootstrap"
`)
		assert.Equal(t, "5:POST:/internal/v1/pod-bootstrap", env["LLMSAFESPACES_FAULT_INJECTION"])
	})

	t.Run("explicit empty value renders no env", func(t *testing.T) {
		env := apiEnvNamesAndValues(t, `
api:
  e2eFaultInjection: ""
`)
		assert.NotContains(t, env, "LLMSAFESPACES_FAULT_INJECTION")
	})
}
