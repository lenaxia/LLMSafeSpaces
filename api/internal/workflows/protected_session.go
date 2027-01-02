// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package workflows

import (
	"context"
	"sync/atomic"
)

// ProtectedSessionGuard reports whether automatic cleanup must skip a
// session (the workspace orchestrator, tsk-junior-henna-wounds).
type ProtectedSessionGuard func(ctx context.Context, workspaceID, sessionID string) bool

var protectedSessionGuard atomic.Pointer[ProtectedSessionGuard]

// SetProtectedSessionGuard wires the guard DeleteSessionAuthorized
// consults before every automatic delete. Nil clears it.
func SetProtectedSessionGuard(g ProtectedSessionGuard) {
	if g == nil {
		protectedSessionGuard.Store(nil)
		return
	}
	protectedSessionGuard.Store(&g)
}

// IsProtectedSession is the guard's read side for automatic cleanup paths
// outside this package (the board's session archiver).
func IsProtectedSession(ctx context.Context, workspaceID, sessionID string) bool {
	return isProtectedSession(ctx, workspaceID, sessionID)
}

func isProtectedSession(ctx context.Context, workspaceID, sessionID string) bool {
	g := protectedSessionGuard.Load()
	return g != nil && (*g)(ctx, workspaceID, sessionID)
}
