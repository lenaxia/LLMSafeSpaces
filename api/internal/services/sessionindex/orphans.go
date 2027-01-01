// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package sessionindex

import (
	"context"
	"errors"

	"github.com/lenaxia/llmsafespaces/api/internal/interfaces"
	"github.com/lenaxia/llmsafespaces/pkg/types"
)

// ErrOrphanStoreUnavailable is returned by the S5 orphan methods when the
// backing database does not implement interfaces.SessionOrphanStore.
var ErrOrphanStoreUnavailable = errors.New("session index: orphan store unavailable")

var _ interfaces.SessionOrphanStore = (*Service)(nil)

func (s *Service) orphanStore() (interfaces.SessionOrphanStore, error) {
	if o, ok := s.db.(interfaces.SessionOrphanStore); ok {
		return o, nil
	}
	return nil, ErrOrphanStoreUnavailable
}

// ListSessionOrphanState returns the rows that carry orphan bookkeeping.
func (s *Service) ListSessionOrphanState(ctx context.Context, workspaceID string) (map[string]types.SessionOrphanState, error) {
	o, err := s.orphanStore()
	if err != nil {
		return nil, err
	}
	return o.ListSessionOrphanState(ctx, workspaceID)
}

// RecordSessionOrphanConfirmation counts one definitive not-found verdict.
func (s *Service) RecordSessionOrphanConfirmation(ctx context.Context, workspaceID, sessionID string, threshold int) (bool, error) {
	o, err := s.orphanStore()
	if err != nil {
		return false, err
	}
	return o.RecordSessionOrphanConfirmation(ctx, workspaceID, sessionID, threshold)
}

// ClearSessionOrphan resets the row's orphan bookkeeping.
func (s *Service) ClearSessionOrphan(ctx context.Context, workspaceID, sessionID string) error {
	o, err := s.orphanStore()
	if err != nil {
		return err
	}
	return o.ClearSessionOrphan(ctx, workspaceID, sessionID)
}

// ListOrphanedSessions returns the workspace's orphaned rows.
func (s *Service) ListOrphanedSessions(ctx context.Context, workspaceID string) ([]types.SessionListItem, error) {
	o, err := s.orphanStore()
	if err != nil {
		return nil, err
	}
	return o.ListOrphanedSessions(ctx, workspaceID)
}
