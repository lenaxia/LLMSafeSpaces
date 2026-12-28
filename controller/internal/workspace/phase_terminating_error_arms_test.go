// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package workspace

// phase_terminating_error_arms_test.go — handleTerminating's
// apiserver-failure arm (coverage audit S8).

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	v1 "github.com/lenaxia/llmsafespaces/pkg/apis/llmsafespaces/v1"
)

// --- handleTerminating ----------------------------------------------------

func TestHandleTerminating_PasswordSecretDeleteError_KeepsFinalizer(t *testing.T) {
	ws := makeWorkspace("ws-su-term", "default", v1.WorkspacePhaseTerminating)
	ws.Finalizers = []string{WorkspaceFinalizer}
	r, cur := storedFixture(t, ws, makePasswordSecret("ws-su-term", "default"))
	raw := injectFaults(t, r, interceptor.Funcs{Delete: failDelete[*corev1.Secret]()})

	_, err := r.handleTerminating(context.Background(), cur)
	require.ErrorIs(t, err, errInjected)
	got := storedWs(t, raw, ws.Name)
	assert.Contains(t, got.Finalizers, WorkspaceFinalizer,
		"the finalizer must hold until the password Secret is gone (it is the only cleanup path for it)")
	assert.NotEqual(t, v1.WorkspacePhaseTerminated, got.Status.Phase)
	objPresent(t, raw, passwordSecretName(ws.Name), &corev1.Secret{}, "the Secret survived the failed delete")
}
