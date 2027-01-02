// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package board

import (
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

// The expiry dress names the class, the declared prose, the condition,
// the age, and the bound — and never wears the coupling's reserved
// prefix (the #2203 discriminator).
func TestComposeEventWaitExpiredReason(t *testing.T) {
	age := 25*time.Hour + 3*time.Second
	got := composeEventWaitExpiredReason("CI on PR 2579", "ci_green(2579)", &age, EventWaitMaxDefault)
	for _, want := range []string{"wait expired", "CI on PR 2579", "[ci_green(2579)]", "25h0m3s", "24h0m0s max-wait bound"} {
		if !strings.Contains(got, want) {
			t.Errorf("reason %q lacks %q", got, want)
		}
	}
	if strings.HasPrefix(got, pendingWaitReasonPrefix) {
		t.Errorf("reason wears the coupling's reserved prefix: %q", got)
	}

	unmeasured := composeEventWaitExpiredReason("", "", nil, time.Hour)
	if !strings.Contains(unmeasured, "an event") || !strings.Contains(unmeasured, "unmeasured") {
		t.Errorf("the nil-age / empty-prose dress must still read: %q", unmeasured)
	}
}

func TestClipRunes_RuneSafe(t *testing.T) {
	long := strings.Repeat("é", 300) // 2 bytes per rune
	got := clipRunes(long, maxExpiredDeclaredBytes+1)
	if !utf8.ValidString(got) {
		t.Fatalf("clip split a rune: %q", got)
	}
	if !strings.HasSuffix(got, "…") || len(got) > maxExpiredDeclaredBytes+1+len("…") {
		t.Fatalf("clip shape wrong (len %d): %q", len(got), got)
	}
	if clipRunes("short", 10) != "short" {
		t.Fatal("a short string passes through")
	}
}

func TestEventWaitMaxOrDefault(t *testing.T) {
	if got := (EngineConfig{}).eventWaitMaxOrDefault(); got != EventWaitMaxDefault {
		t.Fatalf("zero clamps to the default, got %s", got)
	}
	if got := (EngineConfig{EventWaitMax: -time.Second}).eventWaitMaxOrDefault(); got != EventWaitMaxDefault {
		t.Fatalf("negative clamps to the default, got %s", got)
	}
	if got := (EngineConfig{EventWaitMax: time.Hour}).eventWaitMaxOrDefault(); got != time.Hour {
		t.Fatalf("a configured bound is honored, got %s", got)
	}
}
