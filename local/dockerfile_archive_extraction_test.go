// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package local

// dockerfile_archive_extraction_test.go: every Dockerfile that unpacks a
// third-party archive must extract only what the build needs, named by an
// explicit member (include) list or an explicit --exclude / -x list.
//
// Why: GuardDuty malware protection scanned a CI node and flagged
// pi-1.10.0/apps/p4-windows/tools/ui-test.ps1 (Generic.PWSH.Downloader), an
// unmodified upstream file that runtimes/pi/Dockerfile's build stage had
// unpacked along with the rest of the pi monorepo. The incident became a
// SOC Sev-2 ticket and an AttackSequence:EKS/CompromisedCluster finding
// (docs/security/guardduty-risk-registry.md). A bare `tar -xf archive` or
// `unzip archive` puts every file upstream ships onto the build node, so
// this pin rejects the bare form everywhere.

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// extraction is one tar/unzip invocation found in a Dockerfile RUN.
type extraction struct {
	file string
	cmd  string
	tool string
	// listed: the invocation names members to extract, or excludes some.
	listed bool
	// excludeOnly: listed by --exclude alone (no member names), so every
	// file upstream adds later still lands unless excluded.
	excludeOnly bool
}

// dockerfileRuns returns the RUN instructions of a Dockerfile with
// continuations joined and in-RUN comment lines dropped (BuildKit strips
// them too).
func dockerfileRuns(doc string) []string {
	var runs []string
	var cur []string
	in := false
	for _, ln := range strings.Split(doc, "\n") {
		trim := strings.TrimSpace(ln)
		if !in {
			if !strings.HasPrefix(strings.ToUpper(trim), "RUN ") {
				continue
			}
			in = true
			trim = strings.TrimSpace(trim[4:])
		} else if strings.HasPrefix(trim, "#") {
			continue
		}
		cont := strings.HasSuffix(trim, "\\")
		cur = append(cur, strings.TrimSuffix(trim, "\\"))
		if !cont {
			runs = append(runs, strings.Join(cur, " "))
			cur, in = nil, false
		}
	}
	if len(cur) > 0 {
		runs = append(runs, strings.Join(cur, " "))
	}
	return runs
}

// shellWords splits a shell fragment into words and command separators
// (";", "&&", "||", "|"), honoring single and double quotes. It is a
// deliberately small lexer: enough for the fetch/extract lines in our
// Dockerfiles, not a shell.
func shellWords(s string) []string {
	var out []string
	var b strings.Builder
	has := false
	flush := func() {
		if has {
			out = append(out, b.String())
			b.Reset()
			has = false
		}
	}
	var quote byte
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case quote != 0:
			if c == quote {
				quote = 0
			} else {
				b.WriteByte(c)
			}
		case c == '\'' || c == '"':
			quote = c
			has = true
		case c == ' ' || c == '\t':
			flush()
		case c == ';':
			flush()
			out = append(out, ";")
		case c == '&' && i+1 < len(s) && s[i+1] == '&':
			flush()
			out = append(out, "&&")
			i++
		case c == '|' && i+1 < len(s) && s[i+1] == '|':
			flush()
			out = append(out, "||")
			i++
		case c == '|':
			flush()
			out = append(out, "|")
		default:
			b.WriteByte(c)
			has = true
		}
	}
	flush()
	return out
}

func isSep(w string) bool { return w == ";" || w == "&&" || w == "||" || w == "|" }

// commands splits a RUN into simple commands, dropping leading shell
// keywords (then/do/else) so `if ...; then tar -xf x; fi` still yields
// the tar command.
func commands(run string) [][]string {
	var out [][]string
	var cur []string
	for _, w := range shellWords(run) {
		if isSep(w) {
			if len(cur) > 0 {
				out = append(out, cur)
			}
			cur = nil
			continue
		}
		if len(cur) == 0 && (w == "then" || w == "do" || w == "else" || w == "{" || w == "(") {
			continue
		}
		cur = append(cur, w)
	}
	if len(cur) > 0 {
		out = append(out, cur)
	}
	return out
}

// tarArgOpts take their value as the next word.
var tarArgOpts = map[string]bool{
	"-C": true, "--directory": true, "-f": true, "--file": true,
	"--exclude": true, "-X": true, "--exclude-from": true,
	"-T": true, "--files-from": true, "--owner": true, "--group": true,
	"--mode": true, "--transform": true, "--xform": true, "--strip-components": true,
}

// tarListOpts make an extraction explicit on their own.
var tarListOpts = map[string]bool{
	"--exclude": true, "-X": true, "--exclude-from": true, "-T": true, "--files-from": true,
}

// parseTar reports whether words (starting at "tar") is an extraction and
// whether it is explicit.
func parseTar(words []string) (extract, listed, excludeOnly bool) {
	args := words[1:]
	members := 0
	includes := false
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "--extract" || a == "--get":
			extract = true
		case strings.HasPrefix(a, "--"):
			name := a
			if eq := strings.IndexByte(a, '='); eq >= 0 {
				name = a[:eq]
				if tarListOpts[name] {
					listed = true
				}
				continue
			}
			if tarListOpts[name] {
				listed = true
			}
			if tarArgOpts[name] {
				i++
			}
		case strings.HasPrefix(a, "-") && len(a) > 1:
			// Bundled short options: -xzf FILE. An option letter that takes
			// an argument consumes the next word (f, C, X, T).
			for _, c := range a[1:] {
				switch c {
				case 'x':
					extract = true
				case 'X', 'T':
					listed = true
					includes = includes || c == 'T'
					i++
				case 'f', 'C':
					i++
				}
			}
		case i == 0 && !strings.Contains(a, "/") && regexp.MustCompile(`^[a-zA-Z]+$`).MatchString(a):
			// Old-style bundle without a dash: `tar xzf FILE`.
			for _, c := range a {
				switch c {
				case 'x':
					extract = true
				case 'f', 'C', 'X', 'T':
					if c == 'X' || c == 'T' {
						listed = true
					}
					i++
				}
			}
		default:
			members++
		}
	}
	for _, a := range args {
		if a == "--files-from" || strings.HasPrefix(a, "--files-from=") {
			includes = true
		}
	}
	return extract, listed || members > 0, listed && members == 0 && !includes
}

// parseUnzip: `unzip [opts] ZIP [members...] [-x excludes...] [-d dir]`.
func parseUnzip(words []string) (listed, excludeOnly bool) {
	zip, members, excl := false, 0, false
	for i := 1; i < len(words); i++ {
		a := words[i]
		switch {
		case a == "-d":
			i++
		case a == "-x":
			excl = true
			i = len(words)
		case strings.HasPrefix(a, "-"):
		case !zip:
			zip = true
		default:
			members++
		}
	}
	return members > 0 || excl, excl && members == 0
}

// findExtractions returns every archive extraction in a Dockerfile.
func findExtractions(file, doc string) []extraction {
	var out []extraction
	for _, run := range dockerfileRuns(doc) {
		for _, cmd := range commands(run) {
			// Skip leading VAR=value assignments and sudo/exec wrappers.
			for len(cmd) > 0 && (strings.Contains(cmd[0], "=") && !strings.HasPrefix(cmd[0], "-") || cmd[0] == "sudo" || cmd[0] == "exec") {
				cmd = cmd[1:]
			}
			if len(cmd) == 0 {
				continue
			}
			tool := filepath.Base(cmd[0])
			switch tool {
			case "tar", "bsdtar", "gtar":
				if ext, listed, excl := parseTar(cmd); ext {
					out = append(out, extraction{file, strings.Join(cmd, " "), tool, listed, excl})
				}
			case "unzip":
				listed, excl := parseUnzip(cmd)
				out = append(out, extraction{file, strings.Join(cmd, " "), tool, listed, excl})
			case "7z", "7za", "bunzip2", "unxz", "gunzip", "cpio", "ar", "jar":
				// Not understood by this pin: adding one is a deliberate edit
				// here (with the registry entry), never a silent pass.
				out = append(out, extraction{file, strings.Join(cmd, " "), tool, false, false})
			}
		}
	}
	return out
}

// windowsExts: what an exclusion-only extraction must always exclude.
var windowsExts = []string{"ps1", "bat", "cmd", "exe", "dll", "vbs", "msi"}

func repoDockerfiles(t *testing.T) []string {
	t.Helper()
	out, err := exec.Command("git", "-C", "..", "ls-files", "--", "*Dockerfile*", "**/Dockerfile*").Output()
	if err != nil {
		t.Skipf("git ls-files unavailable: %v", err)
	}
	var files []string
	seen := map[string]bool{}
	for _, f := range strings.Fields(string(out)) {
		if seen[f] || strings.HasSuffix(f, ".md") || strings.HasSuffix(f, ".go") || strings.HasSuffix(f, ".dockerignore") {
			continue
		}
		seen[f] = true
		files = append(files, f)
	}
	if len(files) == 0 {
		t.Fatal("no Dockerfiles found — the pin is not looking at the repo")
	}
	return files
}

func TestDockerfileArchiveExtraction_ExplicitLists(t *testing.T) {
	total := 0
	for _, f := range repoDockerfiles(t) {
		raw, err := os.ReadFile(filepath.Join("..", f))
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range findExtractions(f, string(raw)) {
			total++
			if e.excludeOnly {
				for _, ext := range windowsExts {
					if !strings.Contains(e.cmd, "*."+ext) {
						t.Errorf("%s: `%s` extracts by exclusion only, so it must also exclude '*.%s' (Windows scripts/binaries: the GuardDuty Generic.PWSH.Downloader class)", e.file, e.cmd, ext)
					}
				}
			}
			if !e.listed {
				t.Errorf("%s: `%s` extracts a whole third-party archive — name the members the build needs, or --exclude (tar) / -x (unzip) what it does not (docs/security/guardduty-risk-registry.md, the p4-windows ui-test.ps1 incident)", e.file, e.cmd)
			}
		}
	}
	// The runtime and runner Dockerfiles extract pi, bun, opencode, gh,
	// mise, awscli, node, helm and protoc. Zero hits means the parser went
	// blind, not that the repo stopped extracting.
	if total < 9 {
		t.Fatalf("found only %d archive extractions across the Dockerfiles; the parser has lost track of them", total)
	}
}

// TestDockerfileArchiveExtraction_RunnerImageNodeSkipsWindowsShims: the CI
// runner image's node tarball carries 35 corepack/npm .ps1/.cmd shims
// (found by the malware scan's Windows-file report); the extraction onto
// the runner image must exclude them.
func TestDockerfileArchiveExtraction_RunnerImageNodeSkipsWindowsShims(t *testing.T) {
	raw, err := os.ReadFile("../.github/ci-runner-image/Dockerfile")
	if err != nil {
		t.Fatal(err)
	}
	var node *extraction
	for _, e := range findExtractions(".github/ci-runner-image/Dockerfile", string(raw)) {
		if strings.Contains(e.cmd, "node.tar.xz") {
			e := e
			node = &e
		}
	}
	if node == nil {
		t.Fatal("the node tarball extraction is gone from .github/ci-runner-image/Dockerfile — re-point this pin")
	}
	for _, ext := range windowsExts {
		if !strings.Contains(node.cmd, "--exclude=*."+ext) {
			t.Errorf("runner-image node extraction must --exclude='*.%s': %s", ext, node.cmd)
		}
	}
}

// TestDockerfileArchiveExtraction_PiSourceExcludesNonLinuxTrees pins the
// incident's own fix: the pi source archive is sha256-verified, then
// extracted without the Windows/macOS app trees, the non-Linux native
// prebuilds and any Windows-script extension, and the extracted tree is
// checked for Windows files.
func TestDockerfileArchiveExtraction_PiSourceExcludesNonLinuxTrees(t *testing.T) {
	raw, err := os.ReadFile("../runtimes/pi/Dockerfile")
	if err != nil {
		t.Fatal(err)
	}
	doc := string(raw)
	for _, want := range []string{
		`echo "${PI_SOURCE_SHA256}  /tmp/pi-source.tar.gz" | sha256sum -c -`,
		`--exclude='pi-*/apps/p4-windows'`,
		`--exclude='pi-*/apps/p4-mac'`,
		`--exclude='pi-*/apps/p2-mac'`,
		`--exclude='pi-*/packages/tui/native/win32'`,
		`--exclude='pi-*/packages/tui/native/darwin'`,
		`--exclude='*.ps1'`, `--exclude='*.bat'`, `--exclude='*.cmd'`, `--exclude='*.exe'`,
		`--exclude='*.dll'`, `--exclude='*.vbs'`, `--exclude='*.msi'`,
		`rm -f /tmp/pi-source.tar.gz`,
		`FATAL: Windows scripts/binaries extracted from the pi source archive`,
	} {
		if !strings.Contains(doc, want) {
			t.Errorf("runtimes/pi/Dockerfile lost %q", want)
		}
	}
	verify := strings.Index(doc, "sha256sum -c -")
	extract := strings.Index(doc, "tar -xzf /tmp/pi-source.tar.gz")
	if verify < 0 || extract < 0 || verify > extract {
		t.Error("runtimes/pi/Dockerfile must verify the source archive's sha256 before extracting it")
	}
}

// TestDockerfileArchiveExtraction_ParserCatchesBareForms: the pin's
// parser on known shapes, so a lexer regression cannot silently pass the
// bare form that caused the incident.
func TestDockerfileArchiveExtraction_ParserCatchesBareForms(t *testing.T) {
	cases := []struct {
		name        string
		run         string
		n           int
		listed      bool
		excludeOnly bool
	}{
		{"incident form", `RUN set -eux; mkdir -p /src; tar -xzf /tmp/pi-source.tar.gz -C /src`, 1, false, false},
		{"old-style bundle", `RUN tar xzf /tmp/a.tgz -C /out`, 1, false, false},
		{"long extract", `RUN tar --extract --gzip --file=/tmp/a.tgz --directory=/out`, 1, false, false},
		{"curl pipe", `RUN curl -fsSL https://x/a.tgz | tar -xz -C /usr/local`, 1, false, false},
		{"after then", `RUN if true; then tar -xf /tmp/a.tar; fi`, 1, false, false},
		{"bare unzip", `RUN unzip -q /tmp/bun.zip -d /opt/bun`, 1, false, false},
		{"unknown tool", `RUN 7z x /tmp/a.7z`, 1, false, false},
		{"tar member", `RUN tar -xzf /tmp/opencode.tar.gz -C /out opencode`, 1, true, false},
		{"tar exclude", `RUN tar -xJf node.tar.xz -C /usr/local --strip-components=1 --exclude='*/README.md'`, 1, true, true},
		{"tar exclude split", `RUN tar -xzf a.tgz --exclude '*.ps1'`, 1, true, true},
		{"tar member and exclude", `RUN tar -xzf a.tgz --exclude '*.md' a/bin`, 1, true, false},
		{"unzip members", `RUN unzip -q protoc.zip -d /usr/local bin/protoc 'include/*'`, 1, true, false},
		{"unzip exclude", `RUN unzip -q a.zip -x '*.ps1'`, 1, true, true},
		{"create is not extract", `RUN tar -czf /tmp/out.tgz /tree`, 0, false, false},
		{"list is not extract", `RUN tar -tzf /tmp/a.tgz`, 0, false, false},
		{"apt install unzip", `RUN apt-get install -y curl unzip git`, 0, false, false},
		{"continuation + comment", "RUN set -eux; \\\n# a comment\n    tar -xzf /tmp/a.tgz -C /tmp/; \\\n    true", 1, false, false},
	}
	for _, c := range cases {
		got := findExtractions("Dockerfile", c.run)
		if len(got) != c.n {
			t.Errorf("%s: found %d extractions, want %d (%+v)", c.name, len(got), c.n, got)
			continue
		}
		if c.n == 1 && got[0].listed != c.listed {
			t.Errorf("%s: listed=%v, want %v", c.name, got[0].listed, c.listed)
		}
		if c.n == 1 && got[0].excludeOnly != c.excludeOnly {
			t.Errorf("%s: excludeOnly=%v, want %v", c.name, got[0].excludeOnly, c.excludeOnly)
		}
	}
}
