// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package opencode

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/pkg/session"
)

func loadFixture(t *testing.T, name string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", name))
	require.NoError(t, err, "failed to read fixture %s", name)
	return data
}

// sessionsResponse2x is a GET /api/session body in the 2.x
// SessionsResponse shape (openapi-2.4.5.json: {data: [Session.Info],
// cursor}) — Session.Info carries model {id, providerID}, agent, a bare
// number cost, the structured tokens object and time {created, updated};
// it has no status field.
const sessionsResponse2x = `{
	"data": [
		{
			"id": "ses_0001",
			"projectID": "prj_0001",
			"cost": 0,
			"tokens": {"input": 0, "output": 0, "reasoning": 0, "cache": {"read": 0, "write": 0}},
			"time": {"created": 1796691642755, "updated": 1796691642755},
			"title": "first",
			"location": {"directory": "/workspace"}
		},
		{
			"id": "ses_0002",
			"parentID": "ses_0001",
			"projectID": "prj_0001",
			"agent": "build",
			"model": {"id": "glm-5.2", "providerID": "thekaocloud", "variant": "default"},
			"cost": 0.42,
			"tokens": {"input": 4868893, "output": 330410, "reasoning": 35310, "cache": {"read": 761649152, "write": 0}},
			"time": {"created": 1796691642755, "updated": 1796691700000},
			"title": "Test Session",
			"location": {"directory": "/workspace"}
		}
	],
	"cursor": {"previous": null, "next": null}
}`

func parse2xSessions(t *testing.T) map[string]session.Session {
	t.Helper()
	sessions, err := ParseSessionListWire([]byte(sessionsResponse2x), "ws-1")
	require.NoError(t, err)
	require.Len(t, sessions, 2)
	byID := make(map[string]session.Session, len(sessions))
	for _, s := range sessions {
		assert.Equal(t, "ws-1", s.WorkspaceID)
		byID[s.ID] = s
	}
	return byID
}

func TestParseSessionListWire_2x_AllFields(t *testing.T) {
	s := parse2xSessions(t)["ses_0002"]
	assert.Equal(t, "Test Session", s.Title)
	assert.Equal(t, "ses_0001", s.ParentID)
	assert.Equal(t, "build", s.AgentID, "agent field must be extracted from wire")
	require.NotNil(t, s.Model, "model must be extracted")
	assert.Equal(t, "glm-5.2", s.Model.ID)
	assert.Equal(t, "thekaocloud", s.Model.Provider, "provider must be extracted from the providerID key")
}

func TestParseSessionListWire_2x_TokensExtracted(t *testing.T) {
	s := parse2xSessions(t)["ses_0002"]
	require.NotNil(t, s.Cost, "session.Cost must be populated from the tokens object")
	assert.Equal(t, int64(4868893), s.Cost.InputTokens)
	assert.Equal(t, int64(330410), s.Cost.OutputTokens)
	assert.Equal(t, int64(35310), s.Cost.ReasoningTokens)
	assert.Equal(t, int64(761649152), s.Cost.CacheReadTokens)
}

// TestParseSessionListWire_2x_NoStatusNoModel: Session.Info carries no
// status field and model/agent are optional — the record still parses,
// status is unknown (never a fabricated idle), model stays nil.
func TestParseSessionListWire_2x_NoStatusNoModel(t *testing.T) {
	s := parse2xSessions(t)["ses_0001"]
	assert.Equal(t, "first", s.Title)
	assert.Equal(t, session.StatusUnknown, s.Status)
	assert.Nil(t, s.Model)
	assert.Empty(t, s.AgentID)
	assert.Empty(t, s.Summary)
}
