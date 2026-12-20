// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

// SessionActivityProvider.metaCache.test.tsx — the provider's pins for
// the sessions-cache META shape (the 2026-12-20 CI class's provider
// half). The provider's cache scanners (seedBusy, reconcileUnread) and
// mirror writers assumed the cache entry was a bare array; after the
// getSessionsWithTruthState migration the entry is the META shape
// ({sessions, recovering, unknownFresh}) and the bare-array guards
// skipped EVERY workspace — the busy badge never latched from REST
// truth, the unread reconcile died silently, and the mirror writers
// returned the entry untouched (the CI e2e trio's root cause).
//
// The pins ride the PRODUCTION queryFn (getSessionsWithTruthState — the
// meta shape): the pre-existing provider families mock getSessions with
// a bare array, so they pass VACUOUSLY against this bug class. The meta
// is seeded LIVE (recovering: true, unknownFresh: 7) so the
// meta-preservation assertions have something real to lose.
//
//   MC-1  seedBusy latches the REST-truth busy row (born-RED against
//         the Array.isArray(data) guard).
//   MC-2  reconcileUnread surfaces the hasUnread row (same guard).
//   MC-3  the busy delta's cache mirror flips the row active AND
//         preserves the meta verbatim (born-RED against the
//         untouched-entry no-op the old writer shipped).

import { act, render, screen } from "@testing-library/react";
import { useEffect } from "react";
import { QueryClient, QueryClientProvider, useQuery } from "@tanstack/react-query";
import { MemoryRouter } from "react-router-dom";
import { describe, it, expect, vi, beforeEach, afterEach } from "vitest";
import {
  SessionActivityProvider,
  useIsSessionBusy,
  useIsSessionUnread,
} from "./SessionActivityProvider";
import type { SessionListItem } from "../api/types";

vi.mock("../env", () => ({ getEnv: () => ({ apiBaseUrl: "/api/v1" }) }));
vi.mock("../lib/wsLog", () => ({ wsLog: vi.fn() }));

// The PRODUCTION queryFn: the meta shape (getSessionsWithTruthState).
const mockGetSessionsWithTruthState = vi.fn();
vi.mock("../api/workspaces", () => ({
  workspacesApi: {
    getSessionsWithTruthState: (id: string) => mockGetSessionsWithTruthState(id),
    getAlerts: vi.fn().mockResolvedValue([]),
  },
}));

vi.mock("../api/sessions", () => ({
  sessionsApi: {
    create: vi.fn(),
    requestStatusSnapshot: vi.fn().mockResolvedValue(undefined),
  },
}));

const encoder = new TextEncoder();

function pushedReader(initial: string[]) {
  const queue: string[] = [...initial];
  const waiters: Array<(r: { done: boolean; value: Uint8Array }) => void> = [];
  return {
    push(chunk: string) {
      const w = waiters.shift();
      if (w) w({ done: false, value: encoder.encode(chunk) });
      else queue.push(chunk);
    },
    reader: {
      read: () =>
        queue.length > 0
          ? Promise.resolve({ done: false, value: encoder.encode(queue.shift()!) })
          : new Promise<{ done: boolean; value: Uint8Array }>((resolve) => {
              waiters.push(resolve);
            }),
      cancel: () => Promise.resolve(),
    },
  };
}

async function flush() {
  await act(async () => {
    await vi.advanceTimersByTimeAsync(50);
  });
}

// The seed: LIVE recovery state. A meta-dropping writer anywhere in the
// provider's cache path loses THESE values — that is the assertion.
const ROW = (id: string, extra: Record<string, unknown> = {}) =>
  ({ id, title: `t-${id}`, messageCount: 1, status: "idle", hasUnread: false, ...extra });

let qc: QueryClient;

function Probe({ sessionId }: { sessionId: string }) {
  // The production queryFn (the META shape — never the legacy
  // getSessions array the other provider families mock).
  useQuery({
    queryKey: ["sessions", "ws-1"],
    queryFn: () => mockGetSessionsWithTruthState("ws-1"),
  });
  const busy = useIsSessionBusy(sessionId);
  const unread = useIsSessionUnread(sessionId);
  useEffect(() => {});
  return (
    <>
      <span data-testid="busy">{busy ? "yes" : "no"}</span>
      <span data-testid="unread">{unread ? "yes" : "no"}</span>
    </>
  );
}

function renderProbe(sessionId = "sess-busy") {
  qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(
    <QueryClientProvider client={qc}>
      <MemoryRouter>
        <SessionActivityProvider>
          <Probe sessionId={sessionId} />
        </SessionActivityProvider>
      </MemoryRouter>
    </QueryClientProvider>,
  );
}

describe("SessionActivityProvider — the sessions-cache META shape (the provider half)", () => {
  let fetchMock: ReturnType<typeof vi.fn>;
  let stream: ReturnType<typeof pushedReader>;

  beforeEach(() => {
    vi.clearAllMocks();
    fetchMock = vi.fn();
    global.fetch = fetchMock;
    stream = pushedReader([]);
    fetchMock.mockImplementation(() =>
      Promise.resolve({
        ok: true,
        body: { getReader: () => stream.reader },
      }),
    );
  });

  afterEach(() => {
    vi.useRealTimers();
    vi.restoreAllMocks();
  });

  it("MC-1: seedBusy latches the REST-truth busy row through the META-shaped cache", async () => {
    vi.useFakeTimers();
    mockGetSessionsWithTruthState.mockResolvedValue({
      sessions: [
        ROW("sess-idle"),
        ROW("sess-busy", { status: "busy" }),
      ] as SessionListItem[],
      recovering: true,
      unknownFresh: 7,
    });

    renderProbe("sess-busy");
    await vi.advanceTimersByTimeAsync(1_000);
    await flush();

    // Born-RED against the bare-array guard: seedBusy skipped the
    // workspace and the REST-truth busy row never latched (the D6
    // hung-badge e2e's root cause).
    expect(screen.getByTestId("busy").textContent).toBe("yes");
  });

  it("MC-2: reconcileUnread surfaces the hasUnread row through the META-shaped cache", async () => {
    vi.useFakeTimers();
    mockGetSessionsWithTruthState.mockResolvedValue({
      sessions: [
        ROW("sess-unread", { hasUnread: true }),
      ] as SessionListItem[],
      recovering: false,
      unknownFresh: 0,
    });

    renderProbe("sess-unread");
    await vi.advanceTimersByTimeAsync(1_000);
    await flush();

    expect(screen.getByTestId("unread").textContent).toBe("yes");
  });

  it("MC-3: the busy delta's cache mirror flips the row active AND preserves the meta", async () => {
    vi.useFakeTimers();
    mockGetSessionsWithTruthState.mockResolvedValue({
      sessions: [
        ROW("sess-busy"),
      ] as SessionListItem[],
      recovering: true,
      unknownFresh: 7,
    });

    renderProbe("sess-busy");
    await vi.advanceTimersByTimeAsync(1_000);
    await flush();

    // The busy delta arrives on the watcher stream: the row flips
    // active (the delta's own mirror) and the LIVE meta survives.
    stream.push(`id: 10\ndata: {"event_id":10,"type":"session.status","workspace_id":"ws-1","session_id":"sess-busy","status":"busy"}\n\n`);
    await flush();

    expect(screen.getByTestId("busy").textContent).toBe("yes");
    const entry = qc.getQueryData<{ sessions: SessionListItem[]; recovering: boolean; unknownFresh: number }>(["sessions", "ws-1"]);
    expect(entry?.sessions?.[0]?.status).toBe("active");
    // Born-RED against the untouched-entry no-op (the old bare-array
    // writer) AND against a meta-dropping writer (recovering resets —
    // the storm's silence class through the cache seam).
    expect(entry?.recovering).toBe(true);
    expect(entry?.unknownFresh).toBe(7);
  });
});
