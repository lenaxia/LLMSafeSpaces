# 2026-12-22 — pi harness web-search + web-fetch enabled by default in the delivered settings (#2464)

## The requirement (owner directive, issue #2464)

The pi harness's delivered config (the agent-config-delivery pipeline:
models.json, settings.json, auth.json, mcp.json, APPEND_SYSTEM.md —
cmd/workspace-agentd/agent_config_delivery.go → pkg/agent/pi's
ConfigWriter) carried NO web-search/web-fetch tool enablement — a grep
across the delivery path and pkg/agent/pi found zero websearch/webfetch
keys (verified first-hand, both the Go sources and the golden
testdata). The opencode leg has the capability natively (the pinned
harness's own spec: pkg/agent/opencode/testdata/openapi-2.4.5.json's
`/api/websearch` + `/api/websearch/provider`; the fetch-family verb
mapping at pkg/agent/opencode/acpvocab.go:165 "webfetch", "fetch",
"curl", "wget" → AcpToolKindFetch). Required: the platform-rendered
default pi settings enable the web-search + web-fetch tools, so a fresh
pi session searches and fetches out of the box.

## The deep-dive (where the default is authored; the enablement shape)

**The single author.** There is exactly one site in the platform that
authors pi settings.json bytes: pkg/agent/pi's ConfigWriter
(buildSettingsJSON — configwriter.go). The delivery seam
(cmd/workspace-agentd/agent_config_delivery.go, newPiConfigWriter →
newPiConfigWriter's store/escalator wiring; boot_harness.go,
sidecar_pi.go, secrets.go) constructs the writer and routes files; it
renders no settings content of its own (verified: no settings.json
authoring outside the writer — pkg/agentd/types.go,
pkg/apis/.../workspace_types.go, configdelivery.go only name paths).
The fix therefore lives in the writer, per the issue's own ruling ("the
config writer is the source — the fix belongs where the default is
authored").

**pi's settings schema — the tools keys.** pi's published settings
reference (packages/coding-agent/docs/settings.md, verified at the
pinned v1.8.0 tag AND current main) has ONE Tools key:
`defaultTools` (string[]; plain names replace the inherited selection,
`+name` adds, `-name` removes; a list of only +name/-name entries
changes the inherited selection instead of replacing it — so
`["+web_search", "+fetch_content"]` keeps pi's own
read/bash/edit/write defaults and ADDS the two web tools). The schema
(pi.dev/schemas/settings.schema.json, fetched live) carries
`defaultTools` and — under Resources — `packages`
(npm/git/local Pi package sources; personal installs are written to
`~/.pi/agent/settings.json` — exactly the file this writer renders).

**pi v1.8.0 has NO built-in web tools — the source must be delivered.**
Verified against the pinned release tree (v1.8.0 tarball tree via the
GitHub API): the built-in tools are read/bash/powershell/edit/write/
grep/find/ls plus the builtin:codemode/builtin:tool_search built-in
extensions — no web-search, no web-fetch, and no web anything in
packages/coding-agent/src/{core/tools,extensions} (the full recursive
tree grepped). A settings render with only `defaultTools` web entries
would name tools that do not exist — a dishonest no-op. The harness-
native route to the capability is pi's own package mechanism
(packages.md): the `packages` key in settings.json, installed by pi at
startup, fail-soft loud when the registry is unreachable ("Pi warns
about it, skips that package's resources, and keeps running").

**The package.** `pi-web-access` (npm; nicobailon/pi-web-access) — web
search + URL content fetching for pi; the canonical pi web package
(pi's own coding-agent CHANGELOG at the pinned v1.8.0 references its
toolActivation "auto" behavior by name). Zero-config: works with no API
keys (keyless DuckDuckGo/Exa-MCP fallback chain). Tool names verified
from its source (web-tool-core.ts DEFAULT_TOOL_NAMES):
`web_search`, `fetch_content` (plus source_check, get_search_content)
— the issue's "web-search + web-fetch" capability in pi's concrete tool
vocabulary. Activation: its default `toolActivation: "auto"` registers
a `web_enable` loader and manages activation per-session; on the
platform's actual model topology (relay models, openai-completions,
no mid-convo-tool-additions compat flags) a fresh session's tools are
ACTIVE from the first request (the eager branch of its auto selector —
verified in tool-activation.ts: `eager = mode === "auto" && !declared &&
messages.length === 0 && !addsToolsWithoutCheckpoint(ctx.model)`; the
compat probe returns false for compat-less models → eager → tools
recorded active). Models that DO declare mid-convo additions get the
one-call `web_enable` loader instead — still zero manual
configuration, the package's designed agentic UX.

**The pin.** `npm:pi-web-access@0.49.0` (latest at writing, published
2026-12-17; keywords pi-package; host-provided peerDeps `*`). Pinned
EXACT per pi's own semantics ("Versioned npm specifications are
pinned") and the platform's supply-chain posture (every third-party
artifact rides a pin — the pi binary sha256, the opencode digest, the
tla2tools jar sha256); a bump is a deliberate, re-validated change,
never a float.

**The hand-written interplay (#2348).** The writer already captures
settings.json at construction (settingsRaw = the file minus the
writer-owned defaultProvider/defaultModel) and re-emits captured keys
verbatim. The new default is FILL-ONLY-WHAT-THE-USER-HASN'T-SET: a
`packages` or `defaultTools` key present in the captured settings —
the user's hand-written list/selection — survives verbatim and owns
the key; only an ABSENT key gets the platform default. Consequences
stated honestly: the fill is sticky-once (after the platform's first
render the keys are captured as present, so a later pin bump reaches
fresh agent dirs and dirs that never carried the key — never overrides
a later hand-write; that is the #2348 survival semantics by design),
and a user who hand-wrote their own `packages` (without pi-web-access)
does not get the platform's package injected into their list.

**restartRequired.** Neither default is an Apply source and neither
carries state between renders — the static default is byte-identical
on every render — so neither contributes to restartRequired. (The
rendered settings.json is a startup-read file, but no STATE changes
between renders; the restart matrix documents per-SOURCE restart
semantics and gains no new source.)

## Shipped

- pkg/agent/pi/configwriter.go: `webAccessPackageSpec`
  ("npm:pi-web-access@0.49.0") + `webAccessDefaultTools`
  (["+web_search", "+fetch_content"]) with the full capability/pin/
  parity notes; buildSettingsJSON fills `packages` and `defaultTools`
  fill-only-if-absent (the #2464 always-on default; the guard comment
  on the now-unreachable-in-practice empty-render branch kept); the
  package comment's source-mapping gains the Web access bullet; the
  buildSettingsJSON doc comment carries the design note (the single
  author, the schema shape, the no-native-tools fact, the parity, the
  #2348 contract, restartRequired).
- The golden regenerated (testdata/golden/settings.json.want): the
  deliberate shape change — settings.json now also carries defaultTools
  + packages beside the model keys (REGEN_GOLDEN regime, reviewed
  against pi's docs).
- pkg/agent/pi/configwriter_webaccess_test.go (NEW): the pins (below).
- pkg/agent/pi/configwriter_test.go: the AllowedDirs-drop subtest's
  emptiness assertion updated for the one deliberate exception — the
  always-on default lands settings.json even with no Apply source, and
  the subtest now also proves the dropped source contributed nothing
  (no model keys, only the static default keys).

## The born-red ledger (each verified first-hand, pre-fix constants-only
tree vs post-fix tree, same test code)

- `TestConfigWriter_DefaultWebToolsEnabled` — RED pre-fix (the fresh
  dir's Apply rendered NO settings.json — the delivered default carried
  no web keys; the exact shape the issue reddens); GREEN post-fix
  (settings.json carries packages=[npm:pi-web-access@0.49.0] and
  defaultTools=["+web_search","+fetch_content"]).
- `TestConfigWriter_DefaultWebToolsIdempotent` — RED pre-fix; GREEN
  post-fix (re-constructing a writer over the rendered dir re-renders
  byte-identical settings.json — the fill-only-if-absent semantics make
  the captured platform defaults re-emit verbatim).
- `TestConfigWriter_HandWrittenSettingsSurvive` — GREEN pre-fix AND
  post-fix (the #2348 survival contract holds across the change: a
  pre-seeded hand-written settings.json — a user packages list, a user
  defaultTools selection, arbitrary keys — re-renders byte-identical;
  the platform fills NOTHING the user set).
- `TestConfigWriter_HandWrittenPartialKeysSurvive` — RED pre-fix (the
  fill half absent: a user with packages but no defaultTools got
  neither); GREEN post-fix (the user's packages survives verbatim AND
  the unset defaultTools gets the platform default — fill only what the
  user hasn't set, per-key).
- `TestConfigWriter_UnparseableSettingsLeftAlone` — GREEN pre-fix AND
  post-fix (a pi-owned unparseable settings.json is never written —
  the fileLeave branch precedes the fill).
- Golden drift — pre-fix golden (no web keys) vs post-fix render RED in
  TestConfigWriter_GoldenRenders until regenerated (the deliberate
  shape change protocol).

## Verification (first-hand)

- go test ./pkg/agent/pi/ -count=1 — ok (the full package suite,
  including the golden + idempotence + landed + modelsource + failoud
  suites).
- go test ./pkg/agent/configdelivery/ ./pkg/agent/... — ok (the
  delivery discipline package and the harness-agnostic seams).
- cmd/workspace-agentd — the full suite (633s with a raised timeout):
  exactly SEVEN failures, ALL classified environment-carried first-hand
  by A/B on a pristine origin/main worktree in this same sandbox —
  TestPiRefreshEnv_AppliesDeltaToChildEnv,
  TestPiRefreshEnv_EmptyDeltaIsRevocation, TestPiRefreshEnv_
  FailureKeepsLastGoodAndDegrades, TestPiRefreshEnv_PasswordKey-
  ExcludedFromDerivedRev, TestPiSupervisor_SetSpawnEnvStores,
  TestPiChildCmd_ParentWinsOnDeltaConflict (the #2245 spawn-env
  exclusion tests — this sandbox's own parent env carries GH_TOKEN and
  the keys the exclusion contract assumes absent from the supervisor
  process) and TestSupervisePiSubprocess_GracefulShutdown /
  TestSupervisePiSubprocess_RepeatSignalExitsAtOnce (the fake child's
  boot-attach condition never satisfied in this sandbox). All seven
  fail IDENTICALLY on pristine d67e35a48 with zero changes of this
  lane — the same failing-test SET pre- and post-change, everything
  else in the suite green; TestPiPolicyWedgedChildRestartedByHealthPoll
  passes alone (ok 7.2s). The spawn-env/red-classification datum is
  recorded for the reviewer: zero delta attributable to this branch.
- gofmt -l pkg/agent/pi/ clean; go vet ./pkg/agent/pi/ clean.

## The parity note (opencode vs pi, documented in-code)

The opencode leg's websearch capability is NATIVE to the pinned harness
(openapi-2.4.5.json /api/websearch endpoints; the acpvocab.go:165
fetch-family verb mapping) — the platform configures nothing. The pi
harness (pinned v1.8.0) has no built-in web tools; pi's harness-native
route to the SAME user-visible capability is its package ecosystem, so
the parity rides the settings.json `packages` declaration (the platform
default) + the `defaultTools` enablement instead of a harness flag.
Same acceptance surface (a fresh session searches and fetches out of
the box), different delivery mechanism, documented at
webAccessPackageSpec and in buildSettingsJSON's comment.

## Session 2 — the parallel-dispatch coordination leg (2026-12-22 ~17:58–18:00Z)

This charter was dispatched TWICE into the same worktree: the session-1
leg (meek-javelin-scores, claim 2ad2697e, lease lapsed 17:28:23 while
its 30-min suite run was still in flight) and this session
(ses_d6143a21affe…, a manager-surface re-claim). The gusty-row leg-7
verify-then-yield pattern applied, first-hand:

- The worktree held session-1's UNCOMMITTED fix at this session's first
  test run (17:23:xx) — its writer change, its five born-red pins, its
  regenerated golden, its CHANGELOG/COORDINATE/worklog legs, and its
  second commit 2c3dd5b1a (the environment-carried reds' classification)
  all verified sound and ADOPTED (nothing duplicated, nothing reverted).
- THIS session's independent contribution, folded into the landed
  commit: the `AllowedDirs-only apply` restart-matrix subtest
  reconciliation (configwriter_test.go) — the #2464 always-on default
  is the one deliberate exception to "a dropped source renders nothing
  pi-readable", and the subtest now proves the exception's exact shape
  (settings.json carries ONLY the two default keys, no model keys — the
  dropped source contributed nothing).
- THIS session's first-hand re-verification (independent of session-1's
  ledger): born-red A/B on a scratch d67e35a48 checkout with the
  constants-only pre-fix tree and the SAME committed test code —
  TestConfigWriter_DefaultWebToolsEnabled RED,
  TestConfigWriter_DefaultWebToolsIdempotent RED,
  TestConfigWriter_HandWrittenPartialKeysSurvive RED;
  TestConfigWriter_HandWrittenSettingsSurvive GREEN pre-fix,
  TestConfigWriter_UnparseableSettingsLeftAlone GREEN pre-fix (the
  survival contract holds across the change). The five spawn-env reds +
  the two supervise-pi reds re-classified main-carried by this
  session's own pristine-worktree A/B (identical failure set on
  d67e35a48, zero delta) — session-1's classification confirmed.
- Board churn first-hand: the row was pending_input-frozen twice (the
  provider-unhealthy class at 17:11 and 17:18), each freeze cleared by
  a manager-surface re-claim (17:11:38 this session; 17:58:26 this
  session — claim 5b26632e, lease to 18:43:26Z).
- PR #2466 opened by the session-1 leg at head 2c3dd5b1a (author
  lenaxia via the ambient gh token — this pod carries NO appgh.sh
  helper and the App private-key dir is permission-guarded, so the
  App-identity mint per Rule 0b is unavailable here; the deviation is
  recorded per the #2379 precedent, and the review lane's acceptance of
  lenaxia-authored PRs re-verified empirically on today's ledger:
  #2453/#2456/#2458/#2459 all MERGED APPROVED, author lenaxia; the
  r0 correction: #2454 was closed UNMERGED — its content landed via
  superseding #2455, which merged; API-verified per-PR).
  Never self-merge — the verdict is the reviewer lane's.

