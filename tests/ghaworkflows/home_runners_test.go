// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package ghaworkflows

// home_runners_test.go — what may reach the home-cluster ARC scale sets
// (llmsafespaces-home and llmsafespaces-home-small;
// docs/ci/self-hosted-runners.md). Their runner pods are unprivileged:
// restricted PSA, uid 1001, no Docker daemon, no sudo
// (allowPrivilegeEscalation: false). So:
//
//  1. a job that needs Docker never reads the runner variable;
//  2. merge_group never resolves to a self-hosted label;
//  3. a routable job needs no root;
//  4. the Go packages the routable jobs run need no Docker either.

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// dockerContainerActions are third-party actions that run as a Docker
// container (runs.using: docker), so they need a daemon.
var dockerContainerActions = []string{
	"pypa/gh-action-pypi-publish",
}

// dockerOnDinD: the one Docker job allowed a literal self-hosted label —
// the canary of the AWS llmsafespaces-ci set, whose runners carry a DinD
// sidecar. Never a home label.
var dockerOnDinD = map[string]string{
	"ci-runner-canary.yml/canary": "llmsafespaces-ci",
}

var dockerRunRe = regexp.MustCompile(`\b(docker|buildx|kind|docker-compose|podman|testcontainers)\b`)

type jobNode struct {
	wf, id string
	node   *yaml.Node
}

func (j jobNode) where() string { return j.wf + "/" + j.id }

func mapGet(n *yaml.Node, key string) *yaml.Node {
	if n == nil || n.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i+1 < len(n.Content); i += 2 {
		if n.Content[i].Value == key {
			return n.Content[i+1]
		}
	}
	return nil
}

func loadJobNodes(t *testing.T) []jobNode {
	t.Helper()
	var out []jobNode
	for _, p := range workflowYAMLs(t) {
		b, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		var doc yaml.Node
		if err := yaml.Unmarshal(b, &doc); err != nil {
			t.Fatalf("%s: %v", filepath.Base(p), err)
		}
		jobs := mapGet(doc.Content[0], "jobs")
		if jobs == nil {
			continue
		}
		for i := 0; i+1 < len(jobs.Content); i += 2 {
			out = append(out, jobNode{wf: filepath.Base(p), id: jobs.Content[i].Value, node: jobs.Content[i+1]})
		}
	}
	return out
}

// runLines returns every non-comment line of the job's run: scripts.
func runLines(job *yaml.Node) []string {
	var out []string
	steps := mapGet(job, "steps")
	if steps == nil {
		return nil
	}
	for _, st := range steps.Content {
		r := mapGet(st, "run")
		if r == nil {
			continue
		}
		for _, l := range strings.Split(r.Value, "\n") {
			if tl := strings.TrimSpace(l); tl != "" && !strings.HasPrefix(tl, "#") {
				out = append(out, l)
			}
		}
	}
	return out
}

// needsDocker: the job has services: or container:, uses a docker/*
// action, a docker:// action or a Docker-container action, or a run:
// line invokes docker, buildx, kind, compose, podman or testcontainers.
func needsDocker(job *yaml.Node) (bool, string) {
	for _, k := range []string{"services", "container"} {
		if mapGet(job, k) != nil {
			return true, k + ":"
		}
	}
	if steps := mapGet(job, "steps"); steps != nil {
		for _, st := range steps.Content {
			u := mapGet(st, "uses")
			if u == nil {
				continue
			}
			switch {
			case strings.HasPrefix(u.Value, "docker/"), strings.HasPrefix(u.Value, "docker://"):
				return true, "uses " + u.Value
			}
			for _, a := range dockerContainerActions {
				if strings.HasPrefix(u.Value, a+"@") {
					return true, "uses " + a + " (a Docker container action)"
				}
			}
		}
	}
	for _, l := range runLines(job) {
		if m := dockerRunRe.FindString(l); m != "" {
			return true, "run: " + strings.TrimSpace(l)
		}
	}
	return false, ""
}

// dockerRoutingViolation: "" if the job is fine, else why a Docker job
// could reach a self-hosted runner.
func dockerRoutingViolation(j jobNode, routable map[string]bool) string {
	if mapGet(j.node, "uses") != nil {
		return "" // reusable-workflow callers: TestSelfHosted_RunnerSelectionAndGuards
	}
	docker, why := needsDocker(j.node)
	if !docker {
		return ""
	}
	var sj shJob
	if err := j.node.Decode(&sj); err != nil {
		return "decode: " + err.Error()
	}
	v := strings.TrimSpace(sj.RunsOn.Value)
	if l, ok := dockerOnDinD[j.where()]; ok && v == l {
		return ""
	}
	if c, _ := classifyRunsOn(sj); c != runnerHosted {
		return "needs Docker (" + why + ") but runs-on " + v + " is not a GitHub-hosted literal"
	}
	if strings.Contains(v, "vars.CI_RUNNER") || strings.Contains(v, "llmsafespaces-home") {
		return "needs Docker (" + why + ") but runs-on reads the runner variable"
	}
	for l := range selfHostedLabels {
		if strings.Contains(v, l) {
			return "needs Docker (" + why + ") but runs-on names self-hosted " + l
		}
	}
	if routable[j.where()] {
		return "needs Docker (" + why + ") but is listed in heavyJobs/smallJobs"
	}
	return ""
}

func routableSet() map[string]bool {
	out := map[string]bool{}
	for _, j := range routableJobs() {
		out[j] = true
	}
	return out
}

// TestSelfHosted_DockerJobsNeverRoutable: every job that needs a Docker
// daemon runs on a literal GitHub-hosted label (or an all-hosted
// matrix), never on the runner variable or a self-hosted label.
func TestSelfHosted_DockerJobsNeverRoutable(t *testing.T) {
	routable := routableSet()
	n := 0
	for _, j := range loadJobNodes(t) {
		if d, _ := needsDocker(j.node); d {
			n++
		}
		if v := dockerRoutingViolation(j, routable); v != "" {
			t.Errorf("%s: %s", j.where(), v)
		}
	}
	t.Logf("%d jobs need Docker", n)
	if n < 40 {
		t.Fatalf("only %d Docker jobs detected — needsDocker is broken", n)
	}
}

// TestSelfHosted_DockerPinCatchesMutations: putting the shared
// expression on a services job, a kind job and a buildx job each reddens
// the pin.
func TestSelfHosted_DockerPinCatchesMutations(t *testing.T) {
	ex := trustedExprs(t)
	jobs := map[string]jobNode{}
	for _, j := range loadJobNodes(t) {
		jobs[j.where()] = j
	}
	for _, where := range []string{"ci.yml/sdk-canary", "us2-kind-integration.yml/us2-kind", "ci.yml/build-api"} {
		for _, expr := range []string{ex.runsOn, ex.runsOnSmall} {
			j, ok := jobs[where]
			if !ok {
				t.Fatalf("%s: job not found; update this mutation list", where)
			}
			var clone yaml.Node
			b, _ := yaml.Marshal(j.node)
			if err := yaml.Unmarshal(b, &clone); err != nil {
				t.Fatal(err)
			}
			mapGet(clone.Content[0], "runs-on").Value = expr
			if v := dockerRoutingViolation(jobNode{wf: j.wf, id: j.id, node: clone.Content[0]}, nil); v == "" {
				t.Errorf("%s: routing it to the runner variable is not caught", where)
			}
		}
	}
}

// TestSelfHosted_PredicateExcludesMergeGroup: merge_group is never
// trusted — its payload names none of the queued PRs' authors, and an
// approved fork PR can be queued. With the variable set, a merge group
// resolves to ubuntu-24.04 on both sets, whoever the actor is.
func TestSelfHosted_PredicateExcludesMergeGroup(t *testing.T) {
	ex := trustedExprs(t)
	for _, e := range []string{ex.runsOn, ex.runsOnSmall, ex.guard} {
		if strings.Contains(e, "merge_group") {
			t.Errorf("shared expression mentions merge_group: %s", e)
		}
	}
	for _, actor := range append(append([]string{}, pinnedTrustedActors...), "github-merge-queue[bot]", "collab") {
		ctx := trustRun{event: "merge_group", actor: actor, runner: testRunner}.ctx()
		for _, e := range []string{ex.runsOn, ex.runsOnSmall} {
			got, err := evalGHExpr(e, ctx)
			if err != nil {
				t.Fatal(err)
			}
			if got != "ubuntu-24.04" {
				t.Errorf("merge_group by %s resolves to %v, want ubuntu-24.04", actor, got)
			}
		}
	}
}

var rootNeedRes = []*regexp.Regexp{
	regexp.MustCompile(`\bsudo\b`),
	regexp.MustCompile(`--with-deps\b`),
	regexp.MustCompile(`/usr/local/bin\b`),
}

func rootViolations(job *yaml.Node) []string {
	var out []string
	for _, l := range runLines(job) {
		for _, re := range rootNeedRes {
			if re.MatchString(l) {
				out = append(out, strings.TrimSpace(l))
				break
			}
		}
	}
	return out
}

// TestSelfHosted_HomeJobsNeedNoRoot: the routable jobs' run: scripts
// never use sudo, `playwright install --with-deps` (sudo apt) or write
// /usr/local/bin — the home runner is uid 1001 with no_new_privs, so any
// of them fails only there. Root-only steps live in hosted jobs
// (ci.yml test-root-seams).
func TestSelfHosted_HomeJobsNeedNoRoot(t *testing.T) {
	routable := routableSet()
	seen := 0
	for _, j := range loadJobNodes(t) {
		if !routable[j.where()] {
			continue
		}
		seen++
		for _, v := range rootViolations(j.node) {
			t.Errorf("%s: needs root on a non-root runner: %s", j.where(), v)
		}
	}
	if seen != len(routable) {
		t.Errorf("found %d of %d routable jobs", seen, len(routable))
	}
	var mutated yaml.Node
	if err := yaml.Unmarshal([]byte("steps:\n  - run: |\n      # sudo in a comment is fine\n      sudo mv promtool /usr/local/bin/\n"), &mutated); err != nil {
		t.Fatal(err)
	}
	if got := rootViolations(mutated.Content[0]); len(got) != 1 {
		t.Errorf("mutation: rootViolations = %v, want exactly the sudo line", got)
	}
}

var (
	dockerModuleRe = regexp.MustCompile(`(?m)^\s*(?:require\s+)?(github\.com/testcontainers/|github\.com/ory/dockertest|github\.com/docker/docker\s|github\.com/moby/moby\s|github\.com/moby/moby/client|github\.com/fsouza/go-dockerclient)`)
	dockerExecRe   = regexp.MustCompile(`exec\.(?:Command(?:Context)?\((?:[^,()]*,\s*)?|LookPath\()"(docker|kind|podman)"|"DOCKER_HOST"`)
)

// TestSelfHosted_HeavyGoPackagesNeedNoDocker: test and test-full run
// ./..., so no Go test anywhere may need a Docker daemon: go.mod gains no
// testcontainers / dockertest / moby client, and no _test.go execs
// docker, kind or podman or reads DOCKER_HOST. A new Docker need then
// forces an explicit routing decision instead of failing only on the
// home runners.
func TestSelfHosted_HeavyGoPackagesNeedNoDocker(t *testing.T) {
	root := repoRoot(t)
	if m := dockerModuleRe.FindString(readFile(t, filepath.Join(root, "go.mod"))); m != "" {
		t.Errorf("go.mod requires a Docker client library (%s) — the routable Go suites must need no Docker daemon", strings.TrimSpace(m))
	}
	n := 0
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			switch d.Name() {
			case ".git", "node_modules", "vendor", "testdata":
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(p, "_test.go") || filepath.Base(p) == "home_runners_test.go" {
			return nil
		}
		n++
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		if m := dockerExecRe.Find(b); m != nil {
			rel, _ := filepath.Rel(root, p)
			t.Errorf("%s: %s — a Go test needing Docker cannot run on the home runners; route its package deliberately", rel, m)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if n < 100 {
		t.Fatalf("walked only %d _test.go files", n)
	}
	if !dockerExecRe.MatchString(`exec.Command("docker", "ps")`) || !dockerExecRe.MatchString(`exec.CommandContext(ctx, "kind", "create")`) || !dockerExecRe.MatchString(`os.Getenv("DOCKER_HOST")`) {
		t.Error("dockerExecRe misses a known Docker exec shape")
	}
}

// TestSelfHosted_LocalServicesReplaceServiceContainers: the PG/Redis
// suites get their databases from the local-services composite action
// (plain processes, no Docker), so they can move to the home runners at
// the flip; the ports and credentials match each job's env contract.
func TestSelfHosted_LocalServicesReplaceServiceContainers(t *testing.T) {
	jobs := map[string]jobNode{}
	for _, j := range loadJobNodes(t) {
		jobs[j.where()] = j
	}
	for where, want := range map[string][]string{
		"ci.yml/board-generation-suite":                   {`postgres-port: "5433"`, "postgres-user: postgres", "postgres-password: testpass", "postgres-db: llmsafespaces_test"},
		"secrets-integration.yml/pkg-secrets-integration": {`postgres-port: "5432"`, "postgres-user: llmsafespaces", "postgres-password: integration-test", "postgres-db: llmsafespaces", `redis: "true"`, `redis-port: "6379"`},
	} {
		j, ok := jobs[where]
		if !ok {
			t.Fatalf("%s: job not found", where)
		}
		if d, why := needsDocker(j.node); d {
			t.Errorf("%s: still needs Docker (%s)", where, why)
		}
		b, _ := yaml.Marshal(j.node)
		body := string(b)
		if !strings.Contains(body, "uses: ./.github/actions/local-services") {
			t.Errorf("%s: does not use ./.github/actions/local-services", where)
		}
		for _, w := range want {
			if !strings.Contains(body, w) {
				t.Errorf("%s: local-services input %q missing (the job's env contract)", where, w)
			}
		}
	}
	script := readFile(t, filepath.Join(repoRoot(t), ".github/actions/local-services/start.sh"))
	if dockerRunRe.MatchString(script) {
		t.Error("local-services/start.sh mentions a Docker tool — it must run without a daemon")
	}
}

// TestSelfHosted_RoutableDownloadsAuthenticatedOrCached: the envtest
// cache saves the directory setup-envtest writes (it did not, so every
// run re-downloaded), and flake-nightly fetches opencode through the API
// with the job token, cached per version — never an unauthenticated
// github.com release download from the shared home IP.
func TestSelfHosted_RoutableDownloadsAuthenticatedOrCached(t *testing.T) {
	root := repoRoot(t)
	env := readFile(t, filepath.Join(root, ".github/workflows/envtest.yml"))
	for _, w := range []string{`echo "dir=$HOME/envtest-binaries"`, "~/envtest-binaries", `--bin-dir "$BIN_DIR"`, "setup-envtest use 1.31.0"} {
		if !strings.Contains(env, w) {
			t.Errorf("envtest.yml: missing %q (cache path = setup-envtest --bin-dir, exact version)", w)
		}
	}
	flake := readFile(t, filepath.Join(root, ".github/workflows/flake-nightly.yml"))
	if regexp.MustCompile(`(?m)^[^#\n]*curl[^\n]*github\.com/anomalyco/opencode/releases/download`).MatchString(flake) {
		t.Error("flake-nightly.yml: opencode is fetched with an unauthenticated github.com download")
	}
	for _, w := range []string{"gh release download", "GH_TOKEN: ${{ github.token }}", "key: opencode-${{ steps.oc.outputs.version }}-linux-x64"} {
		if !strings.Contains(flake, w) {
			t.Errorf("flake-nightly.yml: missing %q", w)
		}
	}
}

// guardedLongHostedJobs are the pull_request-triggered jobs that must carry
// the shared trusted guard (hack/ci-trusted-actor.sh if), so an untrusted or
// fork PR can't start them. Pinned explicitly, so raising the threshold
// below can never silently drop one. Every job over longHostedJobMinutes
// must be listed here.
var guardedLongHostedJobs = map[string]bool{
	// 300m kind + gVisor spike. Its guard predates the hosted move; it
	// protected the privileged DinD pool and now protects the hosted queue.
	"shared-folder-spike.yml/shared-folder-spike": true,
}

// longHostedJobMinutes: above this timeout-minutes, a pull_request-triggered
// job must be guarded. The 60-180m PR lanes (pi-e2e, posture-gate,
// workspace-lifecycle, tlc, flake legs) have always run for every PR that
// touches their paths. Their fork exposure is unchanged by the home-runner
// routing, so they stay unguarded.
const longHostedJobMinutes = 180

func hasPullRequestTrigger(on yaml.Node) bool {
	switch on.Kind {
	case yaml.ScalarNode:
		return on.Value == "pull_request"
	case yaml.SequenceNode:
		for _, n := range on.Content {
			if n.Value == "pull_request" {
				return true
			}
		}
	case yaml.MappingNode:
		for i := 0; i < len(on.Content); i += 2 {
			if on.Content[i].Value == "pull_request" {
				return true
			}
		}
	}
	return false
}

// TestSelfHosted_LongHostedJobsGuardUntrustedPRs: a pull_request-triggered
// job running longer than longHostedJobMinutes, or listed in
// guardedLongHostedJobs, gates `if:` on exactly the shared trusted predicate.
// Its untrusted runs are then skipped rather than queued for hours on the
// hosted runners that every required lane shares.
func TestSelfHosted_LongHostedJobsGuardUntrustedPRs(t *testing.T) {
	ex := trustedExprs(t)
	seen := map[string]bool{}
	for _, w := range loadAllWorkflows(t) {
		if !hasPullRequestTrigger(w.wf.On) {
			continue
		}
		var doc yaml.Node
		if err := yaml.Unmarshal([]byte(w.raw), &doc); err != nil {
			t.Fatal(err)
		}
		jobs := mapGet(doc.Content[0], "jobs")
		for i := 0; jobs != nil && i+1 < len(jobs.Content); i += 2 {
			id, j := jobs.Content[i].Value, jobs.Content[i+1]
			where := w.name + "/" + id
			minutes := 0
			if tm := mapGet(j, "timeout-minutes"); tm != nil {
				if _, err := fmt.Sscanf(tm.Value, "%d", &minutes); err != nil {
					minutes = 0
				}
			}
			long := minutes > longHostedJobMinutes
			if !long && !guardedLongHostedJobs[where] {
				continue
			}
			seen[where] = true
			if long && !guardedLongHostedJobs[where] {
				t.Errorf("%s: %dm pull_request job is not in guardedLongHostedJobs — add it with the shared guard", where, minutes)
			}
			ifNode := mapGet(j, "if")
			got := ""
			if ifNode != nil {
				got = strings.TrimSpace(ifNode.Value)
			}
			if got != ex.guard {
				t.Errorf("%s: long pull_request-triggered job must gate `if:` on exactly the shared trusted predicate (`%s if`); got %q", where, trustedActorScript, got)
			}
		}
	}
	for where := range guardedLongHostedJobs {
		if !seen[where] {
			t.Errorf("%s: listed in guardedLongHostedJobs but not found as a pull_request-triggered job", where)
		}
	}
}
