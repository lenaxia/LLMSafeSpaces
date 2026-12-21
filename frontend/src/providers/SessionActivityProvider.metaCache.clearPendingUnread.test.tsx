// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

// SessionActivityProvider.metaCache.clearPendingUnread.test.tsx — MC-4
// (the reviewer's round-17 finding): clearPendingUnread's
// workspaceId-resolution scanner was the ONE provider cache touch not
// converted to the sessionsCache seam — its raw Array.isArray(data)
// guard never matched the META-shaped entry, so on the falsy-wsId edge
// (cleared once, suppressed through a stale refetch, cleared again)
// clearedRef recorded the EMPTY workspace and the alias-rekey pass
// skipped the entry (`if (wsId !== workspaceId) continue` —
// resolveSessionAlias never ran for it). This pin drives the scanner
// path against the META-shaped cache and asserts the resolved wsId
// through the rekey's observable.
import { act, render, screen } from "@testing-library/react";
import { QueryClient, QueryClientProvider, useQuery } from "@tanstack/react-query";
import { MemoryRouter } from "react-router-dom";
import { describe, it, expect, vi, beforeEach, afterEach } from "vitest";
import {
  SessionActivityProvider,
  useClearPendingUnread,
  useIsSessionBusy,
  useIsSessionUnread,
} from "./SessionActivityProvider";
import * as aliasModule from "../session/sessionAliases";
import { learnSessionAlias, resetSessionAliases } from "../session/sessionAliases";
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
  const clear = useClearPendingUnread();
  return (
    <>
      <span data-testid="busy">{busy ? "yes" : "no"}</span>
      <span data-testid="unread">{unread ? "yes" : "no"}</span>
      <button data-testid="clear" onClick={() => clear(sessionId)}>clear</button>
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

  it("MC-4: clearPendingUnread's scanner records the resolved workspace (the rekey's guard passes)", async () => {
    vi.useFakeTimers();
    // The alias spy: the rekey pass resolves ONLY when the cleared
    // entry's recorded wsId matches the workspace — the broken
    // scanner's "" never gets there.
    const resolveSpy = vi.spyOn(aliasModule, "resolveSessionAlias");
    resetSessionAliases();
    mockGetSessionsWithTruthState.mockResolvedValue({
      sessions: [
        ROW("sess-busy", { hasUnread: true }),
      ] as SessionListItem[],
      recovering: true,
      unknownFresh: 7,
    });

    renderProbe("sess-busy");
    await vi.advanceTimersByTimeAsync(1_000);
    await flush();
    expect(screen.getByTestId("unread").textContent).toBe("yes");

    // First clear: the FAST path (pendingUnread holds the entry).
    await act(async () => {
      screen.getByTestId("clear").click();
    });
    await flush();
    expect(screen.getByTestId("unread").textContent).toBe("no");

    // A stale refetch (hasUnread still true): suppressed by clearedRef,
    // NOT re-added to pendingUnread.
    await act(async () => {
      qc.setQueryData(["sessions", "ws-1"], {
        sessions: [ROW("sess-busy", { hasUnread: true })] as SessionListItem[],
        recovering: true,
        unknownFresh: 7,
      });
    });
    await flush();
    expect(screen.getByTestId("unread").textContent).toBe("no");

    // SECOND clear: pendingUnread no longer holds the entry — the
    // SCANNER path resolves the workspace from the META-shaped cache.
    await act(async () => {
      screen.getByTestId("clear").click();
    });
    await flush();

    // The late alias pair: the rekey pass runs for this workspace and
    // resolves the cleared entry ONLY when its recorded wsId matches.
    // Born-RED against the raw Array.isArray(data) guard (the recorded
    // "" fails the guard and the spy is never called).
    act(() => {
      expect(learnSessionAlias("ws-1", "phrase-one", "sess-busy")).toBe(true);
    });
    expect(resolveSpy).toHaveBeenCalledWith("ws-1", "sess-busy");
  });
});
