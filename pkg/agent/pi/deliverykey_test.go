// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package pi

import (
	"strings"
	"testing"
	"time"
)

// deliverykey_test.go — the #2257 keyed-dedupe marker's contract: the
// render/append/strip round-trip, and the cross-layer rule that
// VerifyDelivery's file scan sees a marker-annotated (agentd-delivered)
// persisted user entry as the bare delivery text's DELIVERY — an exact
// miss would read as absence, re-arm the outbox, and re-send.

func TestDeliveryKeyLineRoundTrip(t *testing.T) {
	if got := DeliveryKeyLine(""); got != "" {
		t.Fatalf("empty id: %q", got)
	}
	want := "[lls-delivery-id: msg_entry-2257a]"
	if got := DeliveryKeyLine("msg_entry-2257a"); got != want {
		t.Fatalf("line: %q", got)
	}
	// Append + strip round-trips the original text.
	for _, base := range []string{"Hi", "multi\nline\ntext", "trailing\n"} {
		annotated := WithDeliveryKey(base, "msg_x")
		if annotated == base {
			t.Fatalf("append must change the text: %q", base)
		}
		if got := stripDeliveryKeyLine(annotated); got != base {
			t.Fatalf("round-trip: %q -> %q -> %q", base, annotated, got)
		}
	}
	// A second append of the SAME key is a no-op (never doubled).
	once := WithDeliveryKey("Hi", "msg_x")
	if twice := WithDeliveryKey(once, "msg_x"); twice != once {
		t.Fatalf("double append: %q", twice)
	}
	// An empty id appends nothing.
	if got := WithDeliveryKey("Hi", ""); got != "Hi" {
		t.Fatalf("empty key append: %q", got)
	}
	// A text with no marker, or a marker quoted mid-text (not the
	// trailing line), passes through byte-intact.
	midQuote := "user says [lls-delivery-id: msg_other] mid text"
	if got := stripDeliveryKeyLine(midQuote); got != midQuote {
		t.Fatalf("mid-text marker must pass through: %q", got)
	}
	if got := stripDeliveryKeyLine("plain"); got != "plain" {
		t.Fatalf("plain text must pass through: %q", got)
	}
	// Distinct entries carry distinct keys: one entry's marker never
	// matches another's line.
	if WithDeliveryKey("Hi", "msg_a") == WithDeliveryKey("Hi", "msg_b") {
		t.Fatalf("keys must differ per entry")
	}
}

func TestVerifyScanSeesMarkerAnnotatedEntryAsDelivered(t *testing.T) {
	at := time.UnixMilli(1794554401000).UTC()
	iso := at.Format("2006-01-02T15:04:05.000Z")
	// The persisted shape an agentd admission writes: the delivery's
	// bare text plus its keyed marker line (WithDeliveryKey).
	persisted := WithDeliveryKey("hello world", "msg_entry-2257a")
	file := "{\"type\":\"session\",\"version\":3,\"id\":\"s\",\"timestamp\":\"" + iso + "\",\"cwd\":\"/\"}\n" +
		"{\"type\":\"message\",\"id\":\"a\",\"parentId\":null,\"timestamp\":\"" + iso + "\",\"message\":{\"role\":\"user\",\"content\":[{\"type\":\"text\",\"text\":" + quoteJSON(persisted) + "}],\"timestamp\":" + int64String(at.UnixMilli()) + "}}\n"

	// The BARE delivery text must verify as delivered — the marker is
	// not a mismatch.
	delivered, definitive, err := verifyScan(strings.NewReader(file), "hello world", at.Add(-time.Minute))
	if err != nil || !delivered || !definitive {
		t.Fatalf("marker-annotated entry must match the bare text: (%v,%v,%v)", delivered, definitive, err)
	}
	// A different text still reads as definitive absence (the expected
	// text is always the ledger's BARE delivery text — never the
	// annotated form; the strip is one-directional by design).
	delivered, definitive, err = verifyScan(strings.NewReader(file), "hello", at.Add(-time.Minute))
	if err != nil || delivered || !definitive {
		t.Fatalf("wrong text must be absent: (%v,%v,%v)", delivered, definitive, err)
	}
}

func quoteJSON(s string) string {
	var b strings.Builder
	b.WriteByte('"')
	for _, r := range s {
		switch r {
		case '"', '\\':
			b.WriteByte('\\')
			b.WriteRune(r)
		case '\n':
			b.WriteString("\\n")
		default:
			b.WriteRune(r)
		}
	}
	b.WriteByte('"')
	return b.String()
}
