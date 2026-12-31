// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package sessionstate

// dismiss.go — the dismiss_delivery action (tsk-windy-spectacle-speeds):
// the user dismissed a queued message, and it must not run, wherever it
// lives on the pod. The outbox entry is the API's to remove; agentd owns
// the two pod-side copies:
//
//   - the delivery ledger rows: a dismissal sentinel refuses any later
//     Deliver of the entry and stops every re-drive, and the entry's
//     ledgered rows fail as dismissed;
//   - the harness's own queue: pi holds a message sent during a turn in
//     the child's memory until the turn ends. The actor's
//     QueuedMessageRemover takes it out and re-queues the others in
//     order.
//
// The order matters. The sentinel goes first so nothing admits the
// entry again; the entry's running admission (a pi send waiting on the
// turn's settle) is canceled and awaited so it cannot forward the
// message after the harness queue was cleaned; only then is the harness
// queue cleaned. Every wait is bounded: a stuck admission holds the
// session lock for minutes, and a dismissal must answer promptly.

import (
	"context"
	"errors"
	"time"

	"connectrpc.com/connect"
	"go.uber.org/zap"

	abiv1 "github.com/lenaxia/llmsafespaces/pkg/abi/v1"
)

// QueueRemoval is what a harness queue removal found.
type QueueRemoval int

const (
	// QueueAbsent: the message is not in the harness queue and was not
	// delivered (it never reached the harness, or the harness lost it).
	QueueAbsent QueueRemoval = iota
	// QueueRemoved: the message was taken out of the harness queue.
	QueueRemoved
	// QueueDelivered: the harness already took the message into a turn.
	QueueDelivered
)

// QueuedMessageRemover is the optional Actor seam for harnesses that
// keep their own queue of sent messages (pi). RemoveQueued removes the
// first queued copy of text, keeps every other queued message in its
// order, and reports what it found; messageID is the entry's harness
// message key and since its first ledger stamp (the delivered check's
// window).
type QueuedMessageRemover interface {
	RemoveQueued(ctx context.Context, sessionID, messageID, text string, since time.Time) (QueueRemoval, error)
}

// Dismiss bounds (vars for tests).
var (
	// DismissAdmissionWait bounds the wait for a canceled admission to
	// return.
	DismissAdmissionWait = 3 * time.Second
	// DismissLockWait bounds the wait for the session lock.
	DismissLockWait = 2 * time.Second
	// DismissHarnessBudget bounds the harness queue removal (drain and
	// re-queue).
	DismissHarnessBudget = 20 * time.Second
)

// ErrDismissHarnessUnreachable reports that the harness did not answer the queue
// removal. The entry is withdrawn from delivery, but a copy may still
// sit in the harness's queue; stopping the session clears it.
var ErrDismissHarnessUnreachable = errors.New("dismiss: the agent did not answer; the message is withdrawn from delivery but may still be in the agent's own queue — stop the session to clear it")

func dismissResult(outcome abiv1.DismissOutcome, removed bool) *abiv1.ActionResult {
	return &abiv1.ActionResult{Result: &abiv1.ActionResult_DismissDelivery{
		DismissDelivery: &abiv1.DismissDeliveryResult{Outcome: outcome, RemovedFromHarnessQueue: removed},
	}}
}

func (a *Authority) actDismissDelivery(ctx context.Context, m *abiv1.ActionRequest) (*abiv1.ActionResult, error) {
	res, err := a.dismissDelivery(ctx, m.GetSessionId(), m.GetDismissDelivery().GetEntryId())
	if err != nil {
		return nil, err
	}
	res.SessionId = m.GetSessionId()
	return res, nil
}

func (a *Authority) dismissDelivery(ctx context.Context, sessionID, entryID string) (*abiv1.ActionResult, error) {
	if a.deliver == nil || a.ledger == nil {
		return nil, notSupported("action.dismiss_delivery", "delivery ledger not wired on this authority")
	}
	l := a.ledger
	if delivered, _, _, _ := l.entryForDismiss(entryID); delivered {
		return dismissResult(abiv1.DismissOutcome_DISMISS_OUTCOME_ALREADY_DELIVERED, false), nil
	}
	if err := l.markDismissed(sessionID, entryID); err != nil {
		return nil, connect.NewError(connect.CodeInternal, err)
	}
	if !a.deliver.cancelInflight(entryID, DismissAdmissionWait) && a.logger != nil {
		a.logger.Warn("sessionstate: dismiss: the entry's admission did not return within the bound; cleaning the harness queue anyway",
			zap.String("session", sessionID), zap.String("entry", entryID))
	}
	// Holding the session lock keeps other admissions from forwarding
	// while the harness queue is drained and re-queued (order). It is a
	// bounded, best-effort wait: a lock still held is another entry's
	// admission, and the dismissal goes on without it.
	lock := a.sessionLock(sessionID)
	if lockWithin(lock, DismissLockWait) {
		defer lock.Unlock()
	}
	_, exists, text, since := l.entryForDismiss(entryID)
	if !exists {
		return dismissResult(abiv1.DismissOutcome_DISMISS_OUTCOME_NOT_FOUND, false), nil
	}

	found := QueueAbsent
	if remover, ok := a.cfg.Actor.(QueuedMessageRemover); ok && text != "" {
		hctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), DismissHarnessBudget)
		r, err := remover.RemoveQueued(hctx, sessionID, harnessMessageID(entryID), text, since)
		cancel()
		if err != nil {
			// The sentinel stands: agentd never delivers it again. The
			// rows fail so the outbox stops waiting on them.
			_, _ = l.failDismissedRows(entryID)
			if a.logger != nil {
				a.logger.Warn("sessionstate: dismiss: harness queue removal failed",
					zap.String("session", sessionID), zap.String("entry", entryID), zap.Error(err))
			}
			return nil, connect.NewError(connect.CodeUnavailable, errors.Join(ErrDismissHarnessUnreachable, err))
		}
		found = r
	} else if a.cfg.Store != nil {
		// A harness without its own queue (opencode) persists a message
		// when it takes it: the store says whether it got there first.
		key := harnessMessageID(entryID)
		sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), storeEvidenceTimeout)
		presence, perr := a.cfg.Store.MessagePresence(sctx, sessionID, []string{key})
		cancel()
		if perr == nil && presence[key] {
			found = QueueDelivered
		}
	}
	if found == QueueDelivered {
		l.admitDismissedRows(entryID, harnessMessageID(entryID))
		return dismissResult(abiv1.DismissOutcome_DISMISS_OUTCOME_ALREADY_DELIVERED, false), nil
	}
	delivered, err := l.failDismissedRows(entryID)
	if err != nil {
		return nil, connect.NewError(connect.CodeInternal, err)
	}
	if delivered {
		return dismissResult(abiv1.DismissOutcome_DISMISS_OUTCOME_ALREADY_DELIVERED, false), nil
	}
	return dismissResult(abiv1.DismissOutcome_DISMISS_OUTCOME_REMOVED, found == QueueRemoved), nil
}
