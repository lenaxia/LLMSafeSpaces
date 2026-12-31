// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package mcp

// phrase_ids_test.go — #1816 platform-MCP phrase pins: the SDK MCP
// server's session surfaces emit phrases, accept phrase refs without
// the contract-stream timeout burn (the resolved-ref bridge), never leak
// the harness id in question results, and REFUSE full/hashed session id
// inputs with session_id_format_retired (owner decision 2026-12-31).

import (
	"context"
	"encoding/json"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	abiv1 "github.com/lenaxia/llmsafespaces/pkg/abi/v1"
	"github.com/lenaxia/llmsafespaces/pkg/types"
)

// ===== session_create: degraded window carries the marker (#1816 G1) =====

func TestSessionCreate_MintedPathCarriesNoMarker(t *testing.T) {
	h, mockClient := newTestHandlers()
	ctx := context.Background()

	mockClient.On("CreateSession", ctx, "ws-1").Return(&SessionResp{
		ID: "amber-falcon-glides",
	}, nil)

	result, err := h.sessionCreate(ctx, makeReq("session_create", map[string]any{"workspace_id": "ws-1"}))
	require.NoError(t, err)
	assert.False(t, result.IsError)

	text := result.Content[0].(mcp.TextContent).Text
	assert.Contains(t, text, "amber-falcon-glides")
	assert.NotContains(t, text, "session_id_deprecated")
	assert.NotContains(t, text, "DEPRECATED")
	mockClient.AssertExpectations(t)
}

// ===== session_message/session_history: retired input forms are refused =====

// TestSessionTools_RetiredInputFormsAreRefused: a full opencode id, a pi
// dashless UUID and a #1745 hashed short id are refused with the typed
// session_id_format_retired error naming the phrase — and never reach
// the client (the mock carries no expectation: a call would panic).
func TestSessionTools_RetiredInputFormsAreRefused(t *testing.T) {
	for _, ref := range []string{"ses_fulllegacyid1234567890ab", "0123456789abcdef0123456789abcdef", "oc-ab12cd34"} {
		h, mockClient := newTestHandlers()
		ctx := context.Background()
		for _, tc := range []struct {
			name string
			call func() (*mcp.CallToolResult, error)
		}{
			{"session_message", func() (*mcp.CallToolResult, error) {
				return h.sessionMessage(ctx, makeReq("session_message", map[string]any{
					"workspace_id": "ws-1", "session_id": ref, "message": "hello",
				}))
			}},
			{"session_history", func() (*mcp.CallToolResult, error) {
				return h.sessionHistory(ctx, makeReq("session_history", map[string]any{
					"workspace_id": "ws-1", "session_id": ref,
				}))
			}},
		} {
			result, err := tc.call()
			require.NoError(t, err)
			require.True(t, result.IsError, "%s(%s) must refuse", tc.name, ref)
			require.Len(t, result.Content, 1)
			text := result.Content[0].(mcp.TextContent).Text
			assert.Contains(t, text, "session_id_format_retired", "%s(%s)", tc.name, ref)
			assert.Contains(t, text, "3-word phrase")
			assert.NotContains(t, text, ref, "the retired value is never echoed")
		}
		mockClient.AssertExpectations(t)
	}
}

// TestSessionTools_SchemaCarriesNoDeprecationWindow: the tool schemas
// no longer advertise the one-release full-id window.
func TestSessionTools_SchemaCarriesNoDeprecationWindow(t *testing.T) {
	for _, tool := range []mcp.Tool{sessionMessageTool, sessionHistoryTool} {
		raw, err := json.Marshal(tool)
		require.NoError(t, err)
		assert.NotContains(t, string(raw), "one release")
		assert.NotContains(t, string(raw), "deprecated")
		assert.Contains(t, string(raw), "session_id_format_retired")
	}
}

func TestSessionMessage_PhraseInputCarriesNoNotice(t *testing.T) {
	h, mockClient := newTestHandlers()
	ctx := context.Background()

	mockClient.On("SendMessage", ctx, "ws-1", "amber-falcon-glides", "hello", 300*time.Second).
		Return("Hello!", nil)

	result, err := h.sessionMessage(ctx, makeReq("session_message", map[string]any{
		"workspace_id": "ws-1",
		"session_id":   "amber-falcon-glides",
		"message":      "hello",
	}))
	require.NoError(t, err)
	assert.False(t, result.IsError)
	require.Len(t, result.Content, 1, "a phrase input carries NO notice block")
	mockClient.AssertExpectations(t)
}

// ===== HTTPClient: phrase targets match the contract stream via the resolved id =====

// TestHTTPClient_SendMessage_PhraseTargetMatchesStreamOnResolvedID pins the
// #1816 resolved-id bridge: the API tells the caller which canonical id the
// phrase mapped to (X-Session-Ref-Resolved on the prompt response), and the
// stream wait matches THAT id — a phrase-addressed send completes from live
// frames instead of burning the whole timeout and falling back to history.
func TestHTTPClient_SendMessage_PhraseTargetMatchesStreamOnResolvedID(t *testing.T) {
	const canonical = "ses_canonical_aaa"
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/workspaces/ws-1/sessions/amber-falcon-glides/prompt", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Session-Ref-Resolved", canonical)
		w.WriteHeader(http.StatusAccepted)
	})
	mux.HandleFunc("/api/v1/workspaces/ws-1/contract-events", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		flusher := w.(http.Flusher)
		writeContractFrame(t, w, snapshotFrame(1, sessionSnap(canonical, abiv1.SessionStatus_SESSION_STATUS_BUSY)))
		flusher.Flush()
		writeContractFrame(t, w, eventFrame(2, deltaEvent(canonical, "live ")))
		flusher.Flush()
		writeContractFrame(t, w, eventFrame(3, deltaEvent(canonical, "text")))
		flusher.Flush()
		writeContractFrame(t, w, eventFrame(4, statusEvent(canonical, abiv1.SessionStatus_SESSION_STATUS_IDLE)))
		flusher.Flush()
	})
	// The history fallback 404s: with the bridge, it must never be reached.
	mux.HandleFunc("/api/v1/workspaces/ws-1/sessions/amber-falcon-glides/message", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	})

	client, ts := newTestHTTPClient(mux)
	defer ts.Close()

	start := time.Now()
	resp, err := client.SendMessage(context.Background(), "ws-1", "amber-falcon-glides", "hi", 3*time.Second)
	require.NoError(t, err)
	assert.Equal(t, "live text", resp, "the response must come from live stream frames")
	assert.Less(t, time.Since(start), 2*time.Second,
		"a phrase-targeted send must complete from the stream, not the timeout+fallback")
}

// TestHTTPClient_SendMessage_QuestionResultRewritesSessionID: the pending-input
// question result must carry the CALLER-FACING id (the phrase), never the
// harness id the ABI frame carries (#1816 G3).
func TestHTTPClient_SendMessage_QuestionResultRewritesSessionID(t *testing.T) {
	const canonical = "ses_canonical_bbb"
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/workspaces/ws-1/sessions/amber-falcon-glides/prompt", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Session-Ref-Resolved", canonical)
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("/api/v1/workspaces/ws-1/contract-events", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		flusher := w.(http.Flusher)
		writeContractFrame(t, w, snapshotFrame(1, sessionSnap(canonical, abiv1.SessionStatus_SESSION_STATUS_BUSY)))
		flusher.Flush()
		evt := &abiv1.Event{
			Type:      abiv1.EventType_EVENT_TYPE_INPUT_REQUEST,
			SessionId: canonical,
			Input: &abiv1.InputRequest{
				Id:        "que_123",
				SessionId: canonical,
				Kind:      abiv1.InputKind_INPUT_KIND_QUESTION,
				Question:  "Continue?",
			},
		}
		writeContractFrame(t, w, eventFrame(2, evt))
		flusher.Flush()
		<-r.Context().Done()
	})
	mux.HandleFunc("/api/v1/workspaces/ws-1/sessions/amber-falcon-glides/message", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	})

	client, ts := newTestHTTPClient(mux)
	defer ts.Close()

	resp, err := client.SendMessage(context.Background(), "ws-1", "amber-falcon-glides", "hi", 3*time.Second)
	require.NoError(t, err)
	assert.NotContains(t, resp, canonical, "the harness id must not leak into the question result")
	assert.Contains(t, resp, "que_123")
	assert.Contains(t, resp, "amber-falcon-glides",
		"the question result carries the caller-facing phrase")
}

// ===== §2 notice parity on ERROR results (review r1 finding 2) =====

// TestSessionRefResolvedHeaderConstantShared pins the seam the bridge
// joins on: the middleware (api) and the platform MCP client (pkg/mcp)
// MUST agree on the exact header literal — a rename on either side
// silently re-breaks phrase sends. The constant lives in pkg/types so
// both sides import ONE definition (review r1 finding 1).
func TestSessionRefResolvedHeaderConstantShared(t *testing.T) {
	assert.Equal(t, "X-Session-Ref-Resolved", types.HeaderSessionRefResolved)
}

// ===== post-#1824: phrase-keyed frames (refreshed pods) =====================

// TestHTTPClient_SendMessage_PhraseKeyedFramesMatchCallerRef pins the
// post-#1824 contract-stream shape at THIS client: refreshed pods emit
// frames keyed by the PHRASE (session_id = phrase, harness additive as
// internal_session_id). The client must match the frame stream on the
// CALLER-FACING phrase — not only the bridge-resolved harness id
// (matching the harness alone would burn the whole budget again on
// refreshed pods: the inversion of the pre-#1824 bug).
func TestHTTPClient_SendMessage_PhraseKeyedFramesMatchCallerRef(t *testing.T) {
	const canonical = "ses_refreshed_pod_id"
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/workspaces/ws-1/sessions/amber-falcon-glides/prompt", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set(types.HeaderSessionRefResolved, canonical)
		w.WriteHeader(http.StatusAccepted)
	})
	mux.HandleFunc("/api/v1/workspaces/ws-1/contract-events", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		flusher := w.(http.Flusher)
		// #1824 shape: phrase-keyed rows/events, harness ADDITIVE.
		writeContractFrame(t, w, snapshotFrame(1, &abiv1.SessionSnapshot{
			SessionId:         "amber-falcon-glides",
			InternalSessionId: canonical,
			Status:            abiv1.SessionStatus_SESSION_STATUS_BUSY,
		}))
		flusher.Flush()
		evt := &abiv1.Event{
			Type:              abiv1.EventType_EVENT_TYPE_PART_DELTA,
			SessionId:         "amber-falcon-glides",
			InternalSessionId: canonical,
			Delta:             "refreshed ",
		}
		writeContractFrame(t, w, eventFrame(2, evt))
		flusher.Flush()
		evt2 := &abiv1.Event{
			Type:              abiv1.EventType_EVENT_TYPE_SESSION_STATUS,
			SessionId:         "amber-falcon-glides",
			InternalSessionId: canonical,
			Status:            abiv1.SessionStatus_SESSION_STATUS_IDLE,
		}
		writeContractFrame(t, w, eventFrame(3, evt2))
		flusher.Flush()
	})
	mux.HandleFunc("/api/v1/workspaces/ws-1/sessions/amber-falcon-glides/message", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	})

	client, ts := newTestHTTPClient(mux)
	defer ts.Close()

	start := time.Now()
	resp, err := client.SendMessage(context.Background(), "ws-1", "amber-falcon-glides", "hi", 3*time.Second)
	require.NoError(t, err)
	assert.Equal(t, "refreshed ", resp)
	assert.Less(t, time.Since(start), 2*time.Second,
		"phrase-keyed frames (refreshed pods) must match — not burn the budget")
}

// TestHTTPClient_SendMessage_CallerRefOnlyMatch (r3 missing-test 1):
// the bridge header RESOLVES the canonical harness id (a = harness),
// the frames are phrase-keyed, and the additive internal id belongs to
// a DIFFERENT session — the CALLER-REF key (b) is the ONLY possible
// match. This is the exact branch the r3 review proved unexercised
// (the r2 fixtures all carried internalSessionId == canonical, so the
// additive leg carried them; and a no-header fixture collapses a == b,
// which the r3 first draft of this pin got wrong the same way).
func TestHTTPClient_SendMessage_CallerRefOnlyMatch(t *testing.T) {
	mux := http.NewServeMux()
	// The header resolves a canonical id DIFFERENT from the frame keys.
	mux.HandleFunc("/api/v1/workspaces/ws-1/sessions/amber-falcon-glides/prompt", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set(types.HeaderSessionRefResolved, "ses_resolved_canonical")
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("/api/v1/workspaces/ws-1/contract-events", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		flusher := w.(http.Flusher)
		writeContractFrame(t, w, snapshotFrame(1, &abiv1.SessionSnapshot{
			SessionId:         "amber-falcon-glides",
			InternalSessionId: "ses_SOMEONE_ELSE_ENTIRELY", // non-matching additive
			Status:            abiv1.SessionStatus_SESSION_STATUS_BUSY,
		}))
		flusher.Flush()
		evt := &abiv1.Event{
			Type:              abiv1.EventType_EVENT_TYPE_PART_DELTA,
			SessionId:         "amber-falcon-glides",
			InternalSessionId: "ses_SOMEONE_ELSE_ENTIRELY",
			Delta:             "caller-ref",
		}
		writeContractFrame(t, w, eventFrame(2, evt))
		flusher.Flush()
		idle := &abiv1.Event{
			Type:              abiv1.EventType_EVENT_TYPE_SESSION_STATUS,
			SessionId:         "amber-falcon-glides",
			InternalSessionId: "ses_SOMEONE_ELSE_ENTIRELY",
			Status:            abiv1.SessionStatus_SESSION_STATUS_IDLE,
		}
		writeContractFrame(t, w, eventFrame(3, idle))
		flusher.Flush()
	})
	mux.HandleFunc("/api/v1/workspaces/ws-1/sessions/amber-falcon-glides/message", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	})

	client, ts := newTestHTTPClient(mux)
	defer ts.Close()

	start := time.Now()
	resp, err := client.SendMessage(context.Background(), "ws-1", "amber-falcon-glides", "hi", 3*time.Second)
	require.NoError(t, err)
	assert.Equal(t, "caller-ref", resp)
	assert.Less(t, time.Since(start), 2*time.Second,
		"the caller-ref key alone must complete the wait when the resolved id and the additive id both miss")
}

// TestHTTPClient_SendMessage_PhraseKeyedForeignFrameIgnored (r3
// missing-test 2): a phrase-keyed/additive frame for a DIFFERENT
// session must never bleed into this call — the dual-key widening
// must not over-match in the phrase space.
func TestHTTPClient_SendMessage_PhraseKeyedForeignFrameIgnored(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/workspaces/ws-1/sessions/amber-falcon-glides/prompt", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set(types.HeaderSessionRefResolved, "ses_canonical_mine")
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("/api/v1/workspaces/ws-1/contract-events", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		flusher := w.(http.Flusher)
		writeContractFrame(t, w, snapshotFrame(1,
			sessionSnap("ses_canonical_mine", abiv1.SessionStatus_SESSION_STATUS_BUSY),
			&abiv1.SessionSnapshot{
				SessionId:         "quiet-marmot-glints", // a DIFFERENT session, phrase-keyed
				InternalSessionId: "ses_someone_else",
				Status:            abiv1.SessionStatus_SESSION_STATUS_BUSY,
			}))
		flusher.Flush()
		foreign := &abiv1.Event{
			Type:              abiv1.EventType_EVENT_TYPE_PART_DELTA,
			SessionId:         "quiet-marmot-glints",
			InternalSessionId: "ses_someone_else",
			Delta:             "foreign text",
		}
		writeContractFrame(t, w, eventFrame(2, foreign))
		flusher.Flush()
		mine := &abiv1.Event{
			Type:      abiv1.EventType_EVENT_TYPE_PART_DELTA,
			SessionId: "ses_canonical_mine",
			Delta:     "mine",
		}
		writeContractFrame(t, w, eventFrame(3, mine))
		flusher.Flush()
		idle := &abiv1.Event{
			Type:      abiv1.EventType_EVENT_TYPE_SESSION_STATUS,
			SessionId: "ses_canonical_mine",
			Status:    abiv1.SessionStatus_SESSION_STATUS_IDLE,
		}
		writeContractFrame(t, w, eventFrame(4, idle))
		flusher.Flush()
	})

	client, ts := newTestHTTPClient(mux)
	defer ts.Close()

	resp, err := client.SendMessage(context.Background(), "ws-1", "amber-falcon-glides", "hi", 5*time.Second)
	require.NoError(t, err)
	assert.Equal(t, "mine", resp)
	assert.NotContains(t, resp, "foreign", "a phrase-keyed foreign frame must not bleed in")
}

// TestHTTPClient_SendMessage_MixedCasePhraseNoHeaderMatchesFrames (r4
// F1): the caller-ref key must be case-INSENSITIVE for phrase-form
// refs — phrases are case-insensitive by ruling and the tool
// descriptions advertise it. Mixed-fleet regime: NO bridge header (an
// API predating it), phrase-keyed frames, title-cased caller input.
func TestHTTPClient_SendMessage_MixedCasePhraseNoHeaderMatchesFrames(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/workspaces/ws-1/sessions/Amber-Falcon-Glides/prompt", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent) // no X-Session-Ref-Resolved: mixed fleet
	})
	mux.HandleFunc("/api/v1/workspaces/ws-1/contract-events", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		flusher := w.(http.Flusher)
		writeContractFrame(t, w, snapshotFrame(1, &abiv1.SessionSnapshot{
			SessionId: "amber-falcon-glides", // lowercase on the wire
			Status:    abiv1.SessionStatus_SESSION_STATUS_BUSY,
		}))
		flusher.Flush()
		writeContractFrame(t, w, eventFrame(2, &abiv1.Event{
			Type:      abiv1.EventType_EVENT_TYPE_PART_DELTA,
			SessionId: "amber-falcon-glides",
			Delta:     "folded",
		}))
		flusher.Flush()
		writeContractFrame(t, w, eventFrame(3, &abiv1.Event{
			Type:      abiv1.EventType_EVENT_TYPE_SESSION_STATUS,
			SessionId: "amber-falcon-glides",
			Status:    abiv1.SessionStatus_SESSION_STATUS_IDLE,
		}))
		flusher.Flush()
	})
	mux.HandleFunc("/api/v1/workspaces/ws-1/sessions/Amber-Falcon-Glides/message", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	})

	client, ts := newTestHTTPClient(mux)
	defer ts.Close()

	start := time.Now()
	resp, err := client.SendMessage(context.Background(), "ws-1", "Amber-Falcon-Glides", "hi", 3*time.Second)
	require.NoError(t, err)
	assert.Equal(t, "folded", resp)
	assert.Less(t, time.Since(start), 2*time.Second,
		"a title-cased phrase must match lowercase phrase-keyed frames (case-insensitive phrase space)")
}

// TestHTTPClient_SendMessage_PhraseKeyedPermissionAutoApproves (r4
// missing-test 2): the headless permission auto-approve branch fires
// under the PHRASE-KEYED/additive frame shape (it was only exercised
// under harness-keyed fixtures) — the reply POST must carry the input
// request's own id.
func TestHTTPClient_SendMessage_PhraseKeyedPermissionAutoApproves(t *testing.T) {
	const canonical = "ses_perm_canonical"
	// r5: the reply lands on the SSE-serving goroutine's sibling (the
	// auto-approve POST rides replyCtx) — synchronized access, the
	// full-suite -race job must stay deterministic.
	var replied atomic.Value
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/workspaces/ws-1/sessions/amber-falcon-glides/prompt", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set(types.HeaderSessionRefResolved, canonical)
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("/api/v1/workspaces/ws-1/contract-events", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		flusher := w.(http.Flusher)
		writeContractFrame(t, w, snapshotFrame(1, &abiv1.SessionSnapshot{
			SessionId:         "amber-falcon-glides",
			InternalSessionId: canonical,
			Status:            abiv1.SessionStatus_SESSION_STATUS_BUSY,
		}))
		flusher.Flush()
		writeContractFrame(t, w, eventFrame(2, &abiv1.Event{
			Type:              abiv1.EventType_EVENT_TYPE_INPUT_REQUEST,
			SessionId:         "amber-falcon-glides",
			InternalSessionId: canonical,
			Input: &abiv1.InputRequest{
				Id:        "per_777",
				SessionId: "amber-falcon-glides",
				Kind:      abiv1.InputKind_INPUT_KIND_PERMISSION,
			},
		}))
		flusher.Flush()
		// The auto-approve fires; the turn then completes (IDLE).
		writeContractFrame(t, w, eventFrame(3, &abiv1.Event{
			Type:              abiv1.EventType_EVENT_TYPE_SESSION_STATUS,
			SessionId:         "amber-falcon-glides",
			InternalSessionId: canonical,
			Status:            abiv1.SessionStatus_SESSION_STATUS_IDLE,
		}))
		flusher.Flush()
		<-r.Context().Done()
	})
	mux.HandleFunc("/api/v1/workspaces/ws-1/permission/per_777/reply", func(w http.ResponseWriter, r *http.Request) {
		replied.Store(r.URL.Path)
		w.WriteHeader(http.StatusNoContent)
	})
	// An approved turn with no live deltas answers from history (the
	// pre-existing IDLE-no-text semantics) — resolved canonical path.
	mux.HandleFunc("/api/v1/workspaces/ws-1/sessions/"+canonical+"/message", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode([]Message{contractMsg("msg_9", "assistant", "approved-and-done")})
	})

	client, ts := newTestHTTPClient(mux)
	defer ts.Close()

	start := time.Now()
	resp, err := client.SendMessage(context.Background(), "ws-1", "amber-falcon-glides", "hi", 3*time.Second)
	require.NoError(t, err)
	assert.Equal(t, "approved-and-done", resp)
	require.Eventually(t, func() bool { return replied.Load() != nil }, 2*time.Second, 50*time.Millisecond,
		"the auto-approve reply must fire for a phrase-keyed/additive permission frame")
	assert.Equal(t, "/api/v1/workspaces/ws-1/permission/per_777/reply", replied.Load())
	assert.Less(t, time.Since(start), 2*time.Second,
		"the IDLE frame (matched via the additive id) must complete the wait, not the timeout")
}
