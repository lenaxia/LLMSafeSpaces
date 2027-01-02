import { api } from "./client";
import type {
  ActivateWorkspaceResponse,
  DiskRecoveryReport,
  SessionListItem,
  WorkspaceListResponse,
  WorkspaceStatus,
  AgentSession,
} from "./types";

/** Explicit workspace limits: guaranteed (request) + maximum (limit). */
export interface WorkspaceResourceValues {
  cpu: string;
  cpuLimit: string;
  memory: string;
  memoryLimit: string;
}

/** GET/PATCH /workspaces/:id/resources. */
export interface WorkspaceResourcesResult {
  resources: WorkspaceResourceValues;
  defaults: WorkspaceResourceValues;
  custom: boolean;
  maxCPUMillicores: number;
  maxMemoryMi: number;
  appliesOnRestart: boolean;
  /** spec.storage.size, e.g. "30Gi". */
  storageSize: string;
  /** Effective storage grow cap in GiB (platform cap clamped to the
   * namespace PVC LimitRange max); 0 = uncapped. */
  maxStorageGi: number;
}

/** PATCH /workspaces/:id {storageSize} — online, grow-only. */
export interface WorkspaceStorageResult {
  storageSize: string;
  previousStorageSize: string;
  maxStorageGi: number;
  maxStorageSource?: "platform" | "limitRange";
  online: boolean;
}

export type UpdateWorkspaceResourcesRequest =
  | Partial<WorkspaceResourceValues>
  | { resetToDefaults: true };

export interface EnsureSessionResponse {
  workspaceId: string;
  workspacePhase: string;
  sessionId: string;
  resumed: boolean;
}

// D6 (#998): one persisted hung-session escalation record.
/**
 * One member of the typed session-action union (design 0055 M1 op 5).
 * v1 surface: compact. New members land here as the union grows —
 * never as a discriminator field.
 */
export type SessionAction = { compact: Record<string, never> };

// SessionQuota is GET /workspaces/:id/session-quota (the owner's
// 2026-12-21 ruling: the session limits are CLEARLY DISPLAYED in the UX —
// S8, settings audit 03 §2). Mirrors handlers.SessionQuota.
export interface SessionQuota {
  maxTopLevelSessions: number;
  topLevelSessions: number;
  maxWorkerSessions: number;
  workerSessions: number;
  /**
   * S8: the classes the top-level count EXCLUDES, each against its own
   * retention cap. Absent when the server does not wire the class census;
   * a count is absent (with `degraded`) when it could not be read.
   */
  maxRetainedWorkerSessions?: number;
  retainedWorkerSessions?: number;
  maxRoutineSessions?: number;
  routineSessions?: number;
  creationDisabled: boolean;
  /** A count seam failed — the counts are unreadable (never a silent 0). */
  degraded?: boolean;
  reason?: string;
}

// Session anti-entropy S5: GET /workspaces/:id/sessions/orphaned — the
// history-bearing rows the reconcile pass confirmed gone at the harness
// (probe-confirmed on N passes; excluded from the top-level quota).
export interface OrphanedSessions {
  sessions: SessionListItem[];
  count: number;
}

// POST /workspaces/:id/sessions/orphaned/purge. Mirrors
// handlers.PurgeOrphanedResponse.
export interface PurgeOrphanedResult {
  purged: string[];
  skipped: { id: string; reason: "not_orphaned" | "live" | "probe_indeterminate" | "delete_failed" }[];
  remaining: number;
}

export interface SessionAlert {
  id: string;
  workspaceId: string;
  sessionId: string;
  alert: string;
  oldestBusySeconds: number;
  createdAt: string;
  /** Null/absent while the alert's condition is live; set server-side
   *  when the hang ends (D6 sweep observation, leave-Active watch
   *  event, or the read-side heal aging a lost resolution past its
   *  trust window). Consumers read "hung now" as
   *  alert==="session_hung" && !resolvedAt. */
  resolvedAt?: string | null;
}

export interface ModelInfo {
  id: string;
  providerID: string;
  name: string;
  tier: string;
  freeTier: boolean;
  selected: boolean;
  enabled: boolean;
  details?: unknown;
  // Tri-state image-input capability (issue #1307): false = known
  // text-only (warn: image-bearing tool flows wedge sessions); absent =
  // unknown (do not warn).
  supportsVision?: boolean | null;
}

export interface ListModelsResponse {
  models: ModelInfo[];
  currentModel: string;
  // Resolved providerID for currentModel. Empty string signals an ambiguous
  // collision (two connected providers expose the same model ID); in that case
  // the frontend falls back to find() on the models array.
  currentModelProviderID?: string;
}

export const workspacesApi = {
  list: () => api.get<WorkspaceListResponse>("/workspaces"),
  create: (params: { name: string; runtime?: string; orgId?: string; imageConfigHash?: string }) =>
    api.post<{ id: string; name: string; workspaceId?: string }>("/workspaces", {
      name: params.name,
      // hierarchy resolves at backend
      ...(params.runtime ? { runtime: params.runtime } : {}),
      ...(params.orgId ? { orgId: params.orgId } : {}),
      ...(params.imageConfigHash ? { imageConfigHash: params.imageConfigHash } : {}),
    }),
  createWorkspace: (workspaceId: string, runtime = "base") =>
    api.post<{ id: string }>("/workspaces", { runtime, workspaceRef: workspaceId }),
  // First-session harness binding (bind-once, owner ruling
  // 2026-11-16): the picker's submit sends the chosen harness in the
  // sessions/new body — the API binds it atomically with the session.
  // Omitted on an unbound workspace binds opencode (the non-interactive
  // default); on a bound workspace it must match (mismatch: 409
  // harness_immutable — there is no switch path).
  ensureSession: (workspaceId: string, opts?: { harness?: string }) =>
    api.post<EnsureSessionResponse>(`/workspaces/${workspaceId}/sessions/new`, {
      ...(opts?.harness ? { harness: opts.harness } : {}),
    }),
  getStatus: (id: string) => api.get<WorkspaceStatus>(`/workspaces/${id}/status`),
  activate: (id: string) => api.post<ActivateWorkspaceResponse>(`/workspaces/${id}/activate`),
  suspend: (id: string) => api.post<void>(`/workspaces/${id}/suspend`),
  refreshCompute: (id: string) =>
    api.post<{ restartGeneration: number }>(`/workspaces/${id}/refresh-compute`),
  // Explicit workspace limits: per-workspace resize, applied on the next
  // restart (the pod is not restarted by the PATCH).
  getResources: (id: string) =>
    api.get<WorkspaceResourcesResult>(`/workspaces/${id}/resources`),
  updateResources: (id: string, body: UpdateWorkspaceResourcesRequest) =>
    api.patch<WorkspaceResourcesResult>(`/workspaces/${id}/resources`, body),
  // Online storage grow (grow-only, bounded by the effective cap); the
  // pod is not restarted.
  growStorage: (id: string, storageSize: string) =>
    api.patch<WorkspaceStorageResult>(`/workspaces/${id}`, { storageSize }),
  // #1735: archived sessions are opt-in on the API listing — the
  // sidebar renders an Archived group, so its callers pass
  // { includeArchived: true } explicitly.
  getSessions: (id: string, opts?: { includeArchived?: boolean }) =>
    api.get<SessionListItem[]>(
      `/workspaces/${id}/sessions${opts?.includeArchived ? "?include_archived=true" : ""}`
    ),
  // getSessionsWithTruthState is the truth-plane recovery read (the
  // 2026-12-20 storm's owner directive): the SAME list, plus the
  // additive response headers — the workspace is RECOVERING FROM A
  // FAULT while the boot re-derivation drains (X-Workspace-Truth-
  // Recovering / X-Workspace-Truth-Unknown-Fresh), and the UI must say
  // so instead of rendering unknown as busy.
  getSessionsWithTruthState: (id: string, opts?: { includeArchived?: boolean }) =>
    api
      .getWithMeta<SessionListItem[]>(
        `/workspaces/${id}/sessions${opts?.includeArchived ? "?include_archived=true" : ""}`
      )
      .then(({ data, headers }) => ({
        sessions: data,
        recovering: headers.get("X-Workspace-Truth-Recovering") === "true",
        unknownFresh: Number(headers.get("X-Workspace-Truth-Unknown-Fresh") ?? "0"),
      })),
  // S8: both session caps with their live counts (session list strip).
  getSessionQuota: (id: string) => api.get<SessionQuota>(`/workspaces/${id}/session-quota`),
  // S5: the orphaned rows (the sidebar's "Orphaned (n)" group) and their
  // purge (no ids: every orphaned row).
  getOrphanedSessions: (id: string) =>
    api.get<OrphanedSessions>(`/workspaces/${id}/sessions/orphaned`),
  purgeOrphanedSessions: (id: string, sessionIds?: string[]) =>
    api.post<PurgeOrphanedResult>(
      `/workspaces/${id}/sessions/orphaned/purge`,
      sessionIds && sessionIds.length > 0 ? { sessionIds } : undefined,
    ),
  // D6 (#998): persisted hung-session alerts (24h retention server-side).
  getAlerts: (id: string) =>
    api.get<{ alerts: SessionAlert[] }>(`/workspaces/${id}/alerts`).then((r) => r.alerts ?? []),
  getSession: (workspaceId: string, sessionId: string, opts?: { signal?: AbortSignal }) =>
    api.get<AgentSession>(`/workspaces/${workspaceId}/sessions/${sessionId}`, { signal: opts?.signal }),
  renameSession: (workspaceId: string, sessionId: string, title: string) =>
    api.put<void>(`/workspaces/${workspaceId}/sessions/${sessionId}/title`, { title }),
  // Typed session action (design 0055 M1 op 5): POSTs exactly ONE
  // member of the protojson action union (sdks/openapi.yaml: "Discriminated
  // union — exactly one member per request") — e.g. {compact:{}}. A
  // discriminator `type` field is NOT part of the wire contract: the
  // protojson decoder discards it and the oneof stays unset → guaranteed
  // "action.unknown" 501. The pod's Act op executes under the session's
  // single-flight lock; off-regime (authority flag off) the API answers
  // 501 with the capability detail.
  sessionAction: (workspaceId: string, sessionId: string, action: SessionAction) =>
    api.post<Record<string, unknown>>(`/workspaces/${workspaceId}/sessions/${sessionId}/actions`, action),
  markSessionSeen: (workspaceId: string, sessionId: string) =>
    api.put<void>(`/workspaces/${workspaceId}/sessions/${sessionId}/seen`),
  // #1627: archive (true) / unarchive (false). Archived sessions are
  // read-only (sends 409 session_archived); history stays viewable.
  setSessionArchived: (workspaceId: string, sessionId: string, archived: boolean, decision?: OrchestratorDecision) =>
    api.put<void>(`/workspaces/${workspaceId}/sessions/${sessionId}/archived${orchestratorDecisionQuery(decision)}`, { archived }),
  renameWorkspace: (workspaceId: string, name: string) =>
    api.put<void>(`/workspaces/${workspaceId}`, { name }),
  deleteWorkspace: (workspaceId: string) =>
    api.delete<void>(`/workspaces/${workspaceId}`),
  deleteSession: (workspaceId: string, sessionId: string, decision?: OrchestratorDecision) =>
    api.delete<void>(`/workspaces/${workspaceId}/sessions/${sessionId}${orchestratorDecisionQuery(decision)}`),
  // The workspace orchestrator pointer: exactly one session per workspace.
  getOrchestrator: (workspaceId: string) =>
    api.get<WorkspaceOrchestrator>(`/workspaces/${workspaceId}/orchestrator`),
  setOrchestrator: (workspaceId: string, sessionId: string) =>
    api.put<WorkspaceOrchestrator>(`/workspaces/${workspaceId}/orchestrator`, { sessionId }),
  // Design 0081 §3A: a stop may carry the view of the turn it targets;
  // the server refuses a stale one with 409 {code:"stale_turn"} instead
  // of stopping whatever turn is in flight now. No precondition = the
  // unconditional stop; {force: true} is the explicit "Force Stop".
  abortSession: (workspaceId: string, sessionId: string, precondition?: AbortPrecondition) =>
    api.post<AbortResult | undefined>(`/workspaces/${workspaceId}/sessions/${sessionId}/abort`, precondition),
  // #1601: report-before-free first — dryRun=true mutates nothing.
  recoverDisk: (workspaceId: string, dryRun: boolean) =>
    api.post<DiskRecoveryReport>(
      `/workspaces/${workspaceId}/disk-recover${dryRun ? "?dryRun=true" : ""}`
    ),
  reloadAgent: (workspaceId: string) =>
    api.post<{ disposed: boolean; lastDisposedAt?: string; warning?: string }>(
      `/workspaces/${workspaceId}/agent/reload`
    ),
  listModels: (workspaceId: string) =>
    api.get<ListModelsResponse>(`/workspaces/${workspaceId}/models`),
  setModel: (workspaceId: string, model: string) =>
    api.put<{ model: string; applied: boolean }>(`/workspaces/${workspaceId}/model`, { model }),
};

// AbortResult is the stop's answer body. 202 {latched}: the stop raced a
// turn admission and that turn is aborted as soon as it goes live
// (nothing was stopped yet). 200 {outcome:"killed", detail}: the agent
// process did not stop in time (or Force stop) and was killed and
// restarted; history is kept (tsk-ember-pelican-supports). An executed
// abort is a 204 (undefined).
export interface AbortResult {
  latched?: boolean;
  outcome?: "killed";
  detail?: string;
}

export interface AbortPrecondition {
  ifTurnSeq?: number;
  ifRevision?: number;
  // Force Stop: skip the cooperative abort and kill the session's agent
  // process at once (pi; opencode answers with its normal abort).
  force?: boolean;
}

/** The workspace orchestrator pointer (GET /workspaces/:id/orchestrator). */
export interface WorkspaceOrchestrator {
  sessionId?: string;
  shortId?: string;
  /** set | pending (being provisioned) | unset (not yet backfilled) */
  state: "set" | "pending" | "unset";
  note?: string;
  changedAt?: string;
}

/** Deleting or archiving the orchestrator needs one of these. */
export type OrchestratorDecision = { successor: string } | { replace: "fresh" };

function orchestratorDecisionQuery(d?: OrchestratorDecision): string {
  if (!d) return "";
  if ("successor" in d) return `?successor=${encodeURIComponent(d.successor)}`;
  return "?replace=fresh";
}

