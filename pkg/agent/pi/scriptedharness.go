// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build integration

package pi

// scriptedharness.go — the pi leg's EXPORTED scripted harness double
// for the harness-behavior contract suites (tests/harness/…,
// tests/harness/README.md's construction note: the per-harness doubles
// are the adapters' domain — the suite imports this constructor instead
// of duplicating pi's wire shapes). The in-package fixture transport
// (fixture_test.go) stays the recorded-transcript reference for the
// in-package pins; this double is the SCRIPTED variant the contract
// suites arm per attempt: one ScriptedTurn per prompt attempt (the
// settled reply or one failure class of the L1 closed enum), the real
// prompt→settle→authoritative-read sequence driven through the
// production Adapter (Send, not a bespoke path).
//
// Wire knowledge stays HERE (the adapter's domain): the .jsonl session
// file, the command envelopes, the event script. A contract suite sees
// only ScriptedTurn + the Transport it arms.

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/lenaxia/llmsafespaces/pkg/agent"
)

// ScriptedTurn is one scripted prompt outcome in the harness-agnostic
// contract vocabulary (the same fields every in-tree scripted double
// accepts; each adapter translates it into its own wire):
//
//	Text        settled — the assistant's reply text (a text part rides the
//	             transcript and the Send response).
//	Verbatim    failed — the verbatim provider error text; pi persists it
//	             on stopReason=error (the durable failure marker).
//	ZeroPart    the born-red silence class — the empty-completion shape
//	             (content=[], clean stop, NO error marker): the
//	             translation must repair it into a typed failure.
//	Partial     the partial-stream death — content WAS emitted, then the
//	             stream broke; the failure marker rides the PARTIAL
//	             message and the content must survive the translation.
//	PartialText the partial arm's emitted content (scriptedPartialText
//	             when empty).
//	Tool        the tool-call arm (the meta-action suite's edit-execution
//	             leg): the assistant's turn makes ONE tool call and the
//	             tool result lands as the sibling toolResult record —
//	             IsError discriminates the apply arm from the typed
//	             part-level failure arm (MA-1, docs/harness-behavior-
//	             contract.md §2.11).
type ScriptedTurn struct {
	Text        string
	Verbatim    string
	ZeroPart    bool
	Partial     bool
	PartialText string
	Tool        *ScriptedToolCall
}

// ScriptedToolCall is one scripted tool call + its result. pi's wire:
// the assistant message carries a `toolCall` content block (id/name/
// arguments) and the result arrives as a SEPARATE toolResult record
// the history translation fuses by toolCallId (pkg/agent/pi/
// translate.go's fusion pass) — the scripted double writes both.
type ScriptedToolCall struct {
	Name    string // the tool name (e.g. "edit")
	Args    string // the arguments JSON object text (e.g. {"path":…, "oldString":…})
	Result  string // the result's text content (the output / the verbatim failure text)
	IsError bool   // true = the typed part-level failure arm (ToolStatusError)
}

// assistantMessage renders the turn as one pi assistant-message object
// (the .jsonl entry's "message" payload).
func (t ScriptedTurn) assistantMessage(attempt int) map[string]any {
	switch {
	case t.ZeroPart:
		return map[string]any{
			"role": "assistant", "content": []any{},
			"api": "openai-completions", "provider": "scripted", "model": "scripted-model",
			"stopReason": "stop",
		}
	case t.Partial:
		m := map[string]any{
			"role": "assistant",
			"content": []any{
				map[string]any{"type": "text", "text": t.partialText()},
			},
			"api": "openai-completions", "provider": "scripted", "model": "scripted-model",
			"stopReason": "error",
		}
		if t.Verbatim != "" {
			m["errorMessage"] = t.Verbatim
		}
		return m
	case t.Verbatim != "":
		return map[string]any{
			"role": "assistant", "content": []any{},
			"api": "openai-completions", "provider": "scripted", "model": "scripted-model",
			"stopReason":   "error",
			"errorMessage": t.Verbatim,
		}
	default:
		content := []any{
			map[string]any{"type": "text", "text": t.Text},
		}
		if t.Tool != nil {
			var args json.RawMessage
			if t.Tool.Args != "" {
				args = json.RawMessage(t.Tool.Args)
			} else {
				args = json.RawMessage(`{}`)
			}
			content = append(content, map[string]any{
				"type": "toolCall", "id": scriptedToolCallID(t, attempt),
				"name": t.Tool.Name, "arguments": args,
			})
		}
		return map[string]any{
			"role":    "assistant",
			"content": content,
			"api":     "openai-completions", "provider": "scripted", "model": "scripted-model",
			"stopReason": "stop",
		}
	}
}

// scriptedToolCallID mints the attempt-scoped tool call id (the fusion
// key pi's history translation indexes toolResults by — two scripted
// tool turns in ONE session must never share an id, or the second
// result overwrites the first in the fusion map).
func scriptedToolCallID(t ScriptedTurn, attempt int) string {
	return "call_scripted_" + t.Tool.Name + "_" + strconv.Itoa(attempt)
}

// partialText is the DEFAULT partial content a Partial turn emits
// before the scripted stream break (the preservation arm asserts
// it survives the translation); a turn's PartialText overrides it.
const scriptedPartialText = "the answer begins — partial"

func (t ScriptedTurn) partialText() string {
	if t.PartialText != "" {
		return t.PartialText
	}
	return scriptedPartialText
}

// toolResultMessage renders the tool-call arm's result record (the
// toolResult shape pi persists as its OWN .jsonl entry — the rich
// fixture's e1000005 shape: role toolResult, toolCallId, toolName,
// content blocks, isError). nil when the turn carries no tool call.
func (t ScriptedTurn) toolResultMessage(attempt int) map[string]any {
	if t.Tool == nil || t.ZeroPart || t.Partial {
		return nil
	}
	return map[string]any{
		"role":       "toolResult",
		"toolCallId": scriptedToolCallID(t, attempt),
		"toolName":   t.Tool.Name,
		"content":    []any{map[string]any{"type": "text", "text": t.Tool.Result}},
		"isError":    t.Tool.IsError,
	}
}

// ScriptedHarness is a Transport over a session dir on disk whose
// prompt outcomes are scripted per attempt. One instance is one
// workspace's pi runtime (the process-per-session model collapsed into
// files + fan-out); sessions spawn-or-resume lazily on first attach.
type ScriptedHarness struct {
	dir string

	mu        sync.Mutex
	subs      map[string][]*contractSub
	script    func(attempt int) ScriptedTurn
	attempts  int
	prompts   []string
	idCounter int
	released  []string
	nowFn     func() time.Time
}

type contractSub struct {
	ch     chan EventRecord
	closed bool
}

// NewScriptedHarness builds the double over dir (the caller owns the
// directory's lifecycle — a test passes t.TempDir()).
func NewScriptedHarness(dir string) *ScriptedHarness {
	return &ScriptedHarness{
		dir:   dir,
		subs:  map[string][]*contractSub{},
		nowFn: time.Now,
	}
}

// ArmTurns scripts the per-attempt outcome (attempt is 1-based, one
// prompt delivery = one attempt). A nil return from script is not
// possible at this surface — ScriptedTurn's zero value IS the settled
// empty-text reply; arm the ZeroPart flag for the silence class.
func (h *ScriptedHarness) ArmTurns(script func(attempt int) ScriptedTurn) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.script = script
}

// PromptTexts returns the message text of every prompt command issued,
// in order (the same-request evidence: a re-issued retry is verbatim
// identical).
func (h *ScriptedHarness) PromptTexts() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]string(nil), h.prompts...)
}

// ReleasedSessions reports the session ids Released (the stop-keep-file
// contract — the files survive).
func (h *ScriptedHarness) ReleasedSessions() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]string(nil), h.released...)
}

// --- Transport -----------------------------------------------------------

// Session attaches one session (spawn-or-resume: the session file is
// created on first touch, exactly as the pinned child would).
func (h *ScriptedHarness) Session(_ context.Context, _, _, sessionID string) (SessionClient, error) {
	if err := h.ensureSessionFile(sessionID); err != nil {
		return nil, err
	}
	return &contractClient{h: h, session: sessionID}, nil
}

// CreateSession is the same lazy attach (the platform mints the id).
func (h *ScriptedHarness) CreateSession(ctx context.Context, userID, workspaceID, sessionID string) (SessionClient, error) {
	return h.Session(ctx, userID, workspaceID, sessionID)
}

// Control is the sessionless surface (get_available_models) — a client
// that answers the workspace-level commands and nothing session-bound.
func (h *ScriptedHarness) Control(_ context.Context, _, _ string) (SessionClient, error) {
	return &contractClient{h: h, session: ""}, nil
}

// ListSessionFiles scans the dir (the no-list-RPC answer).
func (h *ScriptedHarness) ListSessionFiles(_ context.Context, _, _ string) ([]SessionFileMeta, error) {
	entries, err := os.ReadDir(h.dir)
	if err != nil {
		return nil, err
	}
	var out []SessionFileMeta
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".jsonl") {
			continue
		}
		info, err := e.Info()
		if err != nil {
			return nil, err
		}
		id := strings.SplitN(e.Name(), "_", 2)
		metaID := ""
		if len(id) == 2 {
			metaID = strings.TrimSuffix(id[1], ".jsonl")
		}
		out = append(out, SessionFileMeta{
			ID:         metaID,
			Name:       e.Name(),
			ModifiedAt: info.ModTime(),
			SizeBytes:  info.Size(),
		})
	}
	return out, nil
}

// OpenSessionFile opens one persisted .jsonl for reading.
func (h *ScriptedHarness) OpenSessionFile(_ context.Context, _, _, sessionID string) (io.ReadCloser, error) {
	name := h.sessionFile(sessionID)
	if name == "" {
		return nil, fmt.Errorf("scripted pi: session %s: %w", sessionID, agent.ErrSessionNotFound)
	}
	return os.Open(filepath.Join(h.dir, name)) //nolint:govet // read-only handle, closer owned by the caller
}

// RemoveSessionFile unlinks one persisted .jsonl.
func (h *ScriptedHarness) RemoveSessionFile(_ context.Context, _, _, sessionID string) error {
	name := h.sessionFile(sessionID)
	if name == "" {
		return nil // idempotent (already gone)
	}
	return os.Remove(filepath.Join(h.dir, name))
}

// Release stops the session's live child and KEEPS the file (#2265).
func (h *ScriptedHarness) Release(_ context.Context, _, _, sessionID string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.released = append(h.released, sessionID)
	return nil
}

// --- The session file ----------------------------------------------------

func (h *ScriptedHarness) ensureSessionFile(sessionID string) error {
	if h.sessionFile(sessionID) != "" {
		return nil
	}
	name := fmt.Sprintf("2026-12-17T09-00-00-000Z_%s.jsonl", sessionID)
	header, err := json.Marshal(map[string]any{
		"type": "session", "version": 3, "id": sessionID,
		"timestamp": "2026-12-17T09:00:00.000Z", "cwd": "/workspace/scripted",
	})
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(h.dir, name), append(header, '\n'), 0o644) //nolint:gosec // G306 test-harness file
}

func (h *ScriptedHarness) sessionFile(sessionID string) string {
	entries, err := os.ReadDir(h.dir)
	if err != nil {
		return ""
	}
	var newest string
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".jsonl") {
			continue
		}
		if !strings.HasSuffix(strings.TrimSuffix(e.Name(), ".jsonl"), "_"+sessionID) {
			continue
		}
		if newest == "" || e.Name() > newest {
			newest = e.Name()
		}
	}
	return newest
}

func (h *ScriptedHarness) appendEntry(sessionID string, e map[string]any) {
	name := h.sessionFile(sessionID)
	if name == "" {
		return
	}
	path := filepath.Join(h.dir, name)
	e["parentId"] = h.lastEntryID(path)
	raw, err := json.Marshal(e)
	if err != nil {
		return
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o644) //nolint:gosec // G304 test-harness path
	if err != nil {
		return
	}
	defer f.Close() //nolint:errcheck // best-effort append
	_, _ = f.Write(append(raw, '\n'))
}

func (h *ScriptedHarness) lastEntryID(path string) any {
	f, err := os.Open(path) //nolint:gosec // G304 test-harness path
	if err != nil {
		return nil
	}
	defer f.Close() //nolint:errcheck // read-only scan
	var last any
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	for sc.Scan() {
		var probe struct {
			Type string `json:"type"`
			ID   string `json:"id"`
		}
		if err := json.Unmarshal(sc.Bytes(), &probe); err != nil || probe.Type == "session" || probe.ID == "" {
			continue
		}
		last = probe.ID
	}
	return last
}

func (h *ScriptedHarness) newID() string {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.idCounter++
	return fmt.Sprintf("s%07d", h.idCounter)
}

func (h *ScriptedHarness) now() time.Time {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.nowFn().UTC()
}

// --- SessionClient -------------------------------------------------------

type contractClient struct {
	h       *ScriptedHarness
	session string
}

func (c *contractClient) Call(_ context.Context, command map[string]any) (json.RawMessage, error) {
	name, _ := command["type"].(string)
	switch name {
	case "get_entries":
		return c.getEntries(command)
	case "prompt", "steer", "follow_up":
		return c.deliver(command, name)
	case "get_available_models":
		return scriptedOKEnvelope(name, map[string]any{
			"models": []any{map[string]any{"id": "scripted-model", "provider": "scripted"}},
		}), nil
	case "get_state":
		return scriptedOKEnvelope(name, map[string]any{
			"sessionId":   c.session,
			"sessionFile": fmt.Sprintf("/scripted/sessions/%s.jsonl", c.session),
		}), nil
	default:
		return scriptedOKEnvelope(name, nil), nil
	}
}

func (c *contractClient) Events(ctx context.Context) (<-chan EventRecord, error) {
	sub := &contractSub{ch: make(chan EventRecord, 64)}
	c.h.mu.Lock()
	c.h.subs[c.session] = append(c.h.subs[c.session], sub)
	c.h.mu.Unlock()
	go func() {
		<-ctx.Done()
		c.h.mu.Lock()
		if !sub.closed {
			sub.closed = true
			close(sub.ch)
		}
		c.h.mu.Unlock()
	}()
	return sub.ch, nil
}

// EventsNoAttach is the scripted harness's monitoring open: the same
// fan-out (the scripted harness spawns nothing — the attach is a
// no-op on this surface), provided so the SessionClient contract's
// monitoring open is implementable everywhere the interface is.
func (c *contractClient) EventsNoAttach(ctx context.Context) (<-chan EventRecord, error) {
	return c.Events(ctx)
}

// deliver simulates ONE run: append the user entry, broadcast the run's
// event script, append the scripted assistant entry, answer started.
func (c *contractClient) deliver(command map[string]any, name string) (json.RawMessage, error) {
	text, _ := command["message"].(string)
	h := c.h
	h.mu.Lock()
	h.attempts++
	n := h.attempts
	h.prompts = append(h.prompts, text)
	script := h.script
	h.mu.Unlock()

	now := h.now()
	h.appendEntry(c.session, map[string]any{
		"type": "message", "id": h.newID(), "parentId": nil,
		"timestamp": now.Format("2006-01-02T15:04:05.000Z"),
		"message":   map[string]any{"role": "user", "content": text, "timestamp": now.UnixMilli()},
	})

	turn := ScriptedTurn{}
	if script != nil {
		turn = script(n)
	}
	assistant := turn.assistantMessage(n)

	h.broadcast(c.session, []byte(`{"type":"agent_start"}`))
	h.broadcast(c.session, mustJSON(map[string]any{
		"type":    "message_start",
		"message": map[string]any{"role": "user", "content": text, "timestamp": now.UnixMilli()},
	}))
	h.broadcast(c.session, mustJSON(map[string]any{
		"type":    "message_end",
		"message": map[string]any{"role": "user", "content": text, "timestamp": now.UnixMilli()},
	}))
	h.broadcast(c.session, mustJSON(map[string]any{
		"type":    "message_start",
		"message": map[string]any{"role": "assistant", "content": []any{}, "stopReason": "pending"},
	}))
	if turn.Partial {
		h.broadcast(c.session, mustJSON(map[string]any{
			"type":                  "message_update",
			"assistantMessageEvent": map[string]any{"type": "text_delta", "contentIndex": 0, "delta": turn.partialText()},
		}))
	}
	h.broadcast(c.session, mustJSON(map[string]any{
		"type":    "message_end",
		"message": assistant,
	}))
	h.broadcast(c.session, []byte(`{"type":"turn_end","message":{"role":"assistant"},"toolResults":[]}`))
	h.broadcast(c.session, []byte(`{"type":"agent_end","messages":[{"role":"assistant"}],"willRetry":false}`))
	h.broadcast(c.session, []byte(`{"type":"agent_settled","aborted":false}`))

	then := h.now()
	h.appendEntry(c.session, map[string]any{
		"type": "message", "id": h.newID(), "parentId": nil,
		"timestamp": then.Format("2006-01-02T15:04:05.000Z"),
		"message":   assistant,
	})
	// The tool-call arm: pi persists the result as its OWN toolResult
	// record (the history translation fuses it by toolCallId — the
	// rich_session.jsonl shape). Appended AFTER the assistant entry so
	// the post-settle authoritative read sees the fused pair.
	if result := turn.toolResultMessage(n); result != nil {
		h.appendEntry(c.session, map[string]any{
			"type": "message", "id": h.newID(), "parentId": nil,
			"timestamp": then.Format("2006-01-02T15:04:05.000Z"),
			"message":   result,
		})
	}
	return scriptedOKEnvelope(name, map[string]any{"disposition": "started"}), nil
}

func (c *contractClient) getEntries(command map[string]any) (json.RawMessage, error) {
	since, _ := command["since"].(string)
	name := c.h.sessionFile(c.session)
	if name == "" {
		return nil, &piCallError{command: "get_entries", message: "session not found"}
	}
	f, err := os.Open(filepath.Join(c.h.dir, name)) //nolint:gosec // G304 test-harness path
	if err != nil {
		return nil, err
	}
	defer f.Close() //nolint:errcheck // read-only scan

	var (
		entries  []map[string]any
		leaf     string
		skipping = since != ""
		found    = !skipping
	)
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	for sc.Scan() {
		line := sc.Bytes()
		var probe struct {
			Type string `json:"type"`
			ID   string `json:"id"`
		}
		if err := json.Unmarshal(line, &probe); err != nil || probe.Type == "session" {
			continue
		}
		var e map[string]any
		if err := json.Unmarshal(line, &e); err != nil {
			continue
		}
		if skipping {
			if probe.ID == since {
				skipping = false
				found = true
			}
			leaf = probe.ID
			continue
		}
		entries = append(entries, e)
		leaf = probe.ID
	}
	if skipping || !found {
		return nil, &piCallError{command: "get_entries", message: "since not found"}
	}
	var leafAny any
	if leaf != "" {
		leafAny = leaf
	}
	return json.Marshal(map[string]any{"type": "response", "command": "get_entries", "success": true,
		"data": map[string]any{"entries": entries, "leafId": leafAny}})
}

func (h *ScriptedHarness) broadcast(session string, raw []byte) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, sub := range h.subs[session] {
		if sub.closed {
			continue
		}
		select {
		case sub.ch <- EventRecord{Raw: injectSessionID(raw, session)}:
		default:
		}
	}
}

func mustJSON(v any) []byte {
	raw, err := json.Marshal(v)
	if err != nil {
		return []byte("{}")
	}
	return raw
}

func scriptedOKEnvelope(command string, data any) json.RawMessage {
	m := map[string]any{"type": "response", "command": command, "success": true}
	if data != nil {
		m["data"] = data
	}
	raw, _ := json.Marshal(m)
	return raw
}
