#!/usr/bin/env bash
# Copyright (C) 2026 Michael Kao
# SPDX-License-Identifier: AGPL-3.0-or-later
#
# coverage-lane.sh WORKFLOW JOB OUTDIR
#
# Re-runs every `go test` command of WORKFLOW's JOB with coverage flags
# (cmd/covgate lanes: -race dropped, -covermode=atomic -coverpkg=./...
# -coverprofile=OUTDIR/<job>-NN.out added) — the coverage-pg and
# coverage-envtest jobs of ci.yml. The commands come from the workflow
# file itself, so the measured set is the gating lane's set by
# construction.
#
# A failing command is recorded in OUTDIR/failures.txt and annotated as
# a warning, and the run continues: the original lane owns pass/fail,
# this lane owns measurement (the coverage gate prints the failures next
# to the numbers they may have lowered). The script itself fails only
# when the command list cannot be produced.
set -euo pipefail

wf=${1:?usage: coverage-lane.sh WORKFLOW JOB OUTDIR}
job=${2:?usage: coverage-lane.sh WORKFLOW JOB OUTDIR}
out=${3:?usage: coverage-lane.sh WORKFLOW JOB OUTDIR}
covgate=${COVGATE:-./bin/covgate}

mkdir -p "$out"
cmds=$("$covgate" lanes --workflow "$wf" --job "$job" --out-dir "$out")
: >"$out/failures.txt"

n=0
failed=0
while IFS= read -r cmd; do
  [ -n "$cmd" ] || continue
  n=$((n + 1))
  echo "::group::[$n] $cmd"
  if ! bash -c "$cmd"; then
    failed=$((failed + 1))
    printf '%s\n' "$cmd" >>"$out/failures.txt"
    echo "::warning title=Coverage lane ${job}::command $n failed; ${wf} owns the test verdict, this profile may be partial: $cmd"
  fi
  echo "::endgroup::"
done <<<"$cmds"

echo "coverage lane ${job}: ${n} command(s), ${failed} failed; profiles in ${out}"
