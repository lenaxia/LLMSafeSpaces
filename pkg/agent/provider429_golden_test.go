// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package agent

// provider429_golden_test.go — the notice-part golden fixture pin
// (AC4, 2026-12-13 incident): the normalized notice shape is THE
// harness-agnostic contract — the same part on the pi and opencode
// legs, in the session-contract shape and the ABI wire shape. Both
// legs' pins assert their emissions against this exact shape
// (NoticePart/NoticePartABI); the golden fixture is the regeneration
// gate: a deliberate shape change updates this file in the same
// change, reviewed as the cross-leg contract it is.

import (
	"encoding/json"
	"os"
	"testing"
	"time"

	abiv1 "github.com/lenaxia/llmsafespaces/pkg/abi/v1"
)

const golden429Verbatim = `429 "No deployments available for selected model, Try again in 300 seconds. Passed model=glm-5.3-flash"`

func TestProvider429_NoticeGoldenFixture(t *testing.T) {
	raw, err := os.ReadFile("testdata/provider429_notice_golden.json")
	if err != nil {
		t.Fatalf("golden fixture: %v", err)
	}
	var want struct {
		Notice struct {
			Part struct {
				Type string `json:"type"`
				ID   string `json:"id"`
				Text string `json:"text"`
			} `json:"part"`
			ABI struct {
				ID   string `json:"id"`
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"abi"`
		} `json:"notice"`
		Exhausted string `json:"exhausted"`
	}
	if err := json.Unmarshal(raw, &want); err != nil {
		t.Fatalf("golden decode: %v", err)
	}

	// The session-contract shape (the adapters' sink emission).
	p := NoticePart(1, 5, 300*time.Second, golden429Verbatim)
	if string(p.Type) != want.Notice.Part.Type || p.ID != want.Notice.Part.ID || p.Text != want.Notice.Part.Text {
		t.Fatalf("notice part drifted from the golden:\n got %+v\nwant %+v", p, want.Notice.Part)
	}

	// The ABI wire shape (the in-pod publisher's live frame payload).
	ab := NoticePartABI(1, 5, 300*time.Second, golden429Verbatim)
	if ab.GetId() != want.Notice.ABI.ID || ab.GetType().String() != want.Notice.ABI.Type || ab.GetText() != want.Notice.ABI.Text {
		t.Fatalf("ABI notice drifted from the golden:\n got %+v\nwant %+v", ab, want.Notice.ABI)
	}

	// The exhaustion reason (the failed turn's verbatim + attempts).
	if got := ExhaustedText(`429 "No deployments available for selected model, Try again in 300 seconds"`, 5); got != want.Exhausted {
		t.Fatalf("exhaustion text drifted:\n got %q\nwant %q", got, want.Exhausted)
	}
}

// TestProvider429_NoticePartABIShape: the ABI conversion is the exact
// shape the projection folds (PART_TYPE_TEXT with a text payload) —
// pinned structurally so a proto regeneration cannot drift it silently.
func TestProvider429_NoticePartABIShape(t *testing.T) {
	ab := NoticePartABI(2, 5, 0, "x 429 y Retry-After: 0")
	if ab.Type != abiv1.PartType_PART_TYPE_TEXT {
		t.Fatalf("abi type: %v", ab.Type)
	}
	if ab.Payload == nil || ab.GetText() == "" {
		t.Fatalf("abi payload: %+v", ab.Payload)
	}
	if ab.GetId() != "provider429-retry-2" {
		t.Fatalf("abi id: %q", ab.GetId())
	}
}
