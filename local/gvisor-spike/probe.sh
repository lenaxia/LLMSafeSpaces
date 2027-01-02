#!/usr/bin/env bash
# Copyright (C) 2027 Michael Kao
# SPDX-License-Identifier: AGPL-3.0-or-later
#
# probe.sh — the gVisor workspace spike's in-pod battery. Runs INSIDE the
# workspace-shaped main container (uid 1000, read-only rootfs, caps
# dropped, RuntimeDefault seccomp, PVC subPaths for /workspace, /home and
# /tmp) under either runtime; prints `R <key> <value>` lines. Every probe
# is wrapped: a broken feature is recorded as a value, never an abort.
#
# Usage: probe.sh <round-label>
set -uo pipefail

ROUND="${1:-r1}"
P="python3 ${SPIKE_DIR:-/spike}/probe.py"
W=/workspace/spike-$ROUND
mkdir -p "$W"

r() { printf 'R %s %s\n' "$1" "$2"; }
# t <key> <cmd...>: wall-clock seconds of a command, or fail:<rc>.
t() {
    local key=$1; shift
    local s e rc
    s=$(date +%s.%N)
    "$@" >"$W/$key.log" 2>&1
    rc=$?
    e=$(date +%s.%N)
    if [ "$rc" -eq 0 ]; then
        r "$key" "$(awk -v a="$s" -v b="$e" 'BEGIN{printf "%.3f", b-a}')"
    else
        r "$key" "fail:$rc:$(tail -c 160 "$W/$key.log" | tr '\n ' '|_')"
    fi
}

# --- facts --------------------------------------------------------------------
r kernel "$(uname -r)"
r id "$(id -u):$(id -g)"
r nproc "$(nproc)"
r mem_total_kb "$(awk '/MemTotal/{print $2}' /proc/meminfo)"
r dmesg_runsc "$(dmesg 2>/dev/null | grep -c -i gvisor || true)"
r mount_workspace "$(awk '$2=="/workspace"{print $3}' /proc/mounts | head -1)"
r mount_sandbox_runtime "$(awk '$2=="/sandbox-runtime"{print $3}' /proc/mounts | head -1)"
r mount_agentd "$(awk '$2=="/agentd"{print $3}' /proc/mounts | head -1)"
r docker_cli "$(command -v docker podman buildah 2>/dev/null | tr '\n' ',' || true)"
r docker_sock "$([ -S /var/run/docker.sock ] && echo present || echo absent)"
$P cgroup cgroup

# --- delivered binaries (image volumes) ----------------------------------------
t agentd_exec sh -c 'echo "token=abc" | /agentd/usr/local/bin/workspace-agentd redact'
t opencode_version /opencode/usr/local/bin/opencode --version
t pi_version /pi/pi --version

# opencode serve: time to a listening port, then request latency — the
# harness process agentd supervises on :4096.
OC_PORT=14096
s=$(date +%s.%N)
( cd "$W" && HOME=/home/sandbox exec /opencode/usr/local/bin/opencode serve --hostname 127.0.0.1 --port $OC_PORT ) >"$W/opencode-serve.log" 2>&1 &
OC_PID=$!
ready=""
for _ in $(seq 1 600); do
    if curl -fsS -o /dev/null "http://127.0.0.1:$OC_PORT/config" 2>/dev/null; then ready=1; break; fi
    kill -0 "$OC_PID" 2>/dev/null || break
    sleep 0.1
done
e=$(date +%s.%N)
if [ -n "$ready" ]; then
    r opencode_serve_ready_s "$(awk -v a="$s" -v b="$e" 'BEGIN{printf "%.3f", b-a}')"
    lat=()
    for _ in $(seq 1 30); do
        lat+=("$(curl -fsS -o /dev/null -w '%{time_total}' "http://127.0.0.1:$OC_PORT/config")")
    done
    r opencode_config_p50_ms "$(printf '%s\n' "${lat[@]}" | sort -n | awk '{a[NR]=$1} END{printf "%.2f", a[int((NR+1)/2)]*1000}')"
    r opencode_rss_kb "$(awk '/VmRSS/{print $2}' /proc/$OC_PID/status 2>/dev/null || echo na)"
else
    r opencode_serve_ready_s "fail:$(tail -c 200 "$W/opencode-serve.log" | tr '\n ' '|_')"
fi
kill "$OC_PID" 2>/dev/null; wait "$OC_PID" 2>/dev/null

# pi: the second harness (bun-compiled) — one non-interactive start.
t pi_help /pi/pi --help

# --- kernel-surface compatibility --------------------------------------------------
$P inotify_pvc inotify_local "$W/inotify"
$P inotify_tmpfs inotify_local /sandbox-runtime/inotify
$P pty pty
$P io_uring io_uring
$P shm shm
# unix socket on the Memory emptyDir the agentd sidecar shares with
# this container (server + client here; the sidecar split itself is
# the cross-container proof: the pod only goes Ready through it).
$P unix_server_bg unix_server /sandbox-runtime/spike-$ROUND.sock 20 &
sleep 1
$P unix_emptydir unix_client /sandbox-runtime/spike-$ROUND.sock
wait

# ptrace: a traced child (TRACEME, the strace/gdb-run shape) and an
# attach to a running sibling (the gdb -p / py-spy shape).
cat >"$W/pt.c" <<'EOF'
#include <signal.h>
#include <stdio.h>
#include <stdlib.h>
#include <sys/ptrace.h>
#include <sys/types.h>
#include <sys/wait.h>
#include <unistd.h>
int main(int argc, char **argv) {
    if (argc > 1) { /* attach mode */
        pid_t p = (pid_t)atoi(argv[1]);
        if (ptrace(PTRACE_ATTACH, p, 0, 0) != 0) { perror("attach"); return 2; }
        int st; waitpid(p, &st, 0);
        ptrace(PTRACE_DETACH, p, 0, 0);
        puts("attach-ok"); return 0;
    }
    pid_t c = fork();
    if (c == 0) { ptrace(PTRACE_TRACEME, 0, 0, 0); raise(SIGSTOP); execl("/bin/true", "true", (char *)0); _exit(127); }
    int st, n = 0; waitpid(c, &st, 0);
    while (1) {
        if (ptrace(PTRACE_SYSCALL, c, 0, 0) != 0) { perror("syscall"); return 3; }
        waitpid(c, &st, 0);
        if (WIFEXITED(st)) break;
        n++;
    }
    printf("traceme-ok stops=%d\n", n); return 0;
}
EOF
t gcc_compile_ptrace gcc -O1 -o "$W/pt" "$W/pt.c"
if [ -x "$W/pt" ]; then
    r ptrace_traceme "$("$W/pt" 2>&1 | tr ' \n' '_|')"
    sleep 30 & SPID=$!
    r ptrace_attach "$("$W/pt" "$SPID" 2>&1 | tr ' \n' '_|')"
    kill "$SPID" 2>/dev/null
fi

# --- tool-call latency proxies ------------------------------------------------------
$P spawn_true spawn 300
t bash_toolcall_x50 bash -c 'for i in $(seq 50); do bash -c "cd /workspace && ls -la >/dev/null && git --version >/dev/null"; done'
t python_start_x20 bash -c 'for i in $(seq 20); do python3 -c pass; done'
t node_start_x20 bash -c 'for i in $(seq 20); do node -e 0; done'
$P stat_us_pvc stat_loop /workspace 100000
$P stat_us_tmpfs stat_loop /sandbox-runtime 100000

# --- filesystem ------------------------------------------------------------------
$P smallfiles_pvc small_files "$W/small" 5000
$P smallfiles_tmp small_files "/tmp/spike-small-$ROUND" 5000
$P fsync_pvc fsync "$W/fsync.dat" 300
t dd_write_256m_fsync dd if=/dev/zero of="$W/big" bs=1M count=256 conv=fsync
t dd_read_256m dd if="$W/big" of=/dev/null bs=1M
rm -f "$W/big"
t sqlite_500_sync_inserts bash -c "sqlite3 '$W/db.sqlite' 'PRAGMA journal_mode=WAL; PRAGMA synchronous=FULL; CREATE TABLE t(a,b);' && for i in \$(seq 500); do echo \"INSERT INTO t VALUES(\$i,'x');\"; done | sqlite3 '$W/db.sqlite'"
t git_commit_2000_files bash -c "cd '$W' && mkdir -p repo && cd repo && git init -q && for i in \$(seq 2000); do echo \$i > f\$i; done && git add -A && git -c user.email=s@x -c user.name=s commit -qm init"
t git_status_x20 bash -c "cd '$W/repo' && for i in \$(seq 20); do git status --porcelain >/dev/null; done"

# --- builds --------------------------------------------------------------------
mkdir -p "$W/gohello"
cat >"$W/gohello/main.go" <<'EOF'
package main

import (
	"encoding/json"
	"fmt"
	"net/http"
)

func main() {
	b, _ := json.Marshal(map[string]string{"ok": "yes"})
	fmt.Println(string(b), http.StatusOK)
}
EOF
( cd "$W/gohello" && go mod init spike/gohello >/dev/null 2>&1 )
export GOCACHE="$W/gocache"
t go_build_cold bash -c "cd '$W/gohello' && go build -o hello ."
t go_build_warm bash -c "cd '$W/gohello' && touch main.go && go build -o hello ."
t go_test_std_strings bash -c "cd '$W/gohello' && go test -count=1 strings"
t npm_install_typescript bash -c "cd '$W' && mkdir -p npmt && cd npmt && npm init -y >/dev/null && npm install --no-audit --no-fund --loglevel=error typescript@5 >/dev/null"
t tsc_compile bash -c "cd '$W/npmt' && printf 'const x: number = 1;\nexport default x;\n' > a.ts && ./node_modules/.bin/tsc a.ts"
t git_clone_gvisor_shallow git clone -q --depth 1 https://github.com/google/go-cmp "$W/clone"

# --- network --------------------------------------------------------------------
$P dns_github_ms dns github.com 10
$P loopback_http loopback_http 500
r https_ttfb_s "$(curl -fsS -o /dev/null -w '%{time_starttransfer}' https://api.github.com/zen 2>&1 || echo fail)"
r download_mbps "$(curl -fsSL -o /dev/null -w '%{speed_download}' https://github.com/anomalyco/opencode/releases/download/v2.5.1/opencode-linux-x64.tar.gz 2>/dev/null | awk '{printf "%.1f", $1*8/1e6}' || echo fail)"

rm -rf "$W"
r done "$ROUND"
