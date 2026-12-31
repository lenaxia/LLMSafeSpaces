// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"sync"
	"time"

	"github.com/lenaxia/llmsafespaces/pkg/agent"
	"github.com/lenaxia/llmsafespaces/pkg/agent/pi"
)

// credentialGateProbe is the reusable "did the credential gate run
// before the fire" recorder for both resume paths (opencode's
// resumeWithID/resumeWithIDCtx and pi's resume). Built because this
// is a RECURRING failure class, not a one-off: any future call site
// that fires a live LLM-bound action from a long-running background
// loop (a new auto-resume variant, a new harness, a new scheduled
// prompt) needs the SAME two things proven -- (1) the credential
// check actually ran, and (2) it ran BEFORE the downstream fire, not
// after or not at all.
//
// Usage: construct one probe, give its resolver to the supervisor
// under test (turnResumeSupervisor.credResolver /
// piTurnResumeSupervisor.credResolver), give its "fire sink" to
// whatever records the downstream action (fakeResumePrompter for
// opencode, credentialGateProbePiTransport for pi), then assert via
// GateRanBeforeFire() after triggering the real call path. A probe
// whose gate never ran reports GateRanBeforeFire() == false (zero
// gate calls recorded), making "the gate silently stopped being
// called" a direct, readable assertion failure rather than a timing
// coincidence to debug.
type credentialGateProbe struct {
	mu         sync.Mutex
	gateCallAt []time.Time
	fireCallAt []time.Time
	resolver   *fakeCredentialResolver
}

// newCredentialGateProbe builds a probe whose resolver succeeds
// immediately (the common case: credentials are ready, the gate
// should add no delay). Use failingCredentialGateProbe for the
// not-ready case.
func newCredentialGateProbe() *credentialGateProbe {
	p := &credentialGateProbe{}
	p.resolver = &fakeCredentialResolver{failUntil: 0}
	return p
}

// failingCredentialGateProbe builds a probe whose resolver never
// succeeds within a test's bounded window, for asserting the
// fire-anyway-after-grace contract end-to-end through a real call
// path (not just the isolated awaitRuntimeCredentialReadiness unit
// tests).
func failingCredentialGateProbe() *credentialGateProbe {
	p := &credentialGateProbe{}
	p.resolver = &fakeCredentialResolver{failUntil: 1_000_000}
	return p
}

// Resolver is the awsCredentialsResolver to inject into the
// supervisor under test. Wrapping fakeCredentialResolver.ResolveOnce
// lets the probe timestamp each real gate invocation without
// duplicating fakeCredentialResolver's scripted fail-then-succeed
// logic.
func (p *credentialGateProbe) Resolver() awsCredentialsResolver {
	return credentialGateProbeResolver{probe: p}
}

type credentialGateProbeResolver struct {
	probe *credentialGateProbe
}

func (r credentialGateProbeResolver) ResolveOnce(ctx context.Context) error {
	r.probe.mu.Lock()
	r.probe.gateCallAt = append(r.probe.gateCallAt, time.Now())
	r.probe.mu.Unlock()
	return r.probe.resolver.ResolveOnce(ctx)
}

// RecordFire marks one downstream "fire" (the prompt actually sent).
// Call this from the fake prompter/transport's own method.
func (p *credentialGateProbe) RecordFire() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.fireCallAt = append(p.fireCallAt, time.Now())
}

// GateCallCount reports how many times the credential gate's
// resolver was actually invoked.
func (p *credentialGateProbe) GateCallCount() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.gateCallAt)
}

// FireCount reports how many times the downstream fire happened.
func (p *credentialGateProbe) FireCount() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.fireCallAt)
}

// GateRanBeforeFire reports whether AT LEAST ONE gate check was
// recorded, AND the first one happened no later than the first fire
// -- the real property this harness exists to prove: "the gate ran,
// and it ran before the thing it's supposed to guard", not just "the
// gate function exists somewhere in the call graph". Returns false
// (with no panic) if either list is empty, since a probe with zero
// fires recorded has nothing to be "before".
func (p *credentialGateProbe) GateRanBeforeFire() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.gateCallAt) == 0 || len(p.fireCallAt) == 0 {
		return false
	}
	return !p.gateCallAt[0].After(p.fireCallAt[0])
}

// credentialGateProbePiTransport is a minimal pi.Transport (the same
// shape as send_message_file_test.go's parityPiTransport, which this
// intentionally mirrors rather than diverges from -- one fake
// Transport shape for the whole package, not two) that records every
// SendAsync-triggered Call into the probe as a fire. Reusable for any
// future pi.Adapter-based test that needs "did the real send path
// fire" without the full bridge/HTTP/poller integration stack
// turn_resume_pi_2222_test.go's heavier fixture builds.
type credentialGateProbePiTransport struct {
	probe *credentialGateProbe
	mu    sync.Mutex
	cmds  []map[string]any
}

func (t *credentialGateProbePiTransport) Session(_ context.Context, _, _, _ string) (pi.SessionClient, error) {
	return t, nil
}
func (t *credentialGateProbePiTransport) CreateSession(_ context.Context, _, _, _ string) (pi.SessionClient, error) {
	return t, nil
}
func (t *credentialGateProbePiTransport) Control(_ context.Context, _, _ string) (pi.SessionClient, error) {
	return t, nil
}
func (t *credentialGateProbePiTransport) ListSessionFiles(_ context.Context, _, _ string) ([]pi.SessionFileMeta, error) {
	return nil, nil
}
func (t *credentialGateProbePiTransport) OpenSessionFile(_ context.Context, _, _, _ string) (io.ReadCloser, error) {
	return nil, agent.ErrSessionNotFound
}
func (t *credentialGateProbePiTransport) RemoveSessionFile(_ context.Context, _, _, _ string) error {
	return nil
}
func (t *credentialGateProbePiTransport) Release(_ context.Context, _, _, _ string) error {
	return nil
}

func (t *credentialGateProbePiTransport) Call(_ context.Context, cmd map[string]any) (json.RawMessage, error) {
	t.mu.Lock()
	t.cmds = append(t.cmds, cmd)
	t.mu.Unlock()
	t.probe.RecordFire()
	ctype, _ := cmd["type"].(string)
	return json.RawMessage(fmt.Sprintf(`{"type":"response","command":%q,"success":true,"data":{}}`, ctype)), nil
}

func (t *credentialGateProbePiTransport) Events(ctx context.Context) (<-chan pi.EventRecord, error) {
	ch := make(chan pi.EventRecord)
	go func() { <-ctx.Done() }()
	return ch, nil
}

// EventsNoAttach mirrors Events (the probe transport spawns nothing —
// the monitoring surface of the SessionClient contract).
func (t *credentialGateProbePiTransport) EventsNoAttach(ctx context.Context) (<-chan pi.EventRecord, error) {
	return t.Events(ctx)
}

// credentialGateProbePrompter is the opencode-side half of the same
// reusable harness: a turnResumePrompter that records every
// ResumeTurn call into the probe as a fire. The pi twin of
// credentialGateProbePiTransport above -- one shared probe type,
// one fire-recording fake per harness, so a test asserting "the gate
// ran before the fire" looks identical regardless of which resume
// path it is proving.
type credentialGateProbePrompter struct {
	probe *credentialGateProbe
	mu    sync.Mutex
	calls []string // session IDs, in order
}

func (p *credentialGateProbePrompter) ResumeTurn(_ context.Context, sessionID, _, _ string) error {
	p.mu.Lock()
	p.calls = append(p.calls, sessionID)
	p.mu.Unlock()
	p.probe.RecordFire()
	return nil
}
