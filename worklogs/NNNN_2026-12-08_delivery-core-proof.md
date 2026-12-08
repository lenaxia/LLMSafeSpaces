# Worklog: the third-consumer proof — a new harness embeds the delivery core (tsk-spatial-plaza-feels)

**Date:** 2026-12-08
**Related:** #2252 (the extraction epic — this is its payoff story) · design 0075 (§4.3 the embedding contract, §6 story 5 — `design/0075_2026-12-08_harness-neutral-delivery.md`) · #2245 (env-class pi delivery, r1–r4) · #2226 (file-class pi delivery) · #1165 · design 0057 (US-70.1) · design 0051 §D1
**Task:** tsk-spatial-plaza-feels (delivery-core-extraction board, "The third-consumer proof: a new harness embeds without re-implementing")
**Branch:** `delivery-core/proof`, stacked from `delivery-core/pi` @ 54ea55ddc (the pi migration's reviewed head — remote-verified; single tree, serial stories)

---

## What this lane did

The epic's payoff, per #2252's thesis: **prove a NEW consumer gets full delivery by embedding, not re-implementation.** Landed `cmd/workspace-agentd/third_harness_proof_test.go` — the third-harness consumer: `thirdHarness`, a minimal test-only supervisor for a hypothetical THIRD harness (neither opencode's `managedProcAdapter` nor pi's `piSupervisor`), built ONLY from the core's public embedding contract and asserted end-to-end against a fake sidecar user mux. No production code changed; the story is the proof, its fixtures, and its documentation.

### The consumer's ENTIRE delivery surface (the proof's subject)

| Line | What it is |
|---|---|
| 3 constructor calls | `newSpawnEnvPuller(spawnEnvPullAddr(), supervisorSpawnCredential())` · `newSpawnFilesPuller(...)` · `fileDeliveryFromEnv()` — the §D1 puller pair and the uid-owned applier, through their REAL env-driven constructors (the test wires the exec-level env seams: pull addr, §D1 credential, budgets, delivery roots, ledger — the production construction path, not a test shortcut) |
| the Config literal | `delivery.New(Config{EnvPuller, FilesPuller, Delivery, PullCtx, BoundaryDropKeys: ["OPENCODE_SERVER_PASSWORD"], LogWarn})` — the §5.5 declaration (this child has no HTTP surface) + the transition-log seam rendered into the harness's own log |
| 3 hook calls | `boot()` → `core.AtBoot()` · `spawnChild()` → `core.BeforeChildSpawn()` then the one line · `resync()` → `core.OnResync()` |
| 2 socket forwards | `push()` → `core.SetSpawnEnv` · `state()` → `core.StateReport` |
| **ONE implemented line** | `child := append(append([]string{}, parent...), h.core.EnvProvider()(parent)...)` — where the provider's effective pairs land in the child exec (the same site-shape `piChildCmd` and `composeChild` carry) |

That is everything. A fourth harness copies exactly this shape and owns zero delivery semantics — which is the thesis, now executable: **the #2226/#2245 bug class (translation drift between hand-rolled twins) cannot exist for an embedding consumer, because there is no second copy to drift.**

### The end-to-end chain under proof

fake sidecar user mux (`fakeThirdSidecar`: ONE server, BOTH `/v1/spawn-env` + `/v1/spawn-files`, the §D1 Basic gate, MOVING staged state — the `serveSpawnEnv`/`serveSpawnFiles`/scripted-serve idiom, plus an endpoint request-order log and a fail flag) → the REAL `spawnEnvPuller` (bounded wait, §D1 credential, reason taxonomy) → `pkg/agentd/delivery.Core` → the REAL `fileDelivery` applier (roots + ledger + sshDir + config.d) → files on disk owned by this uid, surfaced through the init-fs symlink farm — then `EnvProvider()` → the fake child's recorded env blocks.

### The pin set (five, all in `third_harness_proof_test.go`)

- **`TestThirdHarness_BootAndChildBuildsDeliverEndToEnd`** — the headline: the boot FILES pass lands the staged manifest **uid-owned** (stat `Stat_t.Uid == os.Getuid()`, mode contract, staged bytes identical, through the `~/.ssh`/`~/.git-credentials` symlinks, `config.d` materializing, the `Include config.d/*` line); no env pull at boot (the r1 docs-truth, pinned via the request-order log); every child build re-pulls BOTH endpoints **files-then-env** (§5.1's ruling, pinned through the REAL HTTP chain); the env pairs reach the fake child builds with **parent-wins** (r1 — the shadowed pair drops from delivery AND rev) and the **boundary drop** (r4 — the user-bound `OPENCODE_SERVER_PASSWORD` pair never reaches the child); `SpawnedRev` is **derived** — the anchor prefix rides the served rev, the content hash recomputed over the delta that actually landed (r2 — the deliberately-wrong served claim `SERVED-CLAIM-NEVER-TRUSTED` never surfaces); a re-stage serves the NEXT build live (r0 — the provider reads per build); `FilesRev` = the anchored applied rev (I4).
- **`TestThirdHarness_RevocationLandsQuietlyAndUserFilesSurvive`** — I12 + r3 + §3.6 through the embedding: the empty re-stage is a REVOCATION — the next build composes nothing and records the **derived EMPTY rev over the NEW anchor** (r3), quiet (never a degrade); the delivered files are removed through the symlink farm; a **user-owned file in the same directory SURVIVES** (ledger-scoped reset, never directory-scoped).
- **`TestThirdHarness_DeadMuxDegradesLoudlyAndKeepsLastGood`** — the typed-degrade latches (I10/I13) through the embedding — the silent-loss class is what let BOTH issues ship: a dead mux never blocks the child build (never-block-spawn), both families degrade LOUDLY with typed reasons, the last-good delta still composes + the files stay on disk, the transition log fires ONCE per family (reason-change-only), and the next healthy pull heals both latches.
- **`TestThirdHarness_SetSpawnEnvPushAppliesAtNextSpawn`** — the legacy push contract: a `SetSpawnEnv` push (pinned while the mux is dead — a live pull would supersede at once, exactly the contract) becomes the last-good set, **applies at the next spawn**, fabricates no rev (the reported rev stays the last build's; the push-build's derived rev rides the LAST PULL's anchor), and the next pull supersedes it (I3).
- **`TestThirdHarness_OnResyncReappliesFilesWithoutTouchingChildren`** — the `refresh_files` path: re-pull + re-apply WITHOUT a child build and WITHOUT an env pull (pinned via the request-order log), returning the anchored applied rev + the typed reason slot; the rotation lands and the dropped entries are revoked (ledger−manifest).

### THE REGRESSION CLAIM — this pin set would have caught BOTH #2226 AND #2245 before they shipped

- **#2226 (file-class pi gap)**: the pi supervisor shipped with NO file-delivery wiring — the sidecar staged SSH keys and git-credentials while `~/.ssh` stayed empty and `~/.git-credentials` dangled for months, **with every pin green** because no pin exercised a harness's file wiring end-to-end from a fresh embedding. The proof's headline pin + the revocation + resync pins assert exactly that wiring through a consumer owning no file-delivery code: a harness that stops calling the hooks (or a core whose file chain regresses) leaves the disk empty and fails here — **silently on the state surface, loudly on the pin**, which is the point: #2226 was silent precisely because nothing watched the disk.
- **#2245 (env-class pi gap + r1–r4)**: the env twin was a hand-translation that first served NO env at all (GH_TOKEN/AGENTIC_ACTOR_CODER_APPID served at the endpoint, never delivered), then needed four review rounds to recover semantics the copy had silently dropped: parent-wins (r1), the derived rev (r2 — the copy trusted the served rev), the revocation build's rev recompute (r3), and the boundary drop mirroring into the rev (r4). The proof pins every one of those semantics THROUGH a fresh embedding that implements none of them — a fourth consumer (or a core refactor) that loses any one fails the proof without a per-arm pin rewrite.

**Mutation evidence (born-RED, measured on this branch):**

| Mutation | Result |
|---|---|
| M1 — the harness drops its hook calls (`AtBoot`/`BeforeChildSpawn` never invoked) | `BootAndChildBuilds`, `RevocationLands`, `DeadMuxDegrades`, `SetSpawnEnvPush` FAIL (`OnResync` stays green — correct: it drives the resync path directly) |
| M2 — the harness wires NO file family (nil `FilesPuller`/`Delivery` — #2226's exact silent shape: no pulls, no latch, nothing on disk) | `BootAndChildBuilds`, `RevocationLands`, `DeadMuxDegrades`, `OnResync` FAIL — the disk assertions catch it, NOT the state surface (the silent class, made loud by the pin) |
| M3 — the harness wires NO env family (nil `EnvPuller` — #2245's exact shape) | `BootAndChildBuilds`, `RevocationLands`, `DeadMuxDegrades`, `SetSpawnEnvPush` FAIL |
| M4 — the CORE loses the r4 boundary-drop loop (`BoundaryDropKeys` ignored) | `BootAndChildBuilds` FAILS — the proof guards the core's semantics, not just the harness's wiring (the core's own r4 pin fails in parity) |

### The placement ruling (the one adaptation of the charter's "in the delivery package's tests")

The charter and design 0075 §6 story 5 say "the third-harness consumer in the core's tests" / "a fake 'third harness' in the delivery package's tests". The end-to-end form the payoff demands — REAL `spawnEnvPuller` over REAL HTTP, REAL uid-owned `fileDelivery` writing REAL files — can only be assembled where those concrete types live: **`cmd/workspace-agentd` (package main)**, because the extraction's recorded divergence (design §4.1's alias mechanism adapted to interface seams) keeps the concrete client + applier cmd-side — the pin families construct and mutate them through package-internal fields — and package main is importable from nowhere. A delivery-package proof would have to re-implement a puller client and an applier, which is precisely the re-implementation the thesis is against, and its "files land uid-owned" pin would be circular (the test's own applier would write the files). The core's own suite already carries the interface-level embedding probe (`pkg/agentd/delivery/core_test.go`, `TestFakeHarness_EmbeddingContract` — landed in the extract story); this file is the machinery-real leg, placed beside the `serveSpawnEnv`/`serveSpawnFiles` fixtures whose style it reuses. The charter's alternative — "a small test main if the design doc called for one" — was not taken: the design did not call for one (the child is FAKE by charter — its "env landing" is the one line), and the exec-level re-exec form already covers the opencode embedding (`spawn_env_pull_exec_test.go` / `spawn_files_exec_test.go`).

## Evidence

- **Gates:** `go test ./cmd/workspace-agentd/ -count=1` — green except the two known-unrelated pre-existing `TestSupervisePiSubprocess_{GracefulShutdown,RepeatSignalExitsAtOnce}` sandbox-signal failures, **reproduced identically on the pristine delivery-core/pi base with this story's file removed** (fresh re-verification this session, 123s run). `go test ./pkg/agentd/...` green. Targeted `-race` over the proof + the #2226/#2245 pin families + the core pins green. `gofmt`/`go vet` clean.
- **No production code changed:** the diff is one NEW test file + this worklog + CHANGELOG + COORDINATE rows. `git status` clean otherwise.
- **PR:** against `main` from `delivery-core/proof` (title referencing #2252), carrying the whole stacked chain (design → extract → opencode → pi → proof) per the owner's one-PR preference; AI reviewer iterated to APPROVED — the PR URL and the final verdict are recorded below in the review-evidence section.
- **Evidence gist:** `https://paste.thekao.cloud/mike/622e61c8471a474aa9a80238652e7471` (the pin run, the mutation matrix, the gates).

## Review evidence

- PR: #2254 — `https://github.com/lenaxia/LLMSafeSpaces/pull/2254` (against main, title referencing #2252, carrying the whole stacked chain per the owner's one-PR preference).
- AI reviewer verdict: **APPROVED — round 0, head `79136cb6f`, 2026-12-08T22:28:37Z** (the code head; zero code findings — the reviewer traced every migrated body against its deleted twin, re-verified the §5 equivalence proofs, and independently re-ran two mutation claims from this worklog's table: nil `EnvPuller` fails 4/5 proof pins, the r4 boundary-loop drop fails the headline pin AND the core's own r4 pin). ONE advisory finding (`docs-truth`): the PR body's gates bullet claimed "No pin file was modified at any story" while the migration stories' documented construction-line adaptations touch 7 pin/test files (assertions byte-identical, reviewer-verified per-diff). **Remediated verbatim** per the finding's prescribed fix — a one-line PR-body rewording (description-only; the approved code head untouched), recorded in the PR thread: `https://github.com/lenaxia/LLMSafeSpaces/pull/2254#issuecomment-7533497515`.
- This commit records that verdict in-tree and therefore re-triggers the commit-pinned review protocol on the docs-only head (round 1); round 1's verdict lands in the PR thread on that head — the thread is the story's authoritative verdict record. Full CI green on the approved code head (all checks, incl. the full-suite race detector and the security scans).
