// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package pi

// fixture_test.go — the recorded fixture transport: a Transport +
// SessionClient implementation over the testdata artifacts. This is
// the pi-seam application of the pkg/abi/abitest stance (a reference
// implementation the contract suite runs against): command responses
// replay the RECORDED envelopes (get_state/get_available_models/
// get_session_stats captured live from the pinned pi v1.5.2 against a
// fixture OpenAI endpoint on 2026-11-13; the session file is the real
// persisted artifact), get_entries is COMPUTED from the persisted file
// (honoring the durable since cursor exactly as rpc-commands.md
// specifies), and Events replays the recorded/doc-derived event
// stream. prompt/steer/follow_up append real entries to the file so
// history, cursor, and verification flows evolve like a live session.

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lenaxia/llmsafespaces/pkg/agent"
)

const fixtureSessionID = "aaaabbbb-cccc-dddd-eeee-ffff00001111"

// fixtureTransport implements Transport over a session dir on disk.
type fixtureTransport struct {
	t               *testing.T
	dir             string // the session dir (files named <ts>_<id>.jsonl)
	mu              sync.Mutex
	calls           []fixtureCall            // every command issued, in order
	subs            map[string][]*fixtureSub // per-session live subscribers
	down            bool                     // "pi is down": all RPC surfaces fail
	drainResponse   []string                 // texts clear_queue returns (queued input)
	eventsScript    []byte                   // raw records replayed per subscription
	clock           func() time.Time         // appended-entry timestamps
	failCommands    map[string]error         // per-command failure injection
	verdictCommands map[string]string        // per-command success:false verdict text (pi's refusal vocabulary)
	disposition     string                   // override for prompt/steer/follow_up disposition
	released        []string                 // #2265: session ids Released (stop-keep-file)
	streamError     error                    // injected terminal stream failure
	// assistantReply (test-only script, the provider-429 pins): when
	// armed, called per prompt delivery with the 1-based prompt count;
	// a non-nil return REPLACES the default assistant entry (the
	// scripted 429-failure shape), nil keeps the recorded success.
	assistantReply func(n int) map[string]any
	// appliedModels is the set_model truth per session (the fixture's
	// real-pi semantics: an applied model lands on the child's state,
	// so the next get_state reports it — the stamp pins' set→read
	// roundtrip reads exactly this fold).
	appliedModels map[string][2]string // session → {provider, modelID}
	promptCount   int
	// Open-class counters (the tsk-early-podium-feels pins): which
	// SessionClient open the adapter rode — the monitoring open
	// (Stream) must ride EventsNoAttach; the prompted open (Send's
	// subscribe-before-prompt settle gate) must ride the attaching
	// Events. The wire-level `?attach=0` distinction is pinned on the
	// real transport (podtransport_test.go).
	eventsOpens         int
	eventsNoAttachOpens int
}

type fixtureSub struct {
	ch     chan EventRecord
	closed bool
}

type fixtureCall struct {
	Session string
	Command string
	Cmd     map[string]any
}

func newFixtureTransport(t *testing.T) *fixtureTransport {
	t.Helper()
	dir := t.TempDir()
	ft := &fixtureTransport{
		t:             t,
		dir:           dir,
		subs:          map[string][]*fixtureSub{},
		appliedModels: map[string][2]string{},
		clock:         time.Now,
	}
	ft.seedFile(fixtureSessionID, "testdata/fixture_session.jsonl")
	events, err := os.ReadFile("testdata/events_stream.jsonl")
	if err != nil {
		t.Fatalf("read events fixture: %v", err)
	}
	ft.eventsScript = events
	return ft
}

// seedFile copies a fixture .jsonl into the session dir under a
// recorded-style name.
func (ft *fixtureTransport) seedFile(sessionID, src string) {
	ft.t.Helper()
	in, err := os.ReadFile(src)
	if err != nil {
		ft.t.Fatalf("read seed %s: %v", src, err)
	}
	name := fmt.Sprintf("2026-11-13T07-15-23-825Z_%s.jsonl", sessionID)
	if err := os.WriteFile(filepath.Join(ft.dir, name), in, 0o644); err != nil {
		ft.t.Fatalf("seed %s: %v", name, err)
	}
}

func (ft *fixtureTransport) record(session, command string, cmd map[string]any) {
	ft.mu.Lock()
	defer ft.mu.Unlock()
	ft.calls = append(ft.calls, fixtureCall{Session: session, Command: command, Cmd: cmd})
}

// commandsOf returns the recorded command names issued against one
// session (or workspace-level, session "").
func (ft *fixtureTransport) commandsOf(session string) []string {
	ft.mu.Lock()
	defer ft.mu.Unlock()
	var out []string
	for _, c := range ft.calls {
		if c.Session == session {
			out = append(out, c.Command)
		}
	}
	return out
}

func (ft *fixtureTransport) lastCommand(session, command string) map[string]any {
	ft.mu.Lock()
	defer ft.mu.Unlock()
	for i := len(ft.calls) - 1; i >= 0; i-- {
		if ft.calls[i].Session == session && ft.calls[i].Command == command {
			return ft.calls[i].Cmd
		}
	}
	return nil
}

// setDown simulates the pi runtime being down (files remain readable).
func (ft *fixtureTransport) setDown() {
	ft.mu.Lock()
	defer ft.mu.Unlock()
	ft.down = true
}

func (ft *fixtureTransport) isDown() bool {
	ft.mu.Lock()
	defer ft.mu.Unlock()
	return ft.down
}

// --- Transport ----------------------------------------------------------

func (ft *fixtureTransport) Session(ctx context.Context, userID, workspaceID, sessionID string) (SessionClient, error) {
	if err := validateSessionID(sessionID); err != nil {
		return nil, err
	}
	if ft.isDown() {
		return nil, fmt.Errorf("fixture: pi is down")
	}
	if ft.sessionFile(sessionID) == "" {
		return nil, errSessionFileNotFound(sessionID)
	}
	return &fixtureClient{ft: ft, session: sessionID}, nil
}

func (ft *fixtureTransport) CreateSession(ctx context.Context, userID, workspaceID, sessionID string) (SessionClient, error) {
	if err := validateSessionID(sessionID); err != nil {
		return nil, err
	}
	if ft.isDown() {
		return nil, fmt.Errorf("fixture: pi is down")
	}
	name := fmt.Sprintf("2026-11-13T11-00-00-000Z_%s.jsonl", sessionID)
	hdr := fmt.Sprintf(`{"type":"session","version":3,"id":%q,"timestamp":"2026-11-13T11:00:00.000Z","cwd":"/workspace"}`+"\n", sessionID)
	if err := os.WriteFile(filepath.Join(ft.dir, name), []byte(hdr), 0o644); err != nil {
		return nil, err
	}
	return &fixtureClient{ft: ft, session: sessionID}, nil
}

func (ft *fixtureTransport) Control(ctx context.Context, userID, workspaceID string) (SessionClient, error) {
	if ft.isDown() {
		return nil, fmt.Errorf("fixture: pi is down")
	}
	return &fixtureClient{ft: ft, session: ""}, nil
}

func (ft *fixtureTransport) ListSessionFiles(ctx context.Context, userID, workspaceID string) ([]SessionFileMeta, error) {
	entries, err := os.ReadDir(ft.dir)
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
			continue
		}
		out = append(out, SessionFileMeta{
			ID:         sessionIDFromName(e.Name()),
			Name:       e.Name(),
			ModifiedAt: info.ModTime(),
			SizeBytes:  info.Size(),
		})
	}
	return out, nil
}

func (ft *fixtureTransport) OpenSessionFile(ctx context.Context, userID, workspaceID, sessionID string) (io.ReadCloser, error) {
	name := ft.sessionFile(sessionID)
	if name == "" {
		return nil, errSessionFileNotFound(sessionID)
	}
	return os.Open(filepath.Join(ft.dir, name))
}

func (ft *fixtureTransport) RemoveSessionFile(ctx context.Context, userID, workspaceID, sessionID string) error {
	name := ft.sessionFile(sessionID)
	if name == "" {
		return errSessionFileNotFound(sessionID)
	}
	return os.Remove(filepath.Join(ft.dir, name))
}

// Release models the #2265 stop leg: the pinned child (if the fixture
// tracks one) stops, the persisted file SURVIVES (unlike
// RemoveSessionFile) — recorded so the contract pins can assert the
// persisted-but-stopped shape.
func (ft *fixtureTransport) Release(ctx context.Context, userID, workspaceID, sessionID string) error {
	ft.released = append(ft.released, sessionID)
	return nil
}

// sessionFile finds the newest persisted file for one id (the
// supervisor's newest-wins rule).
func (ft *fixtureTransport) sessionFile(sessionID string) string {
	entries, err := os.ReadDir(ft.dir)
	if err != nil {
		return ""
	}
	var newest string
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".jsonl") {
			continue
		}
		if sessionIDFromName(e.Name()) != sessionID {
			continue
		}
		if newest == "" || e.Name() > newest {
			newest = e.Name()
		}
	}
	return newest
}

// --- SessionClient ------------------------------------------------------

type fixtureClient struct {
	ft      *fixtureTransport
	session string
}

func (fc *fixtureClient) Call(ctx context.Context, command map[string]any) (json.RawMessage, error) {
	name, _ := command["type"].(string)
	fc.ft.record(fc.session, name, command)
	fc.ft.mu.Lock()
	fail := fc.ft.failCommands[name]
	verdict := fc.ft.verdictCommands[name]
	fc.ft.mu.Unlock()
	if bare, ok := fail.(errBareSuccess); ok {
		return json.RawMessage(`{"type":"response","command":"` + bare.command + `","success":true}`), nil
	}
	if fail != nil {
		return nil, fail
	}
	if verdict != "" {
		return verdictEnvelope(name, verdict), nil
	}
	switch name {
	case "get_state":
		if m, ok := fc.ft.appliedModels[fc.session]; ok && m[1] != "" {
			// The applied-model truth: real pi's set_model lands on the
			// child's state, so the next get_state reports the applied
			// halves (the recorded capture's shape, model swapped).
			data := map[string]any{
				"sessionId": fc.session, "thinkingLevel": "off",
				"isStreaming": false, "isCompacting": false,
				"steeringMode": "one-at-a-time", "followUpMode": "one-at-a-time",
				"model": map[string]any{
					"id": m[1], "name": m[1], "api": "openai-completions",
					"provider": m[0], "baseUrl": "http://127.0.0.1:18085/v1",
					"reasoning": false, "input": []string{"text"},
					"cost":          map[string]any{"input": 0, "output": 0, "cacheRead": 0, "cacheWrite": 0},
					"contextWindow": 200000, "maxTokens": 4096,
				},
			}
			raw, err := json.Marshal(data)
			if err == nil {
				return json.RawMessage(fmt.Sprintf(
					`{"id":"g2","type":"response","command":"get_state","success":true,"data":%s}`, raw)), nil
			}
		}
		return fc.replaySessionEnvelope("testdata/get_state_response.json")
	case "get_session_stats":
		return fc.replaySessionEnvelope("testdata/get_session_stats_response.json")
	case "get_available_models":
		return fc.ft.replayEnvelope("testdata/get_available_models_response.json")
	case "get_entries":
		return fc.getEntries(command)
	case "prompt", "steer", "follow_up":
		return fc.deliver(command, name)
	case "set_session_name":
		msg, _ := command["name"].(string)
		fc.ft.appendEntry(fc.session, map[string]any{"type": "session_info", "id": ftNewID(fc.ft), "parentId": nil, "timestamp": fc.ft.now().Format("2006-01-02T15:04:05.000Z"), "name": msg})
		return okEnvelope(name, nil), nil
	case "set_model":
		// Real-pi semantics: the applied model lands on the child's
		// state — a later get_state reports the applied halves (the
		// stamp pins' set→read roundtrip).
		provider, _ := command["provider"].(string)
		modelID, _ := command["modelId"].(string)
		fc.ft.mu.Lock()
		fc.ft.appliedModels[fc.session] = [2]string{provider, modelID}
		fc.ft.mu.Unlock()
		return okEnvelope(name, nil), nil
	case "compact":
		// rpc-commands.md #compact's response data (doc-shaped, pinned
		// v1.5.2): the summarization result. success gates in call();
		// the fields ride for shape-realism (the same family
		// piCompactionResult decodes on the compaction_end event).
		// usage/details are optional on the wire and omitted.
		return okEnvelope(name, map[string]any{
			"summary":              "fixture compaction summary",
			"firstKeptEntryId":     "m1",
			"tokensBefore":         150000,
			"estimatedTokensAfter": 32000,
		}), nil
	case "clear_queue":
		// Real-pi semantics: clear_queue EMPTIES the queue, so a second
		// drain returns nothing.
		fc.ft.mu.Lock()
		drain := append([]string(nil), fc.ft.drainResponse...)
		fc.ft.drainResponse = nil
		fc.ft.mu.Unlock()
		return okEnvelope(name, map[string]any{"steering": drain, "followUp": []string{}}), nil
	case "abort":
		fc.ft.broadcast(fc.session, []byte(`{"type":"agent_settled","aborted":true}`))
		return okEnvelope(name, nil), nil
	default:
		return okEnvelope(name, nil), nil
	}
}

// armFail injects a per-command failure (nil error value clears it).
func (ft *fixtureTransport) armFail(command string, err error) {
	ft.mu.Lock()
	defer ft.mu.Unlock()
	if err == nil {
		delete(ft.failCommands, command)
		return
	}
	if ft.failCommands == nil {
		ft.failCommands = map[string]error{}
	}
	ft.failCommands[command] = err
}

// armBareSuccess makes one command answer success with NO data (the
// no-disposition drift shape).
func (ft *fixtureTransport) armBareSuccess(command string) {
	ft.mu.Lock()
	defer ft.mu.Unlock()
	if ft.failCommands == nil {
		ft.failCommands = map[string]error{}
	}
	ft.failCommands[command] = errBareSuccess{command: command}
}

// errBareSuccess routes through the failure injection but answers a
// bare success envelope instead of an error.
type errBareSuccess struct{ command string }

func (e errBareSuccess) Error() string { return "bare success" }

// armVerdict makes one command answer pi's success:false verdict
// envelope with the given error text (rpc-commands.md's refusal
// vocabulary — "Already compacted" and family): the wire shape call()
// decodes into the piCallError family, not a transport failure.
func (ft *fixtureTransport) armVerdict(command, message string) {
	ft.mu.Lock()
	defer ft.mu.Unlock()
	if ft.verdictCommands == nil {
		ft.verdictCommands = map[string]string{}
	}
	ft.verdictCommands[command] = message
}

// verdictEnvelope renders one success:false response envelope.
func verdictEnvelope(command, message string) json.RawMessage {
	raw, _ := json.Marshal(map[string]any{
		"type":    "response",
		"command": command,
		"success": false,
		"error":   message,
	})
	return raw
}

// armDisposition overrides the delivery disposition.
func (ft *fixtureTransport) armDisposition(d string) {
	ft.mu.Lock()
	defer ft.mu.Unlock()
	ft.disposition = d
}

// armStreamError injects a terminal stream failure into new
// subscriptions.
func (ft *fixtureTransport) armStreamError(err error) {
	ft.mu.Lock()
	defer ft.mu.Unlock()
	ft.streamError = err
}

// replaySessionEnvelope replays a recorded response with the requesting
// session's identity stamped in (a child pinned via --session-id
// reports its own sessionId/sessionFile — the recorded capture cannot
// know it).
func (fc *fixtureClient) replaySessionEnvelope(path string) (json.RawMessage, error) {
	raw, err := fc.ft.replayEnvelope(path)
	if err != nil {
		return nil, err
	}
	if fc.session == "" {
		return raw, nil
	}
	var env map[string]json.RawMessage
	if err := json.Unmarshal(raw, &env); err != nil {
		return raw, nil
	}
	var data map[string]any
	if err := json.Unmarshal(env["data"], &data); err != nil {
		return raw, nil
	}
	data["sessionId"] = fc.session
	data["sessionFile"] = fmt.Sprintf("/fixture/sessions/2026-11-13T07-15-23-825Z_%s.jsonl", fc.session)
	env["data"], _ = json.Marshal(data)
	out, err := json.Marshal(env)
	if err != nil {
		return raw, nil
	}
	return out, nil
}

func (fc *fixtureClient) Events(ctx context.Context) (<-chan EventRecord, error) {
	fc.ft.mu.Lock()
	fc.ft.eventsOpens++
	streamErr := fc.ft.streamError
	fc.ft.mu.Unlock()
	return fc.events(ctx, streamErr)
}

// EventsNoAttach is the fixture's monitoring open: the same replay
// subscription (the fixture spawns no child to skip), provided so the
// SessionClient contract's monitoring surface is implemented — the
// wire-level `?attach=0` distinction is pinned on the real transport.
func (fc *fixtureClient) EventsNoAttach(ctx context.Context) (<-chan EventRecord, error) {
	fc.ft.mu.Lock()
	fc.ft.eventsNoAttachOpens++
	streamErr := fc.ft.streamError
	fc.ft.mu.Unlock()
	return fc.events(ctx, streamErr)
}

// events is the shared subscription body behind both opens; the open
// class is observable only through the counters above (the attach is a
// no-op on this surface).
func (fc *fixtureClient) events(ctx context.Context, streamErr error) (<-chan EventRecord, error) {
	// 128-slot buffer: the 1.10.0 capture's recorded script is 69
	// records (the fuller single-run lifecycle) and the replay is
	// synchronous non-blocking — the buffer must hold the whole script
	// or the tail (the settle) drops on the floor. The 1.8.0-era
	// capture fit 64; the refresh consciously outgrew it.
	sub := &fixtureSub{ch: make(chan EventRecord, 128)}
	if streamErr != nil {
		go func() {
			sub.ch <- EventRecord{Err: streamErr}
			close(sub.ch)
		}()
		return sub.ch, nil
	}
	fc.ft.mu.Lock()
	fc.ft.subs[fc.session] = append(fc.ft.subs[fc.session], sub)
	fc.ft.mu.Unlock()
	go func() {
		<-ctx.Done()
		fc.ft.mu.Lock()
		if !sub.closed {
			sub.closed = true
			close(sub.ch)
		}
		fc.ft.mu.Unlock()
	}()
	return sub.ch, nil
}

// deliver simulates a run: append the user + assistant entries to the
// persisted file (current-clock timestamps so since-floors behave),
// replay the event script to subscribers, and answer with the started
// disposition. An armed disposition override short-circuits the run
// (handled = consumed by an extension, queued = not persisted until
// delivery — neither appends entries nor starts the event script).
func (fc *fixtureClient) deliver(command map[string]any, name string) (json.RawMessage, error) {
	fc.ft.mu.Lock()
	disp := fc.ft.disposition
	fc.ft.mu.Unlock()
	if disp == "" {
		disp = "started"
	}
	if disp == "bridge-deduped-started" {
		return okEnvelope(name, map[string]any{"disposition": "handled", "deduped": true, "forwarded": "started"}), nil
	}
	if disp == "bridge-deduped" {
		// The bridge's synthetic dedupe answer (pi_bridge_dedupe.go).
		return okEnvelope(name, map[string]any{"disposition": "handled", "deduped": true}), nil
	}
	if disp != "started" {
		return okEnvelope(name, map[string]any{"disposition": disp}), nil
	}
	text, _ := command["message"].(string)
	now := fc.ft.now()
	fc.ft.appendEntry(fc.session, map[string]any{
		"type": "message", "id": ftNewID(fc.ft), "parentId": nil,
		"timestamp": now.Format("2006-01-02T15:04:05.000Z"),
		"message":   map[string]any{"role": "user", "content": text, "timestamp": now.UnixMilli()},
	})
	fc.ft.replayScript(fc.session)
	then := fc.ft.now()
	reply := map[string]any{
		"role": "assistant", "content": []any{map[string]any{"type": "text", "text": "persisted reply"}},
		"api": "openai-completions", "provider": "fixture", "model": "fixture-model",
		"usage": map[string]any{"input": 111, "output": 7, "cacheRead": 0, "cacheWrite": 0, "totalTokens": 118,
			"cost": map[string]any{"input": 0, "output": 0, "cacheRead": 0, "cacheWrite": 0, "total": 0}},
		"stopReason": "stop", "timestamp": then.UnixMilli(),
	}
	fc.ft.mu.Lock()
	hook := fc.ft.assistantReply
	fc.ft.promptCount++
	n := fc.ft.promptCount
	fc.ft.mu.Unlock()
	if hook != nil {
		if scripted := hook(n); scripted != nil {
			reply = scripted
		}
	}
	fc.ft.appendEntry(fc.session, map[string]any{
		"type": "message", "id": ftNewID(fc.ft), "parentId": nil,
		"timestamp": then.Format("2006-01-02T15:04:05.000Z"),
		"message":   reply,
	})
	return okEnvelope(name, map[string]any{"disposition": disp}), nil
}

func (ft *fixtureTransport) now() time.Time {
	ft.mu.Lock()
	c := ft.clock
	ft.mu.Unlock()
	return c().UTC()
}

// getEntries computes the entries response from the persisted file,
// honoring the durable since cursor (entries strictly after the id).
func (fc *fixtureClient) getEntries(command map[string]any) (json.RawMessage, error) {
	since, _ := command["since"].(string)
	name := fc.ft.sessionFile(fc.session)
	if name == "" {
		return nil, &piCallError{command: "get_entries", message: "session not found"}
	}
	f, err := os.Open(filepath.Join(fc.ft.dir, name))
	if err != nil {
		return nil, err
	}
	defer f.Close()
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

// --- helpers ------------------------------------------------------------

func (ft *fixtureTransport) replayEnvelope(path string) (json.RawMessage, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return json.RawMessage(raw), nil
}

func (ft *fixtureTransport) replayScript(session string) {
	ft.mu.Lock()
	subs := append([]*fixtureSub(nil), ft.subs[session]...)
	ft.mu.Unlock()
	sc := bufio.NewScanner(bytes.NewReader(ft.eventsScript))
	sc.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	for sc.Scan() {
		line := sc.Bytes()
		annotated := injectSessionID(line, session)
		ft.mu.Lock()
		for _, sub := range subs {
			if sub.closed {
				continue
			}
			select {
			case sub.ch <- EventRecord{Raw: annotated}:
			default:
			}
		}
		ft.mu.Unlock()
	}
}

// killStream simulates the child dying MID-STREAM (the #2222 mid-turn
// kill class): every live subscriber of the session receives one
// terminal error record — the process-death shape pi's event stream
// takes when the main container dies while a run is streaming — then
// the stream closes. The integrity suite's killed-turn pins drive
// this after partial run events (message_start/message_update, no
// message_end) to assert the translated stream terminates CLEANLY.
func (ft *fixtureTransport) killStream(session string, err error) {
	ft.mu.Lock()
	subs := append([]*fixtureSub(nil), ft.subs[session]...)
	ft.mu.Unlock()
	for _, sub := range subs {
		ft.mu.Lock()
		if sub.closed {
			ft.mu.Unlock()
			continue
		}
		select {
		case sub.ch <- EventRecord{Err: err}:
		default:
		}
		sub.closed = true
		close(sub.ch)
		ft.mu.Unlock()
	}
}

func (ft *fixtureTransport) broadcast(session string, raw []byte) {
	ft.mu.Lock()
	defer ft.mu.Unlock()
	for _, sub := range ft.subs[session] {
		if sub.closed {
			continue
		}
		select {
		case sub.ch <- EventRecord{Raw: injectSessionID(raw, session)}:
		default:
		}
	}
}

// appendEntry appends one JSON line to the session's persisted file,
// chained onto the current leaf (pi appends at the active position —
// the file's last line is always the newest append). rewind=true
// appendEntryRaw semantics: keep the caller's parentId (the
// rewind-then-append repro).
func (ft *fixtureTransport) appendEntry(session string, e map[string]any) {
	ft.appendEntryChained(session, e, true)
}

func (ft *fixtureTransport) appendEntryRaw(session string, e map[string]any) {
	ft.appendEntryChained(session, e, false)
}

func (ft *fixtureTransport) appendEntryChained(session string, e map[string]any, chain bool) {
	name := ft.sessionFile(session)
	if name == "" {
		return
	}
	path := filepath.Join(ft.dir, name)
	if chain {
		e["parentId"] = ft.lastEntryID(path)
	}
	raw, err := json.Marshal(e)
	if err != nil {
		return
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return
	}
	defer f.Close()
	f.Write(append(raw, '\n'))
}

// lastEntryID reads the last non-header entry id in a session file.
func (ft *fixtureTransport) lastEntryID(path string) any {
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()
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

var ftIDCounter int64

func ftNewID(ft *fixtureTransport) string {
	return fmt.Sprintf("f%07d", func() int64 {
		ft.mu.Lock()
		defer ft.mu.Unlock()
		ftIDCounter++
		return ftIDCounter
	}())
}

func okEnvelope(command string, data any) json.RawMessage {
	m := map[string]any{"type": "response", "command": command, "success": true}
	if data != nil {
		m["data"] = data
	}
	raw, _ := json.Marshal(m)
	return raw
}

// ensure agent import is exercised even in reduced builds (the seam
// under test).
var _ = agent.ErrSessionNotFound
