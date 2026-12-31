// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/pkg/agent"
	"github.com/lenaxia/llmsafespaces/pkg/agent/opencode"
)

// --- #1663: near-miss session-id suggestions --------------------------------
//
// The incident: a caller's model re-typed a live 30-char session id with
// one character dropped (TWO different 29-char variants were emitted
// across attempts — a fixed-width clip cannot do that; model emission
// can). Every platform surface (agentd create response, opencode store,
// list, by-ID GET, fromSession sentinels) carried the full id; the bare
// "not found" error gave the caller no way to know a near-identical
// LIVE session existed — an hour was lost diagnosing a "zombie" session
// that was addressable the whole time. These pins hold the did-you-mean
// layer that converts that failure into an immediate self-correction.

// incidentID is the affected session's full id (byte-exact from the
// store, the raw GET /session list, and the persisted create_session
// tool-result part). The two drop variants below are the exact 29-char
// forms the caller emitted (persisted tool-input bytes).
const (
	incidentID        = "ses_ed9183a46ffeRiNw2PddpL5dDA" // len 30
	incidentDropFinal = "ses_ed9183a46ffeRiNw2PddpL5dD"  // len 29: final 'A' dropped
	incidentDropMid   = "ses_ed9183a46ffeRiNw2PddpL5dA"  // len 29: penultimate 'D' dropped
	otherID           = "ses_ed926c8bdffe83lZoDugWebm5V" // a real sibling (distance ≫ 2)
)

// The ranker still matches on the canonical harness ids, but the clause
// NAMES the suggestion by its phrase (full session ids are retired from
// every output, owner decision 2026-12-31).
func TestSuggestSessionID_SingleCharDrop_Variants(t *testing.T) {
	withPhrases(t, otherID, incidentID)
	ids := []string{otherID, incidentID}
	for _, variant := range []string{incidentDropFinal, incidentDropMid} {
		got := suggestSessionID(variant, ids)
		assert.Contains(t, got, testPhrase(incidentID), "drop variant %q (len %d) must surface the live session's phrase", variant, len(variant))
		assert.NotContains(t, got, incidentID, "the raw harness id is never named")
		assert.Contains(t, got, "did you mean", "the clause must read as a did-you-mean")
		assert.Contains(t, got, "1 character", "the edit count must be stated")
	}
}

// TestSuggestSessionID_BoundaryLengths pins the edit-distance-1 window
// around the fleet's 30-char id length in BOTH directions (29→30 drop,
// 31→30 spurious insert) plus the same-length substitution — the
// boundary the issue suspected of a fixed-width clip (±1 char).
func TestSuggestSessionID_BoundaryLengths(t *testing.T) {
	cases := []struct {
		name      string
		live      string
		requested string
	}{
		{"drop 30→29", incidentID, incidentDropFinal},
		{"insert 31→30", incidentID, incidentID + "Q"},
		{"substitute 30→30", incidentID, "ses_ed9183a46ffeRiNw2PddpL5dDX"},
		{"live 29, requested 28", "ses_ed8a10cceffeKXcf8mSy139y", "ses_ed8a10cceffeKXcf8mSy139y"[:27]},
		{"live 31, requested 31", incidentID + "Q", incidentID + "R"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			withPhrases(t, otherID, tc.live)
			got := suggestSessionID(tc.requested, []string{otherID, tc.live})
			assert.Contains(t, got, testPhrase(tc.live))
			assert.NotContains(t, got, tc.live)
		})
	}
}

func TestSuggestSessionID_DistanceBounds(t *testing.T) {
	withPhrases(t, incidentID, otherID)
	// Exactly 2 edits: still suggested (two adjacent drops happen).
	twoEdits := incidentID[:len(incidentID)-2]
	assert.Len(t, twoEdits, 28)
	assert.Contains(t, suggestSessionID(twoEdits, []string{incidentID}), testPhrase(incidentID), "distance 2 is within the bound")

	// Exactly 3 edits: silent.
	threeEdits := incidentID[:len(incidentID)-3]
	assert.Empty(t, suggestSessionID(threeEdits, []string{incidentID}), "distance 3 must not suggest")

	// Unrelated id of the same length: silent (distance ≫ 2).
	assert.Empty(t, suggestSessionID(incidentID, []string{otherID}))
}

func TestSuggestSessionID_ExactAndEmpty(t *testing.T) {
	assert.Empty(t, suggestSessionID(incidentID, []string{incidentID, otherID}),
		"an id that RESOLVES gets no suggestion — the caller errored elsewhere")
	assert.Empty(t, suggestSessionID("", []string{incidentID}), "empty request: silent")
	assert.Empty(t, suggestSessionID(incidentDropFinal, nil), "no inventory: silent, never a hard failure")
	assert.Empty(t, suggestSessionID(incidentDropFinal, []string{""}), "blank inventory rows are skipped")
}

func TestSuggestSessionID_AmbiguityNamesNoSingleGuess(t *testing.T) {
	// Two live ids both at distance 1 from the request: a single
	// did-you-mean would be a coin flip — the clause must NOT pick one.
	a := "ses_ed9183a46ffeRiNw2PddpL5dDA"
	b := "ses_ed9183a46ffeRiNw2PddpL5dDB"
	withPhrases(t, a, b)
	got := suggestSessionID("ses_ed9183a46ffeRiNw2PddpL5dD", []string{b, a})
	assert.Contains(t, got, "2 workspace sessions", "the ambiguity must be stated with the count")
	assert.Contains(t, got, testPhrase(a))
	assert.Contains(t, got, testPhrase(b))
	assert.NotContains(t, got, a)
	assert.NotContains(t, got, b)
	assert.NotContains(t, got, "did you mean", "no single-candidate phrasing on a tie")
}

func TestSuggestSessionID_Deterministic(t *testing.T) {
	ids := []string{otherID, "ses_ed9183a46ffeRiNw2PddpL5dDB", incidentID, "ses_ed9183a46ffeRiNw2PddpL5dD"}
	first := suggestSessionID(incidentDropFinal, ids)
	second := suggestSessionID(incidentDropFinal, ids)
	assert.Equal(t, first, second, "same input, same clause")
}

func TestIsSessionNotFoundErr(t *testing.T) {
	// #2190: classification is TYPED (errors.Is on the sentinel the
	// seam declares), not substring — the round-2 audit's rot class.
	// The seam's real verdict carriers classify...
	assert.True(t, isSessionNotFoundErr(&agent.SessionNotFoundError{
		Err: fmt.Errorf("GET /session/x/message: status 404: {\"name\":\"NotFoundError\"}"),
	}), "the loopback arm's declared carrier is the verdict")
	assert.True(t, isSessionNotFoundErr(&agent.SessionNotFoundError{
		Err: fmt.Errorf("POST /session/x/abort returned 404: nope"),
	}), "abort's carrier is the verdict")
	// ...the pi arm's carrier classifies (cross-arm: one sentinel),
	assert.True(t, isSessionNotFoundErr(fmt.Errorf("pi session gone: %w", agent.ErrSessionNotFound)))
	// ...and the reshaped-error pin the issue demands: arbitrary
	// FUTURE text around the sentinel still classifies — the property
	// the substring matcher never had (it broke the day the shape
	// changed).
	assert.True(t, isSessionNotFoundErr(&agent.SessionNotFoundError{
		Err: fmt.Errorf("harness wire v5: session evaporated during gc (code GX-9)"),
	}), "a reshaped error surface must not lose the verdict")
	assert.True(t, isSessionNotFoundErr(fmt.Errorf("failed to rename session (attempt 2): %w",
		&agent.SessionNotFoundError{Err: fmt.Errorf("status 404: whatever")}),
	), "caller re-wrapping must not erase the verdict")

	// Negatives: a 404 status WITHOUT the declared verdict is not one
	// (inference from shape was the rot), and the coincidental
	// substrings the old matcher keyed on no longer classify.
	assert.False(t, isSessionNotFoundErr(&agent.HTTPStatusError{
		Op: "GET /session", Status: http.StatusNotFound, Body: "{\"name\":\"NotFoundError\"}",
	}), "a bare 404 status error is not a verdict — only the declared carrier is")
	assert.False(t, isSessionNotFoundErr(&stubErr{"GET /session/x/message: status 404: {\"name\":\"NotFoundError\"}"}),
		"coincidental 'status 404:' text without the carrier is not a verdict (the retired matcher's key)")
	assert.False(t, isSessionNotFoundErr(&stubErr{"POST /session/x/abort returned 404: nope"}),
		"coincidental 'returned 404:' text without the carrier is not a verdict")
	assert.False(t, isSessionNotFoundErr(&stubErr{"GET /session: status 502: bad gateway"}))
	assert.False(t, isSessionNotFoundErr(&stubErr{"Get \"http://x\": connection refused"}))
	assert.False(t, isSessionNotFoundErr(nil))
}

type stubErr struct{ msg string }

func (e *stubErr) Error() string { return e.msg }

// --- tool-level pins: the incident surfaces ---------------------------------

// withIncidentAgent serves a fake opencode holding the incident session
// (full id only — byte-faithful to the live store) and 404s every
// by-ID probe for ids not in it: the exact resolution behavior the
// caller's mistyped sends hit. Registers through withAgentServer (the
// house pattern — it owns the listener lifecycle via t.Cleanup).
func withIncidentAgent(t *testing.T) {
	t.Helper()
	known := map[string]bool{incidentID: true, otherID: true}
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, pass, ok := r.BasicAuth()
		if !ok || user != "opencode" || pass != mcpTestPassword {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		path := r.URL.Path
		if r.Method == http.MethodGet && path == "/session" {
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{"id": incidentID, "title": "Worker: #1648 mobile viewport fix", "agent": "build", "version": "1.18.15"},
				{"id": otherID, "title": "Worker: #1646 SSE staleness fix", "agent": "build", "version": "1.18.15"},
			})
			return
		}
		if r.Method == http.MethodGet && path == "/session/status" {
			_, _ = w.Write([]byte(`{}`))
			return
		}
		if strings.HasPrefix(path, "/session/") {
			id := strings.Split(strings.TrimPrefix(path, "/session/"), "/")[0]
			if !known[id] {
				w.WriteHeader(http.StatusNotFound)
				_, _ = w.Write([]byte(`{"name":"NotFoundError","data":{"message":"Session not found: ` + id + `"}}`))
				return
			}
			if r.Method == http.MethodGet && strings.HasSuffix(path, "/message") {
				_, _ = w.Write([]byte(`[]`))
				return
			}
			w.WriteHeader(http.StatusOK)
			return
		}
		w.WriteHeader(http.StatusOK)
	})
	withAgentServer(t, handler.ServeHTTP)
}

// The incident class after the retirement (owner decision 2026-12-31):
// a raw full id is no longer an input at all — a mistyped one is REFUSED
// with session_id_format_retired before any resolution. The near-miss
// class lives on in the PHRASE: a phrase with a dropped character must
// fail (no auto-correct — nothing acts on a guess) AND name the live
// session's phrase, never its harness id.

// incidentPhrases installs the replica for the incident sessions and
// returns (the live phrase, its one-char-dropped near miss).
func incidentPhrases(t *testing.T) (live, mistyped string) {
	t.Helper()
	withPhrases(t, incidentID, otherID)
	live = testPhrase(incidentID)
	return live, live[:len(live)-1]
}

// assertPhraseSuggestion pins the near-miss clause shape.
func assertPhraseSuggestion(t *testing.T, err error, live string) {
	t.Helper()
	require.Error(t, err)
	assert.Contains(t, err.Error(), live, "the live near-miss session must be suggested by its phrase")
	assert.Contains(t, err.Error(), "did you mean")
	assert.NotContains(t, err.Error(), incidentID, "the raw harness id is never named")
	assert.NotContains(t, err.Error(), "ses_", "no harness id of any session is named")
}

// TestSendMessage_MistypedID_SuggestsLiveID is THE incident pin, in the
// phrase era: a single-character-dropped phrase must fail AND name the
// live phrase it shadows; a mistyped raw id refuses outright.
func TestSendMessage_MistypedID_SuggestsLiveID(t *testing.T) {
	withIncidentAgent(t)
	live, mistyped := incidentPhrases(t)
	_, err := mcpSendMessage(context.Background(), mcpTestPassword, mistyped, "status ping", otherID)
	require.Error(t, err, "a mistyped phrase must NEVER auto-deliver")
	assert.Contains(t, err.Error(), mistyped, "the failing ref is still named")
	assertPhraseSuggestion(t, err, live)

	_, err = mcpSendMessage(context.Background(), mcpTestPassword, incidentDropMid, "status ping", otherID)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "session_id_format_retired", "a raw (mistyped) full id is a retired input")
}

// TestSendMessage_OriginMistyped_AlsoSuggests: the origin half of the
// by-ID validation gets the same clause (the injected origin is internal
// plumbing — a harness id — so its near miss still ranks on ids, but the
// clause names the phrase).
func TestSendMessage_OriginMistyped_AlsoSuggests(t *testing.T) {
	withIncidentAgent(t)
	live, _ := incidentPhrases(t)
	_, err := mcpSendMessage(context.Background(), mcpTestPassword, live, "hello", incidentDropFinal)
	assertPhraseSuggestion(t, err, live)
}

func TestSessionRead_MistypedID_SuggestsLiveID(t *testing.T) {
	withIncidentAgent(t)
	live, mistyped := incidentPhrases(t)
	_, err := mcpSessionRead(context.Background(), mcpTestPassword, mistyped, 5)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "failed to read session")
	assertPhraseSuggestion(t, err, live)
}

func TestSessionMetadata_MistypedID_SuggestsLiveID(t *testing.T) {
	withIncidentAgent(t)
	live, mistyped := incidentPhrases(t)
	_, err := mcpSessionMetadata(context.Background(), mcpTestPassword, mistyped, "", false, false)
	assertPhraseSuggestion(t, err, live)
}

func TestAbortSession_MistypedID_SuggestsLiveID(t *testing.T) {
	withIncidentAgent(t)
	live, mistyped := incidentPhrases(t)
	_, err := mcpAbortSession(context.Background(), mcpTestPassword, mistyped)
	assertPhraseSuggestion(t, err, live)
}

func TestSessionArchive_MistypedID_SuggestsLiveID(t *testing.T) {
	// Platform answers 404 (index lookup by the mistyped ref); the pod's
	// live list still holds the near session — the clause must ride along.
	platform := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"error":"session not found"}`))
	}))
	defer platform.Close()
	setupPodSessionEnv(t, platform)
	withIncidentAgent(t)
	live, mistyped := incidentPhrases(t)
	_, err := mcpSessionArchive(context.Background(), mcpTestPassword, mistyped, true)
	assertPhraseSuggestion(t, err, live)
}

func TestDeleteSession_MistypedID_SuggestsLiveID(t *testing.T) {
	// Sixth wired surface: delete refuses on the platform 404 (never
	// acts on a guess) and names the live session. No injected session
	// and no busy fallback → the self-delete guard is inert by design.
	platform := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"error":"session not found"}`))
	}))
	defer platform.Close()
	setupPodSessionEnv(t, platform)
	withIncidentAgent(t)
	live, mistyped := incidentPhrases(t)
	_, err := mcpDeleteSession(context.Background(), mcpTestPassword, mistyped, "")
	require.Error(t, err, "a mistyped ref must NEVER delete on a guess")
	assertPhraseSuggestion(t, err, live)
}

func TestRenameSession_MistypedID_SuggestsLiveID(t *testing.T) {
	// Seventh wired surface (r1 finding 1): rename is the same incident
	// class — an id-taking tool whose 404 previously read as a bare
	// failure. Refused either way; the clause names the live session.
	withIncidentAgent(t)
	live, mistyped := incidentPhrases(t)
	_, err := mcpRenameSession(context.Background(), mcpTestPassword, mistyped, "New title")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "failed to rename session")
	assertPhraseSuggestion(t, err, live)
}

func TestCompactIdle_MistypedID_SuggestsLiveID(t *testing.T) {
	// Eighth wired surface (r1 finding 1): the synchronous idle
	// compaction path. Explicit model skips the list-based model
	// resolution so the mistyped ref reaches the summarize 404; the
	// session is idle in the fake (statuses empty).
	withIncidentAgent(t)
	live, mistyped := incidentPhrases(t)
	_, err := mcpCompact(context.Background(), mcpTestPassword, mistyped, "p/text")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "compaction failed")
	assertPhraseSuggestion(t, err, live)
}

// TestSessionSuggestClause_ListFailureStaysSilent: the suggestion fetch
// is best-effort — when the list endpoint itself fails, the failure path
// must degrade to the legacy bare error, never add noise or block.
func TestSessionSuggestClause_ListFailureStaysSilent(t *testing.T) {
	var mu sync.Mutex
	listCalls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/session" {
			mu.Lock()
			listCalls++
			mu.Unlock()
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()
	client := opencode.NewLoopbackClient(srv.URL, mcpTestPassword)
	assert.Empty(t, sessionSuggestClause(context.Background(), client, incidentDropMid))
	assert.Equal(t, 1, listCalls, "exactly one bounded list fetch per suggestion")
}

// TestSessionRead_ServerError_NoSuggestion: only NOT-FOUND gets the
// clause. A 5xx (server trouble, not a typo) must keep the bare error —
// a suggestion there would train callers to ignore real failures (the
// isSessionNotFoundErr guard against an always-match mutation).
func TestSessionRead_ServerError_NoSuggestion(t *testing.T) {
	withAgentServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
	})
	withShortIDStore(t)
	_, err := mcpSessionRead(context.Background(), mcpTestPassword, "amber-falcon-glide", 5)
	require.Error(t, err)
	assert.NotContains(t, err.Error(), "session_id_format_retired")
	assert.NotContains(t, err.Error(), "did you mean", "a 502 is not a typo — no suggestion")
}
