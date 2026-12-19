// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package pi

// sessionmessages.go — the EXPORTED while-down transcript reader for
// the behavior suites (tests/harness/). The per-harness translation
// rule (tests/harness/README.md) puts every byte of pi session-file
// knowledge in THIS package; the suites read the durable transcript
// through OpenSessionFile + this reader and parse their OWN marker
// vocabulary (the suites own the markers; pi owns the file shape).

import (
	"io"
)

// SessionMessageText is one persisted message's role + flattened text
// (append order — the durable transcript read).
type SessionMessageText struct {
	Role string
	Text string
}

// ReadSessionMessages extracts every persisted message entry's role +
// text from one .jsonl stream (append order). Non-message entries and
// undecodable lines are skipped (the scanSessionFile posture — the
// defensive read the VerifyDelivery path uses). Works while the child
// is down: the caller opens the file with OpenSessionFile.
func ReadSessionMessages(r io.Reader) ([]SessionMessageText, error) {
	sum, err := scanSessionFile(r)
	if err != nil {
		return nil, err
	}
	out := make([]SessionMessageText, 0, len(sum.Entries))
	for _, e := range sum.Entries {
		if e.Message == nil {
			continue
		}
		out = append(out, SessionMessageText{
			Role: e.Message.Role,
			Text: e.Message.textContent(),
		})
	}
	return out, nil
}
