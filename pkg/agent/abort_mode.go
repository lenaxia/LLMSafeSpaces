// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package agent

import "context"

// pauseAbortKey marks an Abort as the PAUSE-MODE abort (design 0082 §4.7,
// MF-F): the board stops a worker's in-flight turn because the worker is
// about to lose its seat (a fail verdict re-queues its story; a pause).
// The ordinary Abort keeps the queued-input-survives contract — on pi it
// re-queues the drained steering/follow-up messages, which would run them
// as a NEW turn right after the stop. The pause-mode abort does not
// re-queue: the drained input is dropped (and logged), so the worker stays
// stopped until the board hands it the next turn.
type pauseAbortKey struct{}

// WithPauseAbort returns ctx marked for the pause-mode abort. Adapters
// that have no queue to hold (opencode's V1 abort stops the turn and
// keeps nothing queued harness-side) ignore the mark.
func WithPauseAbort(ctx context.Context) context.Context {
	return context.WithValue(ctx, pauseAbortKey{}, true)
}

// IsPauseAbort reports whether ctx carries the pause-mode abort mark.
func IsPauseAbort(ctx context.Context) bool {
	v, _ := ctx.Value(pauseAbortKey{}).(bool)
	return v
}
