#!/usr/bin/env bash
# Copyright (C) 2026 Michael Kao
# SPDX-License-Identifier: AGPL-3.0-or-later
#
# hack/flake-leg.sh — run ONE real-binary integration leg -count=N under a
# stress profile and capture its test2json stream, for the nightly flake
# lane (.github/workflows/flake-nightly.yml; coverage audit S10 / gap 9).
#
# Profiles:
#   gomaxprocs1  GOMAXPROCS=1: every goroutine of the test (proxy,
#                tracker, authority, fanout) shares one P, so the
#                cross-stage orderings the #2566 races depended on
#                (frame folded after Reconcile; BUSY published after the
#                drain) come up far more often than on a 4-vCPU runner.
#   cpuquota     GOMAXPROCS=1 plus a cgroup-v2 CPU quota on the test AND
#                its opencode child (cpu.max = QUOTA_PCT% of one CPU).
#                CFS throttling pauses the whole group for the rest of
#                each 100ms period: a lag injection on every stage at
#                once, at arbitrary points. Needs passwordless sudo (the
#                GitHub-hosted runners have it).
#
# The test binary is compiled beforehand (unthrottled) by the workflow;
# this script only runs it. It runs in the package's source directory, as
# `go test` would.
#
# Env:
#   LEG_ID LEG_PKG LEG_RUN   leg name, package pattern, -run regex
#   LEG_TEST_BINARY          the compiled test binary (go test -c)
#   PROFILE                  gomaxprocs1 | cpuquota
#   COUNT                    repetitions (-test.count)
#   QUOTA_PCT                cpuquota only; default 50
#   TEST_TIMEOUT             -test.timeout for the whole binary; default 170m
#   FLAKE_OUT                output dir: meta.json, results.jsonl, cpu.stat
# Exit status: the test binary's.
set -euo pipefail

: "${LEG_ID:?}" "${LEG_PKG:?}" "${LEG_RUN:?}" "${LEG_TEST_BINARY:?}" "${PROFILE:?}" "${COUNT:?}" "${FLAKE_OUT:?}"
quota="${QUOTA_PCT:-50}"
timeout="${TEST_TIMEOUT:-170m}"

mkdir -p "${FLAKE_OUT}"
printf '{"leg":"%s","profile":"%s"}\n' "${LEG_ID}" "${PROFILE}" >"${FLAKE_OUT}/meta.json"

pkgdir=$(go list -tags=integration -f '{{.Dir}}' "${LEG_PKG}")
importpath=$(go list -tags=integration -f '{{.ImportPath}}' "${LEG_PKG}")
results="${FLAKE_OUT}/results.jsonl"

run_leg() {
    cd "${pkgdir}"
    GOMAXPROCS=1 go tool test2json -t -p "${importpath}" "${LEG_TEST_BINARY}" \
        -test.v=test2json -test.run "${LEG_RUN}" -test.count "${COUNT}" -test.timeout "${timeout}" |
        tee "${results}" | jq --unbuffered -rj 'select(.Action == "output") | .Output'
}

echo "flake-leg: ${LEG_ID} — ${LEG_PKG} -run '${LEG_RUN}' -count=${COUNT}, profile=${PROFILE}, GOMAXPROCS=1"
rc=0
case "${PROFILE}" in
    gomaxprocs1)
        (run_leg) || rc=$?
        ;;
    cpuquota)
        root=/sys/fs/cgroup
        cg="${root}/flake-leg-$$"
        grep -qw cpu "${root}/cgroup.subtree_control" ||
            echo "+cpu" | sudo tee "${root}/cgroup.subtree_control" >/dev/null
        sudo mkdir -p "${cg}"
        echo "$((quota * 1000)) 100000" | sudo tee "${cg}/cpu.max" >/dev/null
        echo "flake-leg: cgroup ${cg} cpu.max=$(cat "${cg}/cpu.max")"
        # The subshell moves ITSELF into the cgroup; the test binary and
        # its opencode child inherit it. The parent stays unthrottled.
        (
            echo "${BASHPID}" | sudo tee "${cg}/cgroup.procs" >/dev/null
            run_leg
        ) || rc=$?
        # Evidence the quota bit: nr_throttled / throttled_usec.
        cat "${cg}/cpu.stat" | tee "${FLAKE_OUT}/cpu.stat"
        ;;
    *)
        echo "flake-leg: unknown PROFILE=${PROFILE}" >&2
        exit 2
        ;;
esac
echo "flake-leg: ${LEG_ID}/${PROFILE} exit ${rc}"
exit "${rc}"
