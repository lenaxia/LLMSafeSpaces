# Worklog: gitleaks pre-commit → staged diff; full-history triage + CI job

Task `tsk-tender-tabby-loses`. The 2026-12-29 workspace image installs
`gitleaks`, so the pre-commit gate (`make gitleaks`) stopped printing
"skipped — not installed" and started running `gitleaks detect` — a
**full-history** walk (8255 commits, ~5-8 min) that reported 14 findings
and blocked every commit. `protect --staged` on a normal diff: 0.

## Triage (rule / path / commit only — no values)

All 14 are false positives; no real credential was found.

| # | rule | path | commit(s) | class |
|---|------|------|-----------|-------|
| 3 | generic-api-key | api/internal/handlers/{terminal_origin,preview_origin,dev_preview}_test.go | 528f7be8, 71f514b3, 2d5906a5 | RFC 6455 sample `Sec-WebSocket-Key` |
| 2 | generic-api-key | api/internal/imagefactory/contracttest/{world_test.go,testdata/dispatch_body.golden.json} | 86bf2403 | synthetic fixed callback token (already documented for githubrunner golden) |
| 3 | generic-api-key | sdks/canary/{go,python,typescript} s-board-crud scenario | fd9b58e2 | hand-made idempotency requestId UUID |
| 2 | generic-api-key | local/us72_flip_drill_test.go | 0adc0b7e, 924493c9 | planted `sk-US7x-CANARY-*` drill needle |
| 3 | generic-api-key | local/e2e_smoke_repo_wide_test.go | e7cce3db, 0956cbd1, 4076673f | value is a `us-70-*.sh` script filename |
| 1 | private-key | api/internal/handlers/imagefactory_dispatcher_test.go | be9eb01f | generated RSA test key, sha256-identical to the one already allowlisted at its post-move path githubrunner/dispatch_test.go; appears in no non-test file in any commit |

Allowlist: five anchored exact-value/shape regexes plus one path entry
(the pre-move path, which no longer exists in the tree), each with a
rationale comment in `.gitleaks.toml`. Each flagged commit was re-scanned
individually with the new config: 0 findings.

### Review r0: 2 more findings under CI's pinned gitleaks 8.21.2

The reviewer found that CI's pinned 8.21.2, scanning every ref
(`fetch-depth: 0`), reports 2 findings that the workspace gitleaks does not:

| # | rule | path | commit | class |
|---|------|------|--------|-------|
| 2 | private-key | api/internal/app/imagefactory_provider_chart_test.go:127,174 | e86a292bb (only on stale branch `feat/if-s3-github-runner`) | PEM markers around the literal body `fixture`; no key material |

Fixed with an anchored exact-value regex. I did not add a path entry
because the file is still in the tree, and a path entry would also hide
any real key added to it later. Validation:
- `gitleaks-8.21.2 detect --log-opts=--all` (8904 commits): no leaks found.
- Workspace gitleaks, same scope: no leaks found.
- 8.21.2 `--no-git` tree scan: no leaks found.
- Negative control: a real generated RSA key in a file with the same name
  is still reported (1 leak).

## Hook / CI

- `make gitleaks` → `gitleaks protect --staged` (pre-commit; seconds).
- `make gitleaks-tree` → `--no-git` working-tree scan (the PR gate;
  `security-scan` now uses it, mirroring CI).
- `make gitleaks-history` → full commit-graph scan.
- `security-scan.yml`: new `gitleaks-history` job (fetch-depth 0) on push
  to main, the daily schedule and dispatch — there was no history scan
  in CI before (the PR job is `--no-git`).
