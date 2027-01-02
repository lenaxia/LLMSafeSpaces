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
  /** Offered for new workspaces (and workspaces not yet bound). */
  enabled: boolean;
  /** Always enabled, not removable (opencode). */
  locked: boolean;
  /**
   * False when the platform's controller reports it cannot build this
   * harness's pod; such a harness is never offered and cannot be enabled.
   * Absent on an older API (treat as buildable).
   */
  buildable?: boolean;
  /** Names the missing controller prerequisite when buildable is false. */
  unbuildableReason?: string;
  /**
   * True when harness.enabled lists this harness but it is not offered
   * because buildable is false; the first-session picker names it with
   * unbuildableReason.
   */
  withheld?: boolean;
}

export interface HarnessCatalog {
  harnesses: HarnessCatalogEntry[];
  /** The effective offer list, registry order. */
  enabled: string[];
  /** True when the setting read failed and `enabled` is the opencode-only fallback. */
  fallback?: boolean;
  fallbackReason?: string;
}

export const harnessesApi = {
  list: () => api.get<HarnessCatalog>("/harnesses"),
};
