// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestBedrockStatusTool_Success(t *testing.T) {
	m := new(MockAPIClient)
	status := &BedrockStatusResp{
		Enabled:          true,
		CredentialSeeded: true,
		Region:           "us-west-2",
		RoleARN:          "arn:aws:iam::572169125554:role/BedrockInvokeRole",
		ModelAllowlist:   []string{"us.anthropic.claude-sonnet-5-5"},
		Slug:             "amazon-bedrock",
	}
	m.On("GetBedrockStatus", context.Background()).Return(status, nil)

	h := &handlers{client: m}
	result, err := h.bedrockStatus(context.Background(), mcp.CallToolRequest{})
	require.NoError(t, err)
	require.NotNil(t, result)
	require.False(t, result.IsError)

	textContent, ok := mcp.AsTextContent(result.Content[0])
	require.True(t, ok)

	var got BedrockStatusResp
	require.NoError(t, json.Unmarshal([]byte(textContent.Text), &got))
	assert.Equal(t, *status, got)
	m.AssertExpectations(t)
}

func TestBedrockStatusTool_ClientError(t *testing.T) {
	m := new(MockAPIClient)
	m.On("GetBedrockStatus", context.Background()).Return(nil, errors.New("403 forbidden: admin role required"))

	h := &handlers{client: m}
	result, err := h.bedrockStatus(context.Background(), mcp.CallToolRequest{})
	require.NoError(t, err)
	require.NotNil(t, result)
	assert.True(t, result.IsError)

	textContent, ok := mcp.AsTextContent(result.Content[0])
	require.True(t, ok)
	assert.Contains(t, textContent.Text, "admin role required")
	m.AssertExpectations(t)
}

// TestBedrockStatusTool_RespShapeMatchesHandler pins BedrockStatusResp's
// JSON field names against api/internal/handlers.BedrockStatusResponse's
// (duplicated type, per client.go's doc comment on BedrockStatusResp —
// the MCP server binary deliberately does not import api/internal/handlers).
// Update both together when either shape changes.
func TestBedrockStatusTool_RespShapeMatchesHandler(t *testing.T) {
	resp := BedrockStatusResp{
		Enabled:          true,
		CredentialSeeded: true,
		Region:           "us-west-2",
		RoleARN:          "arn:aws:iam::123:role/x",
		ModelAllowlist:   []string{"a", "b"},
		Slug:             "amazon-bedrock",
	}
	out, err := json.Marshal(resp)
	require.NoError(t, err)

	var asMap map[string]any
	require.NoError(t, json.Unmarshal(out, &asMap))
	for _, field := range []string{"enabled", "credentialSeeded", "region", "roleARN", "modelAllowlist", "slug"} {
		_, ok := asMap[field]
		assert.True(t, ok, "expected field %q in BedrockStatusResp JSON", field)
	}
}
