# Board model hierarchy — project/epic/story model refs with per-story override, harness-agnostic (issue #2307)

**Status:** design (2026-12-13). Story `tsk-junior-sequoia-thirsts` (design & scoping — gates every
implementation story on the epic), epic "Board model hierarchy — project/epic/story model refs
(#2307)", project `prj-heavy-jockey-verifies`. Requirement: issue
[#2307](https://github.com/lenaxia/llmsafespaces/issues/2307) — its rulings R1–R5 are owner
RECOMMENDATIONS for this doc to confirm or amend; §1 is that pass, deviation by deviation.
**Companions (compose, never contradict):** `design/0067_2026-10-15_task-board.md` (the board's
semantics of record), `design/0070_2026-10-26_board-file-crud.md` (payload-file discipline —
the `model` payload key rides it), `design/0073_2026-12-03_lease-ladder-v3.md` (the spawn/claim
machinery this feature's application points hang from), issue #2306 (the role-axis sibling —
see §1.6), #2258 (the caller-identity seam the creator snapshot rides), #2165 (the
HarnessABIService surface the claim-switch rides).
**Code anchors verified against `0d575da0d` (origin/main, 2026-12-13 — post-#2225).**

---

## 0. The problem, in one page

Board work runs on whatever model the spawned session happens to boot with: the workspace's
default (pi's `settings.json` default, opencode's own default). There is no way to say "this
epic's workers run on glm-5.3, but this one story runs on gpt-5.5" — the only levers are
per-workspace global, and the only live per-session surface is the user's chat UI
(`PUT /model`, `switch_model`). The board layer never selects a model, so a story pinned to a
strong model has no meaning, and a whole project of stories cannot be routed to a cheaper model
without touching every spawn.

Issue #2307 adds a three-level, harness-agnostic hierarchy:

```
story.model → epic.model → project.model → creator-session model (snapshot)
```

The requirement's load-bearing constraints:

- **Harness-agnostic by construction.** The board layer resolves an ABI-shaped
  `ModelRef{provider, id}` and hands it to the dispatch/application seams; every byte of
  harness-specific knowledge stays behind `pkg/agent/<harness>` / the agentd seam arms
  (Rule 12, containment before abstraction). The board never touches pi `settings.json`
  (spawn-bounded — `ErrModelPushSpawnBounded`, `pkg/agent/pi/modelsclient.go:66`) and never
  renders opencode's `/api/session/:id/model` wire itself.
- **Role-only personas stay role-only** (owner ruling 2026-10-29). `PersonaConfig` carries a
  role reference and nothing else; the model axis is orthogonal and lands NOWHERE near it
  (§10's guard pin makes the purity testable, not just reviewable).
- **Resolve at read/spawn, never denormalize** (the issue's R2) — the retroactive semantics the
  issue wants ("changing the epic's model retroactively applies to all stories under it that
  don't override") require it.
- **Every surface is test-pinned** — the board engine, REST routes, MCP tools, OpenAPI/TS SDK
  parity, `make repolint`. §9 maps every born-red acceptance pin from the issue to a concrete
  test location; §11 maps every file to exactly one implementation lane.

Five implementation stories build this (storage → resolution/validation → application →
surfaces → acceptance). This doc is their spec: exact files, DDL, signatures, edge cases, and
pin locations, so each lane is implementable by a fresh worker without further design input.

---

## 1. Rulings R1–R5 — confirmed or amended

### 1.1 R1 — snapshot, not live-follow — **CONFIRMED**, one refinement

`projects.creator_model_ref` is captured ONCE at project create, from the creator session's
model AT THAT MOMENT; later changes to the creator session's model never drift the project.
Live-follow is rejected for exactly the issue's reasons: deterministic resolution (R2's
read-time walk must not depend on an external mutable session row) and no retroactive drift.

**Refinement (the REST-created arm):** the creator session identity exists only on the AGENT
surface (pod-automation `board_create_project` — the #2258 caller-identity seam,
`board_automation_manager.go:64` `managerActor` stamps `Actor.SessionID`). The REST
`POST /api/v1/me/board/projects` surface has a human caller and NO session, so a
REST-created project stores `creator_model_ref = NULL`. NULL is honest absence, not a refusal:
resolution below `project` simply finds nothing and the dispatch carries no model key (the
workspace/harness default applies — identical to today's behavior). Reads render the null
snapshot as absent (`creator_model_ref` omitted). The agent-surface pin covers the
capture; a REST pin covers the null arm.

Caller-supplied snapshot values are REFUSED by construction: no DTO, payload schema, or wire
shape anywhere carries a `creatorModelRef`-class key (the anonymous REST DTO, the MCP wire body,
`board_payload_schema.go`'s op schemas), and the column has exactly ONE writer — the service's
internal capture in `CreateProject`. A payload that tries to smuggle the key is ignored by the
DTO binder (never bound) and rejected by the agentd strict-args/payload-schema gate where
applicable.

### 1.2 R2 — resolve at read/spawn, never denormalize — **CONFIRMED**

Nothing about the model chain is copied between rows. `tasks.model_ref` and
`epics.model_ref` store only their OWN level's override; the project level is a config KEY
(`board_project_config_overrides`), not a column; the creator snapshot is a project-row column
that nobody else mirrors. Every consumer — reads, spawn, claim re-entry — walks the chain fresh
through ONE pure helper (§3). Consequences, all intended:

- A retroactive `board_update_epic {model}` changes the effective model of every
  non-overriding story under the epic on the NEXT resolution (read/spawn), with no migration
  and no write fan-out.
- A per-story override always wins, whatever the levels above say.
- The project config key and the creator snapshot interact the same way: setting the key
  shadows the snapshot for every story in the project; removing the key (REPLACE semantics)
  re-exposes the snapshot.

### 1.3 R3 — validation at write, fallback at spawn — **CONFIRMED**, two refinements

**(a) Validation is catalog-read-conditional (the models-handler precedent).** A model ref set
at ANY level (story create/update, epic create/update, project config key) resolves against the
WORKSPACE's live model catalog at set time — the `ModelClient`/`ListModels` interchange
(`agent.ModelCatalog`, `pkg/agent/modelcatalog.go`; the pi arm `pkg/agent/pi/modelsclient.go`,
the opencode arm behind the same selection point), fetched through the board's own seam (§4).
Error classes:

- Catalog READABLE + unresolvable ref → `GuardInput` (400) refusal with a did-you-mean built
  from the catalog's close ids (the `suggestTop3` class, `pkg/board/store.go:228`
  `scopeCandidates`'s discipline — suggestions scoped to the workspace's own catalog, never
  another tenant's). The whole write refuses; nothing partial lands.
- Catalog READABLE + bare flat id ("glm-5.3") → normalized through the first-claiming provider
  (`resolveModelLocked`'s class, `pkg/agent/pi/configwriter.go:1182`; the handlers twin
  `resolveCatalogModel`, `api/internal/handlers/model_catalog.go:77`) and STORED QUALIFIED
  ("thekaocloud/glm-5.3") — qualified refs are preferred, and flat storage would push the
  ambiguity to every read.
- Catalog UNREADABLE (pod down, transport error, `ErrModelCatalogUnparseable`) → the write
  LANDS unvalidated with a WARN (optimistic persist — exactly the `PUT /model` precedent,
  `models_handler.go:274`–`287`: "never a 400 against a catalog we could not read"), and the
  spawn-time stale fallback (refinement b) is the net. This is a deliberate deviation from a
  naive reading of "must resolve at SET time": a board whose target pod is suspended must
  still be plannable offline; the persona-role precedent refuses because a role-blind
  DEPLOYMENT can never honor the ref, while an unreachable catalog is transient.

**(b) The stale marker is a read-edge stamp (the `archived_set_stale` class), and spawn is the
fallback authority.** A stored ref that has gone stale (provider removed, credential dropped)
is detected at RESOLUTION time — spawn/claim (authoritative: falls back to the workspace
default = dispatch carries NO model key, so the harness applies its own default — with a loud
WARN naming the stale ref and the story) and at READ time (advisory: `model_stale: true` on the
task read, computed via a 60s-TTL catalog cache — `modelCacheTTL`'s precedent — behind the same
seam; catalog unreadable ⇒ no stamp, the honest unknown, never a fabricated false). The marker
is NEVER STORED (a property of NOW vs the live catalog, like `assignee_busy`); one consult per
workspace per list call, TTL-cached.

### 1.4 R4 — application points — **CONFIRMED**, one amendment and the reviewer ruling

- **Spawn (CONFIRMED):** every session spawned for a story carries the resolved ref. The ride
  is the dispatch spec's new `model` key (§5.1) applied through the harness seam AFTER session
  create and BEFORE the charter prompt is delivered — opencode: `POST /api/session/:id/model`
  (the `opencodeActor` SwitchModel wire, `sessionstate_wiring.go:1180` — `providerID` key, the
  pinned ≥ 1.18.15 golden); pi: `set_model` over the bridge (`Adapter.SetSessionModel`,
  `pkg/agent/pi/adapter.go:455`, `cmdSetModel`, `pkg/agent/pi/transport.go:217`). NEVER
  `settings.json`/`PatchConfig` — `ErrModelPushSpawnBounded` is the typed verdict that surface
  returns, and §5.4's guard pin holds the line.
- **Claim (AMENDED — the existing-session surface is the re-entry arms, not a user
  claim verb):** this engine's claims are engine-minted and fresh-spawned (design 0067 ruling
  R9, `engine.go:669` `spawnAfter`); there is no "a session calls a tool to claim a story"
  surface, so the issue's "a session claiming an existing story" maps to the two arms where an
  EXISTING session re-enters a claim: the #1959 bounce re-dispatch (the ORIGINAL implementer
  session, `board_worker_comms.go:413` `newBoardRedispatcher`) and the pending_input resume
  (the same suspended worker's re-armed claim). Both arms apply the story's resolved model to
  the session BEFORE delivering the re-entry message: resolve → compare against the session's
  CURRENT model (the harness-agnostic dedicated MODEL read — `agent.Adapter.SessionModelRef`;
  see §2.3: opencode's 2.x ROW read deliberately leaves `Session.Model` nil, so the row read
  is NOT this seam's source — a generation-conditional field would deaden the no-op test
  exactly where the fleet is heading) →
  differing ⇒ `SwitchModelAction` over the API→agentd `Act` seam
  (`abiv1.ActionRequest_SwitchModel`; the wire the REST route at `proxy_actions.go:33`
  forwards) → same ⇒ a tested NO-OP (no action call). A switch FAILURE fails the re-entry
  loudly and falls back to the fresh-worker spawn arm (the bounce's existing fallback): the
  story's model is the contract — a silent model mismatch is the alternative R4 exists to
  kill. Fresh claims need no switch by construction: the session starts on the model (§5.1).
- **Reviewer sessions (CONFIRMED — the story's resolved model applies):** personas are
  role-only (the 2026-10-29 ruling), so the model axis has nothing to inherit from them; the
  in_review reviewer claim and the epic wrap-up reviewer spawn resolve the model chain EXACTLY
  like a worker claim — the reviewer for story S runs on S's resolved model (a reviewer
  reading glm-5.3's output on the same model keeps latency/cost/behavior class consistent;
  the alternative — reviewer-on-workspace-default — silently varies review quality with
  whatever the workspace default happens to be). Wrap-up rows are engine-minted tasks under
  the epic: they carry no story-level override, so they resolve epic → project → creator —
  the wrap-up reviewer inherits the epic's model. No special case exists anywhere.

### 1.5 R5 — reads show resolved + source — **CONFIRMED**

`board_read` and every listing surface each story's RESOLVED model with its SOURCE
(`story` | `epic` | `project` | `creator`) as a `{value, source}`-shaped derived field
(`resolvedModel: {id, provider, source}`, §7), beside the story's OWN stored override
(`model`, round-trip-consistent with the write payload key). Agents can see which level is
driving their model BEFORE claiming (the issue's stated consumer) and which level to override
to change it. Epics render their own chain (`epic` | `project` | `creator`); the project read
renders the creator snapshot; `board_get_config`'s project tier renders the `model` key with
the effective project default and its source (§7.3).

### 1.6 The #2306 R7 shared "resolved-config-with-source" helper — **RULED: shared contract, local chains**

The issue suggests one shared helper instead of two bespoke chains (model here, orchestrator
default role in #2306). This design rules: the MODEL chain lands as a PURE, board-local helper
(`pkg/board/model.go`, §3) whose SHAPE — walk a fixed precedence of level-owned values, return
`{value, source}`, never denormalize — is the shared contract #2306's role chain should
follow; a shared generic helper is deferred until #2306 lands, because the role axis resolves
across DIFFERENT stores (session flag → workspace → user setting → org default via
`role.ResolveEffective`) and the only genuinely common piece today is the {value, source}
render convention + the pure-function pattern. Two file-local chains that share a shape beat
one generic helper coupled to two storage worlds. #2306's design doc should cite this ruling
when it lands.

---

## 2. Storage schema

### 2.1 Columns (migration `000066_board_model_refs`)

Nullable text columns, storing the QUALIFIED `"provider/model"` string (the persisted-selection
form the workspace CRD's `defaultModel` uses — one encoding everywhere; the split is always on
the FIRST `/`, the `models_handler.go:253` convention: `"a/b/c"` = provider `a`, model `b/c`):

```sql
-- api/migrations/000066_board_model_refs.up.sql (+ helm/migrations/ mirror, byte-identical)
BEGIN;
ALTER TABLE public.tasks    ADD COLUMN IF NOT EXISTS model_ref text;         -- the story's OWN override
ALTER TABLE public.epics    ADD COLUMN IF NOT EXISTS model_ref text;         -- the epic's OWN override
ALTER TABLE public.projects ADD COLUMN IF NOT EXISTS creator_model_ref text; -- R1 snapshot (ONE writer: CreateProject)

-- The project-tier config key: relax board_project_config_overrides' key CHECK
-- (the 000042/000049/000056 grow-the-vocabulary discipline). board_config_defaults
-- (the USER tier) is deliberately UNTOUCHED — model is project-only, the
-- defaultWorkerSlots asymmetry mirrored (a user-tier model key has no level in the
-- chain to feed; the service refuses it and the physical floor matches).
ALTER TABLE public.board_project_config_overrides
    DROP CONSTRAINT IF EXISTS board_project_config_overrides_key_check;
ALTER TABLE public.board_project_config_overrides
    ADD CONSTRAINT board_project_config_overrides_key_check
    CHECK (key = ANY (ARRAY['reviewColumn'::text, 'autoAssignReviewer'::text,
                           'stagePersonas'::text, 'wrapUpReviewer'::text, 'model'::text]));
COMMIT;
```

Down migration: rebuild the constraint without `'model'`, then `DROP COLUMN` the three
columns (all three are nullable with no dependent objects — safe drops).

### 2.2 The project config key (`ConfigKeyModel`)

`pkg/board/config.go` grows the vocabulary exactly as its header prescribes ("grow = key
vocabulary + CHECK constraint migration"):

```go
ConfigKeyModel = "model"          // wire key, camelCase family
ModelRefMax    = 256              // cap on the stored text (PersonaRoleIDMax's discipline)
```

- `BoardConfigOverride.Model *string` — nil inherits; set replaces. Value: the qualified
  ref string. `null` is rejected (`ValidateBoardConfigKey`'s existing rule: an unset key is
  ABSENT, never null).
- `BoardConfig.Model *string` — the effective key on the wire; nil when unset at every
  project-visible tier (there IS no user/code default for model — the chain's next level is
  the creator snapshot, a ROW fact, not a config default; `buildBoardConfigView` renders the
  effective project default = override-or-snapshot, see §7.3).
- `SetUserBoardConfig` REFUSES the key (GuardInput, the exact `defaultWorkerSlots` mirror
  wording — "model is a project-level key: set it in the project's board config
  (board_set_config tier=project); the user tier has no model level in the resolution chain
  story.model → epic.model → project.model → creator-snapshot").
- `ValidateBoardConfigKey("model", raw)`: must be a non-empty string; no leading/trailing
  whitespace; ≤ `ModelRefMax`; must contain the provider/model split OR be a bare flat id
  (flat is admitted at the schema level — the catalog-dependent qualification is the service
  belt's job, §4, because the schema validator is pure).

### 2.3 The creator snapshot

Written by `Service.CreateProject` alone, via a NEW optional seam (the `RoleDirectory`
pattern, config.go:160):

```go
// pkg/board/model.go
// SessionModelReader resolves one live session's current model (the
// authority snapshot). nil seam, empty session, or an unreadable session
// ⇒ nil (the honest-absence posture: REST-created projects, cold pods).
type SessionModelReader func(ctx context.Context, workspaceID, sessionID string) *ModelRef
// installed: board.WithSessionModelReader(r)  (Service option, nil-inert)
```

Capture rule: `actor.SessionID != "" && actor.WorkspaceID != "" && reader != nil` ⇒
`creator_model_ref = qualified( reader(...) )` (a session whose model is a BARE flat id
stores flat — the catalog may be unreachable at capture; qualification then happens at
resolution, §3). Everything else ⇒ NULL. The reader's app concrete (§5.2 has its sibling):
the harness-agnostic dedicated MODEL read — a new `agent.Adapter.SessionModelRef(ctx, userID,
workspaceID, sessionID) (*session.ModelRef, error)` arm (the HarnessRouter's per-workspace
dispatch; the opencode arm is `Client.SessionModelRef`, `pkg/agent/opencode/loopback.go:765` —
the read that resolves the model on BOTH generations via its own `isV2Server` dispatch; the
2.x ROW read deliberately leaves `Session.Model` nil, `sessionFromInfoV2`'s anti-fabrication
posture, which is exactly why the row read must not be this seam's source; the pi arm is
the `get_state` fold its GetSession already carries (`sessionFromState`,
`pkg/agent/pi/adapter.go:757`–`762` — the LIVE current-model read; the sessionfile fold
at `adapter.go:140` — the #2227 note — is **ListSessions**' zero-attach source, NOT this
seam's: the dedicated arm wants the live truth, and a pi-down read is an ERROR surfacing
§5.2's failure arm, never a silent nil) → `*session.ModelRef` →
`board.ModelRef` (a field-copy of the `{ID, Provider}` pair — the same shape
`modelRefFromABI` carries, `proxy_sessions_act.go:118`).

`ProjectInput` gains NO creator field — the snapshot is never an input.

### 2.4 Row shapes (`pkg/board/rows.go`, `pkg/board/store.go`)

```go
// Task (rows.go) — net-new wire fields; camelCase is the #2047 net-new precedent
// (waitOn/waitReason/assigneeQuietSeconds), the stored column renders as `model`:
Model         string         `json:"model,omitempty"`          // the story's OWN override (stored model_ref)
ResolvedModel *ResolvedModel `json:"resolvedModel,omitempty"`  // DERIVED (read edge): {id, provider, source}
ModelStale    bool           `json:"model_stale,omitempty"`    // DERIVED (read edge, §6): live-catalog miss

// Epic (rows.go)
Model         string         `json:"model,omitempty"`
ResolvedModel *ResolvedModel `json:"resolvedModel,omitempty"`  // source: epic|project|creator

// Project (rows.go) — snake_case row-shape family (short_id, worker_slots, …)
CreatorModelRef string `json:"creator_model_ref,omitempty"`    // the R1 snapshot, rendered for visibility

// store.go — the three column lists grow (positional scan order, same file):
taskColumns    += ", model_ref"          → scanTask decodes into Task.Model
epicColumns    += ", model_ref"          → scanEpic decodes into Epic.Model
projectColumns += ", creator_model_ref"  → scanProject decodes into Project.CreatorModelRef
```

`service.go`'s `INSERT INTO tasks …` (service.go:1092), `plan.go:195`, `wrapup.go:331` and the
`INSERT INTO epics`/`projects` sites gain the new columns with `$n` args (COALESCE-free: NULL
is a legal value); the UPDATE sites (`UpdateTask`, `UpdateEpic`) grow `model_ref=$n` arms
(replace-if-present, the tags discipline: an explicit empty string CLEARS the override —
absent key keeps it; NULL never rides the write).

Wire write field: `TaskInput.Model *string` / `EpicInput.Model *string` (nil = untouched,
`""` = clear, value = set). `board.go`'s `TaskInput`/`EpicInput` structs and every DTO mirror
(§7) gain `model`.

---

## 3. The resolution chain

One pure helper, board-local (the §1.6 ruling) — `pkg/board/model.go`:

```go
type ModelRef struct {          // the ABI-shaped currency (abiv1.ModelRef's JSON shape)
    ID       string `json:"id"`
    Provider string `json:"provider,omitempty"`
}

type ResolvedModel struct {
    Model  ModelRef `json:"model"`
    Source string   `json:"source"`   // story | epic | project | creator
}

const (
    ModelSourceStory   = "story"
    ModelSourceEpic    = "epic"
    ModelSourceProject = "project"
    ModelSourceCreator = "creator"
)

// resolveModelRef walks the chain over the four LEVEL-OWNED raw values.
// PURE: no I/O, no service deps — pinnable without a DB (§9's chain pins).
// First non-empty wins; all-empty ⇒ nil (the honest-absence arm: the
// dispatch then carries no model key — the workspace default).
func resolveModelRef(taskModel, epicModel, projectModel, creatorRef *string) *ResolvedModel
```

Parsing/normalization (same file): `parseModelRef(s string) (ModelRef, bool)` — trims, splits
on the FIRST `/` (provider may be empty ⇒ bare), enforces `ModelRefMax`; `qualifyModelRef(ref,
catalog) (ModelRef, bool)` — a bare id resolves against the first-claiming provider (catalog
order), a qualified ref passes through on catalog hit.

Service surface (the only callers; resolution NEVER happens in handlers/agentd):

```go
// ResolveTaskModel: the task's epic + project config + creator snapshot walk.
// Used by decorateTask (reads) and claimModelFor (spawn/claim re-entry).
func (s *Service) ResolveTaskModel(ctx context.Context, t *Task) *ResolvedModel

// ResolveEpicModel: epic → project config → creator (epic reads + wrap-up rows).
func (s *Service) ResolveEpicModel(ctx context.Context, e *Epic) *ResolvedModel

// claimModelFor: spawnAfter's attach — resolves and stores the ABI-shaped ref
// on the Claim (like spawnAfter's persona attach, engine.go:700).
func (s *Service) claimModelFor(ctx context.Context, claim *Claim) *ModelRef
```

`Claim` (rows.go) gains `Model *ModelRef` + `ModelSource string` — nil = byte-identical
dispatch (the `Persona` nullability discipline: a model-less claim renders today's spec
byte-for-byte; a stale-fallback claim also lands here as nil + a warn, §6).

Load discipline: `ResolveTaskModel` resolves the task's epic row (`store.resolveEpic`) and
project (config override decode + `resolveProject` for the creator snapshot). List calls
(`ListTasks`, `board_list`) batch: one project + one config decode + one creator read per
list, one epic resolve per DISTINCT epic — the r2 N+1 fix's pattern (reads.go:71).

---

## 4. Write-time validation

The seam (board-local, the `RoleDirectory` pattern — `pkg/board` stays import-clean of
`pkg/agent`):

```go
// pkg/board/model.go
// ModelCatalogSource resolves the workspace's harness-agnostic model catalog
// (the ModelClient/agent.ModelCatalog interchange, projected to the neutral
// entries the board needs). nil seam ⇒ role-blind posture: model-bearing writes
// REFUSE (this deployment can never validate a ref), like validatePersonaRoleRefs.
type ModelCatalogSource interface {
    WorkspaceModelCatalog(ctx context.Context, workspaceID string) ([]ModelCatalogEntry, error)
}
type ModelCatalogEntry struct { Provider, ID string }
// installed: board.WithModelCatalogSource(src)
```

App concrete (`api/internal/app`): adapts the SAME `ModelClient` selection point the models
handler uses (`models_client_factory.go`) — `ListModels(ctx, userID, workspaceID)` →
`agent.ModelCatalog` → `[]ModelCatalogEntry` (userID = the project owner; the board service
passes `p.UserID`, never the acting worker's, so a delegated manager's catalog equals the
owner's).

Service belt — `validateModelRef(ctx, workspaceID, raw string) (string, error)`, called by
`CreateTask`/`UpdateTask`/`CreateEpic`/`UpdateEpic` (story/epic levels) and
`SetProjectBoardConfig` (the key) BEFORE any write:

1. Parse (§3). Malformed ⇒ GuardInput, naming the level and the expected form
   ("provider/model qualified preferred; bare ids normalize via the workspace catalog").
2. Fetch the catalog through the seam. nil seam + a model-bearing payload ⇒ GuardInput (the
   role-refs refusal wording, adapted).
3. Catalog error (transport/unparseable — the degraded verdicts) ⇒ the write LANDS with the
   parsed value verbatim + WARN "board: model ref stored unvalidated — workspace catalog
   unreadable" (optimistic persist, §1.3a).
4. Catalog readable: qualified hit ⇒ store qualified; qualified MISS ⇒ GuardInput with
   did-you-mean (`closestModelRefs(ref, catalog, 3)` — Levenshtein-lite over provider/id,
   the `suggestTop3` discipline, workspace-scoped by construction); bare hit ⇒ store
   QUALIFIED via `qualifyModelRef`; bare miss ⇒ GuardInput + did-you-mean.

`board_validate_file` (agentd's `board_payload_schema.go`) grows the `model` key on the
create/update-patch ops as a SCHEMA check only (string, non-empty, ≤ 256, optional) — the
catalog-dependent validation is the API service's (the local file check stays zero-wire, its
own doc contract).

---

## 5. Application points per harness (R4)

### 5.1 Spawn — the dispatch carries the resolved ref

The chain, end to end (every file named; nothing else moves):

1. `engine.go spawnAfter` (spawnSync's caller) attaches: `claim.Model, claim.ModelSource =
   s.claimModelFor(ctx, claim)` — best-effort like the persona attach (a resolution failure
   degrades to nil + warn, never a failed spawn: the lease ladder owns convergence).
2. `board_spawner.go boardSpawnRequest` (api/internal/app:185): `spec["model"] =
   "provider/model"` when `c.Model != nil` (the qualified string — one encoding from storage
   to dispatch; bare-flat refs ride verbatim, §6's fallback rule). Absent model ⇒ the spec
   stays byte-identical to today.
3. `pkg/workflows/spec.go AgentNodeData` gains `Model string \`json:"model,omitempty"\`` (the
   typed spec — the engine's user DAGs may use it too; the field is additive and optional).
4. agentd `workflow_execute.go execAgentNode` (cmd/workspace-agentd:511): immediately after
   the session create and BEFORE either dispatch arm (the `board-worker` early return at
   :615 included — the model must precede the charter), apply the model through the seam:
   - **opencode pod:** POST `/api/session/:id/model` `{"model":{"id":<tail>,"providerID":<prefix>}}`
     (bare: `{"id":<flat>}`) — the `opencodeActor` SwitchModel wire shape verbatim
     (sessionstate_wiring.go:1184). Failure ⇒ the node answers `model_apply_failed`
     (200-envelope errorCode, the `agent_not_found` family) — the spawner treats it like
     spawn failure (warn + lease-lapse heal); NEVER a silently-unmodeled worker.
   - **pi pod:** `set_model` over the bridge — the seam client grows
     `SessionSetModel(ctx, sessionID string, ref ModelRefWire) error` (opencode arm: the
     POST above; pi arm: `cmdSetModel(provider, modelId)` — `Adapter.SetSessionModel`'s
     contract; pi REQUIRES the provider half: an unqualified flat ref ⇒
     `model_apply_failed` with "pi requires provider/model" — §6's flat-fallback rule).
   The seam-client arm (not raw HTTP) keeps the #2176 discipline: one selection point,
   harness knowledge behind the arm.
5. `boardSpawnRequestPersonalessRetry`'s degraded twin for models: a `model_apply_failed`
   response does NOT retry model-less (unlike A8's persona degrade) — a worker on the wrong
   model violates the story's contract; the episode fails and the ladder re-drives. Rationale:
   the persona degrade is safe because the fallback is behavior-equivalent; a model fallback
   is a silent contract break. Pinned as the contrast test.

### 5.2 Claim re-entry — the bounce re-dispatch and pending_input resume

`board_worker_comms.go`'s re-dispatch seam (and the resume arm's equivalent in
the reconciler's pending-input resolution resume — `pendingCoupling`, `reconciler.go:1984`, the lease re-arm on the SAME held session) grows a model pre-step:

```go
// boardModelSwitcher — installed by app.go next to newBoardRedispatcher:
// resolve story model → compare (agent.Adapter.SessionModelRef — the dedicated model read) → differing:
// Act(SwitchModel{model{provider,id}}) → then deliver. same: no Act call.
// failure: error up (the caller falls back to the fresh-worker spawn arm).
type boardModelSwitcher interface {
    SwitchBeforeDelivery(ctx context.Context, workspaceID, sessionID, taskIDOrShort string) error
}
```

The app concrete: the reference `abiclient.New` over a §D1 Basic-auth transport —
`abiclient.New(httpClient, baseURL)` where `httpClient` carries a small local
`http.RoundTripper` setting `agentd.AuthUsername` + the pod password (the
`newUsageStreamClient` pattern, `api/internal/handlers/proxy_usagestream.go:488`–`497` —
its local twin is `usageAuthTransport`; the canary's is `basicAuthTransport`,
`api/internal/services/canary/client.go:26`; each consumer carries its own twin, the §D1
discipline); `baseURL, pw` resolved via the same `agentdEndpoint` the proxy routes use — NOTE:
there is no `NewAbiClient(baseURL, pw)` symbol on this seam; that helper is the canary
package's own (`canary/client.go:18`) —
`agent.Adapter.SessionModelRef` (the new dedicated model-read arm, §2.3 — the HarnessRouter
dispatch; the row reads carry NO model on opencode 2.x by design and `SessionSnapshot` carries
none at all) for the comparison, `Act(&abiv1.ActionRequest{Action: &abiv1.ActionRequest_SwitchModel{…}})`
for the switch (the exact wire `proxy_actions.go` forwards; `providerID`-key shaping happens
agentd-side in the actor — the API never shapes opencode's wire). The no-op path is pinned
(`actReqs` stays empty on same-model, the canary fake's pattern). A nil comparison read (the
session genuinely carries no model, or the read fails cold) treats a resolved story model as
DIFFERING — the switch fires, the story's model wins; never a silent mismatch.

### 5.3 Reviewer + wrap-up sessions

No new machinery: the reviewer persona claim (`stage.go`'s in_review entry →
`spawnAfter` with `Stage=in_review`) and the wrap-up reviewer's minted row resolve and attach
the chain through §5.1 like every other claim (§1.4's ruling). The reviewer's charter is
unchanged — the model is dispatch state, not charter prose (like `Persona`).

### 5.4 The spawn-bounded trap — never `settings.json`

The board's model application paths (spawn §5.1, claim re-entry §5.2) call ONLY the per-session
live surfaces. `PatchConfig` / the pi ConfigWriter's Model source / `settings.json` are
never touched by board code. Guard pin (§9): a test asserts the board application paths never
invoke the ModelClient `PatchConfig` seam (a fake PatchConfig that fails the test if called —
the `ErrModelPushSpawnBounded` contract made executable).

---

## 6. Stale fallback + observability

At every APPLICATION point (§5.1/§5.2) the resolved ref is live-checked through the
`ModelCatalogSource` seam (fresh, not the read cache — application is rare and must be
authoritative):

- HIT ⇒ apply (qualified or qualified-at-apply for stored-flat, §3).
- MISS (provider removed / credential dropped / flat-unqualifiable on pi) ⇒ fall back to the
  workspace default = dispatch/switch carries NO model key (the harness applies its own
  default — pi's settings.json default, opencode's session default) + WARN
  ("board: model ref <ref> stale for <short_id> — falling back to the workspace default",
  `source`-tagged) + the row's read-edge `model_stale` stamp (§1.3b) will show it.
- Catalog UNREADABLE at application ⇒ apply the stored ref VERBATIM (optimistic — the
  set-time validation already ran; a readable-catalog miss is the stale class, an unreadable
  one is not) — the same optimistic/pessimistic split as §4.

Read-edge stamp: `decorateTask` grows `decorateModelStale(ctx, t)` — consults the board
service's 60s-TTL workspace-catalog cache (NEW, `model.go`: `sync.Mutex` +
`map[workspaceID]cachedCatalog`, the `modelCacheTTL` value), stamps `ModelStale` only when a
resolved ref exists AND the cached catalog is readable AND the ref misses. Lists: one consult
per workspace per call. Cache unreadable ⇒ no stamp. `model_stale` never gates behavior —
it is observability (the `archived_set_stale` class), the fallback is application-time.

---

## 7. Read rendering + surface parity

### 7.1 Board reads (MCP + REST wire — the same JSON, `pkg/board` renders)

Task read gains `model` (own override), `resolvedModel {id, provider, source}` (always present
when ANY level resolves; absent when the whole chain is empty), `model_stale` (only when
stamped). Epic read gains `model` + `resolvedModel` (source `epic`|`project`|`creator`).
Project read gains `creator_model_ref`. Health/listing rows are UNCHANGED (the bulk
projections stay lean — resolved model is the per-story read's surface; a listing consumer
that needs it reads the story; documented in the mcp.md row).

### 7.2 REST + OpenAPI + TS SDK

- REST: the board handlers' read models ARE the board types (JSON passthrough) — the fields
  land by construction. The WRITE DTOs (`api/internal/handlers/board.go`: the shared named
  `boardTaskRequest` (:618, bound at create `:638` and update `:732`), `boardEpicRequest`
  (:471), the project-create bodies) gain `model *string`
  (bind → `TaskInput.Model`/`EpicInput.Model`); `BoardCreateProject`'s bodies gain NOTHING
  (the snapshot is not an input, §2.3).
- OpenAPI (`sdks/openapi.yaml`): `BoardTask` gains `model`/`resolvedModel`
  (`BoardResolvedModel {id, provider, source: [story, epic, project, creator]}`)/
  `model_stale`; `BoardEpic` gains `model`/`resolvedModel`; `BoardProject` gains
  `creator_model_ref`; the create/patch request schemas gain `model`; the board config view
  gains the `model` key rendering. `make openapi-validate` green; the parity grid
  (`board_parity_test.go`) rows updated.
- TS SDK (`sdks/typescript/src/types.ts`): `BoardTask`/`BoardEpic`/`BoardProject` +
  `BoardTaskCreateRequest`/`BoardTaskUpdateRequest`/`BoardEpicCreateRequest`… gain the
  fields; `client.test.ts` gains round-trip pins (the `waitOn` family's precedent — the SDK
  tracks the fields consumers use, with tests).
- MCP manager tools (`cmd/workspace-agentd/board_manager_tools.go` wire passthrough —
  `board_create_epic`/`board_update_epic`/`board_create_story`/`board_update_story` bodies,
  `board_set_config`'s key vocabulary) + `pkg/mcp/client.go` DTO mirrors
  (`BoardStoryBody`/`BoardEpicBody` + the config keys) + `board_payload_schema.go`'s
  op schemas (§4) + `docs/api/mcp.md`'s tool-table rows (the `board_create_story` row gains
  `model`; `board_set_config`'s key list gains `model` — project tier only; `board_read`'s
  description documents `resolvedModel`+source). DRIVE-BY for the surfaces lane: the stale
  coupling comment at `board_payload_schema.go:22` names a nonexistent `BoardTaskBody` — the
  task-body mirror is `BoardStoryBody` (client.go:1188); fix the comment when the file is
  touched.
- Frontend: OUT OF SCOPE for #2307's stories (the board SPA renders what the wire carries;
  a follow-up renders the model badge). Documented as the non-goal.

### 7.3 `board_get_config` rendering

The project tier's view renders the `model` key: `sources["model"]` ∈
`project_override` (key set) | `creator_snapshot` (key unset — the truthful answer to "where
does the project default come from": a NEW source-vocabulary value, rendered only for this
key; the user tier REFUSES the key so `user_default` never appears). The effective row's
`model` = the resolved PROJECT default (override or snapshot) — one read answers "what model
will this project's workers run on". The user tier's view does not list the key at all
(`BoardConfigKeys()` stays project-annotated: the key's refusal vocabulary is the
`defaultWorkerSlots` mirror).

---

## 8. Migration + lane ordering (the build order)

1. **Storage** (`tsk-spurious-zinc-triumphs`): migration 000066 + row shapes + config key +
   creator-snapshot capture (the seam + the CreateProject writer). Everything else compiles
   against the new fields but no consumer exists yet — the fields are additive and nil-inert.
2. **Resolution + validation** (`tsk-spurious-snorkel-indicates`): `pkg/board/model.go` (chain,
   parse/qualify, seams, TTL cache, validation belt, read-edge decoration) — consumes storage.
3. **Application** (`tsk-meek-elephant-notices`): claim attach + dispatch key + seam
   `SessionSetModel` arm + re-entry switcher — consumes resolution.
4. **Surfaces** (`tsk-claret-spangle-leaves`): MCP payload schemas/wire + REST DTOs +
   OpenAPI + TS SDK + docs parity — consumes storage+resolution (can land parallel to 3; both
   rebase on 2).
5. **Acceptance** (`tsk-feral-myriad-feels`): the end-to-end pins, the PersonaConfig guard
   pin, docs disambiguation (the heartbeat naming note, §9), CHANGELOG — consumes all.

Lanes 1–5 run in ISOLATED worktrees (the mandatory discipline, §11); lanes 3 and 4 share no
files (the file map below is disjoint by construction — any collision is a re-plan, not a
merge fight). Lane 5 owns CHANGELOG's `[Unreleased]` #2307 entry (coordinating the other
lanes' notes into one block — the "don't clobber" rule from its charter).

---

## 9. Test plan — every born-red acceptance pin → a concrete location

The issue's checklist, one row each (born-red discipline: each pin lands RED against
not-yet-implemented behavior first — commit or worklog evidence per the repo's Rule 0):

| # | Issue pin | Test file | Pin (name → what must hold) |
|---|---|---|---|
| 1 | Round-trips: story/epic `model_ref` | `pkg/board/model_storage_integration_test.go` (BoardSuite) | `TestTaskModelRefRoundTrip` / `TestEpicModelRefRoundTrip` — set at create, update-replace, update-clear (`""`), absent-key untouched |
| 2 | Round-trip: project config key | `pkg/board/config_integration_test.go` (extend) | `TestProjectModelKeyRoundTrip` — set/get via Set/GetProjectBoardConfig; REPLACE semantics; user-tier refusal |
| 3 | Round-trip: `creator_model_ref` auto-captured; caller-supplied refused | `pkg/board/model_storage_integration_test.go` + `api/internal/handlers/board_automation_test.go` | `TestCreateProjectCapturesCreatorModel` (the seam's fake reader; Actor.SessionID); `TestCreateProjectCreatorModelNotAnInput` (a body carrying `creatorModelRef` never lands — column stays the captured/NULL value); REST-null arm in `api/internal/handlers/board_manager_semantics_integration_test.go` |
| 4 | Resolution chain, one pin per level | `pkg/board/model_resolve_unit_test.go` (pure helper — no DB) + `pkg/board/model_resolve_integration_test.go` | `TestResolveChain_StoryWins` / `_EpicFallback` / `_ProjectFallback` / `_CreatorSnapshot` / `_AllEmptyNil` — exact-match at each level, source vocabulary exact |
| 5 | Snapshot semantics (R1) | `pkg/board/model_storage_integration_test.go` | `TestCreatorModelChangeDoesNotDrift` — capture; move the fake reader's answer; re-resolve ⇒ unchanged |
| 6 | Retroactive epic change (R2) | `pkg/board/model_resolve_integration_test.go` | `TestRetroactiveEpicModelAppliesToNonOverridingStories` — story under epic resolves E; set epic=M ⇒ same story resolves M; an overriding story keeps its own |
| 7 | Write validation: did-you-mean + flat normalization | `pkg/board/model_validation_unit_test.go` | `TestValidateModelRef_RefusedWithDidYouMean` (catalog-readable miss, 3 suggestions); `TestValidateModelRef_FlatQualifiedViaFirstClaimingProvider`; `TestValidateModelRef_CatalogUnreadablePersistsOptimistic` (warn, no error) |
| 8 | Spawn application: opencode | `cmd/workspace-agentd/workflow_agent_node_model_test.go` | `TestExecAgentNode_AppliesModelBeforeDispatch` — stub asserts the `/api/session/:id/model` POST precedes the charter POST; `providerID` key shape; `model_apply_failed` envelope on harness refusal |
| 9 | Spawn application: pi | `cmd/workspace-agentd/workflow_agent_node_model_pi_test.go` (the piSeamFixture pattern) | `TestExecAgentNode_PiSetModel` — the fixture's `.cmds` shows `set_model` with provider+modelId before the prompt; unqualified flat ⇒ `model_apply_failed` |
| 10 | Spawn: spec carries the resolved ref | `api/internal/app/board_spawner_model_test.go` | `TestBoardSpawnRequest_CarriesModel` (spec["model"] == qualified; nil claim.Model ⇒ key ABSENT — byte-identical spec) + `TestBoardSpawn_ModelApplyFailedFailsSpawn` (no model-less retry — the §5.1 contrast pin) |
| 11 | Claim application: differing switches, same no-op | `api/internal/app/board_worker_comms_model_test.go` | `TestRedispatch_SwitchesDifferingModel` (Act(SwitchModel) then deliver); `TestRedispatch_SameModelNoAct` (zero Act calls); `TestRedispatch_SwitchFailureFallsBackToFreshSpawn` |
| 12 | Stale fallback + marker | `pkg/board/model_stale_unit_test.go` + spawn arms above | `TestStaleRefFallsBackToWorkspaceDefault` (dispatch carries NO model key + WARN asserted); `TestModelStaleReadEdgeStamp` (TTL-cache catalog miss stamps; unreadable ⇒ no stamp) |
| 13 | `board_read` resolved+source | `pkg/board/reads_model_integration_test.go` | `TestGetTaskRendersResolvedModelAndSource` (all four sources; chain-empty ⇒ field absent) |
| 14 | REST + MCP + SDK parity drift | `api/internal/handlers/board_parity_test.go` (grid row), `make openapi-validate`, `sdks/typescript` tests | parity grid row for the new fields; `client.test.ts` round-trip pin; `make repolint` green |
| 15 | Persona isolation (the guard pin) | `pkg/board/persona_config_model_guard_test.go` | `TestPersonaConfigStaysRoleOnly` — reflection walk over `PersonaConfig` (and its JSON codec round-trip): the field set stays exactly `{RoleID}`; ANY model-shaped field (name contains "model", case-insensitive) FAILS. Born-red by construction (the mutation: add a field to a local copy shape… the pin walks the REAL type — a model field added later reddens it) |
| 16 | Spawn-bounded trap (never settings.json) | `cmd/workspace-agentd/workflow_agent_node_model_test.go` | `TestBoardModelApplication_NeverPatchConfig` — a failing-if-called fake `PatchConfig` on the seam; the spawn + re-dispatch paths run against it |
| 17 | Reviewer sessions per ruling | `pkg/board` spawn-path pin (the board engine lives in `pkg/board`, never a `pkg/engine`) — landed in `api/internal/app/board_spawner_model_test.go` | `TestReviewerClaimCarriesStoryModel` — an in_review persona claim's spec carries the SAME resolved model (§5.3) |
| 18 | Docs disambiguation (heartbeat naming) | lane 5's docs pass | `docs/api/mcp.md` + `design/0077` §0 note: #2306's wake heartbeat ≠ the lease system's `RenewSourceHeartbeat` (`heartbeat_response`) — one sentence each, cross-linked |

Every pin's file is owned by exactly one lane (§11); born-red evidence (the RED run at the
branch tip before the fix) rides each lane's worklog per Rule 0.

---

## 10. PersonaConfig purity — the guard pin, not just a review note

The model axis touches NOTHING in `pkg/board/persona.go` / `config.go`'s persona family:
`PersonaConfig` stays `{RoleID}`; `stagePersonas` values stay role references; `wrapUpReviewer`
stays a role reference. The design's only persona-adjacent change is NONE. Pin 15 (§9) makes
the ruling executable: a reflection + codec walk that reddens the moment anyone adds a
model-shaped field (or ANY field) to `PersonaConfig` — the role-only ruling stays clean by
construction, not by vigilance.

---

## 11. File ownership map — the lanes' worktree discipline

ALL work happens in dedicated git worktrees off `origin/main` (the orchestrator's mandatory
directive — the shared clone `/workspace/llmsafespaces` is reference-only: never modify,
commit to, build in, or branch from it):

| Lane (story) | Worktree | Branch | Files owned |
|---|---|---|---|
| Storage (`tsk-spurious-zinc-triumphs`) | `/workspace/wt-2307-storage` | `feat/2307-storage` | `api/migrations/000066_board_model_refs.{up,down}.sql` + `helm/migrations/` mirror; `pkg/board/{rows.go,store.go,service.go (INSERT/UPDATE sites + CreateProject capture),config.go (key + user-tier refusal),model.go (NEW — ModelRef type, SessionModelReader seam only),model_storage_integration_test.go,config_integration_test.go (extend)}` |
| Resolution (`tsk-spurious-snorkel-indicates`) | `/workspace/wt-2307-resolution` | `feat/2307-resolution` | `pkg/board/{model.go (chain + parse/qualify + ModelCatalogSource + TTL cache + validateModelRef + decorateModelStale),reads.go (decorate pass),model_resolve_unit_test.go,model_validation_unit_test.go,model_stale_unit_test.go,model_resolve_integration_test.go,reads_model_integration_test.go (shared-name, lane-coordinated)}; api/internal/app (the ModelCatalogSource concrete, `board_models_source.go` NEW) |
| Application (`tsk-meek-elephant-notices`) | `/workspace/wt-2307-application` | `feat/2307-application` | `pkg/board/{rows.go (Claim fields — coordinated with storage lane's commit),engine.go (claimModelFor attach),model.go (claimModelFor)}; pkg/workflows/spec.go (AgentNodeData.Model); pkg/agent/{adapter.go (the SessionModelRef interface arm, §2.3),harnessrouter.go (its dispatch),opencode/loopback.go (the arm — wraps the EXISTING Client.SessionModelRef:765),pi/adapter.go (the arm — the `get_state` fold `sessionFromState` carries, adapter.go:757)}; cmd/workspace-agentd/{workflow_execute.go (apply step),seam_client.go (BOTH SessionSetModel arms — opencode + pi, the #2176 one selection point; the pi arm calls pkg/agent/pi's cmdSetModel wire),workflow_agent_node_model_test.go,workflow_agent_node_model_pi_test.go}; api/internal/app/{board_spawner.go (spec key),board_worker_comms.go (switcher),board_worker_comms_model_test.go,board_spawner_model_test.go,app.go (wiring: the switcher install + the WithSessionModelReader concrete — the Adapter.SessionModelRef wrap, design §2.3)}` |
| Surfaces (`tsk-claret-spangle-leaves`) | `/workspace/wt-2307-surfaces` | `feat/2307-surfaces` | `cmd/workspace-agentd/board_payload_schema.go`; `pkg/mcp/{client.go,board_tools.go}`; `api/internal/handlers/{board.go (DTOs),board_parity_test.go}`; `sdks/openapi.yaml`; `sdks/typescript/src/{types.ts,client.ts}` + `client.test.ts`; `docs/api/mcp.md` |
| Acceptance (`tsk-feral-myriad-feels`) | `/workspace/wt-2307-acceptance` | `test/2307-acceptance` | `pkg/board/persona_config_model_guard_test.go` (NEW); the end-to-end integration pins (cross-package files claimed per file with the owning lanes over the coordination channel); `CHANGELOG.md` ([Unreleased] #2307 block); docs disambiguation; `api/internal/handlers/board_automation_test.go` REST/null + smuggle pins |

Coordination rules: every lane claims its files with the sibling lanes (send_message / the board) before touching them; the
two `model.go`-adjacent lanes (storage, resolution) sequence via §8 (resolution rebases on
storage's merged PR or builds both in one lane if the orchestrator serializes them — the
story charters state the rebase step); no lane ever self-merges (the orchestrator/operator
merges); rebase + re-push on bitrot, never force-push. Worklogs use the `NNNN_` sentinel.

### 11.1 Ops posture until the key lands (owner directive 2026-12-13)

Today's reality, before ANY of this lands: board-spawned workers take their model from the
**platform agent role** the claim dispatches as (the in_progress stage persona's role spawns
glm-5.3 platform-side; roles are not editable via the MCP surface). Two levers, in order:

1. **Role-level (available NOW, platform-side):** the owner may flip the platform agent roles
   (in_progress / reviewer / wrapup) to `thekaocloud/glm-5.3-flash` for role-level coverage
   before the feature lands — a platform-side operation, outside this epic's code.
2. **Project-level (the durable lever this epic builds):** once the project model config key
   lands, `board_set_config {tier: project, projectId: prj-heavy-jockey-verifies, model:
   "thekaocloud/glm-5.3-flash"}` sets THIS project's default; spawn/claim application (§5)
   then runs workers on glm-5.3-flash per R4. NOTE: `prj-heavy-jockey-verifies` predates the
   feature, so its `creator_model_ref` is NULL (the §1.1 REST-era posture — no snapshot was
   captured) — the explicit project-level set is REQUIRED for this project; the pins story
   (tsk-feral-myriad-feels) owns the set + the live verification as an acceptance criterion.

---

## 12. Out of scope (recorded so nobody re-litigates)

- **Frontend rendering** of the model badge (the wire carries it; the SPA follow-up renders it).
- **A user-tier (board-wide) model default** — no level in the chain feeds it; refused by design
  (§2.2). If the owner ever wants one, the chain grows a level between project and creator —
  an additive config-key migration + one helper arm, not a redesign.
- **Per-worker or per-claim ephemeral overrides** — the story's model is the contract; a worker
  that needs a different model for a subtask uses its own session-level tools.
- **Model pinning inside `PersonaConfig`** — role-only ruling (§10).
- **A shared generic resolved-config helper with #2306** — deferred (§1.6).
- **Live-follow of the creator session** — refused by R1.
