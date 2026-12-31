// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package handlers

import (
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/pkg/session/agentmessage"
)

// assertUserOrigin pins that text carries a user-origin v2 envelope from
// the named ingress component, with a queuedAt (tsk-outland-yoke-covers).
func assertUserOrigin(t *testing.T, text, component string) agentmessage.ParsedEnvelope {
	t.Helper()
	env, found, _ := agentmessage.ParseEnvelope(text)
	require.True(t, found, "the user send carries its origin envelope: %q", text)
	assert.Equal(t, agentmessage.OriginUser, env.Origin)
	assert.Equal(t, component, env.Component)
	assert.False(t, env.QueuedAtTime().IsZero(), "queuedAt is stamped")
	return env
}

func TestUserPromptStamp_RecordsClient(t *testing.T) {
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest("POST", "/", nil)
	c.Request.Header.Set("User-Agent", "Mozilla/5.0 Firefox/140.0")
	got, err := userPromptStamp(c, "status", componentSendMessage, "")
	require.NoError(t, err)
	env := assertUserOrigin(t, got, componentSendMessage)
	assert.Equal(t, "Mozilla/5.0 Firefox/140.0", env.Client, "the client (device/UA) rides the envelope")
	assert.Equal(t, "status", agentmessage.StripEnvelope(got))
}
