// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build !integration

package questioncallback

// tagoff_skip_test.go — the tag-off lane's LOUD typed skip: the
// question/callback lifecycle suite drives the real board.Service over
// real PostgreSQL (the PG board lane — the invariants under test ARE
// Postgres arbitration: server-side stage-machine writes, the
// wait-freeze predicates, the slot gate) and composes the adapters'
// scripted worlds, all under the `integration` build tag (the
// cross-package shared-harness convention). A build that excludes it
// must name that fact, never sit silent-green (the same loud-skip
// semantics the credential-absent lanes carry: a SKIP is never a pass
// that hides a lane).

import "testing"

func TestQuestionCallbackTagOffLoudSkip(t *testing.T) {
	t.Skip("question/callback lifecycle suite: build tag 'integration' absent — the PG board lane and the adapters' scripted doubles are excluded. Run: go test -tags integration ./tests/harness/questioncallback/ (TEST_DATABASE_URL set)")
}
