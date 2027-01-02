// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

// pi_fake_test.go — the scripted RPC fixture: a REAL subprocess
// speaking pi's RPC-mode JSONL protocol (scoping §1.2), re-exec'd from
// the test binary (the TestHelperProcess pattern this package already
// uses for supervise-opencode). The S2 acceptance criteria are pinned
// against this fixture, not against the aggregator's internals — the
// wire shapes it emits are the ones validated against the pinned real
// binary (v1.5.2): responses nest payload under data; session events
// carry payload at the envelope TOP level; agent_end does not settle;
// usage rides message_update/message_end.
//
// Behavior is FILE-DRIVEN so one fake binary serves every scenario and
// per-session variation comes free (each child resolves its knobs from
// its own --session-id):
//
// PI_FAKE_STATE_DIR   get_state reads  <dir>/<sid>.state.json
// PI_FAKE_STATS_DIR   get_session_stats reads <dir>/<sid>.stats.json
// PI_FAKE_SCRIPT_DIR  prompt emits the lines in <dir>/<sid>.script
//                     (absent → <dir>/_default.script — the any-id
//                     fallback the seam pins ride, #2175)
// PI_FAKE_PERSIST_DIR prompt appends one line to
//                     <dir>/<ts>_<sid>.jsonl (persisted-session truth);
//                     set_session_name appends a session_info entry to
//                     the session's existing file (real-pi behavior:
//                     the name lands in the file and surfaces in
//                     listings) or creates it
// PI_FAKE_ENTRIES_DIR get_entries answers <dir>/<sid>.entries.json
//                     (absent → the empty transcript)
// PI_FAKE_ANSWER_ON_PROMPT=<text> prompt ALSO writes that entries
//                     file (user + assistant entry, leaf at the
//                     answer) — the turn-truth the #2176 workflow
//                     agent-node pins read back after settle
// PI_FAKE_BOOTLOG_DIR one argv line per boot (generation counter)
// PI_FAKE_CMDLOG_DIR  one "<type> <args...>" line per received command
// PI_FAKE_MODELS_JSON get_available_models answers {"models":<json>}
//                     (absent → a one-model default catalog) — the
//                     #2227 metadata pins' context-limit truth
//
//	PI_FAKE_STOP_READ_AFTER=N  stop reading stdin after N commands (wedge)
//	PI_FAKE_IGNORE_EOF=1       survive stdin EOF (SIGTERM ladder)
//	PI_FAKE_EOF_DELAY_MS=N     on stdin EOF linger N ms before the clean
//	                            exit — the slow-to-exit child (the
//	                            mid-pass reap pin's blocking release;
//	                            IGNORE_EOF outranks it)
//	PI_FAKE_TRAP_TERM=1        ignore SIGTERM too (SIGKILL ladder)
//	PI_FAKE_SUICIDE_ON_PROMPT  emit agent_start then exit(9) mid-turn
//	PI_FAKE_HUGE_ON_BOOT       emit one >64 KiB agent_end record first
//	PI_FAKE_DELAY_CMD=<type>   hold that command's answer open for
//	                            PI_FAKE_DELAY_MS milliseconds (the
//	                            synchronous-work window — the call-budget
//	                            pins' knob; real compact answers only
//	                            after the summarization turn)
//	PI_FAKE_COMPACT_VERDICT=<text> compact answers success:false with
//	                            that error text (pi's refusal vocabulary —
//	                            "Already compacted" and family)
//
// The 2026-12-13 duplicate-delivery pins' FILE-driven knobs (the
// busy-turn queued window — real pi accepts a prompt mid-turn with
// the "queued" disposition and persists its user entry only at
// DELIVERY, the next turn boundary; rpc-commands.md: "Message is
// delivered only when agent stops"):
//
//	<entries>/<sid>.defer       while present, prompts answer the
//	                             "queued" disposition and do NOT
//	                             persist (the queued window is open);
//	                             the text records under .deferred
//	<entries>/<sid>.defer-release consumed at the next command: every
//	                             queued text flushes into the entries
//	                             file as its own USER entry (distinct
//	                             ids — pi mints one per delivered
//	                             prompt), modeling the turn boundary
//	                             (tsk-level-seasoning-seizes: while
//	                             .defer is present, clear_queue returns
//	                             and empties the .deferred texts, abort
//	                             emits agent_settled aborted and leaves
//	                             the queue; follow_up always queues)
//	<script>/<sid>.suicide-after-abort the next abort answers and then
//	                             kills the child (a restart between the
//	                             drain and the re-queue), the marker
//	                             consumed
//	<script>/<sid>.wedge-on-<cmd> the next <cmd> (abort, clear_queue,
//	                             ...) is never answered: the child stops
//	                             reading stdin and stays alive (a child
//	                             blocked inside a tool call — the stop
//	                             escalation's pins), the marker consumed
//	                             so the respawned child is healthy
//	<script>/<sid>.sleeper       the next prompt starts a `sleep 300`
//	                             child process (a long tool call) and
//	                             writes its pid to <sid>.sleeper-pid,
//	                             the marker consumed
//	<script>/<sid>.suicide-once  the NEXT prompt kills the child
//	                             mid-turn (agent_start + exit 9), the
//	                             marker consumed — the queued message
//	                             dies with its child, and the respawn
//	                             (new generation) starts queue-empty
//	                             (piFakeRun clears .deferred at boot:
//	                             pi's queue is in-memory, it never
//	                             survives a process death)

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// TestPiFakeProcess is the re-exec entry point for the fake pi child.
// It returns immediately (a no-op test) unless PI_FAKE=1 is set in its
// environment; the fake loop then never returns.
func TestPiFakeProcess(t *testing.T) {
	if os.Getenv("PI_FAKE") != "1" {
		return
	}
	os.Exit(piFakeRun())
}

// piFakeSessionID resolves the child's session identity from argv
// (--session-id <id>), defaulting to the no-session shape.
func piFakeSessionID() string {
	args := os.Args
	for i := 0; i < len(args)-1; i++ {
		if args[i] == "--session-id" {
			return args[i+1]
		}
	}
	return "_nosession_"
}

// piFakeReadFile returns the file's content or "" when absent.
func piFakeReadFile(path string) string {
	b, err := os.ReadFile(path) //nolint:gosec // test fixture path
	if err != nil {
		return ""
	}
	return string(b)
}

// piFakeAppend appends one line to dir/name, creating as needed.
func piFakeAppend(dir, name, line string) {
	if dir == "" {
		return
	}
	_ = os.MkdirAll(dir, 0o755)
	f, err := os.OpenFile(filepath.Join(dir, name), //nolint:gosec // test fixture path
		os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return
	}
	defer func() { _ = f.Close() }()
	_, _ = f.WriteString(line + "\n")
}

// piFakeEmit writes one protocol line to stdout (flushed per line —
// the parent reads continuously).
func piFakeEmit(line string) {
	_, _ = os.Stdout.WriteString(line + "\n")
}

// piFakeRespond answers one command with the data payload (nil data →
// success with no payload; ok=false → a failed response).
func piFakeRespond(id, command string, data any, ok bool, errMsg string) {
	resp := map[string]any{
		"type":    "response",
		"id":      id,
		"command": command,
		"success": ok,
	}
	if data != nil {
		resp["data"] = data
	}
	if errMsg != "" {
		resp["error"] = errMsg
	}
	b, err := json.Marshal(resp)
	if err != nil {
		return
	}
	piFakeEmit(string(b))
}

// piFakeStateData renders get_state's data payload, defaulting to the
// idle in-memory session; PI_FAKE_STATE_DIR/<sid>.state.json overrides
// every field the supervisor consumes (isStreaming/isCompacting/model/
// sessionName).
func piFakeStateData(sid string) any {
	if raw := piFakeReadFile(filepath.Join(os.Getenv("PI_FAKE_STATE_DIR"), sid+".state.json")); raw != "" {
		var data any
		if json.Unmarshal([]byte(raw), &data) == nil {
			return data
		}
	}
	return map[string]any{
		"sessionId":    sid,
		"sessionName":  "Session " + sid,
		"isStreaming":  false,
		"isCompacting": false,
		"model": map[string]any{
			"id":            "test-model",
			"provider":      "fixture",
			"contextWindow": 128000,
		},
	}
}

// piFakeApplySetModelState persists the applied model halves to the
// session's state file — the real-pi semantics the stamp pins read
// back (set_model lands on the child; get_state reports it). The
// PI_FAKE_SET_MODEL_NOOP=1 knob arms the #2348 stillborn shape instead:
// the apply ACCEPTED, the child's model resolution never landed, the
// state keeps its boot default — the green-apply model-blind boot the
// spawn path's stamp verification exists to refuse.
func piFakeApplySetModelState(sid, provider, modelID string) {
	if os.Getenv("PI_FAKE_SET_MODEL_NOOP") == "1" {
		return
	}
	dir := os.Getenv("PI_FAKE_STATE_DIR")
	if dir == "" || sid == "" {
		return
	}
	data := map[string]any{
		"sessionId":    sid,
		"sessionName":  "Session " + sid,
		"isStreaming":  false,
		"isCompacting": false,
		"model": map[string]any{
			"id":            modelID,
			"provider":      provider,
			"contextWindow": 128000,
		},
	}
	raw, err := json.Marshal(data)
	if err != nil {
		return
	}
	piFakeWriteFile(dir, sid+".state.json", string(raw))
}

// piFakeStatsData renders get_session_stats' data payload; the dir
// override carries tokens/contextUsage.
func piFakeStatsData(sid string) any {
	if raw := piFakeReadFile(filepath.Join(os.Getenv("PI_FAKE_STATS_DIR"), sid+".stats.json")); raw != "" {
		var data any
		if json.Unmarshal([]byte(raw), &data) == nil {
			return data
		}
	}
	return map[string]any{
		"tokens": map[string]any{"input": 1, "output": 2, "cacheRead": 0, "cacheWrite": 0},
		"contextUsage": map[string]any{
			"tokens": 100, "contextWindow": 128000, "percent": 0.1,
		},
	}
}

// piFakePersistFileUserEntry appends the REAL session-format.md user
// entry shape to the session's persisted .jsonl (the #2222 file
// surface: production pi persists the user message entry to the
// session FILE at the run start — the durable tail the turn-resume
// scan classifies; the entries-dir growth above models the same fact
// for the get_entries surface). The parent is the file's current leaf
// (the last id-bearing line), the id a file-scoped counter — the fake
// keeps the two surfaces' id chains separate, exactly as two writes
// to two stores.
func piFakePersistFileUserEntry(sid, text string) {
	dir := os.Getenv("PI_FAKE_PERSIST_DIR")
	if dir == "" || text == "" {
		return
	}
	matches, _ := filepath.Glob(filepath.Join(dir, "*_"+sid+".jsonl")) //nolint:gosec // test fixture dir
	target := ""
	if len(matches) > 0 {
		target = matches[len(matches)-1]
	} else {
		target = filepath.Join(dir, time.Now().UTC().Format("20060102T150405")+"_"+sid+".jsonl")
	}
	raw := piFakeReadFile(target)
	parent := "null"
	ids := 0
	for _, line := range strings.Split(raw, "\n") {
		var probe struct {
			ID string `json:"id"`
		}
		if json.Unmarshal([]byte(strings.TrimSpace(line)), &probe) == nil && probe.ID != "" {
			parent = strconv.Quote(probe.ID)
			ids++
		}
	}
	id := fmt.Sprintf("fu%d", ids+1)
	entry := fmt.Sprintf(
		`{"type":"message","id":%q,"parentId":%s,"timestamp":%q,"message":{"role":"user","content":[{"type":"text","text":%q}]}}`,
		id, parent, time.Now().UTC().Format(time.RFC3339Nano), text)
	f, err := os.OpenFile(target, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644) //nolint:gosec // test fixture path
	if err != nil {
		return
	}
	defer func() { _ = f.Close() }()
	_, _ = f.WriteString(entry + "\n")
}

// piFakeRunScript emits the prompt's scripted event lines (one JSON
// record per line; blank lines and # comments allowed for readability).
// A missing <sid>.script falls back to _default.script (the any-id
// script the seam pins ride: the session id is minted inside the seam).
func piFakeRunScript(sid string) {
	dir := os.Getenv("PI_FAKE_SCRIPT_DIR")
	raw := piFakeReadFile(filepath.Join(dir, sid+".script"))
	if raw == "" {
		raw = piFakeReadFile(filepath.Join(dir, "_default.script"))
	}
	for _, line := range strings.Split(raw, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		piFakeEmit(line)
	}
}

// --- the 2026-12-13 queued-window knobs (file-driven; see the doc
// block at the top of this file) --------------------------------------

// piFakeDeferArmed reports whether the session's queued window is
// open (<entries>/<sid>.defer exists): prompts answer the "queued"
// disposition and do not persist — pi's busy-turn shape.
func piFakeDeferArmed(sid string) bool {
	return piFakeReadFile(filepath.Join(os.Getenv("PI_FAKE_ENTRIES_DIR"), sid+".defer")) != ""
}

// piFakeDeferRecord appends one queued prompt text to
// <entries>/<sid>.deferred — the stand-in for pi's in-memory queue
// (which is exactly why piFakeRun clears it at boot: the real queue
// dies with the process, the marker must too).
func piFakeDeferRecord(sid, text string) {
	dir := os.Getenv("PI_FAKE_ENTRIES_DIR")
	if dir == "" || text == "" {
		return
	}
	line, err := json.Marshal(map[string]string{"text": text})
	if err != nil {
		return
	}
	piFakeAppend(dir, sid+".deferred", string(line))
}

// piFakeDeferFlush models the turn boundary: when
// <entries>/<sid>.defer-release is present, every queued text
// recorded under .deferred is DELIVERED now — one USER entry per
// queued prompt, distinct ids (pi mints a fresh id per delivered
// prompt — the incident's distinct-ids signature), appended to the
// get_entries transcript exactly as pi writes them at run start —
// and both the queue file and the release marker are consumed.
func piFakeDeferFlush(sid string) {
	dir := os.Getenv("PI_FAKE_ENTRIES_DIR")
	if dir == "" {
		return
	}
	rel := filepath.Join(dir, sid+".defer-release")
	if piFakeReadFile(rel) == "" {
		return
	}
	_ = os.Remove(rel)
	qraw := strings.TrimSpace(piFakeReadFile(filepath.Join(dir, sid+".deferred")))
	if qraw == "" {
		return
	}
	_ = os.Remove(filepath.Join(dir, sid+".deferred"))
	path := filepath.Join(dir, sid+".entries.json")
	raw := piFakeReadFile(path)
	var doc struct {
		Entries []json.RawMessage `json:"entries"`
		LeafID  *string           `json:"leafId"`
	}
	_ = json.Unmarshal([]byte(raw), &doc)
	parent := "null"
	if doc.LeafID != nil && *doc.LeafID != "" {
		parent = strconv.Quote(*doc.LeafID)
	}
	for _, line := range strings.Split(qraw, "\n") {
		var q struct {
			Text string `json:"text"`
		}
		if json.Unmarshal([]byte(strings.TrimSpace(line)), &q) != nil || q.Text == "" {
			continue
		}
		id := fmt.Sprintf("dq%d", len(doc.Entries)+1)
		entry := fmt.Sprintf(
			`{"type":"message","id":%q,"parentId":%s,"timestamp":%q,"message":{"role":"user","content":[{"type":"text","text":%q}]}}`,
			id, parent, time.Now().UTC().Format(time.RFC3339Nano), q.Text)
		doc.Entries = append(doc.Entries, json.RawMessage(entry))
		doc.LeafID = &id
		parent = strconv.Quote(id)
	}
	out, err := json.Marshal(doc)
	if err != nil {
		return
	}
	_ = os.WriteFile(path, append(out, '\n'), 0o644)
}

// piFakeDeferDrain empties the queued-prompt records and returns
// their texts in order (the fake's clear_queue).
func piFakeDeferDrain(sid string) []string {
	dir := os.Getenv("PI_FAKE_ENTRIES_DIR")
	out := []string{}
	if dir == "" {
		return out
	}
	path := filepath.Join(dir, sid+".deferred")
	raw := strings.TrimSpace(piFakeReadFile(path))
	_ = os.Remove(path)
	for _, line := range strings.Split(raw, "\n") {
		var q struct {
			Text string `json:"text"`
		}
		if json.Unmarshal([]byte(strings.TrimSpace(line)), &q) == nil && q.Text != "" {
			out = append(out, q.Text)
		}
	}
	return out
}

// piFakeMarkerOnce consumes <script>/<sid><suffix> and reports whether
// it was present.
func piFakeMarkerOnce(sid, suffix string) bool {
	p := filepath.Join(os.Getenv("PI_FAKE_SCRIPT_DIR"), sid+suffix)
	if piFakeReadFile(p) == "" {
		return false
	}
	_ = os.Remove(p)
	return true
}

// piFakeStartSleeper starts a long-running child process (a tool call
// the agent is blocked in) and records its pid.
func piFakeStartSleeper(sid string) {
	cmd := exec.Command("sleep", "300") //nolint:gosec,noctx // fixed argv, test fixture
	if cmd.Start() != nil {
		return
	}
	piFakeWriteFile(os.Getenv("PI_FAKE_SCRIPT_DIR"), sid+".sleeper-pid", strconv.Itoa(cmd.Process.Pid))
}

// piFakeSuicideOnce reports whether the session's next prompt should
// kill the child mid-turn (<script>/<sid>.suicide-once present — the
// marker is consumed by this read: one death, not a crash loop).
func piFakeSuicideOnce(sid string) bool {
	p := filepath.Join(os.Getenv("PI_FAKE_SCRIPT_DIR"), sid+".suicide-once")
	if piFakeReadFile(p) == "" {
		return false
	}
	_ = os.Remove(p)
	return true
}

// piFakeDeferClearAtBoot drops the session's queued-prompt records:
// pi's queue is IN-MEMORY, so a (re)spawned child starts queue-empty —
// a prompt that died queued with its child is gone, and the flush can
// never resurrect it (the generation-scoped bridge key relies on this
// shape: a respawn's re-drive re-prompts, the dead copy stays dead).
func piFakeDeferClearAtBoot(sid string) {
	dir := os.Getenv("PI_FAKE_ENTRIES_DIR")
	if dir == "" {
		return
	}
	_ = os.Remove(filepath.Join(dir, sid+".deferred"))
}

// piFakePersist appends the session-transcript stand-in: one line per
// prompt, under the persisted <timestamp>_<sid>.jsonl name shape.
func piFakePersist(sid string) {
	dir := os.Getenv("PI_FAKE_PERSIST_DIR")
	if dir == "" {
		return
	}
	ts := time.Now().UTC().Format("20060102T150405")
	piFakeAppend(dir, ts+"_"+sid+".jsonl",
		`{"kind":"message","role":"user","summary":"prompt"}`)
}

// piFakePersistUserEntry appends one NOW-stamped user message entry
// to the session's get_entries surface (the real-pi "the run starts
// by persisting the user entry" shape — the admitter's text-scan
// oracle and the store reader's presence read this growth). The new
// entry becomes the leaf; the parent is the prior leaf (or null).
func piFakePersistUserEntry(sid, text string) {
	dir := os.Getenv("PI_FAKE_ENTRIES_DIR")
	if dir == "" || text == "" {
		return
	}
	path := filepath.Join(dir, sid+".entries.json")
	var doc struct {
		Entries []json.RawMessage `json:"entries"`
		LeafID  *string           `json:"leafId"`
	}
	if raw := piFakeReadFile(path); raw != "" {
		_ = json.Unmarshal([]byte(raw), &doc)
	}
	parent := "null"
	if doc.LeafID != nil && *doc.LeafID != "" {
		parent = strconv.Quote(*doc.LeafID)
	}
	id := fmt.Sprintf("fp%d", len(doc.Entries)+1)
	entry := fmt.Sprintf(
		`{"type":"message","id":%q,"parent":%s,"timestamp":%q,"message":{"role":"user","content":[{"type":"text","text":%q}]}}`,
		id, parent, time.Now().UTC().Format(time.RFC3339Nano), text)
	doc.Entries = append(doc.Entries, json.RawMessage(entry))
	doc.LeafID = &id
	out, err := json.Marshal(&doc)
	if err != nil {
		return
	}
	_ = os.WriteFile(path, append(out, '\n'), 0o644)
}

// piFakeAnswerOnPrompt writes the per-session get_entries answer when
// PI_FAKE_ANSWER_ON_PROMPT is set: the turn's persisted truth — one
// user entry (the prompt) plus one assistant entry (the env's text),
// leaf at the answer. The #2176 workflow-agent-node pins ride it: the
// executor's send waits for the turn to settle, then reads the answer
// OFF THE TRANSCRIPT (get_entries) — the file must exist by then, and
// the minted session id is unknown to the test up front, so the write
// rides the prompt command itself.
func piFakeAnswerOnPrompt(sid string) {
	answer := os.Getenv("PI_FAKE_ANSWER_ON_PROMPT")
	if answer == "" {
		return
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	userEntry := `{"type":"message","id":"u1","parentId":null,"timestamp":` + strconv.Quote(now) +
		`,"message":{"role":"user","content":[{"type":"text","text":"prompt"}]}}`
	assistantEntry := `{"type":"message","id":"a1","parentId":"u1","timestamp":` + strconv.Quote(now) +
		`,"message":{"role":"assistant","content":[{"type":"text","text":` + strconv.Quote(answer) + `}]}}`
	body := `{"entries":[` + userEntry + `,` + assistantEntry + `],"leafId":"a1"}`
	piFakeWriteFile(os.Getenv("PI_FAKE_ENTRIES_DIR"), sid+".entries.json", body)
}

// piFakePersistSessionInfo appends a session_info entry to the
// session's persisted file (creating it when absent): set_session_name
// on real pi lands in the file and surfaces in listings — the fake
// mirrors that so the rename round-trip is observable end to end.
func piFakePersistSessionInfo(sid, name string) {
	dir := os.Getenv("PI_FAKE_PERSIST_DIR")
	if dir == "" {
		return
	}
	matches, _ := filepath.Glob(filepath.Join(dir, "*_"+sid+".jsonl")) //nolint:gosec // test fixture dir
	target := ""
	if len(matches) > 0 {
		target = matches[len(matches)-1]
	} else {
		target = filepath.Join(dir, time.Now().UTC().Format("20060102T150405")+"_"+sid+".jsonl")
	}
	entry := map[string]any{"type": "session_info", "id": "si_" + strconv.FormatInt(time.Now().UnixNano(), 10)}
	if name != "" {
		entry["name"] = name
	}
	b, err := json.Marshal(entry)
	if err != nil {
		return
	}
	f, err := os.OpenFile(target, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644) //nolint:gosec // test fixture path
	if err != nil {
		return
	}
	defer func() { _ = f.Close() }()
	_, _ = f.Write(append(b, '\n'))
}

// piFakeEntriesFailArmed ticks the per-session get_entries failure
// knob (#2257's read-failure arm): while
// <PI_FAKE_ENTRIES_DIR>/<sid>.entriesfail holds a positive count,
// get_entries answers the failed envelope and the count decrements —
// one failure per call, so a test arms exactly N blind reads and the
// (N+1)th read recovers. Absent, zero, or non-numeric content
// disarms the knob (the healthy surface).
func piFakeEntriesFailArmed(sid string) bool {
	dir := os.Getenv("PI_FAKE_ENTRIES_DIR")
	if dir == "" {
		return false
	}
	path := filepath.Join(dir, sid+".entriesfail")
	raw := strings.TrimSpace(piFakeReadFile(path))
	if raw == "" {
		return false
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n <= 0 {
		return false
	}
	_ = os.WriteFile(path, []byte(strconv.Itoa(n-1)), 0o644) //nolint:gosec // test fixture dir
	return true
}

// piFakeEntriesData renders get_entries' data payload: the per-session
// entries file verbatim (entries + leafId), or the empty transcript
// when absent.
func piFakeEntriesData(sid string) any {
	if raw := piFakeReadFile(filepath.Join(os.Getenv("PI_FAKE_ENTRIES_DIR"), sid+".entries.json")); raw != "" {
		return json.RawMessage(raw)
	}
	return map[string]any{"entries": []any{}, "leafId": nil}
}

// piFakeModelsData renders get_available_models' data payload: the
// PI_FAKE_MODELS_JSON array verbatim (model objects — provider, id,
// contextWindow, input modalities; the #2227 metadata pins arm it with
// a known contextWindow), else a one-model default catalog.
func piFakeModelsData() any {
	if raw := os.Getenv("PI_FAKE_MODELS_JSON"); raw != "" {
		return json.RawMessage(raw)
	}
	return map[string]any{"models": []any{
		map[string]any{"provider": "fixture", "id": "fixture-model", "contextWindow": 1000},
	}}
}

// piFakeHugeRecord builds one agent_end record whose message array
// blows past bufio.Scanner's 64 KiB cap — the framing contract pinned
// the hard way (real agent_end records carry the full message array).
func piFakeHugeRecord(sid string) string {
	filler := strings.Repeat("x", 96*1024)
	return fmt.Sprintf(`{"type":"agent_end","willRetry":false,"message":[{"role":"assistant","text":"%s"}],"session":"%s"}`, filler, sid)
}

// piFakeRun is the fake's main loop: read commands, act, never return
// unless exiting. Exit paths: stdin EOF (default disposition), SIGTERM
// (default disposition; trapped when PI_FAKE_TRAP_TERM=1), SIGKILL
// (from the outside), or the scripted suicide.
func piFakeRun() int {
	sid := piFakeSessionID()
	piFakeAppend(os.Getenv("PI_FAKE_BOOTLOG_DIR"), sid+".boot",
		strings.Join(os.Args, " "))
	// The 2026-12-13 queued-window shape: pi's prompt queue is
	// in-memory, so every (re)spawn starts queue-empty — a prompt that
	// died queued with its child is gone for good.
	piFakeDeferClearAtBoot(sid)

	if os.Getenv("PI_FAKE_TRAP_TERM") == "1" {
		ch := make(chan os.Signal, 1)
		signal.Notify(ch, syscall.SIGTERM) // swallow: SIGKILL is the only exit
		go func() {
			for range ch {
			}
		}() //nolint:revive // deliberate swallow
	}
	if os.Getenv("PI_FAKE_HUGE_ON_BOOT") == "1" {
		piFakeEmit(piFakeHugeRecord(sid))
	}

	stopReadAfter := -1
	if v := os.Getenv("PI_FAKE_STOP_READ_AFTER"); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			stopReadAfter = n
		}
	}

	br := bufio.NewReaderSize(os.Stdin, 64*1024)
	read := 0
	for {
		line, err := br.ReadString('\n')
		if strings.TrimSpace(line) == "" && err != nil {
			// EOF (or read error): default is a clean exit — rpc.md's
			// "stdin EOF starts shutdown"; PI_FAKE_IGNORE_EOF keeps the
			// process alive so the signal ladder is exercised.
			if os.Getenv("PI_FAKE_IGNORE_EOF") == "1" {
				piFakeBlockForever()
			}
			// PI_FAKE_EOF_DELAY_MS: linger on EOF before the clean exit —
			// the slow-to-exit child. The reap sweep parks in the
			// ladder's grace while a later candidate is commanded
			// mid-pass (the #2284 review pin's posture).
			if v := os.Getenv("PI_FAKE_EOF_DELAY_MS"); v != "" {
				if ms, derr := strconv.Atoi(v); derr == nil && ms > 0 {
					time.Sleep(time.Duration(ms) * time.Millisecond)
				}
			}
			return 0
		}
		var cmd struct {
			Type        string `json:"type"`
			ID          string `json:"id"`
			SessionPath string `json:"sessionPath"`
			Name        string `json:"name"`
			Message     string `json:"message"`
			Provider    string `json:"provider"`
			ModelID     string `json:"modelId"`
		}
		if json.Unmarshal([]byte(strings.TrimSpace(line)), &cmd) != nil || cmd.Type == "" {
			// Malformed stdin JSON: the no-id parse-error response family.
			piFakeRespond("", "parse", nil, false, "invalid JSON")
			continue
		}
		read++
		if stopReadAfter >= 0 && read > stopReadAfter {
			// Wedge posture: stop consuming stdin, stay alive.
			piFakeBlockForever()
		}
		// The turn-boundary model: a present .defer-release flushes the
		// queued prompts into the transcript BEFORE this command is
		// answered (the oracle's get_entries read then sees the landed
		// entries — pi's delivery-at-run-start, observed at the
		// boundary).
		piFakeDeferFlush(sid)
		// set_model logs BOTH halves (provider + modelId) — the #2307
		// application pins assert the wire shape (pi REQUIRES the
		// provider half) and the apply-precedes-prompt ordering off
		// this log. REAL-pi semantics (the stamp pins' truth): the
		// applied model lands on the child's state, so a later get_state
		// reports it — the fake persists <sid>.state.json with the
		// applied halves (unless PI_FAKE_SET_MODEL_NOOP=1 arms the
		// #2348 stillborn shape: the apply accepted, the child's model
		// resolution never landed, the state keeps the boot default).
		if cmd.Type == "set_model" {
			piFakeAppend(os.Getenv("PI_FAKE_CMDLOG_DIR"), sid+".cmds",
				fmt.Sprintf("set_model provider=%s modelId=%s", cmd.Provider, cmd.ModelID))
			piFakeApplySetModelState(sid, cmd.Provider, cmd.ModelID)
		} else if cmd.SessionPath != "" {
			piFakeAppend(os.Getenv("PI_FAKE_CMDLOG_DIR"), sid+".cmds", cmd.Type+" "+cmd.SessionPath)
		} else {
			piFakeAppend(os.Getenv("PI_FAKE_CMDLOG_DIR"), sid+".cmds", cmd.Type)
		}
		// PI_FAKE_DELAY_CMD + PI_FAKE_DELAY_MS: hold ONE command type's
		// answer open (the synchronous-work window — the call-budget
		// pins' knob; real compact answers only after the summarization
		// turn, measured 57s live on 2026-12-11).
		if os.Getenv("PI_FAKE_DELAY_CMD") == cmd.Type {
			if d := os.Getenv("PI_FAKE_DELAY_MS"); d != "" {
				if ms, err := strconv.Atoi(d); err == nil && ms > 0 {
					time.Sleep(time.Duration(ms) * time.Millisecond)
				}
			}
		}
		if piFakeMarkerOnce(sid, ".wedge-on-"+cmd.Type) {
			piFakeBlockForever() // the child ignores its RPC channel from here on
		}
		switch cmd.Type {
		case "prompt":
			if piFakeMarkerOnce(sid, ".sleeper") {
				piFakeStartSleeper(sid)
			}
			if piFakeDeferArmed(sid) {
				// The 2026-12-13 queued window: accepted mid-run, persisted
				// only at DELIVERY (the next turn boundary — the
				// .defer-release flush above); no events (the busy turn
				// owns the stream), no persist.
				piFakeRespond(cmd.ID, cmd.Type, map[string]any{"disposition": "queued"}, true, "")
				piFakeDeferRecord(sid, cmd.Message)
			} else {
				piFakeRespond(cmd.ID, cmd.Type, map[string]any{"disposition": "started"}, true, "")
				piFakePersist(sid)
				// Real-pi shape (#2165 review r2): the run START persists
				// the user message entry — the get_entries surface the
				// admitter's text-scan oracle reads grows at the prompt,
				// not at a fixture plant. The persisted FILE grows the
				// real entry shape too (#2222: the durable tail the
				// turn-resume scan classifies is the file, not the
				// entries dir).
				piFakePersistUserEntry(sid, cmd.Message)
				piFakePersistFileUserEntry(sid, cmd.Message)
				// The #2176 env-gated answer shape (overwrites the entries
				// file with its u1/a1 pair when armed — those pins' truth).
				piFakeAnswerOnPrompt(sid)
			}
			if piFakeSuicideOnce(sid) {
				// One scripted death: the queued message dies with this
				// child (in pi the queue is in-memory); the respawn (a new
				// generation) starts queue-empty.
				piFakeEmit(`{"type":"agent_start"}`)
				return 9 // died mid-turn, no settle
			}
			if os.Getenv("PI_FAKE_SUICIDE_ON_PROMPT") == "1" {
				piFakeEmit(`{"type":"agent_start"}`)
				return 9 // died mid-turn, no settle
			}
			piFakeRunScript(sid)
		case "get_state":
			piFakeRespond(cmd.ID, cmd.Type, piFakeStateData(sid), true, "")
		case "get_session_stats":
			piFakeRespond(cmd.ID, cmd.Type, piFakeStatsData(sid), true, "")
		case "get_entries":
			if piFakeEntriesFailArmed(sid) {
				// The #2257 read-failure arm (at test scale): pi queues RPC
				// responses behind in-flight agent work, so a long turn
				// turns the admitter oracle's get_entries into a failed
				// envelope — the fixture answers that shape instead of the
				// data so the oracle sees the unverifiable-read window.
				piFakeRespond(cmd.ID, cmd.Type, nil, false,
					"get_entries unavailable: queued behind in-flight agent work (fixture arm)")
			} else {
				piFakeRespond(cmd.ID, cmd.Type, piFakeEntriesData(sid), true, "")
			}
		case "get_available_models":
			piFakeRespond(cmd.ID, cmd.Type, piFakeModelsData(), true, "")
		case "set_session_name":
			// Real-pi behavior: the name lands in the session file and
			// surfaces in listings (the rename round-trip's truth).
			piFakePersistSessionInfo(sid, cmd.Name)
			piFakeRespond(cmd.ID, cmd.Type, map[string]any{"ok": true}, true, "")
		case "compact":
			// PI_FAKE_COMPACT_VERDICT answers pi's success:false refusal
			// vocabulary instead ("Already compacted", "Nothing to
			// compact (session too small)", "No model selected") — the
			// benign-verdict pins' wire shape.
			if v := os.Getenv("PI_FAKE_COMPACT_VERDICT"); v != "" {
				piFakeRespond(cmd.ID, cmd.Type, nil, false, v)
				break
			}
			// Real-pi shape (rpc-commands.md #compact, pinned v1.5.2):
			// compaction_start {reason:"manual"} + compaction_end
			// {result} stream first, then the response envelope carries
			// the compaction result data (summary, firstKeptEntryId,
			// tokensBefore, estimatedTokensAfter — usage/details are
			// optional on the wire and omitted here).
			piFakeEmit(`{"type":"compaction_start","reason":"manual"}`)
			piFakeEmit(`{"type":"compaction_end","result":{"summary":"fixture compaction summary","firstKeptEntryId":"m1","tokensBefore":150000,"estimatedTokensAfter":32000}}`)
			piFakeRespond(cmd.ID, cmd.Type, map[string]any{
				"summary":              "fixture compaction summary",
				"firstKeptEntryId":     "m1",
				"tokensBefore":         150000,
				"estimatedTokensAfter": 32000,
			}, true, "")
		case "clear_queue":
			if piFakeDeferArmed(sid) {
				// The queued window's drain (real pi: both queues emptied,
				// their texts returned).
				piFakeRespond(cmd.ID, cmd.Type, map[string]any{"steering": []string{}, "followUp": piFakeDeferDrain(sid)}, true, "")
				break
			}
			piFakeRespond(cmd.ID, cmd.Type, map[string]any{"ok": true}, true, "")
		case "abort":
			if piFakeDeferArmed(sid) {
				// pi 1.10: the aborted run settles; the queue is left as is
				// and does not run until the next wake.
				piFakeEmit(`{"type":"agent_settled","aborted":true}`)
				piFakeRespond(cmd.ID, cmd.Type, nil, true, "")
				if piFakeMarkerOnce(sid, ".suicide-after-abort") {
					return 9 // the child dies between the drain and the re-queue
				}
				break
			}
			piFakeRespond(cmd.ID, cmd.Type, map[string]any{"ok": true}, true, "")
		case "follow_up":
			// Queued into the in-memory queue (delivered at the boundary).
			piFakeRespond(cmd.ID, cmd.Type, map[string]any{"disposition": "queued"}, true, "")
			piFakeDeferRecord(sid, cmd.Message)
		case "switch_session", "set_model":
			piFakeRespond(cmd.ID, cmd.Type, map[string]any{"ok": true}, true, "")
		default:
			piFakeRespond(cmd.ID, cmd.Type, nil, false, "unknown command "+cmd.Type)
		}
		if err != nil {
			if os.Getenv("PI_FAKE_IGNORE_EOF") == "1" {
				piFakeBlockForever()
			}
			return 0
		}
	}
}

// piFakeBinary writes the wrapper script that execs THIS test binary
// in fake mode, passing its own argv through (so piChildCmd's
// `--mode rpc …` flags land in the fake's os.Args for the boot log).
// The script is the spawn config's Binary; the protocol logic lives in
// the re-exec'd test binary above.
func piFakeBinary(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	script := filepath.Join(dir, "pi")
	//nolint:gosec // os.Args[0] is the trusted test binary path
	content := "#!/bin/sh\nexec \"" + os.Args[0] + "\" -test.run=^TestPiFakeProcess$ -- \"$@\"\n"
	if err := os.WriteFile(script, []byte(content), 0o755); err != nil {
		panic(fmt.Sprintf("fake pi wrapper: %v", err))
	}
	return script
}

// piFakeBaseConfig is the shared spawn config for fake-driven tests:
// the wrapper binary, file-driven knobs under fixtureDir, and the env
// the fake reads.
func piFakeBaseConfig(t *testing.T, fixtureDir string, extraEnv ...string) piSpawnConfig {
	t.Helper()
	for _, sub := range []string{"state", "stats", "script", "persist", "entries", "boot", "cmds"} {
		if err := os.MkdirAll(filepath.Join(fixtureDir, sub), 0o755); err != nil {
			panic(err)
		}
	}
	env := append([]string{
		"PI_FAKE=1",
		"PI_FAKE_STATE_DIR=" + filepath.Join(fixtureDir, "state"),
		"PI_FAKE_STATS_DIR=" + filepath.Join(fixtureDir, "stats"),
		"PI_FAKE_SCRIPT_DIR=" + filepath.Join(fixtureDir, "script"),
		"PI_FAKE_PERSIST_DIR=" + filepath.Join(fixtureDir, "persist"),
		"PI_FAKE_ENTRIES_DIR=" + filepath.Join(fixtureDir, "entries"),
		"PI_FAKE_BOOTLOG_DIR=" + filepath.Join(fixtureDir, "boot"),
		"PI_FAKE_CMDLOG_DIR=" + filepath.Join(fixtureDir, "cmds"),
	}, extraEnv...)
	return piSpawnConfig{
		Binary:     piFakeBinary(t),
		SessionDir: filepath.Join(fixtureDir, "sessions"),
		AgentDir:   filepath.Join(fixtureDir, "agent"),
		Env:        env,
	}
}

// piFakeWriteFile is filepath.WriteFile with the fixture dir made.
func piFakeWriteFile(dir, name, content string) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		panic(err)
	}
	if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil { //nolint:gosec // test fixture
		panic(err)
	}
}

// piFakeLines reads a fixture file's lines (empty slice when absent).
func piFakeLines(path string) []string {
	b, err := os.ReadFile(path) //nolint:gosec // test fixture path
	if err != nil {
		return nil
	}
	var out []string
	for _, l := range strings.Split(string(b), "\n") {
		if l != "" {
			out = append(out, l)
		}
	}
	return out
}

// piFakeBlockForever parks without tripping the all-asleep deadlock
// detector (a bare select{} can fatal when every goroutine is parked;
// a timer sleep never does).
func piFakeBlockForever() {
	for {
		time.Sleep(time.Hour)
	}
}
