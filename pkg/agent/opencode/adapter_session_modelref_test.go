// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package opencode

// adapter_session_modelref_test.go — the #2307 APPLICATION lane's pin
// for the DEDICATED model read (design 0077 §2.3): the Adapter's
// SessionModelRef is the ONLY honest model read. The opencode 2.x
// session ROW's model field is the apply's own landing place (the
// recorded 2.4.5 spec's Session.Info.model — the dedicated read's row
// arm consumes it), but the ADAPTER's row MAPPING deliberately leaves
// Session.Model nil (sessionFromInfoV2's anti-fabrication posture:
// a LIST/row read never fabricates the per-session model), and
// SessionSnapshot carries none at all — so this file holds BOTH sides
// of the contrast on the same 2.x-shaped fixture: the dedicated arm
// answers the model (the row silent here → the transcript floor
// through Client.SessionModelRef's v2 dispatch), the row read answers
// nil. A generation-conditional row field would deaden the re-entry
// no-op test exactly where the fleet is heading — the dedicated arm
// exists precisely because the row read cannot carry this.

import (
	"context"
	"errors"
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/pkg/agent"
	"github.com/lenaxia/llmsafespaces/pkg/session"
)

// TestAdapterSessionModelRef_V2FixtureAnswersModel (§2.3's dedicated
// read): on the 2.x dialect the adapter's SessionModelRef resolves the
// model — the v2 dispatch's transcript floor (the row here is
// model-less, so the assistant message's model{id, providerID}
// attribution answers) — NOT nil. Born-red pre-fix: the
// adapter arm does not exist.
func TestAdapterSessionModelRef_V2FixtureAnswersModel(t *testing.T) {
	f := newV2WireFake(t, true)
	f.respond["GET /api/session/ses_v2"] = func(w http.ResponseWriter, _ string) {
		// The 2.x ROW: the anti-fabrication posture — NO model field
		// (the live-observed row shape sessionFromInfoV2 guards).
		writeJSON(w, http.StatusOK, `{"data":{"id":"ses_v2","title":"board worker","time":{"created":1}}}`)
	}
	f.respond["GET /api/session/ses_v2/message"] = func(w http.ResponseWriter, _ string) {
		// The transcript fold's source: an assistant message carrying
		// the model (the 2.x message shape V2Message decodes).
		writeJSON(w, http.StatusOK, `{"data":[
			{"id":"m1","type":"user","time":{"created":1},"text":"work it"},
			{"id":"m2","type":"assistant","time":{"created":2,"completed":3},"agent":"build","model":{"id":"glm-5.3","providerID":"thekaocloud"},"content":[{"type":"text","text":"on it"}],"finish":"stop"}
		]}`)
	}
	a := adapterAt(t, f)

	ref, err := a.SessionModelRef(context.Background(), "user-1", "ws-1", "ses_v2")
	require.NoError(t, err, "the dedicated read resolves on the 2.x dialect")
	require.NotNil(t, ref, "the 2.x arm answers the model — NOT nil (the anti-fabrication row read is exactly why this seam exists)")
	require.Equal(t, "glm-5.3", ref.ID)
	require.Equal(t, "thekaocloud", ref.Provider)
}

// TestAdapterSessionModelRef_V1FixtureAnswersModel pins the V1 half of
// "BOTH generations": the 1.18.x row carries the model field directly
// (GET /session/:id → model{id, providerID}) and the adapter arm
// surfaces it through Client.SessionModelRef's generation dispatch.
func TestAdapterSessionModelRef_V1FixtureAnswersModel(t *testing.T) {
	f := newV2WireFake(t, false)
	f.respond["GET /session/ses_v1"] = func(w http.ResponseWriter, _ string) {
		// The V1 ROW shape Client.SessionModelRef strictly decodes: the
		// model field at the TOP level (no data wrapper).
		writeJSON(w, http.StatusOK, `{"id":"ses_v1","title":"board worker","model":{"id":"glm-5.3","providerID":"thekaocloud"}}`)
	}
	a := adapterAt(t, f)

	ref, err := a.SessionModelRef(context.Background(), "user-1", "ws-1", "ses_v1")
	require.NoError(t, err)
	require.NotNil(t, ref, "the V1 row's model field answers through the same dedicated arm")
	require.Equal(t, "glm-5.3", ref.ID)
	require.Equal(t, "thekaocloud", ref.Provider)
}

// TestAdapterSessionModelRef_RowReadStaysNil pins the CONTRAST (the
// design's critical §2.3 finding) on the SUPPORTED row shape: the 2.x
// row now CARRIES the model (SessionInfoV2.Model — the recorded 2.4.5
// spec's Session.Info.model, the apply POST's own landing place,
// client_245.go; the row arm of the dedicated read consumes it) and
// the row read (GetSession) STILL deliberately answers Session.Model
// == nil — the anti-fabrication posture: a LIST/row mapping read never
// fabricates or echoes the per-session model, however loudly the row
// itself advertises it. Wiring info.Model into sessionFromInfoV2
// reddens exactly here. GetSession/GetSnapshot must NEVER be sourced
// for the model; the dedicated arm is the only honest read.
func TestAdapterSessionModelRef_RowReadStaysNil(t *testing.T) {
	f := newV2WireFake(t, true)
	f.respond["GET /api/session/ses_v2"] = func(w http.ResponseWriter, _ string) {
		// The 2.x ROW, MODEL-BEARING — the supported post-apply shape
		// (SessionInfoV2.Model, client_245.go: the apply's own landing
		// place). The mapping must STILL leave Session.Model nil.
		writeJSON(w, http.StatusOK, `{"data":{"id":"ses_v2","title":"board worker","time":{"created":1},"model":{"id":"glm-5.3","providerID":"thekaocloud"}}}`)
	}
	f.respond["GET /api/session/ses_v2/message"] = func(w http.ResponseWriter, _ string) {
		writeJSON(w, http.StatusOK, `{"data":[
			{"id":"m2","type":"assistant","time":{"created":2,"completed":3},"model":{"id":"glm-5.3","providerID":"thekaocloud"},"finish":"stop"}
		]}`)
	}
	a := adapterAt(t, f)

	s, err := a.GetSession(context.Background(), "user-1", "ws-1", "ses_v2")
	require.NoError(t, err)
	require.Nil(t, s.Model, "the row itself carries the model (the supported post-apply shape) and the mapping STILL answers nil (sessionFromInfoV2's anti-fabrication posture) — the row read is NOT the model's source; wiring info.Model into sessionFromInfoV2 reddens this pin")
}

// TestAdapterSessionModelRef_NoModelAnswersNil pins the honest-absence
// arm: a transcript with NO assistant model answers (nil, nil) — the
// caller's differing-policy treats nil + a resolved story model as
// differing (the switch fires); the read itself never fabricates.
func TestAdapterSessionModelRef_NoModelAnswersNil(t *testing.T) {
	f := newV2WireFake(t, true)
	f.respond["GET /api/session/ses_v2/message"] = func(w http.ResponseWriter, _ string) {
		writeJSON(w, http.StatusOK, `{"data":[{"id":"m1","type":"user","time":{"created":1},"text":"work it"}]}`)
	}
	a := adapterAt(t, f)

	ref, err := a.SessionModelRef(context.Background(), "user-1", "ws-1", "ses_v2")
	require.NoError(t, err)
	require.Nil(t, ref, "no model in the transcript ⇒ honest absence — never a fabricated ref")
}

// TestClientSessionSetModel_ActorWireVerbatim pins the SEAM arm's wire
// (the spawn apply's opencode leg): the opencodeActor SwitchModel wire
// VERBATIM — POST /api/session/:id/model, {"model":{"id","providerID"}}
// (the providerID key, the pinned ≥ 1.18.15 golden), a bare ref riding
// {"id":<flat>} (opencode resolves the provider).
func TestClientSessionSetModel_ActorWireVerbatim(t *testing.T) {
	c, ts := newSeamV2Client(t, "pw")
	ts.handlers["POST /api/session/ses_s/model"] = func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}
	ctx := context.Background()

	// The wire bodies ride the stub's lastBody capture (the v245 server
	// drains the request before dispatching the handler).
	require.NoError(t, c.SessionSetModel(ctx, "ses_s", agent.ModelRefWire{Provider: "thekaocloud", ID: "glm-5.3"}))
	qualified := string(ts.lastBody)
	require.NoError(t, c.SessionSetModel(ctx, "ses_s", agent.ModelRefWire{ID: "glm-5.3"}))
	bare := string(ts.lastBody)
	require.JSONEq(t, `{"model":{"id":"glm-5.3","providerID":"thekaocloud"}}`, qualified,
		"the qualified ref is the actor's verbatim wire (the providerID key)")
	require.JSONEq(t, `{"model":{"id":"glm-5.3"}}`, bare,
		"the bare ref rides {id:<flat>} — opencode resolves the provider")
}

// TestClientSessionSetModel_RefusalIsTyped pins the arm's failure
// verdict: a harness status refusal surfaces typed (errors.Is
// agent.ErrHTTPStatus) — the node answers model_apply_failed on
// exactly this verdict.
func TestClientSessionSetModel_RefusalIsTyped(t *testing.T) {
	c, ts := newSeamV2Client(t, "pw")
	ts.handlers["POST /api/session/ses_s/model"] = func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}
	err := c.SessionSetModel(context.Background(), "ses_s", agent.ModelRefWire{Provider: "thekaocloud", ID: "glm-5.3"})
	require.Error(t, err)
	require.True(t, errors.Is(err, agent.ErrHTTPStatus), "the refusal is the typed HTTP status verdict: %v", err)
}

// compile-time: the adapter arm satisfies the dedicated-read shape the
// HarnessRouter dispatches (the agent.Adapter contract).
var _ interface {
	SessionModelRef(ctx context.Context, userID, workspaceID, sessionID string) (*session.ModelRef, error)
} = (*Adapter)(nil)
