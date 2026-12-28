// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package buildsvc_test

import (
	"context"
	"sort"
	"sync"
	"time"

	"github.com/lenaxia/llmsafespaces/api/internal/imagefactory"
	"github.com/lenaxia/llmsafespaces/api/internal/imagefactory/buildsvc"
	"github.com/lenaxia/llmsafespaces/api/internal/services/database"
)

// memStore is an in-memory image_factory_builds / _configs /
// _known_failures with the production store's guard semantics: every
// transition is "UPDATE … WHERE id = $1 AND status = 'dispatched'" in one
// critical section (the row lock), a lost race returns
// imagefactory.ErrBuildNotOpen with no side effect. It counts every write
// so tests can assert exactly-once.
type memStore struct {
	mu      sync.Mutex
	builds  map[string]*imagefactory.Build
	configs map[string]*imagefactory.Config
	// knownFailures is keyed like the table's PK (selection_hash, base_name).
	knownFailures map[string]imagefactory.KnownFailure
	// kfInserts counts INSERT … ON CONFLICT executions (the upsert would
	// hide a duplicate write behind one PK row; the count does not).
	kfInserts int
	// transitions counts terminal writes per build.
	transitions map[string]int
	// calls counts every store method call (the inert-reconciler proof).
	calls int
	// verifyMarks counts successful MarkBuildVerifyPending writes.
	verifyMarks int
	// conflictOnCommit makes CreateConfigAndBuild return database.ErrConflict.
	conflictOnCommit bool
	committed        []imagefactory.Build
}

func newMemStore() *memStore {
	return &memStore{
		builds:        map[string]*imagefactory.Build{},
		configs:       map[string]*imagefactory.Config{},
		knownFailures: map[string]imagefactory.KnownFailure{},
		transitions:   map[string]int{},
	}
}

var (
	_ buildsvc.ReconcileStore = (*memStore)(nil)
	_ buildsvc.CommitStore    = (*memStore)(nil)
)

func (m *memStore) CreateConfigAndBuild(_ context.Context, c *imagefactory.Config, b *imagefactory.Build) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.calls++
	if m.conflictOnCommit {
		return database.ErrConflict
	}
	c.ID = "cfg-" + b.ID
	b.ConfigID = c.ID
	if b.StartedAt.IsZero() {
		b.StartedAt = time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	}
	cc, bb := *c, *b
	m.configs[c.ID] = &cc
	m.builds[b.ID] = &bb
	m.committed = append(m.committed, bb)
	return nil
}

func (m *memStore) GetBuild(_ context.Context, id string) (imagefactory.Build, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.calls++
	b, ok := m.builds[id]
	if !ok {
		return imagefactory.Build{}, database.ErrNotFound
	}
	return *b, nil
}

// guard is the WHERE status = 'dispatched' check; caller holds mu.
func (m *memStore) guard(id string) (*imagefactory.Build, error) {
	b, ok := m.builds[id]
	if !ok || b.Status != imagefactory.BuildDispatched {
		return nil, imagefactory.ErrBuildNotOpen
	}
	return b, nil
}

func (m *memStore) TransitionBuildSucceeded(_ context.Context, buildID, configID, imageRef, digest string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.calls++
	b, err := m.guard(buildID)
	if err != nil {
		return err
	}
	b.Status, b.ImageRef, b.Digest, b.NextPollAt, b.VerifyPendingSince = imagefactory.BuildSucceeded, imageRef, digest, nil, nil
	m.transitions[buildID]++
	if c, ok := m.configs[configID]; ok {
		c.Status = imagefactory.StatusReady
	}
	return nil
}

func (m *memStore) TransitionBuildFailed(_ context.Context, buildID, configID string, kf imagefactory.KnownFailure) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.calls++
	b, err := m.guard(buildID)
	if err != nil {
		return err
	}
	if b.VerifyPendingSince != nil { // AND verify_pending_since IS NULL
		return imagefactory.ErrBuildNotOpen
	}
	b.Status, b.FailureReason, b.Explanation, b.FailureClass, b.NextPollAt, b.VerifyPendingSince = imagefactory.BuildFailed, kf.FailureReason, kf.Explanation, "build", nil, nil
	m.transitions[buildID]++
	m.kfInserts++
	m.knownFailures[kf.SelectionHash+"|"+kf.BaseName] = kf
	if c, ok := m.configs[configID]; ok {
		c.Status = imagefactory.StatusRejected
	}
	return nil
}

func (m *memStore) TransitionBuildFailedClass(_ context.Context, buildID, configID, class, failureReason, explanation string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.calls++
	b, err := m.guard(buildID)
	if err != nil {
		return err
	}
	b.Status, b.FailureReason, b.Explanation, b.FailureClass, b.NextPollAt, b.VerifyPendingSince = imagefactory.BuildFailed, failureReason, explanation, class, nil, nil
	m.transitions[buildID]++
	if c, ok := m.configs[configID]; ok {
		c.Status = imagefactory.StatusRejected
	}
	return nil
}

// MarkBuildVerifyPending mirrors the SQL guard: status = 'dispatched' AND
// verify_pending_since IS NULL.
func (m *memStore) MarkBuildVerifyPending(_ context.Context, buildID string, at, nextCheckAt time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.calls++
	b, err := m.guard(buildID)
	if err != nil {
		return err
	}
	if b.VerifyPendingSince != nil {
		return imagefactory.ErrBuildNotOpen
	}
	a, n := at, nextCheckAt
	b.VerifyPendingSince, b.NextPollAt = &a, &n
	m.verifyMarks++
	return nil
}

func (m *memStore) ClaimDueBuilds(_ context.Context, providerName string, now time.Time, lease time.Duration, limit int) ([]imagefactory.Build, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.calls++
	ids := make([]string, 0, len(m.builds))
	for id := range m.builds {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	var out []imagefactory.Build
	for _, id := range ids {
		b := m.builds[id]
		if len(out) >= limit {
			break
		}
		if b.Status != imagefactory.BuildDispatched || b.Provider != providerName {
			continue
		}
		pollDue := b.NextPollAt != nil && !b.NextPollAt.After(now)
		deadlineDue := b.DeadlineAt != nil && !b.DeadlineAt.After(now)
		if !pollDue && !deadlineDue {
			continue
		}
		next := now.Add(lease)
		b.NextPollAt = &next
		out = append(out, *b)
	}
	return out, nil
}

func (m *memStore) SetBuildPollState(_ context.Context, buildID string, nextPollAt time.Time, misses int) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.calls++
	b, err := m.guard(buildID)
	if err != nil {
		return nil // guarded no-op, like the SQL
	}
	n := nextPollAt
	b.NextPollAt, b.PollMisses = &n, misses
	return nil
}

func (m *memStore) ListStaleForeignBuilds(_ context.Context, activeProvider string, startedBefore time.Time, limit int) ([]imagefactory.Build, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.calls++
	var out []imagefactory.Build
	for _, b := range m.builds {
		if len(out) < limit && b.Status == imagefactory.BuildDispatched && b.Provider != activeProvider && b.StartedAt.Before(startedBefore) {
			out = append(out, *b)
		}
	}
	return out, nil
}

// insert seeds a row directly (a build committed by an earlier process).
func (m *memStore) insert(b imagefactory.Build) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if b.ConfigID == "" {
		b.ConfigID = "cfg-" + b.ID
	}
	m.configs[b.ConfigID] = &imagefactory.Config{ID: b.ConfigID, Status: imagefactory.StatusBuilding}
	bb := b
	m.builds[b.ID] = &bb
}

func (m *memStore) build(id string) imagefactory.Build {
	m.mu.Lock()
	defer m.mu.Unlock()
	return *m.builds[id]
}

func (m *memStore) callCount() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.calls
}
