import { api } from "./client";

export interface SettingDef {
  key: string;
  tier: number;
  type: "bool" | "int" | "string" | "enum" | "strings";
  default: unknown;
  min?: number;
  max?: number;
  pattern?: string;
  /** enum: the allowed values; for "strings" settings, every element's vocabulary. */
  enum?: string[];
  /** "strings" values that are always present and not removable (harness.enabled → opencode). */
  locked?: string[];
  category: string;
  label: string;
  description: string;
  /** Managed by Helm: PUT returns 409. Static for Helm projections (email.*). */
  readOnly?: boolean;
  /** Read once at API boot: a change applies after an API restart. */
  requiresRestart?: boolean;
  rejectMutableTags?: boolean;
}

export interface SettingsResponse {
  settings: Record<string, unknown>;
  schemaVersion: number;
}

export interface SchemaResponse {
  settings: SettingDef[];
  schemaVersion: number;
}

/** POST /admin/workspaces/apply-defaults response (settings audit S2). */
export interface ApplyWorkspaceDefaultsResult {
  updated: number;
  unchanged: number;
  skipped: number;
  failed: { workspaceId: string; error: string }[];
  /** Workspaces resized per-workspace: their CPU/memory were kept. */
  resourcesKept: number;
  applied: {
    autoSuspendEnabled: boolean;
    idleTimeoutSeconds: number;
    ttlSecondsAfterSuspended: number;
    cpu: string;
    cpuLimit: string;
    memory: string;
    memoryLimit: string;
  };
}

export const settingsApi = {
  // Admin (instance) settings
  getAdminSettings: () => api.get<SettingsResponse>("/admin/settings"),
  getAdminSchema: () => api.get<SchemaResponse>("/admin/settings/schema"),
  setAdminSetting: (key: string, value: unknown) =>
    api.put<{ key: string; value: unknown }>(`/admin/settings/${key}`, { value }),

  // Re-stamp the current auto-suspend / TTL / CPU / memory defaults onto
  // every existing (non-terminal) workspace (settings audit S2).
  applyWorkspaceDefaults: () =>
    api.post<ApplyWorkspaceDefaultsResult>("/admin/workspaces/apply-defaults"),

  // Admin email test-send (US-49.4)
  testEmailSend: (to: string) =>
    api.post<{ sent: boolean; provider: string }>("/admin/email/test", { to }),

  // User settings
  getUserSettings: () => api.get<SettingsResponse>("/users/me/settings"),
  getUserSchema: () => api.get<SchemaResponse>("/users/me/settings/schema"),
  setUserSetting: (key: string, value: unknown) =>
    api.put<{ key: string; value: unknown }>(`/users/me/settings/${key}`, { value }),
};
