// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

// provider_deadlines.go: the #2585 provider-deadline knobs' env leg.
// The controller injects them into the workspace pod's agentd (helm
// controller.providerDeadlines); agentd resolves them once per writer and
// the opencode config writer renders them into every provider block
// (pkg/agent/opencode/providerdeadlines.go).
//
//	LLMSAFESPACES_PROVIDER_FIRST_TOKEN_TIMEOUT_SECONDS  → headerTimeout
//	LLMSAFESPACES_PROVIDER_STALL_TIMEOUT_SECONDS        → chunkTimeout
//	LLMSAFESPACES_PROVIDER_REQUEST_TIMEOUT_SECONDS      → timeout
//
// Integer seconds. Unset, malformed or negative ⇒ the shipped default (a
// broken knob must never silently remove the deadline); "0" is the
// explicit operator opt-out for that bound.

import (
	"os"
	"strconv"
	"strings"
	"time"

	"go.uber.org/zap"

	opencode "github.com/lenaxia/llmsafespaces/pkg/agent/opencode"
)

const (
	envProviderFirstTokenTimeout = "LLMSAFESPACES_PROVIDER_FIRST_TOKEN_TIMEOUT_SECONDS"
	envProviderStallTimeout      = "LLMSAFESPACES_PROVIDER_STALL_TIMEOUT_SECONDS"
	envProviderRequestTimeout    = "LLMSAFESPACES_PROVIDER_REQUEST_TIMEOUT_SECONDS"
)

// providerDeadlinesFromEnv resolves the three bounds over the defaults.
func providerDeadlinesFromEnv() opencode.ProviderDeadlines {
	d := opencode.DefaultProviderDeadlines()
	d.FirstToken = deadlineSecondsEnv(envProviderFirstTokenTimeout, d.FirstToken)
	d.Stall = deadlineSecondsEnv(envProviderStallTimeout, d.Stall)
	d.Request = deadlineSecondsEnv(envProviderRequestTimeout, d.Request)
	return d
}

func deadlineSecondsEnv(name string, def time.Duration) time.Duration {
	v, ok := os.LookupEnv(name)
	if !ok || strings.TrimSpace(v) == "" {
		return def
	}
	secs, err := strconv.Atoi(strings.TrimSpace(v))
	if err != nil || secs < 0 {
		if log != nil {
			log.Warn("provider deadline knob malformed; using the default",
				zap.String("env", name), zap.String("value", v), zap.Duration("default", def))
		}
		return def
	}
	return time.Duration(secs) * time.Second
}
