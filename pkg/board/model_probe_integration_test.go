// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build integration

package board_test

// model_probe_integration_test.go — the workspace model health probe's
// board-side pins (2026-12-13 incident; the prober's decision pins are
// api/internal/app/board_model_probe_test.go, PG-free). The line's
// contract: WIRED renders the cached verdict verbatim (the health read
// never probes — no I/O inside a board read); UNWIRED renders the line
// ABSENT (never zero-valued, never a fabricated verdict).

import (
	"context"
	"time"

	"github.com/lenaxia/llmsafespaces/pkg/board"
)

type fakeModelProbe struct{ v *board.HealthDefaultModel }

func (f *fakeModelProbe) DefaultModelProbe(_ context.Context) *board.HealthDefaultModel { return f.v }

func (s *BoardSuite) TestHealthDefaultModel_WiredRendersVerbatim() {
	probe := &fakeModelProbe{v: &board.HealthDefaultModel{
		ID:        "glm-5.3-flash",
		Status:    board.ModelProbe429,
		LastProbe: time.Date(2026, 12, 13, 9, 0, 0, 0, time.UTC),
		Detail:    `429 "No deployments available for selected model"`,
	}}
	svc := board.NewService(s.pool, s.cfg, board.WithModelProbeSource(probe))
	h, err := svc.BoardHealthInWorkspace(context.Background(), s.seedWorkspace())
	s.Require().NoError(err)
	s.Require().NotNil(h.DefaultModel, "a wired source renders the line")
	s.Require().Equal("glm-5.3-flash", h.DefaultModel.ID)
	s.Require().Equal(board.ModelProbe429, h.DefaultModel.Status)
	s.Require().Equal(`429 "No deployments available for selected model"`, h.DefaultModel.Detail)
	s.Require().Equal(2026, h.DefaultModel.LastProbe.Year())
}

func (s *BoardSuite) TestHealthDefaultModel_UnwiredAbsent() {
	svc := board.NewService(s.pool, s.cfg)
	h, err := svc.BoardHealthInWorkspace(context.Background(), s.seedWorkspace())
	s.Require().NoError(err)
	s.Require().Nil(h.DefaultModel, "an unwired source renders the line ABSENT, never zero-valued")
}
