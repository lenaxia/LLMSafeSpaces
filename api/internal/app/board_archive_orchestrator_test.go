// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package app

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	apiwf "github.com/lenaxia/llmsafespaces/api/internal/workflows"
)

type recordingArchiveIndex struct{ archived []string }

func (r *recordingArchiveIndex) SetArchived(_ context.Context, _, sessionID string, _ bool) error {
	r.archived = append(r.archived, sessionID)
	return nil
}

// TestBoardSessionArchiver_SkipsTheWorkspaceOrchestrator — the board's
// archive sweeps (stage ends, depose, quota eviction, RC6) never archive
// the workspace orchestrator (tsk-junior-henna-wounds).
func TestBoardSessionArchiver_SkipsTheWorkspaceOrchestrator(t *testing.T) {
	apiwf.SetProtectedSessionGuard(func(_ context.Context, _, sid string) bool { return sid == "ses_orch" })
	t.Cleanup(func() { apiwf.SetProtectedSessionGuard(nil) })
	idx := &recordingArchiveIndex{}
	var published []string
	archive := newBoardSessionArchiver(nil, nil, idx, func(_, sid string, _ bool) { published = append(published, sid) })

	require.NoError(t, archive(context.Background(), "ws-1", "ses_orch", "", "story done"))
	assert.Empty(t, idx.archived)
	assert.Empty(t, published)

	require.NoError(t, archive(context.Background(), "ws-1", "ses_worker", "", "story done"))
	assert.Equal(t, []string{"ses_worker"}, idx.archived)
}
