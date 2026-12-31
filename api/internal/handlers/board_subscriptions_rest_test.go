// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package handlers

// board_subscriptions_rest_test.go — design 0076 §9's surfaced-arm
// contract pins (the board_bulk_rest_test.go family): the user REST
// surface (/api/v1/me/board/subscriptions) + the internal automation
// twins (/internal/v1/automation/board/subscriptions*) over ONE fake
// registry (the guards live in pkg/board's store — pinned against real
// Postgres by subscriptions_integration_test.go; these pins hold the
// HANDLER contracts: binding, the identity consult, the perimeter, the
// idempotence shapes, and the rendering).
//
// Coverage map (§11 surface pins + §4 guards, handler arms):
//   - subscribe arms an edge, list shows it (phrase-rendered):
//     TestBoardREST_SubscribeArmsEdgeAndListShowsIt
//   - idempotent re-subscribe updates events (same row):
//     TestBoardREST_SubscribeIdempotentUpsert
//   - invalid entity ids refuse loudly with did-you-mean (the #1663
//     machinery's rendering contract): TestBoardREST_SubscribeGuards
//   - terminal entity / cap 32 / vocabulary closed / wire-term story /
//     subtask session / unknown session / foreign-entity perimeter:
//     TestBoardREST_SubscribeGuards
//   - unsubscribe by row id is idempotent (not_subscribed on absence):
//     TestBoardREST_UnsubscribeByIdIdempotent
//   - list scoping (?sessionId = that session's edges; omitted = the
//     user's every edge, R7): TestBoardREST_ListScoping
//   - unwired store answers 503 loudly: TestBoardREST_SubscriptionsUnwired
//   - the automation twins (pod SA token + sessionId riding the wire,
//     the entity-addressed DELETE): TestBoardAutomation_BoardSubscriptionTwins

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/gin-gonic/gin"
	"github.com/lenaxia/llmsafespaces/pkg/board"
)

// --- the registry fake -------------------------------------------------------

// fakeBoardSubs is the surfaced arms' in-memory registry (mirrors the
// store's guard + upsert semantics so the handler pins exercise the
// contracts the real SQL carries).
type fakeBoardSubs struct {
	mu       sync.Mutex
	entities map[string]*board.SubscribeEntityInfo // key: kind|lower(ref)
	ownerOf  map[string]string                     // workspace → owner user (the perimeter)
	rows     []*board.SubscriptionView
	seq      int
	errFor   map[string]error // method-keyed refusal injection
	calls    map[string]int
	lastIn   board.SubscribeInput
}

func newFakeBoardSubs() *fakeBoardSubs {
	return &fakeBoardSubs{
		entities: map[string]*board.SubscribeEntityInfo{},
		rows:     []*board.SubscriptionView{},
		errFor:   map[string]error{},
		calls:    map[string]int{},
	}
}

// addEntity registers one resolvable entity (owner scopes the
// perimeters: userID for the /me surface, workspaceID for the seam).
func (f *fakeBoardSubs) addEntity(kind, id, shortID, projectID, workspaceID, ownerUser, terminal string) *fakeBoardSubs {
	f.entities[strings.ToLower(kind)+"|"+strings.ToLower(shortID)] = &board.SubscribeEntityInfo{
		Kind: kind, EntityID: id, ShortID: shortID, ProjectID: projectID,
		WorkspaceID: workspaceID, Terminal: terminal,
	}
	f.entities[strings.ToLower(kind)+"|"+strings.ToLower(id)] = &board.SubscribeEntityInfo{
		Kind: kind, EntityID: id, ShortID: shortID, ProjectID: projectID,
		WorkspaceID: workspaceID, Terminal: terminal,
	}
	// The owner binding rides the workspace key (the store scopes by
	// projects.user_id / target_workspace_id; the fake keys it on the
	// entity's workspace with the owner map below).
	f.entities["owner:"+workspaceID] = &board.SubscribeEntityInfo{WorkspaceID: workspaceID}
	if f.ownerOf == nil {
		f.ownerOf = map[string]string{}
	}
	f.ownerOf[workspaceID] = ownerUser
	return f
}

// ResolveSubscribeEntity resolves by kind + short-id/UUID within the
// perimeter (foreign ⇒ the plain 404 a miss renders, suggestions only
// for true misses).
func (f *fakeBoardSubs) ResolveSubscribeEntity(_ context.Context, kind, idOrShort string, scope board.SubscriptionScope) (*board.SubscribeEntityInfo, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls["resolve_entity"]++
	if err := f.errFor["resolve_entity"]; err != nil {
		return nil, err
	}
	ref := strings.ToLower(strings.TrimSpace(idOrShort))
	info, ok := f.entities[strings.ToLower(kind)+"|"+ref]
	if !ok {
		// The #1663 near-miss rendering contract: a miss refuses with
		// did-you-mean suggestions for the same kind.
		var sugg []string
		for k, v := range f.entities {
			if strings.HasPrefix(k, strings.ToLower(kind)+"|") && !strings.Contains(k, "owner:") {
				if nearMissRef(k, ref) {
					sugg = append(sugg, v.ShortID)
				}
			}
		}
		return nil, &board.NotFoundError{Item: kind, Identifier: strings.TrimSpace(idOrShort), Suggestions: sugg}
	}
	if scope.UserID != "" && f.ownerOf[info.WorkspaceID] != scope.UserID {
		// Foreign entity — the perimeter's plain 404 (never disclosed,
		// never suggested).
		return nil, &board.NotFoundError{Item: kind, Identifier: strings.TrimSpace(idOrShort)}
	}
	if scope.WorkspaceID != "" && info.WorkspaceID != scope.WorkspaceID {
		return nil, &board.NotFoundError{Item: kind, Identifier: strings.TrimSpace(idOrShort)}
	}
	out := *info
	return &out, nil
}

// nearMissRef is the fake's near-miss classifier (the real store's
// did-you-mean runs on edit distance; one edit covers the pins).
func nearMissRef(key, ref string) bool {
	name := strings.TrimPrefix(key, strings.SplitN(key, "|", 2)[0]+"|")
	if len(name) == len(ref) {
		diff := 0
		for i := range name {
			if name[i] != ref[i] {
				diff++
			}
		}
		return diff <= 2
	}
	// One insertion/deletion (tsk-…-glide vs tsk-…-glides).
	if len(name) == len(ref)+1 {
		return strings.HasPrefix(name, ref)
	}
	return len(name)+1 == len(ref) && strings.HasPrefix(ref, name)
}

// SubscribeEntity admits the edge (§4 upsert + cap).
func (f *fakeBoardSubs) SubscribeEntity(_ context.Context, in board.SubscribeInput, info *board.SubscribeEntityInfo) (*board.SubscriptionRow, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls["subscribe"]++
	f.lastIn = in
	if err := f.errFor["subscribe"]; err != nil {
		return nil, err
	}
	if info == nil {
		return nil, &board.GuardError{Code: board.GuardInput, Detail: "resolved entity is required"}
	}
	if info.Terminal != "" {
		return nil, &board.GuardError{Code: board.GuardEntityTerminal,
			Detail: fmt.Sprintf("cannot subscribe: %s (%s %s)", info.Terminal, in.EntityKind, info.ShortID)}
	}
	subs := 0
	for _, row := range f.rows {
		if row.EntityID == info.EntityID {
			subs++
		}
	}
	if subs >= 32 {
		// The cap counts DISTINCT subscribers — a re-subscribe upserts
		// past the cap (only a NEW subscriber can breach it; the
		// store's own existing-check).
		exists := false
		for _, row := range f.rows {
			if row.EntityID == info.EntityID && row.Subscriber == in.Subscriber {
				exists = true
				break
			}
		}
		if !exists {
			return nil, &board.GuardError{Code: board.GuardSubscriptionCap,
				Detail: "cannot subscribe: subscription cap reached (32 watchers)"}
		}
	}
	for _, row := range f.rows {
		if row.EntityID == info.EntityID && row.Subscriber == in.Subscriber {
			row.Events = in.Events // idempotent upsert: the event set updates in place
			out := row.SubscriptionRow
			return &out, nil
		}
	}
	f.seq++
	row := &board.SubscriptionView{
		SubscriptionRow: board.SubscriptionRow{
			ID:         fmt.Sprintf("sub-%03d", f.seq),
			ProjectID:  info.ProjectID,
			EntityKind: in.EntityKind,
			EntityID:   info.EntityID,
			Subscriber: in.Subscriber,
			Events:     in.Events,
			CreatedAt:  time.Now().UTC(),
		},
		ShortID: info.ShortID,
	}
	f.rows = append(f.rows, row)
	out := row.SubscriptionRow
	return &out, nil
}

// SubscriptionsOfScoped lists one subscriber's edges in scope.
func (f *fakeBoardSubs) SubscriptionsOfScoped(_ context.Context, subscriber string, scope board.SubscriptionScope) ([]board.SubscriptionView, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls["list_of"]++
	if err := f.errFor["list_of"]; err != nil {
		return nil, err
	}
	out := []board.SubscriptionView{}
	for _, row := range f.rows {
		if row.Subscriber != subscriber {
			continue
		}
		if scope.UserID != "" && f.ownerOf[rowWorkspace(f, row)] != scope.UserID {
			continue
		}
		if scope.WorkspaceID != "" && rowWorkspace(f, row) != scope.WorkspaceID {
			continue
		}
		out = append(out, *row)
	}
	return out, nil
}

// SubscriptionsForUser lists every edge the user's boards carry.
func (f *fakeBoardSubs) SubscriptionsForUser(_ context.Context, userID string) ([]board.SubscriptionView, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls["list_user"]++
	if err := f.errFor["list_user"]; err != nil {
		return nil, err
	}
	out := []board.SubscriptionView{}
	for _, row := range f.rows {
		if f.ownerOf[rowWorkspace(f, row)] == userID {
			out = append(out, *row)
		}
	}
	return out, nil
}

// UnsubscribeScoped removes the (entity, subscriber) edge in scope —
// idempotent (absent or foreign ⇒ false).
func (f *fakeBoardSubs) UnsubscribeScoped(_ context.Context, entityKind, entityID, subscriber string, scope board.SubscriptionScope) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls["unsub_entity"]++
	if err := f.errFor["unsub_entity"]; err != nil {
		return false, err
	}
	resolved := strings.TrimSpace(entityID)
	if info, ok := f.entities[strings.ToLower(entityKind)+"|"+strings.ToLower(resolved)]; ok {
		resolved = info.EntityID
	} else if !strings.Contains(resolved, "-") || len(resolved) < 8 {
		// Unresolvable short id ⇒ already unsubscribed (idempotent miss).
		return false, nil
	}
	for i, row := range f.rows {
		if row.EntityID == resolved && row.Subscriber == subscriber {
			if scope.UserID != "" && f.ownerOf[rowWorkspace(f, row)] != scope.UserID {
				return false, nil
			}
			if scope.WorkspaceID != "" && rowWorkspace(f, row) != scope.WorkspaceID {
				return false, nil
			}
			f.rows = append(f.rows[:i], f.rows[i+1:]...)
			return true, nil
		}
	}
	return false, nil
}

// DeleteSubscriptionScoped removes by row id in scope — idempotent.
func (f *fakeBoardSubs) DeleteSubscriptionScoped(_ context.Context, subID string, scope board.SubscriptionScope) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls["unsub_row"]++
	if err := f.errFor["unsub_row"]; err != nil {
		return false, err
	}
	for i, row := range f.rows {
		if row.ID == subID {
			if scope.UserID != "" && f.ownerOf[rowWorkspace(f, row)] != scope.UserID {
				return false, nil
			}
			if scope.WorkspaceID != "" && rowWorkspace(f, row) != scope.WorkspaceID {
				return false, nil
			}
			f.rows = append(f.rows[:i], f.rows[i+1:]...)
			return true, nil
		}
	}
	return false, nil
}

// rowWorkspace resolves the row's entity workspace for the scope
// filters (the fake's project index).
func rowWorkspace(f *fakeBoardSubs, row *board.SubscriptionView) string {
	for _, info := range f.entities {
		if info.EntityID == row.EntityID {
			return info.WorkspaceID
		}
	}
	return ""
}

// --- the subscriber prober fake ----------------------------------------------

// fakeSubscriberProber is the session_index consult fake (phrase
// resolution, liveness, the subtask exclusion).
type fakeSubscriberProber struct {
	mu       sync.Mutex
	resolve  map[string]string // ref (phrase/raw) → canonical
	errFor   map[string]error  // ref → refusal
	phrases  map[string]string // canonical → phrase
	degraded map[string]bool
}

func newFakeSubscriberProber() *fakeSubscriberProber {
	return &fakeSubscriberProber{
		resolve:  map[string]string{},
		errFor:   map[string]error{},
		phrases:  map[string]string{},
		degraded: map[string]bool{},
	}
}

func (p *fakeSubscriberProber) registerSession(canonical, phrase string) *fakeSubscriberProber {
	p.resolve[strings.ToLower(phrase)] = canonical
	p.resolve[canonical] = canonical
	p.phrases[canonical] = phrase
	return p
}

func (p *fakeSubscriberProber) ResolveSubscriberSession(_ context.Context, workspaceID, ref string) (string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if err := p.errFor[ref]; err != nil {
		return "", err
	}
	if id, ok := p.resolve[strings.ToLower(strings.TrimSpace(ref))]; ok {
		return id, nil
	}
	if id, ok := p.resolve[ref]; ok {
		return id, nil
	}
	return "", &board.NotFoundError{Item: "session", Identifier: ref,
		Suggestions: p.suggest(ref)}
}

// suggest renders the prober fake's did-you-mean set (the near
// registered phrases — the real consult's near-miss clause).
func (p *fakeSubscriberProber) suggest(ref string) []string {
	var out []string
	for _, phrase := range p.phrases {
		if len(phrase) >= 4 && strings.HasPrefix(strings.ToLower(phrase), strings.ToLower(ref)[:min(len(ref), 4)]) {
			out = append(out, phrase)
		}
	}
	return out
}

func (p *fakeSubscriberProber) RenderSubscriberPhrases(_ context.Context, workspaceID string, raws []string) (map[string]string, []string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := map[string]string{}
	var degraded []string
	for _, raw := range raws {
		if phrase, ok := p.phrases[raw]; ok {
			out[raw] = phrase
		} else {
			degraded = append(degraded, raw)
		}
	}
	return out, degraded
}

// --- the default fixtures (the parity matrix's allow arm) ---------------------

// defaultBoardSubsFixture resolves the parity matrix's representative
// entity (tsk-cccc3333, project p1, the user-1 board).
func defaultBoardSubsFixture() *fakeBoardSubs {
	f := newFakeBoardSubs()
	f.ownerOf = map[string]string{"ws-1": "user-1"}
	f.entities["task|tsk-cccc3333"] = &board.SubscribeEntityInfo{
		Kind: board.SubEntityTask, EntityID: "11111111-2222-3333-4444-555555555555",
		ShortID: "tsk-cccc3333", ProjectID: "p1", WorkspaceID: "ws-1",
	}
	return f
}

// defaultSubscriberProber passes the parity matrix's representative
// session phrase through (amber-falcon-naps → ses-parity-1).
func defaultSubscriberProber() *fakeSubscriberProber {
	return newFakeSubscriberProber().registerSession("ses-parity-1", "amber-falcon-naps")
}

// --- the user REST surface pins ------------------------------------------------

// newSubscriptionTestRig builds the REST router with a registry fake
// carrying the standard entity set (a live task, a live epic, a live
// project, a terminal task, a foreign project) and the prober fake
// (a manager session and a subtask session).
func newSubscriptionTestRig(t *testing.T) (*gin.Engine, *fakeBoardSubs, *fakeSubscriberProber, *fakeBoardManager) {
	t.Helper()
	svc := newFakeBoardManager()
	svc.projects = []board.Project{{
		ID: "p1", ShortID: "prj-aaaa1111", UserID: "user-1",
		Status: board.ProjectActive, TargetWorkspaceID: "ws-1",
	}}
	subs := newFakeBoardSubs()
	subs.ownerOf = map[string]string{"ws-1": "user-1", "ws-2": "user-2"}
	subs.addEntity(board.SubEntityTask, "11111111-2222-3333-4444-555555555555", "tsk-amber-falcon-glides", "p1", "ws-1", "user-1", "")
	subs.addEntity(board.SubEntityEpic, "22222222-3333-4444-5555-666666666666", "epc-bronze-otter-leaps", "p1", "ws-1", "user-1", "")
	subs.addEntity(board.SubEntityProject, "33333333-4444-5555-6666-777777777777", "prj-aaaa1111", "p1", "ws-1", "user-1", "")
	subs.addEntity(board.SubEntityTask, "44444444-5555-6666-7777-888888888888", "tsk-quill-harbor-waits", "p1", "ws-1", "user-1", "story done")
	subs.addEntity(board.SubEntityProject, "55555555-6666-7777-8888-999999999999", "prj-zzzz9999", "p9", "ws-2", "user-2", "")
	prober := newFakeSubscriberProber()
	prober.registerSession("ses-manager-1", "amber-falcon-naps")
	prober.registerSession("ses-subtask-1", "quiet-cedar-moth")
	prober.errFor["quiet-cedar-moth"] = &board.GuardError{Code: board.GuardSubscriberSubtask,
		Detail: "session is a subtask: subtasks return synchronously to their parent and never take wake-up turns"}
	r := newBoardRESTRouterWithSubs(t, svc, subs, prober)
	return r, subs, prober, svc
}

// TestBoardREST_SubscribeArmsEdgeAndListShowsIt: POST arms the edge
// (the §11 pin — "subscribe arms an edge, visible in the extended
// list"), the response renders the row phrase-addressed, and the GET
// (user-level view, sessionId given) shows it.
func TestBoardREST_SubscribeArmsEdgeAndListShowsIt(t *testing.T) {
	r, subs, _, _ := newSubscriptionTestRig(t)

	w := doBoardREST(t, r, http.MethodPost, "/api/v1/me/board/subscriptions",
		`{"entity":"task","entityId":"tsk-amber-falcon-glides","sessionId":"amber-falcon-naps"}`)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())

	var row map[string]any
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &row))
	assert.Equal(t, "subscribed", row["status"])
	assert.Equal(t, board.SubEntityTask, row["entity_kind"])
	assert.Equal(t, "tsk-amber-falcon-glides", row["short_id"])
	assert.Equal(t, "11111111-2222-3333-4444-555555555555", row["entity_id"])
	assert.Equal(t, "amber-falcon-naps", row["subscriber"], "the subscriber renders its phrase")
	assert.Empty(t, row["events"], "absent events = the whole kind vocabulary (§4: the stored form is the empty filter — the spec's empty-means-all)")
	assert.Equal(t, "ses-manager-1", subs.lastIn.Subscriber, "the row is keyed on the CANONICAL subscriber")
	assert.NotContains(t, row, "subscriber_deprecated")

	// The listing shows the armed edge (the user-level view: every
	// edge the caller's boards carry).
	w = doBoardREST(t, r, http.MethodGet, "/api/v1/me/board/subscriptions", "")
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	var list struct {
		Count         int              `json:"count"`
		Subscriptions []map[string]any `json:"subscriptions"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &list))
	require.Len(t, list.Subscriptions, 1)
	assert.Equal(t, "tsk-amber-falcon-glides", list.Subscriptions[0]["short_id"])
	assert.Equal(t, "amber-falcon-naps", list.Subscriptions[0]["subscriber"])
	assert.Empty(t, list.Subscriptions[0]["events"], "the all-events filter renders as the empty array")

	// The session-addressed view shows the same edge.
	w = doBoardREST(t, r, http.MethodGet, "/api/v1/me/board/subscriptions?sessionId=amber-falcon-naps", "")
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &list))
	assert.Len(t, list.Subscriptions, 1)
}

// TestBoardREST_SubscribeIdempotentUpsert: a re-subscribe updates the
// event set in place (§4's idempotence — the same row, the new set).
func TestBoardREST_SubscribeIdempotentUpsert(t *testing.T) {
	r, subs, _, _ := newSubscriptionTestRig(t)

	w := doBoardREST(t, r, http.MethodPost, "/api/v1/me/board/subscriptions",
		`{"entity":"epic","entityId":"epc-bronze-otter-leaps","sessionId":"amber-falcon-naps","events":["gaps","completed"]}`)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	var first map[string]any
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &first))

	w = doBoardREST(t, r, http.MethodPost, "/api/v1/me/board/subscriptions",
		`{"entity":"epic","entityId":"epc-bronze-otter-leaps","sessionId":"amber-falcon-naps","events":["gaps"]}`)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	var second map[string]any
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &second))

	assert.Equal(t, first["id"], second["id"], "re-subscribe upserts the same row, never a duplicate")
	assert.Equal(t, []any{"gaps"}, second["events"], "the event set updates")
	assert.Len(t, subs.rows, 1, "one edge, not two")
}

// TestBoardREST_SubscribeGuards: the §4 admission guards' handler arms.
func TestBoardREST_SubscribeGuards(t *testing.T) {
	r, subs, _, _ := newSubscriptionTestRig(t)

	// Unknown entity id — the #1663 near-miss rendering (404 + did-you-mean).
	w := doBoardREST(t, r, http.MethodPost, "/api/v1/me/board/subscriptions",
		`{"entity":"task","entityId":"tsk-amber-falcon-glide","sessionId":"amber-falcon-naps"}`)
	assert.Equal(t, http.StatusNotFound, w.Code, w.Body.String())
	assert.Contains(t, w.Body.String(), "not found")
	assert.Contains(t, w.Body.String(), "tsk-amber-falcon-glides", "the did-you-mean suggestion rides the body")

	// A bare UUID miss is a plain 404 (no suggestions).
	w = doBoardREST(t, r, http.MethodPost, "/api/v1/me/board/subscriptions",
		`{"entity":"task","entityId":"99999999-9999-9999-9999-999999999999","sessionId":"amber-falcon-naps"}`)
	assert.Equal(t, http.StatusNotFound, w.Code, w.Body.String())
	assert.NotContains(t, w.Body.String(), "did you mean", "a UUID miss has no near-miss clause")

	// Foreign entity (another user's board) — the perimeter's plain 404,
	// never disclosed.
	w = doBoardREST(t, r, http.MethodPost, "/api/v1/me/board/subscriptions",
		`{"entity":"project","entityId":"prj-zzzz9999","sessionId":"amber-falcon-naps"}`)
	assert.Equal(t, http.StatusNotFound, w.Code, w.Body.String())
	assert.NotContains(t, w.Body.String(), "prj-zzzz9999\"", "a foreign entity is never named back")
	assert.NotContains(t, w.Body.String(), "did you mean")

	// Terminal entity — the loud refusal with the terminal reason.
	w = doBoardREST(t, r, http.MethodPost, "/api/v1/me/board/subscriptions",
		`{"entity":"task","entityId":"tsk-quill-harbor-waits","sessionId":"amber-falcon-naps"}`)
	assert.Equal(t, http.StatusConflict, w.Code, w.Body.String())
	assert.Contains(t, w.Body.String(), "story done")
	assert.Contains(t, w.Body.String(), "entity_terminal")

	// The MCP vocabulary's "story" spelling — the wire-term teaching
	// refusal (never a silent coercion).
	w = doBoardREST(t, r, http.MethodPost, "/api/v1/me/board/subscriptions",
		`{"entity":"story","entityId":"tsk-amber-falcon-glides","sessionId":"amber-falcon-naps"}`)
	assert.Equal(t, http.StatusConflict, w.Code, w.Body.String())
	assert.Contains(t, w.Body.String(), "subscription_kind")
	assert.Contains(t, w.Body.String(), "re-send with entity", "the teaching refusal names the wire term")

	// Unknown kind — the loud refusal naming the wire enum.
	w = doBoardREST(t, r, http.MethodPost, "/api/v1/me/board/subscriptions",
		`{"entity":"sprint","entityId":"tsk-amber-falcon-glides","sessionId":"amber-falcon-naps"}`)
	assert.Equal(t, http.StatusConflict, w.Code, w.Body.String())
	assert.Contains(t, w.Body.String(), "task|epic|project")

	// Vocabulary closed: an out-of-vocabulary event refuses LOUDLY
	// BEFORE any consult (0071's discipline — no seam traffic on a bad
	// event name). The counters are snapshot-delta'd: earlier arms of
	// this pin legitimately consulted.
	beforeResolve, beforeSub := subs.calls["resolve_entity"], subs.calls["subscribe"]
	w = doBoardREST(t, r, http.MethodPost, "/api/v1/me/board/subscriptions",
		`{"entity":"task","entityId":"tsk-amber-falcon-glides","sessionId":"amber-falcon-naps","events":["renamed"]}`)
	assert.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
	assert.Contains(t, w.Body.String(), "not in the task subscription vocabulary")
	assert.Contains(t, w.Body.String(), "renamed")
	assert.Equal(t, beforeResolve, subs.calls["resolve_entity"], "the vocabulary refusal precedes the entity consult")
	assert.Equal(t, beforeSub, subs.calls["subscribe"], "nothing registered on refused vocabulary")

	// An epic/project-only event on a task refuses with the kind's own
	// vocabulary (gaps is not a story-edge term — story edges see their
	// own failed/question/done only).
	w = doBoardREST(t, r, http.MethodPost, "/api/v1/me/board/subscriptions",
		`{"entity":"task","entityId":"tsk-amber-falcon-glides","sessionId":"amber-falcon-naps","events":["gaps"]}`)
	assert.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
	assert.Contains(t, w.Body.String(), "not in the task subscription vocabulary")

	// The RETIRED names refuse loudly (the vocabulary replacement:
	// stage_changed/drain are progress, never wakes).
	w = doBoardREST(t, r, http.MethodPost, "/api/v1/me/board/subscriptions",
		`{"entity":"epic","entityId":"epc-bronze-otter-leaps","sessionId":"amber-falcon-naps","events":["drained"]}`)
	assert.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
	assert.Contains(t, w.Body.String(), "not in the epic subscription vocabulary")

	// sessionId is REQUIRED on POST (a wake edge lands in a session; a
	// REST caller is a human, not a wake target).
	w = doBoardREST(t, r, http.MethodPost, "/api/v1/me/board/subscriptions",
		`{"entity":"task","entityId":"tsk-amber-falcon-glides"}`)
	assert.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
	assert.Contains(t, w.Body.String(), "sessionId is required")

	// The subtask exclusion — refused loudly (subtasks return
	// synchronously to their parent and never take wake-up turns).
	w = doBoardREST(t, r, http.MethodPost, "/api/v1/me/board/subscriptions",
		`{"entity":"task","entityId":"tsk-amber-falcon-glides","sessionId":"quiet-cedar-moth"}`)
	assert.Equal(t, http.StatusConflict, w.Code, w.Body.String())
	assert.Contains(t, w.Body.String(), "subscriber_subtask")

	// An unknown subscriber session — 404 with did-you-mean.
	w = doBoardREST(t, r, http.MethodPost, "/api/v1/me/board/subscriptions",
		`{"entity":"task","entityId":"tsk-amber-falcon-glides","sessionId":"no-such-session"}`)
	assert.Equal(t, http.StatusNotFound, w.Code, w.Body.String())
}

// TestBoardREST_SubscribeCap32: the storm backstop (§4's cap — the
// store counts DISTINCT subscribers; the fake mirrors it).
func TestBoardREST_SubscribeCap32(t *testing.T) {
	r, subs, prober, _ := newSubscriptionTestRig(t)
	// Arm 32 distinct subscribers on the task.
	for i := 0; i < 32; i++ {
		ref := fmt.Sprintf("ses-watcher-%02d", i)
		prober.registerSession(ref, fmt.Sprintf("watcher-phrase-%02d", i))
		w := doBoardREST(t, r, http.MethodPost, "/api/v1/me/board/subscriptions",
			fmt.Sprintf(`{"entity":"task","entityId":"tsk-amber-falcon-glides","sessionId":%q}`, ref))
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	}
	require.Len(t, subs.rows, 32)

	// The 33rd distinct subscriber refuses; the 32nd re-subscribing
	// still upserts (only a NEW subscriber can breach the cap).
	w := doBoardREST(t, r, http.MethodPost, "/api/v1/me/board/subscriptions",
		`{"entity":"task","entityId":"tsk-amber-falcon-glides","sessionId":"amber-falcon-naps"}`)
	assert.Equal(t, http.StatusConflict, w.Code, w.Body.String())
	assert.Contains(t, w.Body.String(), "subscription_cap")
	w = doBoardREST(t, r, http.MethodPost, "/api/v1/me/board/subscriptions",
		`{"entity":"task","entityId":"tsk-amber-falcon-glides","sessionId":"ses-watcher-00","events":["failed"]}`)
	assert.Equal(t, http.StatusOK, w.Code, w.Body.String())
}

// TestBoardREST_UnsubscribeByIdIdempotent: DELETE by row id removes
// the edge; the repeat (and a foreign row) answer not_subscribed —
// never an error (the unsubscribe_session contract).
func TestBoardREST_UnsubscribeByIdIdempotent(t *testing.T) {
	r, _, _, _ := newSubscriptionTestRig(t)
	w := doBoardREST(t, r, http.MethodPost, "/api/v1/me/board/subscriptions",
		`{"entity":"task","entityId":"tsk-amber-falcon-glides","sessionId":"amber-falcon-naps"}`)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	var row map[string]any
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &row))
	subID := row["id"].(string)

	w = doBoardREST(t, r, http.MethodDelete, "/api/v1/me/board/subscriptions/"+subID, "")
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Contains(t, w.Body.String(), `"unsubscribed"`)

	w = doBoardREST(t, r, http.MethodDelete, "/api/v1/me/board/subscriptions/"+subID, "")
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Contains(t, w.Body.String(), `"not_subscribed"`, "the repeat is a clean no-op")

	// The edge is gone from the listing (the §11 pin's second half).
	w = doBoardREST(t, r, http.MethodGet, "/api/v1/me/board/subscriptions", "")
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Contains(t, w.Body.String(), `"count":0`)
}

// TestBoardREST_ListScoping: ?sessionId= narrows to that session's
// outbound edges; omitted lists the user's every edge (R7 — the
// user-level view); an unknown session is a 404.
func TestBoardREST_ListScoping(t *testing.T) {
	r, _, prober, _ := newSubscriptionTestRig(t)
	prober.registerSession("ses-other-1", "bronze-otter-spies")

	// Two edges: the manager watches the task, another session watches
	// the epic.
	w := doBoardREST(t, r, http.MethodPost, "/api/v1/me/board/subscriptions",
		`{"entity":"task","entityId":"tsk-amber-falcon-glides","sessionId":"amber-falcon-naps"}`)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	w = doBoardREST(t, r, http.MethodPost, "/api/v1/me/board/subscriptions",
		`{"entity":"epic","entityId":"epc-bronze-otter-leaps","sessionId":"bronze-otter-spies"}`)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())

	var list struct {
		Count         int              `json:"count"`
		Subscriptions []map[string]any `json:"subscriptions"`
	}
	// Omitted: the user's every edge (both subscribers).
	w = doBoardREST(t, r, http.MethodGet, "/api/v1/me/board/subscriptions", "")
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &list))
	assert.Len(t, list.Subscriptions, 2)

	// sessionId: that session's outbound edges only.
	w = doBoardREST(t, r, http.MethodGet, "/api/v1/me/board/subscriptions?sessionId=bronze-otter-spies", "")
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &list))
	require.Len(t, list.Subscriptions, 1)
	assert.Equal(t, "epc-bronze-otter-leaps", list.Subscriptions[0]["short_id"])

	// A raw session id works too (phrases resolve, canonical passes).
	w = doBoardREST(t, r, http.MethodGet, "/api/v1/me/board/subscriptions?sessionId=ses-manager-1", "")
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &list))
	require.Len(t, list.Subscriptions, 1)
	assert.Equal(t, "tsk-amber-falcon-glides", list.Subscriptions[0]["short_id"])

	// Unknown session: 404.
	w = doBoardREST(t, r, http.MethodGet, "/api/v1/me/board/subscriptions?sessionId=no-such-session", "")
	assert.Equal(t, http.StatusNotFound, w.Code, w.Body.String())
}

// TestBoardREST_RetiredSessionIDFormsAnswerTyped400: full session ids
// (opencode ses_…, pi's dashless UUID) and #1745 hash short ids are
// retired inputs (owner decision 2026-12-31) — subscribe and the
// session-scoped list answer the typed 400 session_id_format_retired
// before any subscriber consult or store write, never echoing the value.
func TestBoardREST_RetiredSessionIDFormsAnswerTyped400(t *testing.T) {
	for _, ref := range []string{"ses_ed9183a46ffeRiNw2PddpL5dAA", "0123456789abcdef0123456789abcdef", "oc-ab12cd34"} {
		t.Run(ref, func(t *testing.T) {
			r, subs, _, _ := newSubscriptionTestRig(t)
			check := func(body string) {
				t.Helper()
				var got struct {
					Code  string `json:"code"`
					Error string `json:"error"`
				}
				require.NoError(t, json.Unmarshal([]byte(body), &got), body)
				assert.Equal(t, "session_id_format_retired", got.Code)
				assert.Contains(t, got.Error, "phrase")
				assert.NotContains(t, body, ref, "the retired value is never echoed")
			}

			w := doBoardREST(t, r, http.MethodPost, "/api/v1/me/board/subscriptions",
				`{"entity":"task","entityId":"tsk-amber-falcon-glides","sessionId":"`+ref+`"}`)
			require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
			check(w.Body.String())

			w = doBoardREST(t, r, http.MethodGet, "/api/v1/me/board/subscriptions?sessionId="+ref, "")
			require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
			check(w.Body.String())

			subs.mu.Lock()
			defer subs.mu.Unlock()
			assert.Zero(t, subs.calls["subscribe"], "no store write for a retired subscriber id")
			assert.Empty(t, subs.rows)
		})
	}
}

// TestBoardREST_SubscriptionsUnwired: the unwired-store posture —
// construction and route registration move together in app.go; a nil
// store answers 503 loudly on every arm (never a silent empty).
func TestBoardREST_SubscriptionsUnwired(t *testing.T) {
	svc := newFakeBoardManager()
	h := NewBoardHandler(svc) // no SetBoardSubscriptions
	gin.SetMode(gin.TestMode)
	r := gin.New()
	g := r.Group("/api/v1/me")
	g.Use(func(c *gin.Context) { c.Set("userID", "user-1"); c.Next() })
	bb := g.Group("/board")
	bb.POST("/subscriptions", h.BoardSubscribe)
	bb.GET("/subscriptions", h.BoardListSubscriptions)
	bb.DELETE("/subscriptions/:subId", h.BoardUnsubscribe)

	for _, arm := range []struct {
		method, path, body string
	}{
		{http.MethodPost, "/api/v1/me/board/subscriptions", `{"entity":"task","entityId":"tsk-x","sessionId":"s"}`},
		{http.MethodGet, "/api/v1/me/board/subscriptions", ""},
		{http.MethodDelete, "/api/v1/me/board/subscriptions/sub-1", ""},
	} {
		w := doBoardREST(t, r, arm.method, arm.path, arm.body)
		assert.Equal(t, http.StatusServiceUnavailable, w.Code, arm.path)
		assert.Contains(t, w.Body.String(), "unavailable", arm.path)
	}
}

// --- the internal automation twins ---------------------------------------------

// TestBoardAutomation_BoardSubscriptionTwins: the pod-identity routes
// the agentd MCP tools speak — POST with sessionId riding the body
// (boardManagerPost's stamp), GET ?sessionId= (the extended
// list_subscriptions' consult), the entity-addressed DELETE
// (unsubscribe_board's one wire call), and the row-id twin. Same
// guards, same rendering — the perimeter is the POD's workspace.
func TestBoardAutomation_BoardSubscriptionTwins(t *testing.T) {
	svc := newFakeBoardService()
	mgr := newFakeBoardManager()
	subs := newFakeBoardSubs()
	subs.ownerOf = map[string]string{"ws-1": "user-1"}
	subs.addEntity(board.SubEntityTask, "11111111-2222-3333-4444-555555555555", "tsk-amber-falcon-glides", "p1", "ws-1", "user-1", "")
	prober := newFakeSubscriberProber()
	prober.registerSession("ses-manager-1", "amber-falcon-naps")
	r := newBoardAutomationRouterWithSubs(t, svc, mgr, subs, prober)

	// POST: sessionId rides the BODY (the agentd wire shape —
	// boardManagerPost stamps it; boardSessionID reads body second).
	w := doBoard(t, r, http.MethodPost, "/internal/v1/automation/board/subscriptions",
		`{"workspaceID":"ws-1","entity":"task","entityId":"tsk-amber-falcon-glides","sessionId":"amber-falcon-naps","events":["done","failed"]}`)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	var row map[string]any
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &row))
	assert.Equal(t, "subscribed", row["status"])
	assert.Equal(t, "tsk-amber-falcon-glides", row["short_id"])
	assert.Equal(t, "amber-falcon-naps", row["subscriber"])
	assert.Equal(t, []any{"done", "failed"}, row["events"])
	assert.Equal(t, "ses-manager-1", subs.lastIn.Subscriber, "the canonical subscriber is stored")

	// GET: the session-addressed listing (the extended
	// list_subscriptions' board consult feeds on this) — workspaceID
	// rides the query (the pod seam's structural binding).
	w = doBoard(t, r, http.MethodGet, "/internal/v1/automation/board/subscriptions?workspaceID=ws-1&sessionId=amber-falcon-naps", "")
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	var list struct {
		Count         int              `json:"count"`
		Subscriptions []map[string]any `json:"subscriptions"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &list))
	require.Len(t, list.Subscriptions, 1)
	assert.Equal(t, "tsk-amber-falcon-glides", list.Subscriptions[0]["short_id"])

	// GET without sessionId: 400 — the consult is subscriber-addressed.
	w = doBoard(t, r, http.MethodGet, "/internal/v1/automation/board/subscriptions?workspaceID=ws-1", "")
	assert.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())

	// DELETE by entity: the MCP unsubscribe_board leg's ONE wire call
	// (entity + entityId on the query, the subscriber on sessionId).
	w = doBoard(t, r, http.MethodDelete,
		"/internal/v1/automation/board/subscriptions?workspaceID=ws-1&sessionId=amber-falcon-naps&entity=task&entityId=tsk-amber-falcon-glides", "")
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Contains(t, w.Body.String(), `"unsubscribed"`)
	assert.Len(t, subs.rows, 0, "the edge is gone")

	// The idempotent miss: not_subscribed, never an error.
	w = doBoard(t, r, http.MethodDelete,
		"/internal/v1/automation/board/subscriptions?workspaceID=ws-1&sessionId=amber-falcon-naps&entity=task&entityId=tsk-amber-falcon-glides", "")
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Contains(t, w.Body.String(), `"not_subscribed"`)

	// The row-id twin (the user surface's DELETE shape).
	w = doBoard(t, r, http.MethodPost, "/internal/v1/automation/board/subscriptions",
		`{"workspaceID":"ws-1","entity":"task","entityId":"tsk-amber-falcon-glides","sessionId":"amber-falcon-naps"}`)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &row))
	w = doBoard(t, r, http.MethodDelete, "/internal/v1/automation/board/subscriptions/"+row["id"].(string)+"?workspaceID=ws-1", "")
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Contains(t, w.Body.String(), `"unsubscribed"`)
}

// TestBoardAutomation_BoardSubscriptionGuardParity: the twins render
// the same guard classes the user surface renders (parity by
// construction — the shared renderBoardError path), and the pod
// perimeter holds (a foreign-workspace entity is the plain 404).
func TestBoardAutomation_BoardSubscriptionGuardParity(t *testing.T) {
	svc := newFakeBoardService()
	mgr := newFakeBoardManager()
	subs := newFakeBoardSubs()
	subs.ownerOf = map[string]string{"ws-1": "user-1", "ws-2": "user-2"}
	subs.addEntity(board.SubEntityTask, "44444444-5555-6666-7777-888888888888", "tsk-quill-harbor-waits", "p1", "ws-1", "user-1", "story failed")
	subs.addEntity(board.SubEntityProject, "55555555-6666-7777-8888-999999999999", "prj-zzzz9999", "p9", "ws-2", "user-2", "")
	prober := newFakeSubscriberProber()
	prober.registerSession("ses-manager-1", "amber-falcon-naps")
	r := newBoardAutomationRouterWithSubs(t, svc, mgr, subs, prober)

	// Terminal entity: the loud 409 with the terminal reason.
	w := doBoard(t, r, http.MethodPost, "/internal/v1/automation/board/subscriptions",
		`{"workspaceID":"ws-1","entity":"task","entityId":"tsk-quill-harbor-waits","sessionId":"amber-falcon-naps"}`)
	assert.Equal(t, http.StatusConflict, w.Code, w.Body.String())
	assert.Contains(t, w.Body.String(), "entity_terminal")

	// Foreign workspace entity (the pod perimeter): the plain 404.
	w = doBoard(t, r, http.MethodPost, "/internal/v1/automation/board/subscriptions",
		`{"workspaceID":"ws-1","entity":"project","entityId":"prj-zzzz9999","sessionId":"amber-falcon-naps"}`)
	assert.Equal(t, http.StatusNotFound, w.Code, w.Body.String())

	// The MCP "story" spelling refuses on the wire surface too.
	w = doBoard(t, r, http.MethodPost, "/internal/v1/automation/board/subscriptions",
		`{"workspaceID":"ws-1","entity":"story","entityId":"tsk-quill-harbor-waits","sessionId":"amber-falcon-naps"}`)
	assert.Equal(t, http.StatusConflict, w.Code, w.Body.String())
	assert.Contains(t, w.Body.String(), "subscription_kind")

	// A subtask subscriber refuses loudly.
	prober.errFor["quiet-cedar-moth"] = &board.GuardError{Code: board.GuardSubscriberSubtask,
		Detail: "session is a subtask: subtasks return synchronously to their parent and never take wake-up turns"}
	w = doBoard(t, r, http.MethodPost, "/internal/v1/automation/board/subscriptions",
		`{"workspaceID":"ws-1","entity":"task","entityId":"tsk-quill-harbor-waits","sessionId":"quiet-cedar-moth"}`)
	assert.Equal(t, http.StatusConflict, w.Code, w.Body.String())
	assert.Contains(t, w.Body.String(), "subscriber_subtask")

	// sessionId is required (the agentd stamps it; a missing stamp is
	// a 400, never a guess).
	w = doBoard(t, r, http.MethodPost, "/internal/v1/automation/board/subscriptions",
		`{"workspaceID":"ws-1","entity":"task","entityId":"tsk-quill-harbor-waits"}`)
	assert.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
	assert.Contains(t, w.Body.String(), "sessionId is required")
}
