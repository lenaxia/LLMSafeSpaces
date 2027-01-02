// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package types

import "errors"

// Common sentinel errors used across service-layer methods. Callers use
// errors.Is to branch on these without coupling to a specific service.
var (
	ErrNotFound         = errors.New("resource not found")
	ErrPermissionDenied = errors.New("permission denied")
	ErrInvalidInput     = errors.New("invalid input")
	ErrAlreadyExists    = errors.New("resource already exists")

	// ErrSessionTombstoned reports a session_index write refused because
	// the session carries a durable tombstone (session_tombstones): the
	// session was deleted, and no late writer may re-mint its row.
	ErrSessionTombstoned = errors.New("session deleted (tombstoned)")

	// ErrSessionUnknown reports an observation (an update-only
	// session_index write) for a session that has no row and no
	// tombstone. The registry never mints a row from an observation; the
	// id is queued for the adopter, which creates it only after a
	// by-id harness probe confirms the session exists (ID1).
	ErrSessionUnknown = errors.New("session not registered")

	// ErrNoExistenceEvidence reports a registry Create called without
	// evidence that the harness holds the session (ID1): every row birth
	// names how existence was established.
	ErrNoExistenceEvidence = errors.New("session create without existence evidence")
)
