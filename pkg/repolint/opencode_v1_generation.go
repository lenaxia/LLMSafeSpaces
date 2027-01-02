// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package repolint

import (
	"bufio"
	"bytes"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// OpencodeV1GenerationReport lists resurrections of the removed opencode
// 1.x generation branches (tsk-daring-council-greets).
type OpencodeV1GenerationReport struct {
	Violations []string
}

func (r OpencodeV1GenerationReport) OK() bool { return len(r.Violations) == 0 }

func (r OpencodeV1GenerationReport) String() string {
	if r.OK() {
		return "ok: no opencode 1.x generation branches, fixtures or pins"
	}
	var b strings.Builder
	b.WriteString("opencode 1.x generation branches present (1.x support was removed: agentd refuses a 1.x server at boot and the API refuses it at resolve; there is no generation to dispatch on):\n")
	for _, v := range r.Violations {
		fmt.Fprintf(&b, "  - %s\n", v)
	}
	b.WriteString("CHANGELOG.md and the historical worklogs/, design/ and reports/ trees are exempt.\n")
	return b.String()
}

// opencodeV1DispatchIdentifiers are the deleted generation-dispatch
// identifiers. The names are split so this file does not match itself.
var opencodeV1DispatchIdentifiers = []string{
	"isV2" + "Server",
	"serverGeneration" + "V2",
	"WithServer" + "Generation",
	"PinServer" + "Generation",
	"withServer" + "Generation",
	"agentdServer" + "Generation",
	"ocAsk" + "Generation",
	"pinServerGeneration" + "WhenKnown",
	"reverifyServerGeneration" + "WhileV1",
	"resolveServer" + "Generation",
	"OPENCODE_V1" + "_BINARY",
}

// opencodeV1FixtureDir is where the 1.x wire fixtures lived.
const opencodeV1FixtureDir = "pkg/agent/opencode/"

// opencodeV1FixtureVersion marks a 1.x capture in a fixture filename
// (a 1_<minor>_<patch> version marker: 1_15_12, 1_18_35, 1_19_5, …).
var opencodeV1FixtureVersion = regexp.MustCompile(`(^|[^0-9])1_[0-9]+_[0-9]+`)

// opencodeV1DeletedFixtures are the unversioned 1.x recordings (the
// GET /provider and GET /config/providers captures) deleted with 1.x.
var opencodeV1DeletedFixtures = []string{
	"opencode-provider-" + "recorded.json",
	"opencode-config-providers-" + "recorded.json",
}

// opencodeV1FixtureAllowlist are the 1.x-captured fixtures kept because
// they pin a shape 2.x production code still parses: the V2 message
// store history (GET /api/session/{id}/message), first captured on
// 1.18.15 and read unchanged by the 2.x history arm.
var opencodeV1FixtureAllowlist = []string{
	"pkg/agent/opencode/testdata/v2_messages_" + "1_18_15.json",
}

// opencodeV1WorkflowVersion is the 1.x pin prefix a workflow must not
// carry next to a version key.
var opencodeV1WorkflowVersion = "1" + ".18."

var opencodeV1ExemptDirs = []string{
	"worklogs",
	"design",
	"reports",
}

var opencodeV1ExemptFiles = []string{
	"CHANGELOG.md",
	"pkg/repolint/opencode_v1_generation.go",
	"pkg/repolint/opencode_v1_generation_test.go",
}

// OpencodeV1GenerationCheck fails when the repository reintroduces an
// opencode 1.x generation branch: a deleted dispatch identifier in
// non-test Go code, a 1.x fixture file under pkg/agent/opencode, or a
// workflow line pinning a 1.18.x opencode version.
func OpencodeV1GenerationCheck(root string) (OpencodeV1GenerationReport, error) {
	var violations []string
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			name := d.Name()
			if name == ".git" || name == "vendor" || name == "node_modules" || name == "dist" {
				return filepath.SkipDir
			}
			if path != root {
				for _, ex := range opencodeV1ExemptDirs {
					if name == ex {
						return filepath.SkipDir
					}
				}
			}
			return nil
		}
		if !d.Type().IsRegular() {
			return nil
		}
		rel, rErr := filepath.Rel(root, path)
		if rErr != nil {
			return rErr
		}
		rel = filepath.ToSlash(rel)
		for _, ex := range opencodeV1ExemptFiles {
			if rel == ex {
				return nil
			}
		}

		if strings.HasPrefix(rel, opencodeV1FixtureDir) && strings.Contains(rel, "/testdata/") &&
			opencodeV1FixtureName(d.Name()) && !opencodeV1FixtureAllowed(rel) {
			violations = append(violations, fmt.Sprintf("%s: 1.x fixture", rel))
		}

		isGo := strings.HasSuffix(rel, ".go") && !strings.HasSuffix(rel, "_test.go")
		isWorkflow := strings.HasPrefix(rel, ".github/workflows/") &&
			(strings.HasSuffix(rel, ".yml") || strings.HasSuffix(rel, ".yaml"))
		if !isGo && !isWorkflow {
			return nil
		}
		data, rErr := os.ReadFile(path) //nolint:gosec // G122: repo-rooted lint scan (same trust domain as retired_delivery_flags.go's read)
		if rErr != nil {
			return rErr
		}
		if isGo {
			for _, id := range opencodeV1DispatchIdentifiers {
				if bytes.Contains(data, []byte(id)) {
					violations = append(violations, fmt.Sprintf("%s: %s", rel, id))
				}
			}
			return nil
		}
		sc := bufio.NewScanner(bytes.NewReader(data))
		sc.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
		for n := 1; sc.Scan(); n++ {
			line := sc.Text()
			if strings.Contains(line, opencodeV1WorkflowVersion) && strings.Contains(strings.ToLower(line), "version") {
				violations = append(violations, fmt.Sprintf("%s:%d: opencode %sx version pin", rel, n, opencodeV1WorkflowVersion))
			}
		}
		return sc.Err()
	})
	if err != nil {
		return OpencodeV1GenerationReport{}, fmt.Errorf("walk %s: %w", root, err)
	}
	return OpencodeV1GenerationReport{Violations: violations}, nil
}

func opencodeV1FixtureAllowed(rel string) bool {
	for _, a := range opencodeV1FixtureAllowlist {
		if rel == a {
			return true
		}
	}
	return false
}

// opencodeV1FixtureName reports whether a fixture filename is a 1.x
// capture: a 1.x version marker, or one of the deleted 1.x recordings.
func opencodeV1FixtureName(name string) bool {
	if opencodeV1FixtureVersion.MatchString(name) {
		return true
	}
	for _, n := range opencodeV1DeletedFixtures {
		if name == n {
			return true
		}
	}
	return false
}
