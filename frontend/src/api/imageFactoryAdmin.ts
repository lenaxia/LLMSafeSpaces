// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later
//
// Platform-admin, read-only image-factory views (image-factory S5):
// GET /admin/image-factory/health and GET /admin/image-factory/builds.
// Both routes are AdminGuard'd; logsUrl / failureClass / failureReason
// exist ONLY on these admin responses.

import { api } from "./client";

export interface ImageFactoryProbeStatus {
  ok: boolean;
  error: string;
  checkedAt?: string;
}

export interface ImageFactoryHealth {
  /** Selected provider name; "" when image builds are disabled. */
  provider: string;
  explicit: boolean;
  probe: ImageFactoryProbeStatus;
  /** Builds still dispatched (any provider). */
  inFlight: number;
}

export interface ImageFactoryAdminBuild {
  id: string;
  configId: string;
  hash: string;
  baseName: string;
  baseVersion: string;
  architectures?: string[];
  imageRef?: string;
  digest?: string;
  status: "dispatched" | "succeeded" | "failed";
  explanation?: string;
  startedAt: string;
  finishedAt?: string;
  provider: string;
  providerRef?: string;
  logsUrl?: string;
  failureClass?: "build" | "infra" | "timeout" | "canceled";
  failureReason?: string;
  deadlineAt?: string;
  verifyPendingSince?: string;
}

export const imageFactoryAdminApi = {
  getHealth: (refresh = false) =>
    api.get<ImageFactoryHealth>(`/admin/image-factory/health${refresh ? "?refresh=true" : ""}`),

  listBuilds: async (limit = 50) => {
    const r = await api.get<{ builds?: ImageFactoryAdminBuild[] }>(`/admin/image-factory/builds?limit=${limit}`);
    return r.builds ?? [];
  },
};
