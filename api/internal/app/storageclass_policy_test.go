// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package app

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	storagev1 "k8s.io/api/storage/v1"
	k8serrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	k8sfake "k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/lenaxia/llmsafespaces/pkg/settings"
)

// Settings audit S5 / F10: workspace.defaultStorageClass is an
// infrastructure fact. A typo used to save fine and then park every
// create in Pending for 5 min → Recovery. configureStorageClassPolicy
// (the app.go seam) pins the Helm value and registers a save-time
// "StorageClass exists" check backed by the API's clientset.

type memStore struct{ data map[string][]byte }

func (m *memStore) GetAllInstanceSettings(context.Context) (map[string]json.RawMessage, error) {
	out := make(map[string]json.RawMessage, len(m.data))
	for k, v := range m.data {
		out[k] = v
	}
	return out, nil
}

func (m *memStore) SetInstanceSetting(_ context.Context, key string, value json.RawMessage) error {
	m.data[key] = value
	return nil
}

func newMemSettings() (*settings.InstanceService, *memStore) {
	st := &memStore{data: map[string][]byte{}}
	return settings.NewInstanceService(st, nil), st
}

func TestConfigureStorageClassPolicy_NonExistentClass_Rejected(t *testing.T) {
	cs := k8sfake.NewSimpleClientset(&storagev1.StorageClass{ObjectMeta: metav1.ObjectMeta{Name: "longhorn-2r"}})
	is, st := newMemSettings()
	configureStorageClassPolicy(is, "", cs)

	err := is.Set(context.Background(), "workspace.defaultStorageClass", "longhrn-2r")
	require.Error(t, err)
	assert.ErrorIs(t, err, settings.ErrValueRejected)
	assert.Contains(t, err.Error(), `StorageClass "longhrn-2r" not found`)
	assert.Empty(t, st.data)
}

func TestConfigureStorageClassPolicy_ExistingClass_Saved(t *testing.T) {
	cs := k8sfake.NewSimpleClientset(&storagev1.StorageClass{ObjectMeta: metav1.ObjectMeta{Name: "longhorn-2r"}})
	is, st := newMemSettings()
	configureStorageClassPolicy(is, "", cs)

	require.NoError(t, is.Set(context.Background(), "workspace.defaultStorageClass", "longhorn-2r"))
	assert.Equal(t, `"longhorn-2r"`, string(st.data["workspace.defaultStorageClass"]))
}

func TestConfigureStorageClassPolicy_Empty_IsClusterDefault_NoLookup(t *testing.T) {
	cs := k8sfake.NewSimpleClientset()
	looked := false
	cs.PrependReactor("get", "storageclasses", func(k8stesting.Action) (bool, runtime.Object, error) {
		looked = true
		return false, nil, nil
	})
	is, _ := newMemSettings()
	configureStorageClassPolicy(is, "", cs)

	require.NoError(t, is.Set(context.Background(), "workspace.defaultStorageClass", ""))
	assert.False(t, looked, `"" means the cluster default StorageClass; nothing to look up`)
}

func TestConfigureStorageClassPolicy_LookupError_FailsClosedUnavailable(t *testing.T) {
	cs := k8sfake.NewSimpleClientset()
	cs.PrependReactor("get", "storageclasses", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, k8serrors.NewForbidden(schema.GroupResource{Group: "storage.k8s.io", Resource: "storageclasses"}, "gp3", errors.New("rbac"))
	})
	is, st := newMemSettings()
	configureStorageClassPolicy(is, "", cs)

	err := is.Set(context.Background(), "workspace.defaultStorageClass", "gp3")
	require.Error(t, err)
	assert.ErrorIs(t, err, settings.ErrValidatorUnavailable)
	assert.NotErrorIs(t, err, settings.ErrValueRejected, "a forbidden lookup is not proof the class is missing")
	assert.Empty(t, st.data)
}

func TestConfigureStorageClassPolicy_Pin_MarksHelmManaged(t *testing.T) {
	is, _ := newMemSettings()
	configureStorageClassPolicy(is, "longhorn-2r", k8sfake.NewSimpleClientset())

	v, pinned, err := is.HelmPinnedString("workspace.defaultStorageClass")
	assert.NoError(t, err)
	assert.True(t, pinned)
	assert.Equal(t, "longhorn-2r", v)
	assert.ErrorIs(t, is.Set(context.Background(), "workspace.defaultStorageClass", "gp3"), settings.ErrReadOnly)
}

func TestConfigureStorageClassPolicy_NoPin_NotHelmManaged(t *testing.T) {
	is, _ := newMemSettings()
	configureStorageClassPolicy(is, "", k8sfake.NewSimpleClientset())
	_, pinned, err := is.HelmPinnedString("workspace.defaultStorageClass")
	assert.NoError(t, err)
	assert.False(t, pinned)
}

func TestConfigureStorageClassPolicy_NilClientset_NoValidatorNoPanic(t *testing.T) {
	// Defensive: a test/dev boot without a clientset keeps the pre-S5
	// behavior rather than panicking on every save.
	is, _ := newMemSettings()
	configureStorageClassPolicy(is, "", nil)
	assert.NoError(t, is.Set(context.Background(), "workspace.defaultStorageClass", "anything"))
}
