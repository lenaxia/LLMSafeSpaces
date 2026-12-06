// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/cmd/workspace-agentd/sessionstate"
	abiv1 "github.com/lenaxia/llmsafespaces/pkg/abi/v1"
)

// TestSessionStateWatchdog_CompactsDeliveryWAL (#2194, born-red): the
// production watchdog loop — the authority's existing background set, no
// new process — compacts the delivery WAL end to end: a delivery lands
// admitted, the store evidence (idle session, message never arrived)
// turn-ends it on the reconcile leg, and the SAME loop's compaction leg
// drops the now-terminal row past retention. The WAL file — the next
// boot's replay input — returns to the header alone: boot replay stays
// bounded no matter how many turns the pod served.
func TestSessionStateWatchdog_CompactsDeliveryWAL(t *testing.T) {
	// Idle session + the admitter's message id ABSENT from the store:
	// the reconcile matrix's turn-ended arm (idle + message absent).
	store := wiringEvidenceStore{
		states: map[string]sessionstate.SessionSeed{
			"s1": {Status: abiv1.SessionStatus_SESSION_STATUS_IDLE},
		},
		msgs: map[string]map[string]bool{"s1": {}},
	}
	a, err := sessionstate.New(sessionstate.Config{
		PlatformDir: t.TempDir(),
		Parser:      noopParser{},
		Store:       store,
		Passwords:   []string{"pw"},
		Admitter:    instantAdmitter{},
		FastCursor:  true,
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = a.Close() })
	// Sub-tick retention + evaluate-every-pass + a floor the test never
	// reaches: every watchdog tick is an evaluation, and a row
	// terminal-ized one tick ago is already past retention.
	a.SetDeliveryCompactionForTest(time.Nanosecond, time.Nanosecond, 1<<30)

	// Land the row through the real wire op (the #1311 harness shape).
	_, h := a.Handler()
	ts := httptest.NewServer(h)
	t.Cleanup(ts.Close)
	req, _ := http.NewRequest(http.MethodPost, ts.URL+"/llmsafespaces.abi.v1.HarnessABIService/Deliver",
		strings.NewReader(`{"sessionId":"s1","entryId":"e-2194","attempt":1,"parts":[{"text":"hi"}]}`))
	req.SetBasicAuth("opencode", "pw")
	req.Header.Set("Content-Type", "application/json")
	res, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	require.Equal(t, 200, res.StatusCode)
	_ = res.Body.Close()

	walPath := filepath.Join(a.PlatformDir(), "ledger.wal")

	ctx, cancel := context.WithCancel(context.Background())
	go runSessionStateWatchdog(ctx, "ws-2194", a, 5*time.Millisecond)
	t.Cleanup(cancel)

	require.Eventually(t, func() bool {
		data, err := os.ReadFile(walPath)
		if err != nil {
			return false
		}
		return strings.Count(strings.TrimSpace(string(data)), "\n") == 0 &&
			strings.HasPrefix(strings.TrimSpace(string(data)), "{\"format\":")
	}, 5*time.Second, 10*time.Millisecond, "the WAL compacts back to the format header alone")

	// The loop's own export path carried the drop (process-global
	// counter — assert the delta, the file's convention).
	require.Equal(t, int64(1), a.Metrics().DeliveryCompactRows)
	require.GreaterOrEqual(t, testutil.ToFloat64(sessionStateMetrics.ledgerCompactRows), 1.0)
}
