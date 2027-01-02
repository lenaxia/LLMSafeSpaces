// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

// compact_wiring_2515_test.go — PR #2515 review r1's still-open
// test-integrity finding: the production binding
// `compactNoticePublisher = a.PublishNotice`
// (sessionstate_wiring.go:701, sessionstate_pi_wiring.go:1048) was
// observed by NO test — the TestPin_2469_* pins swap the package var
// for the captureCompactNotices sink, and the action e2e constructs
// the real authority without ever subscribing to its stream — so
// deleting both wiring assignments left the entire suite green,
// silently reverting the fix to the swallowed-WARN posture. This pin
// runs UNSWAPPED: the real newStateAuthority binds the real
// PublishNotice, a failing compactSession drives the busy branch, and
// the compact-failure part frame must land on the authority's REAL
// Stream (the session_notifier_wiring_e2e_test.go pattern).

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	abiv1 "github.com/lenaxia/llmsafespaces/pkg/abi/v1"
	"github.com/lenaxia/llmsafespaces/pkg/agent/opencode"
)

func TestPin_2515_RealWiring_CompactFailureFrameLandsOnAuthorityStream(t *testing.T) {
	f := newFakeAgent245()
	s1 := "ses_wiring_fail"
	f.addSession(s1)
	f.busySet[s1] = true
	withAuthorityHarness245(t, f)

	// The REAL production wiring: newStateAuthority assigns
	// compactNoticePublisher = a.PublishNotice as its last act — no
	// capture sink, no var swap. The construction-time harness probes
	// degrade gracefully against the fake (the wiring's own not-yet-up
	// posture).
	client := &OpenCodeClient{password: mcpTestPassword, client: &http.Client{Timeout: 5 * time.Second}}
	authority := newStateAuthority(client, mcpTestPassword, "")
	require.NotNil(t, authority, "the production wiring constructs the authority")
	t.Cleanup(func() { _ = authority.Close() })

	frames, cancel, err := authority.Stream(context.Background())
	require.NoError(t, err, "the authority's real stream subscribes")
	defer cancel()

	seam := failingSummarizeSeam{
		Client: opencode.NewLoopbackClient(getAgentAddr(), mcpTestPassword),
		err:    errors.New("summarize failed: 500 upstream"),
	}
	status, err := compactSession(context.Background(), seam, s1, "p/text")
	require.NoError(t, err, "the busy branch answers scheduled — the fire is detached")
	require.Equal(t, "scheduled", status)

	// The compact-failure PART frame must land on the authority's REAL
	// stream through the production binding. Deleting the wiring
	// assignment (sessionstate_wiring.go:701) reddens this pin:
	// compactNoticePublisher stays nil, compactTypedNotice is a no-op,
	// and no frame ever arrives — the swallowed-WARN posture restored,
	// exactly the silent-revert shape the finding names.
	require.Eventually(t, func() bool {
		for {
			select {
			case frame := <-frames:
				se := frame.GetEvent()
				if se == nil {
					continue // the snapshot frame + unrelated live frames
				}
				ev := se.GetEvent()
				if ev == nil || ev.Type != abiv1.EventType_EVENT_TYPE_PART_END || ev.SessionId != s1 {
					continue
				}
				part := ev.GetPart()
				if part == nil || part.GetType() != abiv1.PartType_PART_TYPE_TEXT {
					continue
				}
				if strings.Contains(part.GetText(), "Compaction failed") {
					return true
				}
			default:
				return false
			}
		}
	}, 5*time.Second, 20*time.Millisecond, "the compact-failure frame must land on the authority's real stream through the production binding")
}
