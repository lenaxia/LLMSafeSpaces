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

	"github.com/lenaxia/llmsafespaces/pkg/types"
)

// Review r1 (#2568): the LimitRange pre-check fails OPEN on a read error
// (RBAC not yet rolled, apiserver hiccup) and lets a within-caps create
// through. A refactor that returned the lister error would 500 every
// create in exactly the RBAC-skew rollout window.
func TestCreateWorkspace_LimitRangePreCheck_PassesThrough(t *testing.T) {
	cases := []struct {
		name   string
		lister func(context.Context, string) ([]corev1.LimitRange, error)
	}{
		{"lister read error fails open", func(context.Context, string) ([]corev1.LimitRange, error) {
			return nil, errors.New(`limitranges is forbidden: User "system:serviceaccount:lss:api" cannot list resource "limitranges"`)
		}},
		{"within the namespace caps", func(context.Context, string) ([]corev1.LimitRange, error) {
			return []corev1.LimitRange{{
				ObjectMeta: metav1.ObjectMeta{Name: "workspace-defaults"},
				Spec: corev1.LimitRangeSpec{Limits: []corev1.LimitRangeItem{{
					Type: corev1.LimitTypeContainer,
					Max:  corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("64"), corev1.ResourceMemory: resource.MustParse("512Gi")},
				}}},
			}}, nil
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			f.svc.SetLimitRangeLister(tc.lister)
			f.ws.On("Create", mock.Anything, mock.Anything).Return(crdWorkspace("ws-1", "default", "user1", "10Gi"), nil).Once()
			f.db.On("CreateWorkspace", mock.Anything, mock.Anything).Return(nil)

			result, err := f.svc.CreateWorkspace(context.Background(), "user1", types.CreateWorkspaceRequest{
				Name: "my-workspace", Runtime: "python:3.10", StorageSize: "10Gi", Harness: "opencode",
			})
			require.NoError(t, err)
			assert.NotNil(t, result)
			f.ws.AssertCalled(t, "Create", mock.Anything, mock.Anything)
		})
	}
}
