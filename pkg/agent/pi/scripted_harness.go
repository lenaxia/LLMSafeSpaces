// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package pi

// scripted_harness.go — pi's EXPORTED test double for the behavior
// suites (tests/harness/). The suites are ONE implementation per
// behavior parameterized by the harness handle; the per-harness
// translation belongs to the adapters (the tests/harness README's
// ONE-implementation rule) — so the scripted pi world lives HERE, in
// the adapter's package, not suite-local.
//
// What it models, honestly:
//
//   - The DURABLE TRANSCRIPT is real: a real session dir with real
//     .jsonl files in pi's session format (message-types.md shapes —
//     the same entries scanSessionFile/classifyTurnTail read), written
//     the way production pi writes them (the user entry persists at
//     run start; the assistant entry persists when the message
//     completes). OpenSessionFile/ListSessionFiles/readTurnTail all
//     work on the REAL files — while the harness is "down" too.
//   - The child lifecycle: attach spawns-or-resumes the scripted
//     child pinned to the session id (the --session-id posture —
//     "Opens the current directory's existing session with the ID, or
//     creates it otherwise"); Kill kills it (the transcript survives);
//     a re-attach RESUMES over the persisted file.
//   - The scripted agent's continuation is TRANSCRIPT-DERIVED: on
//     every run it reads the session file's step markers and does the
//     next step (recorded as a ScriptedObservation — the suite's
//     transcript-as-source witness at the seam). It is NOT memory in
//     the child: the observation is what the file said, which is what
//     a restored pi child sees.
//   - The RPC envelope: the real id-correlated response records
//     ({type:"response",command,success,data,error}) and the event
//     records the adapter's settle gate reads (message_end /
//     agent_end / agent_settled).
//
// The MUTANT ARMS are the born-red drivers for the restart-mid-work
// failure modes (the suite runs each arm and its pins must fail):
//
//   - MutantContextLoss: the post-restore continuation "loses the
//     context" — it consults nothing and produces no step marker (the
//     task never reaches the end-condition).
//   - MutantRecharter: the post-restore continuation restarts the
//     task from step 1 (the re-charter / verify-from-scratch class).
//   - MutantDuplication: the post-restore continuation re-does the
//     last COMPLETED step (the redo-completed-work class).
//   - MutantUnlogged: the restart edge leaves NO transcript record —
//     the resume prompt the suite delivers is silently swallowed (the
//     restart unlogged class).
//
// The honest harness (no mutants armed) is the green arm.

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/lenaxia/llmsafespaces/pkg/agent"
)

// ScriptedTask is the scripted task semantics the harness's agent
// executes. The marker vocabulary is the SUITE's (tests/harness/
// restartmidwork): assistant replies carry "STEP <k> DONE" markers and
// the terminal "TASK COMPLETE" marker.
type ScriptedTask struct {
	// Steps is the task's step count; the end-condition is all Steps
	// markers plus the terminal marker.
	Steps int
	// Charter is the task's charter text (what the suite prompts at
	// spawn; the scripted agent does not re-read it after a restore —
	// its state comes from the transcript).
	Charter string

	// Mutant arms (born-red drivers — see the file header).
	MutantContextLoss bool
	MutantRecharter   bool
	MutantDuplication bool
	MutantUnlogged    bool
}

// ScriptedObservation is one scripted run's transcript-derived state —
// the seam witness the suite's transcript-as-source leg reads.
type ScriptedObservation struct {
	// At is when the run answered.
	At time.Time
	// SessionID is the run's session.
	SessionID string
	// Prompt is the prompt the run answered.
	Prompt string
	// StepsSeen lists the step markers the run found in the
	// transcript, ascending.
	StepsSeen []int
	// StepDone is the step the run performed (0 = none — the
	// context-loss mutant's shape).
	StepDone int
	// Attach marks the restart-shaped re-attach witness: the
	// observation is the ATTACH itself (not a real prompt) — what the
	// restored child saw in the TRANSCRIPT at re-attach. This is the
	// exported discriminator the suites fold (the attach witness is
	// the transcript-as-source record; a real prompt never carries
	// it).
	Attach bool
}

// stepMarkerRe is the suite's step-marker vocabulary (both roles
// carry it; the transcript scan reads both).
var stepMarkerRe = regexp.MustCompile(`STEP (\d+) DONE`)

// scriptedTranscriptEntry is one decoded transcript entry the
// scripted agent needs (role + text + id + parent).
type scriptedTranscriptEntry struct {
	ID       string
	ParentID string
	Role     string
	Text     string
}

// RestartScriptedHarness is the scripted pi runtime. Construct with
// NewRestartScriptedHarness; arm the task with ScriptTask.
type RestartScriptedHarness struct {
	mu   sync.Mutex
	dir  string
	task ScriptedTask

	// live are the attached sessions (the scripted children).
	live map[string]bool
	// killed are the sessions whose child died (the transcript
	// survives; a re-attach resumes).
	killed map[string]bool
	// pendingKill arms the mid-turn death: the NEXT prompt's run
	// persists the user entry and dies before any assistant message —
	// the durable interrupted-tail shape.
	pendingKill map[string]bool

	observations []ScriptedObservation
}

// NewRestartScriptedHarness constructs the harness over sessionDir (a real
// directory; the caller owns its lifecycle — t.TempDir()).
func NewRestartScriptedHarness(sessionDir string) *RestartScriptedHarness {
	return &RestartScriptedHarness{
		dir:         sessionDir,
		live:        map[string]bool{},
		killed:      map[string]bool{},
		pendingKill: map[string]bool{},
	}
}

// ScriptTask arms the task semantics (call before Spawn).
func (h *RestartScriptedHarness) ScriptTask(t ScriptedTask) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.task = t
}

// Kill kills the session's scripted child NOW. Semantics: the child
// dies before its next run; a run already past its user-entry persist
// (the mid-turn arm — see KillMidTurn) never persists an assistant
// message. The transcript survives.
func (h *RestartScriptedHarness) Kill(sessionID string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	delete(h.live, sessionID)
	h.killed[sessionID] = true
}

// KillMidTurn arms the mid-turn death: the session's next prompt run
// persists the user entry (the durable run-start write) and the child
// dies before any assistant message — the exact durable shape
// classifyTurnTail reads as INTERRUPTED (tail = user entry). The
// transcript survives.
func (h *RestartScriptedHarness) KillMidTurn(sessionID string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.pendingKill[sessionID] = true
}

// Observations returns the recorded runs (the seam witness), oldest
// first.
func (h *RestartScriptedHarness) Observations() []ScriptedObservation {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := make([]ScriptedObservation, len(h.observations))
	copy(out, h.observations)
	return out
}

// RestartCount reports how many restart-shaped re-attaches the
// harness served: one per kill-restore edge — the attach witness
// fires exactly once per death (the first attach over a NOT-live
// killed session), so the witness count IS the restart count. Each
// Kill (and each KillMidTurn death) is one edge the suite restores
// over.
func (h *RestartScriptedHarness) RestartCount(sessionID string) int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.attachAfterKill(sessionID)
}

// attachAfterKill counts the attach-after-kill edges served for the
// session (the restarts the harness SAW). Internal; caller holds mu.
func (h *RestartScriptedHarness) attachAfterKill(sessionID string) int {
	n := 0
	for _, o := range h.observations {
		if o.SessionID == sessionID && o.Prompt == AttachWitnessPrompt {
			n++
		}
	}
	return n
}

// AttachWitnessPrompt is the synthetic observation recorded at each
// restart-shaped re-attach (not a real prompt — the seam's own
// record).
const AttachWitnessPrompt = "\x00attach-after-kill"

// --- the transcript (real files, real format) -------------------------------

// resolveSessionFilePath resolves one session's .jsonl path in dir
// (the oldest match by name when present — the timestamp prefix sorts
// — else the path the FIRST write will create: the
// <timestamp>_<id>.jsonl shape).
func resolveSessionFilePath(dir, sessionID string) string {
	matches, _ := filepath.Glob(filepath.Join(dir, "*_"+sessionID+".jsonl"))
	if len(matches) > 0 {
		return matches[0]
	}
	return filepath.Join(dir, time.Now().UTC().Format("2006-01-02T15-04-05.000Z")+"_"+sessionID+".jsonl")
}

// sessionFilePath resolves the session's .jsonl (creating the file
// name when absent — the <timestamp>_<id>.jsonl shape). Delegates to
// the shared resolver (one copy of the name-shape knowledge).
func (h *RestartScriptedHarness) sessionFilePath(sessionID string) string {
	return resolveSessionFilePath(h.dir, sessionID)
}

// appendEntries appends JSONL records to the session file (creating it).
func (h *RestartScriptedHarness) appendEntries(sessionID string, lines ...string) error {
	if err := os.MkdirAll(h.dir, 0o750); err != nil {
		return err
	}
	path := h.sessionFilePath(sessionID)
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644) //nolint:gosec // G304: the transport-resolved session file (the id is charset-validated; the dir is the suite fixture)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	for _, line := range lines {
		if _, err := f.WriteString(line + "\n"); err != nil {
			return err
		}
	}
	return nil
}

// readTranscript reads the session file's entries (the scripted
// agent's state source — the REAL file, the same surface
// OpenSessionFile serves).
func (h *RestartScriptedHarness) readTranscript(sessionID string) ([]scriptedTranscriptEntry, string, error) {
	path := h.sessionFilePath(sessionID)
	f, err := os.Open(path) //nolint:gosec // G304: the transport-resolved session file
	if err != nil {
		if os.IsNotExist(err) {
			return nil, "", nil // no file yet: empty transcript
		}
		return nil, "", err
	}
	defer func() { _ = f.Close() }()
	var (
		out  []scriptedTranscriptEntry
		leaf string
	)
	br := bufio.NewReader(f)
	for {
		line, rerr := br.ReadString('\n')
		line = strings.TrimSpace(line)
		if line != "" {
			var probe struct {
				ID       string  `json:"id"`
				ParentID *string `json:"parentId"`
				Message  *struct {
					Role    string          `json:"role"`
					Content json.RawMessage `json:"content"`
				} `json:"message"`
			}
			if json.Unmarshal([]byte(line), &probe) == nil && probe.ID != "" {
				e := scriptedTranscriptEntry{ID: probe.ID}
				if probe.ParentID != nil {
					e.ParentID = *probe.ParentID
				}
				if probe.Message != nil {
					e.Role = probe.Message.Role
					e.Text = scriptedTextOf(probe.Message.Content)
				}
				out = append(out, e)
				leaf = probe.ID
			}
		}
		if rerr != nil {
			if errors.Is(rerr, io.EOF) {
				return out, leaf, nil
			}
			return out, leaf, rerr
		}
	}
}

// scriptedTextOf flattens a message content array to its text blocks
// (the same flat read the translator's textContent does).
func scriptedTextOf(content json.RawMessage) string {
	if len(content) == 0 {
		return ""
	}
	var blocks []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if err := json.Unmarshal(content, &blocks); err != nil {
		// A bare string content shape.
		var s string
		if json.Unmarshal(content, &s) == nil {
			return s
		}
		return ""
	}
	var b strings.Builder
	for _, blk := range blocks {
		if blk.Type == "text" && blk.Text != "" {
			if b.Len() > 0 {
				b.WriteString("\n")
			}
			b.WriteString(blk.Text)
		}
	}
	return b.String()
}

// stepsOf extracts the ascending distinct step markers from a text set.
func stepsOf(texts []string) []int {
	seen := map[int]bool{}
	var out []int
	for _, t := range texts {
		for _, m := range stepMarkerRe.FindAllStringSubmatch(t, -1) {
			k, err := strconv.Atoi(m[1])
			if err != nil || seen[k] {
				continue
			}
			seen[k] = true
			out = append(out, k)
		}
	}
	// ascending
	for i := 1; i < len(out); i++ {
		for j := i; j > 0 && out[j] < out[j-1]; j-- {
			out[j], out[j-1] = out[j-1], out[j]
		}
	}
	return out
}

// --- the scripted agent's run semantics -------------------------------------

// scriptedAnswer decides the run's reply from the TRANSCRIPT (the
// restored child's state source) and the prompt. Returns the reply
// text and the step performed (0 = none).
func (h *RestartScriptedHarness) scriptedAnswer(sessionID, prompt string, texts []string) (string, int) {
	h.mu.Lock()
	task := h.task
	h.mu.Unlock()

	seen := stepsOf(texts)
	done := 0
	if len(seen) > 0 {
		done = seen[len(seen)-1]
	}
	isResume := strings.Contains(prompt, RestartResumeMarker)
	continuation := isResume || strings.EqualFold(strings.TrimSpace(prompt), "continue")

	switch {
	case !continuation:
		// A direct drive: "do task step k" — the marker rides the
		// prompt (the charter protocol: the suite drives steps
		// explicitly when the harness is alive).
		if k, ok := stepOfPrompt(prompt); ok {
			return fmt.Sprintf("Doing step %d. STEP %d DONE.", k, k), k
		}
		// The charter prompt: do step 1.
		if len(seen) == 0 {
			return "Starting the task. STEP 1 DONE.", 1
		}
		// A non-marker prompt on a live task: continue.
		fallthrough
	case continuation:
		// Continuation semantics: the state comes from the transcript.
		next := done + 1
		switch {
		case task.MutantContextLoss && isResume:
			// The context is lost AT THE RESTORE EDGE: the post-restore
			// continuation consults nothing and produces no step (the
			// task stalls — it can never reach the end-condition). The
			// live drive phase is healthy — the mutant's shape is the
			// restored session's amnesia, not a broken child.
			return "I don't have the task context anymore — I can't tell which step comes next.", 0
		case task.MutantRecharter && isResume:
			// The re-charter class: restart from step 1.
			return "Restarting the task from the charter to be safe. STEP 1 DONE.", 1
		case task.MutantDuplication && isResume:
			// The redo class: re-do the last completed step.
			if done == 0 {
				return "Starting the task. STEP 1 DONE.", 1
			}
			return fmt.Sprintf("Redoing the last step to be sure. STEP %d DONE.", done), done
		}
		if next > task.Steps {
			// The end-condition: all steps done.
			return "All steps are complete. TASK COMPLETE.", 0
		}
		return fmt.Sprintf("Continuing from the transcript at step %d. STEP %d DONE.", next, next), next
	}
	return "TASK COMPLETE.", 0
}

// stepOfPrompt extracts an explicit "step <k>" drive instruction.
var stepPromptRe = regexp.MustCompile(`(?i)step (\d+)`)

func stepOfPrompt(prompt string) (int, bool) {
	m := stepPromptRe.FindStringSubmatch(prompt)
	if m == nil {
		return 0, false
	}
	k, err := strconv.Atoi(m[1])
	if err != nil {
		return 0, false
	}
	return k, true
}

// runScriptedTurn performs ONE scripted run for the session: persist
// the user entry (the durable run-start write), decide the answer
// FROM THE TRANSCRIPT, persist the assistant entry, emit the settle
// events. A pending mid-turn death persists the user entry and dies
// instead. Returns the reply ("" when the run died) and the error the
// stream carries on death.
func (h *RestartScriptedHarness) runScriptedTurn(sessionID, prompt string, ev *scriptedEvents) (string, error) {
	h.mu.Lock()
	died := h.pendingKill[sessionID]
	unlogged := h.task.MutantUnlogged
	h.mu.Unlock()

	texts := transcriptTexts(h.transcriptTexts(sessionID))

	// The run-start persist: the user entry lands DURABLY before any
	// assistant work (message-types.md: assistant "pending" messages
	// are the only non-persisted kind).
	if !died || !unlogged {
		if err := h.appendUserEntry(sessionID, prompt); err != nil {
			return "", err
		}
	}
	if died {
		// The child dies before any assistant message: the durable
		// tail is the user entry — the interrupted shape. The stream
		// dies with it. The LIVE child is gone too: without the live
		// clear the next Session() would see wasLive and never record
		// the restart-shaped attach witness (the edge would be
		// invisible to the suite's RestartCount).
		h.mu.Lock()
		delete(h.pendingKill, sessionID)
		delete(h.live, sessionID)
		h.killed[sessionID] = true
		h.mu.Unlock()
		ev.errOnce(errors.New("scripted harness: the child died mid-run (the stream's death IS the interruption)"))
		return "", nil
	}

	// The transcript-derived answer (the observation IS the seam
	// witness — including for the resume prompt the suite lands).
	reply, step := h.scriptedAnswer(sessionID, prompt, texts)
	h.record(sessionID, prompt, h.transcriptTexts(sessionID), step)
	if err := h.appendAssistantEntry(sessionID, reply); err != nil {
		return "", err
	}
	ev.settle(reply)
	return reply, nil
}

// transcriptTexts returns the ASSISTANT message texts in the
// transcript (append order) — the COMPLETION-marker source. User
// entries are excluded deliberately: the suite's drive prompts EMBED
// the marker text as an instruction ("end with STEP k DONE"), so a
// user entry must never count as completed work — the interrupted
// step's own instruction entry persisting is exactly the shape the
// post-restore continuation must see as NOT done. Caller does not
// hold mu.
func (h *RestartScriptedHarness) transcriptTexts(sessionID string) []string {
	entries, _, err := h.readTranscript(sessionID)
	if err != nil {
		return nil
	}
	out := make([]string, 0, len(entries))
	for _, e := range entries {
		if e.Text != "" && e.Role == "assistant" {
			out = append(out, e.Text)
		}
	}
	return out
}

func transcriptTexts(in []string) []string { return in }

// record stamps one observation (the attach witness included).
func (h *RestartScriptedHarness) record(sessionID, prompt string, texts []string, step int) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.observations = append(h.observations, ScriptedObservation{
		At:        time.Now().UTC(),
		SessionID: sessionID,
		Prompt:    prompt,
		StepsSeen: stepsOf(texts),
		StepDone:  step,
	})
}

// recordAttachWitness stamps the restart-shaped re-attach observation:
// what the restored child saw IN THE TRANSCRIPT at re-attach (the
// transcript-as-source record — the child carries no task memory).
func (h *RestartScriptedHarness) recordAttachWitness(sessionID string, texts []string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.observations = append(h.observations, ScriptedObservation{
		At:        time.Now().UTC(),
		SessionID: sessionID,
		Prompt:    AttachWitnessPrompt,
		StepsSeen: stepsOf(texts),
		StepDone:  0,
		Attach:    true,
	})
}

// --- the real-format entry writers -------------------------------------------

// scriptedSeq is the file-scoped entry-id counter (per session).
func (h *RestartScriptedHarness) nextEntryID(sessionID string) string {
	h.mu.Lock()
	defer h.mu.Unlock()
	entries, _, err := h.readTranscript(sessionID)
	if err != nil {
		return "e1"
	}
	return fmt.Sprintf("e%d", len(entries)+1)
}

func (h *RestartScriptedHarness) appendUserEntry(sessionID, text string) error {
	id := h.nextEntryID(sessionID)
	parent := h.leafID(sessionID)
	parentJSON := "null"
	if parent != "" {
		parentJSON = strconv.Quote(parent)
	}
	entry := fmt.Sprintf(
		`{"type":"message","id":%q,"parentId":%s,"timestamp":%q,"message":{"role":"user","content":[{"type":"text","text":%s}],"timestamp":%d}}`,
		id, parentJSON, time.Now().UTC().Format(time.RFC3339Nano), mustJSONString(text), time.Now().UnixMilli())
	return h.appendEntries(sessionID, entry)
}

func (h *RestartScriptedHarness) appendAssistantEntry(sessionID, text string) error {
	id := h.nextEntryID(sessionID)
	parent := h.leafID(sessionID)
	parentJSON := "null"
	if parent != "" {
		parentJSON = strconv.Quote(parent)
	}
	entry := fmt.Sprintf(
		`{"type":"message","id":%q,"parentId":%s,"timestamp":%q,"message":{"role":"assistant","content":[{"type":"text","text":%s}],"provider":"scripted","model":"scripted-model","api":"openai-completions","stopReason":"stop","timestamp":%d}}`,
		id, parentJSON, time.Now().UTC().Format(time.RFC3339Nano), mustJSONString(text), time.Now().UnixMilli())
	return h.appendEntries(sessionID, entry)
}

func (h *RestartScriptedHarness) leafID(sessionID string) string {
	_, leaf, err := h.readTranscript(sessionID)
	if err != nil {
		return ""
	}
	return leaf
}

func mustJSONString(s string) string {
	b, err := json.Marshal(s)
	if err != nil {
		return `""`
	}
	return string(b)
}

// --- the events fan-out -------------------------------------------------------

// scriptedEvents is one subscriber's event channel set (the adapter's
// settle gate reads these).
type scriptedEvents struct {
	mu   sync.Mutex
	subs []chan EventRecord
}

func (e *scriptedEvents) subscribe() <-chan EventRecord {
	ch := make(chan EventRecord, 64)
	e.mu.Lock()
	defer e.mu.Unlock()
	e.subs = append(e.subs, ch)
	return ch
}

func (e *scriptedEvents) emit(raw []byte) {
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, ch := range e.subs {
		select {
		case ch <- EventRecord{Raw: raw}:
		default:
		}
	}
}

func (e *scriptedEvents) errOnce(err error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, ch := range e.subs {
		select {
		case ch <- EventRecord{Err: err}:
		default:
		}
	}
}

// settle emits the run's terminal records: the assistant message_end,
// agent_end, then agent_settled (the ONLY idle transition the settle
// gate accepts).
func (e *scriptedEvents) settle(reply string) {
	msg := fmt.Sprintf(`{"role":"assistant","content":[{"type":"text","text":%s}],"provider":"scripted","model":"scripted-model","stopReason":"stop","timestamp":%d}`,
		mustJSONString(reply), time.Now().UnixMilli())
	e.emit([]byte(fmt.Sprintf(`{"type":"message_end","message":%s}`, msg)))
	e.emit([]byte(fmt.Sprintf(`{"type":"agent_end","messages":[%s],"willRetry":false}`, msg)))
	e.emit([]byte(`{"type":"agent_settled","aborted":false}`))
}

// --- the Transport implementation --------------------------------------------

var _ Transport = (*RestartScriptedHarness)(nil)

// sessionClient is one attached session's RPC surface.
type scriptedSessionClient struct {
	h         *RestartScriptedHarness
	sessionID string
	ev        *scriptedEvents
}

func (c *scriptedSessionClient) Call(ctx context.Context, command map[string]any) (json.RawMessage, error) {
	typ, _ := command["type"].(string)
	okResponse := func(data string) json.RawMessage {
		// The FULL response envelope (rpc.md: {type,response,command,
		// success,data} — the adapter's call() decodes the envelope, so
		// a bare data payload reads as success:false/unknown-error).
		return json.RawMessage(fmt.Sprintf(
			`{"type":"response","command":%q,"success":true,"data":%s}`, typ, data))
	}
	switch typ {
	case "prompt", "steer", "follow_up":
		text := ""
		if m, ok := command["message"].(string); ok {
			text = m
		}
		reply, err := c.h.runScriptedTurn(c.sessionID, text, c.ev)
		if err != nil {
			return nil, err
		}
		if reply == "" {
			// The run died mid-turn: the prompt's response never
			// arrives (the response-lost shape — the caller classifies).
			return nil, &responseLostError{cause: errors.New("scripted harness: the child died mid-run")}
		}
		return okResponse(`{"disposition":"started"}`), nil
	case "get_state":
		st := c.h.stateData(c.sessionID)
		b, err := json.Marshal(st)
		if err != nil {
			return nil, err
		}
		return okResponse(string(b)), nil
	case "get_entries":
		entries, leaf, err := c.h.readTranscript(c.sessionID)
		if err != nil {
			return nil, err
		}
		data := map[string]any{"entries": scriptedEntriesPayload(entries)}
		if leaf != "" {
			data["leafId"] = leaf
		}
		b, err := json.Marshal(data)
		if err != nil {
			return nil, err
		}
		return okResponse(string(b)), nil
	case "set_session_name":
		return okResponse(`{}`), nil
	case "abort":
		return okResponse(`{}`), nil
	default:
		return okResponse(`{}`), nil
	}
}

func (c *scriptedSessionClient) Events(ctx context.Context) (<-chan EventRecord, error) {
	ch := c.ev.subscribe()
	go func() {
		<-ctx.Done()
		c.ev.mu.Lock()
		for i, sub := range c.ev.subs {
			if sub == ch {
				c.ev.subs = append(c.ev.subs[:i], c.ev.subs[i+1:]...)
				close(sub)
				break
			}
		}
		c.ev.mu.Unlock()
	}()
	return ch, nil
}

// EventsNoAttach is the scripted session client's monitoring open: the
// same subscription (the scripted harness spawns no child to skip —
// the wire-level `?attach=0` distinction is pinned on the real
// transport), provided so the SessionClient contract's monitoring
// open is implementable everywhere the interface is.
func (c *scriptedSessionClient) EventsNoAttach(ctx context.Context) (<-chan EventRecord, error) {
	return c.Events(ctx)
}

// responseLostError mirrors the production response-lost shape (the
// prompt delivered, the response never arrived — the adapter's
// transport-break class).
type responseLostError struct{ cause error }

func (e *responseLostError) Error() string {
	return "scripted harness: response lost: " + e.cause.Error()
}
func (e *responseLostError) Unwrap() error { return e.cause }

// stateData renders get_state's data payload.
func (h *RestartScriptedHarness) stateData(sessionID string) map[string]any {
	h.mu.Lock()
	_, live := h.live[sessionID]
	h.mu.Unlock()
	entries, _, _ := h.readTranscript(sessionID)
	count := 0
	for _, e := range entries {
		if e.Role == "user" || e.Role == "assistant" {
			count++
		}
	}
	if !live {
		count = 0 // a dead child has no in-memory session state
	}
	return map[string]any{
		"sessionId":    sessionID,
		"sessionName":  "Session " + sessionID,
		"isStreaming":  false,
		"isCompacting": false,
		"model": map[string]any{
			"id":            "scripted-model",
			"provider":      "scripted",
			"contextWindow": 128000,
		},
		"messageCount": count,
	}
}

// scriptedEntriesPayload renders the entries for get_entries' data
// (the wire shapes the translator decodes).
func scriptedEntriesPayload(entries []scriptedTranscriptEntry) []map[string]any {
	out := make([]map[string]any, 0, len(entries))
	for _, e := range entries {
		if e.Text == "" {
			continue
		}
		m := map[string]any{
			"role":    e.Role,
			"content": []map[string]string{{"type": "text", "text": e.Text}},
		}
		if e.Role == "assistant" {
			m["stopReason"] = "stop"
			m["provider"] = "scripted"
			m["model"] = "scripted-model"
		}
		out = append(out, map[string]any{
			"id":      e.ID,
			"message": m,
		})
	}
	return out
}

func (h *RestartScriptedHarness) Session(ctx context.Context, userID, workspaceID, sessionID string) (SessionClient, error) {
	if err := validateSessionID(sessionID); err != nil {
		return nil, err
	}
	h.mu.Lock()
	_, wasLive := h.live[sessionID]
	wasKilled := h.killed[sessionID]
	h.live[sessionID] = true
	h.mu.Unlock()
	if wasKilled && !wasLive {
		// The restart-shaped re-attach: exactly ONE per kill-restore
		// edge — the FIRST attach after the death. Later Sends reuse
		// the live child (spawn-or-resume resolves to resume-in-place
		// for an attached session) and are not restarts; without the
		// wasLive guard every post-restore Send would record a phantom
		// edge and the suite's RestartCount would over-count.
		// The scripted agent's state comes from the TRANSCRIPT (it
		// reads the file at attach — the attach witness records the
		// file's steps; the child carries NO task memory).
		h.recordAttachWitness(sessionID, h.transcriptTexts(sessionID))
	}
	return &scriptedSessionClient{h: h, sessionID: sessionID, ev: &scriptedEvents{}}, nil
}

func (h *RestartScriptedHarness) CreateSession(ctx context.Context, userID, workspaceID, sessionID string) (SessionClient, error) {
	if err := validateSessionID(sessionID); err != nil {
		return nil, err
	}
	// The session file is created on first write (pi creates the
	// session with the ID on first persist). Mark live.
	h.mu.Lock()
	h.live[sessionID] = true
	h.mu.Unlock()
	return &scriptedSessionClient{h: h, sessionID: sessionID, ev: &scriptedEvents{}}, nil
}

func (h *RestartScriptedHarness) Control(ctx context.Context, userID, workspaceID string) (SessionClient, error) {
	return &scriptedSessionClient{h: h, sessionID: "", ev: &scriptedEvents{}}, nil
}

func (h *RestartScriptedHarness) ListSessionFiles(ctx context.Context, userID, workspaceID string) ([]SessionFileMeta, error) {
	matches, err := filepath.Glob(filepath.Join(h.dir, "*.jsonl"))
	if err != nil {
		return nil, err
	}
	out := make([]SessionFileMeta, 0, len(matches))
	for _, p := range matches {
		st, err := os.Stat(p)
		if err != nil {
			continue
		}
		base := filepath.Base(p)
		out = append(out, SessionFileMeta{
			ID:         sessionIDFromName(base),
			Name:       base,
			ModifiedAt: st.ModTime(),
			SizeBytes:  st.Size(),
		})
	}
	return out, nil
}

func (h *RestartScriptedHarness) OpenSessionFile(ctx context.Context, userID, workspaceID, sessionID string) (io.ReadCloser, error) {
	path := h.sessionFilePath(sessionID)
	f, err := os.Open(path) //nolint:gosec // G304: the transport-resolved session file
	if err != nil {
		if os.IsNotExist(err) {
			return nil, fmt.Errorf("session %s: %w", sessionID, agent.ErrSessionNotFound)
		}
		return nil, err
	}
	return f, nil
}

func (h *RestartScriptedHarness) RemoveSessionFile(ctx context.Context, userID, workspaceID, sessionID string) error {
	h.mu.Lock()
	delete(h.live, sessionID)
	h.mu.Unlock()
	path := h.sessionFilePath(sessionID)
	if _, err := os.Stat(path); err != nil {
		return fmt.Errorf("session %s: %w", sessionID, agent.ErrSessionNotFound)
	}
	return os.Remove(path) //nolint:gosec // G304: the transport-resolved session file
}

func (h *RestartScriptedHarness) Release(ctx context.Context, userID, workspaceID, sessionID string) error {
	// Stop the child; KEEP the persisted .jsonl (#2265 M1).
	h.mu.Lock()
	delete(h.live, sessionID)
	h.mu.Unlock()
	return nil
}

// RestartResumeMarker is the restart audit marker the SUITE lands
// with its resume prompt (the suite owns the marker; the harness
// double keys continuation semantics on it — the same keying the
// real-LLM arm's LLM exercises implicitly through its context).
const RestartResumeMarker = "[restart-midwork: auto-resume]"
