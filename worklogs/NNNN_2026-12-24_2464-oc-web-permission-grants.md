# 2026-12-24 — opencode web-access permission grants: websearch/webfetch allow rules in the 2.x render (#2464)

Lane: issue #2464's opencode leg (the owner-reported "web search and web fetch seem to be DISABLED by default for pi and opencode in 2.4.5+/1.10+") · worktree `/workspace/wt-perm` · branch `fix/2464-oc-permission-grants` off origin/main @ fc022224f · 2026-12-24

## The charter

The pi leg shipped first (worklog 1468: `pkg/agent/pi/configwriter.go` `webAccessDefaultTools` — `+web_search`/`+fetch_content` in pi's defaultTools; pi has no permission system, nothing to gate). The opencode leg's charter: the 2.x render (`PermissionRulesV2`, `pkg/agent/opencode/permissiontiers.go`) covers only external_directory + shell actions; the directive was to append `{action:"websearch",resource:"*",effect:"allow"}` + `{action:"webfetch",resource:"*",effect:"allow"}` after the shell rules — and to verify the action names FIRST-HAND (the pinned binary's permission surface, not assumed) before rendering them.

## The first-hand verification (both pins probed)

- **Binary v2.5.1 (the current Dockerfile pin; the #2350 automated bump) and v2.4.5 (the owner-reported pin), both downloaded from the release channel the Dockerfile pins and probed:**
  - The websearch tool's execute OPENS with a permission assert carrying the TOOL NAME as the action: `s.assert({action:q0,resources:[f.query],save:["*"],metadata:f,...})` with `var q0="websearch"` (2.4.5 minifies it `Qg="websearch"` — same assert). The webfetch tool likewise: `w.assert({action:"webfetch",resources:[p],save:s3(p),...})` (input key `url`; a second `assertNotDenied` rides redirect targets).
  - The 2.x resolver's no-match fallback IS `{action:n,resource:"*",effect:"ask"}` (in both binaries), and the matcher is findLast over rules whose ACTION pattern matches the asserted action and whose resource pattern matches the resource.
  - Upstream's own web-access grant vocabulary is EXACTLY the charter's shapes: the binary's built-in subagent ruleset carries `{action:"webfetch",resource:"*",effect:"allow"},{action:"websearch",resource:"*",effect:"allow"}` verbatim; the legacy permission map's schema enumerates websearch/webfetch as plain ask/allow/deny keys (the in-tree capture `testdata/opencode-config.schema.json` PermissionConfig).
  - The live asks capture (`testdata/sse_events_2_4_5_asks_live.jsonl`) pins the permission.asked action=tool-name shape with `"read"`.
- **The LIVE boots (the integration harness, the mock provider driving the tool calls, both binaries):**
  - GRANTED render (the fix): the webfetch call RUNS end-to-end — the page comes back, no permission ask ever fires. GREEN at both pins.
  - GRANTLESS render (the pre-fix shape): the webfetch call ALSO runs end-to-end — no ask. **The charter's "2.x's default ask gates those tools" premise does NOT hold for the web TOOL asserts on these boots** — the engine's tool-assert default is allow. Re-derivation pinned (the grantless leg reddens loudly if a bump flips the default to ask — at which point the grants become load-bearing exactly as the charter derived).
  - WEBSEARCH: no permission ask in EITHER boot (granted or grantless). The REAL gate: the `websearch.provider` CONSENT FORM — `{"title":"Web Search","metadata":{"kind":"websearch.provider"},"fields":[{"key":"choice","description":"Allow OpenCode to search the web for up-to-date information?","options":[allow/choose/disable]}]}` — after which the tool part stays `"status":"running"` forever on a headless boot. THAT form is the owner's "web search seems disabled" mechanism, verified live at both pins. The permission grant does NOT skip it (live-probed with the grants present) — the consent form is a separate plane (the ask-lane wiring's cure: answer/reduce the form; the `allow` option registers the keyless providers Exa/Firecrawl/Parallel/Tavily/TinyFish). A bare `/api/websearch/providers` on an unconsented boot answers EMPTY.
  - The bare boot's permission vocabulary also confirmed the actions' ask/allow/deny effect enum and the `question`/`websearch`/`doom_loop` plain-action set (the legacy map's schema check in the binary).

## The deliverable

### `pkg/agent/opencode/permissiontiers.go` — the grants in the render

`PermissionRulesV2` appends, after the shell rules: `{action:"websearch",resource:"*",effect:"allow"}` and `{action:"webfetch",resource:"*",effect:"allow"}` (`webAccessGrantActionsV2`, render order websearch→webfetch). The grants' action patterns match ONLY their own action names (the matcher pattern-matches the rule's action against the asserted action), so they cannot interact with the external_directory or shell rules — appended last, they are the findLast winner only for websearch/webfetch asserts, and the credential-plane deny tier is untouched (a different action namespace). The doc comment carries the full first-hand record: the assert shapes, the upstream vocabulary, the LIVE VERDICTS block (the honest re-derivation — tool asserts default-allow; the consent form is the websearch gate), and the ordering-safety argument.

### `pkg/agent/opencode/permissiontiers_webgrants_test.go` — born-red pins (per #2416) and the floor-parity guard

Born-red record, FIRST-HAND both directions (the append loop neutered → run → restored): **3 of the 4 pins redden** against the pre-grant render — `TestPermissionRulesV2_WebGrantsRender`, `TestPermissionRulesV2_WebGrantsUnblockWebActions`, `TestConfigWriter_RendersWebAccessGrants` — and `TestPermissionRulesV2_WebGrantsDoNotWeakenTheFloor` PASSES by construction: it asserts floor-verdict parity between the pre-grant and granted renders plus grant-assert disjointness, neither of which depends on the grants being rendered — it is the credential-plane GUARD (it reds under a different mutation class: a grant that leaks across the action namespace or a floor verdict that drifts), not a born-red pin. Re-recorded here per the review round 0's docs-truth finding (the reviewer reproduced the mutation; this lane re-verified the same 3/4 first-hand):

- `TestPermissionRulesV2_WebGrantsRender` (RED pre-fix) — both grants present, resource `*`, effect allow, AFTER the last shell rule, as the final two rules (the append-last contract).
- `TestPermissionRulesV2_WebGrantsUnblockWebActions` (RED pre-fix) — the ported 2.x resolver (findLast, ask fallback): the grantless shape ASKS for websearch/webfetch asserts (the premise, pinned in the model), the granted shape ALLOWS, and every pre-existing rule survives byte-identical.
- `TestConfigWriter_RendersWebAccessGrants` (RED pre-fix) — the full writer path: the rendered agent-config's `permissions` array carries the grants AND the credential floor; grants after the shell rules.
- `TestPermissionRulesV2_WebGrantsDoNotWeakenTheFloor` (GUARD, green both sides) — the credential-plane parity: every deny-tier probe (etc/proc/ssh/secrets/git-credentials/rt/auth.json/#1777) resolves unchanged with the grants present; the grants match NO external_directory/shell/read assert (action-namespace disjointness).

### `pkg/agent/opencode/permissiontiers_integration_test.go` — the live legs (tag-gated, `OPENCODE_BINARY`)

- `TestPermissionTier_WebFetchGrantAvoidsTheAsk` — granted render → webfetch runs end-to-end, zero permission asks, the probe page returned.
- `TestPermissionTier_WebFetchGrantlessRunsUngated` — grantless render → also runs (the observed engine default; the re-derivation tripwire documented in the leg's comment).
- `TestPermissionTier_WebSearchGrantBootsTheTool` — granted render → zero permission-layer asks AND the websearch.provider consent form fires — the mechanism pin (if a bump removes the form, the defect mechanism changed and the pin must be re-derived).
- Supporting: `tierBootRulesV2` (explicit rules-array boot), `sessionPermissionRequestsV2`/`sessionFormsV2` (the 2.x pending-ask/form list reads), `webFetchProbe`/`webSearchProbe` (the one-call-per-turn provider queue).

## The evidence

- Binary strings + live boots at BOTH pins (the full record above); the three live legs GREEN at 2.4.5 AND 2.5.1 (the verdicts are byte-equal across the pins).
- Unit suite `./pkg/agent/opencode/` green; vet (incl. `-tags=integration`) + gofmt clean; the born-red red→green cycle demonstrated (3/4 red — the record above, re-verified first-hand at review r0's demand).
- Live legs after review r0's poller fix (the turnDone exit): the webfetch legs return in ~2s each (was the full 120s ctx burn per leg — the reviewer's wall-clock finding); the websearch leg's ~62s IS the pinned stall (the tool part holds "running" until the form settles — the mechanism under test, not poller dead time). Re-run green at 2.5.1 post-fix; the fix touches only the pollers' exit condition, so the 2.4.5 verdicts (byte-identical pre-fix) carry over.
- The #2480 G4 coverage-completeness repolint gate passed pre-commit (18 behaviors × 81 executed pins, lane-included).
- NOT run locally: the `-race` battery (the sandbox's 2G tmpfs cannot hold the race-instrumented build; CI runs it on the PR) and the agentd e2e lanes. `TestSupervisePiSubprocess_RepeatSignalExitsAtOnce` (cmd/workspace-agentd) fails on the CLEAN tree too (verified stashed) — pre-existing, unrelated (pi subprocess signals, not the opencode render). The PR's first CI run's `Origin plugin freeze pin` failure is likewise MAIN-CARRIED infra (the runner image has no Playwright chromium for ubuntu26.04-x64 — main's own heads fc022224 and bd28594f conclude failure on the same leg; verified via the runs list).

## The residual (honest scope note for the follow-up lane)

The websearch headless stall's cure is NOT a permission rule: the `websearch.provider` consent form (kind `websearch.provider` — a first-class ask kind alongside `question` in the 2.x ask surface) must be answered/reduced by the ask-lane wiring (the sessionstate fold already carries the form-list/reply machinery — `ask_v2.go`/`dialect_v2.go` `FormReplyPath`), or a websearch provider must be pre-registered so the tool's `default()` short-circuits the form (the config key `websearch: {provider}` sets the default; on an unconsented boot the provider registry answers empty, so the config route alone needs a registered provider id — consent-first). The grants remain the permission-plane truth: upstream's own vocabulary, load-bearing the moment the engine default or any later rule resolves a web action non-allow, and the ordering contract's guarantee that the platform, not ambient engine defaults, owns the web verdicts.

## Reviewability notes

- Why the grants if the boots default-allow? (a) The charter's shapes are upstream's OWN grant vocabulary — the render becomes self-describing about web access; (b) the 2.x resolver's ask fallback exists in the binary and the default is not a documented contract — the grants make the platform own the verdict under last-match-wins; (c) the grantless leg pins the observed default so any flip reddens loudly and the grants are already in place.
- Why not fix the consent form here? It is a different plane (the ask-lane wiring), a different consumer (the fold), and a different fix shape (answer/reduce or provider registration) — bundling it would couple two lanes' contracts; the mechanism pin + residual note hand it over precisely.
- The credential plane: pinned unchanged (parity test + the floor's deny verdicts identical with/without the grants).
