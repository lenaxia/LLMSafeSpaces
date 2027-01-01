# LLMSafeSpaces

**Agents need a home, not a sandbox.** Ephemeral agent sandboxes — E2B, Daytona, the managed agent runtimes — hand an agent a disposable VM whose filesystem ends when the session does. LLMSafeSpaces is the opposite bet: a **self-hosted Kubernetes platform where every agent gets a persistent home** — a PVC-backed `/workspace` on your own cluster. Suspending a workspace deletes the pod and keeps the PVC; resuming brings the pod back with the session history intact. The agent's work survives, because the home survives.

Licensed **AGPL-3.0-or-later** — free to run, study, modify, and self-host. The [License FAQ](#license-faq) answers the questions this always raises: internal use, modified copies, hosted offerings, commercial licensing.

![The LLMSafeSpaces demo: a chat exchange, the workspace suspended mid-turn, then resumed — with both turns of session history still on screen](docs/assets/demo.gif)

*~21 s: prompt → the agent works → suspended mid-turn → resumed → it remembers. Captured from the real frontend with fixture API data ([how it was made, what's real](docs/assets/README.md)); the suspend → resume → history-survives behavior it depicts is what `local/test.sh` asserts against a real kind cluster.*

## Try it — three commands

Prerequisites: **Docker** and **kind** (`make demo` also drives kubectl, Helm, curl, and python3, and stops loudly if any is missing).

```bash
git clone https://github.com/lenaxia/LLMSafeSpaces && cd LLMSafeSpaces
LLM_BASE_URL=https://your-llm-gateway/v1 LLM_API_KEY=sk-... LLM_MODEL=default make demo
open http://localhost:3000
```

- `make demo` bootstraps a kind cluster, builds and loads the images, deploys the full stack (API, controller, web UI) with Helm, creates a demo workspace, drives one real chat exchange, then **suspends and resumes it** — the printed banner shows session history surviving the round trip. The browser URL (`http://localhost:3000` by default) is printed at the end, and the port-forwards stay up until you stop them (`make demo-teardown` removes the forwards and the cluster).
- Without `LLM_*` variables the cluster still boots and the UI still opens; the chat and the persistence moment are skipped loudly — re-run with credentials set.
- Full documentation: **[https://lenaxia.github.io/LLMSafeSpaces/](https://lenaxia.github.io/LLMSafeSpaces/)** — start with [Getting started](https://lenaxia.github.io/LLMSafeSpaces/getting-started/quickstart/), then [Installation](https://lenaxia.github.io/LLMSafeSpaces/operator/installation/) for a production Helm deploy.

---

## Why a home, not a sandbox

The ephemeral-sandbox pattern is built for **code execution**: run the AI-generated snippet, return the output, throw the VM away. It is the right tool for data analysis, codegen evals, and untrusted-script isolation — [below](#comparison-when-is-a-disposable-sandbox-the-right-answer) we say plainly when *their* model is the better fit.

It is the wrong shape for an **agent that works**: an agent that edits files across days, accumulates project state, and needs its environment (and its memory — session history) to outlive any single session. LLMSafeSpaces gives every agent:

- **A persistent workspace.** Each workspace is a Kubernetes `Workspace` CRD: a pod running [`opencode serve`](https://opencode.ai/docs/server/) (a headless HTTP agent server) with a PVC mounted at `/workspace`. Suspend deletes the pod and retains the PVC; resume re-creates the pod and reattaches it — session history (stored in `/workspace/.local/opencode`) survives. Resuming is a re-attach, not a rebuild: ~13–19 s measured on the kind e2e suite with cold overlay images, faster when the node has them cached.
- **Your cluster, your data plane.** Deploys via Helm to any Kubernetes cluster (kind for a laptop, a managed cluster for a team). Nothing leaves your infrastructure.
- **Multi-tenant isolation.** Hardened pod security contexts, optional gVisor kernel isolation, per-tenant resource quotas, default-deny NetworkPolicies.
- **An encrypted secret store.** Per-user DEK (AES-256-GCM); the platform never stores plaintext credentials, and workspace credentials live only in Kubernetes Secrets.
- **Bring your own model.** Bind any LLM provider credential to a workspace (a LiteLLM gateway, OpenAI, Anthropic, Bedrock — provider-agnostic); free-tier opencode Zen models also work out of the box, reached directly from the pod (see [Inference](#inference)).
- **Programmatic surfaces.** REST + SSE API, client SDKs (Go, TypeScript, Python, Java, VS Code), and a built-in **MCP server** — any MCP-compatible client can drive workspaces.

## Comparison: when is a disposable sandbox the right answer?

Honest row-by-row, checked against each product's public documentation (December 2026; their claims in quotes are theirs):

| | **LLMSafeSpaces** | **E2B** | **Daytona** | **Managed agent runtimes** (e.g. Codex cloud, Copilot coding agent) |
|---|---|---|---|---|
| What it is | Self-hosted platform giving each agent a persistent home on Kubernetes | Open-source (Apache-2.0) SDK/infra for running AI-generated code in isolated cloud sandboxes, sold as a managed cloud | Platform for AI code execution — "sandboxes ... spinning up in under 90 ms", stateful snapshots across sessions | Vendor-operated coding agents: the task runs in the vendor's cloud, results in the vendor's product |
| Where it runs | Your Kubernetes cluster | Their cloud (SDK + API key) | Their platform (the open-source core repo is no longer maintained as of June 2026 — development moved to a private codebase) | Their cloud only — no self-hosting |
| State model | PVC-backed `/workspace`; suspend deletes the pod, keeps the PVC; session history survives pod deletion | Sandboxes are timeout-bounded ("up to 24 hours (Pro) or 1 hour (Hobby)"); pause/resume snapshots preserve full state "until you kill it, or until a paused retention you set runs out" | Sandbox state plus snapshot-based persistence across sessions ("unlimited persistence" — their wording) | Task environments are ephemeral; history lives inside the vendor's product |
| Who operates the infra | You (that is the point) | They do | They do | They do |
| License / openness | AGPL-3.0-or-later — self-host forever, fork freely | SDK/infra repo Apache-2.0; the cloud is a paid service | Public repo archived ("as is and without support"); product is commercial | Proprietary |
| **When to use theirs** | — | **You want zero-ops, API-first, ephemeral code execution** (data analysis, codegen evals, untrusted scripts) and genuinely don't want any infrastructure. If the sandbox *should* be disposable, theirs is the better fit. | **You want managed sandboxes with very fast cold starts and snapshot persistence without operating Kubernetes.** | **You just want the coding task done** and are fine with the vendor's runtime, data plane, and pricing. |

What they do better, plainly: zero infrastructure, seconds-to-first-sandbox, polished SDK ergonomics, elastic scale on someone else's bill. If your workload is short-lived code execution and statelessness is fine, use them — no architecture needed. If the agent's environment must **persist**, on **your** infrastructure, under a license that can't be revoked — that is what this project is.

## Architecture

```
┌─────────────────────────────────────────────────────────────────────┐
│  Clients (REST / SSE / MCP)                                         │
│         │                                                            │
│         ▼                                                            │
│  ┌──────────────────────────────────────────────────────────────┐   │
  │  │  LLMSafeSpaces API (Gin, stateless, horizontally scalable)    │   │
  │  │  - Auth (JWT + API keys + HttpOnly cookies)                   │   │
  │  │  - Workspace CRUD + lifecycle (activate/suspend/restart)      │   │
  │  │  - Reverse proxy to workspace pods (basic auth, IP refresh)   │   │
  │  │  - Secrets management (encrypted at rest store)              │   │
  │  │  - Provider credentials (admin + user, auto-apply rules)     │   │
  │  │  - Settings (admin instance + user preferences)              │   │
  │  │  - Session management, SSE events, terminal proxy            │   │
│  └─────────────────────┬────────────────────────────────────────┘   │
│                        │ K8s API                                     │
│                        ▼                                             │
│  ┌──────────────────────────────────────────────────────────────┐   │
  │  │  Controller (controller-runtime)                              │   │
  │  │  - Reconciles Workspace CRD (pod lifecycle, PVC, credentials) │   │
  │  │  - Validating webhooks for Workspace + RuntimeEnvironment     │   │
  │  │  - Health monitoring via workspace-agentd sidecar             │   │
│  └─────────────────────┬────────────────────────────────────────┘   │
│                        │                                             │
│                        ▼                                             │
│  ┌──────────────────────────────────────────────────────────────┐   │
│  │  Workspace Pods (one per active Workspace CRD)                │   │
│  │  - init: workspace-setup + credential-setup                   │   │
│  │  - main: opencode serve --hostname 0.0.0.0 --port 4096        │   │
│  │  - sidecar: workspace-agentd (health probes, session metadata)│   │
│  │  - mounts: PVC at /workspace, secret as /sandbox-cfg          │   │
│  └──────────────────────────────────────────────────────────────┘   │
│                                                                      │
│  ┌─────────────────┐  ┌─────────────────┐                           │
│  │ PostgreSQL      │  │ Redis / Valkey  │                           │
│  │ (users, keys,   │  │ (rate limit,    │                           │
│  │  secrets,       │  │  cache, lockout,│                           │
│  │  settings)      │  │  DEK cache)     │                           │
│  └─────────────────┘  └─────────────────┘                           │
└──────────────────────────────────────────────────────────────────────┘
```

### Custom Resource Definitions

Three CRDs in the `llmsafespaces.dev/v1` API group:

| Kind | Scope | Short | Purpose |
|------|-------|-------|---------|
| `Workspace` | Namespaced | `ws` | PVC-backed persistent environment + pod running `opencode serve` |
| `RuntimeEnvironment` | Cluster | `rte` | Mapping from runtime name → container image |
| `InferenceRelay` | Cluster | `irelay` | Managed fleet of relay VMs (AWS/OCI/GCP) that proxy free-tier inference — **experimental, feature-gated, not for production**; see [Appendix A: Inference Relay (experimental)](#appendix-a-inference-relay-experimental) |

### Lifecycle

```
Workspace: Pending → Creating → Active → Suspending → Suspended → Resuming → Active
                       │                   ↘           ↘           ↘
                       │                     Terminating            Terminating
                       │                         ↘                     ↘
                       └──→ Failed            Terminated             Terminated
```

Nine phases: `Pending`, `Creating`, `Active`, `Suspending`, `Suspended`, `Resuming`, `Terminating`, `Terminated`, `Failed`.

Suspending a workspace deletes the pod but retains the PVC. Activating a suspended workspace re-creates the pod, which reattaches to the existing PVC so opencode session history (stored in `/workspace/.local/opencode`) survives suspend/activate.

### Inference

Two ways to give an agent its model, both first-class:

- **Bind a provider credential.** Create an encrypted secret with your LLM API key (LiteLLM gateway, OpenAI, Anthropic, Bedrock — provider-agnostic) and bind it to the workspace; the platform injects it into the agent's config.
- **Free-tier opencode Zen models, reached directly (default).** Workspace pods call `https://opencode.ai/zen/v1` directly using opencode's built-in `public` anonymous key — no configuration required; this is what ships with the chart out of the box.

The self-hosted multi-cloud relay fleet (`InferenceRelay` CRD, Epic 42) is an **experimental** alternative IP-rotation path — it is not the default and not for production. See [Appendix A: Inference Relay (experimental)](#appendix-a-inference-relay-experimental).

---

## REST API

All endpoints are JSON. Authentication is via `Authorization: Bearer <jwt-or-api-key>`.

### Auth

| Method | Path | Description |
|--------|------|-------------|
| `GET` | `/api/v1/auth/config` | Feature flags (registration enabled, OIDC, instance name, MOTD) |
| `POST` | `/api/v1/auth/register` | Create a user, returns `{token, user}` |
| `POST` | `/api/v1/auth/login` | Returns `{token, user}` on valid credentials |
| `POST` | `/api/v1/auth/logout` | Revoke JWT, clear cookie |
| `GET` | `/api/v1/auth/me` | Current user info |
| `POST` | `/api/v1/auth/api-keys` | Create a new `lsp_…` API key |
| `GET` | `/api/v1/auth/api-keys` | List the caller's API keys (secret stripped) |
| `DELETE` | `/api/v1/auth/api-keys/:id` | Revoke an API key |

### Workspaces

| Method | Path | Description |
|--------|------|-------------|
| `GET` | `/api/v1/workspaces` | List the caller's workspaces (paginated) |
| `POST` | `/api/v1/workspaces` | Create a workspace |
| `GET` | `/api/v1/workspaces/:id` | Get one workspace |
| `PUT` | `/api/v1/workspaces/:id` | Rename a workspace |
| `DELETE` | `/api/v1/workspaces/:id` | Delete (and its PVC) |
| `POST` | `/api/v1/workspaces/:id/suspend` | Suspend (retain PVC, delete pod) |
| `POST` | `/api/v1/workspaces/:id/activate` | Activate (resume if suspended, auto-suspend oldest if at cap) |
| `POST` | `/api/v1/workspaces/:id/restart` | Restart the workspace pod |
| `GET` | `/api/v1/workspaces/:id/status` | Get phase + conditions + credential state + agent health |
| `POST` | `/api/v1/workspaces/:id/agent/reload` | Hot-reload agent credentials without pod restart |
| `POST` | `/api/v1/workspaces/:id/uploads` | Upload a file to the workspace PVC (`multipart/form-data`, field `file`; 25 MiB cap; returns `{path, name, size}` — see [File Attachments](README-LLM.md#file-attachments-epic-68) in README-LLM) |

### Session Management

| Method | Path | Description |
|--------|------|-------------|
| `GET` | `/api/v1/workspaces/:id/sessions` | List sessions (with backfill from agent) |
| `POST` | `/api/v1/workspaces/:id/sessions/new` | Ensure an active session exists |
| `PUT` | `/api/v1/workspaces/:id/sessions/:sessionId/title` | Rename a session |
| `PUT` | `/api/v1/workspaces/:id/sessions/:sessionId/seen` | Mark session as seen |
| `GET` | `/api/v1/workspaces/:id/sessions/active` | List active session IDs + max capacity |
| `GET` | `/api/v1/workspaces/:id/sessions/orphaned` | List orphaned sessions (history-bearing, confirmed gone at the harness; excluded from the session quota) |
| `POST` | `/api/v1/workspaces/:id/sessions/orphaned/purge` | Purge orphaned sessions (optional `sessionIds`; each re-probed, live sessions skipped) |

### Sessions (proxied to opencode)

These endpoints are reverse-proxied to the workspace pod's `opencode serve` instance on port 4096. The proxy injects HTTP basic auth for opencode automatically.

| Method | Path | Description |
|--------|------|-------------|
| `POST` | `/api/v1/workspaces/:id/sessions/:sessionId/message` | Send a message; wait for the assistant reply (`files` rejected — use `/prompt`) |
| `POST` | `/api/v1/workspaces/:id/sessions/:sessionId/prompt` | Send a message asynchronously; optional `files[]` composes the attachment manifest |
| `GET` | `/api/v1/workspaces/:id/sessions/:sessionId/message` | Fetch session history |
| `GET` | `/api/v1/workspaces/:id/sessions/:sessionId` | Get a single session |
| `POST` | `/api/v1/workspaces/:id/sessions/:sessionId/abort` | Abort a running session |
| `DELETE` | `/api/v1/workspaces/:id/sessions/:sessionId` | Delete a session |
| `GET` | `/api/v1/workspaces/:id/session-events` | SSE event stream (platform events; session state via `/contract-events`) |

### Questions & Permissions (proxied to opencode)

| Method | Path | Description |
|--------|------|-------------|
| `GET` | `/api/v1/workspaces/:id/question` | List pending agent questions |
| `POST` | `/api/v1/workspaces/:id/question/:requestID/reply` | Answer a question |
| `POST` | `/api/v1/workspaces/:id/question/:requestID/reject` | Reject a question |
| `GET` | `/api/v1/workspaces/:id/permission` | List pending permission requests |
| `POST` | `/api/v1/workspaces/:id/permission/:requestID/reply` | Reply to a permission request |

### Events

| Method | Path | Description |
|--------|------|-------------|
| `GET` | `/api/v1/events` | User-scoped SSE event stream |
| `POST` | `/api/v1/users/me/agents/reload` | Bulk reload agent credentials |

### Secrets

| Method | Path | Description |
|--------|------|-------------|
| `POST` | `/api/v1/secrets` | Create an encrypted secret |
| `GET` | `/api/v1/secrets` | List secrets (metadata only, never values) |
| `GET` | `/api/v1/secrets/audit` | Get audit log |
| `GET` | `/api/v1/secrets/:id` | Get secret metadata |
| `PUT` | `/api/v1/secrets/:id` | Update secret value |
| `DELETE` | `/api/v1/secrets/:id` | Delete a secret |
| `POST` | `/api/v1/secrets/:id/reveal` | Decrypt and reveal secret value |
| `GET` | `/api/v1/secrets/:id/bindings` | Get secret's workspace bindings |
| `PUT` | `/api/v1/workspaces/:id/bindings` | Set which secrets are bound to a workspace |
| `GET` | `/api/v1/workspaces/:id/bindings` | List bound secrets |
| `POST` | `/api/v1/workspaces/:id/reload-secrets` | Live-reload secrets into workspace pod |

### Workspace Environment

| Method | Path | Description |
|--------|------|-------------|
| `PUT` | `/api/v1/workspaces/:id/env` | Set workspace environment variables |
| `GET` | `/api/v1/workspaces/:id/env` | Get workspace environment variables |
| `DELETE` | `/api/v1/workspaces/:id/env/:name` | Delete a workspace environment variable |
| `GET` | `/api/v1/workspaces/:id/models` | List available models for workspace |
| `PUT` | `/api/v1/workspaces/:id/model` | Set default model for workspace |

### Terminal

| Method | Path | Description |
|--------|------|-------------|
| `POST` | `/api/v1/workspaces/:id/terminal/ticket` | Get a terminal ticket (JWT) |
| `GET` | `/api/v1/workspaces/:id/terminal` | WebSocket terminal proxy |

### Admin Provider Credentials

| Method | Path | Description |
|--------|------|-------------|
| `POST` | `/api/v1/admin/provider-credentials` | Create admin credential set |
| `GET` | `/api/v1/admin/provider-credentials` | List admin credential sets |
| `GET` | `/api/v1/admin/provider-credentials/:id` | Get one admin credential set |
| `PUT` | `/api/v1/admin/provider-credentials/:id` | Update an admin credential set |
| `DELETE` | `/api/v1/admin/provider-credentials/:id` | Delete an admin credential set |
| `POST` | `/api/v1/admin/provider-credentials/:id/auto-apply` | Create auto-apply rule |
| `GET` | `/api/v1/admin/provider-credentials/:id/auto-apply` | List auto-apply rules |
| `DELETE` | `/api/v1/admin/provider-credentials/:id/auto-apply/:targetType/:targetId` | Delete auto-apply rule |

### User Provider Credentials

| Method | Path | Description |
|--------|------|-------------|
| `POST` | `/api/v1/provider-credentials` | Create a user credential |
| `GET` | `/api/v1/provider-credentials` | List user credentials |
| `GET` | `/api/v1/provider-credentials/:id` | Get one user credential |
| `DELETE` | `/api/v1/provider-credentials/:id` | Delete a user credential |
| `GET` | `/api/v1/provider-credentials/:id/bindings` | List credential's workspace bindings |
| `POST` | `/api/v1/provider-credentials/:id/bind/:workspaceId` | Bind credential to workspace |
| `DELETE` | `/api/v1/provider-credentials/:id/bind/:workspaceId` | Unbind credential from workspace |

### Settings

| Method | Path | Description |
|--------|------|-------------|
| `GET` | `/api/v1/admin/settings` | Get all instance settings (admin only) |
| `GET` | `/api/v1/admin/settings/schema` | Get settings schema (admin only) |
| `PUT` | `/api/v1/admin/settings/:key` | Update an instance setting |
| `GET` | `/api/v1/users/me/settings` | Get current user's settings |
| `GET` | `/api/v1/users/me/settings/schema` | Get user settings schema |
| `PUT` | `/api/v1/users/me/settings/:key` | Update a user setting |

### Account

| Method | Path | Description |
|--------|------|-------------|
| `POST` | `/api/v1/account/rotate-key` | Rotate encryption key |
| `POST` | `/api/v1/account/change-password` | Change password |
| `POST` | `/api/v1/account/recover` | Recover account |

---

## REST API walkthrough

### 1. Authenticate

```bash
API=http://localhost:8080

# Register a new user (returns a JWT)
curl -X POST "$API/api/v1/auth/register" \
  -H "Content-Type: application/json" \
  -d '{"email":"alice@example.com","password":"hunter2hunter2","username":"alice"}'

# Or, login if already registered
TOKEN=$(curl -sX POST "$API/api/v1/auth/login" \
  -H "Content-Type: application/json" \
  -d '{"email":"alice@example.com","password":"hunter2hunter2"}' \
  | jq -r '.token')
```

### 2. Create a workspace

```bash
WS=$(curl -sX POST "$API/api/v1/workspaces" \
  -H "Authorization: Bearer $TOKEN" \
  -H "Content-Type: application/json" \
  -d '{"name":"my-workspace","runtime":"base","storageSize":"1Gi"}' \
  | jq -r '.id')
echo "workspace: $WS"
```

### 3. Store an LLM provider credential

Create a secret with your LLM provider API key, then bind it to the workspace:

```bash
SECRET_ID=$(curl -sX POST "$API/api/v1/secrets" \
  -H "Authorization: Bearer $TOKEN" \
  -H "Content-Type: application/json" \
  -d '{
    "name": "my-llm-key",
    "type": "llm-provider",
    "value": "{\"providerID\":\"litellm\",\"apiKey\":\"sk-...\",\"baseURL\":\"https://your-llm-gateway/v1\"}"
  }' | jq -r '.id')

curl -sX PUT "$API/api/v1/workspaces/$WS/bindings" \
  -H "Authorization: Bearer $TOKEN" \
  -H "Content-Type: application/json" \
  -d "{\"secretIds\":[\"$SECRET_ID\"]}"
```

See the Secrets API above for full credential management.

### 4. Activate the workspace

```bash
curl -X POST "$API/api/v1/workspaces/$WS/activate" \
  -H "Authorization: Bearer $TOKEN"

# Wait for it to come up
while [ "$(curl -s -H "Authorization: Bearer $TOKEN" \
    "$API/api/v1/workspaces/$WS/status" | jq -r .phase)" != "Active" ]; do
  sleep 2
done
```

### 5. Drive a session

```bash
# Create a session
SID=$(curl -sX POST "$API/api/v1/workspaces/$WS/sessions/new" \
  -H "Authorization: Bearer $TOKEN" \
  -H "Content-Type: application/json" \
  | jq -r '.sessionId')

# Send a prompt
curl -X POST "$API/api/v1/workspaces/$WS/sessions/$SID/message" \
  -H "Authorization: Bearer $TOKEN" \
  -H "Content-Type: application/json" \
  -d '{
    "model":   {"providerID":"litellm","modelID":"default"},
    "parts":   [{"type":"text","text":"Reply with exactly the word: PONG"}]
  }' \
  | jq '.parts[] | select(.type=="text") | .text'

# → "PONG"
```

### 6. Suspend / activate

Suspending the workspace deletes the pod but keeps the PVC. Activating re-creates the pod. Session history (stored in the PVC) survives.

```bash
curl -X POST "$API/api/v1/workspaces/$WS/suspend" \
  -H "Authorization: Bearer $TOKEN"

curl -X POST "$API/api/v1/workspaces/$WS/activate" \
  -H "Authorization: Bearer $TOKEN"
```

---

## Repository Layout

```
api/                     # Go API service (Gin) + MCP server
  cmd/api/               # API server entrypoint
  internal/
    handlers/            # Reverse proxy, secrets, settings, credentials, activity, events
    middleware/          # Auth, rate limit, CORS, security, validation, admin guard, etc.
    services/            # Auth, Workspace, Database, Cache, RateLimit, Metrics, SessionIndex
    server/router.go     # Gin route table
    mocks/               # Service mocks for tests

cmd/
  workspace-agentd/      # Sidecar binary for workspace pods (health probes, session metadata, secret reload)
  relay-router/          # In-cluster HTTP router distributing traffic across relay VMs (Epic 42, experimental)
  relay-proxy/           # Reverse proxy binary run on each relay VM, token-gated (Epic 42, experimental)
  mcp/                   # MCP server entrypoint (imports pkg/mcp)
  redact/                # Redact binary entrypoint (imports pkg/redact)
  repolint/              # Repository layout linter (imports pkg/repolint)
  seal-key/              # Key sealing utility (AES-256-GCM passphrase wrapping)

controller/              # Kubernetes operator (controller-runtime)
  internal/
    workspace/           # Workspace reconciler (pod lifecycle, PVC, credentials, health)
    relay/               # InferenceRelay reconciler + AWS/OCI/GCP drivers, cloud-init, health, rotation (Epic 42, experimental)
    webhooks/            # Validating webhooks (Workspace, RuntimeEnvironment, per-tenant quota)
    common/              # Leader election, metrics, utilities

frontend/                # React 19 + TypeScript + Vite SPA

runtimes/                # Container images
  base/                  # opencode + redact + workspace-agentd + entrypoints
  python/, nodejs/, go/  # Language-specific extensions

pkg/                     # Shared Go packages
  apis/llmsafespaces/v1/  # CRD Go types (Workspace, RuntimeEnvironment)
  agent/                 # Agent runtime abstraction and registry (opencode, claude-code, codex)
  agentd/                # Workspace-agentd sidecar types and in-pod secret materializer
  secrets/               # encrypted secret store (key wrapping, encryption, audit)
  settings/              # Declarative settings schema + services
  kubernetes/            # K8s client with leader election + typed CRD access
  mcp/                   # MCP server + client
  redact/                # Secret redaction pipeline
  repolint/              # Repository layout linter (migration numbering, CRD drift)
  validation/            # Shared validation (secret names)
  types/                 # API DTOs

helm/     # Helm chart (API, controller, frontend, CRDs, RBAC, webhooks)
sdks/                    # Client SDKs (Go, TypeScript, Python, Java, VS Code extension)
local/                   # bootstrap.sh, test.sh, teardown.sh, demo.sh for kind
design/                  # Architecture and design docs (0021_evolution-v2.md is authoritative)
```

---

## Development

### Prerequisites

- Go 1.26+
- Docker
- A Kubernetes cluster (or `kind`) and `kubectl`
- Helm 3 (for the deployment chart)
- Node.js 22+ (for the frontend)

### Run all tests

```bash
go test -timeout 90s -race ./...
```

### TLA+ model checking

The platform's two core distributed mechanisms (the SprintBoard orchestration
engine and session-state propagation) are pinned by TLA+ models in `spec/tla/`,
machine-checked with TLC (complete bounded state-space exploration). A CI lane
runs every model on PRs touching `spec/tla/**` and nightly on all models; any
invariant/property violation or state-space bound breach fails the build loudly
(`.github/workflows/tla-model-checking.yml`; the bounds live in
`spec/tla/models.tsv`). The current state counts and the model invariants are
documented in `spec/tla/README.md`.

Run the same checks locally:

```bash
make tla
```

### Local end-to-end on kind

```bash
cd local

# Bootstrap a kind cluster, build images, deploy LLMSafeSpaces
./bootstrap.sh

# Run the e2e suite (9 tests). Set LLM_* env vars to enable the prompt
# round-trip and session-history persistence checks.
LLM_BASE_URL=https://your-llm/v1 \
LLM_API_KEY=sk-... \
LLM_MODEL=default \
./test.sh

# Tear down
./teardown.sh
```

### Build container images

```bash
# API
docker build -f api/Dockerfile -t llmsafespaces/api:dev .

# Controller
docker build -f controller/Dockerfile -t llmsafespaces/controller:dev .

# Base runtime (opencode + redact + workspace-agentd + entrypoints)
docker build -f runtimes/base/Dockerfile -t llmsafespaces/runtime-base:dev runtimes/base

# Frontend
docker build -f frontend/Dockerfile -t llmsafespaces/frontend:dev frontend

# relay-router (in-cluster; run via the Helm chart's relay-router Deployment)
docker build -f cmd/relay-router/Dockerfile -t llmsafespaces/relay-router:dev cmd/relay-router
```

The relay-proxy binary for relay VMs is cross-compiled (not containerized) — `make relay-bin` produces `deploy/relay-proxy-{arm64,amd64}` for cloud-init distribution.

CI builds and pushes these to `ghcr.io/lenaxia/llmsafespaces/{api,controller,base,frontend}:dev` on every push to `main` (see `.github/workflows/ci.yml`).

---

## Security

- **Pod hardening**: read-only root, `runAsNonRoot`, drop all capabilities, no privilege escalation, AppArmor + seccomp profiles
- **Container-runtime isolation**: optional gVisor (`runsc`) RuntimeClass (Epic 51) for kernel-level isolation of tenant pods; enabled via `gvisor.defaultRuntimeClass`, with per-workspace opt-out via `spec.runtimeClass`
- **Per-tenant resource quotas**: validating admission webhook (Epic 51 S51.2) keyed on the `llmsafespaces.dev/tenant` pod label — caps workspaces / CPU / memory per tenant; disabled by default
- **Encrypted secret store**: user secrets encrypted with per-user DEK (AES-256-GCM), derived from password via HKDF-SHA256. Platform never stores plaintext.
- **Master KEK delivery**: the server root key (root of trust for credential encryption) is projected as a read-only file mount (`/var/run/secrets/llmsafespaces/master-secret`), not an env var, eliminating `/proc/1/environ` exposure (Epic 50 US-50.1). Legacy env delivery remains as an opt-in for non-Helm deploys.
- **Workspace credentials** stored exclusively as Kubernetes Secrets — never in PostgreSQL, Redis, or logs
- **Egress filtering** via NetworkPolicies (configurable per Workspace)
- **API hardening**: rate limiting (Redis-backed, configurable via admin settings), account lockout, restrictive CORS defaults, JWT cache hashing, no token-in-query-string
- **Secret redaction**: 16-rule regex pipeline (`pkg/redact`) used by the runtime to scrub credentials from agent stdout
- **Audit logging**: every secret operation recorded in append-only audit log

See `design/0027_2026-05-24_security-policy-v21.md`, `design/stories/epic-50-master-kek-hardening/README.md`, and `design/0021_2026-05-21_evolution-v2.md` §9 for the full threat model.

---

## License FAQ

LLMSafeSpaces is licensed under the **GNU Affero General Public License v3.0 or later** (AGPL-3.0-or-later). See [LICENSE](LICENSE) and [NOTICE](NOTICE). The AGPL grants everyone the right to run, study, modify, and redistribute the software; its distinctive provision (§13, "Remote Network Interaction") closes the hosting loophole: **if you run a modified version as a network service, the users who interact with it remotely are entitled to the corresponding source.**

A summary of what that means in practice:

**I just want to run this for my own team, on our own cluster. Is the AGPL a problem?**
No. That is the intended use. The AGPL imposes no obligation on running the software unmodified for your own purposes — there is nothing to disclose, because nothing was modified.

**I modified LLMSafeSpaces (extra runtime images, my own reconciler changes) and run the patched copy. Do I have to publish my changes?**
If you only ever run it for yourself: no. The moment the modified version is offered over a network, AGPL §13 applies — the users who interact with it remotely must be offered the corresponding source of the running version (your modifications included) under AGPL-compatible terms. Contributing your changes upstream to this repository is welcome but is not required by the license.

**What if I offer it to my users as a hosted service (SaaS-style)?**
That is exactly the §13 case: your users are entitled to the corresponding source of the version you serve. You can comply by releasing it, or take the commercial license (below) if you cannot or prefer not to.

**Does the AGPL claim anything over my workspaces' content — my code, prompts, agent outputs?**
No. The license covers this repository's code. The files, session history, prompts, and generated artifacts in your workspaces are your data; nothing in the AGPL changes their ownership or licensing.

**Can I build a proprietary product with it, and how do I get a commercial license?**
Not without one: a product that incorporates LLMSafeSpaces code becomes an AGPL-covered work. Software that merely talks to the platform over the network (your app calling the REST/MCP API, an SDK client, an MCP client) is a separate program — that is how the shipped SDKs, the web UI, and MCP integrations relate to it. If you need a proprietary derivative, or want a hosted offering without §13 duties, a commercial license is available — contact **safespace@47north.lat** (also in [NOTICE](NOTICE)).

*This FAQ is a summary, not legal advice — the license text in [LICENSE](LICENSE) governs.*

### Commercial license

A commercial license is available for organizations that cannot or do not wish to comply with the AGPL — for example, those who wish to incorporate LLMSafeSpaces into a proprietary product, or offer it as a hosted service without releasing the corresponding source.

Commercial licensing inquiries: **safespace@47north.lat**

Copyright (C) 2026 Michael Kao.

---

## Appendix A: Inference Relay (experimental)

> **Status: experimental — not for production.** The relay fleet is a feature-gated opt-in (`controller.inferenceRelay.enabled`) exploring IP rotation on free-tier inference. The **default and supported path is direct**: workspace pods reach free-tier opencode Zen models directly at `https://opencode.ai/zen/v1` (opencode's built-in `public` anonymous key), or bind a provider credential of your own. Neither involves a relay. Do not deploy the fleet into a production cluster.

Free-tier LLM inference (opencode Zen models) can also be routed through a **self-hosted multi-cloud fleet** (Epic 42, `InferenceRelay` CRD) for operators who want IP rotation on free-tier access. The controller provisions and health-checks relay VMs across AWS (paid primary), OCI (free secondary), and optionally GCP. Workspace pods route through the in-cluster **relay-router** (`cmd/relay-router/`), which distributes traffic across healthy relay VMs over HTTP with per-VM token auth and falls back to direct upstream access when all VMs are down. Each VM runs **relay-proxy** (`cmd/relay-proxy/`), distributed to VMs via cloud-init with SHA-256 verification. Feature-gated behind `controller.inferenceRelay.enabled`. Under `rbac.scope=namespace` (the default) it additionally requires `controller.watchNamespaces` (install-time guard); `rbac.scope=cluster` grants the broader original set.

The Cloudflare Worker relay (Epic 26) was removed in Epic 60 (2026-07): Zen now blocks all Cloudflare Worker egress IPs, making the Worker unreachable. See `design/stories/epic-60-remove-cf-worker-relay/README.md`.

See `design/stories/epic-42-multi-cloud-inference-relay/README.md` for the fleet design.

### Relay Fleet (admin)

Operator setup wizard + status dashboard for the self-hosted multi-cloud relay fleet (Epic 42 / 48). Only registered when the relay admin handler is wired.

| Method | Path | Description |
|--------|------|-------------|
| `GET` | `/api/v1/admin/relay/setup` | Prerequisite checklist (router deployed, CRD installed, provider creds present) |
| `GET` | `/api/v1/admin/relay/status` | Fleet health + per-VM observed state |
| `POST` | `/api/v1/admin/relay/aws-creds` | Store AWS provider credentials (Secret) |
| `POST` | `/api/v1/admin/relay/oci-creds` | Store OCI provider credentials (Secret) |
| `POST` | `/api/v1/admin/relay/gcp-creds` | Store GCP provider credentials (Secret) |
| `POST` | `/api/v1/admin/relay/deploy` | Create/reconcile the `InferenceRelay` CR |
| `POST` | `/api/v1/admin/relay/rotate/:id` | Destroy + reprovision a relay VM |
| `POST` | `/api/v1/admin/relay/pause` | Pause fleet reconciliation |
| `POST` | `/api/v1/admin/relay/resume` | Resume fleet reconciliation |
