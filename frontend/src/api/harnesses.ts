// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later
//
// The instance harness catalog (GET /api/v1/harnesses, any
// authenticated user — tsk-torrid-sapling-kicks). Mirrors
// pkg/types.HarnessCatalog. The enabled set is WRITTEN through the
// generic admin settings PUT (settingsApi.setAdminSetting
// "harness.enabled"), not here.

import { api } from "./client";

export interface HarnessCatalogEntry {
  id: string;
  description: string;
  /** In the instance's enabled set (harness.enabled). Offered for new
   * workspaces only when also `deliverable`. */
  enabled: boolean;
  /** Always enabled, not removable (opencode). */
  locked: boolean;
  /** This deployment's controller can deliver the harness (overlay
   * image configured; pi also needs the agentd sidecar topology). */
  deliverable?: boolean;
  /** Why the harness cannot be delivered (when deliverable is false). */
  unavailableReason?: string;
}

export interface HarnessCatalog {
  harnesses: HarnessCatalogEntry[];
  /** The effective offer list (enabled AND deliverable), registry order. */
  enabled: string[];
  /** True when the setting read failed and `enabled` is the opencode-only fallback. */
  fallback?: boolean;
  fallbackReason?: string;
}

export const harnessesApi = {
  list: () => api.get<HarnessCatalog>("/harnesses"),
};
