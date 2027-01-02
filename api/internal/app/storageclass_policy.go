// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package app

import (
	"context"
	"fmt"
	"time"

	k8serrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	"github.com/lenaxia/llmsafespaces/pkg/settings"
)

// storageClassLookupTimeout bounds the save-time apiserver Get so a slow
// apiserver cannot hang the admin PUT.
const storageClassLookupTimeout = 5 * time.Second

// configureStorageClassPolicy wires workspace.defaultStorageClass as
// infrastructure policy (settings audit S5, F9/F10):
//
//   - pin non-empty: the Helm value is pinned (Tier 1, read-only; PUT
//     returns 409). The workspace service additionally rejects a
//     request-body storageClass that differs from the pin (422), and the
//     chart defaults webhooks.allowedStorageClassNames to the pin.
//   - pin empty: the key stays admin-mutable, but a save is checked
//     against the cluster — a non-existent StorageClass is a 422
//     ("StorageClass not found") instead of every later create sitting
//     Pending for 5 min and entering Recovery. "" (cluster default) is
//     always accepted. A failed lookup (RBAC, apiserver) fails closed
//     (503, nothing saved).
//
// cs nil keeps the pre-S5 save behavior (no cluster to consult).
func configureStorageClassPolicy(is *settings.InstanceService, pin string, cs kubernetes.Interface) {
	key := settings.KeyWorkspaceDefaultStorageClass.Name()
	if pin != "" {
		is.SetHelmOverrides(map[string]any{key: pin})
	}
	if cs == nil {
		return
	}
	is.SetValueValidator(key, func(ctx context.Context, value any) error {
		name, _ := value.(string)
		if name == "" {
			return nil
		}
		ctx, cancel := context.WithTimeout(ctx, storageClassLookupTimeout)
		defer cancel()
		_, err := cs.StorageV1().StorageClasses().Get(ctx, name, metav1.GetOptions{})
		switch {
		case err == nil:
			return nil
		case k8serrors.IsNotFound(err):
			return fmt.Errorf("%w: StorageClass %q not found in the cluster", settings.ErrValueRejected, name)
		default:
			return fmt.Errorf("%w: could not verify StorageClass %q: %w", settings.ErrValidatorUnavailable, name, err)
		}
	})
}
