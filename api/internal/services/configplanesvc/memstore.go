// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package configplanesvc

import (
	"context"
	"sync"

	"github.com/lenaxia/llmsafespaces/pkg/configplane"
)

// MemStore is an in-memory Store with the PgStore's CAS semantics, for
// tests and unwired deployments.
type MemStore struct {
	mu sync.Mutex
	m  map[string]configplane.Manifest
}

// NewMemStore constructs an empty MemStore.
func NewMemStore() *MemStore { return &MemStore{m: map[string]configplane.Manifest{}} }

var _ Store = (*MemStore)(nil)

// Load implements Store.
func (s *MemStore) Load(_ context.Context, workspaceID string) (*configplane.Manifest, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	m, ok := s.m[workspaceID]
	if !ok {
		return nil, nil
	}
	cp := m
	cp.Entries = append([]configplane.Entry(nil), m.Entries...)
	return &cp, nil
}

// Save implements Store.
func (s *MemStore) Save(_ context.Context, m configplane.Manifest, prevRev uint64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	cur, ok := s.m[m.WorkspaceID]
	switch {
	case !ok && prevRev != 0, ok && cur.Rev != prevRev:
		return ErrConflict
	}
	cp := m
	cp.Entries = append([]configplane.Entry(nil), m.Entries...)
	s.m[m.WorkspaceID] = cp
	return nil
}
