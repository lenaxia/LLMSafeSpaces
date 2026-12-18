// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package longchain

// realllm.go — the tier-2/3 real-LLM legs' CREDENTIAL GATE (the
// contract §5 rule 3: "Tier 2/3 suites call against a REAL LLM through a
// REAL harness session (the real pi child / the real opencode server —
// selected by the harness handle, never by a framework branch)").
//
// The gate is the local/test.sh pattern (LLM_BASE_URL / LLM_API_KEY /
// LLM_MODEL): absent credentials produce a LOUD typed skip NAMING the
// missing flag — a SKIP is never a pass (§5 rule 5). The harness-
// endpoint environment gates the same way (each absent piece names
// itself): LONGCHAIN_POD_IP (the workspace pod's IP — both adapters
// resolve the pod-local agentd bridge, pkg/agentd.AgentPort) and
// LONGCHAIN_AGENTD_PASSWORD (the bridge's basic-auth password; empty
// where the bridge is unauthenticated).
//
// This file stays harness-BLIND — it imports pkg/agent (the interface)
// and pkg/session (the contract types) only, per the repo's agent-import
// boundary (Epic 65 US-65.6: platform code imports the seam, never an
// implementation). The handle-selected ADAPTER CONSTRUCTION lives in
// realllm_test.go (test files are the boundary rule's legitimate
// concrete-client exercisers) — the assertions never branch there; only
// the CONSTRUCTION does (contract §0.3 rule 4).

import (
	"fmt"
	"os"
)

// The credential-pattern flags (local/test.sh's exact names) and the
// harness-endpoint environment.
const (
	EnvLLMBaseURL = "LLM_BASE_URL"
	EnvLLMAPIKey  = "LLM_API_KEY"
	EnvLLMModel   = "LLM_MODEL"

	EnvPodIP       = "LONGCHAIN_POD_IP"
	EnvAgentdPass  = "LONGCHAIN_AGENTD_PASSWORD"
	EnvAgentdPort  = "LONGCHAIN_AGENTD_PORT"
	EnvWorkspaceID = "LONGCHAIN_WORKSPACE_ID"
	EnvUserID      = "LONGCHAIN_USER_ID"
)

// missingCredential returns the FIRST missing credential flag of the
// local/test.sh pattern ("" when all three are set) — the skip NAMES it.
func missingCredential() string {
	for _, env := range []string{EnvLLMBaseURL, EnvLLMAPIKey, EnvLLMModel} {
		if os.Getenv(env) == "" {
			return env
		}
	}
	return ""
}

// missingEndpoint returns the FIRST missing harness-endpoint variable
// ("" when the pod target is fully named).
func missingEndpoint() string {
	if os.Getenv(EnvPodIP) == "" {
		return EnvPodIP
	}
	return ""
}

// realLLMSkipReason is the loud skip wording (contract §5 rule 5: a SKIP
// is never a pass — it names the flag). The full credential pattern is
// named alongside whichever flag is missing, so the operator sees the
// whole gate and the specific gap.
func realLLMSkipReason() string {
	if flag := missingCredential(); flag != "" {
		return fmt.Sprintf("SKIP (contract §5 rule 5): the B4 real-LLM leg requires the credential pattern LLM_BASE_URL / LLM_API_KEY / LLM_MODEL (local/test.sh) — %s is not set; a SKIP is never a pass", flag)
	}
	if env := missingEndpoint(); env != "" {
		return fmt.Sprintf("SKIP (contract §5 rule 5): the B4 real-LLM leg requires a reachable harness endpoint — %s is not set; a SKIP is never a pass", env)
	}
	return ""
}
