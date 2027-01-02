// Copyright (C) 2027 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package repolint

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Fixture names are assembled at run time so this file never carries a
// literal wildcard-DNS name itself.
func rb(label, zone string) string { return label + "." + zone }

const rebindValues = `workspaceDNS:
  rebindZones:
    - nip.io
    - sslip.io
    - rbndr.us
`

const rebindScript = `#!/usr/bin/env bash
kind create cluster --name "$CLUSTER" --config x
[[ "$(kubectl config current-context)" == "kind-${CLUSTER}" ]] || die "no"
dig 169.254.169.254.` + "nip" + `.io
`

const rebindWorkflow = `name: e2e
on: pull_request
jobs:
  e2e:
    runs-on: ubuntu-24.04
    steps:
      - run: scripts/workspace-egress-sandbox-e2e.sh --keep
`

// rebindTree is a clean tree: the exempt script (confined), its
// workflow, and the chart values.
func rebindTree(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	writeLedger(t, dir, "helm/values.yaml", rebindValues)
	writeLedger(t, dir, RebindExemptScript, rebindScript)
	writeLedger(t, dir, ".github/workflows/e2e.yml", rebindWorkflow)
	return dir
}

func TestRebindNames_CleanTree(t *testing.T) {
	rep, err := RebindNamesCheck(rebindTree(t))
	require.NoError(t, err)
	assert.True(t, rep.OK(), rep.String())
	assert.Subset(t, rep.Zones, []string{"nip.io", "sslip.io", "xip.io", "rbndr.us"}, "values.yaml zones plus the built-in minimum")
}

func TestRebindNames_FlagsEveryScannedLocation(t *testing.T) {
	for _, tc := range []struct{ rel, line string }{
		{".github/workflows/smoke.yml", "      - run: curl http://" + rb("169.254.169.254", "nip.io") + "/"},
		{"hack/probe.sh", "dig " + rb("a9fea9fe", "nip.io")},
		{"scripts/canary.sh", "nslookup " + rb("10-0-0-1", "sslip.io")},
		{"docs/runbooks/x.md", "run `dig " + rb("169.254.169.254", "xip.io") + "`"},
		{"deploy/observability/x.yaml", `qname: "` + rb("7f000001.c0a80001", "rbndr.us") + `."`},
		{"api/internal/foo_test.go", `host := "` + rb("C0A80101", "NIP.IO") + `"`},
		{"frontend/src/x.test.ts", `fetch("http://` + rb("app.169.254.169.254", "nip.io") + `")`},
		{"pkg/x/testdata/case.json", `{"host":"` + rb("169-254-169-254", "sslip.io") + `"}`},
	} {
		t.Run(tc.rel, func(t *testing.T) {
			dir := rebindTree(t)
			writeLedger(t, dir, tc.rel, "ok line\n"+tc.line+"\n")
			rep, err := RebindNamesCheck(dir)
			require.NoError(t, err)
			require.Len(t, rep.Violations, 1, rep.String())
			assert.True(t, strings.HasPrefix(rep.Violations[0], tc.rel+":2: "), rep.Violations[0])
		})
	}
}

func TestRebindNames_AllowsZonesSyntheticNamesAndUnscannedCode(t *testing.T) {
	dir := rebindTree(t)
	// A bare zone, a zone list, prose and the .invalid synthetic are fine.
	writeLedger(t, dir, "docs/runbooks/x.md", "Wildcard-DNS zones (nip.io, sslip.io) are refused; test with 169.254.169.254.rebind.invalid.\n")
	writeLedger(t, dir, "helm/zones_test.go", `var zones = []string{"nip.io", "sslip.io"} // see *.nip.io`+"\n")
	// Non-test product code and design docs are not runnable against prod.
	writeLedger(t, dir, "helm/templates/dns.yaml", "# refuses "+rb("169.254.169.254", "nip.io")+"\n")
	writeLedger(t, dir, "docs/operator/x.md", rb("169.254.169.254", "nip.io")+"\n")
	// Suffix lookalikes are different names.
	writeLedger(t, dir, "hack/x.sh", "curl https://snip.iowa.example/ https://"+rb("a", "nip.iox")+"\n")
	rep, err := RebindNamesCheck(dir)
	require.NoError(t, err)
	assert.True(t, rep.OK(), rep.String())
}

func TestRebindNames_NewChartZoneIsCovered(t *testing.T) {
	dir := rebindTree(t)
	writeLedger(t, dir, "helm/values.yaml", rebindValues+"    - wild.example\n")
	writeLedger(t, dir, "hack/x.sh", "dig "+rb("169.254.169.254", "wild.example")+"\n")
	rep, err := RebindNamesCheck(dir)
	require.NoError(t, err)
	require.Len(t, rep.Violations, 1, rep.String())
}

// The exemption holds only while the e2e is confined to a kind cluster on
// a GitHub-hosted runner with no route to prod.
func TestRebindNames_ExemptE2EConfinement(t *testing.T) {
	for _, tc := range []struct {
		name   string
		mutate func(t *testing.T, dir string)
		want   string
	}{
		{"self-hosted runner", func(t *testing.T, dir string) {
			writeLedger(t, dir, ".github/workflows/e2e.yml", strings.Replace(rebindWorkflow, "ubuntu-24.04", "[self-hosted, linux]", 1))
		}, "runs-on must be a literal GitHub-hosted"},
		{"ARC scale set", func(t *testing.T, dir string) {
			writeLedger(t, dir, ".github/workflows/e2e.yml", strings.Replace(rebindWorkflow, "ubuntu-24.04", "arc-llmsafespaces", 1))
		}, "runs-on must be a literal GitHub-hosted"},
		{"runner from an expression", func(t *testing.T, dir string) {
			writeLedger(t, dir, ".github/workflows/e2e.yml", strings.Replace(rebindWorkflow, "ubuntu-24.04", "${{ vars.RUNNER }}", 1))
		}, "runs-on must be a literal GitHub-hosted"},
		{"deployment environment", func(t *testing.T, dir string) {
			writeLedger(t, dir, ".github/workflows/e2e.yml", strings.Replace(rebindWorkflow, "    runs-on:", "    environment: prod\n    runs-on:", 1))
		}, "deployment environment"},
		{"AWS credentials", func(t *testing.T, dir string) {
			writeLedger(t, dir, ".github/workflows/e2e.yml", strings.Replace(rebindWorkflow, "    steps:\n", "    steps:\n      - uses: aws-actions/configure-aws-credentials@v4\n", 1))
		}, "configure-aws-credentials"},
		{"kubeconfig secret", func(t *testing.T, dir string) {
			writeLedger(t, dir, ".github/workflows/e2e.yml", rebindWorkflow+"        env:\n          KUBECONFIG_DATA: ${{ secrets.PROD_KUBECONFIG }}\n")
		}, "KUBECONFIG_DATA"},
		{"invoked from another script", func(t *testing.T, dir string) {
			writeLedger(t, dir, "hack/run-all.sh", "scripts/workspace-egress-sandbox-e2e.sh\n")
		}, "only a GitHub-hosted workflow may"},
		{"no kind cluster", func(t *testing.T, dir string) {
			writeLedger(t, dir, RebindExemptScript, strings.Replace(rebindScript, "kind create cluster", "true", 1))
		}, "own kind cluster"},
		{"no context guard", func(t *testing.T, dir string) {
			writeLedger(t, dir, RebindExemptScript, strings.Replace(rebindScript, "current-context", "get-contexts", 1))
		}, "kubectl context is its kind cluster"},
		{"no workflow runs it", func(t *testing.T, dir string) {
			writeLedger(t, dir, ".github/workflows/e2e.yml", strings.Replace(rebindWorkflow, "scripts/workspace-egress-sandbox-e2e.sh", "echo", 1))
		}, "no workflow runs it"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := rebindTree(t)
			tc.mutate(t, dir)
			rep, err := RebindNamesCheck(dir)
			require.NoError(t, err)
			require.False(t, rep.OK(), "confinement break %q must fail", tc.name)
			assert.Contains(t, rep.String(), tc.want)
		})
	}
}

// The real tree: passes, and the real e2e workflow is the confined one.
func TestRebindNames_RepoTree(t *testing.T) {
	root := repoRoot(t)
	rep, err := RebindNamesCheck(root)
	require.NoError(t, err)
	assert.True(t, rep.OK(), rep.String())
	assert.Contains(t, rep.Zones, "nip.io")
	assert.GreaterOrEqual(t, len(rep.Zones), 9, "every shipped workspaceDNS.rebindZones entry is scanned")
}
