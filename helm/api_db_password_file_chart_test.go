// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package chart_test

// 2027-01-02 incident (RDS master-secret rotation): the API read the DB
// password from env at startup only and kept the retired value after the
// rotation. The chart now mounts postgres-password as a read-only file
// the kubelet refreshes in place, and points the API at it; the env var
// stays only as the fallback.

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const dbPasswordDir = "/var/run/secrets/llmsafespaces/db"

func TestAPI_DBPasswordMountedAsRefreshableFile(t *testing.T) {
	docs := helmTemplate(t, "")
	dep := apiDeploymentDoc(t, docs)
	c := apiContainer(t, dep)

	v, ok := envValue(c, "LLMSAFESPACES_DATABASE_PASSWORD_FILE")
	require.True(t, ok, "the api must be pointed at the password file")
	assert.Equal(t, dbPasswordDir+"/postgres-password", v)
	_, ok = envValue(c, "LLMSAFESPACES_DATABASE_PASSWORD")
	assert.True(t, ok, "the env var stays as the fallback")

	var mount map[string]any
	mounts, _ := c["volumeMounts"].([]any)
	for _, m := range mounts {
		mm, _ := m.(map[string]any)
		if mm["name"] == "db-password" {
			mount = mm
		}
	}
	require.NotNil(t, mount, "db-password volumeMount missing")
	assert.Equal(t, dbPasswordDir, mount["mountPath"])
	assert.Equal(t, true, mount["readOnly"])
	_, hasSubPath := mount["subPath"]
	assert.False(t, hasSubPath, "a subPath mount is never refreshed by the kubelet — the rotated password would never arrive")

	var vol map[string]any
	vols, _ := podSpec(t, dep)["volumes"].([]any)
	for _, v := range vols {
		vm, _ := v.(map[string]any)
		if vm["name"] == "db-password" {
			vol = vm
		}
	}
	require.NotNil(t, vol, "db-password volume missing")
	proj, _ := vol["projected"].(map[string]any)
	require.NotNil(t, proj, "db-password must be a projected volume")
	assert.EqualValues(t, 0o440, proj["defaultMode"])
	srcs, _ := proj["sources"].([]any)
	require.Len(t, srcs, 1)
	sec, _ := srcs[0].(map[string]any)["secret"].(map[string]any)
	require.NotNil(t, sec, "the projected source must be the chart Secret")
	assert.Equal(t, "test-release-llmsafespaces-credentials", sec["name"])
	items, _ := sec["items"].([]any)
	require.Len(t, items, 1, "project ONLY postgres-password, not the whole Secret")
	item, _ := items[0].(map[string]any)
	assert.Equal(t, "postgres-password", item["key"])
	assert.Equal(t, "postgres-password", item["path"])
}

// The file follows externalSecret.existingSecret (prod's ESO-managed
// Secret) exactly like the env var does.
func TestAPI_DBPasswordFileFollowsExistingSecret(t *testing.T) {
	docs := helmTemplate(t, "externalSecret:\n  create: false\n  existingSecret: llmsafespaces-credentials\n")
	dep := apiDeploymentDoc(t, docs)
	vols, _ := podSpec(t, dep)["volumes"].([]any)
	for _, v := range vols {
		vm, _ := v.(map[string]any)
		if vm["name"] != "db-password" {
			continue
		}
		srcs := vm["projected"].(map[string]any)["sources"].([]any)
		assert.Equal(t, "llmsafespaces-credentials", srcs[0].(map[string]any)["secret"].(map[string]any)["name"])
		return
	}
	t.Fatal("db-password volume missing")
}

// The readiness heartbeat (the owner-reaching alert's product half):
// off by default, and when on it renders the addressed env set.
func TestAPI_ReadinessHeartbeatEnv(t *testing.T) {
	c := apiContainer(t, apiDeploymentDoc(t, helmTemplate(t, "")))
	_, on := envValue(c, "LLMSAFESPACES_READINESSHEARTBEAT_ENABLED")
	assert.False(t, on, "off by default")

	c = apiContainer(t, apiDeploymentDoc(t, helmTemplate(t,
		"api:\n  readinessHeartbeat:\n    enabled: true\n    region: us-west-2\n    cluster: prod\n")))
	for name, want := range map[string]string{
		"LLMSAFESPACES_READINESSHEARTBEAT_ENABLED":   "true",
		"LLMSAFESPACES_READINESSHEARTBEAT_NAMESPACE": "LLMSafeSpaces/API",
		"LLMSAFESPACES_READINESSHEARTBEAT_REGION":    "us-west-2",
		"LLMSAFESPACES_READINESSHEARTBEAT_CLUSTER":   "prod",
		"LLMSAFESPACES_READINESSHEARTBEAT_INTERVAL":  "60s",
	} {
		got, ok := envValue(c, name)
		assert.True(t, ok, name)
		assert.Equal(t, want, got, name)
	}
}

func TestAPI_ReadinessHeartbeatRequiresAddress(t *testing.T) {
	err := helmTemplateErr(t, "api:\n  readinessHeartbeat:\n    enabled: true\n    region: us-west-2\n")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "api.readinessHeartbeat.cluster is required")
}
