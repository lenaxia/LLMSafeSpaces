// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package sessionref

import (
	"encoding/json"
	"strings"
	"testing"
)

func scrubResolver(m map[string]string) PhraseResolver {
	return func(id string) string { return m[id] }
}

func TestScrubJSON_PhraseOnly(t *testing.T) {
	resolve := scrubResolver(map[string]string{
		"ses_aaa":                          "amber-falcon-glides",
		"0123456789abcdef0123456789abcdef": "calm-river-sings",
	})
	in := []byte(`{
		"sessionId":"ses_aaa",
		"sessionID":"0123456789abcdef0123456789abcdef",
		"session_id":"ses_gone",
		"parentID":"msg_parent_message",
		"rootSessionId":"amber-falcon-glides",
		"internalSessionId":"ses_aaa",
		"internal_session_id":"ses_aaa",
		"assignee_session":"ses_gone",
		"count":12345678901234567,
		"text":"see ses_aaa and ses_gone",
		"list":[{"session_id":"ses_aaa"}]
	}`)
	out, changed := ScrubJSON(in, resolve)
	if !changed {
		t.Fatalf("expected a rewrite")
	}
	var got map[string]any
	dec := json.NewDecoder(strings.NewReader(string(out)))
	dec.UseNumber()
	if err := dec.Decode(&got); err != nil {
		t.Fatal(err)
	}
	want := map[string]any{
		"sessionId":     "amber-falcon-glides",
		"sessionID":     "calm-river-sings",
		"parentID":      "msg_parent_message", // not a session id: left alone
		"rootSessionId": "amber-falcon-glides",
		"text":          "see amber-falcon-glides and " + UnregisteredSessionLabel,
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s = %v, want %v", k, got[k], v)
		}
	}
	for _, k := range []string{"session_id", "assignee_session", "internalSessionId", "internal_session_id"} {
		if _, ok := got[k]; ok {
			t.Errorf("%s must be omitted, got %v", k, got[k])
		}
	}
	if got["count"].(json.Number).String() != "12345678901234567" {
		t.Errorf("numbers must survive the rewrite exactly, got %v", got["count"])
	}
	for _, raw := range []string{"ses_aaa", "ses_gone", "0123456789abcdef0123456789abcdef"} {
		if ContainsHarnessID(out, raw) {
			t.Errorf("raw id %s leaked: %s", raw, out)
		}
	}
}

func TestScrubJSON_UnchangedPayloadIsByteIdentical(t *testing.T) {
	for _, in := range []string{`{"a":1,"b":"x"}`, `{"sessionId":"amber-falcon-glides"}`, `not json at all`} {
		out, changed := ScrubJSON([]byte(in), scrubResolver(nil))
		if changed || string(out) != in {
			t.Errorf("payload %q must pass byte-identical, got %q (changed=%v)", in, out, changed)
		}
	}
}

func TestScrubJSONKnown_GenericIDOnlyWhenKnown(t *testing.T) {
	known := KnownPhraseResolver(func(id string) string {
		if id == "0123456789abcdef0123456789abcdef" {
			return "calm-river-sings"
		}
		return ""
	})
	out, _ := ScrubJSONKnown([]byte(`[{"id":"0123456789abcdef0123456789abcdef"},{"id":"fedcba9876543210fedcba9876543210"}]`), scrubResolver(nil), known)
	if string(out) != `[{"id":"calm-river-sings"},{"id":"fedcba9876543210fedcba9876543210"}]` {
		t.Errorf("got %s", out)
	}
}

func TestScrubText_NonJSON(t *testing.T) {
	got := ScrubText("Error: session ses_x1 not found", scrubResolver(map[string]string{"ses_x1": "amber-falcon-glides"}))
	if got != "Error: session amber-falcon-glides not found" {
		t.Errorf("got %q", got)
	}
}
