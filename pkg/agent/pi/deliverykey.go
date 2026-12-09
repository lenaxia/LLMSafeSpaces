// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package pi

import "strings"

// deliverykey.go — the #2257 keyed-dedupe marker. pi has no keyed
// upsert: every prompt mints a fresh entry id and there is no
// client-chosen id field on the wire, so the ledger's stable per-entry
// dedupe key (harnessMessageID, "msg_" + entryID — attempt-independent
// by design, stable across the admission ladder, the terminus re-arm,
// and the boot replay) rides the only keyed channel pi persists: the
// PROMPT TEXT. The agentd admitter appends the marker line to the
// pi-visible prompt; the idempotence oracle scans the transcript for
// the exact line — a redelivery of the SAME entry resolves onto its
// own prior write no matter what text it carries, how old the write
// is, or how many same-text entries other deliveries left around it
// (the #2257 mint window: a retry landing after the turn completed
// minted a sibling user record whenever the text-scan oracle was
// blind — the read failing, or a same-text collision outside the
// window). The diagnosis story (worklog 1357) named this seam:
// sessionstate_pi_wiring.go's messageID discard ("_ = messageID") is
// the site the keyed marker now threads.
//
// Cross-layer contract: the persisted user entry keeps the marker
// byte-intact (attribution and the oracle both read it back), while
// every TEXT-EQUALITY surface that compares a persisted entry against
// a delivery's bare text (VerifyDelivery's file scan) strips exactly
// one trailing marker line first — the API-side verifier must see an
// agentd-delivered (marker-carrying) entry as the bare text's
// delivery, never as absence: absence re-arms the outbox and re-sends,
// the #2257 duplicate class reborn one layer up.

// deliveryKeyPrefix opens the marker line; the line closes with "]".
const deliveryKeyPrefix = "[lls-delivery-id: "

// DeliveryKeyLine renders the keyed marker line for one message id
// ("" renders "" — an id-less admission carries no marker).
func DeliveryKeyLine(messageID string) string {
	if messageID == "" {
		return ""
	}
	return deliveryKeyPrefix + messageID + "]"
}

// WithDeliveryKey appends the marker line to a prompt text: the
// message the model sees ends with its delivery key, one blank line
// ahead of it. A text that already carries the exact line (a re-drive
// whose caller pre-annotated) passes through unchanged — the marker
// is never doubled.
func WithDeliveryKey(text, messageID string) string {
	line := DeliveryKeyLine(messageID)
	if line == "" || strings.Contains(text, line) {
		return text
	}
	if text == "" {
		return line
	}
	return text + "\n\n" + line
}

// stripDeliveryKeyLine removes exactly one TRAILING marker line (and
// the blank line WithDeliveryKey put ahead of it) from a persisted
// entry's text — the equality surfaces' view. A text whose marker is
// not a clean trailing line (a user quoting the marker mid-text) or
// that carries no marker passes through byte-intact.
func stripDeliveryKeyLine(text string) string {
	idx := strings.LastIndex(text, deliveryKeyPrefix)
	if idx < 0 {
		return text
	}
	rest := text[idx:]
	if !strings.HasSuffix(rest, "]") || strings.Contains(rest[:len(rest)-1], "\n") {
		return text // not a clean trailing marker line: passthrough
	}
	out := strings.TrimSuffix(text[:idx], "\n")
	out = strings.TrimSuffix(out, "\n")
	return out
}
