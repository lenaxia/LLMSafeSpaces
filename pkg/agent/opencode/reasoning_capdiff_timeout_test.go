// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package opencode

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/pkg/session"
)

// TestCapabilities_NoDiffer_NoCapDiff verifies that CapDiff is NOT
// advertised when the filediff producer is not wired (#745).
func TestCapabilities_NoDiffer_NoCapDiff(t *testing.T) {
	a := &Adapter{}
	caps := a.Capabilities()
	for _, c := range caps {
		assert.NotEqual(t, session.CapDiff, c, "CapDiff must not be advertised when differ is nil")
	}
}

// TestHTTPTclient_NoHardTimeout verifies the adapter HTTP client has no
// hard client-level timeout that would break sync Send on long LLM turns (#746).
func TestHTTPClient_NoHardTimeout(t *testing.T) {
	c := newTunedHTTPClient()
	assert.Equal(t, time.Duration(0), c.Timeout,
		"HTTP client must not have a hard timeout — context deadline is the correct boundary")
}

// TestReasoningWire_RoundTripJSON verifies that a raw JSON reasoning part
// with "text" field is correctly parsed via the JSON decoder (not just
// Go struct literals).
func TestReasoningWire_RoundTripJSON(t *testing.T) {
	rawPart := `{"type":"reasoning","text":"thinking about the approach"}`
	var p ocPart
	err := json.Unmarshal([]byte(rawPart), &p)
	require.NoError(t, err)
	assert.Equal(t, "thinking about the approach", p.Text, "text field must be parsed")
	assert.Equal(t, "", p.Reasoning, "reasoning field must be empty on wire")
}
