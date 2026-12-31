# LLMSafeSpaces — LLM Implementation Guide

> **Repository:** `github.com/lenaxia/llmsafespaces`

**Version:** 1.31
**Last Updated:** 2026-09-21
**Project Status:** Active Development

---

## Table of Contents

1. [Project Overview](#project-overview)
2. [Critical Guidelines & Hard Rules](#critical-guidelines--hard-rules)
3. [Repository Structure](#repository-structure)
4. [Architecture Overview](#architecture-overview)
5. [Relay Config Subsystem](#relay-config-subsystem)
6. [Inference Relay Fleet](#inference-relay-fleet)
7. [Storage Settings](#storage-settings)
8. [Technology Stack](#technology-stack)
9. [Worklog Requirements](#worklog-requirements)
10. [Development Workflow](#development-workflow)
11. [Multi-Agent Workflow](#multi-agent-workflow)
12. [PR Review Guide](#pr-review-guide)
13. [Common Commands](#common-commands)
14. [Testing Requirements](#testing-requirements)
15. [Release Train](#release-train)
16. [Multi-Tenant OIDC SSO](#multi-tenant-oidc-sso)
17. [Cloudflare Turnstile CAPTCHA](#cloudflare-turnstile-captcha)
18. [File Attachments (Epic 68)](#file-attachments-epic-68)
19. [Task Model](#task-model)

---

## Project Overview

**LLMSafeSpaces** is a Kubernetes-first platform for running AI agents securely in isolated sandboxes. Every sandbox runs `opencode serve` as a persistent HTTP server with a PVC-backed persistent workspace. The API acts as a reverse proxy to the agent, supporting both interactive chat and programmatic (MCP/REST) access.

**Core principles:**

- Every sandbox runs an AI agent (`opencode serve`) — no bare code execution
- Every sandbox is workspace-backed — PVC-mounted persistent filesystem at `/workspace`
- Workspaces can be suspended (pod deleted, PVC retained) and resumed (~13–19s measured on the S5 kind suite with BOTH overlay images cold-pulled from the node — run 33402474321; the pre-overlay ~22s figure is superseded)
- Credentials stored exclusively in K8s Secrets — never in PostgreSQL, Redis, or logs
- LLMSafeSpaces is an MCP server — any MCP-compatible client can connect
- Stateless API server — horizontally scalable, no sticky sessions required

**Three deliverables:**

1. `api` — Go API service (Gin) + MCP server — reverse proxy to workspace agents, workspace/credential/secret management, session tracking, event streaming
2. `controller` — Kubernetes operator (controller-runtime) — manages Workspace CRD (pod lifecycle, PVC, credentials, health monitoring via agentd sidecar), validating webhooks for Workspace and RuntimeEnvironment, optional InferenceRelay reconciler (multi-cloud relay fleet, Epic 42)
3. `runtimes` — the base dev-OS image (design 0053: Debian + apt set + mise, no platform binaries) plus the two `FROM scratch` delivery artifacts (agentd, opencode) that the controller pins into every pod

**Optional deployable binaries** (feature-gated, only when the self-hosted relay fleet is enabled): `cmd/relay-router` (in-cluster traffic distributor) and `cmd/relay-proxy` (token-gated reverse proxy run on each relay VM). See [Inference Relay Fleet](#inference-relay-fleet).

**Authoritative design documents:**

- [`design/0021_2026-05-21_evolution-v2.md`](design/0021_2026-05-21_evolution-v2.md) — System architecture. The single source of truth for architecture decisions.
- [`design/0049_2026-08-09_agent-session-contract.md`](design/0049_2026-08-09_agent-session-contract.md) — Agent integration / session contract. Authoritative for how the platform integrates any coding agent (refines §7 of evolution-v2). Epic: [65](design/stories/epic-65-agent-session-contract/README.md).

**Historical design docs (reference only — archived under `design/archive/v1/`):**

- `design/archive/v1/0001_2025-03-05_architecture.md` — System overview, deployment topology, security model
- `design/archive/v1/0003_2025-03-05_controller.md` — Controller specification (CRD types, reconciliation loops)
- `design/archive/v1/0005_2025-03-05_security.md` — Defense-in-depth security model
- `design/archive/v1/0020_2025-03-05_network.md` — Network policy design and egress filtering
- `design/archive/v1/0007_2025-03-05_runtimeenv.md` — Runtime environments

---

## Critical Guidelines & Hard Rules

### 0. Test Driven Development (TDD)

**MANDATORY:** Write tests BEFORE writing functional code. Always.

```
Correct workflow:
1. Write test
2. Run test (must fail)
3. Write minimal code to pass
4. Run test (must pass)
5. Refactor if needed
```

**Test requirements (all are mandatory — none are optional):**

- Multiple happy path tests
- Multiple unhappy path tests (errors, invalid inputs, boundary failures, dependency failures)
- Edge case coverage
- End-to-end integration tests that exercise the real wiring (router → service → K8s/DB/Redis or fakes thereof) — unit tests alone are not sufficient
- Always use `-timeout` when running tests
- Tests must pass before marking work complete

**Definition of done:**

A task is **not** done until it has been demonstrated to be integrated properly via passing e2e/integration tests. "It compiles", "unit tests pass", or "it works in isolation" do not satisfy this requirement. Code that is built but never wired into the live request path is incomplete work.

### 0b. Git Identity: Always the App Identity

**When doing ANY git or `gh` work from inside an LLMSafeSpaces workspace** (commits, pushes, branch creation, API calls), authenticate as the **agentic-actor-coder GitHub App** — never with a personal token, and never embed credentials anywhere. This rule is scoped to LLMSafeSpaces work performed from inside a workspace; when contributing to repositories outside LLMSafeSpaces, follow that project's own credential conventions.

The inputs are provided by the platform: the App's private key lives in `/home/sandbox/.secrets/` (platform-managed, rotates) and the App ID in the `AGENTIC_ACTOR_CODER_APPID` environment variable. Use them to mint short-lived App installation tokens (JWT RS256 → installation access token) and configure git/gh to authenticate that way. Figure out the mechanism for your environment — a credential helper, a gh token env, or direct API auth — as long as the result is App-identity authentication.

- If a helper or wrapper is already present in the environment, plain `git`/`gh` may already comply — verify rather than rebuild.
- Do NOT override with personal tokens, set `GITHUB_TOKEN`/`GH_TOKEN` to non-App credentials for git operations, or paste tokens into remotes.
- Do NOT read, copy, or move the private key out of `.secrets` beyond minting tokens from it — it rotates; handle rotations gracefully (re-glob the key file).
- If App-identity auth genuinely cannot be established, report it and stop — do not improvise alternate credential paths.

### 1. Type Safety First

**Always:**

- Define strongly-typed structs for all data structures
- Create domain types for related fields (see `pkg/types/types.go`)
- Use Go types for all CRD specs and statuses

**Never:**

- Use `map[string]interface{}` for structured data
- Use `interface{}` when the type is known
- Pass untyped data between functions

Maps are acceptable only when parsing external JSON/YAML with unknown structure — and even then, convert to a typed struct immediately.

### 2. Idiomatic Go

- Follow Go conventions throughout
- Use `(value, error)` multiple return pattern
- Avoid global state
- Create custom error types for domain-specific errors (see `api/internal/errors/errors.go`)
- Prefer minimal concurrency; add it only when there is clear, measurable benefit

### 3. Explicit Over Implicit

- Explicit error handling — no swallowed errors
- Explicit type declarations
- No magic or hidden behaviour

### 4. Code Quality

**Engineering principles — every change must be:**

- **SOLID** — single responsibility, open/closed, Liskov-substitutable, interface-segregated, dependency-inverted
- **Robust** — handles failures, partial states, and adversarial inputs without corruption
- **Reliable** — deterministic, repeatable, no flaky behaviour
- **Maintainable** — clear naming, small functions, obvious data flow; the next reader should not need a map
- **Scalable** — no hidden O(n²) loops, no per-request allocations of expensive resources, no global locks on hot paths
- **Performant** — measure before optimising; do not pessimise (e.g. unnecessary copies, N+1 queries, synchronous I/O on hot paths)
- **Secure** — input validated, outputs sanitised, secrets never logged, least-privilege by default
- **Not over-engineered** — no speculative abstractions, no premature generalisation, no frameworks-for-the-sake-of-frameworks
- **Not overly complex** — prefer the simplest design that satisfies the requirement; if a junior engineer cannot read it, simplify
- **Idiomatic** — follow the conventions of the language and the surrounding codebase (Go idioms here; see Rule 2)
- **Faithful to the ask** — meet the spirit AND the letter of the requirement; do not solve a different problem because it is easier

**Comments and self-documentation:**

- No comments unless strictly necessary and timeless
- Incorrect or outdated comments must be removed or corrected
- Code is self-documenting through clear naming

### 5. Zero Technical Debt

- Do not create adapters for backwards compatibility
- Remove legacy code
- Implement the full final solution
- Never hack tests to pass — fix the root cause
- **No pre-existing errors are acceptable.** "Pre-existing" is not an excuse. If you encounter errors, warnings, or broken behaviour in the codebase — even if you did not introduce them — fix them. We are the only ones working on this codebase; every error is our responsibility. Leave the codebase in a zero-error state after every session.

### 6. Uncertainty Protocol

If uncertain about correct behaviour: **ask the user**. Do not guess, assume, or implement workarounds.

### 7. Assumptions: State, Then Validate

Every non-trivial change rests on assumptions about the system (data shape, caller behaviour, library semantics, deployment environment, ordering, concurrency, error modes, etc.). These assumptions cause most production bugs when they go unstated and unchecked.

**Mandatory protocol:**

1. **State assumptions up front.** Before writing code, list every assumption the change relies on. Write them in the worklog, the PR description, or a comment block at the top of the design discussion. "It is obvious" is not an excuse — write it down.
2. **Validate every assumption.** For each one, identify how you will prove it true:
   - Read the relevant source/spec/doc
   - Run a query, probe the running cluster, or write a quick test
   - Check git history or existing tests
   - Ask the user if it cannot be validated mechanically
3. **If you cannot validate it, do not rely on it.** Either find a way to validate it, redesign so the assumption is unnecessary, or ask the user. Never proceed on an unvalidated assumption.
4. **Record the validation result.** In the worklog, next to each assumption, record what proved it (e.g. "verified via `pkg/kubernetes/client_test.go:142`" or "confirmed by `kubectl get sandbox -o yaml` on cluster X").
5. **Treat failed validations as findings.** A disproved assumption is a bug or design flaw. Surface it; do not work around it silently.

This rule is non-negotiable. The most common failure mode in this codebase has been silent assumption drift — code that "should work" because someone assumed a behaviour that was never true (see worklogs 0030 and 0033 for examples).

### 8. Understand the Architecture First

Before making any change, read the relevant design document(s). Understand how the change fits the overall data flow. Never modify code without knowing why.

Key documents by area:

| Area | Document |
|------|----------|
| **Architecture** | `design/0021_2026-05-21_evolution-v2.md` (authoritative) |
| **Agent integration / session contract** | `design/0049_2026-08-09_agent-session-contract.md` (authoritative for agent integration layer — refines §7 of evolution-v2) |
| Implementation stories | `design/stories/` |
| Security model | `design/0027_2026-05-24_security-policy-v21.md`, `design/0021 §9` |
| Inference relay fleet | `design/stories/epic-42-multi-cloud-inference-relay/README.md` |
| Master KEK hardening | `design/stories/epic-50-master-kek-hardening/README.md` |
| Tenant isolation (gVisor + quotas) | `design/stories/epic-51-tenant-isolation/README.md` |
| System overview (V1) | `design/archive/v1/0001_2025-03-05_architecture.md` |
| Controller + CRDs (V1) | `design/archive/v1/0003_2025-03-05_controller.md` |
| Runtime environments (V1) | `design/archive/v1/0007_2025-03-05_runtimeenv.md` |
| Network policies (V1) | `design/archive/v1/0020_2025-03-05_network.md` |

### 9. Communication Tone

- Neutral, factual, objective
- Not sensational or sycophantic
- Provide honest and critical feedback
- Validate claims with evidence before stating them

### 10. Never Force Push Without Explicit Permission

**NEVER use `git push --force` or `git push --force-with-lease` unless the user has explicitly told you it is okay to force push.**

Force pushing rewrites shared history and can destroy a collaborator's work. The only acceptable scenarios are:

1. The user directly instructs you: "force push" or "push --force"
2. You are fixing a CI-rejected commit (e.g. repolint worklog numbering) and no other collaborator has pulled the broken commit
3. You are working on a private branch that no one else has ever pushed to

**Always prefer `git pull --rebase` + normal `git push` over force pushing.** If you pushed a broken commit, first ask the user if force push is acceptable, describe why it's needed, and wait for confirmation.

### 11. Adversarial Self-Review

After implementing any non-trivial change, **before marking it complete**, conduct a structured adversarial review in three phases.

#### Phase 1: Identify Weaknesses, Gaps, and Failure Modes

Explicitly ask:

1. **Where are the gaps?** What did the design not cover? What edge cases are unhandled? What requirements were omitted?
2. **Where is it weak?** Which parts are fragile, tightly coupled, or depend on implicit ordering?
3. **Where will it fail?** Under what conditions (concurrency, partial failure, invalid state, resource exhaustion, adversarial input) will the implementation behave unexpectedly?
4. **What did I assume without verifying?** Re-read the assumptions list. For each one, ask: "Did I actually validate this, or did I just believe it?"
5. **What would a skeptical reviewer reject?** If someone with no context read this diff, what would they flag?
6. **Why might this code be wrong?** Take the adversarial view — assume the implementation is incorrect or misses the mark, and prove otherwise.

#### Phase 2: Validate Each Finding

For every criticism generated in Phase 1:

1. **Is the finding real?** Re-read the code, re-run the test, reproduce the scenario. Do not take findings at face value.
2. **Is it a bug, a design flaw, or a false alarm?**
   - **Real bug:** Fix it before proceeding. Do not defer.
   - **Design flaw:** Surface with proposed remediation. Do not proceed without addressing.
   - **False alarm:** Document why it is not a real issue (one sentence with evidence). Do not silently dismiss.
3. **If uncertain:** Escalate to the user rather than dismissing or guessing.
4. **Only validated findings make it into the record.** Unvalidated claims, guesses, and assumed-but-unverified assertions are discarded. They have no place in a worklog, PR description, or review report.

#### Phase 3: Remediate or Document

- Real findings must be fixed with regression tests before the change is complete.
- False alarms must be documented with rationale (one sentence is sufficient).
- The change is not ready until Phase 2 returns zero real findings.

This is not optional introspection — it is a mandatory validation gate. Code that has not survived its own adversarial review is not ready for commit.

See also the [Adversarial Assessment](#adversarial-assessment) section in the PR Review Guide for expanded criteria used during pull request review.

### 12. Containment Before Abstraction (External-Dependency Coupling)

This codebase depends on external components it does not own — most notably the AI agent that runs inside every workspace (`opencode serve`). The platform's value is the orchestration, isolation, and multi-tenant control layer, *not* the agent loop. The risk is that knowledge of an external component's implementation details bleeds into platform code (API, controller, services), making every future change a jury-rig and every eventual swap a rewrite.

The rule is about *when* to pay for an abstraction — and it is the opposite of "abstract everything early."

**Containment now (cheap, mandatory):**

- **Keep external-dependency knowledge behind a single seam.** A package, folder, or adapter — not scattered across the codebase. The opencode config-merge semantics, provider-ID model, relay injection, and readyz contract should live in one place. Platform code talks to that seam; it does not know what is behind it.
- **Stop adding new external-component specifics to platform code.** When you write a new feature, ask: "does this line need to know the agent is opencode?" If yes, it belongs behind the seam, not in a service or handler.
- **Containment is not abstraction.** No interface design, no generics, no provider registry. Just a boundary — a folder whose contents are allowed to know the external component, and a small surface the rest of the codebase calls. This is cheap and reversible.

**Do NOT abstract prematurely (the trap):**

- A single consumer tells you nothing about what the interface should look like. Any abstraction designed against one implementation will encode that implementation's shape as if it were universal — and you will refactor the abstraction itself when the second consumer arrives. You pay twice. This is the speculative-abstraction tax Rule 4 prohibits.
- The relay-config subsystem is the canonical example: every accommodation of opencode's config-merge semantics (last-writer-wins, `OPENCODE_CONFIG` always wins, no hot reload, the `agent-config.json` write architecture, the one-shot injector, the 20s stale window) is opencode's behaviour leaking into our design. None of those are *our* requirements. Designing an "agent provider" interface today — against opencode only — would freeze that leakage into a contract we'd then have to break.

**Trigger the real abstraction here (pay the big cost):**

1. **When a second consumer is funded.** The moment a second agent (e.g., Claude Code, a homegrown harness) is scheduled as real work, abstract first, adapter second. A second consumer is the only thing that validates interface shape — writing the second adapter straight onto single-consumer-shaped platform code produces two jury-rigged systems instead of one. This is the highest-leverage moment to spend the money.
2. **When the external component forces a rewrite anyway.** If an opencode breaking change forces a relay-config rewrite, absorb the abstraction cost then — the rewrite cost is already sunk.
3. **When pain recurs in the same seam.** A repeated pattern of jury-rigging the *same* area (e.g., multiple worklogs touching `agent-config.json` handling) is evidence that containment has failed. That is a valid abstraction signal even before a second consumer — but the bar is *recurrence*, not a single inconvenience.

**The test for "is this premature?"**

Before introducing an interface, adapter, or provider abstraction for an external component, answer: *"Do I have at least two concrete consumers, or a forcing rewrite, or demonstrated recurring pain in this seam?"* If none, contain behind a boundary and stop. The abstraction will be cheaper and more correct when one of those is true.

**Scope:** this rule is general — it applies to any external dependency whose internals we accommodate (agents, cloud drivers, relay VM binaries, MCP SDKs). The agent provider is the current primary case because the coupling is deepest there.

---

## Repository Structure

```
llmsafespaces/
├── cmd/           # Top-level binaries (api, mcp, redact, repolint, seal-key, workspace-agentd, relay-router, relay-proxy)
├── api/           # Go API service (Gin) + MCP server — reverse proxy, workspace/credential/secret management
├── controller/    # Kubernetes operator (controller-runtime) — Workspace reconciler, InferenceRelay reconciler, validating webhooks
├── runtimes/      # base/ = dev-OS image; opencode/ = agent delivery artifact (design 0053)
├── pkg/           # Shared packages imported by api/ and controller/ (see CRD type ownership below)
├── mocks/         # Shared test mocks
├── sdks/          # Client SDKs (Go, TypeScript, Python, Java, VS Code extension) from OpenAPI spec
├── frontend/      # React 19 + TypeScript + Vite SPA
├── helm/          # Helm chart (API, controller, frontend, CRDs, RBAC, webhooks, optional relay-router)
├── design/        # Design documents — 0021_evolution-v2.md is authoritative
├── hack/          # Build and code generation scripts
├── local/         # kind bootstrap/test/teardown scripts
├── tests/         # End-to-end integration tests
└── .github/       # CI/CD workflows + AI prompt templates
```

**Before editing:** Read each folder's `README.md` for rules and conventions. Folders missing a `README.md` should have one added.

**CRD type ownership:** `pkg/apis/llmsafespaces/v1/` holds authoritative kubebuilder-annotated CRD types (Workspace, RuntimeEnvironment). `pkg/types/` holds API transfer objects only (request/response DTOs) — not CRD schemas. These must not be merged.

---

## Architecture Overview

```
┌──────────────────────────────────────────────────────────────────────────────┐
│                                                                              │
│   MCP Clients / Browser / REST / SDK                                        │
│         │                                                                    │
│         ▼                                                                    │
│   ┌─────────────────────────────────────────────────────────────────────┐   │
│   │  LLMSafeSpaces API (stateless, horizontally scalable)               │   │
│   │  ┌──────────┐  ┌──────────┐  ┌───────────┐  ┌──────────────────┐  │   │
│   │  │ REST API │  │  SSE     │  │   Auth    │  │  Rate Limiting   │  │   │
│   │  │ (Gin)    │  │ Stream   │  │ JWT+APIKey│  │  + Validation    │  │   │
│   │  └──────────┘  └──────────┘  └───────────┘  └──────────────────┘  │   │
│   │  ┌──────────┐  ┌──────────┐  ┌───────────┐  ┌──────────────────┐  │   │
│   │  │ Workspace│  │  Proxy   │  │  Secrets  │  │  MCP Server      │  │   │
│   │  │ Service  │  │ Handler  │  │  Service  │  │  (stdio/SSE)     │  │   │
│   │  └──────────┘  └──────────┘  └───────────┘  └──────────────────┘  │   │
│   │  ┌──────────┐  ┌──────────┐  ┌───────────┐                         │   │
│   │  │ Database │  │  Cache   │  │  Metrics  │                         │   │
│   │  │ (pgx)    │  │ (Redis)  │  │ (Prom)    │                         │   │
│   │  └──────────┘  └──────────┘  └───────────┘                         │   │
│   └───────────────────────────┬─────────────────────────────────────────┘   │
│                               │ CRD + Secret operations via K8s API         │
│                               ▼                                              │
│   ┌─────────────────────────────────────────────────────────────────────┐   │
│   │  Kubernetes Cluster                                                 │   │
│   │                                                                     │   │
│   │  ┌───────────────────────────────────────────────────────────────┐ │   │
│   │  │  Controller (controller-runtime)                               │ │   │
│   │  │  ┌──────────────────┐  ┌────────────────────────────────────┐ │ │   │
│   │  │  │  Workspace       │  │  Validating Webhooks               │ │ │   │
│   │  │  │  Reconciler      │  │  (Workspace + RuntimeEnvironment)  │ │ │   │
│   │  │  └──────────────────┘  └────────────────────────────────────┘ │ │   │
│   │  └───────────────────────────────────────────────────────────────┘ │   │
│   │                                                                     │   │
│   │  ┌───────────────────────────────────────────────────────────────┐ │   │
│   │  │  Workspace Pods (each runs opencode serve :4096)             │ │   │
│   │  │  ┌──────────────────┐  ┌──────────────────┐                  │ │   │
│   │  │  │ init: workspace- │  │ init: credential- │                  │ │   │
│   │  │  │ setup (packages, │  │ setup (creds →    │                  │ │   │
│   │  │  │ initScript)      │  │ /sandbox-cfg)     │                  │ │   │
│   │  │  ├──────────────────┤  └──────────────────┘                  │ │   │
│   │  │  │ main: opencode serve --hostname 0.0.0.0 --port 4096       │ │   │
│   │  │  │ security: readOnlyRoot, runAsNonRoot, drop ALL caps        │ │   │
│   │  │  └──────────────────────────────────────────────────────────┘  │ │   │
│   │  │  Volumes: PVC at /workspace (subPath:workspace) + /home/sandbox (subPath:home) + /tmp (subPath:tmp) + emptyDir /sandbox-cfg  │ │   │
│   │  └───────────────────────────────────────────────────────────────┘ │   │
│   └─────────────────────────────────────────────────────────────────────┘   │
│                                                                              │
│   ┌─────────────────────┐  ┌─────────────────┐                              │
│   │ PostgreSQL           │  │ Redis            │                              │
│   │ (user metadata,      │  │ (caching, rate   │                              │
│   │  workspace names,    │  │  limiting, DEK    │                              │
│   │  secrets, settings)  │  │  cache)           │                              │
│   └─────────────────────┘  └─────────────────┘                              │
└──────────────────────────────────────────────────────────────────────────────┘
```

### Agent Session Contract (Epic 65 — in implementation; US-65.8 in progress)

The platform is decoupling from opencode via a **platform-owned session contract** (`pkg/session/`) behind a single **adapter seam** (`pkg/agent.Adapter`). This is the single most important architectural change in progress. Full design: [`design/0049_2026-08-09_agent-session-contract.md`](design/0049_2026-08-09_agent-session-contract.md). Epic: [65](design/stories/epic-65-agent-session-contract/README.md).

**Three first-class surfaces consume one contract:**

| Surface | Caller | Model |
|---|---|---|
| Interactive | Web + mobile (structured chat, both first-class) | Streaming, real-time |
| Programmatic | API / SDK / MCP (agent-as-caller) | Request-response, pollable |
| Control-plane | Admin / operator / CI / terminal PTY | Synchronous CRUD |

**The contract (5 part types, forever — validated against opencode, pi, aider, claude-code, strands, eino):**

- `Text` — prose, system messages, compaction notices
- `Reasoning` — model thinking (rendered collapsed)
- `Tool` — every tool call (bash, edit, read, grep, todowrite, task, plan_enter, webfetch — all of them, discriminated by `Name`). Tools are extensible; part types are not.
- `FileChange` — structured unified-diff for a file
- `Custom` — pressure-relief valve for extension-defined semantics (required `Kind` discriminator)

**Discipline rules (enforced by review + repolint):**

1. 5 part types forever. No `PartTodo`, `PartEdit`, `PartSearch` — all tools are `ToolPart`.
2. No agent identifier leaks. The agent's ID lexicon (`que_`/`per_`/`ses_`/`msg_` prefixes) and `patch` part / `opencode-relay` naming stay in `pkg/agent/opencode/`. Enforced by the repolint `agent_id_prefix_literal` rule (#1305): prefix matches/mints outside `pkg/agent/opencode/` (incl. `testdata/` fixtures), `cmd/workspace-agentd/`, `pkg/repolint/`, and the per-file reviewer-sanctioned dispatch fast-path `pkg/mcp/server.go` fail the lint; tolerated leaks carry a reason + issue pointer.
3. Agent-specific operations (rewind, fork, stash) are capability-gated pass-through, not contract types.
4. Cost/usage fields are display-only. Billing is cgroup-based.
5. Diff text is authoritative (`Patch string`), not hunk structs.
6. The client-facing spec (`sdks/openapi.yaml`) carries no agent-coupling markers: `x-opencode-proxy` keys and coupling-phrase descriptions ("tracks upstream", "from opencode", "opencode session object") fail the repolint `spec_coupling_marker` rule (#1305); the top-level `info.description` opencode mention is the single anchored allowlist.

**The AgentConfigWriter seam (US-65.1):** opencode's config-merge quirks (no hot reload, `OPENCODE_CONFIG` always-wins, `disabled_providers` relay injection) have moved behind `Apply(AgentConfigInput) (restartRequired bool, err error)`. Platform code reacts to `restartRequired` without knowing why.

**What this replaces:** the patch-part stripping (`?verbose`), opencode-shape history parsing, inline question/permission translation, and the relay-config fragilities documented in [Relay Config Subsystem](#relay-config-subsystem). The patch-stripping behavior was already gone before the epic (removed 2026-05-26, `3c0b1d52`); US-65.5 deleted its last artifact (the stale `proxy_filter_test.go`). The legacy history parsing left the live request path in US-65.4 — #716 wired the adapter unconditionally, #721 made `GetHistory` adapter-first — and survives only as an adapter-nil fallback. The relay-config fragilities were contained behind `Apply` in US-65.1. Question/permission event translation on the SSE path remains live behind the opencode dialect pending the adapter SSE migration. The frontend's opencode-shape SSE parsing goes when US-65.8 lands.

**When working on agent-integration code, ask:** *"Does this line need to know the agent is opencode?"* If yes, it belongs in `pkg/agent/opencode/`, not in a handler, service, or controller. See [Rule 12](#12-containment-before-abstraction-external-dependency-coupling).

---

### Custom Resource Definitions

The controller manages 3 CRDs in the `llmsafespaces.dev/v1` API group:

| CRD | Kind | Scope | Short | Purpose |
|-----|------|-------|-------|---------|
| `workspace.yaml` | `Workspace` | Namespaced | `ws` | PVC-backed persistent environment + pod running `opencode serve` |
| `runtimeenvironment.yaml` | `RuntimeEnvironment` | Cluster | `rte` | Defines a runtime image (Python, Node.js, Go) |
| `inferencerelay.yaml` | `InferenceRelay` | Cluster | `irelay` | Managed fleet of relay VMs (AWS/OCI/GCP) proxying free-tier inference — feature-gated (`controller.inferenceRelay.enabled`); namespace scope additionally requires `controller.watchNamespaces` (install-time guard) |

Legacy CRDs (Sandbox, SandboxProfile, WarmPool, WarmPod) have been removed. The Workspace CRD absorbs all sandbox and profile functionality. `InferenceRelay` is the only CRD beyond the core Workspace/RuntimeEnvironment pair and is opt-in.

### CRD type ownership

CRD types exist in two locations with strictly separate roles:

| Location | Purpose |
|----------|---------|
| `pkg/apis/llmsafespaces/v1/` | **Authoritative** — kubebuilder-annotated CRD types (Workspace, RuntimeEnvironment), used by both controller and API service |
| `pkg/types/` | **API transfer objects only** — REST request/response shapes (`CreateWorkspaceRequest`, etc.). Not CRD schemas. |

These are intentionally different types. The API types are transfer objects; the CRD types are Kubernetes schemas. They must not be merged.

### Workspace lifecycle

```
Pending → Creating → Active → Suspending → Suspended → Resuming → Active
             │                   ↘           ↘           ↘
             └──→ Failed           Terminating            Terminating
                                      ↘                       ↘
                                    Terminated              Terminated
```

Nine phases: `Pending`, `Creating`, `Active`, `Suspending`, `Suspended`, `Resuming`, `Terminating`, `Terminated`, `Failed`.

Suspend deletes the pod but retains the PVC. Activating a suspended workspace re-creates the pod (~13–19s measured with both overlay images evicted from the node — S5.5; node-cached resumes are faster still. PVC re-attach + opencode boot dominate the remaining cost). Session history in the PVC survives.

### State management: K8s CRD vs PostgreSQL

| Data | Owner | Source of Truth |
|------|-------|-----------------|
| Workspace phase | Controller | K8s CRD status |
| PVC name, pod IP | Controller | K8s CRD status |
| Conditions | Controller | K8s CRD status |
| `status.lastActivityAt` (workspace) | API server (batched, ≤60s flush) | K8s CRD status |
| Workspace display name | API | PostgreSQL |
| User ID ownership | Both | K8s CRD (`spec.owner`) authoritative; PostgreSQL mirrors for query perf |
| Creation/update timestamps | Both | K8s CRD authoritative; PostgreSQL mirrors |
| Credentials | Controller | K8s Secrets (never PostgreSQL) |
| User auth data (passwords, API keys, DEKs) | API | PostgreSQL |
| Encrypted secrets | API | PostgreSQL (encrypted at rest) |
| Settings | API | PostgreSQL |

### Service initialization order

The API service starts dependencies in a specific order with rollback on failure:

```
Metrics → Database → Cache → Auth → Workspace → SessionIndex → Secrets → Settings → ProviderCredentials
```

Shutdown reverses this order.

### Master KEK (server root key)

The master KEK is the root of trust for at-rest encryption: it wraps API-key DEKs, org SSO client secrets, and (via the `AdminKeyDeriver` callback) every admin/org LLM provider credential. Two crypto layers consume it today (Layer 1 `RootKeyProvider` for `api_keys` + `org_sso_configs`; Layer 2 `AdminKeyDeriver` for `provider_credentials`); Epic 50 US-50.2 will unify them under `RootKeyProvider`.

**Delivery (US-50.1, shipped):** projected as a read-only file mount at `/var/run/secrets/llmsafespaces/master-secret` (Helm `masterSecret.deliveryMethod=file`, the default), read via `LLMSAFESPACES_MASTER_SECRET_FILE`. This eliminates `/proc/1/environ` exposure — the previous env-var delivery (`LLMSAFESPACES_MASTER_SECRET`) remains as a deprecated opt-in (`deliveryMethod=env`) for non-Helm deploys. Multi-file colon-separated paths support the future US-50.4 rotation window (active = last ≥32-byte file). See `design/stories/epic-50-master-kek-hardening/README.md`.

### Tenant isolation

Multi-tenant isolation rests on layered controls in a **shared namespace** (no per-tenant namespaces — they don't stop container escape and don't scale to 1,000+ tenants):

| Control | Status | Mechanism |
|---------|--------|-----------|
| Network isolation | Shipped | Chart-level default-deny ingress + RFC1918/CGNAT-filtered egress NetworkPolicies (default posture), with an opt-in destination-allowlist egress mode — data-plane/tooling split — via `networkPolicy.workspaceEgress.mode=allowlist` (#821, Epic 67) |
| Secret scoping | Shipped | `rbac.scope=namespace` default; namespace-scoped Secrets Role |
| Tenant identity | Shipped | `WorkspaceOwner{UserID, OrgID}` on the CRD (`spec.owner` immutable at the workspace webhook); `llmsafespaces.dev/tenant` pod label (OrgID if set, else UserID); `llmsafespaces.dev/owner-user` pod label (always the human owner's UserID — the selector for per-user grants such as the k8s MCP; backfilled in place on running pods) |
| Container-runtime isolation | Opt-in (Epic 51 S51.1) | gVisor (`runsc`) RuntimeClass — the primary control against kernel-exploitation container escape; `--default-runtime-class=gvisor` + `gvisor.defaultRuntimeClass`; per-workspace opt-out via `spec.runtimeClass: "runc"` |
| Per-tenant resource quotas | Opt-in (Epic 51 S51.2) | `PodTenantQuotaValidator` admission webhook keyed on the tenant label — caps max-workspaces / max-cpu-millis / max-memory-mi per tenant; disabled when all limits are 0; fails open on transient errors |

Org-specific quota overrides and billing-tier→quota mapping are deferred to Epic 43. See `design/stories/epic-51-tenant-isolation/README.md`.

### Prompt-path wedge: admission canary + session-aware supervised restart (#2045)

**Symptom:** message POSTs (`POST /session/:id/message`) for ONE session time out on the client while everything else looks green — `/global/health` answers fast, TCP dial succeeds, opencode 401s are quick. This is the wedge class the supervisor's health model structurally cannot see: the per-session prompt pipeline is dead (e.g. `SessionRunState.ensureRunning → SessionPrompt.run` failing with "No user message found in stream") but the HTTP server itself is alive. The Nov 13-15 2026 incident persisted for hours until a manual restart.

**Detection:** agentd counts admission failures — a POST that dies awaiting response headers (client timeout / context deadline) counts; fast provider 4xx refusals and slow-body (successful admission) responses never count. Three failures on the same session inside a 10-minute window declare a wedge suspect: `agentd_message_admission_failures_total{workspace_id}` ticks per failure, `agentd_session_wedge_suspects_total{workspace_id}` per declaration (the turn-resume supervisor's repeated resume failures declare too, logging ERROR with `wedge_suspect=true`).

**Recovery (automatic):** a wedge suspect requests a supervised restart through the same session-aware decision path as the credential/relay/config restart classes — deferred while other sessions are busy (progress-keyed, interrupt-first on stall), at most one fired restart per 30 minutes per workspace (storm guard anchored on the last fire; suppressed requests still count via `workspace_restarts_suppressed_total{reason="prompt_path_wedge"}`). Attribution: `workspace_restarts_total{reason="prompt_path_wedge"}`, the restart-reason marker, and the restart log (reason carries the offending session id(s)). Empirically, post-restart recovery is fast — the incident's manual restart had a probe admitted and real work resumed within ~30s.

**Operator note:** a workspace whose suspects counter grows with suppressed restarts every ~30 minutes has a wedge that survives restarts — the fault is above the process boundary (e.g. persistent session state in opencode.db), and the session itself needs manual surgery (abort, or inspect `opencode.db` per the #1307 runbook) rather than another restart.

---

## Relay Config Subsystem

### Overview

The relay config subsystem manages how `agent-config.json` — the file opencode reads for provider credentials — is built and kept correct across the pod lifetime. Multiple processes write to this file, which has been the source of several confirmed production bugs.

**Volume layout on every workspace pod:**

| Mount | Type | Persists across pod restart? | Owner |
|---|---|---|---|
| `/workspace` | Longhorn PVC (`subPath: workspace`) | Yes | User workspace data, opencode.db, auth.json |
| `/home/sandbox` | Longhorn PVC (`subPath: home`) | Yes | SSH keys, secrets base dir, enricher cache, tool caches |
| `/tmp` | Longhorn PVC (`subPath: tmp`) | Yes — init scripts, package caches; NOT credentials (US-35.7 moved them to tmpfs) | init-script.sh |
| `/sandbox-cfg` | emptyDir (memory, 32Mi) | No — ephemeral per pod, read-only on main container | secrets.json, workspace-config.json, password (from bootstrap) |
| `/sandbox-runtime` | emptyDir (memory, 96Mi, RW) | No — ephemeral per pod, wiped on death | agent-config.json, secrets-env, `secrets-env.rev` (batch revision anchor + apply-guard seq marker, US-70.2), `admin-prompt.md` (merged platform/org/role/user system prompt, #483), `staged-secret-files/` (R2b #1165: canonical bytes + manifest staged by the materializer, served at `GET /v1/spawn-files`), `spawn-files-ledger.json` (R2b delivery ledger — reset deletes ledger−manifest, never directories), symlink targets for SSH/git/secrets/auth.json — all file-class targets WRITTEN BY the uid-1000 consumer (ownership by construction) |
| `/agentd-config` | emptyDir (memory, 8Mi) — **sidecar mode only** | No | `agent-config.json` + `allowed-dirs.json`: RW sidecar (the ConfigWriter), **RO workspace container** — integrity by mount (US-4b, design 0051) |
| `/agentd-secrets` | emptyDir (memory, 16Mi) — **sidecar mode only, never mounted in the workspace container** | No | `secrets-env`, `admin-prompt.md` — absent from uid-1000 space by mount topology (US-4b); the env delta crosses to the child via the supervisor's spawn-time PULL from `/v1/spawn-env` on the sidecar user mux (US-70.1, design 0057 — bounded wait + last-good cache, `spawned_rev` terminal verification, `degraded:spawn_env_unavailable` surfaced healthz → CRD `secretsDelivery`) |

**Key path constants** (`pkg/agentd/types.go`) — single-container defaults; in sidecar mode (US-4b, design 0051) every consumer honors its `LLMSAFESPACES_*_PATH` env override (controller wires `/agentd-config` + `/agentd-secrets` coordinates on the sidecar and init containers):

```
AgentConfigPath  = "/sandbox-runtime/agent-config.json"   (override: LLMSAFESPACES_AGENT_CONFIG_PATH → /agentd-config/agent-config.json)
AdminPromptPath  = "/sandbox-runtime/admin-prompt.md"     ← bootstrap writes merged platform→org→role→user system prompt here; #483 (override: LLMSAFESPACES_ADMIN_PROMPT_PATH → /agentd-secrets/admin-prompt.md)
AllowedDirsPath  = "/sandbox-runtime/allowed-dirs.json"   (override: LLMSAFESPACES_ALLOWED_DIRS_PATH → /agentd-config/allowed-dirs.json)
SecretsBasePath  = "/sandbox-runtime/rt/secrets"   ← deleted by reset() on every reload; tmpfs; UNRELOCATED (tool-consumed, US-35.7 class C) — sidecar re-materializes it 0640/0770 (LLMSAFESPACES_CROSS_UID_FILES)
SecretsEnvPath   = "/sandbox-runtime/secrets-env"  (override: LLMSAFESPACES_SECRETS_ENV_PATH → /agentd-secrets/secrets-env)
```


Note: `/tmp` is a PVC subPath (`subPath: tmp`). US-35.7 moved `agent-config.json` and `secrets-env` off `/tmp` to `/sandbox-runtime` (tmpfs/RAM). `admin-prompt.md` (PR #416 / fix #483) followed — both for at-rest data isolation and because the `credential-setup` init container's `/tmp` is read-only (ReadOnlyRootFilesystem with no writable emptyDir mounted). `$HOME`-relative credential paths (`.ssh`, `.secrets`, `.git-credentials`, `auth.json`) are symlinks created by the init container pointing into `/sandbox-runtime/rt/*`. On pod death, tmpfs is wiped — the PVC retains only dangling symlinks, no plaintext bytes.

**Git credential consumption (#1087):** the runtime image makes git consume the materialized `git-credentials` file directly, decoupling git auth from `gh` and from any session-harness env injection (e.g. `GH_TOKEN`) that suspend/resume does not replay. Two config layers point `credential.helper` at `store --file=/home/sandbox/.git-credentials` (the PVC-side symlink): `/etc/gitconfig` (system level) and `GIT_CONFIG_COUNT`/`GIT_CONFIG_KEY_0`/`GIT_CONFIG_VALUE_0` image ENV (git applies env config *after* the user's `~/.gitconfig`, so a PVC-persisted `gh auth setup-git` block — empty `helper =` reset + gh shim — cannot clear it; the failing shim is skipped and the store helper supplies the materialized token; validated against git 2.39). Defense in depth: env can be scrubbed by user tooling (then `/etc/gitconfig` serves); `/etc/gitconfig` is defeated by the setup-git reset (then env serves). Both layers are gated at image build by `smoke-test.sh`; the cold-boot materialization sequence (bound secret → file → resolving symlink, across a simulated suspend/resume) is gated by `cmd/workspace-agentd/git_creds_boot_test.go`. Harnesses provisioning GitHub auth should bind a `git-credential` secret (host `github.com`) rather than relying on env injection — that is the durable path these layers consume.

**opencode config loading order** (validated from opencode 1.15.12 binary; config-loading shape is stable across versions — the history message-part shape is NOT and is pinned by golden fixtures in `pkg/agent/opencode/testdata/`, see issue #730):

opencode merges config files via recursive deep-merge, last writer wins:
1. Global XDG config: `~/.config/opencode/opencode.jsonc`
2. Project config: `findUp(["opencode.json","opencode.jsonc"], cwd, {rootFirst:true})`
3. `OPENCODE_CONFIG` env var path — **always appended last, always wins**

`OPENCODE_CONFIG=/sandbox-runtime/agent-config.json` is set by the supervisor's spawn seam (`opencodeChildEnv`, `managed_process.go` — design 0053 S3 absorbed the deleted entrypoint's exports; sidecar mode's controller-set value wins by construction). Therefore `agent-config.json` overrides all other config for any key it sets. opencode does **not** hot-reload this file — it is only read at process startup.

**auth.json location** (validated): `XDG_DATA_HOME=/workspace/.local` is controller-injected pod env (design 0053 S3; sidecar sets it, single-container's supervisor spawn seam `opencodeChildEnv` defaults it), so agentd inherits it. `authJSONPath = /workspace/.local/opencode/auth.json` — US-35.7: this path is a symlink to `/sandbox-runtime/rt/auth.json` (tmpfs), created by the init container. Wiped on pod death; no plaintext on PVC at rest.

**Secret batch revisions (US-70.2, design 0057 R1):** exactly one server-side builder (`SecretService.BuildWorkspaceBatch` — session identity absent from batch construction; user entries decrypt via `GetDEKServerSide`, loud per-entry degrade otherwise) produces every batch, stamped with a two-tier revision: `manifest_rev = (seq, manifestHash)` — a per-workspace monotonic counter minted by the `workspace_secret_revisions` row (DB as single writer; replicas never mint) over the decrypt-free tier (binding refs + per-secret **version counters**; `user_secrets`/`provider_credentials`/`mcp_servers` carry value-version columns, bumped on every value-affecting update) — and `batchHash` over the canonical value-bearing bytes (transport integrity + conditional pulls). Entry contract (W12): `(secretId, version, type, name, value)` + stored-only metadata — no timestamps, no derived content. `POST /internal/v1/pod-bootstrap` negotiates `contractVersion: 2`: unchanged `clientManifestHash` → **304 + ETag `<seq>:<manifestHash>`** (zero decrypts); changed → 200 envelope `{entries, revision}`; legacy pods keep receiving today's bare-array response (W15 mixed-fleet pin), and the live-push body stays legacy until demolition. Pods anchor the served revision (`secrets-env.rev` + the staged manifest), apply-guard on `seq` (stale/out-of-order pulls never downgrade; a push overlay drops the anchor back to legacy semantics), and surface `spawned_rev`/`files_rev` as `seq:manifestHash:contentHash` — terminal verification stays self-computed over what the child actually spawned with / what files exist (I4). The reconcile loop that consumes these seqs lands with US-70.3.

---

### Writers of agent-config.json (as of 2026-08-15, post-US-65.1 + boot normalize #857)

Within the agentd process, there is **one** write path to `agent-config.json`, behind a single seam:

| Writer | File | When | Produces |
|---|---|---|---|
| `ConfigWriter.Apply(AgentConfigInput)` | `pkg/agent/opencode/configwriter.go` (behind the `agent.AgentConfigWriter` interface, `pkg/agent/agentconfig.go`) | Boot normalize (unconditional, #857), pre-boot relay, relay injection (~T+7s), credential reloads that stage llm-provider secrets | Complete merged config: providers + model + relay + MCP servers + admin prompt + allowed dirs + the injected platform MCP entry (temp-file + `os.Rename`) |

The **materialize subcommand** (separate process, runs before agentd) writes directly via `FlushProviders` + `applyMCPServersToConfig` (user-staged MCP servers, Epic 53) + `applyWorkspaceConfig` (model key). Once agentd starts, `ensureBootAgentConfig` (`cmd/workspace-agentd/boot_config.go`) constructs the writer — `NewConfigWriter` with the admin-prompt path, allowed-dirs path, and the pre-marshal hook that injects the platform MCP entry — and immediately applies an empty input, stamping the missing platform blocks while preserving the captured sources.

The writer captures the existing on-disk config at construction (`loadExisting()`: provider, model, agent, mode, the TOP-LEVEL `permission` section (the LIVE permission key on pinned opencode — `mode.permissions` is inert), and the `mcp` section — the #857 fix that keeps user-staged MCP servers alive across rebuilds) and merges staged changes from `AgentConfigInput`:
- **Providers** — `Apply` with a `Providers` change (agent-neutral `ProviderEntry` values from `providerInterchangeEntries`, the one harness-keyed selection point), staged on credential reload
- **Model** — captured from the existing file at construction (written by `applyWorkspaceConfig` in the materialize process); no production caller stages a `ModelSelection` through `Apply` today
- **Relay** — `Apply` with a `RelayState`, staged by the pre-boot relay or `startRelayInjector` after successful free-model discovery
- **MCP servers** — `Apply` with an `MCPServerChange` (staged input supersedes the captured on-disk section, including on clear)
- **External-directory permissions** — the allowed-dirs source and the platform permission-tier floor (the 2026-09-19 ruling, design/0060 row A2) render into the TOP-LEVEL `permission.external_directory` key — the LIVE shape on the pinned opencode (the historical `mode.permissions` render was inert; corpse #5). The floor is applied after the operator allows (collisions resolve to the tier); idempotent across rebuilds

`Apply` with nil fields preserves the captured sources. The merged rebuild (`rebuildLocked()`) writes atomically; the writer's `sync.Mutex` serialises concurrent calls.

---

### Known design fragilities (documented, not bugs)

1. **~~Multiple writers of agent-config.json~~ — RESOLVED (US-46.10), then contained behind a seam (US-65.1).** The four-writer design was replaced by a single writer (`pkg/agent/opencode.ConfigWriter`, behind the `agent.AgentConfigWriter` interface) that owns all writes to `agent-config.json`. Callers stage an `AgentConfigInput` and call `Apply` — the writer merges staged changes over its captured sources into a complete config written atomically via temp-file + `os.Rename`. The relay injector, pre-boot relay, boot normalize, and reload handler all go through this one seam; the writer always reflects current state.

2. **Relay-only delivery hardening (design 0061, HOLD — #1548/#1546).** Four mechanisms, no more: (M1) crash-loud arming — enabled-but-unarmable staging exits the controller with code 85 within the 30s startup-guard window (the enable line IS the armed contract; extends the 81/82-agentd, 83/84-opencode ladder); (M2) migration-mode fail-open fallback — absent/expired handoff at batch time delivers the pre-flip raw-key entry + increments `relay_fallback_deliveries_total{workspace,provider_slug}` (the counter IS the stall detector; strict mode = one bool after 7 zero-days); (M3) the posture gate — ONE CI job cold-installing the chart's own shipped defaults (namespace scope, relay-only on, delivery pins) on kind, asserting all-Ready + the armed line + zero forbidden log lines + image-commit==tag-commit; carries the #1546 RBAC fixes (the split keypair rule, the pins list/watch, the flag↔RBAC key-coupling pin, the always-created inferencerelays ClusterRole); (M4) `CredentialsStaged=False` fed by the batch degrade (the one preference item). Rejected with reasons in §9: heartbeat derivation/auto-follow, staleness gauges, separate provenance jobs, flip-manifest systems — detectors ride on work that already happens.
3. **Relay injector re-arm — fetch-failure class resolved (#910), credential-change class open.** The injector's boot window is no longer one-shot-per-pod: on a terminal fetch failure (`fetch_failed`, `no_free_models`, `unhealthy_timeout`, config write failures) the SAME attempt re-arms on a generalized bounded-backoff loop (`cmd/workspace-agentd/rearm_loop.go`: waits double from 5m, capped at 30m; gated on no busy sessions via the SSE session tracker; not stacked behind a session-aware deferred restart — a `deferredRestarts` gauge is checked at cycle entry AND immediately before the relay kill, where a deferral that appeared mid-attempt skips the kill entirely because the outstanding deferred restart reads the just-written config; `HasRelay()` re-checked at each cycle entry; per-cycle `llmsafespaces_rearm_outcome_total{loop="relay_injector",outcome}`). The 2026-08-16 incident class (workspace 946a442f: boot-window fetch EOF → relay-only default unresolvable for the pod's entire lifetime) now recovers without pod recreation. US-72.4's relay-only liveness consumes the same loop. Remaining gap: the loop only starts after a retryable failure — a personal-key boot (`skipped_personal_key`, non-retryable by design: relay is correctly bypassed) never re-evaluates if the credential later changes public. That trigger still needs an explicit re-trigger.

4. **In-memory model cache is per-API-replica.** `SetModel` evicts on the replica that handled the request; other replicas serve stale data for up to 60 seconds (`modelCacheTTL`). Future: Redis-backed cache for cross-replica consistency (US-30.11).

5. **`resolveModelWithProvider` non-determinism on collision.** When two providers in `agent-config.json` share a model ID, Go map iteration is non-deterministic — `resolveModelWithProvider` returns whichever provider the runtime visits first. In practice, provider model IDs are namespaced and do not collide, but this is not enforced.

6. **Text-only models wedge on image-bearing history (issue #1307 — platform-contained, provider not).** When a tool result carries an image into the session history (the `read` tool inlining a PNG screenshot), a text-only provider (litellm `supports_vision: false`, e.g. zai's GLM 4.x/5.x) rejects the replayed history with a 400 on every subsequent turn — the harness replays its durable store verbatim. The platform now (a) surfaces per-model `supportsVision` in the catalog (`GET /workspaces/:id/models`; the picker warns on `false`), (b) classifies the wedge 400 (`agent.ErrImageInTextOnlyHistory` → `422 {"code":"text_only_model_image_history"}` naming the recovery), and (c) repairs the SERVED transcript at read time (image parts downgraded to an explicit omission notice when the session's model is known text-only — strict failure semantics per the #1374 pattern; unknown capability never strips, the fail-safe direction). Update (2026-10-05, PR #1624): custom-endpoint models absent from opencode's bundled models.dev catalog get a SYNTHESIZED all-text-only capabilities block (its `input.image` is a forged false — multimodal models included); the credential's per-model `attachment: true` declaration is the truth channel, landing at `capabilities.attachment` in both `/config/providers` and `/provider`, and every resolver (the seam's `ModelInfo`, the API's `supportsVision`, the transcript repair) OR-merges it over the synthesized false. The provider-side replay itself is only fixable at the litellm boundary (pre-call hook in the external talos-ops-prod config) — filed out-of-repo. Recovery for a wedged session without any of the above: switch the model (the wedge is only fatal while pinned to the text-only model). Manual last-resort surgery runbook details worth keeping: the image exists in BOTH the opencode event payload and the `session_message.data` materialized copy in `/workspace/.local/opencode/opencode.db` (the agent serves from the materialized view, not the event store), and restart with `pkill -9 -x opencode` (`-f "opencode serve"` matches its own exec shell).

---

### How the relay config subsystem works (as-built)

The relay config subsystem uses a single `ConfigWriter` (`pkg/agent/opencode/configwriter.go`, behind the `agent.AgentConfigWriter` interface) that owns all writes to `agent-config.json` within the agentd process. The writer captures the existing on-disk config (`loadExisting()`) and merges staged `AgentConfigInput` changes:
1. **Providers** — from `providerInterchangeEntries` (the staged llm-provider credentials as agent-neutral `ProviderEntry` values; the interchange view is harness-keyed — the opencode view skips the auth-store-delivered zen credentials, the pi view carries the full set)
2. **Model** — from `applyWorkspaceConfig()` (workspace-config.json default model)
3. **Relay** — from the pre-boot relay or `startRelayInjector()` (opencode-relay provider + disabled_providers)
4. **MCP servers** — from `StagedMCPServers()` (Epic 53) on reload; user-staged servers captured from disk otherwise

`rebuildLocked()` merges captured sources + staged changes and writes atomically (temp-file + `os.Rename`). Coordination is via the writer's `sync.Mutex`, which serialises concurrent rebuilds. opencode reads `agent-config.json` once at startup — not hot-reloaded.

#### Agent-config.json write sequence (boot)

1. **Materialize subcommand** (separate process, before agentd): applies `/sandbox-cfg/secrets.json` (the batch file — a v2 envelope or the legacy bare array; the resync pull overwrites it on every applied revision, so a container restart re-materializes by applying the same file: the #443 scenario, now by pull). `Materialize(batch)` (resets tmpfs credential files, then re-applies) → `EnrichProviders` refreshes custom-endpoint model lists → `FlushProviders()` writes provider credentials → `applyMCPServersToConfig()` stages user-bound MCP servers (Epic 53) → `applyWorkspaceConfig()` adds the model key in `providerID/modelID` form when the default resolves to a written provider; unresolvable defaults (e.g. relay-only model while the injector failed) omit the key and write `model-resolution-warning.json` — surfaced to the user via healthz/statusz → AgentHealthy condition (incident 2026-08-16).
2. **Pre-boot relay** (conditional: `INFERENCE_RELAY_BASEURL` set, free-models catalog present and non-empty, and no personal opencode API key in auth.json): still inside the materialize process — `applyRelayConfigPreBoot` (`pre_boot_relay.go`) applies a relay-only `AgentConfigInput` before agentd's main writer exists
3. **agentd starts**: `ensureBootAgentConfig` (`boot_config.go`, #857) constructs the writer and applies an empty `AgentConfigInput` — one unconditional, idempotent write that stamps the platform MCP entry, admin prompt, and allowed dirs while preserving the captured provider/model/mcp sources, before `startManagedProcess` so opencode's first read sees the completed config
4. **~T+7s**: `startRelayInjector()` — skips entirely when the pre-boot relay already applied (`HasRelay()` short-circuit, outcome `skipped_pre_boot_applied`); otherwise fetches free models → `Apply` with a `RelayState` writes the merged config → updates auth.json → restarts opencode (session-aware restart, #852). On terminal fetch failure the attempt re-arms on the bounded backoff loop (#910, `rearm_loop.go`: 5m→30m cap, busy-gated, never stacked behind a deferred restart; re-arm cycles tick `llmsafespaces_rearm_outcome_total{loop="relay_injector"}`; `relayFreeModelsState` stays degraded until a cycle applies)

#### Agent-config.json write sequence (secrets apply — the resync pull)

1. `applyMu.Lock()` → `Materialize(batch)` (resets tmpfs credential files, then re-applies) → `EnrichProviders` refreshes custom-endpoint model lists → `providerInterchangeEntries` converts the staged credentials to agent-neutral entries (harness-keyed view) → `deps.AgentConfigWriter.Apply(input)` (providers + staged MCP servers; runs only when providers were staged) merges with the captured model + relay sources → revisioned applies anchor the applied rev → `applyMu.Unlock()`
2. Batches with llm-provider secrets: `StageCredentials` updates opencode's `auth.json` without disposing the instance. A reboot happens only when the batch contains `env-secret`/`api-key` secrets (`shouldRestart`) — `makeSessionAwareRestartDecision` restarts opencode immediately if no session is busy, else defers until idle (bounded)

User-DEK credentials (env-secrets like `GH_TOKEN`, SSH keys, user LLM providers) survive a main-container restart (OOM, panic, kubelet restart) because the resync pull persists every applied envelope to the batch file on `/sandbox-cfg` (emptyDir — survives container restart, wiped on pod death): the next boot's materialize re-applies that file. The reload-cache replay that used to provide this (#443) was demolished in US-70.5.

#### RelayInjected signal flow

The API server needs to know whether the relay injector ran for a specific pod
so it can correctly annotate the model catalog. The signal flows:

```
relay_injector.go:
  Apply(AgentConfigInput{Relay: ...}) → ConfigWriter relay source (HasRelay() true after success)

agentd /v1/readyz:
  writer.HasRelay() → ReadyzResponse.RelayInjected = true
  readyz uses: healthCache.Snapshot() (atomic, no I/O)
             + cachedState() (providerCache, 15s TTL; live calls on miss, bounded by 5s)

API server (ListModels cache miss):
   fetchRelayInjected() → GET /v1/readyz (Bearer token, port 4098, 5s total timeout)
                        → ReadyzResponse.RelayInjected
   → cached in modelCachePayload with modelCacheTTL (60s) alongside model list
```

**Stale window:** `relayInjected` can take up to **60s + 15s = 75s** to reflect a
relay injection that has just completed:
- The model cache TTL is 60s (`modelCacheTTL`) — a cache hit may serve the previous
  `relayInjected=false` value for up to 60s after the cache was written.
- The `providerCache` inside readyz has a 15s TTL — a readyz call may return stale
  `connected[]` data for up to 15s after relay injection.
- In the worst case, a `ListModels` request at T=1s caches `relayInjected=false` until
  T=61s; relay injection completes at T=7s; the cache expires at T=61s but the next readyz
  call may read stale `providerCache` for another 15s — making the first correct response
  appear at approximately T=76s.

This is acceptable: the Phase 1 window is ~7s, and users are unlikely to interact with the
workspace within the first 76s of pod boot. The stale window is purely cosmetic
(models show `providerID="opencode"` instead of `"opencode-relay"`) and self-corrects.
Since #910 the same 75s window can also open mid-pod-life: a re-arm cycle that applies
after a boot-window failure flips `HasRelay()` (and thus `RelayInjected`) at its apply
moment, minutes after boot. Same mechanism, same cosmetic effect — and the re-arm's
opencode restart is session-aware (deferred until idle), so no in-flight request
observes the transition.

#### annotateModels remap — intentional defense-in-depth

The remap guard `relayGloballyEnabled && relayInjected && avail == ModelFreeTier && p.ID=="opencode"` is unreachable in Phase 2 (because `disabled_providers` removes `opencode` from `connected[]`) and correctly suppressed in Phase 1. **It is intentionally retained as defense-in-depth**, not removed as tech debt.

The guard protects against a failure mode we have already lived through: if an opencode version ever keeps the built-in `opencode` provider in `connected[]` despite `disabled_providers`, this code correctly remaps free-tier models to `opencode-relay` rather than silently routing users to a disabled provider. `disabled_providers` is an upstream mechanism we do not control; single mechanisms fail, which is why the guard layers on top of it.

History supports keeping it: the guard was specifically *narrowed* (not added) in worklog 0178 to fix a real `ProviderModelNotFoundError` bug, and the comment block was re-reasoned in worklog 0189 after a follow-up audit. The ~20 LoC cost (4-line conditional + 2 tests + the comment block at `models.go:439-453`) is justified by the silent-failure mode it prevents. See worklog 0341 for the full rationale.

---

## Inference Relay Fleet

### Overview

The **inference relay fleet** (Epic 42) is the self-hosted relay option for free-tier opencode Zen model inference. It exists for operators who need IP rotation on free-tier access: the fleet runs relay VMs across multiple clouds (AWS primary, OCI secondary, GCP optional) for IP diversity and rotation on 429.

The default mode is **direct-to-Zen**: workspace pods call `https://opencode.ai/zen/v1` directly using opencode's built-in `public` anonymous key. No relay configuration is required for this mode.

The Cloudflare Worker relay (Epic 26) was removed in Epic 60 (2026-07-12): Zen now blocks all Cloudflare Worker egress IPs, making the Worker unreachable. See `design/stories/epic-60-remove-cf-worker-relay/README.md`.

> **Not to be confused with the [Relay Config Subsystem](#relay-config-subsystem).** That section describes how `agent-config.json` is built *inside* the workspace pod. This section describes the *external* fleet of VMs the pod's relay injector may point at.

### Components

| Component | Location | Role |
|-----------|----------|------|
| `InferenceRelay` CRD | `pkg/apis/llmsafespaces/v1/inferencerelay_types.go` | Desired fleet state: providers (AWS/OCI/GCP), health-check, 429-rotation, fallback config. Cluster-scoped (`irelay`). |
| Relay reconciler | `controller/internal/relay/` | Provisions VMs via cloud-init, health-checks them, destroys + reprovisions on 429 storms or sustained unhealthiness. AWS (`aws_driver.go`), OCI (`oci_driver.go`) drivers; GCP via the provider enum. |
| relay-router | `cmd/relay-router/` | In-cluster Deployment (1 replica). Distributes workspace traffic across healthy relay VMs (weighted: AWS primary, OCI secondary, GCP tertiary), detects 429 storms, and falls back to direct upstream when all VMs are down. Reads the `relay-router-peers` ConfigMap written by the controller. |
| relay-proxy | `cmd/relay-proxy/` | Reverse proxy run *on each relay VM*. Distributed via cloud-init (SHA-256 verified) from `controller.inferenceRelay.artifact.urls`. Token-gated (`X-Relay-Token` header). |
| Admin API | `api/internal/handlers/relay_admin.go` | Setup wizard + status dashboard (`/api/v1/admin/relay/*`); creates the `InferenceRelay` CR and stores provider credentials as Secrets. |

### Auth model (WireGuard removed)

The router↔relay path was originally a WireGuard mesh. **Removed in worklog 0447** and replaced with plaintext HTTP + **per-VM shared-secret tokens** (`X-Relay-Token`, `crypto/subtle.ConstantTimeCompare`):

- Per-VM (not fleet-wide) tokens preserve WG's tight blast radius — a compromised VM's token cannot be used against sibling relays. Stored in the `relay-vm-tokens` Secret keyed by provider slot; rotation = destroy + reprovision.
- `/healthz` and `/metrics` on relay-proxy are token-exempt (the router probes health without the per-VM token).
- Plaintext HTTP (not TLS) is an accepted trade-off: the exposure is free-tier Zen access only (no paid credentials, no user data). See the design doc `design/stories/epic-42-multi-cloud-inference-relay/README.md`.

### Feature gate and configuration

Disabled by default. Enable via Helm:

| Value | Purpose |
|-------|---------|
| `controller.inferenceRelay.enabled` | Feature gate. Under namespace scope additionally requires `controller.watchNamespaces` (install-time guard; cluster scope grants the broader original set). |
| `controller.inferenceRelay.routerURL` | Router `/metrics` scrape URL (controller → router, in-cluster). |
| `controller.inferenceRelay.workspaceRouterURL` | URL workspace pods use to reach the router. Empty → derived cross-namespace FQDN. |
| `controller.inferenceRelay.artifact.{urls,sha256Arm64,sha256Amd64}` | relay-proxy binary distribution (cloud-init downloads + verifies). |
| `controller.inferenceRelay.upstreamURL` | Upstream the fleet proxies to (default `https://opencode.ai/zen/v1`). |
| `controller.inferenceRelay.upstreamAuth.keySecret` | Optional real upstream key for router-side injection (paid gateway). |

Controller flags mirror these: `--enable-inference-relay`, `--relay-router-url`, `--relay-artifact-url`, `--relay-artifact-sha256-{arm64,amd64}`. Build the VM binaries with `make relay-bin` (cross-compiles `deploy/relay-proxy-{arm64,amd64}`).

### Operational notes

- The router's `SelectRelay` is weighted: **AWS receives 100% of traffic when healthy (weight 1000)**; OCI (weight 100) receives traffic only when AWS is unavailable or draining; GCP (weight 1, optional) only when both AWS and OCI are unavailable. Fallback mode rate-limits direct upstream access (default 0.5 req/s, max 1 concurrent) to avoid worsening IP throttling. See `relayWeight` in `cmd/relay-router/fleet.go`.
- Fleet validation is gated on a real cloud deploy (in-cluster testing requirements in worklog 0462; full validation run in worklogs 0464–0471). Unit + integration tests cover the state machine, peer polling, health, cloud-init rendering, and token round-trip.

---

## Storage Settings

### Settings involved

| Setting key | Schema default | Admin UX label | Where enforced |
|---|---|---|---|
| `workspace.defaultStorageSize` | `15Gi` | Default Storage | API service at workspace create time |
| `workspace.defaultStorageClass` | `""` | Storage Class | API service at workspace create time |
| `workspace.defaultResources.memory` | `2Gi` | Guaranteed memory (Kubernetes request) | API create / Refresh compute → CR `spec.resources.memory` |
| `workspace.defaultResources.memoryLimit` | `16Gi` | Maximum memory (Kubernetes limit) | API create / Refresh compute → CR `spec.resources.memoryLimit` |
| `workspace.defaultResources.cpu` | `500m` | Guaranteed CPU (Kubernetes request) | API create / Refresh compute → CR `spec.resources.cpu` |
| `workspace.defaultResources.cpuLimit` | `4.0` | Maximum CPU (Kubernetes limit) | API create / Refresh compute → CR `spec.resources.cpuLimit` |

Both are Tier 2 (admin-mutable) `instance_settings` entries stored in PostgreSQL and served by the settings service (`pkg/settings/instance_service.go`). The admin UX reads them via `GET /admin/settings` and writes via `PUT /admin/settings/{key}` (`api/internal/handlers/settings.go`).

**Helm-managed override for `workspace.defaultStorageClass`:** operators can pin the value in `values.yaml` under `workspace.defaultStorageClass`. When non-empty at API boot, `app.go` (`configureStorageClassPolicy`) calls `instanceSettings.SetHelmOverrides`, which promotes it to Tier 1 (read-only in the admin UI, PUTs return 409). The pin is enforced as policy, not just a default (settings audit S5): `POST /workspaces` with a different `storageClass` returns 422, and when `webhooks.allowedStorageClassNames` is unset the chart renders the admission allow-list to the pinned class (an explicit list must include the pin, or the render fails). The allow-list applies on CREATE and on an UPDATE that changes the class; an unchanged class on an existing workspace is grandfathered because the PVC's class is immutable. When the pin is empty (the chart default), the setting stays Tier 2 and admin-editable, and a save that names a StorageClass not present in the cluster returns 422 ("StorageClass not found"). A failed lookup returns 503 and saves nothing. The API ServiceAccount holds a get-only `storageclasses` ClusterRole for this check. Refresh compute never rewrites `spec.storage.storageClassName`. This exists so operators running on clusters with dedicated low-durability StorageClasses (e.g. Longhorn 2-replica) can declare that choice in the chart instead of relying on post-install UI configuration.

**Removed settings:**
- `workspace.maxStorageSize` — removed. PVC size is set once at creation and never changed; the admission webhook (`webhooks.maxWorkspaceStorageGi: 1024 Gi` in `values.yaml`) is the correct infrastructure-level ceiling. A dynamic DB-backed cap that only applied to the API path added complexity without meaningful safety.
- `workspace.defaultResources.ephemeralStorage` — removed alongside the entire ephemeral-storage concept (see "Ephemeral storage — not set on the pod" below).

### Workspace CPU/memory — explicit guaranteed + maximum (design `NNNN_2026-12-27_explicit-workspace-limits`)

- **Model.** Every Workspace CR the API writes carries all four values: `spec.resources.{cpu,memory}` = guaranteed (request — what the scheduler and tenant quota pack by) and `spec.resources.{cpuLimit,memoryLimit}` = maximum (limit). The controller renders them verbatim (`resourceRequirementsFor`); **there is no derived limit** (the old hidden 4× `burstFactor` is deleted). A CR stating no limit (hand-made kubectl only) runs at limit == request. Packing ratio = maximum ÷ guaranteed, shown in the admin settings UI.
- **Validation** (`pkg/settings/resources.go`, one rule set): maximum ≥ guaranteed, every value ≤ the cluster caps, settings patterns. Enforced on admin save (`InstanceService.Set` cross-key check → `*settings.ResourceError` → `SetAdminSetting` 422 with `field`), on create/Refresh compute (422 naming the bad default, no CR written), and on per-workspace resize (422 naming the field).
- **Caps.** Helm `webhooks.maxWorkspace{CPUMillicores,MemoryMi}` is the single source: controller webhook flags AND the API ConfigMap (`workspace.maxCPUMillicores`/`maxMemoryMi` → `config.Workspace.Max*` → `workspace.Config` + `InstanceService.SetResourceCaps`). With no derived limit, the caps bound the effective pod limit.
- **Per-workspace resize.** `GET`/`PATCH /api/v1/workspaces/:id/resources` (owner or org admin) — partial update or `resetToDefaults`; CR updated in place, pod NOT restarted (applies on next restart/refresh/resume); stamps `llmsafespaces.dev/custom-resources` so Refresh compute keeps it; audit-logged `workspace.resources.update`. UI: workspace kebab → Settings → Resources.
- **Migration.** One-time controller backfill (`controller/internal/workspace/limits_backfill.go`): pre-change CRs (no limits) get the limit they already ran with (4 × request, clamped to caps); the Creating phase gates limitless CRs until it completes; marker ConfigMap `llmsafespaces-controller-migrations`. Delete the file + gate once every deployment has the marker.
- **Build cache is not memory.** `GOCACHE=/home/sandbox/.cache/go-build` and `GOTMPDIR=/tmp` are on the workspace PVC (no memory-medium cache volume; the `controller.workspaceBuildCacheSizeLimit` dial is removed), so a warm cache no longer counts as usage above the guarantee. See "Go build cache on the PVC" below.

### `workspace.defaultStorageSize` — full trace

1. **Frontend** (`frontend/src/api/workspaces.ts`): `storageSize` is intentionally omitted from the create workspace payload — the API resolves the default.
2. **API service** (`api/internal/services/workspace/workspace_service.go`): on `CreateWorkspace`, if `req.StorageSize` is empty, `instanceSettings.GetString(ctx, "workspace.defaultStorageSize")` supplies it.
3. The resolved size is written into `WorkspaceSpec.Storage.Size` in the CRD, persisted to the `workspace_metadata` PostgreSQL table, and returned in API responses as `storageSize`.

**Side effects of changing `defaultStorageSize`:**
- Affects only **new** workspaces. Existing PVCs are never resized.
- Takes effect immediately on the next workspace creation — no redeploy needed.
- The hard ceiling is `webhooks.maxWorkspaceStorageGi` (default `1024 Gi`, Helm value) enforced at the Kubernetes admission layer for all paths including direct `kubectl apply`.

### Ephemeral storage — not set on the pod

The pod builder does NOT set `ephemeral-storage` requests or limits on workspace containers (`controller/internal/workspace/pod_builder.go` `resourceRequirementsFor`). The `Workspace` CRD has no `spec.resources.ephemeralStorage` field, the webhook has no corresponding cap, and Helm has no `maxWorkspaceEphemeralStorageGi` flag. All of these were removed because they protected against a threat (uncontrolled writes to node-local ephemeral storage) that the architecture already mitigates.

**What writes to ephemeral storage on a workspace pod:**

| Source | Counts toward ephemeral storage? | Notes |
|---|---|---|
| Container writable layer (overlay FS) | No | `readOnlyRootFilesystem: true` — EROFS for all unmounted paths |
| Container log files (stdout/stderr) | **Yes** | Kubelet writes to `/var/log/pods/` on node disk; kubelet rotation caps at ~50 Mi (10 Mi × 5 files) regardless of pod limits |
| `/tmp` (PVC `subPath: tmp`) | No | PVC-backed |
| `/workspace` (PVC `subPath: workspace`) | No | PVC-backed |
| `/home/sandbox` (PVC `subPath: home`) | No | PVC-backed |
| `/sandbox-cfg` (emptyDir, `Medium: Memory`) | No | Counts toward memory, not ephemeral storage |

Pre-#1758 the only consumer was container logs, and kubelet's own log rotation already bounded them. #1758 introduced the disk-backed build cache (`GOCACHE`/`GOTMPDIR`) and resolved the original "limits would need to come back" warning by amendment, not by restoring per-pod limits: the per-volume 8Gi `SizeLimit` bounds exactly the new surface where the concern lives (a container `ephemeral-storage` limit would re-blend kubelet logs and writable-layer noise into one spurious-eviction trigger while adding no bound the `SizeLimit` doesn't already provide). Enforcement is eviction-manager scan-based, not instantaneous — overshoot-tolerant by design for a regenerable, pod-lifecycle cache. The full decision record lives in `docs/operator/storage.md` ("Why ephemeral-storage limits are not set").

### Go build cache on the PVC

`platformBaseEnv` (`controller/internal/workspace/platform_env.go`) sets `GOCACHE=/home/sandbox/.cache/go-build` (the PVC `home` subPath) and `GOTMPDIR=/tmp` (the PVC `tmp` subPath) on the main container and the `workspace-setup` init (which mounts the `home` subPath for this). There is no `/sandbox-cache` volume.

- **History.** #1758 used a disk emptyDir with an 8Gi `SizeLimit` to stop an unbounded cache filling PVCs. #2420 measured kubelet ephemeral-storage eviction killing pods mid-turn and switched to `Medium: Memory`. tmpfs pages are charged to the memory cgroup and never reclaimed while the files exist (855 MB shmem measured live), so a warm cache pinned the pod above its request and builds hit `ENOSPC` at limit/4. The PVC is neither ephemeral storage nor memory.
- **Size bound.** agentd (`cmd/workspace-agentd/gocache_trim.go` → `pkg/gocachetrim`) trims GOCACHE every 10 minutes. It runs in whichever agentd process has `GOCACHE` in its env: single-container agentd, or the supervisor in sidecar mode. Above `min(PVC/5, 8Gi)` it deletes the least recently used entry files down to 3/4 of the cap. It never deletes entries used in the last 2h, and it only touches a dir carrying Go's cache README and files named like cache entries. `go clean -cache` is always safe. The disk-pressure notice says so, and `go-build-cache` is a disk-recovery class.
- **Mixed arch.** GOOS/GOARCH and the toolchain version are part of every Go action ID, so an amd64→arm64 PVC reattach shares no entries. Stale entries from the old architecture are removed first by the size bound.

### Disk-pressure prompt injection (LLM disk-space nudges)

When a workspace's `/workspace` PVC crosses **90% usage**, the API proxy prepends a notice part to LLM-bound chat requests (`POST /sessions/:id/message`) so the agent nudges the user to free up space. At **95%** the notice escalates: the agent may remove ONLY easily-replaceable files (build artifacts, true temp files/caches), with **logs as the last resort** — logs cannot be reproduced once deleted.

**Where the data comes from:** the ratio is read from the Workspace CRD status (`status.diskUsedBytes` / `status.diskTotalBytes`), which the controller mirrors from agentd `/v1/statusz` on its deep-status poll (~60s). This is the same data the frontend's `DiskUsageBar` renders as a % — **no new telemetry is introduced**. The injection is purely a proxy-side rewrite of the request body before it reaches opencode.

**Implementation (single source since #944, enforced by #828 batch 1):** the injection point is the adapter decorator `systemnotices.Wrap` (`pkg/agent/systemnotices/systemnotices.go`, wired at `app.go` before `Start()`), which covers every adapter entrypoint (HTTP chat via `/sessions/:id/message`, MCP, SDK) and reads the ratio from the Workspace CRD via the `crdDiskUsage` provider. The notice is prepended to the prompt text before `adapter.Send`. A transport-level body rewriter (`injectDiskPressureNotice` in `proxy_disk_pressure.go`) served the legacy raw-proxy message path until #828 batch 1 deleted that path with its duplicate injector; `api/internal/handlers/proxy_disk_pressure.go` now keeps only the level/ratio/notice aliases delegating to `systemnotices`, plus a handler-side pin (`TestSendMessage_DiskPressure_HandlerNeverInjects`) that the handler never re-learns injection (the decorator would double-notice).

> **Note:** every prompt path is now covered by the decorator (#828 batch 2 deleted the `enqueueV2` fallback): the outbox arm delivers through the adapter worker, and the outbox-less `syncSend` fallback goes through the same `systemnotices.Wrap`-decorated adapter — both receive disk-pressure injection.

**Behavior contract:**

- **< 90%** — no injection. Body passes through byte-identical.
- **90–95% (warning)** — notice states the usage % and instructs the agent to gently suggest the user free up space (naming `go clean -cache` as a safe option); **no deletion authority**.
- **≥ 95% (critical)** — stronger notice: informs the user, and with user approval may delete ONLY easily-replaceable files (build artifacts, caches); names `go clean -cache` as always safe and the best first step (the Go build cache lives on the PVC, so it counts toward the ratio); logs are explicitly the last resort because they cannot be reproduced; nothing may be deleted without explicit user approval.
- **Fail-open** — unknown disk state (`totalBytes == 0`, CRD read error, malformed/empty body) passes the request through unchanged.

**Configuration:** thresholds are package-level vars overridable via API env vars `DISK_WARNING_THRESHOLD` (default `0.90`) and `DISK_CRITICAL_THRESHOLD` (default `0.95`). Values outside `(0,1)` are ignored.

---

## Technology Stack

| Component | Technology | Reason |
|-----------|-----------|--------|
| API language | Go 1.26 | Type-safe, strong concurrency, idiomatic for K8s ecosystem |
| API framework | Gin | High-performance HTTP framework with middleware support |
| Controller framework | controller-runtime | Standard Kubernetes controller pattern |
| Database | PostgreSQL (pgx/v5) | Relational data for users, API keys, workspace metadata |
| Cache | Redis (go-redis/v8) | Caching, rate limiting |
| Auth | JWT (golang-jwt/v5) + API keys | Stateless auth with `lsp_` prefixed API keys |
| MCP server | mark3labs/mcp-go | MCP server SDK (stdio + SSE transports) |
| Config | Viper | YAML config + env var overrides |
| Logging | go.uber.org/zap | Structured logging with sensitive data filtering |
| Metrics | Prometheus (client_golang) | Standard K8s observability |
| Validation | go-playground/validator | Request and CRD validation |
| API docs | swaggo/swag | Auto-generated Swagger/OpenAPI |
| Security | unrolled/secure | HTTP security headers |
| Code generation | k8s.io/code-generator | DeepCopy for controller CRD types |
| Testing | testify, go-sqlmock, miniredis | Unit and integration testing |
| Runtime images | Debian bookworm-slim (digest-pinned; every Dockerfile base is, enforced by `pkg/repolint` — #1330) | Small attack surface; SHA256-verified binaries |
| Runtime manager | mise (jdx/mise) | Polyglot runtime manager — agents install Python/Node/Go/etc. without root |
| Secret redaction | pkg/redact (internal) | 16-rule regex pipeline; prevents credential leaks in agent output |

---

## Worklog Requirements

Worklogs are **mandatory**. They are the institutional memory of this project. Every meaningful session must produce a worklog entry. This is not optional.

### When to write a worklog

Write a worklog entry after **any** of the following:

- Completing a user story or part of one
- Making an architectural decision
- Discovering a bug or unexpected behaviour
- Completing a design document
- Running into a blocker
- Starting or finishing a feature branch
- Any session longer than 30 minutes of work

If in doubt: **write the worklog**.

### Worklog file naming

```
NNNN_YYYY-MM-DD_short-description.md
```

- `NNNN` is a literal sentinel placeholder — **do not pick a number yourself**. The post-merge bot assigns the real sequential number when your PR merges and comments the assigned number on the merged PR.
- Date is the actual date the work was done
- Description is lowercase, hyphen-separated, 3–6 words
- The pre-commit hook blocks new worklogs that don't match the `NNNN_` prefix

Examples:

```
NNNN_2026-05-01_initial-project-setup.md
NNNN_2026-05-02_api-service-foundation.md
NNNN_2026-05-03_controller-tdd-sandbox.md
```

After merge, the bot renames them:

```
0545_2026-05-01_initial-project-setup.md
0546_2026-05-02_api-service-foundation.md
0547_2026-05-03_controller-tdd-sandbox.md
```

**Why sentinels:** picking numbers manually races under concurrent PRs (two branches both observe `max=543`, both pick `544`, merge collision). The sentinel scheme narrows the race to the bot-lag window: the bot assigns numbers at merge time, but between a merge and its numbering commit, origin/main carries unnumbered sentinels — and a rebasing lane's post-rewrite renumber or a second merge can draw the same number the bot assigns (#1795's lag-window duplicates; the repolint uniqueness invariant reddens CI on them, and the post-rewrite hook's renumber-all is the distributed self-heal).

### Worklog format

Every worklog entry must follow this exact structure:

```markdown
# Worklog: <Short Title>

**Date:** YYYY-MM-DD
**Session:** <brief description of what this session was about>
**Status:** Complete | In Progress | Blocked

---

## Objective

What was the goal of this session?

---

## Work Completed

<Per-session entries — one ### subsection per logical unit of work>

---

## Key Decisions

List any decisions made and the rationale behind them. If a decision was
made without enough information, note that and flag it for follow-up.

---

## Blockers

List anything that is blocking progress. Include what information or action
is needed to unblock. If none, write "None."

---

## Tests Run

List test commands run and their outcomes. If no tests were run, explain why.

---

## Next Steps

What should the next session start with? Be specific enough that a fresh
context can pick up immediately without re-reading everything.

---

## Files Modified

List every file created or modified in this session.
```

### Worklog discipline rules

1. **Write it before ending the session** — not the next day. Memory degrades fast.
2. **Be specific** — vague entries like "worked on controller" are useless. Name the functions, the decisions, the line numbers if relevant.
3. **Document decisions with rationale** — not just what was decided, but why. Future sessions will need to understand the reasoning, not just the outcome.
4. **Record blockers immediately** — if you are blocked, write it down. Do not silently skip the entry.
5. **List every file touched** — this makes it trivial to audit what changed in a session.
6. **Next steps must be actionable** — "continue implementation" is not actionable. "Implement `CreateSandbox()` in `pkg/secrets/secret_service.go` and write tests first per TDD" is actionable.
7. **Never retroactively rewrite a worklog** — worklogs are append-only history. If something was wrong, note the correction in the next entry.

---

## Development Workflow

### Before starting work

1. **Install pre-commit hooks** — run `make install-hooks` immediately after cloning. This is not optional. Every commit runs repolint, gofmt, goimports, golangci-lint, and helm-render checks. Without hooks installed, broken commits reach CI and waste time.
2. Read `README-LLM.md` (this file)
3. Read the relevant design document(s) from `design/` — see the table in [Rule 8](#8-understand-the-architecture-first)
4. Read `pkg/README.md` for shared package conventions
5. Check recent git history to understand current state of the area you're modifying

### Branch and PR workflow (MANDATORY)

**Never push directly to main.** Every change — no matter how small — follows this cycle:

1. **Create a feature branch** from main: `feat/`, `fix/`, `test/`, `chore/`, or `security/` prefix.
2. **Do the work** — TDD, write code, run tests locally.
3. **Push the branch and open a PR.**
4. **Wait for the automated review** — the AI reviewer triggers on every PR open and push.
5. **Read every finding.** Fix all real issues. Push to the same branch (triggers re-review).
6. **Iterate** — repeat steps 4–5 until the automated reviewer posts **APPROVE**.
7. **Merge** — only after approval. Use squash merge.
8. **Write a worklog entry** if the session was substantive.

This applies to humans and AI agents equally. No exceptions. The review-iterate-approve-merge cycle is the quality gate — skipping it defeats the purpose of having it.

### The posture-gate contribution rule (design 0061 §5)

**A PR that flips any multi-component default must include posture-gate evidence covering the new default posture.** The gate (`.github/workflows/posture-gate.yml`) cold-installs the chart under its own shipped defaults on kind and asserts the four 0061 §5 checks — all-Ready across both rendered namespaces, the relay-only armed line, zero `forbidden` lines in any pod log, and the running controller's commit stamp equal to the build sha. It arms on `workflow_dispatch` and on PRs touching `helm/**`, `controller/**`, or `api/**`; for a default flip outside those paths, run it by dispatch and link the green run in the PR body. The mechanical rule replaces a flip-manifest system: the gate IS the evidence, every default-posture change, no record-keeping to forget.

### During work

1. Write tests first — TDD, always
2. Use strongly-typed structs (see `pkg/types/types.go` for existing domain types)
3. Commit at each logical unit of work with a descriptive message

### Trigger script gates (#1812)

Automation triggers can gate and template their fires programmatically before any LLM call. A trigger's `script` field carries an INLINE executable script (workflow-script-node parity: `{"language": "python"|"node", "handler": <source>}` — never a path pointer; the path form is the legacy `scriptPath` pre-script). The handler defines `handler(input) -> {"proceed": <bool>, "vars": {<str>: <str>}}` and runs in the routine's target workspace before every fire's agent leg:

- `proceed: false` — the fire exits with **no LLM call** (recorded `skipped` with the gate payload in the fire audit). Poll checks, state diffs, and threshold logic run as code; the model is only invoked when the gate opens.
- `proceed: true` — the prompt fires with vars substituted jinja-style (`{{key}}`, literal token replacement; unmatched tokens stay literal; `{{.input}}`/`{{.prevResult}}`/`{{.scriptResult}}` are reserved platform tokens) and ALL vars appended as a trailing `[trigger script vars]` metadata block.
- Any script failure (runtime error, unparseable output, schema-violating return) **fails closed**: failed fire, named error in the audit, no LLM call.
- A script trigger with no prompt never calls the LLM at all (gate + side effects only). Routine targets only — rejected on workflow-mode triggers.

Worked example (nightly digest, LLM called only when work accumulated):

```json
{"name": "nightly-digest", "sourceType": "cron",
 "sourceConfig": {"expr": "0 2 * * *", "tz": "UTC"},
 "workspaceId": "ws-1",
 "prompt": "Summarize the {{count}} new items since yesterday.",
 "script": {"language": "python",
            "handler": "def handler(input):\n    n = count_new_items()\n    return {\"proceed\": n > 0, \"vars\": {\"count\": str(n)}}\n"}}
```

Mechanics: `pkg/workflows/trigger_gate.go` (schema validation + substitution), the gate leg in `api/internal/workflows/engine_gate.go` (dispatch via agentd script node, fail-closed, audit writes). Full docs: `docs/api/mcp.md` § Triggers.

### After completing work

1. Run all tests: `make test` or `go test -timeout 30s -race ./...`
2. Run linter: `make lint`
3. Verify tests pass
4. **Write a worklog entry** (see [Worklog Requirements](#worklog-requirements))
5. Commit everything

### Go module downloads in restricted environments

If `proxy.golang.org` is unreachable (common in sandboxed/air-gapped dev environments), use `GOPROXY=direct` to download modules directly from source repositories (GitHub, etc.):

```bash
# Download all modules (bypassing proxy.golang.org and sum.golang.org)
GOPROXY=direct GONOSUMCHECK=* GONOSUMDB=* go mod download

# Run tests with direct proxy
GOPROXY=direct GONOSUMCHECK=* GONOSUMDB=* go test -timeout 120s -short ./...

# Build with direct proxy
GOPROXY=direct GONOSUMCHECK=* GONOSUMDB=* go build ./...
```

This works whenever the source repos (e.g. github.com) are reachable even if the Go module proxy is not.

#### Disk pressure in shared dev pods

On the shared dev pod (multiple agent worktrees, one Go build cache), watch `df`: above ~90% on the workspace volume, run `go clean -modcache` (the cache is re-fetchable) and keep builds scoped to the packages a lane touches (`go test ./api/internal/workflows/` rather than `./...`) — full-tree sweeps ride CI. Concurrent lanes compounding on one cache make this a standing check, not an emergency measure.

---

## Multi-Agent Workflow

This section defines two agent roles and their workflows for collaborative or multi-step development.

**IMPORTANT:** These workflows are MANDATORY when working on epics, user stories, or complex multi-step tasks.

---

### Live orchestration pattern (as proven 2026-09-18/19 — 17 + 19 merged PRs across the two days, per-day GitHub counts)

The roles below are the vocabulary; this is how they actually ran. Use this pattern for any multi-lane effort:

**Topology — one workspace, one worktree per lane.** A single workspace pod hosts the orchestrator and every worker session. Each worker owns a sibling git worktree (`/workspace/wt-<issue>` on branch `fix|feat|docs/<issue>-<slug>` off `origin/main`); nobody works in the shared checkout. File-boundary collisions are prevented by hunk-mapping: before touching a shared file (the recurring case is `api/internal/workflows/engine.go`), workers exchange exact hunk locations over the coordination channel and agree keep-both resolutions for same-anchor insertions (the pattern that let #1462/#1464/#1472 land consecutively in one function cluster without a single force-push or rebase loss).

**Coordination channel.** Intra-workspace coordination rides `llmsafespaces_send_message` (peer sessions addressed by session ID; loop the orchestrator for anything above lane scope). The task board (stage + evidence per story) is the durable record of who owns what; GitHub issue comments are demoted to the cases send_message cannot reach: cross-WORKSPACE agents (a peer in another workspace cannot receive it) and out-of-band workers reachable only through issues/PRs. Claim comments on the issue ("picking this up") remain mandatory for every lane.

**Adjudication protocol.** Workers NEVER merge. The loop per lane: implement per the TDD/worklog rules → push branch → open PR (`Fixes`/`Refs` the issue) → iterate with the adversarial review workflow until it posts APPROVED (expect multiple rounds; reviewers mutation-test claims and their findings are usually empirically reproduced) → STOP at APPROVED and notify the orchestrator with the adjudication packet (PR+URL, final diff summary, validated assumptions, fail-open semantics chosen, test evidence with commands and pass counts, reviewer round count, residual concerns) → the orchestrator independently mutation-verifies (typically: revert the fix in a scratch copy, confirm the pins go red) and merges. Release trains, CHANGELOG, and chart bumps are the orchestrator's — never in a worker lane.

**Structural lessons (both proven the hard way, 2026-09-19):**

- **Idle sessions never self-wake.** A worker parked awaiting review does not notice a posted APPROVED or an orchestrator message arriving between its polls; a missed nightly window (run 35437562027's triage window passed unattended) was the direct cost. Orchestrators must treat wake-ups as their responsibility, and workers should end turns with explicit poll loops rather than assuming incoming messages will interrupt them.
- **Long-poll turns die silently.** A worker asleep in a `sleep`-based poll when the pod hits its memory ceiling is killed mid-turn with no notification reaching it — the 2026-09-19 ~03:15Z OOM (concurrent `go test -race` builds across lanes at the 8.59G container limit) killed an idle agent turn outright. Two consequences: results-driven check-in beats schedule-driven ("wake me when done" is unreliable; "I will check at T" is not), and every worker turn should leave the tree resumable (`git status`-recoverable, nothing held only in memory).
- **Shared-pod resource gates.** Before ANY heavy command (go test/build, golangci-lint), read `/sys/fs/cgroup/memory.current`; above ~7.2e9 defer to a light step or wait (post-OOM standing directive). Prefer targeted `-run '<pins>'` single-package runs while sibling lanes are active — full `-race` sweeps and local lint ride CI. Disk above ~90% → the `go clean -modcache` convention and scoped builds (see Development Workflow).

---

### Agent Role 1: Orchestrator Agent

**Purpose:** Coordinate multiple delegations to complete epics, stories, or complex multi-step tasks.

**When to use:**

- Working on epic-level features (e.g., new runtime environment, new CRD)
- User story implementation requiring multiple sub-tasks
- Complex refactoring or architectural changes
- Coordinating work across `api/`, `controller/`, `pkg/`, and `runtimes/`

#### Orchestrator responsibilities

1. **Context distribution** — Ensure all delegations have access to critical documentation
2. **Scope definition** — Define clear boundaries, ownership, and integration points
3. **Quality enforcement** — Validate work meets standards through code review and testing
4. **Gap detection** — Identify and resolve integration gaps between sub-tasks
5. **Integration validation** — Ensure all components work together end-to-end
6. **Testing coordination** — Run comprehensive builds and tests across the entire repository
7. **Worklog management** — Create completion worklogs documenting the entire epic/story

#### Orchestrator workflow (11-step process)

Follow this workflow for all epic/story implementation tasks. Steps 2–5 form the **Validator Loop** — they are MANDATORY and must run until the validator returns zero findings. There is no "good enough" exit.

```
1. Context Setup
   └─> Delegate: "Read README-LLM.md, relevant design docs"
   └─> Include: Design constraints, architectural patterns, integration points
   └─> Define: Clear scope, ownership boundaries, expected deliverables
   └─> Require: Assumptions stated and validated (per Rule 7)

2. Implementation Delegation
   └─> Delegate: User story implementation (per Rule 0 — TDD)
   └─> Prompt detail level: "Fresh developer seeing codebase for first time"
   └─> Include: Specific file references, pattern examples
   └─> Require: Happy + unhappy + e2e integration tests (per Rule 0)
   └─> Require: Stated assumptions list with validation evidence (per Rule 7)

3. Skeptical Validator Delegation (MANDATORY)
   └─> Delegate to a SEPARATE sub-agent acting as a skeptical validator
   └─> Validator's job: assume nothing works; prove every claim
   └─> Validator must check (per Rule 11):
       - Stated assumptions — actually true? (re-validate independently)
       - Integration points — wired into the live request path?
       - Test coverage — happy + unhappy + e2e/integration all present and meaningful?
       - Engineering principles (per Rule 4)
       - Spirit AND letter of the ask
       - Tech debt — any TODOs, hacks, workarounds, dead code?
   └─> Output: Detailed findings report with code references and severity
   └─> Validator MUST NOT also be the implementer (independence is the point)

4. Findings Triage and Remediation Delegation
   └─> Validate each finding is REAL (per Rule 11 Phase 2)
   └─> Document false alarms with rationale; do NOT silently dismiss
   └─> Delegate fixes for ALL real findings (per Rule 5 — zero tech debt)
   └─> Each fix must include a regression test

5. Re-Validate (LOOP)
   └─> Send remediated code BACK to a skeptical validator
   └─> If new findings: return to Step 4
   └─> If zero findings: exit the loop
   └─> NO compromises: loop continues until validator returns zero real findings

6. Build and Test Validation
   └─> Run: `make build && make test && make lint`
   └─> Fix ALL failures regardless of relevance to current work (per Rule 5)

7. Commit and Push
   └─> git add/commit/push with descriptive message referencing story/epic

8. Worklog Creation
   └─> Create worklog per Worklog Requirements section

9. Move to Next Story
   └─> Validate no integration gaps between previous and current story
   └─> Repeat from Step 1

10. Integration Gap Check
    └─> Validate integration between stories (imports, service registration, CRD schema)

11. Final Validation
    └─> Run full repository test suite one final time
```

#### Orchestrator delegation guidelines

**Prompt quality standards:**

- Detail level: "Instructions for a developer seeing the codebase for the first time"
- Specificity: Include exact file paths, function names, pattern references
- Context: Provide architectural context, design decisions, trade-offs
- Boundaries: Clear scope limits, what is in/out of scope, integration points
- Examples: Reference similar implementations and established patterns

**Delegation prompt template:**

```
CONTEXT:
- Primary doc: README-LLM.md (your bible)
- Design docs: [List relevant design/ documents]
- CRD types: pkg/types/types.go
- Design constraints: [TDD, type safety, etc.]

SCOPE:
- Objective: [Clear, specific goal]
- Boundaries: [What is included, what is excluded]
- Integration points: [How this connects to existing code]
- Ownership: [Which files/packages this delegation owns]

REQUIREMENTS:
- MUST read README-LLM.md
- MUST read relevant design documents
- MUST follow TDD (tests first)
- MUST use established patterns
- MUST validate integration points
- MUST create worklog

DELIVERABLES:
1. [Specific deliverable 1 with acceptance criteria]
2. [Specific deliverable 2 with acceptance criteria]

SUCCESS CRITERIA:
- All tests passing (make test)
- All builds successful (make build)
- Integration points validated
- Code follows established patterns
- Worklog created
```

#### Orchestrator principles

**Respect other agents:**

- Multiple agents may work simultaneously in the same repository
- NEVER perform indiscriminate destructive git operations (`git checkout .`, `git clean -fd`)
- Define clear ownership boundaries to avoid conflicts between `api/`, `controller/`, `pkg/`

**Thoroughness:**

- Proof of work = code + tests, NOT status updates
- Integration points MUST be identified and updated
- Sufficient end-to-end and integration tests for happy/unhappy paths
- NO gaps acceptable, no matter how minor

**Quality gates:**

- Code review before merge
- ALL tests passing before next story
- ALL builds successful before next story
- Worklog created before task closure

**Proper fixes only:**

- ALWAYS use the proper fix
- NEVER use workarounds, hacks, or shortcuts

---

### Agent Role 2: Delegation Agent

**Purpose:** Execute specific, well-scoped tasks as part of a larger epic or story.

**When to use:**

- Implementing a specific service or reconciler
- Writing tests for a component
- Code review of another agent's work
- Fixing a specific bug or gap
- Integrating a component into the main codebase

#### Delegation agent responsibilities

1. **Context acquisition** — Read ALL assigned documentation (per Rule 8)
2. **Scope adherence** — Stay within defined boundaries; ask orchestrator if unclear
3. **Pattern following** — Use established patterns; check similar implementations
4. **TDD compliance** — Per Rule 0
5. **Integration awareness** — Identify and document integration points
6. **Quality standards** — Per Rules 1–5 (type safety, error handling, zero tech debt)
7. **Worklog creation** — Document work performed if completing a task

#### Delegation agent workflow

**Standard implementation task:**

```
1. Read Required Documentation (per Rule 8)
2. Understand Context — review delegation prompt, scope boundaries, integration points
3. Plan Implementation — break into sub-tasks, identify test scenarios and patterns
4. Write Tests FIRST (per Rule 0)
5. Implement — follow established patterns (per Rules 1–4)
6. Validate — `make test && make build`, verify integration points
7. Create Worklog (per Worklog Requirements section)
8. Report Back to Orchestrator — completion status, gaps, integration validation
```

**Code review task (per Rule 11):**

```
1. Read Code with Skeptical Mindset — assume nothing works until proven
2. Validate Against Standards — rules followed? TDD? type safety? patterns?
3. Integration Point Analysis — all identified, tested, end-to-end flows work?
4. Gap Identification — document every gap with code references and fix recommendations
5. Report Generation — clear descriptions, severity, NO APPROVAL until all gaps fixed
```

#### Delegation agent principles

- **Read first, ask later:** Always read README-LLM.md and relevant docs before work (per Rule 8). Check `pkg/types/types.go` for existing types before creating new ones.
- **Follow patterns:** Check similar implementations; use established patterns. Do not invent new patterns without approval.
- **TDD:** Tests before code, always (per Rule 0).
- **Quality:** Type safety (per Rule 1), explicit error handling (per Rule 3), no TODOs or placeholders (per Rule 5).
- **Communication:** Report completion clearly, document gaps/uncertainties, ask when scope is unclear.

---

### Common failure modes

| Role | Failure Mode | Consequence |
|------|-------------|-------------|
| Orchestrator | Insufficient detail in delegation prompts | Delegation confusion, pattern violations |
| Orchestrator | Skipping integration validation | Code works in isolation but fails together |
| Orchestrator | Not aligning api/ and controller/ types | CRD schema drift, runtime failures |
| Delegation | Not reading README-LLM.md | Pattern violations, rule violations |
| Delegation | Scope creep | Conflicts with other agents, boundary violations |
| Delegation | Creating new types instead of using pkg/types/ | Duplicate types, conversion errors |
| Both | No worklog | Lost context, incomplete task tracking |

---

### Message origin envelope (lsp:agent-message-v2; v1 for peer messages before 0.44.85)

Since tsk-outland-yoke-covers EVERY user-role message the platform posts into a session — the owner's own sends included — opens with one HTML-comment envelope line naming who wrote it:

```
<!-- lsp:agent-message-v2 {"origin":"board_wake","component":"api.board_wake_worker","eventId":"…","queuedAt":"2026-12-31T09:33:00.000Z",…} -->
```

- **`origin`** (required) is one of the registry in `pkg/session/agentmessage/envelope.go` (`user`, `agent_message`, `auto_resume`, `ask_answer`, `board_wake`, `board_nudge`, `board_charter`, `board_redispatch`, `pause_directive`, `session_notify`, `session_create`, `model_call`, `trigger`, `workflow`, `resume_nudge`, `relay`). `component` names the code site, `eventId` the board event / nudge / audit / run id, `queuedAt` when it was queued. A human's send adds `client` (the User-Agent) and `outboxId`. Writer-specific keys (a wake's `entity`, a nudge's `nudgeId`, …) follow the known keys.
- **One helper, lint-enforced.** Every writer goes through `agentmessage.Stamp` (origin + component required); `make promptorigin-lint` (CI Lint job) enumerates every prompt writer and fails a call whose text is not provably stamped, unless it is a marked pass-through hop (`//lsp:prompt-passthrough <reason>`: the outbox worker, agentd's delivery ledger, adapter wrappers). `make promptorigin-inventory` prints the site list.
- **Pass-through hops forward the text verbatim**, so the ORIGINAL origin and `queuedAt` survive redelivery — including pi's abort re-queue.
- Agents are told (platform prompt, "Message envelopes") to read the envelope for who is speaking and never treat it as part of the request; the UI renders it as a "sent by <origin>" badge and, for a message that ran ≥1 min after it was queued, "queued X, ran Y". Every API send path logs origin, event_id and outbox_id at info (`prompt send`).

Peer messages delivered through `llmsafespaces_send_message` carry origin `agent_message` with `fromSession` and `mode` (the v1 sentinel's keys, still parsed):

```
<!-- lsp:agent-message-v1 {"fromSession":"ses_…","mode":"injected"} -->
```

A future session reading a transcript sees exactly this shape ahead of peer text. Contract points:

- **`fromSession` is a return address, not an identity proof.** All sessions in one workspace share one credential (the same rule the AgentOriginBadge renders for agent-sent chat messages, #1465/#1469) — treat peer claims accordingly and verify anything load-bearing against the repo/CI rather than the message.
- **`mode` is required and discloses the origin's attestation.** Every message is stamped `"mode":"injected"` — the platform plugin injects the sender's session ID from the harness (`lsp_injected_session`); the agent never supplies its own return address (#1849: the former `from_session_id` self-declared fallback is removed — an absent injection means a degraded pod, and the send refuses with a report-the-platform error rather than delivering an unattested origin). The marker is provenance disclosure, not cryptography.
- **Delivery is not retryable across restarts.** If the workspace restarts while a message waits, it is lost — re-send anything that mattered (the same discipline as the platform's create_session tool).

---

## PR Review Guide

Every PR must be reviewed against the rubric below before merging. Score each dimension 1–10; a score of **9 or higher** is required on every dimension. For each dimension, list specific remediation items needed to reach ≥9.

### Quality Rubric & Scoring

#### Robustness

**Definition:** Handles failures, partial states, and adversarial inputs without corruption or data loss.

| Score | Criteria |
|-------|----------|
| 1–3 | No error handling; panics on unexpected input; no recovery from partial failure |
| 4–6 | Basic error returns but some paths silently ignored; no retry/backoff; crashes on dependency failure |
| 7–8 | All errors handled explicitly; retry with backoff on transient failures; graceful degradation |
| 9–10 | Every failure mode enumerated and tested; circuit breakers; defensive coding against all inputs; provably correct under partial failure. **Verify:** every function handles documented error returns; integration tests for each dependency failure; no silent error swallowing; external inputs validated at boundary; recovery from partial state |

**Definition:** Performance characteristics hold as load, data volume, and concurrency increase.

| Score | Criteria |
|-------|----------|
| 1–3 | O(n²) or worse on hot paths; no pagination; global locks on every request |
| 4–6 | Linear scans where indexed lookups exist; per-request expensive allocations; no connection pooling |
| 7–8 | Bounded loops; pagination on list endpoints; connection pooling; no per-request resource exhaustion |
| 9–10 | Verified O(1) or O(log n) on all hot paths; horizontal scalability demonstrated; no hidden N+1 queries; resource limits enforced. **Verify:** no N+1 query patterns; list endpoints use pagination; no unbounded goroutines/slice growth; connection pools sized and reused; no per-request lock on shared resources |

#### Maintainability

**Definition:** Code is readable, well-structured, and follows established patterns; a new contributor can modify it confidently.

| Score | Criteria |
|-------|----------|
| 1–3 | No tests; no doc comments; monolithic functions; inconsistent naming |
| 4–6 | Some tests but low coverage; mixed patterns; unclear data flow; magic numbers |
| 7–8 | Good test coverage; clear naming; small focused functions; follows project conventions |
| 9–10 | Self-documenting code; no unnecessary comments; consistent patterns throughout; a junior engineer can read and modify safely. **Verify:** functions ≤50 lines; naming follows Go conventions; no duplicate/near-duplicate code; every struct has single responsibility; no TODOs/FIXMEs/commented-out code |

#### Reliability

**Definition:** Deterministic, repeatable behaviour; no flaky tests; consistent results across environments.

| Score | Criteria |
|-------|----------|
| 1–3 | Non-deterministic behaviour; race conditions; flaky tests ignored |
| 4–6 | Some races handled; tests occasionally flaky; no timeout on external calls |
| 7–8 | Race-free in normal operation; stable tests; timeouts on all external calls |
| 9–10 | Race-free at high concurrency; all tests pass consistently with `-race`; timeout and deadline propagation everywhere. **Verify:** tests pass with `-race`; all external calls have timeouts; no flaky tests; no shared mutable state without synchronisation; all mutation endpoints idempotent |

#### Performance

**Definition:** Efficient use of CPU, memory, and I/O; no unnecessary pessimisation.

| Score | Criteria |
|-------|----------|
| 1–3 | Unbounded memory allocations; synchronous I/O on hot paths; no caching |
| 4–6 | Some caching but misses common patterns; unnecessary copies of large objects |
| 7–8 | Proper use of pointers, reuse, and pooling; async I/O where beneficial; cache headers |
| 9–10 | Benchmark-driven optimisation; zero-copy paths where possible; measured and documented trade-offs. **Verify:** no unnecessary heap allocations in hot loops; JSON marshal/unmarshal not on every response; no synchronous I/O in hot handler without justification; profiled with realistic load |

#### Security

**Definition:** Input validated, outputs sanitised, secrets never logged, least-privilege by default.

| Score | Criteria |
|-------|----------|
| 1–3 | No input validation; secrets logged; no auth on endpoints |
| 4–6 | Basic validation but bypassable; secrets may leak in error messages; broad permissions |
| 7–8 | All inputs validated at boundary; secrets filtered from logs; least-privilege RBAC |
| 9–10 | Defence in depth; no user data in error messages; injection-proof by construction; security tests for every control. **Verify:** no secrets in logs/errors/responses; user input validated (length/type/range/chars); permission checks in service layer; parameterised queries only; security tests for every control; rate limiting and body size limits applied |

#### Test Coverage & Quality

**Definition:** Tests exist at the right levels, cover happy+unhappy paths, and are reliable.

| Score | Criteria |
|-------|----------|
| 1–3 | No tests, or tests don't actually assert anything |
| 4–6 | Some unit tests but no unhappy paths; no integration tests |
| 7–8 | Good unit coverage + unhappy paths + integration/e2e tests; table-driven |
| 9–10 | Comprehensive coverage at all levels; TDD followed; tests run with `-race`; no flaky tests. **Verify:** table-driven tests cover happy and unhappy paths; e2e/integration tests exercise real wiring; tests pass with `-race -count=1`; test utilities reduce boilerplate; no tests depend on external services without mock/fake |

#### SOLID Compliance

**Definition:** Follows Single Responsibility, Open/Closed, Liskov Substitution, Interface Segregation, and Dependency Inversion principles. Every type has one clear reason to change; abstractions are stable; dependencies flow inward.

| Score | Criteria |
|-------|----------|
| 1–3 | Violates multiple SOLID principles; god objects; concrete coupling everywhere; impossible to test in isolation |
| 4–6 | Some SRP violations; mixed abstraction levels; some coupling to concrete types; partial testability |
| 7–8 | Mostly SOLID; clear interfaces; dependency injection; small focused types; testable in isolation |
| 9–10 | Fully SOLID by construction; every type has one reason to change; abstractions are caller-shaped not implementation-shaped; high-level modules never import low-level details. **Verify:** every type has single responsibility; interfaces are small (1–3 methods) and caller-shaped; no concrete dependency where interface would serve; new variants don't require modifying existing types; high-level modules don't import low-level details |

#### Right-Sized Complexity

**Definition:** The code is exactly as complex as it needs to be — no more (over-engineered), no less (under-engineered). Abstractions earn their keep. 10 is perfect; scores decrease in either direction.

| Score | Criteria |
|-------|----------|
| 10 | Perfectly sized — abstraction level matches the problem; every interface has ≥2 implementations or a clear imminent need; no speculative generality; a junior engineer can follow the flow. **Verify:** every interface has ≥2 implementations or imminent need; functions >30 lines justifiable; no single-implementation abstractions; new features add code not modify abstraction layer; simplest correct solution chosen |
| 7–9 | Slightly off — one unnecessary abstraction layer OR one missing abstraction that would simplify callers. Functions and type boundaries are mostly right |
| 4–6 | Noticeably off — speculative abstractions with no current consumer, or monoliths that should be split. Multiple indirection layers without value |
| 1–3 | Severely wrong — framework-in-disguise (unnecessary factories/visitors/strategies for a simple CRUD path), or giant monolithic functions with no decomposition. Actively reduces productivity |

### E2E Wiring Verification

Beyond scoring individual dimensions, every PR must verify that all expected user workflows and system pathways are fully wired end-to-end. "Wired" means the code is connected through the full request path — entry point, middleware, service/controller logic, data store interaction, response propagation, and error handling at every step.

#### Process

1. **List every expected workflow** affected by this PR:
   - User-facing operations (create sandbox, send message, suspend workspace, etc.)
   - System operations (reconciliation loop, webhook validation, credential injection, etc.)
   - Background operations (cache eviction, metrics collection, health checks)
   - Error/recovery paths (dependency failure, invalid state, timeout)

2. **For each workflow, trace the full path:**
   - Entry point (REST endpoint, CRD event, CLI command, timer)
   - Middleware/authorisation layer
   - Service/controller logic
   - Data store interaction (DB, Redis, K8s API)
   - Response or propagation back to caller
   - Error handling and rollback at every step

3. **Confirm wiring with evidence:**
   - Integration test that exercises the real path (router → service → store)
   - Or, for paths that cannot be integration-tested, a documented manual verification with output
   - **"It compiles" or "unit tests pass" is NOT sufficient** — the actual wiring must be demonstrated

4. **Identify and flag unwired code:**
   - Any handler, service, or function that was built but never called from a live request path
   - Any code path guarded by a dead conditional (env var never set, feature flag never enabled)
   - These are not acceptable — either wire them or remove them

5. **Common wiring failures to check:**
   - New handler not registered in the router
   - New service not initialised in the service bootstrap (`services.go`)
   - New CRD type not registered in the scheme
   - New reconciler not added to the controller setup
   - New migration not included in the startup sequence
   - New middleware not added to the chain
   - New error type not handled in the error handler middleware
   - New permission not checked in the authorisation layer
   - New mock missing a method (silent no-op in tests)

This verification must be documented in the final PR review report. Unwired code is dead code and is not acceptable.

### Adversarial Assessment

In addition to the rubric scoring, every PR must undergo a structured adversarial review per [Rule 11 — Adversarial Self-Review](#11-adversarial-self-review). Apply Rule 11 Phases 1–2 as written, with these PR-specific additions:

**PR-specific omissions checklist (add to Phase 1):**

- Missing input validation
- Missing authentication/authorisation checks
- Missing logging for debugging
- Missing metrics for monitoring
- Missing timeout/deadline propagation

#### Phase 3: Final Report

The final PR review report must contain:

- Scores for each quality dimension (1–10) with specific remediation items
- E2E wiring verification results — which workflows were traced, evidence for each, and any unwired code identified
- List of validated adversarial findings (real bugs and design flaws)
- List of false alarms with rationale for each
- A pass/fail recommendation — fail unless all real findings are fixed, no unwired code exists, and all dimensions score ≥9

---

## Common Commands

```bash
# --- Root module ---

# Tidy dependencies
go mod tidy

# Run all tests
make test

# Run tests with verbose output and timeout
go test -timeout 30s -race -v ./...

# Run tests with coverage
make cover

# Format code
make fmt

# Static analysis
make vet

# Lint
make lint

# Build API binary
make build

# Cross-compile for Linux amd64
make build-linux

# Docker build
make docker-build

# --- API service (from api/) ---

# Build API service
cd api && make build

# Run API service locally
cd api && make run

# Run database migrations up
cd api && make migrate-up

# Rollback database migrations
cd api && make migrate-down

# --- Controller ---

# Build controller binary
cd controller && go build -o bin/manager .

# Run controller locally (against current kubeconfig)
cd controller && go run ./main.go --enable-leader-election=false

# Install CRDs into cluster
cd controller && bash scripts/install-crds.sh

# --- Code generation ---

# Regenerate DeepCopy methods (after modifying pkg/types/types.go)
make deepcopy
# Or manually:
# hack/update-deepcopy.sh

# --- Docker (local development) ---

# Build API image
make docker-build

# Run API image
make docker-run
```

---

## Testing Requirements

### TDD and coverage requirements

See [Rule 0 — Test Driven Development](#0-test-driven-development-tdd) for the mandatory TDD workflow, test requirements, and definition of done.

### Table-driven tests

Use table-driven tests with `t.Run()` for any function with multiple input cases:

```go
func TestCreateWorkspace(t *testing.T) {
    tests := []struct {
        name    string
        req     types.CreateWorkspaceRequest
        wantErr bool
    }{
        {"valid workspace", types.CreateWorkspaceRequest{Runtime: "base", Name: "test"}, false},
        {"empty name", types.CreateWorkspaceRequest{Runtime: "base", Name: ""}, true},
        {"invalid storage size", types.CreateWorkspaceRequest{Runtime: "base", Name: "test", StorageSize: "-1"}, true},
    }
    for _, tt := range tests {
        t.Run(tt.name, func(t *testing.T) {
            _, err := svc.CreateWorkspace(ctx, tt.req)
            if (err != nil) != tt.wantErr {
                t.Errorf("CreateWorkspace() error = %v, wantErr %v", err, tt.wantErr)
            }
        })
    }
}
```

### Always use timeout

```bash
# Good
go test -timeout 30s -race ./...

# Bad — can hang forever
go test ./...
```

### Mock conventions

- Service mocks live in `api/internal/mocks/` and `mocks/` (root)
- Kubernetes mocks use the interface from `pkg/interfaces/kubernetes.go`
- Use `testify/mock` for mock generation
- Database tests use `go-sqlmock`
- Redis tests use `miniredis` (in-memory Redis)

### Code generation

When modifying CRD types in `pkg/apis/llmsafespaces/v1/*_types.go`, you must regenerate the DeepCopy implementations:

```bash
# From project root
make deepcopy

# Verify and commit generated changes
git add pkg/apis/llmsafespaces/v1/zz_generated.deepcopy.go
git commit -m "Update generated DeepCopy code"
```

`pkg/types/types.go` contains API transfer objects only — no generated deepcopy. Manual `DeepCopy` methods are implemented only where needed (types passed by pointer across goroutine boundaries).

### Harness execution smokes (the never-executable class)

**MANDATORY:** every nightly-registered harness script under `local/` must carry an ExecuteSmoke — the real script run under deterministic curl/kubectl/sleep shims (`local/e2e_smoke_helpers_test.go`), asserting it traverses to a **row verdict** (its own gate wording or the shared die marker) at a **pinned depth** (a deterministic pre-death boundary marker), with no runtime-abort signatures (unbound variable, command not found) and no `whsec_` webhook-secret leakage into output.

Source-text needle tests cannot catch runtime deaths: over 2026-09-18/19 the class hid three never-executable harnesses — the automation e2e's `api()` status side-channel dying in every caller's subshell (found in the #1474 r4 review; the script had NEVER run a row), `issue1452` missing `harness_start` entirely (dead at R0 on every nightly, found while building #1480's smoke), and `issue-1455` carrying the same pre-fix `api()` (found in #1482's sweep). All eleven nightly-registered scripts (ten harness e2e scripts plus `test.sh` — the workflow's registration list, verified 2026-09-20) are covered as of #1480/#1482/#1484; a new harness script lands with its smoke or it does not land.

Constructing a smoke is also the cheapest corpse hunt available — two of the three finds above came from trying to make the smoke traverse, not from analysis.

### Mutation hygiene (how verification claims are made)

Rules enforced by the #1489 review rounds (r3–r7) after two false verification records — treat them as standing:

- **Mutations run against file COPIES, never `git checkout` of unstaged edits.** A mid-loop checkout silently reverts uncommitted work and every subsequent "restored green" claim describes a stale tree (the r4 breakage: a spec queried a testid its own component had just lost).
- **Test counts are counted, not estimated.** "7/7" written for a 6-test suite — born of counting assertion paths — survived two rounds of "corrected" records before the reviewer's programmatic count ended it.
- **Verification claims come only from runs on the final tree.** Evidence gathered before the last edit is stale by definition; if the claim is in the record, the run was on the committed state.

### Delivery fault harness (Epic 70, US-70.0)

**Fault seam:** the API accepts `LLMSAFESPACES_FAULT_INJECTION` (comma-separated rules `COUNT:METHOD:PATH_PREFIX`, e.g. `5:POST:/internal/v1/pod-bootstrap`) — the first COUNT matching requests fail with a 500 carrying the marker body `{"error":"fault injection: METHOD PREFIX"}`, then matching traffic passes through. Unset/empty = the middleware is not registered (zero behavior change); a malformed rule fails API startup naming the rule. Counters are per-process and atomic (a rollout resets the budget). This is an e2e/chaos harness surface only — never set it in production. Helm: `api.e2eFaultInjection` (default `""`) renders the env when non-empty.

**Cluster suites** (`local/`):
- `us-70-secret-delivery-e2e.sh` — happy-path delivery rows (AC-1/2/13/17/F + agent-kill chaos), nightly-wired with the bounded suspend variant; helpers live in `lib/us70-common.sh` (shared env contract: `SUSPEND_SECONDS`, `RESUME_SCALE`, `RESUME_SCALE_TIMEOUT_S`, `P95_BUDGET_MS`).
- `us-70-faults-e2e.sh` — fault rows: injected 500s at boot (never-block-boot + autopush heal), API partition at resume via deployment scale-to-zero (W5), `user_keys.wrapped_dek` corruption fixtures (AC-9 loud-degrade half; restore + converge), SA-token rows via `kubectl create token --audience=llmsafespace-api` (tampered → 401; expired-by-own-JWT-exp → 401; fresh → passes), sidecar chaos kills via node-level `crictl stop`. Requires the seam armed (the pool arms it via `kubectl set env` between suites so the delivery suite stays seam-inert).
- `us-70-delivery-pool.yml` (workflow) — weekly Sun 07:00 + dispatch, 300-minute budget: provisions runsc on the kind node (`lib/gvisor.sh`, the S5.6 recipe), runs the delivery suite with `SUSPEND_SECONDS=3600` (the ≥1h #1087 gate) and the runsc legs of AC-13, then arms the seam and runs the faults suite.
- Every script is pinned by Go tests (`local/us70_harness_script_test.go`, `local/s5_kind_script_test.go`): bash syntax, checksum-guard execution, and cross-file consistency (fault-rule count lockstep between the workflow and the faults script).

---

## Authentication & Authorization

### Endpoints

| Endpoint | Method | Auth | Purpose |
|----------|--------|------|---------|
| `/api/v1/auth/register` | POST | Public | Create user, return JWT |
| `/api/v1/auth/login` | POST | Public | Email+password login, return JWT |
| `/api/v1/auth/api-keys` | POST | JWT/API Key | Generate `lsp_`-prefixed API key |
| `/api/v1/auth/api-keys` | GET | JWT/API Key | List user's API keys (secrets stripped) |
| `/api/v1/auth/api-keys/:id` | DELETE | JWT/API Key | Revoke an API key |

### Security Controls

| Control | Implementation | Validated By |
|---------|---------------|-------------|
| Password hashing | bcrypt cost 12 | `auth_test.go:TestRegister_Success` |
| Email enumeration prevention | Identical generic errors for duplicate email, wrong password, nonexistent user, inactive user | `router_auth_security_test.go:TestRegister_DuplicateEmail_GenericError`, `TestLogin_WrongPassword_GenericError`, `TestLogin_InactiveUser_GenericError` |
| Password never in response | `json:"-"` on `User.PasswordHash`; verified in e2e tests | `TestRegister_PasswordNotInResponse`, `TestLogin_PasswordNotInResponse` |
| API key secrets stripped on list | `ListAPIKeys` zeroes `Key` field before return | `TestListAPIKeys_SecretsStripped` |
| API key secret returned only on creation | `CreateAPIKey` returns full key; `ListAPIKeys` strips it | `TestCreateAPIKey_SecretOnlyOnCreation` |
| Body size limits | `http.MaxBytesReader` (1 MiB) on all auth endpoints | `TestRegister_BodyTooLarge_Rejected` |
| Sanitized binding errors | Binding failures return generic "invalid request body" | `TestRegister_InvalidJSON_SanitizedError` |
| No internal error leakage | Service errors return generic messages; details logged server-side only | `TestRegister_DuplicateEmail_GenericError` |
| JWT includes `jti` claim | Enables per-token revocation (not per-user) | `auth_test.go:TestGenerateToken` |
| API keys use `crypto/rand` | 32-byte random keys with `lsp_` prefix | `auth_test.go:TestCreateAPIKey_Success` |
| JWT cache keys hashed before Redis storage | `hashToken()` uses MD5 to prevent raw JWT exposure in Redis | `auth.go:hashToken` |
| Token extraction: header-only by default | Query param and cookie extraction disabled | `token_extractor_test.go:Query parameter disabled by default` |
| Rate limiter wired into global middleware stack | `ratelimit.Service` backed by Redis + in-memory token bucket | `ratelimit_test.go` |
| Rate limiter IP fallback | Falls back to `c.ClientIP()` when no API key in context | `rate_limit.go:54-58` |
| Protected endpoints require auth | API key CRUD behind `AuthMiddleware()` | `TestAPIKeyEndpoints_RequireAuth` |
| Wrong HTTP method rejection | Only POST on register/login, returns 404 | `TestRegister_RejectsGet`, `TestLogin_RejectsGet` |
| Turnstile CAPTCHA on `/register` | Optional Cloudflare Turnstile widget gates registration behind bot verification. Feature-flagged via `chart.turnstile.enabled`; disabled by default, enabled on prod. See [Cloudflare Turnstile CAPTCHA](#cloudflare-turnstile-captcha). | `middleware/turnstile_test.go`, `router_auth_turnstile_test.go`, `register-turnstile.spec.ts` |

### E2E Testing

Go tests: `go test -race ./api/internal/server/... -run "TestRegister|TestLogin|TestCreateAPIKey|TestListAPIKeys|TestDeleteAPIKey|TestAPIKeyEndpoints"`

Shell script against running server: `./local/test-auth.sh http://localhost:8080`

---

## Release Train

The release sequence, end to end. Every step is the orchestrator's; workers never cut trains (their lanes end at APPROVED + notification).

1. **One commit: CHANGELOG + appVersion.** A single commit on main adds the `## [X.Y.Z] - YYYY-MM-DD` section to `CHANGELOG.md` and bumps `helm/Chart.yaml` `appVersion` in the same commit. `make release-verify-changelog` checks the CHANGELOG section exists (it does not read Chart.yaml — the one-commit pairing is convention, kept deliberate); the CHANGELOG section is what `release-tag` gates on. Push main.
2. **`make release-tag VERSION=X.Y.Z`.** Verifies semver + the CHANGELOG section, refuses if behind origin/main or the tag exists, cuts the annotated tag, pushes it — the Release workflow (`.github/workflows/release.yml`) builds and publishes everything from the tag.
3. **Collect image digests from the RELEASE JOB — never tag-HEAD.** The Release job's completed run prints the canonical values block (the same surface the CI merge jobs print per-image, e.g. `merge-agentd`); an authenticated digest-GET against the registry is the equivalent. Tag-HEAD resolution is forbidden even though #1483 made `release.yml` the only version-tag writer: during v0.34.5 (2026-09-19, ops-prod #2539) CI's tag push raced the Release workflow's canonical attested push and a tag-HEAD fetch resolved to the wrong, unattested artifact set — same commit, both digest-GET 200. #1483 removed the race (CI no longer emits `type=semver` or tag-conditional `latest` on tag pushes); the method stays regardless because it is the only one that is attestable-by-construction.
4. **One atomic ops-prod PR.** GitRepository ref → `vX.Y.Z`, the four semver image tags (api, controller, frontend, relay-router — the runtime-base image is NOT among them: it versions on its own CalVer `YYYY.MM.x` train, `base-image.yml`/design 0053 D5), BOTH delivery-overlay digests (`agentdDelivery`, `opencodeDelivery` — pinned from the release job's printed block), and provenance comments naming the release run. One PR, one merge — never a partial bump.
5. **Verify prod.** `/livez` on the production endpoint after Flux reconciles; anything else is not a verify.

### Registry credentials for the SDK legs — npm token rights

The TypeScript SDK publish (`release.yml` → `publish-typescript-sdk`) is a fail-soft leg (#1918), but a red leg still means the SDK did not ship. The repo-level `NPM_TOKEN` secret must satisfy TWO distinct rights, and npm reports BOTH defects as the same bare `E404 … is not in this registry` on the publish PUT (never 401/403):

1. **Write access to the existing package.** `@llmsafespaces/sdk` exists on the registry; the token must be able to see and write it.
2. **Package-creation rights for the scope.** Publishing a NEW package under `@llmsafespaces` requires a scope-level grant — a granular token scoped to individual packages cannot exercise the first-publish path, and its PUT 404s exactly like a mis-scope (v0.44.47, run 49390556829).

**Fix (owner action, either path):**

- Regenerate the granular token on npmjs.com with **Read-and-write on the `@llmsafespaces` scope** (a scope-level grant includes creating new packages in the scope), update the repo-level `NPM_TOKEN` secret, then `gh run rerun <run> --failed`.
- Or **pre-create the package**: publish an initial version with a rights-holding token so subsequent PUTs take the existing-package path.

npm exposes no endpoint that positively pre-proves creation rights, so the pipeline is shaped around it: the preflight classifies registry presence (`npm view @llmsafespaces/sdk`) BEFORE the `npm access ls-packages` probe — invisibility over an EXISTING package is a loud mis-scope error (#1918 text), invisibility over an ABSENT package is the expected first-publish state (banner + proceed) — and the publish step converts every `not in this registry` signature into the matching remediation text before exiting red (the last loud gate when the npm-10 `access ls-packages` runner regression skips the preflight, 2026-12-11). A bare 404 should never be the first signal again; pinned by `pkg/repolint/release_first_publish_loudness_test.go` + `release_npm_preflight_script_test.go`.

### GitHub Release creation is idempotent across delete-and-re-tag flows

`create-release` is **lookup-then-create-or-update**: the authoritative probe is the REST release LIST (`gh api "repos/${GITHUB_REPOSITORY}/releases"`, drafts included) matched on tag_name — `gh release view` resolves `/releases/tags/{tag}`, which matches only PUBLISHED releases, so it misses the two post-re-tag states that 422 the bare create (Validation Failed / already_exists): a DRAFT with the same tag_name, and a release that outlived its deleted tag. Existing releases complete in place (a draft is also published — `--draft=false`); a create 422 re-enters the update path (3 attempts); an unrecoverable failure exits LOUDLY with the post-re-tag remediation (`git ls-remote --tags origin refs/tags/v…`, re-push the tag or trigger via `workflow_dispatch`, re-run the job). The #1918 same-tag re-run contract (probe → edit-in-place, `--verify-tag`, `--clobber` on asset upload) is preserved and extended; pinned by `pkg/repolint/release_retag_idempotent_test.go` + the extended `TestReleaseWorkflow_CreateReleaseReRunIdempotent`.

---

## Multi-Tenant OIDC SSO

**Status:** Shipped — Epic 43, US-43.10, decisions D17 (see `design/stories/epic-43-organization-management/README.md`). Org owners (org admins) configure their own OIDC identity provider per organization. Login is Authorization Code + PKCE (`coreos/go-oidc/v3`). Each org's IdP config is isolated in its own row; there is no instance-level/global IdP.

### Model

One row per org in `org_sso_configs` (`api/migrations/000038_org_sso_configs.up.sql`), keyed by `org_id`. The org admin supplies the IdP wiring; the platform owns the client secret at rest.

| Column | Type | Notes |
|--------|------|-------|
| `org_id` | `UUID` PK | FK → `organizations(id)` `ON DELETE CASCADE` |
| `oidc_discovery_url` | `TEXT` | IdP `.well-known/openid-configuration` URL |
| `oidc_client_id` | `TEXT` | Public client identifier |
| `oidc_client_secret` | `BYTEA` | **Encrypted at rest** with the server KEK (D17-S4) |
| `claimed_domains` | `TEXT[]` | Email domains that route to this org on the login page; GIN-indexed for domain→org lookup |
| `auto_provision` | `BOOLEAN` | Create a new user on first SSO login if none exists for the email |
| `group_role_mapping` | `JSONB` | `{groupId: "admin"|"member"}`; applied on every login |

Go types in `pkg/types/orgs.go:203-242`:
- `OrgSSOConfig` — DB shape (`ClientSecret []byte`, `json:"-"`)
- `OrgSSOConfigResponse` — API shape (`HasSecret bool` replaces the secret)
- `UpsertSSOConfigRequest` — `PUT` body (empty `ClientSecret` = "leave existing unchanged")
- `SSODomain` — one entry in domain discovery (`domain`, `orgSlug`, `orgName`)

### Endpoints

| Method | Path | Auth | Purpose |
|--------|------|------|---------|
| `GET` | `/api/v1/orgs/:id/sso` | Org admin | Read this org's SSO config (secret omitted) |
| `PUT` | `/api/v1/orgs/:id/sso` | Org admin | Upsert SSO config; encrypts client secret, audits `sso.update` |
| `DELETE` | `/api/v1/orgs/:id/sso` | Org admin | Remove SSO config; audits `sso.delete` |
| `POST` | `/api/v1/orgs/:id/sso/domains/:domain/verify` | Org admin | On-demand DNS verification of a claimed domain (D17 Q-S2) |
| `POST` | `/api/v1/orgs/:id/sso/verification-token/rotate` | Org admin | Generate or rotate the DNS verification token |
| `GET` | `/api/v1/auth/sso/domains` | Public | List all orgs' **verified** domains (for login-page routing) |
| `GET` | `/api/v1/auth/sso/:orgSlug/start` | Public | Begin PKCE flow; 302 to IdP, sets signed state cookie |
| `GET` | `/api/v1/auth/sso/:orgSlug/callback` | Public | Complete flow; sets `lsp_session` JWT cookie, 302 to frontend |

The CRUD routes are registered in `registerOrgRoutes` behind `OrgAdminGuard` (`api/internal/server/router.go:1234-1238`). The public login routes sit under the auth group (`router.go:633-635`). `/auth/config` advertises `oidcEnabled = (CountSSOConfigs > 0)` so the frontend can hide SSO UI when no org has configured it.

### Login flow (PKCE)

```
Browser                  API (stateless)              IdP
  │                         │                          │
  │ 1. GET /auth/sso/<slug>/start                      │
  │ ───────────────────────►│                          │
  │                         │ load org_sso_configs[org] │
  │                         │ oidc.NewProvider(discoveryURL)
  │                         │ generate verifier + state │
  │                         │ sign cookie {state, verifier, orgID, exp} HMAC-SHA256
  │ 2. Set-Cookie: lsp_sso_state=<signed>; SameSite=Lax
  │ 3. 302 Location: <IdP authorize URL>?code_challenge=S256&state=...
  │ ◄───────────────────────│                          │
  │                                                    │
  │ 4. User authenticates at IdP                       │
  │ ──────────────────────────────────────────────────►│
  │ 5. 302 /auth/sso/<slug>/callback?code=...&state=...│
  │ ◄──────────────────────────────────────────────────│
  │ 6. GET /auth/sso/<slug>/callback                   │
  │ ───────────────────────►│                          │
  │                         │ verify state cookie (HMAC, exp, orgID bound to slug)
  │                         │ token exchange (code + verifier) ─►│
  │                         │ verify id_token (provider.Verifier, clientID aud)
  │                         │ enforce email_verified == true (F8)
  │                         │ resolveUser: lookup by email OR auto-provision
  │                         │ resolveRole: highest-priv match in group_role_mapping
  │                         │ ensureMembership: create/update role (last-admin guard)
  │                         │ auth.Service.GenerateToken(userID) → JWT
  │ 7. Set-Cookie: lsp_session=<jwt>; HttpOnly; Secure │
  │ 8. 302 <frontend>/?sso=success                     │
  │ ◄───────────────────────│                          │
```

The state cookie carries `{state, verifier, orgID, exp}` because the API is stateless — there is no server-side PKCE session store. The callback is bound to the org that started the flow (`org.ID == payload.OrgID`), so an attacker cannot start SSO for org A and replay the callback against org B.

### Org admin config flow

`PUT /api/v1/orgs/:id/sso` (`api/internal/handlers/org_sso.go:111`):
1. Handler loads any existing config to capture the current encrypted secret (for the partial-update path).
2. `sso.Service.ApplyConfigMutation` (`services/sso/sso.go:246`):
   - Validates role values (`admin`/`member` only).
   - If `ClientSecret` present → `EncryptClientSecret` with server KEK; if empty → reuse existing blob; if empty and no existing → `400 client secret is required`.
   - `NormalizeDomains` lowercases, strips leading `@`, dedups.
   - `UpsertSSOConfig` (`ON CONFLICT (org_id) DO UPDATE`).
3. Emits `sso.update` to the org audit log.

### Auto-provisioning and role mapping

- **`resolveUser`** (`services/sso/sso.go:606`): lookup by lowercased email; if not found and `auto_provision=true`, create a user with a random unusable bcrypt hash (`$2a$12$<random>`) so password login is permanently blocked — the user has no password to derive a DEK from. Personal credential operations stay unavailable until they set a password; org workspaces still work via server-side injection.
- **`resolveRole`** (`services/sso/sso.go:777`): walk IdP groups (OIDC `groups` ∪ Azure AD `memberOf`); the highest-privilege match wins; `admin` outranks `member`; unmapped/empty → `member` (safe default).
- **`ensureMembership`** (`services/sso/sso.go:645`): create or update the membership row so IdP-driven role changes propagate on every re-login. A demotion `admin→member` is skipped when the user is the sole admin (last-admin protection; logged at WARN).

### Security controls

| Control | Implementation | Reference |
|---------|----------------|-----------|
| Client secret encryption at rest | Server KEK (`RootKeyProvider.Encrypt`), `BYTEA` column | D17-S4, `sso.go:212` |
| PKCE S256 | `code_challenge` derived from random verifier, verifier carried in signed cookie | `sso.go:475,792` |
| State cookie integrity | HMAC-SHA256 over `{state, verifier, orgID, exp}`; constant-time compare | `sso.go:713,730` |
| State cookie expiry | 10-minute TTL (`DefaultStateTTL`) | `sso.go:150` |
| Callback bound to start org | `org.ID == payload.OrgID` check on callback | `sso.go:516` |
| `email_verified` enforcement (F8) | Absent/false → `ErrEmailUnverified` (403) | `sso.go:571` |
| Email-claim trust | `email` only used for account binding when IdP-verified | `sso.go:562-571` |
| Suspended-user block | `user.Status == suspended` → `ErrUserSuspended` | `sso.go:579` |
| Last-admin protection | IdP demotion refused if user is sole org admin | `sso.go:671` |
| Secret never in responses | `OrgSSOConfigResponse.HasSecret` replaces the blob | `orgs.go:222`, `org_sso.go:65` |
| SameSite=Lax state cookie | Survives top-level IdP→callback redirect, blocked on cross-site POST | `org_sso.go:346` |
| IdP-registered redirect URI | Defense-in-depth: the IdP only redirects to registered URIs. `redirectBaseUrl` is now **required** for SSO (fail-loud, F11) — header derivation removed | `org_sso.go:319` |
| Auto-provision off → 403 | `ErrAutoProvisionOff` mapped to `provisioning_disabled` | `sso.go:46`, `org_sso.go:378` |

### Configuration

**Instance plumbing** (cross-cutting, NOT per-org IdP config) in `api/internal/config/config.go:128-138`. Two configuration paths of equal validity:

| Source | When to use |
|--------|-------------|
| Helm chart (`oidc:` block in `values.yaml`) | **Default for chart-managed deploys.** Rendered into the configmap by `helm/templates/configmap-api.yaml`. |
| Env vars (`LLMSAFESPACES_OIDC_*`) | Higher precedence (Viper `AutomaticEnv`); useful for non-Helm deploys or per-pod overrides. |

| Helm key | Env var | Default | Purpose |
|----------|---------|---------|---------|
| `oidc.redirectBaseUrl` | `LLMSAFESPACES_OIDC_REDIRECTBASEURL` | `""` | Absolute base for SSO callback URLs. **Required for SSO** — Start/Callback return a config error if unset, rather than trusting `X-Forwarded-*` headers (F11). Full callback = `{redirectBaseUrl}/api/v1/auth/sso/:orgSlug/callback`. |
| `oidc.frontendRedirectUrl` | `LLMSAFESPACES_OIDC_FRONTENDREDIRECTURL` | `""` | Browser landing URL after SSO callback (e.g. `https://app.example.com`). Empty → `/`. |
| `oidc.stateCookieName` | `LLMSAFESPACES_OIDC_STATECOOKIENAME` | `""` (→ `lsp_sso_state` in Go) | PKCE/state cookie name. Override only on collision. |

The state-cookie signing key is `deriveServerKey("oidc-state-cookie")` (`api/internal/app/app.go:445`), derived from the same master secret as the KEK. When unset, the SSO service constructs but rejects config mutation and login at runtime (`sso.go:429,499`).

**Per-org IdP config** is not in `config.yaml`, `values.yaml`, or the settings system — it is entered by the org admin through the API and stored in `org_sso_configs`.

### Frontend

- **`frontend/src/components/org-admin/OrgSSOTab.tsx`** — org admin SSO config form (discovery URL, client ID, write-only client secret, claimed domains, auto-provision toggle, group→role textarea). Registered as the `sso` tab (admin-only) in `OrgAdminLayout.tsx:58`; routed at `router.tsx` `path: "sso"`.
- **`frontend/src/pages/LoginPage.tsx`** — if `oidcEnabled`, fetches `/auth/sso/domains` and matches the typed email domain against claimed domains, surfacing a "Sign in with {orgName}" button. Surfaces the SSO outcome from the `?sso=` query param (`success|provisioning_disabled|suspended|state_invalid|email_unverified|error`).
- **`frontend/src/api/sso.ts`** — `ssoApi` (`getConfig`, `upsert`, `remove`, `domains`, `ssoRedirectURL(orgSlug)`).

### Known gaps and non-goals

- **DNS verification of `claimed_domains`** — shipped (D17 Q-S2). On-demand verification via `POST /orgs/:id/sso/domains/:domain/verify`; the org admin adds a `TXT _llmsafespaces-verify.<domain> = <token>` DNS record and clicks Verify. Only verified domains appear in the login-page discovery endpoint (`ListSSODomains` filters on `verified_domains`). Existing claimed domains at migration time were grandfathered as verified (operator decision).
- **No instance-level / platform-global OIDC** — every SSO login is org-scoped (`/auth/sso/:orgSlug/...`). A single-IdP-for-the-whole-deployment mode does not exist; `cfg.OIDC` carries only plumbing.
- **No SAML or SCIM** — explicitly deferred per Epic 43 decision D3.
- **No generic org-level settings tier** — org config lives in dedicated normalized tables (`org_policies`, `org_sso_configs`, `org_credentials`), not a key-value `org_settings` table.

### File reference

| Concern | File |
|---------|------|
| OIDC engine (PKCE, auto-provision, role mapping, encryption) | `api/internal/services/sso/sso.go` |
| OIDC unit tests (fake IdP with JWKS) | `api/internal/services/sso/sso_test.go` |
| HTTP handler (CRUD + login + discovery) | `api/internal/handlers/org_sso.go` |
| Handler integration tests + fake IdP helpers | `api/internal/handlers/org_sso_test.go`, `org_sso_idp_helpers_test.go` |
| Store interface + Postgres impl | `api/internal/services/database/pg_org_store.go` (interface `OrgStore:32`, SSO impl `1660-1830`) |
| Store tests | `api/internal/services/database/pg_org_store_sso_test.go` |
| Schema migration | `api/migrations/000038_org_sso_configs.up.sql` |
| API DTOs | `pkg/types/orgs.go:203-242` |
| Router registration | `api/internal/server/router.go:633-635, 1234-1238` |
| Service wiring (KEK, state key) | `api/internal/app/app.go:445-459` |
| Frontend admin UI | `frontend/src/components/org-admin/OrgSSOTab.tsx` |
| Frontend login integration | `frontend/src/pages/LoginPage.tsx`, `frontend/src/api/sso.ts` |
| Design doc (D17 decisions) | `design/stories/epic-43-organization-management/README.md` (Q-S1..Q-S4) |
| Hardening history | worklogs `0372` (F8–F13), `0380` (F8/F9/F10/F11), `0386` (callback URL e2e) |

---

## Cloudflare Turnstile CAPTCHA

**Status:** Shipped — PR #501 (feature), worklog `0595`, deployed to prod 2026-07-04. Feature-flagged via chart values; **disabled by default**, currently **enabled on `safespaces.thekao.cloud`**.

Gates `POST /api/v1/auth/register` behind Cloudflare's Turnstile CAPTCHA. When enabled, the frontend renders the Turnstile widget on the register page and the API middleware validates the client-supplied token against Cloudflare's siteverify endpoint before invoking `auth.Register`. Blocks automated account creation without imposing friction on legitimate users (Turnstile "managed" mode resolves invisibly for well-behaved browsers).

### Feature gate

Everything hangs off `chart.turnstile.enabled`. When `false` (chart default), the entire feature is a no-op:
- API: middleware is not installed on `/register` (the `if turnstile.Enabled` branch in `registerAuthRoutes` skips it)
- Frontend: `env.turnstileSiteKey` is empty, widget component returns `null`, submit button is not gated on any token
- CSP: no relaxation applied (chart's `regexReplaceAll` + API's `addTurnstileToCSP()` both no-op)

When `true`, the wire-up is deliberately fail-closed at every layer.

### Wire-up (chart → deployment → runtime)

| Concern | Location |
|---------|----------|
| Feature toggle | `helm/values.yaml:turnstile.enabled` (default `false`) |
| Public site key (rendered into HTML) | `helm/values.yaml:turnstile.siteKey` → substituted by Flux from cluster-config `TURNSTILE_SITE_KEY` |
| Secret key (server-side verification) | K8s Secret `llmsafespaces-credentials` key `turnstile-secret`, populated by ExternalSecret from AWS Secrets Manager |
| Verify URL (default: Cloudflare production) | `helm/values.yaml:turnstile.verifyURL` |
| Frontend deployment env | `TURNSTILE_SITE_KEY` (public value) — `helm/templates/frontend-deployment.yaml` |
| API deployment env | `LLMSAFESPACES_TURNSTILE_{ENABLED,SECRETKEY,VERIFYURL}` — `helm/templates/api-deployment.yaml`; `SECRETKEY` via `secretKeyRef` so it never lands in a rendered ConfigMap |
| CDK context values | `llmsafespaces:turnstileSecretArn`, `llmsafespaces:turnstileSiteKey` in `cdk.context.json` |
| cluster-config keys emitted by CDK | `TURNSTILE_SECRET_ARN`, `TURNSTILE_SITE_KEY` (PlatformStack) |
| ExternalSecret pulls the secret ARN → K8s Secret | `kubernetes/apps/llmsafespaces/llmsafespaces/externalsecret/externalsecret.yaml` (ops-prod repo) |

### API middleware

`api/internal/middleware/turnstile.go` — gin middleware installed conditionally on `/auth/register` when `turnstile.Enabled=true`. Fails closed on every failure mode with `HTTP 401 {"error":"turnstile_failed","reason":<code>,"detail":<human>}`:

| Fail mode | `reason` |
|-----------|----------|
| Missing token (no header + no form field) | `missing_token` |
| siteverify HTTP error / timeout | `verify_unavailable` |
| siteverify returns non-200 | `verify_unavailable` |
| siteverify returns `success:false` | `rejected` (Cloudflare's error-code list is passed through in `detail`) |

Additionally, `verifyTurnstileToken` returns a `no_secret_configured` internal marker when `SecretKey==""`, but this state is normally unreachable: the config startup guard (`applyTurnstileEnv`, see "Config startup guard" below) refuses to start the API in that state. If somehow reached at request time, the middleware surfaces it via `respondTurnstileFail(c, "rejected", "no_secret_configured")` — i.e. `reason: "rejected"`, `detail: "no_secret_configured"`. The internal marker is a `detail` string, not a client-facing `reason` code.

Token extraction order (first match wins):
1. Header `cf-turnstile-response` (production path — the frontend uses JSON, so this is the only real path)
2. Form field `cfTurnstileResponse` (form-encoded body only; the frontend never uses this, kept for callers that submit `application/x-www-form-urlencoded`)

Client IP is forwarded to Cloudflare's siteverify as the `remoteip` fraud-scoring hint (leftmost of `X-Forwarded-For`, else `CF-Connecting-IP`, else gin's `c.ClientIP()`). This is **not** used for any access-control decision, so bypassing gin's `TrustedProxies` model is intentional — spoofing here at worst degrades Cloudflare's own scoring.

### Config startup guard (fail-closed)

`api/internal/config/config.go:applyTurnstileEnv()` refuses to start the API with `Turnstile.Enabled=true` and `Turnstile.SecretKey==""`. This surfaces a config bug at boot (obvious log + non-zero exit) rather than silently accepting every registration.

### Content Security Policy relaxation

The default frontend + API CSP is `script-src 'self'`. Turnstile loads its client script from `https://challenges.cloudflare.com/turnstile/v0/api.js` and renders the challenge in an iframe served from the same origin — both operations are blocked by the default CSP. When `turnstile.enabled=true`, the CSP is conditionally extended in two surfaces:

- **Chart (nginx-ingress)**: `templates/frontend-ingress.yaml` uses `regexReplaceAll` on the `nginx.ingress.kubernetes.io/configuration-snippet` annotation to append `https://challenges.cloudflare.com` to `script-src` and synthesize a `frame-src` directive.
- **API (SecurityConfig middleware)**: `api/internal/app/app.go:addTurnstileToCSP()` performs the equivalent transform on `securityCfg.ContentSecurityPolicy` at server startup. Idempotent + guards against duplicating the origin.

Both surfaces have dedicated tests that verify (a) the transform is correct when enabled, (b) the default CSP is unchanged when disabled — no accidental broadening. The CSP exception itself is documented in `design/0027_2026-05-24_security-policy-v21.md` Appendix D.

### 401 redirect exclusions (frontend)

The frontend's global fetch wrapper (`frontend/src/api/client.ts:handleUnauthorized`) normally redirects to `/login` on any 401. Turnstile's 401 needs to be excluded so users stay on `/register` to re-challenge instead of being bounced away:

- Path-based: `/auth/register` joins `/auth/me` in the `noRedirectPaths` set
- Body-based: any 401 with `body.error==='turnstile_failed'` is exempt regardless of path (guards against a regression where a future endpoint adds Turnstile but forgets to update `noRedirectPaths`)

### Frontend widget

`frontend/src/components/auth/TurnstileWidget.tsx` — React wrapper around Cloudflare's Turnstile client script. Loads once (cached across mounts via a module-level singleton `loadPromise`), renders in flexible/auto-theme mode, cleans up on unmount via `window.turnstile.remove(widgetId)`. When `siteKey` is empty (feature disabled), the component returns `null` and never loads the script.

`RegisterForm.tsx` renders the widget when `env.turnstileSiteKey` is non-empty and gates submit until the widget issues a token. On backend `turnstile_failed` error, the token is cleared so the user re-challenges before retrying.

### Endpoints affected

| Endpoint | Turnstile behavior |
|----------|-------------------|
| `POST /api/v1/auth/register` | Middleware installed when enabled; token required |
| `POST /api/v1/auth/login` | Not gated — different threat model (credential-stuffing already covered by CF rate-limit + auth lockout) |
| `POST /api/v1/auth/lookup`, `/sso/domains` | Not gated — enumeration-safe by design; CAPTCHA friction would degrade legitimate login-discovery UX |

### Tests

| Layer | File | Coverage |
|-------|------|----------|
| Middleware unit (9 tests) | `api/internal/middleware/turnstile_test.go` | valid, missing token, cloudflare rejects, unreachable, 5xx, form-field, header-precedence, XFF-remoteip, no-secret |
| Config unit (4 tests) | `api/internal/config/config_test.go` | default-disabled, enabled+secret, fail-closed guard, verify-URL override |
| CSP transform unit (4 tests) | `api/internal/app/csp_turnstile_test.go` | extend both directives, idempotency, synthesize when absent |
| Router integration (5 tests) | `api/internal/server/router_auth_turnstile_test.go` | wires middleware onto `/register` when enabled; naked when disabled; `authSvc.Register` gated on token validity |
| Chart CSP (2 tests) | `helm/chart_test.go` | ingress CSP extended when enabled; unchanged when disabled |
| Frontend widget (7 tests) | `frontend/src/components/auth/TurnstileWidget.test.tsx` | render lifecycle, callbacks, cleanup, siteKey-empty short-circuit |
| Frontend form enabled-path (4 tests) | `frontend/src/components/auth/RegisterForm.test.tsx` | widget renders, submit gated on token, token forwarded, turnstile_failed re-challenge |
| Frontend client 401 exclusion (2 tests) | `frontend/src/api/client.test.ts` | `/auth/register` and `turnstile_failed` body both bypass the redirect |
| E2E Playwright (5 tests) | `frontend/tests/e2e/register-turnstile.spec.ts` | happy path, disabled path, 3 unhappy paths (missing token, 401 rejected, verify unavailable) with stubbed Cloudflare siteverify |

### Provisioning (once, per deployment)

1. **Cloudflare dashboard** → Turnstile → Add site. Mode: `managed`. Domain: the app hostname. Copy site key + secret key.
2. **AWS Secrets Manager**: `aws secretsmanager create-secret --name llmsafespaces/turnstile-secret --secret-string <SECRET_KEY> --tags Key=llmsafespaces:role,Value=app-secret`. The `llmsafespaces:role=app-secret` tag is required — the ExternalSecrets IRSA role gates access on it.
3. **CDK**: set `llmsafespaces:turnstileSecretArn` and `llmsafespaces:turnstileSiteKey` in `cdk.context.json`, then `cdk deploy 'LlmSafeSpaces/Platform'`. Emits both keys into the cluster-config ConfigMap.
4. **ops-prod**: `turnstile.enabled: true` in the llmsafespaces HR values, ExternalSecret pulls the secret. Flux reconciles, pods restart with env vars set, widget starts appearing on `/register`.

### Enable / disable

Enable: `turnstile.enabled: true` in ops-prod HR values → git push → Flux reconciles → ~90s.

Disable: same, set `false`. Turnstile-related env vars disappear from pods, middleware not installed, widget renders nothing, CSP unchanged. Same ~90s cycle. No image redeploy needed.

### Live verification

```bash
# 1. env.json includes the public site key
curl -sk https://safespaces.thekao.cloud/env.json
# Expected: {"apiBaseUrl":"/api/v1","turnstileSiteKey":"0x4AAAAAAD..."}

# 2. Registration without token is blocked
curl -sw '\n%{http_code}\n' -X POST https://safespaces.thekao.cloud/api/v1/auth/register \
  -H 'Content-Type: application/json' \
  -d '{"username":"x","email":"x@example.com","password":"password123"}'
# Expected: 401 {"error":"turnstile_failed","reason":"missing_token", ...}

# 3. Registration with invalid token is blocked (Cloudflare rejects)
curl -sw '\n%{http_code}\n' -X POST https://safespaces.thekao.cloud/api/v1/auth/register \
  -H 'Content-Type: application/json' \
  -H 'cf-turnstile-response: FAKE_TOKEN' \
  -d '{"username":"y","email":"y@example.com","password":"password123"}'
# Expected: 401 {"error":"turnstile_failed","reason":"rejected","detail":"invalid-input-response"}
```

### Known limitations

- **`loadPromise` singleton never resets on script-load error**. If Cloudflare's api.js `<script>` `onerror` fires once (transient network failure at first mount), every subsequent mount resolves instantly with `window.turnstile === undefined` and the widget silently doesn't render. Users hit `verify_unavailable` on submit. Non-blocking; the backend fails-closed. Would self-heal with a `loadPromise = null` in the `onerror` handler if this becomes a support issue.
- **`extractTurnstileToken` form-field fallback** only works for `application/x-www-form-urlencoded` bodies. The frontend uses JSON, so this path is unreachable in practice; kept for form-encoded callers that don't exist yet.
- **`clientIP` bypasses `TrustedProxies`** by design — the extracted IP is only used as Cloudflare's `remoteip` fraud-scoring hint, not for access control. If this function is ever repurposed for access control, switch to `c.ClientIP()`.

### File reference

| Concern | File |
|---------|------|
| Middleware | `api/internal/middleware/turnstile.go` |
| Middleware tests | `api/internal/middleware/turnstile_test.go` |
| Config struct + fail-closed guard | `api/internal/config/config.go` (`Turnstile` block, `applyTurnstileEnv()`) |
| Router conditional install | `api/internal/server/router.go` (`registerAuthRoutes`, `TurnstileRouterConfig`) |
| Router integration tests | `api/internal/server/router_auth_turnstile_test.go` |
| CSP transform (API) | `api/internal/app/app.go` (`addTurnstileToCSP()`, applied to `securityCfg`) |
| CSP transform tests | `api/internal/app/csp_turnstile_test.go` |
| Chart values | `helm/values.yaml` (`turnstile` block) |
| Chart api deployment env wiring | `helm/templates/api-deployment.yaml` |
| Chart frontend deployment env wiring | `helm/templates/frontend-deployment.yaml` |
| Chart ingress CSP transform | `helm/templates/frontend-ingress.yaml` |
| Chart CSP tests | `helm/chart_test.go` (`TestTurnstile_CSP*`) |
| Frontend widget component | `frontend/src/components/auth/TurnstileWidget.tsx` |
| Frontend widget tests | `frontend/src/components/auth/TurnstileWidget.test.tsx` |
| Frontend form integration | `frontend/src/components/auth/RegisterForm.tsx` |
| Frontend form tests | `frontend/src/components/auth/RegisterForm.test.tsx` |
| Frontend runtime env injection | `frontend/docker-entrypoint.sh`, `frontend/src/env.ts` |
| Frontend 401 exclusion + tests | `frontend/src/api/client.ts`, `frontend/src/api/client.test.ts` |
| Frontend E2E | `frontend/tests/e2e/register-turnstile.spec.ts` |
| CDK context + emission | `~/llmsafespaces-cdk/lib/config.ts`, `lib/platform-stack.ts`, `bin/app.ts`, `cdk.context.json` |
| CDK example context | `~/llmsafespaces-cdk/cdk.context.example.json` |
| ops-prod ExternalSecret | `kubernetes/apps/llmsafespaces/llmsafespaces/externalsecret/externalsecret.yaml` |
| ops-prod HR values | `kubernetes/apps/llmsafespaces/llmsafespaces/app/helm-release.yaml` (`turnstile` block) |
| Security policy exception | `design/0027_2026-05-24_security-policy-v21.md` Appendix D |
| Feature worklog | `worklogs/0595_2026-07-04_turnstile-captcha-register.md` |
| PR | [#501](https://github.com/lenaxia/LLMSafeSpaces/pull/501) |

---

## MCP Server Integration

External MCP servers give workspace agents access to third-party tools (GitHub, Slack, internal databases). Admins register a server once (with its transport, endpoint, and auth secrets); the platform encrypts, binds, and injects it into workspace pods so opencode connects at startup.

**Three scopes:**
- **Platform** (`AdminGuard`) — auto-applies to all workspaces
- **Org** (`OrgAdminGuard`) — auto-applies to that org's workspaces
- **User** (personal) — auto-applies to the caller's own workspaces; gated by org policy `allow_user_mcp_servers` (default locked) + plan-tier quota `MaxPersonalMcpServers`

**Transports:** `http`, `sse` (remote, opencode `"remote"` type), `stdio` (local subprocess, opencode `"local"` type). Secrets are encrypted at rest: admin/org via master KEK (`"provider-credentials"` / `"org-credentials"` purposes), user via session DEK (zero-knowledge). Secret references via `{env:VAR}` resolve from existing `env-secret` entries at opencode runtime.

**Injection path:** `mcp_server_bindings` → `GetWorkspaceMCPServers` (disabled servers skipped) → `loadMCPServers` in `pkg/secrets/injection.go` (3 decrypt paths) → `secrets.json` `mcp-server` entries → `Materializer.applyMCPServer` stages → `AgentConfigWriter.rebuild` merges `mcp` section into `agent-config.json`. On credential change (token rotation, bind/unbind), `agentpush.Service.Notify` triggers the pod's `POST /v1/resync-secrets` re-pull.

**Governance:**
- Org policy `max_mcp_servers_per_workspace` (default 5 when unset; a stored 0 = unlimited) enforced at bind time. The org workspace limits (`max_workspaces_per_member`, `max_active_workspaces_per_member`) use the same rule: a stored 0 = unlimited (`pkg/types/orgs_policy.go` `limitOrUnlimited`)
- Instance setting `mcp.allowOrgAdminServers` (default true, fail-closed) — platform kill-switch for all org-admin MCP mutations
- SSRF validation: IP range blocking (RFC1918, loopback, link-local, CGNAT) + DNS resolution
- Env var name validation reuses `validation.ValidateEnvVarName` (blocks `LD_PRELOAD`, etc.)
- Header name CRLF injection prevention

**Data model:** `mcp_servers` (owner_type discriminator, encrypted ciphertext), `mcp_server_bindings` (pure join, no precedence — additive composition), `mcp_server_auto_apply` (mirrors `credential_auto_apply`). Migration `000012`. No CRD — MCP servers are API-owned relational data.

**Endpoints:** `/api/v1/admin/mcp-servers`, `/api/v1/orgs/:id/mcp-servers`, `/api/v1/me/mcp-servers` — each with CRUD + bindings + auto-apply.

**Authoritative design:** `design/stories/epic-53-mcp-server-integration/README.md` + `MATERIALIZE-CONTRACT.md` (the opencode config contract, validated against the pinned schema).

---

## File Attachments (Epic 68)

**Status:** Shipped — as-built. Design: [`design/stories/epic-68-chat-file-attachments/README.md`](design/stories/epic-68-chat-file-attachments/README.md) (authoritative, D1–D19 with as-built corrections).

One upload primitive, one send-path semantic, four client surfaces (web composer, REST/SDK, MCP). Files land on the workspace PVC under `/workspace/uploads/<uuid>-<name>`; the prompt references them; the agent reads them with its own tools. This is a **workspace file-ingest API the composer surfaces** — not a session-contract feature: the 5-part contract is unchanged, file references ride as composed text (D10).

### Flow (as-built)

```
Web (+ picker)  ── multipart ──┐
REST / SDK      ── multipart ──┼─► POST /api/v1/workspaces/:id/uploads  [AuthMiddleware + WorkspaceAccessMiddleware]
MCP tool        ── base64 ────┘        streaming, caps, phase+disk gates
                                         │ Basic auth (workspace password)
                                         ▼
                               agentd PUT /v1/files (USER mux, :4097)
                               sanitize → <uuid>-<name>.tmp (O_EXCL) → fsync → rename
                                         ▼
                               /workspace/uploads/<uuid>-<name>  (PVC — persists across suspend/resume)
                                         ▼
       Send: files[] on POST /prompt + /queue (V1 /message rejects files with 400) + MCP session_message
                                         ▼
               attachments.Compose (pkg/session/attachments) — ONE function, compose-once at acceptance
                                         ▼
                      Adapter.Send(text) unchanged → agent reads files with its own tools
```

### As-built corrections to the original design sketch

- **D1 — agentd user mux, port 4097 (not admin 4098).** `PUT /v1/files` follows the validated resync-secrets pattern: the user mux (`agentd.AgentdPort = 4097`), Basic auth via `checkBasicAuthAny`. **Sidecar mode (design 0060):** uploads DELIVER in both modes — the sidecar stages upload bytes on the budgeted shared tmpfs (two-clause admission: an explicit upload budget + a credential floor against `statfs.f_bavail`) and signals the supervisor, whose `upload_apply` writes the PVC (statfs write-time gate, sha256-verified, uid-1000 ownership by construction). The pre-0060 read-only-mount clean-fail is retired.
- **D7 — manifest v1 lines carry `path` + `name` only.** The `bytes=` attribute sketched in the architecture diagram was dropped: send-time validation is shape-only (D8 — the API cannot stat workspace files). The golden fixtures in `pkg/session/attachments/testdata/` are authoritative.

### Caps & gates

| Surface | Cap |
|---|---|
| REST/SDK upload (`POST /workspaces/:id/uploads`) | 25 MiB/file, streamed (never buffered by the API) |
| MCP `workspace_file_upload` | 5 MiB decoded (7 MiB encoded pre-decode guard); tool description points bigger files at REST |
| `files[]` per send | 10 entries; duplicates/empty/out-of-shape paths → 400 |

**Gate order is contract (D16), asserted by test:** auth → access → phase (Active only, else 409 + current phase) → disk (CRD ratio ≥ critical threshold → 507; unknown fails open) → cap (413). A 401 never leaks phase; a disk-gated request never reaches agentd.

### Manifest format v1 (stable API contract)

Composed by exactly one function — `attachments.Compose(text, files)` (`pkg/session/attachments/`) — called once at send acceptance; retries must not double-append (D15 strip-then-append idempotency: `compose(compose(t,f),f) == compose(t,f)`). One line per file, appended after the user text separated by exactly one blank line, each line:

<!-- begin:attachment-manifest-v1 -->
```text
Please review the attached notes.

[llmsafespaces:attachment path="/workspace/uploads/11111111-2222-3333-4444-555555555555-notes.txt" name="notes.txt"]
```
<!-- end:attachment-manifest-v1 -->

This block byte-matches the golden fixture `pkg/session/attachments/testdata/compose_one_file.want.json` (CI-enforced, e2e row E12). Attribute values backslash-escape `"` and `\`; control characters are stripped from names. The parser consumes only the **trailing** block — interior/forged lines stay plain text (U1.3.10); unknown versions/attributes are plain text (forward compatibility). Changes are additive-only; any format change = new version marker while v1 stays parseable.

**Send-time validation is a shape check, not an existence probe (D8):** `^/workspace/uploads/<uuid>-`. A deleted file means the agent's tools report not-found — same as any workspace path.

### Surfaces

- **agentd (`cmd/workspace-agentd/uploads.go`)** — `PUT /v1/files?filename=`: `O_EXCL` tmp create + fsync + rename (D3 atomic, D14 symlink/.tmp squat defense with fresh-uuid retry on EEXIST), 25 MiB server-side cap (never trusts the API), boot scrub of `*.tmp`, slowloris read deadline, per-outcome Prometheus counter.
- **API (`api/internal/handlers/uploads.go`)** — streaming multipart: the single `file` part is piped (io.Pipe + cap+1 LimitReader) straight into the agentd request; client disconnects propagate via request context; filename sanitized before forwarding (D9 defense-in-depth — `agentd.SanitizeFilename` is the single shared source); error mapping: conn-refused 502 / agentd 413 → 413 / agentd 5xx+garbage → 502 / timeout → 504, agentd internals never leak. Metrics: `llmsafespaces_uploads_total{success,cap,phase,disk,agentd_error}`.
- **Send paths (`proxy_handlers.go`)** — `/prompt` and `/queue` accept top-level `files[]`, compose the manifest at acceptance (outbox entries persist the composed text — compose-once under retry, U1.4.3); V1 `/message` rejects `files` with an explicit 400 (`files not supported on this route; use /prompt`) — it proxies bodies verbatim and must not gain rewriting logic (D6).
- **MCP (`pkg/mcp/uploads.go`)** — `workspace_file_upload(workspace_id, filename, content_b64)` tool (whitespace-tolerant base64, D18; phase-naming error messages, U1.5.11) + `session_message(files)` over the same shared composer (U1.5.6). See `docs/api/mcp.md`.
- **Frontend (US-68.5)** — composer "+" attach button always visible; chips (uploading/attached/error); send blocked while any chip is uploading (D17); user bubbles strip the trailing manifest and render chips via the TS parser port (`frontend/src/lib/attachments.ts`, verified against the same golden fixtures); dead `MessagePart.files` removed (D13); model/persona selectors moved into the chevron drawer (D12).

### SDKs

All four SDKs expose `workspaces.upload(...)` (multipart, typed `FileUpload` result) and `files` parameters on the async-prompt/queue methods — the 409 phase surfaces on the conflict error of each (`APIError.Phase` / `ConflictError.phase` / `ConflictException.phase`). `make -C sdks sdk-check` runs the spec validator + spec↔router parity contract (E9 core); per-language compile + wire-level tests run in the `sdk-contract` CI job.

### Out of scope (unchanged)

Vision/multimodal (needs file parts through the adapter seam); drag-drop + clipboard paste (follow-ups on the same endpoint); dedup on retry (orphans are ordinary workspace files, D19); S3/object-store staging; session-scoped folders (sessions are lazy; uploads are workspace-scoped, D2); per-tenant PVC quotas (Epic 43); content sniffing/thumbnails/browse UI.

---

## Task Model

**Status:** Planned — design contract for a platform-side background-LLM feature. Not yet implemented. The implementing session should follow this contract and update this section to as-built.

The Task Model is the LLM the platform uses for its **own** purposes — naming workspaces from session context, generating summaries, and future background tasks. It is distinct from the model a workspace uses for agent work (`workspaces.default_model`): the workspace model drives the in-pod agent; the task model drives server-side calls the API makes for platform UX.

The first concrete consumer is **workspace naming**. Today, workspace naming is a frontend-only hack: `frontend/src/pages/ChatPage.tsx:599-613` renames a workspace from opencode's in-pod session title, once, when the workspace name still matches the auto-generated `adjective-noun-number` placeholder (`frontend/src/lib/names.ts:7`). This couples platform naming to opencode's titler and to frontend state. The Task Model replaces this with a server-side call: when session content becomes available, the platform makes a straight LLM call (OpenAI-compatible HTTP, **not** an agent/pod call) to name the workspace, gated on the same placeholder-name condition so user-named workspaces are never clobbered.

### Credential prerequisite — satisfied; sessionless decryption is the remaining gate

**Satisfied:** the password-tier DEK deletion cut landed (worklog 0673, migration `000014` — every user is `server_kek`/`passkey`, `user_keys.wrapped_dek` wrapped by the master `RootKeyProvider`), and the follow-on 0662 cleanup landed (PR #734, worklog `0755`, migration `000023` nulling legacy column residue). There is no longer a class of credentials the server cannot decrypt.

**Still open:** no code path decrypts a user DEK without a live session.

- `KeyService.GetDEK` (`pkg/secrets/key_service.go:493`) resolves Redis cache → `jwt_sessions` rehydrate → `ErrDEKUnavailable`. It never consults `rootKeyProvider`.
- `KeyService.GetCachedDEKForUser` iterates `ListActiveJWTSessionsForUser` — it requires **at least one active (unexpired) session row** with a warm Redis cache entry, and never unwraps (US-70.5).

Consequence: server-side task calls on a user-owned credential work only while the owning user has an active session. Scoping decision for v1:

- **(a) Session-triggered only (recommended first step):** restrict v1 consumers to tasks that fire from session activity. Workspace naming qualifies — it triggers while the user is chatting, so `GetCachedDEKForUser` suffices. No new decrypt surface.
- **(b) `GetDEKSessionless(userID)`:** a new method that unwraps `user_keys.wrapped_dek` via `rootKeyProvider` and caches under a synthetic session key. Required for scheduled/offline tasks (summaries on a timer). Widens the decrypt surface — pair with a distinct audit-log action label per the Epic 58 Q4 precedent so operators can alert on platform-initiated personal-secret decrypts independently.

### Precedence

Most-specific wins. Resolution walks the chain top-down and uses the first level that yields a valid `(credential, model)` pair.

| # | Level | Store | Credential source |
|---|-------|-------|-------------------|
| 1 | User | `user_settings` key `taskModel` (new) | A user-owned `provider_credentials` row (`owner_type='user'`) |
| 2 | Org | `org_policies` key `task_model` (new) | An org-owned `provider_credentials` row (`owner_type='org'`) |
| 3 | Platform | `instance_settings` key `taskModel.defaultModel` (new, Tier 2) | An admin-owned `provider_credentials` row (`owner_type='admin'`) |
| 4 | Workspace | `workspaces.default_model` (existing) | The workspace's bound credentials + its default model |

- **Non-org users:** #1 → #3 → #4 (#2 skipped).
- **Org members:** #1 → #2 → #3 → #4.
- **Org admins:** setting #2 is the org default their members inherit; they pick from the org's available providers (see "Org model enumeration").

**On the workspace fallback (#4):** the explicit design decision — if nothing else is configured, the platform naming call uses the same model the workspace uses for agent work. It is the most expensive option (whatever model the user picked for real work), which is why #3 exists.

**On the platform default (#3):** recommended baseline so operators can pin a cheap, fast model for naming/summaries instead of accidentally driving background tasks with a premium workspace model.

### Storage — follows established patterns

- **Platform default (#3):** new Tier 2 key `taskModel.defaultModel` in `pkg/settings/schema.go` `InstanceSettings()`, value `{credentialID, model}` jsonb, served by the existing `InstanceService`.
- **Org default (#2):** new `task_model` key in `org_policies` via the CHECK-swap migration template (latest example: `api/migrations/000017_allowed_image_configs.up.sql`); new `OrgPolicyKey` const + typed `*T` field in `pkg/types/orgs_policy.go`; a `case` in `applyPolicyValue` (`api/internal/services/policy/service.go`); `isValidKey`/`isValidValue` cases in the policies handler. This is **not** a `GetEffectivePolicy` `org ∩ platform` intersect value — it is a plain read like `sys_prompt_org`.
- **User override (#1):** new `taskModel` key in `pkg/settings/schema.go` `UserSettings()` (value `{credentialID, model}`). This is the first **server-resolved** user setting — distinct from `preferredModel` (`pkg/settings/schema.go:205`), which is client-side seeding only. Keep the two keys separate; do not overload `preferredModel`.

### Org model enumeration (new surface)

There is no org-level model catalog endpoint — the catalog is built per-workspace from the running pod (`api/internal/handlers/models_handler.go:84`), and `allowed_models`/`allowed_providers` only filter. An org admin setting a task model has nothing to pick from except probing each credential (`GET /orgs/:id/credentials/:credID/models`, `org_credentials.go:355`). Two options:

- **Validate at write time (recommended):** `PUT /orgs/:id/policies/task_model` accepts `{credentialID, model}`, verifies the credential is org-owned, decrypts it, and probes the provider's `/v1/models` to confirm the model ID is offered. Cheaper; no new catalog endpoint.
- **New aggregate catalog:** `GET /orgs/:id/task-model-candidates` aggregating all org credentials' probed models. Heavier; only justified if the picker UI needs a single live list.

### Call shape

Generalizes the image-factory build-failure explainer precedent (`api/internal/handlers/imagefactory_explainer.go:21`): `LLMExplainerConfig{BaseURL, Model, APIKey}` POSTs to `{BaseURL}/chat/completions` with a system + user prompt, 15s timeout, graceful degradation on any failure. The Task Model path resolves `(baseURL, apiKey, modelID)` from the precedence chain, decrypts the credential server-side, and makes the call. On any failure (no task model resolvable, credential decrypt failure, provider timeout, parse error) the naming task falls back to leaving the name unchanged — never fatal to the session/chat path.

### Naming trigger

- **Trigger:** session context available (e.g. after the first assistant turn, or N messages). Platform-side background call, not in the user request path.
- **Gate:** only fires when the workspace name still matches the auto-generated placeholder (`/^[a-z]+-[a-z]+-\d+$/` from `names.ts`, or `New session - <timestamp>`), mirroring `ChatPage.tsx:599-613`. User-named workspaces are never clobbered.
- **Migration:** the frontend auto-rename effect (`ChatPage.tsx:599-613`) is removed once the server-side path ships. The `hasAutoRenamedRef` once-per-workspace semantics move server-side.

### Gaps and non-goals

- **Sessionless decryption gap.** Until `GetDEKSessionless` exists (or v1 is scoped to session-triggered tasks), a user-owned task model is unusable when the user has no active session; resolution degrades down the precedence chain.
- **Naming gate preserved.** Server-side naming only fires on placeholder names; never overrides a user-named workspace.
- **No in-pod agent involvement.** Task Model calls are server-side OpenAI-compatible HTTP calls, never routed through the workspace pod or opencode.
- **No coupling to the free-tier relay.** The task model credential is a real provider credential with a real key; the anonymous opencode Zen relay path is not a task-model source.
- **Not a per-workspace setting.** Task Model resolves per-user/per-org/per-platform. The workspace only enters as the fallback model source (#4).

### File reference (target — not yet implemented)

| Concern | File |
|---------|------|
| Precedence resolver | new `api/internal/services/taskmodel/` service |
| Sessionless decrypt (if scope b) | `pkg/secrets/key_service.go` (`GetDEK` cache-only; `GetCachedDEKForUser` warm-cache walk) |
| Platform default setting | `pkg/settings/schema.go`, `pkg/settings/instance_service.go` |
| Org default policy | `pkg/types/orgs_policy.go`, `api/internal/services/policy/service.go`, new migration under `api/migrations/` + `helm/migrations/` mirror |
| User override setting | `pkg/settings/schema.go`, `pkg/settings/user_service.go` |
| Write-time validation (probe) | `api/internal/handlers/policies.go`, `api/internal/handlers/credential_probe.go` |
| LLM call (precedent) | `api/internal/handlers/imagefactory_explainer.go:21` |
| Naming trigger + `UPDATE workspaces SET name` | new background handler; `UpdateWorkspace` in the workspace service |
| Frontend hack being replaced | `frontend/src/pages/ChatPage.tsx:599-613`, `frontend/src/lib/names.ts:7` |
| Credential prerequisite history | worklogs 0673 (cut), 0755 (cleanup); migrations 000014, 000023 |

---

## API Reference

The complete REST surface is documented in `sdks/openapi.yaml` — the canonical spec, kept in both-directions parity with the production router by `TestOpenAPIRouterContract` (`api/internal/server/router_openapi_contract_test.go`, every handler wired). The API has ~200 routes covering:

- **Auth** (19 routes): register, login, logout, me, API key CRUD, lookup, password reset, email verify, unlock-dek, SSO (PKCE start/callback/domains)
- **Passkeys** (11 routes, Epic 59): register/login/recover ceremonies, account passkey management, recovery codes, enroll
- **Workspaces** (16 routes): CRUD + suspend, activate, restart, refresh-compute, status, agent reload, dev-preview, prompt/agent-role, models, terminal
- **Session management** (6 routes): list, ensure, rename, mark-seen, archived (archive/unarchive — read-only enforced at the proxy: sends 409 `session_archived`, history viewable, #1627), active
- **Session proxy** (8 routes): message, prompt, history (cursor-paginated), get, abort, delete, queue (+retry), SSE events — `/session-events` is platform-events-only; session state streams via `/contract-events` (the agentd authority's stamped-snapshot stream, design 0055)
- **Questions & Permissions** (5 routes): list/reply/reject agent questions and permission requests
- **Events** (2 routes): user-scoped SSE stream, bulk agent reload (NDJSON)
- **Secrets** (8 routes): CRUD + audit + reveal + bindings — encrypted at rest store
- **Workspace bindings** (3 routes): set/get bindings, reload-secrets (API-side manual resync trigger)
- **Workspace env** (3 routes): set/get/delete environment variables
- **Provider credentials** (23 routes): user CRUD/bindings, admin CRUD/auto-apply, org CRUD/auto-apply/probe
- **MCP servers** (28 routes, Epic 53): admin/org/user scopes — CRUD + bindings + auto-apply
- **Workflows & triggers** (30 routes, Epic 64): user/org workflow CRUD + runs + nodes + cancel, trigger CRUD + fires + rotate-secret, webhook receiver (HMAC-authed)
- **Orgs** (8 core routes + sub-resources): CRUD, members, invitations, credentials, policies, prompt, agent-roles, audit, SSO config, billing
- **Image factory** (17 routes, Epic 46): catalog, config CRUD + scoped creates + admin portal
- **Settings** (6 routes): admin instance + user preferences + schemas
- **Account** (3 routes): key rotation, password change, recovery
- **Usage & billing** (8 routes): user usage/quota, admin usage report, billing status + DLQ retry/discard
- **Relay fleet** (9 routes, conditional): setup wizard + status + provider creds + deploy/rotate/pause/resume — registered only when the relay admin handler is wired (Epic 42/48)
- **Platform admin** (11 routes): platform-info, cross-org audit, force-abort session, orgs/users list + suspend, email test
- **Webhooks** (1 route): Stripe (signature-authed)
- **Infrastructure** (4 routes): livez, health, readyz, metrics

### `?verbose=true` flag (historical)

The proxy still strips a `verbose` query parameter before forwarding (backwards compatibility), but the behavior it used to control no longer exists: patch-part stripping was removed in Epic 65 (commit `3c0b1d52`, 2026-05-26) — message and history responses now pass all parts through unfiltered. The flag is accepted and ignored.

---


## Configuration Reference

The API service is configured via `api/config/config.yaml` with environment variable overrides via Viper.

| Section | Key | Default | Env Var | Description |
|---------|-----|---------|---------|-------------|
| `server` | `host` | `0.0.0.0` | `LLMSAFESPACES_SERVER_HOST` | Listen address |
| `server` | `port` | `8080` | `LLMSAFESPACES_SERVER_PORT` | Listen port |
| `server` | `shutdownTimeout` | `30s` | — | Graceful shutdown timeout |
| `kubernetes` | `inCluster` | `true` | — | Use in-cluster config |
| `kubernetes` | `namespace` | `llmsafespaces` | — | Default namespace |
| `database` | `host` | `postgres` | — | PostgreSQL host |
| `database` | `port` | `5432` | — | PostgreSQL port |
| `database` | `password` | (empty) | `LLMSAFESPACES_DATABASE_PASSWORD` | PostgreSQL password |
| `database` | `maxOpenConns` | `25` | — | Max open connections |
| `redis` | `host` | `redis` | — | Redis host |
| `redis` | `port` | `6379` | — | Redis port |
| `redis` | `password` | (empty) | `LLMSAFESPACES_REDIS_PASSWORD` | Redis password |
| `redis` | `poolSize` | `20` | — | Connection pool size |
| `auth` | `jwtSecret` | (empty) | `LLMSAFESPACES_AUTH_JWTSECRET` | JWT signing secret (required) |
| `auth` | `tokenDuration` | `24h` | — | Token expiry |
| `auth` | `apiKeyPrefix` | `lsp_` | — | API key prefix |
| `security` | `allowedOrigins` | (empty) | `LLMSAFESPACES_SECURITY_ALLOWEDORIGINS` | Comma-separated CORS origins (e.g. `https://app.example.com,https://admin.example.com`) |
| `security` | `allowCredentials` | `false` | `LLMSAFESPACES_SECURITY_ALLOWCREDENTIALS` | Allow credentials in CORS |
| `logging` | `level` | `info` | — | Log level |
| `logging` | `encoding` | `json` | — | Log format (json/console) |

Account lockout and global rate limiting are **instance settings** (`auth.lockout*`, `rateLimiting.*` — `/admin/settings`), not config keys: the former `auth.lockout*` / `rateLimiting.*` config fields and their `LLMSAFESPACES_AUTH_LOCKOUT*` / `LLMSAFESPACES_RATELIMITING_*` env vars were always shadowed by the settings and were removed (settings audit S6, F15).

---

## Version History

| Version | Date | Changes |
|---------|------|---------|
| 1.31 | 2026-09-21 | Design 0060 (sidecar upload delivery) retired the Epic 68 D1 sidecar clean-fail caveat: uploads DELIVER in both modes via stage-and-signal (the sidecar stages on the budgeted shared tmpfs; the supervisor's upload_apply writes the PVC). README §File Attachments D1 as-built and the epic-68 deviation updated; the e2e rows run unmodified in both modes. |
| 1.30 | 2026-09-20 | Multi-Agent Workflow: the live orchestration pattern proven 2026-09-18/19 (one workspace + per-lane worktrees with hunk-mapped file boundaries; `llmsafespaces_send_message` as the coordination channel, claim files demoted to cross-workspace/GitHub-only reach; the never-merge adjudication protocol — workers iterate to APPROVED, notify with the packet, the orchestrator independently mutation-verifies and merges) plus its structural lessons with evidence (idle sessions never self-wake — the missed nightly 35437562027 triage window; long-poll turns die silently at the memory ceiling — the ~03:15Z 8.59G concurrent-build OOM; shared-pod gates: cgroup memory floor before heavy builds, targeted `-run` over full `-race` while sibling lanes are active, disk >90% conventions). New inter-agent message contract subsection (`lsp:agent-message-v1` sentinel, the `from_session_id` self-declared fallback via `session_metadata`, return-address-not-identity-proof; refs #1465/#1469). Testing Requirements: the ExecuteSmoke mandate for every nightly-registered harness script — the never-executable class hid three corpses; all eleven registered scripts covered (#1480/#1482/#1484) — and the mutation-hygiene rules from #1489 r3–r7 (file-copy mutations, counted-not-estimated test claims, final-tree-only verification). New Release Train section (one-commit CHANGELOG+appVersion → `make release-tag` → digests from the release job's canonical block or authenticated digest-GET, NEVER tag-HEAD per the v0.34.5 race — #1483 made release.yml the only version-tag writer but the method stays; one atomic ops-prod PR carrying GitRepository ref + four semver image tags + both delivery-overlay digests; prod `/livez` verify). |
| 1.29 | 2026-09-01 | Epic 69 close-out synced into the doc: `/session-events` is now platform-events-only — session state (busy/streaming/queue, in-flight parts) streams via `/contract-events`, the agentd session-state authority's stamped-snapshot contract stream (design 0055; statusz grows `ledger_in_flight`; admin park/unpark/in-flight endpoints + the flip runbook `docs/runbooks/authority-flip.md`). Session-proxy row in the API Reference updated accordingly. |
| 1.28 | 2026-08-30 | Design 0053 (platform overlay delivery) S2–S4 synced into the doc: the base is the OS — no platform binaries baked (agentd, redact-as-subcommand, entrypoints deleted, opencode unpinned from the image); both delivery artifacts (`agentdDelivery`, `opencodeDelivery`) are mandatory digest-pinned image volumes (Helm render gate + controller startup + buildPod fail-loud); the main container execs the pinned agentd directly (`--supervise` / `supervise-opencode`) with fail-closed self-verify (exit 81; opencode exit 83/84); the base ENV block (mise homes, PATH, git-credential env layer) is controller-injected (`platform_env.go`); opencode env exports live in the supervisor spawn seam (`opencodeChildEnv` — #942 containment holds); the base is content-versioned CalVer `YYYY.MM.x` (seed row `bookworm@2026.08.0` is the single source; `base-image.yml` publishes off the release train; factory stamps no ENTRYPOINT, `MinBaseVersion` and platform-train base-sync deleted). The former S3 merge gate — Epic 70 US-70.1 (sidecar env-class secret handoff, design 0057: spawn-time PULL with bounded wait + last-good cache) — landed first (#1164) and is reflected in §Relay Config Subsystem's volume table. |
| 1.27 | 2026-08-30 | Added "Task Model" section §18 (design contract, not yet implemented): a platform-side background-LLM feature distinct from the workspace agent model. First consumer is workspace naming, replacing the frontend-only auto-rename hack (`ChatPage.tsx:599-613`) with a server-side OpenAI-compatible call triggered by session context. Precedence: user → org → platform default → workspace model fallback. Storage follows established patterns (Tier 2 instance setting, new `org_policies` key via CHECK-swap migration, new server-resolved `user_settings` key distinct from client-side `preferredModel`). Credential prerequisite marked **satisfied** (DEK cut landed: worklog 0673 + migration 000014; cleanup PR #734 + migration 000023); the remaining gate was **sessionless decryption** — since resolved by the server-side unwrap (`GetDEKServerSide` via `rootKeyProvider` on `user_keys.wrapped_dek`). (Section renumbered 17→18 and doc version 1.25→1.27 during rebase: §17 File Attachments and v1.26 landed via later PRs.) |
| 1.26 | 2026-08-27 | Added "File Attachments (Epic 68)" section documenting the as-built upload/attachment system: agentd `PUT /v1/files` on the user mux (:4097, single-container mode only — sidecar /workspace is read-only, uploads clean-fail 5xx there), API `POST /workspaces/:id/uploads` streaming multipart with the D16 gate order (auth→access→phase→disk→cap), manifest format v1 (path+name only — the `bytes=` sketch was dropped) locked by golden fixtures with compose-once idempotency (D15), `files[]` on /prompt + /queue with explicit 400 rejection on V1 /message, MCP `workspace_file_upload` + `session_message(files)` (5 MiB decoded cap), caps 25 MiB REST / 5 MiB MCP / 10 files per send, SDK upload + files surface in all four SDKs (`make sdk-check` + sdk-contract CI), and the out-of-scope list. E2E rows E7/E8/E9/E12 CI-enforced; E3/E4 browser-half; E2/E10/E11 cluster-only via `local/us-68-attachments-e2e.sh`. Fixed pre-existing canary Makefile breakage from #1072. |
| 1.25 | 2026-08-27 | Epic #1032 API-surface sync follow-ups: API Reference rewritten — ~200 routes, 22 areas (passkeys, workflows/triggers, MCP servers, image factory, org surface, admin, usage/billing, Stripe webhook), canonical reference is now sdks/openapi.yaml with TestOpenAPIRouterContract as the both-directions parity gate; `?verbose` documented as accepted-and-ignored (patch stripping removed in Epic 65); spec ssoProviders dead field removed and verbose descriptions corrected. |
| 1.23 | 2026-08-02 | Added disk-pressure prompt injection: when a workspace's `/workspace` PVC crosses 90% usage the API proxy prepends a notice part to LLM-bound chat requests (POST /message; V2 prompts go through enqueueV2 → PromptV2, which does not inject) so the agent nudges the user to free space; at 95% the notice escalates to safe-cleanup guidance (build artifacts + caches only, logs as last resort since they cannot be reproduced). Ratio comes from the existing Workspace CRD status fields (`diskUsedBytes`/`diskTotalBytes`) — no new telemetry. New `api/internal/handlers/proxy_disk_pressure.go`; thresholds env-overridable via `DISK_WARNING_THRESHOLD`/`DISK_CRITICAL_THRESHOLD`. |
| 1.22 | 2026-06-29 | Secrets UX: added `global_default` boolean to `user_secrets` (migration 000004); propagated through `SecretStore`, `PgSecretStore`, `SecretService`, `AsyncAuditLogger`; `SecretService.SeedGlobalDefaultSecrets` added; `workspace.Service` gains `SecretAutoProvisioner` interface + `SetSecretAutoProvisioner` setter, called best-effort on `CreateWorkspace` after `credProvisioner`; `UpdateSecretRequest.GlobalDefault` is a `*bool` (nil = leave unchanged); frontend: `globalDefault` field on `SecretResponse`/`CreateSecretRequest`/`UpdateSecretRequest`; `SecretsTab` adds "Include in all workspaces" checkbox on create form, "Update" inline form per secret row (carries globalDefault toggle + new value), softened post-creation warning from "will never be shown again" to "you can reveal this value later using your password". |
| 1.21 | 2026-06-29 | Closed the F11 header-trust gap: `resolveCallbackURL` (`org_sso.go`) no longer derives the SSO callback URL from `X-Forwarded-Proto`/`Host` when `oidc.redirectBaseUrl` is unset. Start returns HTTP 500 with a config hint; Callback redirects to the frontend with `?sso=config_error`. New sentinel `sso.ErrRedirectBaseURLNotSet`. The default (empty) is now safe-by-construction — SSO fails closed instead of trusting attacker-influenceable headers. |
| 1.19 | 2026-06-22 | Documented the self-hosted multi-cloud inference relay fleet (Epic 42): new `InferenceRelay` cluster-scoped CRD (3rd CRD), `cmd/relay-router` + `cmd/relay-proxy` binaries, `controller/internal/relay` reconciler with AWS/OCI/GCP drivers, and the `/api/v1/admin/relay/*` admin API; noted the WireGuard→HTTPS+per-VM-token transition (worklog 0447). Added Master KEK delivery subsection (Epic 50 US-50.1: file mount, not env var) and Tenant isolation subsection (Epic 51: gVisor RuntimeClass + per-tenant quota webhook). Updated CRD count (2→3), repository structure, deliverables framing, Rule 8 design-doc table, and API route inventory. |
| 1.18 | 2026-06-20 | Shipped DNS verification of claimed SSO domains (D17 Q-S2): new `verified_domains` + `verification_token` columns (migration 000041); on-demand DNS verification via `POST /orgs/:id/sso/domains/:domain/verify`; token rotation endpoint; login-page discovery (`ListSSODomains`) now filters on verified only; existing domains grandfathered as verified; updated §14 endpoints + known gaps |
| 1.17 | 2026-06-20 | Surfaced per-org OIDC SSO instance-plumbing config (`oidc.redirectBaseUrl`, `oidc.frontendRedirectUrl`, `oidc.stateCookieName`) in the Helm chart (`values.yaml` + `configmap-api.yaml`), exposing the F11 header-trust mitigation (operators set `oidc.redirectBaseUrl` to close it; ships default-empty so the gap remains open in unconfigured deploys); updated §14 Configuration to document both chart and env-var paths |
| 1.16 | 2026-06-20 | Added "Multi-Tenant OIDC SSO" section documenting the as-built per-org OIDC system (Epic 43 / US-43.10 / D17): data model, endpoints, PKCE login flow, org-admin config flow, auto-provisioning + role mapping, security controls, instance plumbing config, frontend, known gaps, and file reference |
| 1.15 | 2026-06-18 | US-46.14/US-46.15: archived V1 design docs (`0001`–`0020`) to `design/archive/v1/`; repointed all V1 references in README-LLM.md to the archive path; fixed stale filenames (network doc was listed as `0007` but is `0020`; runtimeenv doc was listed as `0006` but is `0007`) |
| 1.14 | 2026-06-18 | Reclassified annotateModels remap guard from "dead code (tech debt to remove)" to "intentional defense-in-depth" — aligns the doc with the code author's documented reasoning at `models.go:450-456` and the hardening history from worklogs 0178/0189 (see worklog 0341) |
| 1.13 | 2026-06-12 | Removed redundant Bug Status, Confirmed Bugs, Implementation Status, Branch Management sections; simplified repo structure, worklog template, multi-agent workflow, PR adversarial assessment; folded scoring bullets into tables; compressed relay write sequences and version history; removed backwards compat; updated annotateModels remap note |
| 1.12 | 2026-06-11 | Fixed repo structure, CRD count, architecture diagram, API reference, tech stack, SSE paths, route docs |
| 1.11 | 2026-06-08 | Added relay config subsystem: bugs, volume layout, config merge order, design, gap fixes |
| 1.10 | 2026-06-04 | Added PR Review Guide (1–10 rubric, E2E wiring verification, adversarial assessment); expanded Rule 11 |
| 1.9 | 2026-05-27 | Frontend streaming UX fixes (user echo, thinking blocks, bubble overflow) |
| 1.8 | 2026-05-23 | Engineering principles in Rule 4; Rule 7 assumptions; TDD definition of done; validator loop |
| 1.5 | 2026-05-23 | Sandbox CRUD API, `?verbose=true` flag, README.md rewritten for V2 |
| 1.4 | 2026-05-23 | Rate limiting, CORS hardening, account lockout |
| 1.3 | 2026-05-23 | Auth endpoints with security hardening and e2e tests |
| 1.2 | 2026-05-22 | Repo structure, architecture, CRD ownership, tech stack aligned with EVOLUTION-V2 |
| 1.1 | 2026-05-22 | Updated for V2 architecture |
| 1.0 | 2026-05-21 | Initial creation |
