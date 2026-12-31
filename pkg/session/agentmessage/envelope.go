// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package agentmessage

// The v2 envelope (tsk-outland-yoke-covers): EVERY user-role message the
// platform posts into a session — a human's send included — carries a
// structured origin, so "who sent this Continue?" is answered by the
// message itself, never by log forensics.
//
// Sentinel format v2 — a single line at the START of the message text,
// followed by one newline and the message:
//
//	<!-- lsp:agent-message-v2 {"origin":"board_wake","component":"api.board_wake_worker","eventId":"…","queuedAt":"2026-12-31T02:10:01.071Z"} -->
//
// v2 extends v1 (same line grammar, same JSON-escaped single line,
// same leading-only rule): the mandatory key is "origin" (a value from
// the Origins registry below) instead of "fromSession". The other known
// keys are optional strings: component (the code site that wrote the
// message), eventId (the board event / outbox / nudge id that caused
// it), queuedAt (RFC 3339 UTC, when the writer queued it — the UI shows
// "queued X, ran Y" off it), client (the user's device / user agent),
// outboxId (the user send's outbox entry), and the v1 keys fromSession,
// workspace and mode. Writer-specific keys (a board wake's entity, a
// lease nudge's nudgeId, …) ride after the known keys; parsers ignore
// keys they do not know (additive-only, exactly as v1).
//
// The envelope is provenance metadata, NOT authentication (the v1
// posture): the platform writes it, and Stamp strips any leading
// envelope the text already carried, so a pasted or forged sentinel
// never survives a stamp. Pass-through hops (the outbox worker, agentd's
// delivery ledger, pi's abort re-queue) forward the text verbatim — the
// ORIGINAL origin and queuedAt survive every hop by construction.

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"
)

const sentinelPrefixV2 = "<!-- lsp:agent-message-v2 "

var sentinelLinePatternV2 = regexp.MustCompile(
	`^<!-- lsp:agent-message-v2 (\{.*\}) -->$`)

// Origin values: the registry of every writer class. Stamp refuses a
// value outside it, so a typo is a test failure, never a silent new
// class the UI cannot label.
const (
	// OriginUser is a human's send through the API (client + outboxId).
	OriginUser = "user"
	// OriginAgentMessage is an agent's send_message to another session.
	OriginAgentMessage = "agent_message"
	// OriginSessionCreate is the first prompt of a create_session call.
	OriginSessionCreate = "session_create"
	// OriginModelCall is call_with_model's one-shot carrier prompt.
	OriginModelCall = "model_call"
	// OriginSessionNotify is a subscribe_session idle/error notification.
	OriginSessionNotify = "session_notify"
	// OriginAutoResume is the turn-loss auto-resume (opencode, pi, boot replay).
	OriginAutoResume = "auto_resume"
	// OriginAskAnswer carries a recovered ask's answer back to the harness.
	OriginAskAnswer = "ask_answer"
	// OriginResumeNudge is a post-restart resume nudge.
	OriginResumeNudge = "resume_nudge"
	// OriginBoardWake is a board subscription wake (story/epic/project event).
	OriginBoardWake = "board_wake"
	// OriginBoardNudge is a lease nudge, quiet wake, or user-wait re-wake.
	OriginBoardNudge = "board_nudge"
	// OriginBoardCharter is the board spawner's worker charter prompt.
	OriginBoardCharter = "board_charter"
	// OriginBoardRedispatch is a reviewer bounce's re-dispatch turn to
	// the original implementer.
	OriginBoardRedispatch = "board_redispatch"
	// OriginPauseDirective is a HALT / RESUME / DEPOSED board directive.
	OriginPauseDirective = "pause_directive"
	// OriginTrigger is a trigger / gate-script send.
	OriginTrigger = "trigger"
	// OriginRelay is a message relayed from outside the workspace.
	OriginRelay = "relay"
	// OriginWorkflow is a workflow engine step prompt.
	OriginWorkflow = "workflow"
)

// Origins is the closed registry (sorted) Stamp validates against.
var Origins = []string{
	OriginAgentMessage, OriginAskAnswer, OriginAutoResume, OriginBoardCharter,
	OriginBoardNudge, OriginBoardRedispatch, OriginBoardWake, OriginModelCall, OriginPauseDirective,
	OriginRelay, OriginResumeNudge, OriginSessionCreate, OriginSessionNotify,
	OriginTrigger, OriginUser, OriginWorkflow,
}

// KnownOrigin reports whether o is in the registry.
func KnownOrigin(o string) bool {
	i := sort.SearchStrings(Origins, o)
	return i < len(Origins) && Origins[i] == o
}

// Envelope is the v2 provenance payload. Origin and Component are
// mandatory at Stamp; QueuedAt defaults to the stamp time.
type Envelope struct {
	Origin      string
	Component   string
	EventID     string
	QueuedAt    time.Time
	Client      string
	OutboxID    string
	FromSession string
	Workspace   string
	Mode        string
	// Extra carries writer-specific keys (a struct or map that marshals
	// to a JSON object). It renders after the known keys and may not
	// repeat one of them.
	Extra any
}

// Errors.
var (
	ErrNoOrigin      = errors.New("agentmessage: origin is required")
	ErrUnknownOrigin = errors.New("agentmessage: unknown origin")
	ErrNoComponent   = errors.New("agentmessage: component is required")
)

// clientMaxLen bounds the client (user agent) value: the envelope is one
// line every model reads — a 1 KB UA string is noise.
const clientMaxLen = 160

// now is the stamp clock (tests pin it).
var now = time.Now

// wire is the known-key JSON shape, in render order.
type wire struct {
	Origin      string `json:"origin"`
	Component   string `json:"component,omitempty"`
	EventID     string `json:"eventId,omitempty"`
	QueuedAt    string `json:"queuedAt,omitempty"`
	Client      string `json:"client,omitempty"`
	OutboxID    string `json:"outboxId,omitempty"`
	FromSession string `json:"fromSession,omitempty"`
	Workspace   string `json:"workspace,omitempty"`
	Mode        string `json:"mode,omitempty"`
}

var knownKeys = map[string]bool{
	"origin": true, "component": true, "eventId": true, "queuedAt": true,
	"client": true, "outboxId": true, "fromSession": true, "workspace": true, "mode": true,
}

// FormatQueuedAt renders a queuedAt value (RFC 3339, UTC, millisecond
// precision — the one wire form both parsers read).
func FormatQueuedAt(t time.Time) string {
	return t.UTC().Format("2006-01-02T15:04:05.000Z07:00")
}

// SentinelLine renders the v2 envelope line (prefix + one-line JSON +
// suffix + newline). It is THE one composer: Stamp prepends it, and the
// writers that build their prose around a payload (lease nudges, board
// wakes, directives) call it directly.
func SentinelLine(env Envelope) (string, error) {
	if strings.TrimSpace(env.Origin) == "" {
		return "", ErrNoOrigin
	}
	if !KnownOrigin(env.Origin) {
		return "", fmt.Errorf("%w: %q", ErrUnknownOrigin, env.Origin)
	}
	if strings.TrimSpace(env.Component) == "" {
		return "", ErrNoComponent
	}
	q := env.QueuedAt
	if q.IsZero() {
		q = now()
	}
	client := truncateRunes(env.Client, clientMaxLen)
	payload, err := json.Marshal(wire{
		Origin: env.Origin, Component: env.Component, EventID: env.EventID,
		QueuedAt: FormatQueuedAt(q), Client: client, OutboxID: env.OutboxID,
		FromSession: env.FromSession, Workspace: env.Workspace, Mode: env.Mode,
	})
	if err != nil {
		return "", fmt.Errorf("agent-message-v2: encode envelope: %w", err)
	}
	if env.Extra != nil {
		extra, err := json.Marshal(env.Extra)
		if err != nil {
			return "", fmt.Errorf("agent-message-v2: encode extra: %w", err)
		}
		extra = bytes.TrimSpace(extra)
		if len(extra) < 2 || extra[0] != '{' {
			return "", fmt.Errorf("agent-message-v2: extra must encode to a JSON object")
		}
		var keys map[string]json.RawMessage
		if err := json.Unmarshal(extra, &keys); err != nil {
			return "", fmt.Errorf("agent-message-v2: decode extra: %w", err)
		}
		for k := range keys {
			if knownKeys[k] {
				return "", fmt.Errorf("agent-message-v2: extra repeats known key %q", k)
			}
		}
		if len(keys) > 0 {
			payload = append(payload[:len(payload)-1], ',')
			payload = append(payload, extra[1:]...)
		}
	}
	return sentinelPrefixV2 + string(payload) + sentinelSuffix + "\n", nil
}

// Stamp is the send helper every prompt writer goes through: it strips
// any leading v1/v2 envelope from text and prepends a fresh v2 envelope
// for env. Origin and Component are REQUIRED (an error otherwise — the
// promptorigin lint enforces that every writer reaches a Stamp).
//
// A slash command (text whose first byte is "/") is returned WITHOUT an
// in-text envelope: a harness parses "/name" at position 0 (pi prompt
// templates and skills), and a prefix would turn the command into prose.
// The origin of such a send still rides the writer's log line.
func Stamp(text string, env Envelope) (string, error) {
	line, err := SentinelLine(env)
	if err != nil {
		return "", err
	}
	body := StripEnvelope(text)
	if strings.HasPrefix(body, "/") {
		return body, nil
	}
	return line + body, nil
}

// ParsedEnvelope is the parse-side view: the known keys as strings
// (queuedAt verbatim), plus the version the line carried.
type ParsedEnvelope struct {
	Version     int    `json:"version"`
	Origin      string `json:"origin"`
	Component   string `json:"component,omitempty"`
	EventID     string `json:"eventId,omitempty"`
	QueuedAt    string `json:"queuedAt,omitempty"`
	Client      string `json:"client,omitempty"`
	OutboxID    string `json:"outboxId,omitempty"`
	FromSession string `json:"fromSession,omitempty"`
	Workspace   string `json:"workspace,omitempty"`
	Mode        string `json:"mode,omitempty"`
}

// ParseEnvelope detects a leading v2 envelope — or a valid v1 sentinel,
// read as origin agent_message — and returns it with the text minus the
// line. Anything else returns found=false with the text unchanged. A v2
// line needs a non-blank string origin; every known key, when present,
// must be a string (null reads as absent); unknown keys are ignored.
// The origin value is NOT checked against the registry on parse: a
// newer writer's class still parses (the UI labels it verbatim).
func ParseEnvelope(text string) (ParsedEnvelope, bool, string) {
	if strings.HasPrefix(text, sentinelPrefix) {
		return parseV1Envelope(text)
	}
	if !strings.HasPrefix(text, sentinelPrefixV2) {
		return ParsedEnvelope{}, false, text
	}
	line, rest, hasRest := strings.Cut(text, "\n")
	m := sentinelLinePatternV2.FindStringSubmatch(line)
	if m == nil {
		return ParsedEnvelope{}, false, text
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal([]byte(m[1]), &raw); err != nil {
		return ParsedEnvelope{}, false, text
	}
	env := ParsedEnvelope{Version: 2}
	for key, dst := range map[string]*string{
		"origin": &env.Origin, "component": &env.Component, "eventId": &env.EventID,
		"queuedAt": &env.QueuedAt, "client": &env.Client, "outboxId": &env.OutboxID,
		"fromSession": &env.FromSession, "workspace": &env.Workspace, "mode": &env.Mode,
	} {
		if v, present := raw[key]; present {
			if err := json.Unmarshal(v, dst); err != nil {
				return ParsedEnvelope{}, false, text
			}
		}
	}
	if strings.TrimSpace(env.Origin) == "" {
		return ParsedEnvelope{}, false, text
	}
	if !hasRest {
		rest = ""
	}
	return env, true, rest
}

// legacyV1Origins maps the v1 platform modes written before v2 (a
// lease nudge, board wake or directive carried no fromSession, so the
// v1 grammar read them as plain text) onto their v2 origin — old
// transcripts still badge.
var legacyV1Origins = map[string]string{
	"lease-nudge":     OriginBoardNudge,
	"board-wake":      OriginBoardWake,
	"board-directive": OriginPauseDirective,
	"notify":          OriginSessionNotify,
}

// parseV1Envelope reads a v1 line: a valid v1 sentinel is an
// agent_message (or session_notify for the notifier's mode); a legacy
// platform line without fromSession parses only for the legacy modes.
func parseV1Envelope(text string) (ParsedEnvelope, bool, string) {
	if o, found, rest := Parse(text); found {
		origin := OriginAgentMessage
		if o.Mode == "notify" {
			origin = OriginSessionNotify
		}
		return ParsedEnvelope{
			Version: 1, Origin: origin,
			FromSession: o.FromSession, Workspace: o.Workspace, Mode: o.Mode,
		}, true, rest
	}
	line, rest, hasRest := strings.Cut(text, "\n")
	m := sentinelLinePattern.FindStringSubmatch(line)
	if m == nil {
		return ParsedEnvelope{}, false, text
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal([]byte(m[1]), &raw); err != nil {
		return ParsedEnvelope{}, false, text
	}
	var mode string
	if v, ok := raw["mode"]; !ok || json.Unmarshal(v, &mode) != nil {
		return ParsedEnvelope{}, false, text
	}
	origin, ok := legacyV1Origins[mode]
	if !ok {
		return ParsedEnvelope{}, false, text
	}
	if !hasRest {
		rest = ""
	}
	return ParsedEnvelope{Version: 1, Origin: origin, Mode: mode}, true, rest
}

// StripEnvelope removes a leading v1 or v2 envelope line (and its
// newline); text without one is returned unchanged.
func StripEnvelope(text string) string {
	if _, found, rest := ParseEnvelope(text); found {
		return rest
	}
	return text
}

// QueuedAtTime parses the envelope's queuedAt (zero when absent or
// malformed).
func (p ParsedEnvelope) QueuedAtTime() time.Time {
	t, err := time.Parse(time.RFC3339Nano, p.QueuedAt)
	if err != nil {
		return time.Time{}
	}
	return t
}

// truncateRunes bounds s to at most n bytes without splitting a rune.
func truncateRunes(s string, n int) string {
	if len(s) <= n {
		return s
	}
	cut := 0
	for i := range s {
		if i > n {
			break
		}
		cut = i
	}
	return s[:cut]
}

// InsertAfterEnvelope places block between text's leading envelope line
// (when present) and its body, separated from the body by a blank line —
// the platform's in-band additions (the disk-pressure notice) never push
// the envelope off line one, where every parser requires it.
func InsertAfterEnvelope(text, block string) string {
	if block == "" {
		return text
	}
	_, found, rest := ParseEnvelope(text)
	if !found {
		return block + "\n\n" + text
	}
	return text[:len(text)-len(rest)] + block + "\n\n" + rest
}

// LogAttrs renders the envelope text carries as structured log
// key-values (slog / zap-sugar style alternating pairs): origin,
// component, event_id, outbox_id, queued_at. A text without an envelope
// logs origin "none" — the send paths log at info either way, so a
// writer that slipped past the lint is visible in one grep.
func LogAttrs(text string) []any {
	env, found, _ := ParseEnvelope(text)
	if !found {
		return []any{"origin", "none"}
	}
	return []any{
		"origin", env.Origin,
		"component", env.Component,
		"event_id", env.EventID,
		"outbox_id", env.OutboxID,
		"queued_at", env.QueuedAt,
	}
}

// SetClockForTest pins the stamp clock (queuedAt's default) and returns
// the restore func — the seam other packages' byte-exact goldens use.
// Never call it outside tests.
func SetClockForTest(f func() time.Time) (restore func()) {
	prev := now
	now = f
	return func() { now = prev }
}
