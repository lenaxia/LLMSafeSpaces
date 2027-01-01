#!/usr/bin/env bash
# Copyright (C) 2026 Michael Kao
# SPDX-License-Identifier: AGPL-3.0-or-later
#
# hack/ci-trusted-actor.sh — the ONE place that decides whether a workflow
# run may use the self-hosted CI runners (docs/ci/self-hosted-runners.md).
#
# There is no runner-selection job: every self-hosted-eligible job decides
# in its own `runs-on`, with one shared expression this script renders from
# the TRUSTED_ACTORS allowlist below. The workflows carry verbatim copies;
# tests/ghaworkflows/self_hosted_runners_test.go fails on any copy that
# drifts from this script's output, and `sync` rewrites them all.
#
#   runs-on    the heavy-job runs-on:
#              ${{ (<trusted>) && vars.CI_RUNNER || 'ubuntu-24.04' }}
#   if         the guard for jobs pinned to a self-hosted label:
#              ${{ <trusted> }}
#   predicate  <trusted> alone
#   sync       rewrite every workflow's copies (runs-on lines that read
#              vars.CI_RUNNER, if lines that test github.triggering_actor)
#   check      exit 1 if `sync` would change anything
#
# <trusted>, by event:
#   pull_request       head repo == this repo AND the PR author AND the
#                      actor AND the (re-run's) triggering actor are all on
#                      TRUSTED_ACTORS
#   push,
#   workflow_dispatch  actor and triggering actor on TRUSTED_ACTORS
#   schedule           trusted: runs default-branch code, no PR input
#   merge_group        untrusted (always GitHub-hosted). The repo is public
#                      and takes fork PRs; a merge group can carry an
#                      approved fork PR, and the event names no PR author
#                      that runs-on could check (only the queue bot as
#                      actor). So a merge-queue run never gets a
#                      self-hosted runner. The push to main that follows a
#                      queued merge (actor github-merge-queue[bot]) does.
#   anything else      untrusted — pull_request_target, issue_comment,
#                      workflow_run & co. never get a self-hosted runner
#
# Untrusted runs are never skipped by runs-on: they get ubuntu-24.04. An
# unset (or empty) vars.CI_RUNNER is falsy, so it also yields ubuntu-24.04:
# deleting the variable is the rollback.
set -euo pipefail

HOSTED_DEFAULT="ubuntu-24.04"

# The allowlist. Each entry is a deliberate trust decision: the owner and
# the bots that author PRs or pushes in this repo. Exact logins only (the
# expression compares case-insensitively, as GitHub logins are).
TRUSTED_ACTORS=(
  "lenaxia"
  "agentic-actor-coder[bot]"
  "ai-workflows-propagation[bot]"
  "renovate[bot]"
  "github-actions[bot]"
  # The merge queue's own bot: actor of the push to main after a queued
  # merge. It only ever appears as a push/merge_group actor, never as a
  # PR author, and merge_group is excluded from trust below.
  "github-merge-queue[bot]"
)

list_json() {
  local out="" a
  for a in "${TRUSTED_ACTORS[@]}"; do
    out+="${out:+,}\"${a}\""
  done
  printf '[%s]' "$out"
}

predicate() {
  local l
  l="fromJSON('$(list_json)')"
  printf '%s' "github.event_name == 'schedule' || contains(${l}, github.actor) && (!github.triggering_actor || contains(${l}, github.triggering_actor)) && (github.event_name == 'push' || github.event_name == 'workflow_dispatch' || github.event_name == 'pull_request' && github.event.pull_request.head.repo.full_name == github.repository && contains(${l}, github.event.pull_request.user.login))"
}

runs_on_expr() {
  printf '${{ (%s) && vars.CI_RUNNER || '"'"'%s'"'"' }}' "$(predicate)" "$HOSTED_DEFAULT"
}

if_expr() {
  printf '${{ %s }}' "$(predicate)"
}

# A hosted carve-out keeps some matrix cells GitHub-hosted in front of the
# shared expression; sync preserves it:
#   ${{ matrix.<key> == '<value>' && '<hosted label>' || (<trusted>) && ... }}
#   ${{ (matrix.<key> == '<a>' || matrix.<key> == '<b>') && '<hosted label>' || ... }}
CARVE_EQ="matrix[.][A-Za-z0-9_-]+ == '[^']+'"
CARVE_RE="[$][{][{] (${CARVE_EQ}|[(]${CARVE_EQ}( [|][|] ${CARVE_EQ})+[)]) && '[^']+' [|][|] "

# rewrite FILE: print FILE with every copy replaced by the current render.
rewrite() {
  RUNS_ON="$(runs_on_expr)" IF_EXPR="$(if_expr)" CARVE_RE="$CARVE_RE" awk '
    /^[[:space:]]*runs-on:[[:space:]]*\$\{\{.*vars\.CI_RUNNER.*\}\}[[:space:]]*$/ {
      match($0, /^[[:space:]]*/); ind = substr($0, 1, RLENGTH); ro = ENVIRON["RUNS_ON"]
      if (match($0, ENVIRON["CARVE_RE"])) ro = substr($0, RSTART, RLENGTH) substr(ro, 5)
      print ind "runs-on: " ro; next
    }
    /^[[:space:]]*if:[[:space:]]*\$\{\{.*github\.triggering_actor.*\}\}[[:space:]]*$/ {
      match($0, /^[[:space:]]*/); print substr($0, 1, RLENGTH) "if: " ENVIRON["IF_EXPR"]; next
    }
    { print }
  ' "$1"
}

workflows() {
  local root
  root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
  ls "$root"/.github/workflows/*.yml "$root"/.github/workflows/*.yaml 2>/dev/null || true
}

case "${1:-}" in
  runs-on) runs_on_expr; echo ;;
  if) if_expr; echo ;;
  predicate) predicate; echo ;;
  sync | check)
    drift=0
    while IFS= read -r f; do
      [ -n "$f" ] || continue
      tmp="$(mktemp)"
      rewrite "$f" >"$tmp"
      if ! cmp -s "$f" "$tmp"; then
        drift=1
        if [ "$1" = sync ]; then
          cat "$tmp" >"$f"
          echo "synced ${f##*/}"
        else
          echo "drift: ${f##*/} (run hack/ci-trusted-actor.sh sync)"
        fi
      fi
      rm -f "$tmp"
    done < <(workflows)
    [ "$1" = sync ] || exit "$drift"
    ;;
  *)
    echo "usage: $0 runs-on|if|predicate|sync|check" >&2
    exit 2
    ;;
esac
