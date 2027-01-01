// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package v1

import (
	"fmt"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// CredentialsDeliveredMessage is the message of the CredentialsDelivered
// condition for a batch outcome ("" = clean relay batch).
func CredentialsDeliveredMessage(degradeReason string) string {
	if degradeReason == "" {
		return "the pod's last secret batch delivered its relay credentials"
	}
	return fmt.Sprintf(
		"relay credentials not delivered (%s): the pod's last secret batch carried no usable relay token; AI calls fail until a batch delivers them, unless a migration-mode raw-key fallback (relay_fallback_delivery) stands in — CredentialsStaged shows the controller's staging side",
		degradeReason)
}

// SetCredentialsDeliveredCondition upserts CredentialsDelivered from a
// relay batch outcome on an in-memory Workspace: True/CredentialsDelivered
// for a clean batch (degradeReason ""), False/<degradeReason> for a
// degraded one. The reason is passed through verbatim — the batch
// builder owns the vocabulary (pkg/secrets.IsRelayDegrade).
//
// The API is this condition's only writer; the controller never touches
// it. Returns false when the write would change nothing (same status,
// reason and message), so callers skip the status write and repeated
// pod bootstraps do not churn the object. A status or reason change bumps
// LastTransitionTime; nothing else does.
func SetCredentialsDeliveredCondition(ws *Workspace, degradeReason string, now metav1.Time) bool {
	status, reason := "True", ReasonCredentialsDelivered
	if degradeReason != "" {
		status, reason = "False", degradeReason
	}
	message := CredentialsDeliveredMessage(degradeReason)
	for i := range ws.Status.Conditions {
		c := &ws.Status.Conditions[i]
		if c.Type != WorkspaceConditionCredentialsDelivered {
			continue
		}
		if c.Status == status && c.Reason == reason {
			if c.Message == message {
				return false
			}
			c.Message = message
			return true
		}
		c.Status, c.Reason, c.Message, c.LastTransitionTime = status, reason, message, now
		return true
	}
	ws.Status.Conditions = append(ws.Status.Conditions, WorkspaceCondition{
		Type:               WorkspaceConditionCredentialsDelivered,
		Status:             status,
		Reason:             reason,
		Message:            message,
		LastTransitionTime: now,
	})
	return true
}
