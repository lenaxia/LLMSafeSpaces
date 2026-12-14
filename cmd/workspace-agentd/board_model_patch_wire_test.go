// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

// board_model_patch_wire_test.go — the #2343 delegated-wire pin (the
// issue's third required fix): the agentd's update-epic/update-story
// dispatch forwards its REST body VERBATIM — model rides the wire when
// present, absent fields NEVER ride as empties. The pin asserts the
// CONSTRUCTED WIRE BODY (what the loopback client actually sends on the
// PATCH), not the payload schema — the schema pins alone are why CI
// missed the live drop (issue #2343 "Why CI missed it").
//
// The dispatch arm under test is the real one:
// resolveBoardToolFileArgs (the patchFile merge) → boardWireBody
// (verbatim marshal, identity keys stripped) → the loopback client's
// BoardUpdateEpic/BoardUpdateTask (workspaceID/sessionId stamped) →
// this recording seam's PATCH handler.

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/pkg/agent/opencode"
)

// modelPatchWireSeam records the PATCH body the agentd forwards, one
// recording per path (epics/:id, tasks/:id).
type modelPatchWireSeam struct {
	path   string
	body   []byte
	called int
}

func (s *modelPatchWireSeam) mount(r *gin.Engine) {
	patch := func(c *gin.Context) {
		s.called++
		s.path = c.FullPath()
		b, rerr := io.ReadAll(c.Request.Body)
		if rerr != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "unreadable body"})
			return
		}
		s.body = b
		c.JSON(http.StatusOK, gin.H{"ok": true})
	}
	r.PATCH("/internal/v1/automation/board/epics/:id", patch)
	r.PATCH("/internal/v1/automation/board/tasks/:id", patch)
}

// modelPatchPayloadFile writes one payload file for the dispatch (the
// file-crud cutover: the patch rides a workspace file, never inline).
func modelPatchPayloadFile(t *testing.T, payload string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "payload.json")
	require.NoError(t, os.WriteFile(path, []byte(payload), 0o600))
	return path
}

// wireKeys decodes the captured body into a key set (order-independent
// assertions on the wire shape).
func (s *modelPatchWireSeam) wireKeys(t *testing.T) map[string]any {
	t.Helper()
	var m map[string]any
	require.NoError(t, json.Unmarshal(s.body, &m), "the forwarded body must decode as an object: %s", s.body)
	return m
}

// TestModelPatchWire_CarriesModelVerbatim — a {model}-only patch file
// rides the wire as {"model": "<verbatim>"}: the key PRESENT with the
// caller's exact value, and every absent payload field ABSENT from the
// wire (the delegated body is not a full-replace — the engine's
// patch-safe keeps are the only thing that can ride empty binds, and
// they only ride when the CALLER sent them).
func TestModelPatchWire_CarriesModelVerbatim(t *testing.T) {
	ctx := context.Background()

	t.Run("epic patch rides model verbatim", func(t *testing.T) {
		gin.SetMode(gin.TestMode)
		seam := &modelPatchWireSeam{}
		r := gin.New()
		seam.mount(r)
		srv := httptest.NewServer(r)
		t.Cleanup(srv.Close)
		client := opencode.NewLoopbackClient(srv.URL, "pw")

		resp, err := dispatchBoardManagerTool(ctx, client, "pw", "board_update_epic", map[string]any{
			"epicId":    "epc-torrid-stovepipe-supports",
			"patchFile": modelPatchPayloadFile(t, `{"model":"thekaocloud/glm-5.3"}`),
		}, "sa-token", "ws-1")
		require.NoError(t, err)
		require.Equal(t, http.StatusOK, resp.Status, resp.Body)

		require.Equal(t, 1, seam.called, "the dispatch must reach the epic PATCH route")
		assert.Equal(t, "/internal/v1/automation/board/epics/:id", seam.path)
		keys := seam.wireKeys(t)
		assert.Equal(t, "thekaocloud/glm-5.3", keys["model"],
			"the delegated wire carries the caller's model verbatim — a dropped key here is the #2343 Layer-A shape (issue #2343: assert the WIRE, not the schema)")
		for _, absent := range []string{"title", "outcome", "tags", "wrapUpReview"} {
			assert.NotContains(t, keys, absent,
				"absent payload field %q must never ride the delegated wire as an empty — the PATCH is not a full-replace on the wire", absent)
		}
		assert.Contains(t, keys, "epicId", "the routing ref rides the verbatim args (the dispatch owns the path)")
	})

	t.Run("story patch rides model verbatim", func(t *testing.T) {
		gin.SetMode(gin.TestMode)
		seam := &modelPatchWireSeam{}
		r := gin.New()
		seam.mount(r)
		srv := httptest.NewServer(r)
		t.Cleanup(srv.Close)
		client := opencode.NewLoopbackClient(srv.URL, "pw")

		resp, err := dispatchBoardManagerTool(ctx, client, "pw", "board_update_story", map[string]any{
			"taskId":    "tsk-open-tuxedo-prosper",
			"patchFile": modelPatchPayloadFile(t, `{"model":"thekaocloud/glm-5.3-flash"}`),
		}, "sa-token", "ws-1")
		require.NoError(t, err)
		require.Equal(t, http.StatusOK, resp.Status, resp.Body)

		require.Equal(t, 1, seam.called, "the dispatch must reach the task PATCH route")
		assert.Equal(t, "/internal/v1/automation/board/tasks/:id", seam.path)
		keys := seam.wireKeys(t)
		assert.Equal(t, "thekaocloud/glm-5.3-flash", keys["model"],
			"the delegated wire carries the story's model verbatim (board_update_story → BoardUpdateTask)")
		for _, absent := range []string{"title", "description", "tags", "acceptanceCriteria", "setCriteriaMet"} {
			assert.NotContains(t, keys, absent,
				"absent payload field %q must never ride the delegated wire as an empty", absent)
		}
	})

	t.Run("explicit clear arm rides verbatim", func(t *testing.T) {
		// {"model": ""} is the tri-state's CLEAR value (design 0077
		// §2.4) — the wire must carry the EMPTY STRING verbatim (the
		// engine's clear arm keys on the presence+empty shape; a wire
		// that silently dropped the empty key would strand the clear).
		gin.SetMode(gin.TestMode)
		seam := &modelPatchWireSeam{}
		r := gin.New()
		seam.mount(r)
		srv := httptest.NewServer(r)
		t.Cleanup(srv.Close)
		client := opencode.NewLoopbackClient(srv.URL, "pw")

		resp, err := dispatchBoardManagerTool(ctx, client, "pw", "board_update_epic", map[string]any{
			"epicId":    "epc-torrid-stovepipe-supports",
			"patchFile": modelPatchPayloadFile(t, `{"model":""}`),
		}, "sa-token", "ws-1")
		require.NoError(t, err)
		require.Equal(t, http.StatusOK, resp.Status, resp.Body)

		keys := seam.wireKeys(t)
		require.Contains(t, keys, "model", "the clear arm rides the wire — the KEY must be present")
		assert.Equal(t, "", keys["model"], "the clear value rides verbatim")
	})
}
