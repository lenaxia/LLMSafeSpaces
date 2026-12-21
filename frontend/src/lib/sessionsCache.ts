// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

// sessionsCache — the ONE seam for the ["sessions", workspaceId] cache
// entry's shape. The entry is the truth-state META shape (the query
// rides getSessionsWithTruthState — the same fetch carries the
// recovery headers):
//
//   { sessions: SessionListItem[]; recovering: boolean; unknownFresh: number }
//
// The regression this module pins (the 2026-12-20 CI class): the
// migration from the bare-array cache left FOUR files mapping the
// entry as if it were still the array — ChatPage's two SESSION_UPDATED
// updaters and useSessionTitle threw `old.map is not a function` on
// every event; SessionActivityProvider's seedBusy/reconcileUnread
// `Array.isArray(data)` guards skipped EVERY workspace (the busy badge
// never latched from REST truth, the unread reconcile died silently),
// and the provider's three mirror writers returned the entry untouched
// (the busy/idle mirroring no-op'd). Every consumer of this cache MUST
// ride these helpers — the sessionsCacheContract test scans the source
// tree and fails if any file touches the cache outside this seam, so
// the bare-array assumption cannot quietly return elsewhere.

import type { QueryClient } from "@tanstack/react-query";
import type { SessionListItem } from "../api/types";

export interface SessionsCacheEntry {
  sessions: SessionListItem[];
  recovering: boolean;
  unknownFresh: number;
}

// isSessionsEntry: the cache entry's runtime guard. Accepts the META
// shape; ALSO accepts a legacy bare array (a pre-migration seed or an
// out-of-date writer) so the helpers degrade to the honest body instead
// of silently dropping it — the class's third failure mode was a guard
// that SKIPPED the workspace entirely.
export function isSessionsEntry(data: unknown): data is SessionsCacheEntry | SessionListItem[] {
  if (Array.isArray(data)) return true;
  return (
    typeof data === "object" &&
    data !== null &&
    Array.isArray((data as SessionsCacheEntry).sessions)
  );
}

// readSessionsRows: the body of a cache entry (or null when the entry
// is absent/malformed). The scanner passes (queryCache.getAll() +
// query.state.data) ride this — never Array.isArray on the entry.
export function readSessionsRows(data: unknown): SessionListItem[] | null {
  if (Array.isArray(data)) return data;
  if (
    typeof data === "object" &&
    data !== null &&
    Array.isArray((data as SessionsCacheEntry).sessions)
  ) {
    return (data as SessionsCacheEntry).sessions;
  }
  return null;
}

// readSessionsCache: the ONLY sanctioned direct read. Returns the full
// entry (meta included) or null. Existence checks and meta consumers
// ride this — never queryClient.getQueryData with the sessions key
// (the gate test fails any file that does).
export function readSessionsCache(
  queryClient: QueryClient,
  workspaceId: string,
): SessionsCacheEntry | SessionListItem[] | null {
  const data = queryClient.getQueryData<SessionsCacheEntry | SessionListItem[]>(["sessions", workspaceId]);
  return data ?? null;
}

// removeSessionsRow: the sanctioned row REMOVAL (the mapper is 1:1 and
// cannot express deletion — the session-gone path drops the row from
// the body; the meta is preserved verbatim).
export function removeSessionsRow(
  queryClient: QueryClient,
  workspaceId: string,
  sessionId: string,
): void {
  const key = ["sessions", workspaceId] as const;
  queryClient.setQueryData<SessionsCacheEntry | SessionListItem[] | undefined>(key, (old) => {
    if (old === undefined || old === null) return old;
    if (Array.isArray(old)) return old.filter((r) => r.id !== sessionId);
    if (!Array.isArray(old.sessions)) return old;
    return { ...old, sessions: old.sessions.filter((r) => r.id !== sessionId) };
  });
}

// updateSessionsCache: the ONLY sanctioned writer. Maps the BODY rows
// through `mapRow` (return null from mapRow to leave a row untouched is
// NOT the contract — mapRow maps every row; return the row unchanged to
// leave it as-is) and preserves the meta verbatim. A legacy bare-array
// entry is mapped in place (no meta to preserve); a missing entry
// returns undefined (the cache stays empty — writers never fabricate).
export function updateSessionsCache(
  queryClient: QueryClient,
  workspaceId: string,
  mapRow: (row: SessionListItem) => SessionListItem,
): void {
  const key = ["sessions", workspaceId] as const;
  queryClient.setQueryData<SessionsCacheEntry | SessionListItem[] | undefined>(key, (old) => {
    if (old === undefined || old === null) return old;
    if (Array.isArray(old)) return old.map(mapRow);
    if (!Array.isArray(old.sessions)) return old;
    return { ...old, sessions: old.sessions.map(mapRow) };
  });
}
