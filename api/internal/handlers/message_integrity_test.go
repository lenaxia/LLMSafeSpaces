// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package handlers

// message_integrity_test.go — the API-handler arm of the
// message-integrity class guard: the FIRST server-side touch of the
// user's text (the chat send path's body extraction) is a pure
// pass-through. extractPromptText concatenates the body's text parts
// and hands them downstream (the outbox Entry → the delivery → the
// agentd admitter) with zero mutation: no trimming, no control-byte
// stripping, no unicode folding, no marker embedding. Every
// downstream consumer's assumption (the LLM's prompt purity, the
// optimistic matcher's identity key) starts HERE — a "harmless
// normalization" at this seam breaks all of them at once.
//
// GUARD: proxy_handlers.go extractPromptText — the parts' text is
// joined and returned byte-for-byte. Mutation: normalize the joined
// text (strings.TrimSpace, control-rune filtering, newline
// canonicalization) or decorate it (append a delivery marker — the
// #2257 shape) and every gnarly-text case goes red.

import (
	"encoding/json"
	"strings"
	"testing"
)

func handlerIntegrityTexts() []string {
	return []string{
		"plain",
		"line1\nline2\r\nline3",
		"trailing whitespace   \n",
		"unicode: héllo wörld — 日本語 🚀 你好",
		"combining: e\u0301\u0301 a\u0308 z\u0653",
		"controls: \x00\x01\x1b[31m colored \x07",
		"json-ish: {}[]\":,\\ and `<>&'\"",
		"user quotes the grammar: [lls-delivery-id: not-a-key] mid text",
		"user ends with the grammar\n[lls-delivery-id: msg_user_typed_api]",
		"user ends with the grammar, legacy write shape\n\n[lls-delivery-id: msg_user_typed_api2]",
	}
}

// TestPromptPurity — the API arm: the extracted prompt text is the
// body's text, byte for byte, on every shape the client sends (one
// text part, many text parts, parts mixed with non-text parts).
func TestPromptPurity(t *testing.T) {
	for _, text := range handlerIntegrityTexts() {
		t.Run(handlerLabel(text), func(t *testing.T) {
			body, err := json.Marshal(map[string]any{
				"parts": []map[string]any{{"type": "text", "text": text}},
			})
			if err != nil {
				t.Fatalf("marshal body: %v", err)
			}
			got, gerr := extractPromptText(body)
			if gerr != nil {
				t.Fatalf("extractPromptText: %v", gerr)
			}
			if got != text {
				t.Fatalf("the API's first touch of the text mutated it:\n  body: %q\n  out:  %q", text, got)
			}
		})
	}

	// Multi-part bodies: the parts concatenate in body order — the
	// contract the frontend builds when splitting long text.
	t.Run("multi-part concatenation order", func(t *testing.T) {
		parts := []string{"first part\n", "second: 日本語 🚀", "\nthird \x00\x1b"}
		body, err := json.Marshal(map[string]any{
			"parts": []map[string]any{
				{"type": "text", "text": parts[0]},
				{"type": "image", "text": "not a text part"},
				{"type": "text", "text": parts[1]},
				{"type": "text", "text": parts[2]},
			},
		})
		if err != nil {
			t.Fatalf("marshal body: %v", err)
		}
		got, gerr := extractPromptText(body)
		if gerr != nil {
			t.Fatalf("extractPromptText: %v", gerr)
		}
		if want := strings.Join(parts, ""); got != want {
			t.Fatalf("multi-part extraction mutated the text:\n  want: %q\n  got:  %q", want, got)
		}
	})

	// The non-text fields of the body never leak into the text (the
	// attachment manifest, the model override — the body's own
	// metadata channels stay out of the prompt text).
	t.Run("body metadata never leaks into text", func(t *testing.T) {
		const text = "the actual words"
		body, err := json.Marshal(map[string]any{
			"parts":           []map[string]any{{"type": "text", "text": text}},
			"model":           map[string]any{"id": "m1", "provider": "p1"},
			"clientMessageId": "cmid-1",
		})
		if err != nil {
			t.Fatalf("marshal body: %v", err)
		}
		got, gerr := extractPromptText(body)
		if gerr != nil {
			t.Fatalf("extractPromptText: %v", gerr)
		}
		if got != text {
			t.Fatalf("body metadata leaked into the prompt text: %q", got)
		}
	})
}

func handlerLabel(text string) string {
	if len(text) > 16 {
		text = text[:16]
	}
	var b strings.Builder
	for _, r := range text {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-':
			b.WriteRune(r)
		case r == ' ':
			b.WriteRune('-')
		default:
			b.WriteByte('x')
		}
	}
	if b.Len() == 0 {
		return "empty"
	}
	return b.String()
}
