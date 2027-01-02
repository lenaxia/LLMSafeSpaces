// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

// Command repolint runs the repository-layout lint checks defined in
// pkg/repolint against the canonical paths of this repo. It is invoked
// by .githooks/pre-commit and the Lint job in .github/workflows/ci.yml.
//
// Exit codes:
//
//	0 — all checks passed
//	1 — one or more checks failed (caller should NOT proceed)
//	2 — internal error (bad invocation, repo structure missing, etc.)
//
// Usage:
//
//	repolint                       # run all checks against the repo root
//	repolint -repo /path           # run checks against an alternate root
//	repolint -fix-drift            # also: copy api/migrations/ → helm/migrations/
//	repolint -fix-flux-crds        # also: sync helm/crds/ → deploy/flux/crds/ (the
//	                               # release-train CRD guard's fix side, #2092)
//	repolint -fix-harness-enum     # also: regenerate the kubebuilder harness marker and
//	                               # both CRD harness enums from pkg/agent's registry
//	                               # (#2222 gap 3's schema generation)
//	repolint -fix-worklogs         # also: auto-renumber duplicate worklog files, then run all checks
//	repolint -fix-worklogs-only    # ONLY auto-renumber; skip checks. For .githooks/post-rewrite
//	                               # where the tree may be mid-rebase and checks would be noisy.
//	repolint -numbering-only       # ONLY the numbering gates: migrations sequence + worklog
//	                               # uniqueness. The checks the numbering-gate workflow runs
//	                               # against merge trees (#1838).
//	repolint -next-numbers         # print the next free worklog and migration numbers given
//	                               # local state, origin/main, and open-PR claims (#1838 soft
//	                               # layer for hand-numbered artifacts); exit 0.
//	repolint -cluster-drift        # also: compare deployed CRDs on the current kubeconfig
//	                               # context against the chart YAMLs. Off by default — requires
//	                               # a reachable cluster, so unsuitable for pre-commit/CI
//	                               # without one. Run after `make helm-deploy` to verify the
//	                               # CRD apply step actually landed.
package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/lenaxia/llmsafespaces/pkg/repolint"
)

const (
	exitOK       = 0
	exitFailures = 1
	exitInternal = 2
)

func main() {
	repoFlag := flag.String("repo", "", "repository root to lint (default: auto-detect from CWD)")
	fixDrift := flag.Bool("fix-drift", false, "copy api/migrations/*.sql into helm/migrations/ to resolve drift")
	fixFluxCRDs := flag.Bool("fix-flux-crds", false, "sync helm/crds/*.yaml into deploy/flux/crds/ (byte-identical mirror + kustomization), the release-train CRD guard's fix side (#2092)")
	fixHarnessEnum := flag.Bool("fix-harness-enum", false, "regenerate the kubebuilder harness marker and both CRD yaml harness enums from pkg/agent's harness registry (#2222 gap 3)")
	fixWorklogs := flag.Bool("fix-worklogs", false, "auto-renumber duplicate worklog files to the next available number, then run all checks")
	fixWorklogsOnly := flag.Bool("fix-worklogs-only", false, "auto-renumber duplicate worklog files and exit (no checks). Used by .githooks/post-rewrite.")
	numberingOnly := flag.Bool("numbering-only", false, "run ONLY the numbering gates (migrations sequence + worklog uniqueness) and exit. Used by the numbering-gate workflow against merge trees (#1838).")
	nextNumbers := flag.Bool("next-numbers", false, "print the next free worklog and migration numbers given local state, origin/main, and open-PR claims; then exit (#1838 soft layer).")
	clusterDrift := flag.Bool("cluster-drift", false, "additionally compare each chart CRD against the deployed CRD on the current kubeconfig context. OFF by default — requires a reachable cluster, so unsuitable for pre-commit/CI without one.")
	flag.Parse()

	root, err := resolveRoot(*repoFlag)
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		os.Exit(exitInternal)
	}

	if *fixDrift {
		if err := syncChartMigrations(root); err != nil {
			fmt.Fprintf(os.Stderr, "fix-drift failed: %v\n", err)
			os.Exit(exitInternal)
		}
		fmt.Println("ok: synced helm/migrations/ from api/migrations/")
	}

	if *fixFluxCRDs {
		if err := repolint.SyncFluxCRDs(root); err != nil {
			fmt.Fprintf(os.Stderr, "fix-flux-crds failed: %v\n", err)
			os.Exit(exitInternal)
		}
		fmt.Println("ok: synced deploy/flux/crds/ from helm/crds/")
	}

	if *fixHarnessEnum {
		if err := repolint.SyncHarnessEnums(root); err != nil {
			fmt.Fprintf(os.Stderr, "fix-harness-enum failed: %v\n", err)
			os.Exit(exitInternal)
		}
		fmt.Println("ok: regenerated harness enums from pkg/agent's registry (kubebuilder marker + both CRD copies)")
	}

	// -fix-worklogs-only is the hook mode: do the rename pass and exit
	// without running checks. The post-rewrite hook fires after a rebase
	// (or --amend), at which point the working tree may not yet reflect
	// every replayed commit and the sequence checks would produce
	// confusing output. The pre-commit hook runs the full check separately
	// on the next commit.
	if *fixWorklogsOnly {
		renames, err := runFixWorklogs(root)
		if err != nil {
			fmt.Fprintf(os.Stderr, "fix-worklogs failed: %v\n", err)
			os.Exit(exitInternal)
		}
		_ = renames // runFixWorklogs already printed
		os.Exit(exitOK)
	}

	// -next-numbers is the author-facing soft layer (#1838): print the
	// numbers an author/lane may take, skipping everything the local
	// tree, origin/main, and OPEN PRs already hold. Migrations are
	// hand-numbered — this is their race prevention.
	if *nextNumbers {
		fmt.Print(repolint.NextNumbers(root))
		os.Exit(exitOK)
	}

	// -numbering-only is the numbering-gate workflow's mode (#1838):
	// exactly the two sequence gates, cheap enough to run per open PR
	// per main push, and nothing else — a merge tree may legitimately
	// fail unrelated layout checks the PR will never ship.
	if *numberingOnly {
		failures := runMigrations(root)
		failures += runWorklogUniqueness(root)
		if failures > 0 {
			fmt.Fprintf(os.Stderr, "\nrepolint: %d numbering check(s) failed\n", failures)
			os.Exit(exitFailures)
		}
		fmt.Println("repolint: numbering checks passed")
		os.Exit(exitOK)
	}

	if *fixWorklogs {
		if _, err := runFixWorklogs(root); err != nil {
			fmt.Fprintf(os.Stderr, "fix-worklogs failed: %v\n", err)
			os.Exit(exitInternal)
		}
	}

	failures := 0
	failures += runMigrations(root)
	failures += runWorklogSentinels(root)
	failures += runWorklogUniqueness(root)
	failures += runChartDrift(root)
	failures += runCRDDrift(root)
	failures += runFluxCRDDrift(root)
	failures += runHarnessEnumDrift(root)
	failures += runGinSetMode(root)
	failures += runMergeConflictMarkers(root)
	failures += runRebindNames(root)
	failures += runChangelogDuplicateHeadings(root)
	failures += runChangelogDuplicateHeaders(root)
	failures += runHarnessBehaviorCoverage(root)
	failures += runAuthzMatrix(root)
	failures += runAgentImport(root)
	failures += runEventLiteral(root)
	failures += runAgentIDPrefix(root)
	failures += runSpecCouplingMarker(root)
	failures += runReleaseArtifacts(root)
	failures += runVersionScheme(root)
	if *clusterDrift {
		failures += runClusterDrift(root)
	}

	if failures > 0 {
		fmt.Fprintf(os.Stderr, "\nrepolint: %d check(s) failed\n", failures)
		os.Exit(exitFailures)
	}
	fmt.Println("repolint: all checks passed")
	os.Exit(exitOK)
}

// runVersionScheme enforces the coordinated-bump version-scheme
// invariants (issue #1237): base CalVer single-sourcing from the catalog
// seed, and delivery pins never reusing a platform component digest.
// See pkg/repolint/version_scheme.go.
func runVersionScheme(root string) int {
	fails := repolint.RunVersionSchemeCheck(root)
	for _, f := range fails {
		fmt.Fprintf(os.Stderr, "FAIL %s\n", f)
	}
	return len(fails)
}

// runReleaseArtifacts enforces the release workflow's artifact-completeness
// invariants (every image signed/scanned/SBOM'd/tabled; every merge job
// gates the release). See pkg/repolint/release_artifacts.go — born from the
// v0.19.1 incident (release green, agentd never published).
func runReleaseArtifacts(root string) int {
	fails := repolint.RunReleaseArtifactCompleteness(root)
	for _, f := range fails {
		fmt.Fprintf(os.Stderr, "FAIL %s\n", f)
	}
	if len(fails) > 0 {
		fmt.Fprintln(os.Stderr, "release artifacts: 0 known exceptions tolerated")
	}
	return len(fails)
}

// runFixWorklogs executes the worklog auto-renumber pass against
// <root>/worklogs and prints one "renamed X → Y" line per rename (or a
// "no duplicates found" line when clean). Returns the renames so callers
// can decide whether to re-run checks, stage, etc.
func runFixWorklogs(root string) ([]repolint.WorklogRename, error) {
	wlDir := filepath.Join(root, "worklogs")
	renames, err := repolint.FixWorklogs(wlDir)
	if err != nil {
		return nil, err
	}
	if len(renames) == 0 {
		fmt.Println("fix-worklogs: no duplicates found, nothing to rename")
	} else {
		for _, r := range renames {
			fmt.Printf("fix-worklogs: renamed %s → %s\n", r.From, r.To)
		}
	}
	return renames, nil
}

func resolveRoot(explicit string) (string, error) {
	if explicit != "" {
		return filepath.Abs(explicit)
	}
	wd, err := os.Getwd()
	if err != nil {
		return "", err
	}
	for d := wd; d != "/" && d != "."; d = filepath.Dir(d) {
		if _, err := os.Stat(filepath.Join(d, "go.mod")); err == nil {
			return d, nil
		}
	}
	return "", fmt.Errorf("could not locate go.mod ancestor of %s", wd)
}

func runMigrations(root string) int {
	dir := filepath.Join(root, "api", "migrations")
	rep, err := repolint.SequenceCheck(repolint.SequenceConfig{
		Dir:           dir,
		Pattern:       repolint.MigrationPattern,
		RequirePaired: true,
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "FAIL  migrations sequence: %v\n", err)
		return 1
	}
	if !rep.OK() {
		fmt.Fprintf(os.Stderr, "FAIL  migrations sequence in %s:\n%s\n", dir, rep.String())
		return 1
	}
	fmt.Printf("ok    migrations sequence (%d migrations, max version %d)\n",
		len(rep.SeenVersions), rep.MaxVersion)
	return 0
}

// runWorklogSentinels checks for NNNN_ placeholder files. On main this is
// a non-gating warning (a persistent NNNN_ means the post-merge numbering
// bot is broken). In pre-commit it is gating (authors must use NNNN_ for
// new worklogs). The CLI always reports; the caller (Makefile / CI / hook)
// decides severity via exit-code handling.
//
// The sequence checks live in runWorklogUniqueness below: duplicate
// detection is RESTORED there (#1795 — the "bot assigns atomically,
// collisions cannot occur" premise was falsified by the bot-lag window,
// where a rebasing lane's post-rewrite renumber and the bot can
// independently mint the same number) and gaps are its warning class.
// A residual NNNN_ on main remains this check's own signal — it means
// the bot failed to run (or has not run yet: the lag window).
func runWorklogSentinels(root string) int {
	dir := filepath.Join(root, "worklogs")
	rep, err := repolint.SentinelCheck(dir)
	if err != nil {
		fmt.Fprintf(os.Stderr, "FAIL  worklogs sentinel check: %v\n", err)
		return 1
	}
	if !rep.OK() {
		// Non-gating: warn only. A NNNN_ on main means the post-merge
		// bot hasn't run yet (race window) or is broken (real signal).
		// Either way, blocking builds on a documentation filename is
		// disproportionate — the next merge's bot run heals it.
		fmt.Printf("WARN  worklogs sentinel check: %d NNNN_ file(s) unnumbered on main (post-merge bot should resolve):\n%s", len(rep.Sentinels), rep.String())
		return 0
	}
	fmt.Println("ok    worklogs no NNNN_ sentinels (all numbered)")
	return 0
}

// runWorklogUniqueness — the #1795 ruling-c invariant: duplicate
// worklog numbers redden CI. The sentinel-era assumption that
// collisions "cannot occur" (authors never pick numbers; the bot
// assigns atomically) was falsified by the bot-lag window: origin/main
// can carry unnumbered sentinels between a merge and the bot's
// numbering commit, and the post-rewrite hook's sanctioned renumber-all
// semantics then lets a rebasing lane and the bot independently mint
// the same number. Gaps stay warnings (they are historical or bot-lag
// holes that nothing backfills — the fix pass only ever numbers
// above max); DUPLICATES are the real corruption.
// NOTE (#1807 r8): fixWorklogs (the bot's healer) still matches only
// WorklogPattern — an uppercase-slug duplicate redden requires a
// MANUAL renumber (as this PR did for the 0498/0500 pairs); aligning
// the healer is deferred as a behavior change to the numbering bot.
func runWorklogUniqueness(root string) int {
	dir := filepath.Join(root, "worklogs")
	rep, err := repolint.SequenceCheck(repolint.SequenceConfig{
		Dir:       dir,
		Pattern:   repolint.WorklogNumberPattern,
		AllowGaps: true,
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "FAIL  worklogs uniqueness: %v\n", err)
		return 1
	}
	if len(rep.Duplicates) > 0 {
		fmt.Fprintf(os.Stderr, "FAIL  worklogs uniqueness in %s:\n%s\n", dir, rep.String())
		return 1
	}
	if rep.HasWarnings() {
		fmt.Printf("WARN  worklogs uniqueness: %d gap(s) (historical/bot-lag; gaps never gate — duplicates are the failure class)\n", len(rep.MissingVersions))
		return 0
	}
	fmt.Printf("ok    worklogs unique (%d numbered, max %d)\n", len(rep.SeenVersions), rep.MaxVersion)
	return 0
}

func runChartDrift(root string) int {
	canon := filepath.Join(root, "api", "migrations")
	mirror := filepath.Join(root, "helm", "migrations")
	rep, err := repolint.DriftCheck(repolint.DriftConfig{
		CanonicalDir: canon,
		MirrorDir:    mirror,
		Glob:         "*.sql",
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "FAIL  chart-migrations drift: %v\n", err)
		return 1
	}
	if !rep.OK() {
		fmt.Fprintf(os.Stderr, "FAIL  chart-migrations drift between\n        canonical: %s\n        mirror:    %s\n%s\n  Fix with: make chart-sync-migrations  (or: repolint -fix-drift)\n",
			canon, mirror, rep.String())
		return 1
	}
	fmt.Println("ok    chart migrations match api/migrations/")
	return 0
}

// runCRDDrift compares each Go struct in repolint.LiveBindings against
// the corresponding chart CRD's openAPIV3Schema properties. Drift is
// reported per-binding so a multi-CRD failure surfaces every diff
// rather than stopping at the first one — the operator may want to
// fix them in a single edit pass.
//
// Originating incident: worklog 0118-0119 (2026-06-01) — the
// AgentSessionStatus.Status field landed in Go but the chart CRD
// still had `lastActivityAt: date-time`. apiserver dropped the field
// silently on every reconcile that wrote a session list. Symptom was
// invisible in tests because Go-side serialization succeeded; the
// drop happened on the wire.
func runCRDDrift(root string) int {
	bindings := repolint.LiveBindings()
	failed := 0
	for _, b := range bindings {
		rep, err := repolint.CRDDriftCheck(root, b)
		if err != nil {
			fmt.Fprintf(os.Stderr, "FAIL  CRD drift (%s :: %s): %v\n", b.GoFile, b.GoStruct, err)
			failed++
			continue
		}
		if !rep.OK() {
			fmt.Fprintf(os.Stderr, "FAIL  CRD drift:\n%s", rep.String())
			failed++
		}
	}
	if failed > 0 {
		fmt.Fprintln(os.Stderr,
			"  Fix: align the chart CRD's openAPIV3Schema.properties\n"+
				"  with the Go struct's JSON tags. See worklog 0119 and\n"+
				"  pkg/repolint/crd_drift.go for context.")
		return 1
	}
	fmt.Printf("ok    CRD drift (%d bindings checked)\n", len(bindings))
	return 0
}

// runClusterDrift compares each chart CRD against the corresponding
// CRD deployed on the cluster pointed at by the current kubeconfig
// context. It is opt-in (-cluster-drift) so the default repolint run
// never depends on cluster reachability — pre-commit/CI without a
// kubeconfig must remain green.
//
// Originating incident: worklog 0465 (2026-06-19) — the deployed
// Workspace CRD was missing spec.suspend (chart had it, cluster did
// not, because Helm's crds/ directory is install-only). Every resume
// request returned 200 OK but the field was silently pruned and the
// controller never observed a transition. Run this after every
// `make helm-deploy` to catch the same class of drift before users do.
//
// Each binding is reported independently so a multi-CRD failure
// surfaces every diff at once.
func runClusterDrift(root string) int {
	fetcher, err := repolint.NewKubeCRDFetcher()
	if err != nil {
		fmt.Fprintf(os.Stderr, "FAIL  cluster-drift: cannot reach cluster: %v\n  (set KUBECONFIG or run inside a pod; this check is opt-in via -cluster-drift)\n", err)
		return 1
	}
	bindings := repolint.LiveClusterBindings()
	failed := 0
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	for _, b := range bindings {
		rep, err := repolint.ClusterDriftCheck(ctx, root, b, fetcher)
		if err != nil {
			fmt.Fprintf(os.Stderr, "FAIL  cluster-drift (%s @ %s): %v\n",
				b.CRDName, b.CRDFile, err)
			failed++
			continue
		}
		if !rep.OK() {
			fmt.Fprintf(os.Stderr, "FAIL  cluster-drift:\n%s", rep.String())
			failed++
		}
	}
	if failed > 0 {
		fmt.Fprintln(os.Stderr,
			"  Fix: re-apply the chart CRDs to the cluster.\n"+
				"      kubectl apply -f helm/crds/\n"+
				"  Helm's crds/ directory is install-only; helm upgrade\n"+
				"  does not reconcile CRDs. See worklog 0465 for context.")
		return 1
	}
	fmt.Printf("ok    cluster-drift (%d bindings checked against current kubeconfig context)\n", len(bindings))
	return 0
}

// runFluxCRDDrift enforces the release-train CRD guard (issue #2092,
// ruling 1): every chart CRD under helm/crds/ must have a byte-identical
// copy in the tracked Flux path mirror deploy/flux/crds/, and the
// kustomization must list exactly that set. A schema change without the
// mirror bump fails here — in pre-commit and CI, in the SAME PR.
//
// Originating incident: 2026-11-17 (#2092) — the chart train shipped the
// spec.harness schema change (0.44.15) while the production Flux
// kustomization still served the pre-.15 CRD; helm never upgrades crds/,
// every bind write was silently pruned, and born-unbound workspaces
// wedged in Creating forever with no alert. The mirror is what the
// release checklist carries into the ops repo: schema change = train
// gate on CRD apply.
func runFluxCRDDrift(root string) int {
	rep, err := repolint.FluxCRDDriftCheck(root)
	if err != nil {
		fmt.Fprintf(os.Stderr, "FAIL  flux-crd drift: %v\n", err)
		return 1
	}
	if !rep.OK() {
		fmt.Fprintf(os.Stderr, "FAIL  flux-crd drift between\n        chart:  %s\n        mirror: %s\n%s", repolint.FluxCRDChartDir, repolint.FluxCRDMirrorDir, rep.String())
		return 1
	}
	fmt.Printf("ok    flux-crd mirror (%d CRDs byte-identical in %s)\n", len(rep.ChartCRDs), repolint.FluxCRDMirrorDir)
	return 0
}

// runHarnessEnumDrift compares pkg/agent's harness registry against
// the kubebuilder marker and both CRD yaml harness enums (#2222 gap
// 3): the vocabulary must be spelled in exactly ONE place; every
// schema site derives from it or the PR fails.
func runHarnessEnumDrift(root string) int {
	rep, err := repolint.HarnessEnumDriftCheck(root)
	if err != nil {
		fmt.Fprintf(os.Stderr, "FAIL  harness-enum drift: %v\n", err)
		return 1
	}
	if !rep.OK() {
		fmt.Fprintf(os.Stderr, "FAIL  harness-enum drift:\n%s", rep.String())
		return 1
	}
	fmt.Printf("ok    harness enum (%s matches pkg/agent's registry at all schema sites)\n", strings.Join(rep.Registry, ","))
	return 0
}

// runGinSetMode flags *_test.go files that call gin.SetMode from a
// parallel test body. gin.SetMode writes a package-global in the gin
// library; concurrent writes from t.Parallel() goroutines trip the race
// detector under `go test -race`. Set the mode once from init()/TestMain
// instead.
//
// Originating incident: worklog 0663 (2026-08-02) — Image Factory tests
// raced on gin's mode global, red CI blocked the v0.7.1 release gate.
func runGinSetMode(root string) int {
	fbRep, fbErr := repolint.ForbiddenPathsCheck(root)
	if fbErr != nil {
		fmt.Fprintf(os.Stderr, "forbidden-paths check failed: %v\n", fbErr)
		os.Exit(exitInternal)
	}
	if !fbRep.OK() {
		fmt.Fprintln(os.Stderr, fbRep.String())
		os.Exit(exitFailures)
	}
	dsRep, dsErr := repolint.DeletedSymbolsCheck(root)
	if dsErr != nil {
		fmt.Fprintf(os.Stderr, "deleted-symbols check failed: %v\n", dsErr)
		os.Exit(exitInternal)
	}
	if !dsRep.OK() {
		fmt.Fprintln(os.Stderr, dsRep.String())
		os.Exit(exitFailures)
	}
	rep, err := repolint.GinSetModeCheck(root)
	if err != nil {
		fmt.Fprintf(os.Stderr, "FAIL  gin.SetMode parallel-race check: %v\n", err)
		return 1
	}
	if !rep.OK() {
		fmt.Fprintf(os.Stderr, "FAIL  gin.SetMode parallel-race check:\n%s", rep.String())
		return 1
	}
	fmt.Println("ok    gin.SetMode only from init/TestMain (no parallel writes)")
	return 0
}

// runMergeConflictMarkers fails when a shared ledger (CHANGELOG.md,
// worklogs/*.md) still carries an unresolved git
// merge-conflict marker outside a fenced code block. The failure mode
// is proven: the botched single-commit rewrite of PR #2320 shipped
// literal markers to main on 2026-12-14 — docs-only corruption every
// code test passed, caught only by post-merge review. See
// pkg/repolint/merge_conflict_markers.go for the scope rationale.
func runMergeConflictMarkers(root string) int {
	rep, err := repolint.MergeConflictMarkersCheck(root)
	if err != nil {
		fmt.Fprintf(os.Stderr, "FAIL  merge-conflict-marker check: %v\n", err)
		return 1
	}
	if !rep.OK() {
		fmt.Fprintf(os.Stderr, "FAIL  merge-conflict-marker check:\n%s", rep.String())
		return 1
	}
	fmt.Println("ok    no unresolved merge-conflict markers in the shared ledgers")
	return 0
}

// runRebindNames fails when a wildcard-DNS rebind name (a name under any
// workspaceDNS.rebindZones zone) appears in a workflow, script, runbook,
// deploy file or test, or when the one exempt kind-only e2e could reach
// prod (thread 149 hard rule after the GuardDuty PROD rebind lookups).
// See pkg/repolint/rebind_names.go.
func runRebindNames(root string) int {
	rep, err := repolint.RebindNamesCheck(root)
	if err != nil {
		fmt.Fprintf(os.Stderr, "FAIL  rebind-names check: %v\n", err)
		return 1
	}
	if !rep.OK() {
		fmt.Fprintf(os.Stderr, "FAIL  rebind-names check:\n%s", rep.String())
		return 1
	}
	fmt.Println("ok    " + strings.TrimPrefix(rep.String(), "ok: "))
	return 0
}

// runChangelogDuplicateHeadings fails when CHANGELOG.md carries
// the same `##` heading line more than once — version headings AND the
// release template's `## Placeholder` state (the 2026-12-16 extension:
// the bracket-less Placeholder class stacked invisible under the old
// `## [`-only matcher, doubling on every squash-merge — 2,048 → 4,096 →
// 8,192 across the #2365/#2366 merges — until the file carried ~8k junk
// headings after the link-reference block). The failure mode is proven:
// the rebase that produced PR #2341's merged head resolved the CHANGELOG
// conflict by stacking BOTH sides — ~9k duplicate heading lines merged
// to main on 2026-12-14, and the release bot's compounding edits grew
// them to ~96k headings within hours. Docs-only corruption every code
// test passed; see pkg/repolint/merge_conflict_markers.go for the scope
// rationale.
func runChangelogDuplicateHeadings(root string) int {
	rep, err := repolint.ChangelogDuplicateHeadingsCheck(root)
	if err != nil {
		fmt.Fprintf(os.Stderr, "FAIL  changelog duplicate-heading check: %v\n", err)
		return 1
	}
	if !rep.OK() {
		fmt.Fprintf(os.Stderr, "FAIL  changelog duplicate-heading check:\n%s", rep.String())
		return 1
	}
	fmt.Println("ok    CHANGELOG.md carries no duplicated `##` headings (version or template)")
	return 0
}

// runChangelogDuplicateHeaders fails when any CHANGELOG.md version
// heading appears more than once outside a fenced code block. The
// failure mode is proven: PR #2344's post-approval rewrite shipped a
// CHANGELOG with every version header 256× to main on 2026-12-14 —
// docs-only corruption every code test passed, caught only by
// post-merge review; main was repaired by 45017cd48's header collapse.
// See pkg/repolint/changelog_duplicate_headers.go for the scope
// rationale.
func runChangelogDuplicateHeaders(root string) int {
	rep, err := repolint.ChangelogDuplicateHeadersCheck(root)
	if err != nil {
		fmt.Fprintf(os.Stderr, "FAIL  changelog-duplicate-header check: %v\n", err)
		return 1
	}
	if !rep.OK() {
		fmt.Fprintf(os.Stderr, "FAIL  changelog-duplicate-header check:\n%s", rep.String())
		return 1
	}
	fmt.Println("ok    every CHANGELOG.md version header appears exactly once")
	return 0
}

// runAgentImport enforces the Epic 65 adapter-seam boundary: the opencode
// agent implementation package may only be imported by the construction
// layer (api/internal/app, cmd/*) and the in-pod agentd binary. Every other
// package must import pkg/agent (interface) + pkg/session (contract). A
// small dated knownLeaks list tolerates existing C2 coupling until US-65.4
// (proxy migration) lands; the rule fails on any NEW leak.
//
// See design/0049 §4.6 and Epic 65 US-65.6.
func runAgentImport(root string) int {
	rep, err := repolint.AgentImportCheck(root)
	if err != nil {
		fmt.Fprintf(os.Stderr, "FAIL  agent-import boundary: %v\n", err)
		return 1
	}
	if !rep.OK() {
		fmt.Fprintf(os.Stderr, "FAIL  agent-import boundary (%s):\n%s",
			repolint.AgentImportForbiddenPath, rep.String())
		return 1
	}
	fmt.Printf("ok    agent-import boundary (%d known leak(s) tolerated pending US-65.4)\n",
		len(repolint.KnownLeaks()))
	return 0
}

// runEventLiteral enforces the agent event-name literal rule: string
// matching on opencode event types is seam knowledge (design 0049) — the
// agent-import rule cannot see string coupling, which is exactly how the
// frontend's dead session.next.step.ended listener went unnoticed (#939).
// Existing matches are tolerated as dated knownLeaks; new ones fail.
func runEventLiteral(root string) int {
	rep, err := repolint.EventLiteralCheck(root)
	if err != nil {
		fmt.Fprintf(os.Stderr, "FAIL  agent event literals: %v\n", err)
		return 1
	}
	if rep.HasNew() {
		fmt.Fprintf(os.Stderr, "FAIL  agent event literals (new string matches outside the seam):\n")
		for _, v := range rep.Violations {
			if v.IsLeaked {
				continue
			}
			fmt.Fprintf(os.Stderr, "  - %s:%d  %q  %s\n", v.File, v.Line, v.Literal, v.Excerpt)
		}
		fmt.Fprintf(os.Stderr, "  Move the matching behind pkg/agent/opencode (design/0049) or add a\n  dated knownLeaks entry with an issue pointer in pkg/repolint/event_literal.go.\n")
		return 1
	}
	leaks := 0
	for _, v := range rep.Violations {
		if v.IsLeaked {
			leaks++
		}
	}
	fmt.Printf("ok    agent event literals (%d known leak(s) tolerated)\n", leaks)
	return 0
}

// runAgentIDPrefix enforces the agent ID-prefix lexicon rule (#1305):
// matching or minting que_/per_/ses_/msg_ identifiers outside the seam
// is agent knowledge (design/0049 discipline rule 2). The input
// surface's literals were confined to the seams by #1302/PR #1363;
// pkg/mcp/server.go's dispatch fast-path is a per-file allowlist entry
// (reviewer-sanctioned, see agent_id_prefix.go). New matches fail.
func runAgentIDPrefix(root string) int {
	rep, err := repolint.AgentIDPrefixCheck(root)
	if err != nil {
		fmt.Fprintf(os.Stderr, "FAIL  agent ID prefixes: %v\n", err)
		return 1
	}
	if rep.HasNew() {
		fmt.Fprintf(os.Stderr, "FAIL  agent ID prefixes (new matches outside the seam):\n")
		for _, v := range rep.Violations {
			if v.IsLeaked {
				continue
			}
			fmt.Fprintf(os.Stderr, "  - %s:%d  %q  %s\n", v.File, v.Line, v.Prefix, v.Excerpt)
		}
		fmt.Fprintf(os.Stderr, "  Move the matching behind pkg/agent/opencode (design/0049) or add a\n  dated knownLeaks entry with an issue pointer in pkg/repolint/agent_id_prefix.go.\n")
		return 1
	}
	leaks := 0
	for _, v := range rep.Violations {
		if v.IsLeaked {
			leaks++
		}
	}
	fmt.Printf("ok    agent ID prefixes (%d known leak(s) tolerated)\n", leaks)
	return 0
}

// runSpecCouplingMarker enforces the spec coupling-marker rule (#1305):
// x-opencode-proxy keys and coupling-phrase descriptions are banned
// from sdks/openapi.yaml (#1304 deleted them all); the top-level
// info.description opencode mention is the single anchored allowlist.
func runSpecCouplingMarker(root string) int {
	rep, err := repolint.SpecCouplingMarkerCheck(root)
	if err != nil {
		fmt.Fprintf(os.Stderr, "FAIL  spec coupling markers: %v\n", err)
		return 1
	}
	if rep.HasNew() {
		fmt.Fprintf(os.Stderr, "FAIL  spec coupling markers (%s):\n", repolint.SpecPath)
		for _, v := range rep.Violations {
			if v.IsLeaked {
				continue
			}
			fmt.Fprintf(os.Stderr, "  - %s:%d  [%s]  %s\n", repolint.SpecPath, v.Line, v.Kind, v.Excerpt)
		}
		fmt.Fprintf(os.Stderr, "  The client-facing spec must describe the platform contract, not track\n  the agent. Rewrite the description or remove the marker; a dated\n  knownLeaks entry with an issue pointer lives in\n  pkg/repolint/spec_coupling_marker.go.\n")
		return 1
	}
	leaks := 0
	for _, v := range rep.Violations {
		if v.IsLeaked {
			leaks++
		}
	}
	fmt.Printf("ok    spec coupling markers (%d known leak(s) tolerated)\n", leaks)
	return 0
}

// runHarnessBehaviorCoverage is the G4 coverage-completeness gate
// (issue #2480): the harness-behavior contract's enumerated behaviors
// × the executed pins. It parses the contract's behavior enumeration
// (docs/harness-behavior-contract.md) against the per-behavior pin
// manifest (docs/harness-behavior-pins.json) and reddens when an
// enumerated behavior lacks its pins — the pin files missing from the
// tree, or the declared lane (the tier-1 battery, the CI frontend
// lanes, the origin-pin job, the PG board lane) not actually executing
// them at PR time. The #2469 class's machine detection: a behavior
// enumerated without executed pins is a coverage gap no tier can see
// until the incident — now a pre-merge failure. See
// pkg/repolint/harness_behavior_coverage.go.
func runHarnessBehaviorCoverage(root string) int {
	rep, err := repolint.HarnessBehaviorCoverageCheck(root)
	if err != nil {
		fmt.Fprintf(os.Stderr, "FAIL  harness-behavior coverage gate: %v\n", err)
		return 1
	}
	if !rep.OK() {
		fmt.Fprintf(os.Stderr, "FAIL  harness-behavior coverage gate:\n%s", rep.String())
		return 1
	}
	fmt.Println("ok    " + rep.String())
	return 0
}

// runAuthzMatrix is the route × role × scope authorization-matrix
// coverage gate (coverage audit S5; the #2562 class): every mutating
// route registered in api/internal/server/router.go must have a row in
// api/internal/server/testdata/authz_matrix.tsv naming its authorization
// class — the row is what api/internal/server/authz_matrix_test.go turns
// into executed actor × target cells. A new route without a row, a
// stale row, or a malformed row fails here, pre-commit. See
// pkg/repolint/authz_matrix.go.
func runAuthzMatrix(root string) int {
	rep, err := repolint.AuthzMatrixCheck(root)
	if err != nil {
		fmt.Fprintf(os.Stderr, "FAIL  authz matrix gate: %v\n", err)
		return 1
	}
	if !rep.OK() {
		fmt.Fprintf(os.Stderr, "FAIL  authz matrix gate:\n%s", rep.String())
		return 1
	}
	fmt.Println("ok    " + rep.String())
	return 0
}

// syncChartMigrations performs `cp -a api/migrations/*.sql helm/migrations/`
// in pure Go. Pre-existing .sql files in the mirror that are no longer
// present in canonical are removed, so a rename in canonical surfaces
// correctly in the mirror.
func syncChartMigrations(root string) error {
	canon := filepath.Join(root, "api", "migrations")
	mirror := filepath.Join(root, "helm", "migrations")

	// Remove obsolete .sql files from the mirror.
	mirrorEntries, err := os.ReadDir(mirror)
	if err != nil {
		return fmt.Errorf("read mirror %s: %w", mirror, err)
	}
	canonNames := map[string]bool{}
	canonEntries, err := os.ReadDir(canon)
	if err != nil {
		return fmt.Errorf("read canonical %s: %w", canon, err)
	}
	for _, e := range canonEntries {
		if !e.IsDir() && filepath.Ext(e.Name()) == ".sql" {
			canonNames[e.Name()] = true
		}
	}
	for _, e := range mirrorEntries {
		if e.IsDir() || filepath.Ext(e.Name()) != ".sql" {
			continue
		}
		if !canonNames[e.Name()] {
			if err := os.Remove(filepath.Join(mirror, e.Name())); err != nil {
				return fmt.Errorf("remove stale %s: %w", e.Name(), err)
			}
		}
	}

	// Copy/overwrite every canonical .sql into the mirror.
	for name := range canonNames {
		if err := copyFile(filepath.Join(canon, name), filepath.Join(mirror, name)); err != nil {
			return fmt.Errorf("copy %s: %w", name, err)
		}
	}
	return nil
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer func() { _ = in.Close() }()
	out, err := os.Create(dst)
	if err != nil {
		return err
	}
	defer func() { _ = out.Close() }()
	if _, err := io.Copy(out, in); err != nil {
		return err
	}
	return out.Sync()
}
