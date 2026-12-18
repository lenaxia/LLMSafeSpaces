// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package ssereconnect

// credentials.go — the credential gate (governance rule 5: a SKIP is
// never a pass). The real-LLM legs resolve the local/test.sh credential
// pattern (LLM_BASE_URL / LLM_API_KEY / LLM_MODEL, with the script's
// OPENAI_* fallbacks); absent credentials produce a LOUD, TYPED skip
// that names EVERY missing credential — never a silent green, never a
// partial name.

import (
	"fmt"
	"os"
	"strings"
	"testing"
)

// Credentials is the local/test.sh credential triple (the pattern the
// tier-2/3 lanes and the pod's workspace config are keyed on).
type Credentials struct {
	BaseURL string
	APIKey  string
	Model   string
}

// CredentialsFromEnv resolves the credential triple exactly as
// local/test.sh does (the LLM_* names, the OPENAI_* fallbacks — the
// Model leg's fallback is OPENAI_DEFAULT_MODEL, the same fallback the
// sibling suites honor).
func CredentialsFromEnv() Credentials {
	baseURL := firstNonEmpty(os.Getenv("LLM_BASE_URL"), os.Getenv("OPENAI_API_BASE"))
	apiKey := firstNonEmpty(os.Getenv("LLM_API_KEY"), os.Getenv("OPENAI_API_KEY"))
	return Credentials{
		BaseURL: baseURL,
		APIKey:  apiKey,
		Model:   firstNonEmpty(os.Getenv("LLM_MODEL"), os.Getenv("OPENAI_DEFAULT_MODEL")),
	}
}

// Missing returns the missing credential NAMES in the pattern's order —
// the skip's payload: every absent name appears, so the operator sees
// the whole gap at once.
func (c Credentials) Missing() []string {
	var missing []string
	if c.BaseURL == "" {
		missing = append(missing, "LLM_BASE_URL")
	}
	if c.APIKey == "" {
		missing = append(missing, "LLM_API_KEY")
	}
	if c.Model == "" {
		missing = append(missing, "LLM_MODEL")
	}
	return missing
}

// SkipReason renders the loud typed skip for a leg that needs the real
// provider: it names the leg, the pattern, EVERY missing credential,
// and the rule the skip obeys (a SKIP is never a pass; the credentialed
// nightly lane runs the leg for real).
func (c Credentials) SkipReason(leg string) string {
	if missing := c.Missing(); len(missing) > 0 {
		return fmt.Sprintf(
			"SKIP (typed, loud): the %s leg needs the local/test.sh credential pattern — "+
				"missing: %s — absent credentials skip, never pass silently (governance rule 5); "+
				"the credentialed tier-2 nightly / tier-3 gate lane runs this leg for real",
			leg, strings.Join(missing, ", "))
	}
	return ""
}

// requireRealLLM resolves the credential triple and skips the test
// loudly when any member is absent. The returned triple is complete.
func requireRealLLM(t *testing.T, leg string) Credentials {
	t.Helper()
	creds := CredentialsFromEnv()
	if reason := creds.SkipReason(leg); reason != "" {
		t.Skip(reason)
	}
	return creds
}

// firstNonEmpty returns the first non-empty value.
func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}

// harnessEndpoint resolves the pod-local harness surface the real-LLM
// adapter legs drive: the HARNESS_BASE_URL contract port (agentd.
// AgentPort = 4096 is the HARNESS port both harnesses serve the
// workspace on) and the OPENCODE_SERVER_PASSWORD delivery (the same
// password the controller wires for BOTH harnesses — pi_bridge.go's
// readBridgePasswordEnv precedent). A leg that cannot reach the surface
// skips loudly naming the knob — an unreachable harness is a skip, never
// a fabricated pass. (The LOCAL-SPAWN mode's endpoint resolution lives
// in the leg's test file — realLegEndpoint wraps this pod-mode contract.)
func harnessEndpoint(t *testing.T) (baseURL, password string) {
	t.Helper()
	baseURL = firstNonEmpty(os.Getenv("SSERECONNECT_HARNESS_BASE_URL"), "http://127.0.0.1:4096")
	password = firstNonEmpty(os.Getenv("HARNESS_PASSWORD"), os.Getenv("OPENCODE_SERVER_PASSWORD"))
	if password == "" {
		t.Skip("SKIP (typed, loud): the real-harness adapter leg needs the workspace password " +
			"(HARNESS_PASSWORD or OPENCODE_SERVER_PASSWORD — the controller's OPENCODE_SERVER_PASSWORD " +
			"delivery serves both harnesses) — absent password skips, never pass silently")
	}
	return baseURL, password
}

// agentdABIEndpoint resolves the pod-local agentd ABI surface the
// harness-agnostic real leg drives (:4097 behind the §D1 Basic twin).
func agentdABIEndpoint(t *testing.T) (baseURL, password string) {
	t.Helper()
	baseURL = firstNonEmpty(os.Getenv("SSERECONNECT_AGENTD_ABI_URL"), "http://127.0.0.1:4097")
	password = firstNonEmpty(os.Getenv("AGENTD_PASSWORD"), os.Getenv("HARNESS_PASSWORD"), os.Getenv("OPENCODE_SERVER_PASSWORD"))
	if password == "" {
		t.Skip("SKIP (typed, loud): the agentd-ABI real leg needs the §D1 Basic password " +
			"(AGENTD_PASSWORD / HARNESS_PASSWORD / OPENCODE_SERVER_PASSWORD) — absent password skips, never pass silently")
	}
	return baseURL, password
}
