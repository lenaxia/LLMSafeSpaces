#!/usr/bin/env bash
# Copyright (C) 2026 Michael Kao
# SPDX-License-Identifier: AGPL-3.0-or-later
#
# hack/ci-paths-changed.sh — job-level replacement for a workflow's
# `on.pull_request.paths` filter (docs/ci/required-checks.md).
#
# A workflow-level paths filter cannot back a required check: a PR that
# misses the paths never gets the check at all, and the merge queue (whose
# merge_group event has no paths support) waits for it forever. Lanes in
# the required set therefore always trigger, and their `changes` job pipes
# `git diff --name-only origin/main...HEAD` into this script; the lane job
# skips only on an explicit "false" (a skipped job satisfies a required
# check, and the lane's "Required: …" aggregator still runs).
#
# Usage: git diff --name-only A...B | hack/ci-paths-changed.sh PATTERN...
# PATTERN uses GitHub's paths-filter glob syntax: `**` matches across
# directories, `*` and `?` stay within one path segment.
#
# Prints "true" when any file matches any pattern, else "false". An empty
# file list prints "true": a diff that resolved to nothing is not evidence
# that the lane is unaffected, so the fast path fails safe.
set -euo pipefail

if [ "$#" -eq 0 ]; then
  echo "usage: $0 PATTERN... < changed-files" >&2
  exit 2
fi

glob_to_regex() {
  local glob=$1 out="" c i
  for ((i = 0; i < ${#glob}; i++)); do
    c=${glob:i:1}
    case "$c" in
      '*')
        if [ "${glob:i+1:1}" = '*' ]; then
          out+='.*'
          i=$((i + 1))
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

regexes=()
for p in "$@"; do
  regexes+=("$(glob_to_regex "$p")")
done

seen=false
while IFS= read -r f || [ -n "$f" ]; do
  [ -n "$f" ] || continue
  seen=true
  for re in "${regexes[@]}"; do
    if [[ "$f" =~ $re ]]; then
      echo true
      exit 0
    fi
  done
done

if [ "$seen" = false ]; then
  echo true
else
  echo false
fi
