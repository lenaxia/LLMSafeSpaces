// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package app

// board_spawner_title_test.go — tsk-spurious-wagon-types: a board
// worker's session is TITLED AT CREATION (the story's short id + title)
// instead of waiting on harness title generation. The 2026-12-26
// raw-stone-80 sidebar showed "New chat" for all seven board workers:
// the spawn dispatched session "new" with no title, so the harness
// minted an untitled session (and on the 2.x seam the explicit "" also
// disarmed the binary's own auto-title). An explicit create title is
// also what the pinned 2.x binary preserves across the first exchange
// (session_title_integration_test.go's second half).

import (
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/pkg/board"
)

func TestBoardSpawnRequest_CarriesWorkerSessionTitle(t *testing.T) {
	c := a8ImplementerClaim()
	c.ShortID = "tsk-spurious-wagon-types"
	c.Task.Title = "Fix missing session titles"
	spec := decodeSpecMap(t, boardSpawnRequest(c))
	require.Equal(t, "tsk-spurious-wagon-types Fix missing session titles", spec["title"],
		"the worker session is created titled: '<short id> <story title>'")

	// The A8 degraded retry is the same worker — same title.
	retry := decodeSpecMap(t, boardSpawnRequestPersonalessRetry(c))
	require.Equal(t, "tsk-spurious-wagon-types Fix missing session titles", retry["title"])

	// The review lane's session is a distinct session on the same story:
	// the title says so (the sidebar must tell worker and reviewer apart).
	rv := a8PersonaClaim() // in_review
	rv.ShortID = "tsk-spurious-wagon-types"
	rv.Task.Title = "Fix missing session titles"
	require.Equal(t, "tsk-spurious-wagon-types review: Fix missing session titles",
		decodeSpecMap(t, boardSpawnRequest(rv))["title"])
}

func TestBoardWorkerSessionTitle_Fallbacks(t *testing.T) {
	// No story title (a claim whose task row was not joined): the short id
	// alone still names the worker.
	c := a8ImplementerClaim()
	c.ShortID = "tsk-alpha"
	c.Task = nil
	require.Equal(t, "tsk-alpha", boardWorkerSessionTitle(c))

	// No short id: the task id (never an empty title — empty re-opens
	// the untitled "New chat" row).
	c = &board.Claim{TaskID: "3eec1981-b775-4934-bd52-90e9baca03da", Stage: board.StageInProgress}
	require.Equal(t, "3eec1981-b775-4934-bd52-90e9baca03da", boardWorkerSessionTitle(c))

	// Whitespace in the story title collapses (a multi-line title must
	// not render as a multi-line sidebar row).
	c = a8ImplementerClaim()
	c.ShortID = "tsk-beta"
	c.Task.Title = "  line one\n\tline two  "
	require.Equal(t, "tsk-beta line one line two", boardWorkerSessionTitle(c))

	// Bounded at the platform's 200-rune session-title cap, rune-safe.
	c.Task.Title = strings.Repeat("é", 400)
	got := boardWorkerSessionTitle(c)
	require.True(t, utf8.ValidString(got))
	require.Equal(t, 200, utf8.RuneCountInString(got))
}
