# The e2e-nightly (kind) lane's 2026-12-21→24 red — two classes, diagnosed from the run logs and fixed

2026-12-25 · branch `fix/e2e-nightly-red-classes-2026-12-25` · task `tsk-heavy-tourist-ambles` · worktree `/workspace/wt-e2e-nightly-red` off origin/main @ b8544d7fa

## §1 The evidence and the classification

Four consecutive e2e-nightly failures (12-21→12-24). `gh run list` +
per-step conclusions + full log pulls for all four runs:

| run | date | duration | failing step | class |
|---|---|---|---|---|
| 50875779497 | 12-21 19:02 | 5m43s | step 8 "Build and load images" | **bootstrap** |
| 51114720536 | 12-22 16:50 | 5m45s | step 8 "Build and load images" | **bootstrap** |
| 51384336140 | 12-23 16:39 | 21m36s | step 16 "Run e2e test suite" + step 20 us-70 | **test-stage** |
| 51625545452 | 12-24 16:32 | 19m12s | step 16 "Run e2e test suite" + step 20 us-70 | **test-stage** |

The short runs died in the build (before any cluster workload existed —
the failure dump's `kubectl` calls answered `namespaces
"llmsafespaces" not found`); the long runs died mid-suite. The
harness-behavior nightly (tier 2) was green ×6 in the same window, so
this is the kind/e2e lane specifically.

Context the task window did not name: the lane has been red far longer —
100 runs back (to mid-September) carry 94 failures, 6 cancelled, ZERO
successes. The 12-21→24 window is the newest segment of a long-red lane;
the triage below also accounts for the row that kept it red before and
after the window.

## §2 Class A — bootstrap (12-21, 12-22; also 12-08 48164784435, 12-17 50093414543): the gh-CLI release fetch 403s

`runtimes/base/Dockerfile` step `[3/13]`:

```
#8 0.125 curl: (22) The requested URL returned error: 403
#8 3.143 curl: (22) The requested URL returned error: 403   (×6 over ~15s)
#8 ERROR: process ... did not complete successfully: exit code: 22
```

The fetch of `https://github.com/cli/cli/releases/download/v2.74.1/gh_2.74.1_linux_amd64.tar.gz`
got HTTP 403 on every attempt of its fixed `--retry 5 --retry-delay 3
--retry-all-errors` window (~15s). GitHub's release-asset CDN
intermittently 403s hosted-runner egress IPs for minutes at a time —
the same build PASSED on 12-19/20/23/24 and failed 12-08/12-17/12-21/12-22
(intermitting with runner IP rotation). **Classification:
harness-infrastructure** → workflow/build robustness fix.

FIX: `runtimes/base/Dockerfile` — the fetch walks a bounded
exponential-backoff helper `gh_fetch` (8 attempts, delays
1,2,4,8,16,32,60,60 ≈ 3.5 min ceiling) for BOTH the tarball and the
checksums.txt, keeping the integrity contract byte-identical in spirit:
per-attempt `--fail --show-error --location --retry-all-errors`, and the
checksums.txt sha256 comparison still gates the install. Verified
first-hand in-bash (a 403/connection-refused server: attempts exhaust
loudly, FATAL, exit 1; a 200 server: single-attempt success).

The guard `local/runtime_dockerfiles_test.go`
`TestRuntimeDockerfiles_ReleaseFetchesRetry` (the 2026-09-16 mise-500
pin) was extended rather than relaxed: a fetch complies via numeric
`--retry N` OR via a `gh_fetch` call, and the helper's contract (8-attempt
loop, per-attempt `--retry-all-errors`, loud exhaustion FATAL) is itself
asserted whenever a fetch leans on it.

## §3 Class B1 — test-stage (12-23, 12-24): test.sh probed a route 2.5.1 deleted

12-23/12-24 both die first at step 16, `local/test.sh` Test 5/9:

```
==>   verifying opencode serve responds inside the workspace pod
 ! opencode /global/health unexpected response: <!doctype html>
 ✗ opencode serve did not respond healthy
```

The response is opencode's **web-app HTML catch-all** — the SPA shell.
On 12-10 (run 48436872394, opencode 1.18.35) the same probe passed:
`✓ opencode /global/health: {"healthy":true,"version":"1.18.35"}`. The
delta: **the automated bump `b051dc28a chore(runtime): opencode 2.4.5 →
2.5.1 (#2350)` merged 2026-12-23 03:01:46 -0800 (11:01:46 UTC) — the
16:39 UTC nightly was the first run against 2.5.1**. 2.x deleted the V1
`/global/health` route; unknown-route GETs are answered by the web-app
HTML catch-all (a 200 that is NOT a health verdict). The supervisor's
own client has spoken the right surface since the 2.4.5 port
(`cmd/workspace-agentd/client.go` `IsHealthy` → `isHealthyV2`: "2.x has
no /global/health"; the 2.x verdict is `GET /api/info`, 200 +
strict-decodable JSON with a non-empty version). The pin gate (#2269)
arms on the Adapter/seam surface and cannot see this script.

**Classification: product defect** — the bump outran the nightly lane's
port (the exact class the Dockerfile pin comment warns about: "the pin
cannot outrun the port"; the port existed for the Go surface but the
nightly's direct probe was outside every gate).

FIX: `local/test.sh` — the probe mirrors `IsHealthy`'s dual-stack
dispatch: `GET /api/info` first (2.x verdict: 200 + `jq -re '.version //
empty'` non-empty — an HTML shell fails the decode exactly like the
client's `decodeStrict`), V1 `GET /global/health` `{"healthy":true,...}`
kept as the mixed-fleet arm (the 1.18.35 rollback posture stays green),
the die message names both verdicts.

Ground truth behind the fix (sandbox probe of the actual opencode 2.5.1
binary, 2026-12-25): `GET /global/health` (authed or not) → 200 SPA HTML;
`GET /api/info` (authed via `OPENCODE_SERVER_PASSWORD`, basic
`opencode:<pw>`) → 200 `{"version":"2.5.1",...}`; `GET /api/model` → 200
`{"location":{...},"data":[...]}`, and a config-fed provider block
(`npm: "@ai-sdk/openai-compatible"`, `options.baseURL`, `models: {...}`)
IS admitted into `.data[]` as `{id, providerID}` — the registry side of
the contract is intact at 2.5.1. `/api/health`, `/api/global/health`,
`/api/config/providers`, `/api/global/config` all 404 at 2.5.1.

## §4 Class B2 — the long-red row underneath: us-70 AC-1b pins a contract #1575 deleted

Step 20 (us-70) died at AC-1b on 12-23 AND 12-24:

```
✗ AC-1b FAIL: ac1b-stub/stub-model-1 NOT in the model registry
  (model.available()) after 120s — the #1300 failure mode
```

Same row, same message on 11-14 (opencode 1.18.15), 12-07 (1.18.35),
12-10..12-20 (2.4.5) — pin-independent, every run, going back past the
task's window. The row's earlier assertions (XDG copy-not-symlink, the
config grep) PASS live; only the `registry_admits` poll fails.

The mechanism (`local/us-70-secret-delivery-e2e.sh` AC-1b +
`cmd/workspace-agentd/model_enricher.go`): the row creates its stub
credential with `baseURL=http://127.0.0.1:9/v1` — unreachable on
purpose — under the premise written at row birth (2026-09-09, #1301):
"the enricher's /models fetch fails and the allowlist render is the
model source". But `model_enricher.go`'s fetch-failure path is
`log.Warn(...); continue` — provider left with an EMPTY model list —
and #1575 (2026-10-06, commits 892514a07/f961fb1a5) made that the
CONTRACT, not a degrade: "no synthesis here: a live catalog that
matches nothing allowed is correctly empty; a fetch failure keeps the
degrade", and `pkg/secrets/injection.go` `applyModelAllowlist` states
why a stored list cannot substitute: "a stored model list would SUPPRESS
the pod-side fetch". From 2026-10-06 the row has asserted a deleted
behavior: fetch fails → empty models → opencode registers the provider
with NO models → `GET /api/model` can never admit `stub-model-1`.
Deterministically red on every nightly since — the lane's persistent
red underneath the window's two classes.

**Classification: product defect (stale nightly row — the lane was
never ported to the #1575 live-catalog contract).**

FIX: the row binds its stub against the REACHABLE mock upstream the
suite already deploys (`http://mock-llm.${NS}.svc/v1`), whose serve.py
gains a `GET /v1/models` handler serving the live catalog
`[mock-model-1, stub-model-1, late-model-1]` — the exact vouching shape
#1575 prescribes (the unreachable-stub rationale was a test artifact,
not a production shape: production allowlisted credentials have
reachable baseURLs, and the platform already proves the reachable shape
in `model_enricher_e2e_test.go`). The mock deployment moved from the
AC-1d section to BEFORE AC-1b so all three registry rows share it
(#1541 property preserved: the step still creates the mock-llm Service
the epic-72 drill depends on — moved WITHIN the step). AC-1c
(mid-life heal) and AC-1d (turn row) bind against the same catalog —
AC-1c's unreachable stub and AC-1d's POST-only mock would both have
died next under the same contract. Every original assertion is kept:
the XDG copy-not-symlink contract, the config grep, and the
registry-vs-lying-view distinction (#1300's actual subject).

## §5 The born-red pins (product classes get pins; infra gets the robustness fix)

- `local/e2e_health_probe_dualstack_test.go` (NEW, 3 tests): the probe
  must ask `/api/info` (the 2.x verdict, decoded strict), KEEP the V1
  arm (mixed fleet), attempt 2.x BEFORE V1, and the die must name both.
- `local/us70_ac1b_live_catalog_test.go` (NEW, 3 tests): every registry
  row's credential must bind the reachable mock-llm catalog; the
  unreachable `127.0.0.1:9` stub must not return AS CODE; the embedded
  serve.py must parse as Python, carry the `GET /models` handler, and —
  executed live against a real `python3` server — its catalog must
  vouch for every model id the rows allowlist; the mock must deploy
  BEFORE the AC-1b log line, and exactly once.

Born-red verified first-hand: with the script fixes stashed, all five
pins FAIL on the pristine origin/main scripts with messages naming the
exact cells (test.sh: "never asks GET /api/info — the 2.x health
verdict"; us-70: "row ac1b-stub must create its credential against the
reachable mock-llm catalog… the registry can never admit
stub-model-1"); with the fixes restored, all pass.

## §6 Verification

- `go test ./local/` — FULL suite green (40.3s), including the extended
  Dockerfile guard and the new pins.
- `bash -n` on both edited scripts; the embedded serve.py extracted and
  `ast.parse`d; the gh_fetch helper exercised against refusing and
  serving upstreams (loud exhaustion / single-attempt pass).
- Live opencode 2.5.1 ground truth (§3) for every route the fixes touch.
- The `registry_admits` jq shape (`.data[] | select(.providerID ==
  $p and .id == $m)`) verified against the live 2.5.1 response shape —
  unchanged, the row's assertion surface needs no edit.

## §7 Not in scope, stated honestly

- The next scheduled nightly must confirm; its verdict also covers the
  rows this window never reached (steps 17-39 skipped behind the two
  failing steps all window). The known-empty LLM creds class
  (`LLM_API_KEY` empty on every recent run; test.sh's prompt round-trip
  and the graceful-restart rows SKIP loudly on absent creds by design)
  is owner-side and unchanged by this lane.
- The 12-10-era Test-6 `HTTP 000` (session create) was the 0.44.34-era
  raw-V1-create incident (#2255's subject), since closed by the port;
  not today's surface.

## §8 Review round 1 (adopted by tsk-scenic-whistle-mines, 2026-12-27)

The originating task row is gone from the board; the coverage-audit
story S4 adopted this PR after choosing it over #2520 on first-hand
evidence (below). Changes answering the review ledger:

- **us70-f6-dead-registry-row** — the mock manifest moved verbatim into
  `deploy_mock_llm` (`local/lib/us70-common.sh`); the catalog now also
  vouches `f6-model-1`; `local/us-70-faults-e2e.sh` F6 deploys it before
  its seam re-arm and binds `f6-stub` against
  `http://mock-llm.${NS}.svc/v1`. `create_stub_credential`'s BASEURL is
  now required (`${3:?}`), and the stale "allowlist render is the model
  source" doc comment is rewritten. Pin: `TestUS70FaultsF6StubUsesALiveCatalog`
  plus the extended `127.0.0.1:9`-as-code sweep across delivery, faults
  and the shared lib.
- **gh-fetch-behavior-unpinned** — `local/gh_fetch_behavior_test.go`
  extracts `gh_fetch` from the Dockerfile, joins continuations as the
  builder does, and runs it under `/bin/sh` against refusing and healing
  `httptest` servers with `sleep` shadowed by a recorder. It went red on
  the original helper: the backoff ran `1 2 4 8 16 32 64 60` (the
  `< 60 ? *2 : 60` test lets 32→64 through). Fixed to
  `*2 > 60 ? 60 : *2`; sequence now `1 2 4 8 16 32 60 60`.
- **testsh-header-stale-probe-doc** — header names both verdicts.
- **mock-die-misattributes-ac1d** — the rollout die now names the shared
  pre-AC-1b / pre-F6 catalog stage.

### Why this PR and not #2520 (the AC-1b decision, #2519)

Live opencode **2.5.1** (the current pin), run in the sandbox with the
platform's provider-block shape and `OPENCODE_SERVER_PASSWORD` auth:

| config | `GET /api/model` admits `ac1b-stub/stub-model-1` |
|---|---|
| `models: {stub-model-1}`, baseURL unreachable `127.0.0.1:9` | **yes** |
| `models: {stub-model-1}`, baseURL a live mock | **yes** |
| no `models` block, baseURL a live mock serving `/v1/models` | no |
| `models: {}`, baseURL unreachable | no |

So at 2.5.1 opencode admits config-declared models and never fetches
`/v1/models` itself. The models block is rendered only by the platform's
enricher (`cmd/workspace-agentd/model_enricher.go`), which on fetch
failure leaves it empty (#1575, no synthesis). The row's unreachable stub
starved that render. This is #2521's diagnosis. #2520's "registry omits
config-declared models" holds for 2.4.5 at most and does not reproduce at
the current pin.
