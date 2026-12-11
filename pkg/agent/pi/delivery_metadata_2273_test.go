// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package pi

// delivery_metadata_2273_test.go — the #2273 pins for the persisted
// layer: the platform NEVER mutates or strips a user entry's text.
// The #2257 fix embedded the delivery key as a trailing
// [lls-delivery-id: msg_…] marker line inside the prompt text (the
// only keyed channel pi persists) and compensated with strips at the
// equality surfaces (verifyScan) and the display surface (the title
// fallback). #2273 removes the embedding instead: the delivery key
// rides the delivery's own metadata (the admitter's messageID field,
// the ledger row), the entry text is the user's bare text, and there
// is nothing to strip — so NO text-equality or display surface may
// invent a strip: a user who literally types a marker-lookalike line
// must see it delivered, served, and titled verbatim (the pre-fix
// strips ate exactly that line — the born-red line below).

import (
	"strconv"
	"strings"
	"testing"
	"time"
)

// userEntryFile renders one session file whose single user entry
// carries text (the agentd-delivered shape post-#2273: the bare
// delivery text, whatever the user typed).
func userEntryFile(text string, at time.Time) string {
	iso := at.Format("2006-01-02T15:04:05.000Z")
	return strings.Join([]string{
		`{"type":"session","version":3,"id":"s1","timestamp":"` + iso + `","cwd":"/w"}`,
		`{"type":"message","id":"u1","parentId":null,"timestamp":"` + iso + `","message":{"role":"user","content":` + strconv.Quote(text) + `,"timestamp":` + int64String(at.UnixMilli()) + `}}`,
	}, "\n")
}

func TestVerifyScanMatchesBareEntryDirectly(t *testing.T) {
	at := time.UnixMilli(1794554401000).UTC()
	// The persisted shape an agentd admission writes post-#2273: the
	// delivery's bare text, byte-exact — no marker line anywhere.
	file := userEntryFile("hello world", at)

	delivered, definitive, err := verifyScan(strings.NewReader(file), "hello world", at.Add(-time.Minute))
	if err != nil || !delivered || !definitive {
		t.Fatalf("bare entry must match the bare text: (%v,%v,%v)", delivered, definitive, err)
	}
	// A different text still reads as definitive absence (the file is
	// the store).
	delivered, definitive, err = verifyScan(strings.NewReader(file), "hello", at.Add(-time.Minute))
	if err != nil || delivered || !definitive {
		t.Fatalf("wrong text must be absent: (%v,%v,%v)", delivered, definitive, err)
	}
}

func TestUserTextIsNeverStripped(t *testing.T) {
	at := time.UnixMilli(1794554401000).UTC()
	// A user who literally typed a marker-lookalike trailing line —
	// their own text, byte-intact in the entry. Pre-#2273 the strips
	// (verifyScan's, firstUserText's) ate exactly this line: the
	// delivery misread as absence (re-arm, re-send) and the title lost
	// the user's words. Post-#2273 nothing strips: the line is the
	// user's text.
	text := "do the thing\n\n[lls-delivery-id: msg_user_typed_this]"
	file := userEntryFile(text, at)

	// The equality oracle sees the entry as the FULL text's delivery.
	delivered, definitive, err := verifyScan(strings.NewReader(file), text, at.Add(-time.Minute))
	if err != nil || !delivered || !definitive {
		t.Fatalf("the user's own marker-lookalike line must survive the equality scan: (%v,%v,%v)", delivered, definitive, err)
	}
	// The transcript serves the user's text byte-intact.
	sum, err := scanSessionFile(strings.NewReader(file))
	if err != nil {
		t.Fatalf("scan: %v", err)
	}
	msgs := sum.transcriptMessages()
	if len(msgs) != 1 || msgs[0].Text != text {
		t.Fatalf("transcript must serve the user's text byte-intact: %+v", msgs)
	}
	// The title fallback shows the user's text (nothing stripped).
	if got := sum.title(); got != text {
		t.Fatalf("title: %q want the user's own text verbatim %q", got, text)
	}
}
