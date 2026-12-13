// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build integration

package board_test

// provenance_integration_test.go — design 0078 §2's read-edge
// derivations (C3: "provenance is derived, never denormalized"):
// target_workspace_name + target_workspace_orphaned ride the LEFT JOIN
// on the surviving workspace row — a live board renders them, an
// ORPHAN renders the marker (gating the adoption affordance, #2309)
// with its name still carried, and a suspended source is NOT orphaned
// (the DB row is live — the nuance stays in the backpressure note).

import (
	"context"


	"github.com/lenaxia/llmsafespaces/pkg/board"
)

// KILL-TEST prov-1 (review round-0 finding adopt-ui-orphan-field-unwired
// — the UI's premise is real): the serialization carries the two
// derivations — live: orphaned=false + the name; orphan:
// orphaned=true + the name STILL rendered (the row survives the
// soft-delete; the FK never dangles).
func (s *BoardSuite) TestProjects_OrphanProvenance() {
	ws := s.seedWorkspace()
	p := s.seedProject(ws, 4)

	// Live board: not orphaned, the name renders.
	live, err := s.svc.GetProject(context.Background(), "", p.ID)
	s.Require().NoError(err)
	s.False(live.TargetWorkspaceOrphaned, "a live source is not orphaned")
	s.NotEmpty(live.TargetWorkspaceName, "the derivation renders the source's name")
	s.Equal(ws, live.TargetWorkspaceID)

	// The listing carries the same derivations (every projectColumns
	// reader shares the join).
	listed, err := s.svc.ListProjects(context.Background(), testUser)
	s.Require().NoError(err)
	var row *board.Project
	for i := range listed {
		if listed[i].ID == p.ID {
			row = &listed[i]
		}
	}
	s.Require().NotNil(row, "the owner's listing includes the project")
	s.False(row.TargetWorkspaceOrphaned)
	s.NotEmpty(row.TargetWorkspaceName)

	// The source soft-deletes (MarkWorkspaceDeleted's one-UPDATE shape;
	// board rows untouched — the orphan state): the marker FLIPS at the
	// read edge with zero writes to the project row, and the name still
	// renders (the surviving row carries it).
	s.deleteWorkspaceRow(ws)
	orphan, err := s.svc.GetProject(context.Background(), "", p.ID)
	s.Require().NoError(err)
	s.True(orphan.TargetWorkspaceOrphaned, "the orphan marker is derived, always current")
	s.NotEmpty(orphan.TargetWorkspaceName, "the name renders even for orphans")
	s.Equal(ws, orphan.TargetWorkspaceID, "the binding is untouched — derivations are read-edge")

	// Re-list: the listing's marker flipped too (no stale snapshot).
	listed2, err := s.svc.ListProjects(context.Background(), testUser)
	s.Require().NoError(err)
	for i := range listed2 {
		if listed2[i].ID == p.ID {
			s.True(listed2[i].TargetWorkspaceOrphaned, "the listing derives fresh, never denormalized")
		}
	}

	// After ADOPTION the marker clears: the project's source is now a
	// live workspace (the rebind is the only writer of the binding).
	dest := s.seedWorkspace()
	_, err = s.svc.AdoptProject(context.Background(), s.owner(), p.ID, dest, "")
	s.Require().NoError(err)
	adopted, err := s.svc.GetProject(context.Background(), "", p.ID)
	s.Require().NoError(err)
	s.False(adopted.TargetWorkspaceOrphaned, "the adopted board reads live again")
	s.Equal(dest, adopted.TargetWorkspaceID)
}
