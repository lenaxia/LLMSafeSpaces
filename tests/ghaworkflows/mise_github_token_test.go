// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package ghaworkflows

// mise_github_token_test.go — every CI image build of a Dockerfile that
// runs `mise install` must hand the workflow's GITHUB_TOKEN to BuildKit as
// the secret `github_token`. mise calls the GitHub API (release lookup +
// attestation verification); unauthenticated that is 60 requests/hour PER
// EGRESS IP, and the self-hosted runners share two NAT IPs — kind lanes
// died in "Build and load images" with `403 Forbidden: API rate limit
// exceeded`. Three properties:
//
//  1. docker/build-push-action steps building a mise Dockerfile carry
//     `secrets: github_token=${{ secrets.GITHUB_TOKEN }}`.
//  2. `docker build` / `docker buildx build` of a mise Dockerfile — in a
//     workflow run: block, or in a repo script a workflow step runs —
//     carries `--secret id=github_token,env=GITHUB_TOKEN`, and the step
//     (or its job / the workflow) maps GITHUB_TOKEN to
//     ${{ secrets.GITHUB_TOKEN }} so the env source is non-empty.
//     A script whose build target comes from a manifest (the ClamAV
//     scan's `scan.sh build-images` over hack/malware-scan/images.tsv) is
//     listed in manifestBuilds and held to the same rule.
//  3. The token never travels as a build arg (that would bake it into the
//     image history). The Dockerfile side — secret mount only, never
//     ARG/ENV — is pinned by local/runtime_dockerfiles_test.go.

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

const (
	miseSecretFlag   = "--secret id=github_token,env=GITHUB_TOKEN"
	miseSecretAction = "github_token=${{ secrets.GITHUB_TOKEN }}"
	miseTokenEnvExpr = "${{ secrets.GITHUB_TOKEN }}"
)

type miseStep struct {
	Name string            `yaml:"name"`
	Uses string            `yaml:"uses"`
	Run  string            `yaml:"run"`
	With map[string]any    `yaml:"with"`
	Env  map[string]string `yaml:"env"`
}

type miseWorkflow struct {
	Env  map[string]string `yaml:"env"`
	Jobs map[string]struct {
		Env   map[string]string `yaml:"env"`
		Steps []miseStep        `yaml:"steps"`
	} `yaml:"jobs"`
}

// miseDockerfiles returns every repo Dockerfile (relative, slash form)
// whose instructions run `mise install`. Prose trees are skipped.
func miseDockerfiles(t *testing.T) map[string]bool {
	t.Helper()
	root := repoRoot(t)
	skip := map[string]bool{".git": true, "node_modules": true, "design": true, "worklogs": true, "vendor": true}
	out := map[string]bool{}
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if skip[d.Name()] {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasPrefix(d.Name(), "Dockerfile") {
			return nil
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		for _, ln := range strings.Split(string(b), "\n") {
			if s := strings.TrimSpace(ln); !strings.HasPrefix(s, "#") && strings.Contains(s, "mise install") {
				rel, _ := filepath.Rel(root, p)
				out[filepath.ToSlash(rel)] = true
				break
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if !out["runtimes/base/Dockerfile"] {
		t.Fatalf("detector broken: runtimes/base/Dockerfile runs mise install but was not found (got %v)", out)
	}
	return out
}

// logicalLines joins backslash continuations and drops shell comments.
func logicalLines(body string) []string {
	var out []string
	var cur strings.Builder
	for _, ln := range strings.Split(body, "\n") {
		s := strings.TrimSpace(ln)
		if strings.HasPrefix(s, "#") && cur.Len() == 0 {
			continue
		}
		if strings.HasSuffix(s, "\\") {
			cur.WriteString(strings.TrimSuffix(s, "\\"))
			cur.WriteString(" ")
			continue
		}
		cur.WriteString(s)
		out = append(out, cur.String())
		cur.Reset()
	}
	if cur.Len() > 0 {
		out = append(out, cur.String())
	}
	return out
}

var (
	dockerBuildRe = regexp.MustCompile(`\bdocker\s+(?:buildx\s+)?build\b`)
	dockerFileRe  = regexp.MustCompile(`(?:-f|--file)[\s=]+["']?([^\s"']+)`)
	// A script the step EXECUTES: the path in command position
	// (`bash x.sh`, `./x.sh`, bare `x.sh`) — not a sed/grep argument.
	scriptRefRe = regexp.MustCompile(`(?m)^\s*(?:(?:bash|sh)\s+|\./)?((?:hack|scripts|local)/[A-Za-z0-9._/-]+\.sh)\b`)
)

func normPath(p string) string { return strings.TrimPrefix(filepath.ToSlash(p), "./") }

// manifestBuild is a script subcommand whose `docker build -f` target
// comes from a manifest, not a literal path (so miseBuildLines cannot see
// it): the build is of every Dockerfile the manifest's dockerfile column
// lists.
type manifestBuild struct {
	script, subcommand, manifest string
	column                       int // 0-based tab-separated column holding the Dockerfile path
}

// manifestBuilds: the ClamAV build-input scan builds the runtime images
// listed in hack/malware-scan/images.tsv (name, context, dockerfile).
var manifestBuilds = []manifestBuild{
	{"hack/malware-scan/scan.sh", "build-images", "hack/malware-scan/images.tsv", 2},
}

// manifestBuildsMise reports whether mb's manifest lists a mise Dockerfile.
func manifestBuildsMise(t *testing.T, mb manifestBuild, mise map[string]bool) bool {
	t.Helper()
	rows := 0
	found := false
	for _, ln := range strings.Split(readFile(t, filepath.Join(repoRoot(t), mb.manifest)), "\n") {
		if ln == "" || strings.HasPrefix(ln, "#") {
			continue
		}
		c := strings.Split(ln, "\t")
		if len(c) <= mb.column {
			t.Fatalf("%s: %q has no column %d", mb.manifest, ln, mb.column)
		}
		rows++
		if mise[normPath(c[mb.column])] {
			found = true
		}
	}
	if rows == 0 {
		t.Fatalf("%s: no rows — manifestBuilds entry is stale", mb.manifest)
	}
	return found
}

// manifestBuildLines: every docker-build line in the manifest-driven
// script (they all build manifest rows).
func manifestBuildLines(t *testing.T, mb manifestBuild) []string {
	t.Helper()
	var out []string
	for _, ln := range logicalLines(readFile(t, filepath.Join(repoRoot(t), mb.script))) {
		if dockerBuildRe.MatchString(ln) {
			out = append(out, ln)
		}
	}
	if len(out) == 0 {
		t.Fatalf("%s: no docker build line — manifestBuilds entry is stale", mb.script)
	}
	return out
}

// miseBuildLines returns the docker-build command lines in body whose -f
// target is a mise Dockerfile.
func miseBuildLines(body string, mise map[string]bool) []string {
	var hits []string
	for _, ln := range logicalLines(body) {
		if !dockerBuildRe.MatchString(ln) {
			continue
		}
		m := dockerFileRe.FindStringSubmatch(ln)
		if m != nil && mise[normPath(m[1])] {
			hits = append(hits, ln)
		}
	}
	return hits
}

func tokenEnvMapped(envs ...map[string]string) bool {
	for _, e := range envs {
		if strings.TrimSpace(e["GITHUB_TOKEN"]) == miseTokenEnvExpr {
			return true
		}
	}
	return false
}

func TestMiseImageBuilds_PassGitHubTokenSecret(t *testing.T) {
	root := repoRoot(t)
	mise := miseDockerfiles(t)
	covered := map[string]int{}
	for _, f := range workflowYAMLs(t) {
		name := filepath.Base(f)
		var w miseWorkflow
		if err := yaml.Unmarshal([]byte(readFile(t, f)), &w); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		for jobID, job := range w.Jobs {
			for i, st := range job.Steps {
				where := name + "/" + jobID + "/step[" + st.Name + "#" + strconv.Itoa(i) + "]"
				if strings.HasPrefix(st.Uses, "docker/build-push-action@") {
					file, _ := st.With["file"].(string)
					if file == "" {
						ctx, _ := st.With["context"].(string)
						file = filepath.Join(ctx, "Dockerfile")
					}
					if mise[normPath(file)] {
						covered[name]++
						secrets, _ := st.With["secrets"].(string)
						found := false
						for _, ln := range strings.Split(secrets, "\n") {
							if strings.TrimSpace(ln) == miseSecretAction {
								found = true
							}
						}
						if !found {
							t.Errorf("%s: build-push-action builds %s (runs mise) without `secrets: %s` — mise's GitHub API calls go unauthenticated and hit the shared-NAT rate limit", where, file, miseSecretAction)
						}
					}
				}
				if st.Run == "" {
					continue
				}
				needEnv := false
				for _, ln := range miseBuildLines(st.Run, mise) {
					covered[name]++
					needEnv = true
					if !strings.Contains(ln, miseSecretFlag) {
						t.Errorf("%s: mise Dockerfile build lacks %q: %s", where, miseSecretFlag, ln)
					}
				}
				for _, m := range scriptRefRe.FindAllStringSubmatch(st.Run, -1) {
					b, err := os.ReadFile(filepath.Join(root, m[1]))
					if err != nil {
						continue
					}
					if lines := miseBuildLines(string(b), mise); len(lines) > 0 {
						covered[name]++
						needEnv = true
					}
				}
				for _, mb := range manifestBuilds {
					if !regexp.MustCompile(regexp.QuoteMeta(mb.script) + `\s+` + regexp.QuoteMeta(mb.subcommand) + `\b`).MatchString(st.Run) {
						continue
					}
					if !manifestBuildsMise(t, mb, mise) {
						continue
					}
					covered[name]++
					needEnv = true
					for _, ln := range manifestBuildLines(t, mb) {
						if !strings.Contains(ln, miseSecretFlag) {
							t.Errorf("%s: %s %s builds %s rows (a mise Dockerfile among them) without %q: %s", where, mb.script, mb.subcommand, mb.manifest, miseSecretFlag, ln)
						}
					}
				}
				if needEnv && !tokenEnvMapped(st.Env, job.Env, w.Env) {
					t.Errorf("%s: builds a mise Dockerfile but GITHUB_TOKEN is not mapped to %s in step/job/workflow env — the secret's env source would be empty", where, miseTokenEnvExpr)
				}
			}
		}
	}

	// Every CI lane known to build the runtime image must be detected —
	// a detector regression must not pass silently.
	for _, wf := range []string{
		"ci.yml", "base-image.yml", "posture-gate.yml", "e2e-nightly.yml", "pi-e2e.yml",
		"us-70-delivery-pool.yml", "e2e-attachments-single-container.yml",
		"workspace-lifecycle-integration.yml", "us2-kind-integration.yml", "s5-overlay-validation.yml",
		"malware-scan-run.yml",
	} {
		if covered[wf] == 0 {
			t.Errorf("%s: no mise-Dockerfile build detected — the pin's detector (or the workflow) drifted", wf)
		}
	}
}

// TestMiseImageBuilds_ScriptsPassGitHubTokenSecret: every repo script that
// builds a mise Dockerfile passes the secret (a script run from a workflow
// or by hand; an unset GITHUB_TOKEN yields an empty secret, which the
// Dockerfile treats as unauthenticated).
func TestMiseImageBuilds_ScriptsPassGitHubTokenSecret(t *testing.T) {
	root := repoRoot(t)
	mise := miseDockerfiles(t)
	var scripts []string
	for _, dir := range []string{"hack", "scripts", "local"} {
		_ = filepath.WalkDir(filepath.Join(root, dir), func(p string, d fs.DirEntry, err error) error {
			if err == nil && !d.IsDir() && strings.HasSuffix(p, ".sh") {
				scripts = append(scripts, p)
			}
			return nil
		})
	}
	sort.Strings(scripts)
	hits := 0
	for _, p := range scripts {
		rel, _ := filepath.Rel(root, p)
		for _, ln := range miseBuildLines(readFile(t, p), mise) {
			hits++
			if !strings.Contains(ln, miseSecretFlag) {
				t.Errorf("%s: mise Dockerfile build lacks %q: %s", rel, miseSecretFlag, ln)
			}
		}
	}
	for _, mb := range manifestBuilds {
		if !manifestBuildsMise(t, mb, mise) {
			continue
		}
		for _, ln := range manifestBuildLines(t, mb) {
			hits++
			if !strings.Contains(ln, miseSecretFlag) {
				t.Errorf("%s: manifest-driven build (%s) of a mise Dockerfile lacks %q: %s", mb.script, mb.manifest, miseSecretFlag, ln)
			}
		}
	}
	if hits < 4 {
		t.Fatalf("detected %d script builds of mise Dockerfiles, want >= 4 (us2-kind, workspace-lifecycle, s5-overlay, bootstrap) — detector drifted", hits)
	}
}

// TestMiseImageBuilds_NoTokenBuildArg: a build arg lands in the image
// history (`docker history`), so the token must never travel as one.
func TestMiseImageBuilds_NoTokenBuildArg(t *testing.T) {
	root := repoRoot(t)
	tokenArgRe := regexp.MustCompile(`(?i)--build-arg[\s=]+["']?[A-Z_]*TOKEN`)
	files := workflowYAMLs(t)
	for _, dir := range []string{"hack", "scripts", "local"} {
		_ = filepath.WalkDir(filepath.Join(root, dir), func(p string, d fs.DirEntry, err error) error {
			if err == nil && !d.IsDir() && strings.HasSuffix(p, ".sh") {
				files = append(files, p)
			}
			return nil
		})
	}
	for _, f := range files {
		rel, _ := filepath.Rel(root, f)
		for i, ln := range strings.Split(readFile(t, f), "\n") {
			if tokenArgRe.MatchString(ln) {
				t.Errorf("%s:%d: token passed as a build arg (baked into image history): %s", rel, i+1, strings.TrimSpace(ln))
			}
		}
		var w miseWorkflow
		if strings.HasSuffix(f, ".yml") && yaml.Unmarshal([]byte(readFile(t, f)), &w) == nil {
			for jobID, job := range w.Jobs {
				for _, st := range job.Steps {
					if ba, _ := st.With["build-args"].(string); strings.Contains(strings.ToUpper(ba), "TOKEN") {
						t.Errorf("%s/%s: build-push-action build-args carries a token (baked into image history)", rel, jobID)
					}
				}
			}
		}
	}
}
