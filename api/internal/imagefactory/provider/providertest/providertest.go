// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

// Package providertest is the shared conformance suite every
// ImageFactoryProvider must pass (design §3.9). A provider package adds
// <name>_conformance_test.go calling Run with a Harness wired to a fake
// backend.
//
// Each case is named after the TLA+ trace it replays
// (spec/tla/ImageBuildLifecycle.tla; the mapping table is in
// spec/tla/README.md, "§3.9 conformance case → model trace"). Cases that
// need the core drive an in-memory reference core (core.go) that
// implements the model's core actions with their guards: guarded
// observe/verify/terminal transitions, the multi-arch verify gate, the
// deadline, and dispatch-before-commit. The multi-arch cases are never
// skipped by capability.
package providertest

import (
	"net/http"
	"testing"
	"time"

	"github.com/lenaxia/llmsafespaces/api/internal/imagefactory/provider"
)

// RegistryState scripts what the backend's registry answers.
type RegistryState int

// Registry states.
const (
	RegistryOK              RegistryState = iota // serve what was pushed
	RegistryNotFound                             // confirm every tag absent
	RegistryUnavailable5xx                       // server error / network
	RegistryUnavailableAuth                      // read credential rejected
)

// FakeBackend is the scripted world behind a provider: its build backend
// and its registry. Builds are addressed by BuildID (every provider hands
// the BuildID to its backend; a BuildRef may be empty).
//
// Push providers: a scripted completion (Complete, Fail, PushOnly, …)
// makes a callback available through Callback until DropCompletion.
// Poll providers: the scripted state is what Status observes, and
// DropCompletion only loses the push-side event.
type FakeBackend interface {
	// Complete runs the dispatched build to success. What lands in the
	// registry is exactly what the provider's build produces, and the
	// backend reports digest as the index digest.
	Complete(buildID, digest string)
	// CompleteWithAttestations is Complete plus two unknown/unknown
	// attestation entries in the index.
	CompleteWithAttestations(buildID, digest string)
	// PushOnly reports success but the tag's index holds ONLY platforms.
	// With no platforms, nothing is pushed at all.
	PushOnly(buildID, digest string, platforms ...string)
	// PushSingleManifest reports success but the tag is a plain
	// single-platform manifest, not an index.
	PushSingleManifest(buildID, digest string)
	// PushMissingChild reports success; the index lists every required
	// platform but the child manifest of platform does not exist.
	PushMissingChild(buildID, digest, platform string)
	// Fail ends the build failed with the given class and full log.
	Fail(buildID string, class provider.FailureClass, log string)
	// Hang keeps the build running forever.
	Hang(buildID string)
	// DropCompletion loses the completion event (push lost / event lost).
	DropCompletion(buildID string)
	// StartCount is how many backend builds were started for buildID.
	StartCount(buildID string) int
	// Stops lists the BuildIDs of every backend stop request, in order.
	Stops() []string
	// SetRegistry scripts the registry's answers from now on.
	SetRegistry(state RegistryState)
	// SetDispatchError makes every Dispatch fail as the backend's
	// throttle (provider.ErrTransient), quota (ErrQuotaExceeded) or
	// auth (ErrUnauthorized) error until called with nil.
	SetDispatchError(kind error)
	// Callback is the completion request the backend would send for
	// buildID, authenticated with token. nil when no completion has been
	// scripted or it was dropped. Push providers only.
	Callback(buildID, token string) *http.Request
}

// Harness wires a provider under test to the suite.
type Harness struct {
	// NewBackend builds a fresh scripted world for one case.
	NewBackend func(t *testing.T) FakeBackend
	// New builds a provider instance bound to b, using now as its clock.
	// It is called again on a simulated API restart with the same b, and
	// must build the provider with the same secret values as Env.
	New func(t *testing.T, b FakeBackend, now func() time.Time) provider.ImageFactoryProvider

	// Meta and Factory are what the provider registers.
	Meta    provider.Meta
	Factory provider.Factory
	// Config is a valid imageFactory.providers.<name> subtree for Factory.
	Config map[string]any
	// RequiredConfig lists Config keys whose absence Factory must reject.
	RequiredConfig []string
	// Env holds a value for every Meta.SecretEnv name. Every non-empty
	// value is a secret that must never appear in an error string.
	Env map[string]string
}

type suiteCase struct {
	name string
	run  func(t *testing.T, h Harness)
}

// cases is the §3.9 matrix. Names follow spec/tla/README.md.
var cases = []suiteCase{
	{"TestTrace_HappyPath", caseHappyPath},
	{"TestTrace_BackendFails", caseBackendFails},
	{"TestTrace_HangThenDeadline", caseHangThenDeadline},
	{"TestTrace_PushNoDeadlineStaysOpen", casePushNoDeadlineStaysOpen},
	{"TestTrace_CancelWhileRunning", caseCancelWhileRunning},
	{"TestTrace_DuplicateDispatch", caseDuplicateDispatch},
	{"TestTrace_LostCompletion", caseLostCompletion},
	{"TestTrace_RegistryDownDuringVerify", caseRegistryDownDuringVerify},
	{"TestTrace_OneArchSuccessRejected", caseOneArchSuccessRejected},
	{"TestMultiArch_Attestations", caseMultiArchAttestations},
	{"TestMultiArch_Capability", caseMultiArchCapability},
	{"TestTrace_CancelThenLateSuccess", caseCancelThenLateSuccess},
	{"TestTrace_RestartMidBuild", caseRestartMidBuild},
	{"TestTrace_CrashBetweenDispatchAndCommit", caseCrashBetweenDispatchAndCommit},
	{"TestTrace_DispatchErrorAbandons", caseDispatchErrorAbandons},
	{"TestTrace_ReplayAfterTerminal", caseReplayAfterTerminal},
	{"TestCapabilities_UnsupportedPaths", caseUnsupportedPaths},
	{"TestConfig", caseConfig},
	{"TestIsolation", caseIsolation},
}

// CaseNames lists the suite's case names, in run order.
func CaseNames() []string {
	out := make([]string, len(cases))
	for i, c := range cases {
		out[i] = c.name
	}
	return out
}

// Run runs the full conformance matrix against h. Cases that do not apply
// to the provider's declared capabilities skip with the reason; the
// multi-arch cases never skip.
func Run(t *testing.T, h Harness) {
	t.Helper()
	if h.NewBackend == nil || h.New == nil || h.Factory == nil || h.Meta.Name == "" {
		t.Fatal("providertest: Harness needs NewBackend, New, Factory and Meta.Name")
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) { c.run(t, h) })
	}
}
