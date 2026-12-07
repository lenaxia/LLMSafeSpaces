# Third-harness readiness: fail-closed agentd, typed model catalog, ONE harness registry (#2222 gaps 1-3)

2026-12-07 · branch `feat/2222-third-harness-readiness` · task tsk-solvent-carousel-ambles
(the pi-opencode parity + third-harness architecture audit, azure-cathedral-sweeps)

## §1 The three blockers

Issue #2222's parity audit found the seams the pi work built still
fail OPEN where a third harness would land:

1. **agentd's harness branches failed open to opencode** —
   `reloadArmFor` (agent_reload.go:71) selected the opencode
   instance-dispose arm for ANY unknown harness value; the zombie
   sweep's `!harnessIsPi` armed its opencode-shaped store walk the
   same way; the boot constructors picked the opencode arms
   wholesale. A controller/agentd skew or a typo'd `AGENTD_HARNESS`
   got an opencode-shaped probe — the wrong-shape-probe class the
   seams exist to prevent.

2. **ModelClient.ListModels' interchange WAS the opencode /provider
   JSON** — the pi arm forged a sibling opencode document
   (pi/modelsclient.go's `interchangeCatalogJSON`) so the API's
   `opencodeProviderParser` could parse it: the same disease as
   pre-#2193 F1 one layer up. A third harness would have to parse or
   forge opencode's JSON.

3. **The harness enum was duplicated across 6+ sites** — two CRD
   yaml copies, the kubebuilder marker, v1's HarnessType constants,
   the API's `knownHarness`/`EnabledHarnesses` (which hardcoded pi),
   pkg/board's presence vocabulary. A third harness meant ~19
   existing-file edits, each a silent-drift opportunity.

## §2 The fixes

**Gap 1 — the typed fail-closed verdict, everywhere.**
`agent.UnknownHarnessError` (pkg/agent/errors.go, wrapping the
`ErrUnknownHarness` sentinel) is the shared refusal. The validated
resolver `agentdHarnessType` (harness_driver.go) checks the raw env
key against the registry; every arm-selection site refuses on it:

- `reloadArmFor` returns `(arm, error)`; the handler wires the
  `reloadArmUnknown` arm that answers 502 with the typed verdict and
  the statusz leg reports it unrouted (seam_routing.go).
- `harnessZombieSweepArmed` disarms on unknown (logged) — the
  opencode-shaped sweep never runs against an unknown harness.
- `newMaterializeBootChain` / `newRuntimeBootConfigWriter` /
  `newRelayInjectorKit` return the typed error (materialize exits 3;
  the serve paths refuse to serve; the injector never starts).
- `newCredentialStager` keeps its signature and returns a stager
  that answers the typed error — the opencode auth-store PUT never
  runs. The API's status-checker factory verdict is the same typed
  error now (was a plain fmt.Errorf).

Born-red pins: cmd/workspace-agentd/harness_failclosed_test.go.

**Gap 2 — the typed model catalog at the seam.**
`agent.ModelCatalog` (pkg/agent/modelcatalog.go) is the neutral
interchange (the #2193 ProviderEntry pattern one layer up):
`handlers.ModelClient.ListModels` answers `*agent.ModelCatalog`, the
opencode arm parses its /provider JSON INSIDE itself
(pkg/agent/opencode/provider_catalog.go — the parser moved from the
handlers, logic byte-identical), the pi arm renders the typed entries
directly (the JSON forging deleted), and the handler layer has
nothing left to parse — `ModelCatalogParser` is retired. Degraded
parity: an unparseable body wraps `agent.ErrModelCatalogUnparseable`
(GET serves the empty list, PUT skips validation — the pre-#2222
parse-error branches); an empty body yields a nil catalog (the
callers' no-catalog paths).

**Gap 3 — the ONE registry.**
`pkg/agent/harness_registry.go` is the declarative vocabulary
(`KnownHarnesses` / `HarnessTypeNames` / `IsKnownHarness`).
Derivations: v1's HarnessType constants derive from the AgentType
values; the API's `knownHarness`/`EnabledHarnesses`/error text are
registry-driven (the pi hardcode deleted); pkg/board's presence
vocabulary validates against `IsKnownHarness`. The CRD schema
GENERATES from the registry: repolint's harness-enum guard
(pkg/repolint/harness_enum_drift.go) fails the PR whose marker or
either CRD yaml enum drifts from the registry, and
`make sync-harness-enum` (`repolint -fix-harness-enum`) regenerates
all three sites (surgical line swaps — every other byte preserved;
the chart↔flux byte-identity contract survives).

## §3 The third-harness walkthrough (the acceptance)

A third harness lands as: **one registry entry** in
pkg/agent/harness_registry.go, **one new package** under pkg/agent/,
and **registration lines at the selection points** (the API arms in
app.go/models_client_factory/status_checker_factory, the agentd boot
arms in boot_harness.go, the reload arm). No other file's harness
vocabulary is touched — because no other file SPELLS one: the CRD
enum is regenerated (`make sync-harness-enum`), the presence
vocabulary and enabled-set read the registry, and the pre-registration
state is the typed fail-closed refusal everywhere (gap 1). Pinned at
each layer: pkg/agent/harness_registry_walkthrough_test.go (the
registry entry serves the vocabulary),
api/internal/services/workspace/harness_registry_walkthrough_test.go
(the enabled-set is registry-driven), and the agentd fail-closed
suite (the before state).

## §4 Verification

- `make fmt-check` clean; `go build ./...`, `go vet ./...` clean.
- Suites: pkg/agent (+opencode, +pi), api handlers/app/services
  workspace, pkg/board, pkg/apis, controller, pkg/repolint — all
  green.
- `go run ./cmd/repolint` green, including the new harness-enum
  guard ("opencode,pi matches pkg/agent's registry at all schema
  sites").
- Full cmd/workspace-agentd suite: the ONLY failures are
  TestSupervisePiSubprocess_{GracefulShutdown,RepeatSignalExitsAtOnce}
  — identical on origin/main in this environment (the tests bind
  127.0.0.1:4099, which this pod's own agentd holds; CI's namespace
  is clean). Not a regression of this PR: verified by running the
  same test at origin/main in a separate worktree.

## §5 Review round 1 (CHANGES_REQUESTED -> addressed)

The AI reviewer (senior-frontier-kicks) returned 6 findings; all fixed:

1. (major) Four `harnessIsPi`-keyed sites still failed open for
   non-pi values — the PR's "every arm-selection site" claim was
   false, and the zombie sweep's `t != pi` re-encoded the exact bug
   shape the fix indicts. Converted to POSITIVE registry keying:
   `seamClientWithPassword` returns a refusing `agent.SeamClient`
   (typed error on every verb, SeamArm "fail-closed:unknown-harness");
   `harnessZombieSweepArmed` arms only for `AgentTypeOpenCode`;
   `providerInterchangeEntries` returns the typed refusal; healthz
   serves no warn path. New pins: TestSeamClient_UnknownHarness_
   FailsClosed, TestHarnessZombieSweepArmed_PositiveKeying,
   TestProviderInterchangeEntries_UnknownHarness_FailsClosed.
2. (minor) readHarnessMarker's candidate scan could clobber an exact
   registry match — exact match returns immediately now.
3. (minor) The CRD guard hardcoded versions[0] — it now reads EVERY
   served version (per-version drift lines; a stale second version
   cannot hide; pinned).
4. (minor) The enabled-set walkthrough pin overstated — the header
   states the pin-strength limitation plainly.
5. (minor) SyncHarnessEnums hard-failed on an absent flux mirror —
   it now tolerates absence (the make target's flux-sync step
   recreates it; pinned).
6. (trivial) Stale ModelCatalogParser comment — fixed.

The walkthrough's touch list was corrected (the seam client, the
zombie sweep gate, the healthz warn path, and the interchange view
are registration points; the PR body now says so).

## §6 Review round 2 (CHANGES_REQUESTED -> addressed)

One finding (test-integrity), self-inflicted at r1's last step, plus
the CI Lint job's two gosec findings on the new file:

1. The r1-finding-5 pin `TestSyncHarnessEnums_ToleratesMissingMirror`
   asserted a malformed literal: `+"]")` (string value `]`) where the
   sibling assertion at line 253 carries `+"\"]")` (value `"]"`), so
   the needle `enum: ["opencode", "pi]` — missing the closing quote —
   cannot occur in any synced chart: born-red, `pkg/repolint` red at
   the r1 head, and the r1-finding-5 fix went unpinned. The one-
   character literal is restored; the pin is green now (full
   `pkg/repolint` suite re-run locally).
2. CI Lint (gosec G703, taint analysis) flagged the two rewrite
   helpers' `os.WriteFile` calls (`harness_enum_drift.go:413/:462`):
   the `path` parameter carries taint from `SyncHarnessEnums(root)`.
   The root is the repolint CLI's own root — the `-repo` flag / CWD
   auto-detect (cmd/repolint/main.go:60-71), the same operator-
   supplied working tree every repolint check reads — and each helper
   writes back the very file it read from that root. Suppressed with
   the repo's established function-level `//nolint:gosec // G703
   (taint via path)` convention (spawn_files_apply.go:208,
   redact_wrapper.go:49).

Verification at this head: `gofmt`/`goimports` clean, `go vet` clean,
`go build ./...` clean, `go test ./pkg/repolint/ -count=1` green.
