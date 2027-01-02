// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package opencode

// session_modelref_v2_row_test.go — the DEDICATED model read's 2.x ROW
// arm (review round 0's finding, v2-fresh-spawn-stamp-nil-refusal): on
// the supported opencode 2.x generation the pre-charter session is
// transcript-empty BY CONSTRUCTION, so the transcript-only fold
// answered (nil, nil) and every fresh modeled spawn's stamp
// verification refused — the tier-applied stamp structurally unable to
// flow. The fix is the row surface the recorded 2.4.5 spec itself
// carries (Session.Info.model — the apply POST's own landing place,
// GET /api/session/:id): the fold reads the ROW first, the transcript
// attribution stays the floor, and both-silent stays the honest (nil,
// nil) the caller refuses. The row arm is an EXTENSION of the surfaces
// — never a mask: a row read failure or a model-less row falls through
// to the transcript, and the adapter's row MAPPING still leaves
// Session.Model nil (sessionFromInfoV2's anti-fabrication posture is
// untouched — pinned by TestAdapterSessionModelRef_RowReadStaysNil).
//
// Born-red: on the pre-fix source the row-arm pins RED (the fold never
// consulted GET /api/session/:id); the floor pins are the guards that
// must SURVIVE the fix.

import (
	"context"
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"
)

// TestClientSessionModelRef_V2RowArm_AnswersPreCharter — THE fix pin:
// a 2.x row carrying the model field (the apply landed — the recorded
// 2.4.5 Session.Info.model shape) over an EMPTY transcript answers the
// ref. Pre-fix this read the transcript only and answered nil.
func TestClientSessionModelRef_V2RowArm_AnswersPreCharter(t *testing.T) {
	f := newV2WireFake(t, true)
	f.respond["GET /api/session/ses_v2"] = func(w http.ResponseWriter, _ string) {
		// The 2.x ROW post-apply: the model field the apply POST wrote
		// (the recorded 2.4.5 spec's Session.Info.model — Model.Ref).
		writeJSON(w, http.StatusOK, `{"data":{"id":"ses_v2","title":"board worker","time":{"created":1},"model":{"id":"glm-5.3","providerID":"thekaocloud"}}}`)
	}
	f.respond["GET /api/session/ses_v2/message"] = func(w http.ResponseWriter, _ string) {
		// The fresh spawn's store: EMPTY pre-charter, by construction.
		writeJSON(w, http.StatusOK, `{"data":[]}`)
	}
	a := adapterAt(t, f)

	ref, err := a.SessionModelRef(context.Background(), "user-1", "ws-1", "ses_v2")
	require.NoError(t, err, "the dedicated read resolves on the 2.x row arm")
	require.NotNil(t, ref, "the row's model field answers PRE-charter over an empty transcript — the fresh-spawn stamp surface (the born-red shape answered nil)")
	require.Equal(t, "glm-5.3", ref.ID)
	require.Equal(t, "thekaocloud", ref.Provider)
}

// TestClientSessionModelRef_V2RowArm_FloorSurvives — the row arm
// extends the surfaces, never masks one: a model-less row (the
// anti-fabrication fixture's older-row shape) falls through to the
// transcript attribution, which still answers.
func TestClientSessionModelRef_V2RowArm_FloorSurvives(t *testing.T) {
	f := newV2WireFake(t, true)
	f.respond["GET /api/session/ses_v2"] = func(w http.ResponseWriter, _ string) {
		// The row WITHOUT the model field (the recorded fresh-row
		// shape) — the fold must fall through, not answer nil from the
		// row arm.
		writeJSON(w, http.StatusOK, `{"data":{"id":"ses_v2","title":"board worker","time":{"created":1}}}`)
	}
	f.respond["GET /api/session/ses_v2/message"] = func(w http.ResponseWriter, _ string) {
		writeJSON(w, http.StatusOK, `{"data":[
			{"id":"m2","type":"assistant","time":{"created":2,"completed":3},"model":{"id":"glm-5.3","providerID":"thekaocloud"},"finish":"stop"}
		]}`)
	}
	a := adapterAt(t, f)

	ref, err := a.SessionModelRef(context.Background(), "user-1", "ws-1", "ses_v2")
	require.NoError(t, err)
	require.NotNil(t, ref, "a model-less row falls to the transcript floor — the row arm never masks a transcript answer")
	require.Equal(t, "glm-5.3", ref.ID)
	require.Equal(t, "thekaocloud", ref.Provider)
}

// TestClientSessionModelRef_V2RowArm_RowFailureFallsThrough — a row
// READ FAILURE is not a verdict: the transcript attribution still
// answers (the probe surfaces fail independently).
func TestClientSessionModelRef_V2RowArm_RowFailureFallsThrough(t *testing.T) {
	f := newV2WireFake(t, true)
	f.respond["GET /api/session/ses_v2"] = func(w http.ResponseWriter, _ string) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`{"error":"row read failed"}`))
	}
	f.respond["GET /api/session/ses_v2/message"] = func(w http.ResponseWriter, _ string) {
		writeJSON(w, http.StatusOK, `{"data":[
			{"id":"m2","type":"assistant","time":{"created":2,"completed":3},"model":{"id":"glm-5.3","providerID":"thekaocloud"},"finish":"stop"}
		]}`)
	}
	a := adapterAt(t, f)

	ref, err := a.SessionModelRef(context.Background(), "user-1", "ws-1", "ses_v2")
	require.NoError(t, err, "the row read failure degrades to the transcript fold")
	require.NotNil(t, ref, "the transcript attribution answers past an unreadable row")
	require.Equal(t, "glm-5.3", ref.ID)
}

// TestClientSessionModelRef_V2RowArm_BothSilentAnswersNil — the honest
// absence: no row model and no transcript attribution answers (nil,
// nil) — the caller's stamp verification refuses it (never a
// fabricated ref, never a fabricated pass).
func TestClientSessionModelRef_V2RowArm_BothSilentAnswersNil(t *testing.T) {
	f := newV2WireFake(t, true)
	f.respond["GET /api/session/ses_v2"] = func(w http.ResponseWriter, _ string) {
		writeJSON(w, http.StatusOK, `{"data":{"id":"ses_v2","title":"board worker","time":{"created":1}}}`)
	}
	f.respond["GET /api/session/ses_v2/message"] = func(w http.ResponseWriter, _ string) {
		writeJSON(w, http.StatusOK, `{"data":[]}`)
	}
	a := adapterAt(t, f)

	ref, err := a.SessionModelRef(context.Background(), "user-1", "ws-1", "ses_v2")
	require.NoError(t, err)
	require.Nil(t, ref, "both surfaces silent ⇒ honest absence — never a fabricated ref")
}

// TestSeamV2_SessionModelStamp_RowAnswersFreshSpawn — the SEAM-level
// form of the review finding: the stamp read-back (SessionModelStamp —
// what cmd/workspace-agentd's spawn-path verification consumes) on a
// V2-latched client over an EMPTY message store answers the row's
// model, not (nil, nil). The reviewer's empirical pre-fix shape:
// stamp=<nil> err=<nil> against exactly this surface.
func TestSeamV2_SessionModelStamp_RowAnswersFreshSpawn(t *testing.T) {
	c, ts := newSeamV2Client(t, "pw")
	ts.handlers["GET /api/session/ses_s"] = func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":{"id":"ses_s","title":"board worker","time":{"created":1},"model":{"id":"glm-5.3","providerID":"thekaocloud"}}}`))
	}
	ts.handlers["GET /api/session/ses_s/message"] = func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[]}`))
	}

	stamp, err := c.SessionModelStamp(context.Background(), "ses_s")
	require.NoError(t, err)
	require.NotNil(t, stamp, "the row surface answers the stamp pre-charter (the born-red shape answered nil, nil)")
	require.Equal(t, "glm-5.3", stamp.ID)
	require.Equal(t, "thekaocloud", stamp.ProviderID)
}
