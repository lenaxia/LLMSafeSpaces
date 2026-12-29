# The opencode data directory: layout, growth, and what the storage GC may touch

`$XDG_DATA_HOME/opencode`, which is `/workspace/.local/opencode` on the pod
(`managed_process.go` `opencodeChildEnv` defaults `XDG_DATA_HOME=/workspace/.local`).
Task `tsk-rainy-gondola-exhales`.

Sources:

- **2.x:** upstream `github.com/anomalyco/opencode` at tag **v2.5.1** (the
  `runtimes/opencode/Dockerfile` pin).
- **V1:** the same repository at **v1.18.35** (the frozen V1 floor CI still
  fetches).
- **Binary:** the pinned v2.5.1 linux binary, both its embedded strings and
  live boots on a scratch `XDG_DATA_HOME`. The real-binary leg
  `pkg/ocstorage/integration_test.go` re-proves the layout on every 2.x CI
  run.

## Layout

| Path | What it is | Keying / growth | Source |
|---|---|---|---|
| `snapshot/<projectID>/<sha1(worktree)>/` | A git dir per **project + worktree**, not per session. It uses `objects/info/alternates` into the source repo, and has its own `index` and packs. Sessions refer to trees in it by ID from their message parts. | `Hash.fast` is the sha1 hex of the worktree **realpath**. 2.x packs every 10 min and **never prunes**, so a worktree no session uses keeps its repo forever. V1 ran `git gc --prune=7.days` hourly. | 2.x `packages/core/src/snapshot.ts:108` (`path.join(global.data, "snapshot", location.project.id, Hash.fast(worktree))`), `:135-137` (packWhenDue, 10 min); `packages/util/src/hash.ts` (sha1); `packages/core/src/git.ts:1189-1193` ("Nothing is pruned"). V1 `packages/opencode/src/snapshot/index.ts:71` (same key), `:23`/`:305`/`:763` (gc --prune=7.days, hourly). Live: a linked worktree's session gets its own repo `sha1(<wt realpath>)` (integration leg). |
| `opencode.db`, `opencode.db-wal`, `opencode.db-shm` | The SQLite store: sessions (`session_v2` on 2.x, `session` on V1, both with `project_id` and `directory`), messages, parts, blobs, and the 2.x `credential` table. | `journal_mode=WAL`, `synchronous=NORMAL`, `busy_timeout=5000`, `cache_size=-64000`, `foreign_keys=ON`. `auto_vacuum` is **never set** (SQLite default NONE), so deleted rows become free pages and the file never shrinks. | 2.x `packages/core/src/database/database.ts:42-46`; V1 `packages/core/src/database/database.ts:27-32` (+ `wal_checkpoint(PASSIVE)` at open). Live boot: `PRAGMA auto_vacuum` → 0. |
| `opencode-<channel>.db` | V1 non-release channels (`latest`/`beta`/`prod` use `opencode.db`). | Same as the row above. | V1 `database.ts:43-55`. |
| `opencode-next.db` | The 2.x V1-migration source path. | Same as the row above. | 2.x `packages/core/src/database/v1-migration.bun.ts:802`. |
| `auth.json` | The legacy credential store. On the pod it is a symlink into `/sandbox-runtime/rt`. | n/a | `pkg/agent/opencode/permissiontiers.go` (`shellCarvedCredentialFiles`), binary `join(i.data,"auth.json")`. |
| `shell/<projectID>/sh_<id>.out` | 2.x shell tool output, which the tool tells the agent to read. | One file per command. It is removed only on some process-record removals. | Binary `mc="shell"`, `U.process.output.removeFile()`. |
| `tool-output/tool_<id>` | Truncated tool output. | 2.x's own `ToolOutput.cleanup` removes `tool_<12 hex>…` files older than 7 days. | Binary `NR=Hg(7),WS="tool-output"`, `HS … /^tool_[0-9a-f]{12}/`. |
| `log/opencode*.log` | The server log. | Reported only. | Binary `I.join(Kd.log,"opencode.log")`. |
| `repos/`, anything else | Observed on a v2.5.1 boot (`repos/`). Not attributed. | Reported as `other`, never deleted. | Live boot listing. |

## What the GC does (`pkg/ocstorage`; agentd wiring in `cmd/workspace-agentd/opencode_storage.go`)

**(a) Snapshots.** A repo is removed when no session in any `opencode*.db`
maps to it.

- The keep-set is sha1 of every session `directory`, every ancestor of it,
  and their realpaths. That is a superset of opencode's key: its key is the
  git toplevel realpath of the session location.
- Project rows (`project.worktree`, `worktree`, `sandboxes`) are **not**
  keep-roots. If they were, one live session would pin every removed
  worktree of the same repository forever.
- It fails closed: with no DB, an unreadable DB, or an unknown schema,
  nothing is removed.
- A 10-minute write grace protects a repo a session is capturing into.
- The keep-set is re-read right before each deletion.

**(b) The database.**

- Online, the GC only runs `PRAGMA incremental_vacuum(2048)` steps (8 MiB
  each, at most 64 per pass), and only on a file already in
  `auto_vacuum=INCREMENTAL`.
- Each step is an ordinary short write transaction. Opencode tolerates it:
  the integration leg runs it against a running opencode, which then
  serves a turn normally. Opencode's `busy_timeout=5000` covers the brief write
  lock.
- The one-time conversion (`auto_vacuum=INCREMENTAL` + `VACUUM`) rewrites the
  whole file. It therefore runs **only offline**: in the opencode
  supervisor's pre-spawn window, after the previous child was reaped and
  before the next is built.
- Even there, it is refused when any process holds the db, `-wal` or `-shm`
  open (a `/proc/*/fd` scan that fails closed). It is also bounded by
  database size (2 GiB), free disk (2x plus 64 MiB), and a 45 s timeout. An
  interrupted VACUUM rolls back.
- Opencode reopens the converted file without complaint. It never sets
  `auto_vacuum`, so the mode persists in the header. The integration leg
  reboots opencode on the converted file and runs a turn.

**(c) Outputs.** Regular files under `shell/` and `tool-output/` older than
`AGENTD_OPENCODE_OUTPUT_MAX_AGE_DAYS` (default 7) are removed.
Directories and symlinks are never removed.

**Never touched:** `auth.json`, session or message rows (the GC only
reads `directory` and counts), `log/`, `repos/`, and unknown entries.

## Shell permission plane

`snapshot/*` joins `shell/*` and `tool-output/*` as a shell-plane carve-out
under the #1777 data-dir tripwire. These stay denied by name **after** the
allows, so the last match wins:

- `auth.json` and `opencode*.db` (which also covers `-wal`/`-shm`);
- any `..` traversal inside the data dir;
- the snapshot repos keyed by an ancestor of the data dir. A repo rooted at
  `/`, `/workspace` or `/workspace/.local` would snapshot the credential
  stores themselves.

Residual (unchanged since #2574): glob characters in a credential name
(`auth.js?`) cannot be matched literally by the rule grammar. The
`external_directory` plane and the file modes remain the load-bearing
boundary.
