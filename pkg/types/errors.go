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
)
