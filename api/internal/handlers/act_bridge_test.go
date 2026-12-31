// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/pkg/agent"
	"github.com/lenaxia/llmsafespaces/pkg/session"
)

// bridgeActToMock points the handler's agentd Act endpoint at a stub pod
// that executes each action against the handler's CURRENT adapter (read
// per request, so tests may swap h.adapter after the call) — agentd's
// actor in miniature. The session writes and input replies ride Act
// unconditionally; this keeps the handler rows that observe them through
// a mock's function fields (sendFn, createSessionFn, abortFn,
// deleteSessionFn, renameSessionFn, answerQuestionFn, rejectInputFn,
// replyPermissionFn) or a real adapter's harness wire meaningful.
//
// A mock error answers as a connect error, as agentd's actor maps it:
// invalid_argument carrying the message for the #1307 wedge, not_found
// for a gone session, else unavailable.
func bridgeActToMock(t *testing.T, h *ProxyHandler) {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc(abiActPath, func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var req map[string]json.RawMessage
		if err := json.Unmarshal(raw, &req); err != nil {
			writeConnectErr(w, "invalid_argument", err.Error())
			return
		}
		m := h.adapter
		var sid string
		_ = json.Unmarshal(req["sessionId"], &sid)
		res, err := runBridgedAction(r.Context(), m, sid, req)
		if err != nil {
			if errors.Is(err, agent.ErrImageInTextOnlyHistory) {
				writeConnectErr(w, "invalid_argument", err.Error())
				return
			}
			if errors.Is(err, agent.ErrSessionNotFound) {
				writeConnectErr(w, "not_found", err.Error())
				return
			}
			writeConnectErr(w, "unavailable", err.Error())
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(res)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	h.agentdEndpointOverride = func(context.Context, string) (string, string, error) {
		return srv.URL, "pw", nil
	}
}

func writeConnectErr(w http.ResponseWriter, code, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusBadGateway)
	_ = json.NewEncoder(w).Encode(map[string]string{"code": code, "message": msg})
}

func runBridgedAction(ctx context.Context, m agent.Adapter, sid string, req map[string]json.RawMessage) (map[string]any, error) {
	switch {
	case req["createSession"] != nil:
		var a struct {
			Title string `json:"title"`
		}
		_ = json.Unmarshal(req["createSession"], &a)
		s, err := m.CreateSession(ctx, "", "", a.Title)
		if err != nil {
			return nil, err
		}
		return map[string]any{"createSession": map[string]any{"session": sessionABIMap(s)}}, nil
	case req["send"] != nil:
		var a struct {
			Text  string `json:"text"`
			Model *struct {
				ID       string `json:"id"`
				Provider string `json:"provider"`
			} `json:"model"`
		}
		_ = json.Unmarshal(req["send"], &a)
		opts := session.SendOpts{}
		if a.Model != nil {
			opts.Model = &session.ModelRef{ID: a.Model.ID, Provider: a.Model.Provider}
		}
		msg, err := m.Send(ctx, "", "", sid, a.Text, opts)
		if err != nil {
			return nil, err
		}
		if msg == nil {
			msg = &session.Message{}
		}
		return sendResultMap(*msg), nil
	case req["interrupt"] != nil:
		return map[string]any{"sessionId": sid, "interrupt": map[string]any{}}, m.Abort(ctx, "", "", sid)
	case req["deleteSession"] != nil:
		return map[string]any{"sessionId": sid, "deleteSession": map[string]any{}}, m.DeleteSession(ctx, "", "", sid)
	case req["renameSession"] != nil:
		var a struct {
			Title string `json:"title"`
		}
		_ = json.Unmarshal(req["renameSession"], &a)
		return map[string]any{"sessionId": sid, "renameSession": map[string]any{}}, m.RenameSession(ctx, "", "", sid, a.Title)
	case req["answerQuestion"] != nil:
		var a struct {
			InputID   string   `json:"inputId"`
			OptionIDs []string `json:"optionIds"`
			Reply     string   `json:"reply"`
			Message   string   `json:"message"`
		}
		_ = json.Unmarshal(req["answerQuestion"], &a)
		var err error
		switch {
		case a.OptionIDs != nil:
			err = m.AnswerQuestion(ctx, "", "", a.InputID, [][]string{a.OptionIDs})
		case a.Reply == "reject" && rejectsInput(m):
			err = m.RejectInput(ctx, "", "", a.InputID)
		default:
			err = m.ReplyPermission(ctx, "", "", a.InputID, a.Reply, a.Message)
		}
		return map[string]any{"sessionId": sid}, err
	}
	return nil, fmt.Errorf("bridge: unsupported action %v", req)
}

// rejectsInput reports whether a reply="reject" maps to RejectInput: a
// mock does so only when its test configured rejectInputFn (a permission
// deny rides ReplyPermission); a real adapter always does.
func rejectsInput(a agent.Adapter) bool {
	if m, ok := a.(*mockAdapter); ok {
		return m.rejectInputFn != nil
	}
	return true
}

func sessionABIMap(s *session.Session) map[string]any {
	if s == nil {
		return map[string]any{}
	}
	out := map[string]any{"id": s.ID, "title": s.Title, "parentId": s.ParentID, "workspaceId": s.WorkspaceID}
	switch s.Status {
	case session.StatusBusy:
		out["status"] = "SESSION_STATUS_BUSY"
	case session.StatusIdle:
		out["status"] = "SESSION_STATUS_IDLE"
	}
	return out
}

// livePending is a listPendingFn whose live set holds the given asks (on
// session ses_1): the input-reply routes resolve an ask's session from the
// live set before they write through Act.
func livePending(ids ...string) func(context.Context, string, string, string) ([]session.InputRequest, error) {
	return func(context.Context, string, string, string) ([]session.InputRequest, error) {
		out := make([]session.InputRequest, 0, len(ids))
		for _, id := range ids {
			kind := session.InputQuestion
			if len(id) >= 4 && id[:4] == "per_" {
				kind = session.InputPermission
			}
			out = append(out, session.InputRequest{ID: id, SessionID: "ses_1", Kind: kind})
		}
		return out, nil
	}
}

// admittingLedger is a stub pod ABI surface whose delivery ledger admits
// every POST at once: Deliver records the payload and answers admitted,
// GetDeliveryStatus answers admitted. Every other path 404s.
type admittingLedger struct {
	mu        sync.Mutex
	delivered []map[string]any
}

func (l *admittingLedger) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case abiDeliverPath:
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		l.mu.Lock()
		l.delivered = append(l.delivered, body)
		l.mu.Unlock()
		writeJSONBody(w, map[string]any{"state": ledgerStateAdmitted})
	case abiStatusPath:
		writeJSONBody(w, map[string]any{"state": ledgerStateAdmitted})
	default:
		http.NotFound(w, r)
	}
}

// deliveries returns a snapshot of the recorded Deliver payloads.
func (l *admittingLedger) deliveries() []map[string]any {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]map[string]any(nil), l.delivered...)
}

// deliveredText reads the first text part of a recorded Deliver payload.
func deliveredText(t *testing.T, body map[string]any) string {
	t.Helper()
	parts, ok := body["parts"].([]any)
	require.True(t, ok, "Deliver payload carries parts: %v", body)
	p0, ok := parts[0].(map[string]any)
	require.True(t, ok)
	txt, _ := p0["text"].(string)
	return txt
}
