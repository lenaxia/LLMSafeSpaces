// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package workflows

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestDeleteSessionAuthorized_SkipsTheWorkspaceOrchestrator — every
// automatic delete path (retention caps, superseded attempts, node
// retries) funnels through DeleteSessionAuthorized; the guard makes it
// refuse the workspace orchestrator before any pod call
// (tsk-junior-henna-wounds, NEG_JanitorDeletesOrch's defense).
func TestDeleteSessionAuthorized_SkipsTheWorkspaceOrchestrator(t *testing.T) {
	port, deleted := newAuthorizedDeleteServer(t)
	prop := &recordingPropagator{}
	SetProtectedSessionGuard(func(_ context.Context, ws, sid string) bool { return ws == "ws-1" && sid == "ses_orch" })
	t.Cleanup(func() { SetProtectedSessionGuard(nil) })
	pp := &stubPasswordProvider{password: "pw"}

	ok := DeleteSessionAuthorized(context.Background(), noopLogger{}, nil, pp, prop, port, "ws-1", "127.0.0.1", "ses_orch", "board worker retention cap (#1966)")
	assert.False(t, ok, "the orchestrator is never deleted by automatic cleanup")
	assert.Empty(t, *deleted, "no pod-side delete is attempted")
	assert.Empty(t, prop.propagated())

	ok = DeleteSessionAuthorized(context.Background(), noopLogger{}, nil, pp, prop, port, "ws-1", "127.0.0.1", "ses_other", "board worker retention cap (#1966)")
	require.True(t, ok)
	assert.Equal(t, []string{"ses_other"}, *deleted)
}
