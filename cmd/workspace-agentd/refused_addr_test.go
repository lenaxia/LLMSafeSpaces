// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"errors"
	"net"
	"strconv"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// refusedTCPAddr returns a 127.0.0.1 address that is GUARANTEED to refuse
// TCP connections for the rest of the test.
//
// The old bind-close-dial pattern (net.Listen on :0, Close, then dial the
// port expecting a refusal) races every other process on the host: under
// `go test ./...` a parallel package's listener can take the freed
// ephemeral port in between, and the "refused" dial connects. Here the
// port stays bound — by a socket that never calls listen(2) — so the
// kernel answers every SYN with a RST (ECONNREFUSED) and no other socket
// can bind the port: SO_REUSEADDR is deliberately left unset, and the
// ephemeral allocator skips ports held by a bound socket. The socket is
// closed in t.Cleanup.
func refusedTCPAddr(t *testing.T) string {
	t.Helper()
	fd, err := syscall.Socket(syscall.AF_INET, syscall.SOCK_STREAM|syscall.SOCK_CLOEXEC, 0)
	require.NoError(t, err)
	t.Cleanup(func() { _ = syscall.Close(fd) })
	require.NoError(t, syscall.Bind(fd, &syscall.SockaddrInet4{Addr: [4]byte{127, 0, 0, 1}}))
	sa, err := syscall.Getsockname(fd)
	require.NoError(t, err)
	in4, ok := sa.(*syscall.SockaddrInet4)
	require.True(t, ok, "getsockname returned %T", sa)
	addr := net.JoinHostPort("127.0.0.1", strconv.Itoa(in4.Port))

	// Self-check: the guarantee is the helper's whole point.
	conn, err := net.DialTimeout("tcp", addr, 5*time.Second)
	if err == nil {
		_ = conn.Close()
		t.Fatalf("refusedTCPAddr: %s accepted a connection", addr)
	}
	require.True(t, errors.Is(err, syscall.ECONNREFUSED), "refusedTCPAddr: dial %s: %v (want ECONNREFUSED)", addr, err)
	return addr
}

// refusedTCPPort is refusedTCPAddr's port number.
func refusedTCPPort(t *testing.T) int {
	t.Helper()
	_, p, err := net.SplitHostPort(refusedTCPAddr(t))
	require.NoError(t, err)
	port, err := strconv.Atoi(p)
	require.NoError(t, err)
	return port
}
