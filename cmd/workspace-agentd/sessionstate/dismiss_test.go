// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package sessionstate_test

// dismiss_test.go — tsk-windy-spectacle-speeds: dismiss_delivery answers
// promptly while an admission is stuck holding the session lock, and a
// dismissed entry is never admitted afterwards.

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"connectrpc.com/connect"
	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/cmd/workspace-agentd/sessionstate"
	abiv1 "github.com/lenaxia/llmsafespaces/pkg/abi/v1"
)

// stuckAdmitter parks every Admit until its context ends (a turn that
// never settles), unless the entry's text is released.
type stuckAdmitter struct {
	mu      sync.Mutex
	calls   map[string]int
	entered chan string
	release map[string]chan struct{}
}

func newStuckAdmitter() *stuckAdmitter {
	return &stuckAdmitter{calls: map[string]int{}, entered: make(chan string, 32), release: map[string]chan struct{}{}}
}

func (s *stuckAdmitter) releaseFor(text string) chan struct{} {
	s.mu.Lock()
	defer s.mu.Unlock()
	ch, ok := s.release[text]
	if !ok {
		ch = make(chan struct{})
		s.release[text] = ch
	}
	return ch
}

func (s *stuckAdmitter) Admit(ctx context.Context, _, _, text, _ string, _ time.Time) (string, error) {
	s.mu.Lock()
	s.calls[text]++
	s.mu.Unlock()
	s.entered <- text
	select {
	case <-ctx.Done():
		return "", ctx.Err()
	case <-s.releaseFor(text):
		return "msg-" + text, nil
	}
}

func (s *stuckAdmitter) count(text string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.calls[text]
}

type presenceStore struct {
	mapStore
	mu      sync.Mutex
	present map[string]bool
}

func (p *presenceStore) set(id string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.present[id] = true
}

func (p *presenceStore) MessagePresence(_ context.Context, _ string, ids []string) (map[string]bool, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := map[string]bool{}
	for _, id := range ids {
		out[id] = p.present[id]
	}
	return out, nil
}

type failingRemover struct{ recordingActor }

func (f *failingRemover) RemoveQueued(context.Context, string, string, string, time.Time) (sessionstate.QueueRemoval, error) {
	return sessionstate.QueueAbsent, errors.New("child not answering")
}

func dismissActions() []abiv1.ActionType {
	return append(allActions(), abiv1.ActionType_ACTION_TYPE_DISMISS_DELIVERY)
}

func fastDismiss(t *testing.T) {
	t.Helper()
	pl, pa := sessionstate.DismissLockWait, sessionstate.DismissAdmissionWait
	sessionstate.DismissLockWait, sessionstate.DismissAdmissionWait = 100*time.Millisecond, time.Second
	t.Cleanup(func() { sessionstate.DismissLockWait, sessionstate.DismissAdmissionWait = pl, pa })
}

func deliverEntry(t *testing.T, c abiclientIface, sid, entry string, attempt uint32, text string) abiv1.LedgerState {
	t.Helper()
	res, err := c.Deliver(context.Background(), connect.NewRequest(&abiv1.DeliveryRequest{
		SessionId: sid, EntryId: entry, Attempt: attempt,
		Parts: []*abiv1.DeliveryPart{{Part: &abiv1.DeliveryPart_Text{Text: text}}},
	}))
	require.NoError(t, err)
	return res.Msg.GetState()
}

func dismissEntry(t *testing.T, c abiclientIface, sid, entry string) (*abiv1.DismissDeliveryResult, error) {
	t.Helper()
	res, err := c.Act(context.Background(), connect.NewRequest(&abiv1.ActionRequest{
		SessionId: sid,
		Action:    &abiv1.ActionRequest_DismissDelivery{DismissDelivery: &abiv1.DismissDeliveryAction{EntryId: entry}},
	}))
	if err != nil {
		return nil, err
	}
	return res.Msg.GetDismissDelivery(), nil
}

func ledgerState(t *testing.T, c abiclientIface, entry string, attempt uint32) abiv1.LedgerState {
	t.Helper()
	res, err := c.GetDeliveryStatus(context.Background(), connect.NewRequest(&abiv1.GetDeliveryStatusRequest{EntryId: entry, Attempt: attempt}))
	require.NoError(t, err)
	return res.Msg.GetState()
}

// The stuck admission is the dismissed entry's own: the dismissal
// cancels it, answers promptly, and the entry is never admitted again.
func TestDismiss_StuckAdmissionOfTheEntry_PromptNeverAdmitted(t *testing.T) {
	fastDismiss(t)
	adm := newStuckAdmitter()
	a := actionsAuthority(t, &recordingActor{}, dismissActions(), adm, func(c *sessionstate.Config) { c.AdmitterTimeout = time.Hour })
	_, h := a.Handler()
	c := newAuthedServer(t, h)

	require.Equal(t, abiv1.LedgerState_LEDGER_STATE_LEDGERED, deliverEntry(t, c, "s1", "e1", 1, "stuck"))
	<-adm.entered

	start := time.Now()
	res, err := dismissEntry(t, c, "s1", "e1")
	require.NoError(t, err)
	require.Less(t, time.Since(start), 3*time.Second)
	require.Equal(t, abiv1.DismissOutcome_DISMISS_OUTCOME_REMOVED, res.GetOutcome())
	require.Equal(t, abiv1.LedgerState_LEDGER_STATE_FAILED, ledgerState(t, c, "e1", 1))

	time.Sleep(700 * time.Millisecond) // past the ladder's first backoff
	require.Equal(t, 1, adm.count("stuck"), "the dismissed entry is never admitted again")
	require.Equal(t, abiv1.LedgerState_LEDGER_STATE_FAILED, deliverEntry(t, c, "s1", "e1", 2, "stuck"),
		"the outbox's re-arm of a dismissed entry is refused")
}

// Another entry's stuck admission holds the session lock: the dismissal
// does not wait it out, and the dismissed entry (queued behind the lock)
// is never admitted once the lock frees.
func TestDismiss_BehindAnotherStuckAdmission_PromptNeverAdmitted(t *testing.T) {
	fastDismiss(t)
	adm := newStuckAdmitter()
	a := actionsAuthority(t, &recordingActor{}, dismissActions(), adm, func(c *sessionstate.Config) { c.AdmitterTimeout = time.Hour })
	_, h := a.Handler()
	c := newAuthedServer(t, h)

	deliverEntry(t, c, "s1", "eA", 1, "running")
	<-adm.entered
	deliverEntry(t, c, "s1", "eB", 1, "waiting")

	start := time.Now()
	res, err := dismissEntry(t, c, "s1", "eB")
	require.NoError(t, err)
	require.Less(t, time.Since(start), 3*time.Second, "bounded lock wait")
	require.Equal(t, abiv1.DismissOutcome_DISMISS_OUTCOME_REMOVED, res.GetOutcome())

	close(adm.releaseFor("running"))
	require.Eventually(t, func() bool { return ledgerState(t, c, "eA", 1) == abiv1.LedgerState_LEDGER_STATE_ADMITTED },
		5*time.Second, 20*time.Millisecond)
	time.Sleep(300 * time.Millisecond)
	require.Zero(t, adm.count("waiting"), "the dismissed entry never reached the harness")
	require.Equal(t, abiv1.LedgerState_LEDGER_STATE_FAILED, ledgerState(t, c, "eB", 1))
}

// opencode parity: no harness queue — the store's keyed presence says
// the harness already took the message.
func TestDismiss_StorePresence_AlreadyDelivered(t *testing.T) {
	fastDismiss(t)
	adm := newStuckAdmitter()
	store := &presenceStore{present: map[string]bool{}}
	a := actionsAuthority(t, &recordingActor{}, dismissActions(), adm, func(c *sessionstate.Config) {
		c.AdmitterTimeout = time.Hour
		c.Store = store
	})
	_, h := a.Handler()
	c := newAuthedServer(t, h)
	deliverEntry(t, c, "s1", "e1", 1, "x")
	<-adm.entered
	// The harness persisted the keyed message while its turn runs (the
	// admission is still stuck waiting on the turn).
	store.set("msg_e1")
	res, err := dismissEntry(t, c, "s1", "e1")
	require.NoError(t, err)
	require.Equal(t, abiv1.DismissOutcome_DISMISS_OUTCOME_ALREADY_DELIVERED, res.GetOutcome())
	require.Equal(t, abiv1.LedgerState_LEDGER_STATE_ADMITTED, ledgerState(t, c, "e1", 1))
}

// A harness that does not answer the queue removal: the dismissal says
// so (Unavailable) and the row still fails, so it is never re-driven.
func TestDismiss_HarnessUnreachable_Unavailable(t *testing.T) {
	fastDismiss(t)
	adm := newStuckAdmitter()
	a := actionsAuthority(t, &failingRemover{}, dismissActions(), adm, func(c *sessionstate.Config) { c.AdmitterTimeout = time.Hour })
	_, h := a.Handler()
	c := newAuthedServer(t, h)
	deliverEntry(t, c, "s1", "e1", 1, "x")
	<-adm.entered
	_, err := dismissEntry(t, c, "s1", "e1")
	require.Error(t, err)
	require.Equal(t, connect.CodeUnavailable, connect.CodeOf(err))
	require.Equal(t, abiv1.LedgerState_LEDGER_STATE_FAILED, ledgerState(t, c, "e1", 1))
}

// The verb follows the capability report like every other action.
func TestDismiss_Undeclared_NotSupported(t *testing.T) {
	a := actionsAuthority(t, &recordingActor{}, allActions(), newStuckAdmitter())
	_, h := a.Handler()
	c := newAuthedServer(t, h)
	_, err := dismissEntry(t, c, "s1", "e1")
	require.Error(t, err)
	require.Equal(t, connect.CodeUnimplemented, connect.CodeOf(err))
}
