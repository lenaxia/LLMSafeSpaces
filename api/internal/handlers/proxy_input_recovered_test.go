// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package handlers

// proxy_input_recovered_test.go — tsk-granite-diagram-loses. The owner's
// "Board cleanup method" question came back four times after it was
// answered, and later could not be dismissed at all:
//
//   - part 1: the reply took the inbox late-answer path (an outbox chat
//     message), so agentd's durable copy in pending-asks.json was never
//     resolved and every reseed or restart re-surfaced the card;
//   - part 2: once the inbox key expired, reply and reject resolved the
//     session only from the harness registry and the inbox, so every tap
//     on the card agentd was still showing returned 404.
//
// These tests run the REAL agentd authority (sessionstate) behind the
// API's real handlers: the only doubles are the harness store, the
// harness actor and the resume seam.

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"connectrpc.com/connect"
	"github.com/go-redis/redis/v8"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/encoding/protojson"

	"github.com/lenaxia/llmsafespaces/api/internal/services/inbox"
	"github.com/lenaxia/llmsafespaces/api/internal/services/outbox"
	"github.com/lenaxia/llmsafespaces/cmd/workspace-agentd/sessionstate"
	abiv1 "github.com/lenaxia/llmsafespaces/pkg/abi/v1"
	"github.com/lenaxia/llmsafespaces/pkg/session"
)

const (
	recSession = "ses_board"
	recAskID   = "frm_2c6051e2c001GNFIMLSBWiwcLi"
	recPermID  = "per_recovered1"
)

type recoveredParser struct{}

func (recoveredParser) Parse(raw []byte) (*abiv1.Event, bool, error) {
	evt := &abiv1.Event{}
	if err := protojson.Unmarshal(raw, evt); err != nil {
		return nil, true, err
	}
	return evt, true, nil
}

// recoveredStore is the harness store double: the session list and the
// live ask registry.
type recoveredStore struct {
	mu     sync.Mutex
	states map[string]sessionstate.SessionSeed
}

func (s *recoveredStore) SessionStates(context.Context) (map[string]sessionstate.SessionSeed, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := map[string]sessionstate.SessionSeed{}
	for k, v := range s.states {
		out[k] = v
	}
	return out, nil
}

func (s *recoveredStore) MessagePresence(context.Context, string, []string) (map[string]bool, error) {
	return map[string]bool{}, nil
}

func (s *recoveredStore) PendingInputs(context.Context) (map[string][]*abiv1.InputRequest, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := map[string][]*abiv1.InputRequest{}
	for k, v := range s.states {
		out[k] = v.PendingInputs
	}
	return out, nil
}

func (s *recoveredStore) set(sid string, seed sessionstate.SessionSeed) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.states[sid] = seed
}

// recoveredActor is the harness's ask registry: it answers a forward only
// while the harness still holds the ask (else not-found, the restart
// shape).
type recoveredActor struct {
	mu       sync.Mutex
	holds    map[string]bool
	forwards []string
}

func (a *recoveredActor) Act(_ context.Context, _ string, m *abiv1.ActionRequest) (*abiv1.ActionResult, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	id := m.GetAnswerQuestion().GetInputId()
	if ans := m.GetAnswerQuestion(); ans != nil {
		if !a.holds[id] {
			return nil, connect.NewError(connect.CodeNotFound, errString("no such ask"))
		}
		a.forwards = append(a.forwards, id)
		delete(a.holds, id)
	}
	return &abiv1.ActionResult{Result: &abiv1.ActionResult_AnswerQuestion{AnswerQuestion: &abiv1.AnswerInputResult{InputId: id}}}, nil
}

type recoveredRig struct {
	t       *testing.T
	dir     string
	store   *recoveredStore
	actor   *recoveredActor
	mu      sync.Mutex
	resumes []string
	auth    *sessionstate.Authority
	srv     *httptest.Server
	env     *inputActEnv
}

func boardQuestion() *abiv1.InputRequest {
	return &abiv1.InputRequest{
		Id: recAskID, SessionId: recSession, Kind: abiv1.InputKind_INPUT_KIND_QUESTION,
		Header: "Board cleanup method", Question: "How should the board be cleaned up?",
		Options: []*abiv1.InputOption{{Label: "Archive epics only"}, {Label: "Delete everything"}},
		Tool:    &abiv1.ToolRef{MessageId: "msg_1", CallId: "call_1"},
	}
}

func boardPermission() *abiv1.InputRequest {
	return &abiv1.InputRequest{
		Id: recPermID, SessionId: recSession, Kind: abiv1.InputKind_INPUT_KIND_PERMISSION,
		Permission: "bash", Patterns: []string{"git push"},
		Tool: &abiv1.ToolRef{MessageId: "msg_2", CallId: "call_2"},
	}
}

// newAuthority opens an authority over the rig's PlatformDir (a second
// call is an agentd restart: same PVC directory, fresh process state).
func (r *recoveredRig) newAuthority() *sessionstate.Authority {
	r.t.Helper()
	a, err := sessionstate.New(sessionstate.Config{
		PlatformDir: r.dir,
		Parser:      recoveredParser{},
		Passwords:   []string{"pw"},
		Store:       r.store,
		Actor:       r.actor,
		Capabilities: &abiv1.CapabilityReport{SupportedActions: []abiv1.ActionType{
			abiv1.ActionType_ACTION_TYPE_ANSWER_QUESTION,
		}},
		AskToolFinished: func(context.Context, string, *abiv1.ToolRef) (bool, error) { return false, nil },
		AnswerResumer: func(_ context.Context, _, _, text string) error {
			r.mu.Lock()
			r.resumes = append(r.resumes, text)
			r.mu.Unlock()
			return nil
		},
	})
	require.NoError(r.t, err)
	r.t.Cleanup(func() { _ = a.Close() })
	return a
}

// newRecoveredRig projects the asks live, then restarts the harness
// (registry empty, no resolution event): agentd re-surfaces them as
// recovered. keepLive keeps the harness holding them (no restart).
func newRecoveredRig(t *testing.T, keepLive bool, asks ...*abiv1.InputRequest) *recoveredRig {
	t.Helper()
	r := &recoveredRig{
		t:     t,
		dir:   t.TempDir(),
		store: &recoveredStore{states: map[string]sessionstate.SessionSeed{}},
		actor: &recoveredActor{holds: map[string]bool{}},
	}
	for _, a := range asks {
		r.actor.holds[a.GetId()] = true
	}
	r.store.set(recSession, sessionstate.SessionSeed{Status: abiv1.SessionStatus_SESSION_STATUS_BUSY, PendingInputs: asks})
	r.auth = r.newAuthority()
	ctx := context.Background()
	require.NoError(t, r.auth.Reseed(ctx, sessionstate.ReseedReasonBoot))
	if !keepLive {
		r.store.set(recSession, sessionstate.SessionSeed{Status: abiv1.SessionStatus_SESSION_STATUS_IDLE})
		r.actor.mu.Lock()
		r.actor.holds = map[string]bool{}
		r.actor.mu.Unlock()
		require.NoError(t, r.auth.Reseed(ctx, sessionstate.ReseedReasonGenerationChange))
		for _, a := range asks {
			in, ok := r.pending(r.auth, a.GetId())
			require.True(t, ok, "precondition: %s is re-surfaced after the harness restart", a.GetId())
			require.Contains(t, in.GetMetadata(), sessionstate.RecoveredMetadataKey)
		}
	}
	_, handler := r.auth.Handler()
	r.srv = httptest.NewServer(handler)
	t.Cleanup(r.srv.Close)

	r.env = newInputActEnv(t, inputActOpts{
		terminus: true,
		podURL:   r.srv.URL,
		listFn: func(ctx context.Context, _, _, _ string) ([]session.InputRequest, error) {
			// The API's view of the harness registry.
			var out []session.InputRequest
			seeds, _ := r.store.PendingInputs(ctx)
			for sid, ins := range seeds {
				for _, in := range ins {
					out = append(out, session.InputRequest{ID: in.GetId(), SessionID: sid})
				}
			}
			return out, nil
		},
	})
	return r
}

func (r *recoveredRig) pending(a *sessionstate.Authority, id string) (*abiv1.InputRequest, bool) {
	v := a.State().Sessions[recSession]
	if v == nil {
		return nil, false
	}
	for _, in := range v.PendingInputs {
		if in.GetId() == id {
			return in, true
		}
	}
	return nil, false
}

func (r *recoveredRig) resumeTexts() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.resumes...)
}

// assertNeverReSurfaced: the ask is gone from agentd's projection and
// durable store, and neither a reseed nor an agentd restart brings it back.
func (r *recoveredRig) assertNeverReSurfaced(id string) {
	r.t.Helper()
	ctx := context.Background()
	_, ok := r.pending(r.auth, id)
	assert.False(r.t, ok, "the answered ask is still projected")
	assert.False(r.t, r.auth.HasDurableAsk(recSession), "the answered ask is still in pending-asks.json")
	require.NoError(r.t, r.auth.Reseed(ctx, sessionstate.ReseedReasonGenerationChange))
	_, ok = r.pending(r.auth, id)
	assert.False(r.t, ok, "a reseed re-surfaced the answered ask")
	_ = r.auth.Close()
	restarted := r.newAuthority()
	require.NoError(r.t, restarted.Reseed(ctx, sessionstate.ReseedReasonBoot))
	_, ok = r.pending(restarted, id)
	assert.False(r.t, ok, "an agentd restart re-surfaced the answered ask")
	assert.False(r.t, restarted.HasDurableAsk(recSession))
}

// Part 2, the 14:39 shape: NO inbox record (the key expired), the card is
// agentd's recovered ask. Reject returns 200 and the ask is gone for good.
func TestRecoveredAsk_RejectWithNoInboxRecordResolvesAgentdsCopy(t *testing.T) {
	r := newRecoveredRig(t, false, boardQuestion())
	w := r.env.do(t, http.MethodPost, "/api/v1/workspaces/ws-act/question/"+recAskID+"/reject", "")
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	r.assertNeverReSurfaced(recAskID)
}

// The same for reply: 200, the answer resumes the session once, and the
// ask is never re-surfaced.
func TestRecoveredAsk_ReplyWithNoInboxRecordResolvesAgentdsCopy(t *testing.T) {
	r := newRecoveredRig(t, false, boardQuestion())
	w := r.env.do(t, http.MethodPost, "/api/v1/workspaces/ws-act/question/"+recAskID+"/reply", `{"answers":[["Archive epics only"]]}`)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	resumes := r.resumeTexts()
	require.Len(t, resumes, 1, "the recovered answer resumes the session exactly once")
	assert.Contains(t, resumes[0], "Archive epics only")
	r.assertNeverReSurfaced(recAskID)
}

// PermissionReply shares the resolution: a recovered permission with no
// inbox record is answerable, not a 404.
func TestRecoveredAsk_PermissionReplyWithNoInboxRecordResolvesAgentdsCopy(t *testing.T) {
	r := newRecoveredRig(t, false, boardPermission())
	w := r.env.do(t, http.MethodPost, "/api/v1/workspaces/ws-act/permission/"+recPermID+"/reply", `{"reply":"once"}`)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	r.assertNeverReSurfaced(recPermID)
}

// Part 1, the 15:09 shape: the inbox record is still pending, the harness
// lost the ask, agentd re-surfaced it. The reply must reach agentd (not
// the outbox late answer), and the ask is not re-surfaced afterwards.
func TestRecoveredAsk_ReplyWithAPendingInboxRecordGoesThroughAgentd(t *testing.T) {
	r := newRecoveredRig(t, false, boardQuestion())
	ob := outbox.New(redis.NewClient(&redis.Options{Addr: r.env.mr.Addr()}))
	r.env.handler.SetOutboxForTest(ob)
	require.NoError(t, r.env.inbox.Record(context.Background(), "ws-act", inbox.Record{
		ID: recAskID, SessionID: recSession, Kind: inbox.KindQuestion, Status: inbox.StatusPending,
		RecordedAt: time.Now(), Question: "How should the board be cleaned up?",
	}))

	w := r.env.do(t, http.MethodPost, "/api/v1/workspaces/ws-act/question/"+recAskID+"/reply", `{"answers":[["Archive epics only"]]}`)
	require.Equal(t, http.StatusOK, w.Code, "a recovered ask is answered through agentd, not queued as a late answer: %s", w.Body.String())
	require.Len(t, r.resumeTexts(), 1)

	entries, err := ob.List(context.Background(), "ws-act", recSession)
	require.NoError(t, err)
	assert.Empty(t, entries, "no outbox late-answer message: agentd's resume is the one delivery")

	rec, ok, err := r.env.inbox.Lookup(context.Background(), "ws-act", recAskID)
	require.NoError(t, err)
	require.True(t, ok)
	assert.Equal(t, inbox.StatusAnswered, rec.Status)

	r.assertNeverReSurfaced(recAskID)
}

// Dismissing the inbox record of a recovered ask rejects agentd's copy too.
func TestRecoveredAsk_InboxDismissRejectsAgentdsCopy(t *testing.T) {
	r := newRecoveredRig(t, false, boardQuestion())
	require.NoError(t, r.env.inbox.Record(context.Background(), "ws-act", inbox.Record{
		ID: recAskID, SessionID: recSession, Kind: inbox.KindQuestion, Status: inbox.StatusPending,
		RecordedAt: time.Now(),
	}))
	w := r.env.do(t, http.MethodDelete, "/api/v1/workspaces/ws-act/sessions/"+recSession+"/inbox/"+recAskID, "")
	require.Equal(t, http.StatusNoContent, w.Code, w.Body.String())
	r.assertNeverReSurfaced(recAskID)
}

// The normal path is unchanged: a LIVE ask's reply is forwarded to the
// harness (no recovered resume).
func TestRecoveredAsk_LiveAskStillTakesTheNormalReply(t *testing.T) {
	r := newRecoveredRig(t, true, boardQuestion())
	w := r.env.do(t, http.MethodPost, "/api/v1/workspaces/ws-act/question/"+recAskID+"/reply", `{"answers":[["Archive epics only"]]}`)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	r.actor.mu.Lock()
	forwards := append([]string(nil), r.actor.forwards...)
	r.actor.mu.Unlock()
	assert.Equal(t, []string{recAskID}, forwards, "the live answer is forwarded to the harness")
	assert.Empty(t, r.resumeTexts(), "a live answer never takes the recovered resume")
	assert.False(t, r.auth.HasDurableAsk(recSession), "the harness-accepted answer retires the durable copy")
}

// An ask neither the harness, the inbox nor agentd holds is still an
// authoritative 404.
func TestRecoveredAsk_UnknownAskIsStillNotFound(t *testing.T) {
	r := newRecoveredRig(t, false, boardQuestion())
	w := r.env.do(t, http.MethodPost, "/api/v1/workspaces/ws-act/question/frm_unknown/reject", "")
	assert.Equal(t, http.StatusNotFound, w.Code, w.Body.String())
	_, still := r.pending(r.auth, recAskID)
	assert.True(t, still, "an unrelated reject must not touch the recovered ask")
	assert.True(t, strings.Contains(w.Body.String(), "no pending input request"))
}
