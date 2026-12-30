// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package chart_test

// Design 0082 S1: the API's metrics must actually reach the TSDB. The
// production cluster runs a VictoriaMetrics vmagent without the
// monitoring.coreos.com CRDs, so the chart ships a native VMServiceScrape
// for the API beside the ServiceMonitor, behind its own toggle.

import (
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestAPIVMServiceScrape_OffByDefault(t *testing.T) {
	docs := helmTemplate(t, "")
	assert.Empty(t, findByKind(docs, "VMServiceScrape"),
		"the VMServiceScrape is opt-in (monitoring.vmServiceScrape.api.enabled)")
}

func TestAPIVMServiceScrape_RendersIndependentOfMonitoringEnabled(t *testing.T) {
	docs := helmTemplate(t, "monitoring:\n  enabled: false\n  vmServiceScrape:\n    api:\n      enabled: true\n")
	vs := findByKind(docs, "VMServiceScrape")
	require.Len(t, vs, 1, "exactly one VMServiceScrape (the API's) renders with monitoring.enabled=false")
	d := vs[0]
	assert.Equal(t, "operator.victoriametrics.com/v1beta1", d["apiVersion"])
	assert.Equal(t, "test-release-llmsafespaces-api", metaName(d))
	assert.Empty(t, findByKind(docs, "ServiceMonitor"), "no ServiceMonitor with monitoring disabled")

	spec := d["spec"].(map[string]any)
	sel := spec["selector"].(map[string]any)["matchLabels"].(map[string]any)

	// The selector must match the API Service's own labels.
	var svc map[string]any
	for _, s := range findByKind(docs, "Service") {
		if metaName(s) == "test-release-llmsafespaces-api" {
			svc = s
		}
	}
	require.NotNil(t, svc, "the API Service renders")
	svcLabels := svc["metadata"].(map[string]any)["labels"].(map[string]any)
	for k, v := range sel {
		assert.Equal(t, v, svcLabels[k], "selector label %s must match the API Service", k)
	}
	var portNames []any
	for _, p := range svc["spec"].(map[string]any)["ports"].([]any) {
		portNames = append(portNames, p.(map[string]any)["name"])
	}

	eps := spec["endpoints"].([]any)
	require.Len(t, eps, 1)
	ep := eps[0].(map[string]any)
	assert.Contains(t, portNames, ep["port"], "the endpoint port must be a named port of the API Service")
	assert.Equal(t, "/metrics", ep["path"])
	assert.Equal(t, "30s", ep["interval"])
	assert.Equal(t, []any{"test-ns"}, spec["namespaceSelector"].(map[string]any)["matchNames"])
}

func TestAPIVMServiceScrape_RefusesDoubleScrape(t *testing.T) {
	if _, err := exec.LookPath("helm"); err != nil {
		t.Skip("helm not on PATH; skipping chart render test")
	}
	dir := t.TempDir()
	vp := filepath.Join(dir, "values.yaml")
	require.NoError(t, writeFile(vp, "monitoring:\n  enabled: true\n  vmServiceScrape:\n    api:\n      enabled: true\n"))
	args := []string{"template", "test-release", chartDir(t), "-n", "test-ns",
		"--kube-version", testKubeVersion, "-f", vp,
		"--set", "controller.agentdDelivery.image=" + testAgentdPin,
		"--set", "controller.opencodeDelivery.image=" + testOpencodePin,
		"--set", "controller.piDelivery.image=" + testPiPin}
	args = append(args, originArgsUnless("")...)
	out, err := exec.Command("helm", args...).CombinedOutput()
	require.Error(t, err, "both API scrape paths on must fail the render")
	assert.Contains(t, string(out), "would scrape the API twice")
}
