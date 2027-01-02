// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

// provider429_admitter_test.go — the opencode BOARD-path provider-429
// pins (2026-12-13 incident, tsk-regal-rodeo-pricks): the notice
// publisher's live frame and the admission budget reserve the delivery
// driver widens the default window by.

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/lenaxia/llmsafespaces/cmd/workspace-agentd/sessionstate"
	abiv1 "github.com/lenaxia/llmsafespaces/pkg/abi/v1"
	"github.com/lenaxia/llmsafespaces/pkg/agent"
)

// ocAdmitCapacity429 mirrors the incident's verbatim gateway text (the
// classifier's anchor — byte-identical to the adapter legs' pins).
const ocAdmitCapacity429 = `429 "No deployments available for selected model, Try again in 300 seconds. Passed model=glm-5.3-flash"`

// fake429Policy records waits, never waits them.
func fake429Policy(max int) (*agent.Provider429Policy, *[]time.Duration) {
	waits := &[]time.Duration{}
	return &agent.Provider429Policy{
		MaxAttempts: max,
		BackoffBase: 2 * time.Second,
		BackoffCap:  60 * time.Second,
		Sleep: func(ctx context.Context, d time.Duration) error {
			*waits = append(*waits, d)
			return nil
		},
	}, waits
}

// TestAuthorityPublishNotice_FansOutPartEndFrame: the notice publisher
// (both harness legs' sink target) lands ONE live PART_END frame
// carrying the normalized text part on the session's stream — the
// visible-and-intentional wait, no harness-state fabrication (no busy
// mark, no turn-end emission).
func TestAuthorityPublishNotice_FansOutPartEndFrame(t *testing.T) {
	a, err := sessionstate.New(sessionstate.Config{
		PlatformDir: t.TempDir(),
		Parser:      noEventsParser{},
		Passwords:   []string{"pw"},
		FastCursor:  true,
	})
	if err != nil {
		t.Fatalf("authority: %v", err)
	}
	t.Cleanup(func() { _ = a.Close() })
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	frames, stop, err := a.Stream(ctx)
	if err != nil {
		t.Fatalf("stream: %v", err)
	}
	defer stop()

	notice := agent.NoticePart(1, 5, 300*time.Second, ocAdmitCapacity429)
	a.PublishNotice("ses_notice", &abiv1.Part{
		Id:      notice.ID,
		Type:    abiv1.PartType_PART_TYPE_TEXT,
		Payload: &abiv1.Part_Text{Text: notice.Text},
	})

	deadline := time.Now().Add(2 * time.Second)

	for {
		select {
		case f := <-frames:
			evt := f.GetEvent()
			if evt == nil || evt.GetEvent() == nil || evt.GetEvent().GetType() != abiv1.EventType_EVENT_TYPE_PART_END {
				continue
			}
			p := evt.GetEvent().GetPart()
			if p == nil || p.GetId() != "provider429-retry-1" {
				continue
			}
			if !strings.Contains(p.GetText(), "retrying in 300s (attempt 2/5)") || !strings.Contains(p.GetText(), ocAdmitCapacity429) {
				t.Fatalf("notice frame text: %q", p.GetText())
			}
			return
		case <-time.After(time.Until(deadline)):
			t.Fatalf("no notice frame on the stream")
		}
	}
}

// TestOpencodeAdmitter_Admission429Budget: the budget the delivery
// driver widens the DEFAULT admission window by (the
// sessionstate.Admission429Budgeter seam) reflects the admitter's
// policy — nil policy = the env-resolved
// default; an explicit policy is authoritative; the disable lever has
// no waits.
func TestOpencodeAdmitter_Admission429Budget(t *testing.T) {
	if got := (opencodeAdmitter{}).Admission429Budget(); got != 40*time.Minute {
		t.Fatalf("nil policy budget: %v, want the env-resolved default 4 × 600s = 40m", got)
	}
	p, _ := fake429Policy(3)
	p.MaxWait = 50 * time.Second
	p.BackoffCap = 60 * time.Second
	if got := (opencodeAdmitter{policy429: p}).Admission429Budget(); got != 2*60*time.Second {
		t.Fatalf("explicit policy budget: %v, want 2 × 60s (the ceiling is the larger of MaxWait/BackoffCap)", got)
	}
	pd := &agent.Provider429Policy{MaxAttempts: 0}
	if got := (opencodeAdmitter{policy429: pd}).Admission429Budget(); got != 0 {
		t.Fatalf("disable lever budget: %v, want 0 (a single attempt has no waits)", got)
	}
}
