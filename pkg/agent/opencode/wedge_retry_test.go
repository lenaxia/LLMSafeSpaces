//go:build integration

// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package opencode

// wedge_retry_test.go — the third-hang-class harness guard's pins
// (integration_harness.go's wedgeRetryCreate): the retry driver is a
// pure function of its closures, so these run fake-fast in the same
// lane that exercises the real pinned binary.

import (
	"fmt"
	"net"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// PIN (recover): a first-attempt failure triggers exactly ONE reboot,
// and the recovered attempt's session ID is returned — the boot is
// retried, never masked.
func TestWedgeRetryCreate_RebootsOnceAndRecovers(t *testing.T) {
	attempts, reboots := 0, 0
	sessionID, err := wedgeRetryCreate(t,
		func() (string, error) {
			attempts++
			if attempts == 1 {
				return "", fmt.Errorf("Post %q: context deadline exceeded", "http://127.0.0.1:1/session")
			}
			return "sess-recovered", nil
		},
		func() { reboots++ })
	require.NoError(t, err)
	assert.Equal(t, "sess-recovered", sessionID)
	assert.Equal(t, 2, attempts, "the second attempt ran against the fresh boot")
	assert.Equal(t, 1, reboots, "exactly one reboot — a bounded retry, never a loop")
}

// PIN (no gratuitous retry): a healthy first attempt reboots nothing.
func TestWedgeRetryCreate_SuccessDoesNotReboot(t *testing.T) {
	reboots := 0
	sessionID, err := wedgeRetryCreate(t,
		func() (string, error) { return "sess-first", nil },
		func() { reboots++ })
	require.NoError(t, err)
	assert.Equal(t, "sess-first", sessionID)
	assert.Equal(t, 0, reboots)
}

// PIN (never masking): a second failure is an ERROR carrying the
// deterministic-breakage verdict — the retry surfaces real breakage,
// it does not absorb it.
func TestWedgeRetryCreate_SecondFailureIsAnError(t *testing.T) {
	attempts, reboots := 0, 0
	sessionID, err := wedgeRetryCreate(t,
		func() (string, error) {
			attempts++
			return "", fmt.Errorf("Post %q: context deadline exceeded", "http://127.0.0.1:1/session")
		},
		func() { reboots++ })
	require.Error(t, err)
	assert.Empty(t, sessionID)
	assert.Contains(t, err.Error(), "deterministic breakage")
	assert.Equal(t, 2, attempts)
	assert.Equal(t, 1, reboots)
}

// PIN (the inter-boot guard): waitForPortFree returns once the port
// binds cleanly — a listener releasing after a moment delays the
// return until the release, a free port passes immediately.
func TestWaitForPortFree(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	port := l.Addr().(*net.TCPAddr).Port

	// Held-then-released: the guard must wait out the hold (the
	// reboot's killed child releases on death — modeled here).
	go func() {
		time.Sleep(300 * time.Millisecond)
		_ = l.Close()
	}()
	start := time.Now()
	waitForPortFree(t, port)
	elapsed := time.Since(start)
	require.GreaterOrEqual(t, elapsed, 250*time.Millisecond, "the guard waited out the hold")
	require.Less(t, elapsed, 5*time.Second, "the release passes the guard promptly")

	// Free port: immediate pass.
	done := make(chan struct{})
	go func() { waitForPortFree(t, port); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the free port did not pass the guard")
	}
}
