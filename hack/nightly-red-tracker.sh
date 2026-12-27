#!/usr/bin/env bash
# Copyright (C) 2026 Michael Kao
# SPDX-License-Identifier: AGPL-3.0-or-later
#
# hack/nightly-red-tracker.sh — make a scheduled lane's red LOUD.
#
# The e2e-nightly (kind) lane was red for four months (2026-08-27 →
# 2026-12-26, 40/40 scheduled runs) with nobody noticing, and
# us2-kind-integration was red for the same window. A failing scheduled run
# produced only an Actions badge. This script runs as the final job of a
# scheduled workflow and keeps ONE tracking issue per lane in step with
# the lane's verdict:
#
#   failure → if an open issue carries the lane's label, comment on it
#             (run URL, failed jobs/steps, consecutive-red count);
#             otherwise open one. Re-reds of a closed lane open a new
#             issue (each red streak gets its own tracker).
#   success → if an open tracker exists, comment the green run and
#             close it.
#   other   → (cancelled / skipped) no-op: a superseded run is not a
#             verdict.
#
# Usage: nightly-red-tracker.sh RESULT
#   RESULT   the needs.<job>.result of the lane job (success|failure|
#            cancelled|skipped)
# Env (all required except where noted):
#   GH_TOKEN             token with issues:write (+ actions:read for steps)
#   GITHUB_REPOSITORY    owner/repo
#   GITHUB_RUN_ID        the lane run being reported
#   GITHUB_SERVER_URL    default https://github.com
#   TRACKER_LANE         human lane name, e.g. "E2E Nightly (kind)"
#   TRACKER_LABEL        the lane's tracking label, e.g. "e2e-nightly-red"
#   GITHUB_SHA           (optional) the commit under test
#
# Every gh call goes through `gh` on PATH, so tests substitute a fake.
set -euo pipefail

result="${1:?usage: nightly-red-tracker.sh RESULT}"
: "${GITHUB_REPOSITORY:?}" "${GITHUB_RUN_ID:?}" "${TRACKER_LANE:?}" "${TRACKER_LABEL:?}"
server="${GITHUB_SERVER_URL:-https://github.com}"
run_url="${server}/${GITHUB_REPOSITORY}/actions/runs/${GITHUB_RUN_ID}"
sha="${GITHUB_SHA:-unknown}"
marker="<!-- nightly-red-tracker:${TRACKER_LABEL} -->"

case "${result}" in
    success | failure) ;;
    *)
        echo "nightly-red-tracker: result=${result} — not a verdict, no-op"
        exit 0
        ;;
esac

# The open tracker for this lane, if any (oldest first — there should be
# at most one; if a human opened duplicates we keep feeding the oldest).
issue=$(gh issue list --repo "${GITHUB_REPOSITORY}" --label "${TRACKER_LABEL}" \
    --state open --json number --jq 'sort_by(.number) | .[0].number // empty')

if [[ "${result}" == "success" ]]; then
    if [[ -z "${issue}" ]]; then
        echo "nightly-red-tracker: ${TRACKER_LANE} green, no open tracker — nothing to do"
        exit 0
    fi
    gh issue comment "${issue}" --repo "${GITHUB_REPOSITORY}" \
        --body "${marker}
✅ **${TRACKER_LANE} is green again**: ${run_url} (commit \`${sha}\`). Closing this tracker. A future red opens a new one."
    gh issue close "${issue}" --repo "${GITHUB_REPOSITORY}" --reason completed
    echo "nightly-red-tracker: closed #${issue}"
    exit 0
fi

# failure — gather the failing jobs/steps so the tracker says WHAT is red
# without a log dive. Best-effort: a permissions hiccup must not stop the
# issue from being filed (the issue is the point).
failed=$(gh run view "${GITHUB_RUN_ID}" --repo "${GITHUB_REPOSITORY}" --json jobs --jq '
    [.jobs[] | select(.conclusion == "failure") as $j
     | ($j.steps // [] | map(select(.conclusion == "failure") | .name)) as $s
     | "- **\($j.name)**" + (if ($s | length) > 0 then ": " + ($s | join(", ")) else "" end)]
    | join("\n")' 2>/dev/null) || failed=""
[[ -n "${failed}" ]] || failed="- (could not list failed steps; see the run)"

if [[ -z "${issue}" ]]; then
    gh label create "${TRACKER_LABEL}" --repo "${GITHUB_REPOSITORY}" \
        --color B60205 --description "Open while the ${TRACKER_LANE} scheduled lane is red" \
        >/dev/null 2>&1 || true
    url=$(gh issue create --repo "${GITHUB_REPOSITORY}" --label "${TRACKER_LABEL}" \
        --title "${TRACKER_LANE} is red" \
        --body "${marker}
❌ The scheduled **${TRACKER_LANE}** lane failed: ${run_url} (commit \`${sha}\`).

Failed:
${failed}

This issue was opened by \`hack/nightly-red-tracker.sh\`. Every later red run comments here with a streak count, and the first green run closes it. Consecutive red runs: **1**.")
    echo "nightly-red-tracker: opened ${url}"
    exit 0
fi

# Streak = 1 + the red reports already on this tracker (the opening body
# counts as the first).
prior=$(gh issue view "${issue}" --repo "${GITHUB_REPOSITORY}" --json comments \
    --jq "[.comments[] | select(.body | contains(\"${marker}\")) | select(.body | contains(\"❌\"))] | length" \
    2>/dev/null) || prior=0
streak=$((prior + 2))
gh issue comment "${issue}" --repo "${GITHUB_REPOSITORY}" \
    --body "${marker}
❌ Still red: ${run_url} (commit \`${sha}\`). Consecutive red runs: **${streak}**.

Failed:
${failed}"
echo "nightly-red-tracker: updated #${issue} (streak ${streak})"
