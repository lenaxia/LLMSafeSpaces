# MCP Server

LLMSafeSpaces **is** an [Model Context Protocol](https://modelcontextprotocol.io/) (MCP) server. Any MCP-compatible client — Claude Desktop, a custom agent harness, an IDE extension — can connect to it and drive workspaces programmatically: create workspaces, activate them, send messages, manage credentials, and reply to agent questions and permission requests.

The server is implemented with [`mark3labs/mcp-go`](https://github.com/mark3labs/mcp-go) and lives in [`pkg/mcp/`](https://github.com/lenaxia/LLMSafeSpaces/tree/main/pkg/mcp). The binary entrypoint is [`cmd/mcp/main.go`](https://github.com/lenaxia/LLMSafeSpaces/tree/main/cmd/mcp).

## Transports

Two transports are supported:

| Transport | Flag | Use when |
|-----------|------|----------|
| **stdio** (default) | _(none)_ | The client launches the server as a subprocess (Claude Desktop, local CLI tools). |
| **SSE** | `--sse` | The server runs as a long-lived HTTP service the client connects to over the network. |

```bash
# stdio (default) — launched by the client as a subprocess
mcp \
  --base-url https://llmsafespaces.example.com \
  --api-key lsp_...

# SSE — long-lived HTTP server on :3001
mcp \
  --sse \
  --addr :3001 \
  --base-url https://llmsafespaces.example.com \
  --api-key lsp_...
```

## Configuration

The MCP server is a thin client over the REST API. It needs a base URL and an API key.

| Flag | Env var | Default | Purpose |
|------|---------|---------|---------|
| `--base-url` | `LLMSAFESPACES_URL` | `http://localhost:8080` | LLMSafeSpaces API base URL |
| `--api-key` | `LLMSAFESPACES_API_KEY` | _(empty)_ | API key for authentication |
| `--sse` | — | `false` | Use SSE transport instead of stdio |
| `--addr` | `MCP_ADDR` | `:3001` | SSE listen address |
| `--timeout` | — | `300s` | Default timeout for `session_message` |

If no API key is configured, the server still starts but every API call will fail with `401`. This is intentional — it lets you wire the transport first, then inject credentials.

## Connecting a client

### Claude Desktop (stdio)

Add the server to your `claude_desktop_config.json`:

```json
{
  "mcpServers": {
    "llmsafespaces": {
      "command": "mcp",
      "args": [
        "--base-url", "https://llmsafespaces.example.com",
        "--api-key", "lsp_your_api_key_here"
      ]
    }
  }
}
```

Restart Claude Desktop. The tools appear as `mcp__llmsafespaces__workspace_create`, etc.

### SSE (remote)

Point any MCP-compatible client at the SSE endpoint:

```
http://your-host:3001/sse
```

### The VS Code extension

The [VS Code extension](sdks.md#vs-code-extension) embeds the MCP tool surface as a Copilot Chat participant (`@llmsafespaces`), so you get the same capability without configuring an MCP client directly.

## Tools

The server advertises 44 tools, all workspace-centric — the sandbox layer is hidden from callers. Each tool maps to one or more REST API calls.

### Workspace lifecycle

| Tool | Required args | Description |
|------|---------------|-------------|
| `workspace_create` | `runtime`, `name` | Create a new workspace with a persistent development environment |
| `workspace_activate` | `workspace_id` | Activate a workspace (starts the agent). Required before creating sessions. |
| `workspace_stop` | `workspace_id` | Stop a workspace (suspends the agent, preserves all files) |
| `workspace_status` | `workspace_id` | Get a workspace's status: phase, conditions, agent health, and the supervisor restart history (restart count, last restart reason/verdict/time, suppressed restart count) |
| `workspace_refresh_compute` | `workspace_id` | Re-sync resource defaults + latest image version and rebuild the pod |

`runtime` is a string like `python:3.10`, `nodejs:18`, or `go:1.21`.

### Sessions

| Tool | Required args | Description |
|------|---------------|-------------|
| `session_create` | `workspace_id` | Create a conversation session in an active workspace. Returns the `sessionId` from `POST /workspaces/:id/sessions/new`. |
| `session_message` | `workspace_id`, `session_id`, `message` | Send a message and get the response (blocks until the agent replies). Optional `files` (array of upload paths) appends the v1 attachment manifest to the prompt — same semantics as the REST `/prompt` route. |
| `session_history` | `workspace_id`, `session_id` | Get the message history of a session (contract shape: `id`/`type`/`parts`) |

`session_message` sends the prompt via `POST .../sessions/:id/prompt`, then subscribes to the workspace event stream (`GET .../session-events`) until the session goes idle. If the agent asks a question during the turn, the tool returns a structured `{"type":"question","request":{...}}` result instead of blocking; permission requests are auto-approved (`always`) in headless mode.

### File uploads

| Tool | Required args | Description |
|------|---------------|-------------|
| `workspace_file_upload` | `workspace_id`, `filename`, `content_b64` | Upload a file to `/workspace/uploads/` on the workspace PVC. `content_b64` is base64 (wrapped/whitespace tolerated). Returns `{"path","name","size"}`; pass `path` values to `session_message`'s `files` param. |

`workspace_file_upload` decodes to at most **5 MiB** (larger inputs are rejected before decoding) — use the REST `POST /workspaces/:id/uploads` multipart route or an SDK for bigger files. Paths follow the manifest contract: `[llmsafespaces:attachment path="<path>" name="<name>"]` lines appended to prompts; agents read the files with their own tools.

!!! warning "`session_message` blocks"
    Like the REST `POST .../message`, this tool waits for the full assistant response and can take 30–120+ seconds. The default tool timeout is 300s. Messages are capped at 1 MiB.

### Agent input: `run_resolve`

The agent can pause and ask the caller a question or request permission for an action. `run_resolve` (US-65.7) is the unified reply tool for both — it replaced the former `session_question_reply`, `session_question_reject`, and `session_permission_reply` tools.

| Tool | Required args | Description |
|------|---------------|-------------|
| `run_resolve` | `workspace_id`, `request_id`, `reply` | Resolve a pending input request. For `que_*` IDs, `reply` is a JSON array of answers, e.g. `[["answer1"]]`. For `per_*` IDs, `reply` is `once`, `always`, or `reject`. Optional `message`. |

Question request IDs start with `que_`; permission request IDs start with `per_`.

### Credentials & models

| Tool | Required args | Description |
|------|---------------|-------------|
| `credential_create` | `kind`, `slug`, `api_key` | Create an LLM provider credential. Optional: `name`, `base_url`, `default_model`, `workspace_id` (auto-binds). |
| `credential_list` | _(none)_ | List configured credentials (names and IDs, never values) |
| `credential_delete` | `credential_id` | Delete a credential |
| `model_list` | `workspace_id` | List available models (requires active workspace) |
| `model_set` | `workspace_id`, `model` | Set the default model (e.g. `anthropic/claude-sonnet-4-5`) |
| `bedrock_status` | _(none)_ | Admin-only. Read-only status for the platform's Bedrock-via-IRSA admin credential: whether `credentials.bedrockEnabled` is on, whether the credential is actually seeded, region, IAM role ARN, model allowlist, and the fixed `amazon-bedrock` slug. A non-admin caller gets the same 403 the REST `GET /api/v1/admin/bedrock/status` route gives. Enable/disable the feature via the generic admin settings endpoint (`PUT /api/v1/admin/settings/credentials.bedrockEnabled`) -- there is no separate write tool for this one boolean, by design (see the REST API doc's Bedrock section). |
| `org_bedrock_models_list` | `org_id` | Org-admin. Lists the platform's real, CDK/IAM-derived invokable Bedrock model IDs, plus the org's current `allowed_models` subset if one is configured (`null` = unrestricted). Read-only companion to `org_bedrock_models_set`. |
| `org_bedrock_models_set` | `org_id`, `model_ids` | Org-admin, Business+ plan. Sets the org's full `allowed_models` policy value to `model_ids` -- any Bedrock-shaped entry outside the real CDK-derived allowlist is rejected with an error naming it; an org can only narrow within that set, never widen beyond it. Writes through the existing generic org-policy PUT, so this also replaces any non-Bedrock entries previously set there -- pass the complete desired list, not a delta. |

`kind` selects the adapter the agent loads. Valid kinds:

```
openai, anthropic, google, opencode, bedrock, azure_openai, vertex,
cohere, mistral, perplexity, groq, xai, openrouter, together,
openai_compatible
```

`slug` is the per-owner unique identity: lowercase alphanumeric and hyphens, 1–64 chars, no leading/trailing hyphen. It becomes the `agent-config.json` provider key.

### Harnesses

The instance's harness offer: which coding-agent harnesses the new-workspace picker offers. Both tools exist on BOTH MCP surfaces with the same names, descriptions, and auth rules: this platform server (your API key, the public routes) and the in-workspace agent registry (agentd's `/v1/mcp`, the pod's service-account identity over `/internal/v1/harnesses*` — the platform resolves the workspace's OWNER and applies that user's role).

| Tool | Required args | Description |
|------|---------------|-------------|
| `harness_list` | _(none)_ | Any authenticated user. Every harness in the platform registry with `enabled` (offered for new workspaces and not-yet-bound ones) and `locked` (always on, not removable — `opencode`) flags, plus the effective `enabled` list (the same value workspace reads carry as `harnessOptions`). When the instance's `harness.enabled` setting cannot be read the list is the opencode-only fallback: `fallback: true`, `fallbackReason`, and a `note` saying any other configured harness is hidden until the read recovers. Backed by `GET /api/v1/harnesses`. |
| `harness_enabled_set` | `harnesses` | Platform-admin only (a non-admin gets a 403 — on this server the admin settings route's hidden-route 404 is reported as that 403). Takes the FULL desired list of harness ids, not a delta; `opencode` is always kept even if omitted; unknown ids are rejected with an error naming the valid ones and nothing is written. Writes through the generic admin settings API (`PUT /api/v1/admin/settings/harness.enabled`; the agentd twin uses `PUT /internal/v1/harnesses/enabled`, which applies the same settings-service validation) and returns the effective catalog. Workspaces that are already bound keep their harness for life (bind-once); only new binds see the change. |

### Workflows (Epic 64)

| Tool | Required args | Description |
|------|---------------|-------------|
| `workflow_list` | _(none)_ | List workflows owned by the authenticated user |
| `workflow_get` | `workflow_id` | Get a workflow definition by ID |
| `workflow_create` | `name`, `spec_yaml` | Create a workflow definition. Optional: `status` (`draft` default, `active`, `archived`). |
| `workflow_update` | `workflow_id` | Partial update — only provided args are sent. Optional: `name`, `status`, `spec_yaml`. |
| `workflow_run` | `workflow_id` | Start a workflow run. Optional: `input` (JSON), `workspace_id` (override target). |
| `workflow_status` | `run_id` | Get the status of a workflow run |
| `workflow_cancel` | `run_id` | Cancel a running workflow |

`spec_yaml` is the workflow DAG spec: a JSON document (`{"nodes":[...],"edges":[...]}`) or YAML text (single document) — the server converts YAML to the canonical JSON spec.

### Triggers (Epic 64)

| Tool | Required args | Description |
|------|---------------|-------------|
| `trigger_list` | _(none)_ | List triggers owned by the authenticated user. Entries may carry `workflowDeleted: true` — a workflow-mode trigger whose target workflow was deleted (the `workflowId` reference was cleared by the delete, so the entry shows no target and no routine payload). It looks like a normal trigger, but every fire fails — a webhook delivery answers 410 Gone, a cron/schedule fire mints a failed `trigger_has_no_target` fire row (see the fire audit) — detect the flag and delete or retarget the trigger. Absent on healthy entries and on payload-bearing targetless entries (that ambiguous class is not workflow-deleted). |
| `trigger_create` | `name`, `source_type`, `source_config` | Create a trigger. Routine mode (no `workflow_id`): `workspace_id` + `prompt`. Workflow mode: `workflow_id`. Optional: `memory_mode`, `capture_mode`, `preserve_session`, `script` (the #1812 inline gate script — see below), `input_from` (`envelope` default \| `body` — webhook only, the posted payload becomes the run input \| `mapped` — the static `input` document), `input` (static run input, workflow mode; a JSON object ≤ 64 KiB; in envelope/body modes a shallow top-level overlay, static wins; in `mapped` mode validated against the workflow's `inputSchema`). Wiring an envelope-mode trigger with no `input` to a workflow whose `inputSchema` requires non-envelope fields is rejected with a 400 — set `input`, use `input_from: "body"`, or relax the schema. |
| `trigger_update` | `trigger_id` | Partial update. Optional: `enabled` (**boolean**), `input_from`, `input` (a JSON `null` clears the static input; omitting the key keeps it), `script` (same three-state rule: omitted keeps, `null` clears, an object replaces). |
| `trigger_delete` | `trigger_id` | Delete a trigger |

`source_type` is `cron` (with `source_config` JSON `{"expr","tz"}`) or `webhook` (with `{}`).

#### Fire statuses (the `trigger_fires` audit)

A fire row's `status` is the audit vocabulary: `fired` (minted, awaiting its outcome — the only non-terminal status), then a terminal one — `delivered`, `failed`, `skipped`, `validation_error` (a workflow-mode fire whose resolved run input failed the workflow's `inputSchema`; the typed violations sit in `actionResult`), `rate_limited`, `auto_disabled`.

A **workflow-target fire** (`actionType: "run_workflow"`) tracks its run to the terminal: a failed run ends the fire `failed` with the run's typed error (`{"code": <error_code>, "error": <message>}` — the run row's own error envelope) in `actionResult`; a succeeded run ends it `delivered` (the routine vocabulary, uniform across both target shapes); a canceled run — its trigger disabled before execution, or a user cancel through the runs cancel API — ends it `skipped` with the reason in `result`. The terminal transition writes **exactly once** — node retries, run re-drives, and replica races cannot rewrite it; the first terminal outcome stands, so a `failed` fire stays `failed` even if a re-driven run later succeeds. Routine fires carry the final agent outcome in `result`; workflow fires leave `result` empty — the run's output lives on the run row (`workflow_runs` is the output's audit).

#### The inline gate script (#1812)

A routine trigger may carry `script` — an **inline executable script**, never a path pointer (the path form is the separate, legacy `script_path` pre-script). The shape matches a workflow script node:

```json
{"language": "python" | "node", "handler": "<inline source>"}
```

The handler defines `handler(input) -> {"proceed": <bool>, "vars": {<str>: <str>}}` and runs in the routine's target workspace (the same sandbox workflow script nodes use) before **every** fire's LLM call, with the fire envelope (`{source, received_at, headers?, body?}`) as input:

- **`proceed: false`** — the fire exits with **no LLM call**. The gate is a cheap deterministic precondition: poll checks, state diffs, and threshold logic run as code, and the model is only invoked when the gate opens. The fire audit (`trigger_fires`) records a `skipped` fire with `{gate: {proceed: false, vars}}` in `actionResult`.
- **`proceed: true`** — the prompt fires with each vars value substituted jinja-style (`{{key}}` — literal token replacement; unmatched tokens stay literal) and **all** vars (consumed or not) appended as a trailing `[trigger script vars]` metadata block. `{{.input}}`, `{{.prevResult}}`, and `{{.scriptResult}}` are platform tokens and never collide with vars. The open gate records `{gate: {proceed: true, vars}}` before the agent leg.
- **Any script failure** — runtime error, unparseable output, or a return violating the schema (`proceed` must be a bool; `vars` values must be strings; keys must not start with `.`) — **fails closed**: a `failed` fire with the named error in `actionResult.gate.error`, no LLM call, and the failure counts toward auto-disable.
- **Script-only triggers** (a `script`, no `prompt`) never call the LLM at all — the gate runs for its side effects and the fire delivers.

`script` is routine-only: setting it alongside `workflow_id` is rejected with a self-teaching 400 (a workflow's DAG carries its own script/condition nodes).

**Execution environment (#1878)** — gate scripts and workflow script nodes execute in the **workspace container**, the same environment the sessions run in: the workspace filesystem (`/workspace`, `/tmp`), the interpreter toolchains (mise-installed `python3`/`node`), `gh` and the credential belt on `PATH`, and the materialized secrets env (`GH_TOKEN` et al. — exactly what a session bash child sees). Scripts are **sessionless**: no opencode session is created to run one. In single-container mode the handler executes in-process inside the workspace container; in sidecar mode (`controller.agentdSidecar.enabled`) the dispatch forwards over the pod's control socket to the workspace-container supervisor, which runs it with the opencode spawn environment. A failing script surfaces its error loudly — the trigger fire audit carries `actionResult.gate.error`, a workflow node run carries the `script_failed`/`script_env_unavailable`/`script_timeout` error code with stderr detail — never a silent `delivered`.

**Worked example** — a nightly digest that only spends an LLM call when work accumulated:

```jsonc
// trigger_create
{
  "name": "nightly-digest",
  "source_type": "cron",
  "source_config": {"expr": "0 2 * * *", "tz": "UTC"},
  "workspace_id": "ws-1",
  "prompt": "Summarize the {{count}} new items since yesterday.",
  "script": {
    "language": "python",
    "handler": "def handler(input):\n    n = sum(1 for line in open('/workspace/inbox.log') if line.strip())\n    return {\"proceed\": n > 0, \"vars\": {\"count\": str(n)}}\n"
  }
}
```

At 02:00 the handler runs first. No new items → `proceed: false` → the fire is recorded `skipped`, no LLM call. New items → the prompt fires as "Summarize the 3 new items since yesterday." plus a trailing `[trigger script vars] {"count":"3"}` metadata block.

### Sprint Board (design 0067)

Formerly the Task Board (owner ruling 2026-10-30): the tools say
**story** — the task-prefixed tool names and their `task_id`/`task_ids`
input keys were renamed in phase 2 of the ruling (`board_create_story`,
`story_id`; `tsk-…` short ids unchanged). The old spellings work as
deprecated aliases through v0.45.x (each answer carries a deprecation
notice) and are removed in v0.46.0. The REST routes and DTO fields
beneath keep their `task` spelling — that is the platform wire term,
not an MCP name.

The owner's manager surface (ruling R7 — user-level only): every tool
rides the authenticated `/api/v1/me` board routes, so guard outcomes,
idempotent replay (`request_id` — reuse ONE id per logical operation
across retries), and the read perimeter match the REST/SDK contract
exactly. Worker-only actions (heartbeat, throttle report, claiming) are
deliberately absent — they live on the in-workspace agent registry, and
external actors hold no claim tokens.

| Tool | Required args | Description |
|------|---------------|-------------|
| `board_list_projects` | _(none)_ | List the authenticated user's board projects (ruling R7 — user-level only; the API key IS the owner, so the listing never leaks another user's projects and there is no scope switcher on this surface). #2309 (design 0078 §2): every row carries read-edge provenance — `target_workspace_name` (renders even for orphans: the workspace row survives soft-delete) and `target_workspace_orphaned` (true when the target workspace row is deleted) — so a project whose pod is gone stays visible and recoverable. The closed `workspace\|user` scope enum is the in-workspace agent seam's vocabulary (see the agent surface below); this surface is already user-scoped by construction |
| `board_get` | `item_id` | Get one item by short id — word-phrase form since #1831 (`tsk-crimson-finch-blooms`; legacy random `tsk-XXXXXXXX` rows still resolve through the dual-accept window, marked `short_id_deprecated`) — the `prj-`/`epc-`/`tsk-` prefix selects the kind (project, epic with derived progress, task with blocked-by derivation) |
| `board_read` | _(none)_ | Read a board. Default (with `project_id`): the project's stories; Optional: `stage` (one of the five stages `backlog`, `in_progress`, `in_review`, `done`, `pending_input` — #1747), `failed=true` (#1813: only stories whose last attempt failed — lease-lapse reclaims put the overlay on the row; an all-success attempts-cap exhaustion carries NO failure marker, its signal is pending_input + `pending_origin=escalated`; the overlay renders as last_attempt_failed/failure_count on every story read). `kind=epics` (with `project_id`): the project's epics with derived progress. `q`: board-wide search (short id exact or title substring; Optional: `project_id`, `epic_id`, `stage`, `tags` — zero-hit near-misses carry did-you-mean suggestions). `health=true`: the health snapshot. Every story row renders the MODEL HIERARCHY (design 0077): `model` (the story's OWN stored override, absent when unset), `resolvedModel` `{model {id, provider}, source}` (source ∈ `story` \| `epic` \| `project` \| `creator` — which level is driving the worker's model, visible BEFORE claiming), and `model_stale: true` when the resolved ref misses the workspace's live model catalog (a stale fallback applies at application time); epic rows render their own chain (`epic` \| `project` \| `creator`), the project row renders `creator_model_ref` (the R1 snapshot) |
| `board_story_events` | `story_id` | A story's audit timeline (#1832 item 4): stage transitions, claims with lease state, review verdicts, dependency-graph changes, orphan/unblock events — the same projection the task-detail drawer renders. Optional: `limit` (newest-first N) |
| `board_create_project` | `name`, `target_workspace_id` | Create a board project (one target workspace per project — ruling R8). Optional: `worker_slots` (default 2), `tags`, `request_id` |
| `board_create_epic` | `project_id`, `title` | Create a DRAFT epic. Optional: `outcome` (the steering wheel), `model` (design 0077 §2.4 — the epic's OWN override: a qualified `provider/model` ref preferred, e.g. `thekaocloud/glm-5.3`; bare flat ids normalize through the workspace's model catalog at set time, an unresolvable ref refuses the whole write with did-you-mean; every story under the epic without its own override resolves to it), `tags`, `request_id` |
| `board_create_story` | `epic_id`, `title`, `description`, `acceptance_criteria` | Create a backlog story (#1849 atomic-create contract: a non-empty `description` — markdown — seeds the fresh worker's charter, and >=1 `acceptance_criteria` entry is REQUIRED; whole-value placeholder-class tokens reject). Optional: `tags` (may carry one `pr:N` anchor — the only PR-drift form the reconciler consumes; malformed anchors are inert), `depends_on` (prerequisite short ids — edges added in the same write, #1747), `model` (design 0077 §2.4 — the story's OWN override: a qualified `provider/model` ref preferred; bare flat ids normalize via the workspace catalog at set time, an unresolvable ref refuses with did-you-mean; the resolved ref applies at spawn and re-entry — the story's model is the claim contract; omitted inherits story → epic → project default → creator snapshot), `request_id` |
| `board_update_item` | `item_id` | Patch an item; only fields applying to the addressed kind are accepted (a field for another kind is an error, not a silent drop). Omitted scalar fields keep existing values. **Tags differ by kind** (engine rules, REST-identical): on a task, omitted `tags` keep the set and an explicit `[]` clears it; on a project/epic, tags are written unconditionally — omitting them clears (send the full set to keep). Project fields: `name`, `target_workspace_id`, `worker_slots`, `tags`. Epic: `title`, `outcome`, `tags`, `model` (the epic's own override — a value sets it, retroactively re-driving every non-overriding story under it on the next resolution; `""` clears it; design 0077 §2.4). Task: `title`, `description`, `tags`, `acceptance_criteria`, `set_criteria_met` (0-based index check-off), `model` (the story's own override — same tri-state; `""` clears, the row falls back up the chain epic → project → creator snapshot). Optional: `request_id`. **#1747, amended 2026-12-13 (issue #2309): a project's `target_workspace_id` is no longer retargetable on ANY surface** — an omitted or unchanged value keeps the binding; a CHANGED value refuses (403 `workspace_binding`). Adoption (`board_adopt_project`) is the single legal retarget path |
| `board_update_item` | `item_id` | Patch an item; only fields applying to the addressed kind are accepted (a field for another kind is an error, not a silent drop). Omitted scalar fields keep existing values (the #2343 patch-safe discipline — a `{model}`-only patch never clears the epic's outcome). **Tags differ by kind** (engine rules, REST-identical): on a task/epic, omitted `tags` keep the set and an explicit `[]` clears it; on a project, tags are written unconditionally — omitting them clears (send the full set to keep). Project fields: `name`, `target_workspace_id`, `worker_slots`, `tags`. Epic: `title`, `outcome`, `tags`, `model` (the epic's own override — a value sets it, retroactively re-driving every non-overriding story under it on the next resolution; `""` clears it; design 0077 §2.4). Task: `title`, `description`, `tags`, `acceptance_criteria`, `set_criteria_met` (0-based index check-off), `model` (the story's own override — same tri-state; `""` clears, the row falls back up the chain epic → project → creator snapshot). Optional: `request_id` |
| `board_health` | _(none)_ | The board health snapshot (design 0067 §4.8): active leases with expiry, recent reclaims, story and project-slot cooldowns, pending_input counts by origin, per-project worker slots in use, and the waiting section — typed waits plus every ESCALATED row (wait_on `escalated`, the rearm exit named; #2124's loud escalation). The same projection `board_read` with `health=true` renders |
| `board_record_verdict` | `story_id`, `verdict`, `reviewer` | Record a structured review verdict on a story (#1832 item 5 — the forge-agnostic core). `verdict` is `approve` or `fail`; approve → `done` still passes the Done guard (all criteria + `evidence_url`), a refusal is a RECORDED outcome (`applied=false`, `transition="refused:<code>"`); fail → `in_progress` rides the bounce with attempts UNCHANGED (an iteration in the verdict chain, never a failure entry). `findings` `[{severity blocker\|major\|minor, pointer, criterionIndex?}]` required on fail. Optional: `findings`, `evidence_url`, `request_id` |
| `board_record_wrapup_verdict` | `story_id`, `verdict`, `report_url`, `reviewer` | Close an epic's wrap-up review (the epic wrap-up review's engine-owned close verb — the ONLY sanctioned close; a plain `move_stage`→`done` on a wrap-up row runs NO settle and parks the epic until `board_ack_epic_wrapup`). `verdict` is `pass` or `gaps` (a story verdict's `approve`\|`fail` refuses); `pass` completes the epic iff still drained (atomically — never a fresh mint); `gaps` holds the epic open — the non-done gap stories filed FIRST via `board_create_story` (tag `gap`, deduped) are what hold it (no bounce, no re-dispatch). The schema is closed: `report_url` required on BOTH verdicts (the close's evidence), `gap_refs` required non-empty iff gaps (same epic, gap-tagged, filed since the review's mint), `notes` size-capped. THE CLOSE IS THE REVIEWER'S ACT: the engine requires the wrap-up row's LIVE claim token on every surface — this external surface carries NO claim-token parameter (§4.3b), so a call here renders the engine's loud `claim_token` refusal; the owner's levers are reading the row, the manager raw-done posture (parks until ack), and `board_ack_epic_wrapup`. Optional: `gap_refs`, `notes`, `request_id` |
| `board_ack_epic_wrapup` | `epic_id` | The epic wrap-up review's human ack (manager verb — the recursion cap's exit): reset the consecutive-close ledger, clear the ack-wait flag and any parked in-flight pointer, and re-drain — an acked, still-drained epic mints its next wrap-up immediately (the human said keep going). Also un-wedges a PARKED pointer (a wrap-up row closed by a raw manager `move_stage`→`done` runs no settle; the pointer parks, fail-visible, until this ack clears it). Acking an epic with nothing to ack is the original echo (200, no event, the live review untouched). Optional: `request_id` |
| `board_story_verdicts` | `story_id` | The story's ordered verdict chain (#1832 item 5): every recorded verdict with findings, reviewer, and whether its transition applied — the record the next claimant's charter embeds after a fail-bounce |
| `board_move_stage` | `story_id`, `to_stage` | Server-arbitrated stage move (stories; wire rows are tasks). Legal manager targets: `in_progress`, `in_review`, `done`, `pending_input`, and `backlog` (the pending_input human exits); entering from backlog is claim-only (`board_start_story`) and removal is `board_delete` — neither is a stage move. Forward moves refuse on a paused story (409 `task_paused`, #1747). `done` requires all acceptance criteria met + `evidence_url`. Optional: `evidence_url`, `request_id` |
| `board_move_stage_bulk` | `story_ids`, `to_stage` | #1836 bulk stage move: one shared target stage + evidence across up to 50 stories, per-item result array `[{id, status: done\|failed, error?}]` — partial failures per item, never all-or-nothing; an item already at the target stage returns `done` (idempotent retry). Every single-story guard applies per item. Canonical use: completing review sets (`in_review` → `done`). Optional: `evidence_url`, `request_id` |
| `board_delete_stories` | `story_ids` | #1836 sibling bulk delete (the story-delete batch; wire action delete_task): up to 50 destructive removals in one call, ONE shared `reconnect` flag, per-item result array `[{id, status: done\|failed, orphaned_dependents?, reconnected?, error?}]` — partial failures per item, never all-or-nothing. Idempotent retry for a destructive variant: re-submitting is safe; a miss, a foreign row, and an already-deleted row all render the SAME `not_found` item (absence ≡ miss ≡ foreign — absence is the done state; rendering it done would fabricate outcomes for foreign probes and leak foreign existence). Canonical use: cleanup sweeps after re-planning. Optional: `reconnect`, `request_id` |
| `board_start_stories` | `story_ids` | #1836 bulk claim: up to 50 story dispatches (claim + fresh-charter spawn) in one call, per-item result array — an item already claimed returns `done` (idempotent retry), an attempts-capped item returns `done` + `escalated: true`. No claim tokens render on the bulk projection (#1864 ruling). Optional: `request_id` |
| `board_start_story` | `story_id` | Manual one-off story dispatch (claim + fresh-charter worker spawn); allowed in draft epics, refused for paused/completed/archived epics and archived projects. Optional: `request_id` |
| `board_epic_activate` | `epic_id` | Activate an epic (start feeding work); re-opens a completed epic. Refuses cross-epic dependencies into inactive epics unless acknowledged (`acknowledge_inactive_deps`); reports the initial ready set (#1747) |
| `board_epic_pause` | `epic_id` | Pause an epic (stop new claims; halt directives cascade to in-flight workers — #1747 pause-must-pause) |
| `board_epic_archive` | `epic_id` | Archive an epic (reversible storage) |
| `board_epic_unarchive` | `epic_id` | Unarchive an epic (always restores active) |
| `board_project_archive` | `project_id` | Archive a project (stops all claims into it) |
| `board_project_unarchive` | `project_id` | Unarchive a project (restores active) |
| `board_project_pause` | `project_id` | Pause a project — the #1747 scheduling lever: blocks claiming for every story under it, halt cascade to in-flight workers |
| `board_project_resume` | `project_id` | Resume a paused project (resume cascade; lapsed leases re-enter the FIFO pool) |
| `board_adopt_project` | `project_id`, `target_workspace_id` | Adopt an orphaned project into one of your live workspaces — the ONE legal workspace-retarget path (#1747, amended 2026-12-13, issue #2309): the project's SOURCE workspace must be DELETED (`workspaces.deleted_at` set — a live or suspended source refuses loudly; adopting a live board would be a cross-workspace hijack) and the destination must be a live workspace you own. The existence check and the rebind share one row-locked transaction (TOCTOU closed), the `adopt_project` audit event carries the from/to workspace pair, and the write is idempotent by `request_id`. Everything carries verbatim — config, epics, stories, subscriptions, cooldowns, slot budgets — so the adopted board's backlog is claimable in the adopting workspace immediately. A live claim on the project refuses (`claim_live`) until it lapses or is deposed; expired claims clear IN the adoption (attempts preserved, no failure overlay). The pre-amendment user-surface retarget (`board_update_item`'s `target_workspace_id`) is closed — adoption is the single legal retarget path. Optional: `request_id` |
| `board_pause_story` | `story_id` | Pause a story (#1747): claims off, forward writes refused (409 `task_paused`), HALT to the in-flight worker; the lease keeps running (lapse accounting) — a lapse while paused is a no-strike release (no failure_count, no cooldown, no session archived; the implementer is kept for resume). Optional: `request_id` |
| `board_resume_story` | `story_id` | Resume a paused story (RESUME directive; a lapsed lease re-enters the FIFO pool and its next claim resumes the same implementer when that session still exists). A story that would re-enter the pool and whose recorded PR (`pr:N` tag, salvage PR, or `pr_merged`/`ci_green` event-wait) is already merged refuses `409 already_merged` and stays paused. If the PR's merge state can't be read (no PR host installed, or a host error), it refuses `409 merge_state_unknown` and also stays paused. Close it as done, or pass `rerun: true` to dispatch anyway. With no PR record the story resumes as before (see `docs/runbooks/board-worker-directives.md`). Optional: `rerun`, `request_id` |
| `board_rearm_story` | `story_id` | Re-pool an attempts-exhausted story (#1832 WS3): a `pending_input`/`escalated` row (attempts at the cap) returns to `backlog` with attempts reset to 0 — a fresh-judgment ledger; the pre-reset count rides the `rearm` audit event. Escalated rows only. Optional: `request_id` |
| `board_depose_story` | `story_id` | Depose a LAPSED claim (S5, the DEPOSED directive): record the salvage pointer — `branch`, `pr`, `head`, `state`, `note` — on the row; the next claim's charter embeds it automatically (inherit, don't restart). An `in_progress` lapsed claim is requeued exactly as the reclaim would; a `backlog` row takes the pointer alone; the stale session gets the DEPOSED directive. A live healthy claim refuses (409 `claim_live`) — except #2124's bounded dead-claim escape: a provably-dead claimant (no session record) past expiry+grace deposes without force, whatever the re-extended lease reads (the escape is audit-logged); every deposition is audit-logged. On a paused story the depose costs no strike but still clears the implementer and archives its session (unlike a paused lease lapse). At least one pointer field required |
| `board_delete` | `item_id` | Destructive delete of a story or epic (#1747 — cancel is eliminated): the audit keeps a full final-state snapshot per removed row; orphaned dependents are listed and each carries an `unblocked_by_delete` audit event; no auto-reconnect (`reconnect=true` on tasks lets orphans inherit upstream edges). `force=true` required for an epic with claims in-flight. Optional: `force`, `reconnect` |
| `board_import_plan` | `project_id`, `epic_title` | Materialize a full plan atomically (one epic + stories + edges, all-or-nothing, #1747). EVERY node carries the #1849 seed contract: a non-empty `description` and >=1 `acceptance_criteria` entry are REQUIRED per story — the dry-run refuses seedless nodes. `dry_run=true` validates and renders the graph + warnings + initial ready set — the plan-approval moment |
| `board_add_dependency` | `story_id`, `depends_on` | Add a structural dependency edge — story→story within a workspace (cross-epic allowed, never cross-workspace; cycles rejected with did-you-mean suggestions; duplicates are idempotent no-ops; per-node caps, #1747). Optional: `request_id` |
| `board_remove_dependency` | `story_id`, `depends_on` | Remove a dependency edge |

#### The ruling #1747 amendment (2026-12-13, issue #2309, design 0078 §11)

The board's original ruling bound a project's target workspace
structurally — the pre-amendment guard vocabulary (`workspace_binding`
refusals, the pod-resolved target on create) made retargeting
impossible everywhere except one unguarded seam: the owner surface's
project update, which the amendment closes. The amendment text,
verbatim:

> **#1747, amended 2026-12-13 (issue #2309, design 0078):** a project's
> target workspace is bound structurally; no surface may retarget it —
> with exactly ONE exception: **adoption**. `board_adopt_project`
> rebinds a project whose source workspace is DELETED
> (`workspaces.deleted_at` set) into a live workspace the caller owns,
> transactionally (the existence check and the rebind share one
> transaction; the project and workspace rows are locked), audited
> (`adopt_project` event carrying from/to workspace ids), and idempotent
> by `request_id`. A project whose source workspace still exists —
> active or suspended — is NOT adoptable: adoption of a live board would
> be a cross-workspace hijack. The pre-amendment user-surface retarget
> in `board_update_project` is closed by this amendment;
> `board_update_project` refuses workspace retargeting on every surface.

The amendment's guard vocabulary, on every surface: a live or suspended
source refuses 403 `workspace_binding` with the activate-or-delete
remediation; a destination that is not a live workspace the caller owns
refuses the same code; a live claim on the project refuses 409
`claim_live` until it lapses or is deposed; a foreign project renders
the same plain 404 a miss renders (ownership is the perimeter — never
disclosed). Expired claims clear IN the adoption (attempts preserved,
no failure overlay — the workspace's deletion is not the worker's
failure), and everything carries verbatim: config, epics, stories,
subscriptions, cooldowns, slot budgets — carry everything, reset
nothing.

#### The in-workspace agent surface (the agentd registry)

The workspace pod's agent registry carries the manager set the owner
surface carries (the #1747 §5 manager-grant gate is repealed — ruling
2026-10-27, `tsk-copper-refectory-generates`: a workspace pod is
single-tenant, every manager tool opens to any in-workspace session,
and the claim-token fence is the real protection) plus the worker-only
verbs this surface deliberately withholds from external actors. Two
#2309 tools join it; both converge the two MCP vocabularies on the same
names:

| Tool | Required args | Description |
|------|---------------|-------------|
| `board_list_projects` | _(none)_ | The orchestrator's project overview — the agent seam's twin of the external `board_list_projects`. Default (`scope=workspace`) lists THIS workspace's unarchived projects; the pod-resolved binding closes the default arm (a foreign workspace is unaddressable by construction — the SA resolver stamps the pod's own). `scope=user` (the closed enum's other arm; anything else refuses `GuardInput` — "scope must be workspace or user") lists ALL the caller's unarchived projects across every workspace, including ORPHANED ones, each row carrying the same provenance columns as the owner surface (`target_workspace_name`, `target_workspace_orphaned`). The user arm is user_id-filtered AT THE QUERY (`idx_projects_user_status` serves it) — another user's projects are structurally absent, never filtered client-side |
| `board_adopt_project` | `project_id` | Adopt an ORPHANED project into THIS workspace — the #1747 amendment's one legal retarget path (see the amendment above). The destination is THIS pod's workspace by construction: the pod-automation seam STAMPS it from the pod identity, so the schema carries no destination field for the caller to misspell (contrast the owner surface's required `target_workspace_id`). The same guard vocabulary applies verbatim — orphan-only source (a live or suspended source refuses `workspace_binding` loudly, a suspended one saying activate-or-delete-first), live-claim `claim_live` refusal, expired-claim force-clear, carry-everything, `adopt_project` audit event, `requestId` idempotency |

#### Board configuration and stage personas

`board_get_config` / `board_set_config` manage the two config tiers —
the user's board-wide defaults and a project's overrides (`reviewColumn`,
`autoAssignReviewer`, `defaultWorkerSlots`, `stagePersonas`, `model` on
the project tier). The
`stagePersonas` key maps each persona-eligible stage (`in_progress`,
`in_review`) to a platform agent-role reference (bare id or slug — the
referenced role's model/tools/system-prompt are the spawned worker's
single source of behavior; owner ruling 2026-10-29).

The `model` key (design 0077 §2.2) is **PROJECT tier only** — the user
tier refuses it with 400 invalid_input (the
`defaultWorkerSlots` asymmetry mirrored: the resolution chain
story.model → epic.model → project.model → creator-snapshot has no user
level). It sets the project's model default: a qualified
`provider/model` ref preferred; bare flat ids normalize through the
workspace's model catalog at set time (an unresolvable ref refuses with
did-you-mean; an unreachable catalog persists the ref unvalidated with a
warning — never a 400 against a catalog we could not read). Setting the
key shadows the project's `creator_model_ref` (the R1 snapshot captured
from the creating session) for every story; removing it (REPLACE
semantics) re-exposes the snapshot. `board_get_config`'s source
annotations render `sources["model"]` ∈ `project_override` (key set) |
`creator_snapshot` (key unset, snapshot captured — a row fact, not a
config default; neither ⇒ the key is absent from `sources` and the
harness default applies).

The platform seeds these **built-in roles** at startup, so a board is
useful before any custom role exists — an implementer/reviewer pair per
domain, the names carrying the stage each seat is meant for:

| Slug | Name | Meant for |
|------|------|-----------|
| `implementer-coding` | `implementer: coding` | `in_progress` — coding worker (worktree off origin/main, conventional commits, tests before done) |
| `reviewer-coding` | `reviewer: coding` | `in_review` — code reviewer (criteria walk with execution evidence, tests/regression checks, verdict via `board_record_verdict`) |
| `implementer-data-analysis` | `implementer: data analysis` | `in_progress` — analyst (methodology and sources stated, data validated before interpretation) |
| `reviewer-data-analysis` | `reviewer: data analysis` | `in_review` — analytical QA (methodology, data validity, interpretation) |
| `implementer-writing` | `implementer: writing` | `in_progress` — writer (audience-accurate drafting) |
| `reviewer-writing` | `reviewer: writing` | `in_review` — editor (clarity, accuracy, structure) |

Plus the pre-existing built-in `reviewer` (the default reviewer's
verdict-channel charter). All are platform-scope roles — they appear in
every persona picker (`GET /api/v1/auth/me/agent-roles`) and validate like
any other reference. Seeding is idempotent: a restart re-seeds only
what is missing, and an owner-curated platform role under the same slug
is left untouched.

The naming conveys stage intent ONLY — deliberately (owner ruling) there
is **no stage enforcement**: any role may sit in any stage, and a
reviewer-named role in `in_progress` is a legal, accepted assignment.

Deprecated aliases (the story rename's one-release window — accepted
through v0.45.x, removed in v0.46.0; every answer carries the
deprecation notice, and the legacy `task_id`/`task_ids` input keys ride
the same window under every canonical name):

| Tool | Required args | Description |
|------|---------------|-------------|
| `board_create_task` | `epic_id`, `title`, `description`, `acceptance_criteria` | DEPRECATED alias of `board_create_story` — identical behavior |
| `board_task_events` | `task_id` | DEPRECATED alias of `board_story_events` — identical behavior |
| `board_task_verdicts` | `task_id` | DEPRECATED alias of `board_story_verdicts` — identical behavior |
| `board_start_task` | `task_id` | DEPRECATED alias of `board_start_story` — identical behavior |
| `board_start_tasks` | `task_ids` | DEPRECATED alias of `board_start_stories` — identical behavior |
| `board_delete_tasks` | `task_ids` | DEPRECATED alias of `board_delete_stories` — identical behavior |
| `board_rearm_task` | `task_id` | DEPRECATED alias of `board_rearm_story` — identical behavior |
| `board_depose_task` | `task_id` | DEPRECATED alias of `board_depose_story` — identical behavior |
| `board_pause_task` | `task_id` | DEPRECATED alias of `board_pause_story` — identical behavior |
| `board_resume_task` | `task_id` | DEPRECATED alias of `board_resume_story` — identical behavior |

Board search and health projections join `board_read` when the engine
seams land (#1699); epic listing rides `board_get` per epic today.
Ordering is dependency-only FIFO (#1747): no priority field, no
position field, no ordering tool exists — dependencies alone define the
ready set and creation order serves it.

## How MCP maps to workspace sessions

The MCP server is a stateless adapter over the REST API. There is no MCP-side session state — every tool call translates to one or more HTTP requests against the API:

```
MCP client ──► MCP server (stdio/SSE) ──► LLMSafeSpaces API ──► workspace pod (opencode serve :4096)
```

- A **workspace** is the persistent unit (PVC + pod). Create it once with `workspace_create`, activate it with `workspace_activate`.
- A **session** is a conversation inside a workspace. Create one with `session_create`; it returns a `session_id` you pass to `session_message`.
- The agent's session history lives in the PVC at `/workspace/.local/opencode`, so it survives suspend/resume cycles. `session_history` reads it back.

This means an MCP-driven workflow looks identical to the REST workflow in the [Quickstart](../getting-started/quickstart.md):

1. `workspace_create` → `workspace_activate` → wait for Active
2. `credential_create` (with `workspace_id` to auto-bind) or bind via REST
3. `session_create` → `session_message`

The MCP server deliberately does not expose the full REST surface. For operations it doesn't cover (secrets CRUD, org management, settings, terminal), use the [SDKs](sdks.md) or call the [REST API](rest.md) directly.

## Resources and prompts

The MCP server advertises **tool capabilities** only (`server.WithToolCapabilities(true)`). It does not currently expose MCP `resources` or `prompts` primitives — workspace data is accessed by calling tools, and the system prompt is managed via the [prompt endpoints](rest.md#platform-admin) on the REST API.

## End-to-end example

A typical MCP-driven session, expressed as a sequence of tool calls:

```
workspace_create(runtime="python:3.10", name="demo")
  → { "id": "ws_abc123", ... }

workspace_activate(workspace_id="ws_abc123")
  → { "phase": "Resuming", ... }
  (poll status until Active — see REST GET /workspaces/:id/status)

credential_create(
  kind="anthropic",
  slug="my-anthropic",
  api_key="sk-ant-...",
  workspace_id="ws_abc123"
)
  → { "id": "cred_...", ... }

session_create(workspace_id="ws_abc123")
  → { "sessionId": "ses_xyz", ... }

session_message(
  workspace_id="ws_abc123",
  session_id="ses_xyz",
  message="Write a Python function that returns the nth Fibonacci number."
)
  → "Here's a Python function ..."

workspace_stop(workspace_id="ws_abc123")
  → "Workspace ws_abc123 stopped (files preserved)"
```

## Next

- [REST API](rest.md) — the full endpoint surface the MCP server adapts
- [SDKs](sdks.md) — typed clients for Go, TypeScript, Python, Java
- [Quickstart](../getting-started/quickstart.md) — the underlying REST workflow
