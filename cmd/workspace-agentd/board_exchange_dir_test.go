// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

// board_exchange_dir_test.go — design 0070 §2.4a: the payload
// exchange dir makes the auto-cleanup contract REAL in sidecar mode.
//
// The live failure (owner report 2026-10-30): every board file-payload
// call in a sidecar-mode workspace returned cleanup_warning
// "… read-only file system" — the cleanup hook's os.Remove runs in the
// SIDECAR agentd process, whose /workspace mount is ReadOnly by design
// (0055 M2), and /platform is uid-2000-exclusive (the runtime's write
// tool cannot create files there either). No path was both
// runtime-writable and sidecar-deletable.
//
// The contract now: payload files live under /exchange (the PVC
// subPath mounted RW in BOTH containers); relative board file params
// anchor there; the cleanup hook unlinks through the same mount the
// write tool wrote — no warning. Absolute /workspace paths are
// REFUSED with a pointer at the exchange dir (the one-release
// read+warn compat arm was removed, tsk-polished-flatboat-masks).

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// boardExchangeRootOverride points the exchange + workspace roots at
// temp dirs (the var-override discipline TestBoardFileParams_
// PathAnchoring established) and restores them.
func boardExchangeRootOverride(t *testing.T) (exchange, workspace string) {
	t.Helper()
	exchange = t.TempDir()
	workspace = t.TempDir()
	origEx, origWs := boardFileExchangeRoot, boardFileWorkspaceRoot
	boardFileExchangeRoot = exchange
	boardFileWorkspaceRoot = workspace
	t.Cleanup(func() {
		boardFileExchangeRoot = origEx
		boardFileWorkspaceRoot = origWs
	})
	return exchange, workspace
}

// TestBoardFileParams_ExchangeDelete_NoWarning: the acceptance
// criterion 1 shape — a successful payload-bearing CRUD call through
// the exchange-anchored path deletes its payload file and returns NO
// cleanup_warning. In the pod this is exactly the sidecar's delete
// through the dual-rw /exchange mount (the temp dir stands in for it,
// the same stand-in discipline the anchoring tests use).
func TestBoardFileParams_ExchangeDelete_NoWarning(t *testing.T) {
	exchange, _ := boardExchangeRootOverride(t)

	payload := `{"title":"T-exchange","description":"payload lives in the exchange dir","acceptanceCriteria":[{"text":"c"}]}`
	path := boardWritePayloadFile(t, exchange, "task.json", payload)

	api, _ := newAutomationAPI(t, 200, `{"short_id":"tsk-exch0001"}`)
	setupRenameWorkspaceEnv(t, api)
	out, err := mcpAutomation(context.Background(), mcpTestPassword, "board_create_story", map[string]any{
		"epicId": "epc-bbbb2222", "bodyFile": "task.json", // RELATIVE → /exchange/task.json
		"lsp_injected_session": "ses-1",
	})
	require.NoError(t, err)

	_, statErr := os.Stat(path)
	assert.True(t, os.IsNotExist(statErr),
		"the consumed payload file is DELETED through the exchange-anchored path (the 0070 contract, finally real in sidecar mode)")
	assert.NotContains(t, out, "cleanup_warning",
		"a successful exchange-anchored call carries NO cleanup_warning — the EROFS status quo is dead")
}

// TestBoardFileParams_ExchangeDelete_AbsolutePath: the absolute-path
// spelling of the same contract — an agent may write /exchange/foo
// and submit the absolute path.
func TestBoardFileParams_ExchangeDelete_AbsolutePath(t *testing.T) {
	exchange, _ := boardExchangeRootOverride(t)

	payload := `{"title":"T-abs","description":"d","acceptanceCriteria":[{"text":"c"}]}`
	path := boardWritePayloadFile(t, exchange, "abs.json", payload)

	api, _ := newAutomationAPI(t, 200, `{"short_id":"tsk-exch0002"}`)
	setupRenameWorkspaceEnv(t, api)
	_, err := mcpAutomation(context.Background(), mcpTestPassword, "board_create_story", map[string]any{
		"epicId": "epc-bbbb2222", "bodyFile": path, // ABSOLUTE under the exchange root
		"lsp_injected_session": "ses-1",
	})
	require.NoError(t, err)
	_, statErr := os.Stat(path)
	assert.True(t, os.IsNotExist(statErr), "absolute exchange paths delete on success too")
}

// TestBoardFileParams_WorkspacePathRefused: an ABSOLUTE /workspace
// payload path (the expired one-release compat arm) is refused before
// any read or wire call, and the error names the exchange dir — on
// every payload consumer (CRUD resolver, board_validate_file, and
// send_message's messageFile through the same reader).
func TestBoardFileParams_WorkspacePathRefused(t *testing.T) {
	exchange, workspace := boardExchangeRootOverride(t)
	payload := `{"title":"T-legacy","description":"written under the workspace root","acceptanceCriteria":[{"text":"c"}]}`
	path := boardWritePayloadFile(t, workspace, "legacy.json", payload)

	t.Run("board CRUD refuses with the exchange pointer", func(t *testing.T) {
		api, rec := newAutomationAPI(t, 200, `{"short_id":"tsk-legacy01"}`)
		setupRenameWorkspaceEnv(t, api)
		_, err := mcpAutomation(context.Background(), mcpTestPassword, "board_create_story", map[string]any{
			"epicId": "epc-bbbb2222", "bodyFile": path,
			"lsp_injected_session": "ses-1",
		})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "bodyFile")
		assert.Contains(t, err.Error(), "workspace root")
		assert.Contains(t, err.Error(), "DIRECTLY under "+exchange, "the refusal names the exchange dir")
		assert.Empty(t, rec.method, "no wire call for a refused workspace path")
		assert.FileExists(t, path, "a refused file is never consumed or deleted")
	})

	t.Run("board_validate_file refuses through the same choke point", func(t *testing.T) {
		out, err := validateBoardPayloadFile("create_task", path)
		require.NoError(t, err)
		assert.Contains(t, out, "workspace root")
		assert.Contains(t, out, `"valid":false`)
	})

	t.Run("production roots: the message names /exchange", func(t *testing.T) {
		boardFileExchangeRoot, boardFileWorkspaceRoot = "/exchange", "/workspace"
		msg := refuseWorkspacePayloadPath("/workspace/task.json")
		assert.Contains(t, msg, "DIRECTLY under /exchange")
		assert.Empty(t, refuseWorkspacePayloadPath("/exchange/task.json"))
		assert.Empty(t, refuseWorkspacePayloadPath("/tmp/task.json"), "other absolute paths pass through")
		assert.Empty(t, refuseWorkspacePayloadPath("/workspacefoo/task.json"), "a sibling prefix is not under the root")
	})
}

// TestBoardFileParams_FlatContract: nested payload paths under the
// exchange root are REFUSED at read time (review r1 finding 2) — the
// write tool creates intermediate dirs 0755 (umask, no group-write),
// and an unlink's permission comes from the parent dir's write bit,
// so a nested file could be read but never auto-deleted: the exact
// silent-degradation shape the pre-fix bug report shipped with.
func TestBoardFileParams_FlatContract(t *testing.T) {
	exchange, _ := boardExchangeRootOverride(t)
	payload := `{"title":"T-nested","description":"d","acceptanceCriteria":[{"text":"c"}]}`
	require.NoError(t, os.MkdirAll(filepath.Join(exchange, "reports", "plans"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(exchange, "reports", "plans", "p1.json"), []byte(payload), 0o600))

	t.Run("nested relative refused with the flat-contract message", func(t *testing.T) {
		api, rec := newAutomationAPI(t, 200, `{}`)
		setupRenameWorkspaceEnv(t, api)
		_, err := mcpAutomation(context.Background(), mcpTestPassword, "board_create_story", map[string]any{
			"epicId": "epc-bbbb2222", "bodyFile": "reports/plans/p1.json",
			"lsp_injected_session": "ses-1",
		})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "DIRECTLY under "+exchange)
		assert.Contains(t, err.Error(), "no subdirectories")
		assert.Empty(t, rec.method, "no wire call for a refused nested path")
	})

	t.Run("nested ABSOLUTE exchange path refused too", func(t *testing.T) {
		api, _ := newAutomationAPI(t, 200, `{}`)
		setupRenameWorkspaceEnv(t, api)
		_, err := mcpAutomation(context.Background(), mcpTestPassword, "board_create_story", map[string]any{
			"epicId": "epc-bbbb2222", "bodyFile": filepath.Join(exchange, "reports", "plans", "p1.json"),
			"lsp_injected_session": "ses-1",
		})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "no subdirectories")
	})

	t.Run("board_validate_file refuses nested through the same choke point", func(t *testing.T) {
		// board_validate_file renders read failures as report FINDINGS
		// (the report shape never varies by failure class) — the pin is
		// the flat-contract message in the findings, valid=false.
		out, err := validateBoardPayloadFile("create_task", filepath.Join(exchange, "reports", "plans", "p1.json"))
		require.NoError(t, err)
		assert.Contains(t, out, "no subdirectories")
		assert.Contains(t, out, `"valid":false`)
	})

	t.Run("flat file at the exchange root passes (the contract's happy shape)", func(t *testing.T) {
		flat := boardWritePayloadFile(t, exchange, "flat.json", payload)
		api, _ := newAutomationAPI(t, 200, `{"short_id":"tsk-flat0001"}`)
		setupRenameWorkspaceEnv(t, api)
		_, err := mcpAutomation(context.Background(), mcpTestPassword, "board_create_story", map[string]any{
			"epicId": "epc-bbbb2222", "bodyFile": "flat.json",
			"lsp_injected_session": "ses-1",
		})
		require.NoError(t, err)
		_, statErr := os.Stat(flat)
		assert.True(t, os.IsNotExist(statErr), "the flat file still deletes on success")
	})
}
