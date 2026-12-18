// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package longchain

// realllm_test.go — the tier-2/3 real-LLM legs' handle-selected ADAPTER
// CONSTRUCTION (contract §0.3 rule 4: "the harness handle selects the
// adapter"). This is a TEST file by design: the repo's agent-import
// boundary (Epic 65 US-65.6, pkg/repolint/agent_import.go) allows
// concrete-client exercisers in test files only — the suite's
// non-test code imports pkg/agent (the interface) + pkg/session (the
// contract types) alone, which is also the ONE-implementation rule's
// own seam discipline. The ASSERTIONS never branch here; only the
// CONSTRUCTION does.

import (
	"context"
	"fmt"
	"os"
	"strconv"
	"strings"

	"github.com/lenaxia/llmsafespaces/pkg/agent"
	"github.com/lenaxia/llmsafespaces/pkg/agent/opencode"
	"github.com/lenaxia/llmsafespaces/pkg/agent/pi"
	"github.com/lenaxia/llmsafespaces/pkg/agentd"
	"go.uber.org/zap"
)

// envPodResolver resolves the workspace pod's IP from the environment
// (the tier legs' static targeting; production routing uses the API
// wiring's resolver host — the suite is not production routing). It
// satisfies both adapters' resolver seams structurally (the
// agent.WorkspacePodResolver mirror + opencode.PodIPResolver).
type envPodResolver struct{}

func (envPodResolver) GetWorkspacePodIP(_ context.Context, _, _ string) (string, error) {
	ip := os.Getenv(EnvPodIP)
	if ip == "" {
		return "", fmt.Errorf("longchain: %s is not set — the harness endpoint is unknown", EnvPodIP)
	}
	return ip, nil
}

// envPasswordResolver resolves the agentd bridge's basic-auth password
// from the environment (empty where the bridge is unauthenticated).
func envPasswordResolver(_ context.Context, _ string) (string, error) {
	return os.Getenv(EnvAgentdPass), nil
}

// envAgentdPort resolves the harness port the real adapters dial: the
// pod mode rides agentd.AgentPort (the pod's own harness port); the
// LOCAL-SPAWN mode names the spawned child's claimed port through
// LONGCHAIN_AGENTD_PORT (the spawn binds a free port, never a fixed
// one — the port-ownership discipline). A malformed value fails LOUD —
// a silently-defaulted port would dial a foreign server.
func envAgentdPort() int {
	raw := strings.TrimSpace(os.Getenv(EnvAgentdPort))
	if raw == "" {
		return agentd.AgentPort
	}
	port, err := strconv.Atoi(raw)
	if err != nil || port <= 0 {
		panic(fmt.Sprintf("longchain: %s=%q is malformed — the harness port must be a positive integer (loud, never a silent default)", EnvAgentdPort, raw))
	}
	return port
}

// newRealHarness constructs the handle's production adapter (the ONE
// handle-selected construction site; both adapters ride the pod-local
// agentd bridge on pkg/agentd.AgentPort — the resolvers resolve on
// every call, no dialing at construction). Unknown handles fail typed —
// the registry is the vocabulary, never a branch.
func newRealHarness(handle agent.AgentType) (EnduranceHarness, error) {
	logger := zap.NewNop()
	switch handle {
	case agent.AgentTypeOpenCode:
		return opencode.NewAdapter(envPasswordResolver, envPodResolver{}, logger, opencode.WithAdapterPort(envAgentdPort())), nil
	case agent.AgentTypePi:
		return pi.NewAdapter(pi.NewPodTransport(envPasswordResolver, envPodResolver{}, logger), logger), nil
	default:
		flags, err := DeclaredFlags(handle)
		if err != nil {
			return nil, err
		}
		return nil, fmt.Errorf("longchain: harness %q declares %s but carries no real-LLM construction — land the handle-selected adapter here (contract §0.3 rule 4)", handle, flags.ProcessModel)
	}
}
