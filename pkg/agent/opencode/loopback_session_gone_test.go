// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package opencode

import (
	"context"
	"fmt"
	"net/http"
	"testing"

	"github.com/lenaxia/llmsafespaces/pkg/agent"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// --- #2190: the typed session-not-found verdict at the seam boundary -------------
//
// The rot class (round-2 audit): isSessionNotFoundErr classified
// not-found by SUBSTRING ("status 404:") — the same lesson as the
// 429-signature fix: string-matched classification breaks the moment
// an error shape changes. These pins hold the typed contract: the
// loopback seam's session-addressed routes DECLARE the verdict by
// wrapping agent.ErrSessionNotFound (#2190's SessionNotFoundError
// carrier), and classification survives any reshaping of the error's
// surface because errors.Is walks the wrap chain, not the text.

// goneFake serves 404 (wire-shaped body) for every session-addressed
// route and 200 elsewhere — the resolution behavior a mistyped id
// hits. Body phrasings stay byte-faithful to the live wire.
func goneFake() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"name":"NotFoundError","data":{"message":"Session not found"}}`))
	}
}

// goneWithBody serves 404 with an ARBITRARY body — the reshaped-wire
// pin: a future harness version that rewords its error JSON must not
// change the verdict (the pre-fix substring matcher did not care, but
// it also matched 404s that meant other things; the typed verdict is
// exact both ways).
func goneWithBody(body string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(body))
	}
}

// TestLoopback_SessionAddressedRoutes_DeclareGoneVerdict pins the
// classifier's supply side: every session-addressed seam verb that a
// mistyped id reaches answers 404 with agent.ErrSessionNotFound in its
// wrap chain. Each row is a surface the #1663 did-you-mean clause
// (and the ABI compact's CodeNotFound mapping) classifies on.
func TestLoopback_SessionAddressedRoutes_DeclareGoneVerdict(t *testing.T) {
	ctx := context.Background()
	cases := []struct {
		name string
		call func(c *Client) error
	}{
		{"rename", func(c *Client) error { return c.SessionRename(ctx, "ses_gone", "t") }},
		{"send", func(c *Client) error {
			_, err := c.SessionSend(ctx, "ses_gone", "hi", "", nil)
			return err
		}},
		{"summarize", func(c *Client) error { return c.SessionSummarize(ctx, "ses_gone", "p", "m") }},
		{"messages raw", func(c *Client) error {
			_, _, err := c.SessionMessagesRaw(ctx, "ses_gone", 10, "")
			return err
		}},
		{"message count", func(c *Client) error {
			_, err := c.SessionMessageCount(ctx, "ses_gone")
			return err
		}},
		{"context count", func(c *Client) error {
			_, err := c.SessionContextCount(ctx, "ses_gone")
			return err
		}},
		{"abort", func(c *Client) error { return c.Abort(ctx, "ses_gone") }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := newSeamServer(t, goneFake())
			err := tc.call(c)
			require.Error(t, err)
			assert.ErrorIs(t, err, agent.ErrSessionNotFound,
				"the seam must DECLARE the not-found verdict (#2190): %v", err)
		})
	}
}

// TestLoopback_PlatformIndexRoutes_DeclareGoneVerdict pins the
// automation-surface twins: the platform's index lookup 404s the
// mistyped id on session-archive / session-delete, and the seam types
// that verdict too (agentd's archive/delete tools classify on it).
func TestLoopback_PlatformIndexRoutes_DeclareGoneVerdict(t *testing.T) {
	ctx := context.Background()
	c := newSeamServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"error":"session not found"}`))
	})
	for name, call := range map[string]func() error{
		"session archive": func() error { return c.SessionArchive(ctx, "sa", "ws", "ses_gone", true) },
		"platform delete": func() error {
			return c.PlatformSessionDelete(ctx, "sa", "ws", "ses_gone")
		},
	} {
		t.Run(name, func(t *testing.T) {
			err := call()
			require.Error(t, err)
			assert.ErrorIs(t, err, agent.ErrSessionNotFound, "the platform-index 404 IS the id-typo verdict: %v", err)
			assert.ErrorIs(t, err, agent.ErrHTTPStatus, "the status marker survives alongside the verdict (the sentinel's own contract)")
		})
	}
}

// TestLoopback_GoneText_IsByteIdentical pins that declaring the
// verdict does NOT reshape the caller-visible text: every route's
// error string is byte-exact with the pre-#2190 shapes (the pinned
// lexicon agentd's callers and tests render verbatim). The typed
// carrier delegates Error() to the wrapped error for exactly this.
func TestLoopback_GoneText_IsByteIdentical(t *testing.T) {
	ctx := context.Background()
	const body = `{"name":"NotFoundError"}`
	cases := []struct {
		name string
		call func(c *Client) error
		want string
	}{
		{
			"rename",
			func(c *Client) error { return c.SessionRename(ctx, "ses_x", "t") },
			`PATCH /session/ses_x: status 404: ` + body,
		},
		{
			"send",
			func(c *Client) error {
				_, err := c.SessionSend(ctx, "ses_x", "hi", "", nil)
				return err
			},
			`POST /session/ses_x/message: status 404: ` + body,
		},
		{
			"summarize",
			func(c *Client) error { return c.SessionSummarize(ctx, "ses_x", "p", "m") },
			`POST /session/ses_x/summarize: status 404: ` + body,
		},
		{
			"messages raw",
			func(c *Client) error {
				_, _, err := c.SessionMessagesRaw(ctx, "ses_x", 10, "")
				return err
			},
			`GET /session/ses_x/message: status 404: ` + body,
		},
		{
			"context count",
			func(c *Client) error {
				_, err := c.SessionContextCount(ctx, "ses_x")
				return err
			},
			`GET /api/session/ses_x/context: status 404: ` + body,
		},
		{
			"abort",
			func(c *Client) error { return c.Abort(ctx, "ses_x") },
			`POST /session/ses_x/abort returned 404: no session`,
		},
		{
			"session archive",
			func(c *Client) error { return c.SessionArchive(ctx, "sa", "ws", "ses_x", true) },
			`automation API POST /internal/v1/session-archive: status 404: {"error":"session not found"}`,
		},
		{
			"platform delete",
			func(c *Client) error { return c.PlatformSessionDelete(ctx, "sa", "ws", "ses_x") },
			`automation API POST /internal/v1/session-delete: status 404: {"error":"session not found"}`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := newSeamServer(t, func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusNotFound)
				if r.URL.Path == "/session/ses_x/abort" {
					_, _ = w.Write([]byte(`no session`))
					return
				}
				if r.URL.Path == "/internal/v1/session-archive" || r.URL.Path == "/internal/v1/session-delete" {
					_, _ = w.Write([]byte(`{"error":"session not found"}`))
					return
				}
				_, _ = w.Write([]byte(body))
			})
			err := tc.call(c)
			require.Error(t, err)
			assert.EqualError(t, err, tc.want)
		})
	}
}

// TestLoopback_SessionGoneWrappedStillClassifies is the reshaped-error
// pin the issue demands: the verdict must survive BOTH reshapes —
// (a) the wire rewords its 404 body (future harness shape), and
// (b) intermediate layers re-wrap the seam error in their own text
// (agentd's "failed to abort session: %w" chain). Classification is
// errors.Is on the wrap chain, so text changes on either side of the
// boundary change nothing.
func TestLoopback_SessionGoneWrappedStillClassifies(t *testing.T) {
	ctx := context.Background()
	t.Run("reshaped wire body still classifies", func(t *testing.T) {
		// A future wire shape: no "status 404"-adjacent phrasing, no
		// NotFoundError name — the verdict is carried by the type.
		c := newSeamServer(t, goneWithBody(`{"code":"GX-9","message":"session evaporated during gc"}`))
		_, _, err := c.SessionMessagesRaw(ctx, "ses_gone", 10, "")
		require.Error(t, err)
		assert.ErrorIs(t, err, agent.ErrSessionNotFound,
			"a reshaped wire surface must not lose the verdict (the rot the audit named)")
	})
	t.Run("re-wrapped by caller layers still classifies", func(t *testing.T) {
		c := newSeamServer(t, goneFake())
		err := c.SessionRename(ctx, "ses_gone", "t")
		require.Error(t, err)
		reshaped := fmt.Errorf("failed to rename session (attempt 2, harness wire v5): %w", err)
		assert.ErrorIs(t, reshaped, agent.ErrSessionNotFound,
			"intermediate wrapping must not erase the verdict from the chain")
		var carrier *agent.SessionNotFoundError
		assert.ErrorAs(t, reshaped, &carrier, "the carrier stays reachable through the wrap chain")
	})
}

// TestLoopback_NonSession404s_DoNotDeclareGoneVerdict pins the
// boundary discipline (the false-positive class the substring matcher
// could never exclude): a 404 that is NOT a session-addressed verdict
// — the session LIST outage, an automation route that is not the
// archive/delete twin — must not carry the reap sentinel. A list
// outage is not an id-typo verdict (design 0066's 404-class-only
// discipline).
func TestLoopback_NonSession404s_DoNotDeclareGoneVerdict(t *testing.T) {
	ctx := context.Background()
	t.Run("session list 404 is not an id-typo verdict", func(t *testing.T) {
		c := newSeamServer(t, goneFake())
		_, err := c.SessionListRaw(ctx)
		require.Error(t, err)
		assert.NotErrorIs(t, err, agent.ErrSessionNotFound,
			"a list outage must not classify as session-gone (the pre-fix matcher matched this)")
	})
	t.Run("automation 404 outside the twins is not a verdict", func(t *testing.T) {
		c := newSeamServer(t, goneFake())
		_, err := c.TriggerGet(ctx, "sa", "ws", "trig_gone")
		require.Error(t, err)
		assert.NotErrorIs(t, err, agent.ErrSessionNotFound,
			"a trigger lookup 404 is not a session verdict")
	})
	t.Run("exists 404 answers false, not an error", func(t *testing.T) {
		c := newSeamServer(t, goneFake())
		ok, err := c.SessionExists(ctx, "ses_gone")
		require.NoError(t, err)
		assert.False(t, ok)
	})
	t.Run("delete 404 is the idempotent success", func(t *testing.T) {
		c := newSeamServer(t, goneFake())
		assert.NoError(t, c.SessionDelete(ctx, "ses_gone"))
	})
	t.Run("bare status error without the declared verdict never classifies", func(t *testing.T) {
		// The rot the round-2 audit named: inference from shape. A
		// 404 status alone is NOT a verdict — only the declared
		// carrier is.
		bare := &agent.HTTPStatusError{Op: "GET /session", Status: http.StatusNotFound, Body: "nope"}
		assert.NotErrorIs(t, bare, agent.ErrSessionNotFound)
	})
}
