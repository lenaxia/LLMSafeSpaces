// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"fmt"
	"os"
	"strings"

	"github.com/lenaxia/llmsafespaces/pkg/testguard"
)

// platformAPIURLFromEnv is the one reader of LLMSAFESPACE_API_URL for
// outbound platform calls (automation, board, harness, rename). It
// returns the trimmed URL with no trailing slash. An unset URL is an
// error naming the tool.
//
// tsk-fabled-deckhand-remembers: in a test binary, a non-loopback URL
// is refused (testguard.CheckEndpoint). The suite runs inside real
// workspace pods, where this env and the bootstrap token are live.
// Without the guard, a test that assumed "deps unset" created real
// board projects. Display-only reads of the same env (the dev-preview
// origin in mcp_server.go) never issue a request and stay unguarded.
func platformAPIURLFromEnv(tool string) (string, error) {
	apiURL := strings.TrimSpace(os.Getenv("LLMSAFESPACE_API_URL"))
	if apiURL == "" {
		return "", fmt.Errorf("%s unavailable: LLMSAFESPACE_API_URL is not set in this pod", tool)
	}
	if err := testguard.CheckEndpoint(apiURL); err != nil {
		return "", fmt.Errorf("%s unavailable: %w", tool, err)
	}
	return strings.TrimSuffix(apiURL, "/"), nil
}
