// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package workspace

import (
	"context"
	"fmt"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/util/retry"

	v1 "github.com/lenaxia/llmsafespaces/pkg/apis/llmsafespaces/v1"
)

// ReportRelayBatchOutcome surfaces the API's relay batch outcome on
// the Workspace CRD (design 0061 §6, M4) as the CredentialsDelivered
// condition: False/<degrade reason> when the batch delivered no relay
// credentials, True/CredentialsDelivered on a clean batch.
//
// One writer per condition: the API owns CredentialsDelivered ("the pod
// received usable credentials"); the controller's staging pass owns
// CredentialsStaged ("sealed and sent") and never touches this one. The
// API used to write its degrade onto CredentialsStaged, where the
// controller's next successful staging pass — triggered by this very
// status write — reset it to True within one reconcile.
//
// The degrade reason is an INPUT by design (relay_staging_not_ready,
// relay_fallback_delivery): the builder owns the vocabulary and the
// pod-bootstrap hook pre-filters with secrets.IsRelayDegrade. Callers
// under flag-off never invoke this (the W15 contract: absent when
// relay-only key delivery is disabled).
//
// An unchanged condition is a no-op (no UpdateStatus), so repeated pod
// bootstraps do not churn the object.
func (s *Service) ReportRelayBatchOutcome(ctx context.Context, workspaceID, degradeReason string) error {
	wsClient, err := s.workspaceCRDClient()
	if err != nil {
		return fmt.Errorf("initialize workspace client: %w", err)
	}

	// Same optimistic-concurrency lane as the resume path: a concurrent
	// controller status write retries the get→upsert→UpdateStatus cycle.
	return retry.RetryOnConflict(retry.DefaultRetry, func() error {
		current, err := wsClient.Get(ctx, workspaceID, metav1.GetOptions{})
		if err != nil {
			return fmt.Errorf("get workspace %s: %w", workspaceID, err)
		}
		if !v1.SetCredentialsDeliveredCondition(current, degradeReason, metav1.Now()) {
			return nil
		}
		_, err = wsClient.UpdateStatus(ctx, current)
		return err
	})
}
