// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

// Command covgate is the thin CLI over pkg/covgate (the coverage policy
// of .github/coverage-policy.yaml). Subcommands:
//
//	lanes   --workflow F --job J --out-dir D       print a lane's go test commands, rewritten to emit coverage into D
//	report  --lane NAME=PATH... --policy P ...     merge lane profiles, write summary JSON / markdown / merged profile
//	gate    --summary S --policy P [--total-only]  enforce the total + per-group floors (exit 1 on a violation)
//	delta   --base B --pr S --policy P --changed F [--intervening F] [--markdown-out F]
//	                                               PR-vs-base per-group delta (exit 1 when a touched group drops > deltaMaxDrop)
//	ratchet --summary S --policy P [--initial] [--write]
//	                                               raise floors to max(floor, measured - ratchetSlack)
//
// The first --lane given to report is lane 0, the "-short" baseline the
// summary compares the combined number against. A lane PATH is a profile
// file or a directory of *.out profiles (with an optional failures.txt).
package main

import (
	"bufio"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/lenaxia/llmsafespaces/pkg/covgate"
)

func main() {
	if len(os.Args) < 2 {
		fatal("usage: covgate lanes|report|gate|delta|ratchet [flags]")
	}
	var err error
	switch os.Args[1] {
	case "lanes":
		err = cmdLanes(os.Args[2:])
	case "report":
		err = cmdReport(os.Args[2:])
	case "gate":
		err = cmdGate(os.Args[2:])
	case "delta":
		err = cmdDelta(os.Args[2:])
	case "ratchet":
		err = cmdRatchet(os.Args[2:])
	default:
		fatal("unknown subcommand %q", os.Args[1])
	}
	if err == errViolations {
		os.Exit(1)
	}
	if err != nil {
		fatal("%v", err)
	}
}

var errViolations = fmt.Errorf("violations")

func fatal(format string, args ...any) {
	fmt.Fprintf(os.Stderr, "covgate: "+format+"\n", args...)
	os.Exit(2)
}

func cmdLanes(args []string) error {
	fs := flag.NewFlagSet("lanes", flag.ExitOnError)
	wfFile := fs.String("workflow", "", "workflow file")
	job := fs.String("job", "", "job id")
	outDir := fs.String("out-dir", "", "directory the rewritten commands write profiles into")
	_ = fs.Parse(args)
	if *wfFile == "" || *job == "" || *outDir == "" {
		return fmt.Errorf("lanes: --workflow, --job and --out-dir are required")
	}
	b, err := os.ReadFile(*wfFile)
	if err != nil {
		return err
	}
	cmds, err := covgate.LaneCommands(b, *job)
	if err != nil {
		return err
	}
	for i, c := range cmds {
		cc, err := covgate.CoverageCommand(c.Command, filepath.Join(*outDir, fmt.Sprintf("%s-%02d.out", *job, i+1)))
		if err != nil {
			return fmt.Errorf("step %q: %w", c.Step, err)
		}
		fmt.Println(cc)
	}
	return nil
}

type laneFlags []string

func (l *laneFlags) String() string     { return strings.Join(*l, ",") }
func (l *laneFlags) Set(v string) error { *l = append(*l, v); return nil }

func cmdReport(args []string) error {
	fs := flag.NewFlagSet("report", flag.ExitOnError)
	var lanes laneFlags
	fs.Var(&lanes, "lane", "NAME=PATH (repeatable; the first is the -short baseline)")
	root := fs.String("root", ".", "repository root (sources for the error-branch classifier, go.mod)")
	policyFile := fs.String("policy", ".github/coverage-policy.yaml", "policy file")
	summaryOut := fs.String("summary-out", "", "write the summary JSON here")
	mdOut := fs.String("markdown-out", "", "write the step-summary markdown here")
	mergedOut := fs.String("merged-out", "", "write the merged profile here")
	commit := fs.String("commit", "", "commit the profiles measured")
	requireLanes := fs.String("require", "", "comma-separated lane names that must contribute at least one profile")
	_ = fs.Parse(args)
	if len(lanes) == 0 {
		return fmt.Errorf("report: at least one --lane is required")
	}
	pol, err := covgate.LoadPolicy(*policyFile)
	if err != nil {
		return err
	}
	module, err := modulePath(filepath.Join(*root, "go.mod"))
	if err != nil {
		return err
	}
	prof := covgate.NewProfile()
	var infos []covgate.LaneInfo
	for i, l := range lanes {
		name, p, ok := strings.Cut(l, "=")
		if !ok {
			return fmt.Errorf("report: --lane %q is not NAME=PATH", l)
		}
		info, err := addLane(prof, i, name, p)
		if err != nil {
			return err
		}
		infos = append(infos, info)
	}
	for _, req := range strings.Split(*requireLanes, ",") {
		if req = strings.TrimSpace(req); req == "" {
			continue
		}
		found := false
		for _, in := range infos {
			if in.Name == req && in.Profiles > 0 {
				found = true
			}
		}
		if !found {
			return fmt.Errorf("report: required lane %q contributed no profile (did its job run and upload?)", req)
		}
	}
	rep := covgate.BuildReport(prof, module, covgate.DirSource(*root))
	if len(rep.MissingSources) > 0 {
		fmt.Fprintf(os.Stderr, "covgate: %d profiled file(s) have no source in %s (error branches unclassified), e.g. %s\n",
			len(rep.MissingSources), *root, rep.MissingSources[0])
	}
	sum := covgate.Summarize(rep, pol, infos, *commit)
	viol := covgate.CheckFloors(sum, pol)
	fmt.Printf("combined total: %.1f%% of %d statements (-short alone %.1f%%); error branches %.1f%% of %d\n",
		sum.Total.StmtPct(), sum.Total.Stmts, sum.Total.ShortPct(), sum.Total.ErrPct(), sum.Total.ErrBlocks)
	if *summaryOut != "" {
		b, err := json.MarshalIndent(sum, "", " ")
		if err != nil {
			return err
		}
		if err := os.WriteFile(*summaryOut, b, 0o644); err != nil {
			return err
		}
	}
	if *mdOut != "" {
		if err := os.WriteFile(*mdOut, []byte(covgate.RenderSummary(sum, pol, viol)), 0o644); err != nil {
			return err
		}
	}
	if *mergedOut != "" {
		f, err := os.Create(*mergedOut)
		if err != nil {
			return err
		}
		if err := prof.WriteProfile(f); err != nil {
			_ = f.Close()
			return err
		}
		if err := f.Close(); err != nil {
			return err
		}
	}
	return nil
}

func addLane(prof *covgate.Profile, idx int, name, p string) (covgate.LaneInfo, error) {
	info := covgate.LaneInfo{Name: name}
	st, err := os.Stat(p)
	if os.IsNotExist(err) {
		return info, nil // a lane that did not run: reported as 0 profiles
	}
	if err != nil {
		return info, err
	}
	files := []string{p}
	if st.IsDir() {
		files = nil
		err := filepath.WalkDir(p, func(f string, d os.DirEntry, err error) error {
			if err != nil {
				return err
			}
			switch {
			case d.IsDir():
			case strings.HasSuffix(f, ".out"):
				files = append(files, f)
			case filepath.Base(f) == "failures.txt":
				fl, err := readLines(f)
				if err != nil {
					return err
				}
				info.Failures = append(info.Failures, fl...)
			}
			return nil
		})
		if err != nil {
			return info, err
		}
		sort.Strings(files)
	}
	for _, f := range files {
		fh, err := os.Open(f)
		if err != nil {
			return info, err
		}
		err = prof.AddProfile(fh, idx)
		_ = fh.Close()
		if err != nil {
			return info, fmt.Errorf("%s: %w", f, err)
		}
		info.Profiles++
	}
	return info, nil
}

func readLines(f string) ([]string, error) {
	fh, err := os.Open(f)
	if err != nil {
		return nil, err
	}
	defer func() { _ = fh.Close() }()
	var out []string
	sc := bufio.NewScanner(fh)
	sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for sc.Scan() {
		if l := strings.TrimSpace(sc.Text()); l != "" {
			out = append(out, l)
		}
	}
	return out, sc.Err()
}

func modulePath(gomod string) (string, error) {
	b, err := os.ReadFile(gomod)
	if err != nil {
		return "", err
	}
	for _, l := range strings.Split(string(b), "\n") {
		if f := strings.Fields(l); len(f) == 2 && f[0] == "module" {
			return strings.Trim(f[1], `"`), nil
		}
	}
	return "", fmt.Errorf("%s: no module directive", gomod)
}

func cmdGate(args []string) error {
	fs := flag.NewFlagSet("gate", flag.ExitOnError)
	summaryFile := fs.String("summary", "", "summary JSON from report")
	policyFile := fs.String("policy", ".github/coverage-policy.yaml", "policy file")
	totalOnly := fs.Bool("total-only", false, "check only the total floor (a -short-only profile cannot meet the per-package floors)")
	_ = fs.Parse(args)
	pol, err := covgate.LoadPolicy(*policyFile)
	if err != nil {
		return err
	}
	sum, err := covgate.LoadSummary(*summaryFile)
	if err != nil {
		return err
	}
	if *totalOnly {
		pol.Groups = nil
	}
	viol := covgate.CheckFloors(sum, pol)
	for _, v := range viol {
		fmt.Printf("::error title=Coverage floor::%s\n", v)
	}
	if len(viol) > 0 {
		fmt.Println("FAIL: coverage floors violated. If you removed tests, restore them; if you added uncovered code, test it.")
		fmt.Println("Floors live in .github/coverage-policy.yaml; lowering one is a reviewed policy change.")
		return errViolations
	}
	fmt.Printf("OK: combined total %.1f%% (floor %.1f%%); %d critical group floors met\n", sum.Total.StmtPct(), pol.Total.Stmt, len(pol.Groups))
	return nil
}

func cmdDelta(args []string) error {
	fs := flag.NewFlagSet("delta", flag.ExitOnError)
	baseFile := fs.String("base", "", "base summary JSON (empty: base unavailable)")
	prFile := fs.String("pr", "", "PR summary JSON")
	policyFile := fs.String("policy", ".github/coverage-policy.yaml", "policy file")
	changedFile := fs.String("changed", "", "file listing the PR's changed paths")
	interFile := fs.String("intervening", "", "file listing paths changed between the base summary's commit and the PR base")
	note := fs.String("note", "", "note about the base (printed in the comment)")
	mdOut := fs.String("markdown-out", "", "write the PR comment body here")
	_ = fs.Parse(args)
	pol, err := covgate.LoadPolicy(*policyFile)
	if err != nil {
		return err
	}
	pr, err := covgate.LoadSummary(*prFile)
	if err != nil {
		return err
	}
	write := func(s string) error {
		if *mdOut == "" {
			fmt.Print(s)
			return nil
		}
		return os.WriteFile(*mdOut, []byte(s), 0o644)
	}
	var base *covgate.Summary
	if *baseFile != "" {
		// An unreadable base (a SummaryVersion bump, a corrupt artifact)
		// degrades exactly like a missing one: the delta is reported, not
		// enforced. Failing here would redden every PR for the artifact's
		// whole retention window.
		b, err := covgate.LoadSummary(*baseFile)
		if err != nil {
			*note = fmt.Sprintf("the base summary could not be read (%v)", err)
		} else {
			base = b
		}
	}
	if base == nil {
		fmt.Printf("::warning title=Coverage delta::base coverage unavailable (%s); the per-package delta is not enforced on this run\n", *note)
		return write(covgate.RenderDelta(nil, nil, nil, pr, pol, *note))
	}
	changed, err := optLines(*changedFile)
	if err != nil {
		return err
	}
	inter, err := optLines(*interFile)
	if err != nil {
		return err
	}
	rows, viol := covgate.ComputeDelta(base, pr, pol, changed, inter)
	for _, r := range rows {
		if r.Touched {
			fmt.Printf("touched %-40s base %6.2f%%  pr %6.2f%%  delta %+.2f inconclusive=%v\n", r.Group, r.Base.StmtPct(), r.PR.StmtPct(), r.Delta, r.Inconclusive)
		}
	}
	if err := write(covgate.RenderDelta(rows, viol, base, pr, pol, *note)); err != nil {
		return err
	}
	for _, v := range viol {
		fmt.Printf("::error title=Coverage delta::%s\n", v)
	}
	if len(viol) > 0 {
		return errViolations
	}
	return nil
}

func optLines(f string) ([]string, error) {
	if f == "" {
		return nil, nil
	}
	return readLines(f)
}

func cmdRatchet(args []string) error {
	fs := flag.NewFlagSet("ratchet", flag.ExitOnError)
	summaryFile := fs.String("summary", "", "summary JSON of a main run")
	policyFile := fs.String("policy", ".github/coverage-policy.yaml", "policy file")
	initial := fs.Bool("initial", false, "first-run rule: group floor = min(target, measured - slack)")
	write := fs.Bool("write", false, "rewrite the policy file")
	_ = fs.Parse(args)
	pol, err := covgate.LoadPolicy(*policyFile)
	if err != nil {
		return err
	}
	sum, err := covgate.LoadSummary(*summaryFile)
	if err != nil {
		return err
	}
	np, changes := covgate.Ratchet(pol, sum, *initial)
	for _, c := range changes {
		fmt.Println(c)
	}
	if len(changes) == 0 {
		fmt.Println("no floor changes")
		return nil
	}
	if !*write {
		return nil
	}
	b, err := np.Marshal()
	if err != nil {
		return err
	}
	if _, err := covgate.ParsePolicy(b); err != nil {
		return fmt.Errorf("ratchet produced an invalid policy: %w", err)
	}
	return os.WriteFile(*policyFile, b, 0o644)
}
