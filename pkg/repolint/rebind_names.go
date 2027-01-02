// Copyright (C) 2027 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package repolint

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"
)

// Wildcard-DNS rebind names in runnable code (thread 149 hard rule,
// tsk-olive-teapot-generates). GuardDuty flagged PROD nodes looking up
// 169.254.169.254.nip.io; until every such lookup is attributable, a
// workflow, script, test or runbook that can run against prod must not
// carry a wildcard-DNS rebind name (<anything>.nip.io, .sslip.io,
// .xip.io, and every other zone in the chart's workspaceDNS.rebindZones).
// Tests use a synthetic name in the reserved .invalid TLD instead
// (169.254.169.254.rebind.invalid), which never resolves anywhere.
//
// The one exemption is the kind-only sandbox e2e, which must prove the
// real zones are REFUSED by the in-cluster workspace resolver. It is
// exempt only while it provably cannot reach prod (RebindE2EConfinement).

// RebindExemptScript is the only file allowed to carry rebind names.
const RebindExemptScript = "scripts/workspace-egress-sandbox-e2e.sh"

// rebindDefaultZones backs up the chart's list: the rule holds even if
// values.yaml cannot be read.
var rebindDefaultZones = []string{"nip.io", "sslip.io", "xip.io"}

// RebindNamesReport lists every rebind name found outside the exemption,
// plus any confinement failure of the exempt e2e.
type RebindNamesReport struct {
	Zones      []string
	Violations []string
}

func (r RebindNamesReport) OK() bool { return len(r.Violations) == 0 }

func (r RebindNamesReport) String() string {
	if r.OK() {
		return fmt.Sprintf("ok: no wildcard-DNS rebind names (%d zones) in workflows, scripts, tests or runbooks", len(r.Zones))
	}
	var b strings.Builder
	b.WriteString("wildcard-DNS rebind names in code that can run against prod (thread 149 hard rule: GuardDuty flagged PROD lookups of 169.254.169.254.nip.io):\n")
	for _, v := range r.Violations {
		fmt.Fprintf(&b, "  - %s\n", v)
	}
	b.WriteString("use a synthetic name in the reserved .invalid TLD (e.g. 169.254.169.254.rebind.invalid). Only " + RebindExemptScript + " (kind-only, GitHub-hosted) may use the real zones.\n")
	return b.String()
}

// RebindZones reads workspaceDNS.rebindZones from helm/values.yaml and
// unions it with the built-in minimum.
func RebindZones(root string) ([]string, error) {
	set := map[string]bool{}
	for _, z := range rebindDefaultZones {
		set[z] = true
	}
	raw, err := os.ReadFile(filepath.Join(root, "helm", "values.yaml"))
	if err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	if err == nil {
		var v struct {
			WorkspaceDNS struct {
				RebindZones []string `yaml:"rebindZones"`
			} `yaml:"workspaceDNS"`
		}
		if err := yaml.Unmarshal(raw, &v); err != nil {
			return nil, fmt.Errorf("helm/values.yaml: %w", err)
		}
		for _, z := range v.WorkspaceDNS.RebindZones {
			set[strings.ToLower(strings.TrimSuffix(z, "."))] = true
		}
	}
	out := make([]string, 0, len(set))
	for z := range set {
		out = append(out, z)
	}
	sort.Strings(out)
	return out, nil
}

// rebindNameRegexp matches a host name with at least one label under a
// rebind zone. A bare zone ("nip.io", a zone list) is not a name.
func rebindNameRegexp(zones []string) *regexp.Regexp {
	q := make([]string, len(zones))
	for i, z := range zones {
		q[i] = regexp.QuoteMeta(z)
	}
	return regexp.MustCompile(`(?i)(?:^|[^a-z0-9._-])((?:[a-z0-9_-]+\.)+(?:` + strings.Join(q, "|") + `))\.?(?:[^a-z0-9.-]|$)`)
}

// rebindScanDirs are scanned in full; every *_test.go and testdata file
// in the tree is scanned too.
var rebindScanDirs = []string{".github", "hack", "scripts", "docs/runbooks", "deploy"}

var rebindSkipDirs = map[string]bool{".git": true, "node_modules": true, "vendor": true, "dist": true, ".venv": true}

func rebindTargets(root string) ([]string, error) {
	seen := map[string]bool{}
	var out []string
	add := func(rel string) {
		if !seen[rel] {
			seen[rel] = true
			out = append(out, rel)
		}
	}
	for _, d := range rebindScanDirs {
		err := filepath.WalkDir(filepath.Join(root, d), func(p string, e fs.DirEntry, err error) error {
			if err != nil {
				if os.IsNotExist(err) {
					return nil
				}
				return err
			}
			if e.IsDir() {
				if rebindSkipDirs[e.Name()] {
					return filepath.SkipDir
				}
				return nil
			}
			rel, _ := filepath.Rel(root, p)
			add(filepath.ToSlash(rel))
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	err := filepath.WalkDir(root, func(p string, e fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if e.IsDir() {
			if rebindSkipDirs[e.Name()] {
				return filepath.SkipDir
			}
			return nil
		}
		rel, _ := filepath.Rel(root, p)
		rel = filepath.ToSlash(rel)
		if strings.HasSuffix(rel, "_test.go") || strings.Contains(rel, "/testdata/") ||
			strings.HasSuffix(rel, ".test.sh") || strings.HasSuffix(rel, ".test.ts") || strings.HasSuffix(rel, ".test.tsx") || strings.HasSuffix(rel, ".spec.ts") {
			add(rel)
		}
		return nil
	})
	sort.Strings(out)
	return out, err
}

// RebindNamesCheck scans the targets for rebind names and checks the
// exempt e2e's confinement.
func RebindNamesCheck(root string) (RebindNamesReport, error) {
	zones, err := RebindZones(root)
	if err != nil {
		return RebindNamesReport{}, err
	}
	rep := RebindNamesReport{Zones: zones}
	re := rebindNameRegexp(zones)
	targets, err := rebindTargets(root)
	if err != nil {
		return rep, err
	}
	for _, rel := range targets {
		if rel == RebindExemptScript {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(root, rel))
		if err != nil {
			return rep, err
		}
		for i, line := range strings.Split(string(raw), "\n") {
			if m := re.FindStringSubmatch(line); m != nil {
				rep.Violations = append(rep.Violations, fmt.Sprintf("%s:%d: %s", rel, i+1, m[1]))
			}
		}
	}
	rep.Violations = append(rep.Violations, RebindE2EConfinement(root)...)
	return rep, nil
}

// rebindE2EGuard is the script's own prod guard: it refuses to probe
// unless kubectl points at the kind cluster it just created.
const rebindE2EGuard = `[[ "$(kubectl config current-context)" == "kind-${CLUSTER}" ]]`

// RebindE2EConfinement pins that the exempt e2e cannot reach prod:
//   - the script creates its own kind cluster and guards on its context;
//   - it is invoked only from workflows, never from another script;
//   - every job invoking it runs on a GitHub-hosted ubuntu-* runner (not
//     self-hosted / ARC, not an expression), with no environment, no
//     cloud credentials and no kubeconfig secret.
func RebindE2EConfinement(root string) []string {
	var v []string
	script, err := os.ReadFile(filepath.Join(root, RebindExemptScript))
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return []string{fmt.Sprintf("%s: %v", RebindExemptScript, err)}
	}
	s := string(script)
	if !strings.Contains(s, `kind create cluster --name "$CLUSTER"`) {
		v = append(v, RebindExemptScript+": must create its own kind cluster (`kind create cluster --name \"$CLUSTER\"`)")
	}
	if !strings.Contains(s, rebindE2EGuard) {
		v = append(v, RebindExemptScript+": must refuse to run unless the kubectl context is its kind cluster ("+rebindE2EGuard+")")
	}

	base := filepath.Base(RebindExemptScript)
	invokers := 0
	targets, _ := rebindTargets(root)
	for _, rel := range append(targets, listWorkflows(root)...) {
		if rel == RebindExemptScript {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(root, rel))
		if err != nil || !strings.Contains(string(raw), base) {
			continue
		}
		if !strings.HasPrefix(rel, ".github/workflows/") {
			if rel == "pkg/repolint/rebind_names_test.go" {
				continue
			}
			v = append(v, fmt.Sprintf("%s: invokes %s; only a GitHub-hosted workflow may", rel, base))
			continue
		}
		invokers++
		v = append(v, confineWorkflow(rel, raw, base)...)
	}
	if invokers == 0 {
		v = append(v, fmt.Sprintf("%s: no workflow runs it; the exemption is for the CI e2e only", RebindExemptScript))
	}
	return v
}

func listWorkflows(root string) []string {
	var out []string
	for _, pat := range []string{"*.yml", "*.yaml"} {
		m, _ := filepath.Glob(filepath.Join(root, ".github", "workflows", pat))
		for _, p := range m {
			rel, _ := filepath.Rel(root, p)
			out = append(out, filepath.ToSlash(rel))
		}
	}
	return out
}

var githubHostedRunner = regexp.MustCompile(`^ubuntu-[0-9]+\.[0-9]+(-arm)?$`)

func confineWorkflow(rel string, raw []byte, base string) []string {
	var wf struct {
		Jobs map[string]struct {
			RunsOn      any            `yaml:"runs-on"`
			Environment any            `yaml:"environment"`
			Env         map[string]any `yaml:"env"`
			Steps       []struct {
				Uses string         `yaml:"uses"`
				Run  string         `yaml:"run"`
				Env  map[string]any `yaml:"env"`
			} `yaml:"steps"`
		} `yaml:"jobs"`
	}
	if err := yaml.Unmarshal(raw, &wf); err != nil {
		return []string{fmt.Sprintf("%s: %v", rel, err)}
	}
	var v []string
	for name, job := range wf.Jobs {
		runs := false
		for _, st := range job.Steps {
			if strings.Contains(st.Run, base) {
				runs = true
			}
		}
		if !runs {
			continue
		}
		where := fmt.Sprintf("%s: job %s (runs %s)", rel, name, base)
		label, ok := job.RunsOn.(string)
		if !ok || !githubHostedRunner.MatchString(label) {
			v = append(v, fmt.Sprintf("%s: runs-on must be a literal GitHub-hosted ubuntu-NN.NN label, got %v (never self-hosted / ARC, which can reach prod)", where, job.RunsOn))
		}
		if job.Environment != nil {
			v = append(v, where+": must not use a deployment environment")
		}
		creds := func(env map[string]any) {
			for k, val := range env {
				ks := strings.ToUpper(k)
				vs := strings.ToLower(fmt.Sprint(val))
				if strings.Contains(ks, "KUBECONFIG") || strings.HasPrefix(ks, "AWS_") || strings.Contains(vs, "secrets.") {
					v = append(v, fmt.Sprintf("%s: must not receive %s (cluster or cloud credentials)", where, k))
				}
			}
		}
		creds(job.Env)
		for _, st := range job.Steps {
			creds(st.Env)
			if strings.Contains(st.Uses, "configure-aws-credentials") || strings.Contains(st.Uses, "kubeconfig") || strings.Contains(st.Uses, "k8s-set-context") {
				v = append(v, fmt.Sprintf("%s: must not use %s", where, st.Uses))
			}
		}
	}
	return v
}
