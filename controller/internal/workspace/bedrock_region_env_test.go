// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package workspace

// Tests for AWS_REGION injection into workspace pods for Bedrock-via-IRSA
// (bedrock-irsa-design-sketch.md §1/§2). When BedrockRegion is configured,
// the controller stamps AWS_REGION into the main container env; opencode's
// and pi's native Bedrock providers read it from the process environment.
// Empty (the chart default, bedrock.region="") leaves the env unset.

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	v1 "github.com/lenaxia/llmsafespaces/pkg/apis/llmsafespaces/v1"
)

// TestBuildPod_BedrockRegion_NotInjectedWhenEmpty: empty config (chart
// default, bedrock.region="") → env absent.
func TestBuildPod_BedrockRegion_NotInjectedWhenEmpty(t *testing.T) {
	ws := makeWorkspace("ws-no-bedrock-region", "default", v1.WorkspacePhaseCreating)
	ws.Status.PVCName = "workspace-ws-no-bedrock-region"
	pvc := makeBoundPVC("workspace-ws-no-bedrock-region", "default", ws.UID)
	pw := makePasswordSecret("ws-no-bedrock-region", "default")
	rte := makeRuntimeEnv("python-3.11")

	r := reconcilerFor(t, ws, pvc, pw, rte)
	r.BedrockRegion = ""

	pod, err := r.buildPod(context.Background(), ws)
	require.NoError(t, err)
	main := mainContainer(pod)
	require.NotNil(t, main)
	for _, e := range main.Env {
		assert.NotEqual(t, "AWS_REGION", e.Name,
			"AWS_REGION must not be set when BedrockRegion is empty")
	}
}

// TestBuildPod_BedrockRegion_Injected: configured region appears verbatim
// as AWS_REGION on the main container — the env var both opencode's and
// pi's native Bedrock providers read (region resolution precedence:
// explicit option > AWS_REGION/AWS_DEFAULT_REGION env > SDK default
// us-east-1; confirmed from earendil-works/pi v1.8.0 source,
// getConfiguredBedrockRegion in bedrock-converse-stream.ts).
func TestBuildPod_BedrockRegion_Injected(t *testing.T) {
	ws := makeWorkspace("ws-bedrock-region", "default", v1.WorkspacePhaseCreating)
	ws.Status.PVCName = "workspace-ws-bedrock-region"
	pvc := makeBoundPVC("workspace-ws-bedrock-region", "default", ws.UID)
	pw := makePasswordSecret("ws-bedrock-region", "default")
	rte := makeRuntimeEnv("python-3.11")

	r := reconcilerFor(t, ws, pvc, pw, rte)
	r.BedrockRegion = "us-west-2"

	pod, err := r.buildPod(context.Background(), ws)
	require.NoError(t, err)
	main := mainContainer(pod)
	require.NotNil(t, main)
	found := false
	for _, e := range main.Env {
		if e.Name == "AWS_REGION" {
			found = true
			assert.Equal(t, "us-west-2", e.Value, "region must be passed verbatim")
		}
	}
	assert.True(t, found, "AWS_REGION must be set when BedrockRegion is configured")
}
