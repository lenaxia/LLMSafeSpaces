// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package pi

// sessionfile_test.go — the persisted-JSONL layer's pins: file-name id
// parsing (ids may contain '_', timestamps never do), the streaming
// scan over the RECORDED artifact, verify-scan floors, CRLF framing
// tolerance, and the active-branch cycle guard.

import (
	"os"
	"strconv"
	"strings"
	"testing"
	"testing/iotest"
	"time"
)

func TestSessionIDFromName(t *testing.T) {
	cases := map[string]string{
		"2026-11-13T07-15-23-825Z_aaaabbbb-cccc-dddd-eeee-ffff00001111.jsonl": "aaaabbbb-cccc-dddd-eeee-ffff00001111",
		"2026-11-13T07-15-23-825Z_with_underscores.jsonl":                     "with_underscores",
		"malformed.jsonl":     "",
		"no-ext-2026-11-13_x": "x",
	}
	for name, want := range cases {
		if got := sessionIDFromName(name); got != want {
			t.Errorf("sessionIDFromName(%q) = %q want %q", name, got, want)
		}
	}
}

func TestScanSessionFile_RecordedArtifact(t *testing.T) {
	f, err := os.Open("testdata/fixture_session.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	sum, err := scanSessionFile(f)
	if err != nil {
		t.Fatalf("scan: %v", err)
	}
	if sum.SessionID != fixtureSessionID {
		t.Fatalf("header id: %q", sum.SessionID)
	}
	if !sum.CreatedAt.Equal(time.Date(2026, 11, 13, 7, 15, 23, 825000000, time.UTC)) {
		t.Fatalf("header ts: %v", sum.CreatedAt)
	}
	// Entries: model_change, thinking_level_change, system, user,
	// assistant (the header is not an entry).
	if len(sum.Entries) != 5 {
		t.Fatalf("entries: %d", len(sum.Entries))
	}
	if sum.LeafID != "6cd91035" {
		t.Fatalf("leaf: %q", sum.LeafID)
	}
	// No session_info in the recorded file: title falls back to the
	// first user message.
	if got := sum.title(); got != "remember the number 42" {
		t.Fatalf("title fallback: %q", got)
	}
	// The recorded artifact's single run-start model_change
	// (fixture/fixture-model) folds into the summary — the recorded-
	// fixture pin of the context-limit parity story.
	if sum.Model == nil || sum.Model.ID != "fixture-model" || sum.Model.Provider != "fixture" {
		t.Fatalf("recorded model fold: %+v", sum.Model)
	}
	msgs := sum.transcriptMessages()
	// model_change + user + assistant (thinking/system entries have no
	// transcript surface).
	if len(msgs) != 3 {
		t.Fatalf("transcript: %d", len(msgs))
	}
}

func TestScanSessionFile_ModelFold(t *testing.T) {
	// The model fold pins (the context-limit parity story): the
	// latest switch entry wins, a switch mid-file (after messages, the
	// common shape — pi emits one at run start and one per /model)
	// folds the same as any other, and a transcript with no switch
	// leaves Model nil (an absent model must stay absent, never
	// guessed from assistant attribution). Both spellings of the
	// switch record are pinned: pi's flat model_change (the on-disk
	// shape, every real fixture) and the platform contract's
	// model_switch nesting the pair in a toModel object.
	header := `{"type":"session","version":3,"id":"s","timestamp":"2026-11-13T10:00:00.000Z","cwd":"/w"}` + "\n"
	msg := func(id, ts string) string {
		return `{"type":"message","id":"` + id + `","parentId":null,"timestamp":"` + ts + `","message":{"role":"user","content":"hello","timestamp":100}}` + "\n"
	}
	switchTo := func(id, ts, provider, model string) string {
		return `{"type":"model_change","id":"` + id + `","parentId":null,"timestamp":"` + ts + `","provider":"` + provider + `","modelId":"` + model + `"}` + "\n"
	}
	// The platform contract's model_switch spelling: the SAME record
	// with the id+provider pair nested in a toModel object (the
	// story's literal example shape — glm-5.3/thekaocloud).
	switchNested := func(id, ts, provider, model string) string {
		return `{"type":"model_switch","id":"` + id + `","parentId":null,"timestamp":"` + ts + `","toModel":{"id":"` + model + `","provider":"` + provider + `"}}` + "\n"
	}

	// A single switch (top-of-file, the run-start shape) folds its
	// id+provider pair verbatim — the pair the catalog lookup needs.
	single := header + switchTo("m1", "2026-11-13T10:00:01.000Z", "thekaocloud", "glm-5.3") +
		msg("u1", "2026-11-13T10:00:02.000Z")
	sum, err := scanSessionFile(strings.NewReader(single))
	if err != nil {
		t.Fatalf("scan single: %v", err)
	}
	if sum.Model == nil || sum.Model.ID != "glm-5.3" || sum.Model.Provider != "thekaocloud" {
		t.Fatalf("single switch fold: %+v", sum.Model)
	}

	// No switch anywhere: nil Model (not zero-valued — nil — the
	// JSON field is omitempty and the renderer distinguishes absent).
	noSwitch := header + msg("u1", "2026-11-13T10:00:02.000Z") + msg("u2", "2026-11-13T10:00:03.000Z")
	sum, err = scanSessionFile(strings.NewReader(noSwitch))
	if err != nil {
		t.Fatalf("scan no-switch: %v", err)
	}
	if sum.Model != nil {
		t.Fatalf("no switch must fold nil model, got %+v", sum.Model)
	}

	// Multiple switches: the LAST wins (append order is
	// chronological; the mirrors of the real /workspace/pi-sessions
	// fixtures, which carry a dozen same-model re-switches).
	multi := header +
		switchTo("m1", "2026-11-13T10:00:01.000Z", "opencode-relay", "big-pickle") +
		msg("u1", "2026-11-13T10:00:02.000Z") +
		switchTo("m2", "2026-11-13T10:00:03.000Z", "thekaocloud", "glm-5.3") +
		msg("u2", "2026-11-13T10:00:04.000Z") +
		switchTo("m3", "2026-11-13T10:00:05.000Z", "fixture", "fixture-model-2")
	sum, err = scanSessionFile(strings.NewReader(multi))
	if err != nil {
		t.Fatalf("scan multi: %v", err)
	}
	if sum.Model == nil || sum.Model.ID != "fixture-model-2" || sum.Model.Provider != "fixture" {
		t.Fatalf("multiple switches must fold the last: %+v", sum.Model)
	}

	// A switch mid-file AFTER messages (the /model mid-conversation
	// shape): still folded, and it overwrites the earlier run-start
	// selection — the conversation's tail model is the current one.
	midFile := header +
		switchTo("m1", "2026-11-13T10:00:01.000Z", "thekaocloud", "glm-5.3") +
		msg("u1", "2026-11-13T10:00:02.000Z") +
		msg("u2", "2026-11-13T10:00:03.000Z") +
		switchTo("m2", "2026-11-13T10:00:04.000Z", "fixture", "fixture-model-2")
	sum, err = scanSessionFile(strings.NewReader(midFile))
	if err != nil {
		t.Fatalf("scan mid-file: %v", err)
	}
	if sum.Model == nil || sum.Model.ID != "fixture-model-2" || sum.Model.Provider != "fixture" {
		t.Fatalf("mid-file switch after messages: %+v", sum.Model)
	}

	// A malformed model_change (empty modelId) is skipped, not a
	// selection: it must not clear an earlier fold nor set a bogus one.
	trailing := header +
		switchTo("m1", "2026-11-13T10:00:01.000Z", "thekaocloud", "glm-5.3") +
		`{"type":"model_change","id":"m2","parentId":null,"timestamp":"2026-11-13T10:00:05.000Z","provider":"orphan"}` + "\n"
	sum, err = scanSessionFile(strings.NewReader(trailing))
	if err != nil {
		t.Fatalf("scan malformed: %v", err)
	}
	if sum.Model == nil || sum.Model.ID != "glm-5.3" || sum.Model.Provider != "thekaocloud" {
		t.Fatalf("empty-modelId switch must not disturb the fold: %+v", sum.Model)
	}

	// A model_switch (toModel) mid-file AFTER messages — the story's
	// literal record — folds its nested id+provider pair, and as the
	// LAST switch in a mixed-spelling file it wins over the earlier
	// flat model_change (append order is the only order).
	nested := header +
		switchTo("m1", "2026-11-13T10:00:01.000Z", "opencode-relay", "big-pickle") +
		msg("u1", "2026-11-13T10:00:02.000Z") +
		switchNested("m2", "2026-11-13T10:00:03.000Z", "thekaocloud", "glm-5.3") +
		msg("u2", "2026-11-13T10:00:04.000Z")
	sum, err = scanSessionFile(strings.NewReader(nested))
	if err != nil {
		t.Fatalf("scan nested: %v", err)
	}
	if sum.Model == nil || sum.Model.ID != "glm-5.3" || sum.Model.Provider != "thekaocloud" {
		t.Fatalf("model_switch (toModel) mid-file fold: %+v", sum.Model)
	}

	// A malformed model_switch (toModel with no id) is skipped like a
	// flat one with no modelId: never a selection, never a clear.
	orphan := header +
		switchNested("m1", "2026-11-13T10:00:01.000Z", "thekaocloud", "glm-5.3") +
		`{"type":"model_switch","id":"m2","parentId":null,"timestamp":"2026-11-13T10:00:05.000Z","toModel":{"provider":"orphan"}}` + "\n"
	sum, err = scanSessionFile(strings.NewReader(orphan))
	if err != nil {
		t.Fatalf("scan orphan toModel: %v", err)
	}
	if sum.Model == nil || sum.Model.ID != "glm-5.3" || sum.Model.Provider != "thekaocloud" {
		t.Fatalf("empty toModel.id must not disturb the fold: %+v", sum.Model)
	}
}

func TestScanSessionFile_CRLFTolerantAndDefensive(t *testing.T) {
	// CRLF framing + garbage lines + unknown entry kinds: none fatal.
	content := "{\"type\":\"session\",\"version\":3,\"id\":\"s1\",\"timestamp\":\"2026-11-13T10:00:00.000Z\",\"cwd\":\"/w\"}\r\n" +
		"not json\r\n" +
		"{\"type\":\"brand_new_kind\",\"id\":\"b1\",\"parentId\":null,\"timestamp\":\"2026-11-13T10:00:01.000Z\"}\r\n" +
		"{\"type\":\"message\",\"id\":\"u1\",\"parentId\":null,\"timestamp\":\"2026-11-13T10:00:02.000Z\",\"message\":{\"role\":\"user\",\"content\":\"hi\",\"timestamp\":100}}\r\n"
	sum, err := scanSessionFile(strings.NewReader(content))
	if err != nil {
		t.Fatalf("scan: %v", err)
	}
	if sum.SessionID != "s1" {
		t.Fatalf("id: %q", sum.SessionID)
	}
	// The unknown kind still counts as an entry (id present); garbage
	// line skipped.
	if len(sum.Entries) != 2 {
		t.Fatalf("entries: %d", len(sum.Entries))
	}
	if sum.LeafID != "u1" {
		t.Fatalf("leaf: %q", sum.LeafID)
	}
	msgs := sum.transcriptMessages()
	if len(msgs) != 1 || msgs[0].Text != "hi" {
		t.Fatalf("transcript: %+v", msgs)
	}
}

func TestVerifyScan_FloorsAndMultiBlockText(t *testing.T) {
	at := time.UnixMilli(1794554401000).UTC()
	iso := at.Format("2006-01-02T15:04:05.000Z")
	file := "{\"type\":\"session\",\"version\":3,\"id\":\"s\",\"timestamp\":\"" + iso + "\",\"cwd\":\"/\"}\n" +
		"{\"type\":\"message\",\"id\":\"a\",\"parentId\":null,\"timestamp\":\"" + iso + "\",\"message\":{\"role\":\"user\",\"content\":[{\"type\":\"text\",\"text\":\"hello \"},{\"type\":\"text\",\"text\":\"world\"}],\"timestamp\":" +
		int64String(at.UnixMilli()) + "}}\n"

	// Multi-block text concatenates: "hello world".
	delivered, definitive, err := verifyScan(strings.NewReader(file), "hello world", at.Add(-time.Minute))
	if err != nil || !delivered || !definitive {
		t.Fatalf("multi-block match: (%v,%v,%v)", delivered, definitive, err)
	}
	// Wrong text: definitive absence.
	delivered, definitive, err = verifyScan(strings.NewReader(file), "hello", at.Add(-time.Minute))
	if err != nil || delivered || !definitive {
		t.Fatalf("partial text must not match: (%v,%v,%v)", delivered, definitive, err)
	}
	// Floor after the message: excluded, definitive absence.
	delivered, definitive, err = verifyScan(strings.NewReader(file), "hello world", at.Add(time.Hour))
	if err != nil || delivered || !definitive {
		t.Fatalf("future floor: (%v,%v,%v)", delivered, definitive, err)
	}
	// Clock-skew window: the ADAPTER widens the caller floor by
	// verifyClockSkew (entryTimestampFloor); at the raw scan level a
	// floor 30s after the message still matches once widened.
	delivered, definitive, err = verifyScan(strings.NewReader(file), "hello world", at.Add(30*time.Second-verifyClockSkew))
	if err != nil || !delivered || !definitive {
		t.Fatalf("skew floor: (%v,%v,%v)", delivered, definitive, err)
	}
	// A truncated read is INCONCLUSIVE (absence not proven).
	delivered, definitive, err = verifyScan(iotest.ErrReader(os.ErrClosed), "hello world", at.Add(-time.Minute))
	if err == nil || delivered || definitive {
		t.Fatalf("failed read must be inconclusive: (%v,%v,%v)", delivered, definitive, err)
	}
}

func int64String(v int64) string {
	return strconv.FormatInt(v, 10)
}

func TestActiveBranch_CycleGuard(t *testing.T) {
	// A hand-edited cycle (a→b→a) must not spin; the chain truncates.
	a, b := "a", "b"
	ap, bp := a, b
	byID := map[string]*piEntry{
		a: {ID: a, ParentID: &bp},
		b: {ID: b, ParentID: &ap},
	}
	chain := activeBranch(byID, "a")
	if len(chain) != 2 {
		t.Fatalf("cycle chain: %d", len(chain))
	}
}
