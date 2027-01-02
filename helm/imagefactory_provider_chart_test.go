// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package chart_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"sigs.k8s.io/yaml"
)

// Image-factory provider seam (image-factory design §3.6, story S3): the
// chart gains imageFactory.provider / providers (passthrough) and
// providerSecretEnv, and legacy-only values render EXACTLY what they
// rendered before. The "unknown provider fails API boot" half of the
// criterion renders this chart and boots the API on it:
// api/internal/app/imagefactory_provider_chart_test.go.

// imageFactoryBlock is the raw "imageFactory:" block of the API
// config.yaml (it is the last top-level block whenever terminal is unset).
func imageFactoryBlock(t *testing.T, valuesYAML string) string {
	t.Helper()
	cm := findAPIConfigMap(t, helmTemplate(t, valuesYAML))
	require.NotNil(t, cm, "api ConfigMap not rendered")
	cfg := configYAML(t, cm)
	i := strings.Index(cfg, "\nimageFactory:\n")
	require.GreaterOrEqual(t, i, 0, "no imageFactory block in config.yaml:\n%s", cfg)
	block := cfg[i+1:]
	lines := strings.Split(block, "\n")
	out := []string{lines[0]}
	for _, l := range lines[1:] {
		if l != "" && !strings.HasPrefix(l, " ") {
			break
		}
		out = append(out, l)
	}
	return strings.TrimRight(strings.Join(out, "\n"), "\n") + "\n"
}

// imageFactoryEnv is every api container env entry for an image-factory
// secret (and the providerSecretEnv entries), as compact JSON lines in
// render order.
func imageFactoryEnv(t *testing.T, valuesYAML string, extraNames ...string) []string {
	t.Helper()
	dep := apiDeploymentFrom(t, valuesYAML)
	pod := dep["spec"].(map[string]any)["template"].(map[string]any)["spec"].(map[string]any)
	c := pod["containers"].([]any)[0].(map[string]any)
	var out []string
	for _, e := range c["env"].([]any) {
		env := e.(map[string]any)
		name, _ := env["name"].(string)
		keep := strings.HasPrefix(name, "LLMSAFESPACES_IMAGE_FACTORY_")
		for _, n := range extraNames {
			keep = keep || name == n
		}
		if keep {
			b, err := json.Marshal(env)
			require.NoError(t, err)
			out = append(out, string(b))
		}
	}
	return out
}

const legacyImageFactoryValues = `
imageFactory:
  imageRepo: "ghcr.io/acme/images/ws"
  callbackURL: "https://api.example.com/internal/image-factory"
  ghDispatcher:
    owner: "acme"
    repo: "images"
    workflowId: "image-build.yml"
    ref: "release"
    appCredentials:
      secretName: "if-gh-app"
  llmExplainer:
    baseUrl: "http://litellm:4000"
    model: "gpt-x"
    secretKeyRef:
      name: "llm-key"
`

// TestImageFactory_LegacyValuesRenderUnchanged pins the pre-S3 render:
// the expected blocks and env entries below were captured from `helm
// template` of the chart at 9051c978a (before the provider keys existed)
// with the same values. A full-render diff of both value sets against
// that commit differed only in the per-render random Secret values.
func TestImageFactory_LegacyValuesRenderUnchanged(t *testing.T) {
	t.Run("chart defaults", func(t *testing.T) {
		assert.Equal(t, `imageFactory:
  imageRepo: "ghcr.io/lenaxia/llmsafespaces-images/ws"
  callbackURL: "/internal/image-factory"
  ghDispatcher:
    workflowId: "image-build.yml"
    ref: "main"
  llmExplainer:
`, imageFactoryBlock(t, ""))
		assert.Empty(t, imageFactoryEnv(t, ""), "no image-factory secret env by default")
	})
	t.Run("legacy GitHub App values", func(t *testing.T) {
		assert.Equal(t, `imageFactory:
  imageRepo: "ghcr.io/acme/images/ws"
  callbackURL: "https://api.example.com/internal/image-factory"
  ghDispatcher:
    owner: "acme"
    repo: "images"
    workflowId: "image-build.yml"
    ref: "release"
  llmExplainer:
    baseUrl: "http://litellm:4000"
    model: "gpt-x"
`, imageFactoryBlock(t, legacyImageFactoryValues))
		assert.Equal(t, []string{
			`{"name":"LLMSAFESPACES_IMAGE_FACTORY_APP_ID","valueFrom":{"secretKeyRef":{"key":"app-id","name":"if-gh-app"}}}`,
			`{"name":"LLMSAFESPACES_IMAGE_FACTORY_APP_PRIVATE_KEY","valueFrom":{"secretKeyRef":{"key":"app-private-key","name":"if-gh-app"}}}`,
			`{"name":"LLMSAFESPACES_IMAGE_FACTORY_LLM_KEY","valueFrom":{"secretKeyRef":{"key":"llm-api-key","name":"llm-key"}}}`,
		}, imageFactoryEnv(t, legacyImageFactoryValues))
	})
}

// TestImageFactory_ProviderPassthrough: provider + providers render into
// the API config verbatim (nested values and types intact, other
// providers' subtrees included — each provider reads only its own), and
// providerSecretEnv renders one secretKeyRef env per entry.
func TestImageFactory_ProviderPassthrough(t *testing.T) {
	values := `
imageFactory:
  provider: github-runner
  providers:
    github-runner:
      owner: lenaxia
      repo: llmsafespaces-images
      workflowId: image-build.yml
      ref: main
      imageRepo: ghcr.io/lenaxia/llmsafespaces-images/ws
    some-future-provider:
      region: us-west-2
      nested:
        list: [a, b]
        count: 3
  providerSecretEnv:
    - name: LLMSAFESPACES_IMAGE_FACTORY_APP_ID
      secretName: if-gh-app
      key: app-id
    - name: LLMSAFESPACES_IMAGE_FACTORY_APP_PRIVATE_KEY
      secretName: if-gh-app
      key: app-private-key
    - name: SOME_FUTURE_PROVIDER_TOKEN
      secretName: other
      key: token
`
	block := imageFactoryBlock(t, values)
	var parsed map[string]any
	require.NoError(t, yaml.Unmarshal([]byte(block), &parsed), block)
	f := parsed["imageFactory"].(map[string]any)
	assert.Equal(t, "github-runner", f["provider"])
	assert.Equal(t, map[string]any{
		"github-runner": map[string]any{
			"owner": "lenaxia", "repo": "llmsafespaces-images", "workflowId": "image-build.yml",
			"ref": "main", "imageRepo": "ghcr.io/lenaxia/llmsafespaces-images/ws",
		},
		"some-future-provider": map[string]any{
			"region": "us-west-2",
			"nested": map[string]any{"list": []any{"a", "b"}, "count": float64(3)},
		},
	}, f["providers"])
	// The legacy keys keep rendering alongside (they are ignored once a
	// provider is set, except callbackURL, the core's callback base).
	assert.Equal(t, "/internal/image-factory", f["callbackURL"])

	assert.Equal(t, []string{
		`{"name":"LLMSAFESPACES_IMAGE_FACTORY_APP_ID","valueFrom":{"secretKeyRef":{"key":"app-id","name":"if-gh-app"}}}`,
		`{"name":"LLMSAFESPACES_IMAGE_FACTORY_APP_PRIVATE_KEY","valueFrom":{"secretKeyRef":{"key":"app-private-key","name":"if-gh-app"}}}`,
		`{"name":"SOME_FUTURE_PROVIDER_TOKEN","valueFrom":{"secretKeyRef":{"key":"token","name":"other"}}}`,
	}, imageFactoryEnv(t, values, "SOME_FUTURE_PROVIDER_TOKEN"))
}
