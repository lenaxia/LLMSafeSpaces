# Worklog: shell background output vs. the data-dir credential tripwire

Task `tsk-sappy-henna-rambles`. On 2026-12-27 a board worker
(`tsk-arctic-branch-paints`) got `permission.rejected` while reading
its own backgrounded shell output, decided its shell had been revoked,
and stopped.

## Root cause (verified)

- **Tripwire:** `pkg/agent/opencode/permissiontiers.go:213` (origin/main
  `efd7ace7d`): the #1777 floor entry `"/workspace/.local/opencode/*": "deny"`.
  `PermissionRulesV2` (main :425-434) renders every non-shell-exempt
  deny as a substring shell rule, so it became
  `{shell, "*/workspace/.local/opencode/**", deny}`, which shows up in the
  delivered `/sandbox-runtime/agent-config.json` `permissions[]`.
- **Shell output path:** in the pinned opencode v2.5.1 binary,
  `mc="shell"` and `L=Ti.join(R.data,mc,e.project.id)` with
  `MT=Ti.join(L,`${zT}.out`)` give
  `<XDG_DATA_HOME>/opencode/shell/<project-id>/sh_<id>.out`, which on
  the pod is `/workspace/.local/opencode/shell/…`. Truncated tool output
  uses `WS="tool-output"` and `join(s.data,WS)`, so it lands in
  `/workspace/.local/opencode/tool-output/tool_<id>`. Both tools'
  messages tell the agent to read these files.
- **Configurable?** No dedicated knob. The path comes from
  `Global.Path.data`, and the only lever is `XDG_DATA_HOME`, which also
  moves `auth.json` and `opencode.db`. Relocating it is not an option.
- Reproduced live in this workspace: a plain `jq … /sandbox-runtime/…`
  passes, while any command whose text contains
  `/workspace/.local/opencode/` returns `Permission denied: shell`.

## Credential files under the data dir (enumerated from the binary)

- `auth.json` is the legacy credential store (`join(i.data,"auth.json")`,
  migration `20260805200742_import_legacy_credentials`). On the pod it
  is a symlink into `/sandbox-runtime/rt`.
- `opencode*.db` (+ `-wal`/`-shm`, and the per-channel
  `opencode-<ch>.db`): 2.x keeps credentials in the `credential` table
  (`SELECT id FROM credential WHERE integration_id = …`), so the DB is a
  credential store too.
- Not credentials: `log/`, `blobs/`, `files/`, `artifacts/`,
  `snapshot/`, `worktree/`, `shell/`, `tool-output/`.

## Fix

Only the shell plane changes; the external_directory floor is
untouched. `PermissionRulesV2` now renders the shell rules in this
order (last match wins):

1. `{shell, "*", allow}`
2. `*/workspace/.local/opencode/**` deny (the carved directory deny)
3. `*/workspace/.local/opencode/shell/**` and `…/tool-output/**` allow
   (`shellCarveOuts`)
4. every other credential deny (`.ssh`, `.secrets`, `.git-credentials`,
   home `auth.json`, `rt/secrets`, `rt/auth.json`), unchanged
5. `*/workspace/.local/opencode/*auth.json*` and
   `*/workspace/.local/opencode/*opencode*.db*` deny
   (`shellCarvedCredentialFiles`). The infix `*` also catches traversal,
   e.g. `shell/../auth.json` or `cd …/shell && cat ../auth.json`.

Because steps 4 and 5 come after the carve-out allows, a carve-out path
can only reopen the bare directory deny. No credential guard is
weakened.

I chose a carve-out over narrowing the directory deny to named files:
with narrowing, anything opencode adds to the data dir later would be
shell-readable by default. With the carve-out, unknown files stay
denied.

**Remaining gap (documented, not fixed):** a single command that names
a carve-out path and a non-credential data-dir file (for example
`log/opencode.log`) is allowed. Credential files are still denied in
that case. As before, this is a best-effort string gate; file
permissions and the external_directory plane are the real boundary.

## User-visible effect

- Agents can `cat`/`tail`/`grep` the `sh_*.out` and `tool_*` files the
  shell and truncation messages point them to. The false "shell
  revoked" stops go away.
- Reading `auth.json`, `opencode.db*`, logs, or any other data-dir file
  through shell is still denied, as are all other credential paths.
- File tools (read/glob) are unchanged: the external_directory
  `/workspace/.local/opencode/*` deny still applies wherever that plane
  governs.
- Takes effect after agent-config re-delivery (a new or restarted pod).

## Evidence

- Unit (`permissiontiers_shelloutput_test.go`):
  - background-output and tool-output reads are allowed;
  - `auth.json`, `opencode.db`, `-wal`, `-shm`, and `opencode-<ch>.db`
    are denied, along with the rest of the data dir and every other
    credential path, both on their own and together with a carve-out
    path or traversal;
  - a structural pin checks that every other credential deny renders
    after the carve-outs;
  - the carve-outs exist only on the shell plane;
  - the carve-out does not render when its deny is absent;
  - shell-exempt tier behavior is unchanged.
  `TestPermissionRulesV2_ShellRendersNoSystemDirDenies` was updated:
  beyond the catch-all, the only shell allows are the carve-outs.
- Live (`TestPermissionTier_LiveShellOutputCarveOut`, pinned v2.5.1,
  pod-qualified):
  - with the fix, `cat …/shell/<probe>/sh_probe.out` runs and returns
    the probe content. `auth.json` alone, `auth.json` next to the
    probe, and `shell/../../opencode.db` all give
    `Permission denied: shell` (the probe names are nonexistent, so a
    regression could not leak a credential);
  - with origin/main's render, the same leg fails because the probe
    read itself is `Permission denied: shell`.
- `go test ./pkg/agent/opencode/` passes, and so does
  `-tags=integration -run TestPermissionTier` (118s).
