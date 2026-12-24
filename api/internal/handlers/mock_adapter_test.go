// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package handlers

import (
	"context"
	"time"

	"github.com/lenaxia/llmsafespaces/pkg/agent"
	"github.com/lenaxia/llmsafespaces/pkg/session"
)

// mockAdapter is a test double for agent.Adapter. Each method is a
// configurable function field; tests set only the methods they exercise.
// Unset fields panic — tests that call unconfigured methods fail loudly
// rather than silently returning zero values. Exceptions: Capabilities,
// ContextUsageFromEvent, and CountMessages default to zero-value answers,
// because all three sit on unconditional background paths (onRawEvent;
// the #1481 reconcile count walk) where a panic default would break every
// test that doesn't configure them.
type mockAdapter struct {
	pagedCalls          int
	getSessionFn        func(ctx context.Context, userID, workspaceID, sessionID string) (*session.Session, error)
	createSessionFn     func(ctx context.Context, userID, workspaceID, title string) (*session.Session, error)
	listSessionsFn      func(ctx context.Context, userID, workspaceID string) ([]session.Session, error)
	setSessionModelFn   func(ctx context.Context, userID, workspaceID, sessionID string, m *session.ModelRef) error
	countMessagesFn     func(ctx context.Context, userID, workspaceID, sessionID string) (int, error)
	renameSessionFn     func(ctx context.Context, userID, workspaceID, sessionID, title string) error
	deleteSessionFn     func(ctx context.Context, userID, workspaceID, sessionID string) error
	sendFn              func(ctx context.Context, userID, workspaceID, sessionID, text string, opts session.SendOpts) (*session.Message, error)
	sendAsyncFn         func(ctx context.Context, userID, workspaceID, sessionID, text string, opts session.SendOpts) (string, error)
	abortFn             func(ctx context.Context, userID, workspaceID, sessionID string) error
	releaseFn           func(ctx context.Context, userID, workspaceID, sessionID string) error
	listPendingFn       func(ctx context.Context, userID, workspaceID, sessionID string) ([]session.InputRequest, error)
	rejectInputFn       func(ctx context.Context, userID, workspaceID, requestID string) error
	answerQuestionFn    func(ctx context.Context, userID, workspaceID, requestID string, answers [][]string) error
	replyPermissionFn   func(ctx context.Context, userID, workspaceID, requestID, reply, message string) error
	getHistoryFn        func(ctx context.Context, userID, workspaceID, sessionID string) ([]session.Message, error)
	formatProviderCfgFn func(providers []agent.LLMProviderData) ([]byte, error)
	validateCredsFn     func(rawConfig []byte) (*agent.CredentialCheckResult, error)
	contextUsageFn      func(eventType string, rawData string) (string, *session.ContextUsage, bool)
}

func (m *mockAdapter) CreateSession(ctx context.Context, uid, wid, title string) (*session.Session, error) {
	if m.createSessionFn != nil {
		return m.createSessionFn(ctx, uid, wid, title)
	}
	panic("mockAdapter.CreateSession not configured")
}
func (m *mockAdapter) GetSession(ctx context.Context, uid, wid, sid string) (*session.Session, error) {
	if m.getSessionFn != nil {
		return m.getSessionFn(ctx, uid, wid, sid)
	}
	panic("mockAdapter.GetSession not configured")
}
func (m *mockAdapter) ListSessions(ctx context.Context, uid, wid string) ([]session.Session, error) {
	if m.listSessionsFn != nil {
		return m.listSessionsFn(ctx, uid, wid)
	}
	panic("mockAdapter: ListSessions not configured")
}

func (m *mockAdapter) CountMessages(ctx context.Context, userID, workspaceID, sessionID string) (int, error) {
	if m.countMessagesFn != nil {
		return m.countMessagesFn(ctx, userID, workspaceID, sessionID)
	}
	return 0, nil
}

func (m *mockAdapter) RenameSession(ctx context.Context, uid, wid, sid, title string) error {
	if m.renameSessionFn != nil {
		return m.renameSessionFn(ctx, uid, wid, sid, title)
	}
	panic("mockAdapter.RenameSession not configured")
}
func (m *mockAdapter) DeleteSession(ctx context.Context, uid, wid, sid string) error {
	if m.deleteSessionFn != nil {
		return m.deleteSessionFn(ctx, uid, wid, sid)
	}
	panic("mockAdapter.DeleteSession not configured")
}
func (m *mockAdapter) Send(ctx context.Context, uid, wid, sid, text string, opts session.SendOpts) (*session.Message, error) {
	if m.sendFn != nil {
		return m.sendFn(ctx, uid, wid, sid, text, opts)
	}
	panic("mockAdapter.Send not configured")
}
func (m *mockAdapter) SendAsync(ctx context.Context, uid, wid, sid, text string, opts session.SendOpts) (string, error) {
	if m.sendAsyncFn != nil {
		return m.sendAsyncFn(ctx, uid, wid, sid, text, opts)
	}
	panic("mockAdapter.SendAsync not configured")
}

func (m *mockAdapter) SetSessionModel(ctx context.Context, userID, workspaceID, sessionID string, ref *session.ModelRef) error {
	if m.setSessionModelFn != nil {
		return m.setSessionModelFn(ctx, userID, workspaceID, sessionID, ref)
	}
	return nil
}

func (m *mockAdapter) SessionModelRef(_ context.Context, _, _, _ string) (*session.ModelRef, error) {
	return nil, nil
}
func (m *mockAdapter) VerifyDelivery(_ context.Context, _, _, _, _ string, _ time.Time) (bool, bool, error) {
	return false, false, nil // inconclusive: test fake without transcript verification
}

func (m *mockAdapter) Abort(ctx context.Context, uid, wid, sid string) error {
	if m.abortFn != nil {
		return m.abortFn(ctx, uid, wid, sid)
	}
	panic("mockAdapter.Abort not configured")
}

// Release mirrors Abort's delegation (#2265 M1's stop leg): tests that
// assert the archive's release set releaseFn; unconfigured stays a
// quiet no-op (nothing in this package's surface asserts the verb —
// the app wiring pins own it).
func (m *mockAdapter) Release(ctx context.Context, uid, wid, sid string) error {
	if m.releaseFn != nil {
		return m.releaseFn(ctx, uid, wid, sid)
	}
	return nil
}
func (m *mockAdapter) GetHistoryPage(ctx context.Context, uid, wid, sid string, limit int) ([]session.Message, error) {
	// Default: delegate to the full history (callers slice); tests that
	// assert the paged path set pagedCalls.
	m.pagedCalls++
	return m.GetHistory(ctx, uid, wid, sid)
}

func (m *mockAdapter) GetHistory(ctx context.Context, uid, wid, sid string) ([]session.Message, error) {
	if m.getHistoryFn != nil {
		return m.getHistoryFn(ctx, uid, wid, sid)
	}
	panic("mockAdapter.GetHistory not configured")
}
func (m *mockAdapter) Stream(_ context.Context, _, _, _ string) (<-chan session.Event, error) {
	panic("mockAdapter.Stream not configured")
}
func (m *mockAdapter) ListPending(ctx context.Context, uid, wid, sid string) ([]session.InputRequest, error) {
	if m.listPendingFn != nil {
		return m.listPendingFn(ctx, uid, wid, sid)
	}
	panic("mockAdapter.ListPending not configured")
}
func (m *mockAdapter) RejectInput(ctx context.Context, uid, wid, rid string) error {
	if m.rejectInputFn != nil {
		return m.rejectInputFn(ctx, uid, wid, rid)
	}
	panic("mockAdapter.RejectInput not configured")
}
func (m *mockAdapter) AnswerQuestion(ctx context.Context, uid, wid, rid string, answers [][]string) error {
	if m.answerQuestionFn != nil {
		return m.answerQuestionFn(ctx, uid, wid, rid, answers)
	}
	panic("mockAdapter.AnswerQuestion not configured")
}
func (m *mockAdapter) ReplyPermission(ctx context.Context, uid, wid, rid, reply, message string) error {
	if m.replyPermissionFn != nil {
		return m.replyPermissionFn(ctx, uid, wid, rid, reply, message)
	}
	panic("mockAdapter.ReplyPermission not configured")
}
func (m *mockAdapter) ListAvailableModels(_ context.Context, _, _ string) ([]session.ModelInfo, error) {
	panic("mockAdapter.ListAvailableModels not configured")
}
func (m *mockAdapter) SetModel(_ context.Context, _, _, _ string, _ session.ModelRef) error {
	panic("mockAdapter.SetModel not configured")
}
func (m *mockAdapter) ContextUsageFromEvent(eventType string, rawData string) (string, *session.ContextUsage, bool) {
	if m.contextUsageFn != nil {
		return m.contextUsageFn(eventType, rawData)
	}
	return "", nil, false
}

// US-69.11: MeteringFromEvent and IsKnownEventType were removed from
// the agent.Adapter seam (billing derives from ABI MESSAGE_END in the
// usagestream consumer; event classification retired with the tracker).

func (m *mockAdapter) ClientEventsFromEvent(string, string) []session.Event { return nil }
func (m *mockAdapter) RetryFromEvent(string, string) (string, *agent.ClientRetryStatus, bool) {
	return "", nil, false
}

// newUsageStubAdapter returns an adapter stub whose ContextUsageFromEvent
// answers with fixed values keyed by sessionID substring in the raw payload.
func (m *mockAdapter) Capabilities() []session.Capability { return nil }
func (m *mockAdapter) FormatProviderConfig(p []agent.LLMProviderData) ([]byte, error) {
	if m.formatProviderCfgFn != nil {
		return m.formatProviderCfgFn(p)
	}
	panic("mockAdapter.FormatProviderConfig not configured")
}
func (m *mockAdapter) ValidateCredentials(raw []byte) (*agent.CredentialCheckResult, error) {
	if m.validateCredsFn != nil {
		return m.validateCredsFn(raw)
	}
	panic("mockAdapter.ValidateCredentials not configured")
}

// newLenientMockAdapter returns a mockAdapter whose every method returns
// a benign zero value instead of panicking — the default adapter the
// test envs construct ProxyHandler with since the adapter became a
// required ctor parameter (#828 final batch). Specific rows overwrite
// env.handler.adapter (or the Fn fields) as before.
func newLenientMockAdapter() *mockAdapter {
	return &mockAdapter{
		createSessionFn: func(context.Context, string, string, string) (*session.Session, error) {
			return &session.Session{ID: "ses_mock"}, nil
		},
		getSessionFn: func(context.Context, string, string, string) (*session.Session, error) {
			return &session.Session{ID: "ses_mock"}, nil
		},
		listSessionsFn:  func(context.Context, string, string) ([]session.Session, error) { return nil, nil },
		renameSessionFn: func(context.Context, string, string, string, string) error { return nil },
		deleteSessionFn: func(context.Context, string, string, string) error { return nil },
		sendFn: func(context.Context, string, string, string, string, session.SendOpts) (*session.Message, error) {
			return &session.Message{ID: "msg_mock", Type: session.MessageAssistant}, nil
		},
		sendAsyncFn: func(context.Context, string, string, string, string, session.SendOpts) (string, error) {
			return "msg_mock", nil
		},
		abortFn:           func(context.Context, string, string, string) error { return nil },
		listPendingFn:     func(context.Context, string, string, string) ([]session.InputRequest, error) { return nil, nil },
		rejectInputFn:     func(context.Context, string, string, string) error { return nil },
		answerQuestionFn:  func(context.Context, string, string, string, [][]string) error { return nil },
		replyPermissionFn: func(context.Context, string, string, string, string, string) error { return nil },
		getHistoryFn:      func(context.Context, string, string, string) ([]session.Message, error) { return nil, nil },
	}
}
