#!/usr/bin/env bash
# Copyright (C) 2026 Michael Kao
# SPDX-License-Identifier: AGPL-3.0-or-later
#
# hack/ci-trusted-actor.sh — the ONE place that decides whether a workflow
# run may use the self-hosted CI runners (docs/ci/self-hosted-runners.md).
#
# Called by .github/workflows/ci-runner.yml (the reusable `runner` job every
# self-hosted-eligible workflow needs). It prints two outputs:
#
#   trusted=true|false   the run is same-repo AND its actors are allowlisted
#   label=<runs-on>      $CI_RUNNER when trusted and set, else the
#                        GitHub-hosted default (ubuntu-24.04)
#
# Trust rules, by event:
#   pull_request       head repo == this repo AND the PR author AND the
#                      actor (AND the re-run's triggering actor) are all on
#                      TRUSTED_ACTORS
#   push, merge_group,
#   workflow_dispatch  actor (and triggering actor) on TRUSTED_ACTORS
#   schedule           trusted: runs default-branch code, no PR input
#   anything else      untrusted — pull_request_target, issue_comment,
#                      workflow_run & co. never get a self-hosted runner
#
# Untrusted runs are never skipped by this script: they get the
# GitHub-hosted label and run there.
#
# Inputs (env): EVENT_NAME ACTOR TRIGGERING_ACTOR PR_AUTHOR PR_HEAD_REPO
# REPOSITORY CI_RUNNER; GITHUB_OUTPUT (optional — stdout otherwise).
set -euo pipefail

HOSTED_DEFAULT="ubuntu-24.04"

# The allowlist. Each entry is a deliberate trust decision: the owner and
# the bots that author PRs or pushes in this repo. Exact logins only.
TRUSTED_ACTORS=(
  "lenaxia"
  "agentic-actor-coder[bot]"
  "ai-workflows-propagation[bot]"
  "renovate[bot]"
  "github-actions[bot]"
)

is_trusted_actor() {
  local who="$1" a
  [ -n "$who" ] || return 1
  for a in "${TRUSTED_ACTORS[@]}"; do
    [ "$who" = "$a" ] && return 0
  done
  return 1
}

actors_trusted() {
  is_trusted_actor "${ACTOR:-}" || return 1
  if [ -n "${TRIGGERING_ACTOR:-}" ] && [ "${TRIGGERING_ACTOR}" != "${ACTOR:-}" ]; then
    is_trusted_actor "${TRIGGERING_ACTOR}" || return 1
  fi
  return 0
}

trusted=false
reason=""
case "${EVENT_NAME:-}" in
  pull_request)
    if [ -z "${REPOSITORY:-}" ] || [ "${PR_HEAD_REPO:-}" != "${REPOSITORY}" ]; then
      reason="PR head repo '${PR_HEAD_REPO:-}' is not ${REPOSITORY:-<unset>}"
    elif ! is_trusted_actor "${PR_AUTHOR:-}"; then
      reason="PR author '${PR_AUTHOR:-}' is not on the trusted-actor allowlist"
    elif ! actors_trusted; then
      reason="actor '${ACTOR:-}'/'${TRIGGERING_ACTOR:-}' is not on the trusted-actor allowlist"
    else
      trusted=true
    fi
    ;;
  push | merge_group | workflow_dispatch)
    if actors_trusted; then
      trusted=true
    else
      reason="actor '${ACTOR:-}'/'${TRIGGERING_ACTOR:-}' is not on the trusted-actor allowlist"
    fi
    ;;
  schedule)
    trusted=true
    ;;
  *)
    reason="event '${EVENT_NAME:-}' is never self-hosted-eligible"
    ;;
esac

label="$HOSTED_DEFAULT"
if [ "$trusted" = true ] && [ -n "${CI_RUNNER:-}" ]; then
  if [[ "${CI_RUNNER}" =~ ^[A-Za-z0-9._-]+$ ]]; then
    label="${CI_RUNNER}"
  else
    echo "::warning::CI_RUNNER '${CI_RUNNER}' is not a single runner label — using ${HOSTED_DEFAULT}"
  fi
fi

if [ "$trusted" = true ]; then
  echo "trusted run (${EVENT_NAME}) — runs-on: ${label}"
else
  echo "untrusted run: ${reason} — runs-on: ${label}"
fi

out="${GITHUB_OUTPUT:-/dev/stdout}"
{
  echo "trusted=${trusted}"
  echo "label=${label}"
} >>"$out"
