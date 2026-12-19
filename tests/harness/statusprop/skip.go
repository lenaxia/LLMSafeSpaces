// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package statusprop

import (
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/lenaxia/llmsafespaces/pkg/agent"
)

// skip.go — the loud-skip machinery (governance rule 5: "a SKIP is
// never a pass" — the local/test.sh credential pattern with the
// loud-skip flag governs cred-less lanes everywhere, and the SAME rule
// governs flag-off arms: a skipped arm NAMES its flag and cites the
// documented absence).
//
// Every skip this suite emits is a typed SkipReason carrying WHAT is
// missing (the exact env names / the flag), the arm it gates, and the
// documented-absence citation. The rendering is multi-line and loud —
// a green run with skips reads its skips as first-class output. A
// SkipReason that names nothing is a DEFECT (the skip-shape pins
// assert the shapes).

// SkipKind classifies why an arm is skipped.
type SkipKind string

const (
	// SkipKindCredential — the LLM_* credential gate (the local/test.sh
	// pattern) is not satisfied: the real-LLM arm cannot run honestly.
	SkipKindCredential SkipKind = "credential"
	// SkipKindFlagOff — the harness's §1.3 registry row turns the arm
	// OFF: skipped AND documented absent, naming the flag.
	SkipKindFlagOff SkipKind = "flag-off"
	// SkipKindEndpoint — the tier-2 lane's harness endpoint wiring is
	// absent (the suite cannot reach a real harness to drive).
	SkipKindEndpoint SkipKind = "endpoint"
	// SkipKindTierGate — the leg belongs to a tier the current run is
	// not (e.g. a real-LLM leg under `go test -short`'s per-PR lane).
	SkipKindTierGate SkipKind = "tier-gate"
	// SkipKindLever — the lane's edge lever (restart/upgrade command)
	// is not wired; the suite asserts, the lane kills.
	SkipKindLever SkipKind = "lever"
)

// SkipReason is one typed loud skip.
type SkipReason struct {
	// Kind classifies the skip.
	Kind SkipKind
	// Missing names EXACTLY what is absent (env names, credentials) —
	// empty only for flag-off skips (which name Flag instead).
	Missing []string
	// Flag is the capability flag a flag-off skip names (§1.3).
	Flag string
	// Witness is the flag's declared value for THIS harness (the honest
	// shape the citation documents).
	Witness string
	// Citation is the documented absence/shape citation (governance
	// rule 5 / rule 7: never silently untested, never a fake arm).
	Citation string
	// Arm names the skipped arm (the report's leg line).
	Arm string
}

// validate reports whether the reason names what it must — a skip
// that names nothing is a defect (the skip-shape pins).
func (r SkipReason) validate() error {
	if r.Kind == "" {
		return fmt.Errorf("skip reason carries NO kind — an unnamed skip is a defect (governance rule 5: a SKIP is never a pass)")
	}
	if r.Arm == "" {
		return fmt.Errorf("skip reason carries NO arm name — the report must say WHAT was skipped")
	}
	switch r.Kind {
	case SkipKindCredential, SkipKindEndpoint, SkipKindLever, SkipKindTierGate:
		if len(r.Missing) == 0 {
			return fmt.Errorf("%s skip for arm %q names NOTHING — a skip must name the missing gate (governance rule 5)", r.Kind, r.Arm)
		}
	case SkipKindFlagOff:
		if r.Flag == "" || r.Citation == "" {
			return fmt.Errorf("flag-off skip for arm %q must NAME the flag and CITE the documented absence (governance rule 5)", r.Arm)
		}
	}
	return nil
}

// Message renders the LOUD skip text (multi-line; the shape the
// skip-shape pins assert).
func (r SkipReason) Message() string {
	var sb strings.Builder
	switch r.Kind {
	case SkipKindFlagOff:
		fmt.Fprintf(&sb, "SKIP[%s] arm %q — flag %s=%s is OFF for this harness\n", r.Kind, r.Arm, r.Flag, r.Witness)
		fmt.Fprintf(&sb, "  documented absence: %s\n", r.Citation)
	default:
		fmt.Fprintf(&sb, "SKIP[%s] arm %q — missing gate: %s\n", r.Kind, r.Arm, strings.Join(r.Missing, ", "))
		if r.Citation != "" {
			fmt.Fprintf(&sb, "  %s\n", r.Citation)
		}
	}
	fmt.Fprintf(&sb, "  a SKIP is never a pass (governance rule 5) — the arm is untested here, loudly")
	return sb.String()
}

// skipLoud emits the typed skip through t.Skip (the ONLY skip path the
// suite admits).
func skipLoud(t *testing.T, reason SkipReason) {
	t.Helper()
	if err := reason.validate(); err != nil {
		t.Fatalf("malformed skip reason (a bad skip is worse than a skip): %v\nreason: %+v", err, reason)
	}
	t.Logf("%s", reason.Message())
	t.Skip()
}

// CredentialEnvNames is the local/test.sh credential pattern the
// real-LLM arms gate on (primary names first; the OPENAI_* fallbacks
// test.sh itself honors are the alternates).
var CredentialEnvNames = []string{"LLM_BASE_URL", "LLM_API_KEY", "LLM_MODEL"}

// credentialGate checks the local/test.sh credential pattern (with the
// script's OPENAI_* fallbacks) and returns the skip reason naming
// EXACTLY the missing variables — nil when the real-LLM arms are
// armed.
func credentialGate(arm string) *SkipReason {
	missing := make([]string, 0, 3)
	for i, primary := range CredentialEnvNames {
		if envSet(primary) {
			continue
		}
		if envSet(credentialFallbacks[i]) {
			continue
		}
		missing = append(missing, primary)
	}
	if len(missing) == 0 {
		return nil
	}
	return &SkipReason{
		Kind:     SkipKindCredential,
		Missing:  missing,
		Arm:      arm,
		Citation: "the local/test.sh credential pattern (LLM_BASE_URL/LLM_API_KEY/LLM_MODEL) arms every real-LLM lane; absent credentials produce a loud typed skip — never a silent green",
	}
}

// credentialFallbacks mirrors local/test.sh's fallback resolution
// (LLM_BASE_URL ← OPENAI_API_BASE, LLM_API_KEY ← OPENAI_API_KEY,
// LLM_MODEL ← OPENAI_DEFAULT_MODEL).
var credentialFallbacks = [3]string{"OPENAI_API_BASE", "OPENAI_API_KEY", "OPENAI_DEFAULT_MODEL"}

// Real-arm env names (the tier-2 lane's wiring).
const (
	// EnvHarness names the real arm's harness handle (registry-validated).
	EnvHarness = "STATUSPROP_HARNESS"
	// EnvHarnessEndpoint is the harness bridge endpoint host[:port].
	EnvHarnessEndpoint = "STATUSPROP_HARNESS_ENDPOINT"
	// EnvHarnessPassword is the endpoint's Basic password (optional).
	EnvHarnessPassword = "STATUSPROP_HARNESS_PASSWORD"
	// EnvHarnessRestartCmd is the lane's mid-turn kill lever.
	EnvHarnessRestartCmd = "STATUSPROP_HARNESS_RESTART_CMD"
	// EnvHarnessUpgradeCmd is the lane's upgrade/reload lever.
	EnvHarnessUpgradeCmd = "STATUSPROP_HARNESS_UPGRADE_CMD"
)

// endpointGate checks the tier-2 endpoint wiring and returns the skip
// reason naming the missing variables — nil when the real arms can
// reach a harness.
func endpointGate(arm string) *SkipReason {
	missing := make([]string, 0, 2)
	if !envSet(EnvHarness) {
		missing = append(missing, EnvHarness)
	}
	if !envSet(EnvHarnessEndpoint) {
		missing = append(missing, EnvHarnessEndpoint)
	}
	if len(missing) == 0 {
		return nil
	}
	return &SkipReason{
		Kind:    SkipKindEndpoint,
		Missing: missing,
		Arm:     arm,
		Citation: fmt.Sprintf("%s names the registry-validated harness handle, %s the harness bridge endpoint (host[:port]) — the tier-2 lane's pod wiring; an unknown %s value fails LOUD (#2222 gap 1), never defaults",
			EnvHarness, EnvHarnessEndpoint, EnvHarness),
	}
}

// flagOffSkip builds the typed flag-off skip for one arm (naming the
// flag and citing the documented absence — the §1.3 OFF semantics).
func flagOffSkip(arm, flag, witness, citation string) SkipReason {
	return SkipReason{
		Kind:     SkipKindFlagOff,
		Flag:     flag,
		Witness:  witness,
		Citation: citation,
		Arm:      arm,
	}
}

func envSet(name string) bool {
	return strings.TrimSpace(os.Getenv(name)) != ""
}

// SkipError is the typed skip a HANDLE returns for an arm its
// composition cannot observe honestly (never a fake arm, never a
// silent no-op — the cell converts it to the loud skip).
type SkipError struct {
	Reason SkipReason
}

// Error renders the skip's loud message.
func (e *SkipError) Error() string { return e.Reason.Message() }

// SkipShapeReport is the skip-shape pins' fixture: one reason + what
// its message MUST name (the pins assert the shapes so a regression
// that renders a skip mute reddens here, not in a nightly).
type SkipShapeReport struct {
	Name    string
	Reason  SkipReason
	MustSay []string
}

// skipShapeFixtures enumerates every skip shape the suite can emit
// (the pins drive each through SkipReason.Message).
func skipShapeFixtures() []SkipShapeReport {
	return []SkipShapeReport{
		{
			Name:   "credential-absent",
			Reason: *credentialGate("real-llm/spawn-busy"),
			MustSay: []string{
				"SKIP[credential]",
				"LLM_BASE_URL",
				"LLM_API_KEY",
				"LLM_MODEL",
				"a SKIP is never a pass",
				"governance rule 5",
			},
		},
		{
			Name: "flag-off",
			Reason: flagOffSkip("restore/drain-observed", FlagFleetRelease, "no_runtime_footprint",
				string(agent.AgentTypeOpenCode)+"'s declared witness: "+flagRegistry[agent.AgentTypeOpenCode].FleetRelease.Citation),
			MustSay: []string{
				"SKIP[flag-off]",
				FlagFleetRelease,
				"no_runtime_footprint",
				"documented absence",
			},
		},
		{
			Name:   "endpoint-absent",
			Reason: *endpointGate("real-llm/restart-edge"),
			MustSay: []string{
				"SKIP[endpoint]",
				EnvHarness,
				EnvHarnessEndpoint,
			},
		},
		{
			Name:   "tier-gate",
			Reason: SkipReason{Kind: SkipKindTierGate, Missing: []string{"-short (the per-PR CI lane)"}, Arm: "real-llm/full-matrix", Citation: "tier-2/3 arms run the nightly/release lanes"},
			MustSay: []string{
				"SKIP[tier-gate]",
				"-short",
				"a SKIP is never a pass",
			},
		},
		{
			Name:   "lever-absent",
			Reason: SkipReason{Kind: SkipKindLever, Missing: []string{EnvHarnessRestartCmd}, Arm: "restart/mid-turn-kill", Citation: "the suite asserts the recovery; the lane's lever kills the process"},
			MustSay: []string{
				"SKIP[lever]",
				EnvHarnessRestartCmd,
			},
		},
	}
}
