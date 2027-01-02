// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build integration

package main

// Latent defect L2 (coverage audit 01-matrix.md §7.1b): the rotate-kek
// re-wrap was a blind `UPDATE … WHERE id = $3`. The runbook advertises the
// rotation as zero-downtime (helm/KEK-ROTATION.md: "The API pod is
// running"), so an API credential update can land between the coordinator's
// ListRotationRows read and its UpdateRotationRow write. The blind write then
// re-wrapped the STALE plaintext over the user's new secret — a silent lost
// update of encrypted credential material.

import (
	"context"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/pkg/secrets"
)

// interleavingStore runs beforeUpdate exactly once, immediately before the
// first UpdateRotationRow reaches Postgres — the deterministic form of "an
// API write lands between the rotation's read and its write".
type interleavingStore struct {
	secrets.RotationStore
	once         sync.Once
	beforeUpdate func()
}

func (s *interleavingStore) UpdateRotationRow(ctx context.Context, table, rowID string, oldCT, newCT []byte, newVer int) error {
	s.once.Do(s.beforeUpdate)
	return s.RotationStore.UpdateRotationRow(ctx, table, rowID, oldCT, newCT, newVer)
}

func TestIntegration_Rotate_ConcurrentCredentialUpdateNotLost(t *testing.T) {
	store, pool := newIntegrationStore(t)
	ctx := context.Background()

	oldMaster := integrationMasterKey(0x10)
	newMaster := integrationMasterKey(0x20)
	oldKey := secrets.DeriveServerKey(oldMaster, "provider-credentials")
	newKey := secrets.DeriveServerKey(newMaster, "provider-credentials")

	id := seedProviderCredential(t, pool, "admin", encryptFor(t, oldKey, "sk-stale"), 1)

	oldP, newP, err := buildCLIProviders(oldMaster, newMaster)
	require.NoError(t, err)

	// The concurrent API write: the operator rotates their provider key
	// while the CLI is mid-table. The API (still on the old KEK during the
	// window) writes the new secret.
	apiCT := encryptFor(t, oldKey, "sk-fresh")
	store2 := &interleavingStore{
		RotationStore: &ownRowsStore{RotationStore: store, own: map[string]bool{id: true}},
		beforeUpdate: func() {
			_, err := pool.Exec(ctx,
				`UPDATE provider_credentials SET ciphertext = $1, key_version = 1, version = version + 1 WHERE id = $2::uuid`,
				apiCT, id)
			require.NoError(t, err)
		},
	}
	coord := secrets.NewRotationCoordinator(store2, oldP, newP)

	res, err := coord.RotateTable(ctx, "provider_credentials", "", 2, false)
	require.NoError(t, err)
	// The API's write survives.
	readPlain := func() (string, int) {
		var ct []byte
		var ver int
		require.NoError(t, pool.QueryRow(ctx,
			`SELECT ciphertext, key_version FROM provider_credentials WHERE id = $1::uuid`, id).Scan(&ct, &ver))
		k := oldKey
		if ver == 2 {
			k = newKey
			ct = stripStaticPrefix(t, ct)
		}
		pt, err := secrets.DecryptSecret(k, ct)
		require.NoError(t, err)
		return string(pt), ver
	}
	pt, ver := readPlain()
	assert.Equal(t, "sk-fresh", pt, "the concurrent credential update must not be overwritten with the stale plaintext")
	assert.Equal(t, 1, ver)

	// The rotation must refuse to overwrite the changed row and say so.
	assert.Equal(t, 0, res.Processed, "a row changed under the rotation must not count as rotated")
	require.Equal(t, 1, res.Failed, "the conflicting row must be reported so the operator re-runs")
	assert.ErrorIs(t, res.Errors[0].Error, secrets.ErrRotationRowChanged)

	// A plain re-run (the runbook's recovery) rotates the fresh value.
	res, err = secrets.NewRotationCoordinator(&ownRowsStore{RotationStore: store, own: map[string]bool{id: true}}, oldP, newP).
		RotateTable(ctx, "provider_credentials", "", 2, false)
	require.NoError(t, err)
	assert.Equal(t, 1, res.Processed)
	assert.Equal(t, 0, res.Failed)
	pt, ver = readPlain()
	assert.Equal(t, "sk-fresh", pt)
	assert.Equal(t, 2, ver)
}
