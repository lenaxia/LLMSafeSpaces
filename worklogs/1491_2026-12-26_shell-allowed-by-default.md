# Worklog: Shell allowed by default (opencode 2.x shell plane; pi pinned)

**Date:** 2026-12-26
**Session:** Owner-reported: shell commands denied inside an opencode workspace. Root-caused to the 2.x permission render; fixed so shell is allowed by default on both harnesses.
**Status:** In Progress (PR open, awaiting review)

---

## Objective

Make shell allowed by default for opencode and pi workspaces, keeping the credential-path tripwires (owner ruling: "Allow + keep cred denies").

---

## Work Completed

### Root cause (opencode)

`PermissionRulesV2` (`pkg/agent/opencode/permissiontiers.go`, since #2255 / `9a106cac4`) rendered EVERY floor entry as a substring shell rule `"*" + key + "*"`, in sorted order, with the entry's own effect. opencode 2.x matches shell rules against the raw command string (last match wins), so:

- `"/dev/*"` → `*/dev/**` deny matched any command containing `/dev/` — every `2>/dev/null` and `curl -o /dev/null` was denied. Observed live in this workspace: five commands denied with `permission.rejected`, each carrying `/dev/null`; the delivered `/sandbox-runtime/agent-config.json` carried exactly this rule.
- `"/etc/*"`, `"/var/*"`, `"/run/*"`, `"/proc/*"`, `"/sys/*"`, `"/root/*"`, `"/home/*"` had the same substring reach (`/usr/local/etc/...`, URLs with `/run/`, ...).
- Found while writing the tripwire pins: the old render also let a credential deny be BYPASSED. Allow entries sorting after a credential deny won when the command also mentioned them — `ls /tmp; cat /home/sandbox/.ssh/id_rsa` resolved allow (`*/tmp*` sorts after `*/home/sandbox/.ssh*`), and `cat /home/sandbox/.local/opencode/auth.json` resolved allow via `*/opencode/**`.

### Fix (opencode)

- The shell plane now renders `{shell, "*", allow}` first, then ONLY the floor's non-system deny entries as `*<path>*` deny tripwires. Every deny follows the catch-all, so last-match-wins makes each credential tripwire bite regardless of what else the command mentions (closes the bypass above).
- `shellExemptTierDenies` names the system-root denies (`/dev/* /etc/* /home/* /proc/* /root/* /run/* /sys/* /var/*`); they keep governing the external_directory plane, which is unchanged.
- Allow entries (floor + operator `allowedExternalDirectories`) no longer render on the shell plane — the catch-all subsumes them.

### pi

No code change needed — verified, then pinned:

- pi v1.10.0 (the pin, `runtimes/pi/Dockerfile`) source, `packages/coding-agent/src/core/settings-manager.ts`: `DEFAULT_TOOL_NAMES = ["read","bash","edit","write"]`; `resolveDefaultTools` keeps the built-ins when every entry is a `+name`/`-name` modifier. The platform render (`webAccessDefaultTools`) is `+web_search`, `+fetch_content` only → bash stays.
- pi has no permission system; agentd spawns `pi --mode rpc [--no-session] [--offline] --session-dir … [--session-id …]` — none of pi's tool-restricting flags (`--tools/-t`, `--exclude-tools/-xt`, `--no-tools/-nt`, `--no-builtin-tools/-nbt`, from `src/cli/args.ts`).

### Tests

- `pkg/agent/opencode/permissiontiers_shell_test.go` (NEW): shell allowed for ordinary commands incl. `/dev/null`, `/usr/local/etc`, `/etc/os-release`; catch-all renders first; every credential tripwire denies (incl. the two bypass shapes); no system-root substring rule renders; operator allows don't render on the shell plane; external_directory plane unchanged; the full writer path delivers the shape; `shellExemptTierDenies` ⊆ floor denies and excludes every credential deny.
- `pkg/agent/opencode/permissiontiers_integration_test.go` (live, real binary): NEW `ShellAllowsDevNullRedirect`, `ShellAllowsSystemPathMentions`, `ShellKeepsSecretsTripwire`, `ShellAllowsTypedEtcPath` (replaces `BashDeniesTypedEtcPath`, whose premise this change intentionally reverses), `ReadDeniesEtc` (the /etc deny still governs the read tool); `LiveDenySpecificBeatsAllowGlob` re-pointed from `/etc/*` (now shell-exempt) to a temp-dir deny so it still proves live last-match-wins ordering on the shell plane.
- `permissiontiers_webgrants_test.go`: `preGrantRender` now derives from the production render minus the grants (it hard-coded the old shell shape).
- `pkg/agent/pi/configwriter_shell_test.go` (NEW): a port of pi 1.10.0's resolver (+ its own semantics pins); the delivered `defaultTools` resolves to a selection containing bash; every platform entry is `+name`.
- `cmd/workspace-agentd/pi_rpc_test.go`: `TestPiChildCmdArgv_NoToolRestrictions`.

---

## Key Decisions

- **Keep credential tripwires, drop system-root shell denies** — owner ruling (asked explicitly; options were minimal `/dev/null` carve-out, this, or fully ungated shell).
- **Catch-all first, denies after** rather than per-key interleaving: the interleaved sorted order is what produced both the false denies and the bypass.
- **external_directory untouched**: the file tools keep the full floor. Live-verified on 2.5.1 that the shell plane does NOT additionally consult external_directory for typed paths (`cat /etc/passwd` runs once the shell rule is gone; the read tool is still denied `/etc/passwd`).
- **`BashDeniesTypedEtcPath` replaced, not kept**: its assertion is the behavior the owner asked to remove.

---

## Assumptions (stated + validated)

1. opencode 2.x shell matching is whole-value glob on the command string, last match wins — validated by the ported resolver tests and the live legs on the pinned 2.5.1 (`runtimes/opencode/Dockerfile` `OPENCODE_VERSION=2.5.1`; local binary `/opencode/usr/local/bin/opencode` reports v2.5.1).
2. The 2.x shell gate does not deny `/dev/null` or `/etc` paths via external_directory inference — validated live (`ShellAllowsDevNullRedirect`, `ShellAllowsTypedEtcPath` green).
3. pi keeps bash under the rendered defaultTools — validated against the pinned pi v1.10.0 source (cloned at tag `v1.10.0`).
4. No golden/fixture pins the old shell rules — `grep` for `"action": "shell"` / `*/dev/**` shapes: none.

---

## Blockers

None. Environment notes for the next session in this pod: `storage.googleapis.com` is egress-blocked, so `google.golang.org/api@v0.274.0` was served from a GitHub clone via `GOWORK=/tmp/opencode/go.work` (a `replace`, outside the repo); `/sandbox-cache` returned ENOSPC, so `GOCACHE`/`GOTMPDIR` were pointed at `/tmp/opencode`. Go 1.26.12 was built from GitHub source and `mise link`ed (dl.google.com blocked).

---

## Tests Run

- `go test -count=1 -timeout 600s ./pkg/agent/opencode/ ./pkg/agent/pi/` — ok / ok.
- `go test -count=1 -timeout 600s -run TestPiChildCmd ./cmd/workspace-agentd/` — ok.
- `OPENCODE_BINARY=/opencode/usr/local/bin/opencode go test -tags=integration -count=1 -timeout 1500s -run TestPermissionTier ./pkg/agent/opencode/` — ok (all live legs, 2.5.1).
- Born-red, both planes (production file reverted to HEAD + a stub for the new identifier): unit — 6 shell tests FAIL (`ShellAllowedByDefault`, `ShellCatchAllRendersFirst`, `ShellCredentialTripwiresHold`, `ShellRendersNoSystemDirDenies`, `ShellIgnoresOperatorAllows`, `ConfigWriter_RendersShellAllowedByDefault`); live — `ShellAllowsTypedEtcPath`, `ShellAllowsDevNullRedirect`, `ShellAllowsSystemPathMentions` FAIL. Restored → all green.
- `make repolint` — all checks passed. `gofmt -l` — clean.

### CI round: LEG 4 boot-window race (integration harness)

PR CI failed the "Origin plugin freeze pin" job at LEG 4 (`TestV2LifecycleIntegration`) on both attempts. The job log (once egress to the Actions log hosts was opened) showed the cause is unrelated to the permission change: `require.True(caps.ServerGenerationV2)` failed at `port_lifecycle_integration_test.go:182` because the binary answered `GET /api/info` with **503** during its database schema bootstrap (logged `database schema bootstrap started … completed`, 17 ms) with the version record already in the body. `waitForHealthy` (`pkg/agent/opencode/integration_harness.go`) decoded the body and never checked the status, so it returned inside that window; `Client.Capabilities` checks for 200 and classified the binary not-2.x. `ResolvedGeneration` already documents and retries this window; `waitForHealthy` did not.

Fix: `waitForHealthy` accepts `/api/info` only on 2xx + a version. Pins in `integration_harness_ready_test.go` (NEW): a fake server answering 503-with-version then 200 — `TestWaitForHealthy_IgnoresBootWindow503` FAILS on the old harness (returns at the first 503) and passes after; the 200 and 1.x `{"healthy":true}` paths stay immediate.

---

## Next Steps

- Iterate the PR's automated review to APPROVE.
- After release, confirm a fresh workspace pod's `/sandbox-runtime/agent-config.json` opens the shell plane with `{shell,*,allow}` and `echo ok 2>/dev/null` runs.

---

## Files Modified

- `pkg/agent/opencode/permissiontiers.go`
- `pkg/agent/opencode/permissiontiers_shell_test.go` (new)
- `pkg/agent/opencode/permissiontiers_integration_test.go`
- `pkg/agent/opencode/permissiontiers_webgrants_test.go`
- `pkg/agent/pi/configwriter_shell_test.go` (new)
- `cmd/workspace-agentd/pi_rpc_test.go`
- `pkg/agent/opencode/integration_harness.go`
- `pkg/agent/opencode/integration_harness_ready_test.go` (new)
- `worklogs/1491_2026-12-26_shell-allowed-by-default.md` (new)
