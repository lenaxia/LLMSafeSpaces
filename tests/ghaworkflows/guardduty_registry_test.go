// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package ghaworkflows

// guardduty_registry_test.go: every workflow behavior that GuardDuty
// flags on our EKS CI nodes must be registered in
// docs/security/guardduty-risk-registry.md (the finding types it causes,
// the mitigation, the owner) before it lands. The 2027-01 Sev-2 (a
// third-party .ps1 unpacked on a CI node, escalated to
// AttackSequence:EKS/CompromisedCluster) reached AWS Security first; this
// pin makes a new privileged container, DinD, kind cluster, docker socket
// mount or `kubectl exec` a reviewed registry edit instead.
//
// Machine-readable sources:
//   - docs/security/guardduty-risk-registry.tsv: one row per
//     (behavior, workflow) with the reason it is accepted;
//   - the behavior table between the guardduty-behaviors markers in the
//     .md: finding types, mitigation and owner per behavior.
//
// A detector hit without a row fails; a row whose workflow no longer
// shows the behavior fails too (stale allowances are removed, not kept).

import (
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
)

const (
	registryDoc = "docs/security/guardduty-risk-registry.md"
	registryTSV = "docs/security/guardduty-risk-registry.tsv"
)

// guardDutyDetectors: behavior id → what it looks like in a workflow
// (comment lines and trailing comments stripped first).
var guardDutyDetectors = map[string]*regexp.Regexp{
	// A privileged container: docker run --privileged, or a pod/compose
	// securityContext with privileged: true.
	"privileged-container": regexp.MustCompile(`--privileged\b|\bprivileged:\s*true\b`),
	// Docker-in-Docker: a docker:*-dind image, or a job that runs on a
	// runner with a privileged DinD sidecar (the lenaxia-dind-runner set,
	// and the llmsafespaces-ci ARC set that vars.CI_RUNNER selects).
	"dind": regexp.MustCompile(`docker:[A-Za-z0-9._-]*dind|runs-on:.*(dind|vars\.CI_RUNNER|llmsafespaces-ci)`),
	// kind clusters: privileged node containers with host mounts.
	"kind": regexp.MustCompile(`\bkind (create|load|delete|get|export)\b|kind-action|kindest/node`),
	// The host docker socket, mounted or addressed.
	"docker-socket": regexp.MustCompile(`docker\.sock`),
	// kubectl exec into a pod.
	"kubectl-exec": regexp.MustCompile(`\bkubectl\b[^|;&]*\bexec\b`),
}

// detectGuardDuty returns behavior → first matching line, for one workflow.
func detectGuardDuty(src string) map[string]string {
	hits := map[string]string{}
	for _, ln := range strings.Split(src, "\n") {
		code := stripComment(ln)
		if code == "" {
			continue
		}
		for id, re := range guardDutyDetectors {
			if _, seen := hits[id]; !seen && re.MatchString(code) {
				hits[id] = strings.TrimSpace(code)
			}
		}
	}
	return hits
}

type registryBehavior struct {
	id, findings, mitigation, owner string
}

func parseRegistryBehaviors(t *testing.T) map[string]registryBehavior {
	t.Helper()
	doc := readFile(t, filepath.Join(repoRoot(t), registryDoc))
	begin := strings.Index(doc, "<!-- guardduty-behaviors:begin -->")
	end := strings.Index(doc, "<!-- guardduty-behaviors:end -->")
	if begin < 0 || end < begin {
		t.Fatalf("%s must delimit the behavior table with guardduty-behaviors:begin/end markers", registryDoc)
	}
	out := map[string]registryBehavior{}
	for _, line := range strings.Split(doc[begin:end], "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "|") || strings.HasPrefix(line, "|---") || strings.HasPrefix(line, "| Behavior |") {
			continue
		}
		cells := strings.Split(strings.Trim(line, "|"), "|")
		if len(cells) != 5 {
			t.Fatalf("%s: row %q must have 5 cells (behavior, what, finding types, mitigation, owner)", registryDoc, line)
		}
		m := backticked.FindStringSubmatch(cells[0])
		if m == nil {
			t.Fatalf("%s: behavior cell %q must hold a `code` id", registryDoc, cells[0])
		}
		b := registryBehavior{
			id:         m[1],
			findings:   strings.TrimSpace(cells[2]),
			mitigation: strings.TrimSpace(cells[3]),
			owner:      strings.TrimSpace(cells[4]),
		}
		if b.findings == "" || b.mitigation == "" || b.owner == "" {
			t.Errorf("%s: behavior %s needs finding types, a mitigation and an owner", registryDoc, b.id)
		}
		if !strings.Contains(b.findings, ":") {
			t.Errorf("%s: behavior %s: finding types %q must name GuardDuty finding types (Type:Resource/Name)", registryDoc, b.id, b.findings)
		}
		if _, dup := out[b.id]; dup {
			t.Errorf("%s: behavior %s listed twice", registryDoc, b.id)
		}
		out[b.id] = b
	}
	return out
}

type registryRow struct{ behavior, workflow, reason string }

func parseRegistryTSV(t *testing.T) []registryRow {
	t.Helper()
	raw := readFile(t, filepath.Join(repoRoot(t), registryTSV))
	var rows []registryRow
	for _, ln := range strings.Split(raw, "\n") {
		if ln == "" || strings.HasPrefix(ln, "#") {
			continue
		}
		c := strings.Split(ln, "\t")
		if len(c) != 3 {
			t.Fatalf("%s: %q must be behavior<TAB>workflow<TAB>reason", registryTSV, ln)
		}
		if strings.TrimSpace(c[2]) == "" {
			t.Errorf("%s: %s in %s has no reason — an allowance needs one", registryTSV, c[0], c[1])
		}
		rows = append(rows, registryRow{c[0], c[1], c[2]})
	}
	return rows
}

func TestGuardDutyRegistry_EveryWorkflowBehaviorIsRegistered(t *testing.T) {
	behaviors := parseRegistryBehaviors(t)
	for id := range guardDutyDetectors {
		if _, ok := behaviors[id]; !ok {
			t.Errorf("%s: detector behavior `%s` has no row in the behavior table", registryDoc, id)
		}
	}
	registered := map[string]bool{}
	for _, r := range parseRegistryTSV(t) {
		if _, ok := behaviors[r.behavior]; !ok {
			t.Errorf("%s: behavior %q is not in the %s behavior table", registryTSV, r.behavior, registryDoc)
		}
		if _, ok := guardDutyDetectors[r.behavior]; !ok {
			t.Errorf("%s: behavior %q has no workflow detector — workflow rows are for detected behaviors only", registryTSV, r.behavior)
		}
		key := r.behavior + " " + r.workflow
		if registered[key] {
			t.Errorf("%s: %s listed twice", registryTSV, key)
		}
		registered[key] = true
	}
	found := map[string]bool{}
	for _, p := range workflowYAMLs(t) {
		name := filepath.Base(p)
		raw, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		hits := detectGuardDuty(string(raw))
		ids := make([]string, 0, len(hits))
		for id := range hits {
			ids = append(ids, id)
		}
		sort.Strings(ids)
		for _, id := range ids {
			key := id + " " + name
			found[key] = true
			if !registered[key] {
				t.Errorf("%s adds GuardDuty-relevant behavior `%s` (%q) without a %s row — register it (finding types, mitigation, owner in %s; the reason in the tsv)",
					name, id, hits[id], registryTSV, registryDoc)
			}
		}
	}
	for key := range registered {
		if !found[key] {
			t.Errorf("%s: %q no longer matches its workflow — remove the stale allowance", registryTSV, key)
		}
	}
}

// TestGuardDutyRegistry_DetectorsCatchKnownShapes: the detectors on the
// shapes they exist for, and on look-alikes they must ignore.
func TestGuardDutyRegistry_DetectorsCatchKnownShapes(t *testing.T) {
	cases := []struct {
		src  string
		want string // "" = no hit
	}{
		{"      - run: docker run --privileged alpine true", "privileged-container"},
		{"        securityContext: { privileged: true }", "privileged-container"},
		{"      image: docker:27-dind", "dind"},
		{"    runs-on: lenaxia-dind-runner", "dind"},
		{"    runs-on: ${{ (x) && vars.CI_RUNNER || 'ubuntu-24.04' }}", "dind"},
		{"          kind create cluster --name x", "kind"},
		{"      - uses: helm/kind-action@0123456789012345678901234567890123456789 # v1.12.0", "kind"},
		{"          -v /var/run/docker.sock:/var/run/docker.sock", "docker-socket"},
		{`          kubectl -n "$NS" exec "$POD" -- ls`, "kubectl-exec"},
		{"          kubectl exec deploy/api -- true", "kubectl-exec"},
		{"    # kubectl exec into the pod and --privileged in a comment", ""},
		{"          kubectl get cm x | docker exec -i node true", ""},
		{"    runs-on: ubuntu-24.04", ""},
		{"          echo privileged mode is not used", ""},
	}
	for _, c := range cases {
		hits := detectGuardDuty(c.src)
		if c.want == "" {
			if len(hits) != 0 {
				t.Errorf("%q: want no hit, got %v", c.src, hits)
			}
			continue
		}
		if _, ok := hits[c.want]; !ok {
			t.Errorf("%q: want a %s hit, got %v", c.src, c.want, hits)
		}
	}
}
