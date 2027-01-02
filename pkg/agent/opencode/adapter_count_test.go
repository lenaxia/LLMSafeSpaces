// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package opencode

// #1481: CountMessages is the reconcile pass's count source — a bounded
// paged walk of the 2.x message route (GET /api/session/:id/message,
// ?limit&cursor= with the {data, cursor.next} body envelope), so the
// cursor knowledge stays entirely inside the seam. The 100-page
// ceiling (× the route's 200-row hard max) keeps a pathological
// session bounded.

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/pkg/agent"
)

// countWalkServer serves the 2.x message route with scripted pages. In
// scripted mode the i-th request returns pages[i] (a page carries a
// next cursor when more scripted pages remain); in alwaysCursor mode
// every response is a full page with a fresh cursor — the pathological
// never-ending history the ceiling must bound. The generation probe
// (GET /api/info, generation.go) answers 2.x and is NOT recorded:
// `got` stays purely the message-walk traffic the pins count.
func countWalkServer(t *testing.T, pages []int, alwaysCursor bool) (*httptest.Server, *[]string) {
	t.Helper()
	var got []string
	srv := httptest.NewServer(withV2Info(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		i := len(got)
		got = append(got, r.URL.RequestURI())
		if alwaysCursor {
			writeCountPage(w, v2MessagePageLimitMax, fmt.Sprintf("cur-%d", i+1))
			return
		}
		next := ""
		if i < len(pages)-1 {
			next = fmt.Sprintf("cur-%d", i+1)
		}
		writeCountPage(w, pages[i], next)
	})))
	t.Cleanup(srv.Close)
	return srv, &got
}

func writeCountPage(w http.ResponseWriter, n int, next string) {
	body := make([]string, n)
	for i := range body {
		body[i] = `{"id":"m","type":"assistant"}`
	}
	cursor := "null"
	if next != "" {
		cursor = `"` + next + `"`
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write([]byte(`{"data":[` + strings.Join(body, ",") + `],"cursor":{"next":` + cursor + `}}`))
}

func TestAdapter_CountMessages_PagesThroughCursor(t *testing.T) {
	srv, got := countWalkServer(t, []int{200, 7}, false)
	a := newTestAdapter(t, srv)

	count, err := a.CountMessages(context.Background(), "", "ws-1", "ses_c1")
	require.NoError(t, err)
	require.Equal(t, 207, count)
	require.Len(t, *got, 2, "exactly two page GETs")
	require.Contains(t, (*got)[1], "cursor=cur-1", "the continuation page carries the cursor query param")
}

func TestAdapter_CountMessages_ShortPageStops(t *testing.T) {
	srv, got := countWalkServer(t, []int{12}, false)
	a := newTestAdapter(t, srv)

	count, err := a.CountMessages(context.Background(), "", "ws-1", "ses_c2")
	require.NoError(t, err)
	require.Equal(t, 12, count)
	require.Len(t, *got, 1, "a page with no next cursor ends the walk")
}

func TestAdapter_CountMessages_CeilingBoundsPathologicalSessions(t *testing.T) {
	srv, got := countWalkServer(t, nil, true) // always full + always a cursor
	a := newTestAdapter(t, srv)

	count, err := a.CountMessages(context.Background(), "", "ws-1", "ses_c3")
	require.ErrorIs(t, err, agent.ErrMessageCountTruncated,
		"a ceiling-exhausted walk is a floor, not ground truth — the rebuild must skip the row, never persist an undercount")
	require.Equal(t, v2MessagePageLimitMax*100, count, "the floor is still returned for display-only callers")
	require.Len(t, *got, 100, "no infinite pagination walk")
}

func TestAdapter_CountMessages_SessionGoneIsTyped(t *testing.T) {
	srv := httptest.NewServer(withV2Info(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"_tag":"SessionNotFoundError","message":"session not found"}`))
	})))
	t.Cleanup(srv.Close)
	a := newTestAdapter(t, srv)

	_, err := a.CountMessages(context.Background(), "", "ws-1", "ses_gone1")
	require.ErrorIs(t, err, agent.ErrSessionNotFound, "a vanished session surfaces the typed gone error the #1479 machinery classifies")
}
