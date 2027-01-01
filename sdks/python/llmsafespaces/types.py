"""Typed models for LLMSafeSpaces API."""

from __future__ import annotations

from dataclasses import dataclass, field
from typing import Any, TypedDict


@dataclass
class Workspace:
    # Mirrors the API transfer object (pkg/types/workspace.go Workspace):
    # id, name, userId, runtime, storageSize, phase, pvcName, labels,
    # defaultModel, createdAt, updatedAt, agentNeedsRefresh,
    # credentialsPendingSince, devPreviewEnabled, phraseId (#1757 — the
    # 2-words+1-digit display address). NOT WorkspaceMetadata — the DB
    # record also carries imageTag/agentVersion/orgId, which the DTO
    # does not emit.
    id: str
    name: str
    userId: str
    runtime: str
    storageSize: str
    phase: str
    createdAt: str
    updatedAt: str
    pvcName: str | None = None
    labels: dict[str, str] | None = None
    defaultModel: str | None = None
    agentNeedsRefresh: bool = False
    credentialsPendingSince: str | None = None
    devPreviewEnabled: bool = False
    phraseId: str | None = None
    # Owner ruling 2026-11-16 (bind-once): the bound harness — None =
    # unbound (no pod until the first-session bind or the bind
    # endpoint); once bound, immutable for the workspace's lifetime.
    harness: str | None = None
    # The instance's enabled harness set (picker context; opencode
    # always present). Read-only context.
    harnessOptions: list[str] | None = None


@dataclass
class WorkspaceListItem:
    id: str
    name: str
    userId: str
    runtime: str
    storageSize: str
    createdAt: str
    updatedAt: str
    # Owner ruling 2026-11-16 (bind-once): the bound harness; None =
    # unbound (no pod until the bind), immutable once bound.
    harness: str | None = None
    phase: str | None = None
    imageTag: str | None = None
    agentVersion: str | None = None
    defaultModel: str | None = None
    maxActiveSessions: int | None = None
    agentNeedsRefresh: bool = False
    credentialsPendingSince: str | None = None
    orgId: str | None = None
    # #1757 r2: the phrase rides list responses so display surfaces
    # (#1792) can address workspaces without the UUID.
    phraseId: str | None = None
    # The picker's offer list (#2110): the instance's enabled harness
    # set — opencode always present (the union invariant). Populated
    # on every list item so the first-session picker renders from the
    # held list (the 2026-11-18 starved-picker incident).
    harnessOptions: list[str] | None = None
    # #2092: true while this unbound workspace's binds FAIL to persist
    # (the cluster's Workspace CRD predates spec.harness, so bind
    # writes are pruned) — the degraded-bind hint; absent = false.
    bindBlocked: bool = False


@dataclass
class WorkspaceListResult:
    items: list[WorkspaceListItem] = field(default_factory=list)
    pagination: dict[str, Any] | None = None


@dataclass
class EnsureSessionResponse:
    workspaceId: str
    workspacePhase: str
    sessionId: str
    resumed: bool
    # Owner ruling 2026-11-16 (bind-once): the bound harness; on an
    # unbound workspace the request's harness (or the opencode
    # default) bound atomically with the session.
    harness: str | None = None


@dataclass
class BindHarnessResult:
    """PUT /workspaces/{id}/harness response (owner ruling
    2026-11-16: bind-once — same value is the idempotent alreadyBound
    path; any other value on a bound workspace is a 409
    harness_immutable; no switch or recreate path exists)."""

    harness: str
    alreadyBound: bool = False
    harnessOptions: list[str] | None = None


@dataclass
class ToolState(TypedDict, total=False):
    status: str
    error: str
    startedAt: str
    completedAt: str


class ToolPart(TypedDict, total=False):
    """Every tool call is a ToolPart discriminated by name."""

    callId: str
    name: str
    input: Any
    output: Any
    state: ToolState


class FileDiff(TypedDict, total=False):
    """Unified-diff payload of a file-change part (patch text authoritative)."""

    path: str
    oldPath: str
    status: str
    patch: str
    additions: int
    deletions: int


class InputOption(TypedDict, total=False):
    label: str
    description: str


class ToolRef(TypedDict, total=False):
    """Identifies the tool call that triggered an InputRequest."""

    messageId: str
    callId: str


class InputRequest(TypedDict, total=False):
    """The unified pending-input shape ("the agent needs a human",
    design 0049 §4.5)."""

    id: str
    sessionId: str
    rootSessionId: str
    kind: str
    question: str
    header: str
    options: list[InputOption]
    multiple: bool
    custom: bool
    permission: str
    patterns: list[str]
    always: list[str]
    metadata: dict[str, Any]
    tool: ToolRef


class InboxLateAnswerAccepted(TypedDict, total=False):
    """The 202 body for a reply that landed as a late answer through the
    delivery outbox (#1313): the ask was no longer live, so the answer
    rides a Q&A user message instead of the live ask. The same shape is
    the 200 body of a duplicate reply (status "already_answered",
    duplicate True): the ask was already answered; nothing was queued."""

    status: str
    clientMessageID: str
    messageID: str
    duplicate: bool


class Session(TypedDict, total=False):
    """The platform-owned view of one agent session (pkg/session
    contract, design 0049) — the get_session response shape."""

    id: str
    workspaceId: str
    parentId: str
    title: str
    agentId: str
    model: ModelRef
    status: str
    cost: Cost
    contextUsage: ContextUsage
    time: TimeRange
    summary: str
    archived: bool


class ContextUsage(TypedDict, total=False):
    """The session's live context occupancy (non-monotonic: compaction
    resets it)."""

    used: int
    window: int


class TimeRange(TypedDict, total=False):
    """Bounds a session or message. completedAt is absent while busy."""

    startedAt: str
    completedAt: str


class PromptAccepted(TypedDict, total=False):
    """The delivery-outbox receipt for an async prompt: the 202 body of a
    fresh accept, and the 200 body of a retried clientMessageID (which
    echoes the ORIGINAL accepted entry with status "duplicate")."""

    messageID: str
    clientMessageID: str
    status: str


class Part(TypedDict, total=False):
    """One renderable part of a message — the closed 5-type union."""

    type: str
    id: str
    text: str
    reasoning: str
    tool: ToolPart
    fileChange: FileDiff
    custom: dict[str, Any]


class ModelRef(TypedDict, total=False):
    id: str
    provider: str


class Cost(TypedDict, total=False):
    """Display-only token/cost data (never billing)."""

    inputTokens: int
    outputTokens: int
    reasoningTokens: int
    cacheReadTokens: int
    cacheWriteTokens: int
    totalTokens: int
    costUsd: float


class Message(TypedDict, total=False):
    """One entry in a session transcript (pkg/session contract).

    Flat discriminated struct: type selects which fields are meaningful.
    """

    id: str
    sessionId: str
    type: str
    createdAt: str
    parts: list[Part]
    model: ModelRef
    cost: Cost
    text: str
    command: str
    exitCode: int
    fromAgent: str
    toAgent: str
    error: dict[str, Any]


class HistoryPage(TypedDict):
    """One page of session history plus the cursor for the next (older) page.

    nextCursor is "" when the beginning of the session was reached
    (no X-Next-Cursor response header).
    """

    messages: list[Message]
    nextCursor: str


@dataclass
class AuthResponse:
    token: str
    user: dict[str, Any]


@dataclass
class FileUpload:
    """Result of a workspace file upload (Epic 68): absolute path of the
    stored file on the workspace PVC, its sanitized name, byte count."""

    path: str
    name: str
    size: int


@dataclass
class APIKey:
    id: str
    name: str
    prefix: str
    active: bool
    createdAt: str
    key: str | None = None
    expiresAt: str | None = None
    decryptAccess: bool = False
    dekSynced: bool = False


@dataclass
class TerminalTicket:
    ticket: str
    expiresAt: str


# Regex pattern for valid secret names. Keep in sync with pkg/validation/name.go.
SECRET_NAME_PATTERN = r"^[a-z0-9._-]+$"


@dataclass
class SecretResponse:
    # Mirrors pkg/secrets/types.go SecretResponse.
    id: str
    name: str
    type: str
    createdAt: str
    updatedAt: str
    metadata: Any = None
    globalDefault: bool = False


@dataclass
class ProviderCredential:
    id: str
    name: str
    kind: str
    slug: str
    createdAt: str
    updatedAt: str
    baseURL: str | None = None
    modelAllowlist: list[str] | None = None
    modelContextLimits: dict[str, int] | None = None
    modelOutputLimits: dict[str, int] | None = None


@dataclass
class BedrockStatus:
    """The platform's Bedrock-via-IRSA configuration (follow-up to
    #2444 -- "configurable via UX/API/MCP/SDK"). Mirrors the API's
    BedrockStatusResponse (api/internal/handlers/bedrock_status.go in
    the LLMSafeSpaces repo) field-for-field.

    `credentialSeeded` can legitimately disagree with `enabled` for one
    restart cycle: flipping the admin setting to true does not
    retroactively seed the admin credential row until the next
    reconciliation (today: next API process start). Poll
    `credentialSeeded`, do not infer it from `enabled`.
    """

    enabled: bool
    credentialSeeded: bool
    roleARN: str
    modelAllowlist: list[str]
    region: str | None = None
    slug: str | None = None


@dataclass
class BedrockCandidateModels:
    """Response for GET /orgs/{id}/policies/bedrock-models (this task,
    2026-12-23 -- the write half of Bedrock configurability). Mirrors
    the API's BedrockCandidateModelsResponse field-for-field.

    `allowedSubset` is `None` when the org has no `allowed_models`
    policy set at all (unrestricted -- every candidate is currently
    usable); a present, possibly-empty list means the org has an
    explicit subset (empty = every model explicitly disabled).
    `restricted` mirrors whether `allowedSubset` is not None.
    """

    candidates: list[str]
    restricted: bool
    allowedSubset: list[str] | None = None


@dataclass
class UpdateProviderCredentialRequest:
    name: str | None = None
    apiKey: str | None = None
    baseURL: str | None = None
    modelAllowlist: list[str] | None = None
    modelContextLimits: dict[str, int] | None = None
    modelOutputLimits: dict[str, int] | None = None


@dataclass
class CreateAgentRoleRequest:
    name: str
    slug: str
    description: str = ""
    extends: str | None = None
    isDefault: bool = False
    config: dict[str, Any] | None = None


@dataclass
class UpdateAgentRoleRequest:
    name: str | None = None
    slug: str | None = None
    description: str | None = None
    extends: str | None = None
    isDefault: bool | None = None
    config: dict[str, Any] | None = None


class McpServer(TypedDict, total=False):
    """External MCP server registration (Epic 53). Secrets (env/headers)
    are write-only — responses carry hasSecret only."""

    id: str
    name: str
    transport: str
    url: str
    command: str
    args: list[str]
    timeoutMs: int
    hasSecret: bool
    enabled: bool
    createdAt: str
    updatedAt: str


class CreateMcpServerRequest(TypedDict, total=False):
    name: str
    transport: str
    url: str
    command: str
    args: list[str]
    timeoutMs: int
    enabled: bool
    env: dict[str, str]
    headers: dict[str, str]
    autoApply: dict[str, str]


class UpdateMcpServerRequest(TypedDict, total=False):
    name: str
    url: str
    command: str
    args: list[str]
    timeoutMs: int
    enabled: bool
    env: dict[str, str]
    headers: dict[str, str]


class McpAutoApplyRule(TypedDict, total=False):
    targetType: str
    targetId: str


class UserPrompt(TypedDict, total=False):
    """One saved prompt row (#1499) — the caller's prompt library."""

    id: str
    name: str
    content: str
    createdAt: str
    updatedAt: str


class CreateUserPromptRequest(TypedDict):
    name: str
    content: str


class UpdateUserPromptRequest(TypedDict, total=False):
    name: str
    content: str
