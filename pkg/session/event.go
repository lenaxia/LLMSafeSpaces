// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package session

// Event, EventType, InputKind, InputOption, ToolRef, InputRequest, and
// Error are generated into contract_gen.go from the frozen ABI schema
// (ADR 0056 T3). Only the send-side options below — which have no schema
// counterpart — are hand-written.

// Admission is a delivery mode on SendOpts (design 0049 §4.4). The zero value
// means an immediate/default send; steer injects at the next safe boundary
// without aborting in-flight tools; queue promotes when the agent would idle.
type Admission string

const (
	AdmissionSteer Admission = "steer"
	AdmissionQueue Admission = "queue"
)

// SendOpts parameterize a message send, including steering admission.
type SendOpts struct {
	Model     *ModelRef `json:"model,omitempty"`
	Admission Admission `json:"admission,omitempty"`
	// DedupKey is the send's CLIENT DEDUP KEY (#2257's remediation,
	// design 0076 §7.1): a stable message id checked at the
	// enqueue/agentd admission boundary — a retry that lands after a
	// successful turn no-ops (returns 200, enqueues nothing), never
	// creates a sibling. Optional and additive: callers that omit it
	// keep today's semantics byte-identically (the general
	// user-message path is #2257's own story; board wakes ride this).
	DedupKey string `json:"dedupKey,omitempty"`
}
