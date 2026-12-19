// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build !integration

package sendsettle

// tagoff_skip_test.go — the tag-off lane's LOUD typed skip: the
// send-settle totality suite compiles against the adapters' exported
// scripted doubles, which ride the `integration` build tag (the
// cross-package shared-harness convention — pkg/agent/opencode's
// integration_harness.go precedent). A build that excludes the doubles
// must name that fact, never sit silent-green (the same loud-skip
// semantics the credential-absent lanes carry: a SKIP is never a pass
// that hides a lane).

import "testing"

func TestSendSettleTagOffLoudSkip(t *testing.T) {
	t.Skip("send-settle totality suite: build tag 'integration' absent — the contract doubles are excluded. Run: go test -tags integration ./tests/harness/sendsettle/")
}
