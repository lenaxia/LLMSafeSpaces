// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package agent

// provider429_golden_test.go — the notice-part golden fixture pin
// (AC4, 2026-12-13 incident): the normalized notice shape is THE
// harness-agnostic contract — the same part on the pi and opencode
// legs. Both legs' pins assert their emissions against this exact shape
// (NoticePart); the golden fixture is the regeneration gate: a
// deliberate shape change updates this file in the same change,
// reviewed as the cross-leg contract it is.

import (
	"encoding/json"
	"os"
	"testing"
	"time"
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

	// The exhaustion reason (the failed turn's verbatim + attempts).
	if got := ExhaustedText(`429 "No deployments available for selected model, Try again in 300 seconds"`, 5); got != want.Exhausted {
		t.Fatalf("exhaustion text drifted:\n got %q\nwant %q", got, want.Exhausted)
	}
}
