#!/usr/bin/env bash
# Copyright (C) 2026 Michael Kao
# SPDX-License-Identifier: AGPL-3.0-or-later
#
# coverage-base.sh OUTDIR — the coverage-delta job's base lookup (ci.yml).
#
# Run in a pull_request checkout (HEAD = the merge ref; HEAD^1 = the base
# commit this run was measured against). Writes into OUTDIR:
#   changed.txt            the PR's changed paths (HEAD^1..HEAD)
#   note.txt               one line describing which base was used
#   coverage-summary.json  the base summary, when one was found
#   intervening.txt        paths changed between the summary's commit and
#                          HEAD^1 (empty when the summary IS for HEAD^1)
#
# The base summary is the coverage-summary artifact of a CI run whose
# head is HEAD^1 on BASE_REF, else of the nearest first-parent ancestor
# that has one (the base's own run may still be running, or was
# [skip ci]); at most MAX_ANCESTORS commits are tried. Lookup failures
# degrade to "no base" — the delta is then reported, not enforced.
set -euo pipefail

out=${1:?usage: coverage-base.sh OUTDIR}
: "${REPO:?REPO (owner/name) is required}"
: "${BASE_REF:?BASE_REF is required}"
gh=${GH:-gh}
max=${MAX_ANCESTORS:-50}

mkdir -p "$out"
base=$(git rev-parse HEAD^1)
git diff --name-only "$base" HEAD >"$out/changed.txt"

found_sha=""
found_id=""
for sha in $(git rev-list --first-parent -n "$max" "$base"); do
  runs=$("$gh" api "repos/${REPO}/actions/workflows/ci.yml/runs?head_sha=${sha}&per_page=20" \
    --jq ".workflow_runs[] | select(.head_branch == \"${BASE_REF}\") | .id" 2>/dev/null) || runs=""
  for run in $runs; do
    aid=$("$gh" api "repos/${REPO}/actions/runs/${run}/artifacts?name=coverage-summary" \
      --jq '[.artifacts[] | select(.expired | not)][0].id // empty' 2>/dev/null) || aid=""
    if [ -n "$aid" ]; then
      found_sha=$sha
      found_id=$aid
      break 2
    fi
  done
done

if [ -z "$found_id" ]; then
  echo "no coverage-summary artifact for the PR base ${base:0:10} or its ${max} first-parent ancestors on ${BASE_REF}" >"$out/note.txt"
  cat "$out/note.txt"
  exit 0
fi

if ! "$gh" api "repos/${REPO}/actions/artifacts/${found_id}/zip" >"$out/base.zip" ||
  ! unzip -o -q "$out/base.zip" coverage-summary.json -d "$out"; then
  rm -f "$out/coverage-summary.json"
  echo "the base summary artifact ${found_id} (commit ${found_sha:0:10}) could not be downloaded" >"$out/note.txt"
  cat "$out/note.txt"
  exit 0
fi

git diff --name-only "$found_sha" "$base" >"$out/intervening.txt"
if [ "$found_sha" = "$base" ]; then
  echo "Base: ${base:0:10} (the PR's base commit)." >"$out/note.txt"
else
  ahead=$(git rev-list --count "${found_sha}..${base}")
  echo "Base summary from ${found_sha:0:10}, ${ahead} commit(s) before the PR base ${base:0:10} (whose CI summary is not available yet); packages those commits touched are inconclusive, not blocking." >"$out/note.txt"
fi
cat "$out/note.txt"
