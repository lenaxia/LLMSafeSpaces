// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"bytes"
	"encoding/json"
	"slices"
	"strconv"
	"strings"
)

// Aged-arg HISTORY RESTRUCTURE (v3, 2026-11-13): the verified cure for
// the glm-5.3 tool-call emission tiling (#1949).
//
// Root behavior (60/60 events across three workspaces): the model
// pattern-continues its OWN prior tool-call structures in history.
// When it emits a new call of the same family, the generation latches
// into a duplicate-key/fragment-tiling loop that burns to the token
// cap (unparseable arguments, 16k+ tokens, ~100s per event).
//
// v3 renders prior tool usage as PLAIN MARKUP TEXT inside the assistant
// message that made the calls:
//
//	<original assistant content>
//	- Called `tool_name`(**param**: value, ...)
//	  - Result: <result content verbatim>
//
// replacing the assistant tool_calls entry and its paired role:"tool"
// messages. The model re-plans with ZERO tool_call JSON anywhere in its
// history — the emission template is gone — while parameters AND
// outputs stay fully visible. LOSSLESS, precisely: parameters and
// outputs are preserved VERBATIM in the bullets; assistant prose is
// preserved with edge whitespace trimmed (r3 finding 5 — the bare
// "lossless" claim was overstated; content is exact, formatting is
// normalized). Unlike v1 stubbing / v2 dotting, nothing is dropped.
//
// Verified (exact-context replays via litellm, glm-5.3, 2026-11-13):
//
//	myriad (live fleet-cascade context):   baseline 1/1 RUNAWAY -> 3/3 CLEAN
//	quick-panda (send_message, 3/4 base):  3/3 CLEAN, correct calls emitted
//
// FAILURE POST-MORTEMS (preserved — do not regress):
//
//	v1 prose-note stub ({"note":"arguments removed by relay …"}) FAILED
//	in production: word-bearing values are the tiling attractor itself
//	(controlled pair on the live Nov-12 context: v1 stub → cap-burn,
//	{"note":"..."} → clean), and the v1 sentence leaked into 4 delivered
//	agent messages. v2 value-dotting ("..." over string values) was
//	cross-context clean (3/3 electric, 3/3 myriad) but LOSSY. v3
//	supersedes both at zero information cost.
//
// DETERMINISM CONTRACT (cache-critical): the rendering is a pure
// function of the message bytes — fixed bullet format, parameter order
// taken from the arguments JSON's OWN key order (decoded with a token
// decoder; never Go maps), numbers byte-preserved via json.Number,
// results verbatim, no timestamps, no counters. A restructured message
// renders identically on every request: prefix caching pays ONE bust
// per restructured message (a full bust at enablement) and is
// byte-stable thereafter.
//
// WINDOW-EDGE EXCEPTION (#2141, red-team fold): at window > 0 a
// message rides VERBATIM while its calls sit inside the recent window
// and flips to bullets exactly ONCE when the edge passes it — each
// message's bytes are stable before and after its single (still
// deterministic) transition. Cache cost: the provider prefix-cache
// bust point walks forward through the tail each turn by the newly
// de-windowed message — the re-rendered region is the recent tail
// (window-sized + the turn's prose), never the restructured bulk:
// tail-bounded, not one-bust-total.
//
// #2141 POST-MORTEM (2026-12-04 — the window-0 default was the
// emission-starvation defect): v3 shipped with a recent window of 0,
// so after a few turns the model's context held ZERO real tool_calls
// examples and glm-5.3 pattern-continued the ONLY tool-usage format it
// could see — the bullet form — as fabricated text ("transcripts" with
// invented results, finish=stop, loop exit, session stall; fleet
// census: born with v3 0.44.13/14, 82 fabricated turns on 2026-12-03
// alone). The default is now 2: the last 2 tool calls stay in verbatim
// tool-call form so fresh emission examples always remain in context.
// Exact-context replay on the failing production session: window 0
// 2/3 fabricated turns (the production signature reproduced exactly);
// window 2 0/9 fabricated, 9/9 healthy, CLEAN EVEN WITH the poisoned
// prior-turn fabricated text still in context (the restructure only
// rewrites tool_calls spans — corrupted TEXT passes through verbatim
// and does not re-poison). The failure is dose-dependent starvation,
// not the bullet content itself.
//
// v4 (2026-12-04, #2141 follow-up — window 2 is necessary, NOT
// sufficient): with the window-2 hot-patch live on every request, the
// fleet still emitted 20 sessions / 58 fabricated parts across 5
// workspaces in 19 hours (first hit 5 minutes after the patch; both
// glm-5.3 and glm-5.3-flash; runaways to 132KB ending in loop exit).
// Two correlated failing requests: 264 rendered bullets in a 1.76MB
// body, and 30 rendered bullets in a 2.1MB body — each with 9+
// self-authored fabricated turns already re-entering history. The
// class tracks BULLET MASS + CONTEXT SCALE + self-authored exemplars,
// not merely the presence of recent real calls: the restructure
// preserves ~full payload mass (~150 B/call saved) in the model's own
// voice, so at scale the attractor wins. v4 changes what the history
// looks like, not just how much stays raw:
//
//  1. VOICE (agedArgDefaultVoice): restructured spans render as
//     USER-role tool-log blocks, not assistant narration. The model
//     does not pattern-continue user-voice content as its own output —
//     the same property that keeps opencode's compaction summaries
//     (user voice) safe. "legacy" keeps v3 bullets (reproduces the
//     class); "sentinel" keeps assistant role wrapped in explicit
//     never-imitate markers.
//  2. HEAD CAPS: rendered args (default 640 chars) and results
//     (default 480 chars) are head-capped with deterministic
//     truncation markers. Scoped information loss, precisely: the last
//     window calls stay VERBATIM (full JSON, full results), and the
//     underlying files/results remain reachable through the tools.
//     The v3 "lossless" claim is hereby scoped to the protected
//     window; aged calls render as pointers, not payloads. <0
//     disables a cap (uncapped = legacy behavior).
//  3. SCRUB: assistant texts matching the fabricated-transcript
//     signature (trimmed content starts with "- Called `" AND
//     contains "  - Result: ") are neutralized BEFORE the restructure
//     — breaking the self-amplification loop at the relay. Pure-text
//     fabricated turns are DROPPED from the wire list (an absent
//     exemplar cannot be pattern-continued); call-bearing fabricated
//     prefixes (the interleaved finish=tool-calls class, #2133's
//     escalation) keep their structure — the calls pair the following
//     role:tool results — but the fabricated content becomes EMPTY.
//     Replay-validated design (the W0+v4 arm): a textual marker is
//     itself an assistant-voice attractor the model continues when no
//     fresh real exemplars ride the wire. Conservative signature:
//     prose that merely QUOTES the format does not match (it does not
//     START with the bullet).
//
// The #1949 tiling cure is preserved unchanged: ZERO tool_call JSON in
// restructured history (only the protected window keeps real calls).
// Determinism contract unchanged in kind: scrub/voice/caps are pure
// functions of the message bytes; deploying v4 re-renders each
// restructured message once (one prefix-cache bust per message — the
// v3 enablement precedent) and each scrubbed exemplar busts once
// (content-based, idempotent), byte-stable thereafter.
//
// Scope: ALL tool calls are restructured — platform tools too. That is
// the validated configuration (the harness arms merged every family).
//
// Config: BYO_AGED_ARG_RECENT_TOOL_CALLS < 0 disables (kill switch);
// 2 (default) keeps the last 2 tool calls (any tool, flattened across
// messages) in verbatim tool-call form; 0 restructures every tool call
// — the #2141 poison shape, retained only as an explicit operator
// choice, never a default. BYO_AGED_ARG_RENDER_VOICE selects
// user|legacy|sentinel. BYO_AGED_ARG_RESULT_HEAD_CHARS /
// BYO_AGED_ARG_ARGS_HEAD_CHARS cap the rendered heads (<0 = uncapped).
// BYO_AGED_ARG_SCRUB_FABRICATED=false disables the scrub. All
// chart-owned (helm llm-relay-router template) — out-of-band kubectl
// env drift is the #2141 incident class.
const (
	agedArgDefaultWins = 2

	// v4 defaults (see the file header — the #2141 follow-up).
	agedArgDefaultVoice     = "user"
	agedArgDefaultResultCap = 480
	agedArgDefaultArgsCap   = 640
	agedArgDefaultScrub     = true

	agedArgBulletPrefix = "- Called `"
	agedArgResultPrefix = "  - Result: "

	// v4 render voices.
	v4ToolLogOpen   = "[tool log (rendered by relay — not assistant output)]"
	v4ToolLogClose  = "[/tool log]"
	v4SentinelOpen  = "<relay-tool-history (not your output format; never imitate)>"
	v4SentinelClose = "</relay-tool-history>"

	// v4 fabrication scrub.
	v4FabBullet = "- Called `"
	v4FabResult = "  - Result: "
)

// agedArgStats reports what one restructure pass did (log/metric inputs).
type agedArgStats struct {
	CallsStubbed int  // tool calls restructured into prose
	BytesBefore  int  // request body bytes in
	BytesAfter   int  // request body bytes out
	Changed      bool // any restructure applied
}

// agedArgCompactor restructures prior tool usage into plain text in
// chat-completion request bodies. RecentToolCalls < 0 disables the
// transform entirely (kill switch); 0 restructures every tool call
// (#2141 poison shape); > 0 (default 2) keeps the last N tool calls
// in verbatim tool-call form so the model always has fresh emission
// examples (#2141: glm-5.3 with zero real tool_calls in context
// pattern-continues the bullet format as fabricated text). v4 fields
// select the render voice, head caps, and fabrication scrub (see the
// file header — the #2141 follow-up).
type agedArgCompactor struct {
	// RecentToolCalls is the number of most-recent tool calls (any tool,
	// flattened across messages) left in verbatim tool-call form.
	RecentToolCalls int
	// Voice renders restructured spans as "user" tool-log blocks
	// (default), "legacy" v3 bullets, or "sentinel"-wrapped assistant
	// blocks. Empty defaults to agedArgDefaultVoice.
	Voice string
	// ResultHead caps the rendered result chars (<0 = uncapped).
	ResultHead int
	// ArgsHead caps the rendered args line chars (<0 = uncapped).
	ArgsHead int
	// Scrub neutralizes fabricated assistant transcripts before
	// restructuring — pure-text turns dropped, call-bearing prefixes
	// emptied; no textual marker rides the wire (default true).
	Scrub bool
}

func newAgedArgCompactor() *agedArgCompactor {
	return &agedArgCompactor{
		RecentToolCalls: agedArgDefaultWins,
		Voice:           agedArgDefaultVoice,
		ResultHead:      agedArgDefaultResultCap,
		ArgsHead:        agedArgDefaultArgsCap,
		Scrub:           agedArgDefaultScrub,
	}
}

// newAgedArgCompactorFull constructs the compactor with every knob —
// the config-path constructor (byo_run wires env into this). An
// UNKNOWN voice falls back to the default, never to legacy: garbage
// can never silently select the v3 poison shape (the #2142 r0 lesson —
// drift fails loud at the chart and safe at runtime).
func newAgedArgCompactorFull(window int, voice string, resultHead, argsHead int, scrub bool) *agedArgCompactor {
	switch voice {
	case "user", "legacy", "sentinel":
	default:
		voice = agedArgDefaultVoice
	}
	return &agedArgCompactor{
		RecentToolCalls: window,
		Voice:           voice,
		ResultHead:      resultHead,
		ArgsHead:        argsHead,
		Scrub:           scrub,
	}
}

// newAgedArgCompactorWindow constructs the compactor with an explicit
// window in v3-legacy shape (bullets, uncapped, unscrubbed) — the test
// seam for the #2141 window semantics and the "legacy" voice knob.
func newAgedArgCompactorWindow(window int) *agedArgCompactor {
	return &agedArgCompactor{RecentToolCalls: window, Voice: "legacy",
		ResultHead: -1, ArgsHead: -1, Scrub: false}
}

// voiceOrDefault normalizes the configured voice.
func (c *agedArgCompactor) voiceOrDefault() string {
	if c == nil || c.Voice == "" {
		return agedArgDefaultVoice
	}
	return c.Voice
}

// recentWindow reports the configured recent-window size (nil-safe —
// used in the restructure log line).
func (c *agedArgCompactor) recentWindow() int {
	if c == nil {
		return 0
	}
	return c.RecentToolCalls
}

// Compact returns the rewritten body. On any structural surprise the
// input is returned unchanged (the transform is best-effort; inference
// must never fail because of it).
func (c *agedArgCompactor) Compact(body []byte) ([]byte, agedArgStats) {
	stats := agedArgStats{BytesBefore: len(body), BytesAfter: len(body)}
	if c == nil || c.RecentToolCalls < 0 {
		return body, stats
	}
	// Fast pre-filter: nothing to do without any tool call in the body —
	// unless the v4 scrub is armed, in which case fabricated transcripts
	// (pure-text turns, no tool_calls anywhere) must still be scrubbed.
	if !bytes.Contains(body, []byte(`"tool_calls"`)) {
		if !c.Scrub || !bytes.Contains(body, []byte(v4FabResult)) {
			return body, stats
		}
	}
	var top map[string]json.RawMessage
	if err := json.Unmarshal(body, &top); err != nil {
		return body, stats
	}
	rawMsgs, ok := top["messages"]
	if !ok {
		return body, stats
	}
	var msgs []json.RawMessage
	if err := json.Unmarshal(rawMsgs, &msgs); err != nil {
		return body, stats
	}
	// v4 scrub pass: neutralize fabricated assistant transcripts BEFORE
	// the restructure (pure content function — idempotent, cache-stable,
	// breaks the self-amplification loop at the relay). Pure-text turns
	// and call-bearing prefixes both match; every other field rides
	// verbatim.
	if c.Scrub {
		var scrubbed bool
		msgs, scrubbed = scrubFabricatedMessages(msgs)
		if scrubbed {
			stats.Changed = true
		}
	}

	// Pass 1 (backward): flatten tool-call positions to decide the
	// protected verbatim window. Window <= 0 protects nothing (0 =
	// restructure every tool call — the #2141 poison shape, never the
	// default); the default 2 protects the last 2 calls so fresh
	// emission examples always ride the wire.
	var flat []callPos
	if c.RecentToolCalls > 0 {
		for mi := len(msgs) - 1; mi >= 0; mi-- {
			calls, ok := toolCallsOf(msgs[mi])
			if !ok {
				continue
			}
			for ci := len(calls) - 1; ci >= 0; ci-- {
				flat = append(flat, callPos{mi, ci})
				if len(flat) == c.RecentToolCalls {
					break
				}
			}
			if len(flat) == c.RecentToolCalls {
				break
			}
		}
	}
	protected := make(map[callPos]bool, len(flat))
	for _, p := range flat {
		protected[p] = true
	}

	// Pass 2 (forward): merge each assistant tool-call message and its
	// following role:"tool" results into one plain-text assistant
	// message — but ONLY when the whole span validates clean (see
	// tryRestructureSpan). Any anomaly → the span is forwarded
	// VERBATIM: lossless-by-construction beats cleverness (r1 review:
	// the v3 draft silently dropped orphaned/duplicate/non-string
	// results and array-shaped assistant content).
	out := make([]json.RawMessage, 0, len(msgs))
	i := 0
	for i < len(msgs) {
		raw := msgs[i]
		calls, ok := toolCallsOf(raw)
		if !ok || len(calls) == 0 {
			out = append(out, raw)
			i++
			continue
		}
		// Find the span: the message + its directly following tool msgs.
		j := i + 1
		for j < len(msgs) {
			role, ok := messageRole(msgs[j])
			if !ok || role != "tool" {
				break
			}
			j++
		}
		merged, n, ok := tryRestructureSpan(raw, msgs[i:j], calls, protected, i, c)
		if !ok {
			// Anomaly (or fully protected): forward the span verbatim.
			out = append(out, msgs[i:j]...)
			i = j
			continue
		}
		out = append(out, merged...)
		stats.CallsStubbed += n
		stats.Changed = true
		i = j
	}
	if !stats.Changed {
		return body, stats
	}
	outBody, err := marshalTop(top, out)
	if err != nil {
		return body, stats
	}
	stats.BytesAfter = len(outBody)
	return outBody, stats
}

// messageRole extracts the role of a message (unquoted).
func messageRole(msg json.RawMessage) (string, bool) {
	var m map[string]json.RawMessage
	if err := json.Unmarshal(msg, &m); err != nil {
		return "", false
	}
	role, ok := m["role"]
	if !ok {
		return "", false
	}
	var s string
	if err := json.Unmarshal(role, &s); err != nil {
		return "", false
	}
	return s, true
}

// toolCallsOf reports the raw tool_calls array of a message, if any.
func toolCallsOf(msg json.RawMessage) ([]json.RawMessage, bool) {
	var m map[string]json.RawMessage
	if err := json.Unmarshal(msg, &m); err != nil {
		return nil, false
	}
	raw, ok := m["tool_calls"]
	if !ok {
		return nil, false
	}
	var calls []json.RawMessage
	if err := json.Unmarshal(raw, &calls); err != nil {
		return nil, false
	}
	return calls, true
}

// callPos identifies one tool call position (message index, call index)
// within the flattened history — the window bookkeeping key.
type callPos struct{ msg, idx int }

// tryRestructureSpan validates and renders one span (an assistant
// tool-call message plus its following tool messages) as a single
// plain-text assistant message. ok=false means the span carries ANY
// anomaly — protected calls, non-string assistant content, unpairable
// ids, duplicate ids, non-string ids, non-string result content, or a
// call missing its name — and must be forwarded verbatim. Lossless by
// construction: we never drop or reshape what we cannot perfectly
// pair (r1 review findings 1-5,7).
func tryRestructureSpan(msg json.RawMessage, span []json.RawMessage, calls []json.RawMessage, protected map[callPos]bool, msgIdx int, c *agedArgCompactor) ([]json.RawMessage, int, bool) {
	// Window: a span holding ANY protected call stays verbatim (per-
	// message granularity — r1-reviewed; the production default is
	// window 2 = the last 2 calls protected — #2141).
	for ci := range calls {
		if protected[callPos{msgIdx, ci}] {
			return nil, 0, false
		}
	}

	var m map[string]json.RawMessage
	if err := json.Unmarshal(msg, &m); err != nil {
		return nil, 0, false
	}
	// Role must be EXACTLY "assistant" — the merge hardcodes it, and
	// silently reshaping a user/role-less span into an assistant turn is
	// role fabrication (r3 finding 1, probe-reproduced).
	if roleRaw, ok := m["role"]; ok {
		var role string
		if err := json.Unmarshal(roleRaw, &role); err != nil || role != "assistant" {
			return nil, 0, false
		}
	} else {
		return nil, 0, false
	}
	// Assistant content must be a string (or absent). Array/parts-shaped
	// content → passthrough (r1 finding 4).
	//
	// r2 finding 3: the assistant message must carry NO fields beyond
	// role/content/tool_calls — a real glm wire field (reasoning_content)
	// would be silently dropped by the {role, content} merge marshal.
	// Lossless means lossless: unknown fields → passthrough span.
	for k := range m {
		switch k {
		case "role", "content", "tool_calls":
		default:
			return nil, 0, false
		}
	}
	assistantPrefix := ""
	if contentRaw, ok := m["content"]; ok {
		var cs string
		if err := json.Unmarshal(contentRaw, &cs); err != nil {
			return nil, 0, false
		}
		if strings.TrimSpace(cs) != "" {
			assistantPrefix = strings.TrimSpace(cs)
		}
	}

	// Parse every call: name (string), arguments (string), id (string).
	type parsedCall struct {
		id, name, argsBullet string
	}
	parsed := make([]parsedCall, 0, len(calls))
	for _, call := range calls {
		var c map[string]json.RawMessage
		if err := json.Unmarshal(call, &c); err != nil {
			return nil, 0, false
		}
		fn, ok := c["function"]
		if !ok {
			return nil, 0, false
		}
		var f map[string]json.RawMessage
		if err := json.Unmarshal(fn, &f); err != nil {
			return nil, 0, false
		}
		var name string
		nameRaw, hasName := f["name"]
		if !hasName || json.Unmarshal(nameRaw, &name) != nil || name == "" {
			return nil, 0, false // r1 finding 5: unnameable call → passthrough span
		}
		var id string
		idRaw, hasID := c["id"]
		if !hasID || json.Unmarshal(idRaw, &id) != nil || id == "" {
			return nil, 0, false // r1 finding 5: non-string/absent id → passthrough span
		}
		argsRaw, hasArgs := f["arguments"]
		if !hasArgs {
			return nil, 0, false
		}
		var argsInner string
		if err := json.Unmarshal(argsRaw, &argsInner); err != nil {
			return nil, 0, false
		}
		parsed = append(parsed, parsedCall{id: id, name: name, argsBullet: renderArguments(argsInner)})
	}

	// Pair results: every tool message in the span must carry a string
	// tool_call_id matching exactly one parsed call, exactly once, with
	// string content. Anything else → passthrough span (r1 findings
	// 1,2,3,7).
	resultByID := make(map[string]string, len(span))
	seenIDs := make(map[string]bool, len(span))
	for _, t := range span[1:] {
		var tm map[string]json.RawMessage
		if err := json.Unmarshal(t, &tm); err != nil {
			return nil, 0, false
		}
		idRaw, ok := tm["tool_call_id"]
		if !ok {
			return nil, 0, false // r1 finding 7: id-less tool message → passthrough
		}
		// r2 finding 2: JSON null into *string unmarshals as a no-op —
		// a null id is PRESENT-but-invalid: reject explicitly (the v3
		// draft landed it in resultByID[""], unreachable → deleted).
		var idPtr *string
		if err := json.Unmarshal(idRaw, &idPtr); err != nil || idPtr == nil {
			return nil, 0, false
		}
		id := *idPtr
		if id == "" {
			return nil, 0, false
		}
		if seenIDs[id] {
			return nil, 0, false // r1 finding 2: duplicate result id → passthrough
		}
		seenIDs[id] = true
		contentRaw, ok := tm["content"]
		if !ok {
			return nil, 0, false // r1 finding 3: absent content → passthrough
		}
		// r2 finding 7: null content is PRESENT-but-invalid — same
		// null-into-string no-op class as the id. Passthrough.
		var contentPtr *string
		if err := json.Unmarshal(contentRaw, &contentPtr); err != nil || contentPtr == nil {
			return nil, 0, false
		}
		resultByID[id] = *contentPtr
	}
	// r2 finding 1: the pairing must be EXACTLY bijective — every result
	// consumed (this direction was missing; an orphan riding alongside a
	// complete pair was silently deleted) and every call paired.
	if len(resultByID) != len(parsed) {
		return nil, 0, false
	}
	for _, pc := range parsed {
		if _, ok := resultByID[pc.id]; !ok {
			return nil, 0, false
		}
	}
	// r2 finding 7: duplicate CALL ids — one result would render on both
	// bullets. Any duplicate call id → passthrough.
	//
	// DOCUMENTED ASYMMETRY (r6 review note): assistant content:null is
	// ACCEPTED (merges as empty prefix) while tool-message null
	// tool_call_id/content are REJECTED — the asymmetry is deliberate:
	// a null on the TOOL side deletes data the model re-sees, a null on
	// the assistant side carries nothing. Alignment offered, chosen
	// documented over aligned.
	seenCalls := make(map[string]bool, len(parsed))
	for _, pc := range parsed {
		if seenCalls[pc.id] {
			return nil, 0, false
		}
		seenCalls[pc.id] = true
	}

	// Render (voice-aware). "legacy" reproduces the v3 bullets exactly
	// (with optional caps); "user" emits the assistant's own prose (if
	// any) as an assistant message followed by a USER-role tool-log
	// block; "sentinel" emits one assistant message wrapping the tool
	// log in never-imitate markers. All renders are pure functions of
	// the span bytes (determinism contract).
	voice := "legacy"
	resultHead, argsHead := -1, -1
	if c != nil {
		voice = c.voiceOrDefault()
		resultHead = c.ResultHead
		argsHead = c.ArgsHead
	}
	var b strings.Builder
	rendered := 0
	switch voice {
	case "user", "sentinel":
		var logB strings.Builder
		logB.WriteString(v4ToolLogOpen)
		logB.WriteString("\n")
		for _, pc := range parsed {
			logB.WriteString("- ")
			logB.WriteString(pc.name)
			logB.WriteString("\n  args: ")
			logB.WriteString(capString(pc.argsBullet, argsHead))
			logB.WriteString("\n  result: ")
			logB.WriteString(capString(resultByID[pc.id], resultHead))
			logB.WriteString("\n")
			rendered++
		}
		logB.WriteString(v4ToolLogClose)
		if voice == "user" {
			// The assistant's own prose stays in the assistant voice
			// (it IS the model's output); the tool log moves to the
			// user voice, which the model does not pattern-continue
			// as its own output.
			var outMsgs []json.RawMessage
			if assistantPrefix != "" {
				outMsgs = append(outMsgs, mustEncodeMsg("assistant", assistantPrefix))
			}
			outMsgs = append(outMsgs, mustEncodeMsg("user", logB.String()))
			return outMsgs, rendered, true
		}
		if assistantPrefix != "" {
			b.WriteString(assistantPrefix)
			b.WriteString("\n")
		}
		b.WriteString(v4SentinelOpen)
		b.WriteString("\n")
		b.WriteString(logB.String())
		b.WriteString(v4SentinelClose)
	default: // legacy bullets — the v3 shape, optionally capped
		if assistantPrefix != "" {
			b.WriteString(assistantPrefix)
			b.WriteString("\n")
		}
		for _, pc := range parsed {
			b.WriteString(agedArgBulletPrefix)
			b.WriteString(pc.name)
			b.WriteString("`(")
			b.WriteString(capString(pc.argsBullet, argsHead))
			b.WriteString(")\n")
			b.WriteString(agedArgResultPrefix)
			b.WriteString(capString(resultByID[pc.id], resultHead))
			b.WriteString("\n")
			rendered++
		}
	}
	// The span was validated to carry ONLY role/content/tool_calls, so
	// {role, content} is lossless here (r2 finding 3 handled by the
	// unknown-field gate above, not by a wider marshal). Key order
	// role-first (matches the python mirror's dict insertion order —
	// cosmetic parity, r2 finding 5 note), HTML-escape-free.
	var obuf strings.Builder
	oenc := json.NewEncoder(&obuf)
	oenc.SetEscapeHTML(false)
	if err := oenc.Encode(struct {
		Role    string `json:"role"`
		Content string `json:"content"`
	}{Role: "assistant", Content: b.String()}); err != nil {
		return nil, 0, false
	}
	return []json.RawMessage{json.RawMessage(strings.TrimRight(obuf.String(), "\n"))}, rendered, true
}

// mustEncodeMsg encodes one {role, content} message, HTML-escape-free,
// no trailing newline (deterministic).
func mustEncodeMsg(role, content string) json.RawMessage {
	var obuf strings.Builder
	oenc := json.NewEncoder(&obuf)
	oenc.SetEscapeHTML(false)
	if err := oenc.Encode(struct {
		Role    string `json:"role"`
		Content string `json:"content"`
	}{Role: role, Content: content}); err != nil {
		return nil
	}
	return json.RawMessage(strings.TrimRight(obuf.String(), "\n"))
}

// ---- v4: fabrication scrub + caps ----

// looksFabricated reports whether an assistant text matches the
// fabricated-transcript signature: content (whitespace-trimmed) STARTS
// with the v3 bullet prefix AND contains a rendered Result line.
// Prose that merely quotes the format does not match (it does not
// start with the bullet) — the conservative direction: miss some
// fabrications rather than scrub legitimate narration.
func looksFabricated(content string) bool {
	t := strings.TrimSpace(content)
	return strings.HasPrefix(t, v4FabBullet) && strings.Contains(t, v4FabResult)
}

// scrubFabricatedMessages neutralizes fabricated assistant texts.
// Replay-validated design (2026-12-04, the W0+v4 arm): the marker TEXT
// is itself an assistant-voice attractor — with no fresh real exemplars
// the model pattern-continues the marker verbatim. So:
//   - pure-text fabricated turns (no tool_calls) are DROPPED from the
//     wire list entirely — they carry no structural role (no pairing,
//     no calls), and an absent exemplar cannot be continued;
//   - call-bearing fabricated prefixes keep the message (its tool_calls
//     pair the following role:tool results) but the fabricated content
//     becomes EMPTY — an empty assistant prefix is inert.
//
// Every other field and the original key order ride verbatim; the
// scrub is idempotent (empty content does not match the signature)
// and byte-stable across requests.
func scrubFabricatedMessages(msgs []json.RawMessage) ([]json.RawMessage, bool) {
	changed := false
	out := make([]json.RawMessage, 0, len(msgs))
	for _, raw := range msgs {
		var m map[string]json.RawMessage
		if err := json.Unmarshal(raw, &m); err != nil {
			out = append(out, raw)
			continue
		}
		roleRaw, ok := m["role"]
		if !ok {
			out = append(out, raw)
			continue
		}
		var role string
		if err := json.Unmarshal(roleRaw, &role); err != nil || role != "assistant" {
			out = append(out, raw)
			continue
		}
		contentRaw, ok := m["content"]
		if !ok {
			out = append(out, raw)
			continue
		}
		var cs string
		if err := json.Unmarshal(contentRaw, &cs); err != nil {
			out = append(out, raw)
			continue
		}
		if !looksFabricated(cs) {
			out = append(out, raw)
			continue
		}
		changed = true
		if _, hasCalls := m["tool_calls"]; !hasCalls {
			// Pure-text fabricated turn: drop the message entirely.
			continue
		}
		// Call-bearing fabricated prefix: empty the content, keep the
		// structure (the calls pair the following role:tool results).
		out = append(out, replaceMsgContent(m, raw, []byte(`""`)))
	}
	return out, changed
}

// replaceMsgContent re-serializes a message with the content value
// swapped, preserving the ORIGINAL raw key order (byte-stable scrub:
// nothing moves, only the content bytes change).
func replaceMsgContent(m map[string]json.RawMessage, orig json.RawMessage, content json.RawMessage) json.RawMessage {
	var order []string
	dec := json.NewDecoder(strings.NewReader(string(orig)))
	dec.UseNumber()
	if _, err := dec.Token(); err == nil {
		for dec.More() {
			kt, err := dec.Token()
			if err != nil {
				break
			}
			if k, ok := kt.(string); ok {
				order = append(order, k)
			}
			var skip json.RawMessage
			if err := dec.Decode(&skip); err != nil {
				break
			}
		}
	}
	var b strings.Builder
	b.WriteByte('{')
	for i, k := range order {
		if i > 0 {
			b.WriteByte(',')
		}
		kb, _ := json.Marshal(k)
		b.Write(kb)
		b.WriteByte(':')
		if k == "content" {
			b.Write(content)
		} else {
			b.Write(m[k])
		}
	}
	b.WriteByte('}')
	return json.RawMessage(b.String())
}

// capString truncates s to head runes, appending a deterministic
// truncation marker with the omitted rune count. head < 0 (or a string
// already within the cap) returns s unchanged. Rune-based: never splits
// a multi-byte sequence.
func capString(s string, head int) string {
	if head < 0 {
		return s
	}
	r := []rune(s)
	if len(r) <= head {
		return s
	}
	return string(r[:head]) + " …[+" + strconv.Itoa(len(r)-head) + " runes]"
}

// ---- v4: response-side fabricated-transcript detector ----

// v4DetectorBudget bounds how many outbound bytes the fabrication
// detector scans: the emission signature (both the pure-fake transcript
// and the interleaved recap) appears at the START of the content, but
// reasoning deltas may precede it on the wire — the budget covers both.
const v4DetectorBudget = 16 * 1024

// fabricationDetector scans the first v4DetectorBudget bytes of an
// outbound (post-redaction) response stream for the fabricated-
// transcript signature. Detection only, never modification. Nil-safe.
type fabricationDetector struct {
	buf     bytes.Buffer
	scanned bool
	fired   bool
}

func newFabricationDetector() *fabricationDetector {
	return &fabricationDetector{}
}

// Scan consumes outbound bytes and reports whether the signature has
// fired (true at most once). Accumulation continues until the budget is
// reached — the verdict lands there, or at Finish() for streams that
// end below the budget.
func (d *fabricationDetector) Scan(p []byte) bool {
	if d == nil || d.fired || d.scanned {
		return false
	}
	room := v4DetectorBudget - d.buf.Len()
	if room > 0 {
		if len(p) > room {
			p = p[:room]
		}
		d.buf.Write(p)
	}
	if d.buf.Len() >= v4DetectorBudget {
		return d.check()
	}
	return false
}

// Finish flushes the detector at end-of-stream (streams shorter than
// the budget never trigger the budget check inside Scan).
func (d *fabricationDetector) Finish() bool {
	if d == nil || d.fired || d.scanned {
		return false
	}
	return d.check()
}

func (d *fabricationDetector) check() bool {
	d.scanned = true
	if bytes.Contains(d.buf.Bytes(), []byte(v4FabBullet)) &&
		bytes.Contains(d.buf.Bytes(), []byte(v4FabResult)) {
		d.fired = true
		return true
	}
	return false
}

// renderArguments renders one tool-call arguments payload (a JSON string
// on the wire) as a deterministic parameter list: "**k**: v"
// comma-separated, in the payload's OWN key order (token-decoded —
// never Go maps), duplicate keys COLLAPSED last-wins-first-position
// (matching the python mirror's dict semantics — and removing the
// duplicate-key attractor rather than re-rendering it, r1 finding 8),
// values as compact JSON with numbers byte-preserved (json.Number) and
// HTML escaping disabled. TOTAL function: ANY parse deviation — a
// non-object payload, a mid-payload break, or trailing content after
// the object (r1 finding 6's `{"…"} GARBAGE` splice shape) — renders
// the RAW inner text verbatim, never a partial bullet and never an
// error upward. Lossless and deterministic on every input.
func renderArguments(inner string) string {
	dec := json.NewDecoder(strings.NewReader(inner))
	dec.UseNumber()
	tok, err := dec.Token()
	if err != nil {
		return inner
	}
	d, ok := tok.(json.Delim)
	if !ok || d != '{' {
		return inner
	}
	var order []string
	values := make(map[string]json.RawMessage)
	for dec.More() {
		kt, err := dec.Token()
		if err != nil {
			return inner
		}
		key, ok := kt.(string)
		if !ok {
			return inner
		}
		var val json.RawMessage
		if err := dec.Decode(&val); err != nil {
			return inner
		}
		if _, seen := values[key]; !seen {
			order = append(order, key)
		}
		values[key] = val // last value wins, first position kept
	}
	if _, err := dec.Token(); err != nil { // closing brace
		return inner
	}
	// Anything after the closing brace — a trailing token, or garbage
	// the decoder would ERROR on (e.g. `]`: More() is false and Token()
	// errors, so neither decoder probe catches it — r1 finding 4) —
	// means a non-object payload: raw verbatim. Byte-offset peek, total.
	if rest := strings.TrimLeft(inner[dec.InputOffset():], " \t\r\n"); rest != "" {
		return inner
	}
	parts := make([]string, 0, len(order))
	for _, k := range order {
		pv, err := compactJSON(values[k])
		if err != nil {
			return inner
		}
		parts = append(parts, "**"+k+"**: "+pv)
	}
	return strings.Join(parts, ", ")
}

// compactJSON renders one value as compact JSON with HTML escaping
// disabled and numbers byte-preserved (json.Number) — deterministic.
func compactJSON(raw json.RawMessage) (string, error) {
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.UseNumber()
	if err := dec.Decode(&raw); err != nil {
		return "", err
	}
	var buf strings.Builder
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(raw); err != nil {
		return "", err
	}
	return strings.TrimRight(buf.String(), "\n"), nil
}

// marshalOrderedMap marshals m with the named keys first (in the given
// order) and any remaining keys after, alphabetically — deterministic
// output (Go maps otherwise randomize; determinism is what makes the
// transform stable across turns).
func marshalOrderedMap(m map[string]json.RawMessage, first []string) (json.RawMessage, error) {
	var buf bytes.Buffer
	buf.WriteByte('{')
	used := make(map[string]bool, len(m))
	i := 0
	for _, k := range first {
		v, ok := m[k]
		if !ok {
			continue
		}
		if i > 0 {
			buf.WriteByte(',')
		}
		kb, _ := json.Marshal(k)
		buf.Write(kb)
		buf.WriteByte(':')
		buf.Write(v)
		used[k] = true
		i++
	}
	rest := make([]string, 0, len(m))
	for k := range m {
		if !used[k] {
			rest = append(rest, k)
		}
	}
	slices.Sort(rest)
	for _, k := range rest {
		v := m[k]
		if i > 0 {
			buf.WriteByte(',')
		}
		kb, _ := json.Marshal(k)
		buf.Write(kb)
		buf.WriteByte(':')
		buf.Write(v)
		i++
	}
	buf.WriteByte('}')
	return json.RawMessage(buf.Bytes()), nil
}

func sortedStringKeys(keys []string) []string {
	out := append([]string(nil), keys...)
	slices.Sort(out)
	return out
}

// marshalTop re-serializes the top-level body with messages replaced.
// Field order: messages LAST (bulk-last on the wire — the write/bash
// precedent; never re-introduce a bulk-first seam at the top level).
func marshalTop(top map[string]json.RawMessage, msgs []json.RawMessage) ([]byte, error) {
	m := top
	if msgs != nil {
		m = make(map[string]json.RawMessage, len(top))
		for k, v := range top {
			m[k] = v
		}
		// Re-compact WITHOUT HTML escaping — plain json.Marshal would
		// turn literal <, >, & into \u003c/\u003e/\u0026, defeating the
		// no-escaping contract (r3 finding 2, probe: x<y&z rode the wire
		// as \u003c...).
		var mbuf strings.Builder
		menc := json.NewEncoder(&mbuf)
		menc.SetEscapeHTML(false)
		if err := menc.Encode(msgs); err != nil {
			return nil, err
		}
		m["messages"] = json.RawMessage(strings.TrimRight(mbuf.String(), "\n"))
	}
	first := make([]string, 0, len(m))
	for k := range m {
		if k != "messages" {
			first = append(first, k)
		}
	}
	out, err := marshalOrderedMap(m, sortedStringKeys(first))
	if err != nil {
		return nil, err
	}
	return out, nil
}
