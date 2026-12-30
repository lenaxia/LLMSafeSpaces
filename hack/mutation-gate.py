#!/usr/bin/env python3
# Copyright (C) 2026 Michael Kao
# SPDX-License-Identifier: AGPL-3.0-or-later
"""hack/mutation-gate.py: the score gate and threshold ratchet for
.github/workflows/mutation.yml (coverage audit S9, gap 8).

Two subcommands:

  gate TARGET REPORT [--thresholds FILE]
      Reads a gremlins v0.6 JSON report (`gremlins unleash --output`),
      prints a summary and fails (exit 1) when the target's test efficacy
      is below its recorded threshold. Each threshold is the measured
      efficacy minus 5 points. When a run beats its threshold by more
      than RATCHET_SLACK (that is, measured - 5 > threshold + slack), it
      prints a ::warning:: that names the value to raise the threshold to.

  ratchet OLD NEW
      Compares two versions of the thresholds file and fails when a
      target's threshold went down or a target was dropped. The
      mutation.yml pull_request job runs this against origin/main, so a
      threshold can only move up.

Report fields (gremlins internal/report/internal/output.go):
  test_efficacy       KILLED / (KILLED + LIVED) * 100
  mutations_coverage  (KILLED + LIVED) / (all covered + NOT COVERED) * 100
  mutants_killed / mutants_lived / mutants_not_viable / mutants_not_covered
  files[].mutations[] {type, status, line, column}

A missing report, a run with zero killed+lived mutants, or a target with
no recorded threshold are all failures. None of them may pass silently.
"""

import json
import os
import sys

RATCHET_SLACK = 2.0
DEFAULT_THRESHOLDS = os.path.join(
    os.path.dirname(os.path.abspath(__file__)), "..", ".github", "mutation-thresholds.json"
)


def load_thresholds(path):
    with open(path) as f:
        data = json.load(f)
    targets = data.get("targets")
    if not isinstance(targets, dict) or not targets:
        raise SystemExit(f"FAIL: {path} has no 'targets' map")
    for name, t in targets.items():
        if not isinstance(t.get("threshold"), (int, float)):
            raise SystemExit(f"FAIL: {path}: target {name} has no numeric 'threshold'")
    return targets


def summary(msg):
    print(msg)
    out = os.environ.get("GITHUB_STEP_SUMMARY")
    if out:
        with open(out, "a") as f:
            f.write(msg + "\n")


def gate(target, report, thresholds_path):
    targets = load_thresholds(thresholds_path)
    if target not in targets:
        print(f"FAIL: target {target} has no threshold in {thresholds_path}")
        return 1
    threshold = float(targets[target]["threshold"])
    if not os.path.isfile(report):
        print(f"FAIL: no gremlins report at {report} (gremlins did not run to completion)")
        return 1
    with open(report) as f:
        data = json.load(f)
    efficacy = float(data.get("test_efficacy", 0.0))
    coverage = float(data.get("mutations_coverage", 0.0))
    killed = int(data.get("mutants_killed", 0))
    lived = int(data.get("mutants_lived", 0))
    summary(f"### mutation: `{target}`")
    summary(f"- test efficacy: **{efficacy:.2f}%** (threshold {threshold:.2f}%)")
    summary(f"- mutant coverage: {coverage:.2f}%")
    summary(
        f"- killed {killed}, lived {lived}, not viable {int(data.get('mutants_not_viable', 0))}, "
        f"not covered {int(data.get('mutants_not_covered', 0))}"
    )
    live = []
    for fobj in data.get("files", []) or []:
        for m in fobj.get("mutations", []) or []:
            if m.get("status") == "LIVED":
                live.append(f"{fobj.get('file_name', '?')}:{m.get('line', '?')} [{m.get('type', '?')}]")
    if live:
        print(f"\nLive mutants ({len(live)}):")
        for loc in sorted(live)[:40]:
            print(f"  {loc}")
        if len(live) > 40:
            print(f"  ... and {len(live) - 40} more (see the artifact)")
    if killed + lived == 0:
        print("FAIL: zero killed+lived mutants; the run tested nothing")
        return 1
    if efficacy < threshold:
        print(f"FAIL: test efficacy {efficacy:.2f}% is below the {threshold:.2f}% threshold")
        return 1
    print(f"OK: test efficacy {efficacy:.2f}% >= {threshold:.2f}% threshold")
    proposed = efficacy - 5.0
    if proposed > threshold + RATCHET_SLACK:
        msg = (
            f"ratchet: {target} measured {efficacy:.2f}%; raise its threshold in "
            f".github/mutation-thresholds.json to {int(proposed)} (measured - 5)"
        )
        print(f"::warning title=mutation ratchet::{msg}")
        summary(f"- {msg}")
    return 0


def ratchet(old_path, new_path):
    old = load_thresholds(old_path)
    new = load_thresholds(new_path)
    bad = 0
    for name, t in sorted(old.items()):
        if name not in new:
            print(f"FAIL: target {name} was dropped from the thresholds file")
            bad += 1
            continue
        o, n = float(t["threshold"]), float(new[name]["threshold"])
        if n < o:
            print(f"FAIL: {name} threshold lowered {o:g} -> {n:g}; thresholds only ratchet up")
            bad += 1
        else:
            print(f"ok   {name}: {o:g} -> {n:g}")
    for name in sorted(set(new) - set(old)):
        print(f"ok   {name}: new target at {float(new[name]['threshold']):g}")
    return 1 if bad else 0


def main(argv):
    if len(argv) >= 3 and argv[0] == "gate":
        path = DEFAULT_THRESHOLDS
        if len(argv) == 5 and argv[3] == "--thresholds":
            path = argv[4]
        elif len(argv) != 3:
            raise SystemExit(__doc__)
        return gate(argv[1], argv[2], path)
    if len(argv) == 3 and argv[0] == "ratchet":
        return ratchet(argv[1], argv[2])
    raise SystemExit(__doc__)


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
