// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package sessionref

// scrub.go — the phrase-only OUTPUT rule (owner decision 2026-12-31:
// full session ids are retired). Every user/agent-facing payload renders
// session identities as the 3-word phrase; a harness id (opencode ses_…,
// pi's dashless UUID) never leaves. The API's response/stream edges and
// agentd's tool outputs share this ONE definition, each with its own
// PhraseResolver (the registry's Observe on the API, the replica plus
// registration-at-emission on the pod).

import (
	"bytes"
	"encoding/json"
	"regexp"
	"strings"

	"github.com/lenaxia/llmsafespaces/pkg/shortid"
)

// UnregisteredSessionLabel stands in for a session with no phrase yet in
// FREE TEXT (error strings, message bodies). Structured session-id
// fields are omitted instead.
const UnregisteredSessionLabel = "<unregistered session>"

// PhraseResolver maps a harness session id to its phrase; "" means the
// session has no phrase (the scrub omits the field).
type PhraseResolver func(harnessID string) string

// KnownPhraseResolver is an OPTIONAL lookup-only resolver (no
// registration side effect) for values whose session-ness is uncertain:
// a generic "id" key holding a dashless UUID is a pi session id on a
// Session object but may be any other entity's id elsewhere — it is
// rewritten only when it IS a known session, and left alone otherwise.
type KnownPhraseResolver func(harnessID string) string

// sessionIDKeys are the JSON keys whose string value is a session id in
// the payloads the platform serves (opencode's camel/Pascal spellings,
// the platform's snake_case, the ABI's protojson names, parent/root
// links).
var sessionIDKeys = map[string]bool{
	"sessionID": true, "sessionId": true, "session_id": true,
	"parentID": true, "parentId": true, "parent_id": true,
	"rootSessionID": true, "rootSessionId": true, "root_session_id": true,
	"assignee_session": true, "implementer_session": true,
}

// internalSessionIDKeys carry the harness id ADDITIVELY beside a phrase
// (the #1817 emission bridge) — internal correlation that is dropped at
// every external edge.
var internalSessionIDKeys = map[string]bool{
	"internal_session_id": true, "internalSessionId": true, "internalSessionID": true,
}

// IsSessionIDKey reports whether a JSON key carries a session id.
func IsSessionIDKey(k string) bool { return sessionIDKeys[k] }

// harnessToken matches an opencode harness session id in free text.
var harnessToken = regexp.MustCompile(`\bses_[A-Za-z0-9_]+`)

// Memo wraps a resolver with a per-scope cache (one response, one
// stream): each distinct id is resolved once, misses included.
func Memo(resolve PhraseResolver) PhraseResolver {
	cache := map[string]string{}
	return func(id string) string {
		if v, ok := cache[id]; ok {
			return v
		}
		v := resolve(id)
		cache[id] = v
		return v
	}
}

// ScrubDocument rewrites a decoded JSON document in place for external
// output: a session-id-keyed string renders as the session's phrase and
// is DELETED when it has none; the additive internal-id keys are
// deleted; every other string has its ses_ tokens replaced (ScrubText).
// Phrase-form values are already canonical and pass through.
func ScrubDocument(v any, resolve PhraseResolver) any {
	return scrubDocument(v, resolve, nil)
}

// ScrubDocumentKnown is ScrubDocument plus the KnownPhraseResolver leg
// for generic "id" keys holding a pi-shaped (dashless UUID) id.
func ScrubDocumentKnown(v any, resolve PhraseResolver, known KnownPhraseResolver) any {
	return scrubDocument(v, resolve, known)
}

func scrubDocument(v any, resolve PhraseResolver, known KnownPhraseResolver) any {
	switch t := v.(type) {
	case map[string]any:
		for k, val := range t {
			if internalSessionIDKeys[k] {
				delete(t, k)
				continue
			}
			if k == "id" && known != nil {
				if id, ok := val.(string); ok && shortid.IsHarnessFullIDForm(id) && !shortid.IsLegacyIDForm(id) {
					if phrase := known(id); phrase != "" {
						t[k] = phrase
					}
					continue
				}
			}
			if sessionIDKeys[k] {
				if id, ok := val.(string); ok {
					if phrase, keep := scrubIDValue(id, resolve); keep {
						t[k] = phrase
					} else {
						delete(t, k)
					}
					continue
				}
			}
			t[k] = scrubDocument(val, resolve, known)
		}
		return t
	case []map[string]any:
		for i := range t {
			scrubDocument(t[i], resolve, known)
		}
		return t
	case []any:
		for i, val := range t {
			t[i] = scrubDocument(val, resolve, known)
		}
		return t
	case string:
		return ScrubText(t, resolve)
	}
	return v
}

// scrubIDValue renders one session-id value: (phrase, true) to keep,
// (_, false) to delete the field. Only harness-native full ids (ses_…,
// pi's dashless UUID) are rewritten: phrases are already canonical, and
// other values under a session-ish key (opencode's message parentID is
// a msg_ id) are not session ids at all.
func scrubIDValue(id string, resolve PhraseResolver) (string, bool) {
	trimmed := strings.TrimSpace(id)
	if !shortid.IsHarnessFullIDForm(trimmed) {
		return id, true
	}
	if phrase := resolve(trimmed); phrase != "" {
		return phrase, true
	}
	return "", false
}

// ScrubText replaces every ses_ token in free text with the session's
// phrase, or UnregisteredSessionLabel when it has none.
func ScrubText(s string, resolve PhraseResolver) string {
	if !harnessToken.MatchString(s) {
		return s
	}
	return harnessToken.ReplaceAllStringFunc(s, func(tok string) string {
		if phrase := resolve(tok); phrase != "" {
			return phrase
		}
		return UnregisteredSessionLabel
	})
}

// ScrubJSON rewrites one JSON payload (ScrubDocument over the decoded
// value, numbers preserved). A payload that does not parse gets the
// text-level scrub. changed reports whether anything was rewritten — an
// unchanged payload returns the input bytes.
func ScrubJSON(raw []byte, resolve PhraseResolver) (out []byte, changed bool) {
	return ScrubJSONKnown(raw, resolve, nil)
}

// ScrubJSONKnown is ScrubJSON with the KnownPhraseResolver leg.
func ScrubJSONKnown(raw []byte, resolve PhraseResolver, known KnownPhraseResolver) (out []byte, changed bool) {
	if !mayCarrySessionID(raw, known != nil) {
		return raw, false
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var doc any
	if err := dec.Decode(&doc); err != nil || dec.More() {
		txt := ScrubText(string(raw), resolve)
		return []byte(txt), txt != string(raw)
	}
	before, err := json.Marshal(doc)
	if err != nil {
		return raw, false
	}
	doc = scrubDocument(doc, resolve, known)
	after, err := json.Marshal(doc)
	if err != nil || bytes.Equal(before, after) {
		return raw, false
	}
	return after, true
}

// mayCarrySessionID is ScrubJSON's cheap pre-check: every session-id
// key contains "ession" or "arent", every free-text token "ses_", and
// the known-only leg keys on "id".
func mayCarrySessionID(raw []byte, known bool) bool {
	return bytes.Contains(raw, []byte("ession")) || bytes.Contains(raw, []byte("arent")) ||
		harnessToken.Match(raw) || (known && bytes.Contains(raw, []byte(`"id"`)))
}

// ContainsHarnessID reports whether a payload carries any trace of the
// given harness id — the leak probe the phrase-only tests run.
func ContainsHarnessID(payload []byte, harnessID string) bool {
	return harnessID != "" && bytes.Contains(payload, []byte(harnessID))
}
