// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package opencode

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/pkg/session"
)

// TestOcModelRef_LegacyProviderKey pins the "provider" key fallback the
// model-ref decoder keeps alongside "providerID".
func TestOcModelRef_LegacyProviderKey(t *testing.T) {
	var m ocModelRef
	require.NoError(t, json.Unmarshal([]byte(`{"id":"claude-3.5","provider":"anthropic"}`), &m))
	assert.Equal(t, "anthropic", m.Provider, "legacy 'provider' key must still work")
}

// TestParseSessionListWire_StatusAsString_NoCrash verifies that a bare
// string status (potential drift) is handled gracefully instead of
// failing the whole list with a type-mismatch error (#743 Finding 3).
func TestParseSessionListWire_StatusAsString_NoCrash(t *testing.T) {
	sessions, err := ParseSessionListWire([]byte(`{"data":[{"id":"ses_strstatus","status":"idle"}]}`), "ws-1")
	require.NoError(t, err, "bare-string status must not cause a parse error")
	require.Len(t, sessions, 1)
	assert.Equal(t, "ses_strstatus", sessions[0].ID)
	assert.Equal(t, session.StatusIdle, sessions[0].Status)
}

// TestOcModelRef_UnmarshalJSON_ProviderIDKey directly tests the
// UnmarshalJSON with the Model.Ref object shape ({id, providerID,
// variant}).
func TestOcModelRef_UnmarshalJSON_ProviderIDKey(t *testing.T) {
	raw := []byte(`{"id":"glm-5.2","providerID":"thekaocloud","variant":"default"}`)
	var m ocModelRef
	err := json.Unmarshal(raw, &m)
	require.NoError(t, err)
	assert.Equal(t, "glm-5.2", m.ID)
	assert.Equal(t, "thekaocloud", m.Provider)
}
