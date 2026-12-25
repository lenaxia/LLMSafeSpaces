// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package board

// pending_input_source.go — the production PendingInputSource over a
// harness adapter's live ask registry (#2127): the seam the reconciler's
// pendingCoupling consults (worker-origin auto-stage + resolution resume
// — the AUTOMATIC user-wait that makes a board worker's unanswered
// permission ask visible on the row instead of wedging the ladder on a
// live-but-blocked worker).
//
// Truth: the harness's LIVE ask registry, read through the same adapter
// ListPending the REST question/permission lists ride (GET /question +
// GET /permission on the pod — the authority regime keeps reads on this
// route). One registry read per consult, filtered to the row's assignee:
// the ask entries carry their session id, so the per-ask filter composes
// the per-session answer the coupling stages on. A workspace-scoped
// consult (the coupling passes the project's target workspace — the pod
// that holds the session).
//
// Identity: the #1959c discipline — the engine stores the assignee as
// the platform PHRASE (durable, #1850); the ask registry is RAW-keyed.
// The phrase consults the platform registry (session_index, the same
// lookup every board comms seam rides); raw ids pass through; an
// unresolvable phrase is a clean miss (a reaped assignee holds no ask —
// the resume arm clears a stale flag on it), never an error.
//
// Failure posture: a registry-read failure propagates as an error; the
// coupling treats an error as unknown and skips BOTH arms (never an
// authoritative empty that would un-flag a genuinely-waiting row — the
// #1302 doctrine this seam inherits from ListPending's callers).
//
// Exported constructor: the harness-behavior suites
// (tests/harness/questioncallback) compose the SAME source the app
// wires, over the legs' REAL adapters — the production composition, not
// a suite-local re-implementation.

import (
	"context"

	"github.com/lenaxia/llmsafespaces/pkg/agent"
	"github.com/lenaxia/llmsafespaces/pkg/session"
	"github.com/lenaxia/llmsafespaces/pkg/shortid"
)

// PhraseLookup is the phrase→raw identity consult (the #1959c
// discipline's seam shape: the platform session_index lookup every board
// comms seam rides; production builds it over the platform's pool —
// api/internal/app's boardPhraseLookupFor).
type PhraseLookup func(ctx context.Context, workspaceID, phrase string) (rawID string, err error)

// adapterPendingInputSource is the production PendingInputSource (the
// #2127 wiring — the seam's production implementation over an adapter).
type adapterPendingInputSource struct {
	delegate agent.Adapter
	lookup   PhraseLookup
}

// Compile-level pin: the composition IS a PendingInputSource.
var _ PendingInputSource = adapterPendingInputSource{}

// NewAdapterPendingInputSource builds the production PendingInputSource
// (the #2127 wiring): the seamless-lease adapter (the same delegate the
// worker-comms seams ride) plus the platform phrase registry consult.
func NewAdapterPendingInputSource(delegate agent.Adapter, lookup PhraseLookup) PendingInputSource {
	return adapterPendingInputSource{delegate: delegate, lookup: lookup}
}

// PendingInput answers for one assignee in one workspace: does its
// session hold an unanswered question/permission ask, and how many of
// each (the counts compose the staged row's wait_reason).
func (s adapterPendingInputSource) PendingInput(ctx context.Context, workspaceID, assigneeSession string) (PendingInputState, error) {
	raw := assigneeSession
	if shortid.IsShortIDForm(assigneeSession) {
		phrase := shortid.Normalize(assigneeSession)
		resolved, err := s.lookup(ctx, workspaceID, phrase)
		if err != nil {
			return PendingInputState{}, err
		}
		if resolved == "" {
			// No live session holds the phrase: a clean miss (the row's
			// worker is gone — the resume arm clears a stale flag on
			// this answer, the stage arm never fires).
			return PendingInputState{}, nil
		}
		raw = resolved
	}
	pending, err := s.delegate.ListPending(ctx, "", workspaceID, "")
	if err != nil {
		return PendingInputState{}, err
	}
	var st PendingInputState
	for _, ir := range pending {
		if ir.SessionID != raw {
			continue
		}
		switch ir.Kind {
		case session.InputPermission:
			st.PendingPermissions++
		case session.InputQuestion:
			st.PendingQuestions++
		}
	}
	st.HasPendingInput = st.PendingPermissions > 0 || st.PendingQuestions > 0
	return st, nil
}
