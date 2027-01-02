#!/usr/bin/env bash
# Copyright (C) 2026 Michael Kao
# SPDX-License-Identifier: AGPL-3.0-or-later
#
# hack/ci-filters.sh — the job-level path gate for the PR workflows
# (docs/ci/workflow-costs.md). Every filter lives in .github/ci-filters.txt;
# a workflow's `changes` job pipes `git diff --name-only origin/main...HEAD`
# into this script and gates each heavy job on one filter's output.
#
# Why job-level and not `on.pull_request.paths`: a workflow-level filter
# hides the whole workflow, so its required check ("Required: <workflow>",
# docs/ci/required-checks.md) never reports on an untouched PR. Here the
# workflow always runs, the gated job reports "skipped", and the
# aggregator counts skipped as passing.
#
# Usage:
#   git diff --name-only A...B | hack/ci-filters.sh [--filters FILE]
#   hack/ci-filters.sh --all [--filters FILE]
#
# Prints one `<filter>=true|false` line per filter, in file order, ready
# to append to $GITHUB_OUTPUT. A filter is true when at least one changed
# file matches it. --all prints every filter as true: non-PR events
# (push, merge_group, schedule, dispatch) always run the full set.
#
# Matching (gitignore style): a filter's patterns are read top to bottom
# and the LAST pattern that matches a file decides; a `!` pattern
# excludes. Globs follow GitHub's paths syntax: `**` crosses directories
# (`**/x` also matches a top-level `x`), `*` and `?` stay within one path
# segment.
#
# Fail-safe: an empty file list prints every filter as true (a diff that
# resolved to nothing is no evidence a lane is unaffected).
set -euo pipefail

filters_file=".github/ci-filters.txt"
all=false
while [ "$#" -gt 0 ]; do
  case "$1" in
    --all) all=true ;;
    --filters)
      filters_file=${2:?--filters needs a file}
      shift
      ;;
    *)
      echo "usage: $0 [--all] [--filters FILE] < changed-files" >&2
      exit 2
      ;;
  esac
  shift
done

glob_to_regex() {
  local glob=$1 out="" c i
  for ((i = 0; i < ${#glob}; i++)); do
    c=${glob:i:1}
    case "$c" in
      '*')
        if [ "${glob:i+1:1}" = '*' ]; then
          if [ "${glob:i+2:1}" = '/' ]; then
            out+='(.*/)?'
            i=$((i + 2))
          else
            out+='.*'
            i=$((i + 1))
          fi
        else
          out+='[^/]*'
        fi
        ;;
      '?') out+='[^/]' ;;
      '.' | '+' | '(' | ')' | '[' | ']' | '{' | '}' | '^' | '$' | '|' | '\') out+="\\$c" ;;
      *) out+="$c" ;;
    esac
  done
  printf '^%s$' "$out"
}

names=()
declare -A seen_name=()
pat_filter=()
pat_neg=()
pat_re=()
while read -r name pattern rest || [ -n "${name:-}" ]; do
  case "${name:-}" in '' | '#'*) continue ;; esac
  if [ -z "${pattern:-}" ] || [ -n "${rest:-}" ]; then
    echo "$filters_file: want '<filter> <pattern>', got: $name ${pattern:-} ${rest:-}" >&2
    exit 2
  fi
  if [ -z "${seen_name[$name]:-}" ]; then
    seen_name[$name]=1
    names+=("$name")
  fi
  neg=false
  if [ "${pattern:0:1}" = '!' ]; then
    neg=true
    pattern=${pattern:1}
  fi
  pat_filter+=("$name")
  pat_neg+=("$neg")
  pat_re+=("$(glob_to_regex "$pattern")")
done <"$filters_file"

if [ "${#names[@]}" -eq 0 ]; then
  echo "$filters_file defines no filters" >&2
  exit 2
fi

declare -A hit=()
if [ "$all" = true ]; then
  for n in "${names[@]}"; do hit[$n]=true; done
else
  files=()
  while IFS= read -r f || [ -n "$f" ]; do
    [ -n "$f" ] && files+=("$f")
  done
  if [ "${#files[@]}" -eq 0 ]; then
    for n in "${names[@]}"; do hit[$n]=true; done
  fi
  for f in ${files[@]+"${files[@]}"}; do
    declare -A verdict=()
    for ((k = 0; k < ${#pat_re[@]}; k++)); do
      if [[ "$f" =~ ${pat_re[k]} ]]; then
        if [ "${pat_neg[k]}" = true ]; then
          verdict[${pat_filter[k]}]=false
        else
          verdict[${pat_filter[k]}]=true
        fi
      fi
    done
    for n in "${!verdict[@]}"; do
      [ "${verdict[$n]}" = true ] && hit[$n]=true
    done
    unset verdict
  done
fi

for n in "${names[@]}"; do
  echo "$n=${hit[$n]:-false}"
done
