// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package opencode

// model_stamp_pin_test.go — the #2420 class-5 (stillborn-spawn
// re-validation) lane's OPENCODE-LEG stamp pins (design 0080 §3.5, the
// #2416 conversion of the one-off probe procedure into permanent
// behavior). The transcript/model-stamp surface here is the 2.x
// session row's model object (GET /api/session/{id} —
// Session.Info.model): what the harness reports the session BOOTS
// with. The set→read roundtrip is the per-leg half of
// TestPin_MS_SpawnedSessionModelMatchesRowStamp (the agentd-side
// spawn-path pin, cmd/workspace-agentd/model_stamp_pin_test.go): the
// spawn verification reads THIS surface back, so the surface must
// reflect an applied ref exactly, and the seam arm must carry it in
// the seam's wire shape.

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"
	"go.uber.org/zap"

	"github.com/lenaxia/llmsafespaces/pkg/agent"
)

// agentModelWire renders the qualified dispatch ref in the seam's wire
// shape (the ModelRefWire the SessionSetModel arm takes).
func agentModelWire(provider, id string) agent.ModelRefWire {
	return agent.ModelRefWire{Provider: provider, ID: id}
}

// stampStub is the minimal harness twin for the stamp pins: the model
// POST (the actor's pinned /api/session/:id/model route) LANDS the ref
// on the session — the real-harness semantics — and GET
// /api/session/:id reports the session's boot model (the applied ref when one landed,
// the harness default when none did: the born-model-blind shape's
// truth). silentNoop arms the pre-#2347 stillborn shape: the POST is
// ACCEPTED (200) but never lands.
type stampStub struct {
	mu           sync.Mutex
	srv          *httptest.Server
	sessionModel map[string][2]string // session id → {id, providerID}
	silentNoop   bool
	gone         map[string]bool // sessions the harness does NOT know (404 — the real harness's answer for a nonexistent session)
}

func newStampStub(t *testing.T) *stampStub {
	t.Helper()
	s := &stampStub{sessionModel: map[string][2]string{}, gone: map[string]bool{}}
	s.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		defer s.mu.Unlock()
		switch {
		case r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/api/session/") && strings.HasSuffix(r.URL.Path, "/model"):
			sid := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/api/session/"), "/model")
			raw, _ := io.ReadAll(r.Body)
			var body struct {
				Model struct {
					ID         string `json:"id"`
					ProviderID string `json:"providerID"`
				} `json:"model"`
			}
			_ = json.Unmarshal(raw, &body)
			if !s.silentNoop {
				s.sessionModel[sid] = [2]string{body.Model.ID, body.Model.ProviderID}
			}
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{}`))
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/api/session/"):
			rest := strings.TrimPrefix(r.URL.Path, "/api/session/")
			sid, sub, _ := strings.Cut(rest, "/")
			w.Header().Set("Content-Type", "application/json")
			if s.gone[sid] {
				// The harness does not know this session — its real
				// answer is the typed 404 (the gone verdict the client
				// renders as an error, never a synthetic row).
				w.WriteHeader(http.StatusNotFound)
				_, _ = w.Write([]byte(`{"_tag":"SessionNotFoundError","message":"Session not found"}`))
				return
			}
			if sub == "message" {
				// An empty transcript: the stamp rides the row alone.
				_, _ = w.Write([]byte(`{"data":[],"cursor":{"next":null}}`))
				return
			}
			id, pid := "stub-default-model", "stub-provider"
			if m, ok := s.sessionModel[sid]; ok && m[0] != "" {
				id, pid = m[0], m[1]
			}
			// The 2.x session-row shape (Session.Info.model — the
			// apply's landing place; a session with no model carries
			// no model field).
			if m, ok := s.sessionModel[sid]; ok && m[0] == "" {
				_, _ = w.Write([]byte(`{"data":{"id":"` + sid + `","title":"","time":{"created":1,"updated":1}}}`))
				return
			}
			_, _ = w.Write([]byte(`{"data":{"id":"` + sid + `","title":"","time":{"created":1,"updated":1},"model":{"id":"` + id + `","providerID":"` + pid + `"}}}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(s.srv.Close)
	return s
}

// TestPin_MS_Opencode_StampSurfaceReflectsTheAppliedModel pins the
// set→read consistency the spawn path's stamp verification stands on:
// SessionSetModel (the actor's pinned providerID-keyed wire) lands the
// ref, and the stamp surface (GET /api/session/{id} — the harness's own
// boot-model answer) reports the APPLIED ref afterwards — never the
// harness default, never a silent fallback. Born-red against the
// silent-noop shape: the apply accepted but never landing leaves the
// boot default on the surface — exactly what the agentd-side spawn
// verification refuses.
func TestPin_MS_Opencode_StampSurfaceReflectsTheAppliedModel(t *testing.T) {
	s := newStampStub(t)
	c := NewClient(s.srv.URL, "pw", zap.NewNop())
	ctx := context.Background()

	// The unmodeled boot default (the surface has a truth even before
	// any apply).
	before, err := c.SessionModelRef(ctx, "ses_1")
	require.NoError(t, err)
	require.NotNil(t, before, "the harness default is the boot truth")
	require.Equal(t, "stub-default-model", before.ID)

	// Apply the tier-applied ref (the qualified shape the board's
	// tier-applied stamp always carries).
	require.NoError(t, c.SessionSetModel(ctx, "ses_1",
		agentModelWire("thekaocloud", "glm-5.3")))

	// The stamp surface reflects the APPLIED ref — both halves, exactly.
	after, err := c.SessionModelRef(ctx, "ses_1")
	require.NoError(t, err)
	require.NotNil(t, after, "the stamp surface reports NO model after an applied ref — the born-model-blind shape is a verdict, never a pass")
	require.Equal(t, "glm-5.3", after.ID)
	require.Equal(t, "thekaocloud", after.Provider)

	// The silent-noop shape (the pre-#2347 stillborn shape at the
	// surface level): the POST accepted, the ref never lands. A FRESH
	// session isolates the shape — the apply answers 200 while the
	// surface keeps the BOOT DEFAULT (never the dispatched ref): the
	// exact mismatch the spawn verification refuses (pinned at
	// cmd/workspace-agentd/model_stamp_pin_test.go).
	s.mu.Lock()
	s.silentNoop = true
	s.mu.Unlock()
	require.NoError(t, c.SessionSetModel(ctx, "ses_fresh", agentModelWire("thekaocloud", "glm-5.3")))
	surface, err := c.SessionModelRef(ctx, "ses_fresh")
	require.NoError(t, err)
	require.NotNil(t, surface)
	require.NotEqual(t, "glm-5.3", surface.ID,
		"a silently-no-opped apply leaves the boot default on the stamp surface — the shape the spawn verification refuses")
	require.Equal(t, "stub-default-model", surface.ID,
		"the no-op's surface truth is the harness default, not the dispatched ref")
}

// TestPin_MS_Opencode_SeamStampArm_CarriesTheSurfaceTruth pins the
// seam's stamp read-back arm (agent.SeamClient.SessionModelStamp — the
// spawn verification's per-leg read): the applied truth in the seam
// wire shape ({id, providerID}), a session with NO model answering
// (nil, nil) — the caller's verdict, never a fabricated ref — and a
// gone session failing typed.
func TestPin_MS_Opencode_SeamStampArm_CarriesTheSurfaceTruth(t *testing.T) {
	s := newStampStub(t)
	c := NewClient(s.srv.URL, "pw", zap.NewNop())
	ctx := context.Background()

	require.NoError(t, c.SessionSetModel(ctx, "ses_1", agentModelWire("thekaocloud", "glm-5.3")))
	stamp, err := c.SessionModelStamp(ctx, "ses_1")
	require.NoError(t, err)
	require.NotNil(t, stamp, "the applied ref reads back — never a silent nil")
	require.Equal(t, "glm-5.3", stamp.ID)
	require.Equal(t, "thekaocloud", stamp.ProviderID, "the seam shape carries the providerID key")

	// A session the harness reports unmodeled answers (nil, nil) — the
	// caller refuses it (the born-model-blind shape is a verdict).
	s.mu.Lock()
	s.sessionModel["ses_none"] = [2]string{"", ""}
	s.mu.Unlock()
	nilStamp, err := c.SessionModelStamp(ctx, "ses_none")
	require.NoError(t, err)
	require.Nil(t, nilStamp, "no model is (nil, nil) — never a fabricated ref")

	// A session the harness does not know fails typed (the HTTP status
	// verdict) — an unvalidatable read is never a pass.
	s.mu.Lock()
	s.gone["ses_unknown"] = true
	s.mu.Unlock()
	_, err = c.SessionModelStamp(ctx, "ses_unknown")
	require.Error(t, err, "a gone session's stamp read is an error, never a silent nil")
}
