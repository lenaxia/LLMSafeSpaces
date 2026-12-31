// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package workspace

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/lenaxia/llmsafespaces/pkg/agentd"
	v1 "github.com/lenaxia/llmsafespaces/pkg/apis/llmsafespaces/v1"
)

// TestBusyCounts_ReadAgentdVerdict (tsk-fossil-trinket-cheers): the
// drain snapshot and the idle-suspend busy count read statusz's rendered
// status through agentd.SessionStatusIsBusy — the one verdict agentd also
// serves on MCP session_list and session_metadata. An interrupted turn is
// rendered idle by agentd (the live registry no longer lists it), so it
// holds neither the drain nor the idle-suspend veto.
func TestBusyCounts_ReadAgentdVerdict(t *testing.T) {
	sessions := []agentd.SessionInfo{
		{ID: "ses_idle", Status: "idle"},
		{ID: "ses_busy", Status: agentd.SessionStatusBusy, ContextUsed: 7},
		{ID: "ses_interrupted", Status: "idle"},
	}
	snap := snapshotFromStatusz(&agentd.StatuszResponse{Sessions: sessions})
	assert.Equal(t, map[string]int64{"ses_busy": 7}, snap.busy, "only the live turn holds the drain")

	ws := &v1.Workspace{}
	for _, s := range sessions {
		ws.Status.Sessions = append(ws.Status.Sessions, v1.AgentSessionStatus{ID: s.ID, Status: s.Status})
	}
	assert.Equal(t, 1, busyAgentSessions(ws), "only the live turn vetoes idle-suspend")
}
