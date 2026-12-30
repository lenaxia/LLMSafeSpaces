// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package app

import (
	"context"
	"errors"
	"fmt"
	"testing"

	apiwf "github.com/lenaxia/llmsafespaces/api/internal/workflows"
	"github.com/lenaxia/llmsafespaces/pkg/agent"
	"github.com/lenaxia/llmsafespaces/pkg/session"
)

type gateSendFakeSender struct {
	sendErr error
	sent    []string
}

func (f *gateSendFakeSender) ResolveSessionRef(_ context.Context, _, ref string) (string, error) {
	return ref, nil
}

func (f *gateSendFakeSender) Send(_ context.Context, _, _, sessionID, text string, _ session.SendOpts) (*session.Message, error) {
	if f.sendErr != nil {
		return nil, f.sendErr
	}
	f.sent = append(f.sent, sessionID+"|"+text)
	return &session.Message{}, nil
}

func (f *gateSendFakeSender) Abort(context.Context, string, string, string) error   { return nil }
func (f *gateSendFakeSender) Release(context.Context, string, string, string) error { return nil }

func TestTriggerGateMessenger_DeliversAndMapsNotFound(t *testing.T) {
	ok := &gateSendFakeSender{}
	m := &triggerGateMessenger{sender: ok}
	if err := m.DeliverMessage(context.Background(), "u1", "ws-1", "ses_a", "hello"); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(ok.sent) != 1 || ok.sent[0] != "ses_a|hello" {
		t.Fatalf("expected one V1 send, got %v", ok.sent)
	}

	gone := &triggerGateMessenger{sender: &gateSendFakeSender{sendErr: fmt.Errorf("404: %w", agent.ErrSessionNotFound)}}
	if err := gone.DeliverMessage(context.Background(), "u1", "ws-1", "ses_a", "hello"); !errors.Is(err, apiwf.ErrGateSessionNotFound) {
		t.Fatalf("a harness not-found must map to ErrGateSessionNotFound, got %v", err)
	}

	flaky := &triggerGateMessenger{sender: &gateSendFakeSender{sendErr: errors.New("503")}}
	err := flaky.DeliverMessage(context.Background(), "u1", "ws-1", "ses_a", "hello")
	if err == nil || errors.Is(err, apiwf.ErrGateSessionNotFound) {
		t.Fatalf("a transient error must stay non-definitive, got %v", err)
	}
}

type gateProbeAdapter struct {
	agent.Adapter
	err error
}

func (a gateProbeAdapter) GetSession(context.Context, string, string, string) (*session.Session, error) {
	if a.err != nil {
		return nil, a.err
	}
	return &session.Session{}, nil
}

func TestTriggerGateProber(t *testing.T) {
	cases := []struct {
		err  error
		want apiwf.GateSessionPresence
	}{
		{nil, apiwf.GateSessionPresent},
		{fmt.Errorf("x: %w", agent.ErrSessionNotFound), apiwf.GateSessionGone},
		{errors.New("pod down"), apiwf.GateSessionIndeterminate},
	}
	for _, c := range cases {
		if got := triggerGateProber(gateProbeAdapter{err: c.err})(context.Background(), "ws-1", "ses_a"); got != c.want {
			t.Errorf("err=%v: got %v want %v", c.err, got, c.want)
		}
	}
}
