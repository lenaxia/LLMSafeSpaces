#!/usr/bin/env python3
# Copyright (C) 2027 Michael Kao
# SPDX-License-Identifier: AGPL-3.0-or-later
"""gVisor workspace spike: the in-pod compatibility and latency probes.

Runs inside the workspace-shaped pod under either runtime and prints one
`R <key> <value>` line per measurement. A probe that fails prints its
error as the value and never aborts the battery (a broken feature is a
finding, not a harness failure).

Usage: probe.py <probe> [args]   (see PROBES at the bottom)
"""
import ctypes
import ctypes.util
import errno
import http.client
import http.server
import os
import select
import socket
import statistics
import struct
import subprocess
import sys
import threading
import time

libc = ctypes.CDLL(ctypes.util.find_library("c") or "libc.so.6", use_errno=True)


def emit(key, value):
    print(f"R {key} {value}", flush=True)


def ms(seconds):
    return f"{seconds * 1000:.2f}"


def pctl(samples, p):
    s = sorted(samples)
    return s[min(len(s) - 1, int(round(p / 100 * (len(s) - 1))))]


# --- inotify --------------------------------------------------------------

IN_CREATE = 0x100
IN_MODIFY = 0x2
IN_CLOSE_WRITE = 0x8
IN_NONBLOCK = 0o4000


def inotify_watch(path):
    fd = libc.inotify_init1(IN_NONBLOCK)
    if fd < 0:
        raise OSError(ctypes.get_errno(), "inotify_init1")
    wd = libc.inotify_add_watch(fd, path.encode(), IN_CREATE | IN_MODIFY | IN_CLOSE_WRITE)
    if wd < 0:
        e = ctypes.get_errno()
        os.close(fd)
        raise OSError(e, "inotify_add_watch")
    return fd


def inotify_wait(fd, timeout):
    """Return the first event's name, or None on timeout."""
    r, _, _ = select.select([fd], [], [], timeout)
    if not r:
        return None
    buf = os.read(fd, 4096)
    _, _, _, length = struct.unpack_from("iIII", buf, 0)
    return buf[16:16 + length].rstrip(b"\0").decode() or "<dir>"


def probe_inotify_local(directory):
    """Watch a directory and write into it from THIS process."""
    try:
        os.makedirs(directory, exist_ok=True)
        fd = inotify_watch(directory)
        name = f"inotify-{os.getpid()}"
        with open(os.path.join(directory, name), "w") as f:
            f.write("x")
        got = inotify_wait(fd, 3)
        os.close(fd)
        return "ok" if got == name else f"no-event(got={got})"
    except OSError as e:
        return f"error:{errno.errorcode.get(e.errno, e.errno)}"


def probe_inotify_wait(directory, expect, timeout, outfile):
    """Watch for a write made by ANOTHER container/pod; write the verdict to outfile."""
    try:
        os.makedirs(directory, exist_ok=True)
        fd = inotify_watch(directory)
        # Signal readiness so the driver only writes after the watch exists.
        open(outfile + ".ready", "w").close()
        deadline = time.time() + float(timeout)
        verdict = "no-event"
        while time.time() < deadline:
            got = inotify_wait(fd, max(0.1, deadline - time.time()))
            if got == expect:
                verdict = "ok"
                break
        os.close(fd)
    except OSError as e:
        verdict = f"error:{errno.errorcode.get(e.errno, e.errno)}"
    with open(outfile, "w") as f:
        f.write(verdict + "\n")


def probe_poll_visibility(path, expect, timeout):
    """Poll a file another pod writes; report how long until the content is visible."""
    start = time.time()
    while time.time() - start < float(timeout):
        try:
            with open(path) as f:
                if f.read().strip() == expect:
                    return ms(time.time() - start)
        except FileNotFoundError:
            pass
        time.sleep(0.02)
    return "not-visible"


# --- filesystem -------------------------------------------------------------

def probe_small_files(directory, count):
    count = int(count)
    os.makedirs(directory, exist_ok=True)
    t0 = time.time()
    for i in range(count):
        with open(os.path.join(directory, f"f{i}"), "w") as f:
            f.write("hello world\n")
    t1 = time.time()
    for i in range(count):
        os.stat(os.path.join(directory, f"f{i}"))
    t2 = time.time()
    for name in os.listdir(directory):
        os.unlink(os.path.join(directory, name))
    t3 = time.time()
    os.rmdir(directory)
    return {
        "create_ms": ms(t1 - t0),
        "stat_ms": ms(t2 - t1),
        "unlink_ms": ms(t3 - t2),
    }


def probe_fsync(path, rounds):
    rounds = int(rounds)
    samples = []
    fd = os.open(path, os.O_WRONLY | os.O_CREAT | os.O_TRUNC, 0o644)
    block = b"x" * 4096
    for _ in range(rounds):
        t = time.time()
        os.write(fd, block)
        os.fsync(fd)
        samples.append(time.time() - t)
    os.close(fd)
    os.unlink(path)
    return {"p50_ms": ms(pctl(samples, 50)), "p99_ms": ms(pctl(samples, 99))}


def probe_stat_loop(path, rounds):
    rounds = int(rounds)
    t = time.time()
    for _ in range(rounds):
        os.stat(path)
    return f"{(time.time() - t) / rounds * 1e6:.2f}"  # microseconds per stat


# --- process / tty ------------------------------------------------------------

def probe_spawn(rounds):
    rounds = int(rounds)
    samples = []
    for _ in range(rounds):
        t = time.time()
        subprocess.run(["/bin/true"], check=True)
        samples.append(time.time() - t)
    return {"p50_ms": ms(pctl(samples, 50)), "p99_ms": ms(pctl(samples, 99))}


def probe_pty():
    import pty
    try:
        pid, fd = pty.fork()
    except OSError as e:
        return f"error:{errno.errorcode.get(e.errno, e.errno)}"
    if pid == 0:
        os.execv("/bin/sh", ["/bin/sh", "-c", "tty; stty size"])
    out = b""
    while True:
        try:
            chunk = os.read(fd, 1024)
        except OSError:
            break
        if not chunk:
            break
        out += chunk
    os.waitpid(pid, 0)
    text = out.decode(errors="replace").strip().replace("\r", "").replace("\n", "|")
    return "ok:" + text if "/dev/pts/" in text else "bad:" + text


def probe_io_uring():
    # io_uring_setup(2) — syscall 425 on both x86_64 and arm64.
    params = ctypes.create_string_buffer(120)
    rc = libc.syscall(425, 4, params)
    if rc >= 0:
        os.close(rc)
        return "available"
    return "error:" + errno.errorcode.get(ctypes.get_errno(), str(ctypes.get_errno()))


def probe_shm():
    try:
        from multiprocessing import shared_memory
        s = shared_memory.SharedMemory(create=True, size=1 << 20)
        s.buf[0] = 7
        ok = s.buf[0] == 7
        s.close()
        s.unlink()
        return "ok" if ok else "bad"
    except Exception as e:  # noqa: BLE001 — any failure is the finding
        return "error:" + type(e).__name__ + ":" + str(e).replace(" ", "_")[:80]


# --- network --------------------------------------------------------------------

def probe_loopback_http(rounds):
    rounds = int(rounds)

    class H(http.server.BaseHTTPRequestHandler):
        protocol_version = "HTTP/1.1"

        def do_GET(self):
            body = b"ok"
            self.send_response(200)
            self.send_header("Content-Length", str(len(body)))
            self.end_headers()
            self.wfile.write(body)

        def log_message(self, *a):
            pass

    srv = http.server.ThreadingHTTPServer(("127.0.0.1", 0), H)
    threading.Thread(target=srv.serve_forever, daemon=True).start()
    conn = http.client.HTTPConnection("127.0.0.1", srv.server_address[1])
    samples = []
    for _ in range(rounds):
        t = time.time()
        conn.request("GET", "/")
        conn.getresponse().read()
        samples.append(time.time() - t)
    srv.shutdown()
    return {"p50_ms": ms(pctl(samples, 50)), "p99_ms": ms(pctl(samples, 99))}


def probe_unix_client(path):
    try:
        s = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
        s.settimeout(5)
        s.connect(path)
        s.sendall(b"ping\n")
        got = s.recv(16)
        s.close()
        return "ok" if got.strip() == b"pong" else f"bad:{got!r}"
    except OSError as e:
        return f"error:{errno.errorcode.get(e.errno, e.errno)}"


def probe_unix_server(path, seconds):
    if os.path.exists(path):
        os.unlink(path)
    s = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
    s.bind(path)
    os.chmod(path, 0o777)
    s.listen(4)
    s.settimeout(float(seconds))
    try:
        while True:
            c, _ = s.accept()
            if c.recv(16).strip() == b"ping":
                c.sendall(b"pong\n")
            c.close()
    except socket.timeout:
        pass


def probe_dns(host, rounds):
    rounds = int(rounds)
    samples = []
    for _ in range(rounds):
        t = time.time()
        try:
            socket.getaddrinfo(host, 443)
        except OSError as e:
            return f"error:{e}"
        samples.append(time.time() - t)
    return ms(statistics.median(samples))


def probe_cgroup():
    out = {}
    for f in ("memory.max", "memory.current", "cpu.max", "memory.events"):
        p = "/sys/fs/cgroup/" + f
        try:
            with open(p) as fh:
                out[f.replace(".", "_")] = fh.read().strip().replace("\n", ",").replace(" ", "_")
        except OSError as e:
            out[f.replace(".", "_")] = "error:" + errno.errorcode.get(e.errno, str(e.errno))
    return out


def run(name, fn, *args):
    try:
        value = fn(*args)
    except Exception as e:  # noqa: BLE001 — record, never abort
        value = "error:" + type(e).__name__ + ":" + str(e).replace(" ", "_")[:120]
    if isinstance(value, dict):
        for k, v in value.items():
            emit(f"{name}.{k}", v)
    elif value is not None:
        emit(name, value)


PROBES = {
    "inotify_local": probe_inotify_local,
    "inotify_wait": probe_inotify_wait,
    "poll_visibility": probe_poll_visibility,
    "small_files": probe_small_files,
    "fsync": probe_fsync,
    "stat_loop": probe_stat_loop,
    "spawn": probe_spawn,
    "pty": probe_pty,
    "io_uring": probe_io_uring,
    "shm": probe_shm,
    "loopback_http": probe_loopback_http,
    "unix_client": probe_unix_client,
    "unix_server": probe_unix_server,
    "dns": probe_dns,
    "cgroup": probe_cgroup,
}

if __name__ == "__main__":
    if len(sys.argv) < 3 or sys.argv[2] not in PROBES:
        print("usage: probe.py <label> <probe> [args]; probes: " + " ".join(PROBES), file=sys.stderr)
        sys.exit(2)
    run(sys.argv[1], PROBES[sys.argv[2]], *sys.argv[3:])
