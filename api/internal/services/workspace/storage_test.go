// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package workspace

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	apierrors "github.com/lenaxia/llmsafespaces/api/internal/errors"
	"github.com/lenaxia/llmsafespaces/pkg/types"
)

func storageLimitRange(name string, items ...corev1.LimitRangeItem) corev1.LimitRange {
	return corev1.LimitRange{ObjectMeta: metav1.ObjectMeta{Name: name}, Spec: corev1.LimitRangeSpec{Limits: items}}
}

func pvcMax(q string) corev1.LimitRangeItem {
	return corev1.LimitRangeItem{Type: corev1.LimitTypePersistentVolumeClaim,
		Max: corev1.ResourceList{corev1.ResourceStorage: resource.MustParse(q)}}
}

func TestLimitRangeStorageCap(t *testing.T) {
	platform := storageCap{Bytes: 1024 * bytesPerGi, Source: storageCapSourcePlatform}
	cases := []struct {
		name   string
		base   storageCap
		items  []corev1.LimitRange
		wantGi int64
		source string
		lr     string
	}{
		{"no LimitRanges keeps the platform cap", platform, nil, 1024, storageCapSourcePlatform, ""},
		{"ops-prod 100Gi binds", platform, []corev1.LimitRange{storageLimitRange("workspace-limits", pvcMax("100Gi"))}, 100, storageCapSourceLimitRange, "workspace-limits"},
		{"the smallest of several wins", platform, []corev1.LimitRange{
			storageLimitRange("a", pvcMax("200Gi")), storageLimitRange("b", pvcMax("50Gi")),
		}, 50, storageCapSourceLimitRange, "b"},
		{"a LimitRange above the platform cap does not raise it", platform, []corev1.LimitRange{storageLimitRange("big", pvcMax("4Ti"))}, 1024, storageCapSourcePlatform, ""},
		{"container/pod items and a PVC min-only item are ignored", platform, []corev1.LimitRange{storageLimitRange("mixed",
			corev1.LimitRangeItem{Type: corev1.LimitTypeContainer, Max: corev1.ResourceList{corev1.ResourceMemory: resource.MustParse("1Gi")}},
			corev1.LimitRangeItem{Type: corev1.LimitTypePersistentVolumeClaim, Min: corev1.ResourceList{corev1.ResourceStorage: resource.MustParse("1Gi")}},
		)}, 1024, storageCapSourcePlatform, ""},
		{"an uncapped platform still takes the LimitRange", storageCap{}, []corev1.LimitRange{storageLimitRange("lr", pvcMax("100Gi"))}, 100, storageCapSourceLimitRange, "lr"},
		{"decimal units floor to whole Gi for display", platform, []corev1.LimitRange{storageLimitRange("dec", pvcMax("100G"))}, 93, storageCapSourceLimitRange, "dec"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := limitRangeStorageCap(tc.base, tc.items)
			assert.Equal(t, tc.wantGi, got.Gi())
			assert.Equal(t, tc.source, got.Source)
			assert.Equal(t, tc.lr, got.LimitRange)
		})
	}
}

// A create above the namespace LimitRange max is refused before any CR
// write (it would otherwise fail at PVC admission and park in Pending).
func TestCreateWorkspace_StorageAboveLimitRangeMax_Refused(t *testing.T) {
	f := newFixture(t)
	f.svc.config.MaxStorageGi = 1024
	f.svc.SetLimitRangeLister(func(context.Context, string) ([]corev1.LimitRange, error) {
		return []corev1.LimitRange{storageLimitRange("workspace-limits", pvcMax("100Gi"))}, nil
	})
	_, err := f.svc.CreateWorkspace(context.Background(), "user1", types.CreateWorkspaceRequest{
		Name: "big", Runtime: "python:3.10", StorageSize: "150Gi", Harness: "opencode",
	})
	require.Error(t, err)
	var apiErr *apierrors.APIError
	require.True(t, errors.As(err, &apiErr))
	assert.Equal(t, "storage_exceeds_cap", apiErr.Code)
	assert.Contains(t, apiErr.Message, `LimitRange "workspace-limits" max (100Gi)`)
	f.ws.AssertNotCalled(t, "Create", mock.Anything, mock.Anything)
}

// The create path keeps its fail-open LimitRange posture: an unreadable
// LimitRange leaves the platform cap in force.
func TestCreateWorkspace_StorageCap_LimitRangeUnreadable_PlatformCapStillBinds(t *testing.T) {
	f := newFixture(t)
	f.svc.config.MaxStorageGi = 1024
	f.svc.SetLimitRangeLister(func(context.Context, string) ([]corev1.LimitRange, error) {
		return nil, errors.New("forbidden")
	})
	_, err := f.svc.CreateWorkspace(context.Background(), "user1", types.CreateWorkspaceRequest{
		Name: "huge", Runtime: "python:3.10", StorageSize: "2048Gi", Harness: "opencode",
	})
	var apiErr *apierrors.APIError
	require.True(t, errors.As(err, &apiErr), "%v", err)
	assert.Equal(t, "storage_exceeds_cap", apiErr.Code)
	assert.Contains(t, apiErr.Message, "platform maximum (1024 Gi")
	f.ws.AssertNotCalled(t, "Create", mock.Anything, mock.Anything)
}
