// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package workspace

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	k8sfake "k8s.io/client-go/kubernetes/fake"

	imocks "github.com/lenaxia/llmsafespaces/api/internal/mocks"
	kmocks "github.com/lenaxia/llmsafespaces/mocks/kubernetes"
	lmocks "github.com/lenaxia/llmsafespaces/mocks/logger"
	v1 "github.com/lenaxia/llmsafespaces/pkg/apis/llmsafespaces/v1"
)

// Design 0061 §6 (M4): the batch-build outcome surfaces on the Workspace
// CRD as the CredentialsDelivered condition (the API is its only writer)
// — False/<reason> on a degraded batch, True on the next clean batch.
// The reason is an INPUT (relay_staging_not_ready,
// relay_fallback_delivery) passed through verbatim.
func TestReportRelayBatchOutcome_DegradeWritesFalseWithReason(t *testing.T) {
	f := newDeliveredCondFixture(t)
	crd := deliveredCondCRD("ws-1")
	f.ws.On("Get", mock.Anything, "ws-1", mock.Anything).Return(crd, nil)
	var persisted *v1.Workspace
	f.ws.On("UpdateStatus", mock.Anything, mock.Anything).
		Run(func(args mock.Arguments) { persisted = args.Get(1).(*v1.Workspace) }).
		Return(nil, nil).Once()

	err := f.svc.ReportRelayBatchOutcome(context.Background(), "ws-1", "relay_staging_not_ready")
	require.NoError(t, err)
	require.NotNil(t, persisted)

	cond := findDeliveredCond(t, persisted)
	assert.Equal(t, "False", cond.Status)
	assert.Equal(t, "relay_staging_not_ready", cond.Reason)
	assert.Contains(t, cond.Message, "relay_staging_not_ready",
		"the message answers 'why does my workspace have no models'")
	assert.False(t, cond.LastTransitionTime.IsZero())
}

func TestReportRelayBatchOutcome_CleanBatchWritesTrue(t *testing.T) {
	f := newDeliveredCondFixture(t)
	crd := deliveredCondCRD("ws-1")
	f.ws.On("Get", mock.Anything, "ws-1", mock.Anything).Return(crd, nil)
	var persisted *v1.Workspace
	f.ws.On("UpdateStatus", mock.Anything, mock.Anything).
		Run(func(args mock.Arguments) { persisted = args.Get(1).(*v1.Workspace) }).
		Return(nil, nil).Once()

	err := f.svc.ReportRelayBatchOutcome(context.Background(), "ws-1", "")
	require.NoError(t, err)

	cond := findDeliveredCond(t, persisted)
	assert.Equal(t, "True", cond.Status)
	assert.Equal(t, v1.ReasonCredentialsDelivered, cond.Reason)
}

// A repeated same-state write refreshes a stale message WITHOUT bumping
// LastTransitionTime.
func TestReportRelayBatchOutcome_SameStatePreservesTransitionTime(t *testing.T) {
	f := newDeliveredCondFixture(t)
	first := metav1.NewTime(metav1.Now().Add(-time.Hour))
	crd := deliveredCondCRD("ws-1")
	crd.Status.Conditions = []v1.WorkspaceCondition{{
		Type: v1.WorkspaceConditionCredentialsDelivered, Status: "False",
		Reason: "relay_staging_not_ready", Message: "old message",
		LastTransitionTime: first,
	}}
	f.ws.On("Get", mock.Anything, "ws-1", mock.Anything).Return(crd, nil)
	var persisted *v1.Workspace
	f.ws.On("UpdateStatus", mock.Anything, mock.Anything).
		Run(func(args mock.Arguments) { persisted = args.Get(1).(*v1.Workspace) }).
		Return(nil, nil).Once()

	require.NoError(t, f.svc.ReportRelayBatchOutcome(context.Background(), "ws-1", "relay_staging_not_ready"))

	cond := findDeliveredCond(t, persisted)
	assert.Equal(t, first, cond.LastTransitionTime,
		"same status+reason must not bump LastTransitionTime")
	assert.NotEqual(t, "old message", cond.Message, "message still refreshes")
}

// A status write racing the controller retries on conflict — the
// service's established RetryOnConflict pattern (resume path).
func TestReportRelayBatchOutcome_RetriesOnConflict(t *testing.T) {
	f := newDeliveredCondFixture(t)
	conflict := apierrors.NewConflict(
		schema.GroupResource{Group: "llmsafespaces.io", Resource: "workspaces"},
		"ws-1", assert.AnError)
	// A fresh object per Get, as the API server returns: the retry
	// re-applies the upsert to the re-read state.
	f.ws.On("Get", mock.Anything, "ws-1", mock.Anything).Return(deliveredCondCRD("ws-1"), nil).Once()
	f.ws.On("Get", mock.Anything, "ws-1", mock.Anything).Return(deliveredCondCRD("ws-1"), nil).Once()
	f.ws.On("UpdateStatus", mock.Anything, mock.Anything).Return(nil, conflict).Once()
	f.ws.On("UpdateStatus", mock.Anything, mock.Anything).Return(nil, nil).Once()

	err := f.svc.ReportRelayBatchOutcome(context.Background(), "ws-1", "relay_staging_not_ready")
	require.NoError(t, err, "the conflict must be retried to success")
	f.ws.AssertNumberOfCalls(t, "UpdateStatus", 2)
}

func TestReportRelayBatchOutcome_MissingWorkspaceIsAnError(t *testing.T) {
	f := newDeliveredCondFixture(t)
	f.ws.On("Get", mock.Anything, "ws-404", mock.Anything).
		Return(nil, apierrors.NewNotFound(
			schema.GroupResource{Group: "llmsafespaces.io", Resource: "workspaces"}, "ws-404"))

	err := f.svc.ReportRelayBatchOutcome(context.Background(), "ws-404", "relay_staging_not_ready")
	assert.Error(t, err, "a missing CR is a loud error, not a silent skip")
}

// --- fixture ---------------------------------------------------------------

func newDeliveredCondFixture(t *testing.T) struct {
	svc *Service
	ws  *kmocks.MockWorkspaceInterface
} {
	t.Helper()

	log := lmocks.NewMockLogger()
	log.On("Info", mock.Anything, mock.Anything).Maybe()
	log.On("Warn", mock.Anything, mock.Anything).Maybe()
	log.On("Error", mock.Anything, mock.Anything, mock.Anything).Maybe()
	log.On("With", mock.Anything).Return(log).Maybe()

	k8s := kmocks.NewMockKubernetesClient()
	v1i := kmocks.NewMockLLMSafespacesV1Interface()
	ws := kmocks.NewMockWorkspaceInterface()
	k8s.On("LlmsafespacesV1").Return(v1i, nil)
	v1i.On("Workspaces", "default").Return(ws)
	k8s.On("Clientset").Return(k8sfake.NewSimpleClientset())

	db := &imocks.MockDatabaseService{}
	cache := &imocks.MockCacheService{}
	met := &imocks.MockMetricsService{}
	met.On("RecordRequest", mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything).Maybe()

	svc, err := New(log, k8s, db, cache, met, &Config{Namespace: "default"})
	require.NoError(t, err)

	return struct {
		svc *Service
		ws  *kmocks.MockWorkspaceInterface
	}{svc: svc, ws: ws}
}

func deliveredCondCRD(name string) *v1.Workspace {
	return &v1.Workspace{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "default"},
		Spec:       v1.WorkspaceSpec{Runtime: "python:3.11", Owner: v1.WorkspaceOwner{UserID: "user-1"}},
		Status:     v1.WorkspaceStatus{Phase: v1.WorkspacePhaseActive},
	}
}

func findDeliveredCond(t *testing.T, ws *v1.Workspace) v1.WorkspaceCondition {
	t.Helper()
	for _, c := range ws.Status.Conditions {
		if c.Type == v1.WorkspaceConditionCredentialsDelivered {
			return c
		}
	}
	t.Fatal("CredentialsDelivered condition not found on persisted status")
	return v1.WorkspaceCondition{}
}

// r1 arms — the flip paths and the no-op/preservation contracts.

// False→True (and True→False) on an existing condition bumps
// LastTransitionTime — the transition clock is real state, not an
// artifact of append-order.
func TestReportRelayBatchOutcome_FalseToTrueBumpsTransitionTime(t *testing.T) {
	f := newDeliveredCondFixture(t)
	first := metav1.NewTime(metav1.Now().Add(-time.Hour))
	crd := deliveredCondCRD("ws-1")
	crd.Status.Conditions = []v1.WorkspaceCondition{{
		Type: v1.WorkspaceConditionCredentialsDelivered, Status: "False",
		Reason: "relay_staging_not_ready", Message: "degraded",
		LastTransitionTime: first,
	}}
	f.ws.On("Get", mock.Anything, "ws-1", mock.Anything).Return(crd, nil)
	var persisted *v1.Workspace
	f.ws.On("UpdateStatus", mock.Anything, mock.Anything).
		Run(func(args mock.Arguments) { persisted = args.Get(1).(*v1.Workspace) }).
		Return(nil, nil).Once()

	require.NoError(t, f.svc.ReportRelayBatchOutcome(context.Background(), "ws-1", ""))
	cond := findDeliveredCond(t, persisted)
	assert.Equal(t, "True", cond.Status)
	assert.True(t, cond.LastTransitionTime.After(first.Time),
		"a False→True heal is a real transition")
}

func TestReportRelayBatchOutcome_TrueToFalseBumpsTransitionTime(t *testing.T) {
	f := newDeliveredCondFixture(t)
	first := metav1.NewTime(metav1.Now().Add(-time.Hour))
	crd := deliveredCondCRD("ws-1")
	crd.Status.Conditions = []v1.WorkspaceCondition{{
		Type: v1.WorkspaceConditionCredentialsDelivered, Status: "True",
		Reason: v1.ReasonCredentialsDelivered, Message: v1.CredentialsDeliveredMessage(""),
		LastTransitionTime: first,
	}}
	f.ws.On("Get", mock.Anything, "ws-1", mock.Anything).Return(crd, nil)
	var persisted *v1.Workspace
	f.ws.On("UpdateStatus", mock.Anything, mock.Anything).
		Run(func(args mock.Arguments) { persisted = args.Get(1).(*v1.Workspace) }).
		Return(nil, nil).Once()

	require.NoError(t, f.svc.ReportRelayBatchOutcome(context.Background(), "ws-1", "relay_staging_not_ready"))
	cond := findDeliveredCond(t, persisted)
	assert.Equal(t, "False", cond.Status)
	assert.True(t, cond.LastTransitionTime.After(first.Time),
		"a True→False degrade is a real transition")
}

// An unchanged condition is a NO-OP — no UpdateStatus at all, so
// every clean pod bootstrap does not rewrite the object.
func TestReportRelayBatchOutcome_AlreadyTrueIsANoWrite(t *testing.T) {
	f := newDeliveredCondFixture(t)
	crd := deliveredCondCRD("ws-1")
	crd.Status.Conditions = []v1.WorkspaceCondition{{
		Type: v1.WorkspaceConditionCredentialsDelivered, Status: "True",
		Reason: v1.ReasonCredentialsDelivered, Message: v1.CredentialsDeliveredMessage(""),
		LastTransitionTime: metav1.NewTime(metav1.Now().Add(-time.Minute)),
	}}
	f.ws.On("Get", mock.Anything, "ws-1", mock.Anything).Return(crd, nil)
	// No UpdateStatus expectation at all: any call fails the test.

	require.NoError(t, f.svc.ReportRelayBatchOutcome(context.Background(), "ws-1", ""))
	f.ws.AssertNumberOfCalls(t, "UpdateStatus", 0)
}

// One writer per condition: the API's degrade never touches the
// controller's CredentialsStaged — neither its status/reason/message
// nor its transition clock — and never creates it.
func TestReportRelayBatchOutcome_NeverWritesCredentialsStaged(t *testing.T) {
	for _, reason := range []string{"relay_staging_not_ready", "relay_fallback_delivery", ""} {
		t.Run("reason="+reason, func(t *testing.T) {
			f := newDeliveredCondFixture(t)
			staged := v1.WorkspaceCondition{
				Type: v1.WorkspaceConditionCredentialsStaged, Status: "True",
				Reason: v1.ReasonCredentialsStaged, Message: "3 provider(s) staged at revision r7",
				LastTransitionTime: metav1.NewTime(metav1.Now().Add(-time.Hour)),
			}
			crd := deliveredCondCRD("ws-1")
			crd.Status.Conditions = []v1.WorkspaceCondition{staged}
			f.ws.On("Get", mock.Anything, "ws-1", mock.Anything).Return(crd, nil)
			var persisted *v1.Workspace
			f.ws.On("UpdateStatus", mock.Anything, mock.Anything).
				Run(func(args mock.Arguments) { persisted = args.Get(1).(*v1.Workspace) }).
				Return(nil, nil).Once()

			require.NoError(t, f.svc.ReportRelayBatchOutcome(context.Background(), "ws-1", reason))
			require.NotNil(t, persisted)
			require.Len(t, persisted.Status.Conditions, 2)
			assert.Equal(t, staged, persisted.Status.Conditions[0], "CredentialsStaged is the controller's")
			findDeliveredCond(t, persisted)
		})
	}

	f := newDeliveredCondFixture(t)
	f.ws.On("Get", mock.Anything, "ws-1", mock.Anything).Return(deliveredCondCRD("ws-1"), nil)
	var persisted *v1.Workspace
	f.ws.On("UpdateStatus", mock.Anything, mock.Anything).
		Run(func(args mock.Arguments) { persisted = args.Get(1).(*v1.Workspace) }).
		Return(nil, nil).Once()
	require.NoError(t, f.svc.ReportRelayBatchOutcome(context.Background(), "ws-1", "relay_staging_not_ready"))
	for _, c := range persisted.Status.Conditions {
		assert.NotEqual(t, v1.WorkspaceConditionCredentialsStaged, c.Type, "the API must never create CredentialsStaged")
	}
}

// The client-initialization failure propagates as a loud error, not a
// silent skip (the workspaceCRDClient error path).
func TestReportRelayBatchOutcome_ClientInitFailurePropagates(t *testing.T) {
	log := lmocks.NewMockLogger()
	log.On("Info", mock.Anything, mock.Anything).Maybe()
	log.On("Warn", mock.Anything, mock.Anything).Maybe()
	log.On("Error", mock.Anything, mock.Anything, mock.Anything).Maybe()
	log.On("With", mock.Anything).Return(log).Maybe()

	k8s := kmocks.NewMockKubernetesClient()
	k8s.On("Clientset").Return(k8sfake.NewSimpleClientset())
	k8s.On("LlmsafespacesV1").Return(nil, assert.AnError) // init fails

	svc, err := New(log, k8s, &imocks.MockDatabaseService{}, &imocks.MockCacheService{},
		&imocks.MockMetricsService{}, &Config{Namespace: "default"})
	require.NoError(t, err)

	err = svc.ReportRelayBatchOutcome(context.Background(), "ws-1", "relay_staging_not_ready")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "initialize workspace client")
}
