// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package agent

import (
	"errors"
	"fmt"
	"strings"
)

// ErrHTTPStatus marks adapter errors where the agent PROCESSED the
// request and answered with a status >= 400: the outcome is definitive
// (rejected), not ambiguous. Callers driving at-least-once delivery
// (the D3 outbox) use this to distinguish "safe to retry" (rejection)
// from "outcome unknown" (transport cut / timeout mid-request — those
// need delivery verification, #987). Transport-level classification,
// not agent-specific: any HTTP-speaking adapter wraps its status
// errors with this sentinel.
var ErrHTTPStatus = errors.New("agent http status")

// HTTPStatusError is the typed form of a seam arm's HTTP verdict
// (status >= 400): the arm's route diagnostic, the numeric status, and
// a bounded body excerpt. It wraps ErrHTTPStatus (the sentinel
// contract above — "any HTTP-speaking adapter wraps its status errors
// with this sentinel") and exposes the numeric status so pod-side
// callers can render the frozen engine-contract detail phrases ("opencode
// returned 500" — the lexicon the workflow engine's retry classifier
// greps) without re-parsing error text (#2176). The text form is the
// arm's diagnostic, unchanged from the pre-typed plain error.
type HTTPStatusError struct {
	Op     string
	Status int
	Body   string
}

func (e *HTTPStatusError) Error() string {
	return fmt.Sprintf("%s: status %d: %s", e.Op, e.Status, e.Body)
}

// Unwrap keeps the definitive-rejection verdict observable: a caller
// that only needs "the harness answered and rejected" tests
// errors.Is(err, ErrHTTPStatus) without switch on this concrete type.
func (e *HTTPStatusError) Unwrap() error { return ErrHTTPStatus }

// ErrTurnUnparseable marks a completed-turn response the seam arm
// could not strictly decode (the leg-10 wire-drift class, #1308): the
// harness answered success with a body the arm's own contract cannot
// parse. Callers surface this as a deterministic OUTPUT failure
// (never a phantom success, never a transient retry class) — the
// workflow executor's script_output_invalid verdict (#2176).
var ErrTurnUnparseable = errors.New("agent turn response unparseable (wire drift)")

// ErrSessionNotFound marks the definitive not-found verdict: the agent
// PROCESSED the request and answered that the session does not exist
// (the V1 wire's 404; the V2 wire's typed session-not-found). Distinct
// from transport failure and from other 4xx/5xx verdicts — a session
// the agent says is gone is GONE (index rows referencing it are stale
// and may be reaped, #1340). Both wires classify into this sentinel so
// callers never care which surface produced the verdict; it wraps
// ErrHTTPStatus on the V1 wire (the status marker survives alongside).
// The wording is load-bearing for the V2 composite: ErrV2SessionNotFound
// wraps it as "agent V2: %w", and the resulting message must stay
// byte-identical to the pre-#1340 "agent V2: session not found".
var ErrSessionNotFound = errors.New("session not found")

// SessionNotFoundError is the DECLARED not-found verdict at a seam
// boundary (#2190): the loopback opencode arm's session-addressed
// routes (GET/POST/PATCH on /session/{id}, the platform-indexed
// archive/delete automation twins, Abort) wrap their 404s in this
// carrier instead of leaving callers to infer the verdict from error
// text — the round-2 audit's rot class (the same lesson as the
// 429-signature fix: string-matched classification breaks when error
// shapes change; inference also FALSELY classified coincidental 404s,
// e.g. a session-LIST outage is not an id-typo verdict).
//
// Error() delegates to the wrapped error so the caller-visible text
// is byte-identical to the pre-#2190 shapes (the pinned tool-error
// lexicon renders verbatim; no new information is exposed). Unwrap
// yields BOTH the definitive verdict (ErrSessionNotFound — callers
// classify with errors.Is, which walks this chain through any
// intermediate re-wrapping, so a reshaped error surface changes
// nothing) and the underlying error (HTTPStatusError on the V1 wire,
// so the status marker survives alongside, matching the sentinel's
// own design contract; Abort's plain error on the frozen lexicon
// shape). Callers construct this ONLY where a 404 IS a session-gone
// verdict — never as a blanket 404 wrapper.
type SessionNotFoundError struct{ Err error }

func (e *SessionNotFoundError) Error() string { return e.Err.Error() }

func (e *SessionNotFoundError) Unwrap() []error { return []error{ErrSessionNotFound, e.Err} }

// ErrImageInTextOnlyHistory marks the #1307 wedge class: the session's
// replayed history carries an image part and the active model is
// text-only, so the provider rejects EVERY turn until the user switches
// to a vision-capable model or the image is removed from the history.
// Retrying the same payload can never succeed. Adapter-level
// classification of a provider failure body; wraps ErrHTTPStatus so the
// at-least-once semantics (definitive rejection) are preserved.
var ErrImageInTextOnlyHistory = errors.New("session history contains an image the active text-only model cannot process")

// TextOnlyWedgeMarker is the live-verified #1307 wedge signature: a
// text-only provider answers any replay carrying a non-text content part
// with a 400 whose body names the invalid messages.content.type. Defined
// here (not the opencode seam) so BOTH regimes classify from one source:
// the adapter wraps ErrImageInTextOnlyHistory around it, and the
// authority regime's Act path surfaces the harness body inside a connect
// error message (IsImageInTextOnlyHistoryMessage probes that text).
const TextOnlyWedgeMarker = "messages.content.type is invalid"

// IsImageInTextOnlyHistoryMessage reports whether a raw error message
// carries the wedge signature — the authority-regime probe (agentd's
// actor embeds the harness body verbatim in its typed connect error).
func IsImageInTextOnlyHistoryMessage(msg string) bool {
	return strings.Contains(msg, TextOnlyWedgeMarker)
}

// ErrMessageCountTruncated marks a count walk that hit its page ceiling
// with more history remaining (#1481): the returned number is a floor,
// not the ground truth the session_index rebuild needs — persisting it
// would authoritatively undercount a possibly-correct row. Callers
// that only display a count may ignore the error and show the floor.
var ErrMessageCountTruncated = errors.New("message count walk truncated at the page ceiling")

// HarnessUnresolvedError is the #2168 fail-closed verdict: the
// per-workspace harness could not be resolved for dispatch — the CRD
// lookup errored (apiserver blip, mid-boot first touch) or the
// resolved harness's adapter could not be constructed. The router
// previously failed OPEN to the default (opencode) harness on both
// arms, which dispatched a wrong-harness adapter against pi pods: a
// 34s retry-burn of 404s with wrong attribution (the "failed to load
// models"-class hard errors). Failing closed with a typed error keeps
// the failure fast, retryable, and attributed to the seam that
// produced it; the cause chain (errors.As/Unwrap) carries the
// underlying lookup or construction error.
type HarnessUnresolvedError struct {
	// WorkspaceID is the workspace whose harness could not resolve.
	WorkspaceID string
	// Cause is the lookup or adapter-construction failure.
	Cause error
}

// Error renders the harness-unresolved verdict with the workspace and
// cause. "harness unresolved" is the grep anchor for operators.
func (e *HarnessUnresolvedError) Error() string {
	if e == nil {
		return "harness unresolved"
	}
	msg := "harness unresolved for workspace " + e.WorkspaceID
	if e.Cause != nil {
		return msg + ": " + e.Cause.Error()
	}
	return msg
}

// Unwrap exposes the underlying lookup/construction failure.
func (e *HarnessUnresolvedError) Unwrap() error { return e.Cause }

// ErrUnknownHarness is the fail-closed sentinel for #2222 gap 1: a
// harness value OUTSIDE the vocabulary registry reached a dispatch
// site. Pre-#2222 the agentd harness branches failed OPEN to
// opencode — reloadArmFor sent opencode instance-dispose to ANY
// unknown harness, the zombie sweep armed its opencode-shaped probe
// on any non-pi value — the wrong-shape-probe class the seams exist
// to prevent. UnknownHarnessError wraps this sentinel so every
// fail-closed site is errors.Is-able with one check.
var ErrUnknownHarness = errors.New("unknown harness")

// UnknownHarnessError is the #2222 gap-1 fail-closed verdict: the
// named harness value is not in the vocabulary registry
// (pkg/agent/harness_registry.go), so NO arm may be selected for it
// — probing the default harness's shape would burn 404s against a
// pod that serves a different surface (the wrong-shape-probe class:
// instance-dispose against the pi bridge, /session/status on a
// non-opencode port). Sites that hold a workspaceID wrap
// HarnessUnresolvedError around this verdict instead.
type UnknownHarnessError struct {
	// Harness is the unrecognized value as it arrived.
	Harness string
	// Site names the dispatch point that refused it (the fix's
	// coordinate: "agent_reload.go reloadArmFor", the boot chain,
	// …).
	Site string
}

// Error renders the verdict with the vocabulary the registry
// carries — "unknown harness" is the grep anchor, the known list is
// the operator's next step.
func (e *UnknownHarnessError) Error() string {
	if e == nil {
		return ErrUnknownHarness.Error()
	}
	msg := fmt.Sprintf("unknown harness %q (known: %s)", e.Harness, strings.Join(HarnessTypeNames(), ", "))
	if e.Site != "" {
		return msg + " at " + e.Site
	}
	return msg
}

// Is makes the verdict match the ErrUnknownHarness sentinel.
func (e *UnknownHarnessError) Is(target error) bool { return target == ErrUnknownHarness }
