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

func TestOrgBedrockModelsListTool_Success(t *testing.T) {
	m := new(MockAPIClient)
	allowed := []string{"us.anthropic.claude-sonnet-5-5"}
	resp := &BedrockCandidateModelsResp{
		Candidates:    []string{"us.anthropic.claude-sonnet-5-5", "us.anthropic.claude-opus-5-5"},
		AllowedSubset: &allowed,
		Restricted:    true,
	}
	m.On("GetBedrockCandidateModels", context.Background(), "org-1").Return(resp, nil)

	h := &handlers{client: m}
	result, err := h.orgBedrockModelsList(context.Background(), mcp.CallToolRequest{
		Params: mcp.CallToolParams{Arguments: map[string]any{"org_id": "org-1"}},
	})
	require.NoError(t, err)
	require.NotNil(t, result)
	require.False(t, result.IsError)

	textContent, ok := mcp.AsTextContent(result.Content[0])
	require.True(t, ok)
	var got BedrockCandidateModelsResp
	require.NoError(t, json.Unmarshal([]byte(textContent.Text), &got))
	assert.Equal(t, *resp, got)
	m.AssertExpectations(t)
}

func TestOrgBedrockModelsListTool_RequiresOrgID(t *testing.T) {
	h := &handlers{client: new(MockAPIClient)}
	result, err := h.orgBedrockModelsList(context.Background(), mcp.CallToolRequest{
		Params: mcp.CallToolParams{Arguments: map[string]any{}},
	})
	require.NoError(t, err)
	require.NotNil(t, result)
	assert.True(t, result.IsError)
	textContent, ok := mcp.AsTextContent(result.Content[0])
	require.True(t, ok)
	assert.Contains(t, textContent.Text, "org_id is required")
}

func TestOrgBedrockModelsSetTool_Success(t *testing.T) {
	m := new(MockAPIClient)
	m.On("SetOrgBedrockModels", context.Background(), "org-1", []string{"us.anthropic.claude-sonnet-5-5"}).Return(nil)

	h := &handlers{client: m}
	result, err := h.orgBedrockModelsSet(context.Background(), mcp.CallToolRequest{
		Params: mcp.CallToolParams{Arguments: map[string]any{
			"org_id":    "org-1",
			"model_ids": []any{"us.anthropic.claude-sonnet-5-5"},
		}},
	})
	require.NoError(t, err)
	require.NotNil(t, result)
	require.False(t, result.IsError)
	m.AssertExpectations(t)
}

// TestOrgBedrockModelsSetTool_RejectionSurfacesInvokableModels pins that
// when the server rejects a Bedrock model ID outside the CDK-derived
// allowlist, the tool's error text carries the full server body —
// including invokableModels and detail, not just the headline error —
// since this is a user-facing admin action and the caller shouldn't
// have to re-query org_bedrock_models_list to learn what IS allowed
// (orchestrator ruling, 2026-12-23).
func TestOrgBedrockModelsSetTool_RejectionSurfacesInvokableModels(t *testing.T) {
	m := new(MockAPIClient)
	serverErr := errors.New(`API error 400: {"error":"allowed_models includes Bedrock model IDs that are not in the platform's invokable set","rejected":["us.anthropic.claude-sonnet-4-6"],"invokableModels":["us.anthropic.claude-sonnet-5-5","us.anthropic.claude-opus-5-5"],"detail":"ask a platform admin"}`)
	m.On("SetOrgBedrockModels", context.Background(), "org-1", []string{"us.anthropic.claude-sonnet-4-6"}).Return(serverErr)

	h := &handlers{client: m}
	result, err := h.orgBedrockModelsSet(context.Background(), mcp.CallToolRequest{
		Params: mcp.CallToolParams{Arguments: map[string]any{
			"org_id":    "org-1",
			"model_ids": []any{"us.anthropic.claude-sonnet-4-6"},
		}},
	})
	require.NoError(t, err)
	require.NotNil(t, result)
	assert.True(t, result.IsError)
	textContent, ok := mcp.AsTextContent(result.Content[0])
	require.True(t, ok)
	assert.Contains(t, textContent.Text, "invokableModels")
	assert.Contains(t, textContent.Text, "us.anthropic.claude-sonnet-5-5")
	assert.Contains(t, textContent.Text, "ask a platform admin")
	m.AssertExpectations(t)
}

func TestOrgBedrockModelsSetTool_RequiresOrgID(t *testing.T) {
	h := &handlers{client: new(MockAPIClient)}
	result, err := h.orgBedrockModelsSet(context.Background(), mcp.CallToolRequest{
		Params: mcp.CallToolParams{Arguments: map[string]any{"model_ids": []any{"x"}}},
	})
	require.NoError(t, err)
	require.NotNil(t, result)
	assert.True(t, result.IsError)
}

func TestOrgBedrockModelsSetTool_RequiresModelIDsArrayOfStrings(t *testing.T) {
	h := &handlers{client: new(MockAPIClient)}
	result, err := h.orgBedrockModelsSet(context.Background(), mcp.CallToolRequest{
		Params: mcp.CallToolParams{Arguments: map[string]any{
			"org_id":    "org-1",
			"model_ids": []any{"ok", 123},
		}},
	})
	require.NoError(t, err)
	require.NotNil(t, result)
	assert.True(t, result.IsError)
}
