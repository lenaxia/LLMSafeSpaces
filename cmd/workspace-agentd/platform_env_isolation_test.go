// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"os"
	"path/filepath"
	"strconv"
)

// platformEnvVarsCleared are the pod-injected inputs agentd uses to reach the
// platform API: the URL, the workspace identity, and the bootstrap
// credential coordinates. tsk-fabled-deckhand-remembers: the suite
// also runs inside real workspace pods, where all of these are live.
// A test that assumed "deps unset" created 10 real board projects.
var platformEnvVarsCleared = []string{
	"LLMSAFESPACE_API_URL",
	"LLMSAFESPACE_API_PUBLIC_URL",
	"WORKSPACE_ID",
}

// isolatePlatformEnvForTests makes the test binary hermetic against
// the pod's platform env. It runs once in TestMain, before m.Run, so
// every test starts from the CI ambient: no API URL, no workspace id, and a
// bootstrap token path that does not exist. The real default token
// path (/var/run/bootstrap/token) is readable in a workspace pod, so
// clearing the override alone is not enough. It is pointed at a path
// that is never created. Tests that need these values set them with
// t.Setenv, against an httptest server.
//
// The bootstrap secrets output is a WRITE coordinate, so it is also
// redirected to a nonexistent directory: a test can never overwrite
// the pod's real secrets batch.
//
// Re-exec'd helper children skip this: they inherit the parent's
// already-isolated env, plus any t.Setenv the spawning test made,
// which a second pass here would overwrite.
func isolatePlatformEnvForTests() {
	if isReExecHelperProcess() {
		return
	}
	for _, k := range platformEnvVarsCleared {
		_ = os.Unsetenv(k)
	}
	nowhere := filepath.Join(os.TempDir(), "agentd-test-no-platform-creds-"+strconv.Itoa(os.Getpid()))
	_ = os.Setenv("LLMSAFESPACE_BOOTSTRAP_TOKEN_FILE", filepath.Join(nowhere, "token"))
	_ = os.Setenv("LLMSAFESPACE_BOOTSTRAP_SECRETS_OUT", filepath.Join(nowhere, "secrets.json"))
}
