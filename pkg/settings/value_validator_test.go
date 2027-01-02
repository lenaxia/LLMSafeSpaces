// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package settings

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Settings audit S5 / F10: some instance settings name infrastructure
// facts the static schema cannot check (a StorageClass must EXIST in the
// cluster). InstanceService.SetValueValidator registers a save-time hook
// for one key; Set runs it after the schema Validate and before persist.
// The hook's verdict is typed: ErrValueRejected (the value is wrong — the
// handler maps it to 422) or ErrValidatorUnavailable (the check could not
// run — 503, fail closed: nothing persisted).

func TestSetValueValidator_RejectedValue_NotPersisted(t *testing.T) {
	store := &stubStore{data: map[string]json.RawMessage{}}
	svc := NewInstanceService(store, nil)
	svc.SetValueValidator("workspace.defaultStorageClass", func(_ context.Context, v any) error {
		return fmt.Errorf("%w: StorageClass %q not found", ErrValueRejected, v)
	})

	err := svc.Set(context.Background(), "workspace.defaultStorageClass", "longhrn-2r")
	require.Error(t, err)
	assert.ErrorIs(t, err, ErrValueRejected)
	assert.Contains(t, err.Error(), `StorageClass "longhrn-2r" not found`)
	_, persisted := store.data["workspace.defaultStorageClass"]
	assert.False(t, persisted, "a rejected value must not reach the store")
}

func TestSetValueValidator_AcceptedValue_Persisted(t *testing.T) {
	store := &stubStore{data: map[string]json.RawMessage{}}
	svc := NewInstanceService(store, nil)
	var seen any
	svc.SetValueValidator("workspace.defaultStorageClass", func(_ context.Context, v any) error {
		seen = v
		return nil
	})

	require.NoError(t, svc.Set(context.Background(), "workspace.defaultStorageClass", "longhorn-2r"))
	assert.Equal(t, "longhorn-2r", seen, "the validator receives the normalized value")
	assert.JSONEq(t, `"longhorn-2r"`, string(store.data["workspace.defaultStorageClass"]))
}

func TestSetValueValidator_UntypedError_FailsClosedAsUnavailable(t *testing.T) {
	// A validator that returns a bare error (no sentinel) is treated as
	// "could not check" — fail closed, never as a silent pass.
	store := &stubStore{data: map[string]json.RawMessage{}}
	svc := NewInstanceService(store, nil)
	svc.SetValueValidator("workspace.defaultStorageClass", func(context.Context, any) error {
		return errors.New("apiserver timeout")
	})

	err := svc.Set(context.Background(), "workspace.defaultStorageClass", "gp3")
	require.Error(t, err)
	assert.ErrorIs(t, err, ErrValidatorUnavailable)
	assert.NotErrorIs(t, err, ErrValueRejected)
	_, persisted := store.data["workspace.defaultStorageClass"]
	assert.False(t, persisted)
}

func TestSetValueValidator_SchemaInvalid_ValidatorNotCalled(t *testing.T) {
	// The schema check runs first; a shape-invalid value never reaches
	// the (possibly network-bound) validator.
	svc := newTestInstanceService()
	called := false
	svc.SetValueValidator("workspace.defaultStorageClass", func(context.Context, any) error {
		called = true
		return nil
	})
	err := svc.Set(context.Background(), "workspace.defaultStorageClass", 42)
	require.Error(t, err)
	assert.False(t, called)
}

func TestSetValueValidator_HelmPinned_ReadOnlyWinsValidatorNotCalled(t *testing.T) {
	svc := newTestInstanceService()
	svc.SetHelmOverrides(map[string]any{"workspace.defaultStorageClass": "longhorn-2r"})
	called := false
	svc.SetValueValidator("workspace.defaultStorageClass", func(context.Context, any) error {
		called = true
		return nil
	})
	err := svc.Set(context.Background(), "workspace.defaultStorageClass", "longhorn")
	assert.ErrorIs(t, err, ErrReadOnly)
	assert.False(t, called)
}

func TestSetValueValidator_OtherKeysUnaffected(t *testing.T) {
	svc := newTestInstanceService()
	svc.SetValueValidator("workspace.defaultStorageClass", func(context.Context, any) error {
		return ErrValueRejected
	})
	assert.NoError(t, svc.Set(context.Background(), "instance.name", "MyCorp"))
}

func TestSetValueValidator_UnknownKey_Ignored(t *testing.T) {
	// Defensive, mirroring SetHelmOverrides: a typo'd key registers
	// nothing (and cannot panic).
	svc := newTestInstanceService()
	svc.SetValueValidator("workspace.noSuchKey", func(context.Context, any) error { return ErrValueRejected })
	assert.NoError(t, svc.Set(context.Background(), "workspace.defaultStorageClass", "gp3"))
}

func TestHelmPinnedString(t *testing.T) {
	svc := newTestInstanceService()
	_, pinned, err := svc.HelmPinnedString("workspace.defaultStorageClass")
	assert.NoError(t, err)
	assert.False(t, pinned, "no override = not pinned")

	svc.SetHelmOverrides(map[string]any{"workspace.defaultStorageClass": "longhorn-2r"})
	v, pinned, err := svc.HelmPinnedString("workspace.defaultStorageClass")
	assert.NoError(t, err)
	assert.True(t, pinned)
	assert.Equal(t, "longhorn-2r", v)

	_, pinned, err = svc.HelmPinnedString("instance.name")
	assert.NoError(t, err)
	assert.False(t, pinned)
}

func TestHelmPinnedString_WrongType_IsErrorNotUnpinned(t *testing.T) {
	// A non-string override must not read as ("", pinned) or as unpinned:
	// either would let a caller silently skip enforcement.
	svc := newTestInstanceService()
	svc.SetHelmOverrides(map[string]any{"workspace.defaultStorageClass": 42})
	v, pinned, err := svc.HelmPinnedString("workspace.defaultStorageClass")
	assert.Error(t, err)
	assert.True(t, pinned)
	assert.Empty(t, v)
}
