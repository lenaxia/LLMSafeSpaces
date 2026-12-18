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

	"github.com/lenaxia/llmsafespaces/pkg/agent"
	"github.com/lenaxia/llmsafespaces/pkg/agent/opencode"
	"github.com/lenaxia/llmsafespaces/pkg/agent/pi"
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

// newRealHarness constructs the handle's production adapter (the ONE
// handle-selected construction site; both adapters ride the pod-local
// agentd bridge on pkg/agentd.AgentPort — the resolvers resolve on
// every call, no dialing at construction). Unknown handles fail typed —
// the registry is the vocabulary, never a branch.
func newRealHarness(handle agent.AgentType) (EnduranceHarness, error) {
	logger := zap.NewNop()
	switch handle {
	case agent.AgentTypeOpenCode:
		return opencode.NewAdapter(envPasswordResolver, envPodResolver{}, logger), nil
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
