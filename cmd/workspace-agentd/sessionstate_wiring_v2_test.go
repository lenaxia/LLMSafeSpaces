// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

// sessionstate_wiring_v2_test.go — the 2.x-generation pins for the
// authority's opencode seams (the 2026-12-11 delivery incident: every
// message to an opencode 2.4.5 pod failed admission with "admission
// exhausted retries" because the admitter and the actor's session verbs
// still POSTed the V1 routes the 2.x server deleted — 405).
//
// The fake2xAgent serves ONLY the 2.x routes with the live-validated
// 2.4.5 shapes (pod 9ed38c9f, 2026-12-11): the /api/info body-read that
// resolves the generation pin, the KEYED inbox prompt (a client-supplied
// id is honored verbatim and re-POSTing the same id is a NO-OP — the
// upsert semantics the V1 messageID field provided), the session verbs
// (create/rename/delete/interrupt), the model route, and the message
// list the sync-send's bounded await polls. Every non-/api route answers
// 405 — the deleted-V1 posture the incident rode on, so a V1 arm that
// runs against this fake fails exactly the way production did.
//
// Born-red: the actor pins (Send/Interrupt/Create/Delete/Rename) compile
// against the pre-fix tree (the #2238 gen field already exists) and fail
// behaviorally — the V1 routes 405. The admitter pins are compile-stage
// red pre-fix (the client/gen fields are new), with the pre-fix
// mechanism pinned by TestOpencodeAdmitter_V1Route405sOn2x (the bare
// construction — nil gen, the V1 arm — reproduces the incident's exact
// failure against a 2.x-only server).

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	abiv1 "github.com/lenaxia/llmsafespaces/pkg/abi/v1"
	"github.com/stretchr/testify/require"
)

const fake2xPassword = "pw2x"

// fake2xAgent is the 2.4.5 HttpApi stand-in: /api/* routes only, V1
// routes 405. Records every write for the pins.
type fake2xAgent struct {
	mu sync.Mutex

	nextID      int
	prompts     map[string]string // inbox id -> text (KEYED: idempotent by id)
	promptOrder []string          // distinct inbox ids, admission order
	promptMeta  map[string]string // inbox id -> delivery mode
	models      map[string]string // session -> recorded model body
	created     []string          // titles of POST /api/session calls
	renamed     map[string]string
	deleted     []string
	interrupted []string
}

func newFake2xAgent(t *testing.T) *fake2xAgent {
	t.Helper()
	f := &fake2xAgent{
		nextID:     1,
		prompts:    map[string]string{},
		promptMeta: map[string]string{},
		models:     map[string]string{},
		renamed:    map[string]string{},
	}
	srv := httptest.NewServer(f.handler())
	t.Cleanup(srv.Close)
	old := agentAddrAtomic.Load().(string)
	agentAddrAtomic.Store(srv.URL)
	t.Cleanup(func() { agentAddrAtomic.Store(old) })
	return f
}

// resolve2xGen builds the pod-side client + the shared generation pin,
// resolved against the fake's /api/info (the #2238 probe discipline),
// and stores the process latch — production's converged state (both
// resolve from the same /api/info body-read).
func resolve2xGen(t *testing.T) (*OpenCodeClient, *ocAskGeneration) {
	t.Helper()
	oc := &OpenCodeClient{password: fake2xPassword, client: &http.Client{}}
	gen := newOCAskGeneration(oc)
	require.True(t, gen.v2(context.Background()),
		"the fake's /api/info must resolve the 2.x generation (the pin the arms dispatch on)")
	old := agentdServerGeneration.Load()
	agentdServerGeneration.Store(true)
	t.Cleanup(func() { agentdServerGeneration.Store(old) })
	return oc, gen
}

func (f *fake2xAgent) mint(prefix string) string {
	f.nextID++
	return fmt.Sprintf("%s_fake%d", prefix, f.nextID)
}

func (f *fake2xAgent) handler() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		user, pass, ok := r.BasicAuth()
		if !ok || user != "opencode" || pass != fake2xPassword {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		path := r.URL.Path
		if !strings.HasPrefix(path, "/api/") {
			// The deleted-V1 posture (2.4.5): the V1 routes are gone.
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		switch {
		case r.Method == http.MethodGet && path == "/api/info":
			writeJSON2x(w, map[string]any{"version": "2.4.5", "pid": 1})

		case r.Method == http.MethodPost && strings.HasSuffix(path, "/prompt"):
			sid := strings.TrimSuffix(strings.TrimPrefix(path, "/api/session/"), "/prompt")
			var body struct {
				Text     string `json:"text"`
				Delivery string `json:"delivery"`
				ID       string `json:"id"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			f.mu.Lock()
			id := body.ID
			if id == "" {
				id = f.mint("msg")
				f.prompts[id] = body.Text
				f.promptOrder = append(f.promptOrder, id)
				f.promptMeta[id] = body.Delivery
			} else if _, exists := f.prompts[id]; !exists {
				// A first-POST keyed id: the inbox adopts it verbatim.
				f.prompts[id] = body.Text
				f.promptOrder = append(f.promptOrder, id)
				f.promptMeta[id] = body.Delivery
			}
			// A re-POST of an existing id is the IDEMPOTENT no-op
			// (live-verified: the existing exchange returns, no second
			// user message).
			f.mu.Unlock()
			writeJSON2x(w, map[string]any{"data": map[string]any{
				"id":        id,
				"sessionID": sid,
				"type":      "user",
				"payload":   map[string]any{"text": f.prompts[id]},
				"delivery":  f.promptMeta[id],
			}})

		case r.Method == http.MethodPost && strings.HasSuffix(path, "/model"):
			sid := strings.TrimSuffix(strings.TrimPrefix(path, "/api/session/"), "/model")
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			raw, _ := json.Marshal(body["model"])
			f.mu.Lock()
			f.models[sid] = string(raw)
			f.mu.Unlock()
			w.WriteHeader(http.StatusNoContent)

		case r.Method == http.MethodGet && strings.HasSuffix(path, "/message"):
			// The sync-send's await poll: descending rows with the
			// turn's terminal assistant + idle records above the user
			// anchor.
			f.mu.Lock()
			rows := []map[string]any{}
			for i := len(f.promptOrder) - 1; i >= 0; i-- {
				id := f.promptOrder[i]
				rows = append(rows,
					map[string]any{
						"id": f.mint("asst"), "type": "assistant",
						"finish": "stop",
						"model":  map[string]any{"id": "m", "providerID": "p"},
						"content": []map[string]any{
							{"type": "text", "text": "fixture 2x reply"},
						},
					},
					map[string]any{"id": f.mint("idle"), "type": "idle", "outcome": "succeeded"},
					map[string]any{"id": id, "type": "user", "text": f.prompts[id]},
				)
			}
			f.mu.Unlock()
			writeJSON2x(w, map[string]any{"data": rows, "cursor": map[string]any{"next": nil}})

		case r.Method == http.MethodPost && path == "/api/session":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			title, _ := body["title"].(string)
			f.mu.Lock()
			f.created = append(f.created, title)
			id := f.mint("ses")
			f.mu.Unlock()
			writeJSON2x(w, map[string]any{"data": map[string]any{
				"id": id, "title": title,
				"time": map[string]int64{"created": time.Now().UnixMilli()},
			}})

		case r.Method == http.MethodPatch && strings.HasPrefix(path, "/api/session/"):
			sid := strings.TrimPrefix(path, "/api/session/")
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			title, _ := body["title"].(string)
			f.mu.Lock()
			f.renamed[sid] = title
			f.mu.Unlock()
			w.WriteHeader(http.StatusNoContent)

		case r.Method == http.MethodDelete && strings.HasPrefix(path, "/api/session/"):
			sid := strings.TrimPrefix(path, "/api/session/")
			f.mu.Lock()
			f.deleted = append(f.deleted, sid)
			f.mu.Unlock()
			w.WriteHeader(http.StatusNoContent)

		case r.Method == http.MethodPost && strings.HasSuffix(path, "/interrupt"):
			sid := strings.TrimSuffix(strings.TrimPrefix(path, "/api/session/"), "/interrupt")
			f.mu.Lock()
			f.interrupted = append(f.interrupted, sid)
			f.mu.Unlock()
			writeJSON2x(w, map[string]any{"interrupted": true})

		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}
}

func (f *fake2xAgent) promptCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.promptOrder)
}

func (f *fake2xAgent) promptText(id string) (string, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	t, ok := f.prompts[id]
	return t, ok
}

func (f *fake2xAgent) recorded(key string) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	switch key {
	case "created":
		return append([]string(nil), f.created...)
	case "deleted":
		return append([]string(nil), f.deleted...)
	case "interrupted":
		return append([]string(nil), f.interrupted...)
	}
	return nil
}

func (f *fake2xAgent) renamedTitle(sid string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.renamed[sid]
}

func writeJSON2x(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

// TestOpencodeAdmitter_V1Route405sOn2x pins the incident's mechanism:
// the V1 admission POST against a 2.x-only server fails with the 405
// the live pod answered — the bare construction (nil gen) keeps the V1
// arm, exactly the pre-fix production posture.
func TestOpencodeAdmitter_V1Route405sOn2x(t *testing.T) {
	newFake2xAgent(t)
	adm := opencodeAdmitter{password: fake2xPassword}
	_, err := adm.Admit(context.Background(), "ses_fake2x_1", "msg_entry_1", "hello", "", time.Time{})
	require.Error(t, err, "the V1 admission route is deleted on 2.x — the incident's exact failure")
	require.Contains(t, err.Error(), "405")
}

// TestOpencodeAdmitter_V2KeyedPromptAdmits pins the 2.x admission arm:
// the keyed inbox prompt lands (the entry-derived messageID is the
// inbox id — the V1 keyed-upsert semantics preserved), the returned id
// is the ledger's promotion-correlation key, and the pre-prompt model
// set still crosses on the generation-neutral route.
func TestOpencodeAdmitter_V2KeyedPromptAdmits(t *testing.T) {
	f := newFake2xAgent(t)
	oc, gen := resolve2xGen(t)
	adm := opencodeAdmitter{password: fake2xPassword, client: oc, gen: gen}

	id, err := adm.Admit(context.Background(), "ses_fake2x_1", "msg_entry_1", "hello v2", "p/m", time.Time{})
	require.NoError(t, err, "the 2.x arm must admit through the inbox prompt (was: the V1 route's 405 → admission exhausted retries)")
	require.Equal(t, "msg_entry_1", id, "the keyed id IS the returned store id — the ledger's promotion correlation key")

	text, ok := f.promptText("msg_entry_1")
	require.True(t, ok, "the prompt reached the 2.x inbox")
	require.Contains(t, text, "hello v2", "the delivery text rides the prompt (the disk notice may prepend)")
	require.Equal(t, 1, f.promptCount(), "one admission, one inbox item")

	// Idempotence (the retry ladder's exactly-once): a re-Admit of the
	// same entry key is the keyed no-op — no second user message.
	id2, err := adm.Admit(context.Background(), "ses_fake2x_1", "msg_entry_1", "hello v2", "", time.Time{})
	require.NoError(t, err)
	require.Equal(t, "msg_entry_1", id2)
	require.Equal(t, 1, f.promptCount(), "the inbox dedupes by id — the re-drive may not duplicate")
}

// TestOpencodeActor_V2Pins pins the actor's session verbs on the 2.x
// arm: the sync send (prompt + await → the flat message), the interrupt
// (the 2.x interrupt route), create, rename, and delete — every V1
// route these arms used is deleted on 2.x (the incident's 405 class).
func TestOpencodeActor_V2Pins(t *testing.T) {
	f := newFake2xAgent(t)
	_, gen := resolve2xGen(t)
	actor := opencodeActor{password: fake2xPassword, gen: gen}
	ctx := context.Background()
	const sid = "ses_fake2x_1"

	t.Run("Send", func(t *testing.T) {
		res, err := actor.Act(ctx, sid, &abiv1.ActionRequest{
			SessionId: sid,
			Action:    &abiv1.ActionRequest_Send{Send: &abiv1.SendAction{Text: "act hello"}},
		})
		require.NoError(t, err, "the 2.x sync send rides the ported seam (prompt + bounded await)")
		msg := res.GetSend().GetMessage()
		require.NotEmpty(t, msg.GetId(), "the awaited terminal assistant message's id")
		require.Equal(t, "fixture 2x reply", msg.GetText())
		require.Equal(t, sid, msg.GetSessionId())
	})

	t.Run("Interrupt", func(t *testing.T) {
		_, err := actor.Act(ctx, sid, &abiv1.ActionRequest{
			SessionId: sid,
			Action:    &abiv1.ActionRequest_Interrupt{Interrupt: &abiv1.InterruptAction{}},
		})
		require.NoError(t, err, "the 2.x interrupt route (the V1 abort route is deleted)")
		require.Equal(t, []string{sid}, f.recorded("interrupted"))
	})

	t.Run("Create", func(t *testing.T) {
		res, err := actor.Act(ctx, "", &abiv1.ActionRequest{
			Action: &abiv1.ActionRequest_CreateSession{CreateSession: &abiv1.CreateSessionAction{Title: "v2 created"}},
		})
		require.NoError(t, err, "the 2.x create route (the V1 POST /session route is deleted)")
		require.NotEmpty(t, res.GetCreateSession().GetSession().GetId())
		require.Equal(t, "v2 created", res.GetCreateSession().GetSession().GetTitle())
	})

	t.Run("Rename", func(t *testing.T) {
		_, err := actor.Act(ctx, sid, &abiv1.ActionRequest{
			SessionId: sid,
			Action:    &abiv1.ActionRequest_RenameSession{RenameSession: &abiv1.RenameSessionAction{Title: "v2 renamed"}},
		})
		require.NoError(t, err, "the 2.x rename route (the V1 PATCH route is deleted)")
		require.Equal(t, "v2 renamed", f.renamedTitle(sid))
	})

	t.Run("Delete", func(t *testing.T) {
		_, err := actor.Act(ctx, sid, &abiv1.ActionRequest{
			SessionId: sid,
			Action:    &abiv1.ActionRequest_DeleteSession{DeleteSession: &abiv1.DeleteSessionAction{}},
		})
		require.NoError(t, err, "the 2.x delete route (the V1 DELETE route is deleted)")
		require.Equal(t, []string{sid}, f.recorded("deleted"))
	})
}

// TestOpencodeActor_V2Send_UnexpressibleModelDegrades pins the 2.x Send
// arm's model-selector discipline (review r1): the selector obeys the
// SAME expressibility rules as the V1 arm's MessageModelOverrideWire.
// Expressible (provider+model) → the 2.x session-model route fires with
// the derived ref; unexpressible (a bare flat modelID with no provider
// — the exact shape the pre-fix raw derivation turned into a
// SplitModelRef failure that 502'd the whole send, where V1 silently
// degraded) → "" → NO model route call, the session default applies,
// and the prompt still lands (the API-side extractPromptModel contract:
// "a bad selector should degrade to default-model routing, not reject
// the user's message").
func TestOpencodeActor_V2Send_UnexpressibleModelDegrades(t *testing.T) {
	f := newFake2xAgent(t)
	_, gen := resolve2xGen(t)
	actor := opencodeActor{password: fake2xPassword, gen: gen}
	ctx := context.Background()

	t.Run("bare modelID degrades to the session default", func(t *testing.T) {
		const sid = "ses_fake2x_bare"
		res, err := actor.Act(ctx, sid, &abiv1.ActionRequest{
			SessionId: sid,
			Action: &abiv1.ActionRequest_Send{Send: &abiv1.SendAction{
				Text:  "hello bare",
				Model: &abiv1.ModelRef{Id: "glm-bare"}, // no provider: unexpressible
			}},
		})
		require.NoError(t, err, "an unexpressible selector must degrade to default-model routing, never reject the send")
		require.NotEmpty(t, res.GetSend().GetMessage().GetId(), "the prompt landed and the turn was awaited")
		f.mu.Lock()
		_, modelCalled := f.models[sid]
		f.mu.Unlock()
		require.False(t, modelCalled,
			"an unexpressible model selector makes NO model-route call — the session default applies (the V1 arm's omit-the-field discipline)")
	})

	t.Run("expressible selector still selects", func(t *testing.T) {
		const sid = "ses_fake2x_ref"
		res, err := actor.Act(ctx, sid, &abiv1.ActionRequest{
			SessionId: sid,
			Action: &abiv1.ActionRequest_Send{Send: &abiv1.SendAction{
				Text:  "hello ref",
				Model: &abiv1.ModelRef{Id: "glm-5.3", Provider: "thekaocloud"},
			}},
		})
		require.NoError(t, err)
		require.NotEmpty(t, res.GetSend().GetMessage().GetId())
		f.mu.Lock()
		modelBody, modelCalled := f.models[sid]
		f.mu.Unlock()
		require.True(t, modelCalled, "an expressible selector sets the session model before the send")
		require.Contains(t, modelBody, "glm-5.3")
		require.Contains(t, modelBody, "thekaocloud")
	})
}

// TestSessionInterrupter_2xPodInterrupts pins the #1342 force-path
// interrupt's generation dispatch (review r1+r2): newSessionInterrupter
// must route through the seam client's Abort (2.x: POST
// /api/session/:id/interrupt; 1.x: the pinned V1 abort) AND construct
// the client PER CALL — production's construction sites run during
// the boot window (before /api/info answers), so a client captured at
// closure-construction is pinned V1 for the process lifetime
// (WithServerGeneration(false) freezes the unresolved verdict; probed:
// Abort 405s the deleted V1 route even after the latch resolves).
// THE ORDER IS THE PIN: the interrupter is constructed with the latch
// UNRESOLVED (V1, the boot-window truth), the probe lands (latch →
// true), and only then does the interrupt fire — it must reach the
// 2.x interrupt route, never the frozen V1 verdict.
func TestSessionInterrupter_2xPodInterrupts(t *testing.T) {
	f := newFake2xAgent(t)
	// The boot-window state: the latch UNRESOLVED (false — the V1
	// verdict a boot-window construction would capture).
	old := agentdServerGeneration.Load()
	agentdServerGeneration.Store(false)
	t.Cleanup(func() { agentdServerGeneration.Store(old) })
	interrupt := newSessionInterrupter(fake2xPassword)
	const sid = "ses_fake2x_intr"

	// The /api/info probe lands mid-process (pinServerGenerationWhenKnown
	// converges): the latch flips true AFTER the interrupter exists —
	// exactly production's ordering.
	agentdServerGeneration.Store(true)

	err := interrupt(context.Background(), sid)
	require.NoError(t, err, "the force-path interrupt must reach the 2.x interrupt route (the V1 abort route 405s — the pre-fix silent failure)")
	require.Equal(t, []string{sid}, f.recorded("interrupted"),
		"the 2.x interrupt route fired for the session")
}
