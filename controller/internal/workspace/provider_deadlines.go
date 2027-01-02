// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package workspace

// provider_deadlines.go: #2585, the controller half of the provider
// deadlines. The chart's controller.providerDeadlines values become
// --provider-*-timeout-seconds flags; the reconciler injects each SET
// bound into every workspace pod's agentd process (both containers, the
// boardPresenceEnv convention), and agentd renders them into every
// opencode provider block (cmd/workspace-agentd/provider_deadlines.go,
// pkg/agent/opencode/providerdeadlines.go). An unset bound injects
// nothing (agentd's shipped default applies), so default pod specs are
// unchanged.

import (
	"strconv"

	corev1 "k8s.io/api/core/v1"
)

// The agentd env names (mirrored in cmd/workspace-agentd).
const (
	EnvProviderFirstTokenTimeout = "LLMSAFESPACES_PROVIDER_FIRST_TOKEN_TIMEOUT_SECONDS"
	EnvProviderStallTimeout      = "LLMSAFESPACES_PROVIDER_STALL_TIMEOUT_SECONDS"
	EnvProviderRequestTimeout    = "LLMSAFESPACES_PROVIDER_REQUEST_TIMEOUT_SECONDS"
)

// MaxProviderDeadlineSeconds is the largest bound agentd accepts
// (mirrors opencode.MaxProviderDeadlineSeconds: the 32-bit JS timer
// ceiling in whole seconds; the controller may not import the harness
// package, so both sides pin the literal). agentd treats a larger value
// as malformed and uses its default; the controller refuses to start.
const MaxProviderDeadlineSeconds int64 = 2147483

// ProviderDeadlineConfig carries the operator's bounds in seconds. nil
// (the zero value) means unset: nothing injected, agentd's default
// applies; 0 disables the bound.
type ProviderDeadlineConfig struct {
	FirstTokenSeconds *int
	StallSeconds      *int
	RequestSeconds    *int
}

// ProviderDeadlineSeconds maps a flag value onto the config: negative is
// unset (nil).
func ProviderDeadlineSeconds(v int) *int {
	if v < 0 {
		return nil
	}
	return &v
}

// providerDeadlineEnv renders the set bounds; nil when none is set.
func (r *WorkspaceReconciler) providerDeadlineEnv() []corev1.EnvVar {
	var env []corev1.EnvVar
	for _, b := range []struct {
		name string
		v    *int
	}{
		{EnvProviderFirstTokenTimeout, r.ProviderDeadlines.FirstTokenSeconds},
		{EnvProviderStallTimeout, r.ProviderDeadlines.StallSeconds},
		{EnvProviderRequestTimeout, r.ProviderDeadlines.RequestSeconds},
	} {
		if b.v == nil {
			continue
		}
		env = append(env, corev1.EnvVar{Name: b.name, Value: strconv.Itoa(*b.v)})
	}
	return env
}
