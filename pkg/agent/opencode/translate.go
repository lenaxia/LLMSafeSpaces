// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

// Package opencode — translate.go
//
// Pure functions translating opencode's wire shapes (info+parts
// message objects, session records, SSE event envelopes) to and from
// the platform-owned pkg/session contract.
//
// These functions have NO I/O — they take bytes or structs and return
// session.* values. The adapter methods in adapter.go call them after
// HTTP round-trips; tests call them directly with fixture bytes.
//
// Discipline (design 0049 §4.1, §7):
//   - 5 part types forever. opencode-specific part types (step-start,
//     step-finish, patch) are dropped or translated, NEVER added as
//     new PartType constants.
//   - No opencode identifiers leak: ses_/msg_/per_/que_ prefixes are
//     preserved verbatim by the adapter (the contract does not
//     re-prefix) but the function doc strings do not bake them into
//     the contract's vocabulary.
//   - Diffs are unified-diff text. opencode's `patch` part carries
//     only file paths; FileChange parts are produced separately via
//     filediff.Producer from `git diff` on the PVC.

package opencode

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/lenaxia/llmsafespaces/pkg/session"
)

// ocMessage is the wire shape opencode returns for one entry in
// GET /session/:id/message (and the top-level shape for
// POST /session/:id/message). Info carries role + IDs; Parts is the
// ordered content list.
type ocMessage struct {
	Info  ocInfo      `json:"info"`
	Parts []ocPart    `json:"parts"`
	Model *ocModelRef `json:"model,omitempty"`
	Cost  *ocCost     `json:"cost,omitempty"`
	// ocTime is retained for session-level Time fields that use the
	// {startedAt, completedAt} shape. Message timestamps are parsed
	// from ocInfo.Time.Created (epoch millis).
	Time  *ocTime        `json:"time,omitempty"`
	Error *session.Error `json:"error,omitempty"`
}

type ocInfo struct {
	Role      string `json:"role"`
	ID        string `json:"id"`
	SessionID string `json:"sessionID,omitempty"`
	Title     string `json:"title,omitempty"`

	// Shell-message fields (role=="shell"):
	Command  string `json:"command,omitempty"`
	ExitCode *int   `json:"exitCode,omitempty"`

	// Type-discriminator for non-text/non-tool messages (agent_switch,
	// model_switch, compaction, system). Empty for user/assistant/shell.
	Type string `json:"type,omitempty"`

	// agent_switch:
	FromAgent string `json:"fromAgent,omitempty"`
	ToAgent   string `json:"toAgent,omitempty"`

	// model_switch:
	FromModel *ocModelRef `json:"fromModel,omitempty"`
	ToModel   *ocModelRef `json:"toModel,omitempty"`

	// opencode sends the timestamp at info.time.created as epoch
	// milliseconds. This is the authoritative creation timestamp used
	// by the frontend for message ordering.
	Time *ocInfoTime `json:"time,omitempty"`
}

// ocInfoTime is the time block nested inside info. opencode sends
// epoch milliseconds under "created" and optionally "completed".
type ocInfoTime struct {
	Created   int64  `json:"created"`
	Completed *int64 `json:"completed,omitempty"`
}

type ocModelRef struct {
	ID       string `json:"id"`
	Provider string `json:"provider,omitempty"`
}

// UnmarshalJSON handles both the legacy "provider" key (1.15.x) and the
// "providerID" key (1.18.10+). Without this, Go's decoder silently drops
// the provider for 1.18.10 sessions (#743 Finding 1).
func (m *ocModelRef) UnmarshalJSON(data []byte) error {
	var raw struct {
		ID         string `json:"id"`
		Provider   string `json:"provider,omitempty"`
		ProviderID string `json:"providerID,omitempty"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	m.ID = raw.ID
	if raw.Provider != "" {
		m.Provider = raw.Provider
	} else {
		m.Provider = raw.ProviderID
	}
	return nil
}

type ocCost struct {
	InputTokens      int64   `json:"input,omitempty"`
	OutputTokens     int64   `json:"output,omitempty"`
	ReasoningTokens  int64   `json:"reasoning,omitempty"`
	CacheReadTokens  int64   `json:"cacheRead,omitempty"`
	CacheWriteTokens int64   `json:"cacheWrite,omitempty"`
	TotalTokens      int64   `json:"total,omitempty"`
	CostUSD          float64 `json:"cost,omitempty"`
}

type ocTime struct {
	StartedAt   time.Time  `json:"startedAt"`
	CompletedAt *time.Time `json:"completedAt,omitempty"`
}

func (t *ocTime) UnmarshalJSON(data []byte) error {
	var legacy struct {
		StartedAt   time.Time  `json:"startedAt"`
		CompletedAt *time.Time `json:"completedAt,omitempty"`
	}
	if err := json.Unmarshal(data, &legacy); err == nil && !legacy.StartedAt.IsZero() {
		t.StartedAt = legacy.StartedAt
		t.CompletedAt = legacy.CompletedAt
		return nil
	}
	var modern struct {
		Created int64  `json:"created"`
		Updated *int64 `json:"updated,omitempty"`
	}
	if err := json.Unmarshal(data, &modern); err != nil {
		return fmt.Errorf("ocTime: expected {startedAt,completedAt} or {created,updated}: %w", err)
	}
	t.StartedAt = time.UnixMilli(modern.Created)
	if modern.Updated != nil {
		u := time.UnixMilli(*modern.Updated)
		t.CompletedAt = &u
	}
	return nil
}

// ocPart is one entry in opencode's parts array. Type discriminates.
// Unknown types (step-start, step-finish, patch, custom extensions)
// are passed through as-is and the translator decides what to keep.
//
// opencode changed the tool-part wire shape between 1.15.x and 1.18.10:
//   - 1.15.x (legacy nested): "tool": {"name": ..., "callID": ..., ...}
//   - 1.18.10 (flat string):  "tool": "bash" (bare name string) with
//     callID/state/input/output hoisted to the part level.
//
// UnmarshalJSON normalizes both shapes into the canonical ocTool so
// translateTool and the downstream session.ToolPart contract stay
// unchanged (issue #730).
type ocPart struct {
	Type string `json:"type"`

	// Common identifying fields:
	ID        string `json:"id,omitempty"`
	SessionID string `json:"sessionID,omitempty"`
	MessageID string `json:"messageID,omitempty"`

	// text / reasoning:
	Text      string `json:"text,omitempty"`
	Reasoning string `json:"reasoning,omitempty"`

	// tool (populated by UnmarshalJSON from either wire shape):
	Tool *ocTool `json:"tool,omitempty"`

	// file (metadata only — the data URL itself NEVER rides the
	// platform contract; #1307: image bytes in served history are both
	// a bloat and a wedge-class leak):
	MIME     string `json:"mime,omitempty"`
	Filename string `json:"filename,omitempty"`
	FileURL  string `json:"url,omitempty"`
	FileURI  string `json:"uri,omitempty"`

	// patch (file paths only — diff text comes from filediff):
	Files []string `json:"files,omitempty"`

	// Custom pass-through:
	Custom *session.CustomPart `json:"custom,omitempty"`
}

// UnmarshalJSON normalizes the two opencode tool-part wire shapes into
// the canonical ocPart.Tool. Non-tool parts decode identically to the
// default. For tool parts:
//
//   - Flat string (1.18.10+): {"type":"tool","tool":"bash","callID":"...",
//     "state":{"status":"...","input":{...},"output":"...","time":{...}}}
//     → Tool.Name = "bash", Tool.CallID = part-level callID,
//     Tool.Input/Output from state, Tool.State.{StartedAt,CompletedAt}
//     from state.time.{start,end} (epoch-millis).
//
//   - Legacy nested (≤1.15.x): {"type":"tool","tool":{"name":"bash",
//     "callID":"...","input":{...},"state":{"status":"...",
//     "startedAt":"...","completedAt":"..."}}}
//     → decoded directly into ocTool.
func (p *ocPart) UnmarshalJSON(data []byte) error {
	// Intermediate: same fields as ocPart but Tool is raw so we can
	// inspect its JSON kind before committing to a decode path. The
	// extra fields (CallID, State) are the flat-shape hoisted fields.
	var intermediate struct {
		Type      string              `json:"type"`
		ID        string              `json:"id,omitempty"`
		SessionID string              `json:"sessionID,omitempty"`
		MessageID string              `json:"messageID,omitempty"`
		Text      string              `json:"text,omitempty"`
		Reasoning string              `json:"reasoning,omitempty"`
		Tool      json.RawMessage     `json:"tool,omitempty"`
		MIME      string              `json:"mime,omitempty"`
		Filename  string              `json:"filename,omitempty"`
		FileURL   string              `json:"url,omitempty"`
		FileURI   string              `json:"uri,omitempty"`
		Files     []string            `json:"files,omitempty"`
		Custom    *session.CustomPart `json:"custom,omitempty"`
		CallID    string              `json:"callID,omitempty"`
		State     json.RawMessage     `json:"state,omitempty"`
	}
	if err := json.Unmarshal(data, &intermediate); err != nil {
		return err
	}

	p.Type = intermediate.Type
	p.ID = intermediate.ID
	p.SessionID = intermediate.SessionID
	p.MessageID = intermediate.MessageID
	p.Text = intermediate.Text
	p.Reasoning = intermediate.Reasoning
	p.MIME = intermediate.MIME
	p.Filename = intermediate.Filename
	p.FileURL = intermediate.FileURL
	p.FileURI = intermediate.FileURI
	p.Files = intermediate.Files
	p.Custom = intermediate.Custom

	if len(intermediate.Tool) == 0 {
		return nil
	}

	trimmed := bytes.TrimSpace(intermediate.Tool)
	if bytes.HasPrefix(trimmed, []byte("\"")) {
		// Flat string shape (opencode 1.18.10+): "tool":"<name>".
		var toolName string
		if err := json.Unmarshal(intermediate.Tool, &toolName); err != nil {
			return fmt.Errorf("decode flat tool name: %w", err)
		}
		tool := &ocTool{
			Name:   toolName,
			CallID: intermediate.CallID,
		}
		if len(intermediate.State) > 0 {
			var fs ocFlatToolState
			if err := json.Unmarshal(intermediate.State, &fs); err != nil {
				return fmt.Errorf("decode flat tool state: %w", err)
			}
			tool.Input = fs.Input
			tool.Output = fs.Output
			tool.State = &ocToolState{
				Status: fs.Status,
				Error:  fs.Error,
			}
			if fs.Time != nil {
				if fs.Time.Start > 0 {
					t := time.UnixMilli(fs.Time.Start)
					tool.State.StartedAt = &t
				}
				if fs.Time.End > 0 {
					t := time.UnixMilli(fs.Time.End)
					tool.State.CompletedAt = &t
				}
			}
		}
		p.Tool = tool
		return nil
	}

	// "tool": null → leave nil (don't produce &ocTool{}).
	if bytes.Equal(trimmed, []byte("null")) {
		return nil
	}

	// Legacy nested-object shape (opencode ≤1.15.x): "tool":{...}.
	var nested ocTool
	if err := json.Unmarshal(intermediate.Tool, &nested); err != nil {
		return fmt.Errorf("decode nested tool object: %w", err)
	}
	p.Tool = &nested
	return nil
}

type ocTool struct {
	CallID string          `json:"callID,omitempty"`
	Name   string          `json:"name,omitempty"`
	Input  json.RawMessage `json:"input,omitempty"`
	Output json.RawMessage `json:"output,omitempty"`
	State  *ocToolState    `json:"state,omitempty"`
}

type ocToolState struct {
	Status      string     `json:"status,omitempty"`
	Error       string     `json:"error,omitempty"`
	StartedAt   *time.Time `json:"startedAt,omitempty"`
	CompletedAt *time.Time `json:"completedAt,omitempty"`
}

// ocFlatToolState is the state object on a flat-shape (1.18.10+) tool
// part. Compared to the legacy ocToolState, input/output live INSIDE
// state (not on the tool object), and times are epoch-millis numbers
// under state.time.{start,end} (not ISO-8601 strings).
type ocFlatToolState struct {
	Status string          `json:"status,omitempty"`
	Error  string          `json:"error,omitempty"`
	Input  json.RawMessage `json:"input,omitempty"`
	Output json.RawMessage `json:"output,omitempty"`
	// Metadata and Title are captured for completeness (they appear on
	// the 1.18.10 wire shape) but are NOT propagated to the platform's
	// session.ToolPart — the contract has no field for them.
	Metadata json.RawMessage `json:"metadata,omitempty"`
	Title    string          `json:"title,omitempty"`
	Time     *ocFlatToolTime `json:"time,omitempty"`
}

// ocFlatToolTime carries the epoch-millis start/end of a flat-shape
// tool call (opencode 1.18.10+).
type ocFlatToolTime struct {
	Start int64 `json:"start,omitempty"`
	End   int64 `json:"end,omitempty"`
}

// translateMessage converts one opencode wire message to a platform
// session.Message. File paths from `patch` parts are collected and
// returned so the caller can run filediff.Producer against them to
// produce FileChange parts (the function itself does no I/O).
//
// opencode-specific parts dropped:
//   - step-start, step-finish: turn-boundary markers, no content
//   - patch: file paths only; translated to FileChange parts by the
//     caller via filediff (the paths come back in changedFiles)
//
// opencode-specific parts kept:
//   - text → PartText
//   - reasoning → PartReasoning
//   - tool → PartTool (with full state)
//   - custom → PartCustom (pressure-relief valve, preserved verbatim)
//
// changedFiles is nil/empty when the message had no patch part or the
// patch listed no files. Duplicate paths are de-duplicated to keep
// filediff's input clean.
// translatePart translates one wire part into a contract Part.
// Returns (zero Part, changedFiles) for parts with no contract rendering
// (step boundaries yield nothing; patch yields its file list for the
// filediff producer). Shared by history translation and the US-65.8
// client-event bridge.
func translatePart(p ocPart) (session.Part, []string) {
	switch p.Type {
	case "text":
		return session.Part{Type: session.PartText, ID: p.ID, Text: p.Text}, nil
	case "reasoning":
		r := p.Reasoning
		if r == "" {
			r = p.Text
		}
		return session.Part{Type: session.PartReasoning, ID: p.ID, Reasoning: r}, nil
	case "tool":
		tp := translateTool(p.Tool)
		if tp == nil {
			// "tool": null or a tool part with no tool object — skip
			// rather than emitting an empty PartTool.
			return session.Part{}, nil
		}
		return session.Part{Type: session.PartTool, ID: p.ID, Tool: tp}, nil
	case "custom":
		if p.Custom != nil && p.Custom.Kind != "" {
			return session.Part{Type: session.PartCustom, ID: p.ID, Custom: p.Custom}, nil
		}
		return session.Part{}, nil
	case "patch":
		return session.Part{}, p.Files
	case "step-start", "step-finish":
		// dropped — turn boundaries carry no renderable content
		return session.Part{}, nil
	case "file":
		// File parts (the read tool's image carrier, #1307) become
		// Custom parts carrying metadata ONLY — mime and filename for
		// an honest render; the data URL never crosses the seam. The
		// incident's minimal shape carries only a uri (no mime), so the
		// image mime is derived from the data URL when absent. The
		// repair pass (vision_gate.go) may later add an explicit
		// omission notice when the session's model is text-only.
		if m := deriveImageMIME(p.MIME, p.FileURL); m != "" {
			p.MIME = m
		} else if m := deriveImageMIME("", p.FileURI); m != "" {
			p.MIME = m
		}
		return session.Part{
			Type: session.PartCustom,
			ID:   p.ID,
			Custom: &session.CustomPart{
				Kind: "file",
				Data: filePartData(p.MIME, p.Filename, false, ""),
			},
		}, nil
	default:
		// Unknown part type — preserve as Custom with the kind set to
		// the opencode type string so future extensions surface in the
		// UI rather than silently disappearing (design 0049 §4.3: the
		// Custom part is the pressure-relief valve).
		if p.Type == "" {
			return session.Part{}, nil
		}
		data, _ := json.Marshal(map[string]any{
			"type":      p.Type,
			"text":      p.Text,
			"reasoning": p.Reasoning,
		})
		return session.Part{
			Type:   session.PartCustom,
			ID:     p.ID,
			Custom: &session.CustomPart{Kind: p.Type, Data: data},
		}, nil
	}
}

func translateMessage(m ocMessage) (session.Message, []string) {
	sm := session.Message{
		ID:        m.Info.ID,
		SessionID: m.Info.SessionID,
	}

	switch m.Info.Role {
	case "user":
		sm.Type = session.MessageUser
	case "assistant":
		sm.Type = session.MessageAssistant
	case "shell":
		sm.Type = session.MessageShell
		sm.Command = m.Info.Command
		sm.ExitCode = m.Info.ExitCode
	default:
		// info.type is the discriminator for non-standard messages.
		switch m.Info.Type {
		case "agent_switch":
			sm.Type = session.MessageAgentSwitch
			sm.FromAgent = m.Info.FromAgent
			sm.ToAgent = m.Info.ToAgent
		case "model_switch":
			sm.Type = session.MessageModelSwitch
			if m.Info.FromModel != nil {
				sm.FromModel = &session.ModelRef{ID: m.Info.FromModel.ID, Provider: m.Info.FromModel.Provider}
			}
			if m.Info.ToModel != nil {
				sm.ToModel = &session.ModelRef{ID: m.Info.ToModel.ID, Provider: m.Info.ToModel.Provider}
			}
		case "compaction":
			sm.Type = session.MessageCompaction
		case "system":
			sm.Type = session.MessageSystem
		default:
			// Unknown role+type — preserve as system so the timeline
			// is coherent. Adapter logs at translate-time so unknown
			// shapes are visible without failing the request.
			sm.Type = session.MessageSystem
		}
	}

	if m.Model != nil {
		sm.Model = &session.ModelRef{ID: m.Model.ID, Provider: m.Model.Provider}
	}
	if m.Cost != nil {
		sm.Cost = translateCost(*m.Cost)
	}
	if m.Info.Time != nil && m.Info.Time.Created > 0 {
		t := time.UnixMilli(m.Info.Time.Created).UTC()
		sm.CreatedAt = &t
	}
	if m.Error != nil {
		sm.Error = m.Error
	}

	// Translate parts. step-start/step-finish are skipped (turn
	// boundary markers carry no renderable content). patch parts
	// contribute their file list to changedFiles; the caller turns
	// those into FileChange parts via filediff.
	parts := make([]session.Part, 0, len(m.Parts))
	seen := map[string]struct{}{}
	var changedFiles []string
	for _, p := range m.Parts {
		sp, files := translatePart(p)
		for _, f := range files {
			if f == "" {
				continue
			}
			if _, dup := seen[f]; dup {
				continue
			}
			seen[f] = struct{}{}
			changedFiles = append(changedFiles, f)
		}
		if sp.Type != "" {
			parts = append(parts, sp)
		}
	}
	sm.Parts = parts

	// Turn-failure contract (2026-12-13 provider-exhaustion incident):
	// a zero-part assistant message is a FAILED turn, never a clean
	// completed-empty one — the message-level error rides verbatim when
	// opencode recorded one, else the classifier's canonical reason.
	if sm.Type == session.MessageAssistant {
		sm = session.AttachTurnFailure(sm, errorText(sm.Error))
	}

	return sm, changedFiles
}

// translateTool converts one native tool part to a contract ToolPart
// THROUGH the ACP vocabulary (design 0063 Stage A: the tool event class
// is the vocabulary's live consumer on both the history and SSE paths —
// native -> AcpToolCall -> ToolPart, byte-identical output, spec-shaped
// internals). The status machine is the mapper's
// (AcpToolStatusFromNative + ToContractStatus), no longer inline
// switches here. Nil opencode tool yields nil platform tool — the
// caller skips the part entirely in that case.
func translateTool(t *ocTool) *session.ToolPart {
	if t == nil {
		return nil
	}
	acp := AcpToolCallFromNative(t)
	part, ok := (AcpUpdate{Kind: AcpUpdateToolCall, ToolCall: acp}).ToPart()
	if !ok || part.Tool == nil {
		return nil
	}
	return part.Tool
}

// translateToolStatus maps opencode's tool-status strings to the
// platform ToolStatus enum via the ACP state machine (Stage A seam).
func translateToolStatus(s string) session.ToolStatus {
	return AcpToolStatusFromNative(s).ToContractStatus()
}

// translateCost converts an opencode cost record to a session.Cost.
// All fields are display-only (design 0049 §4.1 rule 5); billing is
// cgroup-based and never reads from these.
func translateCost(c ocCost) *session.Cost {
	return &session.Cost{
		InputTokens:      c.InputTokens,
		OutputTokens:     c.OutputTokens,
		ReasoningTokens:  c.ReasoningTokens,
		CacheReadTokens:  c.CacheReadTokens,
		CacheWriteTokens: c.CacheWriteTokens,
		TotalTokens:      c.TotalTokens,
		CostUSD:          c.CostUSD,
	}
}

// ocSession is the wire shape opencode returns for GET /session and
// GET /session/:id. Fields not consumed by the platform are ignored.
//
// Version drift (1.15.12 → 1.18.10):
//   - Summary: 1.15.12 string; 1.18.10 {additions,deletions,files} object.
//   - Cost: 1.15.12 structured object; 1.18.10 bare number.
//   - Tokens: 1.18.10 adds top-level structured tokens object.
//   - Time: 1.15.12 startedAt/completedAt; 1.18.10 created/updated (handled in ocTime.UnmarshalJSON).
type ocSession struct {
	ID        string          `json:"id"`
	Title     string          `json:"title,omitempty"`
	Agent     string          `json:"agent,omitempty"`
	Model     *ocModelRef     `json:"model,omitempty"`
	Time      *ocTime         `json:"time,omitempty"`
	Cost      json.RawMessage `json:"cost,omitempty"`
	Tokens    *ocTokens       `json:"tokens,omitempty"`
	Status    json.RawMessage `json:"status,omitempty"`
	IsSubtask bool            `json:"isSubtask,omitempty"`
	Summary   json.RawMessage `json:"summary,omitempty"`
	ParentID  string          `json:"parentID,omitempty"`
	Archived  bool            `json:"archived,omitempty"`
}

type ocTokens struct {
	Input     int64 `json:"input"`
	Output    int64 `json:"output"`
	Reasoning int64 `json:"reasoning"`
	Cache     struct {
		Read  int64 `json:"read"`
		Write int64 `json:"write"`
	} `json:"cache"`
}

type ocStatus struct {
	Type string `json:"type"`
}

// translateSession converts one opencode session record to the
// platform session.Session shape.
func translateSession(s ocSession, workspaceID string) session.Session {
	summaryStr := ""
	if len(s.Summary) > 0 {
		var strVal string
		if json.Unmarshal(s.Summary, &strVal) == nil {
			summaryStr = strVal
		} else {
			summaryStr = string(s.Summary)
		}
	}

	out := session.Session{
		ID:          s.ID,
		WorkspaceID: workspaceID,
		ParentID:    s.ParentID,
		Title:       s.Title,
		AgentID:     s.Agent,
		Status:      translateSessionStatus(s.Status),
		Summary:     summaryStr,
		Archived:    s.Archived,
	}
	if s.Model != nil {
		out.Model = &session.ModelRef{ID: s.Model.ID, Provider: s.Model.Provider}
	}
	if s.Time != nil {
		out.Time = &session.TimeRange{
			StartedAt:   s.Time.StartedAt,
			CompletedAt: s.Time.CompletedAt,
		}
	}
	out.Cost = translateSessionCost(s.Cost, s.Tokens)
	return out
}

func translateSessionCost(rawCost json.RawMessage, tokens *ocTokens) *session.Cost {
	var c session.Cost
	haveData := false

	if tokens != nil {
		c.InputTokens = tokens.Input
		c.OutputTokens = tokens.Output
		c.ReasoningTokens = tokens.Reasoning
		c.CacheReadTokens = tokens.Cache.Read
		c.CacheWriteTokens = tokens.Cache.Write
		c.TotalTokens = tokens.Input + tokens.Output + tokens.Reasoning +
			tokens.Cache.Read + tokens.Cache.Write
		haveData = true
	}

	if len(rawCost) > 0 {
		var legacy ocCost
		if json.Unmarshal(rawCost, &legacy) == nil && legacy != (ocCost{}) {
			if legacy.InputTokens != 0 && c.InputTokens == 0 {
				c.InputTokens = legacy.InputTokens
				haveData = true
			}
			if legacy.TotalTokens != 0 && c.TotalTokens == 0 {
				c.TotalTokens = legacy.TotalTokens
				haveData = true
			}
			c.CostUSD = legacy.CostUSD
			if legacy.CostUSD != 0 {
				haveData = true
			}
		}
	}

	if !haveData {
		return nil
	}
	return &c
}

// translateStatus maps opencode session-status types to the platform
// Status enum. "retry" maps to Busy (the platform treats retries as
// busy until they succeed or fail).
func translateStatus(s string) session.Status {
	switch s {
	case "idle":
		return session.StatusIdle
	case "busy":
		return session.StatusBusy
	case "retry":
		return session.StatusBusy
	case "error":
		return session.StatusError
	case "compacting":
		return session.StatusCompacting
	case "archived":
		return session.StatusArchived
	default:
		return session.StatusUnknown
	}
}

// translateSessionStatus extracts the status string from a raw JSON
// status field, handling three shapes: object ({"type":"idle"}, 1.15.x),
// bare string ("idle", possible future), and absent/empty (#743 F3).
func translateSessionStatus(raw json.RawMessage) session.Status {
	if len(raw) == 0 {
		return session.StatusUnknown
	}
	var obj ocStatus
	if json.Unmarshal(raw, &obj) == nil && obj.Type != "" {
		return translateStatus(obj.Type)
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return translateStatus(s)
	}
	return session.StatusUnknown
}

// ParseHistoryWire is the testable boundary: bytes in, contract out.
// Used by Adapter.GetHistory after the HTTP round-trip. Returns the
// translated messages AND a parallel slice of changed-file path lists
// (one entry per message; nil for messages with no patch part). The
// caller uses the changed-files to produce FileChange parts via
// filediff.Producer.
//
// Exported for the package's own test consumers (translate_test.go,
// adapter_test.go).
//
// Resilience (issues #730, #737): delegates to ParseHistoryStream which
// uses a streaming json.Decoder — no body-size cap, no buffering of the
// full array. Each message is decoded independently; a message that
// fails to decode (e.g. a future opencode wire-shape change in one part)
// is downgraded to a session.MessageSystem notice rather than failing
// the entire history. If the body is truncated mid-stream, the messages
// decoded so far are returned with no error (graceful partial result).
//
// The returned `downgraded` count is the number of messages that were
// degraded to system notices. Callers (Adapter.GetHistory) log it so
// operators have a signal when wire-shape drift is happening (Rule 3:
// no swallowed errors).
func ParseHistoryWire(body []byte, workspaceID string) (msgs []session.Message, changedFilesPerMsg [][]string, downgraded int, err error) {
	return ParseHistoryStream(bytes.NewReader(body), workspaceID)
}

// ParseHistoryStream decodes + translates an opencode history array from
// an io.Reader using a streaming json.Decoder. It does NOT buffer the
// whole body — peak memory is O(largest single message), not O(total
// history size). This removes the silent-truncation failure mode that
// affected sessions larger than the previous fixed readBody cap (issue #737).
//
// Resilience is identical to ParseHistoryWire (issue #730): a message
// that fails to decode is downgraded to a session.MessageSystem notice
// and counted in `downgraded`; the rest translate normally.
func ParseHistoryStream(r io.Reader, workspaceID string) (msgs []session.Message, changedFilesPerMsg [][]string, downgraded int, err error) {
	dec := json.NewDecoder(r)

	// Read opening bracket.
	tok, err := dec.Token()
	if err != nil {
		return nil, nil, 0, fmt.Errorf("opencode history: read opening token: %w", err)
	}
	delim, ok := tok.(json.Delim)
	if !ok || delim != '[' {
		return nil, nil, 0, fmt.Errorf("opencode history: expected '[' got %v", tok)
	}

	// Stream-decode each message independently.
	for dec.More() {
		var m ocMessage
		if dErr := dec.Decode(&m); dErr != nil {
			downgraded++
			msgs = append(msgs, session.SystemMessage(
				fmt.Sprintf("decode-failed-msg-%d", len(msgs)),
				"This message could not be decoded (the agent history shape may have changed). "+
					"Other messages in this conversation are unaffected.",
				nil,
			))
			changedFilesPerMsg = append(changedFilesPerMsg, nil)
			continue
		}
		sm, files := translateMessage(m)
		msgs = append(msgs, sm)
		changedFilesPerMsg = append(changedFilesPerMsg, files)
	}

	// Read closing bracket. If the body was truncated mid-stream,
	// dec.Token() returns an error (io.EOF or unexpected EOF). We
	// return what was decoded so far regardless — the frontend gets
	// partial history instead of a 502.
	_, _ = dec.Token()
	return msgs, changedFilesPerMsg, downgraded, nil
}

// ParseSessionListWire is the testable boundary for GET /session.
//
// opencode 1.18.10 returns a bare array; some earlier versions wrap
// in {data: [...]}. We try the wrapped format first (parse succeeds →
// use it, including when Data is empty); fall back to the bare array
// only when the wrapped parse fails (body was not an object).
func ParseSessionListWire(body []byte, workspaceID string) ([]session.Session, error) {
	var wrapped struct {
		Data []ocSession `json:"data"`
	}
	// Wrapped-format parse succeeded → use it. len(Data)==0 is a
	// valid wrapped response (zero sessions), distinct from "the body
	// was not wrapped". The previous logic conflated these two and
	// returned an error on {"data": []} (PR #714 review C2).
	if err := json.Unmarshal(body, &wrapped); err == nil {
		out := make([]session.Session, 0, len(wrapped.Data))
		for _, s := range wrapped.Data {
			out = append(out, translateSession(s, workspaceID))
		}
		return out, nil
	}
	// Wrapped parse failed → try bare array.
	var bare []ocSession
	if err := json.Unmarshal(body, &bare); err != nil {
		return nil, fmt.Errorf("opencode session list: parse: %w", err)
	}
	out := make([]session.Session, 0, len(bare))
	for _, s := range bare {
		out = append(out, translateSession(s, workspaceID))
	}
	return out, nil
}

// ParseSessionWire is the testable boundary for GET /session/:id.
func ParseSessionWire(body []byte, workspaceID string) (*session.Session, error) {
	// Try wrapped {data: {...}} first then bare object.
	var wrapped struct {
		Data ocSession `json:"data"`
	}
	if err := json.Unmarshal(body, &wrapped); err == nil && wrapped.Data.ID != "" {
		s := translateSession(wrapped.Data, workspaceID)
		return &s, nil
	}
	var bare ocSession
	if err := json.Unmarshal(body, &bare); err != nil {
		return nil, fmt.Errorf("opencode session: parse: %w", err)
	}
	s := translateSession(bare, workspaceID)
	return &s, nil
}

// ParseMessageWire is the single-message boundary for the synchronous
// send response (POST /session/:id/message): bytes in, contract message +
// changed-file list out. Exported so the agentd actor seam (#1372) and the
// adapter path share ONE translation — the REST response is identical
// bytes in both regimes.
func ParseMessageWire(body []byte) (session.Message, []string, error) {
	var m ocMessage
	if err := decodeStrict(bytes.NewReader(body), &m); err != nil {
		return session.Message{}, nil, fmt.Errorf("opencode message: parse: %w", err)
	}
	msg, files := translateMessage(m)
	return msg, files, nil
}

// translateV2Message converts one V2-store message (design 0052) into
// the contract Message. Reuses translatePart's semantics per content
// item; unknown content types ride the Custom pressure-relief valve
// exactly like unknown V1 part types.
// errorText extracts the verbatim provider error message from an
// already-decoded message error (nil-safe; empty when absent).
func errorText(e *session.Error) string {
	if e == nil {
		return ""
	}
	return e.Message
}

func translateV2Message(m V2Message) session.Message {
	sm := session.Message{ID: m.ID}
	switch m.Type {
	case "user":
		sm.Type = session.MessageUser
		if m.Text != "" {
			sm.Parts = []session.Part{{Type: session.PartText, Text: m.Text}}
		}
	case "assistant":
		sm.Type = session.MessageAssistant
	case "compaction":
		// The 2.x compaction record (live-probed 2026-12-18 on 2.4.5:
		// the walk carries {"type":"compaction","status":"completed",
		// "summary":"## Objective..."}) — the V1 translate's own
		// info.type="compaction" row's twin. The summary IS the
		// record's text: the B5 suite's completion.record arm reads
		// the record's summary through the contract walk, and a
		// compaction rendered as MessageSystem is the IC-5 invisible-
		// record shape the suite exists to catch.
		sm.Type = session.MessageCompaction
		if m.Summary != "" {
			sm.Parts = []session.Part{{Type: session.PartText, Text: m.Summary}}
		}
	default:
		sm.Type = session.MessageSystem
	}
	if m.Time.Created > 0 {
		t := time.UnixMilli(m.Time.Created).UTC()
		sm.CreatedAt = &t
	}
	if m.Model != nil {
		sm.Model = &session.ModelRef{ID: m.Model.ID, Provider: m.Model.ProviderID}
	}
	if m.Tokens != nil || m.Cost != 0 {
		c := &session.Cost{CostUSD: m.Cost}
		if m.Tokens != nil {
			c.InputTokens = m.Tokens.Input
			c.OutputTokens = m.Tokens.Output
			c.ReasoningTokens = m.Tokens.Reason
			c.CacheReadTokens = m.Tokens.Cache.Read
			c.CacheWriteTokens = m.Tokens.Cache.Write
			c.TotalTokens = c.InputTokens + c.OutputTokens + c.ReasoningTokens + c.CacheReadTokens + c.CacheWriteTokens
		}
		sm.Cost = c
	}
	for _, cp := range m.Content {
		switch cp.Type {
		case "text":
			sm.Parts = append(sm.Parts, session.Part{Type: session.PartText, ID: cp.ID, Text: cp.Text})
		case "tool":
			if tp := translateV2Tool(cp); tp != nil {
				sm.Parts = append(sm.Parts, session.Part{Type: session.PartTool, ID: cp.ID, Tool: tp})
			}
		case "file":
			// The V2 store's file content part — same metadata-only
			// rule as the V1 shape (#1307): the raw part previously
			// rode Custom.Data verbatim, leaking the full base64 data
			// URL into every served history page.
			var fp struct {
				MIME     string `json:"mime"`
				Filename string `json:"filename"`
				URL      string `json:"url"`
				URI      string `json:"uri"`
			}
			_ = json.Unmarshal(cp.Raw, &fp)
			if m := deriveImageMIME(fp.MIME, fp.URL); m != "" {
				fp.MIME = m
			} else if m := deriveImageMIME("", fp.URI); m != "" {
				fp.MIME = m
			}
			sm.Parts = append(sm.Parts, session.Part{
				Type:   session.PartCustom,
				ID:     cp.ID,
				Custom: &session.CustomPart{Kind: "file", Data: filePartData(fp.MIME, fp.Filename, false, "")},
			})
		case "step-start", "step-finish":
			// dropped — turn boundaries carry no renderable content
			// (mirrors translatePart's treatment of the V1 shapes)
		default:
			if cp.Type != "" {
				sm.Parts = append(sm.Parts, session.Part{
					Type:   session.PartCustom,
					ID:     cp.ID,
					Custom: &session.CustomPart{Kind: cp.Type, Data: cp.Raw},
				})
			}
		}
	}
	// Turn-failure contract (2026-12-13 provider-exhaustion incident):
	// a zero-part assistant message is a FAILED turn, never a clean
	// completed-empty one — a "failed" idle outcome or a recorded error
	// rides verbatim, else the classifier's canonical reason.
	if sm.Type == session.MessageAssistant {
		// The message's own failure record rides first (2026-12-27
		// rational-abbey-wiggles incident): an aborted step is an abort
		// — ErrCodeAborted, which neither repair below overwrites — and
		// a provider failure carries its verbatim reason. Before this,
		// the dropped record left an aborted zero-part step to the
		// zero-part repair, which labeled the abort "generation produced
		// no content (empty assistant turn)".
		if e := translateV2MessageError(m.Error); e != nil {
			sm.Error = e
		}
		// The partial-stream death contract (design review refinement 2):
		// finish="error" ON a message that carried content — the stream
		// broke mid-turn and the failure marker rides the message. The
		// transcript keeps the partial content AND gains the structured
		// failure marker (the canonical partial reason when the message
		// carried no error record of its own — a recorded one was
		// attached above and is never overwritten).
		if m.Finish == "error" {
			sm = session.AttachPartialTurnFailure(sm, "")
		}
		sm = session.AttachTurnFailure(sm, errorText(sm.Error))
	}
	return sm
}

// translateV2MessageError maps a V2 message failure record onto the
// contract error: type "aborted" is the abort marker, any other type a
// provider failure with the harness's message verbatim (the type stands
// in when the message is blank). Nil when the record is absent or empty.
func translateV2MessageError(e *V2MessageError) *session.Error {
	if e == nil || (strings.TrimSpace(e.Type) == "" && strings.TrimSpace(e.Message) == "") {
		return nil
	}
	if e.Type == V2ErrorTypeAborted {
		msg := e.Message
		if strings.TrimSpace(msg) == "" {
			msg = "turn aborted"
		}
		return &session.Error{Code: session.ErrCodeAborted, Message: msg}
	}
	msg := e.Message
	if strings.TrimSpace(msg) == "" {
		msg = e.Type
	}
	// #2585: a provider deadline the platform rendered expired — the
	// provider went silent, it did not refuse. The harness's own words
	// ride verbatim (they name WHICH bound: headers, data, or the whole
	// response).
	if isV2ProviderDeadline(e) {
		return &session.Error{Code: session.ErrCodeProviderTimeout, Message: msg}
	}
	return &session.Error{Code: session.ProviderFailureCode(e.Type, msg), Message: msg}
}

// translateV2History walks one V2 store message list (newest-first,
// the wire's own order) into the chronological contract transcript,
// applying the per-message translation PLUS the turn-end outcome fold:
// the partial-stream death contract (2026-12-13) — the idle item's
// "failed" verdict is the turn's failure record; when the turn's last
// assistant message carries parts but no error, the transcript keeps
// the partial content AND gains the structured failure marker. A
// zero-part turn is already marked by the zero-part repair (the fold
// never lies content onto an empty turn); "interrupted" is the user-
// interrupt analog — never marked (the abort rule).
func translateV2History(rawMsgs []V2Message) []session.Message {
	msgs := make([]session.Message, 0, len(rawMsgs))
	lastAssistant := -1
	for i := len(rawMsgs) - 1; i >= 0; i-- {
		raw := rawMsgs[i]
		msgs = append(msgs, translateV2Message(raw))
		switch raw.Type {
		case "assistant":
			lastAssistant = len(msgs) - 1
		case "idle":
			if lastAssistant >= 0 {
				msgs[lastAssistant] = applyV2IdleOutcome(msgs[lastAssistant], raw.Outcome, raw.Error)
			}
			lastAssistant = -1
		}
	}
	return msgs
}

// applyV2IdleOutcome folds the turn-end outcome record onto the
// terminal assistant message (the send seam's partial-stream death
// repair): outcome "failed" with parts and no attached error marks the
// turn failed-with-reason while preserving the partial content;
// "interrupted" is the user-interrupt analog — never marked.
func applyV2IdleOutcome(msg session.Message, outcome string, idleErr *V2MessageError) session.Message {
	if outcome != "failed" {
		return msg
	}
	verbatim := ""
	var idleCode string
	if e := translateV2MessageError(idleErr); e != nil && e.Code != session.ErrCodeAborted {
		verbatim = e.Message
		idleCode = e.Code
	}
	// The idle record's own reason (design 0081 §3B, a field the fold
	// used to drop): a zero-part turn the repair could only label
	// empty_completion gains the provider's verbatim reason — the turn
	// FAILED with a reason, the provider did not return nothing.
	if verbatim != "" && msg.Error != nil && msg.Error.Code == session.ErrCodeEmptyCompletion && len(msg.Parts) == 0 {
		code := session.ProviderFailureCode("", verbatim)
		if idleCode == session.ErrCodeProviderTimeout {
			code = idleCode // #2585: a deadline expiry, not a refusal
		}
		msg.Error = &session.Error{Code: code, Message: verbatim}
		return msg
	}
	out := session.AttachPartialTurnFailure(msg, verbatim)
	if idleCode == session.ErrCodeProviderTimeout && msg.Error == nil && out.Error != nil {
		// The turn-end record names a deadline expiry: the partial
		// content stays, the marker says timeout (#2585).
		out.Error.Code = session.ErrCodeProviderTimeout
	}
	return out
}

// translateV2Tool maps a V2 content tool part onto the contract
// ToolPart. Output prefers the joined content texts (what the V1 flat
// shape carried as state.output); the structured payload (exit codes
// and the like) is preserved as a secondary JSON object so the UI keeps
// the signal without a contract change.
func translateV2Tool(cp V2ContentPart) *session.ToolPart {
	tp := &session.ToolPart{
		CallID: cp.ID,
		Name:   cp.Name,
		State:  session.ToolState{Status: session.ToolStatusPending},
	}
	if cp.State != nil {
		// #2030a hygiene: served tool args carry no identity stamps
		// (byte-stable passthrough when clean); storage keeps them.
		tp.Input = stripIdentityStampsJSON(cp.State.Input)
		if len(cp.State.Content) > 0 {
			texts := make([]string, 0, len(cp.State.Content))
			for _, c := range cp.State.Content {
				if t := strings.TrimRight(c.Text, "\n"); t != "" {
					texts = append(texts, t)
				}
			}
			if len(texts) > 0 {
				if raw, err := json.Marshal(strings.Join(texts, "\n")); err == nil {
					tp.Output = raw
				}
			}
		} else if len(cp.State.Structured) > 0 {
			// Image bytes never cross the seam: embedded image dicts
			// (the #1307 structured copy) reduce to metadata markers.
			// (V1 asymmetry, documented: the V1 flat tool shape carries
			// tool output as a plain string with no evidenced
			// image-dict embedding — only V2's structured copy rides
			// dicts, per the #1307 runbook's dual-write.)
			tp.Output = stripEmbeddedImageData(cp.State.Structured)
		}
		tp.State.Status = translateToolStatus(cp.State.Status)
		if e := cp.State.Error; e != nil {
			if msg := strings.TrimSpace(e.Message); msg != "" {
				tp.State.Error = e.Message
			} else {
				tp.State.Error = e.Type
			}
		}
	}
	// Time anchor: the pinned V2 wires (1.18.15, 2.4.5) place the tool
	// part's times at the PART level; a state-level time (never yet
	// observed) wins when present. Pre-#730-class fix only the
	// state-level shape was read, so every real V2-store tool part
	// served times-less — the live elapsed badge lost its anchor.
	timeAnchor := cp.Time
	if cp.State != nil && cp.State.Time != nil {
		timeAnchor = cp.State.Time
	}
	if timeAnchor != nil {
		if timeAnchor.Ran > 0 {
			t := time.UnixMilli(timeAnchor.Ran).UTC()
			tp.State.StartedAt = &t
		}
		if timeAnchor.Completed > 0 {
			t := time.UnixMilli(timeAnchor.Completed).UTC()
			tp.State.CompletedAt = &t
		}
	}
	if tp.Name == "" && tp.CallID == "" {
		return nil
	}
	return tp
}
