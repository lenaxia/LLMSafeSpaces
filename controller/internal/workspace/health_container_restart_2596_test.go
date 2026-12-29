// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package workspace

// health_container_restart_2596_test.go — #2596 (J3): an OOM kill of the
// workspace container restarted it while the pod stayed Running, and
// /status said agentRestarts: 0 with no restart condition. agentd's
// sidecar now records the container restart (reason container_restart,
// from the supervisor's changed boot id); the controller attributes it
// from kubelet's record of the workspace container's last termination.

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	v1 "github.com/lenaxia/llmsafespaces/pkg/apis/llmsafespaces/v1"
)

func workspacePodWithLastTermination(ws *v1.Workspace, reason string) *corev1.Pod {
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: podName(ws.Name, string(ws.UID)), Namespace: ws.Namespace},
		Status: corev1.PodStatus{
			Phase: corev1.PodRunning,
			ContainerStatuses: []corev1.ContainerStatus{
				{Name: "agentd", RestartCount: 0},
				{
					Name:         "workspace",
					RestartCount: 1,
					LastTerminationState: corev1.ContainerState{
						Terminated: &corev1.ContainerStateTerminated{Reason: reason, ExitCode: 137},
					},
				},
			},
		},
	}
}

func TestMirrorAgentSupervisor_ContainerRestartOOMAttributed_2596(t *testing.T) {
	r, ws, _ := setupSupervisorHealthTest(t, supervisorHealthz(1, agentdReasonContainerRestart, "", time.Now(), 0, ""))
	require.NoError(t, r.Create(context.Background(), workspacePodWithLastTermination(ws, "OOMKilled")))

	r.checkAgentHealth(context.Background(), ws)

	require.NotNil(t, ws.Status.AgentSupervisor)
	assert.Equal(t, int32(1), ws.Status.AgentSupervisor.AgentRestarts, "the restart is counted")
	require.NotNil(t, ws.Status.AgentSupervisor.LastAgentRestart)
	assert.Equal(t, "oom", ws.Status.AgentSupervisor.LastAgentRestart.Reason, "kubelet's OOMKilled attributes the container restart")
	assert.Contains(t, ws.Status.AgentSupervisor.LastAgentRestart.LastError, "OOMKilled")
	var cond *v1.WorkspaceCondition
	for i := range ws.Status.Conditions {
		if ws.Status.Conditions[i].Type == v1.WorkspaceConditionAgentRestarted {
			cond = &ws.Status.Conditions[i]
		}
	}
	require.NotNil(t, cond, "the AgentRestarted condition must be set")
	assert.Contains(t, cond.Message, "reason: oom")
	assert.NotContains(t, cond.Message, ";")
}

func TestMirrorAgentSupervisor_ContainerRestartNonOOMKept_2596(t *testing.T) {
	r, ws, _ := setupSupervisorHealthTest(t, supervisorHealthz(1, agentdReasonContainerRestart, "", time.Now(), 0, ""))
	require.NoError(t, r.Create(context.Background(), workspacePodWithLastTermination(ws, "Error")))
	r.checkAgentHealth(context.Background(), ws)
	require.NotNil(t, ws.Status.AgentSupervisor.LastAgentRestart)
	assert.Equal(t, agentdReasonContainerRestart, ws.Status.AgentSupervisor.LastAgentRestart.Reason)
}

func TestMirrorAgentSupervisor_ContainerRestartNoPodKept_2596(t *testing.T) {
	r, ws, _ := setupSupervisorHealthTest(t, supervisorHealthz(1, agentdReasonContainerRestart, "", time.Now(), 0, ""))
	r.checkAgentHealth(context.Background(), ws)
	require.NotNil(t, ws.Status.AgentSupervisor.LastAgentRestart)
	assert.Equal(t, agentdReasonContainerRestart, ws.Status.AgentSupervisor.LastAgentRestart.Reason, "a pod read failure keeps agentd's reason")
}
