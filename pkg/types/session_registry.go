// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package types

// SessionEvidence names how a registry Create established that the
// harness holds the session (session anti-entropy ID1). The zero value
// is no evidence, and Create refuses it: a session_index row is born
// only for a session the harness is known to hold.
type SessionEvidence string

const (
	// SessionEvidenceCreated: the caller created the session on the
	// harness and holds the harness's create response (POST
	// /sessions/new, the board spawner, the routine engine).
	SessionEvidenceCreated SessionEvidence = "created"
	// SessionEvidencePod: the workspace pod's agentd, which hosts the
	// harness, registered a session it created (POST
	// /internal/v1/session-register, pod-identity authenticated).
	SessionEvidencePod SessionEvidence = "pod"
	// SessionEvidenceListed: the harness's own session list returned the
	// id (the parent backfill).
	SessionEvidenceListed SessionEvidence = "listed"
	// SessionEvidenceProbed: a by-id harness probe found the session (the
	// adopter, for an id an observation could not find).
	SessionEvidenceProbed SessionEvidence = "probed"
)

// Valid reports whether e is one of the defined evidence kinds.
func (e SessionEvidence) Valid() bool {
	switch e {
	case SessionEvidenceCreated, SessionEvidencePod, SessionEvidenceListed, SessionEvidenceProbed:
		return true
	}
	return false
}

// SessionBirth is a registry Create's input (ID1): everything known
// about the session at the moment its row is born. Parent is written
// in the birth statement, so a subagent row is never counted as
// top-level, even for one write.
type SessionBirth struct {
	// Evidence is required (see SessionEvidence).
	Evidence SessionEvidence
	// Harness is the bound harness type ("opencode", "pi"); may be "".
	Harness string
	// Parent is the harness parent session id ("" = top level).
	Parent string
	// Origin is the session's class (SessionOriginWorker,
	// SessionOriginRoutine, ...; "" = a user session). Until ID2 moves
	// it onto the row, the origin mark itself stays in session_origins,
	// written by the creator; the registry labels its create metric
	// with it.
	Origin string
	// FireID is the routine fire that created the session ("" = none).
	// Carried for ID5's idempotent fire create; logged today.
	FireID string
}
