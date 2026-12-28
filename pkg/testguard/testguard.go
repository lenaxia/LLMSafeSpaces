// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

// Package testguard keeps test binaries away from live platform state.
//
// The test suites run inside real workspace pods as well as in CI, so
// a test can inherit the pod's platform API URL and bootstrap token.
// tsk-fabled-deckhand-remembers: a test that assumed the automation
// deps were unset created 10 real board projects named "p1" on the
// user's live board because, in a pod, they were set.
//
// CheckEndpoint is the fallback guard that catches that mistake. In a
// test binary (testing.Testing()) it refuses any platform endpoint
// that is not loopback, so a test that would touch live state fails
// with an error instead of making the request. httptest servers bind
// 127.0.0.1, so hermetic tests are unaffected. A test that really
// needs a non-loopback endpoint sets AllowLiveEnv=1.
package testguard

import (
	"fmt"
	"net"
	"net/url"
	"os"
	"strings"
	"testing"
)

// AllowLiveEnv is the explicit opt-in: when set to "1" a test binary
// may reach a non-loopback platform endpoint.
const AllowLiveEnv = "LLMSAFESPACES_TEST_ALLOW_LIVE_ENDPOINTS"

// inTest is the detection seam (testing.Testing in production; tests
// of this package flip it to exercise the production arm).
var inTest = testing.Testing

// CheckEndpoint returns nil outside a test binary. Inside one, it
// returns an error unless rawURL resolves to a loopback host or the
// AllowLiveEnv opt-in is set. An empty URL passes; callers already
// treat "unset" as unavailable.
func CheckEndpoint(rawURL string) error {
	if !inTest() {
		return nil
	}
	rawURL = strings.TrimSpace(rawURL)
	if rawURL == "" || os.Getenv(AllowLiveEnv) == "1" {
		return nil
	}
	if IsLoopbackURL(rawURL) {
		return nil
	}
	return fmt.Errorf("testguard: refusing non-loopback platform endpoint %q from a test binary "+
		"(tests must not touch live platform state; use an httptest server, or set %s=1 to opt in)",
		redactURL(rawURL), AllowLiveEnv)
}

// IsLoopbackURL reports whether rawURL's host is localhost or a
// loopback IP literal. Unparseable URLs are not loopback.
func IsLoopbackURL(rawURL string) bool {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || u.Host == "" {
		return false
	}
	host := u.Hostname()
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// redactURL drops userinfo, path and query from the error text, which
// should name the endpoint and nothing else.
func redactURL(rawURL string) string {
	u, err := url.Parse(rawURL)
	if err != nil || u.Host == "" {
		return "<unparseable>"
	}
	return u.Scheme + "://" + u.Host
}
