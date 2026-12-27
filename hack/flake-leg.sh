#!/usr/bin/env bash
# Copyright (C) 2026 Michael Kao
# SPDX-License-Identifier: AGPL-3.0-or-later
#
# hack/flake-leg.sh — run ONE real-binary integration leg -count=N under a
# stress profile and capture its test2json stream, for the nightly flake
# lane (.github/workflows/flake-nightly.yml; coverage audit S10 / gap 9).
#
# Profiles (all run the test binary with GOMAXPROCS=1):
#   gomaxprocs1  GOMAXPROCS=1 alone: every goroutine of the test (proxy,
#                tracker, authority, fanout) shares one P.
#   cpuquota     plus a cgroup-v2 CPU quota (cpu.max = QUOTA_PCT% of one
#                CPU) on the test, its opencode child and one busy loop.
#                The loop keeps the group at its quota, so CFS throttling
#                pauses every stage at arbitrary points. Without the loop
#                these legs are mostly idle and the quota never bites
#                (measured: nr_throttled 0). The step fails if
#                nr_throttled stays 0, because an unthrottled cell would
#                be false assurance.
#   netlag       plus loopback latency (tc netem on lo, LAG_MS ± LAG_MS/2,
#                default 100ms), so an in-memory counter runs ahead of
#                what the consumer one TCP hop downstream has ingested.
#   cpuquota and netlag need passwordless sudo (GitHub-hosted runners
#   have it).
#
# Measured against the pre-#2566 TestIntegration1722 (the S10 revert
# test): gomaxprocs1 0/5; cpuquota 1/5 and netlag-100 5/5, both failing
# with "expected: 2 actual: 3 … the published settle must carry the
# evidence status", the CI signature of #2566 Mode B. CPU contention
# without a quota (nice'd busy loops) gave 0/30 at nice 0–10 and starved
# opencode's boot at nice 15+, so it is not a profile.
#
# The test binary is compiled beforehand (unthrottled) by the workflow;
# this script only runs it. It runs in the package's source directory, as
# `go test` would.
#
# Env:
#   LEG_ID LEG_PKG LEG_RUN   leg name, package pattern, -run regex
#   LEG_TEST_BINARY          the compiled test binary (go test -c)
#   PROFILE                  gomaxprocs1 | cpuquota | netlag[-<ms>]
#   COUNT                    repetitions (-test.count)
#   QUOTA_PCT                cpuquota only; default 50
#   LAG_MS                   netlag only; default 100
#   TEST_TIMEOUT             -test.timeout for the whole binary; default 170m
#   FLAKE_OUT                output dir: meta.json, results.jsonl, and
#                            cpu.stat (cpuquota) / netem.stat (netlag)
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

# Busy loops competing for the CPU inside the cpuquota cgroup. Killed on
# exit.
hogs=()
start_hogs() {
    local n="$1" i
    for ((i = 0; i < n; i++)); do
        bash -c 'while :; do :; done' &
        hogs+=("$!")
    done
}
stop_hogs() { [[ ${#hogs[@]} -eq 0 ]] || kill "${hogs[@]}" 2>/dev/null || true; }
trap stop_hogs EXIT

echo "flake-leg: ${LEG_ID} — ${LEG_PKG} -run '${LEG_RUN}' -count=${COUNT}, profile=${PROFILE}"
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
        echo "flake-leg: cgroup ${cg} cpu.max=$(cat "${cg}/cpu.max"), 1 in-group busy loop"
        # The subshell moves ITSELF into the cgroup (its own pid, read
        # before the pipe: a pipeline's left side is another process);
        # the test binary, its opencode child and the in-group busy loop
        # inherit it. The busy loop keeps the group AT its quota, so CFS
        # throttling pauses every stage at arbitrary points and the test
        # threads queue behind the loop. A failed move is a hard error:
        # an unthrottled "cpuquota" cell would be false assurance.
        (
            self="${BASHPID}"
            echo "${self}" | sudo tee "${cg}/cgroup.procs" >/dev/null
            if ! grep -q "flake-leg-$$" /proc/self/cgroup; then
                echo "flake-leg: failed to enter ${cg} ($(cat /proc/self/cgroup))" >&2
                exit 2
            fi
            start_hogs 1
            rc2=0
            run_leg || rc2=$?
            stop_hogs
            exit "${rc2}"
        ) || rc=$?
        # Evidence the quota bit: nr_throttled / throttled_usec.
        tee "${FLAKE_OUT}/cpu.stat" <"${cg}/cpu.stat"
        if ! grep -qE '^nr_throttled [1-9]' "${cg}/cpu.stat"; then
            echo "flake-leg: the cpu quota never throttled — the profile did not apply" >&2
            [[ "${rc}" -ne 0 ]] || rc=3
        fi
        ;;
    netlag | netlag-*)
        # Loopback latency (tc netem on lo): every hop of the leg's
        # in-runner plumbing (opencode → the test's proxy → the tracker's
        # client; agentd ↔ opencode) is delayed by LAG_MS ± LAG_MS/2, so
        # frames reach the consumers of a stream later, and in a jittered
        # order relative to in-process signals (a proxy counter, a
        # channel, an authority state read). That is a lag injection
        # without editing the test: against the pre-#2566 1722 test it
        # reproduces Mode B 5/5 (the turn's own BUSY publication lands
        # after the test's non-blocking drain).
        ms="${LAG_MS:-100}"
        [[ "${PROFILE}" == netlag-* ]] && ms="${PROFILE#netlag-}"
        sudo tc qdisc replace dev lo root netem delay "${ms}ms" "$((ms / 2))ms"
        trap 'sudo tc qdisc del dev lo root 2>/dev/null || true; stop_hogs' EXIT
        echo "flake-leg: lo qdisc: $(tc qdisc show dev lo)"
        (run_leg) || rc=$?
        tc -s qdisc show dev lo | tee "${FLAKE_OUT}/netem.stat"
        sudo tc qdisc del dev lo root 2>/dev/null || true
        ;;
    *)
        echo "flake-leg: unknown PROFILE=${PROFILE}" >&2
        exit 2
        ;;
esac
echo "flake-leg: ${LEG_ID}/${PROFILE} exit ${rc}"
exit "${rc}"
