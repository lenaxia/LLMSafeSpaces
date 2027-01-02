// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package chart_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Settings audit S5 / F9: a Helm pin on workspace.defaultStorageClass is
// cluster policy. When webhooks.allowedStorageClassNames is unset the
// chart renders the admission allow-list to the pinned class, so a
// kubectl-direct or request-body class cannot bypass the pin at the
// cluster layer either. An explicit list that omits the pin would deny
// every pinned create — the render fails loud instead.

func storageClassFlag(t *testing.T, values string) (string, bool) {
	t.Helper()
	for _, a := range findControllerArgs(t, helmTemplate(t, values)) {
		if v, ok := strings.CutPrefix(a, "--allowed-storage-class-names="); ok {
			return v, true
		}
	}
	return "", false
}

func TestS5_AllowedStorageClasses_UnsetWithPin_RendersPin(t *testing.T) {
	v, ok := storageClassFlag(t, "workspace:\n  defaultStorageClass: longhorn-2r\n")
	require.True(t, ok, "a Helm pin with no explicit allow-list must render the flag")
	assert.Equal(t, "longhorn-2r", v)
}

func TestS5_AllowedStorageClasses_UnsetNoPin_OmitsFlag(t *testing.T) {
	_, ok := storageClassFlag(t, "")
	assert.False(t, ok, "no pin + no list = any class (unchanged default)")
}

func TestS5_AllowedStorageClasses_ExplicitListWithPin_Respected(t *testing.T) {
	v, ok := storageClassFlag(t, "workspace:\n  defaultStorageClass: longhorn-2r\nwebhooks:\n  allowedStorageClassNames: [longhorn-2r, longhorn]\n")
	require.True(t, ok)
	assert.Equal(t, "longhorn-2r,longhorn", v)
}

func TestS5_AllowedStorageClasses_ExplicitListWithoutPin_FailsRender(t *testing.T) {
	if _, err := exec.LookPath("helm"); err != nil {
		t.Skip("helm not on PATH")
	}
	dir := t.TempDir()
	vf := filepath.Join(dir, "v.yaml")
	require.NoError(t, os.WriteFile(vf, []byte(
		"workspace:\n  defaultStorageClass: longhorn-2r\nwebhooks:\n  allowedStorageClassNames: [gp3]\n"), 0o600))
	out, err := exec.Command("helm", "template", "t", chartDir(t), "-n", "test-ns",
		"--kube-version", testKubeVersion, "-f", vf,
		"--set", "controller.agentdDelivery.image="+testAgentdPin,
		"--set", "controller.opencodeDelivery.image="+testOpencodePin,
		"--set", "controller.piDelivery.image="+testPiPin,
	).CombinedOutput()
	require.Error(t, err, "render must fail; output: %s", out)
	assert.Contains(t, string(out), "allowedStorageClassNames")
	assert.Contains(t, string(out), "longhorn-2r")
}

func TestS5_APIStorageClassReader_ClusterRoleBoundToAPI(t *testing.T) {
	// The save-time "StorageClass exists" check runs in the API pod;
	// storageclasses are cluster-scoped, so it needs a ClusterRole —
	// get only (the check is a single named Get).
	docs := helmTemplate(t, "")
	var role map[string]any
	for _, cr := range findResources(docs, "ClusterRole") {
		if strings.HasSuffix(metaName(cr), "-api-storageclass-reader") {
			role = cr
		}
	}
	require.NotNil(t, role, "API storageclass-reader ClusterRole must render")
	rv := resourceVerbs(role)
	verbs, ok := rv["storage.k8s.io/storageclasses"]
	require.True(t, ok)
	assert.ElementsMatch(t, []string{"get"}, verbs)

	var bound bool
	for _, b := range findResources(docs, "ClusterRoleBinding") {
		if !strings.HasSuffix(metaName(b), "-api-storageclass-reader") {
			continue
		}
		subs, _ := b["subjects"].([]any)
		for _, s := range subs {
			sm, _ := s.(map[string]any)
			if n, _ := sm["name"].(string); strings.Contains(n, "api") {
				bound = true
			}
		}
	}
	assert.True(t, bound, "the ClusterRole must be bound to the API service account")
}
