// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

// pattern_docs_test.go — pins for the worked-pattern example directories
// (2026-10-30 owner ruling, tsk-rested-shanty-feels): the Sprint Board
// story patterns and the workflow DAG patterns, one file per example,
// embedded with the whole docs tree (embedded_docs/) and materialized by
// init-fs under $runtimeDir/docs/.
//
//   - FORMAT PINS: every embedded file carries the canonical greppable
//     header — `# <title>` / `<!-- pattern: slug=…; doc=…; use-case=…;
//     nodes=…; wiring=… -->` / `Description: <one sentence>` — with
//     slug == the filename stem (grep is the catalog; no generated INDEX).
//   - CATALOG-COVERAGE PINS: the board catalog carries all six use-case
//     themes; the workflow catalog collectively spans the four node
//     types and the three trigger wirings (cron; webhook
//     envelope/body/mapped; manual) with ≥5 canonical DAGs.
//   - CONTENT PINS: the canonical sections each doc exists to carry —
//     a rewrite cannot silently drop one (the gate-doc pin pattern).
//   - DRIFT PINS: the whole docs tree (these folders included) is
//     drift-pinned byte-identical to docs/automation/ in gate_docs_test.go,
//     which also pins the materialization (ensurePlatformDocs).
//   - INFRA-NEUTRALITY PINS: the vendor blocklist scan over BOTH
//     directories (the board help-drawer's binding rule: artifacts and
//     verification outcomes, never tooling or vendors) plus the Sprint
//     Board vocabulary pin (never "task board", the wire-term note
//     stated once).

import (
	"embed"
	"io/fs"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	mcp "github.com/lenaxia/llmsafespaces/pkg/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// patternDocSet is one embedded directory plus its identity: the path
// inside the embed.FS, the source-of-truth path under docs/automation/,
// and the doc= value every header in it must carry.
type patternDocSet struct {
	fsys     embed.FS
	embedded string // e.g. "embedded_docs/sprint-board"
	source   string // e.g. "../../docs/automation/sprint-board" (tests run with CWD = package dir)
	docKind  string // "board" | "workflow"
}

var patternDocSets = []patternDocSet{
	{platformDocsFS, platformDocsRoot + "/sprint-board", filepath.Join("..", "..", "docs", "automation", "sprint-board"), "board"},
	{platformDocsFS, platformDocsRoot + "/workflows", filepath.Join("..", "..", "docs", "automation", "workflows"), "workflow"},
}

// folderReadme is each topic folder's README (owner decision
// 2026-12-29): purpose, when to read, files in order. It is the one
// file in a pattern folder that carries no pattern header.
const folderReadme = "README.md"

var (
	validUseCases = map[string]bool{
		"code": true, "research": true, "creative-writing": true,
		"data-analytics": true, "data-post-processing": true,
		"batch-content-ops": true, "mechanics": true,
	}
	validNodeTypes = map[string]bool{
		"script": true, "agent": true, "http": true, "condition": true,
	}
	validWirings = map[string]bool{
		"cron": true, "webhook-envelope": true, "webhook-body": true,
		"webhook-mapped": true, "manual": true, "none": true,
	}
)

// sixUseCaseThemes: the taxonomy the board help drawer ships (owner
// ruling 2026-10-30) — the board catalog must carry all six.
var sixUseCaseThemes = []string{
	"code", "research", "creative-writing",
	"data-analytics", "data-post-processing", "batch-content-ops",
}

// patternHeader is the parsed canonical header of one example file.
type patternHeader struct {
	slug, docKind, useCase, nodesCSV, wiring string
	description                              string
}

// parsePatternHeader validates the first three lines of an example file
// and returns the parsed header. The canonical form (owner ruling,
// binding):
//
//	# <Human title>
//	<!-- pattern: slug=<kebab-slug>; doc=<board|workflow>; use-case=<…>; nodes=<csv or none>; wiring=<…> -->
//	Description: <one sentence>.
func parsePatternHeader(t *testing.T, name, content string) patternHeader {
	t.Helper()
	lines := strings.Split(content, "\n")
	require.GreaterOrEqual(t, len(lines), 3, "%s: too short to carry the canonical header", name)
	assert.True(t, strings.HasPrefix(lines[0], "# "), "%s: line 1 must be '# <title>'", name)
	assert.NotContains(t, lines[0], "\r", "%s: no CRLF line endings", name)

	require.Regexp(t, `^<!-- pattern: `, lines[1], "%s: line 2 must be the pattern comment", name)
	fields := map[string]string{}
	for _, kv := range strings.Split(strings.TrimSuffix(strings.TrimPrefix(lines[1], "<!-- pattern: "), " -->"), "; ") {
		parts := strings.SplitN(kv, "=", 2)
		require.Len(t, parts, 2, "%s: header field %q must be key=value", name, kv)
		fields[parts[0]] = parts[1]
	}
	h := patternHeader{
		slug: fields["slug"], docKind: fields["doc"], useCase: fields["use-case"],
		nodesCSV: fields["nodes"], wiring: fields["wiring"],
	}
	assert.NotEmpty(t, h.slug, "%s: slug required", name)
	assert.NotEmpty(t, h.docKind, "%s: doc required", name)
	assert.NotEmpty(t, h.useCase, "%s: use-case required", name)
	assert.NotEmpty(t, h.nodesCSV, "%s: nodes required (csv or 'none')", name)
	assert.NotEmpty(t, h.wiring, "%s: wiring required", name)

	assert.True(t, validUseCases[h.useCase], "%s: use-case %q not in the canonical enum", name, h.useCase)
	assert.True(t, validWirings[h.wiring], "%s: wiring %q not in the canonical enum", name, h.wiring)
	stem := strings.TrimSuffix(filepath.Base(name), ".md")
	assert.Equal(t, stem, h.slug, "%s: slug must equal the filename stem (grep is the catalog)", name)
	if h.nodesCSV != "none" {
		seen := map[string]bool{}
		for _, n := range strings.Split(h.nodesCSV, ",") {
			assert.True(t, validNodeTypes[n], "%s: node type %q not in the vocabulary", name, n)
			assert.False(t, seen[n], "%s: duplicate node type %q", name, n)
			seen[n] = true
		}
	}

	require.True(t, strings.HasPrefix(lines[2], "Description: "), "%s: line 3 must be 'Description: <one sentence>'", name)
	h.description = strings.TrimPrefix(lines[2], "Description: ")
	assert.Greater(t, len(h.description), 10, "%s: the Description line must carry a real sentence", name)
	return h
}

// readPatternDir loads an embedded directory into name → {content, header}.
func readPatternDir(t *testing.T, set patternDocSet) map[string]patternHeader {
	t.Helper()
	out := map[string]patternHeader{}
	sawReadme := false
	err := fs.WalkDir(set.fsys, set.embedded, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		require.True(t, strings.HasSuffix(path, ".md"), "only .md files belong in the embedded pattern dir: %s", path)
		b, err := set.fsys.ReadFile(path)
		if err != nil {
			return err
		}
		name := filepath.Base(path)
		if name == folderReadme {
			sawReadme = true
			return nil // the folder README: no pattern header (gate_docs_test pins its content)
		}
		// NO generated INDEX: the catalog is grepped from the example
		// headers; the folder README is the one hand-written guide.
		lower := strings.ToLower(name)
		assert.NotContains(t, lower, "index", "no INDEX file — grep is the catalog: %s", name)
		out[name] = parsePatternHeader(t, name, string(b))
		return nil
	})
	require.NoError(t, err)
	require.NotEmpty(t, out, "%s must embed at least one example", set.embedded)
	assert.True(t, sawReadme, "%s must carry its folder README.md", set.embedded)
	return out
}

// TestPatternDocs_FormatPins_CanonicalHeader: every embedded example
// file carries the canonical greppable header, slug == filename stem,
// doc matches its directory, and the board/worksheet invariants hold
// (board files carry no DAG metadata; workflow DAG files carry both a
// node set and a wiring).
func TestPatternDocs_FormatPins_CanonicalHeader(t *testing.T) {
	for _, set := range patternDocSets {
		for name, h := range readPatternDir(t, set) {
			assert.Equal(t, set.docKind, h.docKind, "%s: doc= must match the directory", name)
			if set.docKind == "board" {
				assert.Equal(t, "none", h.nodesCSV, "%s: board patterns carry no DAG nodes", name)
				assert.Equal(t, "none", h.wiring, "%s: board patterns carry no trigger wiring", name)
			} else if h.useCase != "mechanics" {
				assert.NotEqual(t, "none", h.nodesCSV, "%s: a canonical DAG names its node types", name)
				assert.NotEqual(t, "none", h.wiring, "%s: a canonical DAG names its trigger wiring (or 'manual')", name)
			}
		}
	}
}

// TestPatternDocs_CatalogCoverage: the six use-case themes all appear in
// the board catalog; the workflow catalog collectively exercises all
// four node types and the three trigger wirings (cron; webhook
// envelope/body/mapped; manual), with ≥5 canonical DAGs.
func TestPatternDocs_CatalogCoverage(t *testing.T) {
	board := readPatternDir(t, patternDocSets[0])
	useCases := map[string]bool{}
	for _, h := range board {
		useCases[h.useCase] = true
	}
	for _, theme := range sixUseCaseThemes {
		assert.True(t, useCases[theme], "board catalog: the six-theme taxonomy requires use-case=%s", theme)
	}

	wf := readPatternDir(t, patternDocSets[1])
	nodeTypes, wirings := map[string]bool{}, map[string]bool{}
	dags := 0
	for _, h := range wf {
		if h.nodesCSV != "none" {
			dags++
		}
		if h.nodesCSV != "none" {
			for _, n := range strings.Split(h.nodesCSV, ",") {
				nodeTypes[n] = true
			}
		}
		if h.wiring != "none" {
			wirings[h.wiring] = true
		}
	}
	assert.GreaterOrEqual(t, dags, 5, "workflow catalog: at least five canonical DAGs")
	for _, n := range []string{"script", "agent", "http", "condition"} {
		assert.True(t, nodeTypes[n], "workflow catalog: node type %s must appear somewhere", n)
	}
	for _, w := range []string{"cron", "webhook-envelope", "webhook-body", "webhook-mapped", "manual"} {
		assert.True(t, wirings[w], "workflow catalog: wiring %s must appear somewhere", w)
	}
}

// TestPatternDocs_ContentPins_BoardCatalog: the canonical board sections
// — the process-discipline rules every charter hand-copies, the three
// lifecycles, the wire-term note, and the reviewer-verifiable criteria
// lesson — survive any doc rewrite.
func TestPatternDocs_ContentPins_BoardCatalog(t *testing.T) {
	full := concatEmbeddedDir(t, patternDocSets[0])
	for _, want := range []string{
		// Vocabulary: Sprint Board stories, the wire term noted ONCE.
		"story (the wire/API term is 'task')", // the one-time wire-term note
		"Sprint Board",                        // the vocabulary itself
		// Process discipline (§C) — the section charters reference.
		"AI reviewer until APPROVED", // review is verdict-gated
		"Never self-merge",           // the orchestrator merges
		"make fmt-check",             // format gate before every push
		"No sleep-polling",           // sleep-then-check loops banned
		"evidenceUrl",                // the evidence contract on handoff
		// Wait lifecycle (taught at claim time too — tsk-petite-seasoning-
		// wiggles): turn budget, wait-type table, nudge contract, and the
		// report-then-stop anti-pattern survive any doc rewrite. The table
		// teaches the typed-wait verb (2104 union).
		"unit of WORK, not progress", // the turn-budget rule
		"with the question stated",   // pending_input = user decisions, never events
		"board_wait",                 // the typed-wait entry verb (waitOn user/event)
		"bounded watch",              // event waits: capped in-turn watch
		"stopping after the report",  // the report-then-stop anti-pattern, named
		"answer nudges only",         // heartbeats answer nudges, never speculated
		// Lifecycles (§B): happy, fail-bounce, salvage.
		"board_record_verdict", // the reviewer's structured verdict
		"SAME pull request",    // fail-bounce iterates on the same artifact
		"salvage note",         // inheritance, not restart
		"session_read",         // where a successor reads a lapsed attempt
		// Shapes (§D): single story, epic+plan with a dependency edge,
		// reviewer-checkable criteria.
		"board_create_story", // the flat single-story shape
		"board_import_plan",  // the epic+plan shape
		"dependsOn",          // the dependency edge, in the payload
		"dryRun",             // the plan-approval moment
		"verification move",  // reviewer-checkable: the how-to-check named
		// Shapes (§D, cont.) — the prelim story (tsk-primal-vignette-covers,
		// owner direction 2026-11-15): requirements before filing, design
		// gated + patched, story-updating from findings.
		"prelim story",                   // the pattern's name
		"not its substitute",             // filing is the design conversation's output
		"board_update_story",             // the patch-from-findings move
		"REPLACES the full criteria set", // the replace-semantics lesson, restated
	} {
		assert.Contains(t, full, want, "board catalog: canonical fragment %q must stay", want)
	}
}

// TestPatternDocs_ContentPins_WorkflowCatalog: the canonical workflow
// sections — the placeholder rules with dotted-path walks, the
// gate-script cross-reference, idempotency/dedup for re-fires, and the
// inputSchema gotchas that cause validation_error fires.
func TestPatternDocs_ContentPins_WorkflowCatalog(t *testing.T) {
	full := concatEmbeddedDir(t, patternDocSets[1])
	for _, want := range []string{
		// Placeholder rules with dotted-path walks.
		"{{.body.pull_request.title}}", // the dotted walk, worked
		"stay literal",                 // unresolvable refs stay literal
		"compact JSON",                 // composite rendering stated
		"IMMEDIATE upstream",           // the input-is-the-previous-output trap
		// Gate-script cross-reference: the pod-side doc path, verbatim.
		"/sandbox-runtime/docs/triggers/gate-script-patterns.md",
		// Idempotency/dedup for re-fires.
		"at-least-once", // the delivery contract
		"signature",     // the marker-file signature idiom
		"marker",        // marker files under /workspace (durable)
		// inputSchema enforcement gotchas (validation_error fires).
		"validation_error",     // the failed-fire status named
		"additionalProperties", // the strict-schema/mapped-mode lesson
		"is enforced on",       // the enforcement map, verbatim semantics
		"manual runs",          // enforcement point 1
		"input mapping",        // enforcement point 2 (mapped fires)
	} {
		assert.Contains(t, full, want, "workflow catalog: canonical fragment %q must stay", want)
	}
	// The wiring-vocabulary fragments (each canonical wiring worked).
	for _, want := range []string{"inputFrom", "workflowId", "workflow_run"} {
		assert.Contains(t, full, want, "workflow catalog: wiring fragment %q must stay", want)
	}
	// Prose PATH advice is pinned like tool names are (PR #1998 review
	// r2: the drift-validator doc taught the pre-/exchange payload path
	// through a green CI — fence validators cannot see prose). The
	// board-payload probe rides the exchange contract: flat under
	// /exchange, never the legacy workspace scratch path.
	for _, want := range []string{
		"DIRECTLY under /exchange",          // the canonical payload contract
		"patterns-drift-probe.json",         // the probe file, named
		"no subdirectories",                 // the FLAT rule stated
		"relative paths resolve against it", // the resolution rule stated
	} {
		assert.Contains(t, full, want, "workflow catalog: probe-path fragment %q must stay", want)
	}
	assert.NotContains(t, full, "/workspace/patterns-drift/scratch",
		"workflow catalog: the retired legacy probe path must not return — board payloads ride /exchange")
}

// TestPatternDocs_InfraNeutral_VendorBlocklist: the binding rule from
// the board help drawer, applied to BOTH directories — every example
// names ARTIFACTS and VERIFICATION OUTCOMES, never tooling or vendors.
// The list pins the obvious candidates; the rule itself is broader.
func TestPatternDocs_InfraNeutral_VendorBlocklist(t *testing.T) {
	banned := []string{
		"github", "gitlab", "actions", "jenkins", "circleci",
		"jira", "slack", "notion", "excel", "google", "openai", "copilot",
	}
	for _, set := range patternDocSets {
		full := strings.ToLower(concatEmbeddedDir(t, set))
		for _, vendor := range banned {
			assert.NotContains(t, full, vendor,
				"%s: infra-neutral rule — artifacts and outcomes, never the vendor %q", set.embedded, vendor)
		}
		// Sprint Board vocabulary: never "task board".
		assert.NotContains(t, full, "task board",
			"%s: the vocabulary is Sprint Board / stories", set.embedded)
	}
}

// --- helpers ---

func concatEmbeddedDir(t *testing.T, set patternDocSet) string {
	t.Helper()
	var b strings.Builder
	err := fs.WalkDir(set.fsys, set.embedded, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		content, err := set.fsys.ReadFile(path)
		if err != nil {
			return err
		}
		b.Write(content)
		b.WriteByte('\n')
		return nil
	})
	require.NoError(t, err)
	return b.String()
}

// --- FENCE CONVENTION (second owner ruling, 2026-10-30) ---
//
// Every fenced code block carries a machine-readable infostring —
// `<lang> kind=<kind> [op=<op>]` — so tests can extract and validate
// each block mechanically. Exactly ONE kind= per fence; a bare ```
// opening fence is a pinned format violation. THE EXTRACTOR and the
// kind→validator dispatch (board-payload → the real board_validate_file
// pipeline; workflow-spec → the real ParseSpec+ValidateSpec;
// input-schema → the real ValidateInputSchema; gate-script →
// py_compile / node --check; shell/output → human-rendered) live in
// pattern_fence_extractor_test.go.

// --- STATIC DRIFT PINS (tsk-surging-frontier-dines, owner ruling
// 2026-10-30): Tier 1 — the examples must reference the REAL tool
// surface and the REAL placeholder grammar. Mechanical rot is cheap to
// check and CI-blocking; the async Tier 2 validator (a platform
// workflow + weekly cron, dogfooded as workflow-patterns/
// patterns-drift-validator.md) catches the judgment calls.

// exampleToolToken extracts every board_*/workflow_*/trigger_* token
// referenced across both example catalogs (prose and fences alike).
var exampleToolToken = regexp.MustCompile(`\b(?:board|workflow|trigger)_[a-z_]+`)

// TestPatternDocs_ToolNameRegistryPin: every tool name an example
// teaches exists in the CURRENT tool catalogs — the same source the
// #1415/0059 drift pins read: the agentd catalog (mcpToolCatalog, the
// in-workspace agent's surface the examples address) UNION the external
// pkg/mcp projection (NewServer's registered set). A renamed or
// deleted tool reddens this pin naming the example file that still
// references it — the example rots the day the surface moves, not
// years later.
func TestPatternDocs_ToolNameRegistryPin(t *testing.T) {
	// The live union of tool names.
	live := map[string]bool{}
	for _, tool := range mcpToolCatalog() {
		live[tool.Name] = true
	}
	for name := range externalMCPCatalogNames(t) {
		live[name] = true
	}
	require.NotEmpty(t, live, "the tool catalogs must resolve")

	referenced := map[string][]string{} // tool → example files referencing it
	// The two catalogs, the triggers folder, and the top-level index —
	// every doc that teaches the tool surface (ci/ documents CI vendor
	// event names, not platform tools).
	roots := []string{platformDocsRoot + "/triggers", platformDocsRoot + "/" + platformDocsIndex}
	for _, set := range patternDocSets {
		roots = append(roots, set.embedded)
	}
	for _, root := range roots {
		err := fs.WalkDir(platformDocsFS, root, func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return err
			}
			content, err := platformDocsFS.ReadFile(path)
			if err != nil {
				return err
			}
			name := filepath.Base(path)
			for _, tok := range exampleToolToken.FindAllString(string(content), -1) {
				referenced[tok] = append(referenced[tok], name)
			}
			return nil
		})
		require.NoError(t, err)
	}
	require.NotEmpty(t, referenced, "the examples reference board/workflow/trigger tools")

	// Sanity: the pin has teeth — a fabricated name must fail (guards
	// against a catalog accidentally matching EVERYTHING).
	assert.False(t, live["board_definitely_not_a_tool"], "the catalog must not contain fabricated names")

	for tok, files := range referenced {
		assert.True(t, live[tok],
			"%s references tool %q which is NOT in the current tool catalogs (agentd mcpToolCatalog ∪ pkg/mcp NewServer) — the example has rotted; update the example or restore the tool name",
			strings.Join(uniqueStrings(files), ", "), tok)
	}
}

// externalMCPCatalogNames lists the external MCP projection's tool
// names (pkg/mcp — the api-side surface external agents see). Listing
// registers nothing and calls nothing: handlers stay inert.
func externalMCPCatalogNames(t *testing.T) map[string]bool {
	t.Helper()
	srv := mcp.NewServer(nil, 30*time.Second)
	out := map[string]bool{}
	for name := range srv.ListTools() {
		out[name] = true
	}
	require.NotEmpty(t, out, "pkg/mcp must register its tools")
	return out
}

// placeholderRefToken captures one `{{…}}` candidate on a single line
// (no nested braces, no newline — the grammar's own constraints).
var placeholderRefToken = regexp.MustCompile(`\{\{[^{}\n]*\}\}`)

// validPlaceholderPath matches the documented {{.path}} grammar
// (placeholder-rules.md): dot-prefixed, segments of word characters
// and hyphens joined by single dots — dotted-path walks included
// ({{.body.pull_request.title}}, {{.headers.x-request-id}}).
var validPlaceholderPath = regexp.MustCompile(`^\{\{\.[A-Za-z0-9_-]+(\.[A-Za-z0-9_-]+)*\}\}$`)

// validTriggerVarToken matches the routine-path's jinja-style var
// ({{key}} — gate-script vars substituted into trigger prompts; no
// leading dot). The dot-prefixed platform tokens ({{.input}},
// {{.prevResult}}, {{.scriptResult}}) are validPlaceholderPath already.
var validTriggerVarToken = regexp.MustCompile(`^\{\{[A-Za-z0-9_]+\}\}$`)

// TestPatternDocs_PlaceholderGrammarPin: every {{…}} reference in the
// example catalogs parses against the documented placeholder grammar
// (placeholder-rules.md) — the workflow agent-node form {{.path}} with
// dotted-path walks, or the trigger-prompt forms {{key}}. Drift this
// pin catches: spaces inside refs ({{ body.title }}), empty or
// double-dot segments ({{.a..b}}, {{.}}), truncated braces, or a ref
// smuggled into prose with junk inside. The ONE escape: the grammar
// document itself (placeholder-rules.md) quotes counter-examples in
// prose — tokens carrying whitespace or backticks are permitted only
// there; every other file must emit refs the runtime can resolve.
func TestPatternDocs_PlaceholderGrammarPin(t *testing.T) {
	const grammarDoc = "placeholder-rules.md"
	for _, set := range patternDocSets {
		err := fs.WalkDir(set.fsys, set.embedded, func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return err
			}
			content, err := set.fsys.ReadFile(path)
			if err != nil {
				return err
			}
			name := filepath.Base(path)
			isGrammarDoc := name == grammarDoc
			for lineNo, line := range strings.Split(string(content), "\n") {
				candidates := placeholderRefToken.FindAllString(line, -1)
				for _, cand := range candidates {
					inside := strings.TrimSuffix(strings.TrimPrefix(cand, "{{"), "}}")
					if strings.ContainsAny(inside, " \t`") {
						// Quoted counter-example material (whitespace or
						// backticks inside) — permitted ONLY in the
						// grammar document, which teaches the rejected
						// forms; every other file must emit clean refs.
						if !isGrammarDoc {
							t.Errorf("%s:%d: placeholder candidate %q carries whitespace/backtick — refs are {{.path}} or {{key}} with nothing else inside",
								name, lineNo+1, cand)
						}
						continue
					}
					if validPlaceholderPath.MatchString(cand) || validTriggerVarToken.MatchString(cand) {
						continue
					}
					t.Errorf("%s:%d: placeholder %q does not parse against the documented grammar ({{.dotted.path}} or {{key}} — see placeholder-rules.md)",
						name, lineNo+1, cand)
				}
				// Truncated braces: a `{{` the candidate scan could not
				// close on this line is a ref the runtime can never
				// resolve (and the grammar says it stays literal — the
				// examples must not teach broken forms outside the
				// grammar doc).
				opened := strings.Count(line, "{{")
				if !isGrammarDoc && opened > len(candidates) {
					t.Errorf("%s:%d: %d `{{` opener(s) but only %d well-formed ref(s) — a truncated placeholder never resolves",
						name, lineNo+1, opened, len(candidates))
				}
			}
			return nil
		})
		require.NoError(t, err)
	}
}

// uniqueStrings deduplicates preserving first-seen order.
func uniqueStrings(in []string) []string {
	seen := map[string]bool{}
	out := make([]string, 0, len(in))
	for _, s := range in {
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out
}
