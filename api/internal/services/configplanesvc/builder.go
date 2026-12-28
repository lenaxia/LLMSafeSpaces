// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

// Package configplanesvc builds and stores each workspace's typed
// desired-state manifest (pkg/configplane) from Postgres, and fans the
// single config-change notify (configplane.Notifier) out to the running
// pods in scope. Story CF1 of the session-antientropy consolidation
// (design 02 §1.1 rows 5, 6a, 14, 18; §2.6 config column).
package configplanesvc

import (
	"context"
	"errors"
	"fmt"

	"github.com/lenaxia/llmsafespaces/pkg/configplane"
)

// WorkspaceRef identifies a workspace and the two scope keys a source
// needs to derive its desired set without another lookup.
type WorkspaceRef struct {
	WorkspaceID string
	OwnerUserID string
	OrgID       string // "" for a personal workspace
}

// Source derives one slice of a workspace's desired set from Postgres.
// A source must return an error rather than a partial set: the builder
// turns every key missing from a successful build into a removed
// record, so a silently partial source would remove still-desired
// entries (the model's NoDesiredRemoved; NEG_ConfigPartialManifestRemoves
// reproduces B-G3's zero-provider resync).
type Source interface {
	Name() string
	Desired(ctx context.Context, ws WorkspaceRef) ([]configplane.Desired, error)
}

// ErrConflict is returned by Store.Save when the stored revision is no
// longer prevRev (another replica built concurrently).
var ErrConflict = errors.New("configplane: manifest revision conflict")

// Store persists the latest manifest per workspace.
type Store interface {
	// Load returns the stored manifest, or nil when none was built yet.
	Load(ctx context.Context, workspaceID string) (*configplane.Manifest, error)
	// Save stores m iff the stored revision is still prevRev (0 = none
	// stored). Otherwise ErrConflict.
	Save(ctx context.Context, m configplane.Manifest, prevRev uint64) error
}

// Builder derives a workspace's manifest from its sources and advances
// the stored revision when the desired set changed.
type Builder struct {
	sources   []Source
	store     Store
	retention int
}

// NewBuilder constructs a Builder. retention <= 0 uses
// configplane.DefaultRemovedRetention.
func NewBuilder(store Store, retention int, sources ...Source) *Builder {
	return &Builder{sources: sources, store: store, retention: retention}
}

// maxBuildAttempts bounds the CAS retry loop under concurrent builds.
const maxBuildAttempts = 3

// Build derives the desired set, compares it with the stored manifest
// and stores the next revision when anything changed. It returns the
// current manifest and whether this call advanced the revision.
//
// Any source error aborts the build with nothing stored: an incomplete
// desired set is never revisioned (see Source).
func (b *Builder) Build(ctx context.Context, ws WorkspaceRef) (configplane.Manifest, bool, error) {
	if ws.WorkspaceID == "" {
		return configplane.Manifest{}, false, fmt.Errorf("configplane build: empty workspace id")
	}
	desired, err := b.desired(ctx, ws)
	if err != nil {
		return configplane.Manifest{}, false, err
	}
	for attempt := 0; ; attempt++ {
		prev, err := b.store.Load(ctx, ws.WorkspaceID)
		if err != nil {
			return configplane.Manifest{}, false, fmt.Errorf("configplane build: load: %w", err)
		}
		next, changed := configplane.Next(ws.WorkspaceID, prev, desired, b.retention)
		if !changed {
			return next, false, nil
		}
		var prevRev uint64
		if prev != nil {
			prevRev = prev.Rev
		}
		err = b.store.Save(ctx, next, prevRev)
		if err == nil {
			return next, true, nil
		}
		if !errors.Is(err, ErrConflict) || attempt+1 >= maxBuildAttempts {
			return configplane.Manifest{}, false, fmt.Errorf("configplane build: save: %w", err)
		}
	}
}

func (b *Builder) desired(ctx context.Context, ws WorkspaceRef) ([]configplane.Desired, error) {
	var out []configplane.Desired
	for _, s := range b.sources {
		d, err := s.Desired(ctx, ws)
		if err != nil {
			return nil, fmt.Errorf("configplane build: source %s: %w", s.Name(), err)
		}
		out = append(out, d...)
	}
	return out, nil
}
