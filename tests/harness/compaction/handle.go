// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package compaction

import (
	"context"
	"fmt"
	neturl "net/url"
	"os"
	"strconv"
	"strings"

	"github.com/lenaxia/llmsafespaces/pkg/agent"
	"github.com/lenaxia/llmsafespaces/pkg/agentd"
)

// handle.go — the suite's harness × witness table and the real-LLM
// lane's loud-skip decision (§5 rule 5: a SKIP is never a pass — it
// NAMES what is missing).

// compactionSchedulingFlag is the §1.3 capability flag the suite reads:
// how a busy-session compact behaves (B5) — the harness's scheduling
// witness for the compact verb's promise.
const compactionSchedulingFlag = "compaction.scheduling"

// The flag's two declared witnesses (the contract §1.3 registry's
// compaction.scheduling row — both present, a binding, not an absence).
const (
	// SchedulingScheduledAtBoundary — pi: the boundary watcher answers
	// "scheduled" and the promise is real: the fire waits for the
	// harness-attested idle transition, re-confirms it fresh, and only
	// then issues the compact (never at a running turn).
	SchedulingScheduledAtBoundary = "scheduled_at_boundary"

	// SchedulingServerSideQueue — opencode: the summarize route queues
	// server-side and completes at the turn boundary; the promise
	// keeps itself.
	SchedulingServerSideQueue = "server_side_queue"
)

// knownScheduling is the registry witness set (§1.3).
func knownScheduling() []string {
	return []string{SchedulingScheduledAtBoundary, SchedulingServerSideQueue}
}

// validateSchedulingValue refuses a witness the registry does not carry:
// the suite READS declarations, it never guesses one (a difference not
// in the registry is a defect — contract §1.3, governance rule 7).
func validateSchedulingValue(v string) error {
	for _, k := range knownScheduling() {
		if v == k {
			return nil
		}
	}
	return fmt.Errorf("flag %s: witness %q is not in the registry (known: %s) — the suite refuses to guess a witness; declare the harness's disposition in the §1.3 registry", compactionSchedulingFlag, v, strings.Join(knownScheduling(), ", "))
}

// harnessHandle is ONE registered harness's suite binding: the registry
// id, its declared compaction.scheduling witness (§1.3), and the
// real-LLM driver factory (the pod's seam-arm construction).
//
// NOTE on the declaration's home: the contract's DECLARATION field in
// pkg/agent's HarnessSpec lands with the suite-lane wiring
// (tsk-ivory-musket-generates); until it does, this table IS the
// suite's read of the §1.3 registry's compaction.scheduling rows,
// cited verbatim. When the field lands, the table derives from it —
// TestHandle_DeclaredWitnessesMatchTheRegistry pins the coverage.
//
// This file is deliberately implementation-import-free: the
// agent-implementation packages stay behind the adapter seam (Epic 65
// US-65.6), and the boundary rule protects production code shape —
// the suite's vocabulary, validation, and skip decisions are
// production-shaped, while the concrete driver constructions are
// test-only (real_test.go — the real legs are test runs).
type harnessHandle struct {
	ID         agent.AgentType
	Scheduling string
	NewDriver  func(ctx context.Context, env realLegEnv) (sessionDriver, error)
}

func (h harnessHandle) validate() error {
	if !agent.IsKnownHarness(h.ID) {
		return fmt.Errorf("harness handle %q is not in the ONE registry (known: %s) — the suite drives REGISTERED harnesses only (contract §0.3)", h.ID, strings.Join(agent.HarnessTypeNames(), ", "))
	}
	if err := validateSchedulingValue(h.Scheduling); err != nil {
		return fmt.Errorf("harness %s: %w", h.ID, err)
	}
	return nil
}

// ---------------------------------------------------------------------------
// the real-LLM lane's loud-skip decision
// ---------------------------------------------------------------------------

// The real-LLM lane's env knobs (declared once; the skip NAMES them —
// never a silent guess).
const (
	envSeamURL      = "HARNESS_COMPACTION_SEAM_URL"
	envSeamPassword = "HARNESS_COMPACTION_SEAM_PASSWORD"
)

// realLegEnv is the resolved pod environment a real leg drives.
type realLegEnv struct {
	SeamURL      string
	SeamPassword string
	// SeamPort is the harness port the TYPED ADAPTER arm dials (the
	// Watch/GetHistory arm — adapter.go's constantPodIP + WithAdapterPort
	// construction). Pod mode rides agentd.AgentPort (the pod's own
	// harness port); the LOCAL-SPAWN mode names the spawned child's
	// claimed port — a split topology (the seam on one server, the
	// adapter on another) is the false-evidence shape the 2026-12-18
	// local run hit: the watch walked the POD while the compaction ran
	// on the spawn.
	SeamPort int
}

// legSkip is the loud typed skip: it NAMES what is missing.
type legSkip struct{ Reason string }

func (s *legSkip) Error() string { return s.Reason }

// realLegSkip decides whether the real-LLM leg may run ON THIS POD:
// the pod's harness (the pod seam serves ONE harness per pod — the
// #2175 wrong-arm class), the LLM credentials (the local/test.sh
// credential pattern, fallback names included), and the pod seam
// endpoint. nil = run.
func realLegSkip(h harnessHandle, getenv func(string) string) *legSkip {
	raw := getenv(agentd.EnvAgentdHarness)
	pod := raw
	if pod == "" {
		pod = string(agent.AgentTypeOpenCode) // the mixed-fleet encoding
	}
	if pod != string(h.ID) {
		return &legSkip{Reason: fmt.Sprintf("harness mismatch: this pod's harness is %q (%s=%q, absent = opencode) but this leg drives %q — the pod seam serves ONE harness per pod (the #2175 wrong-arm class); run the %s leg on a %s pod",
			pod, agentd.EnvAgentdHarness, raw, h.ID, h.ID, h.ID)}
	}
	var missing []string
	if llmValue(getenv, "LLM_BASE_URL", "OPENAI_API_BASE") == "" {
		missing = append(missing, "LLM_BASE_URL (fallback OPENAI_API_BASE)")
	}
	if llmValue(getenv, "LLM_API_KEY", "OPENAI_API_KEY") == "" {
		missing = append(missing, "LLM_API_KEY (fallback OPENAI_API_KEY)")
	}
	if llmValue(getenv, "LLM_MODEL", "OPENAI_DEFAULT_MODEL") == "" {
		missing = append(missing, "LLM_MODEL (fallback OPENAI_DEFAULT_MODEL)")
	}
	if len(missing) > 0 {
		return &legSkip{Reason: fmt.Sprintf("missing real-LLM credential(s): %s — the tier-2/3 leg turns a REAL LLM through a REAL harness session (the local/test.sh credential pattern); a SKIP is never a pass (§5 rule 5)", strings.Join(missing, "; "))}
	}
	if _, err := resolveSeamEndpoint(getenv); err != nil {
		return &legSkip{Reason: fmt.Sprintf("the pod seam endpoint is unusable: %v — set %s, or run on the pod where the agent password file %s exists", err, envSeamPassword, agentd.PasswordPath)}
	}
	return nil
}

func llmValue(getenv func(string) string, primary, fallback string) string {
	if v := getenv(primary); v != "" {
		return v
	}
	return getenv(fallback)
}

// resolveSeamEndpoint resolves the pod seam endpoint: the explicit knob,
// else the pod's own harness port (agentd.AgentPort — this suite runs
// ON the pod; the tier-2/3 lane is the credentialed pod) with the agent
// password file the agentd boot itself reads (pkg/agentd.PasswordPath).
func resolveSeamEndpoint(getenv func(string) string) (realLegEnv, error) {
	url := getenv(envSeamURL)
	if url == "" {
		url = fmt.Sprintf("http://localhost:%d", agentd.AgentPort)
	}
	pw := getenv(envSeamPassword)
	if pw == "" {
		b, err := os.ReadFile(agentd.PasswordPath)
		if err != nil {
			return realLegEnv{}, fmt.Errorf("no %s and the agent password file is unreadable: %w", envSeamPassword, err)
		}
		pw = strings.TrimSpace(string(b))
	}
	if pw == "" {
		return realLegEnv{}, fmt.Errorf("%s is empty and the agent password file is empty", envSeamPassword)
	}
	port := agentd.AgentPort
	if u, err := neturl.Parse(url); err == nil && u.Port() != "" {
		if p, perr := strconv.Atoi(u.Port()); perr == nil && p > 0 {
			port = p
		}
	}
	return realLegEnv{SeamURL: url, SeamPassword: pw, SeamPort: port}, nil
}

// realLegEnvFrom resolves the endpoint AFTER realLegSkip returned nil
// (the resolution cannot fail then); the entry fails loudly otherwise.
func realLegEnvFrom(getenv func(string) string) (realLegEnv, error) {
	return resolveSeamEndpoint(getenv)
}

// realLegEntryRefusal is the real leg's typed-refusal entry decision:
// it returns the run's reds and whether the entry may SKIP. A refusal
// run still carries the non-completion reds — the suite gates only the
// completion-family arms behind rep.Refusal (events/coherence/fire/
// history reds land THROUGH a refusal), so the skip is withheld while
// any red stands: a Skipf issued before the red loop would green-skip
// the leg with the red hidden (the 2026-12-20 review round 1), and the
// skip message's "the other arms held" claim is then enforced by the
// empty red set — never asserted in a string.
func realLegEntryRefusal(rep *runReport) (reds []finding, refusalSkip bool) {
	reds = rep.Red()
	return reds, rep.Refusal != "" && len(reds) == 0
}
