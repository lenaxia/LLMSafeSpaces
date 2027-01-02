# Worklog: opencode data-dir storage GC (snapshots, DB, outputs) + snapshot shell carve-out

Task `tsk-rainy-gondola-exhales`, 2026-12-28.

The 30 GiB workspace volume keeps filling up, and an estimated 4–5 GiB of
that is in `/workspace/.local/opencode`. Agents can't inspect that directory:
the #1777/#2574 shell tripwire denies every command that names it. That
tripwire is correct, because `auth.json` and `opencode*.db` are credential
stores.

## Findings (with sources): `pkg/ocstorage/LAYOUT.md`

- **Snapshots are keyed per project + worktree, not per session**
  (`snapshot/<projectID>/<sha1(worktree realpath)>`). On 2.5.1 they are
  never pruned. V1 used to prune them hourly with `git gc`.
  - A worktree that loses all its sessions keeps its repo forever. On this
    workspace that is every removed `wt-*` worktree.
  - Within one live worktree's repo, objects are content-addressed and shared
    by its sessions. Per-session pruning inside a repo would mean a
    live-rooted repack racing opencode's capture, so it is not done. The
    unit of reclamation is the repo, released when the worktree's last
    session goes.
- **The DB runs in WAL mode with `auto_vacuum` never set** (NONE), so it
  never shrinks after deletes.
- **`tool-output/` has its own 7-day cleanup in 2.x; `shell/` does not.**

## Decisions

1. **The DB gets an online incremental vacuum, plus a one-time offline
   conversion.**
   - The incremental vacuum is tolerated by opencode: WAL, a 5 s busy
     timeout, and no `auto_vacuum` pragma of its own, so the mode persists.
     The real-binary leg proves opencode reboots on the converted file and
     serves turns.
   - The conversion needs a whole-file VACUUM. It therefore runs only in the
     supervisor's pre-spawn window, and only when no process holds the db
     open.
   - The VACUUM is bounded by database size, free disk, and a timeout.
2. **The engine runs where the bytes are (uid 1000).**
   - That means the supervisor in sidecar mode (new control methods
     `storage_report` / `storage_gc`), or in-process in single-container
     mode.
   - The **triggers** live in the mux-serving agentd: the session tracker
     (the idle oracle), the MCP tools, and `/metrics`.
   - An offline pass cannot be expressed over the socket.
3. **There is one session-delete hook, `notifyOpencodeSessionDeleted`.**
   - It is called by `delete_session`, `session_delete_bulk` and the
     workflow delete leg (`deleteOpencodeSession`). It is debounced and
     runs a snapshot-only pass.
   - The keep-set is computed from opencode's own session table, so every
     other deletion path is covered by the next periodic pass. That
     includes the API proxy delete and the anti-entropy reaps of
     `tsk-marble-rosemary-dines` / `tsk-rich-thimble-wounds`. Any future
     reap executed through agentd calls the same hook.
4. **Project rows are not keep-roots.** The first cut kept every worktree of
   a project that still had sessions. The real-binary leg showed this pins
   removed worktrees forever, so it was dropped. Only session directories
   (and their ancestors and realpaths) keep a repo.
5. **Shell plane: `snapshot/*` is carved out.**
   - `auth.json` and `opencode*.db` stay re-denied after the allows.
   - Two hardening denies were added alongside it: `..` traversal inside the
     data dir, and repos keyed by an ancestor of the data dir (those would
     snapshot the credential stores).
   - The glob residual (`auth.js?`) is documented. It predates this change
     and is not solvable in the rule grammar.
6. **New dependency: `modernc.org/sqlite`.** It is pure Go, which agentd
   needs because it is `CGO_ENABLED=0`, FROM scratch.

## Evidence

- `go test ./pkg/ocstorage/`:
  - orphan pruning, with live repos kept;
  - the delete releasing the last session's repo;
  - fail-closed behaviour;
  - the V1 schema;
  - output age-out;
  - online deferral, the busy skip, the held-file refusal, and the offline
    conversion shrinking the db (the `incremental_vacuum` leg);
  - the report carrying no contents.
- `OPENCODE_BINARY=<v2.5.1> go test -tags=integration -run TestIntegration_RealOpencodeStorageGC ./pkg/ocstorage/`
  (also wired into CI). Observed results:
  - the layout;
  - the delete releasing the worktree's repo while the live one is kept;
  - the live db detected as held, and the offline VACUUM refused while it was;
  - `opencode.db`+wal shrinking from 14.3 MB to 1.3 MB offline;
  - opencode rebooting on the converted file and serving a turn;
  - the online incremental vacuum, 12.9 MB → 1.3 MB.
- `go test -run TestPermission ./pkg/agent/opencode/`, plus the live-engine
  leg `TestPermissionTier_LiveSnapshotCarveOut`, which was run in-pod: a
  snapshot read runs, while `auth.json`, `opencode.db-wal` and `..` traversal
  are denied by the real engine.
- `cmd/workspace-agentd`:
  - the MCP tool catalog shape and the end-to-end path through `callMCPTool`;
  - the socket round trip, including that Offline is never sent over the
    wire;
  - the loop's idle gate, delete hook and coalescing;
  - the pre-spawn VACUUM;
  - the metrics;
  - the parity gate (both harnesses wire the engine).

## Review r0 follow-up

- The offline VACUUM's size bound is now a `Config` field
  (`OfflineVacuumMaxBytes`, default 2 GiB), alongside its sibling bounds.
  The free-space demand is one helper, `offlineVacuumFreeNeeded`.
- `TestGC_OfflineConvertResourceGuards` pins `skipped_disk` (full disk, and
  one byte short of 2x+64 MiB) and `skipped_size` (one byte over the bound,
  and checked before disk). Each refusal leaves the file and `auto_vacuum`
  untouched. Exactly at both bounds the conversion runs.
- Mutations tried, all red: `>`→`>=` on the size bound; the disk demand
  weakened to 1x; the size bound reverted to the const.
