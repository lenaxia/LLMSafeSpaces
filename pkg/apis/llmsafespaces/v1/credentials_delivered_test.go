// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package v1

import (
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func deliveredOf(ws *Workspace) *WorkspaceCondition {
	for i := range ws.Status.Conditions {
		if ws.Status.Conditions[i].Type == WorkspaceConditionCredentialsDelivered {
			return &ws.Status.Conditions[i]
		}
	}
	return nil
}

func TestSetCredentialsDeliveredCondition_Transitions(t *testing.T) {
	t0 := metav1.NewTime(time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC))
	t1 := metav1.NewTime(t0.Add(time.Minute))
	t2 := metav1.NewTime(t0.Add(2 * time.Minute))
	staged := WorkspaceCondition{Type: WorkspaceConditionCredentialsStaged, Status: "True", Reason: ReasonCredentialsStaged, Message: "1 provider(s) staged at revision r1"}
	ws := &Workspace{Status: WorkspaceStatus{Conditions: []WorkspaceCondition{staged}}}

	if !SetCredentialsDeliveredCondition(ws, "relay_staging_not_ready", t0) {
		t.Fatal("first write must report a change")
	}
	c := deliveredOf(ws)
	if c == nil || c.Status != "False" || c.Reason != "relay_staging_not_ready" || !c.LastTransitionTime.Equal(&t0) {
		t.Fatalf("degrade: %+v", c)
	}
	if SetCredentialsDeliveredCondition(ws, "relay_staging_not_ready", t1) {
		t.Fatal("an identical write is a no-op")
	}
	if !SetCredentialsDeliveredCondition(ws, "", t2) {
		t.Fatal("recovery must report a change")
	}
	c = deliveredOf(ws)
	if c.Status != "True" || c.Reason != ReasonCredentialsDelivered || !c.LastTransitionTime.Equal(&t2) {
		t.Fatalf("recovery: %+v", c)
	}
	if ws.Status.Conditions[0] != staged {
		t.Fatalf("CredentialsStaged must never be touched: %+v", ws.Status.Conditions[0])
	}
	if len(ws.Status.Conditions) != 2 {
		t.Fatalf("exactly one CredentialsDelivered entry: %+v", ws.Status.Conditions)
	}
}

func TestSetCredentialsDeliveredCondition_MessageRefreshKeepsClock(t *testing.T) {
	t0 := metav1.NewTime(time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC))
	ws := &Workspace{Status: WorkspaceStatus{Conditions: []WorkspaceCondition{{
		Type: WorkspaceConditionCredentialsDelivered, Status: "False", Reason: "relay_staging_not_ready",
		Message: "old", LastTransitionTime: t0,
	}}}}
	if !SetCredentialsDeliveredCondition(ws, "relay_staging_not_ready", metav1.NewTime(t0.Add(time.Hour))) {
		t.Fatal("a stale message must be refreshed")
	}
	c := deliveredOf(ws)
	if c.Message != CredentialsDeliveredMessage("relay_staging_not_ready") || !c.LastTransitionTime.Equal(&t0) {
		t.Fatalf("refresh: %+v", c)
	}
}
