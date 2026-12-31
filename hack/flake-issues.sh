#!/usr/bin/env bash
# Copyright (C) 2026 Michael Kao
# SPDX-License-Identifier: AGPL-3.0-or-later
#
# hack/flake-issues.sh — open or update one issue per flaky test found by
# the nightly flake lane (.github/workflows/flake-nightly.yml; coverage
# audit S10 / gap 9). cmd/flakereport decides which tests are above the
# threshold and renders each issue body; this script only talks to gh.
#
#   For each "<title>\t<body-file>" line of FLAKY_TSV:
#     an open issue with the flaky-test label and exactly that title
#       → comment the new body on it (one issue per test, never duplicates);
#     otherwise → open one with the label.
#   A test that drops back under the threshold is not auto-closed: a
#   flake that goes quiet for two weeks is not fixed. A human closes the
#   issue with the fix.
#
# Usage: flake-issues.sh FLAKY_TSV BASE_DIR
#   FLAKY_TSV  cmd/flakereport's flaky.tsv (may be empty: no-op)
#   BASE_DIR   the directory the body paths in FLAKY_TSV are relative to
# Env:
#   GH_TOKEN           token with issues:write
#   GITHUB_REPOSITORY  owner/repo
#   FLAKE_LABEL        default "flaky-test"
#   DRY_RUN            "1" = print what would be filed, call no write API
#                      (PR runs: a PR's red is not a nightly verdict)
#
# Every gh call goes through `gh` on PATH, so tests substitute a fake.
set -euo pipefail

tsv="${1:?usage: flake-issues.sh FLAKY_TSV BASE_DIR}"
base="${2:?usage: flake-issues.sh FLAKY_TSV BASE_DIR}"
: "${GITHUB_REPOSITORY:?}"
label="${FLAKE_LABEL:-flaky-test}"
dry="${DRY_RUN:-0}"

if [[ ! -s "${tsv}" ]]; then
    echo "flake-issues: no test above the threshold — nothing to file"
    exit 0
fi

if [[ "${dry}" != "1" ]]; then
    gh label create "${label}" --repo "${GITHUB_REPOSITORY}" --color FBCA04 \
        --description "A test whose nightly flake-lane failure rate is above the threshold" \
        >/dev/null 2>&1 || true
fi

opened=0
updated=0
while IFS=$'\t' read -r title body; do
    [[ -n "${title}" ]] || continue
    bodyfile="${base}/${body}"
    [[ -f "${bodyfile}" ]] || { echo "flake-issues: missing body ${bodyfile}" >&2; exit 1; }
    if [[ "${dry}" == "1" ]]; then
        echo "flake-issues: DRY_RUN would open or update: ${title}"
        continue
    fi
    # Exact-title match among open flaky-test issues (search is fuzzy;
    # the jq filter is not).
    issue=$(gh issue list --repo "${GITHUB_REPOSITORY}" --label "${label}" --state open \
        --search "\"${title#Flaky test: }\" in:title" --limit 50 --json number,title \
        --jq "map(select(.title == $(jq -Rn --arg t "${title}" '$t'))) | sort_by(.number) | .[0].number // empty")
    if [[ -n "${issue}" ]]; then
        gh issue comment "${issue}" --repo "${GITHUB_REPOSITORY}" --body-file "${bodyfile}"
        echo "flake-issues: updated #${issue} — ${title}"
        updated=$((updated + 1))
    else
        url=$(gh issue create --repo "${GITHUB_REPOSITORY}" --label "${label}" \
            --title "${title}" --body-file "${bodyfile}")
        echo "flake-issues: opened ${url} — ${title}"
        opened=$((opened + 1))
    fi
done <"${tsv}"
echo "flake-issues: opened ${opened}, updated ${updated}"
