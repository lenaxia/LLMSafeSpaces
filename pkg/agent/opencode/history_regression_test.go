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

// TestSystemMessage_NilCreatedAt_OmitsJSONField verifies that
// SystemMessage(id, text, nil) produces JSON with no createdAt field.
// This is the fix for the review finding that newMessage always sets
// a non-nil pointer to time.Time{}.
func TestSystemMessage_NilCreatedAt_OmitsJSONField(t *testing.T) {
	m := session.SystemMessage("sys_1", "decode failed", nil)
	raw, err := json.Marshal(m)
	require.NoError(t, err)

	var m2 map[string]any
	require.NoError(t, json.Unmarshal(raw, &m2))

	_, hasCreatedAt := m2["createdAt"]
	assert.False(t, hasCreatedAt, "createdAt must be absent when nil is passed")
	assert.Equal(t, "sys_1", m2["id"])
	assert.Equal(t, "decode failed", m2["text"])
}

// TestSystemMessage_WithCreatedAt_IncludesJSONField verifies that
// SystemMessage(id, text, &t) includes createdAt in JSON.
func TestSystemMessage_WithCreatedAt_IncludesJSONField(t *testing.T) {
	ts := time.Date(2026, 8, 11, 12, 0, 0, 0, time.UTC)
	m := session.SystemMessage("sys_2", "test", &ts)
	raw, err := json.Marshal(m)
	require.NoError(t, err)

	var m2 map[string]any
	require.NoError(t, json.Unmarshal(raw, &m2))

	_, hasCreatedAt := m2["createdAt"]
	assert.True(t, hasCreatedAt, "createdAt must be present when a timestamp is passed")
}
