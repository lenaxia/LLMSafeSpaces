// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

// Package ocstorage reports on and bounds the opencode data directory
// ($XDG_DATA_HOME/opencode, /workspace/.local/opencode on the pod).
//
// # Layout (pinned v2.5.1, and the V1 arm 1.18.35)
//
// Sources: the upstream tree at tag v2.5.1 (github.com/anomalyco/opencode)
// and at the V1 floor v1.18.35, cross-checked against the pinned
// v2.5.1 linux binary booted on a scratch XDG_DATA_HOME. See LAYOUT.md
// next to this file for the full table with file/line citations.
//
//   - snapshot/<projectID>/<sha1(worktree)>/ — one bare-ish git dir
//     PER PROJECT + WORKTREE, not per session (2.x:
//     packages/core/src/snapshot.ts: path.join(global.data, "snapshot",
//     location.project.id, Hash.fast(worktree)); Hash.fast is sha1 hex,
//     packages/util/src/hash.ts; V1 1.18.35 packages/opencode/src/
//     snapshot/index.ts:71 is the same key). Sessions reference trees
//     in it by ID from their message parts. 2.x packs every 10 minutes
//     and NEVER prunes (packages/core/src/git.ts: "Nothing is pruned");
//     V1 ran `git gc --prune=7.days` hourly. A worktree that no
//     session uses any more therefore keeps its repo forever.
//   - opencode.db (+ -wal, -shm) — the SQLite store, journal_mode=WAL,
//     synchronous=NORMAL, busy_timeout=5000, auto_vacuum never set (the
//     SQLite default NONE): packages/core/src/database/database.ts
//     (2.x) and the same pragmas in V1. Deleted rows leave free pages
//     that only VACUUM (or auto_vacuum=INCREMENTAL + incremental_vacuum)
//     returns to the filesystem. The 2.x credential table lives here,
//     so the DB is a credential store. V1 names a non-release channel's
//     db opencode-<channel>.db.
//   - auth.json — the legacy credential store (a symlink into
//     /sandbox-runtime/rt on the pod).
//   - shell/<projectID>/sh_<id>.out — 2.x shell tool output; removed
//     by opencode only when the process record is removed.
//   - tool-output/tool_<id> — truncated tool output; 2.x's own
//     ToolOutput.cleanup removes tool_<12 hex>… files older than 7 days.
//   - log/, repos/ and anything else — reported as their own
//     categories, never deleted by this package.
//
// # What a GC pass does
//
//   - (a) removes snapshot/<project>/<worktree> repos that no session in
//     any opencode DB maps to (the keep-set is computed from
//     session.directory, every ancestor and their realpaths — a
//     superset of the key opencode derives from the session's location;
//     the real-binary leg proves a linked worktree's session gets its
//     own repo). Fail-closed: an unreadable DB or unknown
//     schema removes nothing. Recently written repos (Grace) are kept.
//   - (b) bounds the DB: ONLINE only `PRAGMA incremental_vacuum(N)` in
//     small bounded steps, and only on a DB already in
//     auto_vacuum=INCREMENTAL. The one-time conversion (auto_vacuum=
//     INCREMENTAL + VACUUM) runs OFFLINE only — in the supervisor's
//     pre-spawn window, after the previous opencode child was reaped,
//     and only when no process holds any of the DB files open.
//   - (c) removes regular files under shell/ and tool-output/ older
//     than OutputMaxAge.
package ocstorage
