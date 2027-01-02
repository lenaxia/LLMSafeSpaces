#!/usr/bin/env bash
# Copyright (C) 2026 Michael Kao
# SPDX-License-Identifier: AGPL-3.0-or-later
#
# hack/ci-required-gate.sh — the body of every "Required: <workflow>"
# aggregator job (docs/ci/required-checks.md). The ruleset requires ONE
# check per workflow; this job `needs` every gating job in its workflow
# and runs under `if: always()`, so it reports on every event, including
# merge_group.
#
# Input: NEEDS_JSON = ${{ toJSON(needs) }}. Each needed job must have
# concluded "success" or "skipped" (a skipped lane is a path-gated lane
# the change does not touch). Anything else (failure, cancelled, or a
# missing result) fails the gate.
set -euo pipefail

: "${NEEDS_JSON:?NEEDS_JSON must carry toJSON(needs)}"

results=$(printf '%s' "$NEEDS_JSON" | jq -r 'to_entries[] | "\(.key)\t\(.value.result // "missing")"')
if [ -z "$results" ]; then
  echo "::error::no needed jobs: the aggregator must need every gating job"
  exit 1
fi

bad=0
while IFS=$'\t' read -r job result; do
  case "$result" in
    success | skipped) echo "ok   $job: $result" ;;
    *)
      echo "::error::required job '$job' concluded '$result'"
      bad=1
      ;;
  esac
done <<<"$results"
exit "$bad"
