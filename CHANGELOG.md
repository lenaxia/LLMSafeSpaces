# Changelog

All notable changes to LLMSafeSpaces are documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/),
and this project adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [Unreleased]
### Fixed — the ~1h secrets-apply retry loop on pi: one cross-uid-unreplaceable config file starved the whole batch (2026-12-13 orchestrator-incident, tsk-leisure-railroad-sings)


- **The incident:** `/pi-agent` is a world-writable, sticky-bit emptyDir shared RW by the sidecar (uid 2000, the AgentConfigWriter) and the workspace container (uid 1000, the harness + user). POSIX sticky rules grant unlink/rename only to the file or dir owner, so a uid-1000-owned `settings.json` (hand-written during model triage) was un-replaceable by the uid-2000 writer — and because the render was batch-atomic (first per-entry error failed the whole render with source rollback, the batch 500'd), the App credential key rotation starved behind it for an hour in the resync retry loop with nothing but a raw EPERM string anywhere. The opencode leg never had the class (`/agentd-config` is sidecar-RW / workspace-RO — integrity by mount, US-4b); the pi leg's flat shared dir was the asymmetry.
- **Layer 1, symlink delivery (harness-agnostic):** the render target MOVES to a sidecar-owned dir (`LLMSAFESPACES_AGENT_CONFIG_TARGET_DIR`, controller-wired on the pi sidecar to `/sandbox-runtime/agent-config/pi`, 0750 + the shared gid 1000); the harness config paths become boot-created symlinks to the targets (`pkg/agent/configdelivery` Store — established once at the sidecar's boot, re-checked per batch apply), and **Apply writes ONLY the targets** — it never unlinks, renames, or creates inside the user-writable harness dir, so cross-uid unlink contention becomes structurally impossible for any harness (the opencode writer gets the same `WithConfigStore` mechanism; its production topology keeps the mount-integrity shape). Pre-existing real files at link paths (flat-layout residue, hostile/hand-written files) are quarantined + replaced loudly, with construction-time reads preserving the user's content contribution to the next render.
- **Layer 2, per-file fail-soft with loud conflicts:** every writable entry applies; a refused/failed entry folds into a typed `ConfigFileConflict` (`cross_uid_unreplaceable` | `write_failed`) and `Apply` returns `*ConfigApplyError` (`ErrConfigEntryConflict`) with the sources kept (the retry must re-render the same intent), and the batch pipeline treats it like the materializer's `ErrPartialFailure` — the other entries' state holds, the response carries the structured `conflicts` array, the rev anchor stays unset. Every conflict surfaces on healthz (a warning line per record, relayed into the AgentHealthy condition message) AND the Workspace CRD's `secretsDelivery.configConflicts[]` (file, original path, reason, quarantine destination) — silence was the pre-fix behavior and is pinned red.
- **Layer 3, cross-uid quarantine escalation:** on a typed cross-uid conflict the writer NEVER self-serves a rename it is not POSIX-entitled to — it escalates to the uid-1000 supervisor side (the new control-socket `agent_config_quarantine` method, served by both supervisor arms; an in-process rename in single-container mode), which quarantines the foreign file into `.agentd-quarantine/` (same-dir atomic rename, ownership and mode preserved, surfaced with the original path) so the entry retry lands the platform-owned file. The two uids cooperate instead of deadlocking; at sidecar boot (supervisor not yet up) the conflict persists loudly and the batch's ensure-before-Apply converges it on the first resync.
- **Pins (class-level, parametrized across BOTH harness writers — the cross-uid contention class, not a pi quirk):** the apply-never-touches-the-user-writable-harness-dir pin (harness dir read-only to the writer; Apply still lands — born-red on the flat writers), the hostile-file-at-link-path pin (detected, quarantined via the uid-1000 escalation with the user's bytes preserved, platform file lands — born-red pre-fix), and the App-key starvation pin (the poisoned settings.json never blocks auth.json/models.json; the conflict is typed and surfaced on healthz + the CRD, never silent). Pipeline pins: the resync/apply response carries the structured conflicts while the other batch entries deliver; the control-socket round-trip + supervisor quarantine helper; the controller CRD mirror; the pi sidecar env arming. The pre-fix starvation shape was verified empirically on pristine main (the whole render fails, auth.json never lands) before inverting the pins.

### Added — the #2305 demo assets: the GIF + stills that make suspend/resume visible (tsk-slick-drifter-sweeps)

- `docs/assets/demo.gif` (~24s, 1280x800, 3.6MB) — the product's thesis as a loop: a chat exchange with a visible streaming assistant reply, the workspace **suspended mid-turn** (the banner over the frozen conversation), **resumed**, and the session history intact — both turns, the tool badge, the live composer. Plus `demo-chat.png` / `demo-suspended.png` / `demo-resumed.png` (the stills at the three beats) and a `README.md` manifest stating what each asset shows, the exact reproduction command, and the honest scope: **the UI is the product, the data is illustrative — the API is stubbed at the browser boundary; this is not a live-cluster capture.** The assets live under `docs/assets/` deliberately: `docs/**` changes redeploy the MkDocs site, so the same files serve the README embed (the sibling story) and the docs site at `/assets/…`.
- `scripts/capture-demo-assets.sh` — the one-command capture: honors `BASE_URL` (capture an already-running deployment — reachability-probed, dies loudly, NEVER starts the dev stack) and otherwise starts the dev stack itself (`npm ci` when needed, the Vite dev server via the new capture config). Drives `frontend/tests/e2e/demo-capture.spec.ts` at human pace under `frontend/playwright.capture.config.ts` (the repo's ONLY video-on Playwright config, `workers: 1`), auto-trims the dev-server cold-start blank lead (uniform-frame detection via `negate,blackframe` — robust in dark mode; the all-blank die fires BEFORE any conversion, and the trim guards on the trailing CONTENT run, so the documented ~61s cold-lead-over-22s-of-content shape still trims), converts with the two-pass palette idiom (`palettegen=stats_mode=diff` + `paletteuse=bayer`), and ENFORCES the budget: <8MB, 18–35s, width ≤1280, all three stills present. A `VIDEO_IN` knob re-encodes an existing recording (GIF tuning without a re-capture).
- `scripts/capture_demo_assets_script_test.go` — 10 pins (the repo's script-test pattern): bash syntax, the script's contract fragments (BASE_URL knob + probe + loud die, npm ci guard, the capture run's env passthrough, the trim + both palette passes, the budget gates), the capture config's video-on/no-webServer-when-BASE_URL contract (an INVERTED conditional reddens it), the spec's flow pins (suspend/activate driven and counted, the post-resume verdict asserting BOTH history turns), the manifest's honesty lines, the assets-stay-shipped pin (GIF magic bytes + <8MB + the stills' 10KB blankness floor + ffprobe-gated duration band), and three behavioral pins: the dead-BASE_URL fast-fail (dies at phase 0 with "no dev stack is started", never reaching npm ci), the all-blank-recording die (an ffmpeg-generated uniform fixture — the die must fire before the conversion, no GIF file may be written), and the long-blank-lead trim (a 20s-lead + 16s-content fixture — the trim must fire on the trailing-content guard; all LookPath-guarded so they skip where the stack is absent).

### Fixed — the board slot gate: in_use never exceeds worker_slots — the claim-time hard gate restored, parked rows release their slot, lapsed leases never occupy or resurrect, story-pause removes claim candidacy (tsk-fragrant-textile-loses)

- **The slot gate (one arithmetic, every mint site — `pkg/board/slots.go`):** `worker_slots` is a claim-time HARD gate again (supersedes design 0076 §4.2's preference downgrade): a project's story-claim occupancy (live `in_progress` claims, unparked, lease-live) must stay BELOW the dial before any story-claim mint — the drive's `eligibleProjectsSQL`, `task_start`'s manual lever, the pending-resume re-claim, the review bounce re-claim, and the rc2 drift re-entry all pass it under the workspace advisory lock (the re-arm wave serializes through the gate; a blocked mint quiet-defers, the manual lever refuses loud). `board_health`'s `project_slots.in_use` consumes the SAME occupancy fragment, and every snapshot carries the typed `slot_gate` condition — `in_use > worker_slots` is impossible by construction and a violation renders LOUD (regression pin, never silent drift).
- **pending_input releases the slot (ruling default (a)):** a story parked on a user-wait keeps its claim token (a logical claim — RC1 skips parked rows) but returns its worker slot to the pool the moment the flag sets; the resume re-claims through the gate (gate-blocked ⇒ the honest backlog park, the drive re-claims when a slot frees). An expired lease is never counted — the gate's count and RC1's verdict share one clock domain.
- **Reviewer spawns consume no project slot (decided, documented):** worker_slots dials story-worker concurrency; reviewer (persona) claims are WORKSPACE-FLEET members (they count toward the fleet cap with the same release rules) — the gate's arithmetic is stated once in slots.go and true everywhere.
- **A lapsed lease is never resurrected (the pod-restart session-restore finding):** renewals extend live leases only — the heartbeat response arm requires a live lease, and its advisory arrival refuses to record under an ARMED sentinel on a lapsed row (recording it would feed the ladder's response rung and resurrect through the reconciler's belt); a restored session heartbeating its pre-restart charter gets the honest "the claim lapsed — re-read" refusal, and a re-armed story is dead by token (every worker write is token-guarded). The platform's observation-driven deferrals (#2100 observed-active) keep their reviewed semantics.
- **Story-pause removes claim candidacy (the story-pause candidacy finding):** the rc2 closed-unmerged drift re-entry no longer mints an in_progress claim for a paused story (and drift-done converges when the story resumes, never under the pause); `task_start` re-checks the pause under the row lock (a pause landing in the resolve→mint window can no longer mint through).
- **Pins (born-red, real PostgreSQL):** `pkg/board/slot_gate_test.go` — the parallel re-arm burst (N stories re-armed simultaneously race the freed slots; only ≤slots claims mint; board_health sampled during the burst never reports in_use > worker_slots), the pending release + gated resume, the expired-lease release, the reviewer-fleet decision, the loud typed violation. `pkg/board/slot_gate_live_pins_test.go` — the 2026-12-14 live findings: the paused story's drift re-entry mints nothing (unpaused sibling control rides the same sweep), the task_start under-lock pause refusal (failpoint-held race window), the drive never claims a paused story, the heartbeat response/advisory never resurrect a lapsed lease (sentinel-armed refusal + bare-arrival/live-lease controls).

## [0.44.45] - 2026-12-14

### Fixed — the session-view resume's busy/streaming truth is two-legged: the provider lease + the pod's live fold (#2326)

- **The fix (harness-agnostic — the fold and the busy latch are platform projections; the opencode additive pair resolves through the alias seam):** live contract-stream evidence becomes the busy truth's second leg. `confirmSessionBusy` re-latches the provider entry (half-lease throttled; authority still governs between confirms — D10 untouched); ChatPage confirms on the fold publish naming the viewed session BUSY (the mount/return/reconnect leg — the badge heals on arrival) and on `PART_*` events for the viewed session (the streaming-stretch leg); the ChatView gate and the send-queue gate also honor `foldSaysViewedBusy` (a send during a fold-BUSY dwell takes the healthy enqueue path — the abort-anchor reset moved to `handleSend` so both send paths keep the "a user send is active engagement" rule).
- **Pins (born-red, class-level):** `frontend/tests/e2e/session-view-resume.spec.ts` — the click-away/click-back instance pin over a faithful live-stream mock (a real node server holding both browser streams open): the stale-authority flight kills the badge mid-turn while the viewer is away; on return the view must show busy AND stream new deltas before turn end (red on pre-fix code: 9 failed / 1 passed — the passing cell is the plain-navigation control, pinning that navigation alone was never the kill). `frontend/tests/e2e/session-view-resume-matrix.spec.ts` — the class-level matrix parametrized over every return shape (session switch / route change / full reconnect) × both harness shapes (phrase-only pi, additive-pair opencode), each cell landing the degraded-authority kill mid-turn and asserting busy + live streaming after the return, plus a false-green guard that the kill stays observable. Unit families updated to the new contract (contractIdleBridge baseline latches from the fold seed; the stuck-session send asserts the enqueue path; hookcount 84) — full suite 2838 green.
### Fixed — the demo remediation re-land: the #2320 merge residue repaired + a CHANGELOG conflict-marker guard (#2330)

- The approved demo-fix commits re-landed after the #2320 merge's residue (the unresolved CHANGELOG markers the v0.44.44 release notes shipped came from exactly this class), and a guard test now fails the build on any unresolved conflict marker in CHANGELOG.md.

### Added — board adoption: the orphan-only retarget verb + the #1747 amendment closes the user-surface retarget loophole (#2309, design 0078 §3–§7, tsk-atomic-magnet-rambles)

- **The verb (`AdoptProject`, all surfaces):** a project whose SOURCE workspace is soft-deleted (the pod is gone, the board rows survive owner-keyed — the orphan state the 2026-12-13 owner ruling made recoverable) rebinds into a live workspace the caller owns. ONE transaction (`adopt_project` event flow): the project row locks `FOR UPDATE`, the SOURCE workspace row locks `FOR UPDATE` (the existence check and the rebind are atomic against `MarkWorkspaceDeleted`'s UPDATE — the TOCTOU window is closed in both directions; nothing ever clears `deleted_at`), the destination is guarded live+owned, a LIVE claim refuses (`claim_live`, rows named — the delete_epic precedent), an EXPIRED claim force-clears IN the transaction (stage→backlog, token/assignee NULL, attempts UNCHANGED, no failure overlay — the S5 depose philosophy; the count rides `cleared_claims`), and the audit event carries `{from_workspace_id, to_workspace_id, cleared_claims}` with `request_id` idempotency (200-with-original). Everything else carries verbatim — config overrides are project-keyed, epics/tasks/subscriptions are project-keyed (design 0078 §6–§7: carry everything, reset nothing); zero engine changes (claim/lease/fairness predicates key on the row's current target workspace, so the adopted board joins the adopting workspace's claim pool immediately — pinned by claimOnce serving an imported backlog story).
- **The #1747 amendment (2026-12-13, issue #2309):** a project's target workspace is bound structurally; `board_update_project` refuses workspace retargeting on EVERY surface now — the pre-amendment user-REST retarget (any owned target, no `deleted_at` filter) was a live loophole and is closed in the same change. Adoption is the single legal retarget path. Guard pins: a source-scan test fails on ANY writer of `projects.target_workspace_id` outside CreateProject's mint + AdoptProject's rebind, and names the `deleted_at = NULL` resurrection path as the mutation that must stay absent.
- **Surfaces:** user REST `POST /api/v1/me/projects/:id/adopt` (`{targetWorkspaceId, requestId?}` — the design's snake_case spellings accepted as the documented alias); pod-automation `POST /internal/v1/automation/board/projects/:id/adopt` (destination STAMPED from the pod identity — a pod adopts into ITS workspace or not at all); agentd MCP `board_adopt_project` (destination stamped; description carries the §11 amendment text); external MCP `board_adopt_project` (`project_id` + `target_workspace_id` required — the owner surface has no ambient workspace); UI Adopt affordance on `target_workspace_orphaned` lanes (live-workspace picker, refusal rendered in-dialog); OpenAPI `/me/projects/{id}/adopt` + `BoardAdoptProjectRequest`. A live or suspended source refuses with the amendment's loud, actionable message; a foreign project renders the plain 404 (never disclosed).
### Added — the model hierarchy resolution chain: story → epic → project → creator-snapshot, resolved at read time with resolved+source rendering (#2307, design 0077 §4/§6, tsk-spurious-snorkel-indicates)


- **The chain (design 0077 §4):** `resolveModelRef` walks story → epic → project → creator_model_ref with the first set value winning; the creator snapshot is the capture-once arm (R1 — later creator-model changes never drift the project default), and a stale ref (the provider gone from the catalog) falls back to the workspace default with a loud warning and the observable `model_stale` marker on the story — never a silently dead model.
- **The write belt (§4's validation):** a model ref set at ANY level resolves against the workspace catalog at SET time (qualified `provider/model` preferred; flat ids normalize through the first-claiming provider) and refuses loudly with did-you-mean; the config-tier remedy names the REPLACE spelling, never the row-column clear.
- **The read edge (§6/R5):** `board_read` + listings render each story's RESOLVED model with its SOURCE (`story | epic | project | creator`) — the feature_status `{value, source}` shape — so an agent sees which level drives its model before claiming. The storage layer rides this merge (#2324 carries storage + resolution together): migration 000067's story/epic `model_ref` columns, the project's auto-captured `creator_model_ref` snapshot (never an input), and the project-tier `model` config key.
### Added — the model vocabulary rides the surfaces: MCP payloads, the set_config key, REST write DTOs, OpenAPI + TS SDK + docs parity (#2307, design 0077 §7/§2.2/§2.4, tsk-claret-spangle-leaves)


- The four board story/epic op schemas (create + update-patch) admit `model` (schema-level: optional, non-empty, ≤ ModelRefMax; the PATCH arm keeps "" as the documented tri-state CLEAR); `board_set_config`'s key vocabulary gains the project-tier `model`; `board_read`'s description documents resolvedModel + source + model_stale.
- REST `boardTaskRequest`/`boardEpicRequest` bind `model *string` at all four write sites (the tri-state intact; `boardProjectRequest` pinned model-free — the creator snapshot is never an input); OpenAPI carries `BoardTask.model` + `resolvedModel` + `model_stale`, `BoardEpic.model`, `BoardProject.creator_model_ref`, the request schemas, and the config-view key; the TS SDK gains the typed fields + round-trip pins; `docs/api/mcp.md` parity.
### Added — the R4 application points: spawn attaches the resolved model, claim-time re-entry switches the session, model_apply_failed fails the spawn loud (#2307, design 0077 §5, tsk-meek-elephant-notices)


- Spawn: the dispatch carries the resolved ref (`spec["model"]`), agentd's seam `SessionSetModel` applies it BEFORE the charter delivery (pi's provider-required verdict logged both halves); the re-entry arm switches a claiming session whose resolved model differs and is a no-op on same-model claims.
## [0.44.44] - 2026-12-14

### Fixed — provider 429s get a first line of defense: the harness bridges wait out retryable 429s and never render a 429 turn completed-empty (tsk-regal-rodeo-pricks)

- **The gap (the 2026-12-13 provider-exhaustion incident's bridge half):** the gateway's 429s — capacity ("No deployments available for selected model, Try again in 300 seconds", the retry semantics riding the VERBATIM error text) and free-limit ("429 FreeUsageLimitError: free-tier quota exhausted") — surfaced with NO retry, NO notice, NO trace: the bridge returned the failed turn as the answer and the platform safety net (the sibling story's failed-turn surfacing + empty-turn breaker) only saw the wreckage. The provider call happens inside the harness process, so the bridge's only honest retry is the same prompt again — which nothing did.
- **The contract (`pkg/agent/provider429.go`, harness-agnostic — ONE classifier + ONE policy + ONE retry loop both legs share):** `ClassifyProvider429` reads the verbatim error text (no HTTP header ever reaches platform code — the interval rides the gateway's own words): 429 + parseable interval ("Try again in 300 seconds", "Retry-After: 120", minutes too) → retryable at the exact instructed delay; "Retry-After: 0" → retry immediately (still bounded); retry language with a malformed/missing interval → bounded exponential backoff (2s base, 60s cap); quota/free-limit signatures with NO retry semantics → NOT retryable (fail fast, no loop); a bare 429 → the bounded backoff (transient-capacity assumption). `SendWith429Retry` re-issues the attempt closure's IDENTICAL request — same text, same model, same dedupe key, same in-flight turn context: no charter re-entry, no new platform-level delivery — bounded at 5 total attempts (env `LLMSAFESPACES_PROVIDER429MAXATTEMPTS`; values < 1 disable retries), emitting the normalized notice part per retry: `provider rate-limited — retrying in 300s (attempt 2/5): <verbatim error>` (`agent.NoticePart` — a text part; `agent.NoticePartABI` is the ABI-wire twin the in-pod publishers emit). Exhaustion returns the structured failed turn carrying the LAST verbatim provider error first + the attempts-made count ("… (provider rate-limited — retries exhausted after 5 attempts)") — a 429 path NEVER renders as a completed-empty turn; a cancelled send aborts its wait.
- **The pi leg (`pkg/agent/pi`):** `Send` restructured into the attempt closure (deliver → settle wait → authoritative page read), driving `SendWith429Retry` for default admissions (steer/queue keep single-attempt semantics byte-identically). `NewAdapter` gained additive options (`With429Policy`, `With429NoticeSink`); production construction defaults to the env-resolved policy. The sidecar's authority seam wires the notice sink through the late-bound `sessionstate.Authority.PublishNotice` — every wait lands as a live `PART_END` frame carrying the notice text on the session surface (the fold that upserts a part WITHOUT fabricating harness state: no synthetic busy, no synthetic turn-end emission, no presence ordinals).
- **The opencode legs:** the API-side `Adapter.Send` (V1) and the `sendV2` dispatch arm drive the same loop through the same options; the BOARD path's `opencodeAdmitter.Admit` (its own Basic-auth POST, not the adapter) decodes the full V1 response and retries the IDENTICAL body — same `messageID`, and the pinned harness's keyed upsert makes the re-POST idempotent (no duplicate user message at all); exhaustion fails the admission loudly with the last verbatim error + attempts made. The V2 store wire models no verbatim provider error, so unclassifiable V2 turn-ends stay single-attempt (pinned; the sibling story's surfacing is that shape's net).
- **Pins (born-red, class-level × both harnesses):** the class table — capacity+Retry-After, quota-exhausted, Retry-After: 0, malformed Retry-After — pinned on the pi fixture rig, the opencode V1 wire rig, and the opencode admitter harness; born-red verified by mutation (retry loop neutered → single attempt, no notices, pins red — the incident's "no retry, no notice, no trace"); retry-lands pins assert the identical re-issued request (byte-equal bodies/messages), the exact instructed wait, the notice text, and normal completion; exhaustion pins assert last-verbatim-first + attempts-made; the golden fixture `pkg/agent/testdata/provider429_notice_golden.json` pins the normalized notice shape (session + ABI) as the cross-leg regeneration gate; `PublishNotice`'s fold is pinned (one `PART_END` frame, no busy fabrication).
- **The incident (live, 2026-12-13, workspace b7e9c337):** the owner sent ONE chat message to a busy pi session; the transcript gained SIX distinct-id user entries for it (redelivery intervals ~28s/~20s/~68s, then minutes as the re-arms ground on), each arrival aborting the in-flight turn it interrupted. The chain: pi accepts a prompt mid-turn with the "queued" disposition and persists its user entry only at DELIVERY (the next turn boundary), so the admitter's transcript-reading oracle cannot see a queued message; the settle-wait outlives the admission budget and fails — the ack is lost while the prompt bytes are already in the child's stdin; the bridge's #2257 key admission treated that response-lost class as never-reached (un-admitting the key — the contract its own comment declared was never implemented), so the ledger ladder and the outbox terminus re-arm each re-drove past the blind oracle and wrote ANOTHER prompt into the child; the readLoop flushed the backlog at the turn boundary and pi delivered every copy as its own turn.
- **The fix (three seams, one contract — one send → one transcript entry under redelivery):** (1) `piAdmitter.Admit` threads the delivery key (`harnessMessageID` — stable across every ladder attempt and terminus re-arm) into `SendOpts.DedupKey`; the pre-existing #2257 plumbing (`Adapter.deliver`'s `cmd["dedupeKey"]`, `Adapter.Send`'s `handled` short-circuit) carries it to the bridge's session-message admission, and `SeamBridgeClient.SessionSendAgent` keys the workflow leg the same way — a re-drive's repeat of an already-forwarded key no-ops at the bridge with the synthetic handled envelope and resolves ADMITTED. (2) `piChild.call` types the written-but-unacknowledged class (`piResponseLostError`) and the bridge KEEPS the key for exactly it — every never-written class (attach failure, encode, write failure, child exit) still un-admits, so at-least-once delivery survives. (3) The key's retention is GENERATION-scoped (`bridgeDedupeState`): pi's prompt queue is in-memory, so a crash/respawn/reap bumps the generation, resets the session's ledger, and a re-drive legitimately re-prompts — a stale key can never silently swallow a message into a dead queue.
- **Pins (born-red):** `TestPiUserMessageRedeliveryQueuedWindowIsExactlyOnce` (the instance pin: one send, five deliveries through the terminus re-arm shape with the queued window open — exactly one prompt at the child, one user entry, every row ADMITTED; pre-fix the child got 20 prompts), `TestPiUserMessageDeliveryExactlyOnceClass` (the class-level regression pin, parametrized over the delivery surface: multiple messages, interleaved retry storms, concurrent duplicate Delivers, a mid-delivery child restart — exactly-once per message, one forward per message per live generation), `TestPiBridgeDedupe_ResponseLostKeepsKey` (the written-but-unacknowledged retry no-ops with the synthetic handled envelope), `TestPiBridgeDedupe_GenerationBumpResetsTheLedger` (the stale key never swallows a post-respawn re-drive). All four verified RED against the pre-fix code (stash-rerun) and GREEN after.
- **`local/demo.sh` + Makefile targets `demo` / `demo-teardown`** — the issue #2305 Phase 0 gap: the machinery existed (idempotent kind bootstrap, an e2e smoke whose step 8 already asserts suspend/resume with session-history continuity, teardown) but was invisible — no Makefile target, no browser-URL ending, no staged "suspend → resume → it remembers" moment. The demo runs five idempotent phases: prerequisites (docker, kind, kubectl, helm) → bootstrap **with the frontend enabled** via a values override on the SAME helm install (bootstrap's new `HELM_EXTRA_ARGS` hook — chart defaults untouched; the frontend image built from the checkout and loaded into kind before the install, since `helm --wait` waits for every Deployment) → the demo workspace + one real chat exchange, delegated to `local/test.sh` with env passthrough → THE MOMENT: test.sh's own step-8 assertion ("session history persisted across suspend/resume") surfaced from the transcript as a banner, never re-implemented — without LLM credentials the skip is loud with the exact export line → the browser URL: `kubectl port-forward` of `svc/llmsafespaces-frontend` (the Service `helm/templates/frontend-service.yaml` actually exposes, ClusterIP :80) plus the API forward the SPA's baked `apiBaseUrl` needs (the frontend nginx 502s `/api/` by design, so a single forward gives a dead UI; the API's CORS admits the frontend origin — cookie auth via `credentials: "include"` — and `api.config.logging.development=true` keeps HTTP working on localhost). The forwards are PID-file-tracked `nohup` processes that stay up after the demo exits; re-runs kill stale forwards first, and `make demo-teardown` (or `./local/demo.sh --stop-forwards` + `./local/teardown.sh`) is the stop path. The quickstart now leads with `make demo`.
- **Pins** (`local/demo_script_test.go`, 15): bash syntax; the five phases in charter order with the moment banner before the URL; the four named prerequisites; the bootstrap delegation's env passthrough + the `HELM_EXTRA_ARGS` hook on bootstrap's side; the frontend values override, with a guard that `helm/values.yaml` still ships `frontend.enabled: false` (chart defaults are not this story's to change); the reuse contract (delegation to test.sh, every surfaced grep must match test.sh's actual ok-lines, the demo never patches workspaces itself); the URL verified against the frontend Service template's actual name/port; the port-default no-collision pin (demo API 18081 ≠ test.sh's 18080); the idempotency guards; a behavioral test executing the real `--stop-forwards` path against a live PID; the teardown reference; the Makefile targets. Full-cluster `make demo` execution is not gated in PR CI (no kind on the review pod; the script tests pin the contract, the kind lanes own the end-to-end) — stated in the PR.
- **Fixed in passing (pre-existing, demo-load-bearing):** `SKIP_BUILD=1` in `local/bootstrap.sh` died on an unbound variable in phase 6 (the digest-pinned delivery refs are only assigned in the build branch, while `helm upgrade` without `--reuse-values` resets unspecified values — dropping them would install unpinned). The skip path now carries the pins forward from the release's own values (`helm get values -o json`) and dies loudly when no release exists yet. The demo's "SKIP_* honored" promise is only honest with this fix.
- **The defect (owner-observed 2026-12-13, two independent sessions on the 2.4.5 pin):** a write tool call rendered as `[Tool: write] Output: Wrote file successfully: …` — the tool name and output, with the INPUT (the file content being written) entirely missing. Live-probed against the pinned binary (upstream 2.4.5 tarball, `opencode serve` + a real write/edit round): **the file tools' input path key renamed `filePath` → `path`** — `write` carries `{path, content}`, `edit` carries `{path, oldString, newString}`. The Go V2-store translation was already input-correct (the contract part carries the content); the degradation was render-side: `MessagePart`'s file-write branch keyed on `"filePath" in input`, so every 2.4.5 write fell into ToolInput's path-only branch (`{path, content}` is exactly 2 keys) and rendered ONLY the path; `extractMessageText` never included the input in the copy line at all.
- **The fix:** the file-write render accepts the content+path-key shape in all three observed spellings (`filePath` | `path` | `file_path` — 1.x unchanged); the copy line gains an `Input:` section for tool parts carrying input (file-write content as the content itself, other shapes compact JSON, capped with an explicit truncation marker, a present-but-unextractable input renders the LOUD `[unrendered]` marker — never the silent fallback); and the V2-store tool part's part-level `time.{ran,completed}` (which NO pinned wire nests inside `state` — the old translator read `state.time` and served every tool part times-less) now maps onto `ToolState.StartedAt/CompletedAt` (the live elapsed badge's anchor).
- **Golden fixtures for the 2.4.5 shape:** `pkg/agent/opencode/testdata/history_2_4_5_store_tool.json` (live-captured 2.4.5 store history, write round — the 2.x message-STORE surface class was unpinned; REFRESH.md table row added) and the served-contract twin `frontend/src/api/history-2-4-5-tool-parts.fixture.json`; the ABI SSE goldens now pin `inputLen`/`outputLen` on every TOOL part summary (regenerated deliberately — a drift that empties a tool part's input reddens the golden diff).
- **The class-level guard (owner directive 2026-12-13), so the #730 class cannot land silently again:** `TestGoldenFixtureMatrix_ToolInputAlwaysRides` walks the FULL pinned history fixture matrix (V1 nested 1.15.12, V1 flat 1.18.10, V2 store 1.18.15, V2 store 2.4.5) asserting every wire tool part yields a contract ToolPart with its identity AND its input JSON-intact (unextractable input FAILS loudly); the frontend matrix (39 tests: part types × input-bearing tool kinds) asserts the input RENDERS in the opened pane and rides the copy line, with the silent `[Tool: X] Output: …` fallback unavailable for input-bearing parts by construction.
- **Pins (born-red on the pre-fix tree, fix stashed):** 29 frontend failures across the 2.4.5 write-render DOM pins, the golden-history wiring pin, and every copy-line Input pin; `TestGetHistory_245ToolPartLevelTime` red (`state.startedAt` never populated). Post-fix: frontend suite 2890 passed, `./pkg/agent/...` + handlers green, tsc/eslint/gofmt/goimports clean.
- **The gap (PR #2295 reported-not-fixed residue):** deleting a workflow a trigger still references FK-nulls `triggers.workflow_id` (migration 000020, ON DELETE SET NULL), silently converting the workflow-mode trigger into a targetless row. The RECEIVER path answers a descriptive 410 + mints the failed fire row (PR #2295) and the cron/drain paths mint `trigger_has_no_target` fires — but all of those only speak at DELIVERY time. `trigger_list` — the surface an owner checks FIRST — rendered the row with no signal that its target is gone: it looked like a normal trigger until fired, and a quiet trigger that never fired showed nothing anywhere.
- **The signal (read-time, the recorded decision):** `TriggerResponse.workflowDeleted` (bool, omitempty — absent on every healthy row), computed in `triggerRowToResponse` from the row's own shape: workflow_id NULL (the FK cleared it), workspace_id NULL (create refuses `workflowId`+`workspaceId` together, so a workflow-mode row never carried one), and NO routine payload (the #2295 boundary gates refuse `prompt`/`agent`/`scriptPath`/`scriptHandler` on workflow targets, so post-gate rows cannot carry both shapes) — the same sound classification the receiver applies at delivery time. Read-time over a delete-time record because the FK ON DELETE SET NULL already IS the delete-time record: the NULLed column is the fact, so the projection derives the state with ZERO extra reads (no join — a set workflow_id is FK-anchored to a live row and never needs re-resolution), it is always current (no cached flag to drift), and there is no migration. The payload-bearing targetless row — the genuinely-routine/legacy AMBIGUOUS union arm from #2295 — is deliberately NOT flagged: the row cannot self-classify, and the signal stays specific to the workflow-target-lost shape. The same projection serves the single-trigger GET, so the owner inspecting one row sees it too; the MCP `trigger_list` tool description documents the field so agents can detect it, and the OpenAPI `Trigger` schema + TS SDK interface carry it.
- **Pins (born-red on main):** `TestTriggerList_OrphanedWorkflowTarget_SurfacesWorkflowDeleted` — the live-repro shape (create workflow+trigger, delete the workflow, list): the orphan entry carries `workflowDeleted: true`; the healthy workflow-mode and routine entries carry no key; `TestTriggerGet_OrphanedWorkflowTarget_SurfacesWorkflowDeleted` — the single-row view surfaces the same signal; `TestTriggerList_UnionArmRoutineShape_NotFlagged` — the contrast pin: the payload-bearing targetless row (prompt/agent/scriptPath/scriptHandler/legacy-orphan variants) is never flagged. The MCP description drift pins in `pkg/mcp/server_test.go` require the tool text to document the field.
- **The flag (the agent seam's project overview):** a NEW `board_list_projects` manager tool (the external MCP's verb name, converging the two MCP vocabularies) with a closed scope enum: default `scope=workspace` lists THIS workspace's unarchived (`status='active'`) projects — the pod-resolved binding, a foreign workspace unaddressable by construction — and `scope=user` lists ALL the caller's unarchived projects across every workspace, including ORPHANED ones (target workspace soft-deleted; the workspace row survives `workspaces.deleted_at`, so the name still renders). The engine read is the ONE new query `Service.ListProjectsForScope(ctx, actor, scope)` (the `user` arm's `user_id` predicate is FIRST — `idx_projects_user_status` (000036:38) serves it): another user's projects are structurally absent, never filtered client-side. Any other scope value refuses with `GuardInput` ("scope must be workspace or user") at the engine edge AND the pod REST twin (`GET /internal/v1/automation/board/projects?scope=`, the actor the SA-resolved owner via `resolveManager`, validated like `board_list`'s stage/failed params). `ListProjects(ctx, userID)` — the REST `/me/projects` read — keeps its all-statuses shape untouched (design 0078 §2's stale-premise correction: the user surfaces were already user-scoped; only the agent seam needed the flag).
- **The provenance (derived at the read edge, never stored):** the shared `Project` DTO gains `target_workspace_name` (`coalesce(w.name,'')`) and `target_workspace_orphaned` (`w.id IS NULL OR w.deleted_at IS NOT NULL`), computed by the `projectColumns` projection's workspaces LEFT JOIN (`projectFrom`) every project read carries — additive + omitempty, so every Project-serializing surface (the new tool, `/me/projects`, GetProject, the UI swimlane headers, the OpenAPI/TS SDK) inherits them and unset rows render byte-identically. `decorateProject` carries the fallback derivation for rows that reach the service without the JOIN (the underived signature skips any row the scan already answered). The UI renders the row's OWN workspace name (replacing the `workspacesApi.list()`-derived name whose list never carried deleted workspaces) plus an "orphaned" badge — the adopt affordance is the adoption story's (tsk-atomic-magnet-rambles).
- **Pins (born-red, verified RED pre-implementation — compile-red on the DTO/method, behavioral red on the wire):** `pkg/board/listflag_2309_integration_test.go` — PIN 1 the default workspace arm's response shape (key-set pinned incl. the two designed additions) + the untouched `ListProjects(user_id)` all-statuses shape field-for-field; PIN 2 user A's projects in live ws1/live ws2/soft-deleted ws3 + user B's in ws4: `scope=user` returns exactly A's actives with orphan=true + name on the ws3 row, `scope=workspace` exactly wsX's; PIN 3 B's rows structurally absent from A's user arm (and A's from B's); plus the closed-enum refusal. `api/internal/handlers/board_manager_list_projects_test.go` — the seam: default arm, the SA-resolved owner as the actor (never a client-supplied user id), the 400 scope validation; `TestBoardParity_AgentColumn`'s route table + matrix carry the new route/tool. `cmd/workspace-agentd/mcp_board_list_projects_test.go` — the catalog shape (enum, no required args, the leak guarantee in the description), the dispatch wire discipline (scope rides the query, default stamped `workspace`, the resolved caller on the wire, verbatim passthrough), the stamp-set mirror (`boardStampSetTools` + the origin plugin's `INJECTED_SESSION_TOOLS`, both directions parity-locked).
- **The incident (owner-observed):** an orchestrator session held project-level and epic-level board subscriptions (`prj-*`/`epc-*` edges). Between 07:35 and 08:48, FOUR stories under those entities failed (attempts exhausted) and the orchestrator received ZERO notifications — exactly one wake arrived all day (an unrelated session-idle ping), and the failures were discovered 7.5 hours later only because the owner asked. Root cause: the subscription vocabulary was read per-kind as a wall — project edges fired only on `paused/resumed/archived/unarchived`, epic edges only on `drained/completed/paused`, and story events (`stage_changed`, `done`, `failed`) fired only for per-story edges; story events never propagated to containing-epic or containing-project subscribers. Owner expectation (the spec for the default behavior): "subscribing to a project/epic is expected to surface the story-level movements within it."
- **The fix — hierarchical fan-out:** the matcher's consult (`SubscriptionStore.EdgesForEntity`) now resolves the containing PROJECT's watch edges in the same one indexed read (via the task row's `project_id`), beside the parent epic's; and the matcher mints the STORY's wake to every containing epic/project edge after the direct edges — the SAME wake (entity context = the story: kind/id/short id/from/to/event id), so no new event kind is minted and the closed per-kind vocabulary stays closed (9 kinds, unchanged). **Design decision (recorded): containing-entity wakes are restricted to the story vocabulary (stage_changed + the done/failed refinements) and are NOT gated by the containing edge's lifecycle events filter** — there is no story event name in the epic/project filter vocabulary to opt in with, so the events list governs the entity's OWN lifecycle transitions only, and story movements always surface (an epic/project watch IS a watch of its stories). Epic→project propagation is out of scope (an epic's own lifecycle stays on its direct edges; the boundary is pinned).
- **Dedupe is mandatory and structural:** the outbox's `{subscriber}:{eventID}` key dedupes across ALL statuses, so a session holding a story edge plus containing epic/project edges receives exactly ONE wake per transition — direct edges mint first and win the key; no N-fold wakes.
- **Docs and tool descriptions state the propagation unambiguously:** the `subscribe_board` MCP description carries the HIERARCHICAL FAN-OUT paragraph (a manager reading it cannot repeat today's blind spot), and design 0076 §5 carries the dated amendment with the incident, the decision, the dedupe, and the boundary.
- **Class-level born-red pin:** `TestBoardSubscriptionMatcher_HierarchicalPropagation` — parametrized over the story vocabulary's event kinds (stage_changed/done/failed) and the subscriber nesting shapes: containing epic/project subscribers wake exactly once per transition with the story's identity; the multi-edge subscriber dedupes to ONE wake and one delivered POST; a narrowed lifecycle filter (e.g. an epic edge listing only `drained`) still receives the story wake; the propagation is per-transition (a second story wakes again) and the containing edges survive the story's terminal sweep; an epic's OWN lifecycle does not propagate to project watchers. Every propagation leg verified RED against the pre-fix code (containing-entity subscribers receive nothing), green after. The real-SQL consult arm is pinned in `pkg/board`'s integration suite (the project edges resolve beside the epic's in one read).
- **The gap (the 2026-12-13 provider-exhaustion incident's bridge half):** the gateway's 429s — capacity ("No deployments available for selected model, Try again in 300 seconds", the retry semantics riding the VERBATIM error text) and free-limit ("429 FreeUsageLimitError: free-tier quota exhausted") — surfaced with NO retry, NO notice, NO trace: the bridge returned the failed turn as the answer and the platform safety net (the sibling story's failed-turn surfacing + empty-turn breaker) only saw the wreckage. The provider call happens inside the harness process, so the bridge's only honest retry is the same prompt again — which nothing did.
- **The contract (`pkg/agent/provider429.go`, harness-agnostic — ONE classifier + ONE policy + ONE retry loop both legs share):** `ClassifyProvider429` reads the verbatim error text (no HTTP header ever reaches platform code — the interval rides the gateway's own words): 429 + parseable interval ("Try again in 300 seconds", "Retry-After: 120", minutes too) → retryable at the exact instructed delay; "Retry-After: 0" → retry immediately (still bounded); retry language with a malformed/missing interval → bounded exponential backoff (2s base, 60s cap); quota/free-limit signatures with NO retry semantics → NOT retryable (fail fast, no loop); a bare 429 → the bounded backoff (transient-capacity assumption). `SendWith429Retry` re-issues the attempt closure's IDENTICAL request — same text, same model, same dedupe key, same in-flight turn context: no charter re-entry, no new platform-level delivery — bounded at 5 total attempts (env `LLMSAFESPACES_PROVIDER429MAXATTEMPTS`; values < 1 disable retries), emitting the normalized notice part per retry: `provider rate-limited — retrying in 300s (attempt 2/5): <verbatim error>` (`agent.NoticePart` — a text part; `agent.NoticePartABI` is the ABI-wire twin the in-pod publishers emit). Exhaustion returns the structured failed turn carrying the LAST verbatim provider error first + the attempts-made count ("… (provider rate-limited — retries exhausted after 5 attempts)") — a 429 path NEVER renders as a completed-empty turn; a cancelled send aborts its wait.
- **The pi leg (`pkg/agent/pi`):** `Send` restructured into the attempt closure (deliver → settle wait → authoritative page read), driving `SendWith429Retry` for default admissions (steer/queue keep single-attempt semantics byte-identically). `NewAdapter` gained additive options (`With429Policy`, `With429NoticeSink`); production construction defaults to the env-resolved policy. The sidecar's authority seam wires the notice sink through the late-bound `sessionstate.Authority.PublishNotice` — every wait lands as a live `PART_END` frame carrying the notice text on the session surface (the fold that upserts a part WITHOUT fabricating harness state: no synthetic busy, no synthetic turn-end emission, no presence ordinals).
- **The opencode legs:** the API-side `Adapter.Send` (V1) and the `sendV2` dispatch arm drive the same loop through the same options; the BOARD path's `opencodeAdmitter.Admit` (its own Basic-auth POST, not the adapter) decodes the full V1 response and retries the IDENTICAL body — same `messageID`, and the pinned harness's keyed upsert makes the re-POST idempotent (no duplicate user message at all); exhaustion fails the admission loudly with the last verbatim error + attempts made. The V2 store wire models no verbatim provider error, so unclassifiable V2 turn-ends stay single-attempt (pinned; the sibling story's surfacing is that shape's net).
- **Pins (born-red, class-level × both harnesses):** the class table — capacity+Retry-After, quota-exhausted, Retry-After: 0, malformed Retry-After — pinned on the pi fixture rig, the opencode V1 wire rig, and the opencode admitter harness; born-red verified by mutation (retry loop neutered → single attempt, no notices, pins red — the incident's "no retry, no notice, no trace"); retry-lands pins assert the identical re-issued request (byte-equal bodies/messages), the exact instructed wait, the notice text, and normal completion; exhaustion pins assert last-verbatim-first + attempts-made; the golden fixture `pkg/agent/testdata/provider429_notice_golden.json` pins the normalized notice shape (session + ABI) as the cross-leg regeneration gate; `PublishNotice`'s fold is pinned (one `PART_END` frame, no busy fabrication).
- **The incident (2026-12-13):** when a workspace's configured model could not resolve against the rendered provider catalog, the pi config writer SILENTLY OMITTED settings.json's default ("an unresolvable id is omitted from settings.json" — the pre-fix package contract at configwriter.go:78) and the apply SUCCEEDED. Spawned sessions fell back to the harness default (opencode-relay/big-pickle), whose free tier was exhausted (429 on every relay model): workers were born dead, produced consecutive zero-part assistant turns, the board burned attempts through lease-quiet/nudge cycles, and four stories hit the failure terminus ~7.5h before the operator noticed. Degradation was invisible at every layer — writer (omit), spawner (minted doomed sessions), runtime (turns "completed" empty).
- **The class: config that cannot resolve must never degrade silently to a fallback.** (1) Both harness writers now uphold the fail-loud contract: `pkg/agent/pi` refuses the render when the model source CLAIMED by the writer lifetime (Apply with a non-nil Model) does not resolve against the rendered provider set — a typed `agent.UnresolvedModelError` naming the unresolvable id AND the available provider/model catalog; apply fails, files untouched, state rolled back (the omission path is gone). `pkg/agent/opencode` gains render-time verification with the boot resolver's semantics verbatim (`resolveModelWithProvider`): a set-but-unresolvable model source is a render error at every rebuild (pre-fix it re-rendered verbatim and poisoned opencode per-prompt, ProviderModelNotFoundError on every turn), so a provider rotation orphaning the selection surfaces as the resync's loud 500, never a poisoned re-render. `agent.ModelSourceState` gains `UnresolvedModel` (the id named for statusz and the gate). The ONE sanctioned degrade-shape is pinned where batch atomicity demands it: a pi writer lifetime that INHERITED an unresolvable selection from disk (pre-fix population / provider rotation since the last render) renders on — a hard render error there would wedge the boot before the model leg could re-claim — but stays loud: the default keys leave settings.json, the model-resolution marker records the failed selection (healthz → AgentHealthy condition), ModelSourceRouted names the id, and the boot chain (`applyModel`) writes/removes the marker on apply failure/success so the healthz surface survives the writer-side change.
- (2) **Spawn pre-flight:** agentd's agent-node execution gains a model gate BEFORE the session create (model_preflight.go, wired from the runtime writer + the harness-keyed marker path — the same surfaces statusz/healthz read): a pod whose model leg does not route refuses the dispatch with error_code `model_unresolved` in the 200 envelope. **The design-review refinement (folded): the gate validates against the HARNESS IMAGE's live catalog, not the last successful render** — leg (c) probes the seam's `AvailableModels` (opencode GET /provider dual-stack 2.x; pi get_available_models; connected-credential filtered — what the image can actually serve) and refuses `model_not_in_image_catalog` when the resolved id is served by the render but not by the image (an image bump that dropped the model, a credential that stopped resolving, a config the harness failed to load — all false-green a render-only check); the render-vs-image disagreement is itself surfaced loudly on BOTH sides ("provider %q is served but does not list the model" / "provider %q is not in the image catalog either — an image bump likely dropped it" on the image leg; "DISAGREEMENT: the harness image's catalog DOES serve this id — the rendered config is stale" on the config leg). Probe failures fail loud (`model_catalog_failed`, the A8 agent_list_failed twin); the probe is TTL-cached (60s) and invalidated at the writer Apply sites (credential resync, relay injection). The board spawner maps the refusal family (`agentd.IsModelRefusalCode`) and returns the typed `board.SpawnRefusedError` — NO degrade arm (a model problem is not persona-shaped). The board service (`pkg/board`) classifies the refusal in spawnSync: the failed-fire event classifies the episode `spawn_refused` (with the refusal code + detail in the payload — a config defect to fix, distinct from `spawn_error` outages) and the STORY's wait_reason is dressed with the typed refusal (`spawn_refused (<code>): <the disagreement>`), guarded on the claim token, cleared by the next mint. Spawn refusal costs ~100ms (in-memory probes + one small marker read; the image-catalog probe TTL-cached and only when a model id is in play); the incident cost hours of attempt burn.
- (3) The 429-capacity case (model resolves, gateway exhausted) is runtime territory — the sibling story; this change is the config-time half only.
- **Pins (born-red):** `pkg/agent/pi/configwriter_failoud_test.go` + `pkg/agent/opencode/configwriter_failoud_test.go` — the class-level matrix (unknown flat model id, missing provider, provider-without-the-model, relay-not-claiming × both writers), each row verified RED on pre-fix code (the apply succeeded and the omission landed); the inherited-source carve-out pin (render succeeds, marker + UnresolvedModel stay loud); `TestBootStamp_PreservesFailedClaimMarker` (review round 0 — the two-lifetime pin: the boot stamp's fresh writer lifetime must NOT erase the marker a refused claim wrote — absence of a source is not evidence of heal; clears on resolve/explicit-clear only); `cmd/workspace-agentd/workflow_model_gate_test.go` — the pod-side refusal before the session create (no session, no charter, ahead of the A8 probe) + the gate-input unit pins (writer-unresolved / marker-present / both-absent) + `TestModelPreflightGate_PostBootStampSequence` (the refused-claim → marker → boot-stamp → gate-still-refuses → dispatch model_unresolved sequence) + the nil-gate inert contract; `api/internal/app/board_spawner_model_refusal_test.go` — the typed refusal, no degrade dispatch past it, other error codes keep the plain contract; `pkg/board/spawn_refusal_integration_test.go` — the story wait_reason dressed + the spawn_refused event + the plain-error contrast + the mint-clears-the-dress leg (PG harness, CI).
- **Turn failure with reason (harness-agnostic):** `pkg/session`'s turn-failure contract — an assistant message with no parts is a FAILED turn (`Error{provider_error}`), the observed provider error riding VERBATIM where the harness recorded it, else the canonical zero-part reason (`generation produced no content (empty assistant turn)`). Applied at both harness translation surfaces (pi's assistant translation incl. the live stream's final-message event; opencode's V1 + V2 store translations); user-abort markers and already-attached errors are never overwritten; tool-call turns have parts and are never marked.
- **Empty-turn circuit breaker:** agentd-side detection on both harness legs (the pi pump's message_end + auto-retry folds; the sessionstate authority's turn-end fold counting harness-attested part events per turn) feeds a shared breaker — N consecutive zero-part assistant turns (configurable, default 3, `LLMSAFESPACES_BOARD_EMPTYTURNBREAKERTHRESHOLD`; <1 disables) fire ONE report per episode to the platform (`POST /internal/v1/automation/board/generation-health`, pod identity); report failures re-arm (at-least-once); a parts-bearing turn resets and re-arms. The platform arm parks the assignee's claimed row as `pending_input` origin `provider_unhealthy` (migration 000066 extends the origin vocabulary) with the typed condition — `provider/generation unhealthy: <last provider error>` — as the wait reason: a pending_input row suspends the claim lifecycle, so attempts STOP BURNING; the manager's pending_input exits remain the only ways forward. The audit event (`generation_unhealthy`) is deterministic per claim episode, stale-episode reports can never park a new claim, and board_health's waiting section renders the row + `pending_input_by_origin` counts it.
- **Workspace model health probe:** a control-plane synthetic generation — ONE-token completion of the workspace default model on a ticker (config `modelProbe`, default OFF; `LLMSAFESPACES_MODELPROBE_*` env knobs; helm mirror) — cached and surfaced in board_health's new `default_model` line `{id, status: healthy|429|unresolvable, last_probe, detail}` so an orchestrator sees a degraded spawn surface without hand-probing (the incident's FLASH-READY/PROBE-READY probes were the manual version). The verdict vocabulary is closed; a 200 without a completion body and an unprobed surface render `unresolvable` (never a fabricated healthy); the provider's error text rides `detail` verbatim; nil source (feature off) renders the line ABSENT, never zero-valued. The probe runs in the API (the control-plane service that serves board_health; the K8s controller has no board-store path or completion credentials) — never inside worker pods.
- **Pins (born-red):** the zero-part translation pins fail on pre-fix code for BOTH harnesses (3 pi + 3 opencode), parametrized over the incident's failure kinds (429 capacity, 429 free-limit, 5xx, mid-stream break — no failure kind renders as a silent empty turn); the breaker's decision pins (trip at N with the verbatim cause, reset/re-arm, once-per-episode, report-failure re-fire, session independence, env threshold) and the board arm's SQL pins (parking, verbatim wait_reason, no-candidate no-op, wire refusals, waiting-section render, `pending_input_by_origin`) are new-surface (compile-fail red on pre-fix main, demonstrated); the probe's classification pins (200/429/5xx/empty-choices/unwired/never-probed) + the health-line render/absence pins.

### Fixed — pi sessions duplicated user messages under redelivery: the delivery key now rides the send and the response-lost class keeps it (tsk-sober-roast-tints)

### Added — `make demo`: one command to a running platform, ending at a browser URL and the persistence moment (#2305, tsk-rival-auction-rushes)
## [0.44.43] - 2026-12-12

### Fixed — the runaway fire-storm: workflow-run failures never auto-disabled the trigger (the P1 from the 2026-12-12 automation live exercise) (#2296)

- `Reconciler.failRun` incremented the trigger's consecutive-failure counter but never checked `autoDisableAfter` and never called `DisableTrigger` — the #1454 consolidation (`accountTriggerFailure`) covered the routine-fire and webhook-receiver paths but missed this fifth site, so a cron trigger wired to a persistently-failing workflow fired forever (live-reproduced: 4 consecutive failures at `autoDisableAfter: 2`, still enabled, still minting failing runs each minute). The fix routes `failRun` through the extended #1454 primitive (a package-level `triggerFailureAccounter` seam both engine interfaces satisfy structurally — no sixth inline copy); `ReconcilerStore` gains `DisableTrigger`. The #1834 pre-disable-residue defense in `executeRun` (cancel with `trigger_disabled`) is now reachable.
- Pins (born-red, class-level): a table over EVERY `failRun` error class (node_failed with script_failed/script_output_invalid detail, transport, workspace_unavailable, validation_error) — each row red on main, green after; the reset pin (fail/succeed/fail stays armed); and the storm pin on the production wiring (Scheduler mint + Reconciler through one store: 3 ticks, 3 failing runs, the breaker trips, the pre-disable residue run cancels with `trigger_disabled`).

### Fixed — workflow-target fires never reached a terminal status in the audit (#2298)

- For workflow-target fires (cron or webhook → run_workflow) the fire row stayed `fired` forever whether the run succeeded or failed — the failure was invisible in `trigger_fires` (only `workflow_runs` and the counter carried it), while routine fires have a full terminal vocabulary. `failRun` and the success path now write the terminal fire status through `UpdateTriggerFireResult` (failed + the typed run error in actionResult; delivered on success), exactly-once (node retries and re-drives do not double-write), and `CancelRun` mirrors the user cancel onto the fire row. The `trigger_fires` MCP description and the automation docs match the new vocabulary.

### Tests — the verified-behavior matrix pinned + coverage-lane determinism (#2300, #2293)

- The 2026-12-12 exhaustive live exercise of the automation surface (~95 behaviors) is now pinned by table-driven walks per class: the 13 spec-validation codes, strict-schema JSON-pointer violations, condition semantics (missing-key→otherwise, multi-case first-match), agent placeholder rules, node-language script handlers, the http-node output contract + dead-host failure, the 409 single-active-run pin, the wiring guard for both source types, mapped-input validation at create and patch, the 5-case gate-script fail-closed matrix, the receiver matrix (signature forms, bidirectional skew, rotation invalidation, both idempotency modes), and the input-mode resolution e2e (+1061/-0). The archived-subscription coverage-lane flake is also fixed (its async outcomes awaited).

### Fixed — the trigger UPDATE path's rename collisions answer the descriptive 409 (item 1b parity: create-side 409, workflow update arm)

- **The bug (2026-12-12, scope addition from the dup-create-409 handoff):** renaming a trigger onto a name another trigger in the same owner scope holds (the `triggers_owner_name_uniq UNIQUE (owner_type, owner_id, name)` constraint) answered the opaque `500 {"error":"failed to update trigger"}` — `UpdateTrigger`'s store error flowed to `respondStoreFault` untouched while the create path (PR #2294) and the workflow handler's update arm (`workflows.go` `isWorkflowUniqueViolation`) already classify the identical violation into their descriptive 409s. Same wrong-status-class defect, one verb later: the client's patch is the problem, not the platform.
- **The fix is one classification, no new read:** the update arm (`api/internal/handlers/triggers.go`) classifies the store error with the same `isTriggerNameCollision` (SQLSTATE 23505 off the error the UPDATE already carries, `errors.As` against the `SQLState()` shape — `*pgconn.PgError` and wrapped/legacy shapes classify) and answers `409 {"error":"a trigger with this name or slug already exists"}` — the create path's vocabulary verbatim. The violation surfaces through `updateTriggerRow`'s transient-retry wrapper verbatim (the retry never fires on a constraint violation), so no error reshaping; the pod-automation delegation (`PUT /internal/v1/automation/triggers/:id` → `UserUpdate`) inherits the fix through the shared `update()` path — pinned.
- **Pins (born-red, class-level):** `TestTriggerUpdate_DuplicateName409_AllShapes` — table-driven over all four shapes (cron/webhook × routine/workflow-target), each row creating two fresh names first (the happy path) then pinning the rename 409 + message; every collision row was red at the branch tip with the live defect (`expected: 409, actual: 500`). `TestTriggerUpdate_NameCollision_NonCollidingRenames` — the arms the 409 must NOT swallow: a fresh-name rename answers 200 renamed, a rename onto the row's OWN current name stays a legal no-op (Postgres never conflicts a row with itself), and case-variant names stay distinct (the collision's case-sensitivity pinned as documented, not changed — the create-side case pin's update twin). `TestPodAutomation_TriggerUpdateDuplicateName409` — the MCP-delegation surface (the live exercise's automation seam) carries the 409 and message through unchanged. `TestIsTriggerNameCollision`'s synthetic-error table (from the create-side story) covers the classifier both verbs now share.
- **Contract surface (review round 0, folded):** the OpenAPI spec's two trigger update operations (`updateTrigger`, `updateOrgTrigger`) now document the 409 with the `Conflict` response ref the create verbs already carry — generated SDK clients model the update-path 409 the same way the create-path twin models it. Spec-only; no code change.
### Fixed — the busy-state residue after a restart: the boot-epoch reconcile + the periodic sync converge activeSess instead of waiting on event flow (tsk-sober-column-masks)

- **The bug (owner directive 2026-12-12, the OOM-restart residue):** after the pod OOM-killed and restarted, previously-active sessions showed residual busy. #2288's absent-entry heal made the residue window structural: its clear condition is an anchor older than the pod's boot **beyond a 10-minute attach grace**, and the cutoff is FIXED (`podBoot − 10m` never re-arms as the pod ages) — so an entry anchored inside the 10-minute window before a restart (a turn that was mid-flight when the pod died) is NEVER cleared by the absent pass (it latches until the Redis TTL, which a watching user keeps alive), and an entry admitted on a steady boot whose settle event never reached the API (the settle-lost phantom) is kept FOREVER (its post-boot anchor is always after the fixed cutoff). Nothing anywhere observed a boot flip as a flip — there was no epoch memory.
- **The boot/reconnect reconcile (`proxy_state_converge.go`):** every statusz report the reconciler processes is now an epoch OBSERVATION — the workspace's agentd boot epoch (`UptimeSeconds`, the same epoch the heal already compares against; a same-process uptime is monotone, so a decrease beyond a 2-second truncation jitter is a NEW process) is remembered in the wsstate store (Redis in production, 24h TTL — the memory SURVIVES an API-replica restart, so a replica coming up after a workspace-pod OOM still observes the flip; only AUTHORITATIVE reports observe, so a guarded report cannot consume a flip it cannot act on), and on the flip an immediate convergence pass runs against the LIVE report: entries whose busy anchor predates the NEW boot are re-derived — busy only if the session's process is present in the current statusz cell set, otherwise cleared through the ONE clear discipline (`clearStaleActiveSession`: remove + `session.status=idle` publication). The watcher's agent-restart callback (#1760's controller-mirrored supervisor stamp) triggers the same fetch IMMEDIATELY — the push leg; the reconciler tick is the pull leg covering OOM container kills and every other path. Holds for OOM kills, graceful restarts, and agentd-only restarts alike: the epoch is agentd's process boot either way.
- **The grace decision (recorded): the boot pass shrinks 10m → 2m, only on a PROVEN flip.** The epoch flip itself proves the busy flip predates the new boot, so the window only needs to absorb the outbox-redelivery attach gap (seconds) and cross-replica clock skew on the anchor stamp (seconds). The #2288 posture is UNCHANGED for the epoch-steady periodic pass (an anchor 5m before a boot with no observed flip still keeps — the pinned `TestReconcileSessionState_BootWindowFreshKept` holds verbatim). Auto-resume safety is structural: a cleared entry that the resumed turn re-admits RE-ANCHORS (the store's re-stamp discipline), and a live resumed turn is present in the new boot's cell set, so it is re-derived busy and never flipped idle.
- **The periodic sync (the report-age arm + the configurable tick):** an anchor ON the current boot that has aged past the attach grace relative to the REPORT's observation time also clears — the settle-lost phantom class, bounded to one interval of staleness instead of forever. A live turn never trips it (its process is present in the report; every re-admission re-stamps the anchor). The reconciler tick is now deploy-configurable (`LSS_STATE_RECONCILE_INTERVAL`, Go duration, default 60s; parse failure or sub-second values fall back to the default). Both passes share the never-worse guards: an unhealthy pod or a non-authoritative session list reads UNKNOWN, never as an empty truth; an unrecorded anchor reads UNKNOWN and is kept.
- **Pins (born-red):** `TestBootEpochConverge_OOMRestartClearsPreBootPhantom` (the OOM class end-to-end: pre-boot-anchored entry absent from the new statusz clears AT the epoch observation, zero residual activity, the idle event published), `TestPeriodicSync_SettleLostPhantomClearsOnReportAge` + `TestPeriodicSync_TickerConvergesWithPipelineSilent` (the periodic sync converges with the event pipeline silent, within one interval), `TestOnAgentRestart_TriggersImmediateBootConverge` (the push leg), `TestObservePodBootEpoch` (the epoch detector: baseline / monotone growth / jitter / flip), `TestBootEpochConverge_ClearedEntryReAdmitsAndReAnchors` (the auto-resume re-anchor) and `TestBootEpochConverge_LiveResumedTurnStaysBusy` (the live-turn never-idle guard), `TestBootEpochConverge_GuardedReportNoOps`, `TestPeriodicSync_FreshEpisodeHeldByGrace`, `TestStateReconcileIntervalConfigurable`.

### Fixed — duplicate-name trigger create answers a descriptive 409 (workflow-side parity) instead of an opaque 500 (tsk-mossy-toolbar-recants)

- **The bug (live-verified 2026-12-12, automation-surface exercise):** creating a trigger whose name collides with an existing one (the owner-scoped `triggers_owner_name_uniq UNIQUE (owner_type, owner_id, name)` constraint) answered `500 {"error":"failed to create trigger"}` — no reason, no remediation, wrong status class for a client-fixable conflict. Reproduced for every create shape: cron/webhook source × routine/workflow-target. A caller retrying after a network blip got the inexplicable 500 forever while the original trigger existed. The workflow create path already answered the identical class with `409 "a workflow with this name or slug already exists"`.
- **The fix is one classification, no new read:** the trigger create path (`api/internal/handlers/triggers.go`) classifies the store error BEFORE the generic fault response — `isTriggerNameCollision` reads the Postgres unique-violation code (SQLSTATE 23505) off the error the insert already carries (`errors.As` against the `SQLState()` interface shape, the imagefactory/pkg-workflows `isUniqueViolation` precedent — both the `*pgconn.PgError` driver shape and wrapped/legacy shapes classify). A hit answers `409 {"error":"a trigger with this name or slug already exists"}` — the workflow handler's vocabulary verbatim (the wording is deliberate vocabulary parity; the trigger constraint itself is name-only). Because the pod-automation surface delegates straight into the same handler, the MCP `trigger_create` tool (where the live repro fired) inherits the 409 with no second change site.
- **Pins (born-red, class-level):** `TestTriggerCreate_DuplicateName409_AllShapes` — table-driven over all four create shapes, each row pinning the fresh-name 201 first then the byte-equal 409 + message (the store emulation models the real constraint, SQLSTATE-23505 `triggers_owner_name_uniq`, not a hand-picked error shape); `TestTriggerCreate_NameCollision_CaseVariantSucceeds` — the collision's case-SENSITIVITY pinned as documented behavior (two case-variant names both create; not changed); `TestIsTriggerNameCollision` — the classification unit-tested with synthetic constraint-violation errors (23505 raw/wrapped/legacy-shape true; 23503/23514/42601/plain/nil false); `TestWorkflowCreate_DuplicateName409_Unchanged` — the workflow-side 409 pinned for the first time (previously untested), green before and after; `TestPodAutomation_TriggerCreateDuplicateName409` — the MCP-delegation surface carries the 409 through unchanged.
### Fixed — a webhook delivery to a trigger whose target workflow was deleted: the misclassified routine 500 and the missing audit row (tsk-thematic-verdict-wiggles)

- **The bug (live-reproduced 2026-12-12, ERROR-MESSAGES.md item 2 / REPORT.md §C bug 3):** `triggers.workflow_id` is FK `ON DELETE SET NULL` (migration 000020), so deleting a workflow a webhook trigger still references silently converts the workflow-mode trigger into a targetless "routine" row (workflow_id NULL; workspace_id was never set — create refuses `workflowId`+`workspaceId` together). The receiver then landed in its routine branch and answered a correctly-signed delivery with `500 {"error":"routine trigger missing workspaceId"}` — a message that misclassifies a workflow-mode trigger as a routine — while minting NO fire row, so `trigger_fires` showed no trace of the failed delivery. The scheduler and drain paths already mint failed `trigger_has_no_target` fires for exactly this state (engine.go #1440 / #1473 gap 1); the receiver was the only blind door. Round-1 review probe widened the class: create/update stored `prompt`/`agent`/`scriptPath` on workflow targets unconditionally (only the inline gate `script` object was refused), so a workflow-mode trigger created with a prompt became an **orphan-with-payload** after the FK null — same misclassified 500, same missing audit row, for an API-permitted shape.
- **The boundary gates (round 1):** the receiver-side classifier's premise — workflow-mode triggers carry no routine payload — is now ENFORCED at the API boundary, not assumed: create refuses `prompt`/`agent`/`scriptPath` on a workflow target (a `triggers.go:496`-shaped gate, message in that family's vocabulary), and update refuses the same conflict on the POST-PATCH MERGED view in either direction (payload onto a DAG target, or retargeting a payload-bearing routine to a DAG — the `validateUpdateScriptConflict` analog), so no row reachable through the current API can carry both a workflow target and a dead routine payload. The gate fires ONLY on patches that touch the payload or the workflow target: an unrelated patch (enable flip, rename) on a legacy orphan-with-payload row never re-validates stored state — the #1442/#1467 discipline (the zombie population stays editable for mitigation), with the payload-CLEARING patch as the repair path (retarget+clear in one patch migrates a payload-bearing routine to a DAG). Fixture adjustments in the pre-existing triggers tests rode the pre-gate API shape incidentally (prompt-bearing retarget fixtures / the prompt-rename vehicle on a ghost row); their pinned contracts (the workflow-existence arms, the stay-editable discipline) are unchanged and each adjustment is commented in place.
- **The fix (receiver-side classification + the mint):** a targetless delivery (workflow_id NULL and workspace_id NULL) is classified by the row's remaining signal. A **payload-less** row (post-gate: necessarily a workflow-mode trigger whose workflow was deleted) answers **410 Gone** — the workflow existed and was deliberately deleted; retrying cannot fix it (404 would read never-existed and collide with the receiver's own hook-not-found) — with `target workflow <id> no longer exists; delete or retarget the trigger` when the reference survives (the store-lookup-miss arm also fixed: it was the same bare 500 with no audit row) and `target workflow no longer exists; …` for the FK-nulled orphan, whose id is unrecoverable by then (the FK cleared the reference and the run cascade removed the history). A **payload-bearing** targetless row is honestly AMBIGUOUS — a legacy pre-gate orphan-with-prompt or a genuine routine whose workspace went missing, indistinguishable from the stored row — and now answers 410 with a message naming the ambiguity, minting the failed fire row with the ENGINE's own vocabulary for exactly that row (`{"reason":"trigger_has_no_target","hint":"workflow deleted (FK set null) or routine missing workspace_id"}` — #1440 audit parity); the pre-fix code answered it with the misclassified routine 500 and no audit row at all. Every arm mints the failed fire row the live bug never minted (status failed, actionResult carrying the typed reason, terminal at mint, action_type mirroring the trigger's shape at fire time). Non-NotFound lookup errors stay the platform's problem, not the fire's (#1473): 500, no audit row, no accounting — the same split the scheduler's `fireWorkflowTarget` applies.
- **Stay armed (the recorded decision):** the targetless delivery is a platform-state problem, not the trigger's health — the trigger is never auto-disabled and its failure counter is never fed by these classes; the failures stay visible in `trigger_fires` and the 410 already tells senders to stop (GitHub-style senders do not retry permanent 4xx), so there is no storm for the auto-disable circuit to break. The cron-sourced twin of the same state still accounts toward auto-disable (`#1440` — a cron has no external sender to stop; the circuit IS the stop), a deliberate per-source asymmetry.
- **Pins (born-red on main, both table rows):** `TestWebhookReceiver_OrphanedWorkflowTarget` — the FK-nulled orphan (the live-repro shape: main answers the routine 500 and mints zero fire rows) and the dangling-reference miss (main: `500 "target workflow not found"`, zero rows) — each pinning the 410, the message naming the missing target, the failed fire row with the typed reason, no minted run, and the stay-armed posture; `TestWebhookReceiver_OrphanWithDeadPrompt_ReviewRound1` — the round-1 review finding's receiver pin: the orphan-with-dead-prompt row (the probe's shape) answers 410 + the failed fire row, never the routine 500, never zero rows; `TestWebhookReceiver_TargetlessWithPayload_UnionClass` — the ambiguous class over prompt/scriptPath/agent variants (genuine routine-missing-workspace or legacy orphan): 410, the honest union message, the failed fire row with the engine's `trigger_has_no_target` reason and hint verbatim, distinct from the workflow-class message, stay-armed; `TestTriggerCreate_WorkflowTargetRefusesRoutinePayload` + `TestTriggerUpdate_WorkflowTargetPayloadConflict` — the boundary gates both directions, the payload-clearing repair path, the unrelated-patch exemption, and the two happy paths (workflow target without payload, routine target with payload) proven not over-blocked; `TestWebhookReceiver_OrphanedWorkflowTriggerMessageShape` — the exact wire vocabulary. The existing receiver suite (valid-signature delivery, disabled-trigger absorption, concurrent-run, body-mode mapping/validation/auto-disable) is untouched and green.

## [0.44.42] - 2026-12-12

### Fixed — the phantom-busy class: sessions whose turns died with the pod stayed busy forever (the absent-from-statusz half of the stuck-busy heal)

- **The bug (live-verified 2026-12-11, incident class):** `reconcileSessionState` only ever examined sessions the pod's statusz REPORTS — a session whose turn died with the pod (OOM kill / mid-turn restart; the settle event never reaches the API) and whose child never re-attaches is ABSENT from the report (on pi pods the session list is the aggregator's cell set — sessions with a spawned child), so the healer never saw it: the API's activeSess entry persisted **forever** (the 30-minute Redis TTL refreshes on SSE activity — and the phantom's whole symptom is a connected viewer watching a latched badge), the `session.status=idle` event never fired, and the user's only escape was a manual send per session or a force-recycle (#1505's perpetually-busy workaround). The #892 D2 / "D2-half" fix covered present-but-idle; this closes the absent half.
- **The busy-episode anchor (wsstate):** the active-session store now records a wall-clock admission stamp per entry — `CheckAndAddActiveSession` stamps unconditionally (admission IS the API's busy observation; a re-admission re-anchors a live episode so steering messages never look pre-boot-stale), removal ends the episode. Redis carries the anchor in a PARALLEL hash (`ws:{id}:busy`, written by the same atomic Lua scripts that maintain the set, TTL'd identically, HDEL'd with the member) rather than converting the set to a zset — a new key name is invisible to old replicas during a rolling deploy (no WRONGTYPE window), and a member without a field (the pre-migration window) reads as UNKNOWN and is kept: never worse than the pre-fix behavior.
- **The heal (`healAbsentActiveSessions`):** clears entries the pod does not carry when ALL of — the pod is healthy, the session list is authoritative (`sessions_ok` false is a measurement gap, not an empty set: the #1848 r0 finding 4 posture), and the entry's anchor predates the pod's current boot beyond the attach grace (`UptimeSeconds` is agentd's PROCESS boot, verified live against pid 1 — the epoch the aggregator's truth derives from; a busy flip older than the pod cannot be running on it). Grace is 10 minutes (`phantomHealAttachGrace`), absorbing the boot/attach ordering gap, cross-replica clock skew on the stamp, and UptimeSeconds truncation; the phantom now clears within ~grace + one 60s reconciler tick instead of forever. The clear publishes `session.status=idle` through the ONE discipline both passes now share (`clearStaleActiveSession`): the #786 user-stream copy and the #1817 piece-3 phrase keying, so every open tab drops the badge.
- **Pins (born-red, 4-mutation matrix — each reddening its mechanism):** `TestReconcileSessionState_HealsAbsentPhantomBusy` (absent + pre-boot anchor + healthy + authoritative → cleared + the idle event; a reported-busy sibling survives), `_BootWindowFreshKept` (an anchor 5 minutes BEFORE the boot — inside the grace — plus a post-boot live episode, both kept), `_UnhealthyPodNoOps`, `_SessionListNotAuthoritativeNoOps`, `_UnreachableStatuszNoOps`, `_UnknownAnchorKept` (a zero-time anchor via the `zeroStampStore` stub — the round-0 remediation's addition, so the guard no production read path emits today cannot be silently deleted); store-level `TestInMemoryStore_BusySince_*` / `TestRedisStore_BusySince_*` (stamp born and died with membership in one atomic script, re-admission re-anchors, the orphaned-field cross-join, the pre-migration unknown, malformed stamps read unknown).
- **Also folded:** the stale Epic-63-V2 claim in `reconcileSessionState`'s doc (the queue-wake duty moved to agentd's wake+alert, `outbox_terminus.go`) — the comment now points there. **Audit note for the resume-nudge epic:** on pi pods `session_presence` rows are DIAGNOSTIC-class (never authority — pkg/board/presence.go §3.4), so the durable "was active before the restart" witnesses are the API's activeSess ledger (this fix bounds its error) and the CRD's pre-restart projection; the turn-events leg never writes the ledger (its only idle input is the statusz poll). The CRD leg's no-phantom property is pinned (`TestCheckAgentHealth_DropsSessionsAbsentFromNewReport` — a session absent from the pod's new report is dropped on the next successful poll, with the existing unhealthy-hold pins alongside).

### Added — the self-scoped `refresh_workspace` MCP tool: an agent re-creates ITS OWN pod without bothering the human (tsk-rugged-porcupine-seizes)

- **The feature**: one agentd tool (the `mcp_tools.go` family) for the agent that knows its pod is wedged/degraded/leaky and wants a clean restart. It rides the EXISTING refresh-compute path end-to-end — `RestartGeneration++` → controller re-creates the pod against the same PVC (~15-20s, #1505 user-consented force semantics: in-flight turns are cut by design, the receipt's loud self-termination text is the agent-facing consent). No controller, CRD, or service change: the API-side addition is one internal route (`POST /internal/v1/automation/workspace/refresh`, the SA-token TokenReview channel the board directives ride) that resolves the pod (SA principal → workspace → owner) and delegates to the EXISTING user-path `RefreshWorkspaceCompute` under that owner — every #1505 force-marker stamp, suspended-resume leg, conflict-retry, and audit line flows through unchanged. No adapter/seam verb, no SDK surface, no frontend: the pin-gate interfaces are untouched by design (the story's argument — the tool is agentd-side plus the one API automation call).
- **The scoping is STRUCTURAL, not policy**: the tool takes NO workspace identifier — zero parameters through which another workspace could even be addressed. `workspaceId`/`workspace_id`/`workspaceID`/`workspace`/`targetWorkspaceId`/`target_workspace_id`/`target`/`sessionId`/`session_id`/`id` are refused UNCONDITIONALLY at dispatch (not behind the board strict-args rollout flag — a flag-off tolerance would make self-scope a policy), with the teaching error (re-emit with only `reason`). The schema advertises exactly one property, `reason`, and the wire request carries the pod's own WORKSPACE_ID from pod env (the `rename_workspace`/`automationDeps` rule) — the API's `resolve()` re-derives the workspace from the SA principal and 403s any mismatch. The REST user path (owner-verified) remains the only cross-workspace refresh surface.
- **Receipt, then fire** (the ordering pin): the tool answers IMMEDIATELY with the receipt (the grace window, the fire deadline, the resume semantics — `#2222` turn-resume re-drives an interrupted turn), and the ONE restart request leaves only after a bounded grace (default 45s, `LLMSAFESPACES_REFRESH_WORKSPACE_GRACE_MS` test override): the calling agent gets its tool result back, can finish its thought and commit, and dies knowing the plan — the exchange can never vanish into a pod death.
- **Idempotence-in-grace**: a second call while a cycle is armed returns the ORIGINAL receipt byte-for-byte (struct marshal — deterministic), never a second arm, never a second generation bump. A FAILED fire clears the armed state so a later call can re-arm honestly (the tool cannot wedge for the pod's lifetime when the platform was unreachable).
- **The reason is required and typed**: ≥16 characters (an accidental refresh must be impossible to emit), ≤512. It lands in the restart-marker family, on BOTH planes: the pod-local family member (`markerPathFromEnv()` — PVC-backed in single-container mode, so the next boot's attribution log says why the stack came back) and the PVC twin `<platform-dir>/last-restart-reason.json` — the plane that survives the pod recreation in EVERY mode, and the shared source the epic's resume-nudge story reads to compose its post-restart wake text. The typed enum member is `agent_refresh`; the free text rides the new `agentReason` marker field. Marker writes are best-effort by construction (the family's M3 posture — a degraded PVC must not veto the one recovery action a degraded pod has).
- **Pins** (born-red, mutation-verified): the catalog shape (schema admits exactly `reason`; guidance: TERMINATES, ~45s grace, ~15-20s rebuild, #2222, self-scope, ≥16 chars, idempotence), the strict-args refusal (10 spelling subtests, refusal disabled → 10 red), receipt-before-fire (fake-API: 0 requests at return AND at t+250ms with grace 800ms; grace removed → red), structural self-scope (the one request carries exactly the pod's WORKSPACE_ID + SA bearer), idempotence (replay byte-equal, one POST total; pending-replay removed → red), the typed marker (both planes, `agent_refresh` + `agentReason`; marker write removed → red), the reason floor (floor lowered → red), the failed-fire re-arm, and the API-side suite (delegation-as-owner, 401/403 auth matrix, the SA-principal mismatch 403, 409 conflict passthrough for Terminating, 503 unwired, reason cap, FailClosedRefresher 500; resolve() bypassed → 6 red). The router's OpenAPI contract gate row landed born-red as required (the route is internal, SA-token class).

## [0.44.41] - 2026-12-11

## [0.44.40] - 2026-12-11


### Added — the message-integrity class guard (the regression suite for every bug where server-side code mutates user-visible message content)

- **The class**: any component that modifies user message content between "user sends it" and "consumer reads it" breaks a downstream consumer's assumption. The named instances: #2257's keyed delivery marker embedded in prompt text (broke the LLM's prompt, the history render, and the frontend's optimistic matcher — `messageIdentityKey = role|text` never matches an annotated body), mid-turn kills surfacing partial results / orphaned tool calls, and reconnect replays serving messages out of order.
- **The suite** (`pkg/agent/pi/message_integrity_test.go` + `message_integrity_guard_test.go`, API arms in `api/internal/`): `TestPromptPurity` (the prompt command's message is the caller's text byte-for-byte — special characters, newlines, NUL/control bytes, unicode, the retired marker grammar quoted mid-text AND as the user's own final line), `TestMessageRoundTrip` (the body survives persist→reload on every serve path; a pre-#2273 LEGACY record renders byte-as-persisted, marker included — the documented upgrade trade-off pinned as a contract), `TestOptimisticMatch` (the persisted body keys identically to the optimistic render, on the transcript AND the SSE timeline — the test that would have caught #2257's marker embedding), `TestMetadataIsolation` (delivery keys and identity stamps in metadata channels — the ledger record's own fields, entry ids, the outbox's `ClientMessageID` — never `parts[].text`; every internal-data field enumerated), `TestKilledTurnRendersClean` (the killed turn's last SSE event is the terminal error — the interrupted state — never a partial result; result-less toolCalls render pending; the durable tail classifies interrupted), `TestSSEReplayOrdering` (messages sent during a disconnected period appear after earlier messages, chronologically, on warm and cold reads + the eventbroker replay ring), and the reflection GUARD `TestMessageTextPositionGuard` (an EXACT field inventory over `session.Message`/`Part`/`Event` forces conscious classification of every future contract field; a reflection-exhaustive walk fails on any internal-marker grammar in any string position, including fields added tomorrow).
- **The ruling it pins** (the #2273 adjudication, landed as #2278 — this suite guards it from the outside): the only place the class can enter is a WRITE, so the serve boundary is byte-exact in BOTH directions — nothing may ADD internal data to a served body, and NOTHING may STRIP, including a trailing line that looks exactly like the retired marker grammar (a serve-time strip is provenance-blind: a legacy transcript's plumbing marker and a user's typed lookalike are byte-identical — the round-0 review validated the strip eating real user text, and the corpus locks the verbatim contract against exactly that).
- **Born-red proof**: the mutation matrix (`scripts/message_integrity_mutation_matrix.sh`) breaks each guard and runs the tests that pin it — 16/16 RED, including the two rows that re-invent the round-0 strip (the false-positive shape goes red on the trailing-grammar corpus), the two rows that break #2278's own lane from this side (the keyed metadata scan removed; the admitter's write re-annotated — #2278's `TestPiRedeliveryResolvesByDeliveryKeyMetadata` / `TestPiAdmissionTextSurfacesAreBare` catch them), and every `go test` carrying `-timeout`.
### Fixed — the idle-child attach leak: the reap sweep + the archive-wired release (#2265's missing shrink legs)

- **The incident**: this pod (pi workspace 08d4585f, v0.44.38, supervisor boot 2026-12-11 04:00) ran 53 live `pi --mode rpc` children by 04:46 — ~110MB RSS each ≈ 5.8GB of the 8GB cgroup — while only ~6 sessions were ACTIVE; 47 of the 53 children had NO transcript file at all. v0.44.37's fleet lifecycle (#2265) bounded ADMISSION, but nothing ever SHRANK the live fleet: the population regrew within minutes of every pod boot (21 children within 90s of the 04:00 boot, 21 more at 04:40–04:42). The arc completed in real time while this fix was being written: 54 attached children at 05:23 → 155 at 07:05 with available memory down to 871M; three worker sessions died mid-turn at 05:43 (this story's own implementer among them); the operator hand-released 154 children through the bridge's `POST /v1/pi/sessions/{id}/release` (the #2265 M1 release leg — the exact mechanism this story formalizes, driven by hand because nothing drove it) and memory recovered to 8.3G. The growth driver was observable in the released set: mostly transcript-less/stale sessions held by SSE subscribers.
- **Root cause — three growth drivers, one missing shrink**: (1) the bridge's `/v1/pi/sessions/{id}/events` SSE endpoint attaches a child BY DEFAULT (`attach=0` is the opt-out) — every reconnect-storm subscriber re-attaches the whole sidebar at pod boot; (2) the Archive handler sets the DB marker + publishes SessionArchived, but NOTHING in the sidecar ever called the bridge's release endpoint (the #2265 M1 leg existed uncalled on the user/agent archive path — the board's terminal auto-archive was its one and only caller, platform-side); (3) a create_session whose prompt never landed leaves a spawned child with no transcript, no turn, forever. Admission control bounds new claims; nothing retires attached children.
- **The reap sweep** (`cmd/workspace-agentd/pi_reap.go`, NEW): one pass per healthPass tick releases every attached child that is ALL of: not busy (the aggregator's settle-contract busy truth — an in-flight turn is never reaped), not recently commanded (the prompt-race guard: a command through the handle within the TTL marks the child spoken-for — the supervisor's own health polls deliberately bypass the handle or the fleet would never idle), and transcript-stale (the session `.jsonl` mtime older than the idle TTL) or never-prompted (no transcript file, past the grace window measured from attach). Release rides the policy's existing rpc.md graceful ladder (stdin EOF → bounded grace → SIGTERM → SIGKILL); the transcript survives untouched; attach-on-demand re-spawns at the next rpc call (#1627 reversible contract holds on every path). Knobs: `LLMSAFESPACES_PI_IDLE_REAP_SECONDS` (default 900), `LLMSAFESPACES_PI_NEVER_PROMPTED_GRACE_SECONDS` (default 300), `LLMSAFESPACES_PI_CHILD_CAP` (the observability budget, default 16). The zero-value config is unarmed — direct constructions and explicitly-disabled deployments keep today's semantics byte-identical; `newPiSupervisorFromEnv` arms it from the environment. Review round 1 folded: every release decision now RE-READS the guard truth immediately before releasing — `reapSpokenFor` under the policy lock (the map entry's identity, the aggregator's single-cell busy truth, a fresh `lastCommandTime`): the releases are BLOCKING (~15s per child; the 155-child storm drain spans minutes between the first candidate's snapshot and the last candidate's decision), so pass-start truth alone let the sweep reap a child that was just commanded or just went busy mid-pass — the race window is now µs, and the drain order is deterministic (sorted session ids).
- **The archive-wired release** (`cmd/workspace-agentd/pi_fleet_release.go`, NEW): the sidecar's pi harness branch installs the archived-release hook over the loopback seam (`installPiArchivedRelease`) and a periodic loop (default 60s, `LLMSAFESPACES_PI_ARCHIVED_RELEASE_SECONDS`) fetches the platform's archived set (the existing `fetchArchivedSessionSet` seam, pod-identity auth, silent degrade) and hands EVERY archived id to the hook each pass — releasing is idempotent bridge-side, so the full-set-every-pass shape is self-healing: a failed release (bridge restarting) retries on the next tick without diff state, and the boot reconnect storm converges within one interval. The SSE stream stays open for reads (the hub fans out from the aggregator, which needs no child); unarchive + a new prompt re-attaches on demand. Opencode sidecars install NO hook — the loop stays unwired there (no per-session processes to release).
- **Observability**: `PiChildFleet{live, cap}` lands on healthz, statusz, and the bridge's status surface — the count-vs-cap line the incident's debuggability gap named (the 53-vs-6 shape was a manual `ps` discovery). Cached state only (the harness-status store's last poll — US-22.1's no-I/O contract); never affects Healthy — a fleet over budget is a reap/admission question, never a liveness one.
- **Pins** (born-red, mutation-verified — 4 mutations, each reddening its mechanism's pins): `TestIdleReap_DropsFleetToActiveSet` (the fleet drops to the active set after the TTL), `TestIdleReap_BusyChildNeverReaped` + `TestIdleReap_FreshCommandGuard` (the two guards), `TestIdleReap_UnarmedZeroConfigKeepsSemantics` + `TestReapConfigFromEnv`, `TestHealthPassDrivesReap` (the healthPass wiring), `TestReapObservability_BridgeStatusAndStatusz`, `TestArchivedSessionSSESubscriptionHoldsNoChild` (subscribe → archive → child released, the stream stays readable — #1627), `TestArchivedReleaseLoop_TicksAndReleases` + `TestArchivedReleaseHookNil_Inert`, `TestReconnectStormDoesNotReattachArchivedAndNeverPrompted` (restart + the boot reconnect storm), and `TestSidecarPiBranchWiresArchivedRelease` (the construction-site source-scan pin — the pi branch carries the hook install AND the loop start, the opencode arm carries neither). Review round 1: `TestIdleReap_MidPassCommandNotReaped` (born red — the pre-fix snapshot-only guards reaped a child commanded through its handle mid-pass while the sweep was parked in an earlier candidate's blocking release; the pin's fake child lingers on stdin EOF via the new `PI_FAKE_EOF_DELAY_MS` fixture knob), plus two pre-existing -race hygiene folds in the PR's own new tests (the release-loop pin now joins its goroutine — an unjoined loop could read the package hook past its test's lifetime, racing the next test's write; the reconnect-storm pin's idle margin 800ms → 3s — under -race the blocking ladder's teardowns alone ate the old margin, 5/5 red on the round-1 head).

### Fixed — opencode 2.x workspaces could not send messages: the pod-side admission + actor arms still spoke the deleted V1 routes

- **The incident** (2026-12-11, live): every message to an opencode 2.4.5 pod failed — outbox rows `"agentd terminus: attempt N failed"`, ledger rows `"admission exhausted retries"`, and the synchronous chat POST equally dead. The 2.4.5 port fixed the API-side adapter but never touched the pod-side **authority seams**: the admitter (THE production message path: outbox → terminus → ABI Deliver) POSTed the V1 `/session/{id}/message` route that 2.x deleted (405), and the actor's session verbs (the Act-send the chat's sync POST rides, plus interrupt/create/rename/delete) hand-rolled the same V1 routes. Fourth appearance of the arms-exist-but-production-routes-around-them class (#2238, #2255, #2276).
- **The fix** (the store reader's own dispatch idiom — the shared `askGen` construction pin, V1 arms byte-identical below the dispatch): the admitter's 2.x arm posts the 2.x inbox prompt with the flat body `{text, delivery:"queue", id: messageID}` — the entry-derived messageID IS the inbox id, preserving the V1 keyed-upsert idempotence (live-verified: same-id re-POST is a no-op; spike §8); queue delivery is the V1 admit-and-schedule translation (spike §9.3). The actor's V2 arms (Send — the ported prompt + bounded-await sync-send translation; Interrupt; Create; Rename; Delete) route through the ONE harness-selection point (`seamClientWithPassword` — the mcp_seam_selection pin's rule).
- **Pins**: the fake 2.x agent (V1 routes 405, the live-validated 2.x shapes incl. the keyed inbox) with born-red actor pins (all five verbs 405 pre-fix — the incident's mechanism), the admitter's keyed-prompt pin (admission + model-set + the re-drive no-op), and the pre-fix mechanism itself (`TestOpencodeAdmitter_V1Route405sOn2x`).
- **Findings recorded for follow-up lanes** (in the worklog): the zombie sweep's V1 list + part-write routes (dead on 2.x, fails closed), the legacy `/session/status` poll surfaces.
### Fixed — the board-subscriptions landing review round 0: the wake-delivery robustness legs
### Fixed — the board-subscriptions landing review rounds 0–1: the wake-delivery robustness legs

- **The pi-bridge dedupe ledger un-admits on forward failure**: the #2257 admission keyed the command before forwarding it — a first delivery failing at attach/forward (the child-restart 502 class) poisoned the key for the TTL, and the worker's legitimate retry was answered with the synthetic `handled` envelope while the record acked `delivered` with zero wakes landed (the LOST-wake anti-pattern #2257 exists to prevent). The admit is now provisional: an attach/forward failure un-admits (the retry re-admits and reaches the child); a forward that succeeded keeps the key (the at-most-once-per-key contract). Pinned by `TestPiBridgeDedupe_RetryAfterAttachFailure`.
- **The derived-flip latch is an atomic compare-and-set**: the read-modify-write shape let two API replicas (the chart's default `replicaCount: 2`) draining near-simultaneous triggers for one drained epic both observe the false latch and mint under two distinct flip ids — two wakes for one drain. `CASEpic` runs the read-compare-write as ONE Redis operation (Lua): exactly one caller ever wins a false→true transition, the loser's trigger mints nothing, and the never-observed leg initializes without firing. Pinned by `TestFlipLatch_CASFireOnceAcrossRacers`.
- **The subscriber cap admits atomically**: the cap's count-then-insert was a TOCTOU — concurrent final-slot admissions (distinct subscribers, two replicas) both read 31 and both inserted, overshooting the 32 storm backstop. The admission (cap + upsert) now runs under a per-entity advisory xact lock in ONE transaction (`replaceBoardConfigDefaults`' discipline): the cap sees every committed predecessor; an existing subscriber's re-subscribe stays the idempotent upsert. Pinned by `TestSubscriptions_CapConcurrentAdmissions`.
- **The drained-flip pin is deterministic**: a trivially-satisfied `recordCount==0` assert ordered the test's state mutation before the async drainer had read the state (the flip could fire under the wrong trigger's id — a latent flake the battery exposed); the `flipReads` observation counter sequences the mutation, replacing the sleeps it used to lean on.


### Added — board-entity subscriptions E2E (design 0076, the acceptance pin): the pi-session wake flow joined across TWO real processes


- **The wake worker's delivery attempts are serialized across replicas (round 1)**: design 0076 §7 sanctions double-attempts, but the loser's POST was refused at the admission with the synthetic `handled` envelope — mapped to SUCCESS end-to-end — so the loser acked the record `delivered` while the winner was still mid-forward; if that forward then failed (the child-restart 502 class), the record was terminal and the wake was silently lost with a delivered ack. The record's store gained a cross-replica **attempt lease** (`ClaimAttempt`/`ReleaseAttempt`, `SET NX EX`, dash-prefixed outside the outbox's scan family): one replica's worker owns a record's POST while the lease holds, every booked outcome releases it (the backoff window governs the retry), and a crashed holder's lease lapses with its TTL. Born-red pinned by `TestBoardWakeWorker_AttemptLeaseSerializesReplicas` (the neutered lease lets B's no-op POST land and ack early — RED; restored — GREEN).
- **The two-process pin** (`api/internal/app/board_sub_wake_e2e_integration_test.go` + `cmd/workspace-agentd/board_sub_wake_child_test.go`, both `-tags integration`): Go's internal-package rule splits this flow across a boundary nothing bridges in one process — the real backend (matcher/outbox/worker/compose, `api/internal`) vs the real agentd arm (the MCP surface with the #2258 header seam and the pi bridge's #2257 admission ledger, package main) — so the e2e runs BOTH halves as real processes joined over the two HTTP seams they share in production. The parent hosts the full backend exactly as `app.go` wires it (real Postgres, the real engine + shared registry, the bus-ARMED publisher chain over miniredis + the real eventbus, the real matcher/outbox/latches/worker, the real `PodAutomationHandler` routes); the child is the real `mcpHandler` + the real pi bridge + the scripted pi fixture child, spawned via `go test -c` in server mode (`E2E_BOARD_WAKE=1`; no-ops otherwise).
- **The pinned flow**: a pi session subscribes through the REAL MCP surface on the `X-LLS-Caller-Session` header (#2258's leg, live-proven born-red); the worker moves the story's stage through the real worker route (claim-token-guarded, session-attributed — the wake's actor names it); the pi session's next turn carries EXACTLY ONE wake whose agentmessage-v1 sentinel **parses** with the charter's seven fields (`mode: "board-wake"`, entity, entityId, from, to, actor {kind, session}, eventId) and whose prose names the event id; a re-POST of the same wake with the same event id as the dedup key **no-ops at the admission** (child never reached, transcript still one wake — the #2257 miniature), as does the worker's own last-mile retry; the same flow from an opencode session (the origin-plugin identity path) answers **byte-identically**; and a `→ done` transition wakes every remaining edge, deletes them, and a replayed move mints nothing.
- **Born-red, through the real processes**: the naive at-least-once shape (`boardWakeSendDedupKeys=false`) FAILS the redelivery leg (the session sees 2 then 3 wakes); the pre-#2258 seam (`callerSessionDerived` neutered) FAILS with the incident's refusal verbatim ("no caller identity: …"). One seam is stubbed and recorded: the transport's pod-IP/fixed-port resolution (a shared host cannot bind the harness port — the sandbox's own agentd holds it) — the PROTOCOL leg (the dedup-key threading) rides the production `pi.NewLoopbackTransport` end to end.

### Added — board-entity subscriptions SURFACES (design 0076 §9): the unified MCP verb pair + REST parity

- **The unified MCP tools** (`subscribe_board` / `unsubscribe_board`, ONE verb pair — entity-typed, NOT three per-entity tools): `entity` accepts `story` (canonical) and `task` (the wire spelling) — both mapping to the wire enum `task` — plus `epic`/`project`, case-insensitive; `entityId` is the short id phrase/UUID (the #1663 near-miss machinery — a near-miss refuses with a did-you-mean); `events?` the per-kind closed vocabulary (§5). Identity rides the #2258 seam — the pair joined `boardStampSetTools` and the plugin's `INJECTED_SESSION_TOOLS` in lockstep (the generative parity pins hold them); the caller resolves injected-only (`resolveSubscriptionCaller`, #1849 — a wrong guess registers a wrong durable edge) AHEAD of the automation seam and is the SUBSCRIBER on the wire (audit-attributed, the manager family's dispatch discipline; §4.6's subtask exclusion at the agentd over the harness lineage + re-run at the platform's session_index consult).
- **`list_subscriptions` EXTENDED** (name unchanged, additive): the agentd merges its local session registry (`subscriptionRowsFor`) with ONE internal-seam consult for the caller's board edges — the response gains a `board: [...]` section (entity kind, the agent-facing short id, project, events, created_at); a failed consult degrades LOUDLY (`board_warning` — the session half still answers, the missing half is never silent).
- **REST parity** (`/api/v1/me/board/subscriptions`): POST arms an edge (`sessionId` is the subscriber — phrase/raw via the session_index consult scoped to the entity's workspace; required: a wake edge lands in a session's thread, a REST caller is a human), GET lists (omitted = the user's every edge R7; `?sessionId=` = that session's), DELETE `:subId` is idempotent (`{"status":"not_subscribed"}` on absence). The wire enum is `task|epic|project` (a REST "story" refuses loudly naming the wire term). The internal automation twins (`/internal/v1/automation/board/subscriptions*`, pod SA token + sessionId) speak the same registry with the pod's workspace perimeter; app.go hoists the ONE shared registry so every admission — whichever surface armed the edge — rides the backend story's subscribe-time latch observer.
- **The surfaced guards + SDK**: §4's admission guards render through `renderBoardError` (the frontend's guard vocabulary gains `entity_terminal`, `subscription_cap`, `subscription_kind`, `subscriber_subtask`); `sdks/openapi.yaml` carries the three routes + schemas (spec validate + the spec's structural tests + `TestOpenAPIRouterContract` spec↔router parity green; the TS ABI stub tree untouched — no proto change, the freshness gate stays green by construction).
- **The §11 surface pins**: 12 agentd MCP pins (catalog/wire-discipline/identity/vocabulary/near-miss-passthrough/idempotence/merged-listing/loud-degradation + the pi-shaped header-bearing identity pin from the REAL production pi wiring fixture) + 9 REST contract tests over the real router + the parity-matrix/guard-code/automation-twin representative pins. Three mutation legs verified RED→GREEN (identity resolution neutered, the merged board section neutered, the subtask guard neutered).

### Added — board-entity subscriptions backend (design 0076 §3–§8): story/epic/project watch edges mint idempotent session wakes

- **The registry** (`board_subscriptions`, migration 000065): (entity, subscriber) edges with a per-kind closed event vocabulary, upsert-on-re-subscribe, terminal-entity/cap guards — `pkg/board/subscriptions.go` is the store (the matcher's consult is ONE indexed read resolving the direct entity's edges AND the parent epic's; terminal transitions DELETE the entity's edges after the wake mint; the dead-subscriber and orphan sweeps).
- **The source** (`board_subscription_matcher.go`): the matcher WRAPS the installed EventPublisher chain (`publishCommitted` — post-commit, both bus postures, NO new consumer group) behind a bounded hand-off (256, single drainer, drop-LOUD on overflow — a lost wake is recoverable, a blocked board write is not). Self-actor suppression, the events filter (done/failed are refinements of stage_changed), and the derived flips (epic drained/completed) firing on the LATCH FLIP only — latches in Redis `boardsub-flip:{ws}` (dash-prefix; boot + subscribe-time init-if-absent), deterministic ids `flip:{triggeringEventID}:epic_drained|epic_completed`.
- **The outbox** (`api/internal/services/boardsubwake`, the #2152 asknotify pattern): Redis HASH `boardsubwake:{ws}`, record key `{subscriber}:{eventID}`, Lua single-insert mint deduped across ALL statuses (a terminal record blocks re-mint — the duplicate-event belt), ChannelState ledger, backoff 1m×2 cap 15m, MaxAttempts 10, TTL 24h+6h, LOUD expiry (warn + expvar — advisory wakes, no email).
- **The worker** (`board_wake_worker.go`): 30s pass over DiscoverBoardWorkspaces; delivery over the directives' V1 sender (detached `POST /session/{subscriber}/message` — a busy target queues at the turn boundary, the queue-wait IS the wake); the agentmessage-v1 sentinel in mode `board-wake` with §6's five fields; per-subscriber 60/h bound; dead-subscriber 404 ⇒ record terminal + every board edge dropped + loud warn; the lazy orphan sweep (archived projects stop ALL wakes).
- **The #2257 last mile**: `session.SendOpts.DedupKey` (additive) rides the opencode V1 body (`dedupKey`) and the pi prompt command (`dedupeKey`); the agentd's pi-bridge session-message admission keeps a bounded per-session recent-key LRU (256/24h) and re-admission of a seen key no-ops 200 (`handled` envelope, child never reached). The wake POST carries the stable event id — a retry landing after a successful turn no-ops, never creates a sibling (born-red pinned: the naive at-least-once shape double-delivers).

### Fixed — #2258 pi sessions get the session mesh: send_message / subscribe_session resolve the caller identity through the harness-neutral MCP choke point (no plugin dependency)

- **The gap**: `send_message` and `subscribe_session` need to know WHICH session is calling (the return address / the subscriber edge), and that injection rode the **opencode origin plugin** (`lsp_injected_session` stamped per tool call) — structurally absent on pi pods. From a pi session: `send_message` refused with `no origin: … the workspace's opencode plugin is absent or outdated (degraded pod)` and `subscribe_session` with `no caller identity: …` — pi sessions could create and inspect peers but not message them or watch them (the asymmetry the issue called the session-mesh gap; the same pi-parity family as #2245/#2252).
- **The seam (harness-neutral, the one the board's audit attribution already owns)**: the MCP **dispatch choke point** (`mcpHandler`'s tools/call arm) now derives the calling session connection-side and stamps it into the argument map under the SAME `lsp_injected_session` key — one key every identity consumer already reads: send_message's origin, subscribe_session's caller, create_session's subscribe arm, session_metadata's default scope, the delete tools' self-guard, `boardManagerSession`'s audit actor, and the board advance ledger's choke-point stamp (pi board tools gain advance attribution for free). The connection-side source is one HTTP header — `X-LLS-Caller-Session` — that the harness's MCP client sends on every JSON-RPC request; on pi pods the value comes from the supervisor (each per-session child is spawned with its session id in `LLMSAFESPACES_CALLER_SESSION`, `piChildCmd`, and mcp.json's platform entry renders the header as `"${LLMSAFESPACES_CALLER_SESSION}"` — pi's documented env expansion in header values, verified against the pinned binary: header present on initialize, notifications, tools/list, and tools/call). No plugin anywhere.
- **Parity by construction**: the choke point stamps EXACTLY the plugin's stamp set (`boardStampSetTools`, the INJECTED_SESSION_TOOLS mirror — parity-locked by the existing plugin-file scan test), keyed by the ORIGINAL wire name (alias-named calls stay unstamped, as on opencode); the platform derivation OVERWRITES any model-supplied copy (the plugin's unconditional-overwrite posture) — and on a header-bearing connection a value that fails derivation STRIPS the model-emitted key, so an unattested origin can never ride the args as `"injected"`; no header (the opencode leg — its entry carries none) leaves the arguments **byte-identical**. The derivation itself verifies before stamping (format guard, then `SessionExists` over the harness-keyed seam client, cached per value with a 30s TTL — fail-closed: an unverified id never stamps), and children with no single session identity (the ephemeral control child, the single-process policy's shared child) carry a non-empty placeholder (`unattributed.control`) — pi refuses to resolve an unset/empty header env, which would kill the whole MCP server for that child — which the format guard drops, leaving those pods exactly at today's behavior instead of regressing their MCP surface.
- **Born-red (mutation-proven against the pre-fix tree)**: `TestPiSessionMesh_SendMessageDeliversWithPiReturnAddress` (the delivered message carries the pi session's sentinel return address — pre-fix: `no origin: …`), `TestPiSessionMesh_SubscribeSessionArmsWatchEdgeAndWakeFires` (the watch edge arms, list_subscriptions shows it, and the wake FIRES on the watched session's turn end — pre-fix: `no caller identity: …`), plus the supply pins `TestPiChildCmd_CallerSessionEnv` / `TestPlatformMCPPentry_CallerSessionHeader`. The seam itself is pinned harness-neutrally in `mcp_caller_identity_test.go` (stamp/no-header-untouched/overwrite-and-strip/format-guard/unknown-id/alias-parity/TTL cache + full-chain send/subscribe through the REAL handler), and the opencode leg's byte-identity is held by the existing #1849/#1465 pin families plus `TestMCPHandler_NoHeader_OpencodePathByteIdentical`.
## [0.44.39] - 2026-12-11

### Fixed — #2273 the delivery key rides message metadata, not the prompt text (the #2257 marker's token cost, UX leak, and optimistic-match break)

- **The incident**: #2257's idempotency fix embedded the delivery key as a trailing `[lls-delivery-id: msg_…]` line inside the prompt text (`pi.WithDeliveryKey`) — the only keyed channel pi's pinned wire persists. Three regressions from one marker: the line rides EVERY replay into model context (~30 tokens of internal plumbing per message, forever), it IS the persisted body the chat renders (the user sees the marker in their own bubble), and the mutated body never matched the frontend's optimistic render — the optimistic bubble and the annotated persisted message rendered side by side (the duplicate-message regression the operator's triage named).
- **The fix**: the prompt pi receives (and persists verbatim as the user entry, replays into model context, and serves back in history) is the delivery's BARE text, byte-exact. The key rides the delivery plane instead — the admitter's `messageID` parameter (a separate field ALONGSIDE the text, the opencode leg's wire-id shape) plus a new durable `DeliveryLedger` (`pkg/agent/pi/deliverykey.go`): one JSONL per session under the platform/ PVC dir, ONE WRITE-ONLY APPEND per admission (`{deliveryKey, text, at}` — the JSONL entry's fields, never `parts[].text`; no wire read is added to the admission path).
- **The oracle** (`piResolveAdmittedEntry`): pass 1 is now the keyed metadata scan — a re-drive finds its key's record, then resolves its own prior landing as the FIRST user entry carrying the record's text at/after the record's admission-start (unwindowed, collision-free: a later same-text landing is another delivery's). Pass 2 (the windowed text scan, now bare-to-bare) remains the fallback: a record that could not be written, a pre-#2273 write, an agentd death between prompt and record. The #2257 fail-closed read posture is untouched, and the session-delete actor forgets the session's records.
- **The strip logic is gone** (`WithDeliveryKey`, `DeliveryKeyLine`, `stripDeliveryKeyLine` removed; `verifyScan` and the title fallback compare/render the user's text directly): nothing writes markers, so nothing strips them — and nothing may invent a strip: a user who literally types a marker-lookalike line keeps it, delivered, served, and titled verbatim (the pre-fix strips ate exactly that text and misread the delivery as absence — re-arm, re-send).
- **Pins** (born-red, mutation-verified): `TestPiAdmissionTextSurfacesAreBare` (the prompt, the persisted entry, and the served transcript are the bare text byte-exact + the metadata record exists and resolves), `TestPiRedeliveryResolvesByDeliveryKeyMetadata` (the keyed exact correlation vs the newest same-text sibling; mutation A — pass 1 disabled — goes red `fp1 ≠ fp2`), `TestPiRedeliveryAfterAnsweredTurnNoOps` (#2257's no-op contract; mutation B — the whole oracle disabled — reproduces the sibling mint `expected: 1, actual: 5`), `TestUserTextIsNeverStripped` (the no-strip rule at every read surface), and the `DeliveryLedger` mechanism pins (round-trip, newest-wins, defensive scan, degraded shapes, path-safety). Review round 1 folded: the DeleteSession-forget pin (`TestPiDeleteSessionForgetsDeliveryLedger`, mutation-verified RED) and the honest record-invariant comments.

### Fixed — the #1530 probe follows the plugin's 2.4.5 directory move (the freeze-pin CI lane green on main again)

- The opencode 2.4.5 re-advance (#2255) moved the origin plugin from the single file `llmsafespaces-origin.js` to the plugin DIRECTORY `llmsafespaces-origin/index.js` and rewrote it as a dual-generation artifact — but the #1530 arg-mutation falsification probe still imported the old path: the freeze-pin CI lane was red on EVERY main run since (module-not-found). The probe now supplies the host-provided `@opencode/plugin` via a registered resolve hook (the host's loader interception, replicated under plain node) and exercises BOTH generation arms — the V2 pinned arm (`ctx.tool.hook`, the one-mutable-event shape) and the V1 rollback floor (`server()`'s 1.x hooks) — with every leg (A1–A4) on both arms and startup shape guards (exactly one V2 hook, a callable V1 arm).

### Added — the TLA+ models of the sprint-board engine and session-state propagation (TLC-verified)

- `spec/tla/` — two formal models with complete state-space verification: `SprintBoard.tla` (claims/leases/verdicts/escalation/rearm/deps/cooldowns, 6 safety invariants over 1,520 states) and `SessionPropagation.tla` (the settle contract, at-least-once delivery, the idempotent consumer, the restart machinery, 5 safety invariants + 2 liveness properties over 1,002 states). Every invariant maps to a live-incident class; four mutations verified load-bearing (unordered consume, pre-#2257 re-apply, unbounded ack loss, the #2223 later-consult).

### Fixed — #2155 the inbox zombie

- Harness-side ask resolutions terminalize the inbox record — the whileAway zombies (24h) are gone.

### Fixed — pi manual compaction failed at the probe-sized deadline while pi finished the work

- **The incident** (2026-12-11, live): `/compact` on a pi workspace returned `502 internal: pi call "compact": context deadline exceeded` after ~54s — while pi's compaction completed 3 seconds later (transcript record + `MESSAGE_TYPE_COMPACTION` event). pi's compact RPC is synchronous: the response envelope arrives only after the summarization LLM turn (57s measured on a full-context session), but the call path truncated it at the 30s `piCallTimeout` default (sized for state probes; HTTP client deadlines never cross the bridge wire, so the child default always applied). A retry would ALSO have failed: pi's `success:false "Already compacted"` verdict surfaced as a 502 instead of the goal-state success.
- **The fix**: one shared wire-side budget — `pi.CompactCallBudget` (10 minutes, the boundary watcher's own bound for the same operation) — applied at both ends: the child's no-deadline default is command-aware (`compact` → the compaction budget, everything else keeps the 30s probe default), and the shared bridge session client routes compact onto a compact-budget doer in both transports (the #1372 full-LLM-turn ruling, one command wide; the caller's context stays the tighter boundary). pi's benign compact verdicts ("Already compacted", "Nothing to compact (session too small)") now map to success at the seam — every pi compact caller (idle arm, boundary watcher fire, MCP tool) inherits it; "No model selected" and unknown verdicts stay errors.
- **Pins**: the slow-compaction survival pin at test scale (the incident's exact mechanism under tightened budgets), the compact-only promotion contrast, the slow-doer routing + both production constructions, the benign/actionable verdict families at the seam AND e2e layers, and the budget mapping's production values.

## [0.44.38] - 2026-12-10

### Fixed — #2276 the 0.44.36 history incident: the registry factory's AdapterV1 wrap + the 2.x page-size/cursor seam

- **The incident**: since the v0.44.36 roll, every opencode 2.4.5 pod cannot load chat history — `GET /api/v1/workspaces/{id}/sessions/{slug}/message → 502 "failed to fetch history"` (the V1 parser choking on the 2.x SPA HTML catch-all), plus the session-index count walk 400'ing on every page. NOT opencode 2.4.5: the DB migration is intact and its API serves history fine (live-verified on the reporting pod).
- **Root cause 1 — the dispatch the port built was dead code in production**: the 2.4.5 port put the generation dispatch (resolve → `/api/info` probe → `isV2Server`) on the shared `*Adapter`, and the pin gate proved it green — but `register.go`'s factory (the one construction the HarnessRouter serves for EVERY opencode workspace) wrapped the base in `NewAdapterV1`, whose GetHistory/GetHistoryPage/VerifyDelivery overrides hardwire the V1 store. The gate never constructed through the registry chain. Chat create/list/send worked (not overridden) — the asymmetry that made this look different from the #2255 405 incident. The factory now returns the shared dispatching adapter (per-resolve generation for the mixed fleet; the V1 arm is byte-identical so 1.18.35 pins are unchanged). Third appearance of the arms-exist-but-production-routes-around-them class (#2238, #2255, #2276).
- **Root cause 2 — illegal page sizes**: the seam passed V1-era 500-row pages (and MCP caller-supplied limits) to a route that validates `limit ≤ 200`. The seam owns wire legality now: `v2MessagePageLimitMax` clamped; the count walk pages 100 × 200 = the V1 walk's 20k ceiling (#1481 truncation contract preserved).
- **Root cause 3 — the store is cursored and the port read one page**: live-probed: the route ALWAYS emits a non-null cursor at a page boundary; the EMPTY page is the observable end. The ported history/verify reads were one-shot calls: big sessions silently truncated to the first page; the #987 delivery oracle could falsely prove absence → duplicate re-sends. Both now walk the (QueryEscaped) cursor to the empty page, bounded, refusing to serve silently truncated transcripts.
- **The gate class fix**: `TestPinGateRegistryConstructionSpeaksThePinnedGeneration` — the production chain (`RegisterAdapter` → `agent.NewAdapterForType`) driving the incident verbs; born-red on the 0.44.36 tree. The fake 2x server validates `limit ≤ 200` like the pinned binary.
- **Pins**: the cursor round-trip (a `+`/`&`/`%`-bearing opaque cursor reaches the handler verbatim), the three ceiling verdicts (the loud truncation refusal, the #1481 floor, the inconclusive delivery oracle — the V1 arms' twins), the paged history/count/verify walks, and the clamp.
- **Folded from review round 0** (2 gating + 2 advisory): QueryEscape at the seam, the three ceiling pins, the stale pre-paging history header and app.go's factory-parity comment rewritten.

## [0.44.37] - 2026-12-10

### Fixed — fleet lifecycle + upload parity + armed-restart deadline

- **#2265 fleet lifecycle**: worker sessions auto-archive on story close; a global admission cap replaces per-project slots; memory-aware spawning prevents the OOM death spiral. The 94-child and 131-child incidents cannot recur.
- **#2261 upload_apply**: pi pods wire the upload_apply engine + the control-socket harness parity gate (the fourth "unwired on pi" fix).
- **Armed-restart deadline**: the arm-then-execute restart gets a bounded execution window (the 05:14 liveness gap the TLA model proved).
- **#2257 follow-up**: the delivery-id marker moves from the prompt text to message metadata (issue #2273, token savings).

### Fixed — #2261 pi file uploads + the control-socket harness parity gate (the fourth "unwired on pi" gap, closed with its class)

- **The gap**: file uploads to pi-harness sessions failed with `upload apply failed: upload_apply engine unwired`. The `uploadApplyEngine` (design 0060 §3.2) is harness-neutral — env for the staging dir and destination path, both sides of the sidecar tmpfs → PVC hop shared by every pod shape — but only supervise-opencode constructed and wired it (`supervise_opencode.go:98`); supervise-pi built the bare control socket, so the engine was nil. The same construction gap left `disk_recover`, `fs_audit`, and `script_exec` (all harness-neutral supervisor duties: the uid-1000 RW-PVC view, the workspace cgroup, the interpreters — the sidecar forwards all four over this socket on EVERY pod shape, `sidecar_mode.go` wires the forwarders unconditionally) answering the same "engine unwired" error on pi pods. This is the fourth instance of the one-harness-wiring class: #2226 (file secrets), #2245 (env credentials), #2258 (caller identity), #2261 (file upload + its three siblings).
- **The fix**: `cmd/workspace-agentd/pi_control_socket.go` (NEW) — `newPiControlSocketServer`, supervise-pi's production control-socket construction, the exact mirror of the opencode arm's `newSupervisorControlServer`: the upload engine (the entry's boot construction — `uploadApplyEngineFromEnv()` + the §4.3 destination scrub + the §4.4 TTL sweeper — now runs in `runSupervisePiCommand` exactly as `runSuperviseOpencodeCommand` does), disk-recover, fs-audit, script-exec (with the pi sessions' env construction: the shared `piChildParentEnv` parent block — supervisor env minus the bridge password, plus `PI_CODING_AGENT_DIR` — plus the live spawn delta, so script children see exactly what pi session children see), the workspace-cgroup metrics source, and the legacy-key scrub boot wiring + status report. The one deliberate asymmetry stays capability-typed and ledgered (see the gate): `harness_status` is pi's aggregator snapshot; opencode's statusz derives from its inline HTTP+SSE path.
- **The class fix — the parity gate**: `cmd/workspace-agentd/control_socket_parity_gate_test.go` (NEW). Layer 1 (structural, catches future instances): the control protocol's method set is extracted from the dispatch itself — `handleConn`'s `switch req.Method`, parsed with `go/ast` — so a method added tomorrow is gated tomorrow, and the extraction refuses to pass vacuously (missing function/switch/cases, or a missing member of the frozen v1 core, each fail loudly). Every dispatched method is then driven over a real TCP socket against BOTH harnesses' PRODUCTION constructions (`newSupervisorControlServer` / `newPiControlSocketServer`): a method fails the gate when any harness answers the "engine unwired" internal-error class, or answers `method_unknown` without a LEDGERED, reason-carrying deliberate absence (the ledger currently holds exactly two: `vitals` on pi — multi-child supervisor, busy evidence is the aggregator's; `harness_status` on opencode — inline statusz derivation). Layer 2 (defense in depth): the engine/source fields are asserted non-nil on both constructions, so a nil engine that answers a DESIGNED degradation (metrics' reserved envelope, status' omitted scrub report) cannot hide behind its graceful shape. Layer 3: the entrypoints are AST-pinned to construct through the production constructors the gate drives (a revert of `runSupervisePiCommand` to a bare `newControlSocketServer` call is a red test, not a silent unwiring). You can no longer add a one-harness method silently — you wire it for every harness, or you write down why not.
- **Born-red, mutation-verified**: deleting the pi arm's `srv.uploadApply = uploadEngine` line fails the gate with `supervise-pi answers "upload_apply" with the unwired-engine bug class: internal: upload_apply engine unwired` (plus the field layer and the pi upload round-trip pin, which reproduces the issue's exact error); restoring it passes. A second mutation (deleting pi's `harnessStatus` wiring) fails the gate with `method_unknown and NO ledger entry` — the deliberate-absence discipline is enforced, not assumed.
- **r1 review follow-ups (both advisories, addressed)**: (1) the worklog's scrub-placement sentence corrected in place — the pi entry stores the US-72.6 scrub report after `go ctrl.serve()` starts (the opencode arm stores before socket construction); functionally benign (a status poll in the microsecond window omits `legacy_scrub` and decodes as the designed no-evidence). (2) `hello` no longer hardcodes the supervisor name: the new `supervisorNamer` capability (the `vitalsProvider`/`crashReporter` idiom) lets each arm's proc name itself — `managedProcAdapter` → "supervise-opencode", `piSupervisorProc` → "supervise-pi" — so a pi pod's control socket introduces itself honestly; non-implementing stubs and older supervisor binaries keep the pre-capability wire answer (mixed-fleet semantics). The parity gate's method drive now also holds hello's `supervisor` field to each arm's own name (born-red: deleting `piSupervisorProc.SupervisorName` fails the gate with `supervise-pi's hello self-identifies as "supervise-opencode"`), and `TestPiControlSocketHelloNamesSupervisor` pins the pi arm.
- **Pins**: `cmd/workspace-agentd/pi_control_socket_test.go` (NEW) — the #2261 reproduction fixed: a real staged upload applied through the pi construction over a real socket (file lands in the destination, ack carries the path); the script-exec env construction (password dropped, delta lands, parent-wins); the harness-status surface. Full agentd suites match the pristine `origin/main` base exactly (all 8 residual failures reproduced identically on the base in an isolated worktree: 6 are the runner-env GH_TOKEN family — this session's sandbox carries the agent's own `GH_TOKEN`, parent-wins correctly keeps it, CI runners pass — plus the 2 known `TestSupervisePiSubprocess` sandbox-signal failures); gofmt/vet clean; `-race` green on the gate + upload/control-socket families.

## [0.44.36] - 2026-12-10

### Fixed — opencode 2.4.5: the complete V1→V2 wire port (#2255, the permanent 405 fix)

- **The five session verbs ride V2**: CreateSession, GetSession, ListSessions, History, and Send all dispatch through the generation-pinned dual-stack seam. New chats work on 2.x pods — the 405 class is dead for the core session surface.
- **The pin re-advanced to 2.4.5**: the pin gate's five arms armed and green. The Origin-lane 1.18.35 wedge is retired.
- **The API generation pin**: resolveWorkspaceClient probes the workspace's opencode generation and routes to V1/V2 — no mixed-generation calls.
- **Known gap (#2269)**: the remaining adapter verbs (delete, rename, credentials, questions, permissions, models) still ride V1 — tracked and in flight.


### Fixed — RE-ADVANCE: opencode runtime pin 1.18.35 → 2.4.5 — the #2255 API-side port complete, the pin gate armed green (#2255)

- **The re-advance**: the runtime pin returns to 2.4.5 (the binary the 0.44.34 incident rolled back from). The #2255 lane closed the class the rollback gate was born to hold: the generation pin in `resolveWorkspaceClient` (construction-time dispatch, fail-closed), the Adapter's five interactive verbs onto the dual-stack arms, and the raw session-create behind the seam (`EnsureSession` delegates to the Adapter — `api/internal/services` no longer builds opencode URLs). `pkg/agent/opencode/pin_gate_test.go` — the class gate born-red at 2.4.5 on the 0.44.34 tree — is ARMED and GREEN at this pin: the five behavioral arms (create, by-ID resolve, list, history, sync send) pass against a fake 2.x server through the real dispatch, and the structural scan finds zero raw V1 pod URLs outside the seam.
- **The origin plugin is PORTED to the opencode 2.x plugin API** (the load-bearing discovery of the re-advance): opencode 2.x rewrote the plugin system — the 1.x `plugin:` (singular) file entries became `plugins:` (plural) DIRECTORY entries, and the module contract went from "default-export a function returning a hooks object" to `Plugin.define({id, setup(ctx)})` with `ctx.tool.hook("execute.before", event ⇒ …)` (the mutable `event.input` is the arguments object; `event.sessionID` the caller). The 1.x-shaped `llmsafespaces-origin.js` would have loaded NOTHING on 2.4.5 — the loader answers a file entry with a warn ("configured plugin path must be a directory") and skips it, the exact silent-no-op the version-coupling NOTE exists to prevent, and with it every `send_message` origin would have been refused ("no origin — degraded pod"). The artifact is now the plugin directory `runtimes/opencode/plugins/llmsafespaces-origin/index.js` — the dual V1+V2 entrypoint upstream's own migration guide documents (`Plugin.define` + a V1 `server()` arm) — and `injectPlatformAgentConfig` stamps it under the 2.x-native `plugins` key (`file:///opencode/plugins/llmsafespaces-origin`). The origin-plugin freeze lane boots the REAL 2.4.5 binary with exactly this entry and asserts the injected origin on the wire.
- **The #2251 wedge retires**: the origin lane's 20-day CI red (the 1.18.x release assets' session-create hang with plugin configs — content-independent, since 2026-11-20) is gone at 2.4.5: session-create-with-plugin answers in milliseconds (the wedge class never existed on the 2.x runtime). The origin-plugin-pin job's plugin-carrying freeze legs (origin plugin, permission tiers, origin e2e) now run against the DOCKERFILE PIN — their clients resolve the server generation from the boot (the harness's `ResolvedLoopbackClient`, the test twin of agentd's #2238 boot latch; the e2e latches agentd's process `agentdServerGeneration` the same way) — and the freeze-pin job's 2.x legs (LEG 4 lifecycle, LEG 5 binary contract) re-arm at the 2.x pin. The one remaining V1-wire leg (#1722's abort busy-settle repro, raw V1 routes by design) keeps the frozen 1.18.35 floor until the mixed-fleet window closes; its config carries no plugin, so the wedge class never applied to it.
- **The 2.x MCP handshake is pinned by the lane** (live-probed on 2.4.5): the client opens with a `server/discover` version-negotiation probe (the 2026-07-28 discovery protocol, `mcp-method` header) whose response parser accepts a JSON-RPC request, response, or ERROR shape but rejects `result: null` — agentd's real `-32601` answer for unknown methods passes; the freeze lane's test stub now mirrors it exactly (its old `result: null` default refused the whole MCP connection on 2.x).
- **Fixture freshness (#942)**: the pin value changed old→new with no re-capture needed — the 2.4.5 golden set (`openapi-2.4.5.json`, `sse_events_2_4_5_live.jsonl`, `sse_events_2_4_5_asks_live.jsonl`) was pinned in-tree at the 0.44.34 bump and never deleted by the rollback; the 1.18.35 pair stays (the mixed-fleet V1 captures). Runbook entry: `pkg/agent/opencode/testdata/REFRESH.md`.
- **Rollout**: `local/bootstrap.sh` default follows the pin. New-workspace pods build with 2.4.5; existing 1.18.35 pods keep the old artifact until recreated (suspend/resume or delete) — the same recreate posture as the 0.44.35 rollback, in reverse. The plugin artifact change (file → directory) ships in the opencode image; the agentd config writer (`plugins` key) ships in the agentd delivery artifact — roll both in the same release (the REFRESH.md rollout-coupling order).

## [0.44.35] - 2026-12-09

### Fixed — ROLLBACK: opencode runtime pin 2.4.5 → 1.18.35 — the 0.44.34 release shipped a binary the API could not talk to (the 405 incident)

- **The incident**: within hours of 0.44.34 rolling, every opencode workspace failed session creation — new chats returned `internal_error: session_create_failed (opencode returned 405)`, and old chats failed the same way (the by-ID resolve against the 2.x web-app HTML catch-all read the session as gone; the frontend's auto-recreate then hit the 405). Root cause: 0.44.34's "opencode 2.4.5 support" was the **pod-side** port only (#2234/#2238 — the agentd seam, session tracker, zombie sweep, compaction, turn resume: all dual-stacked and correct). The **API-side consumers were never ported**: the raw session-create in `api/internal/services/workspace/workspace_service.go` still POSTs the V1 route `/session` (deleted in opencode 2.x → 405), and the `pkg/agent/opencode` Adapter — the live path for GetSession/ListSessions/GetHistory/Send/Abort/Delete/Rename — still speaks the V1 wire unpinned (V1 POSTs → 405; V1 GETs → 200 HTML catch-all). On a 2.4.5 pod the entire interactive chat surface was dead.
- **The rollback**: the runtime pin returns to 1.18.35 (the terminal 1.x line, the same binary 0.44.33 ran). The pod-side port is dual-stack by design — its V1 arms are byte-identical at a 1.x pin — so it goes dormant, not deleted. The 2.4.5 fixtures, spec pin, wire decoders, and spike docs all remain in-tree for the forward port. New-workspace pods build with 1.18.35; existing 2.4.5 pods must be recreated (suspend/resume or delete) to pick up the pinned artifact.
- **The class guard (born-red, mutation-proven)**: `pkg/agent/opencode/pin_gate_test.go` — the runtime pin cannot outrun the ported consumer surface. While the pin is 1.x the gate is disarmed (the V1 wire is the live platform contract). The moment any PR — including the automated bump workflow's — advances the pin to 2.x, the gate ARMS and reproduces the incident's exact wire shape against a fake 2.x server: CreateSession, GetSession, ListSessions, GetHistoryPage, and Send must succeed through the Adapter, and a structural scan fails any raw opencode V1 URL outside the seam packages (the scan catches the Sprintf-embedded `"http://%s:%d/session"` form the port's own LEG 1 root-scan could not see, and found `/mcp` — the workspace service's MCP-wait poll — which never made the port route table because LEG 1 never scanned `api/internal/services`). Proven born-red on the 0.44.34 tree: all five arms failed with the production error shapes (`POST /session returned 405`, `invalid character '<'` on the GET arms), the structural arm flagged exactly the two production literals; green after the rollback. A 2.x bump cannot merge until the API-side port lands.
- **CI consistency**: the origin-plugin-pin job's 2.x legs (LEG 4 lifecycle, LEG 5 binary contract) now fire only at a 2.x pin (`PIN_IS_2X` from the Dockerfile) — against the 1.18.35 pin they are red-by-design, and a red-by-design leg in a required job gates nothing (the #2238 freeze-pin-gate ruling applied in reverse). The V1 freeze legs run against the same 1.18.35 floor as the pin again. The pin and the legs re-arm together with the forward port.
- **The forward port inventory (verified, not fixed here)**: beyond the gate's five arms — `WorkspaceClient` routes (models catalog `/provider`→`/api/provider`, `/config/providers`→`/api/model`), credential push (`PUT /auth/:id` → the 2.x credential CRUD), `PatchConfig` (`/global/config` → `/api/experimental/config`), the SSE stream (`/event` → `/api/event`, the 101-type taxonomy), and the `/mcp` wait → `/api/mcp`. The generation truth for the API side (the port's designed `/api/info` body-read probe for callers that cannot know the binary pin) is the wiring the port author starts from.

## [0.44.34] - 2026-12-09

### Changed — #2252 harness-neutral secret delivery core + opencode 2.4.5 (the V1→V2 port) + pi env-class delivery + the SSH-key belt + pi manual compaction

- **Harness-neutral secret delivery (#2252, design 0075)**: the uid-1000 delivery core (`pkg/agentd/delivery`) — ONE component both supervisors embed. A new harness gets full files+env delivery with exactly ONE harness-specific line (where the env pairs land in the child exec); the #2226/#2245 translation-drift bug class is eliminated by construction, pinned by the third-consumer proof.
- **pi env-class credentials delivered (#2245)**: `GH_TOKEN`/`AGENTIC_ACTOR_CODER_APPID` reach pi children's environments (the spawn-env pull/push twin of #2226; `SpawnedRev` derives from the delta that actually lands — I4 — with parent-wins conflicts, revocation, and the password boundary drop all pinned).
- **Delivered SSH keys self-repair (#2240)**: the materializer belt restores the missing final newline (and truncates pre-BEGIN junk) — the C-OpenSSH "error in libcrypto" class is closed; deliveries no longer need manual repair.
- **opencode 2.4.5 — the complete V1→V2 wire port (#2234/#2238)**: the dual-stack seam, generation pin, and every POD-SIDE consumer ported (session tracking, zombie sweep, compaction, turn resume, wiring). Retires the 1.18.x line and with it the origin-plugin lane's session-create wedge (#2251) — the 20-day CI red. [CORRECTION, 0.44.35: the API-side consumers (the raw session-create, the Adapter's session/message surface) were NOT ported — "every consumer" overclaimed; that gap is the 0.44.34 incident, and the pin rolled back to 1.18.35 until the API-side port lands.]
- **pi manual compaction works (#2222)**: the `compact` verb — idle targets compact synchronously, busy targets schedule at the turn boundary (never aborting a running turn); the frontend /compact action works on pi pods.
- **CI hardening**: the origin-plugin pin lane's per-step timeout ceiling (#2244/#2249) and the harness's bounded boot-wedge retry (#2250) — the third live-debugged workaround generation.


- **agentd: the third-consumer proof — a new harness embeds the delivery core, end-to-end (#2252, design 0075 §6 story 5, tests only)** — the epic's payoff landed: `cmd/workspace-agentd/third_harness_proof_test.go` proves a NEW consumer gets FULL delivery by EMBEDDING the core, not re-implementing it. `thirdHarness` is a minimal test-only supervisor for a hypothetical THIRD harness whose entire delivery surface is the embedding contract — three constructor calls (the §D1 puller pair + the uid-owned applier through their real env-driven constructors), three hook calls (`AtBoot`/`BeforeChildSpawn`/`OnResync`), two socket forwards (`SetSpawnEnv`/`StateReport`), and exactly ONE implemented harness-specific line (where `EnvProvider()`'s effective pairs land in the child exec) — asserted end-to-end against a fake sidecar user mux (one server, both `/v1` endpoints, the §D1 Basic gate, moving staged state): files land UID-OWNED through the real applier and the init-fs symlink farm, env pairs reach the fake child builds with parent-wins + the r4 boundary drop, the derived rev is recomputed over the delta that actually lands (the served claim never surfaces), a revocation lands quietly with the derived empty rev and ledger-scoped file removal (user files in the same directory survive), a dead mux degrades loudly with typed reasons while the last-good delivery is kept and the child still builds, and a `SetSpawnEnv` push applies at the next spawn with the next pull superseding it. **This is the regression that would have caught BOTH #2226 and #2245 before they shipped** — mutation-verified: dropping the harness's file wiring (nil family, #2226's exact silent shape) or env wiring (nil family, #2245's shape), dropping the hook calls, or regressing the core's r4 boundary drop each fails the pin set. Placement: the machinery-real proof assembles in `cmd/workspace-agentd` beside the `serveSpawnEnv`/`serveSpawnFiles` fixtures (the concrete puller client + uid-owned applier stay cmd-side by the extraction's recorded divergence, and package main is importable from nowhere — a delivery-package proof would have to re-implement the very machinery the thesis is against); the core's own suite carries the interface-level embedding probe. The one production-code touch is the AI review round 1's lint remediation (the dead `effectiveDelta` shim deleted from `delivery_shims.go`, `probePiVersion` threaded with the supervisor lifetime ctx, a justified `contextcheck` nolint at the `AtBoot()` site — no behavior change; the review loop's record lives in the worklog).

- **agentd: the pi supervisor rides the delivery core — `piSupervisor` delegates (#2252, design 0075 §6 story 4, no wire change)** — the second and last supervisor-side duplication is gone: pi's delivery state machine is now the extracted core's, and the twelve hand-rolled fields it carried (filesPuller, delivery, envPuller, envDelta, envRev, envReason, envAnchor, filesMu, envMu, filesRev, filesReason, servedFilesRevAnchor) are DELETED. The composed `cfg.beforeSpawn` closure became the core's hook itself (`core.BeforeChildSpawn` — BOTH pulls before every child build, files then env, the #2226 ordering UNCHANGED; this arm had no order divergence to record, unlike opencode's), `cfg.envProvider` routes through the core's provider (parent env in, effective pairs out — the provider already owned pi's rev-recording site, I4), `run()`'s boot pass is `core.AtBoot()` (§5.3: the boot FILES pass, no boot env pass — pi's distinct boot shape preserved), and `piSupervisorProc`'s `SpawnEnvState`/`RefreshFiles`/`SetSpawnEnv` are one-line forwards (`StateReport`/`OnResync`/`SetSpawnEnv`) over the unchanged §3.7 wire. `newPiSupervisorFromEnv(ctx, log)` now receives the supervisor lifetime context and wires the FULL production core at construction (the §D1 puller pair, the uid-owned applier, pi's `BoundaryDropKeys: ["OPENCODE_SERVER_PASSWORD"]` declaration — §5.5, the r4 contract: dropped from delivery AND the derived rev, with `piChildCmd`'s per-pair filter as the belt-and-suspenders mirror — and the transition-log seam rendering the core's frozen message set through the supervisor's logger with pi's historical "pi " prefix, byte-identical lines). piChildCmd's provider line — where the pairs land in the child exec — remains the ONE harness-specific line of the embedding contract, now documented as such. The pin adaptations: the two `Wires` pins assert the embedding (`sup.deliveryCore` + the hook/provider, with the typed-degrade pass as the liveness proof), the mid-flight puller swaps (the revocation pins) became scripted serving timelines (one puller, the mux restages — the production shape the swap modeled), and the pass call-sites ride `BeforeChildSpawn`/`SetSpawnEnv` (zero assertion value-changes — the two `Wires` pins' `require.NotNil` subjects and messages re-point through the embedding surface, the roots `NotNil` re-homed to the from-env family, each adaptation worklogged); three `pi_supervisor_test.go` construction sites gained the ctx param mechanically. `pullAndApplySpawnFiles`' shim forward and its `spawnFilesOutcome` alias are deleted (piSupervisor was the last production caller — the shims' own documented arc). Full agentd suites match the base exactly (the two known-unrelated `TestSupervisePiSubprocess` sandbox-signal failures excepted, reproduced identically on the delivery-core/opencode base); the #2226 and #2245 pin families green incl. under `-race`; gofmt/vet clean.

- **agentd: the opencode supervisor rides the delivery core — `managedProcAdapter` delegates (#2252, design 0075 §6 story 3, no wire change)** — the opencode supervisor's delivery state machine is now the extracted core's: `preSpawn` is `core.BeforeChildSpawn` (files-then-env, design 0075 §5.1's ruling — the only observable difference from the adapter's historical env-first order is the order of two transition-log lines on a both-families-degraded boot), `composeChild` keeps exactly the ONE harness-specific line of the embedding contract (the provider's effective pairs appended onto the parent env block, the derived rev recorded inside the same build), `RefreshFiles`/`SetSpawnEnv`/`SpawnEnvState` are one-line forwards (`OnResync`/`SetSpawnEnv`/`StateReport`), and the adapter's nine duplicated delivery fields (currentDelta, degradedReason, spawnedRev, servedEnvRevAnchor, servedFilesRevAnchor, filesRev, filesReason, filesPuller, delivery) are DELETED — the core owns them. The `credential_reload` rev gate stays adapter-side (§5.6: it is restart policy) with its peek over `core.CredentialGatePeek`; the gate's puller field is also the core's env-family client through a live seam (one client, two readers). `newSupervisorProcess` wires the full production core (§D1 pair, uid-owned applier, no boundary drop keys — §5.5, transition-log seam). Nine pin constructions that seeded deleted adapter internals were adapted through the core's equivalent surface (every assertion byte-identical, each adaptation worklogged): the gate pins' anchor/degrade seeds became real `preSpawn` passes over a scripted pull timeline, the adapter-pins' degrade seeds became real failing passes, and the files-family pin wires the core directly. The pi arm, the sidecar, and the wire shapes are untouched — full agentd suites match the pre-change baseline (the two known-unrelated `TestSupervisePiSubprocess` sandbox-signal failures excepted, reproduced identically on the base).

- **agentd: the secret-delivery core is a package — `pkg/agentd/delivery` (#2252, design 0075, behavior byte-identical)** — the spawn-time delivery machinery both harness supervisors (opencode's `managedProcAdapter`, pi's `piSupervisor`) carried as hand-translated twins — the twins were ~90% identical and the remaining 10% is where #2226 and #2245 lived — is now ONE harness-neutral component with an embedding contract: a supervisor implements exactly ONE harness-specific line (where the env provider's effective pairs land in the child exec) plus, if its child must never see a credential its parent env carries, the `BoundaryDropKeys` declaration; everything else — the pull+apply chains, the typed degrade latches, the derived-rev arithmetic, the state report, the push slot — is the core's (`New(Config)` with `AtBoot`/`BeforeChildSpawn`/`OnResync` + `EnvProvider` + `SetSpawnEnv`/`StateReport`/`SnapshotDelta`/`CredentialGatePeek`). The shared pieces moved verbatim (the §D1 address/credential wiring, the bounded-wait budgets, the parent-wins merge, the rev helpers, the one-pass files chain, the wire shapes, the reason vocabulary — string values frozen); `cmd/workspace-agentd` keeps one-line forwarding shims so every #2226/#2245 pin family runs byte-for-byte untouched, and the concrete puller/applier types stay cmd-side (the pins mutate them through package-internal fields — the core reaches them through the narrow `EnvPuller`/`FilesPuller`/`Applier` seams). The component carries its own unit pins for the embedding contract (hooks fire files-then-env, boot is the files pass, the state snapshot reflects pulls/pushes/degrades, the provider pins the r1–r4 semantics directly). The supervisors still own their wiring — the opencode/pi migrations are the next stories in the stacked chain. No behavior change: full agentd suites match the pre-change baseline (the two known-unrelated `TestSupervisePiSubprocess` sandbox-signal failures excepted).

- **pi: manual compaction WORKS — the "declared divergence" was a mis-read of the pinned surface (#2222)** — the parity audit recorded pi's manual compaction as absent ("pi compacts automatically at its own threshold — §1.5") and the seam refused with the bare `this harness has no compaction verb` verdict, stranding a full-context worker with no way to clear it. The pinned binary (v1.5.2, re-verified on the now-pinned v1.8.0 — identical shape) serves the `compact` RPC command (rpc-commands.md #compact): synchronous, model-free, ABORTING any running turn first. The seam now drives it: `SessionCompactionCapable` answers true, `SessionSummarize` IS the compact command (a provider/model override is refused typed — pi summarizes with the session's current model), and `compactSession`'s pi dispatch runs it — idle targets compact synchronously (`{"status":"compacted"}`), BUSY targets answer the opencode shape `{"status":"scheduled"}` backed by a real wait: the boundary watcher (`compact_pi_boundary.go`) polls the same status bridge the call-time verdict read, and at the observed idle transition gates the fire on a FRESH busy probe (one control-socket read of the supervisor's live aggregator — the polled snapshot is ~5s stale and would green-light an abort of a turn that just started; a busy probe re-arms the wait, a failed probe holds the fire fail-closed), dedups queued compactions per session (a second compact while queued answers the same `scheduled`, no double fire), drops the wait when the session leaves the status map (deleted), and times out bounded (10 minutes) — never a fire at the running turn (pi's compact aborts it), never the call-time refusal that always failed the mid-turn self-compact (the worker calling `llmsafespaces_compact` on ITSELF is the busy session — the most common caller). The frontend `/compact` action works on a pi pod too: `piActor`'s Compact arm routes the ONE mechanism and `piActionSurface` declares `ACTION_TYPE_COMPACT` (the stale "no harness surface for compact" refusal is gone); a busy target answers the frozen empty CompactResult exactly as the opencode act arm does. The opencode compact path is byte-identical (pinned by the existing #2145/#2219 suites). The compact emission joins the drift-gate golden + `rpc_surface.json` manifest. Born-red: `TestMCPCompact_PiHarness_{Compacts,BusySchedulesAndFiresAtBoundary,BusyDeletedDropsQueue,ModelOverrideRefused}`, `TestPiActorAct_Compact_*`, `TestPiActionSurface_DeclaresCompact`, `TestPiBoundary*` (the watcher's unit pins: re-prompt confirm, timeout, deletion, dedup), `TestSeamClient_*` (mutation-verified: the pre-fix capability refusal reproduces the live report's error verbatim).

### Changed — board: #2151 lane 4b — frontend truth re-sourcing: the busy flight reads session_presence, an API presence watcher emits the deltas, the gate bridge demotes, the lease tightens to 30s

- **The busy-snapshot flight re-sources to `session_presence` (behind `board.ladderV3`)**: the frontend's authoritative busy recheck no longer pays the Kubernetes GET + password resolve + pod-HTTP round trip into agentd's statusz 3-way compose (the 15s-TTL cachedState cache over tracker latches, the idle-biased ListSessions join, the stale-grace floors) — ONE indexed store read (rows + channel + phrase join). A STALE channel row (agentd down) is the honest unknown (ok=false, keep your state — never stale-true, never false-idle); a store failure (postgres down) or a never-published pod falls back to today's statusz path, logged; v3-off runs today's path verbatim (pinned).
- **The API presence watcher (new)**: stateless diff-over-rows — ONE 2s watermark poll per replica over the `published_at` index, emitting `session.status` deltas on state transitions (phrase-keyed, harness id additive, `turn_seq`/`state_since` idempotency keys, duplicate-safe across the two API replicas — the board_sse fail-open precedent). A restart re-seeds from rows WITHOUT emitting, and the seed DRAINS past the read's batch cap (a full batch keeps the seed pass open until a short batch proves the fleet read complete — no unread flood, no false idle, at any fleet size); `unknown` rows never emit; a failed poll fails open with the watermark held; the dead settle prunes the diff state (bounded by the live fleet). Counters on `/debug/vars` (`presence_watcher_*`).
- **The usagestream gate's session-status bridge demotes** to billing/context/title/agent-death — its actual competence; session busy/status truth flows from the watcher (v3-off: today's emission verbatim).
- **The frontend busy lease tightens 90s → 30s** (sweep 2.5s): a missed delta heals via the re-sourced recheck within the staleness contract's ≤35s worst case — typical freshness stays the watcher's ≤5s deltas. Expiry still buys exactly ONE authoritative recheck per window.
- Store legs: `Snapshot` phrase-joins through `session_index` (live rows only — deleted/never-indexed degrade flagged, never a mint); new `RowsPublishedSince` watermark read; migration 000064 indexes `session_presence (published_at)`.

## [0.44.33] - 2026-12-08

### Fixed — pi: #2226 file-class secrets delivered + #2227 session metadata + #2222 turn auto-resume + pi 1.8.0

- **File-class secrets now land on pi pods**: SSH keys and git-credentials are delivered to ~/.ssh and ~/.git-credentials (the uid-1000 spawn pull + credential reload path, matching opencode's delivery semantics). Previously they staged on the sidecar but never reached the user's home.
- **Session metadata now renders model/context_limit/agent_version on pi sessions**: the model is folded from the session transcript's model_switch records, the context limit resolves from the platform catalog, and the agent version reports from the supervisor's version probe.
- **Pi turn auto-resume**: a mid-turn pod restart no longer loses the turn — the supervisor re-drives it (matching opencode's behavior).
- **Pi upgraded to 1.8.0**: zero wire-surface changes (verified by doc-diff), security fixes (cross-spawn, minimatch, undici), performance fixes (large-message quadratic scan, 120k-entry session load), better diagnostics.


### Fixed — pi: #2226 — file-class secrets never delivered: SSH keys and git-credentials staged forever, ~/.ssh empty, ~/.git-credentials dangling (the silent permanent degrade)

- **The gap**: on pi pods the sidecar's materializer STAGES file-class credentials (ssh keys + config, git-credentials, secret-files) into the staging tree, but the uid-1000 supervisor never pulled them — `piSupervisorProc.RefreshFiles` returned the empty pair ("the ConfigWriter handles it") while the pi ConfigWriter only handles PROVIDER-class credentials (models.json, auth, relay, MCP). Nobody wrote `/sandbox-runtime/rt/*`: `~/.ssh` (the init-fs symlink to `rt/ssh`) stayed empty, `~/.git-credentials` dangled as a symlink to a target that never exists, SSH auth failed — and `secrets_resync` reported converged the whole time, a permanent silent degrade (issue #2226, live investigation in pi workspace 08d4585f).
- **The fix — a uid-1000 file puller with three delivery points, same puller/applier as opencode's path**: the pi supervisor now owns the `spawnEnvPuller`/`fileDelivery` pair (the sidecar user mux's `/v1/spawn-files`, the §D1 credential, `delivery.apply` — ownership by construction: the consuming uid is the writing uid, the property OpenSSH's config check demands and a uid-2000 sidecar writer could never confer). Delivery runs (1) at boot (`run`'s ordering pass, before any boot-attach child), (2) before EVERY child build (`piSpawnConfig.beforeSpawn` — each generation: first attach, crash respawn, watchdog restart; the preSpawn translation, run outside the supervise loop's mutex), and (3) on credential-change reload (the sidecar's existing `refresh_files` boot heal and file-class batch call now land on a real implementation). The pull+apply core is SHARED with opencode's `managedProcAdapter.refreshFiles` (`pullAndApplySpawnFiles` — one code path, both harnesses).
- **The honest state**: `piSupervisorProc.RefreshFiles` now reports the pulled set's terminal revision (anchored served prefix + self-computed hash, I4) or a TYPED degrade reason (`spawn_files_unavailable` / `spawn_files_no_credential` / `spawn_files_bad_path`) — never the silent empty pair; `SpawnEnvState` carries `files_rev`/`spawn_files_reason` into the status/healthz mirror so a dead file delivery is no longer indistinguishable from no contract. The env family stays honestly unclaimed (pi children take provider credentials from the agent-dir files). A failed pull/apply keeps the last-good delivered set; the next pass heals.
- **Ledger-scoped reset rides free**: revocation is absence (the empty manifest deletes exactly the previously delivered set); user-owned files in the same directories (`known_hosts`, user keys) survive every reload — the #1165 blast-radius contract, inherited from the shared applier.
- Pinned born-RED in `cmd/workspace-agentd/pi_spawn_files_2226_test.go` (mutation-verified red: the pull disabled → 5 of 6 pins fail): the acceptance pin drives the REAL delivery topology — the init-fs symlink farm (`~/.ssh → rt/ssh`, `~/.git-credentials → rt/git-credentials`) over a fake `/v1/spawn-files` mux — and asserts `~/.ssh/id_ed25519` and the `~/.git-credentials` target exist with the 0600 mode contracts after spawn, plus the rev/typed-reason reporting, the revocation heal, and the before-spawn hook across generations.

- **The consult inversion** (live-measured on a workflow-engine pod: a 23s turn's idle edge arrived inverted into busy 16.4s after settle, never emitting idle): the usagestream consumer re-consulted every folded `SESSION_STATUS` event against the authority's CURRENT snapshot before emitting — on engine-chained turns, turn N's IDLE consulted after turn N+1 started, read busy, and emitted busy FOR THE IDLE EVENT. Every settle edge was swallowed; the badge latched until the chain broke. The folded frame IS the authority's derived truth (the projection holds busy while parts are active — #1602's raw-idle threat died with the authority); the status arm now emits the frame's own status, and the consult survives only on the flip arms — and only when a flip is possible (busy-ward candidates consult only on an idle baseline and vice versa), which also kills the consult storm (mid-turn part floods paid a 2s-budget GetSnapshot per event — the measured 23s SSE backlog). The #1602/#2151 pins were re-scoped to the surviving contracts (the belt owns the wedge verdict's freshness; the missed-settle fold latch clears on the reconnect seed).
- **The pi provider false alarm** ("no providers connected (configured=0, connected=[])" rendered regularly on every pi workspace): the controller's deep-status gate degrades pods with an empty statusz `Connected` list — an opencode-leg semantic; pi dials providers per-turn and its statusz never populated the field. The pi statusz now reports the providers observed in use (the snapshot's session models), and the controller's gate treats pi pods by the poll's Ready verdict alone.

- **User messages never render** — the REST history was CORRECT (all user rows properly interleaved, live-verified); the drop was the frontend's parts-based history filter meeting the pi arm's parts-less user rows (`{id,type,createdAt,text}` — no parts): every user bubble vanished (the live DOM: 17 assistant-styled rows, zero user rows). The opencode arm materializes user text as a `PartText`; the pi arm's `session.UserMessage` set only `Text`. `UserMessage` now materializes the text part (the cross-harness parity contract — its only constructors are the pi paths, so the change is pi-scoped in effect). This also restores the visual ORDER: history interleaves user/assistant again instead of rendering assistant-only with the optimistic tail bubble "out of order" below. Born-red: `TestTranslate_UserMessagesCarryTextParts` + `TestUserMessageCarriesTextPart`.
- **Tool bodies render header-only** — every tool block showed only `✓ name`: the pi arm emitted the toolResult content-block ARRAY while the frontend renders tool output only as a JSON string. `toolResultOutput` now joins text-only blocks into ONE string (opencode's `translateV2Tool` discipline); image-carrying results keep the #1307 stripped array. Born-red: `TestTranslate_ToolOutputTextIsAString`.
- **The compact tool's busy-path lie** — `mcp__llmsafespaces__compact` on a busy pi session answered `{"status":"scheduled"}` and the detached fire's typed `ErrSeamUnsupported` drowned in a sidecar WARN — the promised boundary compaction could never run (the in-session transcript proves it). New `SeamClient.SessionCompactionCapable()` probe (opencode true, pi false); `compactSession` refuses BEFORE the busy branch — the loud-fail contract holds on both paths. Born-red: `TestCompactSession_IncapableArm_RefusesEvenWhenBusy`.
- **The compact model fallback crossed id spaces** — busy-resolution emits phrases (#1816) while `SessionList` speaks harness ids: "has no current model" for a session whose model the list carried under the other key. The fallback now translates the caller's ref through the short-id replica. Born-red: `TestCompactSession_ModelLookupResolvesPhrase`.

- **The finding (live on .29)**: the .29 roll verified root cause 1 fixed (statusz `sessions_ok:true`, busy→idle deltas flowing) — but the first turn was STILL incomplete on the PRODUCTION route: the frontend's synchronous `POST /message` rides `actSend` → the ABI **Act** op → `piActor.Act`'s Send arm → `adapter.Send`, which bypassed the ledger/admitter where `bootstrapSessionFeed` lived (the V2 outbox path carried it; the V1 route did not). Live evidence: turn at 05:32:59.26, the fold's first frame 05:33:01.56 (the 2s discovery scan — the bootstrap never held), zero `MESSAGE_TYPE_USER` frames, `agent_start` lost. The actor's Send arm now arms the same seam bootstrap — both production routes bootstrap. Born-red pin: `TestPiActSendFirstTurnFoldIsComplete` (drives the exact Act-op route; red pre-fix).
- **The deflake (r2 review, merge-gating)**: the first-turn pin family redded 2/2 under `-race -count=2` with `TempDir RemoveAll: unlinkat … directory not empty` — the pump's per-session readers were launched unjoined, so the fixture's Wait joined only the loop while a reader parked in `Ingest`'s WAL write raced the `t.TempDir` removal (the PR #1986 class). The gated-join pattern applied to the pump: `spawnSession` (Add-before-go, Done-via-defer) on the pump's WaitGroup; `pumpScan` became the `scan` method sharing the group. Verified with the reviewer's invocation: first-turn family `-race -count=5` green; full agentd suite green.


### Added — pi: #2222 gap 4 — turn auto-resume: a mid-turn pod restart no longer loses the turn (the last feature-parity gap)

- **The gap**: an opencode pod re-drives a turn severed mid-generation (the #1732 supervisor sees assistant finish `unknown` with no `session.error` and re-prompts once); a pi pod restart mid-turn LOST the turn — the per-session event stream dies with the child, the aggregator dies with the main container, the orphan sweep folds the in-flight parts as honestly aborted, and the user's session shows their prompt with no response, forever. On pi the interruption produces no events at all — the stream's death IS the interruption — so the pi twin detects from the only witness that survives: the durable session `.jsonl`.
- **Detection** (`pkg/agent/pi/turntail.go`): `ReadTurnTail` streams the session FILE (the bridge's no-attach file route — the #2165 pump ruling; never a per-row child) and classifies the active branch's last turn: a `user` tail (prompt persisted, no assistant response ever landed), a `toolResult`/`bashExecution` tail, or a toolCall-bearing `assistant` tail are INTERRUPTED (a tool-using message is never terminal — results feed back); a tool-less assistant tail is clean; `stopReason:"aborted"`/`"error"` are the DURABLE abort/error markers — the #1732 amendment's hard rule (user aborts never auto-resume) now reads off the file, no event ledger needed.
- **Re-drive** (`turn_resume_pi.go`): the same bounded prompt #1732 fires — the fixed `TurnResumeText` audit line, admit-and-schedule (`SendAsync`), the shared `ResumeCooldown`/`ResumeHourlyCap` bounds (a crash-looping pod cannot hot-loop resumes), the shared `AGENTD_TURN_AUTO_RESUME=0` kill-switch, the shared `turn_resumes_total` metric, ledger stamped only on success. The pump subscription is armed BEFORE the prompt (the first-turn fix's bootstrap discipline) so the resumed turn's records reach the authority's ordered ABI stream from the first line — the user SEES the continuation.
- **Cadence**: one boot scan (bounded bridge wait — the sidecar boots before the main container's bridge exists; expiry warns once and hands off) plus a 30s steady-state pass (the main-container-restart case a surviving sidecar sees; a pi pod's generation signal never fires — supervisor-status ChildPID is always 0 under per-session pi). Steady-state cost is a dir scan: unchanged clean files are not re-read (mtime memo). Gates: live-busy (the bridge's LIVE status, re-checked at fire time — never double-prompt a running turn) and 30m tail staleness (an hours-old tail is a turn the user left behind — resuming it would be surprise, not parity).
- **The failure arm (r1)**: a failed prompt backs off one full `ResumeCooldown` (the scan cadence would otherwise re-admit a wedged prompt path every pass — the hot loop), successes and failures share the hourly attempt cap (the give-up bound), and the cap-th failure escalates to ERROR with `wedge_suspect=true` + the admission canary (the #2045 R4 mirror, scan-cadence shaped).
- **Arming**: `sidecar_mode.go`'s pi branch, beside the opencode legs; both opencode legs are untouched (source-pinned byte-for-byte).
- **Rig**: the fake pi child now also persists the real session-format user entry to the session FILE at the prompt (production behavior; the fake previously grew only the get_entries surface — the file surface read empty).
- Pinned born-red in `cmd/workspace-agentd/turn_resume_pi_2222_test.go` (the interruption is REAL — a second bridge's children die mid-turn via the fake's suicide-on-prompt, leaving the honest post-restart durable state, then the fresh sidecar scans and the continuation crosses the ABI stream) and `pkg/agent/pi/turntail_test.go` (every tail shape + the recorded fixtures); mutation-verified red (the fire arm disabled → the core pin fails).

### Added — lease reclaim ABORTS the deposed session: the stop becomes enforced, not assumed (owner ruling 2026-10-30, S8, tsk-salted-poncho-snorts)

- **The ruling**: "When a lease is reclaimed, an abort should be sent to the session just to ensure it does stop." Until now lease expiry freed the row but never TOLD the old worker in any way it cannot ignore: an alive-but-slow session (the 2026-10-30 incident's exact shape — healthy workers mid-marathon turns, lapsed at exactly 45:00 while still generating) kept running after reclaim, two workers on one row, wasted quota, racing pushes — the 409 claim_token only surfaces on the old worker's NEXT board write, which a mid-generation session may not make for a very long time. The abort primitive already existed (abort_session semantics: cut the in-flight generation, history preserved) — it is now wired to EVERY platform-initiated claim ending: RC1's wall-clock reclaim (all its arms — dead-evidence, no-seam, and the nudge-delivery-failure fallback), the wedge verdict, the in_review persona lapse pass (both its config-kept and config-removed arms), RC2's drift-done and closed-unmerged re-entry, and the done-settle's anchored-review completions. Worker-initiated endings (throttle self-report, forward moves, the reviewer's own verdict) end the claim by the holder's OWN successful write — the writer is alive by construction and no abort fires (the full exclusion list lives in the worklog).
- **Guards**: the abort fires POST-COMMIT only (the delete path's r2 ordering rule — a pre-commit abort could cut a session whose reclaim then rolls back, i.e. an abort of a LIVE claim); only when a guarded claim-ending UPDATE actually landed (RowsAffected>0 under its predicate — a live/renewed claim never reaches it); and idempotently — a duplicate sweep is a no-op (the row is no longer a candidate) and a deterministic-id replay (concurrent twin writer) delivers no second abort. The abort names the OLD holder by the identity captured at the claim-ending write, never a re-read of the row (which by delivery time may already name a fresh claimant).
- **Transport**: rides the existing `WorkerAborter` interrupt seam — the V1 session abort route in production (`newBoardAborter`, already installed on BOTH the service and the reconciler via the shared spawn opts) — NO dependency on the S4 bus (or any bus); a nil seam degrades honestly (the reclaim still converges, no abort, no audit row).
- **Audit**: every deposal writes a `reclaim_abort` board event in the SAME transaction as the claim-ending write it answers — WHICH session, WHEN (created_at), and WHICH ending (`reclaim_event`: the deterministic id of the reclaim/wedge/drift_done/drift_reentry/review_complete event committed beside it) — the S7 trail's feed; the event id is deterministic (episode-keyed) so a crashed sweep that replays writes no duplicate trail.
- **Delivery**: the RC1 batch is bounded-concurrent (8, the nudge-batch bound — a mass-lapse incident reclaims N sessions in one sweep), completing before the phase returns; the persona pass and the drift/settle paths abort per-victim after each row's commit (the settle rides the post-commit nudge).
- Pinned born-RED in `pkg/board/reclaim_abort_pins_test.go`: S8-1 the wall-clock reclaim aborts the old holder post-commit (the row is already backlog AT ABORT TIME) with the full audit triple (session / resolvable reclaim pointer / timestamp), duplicate sweeps are idempotent no-ops, and a fresh epoch's lapse aborts the FRESH holder; S8-2 the wedge verdict aborts with its audit pointer naming the WEDGE event; S8-3 a live claim — renewed by movement or heartbeat response, or merely nudged — is NEVER aborted, across repeated expiries; S8-4 the nil-seam degradation (reclaim converges, no audit row); S8-5 the persona reviewer lapse aborts the REVIEWER session (never the long-gone implementer) in BOTH pass arms (config-kept and config-removed); S8-6 the batch leg — N deposed in one sweep are all aborted, an aborter error degrades to a warn (the reclaim and sweep unaffected); S8-7 the rollback guard — a faulted pre-commit reclaim aborts NOBODY and the next sweep converges with the abort; S8-8/9/10 the drift family — drift-done, closed-unmerged re-entry, and the done-settle's anchored-review completion each abort the deposed claimant with the audit pointer naming their ending events; S8-11/12 the capture-point races (a holder swapped mid-sweep deposes the claim the row ACTUALLY holds on the NEXT sweep; the miss converges nothing and never spawns); S8-13 the 0073 v2/v3 partition re-derivation — the v3 graph's dead-evidence reclaim (the coverage gate armed, a dead authority presence row) aborts the deposed holder through the SAME shared write arm, post-commit, with the audit triple (the partition cannot route a claim-ending around the abort; the escalate arm parks with the claim held and correctly aborts nobody); S8-14 the nudge-delivery-failure fallback — a sentinel POST that faults (transient 5xx/timeout; the incident's alive-but-slow shape) still ends the claim with the abort and audit triple (round 5's inventory gap: "believed undeliverable" is not "stopped"). Full `pkg/board` PG integration suite green, `make fmt-check`, golangci-lint 0.

## [0.44.32] - 2026-12-07


### Fixed — #2223 — the busy-latch inversion (why the badge persists after the turn ends) + the pi provider false alarm

## [0.44.31] - 2026-12-07


### Fixed — pi: #2219 — user messages never render (parts-less user rows), tool bodies render header-only, and the compact tool's busy-path lie (the claret-persimmon findings)

## [0.44.30] - 2026-12-07

### Fixed — pi: #2208 r2 — the ACT send route's first-turn bootstrap (the v0.44.29 live-verification finding) + the pump's gated join

## [0.44.29] - 2026-12-07

### Fixed — pi: #2208 — the two live user-facing defects — stuck-busy sessions and first-turn message loss (the 2026-12-07 forensics, workspace 08d4585f)

**Stuck busy** — the sidecar's `harness_status` poll never spoke the v1 control-socket contract: `fetchHarnessStatus` sent `{v, method}` with NO `id`, the server answered `bad_request: missing id` on every pass, and the pi pod's statusz served `sessions_ok:false, healthy:false` FOREVER (live-proven: `last_error:"harness_status: bad_request: missing id"` on the 0.44.27 pod). That killed the API's busy-snapshot flights — the frontend's ONLY authoritative busy-clear reconciliation (#1821/#1848) — so any busy badge whose idle delta was missed (broker drop, reconnect gap, pump record loss) latched forever: the lease recheck re-requested the snapshot, which failed again, "keep your state" every time. It also starved the authority store reader's LiveBusy source and falsified readyz/healthz. Fix: the request carries its id (one line); born-red pin `TestFetchHarnessStatus_SpeaksControlSocketV1` runs the poll against a REAL protocol-enforcing control socket and reproduced the live error pre-fix.

**First-turn message loss (the ordering defect)** — pi writes the session file AT the first prompt, and the sidecar's event pump discovers rows by scanning that dir every 2s — so a NEW session's first turn always started before the pump could subscribe, and the bridge hub has no replay. Live-proven on the first delivery to a fresh session: the authority's ABI stream opened at the ASSISTANT's `MESSAGE_START` — `agent_start`, the busy mark, and the USER's `message_start`/`message_end` never folded. The chat's landed-user reconcile (`MESSAGE_START(USER)`) never fired, the turn's question was never announced to the fold, and the first busy mark never crossed the stream. Compounding it, the emission phrase raced: the translator's short-id replica warmed ~1s after the FIRST FOLD, so the first turn's frames left HARNESS-keyed (`sessionId:"77f66…"`) while later frames left phrase-keyed — and the chat's per-session filter drops harness-keyed frames as another session's noise (live frames seq 92/93 vs 94). Fix — the admission bootstrap (`bootstrapSessionFeed`, both legs bounded and best-effort, miss = the pre-fix shape): the admitter arms the session's fold inputs BEFORE the prompt — (1) `piEventPump.ensureSubscribed` (the pump gains an ensure channel + live-subscription tracking; the pump remains the SOLE Ingest feeder, [Am. 2c] intact — the admitter arms, never ingests), and (2) `warmEmissionPhrase` (one bounded, floored registry pull so every frame of the turn is phrase-keyed from the first). The scan's list call is also bounded off the select loop (an unbounded 30s list would starve the ensure channel — caught mid-review by the existing usage-stream pin). Born-red pin: `TestPiFirstTurnFoldIsComplete` — a first delivery to a file-less session must carry the USER message records AND the busy mark (both red pre-fix).

**The presence sink's 401s (found in the forensics, fixed alongside)** — `platformPresenceSink` cached the SA token at construction; it is a kubelet-ROTATED projected volume (600s), so every pod's presence channel answered `401 token not authenticated` from boot+10m forever (live sidecar log, every 15s) — consistent with the 0073 lane-4 soak's vacuous M1 ("presence=0, ZERO workspaces activated"). Fix: the token is read per POST (`resolveToken`/`readBootstrapSAToken`). Born-red pin: `TestPlatformPresenceSink_RotatedTokenReachesWire` — a token swap between beats reaches the wire.

**Also (unblocking the tree)**: the pre-existing design-0064 S1 TDD pin file (`sessionstate/busy_age_test.go`) failed to compile against the current `Admitter` seam, breaking the whole sessionstate test package build. Landed the minimal derivation it pins: `SessionView.BusyAge` — age derived at view time from the projection's re-stamped `busySince` (design 0064 I3: derived, never an accumulated clock; zero when not busy) — the d8bed486 resurrection fiction is unrepresentable. S1's statusz reader unification remains the 0064 lane's work.

Residuals (observed, filed to their lanes, not fixed here): the hub's drop-on-slow-consumer still loses mid-turn records on a slow pump subscription — with statusz reconciled, a lost settle now heals via the authority's evidence-sweep IDLE publication (≤~45s) and the busy-snapshot flight (≤ one lease); a hub replay buffer is design work (Ingest is not idempotent). Deleted pi sessions linger as ghost rows in the aggregator + API index (the #2151 lane-7 class). Cluster verification rides the next release train.

- **r1 (PR #2210)**: the first CI run caught a real DATA RACE in the warm seam — the ledger's admission goroutine read `piPhraseWarmFloor`/`piPhraseWarmLast`/`piPullSessionShortIDs` while the first-turn pins' cleanups wrote them unsynchronized (admission is async and outlives the test body; the post-merge runs passed by timing luck). Fixed one-mutex-both-sides: `warmEmissionPhrase` reads the pull fn var under `piPhraseWarmMu`, and every test-side mutation of the three vars rides the same mutex. `go test -race ./cmd/workspace-agentd/` (600s) clean; the CI race job green on the follow-up.

## [0.44.28] - 2026-12-07

### Added — the worked-pattern catalog teaches the prelim-story pattern: requirements before filing, design stories gating + patching implementation (tsk-primal-vignette-covers)

- **Owner direction 2026-11-15**: the board tooling's core prompting should teach agents the process the epic itself uses — (1) a PRELIM STORY is a choice when an ask is complex or under-specified: a story whose deliverable is scoping + high/low-level design, implementation stories gated on it, and the prelim PATCHING those implementation stories from its findings (`board_update_story` is part of the pattern, not an exception); (2) REQUIREMENTS BEFORE FILING — work with the user to flesh out requirements before creating stories/epics when complexity calls (filing is the output of design conversation, not its substitute); (3) story-updating from findings applies generally (workers surface charter-stale scope; manager-side updates are normal).
- NEW `docs/automation/sprint-board-patterns/shape-prelim-story.md` (the shape family, use-case=mechanics): the requirements-before-filing test, the gated-design plan shape (implementation stories chartered best-known-today on the SAME plan — provisional is fine, empty is not), the worked `update_task_patch` payload with the REPLACE-semantics caution, the surface-don't-drift rule for charter-stale scope, and when the shape is wrong. Both worked payloads pass the REAL `board_validate_file` pipeline (the fence extractor); embedded copy mirrored byte-identical into `cmd/workspace-agentd/sprint_board_patterns/`.
- Cross-refs: `shape-single-story.md` ("When this shape is wrong" gains the under-specified-ask bullet) and `shape-epic-plan.md` ("Sizing the epic" gains the prelim-opening sentence).
- **Discovery pointers** (the only wiring — description strings, both surfaces): `board_create_story` and `board_import_plan` in the agentd catalog (`mcp_server.go`) and the external projection (`pkg/mcp/board_tools.go`) now name "the optional prelim story that gates implementation stories and patches them from its findings" in their worked-patterns enumeration; the existing pointer drift pins stay green.
- Pinned by: `TestPatternDocs_ContentPins_BoardCatalog` +4 fragments (`prelim story`, `not its substitute`, `board_update_story`, `REPLACES the full criteria set`) — a rewrite cannot silently drop the teaching. Docs + pins + description strings only; no tool behavior changed.


### Fixed — board: #2203 — the wait-freeze contract holds against the whole sweep: a declared user-wait can no longer be destroyed by the pendingCoupling's resume half and wedged through (the lane-4 soak's F1, the M2 hard-gate failure)

The first v3 soak's single hard-gate failure was the soak worker's OWN row: wedged at 20:10:58Z through the user-wait it declared at 19:25:38Z. The victims scan always excluded flagged rows (`NOT t.pending_input`) — but the wait never reached the scan intact. The production chain (reconstructed and pinned): the worker declares `board_wait{waitOn=user}`; the sweep's pendingCoupling RESUME half (#2127) consults the harness ask registry, sees no asks (a declared wait waits on the OWNER — the registry cannot see that), and "resumes" the row — clearing `pending_input`/`wait_on`/`wait_reason` and re-arming the lease. The stage half of the coupling got its declared-reason guard in #2127 r2; the resume half never did. The re-armed lease is the soak's own "reclaimed-as-wedged 45 minutes into a documented owner-wait" arithmetic (19:25:38 + the 2700s `LeaseDuration` = the 20:10:50 lapse the wedge landed on, one sweep later, through the v2 silence verdict).

- **The root-cause guard (the resume half)**: the coupling resumes ONLY the parks it staged itself — `wait_reason LIKE` the composer's own prefix (`pendingWaitReasonPrefix`, the same key the stage arm's refresh leg guards with). A DECLARED wait (`board_wait`'s worker-authored prose) and the alias's reason-less flag (`move_stage(toStage=pending_input)` — no reason) are never the coupling's to clear: the ask registry's quiet is not the human's answer; their exits are the advance-or-declare contract's (the manager surface). The F2 ask-loop escalation on the resume side gains the same prefix predicate (a declared wait is an owner question already).
- **The verdict-site belt (the fix story's charter, stated where the verdict is issued)**: the wedge verdict's write re-checks `NOT pending_input` — a row in a declared user-wait is immune to the wedge clock, whatever the scan saw (the #2129 post-scan write class opened the seam; the scan's own lock makes the belt structural rather than load-bearing today, and future verdict writers inherit it). A guard miss converges by the wait's own exits — no wedge, no counter, no event.
- **The freeze's other arm — the nudge**: `stampLadderNudgeTx` (#2129's post-commit stamp) and the failed-nudge reclaim belt-check `NOT pending_input` too: a wait landing in the scan-to-stamp gap is never overridden by a sentinel, and no reclaim fires while a human is awaited ("no nudge, no reclaim" — the freeze contract's own words from the soak review).
- **Born-red pins** (`pkg/board/wait_freeze_2203_test.go`, all red on the pre-fix tree): 2203-A the declared wait survives a full sweep over a quiet ask registry (red: `Resumes=1`, the wait destroyed); 2203-B the charter's pin — a declared user-wait with an EXPIRED nudge clock (live unanswered sentinel + lapsed lease) does not wedge across repeated full sweeps, no sentinel dispatched, the claim kept, with the control row (same shape, no wait) still wedging (the verdict machinery intact); 2203-C the coupling's OWN park still auto-resumes when the asks resolve (the #2127 contract, narrowed to its own parks); 2203-D the alias's reason-less flag is not coupling-resumable either. Full pkg/board integration suite green (99.6s).
- **Review round 1 — the discriminator is RESERVED at the verb**: the prefix the resume guard keys on (`worker session holds…`) was forgeable worker prose — `validateWaitReason` accepted a declared reason beginning with it, and the first quiet-registry sweep would have treated that declared wait as a coupling park and destroyed it (the #2203 defect class resurrected through one imitable phrasing; the composer's dress is worker-visible on board_health/reads, so the collision needed no adversary — only an LLM echoing observed platform prose). Fix: `DeclareWait` refuses a reason carrying the platform prefix (the reserved-namespace discipline) — the discriminator stays single-key and unforgeable at the only writer that could forge it. Pins: 2203-E the declared-reason prefix refusal (both wait classes, the reworded reason passing); 2203-F the F2 ask-loop escalation arm's narrowed predicate — a declared wait on an EXHAUSTED ask-episode budget is never escalated out of its wait (the coupling's own park still is — the F2 arm intact over its own).
## [0.44.27] - 2026-12-06

### Fixed — agentd: #2151 lane 7 — the harness store's zombie tool parts now settle (the #1342 orphan sweep learns to write)

Durable part rows in the opencode harness store are written when a tool starts and only settled by the tool's own end; when the harness process dies mid-tool (OOM, crash, operator restart), nothing ever wrote terminal state. The #1342 orphan sweep folded synthetic aborts into the agentd projection ONLY — never back to the store — so every store reader kept rendering the part as running forever (the phantom-spinner class: transcript render, `/session/:id/message` pages, `session_read`, the message-evidence walks). The #1342 read-time repair fixes only the served page, in memory. agentd now runs a bounded zombie sweep (`cmd/workspace-agentd/harness_zombie_sweep.go`): it settles stuck-running tool parts the LIVE `/session/status` registry proves turnless, writing terminal state (`error` / "harness restart" — the shared vocabulary) through the harness's own part-update API (`PATCH /session/:sid/message/:mid/part/:pid`), which persists the row AND publishes the part-updated event so the projection fold converges too. Safety is strict by construction: the registry is read first and any fetch error aborts the sweep; only an explicit `idle` registry entry or absence proves turnless (busy/retry/error/compacting and unknown values are conservatively live — a skipped session costs one interval, a false abort costs a live turn); only parts older than 1h are candidates; every candidate is re-read immediately before the write (the body is built from the fresh read — no stale-snapshot downgrade). Bounded: 50-message pages × 100 per session, 250 writes per sweep, a 10-minute sweep deadline, session enumeration grown until a partial page proves completeness (`GET /session` silently caps at 100 rows), and a trigger debounce. Wakes: boot (reseed-ladder retry), every harness generation boundary (both topologies' child-start hooks — a harness restart is when zombies are born), and a 6h interval — holding #2151's "zombies repaired at boot + ≤24h" contract with a 4x margin. New metrics: `llmsafespaces_harness_zombie_sweeps_total{reason,outcome}`, `llmsafespaces_harness_zombie_parts_total{disposition}`. The live backlog on the evidence pod was repaired by the landed code: 70 aged running parts across 56 sessions → 0 (70 rows now carry `error: "harness restart"`; only live turns' in-flight parts remain).

## [0.44.26] - 2026-12-06

### Changed — design 0073 lane 4 (§11, the flag flip): the staged default-on rollout — `LLMSAFESPACES_BOARD_PRESENCE_PUBLISHER` and `board.ladderV3` flip default ON

The pinned flip order held in the landings (publisher PR #2146 first, engine consult PR #2158 second, demotions lane 3 last — stacked beneath this change); lane 4 is the operator-facing flip itself plus the #2100-pattern soak (story tsk-pristine-mosaic-puzzles; worklog NNNN, the repolint sentinel). Evidence: `reports/evidence/tsk-pristine-mosaic-puzzles/` (the pre-flip baseline, the soak review with the design's three metrics, and the v1 retirement decision record behind its owner gate).

- **The agentd publisher (`LLMSAFESPACES_BOARD_PRESENCE_PUBLISHER`) defaults ON** — `boardPresencePublisherEnabled`'s default flips false→true (the `boardTransportV2Enabled` discipline: resolved once per process, env is the kill-switch restoring the dark pre-0073 posture after a process restart). No pod-spec injection exists or is needed (the #2100 precedent: default-on in code, the env only for the rollback direction). The default-on construction stays honest without automation deps: the sink degrades to nil (the loud-once unwired boot rule) — the flip never fabricates a publication capability (pinned).
- **The engine consult (`board.ladderV3`) defaults ON** — viper default, helm `values.yaml`, and the api-deployment template's dig default all flip to true; `LLMSAFESPACES_BOARD_LADDERV3`/`board.ladderV3=false` is the kill-switch restoring the v2 graph verbatim (config + chart render pins). The default-on flip cannot re-create the 2026-10-29 mid-tool false-wedge by construction: per-workspace the consult stays conditioned on that workspace's presence channel being observed fresh (the F8 coverage gate, lane 3), and a workspace whose publisher has not started (no channel row) is the feature-off shape — the v2 graph, verbatim.
- **The staged rollout is per-workspace by construction, not per-release**: agentd delivery applies on pod refresh (the `OnRefresh` policy), so each workspace flips in its own order — publisher first (channel goes fresh), engine consult second (v3 engages under the coverage gate), demotions last (the busy arm stays the loudly-marked R4 busy_belt through the soak; its removal is the post-soak owner review, never silent). A stale channel routes its workspace's victims to the channel-down freeze (lane 3's re-route) — never a wedge.
- **The soak contract (the #2100 pattern, three metrics)**: one release cycle of counters/`board_health` reviewed — (1) `board_due_marks_total{trigger=~"event|presence"}` share of ladder entries ≥ 90% (the two fast paths; the sweep is the ≤10% backstop), (2) ZERO false-wedge escalations (the hard gate: a fresh-row wedge, a mid-tool kill — the F8/F4 classes), (3) the `board_ladder_v3_escalations_total{origin="stuck_turn"}` rate — the false-positive metric the red-team confirmation pass named (genuine deep work landing in owner questions is the designed posture; the rate tells whether the advance-clock keying and the strike budget are tuned right). Ends with the v1 emission machinery retirement decision behind its owner gate — no v1 deletion before the recorded go/no-go.
- **Review r1's merge-gating fix — the coverage gate's never-published hole**: `ladderV3Active` keyed on `!ch.Stale` alone, but `ChannelState` answers a MISSING channel row `Stale=false` (absent is not down) — so a never-published workspace (old-agentd / kill-switched, the staged rollout's day-one shape) resolved the gate v3-ACTIVE, contradicting the function's own doc and this PR's safety story (inert while the flag defaulted off on main; load-bearing under the flip). Fix: the row-existence guard (`LastBeatAt.IsZero → false`) — the missing row is the feature-off shape, the gate keys on the row's own fact. Born-red pin `TestPin_V3_CoverageGate_NeverPublishedRowTakesTheV2Graph` (red on the pre-fix tree: the R1 quantum compressed a never-published workspace's response to the ~200ms window; green with the guard; the ramp leg proves the first publication flips the workspace to v3).
- **Review r2's instrument fixes — the soak-review counter-reset semantics + M3's denominator**: `scripts/soak-review.sh`'s `review()` did naive fleet-total delta subtraction — but Prometheus counters reset to zero on every api pod restart, and the flip release itself restarts both pods between the pre-flip baseline and the window start, so day-one soak numbers rendered silently corrupted (negative deltas, garbage M1/M2/M3) — exactly the evidence the v1-retirement owner gate would read as real. Fix: per-pod per-metric monotonicity — every decrease is detected, the pod's delta CLAMPED at the post-reset value (the floor of the true increase; the pre-restart segment is unrecoverable), and reported LOUD per pod+metric; vanished/new pods (api rollouts re-create replicas — the day-one shape) are the same class, counted from post-start values, loudly; when resets touch the wedge-class counters the M2 line carries the hard-gate caveat (a zero wedge delta over a reset window is undercount-prone, never a clean verdict). M3 relabeled to its true nudge denominator (the escalations-per-nudge rate) with the window's claim activity printed as context (`board_turn_advances_total`, the board-advancing turn-ends); `soak-plan.md`'s metric-3 wording aligned. Fixture pins (`scripts/soak_review_script_test.go`, executing the REAL script): the clean-monotonic parity leg, the per-pod-decrease leg (born-red — redds on the pre-fix script's negative garbage), and the rollout-replacement leg.

### Added — design 0073 lane 3 (stacked on lane 2, the flip order's third step): sensor demotions + cleanup — the busy map, movement frames, and index deltas go advisory-only; the liveness hub's process-local deltas are deleted

Lane 2's consult landed (PR #2158); this is the demotion half the design's §11 flip order pins — publisher first, engine consult second, demotions last. Story tsk-distant-balcony-tints; worklog 1325. The v2 seam's structural end-state ships here; the busy arm's SOAK BELT is the loudly-marked temporary exception (removed at the post-soak owner review, lane 4 — never silently).

- **The busy BELT (§4 busy row, amendments 2/11 — the demoted 2026-10-29 busy-gate)**: the silent `busy_gate` renewal that cleared the nudge slot becomes the R4-shaped deferral — renew-in-place, `source=busy_belt`, one audit row per cycle, the nudge slot SURVIVES (a queued sentinel stays answerable through the response arm), and `busy_renews` still climbs to the `boardBusyRenewCap=3` bound (the belt write counts it, so a source latched busy-true-forever exhausts in 3). **The coverage gate (the #2132 pin, born-red)**: an authority-class presence row publishing `idle` or `dead` VETOES the belt — the published truth is the busy fact; a stale-latched map renews nothing (no busy-only renewal, no busy-class source, the quiet arms own the row). Absent rows, pi rows, and `mid_turn`/`unknown` rows keep the belt (the soak's mid-tool protection where no published truth exists). The v3 belt consults the map through the `AssigneeBusySource` badge seam — never the three-exhaust-legs composition (lane 2's row-3 pin stands verbatim).
- **The `presence_inconsistent` alert (§2/§8.4)**: an advisory busy map claiming mid-turn while an authority-class row publishes idle/dead is the loudest signal a plane broke — `board_presence_inconsistent_total{kind=busy_vs_idle|busy_vs_dead}` + a warn line naming both facts. Diagnostics only: the alert writes nothing (the row veto already decided). Both consult sites alert (the v3 row comparison and the v2 veto).
- **The hub deletions (§2's demotion table — absolute presence replaces deltas)**: from the app's liveness hub, the `cursors` map + first-observation baselines (the #2100-R2 machinery), the `nudges` send-marks + `markNudge` + the R3 re-nudge loop (the in-process ordinal answer), `Rebaseline` (the #2100-B masking fix — nothing left to re-base), the reaction/opaque frame indexes, and the global frame counter are DELETED. The v2 silence verdict re-keys to the HEARTBEAT FLOOR (the no-evidence rung's own shape: deliver-a-message + call-a-tool); the movement/reaction seam arms stay for sources that still answer them (the fake-source suite is the contract's regression suite); the production source answers neither — `MovedSinceLastSweep`/`EventsAfterNudge`/`NudgeMarkKnown` are structurally false in production. The due-mark consumer loses its hub coupling; a landed due-mark has no observation-side effect. What survives is the advisory duty: the worker wall-clock index (the #2047 QuietFor clock + the #2040 allowlist pins) and the busy-map leg (the belt/badge input).
- **The stale-channel re-route (amendment 1, the F8 fix)**: lane 2's "stale channel runs today's graph" was transitional — the v2 arms' production inputs die with the hub, so a STALE channel row now routes its workspace's victims to the channel-down FREEZE (`source=channel_down`, the watchdog's own lastBeat-keyed audit id — the two writers compose idempotently; agentd-down + lease expiry ⇒ freeze, never a nudge it cannot deliver, never a wedge on a worker it cannot observe). A workspace with NO channel row is the feature-off shape, not down — its rows take the ladder honestly under the belt. The v3-on/publisher-off skew therefore cannot reach the ladder's quiet arms at all. Positive evidence only: an unreadable consult freezes nothing.
- **board_health's presence-channel line (§3.2, the #2100 lesson on the NEW evidence channel)**: `presence_channel` — one row per claims-carrying workspace (`last_beat_age_seconds`, `stale`, `agentd_instance`, `sessions_published`, `down_escalates_at`) + fresh/stale/never_published counts; no channel row is `never_published` (the flag-off shape — reported, never a degraded verdict); nil presence store ⇒ the line is absent.
- **The belts that stay**: `applyRenewTx`'s fresh-due-mark WHERE-guard (#2128) untouched, its internal pin green. Born-red, mutation-verified hermetic belt suite (`ladder_v3_belt_unit_test.go`): the #2132 shape (idle-published row + busy map ⇒ veto, nudge, no renewal), the no-row floor deferral, the bounds (cap/lapse/#2128), pi rows keep the belt, the v2 deferral shape. Integration pins (`ladder_v3_lane3_pins_test.go`, CI's PG lane): the #2132 e2e (busy_renews stays 0, the row is NUDGED, the counter climbs), the F8 e2e (v3-on + stale channel + lease expiry ⇒ the `presence_freeze` row, no nudge spent, no wedge), the v2 belt's cap-loud write half, the health line.
### Fixed — agentd: #2190 — the typed session-not-found sentinel at the seam boundary (retiring the "status 404:" substring match)

Round-2 audit finding (the 429-signature lesson's rot class, unapplied): `isSessionNotFoundErr` classified not-found by SUBSTRING (`"status 404:"` / `"returned 404:"`) — string-matched classification breaks the day an error shape changes, and it false-positived on any coincidental 404 text (a session-LIST outage classified as an id-typo verdict). Fix: the seam boundary DECLARES the verdict instead. **`pkg/agent` grows `SessionNotFoundError`** — the typed carrier whose `Error()` delegates to the wrapped error (caller-visible text byte-identical) and whose `Unwrap() []error` exposes both `ErrSessionNotFound` (the verdict) and the underlying shape (the status marker survives alongside). The loopback seam client's session-addressed routes (rename/send/summarize/message-reads/context-count — `sessionStatusError`, mirroring the adapter regime's `httpSessionError` 404-class-only discipline), `Client.Abort`'s 404, and the automation twins (`SessionArchive`/`PlatformSessionDelete` via `sessionGoneVerdict` — `automationCall` now returns the typed `HTTPStatusError`, same text byte-exact) all wrap it; **`isSessionNotFoundErr` is now `errors.Is(err, agent.ErrSessionNotFound)`** — wrap-chain-walking, arm-agnostic. Behavior ledger: opencode arm byte-identical (per-route text pins + all 8 integration suggest pins unchanged + the 502-no-suggestion negative); pi arm is a feature fix (pi's `errPiSessionGone` verdicts classify for the first time — pi pods get the #1663 did-you-mean clause); false positives eliminated and pinned (list 404, trigger-lookup 404, bare `HTTPStatusError{Status:404}` without the declared carrier — inference from shape was the rot). The reshaped-error pin the issue demands holds at both levels: a reworded 404 body and caller re-wrapping still classify (`TestLoopback_SessionGoneWrappedStillClassifies`), arbitrary future text around the sentinel still classifies (`TestIsSessionNotFoundErr`). Worklog NNNN (the repolint sentinel — numbered at merge).

### Fixed — agentd: #2165/#2164 scope 1 — the pi session-state authority + delivery ledger (the chat blocker: Deliver 404'd, the first message sat pending forever)

`sidecar_mode.go`'s pi branch skipped `deps.stateAuthority` (the "nil-safe by design" comment — in practice silently-absent surfaces, the exact 404 class this epic exists to kill), so `server.go:611` never mounted `HarnessABIService` on the pi pod's user mux: the outbox terminus's `Deliver` 404'd (a pi workspace's first chat message sat `pending` in the queue forever) and the usage stream died `unimplemented: HTTP status 404` every ~2s. The fix applies the AgentConfigWriter ruling to the authority seam: the sessionstate authority is dialect-free machinery with injected seams, and **`sessionstate_pi_wiring.go` is the pi twin of the opencode wiring's seam implementations**, constructed at the ONE harness-selection point the sidecar boot already has (`wirePiSidecarAuthority`) — Parser (`pi.EventTranslator`, NEW exported stateful record→contract-events translator in `pkg/agent/pi`), Store (the bridge surface: file-scan list + transcript reads, LiveBusy from the same harness-status closure the seam client reads), Admitter (the pi adapter's settle-gated Send; **pi has no keyed upsert, so admission idempotence rides the text-scan oracle** — a re-drive whose user message already landed resolves the existing entry without a second prompt; promotion is store-evidence-driven, the #1311 reconcile arm), Actor (the adapter's typed verbs; ask/switchAgent/compact carry the typed not-supported). Everything durable is the authority's OWN machinery inherited verbatim: the WAL delivery ledger (fsync-before-ack), (entryID, attempt) dedupe, boot replay, the durable seq cursor, per-session single-flight, the reconcile cadence. The event source is `runPiEventPump` — one SSE per session-dir row over the bridge, records fed to Ingest with the session id injected (the documented transport annotation, now exported); the pump is the SOLE Ingest feeder, the single projection every downstream fold reads. The review's binding amendments, all wired and pinned: **[Am. 2a]** `deps.interrupter` re-pointed through the pi authority's actor (the relay-kill/resync-apply legs no longer dispatch a wrong-harness opencode abort that 404'd at the bridge); **[Am. 2b]** `wireSidecarNotifierBus` gets the pi authority (the 0071 wake delivers — Stream/Snapshot from the authority, delivery through scope 5's harness-keyed seam); **[Am. 2c]** the presence fold reads the authority's ordered stream as the single projection (`piPresencePublisherStart` — the harness-status-store derivation is the authority-absent degraded fallback only; rows stay diagnostic-class `PresenceHarness "pi"`); **[Am. 12]** mounted-but-degraded is LOUD — `piStoreHealth` + a typed 503 gate on the mounted ABI surface (`{"code":"unavailable"}` while the store reader fails) + a statusz warning line, never the silent-absence posture. Born-red pins (`sessionstate_pi_wiring_test.go`, the REAL bridge + the scripted pi fixture binary): `TestPiDeliverLandsInLedgerAndQueueDrains` (Deliver lands → admits → promotes → `InFlightDeliveries` 0 — the "Hi pending-forever" case), `TestPiUsageStreamMountsAndStreams` (snapshot frame + live frames, no 404 loop), `TestPiLedgerBootReplayRestoresInFlight` (the WAL replay restores an un-admitted delivery across a mid-settle authority death), `TestPiDeliverDedupeByEntryAttempt` (I5), `TestPiInterrupterInterruptsPiTurn` ([Am. 2a] — the abort dance reaches the child; aborted settle clears busy), `TestPiNotifierWakeDelivers` ([Am. 2b]), `TestPiPresenceFoldSourceIsAuthority` ([Am. 2c]), `TestPiAuthorityDegradedGateTyped503` + `TestPiAuthorityHealthyGatePassthrough` ([Am. 12]), `TestPiSidecarWiringIsBornRed` (the mutation anchor: mount/interrupter/gate/warning each redden by deletion). **Review r3 remediation**—the immutable creation stamp anchors the idempotence floor: `ledgerRecord.CreatedAt` is set once at `ledger()`, never bumped by any transition (WAL-serialized as `created_at`; legacy rows fall back to `UpdatedAt`)—`entrySince` had read the transition-bumped `UpdatedAt`, so after a FAILED attempt the floor was the fail stamp and the outbox's automatic attempt+1 re-arm re-prompted a second turn for the same delivery (a bridge flap across the exhausted retry ladder; `TestPiReDriveAfterFailedAttemptDoesNotDuplicate`, the flap proxy, ONE prompt total, mutation-verified). **Review r2 remediation — the entry-scoped oracle window + the prompt-writing fixture**: the idempotence window's floor is now the ENTRY's first ledger stamp (`deliveryLedger.entrySince` — every attempt's own write lands after it, an older delivery's same-text write lands before it) with a seconds-scale clock-skew (5s — the sidecar's ledger clock and pi's entry timestamps share one kernel clock), NOT the attempt row's Deliver-arrival stamp widened backward 2m (a same-text repeat inside that window absorbed onto the prior entry and was silently dropped at the common chat cadence); the scripted pi fixture now persists the prompt's text as a NOW-stamped user entry on the get_entries surface (real-pi's run-start shape — `piFakePersistUserEntry`) and the duplicate-text pin ages the prior entry past the window, MUTATION-VERIFIED (the windowless scan redds `TestPiDeliverDuplicateTextNewEntryPromptsSecondTurn`). **Review r1 remediations, all pinned**: the admitter's text-scan idempotence oracle is now WINDOWED — `sessionstate.Admitter` carries `since` (the delivery row's ledger stamp, the driver passes it; keyed dialects may ignore it, the interface doc names them), so a DISTINCT outbox entry with identical text prompts its own turn instead of resolving onto an older delivery's entry (silent message loss — `TestPiDeliverDuplicateTextNewEntryPromptsSecondTurn` two same-text entries ⇒ two prompts, both rows drain; `TestPiAdmitterWindowIdempotenceReDrive` the in-window re-drive resolves with no re-prompt); the event pump subscribes WITHOUT attach — the bridge's events endpoint gained `?attach=0` (the pump's signature; the API-side attaching default unchanged) and the pump speaks the SSE contract directly, so no idle ~79 MiB child per persisted session row just to hold streams (`TestPiEventPumpDoesNotSpawnIdleChildren`: planted rows ⇒ no `.boot` files, a prompt still feeds the fold through the armed no-attach subscription); plus two comment-truth fixes (the wiring doc's duplicated return contract, `EventTranslator`'s concurrency claim corrected to distinct-sessions-concurrent/same-session-serialized). Worklog NNNN (the repolint sentinel — numbered at merge).

### Fixed — agent/api: #2164 scope 2 — the model catalog + selection route through the harness seam (pi picker loads; PUT /model round-trips; opencode byte-identical)

Parent #2164 scope 2. Pre-fix, `app.go:1375` constructed `agentoc.NewWorkspaceClient` at the models-wiring call site — the exact anti-pattern the `AgentConfigWriter` ruling indicts (`pkg/agent/agentconfig.go`: platform holds the interface; the concrete at ONE harness-selection point, "analogous to registering a database driver") — so on a pi pod every catalog read was `GET /provider` against the supervise-pi bridge on the harness port (which serves only `/v1/pi/*`): 404, the frontend's "failed to load models", and a dead `PUT /model` push leg. Worklog NNNN (the repolint sentinel — numbered at merge).

- **The ONE selection point** (`api/internal/app/models_client_factory.go`): `newHarnessModelsClient` constructs BOTH concrete arms once and resolves each call's workspace to its bound harness — opencode/`""` (the unbound/mixed-fleet encoding) → the SAME `agentoc.NewWorkspaceClient` the call site built pre-fix (same resolvers — the catalog path is byte-identical, the parity pin); pi → `agentpi.NewModelsClient`; lookup errors and unknown harnesses fail CLOSED with the typed `agent.HarnessUnresolvedError` (the #2168 lesson — an unknown harness probing the opencode shape is the wrong-shape burn this seam exists to prevent; no shape sniffing, no 404 fallback). Dispatch mirrors the HarnessRouter's rules ("" = unbound → default; nil lookup → default).
- **The pi arm** (`pkg/agent/pi/modelsclient.go` — every byte of pi wire knowledge stays in the package): `ListModels` is `get_available_models` over the bridge's control RPC, rendered into the ModelClient catalog interchange (the opencode `/provider` response shape the handler's parser consumes — provider grouping keyed on the model object's provider, cost carry-through, the input-modality list on `modalities.input` preserving the #1307 tri-state: a present list is a KNOWN verdict, an absent list stays unknown, never a false; provider-less entries are unroutable and skipped). `PatchConfig` is the honest typed verdict `agentpi.ErrModelPushSpawnBounded`: pi reads its workspace model at child spawn (`settings.json`, the ConfigWriter's Model source) — the persisted selection lands via the boot chain (workspace-config.json → the materialize arm, #2178) and the credential resync; the handler maps the verdict to `applied=false`, the frontend's benign "takes effect on your next message" branch — never a silent fake success. `PodTransport.resolve` now threads the caller's userID to the pod resolver (the opencode WorkspaceClient's exact ownership posture; production routing unchanged — the resolverHost the router wiring uses ignores it).
- **Born-red pins** (mutation-verified): the dispatch pins (pi workspace → pi arm ONLY — RED under the neutered pre-#2164 routing; opencode/unbound/missing/nil-lookup → opencode arm, the parity contract; lookup-error + unknown-harness probe NOTHING and surface the typed error), the real-arm wiring pins (the factory's shared resolvers flow through both arms; the real pi PatchConfig verdict rides the routing), the pi wire pins (bridge control RPC shape, auth, the interchange fields, the vision tri-state — RED under a dropped-modality mutation), the handler-layer picker contract (`GET /workspaces/:id/models` serves the picker payload from a pi-sourced catalog; `PUT /model` round-trips: validated, persisted, `applied=false`; unknown models 400), and the scoped grep pin (below).
- **The scoped grep pin** (`api/internal/app/models_seam_selection_pin_test.go`): across `api/internal/app` + `api/internal/handlers` non-test sources, the concrete ModelClient arms are constructed at exactly ONE place — the selection point (RED under a reintroduced call-site construction). Scoped per the parent review's [Am. 1]: the pod-side MCP seam client (`cmd/workspace-agentd/mcp_tools.go`, #2175) and the reload status-checker factories (#2174's selection point, `status_checker_factory.go`) are separate seams with their own selection points — deliberately NOT counted by this pin.
- **Sequencing note** (the parent review's e2e amendment): the live-cluster catalog e2e (picker loads on a real pi pod) needs provider config landed (scope 3 / #2178, merged) or the documented credential-re-save interim unblock; the per-seam unit pins above do not. Every `ListAvailableModels` on pi pays one control-child spawn (the recorded S5 cost posture — `podtransport.go`'s ephemeral `--no-session` child); the API's 60s catalog cache (modelCacheTTL — one minute, not the historical 5s; review r1's docs-truth correction) bounds QPS, and the bridge-side pooled control child stays the S7-measured follow-up (flagged on the issue).

### Fixed — agentd/api: #2174 — harness-aware credential reload: the pi dispose no-op arm + the harness-keyed status-checker arms (parent #2164 scope 6)

Every credential reload of a pi workspace reported 502 `dispose_failed` although the pi writer's apply had landed, and both reload/drain status-checker factories probed the opencode `/session/status` shape at the pi bridge (404 → drain burned to its full timeout). Worklog NNNN (the repolint sentinel — numbered at merge).

- **#2174 gap 1 — the dispose arm** (`cmd/workspace-agentd/agent_reload.go`): `agentReloadHandler` unconditionally built an opencode client against `localhost:4096` and POSTed `/instance/dispose`; on a pi pod that port is the supervise-pi bridge (only `/v1/pi/*`), the dispose 404s, and the handler mapped it to 502 `dispose_failed` — the API dispatches here on resync (`api/internal/handlers/agent_reload.go:222`), so every credential reload of a pi workspace reported failure. Fix: harness-keyed arms at the handler, the harness wired from `deps.harnessName` at the ONE selection point (`server.go buildUserMux` — "pi" only on a pi sidecar, `""` everywhere else, so the opencode arm is byte-identical on every non-pi wiring). The pi arm is honest no-op success — `200 {"harness":"pi","disposed":false}`, logged — per the recorded `piSupervisorProc.Restart` ruling: pi children read config at spawn, the ConfigWriter Apply IS the credential delivery, so there is no instance cache to dispose and a blanket child restart would cut in-flight turns for nothing; a session-aware restart decision stays reachable through the control socket if a future pi config source flips `restartRequired` (the seam contract, `pkg/agent/agentconfig.go`). The #848 Basic-auth disruption gate applies to BOTH arms.
- **#2174 gap 2 — the status-checker seam** (`api/internal/app/status_checker_factory.go` NEW + `api/internal/handlers/agent_reload.go`): both `agentoc.NewClient` factories fed `GetSessionStatuses` → opencode `GET /session/status` at `podIP:4096`; on a pi pod that 404s and `WaitUntilIdle` treats read failures as transient, so every drain-mode reload on pi burned to its full timeout. Fix: the factory signature is now `func(harness, podAddr, password string) SessionStatusChecker`; both the single-reload and bulk drain legs pass `harnessOf(ws)` (the workspace's bound harness, nil/"" = the mixed-fleet opencode encoding); the ONE selection point routes pi → `agentpi.NewStatusClient` (the pi arm), opencode/"" → `agentoc.NewClient` (unchanged probe shape), and any other harness fails CLOSED with a typed error (the #2168 fail-open lesson — never probe a wrong shape). Explicit arm selection, no shape sniffing, no 404 fallback.
- **The pi arm's truth source — bridge route `GET /v1/pi/status`** (`cmd/workspace-agentd/pi_bridge.go` + `pkg/agent/pi/statusclient.go` NEW): the supervisor's live `harness_status` snapshot (the design-0055 busy authority on pi — the state authority is nil on the pi sidecar leg, and a per-session `get_state` fan-out was rejected deliberately: a busy child queues RPC behind in-flight work and could never report the busy state a drain waits on), projected to a session→status map, one live snapshot per read, behind the bridge's existing constant-time workspace-password Basic gate. The control socket (127.0.0.1:4099) is loopback-only — the bridge is the pod's API-reachable port. Read failures surface as errors (a down bridge is NOT drain completion), and a body whose `harness` field is not "pi" fails loud (wrong-harness probe). One honest correction to the issue text (recorded on the issue): the chat-error enrichment itself probes nothing (`EnrichChatErrorBody` is DB-only) — it funnels users into the reload endpoint whose drain/dispose legs were the broken probes.
- **Born-red pins** (mutation-verified): `TestAgentReloadHandler_PiHarness_NoDisposeProbe_Returns200` (RED under the neutered-arm mutant with the exact production 502 `dispose_failed`) + the opencode-arm preservation pins (`_OpencodeHarness_DeadDispose_502`, `_RequiresAuth`, `_MethodNotPost_405`, and the pre-existing suite) + `TestPiBridgeStatus_ServesLiveHarnessStatus` (live-truth pin: a busy→settled transition between reads is visible on the next read) + `TestStatusClient_*` (bridge shape, Basic pair, 404/unreachable = error, wrong-harness body = error) + `TestHarnessStatusCheckerFactory_*` (pi → bridge-only probes, opencode/"" → `/session/status` only, unknown harness fails closed probing NOTHING) + `TestE2E_DrainMode_PiHarness_ProbesBridgeStatusShape` / `TestE2E_BulkReload_PiHarness_DrainProbesBridgeShape` (RED under the harness-not-passed mutant: `/session/status` count 0, `/v1/pi/status` probed) + `TestE2E_ReloadWorkflow_PiHarness_ResyncCompletesWithoutDisposeFailed` (the two-sided contract: the agentd pi arm's 200 no-op completes the API reload, state row marked, no `dispose_failed`).

### Fixed — agent/api: #2168 — harness-lookup staleness race, fixed at the resolver (the class, not the create-path instance) + #2169 — the materialize password read resolves the sidecar's env credential (platform MCP entry stamps credentialed; the board heartbeat's pi source)

Parent #2164 scope 4, the two validated smalls from worklogs 1317/1318/1319's forensics, re-framed per the adversarial design review (Am. 6 / Am. 7). Worklog NNNN (the repolint sentinel — numbered at merge).

- **#2168 — the class fix at the resolver** (`pkg/agent/harnessrouter.go` + `api/internal/handlers/resolver_host.go`): the incident (workspace `08d4585f`, 2026-12-05) was a born-unbound workspace's pre-bind adapter-routed first touch (sidebar/SSE/models on the fresh chat page) caching the unbound row's default-harness read for the 60s TTL; the first session create then performed the bind-once `""`→`"pi"` write and dispatched through that STALE cache — the opencode adapter burned its retry chain against the pi bridge (34.15s of `POST /session` 404s), converging exactly at TTL expiry (+61s). The file-header invariant "the harness is immutable after create, so the cache never serves a stale switched value" was false for born-unbound workspaces: the bind-at-first-session IS a create-time transition. The fix: the `HarnessLookup` contract now distinguishes BORN-UNBOUND ("" — dispatch the default harness, NEVER cache: every pre-bind touch re-reads live, so the bind transition cannot be masked — ANY adapter-routed route's first post-bind touch resolves the current harness) from BOUND values (cache 60s, unchanged), discriminated in `GetWorkspaceHarness` via the `AnnotationHarnessUnbound` marker (legacy marker-less empty-harness rows stay bound-opencode, cacheable — pre-S5 parity). The lookup itself was already a live REST GET (no informer at HEAD; the review's "informer miss" framing named the class).
- **#2168 — fail-closed instead of fail-open-to-default**: lookup errors and lazy adapter-construction failures now surface the typed `HarnessUnresolvedError` (fast, retryable, correctly attributed) via a `failedAdapter` carrying the verdict through every dispatch method — replacing the default-harness dispatch that produced wrong-harness 404 cascades (the same burn with worse attribution; the #2150 post-fix arm). The old fail-open rationale ("an apiserver hiccup must not take down the opencode hot path") was illusory: the per-call pod-IP resolution reads the same apiserver, so the hot path was already failing when the harness lookup errored. Failures are never negatively cached. Deliberate posture change at the seam, pins rewritten with the rationale (review Am. 6).
- **#2169 — the materialize password read's topology** (`cmd/workspace-agentd/secrets.go`): `/sandbox-cfg/password` is 0600 uid-1000 (installed by the uid-1000 platform-init); in sidecar mode (mandatory for pi) materialize runs as the uid-2000 sidecar, where the file is unreadable cross-uid — the platform MCP entry stamped DISABLED on every sidecar pod, and on pi pods nothing re-stamped it (`ensureBootPiConfig` took no password): the platform MCP surface, the ONLY heartbeat source for board claims on pi (0073 §3.4 — pi claims ride the heartbeat floor), never landed. Fix: `resolveMaterializePassword()` resolves the credential **file-first** (the uid-1000/single-container doctrine, behavior byte-identical — the env is unset there), **sidecar ENV channel on failure** (`AGENTD_SIDECAR_PASSWORD`, the controller-wired credential from the same Secret — the sidecar's documented credential delivery; no file modes widened, no read relaxed), original error when neither resolves (the disabled-stamp + warn arm is preserved). Harness-blind by construction: the resolution is keyed on pod topology, never harness — pinned across `AGENTD_HARNESS` values (the Am. 7 read-parity pin). The pi side's MCP entry routing (`WithPlatformMCPEntry`, `ensureBootPiConfig(password)`) is #2167's in-flight lane; the seams compose (their materialize arm adopts this resolver at rebase — COORDINATE.md).
- **Born-red pins**: `TestHarnessRouter_BindTransitionResolvesCurrentHarness` (the incident in miniature, the transition injected at the Lookup seam — RED at HEAD: the post-bind create routed the cached default) + `TestHarnessRouter_UnboundNotCached` + the rewritten `TestHarnessRouter_LookupFailureFailsClosed` / `TestHarnessRouter_LazyConstructionFailureFailsClosed` (RED at HEAD: the default adapter absorbed the call) + `TestResolverHost_GetWorkspaceHarness_LookupContract` (the born-unbound case RED at HEAD: served "opencode") + `TestApplyPreBootRelay_SidecarEnvPasswordStampsCredentialedEntry` (RED under the no-fallback mutant: the entry stamped disabled) + the parity/preserved-arm pins (`TestResolveAgentPasswordFrom_HarnessBlind`, `_FileChannelWins`, `_NoChannelErrors`, `TestApplyPreBootRelay_NoCredentialChannel_StillStampsDisabled`).

### Fixed — board: 0073 lane 2 r2 — F4's nil-progress dress: the stuck_turn reason rendered a ~17,000-year age for NULL last_progress_at

`derefTime(nil)` is the zero time and `now.Sub(zero)` rendered `2562047h47m…` into the F4 stuck_turn wait_reason — a legal input by the victims scan's own documented nil-default posture (`last_progress_at IS NULL`, the pre-epoch shape, reconciler's scan predicate). The nil leg now composes the no-progress-clock dress (the bound still names the class, the duration nobody measured is not invented); the clocked shape is byte-identical. Hermetic pin: `TestV3Decide_F4_NilProgressReasonIsSane` (the nil dress names the absent clock, never the zero-time garbage; the clocked dress still renders the age). Also on this branch: the rc1Reclaims gocyclo decomposition (97→43, main's lint restoration) and the changelog's r9-era broken merge resolution repaired against main's reference shape.

### Fixed — agentd: #2176 — the workflow executor's agent-node verbs route through the harness seam (parent #2164 scope 7)

Parent #2164 scope 7, the adversarial design review's missed-consumer list item 14. Stacked on the #2175 seam (PR #2180 — the `agent.SeamClient` interface, both arms, and the ONE harness-selection point live there). Worklog NNNN (the repolint sentinel — numbered at merge).

- **The gap (born-red pinned)**: `workflow_execute.go` issued raw opencode HTTP at five sites (session create, the blocking agent turn, the detached board-worker charter dispatch, the A8 registry gate, session delete). On a pi pod the agent addr is the supervise-pi bridge serving only `/v1/pi/*` — every opencode-shaped call 404s and ANY workflow/routine/trigger DAG with an agent node failed `session_create_failed` before a prompt was delivered. Workflows are first-class on every workspace (trigger fires target the workspace pod).
- **The seam extension**: `SessionSendAgent` + `AgentNames` land on `agent.SeamClient` per its own rule (anything a new consumer needs lands on the interface), with `AgentTurn`/`TurnTokens`/`TurnPart` as pass-through parity material. Two typed verdicts join `pkg/agent/errors.go`: `HTTPStatusError` (the status-bearing form of the platform's documented ErrHTTPStatus-wrapping contract) and `ErrTurnUnparseable` (the leg-10 drift class → the executor's `script_output_invalid`, never phantom output). The executor's wire-parse helpers are deleted — the wire knowledge moved into the arms (Rule 12).
- **Parity on the opencode path (pinned, unchanged families)**: the opencode arm builds the turn wire body byte-identical to the pre-seam executor (messageID/agentID/parts, `%q` escaping, field order — the dedupe-family pins), strictly decodes the V1 response, and joins text with the executor's semantics; the frozen engine-contract detail lexicon ("opencode returned NNN" — what `retryableAgentdFailure` greps) is preserved verbatim for both arms (mixed-fleet agentd/engine compatibility; the harness word in each phrase is the contract token). The send's only bound is the caller's context — no arm-side cap may preempt the board-worker charter's 2-hour first-turn bound.
- **pi wiring**: the agent-node lifecycle completes on the REAL path (handler → selection point → pi arm → bridge → child): create → send → turn-end (`agent_settled`) → history (the response off the persisted transcript) → ephemeral teardown. `AgentNames` answers the typed no-registry verdict — a named dispatch is `agent_not_found` by construction, so the board spawner degrades persona-less (its documented A8 behavior) instead of running a silently role-less worker. pi's lack of a client message-id is recorded on the interface (keyless delivery; transcript cardinality across re-drives is the caller's retry policy).

### Added — design 0073 lane 2 (flag-gated, default OFF): the board engine's presence consult (`board.ladderV3`)

- **The coverage-gated engine consult** — behind `board.ladderV3` (API config, env `LLMSAFESPACES_BOARD_LADDERV3`, default OFF), the RC1 ladder's v3 rungs read `session_presence` instead of the three-exhaust-legs composition (busy map, movement frames, index counts — never consulted for v3 victims): R4 deferrals (`mid_turn`/`suspended_ask` fresh → audited freeze-class renewals naming their source; a stale `mid_turn` row freezes and past `MidTurnStaleEscalation` 2h escalates origin `stale_presence` — never a wedge), the re-sourced R3 wedge predicate (`presence.reaction_seq > tasks.nudge_reaction_seq` — the store-native ordinal anchor the nudge stamp reads at stamp time, migration 000063), the F4 rule (a tool-answered sentinel whose renewal the #2043 advance-lapse or the #2044 cap suppressed routes to the `stuck_turn` owner question, NEVER the wedge), the `MidTurnCeiling` 4h `stuck_turn` escalation, dead-evidence reclaim on `presence.state='dead'`, and the no-evidence floor for absent/pi rows (§3.4/§3.6). **Per-workspace the consult is conditioned on that workspace's presence channel being observed fresh** (red-team F8): a stale-channel workspace runs today's graph verbatim, so the v3-on/publisher-off skew can never re-create the 2026-10-29 mid-tool false-wedge. Every renewal/deferral mints its audit row (`defer`/`renew`/escalation events, `board_ladder_v3_defers_total{source}`, `board_ladder_v3_escalations_total{origin}`) — no silent renewal exists in the v3 graph.
- **The R1 response-quantum rule + the #2044 strike widening** — a v3 heartbeat response with no epoch advance renews for `NudgeMeasureWindow` (not the lease), and every MOTIONLESS renewal counts a strike (R1 responses AND motionless R3 renewals): the probe-A orbit compresses from ~3h to cap × window (~30-40m), and the `bash true` orbit's terminus is the claim-preserving `stuck_turn` escalation (row 2). The #2043 advance clock re-keys to the transitions/verdicts/mints-only class (criteria toggles and idempotent writes excluded), realized store-side.
- **The store-native due-mark leg (§3.5, closes #2118)** — the sweep marks a live claim lease-DUE when its authority-class presence row is `idle` with a settle newer than the claim's advance clock: park→nudge within one sweep in board-only workspaces (no usagestream gate, no fold), harness-class filtered (pi rows never drive it), channel-fresh gated, idempotent with the ABI turn-end fast path (`board_due_marks_total{trigger=presence}`). v3-off is today's graph byte-identical (pinned).

### Added — design 0073 lane 1 (flag-gated, default OFF): the agentd ground-truth presence publisher

- **`session_presence` + `presence_channels` (migration 000062)** — the store the agentd publisher writes and the board engine (lane 2, `board.ladderV3`) will consult read-only: per-session fold state (`mid_turn | suspended_ask | idle | dead | unknown`), `turn_started_at`/`last_frame_at` clocks, the harness authority class (`opencode` authority / `pi` diagnostic-only — consults filter on the class), `reaction_seq`/`turn_seq` anchored on the DURABLE harness event log (never a process counter), `ask_episodes` (the #2127/F2 ask-resolution cycle count), and the per-workspace ~30s channel heartbeat. `published_at` is stamped by the STORE at write time — the publication POST is the loop's attestation; a row the loop stops re-publishing decays to `unknown` past MidTurnFreshness (~5m) at READ time (never a background rewrite). `tasks.pending_origin` gains the three v3 escalation origins (`ask_loop`, `stuck_turn`, `stale_presence`).
- **The agentd publisher (`LLMSAFESPACES_BOARD_PRESENCE_PUBLISHER`, default OFF — the kill-switch is real: flag-off compiles, constructs, and publishes NOTHING, pinned)** — the sessionstate fold gains the presence state machine: state transitions publish at the fold (O(transitions), never per-message — the #1906 coalescing ruling); non-idle rows re-publish every ~60s (the attestation); the channel beats every ~30s. **The boot rule**: post-restart rows re-publish `unknown` until their ordinals re-derive from the durable harness event table (`SessionEventCounts` — the bounded message-history recount; an unproven count stays unknown, never a floor) — never a false idle/dead. **reaction_seq** moves ONLY on harness-attested TOOL-part events (#2133's fabricated assistant-text tool claims increment nothing — writer-class construction). **The forced-settle (FrameSilenceBound 10m)**: a mid_turn cell that is frame-silent AND holds no in-flight tool is cross-checked against the harness authority (the store's live-registry consult) — idle/dead folds the settle/reap, busy means the cell stands; frame silence ALONE never settles (the quiet-build class). **Ask episodes** count ask-resolution cycles per session (the deny bound's resolutions included). The pi leg publishes diagnostic-class rows from the harness-status store.
- **The API-side arms** — the pod-identity publication route `POST /internal/v1/automation/board/presence` (upsert + structural workspace binding + loud wire-vocabulary refusals); the **presence watchdog** (channel-down freeze + `ChannelDownEscalation` 2h escalation origin `stale_presence` — never silent, never a kill; the `MidTurnCeiling` 4h `stuck_turn` owner question — authority-class rows only); the **pendingCoupling's AskEpisodeCap** (3 ask-resolution cycles per claim epoch → origin `ask_loop`, both write arms — the repeated-ask orbit terminates, never an unbounded pending_input loop). Row-driven by construction: a workspace that never published reads as feature-off, never as channel-down.

### Fixed — design 0073 extension lane 6 (issue #2151): ONE busy vocabulary — the raw-status state mapping every agentd surface reads (finding D9)

Option-independent (no flag, no lane ordering; stacked on lane 1 only because the presence surface lives there). Two busy vocabularies disagreed on the same pod: the statusz registry floor counted `busy`/`retry`/`error`/`compacting` as live while MCP `session_metadata` counted `busy`/`retry` only and the pi presence row counted `busy` only — a harness session in `error` read BUSY on statusz and NOT-busy on `session_metadata` (two agentd surfaces, opposite answers for one session). **The fix is ONE table** (`cmd/workspace-agentd/session_status_vocab.go`, the #1574 "one definition, every view" discipline applied to the raw-status plane): a raw `/session/status` value is live turn activity iff the harness has NOT declared the turn ended — only `idle` declares a turn ended; `retry` is backoff inside a running turn, `error` is a turn tearing down (the #1722 wire observation: the abort's clear burst is `session.error` then `session.status idle`, ~30ms apart — pre-idle, not post-turn), `compacting` is a turn. Unknown values are never busy evidence. **All consumers read the table**: the statusz registry floor (session_tracker.go:848), the tracker's SSE marks (session_tracker.go:599), the sessionstate LiveBusy settle-gate seeds (sessionstate_wiring.go:89), MCP `session_metadata`'s busy flag (mcp_tools.go:1501) and the four other MCP busy sites (mcp_tools.go:1002/1626/1691/2025 — delete-guard, compact, omitted-id resolution, send_message label), and the presence row's pi-leg state mapping (board_presence_publisher.go:265, `mid_turn` ⇔ live-turn — a retrying/erroring/compacting worker no longer publishes idle while its turn is live). The floor/tracker/settle answers are byte-identical (they already held this mapping — the unification direction was decided by the surfaces that had audited their conservatism); `registrySaysBusy` is deleted. **Born-red pin P-D9** (`session_status_vocab_test.go`): one table-driven row per status value drives the three production surfaces (the `cachedState` render behind `/v1/statusz`, the real `mcpSessionMetadata` tool, and `piPresenceTickOnce`'s published wire row) and asserts ONE answer — verified red on the lane-1 base (error/compacting split floor∥metadata; retry/error/compacting split presence) before the fix; a content pin holds the table itself to the pinned mapping. Review round 1 added the four-site leg (`TestPin_D9_MCPBusySitesFollowTheTable`): the four non-metadata MCP busy sites (delete-guard, omitted-id resolution, compact, send_message label) each driven through its real tool path per LIVE row — a revert to busy/retry-only at any of them now fails its error/compacting rows. Deliberately untouched, disclosed in the worklog: the orphaned-tool repair's own error-is-terminal semantics (adapter.go — comment corrected where it falsely claimed to mirror the tracker) and the drain gate's not-idle (agrees with the table on every known value, stricter on unknowns by its own conservatism).
## [0.44.25] - 2026-12-05

### Fixed — agentd: #2162 — the pi bridge stripped the response envelope — every pi command decoded as success:false (the session-create "unknown error")

The third and final failure behind the pi workspace's session-create 500s (after #2150's HarnessRouter panic and #2161's ConfigWriter marker), and the one that failed **every pi command on every pod since the harness shipped**: `piChild.Call` consumes the child's response envelope (enforces success, returns the data member) and the bridge's RPC handlers wrote that bare data to the HTTP wire — but the API-side transport (`pkg/agent/pi/transport.go` `piCallResult`) decodes the FULL envelope. A bare data object unmarshals cleanly into `{Success:false, Error:""}` → the "unknown error" placeholder. The bridge answered 200 while the adapter failed every command.

- **Root cause evidence**: the wire contract is unambiguous on the API side — the recorded driftgate fixtures (`testdata/get_state_response.json`) and the podtransport test's fake bridge (`podtransport_test.go:96`) all carry the full envelope `{"type":"response","id","command","success","data"}`; the agentd side simply had no test pinning the bridge's response shape, so the divergence shipped silently. Live (2026-12-05, workspace `08d4585f`): bridge `get_state` → 200 with body `{"model":...}`; the API logged `pi command get_state failed: unknown error` 436ms later.
- **Fix**: `piChild.call(ctx, cmd, raw)` shared core — `Call` stays envelope-consuming (agentd-internal consumers: state polls, policy tests); new **`CallRaw`** returns the child's response record VERBATIM (the complete envelope line, verdict and error text intact). `piSessionHandle` gains `CallRaw`; both bridge RPC handlers (session + control) pass the envelope through — the bridge is now the dumb pipe the S4 transport contract describes. API side unchanged.
- **Born-red pins**: `TestPiBridgeRPCReturnsFullResponseEnvelope` (the real bridge handler over the real per-session policy + scripted fake child: create → get_state answers the COMPLETE envelope; the failure leg asserts a `success:false` envelope with the child's error text crossing verbatim) and `TestPiBridgeControlRPCReturnsFullResponseEnvelope` (the control path's identical contract). Red pre-fix (bare data), green post-fix.
- **Known separate findings** (worklog 1319): harness-lookup staleness on a first session create seconds after workspace creation (resolves opencode → 34s of 404s before converging); the boot-time config chain still writes the opencode file on pi pods (round 4 — providers/model/relay land in `agent-config.json`, `/pi-agent` stays empty, pi boots `model: unknown`; the AgentConfigWriter seam design for the fix is agreed).

## [0.44.24] - 2026-12-05

### Fixed — agentd: #2161 — pi ConfigWriter marker killed every Apply on the read-only container root (pi session-create 500s, round 2)

With #2150's panic fix live (v0.44.23), the pi workspace's session create still returned 500 — now as `internal_error: session_create_failed (pi command get_state failed: unknown error)`: the API reached the pi adapter and the pod's pi child, but pi answered `get_state` with `success:false` (empty error) because it ran with ZERO provider config. Root cause: the pi ConfigWriter's unresolvable-model marker defaulted BESIDE the agent dir — the controller mounts the pi agent dir at a volume root (`/pi-agent`) whose parent is `/`, the read-only container root, and `os.Remove` on a RO mount returns EROFS even for nonexistent paths — so `renderLocked`'s final marker step failed and EVERY Apply errored (boot normalize, every secrets resync — the API's `agentpush ... apply_failed` warnings, relay injection). The four config files render before the marker, but callers treat the error as failed materialization: `models.json`/`settings.json` never landed, and pi fails commands with a bare `success:false`.

- **Fix** (`pkg/agent/pi/configwriter.go`): the marker defaults INSIDE the agent dir (`<dir>/model-resolution-warning.json`) — as writable as the config files themselves, safe wherever the dir is mounted (volume roots with read-only parents included); `WithModelResolutionWarningPath` remains for explicit relocation. This matches the opencode writer's own convention (marker colocated with its config — `secrets.go: modelResolutionWarningPath`). The single production writer construction site (`sidecar_mode.go` → `ensureBootPiConfig`) feeds boot normalize AND every runtime apply through the `AgentConfigWriter` seam, so the default fix covers all paths.
- **Reader alignment** (`cmd/workspace-agentd`): `piModelWarnPathFromEnv()` derives the healthz marker coordinate from `LLMSAFESPACES_PI_AGENT_DIR`; `healthzRoute` uses it on the pi leg (`harnessIsPi`) — the us4b discipline (writer and reader must derive the same coordinate), previously the pi pod's healthz read the opencode agent-config coordinate and the pi marker was unread by construction. Non-pi pods are byte-identical.
- **Born-red pins**: `TestApply_SurvivesUnwritableAgentDirParent` (the incident: writable agent dir under an unwritable parent carrying a stale marker — Apply must succeed; with the repo-standard root skip guard, r2 review), `TestConfigWriter_MarkerDefaultsInsideAgentDir` (marker at `<dir>/model-resolution-warning.json`, nothing beside), and `TestHealthzRoute_PiMarkerCoordinate` (route-level reader split, pi vs opencode). Tests switched from the inside-dir override to the default so they pin the production coordinate.
- **Deploy note** (0.44.24): pods roll with the new agentd delivery digest; the API's resync retries plus the crash-window heal land the provider config; existing pi workspaces recover. Worklog 1318.
- Known separate findings filed for follow-up (worklog 1318): the pi sidecar's `/sandbox-cfg/password` permission-denied (platform MCP entry stamped disabled — pi pods only), and the pi statusz leg surfacing no model-resolution warnings.

## [0.44.23] - 2026-12-05

### Fixed — agent: #2150 — HarnessRouter nil-Factory panic — the first non-default harness (pi) 500s on session create

The first workspace ever provisioned with `spec.harness: pi` returned HTTP 500 on every `POST /api/v1/workspaces/:id/sessions/new` (live incident 2026-12-05: Gin recovery catching `panic: runtime error: invalid memory address or nil pointer dereference` at `pkg/agent/harnessrouter.go:165`). Root cause: `NewHarnessRouter` normalized a nil `cfg.Factory` into a LOCAL variable used only for the eager default-harness build, but never wrote it back — the router stored `cfg` with `Factory` still nil. Every opencode (default) workspace is served from the pre-seeded adapter map (early return in `adapterForType`), so the field was never read; the first non-default harness lazily constructs via `h.cfg.Factory(t, h.cfg.Deps)` — a nil function call → panic → 500. Every existing `harnessrouter_test.go` test injected `Factory:` explicitly, so the nil-Factory lazy path had zero coverage — that is how it shipped.

- **Fix**: one line — write the normalized factory back (`cfg.Factory = factory`) before the router stores its config, so the lazy path calls the registry wrapper (`NewAdapterForType`) exactly as the constructor's eager default leg does. `cfg` is a by-value copy (no caller aliasing); the production wiring (`api/internal/app/app.go`) passes no `Factory` (the documented default: the registry) and registers both harness factories (`agentoc.RegisterAdapter()`, `agentpi.RegisterAdapter()`), so the pi adapter constructs fine once the field is normalized. Lazy-construction failure still logs loudly and falls back to the default adapter (wrong-harness error surface), never a panic.
- **Born-red pin**: `TestHarnessRouter_NilFactoryLazyBuildsNonDefaultHarness` — TDD: verified failing first with the exact production panic stack (`adapterForType` at harnessrouter.go:165), then passing after the fix. Router built with nil `Factory`, a registered non-default harness, and a lookup routing one workspace to it; asserts the call is served by the registry-built adapter, never a panic.
- **Deploy note**: the running `llmsafespaces-api` must be rebuilt/redeployed for existing pi workspaces to recover; the workspace pods themselves need no action. Worklog 1317.

### Fixed — agentd/frontend: #2145 — /compact's typed action returns unimplemented while the MCP compact tool works (one compaction mechanism, not two; full slash-command audit)

The frontend `/compact` slash command (the context-limit banner's own instruction — "Context limit reached — type /compact…") died with `unimplemented` while the MCP `llmsafespaces_compact` tool compacted the very same sessions: two parallel compaction paths, one broken. Root cause: agentd's capability gate, BEFORE any harness call — `Authority.act` refuses verbs the boot capability report does not declare (`sessionstate/actions.go`), the report is built by `opencodeActionSurface` from `probeActionRoutes`, and the probe measured the V2 `POST /api/session/:id/compact` route — which the pinned opencode does not serve (absent, 503, on 1.18.15; the same finding `mcp_tools.go` documents). So `action.compact` never entered the report, every typed compact action answered `notSupported` → connect `CodeUnimplemented` → the API's 501 `not_supported` (`proxy_actions.go`'s mapping) — and even past the gate the actor's Compact arm posted that same dead V2 route. The MCP tool worked because it never touched V2: it compacts via the V1 summarize route `POST /session/:id/summarize`.

- **ONE mechanism** (`cmd/workspace-agentd/compact.go`): `compactSession` — the V1 summarize route (model default = the session's current model; busy → the request queues server-side and completes exactly at the turn boundary, fired detached so the caller returns immediately — live-proven run-at-boundary semantics; idle → synchronous). `mcpCompact` delegates to it (byte-compatible behavior), and the opencode actor's Compact arm calls the same function — the frontend action and the MCP tool now exercise one implementation, never to diverge again. `ACTION_TYPE_COMPACT` is declared unconditionally in the boot capability report (the V1-route confidence class the #1372 sessions verbs established); `probeActionRoutes` drops its compact leg (switchAgent stays probed). No ABI schema change — the frozen union and the empty `CompactResult{}` ride unchanged.
- **The slash-command audit** (the issue's explicit ask, table in PR #2147): every composer command tested end-to-end — `/help` (local overlay), `/model` (options drawer), `/rename` (PUT title route → adapter PATCH), `/new` (sessions/new ensure), `/abort` (REST abort → V1) all work with cited pins; `/compact` was the one broken command and is fixed. The ai-comment workflows' GitHub command footer is a different surface — noted, untouched.
- **Born-red pins**: `TestAuthorityAct_Compact_EndToEnd` / `_BusySchedules` (`compact_action_e2e_test.go`) — the full agentd chain through PRODUCTION wiring (`newStateAuthority`: real probe, real capability report, real actor) against a V1-only harness (the 1.18.15 shape — V2 namespace absent): the gate no longer 501s and the compaction lands on the wire; busy schedules at the boundary. `TestOpencodeActor_Compact_V1SummarizeRoute` / `_BusyScheduled` / `_NotFoundTyped` (wire shapes + typed 404), the updated declaration/probe tests (compact unconditional, absent V2 routes no longer matter), and the frontend action-wiring layer (`slashCommands.wiring.test.ts`): per-command pins through the REAL api adapters with only `fetch` stubbed — exact method/URL/body per command (the `{"compact":{}}` union member on the actions route), the nested-501 error rendering through the real `ApiClientError`, and a registry-completeness check so a new command fails until pinned.

## [0.44.22] - 2026-12-05

### Fixed — relay: #2141 v4 — the aged-arg sufficiency fix (user-voice tool logs, head caps, fabricated-transcript scrub, response-side detector)

The #2142 window-2 hot-patch went live 2026-12-04 04:30Z and the fabricated-transcript class persisted: 20 sessions / 58 fabricated parts across 5 workspaces in 19 hours, first emission 5 minutes after the patch, both glm-5.3 and glm-5.3-flash affected, runaways to 132KB ending in loop exit (`error=Aborted`). Correlated failing requests carried 30-264 rendered bullets in 1.7-2.1MB bodies plus 9+ self-authored fabricated turns re-entering context — failure tracks BULLET MASS + CONTEXT SCALE + self-authored exemplars, not merely exemplar starvation (the v3 restructure preserved ~full payload mass, ~150 B/call saved, in the model's own assistant voice — the most imitable form possible). v4 changes what the history LOOKS like, not just how much stays raw:

- **Render voice** (`BYO_AGED_ARG_RENDER_VOICE`, default `user`): restructured spans render as USER-role tool-log blocks (`[tool log (rendered by relay — not assistant output)] … [/tool log]`) — the model does not pattern-continue user-voice content as its own output (the property that keeps opencode's compaction summaries safe). The assistant's own prose stays in the assistant voice. `legacy` keeps v3 bullets; `sentinel` wraps in never-imitate markers; an unknown voice falls back to user at runtime — NEVER silently to legacy (the #2142 r0 lesson: garbage must not land on the poison shape).
- **Head caps** (`BYO_AGED_ARG_RESULT_HEAD_CHARS` 480 / `BYO_AGED_ARG_ARGS_HEAD_CHARS` 640, <0 uncapped): rendered args/results are head-capped with deterministic `…[+N runes]` markers. The v3 "lossless" scope is now explicitly the protected window — aged calls render as pointers, not payloads, and the underlying files/results remain reachable through the tools. The restructure finally SHRINKS bodies (670KB → 271KB on the repro body; v3 saved ~150 B/call).
- **Fabrication scrub** (`BYO_AGED_ARG_SCRUB_FABRICATED`, default true): assistant texts matching the fabricated-transcript signature (trimmed content starts with "- Called `" AND contains "  - Result: ") are neutralized BEFORE the restructure — pure-text fabricated turns are DROPPED from the wire list (an absent exemplar cannot be pattern-continued); call-bearing fabricated prefixes (the interleaved finish=tool-calls class, #2133's escalation) keep their structure — the calls pair the following role:tool results — but the fabricated content becomes EMPTY. Marker-text scrubbing was replay-REJECTED: the W0+v4 arm emitted the marker verbatim when no fresh real exemplars rode the wire — any assistant-voice text is an attractor. Conservative signature: prose that merely QUOTES the format does not match. Idempotent, content-keyed, byte-stable (original key order preserved).
- **Response-side detector**: the relay scans the first 16KB of every outbound (post-redaction) response stream for the signature — detection only, never modification — and logs + increments `llm_relay_byo_fabricated_transcript_responses_total{workspace,provider}`. The fleet census becomes a relay-side query: post-deploy verification without pod DB access.
- **Evidence** (litellm, glm-5.3-flash, prod-scale ~407K-token matched 1.8MB bodies, exact-context reconstruction anchored on the relay's own 264-stubbed log line): W0-legacy (the #2141 poison posture) 8/10 fabricated — every prod flavor reproduces; W2-legacy 20/20 clean (B2 holds at 5x scale); W2+v4 30/30 clean across two scrub designs with real calls emitted; W0+v4 0/10 fabricated (6 real calls + 4 benign task-prose turns) — the fabrication class is dead in every posture, window 2 keeps the loop calling. Honest scope: the W2-shaped residual could NOT be reproduced in the replay (the missing factors are the real opencode system prompt / full toolset / mid-loop state) — the sufficiency claim rests on the mechanism (all three fleet-correlated factors structurally removed), the 8/10-reproducing control being cured, and the detector metric as the fleet-side verification instrument.
- **Chart**: all four new envs chart-owned (the #2141 env-drift kill) with fail-loud gates mirroring #2142's r0 pattern — voice allowlist, numeric-shape regex + integrality + floor gates on caps (0 is a legal cap — no `default` pipe, helm treats 0 as falsy), strict bool gate on scrub; six garbage classes fail renders loudly. Cache economics documented: scrub/voice/caps are pure functions of the message bytes — one prefix-cache bust per message at rollout (the v3 enablement precedent), byte-stable thereafter.
- **Born-red pins**: `TestAgedArgV4_*` (voice shapes, legacy byte-parity with v3, cap determinism, scrub drop/empty/quote-survives/idempotence/no-tool_calls bodies, window protection under every voice, garbage-voice fallback, detector split-chunk/budget/short-stream/fire-once/nil-safety), `TestAgedArgV4_MirrorScrubParity` (the r0 review's parity probe — Go vs the checked-in python mirror under the FULL v4 default config; it caught both the rebase-drift scrub divergence AND a trailing-newline divergence before they shipped), `TestAgedArg2141_EmissionStarvationArms` v4-default leg, `helm/agedarg_v4_chart_test.go`, and the python mirror's v4 knobs (defaulting to v3 byte-parity — the #2141 replay-instrument promise delivered).
- The #1949 tiling cure is preserved unchanged (zero tool_call JSON in restructured history; only the protected window keeps real calls).

## [0.44.21] - 2026-12-04

### Fixed — the 2026-12-03 board reliability wave + the #2141 relay emission-corruption root fix + the #2140 dependency clears

Nine PRs since v0.44.20 — six lease-ladder/visibility fixes, the ladder v3 design doc, the relay root fix for the fabricated-transcript emission-corruption class, and the dependency clears that un-greens→greens the Security scan (each fix detailed in its own section below):

- **PR #2131 — #2130 reaction tightening**: a delivered nudge auto-starts a turn even when the worker makes zero tool calls, and that turn's message-only events no longer read as "reaction" — total silence reaches the quiet arms on the FIRST sentinel and wedges within one measure window (was: silent nudge→turn→reaction-renew orbit, first wedge ~90m out via the lapse arm).
- **PR #2134 — #2129 nudge-commit race**: `nudged_at` now stamps at sentinel delivery time — a prompt heartbeat response lands in the response arm (`extended:true`), not the misleading advisory arm, and a sweep whose transaction rolls back after delivering no longer strands the sentinel.
- **PR #2136 — #2118 turn-end gate-loss**: the claim-scoped ungated turn-end lane — board-only workspaces (no user activity to arm the usagestream gate) now land the turn-end fold and due-mark; the nudge goes out in the same sweep as turn end instead of waiting out the full 45m lease.
- **PR #2135 — #2127 permission asks**: a board worker suspended on an unanswered permission ask is now VISIBLE (automatic user-wait — the row stages `pending_input` and surfaces in board_health's Waiting section) and BOUNDED (the agentd deny bound, default 10m, ends the invisible multi-hour suspension).
- **PR #2139 — #2128 fresh-due-mark guard**: a due-mark younger than the observation lag (default 1s) can no longer be erased by a renewal — the park's nudge fires in the SAME sweep instead of being deferred a full lease window.
- **PR #2137 — #2124 spawn-death/grace/escalation**: a spawn dying before the worker's first turn leaves a `spawn_failed` board event (provider 429s verbatim in the payload), the dead-claim depose escape is bounded, and escalated rows unfed past their grace escalate LOUDLY instead of sitting silent for days.
- **PR #2138 — lease ladder v3 design (docs)**: sensor consolidation — one authoritative renewal channel with agentd as ground-truth publisher (G1-G4, the 16-row stress matrix, the sensor failure-mode table, and the red-team pass's 9 findings folded).
- **PR #2142 — #2141 the emission-corruption ROOT FIX**: the aged-arg recent-tool-call window defaults to 2 — the window-0 default starved the model of every real `tool_calls` example, so it pattern-continued the restructure's bullet format as its own TEXT (the fabricated-transcript class of the #2133 emission-corruption family, root-caused and replay-validated in #2141; #2133's escalation seam is a DIFFERENT class and stays open). `BYO_AGED_ARG_RECENT_TOOL_CALLS` is now chart-owned with poison-proof rendering and a critical-severity drift-detector alert.
- **PR #2143 — #2140 dependency clears (Trivy)**: cross-spawn 7.0.6→7.1.0 (CVE-2026-137199 CRITICAL, CVE-2026-137198), dompurify 3.4.17→3.5.0 (CVE-2026-144292), react-router/-dom 7.18.2→7.18.5 (CVE-2026-139995/-139996/-139998) — frontend/package-lock.json only; clears the standing Security-scan red on main.

### Fixed — relay: #2141 — aged-arg recent-tool-call window defaults to 2 (the window-0 default starved glm-5.3 of every real tool_calls example; the model then fabricated the restructure's bullet format as text)

The v3 aged-arg restructure (#2024) shipped with `agedArgDefaultWins = 0` — every tool call in history rendered as a markdown bullet, so after a few turns the model's context held ZERO real `tool_calls` emission examples, and glm-5.3 pattern-continues the only tool-usage format it can see: it emits the bullet form as its own TEXT — fabricated "transcripts" with invented/garbled results, `finish=stop`, opencode loop exit, session stall (the fabricated-transcript class of the #2133 emission-corruption family — root-caused and replay-validated in #2141; #2133's escalation seam, phantom board-writes with clean payloads, is a DIFFERENT class and stays open; born with v3 0.44.13/14, 82 fabricated turns fleet-wide on 2026-12-03 alone; window 0 = 2/3 fabricated turns in the exact-context replay, window 2 = 0/9, clean even with the poisoned prior-turn text in context). Production additionally carried an out-of-band kubectl-set `BYO_AGED_ARG_RECENT_TOOL_CALLS=0` on the `llm-relay-router` deployment (kill-switch era) that survived 158 helm revisions because the chart never owned the name — env lists merge BY NAME, so unowned live entries persist through every apply (env drift).

- **Default 0 → 2** (`cmd/relay-router/agedarg.go`): the last 2 tool calls (any tool, flattened across messages) stay in verbatim tool-call form — fresh emission examples always ride the wire. Cost is ~350 bytes over window-0 on the 292 KB replay context (full-real is ~13 KB more); 0 remains legal as an explicit operator posture, -1 stays the kill switch. Every comment/doc stating the zero default updated (the 2026-11-18 emission-defenses audit carries a dated #2141 addendum superseding its "0 validated / >0 untested" claims — its F3 recommendation is inverted by the incident).
- **Chart ownership + the drift DETECTOR** (`helm/templates/llm-relay-router.yaml`, `helm/values.yaml` `relayOnlyKeyDelivery.router.agedArgRecentToolCalls`, new `llmsafespaces.agedArgWindowEnv` helper): the env is rendered by the chart with default 2, garbage/below-floor/non-integral values fail the render LOUDLY (sprig's `float64` silently maps unparseable strings to 0 — the poison shape — so numeric shape is regex-gated before coercion; int64 truncation would silently land fractional inputs on a different window, so integrality is gated after), and the template never pipes through `default` (helm treats 0 as falsy and would silently rewrite an explicit 0 into 2). The env-drift incident is documented in the values comment. SCOPE OF THE GUARANTEE (red-team fold, MAJOR-1): chart ownership repairs THIS incident's drift (an apply that adds or changes the entry overwrites the live value) and routes every intended change through review — but steady-state applies do NOT repair fresh out-of-band drift: once the deployed and new manifests agree on the entry, its patch is empty and a new kubectl-set 0 persists (the same mechanism that let the original 0 survive 158 revisions). The standing guard is the detector: the router exports its boot-resolved window (`llm_relay_byo_aged_arg_recent_window`, `byo_metrics.go`; wired in `buildBYOServer`) and the `LlmRelayAgedArgWindowPoisoned` alert (`helm/templates/prometheus-rules.yaml`, severity critical, `min(...) == 0` across replicas) fires on the poison posture within minutes — the restructure counters cannot detect drift (a drifted window 0 still restructures, so the counters climb).
- **Born-red pins**: `TestAgedArg2141_EmissionStarvationArms` (`cmd/relay-router/agedarg_test.go`) — the replay arms wired as CI pins: arm A0 (window 0, the production shape) MUST leave zero real `tool_calls` messages with the poisoned fabricated-turn text faithfully in context (the starved precondition the live replay tied to 2/3 fabricated turns), arm B2 (window 2, the new default) MUST keep exactly the last 2 calls verbatim with the poison still present (the replay proved it does not re-poison) — and the same two shapes are asserted through the checked-in python mirror (`scripts/1949-aged-arg-replay.py`, which now mirrors the window semantics: pass-1 backward flatten, per-span protection) so the harness's arms are the arms this story validated. `TestAgedArg2141_AnomalyWindowParity` — the red-team pass's 9-body Go-vs-mirror differential folded as a CI table: anomalous and window-edge shapes (multi-call spans — the protected dose is >= N calls, not exactly N; protected spans carrying unpairable results; non-assistant holders; unknown fields; empty/null tool_calls; non-string arguments) behave identically through the Go transform and the mirror at windows 0 AND 2. Config pins: `TestAgedArgCompactorDefaults`, `TestAgedArgRunConfigEnvKnob`, and `TestBuildBYOServerPinsAgedArgCompactor` (now also pins the drift-detector gauge: 7 on the env-override construction, 2 on the default construction — the `setAgedArgRecentWindow` wiring in `buildBYOServer` cannot vanish silently) pin the default at 2 explicitly. Chart-render pins (`helm/agedarg_window_chart_test.go`): the env renders on the Deployment with default "2", operator overrides (-1 kill, 0 legacy, positive windows, integral exponential string coercion) render exactly, garbage, below-floor, or truncating fractional input ("0.4"/"1e-30"/"3.5" — int64 truncation would silently land the poison zero) fails the render LOUDLY (r0 review finding, folded), and the drift alert renders with the gauge expr (`TestAgedArgRecentToolCalls_DriftAlertRenders` pins the `LlmRelayAgedArgWindowPoisoned` shape — expr on the gauge, `== 0`, severity critical; `TestMonitoring_PrometheusRule_ContainsAllAlerts` pins its existence so deleting the alert block fails the chart suite — red-team fold, both born-red).
- **Reconciliation + the live legs**: the next gitops rollout (v0.44.21+) replaces the drifted deployment env with chart truth (the apply that ADDS the entry overwrites the drifted live value); post-deploy verification reads the relay's own restructure log line — `aged-arg restructure: N tool calls rendered as markdown (recent window 2)` — plus the fleet census over opencode.db and the #1849 re-exposure read-back (post-flip scan: 440 tool parts, zero duplicate-key/tiling signatures, zero >32KB args). The live legs filed to #2141: the owner's env hot-patch (2026-12-04T03:08:15Z, deployment rev 159) — both replicas log `recent window 2`; a fresh 20-turn canary 20/20 real calls, zero fabricated parts; a fresh STRETCHED-DOSE 80-turn canary (the production dose, ~90 restructured calls live in the fleet) 80/80 real calls, zero fabricated parts; zero fabricated parts from any session created post-flip. SCOPE (red-team fold, MAJOR-2): the cure is scoped to fresh/turned-over contexts — long-lived sessions whose history accumulated at window 0 keep emitting bullet-format text parts intermittently after the flip until their context turns over (the implementer session and one sibling both did; non-terminal, no stall, monitor-don't-restart), and zero stall/loop-exit has recurred fleet-wide since the flip.

### Fixed — board: #2128 — the fresh-due-mark renewal guard (sub-second trailing-frame masking in applyRenewTx)

Live evidence (probe B on deployed v0.44.20, `reports/evidence/tsk-spherical-factory-generates/post-deploy-ladder-probes-v0.44.20.md` §2, the P1 residual R1): park 05:23:13.2 (turn activity ended 0.65s prior) → due-mark 05:23:13.5 → the sweep RENEWED at 05:23:13.887 (+45m, no nudge) — the renewal's WHERE carried no fresh-due-mark guard, and the observation plane (~1s behind reality) still read the parking turn's trailing frames as movement/busy liveness, so a due-mark 0.4s old was erased by a `ladderRenew` and the park's nudge was deferred by a full lease window (the 45m lapse path). Probe A missed the window by 5s of prior idleness and nudged in 16.6s; the masking seam is the sub-second turn-end-to-sweep window the #2100-B rebaseline cannot close (it rebaselines AT the mark; frames still in flight stamp after it).

- **The guard** (`pkg/board/reconciler.go`): a lease-due, sentinel-less row whose due-mark stamp (`lease_expires_at=now()` at the mark — the stamp IS the mark's clock, one Postgres domain, computed server-side in the victim scan) is younger than the new `DueMarkObservationLag` may NOT renew on the observation legs — the decision loop zeroes movement/busy evidence (the same routing as the #2043 lapse and #2044 cap arms) and the row falls through to its ordinary quiet arms: the sentinel goes out in the SAME sweep, so a park whose trailing frames land inside the window is nudged well within one measure window. The positional legs are untouched (`EventsAfterNudge` is the ordinal answer, never lag-prone; `hbAfterNudge` and dead-evidence reclaim are row-clock facts). The **WHERE belt** in `applyRenewTx` re-checks the same predicate at write time under the row lock (the house no-lookup-then-write discipline): a live sentinel is exempt (the reaction/heartbeat arms renew sentinel-carrying rows by design), a NULL lease is exempt (the NULL-lease belt predates due-marks), and a refusal writes nothing — no event, no counter.
- **The knob** (`DueMarkObservationLag`, default 1s): an engine-config platform-deploy tunable (helm `board.dueMarkObservationLagMs`, default 1000; env `LLMSAFESPACES_BOARD_DUEMARKOBSERVATIONLAGMS`) — sub-second on purpose, because the seam is. Zero/negative DISABLES the guard (pre-#2128 behavior verbatim, the rollback lever): unlike the clamp-to-default knobs, the inert posture here is deliberate — the integration harness and every hand-built `EngineConfig` ride zero, and production arms the default through the app wiring (a clamp at NewService would silently change the suite's posture).
- **Observability**: `board_ladder_fresh_due_mark_guard_total` — the would-be renewals denied by the veto (the probe-B counterfactual scrape; deliberately NOT a label on `board_lease_renewals_total`, the same reasoning as the heartbeat-lapse counter).
- **Pins** (`pkg/board/due_mark_2128_integration_test.go`): born-red 2128-A (park → due-mark → one sweep whose observation still reports the trailing frames ⇒ NUDGE, not renewal: no `renew` event, the sentinel armed, the lease at the measure-window scale — red against pre-fix main, which renewed and deferred the nudge 45m) and 2128-B (the busy leg of the same window); 2128-C the boundary (a due-mark aged past the lag renews on movement exactly as before — a window, never a ban); 2128-D the control (a quiet fresh due-mark still nudges — the #2065-A path with the guard armed); 2128-E the disabled posture (lag=0 keeps the pre-#2128 renewal byte-identical). `pkg/board/due_mark_2128_internal_test.go` pins the `applyRenewTx` WHERE belt at the primitive (in-package — within one sweep the decision arm routes fresh rows away before the write, so the belt's refusal is only reachable directly): fresh due-mark refused, aged stamp passes, live sentinel exempt, lag=0 byte-identical.

### Fixed — board: #2118 — turn-end frames lost while the usagestream gate is closed: the claim-scoped ungated turn-end lane

The #2100 family's remaining delivery hole (issue #2118, prod trace 2026-11-20/22): the API's only turn-end subscriber is the busy-gated usagestream consumer, whose gate is armed exclusively by user-activity triggers (user SSE, proxy-routed adapter writes, outbox deliveries, the 60s re-arm pass). A board worker drives its session pod-locally — none of those triggers fire for it — so a board-only workspace holds no subscription at the settle instant: the gate has dropped after `DefaultIdleDrop=30s` all-idle, every (re)open arms a cursorless client (snapshot-first; the fold and its resume cursor die with the gate), and the turn-end is published into a stream nobody holds. Unrecoverable by construction — the anti-#2040 emission-site rule forbids re-publication, and the ring only serves cursor-holders — so `ConsumeTurnEnd` never ran, the row waited out its full lease, and event-path acceleration silently no-ops in board-only topologies (the incident: park 22:44:10, zero nudges for 46+ minutes, a silent renewal, first sentinel at the expiry boundary).

- **The lane (the structural fix)** (`api/internal/services/usagestream/lane.go`): a second, UNGATED consumer whose subscription LIFETIME is the claim registry's own live set — `boardClaimWorkspaces` (`api/internal/app/board_turn_end_lane.go`) yields the DISTINCT workspaces holding `stage='in_progress' AND claim_token IS NOT NULL AND NOT paused AND NOT pending_input` rows (the due-mark's own match predicate — authoritative claim state, never a gate-open heuristic; Suspending/Suspended workspaces skipped via the watcher's phase cache). Reconciled on a ~10s cadence, fail-open on query errors (a DB blip never tears down live lanes); resolve/stream failures retry loud-once. By construction, at the moment a claim-holder's turn settles its claim exists, so its workspace's lane is connected and the turn-end lands the SAME fold the busy-gated gate feeds (the same observer composite, one epoch watermark, one due-mark write; the duplicate delivery when both lanes are connected collapses at the watermark). Client reuse across stream retries keeps the fold+cursor alive for the claim's lifetime — the exact "cursor dies with the gate" mechanism, closed. Billing/bridge/consults stay on the busy-gated consumer ALONE (the lane routes frames to OnFrame only — nothing bills twice). Residual loss windows (claim-mint → first reconcile; reconnects the ring cannot serve) are R5's sweep-backstop domain verbatim. Observable: `board_turn_end_lanes`, `board_turn_end_lanes_opened_total`, `board_turn_end_lanes_closed_total`, `board_turn_end_lane_set_errors_total`, `board_turn_end_lane_resolve_errors_total` (expvar).
- **AC3 — the busy latch cannot outlive a folded turn** (`api/internal/services/usagestream/consumer.go`): `ClearDerivedBusy` — an ACCEPTED fold invalidates the gate's consult-maintained derived-busy latch for the session under BOTH identity keys (`board_due_mark.go`'s new `SetBusyLatchClear` seam, wired at app assembly). The folded turn-end is the authoritative "turn over"; the next busy-flip consult re-arms it (one-shot, never a ban). The gate's snapshot re-seed on reconnect (already pinned) stays the other belt.
- **AC4 — claim-scoped event-channel health** (`pkg/board/reads.go`, `api/internal/app/board_due_mark.go`): the fold source is now per-(workspace, refs) (`TurnEndFoldQuery`; both identity keys stamped, FIFO-bounded) and `healthEventChannel` evaluates each live claim's own channel: `event_channel.degraded` = some claim's channel is stale-or-never-folded (new `stale_claims`, `claims_unattributed` fields). Pre-fix the process-global fold stamp let any session's fold anywhere clear every claim's stall signal — the masking shape #2100 §7 T2 flagged.
- **Pins** (`api/internal/app/board_2118_pins_test.go`, born-red): the board-only shape end-to-end (real engine + production lane wiring + the production claim-set query against the real schema — no user SSE, no proxy send, NO usagestream gate in the rig at all): the lane alone lands the fold + due-mark within one sweep bound and the FIRST sweep nudges; the HOLE leg (identical rig minus the lane — byte-identical to main's wiring) pins that the due-mark never lands and nothing folds (verified red on pre-fix main with the same scenario); AC3's both-keys latch clear (idempotent at the watermark); AC4's two-claims-one-workspace masking shape (A fresh + B never-folded ⇒ DEGRADED, stale_claims=1). CI: a dedicated `secrets-integration.yml` step runs the pins with -race against the PG service.

### Fixed — board: #2129 heartbeat/nudge-commit race — the delivery-time nudge stamp

Deployed v0.44.20 live evidence (issue #2129, probe A, all three responses): `nudged_at` was the RC1 sweep's transaction timestamp and the sweep's commit trailed the sentinel's delivery by up to the ~10s bounded-delivery window, while the heartbeat handler's response-arm predicate (`nudge_id IS NOT NULL`) evaluates against committed state — so a response to a just-delivered nudge landed in the ADVISORY arm (`extended:false`, "no active lease nudge") even though the nudge was live in the worker's session, and a sweep whose transaction rolled back after delivering stranded the sentinel with no slot at all. Functionally correct (the arrival still counted via the next sweep's `hbAfterNudge` leg), observably misleading and timing-sensitive.

- **The nudge arm runs POST-COMMIT of the RC1 transaction, per sentinel** (`pkg/board/reconciler.go`, `deliverLadderNudges`): (1) a short transaction stamps `nudge_id`/`nudged_at` plus the measure-window lease extension (`GREATEST` — never shrinks a concurrently-renewed lease) BEFORE the sentinel is delivered; (2) the delivery goes through the unchanged nudger seam (bus first, v1 fast-fail, lapse attribution in the payload); (3a) the sentinel-keyed nudge audit row lands after a successful delivery, or (3b) a delivery that could not be attempted writes the wall-clock reclaim arm's overlay byte-for-byte (reason `nudge_delivery_failed`), guarded on OUR sentinel id — never a phantom nudge. A response can only be CAUSED by a delivery, which now happens after the slot is committed: the response arm by causality, whatever the timing. A failed or canceled sweep delivers nothing (the aborted-sweep orphan is unreachable); a stamp that finds the row moved skips the delivery (converged by the superseding writer). Side effect: the victims' FOR UPDATE locks are no longer held across the ~10s delivery batch — the RC1 transaction ends at its writes.
- **Pins** (`pkg/board/lease_2129_pins_test.go`): born-red `TestPin_2129_AbortedSweepDeliversNoSentinel` (red on pre-fix main: the aborted sweep had already delivered — a live sentinel with no committed slot; the same pin's delivery-lag heartbeat then landed advisory, probe A's exact signature) and `TestPin_2129_HeartbeatInDeliveryLagIsResponseArm` (the clean-path contract: a heartbeat fired the moment the sentinel reaches the session takes the RESPONSE arm, while a periodic heartbeat on a nudge-less row stays ADVISORY). The existing `TestPin_LeaseLadder_HeartbeatInSendWindowIsNotLost` stays green with its mechanism note updated (lock-ordering → causality).

### Fixed — board: #2130 — silent nudge-started turns no longer read as "reaction": zero-tool-call non-response reaches the quiet arms on the first sentinel

Owner ruling 2026-12-03 (probe B on deployed v0.44.20, `tsk-robust-harvest-slogs` — evidence committed at `reports/evidence/tsk-spherical-factory-generates/post-deploy-ladder-probes-v0.44.20.md`): a delivered nudge AUTO-STARTS the claimant's turn — the harness admits the message and opens a turn even when the worker makes zero tool calls — and that turn's own events (turn-start message shells, the model's internal reasoning + closing text part, the delivered message's `message_count` bump) read as post-sentinel REACTION → `ladderRenew` (+45m). Total silence therefore never wedged on the first sentinel: probe B orbited nudge → silent turn → reaction-renew until the 90m #2043 lapse arm disarmed presence-only evidence (park→wedge 1h50m20s; the verdict should land within ONE measure window of the first nudge, ~10-20m).

- **The reaction predicate requires evidence beyond turn-start** (`api/internal/app/board_liveness.go`): a new reaction-evidence class (`framesTool` — stamps of PART events carrying a TOOL part, the same global counter/clock domain) is the only answer to the ordinal wedge question, `EventsAfterNudge = toolStamp > mark.frameStamp`. A real tool call is the seam-level observable of every genuine reply the board can name — the nudge contract's own first move (`board_heartbeat`), a board write, `send_message`, any MCP tool. Turn-start message shells, non-tool part streaming (reasoning/text), and the DB `message_count` delta (the platform's own delivery bumps it) are message-only non-response — never an answer. The mark's `message_count` snapshot is retired (one DB round-trip per nudge saved; the count keeps its MOVEMENT role for rows with no live sentinel, where no sentinel echo exists to poison it).
- **Episode movement is the reaction class too** (`api/internal/app/board_liveness.go`): while a row carries a live sentinel (`AssigneeRef.NudgeID` — passed by the engine whether or not this process holds the mark, so the scoping holds on every replica), `MovedSinceLastSweep` is the TOOL-class delta since the cursor, not the general worker-class delta — the auto-started turn's message-only frames cannot renew through the movement arm either (probe B's renewal was reachable from both facts). Rows with no live sentinel keep today's semantics exactly (#2040/#2100 allowlist intact — a streaming text-only worker still renews when no sentinel is positioned). `Busy` (the 2026-10-29 busy-gate) is unchanged: a genuinely mid-turn session still renews at its own rung, never wedges.
- **Contract + spec amended** (`pkg/board/liveness.go`, `reports/specs/seamless-lease-design.md`): the ordinal question is now "did the worker ANSWER (reaction-class evidence — a real tool call)"; "even a thinking model emits a turn-start" is superseded (the harness emits it for every delivered nudge — that is the defect). The 90m #2043 lapse arm stays the backstop for sources that cannot classify beyond turn-start.
- **Pins** (`api/internal/app/board_2130_pins_test.go`, born-red on pre-fix main): 2130-A turn-start/parts frames + the count bump after the sentinel do not answer the ordinal question (a TOOL part does); 2130-B message-only movement does not renew an episode row on any replica (the un-marked re-nudge path stays safe), while non-episode movement semantics are byte-identical; 2130 the probe-B incident end-to-end (real engine + production hub + production nudger): the silent worker WEDGES within one measure window of its FIRST nudge (`stage=failed`, `pending_origin=escalated`, claim cleared) — pre-fix the same sweep renewed; and the no-regression arm: a worker answering with a real tool call renews exactly as before. CI: the lease-liveness pins now have a lane — a dedicated step in `secrets-integration.yml` runs the family with -race against the PG service (ci.yml's -short job has no Postgres, so the PG-gated pins skipped everywhere; the lane's changes-gate now matches `api/internal/app/`). Flipped stale pins: `OrdinalAnswerBothLegs` (MESSAGE_START leg and the DB-count leg now assert NOT-reaction; TOOL-part contrast added), `OrdinalLegIsWorkerActivityOnly` (the reaction fixture now carries the typed TOOL part), `ProductionWiring_ToolStartFrameRenews` (fixture corrected to the production frame shape — the typed tool part).
### Fixed — board: #2127 — worker permission asks made visible (automatic user-wait) + the agentd deny bound ends the invisible suspension

Live evidence (issue #2127, 2026-12-03): a board worker's turn suspended 2h55m on an unanswered permission ask — invisible to the orchestrator (subscriptions fire on turn END only), invisible to the board (the worker reads busy/quiet; the wedge verdict landed on a live-but-blocked worker and burned an attempt). Two halves, one fix:

- **The automatic user-wait (the visibility)**: the reconciler's pendingCoupling — a dark-run seam since the dispatch engine landed ("until Lane 3 wires the internal seam") — is now WIRED in production. A board-spawned worker whose tool call raised an unanswered question/PERMISSION ask gets the row staged `pending_input` (`pending_origin='worker'`, `wait_on='user'`) on the sweep cadence (~30s), with the ask class named in the `wait_reason` (permissions/questions counts ride the audit event) — the row surfaces in `board_health`'s Waiting section and the ladder's RC1 scan skips it (`NOT pending_input`), so a human-awaited worker is never a wedge candidate. The production `PendingInputSource` reads the harness's LIVE ask registry through the same adapter `ListPending` the REST question/permission lists ride, phrase-resolved per the #1959c discipline (the platform registry consult; raw ids pass through; an unresolvable phrase is a clean miss), workspace-scoped to the row's project target. Interface widened: `PendingInput(ctx, workspaceID, assigneeSession)` + per-kind counts.
- **The deny bound (the termination)**: agentd's sessionstate reconcile pass resolves an unanswered PERMISSION ask on a BOARD-WORKER session older than the bound (default 10m, `LLMSAFESPACES_PERMISSION_ASK_DENY_BOUND` seconds) as DENIED — one `answer_question` forward with `reply "reject"` and deny-feedback prose naming the remedy (declare the user-wait, report, end the turn), riding the #1396 answer carve-out (own 5s budget, resolve-by-absence on a 404). The suspended turn proceeds; the worker sees the denial and follows the anti-stall rule. The bound is board-worker-scoped through the spawner registry seam (`Config.BoardWorkers` — user chats keep their asks for the human for as long as the human takes; the inbox while-away owns that class) and permission-scoped (questions are the explicit ask-the-user surface). First-seen tracking: stamped idempotently at the INPUT_REQUEST fold (`pendingFirstSeen`), seeded at restart (the conservative floor — an ask that survived an agentd restart is bounded from its seed stamp, never denied at boot). Per-pass stat `ReconcileStats.PermissionAskDenied`, cumulative `Metrics().PermissionAskDenied`, the `llmsafespaces_permission_asks_denied_total` counter (the answerBudgetDelta convention), and a watchdog log line.
- **Pins**: 8 agentd sessionstate pins (deny after bound / user-session never denied / question-kind untouched / fresh-ask window / 404-resolves-by-absence / retry-next-pass / restart-seed stamp / unwired-seam inert — with an honest ask-registry store: the pins model the harness registry because the pass's lease diff (#1310 slice B) reaps asks the live registry does not hold) + 4 pkg/board integration pins (auto-stage names the ask class + surfaces in `board_health` waiting[] / question reason / workspace-scoped consult / no-ask-no-dress) + 6 app pins (phrase resolution, kind counting, raw passthrough, clean miss, error propagation, seam satisfaction). Mutation-verified red: the deny arm neutered ⇒ the deny pin fails; the BoardWorkers gate always-true ⇒ the user pin fails; the reason composition neutered ⇒ the board pin fails.

Review round 1 (r1 remediation — all four findings, same branch/PR):
- **The deny arm carries its own pass budget** (round-0's blocker): N aged asks × answerForwardBudget serial forwards could exceed the reconcile cycle on the single watchdog goroutine, delaying lease convergence pod-wide — the exact incident class the arm ends. The arm now derives its deadline from `reconcileTimeout()` and stops forwarding at expiry (remaining candidates retry next pass, idempotent per ask). Pin `TestPin_2127_DenyArmPassBounded` (hang actor, 3 candidates): mutation-verified — the unbounded arm takes **15.0s** (3 × 5s serial) and reddens; the bounded arm completes the pass in ~0.4s.
- **Deny-success log** rides the authority's own logger (`zap.L()` is a nop global in this binary).
- **The wiring godocs** re-attached (platformDirFromEnv keeps its own).
- **The staged wait_reason refreshes on a class transition** (permission answered, question rises — board_health names the live class, never a stale snapshot), worker-origin- AND coupling-marked-only: the refresh predicate keys on the composer-owned prefix (`pendingWaitReasonPrefix`, one definition shared by composer and predicate), so a DECLARED user-wait's worker-authored reason is never clobbered. Pins `TestPin_2127_ReasonRefreshesOnClassChange` + `TestPin_2127_DeclaredReasonNotClobbered`, both mutation-verified red.
- **Round 2 — the stage predicate carries an event-wait guard**: its `NOT pending_input` disjunct matched an EVENT-WAIT row (the flag is false by design there), so a live ask on the assignee's session would flip the declared event-wait into a user-wait and replace its reason — silently destroying the declared wait, reachable exactly now that the coupling is live. `AND wait_on IS DISTINCT FROM 'event'` guards the stage arm; the hygiene pin `TestPendingCoupling_IgnoresEventWaits` is ARMED with a live ask (mutation-verified red without the guard).

### Fixed — board: #2124 dead-claim grace loop, spawn-death failed-fire record, loud escalation

Live evidence (issue #2124, workspace 6a15f9c5): provider 429s killed board-spawned worker boots silently (no failed-fire record, no board event — five dead claimants on one story, four within minutes of claiming); a provably-dead claimant (session record gone) held its claim past expiry against `board_depose_story` indefinitely — the nudge arm re-extends the lease, the momentary wake re-extends it again, and the 409 `claim_live` refusal never clears; an escalated row sat unfed 9 days visible only as a count.

- **Spawn-death failed-fire record** (`pkg/board/spawn_fire.go`, NEW): a spawn that dies before the worker's first turn leaves an EVENT, not a warn log. Two legs, one idempotent-per-claim-episode event (`spawn_failed`, id keyed on the claim token — re-extension cannot double-mint): the IMMEDIATE leg (the spawner erroring — the 429-at-boot class, the provider error rides the payload) and the SWEEP leg (a new first sweep phase consults every claimed row past the grace bound: session record provably GONE via the new death seam, or ZERO turns via the turn-evidence seam — a live quiet worker always shows the charter's message, so positive-zero is the boot-death signature). A record, never a state change: the claim still sits, the ladder still owns convergence. New `board_spawn_fires_failed_total` counter + `SweepResult.failed_spawns`.
- **Bounded dead-claim escape** (`pkg/board/depose.go`): a provably-dead claimant (no session record — new `AssigneeDeathSource` seam, production adapter `api/internal/app/board_death.go` over session_index) past the MINT-anchored bound `stage_entered_at + LeaseDuration + DeadClaimGrace` is deposable WITHOUT force, whatever the re-extended lease reads — the bound anchors at the claim mint, the one timestamp the nudge wake-loop cannot move. A fresh claim keeps its full grace (index lag / spawn latency never escape-depose); consult error, record present, or seam inert keep today's refusal byte-identical (3 pinned guard arms). The escape relaxes the requeue's write-side lease predicate (`dead_claim_escape` flag) and the depose audit event records it.
- **Loud escalation** (`pkg/board/reads.go`): every escalated row (stage failed, pending_origin escalated) appears per-row in `board_health`'s Waiting section on BOTH surfaces (owner + workspace-scoped) — `wait_on` 'escalated', the reason naming the rearm exit, since = the escalate event's timestamp; the pending_input column semantics untouched (000050 owns candidacy). The `PendingInputByOrigin` count keeps carrying it too.
- **Config**: `DeadClaimGrace` engine knob (default 5m, <=0 clamps at use) — deploy surface `board.deadClaimGraceSeconds` (loader default 300, env `LLMSAFESPACES_BOARD_DEADCLAIMGRACESECONDS`, helm values + api-deployment mirror). MCP tool descriptions (both catalogs) + openapi `BoardHealthWait.wait_on` enum updated to the new surfaces.
- **Pins** (`pkg/board/spawn_fire_2124_integration_test.go`, NEW, born-red: 5 behavior pins RED on the pre-fix tree, guard pins green): the immediate leg's event + sitting claim; the sweep leg's one-event-per-episode idempotency under re-extension; the zero-turn vs turned-quiet discrimination; the grace bound + nil-seam inertness; the escape's full requeue/pointer/directive/audit parity incl. the `dead_claim_escape` payload; the four refusal arms; the health waiting surfaces on both perimeters.

## [0.44.20] - 2026-12-02

### Fixed — board: the lease ladder's post-#2100 prod regressions — the #2044 orbit cap trips, first-observation renewals, paused rows, renewal auditability

Two PRs, code-anchored at the v0.44.19 prod forensics (probe task 615a8cf1: claimed 22:44:02, parked 22:44:06, silently renewed every ~45m for 2.5 days while paused, first nudge at park+90.87m, no_advance_renews pinned at 0, wedged only once the responder went silent):

- **PR #2119 — heartbeat responses count, never credit**: the response arm's motion predicate (`observedProgressAt > stage_entered_at`) was vacuously true for any responder stamping `now()` — so `no_advance_renewals` reset to 0 on every response and the `NoAdvanceHeartbeatCap` orbit could never trip. The handler now counts every response (declared or arrival-only) as a strike, never writes `last_progress_at` from a client stamp, and renews only below cap; the only motion resets are observer-side (movement/busy-backed renewals, claim/persona mints). Pins: born-red 2044-C, rewritten 2043-C/2044-D/2044-E.
- **PR #2121 — first-observation zero-baseline, paused rows in the ladder, renewal auditability**: (R2) first observation baselines EVERY cursor leg at current stamps — the free first-expiry renewal that ate the park+45m nudge window is gone (cursor maps are process-local; restarts/replicas re-armed it); (R3) the victim scan carries the effective #1747 pause predicate — paused rows skip every ladder arm and lapse per the documented semantics (`paused_lapse` reclaim reason); (R4) one `board_events` row per ladder renewal (action=renew, source + old/new expiry + budget counters; id-keyed on the replaced expiry, re-sweep-idempotent) — the 2.5-day zombie was invisible on every operator surface before this.
- **PR #2122 — dependency bumps (govulncheck clears, #2120)**: otel 1.44.0→1.47.0 (GO-2026-6974), gorilla/websocket 1.5.3→1.5.4-pre (GO-2026-6278) — fresh OSV disclosures reached from existing call sites; go.mod/go.sum only.

### Fixed — board: the lease ladder's three post-#2100 prod regressions — first-observation renewal, paused rows in the ladder, renewal auditability

The probe row's 2.5-day zombie (task `615a8cf1`: claimed 22:44:02, parked 22:44:06, silently renewed every ~45m from 23:29:33 for 2.5 days, first nudge at park+90.87m, paused 23:30:59 and still renewed, wedged only 2026-11-22T19:06Z). Code-anchored at tag v0.44.19, all three with born-red pins.

- **R2 first-observation zero-baseline** (`api/internal/app/board_liveness.go`): on a ref's FIRST observation the DB leg baselined at the current `message_count` but the two FRAME legs baselined at ZERO — so any stamp this process ever saw for the session (the claim's own spawn turn, a pre-restart frame, another replica's replay) read as `MovedSinceLastSweep` and bought a silent renewal at the claim's first expiry: the park+45m nudge window was eaten and the nudge landed at park+90.87m, the original #2100 signature. The cursor maps are process-local, so a restart or replica handoff re-armed the free renewal — for a motionless claimant, forever. Fix: first observation baselines EVERY leg at its current stamp (the `dbCount` leg already did); the claim's own activity asserts itself from the next sweep on. Pin: `TestPinLeaseLiveness_FirstObservationBaselinesEveryLeg` (adapter) + `TestPinLeaseLiveness_ProductionWiring_ParkedClaimIsNudgedAtFirstExpiry` (end-to-end: real hub + real reconciler + real nudger — park ⇒ NUDGED at the first expiry sweep ⇒ verdict at the measure window's close, zero renewals on the trail).
- **R3 paused rows in the ladder** (`pkg/board/reconciler.go`): the victim scan (`stage='in_progress' AND NOT pending_input`) carried no pause predicate, so a paused row kept taking the ladder's arms — prod proof: the pause at 23:30:59 flipped the phase to nudge+renew and nudges/renewals/heartbeats continued for DAYS while paused. Fix: the scan now carries the EFFECTIVE #1747 pause predicate (`t.paused OR p.paused OR e.status='paused'` — the same one rule `effectivePausedTx` applies to writes) and a paused victim skips every ladder arm: no observation consult, no sentinel, no renewal — it lapses at its expiry through the documented LAPSE-not-freeze path (requeue to backlog where the paused flag parks it; the lease clock runs during a pause). New `paused_lapse` reclaim reason names it. `pause.go`'s stale "the nudge ladder need no paused special-case" note corrected. Pins: `TestPin_2100R3_PausedRowLapsesNotRenews` (+ the unpaused contrast arm and the task/project/epic scope arms).
- **R4 renewal auditability** (`pkg/board/reconciler.go`, `pkg/board/lease_events.go`): the ladder's renew arm minted NO audit event ("renewals never flood the trail") and the per-source renewal counters are process-local with no external surface — the zombie was invisible on every surface an operator reads. Chosen surface: ONE `board_events` row per ladder renewal (`action=renew`, payload: source + the expiry it replaced + the expiry it minted + the two budget counters), id-keyed on the expiry each renewal replaced (deterministic, unique per cycle, re-sweep-idempotent via `ON CONFLICT DO NOTHING`). Chosen over exposing the counters on `/metrics`: the counters answer "how many renewals fleet-wide", never "WHY is THIS claim still alive" — the trail is per-task, needs no dashboard, and the flood premise does not survive the ladder's own cadence (one renewal per expiry sweep, ~2/day/row at the 45m default — the same order as the nudge/reclaim rows the trail already carries per lapse cycle). The `leaseRenewalsBySource` counter stays (aggregate signal) and the S4 lease-event projection is unchanged. Pins: `TestPin_2100R4_RenewalMintsAuditEvent` + `TestPin_2100R4_RenewalCadenceIsDistinctRows`.
- **Re-pinned against the new first-observation posture** (behavior change, not regression): `TestIntegrationLeaseLiveness_ProductionWiring_ToolStartFrameRenews` (round 0 now challenges a first-observed claim instead of renewing on pre-claim frames; rounds 1-2 renew on the claim's own deltas — the mid-command worker still never lapses or wedges) and the busy/quiet-badge purity pins (purity is now pinned as cursor-absence + the next sweep's own delta, not as a free first-sight renewal).
### Fixed — board: heartbeat responses never credit progress — the #2044 orbit cap now trips for a declarer

The lease-ladder's heartbeat-orbit budget (#2044, `NoAdvanceHeartbeatCap`, default 3) was inert for any claimant that answered each sentinel with a `board_heartbeat` stamping wall-clock `now()`: the response arm's motion predicate (`observedProgressAt > stage_entered_at`) was vacuously true for such a responder, so `no_advance_renews` reset to 0 on every response, the lease re-extended forever, and the orbit cap could never trip. Prod proof: probe task `615a8cf1` ran ~40 renewal cycles over 2.5 days with `no_advance_renews` pinned at 0, wedging only once the responder went silent.

- **The heartbeat handler COUNTS, it never CREDITS** (`pkg/board/stage.go`): the response arm drops the client-clock motion-reset from the `no_advance_renews` CASE (every response — declared or arrival-only — increments the strike), and no longer writes `last_progress_at` from the declared stamp (that write poisoned the ladder's `no_epoch_motion` detector, which also re-credited the orbit observer-side). Lease renewal / sentinel slot-clearing / `busy_renews` reset are now gated on **below-cap only**; `last_heartbeat_at`, the heartbeat audit event, the sentinel slot-clearing, and the declined-at-cap behavior are unchanged. The ONLY motion resets are observer-side: a movement/busy/reaction renewal in the reconciler zeroes the budget, and the claim/persona mints (and a stage move) reset it — where real evidence lives.
- **Pins** (`pkg/board/heartbeat_orbit_2044_integration_test.go`, `…_2043_…`, `…_1847_…`): born-red 2044-C (a `now()`-stamping responder is now bounded — K responses climb the cap, K+1 declines, the next lapse wedges; red against pre-fix main), rewritten 2044-D (a now-declared response at cap counts+declines; the mover's escape is a stage move that zeroes the budget), 2044-E (the committed-sentinel response still counts its cycle), and 2043-C (the heartbeat never resets the lapse arm). The stale-declaring orbit (2044-A/B) and the arrival-only cap (`TestPin_P2_ArrivalOnlyResponsesHitOrbitCap`) are unchanged — green both sides.

## [0.44.19] - 2026-11-20

### Changed — runtime: opencode freeze-pin 1.18.15 → 1.18.35

- runtime: opencode freeze-pin 1.18.15 → 1.18.35 (workspace-roll wedge: freeze-pinned binary gave the delivery roll no content signal; #2100 fix could not reach workspace pods). The repo pin returns from the broken 1.19.5 coordinate to the 1.18.x line's latest (past the v1.18.16–.18 v1-DB-bad window; 1.19.x broke the legacy `/provider` + `/config/providers` routes — production emergency-reverted 2026-11-20). Golden fixtures re-captured on the 1.18.35 binary per the bump runbook (`sse_events_1_18_35_live.jsonl` + `event_store_1_18_35.jsonl` + ABI golden; config schema restored to the pre-1.19 shape); no new event types — taxonomy unchanged.

## [0.44.18] - 2026-11-20

### Fixed — board: #2100 due-marking dead in prod — P1 rebaseline-at-observation + loud /exchange artifacts; P2 store-native worker presence transport behind `LLMSAFESPACES_BOARD_PRESENCEV2` (default on)

The parking-forever incident class (evidence: park 16:56:20.80Z → nudge 18:26:55.08Z = 90m35s, exactly two 45m windows): due-marking was dead in production while every surface read green. Design of record: the lease-evidence-core designs (PR #2105).

- **P1 rebaseline (masking, unconditional)**: `boardLivenessHub.Rebaseline` re-bases the observation cursors at the current stamps after every landed due-mark — the first-observation zero-frame-baseline can no longer read the parking turn's trailing frames as movement one sweep later (ladderRenew erased the acceleration). Park→nudge ≤ 2 sweeps, pinned as state deltas.
- **P1 loud artifacts (dead recording)**: the three board file artifacts default under /exchange (the dual-RW subtree, FLAT names) — `.opencode-board-workers`, `.opencode-board-advances`, `.opencode-board-turnends`; legacy /workspace paths read ONCE while the new file is absent (upgrade grace), never written; hydration is per-line poison-tolerant and on-demand (mtime-gated — the emitting half sees sidecar appends without restarts). `record()` WARNs + `board_workers_registry_write_failures`; `board_advance_tail_write_failures` — the silent-EROFS class dies. Channel heartbeat: `board_turn_end_events_folded_total` + the `board_health` `event_channel` line `{last_fold_age_seconds, claims_active, degraded}` (stale fold + active claims ⇒ degraded) — the observability gap that kept the dead path invisible for days.
- **P2 store-native evidence transport (`LLMSAFESPACES_BOARD_PRESENCEV2`, default on; the kill-switch restores v1 emission verbatim)**: every harness turn-end publishes (opencode + pi legs); the registry consult the incident proved EROFS-dead is not even called; the payload adds `turn_started_at_unix_ms` (ABI regen: buf + sessiongen). Store-side advance: `ConsumeTurnEnd` derives `advanced` via NOT EXISTS on `board_transitions`/verdict `board_events` inside the guarded UPDATE (decision = the statement's own predicate; advisory pre-check keeps telemetry honest); pre-v2 emitters (no window) fall back to the payload flag — wire-compatible; file artifacts stop being authoritative under the flag. `NudgeMeasureWindow` (default 10m, loader floor 300s, helm-wired `board.nudgeMeasureWindowSeconds`): the nudge rung extends by THIS, not LeaseDuration — the 45→20m lease retune stays a SEPARATELY gated follow-up. Response-observed presence: a heartbeat with no `observedProgressAt` is a valid response; the arrival stamps the SERVER clock (pre-fix stored year-1).
- **Pins**: born-red by mutation for the two core fixes (rebaseline disabled ⇒ Timeline + 2100B FAIL; window→lease at the rung ⇒ WedgeAtWindow FAIL); 8 new board integration pins, 3 app pins (incl. the incident end-to-end ≤2 sweeps), 7 agentd pins, 3 sessionstate pins.
- **Deploy caveat**: the fix must roll to workspace pods — the emitting halves are agentd binaries; API-side gains are inert for pods on old runtimes (the reason prod still burns until rollout).

### Fixed — frontend: harness UX defects D1-D5 — ChatPage picker entrance, status.message surfacing, error-class fidelity (the harness-selection-flow audit's frontend findings; builds on #2110)

- **D1 (High, mobile flow-blocking)**: parked-unbound `Creating` workspaces now render a "Waiting for harness selection" panel with a "Start first session" CTA in ChatPage's main area — the flow's first mobile-visible picker entrance (the sidebar `+` is drawer-hidden on mobile); the false "usually takes a few seconds" copy is gone for the park. Same `ensureSession` path as the sidebar: single option binds silently, multi opens `HarnessPickerDialog`.
- **D2**: `WorkspaceStatus.message` typed and rendered in the transitioning panel — the controller's "waiting for harness selection" park reads differently from pod-building progress.
- **D3 (Medium-High)**: bind/create failures keep the picker open and render `ApiClientError.body.error` inline via the dialog's previously-dead `error` prop — the 500 `harness_bind_not_persisted` (with the kubectl CRD remediation), 409 `harness_immutable`, and 422 not-enabled classes are distinguishable; the dialog-less single-option path alerts the same honest text instead of the class-laundering "Failed to create session.".
- **D4 (latent)**: ChatPage's auto-create rides the bind-aware `ensureSession` wire (same endpoint, atomic bind+create — the old title-only body's title was already ignored server-side) and guards `harnessUnbound`: an unbound workspace never auto-creates; `ChatView.onNewSession` routes through the same guard. Invariant pinned by test.
- **D5**: `WorkspaceSessionList`'s dead `onNewSession`/`creatingSession` props now drive a real empty-state CTA ("Choose harness & start" unbound / "Start a session" bound / hidden suspended).
- Pinned by `ChatPage.harness.test.tsx` (9 tests) and `Sidebar.harness.test.tsx` +6; full frontend suite 243 files / 2797 tests green.

### Fixed — api: populate WorkspaceListItem.HarnessOptions — unstarve the first-session picker

`ListWorkspaces` never set `HarnessOptions` on list items, so the sidebar's picker decision always degraded to the `["opencode"]` fallback and the first-session picker could never render on any instance — every "new session" click on an unbound workspace silently bound opencode, regardless of `harness.enabled`. Observed live in prod (0.44.17, 2026-11-18): three workspace recreations all bound opencode with no modal while `instance_settings.harness.enabled = ["opencode","pi"]`; the list response carried zero `harnessOptions` keys on any item while the single-workspace detail response served the full set — the sidebar just never reads that surface.

- `WorkspaceListItem.HarnessOptions` (mirrors `Workspace.HarnessOptions`); `ListWorkspaces` hoists `enabledHarnesses` (instance-wide, one cached read per list) and sets it on every item. Same defect class as OrgID (#477) and PhraseID (#1757 r2): the list conversion dropped a field the frontend consumes. Pinned by `TestListWorkspaces_PropagatesHarnessOptions` (pi-enabled instance → every item carries the full set; unwired settings → `["opencode"]`, never nil).
- The python SDK's `WorkspaceListItem` carries `harnessOptions` + `bindBlocked` (the strict-kwargs list-canary crash — the #870 drift detector firing; rides the same merge).

### Changed — api: listing perf — count walks leave the request path, confirmed-miss retirement, models cache TTL

Measured on the live cluster: the API's session listing waited on up to 3 serial harness count walks per request (p95 1.26s, p50 120ms; 663 walk failures/hour against ghost rows) and /models paid a pod round trip on nearly every picker open (p50 838ms); DB and Redis ruled out.

- **Async count walks** (the #1880 serve-through redesign): the listing selects drift candidates synchronously and dispatches the walks detached (10s-bounded); the wire serves the index value this pass and the index converges through the same rebuild seam (tombstone consult → Register → RebuildMessageCount) for the next poll; inflight dedupe stops concurrent passes double-walking a row.
- **Confirmed-miss retirement**: after 3 consecutive typed `ErrSessionNotFound` misses a row leaves walk candidacy for 1h (re-arms after; a successful walk resets the streak); transient failures (pod-not-running, 5xx) never feed the streak; rows are never deleted here — the operator-reviewed reap path owns deletion.
- **Models cache TTL 5s → 60s**: invalidation seams cover catalog mutations (SetModel evict, credential-push evict, the #467 relay-transition live guard); the TTL bounds the residual pod-restart class.
- Expected live effect: `/sessions` p95 ≈ index-read latency; `/models` p50 ≈ cache-hit; `session_index_reconcile_outcomes_total{outcome="listing_count_retired"}` climbs then flattens.

### Added — board: typed waits on claims — the board_wait verb, wait_on/wait_reason, wire+health+UI surfacing

- **Migration `000060_board_typed_wait`** (api + helm mirrors, additive `.down`): `wait_on` TEXT CHECK in ('user','event') NULL-default, `wait_reason` TEXT. No backfill — pre-verb flagged rows render `wait_on='user'` by COALESCE at the read edge.
- **The `board_wait` verb** (`pkg/board/wait.go` `DeclareWait`): waitOn='user' = today's flag-op enter byte-identically (pending_input=true, pending_origin='worker', wait_on='user', wait_reason; same `pending_input_flag` event id/payload as the move_stage alias). waitOn='event' = pending_input stays FALSE, the claim persists, `wait_reason` required, ONE active event-wait per story (`wait_already_declared`), the condition parsed+validated at the verb edge — closed grammar `pr_merged(N) | ci_green(N) | story_done(tsk-…)` — and recorded ONLY in the `wait_declared` event payload (nothing executable crosses the worker surface). Conversions both ways are audited (`wait_cleared`).
- **Clears**: every mint (claim, task_start, persona, bounce, re-claim), forward stage move, verdict write, the #1946 criteria grant, depose/rearm, rc1 wedge/reset/escalation, rc2 drift landings; user-wait entry sites stamp `wait_on='user'`.
- **Surfaces**: GetTask `waitOn`/`waitReason`/`waitingOn` (camelCase); board_health `waiting` section `{short_id, wait_on, wait_reason, since}` on owner and workspace projections; UI badge "waiting on: \<reason\>" (user=amber, event=sky-blue) + worker-tree tooltip + health panel row; full parity — REST `POST /tasks/wait`, MCP catalog + dispatcher, agentd strict-args stamp, origin-plugin injection.
- **Ladder boundary pinned, not re-derived**: the victims scan's `NOT t.pending_input` predicate is untouched — event-waits stay full ladder citizens, user-waits freeze it unchanged; `due_mark.go` untouched (#2100's counters not regressed). No broker dependency: event-waits declare and sit; the wait-event-broker consumes the `wait_declared` events minted here.

### Fixed — board: #2107 — the gone-row audit trail (TaskEvents tombstone read) + row-loss completion pins

The 2026-11 silent row-loss class sealed its own audit trail: `TaskEvents` resolved the task row first, so the moment a row left the table its `board_events` timeline 404'd — WHO deleted WHAT became unreadable exactly when an investigation needed it (loss instance #5 was the investigation story itself). The delete contract already preserved history (delete events embed the full row snapshot — "remove the object, not the history"); this adds the missing read path.

- **Tombstone read (`pkg/board/reads.go`)**: when the row no longer resolves, anchor the trail through `board_events` (item_id directly for UUID input; else any task-scoped event payload carrying the short id — create_task, delete_task, and dependency events all carry it), then serve the same timeline query the live path runs; the `TaskEventsTombstone` adapter arm returns the trail + the project it names (the ownership perimeter's anchor when there is no row). No anchor ⇒ the caller's original 404 stands — never-existed and below-store losses stay distinguishable (the #2107 investigation fork).
- **REST perimeter**: the task-events route derives its ownership perimeter from the trail's project when the live row is gone (foreign trails stay plain 404s, same as foreign rows).
- **Row-loss completion pins** (`pkg/board/row_loss_2107_integration_test.go`): `EpicCompletionNeverPurgesOpenSiblings` (the #2107 repro — the epic refuses to complete over open siblings, the rows survive verbatim, zero delete events; the complementary all-done completion keeps every story row: the purge theory pinned dead), `TaskEventsSurviveDelete` (born-red for the fix: create + delete events, the embedded snapshot, both address forms, the project anchor), `TombstoneKeepsTheHonest404`. Anchor indexes: migration `000061_board_events_tombstone_indexes`.

### Added — testing: the recently-shipped coverage wall — integ/e2e for the .15/.16 bug classes (gap matrix + envtest lifecycle + kind skew e2e + rail drain wall + phone smoke)

Owner direction 2026-11-17: integration and e2e tests around the recently-shipped features — and the bug classes they exposed. The .15 bugs proved per-story pins existed but missed real user paths: the board rail shipped with no orientation/viewport-change test, and the workspace refresh/start starvation (PR #2088: CRD-skew starving the legacy-harness backfill arm and the phase machine) passed every unit pin.

- **The gap matrix** (`reports/audits/recently-shipped-coverage-matrix.md`): the per-feature inventory (CI / nightly / local / absent) for the recently-shipped surface — board rail, workspace lifecycle, harness bind-once, wrap-up machinery, turn-end lane — with the finding that every recent lane's born-red pins already execute in some workflow (none local-only), and the two structural gaps this PR closes: no real-apiserver execution of the 2088 class (fake-client interceptor only), and no rail drain-state/phone-smoke execution beyond the all-done shape.
- **Envtest lifecycle suite** (`controller/internal/workspace/lifecycle_envtest_test.go`, `//go:build envtest`) against a REAL apiserver serving the PINNED pre-.15 Workspace CRD (`testdata/legacycrd/`, from tag v0.44.14 — the harness-less shape a normally-upgraded cluster serves): LC-1 pruning-is-real (typed write ACCEPTED, field ABSENT on read-back), LC-2 start completes under skew, LC-3 refresh-compute recycles and observes the generation, LC-4 suspend/resume preserves state (pod gone, PVC RETAINED, resume → Active), LC-5 convergence once the CRD is patched (the kubectl-apply hot reload, 90s schema-reload probe window). Wired into `envtest.yml` as an EXPLICIT step (the #820 drift class: a suite no workflow executes is not a suite). Born-red re-verified 2026-11-20: LC-2 FAILS on `dc5632044^` (67s starvation, no pod ever built), PASSES on main (6.4s).
- **Kind-tier skew e2e** (`scripts/workspace-lifecycle-skew-e2e.sh` + `.github/workflows/workspace-lifecycle-integration.yml`, the us2-kind pattern): pre-.15 CRD applied BEFORE helm, controller-lean chart `--skip-crds` (the skew survives), then the owner-visible path — start → Active, refresh → recycle → Active, suspend/resume with PVC retention, and the operator's CRD apply converging the harness stamp (controller restart = the crash-safe attempt-map reset). PR-path-gated on the phase-machine surface + weekly + dispatch. Pinned by `scripts/workspace_lifecycle_script_test.go` (bash -n, the skew wiring order, the fixture drift guard, the us2 incident classes, every leg present).
- **Rail drain-state wall** (`frontend/tests/e2e/board-rail-drain.spec.ts`): each of the four columns drained ALONE while the rest stay loaded, the fully-empty board, and a column draining LIVE on reload — measured width fractions inside the fixed-basis bands, the skeleton affordance, the drop zone surviving. Closes the gap where only the all-done shape was pinned.
- **Phone-viewport smoke** (`frontend/tests/e2e/board-mobile-smoke.spec.ts`, thin but broad): task kebab opens on-screen at 375px and its Pause action fires the POST; the done cap's show-all affordance reachable from the done page, drawer opens with all 13 and closes; the project kebab's archive action fires; settings surfaces render with NO horizontal overflow (the #1629 class).
- Playwright `webServer.timeout` 10s → 60s (the flake discipline: generous cold-start readiness window, never tight test timing).
### Added — CRD-skew convergence (#2092): release-train CRD guard, skew alerting, degraded bind UX, create-time capability probe, recovery helper

The 2026-11-17 incident class, closed end-to-end: `helm upgrade` never upgrades `crds/`, the production Flux CRD path was not bumped with the .15/.16/.17 train, and the cluster served the pre-0.44.15 Workspace CRD (no `spec.harness`) — the apiserver silently pruned every bind write, so born-unbound (picker-path) workspaces wedged in `Creating` forever: no pod, no convergence, no alert. The .16 fix had made the bind fail loud; this lands the guard, the page, the honest UX, the creation-time refusal, and the sweep.

- **Release-train CRD guard (repolint + release doc)**: `deploy/flux/crds/` — the tracked Flux path mirror (byte-identical copies of ALL platform CRDs + a kustomization listing exactly that set). `FluxCRDDriftCheck` (`make repolint`, pre-commit + CI) fails the PR that changes any `helm/crds/*.yaml` without the mirror bump — schema change = train gate on CRD apply, in the SAME PR. Fix side `make flux-sync-crds` (the `chart-sync-migrations` shape). `docs/release-bump-checklist.md` gains the §1 row, the §2 config-PR CRD-apply step, the §5 guard row, and §6 "The CRD apply train gate". Born-red: synthetic drift fails the real binary (verified), `TestLive_FluxCRD_NoDrift` is the CI pin.
- **Observability (#2047 fatigue discipline)**: controller gauge `llmsafespaces_crd_skew{crd,field}` — ONE series per pruned-field class (a fleet-wide wedge is one page, never a per-workspace storm), set on the backfill pruned verdict, healed the moment a write verifies; a once-per-process startup capability probe (server-side DRY-RUN create of a minimal harness-bearing Workspace — empirical, zero new RBAC, conclusive-only) arms it from the first reconcile; an on-skew 10m re-probe (piggybacked on reconciles, no new loop) heals it even when no legacy workspace backfills. API counter `llmsafespaces_harness_bind_not_persisted_total{surface}`. Alerts: `LLMSafeSpacesCRDSkew` — **critical**, `for: 15m`, auto-resolves on heal (never a manual clear, cannot dangle); `LLMSafeSpacesHarnessBindNotPersisted` — warning echo (increase over 15m held 5m; fires only while users are actively blocked). Shape pinned by `TestMonitoring_PrometheusRule_CRDSkewAlerts`.
- **Degraded bind UX (ruling 3)**: `WorkspaceReasonBindNotPersisted` on a True `HarnessBindingPending` — written by the API's bind-verify failure (best-effort, the `ReportRelayBatchOutcome` retry idiom), healed by any successful bind. The controller parks BOTH steady reasons (the gate writes nothing on a parked degraded verdict — pinned pre-change flap). `WorkspaceListItem.bindBlocked` rides the list; the Sidebar renders the amber hint **"blocked on cluster CRD — operator action required"** (tooltip: remediation + "the bind did not land — the workspace remains unbound, so re-submit the harness choice after the CRD lands and it will bind") INSTEAD of the unbounded `Creating` text. Contrast pin: the healthy unbound wait is unchanged. Review r2: the bind write no longer deletes the born-unbound marker — a pruned bind must leave the workspace re-drivable (marker + empty harness), so the marker is removed only after the read-back verify confirms the bind landed.
- **Create-time capability probe (ruling 4, the #2051 lesson)**: an omitted-harness create on a skewed cluster is REFUSED — **503** `crd_missing_harness_capability` (a named, temporary server-side condition, never an unexpected 500), "a workspace created without an explicit harness can never bind on this cluster — pass an explicit harness or upgrade the CRD". The probe is empirical (dynamic-client server-side dry-run create), cached (60s TTL + invalidation the moment a bind verifies un-persisted — never per-request), and INCONCLUSIVE-NEVER-GATES (#1685 posture; the bind-verify remains the runtime authority). Explicit-harness creates are untouched (bound-at-create degrades to the legacy path under pruning — the backfill owns it; never wedges). Wired via the `SetAgentAdapter` house pattern (`ArmCRDCapabilityProbe`; nil = inert).
- **Recovery (ruling 5, SOFTENED — no new controller loop; the 10m cadence already retries, the alert brings the human)**: `local/crd-skew-rebind.sh` — the one-shot enumeration + re-bind sweep: lists born-unbound wedged workspaces (empty harness + the discriminator marker — legacy empties excluded, pinned), `--rebind[=opencode|pi]` re-drives each bind as one merge patch (harness + marker removal, webhook-admitted) and **VERIFIES every bind reads back non-empty** — a still-empty read-back exits 1 naming the stale CRD, never a silent partial success. Operator + user recovery paths documented in `docs/operator/upgrading.md` — "CRD skew recovery" (detection, the runbook, the user's picker/PUT re-drive, prevention).
- Pins across all six rulings: create-refusal/explicit-harness/unknown-never-gates/supported-invisible; cache TTL + invalidation; condition upsert idempotence + the list mapping; gauge set/heal; probe conclusiveness matrix + once-per-process + re-probe cadence; BindNotPersisted parked (zero status writes); backfill-degrade unchanged (the full SKEW-1..5 family green); the drift born-red. Gates: Go suites (api services/controller/repolint/local/helm), `make fmt-check`, vet, tsc, eslint, full vitest 2773/2773.
### Added — docs: frontend complexity audit (read-only; reports/audits/frontend-complexity.md)

- Findings matrix FC-1..FC-9 for `frontend/src`: ChatPage's 10 inline state machines (21 spec files / 6,962 test lines, base spec included; the hookcount meta-spec as shape evidence; reset-machine r1/r3 and reconcile-gate #447/#1687 bug-hiding evidence), SessionActivityProvider's ~1,050-line SSE handler + fresh-context-identity re-render cost, BoardPage's 9 machines (17 spec files / 4,620 test lines; 49 useState; the rail/focus/kebab 5-day fix cluster; ~950 unextracted lines), the settings/org/platform tier duplication (credential trio ~50-60% duplicated with 4 shipped divergences; `McpServersTab` as the in-repo scope-prop exemplar), and the v0.15 refresh incident (`dc5632044`) as a domain-staleness shape lesson.
- Top 5 simplification candidates ranked by value/risk, each with a functional-equivalence argument; no code changes.
### Added — board: the wait lifecycle taught at claim time — turn budget, wait-type decision table, nudge contract, report-then-stop anti-pattern (tsk-petite-seasoning-wiggles, the teaching half)

- **The charter template carries the discipline** (`api/internal/app/board_spawner.go` `boardCharterPrompt`): a shared TURN BUDGET & WAITS block renders on BOTH arms (worker and persona — a reviewer persona fails these rules exactly as an implementer does): (1) the turn-budget rule — a turn is a unit of WORK, not progress; never end it at a checkpoint or 'natural pause point', only at completion, blockage, or a DECLARED external wait; (2) the wait-type decision table — a USER decision → `board_move_stage` to `pending_input` with the question stated (never for events), an EVENT (CI/review/PR) → keep the turn alive with a bounded watch (`gh pr checks --watch`, cap ~12 min) OR end the turn declaring the event-wait and its condition, nothing to wait on → keep working; (3) the nudge contract AT CLAIM TIME — heartbeat ONCE, FIRST, then continue working / advance the stage / declare failure with reason; never speculate about heartbeats, they answer nudges only (stated in the charter, not just the nudge text); (4) report-as-you-go stays, with stopping-after-the-report while work remains named as the anti-pattern. The nudge lines moved out of the arm trailers into the shared block (full-strength); the worker trailer keeps its "Work the task to completion" opening and the persona arm keeps dropping the implementer loop.
- **The board-patterns doc** (`docs/automation/sprint-board-patterns/process-discipline.md` + the byte-identical embedded copy): "Push and turn discipline" becomes "Turn budget, waits, and push discipline" — the old "push, verify the run started, END the turn" rule refined into the declared-event-wait / bounded-watch pair; sleep-then-check loops stay banned (No sleep-polling) with the capped watch named as the sanctioned waiting tool; the claim-discipline nudge bullet states the full contract; the charter-writers note records that the template itself carries the core teaching at claim time.
- Pinned by: `api/internal/app/board_review_charter_test.go` `TestCharterPrompt_RendersWaitLifecycle` (nine fragments on both arms + the persona arm still drops the implementer loop) + `cmd/workspace-agentd/pattern_docs_test.go` board-catalog content pins +5 (`unit of WORK, not progress`, `with the question stated`, `bounded watch`, `stopping after the report`, `answer nudges only`).
- Teaching half only — no tool behavior changed. Coordinates with the 2058 prelim-pattern lane by adjacency (disjoint doc files; the shared pin list extended mid-list, clear of its end-of-list append).
- **Union with the engine half (2104, typed waits, merged mid-flight)**: the wait-type table now teaches the typed verb — `board_wait {waitOn: "user", waitReason}` IS the pending_input flag-op with the question stated (`move_stage toStage=pending_input` stays the alias), and `board_wait {waitOn: "event", condition}` carries the closed grammar (`pr_merged`/`ci_green` take a PR number, `story_done` a `tsk-…` short id); the charter block, both doc copies, and the pins (charter + catalog) updated together.


### Added — docs: cross-surface simplification roadmap — the six complexity audits synthesized into 15 ranked, sequenced initiatives + the do-NOT-touch armor list (tsk-chilled-hawthorn-notices, read-only)

- **Deliverable:** `reports/audits/simplification-roadmap.md` — the synthesis of all six surface audits (board-engine #2098, api-app #2096, agentd #2097, emission-defenses #2095, frontend #2099, ci-release #2094): an 8-theme cross-surface dedupe map, 9 evidence-cited conflict adjudications, 15 ranked initiatives each with value/risk/sequencing and a functional-equivalence anchor, the sequencing DAG, a 16-entry do-NOT-touch armor list (each with live incident provenance and the no-equivalent-simplification argument), and 8 functionality/verification-reducing findings flagged OUT of scope by charter.
- **Headline sequencing calls:** the episode-reset fragment and the strict-args lockstep retirement land BEFORE the wait-lifecycle implementation (its columns join the fragment; its tools skip the stamp-mirror tax); the `last_attempt_failed` derivation folds into the wait-lifecycle migration window; the ladder extraction lands AFTER; the 22→8 collapse stays NO-GO (owner-gated phase-4 fence affirmed). Release-train automation is HARD-gated on #2092's CRD guard set (PR #2093 open at this head). ~95+ runner-min/PR recoverable across the two CI initiatives; 4 shipped user-facing divergences closed by the credential-trio unification; 3 recurring bug classes made structurally unwritable; the unwired ledger compaction closed as a live unbounded-growth liability.
- No code changes — the roadmap document, a worklog, this entry, and a COORDINATE row are the only artifacts.

### Added — docs: pkg/board engine complexity audit — the 26-column state inventory, the incident-hardening stack as a sum, and the honest 22→8 evaluation (tsk-sappy-nickel-shines, read-only)

- **Deliverable:** `reports/audits/board-engine-complexity.md` — a findings matrix (15 rows, classed proportionate/collapsible/dead, each origin-traced to its incident or marked accretion) over the ~15.4 kLOC non-test engine: the 26 task state columns and the 11-arm ladder precedence they feed, the #2042→#2061/wrap-up hardening layers' interactions and overlaps, and the seams (reconciler 1,781 LOC / stage write sites / the 32-site audit surface / the 14-knob config lattice).
- **Headline:** the dominant cost is the episode-reset threading discipline (~10-column clear-the-claim set re-typed at 11+ exit sites — the package's worst observed bug class, and what #2060's collapse was chartered to remove); a SQL-fragment consolidation is the top-ranked candidate at ~1/50th the collapse's risk.
- **22→8 verdict:** NO-GO now, narrowed GO later — the columns are load-bearing single-statement SQL predicates (the resolved replica-arbitration design), three of the eight ClaimEvidence fields are new state rather than derived state, and the wire cost is permanent. Survivors: derive `last_attempt_failed` (verified ≡ `failure_count > 0` at every write site), treat the sentinel triple (`nudge_id`/`nudged_at`/`last_heartbeat_at`) as one slot, cap future evidence at jsonb slots (the `salvage` precedent).
- No code changes — the audit document, a worklog, and this entry are the only artifacts.

## [0.44.17] - 2026-11-18

### Fixed — board: the portrait rail layout re-applies STRUCTURALLY on rotation — CSS md-authority over focus widths, rotation clocks, snap-position ownership (owner report #3, 2026-11-17 second occurrence: the symptom survived the .16 event-delivered guard)

- **The symptom (owner, real phone, post-.16)**: rotating landscape then back to portrait still leaves the sprint board columns at the wrong sizes — the portrait 95/3+5-peek layout does not re-apply. The .16 fix (PR #2087) made the lens exit event-delivered (`mdPlus` state + render guard) and its own record carried the residual: "a genuinely UNDELIVERED event still leaves mdPlus stale; no poll." The owner's rotation landed in that residual — the md row's correctness was a function of ONE delivered `matchMedia` change event.
- **The reproduction boundary, measured**: five probes (setViewportSize round-trips, CDP `setDeviceMetricsOverride` with `screenOrientation` — the real rotation shape, real swipes then rotation, mid-transition rotation, frozen-page rotation) all converge in Chromium — the .16 guard works whenever events deliver, and Chromium always delivers. The residual defects are structural: (1) the focus widths carried NO `md:` variants, so the md row was reachable only through correct JS state — any stale `mdPlus` renders portrait focus geometry at md+ and back, the owner's literal symptom; (2) the viewport-class truth had ONE clock (matchMedia change) — a lost event never heals (no resize/orientationchange listener anywhere); (3) nothing owned the rail's scroll position across a class change — rotation scroll-restoration replays stale content offsets against CHANGED column widths, and a rail left straddling two columns reads as "wrong sizes" even with every width class correct. The e2e orientation pins asserted widths only, never position.
- **The fix (three walls, `BoardPage.tsx` only)**: (1) **CSS authority** — `STAGE_COL_FOCUS_MD_WIDTH` gives every column in ANY focus state its overview `md:` width (mirroring `STAGE_COL_WIDTH`'s md: halves exactly, in_progress's `md:min-w-[8rem]` included, so tailwind-merge resolves identical md geometry): at md+ the media query alone renders the 24/28/24/24 row with the lens state stale, dead, or adversarial; (2) **the rotation clocks** — the `mdPlus` effect additionally subscribes `resize` + `orientationchange`, each an idempotent re-read of `mq.matches`: every real rotation fires resize on both engines, so a lost mq event heals on the next resize frame, and a same-class resize is a no-op (React bails on the unchanged value); (3) **position ownership** — the crossing effect (flip-gated) re-derives the nearest column start from live geometry once the width transition settles and re-snaps to it on the md+→portrait crossing, the same "target settled geometry, never a moving snap area" contract every other mode change honors; already-legal restores are left alone (>1px guard).
- **The born-red record (the exact residual, honestly simulated)**: `BoardPage.orientation.test.tsx` (NEW, 7 tests) flips a controllable matchMedia's `matches` WITHOUT any event — the honest shape of the lost event. On pristine main: **5 failed / 2 passed** (the CSS-authority pair, the resize heal, the orientationchange heal, and the portrait re-snap RED; the idempotence and on-column no-op pins green on both trees). With the fix: 7/7. Mutation-separated: each wall's pins redden only when that wall drops.
- **The e2e wall (`board-rail-touch.spec.ts` 6→7)**: both orientation tests now assert `expectSnappedLegal` — scrollLeft inside a column's valid snap range after EVERY rotation step (the previously absent assertion class) — and a NEW test drives the round-trip through CDP `setDeviceMetricsOverride` + `screenOrientation` (the real-rotation emulation shape): both directions fraction-exact to a fresh portrait mount, rapid cycling converges, the lens round-trip resets, legality at every step. Scope stated honestly: the e2e orientation tests are green on pristine main too (Chromium delivers events and restores legally in pure flows — verified by a mutation run); they are the geometry wall, while the undelivered-event residual is caught by the jsdom pins — the record names which layer catches what.
- **Evidence**: vitest full 239 files / 2762 passed (2755 base + 7 new); e2e `board-rail-touch.spec.ts` 7/7, `board.spec.ts` + `sidebar-gesture.spec.ts` + `app-shell-viewport.spec.ts` 60/60; `tsc` clean; eslint 0 errors (BoardPage's pre-existing exhaustive-deps warning on base); `make fmt-check` clean (no Go changes).

### Added — board: wrap-up verdicts — the close verb + gap discipline + recursion cap + human ack (epic wrap-up review, design §§4/§8-9/D4/D6-D7)

- **The close verb** (`pkg/board/wrapup.go` + REST `POST /me/tasks/:id/wrapup-verdict` + MCP `board_record_wrapup_verdict` + the agentd worker tool): `RecordWrapUpVerdict` — the epic wrap-up review's ONLY sanctioned close, an ENGINE-OWNED closed wire schema (`verdict` pass|gaps; `reportUrl` required on both — it is the close's evidence; `gapRefs` required non-empty iff gaps; `notes` capped 8 KiB; a story verdict's approve|fail refuses). Guard chain: kind → stage (≠ in_review is a stale replay: 200-with-original) → the row's LIVE claim token (unconditional, every surface — even the owner) → Done-guard parity (all criteria met + reportUrl; the reviewer checks its own criteria via the #1946 grant) → GAPS refs resolve to same-epic, gap-tagged stories filed since mint (did-you-mean on a miss). One transaction: the row's →done (report as evidence) + `advanceWatermarkTx` (mint-time watermark, ledger +1, pointer cleared) + the deterministic `wrapup:verdict:<taskID>` audit row (one verdict per row, ever — replay converges) + on PASS the DIRECT guarded epic completion (never a seam re-run; the deterministic `wrapup:epic_complete:<epicID>:<wrapUpTaskID>` rides the tx — the closing row's id discriminates ack/reopen cycles; 0 rows = a story reopened under the verdict → the epic stays open, no mint). The cap does NOT gate the terminus — PASS at exactly the cap ALSO completes. GAPS is NOT a fail-verdict: no bounce, no implementer re-dispatch; the non-done gap rows hold the epic by the ordinary drain predicate alone. Mid-settle failpoint `wrapup_verdict.settle` pins both-or-neither.
- **The human ack** (`AckWrapUp` + REST `POST /me/epics/:id/ack-wrapup` + MCP/agentd `board_ack_epic_wrapup`, manager verb): the recursion cap's exit — a DEDICATED epic-level state + manager verb (`requireManagerAction`), never a pending_input flag (epics have none; the task-level vocabulary stays closed). One transaction: the guarded reset (ledger → 0, ack flag cleared, PARKED pointer cleared — a LIVE in_review review is never acked out from under its reviewer; 0 rows = the original echo, no event) + the drain re-run (an acked, still-drained epic mints its next wrap-up immediately — the human said continue). Also the manager-override un-wedge: a raw manager →done on a wrap-up row runs NO settle (the pointer parks, fail-visible) until the ack clears it.
- **Surfaces**: `board_health` gains an `ack_waits` section (armed ack-waits + parked pointers, owner and workspace projections); epic reads carry `wrapup_cap` beside the engine story's flat wrap-up fields; OpenAPI paths + schemas for both verbs; the agentd strict-args + origin-plugin stamp sets grow the ack tool (parity-pinned).
- Pinned by: `pkg/board/wrapup_verdict_unit_test.go` + `wrapup_verdict_integration_test.go` (PASS terminus/atomicity/reopened-story, the GAPS ref matrix, delta-scoped re-mint, replay convergence, the guard chain, the failpoint, the full cap→ack-wait→ack→re-drain loop, the parked-pointer clear) + `api/internal/handlers/board_wrapup_rest_test.go` + the agentd coverage lists. Full `pkg/board` suite green incl. `-race`.

### Added — frontend: first-session harness picker — the frontend's only harness interaction (owner ruling 2026-11-16; epic "User-facing harness switching" re-scope, story tsk-vibrant-geyser-masks)

- **The re-scope**: no switch UI exists or ever will — one harness per workspace, bound once, immutable. The workspace's harness is decided exactly once: by the FIRST-SESSION PICKER on an unbound workspace. Zero switch affordances anywhere (pinned by absence tests); the settings surface never offers harness controls beyond a read-only badge.
- **The picker** (`frontend/src/components/workspace/HarnessPickerDialog.tsx`): on the first session of an unbound workspace with multiple enabled harnesses, a selection modal renders the `harnessOptions` offer list — name, one-line blurb, icon — with the platform default (opencode) preselected and a required selection ("this choice cannot be changed later"). Submit rides the existing `POST /workspaces/{id}/sessions/new` call with `{harness}` in the body (the bind-once API's atomic bind + create); cancel creates nothing. Unbound workspaces park in Creating with no pod, so the "New chat" trigger now renders for them too — it IS the bind's entrance.
- **Single-option auto-bind**: exactly one enabled harness binds silently with no modal (no decision to make); the offer list degrades to opencode-only when a listing predates `harnessOptions`.
- **Bound workspaces**: a read-only `HarnessBadge` in the sidebar header row and a badge + permanence note in the workspace settings drawer — informational spans, never controls. Subsequent sessions never see the picker. Enablement changes never disturb bound workspaces (immutability protects them — the API's pin).
- **Unbound-empty state**: an unbound workspace with zero sessions renders the "Choose a harness when starting your first session" hint under "No sessions yet".
- **a11y per the #2021 discipline**: Radix Dialog (modal focus trap, Escape, aria-modal), the options are a roving-tabindex radiogroup (arrows/Home/End move selection, focus-visible rings), and a polite live region announces the selection.
- Pinned by: `HarnessPickerDialog.test.tsx` (render/preselect/submit/keyboard/roving/announcements/error/cancel), `Sidebar.harness.test.tsx` (picker-exactly-once incl. the bound-workspaces-never-ask and single-option-silent-bind pins, submit→ensureSession body, unbound hint, header badge), `WorkspaceSettingsDrawer.harness.test.tsx` (bound/unbound rows + the zero-switch-affordances absence pin).

### Changed — runtime: opencode 1.18.15 → 1.19.5 (PR #2083, automated bump + the runbook's human half)

- The pinned runtime binary bump with the merge-checklist executed: a real 1.19.5 capture (`sse_events_1_19_5_live.jsonl` + `event_store_1_19_5.jsonl`, the tool-part lifecycle now pinned current), the six test tables registered with conscious re-pins, ABI goldens regenerated (byte-identical — no schema drift, no new event types), the V2 queue-drain and origin-plugin freeze legs re-verified on 1.19.5, and a `.trivyignore` accept for CVE-2026-112366 (picomatch, dev-only transitive dep, no fixed version published — fleet-wide environmental advisory).

## [0.44.16] - 2026-11-17

### Fixed — board: the portrait rail swipes again — the app-wide touch-pan suppression lifted (v0.44.15 owner report, 2026-11-16)

- **The symptom (owner, on a real phone)**: the portrait 1x4 rail rendered correctly (trio at 95%, done peeking at 5%) but a horizontal swipe did NOTHING — done could never be scrolled into view, swiping never moved anything, the focus-column lens never engaged via swipe transit. "The rail is visually right and functionally dead."
- **The diagnosis (measured, not guessed — trusted CDP touchscreen input at 390x844)**: TWO stacked suppressions, both older than the rail, both invisible to every existing test because programmatic scrolls (`scrollTo`/`scrollIntoView`/keyboard) bypass touch-action and never run a touchmove's default action. (1) `useSwipeableSidebar`'s non-passive `touchmove` on the shell root `preventDefault()`ed EVERY horizontal-dominant move app-wide, claimed or not — the native pan was canceled before it began (probe: every horizontal touchmove arrived `defaultPrevented`, `scrollLeft` never left 0; freeing `touch-action` alone changed nothing). (2) `touch-action: pan-y` on `html`, `body`, and both shell roots (`AppShell`/`PortalLayout`) — touch-action INTERSECTS along the ancestor chain, so a root `pan-y` forbids horizontal touch panning for every descendant, and no descendant can re-enable what an ancestor disabled. The task's prime suspect (content width == viewport width) was DISPROVEN first: the rail already overflows (`scrollWidth 713 > clientWidth 364`; done renders its full page in content — the 95/5 split is the viewport framing, and that existing pin was already green).
- **The fix (both layers, minimal semantics)**: the hook now claims (cancels the default for) ONLY the two gestures it owns — an edge-zone rightward drag opening a closed drawer, a leftward drag closing an open one; every other horizontal-dominant touchmove passes through uncanceled. History swipe-back stays dead regardless: `overscroll-behavior-x: none` (the load-bearing #1629 declaration) owns that, and edge-zone touches were already claimed at touchstart. The four root `pan-y`s become `pan-x pan-y`: the document never scrolls horizontally (h-dvh overflow-hidden shells), so pan-x changes nothing about the viewport — it only un-restricts sanctioned nested scrollers; pinch-zoom and double-tap-zoom stay disabled (any non-auto value disables them).
- **The born-red pin (trusted-touch e2e, `frontend/tests/e2e/board-rail-touch.spec.ts`, NEW)**: real CDP touchscreen swipes (touchStart/move/end, 5px steps + a deceleration tail, geometry-sized drags off the measured snap boundaries) — on unmodified main the three touch pins are RED (swipe pans nothing; snap-per-column dead; focus-mode swipe transit dead) while keyboard and landscape stay green; with the fix, 5/5 — done FULLY reachable by swipe AND arrow keys at 390x844, mandatory snap settling exactly on each column's valid snap range (range-aware: done's page is wider than the snapport, so CSS snap admits [337,349], not a point), the chevron-enter lens with a real tap, the swipe transit firing on the native `scrollend`, Escape exiting re-centered, and the md+ landscape row (no scroll, chevrons hidden, a swipe pans nothing) unregressed. The spec also carries the hard-won calibration notes (≈0.85× drag delivery, the layout-stability gate, the sidebar edge-zone and auto-open drawer hazards) so the pins stay deterministic.
- **Unit pins updated**: `useSwipeableSidebar.test.ts` — the old "blanket horizontal claim" pin FLIPPED (it pinned the exact behavior that killed the rail; the new pin anchors the contract flip at the same place) plus a five-arm "claim scoping" describe (unclaimed non-edge/rightward/closed-away moves pass uncanceled; edge-open and open-close still cancel); `styles/index.test.ts` pins `pan-x pan-y` on html/body (and not bare `pan-y`); `AppShell.test.tsx` pins the shell root's `pan-x pan-y`.
- **Owner report #2, folded in (2026-11-17): rotation left the columns at wrong sizes — the focus lens could survive an orientation change.** The rail's overview widths were never the problem (pure `md:` viewport media queries; pinned: portrait→landscape→portrait and rapid cycling restore the portrait layout fraction-identically WITHIN THE PINNED TOLERANCE (`toBeCloseTo(…, 1)` per column fraction; the rapid-rotation segment re-checks the class ranges), overflow restored, in Chromium emulation) — the hole was the md force-exit being EVENT-DEPENDENT: a single `matchMedia('(min-width: 768px)').addEventListener('change')` with an early return when unavailable, so an event lost to the unsupported arm left the portrait-only focus widths rendered at landscape (and back) — exactly "focus-mode width state surviving the re-layout". The reset is now STATEFUL AND RENDER-GUARDED: `mdPlus` is component state (re-read on mount and on every delivered event across BOTH subscription arms — the modern path plus the legacy `addListener` arm for pre-Safari-14), the RENDER treats md+ as "no lens can show" (`effectiveFocused = mdPlus ? null : focusedIndex` across every focus-driven render site — closing the inter-effect window and the unsupported-addEventListener hole), the crossing effect syncs the state (exit notice + re-center), and `applyFocus` is a no-op at md+ (keyboard Enter mirrors the md:hidden chevron). Event-driven like the codebase's other media state — no poll fallback: a genuinely undelivered event still leaves `mdPlus` stale (the delivered guarantee is the two subscription arms + the mount read + the same-render guard, strictly stronger than the single-listener main).
- **Orientation pins (the same trusted-touch spec)**: portrait↔landscape round-trips restore the EXACT layout per class (fraction-identical to a fresh portrait mount), rapid repeated rotations converge, and a lens entered at portrait resets to overview at md+ (chevrons hidden) and stays overview back at portrait — `board-rail-touch.spec.ts` now 6/6, three consecutive runs.
- **Evidence**: e2e `board-rail-touch.spec.ts` 6/6 ×3 consecutive (and 3-red/2-green on pristine main — the born-red record); `board.spec.ts` + `sidebar-gesture.spec.ts` + `app-shell-viewport.spec.ts` 60/60 (the #1629 edge gesture, rail suite, focus suite, viewport pins all hold); full vitest 2753/2753; `tsc` clean; eslint 0 errors (7 pre-existing warnings in generated `*_pb.ts` + BoardPage's pre-existing exhaustive-deps, present on base); `make fmt-check` clean (no Go changes).

### Fixed — refresh-compute dead on .15 (and start stalled): a CRD-skewed legacy-harness backfill starves the workspace phase machine (owner report 2026-11-16; start-path confirmation 2026-11-17)

- **The symptom**: "refreshing compute via the UX no longer works — workspaces are not refreshing" (owner 2026-11-16), widened 2026-11-17 per owner confirmation: **starting workspaces never complete provisioning either** — the same starved phase machine gates EVERY phase's dispatch. The refresh POST returns 202 and nothing happens; the sidebar's phase never changes (no live updates, and the mutation's own invalidation refetches the same stale phase); a legacy workspace mid-start never gets its pod built.
- **The root cause**: the bind-once lane's controller arm (`reconcileHarnessBinding`) backfills every legacy workspace (marker-less `spec.harness == ""` — the whole pre-.15 fleet) to explicit `opencode`, and returns `handled=true` (stop the pass) whenever it attempts the stamp — assuming UPDATE success means the stamp landed. On a normally-upgraded cluster that assumption is false: **helm never upgrades `crds/` on `helm upgrade`** (helm/README.md — the CRD apply is a manual step), and a structural apiserver serving the pre-.15 Workspace CRD **prunes the unknown field and returns success**. The stamp never lands, the next reconcile backfills again, `handled=true` again — forever. The phase machine never dispatches: the refresh-compute `restartGeneration` bump is never observed (no recycle), no phase transitions fire (`onPhaseChange` → `workspace.phase` SSE → UI invalidation all dead), suspend/resume/health handling silently gone, and the backfill itself is a hot write loop racing every API CRD write. The controller test seam `SetDefaults_Workspace` still stamps `Harness: opencode` into fixtures (the M5-b mirror of the OLD schema default), so the legacy arm shipped with zero coverage of its failure shape.
- **The fix (root cause, no polling band-aid)**: `backfillLegacyHarness` VERIFIES persistence (read-back); `handled=true` is reserved for a stamp that actually landed. An unlandable stamp logs a loud once-per-window operator error (naming `kubectl apply -f helm/crds/workspace.yaml`) and falls through to phase dispatch in the SAME pass — the legacy workspace is effectively opencode with or without the stamp, so proceeding is semantically exact. Re-attempts ride a 10-minute window per workspace (crash-safe attempt stamping, no hot loop), converging within minutes of the operator applying the CRD.
- **API-tier companions**: `RefreshWorkspaceCompute`'s CRD write is conflict-retried (a lost resourceVersion race — the backfill among the writers — retries from a fresh read instead of 500ing the user's refresh; terminal-phase 409 shape preserved); `bindUnboundWorkspace` verifies the bind persisted — an accepted-but-pruned bind is now a named internal error `harness_bind_not_persisted` carrying the operator remediation, where pre-fix it answered 200 while the born-unbound workspace parked in Creating forever (no pod, no error, no event).
- Pinned born-red by `controller/internal/workspace/harness_binding_skew_test.go` (pruning-apiserver fixture: the repro recycle, drain-still-polite, bounded write cadence, post-CRD convergence, healthy-cluster contract, and the start path — a legacy Creating workspace completes provisioning, the widened symptom) + `TestBindWorkspaceHarness_NotPersistedFailsLoudly` + `TestRefreshWorkspaceCompute_ConflictRetries` + the Sidebar affordance invalidation pin; the #1687/#1848 resync/recheck suites and the full provider battery (192) green unchanged.

## [0.44.15] - 2026-11-16

### Added — board: event-driven due-marking — turn-end(no-advance) enters the quiet arms within one sweep (issue #2065, epic #2061; #2066 folded)

- **The gap (the measured incident, #2060)**: a board worker's turn ends without a board advance — the most common real halt (live: stop 19:51:13 → first nudge 21:38:59 = 1h47m detection latency; the worker answered in 20s). Detection waited out a lease the worker's own past-window activity had renewed; no consumer existed for #2064's turn-end event on claim holders.
- **The consumption path**: the usagestream fold's second observer (beside the liveness hub's stamp, composed via `chainFrameObservers` — hub first, byte-identical for every frame the consumer ignores) filters `EVENT_TYPE_BOARD_TURN_END`, applies a bounded per-session epoch watermark (duplicate/stale-ordinal drop; strictly-newer only — the at-least-once resume fold and pre-re-claim stragglers collapse at the door), and dispatches non-blocking (buffered queue, overflow drops counted on the `board_due_marks_dropped` expvar — never blocks the fold; a dropped event is the R5-safe direction, the sweep owns the row).
- **The ONE write (`pkg/board/due_mark.go`)**: `Service.ConsumeTurnEnd` — advance=no runs a single guarded UPDATE (`lease_expires_at=now()`, workspace-joined, both #1817 identity keys) with every R4 guard inline: `pending_input`/`paused` refusal, armed-nudge-slot refusal (the sweep's quiet arms own the live episode), already-due idempotence (also the cross-replica collapse — the reconciler's own single-row guarded-write arbitration, the freeze arm's pattern; `RowsAffected==0` = converged by them), and the row-side epoch guard (`stage_entered_at <= observed_at` — an event from before the claim's mint cannot due-mark the fresh epoch). The NEXT 30s sweep processes the row through the UNCHANGED quiet arms (nudge → ordinal → wedge) — entry acceleration only: the sweep backstop (R5) and every ladder arm, including #2043's heartbeat-lapse arm, are untouched. advance=yes is telemetry only (`board_turn_advances_total`).
- **One knob (audit ruling)**: no new stale threshold — the event path defers every decision to the ladder, whose `HeartbeatLapseThreshold` (#2043) is the shared stale clock; `due_mark.go` adds no config field.
- **Zero liveness authority (#2042, R3)**: the event stays opaque-class in the movement allowlist (story #2064's pin), and the consumption path never stamps the liveness hub's worker index — pinned end-to-end through the production composite observer.
- **Observability (R6)**: `board_due_marks_total{trigger=event|sweep_lapse}` — the event path's share of ladder entries is `rate(event)/rate(sweep_lapse)` per scrape; the sweep-side increment (at the victim scan) is the only reconciler change, behavior-invisible.
- **#2066 folded (records lane)**: `reports/specs/claim-lifecycle-design.md` — the #2060 port, states as VOCABULARY for alert surfaces per the audit ruling (never an implementable machine), verbatim-plus-corrections with the phase-graph drift note (#2053 citation error, landed-status corrections, open-questions 1–3 closed), the deploy-lag decision record (`llmsafespaces_deploy_lag_seconds` from the version seam's `BuildTime`, absent on unstamped builds, 14-day ≈ two-trains alert default; the release-train annotation rejected — answers "when the train left", not "how stale is this replica"), cross-linked both ways with `seamless-lease-design.md` (which keeps the ladder semantics).
- **Scoped honestly**: the pi leg's turn-end journal (story #2064's emission artifact) is NOT consumed by this path — wiring its tail into the attested stream is a second emission site under the anti-#2040 rule (story-1 follow-up); pi pods ride the sweep backstop verbatim until then (recorded in the design doc Part 7).
- **Review r1 (round-0 findings, fixed)**: the 2065-C seed's bare `pending_input=true` UPDATE now pairs `pending_origin='worker'` (the production writer's shape — the bare form violated the 000052 check and reddened CI); the consumer's overflow loud-once latch is `atomic.Bool` (CAS latch vs the drain's Store reset — the plain bool was a cross-goroutine data race on the live fold path) with the new `TestBoardTurnEndConsumer_OverflowWhileDraining` pin (overflow while draining, conservation-asserted, `-race`).
- **Rule-5 repairs in the wired package**: `TestIntegration_QuietLookup_InProgressAssignees` and `TestIntegrationQuietSource_ComposedTruthAndPurity` (#2047's PG pins — red on any live DB, skip-masked in CI) are repaired: valid 3-word phrase-id seeds + the origin-paired pending form; the explicit-empty contract queried on a genuinely empty third workspace (the seed's own scoping-probe row made workspace B non-empty); and a REAL production defect fixed — `AssigneeQuiet` omitted dead/absent rows from the answer map (`continue` before the map write), contradicting its own comment and #2047's membership contract ("nil, never 0, never a guess" requires the key PRESENT); now present-with-nils.
- Pinned by: `pkg/board/due_mark_2065_integration_test.go` (2065-A..G — the incident-shape delta pin, telemetry-only advance, guards, idempotence, foreign identity, row-epoch drop, degraded/sweep-lapse) and `api/internal/app/board_due_mark_test.go` (filter/identity/watermark/overflow/overflow-while-draining/panic-containment + the composite zero-liveness pin); full `pkg/board` integration suite and `api/internal/app` suite green with `-race` against a live Postgres 16 — fully, including the two repaired tests.

### Added — board: the turn-end event for claim-holders, both harnesses (issue #2064, epic #2061)

- Schema: `EVENT_TYPE_BOARD_TURN_END` (=11) + `BoardTurnEnd{advanced, epoch, turn_duration_ms}` + `Event.board_turn_end` (=14) — the board turn-end event, emitted at the harness's own settle fold for board claim-holder sessions only, carrying the advance flag (the narrow set: `record_progress` | stage move | verdict), a per-session epoch ordinal, and the turn duration. Zero liveness/renewal authority: the event stays opaque-class in the #2040 movement allowlist (pinned — a mutation naming it reddens).
- Emission-site rule (the anti-#2040 guard, born-red pinned on both legs): ONLY the harness-attested turn-end observation path emits — the opencode leg's `applyHarnessEventLocked` (Ingest/IngestForTest fold) and the pi leg's pump settle fold (`agent_settled`); synthetic settles (reconcile store evidence, lease rederive), corroboration polls, and the reseed flush NEVER emit.
- Opencode leg: `Config.BoardTurnEndProbe` seam (claim-holder via the spawner-minted worker registry + advance via the MCP choke-point stamp keyed on `lsp_injected_session` only — a model-declared `sessionId` copy never stamps); nil probe = degraded, sweep semantics verbatim.
- Pi leg: the supervise-pi pump journals the event to the shared-volume turn-end journal (`/workspace/.opencode-board-turnends`, env-overridable, compaction-bounded) — the emission artifact for the board consumer (story #2065 wires it).
- Origin plugin: `board_move_stage` + `board_record_verdict` join `INJECTED_SESSION_TOOLS` (the advance stamp's attribution key; lockstep-pinned both directions).
- Ops: `llmsafespaces_board_turn_ends_published_total` + `llmsafespaces_board_turn_end_probe_failures_total` (delta-bridged from the authority's cumulatives).
- Review r3 (PR-review findings, same unreleased feature): the advance tail (`/workspace/.opencode-board-advances`) is compaction-bounded (10000→keep 1000 — the pi journal's posture; append-handle re-opened after the rename swap) so the probe's cross-process consult stays a bounded read and the shared volume never grows an unbounded artifact — pinned by `TestBoardAdvanceLedger_TailBounded` + the auto-compaction pin; the pi-leg failure counter's doc names its real consumers (emission-site error logs + tests — supervise-pi serves no prometheus surface, the sidecar owns `:4098/metrics`).

### Added — send_message file-mediated bodies: messageFile, the #1837 payload-file pattern applied to the fragile long-string emission (issue #2030 subclass, tsk-windy-nutmeg-invokes)

- **The gap (the #2030 adjudication, PR #2032 r2)**: the unparseable-storm subclass is medium+ message bodies at 3rd+ call position — a long prose body emitted as an escaped-JSON string is the fragile shape (the model dies resuming structural emission after the long string; the live losses were clean leading ids with intact intent). The shortlisted mitigation, now shipped: the agent emits a SHORT file-path argument and the platform reads the body from the workspace file — the proven-safe shape (the board payload tools' bodyFile/planFile, thousands of calls, zero corruption).
- **`messageFile` on the agent send_message surface** (`cmd/workspace-agentd/send_message_file.go` + the `mcp_server.go` dispatch arm): a workspace file path whose contents become the delivered message. #1837/design-0070 conventions carried verbatim from the board precedent — `/exchange` as the canonical dir (relative paths anchor there, absolute pass through), the flat contract (no subdirectories: a nested file could be read but never auto-deleted), the loadImages read discipline (O_NONBLOCK open, regular-file gate, stat AND read caps, UTF-8 validation), the shared 256 KiB payload cap, and delete-after-success (the consumed file unlinks once the send is scheduled; a delete failure folds a `cleanup_warning` into the SUCCEEDED result — the board §2.4 semantics). `boardReadFileField` gained a not-found-hint parameter so the missing-file error teaches SEND semantics (consumed-after-success, session_read-before-retry) instead of the board CRUD hint.
- **Backward compatible**: `message` stays fully supported and first-class for short bodies; the round-trip pin proves the two spellings of the same body deliver byte-identical text (sentinel included) — the file is a transport for the body, not a second message semantic (one shared trim, one shared compose, the #1814 placeholder guard covers file-sourced bodies too, and a whitespace-only file hits the same emptiness gate).
- **Exactly-one-of, resolved loudly**: `message` and `messageFile` together refuse (a null-valued key included — a mention is a mention, the board stray-key posture); the refusal names the precedence and nothing delivers, the file unconsumed. Every failed send (unknown destination, placeholder rejection, validation) leaves the file on disk — the caller retries the same path without rewriting the body. A file-mediated success carries `message_source:"messageFile"` in the result.
- **The guidance IS the mitigation**: the tool description/schema now steer explicitly — long or structurally complex bodies (multi-paragraph prose, heavy quoting/escapes, code blocks) go via messageFile; `message` is documented first-class for short bodies. Schema ordering keeps `message` LAST on the wire (#1849 discipline; `messageFile` — a short PATH argument — sits with the discrete keys; the alphabetical-coincidence note is superseded: message < messageFile, so the explicit RawMessage order is load-bearing and the schema-order pin enforces it).
- **Harness-agnostic by construction (owner ruling 2026-11-15)**: the file mediation ends at the composed text; the same dispatch arm and the same send path deliver it for every harness — ZERO harness predicates in the send path (no selector reads, no per-harness branches). Pinned from both ends: the composed artifact crosses BOTH in-tree harness adapters byte-identically (the opencode leg end-to-end through the real dispatch; the pi leg through `pkg/agent/pi.Adapter.SendAsync`, whose recorded `prompt` command carries the text byte-for-byte), plus a source-scan pin that reddens the moment any harness-predicate token appears in the send-path files.
- Pinned by: `cmd/workspace-agentd/send_message_file_test.go` — the byte-identical round-trip (hostile body: quotes, backslashes, JSON-lookalike injection fragments, unicode, whitespace edges), the dispatch-level inline-unaffected pin, the both-params loud refusal (+null-mention), the edge set (missing-file hint, oversize cap, nested-path flat contract, non-UTF-8, whitespace-only, placeholder-class, file-survives-failed-send, cleanup_warning on the undeletable file, wrong-typed messageFile), and the three-leg harness-parity pin; the updated schema-order pin in `mcp_tools_test.go`. Full `cmd/workspace-agentd` suite green (`-race` clean on the new pins); the two `TestSupervisePiSubprocess_*` signal-ladder failures are pre-existing on pristine main in this sandbox (fake-child process-group semantics), untouched by this change.

### Added — board: wrap-up watermark + delta computation + the charter's aggregate-diff window (epic wrap-up review, design §§4-5/D4-D5)

- **The settle primitive** (`pkg/board/wrapup.go`, unexported by design): `advanceWatermarkTx` — `last_wrapped_at` takes the closing wrap-up row's MINT time (`created_at`, captured at mint — NOT close time), `wrapup_count+1`, `wrapup_task_id=NULL`, guarded `WHERE wrapup_task_id=$row` so a replayed or raced close is a clean no-op (0 rows). Runs inside the caller's transaction (one-transaction-atomic with the verdict's commit — both-or-neither). No production caller yet by design: `RecordWrapUpVerdict` (the wrapup-gap-recursion story) is its only one; the direct PG pins land now so the sibling lands against a pinned seam.
- **The §5 delta list** (`wrapUpWindowStories`): done `kind='story'` rows whose LATEST `→done` transition (LATERAL over append-only `board_transitions`, `id DESC` tiebreak — re-done rows count at their latest done) falls after `coalesce(last_wrapped_at, '-infinity')` — first run covers ALL done stories ever (owner ruling), including a legacy row whose done evidence predates the epic's own created_at. Evidence per story: the done transition's `evidence_url`, falling back to the latest `review_verdict`'s `evidenceUrl` (now persisted on the verdict record/event payload, additive), "(none recorded)" otherwise. The RENDERED window stays `[coalesce(last_wrapped_at, epic.created_at), wrapup_row.created_at]` (D5) — a strictly weaker bound than the coverage predicate: no skip, no double-cover; stories completing mid-review fall in the NEXT delta (advance-to-mint-time).
- **The renderer contract** (`RenderWrapUpCharter`): pinned BYTE-EXACT against §5's block (golden test), deterministic and pure over `(epic, window, stories, cap state)` — the mint's one call-site swaps to it; the unused `Project` input drops. One byte fix vs the engine's minimal render: no blank line between the story list and the `Aggregate diff:` instruction. The engine never runs git (D5) — pinned by source scan: no `os/exec`/`exec.Command` anywhere in pkg/board; the charter's `git log --no-merges --since --until origin/main` line is instruction STRING the reviewer executes in the project's target workspace.
### Added — harness: bind-once harness binding — workspaces do NOT switch harnesses (owner ruling 2026-11-16; epic "User-facing harness switching" re-scope, story tsk-visioned-hurdle-leaves)

- **The ruling**: one harness per workspace, bound once, immutable forever. Rationale: users must never hunt for history or track which conversation happened on which harness — the workspace's identity includes its harness, and its pod topology never changes class. The 2026-11-15 prelim's switch-with-recreate recommendation was REJECTED before implementation; there is deliberately NO switch or recreate path at any tier (pinned by `TestHarnessNoSwitchOrRecreateEndpointExists`). Decision record: the addenda to `reports/specs/harness-switch-{options-writeup,high-level-design,low-level-design}.md`.
- **Workspace model**: `spec.harness` is a nullable, bind-once CRD field (schema default `opencode` REMOVED; enum unchanged). API/SDK/MCP workspace creation takes an optional `harness` param — provided ⇒ bound at create (validated against the instance's enabled set); omitted ⇒ UNBOUND, stamped with the `llmsafespaces.dev/harness-unbound` discriminator marker (the frontend-picker path). **BREAKING default change**: omitted no longer means opencode implicitly; pre-existing workspaces are covered by the backfill below.
- **Bind-once semantics (both tiers)**: `null → value` allowed exactly once (create param, explicit bind while null, or first-session creation). `value → anything else` — another harness OR the empty unbind attempt — is a loud `409 harness_immutable` ("harness is immutable once bound for this workspace", `apierrors.NewHarnessImmutableError`) at the API tier and an admission denial at the CRD tier (webhook 7a rewritten as bind-once: `""→opencode` admitted for anyone as the backfill stamp, `""→pi` admitted ONLY on the born-unbound marker — a marker-less empty is a legacy object that has only ever run opencode). `PUT /workspaces/{id}/harness` (BindWorkspaceHarness) is the explicit bind: idempotent 200 `alreadyBound` on same-value (no write), 409 on any other value, 422 on unknown/disabled harness.
- **Enabled set (v1 platform config)**: new `harness.enabled` instance setting (TypeStrings, default `["opencode"]`; schema v16, canary twins in lockstep). opencode is union-enforced at the consumer (the platform default cannot be withdrawn); pi is opt-in. Surfaced on GetWorkspace/List as `harnessOptions`. Bound workspaces ignore later enablement changes (immutability protects them — pinned).
- **First-session binding**: `POST /workspaces/{id}/sessions/new` takes an optional `{harness}` body — the picker's submit. `EnsureSession` resolves the harness FIRST (`resolveSessionHarness`): binds atomically before any pod wait or session creation (a session never exists on an unbound workspace; a later failure keeps the chosen binding — the choice persists for the retry), 409 on mismatch against a bound workspace, opencode for omitted-on-unbound (the non-interactive default — board workers and spawned sessions never present a choice). The opencode arm keeps its raw pod path byte-identical; a pi-bound workspace creates sessions through the platform Agent Adapter (the harness router; wired via `SetAgentAdapter`), and the session index registers the BOUND harness (the hardcoded "opencode" is gone).
- **Controller**: an unbound workspace deliberately builds NO pod — the `HarnessBindingPending` condition, phase parked in Creating, no hot requeue (the bind's spec write is the wakeup); the PVC is still created and retained (nothing is ever stranded by a bind). LEGACY BACKFILL: marker-less empty-harness objects (pre-ruling, the old schema default) are stamped to explicit `opencode` on first reconcile observe (`reconcileHarnessBinding`, fresh-read + conflict-retry, before phase dispatch, every phase) — the "every workspace is explicitly bound" invariant holds retroactively with zero behavior change, and the sweep is marker-aware so born-unbound workspaces are never stamped across controller restarts.
- **OpenAPI + SDKs**: `harness`/`harnessOptions` on Workspace + WorkspaceListItem, `harness` on CreateWorkspaceRequest (default-change documented), the `bindWorkspaceHarness` PUT + `BindHarnessResult`, the optional sessions/new body + 409, `harness` echo on EnsureSessionResponse — mirrored in the Go (`WorkspacesService.BindHarness`/`SessionsService.EnsureWithHarness`), TypeScript (`bindHarness`/`ensureWithHarness`), Python (`bind_harness`/`ensure(harness=…)`) and Java (`bindHarness`/`ensureWithHarness`) SDKs.
- Pinned by: `controller/internal/webhooks/workspace_webhook_test.go` (the 11-case bind-once matrix incl. unbind denials and the marker discriminator), `controller/internal/workspace/harness_binding_test.go` (backfill stamp, never-overwrite, park-without-pod ×2 idempotent, gate release, discriminator, condition clear), `api/internal/services/workspace/harness_binding_test.go` (enabled-set union/degrade, effective-binding resolution, the bind matrix incl. legacy + enablement-change immunity, first-session binding incl. the pi-adapter path + bound-harness registration), `api/internal/server/harness_no_switch_pin_test.go` (the absence pin: router + openapi).


### Fixed — board: the heartbeat-orbit budget — no-advance renewal bound + response-arm guard pin (issue #2044)

- **The orbit** (third #2040 channel, live-verified on `tsk-polished-keystone-waits` 2026-11-15): a worker that answers every lease sentinel with `board_heartbeat` 19s/4s after it lands satisfies the nudge contract's letter (FIRST respond) with none of its substance — #2043's lapse arm bounds evidence-based renewal, but the heartbeat RESPONSE renews above it at every rung and refreshes the progress clock with the worker's own DECLARED stamp, so a presence-only worker that never advances past its claim mint renews forever (attempts 1, failure_count 0, zero work for hours).
- **R1 — the budget**: `NoAdvanceHeartbeatCap` (board engine config, default 3; deploy knob `board.noAdvanceHeartbeatCap` / `LLMSAFESPACES_BOARD_NOADVANCEHEARTBEATCAP`, helm-wired) bounds CONSECUTIVE motionless heartbeat responses per claim epoch. Forward motion is server-side in one clock domain — `last_progress_at > stage_entered_at` (the mint writes both equal; responses are the progress clock's only other writer). New column `tasks.no_advance_renews` (migration `000057` — 000055's cohort; renumbered mid-flight from 000056 after the wrapup lane's 000056_board_wrapup_config_key landed on main first: the number race repolint exists for, resolved by renumber) counts the cycles: +1 at every motionless response renewal (the handler's response arm AND the ladder's heartbeat belt), 0 on motion, on every non-heartbeat renewal (activity implies advance), and at every claim-path mint; the wedge verdict and the suspension freeze zero it. The K+1th motionless response DECLINES — arrival recorded, cycle counted, sentinel kept armed, lease not extended, the result's reason naming the budget — and the next lapse demotes EVERY renewal arm for that lapse (`hbAfterNudge` skips; `MovedSinceLastSweep`/`Busy`/`EventsAfterNudge` read false): after #2042 the heartbeat's own PART frames are worker-activity frames that set movement and ordinal evidence alike — presence, not reaction — so the row proceeds to the existing wedge verdict (`StageFailed` via the unchanged reconciler path). Belt: a row whose progress clock HAS crossed the mint never demotes (guards drifted states; a mover is never wedged by the budget).
- **R2 — resets**: motion, any non-heartbeat renewal, every claim mint (claim, bounce, pending-exit reclaim, persona mint/re-arm), the wedge verdict, and the suspension freeze (epoch break). Reviewer persona rows are structurally exempt — no sentinel ever arms on `in_review`.
- **R3 — observability**: always-on counter `board_heartbeat_noadvance_cycles_total` (every motionless response, renewing or declined); the decline's reason prose, the wedge evidence prose ("N heartbeats without advancement"), and the `board_events` wedge payload (`no_advance_renews` + `no_advance_cap`) carry the budget facts.
- **R4 — healthy workers unaffected**: fresh declarations (a declared watermark past the mint) reset and renew every cycle — pinned across cap+3 cycles; below-cap movement renewals reset continuously; the at-cap mover's recovery is the respond-first contract (its next fresh-declared response is motion — reset + renewal in the same guarded write). Persona suite green unchanged.
- **R5 — the response-arm guard, verdict**: the incident's 4.4s-late heartbeat took the advisory path. Pinned deterministically (committed sentinel, `nudged_at` backdated the observed 4s gap, live token): the guarded RESPONSE arm wins — slot cleared, lease extended, budget reset. Born-green by code trace: the response and advisory predicates differ ONLY in `nudge_id IS NOT NULL` (no token-identity mismatch exists), and the guarded UPDATE evaluates on the live locked row (the send-window pin proves the during-sweep race lands RESPONSE). The reachable advisory outcome for an ANSWERED sentinel is the early-side race (bus redelivery of an old sentinel / delivery preceding the row write) — the predicate doing its job; the next response converges (pinned). Documented in the design doc's #2044 amendment rather than "fixed" — there is no misfiring leg.
- Pinned by: `pkg/board/heartbeat_orbit_2044_integration_test.go` (born-red on the behavior pins: counter 0 / K+1th response renewed / no wedge; the presence-frames demotion per arm; the ladder belt count/skip) with the healthy-worker, persona, and R5 guards; `TestDefaultEngineConfigR6` + board env-override pins extended. Full `pkg/board` suite green incl. `-race` (lease pins, `heartbeat_1847_test.go`, #2043 lapse pins, persona suites unchanged semantics).
### Added — board/alerts: silent-hang detection — worker_silent alert arm + assignee_quiet task surface (issue #2047, parent #2040)

- **The gap** (2026-11-15 incident): `session_hung` fires on long **busy** age; the incident's workers were SILENT — their event tables were static, so busy age never accumulated and zero alerts fired while 3 of 4 board slots were held 4+ hours. Busy-age is structurally blind to silent hangs.
- **R1 — the alert arm**: per claimed `in_progress` board task, TWO stale legs must both pass `SilentWorkerThreshold` (default 30m): the assignee's last **worker-activity** stamp (post-#2040 allowlist: MESSAGE_*/PART_* only — a quiet stamp is a TRUE quiet) AND the task's `last_progress_at` (post-#2043 two-clock semantics). Both stale → one SESSION-SCOPED `worker_silent` alert (`workspace.alert` SSE + persisted), same cooldown/resolution discipline as `session_hung` (one per cooldown window, auto-resolve on resumed activity, notify-only). Unknown stamps (hub restart, unindexed) NEVER alert; derived-busy truth vetoes the verdict (mid-tool-call silence is ALIVE — 2026-10-29 ruling).
- **R2 — task facts on the alert**: task short id, project, lease state ride both the SSE event and the persisted row's new `payload` JSONB (migration `000058` — twice renumbered mid-flight: main took 000056 (the wrapup config, #2071's class) then 000057 (the #2044 no-advance budget) while this branch flew) — the on-call sees WHICH slot is held, not just which session. Session-scoped resolution (`ResolveSessionAlertsForSession` + its partial index) resolves only the named session's row — a recovered worker never clears a sibling's.
- **R3 — the board surface (net-new)**: GetTask/List/Search wire gains `assigneeQuietSeconds` + `assigneeBusySeconds` (camelCase per owner decision 2026-11-15 — the heartbeat-response precedent), nil = unknown (never 0), fed from a new pure `board.AssigneeQuietSource` seam (the `WithBusySource` house pattern). The busy-seconds figure is honestly defined: the quiet clock's value while derived-busy holds (how long the mid-turn worker has been frame-silent) — no fabricated busy-episode state. Surface-only v1: paging/notification explicitly out of scope.
- **R4 — no new polling loops**: the evaluator rides the state reconciler's existing alert pass (the same tick as `escalateHungs`, panic-isolated); the board join is a narrow `QuietBoardLookup` seam (the `SetFrameObserver` one-function wiring style) — the proxy never holds the board service. The hub's ordinal frame index gains a wall-clock companion (`framesWorkerAt`, stamped in the same stroke, pruned in lockstep) — `QuietFor` and the batched `AssigneeQuiet` ride it with BusyAssignees' purity guards.
- **Review r2 hardening**: the resolution authority now covers the subjects' deaths — the leave-Active watch hook resolves the workspace's live silent entries (the d6 hook gated on the busy arm's map), and an AUTHORITATIVE facts snapshot (explicit empty set included, distinct from degraded nil) resolves alerts whose session no longer holds an in_progress task (reclaim/bounce departure). The pre-existing d6 workspace-wide resolve is scoped away from `worker_silent` rows (a recovered busy session never flips a still-silent sibling's row — that authority is session-scoped). The lookup budget is per-workspace (created inside the loop, the escalateHungs pattern — no map-random starvation), and the production board-join seam carries PG pins (filters, lease-state derivation, the nil-vs-empty contract).
- **R5 — fatigue guards, evaluated not documented**: threshold floored at 30m, cooldown floored at session_hung's (`busyAlertCooldown`) — the clamps run at read time. Cooldowns are per-(workspace, session): 3 silent workers produce 3 distinct session-scoped alerts, never one workspace-wide storm.
- Pinned by: `api/internal/handlers/proxy_worker_silent_test.go` (born-red: the incident's exact shape pre-fix had no alert; resolution/cooldown mirror the d6 tests; 3-workers→3-alerts; floor clamps), `pkg/board/quiet_test.go` (the camelCase wire-shape contract + TTL/eligibility), `api/internal/app/board_quiet_source_test.go` (unknown=false, opaque-never-refreshes, prune lockstep, purity), `sessionalerts` service tests (facts drain, session resolve never workspace-resolves), DB + migration populated tests (`000058` round-trip/isolation/up-down). Full `handlers` suite `-race` green (subsumes proxy_d6/proxy_1685); `pkg/board`, `app`, `sessionalerts` `-race` green; golangci-lint v2.13.1 (the CI pin) clean.

### Fixed — board: lease renewal split from worker progress (two clocks) + the heartbeat-lapse arm (issue #2043)

- **The lie** (2026-11-15 incident, parent #2040): the seamless-lease ladder wrote `now()` into `tasks.last_progress_at` on every evidence-based renewal — renewal was indistinguishable from worker progress, and since the ladder only sees lease-due rows, each renewal deferred wedge/reclaim detection by a full lease window, indefinitely (renewal stamps 00:27/00:32/01:12 read as a working thread for hours).
- **R1 — the two-clock split**: new column `tasks.last_renewed_at` (migration `000055`, next-free confirmed: 000052-000054 taken). The ladder renewal write stamps `last_renewed_at=now()` and never touches `last_progress_at`; the progress clock's writers are now exactly the claim mints and the heartbeat responses (worker-declared, #1847-clamped). Backfilled from `last_progress_at` (conservative mid-deploy: in-flight rows keep today's semantics; the arm first fires only after the threshold genuinely elapses without worker progress). Two-clock definition + writer enumeration: `reports/specs/seamless-lease-design.md` §#2043 amendment.
- **R2 — the heartbeat-lapse arm**: `HeartbeatLapseThreshold` on the board engine config (default 90m = 2 lease windows; deploy knob `board.heartbeatLapseSeconds` / `LLMSAFESPACES_BOARD_HEARTBEATLAPSESECONDS`, helm-wired). A lease-due row whose progress clock is stale past the threshold (nil = lapsed-by-default) loses observation renewal authority — `MovedSinceLastSweep`/`Busy`/`EventsAfterNudge` read as false and the row proceeds through the ordinary quiet arms (nudge → heartbeat-or-wedge). The lapse is computed server-side in the victims query (one Postgres `now()` clock domain). The heartbeat response still wins (checked before the override; its progress write also resets the stateless arm), dead-evidence reclaim and the no-evidence floor are preserved verbatim, the suspension freeze still outranks the arm, and the arm itself touches no accounting (attempts/failure_count/busy_renews) — escalation stays with the wedge verdict and #2044's orbit budget (the declared-without-advance boundary is stated in the design doc).
- **R3 — observability**: always-on counter `board_ladder_heartbeat_lapse_total` (renewal evidence suppressed by a stale progress clock — the incident's counterfactual in one scrape) plus `NudgePayload.Reason` (`heartbeat_lapse`) attributing the sentinel itself. Deliberately NOT a label on `board_lease_renewals_total` (a suppression is not a renewal decision; that counter's forensic honesty is the #2042 lane's product) — the issue's "or the nudge payload carries it" alternative arm, argued in the design doc.
- Pinned by: `pkg/board/heartbeat_lapse_2043_integration_test.go` (born-red: the renewal-split pin went red pre-fix on the advancing watermark; the lapse pins went red on all three evidence shapes; nil-progress pin went red on the renewal's stamp write — the incident's exact lie; plus the reset, no-accounting, and ordinary-nudge guards) and `api/migrations/migration_000055_populated_test.go` (populated-DB up/down, verbatim backfill, NULL preservation, idempotent re-apply guard). Full `pkg/board` suite green incl. `-race`.
### Added — agentd: strict board-tool argument checking, rollout-gated — identity stamps hidden, extra fields rejected loudly (issue #2030, candidate M2 / story tsk-visioned-estate-stencils)

- **The mode** (`AGENTD_STRICT_BOARD_ARGS=1`, default OFF = byte-identical behavior — the `AGENTD_EVENTBUS_ADDR` additive-rollout posture): board-facing tools (`board_*`) reject unknown ARGUMENT fields loudly instead of silently accepting them, and emitted identity keys get a precise teaching error instead of a generic unknown-field one. Both errors teach the observed self-correction path: *re-emit the call without the extra field* (live-verified 2026-11-15 — agents already route around these failures).
- **The identity split** (what keeps valid calls landing): `lsp_injected_session` arriving on a tool in the origin plugin's `INJECTED_SESSION_TOOLS` set is the PLATFORM's own stamp (the plugin overwrites model copies unconditionally) — silently admitted, exactly as before; on every other tool (the worker tools, and the legacy `*_task` alias names the plugin never stamps — the live instance's 272-event model-emission class) it is a model emission → the teaching error (`"…identity stamps are platform-injected, never emit them; re-emit the call without this field…"`). `sessionId`/`session_id` are ordinary params where the tool's schema declares them (board_heartbeat's RC-B self-identification) and teaching errors where it does not.
- **The schema side**: with the flag on, every board tool's served `InputSchema` gains `additionalProperties:false` — the catalog teaches the closed vocabulary; `strictBoardArgsCheck` enforces it at dispatch (after alias normalization, before `callMCPTool`). Ordered raw-JSON schemas are byte-spliced so the deliberate key order (#1849 long-string-last) survives untouched. Flag unset: the catalog is byte-identical.
- **Admitted vocabulary** is DERIVED from the catalog (single source of truth): the tool's schema properties ∪ the design-0070 file-spec inline/file keys ∪ the storyId↔taskId rename pairs ∪ the nested wrapper keys (project/epic/task/plan) ∪ `requestId` on non-file tools (the platform DTO accepts it on every manager route). The stamp-set mirror is pinned against the plugin file by `TestStrictBoardArgs_PluginSetParity` — no silent drift.
- **Evidence gate honored** (this story is deliberately gated on #2030a's replay hygiene): #2030a is approved but PR #2059 is unmerged and undeployed — the true post-hygiene residual emission rate is unmeasurable today. Measured pre-hygiene (this workspace's opencode DB, 2026-11-16): the extra-field class at DB level is dominated by the plugin's own persisted stamps (100% carriage on stamp-set tools — not model emissions); the TRUE model-emission classes are the legacy-alias extra-field emissions (272 events all-time, ~50 sessions) and the semantic-param value-bleed (13 events, 11 in the gauntlet session — the harmful class, e.g. `board_import_plan` projectId). Default OFF until the post-deploy re-measurement decides the flip; the data and the recommendation are filed through the story's pending_input.
- Pinned by `cmd/workspace-agentd/strict_board_args_test.go`: default-off no-op (validator + catalog identity + no `additionalProperties` served), unknown-field loud rejection with vocabulary and recovery text, identity teaching errors on all three surfaces (worker tool / non-param tool / legacy alias name — the alias notice still rides the error envelope), platform stamp + declared params + legacy `taskId` spellings stay admitted, the no-valid-call-rejected catalog sweep (every board tool, schema-derived args + stamp), the raw-splice byte-order pin, and the plugin-set parity pin. The full agentd suite is green under `AGENTD_STRICT_BOARD_ARGS=1` (the two `TestSupervisePiSubprocess` failures reproduce identically on pristine origin/main — pre-existing, unrelated).

### Fixed — board: empty `board_events` no longer aborts the reconciler sweep at watermark capture (issue #2063)

- **The bug** (latent, found during the #2042 full-suite runs; parent #2040): `Reconciler.maxEventAt` scanned `SELECT max(created_at) FROM board_events` into a non-pointer `time.Time` — on an EMPTY event table `max()` returns NULL and pgx fails the scan (`cannot scan NULL into *time.Time`), aborting the ENTIRE sweep at its watermark-capture point before any phase ran (no RC1 reclaims, no pending coupling, no drift, no RC4 net, no watermark advance). The §4.4 sweep backstop was dead on any board whose event history had zero rows — exactly a fresh install's first sweep. Observed live once (#2042 run 3: `col: max` scan errors surfacing as sweep failures on unrelated pins); state-dependent, so nearly every fixture (which seeds events before sweeping) hid it.
- **The fix**: the capture coalesces to the origin watermark — `SELECT COALESCE(max(created_at), to_timestamp(0))` — the SAME seed `readWatermark` mints for a fresh scope, so an empty event history now means "watermark at zero" on both watermark paths by construction, and the first real event later advances the cursor normally. Matches the repo's established empty-max pattern (`COALESCE(MAX(id), 0)` in metering).
- **Sibling sweep (R3)**: every bare `max(/min(/sum(` aggregate scanned into a non-pointer type in `pkg/board` and `api/internal` adjudicated — no other NULL-unsafe scan exists (the remainder are coalesced, GROUP BY-guarded, or ordering keys never scanned into Go); table in the worklog and PR.
- Pinned by: `pkg/board/watermark_empty_2063_integration_test.go` — born-red empty-events pin (sweep completes, watermark held at the origin seed via SQL-side instant equality, second still-empty sweep idempotent) and the populated-events pin (watermark advances to the pre-captured `max(created_at)` exactly — behavior unchanged when rows exist). Full `pkg/board` suite green `-race`; gofmt/vet/lint clean.

### Added — board: wrapUpReviewer config slot + seeded wrap-up reviewer role (epic wrap-up review, design §6/D8)

- **The slot**: one new board-config key, `wrapUpReviewer`, on BOTH tiers (user defaults + project overrides; deliberately NO per-epic tier — owner ruling 2026-11-15, the epic's own wrapUpReview flag stays the only per-epic control). Values are role references through the PersonaConfig codec (bare id/slug string canonical, `{roleId}` object decodes, name/instructions shapes reject loud), validated against the RoleDirectory at SET time — an unresolved ref refuses the whole write on either tier (migration `000056_board_wrapup_config_key` grows both key CHECK constraints, the 000049 pattern; next-free after #2067 took 000055). The effective merged row always renders the slot; `board_get_config` annotates it `code_default | user_default | project_override` like its siblings. No set-ness flag: a bare-string key with a non-empty default has no opt-out semantics — empty means "default", un-setting is key absence (the REPLACE discipline).
- **The seeded role**: a `wrapup-reviewer` platform-scope agent role seeded idempotently at startup beside the built-in reviewer (slug check; org namesake never suppresses), carrying the JUDGMENT-half charter as its system prompt (the holistic aggregate-diff read: coherence across stories, integration seams, dead/orphaned code, built-but-never-wired; evidence and wiring as lenses inside the read; reviewer owns judgment, gaps as real deduplicated stories, never merge/push). ENGINE OWNS PROCEDURE (D8/D9): the verdict verb, gap discipline, and cap live engine-side — the seeded prompt deliberately carries none of them, so a custom role cannot opt out of procedure by editing prose.
- **The resolution seam**: `Service.wrapUpReviewerForProject` — effective config → explicit ref → seeded default → canonicalized through the directory (slug → role id); an unresolvable reference DEGRADES to nil with a warn line (never a role-less spawn; the re-arm heals). The wrap-up engine story's mint/spawn consume it.
- Agentd `board_set_config`/`board_get_config` descriptions + the set_config validate-file schema admit the key (DTO-parity pinned); `board_validate_file` trim-checks the role-ref shapes identically to the platform decoder.

### Fixed — replay hygiene: served transcripts strip identity stamps from tool-call args (issue #2030 comment 'Live instance 2026-11-15' — the injection-metadata bleed subclass; tsk-windy-windmill-hovers)

- **The mechanism (adjudicated on #2030)**: the platform's MCP boundary stamps every platform tool call with the calling session's identity (`lsp_injected_session`; the first-party origin plugin inside opencode, read back at the boundary for attribution). Stamped args PERSIST into session history and every later turn REPLAYS the stamp into model context — the model pattern-continues it: a benign extra field most times, value-replacement into a semantic param under the bleed condition (live-verified on `board_import_plan`'s `projectId`).
- **The fix (M1, harness-agnostic per owner ruling 2026-11-15)**: the SERVED view of a transcript carries ZERO identity keys (`lsp_injected_session` + legacy `sessionId`/`session_id`) in tool-call input args; the STORED record keeps them byte-intact for attribution — the #1374/#1307 read-time-repair discipline (repair the model's VIEW, keep the record), and the replay-side mirror of the accept-side strip (`boardWireBody`). A transcript-hygiene contract (`pkg/agent/transcripthygiene.go`) goes through the S5 registry-built Adapter seam: **every harness adapter implements `TranscriptHygiene`** (`StripIdentityStamps` over its own wire shape), and `NewAdapterForType` enforces the contract at construction — a non-compliant third harness fails LOUDLY there (startup-fatal for a default harness, per-call for a lazily constructed one), never a silent per-harness gap.
- **opencode**: two serve tiers — tool-part translation (`AcpToolCallFromNative`, `translateV2Tool`: every history read/page/SSE ToolPart strips the stamp from its args JSON, byte-stable passthrough when clean) and the raw V1 message-list serve (`StripIdentityStamps`, wired into `mcpSessionRead` beside the #1307 image strip and the #1756 phrase rewrite, same never-break-the-payload rule; both the flat 1.18.x `state.input` and legacy nested `tool.input` shapes).
- **pi**: the driver-owned composition path — `translateAssistantMessage` (the platform view built from `/workspace/pi-sessions` entries) strips the stamp from served tool arguments; the adapter's `StripIdentityStamps` covers the raw get_entries shape. The persisted session files keep stamps for attribution.
- **Existing sessions heal forward**: stamps vanish from the served view on the next serve — no migration, no storage rewrite, both harnesses. Accept-side stamping is untouched (the boundary still reads `lsp_injected_session` for attribution; identity-resolution and session-archive suites unregressed).
- Pinned born-RED (mutation-verified all four arms): the opencode raw-serve pin (`TestMCPSessionRead_StripsIdentityStamps` — semantic params like `projectId` survive, the stored fixture keeps the stamps), the opencode translation pins (`TestAcpToolCallFromNative_StripsStamps`, `TestTranslateV2Tool_StripsStamps`), the pi driver pins (`TestAdapter_StripIdentityStamps_BornRed`, `TestTranslateAssistantMessage_StripsStamps` — entry bytes keep stamps), the composition-with-#1307 pin, and the loud-failure pin at the registry seam (`TestNewAdapterForType_NonHygienicFactoryProductFailsLoud`). Clean payloads are byte-stable everywhere; malformed payloads pass through unchanged.
- **Operator notes**: no schema/wire changes; the strip is serve-side only — attribution audits and the session archive keep reading stamped stored records.

### Changed — board: directive delivery discipline — halt/resume sentinel, delivery audit events, turn-boundary pins (issue #2046)

- **The gap** (2026-11-15 incident, parent #2040): board HALT/RESUME directives rode into worker transcripts as plain unattributable text — no machine marker, no audit event for the cascade (delivery outcomes dropped with `_ =`), and during the incident the persisted message rows showed ZERO parts. A second unexplained injection pair (23:46:18/23:46:23 into `ses_e2459678…`) matched no board event and no agentd log line.
- **R1 — the sentinel**: directive messages now carry the `lsp:agent-message-v1` sentinel with a typed payload (`{"mode":"board-directive","directive":"halt|resume|deposed","taskId":"tsk-…","auditId":"…"}`) followed by the existing prose, composed by ONE shared sentinel-line composer (`agentMessageSentinelLine`) that `leaseNudgeText` also rides — single-owned message format, grammar-ignorant workers still see plain text.
- **R2 — the audit trail**: the `WorkerMessenger` seam takes a structured `board.Directive{Kind, TaskShortID, AuditID}`; every cascade (task pause/resume, epic pause/activate, project pause/resume, and the S5 depose) writes a `board_events` row (action `directive`, id sentinel-keyed `directive:<task>:<auditID>`, idempotent like the nudge event) carrying task, session, kind, and delivery outcome (`dispatched`/`failed` + error). The directive messenger now returns a BOUNDED delivery verdict (3s fast-fail window — a dead session's 4xx returns synchronously into the event; a healthy/busy target returns `dispatched`), cascades fan out at bounded concurrency (8), failures WARN with task + session, and pause/resume NEVER fails on an unreachable worker (flags stay authoritative). The audit write itself is detached from the caller's request context (a client disconnect after the pause commit cannot drop the row for a genuinely dispatched directive — pinned by `TestKill_2046_AuditSurvivesCanceledCtx`, review round 1).
- **R3 — the empty-parts pin**: born-red pin at the adapter boundary — a directive driven through the production messenger (`newBoardMessenger` → `boardResolvingSender.Send` → V1 POST) carries ≥1 non-empty sentinel-bearing text part (`TestBoardWorkerComms_Messenger_DirectiveSentinelAtAdapterBoundary`); the real-binary loopback pin (`TestLoopbackL2_DirectiveDeliversAtBoundaryWithParts`) proves a sentinel-carrying directive posted to a BUSY session delivers at the turn boundary AND persists with its parts intact — narrowing the incident's zero-parts rows to the harness's wedged-admission window (owned by opencode invariant issue #2048, which explicitly coordinates). The unattributed 23:46 pair: attributed-by-absence (no directive event, no sentinel possible from this path pre-fix) — filed as a follow-up with the evidence enumeration.
- **R4 — turn-boundary semantics**: pinned, not added — the V1 `/message` route queues server-side on a busy target (opencode 1.18.15 `SessionRunState.ensureRunning` queues the run effect after the user message persists; the existing `TestLoopbackL2_BusyMessageDeliversAtBoundary` + the new directive-shaped loopback pin prove it live), and the seam pin (`TestBoardWorkerComms_Messenger_BusyTargetQueuesAtTurnBoundary`) proves the pause request returns at the fast-fail window while the delivery lands at the turn boundary.
- **R5 — the worker contract**: every claim's charter now documents the directive contract (halt = finish the thought then stop, claim/lease stay yours, forward writes 409 until resume; resume = continue, 409 claim_token means re-read; never an abort, never a restart), and the operator/worker runbook lands at `docs/runbooks/board-worker-directives.md` (wire shape, per-directive obligations, injection attribution via the audit event).
- Pinned by: `pkg/board/directive_delivery_test.go` (per-cascade audit events, failure WARN+payload, pause-never-fails, idempotent sentinel-keyed ids, deposed seam), `api/internal/app/board_directive_comms_test.go` (sentinel grammar + prose, shared-composer shape, adapter-boundary non-empty+sentinel, busy-target queue-at-boundary, dead-session 4xx outcome), the extended `#1747` kill tests (structured directives + sentinel-bearing text assertions), the charter contract pin, and the real-binary loopback directive e2e. `-race` clean.

### Added — agentd: prompt-path admission canary — wedged-session detection escalates to the session-aware supervised restart (issue #2045)

- **The gap**: opencode answers plain HTTP quickly (fast 401s, green `/global/health`) while ONE session's per-session prompt pipeline is dead — every `POST /session/:id/message` hangs to the client timeout for hours. The supervisor's health model (TCP dial + `/global/health`) structurally cannot see it; the Nov 13-15 incident needed a manual restart after ~15 minutes of repeated send/resume timeouts with nothing escalating.
- **The canary** (`cmd/workspace-agentd/admission_watch.go`): agentd now counts message-ADMISSION failures — a POST that dies awaiting response headers (client timeout / context deadline) counts; a fast provider 4xx refusal (auth/quota) returns and never counts; a slow response BODY is a successful admission (headers landed) and never counts. `ResumeTurn` (`cmd/workspace-agentd/client.go`) classifies its timeouts as `errAdmissionTimeout{sessionID}`; the adapter send path (`mcp_tools.go` send_message background delivery) feeds the same classification.
- **The escalation (R2)**: 3 failures on the SAME session inside a 10-minute window declare a wedge suspect and request a restart through the EXISTING session-aware decision path (`makeSessionAwareRestartDecision` — the same busy deferral, progress-keyed stall force path, interrupt-first grace, marker, and restart-log plumbing the credential/relay/config restart classes use; verified the deferral is generic over prompt-path restarts, not config-reload-only). Storm guard: at most 1 fired restart per 30 minutes per workspace, anchored on the last FIRE so a persistent wedge keeps retrying instead of starving; suppressed requests still count/alert.
- **Observability (R3)**: new counters `agentd_message_admission_failures_total{workspace_id}` and `agentd_session_wedge_suspects_total{workspace_id}` on the agentd /metrics surface (PodMonitor-scraped); the new `prompt_path_wedge` reason (marker + `workspace_restarts_total` + the control socket's closed enum — the sidecar's wedge restart crosses it with the correct attribution, never `credential_reload`) and the restart log's reason string carries the offending session id(s).
- **turn_resume no longer gives up silently (R4)**: a repeated resume-prompt failure (same session, ≥2 admission-timeout failures within the resume cooldown window) logs at ERROR with `wedge_suspect=true` and increments the suspects counter; the first failure stays a WARN, and non-timeout failures never declare a suspect.
- **Docs**: README-LLM Architecture Overview gains the prompt-path wedge runbook paragraph (symptom / detection / recovery / the survives-restart operator note).
- Pinned by: `cmd/workspace-agentd/admission_watch_test.go` — the born-red e2e pin (fake opencode slow-headers harness through the REAL wiring: turn-resume supervisor → ResumeTurn → classification → canary → wedgeRestartFunc → `makeSessionAwareRestartDecision`), the slow-body and fast-4xx exclusion pins, session isolation + window-aging pins, the storm-guard pins (5 suspects → ≤1 fire per 30 min; persistent wedge keeps retrying every ~30 min), the busy-deferral pin exercised through the real seam, marker/metric/restart-log attribution pins, the enum triple-pin, the sidecar `wedgeRestartProc` reason pin (control-socket fixture), and the R4 turn-resume pins (metric-asserted, per the acceptance criteria). `-race` clean on the component and the package suite.

### Fixed — session subscriptions now survive workspace restarts/suspensions: the registry moves to the PVC-backed platform/ dir + boot-time missed-settle reconciliation (tsk-quixotic-column-speeds)

- **The bug**: the session-subscription registry (the `subscribe_session` edges that wake a manager when a watched session settles) persisted to `/sandbox-runtime/session-subscriptions.json` — an emptyDir **tmpfs** that lives exactly as long as the pod. Pod recreation (node drain, suspend/resume, eviction) silently wiped every edge: a manager mid-`subscribe_session`-then-wait simply never woke. The persistence mechanics (atomic-rename writes, outbox, quiesce-joined debounce legs) were correct; only the location was wrong.
- **The move (owner ruling 2026-11-14)**: the default home is now `/platform/session-subscriptions.json` — the platform/ PVC subPath (`sessionstate.DefaultPlatformDir`), the same durability envelope as the durable seq cursor and the sessions the edges reference. In-flight upgrades migrate: on boot, an absent PVC file plus a present legacy `/sandbox-runtime` document adopts it once (load, persist to the new home, legacy copy stays readable and is never re-read). Rejected alternatives (Redis, Postgres/direct-DB, controller-API registry) stay rejected — a local PVC file matches the lifetime semantics of the sessions.
- **The residual window, closed — boot-time missed-settle reconciliation**: a settle could fire with its notification pending in the debounce/outbox when the pod died hard; the edge survived but that one wake-up was gone (the §7.3 latch-vs-snapshot machinery cannot see it — the latch's busy edge was already cleared at settle time). Each edge now carries a **delivered-watermark** (`last_delivered_settle`) alongside it in the same file, and the broadcaster's latch carries the settle stamp (persisted BEFORE the debounce arms). On boot, every edge whose watermark trails its broadcaster's settle stamp gets exactly ONE reconciled notification (write-before-send: a failed delivery rides the outbox's retry-once in the same boot leg); a current watermark fires nothing. A fresh edge initializes its watermark to the broadcaster's current settle stamp — pre-subscription idleness never wakes a late subscriber.
- **Observability**: one new §8 counter label, `reconciled_missed_settle` on `llmsafespaces_session_notifications_total`.
- Pinned by: the store suites (PVC-path string pin, one-shot legacy migration without double-registration, watermark/latch-stamp reload round-trip, forward-only advance), the reconcile suites (trailing watermark fires exactly once then stays silent; current/kind-mismatch/stampless-legacy all silent; fresh-subscribe-after-settle never wakes; the full hard-kill-during-debounce window across simulated generations), the wiring e2e (`TestWiringE2E_ReconcileMissedSettleOnRestart` — the real restart path delivers the missed settle exactly once through the real vehicle, and a third boot stays silent), the bus publish-leg pins (`TestPublishSettleCarriesStampAndAdvancesWatermarks` — payload `settled_at` + the publish-success advance; `TestPublishSettleUsesArmingStampNotLaterLatch` — the arming-time stamp survives a mid-flight latch re-stamp, mutation-verified red under the reborrow), and the existing tracker/debounce/suppression/outbox suites as regression pins.

### Added — board kebab menus expose the full per-entity action surface on story + epic cards (tsk-fossil-tanker-loses)

- **The gap**: story cards' kebab offered only Delete; epic bands had only Delete (activate/pause live on open PR #2021, not yet main). The backend's per-entity action surface is much larger — the UI now maps it 1:1 onto the EXISTING endpoints (nothing invented server-side).
- **Story kebab** (conditional per the engine's state machine, `BoardPage.buildStoryKebabItems`): Pause (any non-terminal stage) / Resume (paused rows); Re-arm (stage=failed ∧ pending_origin=escalated — attempts reset → backlog, rides `POST /me/tasks/:id/rearm`); Requeue to backlog + Resume work (re-claim) — the pending_input flag's two manager exits; Move to failed… (stuck in_progress/in_review rows — the self-fail arm; a CLAIMED in_progress row additionally demands its live token, the engine's honest 409 renders); per-criterion check-off toggles walking BOTH ways over the #1837 P2b `{index, met}` wire form. done is TERMINAL: no lifecycle, no stage items — criteria + Delete only. Worker-owned transitions (→in_review, →done, the bounce) are deliberately absent (manager surface).
- **Epic kebab**: Activate (draft/paused/completed) / Pause (active) + Archive (draft/active/paused/completed) / Unarchive (archived), exactly the engine's allowed-map; `draft`/`completed`/`archived` badges join `paused` so the row's state is legible. NOTE: the inventory's epic "Resume" has NO endpoint — activate is the un-pause path (only projects have a resume route); omitted, not invented.
- **Ported from #2021** (open, unmerged at branch time — this PR carries the same fixes; whichever merges first wins): `BoardEpicActivateResponse` — activate's 200 is the `{epic, initial_ready_set}` wrapper (hurl-pinned), the client typed it bare; both call sites (drawer mutation + the new kebab handler) unwrap `.epic`.
- **Optimism per convention**: stage actions reuse the drag lane wholesale (optimistic placement + snap-back + "Move refused" notice — Re-arm swaps only the wire call via runMove's new `via` seam); pause/resume and the criteria toggles flip a per-card override map whose entries are retired — field-scoped — once the write resolves (success: after the invalidated read lands the server's row; refusal: immediate rollback + the page-level `BoardErrorNotice` in the recent tool-error lane), so the override can never outlive the write it optimizes and mask a later authoritative change (r2's stale-card-override-mask, pinned by two born-RED regressions: a dialog-added third criterion and a cross-context resume both render); epic lifecycle stays server-confirmed (`rememberEpic` + invalidate — the #2021 pattern).
- **Client additions** (`api/board.ts`, minimal): `rearmTask` (+ requestId body), the activate wrapper type, `setCriteriaMet` widened to the two-way `{index, met}` form. `KebabMenu`'s sectioned mode now draws a bare divider before a trailing unsectioned item (the destructive tail — the board menus' shape).
- Pinned by: `BoardPage.kebab.test.tsx` (NEW, born-RED 21/22 on the pre-change page — the full state matrix × exact item sets, every action's real endpoint + params, optimistic badge/glyph flips, rollback + page-level guard errors, done's no-stage-moves invariant, the epic lifecycle matrix incl. archived's Unarchive-only shape), `board.test.ts` (rearm route/body, activate wrapper verbatim, the two-way criteria form), `KebabMenu.test.tsx` (the trailing divider). Full frontend suite 2644/2644.
### Fixed — per-session chat-box drafts: typing survives switching sessions (owner ask 2026-11-13, tsk-sober-oxbow-indicates)

- **The bug**: typing into a session's chat box, clicking away to another session, and returning lost the drafted text — switching sessions flips the messages query key, the history-loading spinner branch unmounts ChatView (and the Composer with it), and the Composer's local `useState` text died at the unmount.
- **The fix**: the Composer's text state is now `useSessionDraft(workspaceId, sessionId)` — a write-through hook over a new localStorage store `llmsafespaces_session_drafts` (the existing client-persistence convention), keyed per workspace AND session (`{wsId: {sessionId: {text, updatedAt}}}`, no in-memory cache so a second tab's writes stay visible). Restores on mount/remount; sending clears the persisted draft (a sent message consumes it); no session yet degrades to a plain useState.
- **The owner-guard seam (no cross-session bleed)**: the hook's write-through is guarded by an owner-ref naming the session the current text belongs to — the guard is the load-bearing seam (without it, a switch-without-remount saves the outgoing session's text under the incoming key and the hydrate loads the bleed back as the incoming "draft"; pinned by removing the guard), with effect declaration order as secondary hygiene. History-browse interplay (reviews r1-r3): while Up-recall browsing, the textarea shows a RECALLED entry — the hook's `persistOverride` persists the pre-browse snapshot instead; the F4 history-refetch reset RESTORES the draft into the box when it exits browse mode (resetting the cursor alone would flip the override and persist the recalled entry over the real draft), and that restore is itself scoped by a browse-owner ref to the session the browse belongs to (unscoped, a warm-cache session switch mid-browse restored the OUTGOING draft over the incoming session's hydrated draft — box and store; executed and reproduced in review) — so a switch away and back restores the DRAFT, never the recalled view, on every path (mid-browse edits stay transient, matching recall's own F5 semantics; a slash command keeps the draft mid-browse and consumes it outside browse mode).
- **Cleanup, BOTH shapes the owner named**: (a) lifecycle (primary) — `SessionActivityProvider` deletes a session's draft on the `session.status` deleted and archived events (archived sessions are read-only; a draft there can never be sent; unarchive does not resurrect) and the whole workspace subtree on `workspace.phase` Terminating/Terminated; Suspending/Suspended/Failed deliberately KEEP drafts (a suspended workspace resumes — deletion is not suspension). (b) TTL (~10 days, backstop) — every draft carries `updatedAt`; a lazy sweep (first store access per tab, then at most hourly on ordinary save/load traffic — no timers) drops expired entries and prunes empty workspace buckets, so nothing accumulates unboundedly even when lifecycle events are never observed. Semantics: TTL measures from the draft's last write, and mounting a session re-saves its draft — in practice ~10 days since the session was last opened or edited (bounded accumulation with returning users keeping their drafts). Plus hygiene floors: per-draft cap 64 KiB (an enormous paste stays in-memory but never wedges the store against the quota) and quota/parse failures swallowed — including VALID-JSON WRONG-SHAPE stores (review r1: a non-object workspace bucket made `saveSessionDraft("")`/`clearSessionDraft` throw; the read boundary now sanitizes the whole shape before any `in`/`Object.entries`, and the first save rewrites a clean store) — losing draft persistence is cosmetic; breaking typing is not.
- Pinned by: `frontend/src/lib/sessionDrafts.test.ts` (NEW — roundtrip incl. per-workspace keying, empty-save removal, workspace subtree clear, TTL expiry + bucket pruning + the throttled lazy sweep, oversize skip, corrupted-JSON AND valid-JSON-wrong-shape degradation (review r1), prototype-polluting key drops seeded as RAW JSON so the pin actually exercises the filter (re-seeded review r3 — the first seed was vacuous: `JSON.stringify({__proto__:…})` serializes to `{}`), quota-failure never throws), `frontend/src/hooks/useSessionDraft.test.tsx` (NEW — mount hydration, write-through/consume, the switch-without-remount owner-guard including the ws-switch atomicity), `frontend/src/components/chat/Composer.drafts.test.tsx` (NEW — through the real Composer: remount restores, send consumes, per-session and per-workspace isolation, unmount persists, the review-r2 mid-browse-refetch pin (a changed history list while Up-recall browsing restores the draft into the box and never persists the recalled entry), and the review-r3 warm-cache-switch-mid-browse pin (the outgoing draft never bleeds into the incoming session's box or store) — both mutation-verified born-RED), `frontend/src/pages/ChatPage.drafts.test.tsx` (NEW — the full ChatPage→ChatView→Composer chain over real route navigation: PIN a type→switch→switch-back→restored, PIN b send→consumed with the store checked empty, independent drafts per session, and the review-r1 Up-recall pin — recall then switch restores the DRAFT, never the recalled entry, mutation-verified born-RED), and `frontend/src/providers/SessionActivityProvider.drafts.test.tsx` (NEW — deleted/archived clear the draft, unarchive is a no-op, Terminated/Terminating clear the workspace subtree, Suspended keeps drafts, busy/idle turn traffic never touches them). Three suites that mount the real Composer for one fixed session (`ChatPage.composer-history`, `Composer.slash`, `Composer.atRecall`) gained drafts-key isolation in their beforeEach — the feature's cross-test restore is by-design behavior those harnesses must now scope.

### Fixed — the seamless-lease ladder's evidence poisoning: management frames no longer renew halted workers' leases (issue #2042, incident #2040)

- **The incident class**: agentd's session-state reconcile publishes synthesized `SESSION_STATUS` events (#1722 fanout) precisely for sessions whose machinery is stuck; the board's liveness hub stamped ANY frame carrying a session id as worker movement, and the ladder's renewal arm (`MovedSinceLastSweep`) outran the nudge/wedge ladder indefinitely — three halted FMD-Web workers held their slots 1–7 hours on evidence they never produced, and one compliant-but-stuck worker orbited nudge→heartbeat→renew for 4+ hours of zero work.
- **The fix (two halves at one seam)**: (a) API — the liveness hub keeps a TWO-CLASS movement index over one clock: worker-activity frames (MESSAGE_*/PART_*) stamp the worker index (renewal evidence); every other class (settles, reseeds, lease-state transitions, input materializations, errors, unknown types) stamps the opaque index. The ordinal wedge query reads the worker index only (a settle after a sentinel is not an answer); the busy-gate distrust guard reads the worker index (busy flips ride PART_START). (b) Engine — opaque movement carries ZERO renewal authority: the row takes the quiet arms (nudge → wedge) on the FIRST settle-only evidence. (A capped-authority intermediate — 3 consecutive opaque-only renewals — shipped first and was rejected in round-1 review: it preserved the incident ~3 lease windows per epoch and its counter mutually re-armed with the busy cap; zero authority is the strict bound and the misclassification cost is one wrongful nudge a healthy worker answers.) No schema change.
- **Always-on ladder telemetry**: `board_lease_renewals_total{source}` (movement|heartbeat_response|post_nudge_reaction|busy_gate), `board_ladder_nudges_total`, `board_ladder_wedges_total` — knob-independent (the Redis lease-event bus stays optional); a movement-class renewal on a silent session is the incident's signature and is now visible in one scrape.
- **Design contract amended**: `reports/specs/seamless-lease-design.md` — "the harness observed the session do ANYTHING" is replaced by the two-class movement definition; the seam gained `MovedOpaque` (the poor-facts philosophy kept: one boolean, ZERO renewal authority — telemetry only, fail-safe directions).
- Pinned by: hub unit pin (management events never stamp the worker index under either identity key; unknown types are opaque, never invisible), api integration pins (settle does not renew + stamps opaque; post-sentinel settle is not a reaction; worker part is both), engine pins 2042-A/B/C (first settle arms the sentinel, never a renewal — the AC1 shape; the settle-only orbit closes at the first silent window; worker movement still renews), plus the pre-existing ladder suite green.
- **Operator notes**: no schema change (the 000055 column shipped in the rejected intermediate and was removed before merge); no API/wire changes; the counters are on the prometheus surface and safe to alert on sustained renewals with zero worker activity.

### Fixed — board leases are suspension-aware: a suspended workspace freezes its claims instead of burning them to escalation (2026-11-13/14 recurring incident, tsk-heavy-textile-plumbs)

- **The incident (structural, twice)**: rate-limit suspensions tear the workspace pod down; while suspended, every worker claim inside it lapsed, the reclaim machinery burned attempts to exhaustion (3/3), and stories escalated to `failed` — draining the ready set and freezing the board. Every suspension required a manual rearm sweep to recover (2026-11-13 and 2026-11-14 both).
- **The freeze (shape (a) — owner-approved 2026-11-14)**: a new `SuspendSource` seam (`pkg/board/suspend.go`, the `AssigneeLivenessSource` house pattern — nil = inert, today's semantics, pinned) answers which workspaces are Suspending/Suspended; the production adapter (`api/internal/app/board_suspend_source.go`) reads the workspace watcher's phase cache (in-process, nil-safe, honest: an unseen workspace is never frozen). While suspended: RC1 RENEWS the claim in place instead of evaluating expiry (no observation, no nudge, no verdict, no attempt increment, no escalation — projected to the lease observation plane as `renewed`/`workspace_suspended`); the persona lapse pass (in_review) renews the same way; the persona re-arm pass skips the workspace entirely (fresh-mint AND escalation arms); and the claim choke point grants nothing into it — `ClaimNext` is the quiet no-grant, `task_start` a loud 409-class refusal, and the dispatch drive skips the workspace. The claim gate also fixes the hidden auto-resume hazard: the spawner's `EnsureActive` patches `spec.suspend=false` — a dispatch during suspension would have RESUMED the workspace the platform suspended.
- **Renewal, not mere skip (the clean-resume property)**: the freeze re-arms `lease_expires_at` by one full window each time the lease would lapse, so the frozen row leaves the victim set (~2 writes/day/row) and on resume the worker finds a live claim with a whole window — no first-sweep expiry race against pod startup, no delivery-failure attempt burn, NO manual rearm (the sweep's ordinary drive feeds the work the moment the workspace reports running). A spawn BELT at the single delivery choke point (`spawnSync`) refuses every spawn into a suspended workspace (claim spawns, persona re-arm, RC2's closed-unmerged re-entry, the bounce fallback) — external-truth mints may land, but nothing delivers and nothing lifts the platform's suspension; the workerless claim converges post-resume through the ordinary machinery. Both freeze arms carry the `RowsAffected` converged-by-them guard (no phantom renewal events on a raced stage move).
- **Genuine lapses untouched (the regression pin)**: a truly dead worker whose lease expires while the workspace RUNS still reclaims, still increments `failure_count`, still escalates — exactly as today; the freeze fires only on POSITIVE suspension evidence (a workspace the source cannot see is never frozen — the liveness seam's absence-of-evidence discipline, so a broken source regresses to today's semantics instead of freezing the fleet).
- Pinned by: `pkg/board/suspend_integration_test.go` (NEW, 7 pins — suspension mid-claim → zero attempt increments/no escalation/clean resume with the same token; genuine lapse while running still reclaims with the seam installed; rapid suspend/resume cycles idempotent — no double increments, no double requeue; the claim choke point quiet-no-grant + loud `task_start` + no dispatch spawn while suspended, feeds after resume; persona in_review freeze + re-arm/escalation skip, convergence after resume; the nil seam inert; RC2 re-entry drift mint lands but never spawns into the suspended workspace, converges post-resume) and `api/internal/app/board_suspend_source_test.go` (NEW — phase mapping Suspending/Suspended freeze, every other phase and the empty/lagging cache never freeze, nil-safe). Full `pkg/board` integration suite green `-race` (the freeze additive; every existing guarantee intact); `make fmt-check` clean.
## [0.44.14] - 2026-11-14

### Fixed — the post-v3 parseable-loss class: generalized destination-injection recovery (issue #2030, PR #2032)

- **The residual class**: the restructure (v0.44.13) eliminated the megastorm tiling (0 invalids since rollout) — but a parseable-loss class remained: the emission injects escaped-JSON structural fragments INTO the destination string value (`TARGET","message":"<prose>"}`) with a clean leading id and an intact message field. The call parses, executes, fails session-not-found, and the send is lost (fire-and-forget, no retry). Two live losses on 2026-11-14; the merry-finch-loses gauntlet agent opened #2030 with its own probe data (9-call matrix, integrity markers, the "context bleed" observation).
- **The fix**: `recoverInjectedDestination` — split at the first quote (a clean ref can never contain one), recover the leading ref (phrase/ses_ form, re-validated by SessionExists), deliver with a loud warning; malformed-after-quote and non-ref prefixes fall to the normal error path unmangled. Precedence pinned: valid-origin #1530 shapes keep the old extractor's richer embedded-origin warnings; the generic injection warning never co-fires.
- **Root-cause adjudication** (posted on #2030): the gauntlet's "arg-serialization/compaction seam" hypothesis is falsified — the failures reproduce byte-identically with the relay entirely out of the path (direct-to-provider replays). The "context bleed" is attention drawing fragments from adjacent context during long escaped-JSON string emission (in-context pattern continuation, the #1849 mechanism); the unparseable storm subclass stays tracked on #2030.
- Pinned by: 15-row direct unit table for `recoverInjectedDestination` (rejection rows incl. the tail-guard arm and boundaries; acceptance incl. both live shapes, brace-only, key-colon, v1-junk-origin continuity, 124-boundary), precedence pin (v1-valid-origin keeps the rich warnings), handler pins for both live shapes (+ warning field), recovered-nonexistent fails loudly naming the STRIPPED id (discriminating negative assertion), duplicate-call-id and unknown-assistant-field passthroughs, and an importlib mirror-probe parity test (the python harness must match Go's changed-flags on all anomaly shapes, crashing loudly rather than skipping).
- **Operator notes**: none — agentd-side fix, no metric/schema changes; rides the fleet release train (#1746 update policy governs workspace pod rolls).

## [0.44.13] - 2026-11-14

### Fixed — the glm-5.3 tool-call tiling runaway: aged-arg compaction v3 renders prior tool usage as lossless markdown (issue #1949, PR follow-up to #1954)

- **The root behavior (60/60 events across three workspaces)**: glm-5.3 pattern-continues its OWN prior tool-call structures in history; a new same-family call latches into a duplicate-key/fragment tiling that burns to the token cap (unparseable arguments, 16k+ tokens, ~100s per event; 10 production runaways post-#1954-deployment on the very workspace the v1 compactor protected).
- **v1 post-mortem (why #1954 failed)**: the prose-note stub was word-bearing — the tiling attractor itself (controlled pair on the live Nov-12 context: prose stub → cap-burn, `{"note":"..."}` → clean) — and the stub sentence leaked into 4 delivered agent messages. window=30 left dozens of real-valued calls as live fuel.
- **v3 (this change)**: prior tool usage (all families — the validated config) renders as plain markdown inside the assistant message that made the calls (`- Called \`tool\`(**param**: value, ...)` bullets + `  - Result:` lines), replacing the tool_calls entry and its paired results. **Lossless** (params and outputs fully visible — unlike v2 dotting) and **structure-free** (the emission template is gone). Determinism contract pinned: pure function of message bytes (own-key-order token decode, json.Number byte-preservation, no HTML escaping, no timestamps) — one prefix-cache bust per message at enablement, byte-stable forever.
- **Verified end-to-end** (exact-context replays via litellm, glm-5.3): myriad live-cascade context 1/1 runaway → **5/5 clean** (3 python mirror + 2 shipped-Go bytes); quick-panda send_message context 3/4 runaway → **5/5 clean**. The model still emits correct, well-formed new calls (batched import_plans with the right plan files; proper send_messages).
- **Operator note — metric rename**: `llm_relay_byo_aged_arg_calls_stubbed_total` → `llm_relay_byo_aged_arg_calls_restructured_total`. The v1 series (deployed Oct 25 – disabled Nov 13) is discontinued; dashboards/alerts referencing the old name must be updated. `aged_arg_bytes_saved_total` Help corrected ("bytes delta, clamped at zero" — bullets can exceed tiny args).
- Pinned by: the rewritten agedarg suite (restructure correctness, byte-determinism, idempotence, passthrough safety, per-message window granularity, kill switch, synthetic replay cure with no surviving tiling signatures, and an executed Go↔python render-parity pin on a fixed sample). The v1 prose stub is forbidden by a NotContains pin in both the Go tests and the checked-in replay harness (`scripts/1949-aged-arg-replay.py`, updated to the same rendering). Default window 0 (restructure every call — any real-valued survivor re-seeds); `BYO_AGED_ARG_RECENT_TOOL_CALLS=-1` remains the kill switch.

### Added — built-in stage-persona roles: implementer/reviewer pairs for coding, data analysis, writing (tsk-primal-lavender-tasks)

- **The ask (2026-11-13)**: boards reference agent roles from `stagePersonas`, and a board author previously had to define custom roles before the board was useful. The platform now seeds a default vocabulary — six built-in platform-scope roles, an implementer/reviewer pair per domain, selectable with zero custom-role authoring.
- **The names carry the stage intent** (the owner's exact convention `<seat>: <domain>`): `implementer: coding` / `reviewer: coding`, `implementer: data analysis` / `reviewer: data analysis`, `implementer: writing` / `reviewer: writing` (slugs `implementer-coding`, `reviewer-coding`, `implementer-data-analysis`, `reviewer-data-analysis`, `implementer-writing`, `reviewer-writing` — pinned verbatim by test). Self-describing in the config UI, the persona picker (`GET /api/v1/auth/me/agent-roles` — platform scope is the built-in marker), and `board_get_config` output.
- **Charters live in the roles** (the role-only model, ruling 2026-10-29): `pkg/board/builtin_roles.go` is the single source; the app layer seeds each as a platform agent role whose system prompt IS the charter. Composable shape — one implementer core (do the work; worktree off origin/main; conventional commits; no sleep-polling; report when blocked; move to in_review with evidence) and one reviewer core (verify each criterion with execution evidence; verdict via `board_record_verdict`; findings with pointers; no drive-by merging), plus domain flavor only where it matters (coding: tests/regression pins; data: methodology + data validity + interpretation; writing: clarity/accuracy/structure). The pre-existing built-in `reviewer` keeps its charter verbatim and its own seed.
- **NO stage enforcement (explicit owner non-goal, pinned by test)**: the naming conveys intent only — any role may sit in any stage, and a reviewer-named role in `in_progress` (or an implementer-named role in `in_review`) decodes, validates, and writes with no stage-mismatch error. `validatePersonaRoleRefs` checks that a reference RESOLVES, never which stage it lands in.
- **Seeding is idempotent per role**: one platform-scope list at api startup (the reviewer seed's mechanism, extended), then a create only for slugs the vocabulary lacks — restarts and re-seeds never duplicate, an owner-curated platform namesake under a built-in slug is left untouched, and an org-scoped namesake never suppresses the platform seed. Best-effort at boot (a transient DB outage warns and the next boot heals).
- **Docs**: the Sprint Board section of `docs/api/mcp.md` gains "Board configuration and stage personas" — the config tiers, the `stagePersonas` role-reference model, the six built-ins' table, and the no-enforcement note; the MCP `board_get_config` tool description now names the built-in pairs.
- Pinned by: `api/internal/app/board_builtin_roles_seed_test.go` (NEW — the six exact names/slugs seed once on an empty vocabulary with each charter as the config's system prompt, parsed from the written jsonb; idempotent across a persisted re-seed (restart) and a third pass; a partial vocabulary seeds only its gaps, owner-curated platform namesakes untouched, org namesakes non-suppressing; store failures NEVER swallow — a list outage and a mid-vocabulary create failure both propagate, the persisted prefix healable; the seeded vocabulary rides `AgentRolesForUser` — the exact listing stagePersonas selection validates against — every built-in platform-marked) and `pkg/board/builtin_personas_unit_test.go` (NEW — the definitions' exact names/slugs at the single source, unique slugs, defensive copy; the charters' shared cores + domain flavor; `buildBoardConfigView` renders built-in refs cleanly at both tiers (project override precedence, none_explicit semantics) while the FRESH tier's default posture is unchanged (in_review still renders the default-reviewer composition — the six are vocabulary, never new defaults); the no-enforcement pin — the fully cross-seat map decodes and passes the set-path belt with no error).

### Added — the Done column caps its inline length and moves the full history into a drawer (owner ask 2026-11-13, tsk-cloven-magnet-thirsts)

- **The problem (owner, 2026-11-13)**: a lane's Done column can accumulate hundreds of completed stories, all rendered inline — the terminal column grows without bound and pushes the board layout. Two shapes were named acceptable — a scrollable capped column, or an expandable drawer; the drawer was preferred. This lands the hybrid: the column is capped, and the overflow opens a drawer.
- **The cap (visual, never a drop)**: the Done column of every swimlane renders at most `DONE_COLUMN_MAX_VISIBLE = 10` inline cards — the 10 NEWEST-done — plus a native-button affordance "Show all N done" (N = the lane's full done count; the column header's count badge keeps the same full truth). At ≤10 done stories the column renders exactly as before: every card inline, no affordance (the regression pin). The cap composes with the existing filters — the affordance count and the drawer's universe are the column's own filtered view.
- **The drawer (`DoneDrawer`, the StoryDrawer shape)**: opening the affordance mounts a right-side Radix drawer listing the FULL set in its own scroll region (`overflow-y-auto` — the page never grows with the done count), so both readings of the ask are satisfied: the column is capped AND the full history is scrollable. Rows are the board's own `StoryCard`s, so every column affordance works in place — details opens the story-detail drawer above it, the primary click opens the edit dialog, the kebab opens the delete modal — each returning to the done list on close (Radix portals stack in open order). Focus trap, Escape dismiss, and focus return ride the existing dialog stack; no new overlay system. Collapse state is per board-view mount (no persistence — the board has no UI-prefs pattern to ride).
- **Ordering pinned newest-done first — in BOTH views**: the server list arrives `created_at`-asc (`pkg/board/reads.go`'s ORDER BY), so the recency order is applied view-side by `sortDoneNewestFirst` (new in `frontend/src/lib/boardRules.ts`): `stage_entered_at` desc (when the row entered Done — stamped by every stage write), `updated_at` as the degrade fallback, `short_id` asc as the deterministic tiebreak for equal/absent clocks; pure — never mutates the input. The ordering applies below the cap too (the column's semantic, not the cap's).
- Pinned by: `frontend/src/pages/BoardPage.donecolumn.test.tsx` (NEW — >10 renders exactly 10 inline + the affordance naming the full 13 while the header badge stays 13; the inline preview is the 10 newest, newest first; the drawer lists all 13 newest-first in an `overflow-y-auto` region; Escape and the close button dismiss and the board is intact; the affordance is a focusable native `button` with `aria-haspopup="dialog"`; drawer cards keep the details affordance and return to the list on close; at exactly 10 all render inline with no affordance; below 10 every card renders inline newest-first with no affordance) and `frontend/src/lib/boardRules.test.ts` (the sort unit: stage_entered_at desc, the updated_at degrade, the quiet-row short_id tail, the equal-clock tiebreak, input non-mutation). E2E: `frontend/tests/e2e/board.spec.ts` pins the layout contract (exactly 10 inline newest-first, the affordance text, the drawer's 13 cards scrollable — `scrollHeight > clientHeight` — and close returning to the capped column). Full local: vitest 2618 green (229 files), board e2e 39/39, `tsc --noEmit` clean, `make fmt-check` clean.

### Fixed — failed tool executions render their error message in the transcript (owner report 2026-11-12, tsk-copper-archer-rushes)

- **The bug**: when a tool call failed (the owner's repros: `llmsafespaces_board_import_plan` returning HTTP 409 `epic_state`, `llmsafespaces_board_epic_activate` returning an invalid-reference error), the chat transcript showed only a ✗ marker and the invocation parameters — never the WHY. The runtime sends `ToolState.error` on both wires (the live SSE contract stream and the history adapter), but the frontend DROPPED it at both decode seams (`ChatPage.partToStreamPart`, `messages.ts transformHistory`), and any output that did arrive rode behind TWO collapsed toggles (the tool pane's LazyDetails + the inner "Output (N chars)" details) — the 1eee7f28 lesson again: content behind a collapsed pane effectively does not exist. The owner was forced to re-quote errors manually.
- **The plumbing**: `MessagePart.toolError` (the runtime's `ToolState.error`) threads through both decode paths — the SSE `partToStreamPart` mapping and the history `transformHistory` mapping — and through `ChatView`'s streaming-bubble partition, so a failed tool renders its error identically live and from history.
- **The rendering** (`MessagePart` tool_use/tool_call branch): a failed tool's error renders as a SIBLING of the (possibly collapsed) tool pane — visible without expanding anything. `extractToolError` picks the most specific message available, in order: the runtime's state error → a JSON body's `error` field (a string, an object's `message`, or the stringified object) → the payload's plain text. Short errors (≤ 10 lines) show inline in full (red-tinted, `data-testid=tool-error`); long payloads show a 3-line head inline with the full text behind a visible "Show full error (N lines)" toggle; the untouched raw payload (when distinct from the message) rides behind its own "Raw output" toggle. An error-state tool with NO payload keeps the honest bare ✗ card (no empty error box). The `dev_preview_url` early-return action card renders the error block too (review r1: that path dropped the state error). The success path is unchanged: output stays behind the collapsed "Output (N chars)" toggle, pinned as a regression.
- **The copy path**: `extractMessageText` (message copy) includes `Error: <state error>` for failed tools — copying a failure now carries the WHY too.
- Pinned by: `frontend/src/components/chat/MessagePart.toolErrors.test.tsx` (NEW — error text visible WITHOUT expanding, on both the full and bare ✗ card shapes; the JSON `error`-field/object-`message`/plain-text extraction ladder incl. state-error precedence; ≤10-line errors fully inline; a 30-line payload collapsed behind the "Show full error" affordance, open-state pinned; no-payload error keeps the bare ✗ card, no error block; the failed file-edit shape (diff pane + error sibling); the failed `dev_preview_url` early-return path keeps the error too; the completed-tool regression pin incl. the untouched "Output (…)" toggle; running tools never render an error block; the `extractToolError` unit ladder incl. non-object JSON top levels), `messages.test.ts` (history `state.error` → `toolError` threading + omission), `ChatPage.sse.test.tsx` (the ABI `ToolState{status: 4, error}` → streaming-part `toolError` threading, live wire), `ChatView.test.tsx` (streaming parts carry `toolError` through the bubble partition into the rendered transcript, from both state error and JSON output payload), `MessageBubble.test.tsx` (the copy path), and — review r1's gate — `frontend/tests/e2e/tool-error-visibility.spec.ts` (NEW, real Chromium, the `dev-preview-button.spec.ts` harness precedent): the error VISIBLE with zero clicks + the completed-tool contrast; the raw JSON payload genuinely hidden behind the "Raw output" toggle until clicked; the long-payload tail invisible behind the visible "Show full error" affordance until clicked — the real-browser visibility property jsdom structurally cannot assert. 25 of the 30 new jsdom pins measured born-RED on the pre-fix tree (the 5 green are deliberate absence/success-path pins).


### Added — per-epic activate/pause directly on the Sprint Board band (owner ask 2026-11-13, tsk-secluded-sitar-squeals)

- **The gap**: activating an epic required API/MCP calls or a hidden double-click into the epic drawer — the band rows themselves carried no lifecycle control (only a Delete kebab item). Each epic band's kebab now leads with the lifecycle item the engine's allowed-map enumerates: any non-active epic (draft/paused/completed/archived) offers **Activate epic**, an active epic offers **Pause epic** — the same rule the EpicDrawer buttons already follow, on the row itself.
- **The flow**: `handleEpicLifecycle` mirrors `handleProjectLifecycle` (the project kebab's shape) — server-confirmed update, `rememberEpic` flips the band immediately (the knownEpics seam supersedes until the invalidated `["board"]` read lands), success names the epic in the page notice ("activated — ready stories start feeding to fresh workers." / "paused (in-flight leases run out; new claims stopped)."), failure renders the page-level `BoardErrorNotice` (the drawer is not open — drawerError would be invisible). No confirmation prompt: activation/pause is not destructive and the codebase convention (the drawer's own buttons) never confirms. A `draft` badge joins `paused` on the band so the inactive state is legible before and after the flip.
- **Fixed with it — activate's wire shape was silently mis-typed**: the handler's 200 is the `{epic, initial_ready_set}` wrapper (pinned by hurl `board.hurl`), but the frontend client declared a bare `BoardEpic` — a production activate fed the WRAPPER into `rememberEpic`/`setEpicDrawer`, blanking the drawer's title/status (the test mocks encoded the same wrong shape, so nothing reddened). The client now types `BoardEpicActivateResponse` and both call sites (drawer mutation + band kebab) unwrap `.epic`; the drawer activate test's mock tightened to the wrapper (born-RED on the pre-fix code — the latent bug was real).
- Pinned by: `BoardPage.actions.test.tsx` (band kebab: draft→Activate fires `activateEpic` on the short id and the band flips (badge gone, kebab offers Pause, notice renders); active→Pause fires `pauseEpic` and the paused badge lands; a FAILED activate renders the page alert with `data-board-error=epic_state` and NOTHING flips — badge and menuitem survive as-was), `board.test.ts` (the `{epic, initial_ready_set}` wrapper returned verbatim — the hurl contract, in the client's own suite), and `tests/e2e/board.spec.ts` (the project-kebab lifecycle pair's epic twin, over mocked REST in real Chromium: activate a zero-task draft epic — the wrapper 200, the wire address asserted on the request, badge flip consistent through the invalidation refetch, notice names the epic, the kebab re-opens on Pause; pause an active epic — bare 200, paused badge lands; failed activate — the `epic_state` guard code rendered with nothing flipped, then the retry recovers and clears the error. Born-RED 3/3 against the pre-change band).
### Added — the workers-tree header lights an aggregate activity spinner when ANY worker is busy (tsk-upland-marigold-masks)

- **The gesture**: the workspace view's tree carries a "Workers" group (collapsed by default) whose header shows a count badge. The count says how many workers exist but nothing about what they are DOING — with the group collapsed (its normal state), a busy board worker was invisible until expanded. The header now renders an animated spinner glyph next to the count iff at least one worker row is busy; all idle → no spinner (the count stands alone exactly as before).
- **One source of truth**: the signal is `useAnySessionBusy(sessionIds)` — a new aggregation hook in `SessionActivityProvider` that ORs over the SAME busy map `useIsSessionBusy` reads (SSE latches, REST seeds, busy-snapshot flights, leases — all the #1821 plumbing unchanged). It is deliberately NOT `useWorkspaceBusyCount`: the aggregate is scoped to the worker ids the group renders, so a busy USER session never lights the workers spinner (pinned). Busy nested subagents of a worker do not light it either — the header mirrors its own rows (the worker-root indicator), matching the count badge's denominator.
- **Reduced motion**: the spinner rides the existing `prefers-reduced-motion: reduce` convention in `styles/index.css` — `.workers-activity .animate-spin { animation: none }` (scoped to the header wrapper; other spinners untouched). Reduced-motion users see the static glyph as an activity marker, never an animation.
- **Glyph**: the shared `BusyIndicator` (`Loader2`, `aria-label="Agent working"`) at `size="sm"` — the same spinner every session row already uses, so "the workers group is active" reads identically to "this row is active".
- Pinned by: `Sidebar.workers.test.tsx` (mixed busy+idle workers → spinner present inside the group header next to the honest count 2; all-idle → absent, with a busy non-worker session proving the worker-scoping; live idle→busy→idle transitions flip the header without a refetch), `SessionActivityProvider.anyBusy.test.tsx` (NEW — through the real provider: empty-set floor, any-vs-all OR semantics with out-of-set busy sessions never leaking in, both-direction flips, lit-while-any-remains), `src/tests/integration/workers-group-activity.test.tsx` (NEW — the REAL provider + REAL Sidebar on one tree, no provider-module mock: the mocked-factory OR gap closed), and `frontend/tests/e2e/sidebar-workers-activity.spec.ts` (NEW — the real shell in Chromium, SSE-driven: busy user stays dark with the row badge as landed-proof, busy worker lights the collapsed header, idle extinguishes; mutation-verified born-RED).

### Added — example validity, two tiers: static drift pins + the async patterns-drift validator (owner ruling 2026-10-30, tsk-surging-frontier-dines)

- **THE EXTRACTOR the fence convention promised** (`cmd/workspace-agentd/pattern_fence_extractor_test.go`): splits every embedded example file on fences, reads the `kind=` infostring, and DISPATCHES kind→validator — board-payload → the REAL board_validate_file pipeline for its op; workflow-spec → the REAL ParseSpec+ValidateSpec workflow_create applies (never a reimplementation); input-schema → the REAL ValidateInputSchema workflow_create applies to the inputSchema field; gate-script → the interpreter's own syntax check (python → `py_compile`, node → `node --check`; structural checks always, and a missing interpreter FAILS LOUD while the catalogs ship gate-script fences — the fence contract promises the check, so a missing binary is a broken pin, not a passed one); shell/output → not schema-validated but structurally floored (brace/bracket balance — a tool-call sketch that fails pasted verbatim is invalid). A failing fence is reported by FILE AND SLUG (the canonical header's slug); an UNCLOSED fence is an error at EOF AND mid-file (an opener-like line inside an open fence means a closer went missing — the swallow is flagged, never silent). The fence pins moved with it; the extractor walk (`TestPatternDocs_EveryFence_PassesItsKindValidator`) is Tier 1's mechanism.
- **Fence-convention extension (this PR, review r1 finding 1)**: the kind vocabulary gains `kind=input-schema` for machine-checkable JSON-Schema examples — the two schema blocks in `content-batch-descriptions.md` and `manual-chapter-pass.md` were re-tagged from `kind=shell` (where they rode the human-rendered no-op; a `"type": "strng"` mutation demonstrably kept every pin green) and now validate against the REAL schema validator.
- **Tool-name registry pin**: every `board_*`/`workflow_*`/`trigger_*` token referenced across BOTH example catalogs (prose and fences alike) must exist in the CURRENT tool catalogs — the same source the #1415/0059 drift pins read: the agentd catalog (`mcpToolCatalog`) UNION the external `pkg/mcp` projection (`NewServer`'s registered set). A renamed or deleted tool reddens the pin naming the example file that still references it — the example rots the day the surface moves.
- **Placeholder-grammar pin**: every `{{…}}` reference in both catalogs parses against the documented grammar (`placeholder-rules.md`) — the workflow form `{{.dotted.path}}` (word/hyphen segments, dotted walks like `{{.body.pull_request.title}}`) or the trigger-prompt form `{{key}}`; whitespace-bearing or truncated refs are refused outside the grammar document itself (which quotes its own counter-examples), with file:line pointers.
- **The async patterns-drift validator (Tier 2, platform leg)**: a live workflow + weekly cron trigger in the reference workspace — the leading script node hashes the drift surface (both example catalogs PLUS the tool-catalog sources, deduped against a durable state file under `/workspace`), a condition routes on change, and the agent leg walks EVERY example against live reality with six legs (tool names vs the current tool surface, live `board_validate_file` on each extracted payload, spec vocabulary vs the live `workflow_create` contract, input-schema shapes vs the create path, vocabulary + infra-neutrality spot check, advice currency), filing findings as ONE Sprint Board story with per-example pointers — never editing the docs; a clean run files nothing and logs one line. The dedup gate lives in the DAG (the platform rejects an inline gate script alongside `workflowId` — a DAG carries its own script nodes), mark-AFTER-effect so failed walks retry next fire.
- **Dogfood (binding)**: the validator's own DAG spec ships as `docs/automation/workflow-patterns/patterns-drift-validator.md` (use-case=mechanics, canonical header, `kind=workflow-spec` fence) — byte-identical to the live workflow, validated by this story's own pins (the validator validates itself) and doubling as the canonical "validation workflow" example: it teaches the gate-in-the-DAG placement, mark-after-effect vs mark-on-observation, durable state under `/workspace`, condition pass-through, and board-native read-only findings.

### Added — worked-pattern docs for the Sprint Board and workflows: a DIVERSE, machine-checkable example set (owner ruling 2026-10-30, tsk-rested-shanty-feels)

- **Two example directories, one file per example** (the FORMAT ruling supersedes a single-file doc): `docs/automation/sprint-board-patterns/` (13 files) and `docs/automation/workflow-patterns/` (9 files) — the sources of truth, embedded byte-identical into the agentd binary via `//go:embed <dir>/*.md` (`cmd/workspace-agentd/{sprint_board_patterns,workflow_patterns}/`, drift-pinned file-for-file against the sources — the gate-doc precedent generalized to directories), and materialized at boot by init-fs to `/sandbox-runtime/docs/sprint-board-patterns/` and `/sandbox-runtime/docs/workflow-patterns/` (the `ensureEmbeddedPatternDir` mirror: identical files untouched, stale files replaced, files dropped from the image REMOVED — the pod path always reflects the embedded set).
- **Every example file self-indexes with the canonical greppable header** — `# <title>` / `<!-- pattern: slug=…; doc=board|workflow; use-case=…; nodes=…; wiring=… -->` / `Description: <one sentence>` — with slug == filename stem (pinned); the catalog is GREPPED (`grep -H '^Description:' <dir>/*.md`), never hand-maintained, and NO generated INDEX file and NO README exist in either directory (both pinned) — the headers self-index, and the owner's format ruling exempts these directories from the repo's folders-carry-a-README rule.
- **The board catalog (13 worked examples)**: the SIX use-case themes from the help drawer, agent-shaped — one full story payload per theme (writing code, research, creative writing, data analytics, data post-processing, batch content operations), each with 2-3 CHECKable criteria and a named evidence shape; THREE lifecycles (the happy path charter→claim→work→in_review→verdict→done with the exact tool moves; the fail-bounce — findings ride the remediation charter, iteration on the SAME pull request; the salvage — a lapsed attempt's pushed work inherited via a salvage note and `session_read`, never restarted from scratch); the process-discipline section written ONCE so charters can reference it and get shorter (AI reviewer until APPROVED; never self-merge; push-verify-END, no sleep-polling; evidence URLs per work type; `make fmt-check` before every push; the one-time wire-term note "story (the wire/API term is 'task')"); and THREE shapes (one-sitting single story, epic+plan via board_import_plan with a dependency edge, reviewer-checkable criteria with the verification move named).
- **The workflow catalog (10 worked examples; the 10th — the patterns-drift validator itself — ships in the example-validity entry below): SEVEN canonical DAGs — weekly research digest (cron + script gate + condition + agent), content batch (webhook mapped input + schema-validated parameters), nightly data pipeline (http limits fetch + condition routing + fixed-shape pings), change-event relay (webhook body input, payload-relative paths), threshold alert summary (webhook envelope, incident-level dedup, fetch-then-merge), manual chapter pass (manual run, structured agent output, count-the-artifact) — collectively exercising ALL FOUR node types (script, agent, http, condition) and ALL FIVE wirings (cron; webhook envelope/body/mapped; manual), plus THREE mechanics files: the `{{.path}}` placeholder rules with dotted-path walks (exact-key-first, one left-to-right pass, unresolvable refs stay literal, the immediate-upstream-only trap), idempotency-and-gates (at-least-once deliveries, the marker-file signature idiom, event-identity dedup, the cross-reference to `/sandbox-runtime/docs/gate-script-patterns.md`), and the inputSchema gotchas (the enforcement map — manual + mapped only; the envelope-wiring 400 and its three remedies; the four mismatches behind `validation_error` fires).
- **The FENCE CONVENTION (second owner ruling, binding)**: every fenced code block in both directories carries a machine-readable infostring — `<lang> kind=<kind> [op=<op>]` with exactly ONE kind= (board-payload | workflow-spec | gate-script | shell | output) and NO bare fences (pinned) — so the examples are mechanically extractable; `kind=board-payload op=<op>` fences are SINGLE JSON documents that pass the REAL `board_validate_file` pipeline for their op, and `kind=workflow-spec` fences pass the REAL ParseSpec+ValidateSpec validation `workflow_create` applies — verified in-repo by this story's own tests (`cmd/workspace-agentd/pattern_docs_test.go`), so every example is pasteable-verbatim valid.
- **Infra-neutral by construction, both directories** (the drawer's binding rule): artifacts and verification outcomes, never tooling or vendors — pinned by the vendor-blocklist content test over BOTH catalogs (github/gitlab/actions/jenkins/circleci/jira/slack/notion/excel/google/openai/copilot) plus the vocabulary pin (never "task board", Sprint Board/stories).
- **Discovery is a pointer, not content** (the gate-doc precedent): `board_create_story` and `board_import_plan` descriptions (both surfaces — the agentd catalog and the api-side `pkg/mcp` projection) gain "Worked story patterns … live at /sandbox-runtime/docs/sprint-board-patterns/ — grep '^Description:' there for the catalog", and `workflow_create` (both surfaces) gains the workflow-patterns twin — drift-pinned in both catalog test suites (the #1415/0059 class). Docs + embed + description lines + pins only; no tool behavior changed.

### Fixed — a lazy-chunk load failure is a reload-class error, never a "syntax" verdict (2026-11-10 incident, issue #2013, tsk-petite-manger-speeds)

- **The incident**: minutes after the v0.44.12 deploy, a user session on a stale open tab hit a lazy-import failure of the mermaid chunk — the tab still held the OLD index.html asset manifest, so `import("mermaid")` asked for the pre-deploy hashed chunk (`mermaid.core-CGvHfpkw.js`) and got a 404 (`TypeError: Failed to fetch dynamically imported module`). The diagram was VALID, but `MermaidDiagram` funneled EVERY failure class into the "invalid mermaid syntax" box (the fetch 404 shown under a "parse error" summary), and the incident's agent spent two rewrite rounds "fixing" correct mermaid before pivoting the user to PlantUML.
- **The fix (two-layer classification, review r1)**: the PRIMARY layer classifies at the import boundary — never by browser phrasing: the `import("mermaid")` promise carries a sentinel-rethrow catch (`MermaidChunkLoadError`), so ANY import rejection (stale-tab chunk 404, offline, CSP) is tagged structurally. The FALLBACK layer (review r1, validated against mermaid 12.2.0's dist) catches the SECOND lazy-chunk channel: `Diagram.fromText` awaits its per-diagram-type lazy imports UNGUARDED (`await loader38()` → `import("./chunks/mermaid.core/<type>Diagram-*.mjs")`), so on a stale tab whose mermaid CORE is already in memory, rendering a not-yet-loaded diagram type post-deploy 404s the INNER chunk and the TypeError escapes `render()` untagged — the boundary never sees it. The terminal catch therefore also classifies `TypeError` + one of the three engines' fetch-failure phrasings (Chrome/Safari/Firefox) as the load class; a mermaid parse error is a plain Error with jison position text, never a fetch phrase, so the fallback cannot swallow genuine syntax failures. Either layer renders a distinct reload-class box (`data-testid=mermaid-load-error`): "The app updated in the background — reload the tab to load the new version", an explicit "this is not a problem with the diagram itself" line so no downstream agent (or user) treats it as a verdict on the source, the raw failure under a "load error" (never "parse error") summary for diagnosis, and a "Reload tab" button (`window.location.reload()` — the ErrorBoundary precedent). The `#d<id>` bombsite cleanup and cancelled-guard semantics are unchanged (the cleanup is a no-op for the load class — no render was attempted).
- **Genuine mermaid parse errors keep the existing syntax box** (regression pinned both ways): only failures from `initialize`/`render` — after the module loaded — carry "invalid mermaid syntax" again.
- Pinned by: `frontend/src/components/chat/MermaidDiagram.chunkLoad.test.tsx` (NEW — the rejecting dynamic import renders the reload-class box, NEVER the syntax claim, through the full MessagePart fence path; initialize/render proven never reached; the diagnostic reframed "load error" not "parse error"; the diagram source survives inline; the reload affordance works) and `MessagePart.markdownMermaid.test.tsx` pin 4 strengthened (a genuine `render` rejection still renders the syntax box with the syntax claim, `mermaid-load-error` absent, initialize reached — proving the failure was downstream of the import) + NEW pin 4b (the mermaid-12 inner diagram-type chunk 404 escaping `render()` as `TypeError: Failed to fetch…` renders the reload box, never the syntax claim — born-RED on the boundary-only implementation, green with the fallback). New pins mutation-verified born-RED on the pre-fix component (3/3 fail: the old code rendered the syntax box for the fetch failure).

### Added — fleet currency for workspace agentds: the running version is visible API-side, and a stale one flags itself (RC-A, 2026-10-30 incident, tsk-linear-vignette-dines)

- **The incident**: the workspace pod ran agentd v0.44.7 (commit `6ce1859f`, built Oct 29 02:08) for ~15 hours after v0.44.9 shipped #1986's spawn fix — workspace pods do not roll with fleet releases (#1746 owner ruling: the user owns when their sessions are interrupted), and discovering the skew required manually curling the pod's admin healthz (`localhost:4098/v1/healthz`). An N-1 fleet is the by-design posture; an INVISIBLE N-1 fleet is not. The controller's existing 15s liveness poll of that same endpoint now closes the gap — no new scrape, no agentd change (healthz already carried `version`/`commit_sha`/`build_time`).
- **Visibility**: the running agentd's self-reported build identity mirrors onto the Workspace CRD (`status.agentdVersion` / `status.agentdCommit` / `status.agentdBuildTime`) and through the API's `GET /workspaces/{id}/status` — fleet currency without shell access. Same evidence rules as the #1760 supervisor slice: mirrored on ANY decoded healthz response (build identity is a property of the binary that answered), cleared when the pod is unreachable (a dead pod's agentd is unknown, not carried forward), older runtimes omitting a field keep the prior value (mixed-fleet policy).
- **Skew detection (automatic)**: the reported version is compared against `FleetVersion` — the release the controller itself was deployed with (the chart appVersion; the release pipeline stamps the controller and every agentd with the same version; "unknown" dev builds disable the comparison honestly). Numeric dot-segment comparison (`0.44.7 < 0.44.11` — the incident's exact pair), `v`-prefix and prerelease/build-metadata tolerated, agentd NEWER than the controller (a Renovate digest bump between releases) reads as current, and a pre-2026-08-15 agentd (healthz `version` carried OPENCODE's version; no `commit_sha`/`build_time` identity fields) reports `AgentdVersionUnknown` — its version is never mirrored or compared. Older ⇒ four flags: the `AgentdVersionStale=True` condition (`ReasonAgentdVersionStale`/`AgentdVersionCurrent`/`AgentdVersionUnknown` — incomparable is reported, never guessed), an `AgentdVersionStale` Warning event exactly-once per (agentd, fleet) version pair (annotation-stamped, restart-surviving — the episode log line, counter tick, and event fire only AFTER the stamp persists, so a persist failure cannot re-tick them every scrape), the `llmsafespaces_workspace_agentd_version_skew{workspace_id}` gauge (1 while stale; the last comparable verdict stays latched — a weird response cannot flap it green — and the SERIES DIES WITH THE POD: termination, suspension, the health-restart, and the legacy Failed self-heal all delete it, so a workspace deleted while stale can never hold the alert open forever) plus the once-per-episode `..._skew_detected_total` counter, and the `LLMSafeSpacesAgentdVersionSkew` alert (warning, `for: 2h` — N-1 for hours is the OnRefresh posture working as designed; persistence past the alert means the runbook has not been run). Never gates health, liveness, or restarts.
- **The roll runbook (detected, documented)**: `docs/operator/agentd-delivery.md` gains "Version visibility & skew detection" — the roll decision stays with the #1746 `updatePolicy` (OnRefresh no-touch / Rolling drain-aware / `forceRoll` immediate escape hatch, each with its exact one-liner), the gauge's dies-with-the-pod lifecycle, and post-roll convergence checks (condition flips, gauge drops, `status.agentdVersion` reports the fleet release). Digest drift (`agentdPendingDigest`) remains the authoritative "pod not rebuilt" signal; the version surfaces make it human-readable and alertable.
- **SDK surface**: `sdks/openapi.yaml` + the TypeScript SDK carry `agentdVersion`/`agentdCommit`/`agentdBuildTime` on `WorkspaceStatusResult` (the #1760 supervisor-slice precedent) — the API read is the PR's headline surface, so the spec-generated clients see it too.
- Pinned by: `agentd_version_visibility_test.go` (the incident's exact 0.44.7-vs-0.44.11 comparison plus the compare table; mirror→status; stale/current/ahead/incomparable verdicts incl. the latched gauge and the dev-controller disable; the ancient-build Unknown verdict that does NOT mirror opencode's version; event-exactly-once-per-pair incl. the re-warn on a NEW stale pair and the RESTART-SURVIVAL of the persisted stamp; episode signals gated on the stamp persist; the healthz poll wiring end-to-end for healthy AND unhealthy-but-decoded answers; unreachable AND undecodable responses clear the identity; the restart/termination/suspension paths delete the gauge series) and `agentd_version_visibility_rca_test.go` (the API status read surfaces all three fields + the condition; empty-when-unreported omits from JSON). CRD schema synced in `helm/crds/workspace.yaml` (the repolint Go↔YAML drift gate holds); the alert name pinned in the chart test's expected set.


## [0.44.12] - 2026-11-10

### Fixed — the 2026-11-09 OOM incident: restart churn, log storms, queued-message ordering (PR #2011)

- **The incident**: both API replicas OOMKilled simultaneously (~03:19 UTC, the ceiling-pinning pod's 8th kill in 4.5d) along with a workspace container — frontend blank, chat deliveries stuck `delivering` with `context deadline exceeded`, and workspace recovery minutes-long behind a secrets-reload restart storm. Chart default api resources raised 128Mi/1Gi → 512Mi/2Gi (the post-boot session-reconcile flood spikes the working set toward the ceiling; the ceiling itself was the kill).
- **The restart gate (agentd)**: `shouldRestart` was type-gated only — the secrets-reconcile notify cadence re-applied byte-identical batches ~46s apart and every apply killed the running opencode child. The gate now hashes the restart-relevant payload (env-secret/api-key `type|name|value`) and persists the identity as a tmpfs sibling of `secrets-env` (same lifecycle as the rev anchor: pod death wipes both, so the first post-boot apply always restarts; partial failure never anchors; unreadable hash fails open). The gate read/compare/anchor-write serialize UNDER `applyMu` alongside the rev anchor (review rounds 1-2: the unlock→gate window — widened to seconds by the StageCredentials POST on llm-provider batches — let a parked apply overwrite a newer apply's anchor with an older identity); only the restart decision stays outside the lock. Pinned by `restart_payload_test.go` incl. the concurrent-anchor race and the StageCredentials-stall pin (mutation-verified RED under the racy ordering).
- **The log-storm guard (api)**: the session-index reconcile's per-row `kept_for_operator`, `kept_spawn_window`, and `count_skip_not_present` Warns emitted one line per row per pass — hundreds per workspace per 30s in the boot window, the flood's log half. One aggregated Warn per pass per class (`count` + `reconcileWarnIDSamples`=10-id sample); per-row outcome metrics unchanged (`reap_deferred_probe` stays per-row — each line carries that row's probe error). Pinned by `proxy_session_reconcile_logstorm_test.go`.
- **Landed-user reconcile (frontend)**: a queued message delivered minutes after its send kept the client-clock optimistic bubble pinned below live agent parts until the idle reconcile — the timeline read out of order. On harness `MESSAGE_START` (USER) the page now mirrors `reconcileOnIdle`'s page-1 bound, refetches, and drops optimistic twins whose `messageIdentityKey` the refetched history demonstrably carries (#447 guard intact). Pinned in `ChatPage.sse.test.tsx` (drop + #447 keep-case); hookcount guard 78.
- **Supply chain**: `golang.org/x/net` → 0.62.0 (CVE-2026-78661) and `github.com/klauspost/compress` → 1.20.2 (GO-2026-6865, reachable from `pkg/board/verdict.go`).
- **CI/harness**: frontend-test + sdk-contract jobs pinned to ubuntu-24.04 (the 26.04 runner image broke playwright install and hurl/libxml2); epic67 smoke uses a call-local http client (shared `http.DefaultClient` pool raced sibling teardowns); the smoke kubectl shim drains stdin for `-f -` (real-kubectl parity — a fast shim exit SIGPIPEd the heredoc writer, exit 141); `atomicWriteAny` carries a function-level G703 nolint with rationale (repo convention).

### Added — the unification: board events and stamps ride the bus, SSE joins the stream (design 0072 S6, tsk-ethereal-piano-notices)

- **The problem**: three activity planes coexisted — the board row/stamp, the hub frame store, the proxy usage stream — plus point-to-point delivery: every committed board_events row reached SSE through an in-process writer→broker hand-off (writer-replica only, a project-lookup DB read per delivery), the assignee stamp had NO event surface at all, and a subscriber on any other replica saw nothing until the 30s poll or a reconnect reseed. The bus (design 0072, armed v0.44.10) was built to unify exactly this; the API had zero board-plane usage of it (S4 lit the first producer for the lease family only).
- **The producers (bus-first, v1 fallback — the S4 discipline)**: every committed board event publishes `board.{project}.event` onto the workspace stream (the full row as the payload contract `eventbus.BoardEventPayload`, plus the SSE scope — owner + workspace — resolved at PUBLISH time through a 60s TTL-cached indexed read, so delivery performs no per-delivery project lookup); `move_stage` rows additionally publish the §2 vocabulary topic `task.{id}.stage_changed` (from/to parsed off the committed row's own payload, source = the row's server-derived actor kind: user | system); every landed assignee stamp — spawn or back-fill — publishes `task.{id}.stamped` through a new `board.WithStampSink` seam in pkg/board (post-write, fail-open, panic-contained; a stamp writes no board_events row, so the bus entry is its only event surface, carrying assignee/origin/lag_seconds with the same lag the histogram observes).
- **The SSE join (the retirement)**: a per-replica consumer group `sse-<hostname>` (created at `$`, discovered workspaces only — a cheap `SELECT DISTINCT target_workspace_id FROM projects` every 30s arms/retires consumers) renders entries through the SAME render→translate→fan-out path as the v1 leg (`handlers.BoardEventBusHandler`), feeding EVERY replica's broker from the stream — a subscriber anywhere sees the event, and per-project order follows stream order per group (the v1 single-drainer parity). THE RETIRED LEG: on a successful bus publish the v1 point-to-point hand-off is NOT also invoked (pinned — retired, not duplicated), and delivery performs no per-delivery project lookup (the scope rode the payload). A landed stamp reaches SSE as a synthesized `assignee_stamped` board.event frame (feed label "worker stamped") — the UI's `["board"]` invalidation refetches and the assignee appears without waiting for the poll. Graceful shutdown XGROUP DESTROYs this replica's groups; a crashed replica's leftover is exactly the stalled-group shape S3's detector flags (loud, by design).
- **Fallbacks and posture (unchanged semantics, pinned)**: knob `board.eventbus.{addr,password}` (env `LLMSAFESPACES_BOARD_EVENTBUS_ADDR`/`_PASSWORD`), falling back field-by-field to S4's `board.leaseEventbus.*` — one Redis, one arming posture (arm with the controller's `--workspace-eventbus-addr`). Unarmed (the default) or unreachable-at-boot: no producers, no join — the v1 point-to-point leg verbatim, byte-identical pre-S6 behavior. Armed but a publish fails (scope unresolved, transport down, hand-off channel overflow): THAT event takes the v1 leg verbatim (never a drop while v1 exists); the 2s publish budget + 30s sweep-window breaker bound a dead Redis's cost (the S4 transport posture, now shared by both API legs via `boardBusClient`). Subscription/nudge behavior unchanged: the join's patterns exclude the `lease.*`/`session.*` families (pinned), the 0071 notifier and the S4 nudge ladder are untouched.
- **Pinned by**: `pkg/eventbus` (the board/stamp topics, parsers, payload builders incl. reserved-field collision, and the board-event round-trip over a real stream with pattern exclusion); `pkg/board` integration (stamp events — spawn and back-fill origins with task/short-id/project/assignee/lag identity, no-churn, and the panic-contained fail-open sink); `api/internal/app` over miniredis (the RETIREMENT pin — v1 not called on bus success; the FALLBACK pin — dead transport, open breaker fast-fail, unresolved scope, channel overflow all hand the event to v1 verbatim; the stamp payload; the join e2e FRAME PARITY over the real broker; StartLive no-history + lease-family exclusion; discovery arming a new workspace's consumer; teardown destroying the group); `api/internal/handlers` (THE RENDER PARITY PIN — one committed row renders byte-identical frames through the v1 leg and the bus leg over the real broker, both channels); `api/internal/config` (the knob's spellings and the per-field fallback to S4's values). The S4 lease battery passes unchanged on the shared transport (two mechanical test-line updates where the fields moved into `boardBusClient`). Full local: pkg/board integration 47s, app+handlers integration suites, agentd suite, vitest 2590, tsc, `make fmt-check`.

### Fixed — the busy badge tells the truth: liveness-driven spinner + the busy TTL (2026-10-30 incident remediation S2, tsk-acidic-refectory-reviews)

- **The problem (RC-C)**: the busy badge was a CLAIMED-SPINNER — `TaskCard` rendered the spinning loader for `stage=in_progress ∧ assignee present` with NO liveness input of any kind, so a lapsed, dead, or wedged claim spun forever, telling the user someone was working when nobody was (exactly the incident's dishonest signal). Server-side there was equally no busy TTL: `boardBusyRenewCap=3` bounds busy-ONLY lease renewals (movement evidence renews uncapped), but nothing stopped a stale claim from rendering busy indefinitely.
- **Badge honesty (the spinner reflects LIVENESS, never claim state)**: a new read-edge seam `board.AssigneeBusySource` (`pkg/board/busy.go`) decorates every board read (`GetTask`/`ListTasks`/`SearchTasks`) with `assignee_busy` — TRUE only when the harness's derived-busy truth (#1574: streaming or an in-flight tool call, the same leg the seamless-lease ladder's busy-gate consults) says the assignee session is MID-TURN. Idle, unknown (no seam wired, session never observed by this replica), and lapsed claims all render quiet. The production adapter (`api/internal/app/board_busy_source.go`) is the boardLivenessHub's PURE query: one batched identity resolve + the frame-index guard (this process must have SEEN a frame before a busy answer is trusted) + the derived-busy consult — NO cursors advance, no movement delta is consumed (a read that ate the sweep's same-source delta would blind the lease ladder; pinned). Nil/inert = never busy (unknown quiets — the honest degrade, never the spin). Frontend: `BusyIndicator` takes a `busy` prop (default true — the session-activity surfaces are unchanged) and renders a DISTINCT quiet marker (static muted dot, "Agent claimed — quiet") when false; `TaskCard` renders busy exactly when `assignee_busy` is true.
- **The busy TTL (a claim past its lease without renewal stops reporting busy)**: the decorate pass gates busy on the row's LIVE lease — `lease_expires_at` is the badge's TTL, so a stale-latched busy truth (dead pod + stalled gate recreation) is bounded on the read side by the lease window, the mirror of the ladder's own renewal-budget bound. The ladder's semantics are untouched: busy-ONLY renewals still extend the lease within the cap (the badge honestly spins through them — mid-turn on a live lease), movement evidence still renews uncapped, and once the budget exhausts and no renewal lands the read quiets at the next poll whatever the source still says. Wire field `assignee_busy` (omitempty — absent = quiet), read-edge derived, never stored; spec + SDK parity ride the house surfaces (`sdks/openapi.yaml` BoardTask, the Go and TypeScript SDK types — the schema-parity canary's contract).
- Pinned by `pkg/board/busy_ttl_integration_test.go` (claimed+busy spins / claimed+quiet quiets on list AND read; the TTL — past-lease-without-renewal and NULL-lease are NOT busy even under a busy-true-forever source, and the gate consults ONLY the live-lease claim's assignee; the inert seam never busy; the renewal-budget chain — busy through the within-cap renewals, quiet after the verdict, quiet in the pre-verdict lapsed window) and `api/internal/app/board_busy_source_test.go` (the composed truth — busy ONLY on frame-seen ∧ derived-busy, idle/unframed/deleted quiet, keyed by the ref as passed; PURITY — the badge query consumes no cursor, the next sweep's movement delta survives; degraded resolve is all-quiet). Renewal-budget semantics re-verified by the full board integration suite (pin 12 green). Frontend pins: `TaskCard.test.tsx` (claimed+busy → "Agent working" spinning; claimed+quiet/absent → the distinct quiet marker, never a spin; unclaimed → no badge) and `BusyIndicator.test.tsx` (the quiet marker's non-spin styling + the back-compat default). Full frontend suite (2590) + `tsc --noEmit` green.

### Added — the nudge ladder's decisions publish onto the workspace event bus: nudge, renewal, wedge, reclaim (design 0072 S4, tsk-redolent-hawthorn-leaves)

- **The problem (as-built finding)**: the nudge ladder was WIRED in prod but its actions were invisible — nudges sent, renewals, lapse verdicts, and reclaims left no event anywhere, and agentd's lease consumer group already waited on `lease.*` topics that NOTHING published (the API had zero eventbus usage). These are exactly the events whose absence forced transcript forensics during the 2026-10-30 incident.
- **The API becomes a bus producer (design 0072 §9.3, landed)**: `newBoardNudger` publishes `lease.{task}.nudged` onto the workspace stream FIRST when armed — agentd's lease consumer group is the sentinel's delivery leg (at-least-once; a redelivered sentinel is a benign duplicate, the ordinal anchor latest-only) — and the engine projects its own decisions post-commit through the new `board.WithLeaseEventSink` seam: `lease.{task}.renewed` (with `source` = which rung answered alive: `heartbeat_response` | `movement` | `post_nudge_reaction` | `busy_gate` — the heartbeat-response arm projects at the `Heartbeat` write itself), `lease.{task}.wedge_verdict` (with the machine verdict's evidence summary and the sentinel it measured), and `lease.{task}.reclaimed` (with `reason`: `lease_lapse` | `dead_evidence` | `nudge_delivery_failed` | `lapse_no_assignee` | `persona_lapse` | `persona_config_cleared` — the persona in_review lapse pass included). Emissions are strictly POST-COMMIT (pinned: the sink observes the reclaimed row already re-queued), fail-open (a dropped event changes no board state), and the nudge rung is deliberately engine-silent — the app nudger IS the nudged publisher, so a stream's nudged count is never a lie.
- **The consumer side closes the loop**: agentd's lease group gains the `renewed` (Info) and `reclaimed` (WARN — the incident's invisible transition, now a loud line on the pod the claim lived in) arms alongside the existing `nudged` delivery and `wedge_verdict` log; lifecycle arms message NOBODY (a renewed worker is mid-work, a reclaimed row's assignee is gone). The payload contract is CODE, not copy-paste: `pkg/eventbus` gains `LeaseRenewedTopic`/`LeaseReclaimedTopic` and the four `Lease*Payload` constructors the API publisher and the agentd consumer/tests both call.
- **The v1 fallback is preserved and pinned (design 0072: bus down ⇒ behavior unchanged)**: the knob (`board.leaseEventbus.addr`/`.password`, env `LLMSAFESPACES_BOARD_LEASEEVENTBUS_ADDR`/`_PASSWORD`) is OFF by default — nil publisher, nudges take the v1 direct send verbatim, sink inert. Armed-but-failing degrades per-event: a failed nudge publish falls back to the v1 direct send (the engine's phantom-nudge contract — never record a sentinel that never landed), observability events drop with a warn, and a breaker pauses the publisher one sweep window so a dead Redis never taxes every sentinel with a fresh timeout. ARMING IS ONE POSTURE WITH THE AGENTD EDGE: arm this together with the controller's `--workspace-eventbus-addr` against the SAME Redis — a published nudge whose workspace runs an unarmed agentd has no consumer (the lost-wake-up shape S3's gauges make visible: publishes rising, the lease group absent or lagging).
- **The S3 health surface lights up for the new producer**: every publish moves the stream-level gauges (`stream_entries`, `last_publish_timestamp_seconds`) and the lease group's `group_lag`/`deliveries_total` on the agentd admin port — producer-agnostic by construction (S3's branch observes the same stream); the API side additionally carries `/debug/vars` counters `board_lease_events_{published,failed}_total` (the `boardLivenessDegraded` precedent).
- Pinned by: `pkg/eventbus` (the two new topics parse; the four payload builders' exact maps + reserved-field safety), `pkg/board/lease_events_test.go` (integration, real PG: renewal carries its rung for movement and busy-gate; the wedge carries evidence + nudge id + the POST-COMMIT stage snapshot; each reclaim path names its reason; the heartbeat response projects `heartbeat_response` at its own write; nil sink = the ladder byte-identical), `api/internal/app/board_lease_events_test.go` (miniredis: bus-first nudging with the shared-builder payload and NO v1 send; the mark-before-sentinel contract kept on the bus leg; mid-flight bus death falls back to v1 verbatim; the breaker's fail-fast window and re-arm; every sink kind's topic/payload on the workspace stream; the OFF posture nil-safety; the two address spellings), `cmd/workspace-agentd` (the lifecycle arms log-not-message, hooked-log pins; `TestBusE2E_LeaseLifecycleEventsAckQuietly` — renewed+reclaimed published with the SHARED builders ack through the real consumer group with zero session POSTs), and the full existing lease-pin battery unchanged (the ladder's decisions, clocks, and guards are untouched — the projection is additive).

### Added — the DEPOSED directive: first-class salvage handoff for lapsed attempts (2026-10-30 incident remediation S5, tsk-glassy-okra-wiggles)

- **Rework rounds (the story-rename port + review r6)**: the branch merged main's #2005 tool rename — `board_depose_story` is the canonical name (storyId input keys), `board_depose_task` a one-release deprecated alias in BOTH windows (agentd `board_story_alias.go` + `pkg/mcp`'s alias map — call-time only, never in tools/list), REST/seam wire untouched. Review r6's remediations carried in the same round: depose requeues now EMIT on the lease plane (`lease.{task}.reclaimed{reason=deposed}` post-commit, the invisible-lapse class depose exists to handle — pinned with the deposed session + post-increment failure count); `emitLease` gains the stamp leg's panic-containment contract (a broken projection never takes the sweep or a heartbeat down — pinned); the SSE-join discovery read COALESCEs the nullable `projects.target_workspace_id` (one NULL row could no longer fail the scan and disable the join GLOBALLY — pinned on the real SQL); the board-bus overflow pin asserts the drop-free BOUNDS instead of a scheduling-dependent count (de-flaked 20x under -race); and the eventbus health collector GCs vanished consumer groups' gauge series (a destroyed group is gone, not eternally stalled — pinned).

- **The problem**: when an attempt lapses holding pushed work, recovery was ad-hoc — the orchestrator read transcripts and hand-wrote a salvage note to the next worker. In the incident (glassy-shovel/orient-lantern, 2026-10-30) this cost 4 worker sessions and 3 claims: one worker pivoted to salvage on its own initiative, another re-did already-pushed work. The pushed work (branch, PR, last known state) lived nowhere on the row.
- **`board_depose_story` (manager route, the HALT/RESUME family; the REST wire term is 'task' — the name rides the story-rename phase-2 vocabulary, `board_depose_task` a one-release alias)**: the orchestrator deposes a LAPSED claim and the row records the salvage pointer — `branch`, `pr`, `head`, free-text `state`, and a `note` for the inheritor (the incident's hand-written steering note, first-class). Migration 000054 adds the latest-only `tasks.salvage` JSONB slot (the `nudge_id` house pattern: each depose overwrites; the full trail is the audited `depose` board events, payload = pointer + deposed session + from-stage). An `in_progress` lapsed claim is requeued EXACTLY as the rc1 reclaim would (failure overlay counted once, consecutive-failure backoff, lease-episode slots cleared, attempts untouched) — depose accelerates the reclaim the sweep would perform, with the handoff attached; a `backlog` row (the reclaim already ran — the incident's actual shape) takes the pointer alone. The stale session receives the DEPOSED directive best-effort post-commit over the pause-must-pause V1 transport (stop working; the token is revoked; the next token-carrying write 409s) — never an abort. Surfaces: REST `POST /me/tasks/:id/depose`, the pod manager seam + agentd `board_depose_story` (registered, identity-injected, allowlisted), the external MCP tool, openapi (`deposeBoardTask` + `BoardSalvagePointer`/`BoardDeposeRequest`, `BoardTask.salvage` — spec/wire parity), and the frontend's `claim_live` guard-code mirror.
- **The next claim's charter embeds the salvage note automatically (inherit, don't restart)**: `Claim.Salvage` attaches at every spawn path (`spawnAfter` grant/manual-start, `spawnFor` re-feed) exactly as the verdict chain does, and `boardCharterPrompt` renders the `SALVAGE HANDOFF` block via `board.RenderSalvage` — "INHERIT this state … never as verified truth": the pointer is a starting point to verify, not a substitute for the inheriting worker's own verification. A pointer-less claim renders byte-identically.
- **Guards (pinned)**: a live healthy claim REFUSES deposition (`409 claim_live`, a new guard code): an unexpired lease is flat refusal, and an expired lease with life evidence refuses too — observation-seam movement / post-sentinel reaction, a heartbeat after the latest nudge (the response channel), or mid-turn Busy HONORED UNDER THE LADDER'S OWN CAP (review r1's lockout finding: past `boardBusyRenewCap` consecutive busy-only renewals the ladder treats Busy as exhausted and proceeds toward the wedge — depose refuses on the same exhausted truth, so a stuck busy-true zombie row can always take its salvage pointer). The busy cap is lifted to a package constant shared by the ladder and the depose guard. The write-side predicate re-arbitrates at UPDATE time in the DB clock, so a renewal racing the check converges refused, never deposed; the requeue statement is rc1's reclaim VERBATIM plus the pointer. No-evidence (no seam, degraded source, no assignee) degrades honestly to the wall-clock lease — the expired lease IS the lapse evidence, the trust chain S1's stamp hardening built. `done` (immutable), `failed` (the rearm lane), `in_review` (the persona pass), and `pending_input`-flagged rows refuse; an unknown stage refuses loud (a defensive default arm — never a no-op success); an all-empty pointer is `invalid_input`; every deposition is one requestId-idempotent audited `depose` event.
- Pinned by `pkg/board/depose_integration_test.go` (5 suites on real PG: requeue+pointer+audit+directive+replay; live-claim refusal across the life arms INCLUDING busy-at-cap proceeds + the degradable no-evidence depose; the backlog pointer-only shape; next-claim charter embed with latest-only overwrite; the enumerated refusals), `TestBoardWorkerComms_Messenger_Deposed_RideV1Detached` (the directive rides the live V1 route with the stop contract), the charter-render pins (`TestCharterPrompt_RendersSalvageHandoff`/`NoSalvageNoSection`), the pointer textguard unit matrix (`depose_test.go` — caps + the #1832 corruption shapes, default test lane), the E2E depose arms (`TestIntegrationBoardManagerE2E` — happy: the pointer fields survive the agentd→wire→seam→engine chain onto the row; unhappy: `claim_live` 409 through the real chain), the `board_depose_task` wire-contract subtest, and the parity grid's new `depose_task` row (REST + external MCP + agent, the seam/REST route-table pins, the guard-codes fixture, the agentd registry + injection-supply pins). Round-1 review's sibling hardening in the same PR: the `b1a73e79c` claimStillLive error→live flip is now PINNED (`TestPin_ClaimStillLiveErrorAnswersLive` — a `stamp.liveness_recheck` fault seam drives the unanswerable re-check; no abort, back-fill heals).

### Fixed — the assignee stamp is retrying, eventually-true, and observable: RC-B's lost-stamp blindness (2026-10-30 incident remediation S1, tsk-fuzzy-vehicle-mines)

- **The root cause (RC-B)**: the assignee stamp (`tasks.assignee_session`, written by `spawnSync` when the spawned worker's session id becomes known) was a single-shot write with no retry and no observability — and it gates EVERY downstream consumer (the lease ladder's observation refs, the nudge deliveries, the badge, the Workers folder, lapse verdicts). In the incident three workers' stamps never landed (first turns 49m/73m/75m against the pre-#1986 15-minute-blocking spawn) and the observation plane went blind: rows with no assignee are exactly the rows `rc1Reclaims` skips when building observation refs — a fully-working worker is observationally identical to an empty row.
- **Retry with backoff**: the stamp write (`pkg/board/stamp.go` `writeAssigneeStamp`) now retries up to 4 attempts with doubling backoff (100/200/400ms, capped) — a transient DB failure no longer silently drops the identity. The guarded-race loss (claim token moved while the spawn was in flight) still does NOT retry: the guard's no-rows verdict means the claim moved, and stamping would be wrong. A retried-out write on a STILL-LIVE claim leaves the worker RUNNING (`claimStillLive` re-check; the abort only fires when the claim actually moved — aborting a live worker over a stamp it never asked to lose would replay the incident's kill), and the back-fill belt owns recovery.
- **Back-fill — the stamp is eventually-true, never write-once**: a heartbeat is subsequent evidence of the claim (the caller holds the live token only the chartered session possesses). `Heartbeat` now calls `backfillAssigneeStamp`: a row whose stamp is missing AND whose caller carries a session identity gets re-stamped — guarded by the live claim token re-checked at write time, only ever FILLING a gap (a landed identity is never overwritten), best-effort by design (a back-fill failure logs loud but never fails the heartbeat). The observation plane sees the claim again from the very next worker-turn observation. Production plumbing: the worker-surface actor now carries the calling session's identity (the same audit-attribution probe the manager surface rides — query-first, then the exact-key body probe; absent = unattributed, never a refusal), and `board_heartbeat`/`board_move_stage`/`board_record_verdict`'s MCP schemas document the optional `sessionId` self-identification.
- **stamp_lag + loud failures**: every landed stamp emits `llmsafespaces_board_stamp_lag_seconds{origin=spawn|backfill}` — the span from the claim mint (`stage_entered_at`, written by every claim-path mint) to the stamp landing, measured server-side in one clock domain — with buckets spanning the sub-second happy path (post-#1986 verified at turn-end+19ms) through the incident's 49–75-minute orphans. Every FAILED write attempt increments `llmsafespaces_board_stamp_write_failures_total{origin}` and logs at ERROR with task/session/attempt/err; exhaustion is its own loud line naming the back-fill recovery. A lagging or lost stamp is a metric and a log line, never silence.
- Pinned by `pkg/board/stamp_integration_test.go`: transient failure (the fault seam fails the first two attempts — the retry lands the stamp, +2 on the failure counter, +1 stamp_lag observation); the back-fill (a lost stamp is re-stamped by the next token-carrying identity-carrying heartbeat, wrong-token never back-fills, a landed identity is never churned, origin=backfill lag emitted); and the eventually-true end-to-end (all retries fail on a live claim → the worker runs un-stamped and is NEVER aborted, the outage heals, the next heartbeat re-stamps). The full board integration suite, the agentd suite, and the handlers suite are green.

### Breaking — the Sprint Board's MCP machinery says story: the task-prefixed board tools and their task_id/task_ids input keys are renamed, with a one-release deprecated-alias window (owner ruling 2026-10-30 phase 2, tsk-wayward-whistle-exhales)

- **What renames** (phase 1 renamed the prose; this is the machinery following it): every task-prefixed board_* MCP tool. Registry (agentd) surface: `board_create_story`, `board_update_story`, `board_delete_story`, `board_delete_stories`, `board_rearm_story`, `board_pause_story`, `board_resume_story`. External platform MCP (pkg/mcp) surface: those five that live there plus `board_start_story`, `board_start_stories`, `board_story_verdicts`, `board_story_events`. Generic tools (`board_read`, `board_list`, `board_move_stage`, `board_move_stage_bulk`, `board_record_verdict`, `board_heartbeat`, `board_report_throttle`, `board_get`/`board_update_item`/`board_delete`) keep their names. Wire INPUT KEYS follow: `storyId`/`storyIds` are canonical on the registry surface, `story_id`/`story_ids` on the external surface; `shortId` is unchanged.
- **The alias window (binding compatibility contract)**: the old tool names and the old `taskId`/`taskIds`/`task_id`/`task_ids` input spellings resolve as DEPRECATED ALIASES — **accepted through v0.45.x, REMOVED in v0.46.0**. Every answer served under a deprecated spelling carries a deprecation notice as a second content block naming the canonical form (errors included). On the registry surface the aliases are call-time only (tools/list advertises the canonical names; a pinned caller still lands); on the external surface the aliases are registered, `DEPRECATED ALIAS`-described tools (mcp-go resolves by name pre-handler, so the alias must exist as a tool). After v0.46.0 the long-term wire key set is story-form ONLY — story_id/story_ids (external), storyId/storyIds (registry) — decided and documented in the rename PR, never both forever.
- **Storage naming — documented keep, NOT a migration**: the `tasks` and `task_dependencies` tables, `task_id` FKs, `tsk-` short ids, and the board_events action vocabulary (`create_task`, `delete_task`, `task_start`, …) KEEP their task spellings. The DB and REST routes/DTOs beneath are the platform's wire term (the phase-1 note "story (the wire-term is 'task')" names exactly this layer); a schema rename would be migration risk with zero user-facing gain. Inline keep-comment atop `pkg/board/store.go` + a note in `api/migrations/README.md`.
- **The registry drift pins moved in the same commit** (the #1415/0059 same-commit protocol): the parity matrix's agent/external tool columns (board_parity_test.go), the origin plugin's `INJECTED_SESSION_TOOLS` (runtimes/opencode/plugins/llmsafespaces-origin.js, pinned by TestMCPBoard_ManagerInjectionSupply), docs/api/mcp.md's drift-pinned tool table (pkg/repolint's TestDocs_MCPTools_Parity — canonical rows renamed, the ten external alias rows documented), the canary tool floor (net-additive, aliases only), the ToolDescriptionGuidance pins, and the reviewer persona's verdict-channel charter (`pkg/board/persona.go` — the spawned reviewer is taught `board_update_story {storyId, …}`).
- **Frontend components follow the file-name vocabulary**: `TaskCard.tsx`→`StoryCard.tsx`, `TaskDialog.tsx`→`StoryDialog.tsx`, `TaskDrawer.tsx`→`StoryDrawer.tsx`, `TaskDeleteDialog.tsx`→`StoryDeleteDialog.tsx` (+ tests, + the `describeStoryDeleteResult` helper); imports updated. `data-testid`s and the API client's wire-facing method names stay byte-identical (phase 1's identifier freeze holds — the UI vocabulary moved in phase 1, the wire contract does not move here either beyond the MCP keys above). No user-visible string changes.
- Pinned by: `TestBoardStoryAlias_WindowEndToEnd` (call `board_create_task` through the real agentd tools/call → the story IS created on the canonical seam + the notice names `board_create_story` and v0.46.0), `TestBoardStoryRenameAliases_AliasPathE2E` (the external twin, through mcp-go registration + middleware), the legacy-key/canonical-key/normalization families (`TestBoardStoryAlias_*`), and the moved drift pins above.


### Fixed — the SECOND undeletable-trigger live-fire: statement-cache rotation (SQLSTATE 26000) retried on trigger per-id ops (2026-10-30 22:00–22:40, tsk-crystal-flatboat-tramps)

- **The incident**: trigger `5da42f34` ("v04411-release-watch", cron `*/5` with a marker-file inline gate script, **created hours AFTER the #1995 fix shipped**) 500ed on every per-id verb through the v0.44.11 release+rollout window — `fires`/`update` → "failed to fetch trigger", `delete` → "failed to delete trigger" — while LIST read the same row fine, `trigger_create` worked mid-window, and every per-id verb succeeded first-try once the rollout settled (verified live at 22:43–22:47). Root cause, empirically pinned on real PG with the exact live row shape (worklog 1238): when a rollout rotates server-side prepared statements behind pgx's statement cache (pooler recycle / failover-side DEALLOCATE), the next execution of a cached per-id statement fails ONCE with SQLSTATE 26000 `prepared statement "stmtcache_…" does not exist`, and the immediate re-run re-prepares and succeeds. #1995's `isTransientStoreErr` covered TCP-class faults (PG 08/53/57/58 + net.Error) but let the deterministic-LOOKING class 26 through un-retried — a per-(connection, statement) one-shot blip surfaced as the hard 500s (LIST survived on connections whose statement had already been revalidated; the scheduler's own claim-statement burn shows as the 10-second catch-up lag at 22:40:27 shared by two triggers to the microsecond). The row's creation time was a red herring: the failure is condition-dependent (rollout window), not row-shape-dependent — deterministic causes were excluded by store symmetry, live probes, and the benign missing-`tz` in its sourceConfig.
- **The fix**: class 26 joins the retryable set in `isTransientStoreErr` (one switch case + the live-fire rationale) — the existing single 200 ms retry absorbs the one-shot rotation blip on every trigger fetch/update/delete arm. Retry is safe: the statement never executed server-side (no uncertain-outcome hazard; strictly safer than the already-retried connection classes), and a genuinely invalid statement name just fails identically 200 ms later. A sustained rotation storm still 500s — deliberately — but now with the class-26 cause and trigger id logged (#1995's diagnosability arm, exercised on its first second event).
- Pinned by `triggers_stmtcache_test.go` (the exact live row shape — cron `*/5`, no-`tz` sourceConfig, the verbatim marker gate script, `autoDisableAfter` 12: one-shot 26000 → update/disable/delete/fires all retried to 200 with 2 store calls, persistent 26000 → 500 with the logged cause, and the full fires-audited → disabled → deleted round-trip through class-26 blips), the `TestIsTransientStoreErr` classification cases (26000 and wrapped 26000 → transient), and `TestTriggerStatementCacheRotation_Class26IsOneShot` on real PG (warm the cached per-id statement, `DEALLOCATE ALL` server-side, assert the verbatim 26000 error class, assert the immediate re-run heals — on a dedicated session so the suite pool is never poisoned). All handler pins fail on the old classifier (mutation-verified). Live: `update {enabled:false}` → 200 and `delete` → `{"deleted":true}` against the stuck row at 2026-10-31 01:06Z; the every-5-minute poll is silenced.

### Added — bus health: metrics and visibility for the workspace event bus (design 0072 S3, tsk-misty-keystone-rambles)

- **The bus has a health surface**: the ARMED design-0072 workspace event bus (live since v0.44.10) shipped with no observability — silence on the bus was indistinguishable from "nothing happened", a stalled consumer group or a dropped publisher invisible. Before anything else moves onto the bus (S4/S6), every failure shape is now a gauge, a counter, or a log line on the surfaces operators already watch (the agentd admin port :4098/metrics the PodMonitor scrapes + edge-triggered zap logs).
- **The health model (a quiet bus is healthy; silence PLUS a growing backlog is the fault)**: a SILENT PUBLISHER shows as `workspace_agentd_eventbus_last_publish_timestamp_seconds` going stale (alert `time() - ts` while sessions are busy) or `publishes_total{outcome="failed"}` rising (each failure falls back to the direct v1 delivery leg — wake-ups still flow, the counter is the degradation signal); a DEAD consumer group shows as `group_consumers == 0` with `group_lag > 0` (every publish grows the backlog forever); a WEDGED group shows as `group_oldest_pending_idle_seconds ≥ 300` — entries delivered but sat un-acked through five reclaim sweeps (names persist after pod death, so the NAME count lies; the pending IDLE is the truth). `group_stalled` is the derived 0/1, edge-logged (`event bus: consumer group STALLED` / `recovered`) exactly on transition — never per tick.
- **The seams (`pkg/eventbus`, metrics-agnostic by the sessionstate precedent)**: `RedisBus.Health(ctx)` snapshots the stream (length, newest entry's publish time) and every group (consumers, pending, computed lag, oldest pending idle, max delivery attempts) — parsed through the GENERIC `Do` reply because go-redis v8's structured `XInfoGroups` hard-requires the Redis 6 shape and errors on the entries-read/lag fields Redis 7+/Valkey/miniredis return, and lag is COMPUTED (exclusive-range XRANGE pages after the group's cursor, capped at 10k) because XINFO's lag field means different things across servers and mocks. `ConsumeOptions.OnDelivery` observes every dispatch outcome (delivered / filtered / poison / handler_error / ack_error, with the durable attempt count); `SetPublishObserver` observes every publish outcome. Observe-only: no delivery-path behavior changed anywhere.
- **The surface (`cmd/workspace-agentd/eventbus_metrics.go`)**: counters `workspace_agentd_eventbus_{publishes,deliveries,redeliveries}_total` (publishes by topic family + outcome; deliveries per group by outcome; redeliveries per group) and gauges `…_{stream_entries,last_publish_timestamp_seconds,group_lag,group_pending,group_consumers,group_oldest_pending_idle_seconds,group_stalled}` — collected every 30s (first snapshot at startup) by the health loop wired in BOTH pod topologies alongside the notifier/lease consumer groups; probe failures (Redis unreachable) log at a bounded cadence and the gauges hold their last values — staleness is itself the signal.
- Pinned by: `pkg/eventbus/health_test.go` (the dead-group backlog, the wedged-group pending idle via a deterministic miniredis clock jump — no sleeps, the lag cap, the per-group fan-out view, and both observer seams across success/validation/transport and all five delivery outcomes) and `cmd/workspace-agentd/eventbus_metrics_test.go` (counter arithmetic, the full stall-classifier table including the healthy false-positive guards, and the collector over a real bus: stalled→one WARN→recover→Info, wedged-with-live-name→reason `pending_idle_past_reclaim`, the silent-publisher timestamp, probe-failure log bounding). Health model + triage + four starter PromQL alerts documented in `docs/operator/monitoring.md`.
### Fixed — board payload auto-delete never worked in sidecar mode; payloads move to the /exchange dir (design 0070 §2.4a, tsk-jasper-vignette-hovers)

- **The bug (live since the 0070 cutover)**: every board file-payload call (`board_create_story`/`board_create_epic`/`board_update_story`/`board_update_epic`/`board_import_plan`/`board_set_config` + `board_validate_file`) in a sidecar-mode workspace returned `cleanup_warning: the call succeeded but its payload file could not be deleted: … read-only file system` — agents had to `rm` payload files by hand, every call. Root cause: the cleanup hook's `os.Remove` runs in the agentd SIDECAR, whose `/workspace` mount is `ReadOnly: true` by design (the design 0055 M2 integrity control — the sidecar must not mutate user workspace files), and the one RW PVC mount it had (`/platform`) is uid-2000-exclusive: the runtime container's write tool cannot create files there either. **No path was both runtime-writable and sidecar-deletable** — the "the file auto-deletes on success" contract was architecturally unsatisfiable as implemented. Single-container mode worked by accident (one container holds both roles), which is why the cutover's tests never fired.
- **The fix — the `exchange/` PVC subPath, dual-rw by design**: mounted RW in the RUNTIME container at `/exchange` (the agent's write tool puts payload files there) and RW in the agentd SIDECAR (the cleanup hook unlinks consumed files through the same mount) in BOTH pod modes; created by the existing platform init containers (`init-fs --exchange-subpath=create|skip|only`, the `platform/` discipline — sidecar mode's uid-2000 platform-dirs init owns it, single-container's platform-init creates it) with **mode 0770 shared group, not sticky**: an unlink's permission comes from the parent dir's group-write bit, so a sticky bit would block exactly the cross-uid delete the dir exists for; group rwx under the pod's shared gid 1000 is the US-4b `rt/` precedent. The sidecar's `/workspace` mount **stays ReadOnly** — a purpose-scoped carve-out (short-lived payload files only; the sidecar deletes only files it consumed, path-anchored), not a weakening of the M2 control (pinned). Cross-uid tolerant on mode-flipped PVCs (no chmod when the group bits are already right — the other uid's init owns the dir; repair only when actually wrong; a planted non-directory fails into `Init:Error`).
- **Anchoring + compat**: relative board payload paths now resolve against `/exchange` (absolute paths pass through) and sit DIRECTLY there — the FLAT contract (AI review r1): the write tool creates subdirectories without the cross-uid group-write bit, so a nested payload file could be read but never auto-deleted; nested exchange paths are REFUSED at read time (the choke point the CRUD resolver and board_validate_file share) with the flat-contract message, and the motivating live failure itself shipped a nested path. All MCP tool descriptions and the design-0070 docs say payloads live flat under the exchange dir. **Compat window (read + pointed warning, one release)**: absolute `/workspace/…` payload paths remain readable for existing scripts, and a failed delete there warns mode-honestly (the sidecar form asserts the never-deletable read-only truth; the single-container form calls it transient) with a pointer AT the exchange dir; the not-found hint names the exchange dir. Single-container behavior is unchanged (its payload delete always worked; `/exchange` mounts there too so the contract is mode-uniform).
- Pins: `TestExchangeSubPath_SidecarTopology` / `_SingleContainer` / `_SidecarWorkloadMountsReadOnlyGuard` (pod spec — born RED on the pre-fix controller; the guard is an explicit subPath allowlist failing anything new, review r1 finding 1), `TestBoardFileParams_ExchangeDelete_NoWarning` (the sidecar-shaped delete through the exchange-anchored path, no warning), `TestBoardFileParams_FlatContract` (the nested refusal, relative + absolute + validate-file), `TestBoardFileParams_LegacyWarningIsModeHonest` (both topology rationales), `TestInitFS_ExchangeSubPath_*` (creation mode, cross-uid ctime tolerance, exact-mode repair incl. planted 0777/1777 + sticky, planted-file/symlink refusal, flag-value validation), and `local/exchange-dir-e2e.sh` (the kind-layer DUAL-UID execution: runtime uid-1000 create → real board_create_task through the sidecar's user mux → file deleted, no warning; nested refusal; mode row) structure-pinned by `local/exchange_dir_script_test.go`; anchor/anchoring pins re-pointed; seven mutations verified RED.

## [0.44.11] - 2026-10-30

### Added — "How the sprint board works": a help drawer on the board (owner ruling 2026-10-30, tsk-glassy-shovel-feels)

- **Two entry points, one drawer**: the board toolbar carries a HelpCircle icon affordance (accessible name "Learn more: how the sprint board works") and the empty-board first-run state ("No boards yet.") carries a text entry point beside *Create your first project* — both open `BoardHelpDrawer`, a right-side static-prose drawer (the app's existing Radix side-drawer pattern: Escape closes, title/description wired, close button). Static TSX copy, no data dependency — the learn-more moment exists before the first project does.
- **The copy teaches the board to a first-time user in five sections**: (1) *What it is* — stories as units of work with acceptance criteria, the Backlog → In Progress → In Review → Done flow, workers that pick stories up on their own, and a review pass that checks every criterion before Done; (2) *The recommended workflow* — six numbered steps (project + outcome-describing epic; one-sitting stories with CHECKable criteria; descriptions written for a reader with no memory of the conversation; let stories run; read the audit timeline; Done = every criterion verified with evidence); (3) *Writing good acceptance criteria* — "improve performance" (uncheckable) vs "the p95 query time is under 200ms, shown in the benchmark output" (checkable), criteria as the contract between you, the worker, and the reviewer; (4) *Worked examples* — six compact cards (writing code, research, creative writing, data analytics, data post-processing, batch content operations), each a story title + 2-3 criteria + what the evidence looks like; (5) *When not to use the board* — quick questions belong in a direct conversation; the board pays off when work has a definition of done and benefits from an independent review pass.
- **Infra-neutral by construction (binding owner rule)**: every example names ARTIFACTS and VERIFICATION OUTCOMES — "the suite passes", "the diff", "the report", "the cleaned dataset plus the reconciliation table" — never tooling or vendors, so the help reads usable whatever stack the workspace runs on; pinned by a test that scans the drawer's rendered text against a vendor blocklist (GitHub/GitLab/Actions/Jenkins/CircleCI/Jira/Slack/Notion/Excel/Google/OpenAI/Copilot).
- **Vocabulary**: the drawer speaks in *stories*/*sprint board* (the task→story rename lane's vocabulary — it never says "task board", pinned by a case-insensitive test on the whole drawer) so it lands in either order with the rename.
- Pinned by `BoardPage.helpdrawer.test.tsx` (7 tests): the toolbar affordance renders with its accessible label; the empty-state entry point renders and opens the same drawer; the drawer opens/closes via Escape and the Close button; all five section headings present, all six example cards present with their use-case labels TEXT-pinned; the vocabulary and infra-neutrality pins. Plus the real-browser tier (`frontend/tests/e2e/board.spec.ts`, "2026-10-30 help drawer", 4 tests): the drawer must actually RENDER visible in a real browser (portal/z-index/overlay layout) from both entry points — seeded board and the empty-board first run — Escape/Close must RELEASE the board underneath (search takes a click+type and filters — no overlay trap), and the icon affordance plus the drawer's width-clamped geometry hold at a 375px mobile viewport.
### Changed — the Task Board is the Sprint Board; tasks are stories in every human-facing surface (owner ruling 2026-10-30, tsk-orient-lantern-speeds)

- **PRESENTATION-LAYER rename, wire untouched**: "Rename the task board to sprint board. And rename tasks to stories/story. Task conflicts too easily with other features such as subtasks for opencode." Every user-visible surface now reads Sprint Board / story / stories — the board page h1 and the Sidebar nav ("Sprint Board"), the swimlane + epic-picker + drawer "New story" buttons, "Story <title>" create/edit dialog (placeholder "Story title"), "Edit story" / "Delete story" affordances, the card tooltips ("Story details…", "Story start (task_start)…"), the epic-delete cascade notices ("2 stories cascaded"), the audit-timeline action labels ("story created/updated/deleted/paused/resumed"), the search aria-label, the FAILED-filter and dependency/delete-dialog copy, and the BOARD_GUARD_MESSAGES 409 hints ("The story holds a live worker claim…", "A story cannot depend on itself…"). IDENTIFIERS ARE BYTE-IDENTICAL: the tasks table, `tsk-` short ids, REST paths (`/me/tasks`), SDK methods, MCP tool names, and every `data-testid` keep their `task` spellings — the pending_input flag-not-stage precedent (the UI vocabulary moves, the wire contract doesn't). Stage names, "Acceptance criteria", and epic/project vocabulary are unchanged. The board suites are re-pinned to the new labels (a new vocabulary pin asserts the "Sprint Board" heading, the "New story" button text/title, and that "New task" never renders; delete-flow menuitems, e2e board specs, and the Settings absence pin follow).
- **MCP tool descriptions in BOTH catalogs are story-first** (agents are exactly the audience that trips on task-vs-subagent-task): the agentd manager+worker catalog (`board_list` "List EVERY story (the wire/API term is 'task')…", `board_create_task` "Create one story…", `board_read` "Read ONE Sprint Board story — your claimed story's full worker view", the config pair "the Sprint Board's configuration", the dependency pair "story→story", bulk/plan/pause/rearm/delete prose) and the external platform projection in `pkg/mcp/board_tools.go` — with the wire-term note written once per surface ("story (the wire/API term is 'task')"), never at every mention; parameter NAMES stay `taskId`/`task_ids`. The heartbeat description's recovery line now reads "re-read it with board_read" and its ToolDescriptionGuidance drift pin moved in the same commit (the #1415/0059 class).
- **OpenAPI + SDK doc-comments, prose only**: the board tag description is "Sprint Board (formerly task board) — projects, epics, stories (the wire/API term is 'task')…", board summaries/descriptions/schema prose read story-first, and the Go/TypeScript/Python/Java SDK doc-comments carry the one-time note — zero path/operationId/field renames (`sdks validate` + router/schema parity green prove the wire untouched). `docs/api/mcp.md` retitles its section "Sprint Board (design 0067)" with the "formerly the Task Board" discoverability line and story-first tool-table prose.

## [0.44.10] - 2026-10-30

### Added — the workspace event bus is ARMED for production: controller flags + sidecar env + helm values (design 0072 rollout wiring, tsk-weathered-urn-ambles)

- **The bus ships dormant no more**: two controller flags — `--workspace-eventbus-addr` (host:port or a credentialess `redis://` URL) and `--workspace-eventbus-password-secret` (`NAME:KEY` of an existing secret, e.g. `llmsafespaces-credentials:redis-password`) — compose into the agentd process in BOTH pod topologies (the #1332 both-modes convention): the MAIN container in single-container mode (the helm default, where the notifier + bus consumers run) and the sidecar container in sidecar mode — whose process now runs the SAME notifier + consumer wiring as the single-container boot path (`wireSidecarNotifierBus`, which also closes the latent 0071 gap of a sidecar serving the MCP subscription surface without its delivery engine). `AGENTD_EVENTBUS_ADDR` rides as a plain value; `AGENTD_EVENTBUS_PASSWORD` as a secretKeyRef — credentials never enter a pod spec, and the credentialess invariant is ENFORCED, not documented: the controller refuses any userinfo-bearing address at boot (and the helm chart refuses it at render) — an operator reflexively passing `redis://:password@host` gets a refusal naming the secret flag, never a leaked password in pod specs or controller logs. Unset (the default) renders no eventbus env at all: the exact pre-0072 dormant posture. Boot validation also refuses a malformed `NAME:KEY` or a secret with no address (an address with no secret is legal: an authless Redis, logged); the helm chart carries the install-time twin (`controller.workspaceEventbusPasswordSecret` without `controller.workspaceEventbusAddr` refuses to render).
- **agentd's password leg**: `AGENTD_EVENTBUS_PASSWORD` composes onto host:port redis options only when the parsed options carry no credentials of their own (a credentialed URL keeps what it embedded — and now WARNS on the both-set smell instead of winning silently); pinned over an authed miniredis — the right password wires the bus, a wrong one disables to nil (never a half-authed client). The credential never reaches workspace-visible env on ANY path (review round 3's cross-tenant fix): sidecar mode strips both bus vars from the uid-1000 supervisor container (the #887 D5.1 admin-token precedent — the supervisor seeds opencode's spawn env from `os.Environ()`, and the password is the DEPLOYMENT-WIDE bus Redis credential with cross-workspace reach), and the spawn seam (`scrubAdminEnv`, every `buildEnvFrom` path) scrubs it for single-container mode, where agentd's own env legitimately holds it but no tool child may `printenv` it. The intended production values (the talos-ops-prod bump is a SEPARATE follow-up, not this change): the `llmsafespaces-valkey` svc address plus the platform credentials secret's `redis-password` key the API already uses.
- Pinned by: the agentd password-composition + both-set-warn pins and the sidecar wiring parity pins (armed-from-env / nil-bus-when-unarmed); the sidecar AND main-container env pins in the controller (composed / addr-only / absent-when-unconfigured — the main-container leg at the full buildPod level) plus the sidecar-mode SUPERVISOR-EXCLUSION pin (armed bus + sidecar enabled → the uid-1000 supervisor carries NEITHER bus var, the sidecar carries both) and the spawn-seam scrub pin (the bus password never rides the opencode spawn env on any buildEnvFrom path); the flag-surface pins (parse-into-returned-struct via the `Into` seam — the #1548 orphaning posture — plus defaults-dormant); the `parseEventbusWiring` boot-validation table (dormant / authless-legal / NAME:KEY split / credentialess-refusals / four malformed refusals); 5 helm render pins (both flags verbatim, addr-only, absent-by-default, secret-without-addr fails, credentialed addr fails); and the ARMED-posture envtest — a real apiserver through `SetupControllers` → reconciled pod → both env vars in their exact shapes, in its own package (controller-runtime's controller-name registry is process-global) with its explicit CI step.


### Fixed — the 2026-10-29 synchronize-drop window mapped to GitHub, and the #1844 run-watchdog upgraded to catch it (tsk-shaded-sturgeon-ambles)

- **The window, mapped with evidence (not a shrug)**: 2026-10-29 19:28–21:25Z, FIVE heads across #1983/#1984 got zero `pull_request`-event runs (`616f8b9c`, `882398c3`, `6437426f`, `3353d878` — recovered by manual CI dispatches — and `c455f193`, never recovered at all), while `issue_comment`, `schedule`, `workflow_dispatch`, and one `pull_request.opened` (#1985, 21:23:49) delivered normally in the same minutes, and merge-of-main synchronizes at 21:46/21:47 fired instantly. Event-type-scoped GitHub-side loss of `pull_request.synchronize` — the #1844 class, now with a full evidence register in **`docs/automation/ci-event-delivery.md`** (per-head run tables, the config clearance, the live probe, the residual asks, and a zero-checks playbook). The task record's fourth incident is corrected in the register: #1986's round-1 head `87df47c7` fired all four workflows in 23s — the "No CI exists on this head" quote belongs to #1983 round-2 (20:06:50Z reviewer comment).
- **Our config is cleared by construction AND by live probe**: no `paths:` filter exists on any of the four PR-triggered workflows; base-branch filters matched; pr-review.yml has no `workflow_run`/`issue_comment` trigger indirection; and concurrency `cancel-in-progress` groups produce CANCELLED-VISIBLE runs, never absence — proven live (probe PR #1991: a superseded head carries four `conclusion=cancelled` runs; the dropped heads carried zero). The decisive shape: four independent `on:` blocks produced zero runs on each dark head while the same workflow files ran on `workflow_dispatch` in the same minutes — a lost event, not a config fault.
- **The dead-man's check landed as an UPGRADE of run-watchdog (not deferred)**: threshold 15→**10 minutes** (healthy synchronize→check-run latency measured 5–50s across the probe and tonight's healthy controls; #1983's final head sat dark 42 minutes — inside any delivered sweep's catch with a 10-min trigger age), and a new **`issue_comment: [created]` trigger** — the out-of-band lane that demonstrably delivered through the drop window (AI Commands ran at 19:31/20:30×2/21:24 while synchronize was lost), so every PR comment now buys a full sweep at exactly the moments a human is looking at a possibly-dark PR. Recursion-safe: fault comments posted with GITHUB_TOKEN do not re-trigger `issue_comment` workflows. Pinned by `TestRunWatchdogTriggerSurfacePinned` (trigger surface, threshold literal, cron).
- **What is GitHub's is documented with the mitigation chosen**: the Actions-side delivery record for the window (owner-only webhook/audit trail — the repo PAT reads 403/404), a support-ticket ask reconciling `pull_request.synchronize` deliveries 19:25–21:45Z against run creations, and a second ask for measured **scheduled-event scarcity** (Run Watchdog's `*/10` cron yields 5–15 runs/day of 144 nominal ticks, 2026-10-23→30 — the starvation that let five dark heads pass between the 19:39 and 23:34 sweeps). In-band detection stays best-effort against an event-delivery fault by nature; the register states this honestly.

### Fixed — trigger delete/update 500s on a live-listed trigger: transient store faults now retried, logged, and correctly classified (2026-10-30 live-fire, tsk-swarthy-bloom-triumphs)

- **The incident**: trigger `7df2f7d4` ("release-v0449-watch", cron `*/3` with a never-proceed inline gate script) became undeletable and undisablable for 8 minutes during the v0.44.9 rollout — `DELETE` → 500 "failed to delete trigger" (×3), `PUT {enabled:false}` → 500 "failed to fetch trigger" (×2) — while `LIST` read the same row fine and both verbs succeeded again after the window. Root cause: a transient connection-class store fault (the scheduler's own fire cadence shows catch-up lag across the exact window); the CODE defects were that the 500 arms discarded the underlying error entirely (zero diagnostic trace — no logger on the handler), retried nothing (one blip = a hard 500 to the agent caller), and mapped client-canceled contexts into the same 500s. Deterministic row-shape causes were excluded by audit (no cache layer, no soft-delete, same owner-scoped predicates and row scanner as list) and by a real-PG pin that delete-with-fire-history is a plain CASCADE round-trip.
- **Diagnosability**: `TriggersHandler.SetLogger` (deferred injection, nil-safe — the pod-bootstrap precedent), wired for user+org in app.go; EVERY generic 500 arm on the trigger surface now logs the underlying error with verb + trigger/owner fields + the error's concrete type — the incident arms (fetch/get/update/delete/list_fires) and, per review r1, the previously-silent remainder: create, create-webhook + its encrypt arm, the workflow-mapping fetch (UPDATE-reachable via every mapping-touching patch), quota setting/count, target-workspace resolve/check/authorize (create + update), and rotate's encrypt + secret-write arms. The two remaining raw 500s ("cross-workspace targeting is not configured", "encryption provider not configured") are nil-capability config answers with no underlying error to swallow.
- **Transient resilience**: one bounded retry (200 ms, request-context-yielding) on connection-class faults only — PG classes 08/53/57/58 plus wrapped `net.Error` (the admin/crash-shutdown family a rolling deploy produces); deterministic SQL faults and context cancellations are deliberately not retried. Applied to the shared trigger fetch (update/get/listFires/rotate), the workflow-mapping fetch (UPDATE-reachable), the store update (single atomic patch statement — idempotent re-apply), and delete with **idempotent-complete semantics**: when an uncertain transient first attempt is followed by a retry that finds the row gone, the answer is 200 `{"deleted":true}` (the goal state holds), never the 404-after-500 "undeletable" trap; a plain first-attempt miss stays 404. Create/insert arms are logged but deliberately not retried (an insert is not idempotent — a retry after an uncertain commit would surface the duplicate-key 23505, not the original fault).
- **Client-canceled classification**: `context.Canceled` with a done request context now answers 499 (client closed request) with an Info-level CLIENT-event log line — per review r1, never an Error-level "fault behind a 5xx" for a client cancel — and genuine server-fault message strings are unchanged (wire-compat).
- **Pins**: handler-level (CI-runnable) — transient-once retried to 200 across all five surfaces, persistent transient → 500 with the underlying error + fields captured in the log, deterministic fault not retried, client-cancel → 499 (with the Info client-event log pinned — no Error line), delete transient-then-gone → 200 + Warn, plain miss → 404, the mapping-patch workflow fetch (transient retried to 200 / persistent 500 + logged cause) and the create arm (persistent → 500 + logged cause, no retry), and the full round-trip (fires visible → disable → delete → gone) over a trigger with fire history; store-level — `TestTriggerDelete_WithFireHistory_CascadeRoundTrip` on real PG recreates the exact repro shape (cron `*/3` + never-proceed gate script + skipped fires) and proves the FK cascade lets delete-with-history through.
- **Deferred (proposal in the PR, owner call)**: the immortal-skipped-tick litter question — `autoDisableAfter` counts failures only, so an all-skipped healthy poller ticks forever BY DESIGN (that is the #1812 feature). Proposal: surface `consecutiveSkips`/`lastProceededAt` in `trigger_list` (pure observability) first; an opt-in `autoParkAfterSkips` threshold only if real litter accumulates. The incident's own litter is moot — the live trigger is disabled and preserved as the repro row.

## [0.44.9] - 2026-10-30

### Added — gate-script worked patterns: a source doc shipped in the agentd image, materialized at boot, pointed at by the tool description (owner ruling 2026-10-29, tsk-arctic-wardrobe-verifies)

- **The first real inline-gate trigger took four attempts, and every failure was the script's EXTERNAL contract, not the #1812 machinery**: the anon GitHub API returns `review_decision: null` unauthenticated (the truth is `GET /pulls/{n}/reviews`, last element's `state` + `submitted_at`), states are lowercase, `urlopen` THROWS `HTTPError` on 304 when ETags are opted into, and a saved ETag can pin stale CDN content permanently (a verdict becomes invisible). The settled delivery: agents need worked patterns, LAZILY, without prompt bloat.
- **`docs/automation/gate-script-patterns.md`** is the source of truth — the canonical forms the live-fire validated: normalized external polling (never compare against invented constants; the GitHub-anon contract verbatim; the shared per-IP 60/h anon budget with the `calls-per-fire × fires-per-hour ≤ ~40` cadence rule), conditional requests (304 arrives as `HTTPError`, catch `e.code == 304` as the no-change path; for CDN-fronted anon APIs plain fetches + marker dedup beat ETag diffing), the marker-file signature idiom for state dedup across fires (fires have NO memory; signature-compare-skip prevents condition-true spam), the failure-posture choice (unhandled exceptions fail closed and count toward auto-disable; catch-all → return the chosen verdict — `proceed=false` quiet, the common poller case, or `proceed=true` fail-open — with the choice stated in the handler), and self-contained action prompts (the LLM leg is a fresh context: exact relay text, exact destination). A full worked example — the PR-review watcher itself — composes all five.
- **Delivery is the agentd image** (rebuilt every release, already in every pod, carrying the MCP tools whose descriptions point at the doc — one release unit, zero cross-component coordination): the doc is `go:embed`ded into the agentd binary (a byte-identical copy at `cmd/workspace-agentd/gate_script_patterns.md`, drift-pinned equal to the source — `go:embed` cannot reach outside the package dir), and the `init-fs` boot phase materializes it idempotently to `/sandbox-runtime/docs/gate-script-patterns.md` (identical file untouched — stable mtime; stale or absent file rewritten atomically; best-effort by design: a failed copy logs loudly but never blocks boot). Boot-time copy on purpose — init-fs runs before any app container, so the doc precedes the first agent session; this CREATES the platform→pod file rail properly (Runtime Base was the wrong layer, the Image Factory adds ceremony, MCP resources are not universally surfaced — files are).
- **Discovery is a pointer, not content**: `trigger_create`'s trivial worked example is REPLACED in all three description sites (the agentd MCP catalog, the api-side `pkg/mcp` surface, and the trigger-body schema blurb) by one line — worked gate-script patterns (external polling, conditional requests, state dedup across fires, failure postures, self-contained action prompts) live at `/sandbox-runtime/docs/gate-script-patterns.md`. Net-smaller on every site (−59, −15, and −25 chars respectively, decoded description strings): the depth moves out of the prompt and into the lazy read. Drift pins in BOTH catalog tests hold the pointer (the #1415/0059 class — this surface has lost description text silently before) plus a NotContains pin that the in-description example stays gone; the existing posture-sentence pins pass unchanged; the materialization is pinned end-to-end by the init-fs subprocess suite (fresh boot, idempotent re-run) and the embed's content pins name every live-fire trap.

### Changed — stagePersonas is stage → ROLE reference, full-stack, ZERO migration: no custom behavior definitions in the board layer (owner ruling 2026-10-29, tsk-spurious-auction-triumphs)

- **Owner rulings (verbatim): "Board stages should ONLY ever have roles configured, there is no custom definition in the board itself. ROLES are the way to define behavior for board stages." / "We do not need migration, we have never created any personas ever."** Supersedes #1980's compat posture at the model layer: the board stops being a persona-definition surface entirely. It REFERENCES platform agent roles; behavior definition (model, tools, system prompt — including the reviewer's verdict-channel charter) lives in the agent-roles system, nowhere else.
- **The data model collapses to role references**: `stagePersonas: {"in_progress": "<roleId|slug>", …}` — the bare string is the canonical value; the `{roleId}` object remains decodable but carries nothing else. `PersonaConfig.name` and `PersonaConfig.instructions` are gone from the board layer — no decode, no encode, no wire presence (openapi re-specced to the oneOf; the frontend types drop the dead fields). A stored non-role shape fails set loud and never decodes (400).
- **ZERO migration machinery (owner ruling)**: no compat decode of legacy shapes, no lazy name→role resolution, no backfill — #1980's `migratePersonaRoleRefs`/`MigratePersonaRoles` code paths and the suites that pinned them are DELETED. The set-path role-reference validation (id or slug against the available set, `validatePersonaRoleRefs`) stays: a mismatch refuses, a role-blind deployment refuses role-bearing sets.
- **The default-reviewer composition moves INTO the reviewer role**: the platform SEEDS a built-in `reviewer` agent role (platform scope, idempotent at startup when the slug is absent) carrying the default-reviewer verdict-channel prose (board_record_verdict, the criteria walk, the Done guard) VERBATIM as its system prompt — role seeding, never a persona migration. The default reviewer (`DefaultReviewerPersona`, the slug reference) resolves to a role deterministically; at spawn, slug references canonicalize to the role's id on the dispatch and an UNRESOLVABLE reference (deleted role, blind directory, read failure) degrades to persona-less — the transition lands byte-identical to pre-persona, never a role-less reviewer, warn-logged with the stored ref still visible in the config view until the re-arm heals. An org/user overriding the reviewer points `in_review` at their own role.
- **The spawner dispatches persona'd stages only via `spec["agent"] = <role>`** (the opencode agentID seam): the role's model/tools/system-prompt are the single source of truth; the charter names the role but composes NO behavior (the verdict-channel contract rides the role's system prompt); no name/instructions reach the dispatch. Persona-less stages dispatch with no agent key — byte-identical to pre-persona.
- **The role actually reaches the spawned worker (review round 2, PR #1990 F1 — the A8 seam, end-to-end)**: opencode NEVER errors on an unknown `agentID` — it silently falls back to the `build` agent (NODE-EXECUTE-CONTRACT §A8, validated probe), so a role reference alone would run every persona'd spawn behavior-less while appearing successful. Two halves close the trap. MATERIALIZATION: the pod-bootstrap response now carries the workspace's addressable agent-role vocabulary (platform scope + the workspace's org — the same composition the board role directory serves; `SetAgentRoleReader` on the handler, wired in app.go), the agentd bootstrap subcommand stages it verbatim to `/sandbox-runtime/agent-roles.json` (tmpfs, the admin-prompt lifecycle; env-relocatable `LLMSAFESPACES_AGENT_ROLES_PATH` for sidecar splits), and the opencode ConfigWriter materializes each entry as a NAMED agent (`agent.<roleID>` — prompt/model/mode/tools from the role, sibling fields of a pre-existing entry preserved; freshness = next pod boot, the admin-prompt contract). PRE-VALIDATION: agentd's agent-node executor resolves opencode's live registry (`GET /agent`, cached per password) BEFORE the session create and rejects an unknown agent name with `agent_not_found` in the 200 envelope instead of letting opencode swallow it; the board spawner reads that code and degrades ONCE to the persona-less dispatch (fresh `-np` RunID — #1957's mux drops re-used charter keys; one-shot by construction; warn-logged, stored ref still visible, next bootstrap heals). Other error codes (`agent_list_failed` included) keep the fail-by-lease contract — transient outages never silently downgrade a worker. Pinned by: the spawner degrade suite (persona-less re-dispatch, one-shot, other-codes-fail), the A8 agent-node suite (unknown rejects, known dispatches on it, empty skips the gate, list-failure fails loud, cache-per-password), the full-chain materialization test (bootstrap JSON → named agents in the rendered config; ids only, no slug aliases), the ConfigWriter role suite, the pod-bootstrap composition suite (platform+org, org-failure non-fatal, unwired omitted), and the app-level reader-wired guard.
- **Advisory parity and comment truths (review round 2, F2/F3 + missing tests)**: `board_validate_file`'s set_config semantic check now trim-rejects a whitespace-only BARE-string role reference (the schema's `minLength` cannot see whitespace — admission is identical to the platform decoder on both shapes); the reviewer-role seed comment states the real idempotence rule (a PLATFORM-scope namesake suppresses; an org-scoped one does not — org roles are invisible to boards outside that org); the spawner and RoleDirectory comments describe the role-only world (no DefaultReviewerPersona instructions, no legacy decode). The user-tier twin of the stored-legacy-shape drift pin lands (`board_config_defaults` — the decode path is shared but the belts are separate).
- **Docs/pins**: MCP `board_get_config`/`board_set_config` descriptions and `board_validate_file`'s set_config schema (rule renamed `persona-role-ref`) state role-only admission; pkg/board suites re-pinned (role-ref admission, the legacy shape a must-REJECT, degradation arms); frontend pins re-based to the role-only wire (the editor round-1 suppression guards carry over — the unpicked draft row is the only role-less form left anywhere).

### Changed — the persona editor is ROLE-ONLY: one select per stage, every other authoring affordance removed (owner ruling 2026-10-29, tsk-pallid-pivot-wiggles)

- **Owner rulings (verbatim): round 1 — "We don't need backwards compatibility because we never created any personas." Round 2 (stronger, supersedes) — "We can remove any editor feature for the DX. It's not role-first, it's role-ONLY."** The v0.44.8 editor's empty state steered toward the deprecated shape: an absent persona override map rendered per-stage cards defaulting the role Select to "No role (legacy name + instructions)" with the free-form name input + instructions textarea as the primary affordance. The editor now offers exactly ONE authoring surface per stage: the role select + Remove (both tiers).
- **Removed from the DOM, not deprecated**: the `PERSONA_NO_ROLE` option, the free-form name input, and the instructions-override textarea (instructions are not an editor surface anymore — the backend's default-reviewer composition and the stored-shape decode are the only writers/readers of them; the editor never shows them). The per-row role note folds into one section-level hint. "Add persona" opens the role picker directly (the `ui/Select` wrapper gains an optional `placeholder` — Radix's own `value === ""` seam — "Pick a role…" on an unpicked row).
- **The drop-on-save rule**: an entry with no role reference is not a persona — `persistablePersonaMap` (applied at both tiers' save bodies) drops added-but-unpicked rows AND stored legacy `{name, instructions}` shapes from the outgoing map; entries carrying a roleId ride VERBATIM (name/instructions included — the wire shape is untouched, and the REPLACE-never-wipes-a-stored-map protection holds for every persistable persona). A stored legacy entry renders as an unpicked picker — no legacy editing lane remains.
- **Backend untouched**: stored `{name, instructions}` / `{roleId, instructions}` shapes still decode and ride wire, the default-reviewer composition (role + charter-prose override) is server-side and unchanged, the set-path RoleID validation is unchanged — no migration, no wire/schema change. The suppression warning's one-click import still adds the reviewer ROLE persona (roleId-first; the no-reviewer-role fallback lands as an unpicked picker row — no roleId, so it persists only once a role is picked, and the warning stays up until then).
- **Review round 1 (PR #1988, findings F1–F3 — one root cause, fixed)**: the suppression warning, the import's dismissal, and the empty-map note read the RAW draft map while the save bodies persist the role-filtered `persistablePersonaMap` — three paths let an explicit save silently suppress the in_review persona with the warning masked (a stored legacy `in_review` entry with the composition live; the no-reviewer-role import; an all-role-less draft hiding the opt-out note). All three guards now read the PERSISTABLE map — exactly what the save sends: a role-less in_review entry (stored legacy shape, unpicked added row, or import fallback) can no longer mask the suppression the warning exists to catch; an import that lands role-less KEEPS the warning up until a role is actually picked; an all-role-less explicit draft renders the empty-map note describing the `{}` the save materializes. The stale "display continuity" comment (there is no legacy lane to display the fallback in) is corrected. New pins: the three guard paths at both tiers (composition-live legacy entry fires the warning AND the save really sends `{}`; no-reviewer-role import keeps the warning until a pick, then saves the picked role; the all-role-less note), plus the unresolvable-roleId ride (renders as its own select option, persists verbatim — behavior preserved from main, previously unpinned). Full frontend suite 2576/2576 green, tsc clean, eslint 0 errors.
- **Tests re-pinned** to the role-only shape: the persona section carries NO text inputs of any kind (`input, textarea` count zero), Add-persona = picker (unpicked rows never persist, both tiers), role-bearing stored maps carry back verbatim (including stored instructions overrides), and the reviewer-import pin holds roleId + prose on the wire with no name input or textarea rendered. Full frontend suite 2571/2571 green, tsc clean, eslint 0 errors.


### Fixed — board-worker spawns return identity immediately; the charter delivery is detached (the 2026-10-29 post-0.44.8 live-fire)

- **The incident**: two 0.44.8 board workers claimed tasks and ran as anonymous orphans — no `assignee_session` on their rows (no card link, no busy indicator), no Workers-folder classification, the lease ladder blind to them. Root cause: BOTH identity stamps (assignee + the session_origins worker mark) were gated on the spawner's return, the spawner's executor carries a 15-minute client timeout, and agentd's agent-node handler blocked on opencode's message endpoint — which answers at TURN COMPLETION. First turns over 15 minutes = client timeout = both stamps silently skipped with a fully-working session alive server-side. Never deterministic (short first turns stamped fine, every suite green) — tonight's two long-first-turn workers exposed it.
- **The fix (agentd, board-worker NodeID only)**: after the session create, the charter message dispatches in a DETACHED goroutine (`dispatchAgentMessageDetached`: background context with a 2h bound, the same #1327 dedupe key so a re-drive upserts the same transcript message, failures log and lease-lapse heals exactly as before) and the endpoint answers IMMEDIATELY with the session id — identity is never hostage to turn completion. Real DAG agent nodes keep the blocking contract (their results feed the graph). Pinned three ways over a parked fake opencode: the spawn returns identity in <2s while the turn runs (mutation-verified RED — the disabled arm deadlocks on the parked leg, the incident's exact shape), a non-board agent node still blocks, and a failing delivery never rewrites the spawn's outcome.
## [0.44.8] - 2026-10-29

### Added — the board's session refs click straight through to the session (owner ruling 2026-10-29, tsk-teal-vocalist-orders)

- **Owner ruling (verbatim): "Please add a task for adding a link/ref to sessions so from the board task info cards we can click straight through to the session. And via api mcp sdk we can look up the session ref if we need to fetch it."** The task drawer's Claim/lease assignee and the task card's assignee area are now React Router links to `/chat/{workspaceId}/{sessionId}` — the same target as clicking the session in the sidebar; the drawer (the declutter ruling's ids popup) additionally renders the #1959 IMPLEMENTER identity as a second link (during review the assignee is the reviewer — the implementer names the session that did the work). The read edge already serves the #1922 phrase form, so the display text IS the short 3-word id and the route segment in one value; the cold-window degrade (raw harness id + `assignee_session_deprecated`/`implementer_session_deprecated`) still links — never a broken href (`data-deprecated` marked), and an archived/deleted session renders the link with the chat page owning its not-found state. Isolated renders without a workspace id degrade to plain text.
- **`implementer_session` is exposed on every task read** (owner ruling: "the info is already there just need wire" — it was, except this one field): the #1959 bounce identity (captured at the in_progress→in_review forward exit, preserved through the review lifecycle) loses its `json:"-"` and rides REST reads/write echoes, the SSE `board.event` snapshots, the Go/TS SDKs, and openapi.yaml — translated at the read edge by the SAME #1922 phrase seam as `assignee_session` (one `session_index` consult per workspace covers both fields; stored rows stay canonical; `implementer_session_deprecated` is the cold-window flag). The MCP tool descriptions (`board_read`, `board_list`, the api-side board tool) now state that the session fields are RESOLVABLE session refs — pass either form to `session_read`/`session_metadata` to inspect the worker behind a claim. No new endpoint: the field IS the session ref.
- **Review round 1 hardening**: the REST task-events read (`GET /board/tasks/:id/events`) now translates the delete/cascade payload snapshots' session fields through the same phrase seam (`TranslatePayloadAssignees` rides `translateEventReads` — one consult covers actors AND snapshots; raw `implementer_session`/`assignee_session` never serve unflagged off any read edge), and the click-through behavior is pinned at every tier: vitest CLICK tests (card + drawer navigate to `/chat/…`; the card's `stopPropagation` contract — the link never opens the edit dialog), a Playwright real-browser pin (card leg + drawer leg land on the chat route), and a PG integration pin for the events-read snapshot translation (warm phrase / cold raw+flagged on both fields; stored audit rows stay canonical).

### Changed — the #1812 gate-script failure posture is stated in the tool descriptions (the 2026-10-29 live-fire follow-up)

- The first real inline-gate trigger (a PR-review watcher) surfaced a wording gap, not a feature gap: the catalogs said failures fail CLOSED but never said an author can CHOOSE a different posture. `trigger_create`'s descriptions (the agentd MCP catalog, the api-side `pkg/mcp` surface, and the trigger-body schema blurb) now carry the contract verbatim: "Unhandled exceptions count toward auto-disable; a handler wanting a different failure posture on error — quiet (proceed=false) or fail-open (proceed=true) — must catch its own exceptions and return that verdict itself." The platform behavior is untouched (fail-closed on the unhandled case remains); this documents the author-facing rule the live-fire validated — the invariant first, the policy choice second, no cause enumeration.

### Fixed — the lease wedge verdict never kills a mid-turn worker (the 2026-10-29 busy-gate, live-fire amendment to the seamless lease)

- **The live-fire**: three healthy board workers died holding PR #1982 — each inside a `sleep N && gh pr checks` CI-poll loop, killed by the WEDGE verdict while their turn was still RUNNING. A long silent tool call is observationally identical to a wedged session on the frame stream (a tool-call START stamps once, then minutes of nothing), the nudge queues behind the busy turn and can never be answered, and the sentinel's ordinal position never advances — the ladder's machine verdict fired on a worker that was alive and working the whole time. The fix is one fact the harness already held: the turn is BUSY.
- **`AssigneeObservation.Busy`** (pkg/board/liveness.go): the fourth POOR question — "is the session mid-turn (the #1574 derived busy: streaming or an in-flight tool call, never a raw status string)?" Busy ⇒ ALIVE at every rung: the ladder ORs it into the renewal arm, so a mid-tool-call worker renews however silent its frames. The zero value (false) is INERT — a source that cannot see busy state never blocks a verdict, and the Nil-source contract plus every existing pin pass unchanged. The layering the verdict now respects: the harness's tool TIMEBOX bounds a busy turn (a hung command ends, the turn ends, the queued nudge delivers); the wedge ladder owns IDLE silence (a real wedge); nudge→wake→response renews an idle-but-healthy worker. Busy defers the verdict for exactly as long as the turn runs — it never cancels it: when the turn ends, post-turn quiet re-opens (or opens) a nudge episode and a full window of true silence still lands the verdict (pinned both ways).
- **The adapter's busy leg** (api/internal/app/board_liveness.go): the hub gains a `boardBusySource` wired (app.go) to the usagestream Consumer's gate truth — `Consumer.DerivedBusy(workspace, harnessID)` reads the consult-maintained `g.derived` map (the same #1602 flip baseline the bridge reads; re-seeded from the authority snapshot on every reconnect, torn down with its gate). The answer is honored only for a live row this process has SEEN a frame for (the PART_START that flips a session busy also stamps the hub's frame index — busy-with-no-frame-ever is an answer about a session this replica never observed, distrusted in the safe direction: today's semantics). One map read per sweep candidate; no new RPCs, no new state.
- **Pinned by**: `TestPin_Lease12_BusyMidTurnNeverWedges` (busy answers renew through the exact wedge shape, three windows, zero wedges; busy clears → the episode re-opens from the NUDGE rung — never wedging on a dead episode's ordinal question — and only full post-turn silence verdicts), `TestIntegrationLeaseLiveness_BusyGateLeg` (the four arms: honored / frame-distrusted / unknown-never-busy / deleted-never-busy, plus the unwired inert contract), `TestIntegrationLeaseLiveness_ProductionWiring_BusyWorkerNeverWedges` (the live-fire's exact shape end-to-end: a real engine + production hub + production nudger composition, three frame-silent mid-turn windows renewed with the nudger NEVER called, then post-turn quiet opens the episode and the verdict lands), and `TestDerivedBusyReadsGateTruth` (the consumer read: truth / unknown arms).
- **The deferral is BOUNDED engine-side (review round 1's blocking finding)**: a source latched busy-true forever — the traced pathological mode is a pod dying mid-turn with recreation stalled while the workspace stays Active: the gate's `g.derived` holds stale-true, never reseeds, never drops, and the ladder would renew the lease forever, silently disabling failure detection for the row. `tasks.busy_renews` (migration 000053) counts CONSECUTIVE busy-ONLY renewals per claim epoch — incremented when Busy alone renewed, zeroed by any stronger alive evidence (movement renewal, heartbeat response) and every claim mint; at the cap (`boardBusyRenewCap`=3 ≈ 2¼ h of frame-silent busy claims on the 45 m lease) Busy evidence is EXHAUSTED for the epoch and the ladder proceeds as if busy were false — the ordinary quiet arms (nudge, then verdict) own the row again. The exhaustion deliberately PERSISTS through the nudge window (the nudge write does not reset the counter — otherwise a stuck source would cycle cap→nudge→reset forever). Legitimate mid-turn shapes never approach the cap: the harness timebox bounds a turn and the next tool call's PART_START is movement evidence, which resets the count. Pinned by the bounded arm (cap renewals → nudge → verdict on the SAME stuck-busy silence) and the consecutive-not-cumulative arm (movement restarts the count) of the PIN 12 suite; the reviewer's mutation check redden-verified the core arm, and the two round-1 pins are red against an unbounded implementation by construction.

### Added — session idle-subscriptions v1 (design 0071): subscribe/unsubscribe/list + the notifier

- **The push primitive polling cannot replace**: a session can WATCH another session in the same workspace and be woken when the watched session's turn completes (idle) or ends in error — a short notification lands in the subscriber's thread as its next turn, so a delegating manager learns "worker finished" without polling `board_list`/`session_metadata`. The notifier is a sibling in-process consumer of the sessionstate authority's ordered frame stream (the same seam the API usagestream consumer dials — every state-changing path crosses `applyLocked → fanoutLocked`, so one subscriber sees every busy→idle transition regardless of origin, including the synthetic #1722 evidence settles a harness-SSE hook would miss); derived busy per #1574 (never raw status strings), the saw-busy latch (unknown→idle never notifies; a busy observed this generation or persisted across restart settles through the gates), the pending-input gate (blocked-on-question is not "complete"), and subtask exclusion on BOTH sides (ParentID off the opencode session list, refreshed on a 60s ticker).
- **Suppression (§4.4, already-notified)**: per broadcaster, the last COMPLETED `send_message` to a target vs the last `edit`/`write`/`bash` part end (completed OR errored — an errored bash may still have mutated) — the broadcaster's last word to the subscriber postdating its every mutation suppresses the wake-up (the subscriber already holds the final state). 5s debounce per broadcaster (`AGENTD_NOTIFY_DEBOUNCE`); idle→busy flutter cancels; one notification per busy episode.
- **Delivery (ruling 4, at-least-once with duplicates tolerated)**: detached V1 `POST /session/{id}/message` via `context.WithoutCancel` (a busy subscriber queues server-side at its turn boundary — the queue-wait IS the wake-up; no artificial timeout), body stamped with the v1 provenance sentinel in its additive "notify" mode; the intent is written to a persisted outbox BEFORE the POST, cleared on success, retried exactly ONCE at boot after the first successful harness session-list pull; per-subscriber 60/h token-bucket storm backstop; one `llmsafespaces_session_notifications_total{outcome=…}` counter family carries every design-named outcome.
- **MCP surface**: `subscribe_session` (guards: no self, no cycles, no subtasks either side, cap 32 per broadcaster, did-you-mean on unknown targets; idempotent re-subscribe updates the event set; phrase-first id emission), `unsubscribe_session` (idempotent), `list_subscriptions`, and `create_session` gains a `subscribe` bool (the caller watches the child; ignored with a loud warning for subagent callers). Caller identity is the origin plugin's `lsp_injected_session` injection ONLY (the #1849 send_message posture — absent injection refuses loudly, never a guessed edge); the injection set grows the three tools + `create_session`, lockstep-pinned both directions.
- Registry durability: one JSON file at `/sandbox-runtime/session-subscriptions.json` (atomic write + fsync), carrying rows, latches, and the pending-notification outbox across restarts and pod suspend/resume.

### Added — the workspace event bus (design 0072): one Redis Stream per workspace, many consumer groups

- **A bus, not a protocol** (the owner's "per tenant MQTT almost?" — YES conceptually): the frame stream's derived events formalize into a TOPIC VOCABULARY — `session.{id}.idle`, `session.{id}.error`, `task.{id}.stage_changed`, `lease.{task_id}.nudged`, `lease.{task_id}.wedge_verdict` — published to one Redis Stream per workspace (`workspace:{id}:events`, `XADD MAXLEN ~ 10_000`: the retained-replay window and the memory bound in one knob). The vocabulary is a convention, not an enum: subscriptions are PATTERNS (`*` one segment, trailing `**` the rest, empty list = all), and new topics join by producer↔consumer agreement. New `pkg/eventbus`: `Publish` (MAXLEN-capped XADD), `Consume` (consumer groups — XREADGROUP/XACK, own-pending drain on same-name restart, XPENDING+XCLAIM reclaim of crashed consumers' entries with the PEL's durable delivery count, poison cap 5 attempts with a loud drop, OnError/OnPoison observability hooks), new-group start at `$` (live) or `0-0` (replay the retained window — the late-subscriber path); fully miniredis-tested (round-trip, fan-out, redelivery, reclaim, replay, MAXLEN, poison, hooks).
- **The notifier's delivery layer evolves; the logic survives unchanged**: when `AGENTD_EVENTBUS_ADDR` wires a Redis, a settle publishes ONE `session.{id}.{idle|error}` topic event (the producer leg rides the notifier's settle fold — the frame→topic mapping for session topics; publish failure falls back to the direct v1 leg, a lost wake-up being the failure that matters), and the new `notifier` consumer group turns it back into the SAME per-subscriber deliveries — identical suppression, rate bound, compose, subtask exclusion; the ONLY change is the transport, with consumer-group ack/pending replacing the hand-rolled outbox's write-before-send (a hard delivery failure stays pending and is REDELIVERED — the retry the outbox owned, now free). Unset, unscoped, malformed, or unreachable → nil bus → v1 point-to-point verbatim (the default and the fallback; every v1 test passes unchanged). New metric outcome `bus_published`.
- **The `lease` consumer group — the NudgeSender generalization**: `lease.{task_id}.nudged` events become the lease-nudge sentinel via SessionSend — the exact marker grammar + directive prose the API's nudge ladder composes (byte-parity pinned by test), so the API's ladder can switch from direct-sending to PUBLISHING (roadmap; the consumer stands ready and pinned). `wedge_verdict` topics log only — the verdict reclaims the row at the engine; messaging a wedged worker is noise.
- **MCP**: `subscribe_session` gains the optional `topics` alias (`session.<id>.idle|error|*` addressing the same broadcaster, unioned into the `events` set; foreign topic families refuse loudly — arbitrary pattern subscription is a future `subscribe_events` tool). Existing tools stay compatible; defaults unchanged.
- Deployment posture (honest): Redis is API-side today; workspace pods get the bus via `AGENTD_EVENTBUS_ADDR` + Redis routing (a helm/env change, no code change) — until then v1 point-to-point is the default. API-side consumers (audit → board_events, SSE → UI live updates, the nudge-ladder publisher) join the same stream as their own groups next.

### Changed — stage personas REFERENCE platform agent roles instead of redefining them (owner ruling 2026-10-29, tsk-chalky-guitar-supports)

- **`stagePersonas` is role-first**: each stage maps to an agent-role reference — the compact bare-string form (`{"in_review": "reviewer"}`, id or slug) or `{roleId, name?, instructions?}` — and the referenced role (the platform's agent-roles system: full CRUD, org-level + workspace-scoped) is the single source of truth for the spawned worker's model, tool surface, and system prompt. `instructions` becomes the OPTIONAL override layered on the role's system prompt (most stages need none); `name` becomes the display label. The legacy `{name, instructions}` shape still decodes verbatim from storage and wire (backward compat), and stored name-only personas LAZILY migrate at read time — a name matching an available role (slug, then name) renders with the resolved `roleId`, unresolvable names keep the instructions as a role-less override, and the stored row itself is untouched until a client writes the resolved shape back.
- **The default reviewer composition POINTS AT the built-in reviewer agent role** when the owner's vocabulary carries one (slug or name "reviewer"): the spawned reviewer runs on the role's model/tools/system-prompt with the board's verdict-channel charter prose layered on as the override. No reviewer role in the vocabulary → the legacy prose persona stands byte-identically (the ruling's fallback).
- **The board spawner passes the role through to the agent dispatch**: a persona carrying `roleId` rides the agent-node spec's `agent` key (the opencode agentID seam — the same one the workflow engine's routine fires use). Role-less and persona-less dispatches are byte-identical to pre-role.
- **Set-path validation**: `board_set_config` (and the REST config PUTs) validate every explicit role reference against the owner's available agent-role set (id or slug; a role-blind deployment refuses role-bearing payloads rather than storing an unresolvable reference); name-only personas write unvalidated (the legacy vocabulary stays legal). `board_get_config` renders role references with the unchanged provenance annotations.
- **The persona editor (BoardConfigPanels) is a role dropdown + optional override**: the per-stage base behavior selects from the member-readable `GET /me/agent-roles` vocabulary (NEW — platform + acting-user org roles, member-gated like the org prompt read; openapi + SDK surface updated); the free-form name input renders only for role-less stored personas (backward compat); the one-click reviewer import prefers the reviewer role with the mirrored prose override. agentd's `board_validate_file` set_config schema and the MCP config tool descriptions carry the role-first contract.
- Pinned by: pkg/board persona-roles unit + PG integration suites (shape admission, storage round-trip, resolution precedence, lazy migration + stored-row immutability, default-reviewer role/fallback arms, set-config validation), the spawner dispatch pin (`spec["agent"]`), ListForMe handler tests, agentd validate-file role shapes, and the re-pinned BoardConfigPanels frontend suite.

### Changed — the board's filter pills collapse into a filter drawer (owner ruling 2026-10-29, tsk-noble-spiral-notices)

- **Owner ruling (verbatim): "I think those pills need to be in a collapsed drawer. They eat up a lot of screen real estate esp on mobile."** The board toolbar's inline filter pill row (the #1813 FAILED overlay toggle + the tag facets — the real filters the 2026-10-28 ruling 1 kept) is gone: a funnel button (`ListFilter`) in the toolbar opens a COLLAPSIBLE filter drawer holding every filter control. The toolbar keeps only its essentials — the board title, project-focus select, search, the filter button, Board defaults, and the New epic/New project buttons — with no pills inline. (The ruling's "stage filter" is the #1813 FAILED overlay — the one stage-class filter that exists; no new stage filter is invented.)
- **Active filters stay VISIBLE with the pills folded away**: the filter button carries a count badge (`1` per live filter — the FAILED overlay and/or the selected tag facet; search and project focus are not drawer filters and never count; no badge at zero). Clicking the button reveals the drawer with the CURRENT selections rendered (selected states live); a **Clear all** affordance lives INSIDE the drawer (disabled at zero active filters) and resets every filter at once. Escape collapses the drawer without touching the applied filters; the button toggles it both ways (`aria-expanded`/`aria-controls` wired).
- **Mobile zero-height posture**: the drawer is conditionally rendered — closed means NOT in the DOM (zero height, nothing overlapping the swim lanes), and the board content starts immediately below the toolbar (pinned by geometry e2e: `board-grid.top === board-toolbar.bottom` at a 375px viewport, drawer absent, no inline pills). Open, the drawer is an in-flow slide-down panel that pushes the lanes down rather than covering them — the same shape serves desktop.

## [0.44.7] - 2026-10-29

### Changed — the EXISTING sidebar Workers group is provenance-populated with real nesting; worker provenance on the session list payload (rulings 6+7, 2026-10-28 owner rulings, tsk-polished-finch-paints)

- **The sidebar's EXISTING worker group ("Workers") is populated by worker PROVENANCE, never parentage (ruling 6: the workers group is the group to use — no new group)** — the #1966 `origin === 'worker' || parentId` classifier's parentId arm is gone ("the worker subtree is for board workers": board workers are spawned parentless/top-level by the wakeability invariant, so what nested under a session were that session's genuine Task-tool subagents, not workers). One tree is built over the full live set and partitioned: origin-class `worker` roots leave the flat top-level roots for the collapsed Workers group (current AND past workers, idle included, sorted by recent activity with alpha fallback, busy/idle per row via the shared row renderer); a worker's genuine subagent children nest BENEATH it inside the group (working chevrons, shared expansion state); subagents of user sessions nest under their top-level parent in the main tree again (ruling 7 — the reported nesting bug: the main tree was built from user sessions only and the folder rendered a flat `children: []` map, so a subagent could never nest under its parent anywhere); orphan-by-parentage rows follow the same split (non-worker orphans promote to top-level main-list rows; orphaned workers root the Workers group — visible either way, the synthetic "Orphaned subtasks" group stays dead); the group hides entirely when the workspace has no board workers, and archived workers still row under Archived (retirement outranks the class).
- **Worker provenance now rides the session LIST payload end-to-end**: `ListSessionIndex` LEFT JOINs `session_origins` onto every row (the spawn-path mark the board spawner already stamps at spawn — origin `worker`, kind `session`), so `SessionListItem.origin` is wire-visible on `GET /workspaces/:id/sessions` (SDK Go/TS types + openapi.yaml updated; the frontend's `/session-origins` merge stays as a compatibility fallback). Pinned by a sqlmock unit test (join + scan) and a build-tagged Postgres integration test.
- Tests: `sessionWorker` pins re-pinned provenance-only (parentId is NOT a worker signal) + the activity sort; `Sidebar.workers` re-pinned (group renders workers with busy badge and activity order, hides when empty even with subagents present, workers' subagent children nest, no worker remains a flat root, payload-carried origin suffices without the fallback endpoint); hierarchy/forcestop/indicator suites re-pinned to the restored nesting; `tests/e2e/sidebar-hierarchy.spec.ts` re-pinned to the provenance contract.

### Changed — board view declutter + mobile layout (2026-10-28 owner rulings, tsk-polished-finch-paints)

- **The epic pills are gone from the board toolbar** — only real filters render there (the #1813 FAILED overlay, tag facets); epic association is discovered via the epic rows' click-highlight. The per-project epic sections render ONE row per epic (title, progress counts, paused badge, kebab) with NO nested task list underneath — the row's click remains the epic→task navigation (highlight the epic's cards across the stage columns, dim the lane's others, scope New task). The epic list is CAPPED at 4 visible rows (`EPIC_LIST_MAX_VISIBLE`) with overflow scrolling inside the list's own region (never page growth), ordered by recent activity first (the newest of the epic's and its tasks' `updated_at` — data already in the view layer) with alpha as the tiebreak/quiet fallback.
- **Short ids are out of the chrome**: no `prj-`/`epc-`/`tsk-` ids on lane headers, epic rows, task cards, the project-focus options, notices, or prompts — the human title is the primary label everywhere (wrap/truncate with tooltip). Ids render ONLY in the click-through metadata popups (task details drawer, epic drawer, delete/task dialog titles as the secondary mono ref); `data-testid`/`data-*` attributes keep them for tests.
- **Card wrapping + responsive columns**: task cards are `min-w-0` with the title `break-words` inside the card and the action cluster (details/start/kebab) `shrink-0` — buttons can no longer bleed into neighboring columns at narrow widths; the stage grid collapses to 2 columns on small screens (`grid-cols-2 md:grid-cols-4`). Pinned by the new `BoardPage.declutter.test.tsx` (8 tests), re-pinned board suites, and two new e2e rows in `tests/e2e/board.spec.ts` (real overflow/scroll metrics on a 9-row capped list; 375px-viewport wrap/containment geometry).

### Added — board config parity: the config surfaces are first-class on every tier (UX relocation + persona editor + MCP config tools)

- **Owner ruling (verbatim): "The taskboard settings should not be in 'Settings' — that doesn't make sense for something as dynamic as the board. Configuration should be alongside the projects and on the board itself."** The Settings → 'Task Board' tab is REMOVED (relocated, not duplicated): board config now lives ON the board — a "Board defaults" affordance on the board header opens the user-tier defaults dialog (review column, auto-assign reviewer, default worker slots, stage personas), and every project swimlane header (active lanes AND the archived drawer) carries a Configure gear opening that project's configuration (worker slots via the project PATCH, review column + auto-assign reviewer override/inherited with provenance badges, and the persona editor over the effective merged view per `GetProjectBoardConfig`). `/settings/board-config` redirects to `/board?config=defaults`, and the board auto-opens the defaults dialog off that param — muscle memory lands on the config, never a dead end; every config control is reachable from the board view in ≤1 interaction. (The live finding behind the ruling: the only config UI hid under a Settings tab unreachable from the board, and carried no persona editor at all.)
- **The stage-persona editor (both tiers, in the new location)**: per persona-eligible stage (`in_progress`, `in_review` — the stages a live claim can exist in), name + multiline instructions; add/remove; UNLISTED stages render explicitly "no persona (the explicit map owns every stage it does not list)" — the explicit-key-owns-all-stages semantics made visible, never a silent inheritance. The `{}` opt-out affordance at the project tier ("override with empty map = no personas for this project"); the legacy-reviewer-suppression warning when an explicit map about to be saved carries no `in_review` entry while in_review currently runs on something (the built-in auto-reviewer under the `reviewColumn=auto` + `autoAssignReviewer` composition, or an inherited persona), with a one-click import of exactly what would be suppressed (the inherited persona, else `DefaultReviewerPersona` — byte-identical to the engine's, pinned by a Go-side mirror test). The verbatim round-trip wipe-protection semantics of the old BoardConfigTab (the user-tier `stagePersonasSet` rule and the project-PUT verbatim carry) are preserved in the new panels' save bodies and pinned by regression tests. Also fixed live: the config PUTs no longer stamp `requestId` (the strict key-gate 400'd every save).
- **MCP config tools over the in-workspace agent seam** (the "api/sdk/mcp/ux are all first class citizens" ruling): `board_get_config` — READ, open to any in-workspace session (#1747 §5 repeal), optional `projectId` (no project → the user tier's board-wide defaults), rendering the EFFECTIVE merged config with SOURCE annotations (per key: `code_default | user_default | project_override`), per-stage persona provenance included (`project_override | user_default | default_reviewer | none_explicit | none`, the persona rendered); `board_set_config` — the tier-selected REPLACE write (`tier=user|project`, design-0070 file-payload discipline: the config override JSON rides `configFile`, validated by the new `board_validate_file` op `set_config`, tier/projectId stay inline, stray file keys and inline config keys refused, the consumed file deleted only after success). The platform seam (`GET/PUT /internal/v1/automation/board/config`) validates verbatim through the same `DecodeBoardConfigOverride` key-gate as REST and enforces the same 64 KiB body cap as the REST twin (sized and chunked bodies alike) — agentd re-models nothing. The seam's `GetBoardConfigView` is DB-backed-pinned end to end (raw maps, per-key sources, persona provenance, guards). SDK/openapi unaffected (no /me wire shape changed). The #1832 item-6 parity matrix's agent cells for the four config actions go live; external MCP stays config-free by design.

### Changed — `board_heartbeat` is repurposed as the lease-nudge RESPONSE channel (ruling 2026-10-28: "when we nudge, we also require the call to board_heartbeat, rather than having to history dive")

- **The PERIODIC self-report discipline is DEAD; the tool survives as the concrete reply to a lease-nudge.** A heartbeat on a row carrying no live nudge NEVER extends the lease (liveness is platform-observed — the movement ladder renews); the arrival is still recorded (new row column `last_heartbeat_at`, server clock) because the wedge predicate reads it, and the 409 `claim_token` arbitration is unchanged. The agentd catalog, charter trailers, and bounce prose stop suggesting periodic heartbeats; the #1847 future-clamping STAYS (worker stamps are response events now, not liveness input — the future direction still never stores).
- **A heartbeat on a NUDGED row is the response the nudge prose demands**: the lease renews, the nudge slot clears, the wedge clock dies — the worker may then run long commands safely. The nudge sentinel's prose carries the full contract: RESPOND first (call `board_heartbeat` once), then continue working / advance the stage / declare failure — never restart.
- **The wedge predicate is three-legged**: nudged ∧ no post-sentinel events ∧ no post-nudge heartbeat ⇒ wedge. The heartbeat arrival is a strong ALIVE signal OR'd in at EVERY rung of the RC1 ladder, and at the no-evidence rung (Nil source, degraded adapter, unindexed session) it is the ONLY wedge detector — deliver-a-message + call-a-tool is the minimal harness capability (the harness-agnostic wedge floor), so that rung now runs nudge → heartbeat-or-wedge whenever a sender is wired (previously it always fell to the wall-clock reclaim; pin 6's honest lapse now applies only when there is no sender either).
- **The stillborn turn-evidence consultation leaves `Heartbeat`** (a zero-turn session cannot call tools, so it can never answer a nudge — the wedge verdict owns corpses; the `turnEvidence` seam survives for the #1959c bounce re-dispatch). Consequence recorded in the worklog: un-nudged `in_review` persona claims no longer heartbeat-renew (the ladder observes and nudges `in_progress` rows; reviewers keep the 45m window + the re-arm pass with #1813 accounting — reviewer-side nudge machinery is deliberately out of scope for this branch).
- Pins 9-11 (`lease_pins_test.go`): nudge → heartbeat response ⇒ renewed (at every rung, including the no-evidence rung where it is the only detector); nudge → silence on BOTH channels ⇒ wedge (including the sender-only floor); periodic-only heartbeat with no nudge ⇒ no extension. The #1847 pins re-pinned to the response semantics (the future-stamp rejection and the mild-skew clamp survive; the evidence-gate/heal pins die with the gate — extension no longer consults the watermark).
- **Review rounds 2-4 (worklog §9-§11)**: 000052's constraint swaps re-ordered for POPULATED databases (drop-old → rehome → add-new, both directions — pinned on a throwaway DB seeded with the pre-000052 world INCLUDING the origin-less failed row class the downgrade rehomes to backlog, `api/migrations/migration_000052_populated_test.go`: up, down, and operator-retry re-up); the nudge/heartbeat episode slots reset at every claim-lifecycle write (a dead episode's sentinel never inherits into a fresh claim — pinned); the send→stamp race is safe by Postgres transaction-clock semantics and PINNED (a heartbeat fired mid-delivery lands as the response); nudge/wedge audit events key on the sentinel (episode-unique); the worker claim path's flagged-row predicate pinned; `AssigneeObservation.NudgeMarkKnown` (an unmeasured ordinal answer re-nudges, never wedges); sentinel delivery is one bounded-concurrent batch; the hub TTL-evicts send-marks, caps its maps, and exports a degraded-sweep gauge. Round 3 closed the RC2 re-entry flag-blindness (the constraint-violating poison-pill sweep, born-red pinned — it initially shipped as a commit-message claim without the code, caught by review round 3 and landed for real) and restored the openapi semantic content a formatting re-base had silently deleted (`BoardTask.pending_input` + the 000050 descriptions), now guarded by a spec↔wire schema-parity gate (`TestOpenAPISchemaParity_BoardTask`) so spec regeneration can never again silently drop a serialized field.

### Changed — the seamless lease + `pending_input` as a FLAG (not a stage): a busy worker's claim never lapses mid-work, and attempts exhaustion lands a real `failed` terminus

- **The board lease is no longer a silent mid-work reaper.** Three mass-churn cycles (2026-10-27/28) burned live workers mid-verification to lease lapse — the 15m window expired under them while they ran long tool calls (the progress watermark stamps completed activity only; a tool-call START never counted), the rows were re-fed to fresh claimants, attempts hit the cap, and the exhaustion escalated wearing an owner-question costume (`pending_input`); a pod memory-reap once reclaimed all four in-flight rows at the same wall-clock microsecond with no session-death evidence. The redesign (owner rulings quoted in `reports/specs/seamless-lease-design.md`): the reconciler's RC1 ladder RENEWS a claim whenever the harness observed the assignee session do ANYTHING since the last sweep (a same-source delta — never a cross-process timestamp); on expiry-without-movement it sends exactly ONE nudge (a nullable `nudge_id` slot on the row, latest-only); on the next expiry it asks the ORDINAL question — any session events after the sentinel's transcript position, or any post-nudge heartbeat (the response channel above)? Silence on BOTH channels after a positioned sentinel is a machine WEDGE verdict (even a thinking model emits turn-start): the row lands `failed` with wedge evidence and is reclaimed; any post-sentinel activity renews and clears nudge state. The sentinel rides the existing agentmessage-v1 additive grammar with the full nudge contract ("RESPOND first via board_heartbeat; then continue, advance, or declare failed — never restart") — no attestation machinery per ruling (forgery at worst burns a recoverable attempt), and no timestamp is ever compared across processes (the ordinal answer lives in the harness's totally-ordered event log; the sentinel solves clock skew by POSITION, not time).
- **The engine stays harness-agnostic: `pkg/board.AssigneeLivenessSource`** — an injectable three-fact seam (movement-delta, existence where false means PROVABLY gone, and the ordinal events-after-nudge answer); Nil = inert and every engine guarantee holds at Nil (honest wall-clock semantics with the sender-wired heartbeat floor, pinned). The production adapter composes two same-source legs read-only over sessionstate: the 0069 frame stream (`usagestream.Config.OnFrame`, late-bound via `ProxyHandler.SetFrameObserver` — a PART_START tool-part is movement the instant it happens, so a worker mid-command longer than the lease window renews; the decisive production-wiring pin renews an expired claim off a single PART_START frame) and session_index message-count deltas (durable, stream-less pods, cross-replica). Honesty mapping: `deleted_at` is dead-evidence (fast reclaim, no nudge wasted); an unindexed session is NO-evidence — absence is never death; a failed batched read degrades the whole sweep to no-evidence, loudly. The `NudgeSender` delivers the sentinel over the V1 route with the bounce seam's fast-fail window so a dead session's 4xx returns synchronously.
- **Lease default 15m → 45m (2700s), rationale recorded**: wall-clock is the DEATH detector, not the liveness detector — movement renews and the quiet case gets the nudge ladder, so the window only bounds how long a provably-gone assignee's row stays pinned; 45m covers the longest observed legitimate silent stretch (a 10+ minute integration suite mid-command) with full ladder cycles inside a working window. Two knobs only (window + escalation ceiling); rejected alternatives with reasons — recency-based renewal (skew-fragile), three knobs (over-knobbling), affinity state machines (re-create stuck rows), nudge-grace tiers (a mid-turn nudge is undeliverable), attested sentinels (over-engineering per ruling), per-episode nudge bounds (superseded by latest-only). Changed in `DefaultEngineConfig`, the viper default, and the helm values + template fallback.
- **`pending_input` is a FLAG riding the row's real stage — never a stored stage — and `failed` is the failure terminus.** Escalation (attempts exhausted) lands `failed` + origin `escalated` (the re-arm's exact target); the lease wedge verdict lands `failed` with evidence; a worker question or drift-review park sets the flag on the row WHERE THE WORK LIVES, with no return-to-original-stage machinery (the row never moved) and claim predicates excluding flagged and failed rows (pinned — a missed flag check would feed an owner-blocked row). The WIRE keeps the `pending_input` literal as the flag-op alias (filter = flagged rows, move = set the flag; the engine maps it — `StageInVocabulary`/`WireStageVocabulary` are the single sources), so existing callers keep working. Migration `000052_seamless_lease` reconstructs existing rows (escalated → `failed`; deliberate parks keep their real stage + flag) under a check constraint admitting exactly the paired flag form plus the terminus. Surfaces re-pinned across the stack: api handlers (filter/toStage vocabularies + errors), pkg/mcp + agentd MCP tool enums and descriptions, the frontend (the awaiting-input badge rides the real stage; `failed` takes the side column; drag affordances via `stageDragKey`), and the sdks (ts/go types + openapi enums and descriptions).
- **The 8 design pins + ladder-contract pins** (`pkg/board/lease_pins_test.go`) land with deterministic RC1 invocation (the `rc1.post` failpoint + the expireLease clock seam): live-worker-never-lapses across 3× the window; exactly-one nudge; the wedge verdict; post-sentinel-activity renewal; dead-evidence fast reclaim; honest Nil-source lapse; claims-issue-only-to-spawner-minted-sessions (the wakeability invariant); and 409 `claim_token` arbitration untouched. The 32 old-semantics tests re-pinned to the flag/failed shapes — and the re-pinning surfaced four real engine defects now fixed (a migration constraint that forbade the escalation terminus, stage-machine flag-exit gaps, a phantom escalation transition row, and latent `secs::$n` syntax errors in the reconciler's lease extensions).


## [0.44.6] - 2026-10-27

### Added — abiclient seq-resume + usagestream billing closure: the design-0069 consumer half (L3 windows 1–2 closed, window 3 measured-unaddressed)

- **The reference Go ABI client (`pkg/abi/abiclient`) now PERSISTS its fold across connections and presents the fold's last applied seq as `EventsRequest.since` on every reconnect** — the internal redials (server-side slow-consumer drop, reseed, wedge) and later `Stream` calls on the same `Client` alike. A served cursor replays the authority's retained frames through the same client discard rule (no gap, no duplicate application, by construction); an unservable cursor (below the ring's low-water mark, ahead of its current seq, or a pre-0069 agentd that ignores the field) degrades to today's snapshot-first protocol, recognized by the `SnapshotFrame` that opens the connection — mixed-version rolls need no version negotiation. The resume cursor is in-memory (lives as long as the `Client`); the durable ws_state-store variant was judged not worth the coupling — a lost cursor degrades to one snapshot, never to loss (the tradeoff is documented at the `Client` type). A `ReseedNotice` inside the replayed range is delivered in seq position and triggers the mandatory re-snapshot redial WITHOUT `since` (replaying post-reseed deltas onto a pre-reseed fold would diverge it; replaying the notice again would loop the redial) — frames replayed BEFORE the notice stay applied, which is precisely the billing window the resume closes. First-frame wedge detection: the 2s budget applies only while a snapshot is owed; a resumed connection that is caught-up-and-idle legitimately hears nothing (steady-state posture). New `WithResumed`/`ResumedOf` seams mirror `WithResynced` (fired when a connection resumes; `WithResynced` fires when a snapshot lands) so consumers can tell a lossless resume from a fallback.
- **The API's usagestream consumer reuses one abiclient per gate** (rebuilt only when the resolved pod endpoint or credential changes) — across stream retries the persisted fold turns every reconnect into a ring resume instead of a full snapshot. On a resumed connection the #1884 snapshot-seed machinery (derived-baseline rebuild, #1666 busy corrections, `StreamResynced` → the busy-snapshot authority flight) is suppressed via `WithResumed`: nothing was lost, so nothing reconciles — the resync flight is now exactly the unservable-cursor (below-low-water or client-ahead)/reseed fallback it should be. Billing correctness rests on redelivery being safe by construction: the deterministic `(workspace, message, seq)` idempotency keys make the DB's unique constraint the dedupe (key determinism re-pinned at `TestRecordStepUsage_DeterministicKeys`).
- **Fault-injection proof that the billing windows close** (`api/internal/services/usagestream/billing_replay_test.go`, kill-window suite precedent): (1) agentd-side slow-consumer drop — the fold stalled mid-billing, the subscriber evicted server-side (a deterministic armed-drop wrapper pins the eviction's exact wire shape: clean stream end; no kernel-buffer dependence), MESSAGE_ENDs published in the drop window are recovered by the internal redial's ring replay and billed exactly once; (2) transport gap — the stream dies mid-flight (server write abort, no close frame), billables publish while dead, the RUN-LOOP redial on the REUSED client resumes from the ring, bills exactly once, converges the lost busy frame via the replayed event, and fires NO `StreamResynced` (the no-double-fire pin); (3) duplicate redelivery produces byte-identical `Usage` values, so the idempotency key absorbs it (already billed, no double row). The #1884 e2e rows are re-based onto the honest fallback (tiny-ring authority + filler events evicting the cursor past low-water during the dead window) — every seed that remains fires the flight, and no resume ever does. The gate-closed window (L3 window 3: a turn starting entirely inside the pod arms no gate; MESSAGE_ENDs before the ≤60s reconciler re-arm stay unbilled) is **measured-but-unaddressed by design** — the investigation's recommendation is to measure the sub-tick miss rate before building the agentd→API "gate poke" coupling.
- **The discard-rule property fuzz extends to the resume path** (`pkg/abi/abiclient/client_resume_test.go`): randomized disconnect/publish/reconnect cycles on ONE client against the real authority pin that the applied-seq multiset stays duplicate-free, every published event applies exactly once across the cycles (count equality), and every MESSAGE_END lost in a disconnect window is recovered; plus the served-resume pin (replay delivers exactly `since+1..`, no snapshot, `WithResumed` once), the below-low-water fallback pin (snapshot-first, subsumed seqs never fire applied-events, live continues from stamp+1), and the reseed-inside-replay pin (notice in seq position, re-snapshot redial settles, no loop).

### Added — agentd authority replay ring + `Events.since` resume (design 0069, amending design 0055 M1)

- **The ABI Events stream can now redeliver what a reconnecting consumer missed — closing the only event-loss window with money attached and no correction path (billing on MESSAGE_END; the snapshot carries no cost data, and billing inserts are already dedupe-safe by construction).** Design 0055 M1 ruled "no ring buffer, no `since=` cursor, no replay machinery"; that ruling is amended (design 0069) after the SSE delivery-guarantees audit found snapshot reconstruction covers every state consumer but not the per-event billing callback (slow-subscriber eviction, transport flap, or a reseed redial silently skipped billing for frames published in the gap). The authority now retains a bounded replay ring of every published frame (events, reseed notices, orphan-sweep aborts — anything that consumes a seq), evict-oldest under BOTH a 1024-frame cap and a 16 MiB byte budget (the SSE 16 MB line-buffer precedent for large patch/delta frames; newest frame always retained), appended at the `fanoutLocked` seam under the authority lock. `EventsRequest` grows an optional `uint64 since` (additive wire change; the op set stays five — schema gates untouched): a client presenting its last applied seq ≥ the ring's low-water mark AND ≤ the authority's current seq is resumed with the retained frames `seq > since` and then live, gapless and duplicate-free by construction (replay-tail copy + live registration under ONE lock hold — I2's atomic cut generalized); a cursor below low-water (always after a process restart — the ring is memory, the seq counter is durable) OR beyond the current seq (the client-ahead guard: a cursor from a foreign/reset seq space would otherwise be served as an empty resume and silently wedge the client's discard rule on the renumbered stream) degrades honestly to today's snapshot-first protocol, with the first frame on the wire (snapshot vs event) disambiguating for the client. Absent `since` is byte-identical today's behavior — existing consumers (contract-stream manager, S1 comparator, abiclient) unaffected until the follow-up consumer work opts in. Ring observability in `Metrics()` (frames, bytes, low/high water marks, fallback count). Property tests (randomized disconnect/resume cycles, flood-under-race), eviction/byte-budget boundary tests, the kill-9 honest-fallback pin, the cursor-bounds (caught-up vs client-ahead) pin, and the reseed-notice-in-replay pin land in `sessionstate/replay_test.go`.

### Fixed — user-stream replay: a client-ahead Last-Event-ID now emits resync (SSE L4a, the P0 row)

- **The only SILENT loss signal on the platform's strongest SSE leg is closed.** The user event stream's replay ring is in-process per replica, so after an API roll the fresh replica's ring restarts at id 1; a browser reconnecting with a `Last-Event-ID` from the dead replica's id space (≥ the fresh ring's `nextID`) previously got: no gap detected (the rule only caught `lastID < oldestID`), zero replayed entries, no resync — silently stale until the next reconnect wipe. `replayBuffer.sinceLocked` gains the second gap arm (`lastID >= nextID`), and the review round closed the window at its narrowest too: a user with NO ring state at all on this replica (`Replay`'s old nil-return, `sinceLocked`'s empty-ring return — the most common shape right after a roll, before any event publishes) also gaps on any presented cursor. One outcome everywhere: the `resync` marker + snapshot-reconstruction, never a silent empty replay. Pinned end-to-end on the wire (`TestStreamUserEvents_ReplayClientAheadEmitsResync` — resync marker, zero `id:` lines) and at the broker (`TestUserBroker_ReplayGapRuleCompleteTable` — the behind-oldest / client-ahead / no-ring / in-range / cursor-0 truth table, including cursor-at-newest = up-to-date, not a gap).
### Changed — the #1747 §5 manager grant is REPEALED: board manager tools open to ANY in-workspace session (ruling 2026-10-27, tsk-copper-refectory-generates)

- **Owner ruling (verbatim): "The concept of a manager grant needs to go away. This is a sharp edge that will cause pain. Why is there even a concept of RBAC here. We have access to the whole system and if a task is going to impersonate another session that's the user's prompting issue not mine."** A workspace pod is single-tenant (every session shares one credential — an identity-grant layer over a shared credential is theater, not authorization), and the live failure was incoherent: the session that created a project/epic/tasks could create/update but was refused `board_rearm_task`/`board_list`/`board_health` ("spawned workers and unidentified callers hold no manager grant, ruling #1747 §5"), stranding completed rows at `pending_input` and forcing successor-task workarounds.
- **Both grant tiers removed**: agentd's `boardManagerSession` gate (required-identity fail-closed + spawned-worker registry refusal, pre-wire) is reduced to identity RESOLUTION for audit attribution — an absent, mistyped, or unresolvable identity degrades to empty attribution and the call proceeds (loudly noted); the platform seam's belt (`resolveManager`'s required-session 403 and the `IsWorkerSession` live-assignee refusal, removed from `pkg/board`) is gone. Manager-grade dispatch (token-less `board_move_stage`, `board_rearm_task`, `board_list`, `board_health`, bulk, CRUD) serves any in-workspace session, spawned workers included; the resolved session id still rides the audit actor.
- **Deliberately unchanged (correctness machinery, not RBAC)**: claim-token arbitration (409 `claim_token` — concurrency fencing), stage-machine and Done guards, the worker surface's denial of the pending_input exits, and #1946's reviewer-persona `setCriteriaMet` scoping — a spawned TASK worker's token-less self-certification still refuses (agentd's `boardWorkerSelfCertificationPin`, the one surviving registry check). External REST/MCP surfaces keep user-token authn (real tenancy). Design 0067 §10.10 records the ruling; every tool description/comment citing "#1747 §5"/"manager grant"/"orchestrator-class" amended.
- Tests: every manager-gate/worker-refusal pin re-pinned to the open behavior (agentd dispatcher + catalog guidance + phrase-identity suites; API handler belt suites `ManagerGrantRepealed`; engine criteria-met/persona pins), integration pins updated including the **regression for tonight's failure — the creating session re-arms its own attempts-exhausted rows through the manager seam** (backlog, attempts reset, audit attributed).


## [0.44.5] - 2026-10-27

### Added — board file-backed CRUD: bodyFile/patchFile/planFile, board_validate_file, auto-cleanup (design 0070)

- **Payload files are the ONLY payload path on the five payload-bearing board manager tools** (`board_create_task`/`board_create_epic`/`board_update_task`/`board_update_epic`/`board_import_plan`) — a straight cutover against the model-emission corruption class (#1832 dogfood: duplicated argument fragments, stray file keys, unparsable parameter streams on multi-KB structured JSON). The tool call carries short scalars (routing + control-plane) and one path; all structure rides a JSON file written via the write tool. Inline payload keys are refused loudly with the workflow hint, the payload file is REQUIRED, and the tools' schemas drop the inline payload properties entirely (the unsafe shape is unexpressible). The **#1837 `descriptionFile`/`outcomeFile` params are removed** (superseded by body/patch files); the #1837 read discipline survives in the shared reader (regular-file gate, stat+read caps, UTF-8; 256 KiB payload cap).
- **Workspace-root path anchoring**: relative file-param paths resolve against the PVC workspace root (`/workspace`), not agentd's process cwd — the live `open reports/charters/…: no such file` failure class.
- **Auto-cleanup**: a successful CRUD call deletes its consumed payload file (a delete failure warns via a `cleanup_warning` field, never failing the call); `board_import_plan` keeps the file across `dryRun` (a dry run mutates nothing). A retry referencing a deleted file gets the file-not-found hint pointing at `board_list`/`board_read` to confirm the landing.
- **`board_validate_file`** — the local, advisory, zero-wire pre-submit check (write → validate → submit), and **the SAME strongly typed validator gates every CRUD call** (santhosh-tekuri/jsonschema/v6, one compiled schema per op, `additionalProperties:false`, property sets pinned to the platform request DTOs by a reflection parity test — DTO drift fails CI; semantic layer: #1849 atomic-create, the placeholder-class scan via the ONE shared vocabulary, plan-key uniqueness, `exactly-one-of` epic arms). Findings carry JSON instance paths (`tasks[2].acceptanceCriteria[0].text`), rule, severity, problem/fix, expected/actual; error findings refuse the wire call with byte-identical feedback at both entry points (dual-entry equivalence pinned); warnings never block.
- **The unified plan document**: `board_import_plan`'s `planFile` covers any granularity — a NEW epic with all its tasks (`{epic:{title,outcome,tags}, tasks:[1..N]}`) or N tasks attached to an EXISTING epic (`{epicId:"epc-…", tasks:[1..N]}`); exactly one epic arm (both/neither → one clear finding); all-or-nothing in every mode; dependsOn addresses payload keys. Platform: `ImportPlan` gains the epicId attach arm (exactly-one-of validation, epic-belongs-to-project guard, the #1948 terminal-epic guard mirrored from create-task including the in-transaction row-lock re-check, and the epic-create step skipped in the one transaction); seam + REST handlers bind the typed `board.PlanInput` (which gains `Epic *PlanEpicSpec`/`EpicID`); `sdks/openapi.yaml`'s `BoardPlanRequest` documents both arms. The legacy `epicTitle` create-arm spelling stays wire-accepted for the REST/external surfaces.

## [0.44.4] - 2026-10-27

### Fixed — board bounce re-dispatch: phrase→raw resolution through the WHOLE bounce path (#1959 root cause 2, PR #1967)

- **A phrase-addressed bounce no longer falls back to a fresh worker** (the token drain): the engine resolves the implementer ref upstream of the raw-keyed turn-evidence pre-check, and the api-side V1 seam resolves phrase→raw before the POST (platform registry consult inside the fast-fail window; raw `ses_`/legacy refs pass through byte-identical). Halt/resume directives and in-flight-claim aborts resolve through the same leg; a bare adapter no longer satisfies `boardV1Sender` (compile-level narrowing). Mutation-verified pins; the live phrase-in-row cause remains an honestly-recorded open question with pre-registered probe discriminators.

### Added — sidebar Workers folder + worker-session hard cap: oldest-first retention (#1966, PR #1968)

- **Worker sessions no longer flood the sidebar**: board/engine-spawned workers and subagent sessions folder into a collapsed "Workers" group (count badge, one-click expand, rows fully usable; classification is presentation-only, riding the new `worker` origin mark + parentage).
- **Past a per-workspace cap of 50 worker sessions, the OLDEST workers are hard-deleted on every create** (retention, not archiving): worker-only eviction re-verified by a fresh single-row store read immediately before the delete; mid-lease workers (< 1h grace floor) and the just-created worker are never deleted. Config: `LLMSAFESPACES_BOARD_WORKERSESSIONCAP` (default 50), `LLMSAFESPACES_BOARD_WORKERSESSIONGRACESECONDS` (default 3600).

### Added — board UI: archived projects collapse into a bottom drawer (#1964, PR #1965)

- **Archived projects leave the active board surface**: active-lane-only dropdown/chips/search derivations, a collapsed bottom drawer holds archived projects (name-only until clicked, full swimlane inside), a focused lane that archives anywhere resets scope to All, and an all-archived board shows an explicit "No active projects" hint. Presentation-only; the #1755 archive semantics are untouched.

## [0.44.3] - 2026-10-26

### Fixed — board: bounce re-dispatch + halt/resume directives ride the live V1 delivery route (#1959 follow-up, #755)

- **The bounce now re-dispatches the ORIGINAL implementer for real**: the #1959 seam was wired through opencode's dead V2 queue (delivery:queue, never drained on 1.18.x) — every bounce errored at delivery and fell back to a fresh spawn (full context re-acquisition, the token drain). Both worker-comms seams (re-dispatch + halt/resume directives) now deliver via the V1 /session/:id/message route, DETACHED (context.WithoutCancel + bounded budget), with a 10s fast-fail window preserving the fresh-worker fallback on dead sessions. The dead path is compile-blocked from the constructors (boardV1Sender narrowing); wiring pins run against a stub opencode mirroring 1.18.x (V1 live, V2 404).

## [0.44.2] - 2026-10-26

### Fixed — Test hygiene + one client classification: the three release-blocking race families de-flaked (v0.44.1 pipeline abort + PR #1958 red/green pair on identical heads)

- **`TestUsageBridgeStreamResynced_NonBlockingAndCoalesced` — the #1927 recurrence, closed structurally** (test-side; `api/internal/handlers`). The v0.44.1-era CI red (`expected: 1, actual: 2`, 0.11 s) was the shared-key TOCTOU #1927's marker-clear could not close: every harness in the package shared ONE workspace id (`busySnapWS`), the flight-coalescing marker (`busyFlightsInFlight`) is keyed by workspace id, and a leaked predecessor flight's deferred marker `Delete` (which runs strictly after its final publish — potentially after its test returned) deleted the KEY while the successor's first cue had already `LoadOrStore`d its own marker under it, unlocking the successor's rapid re-cues to spawn a second authority fetch. Fix: each harness mints a UNIQUE workspace id (`busySnapWS-<seq>`) — a leaked flight's deferred Delete can now only ever remove its own harness's key; the #1927 construction-time clear stays as a loud guard, and `TestBusySnapHarness_MarkerKeysPerHarness` pins the uniqueness so the shared-key channel cannot be reintroduced silently. Red-first: a planted exact-leak simulation reddens pre-fix main deterministically with the byte-identical CI signature (0.11 s, `expected: 1, actual: 2`); green ×5 post-fix under the same plant.
- **`TestWorkflowExecute_ScriptForwardTimeoutMaps504` — client-side timeout classification made deterministic** (production, `cmd/workspace-agentd`; `controlClient.ScriptExec`). The release-run red (`got 200 script_env_unavailable … read script_exec: read tcp …: i/o timeout`) was the two-clock race UploadApply's §3.3 classification was built to avoid: when the conn arm is DERIVED from the caller's ctx deadline, the parked read's `os.ErrDeadlineExceeded` and the ctx timer fire at the same absolute instant — classifying by `ctx.Err()` alone lets a loaded runner surface the read error while the timer callback has not run, misreading the script-timeout class as transport (HTTP 200 instead of the 504 the mux contract promises). Fix: adopt UploadApply's discipline — `callDeadline`'s `deadlineFired` on a derived arm IS the timeout class by construction; the `ctx.Err()` leg remains for timer-first wakeups. New pin `TestScriptExec_ClassifiesDerivedDeadlineAsTimeout` (accept-but-never-answer supervisor + 300 ms budget) holds the contract.
- **`TestUploadApply_ConcurrentWallTime` — wall-ratio discriminator replaced by seam overlap** (test-side; `cmd/workspace-agentd`). The 20:53Z CI red (`concurrent 4 applies took 195.8ms — near the serialized baseline 231.4ms`) false-failed on a runner whose -race CPU contention slowed the four concurrent 1 MiB copies ~4× while the applies were in fact fully parallel — the ratio bound made the serialized and concurrent phases load-biased in OPPOSITE directions. The pin now measures what it exists to prove: the rename seam's CONCURRENCY high-water mark (each apply holds the seam 50 ms — pure timer parking, no CPU), which is exactly 1 under the #1539 applyMu serialization signature and ≥2 when applies overlap, immune to copy-speed scaling. Mutation-verified: re-adding a serialization lock around `Apply` reddens deterministically (`max concurrent seams: 1`).
### Fixed — board bounce round-trip (#1959)

- **Verdict-driven bounce refusal (mint→stamp window)**: a fail verdict on an
  in_review row holding a live reviewer-persona claim returned
  `applied:false, refused:stage_transition` whenever it fired before the reviewer's
  async assignee spawn-stamp landed (~90s in prod) — and since the #1947 lapse-clear
  that window recurs on every reviewer lapse→re-arm cycle, so prompt reviewers (the
  normal case) NEVER bounced. The manual in_review→in_progress move refused through
  the same guard. The bounce now reads `tasks.implementer_session` (migration
  000051): the ORIGINAL implementer captured at the in_progress→in_review forward
  exit, preserved through the whole review lifecycle, immune to the reviewer
  claim's mint/stamp/lapse churn.
- **Bounce-target semantics (owner ruling)**: a fail verdict re-dispatches the
  ORIGINAL worker — the fresh claim token + the embedded verdict chain (findings as
  iteration history) delivered to the implementer's EXISTING session via the
  session-message seam (`board.WithBounceRedispatcher`, SendAsync — never a
  session:new spawn). A fresh-implementer spawn fires ONLY when the original is
  gone/unresponsive: never-turned (zero turn evidence), delivery failure
  (archived/reaped), or no captured identity. The mint stamps the implementer in
  the same statement (never a token-less in_progress row); attempts stay unchanged
  (a bounce is an iteration, not a failure). #1958's episode-unique RunIDs hold
  across bounce rounds (pinned).

## [0.41.0] - 2026-10-23

### Added — board dispatch durability + stage-machine hardening (the #1832 lane)

- **Board re-arm + stillborn guard** (#1869, #1870, feat/board-rearm /
  feat/board-stillborn-evidence): the reconciler re-arms reclaimed claims
  immediately and records stillborn evidence for zero-message spawn
  failures, so a dead spawn no longer burns a full lease window invisibly.
- **Platform-derived liveness** (#1862, the #1847 ruling): LLM heartbeats
  retired as the primary lease-liveness mechanism; liveness reads
  platform-observed session activity.
- **Board reads criteria** (#1864) and **board tool hardening** (#1863):
  criteria surface on board reads; manager-tool guardrails tightened.

### Fixed

- **#1878** — trigger inline scripts + workflow script nodes execute in the
  session environment (sidecar lacked /tmp, interpreters, gh) (#1885).
- **#1886** — sidebar row cap must not evict live unarchived sessions
  (#1902); deterministic ordering keeps NULL-recency dispatch rows visible.
- **#1882** — delete propagation (#1887).
- **#1842** — upload stream flake: product-race vs test-flake stop-rule
  resolved, race suite de-flaked (#1888).
- **#1844** — run watchdog + secrets dispatch re-register (#1874, #1876,
  #1894).
- **#1846** — chat textbox up-arrow recall no longer fires mid-text (#1875).
- **#1850** — create_session workers keep their minted phrase ids —
  mint-in-create-transaction, DB-column persistence (#1881).
- **#1884** — usage stream resync (#1899).
- **#1832** — cascade integration (#1893).
- **#1860** — e2e harness hygiene: lifecycle error coverage + dead route
  purge (#1903).
- **#1756** — retro completion r4: 7th surface + record corrections (#1900).
- **#1856** — ai-workflows v0.2.24 reapply (#1896).


## [0.44.1] - 2026-10-25

### Fixed — board: episode-unique workflow RunIDs for worker claims (#1957)

- **Re-claimed tasks no longer spawn stillborn workers** (#1957 BUG A,
  live-proven): the spawner's workflow-agent RunID for a plain worker
  claim was the BARE task id — agentd's workflow-agent mux keys charter
  delivery on the (workflow, run) pair, so after a task's first
  dispatch every re-claim (bounce, cooldown re-arm, lapse re-feed)
  re-used the key and the charter was silently dropped: a session
  spawned with zero tokens and lapsed at +15min, forever. RunIDs are
  now unique per episode by construction (task + stage tag + the fresh
  claim token); the dispatch closure is pinned end-to-end over
  interface seams (the reviewer's bypass mutation verified RED).
  BUG B (the reviewer persona's missing toolset) was the stale
  digest-pinned agentd image — rolled to the v0.44.0 build
  (talos-ops-prod#2854).


## [0.44.0] - 2026-10-25
### Fixed — board: creation into terminal epics refuses loud (#1948)

- **`board_create_task` / `board_import_plan` no longer land rows in a
  terminal target silently** (#1948): a task created into a COMPLETED
  epic succeeded with no error and then sat permanently unfed — the
  claim set gates on `e.status='active'` (candidateSQL) /
  `p.status='active'` (eligibleProjectsSQL), none of which surfaced at
  create time; the live evidence sat 20+ minutes before manual
  inspection caught it. Now `CreateTask` refuses (409
  `epic_state`/`project_state`, error naming the epic/project and its
  state, with the remedy — reopen/unarchive first) for terminal epics
  (completed, archived) and archived projects; `ImportPlan` refuses the
  WHOLE transaction for an archived project (its terminal target — the
  tool mints a fresh draft epic, so a terminal target EPIC is
  structurally unreachable there) before any write, all-or-nothing
  preserved. PAUSED epics still accept creates (pause is a scheduling
  lever; resume re-feeds — pinned explicitly), as do DRAFT ones
  (create-then-activate is the documented flow). The guards are
  two-layer — pre-write fast-fail AND an in-transaction re-check under
  row locks (`FOR UPDATE`, the task_start precedent) so a CONCURRENT
  completion/archive between the read and the commit still refuses
  (pinned via deterministic failpoint races); `board_create_epic` into
  an archived project refuses the same way (the sibling seam). MCP tool
  descriptions
  document the guard. Fixture-only adaptations in two kill-tests that
  seeded rows into terminal epics incidentally (intent preserved:
  task_start refusals; requestId idempotency). Reopen-with-audit
  (auto-reactivating the epic on create) was considered and deliberately
  left as a follow-up — refuse-only is the minimal, truthful semantics.
### Fixed — stage-persona spawn defects (#1947)

- **Reviewer persona charter no longer carries the implementer
  trailer** (#1947, the probe-2 live evidence): a persona-bearing
  charter closes on the persona's outcome — the shipped trailer
  ("Work the task to completion … move the task to in_review when
  the work is done") rode the reviewer's charter too, and the
  spawned reviewer executed the task's work and called
  board_move_stage instead of recording its verdict. The
  persona-less charter is byte-identical to today.
- **The verdict channel for spawned reviewers** (#1947): the
  reviewer persona the engine spawns is a WORKER session —
  `board_record_verdict` now exists in the agentd worker registry,
  rides the pod automation seam
  (`POST /internal/v1/automation/board/tasks/verdict`), and is
  guarded by the in_review row's LIVE claim token at the engine
  (the reviewer's own; a wrong or missing token refuses; the
  owner/REST surface is unchanged).
- **Persona lease-lapse now clears the dead claim's assignee** (rc1
  parity; #1947's 03:49Z finding): the in_review lapse pass left the
  corpse assignee recorded while rc1's in_progress reclaim clears
  it — and the #1832 WS4 stillborn guard reads the row's assignee,
  so every re-armed reviewer claimant's heartbeats consulted the
  dead prior worker's zero-turn evidence and were refused (fresh
  claimant every 15 minutes, none renewable). The lapse's accounting
  branch now clears `assignee_session`; the unclaimed no-persona
  convergence branch keeps today's retain-identity semantics.
- **Race pins for the production async spawn shape** (#1947): the
  charter dispatch blocks for the spawned session's first turn, so
  a freshly-granted task sits claimed-but-unstamped and every
  persona mint opens a mint→stamp window — none of which the sync
  spawner tests modeled. New PG-harness pins (gated spawner):
  no-mechanical-flip without a token-bearing move (S1),
  immediate-move containment — one reviewer-persona spawn on
  in_review entry, the parked implementer's late stamp aborted
  (S2), the re-arm heartbeat window (S5), and the verdict-channel
  token guard (S6); all mutation-verified.
### Added — reviewer-persona criteria-met grant (#1946, owner ruling 2026-10-25)

- **Reviewer personas can record criteria-met on their claimed row**:
  ruling #1747 §5's blanket surface separation caught the auto-review
  reviewer persona in the task-worker net — it could verify acceptance
  criteria but never RECORD them met (setCriteriaMet was
  manager-surface-only), so auto-review could not close a task
  end-to-end (the done guard R2 refused the reviewer's →done until a
  user-collaborator hand-set the flags). The owner ruling ("Why is set
  criteria met manager only. It should not be.") grants it, scoped on
  all three axes: **who** — only a reviewer-persona claim,
  distinguished by the #1941 mint's provenance made durable
  (`tasks.claim_persona`, migration 000050 — non-NULL only while a
  persona episode's token holds the row; every non-persona mint and
  token-clearing write NULLs it); **what** — only setCriteriaMet's
  per-criterion flag walk, audited per-criterion (action
  `criteria_met`: index, flag, criterion text, persona name); **where**
  — only the caller's OWN claimed row (live claim-token arbitration
  under the row lock). Surfaced as a worker route on the pod seam
  (`POST /internal/v1/automation/board/tasks/set-criteria-met`) with a
  strict loud vocabulary (any field beyond addressing + token + the one
  check refuses by name), and agentd's `board_update_task` dual-routes
  on claimToken presence (the #1832 WS2 shape). Task-worker
  self-certification REMAINS forbidden — the token-less manager shape
  keeps the tier-1 #1747 §5 refusal byte-identically, and an
  implementer's token-carrying call refuses with the same error class
  (`manager_surface`, the §5 sentence preserved verbatim in the new
  engine refusal text). The default reviewer persona's charter now
  teaches the loop: verify → record flags → move done, zero manager
  touches.
### Added — relay-router aged-arg compaction, the poisoned-context emission cure (#1949)

- **Aged `llmsafespaces_*` prior-call argument stubbing on the BYO resolve
  path** (#1949, the #1849/#1929 follow-up): chat-completion request
  bodies passing through the relay-router get tool calls older than a
  recent window (last N tool calls of any tool, default 30,
  `BYO_AGED_ARG_RECENT_TOOL_CALLS`; 0 = stub all, negative = kill
  switch) rewritten — bulk-first old-shape arguments (the pattern-
  continuation poison #1929 replay-proved: 12/12 runaway; production
  confirmations 2026-10-25) replaced by a one-field note. Call identity,
  tool name, and tool RESULTS are preserved; the recent window is
  untouched; the on-disk session store is untouched (the router never
  persists bodies). Passthrough-safe (anything unexpected forwards
  byte-identical) and idempotent across re-sent turns. Every fire is
  loudly observable: metadata-only log line +
  `llm_relay_byo_aged_arg_{compactions,calls_stubbed,bytes_saved}_total`
  metrics. Ships with the checked-in replay harness
  (`scripts/1949-aged-arg-replay.py`: synthetic poisoned transcript +
  exact-context mode + signature scorer, per the #1849 adjudication's
  regression plan) and the Go discriminator pin
  (`TestAgedArgSyntheticReplayCure`: recorded production runaway shapes
  → compacted → scorer-clean). Live validate-first evidence (13 runs,
  5 legs, glm-5.3): the un-stubbed runaway could NOT be re-fired on
  today's serving path — documented in the worklog as an evidence limit
  of the live leg, with the deterministic pins carrying the regression.
### Added — session bulk variants (#1836, partial)

- **Bulk session archive/delete with per-item result arrays** (#1836's
  session siblings — the lived pain: archiving ~48 sessions cost ~48
  context-resending tool round-trips): `session_archive_bulk` and
  `session_delete_bulk` on the agentd MCP surface (session_archive's
  and delete_session's batch twins — up to 50 refs in ONE call, every
  item one full single-tool delegation: `resolveSessionRef`
  phrase/alias/raw dual-accept, then the pod-identity platform write).
  Contract: per-item `{id, status: done|failed, archived_visibility?,
  error?}` — partial failures per item, never all-or-nothing; one
  malformed id sinks only its own item; batch capped at 50
  (`board.BulkMaxItems`, single-sourced). Idempotent retry: repeat
  archive returns done (the platform seam's root-row write is
  idempotent); delete follows the destructive ruling recorded on #1836
  — absence ≡ miss ≡ foreign, all three the same bare `not_found`
  item. The self-delete guard is per item (`self_delete_refused` —
  the batch keeps processing); done archive items carry #1879's
  `archived_visibility` from ONE shared post-write confirmation read.
  The origin plugin stamps the delete bulk for the guard's injection
  half (lockstep pin extended); the #1816 §2 deprecation notice scans
  array args.
- **Fixed (review r1 F1 + r2 F1)**: the pod-identity internal delete
  route (`POST /internal/v1/session-delete`) classifies the agent-side
  session-not-found verdict as 404 in BOTH authority regimes — the
  adapter's `Adapter.DeleteSession` now wraps `agent.ErrSessionNotFound`
  on a delete-route 404 (the #1340 definitiveness the session-READ
  routes already carried; the Act regime's connect `not_found` was
  already classified) instead of the route flattening every failure to
  502 — live absence renders the bare `not_found` shape the
  destructive-variant retry contract keys on; every other failure keeps
  the honest 502. Both bulk forms carry origin-plugin e2e legs
  (`TestOriginE2E1836_*`, CI-selected).

### Added — board bulk delete variant (#1836, partial)

- **Bulk task delete with per-item result arrays** (#1836's
  delete_task(s) batch — the issue's first-listed board sibling):
  `BulkDeleteTasks` at the engine seam (each item ONE full
  single-task DeleteTask — its own transaction, snapshot-bearing
  audit event, orphan events + `is_blocked` rederive, post-commit
  worker abort; ONE shared `reconnect` flag), rendered on REST
  (`POST /api/v1/me/tasks/bulk-delete`), the agentd manager surface
  (`board_delete_tasks` — delete IS a manager action; only
  claim/create carry the owner-only boundary), and the external
  platform MCP (`board_delete_tasks`). Delete-variant retry
  semantics: absence ≡ miss ≡ foreign — all three render the same
  bare `not_found` item (never disclosed, never a conflict on
  re-submit); done items echo `orphaned_dependents`/`reconnected`.

### Added — board bulk claim/complete variants (#1836)

- **Bulk task claim/complete with per-item result arrays** (#1836):
  `BulkTaskStart` + `BulkMoveStage` at the engine seam (each item ONE
  full single-task delegation — its own transaction, audit event,
  `board_transitions` row, spawn/directive side effects), rendered on
  REST (`POST /api/v1/me/tasks/bulk-start`, `…/bulk-move-stage`), the
  agentd manager surface (`board_move_stage_bulk` — the bulk claim
  deliberately stays off it: task_start is owner-surface only,
  round-3 #2), and the external platform MCP (`board_start_tasks`,
  `board_move_stage_bulk`). Contract: per-item `{id, status:
  done|failed, escalated?, error?}` with partial failures reported,
  never all-or-nothing; idempotent retry (already-landed items return
  done, not conflict); one malformed id sinks only its own item; batch
  capped at 50. Bulk projections carry NO claim tokens (#1864 ruling
  extension); foreign rows render the same `not_found` item a miss
  renders (never-disclose parity). Validate-first deltas vs the spec
  documented in the worklog.

### Fixed — Test hygiene: the #1922 phrase pins revived after the #1849 atomic-create contract (#1922 lane, validate-first)

- **Three of the five #1930 raw-ID-leak pins were dead on main** (RED on
  the Secrets Integration job at the #1933-merge push, run 40090453099):
  #1904's atomic-create contract (description + ≥1 acceptance criterion
  REQUIRED at create, #1849) landed after #1930 the same morning and its
  "12 direct CreateTask sites" fixture sweep missed the four CreateTask
  fixtures inside #1930's pin files — the guard rejects the seedless
  fixtures before any phrase assertion runs, so the pins die at setup
  and the #1922 leak guards stop executing. Fixtures repaired (charter
  description + one criterion each, asserting nothing new): the
  replay-echo pin (`pkg/board/phrase_read_integration_test.go`,
  CI-visible red) and both SSE pins
  (`api/internal/handlers/board_sse_phrase_integration_test.go` — its
  CI step was skipped behind the board kill-test red, so latent).
  Translation itself verified INTACT on main (all five pins pass once
  fixtures satisfy the contract); mutation-verified the revived pins
  still bite (replay-echo tail translation disabled → `amber-falcon-
  glides` assertion red; SSE actor emission disabled → `amber-heron-
  waits` assertion red). Test-only; no production changes.

### Fixed — Test hygiene: the usagestream resync/flight family no longer reddens on byte-identical content (#1927)

- **Cross-test contamination through two package-global state cells
  rooted out, test-side only** (the #1910/#1916 discipline extended to
  the whole family). The `TestUsageBridgeStreamResynced_*` /
  `TestStreamUserEvents_ConnectPathFlightNotCoalesced` family reddened
  ~2/5 in the wild because (A) the per-IP SSE connection budget
  (`sseConnCounts`, 10/min per loopback IP) is shared by every
  SSE-connecting test in one test process — in-process stress
  (`-count>1`) and fast family+neighbors runs exhaust it, and the 429
  JSON body reads to an SSE collector as "no events" (silent 0.00 s
  reds), and (B) the on-demand flight-coalescing marker
  (`busyFlightsInFlight`, keyed by the shared `busySnapWS` id) is
  deleted only in the flight goroutine's defer — a flight finishing
  after its test returns leaks a marker that swallows the next test's
  first cue ("resync flight incomplete before deadline; got []").
  Fixes: `newBusySnapHarness` clears the workspace's stale marker at
  construction and wipes its loopback budget consumption on teardown;
  `collectSSE` starts each connect from a live budget and fails loudly
  on any non-200 (a budget regression now names its status instead of
  masquerading as a missing flight); `ConnectPathFlightNotCoalesced`
  gains #1916's defer-based idempotent park-release (a fatal inside a
  collector while fetches are parked no longer strands the stub's
  `srv.Close` to the 10-minute timeout). Red-first: pre-fix
  origin/main redden 15/20 at `-race -count=20` (exactly the connects
  past the 10/min budget); mutations (neutered budget reset with a
  planted consumed budget; neutered marker clear with a planted stale
  marker) redden deterministically with the named signatures; post-fix
  270 in-process runs + 20 fresh-process runs across GOMAXPROCS 1/2,
  `-race`, and the CI `-short -covermode=atomic` shape: 0 reds.

### Added — Task Board: atomic-create seed validation (#1849 items 1+6)

- **A task CREATE requires a charter and criteria**: non-empty
  description (the worker's charter) and at least one acceptance
  criterion are mandatory at create on every surface (service-layer
  guard; import_plan dry-run refuses seedless nodes the same way —
  the approval moment never blesses one). Updates stay exempt (patches
  clear fields deliberately).
- **Placeholder-class charters reject at the boundary** (#1820/#1814
  discipline, shared vocabulary): whole-value placeholder tokens
  (placeholder, placeholder-removed, <placeholder>, todo, tbd, asdf,
  qwerty — trimmed, case-folded) reject with `text_rejected` in title,
  description, or criterion text; prose that merely mentions a token
  passes, short legitimate payloads pass. send_message's guard now
  delegates to the ONE shared set (pkg/board).
- Composes with #1837's guardrails: caps and corruption scans run
  first, the seed contract second — a corrupted OR seedless create
  never stores. agentd's board_create_task description teaches the
  contract (Layer 2).
### Fixed — Automation: auto-disable disarms webhook triggers; the routine path's circuit breaker stops wedged-outage hammering (#1834)

### Fixed — Board reads: assignee/actor session ids emit the phrase at the read edge, never the raw harness id (#1922)

- **Task Board public reads translate `assignee_session` and
  `board_events.actor.session_id` to the #1756 session phrase at the
  platform service read edge** (#1922, the #1919 Part-2 audit's filing):
  task drawer/read/list/search, health leases (both perimeters), the
  agent-surface projections (`board_list`/`board_health`/worker
  `board_read` — the manager MCP pass-through rides the same seam),
  stage-move/verdict/pause/resume/update echoes, the task audit timeline
  (`GET /me/tasks/:id/events`), and the SSE `board.event` actor. Stored
  rows stay canonical forever — `scanTask` and the internal consumers
  (bounce aborter, reconciler, stillborn guard, halt/resume messenger)
  keep the raw harness id; `board_events.actor` rows are never rewritten
  (read-time translation on the response copy only).
- **Degraded posture follows the #1817/#1821 SSE precedent**: phrase
  when the `session_index` knows the session (project target workspace,
  bounded ≤1 consult per distinct workspace); the raw id + additive
  `assignee_session_deprecated` flag while the design-0066 registration
  seam has not yet observed the session (never worse); the actor's flag
  is `session_id_deprecated` in `markDeprecatedSessionID`'s exact shape.
  No `internal_assignee_session` — no consumer demonstrated correlation
  need.
- **Review round 2 closings**: requestId-replay echoes (CreateTask's
  outcome-id path, RearmTask's tail reload) and the TaskStart echo's
  embedded task copy translate identically; the SSE `board.event`
  payload leg (delete/cascade task snapshots) translates alongside the
  actor in one bounded consult.

### Fixed — Session-ID emission: the agent-message sentinel carries the phrase, never the raw harness id (#1919)

- **The delivered `agent-message-v1` sentinel's `fromSession` emits the
  platform 3-word phrase** when the agentd short-id replica knows the
  mapping — the last un-migrated id emission in the injected-origin
  flow. The send_message result fields already phrase-emitted
  (#1756/#1806); the sentinel still carried the resolved canonical
  `ses_…` into the recipient's transcript and the frontend origin
  badge regardless of replica warmth. Validation (by-ID probes),
  the self-send guard, and the #1530 recovery comparisons stay
  canonical; a phrase-valued `fromSession` remains a valid reply
  address (resolution accepts short ids). The raw form survives only
  the degraded cold-replica window, flagged by the result's
  `origin_deprecated` — the #1756 §1 contract every other emission
  already follows. The origin plugin's wire attestation
  (`lsp_injected_session`) keeps the canonical form per the #1920
  ruling (agentd-internal, never model-visible).
- **Audit**: the accompanying sweep classified every raw-ID surface —
  SSE/REST/MCP emissions clean (phrase edge + additive internal ids +
  deprecated flags); board surfaces (`Task.assignee_session`,
  `board_events.actor.session_id`) leak raw and are filed as #1922
  (fix carries design choices); `X-Session-Ref-Resolved` and the
  engine↔agentd envelopes are by-design canonical.

- **A disabled trigger's webhook deliveries are absorbed, never
  executed.** The cron claim already filtered `enabled=false`, but the
  webhook receiver minted executing fires for disabled triggers
  regardless — so auto-disable (the `consecutiveFailures` /
  `autoDisableAfter` circuit) was decorative on the webhook route.
  During the 2026-10-21 routine-path outage (01:20–22:54Z, the
  headless opencode invocation surface wedged post-OOM across
  workspaces), an auto-disabled trigger (pr-monitor-sweep: ~30 failed
  fires, `cf=0` under the pre-#1878 accounting) kept dispatching the
  wedged path on every signed delivery — the platform's own breaker
  could not stop the bleeding it exists to stop. The receiver now
  checks `trigger.Enabled` after HMAC/skew/dedup (auth-first: no
  unauthenticated oracle for trigger state) and records a
  self-explaining `skipped` fire (`{"reason":"trigger_disabled"}`) with
  a 202 — a non-2xx would make GitHub-style senders retry-storm a
  trigger the platform just disarmed.
- **The pending-fire drain skips disabled triggers too** — a fire
  minted before the disable (a delivery racing the auto-disable, or
  pre-fix residue) no longer rides `processPendingRoutineFire` into
  the agent leg. The gate-closed discipline applies: absorbing is not
  failing, so no failure accounting, no counter movement.
- **The workflow shape's residue is gated at run execution** — a run
  minted before the disable claims into the Reconciler, which now
  re-checks the owning trigger and CANCELS the run (named reason
  `trigger_disabled`, before workspace activation — the expensive leg)
  with the audit mirrored onto the run's fire row. A trigger row that
  cannot be confirmed disabled (store fetch error, trigger gone) is
  not a disable verdict: the run executes as before.
- **Re-enable-while-pending semantics (stated per review):** a
  delivery absorbed while the trigger was disabled — at the receiver
  gate, or as a pending fire skipped at the drain — is consumed, never
  replayed after a later re-enable. Stale deliveries executing late
  would be worse; owners re-arming a trigger send a fresh delivery.
- **The outage's error shape is pinned fail-loud**: a retry-exhausted
  `script_failed` / `"opencode returned 500"` envelope (every attempt,
  the exact 15–25s class the investigation recorded) fails the fire,
  carries the code+detail verbatim into the audit, and counts toward
  auto-disable exactly once — the #1441/#1878 accounting family,
  extended to the retry-exhausted agent-leg shape.
### Fixed — Longhorn RecurringJob snapshot cron invalid day-of-week; deploy-tree cron validity guard (#1905, cross-repo)

- **The `default-snapshot` RecurringJob's cron `0 1 * * 8` is corrected
  to `0 1 * * *` (daily 01:00)** in lenaxia/talos-ops-prod
  (`kubernetes/apps/storage/longhorn/app/recurring-jobs.yaml`,
  PR talos-ops-prod#2795). Day-of-week 8 is outside the valid 0-7
  range — `8` being the missed-Shift form of `*` (Shift+8) — so
  Longhorn's robfig parser rejected the job and scheduled snapshots
  never ran as declared. The daily cadence matches the job's own
  `dailySnapshot` label (sibling convention: `0 0 * * 1` ↔
  `weeklyBackup`); intent verification posted to the issue. Owner
  ruling: the Longhorn recurring-jobs/backup posture is intentionally
  dormant (prod backups run on Kopia via the kyverno
  snapshot-cronjob-controller path) — this is latent correctness of
  the declared manifest, no re-enable.
- **A red-first deploy-tree cron validity guard** now parses every
  literal cron expression under the ops repo's `kubernetes/` tree
  (`cron:`/`schedule:` string fields) against a 5-field validator with
  standard ranges (minute 0-59, hour 0-23, dom 1-31, month 1-12, dow
  0-7) — the same class as the platform trigger validator. Six-field
  CloudNative-PG schedules validate seconds 0-59 plus the standard
  five; `@`-shorthands form-checked; sops ciphertext and `${...}`
  templates excluded; unparseable files frozen behind an explicit
  allowlist; walker-regression pins (harvest floor + longhorn
  coverage) prevent vacuous passes. Red pin `733bce3d` (guard alone:
  1 failed, 55 passed — failing exactly on the dow 8), green
  `6d9a5aa3` (56 passed).
### Fixed — carrier-reap follow-ons: kind discriminator, drain tombstone visibility, restart posture (#1901)

- **The #1882 carrier reap bypass now admits ONLY platform-deleted
  carriers.** The blanket "any `session_origins` mark admits a
  history-bearing row past the reap guard" verdict could not tell an
  ephemeral carrier (reap-admissible: its absence from the harness is
  platform policy) from a PRESERVED session's persistent mark
  (`preserveSession: always` / `on_failure`-failed) — a harness store
  reset would have reaped the preserved session's history row, the
  exact `kept_for_operator` scenario for it. Migration 000046 adds
  `session_origins.kind` (`'carrier' | 'session'`, DEFAULT `'session'`
  — the fail-safe backfill: stale pre-migration carrier marks stop
  being reaped rather than risk wrong deletion); the engine records
  the session's fate at mark time (`propagateCarrierDelete` →
  carrier, `recordRoutineSessionArtifacts` → session) and the store's
  carrier-marks lookup feeds both reap paths (reconcile plan +
  read-path) — preserved marks are unreachable at the guard.
- **The session-index drainer no longer re-mints deleted sessions'
  rows.** A queued message-count event whose session was deleted
  between enqueue and drain previously applied unconditionally: the
  phrase-bearing INSERT leg birthed a fresh visible ghost row
  (`message_count ≥ 1` → reaped never — the #1882 harm at drain-race
  rate). The drain now consults the wsstate tombstone (both legs —
  live and shutdown flush; nil-unwired keeps pre-fix semantics) and
  drops tombstoned events as a queryable
  `session_index_events_total{outcome="drain_skip_tombstoned"}`
  outcome; the consult inherits the Redis store's fail-closed outage
  posture (an outage suppresses re-mints rather than minting).
- **Restart posture pinned.** API restarts wipe the in-memory
  tombstones and the known-registered LRU; a late pod event can
  re-mint a dead carrier's row (accepted per the store's design). The
  durable `kind='carrier'` mark survives the restart and the reconcile
  reaps the re-born row — the converging backstop, now pinned.

### Fixed — session_index.message_count drift to 0 on live sessions: listing serve-through, loud skips, and rebuild rotation (#1880)

- **The sidebar's session list now serves the HARNESS-walked message
  count for the drift class** (board/dispatch-spawned sessions whose
  message stream never traverses the API proxy — `message_count = 0`
  with a full harness history, the 10-row live evidence). The listing
  route walks the count BY ID (immune to the #1452 list-visibility
  gap), serves it on the wire in place, and persists it through the
  rebuild seam — converging across listing polls (budget 3/request,
  never-walked-first rotation, 5-minute unchanged-row cooldown); a
  failed walk serves the index value and re-arms (no tracker entry),
  a failed persist still serves the truth and retries. Reaching every
  row is unconditional: #1886's uncapped `ListSessionIndex` removed
  the 100-row page cut that previously hid NULL-`last_message_at`
  rows past the budget.
- **Every rebuild skip is now attributable.** `count_pass_ran` (the
  denominator — its absence under sidebar traffic means the pass is
  never scheduled, the issue's third skip class),
  `count_skip_not_present` (list-invisible count-zero rows, the #1452
  gap), `count_skip_pass_no_list` (harness list failure), walk
  failures Debug→Warn with row identity, and the rebuild rotation:
  the pass window advances `(passIndex × K) mod N` per 30s cadence
  bucket, repairing the stationarity defect where the same first-K
  NULL rows were re-walked every pass while the starved tail never
  converged.

### Added — zero-fill corruption: detection, push guard, and flush belt (#1808)

- **`POST /api/v1/workspaces/:id/fs-audit` — fsck-style detector for
  the zero-fill corruption class** (files silently replaced with NUL
  bytes at preserved length; the second sandbox-filesystem corruption
  class after #1793, which reached the REMOTE via a pushed commit).
  The engine (`pkg/fsaudit`, executed by agentd on the PVC view —
  same topology as #1601 disk-recover, including the sidecar
  control-socket leg) flags a file only on the exact signature:
  `size > 0` AND 100% of content bytes NUL AND non-sparse
  (`st_blocks*512 >= size` — ftruncate/seek-created all-NUL files
  report `sparse`, never flagged: the false-positive trap a naive
  zeros-grep walks into). Response-only (the #1601 ruling, inherited:
  the scan writes nothing); bounded (4KiB-chunk reads with early exit
  — clean files cost one chunk; per-file 64MiB / total 256MiB read
  budgets, defaults overridable per request); honest about
  incompleteness (an all-NUL file larger than the per-file cap reports
  `suspect` — 100%-NUL unconfirmed — and an exhausted total budget
  sets `truncated` rather than masquerading as a clean tree). Request
  roots are grounded INSIDE the workspace (deny-by-default: no root
  can point the scan elsewhere). Zero-filled bytes are unrecoverable —
  the report's job is visibility (rebuild the dead files from source
  or a fresh clone), not repair.
- **Pre-push guard: all-NUL blobs no longer reach the remote.** The
  runtime base image installs an executable `pre-push` hook via git's
  template dir (`/usr/share/git-core/templates/hooks/pre-push`), so
  every NEW `git init`/`git clone` in a workspace gets it active
  (existing clones untouched — new-clone-forward rollout). The hook
  scans the pushed range's blobs (`git rev-list --objects` +
  `cat-file`) with the same all-NUL signature — git cannot notice the
  class itself (an all-NUL blob is valid zlib data). Doctrine mirrors
  the #1793 belt's never-worse rule, both directions pinned: fail
  CLOSED on positive detection (the dead-file list is printed with
  recovery guidance; the remote is the last unclean copy), fail OPEN
  on any scanner/tool error, and `LLMSAFESPACE_PREPUSH_AUDIT=0` is
  the documented opt-out for legitimate all-NUL files.
- **Shutdown flush belt (the H1 window).** The suspend path (pod
  delete → bounded graceful termination → unmount → CSI detach) never
  proactively flushed dirty pages — the platform-controllable slice
  of the ext4 delayed-allocation hypothesis (an unclean stop can
  persist i_size while data blocks never land: zero-fill at preserved
  length on the next mount). Both agentd shutdown paths that hold the
  RW PVC view (single-container `runShutdown` and the sidecar-mode
  supervisor) now trigger a filesystem-wide writeback flush as their
  last act, bounded at 10s — the kernel completes a triggered
  writeback asynchronously even after the triggering process exits,
  so the bound can never hang shutdown.

### Fixed — board heartbeat: server clock bounds client-observed stamps (issue #1847 PR1, the C1 incident class)
- **A future-stamped `observedProgressAt` rejects outright**
  (`invalid_input`)**.** During the 2026-10-22 board dogfood a worker
  hallucinated a timestamp ~7.5h into the future; the server accepted
  it as progress evidence and stored it as the lease's progress
  watermark — which then became unrenewable by construction (every
  honest later observation failed the moved-watermark evidence gate),
  locking a live worker out of its own claim. Stamps more than
  `heartbeatFutureTolerance` (2m) ahead of the server clock are
  estimates, not evidence, and no longer touch the watermark or the
  lease.
- **Mild future skew clamps to the server clock** (a future stamp is
  never stored — the poison direction only); honest clients with
  drifting clocks keep extending. Past-skewed stamps remain
  client-trusted until the #1847 rework retires worker-declared stamps
  as the liveness input entirely.
- **Already-poisoned watermarks self-heal, one-shot**: a stored
  watermark reading future (pre-fix damage, or DB-ahead/app-behind
  clock skew) reads as stale, so an honest present-t observation
  extends once and overwrites it; a re-sent identical stamp does not
  extend again — the C1 lockout cannot recur against repaired rows.

### Fixed — Automation: platform-deleted sessions stop haunting the sidebar (#1882)

- **Every session delete now propagates.** Routine-trigger fires used
  to mint an ephemeral "carrier" session per fire (deleted seconds
  later) whose deletion announced itself nowhere — no
  `session.status: deleted` event, no tombstone, no `session_index`
  cleanup — while the live event stream indexed the carrier during
  its brief life. With watch triggers live that was ~75 ghost sidebar
  rows per hour that vanished only when clicked (and history-bearing
  rows survived even clicks). All platform-initiated deletes (agentd's
  ephemeral teardown, the engine's authorized deletes: PreserveOnFailure
  success cleanup, superseded retry attempts, DAG node-retry cleanup)
  now run the same effect sequence as the user delete route, with
  agentd reporting the deleted session's id on the node envelope
  (`deletedSessionId`) so the engine can act on it; the carrier is
  also origin-marked first so a partially-failed cleanup still
  self-heals via the reconcile. Belt-and-braces on the read path: a
  new durable `session_index.deleted_at` death mark (migration 000045)
  keeps a lingering row out of the session list even when the row
  delete itself fails. The #1340 reconcile now reaps
  `session_origins`-marked carrier rows even with history (the
  harness-store-reset exception does not apply to platform carriers —
  the #1850 by-ID probe confirmation still gates every reap), so
  accumulated marked residue drains without manual surgery.

### Fixed — chat UX

- **Mobile is no longer stuck on the first of several queued agent
  questions** (#1845): every pending ask used to render as a stacked
  card in the message stream, which on a phone viewport surfaced only
  the topmost card with no indication more were queued — and the stack
  orders newest-first, so the surfaced card was the NEWEST ask. Mobile
  now presents ONE ask of each kind at a time, the OLDEST pending
  (first-seen order — the provider's standing semantics; asks seeded
  from one fold snapshot now carry strictly-monotonic first-seen stamps
  so same-batch asks can never tie and leak insertion order through the
  newest-first sort), with a "Question 1 of N — answer to see the next"
  queue-depth line; answering or dismissing advances to the next ask
  automatically. Desktop rendering is unchanged.
- **Up-arrow history recall no longer destroys the in-progress draft**
  (#1846): the Composer's Up-recall guard checked only the caret's LINE
  (any column of line 1 qualified), so pressing Up with a non-empty
  single-line draft swapped the entire draft for the previous message —
  silent user-data loss. Recall now fires only from a collapsed caret at
  the very beginning of the buffer (position 0 of line 1 — the opencode
  TUI buffer-boundary rule the guard was always meant to mirror); any
  other caret position moves the cursor and leaves the text untouched.
  A selection, even one starting at position 0, collapses rather than
  recalls. The empty-input recall gesture and the caret-at-0 recall are
  unchanged; Down-navigation is unchanged.

### Added — workflow_dispatch outage levers for PR-triggered workflows (#1844, PR 1 of 2)

- **`pr-review.yml` is now dispatchable — with a guard, not a bare
  trigger.** The reusable ai-workflows review workflow at v0.2.23 keys
  every step on `github.event.pull_request.*`; a naive dispatch would
  run it with EMPTY PR context (burned LLM round, verdict check against
  an empty SHA). The reusable job is therefore pinned
  `if: github.event_name == 'pull_request'` and dispatches land in a
  new `dispatch-recovery` job: resolve the PR (input or auto-detect
  from the dispatched ref), noop if the head already carries a bot
  verdict, else post the #1844-namespaced fault comment (deduped per
  head SHA on the `<!-- run-watchdog: fault sha=... -->` marker shared
  with the automated sweep) and re-dispatch `ci.yml` on the branch —
  the recovery verified live during the 2026-10-23 branch-scoped
  suppression. Forcing an actual AI review round from inside this repo
  remains impossible at v0.2.23 (documented in the workflow header);
  the levers stay an admitted `/review` comment or an empty
  `ci: retrigger` push.
- **`secrets-integration.yml` gains a bare `workflow_dispatch`** — its
  changes-gate keys on `event_name != 'pull_request'`, so a dispatch
  always runs the full suite, exactly what an operator forcing
  recovery wants. `ci.yml` and `posture-gate.yml` already had dispatch
  (ci.yml's is the verified lever); e2e-pr.yml is noted for its owner
  lane.

### Added — run watchdog: automated detection + recovery for dropped synchronize events (#1844, PR 2 of 2)

- **A zero-run PR head no longer stalls silently.** Every 10 minutes
  the new `run-watchdog` sweep enumerates open PRs; a head ≥15 min old
  carrying ZERO total check-runs (pr-review.yml is the universal
  check-runs producer — every pull_request, no branch/paths filter)
  and no Actions skip marker is a #1844 delivery fault → namespaced
  comment on the PR (tagging #1844 so instances accumulate as
  evidence; deduplicated per head SHA via the `<!-- run-watchdog:
  fault sha=... -->` marker — the identical literal pr-review.yml's
  dispatch-recovery shim posts once that PR merges) +
  `workflow_dispatch` of ci.yml on the branch — the recovery verified
  live during the 2026-10-23 branch-scoped suppression. Auto-retrigger
  is OPT-OUT (label `watchdog:no-auto-retrigger`) and HONEST about its
  cost: a dispatched ci.yml run pushes a sha-/ts- image set from the
  unmerged branch, so amplification is capped at exactly-once per head
  SHA (the dispatch consults the same per-SHA marker as the comment),
  and the predicate clears once the dispatched run registers
  check-runs. The default stays ON because the fault is silent and
  GitHub-side — an opt-in default would have caught zero of the four
  documented instances.
- **The detection predicate lives in tested Go, not bash**
  (`pkg/runwatchdog`, red-first: the skip-ci, dedup, label, and
  comment-contract tests were verified failing against the naive
  age+zero-runs baseline before the full predicate landed;
  `cmd/runwatchdog` is a thin stdin→stdout caller; the workflow only
  gathers inputs and executes the decision — the numbering-gate
  pattern). Dry-run against live repo data caught the still-suppressed
  probe branch (PR #1873, head 75 min, zero runs) as a fault on its
  first pass.

### Fixed — Session phrase IDs are persistent by construction: write-once column, phrase-bearing row births, spawn-window reap grace (#1850)

- **create_session workers can no longer be re-phrased after spawn.**
  Five reproductions showed platform-spawned workers losing the
  3-word phrase minted at creation after their first turn —
  `id_deprecated` on the original id, send_message to it failing
  with 500, and the session's addressable identity collapsing onto
  its 2-word harness slug. Root cause was lazy settlement in three
  cooperating layers: six row-creating session_index upserts inserted
  WITHOUT the phrase (any write landing on an absent row birthed a
  phrase-less row, later backfilled with a FRESH mint); the #1340
  reaper's message_count==0 guard was armed for exactly the spawn
  window (a platform-spawned worker's prompt delivery is a pod-local
  POST the API never sees, so the count stays 0 through the whole
  first turn — two harness-list misses reaped the LIVE row and
  orphaned the phrase); and the post-death resurrection re-minted a
  different phrase. The fix is persistence-by-construction: every
  row-creating upsert now carries a Go-minted phrase in its INSERT
  leg (the phrase is born in the same statement/transaction as the
  row; the ON CONFLICT legs never touch short_id, so an existing
  phrase always wins), migration 000044 pins short_id WRITE-ONCE at
  the DB level (a trigger refuses changing or NULL-ing a minted
  phrase; identical rewrites and the legacy NULL-backfill stay
  legal; helm mirror byte-identical), and the reap guard refuses
  count-zero rows younger than 15 minutes (a fresh session is not a
  ghost; aged rows keep the #1340 hygiene verdict — stillborn rows
  now converge one grace period later, a deliberate, documented
  trade). Phrase minting keeps the registration seam's ruling-3
  collision discipline (deterministic counter suffix) on every birth
  path. Known effect: the grace window shelters genuinely stillborn
  rows for the window's duration. The id_deprecated marker remains
  only for legacy rows and the degraded emission window.

### Fixed — Trigger inline scripts + workflow script nodes execute in the workspace container (#1878)

- **Scripts run in the environment the sessions run in (owner ruling,
  2026-10-23).** Both trigger inline scripts (the `script` gate and the
  legacy `script_path` pre-script) and workflow script nodes executed
  inside agentd's own process — in sidecar mode
  (`controller.agentdSidecar.enabled`) the FROM-scratch uid-2000
  container with no `/tmp`, no interpreters, no `gh`, and a read-only
  `/workspace`: workflow nodes failed `script_env_unavailable` and the
  deployed trigger path failed SILENTLY (probe fire `delivered` in
  0.77s, sentinel never created). Script execution now runs in the
  WORKSPACE container in both topologies: single-container executes
  in-process; sidecar mode forwards the handler over the design-0051
  control socket (`script_exec` method — the `upload_apply`/
  `disk_recover` long-held pattern) to the workspace-container
  supervisor, which runs it via `scriptwrap` with the opencode spawn
  environment (`opencodeBaseEnv()` — secrets-env sourced, redact PATH
  prepend — plus the live spawn delta), so interpreters, mise shims,
  `gh`, the credential belt, and `GH_TOKEN` resolve exactly as they do
  for session tool children. `scriptwrap` gains `ExecuteWithEnv` (env-
  explicit exec); the local EnvCheck text now names the single-container
  cause.
- **Script-only fires never mint a carrier session.** The #1812
  sessionless early-return tested `ScriptLanguage` only, so a
  `script_path`-only trigger with an empty prompt fell through to the
  agent leg with an empty prompt — one ephemeral carrier session per
  fire (the ~75 ghost-sessions/hour churn #1882 measured). The
  condition now covers every script-bearing, prompt-less shape.
- **Failures are loud in every topology.** The `script_exec` closed
  error enum (`bad_request`, `script_env_unavailable`, `script_failed`,
  `script_timeout`) maps onto the workflow error envelope with
  fidelity (`bad_request` folds into `script_failed` — the local path's
  deterministic-validation outcome, behavior parity); a dead
  supervisor surfaces `script_env_unavailable` naming the control
  socket; the #1812 gate carries script errors into the fire audit's
  `actionResult.gate.error` — never a silent `delivered`. The legacy
  pre-script leg was ErrorCode-blind (HTTP-200 error envelopes read as
  success); it now fails the fire LOUD (error log + accounting), and
  records the cause in `actionResult.script.error` without clobbering
  an open gate's audited outcome (review F1/F-A/F-C — without this, a
  failed `script_path`-only trigger laundered to `delivered` + a
  failure-counter reset).
- The #1455/#1812 nightly e2e contracts flip from "sidecar fails loud
  with `script_env_unavailable`" to "the script executes in BOTH
  modes" (marker + in-workspace side effect asserted). The execution
  environment contract is documented in `docs/api/mcp.md`.

### Fixed — Provisioned SSH keys: the delivery writer validates + repairs the trailing-space corruption class (#1793)

- **SSH git operations no longer die on formatting-corrupt stored
  keys.** A live provisioned key delivered with ONE trailing space on
  every line (PEM markers included) made stock OpenSSH fail with the
  misleading `error in libcrypto` — killing every SSH git operation in
  fresh workspaces while the key material itself was intact. The
  agentd delivery writer now runs a belt at the staging seam
  (`pkg/agentd/secrets`): a structurally clean, parse-valid key (or an
  OpenSSH-format passphrase-protected one — x/crypto reports those as
  `PassphraseMissingError`, which is validity, not corruption) is
  staged byte-identical; anything else gets one strict repair
  (per-line whitespace trim + CRLF normalize) staged only if it parses
  or is OpenSSH-format passphrase-protected — reproducing the clean
  PEM byte-for-byte for the padding-only corruption class (encrypted
  OpenSSH keys included). Other encrypted PEM envelopes (PKCS#8
  `ENCRYPTED PRIVATE KEY`) parse as unsupported in x/crypto and stage
  verbatim under never-worse; garbage likewise. Detection is
  STRUCTURAL, because Go's parser tolerates exactly the
  trailing-space class OpenSSH rejects. The frontend save path
  normalizes ssh-key values on create/update (paste/transport reflow
  cannot reintroduce the class), defense in depth with the belt.

### Added — Task Board: kebab menus + delete flows (#1832 item 3)

- **Kebab menus at all three board levels.** Each project swimlane
  header, epic band header, and task card carries a kebab menu
  (distinct a11y labels; triggers stopPropagation — a kebab click
  never toggles band selection nor opens the task editor).
- **Task delete modal with the 'reconnect dependents to upstream'
  checkbox** (#1747's optional flag): dependents are surfaced
  pre-flight from the read model; unchecked (default) they are simply
  unblocked (each gets an `unblocked_by_delete` audit event), checked
  they inherit the deleted task's direct upstream edges (deduplicated,
  cycle-guarded server-side). Both semantics are pinned at the wire in
  e2e (`?reconnect=true` presence/absence exact-matched) and in
  component tests (API-client args asserted). The delete result
  surfaces as a page notice (orphans listed / `orphan→upstream` pairs).
- **Epic delete surfaces in-flight workers with refuse/force-confirm
  matching the API**: the modal lists the epic's in-flight claims
  (in_progress + assignee, live read model) and its honest cascade
  count; the first attempt never sends force — the engine's 409
  `epic_state` renders inside the modal, and only that real refusal
  reveals the acknowledge-gated "Force delete" (force deletes, then
  aborts each in-flight worker post-commit).
- **Project kebab is archive/unarchive ONLY** (#1747: project delete
  is eliminated) — the menu structurally offers exactly one lifecycle
  item; the absence of any delete item is pinned in both test layers.
- This lane's e2e runs at **E2E_PORT=18521** (registry discipline:
  18517/18519 claimed by sibling lanes; nightly PORTFWD 18083–18093
  untouched).

### Fixed — worklog/migration renumber bot: root fix for the next-free assignment race (#1838)

- **Assignment consults the open-branch taken-set** (the soft layer):
  `repolint`'s worklog numbering pass (`-fix-worklogs`, the post-merge
  bot, `.githooks/post-rewrite`, `make pre-commit-fix`) now skips
  numbers claimed by OTHER open PRs' heads — discovered via
  `gh pr list` + the git-trees API — in addition to the local tree and
  origin/main. Two branches assigning inside one bot-lag window can no
  longer both mint the same number and land it via file-wise auto-merge
  (the 1161x2 / 1164x2 / 1173x2 / 1175x2 class). Discovery degrades to
  the previous main-only behavior offline; the #1807 uniqueness
  invariant stays as the net.
- **New `numbering-gate` workflow** (the hard layer, both artifact
  classes): on every push to main touching `worklogs/**` or
  `api/migrations/**`, re-evaluates every open PR's MERGE tree
  (`refs/pull/N/merge`) with `repolint -numbering-only` (migrations
  sequence + worklog uniqueness — the same gates ci.yml's Lint runs,
  but against the CURRENT tip, closing the stale-green window that
  landed migration 41x2). A PR whose merge tree collides gets a red
  namespaced `numbering-gate` check run on its head (title + summary
  name the collision and the healing lever — never the PR's own lint);
  once healed, a success run replaces the red (clear-on-heal, pinned in
  `gate_test.go`). The decision matrix is pinned in `pkg/repolint`
  (`NumberingGateDecision`), not in bash.
- **The renumber bot is serialized and tip-based** (the CAS layer):
  `worklog-renumber.yml` gains a `worklog-renumber` concurrency group
  (queued, never cancelled), checks out `ref: main` (a queued run
  numbers the CURRENT tip, including the previous run's numbering
  commit — the stale-SHA checkout is how two runs minted 1164 twice),
  and its push is a compare-and-swap: on rejection it rebases onto the
  new tip, re-runs the fix pass (interleaved merges may have added new
  sentinels), amends, and retries (≤3). Git's fast-forward check on
  main IS the lock — no manifest file to conflict or drift. After a
  successful push the bot explicitly dispatches the numbering-gate
  sweep (its own `[skip ci]` marker suppresses the push trigger): in
  the degraded mode where gh discovery was unavailable, the bot may
  have minted a sibling-held number, and the dispatched sweep catches
  it in minutes instead of at the 6h cron.
- **New `repolint -next-numbers`**: prints the next free worklog and
  migration number given local state, origin/main, and open-PR claims —
  the soft layer for hand-numbered migrations (the 41x2 class had no
  bot in the loop; authors get knowledge instead of automation).
- Red-first suite: `pkg/repolint/numbering_race_test.go` simulates two
  (and three) sibling branch trees assigning inside one window and
  asserts the merged tree passes the uniqueness gate; the control test
  pins that claims-blind assignment still collides (the documented
  degraded mode the invariant nets).

### Changed — Task Board: stillborn turn-evidence guard on heartbeats (issue #1832, lane board-stage-hygiene WS4)

- **A heartbeat extension now requires ACTUAL turn evidence when the
  evidence source is installed**: a POSITIVE zero-message report for
  the task's assignee session refuses the extension (the
  lease-keeper-renews-a-stillborn-spawn class — spawn-moment
  `updated_at` alone is not liveness); the refusal carries a `reason`.
  The wall clock reclaims the stillborn's lease through the ordinary
  RC1 path. Source errors fail open (logged) — the narrow fix only;
  the platform-derived liveness rework is #1847's lane.

### Added — Task Board: re-arm, the attempts-exhaustion re-pool (issue #1832, lane board-stage-hygiene WS3)

- **`POST /api/v1/me/tasks/:id/rearm`** (and `board_rearm_task` on
  both MCP surfaces, the pod seam manager route, and the agentd
  manager catalog): a task parked at `pending_input/escalated`
  (attempts at the cap — the engine withheld the grant) returns to
  `backlog` with attempts reset to 0 — a fresh-judgment ledger whose
  pre-reset count rides the `rearm` audit event. The failure overlay
  and cooldown clear (a re-arm is not a failure) and the row is
  claimable immediately. Only escalated rows; other stages and
  origins keep their enumerated transitions.
- **UI deferral is a flagged ticket, not a silent gap** (standing
  directive #20): the REST surface is live for a swimlane affordance.

### Added — Task Board: manager-grade pending_input exits (issue #1832, lane board-stage-hygiene WS2)

- **The pod seam's manager projection gains a manager-grade move
  (`SurfaceAgentManager`)**: `POST /internal/v1/automation/board/
  tasks/:id/move-stage` behind the existing manager belt
  (harness-attested session identity + live-assignee worker refusal,
  fail-closed on omission) — the orchestrator-class in-workspace
  session can now exit `pending_input` rows (the tsk-3do6n458 freeze
  class: → in_progress re-claims, → backlog re-queues with the attempts
  reset), audited with its session identity and a distinct surface
  vocabulary.
- **`board_move_stage` on the agentd toolset dual-routes**: a claim
  token rides the worker projection (wire unchanged); a token-less
  call with an orchestrator-class identity rides the manager path.
  Ordinary workers are unaffected and cannot reach the manager path
  (both gates refuse them).
- **The workspace binding extends to the manager grade**: a foreign
  workspace's rows stay untouchable (403 workspace_binding).

### Added — Task Board: delegated-review completion coupling (issue #1832, lane board-stage-hygiene WS1)

- **A task whose job is to review another task's artifact anchors to
  its subject with the `review-of:<subject-short-id>` tag** (the pr:N
  discipline: the only form the engine consumes, workspace-scoped;
  malformed anchors are inert tags, never guessed).
- **When the subject reaches done — manager move, approve verdict, or
  RC2 external-truth drift — the engine settles its review tasks in
  the same transaction**: criteria ALL met → done (the Done guard is
  never bypassed), with an audited transition plus a deterministic
  `review_complete` event; chained delegation (a review of a review)
  recurses safely over a visited set.
- **Criteria UNMET → NEVER auto-done**: the in_review review task
  parks to `pending_input/drift_review` with a `review_park` audit
  event (the tsk-zbdeufiw class: subject merged, review stranded —
  the pending_input column is the owner-visible surface instead of an
  invisible in_review rot).

### Added — Task Board: agent overview reads + setCriteriaMet safety (issue #1837 P2)

- **`board_list` + `board_health` on the agent manager surface**: one
  project's every task in a single call (stage, claim/assignee, lease
  expiry, paused, blocked, attempts, cooldown columns) with the derived
  READY set (backlog + unblocked + unpaused + not cooling), and the
  workspace's board health snapshot (active leases with expiry,
  cooldowns, pending origins, reclaims, per-project slots). New
  manager seam routes `GET /internal/v1/automation/board/projects/:id/tasks`
  and `GET /internal/v1/automation/board/health` — manager-gated
  (session identity + worker refusal), workspace-scoped (a foreign
  workspace's project is a plain 404).
- **`setCriteriaMet` is `{index, met}`**: check off AND uncheck (the
  legacy bare-integer form still decodes as `{index, met:true}` wire
  compat). Combined use with an `acceptanceCriteria` replace is
  refused ("send one or the other"); out-of-bounds indices are loud
  errors (both were silent before); a CREATE payload carrying
  setCriteriaMet is refused loudly on every surface (never silently
  dropped); create/update responses echo the mutated criterion
  (`mutated_criterion`: index, met, text). All three surfaces (REST,
  external MCP, agent seam) share the service semantics.
- **board_list never carries live claim tokens** (ruling, #1864
  review): the bulk projection renders assignee + lease columns only —
  the claim token stays on the per-task read where the claimant's own
  flow needs it.

### Added — Task Board: emission-corruption defenses + file-backed long fields (issue #1837 P1)

- **Server-side text rejection heuristics on every board write surface**
  (REST, external MCP, agent seam — enforced at the Service layer):
  string-field byte caps (title 512 / description 128 KiB / outcome
  64 KiB / name 256 / criterion 8 KiB / tag 64 ×16), degenerate-
  repetition rejection (a fragment tiling the value, or one line
  repeated, ≥50 times), and raw JSON structural splice rejection
  (`","key":"` adjacency inside string values — the #1832 dogfood's
  silent-corruption artifact; junk-wrapped repeats, line-start
  artifacts, artifacts after unterminated fences, and the tag channel
  included). New guard code `text_rejected` (400 class;
  `content_echo_diff` on task/epic/project create/update responses
  flags stored != submitted, never silent). TERMINATED fenced code
  blocks and balanced inline JSON containers are exempt — legitimate
  markdown/JSON/code is pinned un-rejected by tests; the repetition
  heuristic covers fragments up to 512 bytes (documented bound).
- **File-backed long fields on the agent manager surface**:
  `description_file` (board_create_task / board_update_task) and
  `outcome_file` (board_create_epic / board_update_epic) read a
  workspace file agent-side (loadImages discipline: regular files
  only, O_NONBLOCK open, stat+read caps, UTF-8 gate) and carry its
  content to the platform verbatim — long charters never ride the
  emitted-inline-argument path where corruption lives. Mutually
  exclusive with the inline field; a `*_file` key on the wrong tool
  is refused loudly.

### Added — Task Board: task audit timeline + drawer (issue #1832 item 4)
- **`GET /api/v1/me/tasks/:id/events` renders a task's FULL audit
  timeline** — every `board_events` row scoped to the task (stage
  transitions, claims who/when, review verdicts when present,
  dependency-graph changes, orphan/unblock events), chronological,
  behind the same owner perimeter as the task read (foreign rows are
  plain 404s); optional `?limit=N` keeps the newest N (default 200,
  max 500).
- **`board_task_events` mirrors the timeline on the external MCP
  server** (construction parity — the #1747 rule that every board
  surface lives on every surface): read-only tool, `task_id` +
  optional `limit`, identical rows.
- **The task-detail drawer surfaces the timeline in the UI**: header
  completeness (ids, stage, owner perimeter), criteria, dependencies,
  and the full event feed on one panel.
### Changed — Task Board short ids flip to word phrases (issue #1831, the session-ID playbook)
- **Fresh `prj-`/`epc-`/`tsk-` ids are word phrases** over the #1756
  frozen session lists (same generator via `pkg/shortid`, not a fork):
  `tsk-amber-falcon-glides`, with a deterministic counter suffix
  (`-2`, `-3`, …) arbitrating mint collisions. The prefixes (the
  closed kind map) are kept, keeping board ids pairwise disjoint from
  session phrases (bare 3 words), workspace phrases (2 words + digit),
  and harness slugs. The pre-#1831 random 8-char form
  (`tsk-ab12cd34`) is never minted again.
- **One-release dual-accept window**: legacy random-form rows keep
  resolving on every surface (case-insensitive, as today) and render
  `short_id_deprecated: true` at scan time — every read path carries
  the flag (REST/MCP/agentd render the row verbatim). A later
  migration narrows the CHECK once no legacy row remains.
- **Uniqueness widened to owner-wide for `epc`/`tsk`**: the phrase
  space and the resolution perimeter (workspace-scoped `board_read`,
  user-scoped search) make design 0067's per-project scope
  insufficient — a same-phrase row in a sibling project would resolve
  silently wrong. The per-project UNIQUE constraints remain as DB
  backstops; migration `000043` widens the shape CHECK to both forms.
- **did-you-mean ranks phrase candidates over WORD edit distance**
  (bound 2; the issue's acceptance case `tsk-meek-pony-rides` →
  suggests `tsk-meek-poncho-rides` — character distance 4 was out of
  bound); legacy random ids and titles keep the character ranker (word
  distance degenerates on a single random token). The frontend's
  `suggestBoardItems` mirrors the word ranker.
- **Tool schemas/docs updated**: `pkg/mcp` + agentd registry describe
  the phrase form first (`tsk-crimson-finch-blooms`), legacy forms
  noted as deprecated-but-resolving; `docs/api/mcp.md` `board_get`
  row, `design/0067` §4.1 supersession note, TaskDialog dependency
  placeholder.
### Added — busy-snapshot handshake + EventID-ordered deltas + frontend busy lease (#1821 pieces 2-4)
- **The user-stream connect path emits a `session.status.snapshot`
  flight per Active workspace** (`snapshot_begin` → one snapshot frame
  carrying `{cursor, sessions: [{session_id(phrase),
  internal_session_id, status, derived_busy}]}` → `snapshot_complete`
  with `snapshot_ok`), sourced from the pod's statusz — the same
  authority `GetAuthoritativeActiveSessions` consults, now with an
  ok-typed read so an authority failure reads "keep your state"
  (D10), never an authoritative all-idle. Kills the delta-only fragility
  (class 1): a subscriber joining after a busy flip — or a page refresh
  with no `Last-Event-ID` — rebuilds busy in the connect window, and
  the per-replica replay limitation becomes benign (state converges
  without the delta log). Rows are phrase-keyed through the #1824
  translation discipline (`sessionIndex.Register`, degrade flagged
  `session_id_deprecated`), and the frame carries the broker cursor
  (`UserEventBroker.LastEventID`, read before the authority fetch).
- **`POST /workspaces/:id/sessions/status-snapshot`** — the on-demand
  twin (RequestInputSnapshot pattern, 202 + flight on the user
  stream): the frontend busy lease's authoritative recheck surface.
- **EventID-ordered deltas (frontend)**: session.status deltas apply
  in broker id order against a watermark seeded by the snapshot's
  cursor — a replayed delta at or below the watermark is skipped,
  making application idempotent across snapshot/replay overlap
  (#1781's emission legs unchanged in substance).
- **90s busy lease + one authoritative recheck (frontend)**: latched
  busy entries carry `lastConfirmedAt` (any busy-bearing delta or
  snapshot row refreshes it); expiry after 90s (≈3× the 25s
  heartbeat, above the 60s liveness window) triggers exactly ONE
  recheck per lease window via the status-snapshot trigger — the
  flight's D10 marker decides keep-vs-clear, so an unreachable
  authority holds the badge as unknown, never flips it to idle. The
  ok=true snapshot commit is the authoritative per-workspace
  reconciliation (entries superseded at the cursor clear; fresher
  deltas survive), replacing the REST overlay as the re-seed source
  on reconnect/resync/refresh (the overlay stays as the degraded
  fallback).
- **Review-hardened (PR #1848 r0)**: the statusz session-list
  authority signal (`sessions_ok`, pointer — absent on older pods
  reads ok) so a 200 whose ListSessions failed (agentd's swallowed
  empty slice) reads non-authoritative instead of clearing latched
  busy; delta ordering is now DEDUP-BY-APPLIED-SET + snapshot-cursor
  subsumption instead of a watermark (the broker delivers after
  releasing the shard lock — out-of-order arrivals of never-applied
  deltas must still apply); a stale overlapping flight (cursor below
  the applied evidence high-water) is discarded instead of
  re-latching; REST-seeded and cursor-0 entries are orderable-at-0
  (governable by any snapshot — no permanently-protected classes);
  degraded harness-keyed rows heal client-side through the alias
  seam; the connect-path flight Registers only busy rows (cold-replica
  budget) and coalesces per workspace (one in-flight flight per
  trigger window).
- **Review-hardened round 2 (PR #1848 r1)**: every ordering bound is
  PER-WORKSPACE (a snapshot covers only its own workspace's rows —
  global bounds suppressed other workspaces' never-applied deltas and
  discarded their flights); resync/reconnect RESET the ordering state
  (the broker's id space is per-replica, restarting at 1) and resync
  additionally requests one authoritative busy-snapshot flight per
  affected workspace (the authority re-seed, not just the REST
  overlay); a flight with unhealed degraded rows adds busy but never
  removes (its id join is partial); agent_died / non-Active phase
  invalidate the workspace's open flights (no post-terminal re-latch);
  agentd's ListSessions treats non-2xx as an error (the status-blind
  empty-array decode could still report sessions_ok=true).
- **Review-hardened round 3 (PR #1848 r2)**: the on-demand trigger's
  coalescing moved OUT of the emitter (the connect path always emits
  its own per-subscriber flight — a mid-flight joiner has no backlog
  and was left unseeded); delta ordering is enforced PER-SESSION (an
  out-of-order older transition for the same session can no longer
  overwrite the newer one), and overlapping-flight staleness is
  resolved per-entry (every authority-answered session's watermark
  moves to the flight's cursor — an unrelated session's delta can no
  longer starve the recheck's rows); a degraded busy row blocks
  removal of exactly the entries it may correspond to (matched by the
  additive harness id, now carried on latched entries) instead of the
  whole workspace's removals; a non-authoritative (ok=false / dropped)
  flight schedules ONE authority retry per lease window (the
  post-wipe re-seed previously left no lease to recover with); the
  route is documented in sdks/openapi.yaml (the router↔spec parity
  gate); Playwright e2e pins the connect-path badge (refresh-mid-busy,
  abort-reconnect, down-then-recovered).
- **Review-hardened round 4 (PR #1848 r3)**: the snapshot commit
  reconciles INSIDE the state updater against its fresh `prev` (SSE
  frames dispatch synchronously per chunk — a render-closure read was
  stale within the chunk and could delete a same-chunk newer busy
  re-confirm); idle rows are REGISTERED server-side too (every row
  joins the phrase id space — a harness-keyed idle row could not
  advance a phrase-keyed session's ordering watermark); the degraded
  row blocks removal only of entries it could BE (own harness id,
  reverse alias of the phrase, or a session with no resolved answer) —
  a resolved answer always clears; terminal events (agent_died /
  non-Active phase) also drop the pending recheck and the wipe memory
  (no 90s retry loop for dead workspaces); a dropped flight
  (ok=true, staged missing) schedules nothing; and the charter's
  unknown-hold is delivered end-to-end: the reconnect/resync wipe
  REMEMBERS what it cleared, and an ok=false answer to the post-wipe
  re-seed re-latches it as unknown (never idle) with the lease owning
  a once-per-window recovery cadence — pinned in vitest (fake timers)
  and at e2e fidelity (authority-down never clears a live badge).
- **Review-hardened round 6 (PR #1848 r5)**: the reconnect/resync wipe
  memory is stored orderable-at-zero (a pre-wipe confirm id belongs to
  the old replica's event-id space and could block the new replica's
  authoritative clears forever); a post-wipe session.status delta
  prunes the memory (an ok=false can no longer resurrect state the
  authority already cleared); latching busy evidence hands the recheck
  cadence to the lease (exactly one recheck POST per 90s window — the
  no-evidence pending retry and the lease no longer double-fire); and
  the authority-down e2e now proves the unknown-hold itself (the busy
  delta rides the initial connects only; reconnects answer ok=false
  alone), plus a resync-driven hold e2e.
- **Review-hardened round 5 (PR #1848 r4)**: the resync recheck
  capture rides the state-updater queue (a render-closure read was
  stale within one SSE chunk — a same-chunk busy delta followed by
  resync was never re-checked); a late ok=false after agent_died or a
  non-Active flip arms nothing (no 90s POST loop for a dead workspace;
  Active re-arms service); a degraded harness-keyed idle row beats an
  older phrase-keyed busy flight (the busy row's latch checks its own
  harness-id watermark too); idle snapshot rows are pinned
  phrase-keyed at the wire; and the lost-idle lease recheck is pinned
  at e2e fidelity (open-stream authority, fake-clock lease expiry).
### Added — Task Board: config UI section (issue #1832 item 6, part 2)
- **Settings → Task Board tab**: the user's board-wide defaults editor
  (reviewColumn `off|manual|auto`, autoAssignReviewer,
  defaultWorkerSlots ≥ 1) over `GET/PUT /api/v1/me/board/config`, with
  client-side validation mirroring the server (enum + integer gates
  block the send before any request).
- **Per-project override editors** over `GET/PUT
  /api/v1/me/projects/:id/config`: reviewColumn + autoAssignReviewer
  only (defaultWorkerSlots is a user-level key the project tier
  rejects), Inherit = the key's absence (REPLACE semantics — Save
  sends the override set, `{}` clears to full inheritance).
- **Effective view with provenance**: each project row shows the
  merged effective config, each key marked override vs inherited from
  the stored overrides.
### Added — Task Board: review auto-assign + verdict chain in the next charter (issue #1832 item 5, part 2)

- **Config-gated reviewer dispatch**: when a task enters in_review and
  the project's EFFECTIVE config is `reviewColumn=auto` AND
  `autoAssignReviewer=true`, a reviewer is dispatched DIRECTLY (a
  dedicated reviewer session — never queued behind the global worker
  FIFO; the single-reviewer latency multiplier was the design driver).
  `manual`/`off`/`auto`-without-assign keep today's behavior exactly —
  no event, no dispatch (5-combo gating matrix pinned in the PG
  harness). The intent records a `review_assign` event; dispatch
  failure logs and leaves the manual path intact.
- **The verdict chain rides the next claimant's charter**: after a
  fail-bounce, a fresh claim's spawn carries every prior verdict +
  findings (`Claim.VerdictChain` → the charter prompt renders "PRIOR
  REVIEW VERDICTS" with severity/pointer/criterion-index) — iteration
  history, never a failure count.
- **The reviewer's charter** carries the adversarial-review contract:
  verify each criterion, record ONE structured verdict through the
  forge-agnostic core (`board_record_verdict`), never merge or hold a
  claim.

### Added — Task Board: structured review verdicts (issue #1832 item 5, part 1)
- **The forge-agnostic verdict core**: a validated payload
  (`{verdict: approve|fail, findings: [{severity blocker|major|minor,
  pointer, criterionIndex?}], reviewer}` — criterionIndex
  bounds-checked against the task's criteria; a fail requires at least
  one finding) persisted as an ORDERED per-task record (the verdict
  chain) and applied through the EXISTING guarded stage machine. Forge
  adapters (PR reviews) map INTO the core; they never re-implement it.
- **approve → done STILL passes the Done guard** (ALL criteria met +
  evidence URL). A refused transition is a RECORDED outcome, not an
  error: the verdict persists with `applied=false` and
  `transition="refused:<code>"` — the chain keeps the evidence.
- **fail → in_progress rides the bounce**: a fresh claim is minted for
  the recorded assignee and **attempts are UNCHANGED** — a review
  bounce is an iteration inside the verdict chain, never a
  failure-ledger entry (the amended #1832 semantics).
- **Surfaces (construction parity)**: `POST /api/v1/me/tasks/:id/verdict`
  + `GET /api/v1/me/tasks/:id/verdicts`; external MCP
  `board_record_verdict` + `board_task_verdicts`; OpenAPI paths +
  schemas. Idempotent per `requestId`.
### Added — Task Board: failed-state attribute overlay (issue #1813)
- **A task whose worker attempt failed is now VISIBLE**: every
  lease-lapse reclaim marks `last_attempt_failed` (+1 consecutive
  `failure_count`, `last_failure_at`). NEVER a sixth stage — the
  five-stage vocabulary is untouched; the failed row stays in its
  stage (usually backlog) and carries the marker.
- **Auto-return-to-ready with backoff**: the reclaim parks the row
  behind the existing cooldown gate with doubling backoff per
  consecutive failure (base `board.failureBackoffSeconds`, default
  60s; capped at 1h) — redispatch is automatic, never a manager
  action. A crash-looping task is both visible and rate-limited.
- **Reset on success**: any completed turn (in_review / done entry)
  and the pending_input human exit clear the overlay and count with
  the attempts reset.
- **Truthful marker semantics**: the overlay means an attempt
  actually failed, and ONLY the reclaim writes it (the invariant
  last_attempt_failed == (failure_count > 0) holds through every
  reset). An all-success exhaustion (attempts preserved through
  in_review, cap reached with zero failures) escalates WITHOUT the
  marker — `FAILED ×0` cannot render; the exhaustion signal is
  pending_input with `pending_origin=escalated`, attempts at cap, and
  an `exhausted=true` audit event.
- **Surfaces**: `GET /me/projects/{id}/tasks?failed=true|false`
  (tri-state filter); `board_read`'s `failed` argument (MCP); the UI
  task card carries a `FAILED ×n` badge plus a FAILED filter toggle;
  the overlay renders on every task read (REST/SDK/MCP) and in
  reclaim audit events (escalate events carry exhausted=true).

### Fixed — create_session workers get re-phrased after spawn; 3-word ids must be persistent (#1850)

- **The reconcile reap no longer deletes LIVE sessions off a harness
  list gap.** The #1340 convergence pass treated two consecutive
  harness-list absences as deletion evidence, but the list is not a
  liveness authority for harness/Act-path sessions (#1452: live and
  readable by ID while never listed — exactly the create_session
  spawn class). A fresh spawn's `session_index` row sits at
  `message_count == 0` for its whole first turn, so the row was reaped
  mid-turn; the first turn-boundary event then re-registered the
  session and the single-mint seam minted a NEW phrase — the reported
  re-phrase (old phrase dead: `send_message` to it 500s mid-lane; the
  session re-emits flagged `id_deprecated`). Every reap is now
  confirmed by the by-ID probe first (the send_message `SessionExists`
  precedent — immune to the list-visibility gap): alive-by-ID vetoes
  the reap and resets the miss counter (`reap_vetoed_live`); any
  indeterminate outcome (transport/5xx error, or a sessionless 2xx
  answer) defers it to the next pass (`reap_deferred_probe`); only a
  definitive by-ID not-found reaps, as before.
- **The agentd short-id replica applies registry pulls as a MERGE,
  not a replace.** `putAll` rebuilt the whole map from each pull's
  snapshot: a pull in flight at spawn (the emission-warm worker's 1s
  cadence) returned without the just-registered row and WIPED the
  fresh phrase→harness mapping — the spawned session degraded to
  harness-id emission + `id_deprecated` (worker panes stopped
  rendering it) and phrase-addressed sends lost resolution until a
  later pull. Pulls now upsert (a pull never removes entries): absent
  entries are stale snapshots or deleted sessions — the latter resolve
  to a dead id and fail the `SessionExists` probe cleanly with the
  did-you-mean clause, never a hard error. This is also the honest
  reading of the replica's own contract ("only ever RECEIVES entries"
  — phrases are immutable once minted).
- **Phrase-as-identity contract pinned red-first** on both tiers: the
  spawned session keeps its original 3-word phrase across its first
  turn boundary AND across a stale registry pull (e2e over the real
  create_session + delivery path); a `send_message` addressed to the
  ORIGINAL phrase still resolves and delivers after rename and
  compaction paths; the by-ID reap veto/defer/confirm matrix is pinned
  at the reconcile orchestration. Test-isolation fix (fail on
  unmodified main at `-count>1`): the on-miss pull TTL timestamp now
  resets per test.

### Fixed — builder GOTOOLCHAIN=auto carry + health probes exempt from rate limiting (#1825)
- **The five service builders set `ENV GOTOOLCHAIN=auto`** alongside
  #1819's 1.26.10 digest re-pins (main already carries those, the
  go.mod bump, vite 8.1.6, and every workflow go-version pin): the
  digest remains the pinned base image; auto makes go.mod's minor
  requirement govern the compile, fetching the toolchain through the
  module proxy/GOSUMDB only when it exceeds the image's.
- **/livez and /readyz are exempt from the global rate limiter.**
  The SDK rate-limit canary pins "not rate-limited" for both, and a
  429 on a k8s liveness probe restarts healthy pods — the probes only
  passed pre-#1825 by refill-boundary luck after the canary's login
  burst. Pinned red-first (an exhaustion control leg proves the
  budget is spent — 429 observed on an ordinary route — before both
  probes are asserted: /livez exactly 200, /readyz its typed 503).
### Changed — repolint worklog uniqueness invariant (#1795, ruling c)
- **Duplicate worklog numbers now FAIL `make repolint`** — the new
  `runWorklogUniqueness` check, matching ANY numbered-worklog filename
  (`WorklogNumberPattern`) so historical uppercase-slug files count
  too (two live duplicate pairs — 0498, 0500 — shipped invisibly under
  the lowercase-only slug class; healed here by renumbering the
  non-series member of each pair — final numbers 1170/1167 after the post-rewrite hook bumped one past main's new 1166). Gaps stay warnings:
  historical holes nothing backfills. The post-rewrite renumber-all semantics stay
  (pinned end-to-end through the real hook: every sentinel numbered,
  main-inherited included, all unique) and the falsified "sentinels
  never appear on origin/main" / "collisions cannot occur" comments
  are corrected. The invariant caught one real collision in-flight
  (its own PR's 1161 vs main's lag-window assignment); a second
  (1162) was pre-empted by a manual leapfrog before it could redden.
  Companion security bumps shipped separately: 43a7ba29 (Go
  toolchain), #1828/57495a4c (vite), #1819 (the five builder digests).
### Fixed — agentd send_message rejects placeholder-class payloads (#1814)
- **The delivery boundary now refuses literal placeholder tokens.** The
  mid-write emission-corruption mode (observed across worker sessions
  and the orchestrator) replaces a drafted body with a placeholder
  token as the call fires — the sender rarely notices, and every such
  delivery costs the recipient a turn to diagnose. `send_message`
  validates BEFORE delivery and rejects the narrow exact-match set
  (trimmed, case-insensitive): `placeholder`, `placeholder-removed`,
  `<placeholder>`, `todo`, `tbd`, `asdf`, `qwerty` — with the
  re-compose guidance in the error. NOT a length heuristic: short
  legitimate payloads (`ok`, `x`), probe traffic (`test`, `ping`), and
  sentences merely CONTAINING a placeholder word pass untouched
  (pinned). The tool description teaches the same contract: send the
  complete intended content; re-compose if emission corruption ate the
  draft.
### Changed — platform MCP surfaces flip to phrase session IDs (#1816, the #1756 §5 remainder)
- **The external MCP server (pkg/mcp / cmd/mcp) accepts phrase
  addressing for real.** `session_message` with a 3-word phrase target
  previously worked only by accident: the client's contract-stream
  filter never matched the frames. Post-#1824 the frames are
  phrase-keyed on refreshed pods (harness id additive as
  `internal_session_id`) and harness-keyed on heal-window/legacy pods,
  so the client now admits a frame keyed by EITHER space
  (`sessionMatchKeys`), learning the resolved canonical id from the
  session-ref middleware's `X-Session-Ref-Resolved` response header
  when the edge rewrote the ref — phrase-targeted sends complete from
  live frames in every pod regime, and the deprecated full-id form
  stays functional too (it adopts phrase-keyed frames via the additive
  id). The header is correlation on a response the caller already
  receives under authz (not a session-bearing payload surface) and
  retires with a phrase-only ABI. The pending-question result's
  session id is likewise rewritten to the caller-facing phrase — the
  other id space never leaks into tool output on the phrase path.
- **§2 deprecation notices reach the MCP surfaces.** The external
  server's `session_message`/`session_history` attach the one-release
  notice as a second content block on full/hashed-id inputs — on the
  success path, the send/history error paths, AND the early validation
  errors (missing message/workspace, invalid attachment) — and the
  workspace agentd's tools/call envelope does the same for every
  session tool — including array-shaped `session_read` and
  `session_metadata` scopes that had no object field to carry it, and
  `send_message`'s declared ORIGIN ref (the id the recipient re-uses
  to reply). Parity with the REST `Deprecation`/`Sunset` headers.
- **Degraded rows surface flagged on the external server too**:
  `session_create`'s registration-degraded window now emits
  `session_id_deprecated: true` + the address-by-phrase guidance
  (agentd parity — never a silently-raw harness id).
- **Emission closure on the agentd `llmsafespaces_*` handlers**: the
  #1530 duplicated-argument recovery warning (with a canonical-to-
  canonical origin comparison — a fragment whose embedded origin is
  the same session in the other id space is not a mismatch), the
  multiple-busy refusal, did-you-mean clauses (phrase-only rendering —
  the harness id no longer parenthesizes the canonical address), and
  metadata/compact/send error paths render session ids as phrases
  whenever the replica knows them (ranking stays keyed on the internal
  id). The #1530 recovery itself now accepts 3-word phrase targets —
  phrases are the canonical address and the emission slip follows the
  form callers see. Board manager tools' declared `sessionId` fallback
  resolves phrase refs like every other id-taking input.
- **e2e (the issue's acceptance)**: phrase-targeted `send_message`
  and `abort_session` proven through the real chain — pinned opencode
  binary, real origin-injection plugin, real tool dispatch, warm
  phrase replica — with the harness id asserted absent from results;
  the full-id window still accepts with the notice.
### Added — Task Board: swimlane creation buttons + collapsible epic bands (#1832 items 1-2)
- **Contextual creation per project swimlane.** Every swimlane header
  now carries its own New epic / New task buttons; the New-epic dialog
  is retargeted to the swimlane it was opened from (no dropdown
  selection required — the global toolbar button remains but is no
  longer the only path, and is still greyed at All-projects scope).
- **Collapsible epic bands inside each swimlane**, tasks grouped
  beneath their band (title, short id, per-lane derived progress,
  collapse toggle; default expanded). The band header row is the
  selection surface: clicking it highlights the epic's task cards and
  dims the lane's others (display-only — never filters, never crosses
  swimlanes); double-click opens the epic drawer.
- **The selected epic scopes task creation.** The swimlane's New task
  lands inside the selected epic; with no selection an epic picker
  opens (with a create-epic escape hatch for empty projects).
- **Epics are sourced from the engine's list seam (review round).**
  Bands, the create-task picker, and the scope-switcher chips read
  `GET /me/projects/:id/epics` (#1699's `ListEpics` engine read — the
  client used to infer epic existence from task rows, so a zero-task
  epic vanished after reload and invited duplicate creation). A failed
  epics read renders the board load error, never a silent empty lane;
  task-row derivation remains as the mid-load fallback and this
  session's created epics bridge the POST→refetch window. Filtered
  bands distinguish "No tasks match the current filter." from a true
  "No tasks yet."; creation flows gained unhappy-path unit/e2e rows
  (failed epic/task POSTs keep the dialog open, error rendered, fields
  preserved) and reversion tests for the band-header hit surface and
  the per-lane task routing.
- **E2E port isolation**: the Playwright dev-server port is
  `E2E_PORT`-driven (default 5173, `--strictPort`) so concurrent
  sibling worktrees cannot latch a foreign server; this lane runs
  18519 (nightly PORTFWD_PORT registry 18083–18093 untouched).
### Added — task-detail drawer with the full audit timeline (#1832 item 4)
- **The board's task cards open a detail drawer that renders the task's
  full history.** Header (title, short id, stage, attempts, claim/lease
  with assignee and lease-until, blocked-by with live dependency stage
  chips), the charter and acceptance criteria with met state, and the
  full audit timeline: stage transitions (from→resulting, reclaimed
  flag), claims (who/when via the engine claim row's worker + attempt),
  manual task_start dispatches, structured review verdicts with
  per-finding severity/pointer/criterion when one rides a review-bounce
  move, dependency-graph changes, and orphan/unblock events — plus
  explicit loading/empty/error-with-retry states. The card's primary
  click keeps its edit-dialog behavior; the drawer opens from a
  dedicated ⓘ details affordance.
- The history needed a read seam: the §4.6 SSE board.event projection
  only carries post-subscribe commits, and no REST read exposed
  board_events. `GET /api/v1/me/tasks/{id}/events` returns the task's
  rows chronological ascending behind the same owner perimeter as every
  task read (foreign rows are plain 404s), with a newest-N window
  (`?limit=`, default 200, max 500 — lease heartbeats write a row per
  call, so long-lived claims stay bounded). OpenAPI schemas and the
  frontend client ship with it.
### Fixed — CI flake: TestRequestSessionStatusSnapshot_Coalesces coalescing precondition now established, not hoped for (issue #1907)

- **The `-short`+coverage-suite flake (run 39914818351, "got 2")** was a
  test-design flaw, not a product race: the on-demand snapshot
  trigger's coalescing guard (`busyFlightsInFlight`, an atomic CAS)
  coalesces a second request only **while a flight is running** for
  that workspace — after a flight completes, a new trigger legitimately
  starts a new flight. The old test fired two POSTs "nearly
  simultaneously" and hoped both guards landed inside the first
  flight's sub-millisecond window (the statusz stub answers instantly);
  under CI load the second POST's dial+handler latency exceeded that
  window, the second trigger legitimately spawned its own flight, and
  the monotonic fetch counter read 2 with `assert.Eventually(==1)`
  unable to ever recover (the 2.01 s signature).
- **The rewrite parks the first authority fetch in the stub and fires
  the second trigger only once that fetch is provably mid-flight** —
  the map entry cannot be gone yet (Delete runs only after the fetch
  returns), so the second guard MUST coalesce. Four independent nets
  assert it: the parked-phase fetch count, a stub-side flag on any
  second fetch whenever it lands, a pre-release `snapshot_complete`
  drain (impossible while the only flight is parked), and a
  post-settle cleanup verdict. Mutation-verified red-first at 613238f3
  under BOTH causal classes — a neutered guard and an early Delete
  (the steady-state analogue of what CI load did transiently) — each
  deterministic 3/3 under `-race`. No production code changed; no
  sleeps/retries/skips added.
- Companion verification (no diff): the #1842 upload-stream fix
  (2a300c9d) re-verified on current main — `-race -count=50` green and
  its mutation recipe (threshold → `cap1MiB`) re-confirmed to redden
  both streaming tests deterministically.
- Follow-up hardening of the coalesce pin (lane-1907, PR #1916): (a)
  the parked fetch's release is closed idempotently in a `defer` — a
  require/fatal firing while flight 1 is parked (trigger-2 assert,
  drain verdict, or the park wait itself) otherwise strands the
  harness's stub-server `Close` cleanup until go test's 10-minute
  timeout (proven: injected early-fatal on the merged body panics
  `test timed out after 20s`; hardened body fails cleanly in 0.01 s);
  (b) the pre-release drain now also counts `snapshot_begin` — a
  second flight's begin is published in-process BEFORE its authority
  fetch, so `begins > 1` catches a begin-only mutant flight the
  complete-only drain never sees. Both causal mutations re-verified
  red 3/3 under `-race` on the hardened body (neutered guard; early
  `Delete`), 0.01 s exits; still no production changes and no
  sleeps/retries/skips.
### Fixed — reap-net coverage gap: engine-authorized and DAG-leg carrier deletes origin-mark before effects (#1915)

- **Every effects-bearing session delete the engine authorizes or
  observes now runs the mark→effects→clean discipline** previously
  unique to the Scheduler's `propagateCarrierDelete` (#1882/#1901).
  Pre-#1915, two leg families ran the platform delete effects with NO
  origin mark: `deleteSessionAuthorized` (the caller-neutral core
  behind the routine PreserveOnFailure-success cleanup, the
  retry-intermediate cleanup, and the DAG reconciler's node-retry
  cleanup) and the DAG reconciler's `propagateDeletedSession` (both
  envelope legs — errorCode and delivered). The effects' error return
  is void, so when the effects' session_index writes failed (or the
  effects tail died mid-sequence) the ghost row carried **no carrier
  mark**: the #1901 reap bypass (`ListCarrierOriginMarks` —
  kind='carrier' rows only) could not admit it, and a history-bearing
  kept_for_operator ghost survived until operator review — a
  self-heal coverage gap, not a wrong-reap risk (these are
  policy-deleted sessions, never preserved ones).
- **`ReconcilerStore` gains the origin seam** (`RecordSessionOrigin` /
  `DeleteSessionOrigin` — the structural cause was their absence from
  the reconciler's store interface); the concrete store already
  implemented both, so no store-package change. The authorized-delete
  core takes a deliberately NARROW `SessionOriginStore` (the two
  origin verbs, not a full store interface) so the caller-neutral
  dependency stays minimal; nil degrades to the pre-#1915 unmarked
  behavior for unwired/embedded engines.
- **Fail-safe semantics, mirroring the carrier tail:** the kind=
  'carrier' mark is best-effort BEFORE the effects (a failed mark
  logs; the effects still run — only the reconcile self-heal
  degrades), and the clean after is best-effort too — when the same
  DB outage that failed the effects' index writes fails the mark
  clean, the mark SURVIVES as the reap bypass's admission data
  (pinned). The #1901 item-b invariant is untouched: a refused delete
  (the session survived) writes no carrier mark, and preserved
  sessions' kind='session' verdicts stay invisible to the bypass.

## [0.43.0] - 2026-10-25

### Added — generalized stage-persona claim-then-spawn (owner directive 2026-10-24; #1941)

- **One mechanism, any stage, any persona**: entering a stage with a
  persona configured claims the row (re-claim-class mint: fresh token +
  lease, attempts unchanged) and spawns a fresh session whose charter
  carries the configured agent persona. The dormant parallel
  auto-review assignment path (#1832's token-less, lease-less
  ReviewAssigner) is replaced entirely.
- **Config-driven via `stagePersonas`** (user + project tiers,
  migration 000049; per-KEY merge; an explicit `{}` owns the stage
  mapping outright and is the opt-out the flipped default floor
  needs). Legacy `reviewColumn=auto` + `autoAssignReviewer=true`
  composes as the default reviewer persona — existing stored configs
  keep their meaning.
- **Board semantics preserved**: claim-before-spawn, token-gated
  forward writes, liveness = new progress evidence, FIFO +
  dependencies-only blocking, human-only pending_input exits.
- **Dead-persona-worker healing**: RC1 persona pass with doubling
  backoff, fresh-worker re-arm under the pure zero-config default
  posture, attempts-cap escalation to pending_input; pause doctrine
  respected at scan and mint. The #1832 WS4 stillborn guard composes
  (zero-turn persona workers lapse into the healing loop).
- **Wire surface**: `stagePersonasSet` set-ness field on BoardConfig
  (openapi documented) so settings save-paths never materialize or
  wipe stored maps.

### Fixed

- **#1922 pin deflake**: PayloadAssigneeIDs map-order flake made
  order-insensitive (set compare).

## [0.42.0] - 2026-10-24

### Changed — Task Board: auto-review defaults flipped to on (owner ruling 2026-10-24)

- **The code defaults for review automation are now `reviewColumn=auto`
  + `autoAssignReviewer=true`** (was `manual`/`false` — the #1832
  landing default that left auto-review dormant for every
  freshly-created board project). A fresh project with zero config rows
  now dispatches a reviewer directly on →in_review.
- **Explicit stored opt-outs still win** (back-compat): the flip changes
  only the inheritance floor of the code → user → project read-time
  merge — a deliberate `reviewColumn=manual|off` or
  `autoAssignReviewer=false` at either tier (board-wide defaults or
  per-project overrides) keeps auto-review off; clearing the map
  (REPLACE `{}`) re-inherits the new default. Pinned in the PG harness
  (`TestReview_AutoReviewDefaultOn`,
  `TestReview_ExplicitOptOutSurvivesDefaultFlip`).
- OpenAPI `BoardConfig` documents the new defaults; the Settings
  pre-data display fallbacks match the new floor.

## [0.40.1] - 2026-10-21

### Fixed — v0.40.0 regression: user-stream session events carry the phrase id (#1817, #1821 piece 1)

- **The busy-signal/live-streaming id join is fixed at the user-stream
  and contract-stream edges, within the heal window.** The
  #1756/#1775/#1806 phrase re-keys flipped the frontend's session
  identity (sessions list, history REST) to the phrase space while
  user-stream `session.status` / `agent.question` /
  `agent.question.resolved` events kept emitting the harness id — the
  join missed for every minted row, killing live busy tracking
  (sporadic busy only on degraded rows) and live streaming.
  The API now reverse-resolves at the emission surface: the wire
  `sessionID` is the PHRASE, with the harness id preserved additively
  as `internal_session_id`; agentd's contract-stream frames carry the
  same phrase + additive harness id. A degraded index (no phrase
  minted, or an un-refreshed pod that has not yet learned the phrase)
  passes the harness id through unchanged — never worse, but the join
  is only complete once that heal window closes.
  The API-side consumer also routes the additive harness id through
  every seam (status, resolved input, context usage) so a refreshed
  pod's already-translated frames never re-register the phrase (no
  phantom index rows, context occupancy lands on the harness row).
  agentd's replica warm was redesigned as ONE sync.Once worker (not a
  goroutine per emission) fed by a bounded pending set (hard cap 4096;
  an id already pending is kept, overflow drops the newest id, and a
  dropped id re-enqueues only on its next emission — so a quiet session
  may stay harness-keyed until then or until its next refresh), with
  per-id exponential backoff (1s → 30s cap), a GLOBAL 1s floor between
  warm pulls (distinct newly-seen ids batch instead of pulling once each,
  while a new session still warms within a second), and a single-pass
  prune of the idle TTL and backoff ceiling (the pending cap is enforced
  on enqueue). The worker is bound to the
  process background context and is cancelled at shutdown, where
  runShutdown waits on it for up to 5s; the pull's own 10s context bounds
  the remainder.
  Coverage now spans the dual-id fixture class (mock index rows keyed
  phrase + ABI events keyed harness id, T0.1 phrase-contract pins, the
  T1.6 cross-surface join tripwire), live-goroutine/global-pull-floor/
  backoff pins, and new Postgres-backed integration levels: translated
  authority stream → real consumer → real `usageBridge` → real
  `sessionindex`, the create-via-API registry round trip, the
  legacy-frame phrase translation, and the agentd replica warm against
  the real registry contract. A translation miss on the user-stream edge
  flags the passthrough harness id as `session_id_deprecated` (map-shaped
  `session.status` / `agent.*.resolved` payloads only; the struct
  `agent.question` payload is left intact), and the lifecycle clear call
  sites (idle reconcile, delete, archive, admin abort) are pinned through
  their real paths.
- **Frontend heal-window id seam (#1817, additive).** The app now learns
  per-workspace (harness → phrase) aliases from the additive ids
  (`data.internal_session_id` on user-stream events, `internalSessionId`
  on contract frames), bounded at 512 aliases per workspace with FIFO
  eviction, identity when no pair is known (never worse), with an
  equal-id decoy guard and late re-key of fold rows that arrived before
  the pair. This closes the API-new/agentd-old and API-old/agentd-new skew
  windows. It cannot help when BOTH streams are fully pre-fix (no additive
  id anywhere) — those workspaces still need a refresh/bounce. The
  red-first E2.1/E2.6 Playwright pins drive pre-fix wire shapes on the
  surface under test (composer send + sidebar collapsed-workspace busy
  count, harness-keyed idle clear, reconnect lost-idle wipe, pre-fix
  contract frames in the phrase view, and a non-vacuous same-id decoy);
  they fail on `origin/main` at the predicted assertions and pass with the
  seam.
- **Late-learned aliases now re-key provider activity; snapshot learning is
  batched (#1817, #1824 r10).** When a harness→phrase pair is learned after a
  harness-keyed user event has already latched, `SessionActivityProvider`
  re-keys its session-keyed activity maps (busy, unread, aborted, pending
  actions and prompt content, and the cleared-session ref) through the
  changed workspace's alias table, so the sidebar badges follow the phrase
  without waiting for a reconnect. The contract stream learns only applied
  frames, re-keys the fold only when the alias version moves (PART_DELTA
  stays off the O(all sessions) path), and collapses a multi-pair snapshot
  into a single alias notification and publish via
  `beginSessionAliasBatch`/`endSessionAliasBatch`. The r11 companion commit
  also hoists provider ref mutations out of state updaters so StrictMode's
  double-invoked updaters stay pure and resolves staging maps at commit.

## [0.40.0] - 2026-10-21

### Changed — trust `ai-workflows-propagation[bot]` for AI review + slash commands (#1810)

- `ai-workflows-propagation[bot]` (the ai-workflows propagation pipeline's
  own bot; authenticates with that repo's app credentials) is added to the
  canonical trusted-app-bot allowlist (`canonicalTrustedAppBots`,
  tests/ghaworkflows/gha_callers_test.go) and every gate copy:
  - `pr-review.yml` `trusted_app_bots` — its authored sync PRs (e.g. #1809)
    become AI-reviewable without a per-PR human `/review`.
  - `ai-comment.yml` comment-admission arm + `trusted_app_bots` — **trust
    expansion disclosure (#1710 discipline): this grants the bot the
    repo's slash-command surface** (`/review`, `/fix`, `/implement`, …)
    on PR and issue threads, not just PR review. The bot only authors
    sync PRs today (it does not post comments), so the practical new
    reach is nil; the canonical single-source contract requires all gates
    to carry the identical list, which is why the command gate moves too.
  - ai-workflows intends to default-trust this bot fleet-wide
    (ai-workflows#65); this list then becomes redundant on the next sync.

### Added — Task Board: agent manager tools + the #1747 amendment set (issue #1747)

### Added — workspace phrase IDs (#1757): 2 words + 1 digit, fleet-unique

- **Every workspace gains a minted phrase ID** (`amber-river-7`):
  two words from the #1756 frozen lists + one digit, FLEET-unique via
  the global partial unique index with check-and-retry (a collision
  re-draws — the digit slot is the disambiguator; there is no counter
  suffix). The UUID stays the internal key everywhere (migration
  `000038`, api + helm synced; creation mints, reads lazy-backfill
  pre-phrase rows). Namespace rule PINNED: shared wordlists with
  session phrases, disjoint BY SHAPE from them (3 words) and from the
  harness's 2-word no-digit slugs (the digit).
- **Addressing:** the workspace phrase is the canonical `:id` form on
  every workspace route — resolved to the UUID before the access gate;
  phrase misses answer a structured 404. UUIDs pass through
  byte-identical; unambiguous workspace NAMES rewrite during the
  #1756-mirroring deprecation window (owner-scoped, ambiguity never
  resolves, Deprecation/Sunset headers on the rewritten response).
  Routine triggers' `targetWorkspaceId` accepts the phrase (resolved
  FIRST; the #1729 gate and the stored key both use the UUID — user
  AND org trigger routes).
  `phraseId` surfaces on workspace metadata, the GET response, AND
  the list API (`WorkspaceListItem` + every SDK model: Go, Python,
  TypeScript, Java, openapi.yaml — the Python dataclass previously
  hard-rejected the GET field, caught by the live canaries).
  §4.3 anti-enumeration masking: unknown and foreign phrases answer
  byte-identical 404s on both the route and trigger surfaces (pinned
  as ONE JSONEq pairing on the same ref).
  Legacy rows converge on the first AUTHORIZED read (the user-scoped
  read, post-verifyOwner — the DB read is pure; no sweep job; the
  registration UPDATE never touches soft-deleted rows).
- **Deferred (explicit; completion tracked in #1792):** frontend
  display surfaces (dashboard, pickers, board refs — zero frontend
  changes in this PR; the list API now feeds them) and the admin
  `:workspaceId` route groups; the {workspace-phrase,
  session-phrase} cross-workspace SSE/SDK pair composes on these
  primitives and rides the #1756 §5 SDK-major follow-up. A workspace
  legitimately NAMED `word-word-digit` is addressed by the PHRASE
  interpretation (shape precedence — pinned in
  router_workspace_ref_test.go).

### Added — word-phrase session IDs; short-only emission; full-id input deprecation (#1756, supersedes #1745's format)

- **Session short IDs are 3-word grammatical phrases** (adjective-
  noun-verb from frozen curated lists, e.g. `amber-falcon-glides`):
  no hash characters, no harness prefix, no checksum word — words are
  high-probability LLM tokens, truncation is visible, and did-you-mean
  recovers word near-misses far better than hash fragments. A
  deterministic counter suffix (`-2`, `-3`, …) arbitrates mint
  collisions (never a random re-roll). The lists are frozen with
  pinned sizes/membership (160×192×64 ≈ 2M phrases/workspace;
  enumeration is ruled a non-issue — ids are references under authz)
  and exclude the harness slug vocabulary; session phrases, harness
  slugs (2 words), and the upcoming workspace phrases (2 words + 1
  digit, #1757) are disjoint by shape.
- **Outputs go short-only**: the session list's `id`, parentId (via a
  parent self-join), `EnsureSessionResponse.sessionId`, the did-you-
  mean suggestions' re-copy affordance, and the agentd MCP tool
  outputs (`session_list` row ids, `create_session` result, rename/
  archive/delete/abort results) now carry the phrase as THE
  identifier; the harness id moves to internal-only fields
  (`deprecatedSessionId` appears only in the registration-degraded
  window; unmapped `session_list` rows carry `id_deprecated` until
  the replica converges). The #1745 hash short ids stop being minted
  but stay addressable as input.
- **Full-id input is deprecated (one release)**: addressing a session
  by its `ses_…` full id or a #1745 hash id still resolves (truncated
  ids still never silently resolve) and now attaches the notice —
  `Deprecation: true` + `Sunset` headers on the API, a `deprecation`
  note in agentd tool results — naming the phrase as the address.
  SDK/SSE/frontend value-flips coordinate with the ABI short_id M2
  major (#1756 §5).

### Fixed — #1756 post-union remediation: the un-audited ID re-key consumers, §2 notice, and mint determinism (#1756/#1775 post-union review; PR #1806)

- **Five production regressions from the re-key, all re-keyed to the canonical harness id (`InternalID`):** the agentd registry pull no longer poisons the replica phrase→phrase (unminted rows are skipped — the replica install rejects empty short ids); the archived set matches harness row ids again (the #1735 leak is re-closed); session-gone reap verdicts fire (no more blanket "uncertain"); `RebuildMessageCount` no longer mints phrase-keyed ghost rows; the `context_used` self-heal fires (and the workspace CRD stops being fetched on every session-list call). `PlanReconciliation`'s error-path miss-carriers are keyed by `InternalID` too (reap convergence survives transient list errors).
- **§2 deprecation notice now fires for the PRIMARY deprecated form:** `ses_…` full-id passthrough (and a #1745 hash-id miss) set `DeprecatedInput`, so API routes attach `Deprecation: true` + `Sunset` — now an RFC 8594 HTTP-date (`Tue, 01 Dec 2026 00:00:00 GMT`, the v0.41.0 removal), not free text. Did-you-mean candidates carry the harness id for the ses_-form edit-distance leg (near-miss full ids suggest again; degraded rows get a ranking identifier).
- **Mint determinism per the ruling:** the base is drawn ONCE; a 23505 retry suffixes the SAME base (`-2`, `-3`, …) — two concurrent minters of one base converge, as the record always claimed.
- **agentd §1 surfaces completed:** `send_message` results (including `origin`), `session_metadata` rows, `session_read` bodies (session-id values rewritten best-effort), and `compact_session` results emit the phrase, flagged when the replica is cold — `session_id_deprecated` on single-id results, `id_deprecated` on `session_list` AND `session_metadata` rows (parity across every surface) and the input-deprecation note when addressed by a full/hashed id. The tool catalog no longer advertises the retired `oc-…` short ids.
- **Test hygiene:** the birthday-bomb mint test (P(collision) ≈ 6.2%/run, reproduced 3/40) is replaced by prefix-coverage + distinct-fraction asserts sized by Monte Carlo (P(fail) ≈ 1.4e-4/run); the mandated levels added — middleware Deprecation/Sunset pin, registry pull + archived set handler pins (emission contract; the agentd replica consumes both), reap/ghost/heal unit pins, `EnsureSession` minted/degraded paths, e2e happy+unhappy phrase addressing.

### Added — Task Board: the four #1699 engine-seam closings (design 0067)

- **Board search + health + epic listing — the board_read projections
  Lane 2 could not surface.** `GET /api/v1/me/board/search?q=…` (short
  ID exact, case-insensitive, or title substring; project/epic/stage/
  tag filters; zero-hit near-misses carry 0066-shape did-you-mean
  suggestions that never cross the ownership perimeter; bounded to 50
  results), `GET /api/v1/me/board/health` (the §4.8 health panel
  snapshot: active leases with expiry, the 20 most recent reclaims,
  task and project-slot cooldowns, pending_input by origin, per-project
  worker slots in use), and `GET /api/v1/me/projects/{id}/epics` (every
  row carries DERIVED progress — one aggregate join, no N+1; Done over
  ALL tasks per the #1747 owner ruling, which supersedes the original
  design's cancelled-exclusion denominator). Search results and the
  epic list render in creation order — the FIFO read-side mirror the
  same ruling sets (priority fields leave the schema with PR #1763). All three surface through the four SDKs, the hurl contract
  suite, and the external MCP projection (`board_read` grows `q` /
  `kind=epics` / `health=true`; a dedicated `board_health` tool joins
  the set — 19 board_* tools).
- **The `board.event` SSE publisher (design 0067 §4.6) — the board's
  live-update feed lights up.** Committed board events fan out on the
  existing user + workspace SSE channels (user copy = the project
  owner, ruling R7; workspace copy = the project's target) as flat
  `board.event` frames carrying the `board_events` row — the shape the
  merged frontend already consumes (invalidation + reconnect reseed;
  the e2e reclaim arm's `action=reclaim` streams from the reconciler).
  Publishing is strictly post-commit on BOTH write paths (user/engine
  eventWriter transactions and the reconciler's deterministic-id
  writes — a replayed event id publishes nothing) and fail-open: no
  broker or a failed project lookup logs and drops the projection; the
  UI's #1646/#1687 reseed belt is the consumer's safety net.
- **Lifecycle replay protection completed at every tier.** The six
  lifecycle actions (archive/unarchive project, activate/pause/archive/
  unarchive epic) now thread `requestId` into their event writers (the
  engine gap PR #1728's review flagged), remove-dependency carries the
  replay key as an optional `requestId` query parameter (DELETE has no
  body), the MCP lifecycle tools grow `request_id`, and the shared
  error mapping renders a `DuplicateError` replay as 200-with-original
  — closing a live-tier gap where a replayed requestId answered 500 on
  every surface. `replayExceptions` in the parity matrix is empty:
  every mutating action asserts the full idempotent-replay contract on
  both the REST and external-MCP columns.

### Changed — Review infra: admit the agentic-actor-coder app bot past the reviewer's startup assert (ai-workflows #51/#53; callers pinned v0.2.18)

- **Both AI callers pin `lenaxia/ai-workflows@v0.2.18` and pass
  `trusted_app_bots: '["agentic-actor-coder[bot]"]'`.** App-bot accounts
  can never be repository collaborators (the collaborators API
  structurally returns `none` for them), so the opencode CLI's startup
  `assertPermissions()` refused every PR our worker pods authored and
  every `/review` they posted before any review pass — the #1775 outage
  class (three dead synchronize runs + a dead `/review` fallback).
  Upstream v0.2.17 (#51) added the opt-in `trusted_app_bots` input
  (listed actors run in TOKEN mode — assert bypassed for them ONLY;
  every human and unlisted actor still passes the collaborator assert
  unchanged; fail-closed on malformed input); v0.2.18 (#53) fixed the
  bypass delivery after the first live rollout caught that step-level
  env never reaches the composite action's inner CLI step — TOKEN now
  rides `GITHUB_ENV` (validated end-to-end on this very PR's own
  review: run 39373330689 died at the assert on v0.2.17, run
  39374196693 executed the LLM on v0.2.18). The literal must match
  `canonicalTrustedAppBots` in `tests/ghaworkflows/gha_callers_test.go`
  (single-source ruling #1710, extended to the new input — comment
  lines stripped and `(?m)`-anchored so a commented-out or mid-block
  input cannot false-pass), and both callers' pin tests accept any
  `vX.Y.Z` tag instead of version literals (the propagate sed bumps
  pins without touching tests — the shape is the contract, not the
  literal; same relaxation applied to the renovate-analysis pin test).

- **The agent-internal board surface gains the FULL manager set**
  (design 0067 §4.3c superseded in the manager direction): 21 manager
  tools at project/epic/task level — create/update/archive/unarchive +
  pause/resume (projects), create/update/activate/pause/archive/
  unarchive/delete (epics), create (inline `dependsOn`)/update/delete/
  pause/resume + add/remove dependency (tasks), and atomic
  `import_plan` with a dry-run validate mode (graph + warnings +
  initial ready set — the user's plan-approval moment). Every manager
  route on the `/internal/v1/automation/board/*` seam is pod-identity
  authorized and workspace-bound by construction (the caller's own
  workspace only; agent-side project retargeting refused). Audit
  events attribute every row to the creating session
  (`board_events.actor.session_id`). `claim_next` stays engine-internal
  forever and `task_start` is dropped from agent surfaces — execution
  is epic/project activation + engine claiming.
- **Grant differentiation (#1747 §5)**: manager board tools attach to
  user-collaborator sessions ONLY. agentd fails closed without a
  harness-attested session identity, refuses sessions its spawn-time
  registry recorded as board workers (the `board-worker` node
  dispatch), and the seam belt re-checks the engine's live-assignee
  answer (`IsWorkerSession`) — a spawned worker never reaches a
  manager action.
- **Pause at project/epic/task — PAUSE MUST PAUSE**: a flag (never a
  stage; the machine is now FIVE stages). Pause blocks claiming (one
  query-scoped predicate at the choke points), forward stage-writes
  (409 `task_paused`), and every claim mint; it never cuts a
  generation — the in-flight worker receives a HALT directive over the
  platform's own session-message machinery (turn-boundary landing),
  and resume delivers RESUME. Lease accounting during pause is LAPSE
  (never frozen): the evidence gate needs no special case; a long
  pause reclaims naturally and the flag parks the row.
- **Cancel is ELIMINATED — delete replaces it**: no `cancelled`
  terminal stage; `delete_task` (clean abort first when in-flight) and
  `delete_epic` (force required while claims live) remove rows whose
  delete events embed the full final-state snapshot (per-task on
  cascade). Orphaned dependents are listed in the response and each
  gets an `unblocked_by_delete` audit event; NO auto-reconnect
  (`reconnect=true` optionally inherits upstream edges, cycle-guarded).
  Dependants unblock in place — blocked is "deps not done", full stop.
- **Ordering is dependency-only FIFO (final ruling)**: the P0-P3
  priority fields are REMOVED everywhere (schema, REST, SDKs, UI);
  claim order is deterministic creation order over the ready set,
  implemented in exactly one place (pkg/board's candidate ORDER BY).
- **DAG spec**: edges cross epics within a workspace, never
  workspaces; duplicate edges are idempotent no-ops; blast-radius
  caps (16 edges/node, 64 tasks/epic — platform knobs
  `board.maxEdgesPerNode`/`board.maxNodesPerEpic`).
  `epic_activate` refuses dependencies entering inactive epics unless
  acknowledged and reports the initial ready set.
- **Backpressure from day one**: per-user (default 8) + per-instance
  (default 64) concurrent-claim caps at the claim choke point —
  over-cap is never an error; reads surface
  `waiting_on: "concurrency_limit"` (`board.userClaimCap`/
  `board.globalClaimCap`). Resource backpressure: agentd reports pod
  CPU/memory/disk (static thresholds + hysteresis) over the new
  `/internal/v1/automation/board/resource-pressure` route; the engine
  stops claiming into pressured workspaces and surfaces
  `backpressure: "disk 92%"` on rows.
- REST + external MCP mirror the full vocabulary (parity matrix
  green on all three surfaces); SDKs (Go/Python/TypeScript/Java) and
  the OpenAPI spec updated; migration 000039 drops the cancelled
  stage + priority columns, adds the pause flags, relaxes the
  dependency guard to workspace scope, and keeps transition history
  alive across deletes.

### Added — Platform: the Go build-cache economy moves off the PVC (#1758)

- **Workspace pods now carry a dedicated disk-backed emptyDir for the
  regenerable Go caches.** `GOCACHE=/sandbox-cache/go-build` and
  `GOTMPDIR=/sandbox-cache/gotmp` are injected with the platform env
  block, and an 8Gi `SizeLimit` emptyDir (no `Medium` — capacity, not
  RAM) backs both paths via subPath mounts on every container that runs
  platform tooling (the main container and the `workspace-setup` init,
  whose read-only root filesystem would otherwise fail `go install`).
  Pre-#1758, Go's defaults landed the build cache in
  `$HOME/.cache/go-build` and build temp in `/tmp` — both subPaths of
  the workspace PVC, which is never resized — producing the #1744
  incident economy (55%→93% in minutes under five concurrent Go lanes,
  ~5G/hour regrowth; caches dying with the pod is the correct
  lifecycle). `GOPATH` deliberately stays PVC-mounted: the module cache
  is network-expensive to rebuild and valuable across suspend/resume
  (the disk-recovery lever sweeps it under pressure). Storage docs
  updated with the sixth volume and its trade-offs.

### Changed — Agent permissions: the three PVC mount points are read-write by default (#1759)

- **`/workspace`, `/tmp`, and `/home/sandbox` no longer permission-prompt.**
  The opencode config writer's platform permission floor now carries
  default-allow rules for all three PVC mount points (bare key +
  children glob each — the wildcardless keys shield the bare paths from
  the `/home/*` parent deny), replacing the pre-#1759 ambient-ask carve
  on the home root and the narrow subpath pre-allows
  (`.cache`/`.config`/`.local` — superseded by the root allow and
  removed as dead rules). Every credential and system deny keeps
  winning by the documented sort-order precedence
  (`'*' 0x2A < '.' 0x2E` — each deny sorts after the root allow glob
  and is the last matching rule for its paths): `.ssh`, `.secrets`,
  `.git-credentials`, `.local/opencode/auth.json`,
  `/sandbox-runtime/rt/auth.json` + `rt/secrets`, and the system denies
  (`/proc`, `/sys`, `/run`, `/etc`, `/dev`, `/root`, `/var`, `/home`).
  The full verdict matrix — allows present, denies still biting — is
  pinned in `permissiontiers_test.go`; the deny-preservation pin
  asserts every deny entry survives the amendment.

### Added — Automation: agentdDelivery updatePolicy — workspace pods no longer roll on platform upgrades (#1746)

- **`agentdDelivery.updatePolicy: Rolling | OnRefresh` (default
  `OnRefresh`) on the Workspace CRD + controller** (owner ruling
  2026-10-19: the user owns when their sessions are interrupted). Under
  `OnRefresh` a desired agentd digest change NEVER touches a running
  pod: the desired digest is recorded on the Workspace status
  (`agentdPendingDigest`) and applies at the next natural pod
  recreation — user compute refresh (`restartGeneration` bump),
  suspend/resume, or any controller-initiated recreation. `Rolling`
  (per-workspace spec, or instance-wide via
  `controller.agentdDelivery.updatePolicy` → `--agentd-update-policy`)
  recreates pods on digest drift drain-aware per #761 (deferred behind
  busy sessions until idle or stalled; `workspace_drain_deferred_total
  {reason="agentd_update_roll"}`). Resolution order: spec → instance
  flag → `OnRefresh`; a typo'd flag value fails controller startup and
  the Helm render. Drift compares the digest PORTION only — a repo/tag
  re-pin of the same digest never churns the fleet.
- **`agentdDelivery.forceRoll` escape hatch** (spec, any policy): roll a
  workspace IMMEDIATELY on digest drift, session drain BYPASSED — for
  security-critical agentd fixes; the operator setting it declares the
  consent to cut in-flight turns (the #1505 posture). Level-triggered:
  no drift is a no-op; clear it after use. Emits the
  `AgentdUpdateForcedRoll` event and
  `workspace_drain_forced_total{reason="agentd_update_roll_forced"}`.
  The new deletion site is classified in the #1724 deletion-path
  inventory (`upgrade_rollout_kill_test.go`).
- **Status drift visibility**: Workspace status carries
  `agentdEffectiveDigest` (digest the current pod was built with) and
  `agentdPendingDigest` (desired, unapplied — "applies on next
  refresh"), exposed through `GET /workspaces/{id}/status`
  (`agentdEffectiveDigest` / `agentdPendingDigest`) for the dashboard.
- **N-1 compatibility discipline for the worker-tool seam**: the frozen
  wire contract of `/internal/v1/automation/board/*`
  (`board_heartbeat` / `board_report_throttle` / `board_move_stage` /
  `board_read`, captured from agentd v0.39.0) lives in
  `pkg/board/worker_compat.go` as a tested skew matrix — the frozen
  sets replay verbatim against the CURRENT API
  (`board_worker_compat_1746_test.go`) and the live agentd client must
  emit exactly the newest set (`loopback_board_wire_1746_test.go`).
  Wire changes are additive (a new frozen set or `/internal/v2`),
  never v1 mutations.
- Docs: `docs/operator/agentd-delivery.md` (policy matrix + escape
  hatch + N-1 discipline), `docs/operator/storage.md` (platform-delivered
  volumes pointer), `docs/architecture/components.md` (controller policy
  + the versioned board seam contract).

### Added — Disk recovery: the #1744 regenerable classes + open-handle/floor/staleness gates (#1744)

- **The workspace pod's disk-recovery allowlist now covers the caches
  that actually fill the PVC.** Nine classes covered ~2G of the
  typical footprint while the biggest regenerables went unchecked —
  the incident pod logged three ENOSPC episodes in a day (one broke a
  Go test run at 100%) and needed four manual orchestrator sweeps for
  97%→60% swings. New classes (with observed live sizes): playwright
  browsers `~/.cache/ms-playwright` (641M), the session caches
  `/tmp/opencode/{gocache,goocache,npm-cache}` (2.4G live; the new
  `/tmp/opencode` root is a parent root — live session scratch and
  GOBIN tools under it stay untouchable, only the three cache dirs are
  entries), stale Go temp scratch `~/.cache/gotmp*` incl. `gotmp-w*`
  worker dirs (the 120s corpse rule), the golangci-lint cache (103M),
  npm's `_cacache`/`_npx` (260M; the existing `npm-cache` class is
  NARROWED from the whole `~/.npm` root to `_cacache` — `npm cache
  clean`'s own target), and the kubebuilder-envtest assets (163M) —
  regenerable but under the protected `/workspace/.local` package-home
  tree, allowlisted via an exact-directory root (the protected list
  itself is untouched).
- **Three safety gates make those classes reapable without pulling
  them out from under a live process.** (1) An open-handle scan — one
  `/proc/*/fd`+`exe`+`cwd` snapshot per sweep: any class (or prefix
  child) with an open path under it is never a deletion candidate and
  reports the new `in_use` status with its measured bytes visible. A
  `/proc` that cannot be enumerated at all fails the scan closed
  (everything `in_use`); individually unreadable tables (foreign-uid
  processes, mid-execve transients, non-dumpable session helpers like
  `(sd-pam)`) are skipped by documented policy — none exist inside the
  workspace container's pid namespace where the engine runs (verified:
  7/7 tables readable, one uid).
  (2) Per-class size floors calibrated to the observed full-set sizes —
  below the floor a tree is a partial download or debris and reports
  `not_present` with the floor in the reason. (3) An optional
  staleness gate on directory classes holds freshly-written (hot)
  caches whole. The frontend strip renders the new classes and the
  `in_use` verdict (pinned bytes shown, excluded from the reclaimable
  total); the REST contract documents the classes and gates.

## [0.39.0] - 2026-10-19

### Added — Automation: routine triggers can target other workspaces, owner-scoped (#1729)

- **`trigger_create` (agentd automation surface) accepts an optional
  `targetWorkspaceId` for routine triggers.** The routine then runs IN
  the target workspace, with that workspace's tool surface and pod
  identity — the deploy-resume choreography (one orchestrator session
  waking several workspaces) no longer needs manual per-workspace
  setup. Authorization is against the trigger owner's rights on the
  target via the workspace service's ownership check (creator or org
  admin): 403 without rights, 404 for a target that does not exist
  (the cross-workspace disclosure policy). On the org REST route the
  gate authorizes the ACTING user's rights on the target (the org id
  is not a user; pre-r1 that arm could only ever 403). Omitting the
  param keeps the previous behavior exactly — the creating pod's
  workspace is force-stamped (#1412), delegated body byte-identical.
  The `trigger.create` audit event now records both ends
  (`targetWorkspaceId` + `creatingWorkspaceId` when created from a
  workspace). Workflow-targeting rules are unchanged
  (`workflowId` + `targetWorkspaceId` is rejected), the key is
  create-only (`trigger_update` and the REST PATCH surface both reject
  it with one shared message — #1426 keeps retargeting scoped), and an
  unwired ownership gate fails closed (500). The user REST API's
  `CreateTriggerRequest` carries the same optional field under the
  same gate.

### Added — agent-internal Task Board worker tools (#1701)

- **The worker's board surface is live in the agentd MCP registry**
  (design 0067 §4.3c): exactly four tools — `board_heartbeat`,
  `board_report_throttle`, `board_move_stage`, `board_read` — riding
  the `/internal/v1/automation/board/*` seam with the pod SA token,
  bodies passed through verbatim ("the platform validates"). No claim
  logic lives in agentd: claiming stays engine-side (R9
  claim-then-spawn), manager actions stay on the owner's surfaces, and
  the parity matrix's agent column now enforces BOTH tiers — the seam
  route table and the agentd registry source (a `board_*` tool added
  without a matrix row, or a manager/`claim_next` tool registered at
  all, reddens `TestBoardParity_AgentRegistryColumn`).
- **Claim-token semantics on the worker surface**: the tool schemas
  mark `claimToken` required on every in-flight stage/lease write and
  the dispatcher refuses a token-less call pre-wire; platform guard
  classes (409 `claim_token`, 404 + did-you-mean) surface verbatim in
  tool errors. Pinned end-to-end against a real BoardService at the
  seam: token-less/wrong-token refusal, single-use (a forward exit
  consumes the token) + expiry (a reclaimed claim's token is dead; the
  re-claim mints a fresh one), attempts accounting (the claim is the
  only increment; a live 429 rolls it back), the foreign-task 404-class
  (a pod never resolves another workspace's tasks — the real token
  buys nothing), and the pending_input self-exit refusal (a valid token
  does not unlock a manager-surface exit).

### Added — Task Board frontend UI: kanban/swimlanes, drag, scope switcher, SSE feed (#1702, design 0067 Lane 4)

- **BoardPage at `/board`** (nav beside Workflows/Triggers): kanban with
  columns = stages (Pending Input + Cancelled as collapsible side
  columns) and swimlanes = projects, over the #1699 REST surface
  (`/api/v1/me/projects|epics|tasks`, wire shapes verbatim).
- **Drag = server-arbitrated `move_stage`**: optimistic move with
  snap-back; the engine's 409 guard codes (`done_guard`,
  `stage_transition`, `claim_token`, …) render verbatim; a → done drop
  collects the evidence URL and previews unmet acceptance criteria
  without vetoing (ruling R2's Done guard stays the server's call).
- **Scope switcher**: project focus, epic chips (derived from task rows —
  display inheritance, R2), tag filters, and short-id/title search with
  did-you-mean suggestions (0066 shape).
- **SSE live feed on the #1687-hardened user stream**: `board.event`
  payloads invalidate the board read model; reconnect reseeds it; a 30s
  reconciliation belt backs the stream (design §4.6 ii).
- **Create/edit surfaces**: project (one target workspace, R8), epic
  (outcome = the steering wheel), task (criteria editor with reviewer
  check-off, structural dependency add/remove rendering the 409+code
  and 404+suggestions shapes with clickable suggestion chips, R3/R4),
  all with client-side OR4 `pr:N` anchor validation
  (`^pr:[1-9][0-9]*$`, submit-blocking).
- Cards carry the mono short id, priority chip, tags, the structural
  blocked badge (🔗 N with live dependency stage chips, R3), the
  evidence-backed assignee busy indicator, and the attempts counter with
  its escalation preview (⚠ at the R6 documented cap default — the engine
  stays the authority).
- **task_start affordance on backlog cards** (the designed UI exit —
  backlog stage moves are not machine-enumerated): manual one-off
  dispatch rendering the engine's Claim honestly, escalation notice
  included.
- **Epic drawer activity feed** (§4.8): live board.event activity
  filtered to the epic's tasks via an in-page fan-out from the single
  user SSE connection (`lib/boardFeed.ts`).

### Changed — archived sessions are opt-in on session listings (#1735)

- **agentd MCP `session_list` and `session_metadata` default to
  non-archived sessions** (long-lived orchestration workspaces
  accumulate an unbounded archived set — 60+ after a week — that every
  listing shipped as ambient context noise). `include_archived:true`
  is the explicit opt-in on both tools; a single-ID `session_metadata`
  lookup of an archived session still resolves (the filter applies to
  listings/aggregates only), the per-entry `archived` marker stays,
  and the filter is freshness-gated and advisory — a platform outage
  degrades it to the unfiltered list within one cache window (~15s;
  the last-known set never filters past its freshness), never a failed
  tool.
- **API `GET /workspaces/{id}/sessions` excludes archived rows by
  default**; `?include_archived=true` restores the full list. The
  filter is response-shape only — index reconciliation and
  single-session routes still see every row. Documented in
  `sdks/openapi.yaml` and `docs/api/rest.md`; the Go, Python
  (sync+async), and TypeScript SDKs expose the flag.
- Callers migrated: the frontend sessions queries (Sidebar + ChatPage,
  which render the Archived group) opt in explicitly (pinned); the
  e2e route mocks match the opted-in query; the #1627 metadata
  annotation test pin opts in explicitly.

### Added — external platform MCP server tools for the Task Board (#1700)

- **18 customer-facing `board_*` tools on the platform MCP server**
  (design 0067 §4.3b): project/epic/task create + update, lifecycle
  (epic activate/pause/archive/unarchive, project archive/unarchive),
  `board_move_stage`, `board_start_task` (manual dispatch), `board_cancel`,
  `board_add_dependency`/`board_remove_dependency`, and the read tools
  (`board_list_projects`, `board_get`, `board_read`). The tools ride the
  owner's REST projection (`/api/v1/me/*`, ruling R7), so guard outcomes,
  idempotent replay (same `request_id` → original outcome, through the
  tool path), audit-row stamping, and the read perimeter (foreign rows =
  plain 404) are identical to the REST column by construction — each
  pinned live in the board parity matrix's external column, which flips
  from pending to live (worker-only rows — heartbeat/report_throttle, and
  engine-internal claim — pinned absent by design; external actors hold
  no claim tokens).

### Added — harness-abstracted short session IDs + alias layer + did-you-mean (#1691, design 0066)

- **Sessions gain a platform-minted short address** (`oc-ab12cd34`:
  harness prefix + 8 chars over `[0-9a-z]`, per-workspace unique,
  case-insensitive at resolution) beside the 30-char harness id:
  migration `000037` (nullable `session_index.short_id` + partial
  unique index `(workspace_id, short_id)`), the single registration
  seam `EnsureSessionRegistered` (crypto/rand mint in Go, check-and-
  retry on the unique index, NULL-backfill) wired into all six
  row-creating index paths + `POST /sessions/new` + the reconcile
  walk's bounded backfill sweep. The harness id becomes an internal
  detail at the edges; internal joins stay keyed on it (additive only).
- **The keyword alias layer (design 0066 ruling 5)**: a session's
  current title — and, in the agentd tools, its harness slug
  (`sunny-wolf`) — is a first-class resolvable alias, unambiguous-only
  within the workspace. Aliases resolve at request time against the
  live name holders; they are never persisted as references. Every
  id-taking API route (message/history/get/abort/delete/queue/title/
  seen/archived/admin force-abort) and every id-taking agentd MCP tool
  (send_message target + origin, session_read, session_metadata,
  rename, abort, archive, delete, compact) accepts short ids and
  unambiguous aliases; a shared precedence (short id > legacy id
  byte-identical > alias) never rewrites legacy ids and never probes
  them first — full-ID addressing is byte-identical with zero added
  round trips, and truncated ids never silently resolve (#1663).
- **Did-you-mean on every resolution surface** (the #1667
  generalization): one shared deterministic ranking (bounded
  Levenshtein over short + legacy ids for id-form input;
  word-boundary prefix / token overlap over titles + slugs for
  alias-form input; last-active DESC tiebreak; top-3, always — the
  cross-workspace tail included) serves the API's structured
  `404/410 + suggestions:[{title, shortId, sessionId, workspace,
  lastActive}]` payloads (the typed session_gone 410, the archived
  404, admin force-abort, alias ambiguity) and the agentd clause
  (candidates = replica short ids + harness ids + titles + slugs).
  Workspace-scoped first; only when nothing scores and the requester
  is known does one bounded exact-match query cover their OTHER
  authorized workspaces. Ambiguity is never auto-resolved;
  authz/transport/5xx never suggest. On a transient alias-lookup DB
  error, resolution degrades by shape: seam-charset-valid refs pass
  through unchanged (never a false 404), while refs the seam could
  never accept as ids answer a new honest-availability **503**
  ("session resolution temporarily unavailable") on the id-taking
  routes — no suggestions, and no write ever sees title text as a
  session id (no ghost-row mint). The #1340 session-not-found error
  mapping stays scoped to the session-READ routes exactly as its
  covenant documents.
- **The agentd replica + control plane**: `/sandbox-runtime/
  session-shortids.json` (memory-backed class, 0600, atomic rename)
  populated by boot pull, TTL-limited on-miss pulls, and
  create_session's register round trip over the new pod-identity
  endpoints (`GET /internal/v1/session-registry`, `POST
  /internal/v1/session-register`); agentd never mints. create_session
  returns `short_id` (omitted on control-plane timeout, self-heals);
  session_list decorates rows with `shortId` and stays byte-verbatim
  when the replica is empty; `GET /sessions` gains the additive `q`
  filter (title substring / short-id prefix / legacy-id prefix; an
  empty id-like miss answers the suggestions payload; no `q` ⇒ the
  bare array byte-identical); `SessionListItem`/`EnsureSessionResponse`
  carry `shortId` (omitempty); OpenAPI additive updates.
- **Out of this PR** (sequenced per design 0066): the ABI `short_id`
  fields (`Session` 13 / `ActionResult` 12) + regen and the frontend
  URL flip. Sequencing note (design §7 inverts here deliberately):
  this PR lands the M3 addressing/acceptance surfaces ahead of the
  M2 ABI fields because the REST/tools layer is what the orchestrator
  lanes address sessions through today, the ABI fields only carry the
  same ids as data, and both orders converge on the design's Phase C
  road — the ABI regen lands with the SDK/OpenAPI flip that consumes
  it. Two tracked follow-ups: design 0066 §4.3(c) push-on-mint along
  agentpush (the replica converges via boot + on-miss pulls in the
  meantime — the design's own "advisory, nothing is ever unaddressable"
  discipline), and the send surface's bare-502 on id-form misses — a
  deliberate exception to ruling 8's everywhere-suggests intent forced
  by the #1340 covenant (the session-not-found classification stays on
  the read routes), to be revisited with a typed verdict from the
  harness.

### Fixed — api/relay rolls no longer wedge in-flight sessions (#1732)

- **Fleet relay-router drains in-flight generations on deploys** instead
  of hard-cutting them after 10s (the v0.38.0 incident's halt leg):
  SIGTERM now drains within `DRAIN_GRACE` (default 10m, the #1078 BYO
  parity sizing), and the chart adds preStop + `terminationGracePeriodSeconds: 630`
  (`controller.inferenceRelay.router.{drainGrace,terminationGracePeriodSeconds}`).
- **Roll-classified turn auto-resume (agentd)**: a provider stream cut
  mid-generation (assistant `finish: unknown`, no `session.error` —
  wire-proven distinct from user abort's `MessageAbortedError`) fires
  ONE bounded re-prompt per interrupted turn (audit-tagged, cooldown +
  hourly cap, `AGENTD_TURN_AUTO_RESUME=0` kill-switch,
  `workspace_agentd_turn_resumes_total`). User aborts never resume.
- **Usage-gate re-arm after an api roll**: the api's state reconciler
  (immediate first pass + 60s tick) re-arms busy-gated pod streams for
  Active workspaces with live sessions in the roll-surviving ws_state
  store — the platform's persistent subscriptions (billing + user-stream
  state bridge) return without new client activity. D1-B holds: idle
  workspaces still open nothing on a deploy.
- Runbook: post-roll re-establishment verification table in
  `helm/MONITORING-OPERATIONAL.md`.

## [0.38.1] - 2026-10-18

### Fixed — Platform-upgrade blast-radius contract pinned + rollout kill-tests (#1724)

- **The v0.38.0 incident's suspected mechanism is refuted and the real
  invariant is now pinned.** Code-path analysis (posted on #1724)
  showed overlay digests enter the workspace pod spec only at BUILD
  time (`wireAgentdOverlay` / `wireOpencodeOverlay`) and no reconcile
  path ever compares a running pod's overlay against the configured
  delivery — an overlay-digest bump cannot and does not delete running
  pods (the #761 drain never fired because no deferrable deletion ran;
  the identical-shape v0.37.0 bump had no incident). Red-first
  kill-tests (the #1719 pattern, extending the #761 suite) now pin the
  contract: an overlay digest change with busy in-flight sessions
  produces zero pod deletions, zero drain events/metrics, and no
  in-place spec mutation; idle pods are not churned; a pod recreated
  for an unrelated reason picks up the new digest (the lazy roll
  rolls); and a source-guard inventory test pins every classified
  `deletePodByName` call site to its #761/#1507 drain ruling — it fails
  CI when a deletion appears in a new or renamed function (a call added
  inside an already-classified function or a raw `r.Delete` bypass is
  the behavioral kill-tests' layer, not the guard's). A blast-radius
  runbook section
  (helm/MONITORING-OPERATIONAL.md) documents which Helm fields touch
  workspace pods (digests: new pods only; api tag: SSE re-connect;
  org status: the one fleet-wide no-drain kill path) plus the
  discriminating metric series for rollout-incident triage. The live
  v0.38.0 trigger remains under owner telemetry review; the D20
  org-suspension drain question is escalated for ruling on the issue.

### Fixed — stuck busy after an aborted turn (busy-truth machinery)

- **A session no longer shows busy forever after a user aborts a
  long-running tool call mid-turn** (#1722): wire-proven against the
  real harness (opencode 1.18.10 + 1.18.15 probe), the abort path DOES
  emit its busy-clear burst — `session.error` + `session.status idle` +
  `session.idle` + the aborted tool's terminal update — but the whole
  burst lands in ~30ms on agentd's RAW `/event` subscription, which is
  replay-less and recycled every 5 minutes (`sseConnectionTimeout`)
  plus 2s-backoff reconnects. A burst lost to a recycle gap wedged
  THREE layers: the `sessionStatusTracker`'s raw mark stuck busy
  forever (no evidence settle existed — blocking config-apply restarts
  and suspends via `trackerHasBusyOrUnknown`, skewing the busy gauge
  and the #1685 evidence clock); the sessionstate authority healed from
  store evidence on its 15s reconcile pass but **mutated silently** (no
  seq, no fold, no fanout), so the API usagestream consumer never
  consulted, never flipped, and the user stream's `session.status`
  badge stayed busy until the next turn's events — the reported
  symptom, now also an alerting symptom post-#1685 (a genuinely stuck
  busy flag trips the evidence-gated nudge). The fix defines the abort
  case's settle signal explicitly — *store evidence says the turn ended
  AND the harness's live registry (`/session/status`, busy throughout
  tool execution, cleared by the abort) holds no live turn* — and makes
  it an ordered publication: `clearBusyFromEvidence` folds the
  transition through `applyLocked` (seq-assigned, projected, fanned
  out), the wiring's store reader fills the new `SessionSeed.LiveBusy`
  gate (conservative on registry failure), the composition
  (`cachedState`) settles tracker marks the authority's one busy
  definition proves idle (projection-known, no pending user ask, not
  registry-floored — and stamps `idleObservedAt` so a stale registry
  cannot re-busy later renders, #1672 r2), and the bridge's
  SESSION_STATUS leg now carries ERROR verdicts too (an errored turn is
  over, not busy). Red-first pins at every layer: 5 sessionstate, 3
  agentd composition, 3 bridge e2e, and a real-opencode integration
  repro (long bash tool aborted mid-turn through a burst-dropping
  proxy) asserting busy=false after turn end at the tracker, the
  projection, and the publication seam — now CI-registered beside the
  origin e2e. Review r1: the live-registry settle gate now covers BOTH
  reconcile legs (the `rederiveStatuses` sibling published IDLE
  mid-turn for silent turns past the 30s lease bound — reviewer-
  reproduced, red-first-pinned, fixed), the wiring's conservative
  registry-failure mapping is pinned, and a cursor-outage no longer
  overcounts `BusyCleared`.

### Added — Task Board REST API + openapi + 4 SDKs (Lane 2)

- **The board has its product contract tier** (#1699, design 0067 §4.3a;
  engine #1698/#1719 unchanged underneath): the REST projection at
  `/api/v1/me/projects|epics|tasks` — 23 operations, user-level only
  (ruling R7), item addressing by `prj-/epc-/tsk-` short id or UUID
  (case-insensitive, did-you-mean 404s where the engine scopes them).
  Projects CRUD + archive/unarchive; epics create/update with DERIVED
  progress (never stored, ruling R2), activate/pause/archive/unarchive
  and cancel (epic cancel lands paused — the enum has no cancel value);
  tasks create/update (criteria check-off rides the PATCH), the
  server-arbitrated `move-stage` (done = ALL criteria met + evidence),
  manual `start` (task_start: claim + fresh spawn, draft-epic-allowed),
  terminal `cancel`, and structural `dependencies` add/remove (the only
  blocking mechanism, rulings R3/R4; violations are 409 + did-you-mean).
  The adapter renders the engine's rows verbatim and maps error classes
  identically to the internal worker seam (the parity-matrix REST
  column). `sdks/openapi.yaml` grows the board tag with schemas,
  pattern-constrained short-id params, 404+suggestions /
  409+guard-code shapes, and the OR4 ruling encoded: the PR-drift
  anchor is the EXPLICIT `pr:N` tag form only
  (`BoardPrAnchor`, pattern `^pr:[1-9][0-9]*$`) — no free-text guessing,
  no URL scraping; the structured-field form is deferred additive. The
  four SDKs (TypeScript, Python, Go, Java) gain full board surfaces,
  wire-level tested; `s-board-crud` canaries join all three canary
  suites and a 34-arm hurl contract suite pin happy + unhappy + authz
  per endpoint (CI-registered — the live-API suites run in CI, not
  locally); the §4.3/§6 parity-matrix harness pins the REST column
  live, the agent seam live, the external-MCP column pending Lane 3
  (absence enforced by source-scan), and the declared asymmetries as
  absent-cells. Deliberately absent pending engine seams (flagged on
  #1699): epic listing, board search, board health.

### Added — Task Board dispatch engine + reconciler (Lane 1)

- **The board backend runs dark: Postgres-arbitrated dispatch, leases,
  fairness, and a self-healing reconciler with zero external surface**
  (#1698, design 0067 / #1696): migration `000036_task_board` (projects →
  epics → tasks per rulings R1-R9: structural `board_dependencies` as the
  only blocking mechanism with an acyclic-DFS write guard, terminal-stage
  immutability trigger, claim/lease/attempts columns with the
  claim-provenance flag, partial ready-set/reclaim indexes, the
  `board_events` idempotency log, and the reconciler watermark). The
  dispatch engine (`pkg/board`) is one atomic claim statement — the p CTE
  locks the least-served candidate-eligible project in the caller's
  workspace (a candidate-less project can never win the lock and starve
  others), the candidate CTE orders (priority, vft, created_at) under DRR
  quanta, the grant is the ONLY attempts increment, escalation withholds
  the grant at claim N+1, and two-level round rollover is bounded. Every
  write landing a row in progress sets/re-arms the lease in the same
  statement; heartbeats extend only on progress evidence (#1685); the 429
  path requeues without attempt penalty and cools both the task and the
  project's slots. The reconciler (RC1-RC5) reclaims expired leases
  exactly once under concurrent sweeps, converges PR-merge drift (the
  Done guard never bypassed; closed-unmerged re-claims), recomputes
  blocked state, completes epics event-fed, and never writes terminal
  rows — with deterministic event ids so a crash between sweeps replays
  to the same state. All self-healing invariants pinned red-first as
  real-Postgres kill-tests (concurrent claims single-winner; reconciler
  killed mid-operation leaves no orphans; expired leases reclaimed
  exactly once). The internal automation seam
  (`/internal/v1/automation/board/*`) carries the fresh worker's
  heartbeat/throttle/move-stage/read actions behind the pod-identity
  resolve; platform-deploy knobs per ruling R6 ride the helm → env →
  config chain (`board.*` values). REST/SDKs, MCP projections, and the
  frontend are #1699's lanes.

### Fixed — Chat streaming auto-tail vs user scroll (#1720)

- **Scrolling away during a streaming response no longer snaps back to
  the bottom.** The chat timeline's scroll handler recomputed the
  auto-follow ("tail") flag from a near-bottom heuristic on EVERY
  scroll event — including the events generated by the auto-follow's
  own snaps — so each snap re-armed the tail and the next token batch
  snapped again: a self-sustaining snap-back loop while reading history
  mid-stream (intermittent, since it depended on event interleaving).
  A stream starting also force-snapped and re-armed unconditionally,
  yanking users who had scrolled away. Per the owner spec in #1720:
  any genuine user scroll away now disarms tailing durably; tailing
  continues only until the user scrolls away or streaming stops; the
  near-bottom re-arm is forbidden while a stream is active (idle
  convention preserved); resume is explicit via the existing
  "Resume tailing" control; and all programmatic scrolls are routed
  through a guarded helper so the user-intent detector never mistakes
  them for user input. Follow-up (#1720 r2): the stream-follow
  observer now lives for the whole stream instead of attaching only
  when the tail is armed at stream start — previously, resuming via
  the control after a stream had started while scrolled away jumped to
  the bottom but did not follow subsequent batches, and an empty
  session whose log mounted after the streaming flip never followed at
  all, and — the same attachment gap on the listener side — a fresh
  session (log mounted mid-stream after starting empty) never saw
  user-scroll intent at all, so scroll-away could not disarm and every
  batch snapped; the scroll-intent listener now attaches when the log
  comes into existence. Regression coverage: deterministic red-first jsdom pins for the
  loop and the resume-follows-again compositions, source-shape pins on
  the scroll controller, WCAG contrast pins for the resume control
  (light + dark), and a Playwright acceptance spec (mocked SSE) for
  scroll-away-holds / explicit-resume-that-follows / stream-end-settle.

## [0.38.0] - 2026-10-17

### Fixed — Light color scheme contrast (user-facing)

- **The "message from session X" provenance badge is readable in the
  light color scheme again** (#1716): the badge rendered inside the
  user chat bubble — an inverted surface (dark navy bubble, near-white
  text) — while borrowing muted-surface colors, so in light mode its
  background composed to nearly the same gray as its text
  (**1.05:1** — invisible; dark mode was merely sub-AA at 3.9:1). The
  badge now borrows the bubble's own ink (≥10:1 in both schemes).
  Same release, wider light-scheme WCAG AA fixes: secondary/muted text
  (`muted-foreground`) on muted surfaces 4.34→4.88:1, error text
  (`destructive`) on white 3.76→6.43:1 and on the red error-banner
  tint 3.29→~5.5:1, destructive buttons 3.60→6.15:1, and the
  assistant-bubble timestamp 2.58→4.88:1. The dark palette is
  unchanged (pinned byte-identical by test). Remaining lower-priority
  light-scheme pairs are enumerated in #1717.
- **The failed-send queue pill is readable again** (#1716 r1): the
  "queued message failed" pill in the chat composer diluted its text
  (opacity-70/80) over a red tint — 3.06–3.58:1 in light and as low as
  **1.46:1 in dark** (nearly invisible — worse than the sentinel).
  Dark-scheme ink is now `red-400` (5.8:1) and the opacity dilution is
  gone (light 4.59:1; the strikethrough alone already marks the unsent
  text). A new browser-level e2e gate also reads the sentinel badge's
  real computed colors in Chromium (light and dark) and enforces WCAG
  AA ≥4.5:1, catching future drift between the design tokens and what
  the browser actually renders.

### Fixed — AI command fallback from the platform delivery bot

- **The AI Commands caller gate no longer silently skips commands from
  the platform's delivery app bot** (#1710, P1): `.github/workflows/
  ai-comment.yml`'s authorization `if:` admitted only
  OWNER/MEMBER/COLLABORATOR associations, but app bots
  (`agentic-actor-coder[bot]`) structurally carry `author_association:
  NONE` — they are neither owners nor collaborators — so every AI
  command they posted clean-skipped (conclusion `skipped`, zero
  PR-visible trace). During the 2026-10-16 event-delivery outage
  (#1704/#1707) this made the orchestrator's `/review` fallback on
  #1708 a silent no-op twice (runs 38836736982, 38850671818) — exactly
  the recovery path meant to cover lost `pull_request` events. The gate
  now carries the ai-workflows v0.2.16 caller-contract trusted-bot
  allowlist arm: an exact-login, opt-in list (sole entry:
  `agentic-actor-coder[bot]`), never a blanket association-`NONE` pass —
  each entry is a deliberate trust decision. The list is ONE shared
  definition: workflow-invariant pins (`tests/ghaworkflows/
  gha_callers_test.go`) fail on a dropped arm from any
  `author_association` gate, drift between gate copies, or a
  non-exact-bot-login entry (e.g. `*`). **Operator-relevant:** the
  outage fallback (app-bot `/review` re-fire) is functional again.

### Changed — hung-session alerting

- **The 'busy 15 min may be hung' nudge now requires message-level
  evidence** (#1685, owner ruling): a `session_hung` alert fires only when
  a session is busy past the 15-min floor AND no new messages from either
  side — an LLM-COMPLETED message (final `message.updated` upsert carrying
  `info.time.completed`) or a user-sent message — have arrived for 30 min.
  Busy-age alone no longer escalates: this fleet's healthy turns regularly
  run 30-60+ min with long tool executions, and the elapsed-time nudge had
  become noise (the owner's canonical no-alert case: last message 20 min
  ago + a long tool running is a HEALTHY long turn). `statusz` gains
  `last_progress_seconds` (additive, omitempty; 0 = evidence unavailable →
  no alert); the SSE alert payload carries it; the banner states the
  evidence workspace-scoped ("no new messages for X min while sessions
  stayed busy", with a busy-minutes fallback for older APIs); alert
  resolution fires when EITHER window clears. Persisted alerts, MCP, and
  SDK surfaces are unchanged in shape (audited).
- **OPERATOR DISCLOSURE — legacy-fleet hung-alert blackout during mixed
  rollout (#1685, ruling R4):** a pre-#1685 agentd never emits
  `last_progress_seconds`, so the API decodes 0 ("evidence unavailable")
  and such workspaces NEVER raise `session_hung` — the D6 safety net is
  silently off for them until their agentd rolls forward. This is the
  sanctioned fail-toward-silence direction (a false negative is
  human-recoverable; the false positive was the dogfooded noise the issue
  filed), but the disablement is deliberate and disclosed, not an
  accident of `omitempty`. The evidence clock is also in-memory: an
  agentd restart mid-turn self-heals at the next message event (same
  direction).

### Fixed — workspace UX

- **Disk-space banner surfacing** (#1686, owner dogfooding): the
  disk-recovery strip rendered at ANY disk level (a permanent "Free up
  disk space" on-demand line whenever metrics were known — training
  users to ignore the safety banner), occupied its own dedicated line
  under the metrics row, and on mobile sat under the Hide/Metrics toggle
  so "hide" never cleared it. The strip now renders ONLY at the critical
  tier (≥95%, mirroring systemnotices' 0.95 — the v0.35.0 surfacing
  spec): below the threshold nothing renders at any usage level; at ≥95%
  a compact single-line banner (inline headline, "Review what can be
  freed", and a per-episode Dismiss that re-arms when usage drops below
  the threshold and re-crosses). The recovery API surface is unchanged
  (presentation-only; no SDK/MCP/API contract changes — audited).

### Changed — org provisioning (BREAKING)

- **All orgs require OIDC; org creation requires the complete SSO
  configuration in the same request** (#1679, design 0065 §4 Option B —
  owner ruling: "All orgs require OIDC. We don't support anything else.").
  **BREAKING CHANGE** for API consumers: `POST /api/v1/orgs` now REQUIRES an
  `sso` object in the request body — `discoveryUrl`, `clientId` and
  `clientSecret` are mandatory (the first-configuration rule: there is no
  stored secret to leave unchanged); `claimedDomains`, `autoProvision` and
  `groupRoleMapping` are optional. Every previously-valid request body is
  now rejected with 400 (`sso.<field>` detail keys, zero side effects)
  until it carries the block; the config is persisted in the same request,
  a failed persistence rolls the creation back (a failed rollback logs an
  ORPHAN ORG alert for operator cleanup), and a deployment whose SSO
  service is not wired refuses creation with 503 instead of producing a
  no-SSO org. Consumers beyond the UI: the hand-written SDKs
  (sdks/{typescript,python,go,java}) do NOT model this endpoint (audited —
  their only `createOrg`-named methods are agent-role helpers on
  `/orgs/{id}/agent-roles`); the canonical contract is `sdks/openapi.yaml`,
  updated in lockstep (`CreateOrgRequest.sso`, new `InitialOrgSsoConfig`
  schema, 503 response). The platform-admin creation UI collects the IdP
  fields inline in the same step.

## [0.37.0] - 2026-10-11

### Added — auth completion

- **Email-verification and password-reset frontend** (#1651, #1670): the
  emailed links now land on real pages — /verify-email (410 expired/used
  and 404 states, resend with prefilled email, token stripped from the
  URL on terminal results, StrictMode double-POST guard) and
  /reset-password (request + confirm, always-202 neutral copy, redirect
  chain with success notice). Routes verified OUTSIDE GuestOnly — the
  discriminating placement: inside it, link-clickers bounce and the
  lockout re-creates itself. Login's email-verified 403 is now
  actionable with a threaded resend link; unverified signups get a
  check-email card. The auth audit's last HIGH gap, closed.
- **Org-scoped login surface, phase 1** (#1669, #1674, design 0064
  option C): optional orgContext {slug, name} on /auth/config
  (Host-derived, present iff the org has SSO — existence oracle equal
  to the start-URL baseline) and a first-class "Sign in with {org}"
  button on the org's login page, with cross-org verified-domain
  buttons suppressed (§6.2, justified from the gap persona's journey).
  The arbitrary-email user arriving at their org's URL now has an
  obvious path.

### Fixed

- **Initial-load busy composition** (#1672, #1673): the sessions
  listing's busy state derived entirely from SSE-event-fed sources that
  miss turns starting during stream-recycle gaps, and a reconcile step
  actively un-busied quiet mid-turn sessions — a fresh app restart
  showed 1-of-3 busy while the platform said 3-of-3. The harness live
  /session/status registry now composes in as an add-only busy floor
  (permission-wait carve-out survives on confirmed pending-ask only;
  staleness-bounded, failure-inert). Owner-observed, triaged to the
  server root with the frontend exonerated by evidence.
- **ProxyHandler/ResolverHost data races** (#1641, #1668): both
  lazy-init frames locked (RWMutex double-checked), all shared-resolver
  writes guarded — caught live by the v0.36.0 release run, completed
  through a reviewer-caught second frame.

## [0.36.0] - 2026-10-11

### Fixed — auth hardening (audit #1649)

- **Registration actually stops when disabled** (#1650, #1657): the
  `registrationEnabled` operator toggle — advertised in /auth/config but
  never enforced — now gates both signup paths (password + passkey
  begin/finish) server-side with 403s; login/recovery stay ungated;
  fail-open on setting-read errors; Turnstile runs before the gate.
  Mutation-verified in all three directions.
- **Duplicate-register no longer leaks account existence** (#1659): the
  409's wire message was "user email already exists" (an enumeration
  oracle) while the router-level pin mocked the service and never saw it;
  now generic, pinned at the wire level.
- **Dead API client surface removed** (#1660): changePassword/rotateKey
  methods pointing at routes deleted long ago.

### Fixed — frontend reliability

- **SSE staleness: busy/session state freezes no more** (#1646, #1662):
  after a silently-dead event stream (e.g. API pod restarts under an open
  tab), the app now converges within one reconciliation window — a 60s
  liveness watchdog force-reconnects dead streams, every (re)connect
  reseeds sessions+busy with causality guards (dataBirth/wipeAt
  ordering-by-construction) that refuse stale re-latches, and a 60s
  refetch floor backstops it all. Six review rounds closed five real
  holes; independent sub-agent verification against query-core source.
- **Mobile viewport regression** (#1648, #1661): h-screen (100vh — the
  LARGE viewport) + viewport-fit=cover made the shell taller than the
  visible screen (header OR composer off-screen). All viewport-height
  shells are now h-dvh with a verified @supports 100vh fallback, Android
  keyboard resizes-content, and a conditional on-screen-keyboard
  viewport guard; zero h-screen invariant; served-artifact e2e.

### Fixed — CI reliability

- **The warn-flood job killer** (#1644, #1658): the control-socket accept
  loop now exits on net.ErrClosed instead of warn-retrying forever — the
  bug that drowned CI jobs in million-line logs (two confirmed job
  deaths incl. a release run). Transient errors keep the recovery path.
- **Four flake families given real fixes** (#1532, #1664): BusyTruth (7+
  CI hits), watchdog-family, DeferSeam, and UploadStorm tests
  restructured to outcome-deterministic waits with red/green evidence
  under an identical SIGSTOP stall schedule; residual production finding
  split to #1666.

### Added — operator tooling

- **Near-miss session-id did-you-mean** (#1663, #1667): all six
  session-addressing tools' not-found errors now suggest the live id
  (levenshtein ≤2, deterministic, SUGGEST-ONLY — never auto-delivers),
  plus a standing 45-creation ID-fidelity guard. Born from this fleet's
  own incident: a one-character transcription slip looked like a lost
  session for an hour.

## [0.35.0] - 2026-10-09

### Added — mechanical disk-space recovery (#1601, #1642)

- **An out-of-band rescue lever for full-disk workspaces**: a
  deny-by-default, compiled-in per-runtime cache manifest (go
  build/module, npm/pnpm/pip/cargo/mise, stale /tmp go-build
  corpses); the agentd executor runs via the control socket so it
  works when opencode itself is wedged — the exact failure mode where
  the old remedy (the agent running go clean) was impossible. The
  owner-authz API facade (POST /workspaces/:id/disk-recover,
  dry-run-first) with free-ENOUGH semantics (reclaim below ~85%, not
  a maximal sweep), honest per-path bytesFreed (aliased or externally
  removed paths count zero), symlink-escape and protected-path
  refusals (PVC roots, $HOME, /tmp, package homes — an ancestor of a
  protected path is refused too), unknown-runtime-base fail-safe
  (empty manifest deletes nothing), and a frontend lever surfaced
  automatically at ≥95% full. Adversarially reviewed through four
  rounds; boundary, dry-run, and fail-safe legs mutation-verified.

### Added — wedge self-heal + agentz liveness (#1632, #1637, #1639)

- **The 2026-10-08 incident class closed end-to-end**: control-
  protocol `vitals` method gives the sidecar CPU evidence (supervisor
  reads /proc + cgroup in its own pidns — FLAT/STARVED distinguishable
  in production topology for the first time; mixed fleets degrade to
  the pre-fix behavior); a bounded UNKNOWN-episode soft kill (continuous
  UNKNOWN > 15m escalates once per episode, rate-limited, marker
  written; STARVED/FLAT/RESPAWN never escalate); supervisor zombie
  reaping (the [python]/[esbuild] defunct accumulation); and the
  bearer-gated `/v1/agentz` sustained-unhealthy-episode HTTP probe
  replacing the kernel-accept-blind tcpSocket liveness — generation-
  epoch CAS prevents mid-poll lost updates; AGENTZ_AGENTZ_SUSTAIN_
  SECONDS env knob floor-clamped at 2m for test lanes.

### Fixed — call_with_model surface (#1598, #1634)

- **Provider validation before dispatch** (unknown/unqualified
  providers 400 with the valid catalog quoted, not opaque 500s), all
  hardcoded provider examples removed from guidance (pinned both
  directions), `list_models` gains a tri-state vision field
  (fail-open join), the vision gate resolves the catalog live per
  call with the frozen-config/restart truth stated in the refusal,
  and no-text-parts errors carry a part-type histogram + bounded
  excerpt.

### Changed — toolchain

- **Go 1.26.9 + x/net v0.60.0** (GO-2026-6617, both surfaces — the
  advisory hit x/net/http2 AND stdlib net/http): go.mod directive,
  all 20 workflow go-version pins, and both digest-pinned golang
  builder images re-pinned (registry-verified GOLANG_VERSION=1.26.9)
  so shipped binaries don't embed the vulnerable stdlib (#1636).

## [0.34.20] - 2026-10-08

### Added — session archiving (#1627)

- **Archive/unarchive across the stack** (three-PR feature): the
  sessions API gains a reversible archived marker (migration + PUT
  endpoint + SDKs) (#1628); archived sessions are read-only end-to-end
  (the proxy 409s sends with session_archived) while history stays
  viewable. agentd carries `session_archive` (REQUIRED direction
  boolean — no default; a malformed call refuses rather than guessing)
  and `delete_session` (HARD delete, both platform index and agent
  store; refuses to delete the caller's own running session — injected
  origin first, single-busy fallback for degraded pods) (#1631);
  `session_metadata` now defaults to the CURRENT session only
  (all_sessions:true preserves the old behavior — a BREAKING default
  change), listings annotate archived state via a 15s stale-tolerant
  cache, and the freeze-pin e2e legs serve the real tool catalog on
  tools/list so origin dispatch is exercised end-to-end. The frontend
  sidebar adds an always-collapsed Archived group with count, kebab
  archive/unarchive actions (alert on failure, no refetch on reject),
  unarchive restores the ABSENT-means-not-archived wire contract on
  the cached row, archived views render a read-only banner with the
  composer hidden, and SSE archived/unarchived events converge every
  tab's cache (#1633). Adversarially reviewed (multiple rounds per PR)
  and merge-gated on mutation-verified pins.

### Fixed — the sidebar edge gesture, done right (#1629, #1630)

- **overscroll-behavior-x: none replaces the 0.34.19 interim
  inward-offset handle**: the CSS-native surrender (Chrome 63+,
  Safari 16+) hands the absolute screen edge to the OS back-gesture
  while the full edge still opens the sidebar — no JS coordinate
  arithmetic, no dead strips, no safe-area coupling. The 0.34.19
  drag-handle strip (owner-reported "horrible experience") is
  superseded; this is the platform-blessed mechanism the original
  implementation should have found.

## [0.34.19] - 2026-10-07

### Fixed — the sidebar swipe/back-gesture conflict (#1623/#1626)

- **The inward-offset gesture zone**: swipe-to-open now engages from a
  drag-handle strip set inside the OS back-gesture zone (safe-area
  aware), with the gesture claimed only at the qualifying horizontal
  move — the absolute screen edge is left entirely to the OS, so
  edge-swipe back-navigation and sidebar-open no longer race (the
  ~50% back-nav regression). The strip is input-transparent: taps pass
  through to the hamburger beneath, and vertical scrolling is
  edge-to-edge including over the strip (the old 30px dead column is
  gone). viewport-fit=cover enabled with real safe-area consumers
  (mobile/portal/drawer headers, composer). Note: merged on owner
  override of the device-QA gate (reviewer pre-committed approval;
  on-device verification rides the production rollout with revert as
  the escape hatch).

## [0.34.18] - 2026-10-07

### Fixed — the queued hardening set

- **applyModelAllowlist delivers provider models named "default"** (#1575,
  #1621): the allowlist check moved pod-side (riding the existing model
  enricher + 24h cache) — a model literally named "default" is delivered
  iff the provider serves it; a default-only allowlist restricts the
  fetched catalog (was: silent fall-through to the FULL unfiltered list);
  relay token scope prefers the attached allowlist (Models-derived scope
  would have minted unrestricted tokens); ValidateModelAllowlist on all
  five credential write paths.
- **Strict decode on the remaining agentd surfaces** (#1565, #1625):
  workflow_execute + user_timezone now carry the #1561/#1564 boundary —
  bounded reads, exactly-one-document, loud diagnostics, 400/413 classes.
- **Cluster-scoped reconcile reads through the direct reader** (#1587,
  #1622): RuntimeEnvironment resolution + StorageClass WFFC detection
  bypass the cache — an RBAC gap 403s immediately and requeues instead
  of silently wedging a worker on a never-syncing informer (#1551's
  defect-1 structural close).

## [0.34.17] - 2026-10-06

### Features — list_models tool, self-correcting call_with_model failures, credential-declared vision metadata (#1624)

- **The `list_models` MCP tool**: the workspace's usable model catalog
  (every model of every connected provider, as provider/model references
  ready for call_with_model's model argument). The seam-level
  `Client.AvailableModels` (GET /provider, raw bytes stay behind the
  Rule-12 seam) replaces the adapter's duplicated parse.
- **call_with_model failures that self-correct**: bare model names get a
  live-catalog did-you-mean ("provider must be included, found matching
  model name: did you mean 'p/text'?"); unknown qualified refs are
  pre-checked against the catalog BEFORE the carrier session exists
  (unknown provider → connected providers named; known provider → its
  model IDs named; case-typo'd refs → case-insensitive suggestions while
  the gate stays case-sensitive); every variant points at list_models.
  The pre-check is fail-open (#1307 direction): a catalog problem never
  blocks a call the wire would accept.
- **Credential-declared vision metadata**: opencode synthesizes an
  all-text-only capabilities block for models absent from its bundled
  models.dev catalog — multimodal custom-endpoint models included
  (probe-verified: config `attachment` lands at
  `capabilities.attachment` in both /config/providers and /provider;
  config cannot reach `input.image`). The credential's per-model
  `attachment: true` declaration is now the truth channel:
  `LLMModelConfig.Attachment` (tri-state) flows FormatOpenCodeConfig →
  catalog, and BOTH resolvers — the seam's ModelInfo (the agent-side
  gates: call_with_model pre-check, transcript repair) and the API's
  `supportsVision` (the picker) — OR-merge it over the synthesized
  false. The refusal message names the declaration path. Resolvers
  agree on every capability-block shape; documented divergence beyond
  it is always in the overstating direction. Recorded-fixture contract
  tests pin the pinned-opencode shapes (both endpoints, happy and
  unhappy); schema-validated config emission; HTTP tools/call
  round-trip pin. Four automated-review rounds (funlen; cross-surface
  semantics split — both resolvers aligned; suggestion-branch coverage;
  comment sharpening).

## [0.34.16] - 2026-10-02

### Features — dev-preview header configuration (design 0062, #1600/#1583)

- **The dev_preview_headers MCP tool**: agents set/clear/list literal
  header name+value pairs for their own dev preview (set/clear/list;
  literal values only — no Secret references, the structural guard;
  ≤20 entries, ≤4KiB values, canonical names, reserved-header denylist).
  State: plain JSON in the memory-backed volume (0600, atomic writes;
  survives agentd container restart, wiped on pod recreation).
  Injection at the dev-preview proxy hop after the tunnel Authorization
  strip — one handler covers both topology modes; agent-set
  X-Forwarded-User delivers clean (the stdlib strips inbound copies
  before the injection point — forward-mode for free). e2e: five arms
  incl. the restart/wipe lifecycle. Note: merged via owner-approved
  override after r1 remediation — GitHub's multi-day pull_request
  event failure blocked the r2 review on four PR carriers.

## [0.34.15] - 2026-10-02

### Fixed — the strict-flip counters made trustworthy (#1614/#1615)

- **A frontable provider missing from a PRESENT handoff** (the
  all-mints-failed shape — the residual failure class of the five-day
  #1611 staging outage) previously delivered raw keys UNCOUNTED in
  migration mode (invisible to the 7-day-zero strict-flip criterion)
  and raw in strict mode (a fail-open arm inside fail-closed). Now:
  migration counts it (relay_fallback_deliveries_total + audit, raw
  still delivers); strict mutes it (per-batch degraded counter,
  slug-deduped). One shared stageability predicate
  (RelayFrontableProvider) governs both the controller's staging set
  and the builder's classification.
- **Controller status honesty**: CredentialsStaged=True now counts
  actually-staged tokens and names mint shortfalls (during the outage
  it claimed "1 staged" with zero staged).
- **Catch-up pins**: pre-arming Active workspaces stage on reconcile
  (the disproven event-tie hypothesis, now guarded green), plus the
  trigger source-pin.

## [0.34.14] - 2026-10-02

### Fixed — agentd restart-storm defenses (the 2026-10-01 incident) (#1613)

- **credential_reload rev gate.** The first relay credential handoff
  (v0.34.13) restarted one workspace's opencode 6 times in 11 seconds:
  the xdg config watcher was already fingerprint+cooldown gated, but
  the CONTROL path (one socket Restart per sidecar credential event)
  had no gate at all. The storm killed an in-flight turn and wedged
  opencode (every turn aborting at birth) until a manual pod bounce.
  `managedProcAdapter.Restart` now peeks the spawn-env mux read-only
  (new `credentialPuller` seam) and suppresses a credential restart iff
  clean pull ∧ not degraded ∧ served rev == the anchored rev the child
  spawned with — failing OPEN on any doubt. Four review rounds hardened
  the deliverable: the suppression is recorded on the SCRAPED sidecar
  registry from the socket outcome (`workspace_restarts_suppressed_
  total`), the sidecar no longer request-time over-counts suppressed
  pushes, restart round trips arm a deadline covering the grace window
  (the 2s client default silently under-counted slow restarts), and
  outcome-unknown transport failures Warn loudly.
- **Cross-uid restart-reason marker.** The shared marker sits in a
  STICKY root-owned dir and 0640 grants the other writer uid group-READ
  only — cross-uid rotation could never work (live EACCES observed).
  Per-uid fallback file on write failure + newest-wins boot read +
  sibling sweep; attribution survives in sidecar mode.
- **F7 e2e row** in the US-70 kind harness: same-rev credential restart
  suppressed with the child pid untouched (socket-verifiable), and a
  sidecar-initiated restart counted on the scraped surface.
- **Label semantics change (socket topology):** credential restart
  events are now outcome-counted as `credential_reload` (previously
  request-time as `env_secrets`/`api_key`). No chart consumer filters
  by reason today.

## [0.34.13] - 2026-10-01

### Fixed — relay staging un-break: the SSL 301 that made the raw-key fallback permanent (#1611)

- **Relay-only key delivery can actually stage now.** Since the secure
  path went live, EVERY workspace's staging pass died at its first
  credential fetch: the controller calls the API's internal
  llm-providers endpoint over plain HTTP in-cluster, but the security
  middleware's `SSLRedirect` (enabled by `RequireHTTPS`, empty
  `SSLHost`) answered with a 301 to `https://<same-host>:8080` — TLS
  on the plaintext port. The controller's Go client followed the
  redirect and failed (`http: server gave HTTP response to HTTPS
  client`), marking every workspace `CredentialsStaged=False /
  StageFailed`. The epic-35 exemption matched only `/internal/`; the
  US-72.3 controller endpoints live under `/api/v1/internal/`. Fix:
  the pre-redirect skip now covers both prefixes.
- **Impact:** nothing ever staged (zero envelope/handoff Secrets, no
  staged annotations), so the pre-flip raw-key fallback bridge became
  a permanent resident for every workspace and the strict-mode
  wind-down clock (7 clean days) never started. Post-deploy, staging
  should succeed on the next reconcile, `CredentialsStaged` flips to
  `True`, and the fallback delivery counter finally begins its
  decline.
- **org-status had the identical latent bug** (same prefix class,
  router.go) — fixed by the same exemption rather than leaving the
  next outage one call away.
- **Tests pin the seam in both directions:** middleware regression
  (mutation-verified red/green), narrowness negatives (no-trailing-
  slash / dash-lookalike / substring traps must still 301), the
  legacy `/internal/` epic-35 exemption pinned against refactor
  deletion, and a router-level integration test through the real
  `NewRouter` wiring armed with `DefaultRouterConfig()`'s
  `RequireHTTPS: true` posture (fails 301-vs-403 with the exemption
  deleted, plus a non-internal-route still-301s parity pin).
- **Verified live** against workspace `d8bed486` (the 301 reproduced
  in-cluster pre-fix; root-cause chain documented in the PR worklog).

## [0.34.12] - 2026-10-01

### Fixed — the API's pre-handler body buffering (SR-6's root, PR #1608)

- **Two latent contract breaks on the uploads route, both as old as the
  feature**: the logging and error-handler middlewares each buffered the
  ENTIRE request body before the handler ran (voiding the streaming
  contract — client pacing never reached agentd's admission control, so
  the §6.6 concurrent-cap boundary was unreachable and #1567's
  deterministic row failed 10 consecutive nightlies), and early
  refusals closed the connection over unread body bytes (RST clobbering
  the API's own 507/429 response — masked until the buffering fix
  exposed it). Captures are now bounded at 4KiB with live stream-through
  (MultiReader), early responses drain exactly the declared remainder
  (memory-free, deadline-bounded with the fired-deadline-survives
  semantics), and oversized captures log declared size only. Also closes
  an unauthenticated memory-exhaustion amplifier (both middlewares ran
  pre-auth on every route with unbounded reads).

### Fixed — busy truth through the SSE pipe (#1602/#1603)

- The frontend's session busy indicator now carries the derived truth:
  running/queued tool work, in-flight parts, and queue depth flow
  through the API's session.status emissions (overlaid from the
  authority snapshot, fail-open documented), the snapshot clone no
  longer drops the Busy field, silent tool runs hold the idle-drop gate
  (stuck-busy closed), compaction counts as busy, and aborted/deleted
  sessions render properly (#786 folded in).

### Features — ACP Stage A (design 0063, PR #1599)

- The adapter's internal event vocabulary for tool executions now
  speaks ACP: native dialect → spec-shaped (status machine, kind table,
  diff content) → the five contract part types, on both the live SSE
  path and history. Unknown events map to Custom and are never
  silently dropped; the part contract is unchanged (byte-identical
  where it matters). No transport change (Stage B remains
  trigger-gated).

### Fixed — nightly test-cluster capacity (PR #1605)

- The 2-node kind retirement never doubled schedulable capacity (the
  control-plane stayed tainted); the nightly config now untaints it,
  pinned by an exact-shape parsed-YAML assertion. First material for
  the migration e2e's rows to ever run.

### Docs — designs 0062 (dev-preview headers) and 0063 (ACP spike) merged

## [0.34.11] - 2026-09-29

### Fixed — global-default secrets reach existing workspaces (#1597)

- **The "Include in all workspaces" flag now means what it says** (#1597):
  global-default user secrets previously bound only at workspace
  creation — a workspace created before the secret existed never
  received it (no binding row → no revision mint → no push; restart
  could not fix it, since bootstrap builds from the same empty
  bindings). The flag is now POLICY materialized into binding rows:
  the secretsreconcile loop converges every Active workspace's
  global-default bindings each pass (before manifest derivation, so a
  flag flip diverges, mints, and notifies in the SAME pass), and
  pod-bootstrap runs the same sync at boot for suspended workspaces.
- **Binding provenance (migration 000033)**: `user_secret_bindings`
  gains `bind_source` (`manual` | `global_default`). Policy convergence
  adds/removes only auto rows — a manual binding is the user's explicit
  claim and always wins; a flag flip retracts the auto rows without
  touching manual ones. Legacy rows backfill `manual` (conservative).
  New metric `llmsafespaces_secrets_reconcile_policy_bindings_total{op}`
  and per-workspace skip reason `policy_sync`.
- **One builder, one truth preserved**: the batch builder and manifest
  tier still read binding rows only — no builder-side union, so the
  reconcile loop's convergence certification stays sound.
- Also fixed in passing: a blocking staticcheck lint failure in
  `pkg/repolint`, and `TestUploadApply_ConcurrentWallTime` false-failing
  on loaded hosts (absolute wall threshold replaced with a same-run
  measured serialized baseline — the load-robust discriminator).

## [0.34.10] - 2026-09-27

### Fixed — the busy-truth cluster, part 2: wedged-turn recovery (#1584, #1586)

- **The sidecar now learns the supervisor respawned opencode** (#1576
  layer 1, #1573 ask 3): the status poller derives generation boundaries
  from the supervisor's ChildPID + Restarts epoch (the composite key is
  namespace-immune — a container restart can reproduce a deterministic
  early PID) and fires the D2 reset and the authority's generation
  reseed at that edge. Previously split mode never noticed a respawn on
  either boot-restore or respawn; the production wiring is source-pinned.
- **Declared tool timeouts are enforced** (#1576 layer 2): a tool
  input's declared timeout registers a per-part deadline; the reconcile
  pass folds RUNNING parts past their own deadline terminal (ERROR +
  declared-timeout reason, first and above the store gate). Zero
  heuristics — no declaration, no action.
- **The wedged-busy view dies with the fold** (#1576 layer 2's busy
  effect): a folded terminal part no longer holds the session busy
  (active count is non-terminal TOOL parts only — the part stays
  renderable), the fold clears the streaming busy-latch and marks the
  session ERROR (arming #1578's terminal veto), and a fold-dead hold
  refuses stale store-BUSY re-derivation until a real harness event —
  including across stall-wake reseeds (the r3 fix: the hold is
  snapshotted and re-armed on BUSY seeds; B1-pinned end to end).
- **Restart deferral is on probation with numbers** (the owner's seam):
  the busy reads sit behind a swappable deferBusySource and the decision
  surfaces deferrals-fired, a defer-stall histogram on all three legs,
  and the orphaned-flag clear rate — the keep/replace/remove call is now
  a data question.
- **The runtime-env-reader ClusterRole** (#1586, bf54c386, #1551): fixes
  namespace-posture resolver starvation; the posture gate asserts the
  reconcile path.
- Docs-only #1585 (design 0062, dev-preview header configuration) is
  held out of this train pending owner sign-off.

## [0.34.9] - 2026-09-26

### Fixed — the busy-truth cluster, part 1 (PR #1578)

- **Verify failures can no longer kill live sessions** (#1573 part 1): a
  missing or malformed agentd binary pin is now an operator signal (exit 87 —
  loud via termination log, controller condition/event/metric, never the
  tamper verdict) instead of a fail-closed kill; the tamper verdict (81) and
  its message contract are unchanged. A stale baked agentd binary now refuses
  to run under the overlay contract (exit 88, mount-prefix fallback that a
  sanitized environment cannot disable) — the 2026-09-25 incident class
  (workspace b150f355: a pre-hardening baked binary re-exec'd with wiped env,
  its verify failure group-SIGKILLing two live turns) is structurally dead.
  The controller detects all four exit classes; the crashloop skip covers
  them.
- **busy means autonomous progress pending** (#1574, the owner's rule): busy
  is now derived once, from data — streaming, running tool executions,
  queued ones, and in-flight turn machinery all count; waiting on a
  permission/question prompt does not (its own surface). The single
  definition feeds the projection, snapshots, and statusz's authority
  overlay in both directions (false-IDLE and tracker divergence); an errored
  session is never busy (terminal veto, lift-pinned — a new turn re-marks).
  ABI contract updated: consumers read busy, never recompute it.

## [0.34.8] - 2026-09-25

### Fixed — the relay arming root cause and incident closure (#1546/#1548, design 0061)

- **Controllers could never arm relay-only delivery** (#1548's literal root
  cause, found by the M3 posture gate on its first real execution): the flag
  registration returned its struct by value while the flag package bound into
  the local — `flag.Parse` wrote an orphaned copy and `relay-only-key-delivery`
  stayed false under every value, on every release since #1448 (v0.34.4
  through v0.34.7 all audited affected; no released controller ever armed).
  Fixed at both flag seams (relay and free-models refresher — the same
  byte-identical bug), pinned three generations deep (seam, gate-structural,
  caller-wrapper), and closed tree-wide by class sweep (the remaining
  registrars are pointer-safe by construction). First live arming verified on
  kind by the posture gate; v0.34.8 is the first release whose controller can
  arm at all. (PR #1566)

### Features — design 0061: relay delivery hardening (PRs #1553/#1559/#1556/#1557/#1552/#1566)

- **M1 crash-loud arming**: a controller deployed relay-only that fails to
  arm exits 85 instead of running un-armed (#1553).
- **M2 migration fallback + both counters**: absent or expired staged
  handoffs deliver the pre-flip raw-key batch (migration mode, the chart
  default) with `relay_fallback_deliveries_total` firing at the exact moment
  of harm; `relay_degraded_batches_total` survives both modes; strict mode
  preserves the fail-closed class (#1559).
- **M3 posture gate**: a CI job cold-installing the chart's own shipped
  defaults on kind and asserting the four §5 checks; on its first real
  executions it caught its own invalid jsonpath, the arming root cause, and
  the RBAC bindings apply-loss, then ran green twelve times (#1556, #1566).
- **M4 CredentialsStaged**: the relay batch outcome surfaces as the existing
  condition on the Workspace CRD (#1557).
- **Posture RBAC fixes** (#1552); the api-leader-election and
  api-platform-info bindings moved to a dedicated template after a
  whitespace-eaten doc separator silently dropped one from every apply, with
  a doc-boundary class pin (#1566); namespace-scope cache-scoping derivation
  fixes the drill-shape crashloop (#1558).
- **Migration-recovery e2e** (design 0061 §10/§11), closing #1546's evidence
  (#1566).

### Fixed — MCP transport boundaries (PRs #1572/#1564)

- **send_message argument recovery**: model-emitted duplicated fragments in
  tool arguments (the #1530 class — proven by escaped-quote forensics, race
  falsified by 11,501 harness-exact wire bodies, now CI-wired as a standing
  probe) are recovered and delivered with a warning field; duplicate-key JSON
  bodies (intent unrecoverable) refuse loud with -32602, duplicate-path
  REPORTS capped (first 16 + count, paths truncated, join bounded —
  attacker-shaped amplification closed by construction and pinned); the raw
  read bounded by the socialized 1MiB cap (#1572, closes #1530). Misplaced
  params keys and trailing data reject loud with exact diagnostics, the
  spec's additive `_meta` key allowlisted (#1564, closes #1561).

### Fixed — upload admission and the nightly instrument (PRs #1563/#1567/#1545/#1540/#1542/#1544)

- **Admission precedence**: the count-cap check now precedes the budget
  clause — the 5th-concurrent 429 boundary (§6.6) was unreachable at shipped
  defaults (#1563); the SR-6B row forces the admission overlap
  deterministically (#1567). Upload serialization removed with its latency
  catch reclassified as the known-issue skip (#1545, #1540); the nightly's
  epic-72 evidence lane un-hostaged (#1542); the arbitration's final five
  rows closed — 29/29 contract-correct (#1544).

### Security — legacy-key scrub and rogue-agent sweep (US-72.6, PR #1537)

### Fixed — the agentd flake family (PRs #1568/#1547)

- **#1532 instances 1+3 de-timed**: the staging sweeper and watchdog clock
  sites route through an injectable seam (production byte-identical,
  behaviorally pinned); tests assert ordering and window boundaries
  deterministically instead of racing the runner; the supervisor family
  triaged I/O-inherent (instance 2 open) (#1568). The watchdog flake's
  signature decoded and the supervisor env read guarded (#1547).

### E2E — sidecar upload rows un-skip (design 0060 PR4, #1524)

## [0.34.7] - 2026-09-22

### Features — saved prompts and slash commands (#1496/#1499, PRs #1502/#1503/#1509)

- **User prompt manager, full stack**: a settings surface where users CRUD
  saved prompts (name + content, owner-scoped storage, typed clients in all
  four SDKs), recalled in the chat composer via `#` — a popup with live
  filtering, keyboard navigation, and inline expansion. The `#`-collision
  matrix is pinned deliberately (markdown headings suppressed, `C#`/`a#b`
  word-boundaries respected, recursion-guarded expansion).

### Features — file uploads in sidecar mode (design 0060, PRs #1515/#1516/#1518/#1523)

- **Uploads now work in the hardened sidecar configuration** via staged
  delivery: the sidecar stages bytes on a budgeted memory area (admission by
  reserved bytes — credential delivery is protected by construction), the
  supervisor writes the PVC as uid 1000, with write-time disk re-checks,
  atomic renames, orphan hygiene, and full observability. Disk/memory safety
  per the owner's binding directive; live-validated end-to-end by the nightly
  (persistence across suspend/resume, cross-tenant isolation, mid-kill
  recovery — all green in sidecar mode, first time in history). Operator
  knobs in Helm with typo-rejection at boot.

### Security — credential-plane hardening (#820, PRs #1526/#1534/#1529)

- **Raw provider keys off workspace pods by default**: relay-only key
  delivery flips on by default — keys are sealed into per-workspace envelope
  Secrets in a dedicated namespace with a per-request BYO resolver; the
  uid-1000 agent space never receives them. Exercised-rollback drill,
  live-fleet canary waves, and the runbook ship with it.
- **Permission tiers enforced**: the harness's directory-permission config is
  written to the live key (the months-inert shape is fixed, live-proven, and
  CI-tripwired), with the tier floor (pre-allow working paths, hard-deny
  credential surfaces, ask ambient) and five closed escape classes.
- **Self-send guard on inter-agent messages**: target==origin delivers with a
  loud warning — the orchestrator misfire class, closed at send time.

### Fixes — platform behavior

- **Suspend is bounded-graceful everywhere** (#1507/#1510): the busy-session
  drain gate is removed on suspend paths (a wedged agent can no longer block
  suspend indefinitely — the flap physics documented in-code); termination
  grace is explicit and tunable with a loud floor.
- **Refresh Compute is the force path** (#1505/#1506): the user-consented
  refresh stamps a generation-keyed force marker; the controller deletes the
  pod on first reconcile. Automated suspends keep the polite drain.
- **The parent-id contract, everywhere** (#1517/#1522/#1527): eight
  production surfaces returning opaque 500s on nonexistent parent references
  (workspaces, triggers, runs, MCP bindings, credentials, org members) now
  answer named 4xx — create and update paths, live-patrolled by new nightly
  rows. Two independent FK sweeps confirm the class is closed.
- **Session-index ground truth** (#1487): message counts rebuild from harness
  truth during reconcile (truncation-sentineled, never persisting a floor).
- **DAG retry-intermediate cleanup** (#1492), **agent-origin badge full-ID
  wrap** (#1489), **CI release-tag race structurally closed** (#1483).

### Fixes — test infrastructure (the nightly resurrection)

- The full-system nightly now completes end-to-end for the first time in the
  project's history: four never-executed harness corpses resurrected, sweeps
  that never swept now verify, the schedule is off-peak (2:17am Pacific),
  scale rows run at honest envelope, LLM-cred rows gate loudly, attachment
  rows run fully in both container modes, and the automation arbitration
  executes on a fully-swept platform. Test-side flake classes closed
  (Playwright detached-node dispatch, #1520).

### Fixed
- **#1519** — Triggers update-path workflow-existence contract: PATCH retargeting to a nonexistent or cross-owner workflowId now answers the named 400 "target workflow not found" (create parity), not the opaque 500 (store FK) or silent persist (cross-owner) of the pre-fix asymmetry. The check fires on the post-patch merged view inside the mapping-touching block — de-opt patches on stored ghosts 400 too; non-mapping patches stay editable.

## [0.34.6] - 2026-09-20

### Fixes — activating the v0.34.5 origin-provenance feature (#1488, #1489)

- **opencode overlay /plugins directory was untraversable (PR #1488)**:
  BuildKit applies `COPY --chmod` to implicitly created parent directories,
  so the 644 intended for the plugin file landed on /plugins itself — no
  non-root process could traverse it, the origin plugin silently no-loaded
  on every v0.34.5 pod, and send_message ran in self-declared fallback
  mode. Fixed to 755 with three pin layers: source allowlist (repolint),
  built-image tar-header checks in CI, and the incident documented as the
  motivating case. Pods activate injected-mode on the next recreate.
- **Origin badge truncates long session IDs (PR #1489)**: the provenance
  badge ellipsized the session ID; it now renders in full (break-all
  span, house convention) with a hover title for copying. Pinned by a
  real-browser layout row that fails on both truncation mutations.

### Fixes — release pipeline integrity (#1483)

- **CI manifest jobs no longer emit semver tags (PR #1483)**: the release
  commit's own main-CI manifest pushes raced the Release workflow onto
  the same appVersion tag (the v0.34.5 bump incident), making tag-based
  digest fetches unreliable. ci.yml now emits no version tags at all —
  release.yml is the sole semver writer — enforced by spelling-proof
  structural pins including raw-push tool markers.

### Fixes — session index ground truth (#1487)

- **message_count rebuilt from harness truth (PR #1487)**: the reconcile
  pass now folds in bounded count walks (page-capped, with a truncation
  sentinel so a floor is NEVER persisted as ground truth), writes
  absolutely on drift, and stays write-free when converged — closing the
  drifted-count class the index could never self-heal.

### Fixes — workflow-run retry hygiene (#1492)

- **DAG node-retry intermediates cleaned (PR #1492)**: the #1476
  superseded-attempt cleanup is adopted by the workflow-run executor —
  every non-final failed attempt's session is torn down over the honest
  204/502 route, with author-pinned sessions (spec sessionId) explicitly
  never cleaned.

### Fixes — nightly harness reliability (#1482, #1484, #1486)

- **ExecuteSmoke corpus completed (PRs #1482/#1484)**: all ten
  nightly-registered harness scripts now must execute under shim
  traversal to pinned depths — the never-executable class that hid three
  corpses and a dead api() is structurally closed.
- **Harness workspaces cleaned on every exit path (PR #1486)**: the
  attachments and test.sh harnesses leaked standing workspace pods into
  downstream suites (≈ exactly the CPU margin us-70 lacked — nightly
  35437562027's AC-1c exhaustion). Live-verified on the next run: census
  5 → 3, AC-1c passes.

### Changes — nightly schedule (#1485, #1491)

- **Nightly moved to 09:17 UTC (2:17am Pacific), off-peak odd-minute
  (PR #1491)**: GitHub's scheduler fired the old 06:00 UTC top-of-hour
  slot 4–6h late on an 11-run sample. A concurrency group (PR #1485)
  guards against any double-trigger. First run on the new slot delivered
  results in the owner's morning window as designed.

## [0.34.5] - 2026-09-19

### Features — agent-to-agent messaging provenance (#1465, PR #1469)

- **send_message origin metadata, hybrid and mode-labeled**: inter-agent
  messages now carry a versioned sentinel (`lsp:agent-message-v1`) with the
  originating session, auto-injected server-side. PRIMARY: a first-party
  opencode plugin (shipped in the pinned overlay artifact — design 0053 §3
  amended: digest-pinned platform plugins are part of the delivery
  contract) stamps the calling session via the documented
  tool.execute.before hook (mode "injected"); FALLBACK: a validated
  model-supplied from_session_id (mode "self-declared") when the plugin is
  absent or drifted — delivery⇔attribution holds in every mode and a
  degraded pod self-reports. Frontend renders agent-origin messages
  user-side with a provenance badge; a CI freeze-pin job guards the hook
  contract against opencode bumps. The opencode overlay image digest
  changes with this release.

### Fixes — routine fire lifecycle closure (#1454/#1470/#1473/#1476, PRs #1472/#1471/#1474/#1477)

- **One accounting primitive (#1454, PR #1472)**: the four copy-pasted
  increment/disable blocks and both target predicates collapsed into
  accountTriggerFailure + routineTargetWorkspace — pure refactor,
  behavior-pinned identical (characterization pins proven green on
  pre-refactor main).
- **Failed fires record their sessions (#1470, PR #1471)**: the agent-node
  envelope carries sessionId on success AND error; failed
  PreserveOnFailure/PreserveAlways fires origin-record and index their
  surviving sessions; ephemeral sessions are torn down on every failure
  leg; an opencode-DELETE 404 counts as gone (no phantom survivors).
- **Drain-door gaps closed (#1473, PR #1474)**: targetless drain fires now
  account and auto-disable (the #1440 cron guard's twin); transient
  trigger-fetch errors leave pending fires for re-drive instead of
  permanently failing them.
- **Retry intermediates cleaned (#1476, PR #1477)**: superseded retry
  attempts' sessions are deleted via the authorized route (never the
  final attempt's); the agent-node timeout leg surfaces 200+errorCode so
  timed-out fires' surviving sessions are recorded (script-node legs stay
  504 — the engine's pre-script branch has no ErrorCode handling).

### Fixes — script-node environment contract (#1455, PR #1475)

- **script_env_unavailable fails loud and classified**: agentd probes the
  scriptwrap prerequisites (writable temp dir, interpreter) before
  execution; sidecar-mode scratch containers now fail with a named,
  attributed error code (pinned outside the transient retry class — an
  environment does not heal in 2s) instead of an incidental script_failed.
  The http-node reader's secrets-env path now shares the US-4b coordinate.
  Runbook + epic-64 contract documented; Option-B (execute in the
  workspace container) remains an open design ruling.

### Fixes — e2e harness reliability (#1473/#1480/#1478, PRs #1474/#1480/#1478)

- **Three harnesses resurrected**: the api() status side-channel died in
  every caller's subshell — the 1410 harness had never executed, 1452 and
  1342 never called harness_start (killed at seed_workspace on every
  nightly). All three now run under a shared ExecuteSmoke shim layer
  (curl/kubectl fidelity, verdict gates, whsec_ leak bans), with WS_BASE
  canonicality pinned in the live unconditional form. Sister-script smoke
  coverage extension to the remaining eight nightly scripts is queued
  follow-up work.

## [0.34.4] - 2026-09-19

### Fixes — routine fire follow-up ledger (#1452–#1458, #1467)

- **Prompt growth under memoryMode=last_result (#1453, PR #1462)**: the
  captured result under captureMode=full embeds the round's full prompt,
  so injecting it verbatim into the next round's {{.prevResult}} compounded
  the prompt unboundedly (round N carried round N-1's prompt, which carried
  round N-2's result...). Both injection arms (single and multi-run) now
  reduce the stored envelope to {response, tokens} at read time; stored
  blobs that are not the expected envelope fail closed (placeholder left
  unreplaced, Info-logged) instead of passing unverifiable bytes into a
  prompt. Storage format and capture semantics unchanged.
- **Session-create failures rejoin the transient retry class
  (#1457/#1458, PR #1466)**: agentd's ephemeral session create collapsed
  every failure into session_not_found, hiding provider blips from the
  #1441 retry classifier one leg early. agentd now distinguishes
  session_create_failed (wrapping the transport error or opencode status);
  the classifier retries it alongside script_failed wrapping 5xx; the
  pre-script leg routes through executeWithRetry like the agent leg. A
  round-1-caught regression ships closed: a 200 create body with an empty
  ID is a failure, not a phantom-delivered fire.
- **Preserved routine sessions appear in the workspace session list
  (#1452, PR #1464)**: localization proved the pod-side list was never
  broken (session registered and listed on the pinned binary,
  restart-stable) — the gap was platform-side: GET /workspaces/:id/sessions
  serves only the PostgreSQL session_index, and no routine fire path ever
  wrote it, so visibility raced the 30s usage-stream idle gate. The engine
  now indexes preserved sessions at fire completion (same gate as the
  origin write), best-effort and non-fatal. Follow-up: #1470 (failed
  PreserveOnFailure fires and drifted deliveries still miss both tables).
- **Update path enforces the memory/capture cross-constraint (#1467, PR
  #1468)**: PATCH could flip a trigger to memoryMode=last_result without
  captureMode=full, which create rejects. The update handler now guards
  the post-patch merged view with the same error, byte-identical via a
  shared constant. Nightly harness bug fixed alongside: R8's R5_WS was
  undefined and set -u aborted every prior run at that line.
- **Nightly e2e: F8 executes for the first time; Epic 68 sidecar gate
  fixed (#1456, PR #1463)**: F8's Service discovery used a label the
  valkey Service does not carry — the check silently SKIPped on every run
  in history while the job actually failed at attachment row E2, where
  the sidecar gate probed only spec.containers and missed the native
  (init-container) sidecar, sending uploads into its read-only
  /workspace. F8 now looks up the Service by name with a three-way
  verdict (no-verdict no longer gates the ten downstream suites); the
  gate probes both container lists and loudly skips E2/E10/E11 in
  sidecar mode per design D1.
- **CI: cmd/relay-router race flakes (rides PR #1466)**: two US-72.2
  tests (watch-delete recovery, metrics scrape) raced async harness state
  and intermittently failed every PR's required full-suite race check;
  both now settle-bounded before asserting (test-only).

## [0.34.3] - 2026-09-18

### Fixes — routine fire resilience

- **Bounded retry on transient upstream 5xx (#1441 failure half, PR
  #1451)**: routine agent calls retry transient model-provider blips
  (agentd transport / opencode 500-502-503) up to three attempts with
  linear backoff — a single blip previously failed the fire and burned
  auto-disable budget. TIMEOUTS are deliberately excluded (fresh-session
  retries risk double execution; 10m-timeout retries would triple the
  scheduler worst case); exhausted retries fail the fire burning exactly
  ONE budget unit. Follow-up ledger: #1452-#1458 (session-listing
  surface, prompt growth, session-create retry leg, pre-script retry
  leg, lifecycle consolidation, interpreter environment).

## [0.34.2] - 2026-09-18

### Fixes — fire observability + security

- **Routine fire results are observable, and the fires endpoint is
  owner-scoped (#1441 observability / PR #1446)**: failure causes and
  captured outputs were written to a column no read path selected —
  routine failures were undiagnosable from outside. The fires list now
  carries `result` (distinct from `actionResult`), on both the user API
  and the agentd `trigger_fires` tool. The reviewer-caught pre-existing
  hole ships closed with it: `listFires` never used its owner params —
  any authenticated user could read any trigger's fires by UUID (and
  trigger UUIDs travel in shared webhook URLs); now guarded like every
  sibling (404 on mismatch). OpenAPI updated; nightly e2e rows assert
  captured-success content and failure-cause visibility end to end.

## [0.34.1] - 2026-09-18

### Fixes — scheduler

- **Targetless triggers fail loudly (#1440, PR #1443)**: deleting a
  workflow SET NULLs the referencing trigger's target (FK, migration
  000020) — the trigger then ticked silently forever: no fire rows, no
  failure count, no auto-disable, and the loud missing-workflow path
  was unreachable for real deletes. The nil-target guard now records a
  FAILED fire (`trigger_has_no_target`), increments
  `consecutiveFailures`, and honors `autoDisableAfter` — route-agnostic
  (covers the FK route and the #1442 create-anomaly consequence).
  Store integration test pins the FK semantics; nightly R4d covers the
  delete route end to end.

## [0.34.0] - 2026-09-18

### Features — automation (design 0059: trigger input mapping)

- **Triggered runs can finally satisfy schemas — #1425 + #1419 closed**
  (PRs #1439 + #1438): workflow-mode triggers gain `inputFrom`
  (envelope | body | mapped, default envelope — existing triggers keep
  byte-identical behavior) and an optional static `input` document.
  `inputFrom: "body"` (webhook sources) makes the posted payload the
  run input directly — schema-authored workflows stop reaching into
  `input.body.*`; `mapped` validates the static document against the
  workflow's inputSchema at trigger create; new un-opted envelope
  wiring against a schema requiring non-envelope properties is rejected
  with a remediation 400 (the V1-V7 create/update matrix; update runs
  only the rules whose inputs the patch touches).
- **Opt-in fire-time validation with redacted failure records**: fired
  runs carrying input mapping are validated before queueing; a mismatch
  records a `validation_error` fire with TYPED violations
  ({jsonPointer, keyword, message} — locations only, never instance
  values, recursively capped at 4 KiB with a truncation marker) and
  drives the failure counter/auto-disable; a non-compiling stored schema
  records `{"code":"invalid_input_schema"}` instead. Zero node
  executions burned on invalid input.
- **Webhook non-JSON fallback aligned** to the {raw, content_type}
  shape; migration 000031 (additive + reversible) carries the new
  triggers columns; agentd trigger_create/trigger_update/
  workflow_create/trigger_fires descriptions teach the contract
  (drift-pinned); nightly e2e rows R6a-c cover the wiring 400, the
  mapped-doc validation pair, and signed webhook deliveries — payload
  as top-level run input on the happy leg, redacted validation_error
  fire (no instance echo) on the unhappy leg.

## [0.33.2] - 2026-09-18

### Fixes — agent prompts

- **Dotted-path agent-prompt templating (#1417, PR #1430)**:
  `{{.body.topic}}` resolves through nested maps — parity with
  condition-node expression depth; webhook-driven prompts address the
  payload directly instead of inlining `{{.body}}`. Single-pass
  rendering: substituted values are never re-expanded (payload fields
  cannot smuggle refs into the prompt), unclosed refs never swallow
  valid ones (cross-newline or same-line), unresolvable refs stay
  literal. Back-compat preserved: any-charset top-level keys and flat
  dotted keys keep their pre-change rendering. Documented on the
  workflow_create tool surface; a registered nightly e2e (echo-upstream
  rows, happy + unhappy) pins it end to end.

## [0.33.1] - 2026-09-17

### Fixes — workflows

- **specYaml accepts real YAML** (#1418, PR #1428): extractSpecJSON now
  parses block- or flow-style YAML via yaml.v3 into the JSON shape the
  validator expects (valid JSON still passes through untouched); exactly
  one document is required — multi-doc and trailing YAML are rejected
  rather than silently truncated, and neither-JSON-nor-YAML input fails
  with a dialect-naming error instead of the old misleading JSON parse
  message. Create and update paths both covered.
- **inputSchema write gate requires object-rooted schemas** (#1433, PR
  #1435): a schema that compiles but roots at string/number/array made
  every subsequent run 400 ("got string, want object"); the write path
  now rejects non-object roots with a named error. Explicit JSON null
  normalizes to schema-less (create writes no schema; update keeps the
  stored one), and a null/absent stored schema behaves schema-less at
  run time.

### Fixes — agentd

- **Workflow agent-node harness POST is keyed** (#1327, PR #1436): the
  execution identity (workflowID/nodeID/runID) now threads API→agentd
  and keys the transcript POST (`msg_wf_<workflow>_<node>_<run>`) —
  retries/reruns of the same logical node execution upsert instead of
  appending duplicate transcript messages (the #1315 duplication class,
  closed for the outbox path). Routine triggers key on
  trigger/fire identity the same way.

### Fixes — CI

- **Nightly e2e unblocked** (#1437): the 8+-day nightly failure was a
  sparse `api.extraEnv[2]` --set against the chart's empty default
  rendering nulls at indexes 0-1 (template nil-pointer at chart
  install). The nightly now rides dense index [0]; the US-70 lockstep
  pin test asserts each workflow's dense layout separately.

### Documentation

- **Design 0059: trigger input mapping** (PR #1434): the merged design
  for #1425/#1419 — per-trigger `inputFrom` (envelope | body | mapped)
  plus a static `input` document, create/update wiring guards (V1-V7),
  opt-in fire-time validation with redacted location-only violation
  records (recursive 4 KiB cap), and byte-identical legacy defaults.
  Implementation follows.

## [0.33.0] - 2026-09-17

### Features — secrets

- **US-72.1: StagingProvider envelope (KMS/HPKE) + dynamic staged-key
  redaction rules** (PR #1407): `pkg/secrets.StagingProvider` implements
  the design-0058 §4.2 `stg:v1` envelope — wire format
  `stg:v1:<alg>:<keyID>:<base64(payload)>` with `alg` ∈ {aes-256-gcm,
  hpke} and the header (version + algorithm + plaintext keyID) bound as
  AEAD AAD, so an envelope cannot claim an algorithm or key it was not
  sealed under. KMS mode stores the 32-byte local KEK only KMS-wrapped
  in `llm-relay-kek` — never plaintext bytes in any artifact. The
  owner-directed redaction integration (§4.9 addendum) lands in
  `pkg/redact` as dynamic staged-key rules: redaction (payload hygiene)
  and staging (credential delivery) remain separate mechanisms meeting
  at exactly one place — the seal/resolve seam. 1.7k lines incl.
  dynamic-redaction and staging-provider suites plus benchmarks.

### Fixes — automation (live e2e findings #1410–#1415, PR #1420)

- **Cron triggers fire at the schedule they were given, not stale
  slots** (#1410): `UpdateTrigger` gained a `NextFireAt` column, and the
  update handler recomputes the slot the moment `sourceConfig` changes
  (previously a rescheduled trigger kept firing at the OLD schedule's
  time until that slot passed). A stale (past) slot is refreshed on
  disabled→enabled re-enable — transition-guarded so a no-op
  `enabled:true` never pushes an imminent-but-unclaimed fire.
- **Create validates schedules and never fires immediately** (#1411):
  cron exprs are parsed (five-field syntax) and tz validated (IANA) at
  create/update — 400 on garbage instead of the silent hourly retry
  loop — and `next_fire_at` initializes to the schedule's first real
  occurrence instead of `now` (every newly created enabled trigger
  previously fired ~7s after creation). Shared logic in the new
  `pkg/workflows/schedule.go`; the engine keeps legacy fallbacks for
  pre-validation rows.
- **DAG triggers work from the pod automation surface** (#1412):
  `workflowId` (camelCase — the snake_case alias is normalized,
  contradictory duplicates 400) no longer collides with the forced
  routine stamp; the pod handler gates the target on existence, owner,
  and targeting THIS pod's workspace (404/403). Firing at a deleted
  workflow now records a FAILED fire with a workflow-not-found payload
  and drives the failure counter / auto-disable — previously a silent
  forever-tick. All workspace/workflow keys fold case-insensitively
  (the decoder binds DTO fields case-insensitively; exact-spelling
  strips were bypassable via variants like `workspaceid`).
- **Workflow runs enforce inputSchema** (#1413): run input is validated
  against the workflow's `inputSchema` before queueing (400 with schema
  detail — previously garbage inputs burned node executions and failed
  deep in the DAG with confusing errors); schemas are compile-checked at
  workflow create/update. Trigger-fired runs deliberately bypass (the
  system envelope can never satisfy user schemas) — documented at the
  site, design options tracked in #1425.
- **Script failures name their cause** (#1414): script node language is
  validated at spec time (`python|node`); pre-execution failures keep
  their real error (`unsupported language: bash`) instead of the
  swallowed `exit -1: ` with empty stderr; real process exits keep the
  `exit N: stderr` shape.
- **Agentd MCP tool descriptions match the contracts** (#1415): the
  invented node vocabulary (transform/parallel/delay/mcp_call) is
  replaced by the validated four (script/agent/http/condition) with the
  script-node `handler(input) -> dict` contract, the `workflowId`
  spelling, targetWorkspaceId requirements, and no-immediate-fire
  semantics — content-pinned by drift tests so the class cannot
  silently return.

### Fixes — automation (pod seam, #1426 via PR #1431)

- **The pod-scoping invariant holds on the update path**: the rule
  above (a pod schedules work only in ITS workspace) was create-only —
  `trigger_update` replayed caller `workspaceId`/`workflowId` verbatim,
  allowing retargets to other workspaces or cross-workspace DAGs.
  Update patches now scope exactly like create (workspace retargets
  forced here; workflow retargets gated 404/403, folded
  case-insensitively — a `WorkflowId` variant previously escaped the
  gate entirely; clearing a DAG target lands the routine HERE; JSON
  null is an explicit 400).

### Fixes — platform

- **Epic-71 test flakes** (PR #1408): outbox-verify persistFirst data
  race fixed plus contended timing windows.
- **CI: gVisor bundle sidecar tree** (PR #1406): install step stages
  gvisor_sentry under STRICT policy.

### Testing — automation e2e

- Nightly kind-cluster rows R1–R5 (`local/issue-1410-1412-automation-
  e2e.sh`): create validation + first-slot, immediate reschedule,
  no-op-enable slot stability, missing-workflow failed fire with
  failure accounting, and run-input schema enforcement — API-only and
  LLM-free (ghost-workflow targets), with structural pins so rows
  cannot silently drop. Real-PG `UpdateTrigger` next_fire_at
  persistence row added to the integration suite.

## [0.32.1] - 2026-09-17

### Fixes — webhook triggers were unreachable at their advertised URL

- **Receiver resolved the wrong ID** (PR #1404): create/rotate advertise
  `/api/v1/hooks/<triggerID>` but the webhook row gets an independent
  `uuid.New()` id, and the receiver looked the path param up as
  `webhooks.id` — two UUIDs that can never match, so every webhook
  trigger ever created returned 404 at its advertised URL before HMAC
  verification. The receiver now resolves by trigger_id
  (`GetWebhookByTriggerID`), repairing all existing webhooks with zero
  migration; delivery dedup keys on the resolved row identity. Dead
  `Store.GetWebhook` removed; contract comments corrected. Guarded by a
  cross-handler e2e (`TestWebhookE2E_AdvertisedURLDelivers`): real
  create → advertised URL verbatim → rotate → signed POST → 202 + fire
  + queued run, plus bad-signature/unknown-id/duplicate unhappy legs.

### Features — agentd

- **`trigger_rotate_webhook_secret`** (PR #1405): the automation
  surface could create webhook triggers but never obtain a signing
  secret (create doesn't return one; rotate lived only on the user
  API). Delegates the existing rotate over pod identity; the response
  `{webhookSecret, webhookUrl}` surfaces verbatim to the owner's agent.
  Rotation is AUDITED — `trigger.rotate_webhook_secret` event with the
  resolved owner as actor (previously rotate issued credentials with no
  audit event while create was audited), the secret never enters the
  audit row. Also adds `TestMCPHandler_EveryAdvertisedToolDispatches`
  (every tools/list name must survive the dispatcher — kills the
  advertised-but-uncallable class caught in review).

## [0.32.0] - 2026-09-16

### Features — agentd automation tools (trigger_* / workflow_*)

- **Automation CRUD + debugging over pod identity** (PR #1402, 2 review
  rounds): eleven MCP tools on `/v1/mcp` — `trigger_list/create/update/
  delete/fires` and `workflow_list/create/update/delete/run/runs` —
  backed by `/internal/v1/automation` (13 routes) and a contained
  opencode seam. The surface authenticates the pod (TokenReview → SA
  principal → namespace+workspace match), resolves the owner
  server-side, and delegates to the EXISTING user handlers — auth +
  scoping only, zero duplicated domain logic. Trigger-create forces the
  routine target to this pod's workspace (a pod cannot schedule work
  into other workspaces). Bodies pass through verbatim (schema-decoupled:
  platform schema evolution needs zero agentd changes; agents learn
  shapes from live `*_list` output, and platform validation errors
  surface verbatim); patches carry caller fields only (id rides the
  URL, workspaceID the query); IDs are UUID-validated before any dial.
  `trigger_fires` (per-fire status, input envelope, error payloads) +
  `workflow_runs` (statuses, error codes) are the debugging reads;
  `workflow_run` is the manual fire button. The first review round
  caught three body-path defects (drained-body replay, query-clobber in
  the resolver guard, un-unwrapped tool wrapper keys) — all fixed with
  delegated-handler integration coverage against the REAL handlers,
  plus an exact-key workspaceID sniff (case-insensitive JSON folding
  could otherwise mix the DTO spelling into the identity check).

## [0.31.0] - 2026-09-16

### Features — cross-session management + user timezone

- **`send_message` + `abort_session`** (PR #1382, 6 review rounds): the
  cross-session management pair. `send_message` delivers a text message
  to an existing session fire-and-forget — the reply stays in the
  target; busy targets queue server-side and deliver at the turn
  boundary (L2-proven on the real binary); abort drops queued input
  (disclosed). `abort_session` stops a target's current turn via the
  consolidated, sessionID-validated `Client.Abort` (hardening the
  API-proxy interrupt path). Detached goroutines capture their logger
  at spawn — the cross-test global-log race class is closed.
- **Live browser timezone for `get_datetime`** (PR #1389, 10 review
  rounds): the tool reports user-local time with a `source` field
  (`argument` | `browser` | `pod`). The frontend reports the browser's
  IANA zone as a user setting; the API pushes it to workspace pods on
  every SSE connect and on setting update (`fanOutTimezonePush`);
  agentd serves `/v1/user-timezone` (§D1-gated, IANA-validated against
  embedded tzdata — FROM-scratch delivery carries no system zoneinfo,
  and a CI tripwire gates the embed's removal). The `timezone` key is
  absent from the JSON when unknown, never faked. SDK/MCP callers pass
  an explicit IANA argument. Kind-cluster e2e (Test 5b) gates the full
  pod-side channel nightly.

## [0.30.1] - 2026-09-15

### Fixes — agentd

- **`session_metadata` context usage mid-turn**: busy sessions reported no
  `context_tokens`/`context_limit`/`context_fill` — opencode zeroes the
  in-flight assistant message's token stamp until step completion, and
  both prompt-token scans (the wire seam's `SessionPromptTokens` and
  agentd's `fetchSessionPromptTokens`, which feeds fillGaps and statusz
  `ContextUsed`) stopped at the placeholder. Both scans now skip
  zero-total stamps and report the last COMPLETED step; post-#1342
  interrupt-first restarts had made the twin's blindspot permanent.
  Live-proven against a busy 0.30.0 session (0 vs the real 559,623).
- **`create_session` guidance contract**: the description now encodes the
  decision rule — use ONLY for independent fire-and-forget work the
  caller will not depend on, or tasks requiring human input / intended
  for human consumption; the result never returns to the caller; for
  outcome-needed autonomous work use the task tool (blocking, returns
  the result). Prompt InputSchema description carries the no-return
  line too, pinned alongside the 11 tool-description assertions.

## [0.30.0] - 2026-09-14

### Features — agent self-management (PR #1364)

- **Seven new agentd MCP tools** on `/v1/mcp`: `rename_session`,
  `rename_workspace`, `call_with_model` (per-call model override with
  optional image attachments, catalog-checked), `create_session`
  (top-level peer session, fire-and-forget delivery), `get_datetime`,
  `session_metadata` (message counts, context-window fill, token usage,
  age, busy flags; read-only aggregate with a pinned secrecy contract),
  and `compact` (summarize-based history compaction with
  run-at-turn-boundary scheduling for busy sessions).
- **Pod-identity workspace rename endpoint**
  (`POST /internal/v1/workspace-rename`): TokenReview-gated with
  namespace + workspaceID binding — a pod can only ever rename its own
  workspace; fail-closed wiring with enforced failure-path logging.
- **Contained opencode wire seam** (`pkg/agent/opencode/loopback.go`):
  all opencode HTTP wire knowledge now lives behind one seam; the
  agentd tools (and the pre-existing `session_list`/`session_read`)
  hold zero URLs/verbs (Rule 12). Full L0–L3 test plan shipped with it
  (`docs/testing/agentd-mcp-tools-test-plan.md`) plus a live-pod probe
  script (`scripts/mcp-tools-liveprobe.sh`).

### Fixes

- **Session rename never landed** (#1364): the adapter's rename used
  POST, which pinned opencode accepts with 200 and silently ignores —
  renames reached the platform index but never the agent. Now PATCH,
  live-verified, pinned at three test levels.
- **Integration-harness health probe unbounded**: stalled agent boots
  hung the probe forever; now 2s-bounded with loud failure.
- **Dev-preview ambient-env test flakes**: three tests broke when the
  runner carried `LLMSAFESPACE_API_PUBLIC_URL` (in-platform runs).
- **Pool F1 probe settle race** (#1356) and **fault budget sized to its
  converge window** (#1321).

### Epic 71 / epic-826 progress (already on main since 0.29.1)

- Input write path: input replies through Act, reject routing + deny
  feedback (#1302, #1360); unanswered-question inbox with
  whileAway re-presentation (#1313, #1355).
- Proxy adapter-only refactor, batches 2–final: session/input/
  permissions clusters, session-index/parents, transport deletion,
  required adapter + zero-site gate (#828).
- Fault-matrix legs 7/8 per-entry cardinality rows (#1358); epic71 soak
  dispatch row + leg-10 parse-site drift pins (#1312).

## [0.29.1] - 2026-09-12

### Fixes — post-0.29.0 correctness hotfixes

- **Delivered-signal exactly-once (#1339, #1348)**: two completers racing
  on the same message (multi-replica outbox) could each fire the
  delivered hook — duplicate "sent" browser events and duplicate usage
  metering for one message. The completion claim is now an atomic
  cross-list removal in one Lua step; only the winner fires, and every
  byte-identical copy of the entry is drained so no residual re-fires at
  boot. Pinned per-site by mutation-verified regression rows.
- **Frontend queue 503 handling (#1325, #1320)**: contended retry/dismiss
  (session busy delivering) no longer mints duplicate queue entries.
- **faultmatrix compile + dedup fixes (#1343, #1346)**: cross-stream
  StoreReader integration repairs after 2a landed.

### Epic 71 — harness completion

- **Fault-matrix assertion harness (#1337)**: the harness engine itself —
  violation counters, convergence samples, and legs 2/4/5 rows over the
  landed wave code.
- **Fault-matrix S5/L3 + leg-3 rows (#1341)**, **delivery-replay S2/S9,
  serve-storm cheapness, the soak driver with negative control
  (#1344)**: the assertion harness is complete; violation counters must
  read zero under injected faults at CI scale (the in-memory shape the
  at-scale soak reuses).
- **#828 batch 1 (#1347)**: adapter-only session cluster methods
  (epic-826 prerequisite work; no behavior change with the adapter
  configured — nil-adapter requests now return a typed 503 instead of
  the raw legacy-proxy fallback).

## [0.29.0] - 2026-09-11

### Epic 71 — input & delivery robustness, waves 0-2 (issues #1310/#1311/#1312/#1315/#1316)

- **Entry-level admission idempotency (#1323, #1315)**: the dedupe key
  travels through Deliver and is enforced at the harness write — the
  ~3-minute re-admission loop that duplicated a hung-turn message 16
  times is dead; retries and re-drives can no longer duplicate.
- **Ledger store-evidence convergence (#1317, #1311)**: the ledger joins
  the reseed — stranded admitted/ledgered rows resolve against store
  evidence (message present → promoted; turn ended → turn-ended), every
  state carries a deadline, and the boot sweep auto-heals wedged
  BUSY/queueDepth sessions on deploy.
- **Parked-error sweeper (#1318, #1322, #1316)**: outbox status:error
  entries re-verify against the ledger and recover automatically
  (admitted → completed; failed-with-budget → re-armed); entries never
  park error while the ledger holds them admitted. The #1308 manual
  Valkey recovery is automated. L9 ≤ 5min.
- **Resolve-by-absence + permission reply contract (#1324, #1310)**:
  AnswerInput treats a harness not-found as the resolution (S6) —
  stale prompts clear on click; AnswerInputAction gains the additive
  `reply` field (once/always/reject).
- **Pending-input leases (#1335, #1310)**: the authority's pending set
  and BUSY status re-derive from harness truth on snapshot serve and a
  15s reconcile cadence (30s convergence bound) — event loss is now
  bounded staleness, not permanent zombie prompts.
- **Loop-liveness gauges + canary probe service (#1319, #1328, #1312)**:
  every periodic loop exports last-run (dead loops detectable); the
  canary skeleton ships metrics-only with #1312 classification.
- **Fault-matrix knobs legs 7/8/10 (#1331, #1312)**: abitest gains
  duplicate/out-of-order Deliver, boundary-stall, and wire-drift
  corruption controls — the contract's failure modes are executable.

## [0.28.2] - 2026-09-10

### Fixed (outbox stranded as error pills — Connect unary ack misparse)
- The outbox deliverer's hand-rolled Connect client parsed unary
  responses as `{"message": {...}}` envelopes — a streaming-frame shape
  connect-go's unary codec never emits. Every real Deliver ack failed
  as "empty message envelope" while the agentd ledger held the
  successful admission: messages were delivered (transcript correct,
  no duplicates) but the outbox rows stranded as error pills in the
  frontend queue, and each retry skipped prior-attempt resolution and
  re-POSTed. Same bug in the typed-actions edge (proxy_actions
  abiAct). Unary wire shapes are now parsed (bare JSON body on 200;
  `{"code","message"}` on HTTP >= 400) and pinned against the real
  generated handler (abiconnect over abitest) so the stubs can never
  drift from the wire again.

## [0.28.1] - 2026-09-10

### Fixed (#1313 — outbox delivery poll window matched to V1 timing)
- The outbox's pollToCompletion window was 10 seconds (designed for
  V2 steer's fast admission). With V1 synchronous delivery, the LLM
  turn takes 30-120 seconds. The poll timed out, the outbox retried,
  each retry created a new admission, and messages duplicated every
  10 seconds. Window now 3.5 minutes (exceeds the admitter's 3-minute
  timeout).

## [0.28.0] - 2026-09-10

### Breaking: adapter split (#1314) + V1 delivery complete (#1313)

- **Separate V1 and V2 adapters**: the v2Store flag is gone. AdapterV1
  reads history from GET /session/:id/message (the store V1 delivery
  writes to). AdapterV2 reads from GET /api/session/:id/message.
  Each adapter is internally consistent — you cannot accidentally
  read V2 history from V1 delivery.
- **V1 delivery**: the admitter POSTs to /session/:id/message
  (synchronous, parts-based). MCP tools are included in the model's
  function definitions. The 3-minute timeout accommodates the
  synchronous LLM response.
- **MCP startup race fix** (#1312): createSessionOnWorkspace polls
  /mcp until all servers report connected before returning the
  session to the frontend (bounded 10s).
- **XDG config copy** (#1310): opencode writes config through the
  XDG path; the copy replaces the symlink (the read-only mount
  caused EACCES).

## [0.27.9] - 2026-09-10

### Fixed (#1313 completion — history reads from the V1 store)
- The adapter's history reads now use the V1 store
  (GET /session/:id/message) matching the V1 delivery path. The
  disappearing-history bug: WithV2Store(true) routed reads to the V2
  store which never sees V1-delivered messages — responses were
  visible during the turn (SSE) but vanished on reload. The 0851
  worklog documented this store split precisely; the adapter now
  reads from the same store it writes to.

## [0.27.8] - 2026-09-10

### Fixed (#1313 follow-up — V1 admission timeout caused duplicate messages)
- The V1 admission timeout was 10s (designed for V2 steer's fast
  admit-and-return). V1 is SYNCHRONOUS — the response IS the LLM turn
  (30-120s). The 10s window fired before the model finished, marked
  the admission failed, and the retry ladder re-sent the same message
  (the #1296 triplication class through a different mechanism).
  Timeout increased to 3 minutes; the admitter already runs in a
  goroutine so nothing blocks.

## [0.27.7] - 2026-09-10

### Fixed (#1313 - V2 steer delivery drops MCP tools; switch to V1)
- **The admitter uses the V1 message path** (POST /session/:sid/message,
  parts-based, synchronous) instead of V2 steer (POST /api/session/:sid/
  prompt). opencode 1.18.15's V2 session runner does NOT include MCP
  tools in the model's function definitions - every platform-delivered
  message silently lost workspace tools (session_list,
  dev_preview_url, etc.). Proven with controlled variables: same
  session, same wording - steer -> "no MCP tools", V1 -> all present.
- The ledger, admission retry, cross-attempt dedup, model pinning, and
  promotion correlation are unchanged - only the final POST to
  opencode changed.
- **The tests that would have caught it**: admitter wire-shape pins
  (V1 endpoint, parts body, V2-never-called), full-chain e2e with
  model pinning, and pool row AC-1e (MCP tools visible through the
  platform delivery path).
- Also in this release: the MCP startup race fix (#1312) -
  createSessionOnWorkspace waits for /mcp to report all-connected
  before returning the session to the frontend (bounded 10s).

## [0.27.6] - 2026-09-09

### Fixed (#1310 — opencode writes config; the 0.27.5 symlink pointed at a read-only mount)
- **XDG config COPY not symlink**: opencode WRITES to
  ~/.config/opencode/opencode.json (model switches, permission changes);
  the 0.27.5 symlink directed those writes into the read-only
  /agentd-config mount → PlatformError EACCES, wedging every turn that
  touched config (production: workspace d0116a27). The copy is
  uid-1000-owned, 0640, atomic (temp+rename); legacy symlinks are
  detected and replaced at boot.
- **Watcher re-copies before restart**: mid-life credential changes
  previously restarted opencode against the stale XDG copy; the copy is
  now refreshed before the restart fires.
- Same-class audit: auth store (already fixed, verified writable in
  production), opencode.jsonc/package.json/node_modules (PVC,
  uid-1000, no issue), opencode.db (PVC, no issue),
  workspace-config.json/secrets.json (agentd-internal, opencode never
  touches them). The managedCopyMarker concept was dropped — the
  platform config is authoritative at boot; user configs belong in the
  other XDG candidates opencode layers on top.

## [0.27.5] - 2026-09-09

### Fixed (the model registry never ingested provider config — #1300)
- **The XDG registry layer**: opencode's V2 model registry
  (model.available(), the list SessionRunnerModel.resolve searches)
  only ingests provider blocks from the XDG config layer; our
  OPENCODE_CONFIG file fed the config service (/config/providers —
  healthy-looking throughout) but never the catalog, so every
  platform-delivered provider was "Model unavailable" on every fresh
  pod. The supervisor now installs the XDG symlink before the first
  spawn (env-precedence resolution matching the child's
  OPENCODE_CONFIG; PVC holds only the link — US-35.7 intact) in BOTH
  supervisor topologies.
- **Bootstrap bounded retry**: first-boot fetch failures retry 3x
  (2s/4s) before the empty degrade — absorbs transient CNI warming;
  401 never retried; last-good batches skip the retry.
- **Post-spawn config watcher**: late-arriving credential batches
  restart opencode once per change (session-aware in single-container,
  grace in sidecar) to rebuild the frozen registry.
- **Quarantine + ownership**: malformed user configs are renamed
  aside at boot (a PVC-persisted artifact crashlooped opencode across
  pod recreations); foreign-owned auth stores normalize to the
  consuming uid (PUT /auth EPERM class).
- **Render/resolver residuals**: zen-kind credentials render no
  config block (auth-store delivery path); qualified defaults verify
  against allowlisted providers' model maps (stale re-pin guard).
- **Pool coverage (the gap that let this ship)**: AC-1b (registry
  admission via /api/model, not the lying view), AC-1c (mid-life bind
  heal), AC-1d (credential-backed TURN against a mock upstream), F6
  (faulted boot → heal → registry convergence); the mock rides the
  relay-router egress exemption (podSelector — ipBlock grants cannot
  carve Service VIPs, post-DNAT matching).
- helm: networkPolicy.allowRelayRouterEgress + extraEgressCIDRs
  (operator-granted internal egress knobs, both documented with the
  post-DNAT constraint).

## [0.27.4] - 2026-09-06

### Fixed (the fleet-wide "Model unavailable" — provider credentials never usable on fresh pods)
- **The auth store was unwritable by opencode** — the boot-time relay
  writer created auth.json 0640 uid-2000 (the #1119 read fix); opencode
  (uid 1000) must WRITE it (its auth subsystem persists at boot and on
  PUT /auth) → PermissionDenied → provider registry empty → every model
  unavailable on every pod whose store the sidecar created. The store
  lands 0660 umask-immune now.
- **Provider credentials never reached the store at boot** — the config
  file alone does not register providers with the session runner; the
  bootstrap materialize now merges staged providers into auth.json
  (payload parity with the live PUT /auth path incl. metadata.baseURL;
  symlink-aware atomic write; reserved-slug skip; non-fatal doctrine).
- Pinned at every level: mode (umask-immune), merge + preservation +
  parity, the wiring (real runMaterializeCommand), the first-boot
  dangling symlink (no plaintext on the PVC), stale-temp non-reuse,
  symlink-plant resistance, and the subprocess e2e (content + mode +
  the production symlink shape).

## [0.27.3] - 2026-09-06

### Fixed
- **Sessions stuck BUSY after the turn** — a 240s post-turn capture
  proves the pinned opencode NEVER emits session.idle on the live wire;
  the only terminal marker is a non-`tool-calls` finish on the last
  `step.ended` (live evidence includes `finish:"unknown"` from 741
  context-overflow rows, and abort shapes carrying no finish key).
  Terminal steps now map to SESSION_STATUS_IDLE (final cost preserved);
  the whitelist is inverted — only `tool-calls` is mid-turn.
- **Wrong model on admission** — the V2 prompt endpoint strips
  per-prompt model overrides (live proof: a steer body carrying
  glm-5.3 ran muse-spark). The admitter now sets the SESSION model
  first (providerID wire key per the ≥1.18.15 golden), fail-closed; the
  provider crosses the ledger as provider/id and PERSISTS in the WAL —
  crash/suspend replay re-runs the right model, not the default.
  SwitchModel's pre-existing wrong wire key fixed in passing.

## [0.27.2] - 2026-09-05

### Fixed (the live-render wire mismatch)
- **Live part events carried empty IDs** — the translator decoded
  `partID`/`messageID`, field names on NO frame the pinned opencode
  emits (the wire sends `textID`/`assistantMessageID`); every live part
  event arrived unkeyable and unattributed, and text deltas were dropped
  outright by the frontend. Reasoning and tool events had no handling at
  all. Translated against live production captures: text (textID),
  reasoning (reasoningID), tool lifecycle (callID; called/input memoize
  name+input, success/failure emit the COMPLETE part with decoded
  content[]/structured — memo misses drop rather than wipe; step
  boundaries purge the memo).
- **Ingest SIGSEGV on wire drift** — a frame claiming projectability
  whose properties fail to decode returned (nil, true, err) and crashed
  applyLocked(nil) on the production hot path; err now governs over ok.
- Counter races: parserFailures/droppedEvents synchronized; the panic
  counter is atomic (locking it deadlocked the reseed flush).
- Both production captures ship as replay/e2e fixtures (redacted,
  registered in REFRESH.md) with the invariants pinned at every level:
  unit replay, snapshot integration, delivered-surface e2e (happy +
  three unhappy paths), mutation-verified.

## [0.27.1] - 2026-09-05

### Fixed (the #1288 prompt-triplication incident)
- **Cross-attempt admission dedup** — the outbox retry ladder (10s
  doubling) re-POSTed an entry at attempt+1 and the ledger's dedup was
  attempt-scoped, so every rung manufactured a fresh opencode message
  (live incident: five identical turns from one user send). Dedup now
  keys on the outbox entry ID: a prior ADMITTED/PROMOTED/TURN_ENDED/
  STALLED attempt makes the retry carry that messageID without
  re-POSTing. A FAILED prior still re-POSTs (pinned).
- **Admission uses the TUI's delivery semantics** — `delivery:"steer"`
  (admit-and-run-now, synchronous messageID, events on the session
  stream) instead of `delivery:"queue"`, which the pinned opencode
  1.18.10 never drains (#755; the API's adapter path abandoned queue
  long ago). The restart-destroyed-message window is recovered via
  stall escalation (pinned: fsync'd STALLED state, wake-once,
  stalled-entries gauge).

## [0.27.0] - 2026-09-05

The V2-delivery validation release: the US-70 delivery pool ran fully green
for the first time (delivery suite + revisions + Epic 69 evidence + faults
F1–F5, under `OPENCODE_V2_DELIVERY=1` + `AGENTD_STATE_AUTHORITY=1`, gVisor,
40-workspace scale). Production flip follows this release.

### Fixed (security)
- **Bootstrap-token expiry enforced in the handler** — the cluster's
  TokenReview does NOT enforce TokenRequest `exp` (kind v1.35: a mint 40
  minutes past expiry authenticated). After successful TokenReview the
  handler reads the token's own `exp` claim and 401s past `exp` + 60 s
  clock-skew leeway; absent `exp` fails open (legacy tokens). (#1282)

### Fixed (secret delivery)
- **File-class live delivery** — file-class secrets (ssh-key,
  git-credential, secret-file) applied only at spawn; a bind on a RUNNING
  workspace staged forever (~/.ssh empty, filesRev hashed the empty set).
  New control-protocol `refresh_files` seam: the supervisor re-pulls and
  applies WITHOUT restarting the editor; the reload pipeline triggers it
  on file-class batches; a boot-race heal covers the supervisor's spawn
  pull beating the sidecar's first staging publish. Permissions contract
  verified: uid-1000-owned, 0600, config owner = consuming uid. (#1271)
- **Concurrent workspace reconciles** — the workspace controller ran at
  controller-runtime's default of 1: fleet resume was linear (~8 s per
  workspace; 40 workspaces ≈ 5+ minutes on an idle node). New
  `-max-concurrent-reconciles` flag (default 4, clamped 1..64), chart
  value `controller.maxConcurrentReconciles`. (#1257)

### Fixed (harness/CI — the pool's first green run)
- The delivery pool's real runner blocker: kind's default serviceSubnet
  collided with the host cluster's `kubernetes` service IP (10.96.0.1) —
  in-cluster clients got the HOME apiserver's CA ("x509: certificate
  signed by unknown authority") and kube-proxy nftables mode does not
  DNAT under dind nesting. Non-colliding subnet + iptables pin. (#1247)
- gVisor could never run on Talos workers (`user.max_user_namespaces=0`
  — every runsc sandbox needs a userns; clone past the cap is ENOSPC).
  Worker-scoped sysctl 63154. (talos-ops-prod#2389)
- AC-13 resume stopwatch: three separate set-e/pipefail bugs made the
  first-ever execution report zero samples; write-epoch comparison
  replaces full-rev comparison (revs are per-workspace-unique by
  design); activate bursts retry past the API's token-bucket 429s. (#1253–#1261)
- F3 semantics: a DEK restore is invisible to the revision system by
  design (not manifest data; W2 apply-guard blocks in-place re-materialize
  at the same seq) — suspend/resume is the deterministic recovery. (#1280)
- Fast-iteration cycle: dispatch `dwell_seconds=60` + `use_prebuilt_images`
  takes a debug loop from ~5 h to ~17 min. (#1253)

### Changed
- **The pool runs the V2 regime** — `OPENCODE_V2_DELIVERY=1` +
  `AGENTD_STATE_AUTHORITY=1` at install; the outbox/authority stack now
  wires in the pool (Park/Unpark/inflight live). (#1275)
- AC-13 scale target calibrated to the dind runner class: knee measured
  ~55 concurrent gVisor workspaces across two runs; `RESUME_SCALE=40`.
  The pass criterion is completeness + write-epoch identity, not the
  invented 45 s p95. (#1250–#1257)

### Known issues
- AC-4-lite (a bind racing a pod-delete mid-apply does not survive the
  recreate) — documented known-fail, US-70.3 durability question.

## [0.26.0] - 2026-08-31

### Changed (breaking — read before upgrading)

- **Platform overlay delivery is the only mode (design 0053, #1116)**:
  the runtime base is a pure dev-OS image — agentd (with redact as a
  subcommand, #1152), opencode, and the entrypoints are no longer baked.
  Both delivery pins are now **mandatory at Helm render, controller
  startup, and pod build** (`controller.agentdDelivery.image` +
  `controller.opencodeDelivery.image`, digest-pinned; the release job
  prints the ready-to-paste values block). A render without them fails
  closed — that is the design working, not a bug to work around.
- **The main container execs the pinned overlay agentd directly**
  (`/agentd/.../workspace-agentd --supervise`; sidecar mode:
  `supervise-opencode`), self-verifying its sha256 before any work
  (exit 81/82); the supervisor verify-before-spawns opencode from the
  `/opencode` volume (exit 83/84 → Workspace conditions + events).
- **Base image content-versioned off the release train**: CalVer
  `YYYY.MM.x`, first row `bookworm@2026.08.0`, published solely by the
  new `base-image.yml` workflow (checksum-verified direct binaries,
  cosign + SBOM). Existing clusters promote the default via admin
  upsert — the seed does not move operator defaults (#936).
- **opencode version pin moved to one place**: `runtimes/opencode/Dockerfile`
  (validated 1.18.15, do-not-bump window documented); the base no longer
  carries any opencode coordinate.

### Added

- **S5 overlay-validation kind suite** (`local/s5-overlay-validation.yml`,
  weekly Sun 06:00 + dispatch): missing-pin render legs, full
  launch→ready on the stripped base (PID1 = pinned agentd, opencode
  serving, redact wrapper on-pod), tamper-pin → verify-failure
  conditions, cold-node resume pull cost (measured 13–19s vs the
  pre-overlay ~22s), and the gVisor runsc leg — **design 0051's open
  item answered: image volumes work under gVisor** (pod Active, both
  volumes, opencode serving).
- **Epic 69 (design 0055) session-state machinery**: PVC-backed
  delivery ledger (#1168), outbox terminus switch with inline-first
  delivery and the M4 flag matrix wiring (#1172), typed actions op with
  capability negotiation and sole-writer serialization (#1190),
  API shadow consumer + divergence comparator (#1159), `/v1/events`
  stamped-snapshot surface (#1138). All inert until the V2/authority
  flags flip per the M4 ordering.
- **Epic 70 (design 0057) US-70.1**: spawn-time env pull at the
  supervisor with bounded wait, last-good delta cache, and
  `spawned_rev` terminal verification — closes the sidecar env-class
  secret loss (#1163/#1164); R2b file-class ownership flip (#1171).
- **US-70.0 delivery fault harness** (#1187): env-gated API fault
  injection, key-row corruption fixtures, SA-token time-travel, gVisor
  pool, chaos kills — default-off, zero behavior change.
- `pkg/session` flips to schema-generated types (ADR 0056 T3, #1189).

### Fixed

- Single-container pods materialize cross-uid readable credential stores
  (#1131, in 0.25.7 lineage) — carried forward with the spawn-time pull.
- The worklog renumber bot commented on issue numbers picked off merge
  titles and failed its job after the rename landed; now prefers the
  trailing `(#N)` convention, validates before commenting, and treats
  comment failure as non-fatal (#1191).

### Upgrade notes

1. Set BOTH delivery pins in the same values change as the upgrade
   (digests from this release's printed values block).
2. `agentdSidecar.enabled` remains **off** by default; the flip is a
   separate, preconditions-green action per `docs/runbooks/sidecar-flip.md`.
3. Workspace pods recreate on their next natural cycle; suspended
   workspaces upgrade free at resume.

## [0.25.7] - 2026-08-29

### Fixed

- **Single-container pods materialize cross-uid readable credential
  stores (#1119 follow-up, #1131)**: the uid-2000 init wrote rt/* files
  with owner-only modes — opencode (uid 1000) could never read its
  auth store, so every custom provider failed init and every
  their-model turn died at resolve (fleet-wide
  `ModelUnavailableError` on 2026-08-29 while the relay served the
  models and the generated config listed them; `PUT /auth` 500s with
  EACCES on the same file). The single-container bootstrap and
  materialize now arm `LLMSAFESPACES_CROSS_UID_FILES` exactly as the
  sidecar path always has (files 0640 via the shared gid 1000).
  Existing pods need recreation to land the fixed modes.

## [0.25.6] - 2026-08-29

### Fixed

- **Model fidelity under V2 delivery (#1119 follow-up, #1129)**: the
  V2 prompt endpoint strips per-prompt model overrides entirely
  (verified live: a prompt carrying a bogus model admitted cleanly and
  ran on the session default — the field is not in the endpoint's
  schema). Entries carrying a model selection now apply it to the
  SESSION via the /model route before admission — the same mechanism
  the SPA uses. `SetSessionModel` sits on `agent.Adapter` (wrappers
  inherit; the #1127 lesson). Regression-gated: model-set-before-admit
  ordering, model VALUE arrival, 5xx-without-admission, and the
  no-model no-op.

- **V2 turn lifecycle + session indexing — first R5 bridge slice
  (design 0054 Mechanism 3, #1129)**: V2 turns emit session.next.*
  only; the frontend's turn lifecycle (session.status busy/idle) and
  the sidebar index rode V1 events that never fire. Live symptoms:
  every turn timed out as "Response interrupted" (useChatStream waits
  for session.status=idle) and new sessions never reached the sidebar
  (agent listed 3, API served 2). busy now derives from
  session.next.prompted; idle from the terminal step (finish stop /
  end_turn; failed steps idle too; tool finishes ignored); sessions
  are indexed AT CREATION — the platform owns session CRUD.

## [0.25.5] - 2026-08-29

### Fixed

- **The delivery-verify oracle works through production adapter
  composition (#1119 follow-up, #1127)**: `systemnotices.Wrap` embeds
  the `agent.Adapter` interface, and the handlers' local
  `deliveryVerifier` type assertion failed silently against the wrapper
  — every verification returned inconclusive instantly (no network
  call, no log line). V1 masked it (blocking send completes without the
  oracle); under V2 every delivery parked as "delivery unverifiable:
  agent unreachable" against healthy agents — a total outage.
  `VerifyDelivery` is promoted to `agent.Adapter` (the wrapper was the
  "second consumer" the seam's own comment said would fund the
  promotion), the assertion-failure branch now logs at Error level with
  the adapter type, and a wiring-level regression test composes the
  production wrapper stack and asserts the seam — the 2026-08-29
  outage passed every unit test because test environments wire the raw
  adapter.

### Added

- **Outbox observability (design 0054 I6, #1127)**:
  `llmsafespaces_outbox_entries{status}` and
  `llmsafespaces_outbox_oldest_nonterminal_age_seconds` — the depth and
  stranding signals the 2026-08-28 incident grepped for and did not
  find. Refreshed on a bounded cadence from the delivery worker.

## [0.25.4] - 2026-08-29

### Fixed

- **V2 per-prompt model overrides honor the picked model (#1119
  follow-up, #1123)**: the wire-shape capability probe now targets the
  caller's real session (existence-first binaries answered "Invalid
  session ID" for synthetic IDs, leaving the shape indeterminate), and
  indeterminate probes default to the pinned runtime floor (1.18.15
  `{id, providerID}`) — the legacy `{modelID}` shape is used only on a
  positive legacy probe. The 2026-08-29 regression (all messages forced
  onto the workspace default model) is pinned as a contract test. The
  positive-only capability cache is adapter-scoped: one probe per
  workspace endpoint per process, and a transient probe failure can no
  longer freeze a floor-defaulted classification.

- **The delivery-verify oracle is wedge-immune and visible (#1119
  follow-up, #1123)**: verification runs on a dedicated no-keep-alives
  client with hard per-request bounds — one wedged agent connection
  costs a single bounded pass instead of the shared pool and the whole
  promotion-await budget (first-live-traffic incident: seven
  inconclusive passes against a healthy agent, zero log lines). Verify
  transport errors now WARN with workspace/session/entry context.

- **V2 delivery budget sized around the promotion-await window
  (#1123)**: `outbox.DeliveryTimeout` = window + 20 s margin, so the
  detached context cannot expire inside the await loop and masquerade as
  a transport ambiguity.

## [0.25.3] - 2026-08-29

### Fixed

- **V2 delivery can no longer silently drop messages — the outbox entry
  completes at PROMOTION, not admission (#1119, #1121, 2026-08-28
  incident)**: with `OPENCODE_V2_DELIVERY=1`, the deliverer previously
  fired `queue.update/sent` the moment the V2 prompt endpoint admitted
  the row. But the user text persists at promotion, and a defect-class
  death (model-resolve failure, park race — observed live when a LiteLLM
  config roll churned the model catalog) consumes or strands the
  admitted row with no signal: no assistant, no retry, no trace in the
  serving read mode. The deliverer now polls the promotion oracle
  (`VerifyDelivery` anchored at admission time) for up to 30s
  (production observations: persist lands <1s, including dying
  promotions); an unobserved window expires ambiguous into the existing
  #987 verifying machinery — late promotion completes,
  absent-after-window re-admits (bounded nudge). Regression-gated by
  the inverted pickup-completion test plus never-promotes and
  slow-promotion contract tests against a fake that models
  persist-at-promotion.

- **opencode wire-shape drift is detected, not assumed (#1119, #1120)**:
  the adapter now probes the live binary's capabilities (V2 prompt
  route presence; `Model.Ref` key shape — upstream changed
  `{modelID,providerID}` → `{id,providerID}` by 1.18.15, silently
  breaking per-prompt model overrides) and serializes accordingly, with
  goldens captured from live 1.18.15 traffic. New bump-gate
  `local/opencode-binary-contract.sh` (B1–B5) validates candidate
  binaries behaviorally before a runtime bump; validated end-to-end
  against pristine upstream 1.18.15.

## [0.25.2] - 2026-08-28

### Fixed

- **Bootstrap DEK failures are loud; legacy `user_keys` rows heal
  opportunistically (#1114, 0052 Phase 1 precursor, 2026-08-28
  incident)**: `InjectSecretsForPodBootstrap` audits every
  non-"owner-has-no-secrets" degrade as `pod_bootstrap_dek_failed`
  with the workspace and underlying error — the incident's silent
  sessionless degrade (six-hour forensic diagnosis) now leaves a
  breadcrumb at the failure site. `GetDEKServerSide` self-heals
  unwrappable rows: when the master provider cannot decrypt the stored
  wrap (June-era un-prefixed blob), the DEK is recovered from the
  session source (warm login cache / `jwt_sessions`), the row is
  re-wrapped at the active version with verify-after-write (the new
  wrap must round-trip before the row is replaced), and the secrets
  deliver. Incident-class rows converge on their next resume while a
  30-day login cache still exists; the login-independent reconciler
  follows in design 0052 Phase 1. Regression-gated: the heal is
  asserted one-shot (second boot unwraps directly) and the no-session
  degrade is asserted non-silent.

## [0.25.1] - 2026-08-27

### Fixed

- **User-DEK secrets deliver at pod bootstrap with no active session —
  pod exists ⟹ secrets (#1084 follow-up to #1087, #1104)**:
  `InjectSecretsForPodBootstrap` no longer gates user-owned bindings on
  `jwt_sessions` state. The password-tier removal made every user DEK
  server-recoverable at rest (`user_keys` wrapped under the master
  RootKeyProvider), so the session gate was an ACL defending a
  constraint that no longer existed. New `KeyService.GetDEKServerSide`
  unwraps the `user_keys` record directly and publishes a synthetic
  single-use Redis handle (fresh UUID jti, 5-minute TTL, deliberately
  no `jwt_sessions` row so it can never be rehydrated); bootstrap
  delegates to `InjectSecrets` under that handle. Root cause closed:
  on suspend/resume with no active `jwt_sessions` row, pod-bootstrap
  degraded to server-KEK-only (user env-secrets audited-and-skipped
  while org credentials still delivered), materialize wrote the reload
  cache with the degraded batch (design 0045 Change 3), `hasUserCreds`
  reported `UserCredsPresent=true`, and the `secretautopush` recovery
  was permanently skipped (`skipped_ucp_true`) — total loss of user
  credentials on every resume that outlived the session TTL.
  Degrade semantics preserved for infra failures only (provider
  unwired, store/cache unreachable, owner has no `user_keys` record);
  `InjectSessionlessSecrets` (API-key SDK surface) is untouched.
  Secrets remain user-DEK encrypted at rest — delivery-only change on
  the pod-bootstrap path (TokenReview trust model unchanged).
  Regression-gated at every level: unit session-independence rows (no
  store / empty table / rotated-out signing keys), e2e
  no-active-session and password-reset boots asserting user providers
  materialize, and jwt wiring retained as an interference guard.

## [0.25.0] - 2026-08-27

### Added

- **Image factory: automatic release-train tracking (#1094)**: the
  catalog default base now follows the deployed platform release
  without operator action. When the API's build version outstrips the
  default base row, a boot + hourly reconciler digest-resolves
  `base:<version>` from the registry — doubling as the existence gate,
  so unpublished tags never enter the catalog — then upserts the row
  and moves the default in one transaction (#950 semantics). Existing
  builds/configs are immutable; pinned configs keep their pin and
  migrate via the base-update pill as before. Root cause: the
  2026-08-27 investigation found the default at bookworm 0.21.2, five
  releases stale, because nothing reconciled the catalog — the same
  class as the 2026-08-25 incident (worklog 0821).
- **Image factory: hash display + hash-based re-selection (#1094)**:
  every image config now shows its schematic hash, and
  `GET /image-factory/resolve/:hash` recovers the selection a hash
  names plus every base version built under it (newest first; failed
  builds excluded). Any authenticated user may resolve any hash — a
  hash is a content address over public catalog extension IDs, and
  builds already coalesce across scopes. The create form's "Build from
  hash" input prefills the selection (retired extensions dropped with
  a notice — parity with the #928 refresh prefill) and pre-targets the
  newest built version.
- **OpenAPI (#1090)**: org-core CRUD documented; the last org
  spec-only allowlist block dropped — the SDK contract now covers the
  full org surface.

### Fixed

- **Git auth survives suspend/resume; decoupled from `gh`/`GH_TOKEN`
  (#1087, #1096)**: the runtime image now points git's
  `credential.helper` at the materialized
  `/home/sandbox/.git-credentials` via two layers — `/etc/gitconfig`
  and `GIT_CONFIG_*` image ENV (the env layer survives a PVC-persisted
  `gh auth setup-git` helper reset; validated against git 2.39).
  Cold-boot materialization from a bound `git-credential` secret is
  regression-gated by `cmd/workspace-agentd/git_creds_boot_test.go`
  (suspend/resume cycle) and the image-build smoke test.
- **Bare `workspace-agentd` invocation no longer nil-panics**: the
  admin-token assignment on the (nil, by design) server-only process
  was the one unguarded deref (`main.go`); now guarded. Also repaired
  the stale `local/test-entrypoint.sh` harness (sed-patched
  bash-materializer era) to drive the real subcommands — 7/7 green.

### Changed

- **UI version semantics (#1094)**: image-factory versions are
  platform releases, not Debian suite versions — cards, the base
  picker, and update pills now read `bookworm — platform 0.25.0`
  instead of the ambiguous `bookworm 0.25.0`.
- **CI (#1095)**: Epic 68 attachment rows E2/E10/E11 execute in a
  weekly single-container kind workflow.

## [0.24.0] - 2026-08-27

### Added

- **Epic 67 chat file attachments — full pipeline**: US-67.2 upload route
  with streaming multipart + gates (#1083), US-67.4
  `workspace_file_upload` MCP tool + `session_message` files param
  (#1084), US-67.5 composer drawer, upload chips, manifest strip
  (#1085).
- **SDKs (#1072)**: MCP-server CRUD in Go/TS/Python/Java; VS Code
  extension removed.

### Fixed

- **mise toolchains resolve on PATH in non-interactive shells (#1086)**:
  three stacked causes — build-time reshim ran before the ENV block and
  wrote to /root (dead weight); MISE_DATA_DIR shims under /workspace are
  PVC-shadowed at runtime; sidecar mode (production) bypasses the baked
  entrypoint, so no boot step ever rebuilt shims. Fixed at every layer:
  build reshim into the system dir (baked, never shadowed),
  `$MISE_DATA_DIR/shims` first on PATH, entrypoint reshim (legacy
  mode), `ensureMiseShims` in the supervisor (sidecar mode, before
  first child spawn). Regression-tested per layer (verified fail/pass
  against pre-fix code) + K14 kind check: real pod, fresh PVC,
  `sh -c 'command -v go python3 node'`. Smoke test now asserts PATH
  resolution, not just `mise which` discoverability — the gap that let
  this ship green.
- **Creating-phase wedge (#1081, #935)**: init-crashloop recovery +
  restart rebuild.
- **MCP live part.delta capture (#1053, #1082)**: content from
  session.event envelopes.

### Changed

- **Docs (#1089)**: README-LLM/OpenAPI reference synced to
  post-epic-1032 reality.

## [0.23.0] - 2026-08-27

### Added

- **Epic 68 — port-in-subdomain preview origins (#1069, design
  epic-68-port-in-subdomain-preview-origins)**: dev-preview hosts move to
  `https://<port>-<uuid>-preview.<baseDomain>/<app-path>`, fixing the
  root-absolute-URL breakage class (apps emitting `303 Location: /login`
  lost the port prefix and died with an indistinguishable 502 — the
  tinyrsvp incident). The port now lives in the host, so root-absolute
  URLs, SPA routers, and runtime `fetch('/api/...')` resolve correctly
  with zero app changes (same shape as GitHub Codespaces/Gitpod). Host
  disambiguation via two fixed-length regexes proven mathematically
  disjoint (port quantifier {1,5} < UUID first-segment length 8 — F1
  digit-leading UUIDs cannot be misparsed), backed by a 10k-iteration
  property test and an exhaustive boundary sweep. Legacy
  `<uuid>-preview.<baseDomain>/<port>/...` URLs keep working; bootstrap
  redirects to the new shape. Token binding rejects host-port ≠
  token-port; T3 indistinguishable-from-dead verified byte-for-byte
  (blocked vs dead port); landing page serves deep links on both host
  shapes. Also fixes `LLMSAFESPACE_API_URL` missing from the main
  container (relative bootstrap links).
- **Default platform prompt for fresh installs (#1073)**: the
  platform-tier system prompt is no longer empty until an admin
  configures it — `types.DefaultPlatformPrompt` ships in code
  (posture of `DefaultJWTIssuer`), used only when the
  `sys_prompt_platform` row is absent; a saved row, including an
  explicitly cleared one, always wins. Content merges the operator's
  production prompt (tier framing, egress model, credential handling,
  behavioral invariants, tone) with mise environment guidance — the
  load-bearing rule that `command not found` almost never means the
  toolchain is absent (check `mise which`/`mise ls`/installs dirs
  first). Fixes a factual error along the way: `/tmp` and
  `/home/sandbox` DO persist (PVC subPaths), contrary to the Dockerfile
  comment. `GET /admin/prompt` surfaces the effective default so admins
  can edit from it.
- **MCP tool guidance contract (#1076, #1079)**: agentd's
  `tools/list` descriptions — the only documentation the model ever
  sees — now carry when-to-use/when-NOT-to-use guidance per tool.
  `dev_preview_url`: offer the preview link when a server is running, a
  UI is finished, or the user is doing frontend/UI work (offer to spin
  up the dev server and share the link unprompted); never mint links at
  dead ports or re-share a deterministic URL. `session_list`/
  `session_read`: concrete underuse triggers (unfamiliar workspace,
  user references earlier work, about-to-rebuild checks,
  suspend/resume continuity) and negative scope.
  `TestMCPHandler_ToolDescriptionGuidance` pins the guidance as
  contract.
- **US-68.1 (#1074)**: agentd file-ingest endpoint `PUT /v1/files`.
- **US-68.3 (#1075)**: attachment manifest v1 contract + `files[]`
  send-path integration.
- **SDKs (#1068)**: cursor-paginated session history in Go/TS/Python/Java.
- **OpenAPI (#1064)**: org/admin/image-factory surface documented; every
  handler wired into the contract fixture.

### Fixed

- **Chat stream interruption false alarms (#1051)**: session status is
  rechecked before declaring an interrupted stream.
- **Outbox freeze (#1078, #1019 C+D)**: deploy-drain grace +
  frozen-queue surfacing.
- **Chat disk pressure (#1071)**: nudges moved to the Adapter seam +
  typed disk-full 507.
- **Billing migrations (#1070)**: renumbered past
  000026_session_alerts; chart synced; quota integration tests added.

### Changed

- **SDK contract gates (#1067)**: Hurl contract tests now blocking;
  expectedPaths dropped; PACKAGES claims corrected.

## [0.22.0] - 2026-08-27

### Added

- **D6 — unattended escalation for hung sessions (#998, design 0050
  §D6)**: sessions that are busy beyond 15 minutes with no progress
  (hung-and-alive — suppressed-forever by design D1) are now surfaced
  instead of sitting silent. agentd statusz reports
  `oldest_busy_seconds` + per-session `busy_ages`; the API escalation
  sweep (60s reconciler tick, 30min per-workspace cooldown,
  panic-isolated, notify-only — nothing is ever restarted or killed)
  publishes `workspace.alert`/`session_hung` SSE events, persists each
  escalation to the new `session_alerts` table (migration 000026,
  24h retention), and exposes `GET /workspaces/{id}/alerts`. The
  frontend shows an amber banner (auto-clears on idle) and a sidebar
  badge (replaces the busy dot), recovers hung state from persisted
  alerts on (re)connect, and the workflows page flags runs whose
  workspace has a persisted hung alert.

### Fixed

- **Billing metering integrity (#1065)**: lossless metering, held
  export cursor, persistent token dedup.
- **MCP wire drift (#1052)**: four P0 client↔router wire bugs repaired
  plus an integration gate.

### Changed

- **OpenAPI (#1055)**: documented Epic 64 workflows/triggers, passkeys,
  and history pagination (`#1039 #1040 #1041`).

## [0.21.4] - 2026-08-26

### Fixed

- **image-factory catalog reads 500 on a NULL digest row (#1030,
  live incident 19:45 UTC)**: a direct-SQL catalog row with digest
  NULL made every /image-factory/catalog (and base-update enrichment)
  fail — ListBases scanned digest into a plain string. The table has
  no NOT NULL constraints; reader availability must not depend on
  writer discipline. Scan-side NULL tolerance (sql.NullString, NULL
  reads as the zero value) in ListBases/GetBase, pinned by sqlmock
  regression tests using the incident's exact row shape.

## [0.21.3] - 2026-08-26

### Fixed

- **init-fs left rt/ itself outside the 0770 managed set (#1028, kind
  run 3)**: the sidecar's bootstrap writes rt/secrets.json directly in
  rt/, and a 0750 parent (MkdirAll default under umask, +setgid from
  the pod fsGroup) made the empty-batch write fail SILENTLY — the
  restart guard never held (K11) and rt/ stat'ed 2750 (K3), while the
  graceful degrade chain kept the pod booting (why K13 — the
  degraded-base incident regression — still passed). rt/ now joins the
  exact-0770 set; writeEmptySecrets reports failures (never-block-boot
  preserved; pinned by the loudness regression test); the K10 script
  check switches from pod-name diff (names are deterministic) to
  creationTimestamp.

## [0.21.2] - 2026-08-26

### Fixed

- **init-fs created rt dirs 0700 instead of the US-4b 0770 cross-uid
  contract (#1025, found by kind run 2)**: the uid-2000 sidecar's boot
  phase failed materialize with EACCES — the shared-gid-1000 bridge
  needs the group-write bit. Exact-mode semantics (chmod after
  MkdirAll): a bare MkdirAll(0770) under umask 022 yields 0750, which
  also EACCES. Pinned two ways: the always-on group-write-bit contract
  test (red against 0700 AND the 0750 umask variant) and a root-gated
  real cross-uid reproduction (init-fs as uid 1000/gid 1000, the
  materialize write probed as uid 2000/gid 1000 via test re-exec).

## [0.21.1] - 2026-08-26

### Fixed

- **Platform init containers did not mount the agentd image volume
  (#1023, found by the first K1–K13 kind run)**: platform-init,
  platform-bootstrap, and platform-materialize exec the overlay binary
  path but the `agentd` image volume was never mounted on them
  (wireAgentdOverlay wires main+sidecar only) — every NEW workspace pod
  on an overlay-mode cluster crash-looped at Init with exit 128
  (`stat /agentd/usr/local/bin/workspace-agentd: no such file or
  directory`). No L0–L2 layer validates mount-vs-command consistency;
  only a real kubelet could see it. Pinned by
  TestPlatformInit_AgentdVolumeMountedEverywhere (both modes, init +
  main containers).

## [0.21.0] - 2026-08-26

### Added

- **Sidecar migration steps 1–2: platform boot leaves the runtime image
  (#1021, design 0051 D7)**: closes the 2026-08-25 incident class
  structurally. `workspace-agentd init-fs` (uid 1000, digest-pinned
  artifact) absorbs the bash init containers — PVC subPath roots, the
  US-35.7 symlink farm hardened against pre-planted symlinks (lstat
  semantics: the link inode is replaced, never followed), G21 password
  0600, admin-token 0400, free-models copy. In sidecar mode
  bootstrap+materialize run inside the sidecar's boot phase (the #857
  stamp-before-read guarantee rides the startup probe) with a restart
  guard (no API refetch on sidecar restart; materialize is idempotent)
  and fail-fast propagation. In legacy overlay mode they run as
  `platform-bootstrap`/`platform-materialize` init containers. No shell
  executes from the runtime image in overlay mode.
- **Supervisor Command bypass + self-verify (#1021)**: sidecar-mode main
  containers run the overlay supervisor directly (baked entrypoint
  bypassed); the #863 verify moved into the supervisor — self-hash of
  /proc/self/exe against the pod-spec pins, exit 81 +
  `expected=/got=` message contract preserved for
  `detectAgentdVerificationFailure`. Entrypoint env relocated to the
  pod spec (OPENCODE_CONFIG, XDG_DATA_HOME, event system,
  OPENCODE_SERVER_PASSWORD via secretKeyRef — fail-closed).
- **BootReady condition + platform-boot-failure visibility (#1021)**: a
  crash-looping platform container surfaces as `BootReady=False`
  (`ReasonPlatformBootFailed`) with a one-shot event and the
  `llmsafespaces_workspace_platform_boot_failures_total` metric — the
  eternal-reasonless-Creating incident presentation now self-reports.
- **Image factory base compatibility floor (#1021)**:
  `imagefactory.MinBaseVersion = 0.15.7` (the #871 release) enforced at
  render time — the factory refuses to stage onto bases whose baked
  agentd predates the secrets contract. Ships in the API release train;
  bumps are reviewed release actions.
- **L3 kind suite K1–K13 (#1021)**: the step-1/2 world is pinned at L3 —
  platform-init ordering, subcommand form + symlink farm, resumed
  legacy PVC (force-upgrade path), sidecar restart guard, supervisor
  Command bypass, and K13: a DEGRADED runtime base (baked agentd +
  entrypoints deleted) boots Ready — the incident-class regression.
  e2e-nightly now runs sidecar-mode full stack. Flip runbook at
  docs/runbooks/sidecar-flip.md (the `agentdSidecar.enabled` default
  stays false until K1–K13 passes once on released artifacts).
- **agentd US-4a spawn_env consumer end-to-end (#1015, design 0051)**:
  parent+delta env merge for the supervised opencode child.
- **agentd/controller US-4b mount relocations by consumer (#1020,
  design 0051)**: agentd-config (RO in the workspace container) and
  agentd-secrets (sidecar-only) emptyDir volumes; rt/* re-materialized
  0640/0770 (cross-uid via shared gid 1000); admin-prompt and the
  reload cache leave uid-1000 space entirely.

### Fixed

- **`materialize` subcommand ignored `LLMSAFESPACES_CROSS_UID_FILES`
  (#1021)**: only the reload handler passed `CrossUID` to the
  Materializer, so sidecar-mode boot-phase materialization wrote 0600
  uid-2000 files that the uid-1000 supervisor/entrypoint silently
  failed to read (EACCES degraded `buildEnvFrom` — env-secrets would
  vanish with no signal). Found by writing the integration test before
  the fix.

## [0.20.1] - 2026-08-21

### Fixed

- **Outbox: Run joins its workers — the release-pipeline hang root cause
  (#1016)**: Run returned on ctx.Done without joining the deliverOne
  goroutines it spawned. The abandoned-goroutine gap caused the 10-minute
  race-detector package hangs that killed the v0.19.1 and v0.20.0 release
  runs, the #1005 watchdog stalls, and a goroutine-stack data race against
  subsequent tests. Post-delivery Redis bookkeeping (staging cleanup,
  state restore, lock release) now runs on a detached, bounded context
  minted AFTER the deliverer returns, with a fixed 5s bookkeepingTimeout
  (never coupled to DeliveryTimeout). Verified 25× -race with zero
  failures and zero races (baseline flaked 2–4/25).

## [0.20.0] - 2026-08-21

### Added

- **agentd US-3 credential split (#1011, design 0051)**: `agentdPassword`
  secret key + per-endpoint credential table (§D1) — user-mux and
  admin-mux no longer share a credential.
- **Release-pipeline integrity (#1008)**: agentd is built, signed,
  Trivy-scanned, SBOM'd, and release-noted inside the release workflow —
  release success now means ALL artifacts published (the v0.19.1 gap).
  Enforced by a new repolint invariant (every `*_IMAGE` in the sign/
  scan/SBOM loops and release table; every merge job gates the release).

### Fixed

- **Dev-preview chat button did not render in production (#1013)**:
  workspace pods without `LLMSAFESPACE_API_URL` emitted RELATIVE
  bootstrap links, which the button parser (absolute-only) rejected.
  agentd now derives `https://api.<baseDomain>` in origin mode; the
  frontend resolves relative links against the app's API base (never
  the frontend origin). E2E covers split- and same-origin deployments
  via mocked `/env.json` — the blind spot that shipped this bug.
- **agentd path-mode tests were environment-dependent**: they inherited
  the pod's real `PREVIEW_ORIGIN_BASE_DOMAIN` and flipped to origin
  mode inside refreshed pods; all affected tests pin their env now.
- **US-2 L3 kind CI (#1007, #1009)**: crictl sandbox resolution,
  1s-granular timestamp ties.

## [0.19.2] - 2026-08-21

### Fixed

- **Outbox test teardown hang (#1005)**: TestRun_ConcurrentSessionsNoHeadOfLine
  hung the race-detector package (10m timeout) on every full-suite CI run,
  blocking the v0.19.1 tag build entirely. The test's slow-fn waited on the
  deliverer context — which deliverDetached deliberately detaches from
  cancellation (D3 disconnect-immunity) — so test teardown could never wake
  it; the unbounded cleanup join then stalled indefinitely under scheduler
  contention. The fn now selects on a test-owned channel, and the teardown
  join runs under a 5s watchdog that fails fast with a diagnostic instead
  of killing the package.

## [0.19.1] - 2026-08-21

### Fixed

- **Landing page CSP blocked its own bootstrap form (#1000)**: the
  per-workspace preview landing page carried `form-action 'self'`, but
  its port form submits cross-origin to the dev-preview-bootstrap
  endpoint on the API origin — browsers blocked the landing's only CTA
  (observed in production minutes after the 0.19.0 rollout). The
  landing now carries a landing-specific policy with
  `form-action 'self' <api-origin>`; proxied app pages keep the strict
  `form-action 'self'` (token-boundary test-pinned — the extension
  cannot leak to app responses).

## [0.19.0] - 2026-08-21

### Added

- **Epic-66 Phase 2 — relaxed CSP on per-workspace preview origins
  (#992, redesign §5.4)**: preview-origin responses now carry the
  dev-friendly policy (script/style `unsafe-inline`, `unsafe-eval`,
  `img-src data: blob:`) while `connect-src` stays strictly `'self'`
  (no bare `ws:`/`wss:` — test-enforced). Unblocks Next.js App Router
  hydration, Vue full-build, and inline scripts/styles. Safe because
  preview origins hold no platform credentials (T1 closed by Phase 1's
  architecture) and no network exfil channel opens. The API origin's
  strict policy is untouched (path-based route pinned by test).
  `frame-ancestors` configurable via `previewOrigin.frameAncestors` /
  `LLMSAFESPACES_PREVIEW_ORIGIN_FRAMEANCESTORS` (empty = none) —
  enables dashboard embedding per deployment.
- **Epic-66 UX round 2 (#986)**: `dev_preview_url` renders an
  always-visible **Open dev preview :&lt;port&gt;** button in chat history
  (collision-proof `LSP_DEV_PREVIEW_V1` sentinel; legacy output renders
  unchanged); port optional everywhere (default 5173); landing page port
  always editable + "How dev preview works" explainer;
  `X-Forwarded-Host`/`X-Forwarded-Proto` forwarded to dev servers so
  absolute-URL generators emit the real origin.

### Fixed

- **D3 follow-ups (#907, #964)**: durable-prompt server-side retry
  wiring + pre-redelivery dedupe.
- **US-2 CI (#989, #990)**: kind integration hardening — binary sha
  pins, failure-preserving teardown, digest-splice fix, controller-lean
  install.
- **Outbox re-delivery on turn-timeout (#987)**: a prompt whose agent turn
  outlived the outbox `DeliveryTimeout` (10m) was classified "not
  delivered" and retried as a fresh POST — re-running the user's turn
  (observed 3×) and then parking the entry as a terminal error that never
  left the queue UI. Unknown-outcome sends (timeout mid-turn, transport
  cut) now enter a `verifying` state and are resolved against the agent
  transcript (opencode persists the user message before the turn runs):
  delivered → complete; proven absent → retry; unverifiable → bounded
  recheck. Ambiguous attempts no longer count toward the retry bound;
  API-crash recovery requeues staged entries as verifying (never
  blind-re-sent). Every confirmed delivery now emits the
  `queue.update/sent` SSE (the frontend pill clears deterministically),
  and queue pills surface `verifying`/`delivering` states. Also fixed a
  stress-found production race: concurrent accepts could overshoot the
  per-session queue cap across API replicas (atomic check-and-push).

## [0.18.0] - 2026-08-20

### Added

- **Dev-preview landing page (#983, epic-66 Phase 1 UX)**: unauthenticated
  browser navigations to a preview origin now get a human front door — a
  one-click bootstrap link for deep links whose preview session lapsed,
  and a no-JS port form on the bare host root — instead of a bare 401/502.
  fetch/XHR/curl keep the 401 (Sec-Fetch-Mode cannot be forged by script);
  token redemption always wins over the landing. The landing is static
  HTML+CSS with no scripts, no credentials, and a test asserting no
  password input can ever appear: the preview origin serves
  prompt-injectable content, so it must never train users to enter
  credentials there. Identity stays exclusively on the API origin.
- **agentd sidecar split (#980, design 0051 US-2)**: `--sidecar` mode,
  chart-gated native sidecar, socket grace/metrics.
- **OpenAPI spec + SDKs on the session contract (#969, #975)**.

### Fixed

- **US-2 pod-spec sidecar invariants restored (#982)**: tests lost in the
  #980 squash, re-established.

## [0.17.0] - 2026-08-20

### Added

- **Per-workspace dev-preview origins (#974, #976, #977; epic-66 Phase 1)**:
  dev preview moves off the API origin onto per-workspace hosts
  (`<uuid>-preview.<baseDomain>`), closing the redesign threat-model's T1
  (prompt-injected preview JS making credentialed same-origin API calls)
  by architecture. Owner-authenticated bootstrap on the API origin
  (existing auth + ownership chain) 302s to the preview host with a
  one-time HMAC token (jti consumed via cache SetNX), redeemed for a
  `__Host-pv` preview-session cookie — the platform session cookie never
  reaches preview hosts, and preview hosts never serve `/api/*` (T5).
  Blocklisted/privileged/invalid ports are indistinguishable from dead
  ports (T3); the `dev_preview_url` tool refuses them before minting any
  URL and emits the bootstrap URL when the deployment sets
  `PREVIEW_ORIGIN_BASE_DOMAIN` (controller stamps it into workspace pods
  from the same `previewOrigin` chart values the API consumes). Off by
  default with a fail-closed boot guard (enabled without
  baseDomain+tokenSecret refuses to start). 20 new tests across handler,
  config, router, agentd-tool, and pod-builder layers.

## [0.16.1] - 2026-08-20

### Fixed

- **Session load took 10–15s on large transcripts (#971, #973)**: the
  first history page now uses opencode's native `?limit=N` (measured
  live: 26ms vs 1.8s for the full-transcript fetch+decode the handler
  previously performed per page — ~95% of the hot path was decoding
  messages it then discarded). Back-pagination keeps the full-fetch
  path (opencode 1.18.10's cursor params are unusable — verified live:
  `before=` 400s every shape, `cursor=` is ignored). The
  `X-Next-Cursor` contract is unchanged.
- **D3 follow-ups (#960→#964)**: queue retry wired server-side
  (POST /queue/:id/retry re-arms the same entry) and a pre-redelivery
  transcript check that collapses the dominant duplicate-turn source.

## [0.16.0] - 2026-08-20

### Added

- **D3 durable prompts (#907, #943)**: Valkey-backed outbox with
  accept-then-202 semantics and detached delivery — prompt submissions
  survive API restarts and deliver when the consumer is ready (api +
  frontend).
- **repolint ForbiddenPathsCheck (#854, #959)**: live guard against
  resurrection of deleted filesystem trees (the c9c68684-class stale
  merge), wired into pre-commit + CI.

### Fixed

- **Dev preview served stale HTML through the CDN/browser chain (#957,
  epic-66 P0-1)**: the API edge now forces `Cache-Control: no-store` on
  `text/html` responses — the chain had been observed serving stale
  previews across dev-server changes, sending developers debugging code
  that never reached the browser. Non-HTML responses keep app-set caching
  so hashed bundles still cache.
- **Dev preview stripped WebSocket upgrades — HMR broken end-to-end
  (#958, epic-66 P0-2)**: the G34 header wipe in the dev-preview proxy
  discarded `Connection`/`Upgrade` (set by ReverseProxy before Rewrite
  runs) and the allowlist omitted the `Sec-WebSocket-*` handshake family,
  degrading WS handshakes to plain GETs at dev servers. Upgrade headers
  are now re-established after the wipe; 101 responses skip the
  response-size body wrapper (upgrade streams are bidirectional and
  unbounded). Full WS echo round-trips pinned by tests on both the API
  edge and the agentd hop.
- **agentd fail-closed boot (#934, D5.2/D5.3)**: an admin token is now
  required at boot (no silent tokenless mode) and an empty workspace
  password is rejected; the boot-resolved token threads through to the
  muxes.
- **Distinct admin-mux token (#933)**: agentd's admin mux authenticates
  with its own file-only-delivered token (env scrubbed of the old
  secret), with a mixed-fleet bearer fallback for upgrade ordering.

### Changed

- **Legacy per-language runtime images deleted (#854, #959)**:
  `runtimes/{go,nodejs,python}` were dead (built by no pipeline since
  Epic 7; accidentally resurrected by a stale-branch merge). Tenant
  toolchains are managed by mise (the tenant runtime manager) in the
  base image. Docs now describe the one-image reality.

## [0.15.12] - 2026-08-19

### Fixed

- **Dev preview could not be enabled on any stock deployment (#946, #948)**:
  the three Epic 66 instance settings
  (`devPreview.enabled` / `maxResponseBytes` / `maxConnsPerWorkspace`) were
  registered in `KnownKeys` only — unreachable through every consumer: no
  admin-UI section (the settings page is schema-driven), a boot-time
  `GetBool` index-miss whose error was swallowed (hard-disable regardless
  of DB state), and admin PUT rejected as unknown key. The keys are now
  registered in `InstanceSettings()` (SchemaVersion 11→12, canary twins in
  lockstep), the app.go read is extracted into
  `devPreviewConfigFromSettings` with warn + typed-default fallback, and
  the wiring is pinned by schema/service/app-wiring/HTTP-level tests
  (red→green verified).
- **lib/pq dropped (#945)**: GO-2026-6166..6173 have no fixed upstream
  release; the API no longer depends on lib/pq (pgarray migration).
- **Relay `/provider` hang (#927, #911)**: the response-header phase is
  now bounded on both relay-router and relay-proxy — an unresponsive
  upstream provider no longer hangs the endpoint indefinitely.
- **agentd live-validation findings (#926)**: overlay verification is
  pod-gated and startup logs are visible.
- **image-factory 409 name collisions + one-call default move (#950,
  #936)**: creating a config with a colliding name returns a typed 409
  instead of an unhandled error, default moves in one call, and seeding
  preserves the runtime default. Migration 000025 (single default).
- **CI flake (#920)**: agentd watchdog/healthz tests no longer time out
  under `-race -coverpkg`.

### Added

- **Epic 65 wire seam + ContextUsage contract (#938)**: adapter-mediated
  usage persistence — the platform's context/usage reading now flows
  through the `pkg/agent` adapter seam instead of opencode-shaped parsing
  in platform code.
- **Usage + metering decode migrated onto the wire seam (#949, #939)**:
  the SSE tracker's metering decode consumes the adapter contract;
  `MeteringFromEvent` log-before-err obligation documented on the
  interface.
- **Image-factory base-update (#928 v1+v2: #930, #931; ruling #929)**:
  read-side staleness signal (base-update pill in the launch picker) and
  the refresh flow; the base image is the version axis.
- **G7 stress harness (#924, #907)**: watchdog/restart/turn assertions
  under CPU storm.

## [0.15.11] - 2026-08-17

### Fixed

- **All-sessions 502 on chat (hotfix, #917)**: the per-prompt model
  selector was sent to opencode's POST /session/:id/message as the
  "providerID/modelID" STRING, but opencode 1.18.10's schema requires the
  OBJECT `{"modelID","providerID"}` — every prompt 400'd and surfaced as
  a 502 (reported as a CORS failure in the browser, since the error page
  carries no CORS headers). Regression from #909, where mocked tests
  asserted the string form with no real-schema validation. The adapter
  (V1 Send and V2 prompt) now sends the object; the test fake validates
  the body against opencode's schema so a string-form revert fails the
  suite structurally, and a full-pipeline e2e pins the object through
  handler → adapter → backend.

## [0.15.10] - 2026-08-17

### Fixed

- **MCP surface** (#880/#905): `credential_list` decoded the API's
  `{"secrets":[...]}` wrapper incorrectly — every MCP call failed; the
  `workspace_create` tool schema advertised `name` as optional while the
  API 422s on empty names.
- **SSE observability** (#901/#906): per-workspace tracker state
  (`connected` — initialized at arm time, deleted on stop —
  `reconnects_total`, `last_event_age_seconds`, `pod_ip_unavailable_total`),
  drop-accurate delivered-events counter, admin-auth-gated pprof with a
  self-contained mux, open/close lifecycle logs on both SSE endpoints
  (heartbeat frames excluded from event counts), `relay_free_models` in
  statusz with all terminal paths driving it, seven alert rules —
  including the incident-shaped `SSETrackerWatchesZero` and the
  replica-aware (`min by`) `SSETrackerWatchFailing` — every expression
  executed by promtool rule tests in CI. Dead SSE-subscription backoff
  reset fixed (healthy long-lived connections kept the maxed 30s retry).
- **SDK canary**: tools contract now a stable named subset + ≥24 floor
  with a cross-module parity guard, canary-module unit tests in CI, and
  `CANARY_NO_CONTROLLER=1` environment truth replacing phase inference.

### Added

- Observability for the event-delivery pipeline (#901, #902 follow-ups):
  per-workspace `llmsafespaces_sse_tracker_connected` /
  `..._reconnects_total` / `..._last_event_age_seconds` /
  `..._pod_ip_unavailable_total` gauges and counters;
  `llmsafespaces_sse_broker_delivered_events_total` (drop-accurate);
  admin-auth-gated `/api/v1/admin/debug/pprof/*` (self-contained mux);
  open/close lifecycle logs on both SSE endpoints;
  `relay_free_models` in agentd statusz (free-tier routing degradation
  visible); seven alert rules incl. SSETrackerWatchesZero (critical) and
  SSETrackerWatchFailing (armed-but-not-connected paging).
- Fixed dead SSE-subscription backoff reset: `connectAndRead` always
  returns non-nil, so healthy long-lived connections that ended kept the
  maxed 30s retry backoff forever.
- Fixed MCP `credential_list` for all clients (decoded the API's
  `{"secrets":[...]}` wrapper incorrectly → every call failed) and made
  the `workspace_create` tool schema require `name` (#880).
- SDK canary: tools contract now a stable named subset + ≥24 floor with
  cross-module parity guard (pkg/repolint) and canary-module unit tests
  in CI; `CANARY_NO_CONTROLLER=1` env truth replaces phase inference.

## [0.15.9] - 2026-08-16

### Fixed

- **SSE tracker watches never re-armed (#902)** — the halting-sessions
  bug: sends succeeded and turns ran to completion, but client streams
  received zero agent events whenever no API replica held an event
  watch for the workspace. Watches were armed only on phase
  *transitions* into Active; prior-phase state is Redis-backed and
  survives API restarts, so post-restart seeds skipped arming and
  watches that died later (workspace pod churn) had no re-arm path.
  Now: every Active event arms the tracker (idempotent; transitions
  still force a fresh connection), and a 60s reconciler re-arms watches
  for all Active workspaces on every replica — permanently converting
  event-blindness into at most one interval.
- Observability that was missing during the incident: tracker arm/stop
  at Info, tracker disconnects at Warn (was Debug — invisible),
  `llmsafespaces_sse_tracker_watched_workspaces` gauge per API replica
  (0 = that replica's user streams are event-blind). Full gap backlog:
  #901.

### Changed

- `buildAgentd` e2e test timeout 120s → 240s (cold-cache go build under
  `-race` on loaded CI runners exceeded it; spurious suite failures).

## [0.15.8] - 2026-08-16

### Fixed

- **Starvation-proof session truthfulness (#892, design 0050)** — the
  2026-08-15/16 repeated-session-halt incident chain, end to end:
  - **Watchdog demotion (D1)**: the health-watchdog's kill set is
    dead-listener-only — TCP dial refused AND supervised pid alive AND
    past the 180s boot grace. Starved (CPU advancing), flat (blocked on
    upstream I/O — alive), respawn-window (crash recovery owns it), and
    unknown evidence (probe degraded) all suppress forever, counted in
    `workspace_watchdog_suppressions_total{reason}`. No stand-down;
    unknown no longer fails open to a kill. The max-defer force path
    fires only on corroborated dead-listener evidence.
  - **Orphaned busy-flag reset (D2)**: sessions whose busy state was
    produced by a dead opencode generation — the phantom-busy
    "busy with no progress for 20-30 min" class — clear at every
    generation change; context meters survive. API-side reconcile fixed
    for >55-session workspaces (statusz decode cap 16 KB → 1 MB).
  - **Probe truthfulness (D4)**: `/v1/readyz` answers from agentd
    liveness + a kernel-level TCP check on opencode's port — never
    opencode responsiveness, and lock-free (atomic provider snapshot; a
    concurrent statusz fetch can no longer block it past probe
    timeouts). Probe budgets: readiness 5s/5s/×12, startup 5s/3s/×36
    (180s — covers starved boot-to-listen), liveness 10s/10s/×8 on the
    lock-free healthz.
  - **Elapsed-time badges (D5)**: running tools show a live, coarse
    elapsed time (history and live SSE paths, both opencode wire
    shapes) — live-silent ("42s") vs dead state ("3h") at a glance.
  - **Tool-parallelism caps (D7)**: `GOMAXPROCS` on workspace pods,
    derived from the effective CPU burst limit — build-tool children no
    longer oversubscribe the 2-CPU quota (the incident's CFS-stall
    source). No quota change.
  - Supervisor `stop()` race (hang on pod termination when a child
    crashed during backoff) fixed; restart-reason marker write failures
    now counted in `workspace_restart_marker_write_failures_total`
    (incident: 9 attempted writes, 0 landed, stdout-only).

### Changed

- healthz reports `commit_sha`/`build_time` (build identity; "unknown"
  when unstamped).

## [0.15.7] - 2026-08-15

### Changed

- **`AgentConfigInput` fully describes the agent config sources**. The
  admin system prompt and allowed external directories are now
  first-class `Apply` inputs (`AdminPrompt`, `AllowedDirs`) with the
  same pointer semantics as providers/model/relay/MCP — previously
  they were writer-construction options invisible to the seam contract,
  requiring a writer rebuild to revise. Construction still seeds them
  from the bootstrap side-car files; Apply updates thereafter; replace
  and clear are authoritative over prior renders.

### Fixed

- **Binding any MCP server crash-looped workspace boot.** The injection
  pipeline writes mcp-server metadata per MATERIALIZE-CONTRACT.md with
  native JSON types (`"args": [...]`, `"timeoutMs": 5000`), but the
  materializer's `Secret.Metadata` required `map[string]string` — the
  whole secrets.json parse aborted on the first bound server, taking
  every other secret down with it (Init:Error loop). `Secret` now
  decodes both shapes (complex values carried JSON-encoded as strings),
  and malformed metadata is reported per-entry instead of failing the
  file. Found on v0.15.6 the moment the platform opengist server got an
  auto-apply rule — the first MCP binding this cluster ever had.

## [0.15.6] - 2026-08-15

### Changed

- **Consistent build version injection across every component**. All Go
  binaries (api, controller, workspace-agentd, relay-router, relay-proxy)
  now read their build identity from `pkg/version` — the single source of
  truth — stamped via `-ldflags` in every image build (VERSION/COMMIT_SHA/
  BUILD_TIME). Previously the controller and workspace-agentd used their own
  `"dev"` fallbacks, the API Makefile targeted non-existent linker symbols,
  and release/CI never passed `VERSION`, so production images reported
  `"dev"` regardless of tag. Un-stamped local builds now report
  `"unknown"`. The base runtime healthz, the controller startup log, the
  API `/livez`/`/v1/admin/platform-info`, and the relay healthz
  endpoints all surface the injected semver for tagged releases.

### Fixed

- **Workspace pods could boot with no platform MCP server, system
  prompt, or `/tmp` external-dir approval**. Those blocks are rendered
  only by the agent-config writer's marshal path, and every write
  trigger at boot was conditional (pre-boot relay needs a free-models
  catalog; the relay injector needs a successful fetch; credential
  reload needs user action). When all skipped, opencode read the
  materialize base config `{$schema, provider, model}` and ran without
  the built-in `llmsafespaces` MCP server until the first credential
  reload. agentd now performs one unconditional empty-input `Apply`
  before starting opencode (`ensureBootAgentConfig`), stamping the MCP
  entry, admin prompt, and allowed dirs on every boot. Found while
  verifying the 2026-08-15 stale-image incident on v0.15.5.
- **Writer rebuilds no longer drop user-staged MCP servers** (found in
  review of the above): the config writer captured only
  provider/model/agent/mode from the existing config, so any rebuild
  from a writer with no staged MCP source (boot normalize, pre-boot
  relay, relay injector) silently deleted workspace-bound MCP servers
  written by materialize (Epic 53) until the next credential reload.
  The on-disk `mcp` section is now captured and re-emitted unless a
  staged source supersedes it.
- **Floating-tag default workspace image (`workspace.defaultImage`)**. The
  schema seeded `ghcr.io/lenaxia/llmsafespaces/base:latest` as the platform
  default. Floating tags resolve per-puller — registry mirrors (e.g. spegel)
  serve stale per-node digests while upstream has already moved the tag —
  so new workspaces silently launched week-old images (incident 2026-08-14:
  a v0.13.0 agentd missing the MCP 4098→4097 port fix was served for
  `latest` while upstream had published v0.15.5). Fixes, in depth:
  - Schema default is now empty — new workspaces fall through to the
    `base` RuntimeEnvironment, whose image tag is pinned by the Helm chart
    (`runtimeEnvironments.base.image.tag`, defaulting to the chart
    AppVersion).
  - `workspace.defaultImage` writes are validated: image refs must be
    pinned to an explicit non-mutable tag (`latest`, `main`, `master`,
    `dev`, `edge`, `nightly`, `stable`, `prod`, `current`, `release`
    rejected) or a digest; untagged refs are
    rejected (implicit `:latest`). RuntimeEnvironment names still pass.
  - The workspace-service read path skips stored floating-tag values with
    a warning, so values written before validation existed cannot launch.
  - Migration `000024` (renumbered from 000023 after #734 took that slot) removes the seeded `base:latest` row from existing
    deployments (admin-customized values are preserved).

## [0.15.5] - 2026-08-14

### Fixed

- **Swallowed adapter errors on prompt/delete paths (#817, #851)**.
  `SendMessage`, `SendPromptAsync`, and `DeleteSession` returned bare 502
  responses without logging the underlying adapter error — production
  failures (including the 125-second hangs under investigation in #817)
  were undiagnosable. All three paths now log `adapter failed` with the
  underlying error, matching every other adapter call site. Each branch
  has a regression test.

- **Five nil-request panic sites surfaced by Go 1.26 (#853)**. Go 1.26's
  stricter `net/url` parsing exposed a latent panic class: call sites that
  discarded the `http.NewRequestWithContext` error and called `Do(nil)`.
  Most severe: the workflows engine's PreserveOnFailure cleanup embedded a
  session ID from workspace-agent **output** into a URL — a control
  character would crash the API process (the routine runs in the scheduler,
  outside gin's recovery middleware; tenant-triggerable). Also fixed in
  bulk agent-reload, MCP session list/read, and agentd session cleanup.
  Dedicated regression tests pin every new error branch.

### Changed

- **Go toolchain 1.25.12 → 1.26.6 (#853)**. Fixes 7 Go standard-library
  CVEs (GO-2026-6218, -6091, -6090, -6089, -6088, -5972, -5026) that began
  failing govulncheck on every PR after the OSV database refresh. Verified
  red→green locally and on CI (race detector and short suites green on
  1.26.6). Pins updated across go.mod, 14 workflow pins, 6 Dockerfile base
  images; the runtime base's mise `go@latest` is now pinned. The
  CVE-2026-46600 `.trivyignore` entry is removed — obsolete under 1.26.6.

### Known issues

- #817 root cause (the 125-second prompt hangs) remains open — this
  release ships the logging needed to diagnose it on the next occurrence.
- #854: the tenant Go runtime image still pins Go 1.20.5 (follow-up).

## [0.15.4] - 2026-08-14

### Fixed

- **Snapshot bloat root cause — `git init` in workspace boot (#810, #807)**.
  Every workspace pod ran `git init` + `git config` during initialization,
  creating a `.git` directory on the PVC that grew unbounded. Combined with
  `filediff.Producer` (dead code that was never wired), this caused PVC
  snapshot bloat and Longhorn volume-attach timeouts. The `git init` is
  removed entirely; `buildWorkspaceDirsInit` now only runs `mkdir -p`.

- **Health watchdog for opencode hangs (#807)**. A previously-healthy
  opencode process that later hangs (deadlock, CPU starvation) was
  undetectable — the pod stayed 1/1 Running forever with no restart. The
  new health watchdog fires after 3 consecutive `/global/health` failures
  (post-boot), triggers a restart via the managed-process supervisor, and
  is rate-limited to 3 restarts per 10 minutes. Session-aware deferral
  avoids killing in-flight LLM turns (checks busy state before restarting,
  with a 5-minute max-defer cap). Restart reasons are recorded as markers,
  Prometheus metrics, and structured logs.

- **Structured 503 error responses (#810)**. Both `proxy.go` and
  `proxy_handlers.go` now return `code`/`reason`/`message` fields on 503
  responses. The frontend's `ChatHistoryErrorBanner` surfaces a yellow
  "recovering" state when `reason` is present. All three SDKs (Go, Python,
  TypeScript) raise `ServiceUnavailableError` with structured fields.

- **SSE `agent_died` message consumed (#810)**. The `message` field in
  `agent_died` SSE events was written to the wire but never read by the
  frontend. `ChatPage.tsx` now reads `event.data.message` into
  `agentDiedMessage` state and renders it in the banner.

### Changed

- CI workflows now configure git identity for the review bot (fixes
  "Author identity unknown" errors in pr-review, ai-comment, issue-opened,
  and renovate-analysis workflows).
- `runtimes/base/Dockerfile` pins Python to 3.12.13 (floating `python@3.12`
  resolved to 3.12.14 which has no precompiled binary in mise, breaking
  the from-source build).
- Makefile `release-tag` accepts semver pre-release suffixes (e.g.
  `0.15.4-rc.1`).

## [0.15.4-rc.1] - 2026-08-13

### Fixed

- **SSE tracker billing silent-zero on incomplete events (#751 F1c)**.
  `handleSessionUpdated` silently dropped events with empty model ID,
  zero output tokens, or empty session ID. All failure paths now emit
  warn logs so operators can detect billing drift.

- **SSE tracker cost-as-object silently zero (#751 F1a)**. When cost
  arrived as a JSON object instead of a plain number, the value was
  never extracted — billing stayed at zero. Now extracts the `cost`
  field from object shapes with a plain-number fallback.

- **SSE tracker reconnect race (#751 F3)**. `StopWatching` didn't wait
  for the subscribe goroutine to exit, allowing stale events to
  resurrect cleared billing state. Added `sync.WaitGroup` per workspace;
  `StopWatching` and `Stop` now block until goroutines drain.

- **`sessionStartTime` keying mismatch (#751 F2)**. The start-time map
  was keyed by bare session ID while cleanup used `workspaceID:` prefix
  matching — entries leaked forever. Re-keyed to composite
  `workspaceID:sessionID`.

- **Frontend cold-start busy detection (#752 F4)**. `seedBusy` checked
  `status === "active"` but the backend enum has no `"active"` value
  (`idle/busy/unknown/error/compacting/archived`). Now accepts `"busy"`.

- **Unknown SSE event types silently dropped (#752 F6)**. Both SSE
  handlers (ChatPage + SessionActivityProvider) now log unknown event
  types via `console.debug`, making version drift visible.

- **Wrong workspace evicted on max-active limit (#770)**.
  `enforceMaxActiveWorkspaces` sorted by DB `UpdatedAt` (bumped by any
  row mutation) instead of `LastActivityAt` (CRD annotation written by
  ActivityTracker on real user interaction). An actively-used workspace
  with old `UpdatedAt` could be auto-suspended while a stale one stayed
  running. Now sorts by `LastActivityAt` with `UpdatedAt` fallback for
  pre-US-23.3 workspaces.

- **window.confirm fail-open data loss (#775)**. Two call sites wrapped
  `window.confirm()` in try/catch where the catch block proceeded with
  deletion. In sandboxed iframes, `window.confirm` throws → session or
  workspace deleted without confirmation.

- **All confirm dialogs migrated to accessible ConfirmDialog (#814)**.
  All 14 `window.confirm` call sites replaced with the Radix Dialog-
  based `ConfirmDialog` component via the new `useConfirmDialog` hook.
  Dialogs now render in the DOM, working in sandboxed iframe contexts
  where `window.confirm` is blocked entirely.

- **CI review bot git identity (#813)**. The pr-review workflow failed
  with "Author identity unknown" because `persist-credentials: false`
  left no git identity. Added `git config` step to all 4 opencode
  workflows.

### Changed

- `fetchUserWorkspacePhases` refactored to `fetchUserWorkspaceStates`
  returning both phase and `LastActivityAt` from a single K8s API call
  (zero additional API calls).

## [0.15.3] - 2026-08-13

### Fixed

- **Sessions stuck "busy" after message — TRUE root cause (#805, #806)**.
  The SSE event scanners in both agentd and the API had a 64KB per-line
  buffer. opencode 1.18.10 emits `message.part.updated` events that
  exceed 300KB (patch parts listing thousands of changed files; observed
  370KB in production). When the scanner hit such a line, it failed
  silently and dropped the SSE connection. The tracker then missed the
  subsequent `session.status:idle` event and the session stayed "busy"
  forever. Both scanners raised to 16MB. Regression tests verified to
  fail on revert.

## [0.15.2] - 2026-08-12

### Fixed

- **Frontend crash on empty response bodies (#782)** — the frontend
  `client.ts` unconditionally called `res.json()` for any non-204 success.
  A 202/200 with empty body (e.g., the old prompt endpoint behavior)
  threw "Unexpected end of JSON input". Now reads `text()` first and
  returns `undefined` for empty bodies, matching the TypeScript SDK's
  defensive pattern.

- **Stale sessions accumulate in agentd tracker (#792 Pattern 2 S8)** —
  the `sessionStatusTracker` never pruned sessions from its in-memory
  maps during the 30s `fillGaps` cycle. Deleted sessions stayed forever,
  causing phantom busy counts and incorrect restart gating. The cycle
  now calls `prune(activeIDs)` at the top of each run.

## [0.15.1] - 2026-08-12

### Fixed

- **AbortSession silently broken on opencode 1.18.10 (SEV1)** — the V2
  interrupt endpoint (`POST /api/session/:id/interrupt`) was removed in
  opencode 1.18.10 (the entire `v2/` route group was deleted). On 1.18.10
  the V2 path returns 204 from a catch-all stub but does nothing —
  clicking "Stop" had no effect. Switched to V1 `POST /session/:id/abort`
  which actually stops the in-flight turn.

- **V1 Send response truncated at 4 MB** — same class of silent-
  truncation as #737. A single assistant turn with verbose tool output
  (>4 MB) would truncate, the JSON parse would fail, and the user's
  message would appear to vanish even though the LLM completed.
  Raised to 64 MB.

- **statusz 16 KB decode cap too small** — a workspace with 55+ sessions
  produces a statusz body >16 KB. The decode silently failed and the
  stuck-busy self-heal stopped working for heavy users. Raised to 1 MB.

### Root cause

The entire `v2/` route group directory was deleted from opencode 1.18.10
(`packages/opencode/src/server/routes/instance/httpapi/groups/v2/`).
Both V2 endpoints (`/api/session/:id/prompt` and `/api/session/:id/interrupt`)
are gone — they return 200/204 from a catch-all stub but execute nothing.
Confirmed via source diff of anomalyco/opencode v1.15.12 vs v1.18.10.

## [0.15.0] - 2026-08-12

### Summary

First production-ready release since v0.13.1. Bundles all v0.14.x hotfixes
(Epic 65 adapter migration fallout) plus the stuck-busy ground-truth fix.
Production was intentionally held at v0.13.1 through v0.14.x; this release
is the culmination of the full investigation, root-cause analysis, and fix
verification marathon documented in worklog 0744.

The minor version bump (0.14 → 0.15) is justified by the breaking
`SendPromptAsync` response change (202 → 200 with full assistant message
body) and the switch from V2 queue to V1 synchronous send.

### Fixed

- **Sessions stuck "busy" forever (#792, #795)** — the in-memory
  `activeSess` map retained stale "active" entries when the SSE stream
  dropped or the API pod restarted mid-turn, making sessions appear
  stuck busy indefinitely. `GetAuthoritativeActiveSessions` now queries
  the workspace pod's `/v1/statusz` for ground-truth busy/idle status
  and self-heals stale entries on every session-list request.

- **Dev-preview URL used relative origin (#793, #797)** — dev-preview
  links now use the absolute API origin instead of a relative path that
  broke when the frontend was served from a different host.

### Changed

- **`SendPromptAsync` now returns 200 with the assistant message body**
  (#755) — previously returned 202 (accepted) via V2 queue, which is
  admitted but never drained on opencode 1.18.10. Now uses synchronous
  V1 `POST /session/:id/message` and returns the completed assistant
  message as JSON.

### Testing

- **E2e regression coverage closed for three hotfix gaps (#800)** —
  worklog 0744's audit found that three of the four Epic 65 symptom
  fixes were marked "Code path verified" (non-evidence per Rule 0).
  Added three integration tests that exercise the full gin → handler →
  adapter → HTTP path and are verified to FAIL when the corresponding
  fix is reverted:
  - `TestE2E_Adapter_GetHistory_LargeBodyOver16MiB_No502` (#737)
  - `TestE2E_Adapter_SendPromptAsync_UsesV1SendNotV2Queue` (#755)
  - `TestE2E_Adapter_GetHistory_EmptySession_ReturnsArrayNotNull`

### Included from v0.14.x (previously unreleased to production)

All fixes from v0.14.3 through v0.14.6 are included. See the individual
changelog entries below for details. Key user-facing fixes:

- Messages disappear on send (#755) — V1 synchronous send
- GetHistory 502 on large sessions (#737) — streaming decoder
- Null history crash on new sessions — nil→[] guard
- Sessions stuck busy after LLM finishes — SSE watch on read paths
- opencode 1.18.10 wire-shape drift (#740, #743, #744, #748) — providerID,
  Agent, Status, flat tool parts, summary object, cost tokens
- SSE tracker billing drift + memory leak (#751)
- Secrets rotation restart mid-turn (#753)
- Reasoning content silently dropped (#750)

## [0.14.6] - 2026-08-12

### Fixed

- **GetHistory returns `null` for empty sessions — frontend crash** — when
  opencode returns no messages (new session), the adapter returned a nil
  slice which Go serializes as `null`. The frontend called `.filter()` on
  the response, crashing with "Cannot read properties of null". Fixed to
  return `[]`.

## [0.14.5] - 2026-08-12

### Fixed

- **Sessions stuck "busy" after LLM finishes (#755)** — adapter read
  paths (GetHistory, GetSession, ListSessions) never called
  `adapterEnsureSSEWatch`, so opening a busy session without sending a
  message never started the SSE tracker. The `session.status=idle`
  event was never received and the session appeared stuck busy forever.
  Fixed by adding SSE watch to all three read-path handlers.

## [0.14.4] - 2026-08-12

### Fixed

- **Messages disappear on send — Sev1 (#755, #757)** — `SendPromptAsync` always routed through V2 queue (`delivery:"queue"`) which is admitted but never drained on opencode 1.18.10. Every message from every workspace vanished. Switched to synchronous `adapter.Send` (V1 `POST /session/:id/message`) which works on all versions.

- **GetHistory 502 on large sessions — streaming decoder (#737, #738)** — the 16 MiB `readBody` cap truncated history bodies >16 MiB (94 MB sessions), causing JSON parse failure → 502. Replaced with streaming `json.Decoder` that has no body-size cap and returns partial results on truncation.

- **Reasoning content silently dropped (#750, #757)** — `translate.go` read `p.Reasoning` but opencode 1.18.10 puts reasoning text in `p.Text`. Added fallback.

- **Adapter 10s HTTP timeout broke sync Send (#746, #757)** — the hard `http.Client.Timeout: 10s` covered the entire exchange including body read. Removed; context deadline is the correct boundary.

- **CapDiff falsely advertised (#745, #757)** — `Capabilities()` unconditionally returned `CapDiff` even though filediff is never wired. Made conditional on `a.differ != nil`.

- **SSE tracker billing drift + memory leak (#751, #757)** — `handleSessionUpdated` parsed cost as `float64` (breaks on object shape), provider key only accepted `providerID` not legacy `provider`, and per-session billing maps never cleaned up on `StopWatching`. Fixed all three + data race on `sessionStartTime` mutex.

- **Secrets rotation restart mid-turn (#753, #757)** — agentd session tracker only stored `busy`/`idle`, treating `retry`/`error`/`compacting` as neither (stale idle). Restart decision then fired mid-turn. Fixed to treat all non-idle statuses as busy.

- **agentd parser drift (#747, #757)** — `fetchSessionPromptTokens` had silent zero-return paths with no logging and unbounded body read. Added debug logs + 16 MB `io.LimitReader` cap.

- **MCP server OOM risk (#749, #757)** — `mcpSessionList`/`mcpSessionRead` used unbounded `io.ReadAll` with no status check. Added 4 MB/16 MB caps + status-code validation. Fixed MCP functions to use `getAgentAddr()` for testability.

- **session_index channel drop (#754, #757)** — `RecordMessage` silently dropped events when channel full. Added nil-guarded warn log.

- **opencode 1.18.10 wire-shape drift (#743, #748)** — `providerID` dropped (custom UnmarshalJSON), `Agent` field missing, `Status` latent 502 (polymorphic decoder).

- **V2 bridge: spurious wake + TTL leak + nil-guard (#744, #748)** — busy-session guard in `wakeStrandedV2Sessions`, TTL pruning in `v2PendingSessions`, symmetric nil-guard.

- **ParseSessionWire/ParseSessionListWire 502 on 1.18.10 (#740, #741)** — `Summary` string→object, `Cost` object→bare number, `Time` field name drift. All fixed with `json.RawMessage` + custom unmarshalers.

- **Context usage backfill from CRD (#739, #741)** — `context_used` NULL after API pod restarts. Backfill from CRD status + observability.

- **Adapter cross-cutting regressions (#740, #741)** — all adapter handler paths now enforce workspace readiness, connection limits, session limits, metering, quota, activity tracking.

## [0.14.3] - 2026-08-11

### Fixed

- **Per-session context usage broken after API pod restarts (#739, #741)** —
  `session_index.context_used` stayed NULL for sessions whose last LLM step
  completed during an API pod restart. The SSE tracker reconnects but does
  not replay missed events. `ListWorkspaceSessions` now backfills NULL
  values from the workspace CRD status (which carries fresh per-session
  values from agentd) and persists them to the DB (self-healing). Also adds
  warn logs to `persistContextFromEvent`'s previously-silent no-op paths.

- **Epic 65 adapter cross-cutting regressions (#740, #741)** — every
  `if h.adapter != nil` handler branch bypassed `proxyToWorkspaceWithErrBody`,
  skipping workspace-readiness checks, connection limits, session limits,
  metering, quota enforcement, and activity tracking. Extracted 5
  cross-cutting helpers (`resolveWorkspaceForAdapter`,
  `checkAdapterSessionLimit`, `checkAdapterQuota`, `postAdapterSuccess`,
  `adapterEnsureSSEWatch`) and wired them into SendMessage, SendPromptAsync,
  GetHistory, GetSession, ListSessions, and CreateSession.

- **ParseSessionWire/ParseSessionListWire deterministic 502 on opencode
  1.18.10 (Finding O, #741)** — `ocSession.Summary` was typed as `string`
  but 1.18.10 returns an object; `ocSession.Cost` was `*ocCost` but 1.18.10
  returns a bare number; `ocTime` used `startedAt`/`completedAt` but 1.18.10
  uses `created`/`updated` (epoch ms). All three fixed with `json.RawMessage`
  and custom unmarshalers. Added `ocTokens` struct to extract session-level
  token data.

- **Read-path adapter error paths swallowed errors with no logging (Finding
  N, #741)** — CreateSession, ListSessions, GetSession now log via
  `h.logger.Error` before returning 502, matching the existing GetHistory
  pattern.

- **opencode 1.18.10 wire-shape drift: providerID, Agent, Status (#743,
  #748)** — (1) `ocModelRef.Provider` used JSON key `"provider"` but 1.18.10
  sends `"providerID"` — provider silently dropped for every session.
  Fixed with custom `UnmarshalJSON` accepting both keys. (2) `ocSession`
  had no `Agent` field — `session.AgentID` always empty. Added field +
  mapping. (3) `ocSession.Status` was a required value type — latent 502
  if opencode sends status as a bare string. Changed to `json.RawMessage`
  with polymorphic decoder.

- **V2 session-queue bridge: spurious wake + TTL leak + nil-guard (#744,
  #748)** — (1) `wakeStrandedV2Sessions` had no busy-session guard,
  creating concurrent turns on SSE reconnect. Now skips non-idle sessions.
  (2) In-memory `v2PendingSessions` had no TTL — lost events left entries
  forever. Added `lastAdded` timestamp + prune-on-read matching Redis's
  10-min TTL. (3) Legacy `enqueueV2` path lacked nil-guard on `v2Pending`.

- **Epoch-millis timestamp parsing in translator (#735)** — message
  timestamps from opencode were parsed incorrectly, causing incorrect
  message ordering in the frontend.

- **Dec 31 timestamps — `CreatedAt` JSON tag missing omitempty (#736)** —
  `session.Message.CreatedAt` serialized as `"0001-01-01T00:00:00Z"` when
  unset, causing frontend to show epoch-zero timestamps.

- **Nightly e2e: RBAC scope + Workspace CRD schema + session routes (#742)** —
  fixed e2e test infrastructure for controller RBAC, CRD schema validation,
  and session route mapping.

## [0.14.2] - 2026-08-11

### Changed

- **Session queue is now inboard/durable (US-63.7)** — the external Redis-
  backed message queue (`api/internal/services/msgqueue/`) and its incident-
  scarred workarounds (message-id hack, 409-requeue, destructive abort,
  stranded-queue sweep) have been deleted. The proxy now uses opencode's V2
  session API exclusively (`delivery:"queue"` prompt + non-destructive
  `interrupt`). The `LLMSAFESPACE_V2_SESSION_QUEUE` feature flag is removed;
  V2 is the only path.
  - **Abort is non-destructive:** queued messages survive an abort and drain
    on the next turn.
  - **Dismiss/revoke is removed:** the V2 API has no revoke on admitted-but-
    unpromoted rows. `DELETE /sessions/:sid/queue/:messageId` now removes
    from the shadow marker only (best-effort).
  - **`ForceAbortSession`** (Epic 44 admin escape hatch) is retained.

## [0.14.1] - 2026-08-11

### Fixed

- **Session history 502 on opencode 1.18.10 — flat-string tool shape (#730,
  #731)** — the 0.14.0 GetHistory typed parser declared `ocPart.tool` as a
  JSON object (`*ocTool`) but opencode 1.18.10 emits `"tool"` as a bare
  string (the tool name) with `callID`/`state`/`input`/`output` hoisted to
  the part level. Every `GET /api/v1/workspaces/{wid}/sessions/{sid}/message`
  returned **502 Bad Gateway** for any session containing a tool call —
  effectively every session in every workspace within minutes of creation
  (Sev1 outage, ~24 min, mitigated by rolling the API back to 0.13.1).

  **Root cause:** silent opencode wire-shape assumption drift (README §7).
  The parser was "validated from opencode 1.15.12 binary"; production pods
  run **1.18.10**. The Epic 65 translator tests built `ocPart` values with
  the legacy nested-object shape, so every test passed while production
  502'd. Same failure class as #707 and #486.

  **Fix 1 (parser):** a custom `UnmarshalJSON` on `ocPart` normalizes both
  wire shapes — flat-string (1.18.10+: `tool:"bash"` + part-level
  `callID`/`state.time.{start,end}`) and legacy nested (≤1.15.x) — into the
  canonical `ocTool`. The `session.ToolPart` contract is unchanged.

  **Fix 2 (resilience, README §12 containment):** `ParseHistoryWire` now
  decodes in two stages — `[]json.RawMessage` first (only fails on non-array
  bodies), then per-message. A future opencode schema change in one part
  degrades that single message to a `session.MessageSystem` notice instead
  of 502-ing the whole history. Operators get a signal via the adapter WARN
  log (`downgraded` count + session/workspace context).

  **Regression tests (TDD, golden fixtures as schema pins):**
  `testdata/history_1_18_10_flat_tool.json` (verbatim captured payload) and
  `testdata/history_1_15_12_nested_tool.json` guard both shapes. Six tests
  cover the verbatim shape, legacy non-regression, mixed shapes in one
  history, one-malformed-part no longer killing the page, totally-garbage
  still erroring, and all 9 tool names observed in production. Plus adapter
  integration and two handler e2e tests.

- **WorkspaceImagesTab re-fetch loop (#731)** — `load` had `baseName` in
  its `useCallback` deps but `load` itself sets `baseName` on first run,
  creating a re-fetch loop (`load → setBaseName → load recreated → useEffect
  → load → setLoading(true)`). The component flickered back to the spinner
  after initial load, racing the scope-routing test. Fixed with a `useRef`
  guard so `load` has a stable identity and `useEffect` fires once.

- **Playwright e2e mock shape drift (#731)** — after Epic 65 the GetHistory
  endpoint returns the contract shape (`type`/`createdAt`/`parts`), not
  opencode's raw shape (`info.role`/`time.created`). The e2e mock helpers
  in `composer.spec.ts` and `session-activity.spec.ts` were never updated,
  so `transformHistory` filtered out every message and 7 Playwright tests
  failed on main. Updated mocks to emit contract shape.

- **TypeScript SDK — `baseUrl` visibility (TS2341, #731)** —
  `WorkspacesAPI.devPreviewUrl()` accesses `this.client.baseUrl`, but
  `baseUrl` was declared `private`. The SDK Contract Tests CI job was
  masked by the failing frontend-test dependency; fixing the frontend
  unblocked it and exposed the bug. Changed to `readonly` (package-visible).

- **SDK canary `expectedSchemaVersion` drift (8/4 → 10, #731)** —
  `pkg/settings/schema.go` bumped `SchemaVersion` to 10 but the Go/TS/Python
  SDK canary tests expected 8/4 respectively. The schema-version assertion is
  a SCHEMA DRIFT DETECTOR by design — it caught the gap. Aligned all three
  SDK canaries with the current version.

- **SDK canary login rate-limit exhaustion (#731)** — the `/auth/login`
  endpoint has a per-route rate limit of 10/min (burst 10). Each SDK canary
  suite calls `jwtLogin` per scenario, exhausting the bucket and causing
  spurious 429 failures in cred-crud and other login-bearing scenarios. The
  Go section already had a `sleep 65` before S-RATE-LIMIT; added matching
  waits before the Python and TypeScript sections and a mid-Go wait before
  S-CRED-CRUD.

## [0.14.0] - 2026-08-11

### Added

- **Workspace dev preview — authenticated HTTP/WS tunnel to in-workspace dev
  servers (#725)** — users can now view web applications (Vite, Next.js,
  webpack-dev-server, Playwright, ad-hoc HTTP servers) running inside their
  workspace pod from a browser, with full hot-module-replacement (HMR)
  support. The tunnel is authenticated to the workspace owner only (via the
  existing `lsp_session` cookie or Bearer header) and reuses the existing
  API→pod:4097 NetworkPolicy allowance — zero new ingress rules, no
  per-workspace Service or Ingress objects, no publicly shareable URL.

  **Architecture:** browser → API (`AuthMiddleware` +
  `WorkspaceAccessMiddleware`) → `DevPreviewHandler`
  (`httputil.ReverseProxy`, G34 header allowlist, response size cap,
  connection cap) → agentd:4097 (`devPreviewHandler`, port denylist, Host
  rewrite for CVE-2025-30208) → `localhost:<port>`.

  **Opt-in:** toggle via `PUT /workspaces/:id/dev-preview` or the workspace
  settings drawer. Operator kill-switch via `devPreview.enabled` instance
  setting. Configurable response size cap (default 50 MiB) and per-workspace
  connection cap (default 50).

  **MCP tool:** the in-workspace agent can call `dev_preview_url` to
  construct a preview link for the user, with enable instructions included.
  Fixed a pre-existing bug where the MCP server was injected on the wrong
  port (4098 admin → 4097 user mux), which had prevented all in-workspace
  MCP tools from being reachable.

  **SDKs:** `setDevPreview` + `devPreviewUrl` helpers in all four SDKs
  (TypeScript, Python, Go, Java). OpenAPI spec updated with both routes.

  **Security:** G34 header allowlist applied (caller Cookie/Origin/Referer
  stripped before forwarding to pod). Agentd strips Basic auth before
  forwarding to the dev server. Port denylist (4096/4097/4098 + privileged
  ports <1024) enforced at both API and agentd layers.

### Fixed

- **MCP injection port mismatch (pre-existing)** —
  `injectAgentdMCPServer` injected the MCP server URL as
  `http://127.0.0.1:4098/v1/mcp` (admin port), but `mcpHandler` is
  registered on the user mux (4097). Fixed to `AgentdPort` (4097). This
  had prevented `session_list`, `session_read`, and the new
  `dev_preview_url` tools from being reachable by the in-workspace
  opencode agent.

## [0.13.1] - 2026-08-10

### Fixed

- **Session origin recording for routine triggers (#706)** — the
  `session_origins` table, `RecordSessionOrigin` store method, and sidebar
  badge UI were built during Epic 64 but never wired into the engine.
  `executeRoutine` now calls `RecordSessionOrigin` after success, so
  routine-created sessions show the purple "routine" badge in the sidebar
  and link back to their trigger. Session deletion for `PreserveOnFailure`
  now only suppresses origin recording when the DELETE actually succeeds.
- **Create forms moved to detail pane (#705)** — trigger and workflow
  create forms now open in the detail pane instead of a modal, matching
  the edit flow.

## [0.13.0] - 2026-08-10

### Added

- **Session contract + V2 session queue (#695)** — platform-owned session
  contract (US-65.2/65.6) and V2 session queue (US-63.1→63.4). Decouples
  the platform from opencode via a typed session model behind a single
  adapter seam.
- **SSE bridge + stranded-input recovery (#698)** — US-63.5 SSE bridge
  for reliable streaming and US-63.9 stranded-input recovery for sessions
  interrupted during queue drain.
- **Fresh-load queue visibility (#701)** — Redis-backed shadow marker for
  V2 queue pills on fresh page load.

### Fixed

- **Trigger concurrent-fire race (#700)** — `ListDueCronTriggers` used a
  plain SELECT with no row locking; every API replica's scheduler tick
  fired the same due trigger concurrently, inflating the failure counter
  past `auto_disable_after`. Replaced with `ClaimDueCronTriggers` using
  `FOR UPDATE SKIP LOCKED` + atomic timestamp advance.
- **Trigger counter not reset on re-enable (#700)** — `UpdateTrigger`
  now resets `consecutive_failures` to 0 on the `enabled=false→true`
  transition via a CASE clause.
- **Workspace re-suspend during activation (#696)** — `K8sWorkspaceActivator`
  now refreshes `last-activity-at` when patching `spec.suspend=false`.
- **Stuck-Creating escape hatch + FailedMount auto-recovery (#702)** —
  `spec.suspend=true` now honored in Pending + Creating phases.

## [0.12.1] - 2026-08-09

### Fixed

- **Mobile-responsive drill-down navigation** — workflows and triggers pages
  now show one pane at a time on mobile (list → tap → detail with back button).
  Desktop layout unchanged.
- **Trigger editor routine parity** — full editing support for routine-mode
  triggers (prompt, memory, capture, preserve session).
- **Cron fire/run IDs must be UUIDs** — cron trigger fires were generating
  non-UUID string IDs, causing silent DB insert failures. All IDs now use
  `uuid.New().String()`.

## [0.12.0] - 2026-08-09

### Fixed — Completing items 1-7

- **PreserveOnFailure type comment corrected** — now accurately describes
  the engine calling `DELETE /v1/workflow/session/delete` on success.
- **Session origin API endpoint** — `GET /workspaces/:id/session-origins`
  returns origin mappings for sidebar enrichment. `SessionListItem.Origin`
  field added to the session list response type.
- **agentd MCP server tests** — 10 tests covering initialize, tools/list,
  tools/call (unknown tool, missing args), injection (empty + existing MCP).
- **Active runs indicator on chat page** — shows a pulsing badge with count
  of in-flight workflow runs when the workspace has active runs.
- **Wake-up latency in run detail** — shows the time between run creation
  and run start (wake-up cost) as a yellow indicator.
- **Integration tests run in normal CI** — removed `//go:build integration`
  tag from `store_integration_test.go`. Tests compile in every CI run
  (catching SQL drift) and skip gracefully when PG is unavailable.

## [0.11.0] - 2026-08-09

### Added — Remaining Epic 64 items

- **agentd built-in MCP server** — serves `session_list` and `session_read`
  tools via MCP JSON-RPC protocol at `/v1/mcp`. Injected as a "remote" MCP
  entry in agent-config.json so the in-workspace opencode agent discovers
  it natively. Tools call opencode's local API — no platform credentials
  needed. Enables the agent to read previous session history for
  cross-run continuity (Flow 3 roll-forward).

- **`PreserveOnFailure` session deletion** — the engine now calls
  `DELETE /v1/workflow/session/delete` on agentd when a routine succeeds
  with `preserveSession: "on_failure"`. The session is preserved on
  failure (for investigation) and deleted on success (clean workspace).
  New agentd endpoint: `DELETE /v1/workflow/session/delete?sessionId=X`.

- **Full cron expression support** — replaced the hand-rolled 4-pattern
  parser with `github.com/robfig/cron/v3`. All standard cron expressions
  now work: `30 9,14 * * *`, `0 0 * * 0`, `*/15 8-18 * * 1-5`, etc.

- **Session origin tracking** — migration 000022 adds `session_origins`
  table linking opencode sessions to their creating trigger/workflow.
  Store methods: `RecordSessionOrigin`, `ListSessionOrigins`. (API
  enrichment + frontend icon rendering: next step.)

- **Active runs by workspace** — `GET /api/v1/workspaces/:id/runs/active`
  returns non-terminal runs for a workspace. For the run-active-on-
  workspace indicator.

- **`ListPendingRoutineFires`** integration test — verifies the SQL-level
  webhook-routine flow (fire created → pending → processed → delivered).

- **`GetLastRoutineResult`** integration tests — verifies the memory query
  returns results from 'delivered' fires (not 'fired').

- **Design docs** — `ENGINE-MIGRATION-DESIGN.md` (API→controller migration
  plan, 3-5 day estimate) and `SESSION-OWNERSHIP-DESIGN.md` (unified
  session ownership, 2-3 week estimate).

### Fixed

- **`computeNextFire_Hourly` test corrected** — the old parser was wrong
  (`0 * * * *` at 12:30 returned 13:30 instead of 13:00). robfix/cron
  gives the correct result.

## [0.10.0] - 2026-08-09

### Changed — Breaking: Triggers as Routines

This release redesigns the trigger model. Triggers are no longer limited
to firing DAG workflows or scripts — they directly embody agent routines
(scheduled agent turns with memory, capture, and session lifecycle).

**Breaking changes:**
- `target_type` and `target_config` columns dropped from `triggers` table
  (migration 000020). Replaced with explicit routine fields: `workspace_id`,
  `prompt`, `agent`, `script_path/args/env`, `memory_mode`, `capture_mode`,
  `preserve_session`, `workflow_id`.
- Trigger API: `POST /me/triggers` no longer accepts `targetType` or
  `targetConfig`. Use `workflowId` for DAG mode, or `workspaceId + prompt`
  for routine mode.
- `run_script` target type eliminated. Use a routine trigger with
  `scriptPath` + `prompt` instead.
- Synthetic workflow rows for `run_script` triggers eliminated.
  `BuildRunScriptSpec` and `GetOrCreateScriptWorkflow` deleted.
- SDK trigger create/update signatures changed (all 4 SDKs).
- MCP `trigger_create` tool signature changed.

### Added — Routine execution

- **Routine executor** in the scheduler: activates workspace, renders prompt
  with `{{.prevResult}}` memory, executes optional script, sends prompt to
  opencode agent, captures result per capture policy, deletes or preserves
  session per preserve policy.
- **Memory modes**: `none` (every run independent) or `last_result` (injects
  previous successful result into prompt template). Enables roll-forward
  state for hourly/daily routines without requiring session continuity.
- **Capture modes**: `errors_only` (default — only stores on failure) or
  `full` (always stores the agent response).
- **Session preservation**: `never` (delete after capture), `always` (keep
  session in sidebar), `on_failure` (keep only on error).
- **Migration 000020**: trigger routine fields + backfill from old
  target_type/target_config.
- **Migration 000021**: `trigger_fires.result` column for memory +
  observability. `session_origins` table for session origin tracking.
- **Scheduler dependencies**: scheduler now holds `WorkspaceActivator` and
  `AgentdExecutor` for routine execution.
- **Frontend**: trigger create form rebuilt with routine/workflow mode
  toggle, workspace picker, prompt editor, memory/capture/preserve controls.
- **Design doc**: `design/stories/epic-64-triggers-workflows/ROUTINES-REDESIGN.md`.

### Fixed

- **`run_script` now actually executes.** Previously it just logged
  "delivered" and did nothing. Replaced entirely by the routine executor.
- **Ephemeral session deletion** in agentd `execAgentNode`: sessions marked
  ephemeral are now deleted after response capture (`DELETE /session/:id`).
- **Full transcript capture** in agentd `execAgentNode`: all parts (text +
  tool-use) are captured, not just concatenated text.

## [0.9.1] - 2026-08-08

### Added — Epic 64: Triggers & Workflows UX v2

- **Visual DAG editor** — `@xyflow/react` canvas with typed node palette
  (script/agent/http/condition), drag-to-connect edges, condition-branch
  handles, minimap. Per-node typed edit panels replace raw JSON editing.
  Visual/JSON toggle.

- **Run detail page** — per-node timeline with status icons, attempt counts,
  branch labels, durations. Expandable input/output/error per node. Cancel
  button. Auto-polls while running. Route: `/workflows/:wfId/runs/:runId`.

- **`onMissingWorkspace` policy** — migration `000019`. When a workflow's
  target workspace is gone: `abort` (default, fails run fast) or `create`
  (auto-provisions a new workspace for the owner, pins it as target, waits
  for Active). Includes `WorkspaceCreator` engine interface + app.go wiring.

- **Trigger UX overhaul** — cron frequency builder (every N min/hours, daily,
  weekdays, timezone) with raw-expression toggle. Webhook create flow with
  one-time secret reveal, URL copy, signing example, IP allowlist, idempotency
  mode. Circuit-breaker progress bar + auto-disabled badge + re-enable.

- **Trigger editor** — editable schedule (inline edit with friendly/raw
  toggle), swap target workflow, edit input template. Full update support.

- **`run_script` target** — trigger create form supports both `run_workflow`
  and `run_script` targets (workspace + path + args + env).

- **Workspace picker** — workflow editor has a workspace dropdown and an
  "If missing: abort/create" toggle. Run dialog includes workspace picker
  when no default target set.

- **inputSchema + defaults editors** — Advanced section in workflow editor
  for JSON Schema input validation and node defaults block.

- **Delivery log** — `GET /me/triggers/:id/fires` endpoint. Live-polling
  delivery log panel with expandable rows (envelope + action result).

- **Webhook secret rotation** — `POST /me/triggers/:id/rotate-secret`
  endpoint. One-time reveal of new secret with copy button.

### Fixed

- **Webhook rate limiting wired** — the handler comment claimed rate limiting
  but the code didn't do it. Now calls `RateLimiterService.Allow` per-webhook
  with 429+Retry-After.

- **Hash idempotency implemented** — `computeHashDedupKey(body, ts)` derives
  dedup key from `sha256(body + 5min-window)`. Was a stub returning empty.

## [0.9.0] - 2026-08-08

### Added — Epic 64: Triggers & Workflows

- **Workflow engine** (#655–#686). Deterministic DAG-structured pipelines
  running inside workspace pods, fired by cron/webhook triggers. The engine
  runs in the API server as background goroutines (reconciler + scheduler),
  not the controller — preserving the architectural boundary (controller →
  K8s only, API → PostgreSQL + K8s + HTTP).

- **4 node types**: `script` (Python/Node inline handlers via mise),
  `agent` (named opencode agent with structured output), `http` (outbound
  HTTP through workspace egress), `condition` (expr-lang branch routing).

- **Trigger sources**: `cron` (5-field expression with timezone support)
  and `webhook` (HMAC-SHA256 verified, IP allowlist, idempotency dedup).

- **Single-in-flight enforcement**: partial unique index on
  `workflow_runs(workflow_id) WHERE status IN ('queued','running')` —
  atomically prevents concurrent runs without leader election.

- **Circuit breaker**: triggers auto-disable after N consecutive failures
  (default 10). Missed cron fires are logged as 'skipped', not silent.

- **DAG validator**: 9-pass validation at create/update — cycles, dangling
  edges, unreachable nodes, condition branch coverage, expr-lang type-check.

- **Migration 000016**: 7 tables (workflows, triggers, webhooks,
  webhook_deliveries, workflow_runs, workflow_node_runs, trigger_fires).

- **11 MCP tools**: workflow/trigger CRUD for external agents (Claude
  Desktop, Cursor). Registered on the platform MCP server.

- **4 SDKs**: Go, TypeScript, Python, Java — all have workflow + trigger
  methods with wire-format tests.

- **Frontend**: sidebar entries (Workflow/Zap icons) + two-column layout
  pages for workflow and trigger management. YAML editor with server-side
  validation.

- **7 Prometheus metrics**: run duration, node duration, concurrent runs,
  trigger fires, webhook deliveries, scheduler tick.

### Fixed

- **agentd: loadAllowedDirs append bug (#687).** `loadAllowedDirs` appended
  to `allowedDirs` instead of replacing, causing 2 tests to fail in any real
  workspace. Fixed: reset before each load.

- **agentd port mismatch (#686).** Controller's `HTTPAgentdExecutor` used
  port 4098 (admin) instead of 4097 (user). Fixed by moving the engine to
  the API server.

## [0.8.13] - 2026-08-07

### Fixed

- **Image factory: consistent scope sections + member configs read-only
  (#680).** Org and platform admin tabs now show consistent section
  headings ("Org Images" / "Platform Images" / "Member Images"). Member
  configs are always read-only from org/platform tabs. Cross-scope
  configs shown in separate sections with no edit buttons.
- **Image factory: audit fixes (#683).** Delete confirmation now shows
  the config name instead of the hash. Base selector correctly tracks
  and sends the version to the create API. Backend doc comment corrected
  for `canMutateScope` cross-org limitation.

## [0.8.12] - 2026-08-07

### Added

- **Image factory: build row billing attribution (#679).** Added `scope`
  and `org_id` columns to `image_factory_builds` (migration 000018).
  Org-scoped builds are attributed to the org; platform-scoped builds to
  the platform owner. Backward compatible (nullable + backfill from
  config scope/org_id). Two partial indexes for billing queries.

## [0.8.11] - 2026-08-07

### Added

- **Image factory: org/platform-scoped config creation (#664, #667).** Org
  admins and platform admins can now pre-build images at their scope.
  New routes: `POST /orgs/:id/image-factory/configs` (OrgAdminGuard),
  `POST /admin/image-factory/configs` (AdminGuard). Cross-scope coalescing
  (same selection = one shared build). Extended delete/rename ownership
  (org admin status check, platform admin bypass). Org admin Images tab +
  platform admin Image Factory tab in the frontend.
- **Image factory: `allowed_image_configs` restriction policy (#668).** Org
  admins can restrict which org/platform images members can launch. Empty
  = unrestricted (default). Member configs always exempt. Enforcement at
  API (`resolveImageFactoryConfig`) as a backstop. Migration 000017.
- **Epic 64: Triggers & Workflows (#655, #656, #657, #663, #665, #666).**
  Data model, storage layer, DAG spec validator, workflow CRUD handlers,
  trigger CRUD + webhook secret crypto, and design definition.

### Fixed

- **Mobile settings tab horizontal scroll (#658).** Tab items lacked
  `shrink-0` and `overflow-x-auto` was on the wrong element, making
  "Workspace Images" unreachable without rotating to landscape.

## [0.8.10] - 2026-08-05

### Added

- **Org admin Settings tab — surface 6 backend-only policies (#653).** New
  `/orgs/:id/settings` tab with three cards: Workspace Limits
  (`max_workspaces_per_member`, `max_active_workspaces_per_member`), Model &
  Provider Restrictions (`allowed_models`, `allowed_providers`), and MCP &
  Image Defaults (`max_mcp_servers_per_workspace`, `default_runtime`).
  Previously these 6 policies were backend-only since Epic 43 with no UI.
- **E2e coverage for org-admin portal (#654).** 9 Playwright tests covering
  deep-linking, sidebar navigation, role gating, save flow, and unhappy
  paths (org load 404, save 403). Closes the codebase-wide e2e gap for the
  org-admin portal.

## [0.8.9] - 2026-08-05

### Fixed

- **Image-list dropdown: viewport-aware positioning (#652).** The
  `NewWorkspaceSplitButton` popup was hardcoded to `absolute right-0
  top-full` and overflowed the viewport edge when the button sat near the
  right or bottom of the screen. Now portals to `document.body` via
  `createPortal` and positions via `computeMenuPosition` (reused from
  `KebabMenu`): flips above when no room below, clamps horizontally, caps
  height with scroll. Repositions on scroll/resize.

## [0.8.8] - 2026-08-05

### Fixed

- **MCP org-tab: routing, list-envelope crash, member-policy toggle (#650).**
  Three org-admin MCP bugs: (1) org-level add was rejected with "org admin
  has disabled member MCP servers" because the router mounted the org tab
  without passing `orgId`, causing every org-scope request to fall through
  to the user endpoint; (2) `n.map is not a function` crash because the API
  client typed the `{servers:[...]}` envelope as a bare array; (3) no UI for
  org admins to manage member MCP servers (`allow_user_mcp_servers` policy
  was backend-wired but had no frontend toggle). Also fixes a latent
  `api.put`/`api.post` falsy-body drop (silently dropped `false`/`0`).
- **MCP deferred-wiring regression gaps (#651).** Closed two gaps from the
  v0.7.1 production 500 fix: admin audit events were silently dropped
  (nil-wired `SetAudit`) with no regression test; `resolveWorkspaceQuota`
  lacked the same nil-orgChecker guard `UserCreate` got. Both now have
  red→green regression tests.

### Added

- **Image Factory: delete + rename config API and UI (#649).** Member-scope
  `DELETE /configs/:hash` (rejects building status) and
  `PATCH /configs/:hash` (rename with collision detection). Shared
  `resolveConfigByHash` (member → org → platform scope loop).

## [0.8.7] - 2026-08-04

### Fixed

- **PWA: autoUpdate (#648).** Switched service worker from `prompt` to
  `autoUpdate` to prevent stale-chunk 404 errors after deploys (the admin
  portal `PlatformAdminLayout` 404).
- **Dark mode dropdowns (#648).** Native `<option>` elements now inherit
  dark-mode background/foreground via global CSS.
- **Image factory UI pills (#648).** Split-button popup shows Ready/Building
  status pills. Workspace Images tab shows scope pills (Platform/Org/Personal)
  and an expandable drawer with extension chips. Status pills are dark-mode-safe.

### Added

- **Catalog: R + Julia (#648).** Added `r-base`, `r-devtools` (CRAN build
  dependencies), and Julia LTS to the image factory catalog.
- **Preferences: preferredRuntime dropdown (#648).** The Default Image user
  setting now renders as a dropdown of Ready configs instead of freeform text.

## [0.8.6] - 2026-08-04

### Added

- **Workspace: split-button launch + default-image hierarchy (#642).** The
  new-workspace button is now a segmented control: `[+]` launches the default
  image in one click, `[▼]` opens a popup menu of Ready image-factory configs.
  Default image is resolved via a 4-tier hierarchy: user preference
  (`preferredRuntime`) → org policy (`default_runtime`) → platform setting
  (`workspace.defaultImage`) → `"base"`. Org admins set the default via the
  existing policy API (`PUT /orgs/:id/policies/default_runtime`).

## [0.8.5] - 2026-08-03

### Added

- **Image Factory: workspace launch integration (#641).** Workspace creation
  now supports selecting an image-factory config. The new-workspace dialog
  shows a config picker with status pills (Ready=selectable, Building/Rejected=
  disabled). The API resolves the selected config to its built image ref and
  sets it as the workspace runtime — leveraging the controller's existing
  image-ref passthrough, so no controller or CRD change is needed.

## [0.8.4] - 2026-08-03

### Fixed

- **Image Factory: accept 204 from GitHub workflow_dispatch (#640).** GitHub's
  `workflow_dispatch` endpoint returns 204 No Content on success, not 201 Created.
  The dispatcher only accepted 201, so every successful dispatch was treated as a
  failure → 503 → DB rollback. This was the second of two compounding bugs behind
  the 2026-08-03 outage (the first was the missing `Actions: Write` permission,
  fixed by granting it; #639's logging made this one visible). Accept both 201
  and 204 as success.

## [0.8.3] - 2026-08-03

### Fixed

- **Image Factory: dispatch error logging (#639).** `POST /image-factory/configs`
  returned a generic `503 "failed to dispatch build"` with the underlying error
  discarded, making the 2026-08-03 outage (GitHub App missing `Actions: Write`
  permission → `403 "Resource not accessible by integration"`) look like a
  wiring/version problem for hours. The dispatch-failure path now logs the
  dispatcher's wrapped error via the handler logger before returning 503.
  Adds `SetLogger`/`HasLogger` on `ImageFactoryHandler` (mirrors the
  `pod_bootstrap.go` precedent for swallowed-error observability gaps) plus a
  handler-level regression test and an app-level wiring guard.

## [0.8.2] - 2026-08-03

### Fixed

- **Image Factory: null knownFailures crash (#638).** Go serializes nil
  slices as JSON null; the catalog endpoint returned "knownFailures":null
  which crashed the frontend (catalog.knownFailures.some on null). Fixed:
  API returns [] not null; frontend has a defensive guard.

### Added

- **Image Factory: redesigned catalog — 30 extensions in 3 groups (#638).**
  Language Packs (Python/Node/Go/Rust/Java/.NET/Ruby/PHP via mise), System
  Packages (Playwright, Chromium, TeX Live, Tesseract, Graphviz, etc via apt),
  Files (MOTD). Frontend groups extensions by type.

## [0.8.1] - 2026-08-03

### Changed

- **Image Factory: GitHub App authentication (#637).** Switches from PAT
  to GitHub App (`llmsafespaces-builder`, App ID 4470040). The dispatcher
  mints a JWT from the App's private key, exchanges it for an installation
  token (cached 50min, mutex-protected), and uses it for workflow_dispatch.
  The workflow uses `actions/create-github-app-token` to push packages to
  `ghcr.io/lenaxia/llmsafespaces-images/ws`. Config: `appId` + `privateKey`
  replace `apiToken`. Helm chart: `appCredentials.secretName` replaces
  `secretKeyRef`. 7 dispatcher tests (happy + error paths + caching).

## [0.8.0] - 2026-08-02

### Added

- **Image Factory — custom workspace images (#616, #619, #624, #628, #629,
  #631, #634).** Talos-style image factory enabling users to self-serve
  workspace images with system-level dependencies that mise/pip/npm/go
  cannot supply. Users select extensions from an operator-curated catalog;
  the API renders a deterministic Dockerfile and dispatches a GitHub Actions
  build; the workflow builds multi-arch, pushes to ghcr.io, and calls back
  with the result.

  **Design:** `design/0046` (28 decisions) + `design/0047` (contracts).

  **Architecture:**
  - **Immutable extensions** (design #7): catalog entries are publish-new +
    retire, never edited in place. This makes content-addressing and the
    failure blocklist simple by construction.
  - **Eager build on save** (design #12): configs are only launchable once
    Ready → the workspace controller stays genuinely untouched.
  - **Dispatch-before-commit** (design #17): GH Actions dispatch happens
    before the config row commits; on dispatch failure the row is never
    created.
  - **Build coalescing** (design #16): duplicate in-flight/succeeded builds
    are linked, not re-dispatched.
  - **Per-build callback token** (design #18): `subtle.ConstantTimeCompare`
    on the callback endpoint — the only path an external runner can mutate
    build state.
  - **Atomic transitions** (design): `TransitionBuildSucceeded`/`Failed`
    do all writes in a single DB transaction.

  **Components:**
  - Migration `000013`: 6 tables (platform_config, bases, extensions,
    known_failures, configs, builds).
  - `api/internal/imagefactory/`: pure logic — `HashSelection` (content-
    addressed `s-<sha256[:16]>`), `ResolveSelection`, `RenderDockerfile`
    (deterministic), `ValidateResolved`, `LoadSeed`/`SeedCatalog` (embedded
    YAML with 9 initial extensions).
  - `api/internal/handlers/imagefactory*.go`: consumer endpoints (catalog,
    configs, callback), admin endpoints (bases/extensions/known-failures
    CRUD), `ghActionsDispatcher` (production GitHub Actions API client),
    `llmExplainer` (OpenAI-compatible failure explanation with degradation).
  - `.github/workflows/image-build.yml`: the build workflow — receives a
    pre-rendered Dockerfile, runs `docker buildx build`, pushes to ghcr.io,
    POSTs the result via authenticated callback.
  - Frontend: `WorkspaceImagesTab.tsx` settings page with status pills
    (building/ready/rejected), extension checkboxes, base selector,
    create-and-build form. API client `imageFactory.ts`.
  - Helm chart: `imageFactory.*` values (imageRepo, callbackURL,
    ghDispatcher with secretKeyRef for PAT, llmExplainer, architectures).
  - ConfigMap + deployment templates for secret-based credential delivery.

  **Tests:** 60+ Go tests (unit, sqlmock store, postgres integration,
  handler-level e2e round-trips, dispatcher, seed, callback security,
  AdminGuard), 9 vitest frontend tests. All `-race` clean.

  **6 design docs** (`design/0046` + `design/0047`) capture the full
  decision history including 3 stress-test passes.

### Added

- **Image Factory S6 — LLM failure explainer (#624).** Wires the platform's
  in-cluster LLM (LiteLLM/vLLM) into the image-build failure-explainer
  interface defined in S5, producing human-readable explanations of build
  failures with graceful degradation when the LLM is unavailable.
- **Image Factory S7 — Admin portal endpoints (#628).** Platform-owner admin
  CRUD endpoints for the image factory catalog: bases, extensions,
  known-failures, and platform config (architectures).
- **Image Factory S8 — GH Actions image-build workflow (#629).** The
  `.github/workflows/image-build.yml` triggered by `workflow_dispatch` from
  the API's `POST /configs` handler; the API pre-renders the Dockerfile and
  the workflow builds and pushes the custom workspace image.

### Changed

- **Repolint gate: gin.SetMode under t.Parallel (#630).** Adds a repo lint
  check that fails if a `*_test.go` file calls `gin.SetMode` from a function
  reachable by a `t.Parallel()` test body. Prevents recurrence of the
  data race that blocked the v0.7.1 release gate. Detection is per-function
  transitive reachability; serial-only calls remain allowed.

## [0.7.1] - 2026-08-02

### Fixed

- **Nil orgChecker panic on POST /me/mcp-servers (#622).** The user MCP
  handler was constructed with `pgOrgStore` before `pgOrgStore` was
  initialized (init ordering in `app.go`). `UserCreate` called
  `h.orgChecker.GetUserOrgID()` on a nil interface → nil pointer dereference
  → generic 500 on every user-scope MCP server creation. Fixed: pass nil at
  construction, wire via `SetOrgChecker` after `pgOrgStore` is created.
  Added nil-guard (503 instead of panic). Same nil-wiring bug fixed on
  `adminMcpHandler.SetAudit` (was silently dropping all platform-admin MCP
  audit events).

## [0.7.0] - 2026-08-02

### Added

- **MCP Server Integration — Epic 53 (#613, #615, #617).** Platform admins,
  org admins, and individual users can now register external MCP servers
  whose tools workspace agents gain at startup. Three scopes (platform/org/user),
  three transports (http, sse, stdio), and full governance:

  - Three-tier encrypted storage mirroring the Epic 30 credential model:
    admin/org via master KEK, user via session DEK (zero-knowledge).
  - Injection pipeline: `mcp-server` entries in `secrets.json` → materializer
    stages → `AgentConfigWriter` renders opencode `mcp` config section.
  - Live reload via `agentpush.Service` after bind/unbind/token rotation.
  - Org policy `allow_user_mcp_servers` (default locked) gates member access.
  - Plan-tier quota `MaxPersonalMcpServers` (free=5, team+=unlimited).
  - Org policy `max_mcp_servers_per_workspace` (default 5) enforced at bind.
  - Instance setting `mcp.allowOrgAdminServers` (default true, fail-closed)
    kill-switch for all org-admin MCP mutations.
  - Secret references via `{env:VAR}` — resolves from existing `env-secret`
    entries at opencode runtime.
  - SSRF validation: IP range blocking (RFC1918, loopback, link-local, CGNAT,
    Unspecified) + DNS resolution.
  - Env var name validation reuses `validation.ValidateEnvVarName` (blocks
    `LD_PRELOAD` etc). Header CRLF injection prevention.
  - OpenAPI spec updated with full MCP CRUD + bindings + auto-apply.
  - Frontend: shared `McpServersTab.tsx` for all three admin surfaces with
    secret-reference picker.
  - E2E verified against real opencode 1.15.12 binary — all 3 transports
    connect successfully.

  Migration `000012`: `mcp_servers`, `mcp_server_bindings`, `mcp_server_auto_apply`.
  Schema version bumped to 8. No CRD — MCP servers are API-owned relational data.

  Design: `design/stories/epic-53-mcp-server-integration/`. PRs: #613, #615, #617.

- **README-LLM.md MCP Server Integration section (#615).** Documents the
  as-built system per DoD item 15.

### Fixed

- **Passkey login redirect (#613).** `redirectAfterAuth` only redirected when
  `return_to` was set. Passkey login without `return_to` stayed on `/login`.
  Now falls back to `/chat`.

- **Passkey e2e cookie auth (#613).** The Playwright mock for `/auth/me`
  accepted only Bearer headers; now also accepts `lsp_session` cookies,
  matching production HttpOnly cookie behavior.

## [0.6.0] - 2026-07-30

### Added

- **Instance-default `/tmp/*` auto-approval for agent permissions (#602).** New
  instance setting `workspace.allowedExternalDirectories` (default `["/tmp/*"]`)
  injects `mode.permissions.external_directory` allow-rules into every
  workspace's `agent-config.json` at boot. Agents no longer prompt for `/tmp/*`
  on every session. `/sandbox-cfg/*` is deliberately excluded (plaintext
  credential path). Configurable via admin UI; schema v7.

- **Go SDK `Secrets.CreateWithMetadata` method (#603).** Non-breaking addition
  alongside existing `Create` (which delegates with nil metadata). Required for
  `env-secret` type secrets that need `metadata.var_name`.

### Fixed

- **Remember-me sessions last 30 days, not 24 hours (#602).** The Helm chart's
  ConfigMap never rendered `auth.rememberMeDuration`, so the Go auth service
  silently fell back to `tokenDuration` (24h) for every Helm-deployed install.
  Users checking "remember me" were bounced to `/login` daily.

- **API-layer workspace storage validation (#603).** The API had no storage size
  format/magnitude validation (only the controller webhook did, which can be
  disabled). Added format regex (`^[1-9][0-9]*(Gi|Mi)$`) + 1024Gi max cap.

- **GetWorkspace returns 404 after deletion (#603).** Previously returned the
  DB row with `Phase=""` when the CRD was garbage-collected — clients couldn't
  distinguish "deleted" from "creating". Now returns 404 NotFound.

- **SDK `BindingItem.ID` JSON tag corrected (#603).** Changed from `json:"id"`
  to `json:"secretId"` to match the API's actual response shape.

- **10+ SDK canary assertion fixes (#603).** Fixed cascading pre-existing
  failures across S-WS-CRUD, S-WS-STATUS, S-SECRET-CRUD, S-SECRET-REVEAL,
  S-SECRET-AUDIT, S-SECRET-BINDINGS, S-ENV-VARS, S-OWNERSHIP, S-USER-SETTINGS,
  S-RATE-LIMIT scenarios. Root causes: env-secret metadata requirement, DEK
  requires JWT auth (not API key), binding JSON tag mismatch, schema version
  bump, rate-limit burst threshold.

## [0.5.5] - 2026-07-25

### Fixed

- **API-key-only admin workspaces now reach Active (#593, #595).** Three
  root-cause fixes: (1) `agentHealth.providersConfigured` was always `0` for
  healthy workspaces because the controller's healthy condition message
  omitted the `configured=N` token the API regex parses; (2) `POST
  /provider-credentials` and `GET /provider-credentials/:id/models` returned
  an opaque `503 "encryption unavailable"` for API-key callers — now returns
  `403` with actionable guidance pointing at `decryptAccess=true` or password
  auth; (3) admin credentials never reached admin-owned workspaces without a
  manual second API call — `SeedWorkspaceCredentials` now cascades all admin
  credentials when the workspace owner has `users.role='admin'`.

- **Deleted API keys are now immediately rejected (#597).** The 15-minute
  validation cache was not evicted on delete, so a deleted key kept
  authenticating until the TTL expired. `DeleteAPIKey` now evicts the
  `apikey:<hash>` cache entry after the DB delete.

- **`motd` field always present in `/auth/config` response (#596).**
  `AuthConfig.MOTD` had `json:"motd,omitempty"` which dropped the key when
  the value was empty (the default). All three SDK canaries assert field
  presence.

- **returnTo redirect race under react-router v7 (#600).** v7's
  `startTransition` default caused `navigate(returnTo)` to lose a race with
  `GuestOnly`'s `<Navigate to="/chat">`. Login and Register pages now use
  `window.location.href` for the returnTo redirect.

### Changed

- **Frontend major-version bumps: vite 5→8, vitest 2→3, react-router-dom
  6→7 (#600).** Clears all moderate+ npm CVEs (esbuild dev-server CORS,
  vite server.fs.deny, react-router open-redirect ×3). Zero config changes;
  the app already used `createBrowserRouter` (v6.4+ data-router API). The
  returnTo fix above was the only code change required.

- **SDK canary CI runs a real kind cluster (#599).** The `sdk-canary` job
  previously used a stub kubeconfig pointing at a non-existent server, which
  broke workspace-creating scenarios (`S-WS-CRUD`, `S-WS-STATUS`,
  `S-WS-QUOTA`, `S-OWNERSHIP`). Now creates a kind cluster + installs CRDs
  so workspace CRUD operations succeed.

- **SDK versions synced to 0.5.4 (#598).** Python `pyproject.toml`,
  TypeScript `package.json`/`package-lock.json`, Java `pom.xml`, and
  `openapi.yaml` were stale at `0.4.5` on main (the release pipeline
  overwrites at publish time and never bumped them back).

- **postcss bumped to 8.5.18+ via npm overrides (#597).** Clears
  GHSA-r28c-9q8g-f849 (path traversal, HIGH).

## [0.5.4] - 2026-07-23

### Fixed

- **SDK publish pipeline: PyPI packages-dir and TypeScript build path.**
  The PyPI publish job looked for `dist/` at the workspace root instead of
  `sdks/python/dist/`. The TypeScript npm job failed because v0.5.2 was
  manually published without build output. Both fixed.

## [0.5.2] - 2026-07-23

### Added

- **SDK refresh, parity, and publishing (Epic 62, #584 #586 #588).** The four
  hand-written SDKs (Go, Python, TypeScript, Java) are now at typed-surface
  parity with the current API server. The OpenAPI spec went from 45 → 84
  paths. Python and TypeScript SDKs publish to PyPI and npm respectively on
  platform release tags. SDK versions track the platform version. The Java
  SDK was rewritten from a generic HTTP wrapper into a typed facade with
  unchecked exception hierarchy. A live contract test validates the
  `/message` blocking + JSON assumption against a real workspace.

## [0.5.1] - 2026-07-23

### Fixed

- **Swipe-to-open-sidebar no longer triggers browser back-nav (#590).**
  In mobile mode, ~50% of swipe-to-open-sidebar gestures triggered the
  browser's back navigation instead. Root cause: `touchstart` was
  registered `{ passive: true }`, making `preventDefault()` impossible at
  the moment of contact — the browser/OS committed to the back-nav
  gesture during touchstart / first-touchmove before the JS `touchmove`
  handler could claim it. Fix: make `touchstart` non-passive and call
  `preventDefault()` for edge touches (`clientX < EDGE_ZONE`) at contact,
  claiming the gesture before the OS can engage back-nav. Applies to both
  `AppShell` (chat) and `PortalLayout` (admin/orgs portals).

## [0.5.0] - 2026-07-23

### Added

- **Platform versions display in the admin portal (#587).** A new
  "Versions" tab (`/admin/versions`) shows the running version of every
  platform component (API, Controller, Frontend, Relay Router, Base
  Runtime) in a table. Versions are read from the deployed Deployment
  image tags via a new `GET /api/v1/admin/platform-info` endpoint
  (admin-gated) — the most truthful "what is running" signal — rather
  than each component self-reporting. The handler discovers components
  by the `app.kubernetes.io/name=llmsafespaces` label (release-name
  independent) and degrades gracefully (200 with partial data) if the
  K8s API or settings are temporarily unavailable.

- **SDK refresh — OpenAPI parity + Python/Java/TypeScript SDKs (#584,
  #586, #588).** Closes the drift between the four hand-written SDKs and
  the current API server:
  - **OpenAPI spec refresh (US-62.1):** 45 → 84 paths covering the full
    in-scope router surface; version 1.0.0 → 1.1.0.
  - **Python SDK parity (US-62.2):** rewritten for parity with the
    refreshed spec; contract tests (US-62.9).
  - **Java SDK typed-facade rewrite (US-62.5, #586):** builder-constructed
    facade with 9 service groups + typed model classes, replacing the
    generic HTTP wrapper.
  - **Python/TypeScript SDKs published to PyPI + npm (US-62.8, #588):**
    SDK versions now track the platform version; trusted-publishing
    release pipelines (OIDC, no stored tokens) run on `v*.*.*` tags.

## [0.4.5] - 2026-07-22

### Fixed

- **Kebab menus now viewport-aware (#583).** The kebab (three-dot)
  menu always opened directly below its trigger; the bottom-most
  workspace/session in the left nav overflowed past the viewport
  bottom — partially unreadable/unusable. Since `KebabMenu` is the
  shared component backing all three usages (sidebar workspace, sidebar
  session, chat header) and is the only custom portal in the codebase,
  the fix applies everywhere. Positioning now: flips above when there
  isn't room below; clamps horizontally to the viewport edges; caps
  height and scrolls (`overflow-y-auto`) when the menu is taller than
  the viewport; repositions on scroll/resize. The geometry is extracted
  into a pure `computeMenuPosition()` (unit-tested) and measured via
  `scrollHeight` (not `offsetHeight`) so the `maxHeight` cap stays
  stable across re-measures — measuring the capped height would drop
  the cap and re-expand the menu.

## [0.4.4] - 2026-07-22

### Fixed

- **Chat links open in a new tab (#581).** Markdown links rendered by
  `ReactMarkdown` in chat messages (both assistant text and
  thinking/reasoning parts) opened in the same tab, navigating the
  user away from the chat. Added a shared `MarkdownLink` component
  that renders every link with `target="_blank"` and
  `rel="noopener noreferrer"` (the `rel` is required for security —
  `target="_blank"` without it lets the opened page access
  `window.opener`). Both `ReactMarkdown` instances in `MessagePart.tsx`
  now wire the override; `rehype-sanitize` strips `target`/`rel` from
  the hast tree by default, but the component override adds them at
  render time so they always reach the DOM.

## [0.4.3] - 2026-07-22

### Fixed

- **Frontend image — patch system-library CVEs (openssl, libpng,
  libxml2, musl, nghttp2, zlib).** The frontend image builds on
  `nginxinc/nginx-unprivileged:1.27-alpine`, whose packaged system
  libraries lagged Alpine's security advisories. The release Trivy
  gate found HIGH/CRITICAL CVEs against `libssl3` (CVE-2026-31789
  CRITICAL, CVE-2025-15467 HIGH), `libpng`, `libxml2`, `musl`,
  `nghttp2-libs`, and `zlib`. Added `apk upgrade --no-cache` to the
  nginx stage of `frontend/Dockerfile`, which pulls the fixed
  versions from Alpine's repository (e.g. openssl 3.3.7-r0, libpng
  1.6.55-r0). This is a real package upgrade, not a `.trivyignore`
  accept — the vulnerable bytes no longer ship. The other
  control-plane images (api/controller/relay-router/relay-proxy) are
  `gcr.io/distroless/static` and were already clean; the base runtime
  image is warn-only by design (Debian bookworm CVE backlog).

- **Release workflow — two gate bugs that blocked the v0.4.2 release
  (#577, #578).** (1) The `wait-for-ci` job's `ALL_DONE` jq computation
  counted its own in-progress check run (self-referential — the same
  class of bug #574 had set out to fix), making the success branch
  unreachable and forcing a 40-minute timeout. (2) After (1) was fixed,
  nightly `gremlins` (mutation tests) check runs on the tag SHA — which
  are expected mutation-testing signal, not a release gate — were being
  treated as release blockers. Both fixes add the appropriate name
  exclusion to the gate's jq filter.

## [0.4.2] - 2026-07-22

### Fixed

- **Streaming scroll-follow — user no longer yanked to the bottom (#575).**
  During streaming, scrolling up to read earlier content while waiting
  for a response immediately pulled the viewport back to the bottom,
  trapping the user at the tail. Root cause: in
  `frontend/src/components/chat/MessageList.tsx`, the `scroll` handler
  deferred the `stickToBottom.current` intent update into a
  `requestAnimationFrame`. The streaming `MutationObserver` auto-scrolls
  to the bottom on every token while `stickToBottom` is `true`; because
  the intent update was deferred one frame, a token whose observer rAF
  was registered before the user's scroll rAF ran first and re-scrolled
  to the bottom, so the deferred handler read an at-bottom position and
  kept `stickToBottom=true`. With tokens arriving every few ms this
  happened on essentially every scroll attempt. Fix: update
  `stickToBottom.current` synchronously in the scroll handler; the very
  next token's observer now sees the user's intent and leaves the
  viewport alone. Follow mode and the "Resume tailing" button are
  unchanged.

- **Release workflow — self-referential CI-gate failure (#574).** Both
  the v0.4.0 and v0.4.1 releases were blocked by a self-referential
  failure in `lewagon/wait-on-check-action`: when the `Wait for CI`
  job failed (transient API error) and was re-run, the prior failed
  check run persisted on the ref, so every retry immediately saw the
  old failure and re-failed — making the release unrecoverable without
  manual `gh release create`. Replaced the action with a custom polling
  script in `release.yml` that filters out Release workflow job names
  explicitly (in-progress or failed), so it never observes its own
  check. This is what makes the v0.4.2 release cuttable cleanly.

## [0.4.1] - 2026-07-21

### Added

- **zstd in runtime base image (#569).** Added the `zstd` package to
  the workspace runtime image. Required by modern package managers
  (apt .deb contents, conda .conda format, npm v10+ tarballs), git
  pack compression (2.22+), and container image layers. Pre-fix, agents
  hitting any of these got a confusing "command not found".

- **Synthetic monitor for CORS expose-headers (#571).** New script at
  `hack/monitor-cors-expose-headers.sh` that catches the class of bug
  where an ingress-controller middleware overrides the app's
  `Access-Control-Expose-Headers` — silently stripping `X-Next-Cursor`
  from the browser's view. The app's own tests cannot catch this
  because they only cover the app; the override happens at the edge.
  Schedule via UptimeKuma, cron, or GitHub Actions.

### Fixed

- **EnqueueMessage body cap — DoS hardening (#568).** The canonical
  `EnqueueMessage` handler at `proxy_handlers.go` read the request body
  via unbounded `c.ShouldBindJSON`. A client could POST a multi-gigabyte
  body that the API would buffer in full before the 100KB text limit
  rejected it. Applied `http.MaxBytesReader` cap (101KB) matching the
  pattern already used in `redirectPromptToQueue` and `proxy.go:275`.

- **Stable sort tiebreaker in message history (#570).** The
  `selectChronological` sort used `id.localeCompare` as a tiebreaker
  when two messages shared the same `createdAt` millisecond — the
  documented root cause of issue #387. Replaced with stable-sort by
  original array index (backend delivery order). Immune to future
  opencode ID format changes; the lex tiebreaker assumed IDs are
  sortable by creation time (they're not).

- **Test isolation from host's reload-secrets cache (#572).**
  `TestE2E_PasswordReset_FullPurgeThenBoot_NoProviders` was failing on
  hosts where `/sandbox-runtime/last-reload-secrets.json` exists
  (including the opencode sandbox). The materialize subcommand reads
  this file by default; the test forgot to override
  `LLMSAFESPACES_RELOAD_CACHE_PATH` to a tempdir. Fixed in all three
  materialize call sites in `pod_bootstrap_e2e_test.go`.

- **Trivy scan split — control-plane blocks, base warns (#567).** The
  v0.4.0 release was blocked because Trivy found HIGH-severity CVEs in
  the base runtime image (Debian bookworm packages, mostly
  `fix_deferred` upstream). Split the scan loop: control-plane images
  (api/controller/frontend/relay-router/relay-proxy) still gate the
  release; the base runtime image surfaces findings as a warning
  annotation without blocking. The base inherits Debian's CVE backlog;
  failing on every bookworm CVE would prevent any release from shipping.

## [0.4.0] - 2026-07-19

### Added

- **Redis TLS support (#465, #557).** The API's Redis client config now
  exposes `tls` and `insecureSkipVerify` fields, wired through the chart
  values and configmap. Required for AWS ElastiCache
  (`TransitEncryptionEnabled`), GCP Memorystore with TLS, and any
  self-hosted Redis with TLS. Production should leave
  `insecureSkipVerify: false` and use a CA-signed cert; the field is a
  dev/test escape hatch for self-signed certs. Chart test renders the
  configmap fields; cache test asserts TLS connect + cert-verification
  paths.

- **Image digest pinning (#476, #556).** Every image section in the chart
  (`api`, `controller`, `frontend`, `runtimeEnvironments.base`,
  `relay-router`) now accepts an optional `digest` field. When set, it
  overrides `tag` and the image reference becomes `repository@digest`.
  Operators hit by #454 (tag GC'd from GHCR) wanted immutable pins; both
  `sha-<commit>` and `sha256:<digest>` forms are now first-class. Three
  new chart tests pin the helper behavior.

- **GCP KMS provider for master KEK (US-57.3, #528).** The KEK provider
  abstraction now has a GCP KMS implementation alongside AWS KMS. The
  master KEK can be hosted in either cloud; switching is a configmap
  change. Closes the multi-cloud KEK story for operators who already
  run GCP.

- **`migrate-kek` CLI for cross-provider KEK migration (US-57.2, #532).**
  New binary at `cmd/migrate-kek` that re-wraps the existing master KEK
  under a new provider (e.g. AWS KMS → GCP KMS, or local → cloud) with
  zero downtime. The KEK is decrypted in-memory under the old provider,
  re-encrypted under the new, and the result is atomically written.
  Audit-logged via the standard `secret_audit_log`.

- **Invitation accept page + settings deep-linking + `return_to`
  redirect (#533).** Org invite emails now land on a dedicated accept
  page that handles logged-in vs. logged-out flows. Settings tabs are
  deep-linkable (`/settings/billing`, `/settings/security`, etc.) with
  a `return_to` query param preserved across the auth gate. New e2e
  specs cover invitation accept, return_to redirect, and settings
  messaging.

- **gVisor overhead benchmark harness (Epic 51, #549).** Operator-run
  script at `helm/scripts/gvisor-benchmark.sh` that measures gVisor
  overhead on a representative LLM-coding workload. Documented
  methodology in `docs/operator/gvisor-benchmark.md` — accept/reject
  decision per the <30% overhead target.

- **Supply-chain hardening: cosign signing + Trivy scanning + Renovate
  digest pinning (#534).** All release images are signed with cosign
  keyless OIDC; `cosign verify` is documented in the install runbook.
  Trivy scans run in CI on every PR and on the release tag. Renovate
  is configured to open digest-pinning PRs for base images.

- **Traefik CORS guidance in operator docs (#560).** The chart
  previously documented only the nginx-ingress security-headers path.
  Added a "CORS at the edge" subsection to `docs/operator/networking.md`
  with a complete Traefik Middleware example, the 5-header
  expose-list pinned to `security.go:64`, the drift-hazard warning, and
  a verification snippet. Closes the documentation gap that caused a
  production CORS bug (queued-message button never rendered).

### Fixed

- **FIFO race in message queue — drained messages rendered out-of-order
  after reload (#563, #564).** When a session transitioned busy→idle,
  a direct POST /prompt could race ahead of the still-draining queue
  goroutine. opencode assigned the direct send an earlier
  `info.time.created` than the queued message, so on reload
  `selectChronological` placed the queued message AFTER the direct
  send. Two-layer fix: (1) frontend `handleSend` now also checks
  `queue.queuedMessages.length > 0` before routing to direct send,
  closing the common case; (2) backend `SendPromptAsync` checks
  `queueSvc.Len()` and redirects to `Enqueue` when non-empty, closing
  the residual race window where the client's view is stale (the
  `refreshQueue` poll hasn't landed yet). Regression tests at both
  layers with FIFO-order assertions.

- **Free-models refresher ClusterRole configmaps grant (#469, #558).**
  The controller's ClusterRole was missing `get/list/watch` on
  `configmaps`, so `freeModelsRefresher` could not read the cached
  free-models list. The chart now renders the grant conditionally on
  `controller.inferenceRelay.enabled`.

- **Relay `scrapeRouterMetrics` silent error swallowing (#475, #555).**
  The metrics scraper logged at Debug level on HTTP errors, masking
  real failures (router not yet running, wrong port, wrong path).
  Elevated to Warn with the status code and URL in the log fields.

- **arm64 image variants contained x86-64 binaries (#462, #554).** The
  multi-arch build matrix produced arm64 image manifests whose contents
  were x86-64 binaries — `docker pull ...arm64` followed by
  `uname -m` returned `x86_64`. Fixed the Dockerfiles and the build
  matrix's platform handling.

- **copy-html initContainer PSA restricted compatibility (#468, #551).**
  The frontend pod's initContainer ran `cp -a` into a read-only path
  under PSA `restricted`. The chart now mounts an `emptyDir` at
  `/usr/share/nginx/html` and the initContainer copies into it.

- **KEK post-migration audit gate + nil-fallback guard (US-57.2, #548).**
  After a `migrate-kek` run, the API now refuses to start if the new
  KEK provider returns nil — previously it would silently fall back to
  the un-encrypted path. Audit log entries are also gated: a missing
  audit logger no longer silently drops entries.

- **Materialize test isolation from workspace reload cache (#559).**
  The materialize test suite shared state with the workspace reload
  cache, producing flaky failures when run in parallel. Tests now
  isolate their cache fixture.

- **Production CORS expose-headers override by Traefik Middleware
  (talos-ops-prod #2053).** The API correctly emitted
  `Access-Control-Expose-Headers` with 5 entries
  (`X-Request-ID, X-RateLimit-Limit, X-RateLimit-Remaining,
  X-RateLimit-Reset, X-Next-Cursor`), but a Traefik Middleware at the
  cluster edge overwrote the value with only `X-Request-Id`. The
  browser hid `X-Next-Cursor` from JS, breaking the "Load earlier
  messages" button. Fix: updated the cluster Middleware to mirror the
  app's list. Documentation: see "CORS at the edge" above.

### Removed

- **Cloudflare Worker inference relay (Epic 60, #553).** Zen
  (`opencode.ai/zen/v1`) now blocks all Cloudflare Worker egress IPs,
  making the Worker relay path unreachable. Removed: the
  `workers/inference-relay/` directory, the chart's
  `inferenceRelayURL` / `inferenceRelaySecret` / top-level
  `cloudflare:` block, the `--inference-relay-secret` controller flag,
  the `INFERENCE_RELAY_SECRET` env var, and the `relay-secret-sync`
  Helm Hook Job. Operators should switch to direct-to-Zen (the new
  default) or the self-hosted InferenceRelay fleet (Epic 42).
  **Upgrade note:** existing chart values with
  `inferenceRelayURL: https://relay.safespaces.dev` will break — clear
  it to empty.

### Security

- **G13 — Account lockout now keys on email + IP (Medium).** The
  lockout counter was keyed on email only
  (`lockout:<email>`). An attacker who knew a victim's email could
  submit bad passwords from any IP and lock the victim's account — a
  DoS amplification vector. The lockout key now includes the client IP
  (`lockout:<email>:<ip>`), so an attacker from a different IP cannot
  trigger the victim's lockout. A new `WithClientIP(ctx, ip)` context
  helper propagates the IP from the gin router through `Login`. Callers
  that don't set it fall back to email-only keying (backward compat).
  Regression: `TestLogin_G13_AttackerFromDifferentIPCannotLockVictim`,
  `TestLogin_G13_SameIPLockoutStillWorks`,
  `TestLogin_G13_NoIPContextFallsBackToEmailOnly`.

- **G38 — ChangePassword now revokes all sessions (High).** The handler
  at `POST /api/v1/account/change-password` previously re-wrapped the
  DEK with the new password and updated the bcrypt hash but left every
  outstanding JWT — including the caller's — valid until natural expiry.
  A token stolen before the change kept reading secrets (the cached DEK
  in Redis was already evicted by `KeyService.ChangePassword`, but the
  JWT signature remained valid and a re-login re-cached the DEK under
  the new password, which the stolen token could then use). The handler
  now calls `auth.Service.RevokeAllUserSessions` after both the DEK
  re-wrap and the bcrypt update commit, writing the per-jti and per-hash
  revocation markers and clearing durable `jwt_sessions` rows — the same
  primitive `password-reset/confirm` already used (OWASP ASVS V2.5.2).
  Best-effort: a revocation failure is logged and the password change
  still reports success (the cryptographic change is irreversible).

- **G37 — Workspace env-var name blocklist (High).** The handler at
  `PUT /api/v1/workspaces/:id/env` accepted any POSIX-shaped env-var
  name, including `LD_PRELOAD`, `PATH`, `PYTHONPATH`, `BASH_ENV`,
  `DYLD_INSERT_LIBRARIES`, etc. Setting one of these via the env-secret
  mechanism would let a workspace owner compromise every process
  spawned in the pod (agentd, opencode, mise-installed interpreters) —
  a container-escape-equivalent in practice because the pod's single
  UID shares the same trust boundary. The new
  `pkg/validation.ValidateEnvVarName` enforces three rules at the API
  layer: POSIX shape (`[A-Za-z_][A-Za-z0-9_]*`), length ≤ 256, and not
  on a curated blocklist of ~30 dangerous names sourced from ld.so(8),
  bash(1), Python, Node, Ruby, Perl, Java, and glibc docs. The same
  validator is now used by agentd's materialize-time check as defense-
  in-depth. Locale vars (`LANG`, `LC_ALL`, `TZ`) are intentionally NOT
  blocked — they don't execute code and users legitimately set them.

- **G35 — `/account/recover` per-route rate limit (High).** The
  recovery endpoint at `POST /api/v1/account/recover` was mounted on
  the root router behind only the global 100/min/IP rate limiter. While
  the recovery key is 128-bit random (brute-force is mathematically
  infeasible), the endpoint does Argon2id work to re-derive the DEK
  under the new password, making it a CPU-exhaustion DoS target. The
  new `PerRouteRateLimitMiddleware` (separate from the global
  `RateLimitMiddleware`) applies a stricter per-route limit (default
  20 tokens/burst 5, from the previously-dead-code `authRatePerMinute`
  /`authRateBurst` constants) using per-route bucket isolation
  (`<path>:<identity>` key) so a user hitting `/recover` cannot deplete
  the budget for other routes. The middleware is generic — future
  endpoints (e.g. G41 `/secrets/:id/reveal`) can be added to the same
  routes map.

- **G25 — Secret `value` field no longer logged (High).** The request
  logging middleware (`api/internal/middleware/logging.go`) masked
  sensitive JSON fields by name (`password`, `token`, `secret`, `key`,
  `apiKey`, `credit_card`) but NOT `value` — the field name used by
  the secrets API to carry the plaintext credential on
  `POST /api/v1/secrets` and `PUT /api/v1/secrets/:id`. A request to
  create a secret logged the plaintext API key in the application log,
  visible to anyone with log access. Two-layer fix: (1) added `value`
  to the default `SensitiveFields` list (defense in depth — catches
  any logged JSON with a `value` field, even on paths not in the skip
  list); (2) added `SkipPathPrefixes` to `LoggingConfig` and configured
  the default with the credential-bearing paths (`/api/v1/secrets`,
  `/api/v1/account`, `/api/v1/auth`, `/api/v1/admin/provider-credentials`)
  so bodies on those paths are never logged at all. Either layer alone
  prevents the leak.

- **G36 — Workspace secrets cleaned on deletion (High).** The
  workspace controller's `handleTerminating`
  (`controller/internal/workspace/phase_terminating.go`) deleted the
  pod, PVC, and `workspace-pw-*` Secret but NOT `workspace-creds-*`,
  which persisted indefinitely after workspace deletion. The existing
  `cleanupFailedWorkspaceSecrets` primitive (already used for the
  Failed-phase path in `recovery.go`) knows how to delete both
  `workspace-creds-*` and `workspace-pw-*`; this PR wires it into the
  graceful-termination path too. Best-effort (failures logged, not
  propagated — the workspace is already being torn down and the
  finalizer must still release). `handleDeletion` (the CRD-deletion
  entry point) inherits the fix automatically because it calls
  `handleTerminating`.

- **G28 — Workspace bind handler reclassified as Accepted (was High/Open).**
  The threat-model row originally flagged "PUT /workspaces/:id/bindings
  returns 204 but K8s Secret is never created." Epic 35 (secretless
  injection) removed the durable K8s Secret path entirely; the
  architecture now persists bindings to PostgreSQL and the init
  container fetches them via `/internal/v1/pod-bootstrap` at boot. The
  live HTTP push to running pods is best-effort; `ErrNoRunningPod` is
  an accepted, documented transient state. The "no-op for first-time
  delivery" is the intended behavior in the new architecture. Added
  `TestSecretService_G28_BindingsSurviveNoPodState` to lock the
  persistence invariant — bindings survive the no-pod window and are
  visible to the bootstrap read path (`GetBindings`) when the pod
  eventually boots.

### Threat model reconciliation

A fresh audit of the 50 gaps in
`design/stories/epic-17-security-review/THREAT-MODEL.md` against the
current code found 6 rows whose status no longer matched reality. This
entry reconciles the threat model without changing any production code.

- **G29 — Path-traversal `mount_path` accepted by API → 🟢 Fixed (was Medium/Open).**
  The threat-model row claimed `POST /api/v1/secrets` accepts
  `mount_path = "../../etc/passwd"`. `validateMountPath` was added at
  `pkg/secrets/secret_service.go:582` (Bug 13 in worklog 0085); it is
  called from line 563 BEFORE secret creation. Stale row corrected.
- **G45 — Legacy `source /sandbox-cfg/env` in entrypoint → 🟢 Fixed (was Low/Open).**
  US-35.7 moved the env-secret source path to `/sandbox-runtime/secrets-env`.
  The legacy `/sandbox-cfg/env` source no longer exists in
  `entrypoint-opencode.sh`. Stale row corrected.
- **G50 — Decrypt operations not audited → 🟢 Fixed (was Medium/Open).**
  The threat-model row claimed `NewAuditedProvider` had zero call sites.
  US-50.12 wired it at three production sites in `api/internal/app/app.go`:
  `app.go:408` (providerCredsProv), `app.go:409` (orgCredsProv),
  `app.go:624` (apiKeyProv). Every Decrypt on those providers now logs
  to `secret_audit_log`. Stale row corrected.
- **G4 — No mTLS between API and sandbox pods → 🟡 Accepted (was Medium/Open).**
  Real gap, but the fix requires either a service mesh (Linkerd/Istio)
  or per-workspace certificate provisioning — both substantial
  infrastructure additions outside the scope of threat-model-gap fixes.
  Compensating controls: NetworkPolicy default-deny, RFC1918/CGNAT
  egress filter, explicit header allowlist (G34 fix), per-request
  basic-auth rotation. Operator runbook: deploy Linkerd or Istio in
  `inject` mode on the LLMSafeSpaces namespace to close this gap
  without code changes.
- **G30 — Egress NetPol allows external DNS resolvers → 🟡 Accepted (was Medium/Open).**
  Real gap; standard Kubernetes `NetworkPolicy` cannot restrict DNS by
  destination domain. Closing requires Cilium FQDN policies, Calico
  `GlobalNetworkPolicy`, or a custom filtering resolver — operator
  infrastructure decisions. Compensating controls: workspace pods use
  cluster DNS by default; egress allowlist blocks RFC1918/CGNAT; DNS
  exfil bandwidth is naturally limited.
- **G40 — Agentd user port (4097) has no application-layer auth → 🟡 Accepted (was Medium/Open).**
  Real defense-in-depth gap; the trust boundary is the NetworkPolicy
  (`workspace-network-policy.yaml`) — only API server pods can reach
  workspace pods on port 4097. Adding `requireBearerToken` at the
  application layer is defense-in-depth that the existing controls
  make redundant for the documented deployment topologies.

Threat model counts: 26 Fixed / 16 Open / 8 Accepted →
**38 Fixed / 0 Open / 12 Accepted** (50 total). All gaps resolved.

All 50 gaps are resolved: 38 Fixed, 12 Accepted, 0 Open.

- **G6/G41 — `/secrets/:id/reveal` per-route rate limit (Medium).**
  The reveal endpoint at `POST /api/v1/secrets/:id/reveal` accepts
  the user's password as input to re-authenticate before decrypting.
  Without a per-endpoint cap, a single IP could attempt 100 password
  guesses per minute against the global limiter. The route is now in
  `DefaultRouterConfig.PerRouteRateLimitConfig.Routes` at 5/min + burst
  5 — matches the legitimate-user pattern (re-reveal several secrets in
  quick succession) while making brute-force impractical. Closes both
  G6 and G41 (duplicate rows for the same gap). Regression:
  `TestRouter_G41_RevealSecretRateLimited`.

- **G21 — `/sandbox-cfg/password` mode 0600 (Medium).** The init
  container's `cp /mnt/secrets/password/password /sandbox-cfg/password`
  preserved the K8s Secret's `defaultMode: 420` (0644), leaving the
  opencode basic-auth password world-readable in the pod filesystem.
  Replaced with `install -m 0600` so the mode is set atomically with
  the copy. Regression: the existing `TestE2E_Reconcile_*` test now
  asserts the `install -m 0600` line in the rendered credScript.

- **G42 — SSE connection tracking prunes stale entries (Medium).** The
  `sseConnCounts` global map grew monotonically — every distinct
  client IP that ever attempted a connection left a permanent entry.
  `sseConnAllowed` now opportunistically prunes expired entries on
  every call (O(N) sweep, N bounded by per-IP rate limit). Regression:
  `TestSSEConnAllowed_G42_PrunesStaleEntries`.

- **G44 — Pod-level RunAsNonRoot (Low).** `buildPodSecurityContext`
  set RunAsUser/RunAsGroup/FSGroup/SeccompProfile but not
  RunAsNonRoot. Every container today sets it explicitly at the
  container level, but a future sidecar without its own
  SecurityContext would inherit the pod default (nil) and could run
  as root. Added `RunAsNonRoot: &true` at the pod level — the kubelet
  enforces it by refusing to start any container resolving to UID 0.
  Regression: `TestG44_PodSecurityContextHasRunAsNonRoot`.

- **G46 — Silent password file read failure now fatal (Low).**
  `readAgentPassword` previously logged a Warn on file-read error and
  returned an empty string. The workspace would start silently non-
  functional — opencode without auth, every proxy request fails basic-
  auth. Now logs at Error and calls `os.Exit(1)` so the pod enters
  CrashLoopBackOff, surfacing the failure as a pod-level signal.
  Regression: `TestReadAgentPassword_HappyPath` (error path uses
  os.Exit, documented as not unit-testable without subprocess exec).

- **G47 — Inference relay secret no longer exposed as CLI arg (Low).**
  The Helm chart's plaintext fallback
  `--inference-relay-secret={{ .Values.inferenceRelaySecret }}`
  rendered the secret into the controller's container args, visible
  in `kubectl get pod -o yaml` and audit logs. Removed the fallback;
  operators who set `inferenceRelaySecret` without configuring
  `externalSecret.create` or `externalSecret.existingSecret` now get
  a `helm template`-time error with an actionable remediation message.
  Regression: `TestControllerArgs_G47_NoPlaintextRelaySecretFallback`
  (fail-fast) and `TestControllerArgs_G47_EnvVarPathStillWorks`
  (legitimate path).

## [0.3.0] - 2026-07-11

Network hardening sweep + KMS-backed master KEK foundation + Go security bump.

### Security

- **G34 — proxy header allowlist (Critical).** The workspace reverse proxy
  previously forwarded every client request header (Cookie, Origin, Referer,
  X-Forwarded-*, arbitrary custom headers) verbatim into the tenant pod. Now
  uses an explicit allowlist (`Content-Type`, `Accept`, `X-Request-ID`) and
  strips RFC 7230 hop-by-hop headers in both directions. `Accept-Encoding` is
  deliberately not forwarded — Go's http.Transport handles gzip transparently.
  ([#513](https://github.com/lenaxia/LLMSafeSpaces/pull/513))

- **G39 — terminal WebSocket Origin check (High).** The terminal WebSocket
  upgrader accepted any Origin (`CheckOrigin: return true`), enabling
  cross-site WebSocket hijacking from a malicious page in a browser holding
  the user's session ticket. Now defaults to same-origin only, with an
  operator-controlled allowlist (`terminal.allowedOrigins` Helm value).
  Removed the dead `WebSocketSecurityMiddleware` and
  `RouterConfig.AllowedWebSocketOrigins` plumbing — the gorilla `Upgrader`
  is now the single enforcement point.
  ([#515](https://github.com/lenaxia/LLMSafeSpaces/pull/515))

- **CORS hardening.** `security.allowedOrigins=["*"]` combined with
  `security.allowCredentials=true` is now rejected at config load with an
  actionable error. The combo is forbidden by the CORS spec (Fetch §3.2.1)
  because it would let any website read authenticated responses from this API
  in a victim's browser. Browsers reject the combo client-side; we now also
  fail closed at boot.
  ([#516](https://github.com/lenaxia/LLMSafeSpaces/pull/516))

- **NetworkPolicy CGNAT drift (chart/controller parity).** The chart-side
  default `blockedEgressCIDRs` was missing `100.64.0.0/10` (CGNAT),
  `127.0.0.0/8` (loopback), and `224.0.0.0/4` (multicast) that the
  controller-side list already had. The CGNAT gap specifically affected
  managed Kubernetes offerings (AKS default VNet, some EKS configs, k3s
  default flannel) where `100.64/10` is the pod CIDR — workspace pods on
  such clusters could reach internal pods/services in the CGNAT range,
  defeating cross-tenant isolation.
  ([#517](https://github.com/lenaxia/LLMSafeSpaces/pull/517))

- **runtimeClass webhook admin-gate (S51.2 closure).** The Workspace CRD's
  `spec.runtimeClass` field (Epic 51 S51.1, used for per-workspace gVisor
  opt-out) was documented as "admin-gated, not tenant-selectable" but the
  webhook enforcement was deferred to S51.2. Without it, any user with
  workspace create/update RBAC could set `spec.runtimeClass="runc"` to
  escape gVisor via direct kubectl. The workspace validating webhook now
  rejects `spec.runtimeClass` unless the object carries the annotation
  `llmsafespaces.dev/allow-runtime-class-override: "true"`, applied via
  cluster-admin RBAC.
  ([#518](https://github.com/lenaxia/LLMSafeSpaces/pull/518))

- **JWT iss/aud claims.** JWTs now carry explicit `iss` and `aud` claims,
  minted from `auth.jwtIssuer` / `auth.jwtAudience` (default
  `"llmsafespaces"`), and validated on every parse. Pre-fix tokens carried
  only `sub/jti/exp/iat`, so any service sharing the same HMAC secret could
  mint accepted tokens. Pre-fix tokens are rejected after this change; tokens
  are short-lived (24h default) so rotation is fast.
  ([#519](https://github.com/lenaxia/LLMSafeSpaces/pull/519))

- **Epic 57 US-57.1 — CompositeProvider + prefix-aware local providers
  (foundation for KMS-backed master KEK).** The first of three PRs closing
  the largest unbuilt gap in the threat model: API-pod RCE → permanent KEK
  exfiltration for offline DB decrypt. This PR lands the dispatch mechanism
  (`CompositeProvider` with prefix-sniffing ciphertext routing) and the
  prefix-aware local providers (`lkms:v1:` prefix on new writes, legacy
  un-prefixed blobs still decrypt via fallback). Subsequent PRs add AWS KMS
  and GCP KMS providers and the `migrate-kek` CLI.
  ([#510](https://github.com/lenaxia/LLMSafeSpaces/pull/510) design,
  [#511](https://github.com/lenaxia/LLMSafeSpaces/pull/511) composite,
  [#512](https://github.com/lenaxia/LLMSafeSpaces/pull/512) AWS KMS provider + Go 1.25.12 bump)

### Infrastructure / Tooling

- **Go 1.25.12.** Bumped from 1.25.11 to fix `GO-2026-5856`
  (Encrypted Client Hello privacy leak in `crypto/tls`).
  ([#512](https://github.com/lenaxia/LLMSafeSpaces/pull/512))

- **Supply chain hardening.** Release images are now cosign-signed
  (keyless OIDC, Rekor transparency log). Trivy image scanning runs
  on every built OCI image. Renovate `docker:pinDigests` opens PRs to
  pin Dockerfile FROM lines to immutable digests.
  ([#534](https://github.com/lenaxia/LLMSafeSpaces/pull/534))

- **Documentation site.** New MkDocs Material site at
  https://lenaxia.github.io/LLMSafeSpaces/ — 32 pages across 7
  sections (Getting Started, Operator Guide, Architecture, API
  Reference, Contributing, Reference). Docs-maintenance runbook
  documents content inventory, drift triggers, and procedures.
  ([#527](https://github.com/lenaxia/LLMSafeSpaces/pull/527),
  [#529](https://github.com/lenaxia/LLMSafeSpaces/pull/529),
  [#530](https://github.com/lenaxia/LLMSafeSpaces/pull/530))

- **Chart path cleanup.** `charts/llmsafespaces/` → top-level `/helm`.
  Zero impact on consumers (chart registry URL unchanged).
  ([#526](https://github.com/lenaxia/LLMSafeSpaces/pull/526))

- **New chart values:** `terminal.allowedOrigins`, `auth.jwtIssuer`,
  `auth.jwtAudience`. See the security entries above for usage.

- **Helm chart NetworkPolicy default** now includes the full
  controller-side private-or-internal CIDR set (CGNAT/loopback/multicast),
  not just RFC1918 + link-local.

## [0.2.2] - 2026-07-07

## [0.2.1] - 2026-07-06

## [0.2.0] - 2026-07-06

## [0.1.0] - 2026-07-04

[0.39.0]: https://github.com/lenaxia/LLMSafeSpaces/compare/v0.38.1...v0.39.0
[0.14.2]: https://github.com/lenaxia/LLMSafeSpaces/compare/v0.14.1...v0.14.2
[0.14.1]: https://github.com/lenaxia/LLMSafeSpaces/compare/v0.14.0...v0.14.1
[0.5.1]: https://github.com/lenaxia/LLMSafeSpaces/compare/v0.5.0...v0.5.1
[0.5.0]: https://github.com/lenaxia/LLMSafeSpaces/compare/v0.4.5...v0.5.0
[0.4.5]: https://github.com/lenaxia/LLMSafeSpaces/compare/v0.4.4...v0.4.5
[0.4.4]: https://github.com/lenaxia/LLMSafeSpaces/compare/v0.4.3...v0.4.4
[0.4.3]: https://github.com/lenaxia/LLMSafeSpaces/compare/v0.4.2...v0.4.3
[0.4.2]: https://github.com/lenaxia/LLMSafeSpaces/compare/v0.4.1...v0.4.2
[0.4.1]: https://github.com/lenaxia/LLMSafeSpaces/compare/v0.4.0...v0.4.1
[0.4.0]: https://github.com/lenaxia/LLMSafeSpaces/compare/v0.3.0...v0.4.0
[0.3.0]: https://github.com/lenaxia/LLMSafeSpaces/compare/v0.2.2...v0.3.0
[0.2.2]: https://github.com/lenaxia/LLMSafeSpaces/compare/v0.2.1...v0.2.2
[0.2.1]: https://github.com/lenaxia/LLMSafeSpaces/compare/v0.2.0...v0.2.1
[0.2.0]: https://github.com/lenaxia/LLMSafeSpaces/compare/v0.1.0...v0.2.0
[0.1.0]: https://github.com/lenaxia/LLMSafeSpaces/releases/tag/v0.1.0
## Placeholder
## Placeholder
## Placeholder
## Placeholder

